package sessionauth_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStartedMatcherScalarEquivalence(t *testing.T) {
	manager := "m-0a1b2c3d"
	matcher := sessionauth.NewStartedMatcher(map[string]struct{}{"known": {}, "guest": {}}, manager, "/home/u", "")
	cases := []struct {
		name string
		row  *proto.Session
	}{
		{"nil", nil},
		{"unknown", &proto.Session{SessionID: "unknown", Cwd: "/work/project"}},
		{"custom", &proto.Session{SessionID: "known", Cwd: "/work/project"}},
		{"own directory", &proto.Session{SessionID: "known", Cwd: "/home/u/.persona/assistant-" + manager}},
		{"other manager", &proto.Session{SessionID: "known", Cwd: "/home/u/.persona/assistant"}},
		{"plain guest", &proto.Session{SessionID: "guest", Cwd: "/home/u/.persona/guest"}},
		{"host pane", &proto.Session{SessionID: "known", Cwd: "/work/project", PaneID: "pane"}},
		{"introduced agent", &proto.Session{SessionID: "known", Cwd: "/work/project", ParentSessionID: "parent"}},
		{"empty cwd", &proto.Session{SessionID: "known"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorded := tc.row != nil && (tc.row.SessionID == "known" || tc.row.SessionID == "guest")
			want := recorded && sessionauth.IsStartedAssistantSession(tc.row, manager, "/home/u", "", true, false)
			if got := matcher.Matches(tc.row); got != want {
				t.Fatalf("Matches = %v, scalar predicate = %v", got, want)
			}
		})
	}
}

func BenchmarkStartedMatcher5000(b *testing.B) {
	ids := map[string]struct{}{}
	rows := make([]proto.Session, 5000)
	for i := range rows {
		rows[i].SessionID = fmt.Sprintf("session-%04d", i)
		rows[i].Cwd = "/work/project"
		if i%10 == 0 {
			ids[rows[i].SessionID] = struct{}{}
		}
	}
	matcher := sessionauth.NewStartedMatcher(ids, "", "/home/u", "")
	b.ReportAllocs()
	for b.Loop() {
		matched := 0
		for i := range rows {
			if matcher.Matches(&rows[i]) {
				matched++
			}
		}
		if matched != 500 {
			b.Fatal(matched)
		}
	}
}

func TestStartedMatcherLongCwdStaysLinear(t *testing.T) {
	matcher := sessionauth.NewStartedMatcher(map[string]struct{}{"known": {}}, "m-0a1b2c3d", "/home/u", "")
	cost := func(segments int) time.Duration {
		cwd := "/" + strings.Repeat(".persona/assistant-m-0a1b2c3d/tracks-/", segments) + "guest"
		row := &proto.Session{SessionID: "known", Cwd: cwd}
		best := time.Hour
		for range 3 {
			start := time.Now()
			matcher.Matches(row)
			best = min(best, time.Since(start))
		}
		return best
	}
	small, large := cost(2000), cost(16000)
	if large > 2*time.Second || large > 60*max(small, 100*time.Microsecond) {
		t.Fatalf("8x longer cwd took %v against %v: not linear", large, small)
	}
}

// guestByWalkingParents is the earlier parent-by-parent walk that IsGuestCwd replaced.
func guestByWalkingParents(clean string) bool {
	for p := clean; ; {
		if filepath.Base(p) == "guest" && compat.IsStateDir(filepath.Base(filepath.Dir(p))) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

func TestGuestCwdComponentScanMatchesParentWalk(t *testing.T) {
	names := []string{"guest", ".persona", "x", "guest-meeting", "..", "."}
	var build func(prefix string, depth int)
	build = func(prefix string, depth int) {
		if depth == 0 {
			return
		}
		for _, name := range names {
			path := prefix + "/" + name
			clean := filepath.Clean(path)
			want := guestByWalkingParents(clean)
			if got := sessionauth.IsGuestCwd(path, "", ""); got != want {
				t.Fatalf("IsGuestCwd(%q) = %v, parent walk says %v", path, got, want)
			}
			build(path, depth-1)
		}
	}
	build("", 4)
	build("rel", 3)
}
