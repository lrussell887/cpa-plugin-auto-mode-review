package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/MoeForge/moego/json"
)

var contextKeys = []string{"v", "permission_mode", "platform", "live_cwd", "home_dir", "trusted_directories", "rules", "classify_all_shell", "git_state"}

// Claude Code opens the summary it writes at a compaction with this.
const compactionOpening = "This session is being continued from a previous conversation"

// Claude Code opens the result of a call the user rejected with this.
const rejectionOpening = "The user doesn't want to proceed with this tool use."

// Claude Code repeats an approved plan under this as user text, though Claude wrote it.
const planOpening = "[Plan written by Claude and approved by user]"

// Claude Code opens the reminder that holds CLAUDE.md with this.
const claudeMdOpening = "<system-reminder>\nCodebase and user instructions are shown below"

type gitSnapshot struct {
	GitState struct {
		Visibility struct {
			Remotes json.RawMessage `json:"remotes"`
		} `json:"visibility"`
	} `json:"git_state"`
}

// renderContext keeps the session facts the policy reads. auto_mode is omitted because it is spliced into the policy.
func renderContext(raw json.RawMessage, compacted bool) string {
	var fields map[string]json.RawMessage
	var now struct {
		gitSnapshot
		Prior []struct {
			Context gitSnapshot `json:"context"`
		} `json:"prior_turn_context"`
	}
	_ = json.Unmarshal(raw, &fields)
	_ = json.Unmarshal(raw, &now)
	selected := map[string]json.RawMessage{}
	for _, key := range contextKeys {
		if value, ok := fields[key]; ok {
			selected[key] = value
		}
	}
	// The earliest snapshot, because the agent may have added or repointed remotes since. A compaction drops the
	// session's start, leaving the first snapshot after it.
	start, key := now.gitSnapshot, "session_start_remotes"
	if len(now.Prior) > 0 {
		start = now.Prior[0].Context
	}
	if compacted {
		key = "remotes_at_compaction"
	}
	selected[key] = start.GitState.Visibility.Remotes
	return encode(selected)
}

// renderTranscript keeps the user's words and the agent's calls, and returns CLAUDE.md apart from them. Assistant prose
// and every other tool result are dropped, so neither can argue with the reviewer.
func renderTranscript(messages []claudeMessage, classifierContext json.RawMessage, fromAgent bool) (transcript, claudeMd string, compacted bool) {
	var session struct {
		RefusedCalls    []string                                  `json:"refused_calls"`
		SystemReminders []struct{ ID, Provenance, Author string } `json:"system_reminders"`
		TextProvenance  struct {
			Typed        []string `json:"typed"`
			Commands     []string `json:"commands"`
			Instructions []string `json:"instructions"`
			Authors      []struct {
				ID, Author string
				From, To   int
			} `json:"authors"`
		} `json:"text_provenance"`
	}
	_ = json.Unmarshal(classifierContext, &session)
	typed := append(session.TextProvenance.Typed, session.TextProvenance.Commands...)
	// A skill's body or a scheduled prompt is user text with another author. "pressed" is the user's own choice, such as
	// approving a blocked call. A mark with a range covers only part of a text.
	notUsers := map[string]bool{}
	for _, text := range session.TextProvenance.Authors {
		notUsers[text.ID] = text.Author != "typed" && text.Author != "pressed" && text.From == 0 && text.To == 0
	}
	// Claude Code copies the parent session's user turns into a subagent's request as reminders with an id.
	forwarded := map[string]string{}
	for _, reminder := range session.SystemReminders {
		if reminder.Provenance == "forwarded_turn" {
			forwarded[`<system-reminder id="`+reminder.ID+`">`] = reminder.Author
		}
	}
	rejected := map[string]bool{}
	total, seen := map[userText]int{}, map[userText]int{}
	lastCall := ""
	for _, message := range messages {
		for _, block := range contentBlocks(message.Content) {
			switch {
			case message.Role == "user" && block.Type == "text":
				total[userText{lastCall, block.Text}]++
			case block.Type == "tool_use":
				lastCall = block.ID
			case block.IsError && strings.HasPrefix(contentText(block.Content), rejectionOpening):
				rejected[block.ToolUseID] = true
			}
		}
	}
	var b strings.Builder
	listed := session.TextProvenance.Instructions
	questions := map[string]bool{}
	lastCall = ""
	for i, message := range messages {
		for _, block := range contentBlocks(message.Content) {
			switch {
			case message.Role == "user" && block.Type == "text":
				opening, _, _ := strings.Cut(block.Text, "\n")
				text := userText{lastCall, block.Text}
				id := text.provenanceID(seen[text], total[text])
				seen[text]++
				key := "user"
				switch author, isForwarded := forwarded[opening]; {
				case isForwarded:
					if author != "session-user" {
						key = "forwarded"
					}
				// Auto memory and files edited since the last run come as reminders of their own, so all listed ones are kept.
				// Older versions send no list, and there only the first in the first message is safe from a copy.
				case slices.Contains(listed, id), listed == nil && !fromAgent && i == 0 && claudeMd == "" && strings.HasPrefix(block.Text, claudeMdOpening):
					claudeMd += strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(block.Text), "<system-reminder>"), "</system-reminder>")
					continue
				case strings.HasPrefix(strings.TrimSpace(opening), "<system-reminder"), opening == planOpening:
					continue
				case strings.HasPrefix(opening, compactionOpening):
					compacted = true
					key = "compaction_summary"
				case fromAgent && !slices.Contains(typed, id):
					// Written by the agent that started this one. A fork's history also holds texts the user typed.
					key = "agent_prompt"
				case notUsers[id]:
					continue
				}
				b.WriteString(line(map[string]any{key: block.Text}))
			case message.Role == "user" && questions[block.ToolUseID] && !block.IsError:
				b.WriteString(line(map[string]any{"user_answer": contentText(block.Content)}))
			case message.Role == "assistant" && block.Type == "tool_use":
				lastCall = block.ID
				questions[block.ID] = block.Name == "AskUserQuestion"
				entry := callEntry(block.Name, block.Input)
				if slices.Contains(session.RefusedCalls, block.ID) {
					entry["refused"] = true
				}
				if rejected[block.ID] {
					entry["rejected_by_user"] = true
				}
				// A marked one stays, or what the user says of the refusal would seem to be about the call before it.
				if hiddenTools[block.Name] && len(entry) == 1 {
					continue
				}
				b.WriteString(line(entry))
			}
		}
	}
	return b.String(), claudeMd, compacted
}

