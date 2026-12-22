package assistant_test

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// The domain rules for this package and the code that imports it (docs/server/architecture.md "Domain model").
func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// TestCheckGuestToolsForKindAdmission is the black-box home of the node root's
// former guest tool table: identifier grammar plus the 8/24 bounds for ordinary
// guests and meeting rooms.
func TestCheckGuestToolsForKindAdmission(t *testing.T) {
	t.Parallel()

	numbered := func(n int) []string {
		tools := make([]string, n)
		for i := range tools {
			tools[i] = fmt.Sprintf("t%02d", i+1)
		}
		return tools
	}

	cases := []struct {
		name  string
		kind  string
		tools []string
		ok    bool
	}{
		{"ordinary named tool", "", []string{"lark_agent_reply"}, true},
		{"ordinary empty", "", nil, false},
		{"ordinary comma is not an identifier", "", []string{"lark_agent_reply,Bash"}, false},
		{"ordinary MCP name", "", []string{"mcp__persona__x"}, true},
		{"ordinary uppercase builtin", "", []string{"Bash"}, false},
		{"ordinary at limit", "", []string{"a", "b", "c", "d", "e", "f", "g", "h"}, true},
		{"ordinary over limit", "", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, false},
		{"meeting twelve", assistant.GuestMeeting, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}, true},
		{"meeting at limit", assistant.GuestMeeting, numbered(24), true},
		{"meeting over limit", assistant.GuestMeeting, numbered(25), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := assistant.CheckGuestToolsForKind(tc.kind, tc.tools)
			if (err == nil) != tc.ok {
				t.Errorf("kind=%q tools=%q: err=%v, want ok=%v", tc.kind, tc.tools, err, tc.ok)
			}
		})
	}
}
