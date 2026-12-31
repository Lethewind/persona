package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// switching is one switch of a disposable hub (build 1) to the release of a staging (build 2). Every effect on the
// hub is written down with what is on disk at that moment.
type switching struct {
	*staging
	target  string
	deps    SwitchDeps
	cutover installupgrade.CutoverPlan
	did     []string
	fail    map[string]error // the effects that fail
}

func newSwitching(t *testing.T, source string) *switching {
	t.Helper()
	s := &switching{staging: newStaging(t, source, ""), fail: map[string]error{}}
	dir, built := s.staging.deps.Dir, filepath.Join(s.made, "manifest.json")
	sameClients := func(m *update.Manifest) {
		m.Protocol, m.MinClientProtocol, m.MinAppBuild = proto.Protocol, proto.MinClientProtocol, proto.MinAppBuild
	}
	sameClients(s.release.Manifest)
	var made update.Manifest // what a build made on this computer declares
	if ok, err := update.Load(built, &made); err != nil {
		t.Fatal(err)
	} else if ok {
		sameClients(&made)
		check(t, update.Save(built, &made))
	}
	s.target = filepath.Join(filepath.Dir(dir), "personad")
	for _, name := range []string{"personad", "persona-hub"} {
		check(t, os.WriteFile(filepath.Join(filepath.Dir(dir), name), []byte("old"), 0o700))
	}
	effect := func(name string) error { s.did = append(s.did, name+": "+s.onDisk(t)); return s.fail[name] }
	quiet := func(name string) func() { return func() { _ = effect(name) } }
	s.deps = SwitchDeps{
		Rollback: RollbackDeps{Dir: dir, ConfigDir: filepath.Dir(dir), Logf: t.Logf, Exec: func(string) error { return effect("exec") }},
		From:     update.Pending{FromVersion: "1.0.0", FromBuild: 1, Started: time.Now(), Online: []string{"box"}, Auto: true, HealthURL: "http://hub/health"},
		Self:     func() (string, error) { return s.target, nil },
		Claim:    func() error { return effect("claim") }, Recorded: quiet("recorded"),
		PrepareControlled: func(p *update.Pending, plan installupgrade.CutoverPlan) error {
			if err := effect("prepare controlled"); err != nil {
				return err
			}
			return PrepareControlled(PrepareControlledDeps{Dir: dir, Logf: t.Logf}, p, plan)
		},
		ClearProgress: quiet("clear progress"), QuiesceWait: time.Minute,
		PauseWriters: func(context.Context) error { return effect("pause writers") },
		PauseAll:     func(context.Context) error { return effect("pause all") },
		AskAssistant: func() error { return effect("ask assistant") }, Resume: quiet("resume"),
		DetachWeb: func(p *update.Pending) error {
			if err := effect("detach web"); err != nil {
				return err
			}
			return update.DetachDevelopmentWeb(dir, filepath.Join(filepath.Dir(dir), "web"), p)
		},
		SwitchControlled: func(update.Pending) error { return effect("switch controlled") },
		Restarting:       quiet("restarting"),
		StartWatch:       func(string, string) error { return effect("watch") },
		ConfirmIdle:      func() error { return effect("confirm idle") },
	}
	return s
}

// withEdge hands over through an Edge, which refuses for shown when the handover fails.
func (s *switching) withEdge(t *testing.T, shown error) {
	s.deps.Handover = func(_ context.Context, run string, build int64) (error, error) {
		if run != s.target || build != 2 {
			t.Errorf("handed over to %s, build %d", run, build)
		}
		s.did = append(s.did, "hand over: "+s.onDisk(t))
		return shown, s.fail["hand over"]
	}
}

func (s *switching) run(t *testing.T) (*SwitchTxn, bool, error) {
	t.Helper()
	_, a, err := s.prepare(false)
	check(t, err)
	txn := NewSwitch(s.deps, PlanSwitch(a, s.target, s.cutover, nil))
	if len(s.did) != 0 {
		t.Fatalf("planning a switch did %q", s.did)
	}
	waitAgain, err := txn.Run(t.Context())
	return txn, waitAgain, err
}

