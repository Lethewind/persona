//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnedSupervisorFollowUpSkipsPrivacyCard(t *testing.T) {
	for _, side := range []string{"main", "direction"} {
		t.Run(side, func(t *testing.T) {
			leader := side == "direction"
			e := newRouteEnv(t, nil, leader)
			caller := "conv1"
			if leader {
				caller = "lead1"
			}
			// The old gate classifies the follow-up as sensitive and waits for a card.
			e.s.noInfoTag = false
			e.f.fakeModel(t)
			if !e.s.infoTagConfigured(t.Context()) {
				t.Fatal("the existing privacy model must be active in this fixture")
			}
			e.f.mu.Lock()
			e.f.infoTag = `{"categories":["finance"]}`
			e.f.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			text := "Please verify the API quota and report who owns the fix."
			result, err := e.s.runTool(ctx, "server", caller, "agent_send", standingJSON(t, map[string]string{
				"machine": "mac", "session_id": "worker-1", "text": text,
			}))
			e.f.mu.Lock()
			modelCalls, sends := len(e.f.infoTagAsked), len(e.f.agentSent)
			e.f.mu.Unlock()
			if err != nil || sends != 1 || modelCalls != 0 {
				t.Fatalf("owned follow-up should send once without screening: result=%q err=%v sends=%d model=%d", result, err, sends, modelCalls)
			}
			for _, ix := range e.s.pendingQuestions() {
				if ix.ToolName == "agent_send" {
					t.Fatal("owned follow-up created a privacy card")
				}
			}
		})
	}
}

