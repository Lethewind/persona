//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The node lists a native Claude Code conversation without an agent. Its first explicit switch adopts it as a
// Claude Code segment instead of refusing it as an unknown engine.
func TestLogicalSwitchAdoptsANativeClaudeRowWithoutAnAgent(t *testing.T) {
	s, f, d, _ := historyFixture(t, func(string, ...any) {})
	ctx := t.Context()
	f.known["fresh-chat"] = true
	f.setSessions("server", proto.Session{SessionID: "fresh-chat", Assistant: true, Rev: 100})
	f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		return segmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
	})
	if _, err := s.beginLogicalSwitch(ctx, "server", "fresh-chat", logicalSwitchRequest{OperationID: "first", ExpectedEpoch: 1, MachineID: "server", Launcher: "codex"}); err != nil {
		t.Fatalf("native Claude Code source refused: %v", err)
	}
	c, err := d.LogicalConversation(ctx, "server", "fresh-chat")
	if err != nil || c == nil || len(c.Segments) != 1 || c.Segments[0].Engine != "claude" || c.Switch == nil || c.Switch.OperationID != "first" {
		t.Fatalf("adopted source: %+v %v", c, err)
	}
	// A runtime's row without an agent is still unknown: nothing is guessed for it.
	if sessionEngineAgent(proto.Session{SourceKind: proto.SourceRuntime}) != "" || sessionEngineAgent(proto.Session{Agent: "codex"}) != "codex" {
		t.Fatal("unexpected execution identity for runtime or explicit agent")
	}
}

