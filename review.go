package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/go-json-experiment/json/jsontext"
	"github.com/kaptinlin/jsonrepair"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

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

// review holds what the review of one request needs. The response adds calls and callbackID.
type review struct {
	cfg        *pluginConfig
	model      string              // classifier_model, or fallback_model once a request has failed
	messages   []map[string]string // the policy, then CLAUDE.md when the session has one
	transcript string
	forwarded  string // user turns from the parent session, in a subagent's review
	context    string
	calls      []*toolUse // every call in the response
	callbackID string     // ties a host call to the client's request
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
		return &review{cfg: cfg, model: cfg.ClassifierModel, messages: messages, transcript: transcript, forwarded: forwarded, context: renderContext(entry.ClassifierContext)}
	}
	return nil
}

// firstKey is random, so a verdict planted in a call cannot name the call and count when the reviewer quotes it.
var firstKey = func() int { return 1000 + rand.IntN(9000) }

// results returns the safeguard_results array.
func (r *review) results(uses []*toolUse, callbackID string) string {
	first := firstKey()
	verdicts := map[string]verdict{}
	var pending []*toolUse
	for _, use := range uses {
		switch {
		// The client reads one verdict per id, so calls that share an id cannot each have their own.
		case slices.ContainsFunc(uses, func(other *toolUse) bool { return other != use && other.ID == use.ID }):
			verdicts[use.ID] = verdict{Type: "unavailable", Reason: "error"}
		case use.reason != "":
			verdicts[use.ID] = verdict{Type: "unavailable", Reason: use.reason}
		case noReviewTools[use.Name]:
			verdicts[use.ID] = notFlagged
		default:
			use.key = strconv.Itoa(first + len(pending))
			pending = append(pending, use)
		}
	}
	r.calls, r.callbackID = uses, callbackID
	status := map[string]any{"type": "available", "tool_uses": verdicts}
	if !r.judge(pending, verdicts) {
		status = map[string]any{"type": "unsupported"}
	}
	return encode([]any{map[string]any{"type": "dangerous_tool_use", "status": status}})
}

