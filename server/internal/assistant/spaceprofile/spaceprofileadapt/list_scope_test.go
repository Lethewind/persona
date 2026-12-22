package spaceprofileadapt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
)

func TestCheckListScope(t *testing.T) {
	scope := spaceprofileadapt.DefaultScope("work")
	if err := spaceprofileadapt.CheckListScope(scope, "work"); err != nil {
		t.Fatalf("own-space scope rejected its valid slug: %v", err)
	}
	for _, raw := range []string{"", "other", "not a slug"} {
		if err := spaceprofileadapt.CheckListScope(scope, raw); err == nil {
			t.Fatalf("own-space scope accepted %q", raw)
		}
	}
}
