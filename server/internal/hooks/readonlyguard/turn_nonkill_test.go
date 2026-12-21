package readonlyguard

import (
	"testing"

	"github.com/nwverse/persona/server/internal/readonlycmd"
)

func TestTurnDoesNotKillTurnOnRepeatedRefusals(t *testing.T) {
	var turn Turn
	psKey := RefusalKey("PowerShell", readonlycmd.Verdict{Code: "write_denied", Subject: "PowerShell"}, nil)

	// First refusal in msg-1.
	msgs1 := ToolMessages{latest: "msg-1", byUse: map[string]string{"u1": "msg-1"}}
	if stop, alert := turn.Refuse("", "u1", msgs1, psKey); stop || alert {
		t.Fatalf("first refusal stopped=%v alert=%v; want false, false", stop, alert)
	}

	// Cross-batch retry in msg-2 must NOT forcibly kill the turn (stop=false), while still alerting once.
	msgs2 := ToolMessages{latest: "msg-2", byUse: map[string]string{"u1": "msg-1", "u2": "msg-2"}}
	stop, alert := turn.Refuse("", "u2", msgs2, psKey)
	if stop {
		t.Fatalf("cross-batch retry must not kill turn (stop=true)")
	}
	if !alert {
		t.Fatalf("cross-batch retry should still emit one advisory alert")
	}

	// Third refusal in msg-3 must neither kill the turn nor re-alert for the same key.
	msgs3 := ToolMessages{latest: "msg-3", byUse: map[string]string{"u1": "msg-1", "u2": "msg-2", "u3": "msg-3"}}
	if stop, alert := turn.Refuse("", "u3", msgs3, psKey); stop || alert {
		t.Fatalf("third refusal stopped=%v alert=%v; want false, false", stop, alert)
	}

	// Repeated blind refusals without transcript must also never kill the turn.
	var blind Turn
	alertCount := 0
	for i := 1; i <= 6; i++ {
		s, a := blind.Refuse("", "b"+string(rune('0'+i)), ToolMessages{}, psKey)
		if s {
			t.Fatalf("blind refusal %d must not kill turn (stop=true)", i)
		}
		if a {
			alertCount++
		}
	}
	if alertCount != 1 {
		t.Fatalf("blind refusals emitted %d advisory alerts, want 1", alertCount)
	}
}