// An adopted conversation's row is still read from the manager's fleet, not sent to a node as session.get (which
// no node knows): otherwise the conversation looks gone and its segments state and every later switch refuse it.
func TestLogicalAdoptedConversationRowIsReadFromTheFleet(t *testing.T) {
	s, _, st, _ := logicalPair(t, "codex")
	ctx := t.Context()
	raw := newFleetDevs()
	raw.add("server", "Computer")
	raw.setSessions("server", []proto.Session{
		{SessionID: "side-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "claude", Rev: 100},
		{SessionID: "target-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "codex", Rev: 100},
	})
	s.devs = &logicalDevices{Devices: raw, s: s}
	s.logicalChanged()
	row, ok := s.session(ctx, "server", "side-chat")
	if !ok || !row.Assistant || row.SessionID != "side-chat" {
		t.Fatalf("adopted conversation row: %+v %v", row, ok)
	}
	if calls := raw.callsTo("server", DeviceSessionGet); len(calls) != 0 {
		t.Fatalf("session.get reached the node: %s", calls)
	}
	if !s.models().KeepsPickOn(ctx, "side-chat", "server") {
		t.Fatal("adopted conversation lost its pick (segments state refuses it)")
	}
	// Switched: the public root reads as its active segment, and the private segment stays hidden.
	activatePair(t, st)
	s.logicalChanged()
	row, ok = s.session(ctx, "server", "side-chat")
	if !ok || row.SessionID != "side-chat" || row.Agent != "codex" {
		t.Fatalf("switched conversation row: %+v %v", row, ok)
	}
	if !s.models().KeepsPickOn(ctx, "side-chat", "server") {
		t.Fatal("switched conversation lost its pick (a switch back is refused)")
	}
	if _, ok := s.session(ctx, "server", "target-chat"); ok {
		t.Fatal("private segment readable as a session")
	}
	if calls := raw.callsTo("server", DeviceSessionGet); len(calls) != 0 {
		t.Fatalf("session.get reached the node: %s", calls)
	}
}

// A supervisor's switch prepares the target with the role's policy, as the first input will carry it: a Codex thread
// with no turn yet cannot be resumed, so a policy arriving only with that input restarted it under a new thread id.
func TestLogicalPreparationCarriesTheSupervisorPolicy(t *testing.T) {
	t.Run("queued input", func(t *testing.T) { logicalPreparationPolicy(t, false, "menu") })
	t.Run("direct node input", func(t *testing.T) { logicalPreparationPolicy(t, true, "menu") })
	t.Run("lead the settings card added", func(t *testing.T) { logicalPreparationPolicy(t, false, "card") })
	t.Run("USM08Space", func(t *testing.T) { logicalPreparationPolicy(t, false, "space") })
}

func switchTestFleet(ctx context.Context, f *fakeHub, ids ...string) *fleetDevs {
	nodes := newFleetDevs()
	for _, id := range ids {
		nodes.add(id, id).call = func(method string, raw json.RawMessage) (any, error) {
			return f.DeviceCall(ctx, DeviceCall{Device: id, Method: method, Params: raw})
		}
	}
	return nodes
}

func logicalPreparationPolicy(t *testing.T, directFirst bool, via string) {
	t.Helper()
	s, f, d, _ := logicalPair(t, "codex")
	ctx := t.Context()
	source := proto.Session{SessionID: "side-chat", Assistant: true, Agent: "claude", Title: "Project notes", Rev: 100, Cwd: "/home/u/.persona/assistant"}
	f.setSessions("server", source)
	s.originSet(ctx, "server", "side-chat", OriginUser, "", "")
	target := "server"
	if via == "space" {
		target = "node-b"
		f.setSessions(target)
		mustDo(t, d.InsertTrack(ctx, db.Track{Slug: "space-alpha", Title: "Alpha", Kind: trackKindSpace, Template: trackTemplateSpace}))
		mustDo(t, d.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "side-chat", Space: "space-alpha"}}))
		mustDo(t, s.supervisors(ctx).SetSpaceSupervisor(ctx, "space-alpha", "side-chat", nil))
	} else if via == "card" { // the assistant.leaders settings card saves the list; the directions sync after it records the lead
		setSettings(t, s, func(cfg *Settings) { cfg.Leaders = append(cfg.Leaders, "side-chat") })
		s.directionsSync(ctx)
	} else if _, err := s.makeDirection(ctx, "side-chat", "", "", ""); err != nil { // the owner's direction menu
		t.Fatal(err)
	}
	mustDo(t, d.ResolveConversationSwitch(ctx, "server", "side-chat", "operation", "rejected", ""))
	request, _ := json.Marshal(logicalSwitchRequest{OperationID: "lead", ExpectedEpoch: 1, MachineID: target, Launcher: "codex"})
	mustDo(t, d.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{OperationID: "lead", ExpectedEpoch: 1, SourceSegment: "one", Request: request}))
	mustDo(t, d.PutConversationHandoff(ctx, "server", "side-chat", "lead", json.RawMessage(`{"summary":"saved summary"}`)))
	f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		return segmentTarget{Registered: true, Engine: "codex", Prepare: true, SupervisionPolicy: true}, nil
	})
	var prepared map[string]any
	f.answerNode("assistant.segment.prepare", func(machine string, raw json.RawMessage) (any, error) {
		if machine != target {
			t.Fatal(machine)
		}
		_ = json.Unmarshal(raw, &prepared)
		return map[string]any{"session_id": "lead-target", "prepared": true}, nil
	})
	want, err := s.supervisionInstructions(ctx, "server", "side-chat")
	if via == "space" {
		want = s.settings(ctx).supervisionPolicyFor(s.supervisionRoleOf(ctx, "side-chat"))
	}
	if err != nil || want == "" || via != "space" && s.directionOf("side-chat") == nil {
		t.Fatalf("leader policy: %q %v, direction record %v", want, err, s.directionOf("side-chat"))
	}
	c, _ := d.LogicalConversation(ctx, "server", "side-chat")
	if via == "space" {
		nodes := switchTestFleet(ctx, f, "server", target)
		nodes.setSessions("server", []proto.Session{source})
		s.devs = spaceDevs{fleetDevs: nodes}
	}
	mustDo(t, s.advanceLogicalConversation(ctx, d, c))
	if via == "space" {
		waitFleetOrder(t, s)
		s.devs = nil
		if len(f.prepared) == 0 {
			t.Fatal("missing space preparation")
		}
		space, _ := f.prepared[len(f.prepared)-1]["space"].(map[string]any)
		if space["slug"] != "space-alpha" || space["initial_space_md"] == nil {
			t.Fatal(space)
		}
	}
	if seat, _ := s.activeSupervisor(ctx, "side-chat"); via == "space" && (!seat.IsSpace() || seat.MachineID != "") {
		t.Fatal(seat)
	}
	if prepared["supervision_role"] != "leader" || prepared["supervision_instructions"] != want {
		t.Fatalf("preparation policy: %v", prepared["supervision_instructions"])
	}
	if source, _ := prepared["model_source"].(map[string]any); source["role"] != "leader" || source["session"] != "side-chat" || prepared["follows_setting"] != true {
		t.Fatalf("preparation lost the public conversation role: %v", source)
	}
	if prepared["origin_known"] != true || prepared["origin"] != "" {
		t.Fatal("preparation lost the manager's ordinary origin decision")
	}
	if prepared["title"] != "Project notes" {
		t.Fatalf("preparation title: %v", prepared["title"])
	}
	for _, key := range []string{"text", "prompt", "images", "client_msg_id"} {
		if _, ok := prepared[key]; ok {
			t.Fatalf("preparation carried input %q", key)
		}
	}
	// A save between preparation and input must leave the prepared thread's first policy alone.
	f.setSessions(target, proto.Session{SessionID: "lead-target", Assistant: true, Agent: "codex", Rev: 100})
	if directFirst {
		accepted, err := d.AcceptIdleConversationSwitch(ctx, "server", "side-chat", "lead", 1)
		if err != nil || !accepted {
			t.Fatalf("accept idle switch: accepted=%v, %v", accepted, err)
		}
		s.logicalChanged()
	}
	change := make(chan directionSettingCall, 1)
	go func() { // in a turn that read outside data, so the change asks
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-chat", Arguments: json.RawMessage(`{"action":"set","key":"assistant.leader_acceptance_prompt","value":"Verify the current artifacts against each criterion."}`)})
		change <- directionSettingCall{text: r.Content[0].Text, isErr: r.IsError}
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("the lead guidance change did not request approval")
	}
	answerDirectionSettingCard(t, s, card.ID, true)
	if result := waitDirectionSetting(t, change); result.isErr {
		t.Fatalf("saving the lead guidance failed: %s", result.text)
	}
	var policies []string
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil || p["session_id"] != "lead-target" {
			t.Fatalf("input did not reach the prepared target: %s (%v)", raw, err)
		}
		if source, _ := p["model_source"].(map[string]any); source["role"] != "leader" || source["session"] != "side-chat" || p["follows_setting"] != true {
			t.Fatalf("send lost the public conversation role: %v", source)
		}
		policies = append(policies, p["supervision_instructions"].(string))
		return map[string]any{"session_id": p["session_id"]}, nil
	})
	sendPreparedTurns(t, s, d, directFirst)
	if len(policies) != 2 || policies[0] != want {
		t.Fatalf("expected two sends and the prepared policy on the first, got %v", policies)
	}
	if !strings.Contains(policies[1], "Verify the current artifacts against each criterion.") {
		t.Error("the next input did not use the approved lead guidance")
	}
}

