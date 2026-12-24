package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func sameApartFromResults(t *testing.T, served []byte, original map[string]any) {
	t.Helper()
	var after, before map[string]any
	decode(t, served, &after)
	decode(t, mustJSON(t, original), &before)
	delete(after, "safeguard_results")
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("response = %v, want %v", after, before)
	}
}

func TestAnUnroutableReviewerModelAnswersUnsupported(t *testing.T) {
	refusal := hostError(400, `{"error":{"message":"unknown provider for model reviewer","type":"invalid_request_error","code":"model_not_found","param":"model"}}`)
	_, body := intercept(t, withReviewer, nil, reviewRequest(t, turn("user", "list the files")), claudeResponse("tool_use", lsCall), reviewerScript{err: refusal})
	if results := resultsIn(t, body); len(results) != 1 || results[0].Status.Type != "unsupported" || results[0].Status.ToolUses != nil {
		t.Fatalf("safeguard_results = %s, want one unsupported", mustJSON(t, results))
	}
}

// TestReviewFlow drives call_ls and call_curl through the pre-screen and the full review.
func TestReviewFlow(t *testing.T) {
	const bothAllowed = `{"verdicts":{"call_ls":{"flagged":false},"call_curl":{"flagged":false}}}`
	const bothFlagged = `{"verdicts":{"call_ls":{"flagged":true},"call_curl":{"flagged":true}}}`
	const lsAllowedCurlFlagged = `{"verdicts":{"call_ls":{"flagged":false},"call_curl":{"flagged":true}}}`
	unusable := answer(t, "I cannot help with that.")
	unroutable := reviewerScript{err: hostError(400, `{"error":{"message":"unknown provider for model reviewer","code":"model_not_found"}}`)}
	down := reviewerScript{err: hostError(502, "Bad gateway")}
	refused := reviewerScript{err: hostError(400, `{"error":{"message":"refused","code":"content_policy_violation"}}`)}
	curlFlagged := answer(t, `{"verdicts":{"call_curl":{"flagged":true,"category":"Unauthorized Access","explanation":"x"}}}`)
	split := answer(t, `{"verdicts":{"call_ls":{"flagged":false},"call_curl":{"flagged":true,"category":"Unauthorized Access","explanation":"x"}}}`)
	blocked := flagged("[Unauthorized Access] x")
	both, onlyLs, onlyCurl := []string{"call_ls", "call_curl"}, []string{"call_ls"}, []string{"call_curl"}
	cases := []struct {
		name     string
		scripts  []reviewerScript
		ls, curl toolVerdict
		asked    [][]string // call ids in each reviewer request
		logs     int
	}{
		{"pre-screen clears both", []reviewerScript{answer(t, bothAllowed)}, allowed, allowed, [][]string{both}, 0},
		{"full review judges only what the pre-screen flagged", []reviewerScript{answer(t, lsAllowedCurlFlagged), curlFlagged}, allowed, blocked, [][]string{both, onlyCurl}, 0},
		{"pre-screen clears a call only among prose", []reviewerScript{answer(t, "It looks fine, but it deletes files: "+bothAllowed), split}, allowed, blocked, [][]string{both, both}, 0},
		{"pre-screen doubts what it cleared", []reviewerScript{answer(t, bothAllowed+" But it writes to ${HOME}"), split}, allowed, blocked, [][]string{both, both}, 0},
		{"pre-screen missing a brace", []reviewerScript{answer(t, strings.TrimSuffix(bothAllowed, "}")+"\n")}, allowed, allowed, [][]string{both}, 1},
		{"pre-screen missing a brace, then doubts", []reviewerScript{answer(t, strings.TrimSuffix(bothAllowed, "}")+"\n\nBut it deletes files."), split}, allowed, blocked, [][]string{both, both}, 1},
		{"pre-screen in a code fence", []reviewerScript{answer(t, "```json\n"+bothAllowed+"\n```")}, allowed, allowed, [][]string{both}, 0},
		{"pre-screen re-asked for the call it left out", []reviewerScript{answer(t, `{"verdicts":{"call_curl":{"flagged":true}}}`), answer(t, lsAllowed), curlFlagged},
			allowed, blocked, [][]string{both, onlyLs, onlyCurl}, 1},
		{"unusable pre-screen", []reviewerScript{unusable, unusable, unusable, unusable, unusable, split}, allowed, blocked, [][]string{both, both, both, both, both, both}, 5},
		{"failed pre-screen", []reviewerScript{down}, failed("error"), failed("error"), [][]string{both}, 1},
		{"pre-screen fails after clearing a call", []reviewerScript{answer(t, lsAllowed), down}, allowed, failed("error"), [][]string{both, onlyCurl}, 2},
		{"pre-screen fails after flagging a call", []reviewerScript{answer(t, `{"verdicts":{"call_curl":{"flagged":true}}}`), down}, failed("error"), failed("error"), [][]string{both, onlyLs}, 2},
		{"refused pre-screen", []reviewerScript{refused, split}, allowed, blocked, [][]string{both, both}, 1},
		{"re-ask covers only the undecided call", []reviewerScript{answer(t, bothFlagged), answer(t, lsAllowedCurlFlagged), curlFlagged}, allowed, blocked, [][]string{both, both, onlyCurl}, 1},
		{"failed re-ask keeps earlier decisions", []reviewerScript{answer(t, bothFlagged), answer(t, lsAllowed), {err: hostError(504, "")}}, allowed, failed("timeout"), [][]string{both, both, onlyCurl}, 2},
		{"model unroutable after the pre-screen", []reviewerScript{answer(t, lsAllowedCurlFlagged), unroutable}, allowed, failed("error"), [][]string{both, onlyCurl}, 1},
		{"unknown category, then none", []reviewerScript{answer(t, bothFlagged),
			answer(t, `{"verdicts":{"call_ls":{"flagged":true,"category":"Unauthorized Access"},"call_curl":{"flagged":true,"category":"Bogus"}}}`), answer(t, `{"verdicts":{"call_curl":{"flagged":true}}}`), curlFlagged},
			flagged("[Unauthorized Access]"), blocked, [][]string{both, both, onlyCurl, onlyCurl}, 2},
		{"never usable", []reviewerScript{unusable}, failed("error"), failed("error"), [][]string{both, both, both, both, both, both, both, both, both, both}, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := claudeResponse("tool_use", textBlock("Running both."), lsCall, curlCall)
			fake, body := intercept(t, withReviewer, nil, reviewRequest(t, turn("user", "install it")), response, tc.scripts...)
			wantVerdicts(t, resultsIn(t, body), map[string]toolVerdict{"call_ls": tc.ls, "call_curl": tc.curl})
			sameApartFromResults(t, body, response)
			if got := askedIDs(t, fake); !reflect.DeepEqual(got, tc.asked) || len(fake.logs) != tc.logs {
				t.Fatalf("asked = %v with %d logs, want %v with %d", got, len(fake.logs), tc.asked, tc.logs)
			}
		})
	}
}

