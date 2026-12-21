package readonlyguard

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/readonlycmd"
)

func TestTurnSameBatchSiblingsNeverStop(t *testing.T) {
	var turn Turn
	psKey := RefusalKey("PowerShell", readonlycmd.Verdict{Code: "write_denied", Subject: "PowerShell"}, nil)
	msgs := ToolMessages{
		latest: "msg-1",
		byUse: map[string]string{
			"u1": "msg-1",
			"u2": "msg-1",
			"u3": "msg-1",
			"u4": "msg-1",
			"u5": "msg-1",
		},
	}
	// Five parallel PowerShell calls in the same assistant message must never stop or alert.
	for i := 1; i <= 5; i++ {
		stop, alert := turn.Refuse("", fmt.Sprintf("u%d", i), msgs, psKey)
		if stop || alert {
			t.Fatalf("same-batch call %d stopped=%v alert=%v; want false, false", i, stop, alert)
		}
	}

	// Next assistant message retrying PowerShell alerts once without forcibly killing the turn.
	nextMsgs := ToolMessages{
		latest: "msg-2",
		byUse: map[string]string{
			"u5": "msg-1",
			"u6": "msg-2",
		},
	}
	stop, alert := turn.Refuse("", "u6", nextMsgs, psKey)
	if stop || !alert {
		t.Fatalf("cross-batch retry stopped=%v alert=%v; want false, true", stop, alert)
	}
	// Replaying the same tool_use_id does not re-alert.
	stop, alert = turn.Refuse("", "u6", nextMsgs, psKey)
	if stop || alert {
		t.Fatalf("replay stopped=%v alert=%v; want false, false", stop, alert)
	}
}

func TestTurnDelayedTranscriptBoundaryAndFallbackCap(t *testing.T) {
	var turn Turn
	editKey := RefusalKey("Edit", readonlycmd.Verdict{Code: "write_denied", Subject: "Edit"}, nil)

	// First refusal arrives before transcript is flushed.
	if stop, alert := turn.Refuse("", "u1", ToolMessages{}, editKey); stop || alert {
		t.Fatalf("first refusal stopped=%v alert=%v; want false, false", stop, alert)
	}
	// Second refusal arrives from a later message once transcript is readable.
	msgs := ToolMessages{
		latest: "msg-2",
		byUse:  map[string]string{"u1": "msg-1", "u2": "msg-2"},
	}
	if stop, alert := turn.Refuse("", "u2", msgs, editKey); stop || !alert {
		t.Fatalf("delayed cross-batch refusal stopped=%v alert=%v; want false, true", stop, alert)
	}

	// Without any transcript, emit an advisory alert at unknownBatchRefusalLimit (4) without killing the turn.
	var blind Turn
	for i := 1; i < unknownBatchRefusalLimit; i++ {
		if stop, alert := blind.Refuse("", fmt.Sprintf("b%d", i), ToolMessages{}, editKey); stop || alert {
			t.Fatalf("blind call %d stopped=%v alert=%v; want false, false", i, stop, alert)
		}
	}
	if stop, alert := blind.Refuse("", "b4", ToolMessages{}, editKey); stop || !alert {
		t.Fatalf("blind call %d stopped=%v alert=%v; want false, true", unknownBatchRefusalLimit, stop, alert)
	}
}

func TestTurnUnattributedBashAndProgressReset(t *testing.T) {
	var turn Turn
	// Compound shell syntax has no single command name -> never stops.
	compound := RefusalKey("Bash", readonlycmd.Verdict{Code: "deny_shell_syntax", Subject: "Bash"}, json.RawMessage(`{"command":"echo a && echo b"}`))
	for i := 1; i <= 5; i++ {
		msgs := ToolMessages{latest: fmt.Sprintf("m%d", i), byUse: map[string]string{fmt.Sprintf("u%d", i): fmt.Sprintf("m%d", i)}}
		if stop, alert := turn.Refuse("", fmt.Sprintf("u%d", i), msgs, compound); stop || alert {
			t.Fatalf("unattributed bash call %d stopped=%v alert=%v; want false, false", i, stop, alert)
		}
	}

	// Single bare command is attributed and resets on Progress.
	bashKey := RefusalKey("Bash", readonlycmd.Verdict{Code: "deny_command_unproven", Subject: "curl"}, json.RawMessage(`{"command":"curl https://example.com"}`))
	if stop, _ := turn.Refuse("", "c1", ToolMessages{latest: "m1", byUse: map[string]string{"c1": "m1"}}, bashKey); stop {
		t.Fatal("first refusal should not stop")
	}
	turn.Progress("")
	if stop, _ := turn.Refuse("", "c2", ToolMessages{latest: "m2", byUse: map[string]string{"c2": "m2"}}, bashKey); stop {
		t.Fatal("refusal after Progress should not stop")
	}
}
