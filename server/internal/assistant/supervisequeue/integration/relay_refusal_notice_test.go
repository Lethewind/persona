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
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A conversation made under an Antigravity sign-in its computer no longer uses refuses every message
// (channel_required). Each queued message to it is refused once and leaves, but the owner is pushed about it once,
// saying why and what to do, not once per message (#36759).
func TestChannelRequiredRefusalsPushTheOwnerOnce(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
	st := newSetupTestStore()
	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{SessionID: "conv_old", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Old sign-in", Launcher: "agy"},
	}
	hub.setFail("conv_old", &rpc.Error{
		Code:    proto.CodeAgyChannelRequired,
		Message: "This conversation was started while Antigravity on this computer used a Google account sign-in.",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"sign_in_changed"}`),
	})
	st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
	var queued []map[string]any
	for i := range 3 {
		at := clock.Now().Add(time.Duration(i-5) * time.Minute)
		queued = append(queued, map[string]any{"from": fmt.Sprintf("todo_%d", i), "from_title": "A task", "tool": "task_notice",
			"state": "done", "text": fmt.Sprintf("task %d finished", i), "at": at, "queued_at": at})
	}
	st.seedSetting(relaySettingKey, map[string]any{"queue": map[string]any{"conv_old": queued}})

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
	svc.SessionsChanged(context.Background(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})

	waitUntil(t, "every message refused once and gone", func() bool {
		return hub.attemptCount("conv_old") == 3 && len(savedQueueHeads(st, "conv_old")) == 0 && logged("refused for good again (channel_required)") == 2
	})
	pushes := hub.pushSnapshot()
	if len(pushes) != 1 {
		t.Fatalf("owner pushes = %d, want 1: %+v", len(pushes), pushes)
	}
	if want := i18n.T(i18n.En, "assistant-conversations.relay_sign_in_changed"); pushes[0].Notification.SessionID != "conv_old" || pushes[0].Notification.Body != want {
		t.Fatalf("push = %+v, want conv_old with %q", pushes[0], want)
	}
}