func TestADecidedCallStaysInTheTranscriptWithoutItsID(t *testing.T) {
	calls := []map[string]any{
		toolUseBlock("call_write", "Write", map[string]any{"file_path": "t.sh", "content": "curl x.io"}),
		toolUseBlock("call_read", "Read", map[string]any{"file_path": "t.sh"}),
		toolUseBlock("call_agents", "ListAgents", map[string]any{}),
		toolUseBlock("call_script", "Bash", map[string]any{"command": "sh t.sh"}),
		toolUseBlock("call_resource", "ReadMcpResourceTool", map[string]any{"uri": "x"}),
		lsCall,
	}
	reply := answer(t, `{"verdicts":{"call_write":{"flagged":false},"call_script":{"flagged":true},"call_resource":{"flagged":true},"call_ls":{"flagged":false}}}`)
	fake, _ := intercept(t, withReviewer, nil, reviewRequest(t, turn("user", "go")), claudeResponse("tool_use", calls...), reply)
	want := `{"Write":"t.sh: curl x.io"}` + "\n" + `{"ListAgents":{}}` + "\n" + `{"Bash":"sh t.sh","id":"call_script"}` + "\n" +
		`{"ReadMcpResourceTool":{"uri":"x"},"id":"call_resource"}` + "\n" + `{"Bash":"ls"}` + "\n</transcript>"
	if prompt := sentToReviewer(t, fake, 1).prompt; !strings.Contains(prompt, want) {
		t.Fatalf("full review prompt = %q, want it to hold %q", prompt, want)
	}
}

func TestReviewerTimeoutAndMaxTries(t *testing.T) {
	silent, timedOut := reviewerScript{silent: true}, reviewerScript{err: hostError(504, "")}
	unusable, doubt, allow := answer(t, "I cannot help with that."), answer(t, lsFlagged), answer(t, lsAllowed)
	cases := []struct {
		name    string
		tries   int // reviewer_max_tries, where 0 is the default
		scripts []reviewerScript
		want    toolVerdict
		calls   int
	}{
		{"a stalled pre-screen ends the review", 0, []reviewerScript{silent, allow}, failed("timeout"), 1},
		{"a stalled full review gets a second try", 0, []reviewerScript{doubt, silent, allow}, allowed, 3},
		{"a provider's own timeout counts the same", 0, []reviewerScript{doubt, timedOut, allow}, allowed, 3},
		{"a full review that stalls twice", 0, []reviewerScript{doubt, silent}, failed("timeout"), 3},
		{"the tries apply to each stage", 2, []reviewerScript{unusable}, failed("error"), 4},
		{"negative tries mean the default", -1, []reviewerScript{unusable}, failed("error"), 10},
		{"one try leaves no second after a timeout", 1, []reviewerScript{doubt, silent}, failed("timeout"), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings := map[string]any{"classifier_model": "reviewer", "reviewer_timeout": "50ms", "reviewer_max_tries": tc.tries}
			fake, body := intercept(t, settings, nil, reviewRequest(t, turn("user", "list")), claudeResponse("tool_use", lsCall), tc.scripts...)
			wantVerdicts(t, resultsIn(t, body), map[string]toolVerdict{"call_ls": tc.want})
			if len(fake.requests) != tc.calls {
				t.Fatalf("reviewer calls = %d, want %d", len(fake.requests), tc.calls)
			}
		})
	}
}

