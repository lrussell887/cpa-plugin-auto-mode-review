package main

import (
	"bytes"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type streamState struct {
	review    *review
	uses      map[int]*toolUse
	order     []int
	arguments map[int][]byte
	lastIndex int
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
	r := newReview(req.OriginalRequest, req.RequestHeaders)
	if r == nil || json.Unmarshal(req.Body, &response) != nil || present(response.SafeguardResults) {
		return okEnvelope(pluginapi.ResponseInterceptResponse{})
	}
	var uses []*toolUse
	for i, block := range response.Content {
		if block.Type == "tool_use" {
			use := &toolUse{ID: block.ID, Name: block.Name, Input: block.Input}
			if response.StopReason == "max_tokens" && i == len(response.Content)-1 {
				use.reason = "truncated"
			}
			uses = append(uses, use)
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
			if r := newReview(req.OriginalRequest, req.RequestHeaders); r != nil {
				streams.Store(req.RequestID, &streamState{review: r, uses: map[int]*toolUse{}, arguments: map[int][]byte{}})
			}
		}
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	}
	value, ok := streams.Load(req.RequestID)
	if !ok {
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	}
	state := value.(*streamState)
	// Each Claude stream chunk from CPA is whole SSE events; only a data line can change.
	lines := bytes.SplitAfter(req.Body, []byte("\n"))
	changed := false
	for i, line := range lines {
		if data, isData := bytes.CutPrefix(line, []byte("data:")); isData {
			data = bytes.TrimSpace(data)
			if stamped, ok := state.observe(data, req.HostCallbackID); ok {
				lines[i] = bytes.Replace(line, data, stamped, 1)
				changed = true
			}
		}
	}
	if !changed {
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	}
	return okEnvelope(pluginapi.StreamChunkInterceptResponse{Body: bytes.Join(lines, nil)})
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
		return nil, false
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
			st.arguments[event.Index] = append(st.arguments[event.Index], delta.PartialJSON...)
		}
	case "message_delta":
		var delta map[string]json.RawMessage
		// An upstream that answers the review itself is left alone.
		if json.Unmarshal(event.Delta, &delta) != nil || !present(delta["stop_reason"]) || present(delta["safeguard_results"]) {
			return nil, false
		}
		var stopReason string
		_ = json.Unmarshal(delta["stop_reason"], &stopReason)
		doc := ojson.NewDoc(data)
		if doc.SetRaw("delta.safeguard_results", st.review.results(st.pending(stopReason == "max_tokens"), callbackID)) != nil {
			return nil, false
		}
		return doc.Bytes(), true
	}
	return nil, false
}

// pending is the message's tool calls. A max_tokens stop cuts off the last block.
func (st *streamState) pending(hitMaxTokens bool) []*toolUse {
	uses := make([]*toolUse, 0, len(st.order))
	for _, index := range st.order {
		use := *st.uses[index]
		arguments := st.arguments[index]
		switch {
		case hitMaxTokens && index == st.lastIndex:
			use.reason = "truncated"
		case len(arguments) > 0 && !json.Valid(arguments):
			use.reason = "input_unparsed"
		case len(arguments) > 0:
			use.Input = arguments
		}
		uses = append(uses, &use)
	}
	return uses
}
