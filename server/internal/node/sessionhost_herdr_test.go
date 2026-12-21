//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// ptyTestSource is a scriptable herdrPaneSource: the agent panes herdr lists, each pane's shell pid (a pane without
// one is gone), the frames an observer of a pane gets, and what was typed and closed.
type ptyTestSource struct {
	mu     sync.Mutex
	agents []host.Agent
	shells map[string]int
	frames map[string][]host.Frame
	typed  []string
	closed []string
}

func newPTYTestSource(agents ...host.Agent) *ptyTestSource {
	return &ptyTestSource{agents: agents, shells: map[string]int{}, frames: map[string][]host.Frame{}}
}

func (s *ptyTestSource) setShell(pane string, pid int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pid == 0 {
		delete(s.shells, pane)
		return
	}
	s.shells[pane] = pid
}

func (s *ptyTestSource) AgentPanes(context.Context) ([]host.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *ptyTestSource) OwnSession() string { return "own" }

func (s *ptyTestSource) PaneShell(_ context.Context, pane string) (int, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pid, ok := s.shells[pane]
	return pid, "server-1", ok, nil
}

func (s *ptyTestSource) Observe(ctx context.Context, pane string, fn func(host.Frame)) error {
	s.mu.Lock()
	frames := slices.Clone(s.frames[pane])
	s.mu.Unlock()
	for _, f := range frames {
		fn(f)
	}
	<-ctx.Done()
	return ctx.Err()
}

func (s *ptyTestSource) SendText(_ context.Context, pane, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.typed = append(s.typed, pane+"="+text)
	return nil
}

func (s *ptyTestSource) ClosePane(_ context.Context, pane string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = append(s.closed, pane)
	delete(s.shells, pane)
	return nil
}

func ptyTestHost(src *ptyTestSource) *herdrSessionHost {
	h := newHerdrSessionHost(src)
	h.SetStartMark(func(pid int) string { return fmt.Sprintf("test:%d", pid) })
	return h
}

// ptyTestPanes: a Claude pane on the own server and a Codex pane in the named session "build", both with a shell.
func ptyTestPanes() *ptyTestSource {
	src := newPTYTestSource(
		host.Agent{Agent: "claude", PaneID: "w1:p1"},
		host.Agent{Agent: "codex", PaneID: "@build:w2:p3"},
	)
	src.setShell("w1:p1", 101)
	src.setShell("@build:w2:p3", 202)
	return src
}

func TestHerdrSessionHostListsTerminalAgents(t *testing.T) {
	src := ptyTestPanes()
	src.agents = append(src.agents,
		host.Agent{PaneID: "w1:p2"},                                       // a shell, no agent
		host.Agent{Agent: "claude", PaneID: "w1:p4", RestoreFailed: true}, // a saved pane herdr could not bring back
		host.Agent{Agent: "claude", PaneID: "w1:p5"},                      // closed before its shell was read
	)
	src.setShell("w1:p2", 103)
	src.setShell("w1:p4", 104)
	h := ptyTestHost(src)
	if h.Kind() != sessionhost.KindPTY {
		t.Fatalf("Kind = %q, want pty", h.Kind())
	}
	got, err := h.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("List = %+v, want the two agent panes", got)
	}
	want := []struct {
		conv, runtime, pane, session string
		pid                          int
	}{
		{"w1:p1", "terminal:claude", "w1:p1", "own", 101},
		{"@build:w2:p3", "terminal:codex", "w2:p3", "build", 202},
	}
	for i, w := range want {
		e := got[i]
		if string(e.Conv) != w.conv || e.Runtime != w.runtime || e.HostImpl != sessionhost.ImplHerdr ||
			e.ChildPID != w.pid || e.ChildStart != fmt.Sprintf("test:%d", w.pid) || e.HostStart != "server-1" ||
			e.Phase != sessionhost.PhaseRunning || e.Companion {
			t.Errorf("entry %d = %+v", i, e)
		}
		var blob herdrPaneBlob
		if err := json.Unmarshal(e.AdapterBlob, &blob); err != nil || blob.Pane != w.pane || blob.Session != w.session {
			t.Errorf("entry %d blob = %s (%v), want pane %q session %q", i, e.AdapterBlob, err, w.pane, w.session)
		}
	}
}