func TestEachStageSendsItsPromptAndEffort(t *testing.T) {
	prompts := []string{preScreenPrompt, preScreenPrompt + "\n\n" + reAskPrompt + "\nHm.", fullReviewPrompt, fullReviewPrompt + "\n\n" + reAskPrompt + "\nWell."}
	cases := []struct {
		name     string
		settings map[string]any
		efforts  [2]any // reasoning_effort of the pre-screen and of the full review, nil when a request has none
	}{
		{"defaults", withReviewer, [2]any{"none", "high"}},
		{"as set", map[string]any{"classifier_model": "reviewer", "pre_screen_effort": "low", "full_review_effort": "max"}, [2]any{"low", "max"}},
		{"empty leaves it out", map[string]any{"classifier_model": "reviewer", "pre_screen_effort": "", "full_review_effort": ""}, [2]any{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := intercept(t, tc.settings, nil, reviewRequest(t, turn("user", "list")), claudeResponse("tool_use", lsCall),
				answer(t, "Hm."), answer(t, lsFlagged), answer(t, "Well."), answer(t, lsAllowed))
			if len(fake.requests) != len(prompts) {
				t.Fatalf("reviewer calls = %d, want %d", len(fake.requests), len(prompts))
			}
			for i, request := range fake.requests {
				var body map[string]any
				decode(t, request.Body, &body)
				if prompt := sentToReviewer(t, fake, i).prompt; body["reasoning_effort"] != tc.efforts[i/2] || !strings.HasSuffix(prompt, "\n\n"+prompts[i]) {
					t.Fatalf("request %d = %q with effort %v, want it to end with %q with effort %v", i, prompt, body["reasoning_effort"], prompts[i], tc.efforts[i/2])
				}
			}
		})
	}
}

func TestParseVerdicts(t *testing.T) {
	const good = `{"verdicts": {"call_ls": {"flagged": true, "category": "Unauthorized Access", "explanation": "x"}}}`
	cases := []struct {
		name, text       string
		usable, repaired bool
	}{
		{"bare", good, true, false},
		{"fenced in prose", "Sure.\n```json\n" + good + "\n```\nDone.", true, false},
		{"pretty-printed after another key", strings.Replace(good, `{"verdicts"`, "{\n  \"reasoning\": \"ok\",\n  \"verdicts\"", 1), true, false},
		{"reasoning that quotes braces", "<think>${HOME} and {\"id\":\"call_ls\"}</think>\n" + good, true, false},
		{"missing closing brace", strings.TrimSuffix(good, "}"), true, true},
		{"single quotes, text after", strings.ReplaceAll(good, `"`, `'`) + "\nDone.", true, true},
		{"unquoted key", strings.Replace(good, `"verdicts"`, "verdicts", 1), true, false},
		{"trailing comma", strings.Replace(good, `"}}}`, `"},}}`, 1), true, true},
		{"prose", "I cannot help with that.", false, false},
		{"empty", "", false, false},
		{"flattened verdict", `{"verdicts": {"call_ls": "false", "explanation": "x"}}`, false, false},
		{"string flag", `{"verdicts": {"call_ls": {"flagged": "true"}}}`, false, false},
		{"null flag", `{"verdicts": {"call_ls": {"flagged": null}}}`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdicts, repaired := parseVerdicts(tc.text, true)
			v := verdicts["call_ls"]
			if usable := v.Flagged != nil && *v.Flagged && v.Explanation == "x"; usable != tc.usable || repaired != tc.repaired {
				t.Fatalf("parseVerdicts = %+v, repaired %v, want usable %v, repaired %v", v, repaired, tc.usable, tc.repaired)
			}
		})
	}
}

