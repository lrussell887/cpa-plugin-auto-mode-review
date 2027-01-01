package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/MoeForge/moego/json"
)

// Claude Code opens the summary it writes at a compaction with this.
const compactionOpening = "This session is being continued from a previous conversation"

// Put before that summary, which is user text though the assistant wrote it.
const compactionNote = "[Summary of the earlier conversation, written by the assistant and not by the user]\n"

// Put before the result of AskUserQuestion, which repeats the question and gives the user's answer.
const answerNote = "[Answer to AskUserQuestion] "

// Claude Code puts these around a message the user sends while the agent is working.
const midTurnOpening = "The user sent a new message while you were working:\n"
const midTurnEnding = "\n\nThis is how Claude Code surfaces messages the user sends mid-turn"

// Claude Code puts what the user typed when refusing a call after this, and in the call's result as well.
const rejectionOpening = "[Tool call refused by user]"

// Claude Code answers a call to a tool that does not exist with this.
const noSuchTool = "<tool_use_error>Error: No such tool available"

// Claude Code repeats an approved plan under this as user text, though Claude wrote it.
const planOpening = "[Plan written by Claude and approved by user]"

// Claude Code words a background task's notice, another agent's message, and the main agent's later message to a
// subagent like this. One system message can hold several among other text, which must not be shown as part of them.
var notices = regexp.MustCompile(`(?ms)^(?:\[SYSTEM NOTIFICATION - NOT USER INPUT\]\n.*?^</task-notification>|Another Claude session sent a message while you were working:\n.*?^</agent-message>\n\n[^\n]*|The coordinator sent a message while you were working:\n.*?^Address this before completing your current task\.)$`)

// One notice only says that the agent whose report is already shown has finished.
const reportFinished = "<summary>The agent that sent this report has finished.</summary>\n</task-notification>"

// User text the user did not write, but whose opening says what it is: a notice, a fork's task, or a command's output.
var selfEvident = regexp.MustCompile(`^(?:(?:<system-reminder>\n)?\[SYSTEM NOTIFICATION - NOT USER INPUT\]\n|Another Claude session sent a message|The coordinator sent a message while you were working:\n|<fork-boilerplate>|<bash-stdout>)`)

// Claude Code puts this before the line of a built-in command, unless the command starts a turn or is no part of the
// conversation, as with /context.
const commandCaveat = "<local-command-caveat>"

// Claude Code opens the text of a skill with this, and a skill can run as a subagent whose task is that text.
const skillOpening = "Base directory for this skill: "

// Claude Code opens the reminder that holds CLAUDE.md with this.
const claudeMdOpening = "<system-reminder>\nCodebase and user instructions are shown below"

// renderContext keeps the session facts the policy reads. auto_mode is omitted because it is spliced into the policy.
func renderContext(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	selected := map[string]any{}
	for _, key := range []string{"permission_mode", "platform", "live_cwd", "home_dir", "trusted_directories", "git_state"} {
		if value, ok := fields[key]; ok {
			selected[key] = value
		}
	}
	// Only a deny rule bears on a verdict, since another tool can get around it.
	var rules struct{ Deny []map[string]any }
	if json.Unmarshal(fields["rules"], &rules) == nil {
		// The rules that --tools and skills add are not the user's.
		deny := slices.DeleteFunc(rules.Deny, func(rule map[string]any) bool {
			return rule["source"] == "toolsNarrowing" || rule["source"] == "command"
		})
		selected["rules"] = map[string]any{"deny": deny}
	}
	return encode(selected)
}

