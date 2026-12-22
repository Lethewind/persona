package fleetstate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClassifyTurnError(t *testing.T) {
	fallback := proto.Session{TurnError: "provider error", TurnErrorCode: proto.TurnErrorModelFallbackUnavailable}
	ClassifyTurnError(&fallback, func(string) bool { return false }, func(string) bool { return false })
	if fallback.TurnErrorKind != proto.TurnErrorUser {
		t.Fatalf("fallback kind = %q, want %q", fallback.TurnErrorKind, proto.TurnErrorUser)
	}
	transient := proto.Session{TurnError: "temporary", TurnErrorCode: "busy"}
	ClassifyTurnError(&transient, func(string) bool { return true }, func(string) bool { return true })
	if transient.TurnErrorKind != "" {
		t.Fatalf("transient kind = %q, want empty", transient.TurnErrorKind)
	}
	empty := proto.Session{}
	ClassifyTurnError(&empty, func(string) bool { return true }, func(string) bool { return false })
	if empty.TurnErrorKind != "" {
		t.Fatalf("empty error kind = %q, want empty", empty.TurnErrorKind)
	}
}
