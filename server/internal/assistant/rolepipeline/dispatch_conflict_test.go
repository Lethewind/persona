package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type claimHost struct {
	*dispatchTestHost
	latest *assistantwire.RolePipeline
	claims *claimDelivery
}
type claimDelivery struct {
	DeliveryHost
	targets []assistantwire.RolePipelineStageSession
}

func (d *claimDelivery) On(context.Context) bool { return true }
func (d *claimDelivery) Save(_ context.Context, p *assistantwire.RolePipeline, _ int64, _ time.Time) (*assistantwire.RolePipeline, error) {
	d.targets = append(d.targets, p.Delivery.Target)
	if len(d.targets) == 1 {
		return nil, ErrConflict
	}
	return nil, errors.New("stopped after recording the second claim")
}
func (h *claimHost) Delivery(string) DeliveryHost { return h.claims }
func (h *claimHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return Clone(h.latest), nil
}
func (h *claimHost) LoadReadOnly(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
	return h.Load(ctx, id)
}
func (h *claimHost) ResolveLaunch(_ context.Context, _ string, d assistantwire.LaunchDraftInput, _ any) (assistantwire.ResolvedLaunchWire, any, error) {
	runtime := "claude"
	if d.Preset == "@qa" {
		runtime = "codex"
	}
	return assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: d.Workdir, Runtime: runtime, LegacyLauncher: runtime, Capability: d.Capability}, nil, nil
}

func TestHandoffConflictReplansOrStops(t *testing.T) {
	for _, change := range []string{"swap", "bound", "round", "document"} {
		t.Run(change, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Current = 2
			p.Stages[2].Runtime = "claude"
			latest := Clone(p)
			latest.Revision++
			h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, agent: "worker", session: "prior"}, latest: latest, claims: &claimDelivery{}}
			switch change {
			case "swap":
				latest.Stages[2].Role = "@qa"
				latest.Stages[2].Runtime = "codex"
				latest.Stages[2].Launcher = "codex"
			case "bound":
				BindStageSession(latest, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "prior", ReadOnly: true}, time.Now())
			case "round":
				latest.ReworkRounds++
			case "document":
				latest.CreatedAt = latest.CreatedAt.Add(time.Second)
			}
			err := HandoffStage(t.Context(), h, "t1", p, p.Current)
			claims := h.claims.targets
			if change == "swap" {
				if len(claims) != 2 || claims[1].Agent != "codex" {
					t.Fatalf("stale claim after swap: %+v, %v", claims, err)
				}
			} else if len(claims) != 1 || change == "bound" && err != nil {
				t.Fatalf("reclaimed superseded handoff: %+v, %v", claims, err)
			}
		})
	}
}

func TestClaimedStageReportsRejection(t *testing.T) {
	h := &deliveryFixture{testCASStore: newTestCASStore(testPipeline(t, 2)), call: func(string, any, any) error { return nil }}
	p, _ := h.load()
	err := SendStage(t.Context(), h, p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "worker"}, "next", func(error) bool { return false })
	got, _ := h.load()
	if err == nil || got.State != assistantwire.RolePipelineNeedsUser || got.Delivery != nil {
		t.Fatalf("rejection returned %v, state=%s delivery=%v", err, got.State, got.Delivery)
	}
}

func TestPersonalReworkSkipsTerminalClaim(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current = 2
	p.Stages[1].Worktree = false
	p.Stages[1].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
	h := &claimHost{dispatchTestHost: &dispatchTestHost{active: true, session: "local", agent: "claude"}, latest: p}
	commit, err := PlanReviewOperation(t.Context(), h, "t1", "rework", "fix", nil, "", time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !commit.Plan.Sync.Dispatch || commit.Dispatch != nil || commit.Plan.Next.Delivery != nil || !PersonalStage(commit.Plan.Next) {
		t.Fatalf("personal stage got a terminal claim: %+v", commit)
	}
}

func TestPersonalReworkRetiresReviewerTurn(t *testing.T) {
	p := testPipeline(t, 2)
	p.Current = 2
	p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "old"}
	plan := PlanTaskReview(p, "rework", "fix", nil, "", time.Now())
	if plan.Next == nil || plan.Next.PersonalTurn != nil || plan.Next.Current != 1 {
		t.Fatalf("stale turn after review: %+v", plan.Next)
	}
}

type turnConflictHost struct {
	*reportRoundHost
	sends        int
	beforeReturn func()
}

func (h *turnConflictHost) ConnectorTool(string) bool { return true }
func (h *turnConflictHost) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.TextResult(`{"accounts":[{"account_id":"a","status":"active","assistant_control":"confirm","can_start":true}]}`, false), true
}
func (h *turnConflictHost) Title() string { return "work" }
func (h *turnConflictHost) Message(context.Context, *assistantwire.RolePipeline) string {
	return "review"
}
func (h *turnConflictHost) Send(context.Context, string, json.RawMessage, string) (proto.ToolResult, bool) {
	h.sends++
	if h.beforeReturn != nil {
		h.beforeReturn()
	}
	return proto.TextResult(`{"session_key":"sent"}`, false), true
}

func TestPersonalSendMergesOnlyLiveTurn(t *testing.T) {
	for _, when := range []string{"before", "during", "retired"} {
		t.Run(when, func(t *testing.T) {
			p := testPipeline(t, 2)
			p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a"}
			p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "current", StartedAt: time.Now()}
			h := &turnConflictHost{reportRoundHost: &reportRoundHost{testCASStore: newTestCASStore(p)}}
			edit := func() {
				updated := Clone(p)
				updated.Stages[1].Model = "changed"
				if when == "retired" {
					updated.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "new"}
				}
				if _, err := h.save(updated, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before" {
				edit()
			} else {
				h.beforeReturn = edit
			}
			sendTurn(t.Context(), h, p, "phone")
			got, _ := h.load()
			want := assistantwire.PersonalSessionKey("sent")
			if when == "retired" {
				want = ""
			}
			if h.sends != 1 || got.PersonalTurn.SessionKey != want || got.Stages[1].Model != "changed" {
				t.Fatalf("sends=%d turn=%+v model=%s", h.sends, got.PersonalTurn, got.Stages[1].Model)
			}
		})
	}
}
