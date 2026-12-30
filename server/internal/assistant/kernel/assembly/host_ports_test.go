package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/autofresh"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/exttranscribe"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/healthtell"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/notifygate"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/pageroutine"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// Models collaborator ports (DirectionPort, ConversationPolicyPort, WorkflowBudgetPort) are explicit compile-time
// interfaces wired via constructor options (no optional host type assertions). Drive the real assembly adapter through
// each interface directly and verify NewModels fails fast when any required port is omitted.
func TestModelsHostExplicitPorts(t *testing.T) {
	ctx := t.Context()
	controller := &workflowbudget.Controller{}
	var changed string
	var reportedChanged string
	var visitorMachine, visitorSession string
	var allowedPurpose string
	var resumed assistantwire.WorkflowID
	h := modelsHost{modelsPorts: modelsPorts{
		ModelPickChanged:      func(_ context.Context, sid string) { changed = sid },
		ReportedModelsChanged: func(_ context.Context, launcher string) { reportedChanged = launcher },
		IsVisitorConversation: func(_ context.Context, machine, sid string) bool {
			visitorMachine, visitorSession = machine, sid
			return true
		},
		ModelPurposeAllowed: func(_ context.Context, purpose string) bool {
			allowedPurpose = purpose
			return false
		},
		WorkflowBudgetController: func() *workflowbudget.Controller { return controller },
		OnWorkflowBudgetResumed: func(_ context.Context, wf assistantwire.WorkflowID) {
			resumed = wf
		},
		IsDirectionLead: func(_ context.Context, sid string) bool { return sid == "lead-1" },
		DirectionLeads:  func(context.Context) []string { return []string{"lead-1"} },
		DirectionPinPick: func(_ context.Context, machine, sid string) (models.ModelPick, bool) {
			return models.ModelPick{MachineID: machine, Launcher: "claude", Model: "sonnet"}, sid == "lead-1"
		},
		SwitchAllConversation: func(_ context.Context, machine, sid string) (string, assistantwire.ModelConversationRole, string) {
			return sid, assistantwire.ModelConversationRoleSupervisor, "code"
		},
		FollowAcrossAgents: func(context.Context) bool { return true },
	}}

	var policy models.ConversationPolicyPort = h
	policy.ModelPickChanged(ctx, "side-1")
	if changed != "side-1" {
		t.Fatalf("ModelPickChanged saw %q, want side-1", changed)
	}
	if !policy.IsVisitorConversation(ctx, "machine-1", "side-1") || visitorMachine != "machine-1" || visitorSession != "side-1" {
		t.Fatalf("IsVisitorConversation did not delegate: %q/%q", visitorMachine, visitorSession)
	}
	if policy.ModelPurposeAllowed(ctx, "review") || allowedPurpose != "review" {
		t.Fatalf("ModelPurposeAllowed saw %q, want review and false", allowedPurpose)
	}
	title, role, purpose := policy.SwitchAllConversation(ctx, "machine-1", "lead-1")
	if title != "lead-1" || role != assistantwire.ModelConversationRoleSupervisor || purpose != "code" {
		t.Fatalf("SwitchAllConversation = %q, %q, %q", title, role, purpose)
	}
	if !policy.FollowAcrossAgents(ctx) {
		t.Fatal("FollowAcrossAgents did not delegate")
	}
	policy.ReportedModelsChanged(ctx, "team-gw")
	if reportedChanged != "team-gw" {
		t.Fatalf("ReportedModelsChanged saw %q, want team-gw", reportedChanged)
	}

	var budget models.WorkflowBudgetPort = h
	if budget.WorkflowBudgetController() != controller {
		t.Fatal("WorkflowBudgetController did not return the port's controller")
	}
	budget.OnWorkflowBudgetResumed(ctx, assistantwire.WorkflowID("wf-1"))
	if resumed != assistantwire.WorkflowID("wf-1") {
		t.Fatalf("OnWorkflowBudgetResumed saw %q, want wf-1", resumed)
	}

	var directions models.DirectionPort = h
	if !directions.IsDirectionLead(ctx, "lead-1") || directions.IsDirectionLead(ctx, "side-1") {
		t.Fatal("IsDirectionLead did not delegate")
	}
	if got := directions.DirectionLeads(ctx); len(got) != 1 || got[0] != "lead-1" {
		t.Fatalf("DirectionLeads = %v, want [lead-1]", got)
	}
	if pick, ok := directions.DirectionPinPick(ctx, "machine-1", "lead-1"); !ok || pick.Launcher != "claude" || pick.Model != "sonnet" {
		t.Fatalf("DirectionPinPick = %+v ok=%v, want claude/sonnet", pick, ok)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	var nonNilSessions platform.SessionLookup = struct{ platform.SessionLookup }{}
	var nonNilRequest platform.Request = struct{ platform.Request }{}
	fullPorts := func() ModelsPorts {
		return ModelsPorts{
			Settings:                func(context.Context) models.SettingsView { return models.SettingsView{} },
			ConversationMachine:     func(_ context.Context, _, m string) string { return m },
			LogicalExecutionMachine: func(_ context.Context, m, _ string) string { return m },
			LogicalRefusal:          func(context.Context, string) error { return nil },
			ExternalScope:           func(context.Context, string, string) bool { return false },
			ExternalStartScope:      func(context.Context, string, string, models.ModelPick) bool { return false },
			ModelPurposeAllowed:     func(context.Context, string) bool { return true },
			IsVisitorConversation:   func(context.Context, string, string) bool { return false },
			ModelPickChanged:        func(context.Context, string) {},
			ReportedModelsChanged:   func(context.Context, string) {},
			SwitchAllConversation: func(_ context.Context, _, sid string) (string, assistantwire.ModelConversationRole, string) {
				return sid, assistantwire.ModelConversationRoleOther, "assistant"
			},
			FollowAcrossAgents:       func(context.Context) bool { return false },
			IsDirectionLead:          func(context.Context, string) bool { return false },
			DirectionLeads:           func(context.Context) []string { return nil },
			DirectionPinPick:         func(context.Context, string, string) (models.ModelPick, bool) { return models.ModelPick{}, false },
			WorkflowBudgetController: func() *workflowbudget.Controller { return controller },
			OnWorkflowBudgetResumed:  func(context.Context, assistantwire.WorkflowID) {},
		}
	}

	expectPanic("NewModels missing all ports", "missing required port", func() {
		NewModels(nil, nil, nil, nil, ModelsPorts{})
	})
	for _, tc := range []struct {
		name   string
		mutate func(*ModelsPorts)
	}{
		{"ModelPurposeAllowed", func(p *ModelsPorts) { p.ModelPurposeAllowed = nil }},
		{"IsVisitorConversation", func(p *ModelsPorts) { p.IsVisitorConversation = nil }},
		{"ModelPickChanged", func(p *ModelsPorts) { p.ModelPickChanged = nil }},
		{"ReportedModelsChanged", func(p *ModelsPorts) { p.ReportedModelsChanged = nil }},
		{"SwitchAllConversation", func(p *ModelsPorts) { p.SwitchAllConversation = nil }},
		{"FollowAcrossAgents", func(p *ModelsPorts) { p.FollowAcrossAgents = nil }},
		{"IsDirectionLead", func(p *ModelsPorts) { p.IsDirectionLead = nil }},
		{"DirectionLeads", func(p *ModelsPorts) { p.DirectionLeads = nil }},
		{"DirectionPinPick", func(p *ModelsPorts) { p.DirectionPinPick = nil }},
		{"WorkflowBudgetController", func(p *ModelsPorts) { p.WorkflowBudgetController = nil }},
		{"OnWorkflowBudgetResumed", func(p *ModelsPorts) { p.OnWorkflowBudgetResumed = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewModels(nonNilBase, nonNilRoutes, nonNilSessions, nonNilRequest, p)
			})
		})
	}
	if NewModels(nonNilBase, nonNilRoutes, nonNilSessions, nonNilRequest, fullPorts()) == nil {
		t.Fatal("NewModels returned nil with all required ports")
	}
	expectPanic("nil WorkflowBudgetController return", "nil WorkflowBudgetController collaborator", func() {
		nilCtrl := modelsHost{modelsPorts: modelsPorts{
			WorkflowBudgetController: func() *workflowbudget.Controller { return nil },
		}}
		_ = nilCtrl.WorkflowBudgetController()
	})
}

type stubViewsPageRoutines struct {
	views.PageRoutines
	accessChanged func(context.Context)
}

func (s stubViewsPageRoutines) AccessChanged(ctx context.Context) { s.accessChanged(ctx) }

type stubPageRoutinePages struct{ pageroutine.Pages }

// StartingPageScope and PageRoutines().AccessChanged are explicit compile-time requirements on views.Host (no
// optional type assertions). Drive the real assembly adapter through views.Host directly and verify NewViews and
// NewPageRoutine fail fast when required ports are omitted.
func TestViewsAndPageRoutineExplicitPorts(t *testing.T) {
	ctx := t.Context()
	var scopeMachine, scopeSession string
	var accessChanged bool
	routines := stubViewsPageRoutines{accessChanged: func(context.Context) { accessChanged = true }}
	var h views.Host = viewsHost{viewsPorts: viewsPorts{
		StartingPageScope: func(_ context.Context, machine, session string) (outward, routine, starting bool) {
			scopeMachine, scopeSession = machine, session
			return true, true, true
		},
		PageRoutines: func() views.PageRoutines { return routines },
	}}

	outward, routine, starting := h.StartingPageScope(ctx, "machine-1", "session-1")
	if !outward || !routine || !starting || scopeMachine != "machine-1" || scopeSession != "session-1" {
		t.Fatalf("StartingPageScope did not delegate: %v/%v/%v, %q/%q", outward, routine, starting, scopeMachine, scopeSession)
	}
	h.PageRoutines().AccessChanged(ctx)
	if !accessChanged {
		t.Fatal("PageRoutines().AccessChanged did not delegate")
	}

	pages := stubPageRoutinePages{}
	var prHost pageroutine.Host = pageRoutineHost{pageRoutinePorts: pageRoutinePorts{
		Pages: func() pageroutine.Pages { return pages },
	}}
	if prHost.Pages() != pages {
		t.Fatal("pageRoutineHost.Pages did not delegate")
	}

	expectPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, "missing required port") {
				t.Fatalf("%s: unexpected panic: %v", name, r)
			}
		}()
		fn()
	}

	expectPanic("NewViews missing ports", func() {
		NewViews(platform.Base(nil), platform.Routes(nil), platform.SessionLookup(nil), ViewsPorts{})
	})
	expectPanic("NewPageRoutine missing ports", func() {
		NewPageRoutine(platform.Base(nil), platform.SessionLookup(nil), PageRoutinePorts{})
	})

	// Verify NewPageRoutine succeeds when all required ports are supplied (no *views.Component needed).
	fullPRPorts := PageRoutinePorts{
		CanonicalMachine:     func(m string) string { return m },
		GuestOf:              func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
		BackgroundSupervisor: func(context.Context, string) bool { return false },
		OutwardReader:        func(context.Context, string, string) bool { return false },
		Starts:               func() *sessionauth.PageRoutineStartBook { return &sessionauth.PageRoutineStartBook{} },
		StartingCount:        func(string) int { return 0 },
		AccessChanged:        func(context.Context) {},
		DiscoveryChanged:     func() {},
		SameMachine:          func(a, b string) bool { return a == b },
		Schedule:             func() *schedule.Component { return nil },
		SessionOrigin: func(context.Context, string, string) (string, string, string, bool, error) {
			return "", "", "", false, nil
		},
		Pages: func() pageroutine.Pages { return pages },
	}
	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilSessions platform.SessionLookup = struct{ platform.SessionLookup }{}
	if NewPageRoutine(nonNilBase, nonNilSessions, fullPRPorts) == nil {
		t.Fatal("NewPageRoutine returned nil")
	}
}