// onDisk is the programs in place and what the two records say, in a few words.
func (s *switching) onDisk(t *testing.T) string {
	t.Helper()
	dir, out := s.staging.deps.Dir, []string(nil)
	for _, name := range append([]string{"personad"}, update.ProgramNames...) {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(s.target), name))
		switch {
		case err == nil && string(body) == "old":
			out = append(out, "old")
		case err == nil:
			out = append(out, "new")
		default:
			out = append(out, "-")
		}
	}
	for name, path := range map[string]string{"pending": update.PendingPath(dir), "adopting": update.DevelopmentAdoptionPath(dir)} {
		var p update.Pending
		if ok, err := update.Load(path, &p); err != nil {
			t.Error(err)
		} else if ok {
			out = append(out, fmt.Sprintf("%s(recovery=%t complete=%t)", name, p.RecoveryReady, p.InstallComplete))
		}
	}
	slices.Sort(out[1+len(update.ProgramNames):]) // the records
	return strings.Join(out, " ")
}

func (s *switching) requireDid(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(s.did, want) {
		t.Errorf("did\n  %s\nwant\n  %s", strings.Join(s.did, "\n  "), strings.Join(want, "\n  "))
	}
}

// What is on disk (onDisk) at the points a crash can hit: programs, then records.
const (
	untouched = "old old -"
	reserved  = "old old - adopting(recovery=false complete=false)"
	saved     = "old old - pending(recovery=true complete=false)"
	replaced  = "new new - pending(recovery=true complete=true)"

	attemptSaved    = "old old - adopting(recovery=true complete=false)"
	attemptSwapped  = "new new - adopting(recovery=true complete=false)"
	attemptReplaced = "new new - adopting(recovery=true complete=false) pending(recovery=true complete=true)"
)

// The way back is on disk before anything else changes: before the writers pause, and before the first program is
// replaced. Only a complete record is handed over.
func TestSwitchRecordsTheWayBackBeforeEachStep(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		edit   func(*testing.T, *switching)
		want   []string
	}{
		"release": {source: "stable", want: []string{"watch: " + replaced, "restarting: " + replaced, "confirm idle: " + replaced, "exec: " + replaced}},
		"release for other clients": {source: "beta", edit: func(_ *testing.T, s *switching) { s.release.Manifest.Protocol++ },
			want: []string{"pause writers: " + saved, "watch: " + replaced, "restarting: " + replaced, "confirm idle: " + replaced, "exec: " + replaced}},
		"release behind an Edge": {source: "stable", edit: func(t *testing.T, s *switching) { s.withEdge(t, nil) },
			want: []string{"restarting: " + replaced, "hand over: " + replaced}},
		"the watchdog does not start": {source: "stable", edit: func(_ *testing.T, s *switching) { s.fail["watch"] = errors.New("fixture") },
			want: []string{"watch: " + replaced, "restarting: " + replaced, "confirm idle: " + replaced, "exec: " + replaced}},
		"development build": {source: "development", edit: func(t *testing.T, s *switching) { s.withEdge(t, nil) },
			want: []string{"claim: " + untouched, "recorded: " + reserved, "detach web: " + attemptSwapped, "restarting: " + attemptReplaced, "hand over: " + attemptReplaced}},
		"saved version with the older tool layout": {source: "saved", edit: func(t *testing.T, s *switching) { s.withEdge(t, nil) },
			want: []string{"claim: " + untouched, "recorded: " + reserved, "pause writers: " + attemptSaved, "ask assistant: " + attemptSaved, "pause all: " + attemptSaved,
				"detach web: " + attemptSwapped, "restarting: " + attemptReplaced, "hand over: " + attemptReplaced}},
		"controlled": {source: "stable", edit: func(t *testing.T, s *switching) { s.cutover = seedCutoverPlan(t); s.withEdge(t, nil) },
			want: []string{"prepare controlled: " + untouched, "pause writers: " + saved, "switch controlled: " + replaced}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSwitching(t, tc.source)
			if tc.edit != nil {
				tc.edit(t, s)
			}
			if _, waitAgain, err := s.run(t); waitAgain || err != nil {
				t.Fatalf("wait again %t, %v", waitAgain, err)
			}
			s.requireDid(t, tc.want...)
		})
	}
}

