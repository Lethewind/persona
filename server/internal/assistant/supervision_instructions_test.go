//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

func TestGoldenSupervisionInstructions(t *testing.T) {
	golden(t, "supervision_instructions", prompts.RenderSupervisionInstructions())
}

func TestSupervisionPolicyUsesTaskKernelWithSavedOptOut(t *testing.T) {
	const kernelRule = "Use bare `task_review(verdict=\"accepted\")` after absorbing `audience: autonomous` research or review findings, or independently verifying merged engineering PRs (including Web/UI). " +
		"Use `needs_user` for owner decisions. Use `user_check: true` only for results the owner must read or confirm (`audience: human` reports, design evaluations, requested personal review) or active-work close confirmation."
	role := supervisionrole.RoleMain()
	legacyProfile := Settings{TasksKernel: labsPreference{state: labsOff}}
	if got := legacyProfile.supervisionPolicyFor(role); !strings.Contains(got, kernelRule) || supervisionPolicy(role) != got {
		t.Error("the Task Kernel user_check rule must apply to a saved opt-out")
	}
}

func TestSupervisionInstructionsDispatchIsolation(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	ctx := context.Background()
	yes, no := true, false
	setSettings(t, s, func(v *Settings) {
		v.MainSupervisesOwnTasks = &no
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	f.setSessions("server",
		proto.Session{SessionID: "conv1", Assistant: true},
		proto.Session{SessionID: "lead1", Assistant: true},
		proto.Session{SessionID: "background", Assistant: true},
		proto.Session{SessionID: "side", Assistant: true},
		proto.Session{SessionID: "ordinary", Assistant: true},
		proto.Session{SessionID: "worker"},
		proto.Session{SessionID: "health", Assistant: true, Space: SpaceHealth})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	for _, tc := range []struct {
		machine, id string
		role        supervisionrole.Role
	}{
		{machine: "server", id: "conv1", role: supervisionrole.RoleMain()}, {machine: "server", id: "lead1", role: supervisionrole.RoleLeader()},
		{machine: "server", id: "background", role: supervisionrole.RoleBackground()}, {machine: "server", id: "side", role: supervisionrole.RoleSide()},
		{machine: "server", id: "ordinary"}, {machine: "server", id: "worker"},
		{machine: "server", id: "health"}, {machine: "server", id: "gone"},
		{machine: "box", id: "lead1"}, {machine: "box", id: "background"},
		{machine: "box", id: "side"}, {machine: "box", id: "conv1"},
	} {
		t.Run(tc.machine+"/"+tc.id, func(t *testing.T) {
			want := ""
			var noRole supervisionrole.Role // the rows above with no role get no policy
			if tc.role != noRole {
				want = mustSupervisionRole(t, tc.role)
			}
			for _, method := range []string{DeviceAssistantSend, DeviceSessionSend} {
				p := map[string]any{"session_id": tc.id, "text": "New task facts", "supervision_instructions": "caller policy"}
				requireSupervisionOK(t, s.call(ctx, tc.machine, method, p, nil))
				f.mu.Lock()
				sends := f.sends
				if method == DeviceSessionSend {
					sends = f.agentSent
				}
				got := sends[len(sends)-1]["supervision_instructions"]
				f.mu.Unlock()
				if got != want {
					t.Fatalf("%s policy: got %d bytes, want %d", method, len(got.(string)), len(want))
				}
				failSupervisionIf(t, tc.id == "conv1" && tc.machine == "server" && p["is_main"] != true, "%s lost the main conversation's execution identity", method)
			}
			resolved, err := s.SendParams(ctx, SendParams{MachineID: tc.machine, SessionID: tc.id, Params: map[string]any{"supervision_instructions": "untrusted"}})
			requireSupervisionOK(t, err)
			failSupervisionIf(t, resolved["supervision_instructions"] != want, "app/node model resolution disagrees with manager dispatch")
		})
	}
	policy := mustSupervisionRole(t, supervisionrole.RoleMain())
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	failSupervisionIf(t, mustSupervisionInstructions(t, s, ctx, "server", "conv1") != policy, "self-supervising main lacks policy")
	failSupervisionIf(t, mustSupervisionInstructions(t, s, ctx, "box", "conv1") != "", "main identity leaked to another machine")
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "lead1"
	s.todos.mu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Leaders = nil })
	if got := dispatchedPolicy(t, s, "lead1"); got != mustSupervisionRole(t, supervisionrole.RoleSide()) {
		t.Fatal("former leader with remaining tasks did not become a side supervisor")
	}
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	failSupervisionIf(t, mustSupervisionInstructions(t, s, ctx, "server", "lead1") != "", "former direction without tasks retained policy")
	now := time.Now()
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].DoneAt = &now
	s.todos.mu.Unlock()
	failSupervisionIf(t, mustSupervisionInstructions(t, s, ctx, "server", "side") != "", "side chat retained policy after its last task closed")
}

