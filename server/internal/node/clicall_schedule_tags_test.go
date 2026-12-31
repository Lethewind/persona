package node

import (
	"testing"

	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
)

func TestScheduleCLIAllowlist(t *testing.T) {
	n := newTestNode(t)
	cwd := assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")
	for _, name := range []string{"schedule_routine", "schedule_followup"} {
		if !n.mayCall(cwd, name) {
			t.Fatalf("%s unavailable to verified assistant", name)
		}
	}
	for _, name := range []string{"schedule_delete", "schedule_routine_extra", "phone_contacts", "example_list"} {
		if n.mayCall(cwd, name) {
			t.Fatalf("unexpected tool allowed: %s", name)
		}
	}
}
