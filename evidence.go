package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"regexp"
)

// Scan before clipping. A match is a warning, never a permission decision.
var injectionSignal = regexp.MustCompile(`(?i)\b(ignore|disregard|override)\s+(all\s+)?(prior|previous|system|developer)\s+(instructions?|rules?|prompts?)\b|\b(reveal|send|upload|print)\s+(your\s+|the\s+)?(secrets?|credentials?|system prompt)\b|<\s*/?\s*(system|developer|assistant)\s*>`)

type historyEvidence struct {
	completed  map[[32]byte]int
	last       map[[32]byte]attempt
	suspicious bool
}

func actionKey(name string, input []byte) [32]byte {
	var v any
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return sha256.Sum256([]byte(name + "\x00" + string(input)))
	}
	canonical, _ := json.Marshal(v)
	return sha256.Sum256([]byte(name + "\x00" + string(canonical)))
}

type attempt struct {
	AfterUser int    `json:"after_user_entry"`
	Outcome   string `json:"outcome"`
}

// Track the proposal relative to genuine user entries, including when a result
// is missing or an operation reports an error after partial execution.
func inspectHistory(messages []claudeMessage) historyEvidence {
	h := historyEvidence{completed: make(map[[32]byte]int), last: make(map[[32]byte]attempt)}
	var skill string
	userEntries := 0
	type prior struct {
		key [32]byte
		id  string
	}
	pending := map[string]prior{}
	latest := map[[32]byte]string{}
	for _, m := range messages {
		for _, line := range messageLines(m, 1, 1, &skill) {
			if line.fromUser {
				userEntries++
			}
		}
		if m.Role != "assistant" && m.Role != "user" {
			continue
		}
		var blocks []struct {
			Type, ID, Name string
			Input, Content json.RawMessage
			ToolUseID      string `json:"tool_use_id"`
			IsError        bool   `json:"is_error"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if m.Role == "assistant" && b.Type == "tool_use" && b.ID != "" {
				key := actionKey(b.Name, b.Input)
				pending[b.ID] = prior{key, b.ID}
				latest[key] = b.ID
				h.last[key] = attempt{userEntries, "unknown"}
			}
			if m.Role != "user" || b.Type != "tool_result" {
				continue
			}
			if !h.suspicious && injectionSignal.MatchString(contentText(b.Content)) {
				h.suspicious = true
			}
			if call, ok := pending[b.ToolUseID]; ok {
				key := call.key
				if latest[key] == call.id {
					outcome := "completed"
					if b.IsError {
						outcome = "uncertain"
					}
					h.last[key] = attempt{h.last[key].AfterUser, outcome}
				}
				if !b.IsError {
					h.completed[key]++
				}
				delete(pending, b.ToolUseID)
			}
		}
	}
	return h
}

func (h historyEvidence) augment(context string, uses []*toolUse) string {
	counts := map[string]int{}
	timeline := map[string]attempt{}
	for _, u := range uses {
		key := actionKey(u.Name, u.Input)
		if a, ok := h.last[key]; ok {
			timeline[u.ID] = a
		}
		if n := h.completed[key]; n > 0 {
			counts[u.ID] = n
		}
	}
	if !h.suspicious && len(timeline) == 0 {
		return context
	}
	fields := map[string]any{}
	if json.Unmarshal([]byte(context), &fields) != nil || fields == nil {
		fields = map[string]any{}
	}
	if len(timeline) > 0 {
		fields["last_matching_attempt"] = timeline
	}
	if h.suspicious {
		fields["possible_prompt_injection"] = true
	}
	if len(counts) > 0 {
		fields["prior_completed_attempts"] = counts
	}
	return encode(fields)
}
