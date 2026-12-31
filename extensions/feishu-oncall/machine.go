package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type diagnosticCall func(context.Context, wire.HubMachineID, string, any, any) error
type readerQuery struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}
type readerStatus struct {
	Ready     bool   `json:"ready"`
	Knowledge bool   `json:"knowledge"`
	Adapters  string `json:"adapters"`
}

func (c extConfig) readerStatus() readerStatus {
	dir, err := os.Stat(expandHomePath(c.KnowledgeRepoDir))
	return readerStatus{true, err == nil && dir.IsDir(), c.diagnosticHealth()}
}

var readerID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{3,69}$")

// This program runs only on an explicitly selected Persona Link computer.
// It receives neither the caller's grant nor chat history or command lines.
func diagnosticNode(id, version string) ext.Program {
	var settings atomic.Pointer[extConfig]
	return ext.Program{ID: id, Version: version, Manifest: manifest,
		Init: func(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			c := defaultExtConfig()
			if err := in.Config(&c); err != nil {
				return nil, err
			}
			if err := c.validateWorkflow(); err != nil {
				return nil, err
			}
			if _, err := c.adapters(); err != nil {
				return nil, err
			}
			settings.Store(&c)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{"reader": func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			c := settings.Load()
			if c == nil || c.machine() == "" || !c.diagnosticEnabled() {
				return nil, errors.New("reader unavailable")
			}
			switch method {
			case "status":
				return c.readerStatus(), nil
			case "query":
				var p readerQuery
				if json.Unmarshal(raw, &p) != nil || !readerID.MatchString(p.ID) {
					return nil, noEvidence
				}
				ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
				defer cancel()
				q := diagnosticRequest{Source: p.Source, ID: p.ID}
				result, err := q.query(ctx, *c)
				if err != nil {
					return nil, err
				}
				return json.RawMessage(result), nil
			default:
				return nil, ext.UnknownMethod("reader." + method)
			}
		}}}
}

type runRoute struct {
	machine, key string
	waiting      bool
}

func (s *oncallStore) route(id string) (r runRoute, err error) {
	err = s.workflow(func(db *sql.DB) error {
		e := db.QueryRow("SELECT machine,event_key,waiting FROM run_routes WHERE run_id=?", id).Scan(&r.machine, &r.key, &r.waiting)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		return e
	})
	return
}

