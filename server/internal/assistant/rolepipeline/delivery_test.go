package rolepipeline

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type deliveryFixture struct {
	*testCASStore
	onLink          func()
	call            func(string, any, any) error
	links, releases int
	linkErr         error
	recoveryErr     error
	off             bool
}

func (h *deliveryFixture) On(context.Context) bool                                   { return !h.off }
func (h *deliveryFixture) Load(context.Context) (*assistantwire.RolePipeline, error) { return h.load() }
func (h *deliveryFixture) Save(_ context.Context, p *assistantwire.RolePipeline, r int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, r, now)
}
func (h *deliveryFixture) Call(_ context.Context, _, method string, params, out any) error {
	return h.call(method, params, out)
}
func (h *deliveryFixture) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return h.recoveryErr
}
func (h *deliveryFixture) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	h.links++
	if h.onLink != nil {
		h.onLink()
	}
	return h.linkErr
}
func (h *deliveryFixture) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
	h.releases++
}
func (h *deliveryFixture) Logf(string, ...any) {}

func TestStageStartReconcilesWithoutResending(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	p := testPipeline(t, 2)
	p.HotSwaps = []assistantwire.RolePipelineHotSwap{{StageIndex: 0, ToRole: p.Stages[0].Role, At: now}}
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	target := assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/work"}
	claimed, err := ClaimDelivery(ctx, h, p, target, "prior", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimDelivery(ctx, h, p, target, "prior", now); !errors.Is(err, ErrConflict) {
		t.Fatalf("second dispatch: %v", err)
	}
	if _, err := Decide(claimed, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "doc"}, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending report: %v", err)
	}
	// Use the stored JSON after all in-flight caller state has gone away.
	restarted, _ := h.load()
	status := proto.StartStatus{State: proto.StartStatusPending}
	h.call = func(method string, params, out any) error {
		if method != proto.MethodStartStatus || params.(proto.StartStatusParams).IdempotencyKey != claimed.Delivery.Key {
			t.Fatalf("unexpected replay: %s %+v", method, params)
		}
		*out.(*proto.StartStatus) = status
		return nil
	}
	if err := ReconcileDelivery(ctx, h, restarted, now); err != nil || h.links != 0 || restarted.HotSwaps[0].HandoffSent {
		t.Fatalf("pending: %v", err)
	}
	status = proto.StartStatus{State: proto.StartStatusStarted, SessionID: "next"}
	h.linkErr = errors.New("temporarily unavailable")
	if err := ReconcileDelivery(ctx, h, restarted, now); !errors.Is(err, h.linkErr) || h.releases != 0 {
		t.Fatalf("link failure: %v", err)
	}
	h.linkErr = nil
	if err := ReconcileDelivery(ctx, h, restarted, now); err != nil {
		t.Fatal(err)
	}
	got, _ := h.load()
	if !got.HotSwaps[0].HandoffSent || got.Delivery != nil || !StageBoundToAgent(got, "box", "next") || h.releases != 1 {
		t.Fatalf("confirmed: %+v", got)
	}
	if err := ReconcileDelivery(ctx, h, restarted, now); !errors.Is(err, ErrConflict) || h.links != 2 || h.releases != 1 {
		t.Fatalf("late receipt: %v", err)
	}
}

