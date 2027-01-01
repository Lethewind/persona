package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/update"
)

// The install-state state machine drives the durable six-phase journal
// (NoAttempt, Prepared, Quiesced, MayCommit, Committed, RollingBack, plus the
// commit-unknown / recovery-blocked / resolved terminals) with randomized
// attempts, IDs and intent kinds. A model oracle mirrors the transition table
// in install_state.go; every action is followed by a fresh re-read and the
// write-admission guards are checked in every phase.

type installSM struct {
	home  string
	store InstallState

	phase   string // durable record phase; "" means no record
	id      AttemptID
	cand    CandidateID
	cutover bool
	manager bool
	build   int64
}

func newInstallSM(home string) *installSM {
	return &installSM{home: home, store: InstallStateAt(home)}
}

func (m *installSM) drawID(t *rapid.T) AttemptID {
	switch rapid.IntRange(0, 3).Draw(t, "idChoice") {
	case 0:
		return m.id
	case 1:
		return AttemptID{}
	case 2:
		return AttemptID{id: "0123456789abcdef0123456789abcdef"}
	default:
		return AttemptID{id: NewCandidateID().String()}
	}
}

// Check is the rapid state-machine invariant hook after every action.
func (m *installSM) Check(t *rapid.T) {
	t.Helper()
	reloaded := InstallStateAt(m.home)
	status, err := reloaded.Inspect()
	if m.phase == "" {
		if err != nil || status.Phase() != NoAttempt() || status.AttemptID() != (AttemptID{}) {
			t.Fatalf("empty model but disk status phase=%q id=%q err=%v", status.Phase(), status.AttemptID().String(), err)
		}
	} else if m.phase == resolved {
		if err != nil {
			t.Fatalf("resolved attempt inspect error: %v", err)
		}
		if status.Phase() != NoAttempt() || !status.Resolved(m.id) {
			t.Fatalf("resolved attempt hidden wrongly: phase=%q resolved=%v", status.Phase(), status.Resolved(m.id))
		}
	} else {
		if err != nil {
			t.Fatalf("active phase %q inspect error: %v", m.phase, err)
		}
		if status.Phase().String() != m.phase {
			t.Fatalf("durable phase = %q, model %q", status.Phase(), m.phase)
		}
		if status.AttemptID() != m.id {
			t.Fatalf("durable attempt = %q, model %q", status.AttemptID().String(), m.id.String())
		}
		if status.CandidateID() != m.cand {
			t.Fatalf("candidate switched on disk: %q vs %q", status.CandidateID().String(), m.cand.String())
		}
	}
	m.checkAdmission(t, reloaded, status, err)
}

func (m *installSM) checkAdmission(t *rapid.T, store InstallState, status InstallStatus, inspectErr error) {
	t.Helper()
	noActiveAttempt := inspectErr == nil && status.Phase() == NoAttempt()
	if err := store.AdmitManagerChanges(); err != nil {
		if noActiveAttempt {
			t.Fatalf("manager changes admitted? blocked in no-attempt: %v", err)
		}
		if !errors.Is(err, ErrInstallState) {
			t.Fatalf("manager admission error %v does not wrap ErrInstallState", err)
		}
	} else if !noActiveAttempt {
		t.Fatalf("manager changes allowed during active phase %q", status.Phase())
	}
	if !noActiveAttempt {
		if err := store.ManagerRecoveryError(); !errors.Is(err, ErrInstallState) {
			t.Fatalf("ManagerRecoveryError=%v does not wrap ErrInstallState", err)
		}
	}
	for _, build := range []int64{0, m.build, m.build + 1, 1 << 40} {
		err := store.AdmitBuiltin(build)
		wantOK := noActiveAttempt ||
			(status.Phase() == Committed() && status.Intent().IsCutoverBuild(build))
		if wantOK && err != nil {
			t.Fatalf("AdmitBuiltin(%d) rejected in phase %q: %v", build, status.Phase(), err)
		}
		if !wantOK && !errors.Is(err, ErrInstallState) {
			t.Fatalf("AdmitBuiltin(%d)=%v in phase %q must wrap ErrInstallState", build, err, status.Phase())
		}
	}
}

