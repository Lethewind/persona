package fleetcountadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/agentview"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

func TestInterruptedHostKeepsRestartReason(t *testing.T) {
	for _, s := range []string{"", proto.StateOffline, proto.StateUnknown} {
		if got := viewHost(&proto.Session{Status: proto.StatusInterrupted, State: s}); got != agentview.HostInterrupted() {
			t.Fatalf("lost the resumable restart reason for %q", s)
		}
	}
	if got := viewHost(&proto.Session{Status: proto.StatusInterrupted, State: proto.StateWorking}); got != agentview.HostWorking() {
		t.Fatal("interruption obscured active work")
	}
}