func TestHerdrSessionHostProbeAndRelease(t *testing.T) {
	src := ptyTestPanes()
	h := ptyTestHost(src)
	ctx := context.Background()
	ref := sessionhost.Ref{Conv: "w1:p1", Impl: sessionhost.ImplHerdr}
	health, err := h.Probe(ctx, ref)
	if err != nil || !health.Alive || health.Exited || health.ChildPID != 101 || health.ChildStart != "test:101" {
		t.Fatalf("Probe = %+v, %v; want alive with shell 101", health, err)
	}
	if err := h.Release(ctx, ref, "test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(src.closed, []string{"w1:p1"}) {
		t.Fatalf("closed = %v, want the pane", src.closed)
	}
	// A pane herdr no longer has is neither alive nor exited with evidence, and releasing it again closes nothing.
	health, err = h.Probe(ctx, ref)
	if err != nil || health.Alive || health.Exited {
		t.Fatalf("Probe of a gone pane = %+v, %v", health, err)
	}
	if err := h.Release(ctx, ref, "again"); err != nil || len(src.closed) != 1 {
		t.Fatalf("Release of a gone pane = %v, closed %v", err, src.closed)
	}
	if _, err := h.Launch(ctx, sessionhost.LaunchSpec{Conv: "x"}); err == nil {
		t.Fatal("Launch started something; terminal Agents start through the node's start path")
	}
}

