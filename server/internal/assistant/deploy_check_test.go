//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Merged but not in the running hub: the turn that says "deployed" leaves the task at merge, its delivery "merged, not
// deployed" saying why, with no "Please verify". Once the hub runs a commit that contains the merge, the task is
// deployed and — not a big feature — accepted by the supervising assistant, still with no card to the owner.
func TestMergedNotDeployedIsHeldUntilTheHubHasIt(t *testing.T) {
	s, f, posts, hub, forge := deployService(t)
	setDeliveryGate(t, s, deliveryGateLive)
	todo := startedTask(t, s, f)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, deployedReply, 0)
	waitFor(t, "the held delivery", func() bool { d := todoNow(s, todo.ID).Delivery; return d != nil })
	got := todoNow(s, todo.ID)
	if got.Delivery.State != deliveryMerged || !strings.Contains(got.Delivery.Gate, "等部署") || !strings.Contains(got.Delivery.Gate, "aaaaaaa1") {
		t.Fatalf("delivery %+v", got.Delivery)
	}
	if got.Stage != "merge" {
		t.Fatalf("stage %q: merged and not deployed is not deployed", got.Stage)
	}
	if line := deliverySummary(got); !strings.HasPrefix(line, "已合未上线") {
		t.Fatalf("summary %q", line)
	}
	waitReportQueue(t, s)
	if a := askOf(s, todo.ID); a != nil {
		t.Fatalf("asked to verify work not deployed: %+v", a)
	}
	if n := countAcceptCards(posts()); n != 0 {
		t.Fatalf("%d 请验收 cards", n)
	}

	// The same hub: nothing changes, and GitHub is not asked again.
	calls := forge.calls
	s.sweepDeploys(time.Now())
	if forge.calls != calls || todoNow(s, todo.ID).Delivery.State != deliveryMerged {
		t.Fatalf("same hub: %d calls, %+v", forge.calls-calls, todoNow(s, todo.ID).Delivery)
	}

	hub.deploy(newHub)
	s.sweepDeploys(time.Now())
	got = todoNow(s, todo.ID)
	if got.Delivery == nil || got.Delivery.State != deliveryLive {
		t.Fatalf("deployed, delivery %+v", got.Delivery)
	}
	a := askOf(s, todo.ID)
	if a == nil || !a.ByAssistant || a.AcceptedAt.IsZero() || !a.NoCard {
		t.Fatalf("ask %+v", a)
	}
	if got.Stage != "verify" {
		t.Fatalf("stage %q", got.Stage)
	}
	waitReportQueue(t, s)
	if n := countAcceptCards(posts()); n != 0 {
		t.Fatalf("%d 请验收 cards to the owner for a small task", n)
	}
	s.reports.mu.Lock()
	watch := s.reports.stages[todo.ID].Deploy
	s.reports.mu.Unlock()
	if watch != nil {
		t.Fatalf("still watched: %+v", watch)
	}
}

func TestDeployWatchKeepsConfirmedMergeAcrossBuildsDuringForgeOutage(t *testing.T) {
	s, _, _, hub, forge := deployService(t)
	setDeliveryGate(t, s, deliveryGateLive)
	ctx := t.Context()
	now := time.Now()
	const pr = "https://github.com/o/r/pull/9"
	putTodo(s, Todo{ID: "todo_merge", Title: "Confirm delivery", Origin: "conv1", CreatedAt: now})
	s.setTaskStage(ctx, "todo_merge", "review", pr)
	s.sweepDeploys(now)
	if got := todoNow(s, "todo_merge"); got.Delivery == nil || got.Delivery.State != deliveryMerged {
		t.Fatalf("initial confirmed merge: %+v", got.Delivery)
	}

	forge.err = errors.New("the forge is offline")
	for i, sha := range []string{newHub, strings.Repeat("e", 40)} {
		hub.deploy(sha)
		writeDeployed(t, s, sha, oldHub+" unrelated change (#5)")
		s.sweepDeploys(now.Add(time.Duration(i+1) * time.Minute))
		got := todoNow(s, "todo_merge")
		if got.Delivery == nil || got.Delivery.State != deliveryMerged || !strings.Contains(got.Delivery.Gate, "还没有这个 PR") {
			t.Fatalf("build %s lost its upstream merge evidence: %+v", sha, got.Delivery)
		}
	}
	got := todoNow(s, "todo_merge")
	if stage, live := s.gateDeployStage(ctx, got, "deploy", pr, "", "", ""); stage != "merge" || live {
		t.Fatalf("repeat deployment claim during outage: stage %s, live %v", stage, live)
	}
	if d := s.gateDelivery(ctx, got, TodoDelivery{State: deliveryLive}, "https://github.com/o/r/pull/10", true); d.State != deliveryPR {
		t.Fatalf("another PR inherited merge evidence: %+v", d)
	}
}

