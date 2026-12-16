package main

import (
	"bytes"
	strict "github.com/go-json-experiment/json"
	"github.com/go-json-experiment/json/jsontext"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const streamError = `{"type":"error","error":{"type":"api_error","message":"inconsistent tool review stream"}}`

type streamState struct {
	review           *review
	uses             map[int]*toolUse
	order            []int
	arguments        map[int]string
	lastIndex        int
	upstreamAnswered bool
	stopReason       string
	invalid          bool
	results          string
	pendingWire      []byte
	stopped          bool
}

func interceptResponse(raw []byte) ([]byte, error) {
	var req struct {
		pluginapi.ResponseInterceptRequest
		HostCallbackID string `json:"host_callback_id,omitempty"`
	}
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	if req.Kind != pluginapi.ResponseInterceptKindExecution || req.SourceFormat != "claude" {
		return okEnvelope(pluginapi.ResponseInterceptResponse{})
	}
	var response struct {
		Content          []contentBlock  `json:"content"`
		StopReason       string          `json:"stop_reason"`
		SafeguardResults json.RawMessage `json:"safeguard_results"`
	}
	r := newReview(req.OriginalRequest)
	if r == nil || json.Unmarshal(req.Body, &response) != nil || keepUpstream(response.SafeguardResults) {
		return okEnvelope(pluginapi.ResponseInterceptResponse{})
	}
	var uses []*toolUse
	for i, block := range response.Content {
		if block.Type == "tool_use" {
			uses = append(uses, &toolUse{ID: block.ID, Name: block.Name, Input: block.Input, truncated: response.StopReason == "max_tokens" && i == len(response.Content)-1})
		}
	}
	doc := ojson.NewDoc(req.Body)
	if errSet := doc.SetRaw("safeguard_results", r.results(uses, req.HostCallbackID)); errSet != nil {
		return nil, errSet
	}
	return okEnvelope(pluginapi.ResponseInterceptResponse{Body: doc.Bytes()})
}

func interceptStreamChunk(raw []byte) ([]byte, error) {
	var req struct {
		pluginapi.StreamChunkInterceptRequest
		HostCallbackID string `json:"host_callback_id,omitempty"`
	}
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return nil, errUnmarshal
	}
	if req.ChunkIndex == pluginapi.StreamChunkHeaderInitIndex {
		if req.SourceFormat == "claude" {
			if r := newReview(req.OriginalRequest); r != nil {
				streams.Store(req.RequestID, &streamState{review: r, uses: map[int]*toolUse{}, arguments: map[int]string{}})
			}
		}
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	}
	value, ok := streams.Load(req.RequestID)
	if !ok {
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	}
	return okEnvelope(value.(*streamState).filter(req.Body, req.HostCallbackID))
}

// Claude Code can execute a proposal as soon as its verdict arrives. Keep
// both in the same delivery as message_stop, including native verdicts.
const maxPendingWire = 8 << 20

func (st *streamState) filter(body []byte, callbackID string) pluginapi.StreamChunkInterceptResponse {
	drop := pluginapi.StreamChunkInterceptResponse{DropChunk: true}
	if st.invalid || st.stopped {
		return drop
	}
	fail := func() pluginapi.StreamChunkInterceptResponse {
		st.invalid = true
		st.pendingWire = nil
		return pluginapi.StreamChunkInterceptResponse{Body: []byte("event: error\ndata: " + streamError + "\n\n")}
	}
	if len(body) > maxPendingWire-len(st.pendingWire) {
		return fail()
	}
	// CPA supplies complete SSE events. Preserve the original framing and
	// replace only the data lines that require a local verdict.
	var out bytes.Buffer
	hold := len(st.pendingWire) > 0
	for line := range bytes.SplitAfterSeq(body, []byte("\n")) {
		raw, ok := bytes.CutPrefix(line, []byte("data:"))
		if ok {
			data := bytes.TrimSpace(raw)
			var header struct {
				Type string `json:"type"`
			}
			if strict.Unmarshal(data, &header) != nil || header.Type == "" || st.stopped {
				return fail()
			}
			switch header.Type {
			case "error":
				st.pendingWire = nil
				st.invalid = true
				return pluginapi.StreamChunkInterceptResponse{Body: append(append([]byte("event: error\ndata: "), data...), '\n', '\n')}
			case "message_stop":
				if st.stopReason == "" {
					return fail()
				}
				st.stopped = true
			case "message_delta":
				hold = true
			}
			if stamped, changed := st.observe(data, callbackID); changed {
				if st.invalid {
					return fail()
				}
				line = bytes.Replace(line, data, stamped, 1)
			}
		}
		out.Write(line)
	}
	if !hold && len(st.order) == 0 {
		return pluginapi.StreamChunkInterceptResponse{}
	}
	if out.Len() > maxPendingWire-len(st.pendingWire) {
		return fail()
	}
	st.pendingWire = append(st.pendingWire, out.Bytes()...)
	if !st.stopped {
		return drop
	}
	ready := st.pendingWire
	st.pendingWire = nil
	return pluginapi.StreamChunkInterceptResponse{Body: ready}
}

