package workspacetarget_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
)

const physical = "agy-11111111-2222-4333-8444-555555555555"

type workspaceHost struct {
	logicalhistory.Host
	store *db.DB
}

func (h workspaceHost) Store() platform.Store { return h.store }

type workspaceNode struct {
	logicalhistory.DeviceServices
	logicalhistory.HistoryFeedServices
	t                                           *testing.T
	store                                       *db.DB
	f                                           *fixture
	action, client                              string
	root                                        assistantwire.SessionRef
	prepares, sends, receipts, lookups, changes int
}

func (n *workspaceNode) Epoch() string         { return "test" }
func (n *workspaceNode) ForgetSearchRefusals() { n.changes++ }

func (n *workspaceNode) PhysicalCall(ctx context.Context, basis logicalhistory.PhysicalBasis, epoch int64, lease *logicalhistory.HeldLease, machine, method string, params any) (json.RawMessage, error) {
	t := n.t
	p := params.(map[string]any)
	if machine != "machine" {
		t.Fatal(machine)
	}
	switch method {
	case "assistant.segment.check":
		return json.RawMessage(`{"engine":"agy|runtime:agy","registered":true,"prepare":true,"empty_prepare":"empty_prepare_v1"}`), nil
	case "assistant.segment.prepare", "assistant.segment.receipt":
		if p["text"] != nil || p["client_msg_id"] != nil || p["operation_id"] != "workspace:"+n.root.SessionID {
			t.Fatal(p)
		}
		if method == "assistant.segment.prepare" {
			n.prepares++
			if n.action == "lost" || n.action == "missing preparation" {
				return nil, context.DeadlineExceeded
			}
		} else {
			n.receipts++
			if n.action == "missing preparation" {
				return json.RawMessage(`{"unknown":true}`), nil
			}
		}
		return json.Marshal(map[string]any{"session_id": physical, "prepared": true, "empty_prepare": proto.WorkspaceEmptyPrepare})
	case "assistant.segment.input":
		if p["session_id"] != physical || p["client_msg_id"] != n.client {
			t.Fatal(p)
		}
		if p["text"] == nil {
			n.lookups++
			if basis != logicalhistory.PhysicalReadOnly {
				t.Fatal("receipt took a write lease")
			}
			return json.Marshal(map[string]bool{"accepted": n.action != "missing input"})
		}
		n.sends++
		if n.changes == 0 || lease == nil || !lease.ValidNow() || basis != logicalhistory.PhysicalLeased || epoch != 1 || p["text"] != "Hello" {
			t.Fatalf("unfenced send: %v", p)
		}
		c, err := n.store.LogicalConversationForPhysicalSession(ctx, machine, physical)
		if err != nil || c == nil || c.SessionID != n.root.SessionID {
			t.Fatalf("physical mapping: %+v %v", c, err)
		}
		active, ok := c.Active()
		if !ok || active.SessionID != physical || active.Engine != "agy|runtime:agy" {
			t.Fatalf("activation: %+v", active)
		}
		if !n.tools(ctx) {
			t.Fatal("first discovery denied")
		}
		if n.action == "lost" || n.action == "missing input" {
			return nil, context.DeadlineExceeded
		}
		return json.RawMessage(`{"accepted":true}`), nil
	default:
		t.Fatal(method)
		return nil, nil
	}
}

func (n *workspaceNode) tools(ctx context.Context) bool {
	row, err := n.store.ActiveExtensionBinding(ctx, n.root, "manager", n.f.source.Record)
	if err != nil || row == nil {
		return false
	}
	binding, err := n.f.Check(ctx, row)
	if err != nil {
		return false
	}
	if row.Policy != nil {
		return healthhost.AuthorizeTool(n.f.status, healthhost.NewToolEvidence(true, binding.Space(), true, n.root.SessionID, false, false)).Allow()
	}
	scope, err := n.f.source.WorkspaceScope(wire.ConversationScopeID(row.ScopeKind))
	if err != nil {
		return false
	}
	_, err = scope.CheckTarget(wire.ConversationScopeID(row.ScopeKind), wire.WorkspaceObjectRef(row.ObjectRef), wire.WorkspaceOperationRead)
	return err == nil
}

func (n *workspaceNode) revoke(ctx context.Context) {
	if n.f.status.Provider != nil {
		n.f.status.Active = false
		return
	}
	b, err := n.store.ActiveExtensionBinding(ctx, n.root, "manager", n.f.source.Record)
	if err != nil || b == nil {
		n.t.Fatal(err)
	}
	if err := n.store.UnbindExtensionConversation(ctx, b.ExtensionConversationKey, b.Revision); err != nil {
		n.t.Fatal(err)
	}
}

func (n *workspaceNode) message(ctx context.Context, in assistantwire.SendParams) (map[string]any, error) {
	if in.Human || in.OriginDeviceID == "" || in.SessionID != n.root.SessionID || n.changes == 0 {
		n.t.Fatal("incorrect owner context")
	}
	if n.action == "revoke" {
		n.revoke(ctx)
	}
	return in.Params, nil
}