func (m *installSM) newIntent(t *rapid.T, kind int) (SwitchIntent, int64) {
	t.Helper()
	candidate := NewCandidateID()
	intent, err := NewSwitchIntent(candidate, filepath.Join(m.home, "backup"),
		[]string{"hub-db", "manager-db"}, []string{filepath.Join(m.home, "persona-hub.prev")})
	if err != nil {
		t.Fatal(err)
	}
	if kind == 0 {
		return intent, 0
	}
	build := int64(rapid.IntRange(202601010000, 202612312359).Draw(t, "build"))
	part := "hub"
	if kind == 2 {
		part = "manager"
	} else {
		part = rapid.SampledFrom([]string{"hub", "manager"}).Draw(t, "cutoverPart")
	}
	plan := CutoverPlan{changes: []databaseChange{{
		Part: part, Identity: "identity-" + candidate.String()[:12], From: 1, To: 2,
	}}}
	intent = intent.WithCutover(plan, build)
	if kind == 2 {
		intent = intent.WithStandaloneManager("0.19.0", update.Build{
			Version: "0.20.0", Number: build, Commit: "0123456789abcdef0123456789abcdef01234567",
		}, filepath.Join(m.home, "persona-manager"), strings.Repeat("a", 64), "")
	}
	return intent, build
}

// Begin starts a new attempt only from no-attempt or resolved.
func (m *installSM) Begin(t *rapid.T) {
	kind := rapid.IntRange(0, 2).Draw(t, "intentKind")
	intent, build := m.newIntent(t, kind)
	allowed := m.phase == "" || m.phase == resolved
	id, err := m.store.Begin(intent)
	if allowed {
		if err != nil {
			t.Fatalf("Begin from %q rejected: %v", m.phase, err)
		}
		m.phase = prepared
		m.id = id
		m.cand = intent.CandidateID()
		m.cutover = kind != 0
		m.manager = kind == 2
		m.build = build
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("Begin from %q err=%v, want ErrInstallTransition", m.phase, err)
	}
}

// Quiesce moves a cutover attempt prepared -> quiesced.
func (m *installSM) Quiesce(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.MarkQuiesced(id)
	wantOK := id == m.id && m.phase == prepared && m.cutover
	if wantOK {
		if err != nil {
			t.Fatalf("MarkQuiesced: %v", err)
		}
		m.phase = quiesced
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("MarkQuiesced id=%q phase=%q cutover=%v err=%v", id.String(), m.phase, m.cutover, err)
	}
}

// MayCommit moves a plain attempt prepared -> mayCommit.
func (m *installSM) MayCommit(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.MarkMayCommit(id)
	wantOK := id == m.id && m.phase == prepared && !m.cutover
	if wantOK {
		if err != nil {
			t.Fatalf("MarkMayCommit: %v", err)
		}
		m.phase = mayCommit
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("MarkMayCommit id=%q phase=%q cutover=%v err=%v", id.String(), m.phase, m.cutover, err)
	}
}

// CutoverMayCommit is the budget-checked cutover commit fence.
func (m *installSM) CutoverMayCommit(t *rapid.T) {
	status, err := m.store.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	short := rapid.Bool().Draw(t, "shortBudget")
	var ctx context.Context
	var cancel context.CancelFunc
	if short {
		ctx, cancel = context.WithTimeout(t.Context(), minimumCommitBudget/2)
	} else {
		ctx, cancel = context.WithTimeout(t.Context(), 2*time.Minute)
	}
	defer cancel()
	err = m.store.markCutoverMayCommit(ctx, status, nil, minimumCommitBudget)
	if m.phase == quiesced && m.cutover && !short {
		if err != nil {
			t.Fatalf("markCutoverMayCommit: %v", err)
		}
		m.phase = mayCommit
		return
	}
	if short && m.phase == quiesced && m.cutover {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("short budget err=%v, want DeadlineExceeded", err)
		}
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("markCutoverMayCommit phase=%q err=%v, want ErrInstallTransition", m.phase, err)
	}
}