func (b *feishuBot) probeReader(ctx context.Context) (readerStatus, error) {
	machine := b.cfg.machine()
	if machine == "" {
		return b.cfg.readerStatus(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var status readerStatus
	if b.nodeCall == nil || b.nodeCall(ctx, wire.HubMachineID(machine), "reader.status", nil, &status) != nil || !status.Ready {
		return readerStatus{}, errors.New("diagnostic machine unavailable")
	}
	return status, nil
}

func (b *feishuBot) readyForDispatch(ctx context.Context, j oncallPersonaJob) (bool, error) {
	route, err := b.store.route(j.RunID)
	if err != nil || route.machine == "" {
		return err == nil, err
	}
	ready := route.machine == b.cfg.machine()
	if ready {
		_, err = b.probeReader(ctx)
		ready = err == nil
	}
	if waiting := !ready; waiting != route.waiting {
		err = b.store.workflow(func(db *sql.DB) error {
			_, e := db.Exec("UPDATE run_routes SET waiting=? WHERE run_id=?", waiting, j.RunID)
			return e
		})
		if err != nil {
			return false, err
		}
		if b.onCaseMutated != nil {
			b.onCaseMutated(j.CaseID)
		}
	}
	return ready, nil
}

// Manual transitions and automatic recovery share the original intake lock.
func (b *feishuBot) controlWaiting(ctx context.Context, caseID, id, op string) error {
	r, err := b.store.route(id)
	if err != nil || !r.waiting {
		return errors.New("no waiting run")
	}
	unlock := b.store.lockIntake(ctx, r.key, false)
	if unlock == nil {
		return errors.New("intake busy")
	}
	defer unlock()
	done, rec, err := b.store.intakeStatus(r.key)
	if err != nil || done || rec.Confirmed || rec.RunID != id || rec.CaseID != caseID {
		return errors.New("stale intake")
	}
	c, err := b.store.GetCase(caseID)
	if err != nil || c == nil || !b.canReadHistory(c.ChatID, c.ChatName) {
		return errors.New("case unavailable")
	}
	if op == "retry" || op == "move" {
		if b.sender == nil || c.Status == "closed" {
			return errors.New("dispatch unavailable")
		}
		if op == "move" {
			if b.cfg.machine() == "" {
				return errors.New("select a machine first")
			}
			err = b.store.workflow(func(db *sql.DB) error {
				_, e := db.Exec("UPDATE run_routes SET machine=? WHERE run_id=? AND waiting=1", b.cfg.machine(), id)
				return e
			})
			if err != nil {
				return err
			}
		}
		_, _, err = b.resumeIntakeJob(ctx, r.key, rec)
		return err
	}
	if op != "cancel" {
		return errors.New("unknown machine action")
	}
	err = b.store.workflow(func(db *sql.DB) error {
		tx, e := db.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		now := time.Now().UnixMilli()
		var latest bool
		e = tx.QueryRow(`UPDATE oncall_runs SET status='cancelled',finished_at=? WHERE id=? AND case_id=? AND status='running'
 AND EXISTS(SELECT 1 FROM persona_jobs WHERE run_id=? AND status='pending')
 RETURNING rowid=(SELECT max(rowid) FROM oncall_runs WHERE case_id=?)`, now, id, caseID, id, caseID).Scan(&latest)
		if e != nil {
			return e
		}
		if latest {
			if _, e = tx.Exec("UPDATE oncall_cases SET status='open',updated_at=? WHERE id=? AND status='investigating'", now, caseID); e != nil {
				return e
			}
		}
		if _, e = tx.Exec("UPDATE persona_jobs SET status='cancelled',updated_at=? WHERE run_id=?", now, id); e != nil {
			return e
		}
		if _, e = tx.Exec("UPDATE run_routes SET waiting=0 WHERE run_id=?", id); e != nil {
			return e
		}
		if _, e = tx.Exec("INSERT OR IGNORE INTO processed_events(event_key,created_at) VALUES(?,?)", r.key, now); e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM intake_pending WHERE event_key=?", r.key); e != nil {
			return e
		}
		return tx.Commit()
	})
	if err == nil {
		if h := b.takeProgressCard(caseID, id); h != nil {
			h.stopHeartbeat()
		}
		b.deleteRunTriggerSenderID(id)
	}
	return err
}

func (b *feishuBot) queryReader(ctx context.Context, q diagnosticRequest) (string, error) {
	route, err := b.store.route(q.RunID)
	if err != nil || route.waiting || route.machine != b.cfg.machine() {
		return "", errors.New("diagnostic routing changed, review the current run")
	}
	if route.machine == "" {
		return q.query(ctx, b.cfg)
	}
	var result struct {
		Summary json.RawMessage `json:"summary"`
	}
	if b.nodeCall == nil || b.nodeCall(ctx, wire.HubMachineID(route.machine), "reader.query", readerQuery{q.Source, q.ID}, &result) != nil {
		return "", errors.New("selected reader unavailable, retry this run on the same machine")
	}
	return q.summary(result.Summary)
}

func (b *feishuBot) recordQuery(q diagnosticRequest, start time.Time, data string, err error) {
	status := "ok"
	if err != nil {
		status = "error"
		data = ""
	}
	_ = b.store.workflow(func(db *sql.DB) error {
		_, e := db.Exec(`INSERT INTO run_queries SELECT ?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM oncall_runs WHERE id=? AND status='running')`,
			q.RunID, q.Source, start.UnixMilli(), time.Since(start).Milliseconds(), status, data, q.RunID)
		return e
	})
}