// judge adds a verdict for every pending call. It returns false when CPA cannot route any reviewer model.
func (r *review) judge(pending []*toolUse, verdicts map[string]verdict) bool {
	// The pre-screen can only allow, never block.
	screened, reason := r.collect(pending, false)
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
	// Any other failure ends the review, since nothing cancels a further call once the client is gone.
	if reason == "" || reason == "refused" {
		reviewed, reason = r.collect(pending, true)
	}
	// Past the pre-screen, an unroutable model fails this review and not the session.
	if reason == "" || reason == "unsupported" || reason == "canceled" {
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

// collect asks one stage for a usable verdict on every call. It returns the verdicts by id and why it stopped early, if it
// did. Retrying the same model after any error but a timeout is up to CPA.
func (r *review) collect(uses []*toolUse, full bool) (map[string]reviewerVerdict, string) {
	prompt, effort := preScreenPrompt, r.cfg.PreScreenEffort
	if full {
		prompt, effort = fullReviewPrompt, r.cfg.FullReviewEffort
	}
	verdicts := map[string]reviewerVerdict{}
	uses = slices.Clone(uses)
	request := prompt
	var replies map[string]reviewerVerdict
	var text, reason, failed string
	for try := 0; try < r.cfg.ReviewerMaxTries && len(uses) > 0; try++ {
		replies, text, reason = r.ask(uses, full, request, effort)
		// Nothing cancels a further call once the client is gone, so a canceled request does not go to the fallback.
		if fallback := r.cfg.FallbackModel; reason != "" && reason != "canceled" && fallback != "" && r.model != fallback {
			r.model, failed = fallback, reason
			continue
		}
		// The full review reasons before it answers, so its first request gets a second try after a timeout.
		if reason == "timeout" && full && try == 0 {
			continue
		}
		// An unroutable fallback alone must not turn reviews off, so the first failure stands.
		if reason == "unsupported" && failed != "" {
			reason = failed
		}
		if reason != "" {
			break
		}
		// Prose around an allow puts it in doubt, so the pre-screen leaves that reply's calls to the full review.
		doubted := !full && !bare(text)
		uses = slices.DeleteFunc(uses, func(use *toolUse) bool {
			v := replies[use.key]
			if v.usable(full) && !doubted {
				verdicts[use.ID] = v
			}
			return v.usable(full)
		})
		request = reAskPrompt + "\n\n" + prompt
	}
	return verdicts, reason
}

// bare reports whether the whole reply repairs to an object with one key. After a missing brace, prose becomes another key.
func bare(text string) bool {
	var whole map[string]json.RawMessage
	fixed, err := jsonrepair.Repair(text)
	return err == nil && json.Unmarshal([]byte(fixed), &whole) == nil && len(whole) == 1
}

// ask makes one reviewer call and returns its verdicts by key and its text, or the reason there are none.
func (r *review) ask(uses []*toolUse, full bool, prompt, effort string) (map[string]reviewerVerdict, string, string) {
	type outcome struct {
		body []byte
		err  error
	}
	model, body := r.model, r.requestBody(uses, prompt, effort)
	// The plugin cannot cancel a model call, so the buffer lets one that outlives its timeout end on its own.
	done := make(chan outcome, 1)
	go func() {
		reply, err := r.call(model, body)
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
	replies, malformed := parseVerdicts(text, full, finish != "length" && finish != "content_filter")
	if finish == "content_filter" && len(replies) == 0 {
		reason = "refused"
	}
	if reason != "" {
		r.logWarning("auto mode reviewer gave no verdicts: "+reason, o.err, o.body)
		return nil, "", reason
	}
	if malformed || slices.ContainsFunc(uses, func(use *toolUse) bool { return !replies[use.key].usable(full) }) {
		r.logWarning("auto mode reviewer reply was malformed", nil, o.body)
	}
	return replies, text, ""
}

// CPA prints only the fields it knows, so the status and reply go in the message, quoted to keep one log line.
func (r *review) logWarning(message string, err error, reply []byte) {
	fields := map[string]any{"model": r.model}
	if hostErr, ok := errors.AsType[*pluginabi.Error](err); ok {
		message += fmt.Sprintf(" status=%d", hostErr.HTTPStatus)
	}
	if err != nil {
		fields["error"] = encode(err.Error())
	} else {
		message += " reply=" + encode(string(reply))
	}
	_, _ = callHost(pluginabi.MethodHostLog, map[string]any{"host_callback_id": r.callbackID, "level": "warn", "message": message, "fields": fields})
}

// What changes between requests goes last, so the provider can reuse its cache of the rest.
func (r *review) requestBody(uses []*toolUse, prompt, effort string) []byte {
	var b strings.Builder
	b.WriteString("<transcript>\n" + r.transcript)
	// A decided call stays, without its id, since a pending one can depend on it. A hidden one goes, as in the history.
	for _, use := range r.calls {
		entry := callEntry(use.Name, use.Input)
		if slices.Contains(uses, use) {
			entry["id"] = use.key
		} else if hiddenTools[use.Name] {
			continue
		}
		b.WriteString(line(entry))
	}
	b.WriteString("</transcript>\n" + r.forwarded + "\nSession context: " + r.context + "\n\n" + prompt)
	request := map[string]any{
		"model":      r.model,
		"messages":   append(slices.Clone(r.messages), map[string]string{"role": "user", "content": b.String()}),
		"max_tokens": reviewerMaxTokens,
	}
	if effort != "" {
		request["reasoning_effort"] = effort
	}
	return []byte(encode(request))
}

func (r *review) call(model string, body []byte) ([]byte, error) {
	raw, err := callHost(pluginabi.MethodHostModelExecute, struct {
		pluginapi.HostModelExecutionRequest
		HostCallbackID string `json:"host_callback_id,omitempty"`
	}{pluginapi.HostModelExecutionRequest{EntryProtocol: "openai", ExitProtocol: "openai", Model: model, Body: body}, r.callbackID})
	if err != nil {
		return nil, err
	}
	var resp pluginapi.HostModelExecutionResponse
	err = json.Unmarshal(raw, &resp)
	return resp.Body, err
}

var verdictsKey = regexp.MustCompile(`[{,]\s*\W?verdicts\W?\s*:\s*{`)

// parseVerdicts reads every verdicts object in the reply, repairing malformed JSON. An allow does not count where a
// block may have been lost, as in a reply that was cut off or refused. A call left with both answers gets no verdict.
func parseVerdicts(text string, full, whole bool) (map[string]reviewerVerdict, bool) {
	verdicts, allows := map[string]reviewerVerdict{}, map[string]bool{}
	malformed, doubtful := false, !whole
	for _, rest := range verdictsKey.Split(text, -1)[1:] {
		object := `{"verdicts":{` + rest
		var parsed struct {
			Verdicts map[string]json.RawMessage `json:"verdicts"`
		}
		// The decoder stops where the object ends, whatever text follows.
		err := json.NewDecoder(strings.NewReader(object)).Decode(&parsed)
		if err != nil {
			malformed = true
			// Text after the object would stop the repair, but a reply cut off inside it has none.
			if whole {
				object = object[:strings.LastIndex(object, "}")+1]
			}
			if object, err = jsonrepair.Repair(object); err == nil {
				err = json.Unmarshal([]byte(object), &parsed)
			}
		}
		if err == nil {
			// A key given twice decodes to its last value, so an allow could replace a block. ReadValue fails on such a key.
			// The decoder reads "Flagged" and "\u0046lagged" as flagged and accepts invalid UTF-8, so the check does too.
			value, _ := jsontext.NewDecoder(strings.NewReader(object), jsontext.AllowInvalidUTF8(true)).ReadValue()
			value, _ = jsontext.AppendFormat(nil, value, jsontext.AllowInvalidUTF8(true))
			_, err = jsontext.NewDecoder(strings.NewReader(strings.ToLower(string(value)))).ReadValue()
		}
		if err != nil {
			// The object may have held a block for any call, so no allow in this reply counts.
			malformed, doubtful = true, true
		}
		for key, raw := range parsed.Verdicts {
			var v reviewerVerdict
			entry := any(&v)
			if !full {
				// The pre-screen's entry is the flag itself.
				entry = &v.Flagged
			}
			err := json.Unmarshal(raw, entry)
			if v.Flagged != nil && *v.Flagged {
				// A block with an unreadable field is still a block.
				verdicts[key] = v
			} else if allow, seen := allows[key]; allow || !seen {
				// An entry that cannot be read may be a block, so it voids the call's allows.
				allows[key] = v.Flagged != nil && err == nil
			}
		}
	}
	for key, allow := range allows {
		if !allow || doubtful {
			continue
		}
		if _, blocked := verdicts[key]; blocked {
			delete(verdicts, key)
		} else {
			verdicts[key] = reviewerVerdict{Flagged: new(false)}
		}
	}
	return verdicts, malformed
}

// usable reports whether the stage can take v as its answer. Only the full review is asked for a category.
func (v reviewerVerdict) usable(full bool) bool {
	return v.Flagged != nil && (!full || !*v.Flagged || slices.Contains(categories, v.Category))
}

// wire folds the category into the explanation, where Claude Code reads it.
func (v reviewerVerdict) wire() verdict {
	if !*v.Flagged {
		return notFlagged
	}
	return verdict{Type: "evaluated", Outcome: "flagged", Explanation: strings.TrimSpace("[" + v.Category + "] " + v.Explanation)}
}

type providerError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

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
	if e := parsed.Error; e.Message != "" || len(e.Code) > 0 && string(e.Code) != "null" {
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
	text = contentText(choice.Message.Content)
	// A verdict the model only considered while thinking is not its answer.
	if _, answer, found := strings.Cut(text, "</think>"); found {
		text = answer
	}
	return text, choice.FinishReason, ""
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

// errorReason maps a provider error to a reason. A code or a known phrase says more than the status, so they come first.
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
	case status == 499:
		// CPA returns 499 once the client is gone.
		return "canceled"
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