// Commit records the durable commit from mayCommit, commitUnknown or committed.
func (m *installSM) Commit(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.RecordCommitted(id)
	wantOK := id == m.id && (m.phase == mayCommit || m.phase == commitUnknown || m.phase == committed)
	if wantOK {
		if err != nil {
			t.Fatalf("RecordCommitted: %v", err)
		}
		m.phase = committed
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("RecordCommitted phase=%q err=%v", m.phase, err)
	}
}

// Unknown records commit uncertainty.
func (m *installSM) Unknown(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.RecordCommitUnknown(id)
	wantOK := id == m.id && (m.phase == mayCommit || m.phase == commitUnknown)
	if wantOK {
		if err != nil {
			t.Fatalf("RecordCommitUnknown: %v", err)
		}
		m.phase = commitUnknown
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("RecordCommitUnknown phase=%q err=%v", m.phase, err)
	}
}

// ManagerFailure fences a committed standalone-manager attempt.
func (m *installSM) ManagerFailure(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.RecordManagerStartupFailure(id)
	wantOK := id == m.id && m.phase == committed && m.manager
	if wantOK {
		if err != nil {
			t.Fatalf("RecordManagerStartupFailure: %v", err)
		}
		m.phase = recoveryBlocked
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("RecordManagerStartupFailure phase=%q manager=%v err=%v", m.phase, m.manager, err)
	}
}

// ClaimRollback claims the pre-commit rollback fence.
func (m *installSM) ClaimRollback(t *rapid.T) {
	id := m.drawID(t)
	verdict, err := m.store.ClaimRollback(id)
	switch {
	case m.phase == "":
		if id.id == "" {
			if verdict != OrdinaryRollback() || err != nil {
				t.Fatalf("fresh claim: verdict=%v err=%v", verdict, err)
			}
			return
		}
		if verdict != RollbackBlocked() || !errors.Is(err, ErrInstallTransition) {
			t.Fatalf("stale claim on empty store: verdict=%v err=%v", verdict, err)
		}
	case m.phase == resolved:
		if id.id == "" {
			if verdict != OrdinaryRollback() || err != nil {
				t.Fatalf("zero claim on resolved: verdict=%v err=%v", verdict, err)
			}
			return
		}
		if verdict != RollbackBlocked() || !errors.Is(err, ErrInstallTransition) {
			t.Fatalf("claim resolved attempt %q: verdict=%v err=%v", id.String(), verdict, err)
		}
	default:
		if id != m.id {
			if verdict != RollbackBlocked() || !errors.Is(err, ErrInstallTransition) {
				t.Fatalf("stale claim phase=%q: verdict=%v err=%v", m.phase, verdict, err)
			}
			return
		}
		switch m.phase {
		case prepared, quiesced:
			if verdict != PreviousProgramRollback() || err != nil {
				t.Fatalf("claim %q: verdict=%v err=%v", m.phase, verdict, err)
			}
			m.phase = rollingBack
		case rollingBack:
			if verdict != PreviousProgramRollback() || err != nil {
				t.Fatalf("resume claim: verdict=%v err=%v", verdict, err)
			}
		default:
			if verdict != RollbackBlocked() || err != nil {
				t.Fatalf("claim commit-bound phase %q: verdict=%v err=%v", m.phase, verdict, err)
			}
		}
	}
}