// AfterHistorySync is wired explicitly through durablehistory.WithAfterHistorySync rather than an optional host
// type assertion. Verify NewDurableHistory enforces every required port at construction time and succeeds when all
// required ports are supplied.
func TestDurableHistoryExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() DurableHistoryPorts {
		return DurableHistoryPorts{
			ConversationAvailable: func(context.Context, string, string) error { return nil },
			Eligible:              func(context.Context, string, string) bool { return true },
			ListedSession:         func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			ListedSessions:        func(context.Context, string) ([]proto.Session, bool) { return nil, false },
			LogicalConversation:   func(context.Context, string, string) (*db.LogicalConversation, error) { return nil, nil },
			ObserveLogical:        func(context.Context, string, string, string, string, int, int64) error { return nil },
			PhysicalAliases:       func(m string) []string { return []string{m} },
			SameMachine:           func(a, b string) bool { return a == b },
			Shadows:               func(context.Context) func(string, string) bool { return func(string, string) bool { return false } },
			AfterHistorySync:      func(context.Context, durablehistory.PageStore, string, proto.Session) {},
		}
	}

	expectPanic("NewDurableHistory missing all ports", "missing required port", func() {
		NewDurableHistory(nil, nil, DurableHistoryPorts{})
	})
	for _, tc := range []struct {
		name   string
		mutate func(*DurableHistoryPorts)
	}{
		{"ConversationAvailable", func(p *DurableHistoryPorts) { p.ConversationAvailable = nil }},
		{"Eligible", func(p *DurableHistoryPorts) { p.Eligible = nil }},
		{"ListedSession", func(p *DurableHistoryPorts) { p.ListedSession = nil }},
		{"ListedSessions", func(p *DurableHistoryPorts) { p.ListedSessions = nil }},
		{"LogicalConversation", func(p *DurableHistoryPorts) { p.LogicalConversation = nil }},
		{"ObserveLogical", func(p *DurableHistoryPorts) { p.ObserveLogical = nil }},
		{"PhysicalAliases", func(p *DurableHistoryPorts) { p.PhysicalAliases = nil }},
		{"SameMachine", func(p *DurableHistoryPorts) { p.SameMachine = nil }},
		{"Shadows", func(p *DurableHistoryPorts) { p.Shadows = nil }},
		{"AfterHistorySync", func(p *DurableHistoryPorts) { p.AfterHistorySync = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewDurableHistory(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewDurableHistory(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewDurableHistory returned nil with all required ports")
	}
}

// The A2A engine requires launch-budget, stop-loss and content-taint capabilities directly on a2ahop.Deps.
// Drive the real assembly adapter through the Deps interface and verify NewA2AHop fails fast if a required
// admission port is missing at construction time.
func TestA2AHopHostRequiredAdmissionPorts(t *testing.T) {
	ctx := t.Context()
	from := a2ahop.Ref{Machine: "machine-1", Session: "session-1"}
	to := a2ahop.Ref{Machine: "machine-2", Session: "session-2"}
	var budgetTask string
	var stopLossFrom, stopLossTo a2ahop.Ref
	var launcher, model string
	var propagateFrom a2ahop.Ref
	var propagateText string
	var sessionScoped bool
	var recordMachine, recordSession string
	var recordedTaint *proto.ContentTaint
	wantTaint := &proto.ContentTaint{Origin: "origin-1"}
	var deps a2ahop.Deps = a2aHopHost{a2aHopPorts: a2aHopPorts{
		AdmitA2ALaunchBudget: func(_ context.Context, got a2ahop.Ref, taskID string) error {
			if got != from {
				t.Fatalf("AdmitA2ALaunchBudget from = %+v, want %+v", got, from)
			}
			budgetTask = taskID
			return nil
		},
		AdmitA2AStopLoss: func(_ context.Context, from, to a2ahop.Ref, gotLauncher, gotModel string) error {
			stopLossFrom, stopLossTo = from, to
			launcher, model = gotLauncher, gotModel
			return nil
		},
		PropagateA2ATaint: func(_ context.Context, got a2ahop.Ref, extra *proto.ContentTaint, text string, gotScoped bool) *proto.ContentTaint {
			propagateFrom, propagateText, sessionScoped = got, text, gotScoped
			return wantTaint
		},
		RecordSessionContentTaint: func(machine, session string, ct *proto.ContentTaint) {
			recordMachine, recordSession, recordedTaint = machine, session, ct
		},
	}}
	if err := deps.AdmitA2ALaunchBudget(ctx, from, "task-1"); err != nil || budgetTask != "task-1" {
		t.Fatalf("AdmitA2ALaunchBudget task = %q err = %v, want task-1", budgetTask, err)
	}
	if err := deps.AdmitA2AStopLoss(ctx, from, to, "launcher-1", "model-1"); err != nil ||
		stopLossFrom != from || stopLossTo != to || launcher != "launcher-1" || model != "model-1" {
		t.Fatalf("AdmitA2AStopLoss did not delegate: %+v %+v %q %q err=%v", stopLossFrom, stopLossTo, launcher, model, err)
	}
	gotTaint := deps.PropagateA2ATaint(ctx, from, nil, "untrusted", true)
	if gotTaint != wantTaint || propagateFrom != from || propagateText != "untrusted" || !sessionScoped {
		t.Fatalf("PropagateA2ATaint did not delegate: taint=%p from=%+v text=%q scoped=%v",
			gotTaint, propagateFrom, propagateText, sessionScoped)
	}
	deps.RecordSessionContentTaint("machine-1", "session-1", wantTaint)
	if recordMachine != "machine-1" || recordSession != "session-1" || recordedTaint != wantTaint {
		t.Fatalf("RecordSessionContentTaint did not delegate: %q/%q %p", recordMachine, recordSession, recordedTaint)
	}

	// Construction must fail fast if a required admission port is nil.
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("NewA2AHop with missing required ports must panic at construction time")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "missing required port") {
			t.Fatalf("unexpected panic value: %v", r)
		}
	}()
	NewA2AHop(platform.Base(nil), platform.SessionLookup(nil), &a2ahop.WakeBook{}, &inturn.Book[a2ahop.Note]{}, A2AHopPorts{})
}

// Verify NewNotifyLog validates every required platform and collaborator port at construction time and delegates
// every notifylog.Host method cleanly without borrowing external lock or slice pointers.
func TestNotifyLogExplicitPorts(t *testing.T) {
	ctx := t.Context()
	sched := &schedule.Schedule{Loaded: true}
	var changed bool
	var followUpID, followUpSoonID assistantwire.NotificationID
	var h notifylog.Host = notifyLogHost{notifyLogPorts: notifyLogPorts{
		NotificationsChanged: func(context.Context) { changed = true },
		DeliveryFollowUp:     func(_ context.Context, id assistantwire.NotificationID) { followUpID = id },
		DeliveryFollowUpSoon: func(_ context.Context, id assistantwire.NotificationID) { followUpSoonID = id },
		SessionTodo: func(_ context.Context, machine, session string) (string, bool) {
			return "todo-1", machine == "mac" && session == "sess-1"
		},
		MainConversation: func(context.Context) string { return "conv-main" },
		LockedSchedule: func(context.Context) (*schedule.Schedule, error) {
			return sched, nil
		},
	}}

	h.NotificationsChanged(ctx)
	h.DeliveryFollowUp(ctx, "ntf_1")
	h.DeliveryFollowUpSoon(ctx, "ntf_2")
	todoID, todoOK := h.SessionTodo(ctx, "mac", "sess-1")
	gotSched, err := h.LockedSchedule(ctx)
	if !changed || followUpID != "ntf_1" || followUpSoonID != "ntf_2" || !todoOK || todoID != "todo-1" ||
		h.MainConversation(ctx) != "conv-main" || err != nil || gotSched != sched {
		t.Fatalf("notifyLogHost did not delegate cleanly: changed=%v followUp=%q/%q todo=%q/%v main=%q sched=%p err=%v",
			changed, followUpID, followUpSoonID, todoID, todoOK, h.MainConversation(ctx), gotSched, err)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() NotifyLogPorts {
		return NotifyLogPorts{
			NotificationsChanged: func(context.Context) {},
			DeliveryFollowUp:     func(context.Context, assistantwire.NotificationID) {},
			DeliveryFollowUpSoon: func(context.Context, assistantwire.NotificationID) {},
			SessionTodo:          func(context.Context, string, string) (string, bool) { return "", false },
			MainConversation:     func(context.Context) string { return "" },
			LockedSchedule:       func(context.Context) (*schedule.Schedule, error) { return nil, nil },
		}
	}

	expectPanic("NewNotifyLog missing Base", "missing required port Base", func() {
		NewNotifyLog(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("NewNotifyLog missing Routes", "missing required port Routes", func() {
		NewNotifyLog(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*NotifyLogPorts)
	}{
		{"NotificationsChanged", func(p *NotifyLogPorts) { p.NotificationsChanged = nil }},
		{"DeliveryFollowUp", func(p *NotifyLogPorts) { p.DeliveryFollowUp = nil }},
		{"DeliveryFollowUpSoon", func(p *NotifyLogPorts) { p.DeliveryFollowUpSoon = nil }},
		{"SessionTodo", func(p *NotifyLogPorts) { p.SessionTodo = nil }},
		{"MainConversation", func(p *NotifyLogPorts) { p.MainConversation = nil }},
		{"LockedSchedule", func(p *NotifyLogPorts) { p.LockedSchedule = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewNotifyLog(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewNotifyLog(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewNotifyLog returned nil with all required ports")
	}
}

type stubClaimHost struct{ healthtell.ClaimHost }

// Verify NewHealthTell wires HealthDisabled explicitly through healthtell.WithHealthDisabled and fails fast when any
// required platform, claim, or delivery port is omitted at construction time.
func TestHealthTellExplicitPorts(t *testing.T) {
	ctx := t.Context()
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilClaim healthtell.ClaimHost = stubClaimHost{}
	fullPorts := func(disabled bool) HealthTellPorts {
		return HealthTellPorts{
			HealthDisabled:    func() bool { return disabled },
			MachineID:         func(context.Context) string { return "mac" },
			NoteReportTurn:    func(string) {},
			SendText:          func(context.Context, assistantwire.SessionRef, string, string) error { return nil },
			StartUserSignedIn: func(context.Context, assistantwire.StartParams) (proto.Session, error) { return proto.Session{}, nil },
			TrainingChatOpen:  func(context.Context, string, string, bool) bool { return false },
			UserSpoke:         func(context.Context, assistantwire.SessionRef) {},
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewHealthTell(nil, nonNilClaim, fullPorts(false))
	})
	expectPanic("missing ClaimHost", "missing required port ClaimHost", func() {
		NewHealthTell(nonNilBase, nil, fullPorts(false))
	})
	for _, tc := range []struct {
		name   string
		mutate func(*HealthTellPorts)
	}{
		{"HealthDisabled", func(p *HealthTellPorts) { p.HealthDisabled = nil }},
		{"MachineID", func(p *HealthTellPorts) { p.MachineID = nil }},
		{"NoteReportTurn", func(p *HealthTellPorts) { p.NoteReportTurn = nil }},
		{"SendText", func(p *HealthTellPorts) { p.SendText = nil }},
		{"StartUserSignedIn", func(p *HealthTellPorts) { p.StartUserSignedIn = nil }},
		{"TrainingChatOpen", func(p *HealthTellPorts) { p.TrainingChatOpen = nil }},
		{"UserSpoke", func(p *HealthTellPorts) { p.UserSpoke = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts(false)
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewHealthTell(nonNilBase, nonNilClaim, p)
			})
		})
	}

	c := NewHealthTell(nonNilBase, nonNilClaim, fullPorts(true))
	if c == nil {
		t.Fatal("NewHealthTell returned nil with all required ports")
	}
	if _, err := c.DeliverClaimed(ctx, "tell-1", "hello", "key-1", time.Now()); err != healthtell.ErrHealthDisabled {
		t.Fatalf("DeliverClaimed with disabled gate = %v, want ErrHealthDisabled", err)
	}
}

type stubClaimedWorkoutExt struct{ err error }

func (s stubClaimedWorkoutExt) SubmitClaimedWorkout(context.Context, []byte) error { return s.err }

// Verify NewWorkouts wires workouts.AuthorityPort explicitly and fails fast when any required platform, schedule, or
// Health authority port is omitted at construction time.
func TestWorkoutsExplicitPorts(t *testing.T) {
	ctx := t.Context()
	var ext any
	current := func() any { return ext }
	var authority workouts.AuthorityPort = workoutsHost{workoutsPorts: workoutsPorts{
		HealthClaimed:         func(context.Context) bool { return true },
		HealthWorkoutsBlocked: func(context.Context) bool { return true },
		HealthExtensions:      current,
	}}
	if err := authority.SubmitClaimedWorkout(ctx, []byte(`{}`)); err == nil || errors.Is(err, workouts.ErrInvalidReport) {
		t.Fatalf("upload before extensions were bound = %v, want a retryable error", err)
	}
	if !authority.HealthClaimed(ctx) || !authority.HealthWorkoutsBlocked(ctx) {
		t.Fatal("workoutsHost did not delegate authority booleans")
	}
	ext = stubClaimedWorkoutExt{}
	if err := authority.SubmitClaimedWorkout(ctx, []byte(`{}`)); err != nil {
		t.Fatalf("upload = %v", err)
	}
	ext = stubClaimedWorkoutExt{err: healthhost.ErrWorkoutRefused}
	if err := authority.SubmitClaimedWorkout(ctx, []byte(`{}`)); !errors.Is(err, workouts.ErrInvalidReport) {
		t.Fatalf("refused upload = %v, want ErrInvalidReport", err)
	}

	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func(blocked bool) WorkoutsPorts {
		return WorkoutsPorts{
			HealthWorkoutReport: func(context.Context, string, string) (assistantwire.StrengthReportPrompt, bool, error) {
				return assistantwire.StrengthReportPrompt{}, false, nil
			},
			HealthClaimed:         func(context.Context) bool { return true },
			HealthWorkoutsBlocked: func(context.Context) bool { return blocked },
			HealthExtensions:      current,
			LockedSchedule:        func(context.Context) (*schedule.Schedule, error) { return nil, nil },
			SaveLocked:            func(*schedule.Schedule, []schedule.Task) error { return nil },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewWorkouts(nil, nonNilRoutes, fullPorts(false))
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewWorkouts(nonNilBase, nil, fullPorts(false))
	})
	for _, tc := range []struct {
		name   string
		mutate func(*WorkoutsPorts)
	}{
		{"HealthWorkoutReport", func(p *WorkoutsPorts) { p.HealthWorkoutReport = nil }},
		{"HealthClaimed", func(p *WorkoutsPorts) { p.HealthClaimed = nil }},
		{"HealthWorkoutsBlocked", func(p *WorkoutsPorts) { p.HealthWorkoutsBlocked = nil }},
		{"HealthExtensions", func(p *WorkoutsPorts) { p.HealthExtensions = nil }},
		{"LockedSchedule", func(p *WorkoutsPorts) { p.LockedSchedule = nil }},
		{"SaveLocked", func(p *WorkoutsPorts) { p.SaveLocked = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts(false)
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewWorkouts(nonNilBase, nonNilRoutes, p)
			})
		})
	}

	c := NewWorkouts(nonNilBase, nonNilRoutes, fullPorts(true))
	if c == nil {
		t.Fatal("NewWorkouts returned nil with all required ports")
	}
	if _, created, err := c.EnsureClaimedTask(ctx, "workout-w1", "w1", "Run", "Running", "{}"); err == nil || created {
		t.Fatalf("EnsureClaimedTask with blocked gate = created=%v err=%v, want blocked error", created, err)
	}
}

// Verify NewSearchIndex validates all required platform and collaborator ports fail-fast at construction time and
// accepts an explicit optional PressureCheck hook without implicit host type assertions.
func TestSearchIndexExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	var mu sync.Mutex
	fullPorts := func() SearchIndexPorts {
		return SearchIndexPorts{
			ConversationAvailable: func(context.Context, string, string) error { return nil },
			ConversationDeleted:   func(context.Context, string, string) (bool, error) { return false, nil },
			Conversations:         func(context.Context) ([]proto.Session, string) { return nil, "" },
			DeletionFence:         func() sync.Locker { return &mu },
			DeletionLedger:        func(context.Context) func(string, string) bool { return nil },
			LogicalIndexCached:    func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) { return nil, nil },
			MachineID:             func(context.Context) string { return "mac" },
			OwnerLines:            func(context.Context, proto.Session, []db.SearchItemRow, []proto.Item) {},
			PhysicalAliases:       func(m string) []string { return []string{m} },
			StoreDurable:          func() bool { return false },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewSearchIndex(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewSearchIndex(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*SearchIndexPorts)
	}{
		{"ConversationAvailable", func(p *SearchIndexPorts) { p.ConversationAvailable = nil }},
		{"ConversationDeleted", func(p *SearchIndexPorts) { p.ConversationDeleted = nil }},
		{"Conversations", func(p *SearchIndexPorts) { p.Conversations = nil }},
		{"DeletionFence", func(p *SearchIndexPorts) { p.DeletionFence = nil }},
		{"DeletionLedger", func(p *SearchIndexPorts) { p.DeletionLedger = nil }},
		{"LogicalIndexCached", func(p *SearchIndexPorts) { p.LogicalIndexCached = nil }},
		{"MachineID", func(p *SearchIndexPorts) { p.MachineID = nil }},
		{"OwnerLines", func(p *SearchIndexPorts) { p.OwnerLines = nil }},
		{"PhysicalAliases", func(p *SearchIndexPorts) { p.PhysicalAliases = nil }},
		{"StoreDurable", func(p *SearchIndexPorts) { p.StoreDurable = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewSearchIndex(nonNilBase, nonNilRoutes, p)
			})
		})
	}

	p := fullPorts()
	p.PressureCheck = func(context.Context) bool { return true }
	if NewSearchIndex(nonNilBase, nonNilRoutes, p, searchindex.WithPressureCheck(func(context.Context) bool { return false })) == nil {
		t.Fatal("NewSearchIndex returned nil with all required ports")
	}
}

// Verify NewMemoryDream validates all required platform and collaborator ports fail-fast at construction time.
func TestMemoryDreamExplicitPorts(t *testing.T) {
	expectPanic := func(name, wantSub string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s: expected panic", name)
			}
			if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSub) {
				t.Fatalf("%s: unexpected panic: %v (want %q)", name, r, wantSub)
			}
		}()
		fn()
	}

	var nonNilBase platform.Base = struct{ platform.Base }{}
	var nonNilRoutes platform.Routes = struct{ platform.Routes }{}
	fullPorts := func() MemoryDreamPorts {
		return MemoryDreamPorts{
			Binding:               func(context.Context) memorydream.Binding { return memorydream.Binding{} },
			ConversationAvailable: func(context.Context, string, string) (error, bool) { return nil, false },
			ConversationRowSpace:  func(context.Context, proto.Session) (string, bool) { return "", true },
			HasBotInboxItem:       func(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool) bool { return false },
			HistorySession: func(context.Context, string, string) (proto.Session, bool, bool) {
				return proto.Session{}, false, false
			},
			HoldDeletes: func() func() { return func() {} },
			InboxConfig: func(context.Context, bool) (assistantwire.InboxConfig, error) {
				return assistantwire.InboxConfig{}, nil
			},
			JustMeNow: func(string, string) bool { return false },
			KBWriteFacts: func(context.Context, string, string) (bool, bool, bool, bool, string) {
				return false, false, false, false, ""
			},
			Knowledge:    func() *knowledge.Component { return nil },
			LogicalIndex: func() (map[[2]string]*db.LogicalConversation, error) { return nil, nil },
			Models:       func() *models.Component { return nil },
			OriginMachineRow: func(context.Context, string, string) (proto.Session, bool, bool, string, bool, error) {
				return proto.Session{}, false, false, "", false, nil
			},
			OriginRecord: func(context.Context, string, *assistantwire.InboxVisibilityConfig) (bool, string, string, bool, bool, bool) {
				return false, "", "", false, false, false
			},
			OriginSpace: func(context.Context, string, func(string) string) (string, string, string) { return "", "", "" },
			OriginPolicy: func(context.Context, string) (bool, string, bool, error) {
				return false, "", false, nil
			},
			OwnerStyle: func() *ownerstyle.Component { return nil },
			PhysicalLogicalIndex: func(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
				return nil, nil
			},
			ReadNotedSpaces: func(context.Context, []string) (map[string]string, error) { return nil, nil },
		}
	}

	expectPanic("missing Base", "missing required port Base", func() {
		NewMemoryDream(nil, nonNilRoutes, fullPorts())
	})
	expectPanic("missing Routes", "missing required port Routes", func() {
		NewMemoryDream(nonNilBase, nil, fullPorts())
	})
	for _, tc := range []struct {
		name   string
		mutate func(*MemoryDreamPorts)
	}{
		{"Binding", func(p *MemoryDreamPorts) { p.Binding = nil }},
		{"ConversationAvailable", func(p *MemoryDreamPorts) { p.ConversationAvailable = nil }},
		{"ConversationRowSpace", func(p *MemoryDreamPorts) { p.ConversationRowSpace = nil }},
		{"HasBotInboxItem", func(p *MemoryDreamPorts) { p.HasBotInboxItem = nil }},
		{"HistorySession", func(p *MemoryDreamPorts) { p.HistorySession = nil }},
		{"HoldDeletes", func(p *MemoryDreamPorts) { p.HoldDeletes = nil }},
		{"InboxConfig", func(p *MemoryDreamPorts) { p.InboxConfig = nil }},
		{"JustMeNow", func(p *MemoryDreamPorts) { p.JustMeNow = nil }},
		{"KBWriteFacts", func(p *MemoryDreamPorts) { p.KBWriteFacts = nil }},
		{"Knowledge", func(p *MemoryDreamPorts) { p.Knowledge = nil }},
		{"LogicalIndex", func(p *MemoryDreamPorts) { p.LogicalIndex = nil }},
		{"Models", func(p *MemoryDreamPorts) { p.Models = nil }},
		{"OriginMachineRow", func(p *MemoryDreamPorts) { p.OriginMachineRow = nil }},
		{"OriginRecord", func(p *MemoryDreamPorts) { p.OriginRecord = nil }},
		{"OriginSpace", func(p *MemoryDreamPorts) { p.OriginSpace = nil }},
		{"OriginPolicy", func(p *MemoryDreamPorts) { p.OriginPolicy = nil }},
		{"OwnerStyle", func(p *MemoryDreamPorts) { p.OwnerStyle = nil }},
		{"PhysicalLogicalIndex", func(p *MemoryDreamPorts) { p.PhysicalLogicalIndex = nil }},
		{"ReadNotedSpaces", func(p *MemoryDreamPorts) { p.ReadNotedSpaces = nil }},
	} {
		t.Run("missing_"+tc.name, func(t *testing.T) {
			p := fullPorts()
			tc.mutate(&p)
			expectPanic(tc.name, "missing required port "+tc.name, func() {
				NewMemoryDream(nonNilBase, nonNilRoutes, p)
			})
		})
	}
	if NewMemoryDream(nonNilBase, nonNilRoutes, fullPorts()) == nil {
		t.Fatal("NewMemoryDream returned nil with all required ports")
	}
}
func assertMissingPortPanic(t *testing.T, portName string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic for missing port %s", portName)
		}
		want := "missing required port " + portName
		if msg, ok := r.(string); !ok || !strings.Contains(msg, want) {
			t.Fatalf("unexpected panic %v, want substring %q", r, want)
		}
	}()
	fn()
}