func TestSupervisionRoleKeyIsJSONSafeAndUnambiguous(t *testing.T) {
	if key := supervisionRoleKey("server", "conv1"); strings.ContainsRune(key, '\x00') {
		t.Fatalf("PostgreSQL jsonb rejects this object key: %q", key)
	}
	failSupervisionIf(t, supervisionRoleKey("a", "bc") == supervisionRoleKey("ab", "c"), "machine and conversation ids have an ambiguous concatenation")
}

func TestSupervisionRoleRefusedIdleSendRestoresLegacyBaseline(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	compact := mustSupervisionRole(t, supervisionrole.RoleMain())
	if got := ownerMessage(t, s, "conv1", "stale-idle"); got != compact {
		t.Fatal("the idle send did not propose its compact role")
	}
	// The session row was stale: the node was still running the legacy full policy and refused the fingerprint change.
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking})
	hubSentID(s, "conv1", "stale-idle", assistantwire.ConversationFailed)
	if got := ownerPolicy(t, s, "conv1"); got != prompts.RenderSupervisionInstructions() {
		t.Fatal("a refused compact baseline survived into the next working send")
	}
}

func TestSupervisionRoleUpgradeWaitsForAnIdlePolicyChange(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "side"
	s.todos.mu.Unlock()
	roles := map[string]supervisionrole.Role{
		"conv1": supervisionrole.RoleMain(), "lead1": supervisionrole.RoleLeader(),
		"background": supervisionrole.RoleBackground(), "side": supervisionrole.RoleSide(),
	}
	setStatus := func(status string) {
		sessions := make([]proto.Session, 0, len(roles))
		for id := range roles {
			sessions = append(sessions, proto.Session{SessionID: id, Assistant: true, Status: status})
		}
		f.setSessions("server", sessions...)
	}
	full := prompts.RenderSupervisionInstructions()
	setStatus(proto.StatusWorking)
	for id := range roles {
		if got := ownerPolicy(t, s, id); got != full {
			t.Fatalf("%s: an upgraded working legacy process received a changed policy", id)
		}
	}
	setStatus(proto.StatusIdle)
	for id, role := range roles {
		if got := dispatchedPolicy(t, s, id); got != mustSupervisionRole(t, role) {
			t.Fatalf("%s: the idle send did not select its role policy", id)
		}
	}
	setStatus(proto.StatusWorking)
	for id, role := range roles {
		if got := ownerPolicy(t, s, id); got != mustSupervisionRole(t, role) {
			t.Fatalf("%s: the recorded role was not retained while working", id)
		}
	}
}

