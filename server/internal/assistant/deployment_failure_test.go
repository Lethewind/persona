package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func deploymentFixture(t *testing.T) (*Service, *memStore, assistantwire.DeploymentFailure) {
	t.Helper()
	st := &memStore{}
	s, hub := newQuietServiceOn(t, st)
	hub.setSessions("server")
	task := supervisedTodo(t, s, "Deployment")
	if err := s.linkTodoAgent(context.Background(), task.ID, "box", "worker", "Deployment", "/work/app", "codex"); err != nil {
		t.Fatal(err)
	}
	// No live supervisor session: admission is observable before the normal relay drain.
	return s, st, assistantwire.DeploymentFailure{TodoID: wireids.TodoID(task.ID), Batch: "batch-1", Stage: "verify", Log: "/tmp/deploy.log", PRs: []string{"https://github.com/example/app/pull/42"}, Fingerprint: "verify-exit-1", Summary: "Verification exited 1"}
}

func TestDeploymentFailureWakesRegisteredSupervisorAndDeduplicates(t *testing.T) {
	s, st, f := deploymentFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	raw, _ := json.Marshal(f)
	reply, handled, err := s.nodeAnswer(ctx, "box", assistantwire.MethodDeploymentFailure, raw)
	if err != nil || !handled || reply.(map[string]string)["status"] != "queued" {
		t.Fatalf("reply=%v handled=%v err=%v", reply, handled, err)
	}
	s.relays.mu.Lock()
	q := append([]relayMsg(nil), s.relays.st.Queue["conv1"]...)
	s.relays.mu.Unlock()
	if len(q) != 1 {
		t.Fatalf("queued=%d", len(q))
	}
	for _, want := range []string{string(f.TodoID), f.Batch, f.Stage, f.Log, f.PRs[0], f.Summary} {
		if !strings.Contains(q[0].Text, want) {
			t.Errorf("wake missing %q: %s", want, q[0].Text)
		}
	}
	if q[0].OnceID == "" {
		t.Fatal("missing once-only delivery ID")
	}
	f.Batch, f.Log = "batch-2", "/tmp/new.log"
	// Reload the durable relay state, as on a manager restart. Batch and log changes do not defeat fingerprint dedup.
	s.relays.mu.Lock()
	s.relays.loaded = false
	s.relays.mu.Unlock()
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(time.Hour)); err != nil || status != "duplicate" {
		t.Fatalf("restart duplicate=%s %v", status, err)
	}
	_, durable := st.Raw(relayKey)
	if !durable {
		t.Fatal("relay admission was not persisted")
	}
	if status, err := s.reportDeploymentFailure(ctx, "box", f, now.Add(25*time.Hour)); err != nil || status != "queued" {
		t.Fatalf("expired duplicate=%s %v", status, err)
	}
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	q = s.relays.st.Queue["conv1"]
	if len(q) != 2 || q[0].OnceID == q[1].OnceID {
		t.Fatalf("new occurrence not independently deliverable: %+v", q)
	}
}

func TestDeploymentFailureUnownedDoesNotWake(t *testing.T) {
	for _, mode := range []string{"missing", "other-machine", "released", "done"} {
		t.Run(mode, func(t *testing.T) {
			s, _, f := deploymentFixture(t)
			machine := "box"
			switch mode {
			case "missing":
				f.TodoID = "todo_missing"
			case "other-machine":
				machine = "other"
			case "released":
				s.todos.mu.Lock()
				at := time.Now()
				s.todos.todos[string(f.TodoID)].Agents[0].ReleasedAt = &at
				s.todos.mu.Unlock()
			case "done":
				s.todos.mu.Lock()
				at := time.Now()
				s.todos.todos[string(f.TodoID)].DoneAt = &at
				s.todos.mu.Unlock()
			}
			if status, err := s.reportDeploymentFailure(context.Background(), machine, f, time.Now()); err != nil || status != "unowned" {
				t.Fatalf("%s %v", status, err)
			}
			if s.queuedFor("conv1") != 0 {
				t.Fatal("unowned failure woke supervisor")
			}
		})
	}
}

func TestDeploymentFailureStoreFailureAllowsRetry(t *testing.T) {
	s, st, f := deploymentFixture(t)
	st.FailPuts(errors.New("unavailable"))
	if _, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now()); err == nil {
		t.Fatal("storage failure acknowledged")
	}
	st.FailPuts(nil)
	if status, err := s.reportDeploymentFailure(context.Background(), "box", f, time.Now()); err != nil || status != "queued" {
		t.Fatalf("retry=%s %v", status, err)
	}
}

func TestDeploymentFailureStartsSupervisorTurnThroughExistingRelay(t *testing.T) {
	s, hub := newQuietService(t)
	task := supervisedTodo(t, s, "Deployment")
	if err := s.linkTodoAgent(t.Context(), task.ID, "box", "worker", "Deployment", "/work/app", "codex"); err != nil {
		t.Fatal(err)
	}
	tries := relayTries(hub, "conv1")
	f := assistantwire.DeploymentFailure{TodoID: wireids.TodoID(task.ID), Batch: "batch-live", Stage: "verify", Log: "/tmp/deploy.log", Fingerprint: "verify-1", Summary: "Checks exited 1"}
	if status, err := s.reportDeploymentFailure(t.Context(), "box", f, time.Now()); err != nil || status != "queued" {
		t.Fatalf("%s %v", status, err)
	}
	waitFor(t, "supervisor receives failure", func() bool { return len(triesOf(hub, tries)) == 1 })
	if status, err := s.reportDeploymentFailure(t.Context(), "box", f, time.Now()); err != nil || status != "duplicate" {
		t.Fatalf("%s %v", status, err)
	}
	if len(triesOf(hub, tries)) != 1 {
		t.Fatal("duplicate started another turn")
	}
}

func TestDeploymentFailureCASMergeKeepsFingerprintWithWake(t *testing.T) {
	at := time.Now().UTC()
	base := relayState{}
	target := relayState{DeploymentFailures: map[string]time.Time{"failure": at}, Queue: map[string][]relayMsg{"supervisor": {{OnceID: "deployment-failure", At: at}}}}
	fresh := relayState{DeploymentFailures: map[string]time.Time{"other": at}, Queue: map[string][]relayMsg{"other": {{OnceID: "other", At: at}}}}
	merged := mergeRelayStateDelta(base, target, fresh, nil)
	if len(merged.DeploymentFailures) != 2 || len(merged.Queue["supervisor"]) != 1 || len(merged.Queue["other"]) != 1 {
		t.Fatalf("lost concurrent admission: %+v", merged)
	}
}
