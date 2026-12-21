package profile_test

// Migrated from server/internal/node/agy_profiles_test.go (#33387, W10-1c2).
// The profile ID grammar and display-name rule are owned by
// agentexec/agy/profile; assertions are preserved verbatim and only root
// symbols resolve to the exported domain API. The node launcher-name check
// for the agy@ prefix is copied here under the migIn prefix because the full
// rule also covers non-profile shell launcher names that stay in the node root.

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// migInValidNodeLauncherName mirrors the node root launcher-name rule for the
// agy@ profile prefix: a managed profile launcher is valid when its profile ID
// is; any other launcher follows the shell function-name grammar.
func migInValidNodeLauncherName(name string) bool {
	id, isProfile := strings.CutPrefix(name, profile.Prefix)
	if isProfile {
		return profile.ValidID(id)
	}
	return shellcmd.NameRe.MatchString(name)
}

func TestAgyProfileIDs(t *testing.T) {
	for _, id := range []string{"0", "work", "work_2-prod", strings.Repeat("a", 32)} {
		if !profile.ValidID(id) || !migInValidNodeLauncherName("agy@"+id) {
			t.Errorf("rejected valid profile ID %q", id)
		}
	}
	for _, id := range []string{"", ".", "..", "../real", "work/other", `work\other`, "default", "native",
		"Work", "_work", "work@example.com", "work\n", strings.Repeat("a", 33)} {
		if profile.ValidID(id) || migInValidNodeLauncherName("agy@"+id) {
			t.Errorf("accepted invalid profile ID %q", id)
		}
	}
	if err := profile.AddAgyProfile(t.TempDir(), "work", "user@example.com", 0); err == nil {
		t.Fatal("display name accepted a plaintext email")
	}
}