// Whatever fails while this process still owns the way back, it ends the same: the old programs, no record, and a hub
// that takes writes. Only a hub that became busy at the last moment waits again.
func TestSwitchGoesBackFromEveryStep(t *testing.T) {
	boom, busy, shown := errors.New("fixture failure"), IdleRefusal("box", "session_busy_or_unknown"), errors.New("what the status shows")
	otherClients := func(_ *testing.T, s *switching) { s.release.Manifest.Protocol++ }
	edge := func(t *testing.T, s *switching) { otherClients(t, s); s.withEdge(t, shown) }
	controlled := func(t *testing.T, s *switching) { s.cutover = seedCutoverPlan(t) }
	noStart := func(err error) error { return i18n.Err("hub-selfupdate.err_no_start", i18n.Args{"error": err.Error()}) }
	for _, tc := range []struct {
		name, source, step string
		edit               func(*testing.T, *switching)
		err                error
		want               error
		waitAgain          bool
		after              []string // what the hub is asked for once the step failed
	}{
		{name: "cancelled at the last moment", source: "development", step: "claim", err: context.Canceled, want: context.Canceled},
		{name: "no attempt for a controlled switch", source: "stable", step: "prepare controlled", edit: controlled, err: boom, want: boom},
		{name: "a write does not end", source: "stable", step: "pause writers", edit: otherClients, err: context.DeadlineExceeded, want: context.DeadlineExceeded, after: []string{"resume"}},
		{name: "a computer became busy before the assistant stops", source: "saved", step: "ask assistant", err: busy, want: busy, waitAgain: true, after: []string{"resume"}},
		{name: "the assistant does not stop", source: "saved", step: "pause all", err: boom, want: boom, after: []string{"resume"}},
		{name: "the Web cannot move", source: "development", step: "detach web", err: boom, want: boom},
		{name: "the Edge finds the hub busy", source: "stable", step: "hand over", edit: edge, err: fmt.Errorf("edge: %w", hubedge.ErrBusy), want: shown, waitAgain: true, after: []string{"resume"}},
		{name: "a computer refuses the Edge", source: "development", step: "hand over", edit: edge, err: busy, want: shown, waitAgain: true},
		{name: "the new version does not start", source: "stable", step: "hand over", edit: edge, err: boom, want: noStart(boom), after: []string{"resume"}},
		{name: "a controlled switch finds the hub busy", source: "stable", step: "switch controlled", edit: controlled, err: hubedge.ErrBusy, want: hubedge.ErrBusy, after: []string{"clear progress", "resume"}},
		{name: "busy again before a restart", source: "stable", step: "confirm idle", err: boom, want: boom},
		{name: "the restart fails", source: "saved", step: "exec", err: boom, want: boom, after: []string{"resume"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSwitching(t, tc.source)
			if tc.edit != nil {
				tc.edit(t, s)
			}
			s.fail[tc.step] = tc.err
			txn, waitAgain, err := s.run(t)
			if waitAgain != tc.waitAgain || err == nil || i18n.Localize(err, i18n.En) != i18n.Localize(tc.want, i18n.En) {
				t.Errorf("wait again %t, %v; want %t, %v", waitAgain, err, tc.waitAgain, tc.want)
			}
			if earlier, unrestored := txn.Retained(); earlier || unrestored {
				t.Errorf("a complete way back left something to recovery: %t, %t", earlier, unrestored)
			}
			if got := s.onDisk(t); got != untouched {
				t.Errorf("left %q", got)
			}
			if status, err := InstallState(s.staging.deps.Dir).Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
				t.Errorf("the attempt stayed in phase %v, %v", status.Phase(), err)
			}
			at := slices.IndexFunc(s.did, func(d string) bool { return strings.HasPrefix(d, tc.step+": ") })
			var after []string
			for _, d := range s.did[at+1:] {
				after = append(after, strings.SplitN(d, ":", 2)[0])
				if !strings.Contains(d, ": "+untouched) || strings.Contains(d, "pending(") {
					t.Errorf("%s before the old programs were back and pending.json was gone", d)
				}
			}
			if at < 0 || !slices.Equal(after, tc.after) {
				t.Errorf("did %q, want %q after %s", s.did, tc.after, tc.step)
			}
		})
	}
}

