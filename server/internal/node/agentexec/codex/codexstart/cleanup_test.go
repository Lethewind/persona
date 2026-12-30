package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubOrganizer struct {
	host.Launcher
	host.Organizer
	closeErr error
	closed   int
}

func (s *stubOrganizer) Close(context.Context, host.PaneRef, string, string) error {
	s.closed++
	return s.closeErr
}

// failedSession notes what a cleanup does to a failed start's session. Its archive answers archives in turn, then nil.
type failedSession struct {
	order    []string
	logs     []string
	archives []error // errTurnRuns: a turn runs in the thread
	onAsk    func()
}

var errTurnRuns = errors.New("turn running")

func (f *failedSession) note(step string) { f.order = append(f.order, step) }
func (f *failedSession) count(step string) (n int) {
	return strings.Count(strings.Join(f.order, ","), step)
}
func (f *failedSession) PaneGone(context.Context) bool   { return false }
func (f *failedSession) Drop()                           { f.note("delete") }
func (f *failedSession) Stopped()                        { f.note("stop") }
func (f *failedSession) RunsElsewhere() bool             { return false }
func (f *failedSession) Interrupt(context.Context) error { f.note("interrupt"); return nil }
func (f *failedSession) Release()                        { f.note("release") }
func (f *failedSession) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

func (f *failedSession) Archive(context.Context) (bool, error) {
	f.note("archive")
	if f.onAsk != nil {
		f.onAsk()
	}
	if len(f.archives) == 0 {
		return false, nil
	}
	err := f.archives[0]
	f.archives = f.archives[1:]
	return errors.Is(err, errTurnRuns), err
}

func (f *failedSession) saidArchived() bool {
	return slices.ContainsFunc(f.logs, func(l string) bool { return strings.Contains(l, "native archive done") })
}

func TestCloseStartMapsMissingPaneAndProofRequiredErrors(t *testing.T) {
	created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
	gone := func(proved bool) func(context.Context) bool { return func(context.Context) bool { return proved } }

	// pane_not_found succeeds directly without needing a layout proof.
	org := &stubOrganizer{closeErr: &herdr.Error{Code: "pane_not_found", Message: "already gone"}}
	if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), gone(false)); err != nil {
		t.Fatalf("pane_not_found returned error: %v", err)
	}

	// tab_not_found and workspace_not_found require gone proof to return true.
	for _, code := range []string{"tab_not_found", "workspace_not_found"} {
		org = &stubOrganizer{closeErr: &herdr.Error{Code: code, Message: "gone"}}
		if err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), gone(true)); err != nil {
			t.Fatalf("%s with gone=true failed: %v", code, err)
		}
		err := codexstart.CloseStart(context.Background(), codexstart.NewAbandonedStart(org, created, "w1", ""), gone(false))
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != proto.CodeAgentStartStalled {
			t.Fatalf("%s with gone=false = %v, want CodeAgentStartStalled", code, err)
		}
	}
}

func TestPaneGonePredicate(t *testing.T) {
	if !codexstart.PaneGone(
		[]host.Agent{{PaneID: "w1:p1"}},
		[]host.Agent{{PaneID: "w1:p3"}},
		"w1:p2",
	) {
		t.Fatal("absent pane reported as still present")
	}
	if codexstart.PaneGone([]host.Agent{{PaneID: "w1:p2"}}, nil, "w1:p2") {
		t.Fatal("pane present in layout panes reported as gone")
	}
	if codexstart.PaneGone(nil, []host.Agent{{PaneID: "w1:p2"}}, "w1:p2") {
		t.Fatal("pane present in layout agents reported as gone")
	}
}

// Closing a failed start stops the turn of its own thread once, whatever the archive then answers, and puts it away.
func TestCloseFailedStopsItsTurnOnce(t *testing.T) {
	created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}
	synctest.Test(t, func(t *testing.T) {
		s := &failedSession{archives: []error{errTurnRuns, errTurnRuns}}
		if err := codexstart.CloseFailed(t.Context(), codexstart.NewAbandonedStart(&stubOrganizer{}, created, "w1", "thread-1"), s); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(s.order, ","); got != "delete,stop,archive,interrupt,archive,archive,release" {
			t.Fatalf("cleanup order = %q", got)
		}
	})
}