func TestEmptyWorkspaceWorker(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("test database unavailable")
	}
	ctx := t.Context()
	store, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"example", healthhost.ProviderID} {
		for _, action := range []string{"first", "revoke", "lost", "missing input", "missing preparation", "preparing", "bound", "sending"} {
			t.Run(id+"/"+action, func(t *testing.T) {
				if err := store.TruncateForTest(ctx); err != nil {
					t.Fatal(err)
				}
				f := workspaceFixture(t, store, id, id == healthhost.ProviderID, false)
				target, err := f.verify(ctx)
				if err != nil {
					t.Fatal(err)
				}
				scope, err := f.Scope(ctx, "owner", f.source, target, 0)
				if err != nil {
					t.Fatal(err)
				}
				node := &workspaceNode{t: t, f: f, store: store, action: action}
				history := logicalhistory.New(workspaceHost{store: store}, logicalhistory.WithDeviceServices(node), logicalhistory.WithHistoryFeedServices(node))
				turns := startops.NewWorkspaceTurns(store, func(context.Context) (string, string) { return "machine", "agy" }, func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error) {
					return []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Assistant: true}}}, nil
				}, uuid.NewString, nil).WithAuthority(f, f.track).WithSegments(history.WorkspaceSegment, func(_ context.Context, machine, space string) (string, error) {
					if space != target.SpaceID() {
						t.Fatal("wrong space", space)
					}
					return "/assistant/" + space, nil
				}, node.message, history.LogicalChanged)
				results := make(chan error, 2)
				for _, op := range []string{first, second} {
					go func() { _, err := turns.Admit(ctx, scope, op, op, "Hello"); results <- err }()
				}
				a, b := <-results, <-results
				if a != nil && b != nil || a == nil && b == nil || !errors.Is(errors.Join(a, b), db.ErrExtensionBindingConflict) {
					t.Fatalf("race: %v %v", a, b)
				}
				row, in := claimWorkspace(t, store)
				node.root, node.client = in.Root, row.ID
				if replay, err := turns.Admit(ctx, scope, "other", row.ID, "Hello"); err != nil || replay.TargetKey != row.TargetKey {
					t.Fatal("replay", err)
				}
				if _, err := turns.Admit(ctx, scope, "other", row.ID, "changed"); !errors.Is(err, startops.ErrWorkspaceOperationReused) {
					t.Fatal("changed body", err)
				}
				if err := turns.CheckFollowup(ctx, "machine", node.root.SessionID, knownSpace); err == nil {
					t.Fatal("bypass during preparation")
				}
				c, err := store.LogicalConversation(ctx, "machine", node.root.SessionID)
				if err != nil || c == nil {
					t.Fatal(err)
				}
				if _, ok := c.Active(); ok {
					t.Fatal("premature activation")
				}
				if action == "preparing" || action == "bound" || action == "sending" {
					steps := []string{""}
					if action != "preparing" {
						steps = append(steps, physical)
					}
					if action == "sending" {
						steps = append(steps, physical)
					}
					for _, step := range steps {
						if err := store.AdvanceExtensionTurn(ctx, *row, *in, step); err != nil {
							t.Fatal(err)
						}
					}
					if err := store.RecoverAssistantTurns(ctx, time.Now().Add(time.Hour), time.Now().Add(-time.Hour)); err != nil {
						t.Fatal(err)
					}
					stale := *row
					row, in = claimWorkspace(t, store)
					if err := store.AdvanceExtensionTurn(ctx, stale, *in, physical); err == nil {
						t.Fatal("late worker advanced")
					}
				}
				result, err := turns.RunEmpty(ctx, *row, *in)
				switch action {
				case "revoke":
					if err == nil || node.sends != 0 || node.tools(ctx) {
						t.Fatalf("revoked, sends=%d err=%v", node.sends, err)
					}
				case "missing preparation", "missing input":
					if !errors.Is(err, startops.ErrUnconfirmedSegment) || node.prepares != 1 || node.sends > 1 || node.lookups+node.receipts != 1 {
						t.Fatalf("uncertain: %v %+v", err, node)
					}
				default:
					if err != nil || result == nil || result.SessionID != in.Root.SessionID {
						t.Fatalf("worker: %+v %v", result, err)
					}
					if (action == "sending" && (node.sends != 0 || node.lookups != 1)) || action != "sending" && node.sends != 1 || (action == "bound" || action == "preparing" || action == "sending") && node.prepares != 0 || action == "lost" && (node.lookups != 1 || node.receipts != 1) {
						t.Fatalf("replayed or lost: %+v", node)
					}
					node.revoke(ctx)
					if node.tools(ctx) {
						t.Fatal("tools still visible after revocation")
					}
				}
			})
		}
	}
}

func claimWorkspace(t *testing.T, store *db.DB) (*db.AssistantTurn, *db.ExtensionTurnInput) {
	t.Helper()
	row, err := store.ClaimAssistantTurn(t.Context())
	if err != nil || row == nil {
		t.Fatalf("claim %v %v", row, err)
	}
	var queued struct {
		Empty                     *db.ExtensionTurnInput `json:"empty_workspace"`
		Protected                 *db.ExtensionTurnInput `json:"protected_workspace"`
		Workspace, Start, Handoff json.RawMessage
	}
	if err := json.Unmarshal(row.Input, &queued); err != nil || queued.Protected != nil || queued.Workspace != nil || queued.Start != nil || queued.Handoff != nil {
		t.Fatalf("old worker can execute %s", row.Input)
	}
	in, err := startops.DecodeTurn(nil, nil, queued.Empty, false)
	if err != nil || in == nil {
		t.Fatal(err)
	}
	if target := startops.TurnReceiptTarget(row); target == nil || *target != in.Root {
		t.Fatal("receipt lost the public root")
	}
	return row, in
}