func sendPreparedTurns(t *testing.T, s *Service, d *db.DB, directFirst bool) {
	t.Helper()
	ctx := t.Context()
	for _, msg := range []string{"first", "second"} {
		p := map[string]any{"session_id": "side-chat", "text": msg, "client_msg_id": msg, "model_source": map[string]any{}}
		inputCtx := ctx
		if directFirst && msg == "first" {
			delete(p, "client_msg_id")
			inputCtx = context.WithValue(ctx, logicalTransportKey{}, devicewire.NodeCall{MachineID: "server", Method: DeviceAssistantSend})
		}
		raw, _ := json.Marshal(p)
		if _, handled, err := s.logicalCall(inputCtx, "server", DeviceAssistantSend, raw); err != nil || !handled {
			t.Fatalf("%s input: handled=%v, %v", msg, handled, err)
		}
		c, err := d.LogicalConversation(ctx, "server", "side-chat")
		mustDo(t, err)
		mustDo(t, s.drainLogicalInput(ctx, d, c))
	}
}

func TestLogicalHandoffExecution(t *testing.T) {
	items := []proto.Item{{Role: "assistant", Kind: proto.KindText, Model: "model-alpha"}}
	c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 1}
	launcher, model := logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "primary-launcher"}, c, items)
	if launcher != "primary-launcher" || model != "model-alpha" {
		t.Fatalf("execution = (%q, %q), want (primary-launcher, model-alpha)", launcher, model)
	}
}