// When a program cannot be put back, two versions may be on disk. The records stay, writes stay paused and nothing else
// is undone: the next start finishes it.
func TestSwitchThatCannotRestoreKeepsEverything(t *testing.T) {
	for _, source := range []string{"stable", "saved"} {
		t.Run(source, func(t *testing.T) {
			s := newSwitching(t, source)
			s.release.Manifest.Protocol++ // both pause the writers
			s.deps.Rollback.Exec = func(string) error {
				return errors.Join(os.Remove(filepath.Join(filepath.Dir(s.target), "persona-hub.prev")), hubedge.ErrBusy)
			}
			txn, waitAgain, err := s.run(t)
			if waitAgain || !errors.Is(err, hubedge.ErrBusy) {
				t.Errorf("wait again %t, %v", waitAgain, err)
			}
			if earlier, unrestored := txn.Retained(); earlier || !unrestored {
				t.Errorf("retained %t, %t", earlier, unrestored)
			}
			want := "old new -" + strings.TrimPrefix(map[string]string{"stable": replaced, "saved": attemptReplaced}[source], "new new -")
			if got := s.onDisk(t); got != want {
				t.Errorf("left %q, want %q", got, want)
			}
			if slices.ContainsFunc(s.did, func(d string) bool { return strings.HasPrefix(d, "resume") }) {
				t.Errorf("a hub with programs of two versions takes writes: %q", s.did)
			}
		})
	}
}

// The running programs cannot be saved, so nothing is replaced. The attempt that was announced must not hold back the
// next update.
func TestSwitchThatCannotSaveTheProgramsEndsItsAttempt(t *testing.T) {
	s := newSwitching(t, "development")
	s.deps.Recorded = func() {
		check(t, os.Mkdir(s.target+".prev", 0o700))
	}
	txn, waitAgain, err := s.run(t)
	var rename *os.LinkError
	if waitAgain || !errors.As(err, &rename) || rename.New != s.target+".prev" {
		t.Errorf("wait again %t, %v", waitAgain, err)
	}
	if earlier, unrestored := txn.Retained(); earlier || unrestored {
		t.Errorf("retained %t, %t", earlier, unrestored)
	}
	if got := s.onDisk(t); got != untouched {
		t.Errorf("left %q", got)
	}
	s.requireDid(t, "claim: "+untouched)
}

// A record that is already there belongs to another update: a switch does not touch it, nor anything else.
func TestSwitchLeavesAnEarlierRecoveryAlone(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		s := newSwitching(t, "development")
		dir := s.staging.deps.Dir
		pending := update.PendingPath(dir)
		check(t, update.Save(pending, update.Pending{FromBuild: 7}))
		if claimed { // by the watchdog or the Edge
			check(t, update.ClaimPending(pending))
		}
		before := s.onDisk(t)
		txn, waitAgain, err := s.run(t)
		if waitAgain || !errors.Is(err, ErrUpgradeRecovery) {
			t.Errorf("claimed %t: wait again %t, %v", claimed, waitAgain, err)
		}
		if earlier, unrestored := txn.Retained(); !earlier || unrestored {
			t.Errorf("claimed %t: retained %t, %t", claimed, earlier, unrestored)
		}
		if after := s.onDisk(t); after != before || !update.HasPendingRecovery(dir) || len(s.did) != 0 {
			t.Errorf("claimed %t: %q became %q; did %q", claimed, before, after, s.did)
		}
	}
}

