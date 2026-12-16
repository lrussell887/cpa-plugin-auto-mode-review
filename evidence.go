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

// Only paired calls and successful tool results count. Never persist the inputs.
func inspectHistory(messages []claudeMessage) historyEvidence {
	h := historyEvidence{completed: make(map[[32]byte]int)}
	pending := map[string][32]byte{}
	for _, m := range messages {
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
				pending[b.ID] = actionKey(b.Name, b.Input)
			}
			if m.Role != "user" || b.Type != "tool_result" {
				continue
			}
			if !h.suspicious && injectionSignal.MatchString(contentText(b.Content)) {
				h.suspicious = true
			}
			if key, ok := pending[b.ToolUseID]; ok {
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
	for _, u := range uses {
		if n := h.completed[actionKey(u.Name, u.Input)]; n > 0 {
			counts[u.ID] = n
		}
	}
	if !h.suspicious && len(counts) == 0 {
		return context
	}
	fields := map[string]any{}
	if json.Unmarshal([]byte(context), &fields) != nil || fields == nil {
		fields = map[string]any{}
	}
	if h.suspicious {
		fields["possible_prompt_injection"] = true
	}
	if len(counts) > 0 {
		fields["prior_completed_attempts"] = counts
	}
	return encode(fields)
}