func TestStageMessageWaitsForEchoAndRespectsCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		ctx, now := t.Context(), time.Now()
		p := testPipeline(t, 2)
		h := &deliveryFixture{testCASStore: newTestCASStore(p)}
		var key string
		h.call = func(method string, params, out any) error {
			switch method {
			case assistantwire.DeviceSessionSend:
				if key != "" {
					t.Fatal("duplicate send")
				}
				key = params.(map[string]any)["client_msg_id"].(string)
				return context.DeadlineExceeded
			case proto.MethodSessionEchoStatus:
				if string(params.(proto.SessionEchoParams).ClientMsgID) != key {
					t.Fatal("changed echo key")
				}
				out.(*proto.SessionEchoStatus).State = proto.EchoSeen
				return nil
			default:
				t.Fatalf("unknown method %s", method)
				return nil
			}
		}
		target := assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "existing"}
		if err := SendStage(ctx, h, p, target, "Investigate", func(error) bool { return false }); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		stored, _ := h.load()
		if stored.Delivery == nil || len(stored.StageSessions) > 0 || key == "" {
			t.Fatalf("false acknowledgement: %+v", stored)
		}
		if cancel {
			current := Clone(stored)
			SyncTaskReview(current, "cancelled", "", now)
			if _, err := h.save(current, current.Revision, now); err != nil {
				t.Fatal(err)
			}
		}
		err := ReconcileDelivery(ctx, h, stored, now)
		got, _ := h.load()
		if cancel != errors.Is(err, ErrConflict) || StageBoundToAgent(got, "box", "existing") == cancel || h.links != 0 {
			t.Fatalf("cancel=%v err=%v doc=%+v", cancel, err, got)
		}
	}
}