// ProgramRollback runs the restore callback and retires pre-commit attempts.
func (m *installSM) ProgramRollback(t *rapid.T) {
	choice := rapid.IntRange(0, 3).Draw(t, "expectedChoice")
	var expected string
	switch choice {
	case 0:
		expected = m.id.String()
	case 1:
		expected = ""
	case 2:
		expected = "not-a-valid-id"
	default:
		expected = "0123456789abcdef0123456789abcdef"
	}
	err := m.store.RollbackPrograms(expected, func() error { return nil })
	if choice == 2 {
		if !errors.Is(err, ErrInstallState) {
			t.Fatalf("invalid expected id err=%v, want ErrInstallState", err)
		}
		return
	}
	parsed := AttemptID{}
	if expected != "" {
		var parseErr error
		parsed, parseErr = ParseAttemptID(expected)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
	}
	idMatch := parsed == m.id
	switch {
	case m.phase == "" && expected == "":
		if err != nil {
			t.Fatalf("program rollback on empty store: %v", err)
		}
	case m.phase == resolved && expected == "":
		if err != nil {
			t.Fatalf("program rollback zero id on resolved: %v", err)
		}
	case m.phase == prepared || m.phase == quiesced || m.phase == rollingBack:
		if idMatch {
			if err != nil {
				t.Fatalf("program rollback %q: %v", m.phase, err)
			}
			m.phase = resolved
		} else if !errors.Is(err, ErrInstallState) {
			t.Fatalf("stale program rollback %q err=%v", m.phase, err)
		}
	default:
		if !errors.Is(err, ErrInstallState) {
			t.Fatalf("program rollback in %q err=%v, want ErrInstallState", m.phase, err)
		}
	}
}

// Resolve retires committed or rolling-back attempts.
func (m *installSM) Resolve(t *rapid.T) {
	id := m.drawID(t)
	err := m.store.Resolve(id)
	wantOK := id == m.id && (m.phase == committed || m.phase == rollingBack)
	if wantOK {
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		m.phase = resolved
		return
	}
	if !errors.Is(err, ErrInstallTransition) {
		t.Fatalf("Resolve phase=%q err=%v", m.phase, err)
	}
}

// TestRapidInstallStateMachineRandomWalk drives the journal through arbitrary
// legal and illegal operations and checks the model, persistence and gates.
func TestRapidInstallStateMachineRandomWalk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		home, err := os.MkdirTemp(root, "sm-*")
		if err != nil {
			rt.Fatal(err)
		}
		sm := newInstallSM(home)
		rt.Repeat(rapid.StateMachineActions(sm))
	})
}

// TestRapidInstallHappyPathsPersist is the focused legal-path property: every
// randomized plain and cutover lifecycle reaches its terminal phase and survives
// a fresh process re-read, with admission open only at the right boundary.
func TestRapidInstallHappyPathsPersist(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		home, err := os.MkdirTemp(root, "happy-*")
		if err != nil {
			rt.Fatal(err)
		}
		sm := newInstallSM(home)
		kind := rapid.IntRange(0, 2).Draw(rt, "intentKind")
		intent, build := sm.newIntent(rt, kind)
		store := InstallStateAt(home)
		id, err := store.Begin(intent)
		if err != nil {
			rt.Fatal(err)
		}
		reload := func() InstallStatus {
			status, err := InstallStateAt(home).Inspect()
			if err != nil {
				rt.Fatalf("reload inspect: %v", err)
			}
			return status
		}
		if status := reload(); status.Phase() != Prepared() || status.AttemptID() != id ||
			status.CandidateID() != intent.CandidateID() {
			rt.Fatalf("begin did not persist prepared state: %+v", status)
		}
		if err := store.AdmitManagerChanges(); !errors.Is(err, ErrInstallState) {
			rt.Fatalf("manager writes allowed while prepared: %v", err)
		}
		if err := store.AdmitBuiltin(build); !errors.Is(err, ErrInstallState) {
			rt.Fatalf("builtin writes allowed while prepared: %v", err)
		}

		if kind == 0 {
			if err := store.MarkMayCommit(id); err != nil {
				rt.Fatal(err)
			}
		} else {
			if err := store.MarkQuiesced(id); err != nil {
				rt.Fatal(err)
			}
			status := reload()
			ctx, cancel := context.WithTimeout(rt.Context(), 2*time.Minute)
			if err := store.markCutoverMayCommit(ctx, status, nil, minimumCommitBudget); err != nil {
				cancel()
				rt.Fatal(err)
			}
			cancel()
		}
		if status := reload(); status.Phase() != MayCommit() {
			rt.Fatalf("want may_commit, got %s", status.Phase())
		}
		if err := store.RecordCommitted(id); err != nil {
			rt.Fatal(err)
		}
		status := reload()
		if status.Phase() != Committed() || status.AttemptID() != id {
			rt.Fatalf("committed state lost across reload: %+v", status)
		}
		// The matching cutover build is admitted only after commit; a wrong
		// build and every pre-commit phase are not.
		if kind != 0 {
			if err := InstallStateAt(home).AdmitBuiltin(build); err != nil {
				rt.Fatalf("matching committed cutover build blocked: %v", err)
			}
			if err := InstallStateAt(home).AdmitBuiltin(build + 1); !errors.Is(err, ErrInstallState) {
				rt.Fatalf("wrong build admitted after commit: %v", err)
			}
		}
		if kind == 2 && rapid.Bool().Draw(rt, "managerFailure") {
			if err := store.RecordManagerStartupFailure(id); err != nil {
				rt.Fatal(err)
			}
			if status := reload(); status.Phase() != RecoveryBlocked() {
				rt.Fatalf("want recovery_blocked, got %s", status.Phase())
			}
			if err := store.Resolve(id); !errors.Is(err, ErrInstallTransition) {
				rt.Fatalf("recovery_blocked must not resolve directly: %v", err)
			}
			return
		}
		if err := store.Resolve(id); err != nil {
			rt.Fatal(err)
		}
		status = reload()
		if status.Phase() != NoAttempt() || !status.Resolved(id) {
			rt.Fatalf("resolved attempt not retired: phase=%s resolved=%v", status.Phase(), status.Resolved(id))
		}
		// A retired attempt opens the journal for a fresh candidate.
		next, err := store.Begin(intent)
		if err != nil || next == id {
			rt.Fatalf("new attempt after resolve: id=%q err=%v", next, err)
		}
		if status := reload(); status.AttemptID() != next || status.Phase() != Prepared() {
			rt.Fatalf("second attempt did not replace the retired one: %+v", status)
		}
	})
}

