package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// deployPoolRoleStore simulates a saturated PoolForeground (1 conn held until release closes)
// while allowing PoolBackground calls to complete without blocking, and optionally failing specific saves.
type deployPoolRoleStore struct {
	*memStore
	fgHeld  bool
	release chan struct{}

	mu     sync.Mutex
	roles  []db.PoolRole
	failOn func(record nodeDeployRecord) error
}

func (s *deployPoolRoleStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	s.roles = append(s.roles, db.PoolRoleFromContext(ctx))
	s.mu.Unlock()
	if s.fgHeld && db.PoolRoleFromContext(ctx) != db.PoolBackground {
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.memStore.Setting(ctx, key, out)
}

func (s *deployPoolRoleStore) PutSetting(ctx context.Context, key string, v any) error {
	s.mu.Lock()
	s.roles = append(s.roles, db.PoolRoleFromContext(ctx))
	failOn := s.failOn
	s.mu.Unlock()
	if s.fgHeld && db.PoolRoleFromContext(ctx) != db.PoolBackground {
		select {
		case <-s.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if failOn != nil {
		var rec nodeDeployRecord
		if b, err := json.Marshal(v); err == nil && json.Unmarshal(b, &rec) == nil {
			if err := failOn(rec); err != nil {
				return err
			}
		}
	}
	return s.memStore.PutSetting(ctx, key, v)
}

func TestSaveDeployRecordUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	t.Run("role-checked store", func(t *testing.T) {
		st := &deployPoolRoleStore{
			memStore: newMemStore(),
			fgHeld:   true,
			release:  make(chan struct{}),
		}
		defer close(st.release)

		d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
		m := newMachine(d, MachineConfig{ID: "deploy-bg-box", Name: "Box", Kind: kindLink})
		d.addEntry(m)

		// saveDeployRecord must route onto db.PoolBackground even when the caller context is PoolForeground.
		fgCtx := db.WithRole(context.Background(), db.PoolForeground)
		rec := nodeDeployRecord{Target: "new-build", State: "queued", Phase: "confirming", TransactionID: "tx-1"}
		if err := m.saveDeployRecord(fgCtx, rec); err != nil {
			t.Fatalf("saveDeployRecord blocked or failed under saturated foreground pool: %v", err)
		}
		var saved nodeDeployRecord
		found, err := st.memStore.Setting(context.Background(), m.deployRecordKey(), &saved)
		if err != nil || !found || saved.Target != "new-build" || saved.Phase != "confirming" {
			t.Fatalf("saved = %+v, found=%t err=%v", saved, found, err)
		}

		// Foreground HTTP settings handler must stay on its request pool (not switched to PoolBackground).
		st.mu.Lock()
		st.roles = nil
		st.mu.Unlock()
		st.fgHeld = false
		mux := d.Handler(http.NotFoundHandler())
		req := httptest.NewRequest(http.MethodPut, "/api/v1/machines/persona-session-filter", strings.NewReader(`{"on":true}`))
		req = req.WithContext(db.WithRole(req.Context(), db.PoolForeground))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("foreground PUT persona-session-filter status = %d, want 200 (%s)", w.Code, w.Body.String())
		}
		st.mu.Lock()
		gotRoles := slices.Clone(st.roles)
		st.mu.Unlock()
		if len(gotRoles) != 1 || gotRoles[0] != db.PoolForeground {
			t.Fatalf("foreground handler roles = %v, want [%v]", gotRoles, db.PoolForeground)
		}
	})

	t.Run("postgres pool", func(t *testing.T) {
		base := os.Getenv(dbtest.Env)
		if base == "" {
			t.Skip(dbtest.Env + " not set")
		}
		ctx := t.Context()
		// The pools are this Open's own, so the test binary's database does: one more would be migrated from nothing.
		database, err := db.Open(ctx, base, db.ManagerSet,
			db.WithPoolRole(db.PoolForeground), db.WithMaxConns(1),
			db.WithRolePool(db.PoolBackground, 1), db.WithRolePool(db.PoolControl, 1),
			db.WithLogf(t.Logf))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Close)

		// Saturate the single-connection PoolForeground.
		held, release := make(chan struct{}), make(chan struct{})
		holding := make(chan error, 1)
		go func() {
			holding <- database.Transaction(context.Background(), func(pgx.Tx) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		defer func() {
			close(release)
			if err := <-holding; err != nil {
				t.Errorf("foreground holder tx: %v", err)
			}
		}()

		d := New(Options{Hub: &fakeHost{}, Store: database, Logf: t.Logf})
		m := newMachine(d, MachineConfig{ID: "pg-deploy-box", Name: "PGBox", Kind: kindLink})
		d.addEntry(m)

		start := time.Now()
		fgCtx := db.WithRole(ctx, db.PoolForeground)
		if err := m.saveDeployRecord(fgCtx, nodeDeployRecord{Target: "v2", State: "queued", Phase: "draining"}); err != nil {
			t.Fatalf("saveDeployRecord failed while PoolForeground saturated: %v", err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("saveDeployRecord took %s with PoolBackground available", took)
		}
		var saved nodeDeployRecord
		found, err := database.Setting(db.Background(ctx), m.deployRecordKey(), &saved)
		if err != nil || !found || saved.Target != "v2" || saved.Phase != "draining" {
			t.Fatalf("saved = %+v, found=%t err=%v", saved, found, err)
		}
	})
}

func TestDeployPersistenceErrorContext(t *testing.T) {
	errDB := errors.New("db write timeout")

	t.Run("startRPCDeploymentRun initial save failure", func(t *testing.T) {
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		st := &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn:   func(nodeDeployRecord) error { return errDB },
		}
		h.opts.Store = st

		_, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
		if err == nil {
			t.Fatal("expected initial save failure")
		}
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.save_task_failed" {
			t.Fatalf("err = %v, want key devices-deploy.save_task_failed", err)
		}
		if !errors.Is(err, errDB) {
			t.Fatalf("err = %v, want wrapped %v", err, errDB)
		}
		for _, want := range []string{"machine=example-node", "state=queued", "phase=waiting_idle", "begin_sent=false", "commit_sent=false", errDB.Error()} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("deploymentPhase before begin", func(t *testing.T) {
		h, m, _, _ := linkedDeployFixture(t, kindLink)
		h.opts.Store = &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn:   func(nodeDeployRecord) error { return errDB },
		}
		rec := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		err := m.deploymentPhase(context.Background(), &rec, "transferring")
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.save_progress_failed" {
			t.Fatalf("err = %v, want key devices-deploy.save_progress_failed", err)
		}
		if !errors.Is(err, errDB) {
			t.Fatalf("err = %v, want wrapped %v", err, errDB)
		}
		for _, want := range []string{"machine=example-node", "state=queued", "phase=transferring", "begin_sent=false", "commit_sent=false"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err.Error(), want)
			}
		}
		if strings.Contains(err.Error(), "tx_id=") {
			t.Fatalf("err %q unexpectedly included tx_id before begin", err.Error())
		}
	})

	t.Run("deploymentPhase after begin before commit", func(t *testing.T) {
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn: func(rec nodeDeployRecord) error {
				if rec.Phase == "restarting" {
					return errDB
				}
				return nil
			},
		}
		rec := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := m.performRPCDeployment(ctx, bin, &rec)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.save_progress_failed" {
			t.Fatalf("err = %v, want key devices-deploy.save_progress_failed", err)
		}
		if !errors.Is(err, errDB) {
			t.Fatalf("err = %v, want wrapped %v", err, errDB)
		}
		for _, want := range []string{"machine=example-node", "state=queued", "phase=restarting", "begin_sent=true", "commit_sent=false", "tx_id=update-one"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err.Error(), want)
			}
		}
		n.mu.Lock()
		aborts, commits := n.aborts, n.commits
		n.mu.Unlock()
		if aborts != 1 || commits != 0 {
			t.Fatalf("aborts=%d commits=%d, want aborts=1 commits=0", aborts, commits)
		}
	})

	t.Run("deploymentPhase after commit", func(t *testing.T) {
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		var logMu sync.Mutex
		var logs []string
		h.logf = func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}
		h.opts.Store = &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn: func(rec nodeDeployRecord) error {
				if rec.Phase == "confirming" {
					return errDB
				}
				return nil
			},
		}
		rec := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := m.performRPCDeployment(ctx, bin, &rec)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.save_progress_failed" {
			t.Fatalf("err = %v, want key devices-deploy.save_progress_failed", err)
		}
		for _, want := range []string{"machine=example-node", "state=queued", "phase=confirming", "begin_sent=true", "commit_sent=true", "tx_id=update-one"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("result save failure preserves last phase and commit context", func(t *testing.T) {
		h, m, _, bin := linkedDeployFixture(t, kindLink)
		var logMu sync.Mutex
		var logs []string
		h.logf = func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		}
		h.opts.Store = &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn: func(rec nodeDeployRecord) error {
				if rec.State == "succeeded" {
					return errDB
				}
				return nil
			},
		}
		run, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
		if err != nil {
			t.Fatalf("startRPCDeploymentRun: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err = m.waitDeploy(ctx, run)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "devices-deploy.save_result_failed" {
			t.Fatalf("waitDeploy err = %v, want key devices-deploy.save_result_failed", err)
		}
		if !errors.Is(err, errDB) {
			t.Fatalf("waitDeploy err = %v, want wrapped %v", err, errDB)
		}
		for _, want := range []string{"machine=example-node", "state=succeeded", "phase=confirming", "begin_sent=true", "commit_sent=true", "tx_id=update-one", errDB.Error()} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err %q missing %q", err.Error(), want)
			}
		}
		m.mu.Lock()
		deployErr := m.deployErr
		m.mu.Unlock()
		if deployErr != err.Error() {
			t.Fatalf("m.deployErr = %q, want %q", deployErr, err.Error())
		}
		localized := i18n.DeploymentText(i18n.En, err.Error())
		if !strings.HasPrefix(localized, "Update confirmed, but its result could not be saved:") || !strings.Contains(localized, "tx_id=update-one") {
			t.Fatalf("localized err = %q", localized)
		}
		logMu.Lock()
		joinedLogs := strings.Join(logs, "\n")
		logMu.Unlock()
		for _, want := range []string{"save node deployment:", "machine=example-node", "state=succeeded", "phase=confirming", "begin_sent=true", "commit_sent=true", "tx_id=update-one"} {
			if !strings.Contains(joinedLogs, want) {
				t.Fatalf("logs missing %q:\n%s", want, joinedLogs)
			}
		}
	})

	t.Run("session host result save failure preserves commit context", func(t *testing.T) {
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		makeSessionHostNode(m, "inst-old", 1)
		n.hotCommit = func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			digest := sampleHandoverDigest(2, "c1")
			m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
			m.info.Handover = &sessionhost.Report{
				Update: "update-one", Generation: 2, Before: 1, Reattached: 1,
				DigestBefore: digest, DigestAfter: digest, Outcome: sessionhost.OutcomeCommitted,
			}
		}
		h.opts.Store = &deployPoolRoleStore{
			memStore: newMemStore(),
			failOn: func(rec nodeDeployRecord) error {
				if rec.State == "succeeded" {
					return errDB
				}
				return nil
			},
		}
		run, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err = m.waitDeploy(ctx, run)
		if !errors.Is(err, errDB) || !strings.Contains(err.Error(), "phase=switching begin_sent=true commit_sent=true tx_id=update-one") {
			t.Fatalf("waitDeploy err = %v, want wrapped store failure with the switching transaction", err)
		}
	})
}