func TestAgentInterruptPrivacyConfirmation(t *testing.T) {
	const then = "Check the $500 budget for the medical records review."
	for _, tc := range []struct {
		name, caller, supervisor, sourceSpace, targetSpace string
		leaders, closed, unlinked, stopOnly, card          bool
	}{
		{name: "main supervisor", caller: "conv1"},
		{name: "direction lead", caller: "lead1", leaders: true},
		{name: "side chat custody parent", caller: "side-chat", supervisor: "side-chat"},
		{name: "unowned side chat", caller: "side-chat", supervisor: "conv1", card: true},
		{name: "another supervisor", caller: "lead1", supervisor: "conv1", leaders: true, card: true},
		{name: "closed todo", caller: "conv1", closed: true, card: true},
		{name: "unlinked Agent", caller: "conv1", unlinked: true, card: true},
		{name: "health follow-up", caller: "conv1", sourceSpace: SpaceHealth, targetSpace: SpaceHealth, card: true},
		{name: "cross-space target", caller: "conv1", targetSpace: SpaceHealth, card: true},
		{name: "health stop only", caller: "conv1", sourceSpace: SpaceHealth, targetSpace: SpaceHealth, stopOnly: true, card: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnvWith(t, nil, tc.leaders, func(rows []proto.Session) {
				if tc.caller == "side-chat" {
					rows[1].SessionID = tc.caller
				}
				if tc.sourceSpace != "" {
					rows[0].Cwd, rows[0].Space = "/home/u/.persona/health", tc.sourceSpace
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if tc.supervisor != "" {
				if err := e.s.superviseTodo(ctx, e.todo.ID, tc.supervisor, nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			if tc.closed {
				if err := e.s.failTodo(ctx, e.todo.ID, "Task closed"); err != nil {
					t.Fatal(err)
				}
			}
			agent := e.agents[0]
			if tc.unlinked {
				agent.SessionID = "unlinked-agent"
			}
			agent.Status, agent.State, agent.Space = proto.StatusWorking, proto.StateWorking, tc.targetSpace
			e.sessions("mac", agent)
			e.f.setSessions("mac", agent)
			e.f.setHello(func(h *Hello) {
				h.Models.AI = ai.Config{BaseURL: "https://example.invalid", APIKey: "fixture", Model: "fixture", ViaMachine: "mac"}
			})
			e.d.mu.Lock()
			e.d.machines["mac"].call = func(method string, _ json.RawMessage) (any, error) {
				if method == proto.MethodModelHTTP {
					return proto.ModelHTTPAnswer{
						Status: http.StatusOK,
						Body:   []byte(`{"content":[{"type":"text","text":"{\"categories\":[\"finance\",\"health\"]}"}],"stop_reason":"end_turn"}`),
					}, nil
				}
				return struct{}{}, nil
			}
			e.d.mu.Unlock()
			if !e.s.infoTagConfigured(ctx) {
				t.Fatal("the privacy model must be active in this fixture")
			}
			args := map[string]string{"machine": "mac", "session_id": agent.SessionID}
			if !tc.stopOnly {
				args["then"] = then
			}
			raw := standingJSON(t, args)
			if !tc.card {
				result, err := e.s.runTool(ctx, "server", tc.caller, "agent_interrupt", raw)
				if err != nil || !slices.Equal(e.f.interrupted(), []string{"mac/" + agent.SessionID}) || !slices.Equal(sentToAgent(e.f), []string{then}) {
					t.Fatalf("owned follow-up should stop and redirect: result=%q err=%v interrupts=%v sends=%q",
						result, err, e.f.interrupted(), sentToAgent(e.f))
				}
				if len(e.d.callsTo("mac", proto.MethodModelHTTP)) != 0 || len(e.s.pendingQuestions()) != 0 {
					t.Fatal("owned follow-up called the privacy model or created a phone card")
				}
				return
			}

			done := make(chan error, 1)
			go func() {
				_, err := e.s.runTool(ctx, "server", tc.caller, "agent_interrupt", raw)
				done <- err
			}()
			card, ok := awaitCard(e.s)
			if !ok || card.ToolName != "agent_interrupt" || card.SessionID != tc.caller || !card.OwnerProposal {
				t.Fatalf("expected an owner confirmation for the interrupt, got %+v", card)
			}
			if len(e.f.interrupted()) != 0 || len(sentToAgent(e.f)) != 0 {
				t.Fatal("interrupt or redirect reached the node before confirmation")
			}
			if _, err := e.s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || len(e.f.interrupted()) != 0 || len(sentToAgent(e.f)) != 0 {
				t.Fatalf("declined interrupt: err=%v interrupts=%v sends=%q", err, e.f.interrupted(), sentToAgent(e.f))
			}
		})
	}
}

func TestOutboundPrivacyScreenAtMessageSend(t *testing.T) {
	for _, tc := range []struct {
		name, mode, text, answer string
		down, needsCard          bool
		delay                    time.Duration
		modelCalls               int
	}{
		{name: "project terms", text: "请确认接口额度、费用和谁负责发布", answer: `{"categories":["finance"]}`}, // i18n-ignore: Chinese regression fixture
		{name: "technical candidate", text: "Test the bank transfer flow with 20 dollars of fake funds.", answer: `{"categories":[]}`, modelCalls: 1},
		{name: "national ID", text: "My national ID number is 11010519491231002X.", answer: `{"categories":["legal_id"]}`, needsCard: true, modelCalls: 1},
		{name: "phone", text: "My personal phone is +1 (202) 555-0142.", answer: `{"categories":["legal_id"]}`, needsCard: true, modelCalls: 1},
		{name: "failed model", text: "The patient's medical diagnosis is in this message.", down: true, needsCard: false, modelCalls: 1},
		{name: "model timeout", text: "Here is the prescription.", delay: 10 * time.Second, needsCard: false, modelCalls: 1},
		{name: "uncertain model", text: "Here is the prescription.", answer: `{"categories":["uncertain"]}`, needsCard: false, modelCalls: 1},
		{name: "missing verdict", text: "Here is the prescription.", answer: `{}`, needsCard: false, modelCalls: 1},
		{name: "off mode", mode: privacyOff, text: "Here is the prescription."},
		{name: "model timeout hard card redline", text: "Please check 4111111111111111.", delay: 10 * time.Second, needsCard: true, modelCalls: 1},
		{name: "rules only", mode: privacyRules, text: "My personal phone is +1 (202) 555-0142.", needsCard: true},
		{name: "model only", mode: privacyModel, text: "I am worried about my health.", answer: `{"categories":["health"]}`, needsCard: true, modelCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, transport, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			if tc.mode != "" {
				if err := st.PutSetting(t.Context(), outboundPrivacyKey, tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			h.Service.noInfoTag = false
			if tc.delay > 0 {
				orig := outboundPrivacyTimeout
				outboundPrivacyTimeout = 150 * time.Millisecond
				t.Cleanup(func() { outboundPrivacyTimeout = orig })
			}
			h.f.fakeModel(t)
			h.f.mu.Lock()
			h.f.infoTag, h.f.infoTagFails = tc.answer, tc.down
			h.f.outboundPrivacyModelDelay = tc.delay
			h.f.mu.Unlock()
			raw := standingJSON(t, map[string]string{
				"channel": "larkcli", "target": "oc_example_group", "text": tc.text, "idempotency_key": "privacy-test",
			})
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", raw)
				done <- err
			}()
			if tc.needsCard {
				card, ok := awaitCard(h.Service)
				if !ok || card.ToolName != "message_send" || !card.OutwardWrite || !card.Private ||
					!strings.HasPrefix(card.Summary, i18n.T(h.Service.lang(ctx), "assistant-outbound.privacy_review")) || len(transport.got) != 0 {
					t.Fatalf("privacy card should precede any external write: present=%v tool=%q sends=%d", ok, card.ToolName, len(transport.got))
				}
				decline := false
				if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
					Answer: standingJSON(t, proto.Resolution{Allow: &decline})}); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-done; !tc.needsCard && err != nil {
				t.Fatal(err)
			}
			h.f.mu.Lock()
			modelCalls := len(h.f.infoTagAsked)
			h.f.mu.Unlock()
			if modelCalls != tc.modelCalls {
				t.Errorf("model calls = %d, want %d", modelCalls, tc.modelCalls)
			}
			wantSends := 1
			if tc.needsCard {
				wantSends = 0
			}
			if len(transport.got) != wantSends {
				t.Fatalf("sends = %d, want %d", len(transport.got), wantSends)
			}
		})
	}
}

func TestOutboundPrivacyPrompt(t *testing.T) {
	golden(t, "info_tag.outbound", prompts.RenderInfoTag(prompts.InfoTag{Outbound: true}))
}

func TestOutboundPrivacyUsesIndependentTimeoutBudget(t *testing.T) {
	if outboundPrivacyTimeout != 30*time.Second {
		t.Fatalf("outboundPrivacyTimeout = %s, want 30s for the synchronous send gate", outboundPrivacyTimeout)
	}
	ctx := t.Context()
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newServiceOn(t, f, st)
	s.noInfoTag = false
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	if err := s.models().SaveModelRecord(ctx, "inbox.triage", 0, ModelBinding{Provider: "launcher.claude", Model: "m-cli"}); err != nil {
		t.Fatal(err)
	}
	devs := &viaDevs{run: true, text: `{"categories":[]}`}
	s.devs = devs

	if confirm := s.outboundPrivacyNeedsOwner(ctx, "Test the bank transfer flow with 20 dollars of fake funds."); confirm {
		t.Fatal("clean model verdict should clear outbound send")
	}
	if len(devs.runs) != 1 {
		t.Fatalf("model.run calls = %d, want 1", len(devs.runs))
	}
	wantMinMS := (outboundPrivacyTimeout - 5*time.Second).Milliseconds()
	wantMaxMS := outboundPrivacyTimeout.Milliseconds()
	if got := devs.runs[0].TimeoutMS; got < wantMinMS || got > wantMaxMS {
		t.Fatalf("outboundPrivacyNeedsOwner TimeoutMS = %d, want between %d and %d",
			got, wantMinMS, wantMaxMS)
	}

	// Ordinary-text timeout fails open, while hard PII redlines remain blocked; "off" mode bypasses screening.
	devs.err = context.DeadlineExceeded
	if s.outboundPrivacyNeedsOwner(ctx, "Here is the prescription.") {
		t.Fatal("timed-out ordinary outbound privacy check must fail open")
	}
	if !s.outboundPrivacyNeedsOwner(ctx, "Please check 4111111111111111.") || !s.outboundPrivacyNeedsOwner(ctx, "Resident ID 11010519491231002X.") {
		t.Fatal("redline: hard payment card and Resident ID must stay blocked on model timeout")
	}
	ch, err := s.setOutboundPrivacy(ctx, json.RawMessage(`"off"`))
	if err != nil {
		t.Fatalf("setOutboundPrivacy(off) failed: %v", err)
	}
	if _, err := ch.apply(ctx); err != nil {
		t.Fatalf("apply off failed: %v", err)
	}
	if s.outboundPrivacyNeedsOwner(ctx, "Please check 4111111111111111.") {
		t.Fatal("off mode must bypass outbound privacy screening")
	}
}

func TestSameOwnerInternalAgentSendExemptsManagedWorkspaceDelegation(t *testing.T) {
	for _, tc := range []struct {
		name, caller string
		leaders      bool
		worker       proto.Session
		args         map[string]any
	}{
		{
			name:   "main delegates to unlinked managed worker",
			caller: "conv1",
			worker: proto.Session{SessionID: "worker-unlinked", Cwd: "/code/app", Status: proto.StatusIdle, StartedByPersona: true},
			args:   map[string]any{"machine": "mac", "session_id": "worker-unlinked", "text": "Audit API quota, secrets rotation, and release ownership."},
		},
		{
			name:    "direction leader delegates new task to managed worker",
			caller:  "lead1",
			leaders: true,
			worker:  proto.Session{SessionID: "worker-newtask", Cwd: "/code/app", Status: proto.StatusIdle, StartedByPersona: true},
			args: map[string]any{
				"machine": "mac", "session_id": "worker-newtask",
				"text": "Investigate billing alerts and auth token rotation.",
				"task": map[string]any{"title": "Quota audit", "done_when": []string{"report verified"}},
			},
		},
		{
			name:    "direction leader delegates to Persona-started agy runtime worker",
			caller:  "lead1",
			leaders: true,
			worker:  proto.Session{SessionID: "agy-worker-1", Agent: "agy", SourceKind: proto.SourceRuntime, StartedByPersona: true, Capabilities: &proto.SessionCapabilities{Send: true}, Cwd: "/code/app", Status: proto.StatusIdle},
			args:    map[string]any{"machine": "mac", "session_id": "agy-worker-1", "text": "Review key rotation and budget caps for test suite."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, tc.leaders)
			e.sessions("mac", tc.worker)
			e.f.setSessions("mac", tc.worker)
			e.s.noInfoTag = false
			e.f.fakeModel(t)
			e.f.mu.Lock()
			e.f.infoTag = `{"categories":["finance","legal_id"]}`
			e.f.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if ok, _, err := e.s.confirmOutboundTo(ctx, "server", tc.caller, "mac", tc.worker.SessionID, false, "a2a_send", "Delegate work", "summary", nil); !ok || err != nil {
				t.Fatalf("local handoff: %v %v", ok, err)
			}
			res, err := e.s.runTool(ctx, "server", tc.caller, "agent_send", standingJSON(t, tc.args))
			e.f.mu.Lock()
			modelCalls, sends := len(e.f.infoTagAsked), len(e.f.agentSent)
			e.f.mu.Unlock()
			if err != nil || sends != 1 || modelCalls != 0 {
				t.Fatalf("same-owner internal agent_send should bypass privacy card: result=%q err=%v sends=%d modelCalls=%d", res, err, sends, modelCalls)
			}
			for _, ix := range e.s.pendingQuestions() {
				if ix.ToolName == "agent_send" {
					t.Fatalf("same-owner internal agent_send raised unexpected card: %+v", ix)
				}
			}
		})
	}
}

func TestSameOwnerInternalAgentSendStillGatesIsolatedAndExternalBoundaries(t *testing.T) {
	t.Run("isolated health track stays gated", func(t *testing.T) {
		e := newRouteEnvWith(t, nil, true, func(rows []proto.Session) {
			rows[1].Cwd, rows[1].Space = "/home/u/.persona/health", SpaceHealth
		})
		healthWorker := proto.Session{
			SessionID: "health-worker", Cwd: "/home/u/.persona/health/work", Space: SpaceHealth,
			Status: proto.StatusIdle, StartedByPersona: true,
		}
		e.sessions("mac", healthWorker)
		e.f.setSessions("mac", healthWorker)
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, healthWorker) {
			t.Fatal("same-space Redact/Health track must never be exempted")
		}
	})

	t.Run("cross-space redact target stays gated", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		healthWorker := proto.Session{
			SessionID: "health-worker", Cwd: "/home/u/.persona/health/work", Space: SpaceHealth,
			Status: proto.StatusIdle, StartedByPersona: true,
		}
		e.sessions("mac", healthWorker)
		e.f.setSessions("mac", healthWorker)
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, healthWorker) {
			t.Fatal("cross-space Redact target must never be exempted")
		}
	})

	t.Run("external non-Persona runtime stays gated", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		extWorker := proto.Session{
			SessionID: "ext-runtime-1", SourceKind: proto.SourceRuntime, StartedByPersona: false,
			Cwd: "/code/app", Status: proto.StatusIdle,
		}
		e.sessions("mac", extWorker)
		e.f.setSessions("mac", extWorker)
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, extWorker) {
			t.Fatal("external non-Persona runtime target must never be exempted")
		}
	})

	t.Run("private just-me turn stays gated", func(t *testing.T) {
		needsRecordingModule(t) // Just me is the recording module's
		e := newRouteEnv(t, nil, true)
		worker := proto.Session{SessionID: "worker-jm", Cwd: "/code/app", Status: proto.StatusIdle, StartedByPersona: true}
		e.sessions("mac", worker)
		e.f.setSessions("mac", worker)
		e.s.justMeSent("server", "lead1")
		e.s.justMeStarted("server", "lead1", true, false)
		if !e.s.justMeNow("server", "lead1") {
			t.Fatal("fixture did not activate Just me turn")
		}
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("private Just me turn must never be exempted")
		}
	})

	t.Run("different manager stays gated", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		otherWorker := proto.Session{
			SessionID: "other-mgr-worker", Manager: "other-manager", Cwd: "/code/app",
			Status: proto.StatusIdle, StartedByPersona: true,
		}
		e.sessions("mac", otherWorker)
		e.f.setSessions("mac", otherWorker)
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, otherWorker) {
			t.Fatal("worker owned by another manager must never be exempted")
		}
	})

	t.Run("non-supervisor side chat stays gated", func(t *testing.T) {
		e := newRouteEnvWith(t, nil, true, func(rows []proto.Session) {
			rows[1].SessionID = "side-chat"
		})
		worker := proto.Session{SessionID: "worker-side", Cwd: "/code/app", Status: proto.StatusIdle, StartedByPersona: true}
		e.sessions("mac", worker)
		e.f.setSessions("mac", worker)
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "side-chat", Device{ID: "mac"}, worker) {
			t.Fatal("non-supervisor side chat must not bypass confirmOutbound")
		}
	})

	t.Run("ownedAgentFollowUp during Just me turn stays gated", func(t *testing.T) {
		needsRecordingModule(t) // Just me is the recording module's
		e := newRouteEnv(t, nil, true)
		worker := e.agents[0]
		e.s.justMeSent("server", "lead1")
		e.s.justMeStarted("server", "lead1", true, false)
		if !e.s.justMeNow("server", "lead1") {
			t.Fatal("fixture did not activate Just me turn")
		}
		if e.s.ownedAgentFollowUp(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("ownedAgentFollowUp must never bypass confirmOutbound during Just me turn")
		}
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("sameOwnerInternalAgentSend must never bypass confirmOutbound during Just me turn")
		}
		e.s.noInfoTag = false
		e.f.fakeModel(t)
		e.f.mu.Lock()
		e.f.infoTag = `{"categories":["finance"]}`
		e.f.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := e.s.runTool(ctx, "server", "lead1", "agent_send", standingJSON(t, map[string]string{
				"machine": "mac", "session_id": worker.SessionID, "text": "Check the private payment details.",
			}))
			done <- err
		}()
		card, ok := awaitCard(e.s)
		if !ok || card.ToolName != "agent_send" {
			t.Fatalf("expected confirmOutbound privacy card during Just me turn, got ok=%v card=%+v", ok, card)
		}
		if _, err := e.s.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("declined Just me send failed: %v", err)
		}
		e.f.mu.Lock()
		sends := len(e.f.agentSent)
		e.f.mu.Unlock()
		if sends != 0 {
			t.Fatalf("declined Just me send reached agent: sends=%d", sends)
		}
	})

	t.Run("worker in /code/app linked to Health-originated open task stays gated", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		healthConv := proto.Session{
			SessionID: "health-origin", MachineID: "server", Cwd: "/home/u/.persona/health",
			Space: SpaceHealth, Assistant: true, Status: proto.StatusIdle,
		}
		e.sessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			healthConv,
		)
		e.f.setSessions("server",
			proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
			healthConv,
		)
		worker := proto.Session{SessionID: "worker-health-origin", Cwd: "/code/app", Status: proto.StatusIdle, StartedByPersona: true}
		e.sessions("mac", worker)
		e.f.setSessions("mac", worker)
		e.s.todos.mu.Lock()
		e.s.todos.loaded = true
		e.s.todos.todos["todo_from_health"] = &Todo{
			ID: "todo_from_health", Title: "Health data script", Origin: "health-origin",
			Supervision: &Supervision{Supervisor: "lead1"},
			Agents:      []TodoAgent{{MachineID: "mac", SessionID: worker.SessionID}},
		}
		e.s.todos.activeBySession[[2]string{"mac", worker.SessionID}] = "todo_from_health"
		e.s.todos.mu.Unlock()

		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("worker linked to Health-originated task must not bypass confirmOutbound via sameOwnerInternalAgentSend")
		}
		if e.s.ownedAgentFollowUp(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("worker linked to Health-originated task must not bypass confirmOutbound via ownedAgentFollowUp")
		}
	})

	t.Run("outward reader, noted Health space, and spoofed home machine stay gated", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		worker := e.agents[0]
		if e.s.sameOwnerInternalAgentSend(withOutwardReader(t.Context()), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("outwardReader context must never bypass confirmOutbound")
		}
		if e.s.ownedAgentFollowUp(withOutwardReader(t.Context()), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("ownedAgentFollowUp with outwardReader context must never bypass confirmOutbound")
		}
		if e.s.sameOwnerInternalAgentSend(t.Context(), "rogue-box", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("spoofed home machine must never bypass confirmOutbound")
		}
		e.s.noteConversationSpaces(t.Context(), []db.ConversationSpace{
			{MachineID: "mac", SessionID: worker.SessionID, Space: SpaceHealth},
		})
		if e.s.sameOwnerInternalAgentSend(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("noted Health space target must never bypass confirmOutbound")
		}
		if e.s.ownedAgentFollowUp(t.Context(), "server", "lead1", Device{ID: "mac"}, worker) {
			t.Fatal("ownedAgentFollowUp to noted Health space target must never bypass confirmOutbound")
		}
	})
}