// TestRapidRollbackBoundaryVerdicts checks the exact rollback verdict table
// across randomized phases without a restore callback.
func TestRapidRollbackBoundaryVerdicts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		home, err := os.MkdirTemp(root, "rollback-*")
		if err != nil {
			rt.Fatal(err)
		}
		sm := newInstallSM(home)
		intent, _ := sm.newIntent(rt, 0)
		id, err := sm.store.Begin(intent)
		if err != nil {
			rt.Fatal(err)
		}
		sm.phase, sm.id = prepared, id
		// Drive to a random phase through the legal path.
		switch rapid.IntRange(0, 5).Draw(rt, "phase") {
		case 0:
			// prepared
		case 1:
			if intent.material.Changes != nil {
				if err := sm.store.MarkQuiesced(id); err != nil {
					rt.Fatal(err)
				}
			} else {
				if err := sm.store.MarkMayCommit(id); err != nil {
					rt.Fatal(err)
				}
			}
		case 2:
			if err := sm.store.MarkMayCommit(id); err != nil {
				rt.Fatal(err)
			}
		case 3:
			if err := sm.store.MarkMayCommit(id); err != nil {
				rt.Fatal(err)
			}
			if err := sm.store.RecordCommitUnknown(id); err != nil {
				rt.Fatal(err)
			}
		case 4:
			if err := sm.store.MarkMayCommit(id); err != nil {
				rt.Fatal(err)
			}
			if err := sm.store.RecordCommitted(id); err != nil {
				rt.Fatal(err)
			}
		default:
			if _, err := sm.store.ClaimRollback(id); err != nil {
				rt.Fatal(err)
			}
		}
		status, err := InstallStateAt(home).Inspect()
		if err != nil {
			rt.Fatal(err)
		}
		verdict, err := InstallStateAt(home).ClaimRollback(id)
		blocked := status.BlocksRollback()
		if blocked {
			if verdict != RollbackBlocked() {
				rt.Fatalf("phase %s must block rollback, verdict=%v", status.Phase(), verdict)
			}
		} else if verdict != PreviousProgramRollback() {
			rt.Fatalf("phase %s must allow previous-program rollback, verdict=%v err=%v", status.Phase(), verdict, err)
		}
	})
}