func TestHerdrSessionHostStreamCarriesTheCursor(t *testing.T) {
	src := ptyTestPanes()
	src.frames["w1:p1"] = []host.Frame{
		{Seq: 1, Full: true, Data: base64.StdEncoding.EncodeToString([]byte("screen"))},
		{Seq: 2, Data: base64.StdEncoding.EncodeToString([]byte("change"))},
	}
	h := ptyTestHost(src)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ref := sessionhost.Ref{Conv: "w1:p1", Impl: sessionhost.ImplHerdr}
	if cur, err := h.Detach(ref); err != nil || cur != (sessionhost.Cursor{}) {
		t.Fatalf("Detach before any client = %+v, %v", cur, err)
	}
	s, err := h.Attach(ctx, ref, sessionhost.Cursor{OutSeq: 10, InSeq: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []sessionhost.Frame{{Seq: 11, Data: []byte("screen")}, {Seq: 12, Data: []byte("change")}} {
		f, err := s.Next(ctx)
		if err != nil || f.Seq != want.Seq || string(f.Data) != string(want.Data) {
			t.Fatalf("Next = %+v, %v; want %+v", f, err, want)
		}
	}
	for _, in := range []sessionhost.Input{{Seq: 2, Data: []byte("typed before")}, {Seq: 3, Data: []byte("go on")}, {Seq: 3, Data: []byte("go on")}} {
		if err := s.Write(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(src.typed, []string{"w1:p1=go on"}) {
		t.Fatalf("typed = %v, want only input 3, once", src.typed)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if cur, _ := h.Detach(ref); cur != (sessionhost.Cursor{OutSeq: 12, InSeq: 3}) {
		t.Fatalf("Detach = %+v, want out 12 in 3", cur)
	}
	if _, err := h.Attach(ctx, sessionhost.Ref{Conv: "w9:p9", Impl: sessionhost.ImplHerdr}, sessionhost.Cursor{}); err == nil {
		t.Fatal("Attach to a pane herdr does not have succeeded")
	}
	never, err := h.Attach(ctx, ref, sessionhost.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := never.Close(); err != nil { // a stream never read started no observer
		t.Fatal(err)
	}
}

// ptyTestStdioHost is a stdio host holding fixed headless sessions, all alive.
type ptyTestStdioHost struct{ entries []sessionhost.Hosted }

func (h ptyTestStdioHost) Kind() sessionhost.Kind { return sessionhost.KindStdio }
func (h ptyTestStdioHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("not here")
}
func (h ptyTestStdioHost) List(context.Context) ([]sessionhost.Hosted, error) {
	return slices.Clone(h.entries), nil
}
func (h ptyTestStdioHost) Attach(context.Context, sessionhost.Ref, sessionhost.Cursor) (sessionhost.Stream, error) {
	return ptyTestNopStream{}, nil
}
func (h ptyTestStdioHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}
func (h ptyTestStdioHost) Probe(context.Context, sessionhost.Ref) (sessionhost.Health, error) {
	return sessionhost.Health{Alive: true}, nil
}
func (h ptyTestStdioHost) Release(context.Context, sessionhost.Ref, string) error { return nil }

type ptyTestNopStream struct{}

func (ptyTestNopStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	<-ctx.Done()
	return sessionhost.Frame{}, ctx.Err()
}
func (ptyTestNopStream) Write(context.Context, sessionhost.Input) error { return nil }
func (ptyTestNopStream) Close() error                                   { return nil }

// ptyTestSpawner runs between in place of starting the next node; the old node's rollback restores nothing.
type ptyTestSpawner struct{ between func() }

func (s ptyTestSpawner) Spawn(context.Context, sessionhost.Snapshot) error {
	if s.between != nil {
		s.between()
	}
	return nil
}
func (ptyTestSpawner) Rollback(context.Context, sessionhost.Snapshot, sessionhost.Report) error {
	return nil
}

type ptyTestLocker struct{}

func (ptyTestLocker) Freeze(context.Context) error { return nil }
func (ptyTestLocker) Thaw()                        {}

// ptyTestHeadless is a stdio host holding one headless session.
func ptyTestHeadless() ptyTestStdioHost {
	return ptyTestStdioHost{entries: []sessionhost.Hosted{{
		Conv: "conv-headless", Runtime: "claude", HostImpl: sessionhost.ImplNodeRunner, Phase: sessionhost.PhaseRunning,
	}}}
}

// ptyTestHandover runs one handover over a headless session and the two terminal panes, with between run where the
// next node would start.
func ptyTestHandover(t *testing.T, src *ptyTestSource, between func()) (sessionhost.Report, sessionhost.Snapshot, error) {
	t.Helper()
	stdio := ptyTestHeadless()
	store := handover.NewStore(t.TempDir())
	c, err := handover.New(store, writeSessionHosts(stdio, ptyTestHost(src), true), ptyTestSpawner{between: between}, ptyTestLocker{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	report, attached, err := c.Run(ctx, "update-1")
	for _, a := range attached {
		_ = a.Stream.Close()
	}
	snap, serr := store.Read(1)
	if serr != nil {
		t.Fatalf("read generation 1: %v", serr)
	}
	return report, snap, err
}

func TestHandoverCountsTerminalAgentsWithHeadlessSessions(t *testing.T) {
	report, snap, err := ptyTestHandover(t, ptyTestPanes(), nil)
	if err != nil || !report.Committed() {
		t.Fatalf("handover = %+v, %v; want committed", report, err)
	}
	if report.Before != 3 || report.Reattached != 3 || report.Finished != 0 || report.DigestBefore != report.DigestAfter || report.DigestBefore != snap.Digest {
		t.Fatalf("report = %+v, want 3 before, 3 reattached and one digest", report)
	}
	impls := map[sessionhost.HostImpl]int{}
	for _, e := range snap.Entries {
		impls[e.HostImpl]++
	}
	if impls[sessionhost.ImplNodeRunner] != 1 || impls[sessionhost.ImplHerdr] != 2 {
		t.Fatalf("snapshot entries by host = %v, want 1 noderunner and 2 herdr in the one inventory", impls)
	}
	if snap.Digest != snap.ComputeDigest() {
		t.Fatalf("snapshot digest %s is not its content's %s", snap.Digest, snap.ComputeDigest())
	}
	if !snapshotListsHerdr(snap) || len(readSessionHosts(ptyTestHeadless(), ptyTestHost(ptyTestPanes()), snap)) != 2 {
		t.Fatal("a snapshot that lists panes is not taken over with the pty host")
	}
}

func TestHandoverFailsWhenAPaneIsLost(t *testing.T) {
	src := ptyTestPanes()
	report, _, err := ptyTestHandover(t, src, func() { src.setShell("@build:w2:p3", 0) })
	if !errors.Is(err, handover.ErrRolledBack) || report.Committed() {
		t.Fatalf("handover = %+v, %v; want rolled back", report, err)
	}
	if report.FailedStage != sessionhost.StageVerify || !slices.Contains(report.Missing, sessionhost.ConvID("@build:w2:p3")) {
		t.Fatalf("report = %+v, want the lost pane missing at verify", report)
	}
}

// A herdr server that restarted (its own upgrade is outside this handover) brings its panes back with new
// shells: the same pane ids, other processes. Verification must not take them for the sessions it handed over.
func TestHandoverFailsWhenAPaneShellWasReplaced(t *testing.T) {
	src := ptyTestPanes()
	report, _, err := ptyTestHandover(t, src, func() { src.setShell("w1:p1", 999) })
	if !errors.Is(err, handover.ErrRolledBack) || !slices.Contains(report.Missing, sessionhost.ConvID("w1:p1")) {
		t.Fatalf("handover = %+v, %v; want the pane with a new shell missing", report, err)
	}
}

func TestHandoverSessionHostsRegistersHerdrOnlyWhenDriven(t *testing.T) {
	stdio := ptyTestStdioHost{}
	if hosts := handoverSessionHosts(stdio, nil); len(hosts) != 1 || hosts[0].Kind() != sessionhost.KindStdio {
		t.Fatalf("without herdr: %d hosts", len(hosts))
	}
	if ptyHostOver(nil, true) != nil {
		t.Fatal("a pty host without a herdr host")
	}
	pty := ptyHostOver(&herdrHost{}, true)
	if pty == nil || !pty.Optional() {
		t.Fatalf("pty host over herdr = %+v, want an optional one", pty)
	}
	hosts := handoverSessionHosts(stdio, pty)
	if len(hosts) != 2 || hosts[0].Kind() != sessionhost.KindStdio || hosts[1].Kind() != sessionhost.KindPTY {
		t.Fatalf("with herdr: %d hosts", len(hosts))
	}
	if _, err := handover.New(handover.NewStore(t.TempDir()), hosts, ptyTestSpawner{}, ptyTestLocker{}); err != nil {
		t.Fatalf("a coordinator over the registered hosts: %v", err)
	}
	var n *Node
	if hosts := handoverWriteHosts(stdio, n.handoverHerdr()); len(hosts) != 1 {
		t.Fatalf("a node without herdr writes with %d hosts", len(hosts))
	}
}

// ① A snapshot from an image without the pty host lists no pane. The next node, which has one, takes it over
// with the stdio host alone: the panes herdr holds are not that handover's, and counting them would fail it.
func TestSnapshotWithoutPtyHostIsTakenOverWithoutThePanes(t *testing.T) {
	store := handover.NewStore(t.TempDir())
	snap, err := store.Write(sessionhost.Snapshot{Generation: 1, CreatedAt: time.Now(), Entries: ptyTestHeadless().entries})
	if err != nil {
		t.Fatal(err)
	}
	src := ptyTestPanes() // herdr holds two Agents meanwhile
	hosts := readSessionHosts(ptyTestHeadless(), ptyTestHost(src), snap)
	if len(hosts) != 1 || snapshotListsHerdr(snap) {
		t.Fatalf("a snapshot without the pty host is read with %d hosts", len(hosts))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := handover.New(store, hosts, ptyTestSpawner{}, ptyTestLocker{})
	if err != nil {
		t.Fatal(err)
	}
	report, attached, err := c.Resume(ctx, 1)
	for _, a := range attached {
		_ = a.Stream.Close()
	}
	if err != nil || !report.Committed() || report.Before != 1 || report.Reattached != 1 || len(report.Unexpected) != 0 {
		t.Fatalf("Resume = %+v, %v; want the headless session alone taken over", report, err)
	}

	// Without the gate the same snapshot fails: the panes are held but not listed.
	other := handover.NewStore(t.TempDir())
	if _, err := other.Write(snap); err != nil {
		t.Fatal(err)
	}
	ungated, err := handover.New(other, []sessionhost.Host{ptyTestHeadless(), ptyTestHost(src)}, ptyTestSpawner{}, ptyTestLocker{})
	if err != nil {
		t.Fatal(err)
	}
	report, _, err = ungated.Resume(ctx, 1)
	if err == nil || len(report.Unexpected) != 2 {
		t.Fatalf("ungated Resume = %+v, %v; want the two panes unexpected", report, err)
	}
}

// ② An exit to an image that does not say pty_handover writes no pane, and a herdr that does not answer on the writing
// side holds none: the headless sessions are handed over either way.
func TestSnapshotListsNoPaneForAnImageWithoutPTY(t *testing.T) {
	for _, c := range []struct {
		name   string
		target bool
		down   bool
	}{
		{"target without pty_handover", false, false},
		{"herdr not answering", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := ptyTestPanes()
			pty := ptyTestHost(src)
			pty.SetOptional(true)
			if c.down {
				pty.SetSource(ptyTestDown{src})
			}
			hosts := writeSessionHosts(ptyTestHeadless(), pty, c.target)
			store := handover.NewStore(t.TempDir())
			coord, err := handover.New(store, hosts, ptyTestSpawner{}, ptyTestLocker{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			report, attached, err := coord.Run(ctx, "update-1")
			for _, a := range attached {
				_ = a.Stream.Close()
			}
			if err != nil || !report.Committed() || report.Before != 1 {
				t.Fatalf("handover = %+v, %v; want the headless session alone", report, err)
			}
			snap, err := store.Read(1)
			if err != nil {
				t.Fatal(err)
			}
			if snapshotListsHerdr(snap) || len(snap.Entries) != 1 {
				t.Fatalf("snapshot entries = %+v, want no herdr pane", snap.Entries)
			}
		})
	}
}

// ptyTestDown is a herdr whose listing does not answer.
type ptyTestDown struct{ *ptyTestSource }

func (ptyTestDown) AgentPanes(context.Context) ([]host.Agent, error) {
	return nil, errors.New("herdr: no server")
}

func TestNodeUpdateCheckSaysPTYHandover(t *testing.T) {
	b, err := json.Marshal(nodeupdate.Check{Version: "v2", PTYHandover: PTYHandoverSupported})
	if err != nil || !strings.Contains(string(b), `"pty_handover":true`) {
		t.Fatalf("check = %s, %v", b, err)
	}
	if b, _ := json.Marshal(nodeupdate.Check{Version: "v1"}); strings.Contains(string(b), "pty_handover") {
		t.Fatalf("an image without it says %s", b)
	}
	var old nodeupdate.Check
	if err := json.Unmarshal([]byte(`{"version":"v1","os":"linux","arch":"amd64"}`), &old); err != nil || old.PTYHandover {
		t.Fatalf("an older image's check = %+v, %v; want pty_handover false", old, err)
	}
	SetHandoverTargetPTY(false)
	t.Cleanup(func() { SetHandoverTargetPTY(false) })
	SetHandoverTargetPTY(true)
	if !handoverTargetPTY.Load() {
		t.Fatal("the target's pty_handover was not recorded")
	}
}
