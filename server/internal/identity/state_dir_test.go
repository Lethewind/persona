package identity

import "testing"

func TestStateDirOn(t *testing.T) {
	for _, tc := range []struct {
		name, home, dataDir, leaf, want string
	}{
		{"unknown home", "", "", "assistant", ""},
		{"default data dir", "/home/me", "", "assistant", "/home/me/.persona/assistant"},
		{"reported data dir", "/home/me", "/state", "health", "/state/health"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StateDirOn(tc.home, tc.dataDir, tc.leaf); got != tc.want {
				t.Fatalf("StateDirOn(%q, %q, %q) = %q, want %q", tc.home, tc.dataDir, tc.leaf, got, tc.want)
			}
		})
	}
}
