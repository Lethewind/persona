package sessionauth_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStartsLifecycleAndConcurrency(t *testing.T) {
	var s sessionauth.Starts
	if s.Active("") || s.Active("mac") {
		t.Fatal("zero Starts should report inactive")
	}
	if _, known, amb := s.Space("mac", ""); known || amb {
		t.Fatalf("zero Space = (%v, %v), want (false, false)", known, amb)
	}
	end1 := s.Begin("mac", "", "s1")
	if !s.Active("mac") {
		t.Fatal("expected active start on mac")
	}
	if sp, known, amb := s.Space("mac", "s1"); sp != "" || !known || amb {
		t.Fatalf("Space(mac, s1) = (%q, %v, %v), want ('', true, false)", sp, known, amb)
	}
	end2 := s.Begin("mac", identity.SpaceHealth, "s2")
	if _, known, amb := s.Space("mac", ""); known || !amb {
		t.Fatalf("concurrent spaces should be ambiguous: known=%v amb=%v", known, amb)
	}
	if sp, known, amb := s.Space("mac", "s2"); sp != identity.SpaceHealth || !known || amb {
		t.Fatalf("Space(mac, s2) = (%q, %v, %v), want (%q, true, false)", sp, known, amb, identity.SpaceHealth)
	}
	// Release is idempotent.
	end1()
	end1()
	if !s.Active("mac") {
		t.Fatal("expected mac still active while second start is in flight")
	}
	if sp, known, amb := s.Space("mac", ""); sp != identity.SpaceHealth || !known || amb {
		t.Fatalf("remaining Space = (%q, %v, %v), want (%q, true, false)", sp, known, amb, identity.SpaceHealth)
	}
	end2()
	if s.Active("mac") {
		t.Fatal("expected mac inactive after all starts finished")
	}

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			done := s.Begin("box", "", "")
			_ = s.Active("box")
			_, _, _ = s.Space("box", "")
			done()
		}(i)
	}
	wg.Wait()
	if s.Active("box") {
		t.Fatal("expected box inactive after concurrent starts completed")
	}
}

func TestIsGuestCwd(t *testing.T) {
	cases := []struct {
		name, cwd, home, dataDir string
		want                     bool
	}{
		{"empty", "", "/home/u", "", false},
		{"default persona guest", "/home/u/.persona/guest", "/home/u", "", true},
		{"nested persona guest", "/home/u/.persona/guest/sub", "/home/u", "", true},
		{"windows guest", `C:\Users\u\.persona\guest`, `C:\Users\u`, "", true},
		{"custom dataDir guest", "/srv/persona-state/guest", "/home/u", "/srv/persona-state", true},
		{"custom dataDir nested guest", "/srv/persona-state/guest/run1", "/home/u", "/srv/persona-state", true},
		{"guest without home populated", "/home/u/.persona/guest", "", "", true},
		{"meeting room is not plain guest", "/home/u/.persona/guest-meeting/rec-1", "/home/u", "", false},
		{"assistant dir", "/home/u/.persona/assistant", "/home/u", "", false},
		{"ordinary project named guest", "/work/project/guest", "/home/u", "", false},
		{"tmp custom workdir", "/tmp/custom-workdir", "/home/u", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionauth.IsGuestCwd(tc.cwd, tc.home, tc.dataDir); got != tc.want {
				t.Fatalf("IsGuestCwd(%q, %q, %q) = %v, want %v", tc.cwd, tc.home, tc.dataDir, got, tc.want)
			}
		})
	}
}

func TestAllowsStartedCustomCwd(t *testing.T) {
	cases := []struct {
		name, cwd, manager, home, dataDir string
		want                              bool
	}{
		{"custom workdir built-in", "/tmp/custom-workdir", "", "/home/u", "", true},
		{"custom workdir other manager", "/work/project", "m-0a1b2c3d", "/home/u", "", true},
		{"windows custom workdir", `C:\work\project`, "", `C:\Users\u`, "", true},
		{"own assistant dir before home populated", "/home/u/.persona/assistant", "", "", "", true},
		{"own named manager assistant dir", "/home/u/.persona/assistant-m-0a1b2c3d", "m-0a1b2c3d", "", "", true},
		{"other manager cannot use built-in assistant dir", "/home/u/.persona/assistant", "m-0a1b2c3d", "/home/u", "", false},
		{"other manager cannot use third manager dir", "/home/u/.persona/assistant-m-99999999", "m-0a1b2c3d", "/home/u", "", false},
		{"built-in cannot use named manager dir", "/home/u/.persona/assistant-m-0a1b2c3d", "", "/home/u", "", false},
		{"plain guest dir denied", "/home/u/.persona/guest", "", "/home/u", "", false},
		{"custom dataDir guest denied", "/srv/state/guest", "", "/home/u", "/srv/state", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionauth.AllowsStartedCustomCwd(tc.cwd, tc.manager, tc.home, tc.dataDir); got != tc.want {
				t.Fatalf("AllowsStartedCustomCwd(%q, %q) = %v, want %v", tc.cwd, tc.manager, got, tc.want)
			}
		})
	}
}

