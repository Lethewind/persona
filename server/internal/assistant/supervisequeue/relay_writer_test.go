package supervisequeue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexWriterBackoffSurvivesFleetRefresh(t *testing.T) {
	const code = assistantwire.CodeCodexWriterBusy
	const base = 30 * time.Second
	var tracker supervisequeue.SetupTracker
	now := time.Now()
	limit := supervisequeue.SetupBackoffMaxFor(code, time.Hour)
	for i, want := range []time.Duration{base, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := tracker.Record("chat", "machine", code, base, limit, now); got != want {
			t.Errorf("conflict %d: delay %v, want %v", i+1, got, want)
		}
		if supervisequeue.SetupNoticeDue(code, i+1) {
			t.Errorf("conflict %d would report a launcher problem", i+1)
		}
		now = now.Add(want)
	}
	if cleared, _ := tracker.ClearMatching("", func(string, string) bool { return true }); len(cleared) != 0 {
		t.Fatal("refreshing the fleet cannot establish that the thread writer exited")
	}
	if !tracker.Clear("chat") || tracker.Record("chat", "machine", code, base, limit, now) != base {
		t.Fatal("successful delivery must reset the next conflict to the first delay")
	}
}

type offlineRelayError struct{ error }

func (offlineRelayError) RelayCode() string { return assistantwire.CodeMachineOffline }

func TestCodexWriterBackoffRequiresRefusal(t *testing.T) {
	const legacy = "codex: thread example already has an active writer (-32600)"
	for _, err := range []error{
		offlineRelayError{errors.New(legacy)},
		&rpc.Error{Code: "internal", Message: "codex: invalid request (-32600)"},
		&rpc.Error{Code: "internal", Message: "thread already has an active writer"},
		&rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: legacy},
		&rpc.Error{Code: assistantwire.CodeCodexWriterBusy, Data: json.RawMessage(`{"delivered":"yes"}`)},
		&rpc.Error{Code: "internal", Message: legacy, Data: json.RawMessage(`{"delivered":"unknown"}`)},
		fmt.Errorf("%s: %w", legacy, context.DeadlineExceeded),
	} {
		if got := supervisequeue.WithWriterRefusal(err); got != err || supervisequeue.UsesSetupBackoff(supervisequeue.FailureNotNow, got) {
			t.Fatalf("treated %v as a confirmed writer refusal", err)
		}
	}
}