func TestLogicalSwitchHandoffPreviousSession(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const path = "/example/session.jsonl"
	for _, tc := range []struct {
		name, engine, session, native, path, target string
	}{
		{"local runtime alias", "claude", "wrapper", id, path, "local"},
		{"local without transcript", "codex", id, "", "", "local"},
		{"older node", "agy", "agy-" + id, "", "", "local"},
		{"other machine", "agy", "agy-" + id, id, path, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := logicalSummaryTestHandoff()
			h.Summary = "Earlier work"
			h.setPreviousSession(placeholderSegment("", 0, "local", tc.session, tc.engine+"|runtime:test", ""), tc.target, mainHandoff{NativeSessionID: tc.native, TranscriptPath: tc.path})
			raw, err := json.Marshal(boundLogicalHandoff(h))
			mustDo(t, err)
			var pending segmentHandoff
			mustDo(t, json.Unmarshal(raw, &pending))
			text := renderLogicalHandoff("en", pending.mainHandoff, "Continue")
			if !strings.Contains(text, "Earlier work") || !strings.Contains(text, "fake recent turn") || !strings.HasSuffix(strings.TrimSpace(text), "Continue") {
				t.Fatal(text)
			}
			if strings.Contains(text, "Previous session ("+tc.engine+"): "+id) != (tc.target == "local") ||
				strings.Contains(text, path) != (tc.target == "local" && tc.path != "") || strings.Contains(text, "Transcript:") != strings.Contains(text, path) {
				t.Fatal(text)
			}
		})
	}
}