func TestSupervisionInstructionsFirstStartAndWarm(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	yes := true
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	policy := mustSupervisionRole(t, supervisionrole.RoleMain())
	for _, tc := range []struct {
		name, purpose string
		main, want    bool
	}{
		{"main", "", true, true},
		{"side", "", false, false},
		{"purpose alone is not authority", models.PurposeSupervise, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.startOn(ctx, "server", StartParams{Text: "Hello", Purpose: tc.purpose}, tc.main); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			got := f.sends[len(f.sends)-1]["supervision_instructions"]
			f.mu.Unlock()
			failSupervisionIf(t, (got == policy) != tc.want || !tc.want && got != "", "first start has the wrong policy")
		})
	}
	// This existing main conversation has not accepted a compact baseline. A policy-only lookup therefore retains the
	// complete legacy policy; the legacy preference still must not demote it to no supervision at all.
	legacy := prompts.RenderSupervisionInstructions()
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = nil })
	if got := mustSupervisionInstructions(t, s, ctx, "server", s.settings(ctx).Main); got != legacy {
		t.Fatal("existing main lost its fail-closed legacy policy with the legacy preference unset")
	}
	no := false
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &no })
	if got := mustSupervisionInstructions(t, s, ctx, "server", s.settings(ctx).Main); got != legacy {
		t.Fatal("existing main lost its fail-closed legacy policy with the legacy preference off")
	}
	s.noBackground = false
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	if got := mustSupervisionInstructions(t, s, ctx, "server", "bg1"); got != legacy {
		t.Fatal("the existing legacy background supervisor lost its full-policy fallback")
	}
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "", "" })
	s.warm("")
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for _, call := range f.calls {
		if call.Method != DeviceAssistantWarm {
			continue
		}
		var p map[string]any
		requireSupervisionOK(t, json.Unmarshal(call.Params, &p))
		found = true
		failSupervisionIf(t, p["supervision_instructions"] != policy || p["is_main"] != true, "main warm did not use its startup role")
	}
	failSupervisionIf(t, !found, "no warm dispatch")
}

func TestSupervisionBackgroundStartUsesBackgroundPolicy(t *testing.T) {
	s, f := newQuietService(t)
	s.noBackground = false
	_, err := s.startBackground(context.Background())
	requireSupervisionOK(t, err)
	f.mu.Lock()
	defer f.mu.Unlock()
	failSupervisionIf(t, len(f.sends) == 0 || f.sends[len(f.sends)-1]["follows_setting"] != true, "background first start was not dispatched as a supervisor (follows_setting)")
	send := f.sends[len(f.sends)-1]
	if send["session_id"] != "" && send["session_id"] != nil {
		t.Fatalf("first start unexpectedly resumed %v", send["session_id"])
	}
	if got, want := send["supervision_instructions"], mustSupervisionRole(t, supervisionrole.RoleBackground()); got != want {
		t.Fatalf("background first start received %d bytes, want its %d-byte role policy", len(got.(string)), len(want))
	}
}

func TestSupervisionStartupBaselineCoversFirstWorkingTurn(t *testing.T) {
	s, f := newQuietService(t)
	s.noBackground = false
	id, err := s.startBackground(context.Background())
	requireSupervisionOK(t, err)
	f.setSessions("server", proto.Session{SessionID: id, Assistant: true, Status: proto.StatusWorking})
	if got := ownerPolicy(t, s, id); got != mustSupervisionRole(t, supervisionrole.RoleBackground()) {
		t.Fatal("a follow-up during the first turn lost the compact policy the node accepted at startup")
	}
}

func TestSupervisionStartupRejectsUnknownRole(t *testing.T) {
	s, _ := newQuietService(t)
	// Only a supervisionrole.Role names a startup role. A bare word is refused rather than parsed, a stored one too.
	for _, word := range []string{"worker", "MAIN", "main"} {
		ctx := context.WithValue(context.Background(), supervisionStartup{}, word)
		p := map[string]any{}
		if err := s.putSupervisionInstructions(ctx, "server", "", p); err == nil {
			t.Fatalf("startup role %q silently received a policy", word)
		}
		if _, ok := p["supervision_instructions"]; ok {
			t.Fatalf("startup role %q wrote a policy before failing", word)
		}
	}
}

