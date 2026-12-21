package extmgr

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
)

func TestExtensionBreakersClosedWhenIdle(t *testing.T) {
	var m *Manager
	snaps := m.ExtensionBreakers(time.Now())
	if len(snaps) != 1 || snaps[0].Name() != "extension.host_restart" || snaps[0].Scope() != "all" || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("nil manager snaps=%+v", snaps)
	}
	m2 := &Manager{extensions: &extensions{byID: map[string]*hubExtension{"idle": {id: "idle"}}}}
	snaps = m2.ExtensionBreakers(time.Now())
	if len(snaps) != 1 || snaps[0].State() != breakerreg.StateClosed {
		t.Fatalf("idle manager snaps=%+v", snaps)
	}
}