func TestOutboundPrivacyAllowsAuthorizedBotEngineeringIDsEvenWhenModelDown(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		needsCard  bool
		modelCall  int
	}{
		{"authorized bot message with snowflake and task IDs passes with model down", "Please review MR !42 for thread 7001234567890123456 and task 19000012345678901.", false, 0},
		{"bare Luhn payment card fails closed when model down", "Please check 4111111111111111.", true, 1},
		{"bare valid 18-digit Resident ID fails closed when model down", "Please check 110101199001010015.", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, transport, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			h.Service.noInfoTag = false
			h.f.fakeModel(t)
			h.f.mu.Lock()
			h.f.infoTagFails = true
			h.f.mu.Unlock()
			raw := standingJSON(t, map[string]string{
				"channel": "larkcli", "target": "oc_example_group", "text": tc.text, "idempotency_key": "eng-id-" + tc.name,
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", raw)
				done <- err
			}()
			if tc.needsCard {
				card, ok := awaitCard(h.Service)
				if !ok || card.ToolName != "message_send" || !card.Private || len(transport.got) != 0 {
					t.Fatalf("expected fail-closed privacy card: ok=%v card=%+v sends=%d", ok, card, len(transport.got))
				}
				decline := false
				if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &decline})}); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-done; !tc.needsCard && err != nil {
				t.Fatalf("authorized engineering ID message failed: %v", err)
			}
			h.f.mu.Lock()
			calls := len(h.f.infoTagAsked)
			h.f.mu.Unlock()
			if calls != tc.modelCall {
				t.Fatalf("info_tag calls = %d, want %d", calls, tc.modelCall)
			}
			wantSends := 1
			if tc.needsCard {
				wantSends = 0
			}
			if len(transport.got) != wantSends {
				t.Fatalf("sends = %d, want %d", len(transport.got), wantSends)
			}
		})
	}
}
