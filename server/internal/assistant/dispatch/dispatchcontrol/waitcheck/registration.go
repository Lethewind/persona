// Package waitcheck exercises wait registration and delivery through test-supplied Hub adapters.
//
//persona:layer testkit
package waitcheck

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/proto"
)

func Ambiguous(t *testing.T, submit func(json.RawMessage) proto.ToolResult) {
	for _, rawText := range []string{
		`{"reason":"x"}`,
		`{"reason":"x","url":"https://github.com/acme/widgets/pull/1","pr_event":"merged","watch":{"machine":"box","command":"git status","trigger":"changed"}}`,
		`{"reason":"x","watch":{"machine":"box","command":"rm -rf /","trigger":"changed"}}`,
	} {
		if res := submit(json.RawMessage(rawText)); !res.IsError {
			t.Fatalf("invalid condition admitted: %+v", res)
		}
	}
}

func Defaults(t *testing.T, submit func(json.RawMessage) proto.ToolResult, resultText func(proto.ToolResult) string, deadline func() time.Time) {
	for _, tc := range []struct{ raw, example string }{
		{`{"watch":{"command":"gh run list","trigger":"changed"}}`, callerror.WaitWatchChangedExample},
		{`{"reason":"CI","watch":{"trigger":"changed"}}`, callerror.WaitWatchChangedExample},
		{`{"reason":"CI","watch":{"command":"gh run list","trigger":"match","match":"succeeded|failed"}}`, callerror.WaitWatchAnyExample},
		{`{"reason":"CI","watch":{"command":"gh run list","trigger":"changed"},"pr_event":"merged"}`, callerror.WaitWatchAnyExample},
		{`{"reason":"PR","pr_event":"merged"}`, callerror.WaitPRExample},
		{`{"reason":"deploy","deploy_contains":{"environment":"local_hub"}}`, callerror.WaitDeployExample},
	} {
		res := submit(json.RawMessage(tc.raw))
		if !res.IsError || !strings.Contains(resultText(res), tc.example) || !json.Valid([]byte(tc.example)) {
			t.Fatalf("%s: %s", tc.raw, resultText(res))
		}
	}
	before := time.Now()
	res := submit(json.RawMessage(callerror.WaitPRExample))
	if res.IsError {
		t.Fatal(resultText(res))
	}
	until := deadline()
	if until.IsZero() || until.Before(before.Add(2*time.Hour)) || until.After(time.Now().Add(2*time.Hour)) {
		t.Fatalf("missing two-hour default: %v", until)
	}
}