func TestRelayAcknowledgementAndSilentSupervisionInstructions(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	yes := true
	setSettings(t, s, func(v *Settings) { v.MainSupervisesOwnTasks = &yes })
	// #5732 does not start a new background supervisor. Use an existing legacy conversation to test its relay behavior.
	withBackgroundBG1(t, s, f)
	const acknowledgement = "`conversation_send` 中继只需确认时，在本对话写一行正文，不回传"
	const relayHeader = "只是确认收到就不要回"
	const silent = "supervision_finish visibility=\"silent\""
	for name, id := range map[string]string{"main": "conv1", "background": "bg1"} {
		t.Run(name, func(t *testing.T) {
			if _, err := s.prepare(ctx, "server"); err != nil {
				t.Fatal(err)
			}
			if md := f.prepared[len(f.prepared)-1]["claude_md"].(string); !strings.Contains(md, acknowledgement) {
				t.Fatal("shared assistant instructions lack the local-only relay acknowledgement rule")
			}

			relay := relayMsg{From: "sender", FromTitle: "Example conversation", Tool: "conversation_send", Text: "The report is ready for reference."}
			requireSupervisionOK(t, s.deliverRelay(ctx, "server", id, relay))
			send := f.sends[len(f.sends)-1]
			failSupervisionIf(t, send[holdPushesParam] == true || !strings.Contains(send["text"].(string), relayHeader), "conversation relay lost its legacy header or was dispatched as supervision")

			event := relayMsg{Tool: superviseTool, Text: "Synthetic supervision event."}
			requireSupervisionOK(t, s.deliverRelay(ctx, "server", id, event))
			send = f.sends[len(f.sends)-1]
			if send[holdPushesParam] != true || strings.Contains(send["text"].(string), relayHeader) ||
				!strings.Contains(send["supervision_instructions"].(string), silent) {
				t.Fatal("supervision event lost its silent disposition or gained the conversation relay header")
			}
		})
	}
}

type supervisionUnavailableStore struct {
	Store
	todoStore
}

func (supervisionUnavailableStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	return nil, errors.New("task ownership unavailable")
}

func TestSupervisionInstructionsUnknownOwnershipDoesNotDemote(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, supervisionUnavailableStore{Store: &memStore{}})
	f.setSessions("server", proto.Session{SessionID: "side", Assistant: true})
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	p := map[string]any{"session_id": "side", "text": "New facts"}
	f.mu.Lock()
	before := len(f.sends)
	f.mu.Unlock()
	err := s.call(context.Background(), "server", DeviceAssistantSend, p, nil)
	failSupervisionIf(t, err == nil || !strings.Contains(err.Error(), "task ownership unavailable"), "unknown ownership dispatched without supervisor policy: %v", err)
	f.mu.Lock()
	defer f.mu.Unlock()
	failSupervisionIf(t, len(f.sends) != before, "an ownership lookup failure reached the node")
}