// A leader's switch prepares the target, a new process, with its direction's current notes: notes saved while the
// source was idle, with no message since, reach the new segment on its prepared policy, and the first input after
// the switch keeps that policy. The notes in effect then name what the new process holds, so a later send does not
// restart it, and a preparation the node refuses puts back the notes the source still holds.
func TestLogicalPreparationCarriesCurrentDirectionNotes(t *testing.T) {
	const notes = "Report every measurement with its unit."
	setup := func(t *testing.T, carry assistantwire.SegmentCarry) (*Service, *fakeHub, *db.DB, *db.LogicalConversation) {
		t.Helper()
		s, f, d, _ := logicalPair(t, "codex", "codex")
		ctx := t.Context()
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle, Rev: 100})
		setSettings(t, s, func(cfg *Settings) { cfg.Leaders = append(cfg.Leaders, "side-chat") })
		s.directions.mu.Lock()
		s.directions.loaded = true
		s.directions.m = map[string]*direction{"side-chat": {MachineID: "server", Name: "Ops", By: directionByUser}}
		s.directions.mu.Unlock()
		s.originSet(ctx, "server", "side-chat", OriginUser, "", "")
		// Saved while the source runs its earlier policy, with no send since: that policy is still the one in effect.
		_, _, err := s.setDirectionNotes(ctx, "side-chat", notes, nil)
		mustDo(t, err)
		if got := notesInEffectOf(s, "side-chat"); got == nil || strings.Contains(*got, notes) {
			t.Fatalf("notes in effect before the switch: %v", got)
		}
		mustDo(t, d.ResolveConversationSwitch(ctx, "server", "side-chat", "operation", "rejected", ""))
		f.answerNode(DeviceAssistantHandoff, func(_ string, raw json.RawMessage) (any, error) {
			if carry == assistantwire.SegmentCarryNone || (carry == assistantwire.SegmentCarryReference && !strings.Contains(string(raw), `"reference_only":true`)) {
				t.Errorf("unexpected history read for %s: %s", carry, raw)
			}
			return mainHandoff{Summary: "saved summary", NativeSessionID: "previous-thread"}, nil
		})
		f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
			return segmentTarget{Registered: true, Engine: "codex", Prepare: true, SupervisionPolicy: true}, nil
		})
		_, err = s.beginLogicalSwitch(ctx, "server", "side-chat", logicalSwitchRequest{OperationID: "lead", ExpectedEpoch: 1, FreshSegment: true, Carry: carry})
		mustDo(t, err)
		c, err := d.LogicalConversation(ctx, "server", "side-chat")
		mustDo(t, err)
		return s, f, d, c
	}

	for _, carry := range []assistantwire.SegmentCarry{assistantwire.SegmentCarryReference, assistantwire.SegmentCarrySummary, assistantwire.SegmentCarryNone} {
		t.Run(string(carry), func(t *testing.T) {
			s, f, d, c := setup(t, carry)
			ctx := t.Context()
			todo, err := s.createTodo(ctx, "Choose herbs", "", "side-chat", "")
			mustDo(t, err)
			setSettings(t, s, func(cfg *Settings) { cfg.Notes = new("Use metric units.") })
			skills := newSkillsNode(f, "current")
			skills.sent = skills.digest // the node has lost a previously sent skill
			pinned := s.live.standing.Open("server", "side-chat", "")
			var prepared map[string]any
			f.answerNode("assistant.segment.prepare", func(_ string, raw json.RawMessage) (any, error) {
				_ = json.Unmarshal(raw, &prepared)
				return map[string]any{"session_id": "lead-target", "prepared": true}, nil
			})
			mustDo(t, s.advanceLogicalConversation(ctx, d, c))
			if !strings.Contains(s.prepared["server\x00"+s.assistantRel()].md, "Use metric units.") || skills.has != skills.digest || s.live.standing.Open("server", "side-chat", "") == pinned {
				t.Fatal("fresh segment missed owner instructions, skill files or the memory reset")
			}
			policy, _ := prepared["supervision_instructions"].(string)
			if got := notesInEffectOf(s, "side-chat"); got == nil || !strings.Contains(*got, notes) || !strings.Contains(policy, notes) {
				t.Fatalf("direction notes after preparation: %v, policy %q", got, policy)
			}
			f.setSessions("server", proto.Session{SessionID: "lead-target", Assistant: true, Agent: "codex", Status: proto.StatusIdle, Rev: 100})
			var policies []string
			f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
				var p map[string]any
				if err := json.Unmarshal(raw, &p); err != nil || p["session_id"] != "lead-target" {
					t.Fatalf("input did not reach the prepared target: %s (%v)", raw, err)
				}
				text := p["text"].(string)
				wantSummary, wantReference := carry == assistantwire.SegmentCarrySummary && len(policies) == 0, carry != assistantwire.SegmentCarryNone && len(policies) == 0
				if strings.Contains(text, "saved summary") != wantSummary || strings.Contains(text, "previous-thread") != wantReference || (!wantReference && text != "first" && text != "second") {
					t.Fatalf("unexpected handoff: %s", text)
				}
				policies = append(policies, p["supervision_instructions"].(string))
				return map[string]any{"session_id": p["session_id"]}, nil
			})
			sendPreparedTurns(t, s, d, false)
			c, err = d.LogicalConversation(ctx, "server", "side-chat")
			mustDo(t, err)
			if segments := visibleSegments(c); c.Epoch != 2 || len(segments) != 2 || segments[0].SessionID != "side-chat" || segments[1].SessionID != "lead-target" {
				t.Fatal(c)
			}
			if stored, ok := s.todoNow(todo.ID); !ok || stored.Origin != "side-chat" {
				t.Fatal("rotation moved the direction's to-do")
			}
			if len(policies) != 2 || policies[0] != policy || policies[1] != policy {
				t.Fatalf("inputs after the switch did not keep the prepared policy (a changed one restarts the process): %d sends", len(policies))
			}
		})
	}
	t.Run("refused preparation", func(t *testing.T) {
		s, f, d, c := setup(t, assistantwire.SegmentCarrySummary)
		before := notesInEffectOf(s, "side-chat")
		f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: assistantwire.CodeAssistantStartFailed, Message: "start failed", Data: json.RawMessage(`{"delivered":"none"}`)}
		})
		_ = s.advanceLogicalConversation(t.Context(), d, c)
		if got := notesInEffectOf(s, "side-chat"); got == nil || *got != *before {
			t.Fatalf("a refused preparation kept its notes as the source's: %v, want %q", got, *before)
		}
	})
}

func notesInEffectOf(s *Service, id string) *string {
	s.directions.mu.Lock()
	defer s.directions.mu.Unlock()
	if d := s.directions.m[id]; d != nil && d.NotesInEffect != nil {
		v := *d.NotesInEffect
		return &v
	}
	return nil
}
