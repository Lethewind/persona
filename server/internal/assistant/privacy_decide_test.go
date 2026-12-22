package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// G1: In an ordinary registered space, tagging timeout uses only the space's default categories (no card, no
// OwnerProposal). Handing text to one's own custody descendant stays inside the boundary even when tagged sensitive,
// while the health space (whose default category is health) still confirms every hand-off including to its own child.
func TestPrivacyDecideSpaceTimeoutAndCustodyBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s, f, store := infoUseService(t)
	s.noInfoTag = false
	f.setHello(func(h *Hello) { h.Assistant.MachineID, h.Assistant.Machines = "qa-machine", []string{"qa-machine"} })
	setSettings(t, s, func(v *Settings) { v.MachineID, v.MainMachineID, v.Main = "qa-machine", "qa-machine", "qa-main" })
	s.trackReg.mu.Lock()
	store.trackRegistryStore.rows = append(store.trackRegistryStore.rows, platformtest.RelayTracks()...)
	s.trackReg.mu.Unlock()
	s.tracksChanged()
	platformtest.SetupRelaySessions(f.setSessions, s.recordSubagentLink)

	// A tagging timeout in an ordinary space uses the general default.
	f.mu.Lock()
	f.infoTagFails = true
	f.mu.Unlock()
	checks := platformtest.OutboundChecks{
		Confirm:  s.confirmOutboundTo,
		Mutate:   s.confirmCrossSpaceMutation,
		Send:     s.toolConversationSend,
		Action:   s.Action,
		Pending:  s.pendingQuestions,
		TagCalls: f.infoTagCalls,
		Await:    func() (proto.Interaction, bool) { return awaitCard(s) },
		Kept:     func(to, from, text string) bool { return hasRelayFrom(s, to, from, text) },
		Main:     func(t *testing.T, id string) { setSettings(t, s, func(v *Settings) { v.Main = id }) },
	}
	checks.CheckTagTimeout(t, ctx)

	// 2. Tagged sensitive text handed to own custody descendant -> inside boundary, no card.
	f.mu.Lock()
	f.infoTagFails = false
	f.infoTag = `{"categories":["legal_id"]}`
	f.mu.Unlock()
	checks.CheckDescendant(t, ctx)
	checks.CheckLocalTask(t, ctx, s.confirmOutbound, store.AddInfoCategories)
	for slug, want := range map[string]TrackPolicy{"confirm": {ConfirmOutbound: true}, "redact": {Redact: true}, "restricted": {DenyMainRead: true}} {
		if got := s.trackPolicy(ctx, slug); got != want {
			t.Fatalf("track %s has unexpected policy %+v", slug, got)
		}
	}
	platformtest.RegisterRelayReaders(t, ctx, s.guestSet, s.originSet, OriginExtension)
	s.noteConversationSpaces(ctx, platformtest.RelayNotes())
	checks.CheckHandoffs(t, ctx)
	checks.CheckRelays(t, ctx)
	checks.CheckOutwardContext(t, withOutwardReader(ctx))
	stale := callerSpaceSnapshot{machine: "qa-machine", session: "qa-health-1", known: true, row: proto.Session{Space: "qa-plain"}}
	checks.CheckStaleSource(t, context.WithValue(ctx, callerSpaceSnapshotKey{}, stale))
	checks.CheckPrivate(t, ctx, needsRecordingModule, s.justMeSent, s.justMeStarted, s.justMeNow)
	checks.CheckTaskRelays(t, ctx, func(machine, sid, space, origin string) bool {
		link := TodoSpace{MachineID: machine, Space: space}
		putTodo(s, Todo{ID: sid, Origin: origin, Spaces: []TodoSpace{link}, Agents: []TodoAgent{{MachineID: machine, SessionID: sid}}})
		task, open := s.openTodoOfAgent(machine, sid)
		return open && task.ID == sid && len(task.Spaces) == 1 && task.Spaces[0] == link
	})
	logical := struct {
		*infoCategoryMemStore
		ports.LogicalConversationStore
	}{store, &memLogicalStore{Store: store, convs: platformtest.RelayLogicalIndex()}}
	s.setStore(func() Store { return &logical })
	checks.CheckSegment(t, ctx, s.logicalSessionRoot)
	broken := struct {
		*infoCategoryMemStore
		todoStore
	}{store, newFailTodoLoadStore()}
	s.setStore(func() Store { return &broken })
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	checks.CheckUnavailableTodos(t, ctx, s.ensureTodosLoaded)
}

