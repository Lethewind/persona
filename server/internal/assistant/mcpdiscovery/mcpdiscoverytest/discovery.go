// Package mcpdiscoverytest checks discovery replies and watch events in integration tests.
//
//persona:layer testkit
package mcpdiscoverytest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func Request(t *testing.T, ctx context.Context, request func(context.Context, string, string, json.RawMessage) (any, bool, error), machine, input string) assistantwire.MCPToolsReply {
	t.Helper()
	res, handled, err := request(ctx, machine, assistantwire.NodeMCPTools, json.RawMessage(input))
	if err != nil || !handled {
		t.Fatalf("discovery handled=%t: %v", handled, err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var out assistantwire.MCPToolsReply
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("discovery: %s (%v)", raw, err)
	}
	return out
}

func Success(t *testing.T, out assistantwire.MCPToolsReply) assistantwire.MCPToolsReply {
	t.Helper()
	if out.Error != "" {
		t.Fatalf("discovery: %s", out.Error)
	}
	return out
}

func Tools(t *testing.T, out map[string]any) ([]proto.Tool, string) {
	t.Helper()
	if out["unchanged"] == true {
		t.Fatalf("watch stayed unchanged: %+v", out)
	}
	tools, ok := out["tools"].([]proto.Tool)
	if !ok {
		t.Fatalf("watch returned no full tool list: %+v", out)
	}
	revision, _ := out["revision"].(string)
	if revision == "" {
		t.Fatalf("watch returned no revision: %+v", out)
	}
	return tools, revision
}

func WatchEvent(t *testing.T, events <-chan string, want string) {
	t.Helper()
	select {
	case got := <-events:
		if got != want {
			t.Fatalf("watch event %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("watch did not emit %q", want)
	}
}
