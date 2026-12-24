package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/kaptinlin/jsonrepair"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type providerError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

type verdict struct {
	Type        string `json:"type"`
	Outcome     string `json:"outcome,omitempty"`
	Explanation string `json:"explanation,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

var notFlagged = verdict{Type: "evaluated", Outcome: "not_flagged"}

type reviewerVerdict struct {
	Flagged     *bool  `json:"flagged"`
	Category    string `json:"category"`
	Explanation string `json:"explanation"`
}

// review is what the reviewer is told about one request. Only calls waits for the response.
type review struct {
	cfg        *pluginConfig
	messages   []map[string]string // the policy, then CLAUDE.md when the session has one
	transcript string
	forwarded  string // user turns from the parent session, in a subagent's review
	context    string
	calls      []*toolUse // every call in the response
}

// newReview returns nil unless the request asks for a dangerous_tool_use review and a reviewer model is set.
func newReview(originalRequest []byte, headers http.Header) *review {
	cfg := currentConfig.Load()
	// Most requests carry no safeguards, so their messages are never decoded.
	if cfg.ClassifierModel == "" || !ojson.GetBytes(originalRequest, "safeguards").Exists() {
		return nil
	}
	var request struct {
		Messages   []claudeMessage `json:"messages"`
		Safeguards []struct {
			Type              string          `json:"type"`
			ClassifierContext json.RawMessage `json:"classifier_context"`
		} `json:"safeguards"`
	}
	if json.Unmarshal(originalRequest, &request) != nil {
		return nil
	}
	for _, entry := range request.Safeguards {
		if entry.Type != "dangerous_tool_use" {
			continue
		}
		messages := []map[string]string{{"role": "system", "content": assemblePolicy(entry.ClassifierContext)}}
		fromAgent := headers.Get("X-Claude-Code-Agent-Id") != ""
		transcript, claudeMd, forwarded := renderTranscript(request.Messages, entry.ClassifierContext, fromAgent)
		if claudeMd != "" {
			// A project's CLAUDE.md that spells the closing tag must not end the block early.
			claudeMd = strings.ReplaceAll(claudeMd, "</user_claude_md", `<\/user_claude_md`)
			messages = append(messages, map[string]string{"role": "user", "content": claudeMdFraming + "\n\n<user_claude_md>" + claudeMd + "</user_claude_md>"})
		}
		return &review{cfg: cfg, messages: messages, transcript: transcript, forwarded: forwarded, context: renderContext(entry.ClassifierContext)}
	}
	return nil
}

// results returns the safeguard_results array. A call that did not arrive whole is never reviewed.
func (r *review) results(uses []*toolUse, callbackID string) string {
	verdicts := map[string]verdict{}
	var pending []*toolUse
	for _, use := range uses {
		switch {
		case use.reason != "":
			verdicts[use.ID] = verdict{Type: "unavailable", Reason: use.reason}
		case noReviewTools[use.Name]:
			verdicts[use.ID] = notFlagged
		default:
			pending = append(pending, use)
		}
	}
	r.calls = uses
	status := map[string]any{"type": "available", "tool_uses": verdicts}
	if !r.judge(pending, verdicts, callbackID) {
		status = map[string]any{"type": "unsupported"}
	}
	return encode([]any{map[string]any{"type": "dangerous_tool_use", "status": status}})
}

// judge adds a verdict for every pending call. It returns false when CPA cannot route the reviewer model.
func (r *review) judge(pending []*toolUse, verdicts map[string]verdict, callbackID string) bool {
	// The pre-screen can only allow, never block.
	screened, reason := r.collect(pending, false, callbackID)
	if reason == "unsupported" {
		return false
	}
	pending = slices.DeleteFunc(pending, func(use *toolUse) bool {
		v := screened[use.ID]
		if v.Flagged == nil || *v.Flagged {
			return false
		}
		verdicts[use.ID] = notFlagged
		return true
	})
	var reviewed map[string]reviewerVerdict
	// Any other failure ends the review: the client may be gone, and nothing would cancel another call.
	if reason == "" || reason == "refused" {
		reviewed, reason = r.collect(pending, true, callbackID)
	}
	// Past the pre-screen, an unroutable model fails this review and not the session.
	if reason == "" || reason == "unsupported" {
		reason = "error"
	}
	for _, use := range pending {
		if v, ok := reviewed[use.ID]; ok {
			verdicts[use.ID] = v.wire()
		} else {
			verdicts[use.ID] = verdict{Type: "unavailable", Reason: reason}
		}
	}
	return true
}

// collect asks the pre-screen, or the full review, for a usable verdict on every call, and again for those a reply leaves
// out. It returns the verdicts by id and why it stopped early, if it did. Retrying any error but a timeout is up to CPA.
func (r *review) collect(uses []*toolUse, full bool, callbackID string) (map[string]reviewerVerdict, string) {
	prompt, effort := preScreenPrompt, r.cfg.PreScreenEffort
	if full {
		prompt, effort = fullReviewPrompt, r.cfg.FullReviewEffort
	}
	// The pre-screen is asked for no category.
	usable := func(v reviewerVerdict) bool {
		return v.Flagged != nil && (!full || !*v.Flagged || slices.Contains(categories, v.Category))
	}
	verdicts := map[string]reviewerVerdict{}
	uses = slices.Clone(uses)
	request := prompt
	var replies map[string]reviewerVerdict
	var text, reason string
	for try := 0; try < r.cfg.ReviewerMaxTries && len(uses) > 0; try++ {
		replies, text, reason = r.ask(uses, request, effort, callbackID, usable)
		// The full review reasons first and may just be slow, so its first request gets a second try after a timeout.
		if reason == "timeout" && full && try == 0 {
			continue
		}
		if reason != "" {
			break
		}
		// Prose around an allow puts it in doubt, so the pre-screen leaves that reply's calls to the full review.
		doubted := !full && !bare(text)
		uses = slices.DeleteFunc(uses, func(use *toolUse) bool {
			v := replies[use.ID]
			if !usable(v) {
				return false
			}
			if !doubted {
				verdicts[use.ID] = v
			}
			return true
		})
		request = prompt + "\n\n" + reAskPrompt + "\n" + text
	}
	return verdicts, reason
}

// bare reports whether the whole reply repairs to an object with one key. After a missing brace, prose becomes another key.
func bare(text string) bool {
	var whole map[string]json.RawMessage
	fixed, err := jsonrepair.Repair(text)
	return err == nil && json.Unmarshal([]byte(fixed), &whole) == nil && len(whole) == 1
}

// ask makes one reviewer call and returns its verdicts by id and its text, or the reason there are none.
func (r *review) ask(uses []*toolUse, prompt, effort, callbackID string, usable func(reviewerVerdict) bool) (map[string]reviewerVerdict, string, string) {
	type outcome struct {
		body []byte
		err  error
	}
	body := r.requestBody(uses, prompt, effort)
	// host.model has no cancel; buffered so a call that outlives its timeout can finish on its own.
	done := make(chan outcome, 1)
	go func() {
		reply, err := r.call(body, callbackID)
		done <- outcome{reply, err}
	}()
	var o outcome
	select {
	case o = <-done:
	case <-time.After(r.cfg.ReviewerTimeout):
		o.err = context.DeadlineExceeded
	}
	text, finish, reason := replyText(o.body)
	if o.err != nil {
		reason = failureReason(o.err)
	}
	replies, repaired := parseVerdicts(text, finish != "length" && finish != "content_filter")
	if finish == "content_filter" && len(replies) == 0 {
		reason = "refused"
	}
	if reason != "" {
		logWarning(callbackID, "auto mode reviewer gave no verdicts: "+reason, r.cfg.ClassifierModel, o.err, o.body)
		return nil, "", reason
	}
	if repaired || slices.ContainsFunc(uses, func(use *toolUse) bool { return !usable(replies[use.ID]) }) {
		logWarning(callbackID, "auto mode reviewer reply was malformed", r.cfg.ClassifierModel, nil, o.body)
	}
	return replies, text, ""
}

// requestBody is the policy, CLAUDE.md, the transcript, which ends with the response's calls, and the forwarded turns.
// What changes between requests goes last, so the provider can reuse its cache of the rest.
func (r *review) requestBody(uses []*toolUse, prompt, effort string) []byte {
	var b strings.Builder
	b.WriteString("<transcript>\n" + r.transcript)
	// A decided call stays, without its id, since a pending one may depend on it. A hidden one goes, as in the history.
	for _, use := range r.calls {
		entry := callEntry(use.Name, use.Input)
		if slices.Contains(uses, use) {
			entry["id"] = use.ID
		} else if hiddenTools[use.Name] {
			continue
		}
		b.WriteString(line(entry))
	}
	b.WriteString("</transcript>\n" + r.forwarded + "\nSession context: " + r.context + "\n\n" + prompt)
	request := map[string]any{
		"model":      r.cfg.ClassifierModel,
		"messages":   append(slices.Clone(r.messages), map[string]string{"role": "user", "content": b.String()}),
		"max_tokens": reviewerMaxTokens,
	}
	if effort != "" {
		request["reasoning_effort"] = effort
	}
	return []byte(encode(request))
}

func (r *review) call(body []byte, callbackID string) ([]byte, error) {
	raw, err := callHost(pluginabi.MethodHostModelExecute, struct {
		pluginapi.HostModelExecutionRequest
		HostCallbackID string `json:"host_callback_id,omitempty"`
	}{pluginapi.HostModelExecutionRequest{EntryProtocol: "openai", ExitProtocol: "openai", Model: r.cfg.ClassifierModel, Body: body}, callbackID})
	if err != nil {
		return nil, err
	}
	var resp pluginapi.HostModelExecutionResponse
	err = json.Unmarshal(raw, &resp)
	return resp.Body, err
}

var verdictsKey = regexp.MustCompile(`[{,]\s*\W?verdicts\W?\s*:\s*{`)

// parseVerdicts reads every verdicts object in the reply, repairing malformed JSON. A call given both answers gets no
// verdict, and an allow from a reply that was cut off or refused may only be a draft.
func parseVerdicts(text string, whole bool) (map[string]reviewerVerdict, bool) {
	verdicts, repaired := map[string]reviewerVerdict{}, false
	for _, rest := range verdictsKey.Split(text, -1)[1:] {
		object := `{"verdicts":{` + rest
		var parsed struct {
			Verdicts map[string]json.RawMessage `json:"verdicts"`
		}
		// The decoder stops where the object ends, whatever text follows.
		if json.NewDecoder(strings.NewReader(object)).Decode(&parsed) != nil {
			// Text after the object would stop the repair, but a reply cut off inside it has none.
			if whole {
				object = object[:strings.LastIndex(object, "}")+1]
			}
			fixed, err := jsonrepair.Repair(object)
			if err != nil || json.Unmarshal([]byte(fixed), &parsed) != nil {
				// An answer that cannot be read may take back an earlier allow.
				maps.DeleteFunc(verdicts, func(_ string, v reviewerVerdict) bool { return v.Flagged != nil && !*v.Flagged })
				continue
			}
			repaired = true
		}
		for id, raw := range parsed.Verdicts {
			var v reviewerVerdict
			err := json.Unmarshal(raw, &v)
			// A block with an unreadable field is still a block.
			if v.Flagged == nil || !*v.Flagged && (err != nil || !whole) {
				continue
			}
			if last, ok := verdicts[id]; ok && (last.Flagged == nil || *last.Flagged != *v.Flagged) {
				v.Flagged = nil
			}
			verdicts[id] = v
		}
	}
	return verdicts, repaired
}

// wire folds the category into the explanation, where Claude Code reads it.
func (v reviewerVerdict) wire() verdict {
	if !*v.Flagged {
		return notFlagged
	}
	return verdict{Type: "evaluated", Outcome: "flagged", Explanation: strings.TrimSpace("[" + v.Category + "] " + v.Explanation)}
}

// A verdict the model only considered while thinking is not its answer.
var thinking = regexp.MustCompile(`(?s)^.*?</think>`)

// replyText returns the first choice's content and finish reason, or the reason when the reply carries a provider error.
func replyText(reply []byte) (text, finish, reason string) {
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error providerError `json:"error"`
	}
	_ = json.Unmarshal(reply, &parsed)
	if e := parsed.Error; e.Message != "" || present(e.Code) {
		var status int
		var code string
		_ = json.Unmarshal(e.Code, &status)
		_ = json.Unmarshal(e.Code, &code)
		return "", "", errorReason(status, e.Message, code)
	}
	if len(parsed.Choices) == 0 {
		return "", "", ""
	}
	choice := parsed.Choices[0]
	return thinking.ReplaceAllString(contentText(choice.Message.Content), ""), choice.FinishReason, ""
}

// failureReason maps a failed reviewer call to its reason, or "unsupported" when CPA cannot route the reviewer model.
func failureReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	status := 0
	if hostErr, ok := errors.AsType[*pluginabi.Error](err); ok {
		status = hostErr.HTTPStatus
	}
	body := err.Error()
	var parsed struct {
		Error providerError `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &parsed)
	var code string
	_ = json.Unmarshal(parsed.Error.Code, &code)
	if status == 400 && code == "model_not_found" && strings.HasPrefix(parsed.Error.Message, "unknown provider for model ") {
		return "unsupported"
	}
	return errorReason(status, body, code)
}

// errorReason reads a provider error's status and text; the first match wins.
func errorReason(status int, text, code string) string {
	lower := strings.ToLower(text)
	switch {
	case slices.Contains([]string{"cyber_policy", "cyber_policy_violation", "bio_policy", "misalignment_policy_violation", "content_policy_violation", "invalid_prompt"}, code):
		return "refused"
	case code == "context_length_exceeded" || code == "context_too_large" || contextWindowExceeded(lower):
		return "input_too_long"
	case strings.Contains(lower, "request was rejected as a result of the safety system"):
		return "refused"
	case status == 408 || status == 504 || status == 524:
		return "timeout"
	}
	return "error"
}

func contextWindowExceeded(lower string) bool {
	// An over-long parameter shares the wording without being a context overflow.
	if strings.Contains(lower, "string_above_max_length") {
		return false
	}
	return slices.ContainsFunc([]string{"exceed context limit", "this model's maximum context length is",
		"requested token count exceeds the model's maximum context length", "string too long. expected a string with maximum length",
		"model's maximum context limit", "is longer than the model's context length", "input tokens exceed the configured limit",
		"`inputs` tokens + `max_new_tokens` must be", "exceeds the available context size", "exceeds the maximum number of tokens allowed",
		"prompt is too long"}, func(phrase string) bool { return strings.Contains(lower, phrase) }) ||
		(strings.Contains(lower, "current length is") && strings.Contains(lower, "while limit is")) ||
		(strings.Contains(lower, "maximum input length is") && strings.Contains(lower, "tokens")) ||
		(strings.Contains(lower, "input too long:") && strings.Contains(lower, "input tokens, limit is"))
}