// G5: A space's task_plan does not revert to waiting for Start on tagging timeout, and supervisor auto-start checks
// whether the dispatching conversation holds a supervision role whose capability ceiling covers the plan (preserving
// user-configured Start gates).
func TestSpaceTaskPlanTimeoutAndCapabilityCeilingAutoStart(t *testing.T) {
	ctx := context.Background()
	st := &planStartInfoStore{
		profileTaskStore: &profileTaskStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}},
		tracks:           []db.Track{{Slug: "qa-plain", Kind: trackKindSpace, Template: trackTemplateSpace}},
		info:             &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}},
	}
	s, f := newQuietServiceOn(t, st)
	f.infoTagModel, f.infoTagFails = true, true
	s.noInfoTag = false
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main = "server", "conv1"
	})
	f.mu.Lock()
	f.known["space-member"], f.known["space-lead"] = true, true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "space-member", MachineID: "server", Assistant: true, Space: "qa-plain", Status: proto.StatusIdle},
		proto.Session{SessionID: "space-lead", MachineID: "server", Assistant: true, Space: "qa-plain", PermissionMode: "acceptEdits", Status: proto.StatusIdle},
	)
	f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Proceed"})
	spaceSupervised(s, "qa-plain", "space-lead")
	task := PlanTask{UserRequested: true}
	s.applyTaskDispatchDefaults(ctx, "space-lead", "space-lead", &task, nil)
	if task.Audience != db.AudienceAutonomous || task.DirectionID != "" {
		t.Fatal(task.Audience, task.DirectionID)
	}
	msg := relayMsg{Tool: superviseTool, Signals: encodeDigestSignals([]superviseSignal{{Kind: sigNeedsYou}})}
	if space, _, _ := s.contextSpace(ctx, ContextParams{SessionID: "space-lead"}, false); space != "qa-plain" || !s.supervisionRoleOf(ctx, "space-lead").IsLeader() || s.liveSideSupervisor(ctx, "space-lead") || !s.shouldHoldSupervisionPushes(ctx, "space-lead", msg) || s.shouldHoldSupervisionPushes(ctx, "space-member", msg) {
		t.Fatal("USM-02: space, role or push policy")
	}

	// 1. Read-only task_plan from an ordinary space conversation auto-starts even when tagging fails/times out.
	roArgs := planArgsWithOverrides(t, map[string]any{
		"title": "Read space notes", "cwd": "/code/space-ro", "readonly": true, "permission": "plan",
	})
	res, err := s.taskPlanFrom(ctx, "server", "space-member", roArgs, nil)
	if err != nil {
		t.Fatalf("readonly space task_plan: %v", err)
	}
	if !strings.Contains(res, "without asking") {
		t.Fatalf("readonly space task_plan reverted to Start card on tagging timeout: %s", res)
	}
	// 2. Space lead with acceptEdits (workspace) ceiling auto-starts a workspace writable plan.
	workspaceArgs := planArgsWithOverrides(t, map[string]any{"title": "Edit space report", "cwd": "/code/space-ws", "permission": "default"})
	res, err = s.taskPlanFrom(ctx, "server", "space-lead", workspaceArgs, nil)
	if err != nil {
		t.Fatalf("space lead workspace task_plan: %v", err)
	}
	if !strings.Contains(res, "without asking") {
		t.Fatalf("space lead within capability ceiling did not auto-start: %s", res)
	}
	ownerArgs := planArgsWithOverrides(t, map[string]any{
		"title": "Pay for a space service", "cwd": "/code/space-pay", "permission": "default", "owner_step": "money",
	})
	res, err = s.taskPlanFrom(ctx, "server", "space-lead", ownerArgs, nil)
	if err != nil || strings.Contains(res, "without asking") || !strings.Contains(res, "needs the user's Start") {
		t.Fatalf("space supervisor owner_step bypassed Start: %s %v", res, err)
	}
	bypassArgs := planArgsWithOverrides(t, map[string]any{
		"title": "Deploy service", "cwd": "/code/space-bypass", "readonly": false, "permission": "bypassPermissions",
	})
	promptingCtx := devicewire.WithSourcePermission(ctx, testSourcePermission("space-lead", "task_plan", bypassArgs, "prompting"))
	res, err = s.taskPlanFrom(promptingCtx, "server", "space-lead", bypassArgs, nil)
	if err != nil {
		t.Fatalf("space lead over-ceiling task_plan: %v", err)
	}
	if strings.Contains(res, "without asking") || !strings.Contains(res, "needs the user's Start") {
		t.Fatalf("over-ceiling plan auto-started instead of waiting for Start: %s", res)
	}
	// 4. An ordinary space conversation and a registered guest, even the named supervisor, do not gain lead authority.
	for _, guest := range []bool{false, true} {
		session := "space-member"
		if guest {
			session = "space-lead"
			if err := s.guestSet(ctx, "server", session, []string{"kb_read"}); err != nil {
				t.Fatal(err)
			}
		}
		args := planArgsWithOverrides(t, map[string]any{
			"title": "Write a separate space report", "cwd": "/code/space-boundary", "readonly": false, "permission": "default",
		})
		res, err = s.taskPlanFrom(ctx, "server", session, args, nil)
		if err != nil {
			continue // a guest may be refused before planning; it must never auto-start
		}
		if strings.Contains(res, "without asking") || !strings.Contains(res, "needs the user's Start") {
			t.Fatalf("guest=%v session %s gained supervisor start authority: %s", guest, session, res)
		}
	}
}
