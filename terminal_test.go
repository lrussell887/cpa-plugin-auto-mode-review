package main

import (
	"bytes"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestHoldUntilMessageStop(t *testing.T) {
	for _, tc := range []string{"complete", "conflict", "late", "missing", "disconnect", "native", "combined", "invalid", "extra"} {
		t.Run(tc, func(t *testing.T) {
			fake := useReviewer(t, answer(t, `{"verdicts":{"id":{"flagged":false}}}`))
			configurePlugin(t, withReviewer)
			send := func(index int, body []byte) pluginapi.StreamChunkInterceptResponse {
				var out pluginapi.StreamChunkInterceptResponse
				decode(t, handle(t, pluginabi.MethodResponseInterceptStreamChunk, pluginapi.StreamChunkInterceptRequest{RequestID: t.Name(), OriginalRequest: reviewRequest(t, textTurn("user", "read")), SourceFormat: "claude", ChunkIndex: index, Body: body}), &out)
				return out
			}
			send(pluginapi.StreamChunkHeaderInitIndex, nil)
			defer handle(t, pluginabi.MethodRequestComplete, pluginapi.RequestCompletion{RequestID: t.Name()})
			tool := append(toolStart(t, 0, "id", "Read"), blockStop(t, 0)...)
			delta := messageDelta(t, "tool_use", nil)
			if tc == "native" {
				delta = messageDelta(t, "tool_use", []any{map[string]any{"type": "dangerous_tool_use", "status": map[string]any{"type": "available", "tool_uses": map[string]any{"id": notFlagged}}}})
			}
			stop := event(t, "message_stop", map[string]any{})
			if !send(0, tool).DropChunk {
				t.Fatal("proposal escaped before completion")
			}
			if tc == "combined" {
				stop = append(delta, stop...)
			} else if tc != "missing" {
				if !send(1, delta).DropChunk {
					t.Fatal("terminal verdict escaped before message_stop")
				}
			}
			switch tc {
			case "disconnect":
				return
			case "late":
				stop = append(toolStart(t, 1, "other", "Edit"), stop...)
			case "conflict":
				stop = append(messageDelta(t, "end_turn", nil), stop...)
			case "invalid":
				stop = []byte("event: message_stop\ndata: {\n\n")
			case "extra":
				stop = append(stop, toolStart(t, 1, "other", "Edit")...)
			}
			out := send(2, stop)
			if tc == "complete" || tc == "native" || tc == "combined" {
				if !bytes.HasPrefix(out.Body, tool) || !bytes.Contains(out.Body, []byte("not_flagged")) || !bytes.HasSuffix(out.Body, event(t, "message_stop", map[string]any{})) {
					t.Fatalf("bad release: %s", out.Body)
				}
				if tc == "native" && len(fake.requests) != 0 {
					t.Fatal("native result overwritten")
				}
			} else if !bytes.HasPrefix(out.Body, []byte("event: error")) || bytes.Contains(out.Body, []byte("not_flagged")) || bytes.Contains(out.Body, tool) {
				t.Fatalf("unsafe response: %s", out.Body)
			}
		})
	}
}

func TestPendingWireLimit(t *testing.T) {
	st := streamState{pendingWire: make([]byte, maxPendingWire)}
	got := st.filter([]byte("x"), "")
	if !bytes.Contains(got.Body, []byte(streamError)) || st.pendingWire != nil || !st.filter([]byte("data: {}\n\n"), "").DropChunk {
		t.Fatal("overflow did not discard and close stream")
	}
}

func TestAmbiguousStreamArguments(t *testing.T) {
	st := streamState{order: []int{0}, uses: map[int]*toolUse{0: {ID: "id", Name: "Read"}}, arguments: map[int]string{0: `{"path":"one","path":"two"}`}}
	if !st.pending(false)[0].truncated {
		t.Fatal("ambiguous arguments reached reviewer")
	}
}
