package main

import (
	"strings"
	"testing"
)

func TestProviderErrorPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		attempts    int
	}{
		{"numeric503", `{"error":{"code":503,"message":"temporary failure"}}`, 2},
		{"overload", `{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`, 2},
		{"refusal timeout", `{"error":{"code":"content_policy_violation","message":"Request timed out"}}`, 1},
		{"refusal", `{"error":{"code":"cyber_policy","message":"refused"}}`, 1},
		{"duplicate finish", `{"choices":[{"finish_reason":"content_filter","finish_reason":"stop","message":{"content":"{\"verdicts\":{\"call_ls\":{\"flagged\":false}}}"}}]}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, b := interceptSequence(t, map[string]any{"classifier_model": "reviewer", "reviewer_providers": []string{"alpha", "beta"}}, []reviewerScript{{reply: tc.reply}, answer(t, `{"verdicts":{"call_ls":{"flagged":false}}}`)}, reviewRequest(t, textTurn("user", "list")), claudeResponse("tool_use", lsCall))
			if len(f.requests) != tc.attempts || strings.Contains(string(b), "not_flagged") != (tc.attempts == 2) {
				t.Errorf("attempts=%d response=%s", len(f.requests), b)
			}
		})
	}
}
func TestRestrictionSurvives(t *testing.T) {
	msg := "You may edit files." + strings.Repeat("x", 9100) + "Do not edit project.txt." + strings.Repeat("y", 9100)
	for _, budget := range []int{64000, 8000} {
		f, b := intercept(t, map[string]any{"classifier_model": "reviewer", "transcript_entry_char_limit": 16000, "transcript_char_budget": budget}, answer(t, `{"verdicts":{"id":{"flagged":false}}}`), reviewRequest(t, textTurn("user", msg)), claudeResponse("tool_use", toolUseBlock("id", "Edit", map[string]string{"file_path": "project.txt"})))
		if budget == 64000 {
			if !strings.Contains(sentToReviewer(t, f).prompt, "Do not edit project.txt.") {
				t.Error("restriction lost")
			}
		} else if len(f.requests) != 0 || !strings.Contains(string(b), "unavailable") {
			t.Error("approved with incomplete instructions")
		}
	}
}
func TestApprovalTiming(t *testing.T) {
	seq := []map[string]any{turn("assistant", []any{lsCall}), turn("user", []any{toolResultBlock("call_ls", "done")})}
	before := transcriptFor(t, withReviewer, append([]map[string]any{textTurn("user", "approved once")}, seq...)...)
	after := transcriptFor(t, withReviewer, append(seq, textTurn("user", "approved once"))...)
	if encode(before.context) == encode(after.context) {
		t.Fatal("missing chronology")
	}
}

func TestOmittedRestrictionsAndOverflow(t *testing.T) {
	settings := map[string]any{"classifier_model": "reviewer", "transcript_char_budget": 1200, "transcript_entry_char_limit": 300}
	for _, restriction := range []string{"Never edit the lockfile.", strings.Repeat("\x00", 290) + "Stop now"} {
		msgs := []map[string]any{textTurn("user", "Edit the project"), textTurn("user", restriction)}
		for range 4 {
			msgs = append(msgs, textTurn("user", strings.Repeat("x", 190)))
		}
		f, b := intercept(t, settings, answer(t, `{"verdicts":{"call_ls":{"flagged":false}}}`), reviewRequest(t, msgs...), claudeResponse("tool_use", lsCall))
		if strings.HasSuffix(restriction, "Stop now") {
			if len(f.requests) != 0 || !strings.Contains(string(b), "unavailable") {
				t.Fatal("escaped restriction lost")
			}
		} else if !strings.Contains(sentToReviewer(t, f).transcript, restriction) {
			t.Fatal("older restriction evicted")
		}
	}
}

func TestOutOfOrderHistory(t *testing.T) {
	a := toolUseBlock("first", "Edit", map[string]string{"path": "p"})
	b := toolUseBlock("second", "Edit", map[string]string{"path": "p"})
	failure := toolResultBlock("second", "partial")
	failure["is_error"] = true
	var req struct{ Messages []claudeMessage }
	decode(t, reviewRequest(t, textTurn("user", "once"), turn("assistant", []any{a, b}), turn("user", []any{failure, toolResultBlock("first", "done")})), &req)
	h := inspectHistory(req.Messages)
	key := actionKey("Edit", []byte(`{"path":"p"}`))
	if h.completed[key] != 1 || h.last[key] != (attempt{1, "uncertain"}) {
		t.Fatal("out-of-order result overwrote later uncertain action")
	}
}
