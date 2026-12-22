package dispatchcontrol

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	dw "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	pg "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitpg"
	"github.com/nwverse/persona/server/internal/bgjobwire"
)

type backgroundDB interface {
	pg.TxRunner
	SettingStore
	WaitDB
	SupervisedJob(context.Context, bgjobwire.JobID) (bgjobwire.Job, error)
}

// AdmitBackground is called only for a new, explicitly requested wait. A parked
// review is the durable intent. Rebuilding its registry row bypasses this gate.
func AdmitBackground(ctx context.Context, store any, project, todo, supervisor, job string, mixed bool) error {
	db, ok := store.(backgroundDB)
	if !ok || mixed || todo == "" || supervisor == "" || job == "" || strings.TrimSpace(job) != job || len(job) > 200 {
		return ErrRejected
	}
	raw, err := ReadMode(ctx, db)
	if err != nil {
		return err
	}
	c, err := Parse([]byte(raw))
	if err != nil || c.Mode != "shadow" || !c.Wait || len(c.Projects) > 0 && !slices.Contains(c.Projects, project) {
		return ErrRejected
	}
	return checkJob(ctx, db, todo, supervisor, job)
}

func checkJob(ctx context.Context, db backgroundDB, todo, supervisor, job string) error {
	j, err := db.SupervisedJob(ctx, bgjobwire.JobID(job))
	if err != nil || string(j.ID) != job || string(j.TodoID) != todo || string(j.SupervisorID) != supervisor || j.Shadow || !j.Enabled {
		return ErrRejected
	}
	return nil
}

func newBackground(db backgroundDB, allowed string) (*dw.Service, *pg.Store, error) {
	var refs []string
	if allowed != "" {
		refs = []string{dw.AllowBackgroundTask(allowed)}
	}
	return pg.NewService(db, nil, dw.WithAuthorizer(dw.NewWhitelist(refs, nil)))
}

// The existing wait sweep is the only consumer. The durable inbox stores a
// scoped fingerprint, never a session, command, or source cursor. An uncertain
// outbox acknowledgement can only replay the same receipt.
func inboxKey(key string) string { return "assistant.dispatch_wake.v1/" + key }
func receipt(r *dw.Record) string {
	return Digest(string(r.TodoID), r.Revision, r.ActionKey, string(r.WakeEventID), r.Key)
}
func receive(db backgroundDB, st *pg.Store) pg.WakeSinkFunc {
	return func(ctx context.Context, w dw.Wake) error {
		r, err := st.Load(ctx, w.Key)
		if err != nil {
			return err
		}
		if w.Outcome != dw.OutcomeHit || r.Outcome != dw.OutcomeHit || w.EventID == "" || r.WakeEventID != w.EventID || w.WaitID != r.WaitID || r.Key != w.Key || !waitKey.MatchString(w.Key) || r.Condition.Kind != dw.KindBackground {
			return ErrRejected
		}
		key, proof := inboxKey(r.Key), receipt(r)
		_, won, err := db.CompareSettingRevision(ctx, key, 0, proof)
		if err != nil || won {
			return err
		}
		var prior string
		if ok, err := db.Setting(ctx, key, &prior); err != nil {
			return err
		} else if !ok || prior != proof {
			return ErrRejected
		}
		return nil
	}
}

// RecoverBackground runs at startup and on the existing supervision tick.
// Drain committed hits even when an unrelated open row cannot be refreshed.
func RecoverBackground(ctx context.Context, store any) error {
	db, ok := store.(backgroundDB)
	if !ok {
		return nil
	}
	svc, st, err := newBackground(db, "")
	if err != nil {
		return err
	}
	_, re := svc.Recover(ctx)
	_, de := st.DeliverPending(ctx, receive(db, st), 32)
	return errors.Join(re, de)
}

// CompleteBackgroundSignal handles a completed background job signal: complete
// the wait registry, log a failure, then kick the wait sweep. The root owns the
// sweep clock and logger because they are Service methods.
func CompleteBackgroundSignal(ctx context.Context, store any, id bgjobwire.JobID, logf func(string, ...any), sweep func(context.Context, time.Time)) {
	if err := CompleteBackground(ctx, store, id); err != nil {
		logf("background wait callback: %T", err)
	}
	sweep(ctx, time.Now())
}

// CompleteBackground accepts a notification only as a hint. Re-read the
// trusted state and use the exact registered generation for the transition.
func CompleteBackground(ctx context.Context, store any, id bgjobwire.JobID) error {
	db, ok := store.(backgroundDB)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	svc, st, err := newBackground(db, "")
	if err != nil {
		return err
	}
	r, err := st.FindOpenByCondition(ctx, dw.KindBackground, string(id))
	if errors.Is(err, dw.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = svc.Resume(ctx, dw.Event{Key: r.Key, Generation: r.Generation, Revision: r.Revision})
	return err
}

// BackgroundSweepHit resolves the background branch of the wait sweep. It
// returns hit=false with skip=true when the status read fails so the caller
// logs and continues; a non-background wait reports hit=false, skip=false.
func BackgroundSweepHit(ctx context.Context, store any, hasBackground bool, todo, supervisor, attempt, job string, deadline time.Time, logf func(string, ...any)) (hit, skip bool) {
	if !hasBackground {
		return false, false
	}
	hit, err := BackgroundHit(ctx, store, todo, supervisor, attempt, job, deadline)
	if err != nil {
		logf("background wait status: %T", err)
		return false, true
	}
	return hit, false
}

// BackgroundHit is reached only from a saved wait. The exact intent, including
// worker wait ID, fences a stale callback after replacement or cancellation.
func BackgroundHit(ctx context.Context, store any, todo, supervisor, attempt, job string, deadline time.Time) (bool, error) {
	db, ok := store.(backgroundDB)
	if !ok || attempt == "" {
		return false, ErrRejected
	}
	svc, st, err := newBackground(db, job)
	if err != nil {
		return false, err
	}
	cond := dw.Condition{Kind: dw.KindBackground, Reference: job, Trigger: dw.TriggerMatch, Target: string(bgjobwire.StateCompleted)}
	revision := Digest(todo, supervisor, attempt)
	action := Digest(revision, job)
	mat := dw.KeyMaterial{TodoID: dw.TodoID(todo), Revision: revision, ActionKey: action, Generation: 1, Condition: cond, Baseline: "\x00"}
	r, err := st.Load(ctx, dw.Key(mat))
	if errors.Is(err, dw.ErrNotFound) {
		if !time.Now().Before(deadline) {
			return false, nil
		}
		if err := checkJob(ctx, db, todo, supervisor, job); err != nil {
			return false, err
		}
		var res *dw.RegisterResult
		res, err = svc.Register(ctx, dw.RegisterRequest{TodoID: mat.TodoID, Revision: revision, ActionKey: action, Generation: 1, AttemptID: dw.AttemptID(Digest(attempt)), Condition: cond, Deadline: deadline})
		if err != nil {
			return false, err
		}
		if res.Wake != nil {
			if _, err := st.DeliverPending(ctx, receive(db, st), 32); err != nil {
				return false, err
			}
		}
		r, err = st.Load(ctx, dw.Key(mat))
	}
	if err != nil {
		return false, err
	}
	if r.Outcome != dw.OutcomeHit {
		return false, nil
	}
	if err := checkJob(ctx, db, todo, supervisor, job); err != nil {
		return false, err
	}
	var proof string
	found, err := db.Setting(ctx, inboxKey(r.Key), &proof)
	if err != nil {
		return false, err
	}
	if !found || proof != receipt(r) {
		return false, ErrRejected
	}
	return true, nil
}
