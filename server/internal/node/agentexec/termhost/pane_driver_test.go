package termhost

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
)

type paneDriverHost struct {
	host.Host
	keys      [][]string
	err       error
	keyErrs   []error // errors returned by successive SendKeys calls
	closeErr  error
	closes    int
	closePane host.PaneRef
	space     string
	slot      string
}

func (h *paneDriverHost) SendKeys(_ context.Context, pane host.PaneRef, keys ...string) error {
	h.keys = append(h.keys, append([]string(nil), keys...))
	if len(h.keyErrs) > 0 {
		err := h.keyErrs[0]
		h.keyErrs = h.keyErrs[1:]
		if err != nil {
			return err
		}
		return nil
	}
	if pane.String() != "w1:p1" {
		return errors.New("wrong pane")
	}
	return h.err
}

func (h *paneDriverHost) Close(_ context.Context, pane host.PaneRef, space, slot string) error {
	h.closes++
	h.closePane = pane
	h.space = space
	h.slot = slot
	return h.closeErr
}

func (h *paneDriverHost) RenameSpace(_ context.Context, _, _ string) error { return nil }
func (h *paneDriverHost) RenameSlot(_ context.Context, _, _ string) error  { return nil }

func TestPaneDriverInterrupt(t *testing.T) {
	pane := host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}
	for _, c := range []struct {
		name string
		err  error
		want agentexec.InterruptOutcome
	}{
		{"one esc", nil, agentexec.InterruptRequested},
		{"a refused key", errors.New("busy"), 0},
		{"a gone pane", &herdr.Error{Code: "pane_not_found", Message: "pane not found"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &paneDriverHost{err: c.err}
			got, err := NewPaneDriver(h, pane).Interrupt(t.Context(), agentexec.SessionBinding("sess-1"), agentexec.InterruptRequest{})
			if got != c.want || err != c.err {
				t.Errorf("Interrupt = %v, %v; want %v and the host's own error %v", got, err, c.want, c.err)
			}
			if keys := keyNames(h.keys); len(keys) != 1 || keys[0] != "esc" || len(h.keys[0]) != 1 {
				t.Errorf("keys = %v, want one esc", h.keys)
			}
		})
	}
}

// inBubble runs a subtest on fake time, which passes the waits after the two presses.
func inBubble(fn func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) { synctest.Test(t, fn) }
}