// Deployed and in the running hub at once: deployed, accepted by the assistant (no card); a big feature (a high
// priority to-do) asks the owner with the card instead.
func TestDeployedInTheRunningHub(t *testing.T) {
	needsLarkLayer(t)
	s, f, posts, hub, _ := deployService(t)
	hub.deploy(newHub)
	todo := startedTask(t, s, f)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, deployedReply, 0)
	waitFor(t, "accepted by the assistant", func() bool {
		a := askOf(s, todo.ID)
		return a != nil && !a.AcceptedAt.IsZero() && todoNow(s, todo.ID).Stage == "verify"
	})
	if a := askOf(s, todo.ID); !a.ByAssistant || a.MessageID != "" {
		t.Fatalf("ask %+v", a)
	}
	if got := todoNow(s, todo.ID); got.Stage != "verify" || got.Delivery != nil && got.Delivery.held() {
		t.Fatalf("todo %q %+v", got.Stage, got.Delivery)
	}
	if n := countAcceptCards(posts()); n != 0 {
		t.Fatalf("%d 请验收 cards", n)
	}

	s2, f2, posts2, hub2, _ := deployService(t)
	hub2.deploy(newHub)
	big := startedTask(t, s2, f2)
	s2.todos.mu.Lock()
	s2.todos.todos[big.ID].Priority = "high"
	s2.todos.mu.Unlock()
	agentTurn(s2, f2, proto.StatusWorking, "", 0)
	agentTurn(s2, f2, proto.StatusDone, deployedReply, 0)
	waitAcceptCard(t, s2, big.ID, posts2)
	if a := askOf(s2, big.ID); a.ByAssistant || !a.AcceptedAt.IsZero() {
		t.Fatalf("a big feature's ask %+v", a)
	}
	if got := todoNow(s2, big.ID); got.Stage != "deploy" {
		t.Fatalf("stage %q", got.Stage)
	}
}

// A check that cannot tell (GitHub unreachable) never says deployed; a PR in a repository the hub is not built from
// keeps the agent's word (unverified).
func TestDeployCheckFailingIsNotDeployed(t *testing.T) {
	s, f, posts, _, forge := deployService(t)
	forge.err = errors.New("dial tcp: i/o timeout")
	todo := startedTask(t, s, f)
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, deployedReply, 0)
	waitFor(t, "the held delivery", func() bool { return todoNow(s, todo.ID).Delivery != nil })
	got := todoNow(s, todo.ID)
	if got.Delivery.State != deliveryPR || got.Stage != "review" || !strings.Contains(got.Delivery.Gate, "等确认部署") {
		t.Fatalf("todo %q %+v", got.Stage, got.Delivery)
	}
	waitReportQueue(t, s)
	if askOf(s, todo.ID) != nil || countAcceptCards(posts()) != 0 {
		t.Fatal("asked to verify work the check could not confirm")
	}

	s2, f2, _, _, forge2 := deployService(t)
	forge2.contains = map[string]bool{} // the hub's commit is not in o/r: not the hub's work
	other := startedTask(t, s2, f2)
	agentTurn(s2, f2, proto.StatusWorking, "", 0)
	agentTurn(s2, f2, proto.StatusDone, deployedReply, 0)
	waitFor(t, "the ask", func() bool { a := askOf(s2, other.ID); return a != nil && !a.AskedAt.IsZero() })
	if got := todoNow(s2, other.ID); got.Delivery != nil && got.Delivery.held() {
		t.Fatalf("unverified work held: %+v", got.Delivery)
	}
}

