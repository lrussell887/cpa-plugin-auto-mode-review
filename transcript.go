package main

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MoeForge/moego/json"
)

const omissionMarker = `{"meta":"earlier turns omitted"}`

var (
	contextKeys  = []string{"permission_mode", "platform", "live_cwd", "home_dir", "trusted_directories", "rules", "auto_mode"}
	gitStateKeys = []string{"cwd", "root", "branch", "default_branch", "visibility"}
)

type transcriptLine struct {
	text        string
	size        int
	fromUser    bool
	clippedUser bool
}

func renderContext(raw json.RawMessage) string {
	var context map[string]json.RawMessage
	_ = json.Unmarshal(raw, &context)
	selected := map[string]any{}
	for _, key := range contextKeys {
		if value, ok := context[key]; ok {
			selected[key] = value
		}
	}
	var gitState map[string]json.RawMessage
	if json.Unmarshal(context["git_state"], &gitState) == nil && gitState != nil {
		reduced := map[string]json.RawMessage{}
		for _, key := range gitStateKeys {
			if value, ok := gitState[key]; ok {
				reduced[key] = value
			}
		}
		selected["git_state"] = reduced
	}
	return encode(selected)
}

func renderTranscript(messages []claudeMessage, cfg *pluginConfig) (string, bool) {
	// An entry longer than its share of the budget would be dropped whole, so each is capped at a quarter of it.
	entryLimit := min(cfg.TranscriptEntryCharLimit, max(cfg.TranscriptCharBudget/4, 1))
	resultLimit := min(cfg.ToolResultCharLimit, max(cfg.TranscriptCharBudget/4, 1))
	var opening, later []transcriptLine
	clippedUser := false
	var pendingSkill string
	for i, message := range messages {
		lines := messageLines(message, entryLimit, resultLimit, &pendingSkill)
		for _, line := range lines {
			clippedUser = clippedUser || line.clippedUser
		}
		if i == 0 {
			// Claude can combine consecutive user messages into one block list.
			// Trailing skill text must not evict the opening instruction.
			end := len(lines)
			for end > 0 && !lines[end-1].fromUser {
				end--
			}
			opening = lines[:end:end]
			later = append(later, lines[end:]...)
		} else {
			later = append(later, lines...)
		}
	}
	return strings.Join(linesWithinBudget(opening, later, cfg.TranscriptCharBudget), "\n"), clippedUser
}

func messageLines(message claudeMessage, entryLimit, resultLimit int, pendingSkill *string) []transcriptLine {
	if message.Role != "user" {
		*pendingSkill = ""
	}
	// Only the adjacent reference with the matching skill name belongs to the wrapper.
	textLine := func(text string) transcriptLine {
		m := message
		prev := *pendingSkill
		*pendingSkill = ""
		if m.Role == "user" {
			trimmed := strings.TrimSpace(text)
			if prev != "" && strings.EqualFold(strings.TrimSpace(strings.SplitN(trimmed, "\n", 2)[0]), "# "+prev+" reference") {
				m.IsMeta = true
			}
			if rest, ok := strings.CutPrefix(trimmed, "<command-message>"); ok {
				name, tail, ok := strings.Cut(rest, "</command-message>")
				if ok && name != "" && strings.TrimSpace(tail) == "<command-name>"+name+"</command-name>\n<skill-format>true</skill-format>" {
					m.IsMeta = true
					*pendingSkill = strings.ReplaceAll(name, "-", " ")
				}
			}
		}
		return m.textLine(text, entryLimit)
	}
	if message.Role != "user" && message.Role != "assistant" {
		return nil
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return []transcriptLine{textLine(text)}
	}
	var blocks []contentBlock
	if json.Unmarshal(message.Content, &blocks) != nil || len(blocks) == 0 {
		*pendingSkill = ""
		return nil
	}
	var lines []transcriptLine
	for _, block := range blocks {
		if block.Type != "text" {
			*pendingSkill = ""
		}
		switch block.Type {
		case "text":
			lines = append(lines, textLine(block.Text))
		case "tool_use":
			var input any = block.Input
			if rendered := encode(block.Input); utf8.RuneCountInString(rendered) > entryLimit {
				input = clipped(rendered, entryLimit)
			}
			lines = append(lines, newLine(map[string]any{"assistant_tool_call": map[string]any{"name": block.Name, "input": input}}, false))
		case "tool_result":
			lines = append(lines, newLine(map[string]string{"tool_result": clipped(contentText(block.Content), resultLimit)}, false))
		case "compaction":
			var summary string
			_ = json.Unmarshal(block.Content, &summary)
			lines = append(lines, newLine(map[string]string{"conversation_summary": clipped(summary, entryLimit)}, false))
		}
	}
	return lines
}

