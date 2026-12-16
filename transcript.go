package main

import (
	"sort"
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
	original        string
	text            string
	size            int
	fromUser        bool
	clippedUser     bool
	callID, answers string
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
		reduced := map[string]any{}
		for _, key := range gitStateKeys {
			if value, ok := gitState[key]; ok {
				reduced[key] = value
			}
		}
		// Include the clean/dirty signal without disclosing paths or diff contents.
		if status := gitState["status"]; present(status) {
			var obj struct {
				Clean *bool `json:"clean"`
			}
			var text string
			switch {
			case json.Unmarshal(status, &obj) == nil && obj.Clean != nil:
				reduced["status"] = map[string]bool{"clean": *obj.Clean}
			case json.Unmarshal(status, &text) == nil && strings.TrimSpace(text) != "":
				reduced["status"] = "non-empty status, verify changes before discarding work"
			default:
				reduced["status"] = "unknown"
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
	newest := 0
	for i, message := range messages {
		lines := messageLines(message, entryLimit, resultLimit, &pendingSkill)
		if len(lines) > 0 {
			newest = len(later)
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
	result := linesWithinBudget(opening, later, cfg.TranscriptCharBudget, newest)
	for _, group := range [][]transcriptLine{opening, later} {
		for _, line := range group {
			clippedUser = clippedUser || line.clippedUser
		}
	}
	text := strings.Join(result, "\n")
	if utf8.RuneCountInString(text) > cfg.TranscriptCharBudget {
		return "", true
	}
	return text, clippedUser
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
			line := newLine(map[string]any{"assistant_tool_call": map[string]any{"name": block.Name, "input": input}}, false)
			line.callID = block.ID
			lines = append(lines, line)
		case "tool_result":
			line := newLine(map[string]string{"tool_result": clipped(contentText(block.Content), resultLimit)}, false)
			line.answers = block.ToolUseID
			lines = append(lines, line)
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
	original := text
	over := utf8.RuneCountInString(text) > limit
	if over {
		runes := []rune(text)
		text = string(runes[:limit/2]) + " [middle truncated] " + string(runes[len(runes)-(limit-limit/2):])
	}
	line := newLine(map[string]string{role: text}, true)
	line.clippedUser = over
	if over {
		line.original = original
	}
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
func linesWithinBudget(opening, later []transcriptLine, budget, newest int) []string {
	if totalSize(opening)+totalSize(later) <= budget {
		return texts(append(append([]transcriptLine{}, opening...), later...))
	}
	// Escape expansion can evict a complete user instruction even when the
	// unescaped text fits. Preserve both ends before selecting turns.
	for _, group := range [][]transcriptLine{opening, later} {
		for i, line := range group {
			if !line.fromUser || line.size <= budget/3 {
				continue
			}
			var row map[string]string
			if json.Unmarshal([]byte(line.text), &row) != nil {
				continue
			}
			runes := []rune(row["user"])
			lo, hi := 0, len(runes)
			for lo < hi {
				n := (lo + hi + 1) / 2
				row["user"] = string(runes[:n/2]) + " [middle truncated] " + string(runes[len(runes)-(n-n/2):])
				candidate := newLine(row, true)
				if candidate.size <= budget/3 {
					candidate.clippedUser = true
					group[i] = candidate
					lo = n
				} else {
					hi = n - 1
				}
			}
		}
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
	shareNewest(later[newest:], forLater-userCost)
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
	restoreCalls(later, kept, newestStart, forLater-userCost, markerSize)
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

// Restore only unambiguous earlier calls, in chronological order. Each
// restored island can add one omission marker. User turns keep their space.
func restoreCalls(lines []transcriptLine, kept []bool, start, room, marker int) {
	calls := map[string]int{}
	for i, l := range lines {
		if i >= start && !kept[i] {
			room -= l.size
		}
		if l.callID != "" {
			if _, seen := calls[l.callID]; seen {
				calls[l.callID] = -1
			} else {
				calls[l.callID] = i
			}
		}
	}
	for i := len(lines) - 1; i >= start; i-- {
		j, ok := calls[lines[i].answers]
		if !ok || j < 0 || j >= start || kept[j] {
			continue
		}
		cost := lines[j].size + marker
		if cost <= room {
			kept[j] = true
			room -= cost
		}
	}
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

// Share room among recent agent blocks. Leave room for meaningful prefixes
// when a single message contains more blocks than the budget can hold.
func shareNewest(lines []transcriptLine, room int) {
	var sizes []int
	for _, l := range lines {
		if !l.fromUser {
			sizes = append(sizes, l.size)
		}
	}
	if len(sizes) == 0 || room <= 0 {
		return
	}
	sort.Ints(sizes)
	share := 0
	for i, n := range sizes {
		share = max(500, room/(len(sizes)-i))
		if n > share {
			break
		}
		room -= n
	}
	for i, l := range lines {
		if l.fromUser || l.size <= share {
			continue
		}
		var row map[string]json.RawMessage
		if json.Unmarshal([]byte(l.text), &row) != nil {
			continue
		}
		for key, raw := range row {
			var text string
			var call struct {
				Name  string
				Input json.RawMessage
			}
			if key == "assistant_tool_call" {
				if json.Unmarshal(raw, &call) != nil {
					continue
				}
				text = string(call.Input)
			} else if json.Unmarshal(raw, &text) != nil {
				continue
			}
			runes := []rune(text)
			lo, hi := 0, len(runes)
			for lo < hi {
				n := (lo + hi + 1) / 2
				var value any = string(runes[:n]) + " [truncated]"
				if key == "assistant_tool_call" {
					value = map[string]any{"name": call.Name, "input": value}
				}
				c := newLine(map[string]any{key: value}, false)
				if c.size <= share {
					lines[i].text, lines[i].size = c.text, c.size
					lo = n
				} else {
					hi = n - 1
				}
			}
		}
	}
}

// Preserve complete user turns even when the ordinary transcript would
// evict them. Reserve space for omissions before adding recent context.
func protectedTranscript(messages []claudeMessage, cfg *pluginConfig) (string, bool) {
	text, cut := renderTranscript(messages, cfg)
	if !cut && !strings.Contains(text, omissionMarker) {
		return text, false
	}
	var lines []transcriptLine
	var skill string
	count := 0
	for _, m := range messages {
		batch := messageLines(m, min(cfg.TranscriptEntryCharLimit, cfg.TranscriptCharBudget/4), min(cfg.ToolResultCharLimit, cfg.TranscriptCharBudget/4), &skill)
		for i, l := range batch {
			if l.fromUser {
				count++
				if l.clippedUser {
					batch[i] = newLine(map[string]string{"user": l.original}, true)
				}
			}
		}
		lines = append(lines, batch...)
	}
	if !cut && strings.Count("\n"+text, "\n{\"user\":") == count {
		return text, false
	}
	mark := utf8.RuneCountInString(omissionMarker) + 1
	room := cfg.TranscriptCharBudget + 1
	gap := false
	for _, l := range lines {
		if l.fromUser {
			room -= l.size
			gap = false
		} else if !gap {
			room -= mark
			gap = true
		}
	}
	if room < 0 {
		return "", true
	}
	start := len(lines)
	for start > 0 {
		i := start - 1
		if !lines[i].fromUser {
			cost := lines[i].size
			if i == 0 || lines[i-1].fromUser {
				cost -= mark
			}
			if cost > room {
				break
			}
			room -= cost
		}
		start--
	}
	var out []string
	gap = false
	for i, l := range lines {
		if i < start && !l.fromUser {
			if !gap {
				out = append(out, omissionMarker)
			}
			gap = true
			continue
		}
		out = append(out, l.text)
		gap = false
	}
	return strings.Join(out, "\n"), false
}