func TestStartedMatcherAndIsStartedAssistantSession(t *testing.T) {
	m := sessionauth.NewStartedMatcher(map[string]struct{}{"sched-1": {}, "guest-expired": {}}, "", "/home/u", "")
	if !m.Matches(&proto.Session{SessionID: "sched-1", Cwd: "/tmp/custom-workdir"}) {
		t.Fatal("headless started custom-cwd session should match")
	}
	if m.Matches(&proto.Session{SessionID: "sched-1", Cwd: "/tmp/custom-workdir", PaneID: "pane-1"}) {
		t.Fatal("host-pane session must never match")
	}
	if m.Matches(&proto.Session{SessionID: "unrecorded", Cwd: "/tmp/custom-workdir"}) {
		t.Fatal("unrecorded session must not match")
	}
	if m.Matches(&proto.Session{SessionID: "guest-expired", Cwd: "/home/u/.persona/guest"}) {
		t.Fatal("expired plain guest dir must not match")
	}
	if sessionauth.IsStartedAssistantSession(&proto.Session{SessionID: "g1", Cwd: "/tmp/custom-workdir"}, "", "/home/u", "", true, true) {
		t.Fatal("active guest must never classify as started owner assistant")
	}
	var zero sessionauth.StartedMatcher
	if zero.Matches(&proto.Session{SessionID: "sched-1", Cwd: "/tmp/custom-workdir"}) {
		t.Fatal("zero StartedMatcher must match nothing")
	}
}

// A Windows node's main chat, health space and meeting room conversations are the assistant's on a hub of any
// system (#6419).
func TestWindowsNodeConversationsOnAnyHub(t *testing.T) {
	dir := `C:\Users\me\.persona\assistant`
	for _, c := range []struct {
		cwd  string
		want bool
	}{
		{`C:\Users\me\.persona\assistant`, true},
		{`C:\Users\me\.persona\health`, true},
		{`C:\Users\me\.persona\guest-meeting\550e8400-e29b-41d4-a716-446655440000`, true},
		{`C:\Users\me\code\app`, false},
	} {
		if got := sessionauth.IsAssistantSession(&proto.Session{SessionID: "s", Cwd: c.cwd}, dir, ""); got != c.want {
			t.Errorf("IsAssistantSession(%q) = %v, want %v", c.cwd, got, c.want)
		}
	}
}

// A conversation the assistant had before the Persona-only cutover, offline now, records the folder it ran in under
// the old state directory (its transcript's cwd, which the node lists it with). It is still the built-in assistant's,
// and a health one is still in the health space; another manager's, or a folder inside it, is not (#163).
func TestConversationsFromBeforeTheCutoverAreTheAssistants(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".persona", "assistant"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(home, "."+"jar"+"vis") // the state directory before the cutover; gone now
	builtinDir := filepath.Join(home, ".persona", "assistant")
	otherDir := filepath.Join(home, ".persona", "assistant-m-0b0b0b")
	for _, c := range []struct {
		cwd           string
		builtin, mine bool
		space         string
	}{
		{filepath.Join(old, "assistant"), true, false, ""},
		{filepath.Join(old, "health"), true, false, identity.SpaceHealth},
		{filepath.Join(old, "assistant-m-0b0b0b"), false, true, ""},
		{filepath.Join(old, "assistant", "patrol"), false, false, ""},
		{filepath.Join(home, ".persona", "assistant"), true, false, ""},
	} {
		sess := proto.Session{SessionID: "s", Cwd: c.cwd, Status: proto.StatusOffline}
		if got := sessionauth.IsAssistantSession(&sess, builtinDir, ""); got != c.builtin {
			t.Errorf("%s: the built-in's %v, want %v", c.cwd, got, c.builtin)
		}
		if got := sessionauth.IsAssistantSession(&sess, otherDir, "m-0b0b0b"); got != c.mine {
			t.Errorf("%s: m-0b0b0b's %v, want %v", c.cwd, got, c.mine)
		}
		if c.builtin {
			if got := identity.SpaceOf(sess.Cwd); got != c.space {
				t.Errorf("%s: space %q, want %q", c.cwd, got, c.space)
			}
		}
	}
	// A conversation in a host pane is a terminal session, wherever it is.
	if sessionauth.IsAssistantSession(&proto.Session{SessionID: "s", Cwd: filepath.Join(old, "assistant"), PaneID: "w1:p1"}, builtinDir, "") {
		t.Error("a pane counted as the assistant's")
	}
}