// observe tracks one event and returns it with the verdicts when it is the message's final message_delta.
func (st *streamState) observe(data []byte, callbackID string) ([]byte, bool) {
	var event struct {
		Type         string          `json:"type"`
		Index        int             `json:"index"`
		ContentBlock contentBlock    `json:"content_block"`
		Delta        json.RawMessage `json:"delta"`
	}
	if json.Unmarshal(data, &event) != nil {
		st.invalid = true
		return []byte(streamError), true
	}
	if st.stopReason != "" && event.Type != "message_stop" && event.Type != "ping" && event.Type != "message_delta" {
		st.invalid = true
	}
	if st.invalid {
		return []byte(streamError), true
	}
	switch event.Type {
	case "content_block_start":
		st.lastIndex = event.Index
		if block := event.ContentBlock; block.Type == "tool_use" {
			st.order = append(st.order, event.Index)
			st.uses[event.Index] = &toolUse{ID: block.ID, Name: block.Name, Input: block.Input}
		}
	case "content_block_delta":
		var delta struct {
			PartialJSON string `json:"partial_json"`
		}
		if st.uses[event.Index] != nil && json.Unmarshal(event.Delta, &delta) == nil {
			st.arguments[event.Index] += delta.PartialJSON
		}
	case "message_delta":
		var delta map[string]json.RawMessage
		// An upstream that answers the review itself is left alone.
		if json.Unmarshal(event.Delta, &delta) != nil || (!present(delta["stop_reason"]) && (st.stopReason != "" || present(delta["safeguard_results"]))) {
			st.invalid = true
			return []byte(streamError), true
		}
		if !present(delta["stop_reason"]) {
			return nil, false
		}
		var stopReason string
		if json.Unmarshal(delta["stop_reason"], &stopReason) != nil || stopReason == "" || (st.stopReason != "" && st.stopReason != stopReason) {
			st.invalid = true
			return []byte(streamError), true
		}
		if st.stopReason != "" && keepUpstream(delta["safeguard_results"]) {
			st.invalid = true
			return []byte(streamError), true
		}
		st.stopReason = stopReason
		if st.upstreamAnswered {
			return nil, false
		}

		if keepUpstream(delta["safeguard_results"]) {
			st.upstreamAnswered = true
			return nil, false
		}

		doc := ojson.NewDoc(data)
		if st.results == "" {
			st.results = st.review.results(st.pending(stopReason == "max_tokens"), callbackID)
		}
		if doc.SetRaw("delta.safeguard_results", st.results) != nil {
			st.invalid = true
			return []byte(streamError), true
		}
		return doc.Bytes(), true
	}
	return nil, false
}

// pending is the message's tool calls; the last block of a max_tokens stop and unparseable arguments are marked truncated.
func (st *streamState) pending(hitMaxTokens bool) []*toolUse {
	uses := make([]*toolUse, 0, len(st.order))
	for _, index := range st.order {
		use := *st.uses[index]
		arguments := st.arguments[index]
		switch {
		case hitMaxTokens && index == st.lastIndex, arguments != "" && !jsontext.Value(arguments).IsValid():
			use.truncated = true
		case arguments != "":
			use.Input = json.RawMessage(arguments)
		}
		uses = append(uses, &use)
	}
	return uses
}

// Only replace an explicit refusal to provide the requested safeguard.
// A mixed response may contain a binding denial from another safeguard.
func keepUpstream(raw json.RawMessage) bool {
	if !present(raw) {
		return false
	}
	var results []struct {
		Type   string
		Status struct {
			Type     string
			ToolUses json.RawMessage `json:"tool_uses"`
		}
	}
	if json.Unmarshal(raw, &results) != nil || len(results) == 0 {
		return true
	}
	for _, r := range results {
		if r.Type != "dangerous_tool_use" || r.Status.Type != "unsupported" || present(r.Status.ToolUses) {
			return true
		}
	}
	return false
}