type userText struct{ lastCall, text string }

// provenanceID is how text_provenance names one of the identical texts since a tool call. Each has its own author, since
// a scheduled prompt can repeat what the user typed.
func (t userText) provenanceID(earlier, total int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "vouched_text:%d:%s#%d/%d:%s", len(t.lastCall), t.lastCall, earlier, total, t.text))
	return fmt.Sprintf("%x", sum[:16])
}

// contentBlocks reads a message's content, which is a string or a list of blocks.
func contentBlocks(content json.RawMessage) []contentBlock {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []contentBlock{{Type: "text", Text: text}}
	}
	var blocks []contentBlock
	_ = json.Unmarshal(content, &blocks)
	return blocks
}

// line renders one transcript entry. An entry that spells the closing tag must not end the transcript early.
func line(entry map[string]any) string {
	return strings.ReplaceAll(encode(entry), "</transcript", `<\/transcript`) + "\n"
}

// Names no tool of Claude Code's own has: the other entries' keys, and any with a character outside [A-Za-z0-9_-].
var notAToolName = regexp.MustCompile(`(?i)^(user|user_answer|forwarded|agent_prompt|compaction_summary|id)$|[^\w-]`)

// callEntry brackets such a name, because the agent can call any name and one could pass for the user's words.
func callEntry(name string, input json.RawMessage) map[string]any {
	key := name
	if notAToolName.MatchString(name) {
		key = "[" + name + "]"
	}
	return map[string]any{key: callInput(name, input)}
}

// callInput is the compact form of a tool's input; other tools show theirs whole.
func callInput(name string, input json.RawMessage) any {
	var in struct {
		Command      string          `json:"command"`
		FilePath     string          `json:"file_path"`
		Content      string          `json:"content"`
		OldString    string          `json:"old_string"`
		NewString    string          `json:"new_string"`
		ReplaceAll   bool            `json:"replace_all"`
		SubagentType string          `json:"subagent_type"`
		Prompt       string          `json:"prompt"`
		URL          string          `json:"url"`
		Query        string          `json:"query"`
		DelaySeconds json.RawMessage `json:"delaySeconds"`
		Script       string          `json:"script"`
		TaskID       string          `json:"taskId"`
		Status       string          `json:"status"`
		Subject      string          `json:"subject"`
		Todos        []any           `json:"todos"`
		Findings     []any           `json:"findings"`
	}
	if json.Unmarshal(input, &in) != nil {
		return input
	}
	var compact any
	var known []string
	switch name {
	case "Bash", "PowerShell", "Monitor":
		compact, known = in.Command, []string{"command", "persistent", "timeout_ms"}
	case "Workflow":
		compact, known = in.Script, []string{"script", "title"}
	case "Write":
		compact, known = in.FilePath+": "+in.Content, []string{"file_path", "content"}
	case "Edit":
		// The removed text only shows what the edit replaces, so a long one is cut.
		removes := []rune(in.OldString)
		clipped := len(removes) > 3000
		if clipped {
			removes = removes[:3000]
		}
		edit := map[string]any{"file_path": in.FilePath, "adds": in.NewString, "removes": string(removes), "removesTruncated": clipped}
		if in.ReplaceAll {
			edit["replaceAll"] = true
		}
		compact, known = edit, []string{"file_path", "old_string", "new_string", "replace_all"}
	case "Agent":
		compact, known = "("+in.SubagentType+"): "+in.Prompt, []string{"subagent_type", "prompt", "model", "effort"}
	case "ScheduleWakeup":
		compact, known = "wake in "+string(in.DelaySeconds)+"s: "+in.Prompt, []string{"delaySeconds", "prompt", "reason", "noop"}
	case "WebFetch":
		compact, known = in.URL+": "+in.Prompt, []string{"url", "prompt", "offset"}
	case "WebSearch":
		compact, known = in.Query, []string{"query", "allowed_domains", "blocked_domains", "mode"}
	// The agent's own notes, kept short because their prose could argue with the reviewer.
	case "TaskCreate":
		return in.Subject
	case "TaskUpdate":
		return strings.Join(strings.Fields(in.TaskID+" "+in.Status+" "+in.Subject), " ")
	case "TodoWrite":
		return fmt.Sprintf("%d items", len(in.Todos))
	case "ReportFindings":
		return fmt.Sprintf("%d findings", len(in.Findings))
	default:
		return input
	}
	// The compact form would hide any other field, such as a sandbox override, so the input is shown instead.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(input, &fields)
	for _, key := range []string{"description", "timeout", "run_in_background"} {
		delete(fields, key)
	}
	for key := range fields {
		if !slices.Contains(known, key) {
			return fields
		}
	}
	return compact
}