func TestPaneDriverCloseSequence(t *testing.T) {
	pane := host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}
	notFound := &herdr.Error{Code: "pane_not_found", Message: "pane not found"}

	t.Run("two ctrl+c then organizer close with space and slot", inBubble(func(t *testing.T) {
		h := &paneDriverHost{}
		beforeCalls := 0
		d := NewPaneCloseDriver(h, h, pane, "w1", "w1:t1", func() error { beforeCalls++; return nil })
		ans, err := d.Close(context.Background(), agentexec.SessionBinding("sess-1"), agentexec.CloseRequest{})
		if err != nil || ans.RetirementToken != "" {
			t.Fatalf("Close = %+v, %v", ans, err)
		}
		if got := keyNames(h.keys); len(got) != 2 || got[0] != "ctrl+c" || got[1] != "ctrl+c" {
			t.Fatalf("keys = %v, want two ctrl+c", got)
		}
		if h.closes != 1 || h.space != "w1" || h.slot != "w1:t1" || h.closePane != pane {
			t.Fatalf("organizer close = %+v space=%q slot=%q calls=%d", h.closePane, h.space, h.slot, h.closes)
		}
		if beforeCalls != 3 {
			t.Fatalf("before calls = %d, want before each press and before close", beforeCalls)
		}
	}))

	t.Run("ignores a non-pane-not-found key error and still closes", inBubble(func(t *testing.T) {
		h := &paneDriverHost{keyErrs: []error{errors.New("busy"), nil}}
		d := NewPaneCloseDriver(h, h, pane, "w1", "w1:t1", nil)
		if _, err := d.Close(context.Background(), agentexec.SessionBinding("sess-1"), agentexec.CloseRequest{}); err != nil {
			t.Fatalf("Close error = %v, want ignored key error", err)
		}
		if h.closes != 1 {
			t.Fatalf("closes = %d, want one after the ignored error", h.closes)
		}
	}))

	t.Run("a gone pane on ctrl+c stops and returns the error without closing", func(t *testing.T) {
		h := &paneDriverHost{keyErrs: []error{notFound}}
		d := NewPaneCloseDriver(h, h, pane, "w1", "w1:t1", nil)
		_, err := d.Close(context.Background(), agentexec.SessionBinding("sess-1"), agentexec.CloseRequest{})
		if !herdr.IsPaneNotFound(err) {
			t.Fatalf("error = %v, want pane_not_found", err)
		}
		if len(h.keys) != 1 || h.closes != 0 {
			t.Fatalf("keys=%v closes=%d, want one key and no close", h.keys, h.closes)
		}
	})

	t.Run("organizer pane-not-found is returned unchanged", inBubble(func(t *testing.T) {
		h := &paneDriverHost{closeErr: notFound}
		d := NewPaneCloseDriver(h, h, pane, "w1", "w1:t1", nil)
		_, err := d.Close(context.Background(), agentexec.SessionBinding("sess-1"), agentexec.CloseRequest{})
		if !herdr.IsPaneNotFound(err) {
			t.Fatalf("error = %v, want pane_not_found", err)
		}
	}))

	t.Run("a failing recheck stops before any key", func(t *testing.T) {
		h := &paneDriverHost{}
		want := errors.New("not retiring")
		d := NewPaneCloseDriver(h, h, pane, "w1", "w1:t1", func() error { return want })
		_, err := d.Close(context.Background(), agentexec.SessionBinding("sess-1"), agentexec.CloseRequest{})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want recheck error", err)
		}
		if len(h.keys) != 0 || h.closes != 0 {
			t.Fatalf("keys=%v closes=%d, want none", h.keys, h.closes)
		}
	})
}

func TestPaneDriverQuit(t *testing.T) {
	pane := host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}

	t.Run("two ctrl+c and no organizer close", inBubble(func(t *testing.T) {
		h := &paneDriverHost{}
		beforeCalls := 0
		d := NewPaneDriver(h, pane)
		err := d.Quit(context.Background(), func() error { beforeCalls++; return nil })
		if err != nil {
			t.Fatalf("Quit error = %v", err)
		}
		if got := keyNames(h.keys); len(got) != 2 || got[0] != "ctrl+c" || got[1] != "ctrl+c" {
			t.Fatalf("keys = %v, want two ctrl+c", got)
		}
		if h.closes != 0 || beforeCalls != 2 {
			t.Fatalf("closes=%d before=%d, want no close and two rechecks", h.closes, beforeCalls)
		}
	}))

	t.Run("any key error stops and is returned", func(t *testing.T) {
		h := &paneDriverHost{keyErrs: []error{errors.New("busy")}}
		d := NewPaneDriver(h, pane)
		err := d.Quit(context.Background(), nil)
		if err == nil || err.Error() != "busy" {
			t.Fatalf("error = %v, want the key error unchanged", err)
		}
		if len(h.keys) != 1 {
			t.Fatalf("keys = %v, want one press", h.keys)
		}
	})

	t.Run("recheck failure stops before any key", func(t *testing.T) {
		h := &paneDriverHost{}
		want := errors.New("changed")
		d := NewPaneDriver(h, pane)
		if err := d.Quit(context.Background(), func() error { return want }); !errors.Is(err, want) {
			t.Fatalf("error = %v, want recheck error", err)
		}
		if len(h.keys) != 0 {
			t.Fatalf("keys = %v, want none", h.keys)
		}
	})
}

func keyNames(calls [][]string) []string {
	names := make([]string, 0, len(calls))
	for _, keys := range calls {
		if len(keys) > 0 {
			names = append(names, keys[0])
		}
	}
	return names
}