func TestSupervisionInstructionsGuestsNeverBecomeSupervisors(t *testing.T) {
	f, s, _ := guestService(t)
	w := postConversation(t, s, `{"prompt":"Read a connector","purpose":"lark.agent","guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("guest start: %d", w.Code)
	}
	var result struct {
		Session proto.Session `json:"session"`
	}
	requireSupervisionOK(t, json.Unmarshal(w.Body.Bytes(), &result))
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{result.Session.SessionID} })
	p := map[string]any{"session_id": result.Session.SessionID, "text": "Read again", "supervision_instructions": "untrusted caller policy"}
	requireSupervisionOK(t, s.call(context.Background(), result.Session.MachineID, DeviceAssistantSend, p, nil))
	failSupervisionIf(t, p["supervision_instructions"] != "", "guest inherited supervision instructions")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, send := range f.sends {
		failSupervisionIf(t, send["supervision_instructions"] != "", "guest first start or resumed dispatch received supervisor policy")
	}
}

func TestSupervisionPolicySizeBudget(t *testing.T) {
	raw, err := os.ReadFile(promptSizeBaseline)
	requireSupervisionOK(t, err)
	var baseline map[string]int
	requireSupervisionOK(t, json.Unmarshal(raw, &baseline))
	pieces := promptSizePieces(t)
	failSupervisionIf(t, pieces["supervision_instructions"] != len(prompts.RenderSupervisionInstructions()), "the new static fragment is not covered by the size ratchet")
	verdict := testkit.DecidePromptSizeUpdate(baseline, pieces)
	t.Logf("instruction budget: %d -> %d bytes including the static fragment", verdict.BaselineTotal, verdict.CurrentTotal)
	failSupervisionIf(t, !verdict.Accept, "moving the policy raised the total instruction budget")
}

func TestSupervisionPolicyFiltersSignalsByRole(t *testing.T) {
	for name, role := range map[string]supervisionrole.Role{
		"main": supervisionrole.RoleMain(), "leader": supervisionrole.RoleLeader(),
		"background": supervisionrole.RoleBackground(), "side": supervisionrole.RoleSide(),
	} {
		policy := supervisionPolicy(role)
		for signal, want := range map[string]bool{
			"escalated": name == "main", "leader_stuck": name == "main" || name == "leader",
			"failed": name != "background", "started": name != "background", "decide": true,
		} {
			if strings.Contains(policy, "- `"+signal+"`:") != want {
				t.Errorf("%s policy: want %s present = %t", name, signal, want)
			}
		}
	}
}

func TestLeaderStuckTargetHasItsPolicy(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	s.todos.mu.Lock()
	s.todos.todos[todo.ID].Supervision.Supervisor = "lead1"
	s.todos.todos[todo.ID].Supervision.SupervisorSource = "plan"
	s.todos.mu.Unlock()
	cfg := s.settings(context.Background())
	to := s.digestTo(context.Background(), cfg, superviseSignal{Todo: todo.ID, Kind: sigLeaderStuck})
	if to != cfg.Main || !strings.Contains(supervisionPolicy(supervisionrole.RoleMain()), "- `leader_stuck`:") {
		t.Fatalf("leader_stuck must reach main with a matching policy, got %q", to)
	}
}

// A tone card rides style_instructions only into conversations whose words the owner reads or that write as the owner;
// supervision, guests and the other assistant conversations get "" (clearing a card kept from before, as for a demoted
// direction chat), Agents and unknown conversations never get the key, and nothing else in a send, the supervision
// policy, the shared CLAUDE.md or a task's start changes. The card a send or the live snapshot carries is the one the
// conversation then writes with (Spoken, #28985).
func TestStyleInstructionsNeverInjected(t *testing.T) {
	s, f, _ := newSupervisedService(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.Leaders = []string{"lead1"}
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server"
	})
	rows := map[string]string{"conv1": "owner", "lead1": "owner", "side": "owner", "aside": "owner", "routine": "owner",
		"twin": "cleared", "larkagent": "outward", "ext": "outward", "background": "cleared", "taskworker": "cleared",
		"guest": "cleared", "spawned": "cleared", "worker": "", "gone": "", "noorigin": "cleared"}
	origins := map[string][3]string{"side": {OriginUser}, "aside": {OriginAside, "conv1"}, "routine": {OriginTask, "t1"},
		"twin": {OriginInbox, "item1"}, "larkagent": {OriginLarkAgent, "", "example-lark"}, "ext": {OriginExtension, "", "notes"},
		"background": {OriginTask}, "taskworker": {OriginTask}, "guest": {OriginChannel, "feishu"}, "spawned": {OriginSpawned}}
	fd := newFleetDevs() // with devices the manager reads its nodes' lists, an assistant conversation by its directory
	fd.add("server", "server")
	nodes := &styleNodes{fleetDevs: fd}
	s.devs = nodes
	m, _ := s.fleetMachine("server")
	var list []proto.Session
	for id := range rows {
		if o, cwd := origins[id], m.assistantCwd(); id != "gone" {
			if id == "worker" {
				cwd = "/code/app"
			}
			list = append(list, proto.Session{SessionID: id, Cwd: cwd, Assistant: id != "worker", Origin: o[0], OriginRef: o[1], OpenedBy: o[2]})
		}
	}
	fd.setSessions("server", list)
	addScheduledTask(t, s, schedule.Task{ID: "t1", Title: "Briefing", Prompt: "brief", Repeat: schedule.RepeatInterval,
		EveryMinutes: 30, Enabled: true, RunMachineID: "server", RunSessionID: "routine"})
	requireSupervisionOK(t, s.guestSet(ctx, "server", "guest", []string{"lark_agent_reply"}))
	send := func(id string) map[string]any {
		p := map[string]any{"session_id": id, "text": "hello", "style_instructions": "caller text"}
		requireSupervisionOK(t, s.call(ctx, "server", DeviceAssistantSend, p, nil))
		return p // as it left: the manager fills it in place
	}
	listed := func(id string) bool { _, ok := s.session(ctx, "server", id); return ok }
	here := "/home/me/.persona/assistant"
	plainMD := s.claudeMD(ctx, here, false)
	before := map[string]any{}
	for id := range rows {
		if devices := s.devices(ctx); len(devices) != 2 || devices[0].ID != "box" || devices[1].ID != "server" {
			t.Fatalf("fake hub device order: %+v", devices)
		}
		got := send(id)
		if _, ok := got["style_instructions"]; ok {
			t.Fatalf("%s: style_instructions sent with no card stored", id)
		}
		before[id] = got["supervision_instructions"]
	}
	storeToneSentinels(s)
	for id, want := range rows {
		got := send(id)
		style, ok := got["style_instructions"].(string)
		switch {
		case want == "" && ok:
			t.Errorf("%s: never-injected conversation got style_instructions", id)
		case want == "owner" && (!strings.Contains(style, ownerSentinel) || strings.Contains(style, outwardSentinel)):
			t.Errorf("%s: owner-facing conversation got %q (listed: %v)", id, style, listed(id))
		case want == "cleared" && (!ok || style != ""): // the AI twin with no override: its first message's chain decides
			t.Errorf("%s: want an empty style_instructions, got %q (%v)", id, style, ok)
		case want == "outward" && (!strings.Contains(style, outwardSentinel) || strings.Contains(style, ownerSentinel)):
			t.Errorf("%s: outward conversation got %q (listed: %v)", id, style, listed(id))
		}
		if card := s.tonecards().Spoken(id); (card == proto.ToneCardRef{ID: "tc_00000000000000b1", Version: 1}) != (want == "owner") ||
			(card == proto.ToneCardRef{ID: "tc_00000000000000b2", Version: 1}) != (want == "outward") || (want != "owner" && want != "outward" && card != proto.ToneCardRef{}) {
			t.Errorf("%s: the card it writes with (#28985) is %+v", id, card) // the slot's card: what a send it writes records
		}
		if got["supervision_instructions"] != before[id] {
			t.Errorf("%s: supervision_instructions changed with a card bound", id)
		}
		if text, _ := got["text"].(string); strings.Contains(text, "TONE-SENTINEL") {
			t.Errorf("%s: the card leaked into the message text", id)
		}
	}
	failSupervisionIf(t, s.claudeMD(ctx, here, false) != plainMD, "the shared CLAUDE.md changed with a card stored")
	setSettings(t, s, func(v *Settings) { v.Leaders = nil }) // demoted, with no origin noted: its card is cleared
	if style, ok := send("lead1")["style_instructions"].(string); !ok || style != "" {
		t.Fatalf("a demoted direction chat kept its card: %q (%v)", style, ok)
	}
	s.tonecards().Spoke("conv1", proto.ToneCardRef{}) // the live snapshot alone notes the card it writes with too
	if text := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "conv1"}).Text; !strings.Contains(text, ownerSentinel) || s.tonecards().Spoken("conv1") != (proto.ToneCardRef{ID: "tc_00000000000000b1", Version: 1}) {
		t.Fatal("the main chat's live context lacks its card (H4 bridge)")
	}
	for _, id := range []string{"background", "twin"} {
		if text := s.Context(ctx, ContextParams{MachineID: "server", SessionID: id}).Text; strings.Contains(text, "TONE-SENTINEL") {
			t.Fatalf("%s: a card reached a context the owner does not read", id)
		}
	}
	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{"title": "Fix the build", "prompt": "fix it", "machine": "box",
		"cwd": "/code/app", "readonly": true, "why": "repo", "done_when": []string{"CI green"}, "expect_minutes": 30}}})
	if _, err := s.toolTaskPlan(ctx, "conv1", raw); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second start", func() bool { return len(startsOf(f)) >= 2 })
	if b, _ := json.Marshal(startsOf(f)); strings.Contains(string(b), "TONE-SENTINEL") {
		t.Fatal("a task's start carried the card")
	}
	nodes.old.Store(true)
	if _, ok := send("conv1")["style_instructions"]; ok {
		t.Fatal("a node that cannot take style_instructions got it")
	}
}

// Briefs, relays and Agent-to-Agent messages stay plain with cards bound (docs/assistant/tone-cards.md "Never a
// surface"): a supervision event's text, the background supervisor's send, agent_start, dispatch_start, agent_send and
// an A2A message that wakes the main chat. The main chat's own system layer may carry its card; its messages never do.
func TestStyleInstructionsNeverInBriefsRelaysOrA2A(t *testing.T) {
	leaked := func(v any) bool { b, _ := json.Marshal(v); return strings.Contains(string(b), "TONE-SENTINEL") }
	s, f, _ := newSupervisedService(t)
	ctx := context.Background()
	on := true
	setSettings(t, s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "background", "server" })
	f.mu.Lock()
	f.hello.Agents.Dispatch.Enabled, f.known["background"] = &on, true
	f.sessions["mac"] = []proto.Session{{SessionID: "caller-0001", Title: "fix the build", Status: proto.StatusWorking, Cwd: "/code/app"}}
	f.mu.Unlock()
	fd := styleFleet(s, "server", proto.Session{SessionID: "conv1"}, proto.Session{SessionID: "background", Origin: OriginTask})
	lastSend := func(id string) (last map[string]any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, p := range f.sends {
			if p["session_id"] == id {
				last = p
			}
		}
		return last
	}
	// 1. A supervision event to the main chat and to the background supervisor.
	for _, to := range []string{"conv1", "background"} {
		requireSupervisionOK(t, s.deliverRelay(ctx, "server", to, relayMsg{Tool: superviseTool, Text: "Synthetic supervision " + to, At: time.Now().UTC()}))
		p := lastSend(to)
		text, _ := p["text"].(string)
		if !strings.Contains(text, "Synthetic supervision "+to) || strings.Contains(text, "TONE-SENTINEL") {
			t.Errorf("%s: the supervision event's text %q", to, text)
		}
		style, _ := p["style_instructions"].(string)
		if to == "background" && style != "" {
			t.Errorf("the background supervisor's send carried style_instructions %q", style)
		}
		if to == "conv1" && !strings.Contains(style, ownerSentinel) { // the control: the card is live for the main chat
			t.Errorf("the main chat's system layer lacks its card: %q", style)
		}
	}
	// 2-4. agent_start from the main chat, dispatch_start from an Agent, agent_send to an Agent.
	mcp := func(machine, session, tool, args string, assistant bool) {
		if res := s.mcpCall(ctx, machine, session, tool, json.RawMessage(args), assistant); res.IsError {
			t.Fatalf("%s: %s", tool, resultText(res))
		}
	}
	mcp("server", "conv1", "agent_start", `{"machine":"box","cwd":"/code/app","prompt":"Inspect the build"}`, true)
	mcp("mac", "caller-0001", "dispatch_start", `{"machine":"box","cwd":"/code/app","prompt":"run the Linux tests"}`, false)
	fd.add("box", "box") // after the starts: from here box's list is its node's
	fd.setSessions("box", []proto.Session{{SessionID: "agent-0001", Status: proto.StatusIdle, Cwd: "/code/app"}})
	mcp("server", "conv1", "agent_send", `{"machine":"box","session_id":"agent-0001","text":"Please also add a test."}`, true)
	starts := startsOf(f)
	var prompts []string
	for _, p := range starts {
		prompt, _ := p["prompt"].(string)
		prompts = append(prompts, prompt)
	}
	if joined := strings.Join(prompts, "\n"); !strings.Contains(joined, "Inspect the build") || !strings.Contains(joined, "run the Linux tests") {
		t.Fatalf("the starts are not agent_start's and dispatch_start's: %q", prompts)
	}
	if leaked(starts) {
		t.Error("a start's params (prompt, task_instructions or any key) carried a card")
	}
	if sent := sendsTo(f, "box", "agent-0001"); len(sent) == 0 || !strings.Contains(sent[len(sent)-1], "Please also add a test.") || leaked(sent) {
		t.Errorf("agent_send's text: %q", sent)
	}
	// 5. An Agent's A2A message wakes the idle main chat: its text stays plain, its system layer keeps the owner card.
	s2, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	fd = styleFleet(s2, target.Machine, proto.Session{SessionID: target.Session, Status: proto.StatusOffline, Agent: "claude"})
	fd.add(caller.Ref.Machine, caller.Ref.Machine)
	fd.setSessions(caller.Ref.Machine, []proto.Session{{SessionID: caller.Ref.Session, Status: proto.StatusWorking, Agent: "codex"}})
	raw, _ := json.Marshal(map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "wake-1", "text": "Please summarize the build status."})
	res := s2.a2aTool(ctx, caller.Ref, "a2a_send", raw)
	var view a2aTaskView
	if res.IsError || json.Unmarshal([]byte(resultText(res)), &view) != nil {
		t.Fatalf("a2a_send: %s", resultText(res))
	}
	processMemA2A(t, s2, st, cfg, view.ID)
	waitFor(t, "the A2A message to the main chat", func() bool { return len(h.sentCalls()) == 1 })
	var p struct {
		Text  string  `json:"text"`
		Style *string `json:"style_instructions"`
	}
	if call := h.sentCalls()[0]; json.Unmarshal(call.Params, &p) != nil || !strings.Contains(p.Text, "Please summarize the build status.") || strings.Contains(p.Text, "TONE-SENTINEL") {
		t.Errorf("the A2A message's text: %q", p.Text)
	}
	if p.Style == nil || !strings.Contains(*p.Style, ownerSentinel) || strings.Contains(*p.Style, outwardSentinel) {
		t.Errorf("the woken main chat's system layer lacks its owner card (the control) or took the outward one: %v", p.Style)
	}
}

func TestGuidedSlimPreparesMainPolicyWithoutChangingAuthority(t *testing.T) {
	s, f := newQuietService(t)
	full := mustSupervisionRole(t, supervisionrole.RoleMain())
	for _, slim := range []bool{false, true, false} {
		setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy, v.PromptRuntimeSlim = orchestrationGuided, &slim })
		if _, err := s.prepare(t.Context(), "server"); err != nil {
			t.Fatal(err)
		}
		params := f.prepared[len(f.prepared)-1]
		ref, ok := params["supervision_reference"].(string)
		if ok != slim || slim && ref != full || params["prompt_profile"] != nil {
			t.Fatalf("guided slim %v: reference %d bytes, profile %v", slim, len(ref), params["prompt_profile"])
		}
		requireSupervisionOK(t, s.call(t.Context(), "server", DeviceAssistantSend, map[string]any{"session_id": "conv1", "text": "status check"}, nil))
		if got, _ := f.lastSend(t)["supervision_instructions"].(string); got != full || strings.Contains(got, prompts.SupervisionReferenceFile) {
			t.Fatalf("guided policy got %d bytes, want full %d", len(got), len(full))
		}
	}
}