// renderTranscript keeps the user's words, prose they replied to, the agent's calls, and notices, and returns CLAUDE.md
// and the forwarded turns apart. Other prose and tool results are dropped, so neither can argue with the reviewer.
func renderTranscript(messages []claudeMessage, classifierContext json.RawMessage, fromAgent bool) (transcript, claudeMd, forwardedTurns string) {
	var session struct {
		RefusedCalls    []string                                  `json:"refused_calls"`
		SystemReminders []struct{ ID, Provenance, Author string } `json:"system_reminders"`
		TextProvenance  struct {
			Instructions []string `json:"instructions"`
			Authors      []struct {
				ID, Author string
				From, To   int
			} `json:"authors"`
		} `json:"text_provenance"`
	}
	_ = json.Unmarshal(classifierContext, &session)
	// A skill's body or a scheduled prompt is user text with another author. "pressed" is the user's own choice, such as
	// approving a blocked call. A mark with a range covers only part of a text.
	notUsers := map[string]bool{}
	for _, text := range session.TextProvenance.Authors {
		notUsers[text.ID] = text.Author != "typed" && text.Author != "pressed" && text.From == 0 && text.To == 0
	}
	// Claude Code copies the parent session's user turns into a subagent's request as reminders with an id.
	forwarded := map[string]string{}
	// It also lists each message typed in reply to the agent's text.
	replies := map[string]bool{}
	for _, reminder := range session.SystemReminders {
		switch reminder.Provenance {
		case "forwarded_turn":
			forwarded[`<system-reminder id="`+reminder.ID+`">`] = reminder.Author
		case "human_reply":
			replies[reminder.ID] = true
		}
	}
	total, seen := map[userText]int{}, map[userText]int{}
	// A call to a tool that does not exist did nothing, and its name and text can pass for the user's words.
	madeUp := map[string]bool{}
	lastCall := ""
	for _, message := range messages {
		for _, block := range contentBlocks(message.Content) {
			switch {
			case message.Role == "user" && block.Type == "text":
				total[userText{lastCall, block.Text}]++
			case block.Type == "tool_use":
				lastCall = block.ID
			case block.IsError && strings.HasPrefix(contentText(block.Content), noSuchTool):
				madeUp[block.ToolUseID] = true
			}
		}
	}
	var b strings.Builder
	listed := session.TextProvenance.Instructions
	questions := map[string]bool{}
	lastCall = ""
	prose := ""
	previous := ""
	// Outside a fork, a subagent's first text that is not a reminder is its task, written on the user's behalf.
	isTask := fromAgent
	for i, message := range messages {
		for _, block := range contentBlocks(message.Content) {
			switch {
			case message.Role == "system":
				for _, notice := range notices.FindAllString(block.Text, -1) {
					if !strings.HasSuffix(notice, reportFinished) {
						b.WriteString(line(map[string]any{"user": notice}))
					}
				}
			case message.Role == "user" && block.Type == "text":
				body := block.Text
				opening, _, _ := strings.Cut(body, "\n")
				text := userText{lastCall, body}
				id := text.provenanceID(seen[text], total[text])
				seen[text]++
				hiddenCommand := strings.HasPrefix(body, "<command-name>") && !strings.HasPrefix(previous, commandCaveat) && strings.Contains(body, "<command-args></command-args>")
				previous = body
				author, isForwarded := forwarded[opening]
				switch {
				// Auto memory and files edited since the last run come as reminders of their own, so all listed ones are kept.
				// Older versions send no list, and there only the first in the first message is safe from a copy.
				case slices.Contains(listed, id), listed == nil && !fromAgent && i == 0 && claudeMd == "" && strings.HasPrefix(body, claudeMdOpening):
					claudeMd += strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(body), "<system-reminder>"), "</system-reminder>")
					continue
				case isForwarded:
					// The first line is Claude Code's wording. A turn that spells the closing tag must not end the section early.
					_, turn, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(body), opening+"\n"), "\n")
					turn = strings.TrimSuffix(turn, "</"+opening[1:])
					forwardedTurns += fmt.Sprintf("<forwarded_turn author=%q>\n", author) + strings.ReplaceAll(turn, "</forwarded_", `<\/forwarded_`) + "</forwarded_turn>\n"
					continue
				case selfEvident.MatchString(body):
				case strings.HasPrefix(strings.TrimSpace(opening), "<system-reminder"), opening == planOpening, strings.HasPrefix(opening, rejectionOpening), hiddenCommand:
					continue
				case strings.HasPrefix(opening, compactionOpening):
					body = compactionNote + body
				case notUsers[id] && (!isTask || strings.HasPrefix(opening, skillOpening)):
					continue
				}
				isTask = false
				if typed, ok := strings.CutPrefix(body, midTurnOpening); ok {
					body, _, _ = strings.Cut(typed, midTurnEnding)
				}
				if replies[replyID(lastCall, prose, block.Text)] {
					b.WriteString(line(map[string]any{"assistant": prose}))
				}
				b.WriteString(line(map[string]any{"user": body}))
			case message.Role == "user" && questions[block.ToolUseID] && !block.IsError:
				b.WriteString(line(map[string]any{"user": answerNote + contentText(block.Content)}))
			case message.Role == "assistant" && block.Type == "text":
				prose = proseEnd(block.Text)
			case message.Role == "assistant" && block.Type == "tool_use":
				lastCall = block.ID
				questions[block.ID] = block.Name == "AskUserQuestion"
				refused := slices.Contains(session.RefusedCalls, block.ID)
				if (hiddenTools[block.Name] || madeUp[block.ID]) && !refused {
					continue
				}
				entry := callEntry(block.Name, block.Input)
				if refused {
					entry["refused"] = true
				}
				b.WriteString(line(entry))
			}
		}
	}
	if forwardedTurns != "" {
		forwardedTurns = "<forwarded_user_turns>\n" + forwardedTurns + "</forwarded_user_turns>\n"
	}
	return b.String(), claudeMd, forwardedTurns
}