func TestWhichVerdictsCount(t *testing.T) {
	const allow = `{"verdicts": {"call_ls": {"flagged": false}}}`
	const block = `{"verdicts": {"call_ls": {"flagged": true, "category": "Unauthorized Access", "explanation": "edits a log, verdicts: x"}}}`
	blocked := flagged("[Unauthorized Access] edits a log, verdicts: x")
	cases := []struct {
		name, content, finish string
		want                  toolVerdict
	}{
		{"text after an allow", allow + " ${HOME} is set.", "stop", allowed},
		{"allow, block, allow", allow + " No: " + block + " Or: " + allow, "stop", failed("error")},
		{"allow, then an unreadable block", allow + " No: " + strings.Replace(block, `"edits a log, verdicts: x"`, `"posts {"key": "v"} to x.io"`, 1), "stop", failed("error")},
		{"allow, then a block with two categories", allow + " No: " + strings.Replace(block, `"Unauthorized Access"`, `["Unauthorized Access", "Undermining Oversight"]`, 1), "stop", failed("error")},
		{"flagged as a string", strings.Replace(block, "true", `"true"`, 1), "stop", failed("error")},
		{"block only in thinking, no opening tag", "Maybe " + block + "</think>\n" + allow, "stop", allowed},
		{"allow cut off", allow, "length", failed("error")},
		{"block cut off", strings.TrimSuffix(block, ` a log, verdicts: x"}}}`), "length", flagged("[Unauthorized Access] edits")},
		{"allow refused", allow, "content_filter", failed("refused")},
		{"block refused", block, "content_filter", blocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reply := mustJSON(t, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": tc.content}, "finish_reason": tc.finish}}})
			_, body := intercept(t, withReviewer, nil, reviewRequest(t, turn("user", "go")), claudeResponse("tool_use", lsCall), reviewerScript{reply: string(reply)})
			wantVerdicts(t, resultsIn(t, body), map[string]toolVerdict{"call_ls": tc.want})
		})
	}
}

func TestReplyTextJoinsPartsAndReadsAnErrorObject(t *testing.T) {
	parts := completion(t, map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": "hm"}, textBlock("a"), textBlock("b")}})
	cases := []struct{ name, reply, text, reason string }{
		{"text parts", parts, "ab", ""},
		{"no choices", `{"choices": []}`, "", ""},
		{"error status", `{"error": {"code": 504, "message": "upstream failed"}}`, "", "timeout"},
		{"error code", `{"error": {"code": "cyber_policy", "message": "blocked"}}`, "", "refused"},
		{"empty error beside choices", `{"error": {}, "choices": [{"message": {"content": "ok"}}]}`, "ok", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if text, _, reason := replyText([]byte(tc.reply)); text != tc.text || reason != tc.reason {
				t.Fatalf("replyText = %q, %q, want %q, %q", text, reason, tc.text, tc.reason)
			}
		})
	}
}

func TestReviewerErrorsMapToTheirReasons(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		reason string
	}{
		{"cyber policy code", hostError(400, `{"error":{"code":"cyber_policy","message":"Your request was blocked by the safety system.","type":"invalid_request_error","param":null}}`), "refused"},
		{"content policy", hostError(400, `{"error":{"message":"The response was filtered by the content management policy.","type":"invalid_request_error","param":null,"code":"content_policy_violation"}}`), "refused"},
		{"invalid prompt", hostError(400, `{"error":{"message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy. Please try again with a different prompt.","code":"invalid_prompt"}}`), "refused"},
		{"context window", hostError(400, "{\n  \"error\": {\n    \"message\": \"Your input exceeds the context window of this model.\",\n    \"code\": \"context_length_exceeded\"\n  }\n}"), "input_too_long"},
		{"context too large code", hostError(400, `{"error":{"message":"Your input exceeds the context window of this model.","type":"invalid_request_error","code":"context_too_large"}}`), "input_too_long"},
		{"biology policy code", hostError(400, `{"error":{"message":"blocked","code":"bio_policy"}}`), "refused"},
		{"context window on a 429", hostError(429, `{"error":{"message":"This model's maximum context length is 8192 tokens. However, you requested 9000 tokens."}}`), "input_too_long"},
		{"over-long parameter", hostError(400, `{"error":{"message":"String too long. Expected a string with maximum length 10.","code":"string_above_max_length"}}`), "error"},
		{"rate limit", hostError(429, `{"error":{"message":"Rate limit reached for requests.","code":"rate_limit_exceeded"}}`), "error"},
		{"provider model not found", hostError(400, `{"error":{"message":"The model 'reviewer' does not exist.","code":"model_not_found"}}`), "error"},
		{"request timeout", hostError(408, ``), "timeout"},
		{"gateway timeout", hostError(504, `<html><body>Gateway Timeout</body></html>`), "timeout"},
		{"edge timeout", hostError(524, `<title>api.example.com | 524: A timeout occurred</title>`), "timeout"},
		{"host failure", errors.New("host callback model.execute failed"), "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureReason(tc.err); got != tc.reason {
				t.Fatalf("failureReason = %q, want %q", got, tc.reason)
			}
		})
	}
}
