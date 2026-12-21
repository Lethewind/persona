//go:build !windows

package herdr

import (
	"strings"
	"testing"
)

func TestHerdrServerUnitOfSession(t *testing.T) {
	if got := UnitOf(""); got != Unit {
		t.Fatalf("default unit = %q, want %q", got, Unit)
	}
	for _, session := range []string{"custom-data-directory", "custom/path with.dots"} {
		if got := UnitOf(session); got == Unit || strings.ContainsAny(got, "./ ") {
			t.Fatalf("unit %q for session %q", got, session)
		}
	}
}