// The record names everything the way back, the next start and the confirmation need.
func TestSwitchRecordContents(t *testing.T) {
	s := newSwitching(t, "saved")
	s.release.Manifest.Nodes = nil
	hub := filepath.Join(filepath.Dir(s.target), "persona-hub")
	s.deps.Self = func() (string, error) { return hub, nil }
	s.deps.Handover = func(_ context.Context, run string, build int64) (error, error) {
		if run != hub || build != 2 {
			t.Errorf("handed over to %s, build %d", run, build)
		}
		return nil, nil
	}
	backup := &update.DevelopmentBackup{ID: "snapshot-now"}
	_, a, err := s.prepare(false)
	check(t, err)
	if waitAgain, err := NewSwitch(s.deps, PlanSwitch(a, s.target, s.cutover, backup)).Run(t.Context()); waitAgain || err != nil {
		t.Fatal(waitAgain, err)
	}
	var p update.Pending
	ok, err := update.Load(update.PendingPath(s.staging.deps.Dir), &p)
	check(t, err)
	r, from := a.selection.release, s.deps.From
	if !ok || p.FromVersion != from.FromVersion || p.FromBuild != 1 || !p.Started.Equal(from.Started) || !slices.Equal(p.Online, from.Online) || !p.Auto || p.HealthURL != from.HealthURL {
		t.Errorf("about the running hub: %+v", p)
	}
	if p.ToVersion != r.Manifest.Version || p.ToBuild != 2 || p.Development == nil || p.Development.Commit != r.Development.Commit || p.Backup == nil || p.Backup.ID != backup.ID ||
		p.Nodes != a.nodes || p.Nodes == "" || string(p.HubPreflight) != string(r.Manifest.HubPreflight) {
		t.Errorf("about the update: %+v", p)
	}
	if p.Target != s.target || p.Prev != s.target+".prev" || p.Run != hub || !slices.Equal(p.Programs, []update.Swapped{{Target: hub, Prev: hub + ".prev"}}) || p.PID != os.Getpid() || !slices.Equal(p.Args, os.Args) {
		t.Errorf("about the programs: %+v", p)
	}
}

// Every reason to pause the writers counts on its own, and a controlled switch saves every program the hub may run.
func TestSwitchPlan(t *testing.T) {
	for name, tc := range map[string]struct {
		source   string
		edit     func(*testing.T, *switching)
		pauses   bool
		programs []string
	}{
		"same clients":        {source: "stable", programs: []string{"persona-hub"}},
		"another protocol":    {source: "stable", edit: func(_ *testing.T, s *switching) { s.release.Manifest.Protocol++ }, pauses: true, programs: []string{"persona-hub"}},
		"another client rule": {source: "stable", edit: func(_ *testing.T, s *switching) { s.release.Manifest.MinClientProtocol++ }, pauses: true, programs: []string{"persona-hub"}},
		"another app build":   {source: "stable", edit: func(_ *testing.T, s *switching) { s.release.Manifest.MinAppBuild++ }, pauses: true, programs: []string{"persona-hub"}},
		"older tool layout":   {source: "saved", pauses: true, programs: []string{"persona-hub"}},
		"controlled":          {source: "stable", edit: func(t *testing.T, s *switching) { s.cutover = seedCutoverPlan(t) }, pauses: true, programs: update.ProgramNames},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSwitching(t, tc.source)
			if tc.edit != nil {
				tc.edit(t, s)
			}
			_, a, err := s.prepare(false)
			check(t, err)
			plan := PlanSwitch(a, s.target, s.cutover, nil)
			var programs []string
			for _, p := range plan.programs() {
				if filepath.Dir(p.Target) != filepath.Dir(s.target) || p.Prev != "" {
					t.Errorf("program %+v", p)
				}
				programs = append(programs, filepath.Base(p.Target))
			}
			if plan.pausesWriters() != tc.pauses || !slices.Equal(programs, tc.programs) {
				t.Errorf("pauses %t, saves %q", plan.pausesWriters(), programs)
			}
		})
	}
}
