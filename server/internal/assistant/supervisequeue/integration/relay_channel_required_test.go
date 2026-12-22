package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An Antigravity conversation made under the computer's earlier sign-in refuses every message with channel_required
// before anything reaches Antigravity, and says so (delivered "none", retryable false). A relay to it, even one whose
// earlier try was left in doubt, is then refused once and leaves the queue: its sender is told, the message behind it
// goes on, and there is no further send or transcript check (#36759: it used to be retried every 20 s forever).
func TestRelayChannelRequiredRefusedOnceWithoutTranscriptLoop(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	st := newSetupTestStore()
	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{SessionID: "conv_old", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Old sign-in", Launcher: "agy"},
	}
	hub.setFail("conv_old", &rpc.Error{
		Code:    "channel_required",
		Message: "This conversation was started while Antigravity on this computer used a Google account sign-in. It now uses an API key, so the conversation cannot continue. Continue in a new conversation.",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"sign_in_changed"}`),
	})
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
	// The head carries an earlier try in doubt, as the queue held it after the node had answered "unknown".
	st.seedSetting(relaySettingKey, map[string]any{
		"queue": map[string]any{
			"conv_old": []map[string]any{{
				"from":       "conv_main",
				"from_title": "Main",
				"tool":       "conversation_send",
				"text":       "wake up and report",
				"at":         clock.Now().Add(-5 * time.Minute),
				"queued_at":  clock.Now().Add(-5 * time.Minute),
				"tried_at":   clock.Now().Add(-2 * time.Minute),
				"doubted_at": clock.Now().Add(-2 * time.Minute),
				"looks":      2,
			}, {
				"from":       "conv_main",
				"from_title": "Main",
				"tool":       "conversation_send",
				"text":       "and close the task",
				"at":         clock.Now().Add(-4 * time.Minute),
				"queued_at":  clock.Now().Add(-4 * time.Minute),
			}},
		},
	})

	var logMu sync.Mutex
	var logs []string
	logged := func(part string) int {
		logMu.Lock()
		defer logMu.Unlock()
		n := 0
		for _, l := range logs {
			if strings.Contains(l, part) {
				n++
			}
		}
		return n
	}
	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return st },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	})
	ctx := context.Background()
	trigger := func() {
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
	}
	told := func() int {
		n := 0
		for _, s := range hub.deliveredTo("conv_main") {
			if strings.Contains(s.Text, "channel_required") {
				n++
			}
		}
		return n
	}

	trigger()
	waitUntil(t, "both messages refused once and gone from the queue", func() bool {
		return hub.attemptCount("conv_old") == 2 && len(savedQueueHeads(st, "conv_old")) == 0 && logged("refused for good (channel_required)") == 2
	})
	waitUntil(t, "the sender told once per message", func() bool { return told() == 2 })

	checks := hub.itemCheckCount("conv_old")
	for range 3 {
		clock.Advance(time.Minute)
		trigger()
	}
	if got := hub.attemptCount("conv_old"); got != 2 {
		t.Fatalf("sends to the refusing conversation = %d, want 2 (no retry after a refusal for good)", got)
	}
	if got := hub.itemCheckCount("conv_old"); got != checks {
		t.Fatalf("transcript checks after the refusal = %d, want %d", got, checks)
	}
	if got := logged("no match after"); got > 1 {
		t.Fatalf("in-doubt retry logged %d times, want at most the one try that met the refusal", got)
	}
	if got := told(); got != 2 {
		t.Fatalf("sender notices = %d, want 2", got)
	}
}
