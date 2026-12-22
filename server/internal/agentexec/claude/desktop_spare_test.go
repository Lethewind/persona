package claude

import (
	"testing"
	"time"
)

type spareHost struct {
	BgHost
	live []BgProc
}

func (h spareHost) LiveClaudes() []BgProc { return h.live }

// The desktop app's warm claude for a session, still marked spare before its first turn, is that session's claude only
// on the flow for a session the app owns (#37657). It stays off the list, and a terminal's or a program's spare is
// never one.
func TestADesktopAppSpareIsOnlyTheAppsSessionClaude(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name string
		c    BgProc
		app  bool
	}{
		{"desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop", spare: true}, true},
		{"third-party desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop-3p", spare: true}, true},
		{"terminal spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "cli", spare: true}, false},
		{"program spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "sdk-ts", spare: true}, false},
		{"parked desktop spare", BgProc{pid: 42, sessionID: id, kind: "interactive", entrypoint: "claude-desktop", spare: true, parkedJobID: "job"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DesktopAppSpare(tc.c); got != tc.app {
				t.Fatalf("DesktopAppSpare = %v, want %v", got, tc.app)
			}
			f := NewBgFlow(spareHost{live: []BgProc{tc.c}})
			if src := f.OutsideSource(tc.c, time.Second, time.Minute); src != "" {
				t.Fatalf("a spare is listed as %q", src)
			}
			if _, ok := f.OutsideClaude(id, time.Second, time.Minute); ok {
				t.Fatal("the plain flow found a spare")
			}
			if _, ok := f.ForDesktopSession().OutsideClaude(id, time.Second, time.Minute); ok != tc.app {
				t.Fatalf("the desktop session's flow found it: %v, want %v", ok, tc.app)
			}
			if _, ok := f.ForDesktopSession().OutsideClaude("00000000-0000-4000-8000-000000000002", time.Second, time.Minute); ok {
				t.Fatal("found for another session")
			}
		})
	}
}
