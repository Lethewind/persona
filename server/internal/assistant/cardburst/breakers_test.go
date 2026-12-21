package cardburst

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBreakerSnapshotsSanitizesNULAndNeverLeaksLabel(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const secret = "BEARER_SUPER_SECRET_TOKEN_12345"
	tr := NewWith(5*time.Minute, 3*time.Minute, 2, 3, func() time.Time { return t0 })
	rawInput, _ := json.Marshal(map[string]any{"command": "curl -H 'Authorization: " + secret + "' https://api.example.com"})
	for i := range 3 {
		tr.Observe("session:mac1\x00sid99", proto.Interaction{
			ID:        string(rune('a' + i)),
			SessionID: "sid99",
			Kind:      proto.IxPermission,
			ToolName:  "Bash",
			ToolInput: rawInput,
			Summary:   "run curl with " + secret,
		})
	}
	snaps := tr.BreakerSnapshots(t0.Add(time.Minute))
	if len(snaps) != 1 {
		t.Fatalf("expected 1 open snapshot, got %+v", snaps)
	}
	s := snaps[0]
	if s.State() != breakerreg.StateOpen || s.Reason() != "card_burst:permission" {
		t.Fatalf("unexpected snapshot state/reason: %+v", s)
	}
	if strings.Contains(s.Scope(), "\x00") || !strings.HasPrefix(s.Scope(), "session:mac1/sid99/permission:") {
		t.Fatalf("scope leaked NUL or wrong prefix: %q", s.Scope())
	}
	if strings.Contains(s.Reason(), secret) || strings.Contains(s.Scope(), secret) {
		t.Fatalf("snapshot leaked secret: %+v", s)
	}
}