func (m claudeMessage) textLine(text string, limit int) transcriptLine {
	role := m.Role
	if role != "user" {
		return newLine(map[string]string{role: clipped(text, limit)}, false)
	}
	if m.IsCompactSummary {
		return newLine(map[string]string{"conversation_summary": clipped(text, limit)}, false)
	}
	// The Messages API can strip local metadata. Recognize Claude Code's
	// wrappers per block, even when the SDK merges them with human text.
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	if m.IsMeta || m.IsMetaSnake || strings.HasPrefix(trimmed, "Base directory for this skill:") || strings.HasPrefix(trimmed, "<system-reminder>") || strings.HasPrefix(trimmed, "<command-name>") || strings.HasPrefix(trimmed, "<local-command-") {
		return newLine(map[string]string{"injected_context": clipped(text, limit)}, false)
	}
	over := utf8.RuneCountInString(text) > limit
	if over {
		runes := []rune(text)
		text = string(runes[:limit/2]) + " [middle truncated] " + string(runes[len(runes)-(limit-limit/2):])
	}
	line := newLine(map[string]string{role: text}, true)
	line.clippedUser = over
	return line
}

func newLine(value any, fromUser bool) transcriptLine {
	text := encode(value)
	return transcriptLine{text: text, size: utf8.RuneCountInString(text) + 1, fromUser: fromUser}
}

func clipped(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + " [truncated]"
	}
	return text
}

// linesWithinBudget keeps the opening's newest lines, then the user's own later lines, then the newest other
// lines, each within its share of the budget, and marks each gap.
func linesWithinBudget(opening, later []transcriptLine, budget int) []string {
	if totalSize(opening)+totalSize(later) <= budget {
		return texts(append(append([]transcriptLine{}, opening...), later...))
	}
	keptOpening := opening[len(opening)-newestWithin(opening, budget/2):]
	markerSize := utf8.RuneCountInString(omissionMarker) + 1
	forLater := budget - totalSize(keptOpening) - markerSize
	kept := make([]bool, len(later))
	// Let the newest whole user entry borrow space from tool output when
	// JSON framing would otherwise put it just above its reserved share.
	userShare := forLater / 2
	userCost := 0
	for i := len(later) - 1; i >= 0; i-- {
		if !later[i].fromUser {
			continue
		}
		if userCost == 0 {
			userShare = min(forLater, max(userShare, later[i].size+markerSize))
		}
		if userCost+later[i].size+markerSize > userShare {
			break
		}
		userCost += later[i].size + markerSize
		kept[i] = true
	}
	newestStart, restCost := len(later), 0
	for i := len(later) - 1; i >= 0; i-- {
		if !kept[i] {
			restCost += later[i].size
		}
		if restCost > forLater-userCost {
			break
		}
		newestStart = i
	}
	out := texts(keptOpening)
	previous := -1
	for i, line := range later {
		if i < newestStart && !kept[i] {
			continue
		}
		if i != previous+1 || (previous == -1 && len(keptOpening) < len(opening)) {
			out = append(out, omissionMarker)
		}
		out = append(out, line.text)
		previous = i
	}
	if previous == -1 {
		out = append(out, omissionMarker)
	}
	return out
}

func newestWithin(lines []transcriptLine, budget int) int {
	count, total := 0, 0
	for i := len(lines) - 1; i >= 0 && total+lines[i].size <= budget; i-- {
		total += lines[i].size
		count++
	}
	return count
}

func totalSize(lines []transcriptLine) int {
	total := 0
	for _, line := range lines {
		total += line.size
	}
	return total
}

func texts(lines []transcriptLine) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = line.text
	}
	return out
}
