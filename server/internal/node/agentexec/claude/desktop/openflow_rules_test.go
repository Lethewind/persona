package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDesktopOpenTranscript(t *testing.T) {
	const (
		local   = "local_aaaaaaaa-0000-4000-8000-000000000001"
		initial = "aaaaaaaa-0000-4000-8000-000000000001"
		moved   = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	idx := ClaudeDesktopIndex{
		About: map[string]ClaudeDesktopAbout{
			moved: {Local: local},
		},
	}
	if got := desktopOpenTranscript(idx, local, initial); got != moved {
		t.Fatalf("desktopOpenTranscript = %q, want %q", got, moved)
	}
	if got := desktopOpenTranscript(ClaudeDesktopIndex{}, local, initial); got != initial {
		t.Fatalf("desktopOpenTranscript fallback = %q, want %q", got, initial)
	}
}

func TestDesktopOpenWentOnTranscript(t *testing.T) {
	const (
		oldID = "aaaaaaaa-0000-4000-8000-000000000001"
		curID = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	idx := ClaudeDesktopIndex{
		Earlier: map[string][]ClaudeDesktopNow{
			oldID: {
				{Transcript: "aaaaaaaa-0000-4000-8000-000000000099", Archived: true},
				{Transcript: curID, Archived: false},
			},
		},
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, false, func(string) bool { return false }); got != curID {
		t.Fatalf("went on = %q, want %q", got, curID)
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, true, func(string) bool { return false }); got != "" {
		t.Fatalf("already went on = %q, want empty", got)
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, false, func(string) bool { return true }); got != "" {
		t.Fatalf("open elsewhere = %q, want empty", got)
	}
	archivedOnly := ClaudeDesktopIndex{
		Earlier: map[string][]ClaudeDesktopNow{
			oldID: {{Transcript: curID, Archived: true}},
		},
	}
	if got := DesktopOpenWentOnTranscript(archivedOnly, oldID, false, func(string) bool { return false }); got != "" {
		t.Fatalf("archived successor = %q, want empty", got)
	}
}

func TestOverrideOpenWaitsForTest(t *testing.T) {
	origOpen, origGrace := desktopOpenWait, desktopInboxGrace
	restore := OverrideOpenWaitsForTest(2*time.Second, 250*time.Millisecond)
	if desktopOpenWait != 2*time.Second || desktopInboxGrace != 250*time.Millisecond {
		t.Fatalf("overridden waits = (%v, %v)", desktopOpenWait, desktopInboxGrace)
	}
	restore()
	if desktopOpenWait != origOpen || desktopInboxGrace != origGrace {
		t.Fatalf("restored waits = (%v, %v), want (%v, %v)", desktopOpenWait, desktopInboxGrace, origOpen, origGrace)
	}
}

// openingApp is an app whose index lists one session, running transcript, and that takes every link it is asked to open.
type openingApp struct {
	t     *testing.T
	entry string
	links []string
	wrote time.Time // when the entry last changed: the index is read again only for another time or size
}

const (
	openingID    = "aaaaaaaa-0000-4000-8000-000000000001"
	openingMoved = "aaaaaaaa-0000-4000-8000-000000000002"
	openingLocal = "local_" + openingID
)

func newOpeningApp(t *testing.T) *openingApp {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(OverrideDirsForTest(func(string) []string { return []string{root} }))
	a := &openingApp{t: t, wrote: time.Now(), entry: filepath.Join(root, "claude-code-sessions", "account", "org", openingLocal+".json")}
	if err := os.MkdirAll(filepath.Dir(a.entry), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(OverrideOpenLinkForTest(func(_ context.Context, link string) error {
		a.links = append(a.links, link)
		return nil
	}))
	a.runs(openingID)
	return a
}

// runs has the app's session run transcript from now on.
func (a *openingApp) runs(transcript string) {
	a.t.Helper()
	body := fmt.Sprintf(`{"sessionId":%q,"cliSessionId":%q,"title":"t","cwd":"/src/app"}`, openingLocal, transcript)
	if err := os.WriteFile(a.entry, []byte(body), 0o600); err != nil {
		a.t.Fatal(err)
	}
	a.wrote = a.wrote.Add(time.Second)
	if err := os.Chtimes(a.entry, a.wrote, a.wrote); err != nil {
		a.t.Fatal(err)
	}
}

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// TestDesktopOpenFlowScriptedTransitions exercises an Opening's deadline loop, transcript move, no-inbox grace and slash
// refusal without sleeping on wall time.
func TestDesktopOpenFlowScriptedTransitions(t *testing.T) {
	open := func(t *testing.T, owner, slash bool) (*openingApp, *Opening) {
		t.Helper()
		a := newOpeningApp(t)
		o, err := Open(t.Context(), "", openingID, openingLocal, owner, slash)
		if err != nil || len(a.links) != 1 || a.links[0] != sessionLink(openingLocal) {
			t.Fatalf("opened %v, %v", a.links, err)
		}
		return a, o
	}
	running := NewDesktopOpenProbe(true, false, false, false, false) // no peer
	t.Run("follows moved transcript", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, o := open(t, false, false)
			if got := o.Transcript(); got != openingID {
				t.Fatalf("transcript = %q", got)
			}
			if ready, err := o.Ready(t.Context(), DesktopOpenProbe{}); ready || err != nil {
				t.Fatalf("nothing runs it: %v, %v", ready, err)
			}
			a.runs(openingMoved)
			if got := o.Transcript(); got != openingMoved {
				t.Fatalf("transcript = %q, want %q", got, openingMoved)
			}
			if ready, err := o.Ready(t.Context(), NewDesktopOpenProbe(true, false, true, true, true)); !ready || err != nil {
				t.Fatalf("its inbox is there: %v, %v", ready, err)
			}
		})
	})
	t.Run("no inbox is taken as it is after grace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, o := open(t, false, false)
			start := time.Now()
			for {
				ready, err := o.Ready(t.Context(), running)
				if err != nil {
					t.Fatal(err)
				}
				if ready {
					break
				}
			}
			if took := time.Since(start); took != desktopInboxGrace {
				t.Fatalf("ready after %v, want %v", took, desktopInboxGrace)
			}
			if got := refusalCode(NotSent(true)); got != "peer_unsupported" {
				t.Fatalf("still running: %q", got)
			}
			if got := refusalCode(NotSent(false)); got != "peer_unreachable" {
				t.Fatalf("gone: %q", got)
			}
		})
	})
	for _, tc := range []struct {
		name  string
		slash bool
		probe DesktopOpenProbe
		want  string
	}{
		{"never started", false, DesktopOpenProbe{}, DesktopOpenFailedCode},
		{"a command and nothing started", true, DesktopOpenProbe{}, DesktopOpenFailedCode},
		{"a command and no plugin input", true, running, "peer_command"},
	} {
		t.Run("deadline: "+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, o := open(t, true, tc.slash)
				start := time.Now()
				var err error
				for err == nil {
					var ready bool
					if ready, err = o.Ready(t.Context(), tc.probe); ready {
						t.Fatal("ready")
					}
				}
				if got := refusalCode(err); got != tc.want || time.Since(start) != desktopOpenWait+desktopOpenPoll {
					t.Fatalf("refused as %q after %v, want %q", got, time.Since(start), tc.want)
				}
			})
		})
	}
}