type portDrop[P any] struct {
	name string
	drop func(*P)
}

func assertRequiredPorts[P any](t *testing.T, full P, drops []portDrop[P], construct func(P)) {
	t.Helper()
	for _, d := range drops {
		t.Run("missing_"+d.name, func(t *testing.T) {
			p := full
			d.drop(&p)
			assertMissingPortPanic(t, d.name, func() { construct(p) })
		})
	}
}

type stubAssemblyBase struct{ platform.Base }

func (stubAssemblyBase) Store() platform.Store { return nil }

// Verify all remaining non-frozen assembly constructors enforce required ports fail-fast at construction time,
// preserve legitimately optional hooks (LogicalHistoryPorts.SetSessionsFromNode and OwnerStylePorts.ToneResolver),
// and delegate host methods cleanly.
func TestAllNonFrozenConstructorsFailFast(t *testing.T) {
	var (
		nonNilBase     platform.Base          = stubAssemblyBase{}
		nonNilRoutes   platform.Routes        = struct{ platform.Routes }{}
		nonNilSessions platform.SessionLookup = struct{ platform.SessionLookup }{}
		nonNilRequest  platform.Request       = struct{ platform.Request }{}
	)

	t.Run("NewAutoFresh", func(t *testing.T) {
		full := AutoFreshPorts{
			ConversationSwitchBusy:    func(string, string, proto.Session) bool { return false },
			Convswitch:                func() *convswitch.Component { return nil },
			HasPendingMainInteraction: func(string, string) bool { return false },
			HistoryTimeout:            func() time.Duration { return time.Second },
			IsGuest:                   func(context.Context, string, string) bool { return false },
			IsStopping:                func() bool { return false },
			LogicalHistory:            func() *logicalhistory.Component { return nil },
			MainAutoCompact:           &maincompact.Book{},
			MeetingTurnNow:            func(string, string) bool { return false },
			Models:                    func() *models.Component { return nil },
			Policy:                    func() segmentrotate.Policy { return segmentrotate.Policy{} },
			QueuedFor:                 func(string) int { return 0 },
			Roles:                     func(context.Context) autofresh.Roles { return autofresh.Roles{} },
			Rotates:                   func(context.Context, string, string) bool { return false },
			SegmentsEnabled:           func(context.Context) bool { return true },
			TargetMachine:             func(context.Context, string) string { return "m1" },
		}
		assertMissingPortPanic(t, "Base", func() { NewAutoFresh(nil, full) })
		assertRequiredPorts(t, full, []portDrop[AutoFreshPorts]{
			{"ConversationSwitchBusy", func(p *AutoFreshPorts) { p.ConversationSwitchBusy = nil }},
			{"Convswitch", func(p *AutoFreshPorts) { p.Convswitch = nil }},
			{"HasPendingMainInteraction", func(p *AutoFreshPorts) { p.HasPendingMainInteraction = nil }},
			{"HistoryTimeout", func(p *AutoFreshPorts) { p.HistoryTimeout = nil }},
			{"IsGuest", func(p *AutoFreshPorts) { p.IsGuest = nil }},
			{"IsStopping", func(p *AutoFreshPorts) { p.IsStopping = nil }},
			{"LogicalHistory", func(p *AutoFreshPorts) { p.LogicalHistory = nil }},
			{"MainAutoCompact", func(p *AutoFreshPorts) { p.MainAutoCompact = nil }},
			{"MeetingTurnNow", func(p *AutoFreshPorts) { p.MeetingTurnNow = nil }},
			{"Models", func(p *AutoFreshPorts) { p.Models = nil }},
			{"Policy", func(p *AutoFreshPorts) { p.Policy = nil }},
			{"QueuedFor", func(p *AutoFreshPorts) { p.QueuedFor = nil }},
			{"Roles", func(p *AutoFreshPorts) { p.Roles = nil }},
			{"Rotates", func(p *AutoFreshPorts) { p.Rotates = nil }},
			{"SegmentsEnabled", func(p *AutoFreshPorts) { p.SegmentsEnabled = nil }},
			{"TargetMachine", func(p *AutoFreshPorts) { p.TargetMachine = nil }},
		}, func(p AutoFreshPorts) { NewAutoFresh(nonNilBase, p) })
		if NewAutoFresh(nonNilBase, full) == nil {
			t.Fatal("NewAutoFresh returned nil")
		}
	})

	t.Run("NewConvAttention", func(t *testing.T) {
		var published string
		full := ConvAttentionPorts{
			NodeLayer:       func() bool { return true },
			PublishSessions: func(m string) { published = m },
		}
		assertMissingPortPanic(t, "Base", func() { NewConvAttention(nil, nonNilSessions, full) })
		assertMissingPortPanic(t, "SessionLookup", func() { NewConvAttention(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[ConvAttentionPorts]{
			{"NodeLayer", func(p *ConvAttentionPorts) { p.NodeLayer = nil }},
			{"PublishSessions", func(p *ConvAttentionPorts) { p.PublishSessions = nil }},
		}, func(p ConvAttentionPorts) { NewConvAttention(nonNilBase, nonNilSessions, p) })
		if NewConvAttention(nonNilBase, nonNilSessions, full) == nil {
			t.Fatal("NewConvAttention returned nil")
		}
		h := convAttentionHost{Base: nonNilBase, SessionLookup: nonNilSessions, convAttentionPorts: full}
		h.PublishSessions("m1")
		if published != "m1" || !h.NodeLayer() {
			t.Fatalf("convAttentionHost delegation failed: published=%q", published)
		}
	})

	t.Run("NewConvSwitch", func(t *testing.T) {
		same := func(a, b string) bool { return a == b }
		full := ConvSwitchPorts{
			AccessibleConversationOnMachine: func(context.Context, string, string, string) (proto.Session, error) { return proto.Session{}, nil },
			AutoFresh:                       func() convswitch.RotationPolicy { return nil },
			ConversationSwitch:              func() convswitch.ConversationSwitch { return nil },
			ConfirmOutbound: func(context.Context, string, string, string, string, string, json.RawMessage) (bool, string, error) {
				return true, "", nil
			},
			ConversationSwitchBlocked: func(string, string, proto.Session, bool) (bool, bool) { return false, false },
			DirectionMachine:          func(context.Context, string) string { return "m1" },
			HistoryWake:               func() {},
			KnownSpace:                func(context.Context, string) (string, error) { return "", nil },
			LimitFallbackStatus: func(context.Context, convswitch.ConversationSwitchItem, proto.Session, convswitch.ConversationSwitchFallback) (bool, bool) {
				return false, false
			},
			LimitRestoreNodeOffline: func(context.Context, string) bool { return false },
			LinkDown:                func(error) bool { return false },
			LogicalChanged:          func() {},
			MachineID:               func(context.Context) string { return "m1" },
			Models:                  func() convswitch.SwitchModels { return nil },
			Refusal:                 func(context.Context, string) error { return nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewConvSwitch(nil, nonNilRoutes, same, full) })
		assertMissingPortPanic(t, "Routes", func() { NewConvSwitch(nonNilBase, nil, same, full) })
		assertMissingPortPanic(t, "SameMachine", func() { NewConvSwitch(nonNilBase, nonNilRoutes, nil, full) })
		assertRequiredPorts(t, full, []portDrop[ConvSwitchPorts]{
			{"AccessibleConversationOnMachine", func(p *ConvSwitchPorts) { p.AccessibleConversationOnMachine = nil }},
			{"AutoFresh", func(p *ConvSwitchPorts) { p.AutoFresh = nil }},
			{"ConversationSwitch", func(p *ConvSwitchPorts) { p.ConversationSwitch = nil }},
			{"ConfirmOutbound", func(p *ConvSwitchPorts) { p.ConfirmOutbound = nil }},
			{"ConversationSwitchBlocked", func(p *ConvSwitchPorts) { p.ConversationSwitchBlocked = nil }},
			{"DirectionMachine", func(p *ConvSwitchPorts) { p.DirectionMachine = nil }},
			{"HistoryWake", func(p *ConvSwitchPorts) { p.HistoryWake = nil }},
			{"KnownSpace", func(p *ConvSwitchPorts) { p.KnownSpace = nil }},
			{"LimitFallbackStatus", func(p *ConvSwitchPorts) { p.LimitFallbackStatus = nil }},
			{"LimitRestoreNodeOffline", func(p *ConvSwitchPorts) { p.LimitRestoreNodeOffline = nil }},
			{"LinkDown", func(p *ConvSwitchPorts) { p.LinkDown = nil }},
			{"LogicalChanged", func(p *ConvSwitchPorts) { p.LogicalChanged = nil }},
			{"MachineID", func(p *ConvSwitchPorts) { p.MachineID = nil }},
			{"Models", func(p *ConvSwitchPorts) { p.Models = nil }},
			{"Refusal", func(p *ConvSwitchPorts) { p.Refusal = nil }},
		}, func(p ConvSwitchPorts) { NewConvSwitch(nonNilBase, nonNilRoutes, same, p) })
		if NewConvSwitch(nonNilBase, nonNilRoutes, same, full) == nil {
			t.Fatal("NewConvSwitch returned nil")
		}
	})

	t.Run("NewExternalSources", func(t *testing.T) {
		full := ExternalSourcesPorts{
			AuditFleetAutonomy: func(context.Context, string, string, string, string, string, string, json.RawMessage, json.RawMessage, string, json.RawMessage, proto.DecisionClass, func(context.Context) error) error {
				return nil
			},
			CardWait:                      func() time.Duration { return time.Second },
			Direction:                     func(context.Context, string) (string, bool, bool) { return "", false, true },
			DispatchScheduleGuard:         func(context.Context, string, string) error { return nil },
			EnsureTodosLoaded:             func(context.Context) error { return nil },
			InternalFleetAutonomyCallerOK: func(context.Context, string, string) bool { return false },
			IsGuest:                       func(context.Context, string, string) bool { return false },
			IsPageRoutineConversation:     func(context.Context, string, string) bool { return false },
			KnownSpace:                    func(context.Context, string) (string, error) { return "", nil },
			SourceRequiresChosenSender:    func(string) bool { return false },
			SavedLeaders:                  func(context.Context) ([]string, bool) { return nil, true },
			MainOn:                        func(context.Context, string, string) bool { return false },
			OwnerTurnTexts:                func(context.Context, string, string) ([]string, bool) { return nil, false },
			TodoTitle:                     func(string) (string, bool) { return "", false },
			TodosChanged:                  func(context.Context) {},
			ToolsNamed:                    func(context.Context, ...string) []proto.Tool { return nil },
			TrackTitle:                    func(context.Context, string) (string, bool) { return "", false },
			WaitPreparedCard: func(context.Context, proto.Interaction, approvalops.Operation) (approvalops.Outcome, error) {
				return approvalops.Outcome{}, nil
			},
			WatchesChanged: func(context.Context) {},
		}
		assertMissingPortPanic(t, "Base", func() { NewExternalSources(nil, nonNilRequest, full) })
		assertMissingPortPanic(t, "Request", func() { NewExternalSources(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[ExternalSourcesPorts]{
			{"AuditFleetAutonomy", func(p *ExternalSourcesPorts) { p.AuditFleetAutonomy = nil }},
			{"CardWait", func(p *ExternalSourcesPorts) { p.CardWait = nil }},
			{"Direction", func(p *ExternalSourcesPorts) { p.Direction = nil }},
			{"DispatchScheduleGuard", func(p *ExternalSourcesPorts) { p.DispatchScheduleGuard = nil }},
			{"EnsureTodosLoaded", func(p *ExternalSourcesPorts) { p.EnsureTodosLoaded = nil }},
			{"InternalFleetAutonomyCallerOK", func(p *ExternalSourcesPorts) { p.InternalFleetAutonomyCallerOK = nil }},
			{"IsGuest", func(p *ExternalSourcesPorts) { p.IsGuest = nil }},
			{"IsPageRoutineConversation", func(p *ExternalSourcesPorts) { p.IsPageRoutineConversation = nil }},
			{"KnownSpace", func(p *ExternalSourcesPorts) { p.KnownSpace = nil }},
			{"SavedLeaders", func(p *ExternalSourcesPorts) { p.SavedLeaders = nil }},
			{"MainOn", func(p *ExternalSourcesPorts) { p.MainOn = nil }},
			{"OwnerTurnTexts", func(p *ExternalSourcesPorts) { p.OwnerTurnTexts = nil }},
			{"TodoTitle", func(p *ExternalSourcesPorts) { p.TodoTitle = nil }},
			{"TodosChanged", func(p *ExternalSourcesPorts) { p.TodosChanged = nil }},
			{"ToolsNamed", func(p *ExternalSourcesPorts) { p.ToolsNamed = nil }},
			{"TrackTitle", func(p *ExternalSourcesPorts) { p.TrackTitle = nil }},
			{"WaitPreparedCard", func(p *ExternalSourcesPorts) { p.WaitPreparedCard = nil }},
			{"WatchesChanged", func(p *ExternalSourcesPorts) { p.WatchesChanged = nil }},
			{"SourceRequiresChosenSender", func(p *ExternalSourcesPorts) { p.SourceRequiresChosenSender = nil }},
		}, func(p ExternalSourcesPorts) { NewExternalSources(nonNilBase, nonNilRequest, p) })
		if NewExternalSources(nonNilBase, nonNilRequest, full) == nil {
			t.Fatal("NewExternalSources returned nil")
		}
	})

	t.Run("NewExtTranscribe", func(t *testing.T) {
		full := ExtTranscribePorts{
			Jobs:                func() *exttranscribe.Jobs { return &exttranscribe.Jobs{} },
			Transcribers:        func() exttranscribe.Transcribers { return nil },
			TranscriptionTarget: func(context.Context) (string, error) { return "m1", nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewExtTranscribe(nil, time.Second, full) })
		assertRequiredPorts(t, full, []portDrop[ExtTranscribePorts]{
			{"Jobs", func(p *ExtTranscribePorts) { p.Jobs = nil }},
			{"Transcribers", func(p *ExtTranscribePorts) { p.Transcribers = nil }},
			{"TranscriptionTarget", func(p *ExtTranscribePorts) { p.TranscriptionTarget = nil }},
		}, func(p ExtTranscribePorts) { NewExtTranscribe(nonNilBase, time.Second, p) })
		if NewExtTranscribe(nonNilBase, time.Second, full) == nil {
			t.Fatal("NewExtTranscribe returned nil")
		}
	})

	t.Run("NewFeed", func(t *testing.T) {
		full := FeedPorts{
			ConversationMachine:        func(context.Context, string, string) string { return "m1" },
			ConversationSpace:          func(context.Context, string, bool) (string, bool) { return "", false },
			EnsureTodosLoaded:          func(context.Context) error { return nil },
			ExtensionHides:             func(context.Context, string) bool { return false },
			ExtensionHidesConversation: func(context.Context, proto.Session) bool { return false },
			InteractionStore:           func(string) (feed.InteractionStore, string) { return nil, "" },
			AssistantRow:               func(proto.Session) (bool, bool) { return false, false },
			KeptFeed:                   func(string, feed.Window) ([]assistantwire.FeedItem, map[string]bool) { return nil, nil },
			LaterTodos:                 func(context.Context) (map[string]string, bool) { return nil, false },
			LogicalRowSpace:            func(context.Context, proto.Session) (string, bool, bool) { return "", false, false },
			MachineAllowed:             func(context.Context, string, string) bool { return true },
			PendingInteractions:        func() []proto.Interaction { return nil },
			PresentItem:                func(context.Context, assistantwire.FeedItem) assistantwire.FeedItem { return assistantwire.FeedItem{} },
			CardDoneAt:                 func(context.Context, []string, bool) map[string]time.Time { return nil },
			ArchivedFeed:               func(context.Context, string, []assistantwire.FeedItem) []assistantwire.FeedItem { return nil },
			RoutineSessions:            func(context.Context) (map[string]string, bool) { return nil, false },
			SessionTodos:               func(map[[2]string]bool) map[[2]string][]string { return nil },
			Todo:                       func(string) (bool, bool) { return false, false },
			TodosHidden:                func(context.Context, []string) map[string]bool { return nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewFeed(nil, full) })
		assertRequiredPorts(t, full, []portDrop[FeedPorts]{
			{"ConversationMachine", func(p *FeedPorts) { p.ConversationMachine = nil }},
			{"ConversationSpace", func(p *FeedPorts) { p.ConversationSpace = nil }},
			{"EnsureTodosLoaded", func(p *FeedPorts) { p.EnsureTodosLoaded = nil }},
			{"ExtensionHides", func(p *FeedPorts) { p.ExtensionHides = nil }},
			{"ExtensionHidesConversation", func(p *FeedPorts) { p.ExtensionHidesConversation = nil }},
			{"InteractionStore", func(p *FeedPorts) { p.InteractionStore = nil }},
			{"AssistantRow", func(p *FeedPorts) { p.AssistantRow = nil }},
			{"KeptFeed", func(p *FeedPorts) { p.KeptFeed = nil }},
			{"LaterTodos", func(p *FeedPorts) { p.LaterTodos = nil }},
			{"LogicalRowSpace", func(p *FeedPorts) { p.LogicalRowSpace = nil }},
			{"MachineAllowed", func(p *FeedPorts) { p.MachineAllowed = nil }},
			{"PendingInteractions", func(p *FeedPorts) { p.PendingInteractions = nil }},
			{"PresentItem", func(p *FeedPorts) { p.PresentItem = nil }},
			{"CardDoneAt", func(p *FeedPorts) { p.CardDoneAt = nil }},
			{"ArchivedFeed", func(p *FeedPorts) { p.ArchivedFeed = nil }},
			{"RoutineSessions", func(p *FeedPorts) { p.RoutineSessions = nil }},
			{"SessionTodos", func(p *FeedPorts) { p.SessionTodos = nil }},
			{"Todo", func(p *FeedPorts) { p.Todo = nil }},
			{"TodosHidden", func(p *FeedPorts) { p.TodosHidden = nil }},
		}, func(p FeedPorts) { NewFeed(nonNilBase, p) })
		if NewFeed(nonNilBase, full) == nil {
			t.Fatal("NewFeed returned nil")
		}
	})
	t.Run("NewInfoTag", func(t *testing.T) {
		full := InfoTagPorts{
			Answers:           &infotagcap.Cache{},
			Categories:        func() ([]string, int) { return nil, 1 },
			ConversationSpace: func(context.Context, string) (string, bool) { return "", false },
			Models:            func() *models.Component { return nil },
			TrackFloor:        func(context.Context, string) ([]string, bool) { return nil, false },
			TrackFocus:        func(context.Context, string) ([]string, []string, bool) { return nil, nil, false },
			Waiting:           &infotagwait.Book{},
		}
		assertMissingPortPanic(t, "Base", func() { NewInfoTag(nil, nonNilSessions, full) })
		assertMissingPortPanic(t, "SessionLookup", func() { NewInfoTag(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[InfoTagPorts]{
			{"Answers", func(p *InfoTagPorts) { p.Answers = nil }},
			{"Categories", func(p *InfoTagPorts) { p.Categories = nil }},
			{"ConversationSpace", func(p *InfoTagPorts) { p.ConversationSpace = nil }},
			{"Models", func(p *InfoTagPorts) { p.Models = nil }},
			{"TrackFloor", func(p *InfoTagPorts) { p.TrackFloor = nil }},
			{"TrackFocus", func(p *InfoTagPorts) { p.TrackFocus = nil }},
			{"Waiting", func(p *InfoTagPorts) { p.Waiting = nil }},
		}, func(p InfoTagPorts) { NewInfoTag(nonNilBase, nonNilSessions, p) })
		if NewInfoTag(nonNilBase, nonNilSessions, full) == nil {
			t.Fatal("NewInfoTag returned nil")
		}
	})

	t.Run("NewLarkAgentModel", func(t *testing.T) {
		full := LarkAgentModelPorts{
			ConversationSwitchResolver: func(string) convswitch.Resolver { return nil },
			Convswitch:                 func() *convswitch.Component { return nil },
			HistoryWake:                func() {},
			LarkAgentConversation:      func(context.Context, string, string) bool { return false },
			LarkxChannelOrigin:         func(context.Context, string, string) bool { return false },
			LogicalChanged:             func() {},
			LogicalEngine:              func(context.Context, string, string) (string, bool, error) { return "", false, nil },
			LogicalSendModel:           func(context.Context, string, string, map[string]any) (bool, error) { return false, nil },
			Models:                     func() *models.Component { return nil },
			SegmentsEnabled:            func(context.Context) bool { return true },
			SessionEngineAgent:         func(proto.Session) string { return "claude" },
		}
		assertMissingPortPanic(t, "Base", func() { NewLarkAgentModel(nil, full) })
		assertRequiredPorts(t, full, []portDrop[LarkAgentModelPorts]{
			{"ConversationSwitchResolver", func(p *LarkAgentModelPorts) { p.ConversationSwitchResolver = nil }},
			{"Convswitch", func(p *LarkAgentModelPorts) { p.Convswitch = nil }},
			{"HistoryWake", func(p *LarkAgentModelPorts) { p.HistoryWake = nil }},
			{"LarkAgentConversation", func(p *LarkAgentModelPorts) { p.LarkAgentConversation = nil }},
			{"LarkxChannelOrigin", func(p *LarkAgentModelPorts) { p.LarkxChannelOrigin = nil }},
			{"LogicalChanged", func(p *LarkAgentModelPorts) { p.LogicalChanged = nil }},
			{"LogicalEngine", func(p *LarkAgentModelPorts) { p.LogicalEngine = nil }},
			{"LogicalSendModel", func(p *LarkAgentModelPorts) { p.LogicalSendModel = nil }},
			{"Models", func(p *LarkAgentModelPorts) { p.Models = nil }},
			{"SegmentsEnabled", func(p *LarkAgentModelPorts) { p.SegmentsEnabled = nil }},
			{"SessionEngineAgent", func(p *LarkAgentModelPorts) { p.SessionEngineAgent = nil }},
		}, func(p LarkAgentModelPorts) { NewLarkAgentModel(nonNilBase, p) })
		if NewLarkAgentModel(nonNilBase, full) == nil {
			t.Fatal("NewLarkAgentModel returned nil")
		}
	})

	t.Run("NewLogicalHistory", func(t *testing.T) {
		var setMachine string
		full := LogicalHistoryPorts{
			CachedFeed:            func(string, []proto.FeedID) []assistantwire.FeedItem { return nil },
			Canonical:             func(m string) string { return m },
			ConversationAvailable: func(context.Context, string, string) error { return nil },
			Handoff:               func(string, []prompts.HandoffTurn, bool) (json.RawMessage, error) { return nil, nil },
			HiddenFromExtension:   func(context.Context, string) bool { return false },
			HistoryAnswer: func(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
				return nil, false, nil
			},
			HistoryRewound: func(string, string) {},
			Hub:            func() ports.Hub { return nil },
			IsMain:         func(context.Context, string, string) bool { return false },
			ListedSession:  func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			LogicalChanged: func() {},
			LogicalConversation: func(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
				return nil, nil
			},
			LogicalRewind: func(context.Context, string, devicewire.NodeCall) (json.RawMessage, bool, error) {
				return nil, false, nil
			},
			MissingTranscript:        func(error) bool { return false },
			PhysicalDevices:          func() ports.Devices { return nil },
			PresentFeed:              func(context.Context, []assistantwire.FeedItem) {},
			RawFeed:                  func(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) { return nil, nil },
			ReadPhysical:             func(context.Context, string, string, any) (json.RawMessage, error) { return nil, nil },
			Refusal:                  func(context.Context, string) error { return nil },
			SupersedeQuotes:          func(context.Context, string, []string) {},
			Supervises:               func(context.Context, string) bool { return false },
			UnwrittenSegmentReadable: func(context.Context, *db.LogicalConversation, logwire.Segment) bool { return false },
			DeviceLayer:              func() ports.Devices { return nil },
			Epoch:                    func() string { return "e1" },
			PhysicalSameMachine:      func(a, b string) bool { return a == b },
			PhysicalAliases:          func(m string) []string { return []string{m} },
			PhysicalLogicalIndex: func(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
				return nil, nil
			},
			LogicalCall: func(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
				return nil, false, nil
			},
			LogicalCaller: func(context.Context, string, string) (string, string, *db.LogicalConversation, error) {
				return "", "", nil, nil
			},
			NodeRequest:      func(context.Context, string, string, json.RawMessage) (any, bool, error) { return nil, false, nil },
			NodeAnswer:       func(context.Context, string, string, json.RawMessage) (any, bool, error) { return nil, false, nil },
			NodeEvent:        func(string, string, json.RawMessage) bool { return false },
			Tool:             func(context.Context, assistantwire.ToolCall) proto.ToolResult { return proto.ToolResult{} },
			ModuleRuntime:    func() *modruntime.Runtime { return nil },
			Models:           func() *models.Component { return nil },
			WakeSchedule:     func() {},
			ActiveSupervisor: func(context.Context, string) (supervisionstore.Record, bool) { return supervisionstore.Record{}, false },
			SupervisionRoleOf: func(context.Context, string) supervisionrole.Role {
				var zero supervisionrole.Role
				return zero
			},
			SupervisionRuntimeRefusal: func(context.Context, string) error { return nil },
			ElicitationReachable:      func(proto.Interaction) bool { return false },
			PendingInteractions:       func() []proto.Interaction { return nil },
			SettingsMachineID:         func(context.Context) string { return "m1" },
			SegmentsEnabled:           func(context.Context) bool { return true },
			GuestOf:                   func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
			Followed:                  func(string, string) bool { return false },
			MachinePhysicallyOffline:  func(context.Context, string) bool { return false },
			ReadNotedSpaces:           func(context.Context, []string) (map[string]string, error) { return nil, nil },
			TrackStrictness:           func(context.Context, string) int { return 0 },
			DirectionClearFacts:       func(context.Context, string) (bool, bool, bool) { return false, false, false },
			LogicalTargetCheck:        func(context.Context, string, string) (bool, string, error) { return false, "", nil },
			UnlistedSessionMissing:    func(context.Context, string, string, bool) bool { return false },
			FleetInteraction:          func(string) (proto.Interaction, bool, bool, bool) { return proto.Interaction{}, false, false, false },
			FleetInteractionLive:      func(string) bool { return false },
			PersistentOwnerProposal:   func(proto.Interaction) bool { return false },
			ReservedCardError:         func(proto.Interaction) error { return nil },
			BusError:                  func(err error) error { return err },
			ConversationInputHandoff: func(context.Context, ports.LogicalSwitchStore, *db.LogicalConversation, string) (json.RawMessage, error) {
				return nil, nil
			},
			RelayReleaseUnstartedTurn: func(string, string) {},
			QueuedFor:                 func(string) int { return 0 },
			DrainIfIdle:               func(context.Context, string, string) {},
			DrainLogicalInput:         func(context.Context, ports.LogicalSwitchStore, *db.LogicalConversation) error { return nil },
			WakeRelaysFor:             func(string, string) {},
			AdoptLogicalSwitchSource: func(context.Context, ports.LogicalConversationStore, string, string, proto.Session, bool, bool) (*db.LogicalConversation, error) {
				return nil, nil
			},
			AdvanceLogicalSwitch: func(context.Context, ports.LogicalSwitchStore, *db.LogicalConversation, *logicalhistory.DirectionClearIntent) error {
				return nil
			},
			AfterLogicalSwitchCancel:    func(context.Context, ports.LogicalSwitchStore, string, string) {},
			ExpireLogicalSwitch:         func(context.Context, ports.LogicalSwitchStore, *db.LogicalConversation, time.Time) bool { return false },
			LogicalSwitchTail:           func(context.Context, *db.LogicalConversation, logwire.Segment) (int, error) { return 0, nil },
			LogicalSwitchRejectedNotice: func(context.Context, *db.LogicalConversation, *db.ConversationSwitch, string) {},
			HistoryWake:                 func() {},
			HistorySignal:               func(string, string, json.RawMessage) {},
			PublishSoon:                 func() {},
			AppendFeedItem: func(context.Context, string, bool, string, string, string, any, time.Time) (assistantwire.FeedItem, bool, error) {
				return assistantwire.FeedItem{}, false, nil
			},
			SetSessions:          func(m string, _ []proto.Session) { setMachine = m },
			SetSessionsFromNode:  func(string, []proto.Session, logicalhistory.Projection) {},
			InOrder:              func(func()) {},
			ForgetSearchRefusals: func() {},
			PhysicalCall: func(context.Context, logicalhistory.PhysicalBasis, int64, *logicalhistory.HeldLease, string, string, any) (json.RawMessage, error) {
				return nil, nil
			},
			Now: time.Now,
		}
		assertMissingPortPanic(t, "Base", func() { NewLogicalHistory(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewLogicalHistory(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[LogicalHistoryPorts]{
			{"CachedFeed", func(p *LogicalHistoryPorts) { p.CachedFeed = nil }},
			{"Canonical", func(p *LogicalHistoryPorts) { p.Canonical = nil }},
			{"ConversationAvailable", func(p *LogicalHistoryPorts) { p.ConversationAvailable = nil }},
			{"Handoff", func(p *LogicalHistoryPorts) { p.Handoff = nil }},
			{"HiddenFromExtension", func(p *LogicalHistoryPorts) { p.HiddenFromExtension = nil }},
			{"HistoryAnswer", func(p *LogicalHistoryPorts) { p.HistoryAnswer = nil }},
			{"HistoryRewound", func(p *LogicalHistoryPorts) { p.HistoryRewound = nil }},
			{"Hub", func(p *LogicalHistoryPorts) { p.Hub = nil }},
			{"IsMain", func(p *LogicalHistoryPorts) { p.IsMain = nil }},
			{"ListedSession", func(p *LogicalHistoryPorts) { p.ListedSession = nil }},
			{"LogicalChanged", func(p *LogicalHistoryPorts) { p.LogicalChanged = nil }},
			{"LogicalConversation", func(p *LogicalHistoryPorts) { p.LogicalConversation = nil }},
			{"LogicalRewind", func(p *LogicalHistoryPorts) { p.LogicalRewind = nil }},
			{"MissingTranscript", func(p *LogicalHistoryPorts) { p.MissingTranscript = nil }},
			{"PhysicalDevices", func(p *LogicalHistoryPorts) { p.PhysicalDevices = nil }},
			{"PresentFeed", func(p *LogicalHistoryPorts) { p.PresentFeed = nil }},
			{"RawFeed", func(p *LogicalHistoryPorts) { p.RawFeed = nil }},
			{"ReadPhysical", func(p *LogicalHistoryPorts) { p.ReadPhysical = nil }},
			{"Refusal", func(p *LogicalHistoryPorts) { p.Refusal = nil }},
			{"SupersedeQuotes", func(p *LogicalHistoryPorts) { p.SupersedeQuotes = nil }},
			{"Supervises", func(p *LogicalHistoryPorts) { p.Supervises = nil }},
			{"UnwrittenSegmentReadable", func(p *LogicalHistoryPorts) { p.UnwrittenSegmentReadable = nil }},
			{"DeviceLayer", func(p *LogicalHistoryPorts) { p.DeviceLayer = nil }},
			{"Epoch", func(p *LogicalHistoryPorts) { p.Epoch = nil }},
			{"PhysicalSameMachine", func(p *LogicalHistoryPorts) { p.PhysicalSameMachine = nil }},
			{"PhysicalAliases", func(p *LogicalHistoryPorts) { p.PhysicalAliases = nil }},
			{"PhysicalLogicalIndex", func(p *LogicalHistoryPorts) { p.PhysicalLogicalIndex = nil }},
			{"LogicalCall", func(p *LogicalHistoryPorts) { p.LogicalCall = nil }},
			{"LogicalCaller", func(p *LogicalHistoryPorts) { p.LogicalCaller = nil }},
			{"NodeRequest", func(p *LogicalHistoryPorts) { p.NodeRequest = nil }},
			{"NodeAnswer", func(p *LogicalHistoryPorts) { p.NodeAnswer = nil }},
			{"NodeEvent", func(p *LogicalHistoryPorts) { p.NodeEvent = nil }},
			{"Tool", func(p *LogicalHistoryPorts) { p.Tool = nil }},
			{"ModuleRuntime", func(p *LogicalHistoryPorts) { p.ModuleRuntime = nil }},
			{"Models", func(p *LogicalHistoryPorts) { p.Models = nil }},
			{"WakeSchedule", func(p *LogicalHistoryPorts) { p.WakeSchedule = nil }},
			{"ActiveSupervisor", func(p *LogicalHistoryPorts) { p.ActiveSupervisor = nil }},
			{"SupervisionRoleOf", func(p *LogicalHistoryPorts) { p.SupervisionRoleOf = nil }},
			{"SupervisionRuntimeRefusal", func(p *LogicalHistoryPorts) { p.SupervisionRuntimeRefusal = nil }},
			{"ElicitationReachable", func(p *LogicalHistoryPorts) { p.ElicitationReachable = nil }},
			{"PendingInteractions", func(p *LogicalHistoryPorts) { p.PendingInteractions = nil }},
			{"SettingsMachineID", func(p *LogicalHistoryPorts) { p.SettingsMachineID = nil }},
			{"SegmentsEnabled", func(p *LogicalHistoryPorts) { p.SegmentsEnabled = nil }},
			{"GuestOf", func(p *LogicalHistoryPorts) { p.GuestOf = nil }},
			{"Followed", func(p *LogicalHistoryPorts) { p.Followed = nil }},
			{"MachinePhysicallyOffline", func(p *LogicalHistoryPorts) { p.MachinePhysicallyOffline = nil }},
			{"ReadNotedSpaces", func(p *LogicalHistoryPorts) { p.ReadNotedSpaces = nil }},
			{"TrackStrictness", func(p *LogicalHistoryPorts) { p.TrackStrictness = nil }},
			{"DirectionClearFacts", func(p *LogicalHistoryPorts) { p.DirectionClearFacts = nil }},
			{"LogicalTargetCheck", func(p *LogicalHistoryPorts) { p.LogicalTargetCheck = nil }},
			{"UnlistedSessionMissing", func(p *LogicalHistoryPorts) { p.UnlistedSessionMissing = nil }},
			{"FleetInteraction", func(p *LogicalHistoryPorts) { p.FleetInteraction = nil }},
			{"FleetInteractionLive", func(p *LogicalHistoryPorts) { p.FleetInteractionLive = nil }},
			{"PersistentOwnerProposal", func(p *LogicalHistoryPorts) { p.PersistentOwnerProposal = nil }},
			{"ReservedCardError", func(p *LogicalHistoryPorts) { p.ReservedCardError = nil }},
			{"BusError", func(p *LogicalHistoryPorts) { p.BusError = nil }},
			{"ConversationInputHandoff", func(p *LogicalHistoryPorts) { p.ConversationInputHandoff = nil }},
			{"RelayReleaseUnstartedTurn", func(p *LogicalHistoryPorts) { p.RelayReleaseUnstartedTurn = nil }},
			{"QueuedFor", func(p *LogicalHistoryPorts) { p.QueuedFor = nil }},
			{"DrainIfIdle", func(p *LogicalHistoryPorts) { p.DrainIfIdle = nil }},
			{"DrainLogicalInput", func(p *LogicalHistoryPorts) { p.DrainLogicalInput = nil }},
			{"WakeRelaysFor", func(p *LogicalHistoryPorts) { p.WakeRelaysFor = nil }},
			{"AdoptLogicalSwitchSource", func(p *LogicalHistoryPorts) { p.AdoptLogicalSwitchSource = nil }},
			{"AdvanceLogicalSwitch", func(p *LogicalHistoryPorts) { p.AdvanceLogicalSwitch = nil }},
			{"AfterLogicalSwitchCancel", func(p *LogicalHistoryPorts) { p.AfterLogicalSwitchCancel = nil }},
			{"ExpireLogicalSwitch", func(p *LogicalHistoryPorts) { p.ExpireLogicalSwitch = nil }},
			{"LogicalSwitchTail", func(p *LogicalHistoryPorts) { p.LogicalSwitchTail = nil }},
			{"LogicalSwitchRejectedNotice", func(p *LogicalHistoryPorts) { p.LogicalSwitchRejectedNotice = nil }},
			{"HistoryWake", func(p *LogicalHistoryPorts) { p.HistoryWake = nil }},
			{"HistorySignal", func(p *LogicalHistoryPorts) { p.HistorySignal = nil }},
			{"PublishSoon", func(p *LogicalHistoryPorts) { p.PublishSoon = nil }},
			{"AppendFeedItem", func(p *LogicalHistoryPorts) { p.AppendFeedItem = nil }},
			{"SetSessions", func(p *LogicalHistoryPorts) { p.SetSessions = nil }},
			{"InOrder", func(p *LogicalHistoryPorts) { p.InOrder = nil }},
			{"ForgetSearchRefusals", func(p *LogicalHistoryPorts) { p.ForgetSearchRefusals = nil }},
			{"PhysicalCall", func(p *LogicalHistoryPorts) { p.PhysicalCall = nil }},
			{"Now", func(p *LogicalHistoryPorts) { p.Now = nil }},
		}, func(p LogicalHistoryPorts) { NewLogicalHistory(nonNilBase, nonNilRoutes, p) })
		// Verify SetSessionsFromNode is optional and falls back to SetSessions when omitted.
		noNodeSetter := full
		noNodeSetter.SetSessionsFromNode = nil
		if NewLogicalHistory(nonNilBase, nonNilRoutes, noNodeSetter) == nil {
			t.Fatal("NewLogicalHistory returned nil without optional SetSessionsFromNode")
		}
		h := logicalHistoryHost{Base: nonNilBase, Routes: nonNilRoutes, logicalHistoryPorts: noNodeSetter}
		h.SetSessionsFromNode("m-fallback", nil, logicalhistory.Projection{})
		if setMachine != "m-fallback" {
			t.Fatalf("SetSessionsFromNode fallback saw %q, want m-fallback", setMachine)
		}
	})

	t.Run("NewMachineHandoff", func(t *testing.T) {
		full := MachineHandoffPorts{
			Store:            func() platform.Store { return nil },
			Logf:             func(string, ...any) {},
			Device:           func(context.Context, string) (assistantwire.Device, bool) { return assistantwire.Device{}, false },
			DeviceList:       func(context.Context) []assistantwire.Device { return nil },
			SameMachine:      func(a, b string) bool { return a == b },
			Handle:           func(string, http.HandlerFunc) {},
			Wake:             func() chan struct{} { return make(chan struct{}, 1) },
			FeedItem:         func(context.Context, string) (*assistantwire.FeedItem, error) { return nil, nil },
			DecoratedSession: func(string, string) (proto.Session, bool) { return proto.Session{}, false },
			AppendFeedItem: func(context.Context, string, bool, string, string, string, any, time.Time) (assistantwire.FeedItem, bool, error) {
				return assistantwire.FeedItem{}, false, nil
			},
			BroadcastFeedItem: func(context.Context, string, assistantwire.FeedItem) {},
			EnsureTodosLoaded: func(context.Context) error { return nil },
			HandoffTodo:       func(string, string) (string, string, bool) { return "", "", false },
			HandoffByOp:       func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) { return nil, nil },
			ExecuteHandoff: func(context.Context, string, string, string, assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error) {
				return nil, "", nil
			},
			Main: func(context.Context) (string, error) { return "", nil },
		}
		assertRequiredPorts(t, full, []portDrop[MachineHandoffPorts]{
			{"Store", func(p *MachineHandoffPorts) { p.Store = nil }},
			{"Logf", func(p *MachineHandoffPorts) { p.Logf = nil }},
			{"Device", func(p *MachineHandoffPorts) { p.Device = nil }},
			{"DeviceList", func(p *MachineHandoffPorts) { p.DeviceList = nil }},
			{"SameMachine", func(p *MachineHandoffPorts) { p.SameMachine = nil }},
			{"Handle", func(p *MachineHandoffPorts) { p.Handle = nil }},
			{"Wake", func(p *MachineHandoffPorts) { p.Wake = nil }},
			{"FeedItem", func(p *MachineHandoffPorts) { p.FeedItem = nil }},
			{"DecoratedSession", func(p *MachineHandoffPorts) { p.DecoratedSession = nil }},
			{"AppendFeedItem", func(p *MachineHandoffPorts) { p.AppendFeedItem = nil }},
			{"BroadcastFeedItem", func(p *MachineHandoffPorts) { p.BroadcastFeedItem = nil }},
			{"EnsureTodosLoaded", func(p *MachineHandoffPorts) { p.EnsureTodosLoaded = nil }},
			{"HandoffTodo", func(p *MachineHandoffPorts) { p.HandoffTodo = nil }},
			{"HandoffByOp", func(p *MachineHandoffPorts) { p.HandoffByOp = nil }},
			{"ExecuteHandoff", func(p *MachineHandoffPorts) { p.ExecuteHandoff = nil }},
			{"Main", func(p *MachineHandoffPorts) { p.Main = nil }},
		}, func(p MachineHandoffPorts) { NewMachineHandoff(p) })
		if NewMachineHandoff(full) == nil {
			t.Fatal("NewMachineHandoff returned nil")
		}
	})

	t.Run("NewNotifyGate", func(t *testing.T) {
		quiet := &notifygate.Quiet{}
		full := NotifyGatePorts{
			AttentionNow:                 func(context.Context) assistantwire.Attention { return assistantwire.Attention{} },
			ConversationSpace:            func(context.Context, string) (string, bool) { return "", false },
			InboxOrigin:                  func(context.Context, string, string) (bool, bool) { return false, false },
			IsMain:                       func(context.Context, string) bool { return false },
			MainAndSupervisor:            func(context.Context) (string, string) { return "", "" },
			OwnerSubscribedExternalWatch: func(context.Context, string, string, time.Time) bool { return false },
			Quotes:                       func() *notifygate.Quotes { return &notifygate.Quotes{} },
			Schedule:                     func() *schedule.Component { return nil },
			TaskOrigin:                   func(string, string) string { return "" },
			Tracks:                       func(context.Context) []notifygate.Track { return nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewNotifyGate(nil, full, quiet, "sched", "asked", time.Minute) })
		assertMissingPortPanic(t, "Quiet", func() { NewNotifyGate(nonNilBase, full, nil, "sched", "asked", time.Minute) })
		assertRequiredPorts(t, full, []portDrop[NotifyGatePorts]{
			{"AttentionNow", func(p *NotifyGatePorts) { p.AttentionNow = nil }},
			{"ConversationSpace", func(p *NotifyGatePorts) { p.ConversationSpace = nil }},
			{"InboxOrigin", func(p *NotifyGatePorts) { p.InboxOrigin = nil }},
			{"IsMain", func(p *NotifyGatePorts) { p.IsMain = nil }},
			{"MainAndSupervisor", func(p *NotifyGatePorts) { p.MainAndSupervisor = nil }},
			{"OwnerSubscribedExternalWatch", func(p *NotifyGatePorts) { p.OwnerSubscribedExternalWatch = nil }},
			{"Quotes", func(p *NotifyGatePorts) { p.Quotes = nil }},
			{"Schedule", func(p *NotifyGatePorts) { p.Schedule = nil }},
			{"TaskOrigin", func(p *NotifyGatePorts) { p.TaskOrigin = nil }},
			{"Tracks", func(p *NotifyGatePorts) { p.Tracks = nil }},
		}, func(p NotifyGatePorts) { NewNotifyGate(nonNilBase, p, quiet, "sched", "asked", time.Minute) })
		if NewNotifyGate(nonNilBase, full, quiet, "sched", "asked", time.Minute) == nil {
			t.Fatal("NewNotifyGate returned nil")
		}
	})

	t.Run("NewOwnerStyle", func(t *testing.T) {
		full := OwnerStylePorts{
			ConversationVisibilityExcluded: func(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool, *assistantwire.InboxVisibilityConfig) bool {
				return false
			},
			InboxConfigFresh:          func(context.Context) (assistantwire.InboxConfig, error) { return assistantwire.InboxConfig{}, nil },
			Knowledge:                 func() *knowledge.Component { return nil },
			Models:                    func() *models.Component { return nil },
			RepositoryConfig:          func() string { return "" },
			VisibilityProviderAllowed: func(*assistantwire.InboxVisibilityConfig, string) bool { return true },
			ToneResolver: func(context.Context, assistantwire.TonePlace) assistantwire.ToneResolution {
				return assistantwire.ToneResolution{}
			},
		}
		assertMissingPortPanic(t, "Base", func() { NewOwnerStyle(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewOwnerStyle(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[OwnerStylePorts]{
			{"ConversationVisibilityExcluded", func(p *OwnerStylePorts) { p.ConversationVisibilityExcluded = nil }},
			{"InboxConfigFresh", func(p *OwnerStylePorts) { p.InboxConfigFresh = nil }},
			{"Knowledge", func(p *OwnerStylePorts) { p.Knowledge = nil }},
			{"Models", func(p *OwnerStylePorts) { p.Models = nil }},
			{"RepositoryConfig", func(p *OwnerStylePorts) { p.RepositoryConfig = nil }},
			{"VisibilityProviderAllowed", func(p *OwnerStylePorts) { p.VisibilityProviderAllowed = nil }},
		}, func(p OwnerStylePorts) { NewOwnerStyle(nonNilBase, nonNilRoutes, p) })
		noTone := full
		noTone.ToneResolver = nil
		if NewOwnerStyle(nonNilBase, nonNilRoutes, noTone) == nil {
			t.Fatal("NewOwnerStyle returned nil without optional ToneResolver")
		}
	})

	t.Run("NewFleetLive", func(t *testing.T) {
		full := FleetLivePorts{
			Computers:                 func() ports.Devices { return nil },
			Cutoffs:                   func() map[[2]string]time.Time { return nil },
			DecoratedInto:             func(string, []proto.Session, map[[2]string]time.Time) []proto.Session { return nil },
			FleetMachines:             func() []fleetlive.Machine { return nil },
			FleetOn:                   func() bool { return false },
			ForgetCountsTold:          func() {},
			HideAgentIntroducedUnread: func(context.Context) bool { return false },
			Hub:                       func() ports.Hub { return nil },
			MachineName:               func(id string) string { return id },
			MutedAs:                   func(string, string, string) bool { return false },
			PruneRemovedFoldMachines:  func() {},
			TellCounts:                func(assistantwire.CountsView) {},
			TellTrays:                 func([]fleetlive.Input, []fleetlive.Input, []proto.Interaction) {},
			TodoCounts:                func() opt.Option[assistantwire.TodoCounts] { return opt.None[assistantwire.TodoCounts]() },
			TurnStarts:                func() func(string) time.Time { return func(string) time.Time { return time.Time{} } },
			VisiblePendingCards:       func(map[[2]string]time.Time) ([]proto.Interaction, map[string]bool) { return nil, nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewFleetLive(nil, full) })
		assertRequiredPorts(t, full, []portDrop[FleetLivePorts]{
			{"Computers", func(p *FleetLivePorts) { p.Computers = nil }},
			{"Cutoffs", func(p *FleetLivePorts) { p.Cutoffs = nil }},
			{"DecoratedInto", func(p *FleetLivePorts) { p.DecoratedInto = nil }},
			{"FleetMachines", func(p *FleetLivePorts) { p.FleetMachines = nil }},
			{"FleetOn", func(p *FleetLivePorts) { p.FleetOn = nil }},
			{"ForgetCountsTold", func(p *FleetLivePorts) { p.ForgetCountsTold = nil }},
			{"HideAgentIntroducedUnread", func(p *FleetLivePorts) { p.HideAgentIntroducedUnread = nil }},
			{"Hub", func(p *FleetLivePorts) { p.Hub = nil }},
			{"MachineName", func(p *FleetLivePorts) { p.MachineName = nil }},
			{"MutedAs", func(p *FleetLivePorts) { p.MutedAs = nil }},
			{"PruneRemovedFoldMachines", func(p *FleetLivePorts) { p.PruneRemovedFoldMachines = nil }},
			{"TellCounts", func(p *FleetLivePorts) { p.TellCounts = nil }},
			{"TellTrays", func(p *FleetLivePorts) { p.TellTrays = nil }},
			{"TodoCounts", func(p *FleetLivePorts) { p.TodoCounts = nil }},
			{"TurnStarts", func(p *FleetLivePorts) { p.TurnStarts = nil }},
			{"VisiblePendingCards", func(p *FleetLivePorts) { p.VisiblePendingCards = nil }},
		}, func(p FleetLivePorts) { NewFleetLive(nonNilBase, p) })
		if NewFleetLive(nonNilBase, full) == nil {
			t.Fatal("NewFleetLive returned nil")
		}
	})

	t.Run("NewReadiness", func(t *testing.T) {
		full := ReadinessPorts{
			HistoryTimeout:          func() time.Duration { return time.Second },
			LatestTurnError:         func(proto.Session) (string, string) { return "", "" },
			MainChat:                func(context.Context) (string, string, bool) { return "", "", false },
			MainLauncherNow:         func(context.Context) string { return "" },
			MainSession:             func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			Models:                  func() *models.Component { return nil },
			NodeAnnounced:           func(string, string) bool { return false },
			PendingAssistantMachine: func(context.Context) (assistantwire.Device, bool) { return assistantwire.Device{}, false },
			SendModel:               func(context.Context, string, string, map[string]any, i18n.Lang) error { return nil },
			SessionTurnErrorCode:    func(proto.Session) string { return "" },
			TurnErrorCode:           func(string) string { return "" },
		}
		assertMissingPortPanic(t, "Base", func() { NewReadiness(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewReadiness(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[ReadinessPorts]{
			{"HistoryTimeout", func(p *ReadinessPorts) { p.HistoryTimeout = nil }},
			{"LatestTurnError", func(p *ReadinessPorts) { p.LatestTurnError = nil }},
			{"MainChat", func(p *ReadinessPorts) { p.MainChat = nil }},
			{"MainLauncherNow", func(p *ReadinessPorts) { p.MainLauncherNow = nil }},
			{"MainSession", func(p *ReadinessPorts) { p.MainSession = nil }},
			{"Models", func(p *ReadinessPorts) { p.Models = nil }},
			{"NodeAnnounced", func(p *ReadinessPorts) { p.NodeAnnounced = nil }},
			{"PendingAssistantMachine", func(p *ReadinessPorts) { p.PendingAssistantMachine = nil }},
			{"SendModel", func(p *ReadinessPorts) { p.SendModel = nil }},
			{"SessionTurnErrorCode", func(p *ReadinessPorts) { p.SessionTurnErrorCode = nil }},
			{"TurnErrorCode", func(p *ReadinessPorts) { p.TurnErrorCode = nil }},
		}, func(p ReadinessPorts) { NewReadiness(nonNilBase, nonNilRoutes, p) })
		if NewReadiness(nonNilBase, nonNilRoutes, full) == nil {
			t.Fatal("NewReadiness returned nil")
		}
	})

	t.Run("NewAgentNaming", func(t *testing.T) {
		full := AgentNamingPorts{
			ArchivedRow: func(context.Context, string, string) (proto.Session, bool, error) { return proto.Session{}, false, nil },
			Ask:         func(context.Context, proto.Interaction) (proto.Resolution, error) { return proto.Resolution{}, nil },
			FindAgent: func(context.Context, string, string) (assistantwire.Device, proto.Session, error) {
				return assistantwire.Device{}, proto.Session{}, nil
			},
			FleetMachine:     func(string) (string, func(proto.Session) bool, bool) { return "", nil, false },
			FleetOn:          func() bool { return false },
			InteractionPages: func() agentnaming.InteractionPager { return nil },
			IsMain:           func(context.Context, string) bool { return false },
			Models:           func() *models.Component { return nil },
			NamingPrefs:      func(context.Context) (agentnaming.Prefs, bool) { return agentnaming.Prefs{}, false },
			PublishSessions:  func(string) {},
			UseHerdrTabName:  func(context.Context) bool { return false },
			UserSpoke:        func(error) bool { return false },
		}
		assertMissingPortPanic(t, "Base", func() { NewAgentNaming(nil, nonNilRoutes, nonNilSessions, full) })
		assertMissingPortPanic(t, "Routes", func() { NewAgentNaming(nonNilBase, nil, nonNilSessions, full) })
		assertMissingPortPanic(t, "SessionLookup", func() { NewAgentNaming(nonNilBase, nonNilRoutes, nil, full) })
		assertRequiredPorts(t, full, []portDrop[AgentNamingPorts]{
			{"ArchivedRow", func(p *AgentNamingPorts) { p.ArchivedRow = nil }},
			{"Ask", func(p *AgentNamingPorts) { p.Ask = nil }},
			{"FindAgent", func(p *AgentNamingPorts) { p.FindAgent = nil }},
			{"FleetMachine", func(p *AgentNamingPorts) { p.FleetMachine = nil }},
			{"FleetOn", func(p *AgentNamingPorts) { p.FleetOn = nil }},
			{"InteractionPages", func(p *AgentNamingPorts) { p.InteractionPages = nil }},
			{"IsMain", func(p *AgentNamingPorts) { p.IsMain = nil }},
			{"Models", func(p *AgentNamingPorts) { p.Models = nil }},
			{"NamingPrefs", func(p *AgentNamingPorts) { p.NamingPrefs = nil }},
			{"PublishSessions", func(p *AgentNamingPorts) { p.PublishSessions = nil }},
			{"UseHerdrTabName", func(p *AgentNamingPorts) { p.UseHerdrTabName = nil }},
			{"UserSpoke", func(p *AgentNamingPorts) { p.UserSpoke = nil }},
		}, func(p AgentNamingPorts) { NewAgentNaming(nonNilBase, nonNilRoutes, nonNilSessions, p) })
		if NewAgentNaming(nonNilBase, nonNilRoutes, nonNilSessions, full) == nil {
			t.Fatal("NewAgentNaming returned nil")
		}
	})

	t.Run("NewSuggestNext", func(t *testing.T) {
		full := SuggestNextPorts{
			DeliveryCloseout:  func(s string) string { return s },
			FullItem:          func(context.Context, string, string, string) (proto.Item, error) { return proto.Item{}, nil },
			LastTurn:          func(items []proto.Item) []proto.Item { return items },
			Models:            func() *models.Component { return nil },
			NextSuggestionsOn: func(context.Context) bool { return false },
			PublishSessions:   func(string) {},
			SessionWatched:    func(string, string) bool { return false },
			TurnFailed:        func(proto.Session) bool { return false },
		}
		assertMissingPortPanic(t, "Base", func() { NewSuggestNext(nil, full) })
		assertRequiredPorts(t, full, []portDrop[SuggestNextPorts]{
			{"DeliveryCloseout", func(p *SuggestNextPorts) { p.DeliveryCloseout = nil }},
			{"FullItem", func(p *SuggestNextPorts) { p.FullItem = nil }},
			{"LastTurn", func(p *SuggestNextPorts) { p.LastTurn = nil }},
			{"Models", func(p *SuggestNextPorts) { p.Models = nil }},
			{"NextSuggestionsOn", func(p *SuggestNextPorts) { p.NextSuggestionsOn = nil }},
			{"PublishSessions", func(p *SuggestNextPorts) { p.PublishSessions = nil }},
			{"SessionWatched", func(p *SuggestNextPorts) { p.SessionWatched = nil }},
			{"TurnFailed", func(p *SuggestNextPorts) { p.TurnFailed = nil }},
		}, func(p SuggestNextPorts) { NewSuggestNext(nonNilBase, p) })
		if NewSuggestNext(nonNilBase, full) == nil {
			t.Fatal("NewSuggestNext returned nil")
		}
	})

	t.Run("NewRepoMirrors", func(t *testing.T) {
		full := RepoMirrorsPorts{
			ManagerIdentity: func() string { return "assistant" },
			MirrorSource: func(context.Context, string) (repositorywire.Identity, string, error) {
				return repositorywire.Identity{}, "", nil
			},
			WriteRepositoryError: func(http.ResponseWriter, error) {},
		}
		assertMissingPortPanic(t, "Base", func() { NewRepoMirrors(nil, full) })
		assertRequiredPorts(t, full, []portDrop[RepoMirrorsPorts]{
			{"ManagerIdentity", func(p *RepoMirrorsPorts) { p.ManagerIdentity = nil }},
			{"MirrorSource", func(p *RepoMirrorsPorts) { p.MirrorSource = nil }},
			{"WriteRepositoryError", func(p *RepoMirrorsPorts) { p.WriteRepositoryError = nil }},
		}, func(p RepoMirrorsPorts) { NewRepoMirrors(nonNilBase, p) })
		if NewRepoMirrors(nonNilBase, full) == nil {
			t.Fatal("NewRepoMirrors returned nil")
		}
		h := repoMirrorsHost{Base: nonNilBase, repoMirrorsPorts: full}
		if h.ManagerIdentity() != "assistant" {
			t.Fatalf("repoMirrorsHost.ManagerIdentity = %q, want assistant", h.ManagerIdentity())
		}
	})

	t.Run("NewAvailability", func(t *testing.T) {
		full := AvailabilityPorts{
			AssistantConversation: func(string, string) bool { return false },
			CloseRound:            func(string, string) (string, time.Time, bool) { return "", time.Time{}, false },
			ConversationMachine:   func(context.Context, string) string { return "m1" },
			IsBackground:          func(context.Context, string) bool { return false },
			IsLeader:              func(context.Context, string) bool { return false },
			IsMain:                func(context.Context, string) bool { return false },
			Models:                func() *models.Component { return nil },
			OpenRound:             func(string, string) (string, time.Time, bool) { return "", time.Time{}, false },
			OpenTasks:             func() int { return 0 },
			QueuedConversations:   func(context.Context, time.Time) []availability.QueuedNow { return nil },
			RenameRound:           func(string, string, string, string) bool { return false },
			StartRound:            func(string, string, string, time.Time) {},
			TaskAsks:              func(context.Context, time.Time) []availability.TaskAsk { return nil },
			WorkEvent:             func(string, string, string, map[string]any) {},
			WorkEvents:            func(context.Context, time.Time) ([]db.WorkEvent, bool, error) { return nil, true, nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewAvailability(nil, nonNilRoutes, nonNilSessions, full) })
		assertMissingPortPanic(t, "Routes", func() { NewAvailability(nonNilBase, nil, nonNilSessions, full) })
		assertMissingPortPanic(t, "SessionLookup", func() { NewAvailability(nonNilBase, nonNilRoutes, nil, full) })
		assertRequiredPorts(t, full, []portDrop[AvailabilityPorts]{
			{"AssistantConversation", func(p *AvailabilityPorts) { p.AssistantConversation = nil }},
			{"CloseRound", func(p *AvailabilityPorts) { p.CloseRound = nil }},
			{"ConversationMachine", func(p *AvailabilityPorts) { p.ConversationMachine = nil }},
			{"IsBackground", func(p *AvailabilityPorts) { p.IsBackground = nil }},
			{"IsLeader", func(p *AvailabilityPorts) { p.IsLeader = nil }},
			{"IsMain", func(p *AvailabilityPorts) { p.IsMain = nil }},
			{"Models", func(p *AvailabilityPorts) { p.Models = nil }},
			{"OpenRound", func(p *AvailabilityPorts) { p.OpenRound = nil }},
			{"OpenTasks", func(p *AvailabilityPorts) { p.OpenTasks = nil }},
			{"QueuedConversations", func(p *AvailabilityPorts) { p.QueuedConversations = nil }},
			{"RenameRound", func(p *AvailabilityPorts) { p.RenameRound = nil }},
			{"StartRound", func(p *AvailabilityPorts) { p.StartRound = nil }},
			{"TaskAsks", func(p *AvailabilityPorts) { p.TaskAsks = nil }},
			{"WorkEvent", func(p *AvailabilityPorts) { p.WorkEvent = nil }},
			{"WorkEvents", func(p *AvailabilityPorts) { p.WorkEvents = nil }},
		}, func(p AvailabilityPorts) { NewAvailability(nonNilBase, nonNilRoutes, nonNilSessions, p) })
		if NewAvailability(nonNilBase, nonNilRoutes, nonNilSessions, full) == nil {
			t.Fatal("NewAvailability returned nil")
		}
	})

	t.Run("NewNorthStar", func(t *testing.T) {
		full := NorthStarPorts{
			Build:           func() string { return "dev" },
			HistoryTimeout:  func() time.Duration { return time.Second },
			SessionTodo:     func(context.Context, string, string) (string, bool) { return "", false },
			StartEventWrite: func(func()) {},
			WorkEvent:       func(string, string, string, map[string]any) {},
			WorkEventNow:    func(context.Context, string, string, string, map[string]any) {},
		}
		assertMissingPortPanic(t, "Base", func() { NewNorthStar(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewNorthStar(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[NorthStarPorts]{
			{"Build", func(p *NorthStarPorts) { p.Build = nil }},
			{"HistoryTimeout", func(p *NorthStarPorts) { p.HistoryTimeout = nil }},
			{"SessionTodo", func(p *NorthStarPorts) { p.SessionTodo = nil }},
			{"StartEventWrite", func(p *NorthStarPorts) { p.StartEventWrite = nil }},
			{"WorkEvent", func(p *NorthStarPorts) { p.WorkEvent = nil }},
			{"WorkEventNow", func(p *NorthStarPorts) { p.WorkEventNow = nil }},
		}, func(p NorthStarPorts) { NewNorthStar(nonNilBase, nonNilRoutes, p) })
		if NewNorthStar(nonNilBase, nonNilRoutes, full) == nil {
			t.Fatal("NewNorthStar returned nil")
		}
	})

	t.Run("NewSkillImport", func(t *testing.T) {
		var mu sync.Mutex
		full := SkillImportPorts{
			Ask:                     func(context.Context, proto.Interaction) (proto.Resolution, error) { return proto.Resolution{}, nil },
			AssistantMachine:        func(context.Context) string { return "m1" },
			MissingAssistantMachine: func(context.Context) error { return nil },
			AssistantCwd:            func(assistantwire.Device) string { return "" },
			AssistantRel:            func() string { return "" },
			AssistantID:             func() string { return "assistant" },
			SettingsChange:          func() sync.Locker { return &mu },
		}
		assertMissingPortPanic(t, "Base", func() { NewSkillImport(nil, full) })
		assertRequiredPorts(t, full, []portDrop[SkillImportPorts]{
			{"Ask", func(p *SkillImportPorts) { p.Ask = nil }},
			{"AssistantMachine", func(p *SkillImportPorts) { p.AssistantMachine = nil }},
			{"MissingAssistantMachine", func(p *SkillImportPorts) { p.MissingAssistantMachine = nil }},
			{"AssistantCwd", func(p *SkillImportPorts) { p.AssistantCwd = nil }},
			{"AssistantRel", func(p *SkillImportPorts) { p.AssistantRel = nil }},
			{"AssistantID", func(p *SkillImportPorts) { p.AssistantID = nil }},
			{"SettingsChange", func(p *SkillImportPorts) { p.SettingsChange = nil }},
		}, func(p SkillImportPorts) { NewSkillImport(nonNilBase, p) })
		if NewSkillImport(nonNilBase, full) == nil {
			t.Fatal("NewSkillImport returned nil")
		}
	})

	t.Run("NewRulebooks", func(t *testing.T) {
		full := RulebooksPorts{
			NodeCall:          func(context.Context, string, string, any, any) error { return nil },
			Running:           func() bool { return true },
			StoreInstalled:    func() bool { return true },
			SavedRulebooks:    func(context.Context) []assistantwire.RulebookConfig { return nil },
			SavedFactbooks:    func(context.Context) []assistantwire.FactbookConfig { return nil },
			SaveRulebooks:     func(context.Context, []assistantwire.RulebookConfig) error { return nil },
			SaveFactbooks:     func(context.Context, []assistantwire.FactbookConfig) error { return nil },
			SettingsChanged:   func(context.Context) {},
			OwnMachine:        func(context.Context) string { return "m1" },
			MainConversation:  func(context.Context) string { return "main" },
			OwnerReader:       func(context.Context, string, string) bool { return false },
			IsLeader:          func(context.Context, string) bool { return false },
			DirectionProject:  func(context.Context, string) (string, bool) { return "", false },
			EntriesReadAccess: func(string) (bool, bool) { return false, false },
			EntriesChanged:    func(assistantwire.AssistantEntriesChanged) error { return nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewRulebooks(nil, full) })
		assertRequiredPorts(t, full, []portDrop[RulebooksPorts]{
			{"NodeCall", func(p *RulebooksPorts) { p.NodeCall = nil }},
			{"Running", func(p *RulebooksPorts) { p.Running = nil }},
			{"StoreInstalled", func(p *RulebooksPorts) { p.StoreInstalled = nil }},
			{"SavedRulebooks", func(p *RulebooksPorts) { p.SavedRulebooks = nil }},
			{"SavedFactbooks", func(p *RulebooksPorts) { p.SavedFactbooks = nil }},
			{"SaveRulebooks", func(p *RulebooksPorts) { p.SaveRulebooks = nil }},
			{"SaveFactbooks", func(p *RulebooksPorts) { p.SaveFactbooks = nil }},
			{"SettingsChanged", func(p *RulebooksPorts) { p.SettingsChanged = nil }},
			{"OwnMachine", func(p *RulebooksPorts) { p.OwnMachine = nil }},
			{"MainConversation", func(p *RulebooksPorts) { p.MainConversation = nil }},
			{"OwnerReader", func(p *RulebooksPorts) { p.OwnerReader = nil }},
			{"IsLeader", func(p *RulebooksPorts) { p.IsLeader = nil }},
			{"DirectionProject", func(p *RulebooksPorts) { p.DirectionProject = nil }},
			{"EntriesReadAccess", func(p *RulebooksPorts) { p.EntriesReadAccess = nil }},
			{"EntriesChanged", func(p *RulebooksPorts) { p.EntriesChanged = nil }},
		}, func(p RulebooksPorts) { NewRulebooks(nonNilBase, p) })
		if NewRulebooks(nonNilBase, full) == nil {
			t.Fatal("NewRulebooks returned nil")
		}
	})

	t.Run("NewTonecards", func(t *testing.T) {
		full := TonecardsPorts{
			Store:         func() tonecards.Sets { return nil },
			Now:           time.Now,
			Owner:         func(context.Context) string { return "owner" },
			AssistantName: func(context.Context) string { return "Persona" },
			Lang:          func(context.Context) assistantwire.ToneLang { return "en" },
			AskOwner:      func(context.Context, tonecards.Ask) (assistantwire.ToneApprovalID, error) { return "", nil },
			Proposal: func(context.Context, assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
				return assistantwire.ToneProposalStatus{}, nil
			},
			Changed:         func(context.Context, assistantwire.ToneRevision) {},
			InternalSources: func(context.Context) []string { return []string{"lark"} },
			OwnerDays:       func(context.Context, []string, string, assistantwire.ToneChatShape) *int { return nil },
		}
		assertRequiredPorts(t, full, []portDrop[TonecardsPorts]{
			{"Store", func(p *TonecardsPorts) { p.Store = nil }},
			{"Now", func(p *TonecardsPorts) { p.Now = nil }},
			{"Owner", func(p *TonecardsPorts) { p.Owner = nil }},
			{"AssistantName", func(p *TonecardsPorts) { p.AssistantName = nil }},
			{"Lang", func(p *TonecardsPorts) { p.Lang = nil }},
			{"AskOwner", func(p *TonecardsPorts) { p.AskOwner = nil }},
			{"Proposal", func(p *TonecardsPorts) { p.Proposal = nil }},
			{"Changed", func(p *TonecardsPorts) { p.Changed = nil }},
			{"InternalSources", func(p *TonecardsPorts) { p.InternalSources = nil }},
			{"OwnerDays", func(p *TonecardsPorts) { p.OwnerDays = nil }},
		}, func(p TonecardsPorts) { NewTonecards(p) })
		if NewTonecards(full) == nil {
			t.Fatal("NewTonecards returned nil")
		}
		h := tonecardsHost{tonecardsPorts: full}
		if got := h.InternalSources(t.Context()); len(got) != 1 || got[0] != "lark" {
			t.Fatalf("tonecardsHost.InternalSources = %v, want [lark]", got)
		}
	})

	t.Run("NewSecrets", func(t *testing.T) {
		approvals := &secrets.Approvals{}
		full := SecretsPorts{
			AskSecretForm:    func(context.Context, proto.Interaction) (proto.Resolution, error) { return proto.Resolution{}, nil },
			HandoffApprover:  func(string) (string, bool) { return "", false },
			OwnerCardMaxWait: func() time.Duration { return time.Minute },
			HandoffCardWait:  func() time.Duration { return time.Minute },
			RunCardWait:      func() time.Duration { return time.Minute },
			KnowsMachine:     func(string) bool { return true },
			MachineByName:    func(context.Context, string) (assistantwire.Device, bool) { return assistantwire.Device{}, false },
			MachineIDs:       func(context.Context) string { return "" },
			MachineName:      func(id string) string { return id },
			VerifySession: func(context.Context, string, string, bool) (proto.Session, bool, bool, error) {
				return proto.Session{}, false, false, nil
			},
			AssistantCaller: func(context.Context, string, string) bool { return false },
			IsGuestSession:  func(context.Context, string, string) (bool, error) { return false, nil },
			Refs:            func() models.LauncherSecrets { return nil },
		}
		assertMissingPortPanic(t, "Base", func() { NewSecrets(nil, approvals, full) })
		assertMissingPortPanic(t, "Approvals", func() { NewSecrets(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[SecretsPorts]{
			{"AskSecretForm", func(p *SecretsPorts) { p.AskSecretForm = nil }},
			{"HandoffApprover", func(p *SecretsPorts) { p.HandoffApprover = nil }},
			{"OwnerCardMaxWait", func(p *SecretsPorts) { p.OwnerCardMaxWait = nil }},
			{"HandoffCardWait", func(p *SecretsPorts) { p.HandoffCardWait = nil }},
			{"RunCardWait", func(p *SecretsPorts) { p.RunCardWait = nil }},
			{"KnowsMachine", func(p *SecretsPorts) { p.KnowsMachine = nil }},
			{"MachineByName", func(p *SecretsPorts) { p.MachineByName = nil }},
			{"MachineIDs", func(p *SecretsPorts) { p.MachineIDs = nil }},
			{"MachineName", func(p *SecretsPorts) { p.MachineName = nil }},
			{"VerifySession", func(p *SecretsPorts) { p.VerifySession = nil }},
			{"AssistantCaller", func(p *SecretsPorts) { p.AssistantCaller = nil }},
			{"IsGuestSession", func(p *SecretsPorts) { p.IsGuestSession = nil }},
			{"Refs", func(p *SecretsPorts) { p.Refs = nil }},
		}, func(p SecretsPorts) { NewSecrets(nonNilBase, approvals, p) })
		if NewSecrets(nonNilBase, approvals, full) == nil {
			t.Fatal("NewSecrets returned nil")
		}
	})

	t.Run("NewTopics", func(t *testing.T) {
		full := TopicsPorts{
			ConversationLink:         func(string, string) string { return "" },
			AutoOn:                   func(context.Context) bool { return false },
			ContextOn:                func(context.Context) bool { return false },
			ConversationEvent:        func(context.Context, string, any) {},
			HistoryEligible:          func(context.Context, string, string) bool { return false },
			HistorySession:           func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
			IsBackgroundSession:      func(context.Context, string) bool { return false },
			IsGuest:                  func(context.Context, string, string) bool { return false },
			KnowledgeModel:           func() topics.JSONModel { return nil },
			LogicalChanged:           func() {},
			LogicalConversationSpace: func(context.Context, *db.LogicalConversation) (string, bool) { return "", false },
			LogicalFullItem: func(context.Context, *db.LogicalConversation, string, durablehistory.Params) (json.RawMessage, error) {
				return nil, nil
			},
			LogicalHistoryPage: func(context.Context, topics.LogicalStore, *db.LogicalConversation, durablehistory.Params) (durablehistory.Page, error) {
				return durablehistory.Page{}, nil
			},
			NoteSpace:                  func(context.Context, string, string, proto.Session, bool) bool { return false },
			Persistent:                 func(context.Context, string, string) bool { return false },
			PhysicalAliases:            func(m string) []string { return []string{m} },
			PhysicalHistoryCall:        func(context.Context, string, string, any, any) error { return nil },
			PhysicalSameMachine:        func(a, b string) bool { return a == b },
			RecoverySpace:              func(context.Context, assistantwire.ContextParams) (string, bool) { return "", false },
			RequestMachine:             func(context.Context, string) string { return "m1" },
			SourceExecutionIdentity:    func(context.Context, string, proto.Session, bool) (string, string) { return "", "" },
			SpaceConversationOnMachine: func(context.Context, string, string, *string) (proto.Session, error) { return proto.Session{}, nil },
			TodoJourney: func(context.Context, string) (topicprogress.JourneyInput, error) {
				return topicprogress.JourneyInput{}, nil
			},
			TodoOpen: func(context.Context, string) bool { return false },
			TodoViews: func(context.Context, []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
				return nil
			},
			WithRequestDeviceMemo: func(ctx context.Context) context.Context { return ctx },
		}
		assertMissingPortPanic(t, "Base", func() { NewTopics(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewTopics(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[TopicsPorts]{
			{"ConversationLink", func(p *TopicsPorts) { p.ConversationLink = nil }},
			{"AutoOn", func(p *TopicsPorts) { p.AutoOn = nil }},
			{"ContextOn", func(p *TopicsPorts) { p.ContextOn = nil }},
			{"ConversationEvent", func(p *TopicsPorts) { p.ConversationEvent = nil }},
			{"HistoryEligible", func(p *TopicsPorts) { p.HistoryEligible = nil }},
			{"HistorySession", func(p *TopicsPorts) { p.HistorySession = nil }},
			{"IsBackgroundSession", func(p *TopicsPorts) { p.IsBackgroundSession = nil }},
			{"IsGuest", func(p *TopicsPorts) { p.IsGuest = nil }},
			{"KnowledgeModel", func(p *TopicsPorts) { p.KnowledgeModel = nil }},
			{"LogicalChanged", func(p *TopicsPorts) { p.LogicalChanged = nil }},
			{"LogicalConversationSpace", func(p *TopicsPorts) { p.LogicalConversationSpace = nil }},
			{"LogicalFullItem", func(p *TopicsPorts) { p.LogicalFullItem = nil }},
			{"LogicalHistoryPage", func(p *TopicsPorts) { p.LogicalHistoryPage = nil }},
			{"NoteSpace", func(p *TopicsPorts) { p.NoteSpace = nil }},
			{"Persistent", func(p *TopicsPorts) { p.Persistent = nil }},
			{"PhysicalAliases", func(p *TopicsPorts) { p.PhysicalAliases = nil }},
			{"PhysicalHistoryCall", func(p *TopicsPorts) { p.PhysicalHistoryCall = nil }},
			{"PhysicalSameMachine", func(p *TopicsPorts) { p.PhysicalSameMachine = nil }},
			{"RecoverySpace", func(p *TopicsPorts) { p.RecoverySpace = nil }},
			{"RequestMachine", func(p *TopicsPorts) { p.RequestMachine = nil }},
			{"SourceExecutionIdentity", func(p *TopicsPorts) { p.SourceExecutionIdentity = nil }},
			{"SpaceConversationOnMachine", func(p *TopicsPorts) { p.SpaceConversationOnMachine = nil }},
			{"TodoJourney", func(p *TopicsPorts) { p.TodoJourney = nil }},
			{"TodoOpen", func(p *TopicsPorts) { p.TodoOpen = nil }},
			{"TodoViews", func(p *TopicsPorts) { p.TodoViews = nil }},
			{"WithRequestDeviceMemo", func(p *TopicsPorts) { p.WithRequestDeviceMemo = nil }},
		}, func(p TopicsPorts) { NewTopics(nonNilBase, nonNilRoutes, p) })
		if NewTopics(nonNilBase, nonNilRoutes, full) == nil {
			t.Fatal("NewTopics returned nil")
		}
	})

	t.Run("NewUrgentCall", func(t *testing.T) {
		full := UrgentCallPorts{
			ChannelsCopied:   func(string, string, string, string) {},
			ChannelsPushed:   func(string, string, string, string) {},
			ExitRedacts:      func(context.Context, string, string, string) bool { return false },
			JustMeNow:        func(string, string) bool { return false },
			MainConversation: func(context.Context) (string, string) { return "", "" },
			NorthStarNoted:   func() {},
			PendingIx:        func(string) (proto.Interaction, bool) { return proto.Interaction{}, false },
			Presence: func(context.Context, time.Time, string) assistantwire.UrgentCallPresence {
				return assistantwire.UrgentCallPresence{}
			},
			PushResult: func(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
				return assistantwire.NotifyResult{}, nil
			},
			RecordNotify:   func(context.Context, string, string, string) {},
			RedactedNotice: func(context.Context, i18n.Lang, string) (string, string) { return "", "" },
			ReviewCallLive: func(context.Context, db.UrgentCall, string, wireids.DeviceID, time.Time) {},
			Ringer:         func() urgentcall.CallRinger { return nil },
			SelfSpace:      func(context.Context, string) (string, bool) { return "", false },
			ToolsChanged:   func() {},
			TrackRedacts:   func(context.Context, string) bool { return false },
			WorkEvent:      func(string, string, string, map[string]any) {},
		}
		assertMissingPortPanic(t, "Base", func() { NewUrgentCall(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewUrgentCall(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[UrgentCallPorts]{
			{"ChannelsCopied", func(p *UrgentCallPorts) { p.ChannelsCopied = nil }},
			{"ChannelsPushed", func(p *UrgentCallPorts) { p.ChannelsPushed = nil }},
			{"ExitRedacts", func(p *UrgentCallPorts) { p.ExitRedacts = nil }},
			{"JustMeNow", func(p *UrgentCallPorts) { p.JustMeNow = nil }},
			{"MainConversation", func(p *UrgentCallPorts) { p.MainConversation = nil }},
			{"NorthStarNoted", func(p *UrgentCallPorts) { p.NorthStarNoted = nil }},
			{"PendingIx", func(p *UrgentCallPorts) { p.PendingIx = nil }},
			{"Presence", func(p *UrgentCallPorts) { p.Presence = nil }},
			{"PushResult", func(p *UrgentCallPorts) { p.PushResult = nil }},
			{"RecordNotify", func(p *UrgentCallPorts) { p.RecordNotify = nil }},
			{"RedactedNotice", func(p *UrgentCallPorts) { p.RedactedNotice = nil }},
			{"ReviewCallLive", func(p *UrgentCallPorts) { p.ReviewCallLive = nil }},
			{"Ringer", func(p *UrgentCallPorts) { p.Ringer = nil }},
			{"SelfSpace", func(p *UrgentCallPorts) { p.SelfSpace = nil }},
			{"ToolsChanged", func(p *UrgentCallPorts) { p.ToolsChanged = nil }},
			{"TrackRedacts", func(p *UrgentCallPorts) { p.TrackRedacts = nil }},
			{"WorkEvent", func(p *UrgentCallPorts) { p.WorkEvent = nil }},
		}, func(p UrgentCallPorts) { NewUrgentCall(nonNilBase, nonNilRoutes, p) })
		if NewUrgentCall(nonNilBase, nonNilRoutes, full) == nil {
			t.Fatal("NewUrgentCall returned nil")
		}
	})

	t.Run("NewInboxTranslate", func(t *testing.T) {
		full := InboxTranslatePorts{
			MailBody: func(context.Context, assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error) {
				return assistantwire.InboxMailMessage{}, nil
			},
			MailGeneration: func(string) uint32 { return 1 },
			ModelJSON:      func(context.Context, string, string, string, int, any) error { return nil },
			Models:         func() *models.Component { return nil },
			StoredMailTranslation: func(context.Context, assistantwire.InboxMailRef, string, string) (inboxtranslate.MailTranslation, bool) {
				return inboxtranslate.MailTranslation{}, false
			},
		}
		assertMissingPortPanic(t, "Base", func() { NewInboxTranslate(nil, nonNilRoutes, full) })
		assertMissingPortPanic(t, "Routes", func() { NewInboxTranslate(nonNilBase, nil, full) })
		assertRequiredPorts(t, full, []portDrop[InboxTranslatePorts]{
			{"MailBody", func(p *InboxTranslatePorts) { p.MailBody = nil }},
			{"MailGeneration", func(p *InboxTranslatePorts) { p.MailGeneration = nil }},
			{"ModelJSON", func(p *InboxTranslatePorts) { p.ModelJSON = nil }},
			{"Models", func(p *InboxTranslatePorts) { p.Models = nil }},
			{"StoredMailTranslation", func(p *InboxTranslatePorts) { p.StoredMailTranslation = nil }},
		}, func(p InboxTranslatePorts) { NewInboxTranslate(nonNilBase, nonNilRoutes, p) })
		if NewInboxTranslate(nonNilBase, nonNilRoutes, full) == nil {
			t.Fatal("NewInboxTranslate returned nil")
		}
	})
}