func TestQueuedStageWaitsForProof(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	p := testPipeline(t, 2)
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	echo := proto.EchoUnknown
	h.call = func(method string, params, out any) error {
		switch method {
		case assistantwire.DeviceSessionSend:
			return json.Unmarshal([]byte(`{"ok":true,"queued":true,"waits_on_computer":true}`), out)
		case proto.MethodSessionEchoStatus:
			out.(*proto.SessionEchoStatus).State = echo
		default:
			t.Fatal(method)
		}
		return nil
	}
	target := assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "worker"}
	if err := SendStage(ctx, h, p, target, "Investigate", func(error) bool { return false }); err != nil {
		t.Fatal(err)
	}
	stored, _ := h.load()
	if stored.Delivery == nil || len(stored.StageSessions) != 0 {
		t.Fatal("queue was treated as delivery")
	}
	if err := ReconcileDelivery(ctx, h, stored, now.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	waiting, _ := h.load()
	if waiting.State != assistantwire.RolePipelineNeedsUser || waiting.Delivery == nil {
		t.Fatal("unconfirmed handoff was lost")
	}
	echo = proto.EchoSeen
	if err := ReconcileDelivery(ctx, h, waiting, now.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	confirmed, _ := h.load()
	if confirmed.State != assistantwire.RolePipelineRunning || !StageBoundToAgent(confirmed, "box", "worker") {
		t.Fatal("late proof did not restore stage")
	}
}

func TestStageStartCancelledWhileLinking(t *testing.T) {
	for _, restart := range []bool{false, true} {
		ctx, now := t.Context(), time.Now()
		p := testPipeline(t, 2)
		h := &deliveryFixture{testCASStore: newTestCASStore(p)}
		claimed, err := ClaimDelivery(ctx, h, p, assistantwire.RolePipelineStageSession{MachineID: "box"}, "prior", now)
		if err != nil {
			t.Fatal(err)
		}
		h.onLink = func() {
			current, _ := h.load()
			SyncTaskReview(current, "cancelled", "", now)
			cancelled, err := h.save(current, current.Revision, now)
			if err != nil {
				t.Fatal(err)
			}
			if restart {
				next := testPipeline(t, 2)
				next.CreatedAt = now.Add(time.Second)
				if _, err := h.save(next, cancelled.Revision, next.CreatedAt); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := FinishDelivery(ctx, h, claimed.Delivery, "late", "", nil, now); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		got, _ := h.load()
		var want assistantwire.RolePipelineState = assistantwire.RolePipelineCancelled
		if restart {
			want = assistantwire.RolePipelineRunning
		}
		if h.releases != 1 || got.State != want || len(got.StageSessions) != 0 {
			t.Fatalf("late session leaked: %+v", got)
		}
	}
}

func TestStageDeliveryPostgresRestart(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires PERSONA_TEST_DATABASE_URL")
	}
	ctx, now := t.Context(), time.Now()
	p := testPipeline(t, 2)
	p.TodoID = assistantwire.RolePipelineTodoID("delivery-" + rand.Text())
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	claimed, err := ClaimDelivery(ctx, h, p, assistantwire.RolePipelineStageSession{MachineID: "box"}, "worker", now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(claimed)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	id := string(p.TodoID)
	_, err = d.PutTodoRolePipeline(ctx, id, b, 0, now)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	again, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	defer again.DeleteTodoRolePipeline(ctx, id)
	row, err := again.TodoRolePipeline(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var recovered assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered.Delivery == nil || recovered.Delivery.Key != claimed.Delivery.Key || recovered.Delivery.Previous != "worker" {
		t.Fatalf("lost handoff: %+v", recovered.Delivery)
	}
	if _, err = again.PutTodoRolePipeline(ctx, id, b, 0, now); !errors.Is(err, db.ErrTodoRolePipelineConflict) {
		t.Fatal("duplicate claim was not fenced")
	}
}

func TestStageSwapRequiresConfirmedAssignment(t *testing.T) {
	now := time.Now()
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{MachineID: "box", SessionID: "prior", At: now}}
	p.HotSwaps = []assistantwire.RolePipelineHotSwap{{ToRole: p.Stages[0].Role, Runtime: "claude", Launcher: "selected", Model: "chosen", At: now}}
	draft := WorkerDraft(p, p.Stages[0], "box", "/repo")
	if draft.Runtime != "claude" || draft.Launcher != "selected" || draft.Model != "chosen" {
		t.Fatalf("lost explicit swap: %+v", draft)
	}
	if _, err := Reporter(p, "box", "prior"); err == nil {
		t.Fatal("old session reported before confirmation")
	}
	p.HotSwaps[0].HandoffSent = true
	draft = WorkerDraft(p, p.Stages[0], "box", "/repo")
	if draft.Runtime != "" || draft.Launcher != "" || draft.Model != "" {
		t.Fatalf("replayed stale swap: %+v", draft)
	}
	p.StageSessions = nil
	p.Delivery = &assistantwire.RoleStageDelivery{}
	if _, err := Reporter(p, "box", "prior"); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending assignment: %v", err)
	}
}

func TestStageWithdrawalSettlesBlockedTask(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	p := testPipeline(t, 2)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptBlocked, Summary: "missing input"}, now); err != nil {
		t.Fatal(err)
	}
	if changed, dispatch := SyncTaskReview(p, "accepted", "", now); !changed || dispatch || p.State != assistantwire.RolePipelineCompleted || p.Attempts[0].Accepted {
		t.Fatalf("withdrawal: %+v", p)
	}
	p = testPipeline(t, 2)
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	claimed, err := ClaimDelivery(ctx, h, p, assistantwire.RolePipelineStageSession{MachineID: "box"}, "prior", now)
	if err != nil {
		t.Fatal(err)
	}
	claimed.State = assistantwire.RolePipelineNeedsUser
	SyncTaskReview(claimed, "accepted", "", now)
	if _, err = h.save(claimed, claimed.Revision, now); err != nil {
		t.Fatal(err)
	}
	if err = FinishDelivery(ctx, h, claimed.Delivery, "late", "", nil, now); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	got, _ := h.load()
	if got.State != assistantwire.RolePipelineCompleted || got.Delivery != nil || h.links != 0 || h.releases != 1 {
		t.Fatalf("late receipt reopened accepted task: %+v", got)
	}
}

func TestStageRecoveryRejectsMismatchedReceipt(t *testing.T) {
	ctx, now := t.Context(), time.Now()
	p := testPipeline(t, 2)
	h := &deliveryFixture{testCASStore: newTestCASStore(p), recoveryErr: errors.New("permission changed")}
	h.call = func(method string, params, out any) error {
		*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusStarted, SessionID: "unexpected"}
		return nil
	}
	claimed, err := ClaimDelivery(ctx, h, p, assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/work"}, "prior", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = ReconcileDelivery(ctx, h, claimed, now); err != nil {
		t.Fatal(err)
	}
	got, err := h.load()
	if err != nil || got.Delivery != nil || got.State != assistantwire.RolePipelineNeedsUser || h.links != 0 || h.releases != 0 {
		t.Fatalf("contradictory receipt: %+v, %v", got, err)
	}
}