// A delivery the judge calls live is held the same way (assistant.done_needs_delivery): merged, not deployed.
func TestJudgedLiveIsGated(t *testing.T) {
	s, _, _, hub, _ := deployService(t)
	ctx := context.Background()
	todo := Todo{ID: "todo_g", PRURL: "https://github.com/o/r/pull/9"}
	if d := s.gateDelivery(ctx, todo, TodoDelivery{State: deliveryLive}, "", false); d.State != deliveryMerged || d.Gate != "" || d.Unblock == unblockOther {
		t.Fatalf("the default floor must check the build without requiring deployment: %+v", d)
	}
	setDeliveryGate(t, s, deliveryGateLive)
	if d := s.gateDelivery(ctx, todo, TodoDelivery{State: deliveryLive}, "", false); d.State != deliveryMerged || d.Unblock != unblockOther {
		t.Fatalf("not deployed: %+v", d)
	}
	hub.deploy(newHub)
	if d := s.gateDelivery(ctx, todo, TodoDelivery{State: deliveryLive}, "", false); d.State != deliveryLive {
		t.Fatalf("deployed: %+v", d)
	}
	if d := s.gateDelivery(ctx, Todo{ID: "todo_x"}, TodoDelivery{State: deliveryLive}, "", false); d.State != deliveryLive {
		t.Fatalf("no PR: %+v", d)
	}
}

// The bus hub reads the running hub's version and commit from its health.
func TestBusHubReadsTheHubBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"version":"v1-gabc1234-202611101200","commit":"abc1234def"}`))
	}))
	defer srv.Close()
	v, c, err := NewBusHub(BusOptions{Hub: srv.URL}).HubBuild(context.Background())
	if err != nil || v != "v1-gabc1234-202611101200" || c != "abc1234def" {
		t.Fatalf("%q %q %v", v, c, err)
	}
}

// An open to-do that names a merged PR (stage review, no delivery: done_needs_delivery off) is not a PR to merge: the
// sweep finds it merged and not in the running hub, "merged, not deployed"; once the hub has it, deployed (Just
// finished). An open PR is left as it is and not asked about again before deployRecheck.
func TestMergedPRIsNotAPRToMerge(t *testing.T) {
	s, _, posts, hub, _ := deployService(t)
	ctx := context.Background()
	pr := "https://github.com/o/r/pull/9"
	putTodo(s, Todo{ID: "todo_m", Title: "主对话任务栏显示全部进度", Origin: "conv1", CreatedAt: time.Now().Add(-time.Hour)})
	s.setTaskStage(ctx, "todo_m", "review", pr)
	if got := todoNow(s, "todo_m"); got.PRURL != pr || got.Delivery != nil {
		t.Fatalf("setup: %+v", got)
	}
	s.sweepDeploys(time.Now())
	got := todoNow(s, "todo_m")
	if got.Delivery == nil || got.Delivery.State != deliveryMerged || got.Stage != "merge" {
		t.Fatalf("merged, not deployed: %q %+v", got.Stage, got.Delivery)
	}
	hub.deploy(newHub)
	s.sweepDeploys(time.Now())
	got = todoNow(s, "todo_m")
	if got.Delivery == nil || got.Delivery.State != deliveryLive || got.Stage != "deploy" {
		t.Fatalf("deployed: %q %+v", got.Stage, got.Delivery)
	}
	if askOf(s, "todo_m") != nil || countAcceptCards(posts()) != 0 {
		t.Fatal("asked to verify a to-do no turn said deployed")
	}

	// An open PR: nothing changes, and the next minute's sweep does not ask GitHub again.
	s2, _, _, _, forge2 := deployService(t)
	forge2.merged = false
	putTodo(s2, Todo{ID: "todo_o", Title: "开着的 PR", Origin: "conv1", CreatedAt: time.Now().Add(-time.Hour)})
	s2.setTaskStage(ctx, "todo_o", "review", pr)
	s2.sweepDeploys(time.Now())
	calls := forge2.calls
	s2.sweepDeploys(time.Now().Add(time.Minute))
	if got := todoNow(s2, "todo_o"); got.Delivery != nil || got.Stage != "review" || forge2.calls != calls {
		t.Fatalf("open PR: %q %+v, %d more calls", got.Stage, got.Delivery, forge2.calls-calls)
	}
}