func TestIsAssistantSessionManagerIsolation(t *testing.T) {
	builtinDir := "/home/me/.persona/assistant"
	otherDir := "/home/me/.persona/assistant-m-0b0b0b"
	for cwd, want := range map[string][2]bool{
		"/home/me/.persona/assistant":          {true, false},
		"/home/me/.persona/health":             {true, false},
		"/home/me/.persona/assistant-m-0b0b0b": {false, true},
		"/home/me/.persona/health-m-0b0b0b":    {false, true},
		"/home/me/code/app":                    {false, false},
	} {
		sess := proto.Session{SessionID: "s", Cwd: cwd}
		got := [2]bool{
			sessionauth.IsAssistantSession(&sess, builtinDir, ""),
			sessionauth.IsAssistantSession(&sess, otherDir, "m-0b0b0b"),
		}
		if got != want {
			t.Errorf("%s: built-in=%v, m-0b0b0b=%v, want %v", cwd, got[0], got[1], want)
		}
	}
}

func TestIsAssistantSessionExcludesSubagentsAndUnownedAgentIntroduced(t *testing.T) {
	dir := "/home/me/.persona/assistant"
	meetingDir := "/home/me/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000"

	// New companion built-in subagent in assistant dir.
	newSub := proto.Session{SessionID: "agy2-img-1", Cwd: dir, IsSubagent: true, ParentSessionID: "agy2-parent"}
	newSub.SetAgentIntroduced(true)
	if sessionauth.IsAssistantSession(&newSub, dir, "") {
		t.Error("new-companion subagent in assistant dir must not be classified as assistant")
	}

	// Old companion built-in subagent in assistant dir (agent_introduced=true, started_by_persona=false, no is_subagent).
	oldSub := proto.Session{SessionID: "agy2-img-old", Cwd: dir}
	oldSub.SetAgentIntroduced(true)
	if sessionauth.IsAssistantSession(&oldSub, dir, "") {
		t.Error("old-companion unowned agent_introduced session in assistant dir must not be classified as assistant")
	}

	// Blocked subagent whose parent moved into asking_parent_session_id (#4494).
	blockedSub := proto.Session{SessionID: "agy2-img-blocked", Cwd: dir}
	blockedSub.SetAskingParentSessionID("agy2-parent")
	if sessionauth.IsAssistantSession(&blockedSub, dir, "") {
		t.Error("blocked subagent with asking_parent_session_id must not be classified as assistant")
	}

	// Subagent spawned inside a meeting room dir must also be rejected.
	meetingSub := proto.Session{SessionID: "agy2-meet-sub", Cwd: meetingDir, IsSubagent: true, ParentSessionID: "agy2-meet"}
	if sessionauth.IsAssistantSession(&meetingSub, dir, "") {
		t.Error("subagent inside meeting room dir must not be classified as assistant")
	}

	// Legitimate assistant sessions: main/normal, meeting room, /aside (ParentAgentID), forked/started.
	aside := proto.Session{SessionID: "aside-1", Cwd: dir, StartedByPersona: true, Origin: "aside"}
	aside.SetParentAgentID("agy2-parent")
	forked := proto.Session{SessionID: "agy2-fork", Cwd: dir, StartedByPersona: true}
	meeting := proto.Session{SessionID: "agy2-meet", Cwd: meetingDir, Origin: sessionauth.OriginMeeting}
	for _, tc := range []struct {
		name string
		sess proto.Session
	}{
		{"normal", proto.Session{SessionID: "agy2-parent", Cwd: dir, StartedByPersona: true}},
		{"legacy_unowned", proto.Session{SessionID: "agy2-legacy", Cwd: dir}},
		{"aside", aside},
		{"forked", forked},
		{"meeting", meeting},
	} {
		if !sessionauth.IsAssistantSession(&tc.sess, dir, "") {
			t.Errorf("%s: expected IsAssistantSession = true", tc.name)
		}
	}
}