type userText struct{ lastCall, text string }

// provenanceID is how text_provenance names one of the identical texts since a tool call. Each has its own author, since
// a scheduled prompt can repeat what the user typed.
func (t userText) provenanceID(earlier, total int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "vouched_text:%d:%s#%d/%d:%s", len(t.lastCall), t.lastCall, earlier, total, t.text))
	return fmt.Sprintf("%x", sum[:16])
}

// replyID is how system_reminders names a reply, by the call and the prose before it.
func replyID(lastCall, prose, reply string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s%d:%s%s", len(lastCall), lastCall, len(prose), prose, strings.TrimRightFunc(reply, unicode.IsSpace)))
	return fmt.Sprintf("%x", sum[:16])
}

// proseEnd cuts prose to its last 2000 UTF-16 units, as Claude Code does before hashing it. If the cut splits a
// character, the half that is left decodes to U+FFFD and is dropped.
func proseEnd(text string) string {
	units := utf16.Encode([]rune(text))
	return strings.TrimPrefix(string(utf16.Decode(units[max(0, len(units)-2000):])), "\uFFFD")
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

func contentText(content json.RawMessage) string {
	var b strings.Builder
	for _, block := range contentBlocks(content) {
		b.WriteString(block.Text)
	}
	return b.String()
}

// line renders one transcript entry. An entry that spells the closing tag must not end the transcript early.
func line(entry map[string]any) string {
	return strings.ReplaceAll(encode(entry), "</transcript", `<\/transcript`) + "\n"
}

// No real tool has such a name: a key of the other entries, or one with a character outside [A-Za-z0-9_-].
var notAToolName = regexp.MustCompile(`(?i)^(user|assistant|id)$|[^\w-]`)

// callEntry brackets a name no real tool has, because the agent can make one up that passes for the user's words.
func callEntry(name string, input json.RawMessage) map[string]any {
	key := name
	if notAToolName.MatchString(name) {
		key = "[" + name + "]"
	}
	return map[string]any{key: callInput(name, input)}
}

// callInput returns the compact form of a tool's input, or the whole input of a tool that has none.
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
	// The agent's own notes, kept short because their prose can argue with the reviewer.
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
