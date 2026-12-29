//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/background/backgroundtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func failIf(t *testing.T, bad bool, format string, args ...any) {
	t.Helper()
	if bad {
		t.Fatalf(format, args...)
	}
}
func cardAnswerMap(ix proto.Interaction, allow bool) map[string]any {
	return map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": allow}
}
func mustJSONAnswer(t *testing.T, s *Service, self string, args map[string]any) {
	t.Helper()
	requireSupervisionOK(t, supervisionEditError(runJSON(t, s, self, "interaction_answer", args)))
}
func mustRejectAnswer(t *testing.T, s *Service, self string, args map[string]any, msg string) {
	t.Helper()
	if _, err := runJSON(t, s, self, "interaction_answer", args); err == nil {
		t.Fatal(msg)
	}
}
func unattendedSess(id string, status string) proto.Session {
	return proto.Session{SessionID: id, MachineID: "server", Cwd: assistantHome, Assistant: true, Status: status}
}
func goneCardHead(t *testing.T, e *routeEnv, ix proto.Interaction) relayMsg {
	h := boundGoneCardMsg(t, e, ix.ID)
	h.Tool, h.From, h.Internal = cardAgentPermission, cardAgentPermission, true
	return h
}
func resetOriginsCache(e *routeEnv) {
	e.s.origins.mu.Lock()
	e.s.origins.loaded, e.s.origins.m = false, nil
	e.s.origins.mu.Unlock()
}
func failingStartNode(counter *atomic.Int32) func(string, json.RawMessage) (any, error) {
	return func(string, json.RawMessage) (any, error) {
		counter.Add(1)
		return nil, errors.New("start background failed")
	}
}
func seedHealthyBackgroundReviewer(t *testing.T, e *routeEnv, id string) {
	t.Helper()
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = id, "server" })
	bg := unattendedSess(id, proto.StatusIdle)
	e.f.mu.Lock()
	e.f.known[id] = true
	all := slices.Concat(e.f.sessions["server"], []proto.Session{bg})
	e.f.mu.Unlock()
	e.listed("server", all...)
}
func TestUnattendedAssistantPermissionRoutesAndAnswers(t *testing.T) {
	for _, origin := range []string{OriginTask, OriginInbox, OriginSpawned, OriginExtension, "schedule-book", "scheduled-side-chat", "persisted-origin", "supervised-task"} {
		t.Run(origin, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, "")
			ctx := context.Background()
			to := "conv1"
			switch origin {
			case "schedule-book":
				sc := e.s.schedule().LoadSchedule(ctx)
				sc.Mu.Lock()
				sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", Title: "Daily report", Prompt: "inspect status", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, RunMachineID: "server", RunSessionID: ix.SessionID})
				sc.Mu.Unlock()
			case "scheduled-side-chat":
				e.s.originSet(ctx, "server", ix.SessionID, OriginUser, "", "")
				sc := e.s.schedule().LoadSchedule(ctx)
				sc.Mu.Lock()
				sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", Title: "Daily report", Prompt: "inspect status", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true, MachineID: "server", SessionID: ix.SessionID})
				sc.Mu.Unlock()
			case "persisted-origin":
				e.s.originSet(ctx, "server", ix.SessionID, OriginTask, "task_example", "")
				resetOriginsCache(e)
			case "supervised-task":
				e.s.originSet(ctx, "server", ix.SessionID, OriginTask, "task_example", "")
				mustDo(t, e.s.linkTodoAgent(ctx, e.todo.ID, "server", ix.SessionID, "Daily report", assistantHome, "claude"))
				to = "lead1"
			default:
				e.s.originSet(ctx, "server", ix.SessionID, origin, "task_example", "")
			}
			if origin == OriginInbox {
				seedHealthyBackgroundReviewer(t, e, "bg1")
				to = "bg1"
			}
			e.f.mu.Lock()
			switch origin {
			case OriginInbox:
				e.f.items[0].Source = nil
				e.f.items[0].Text = prompts.RenderInboxHandoffNote(prompts.InboxHandoffNote{Language: "English", ID: "example", Title: "Report", Note: "New information"})
			case OriginSpawned:
				e.f.items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv1"}
			case OriginExtension:
				e.f.items[0].Source = &proto.MessageSource{Kind: proto.SourceExtension}
			}
			e.f.mu.Unlock()
			done := e.raise(ix)
			failIf(t, e.pushesOf(ix.ID) != 0, "unattended permission pushed to owner %d times", e.pushesOf(ix.ID))
			e.noticeWith(to, "interaction_id="+ix.ID)
			shown := e.lastShown(ix.ID)
			failIf(t, !shown.Delegating || !shown.ExpiresAt.Equal(ix.ExpiresAt), "unattended card lost reviewer or original expiry: %+v", shown)
			e.s.askTick(ix.CreatedAt.Add(40 * time.Minute))
			failIf(t, !e.lastShown(ix.ID).Delegating, "unattended card became owner work when the standalone hold elapsed")
			args := cardAnswerMap(ix, true)
			args["reason"] = "Reviewed the read-only investigation"
			mustRejectAnswer(t, e.s, ix.SessionID, args, "source approved its own permission")
			if _, pending := e.s.pendingIx(ix.ID); !pending {
				t.Fatal("source self-approval resolved the card")
			}
			if to == "conv1" {
				mustRejectAnswer(t, e.s, "lead1", args, "unrelated leader approved the permission")
			}
			if origin == OriginInbox {
				mustRejectAnswer(t, e.s, "lead1", args, "unauthorized lead1 approved the Inbox card")
				wrongMachine := maps.Clone(args)
				wrongMachine["machine"] = "other-machine"
				mustRejectAnswer(t, e.s, "bg1", wrongMachine, "wrong-machine reviewer answered the Inbox card")
			}
			args["session_id"] = "wrong-source"
			mustRejectAnswer(t, e.s, to, args, "reviewer answered with a mismatched source")
			if _, pending := e.s.pendingIx(ix.ID); !pending {
				t.Fatal("wrong-source answer resolved the card")
			}
			args["session_id"] = ix.SessionID
			mustJSONAnswer(t, e.s, to, args)
			got := answerOf(t, done)
			failIf(t, got.Allow == nil || !*got.Allow || got.AnsweredBy != proto.AnsweredByAssistant || got.UserAllowed() || e.pushesOf(ix.ID) != 0, "reviewer's answer lost authority or pushed to owner: %+v", got)
		})
	}
}
func TestUnattendedPermissionRestoresAndExpiresWithoutOwner(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	e.supervisorState(proto.StatusWorking, proto.StatusIdle)
	done := e.raise(ix)
	var old relayMsg
	waitFor(t, "unattended wake queued", func() bool {
		for _, msg := range queuedRelays(e.s, "conv1") {
			if msg.Card == ix.ID {
				old = msg
				return true
			}
		}
		return false
	})
	if _, ok := e.s.fleet.cards.Unroute(ix); !ok { // as the next manager reads it back: with nobody
		t.Fatal("the routed card is not pending")
	}
	resetOriginsCache(e)
	failIf(t, !e.s.restoreRoute(context.Background(), ix), "unattended permission lost its route after restart")
	_, obsolete := e.s.fleet.cards.Woken(old.wake("conv1"), time.Now())
	failIf(t, obsolete, "obsolete wake still owns the restored card")
	mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}))
	got := answerOf(t, done)
	failIf(t, got.Allow != nil || got.Outcome() != proto.OutcomeExpired || e.pushesOf(ix.ID) != 0, "expiry authorized or pushed: %+v", got)
}
func TestUnattendedPermissionWithoutReviewerClosesUnanswered(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "", nil })
	got, err := e.s.waitInteraction(context.Background(), ix)
	failIf(t, err != nil || got.Allow != nil || !got.Dismiss || e.pushesOf(ix.ID) != 0, "no-reviewer result = %+v, %v, pushes=%d", got, err, e.pushesOf(ix.ID))
}
func TestScheduledConversationOwnerTurnKeepsImmediateApproval(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "later owner turn", true: "owner joins scheduled turn"}[queued], func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			sc := e.s.schedule().LoadSchedule(context.Background())
			sc.Mu.Lock()
			sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", RunMachineID: "server", RunSessionID: ix.SessionID})
			sc.Mu.Unlock()
			e.f.mu.Lock()
			e.f.items = append(e.f.items, proto.Item{ID: "allow-attribution", Role: "user", Kind: proto.KindText, Queued: true, Source: &proto.MessageSource{Kind: proto.SourceNotice}},
				proto.Item{ID: "owner-input", ClientMsgID: "owner-message", Role: "user", Kind: proto.KindText, Text: "Please investigate this with me", Queued: queued})
			e.f.mu.Unlock()
			resetOriginsCache(e)
			done := e.raise(ix)
			waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
			e.settle()
			failIf(t, e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0, "historical routine binding captured or pushed the owner turn: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			mustRejectAnswer(t, e.s, "conv1", cardAnswerMap(ix, true), "main answered the owner's current turn")
			allow := true
			mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}))
			answerOf(t, done)
			e.f.mu.Lock()
			e.f.items = e.f.items[:1]
			e.f.mu.Unlock()
			ix.ID = "ix_next_scheduled_round"
			done = e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			deny := cardAnswerMap(ix, false)
			deny["reason"] = "Use a simpler diagnostic command"
			mustJSONAnswer(t, e.s, "conv1", deny)
			got := answerOf(t, done)
			failIf(t, got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant || e.pushesOf(ix.ID) != 0, "next scheduled round did not retain the reviewer's denial: %+v", got)
		})
	}
}
func TestUnattendedPermissionMissingCurrentTurnClosesUnanswered(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	e.f.setItems()
	got, err := e.s.waitInteraction(context.Background(), ix)
	failIf(t, err != nil || got.Allow != nil || !got.Dismiss || e.pushesOf(ix.ID) != 0, "missing-turn result = %+v, %v, pushes=%d", got, err, e.pushesOf(ix.ID))
}
func TestUnattendedReviewerCannotAllowWithoutCurrentInput(t *testing.T) {
	for _, missing := range []string{"read-failed", "empty", "no-input", "unmarked-input"} {
		t.Run(missing, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			done := e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			e.f.mu.Lock()
			switch missing {
			case "read-failed":
				e.f.itemsFail = 100
			case "empty":
				e.f.items = nil
			case "no-input":
				e.f.items = []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "Inspecting status"}}
			case "unmarked-input":
				e.f.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Inspecting status"}}
			}
			e.f.mu.Unlock()
			args := cardAnswerMap(ix, true)
			mustRejectAnswer(t, e.s, "conv1", args, "reviewer approved after current input became unavailable")
			_, pending := e.s.pendingIx(ix.ID)
			failIf(t, !pending, "failed proof resolved the pending permission")
			select {
			case got := <-done:
				t.Fatalf("failed proof completed a permission: %+v", got)
			default:
			}
			args["allow"], args["reason"] = false, "Cannot verify the current input"
			mustJSONAnswer(t, e.s, "conv1", args)
			got := answerOf(t, done)
			failIf(t, got.Allow == nil || *got.Allow || got.UserAllowed() || got.AnsweredBy != proto.AnsweredByAssistant || e.pushesOf(ix.ID) != 0, "missing proof became authorization or owner work: %+v", got)
		})
	}
}
func TestInteractiveAssistantPermissionStillBelongsToOwner(t *testing.T) {
	for _, origin := range []string{"", OriginUser, OriginChannel, OriginLarkAgent, "unknown", "other-machine"} {
		t.Run(origin, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, origin)
			if origin == "other-machine" {
				e.s.originSet(context.Background(), "mac", ix.SessionID, OriginTask, "task_elsewhere", "")
			}
			done := e.raise(ix)
			waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
			e.settle()
			failIf(t, e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0, "interactive side-chat behavior changed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			mustRejectAnswer(t, e.s, "conv1", cardAnswerMap(ix, true), "main answered the owner's interactive approval")
			allow := true
			mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}))
			answerOf(t, done)
		})
	}
}
func TestUnattendedPermissionPreservesOwnerBoundaries(t *testing.T) {
	for _, boundary := range []string{"secret", "form", "outward", "spending", "delete", "private"} {
		t.Run(boundary, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			switch boundary {
			case "secret":
				ix.Secret = true
			case "form":
				ix.Fields = []proto.Field{{Key: "account", Label: "Account"}}
			case "outward":
				ix.OutwardWrite = true
			case "spending":
				ix.DecisionClass = proto.DecisionMoney
			case "delete":
				ix.ToolInput, _ = json.Marshal(map[string]string{"command": "delete user records permanently"}) // #38030: structured command, not Summary
			case "private":
				ix.Private = true
			}
			done := e.raise(ix)
			wantPushes := 1
			if ix.Private {
				wantPushes = 0
			}
			if wantPushes > 0 {
				waitFor(t, "owner boundary card pushed", func() bool { return e.pushesOf(ix.ID) == wantPushes })
			}
			failIf(t, e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != wantPushes, "owner boundary changed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			mustRejectAnswer(t, e.s, "conv1", cardAnswerMap(ix, true), "reviewer approved an owner-only card")
			mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}))
			answerOf(t, done)
		})
	}
}
func TestUnattendedInboxTurn1AndHandlingNotePermissionsRoute(t *testing.T) {
	turn1Prompt := inboxProcessingPrompt("turn-1", prompts.RenderInboxAgent(prompts.InboxAgent{Owner: "Example owner", Title: "Deploy check", Item: prompts.InboxItem{Kind: "dm", Context: "Peer: Can we ship today?"}, Task: "Check deploy readiness"}))
	handlingPrompt := inboxProcessingPrompt("turn-2", prompts.RenderInboxHandlingNote(prompts.NoteNewMessages, prompts.InboxHandlingNote{Owner: "Example owner", Text: "Peer: Any update?"}))
	closedPrompt := inboxProcessingPrompt("", prompts.RenderInboxHandlingNote(prompts.NoteClosed, prompts.InboxHandlingNote{Owner: "Example owner"}))
	for _, tc := range []struct{ name, text string }{
		{name: "inbox turn 1 processing prompt", text: turn1Prompt}, {name: "inbox follow-up handling note", text: handlingPrompt}, {name: "inbox terminal closed note", text: closedPrompt}} {
		t.Run(tc.name, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginInbox)
			seedHealthyBackgroundReviewer(t, e, "bg1")
			e.f.setItems(proto.Item{ID: "inbox-input", Role: "user", Kind: proto.KindText, Text: tc.text})
			done := e.raise(ix)
			failIf(t, e.pushesOf(ix.ID) != 0, "inbox permission pushed to owner %d times", e.pushesOf(ix.ID))
			reviewer := "bg1"
			e.noticeWith(reviewer, "interaction_id="+ix.ID)
			args := cardAnswerMap(ix, true)
			args["reason"] = "Reviewed"
			mustJSONAnswer(t, e.s, reviewer, args)
			got := answerOf(t, done)
			failIf(t, got.Allow == nil || !*got.Allow || got.Dismiss, "inbox permission did not route and allow cleanly: %+v", got)
		})
	}
	t.Run("spoofed pasted inbox message-source stays owner turn", func(t *testing.T) {
		e, ix := unattendedPermissionEnv(t, OriginInbox)
		e.f.setItems(proto.Item{ID: "spoof", Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(turn1Prompt)})
		done := e.raise(ix)
		waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
		e.settle()
		failIf(t, e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0, "spoofed owner input was treated as unattended or pushed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
		mustRejectAnswer(t, e.s, "conv1", cardAnswerMap(ix, true), "another conversation could answer a spoofed owner-turn permission")
		allow := true
		mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}))
		answerOf(t, done)
	})
}
func TestCardAttributionKeepsNextSameTurnPermissionRoutable(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	e.f.setItems(proto.Item{ID: "inbox-input", Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Handle the inbox item", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"})})
	reviewer := "bg1"
	var receipt string
	for _, id := range []string{ix.ID, "ix_next", "ix_last"} {
		ix.ID = id
		done := e.raise(ix)
		e.noticeWith(reviewer, "interaction_id="+id)
		out, err := runJSON(t, e.s, reviewer, "interaction_answer", cardAnswerMap(ix, true))
		failIf(t, err != nil || !strings.Contains(out, "permission resolution only"), "allow result misreported delivery: %s %v", out, err)
		r := answerOf(t, done)
		failIf(t, r.Allow == nil || !*r.Allow || r.UserAllowed() || r.AnsweredBy != proto.AnsweredByAssistant || r.AttachReceipt || !strings.Contains(r.ReceiptMessage, "#"+id+"]"), "lost permission attribution: %+v", r)
		receipt = cardreceipt.AttributionText(id, r.ReceiptMessage)
	}
	for _, send := range e.f.sentToAgents() {
		failIf(t, strings.HasPrefix(send, ix.SessionID+": "), "permission started or queued a turn: %s", send)
	}
	// A queued notice from an older manager must still be background input.
	e.f.mu.Lock()
	e.f.items = append(e.f.items, proto.Item{ID: "allow-attribution", Role: "user", Kind: proto.KindText, Text: receipt, Queued: true})
	e.f.mu.Unlock()
	in := e.s.permissionTurnInput(context.Background(), ix)
	failIf(t, in.err != nil || in.owner, "turn after attribution: owner=%v err=%v, want background", in.owner, in.err)
	ix.ID = "ix_second_same_turn"
	second := e.raise(ix)
	e.noticeWith(reviewer, "interaction_id="+ix.ID)
	failIf(t, e.pushesOf(ix.ID) != 0, "second same-turn permission pushed to owner %d times", e.pushesOf(ix.ID))
	answer := cardAnswerMap(ix, false)
	answer["reason"] = "Use a narrower command"
	mustJSONAnswer(t, e.s, reviewer, answer)
	got := answerOf(t, second)
	failIf(t, got.Allow == nil || *got.Allow || got.Dismiss || got.UserDenied() || got.Message != answer["reason"] || !strings.Contains(got.ReceiptMessage, got.Message), "lost reviewer denial: %+v", got)
	src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: receipt})
	failIf(t, src == nil || src.Kind != proto.SourceNotice || src.OwnerSubscribed, "attribution provenance = %+v, want a non-owner notice", src)
}
func TestUnattendedPermissionBypassesStaleEmptyHistoryCache(t *testing.T) {
	ctx := context.Background()
	st := newMemHistoryStore()
	e := newRouteEnv(t, st, true)
	const agySid = "agy-11111111-1111-1111-1111-111111111111"
	agy := unattendedSess(agySid, proto.StatusWorking)
	agy.Rev = 1 // Antigravity Turn 1 keeps rev=1 after an empty rev=1 snapshot was cached in Postgres.
	convs := []proto.Session{unattendedSess("conv1", proto.StatusIdle), unattendedSess("lead1", proto.StatusIdle), agy}
	e.f.known[agySid] = true
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)
	mustDo(t, st.PutConversationPage(ctx, db.ConversationPage{MachineID: "server", SessionID: agySid, History: "agy:stale:1", Revision: 1, FromSeq: 0, ThroughSeq: 0, Tail: true, Items: nil}))
	e.s.originSet(ctx, "server", agySid, OriginTask, "task_agy", "")
	e.f.setItems(proto.Item{ID: "1@live", Seq: 1, Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Inspect service health", &proto.MessageSource{Kind: proto.SourcePatrol})})
	cached, ok := e.s.lastTurnItems(ctx, "server", agySid)
	failIf(t, !ok || len(cached) != 0, "expected stale rev=1 cache to return empty items, got ok=%v len=%d", ok, len(cached))
	ix := askPermission("ix_agy_turn1_live", agySid)
	ix.MachineID, ix.SessionTitle = "server", "assistant"
	ix.ToolInput, _ = json.Marshal(map[string]string{"command": unattendedCommand})
	done := e.raise(ix)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	failIf(t, e.pushesOf(ix.ID) != 0, "unattended agy Turn 1 permission pushed to owner %d times", e.pushesOf(ix.ID))
	args := cardAnswerMap(ix, true)
	args["reason"] = "Reviewed"
	mustJSONAnswer(t, e.s, "conv1", args)
	got := answerOf(t, done)
	failIf(t, got.Allow == nil || !*got.Allow || got.Dismiss, "unattended agy Turn 1 permission failed: %+v", got)
	e.f.setItems()
	ixEmpty := askPermission("ix_agy_turn1_truly_empty", agySid)
	ixEmpty.MachineID, ixEmpty.SessionTitle = "server", "assistant"
	ixEmpty.ToolInput, _ = json.Marshal(map[string]string{"command": unattendedCommand})
	emptyRes, err := e.s.waitInteraction(ctx, ixEmpty)
	failIf(t, err != nil || !emptyRes.Dismiss || emptyRes.Reason != "internal_turn_unavailable" || emptyRes.Allow != nil, "genuinely empty live turn did not fail closed: %+v err=%v", emptyRes, err)
}
func TestInboxGoneReviewerFallsBackToMain(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	done := e.raise(ix)
	e.noticeWith("bg1", "interaction_id="+ix.ID)
	msg := boundGoneCardMsg(t, e, ix.ID)
	out := fallbackGone(e, "bg1", msg)
	failIf(t, !out.committed || out.dst != "conv1" || out.machine != "server", "gone bg1 reviewer did not fall back to Main: %+v", out)
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "route target after fallback = %q, want conv1", goneRouteAt(e, ix.ID))
	failIf(t, !slices.ContainsFunc(queuedRelays(e.s, "conv1"), func(m relayMsg) bool { return m.Card == ix.ID }), "fallback did not durable-queue the card relay to Main")
	mustJSONAnswer(t, e.s, "conv1", cardAnswerMap(ix, true))
	got := answerOf(t, done)
	failIf(t, got.Allow == nil || !*got.Allow, "fallback card answer not delivered: %+v", got)
}
func boundGoneCardMsg(t *testing.T, e *routeEnv, cardID string) relayMsg {
	t.Helper()
	v, _ := e.s.fleet.cards.View(cardID)
	if !v.Routed() {
		return relayMsg{Card: cardID}
	}
	held, _ := cardbooktest.RungHeld(t, &e.s.fleet.cards, cardID) // the reviewer is the card's first rung: it was routed when it was held
	return relayMsg{Card: cardID, At: held, CardCreatedAt: v.Ix().CreatedAt, CardRouted: true}
}

// fallbackGone is the fallback of a relay whose reviewer goneID was not found on the server.
func fallbackGone(e *routeEnv, goneID string, msg relayMsg) goneFallbackOutcome {
	return e.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "server", goneID, msg)
}
func TestInboxGoneReviewerFallbackGuards(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	e.raise(ix)
	bound := boundGoneCardMsg(t, e, ix.ID)
	unmoved := func(what string) {
		t.Helper()
		failIf(t, goneRouteAt(e, ix.ID) != "bg1", "%s moved the card to %q", what, goneRouteAt(e, ix.ID))
		failIf(t, len(queuedRelays(e.s, "conv1")) != 0, "%s queued a relay to Main: %+v", what, queuedRelays(e.s, "conv1"))
	}
	// The relay of a reviewer the card does not wait with follows the card, and moves it nowhere.
	out := fallbackGone(e, "other", bound)
	failIf(t, !out.committed || out.dst != "bg1", "a relay for a different reviewer: %+v, want it with the card's own", out)
	unmoved("a relay for a different reviewer")
	out = fallbackGone(e, "bg1", relayMsg{Card: "missing", At: bound.At})
	failIf(t, out != goneFallbackOutcome{terminal: true}, "a missing card's relay: %+v, want it retired", out)
	unmoved("a missing card's relay")
	stale := bound
	stale.At = bound.At.Add(-time.Hour)
	out = fallbackGone(e, "bg1", stale)
	failIf(t, out != goneFallbackOutcome{}, "fallback accepted a stale relay occurrence: %+v", out)
	unmoved("a stale relay")
	newer := bound
	newer.CardCreatedAt = bound.CardCreatedAt.Add(-time.Second) // left from an earlier card under the ID
	out = fallbackGone(e, "bg1", newer)
	failIf(t, out != goneFallbackOutcome{}, "fallback accepted an earlier card's relay: %+v", out)
	unmoved("an earlier card's relay")
}
func TestInboxStandaloneLazilyStartsBackground(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	ctx := context.Background()
	to, home := e.s.internalReviewer(ctx, ix)
	failIf(t, to == "" || to == "conv1" || to == ix.SessionID || home != "server", "lazy internalReviewer = (%q,%q), want a fresh background reviewer", to, home)
	failIf(t, len(conversationStarts(e.f)) != 1, "lazy start count = %d, want 1", len(conversationStarts(e.f)))
	failIf(t, e.s.settings(ctx).BackgroundSupervisor != to, "registered background = %q, want %q", e.s.settings(ctx).BackgroundSupervisor, to)
}
func TestBackgroundStartFailureMergedAndCooled(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	var starts atomic.Int32
	e.f.answerNode(DeviceAssistantSend, failingStartNode(&starts))
	oldCooldown := backgroundStartCooldown
	backgroundStartCooldown = time.Hour
	t.Cleanup(func() { backgroundStartCooldown = oldCooldown })
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, results[i] = e.s.resolveBackgroundReviewer(context.Background(), "conv1")
		}(i)
	}
	close(start)
	wg.Wait()
	failIf(t, int(starts.Load()) != 1, "concurrent failing starts = %d, want exactly 1", starts.Load())
	for i, ok := range results {
		failIf(t, ok, "caller %d resolved a reviewer despite the start failure", i)
	}
	_, _, cooledOK := e.s.resolveBackgroundReviewer(context.Background(), "conv1")
	failIf(t, cooledOK, "cooldown should keep failing closed")
	failIf(t, int(starts.Load()) != 1, "cooldown allowed another start: %d", starts.Load())
}
func TestDrainCardRelaySessionNotFoundRepointsToMain(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	done := e.raise(ix)
	e.noticeWith("bg1", "interaction_id="+ix.ID)
	waitFor(t, "initial bg1 drain finished", func() bool { return drainFinished(e.s, "bg1") })
	enteredMain, releaseMain := make(chan struct{}, 1), make(chan struct{})
	var mainOnce sync.Once
	e.f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "bg1" {
			return nil, &rpc.Error{Code: "session_not_found", Message: "gone"}
		}
		if p.SessionID == "conv1" {
			mainOnce.Do(func() { close(enteredMain) })
			<-releaseMain // hold the Main relay in flight so its queue head is observable
		}
		return map[string]any{"session_id": p.SessionID}, nil
	})
	msg := goneCardHead(t, e, ix)
	requireSupervisionOK(t, supervisionEditError(e.s.queueRelayDurable("bg1", msg)))
	e.s.drainRelays("server", []proto.Session{unattendedSess("bg1", proto.StatusIdle)})
	waitFor(t, "route repointed to Main", func() bool { return goneRouteAt(e, ix.ID) == "conv1" })
	waitFor(t, "Main relay durably queued", func() bool {
		return slices.ContainsFunc(queuedRelays(e.s, "conv1"), func(m relayMsg) bool { return m.Card == ix.ID })
	})
	waitSignal(t, enteredMain, "Main relay dispatch after fallback")
	close(releaseMain)
	mustJSONAnswer(t, e.s, "conv1", cardAnswerMap(ix, true))
	got := answerOf(t, done)
	failIf(t, got.Allow == nil || !*got.Allow, "fallback card answer not delivered: %+v", got)
}
func seedGoneRoute(e *routeEnv, ix proto.Interaction, now time.Time) {
	pendCard(e.s, cardbooktest.Card{Ix: ix, Route: cardbooktest.ReviewedBy("", "server", "bg1", 0, now)})
}
func goneRouteAt(e *routeEnv, id string) string {
	return cardbooktest.RungOf(&e.s.fleet.cards, id)
}
func replacingCount(s *Service, id string) int {
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	return s.relays.replacing[id] + s.relays.drainHolds[id]
}

type routeGate struct {
	entered, release chan struct{}
	enter, openOnce  sync.Once
}

func newRouteGate() *routeGate {
	return &routeGate{entered: make(chan struct{}), release: make(chan struct{})}
}
func (g *routeGate) wait() { g.enter.Do(func() { close(g.entered) }); <-g.release }
func (g *routeGate) open() { g.openOnce.Do(func() { close(g.release) }) }
func installGate(t *testing.T, hook *func()) *routeGate {
	t.Helper()
	g := newRouteGate()
	old := *hook
	*hook = g.wait
	t.Cleanup(func() { *hook = old; g.open() })
	return g
}
func goneMigrationEnv(t *testing.T) (*routeEnv, proto.Interaction, relayMsg, time.Time) {
	t.Helper()
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	now := time.Now().UTC()
	seedGoneRoute(e, ix, now)
	e.listed("server", unattendedSess("conv1", proto.StatusWorking), unattendedSess("bg1", proto.StatusIdle))
	return e, ix, goneCardHead(t, e, ix), now
}
func setBg1Draining(t testing.TB, e *routeEnv, head relayMsg, extra ...relayMsg) {
	t.Helper()
	b := &e.s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	failSupervisionIf(t, !e.s.relayLocked(context.Background()), "relay book did not load")
	b.st.Queue["bg1"] = append([]relayMsg{head}, extra...)
	markSending(b, "bg1")
	t.Cleanup(func() { b.mu.Lock(); defer b.mu.Unlock(); b.sending.Release("bg1") })
}
func runBgLost(e *routeEnv) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
		close(done)
	}()
	return done
}
func queueHasCard(s *Service, id, card string, at ...time.Time) bool {
	return slices.ContainsFunc(queuedRelays(s, id), func(m relayMsg) bool {
		if m.Card != card {
			return false
		}
		return len(at) == 0 || at[0].IsZero() || m.At.Equal(at[0])
	})
}
func TestBackgroundLostGoneRouteCoordination(t *testing.T) {
	now := time.Now().UTC()
	list := []proto.Session{unattendedSess("conv1", proto.StatusWorking), unattendedSess("lead1", proto.StatusIdle), unattendedSess("scheduled-run", proto.StatusWorking)}
	mainEnv := newRouteEnv(t, nil, true)
	mainIx := askPermission("ix_main_origin_bg", "conv1")
	mainIx.MachineID, mainIx.CreatedAt = "server", now
	seedGoneRoute(mainEnv, mainIx, now)
	moved := mainEnv.s.syncGoneBackgroundCardRoutes("bg1", "conv1", cardbook.Stay{})
	failIf(t, moved != 0 || goneRouteAt(mainEnv, mainIx.ID) != "bg1", "main-origin route moved: moved=%d at=%q", moved, goneRouteAt(mainEnv, mainIx.ID))
	for _, drain := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle sync first", true: "draining head deferred"}[drain], func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginInbox)
			seedHealthyBackgroundReviewer(t, e, "bg1")
			seedGoneRoute(e, ix, now)
			e.listed("server", list...)
			head := goneCardHead(t, e, ix)
			waiting := relayMsg{From: "bg1", Tool: "conversation_send", Text: "behind", At: now}
			if drain {
				setBg1Draining(t, e, head, waiting)
			} else {
				b := &e.s.relays
				b.mu.Lock()
				if !e.s.relayLocked(context.Background()) {
					b.mu.Unlock()
					t.Fatal("relay book did not load")
				}
				b.st.Queue["bg1"] = []relayMsg{head}
				b.mu.Unlock()
			}
			e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
			if drain {
				q := queuedRelays(e.s, "bg1")
				failIf(t, len(q) != 1 || q[0].Card != ix.ID, "draining head not deferred: %+v", q)
				failIf(t, goneRouteAt(e, ix.ID) != "bg1" || !fallbackGone(e, "bg1", head).committed, "deferred head not held then fallback-repointed: at=%q", goneRouteAt(e, ix.ID))
			}
			failIf(t, goneRouteAt(e, ix.ID) != "conv1", "route=%q want conv1", goneRouteAt(e, ix.ID))
			_, machine := cardbooktest.RungHeld(t, &e.s.fleet.cards, ix.ID)
			failIf(t, machine != "server", "machine=%q want server", machine)
			failIf(t, !slices.ContainsFunc(queuedRelays(e.s, "conv1"), func(m relayMsg) bool { return m.Card == ix.ID }), "Main lacks the card replacement relay")
			if !drain {
				_, staleOK := e.s.fleet.cards.Woken(head.wake("conv1"), time.Now())
				failIf(t, !staleOK, "migrated relay stale against synced route")
			}
		})
	}
}
func TestCardRouteDecisionSessionErrorUnknown(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	e.d.setSessions("server", nil)
	e.d.mu.Lock()
	e.d.machines["server"].call = func(method string, _ json.RawMessage) (any, error) {
		if method == devicewire.MethodSessionsExists {
			return nil, errors.New("probe down")
		}
		return map[string]any{}, nil
	}
	e.d.mu.Unlock()
	d := e.s.cardRouteDecisionFor(context.Background(), ix)
	failIf(t, d.ownership != cardpolicy.OwnershipUnknown || d.standalone || d.queryErr == nil, "decision=%+v want Unknown/non-standalone/err", d)
	to, _ := e.s.internalReviewerFor(context.Background(), ix, d)
	failIf(t, to != "conv1", "reviewer=%q want conv1", to)
}

// The card's move and its replacement relay are one commit: the relay lock is taken before the cards' lock and held over
// both, so a concurrent drain of Main sees neither, or both.
func TestFallbackHidesReplacementUntilRouteSwitch(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	seedGoneRoute(e, ix, time.Now().UTC())
	head := goneCardHead(t, e, ix)
	gate := installGate(t, &goneCurrentDecisionHook)
	done, drained := make(chan goneFallbackOutcome, 1), make(chan struct{})
	go func() { done <- fallbackGone(e, "bg1", head) }()
	<-gate.entered
	looked := false
	e.s.fleet.cards.Untold("", func(proto.Interaction) bool { // the cards' lock is held while this runs
		looked = true
		gate.open()
		waitFor(t, "the fallback to reach the cards", func() bool {
			return slices.ContainsFunc(goroutineStacks(), func(st string) bool { return strings.Contains(st, "cardbook.(*Book).TakeOver(") })
		})
		if e.s.relays.mu.TryLock() {
			e.s.relays.mu.Unlock()
			t.Fatal("the fallback waits for the cards without the relay lock: a drain could come in between")
		}
		go func() {
			e.s.drainRelays("server", []proto.Session{unattendedSess("conv1", proto.StatusIdle)})
			close(drained)
		}()
		return false
	}, nil)
	failIf(t, !looked, "the card was not pending")
	out := <-done
	failIf(t, !out.committed || out.dst != "conv1", "fallback did not complete after the cards' lock was free: %+v", out)
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "final route=%q want conv1", goneRouteAt(e, ix.ID))
	waitSignal(t, drained, "the concurrent Main drain")
	waitFor(t, "the replacement with Main, queued or delivered", func() bool {
		return queueHasCard(e.s, "conv1", ix.ID) || slices.ContainsFunc(e.f.noticesTo("conv1"), func(n string) bool { return strings.Contains(n, ix.ID) })
	})
}
func TestBackgroundLostReservesSourceDrainAcrossSync(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	seedGoneRoute(e, ix, time.Now().UTC())
	head := goneCardHead(t, e, ix)
	setBg1Draining(t, e, head)
	gate := installGate(t, &goneSyncRoutesHook)
	done := make(chan struct{})
	go func() {
		e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
		close(done)
	}()
	<-gate.entered
	failIf(t, replacingCount(e.s, "bg1") <= 0, "source drain reservation not held during route sync")
	e.s.drainRelays("server", []proto.Session{unattendedSess("bg1", proto.StatusIdle)})
	q := queuedRelays(e.s, "bg1")
	failIf(t, len(q) != 1 || q[0].Card != ix.ID, "new drain disturbed deferred head: %+v", q)
	gate.open()
	<-done
}
func TestReserveDrainRefcountOverlap(t *testing.T) {
	b := &relayBook{}
	count := func() int { b.mu.Lock(); defer b.mu.Unlock(); return b.drainHolds["conv1"] }
	rels := make([]func(), 8)
	for i := range rels {
		rels[i] = b.reserveDrain("conv1") // each concurrent fallback A/B holds one ref
	}
	failIf(t, count() != len(rels), "held count=%d want %d", count(), len(rels))
	rels[0]() // A releases while B.. hold: stay reserved
	failIf(t, count() != len(rels)-1 || !b.replacingLocked("conv1"), "A release unblocked early")
	var wg sync.WaitGroup
	for _, r := range rels[1:] {
		wg.Add(1)
		go func(r func()) { defer wg.Done(); r() }(r)
	}
	wg.Wait()
	failIf(t, b.replacingLocked("conv1") || count() != 0, "final release did not clear")
	rels[0]() // once-guarded duplicate release must not decrement below zero or resurrect
	failIf(t, b.replacingLocked("conv1"), "duplicate release resurrected")
}

// A transient fallback reserve blocks selection but must not be concrete retirement evidence for the backstop sweep.
func TestTransientDrainHoldNotRetirementMarker(t *testing.T) {
	b := &relayBook{}
	release := b.reserveDrain("research")
	b.mu.Lock()
	transient, concrete, held := b.drainHolds["research"], b.replacing["research"], b.replacingLocked("research")
	b.mu.Unlock()
	failIf(t, transient != 1 || concrete != 0 || !held, "hold not split: transient=%d concrete=%d held=%v", transient, concrete, held)
	release()
	b.mu.Lock()
	cleared, heldAfter := b.drainHolds["research"], b.replacingLocked("research")
	b.mu.Unlock()
	failIf(t, cleared != 0 || heldAfter, "transient hold leaked after release: %d held=%v", cleared, heldAfter)
}

type relayReadFailStore struct{ Store }

func (s *relayReadFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == relayKey {
		return false, errors.New("relay store outage")
	}
	return s.Store.Setting(ctx, key, out)
}
func TestBackgroundLostNilReplacingMapSafe(t *testing.T) {
	e := newRouteEnv(t, &relayReadFailStore{Store: &memStore{}}, true)
	e.s.relays.mu.Lock()
	failIf(t, e.s.relayLocked(context.Background()), "store should fail the relay read")
	e.s.relays.replacing = nil // force the never-initialized state
	e.s.relays.mu.Unlock()
	signals := e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
	failIf(t, signals != nil, "unexpected signals: %v", signals)
	failIf(t, replacingCount(e.s, "bg1") != 0, "migration ref leaked: %d", replacingCount(e.s, "bg1"))
}
func TestDrainHeldRelaysKeepsReservedCardRelay(t *testing.T) {
	t.Run("source_migration", func(t *testing.T) {
		e, ix, head, now := goneMigrationEnv(t)
		setBg1Draining(t, e, head)
		gate := installGate(t, &goneSyncRoutesHook)
		done := runBgLost(e)
		<-gate.entered
		failIf(t, !cardbooktest.Move(&e.s.fleet.cards, ix.ID, "conv1", "server"), "the card did not wait with bg1") // mimic sync repointing to Main while the relay is still in bg1
		e.s.drainHeldRelays(context.Background(), now)
		failIf(t, !queueHasCard(e.s, "bg1", ix.ID), "reserved source relay pruned")
		gate.open()
		<-done
	})
	t.Run("main_fallback", func(t *testing.T) {
		e, ix, head, _ := goneMigrationEnv(t)
		swept, reserved, at := make(chan struct{}), 0, ""
		st := &relaySaveHookStore{Store: e.s.store(), onSave: func() { // under the relay lock, by the fallback itself
			reserved, at = e.s.relays.drainHolds["conv1"], goneRouteAt(e, ix.ID)
			go func() { e.s.drainHeldRelays(context.Background(), time.Now()); close(swept) }()
		}}
		e.s.setStore(func() Store { return st })
		out := fallbackGone(e, "bg1", head)
		failIf(t, !out.committed, "fallback did not complete: %+v", out)
		failIf(t, reserved <= 0 || at != "conv1", "as the replacement was saved: Main reserved %d times, card at %q; want reserved, and moved with it", reserved, at)
		waitSignal(t, swept, "the sweep that came meanwhile")
		failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "Main replacement relay pruned")
	})
}

// relaySaveHookStore runs onSave at the first save of the relay queues, before it goes in.
type relaySaveHookStore struct {
	Store
	once   sync.Once
	onSave func()
}

func (s *relaySaveHookStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == relayKey {
		s.once.Do(s.onSave)
	}
	return s.Store.PutSetting(ctx, key, v)
}
func TestBackgroundLostRetryableRequeueMovesRouteWithHead(t *testing.T) {
	e, ix, head, _ := goneMigrationEnv(t)
	setBg1Draining(t, e, head)
	gate := installGate(t, &goneSyncRoutesHook)
	done := runBgLost(e)
	<-gate.entered
	e.s.relays.mu.Lock() // retryable attempt ends: draining clears, head stays with the same At
	e.s.relays.sending.Release("bg1")
	e.s.relays.mu.Unlock()
	gate.open()
	<-done
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "route=%q want conv1 (split)", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID, head.At), "retryable head did not migrate to Main with the same occurrence")
	q := queuedRelays(e.s, "bg1")
	failIf(t, len(q) != 0, "bg1 still holds the head: %+v", q)
}
func TestBackgroundLostSameCardIDDifferentOccurrence(t *testing.T) {
	e, ix, head, now := goneMigrationEnv(t)
	setBg1Draining(t, e, head)
	gate := installGate(t, &goneSyncRoutesHook)
	done := runBgLost(e)
	<-gate.entered
	newAt := now.Add(time.Minute) // a same-ID newer occurrence takes route and head while sync is blocked
	newer := ix
	newer.CreatedAt = ix.CreatedAt.Add(time.Hour)
	e.s.fleet.cards.TakeID(ix.ID)
	seedGoneRoute(e, newer, newAt)
	newHead := head
	newHead.At, newHead.CardRouted, newHead.CardCreatedAt = newAt, true, ix.CreatedAt.Add(time.Hour)
	e.s.relays.mu.Lock()
	e.s.relays.st.Queue["bg1"][0] = newHead
	e.s.relays.mu.Unlock()
	gate.open()
	<-done
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "different-occurrence route not repointed: at=%q", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID, newAt), "new occurrence head did not migrate: %+v", queuedRelays(e.s, "conv1"))
	_, boundOK := e.s.fleet.cards.Woken(newHead.wake("conv1"), time.Now())
	failIf(t, !boundOK, "migrated different-occurrence relay does not bind the repointed route")
}
func TestFallbackRecheckUsesFreshExpiry(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	ix.ExpiresAt = time.Now().UTC().Add(100 * time.Millisecond)
	seedGoneRoute(e, ix, time.Now().UTC())
	head := goneCardHead(t, e, ix)
	old := goneCurrentDecisionHook
	goneCurrentDecisionHook = func() { <-time.After(time.Until(ix.ExpiresAt) + time.Millisecond) } // it expires while its reviewer is resolved
	t.Cleanup(func() { goneCurrentDecisionHook = old })
	out := fallbackGone(e, "bg1", head)
	failIf(t, out != goneFallbackOutcome{}, "fallback moved a card that expired meanwhile: %+v", out)
	failIf(t, goneRouteAt(e, ix.ID) != "bg1", "route moved to %q despite expiry", goneRouteAt(e, ix.ID))
	failIf(t, slices.ContainsFunc(queuedRelays(e.s, "conv1"), func(m relayMsg) bool { return m.Card == ix.ID }), "expired fallback left the replacement relay queued")
}
func TestResolveBackgroundReviewerCancelKeepsFlight(t *testing.T) {
	oldCD := backgroundStartCooldown
	backgroundStartCooldown = time.Hour
	t.Cleanup(func() { backgroundStartCooldown = oldCD })
	e := newRouteEnv(t, nil, true)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	e.f.mu.Lock()
	e.f.beforeAssistantSend = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}
	e.f.mu.Unlock()
	ctxA, cancelA := context.WithCancel(context.Background())
	type reviewer struct {
		id string
		ok bool
	}
	resA := make(chan reviewer, 1)
	go func() { id, _, ok := e.s.resolveBackgroundReviewer(ctxA, "conv1"); resA <- reviewer{id, ok} }()
	waitSignal(t, entered, "cold start to reach the node send")
	cancelA()
	select {
	case r := <-resA:
		failIf(t, r.ok, "cancelled caller resolved a reviewer")
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled caller did not return")
	}
	flightAlive := backgroundtest.Look(&e.s.background).StartFlightActive()
	failIf(t, !flightAlive, "cancelling the waiter killed the shared start flight")
	resB := make(chan reviewer, 1)
	go func() {
		id, _, ok := e.s.resolveBackgroundReviewer(context.Background(), "conv1")
		resB <- reviewer{id, ok}
	}()
	waitFor(t, "second waiter parks on the flight", func() bool {
		return slices.ContainsFunc(goroutineStacks(), func(st string) bool {
			return strings.Contains(st, "resolveBackgroundReviewer") && strings.Contains(st, "[select]")
		})
	})
	close(release)
	select {
	case r := <-resB:
		failIf(t, !r.ok || r.id == "", "second waiter did not receive the shared start result: %+v", r)
	case <-time.After(5 * time.Second):
		t.Fatal("second waiter did not get the flight result")
	}
	failIf(t, len(conversationStarts(e.f)) != 1, "shared flight conversation starts = %d, want 1", len(conversationStarts(e.f)))
	e2 := newRouteEnv(t, nil, true)
	var failed atomic.Int32
	e2.f.answerNode(DeviceAssistantSend, failingStartNode(&failed))
	for range 2 {
		_, _, startOK := e2.s.resolveBackgroundReviewer(context.Background(), "conv1")
		failIf(t, startOK, "failing/cooled start resolved a reviewer")
	}
	failIf(t, failed.Load() != 1, "failing starts = %d, want exactly 1 (cooldown)", failed.Load())
}

type failingPlanHistoryStore struct{ Store }

func (f *failingPlanHistoryStore) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, errors.New("plan history unavailable")
}
func TestCardOwnershipWorkspaceQueryFailureUnknown(t *testing.T) {
	ctx := context.Background()
	ix := askPermission("ix_ownership_query_fail", "scheduled-run")
	ix.MachineID, ix.Cwd = "server", assistantHome
	failEnv := newRouteEnv(t, &failingPlanHistoryStore{Store: newFleetMem()}, true)
	failOwn := failEnv.s.cardOwnershipForCard(ctx, ix)
	failIf(t, failOwn != cardpolicy.OwnershipUnknown, "history failure ownership = %v, want Unknown", failOwn)
	okEnv := newRouteEnv(t, nil, true)
	okOwn := okEnv.s.cardOwnershipForCard(ctx, ix)
	failIf(t, okOwn != cardpolicy.OwnershipStandalone, "errTaskNotInPlan ownership = %v, want Standalone", okOwn)
}

type toggleRelayStore struct {
	Store
	fail atomic.Bool
}

func (s *toggleRelayStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == relayKey && s.fail.Load() {
		return false, errors.New("relay store outage")
	}
	return s.Store.Setting(ctx, key, out)
}
func ownerAuthorityEnv(t *testing.T) (*routeEnv, proto.Interaction, <-chan proto.Resolution) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	e.f.mu.Lock()
	e.f.items[0].Source = nil
	e.f.items[0].Text = prompts.RenderInboxHandoffNote(prompts.InboxHandoffNote{Language: "English", ID: "example", Title: "Report", Note: "New information"})
	e.f.mu.Unlock()
	return e, ix, e.raise(ix)
}
func TestOwnerAuthorityAndStrangerPending(t *testing.T) {
	t.Run("owner direct allow is user authority", func(t *testing.T) {
		e, ix, done := ownerAuthorityEnv(t)
		allow := true
		mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}))
		got := answerOf(t, done)
		failIf(t, got.Allow == nil || !*got.Allow || !got.UserAllowed() || e.pushesOf(ix.ID) != 0, "owner allow not authority: %+v pushes=%d", got, e.pushesOf(ix.ID))
	})
	t.Run("stranger denial keeps card pending", func(t *testing.T) {
		e, ix, done := ownerAuthorityEnv(t)
		e.noticeWith("bg1", "interaction_id="+ix.ID)
		if _, err := runJSON(t, e.s, "stranger", "interaction_answer", cardAnswerMap(ix, true)); err == nil {
			t.Fatal("stranger approved the routed card")
		}
		if _, pending := e.s.pendingIx(ix.ID); !pending {
			t.Fatal("stranger resolved the card")
		}
		mustJSONAnswer(t, e.s, "bg1", cardAnswerMap(ix, true))
		answerOf(t, done)
	})
}
func TestOrdinaryInFlightHeadNotMigrated(t *testing.T) {
	e, _, _, now := goneMigrationEnv(t)
	head := relayMsg{Tool: "conversation_send", From: "conv1", FromTitle: "Main", Text: "in-flight ordinary send", At: now, Internal: true}
	setBg1Draining(t, e, head)
	gate := installGate(t, &goneSyncRoutesHook)
	done := runBgLost(e)
	<-gate.entered
	gate.open()
	<-done
	bg := queuedRelays(e.s, "bg1")
	failIf(t, len(bg) != 1 || relayMsgID("bg1", bg[0]) != relayMsgID("bg1", head), "ordinary head duplicated/moved: %+v", bg)
	failIf(t, len(queuedRelays(e.s, "conv1")) != 0, "ordinary head leaked into conv1: %+v", queuedRelays(e.s, "conv1"))
	failIf(t, replacingCount(e.s, "bg1") != 0, "migration ref leaked: %d", replacingCount(e.s, "bg1"))
}
func TestRelayReadFailureAbortsRouteMove(t *testing.T) {
	e, ix, head, now := goneMigrationEnv(t)
	st := &toggleRelayStore{Store: e.s.store()}
	e.s.setStore(func() Store { return st })
	requireSupervisionOK(t, supervisionEditError(e.s.queueRelayDurable("bg1", head)))
	r := &e.s.relays
	st.fail.Store(true)
	r.mu.Lock()
	r.loaded = false
	failIf(t, e.s.relayLocked(context.Background()), "relay read should fail while armed")
	r.mu.Unlock()
	e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
	failIf(t, goneRouteAt(e, ix.ID) != "bg1", "failed read repointed route to %q", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "bg1", ix.ID, head.At), "failed read touched the queue: %+v", queuedRelays(e.s, "bg1"))
	failIf(t, replacingCount(e.s, "bg1") != 0, "reserve ref leaked on failed read: %d", replacingCount(e.s, "bg1"))
	st.fail.Store(false)
	e.listed("server", unattendedSess("conv1", proto.StatusWorking), unattendedSess("bg1", proto.StatusWorking))
	e.s.drainHeldRelays(context.Background(), now)
	failIf(t, !queueHasCard(e.s, "bg1", ix.ID, head.At), "recovery pruned the valid bg1 card: %+v", queuedRelays(e.s, "bg1"))
	if _, bound := e.s.fleet.cards.Woken(head.wake("bg1"), time.Now()); !bound {
		t.Fatal("card no longer bound to bg1 after recovery")
	}
}
func TestAnnouncementEnqueueFollowsLiveRung(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	gate := installGate(t, &goneAnnounceAfterRoute)
	var done <-chan proto.Resolution
	raiseReady := make(chan struct{})
	go func() { done = e.raise(ix); close(raiseReady) }()
	<-gate.entered
	e.listed("server", unattendedSess("conv1", proto.StatusWorking), unattendedSess("lead1", proto.StatusIdle), unattendedSess("scheduled-run", proto.StatusWorking), unattendedSess("bg1", proto.StatusWorking))
	e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
	gate.open()
	waitSignal(t, raiseReady, "raise to finish after the barrier released")
	waitFor(t, "announcement relocated to conv1", func() bool { return goneRouteAt(e, ix.ID) == "conv1" && queueHasCard(e.s, "conv1", ix.ID) })
	failIf(t, queueHasCard(e.s, "bg1", ix.ID), "announcement stranded on stale bg1: %+v", queuedRelays(e.s, "bg1"))
	var msg relayMsg
	for _, m := range queuedRelays(e.s, "conv1") {
		if m.Card == ix.ID {
			msg = m
		}
	}
	if _, bound := e.s.fleet.cards.Woken(msg.wake("conv1"), time.Now()); !bound {
		t.Fatal("relocated announcement does not bind conv1")
	}
	mustJSONAnswer(t, e.s, "conv1", cardAnswerMap(ix, true))
	if got := answerOf(t, done); got.Allow == nil || !*got.Allow {
		t.Fatalf("conv1 could not answer the relocated card: %+v", got)
	}
}
func TestMigrationFollowsChangedSupervisor(t *testing.T) {
	e, ix, head, _ := goneMigrationEnv(t)
	setBg1Draining(t, e, head)
	gate := installGate(t, &goneSyncRoutesHook)
	done := runBgLost(e)
	<-gate.entered
	mustDo(t, e.s.linkTodoAgent(context.Background(), e.todo.ID, "server", ix.SessionID, "Daily report", assistantHome, "claude"))
	e.s.relays.mu.Lock() // retryable offline end: draining clears, head keeps its At
	e.s.relays.sending.Release("bg1")
	e.s.relays.mu.Unlock()
	gate.open()
	<-done
	failIf(t, goneRouteAt(e, ix.ID) != "lead1", "route=%q want lead1", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "lead1", ix.ID, head.At), "card relay not moved to lead1: %+v", queuedRelays(e.s, "lead1"))
	failIf(t, len(queuedRelays(e.s, "bg1")) != 0, "bg1 still holds the card: %+v", queuedRelays(e.s, "bg1"))
	if _, bound := e.s.fleet.cards.Woken(head.wake("lead1"), time.Now()); !bound {
		t.Fatal("migrated card not bound to lead1")
	}
	mustJSONAnswer(t, e.s, "lead1", cardAnswerMap(ix, true))
	if _, pending := e.s.pendingIx(ix.ID); pending {
		t.Fatal("lead1 answer did not resolve the migrated card")
	}
}

// The message's card is replaced under its ID while the message's new reviewer is worked out: the task goes with the
// message, not to the newer card, which waits with that reviewer already.
func TestMigrationKeepsItsTaskOffANewerCard(t *testing.T) {
	e, ix, head, _ := quietMigrationEnv(t, true)
	queueRelayTo(e, "bg1", head)
	gate := installGate(t, &goneDestResolvedHook)
	done := runBgLost(e)
	<-gate.entered
	e.s.fleet.cards.TakeID(ix.ID)
	newer := ix
	newer.CreatedAt = ix.CreatedAt.Add(time.Second)
	seedRouteAtRung(e, newer, "lead1")
	gate.open()
	<-done
	if _, _, ok := e.s.fleet.cards.HeldFor(ix.ID, "lead1", ""); !ok {
		_, todos := e.s.fleet.cards.HeldFrom()
		t.Fatalf("the newer card waits with %q for task %q, want lead1 and none", goneRouteAt(e, ix.ID), todos[ix.ID])
	}
}
func linkLeadReviewer(e *routeEnv, ix proto.Interaction) {
	mustDo(e.t, e.s.linkTodoAgent(context.Background(), e.todo.ID, "server", ix.SessionID, "Daily report", assistantHome, "claude"))
}
func queueRelayTo(e *routeEnv, to string, msgs ...relayMsg) {
	b := &e.s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = e.s.relayLocked(context.Background())
	b.st.Queue[to] = append(b.st.Queue[to], msgs...)
}

// quietMigrationEnv builds a bound bg1 card whose final session list omits bg1, so no async Idle drain races the
// non-draining migration (mirrors TestBackgroundLostGoneRouteCoordination's deterministic setup).
func quietMigrationEnv(t *testing.T, link bool) (*routeEnv, proto.Interaction, relayMsg, time.Time) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	now := time.Now().UTC()
	seedGoneRoute(e, ix, now)
	if link {
		linkLeadReviewer(e, ix)
	}
	e.listed("server", unattendedSess("conv1", proto.StatusWorking), unattendedSess("lead1", proto.StatusIdle), unattendedSess("scheduled-run", proto.StatusWorking))
	return e, ix, goneCardHead(t, e, ix), now
}
func seedRouteAtRung(e *routeEnv, ix proto.Interaction, rung string) {
	now := time.Now().UTC()
	pendCard(e.s, cardbooktest.Card{Ix: ix, Route: cardbooktest.ReviewedBy("", "server", rung, 0, now)})
}
func transferForTest(t *testing.T, e *routeEnv, to string) {
	t.Helper()
	e.s.supervise.routingMu.Lock()
	_, _, err := e.s.transferTaskLocked(context.Background(), e.todo, to, "")
	e.s.supervise.routingMu.Unlock()
	failIf(t, err != nil, "transfer to %s: %v", to, err)
}
func TestUnknownOwnershipMigrationFallback(t *testing.T) {
	e := newRouteEnv(t, &failingPlanHistoryStore{Store: newFleetMem()}, true)
	ix := askPermission("ix_unknown_ownership", "scheduled-run")
	ix.MachineID, ix.Cwd, ix.CreatedAt = "server", assistantHome, time.Now().UTC()
	ix.ExpiresAt = time.Now().Add(time.Hour).UTC()
	now := time.Now().UTC()
	seedGoneRoute(e, ix, now)
	head := goneCardHead(t, e, ix)
	queueRelayTo(e, "bg1", head)
	failIf(t, e.s.cardOwnershipForCard(context.Background(), ix) != cardpolicy.OwnershipUnknown, "setup did not force Unknown")
	e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "Unknown route=%q want conv1", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "Unknown card not on Main queue: %+v", queuedRelays(e.s, "conv1"))
	e.s.drainHeldRelays(context.Background(), now)
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "sweep pruned the Unknown wake: %+v", queuedRelays(e.s, "conv1"))
}
func TestSameDestinationAsRetiredFallsBackMain(t *testing.T) {
	e, ix, head, _ := quietMigrationEnv(t, true)
	transferForTest(t, e, "bg1")
	queueRelayTo(e, "bg1", head)
	dests := e.s.goneCardDestinations(context.Background(), "conv1", "", []string{ix.ID})
	failIf(t, dests[ix.ID].to != "bg1", "setup dest=%q want bg1", dests[ix.ID].to)
	e.s.backgroundLost(context.Background(), "bg1", "conv1", e.s.webBase(context.Background()))
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "route=%q want conv1", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "Main lost the appended relay: %+v", queuedRelays(e.s, "conv1"))
	failIf(t, len(queuedRelays(e.s, "bg1")) != 0, "retired queue still present: %+v", queuedRelays(e.s, "bg1"))
}

type writeFailRelayStore struct {
	Store
	fail          atomic.Bool
	beforeFailure func()
}

func (s *writeFailRelayStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == relayKey && s.fail.Load() {
		if s.beforeFailure != nil {
			s.beforeFailure()
		}
		return errors.New("relay write down")
	}
	return s.Store.PutSetting(ctx, key, v)
}
func TestSweepWindowMigratesLiveWake(t *testing.T) {
	e, ix, head, now := quietMigrationEnv(t, false)
	queueRelayTo(e, "bg1", head)
	failIf(t, !cardbooktest.Move(&e.s.fleet.cards, ix.ID, "conv1", "server"), "the card did not wait with bg1") // reconcile moved the route but the unique wake is still on bg1
	e.s.drainHeldRelays(context.Background(), now)
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "sweep deleted the wake instead of migrating it: %+v", queuedRelays(e.s, "conv1"))
	failIf(t, queueHasCard(e.s, "bg1", ix.ID), "wake left on stale bg1: %+v", queuedRelays(e.s, "bg1"))
	fresh := goneCardHead(t, e, ix)
	if rung, _, ok := e.s.enqueueCardRelayLive("bg1", "server", fresh); !ok || rung != "conv1" {
		t.Fatalf("atomic live enqueue rung=%q ok=%v want conv1", rung, ok)
	}
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "atomic enqueue missing on live rung")
}
func TestReplacementMigratesOldReviewer(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	oldAt := time.Now().Add(-time.Hour)
	setSettings(t, e.s, func(v *Settings) {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = "bgold", "server", &oldAt
	})
	seedRouteAtRung(e, ix, "bgold")
	queueRelayTo(e, "bgold", goneCardHead(t, e, ix))
	e.listed("server", unattendedSess("conv1", proto.StatusWorking)) // hold Main Working so migration drain does not retire the wake
	id, _, ok := e.s.resolveBackgroundReviewer(context.Background(), "conv1")
	failIf(t, !ok || id == "" || id == "bgold", "replacement resolve id=%q ok=%v", id, ok)
	failIf(t, goneRouteAt(e, ix.ID) != "conv1", "replacement route=%q want conv1", goneRouteAt(e, ix.ID))
	failIf(t, !queueHasCard(e.s, "conv1", ix.ID), "old bg card not migrated: %+v", queuedRelays(e.s, "conv1"))
	failIf(t, len(queuedRelays(e.s, "bgold")) != 0, "old bg queue not emptied: %+v", queuedRelays(e.s, "bgold"))
	mustJSONAnswer(t, e.s, "conv1", cardAnswerMap(ix, true))
	if _, pending := e.s.pendingIx(ix.ID); pending {
		t.Fatal("migrated replacement card not answerable on Main")
	}
}
func TestRealSendSessionNotFoundFallback(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	done := e.raise(ix)
	e.noticeWith("bg1", "interaction_id="+ix.ID)
	waitFor(t, "initial bg1 drain finished", func() bool { return drainFinished(e.s, "bg1") })
	bgEntered, releaseBg := make(chan struct{}, 1), make(chan struct{})
	mainEntered, releaseMain := make(chan struct{}, 1), make(chan struct{})
	var mainOnce sync.Once
	e.f.answerNodeLoopback(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch p.SessionID {
		case "bg1":
			bgEntered <- struct{}{}
			<-releaseBg
			return nil, &rpc.Error{Code: "session_not_found", Message: "gone"}
		case "conv1":
			mainOnce.Do(func() { close(mainEntered) })
			<-releaseMain
		}
		return map[string]any{"session_id": p.SessionID}, nil
	})
	web := e.s.webBase(context.Background())
	msg := goneCardHead(t, e, ix)
	requireSupervisionOK(t, supervisionEditError(e.s.queueRelayDurable("bg1", msg)))
	e.s.drainRelays("server", []proto.Session{unattendedSess("bg1", proto.StatusIdle)})
	waitSignal(t, bgEntered, "bg1 send to pause in flight")
	e.s.backgroundLost(context.Background(), "bg1", "conv1", web)
	close(releaseBg)
	waitFor(t, "card recovered to conv1", func() bool {
		return goneRouteAt(e, ix.ID) == "conv1" && queueHasCard(e.s, "conv1", ix.ID)
	})
	waitSignal(t, mainEntered, "Main relay dispatch after terminal failure")
	close(releaseMain)
	waitFor(t, "bg1 queue emptied after retirement", func() bool { return len(queuedRelays(e.s, "bg1")) == 0 })
	mustJSONAnswer(t, e.s, "conv1", cardAnswerMap(ix, true))
	got := answerOf(t, done)
	failIf(t, got.Allow == nil || !*got.Allow, "recovered card answer not delivered: %+v", got)
}

// Ownership/atomicity regressions: terminal-fallback identity and generation guards, transfer authority, durable
// pending ordering, and the off-lock health probe.
func ownGuardPerm(id, sess string) proto.Interaction {
	n := time.Now().UTC()
	ix := askPermission(id, sess)
	ix.MachineID, ix.CreatedAt, ix.ExpiresAt = "server", n, n.Add(time.Hour)
	return ix
}
func ownGuardSeedRoute(e *routeEnv, ix proto.Interaction, rung, todo string, at time.Time) {
	pendCard(e.s, cardbooktest.Card{Ix: ix, Route: cardbooktest.ReviewedBy(todo, "server", rung, 0, at)})
}
func ownGuardHead(ix proto.Interaction, at time.Time) relayMsg {
	return relayMsg{Card: ix.ID, Tool: cardAgentPermission, From: cardAgentPermission, At: at, CardCreatedAt: ix.CreatedAt}
}

// Transfer membership, occurrence identity and reviewer-probe regressions.
func TestOwnGuardTransferSkipsUnrelatedInboxCard(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	failSupervisionIf(t, e.s.transferCardBelongsToTodo(e.todo.ID, "server", "conv1"), "Origin must not prove standalone membership")
	failSupervisionIf(t, !e.s.transferCardBelongsToTodo(e.todo.ID, "mac", "worker-1") || e.s.transferCardBelongsToTodo(e.todo.ID, "server", "worker-1") || e.s.transferCardBelongsToTodo(e.todo.ID, "", "worker-1"), "linked-agent match must be strict machine, no empty wildcard")
	other, err := e.s.createTodo(context.Background(), "x", "", "conv1", "")
	failSupervisionIf(t, err != nil || e.s.superviseTodo(context.Background(), other.ID, "conv1", []string{"x"}, 30) != nil, "setup")
	ix := ownGuardPerm("ix_transfer_origin_unrelated", "conv1")
	now := time.Now().UTC()
	ownGuardSeedRoute(e, ix, "bg1", "", now)
	e.s.supervise.routingMu.Lock()
	_, _, err = e.s.transferTaskLocked(context.Background(), other, "lead1", "")
	e.s.supervise.routingMu.Unlock()
	requireSupervisionOK(t, err)
	requireSupervisionEqual(t, goneRouteAt(e, ix.ID), "bg1", "same-origin task bound card to %q")
	args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": false}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", args); err == nil {
		t.Fatal("transferred task leader could answer the unrelated standalone card")
	}
}

func TestOwnGuardIdentityAndGenerationGuards(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ix := ownGuardPerm("ix_machine_empty_caller", "conv1")
	now := time.Now().UTC()
	ownGuardSeedRoute(e, ix, "bg1", "", now)
	if o := e.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "", "bg1", ownGuardHead(ix, now)); o.committed {
		t.Fatal("empty caller matched server route")
	}
	e2 := newRouteEnv(t, nil, true)
	ix2 := ownGuardPerm("ix_machine_empty_route", "conv1")
	pendCard(e2.s, cardbooktest.Card{Ix: ix2, Route: cardbooktest.HeldBy("", "", []string{""}, []string{"bg1"}, now)})
	if o := e2.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "server", "bg1", ownGuardHead(ix2, now)); o.committed {
		t.Fatal("server matched empty route machine")
	}
	e3 := newRouteEnv(t, nil, true)
	ix3 := ownGuardPerm("ix_gen_stale_terminal", "conv1")
	ownGuardSeedRoute(e3, ix3, "bg1", "", now)
	old := goneCurrentDecisionHook
	goneCurrentDecisionHook = func() { e3.s.fleet.cards.ChangeOwnership() }
	t.Cleanup(func() { goneCurrentDecisionHook = old })
	if o := e3.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "server", "bg1", ownGuardHead(ix3, now)); o.terminal || o.committed || !o.retryable {
		t.Fatalf("gen mismatch must retry not close/commit %+v", o)
	}
	e4 := newRouteEnv(t, nil, true)
	ix4 := ownGuardPerm("ix_blocked_occurrence", "worker-1")
	t1 := time.Now().UTC()
	ownGuardSeedRoute(e4, ix4, "bg1", "", t1)
	mk := func(ca time.Time) relayMsg { return relayMsg{Card: ix4.ID, At: t1, CardCreatedAt: ca} }
	failSupervisionIf(t, !e4.s.fleet.cards.StaysWith("bg1", mk(ix4.CreatedAt).stay()), "matching identity should bind")
	failSupervisionIf(t, e4.s.fleet.cards.StaysWith("bg1", mk(time.Time{}).stay()), "zero identity must fail closed")
	failSupervisionIf(t, e4.s.fleet.cards.StaysWith("bg1", mk(t1.Add(time.Second)).stay()), "newer CreatedAt must not bind")
}

func TestOwnGuardPendingMergeAndProbeCancel(t *testing.T) {
	old := superviseSignal{Todo: "t", Kind: sigAsk, Key: "k", At: time.Now().Add(-time.Hour)}
	newer := superviseSignal{Todo: "t", Kind: sigAsk, Key: "k", At: time.Now()}
	p := map[string]superviseSignal{}
	mergePendingSignalNewer(p, newer)
	mergePendingSignalNewer(p, old)
	failSupervisionIf(t, !p[newer.id()].At.Equal(newer.At), "older signal overwrote newer pending")
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "server" })
	entered, release := make(chan struct{}, 1), make(chan struct{})
	hook := ownershipReviewProbeHook
	ownershipReviewProbeHook = func() { entered <- struct{}{}; <-release }
	t.Cleanup(func() { ownershipReviewProbeHook = hook })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { _, _, ok := e.s.resolveBackgroundReviewer(ctx, "conv1"); done <- ok }()
	<-entered
	failSupervisionIf(t, !backgroundtest.Look(&e.s.background).TryBookLock(), "health probe held background.mu")
	cancel()
	close(release)
	select {
	case ok := <-done:
		failSupervisionIf(t, ok, "cancelled caller resolved reviewer")
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled resolver did not return")
	}
}

type ownGuardSwapStore struct {
	Store
	s       *Service
	id      string
	swapped atomic.Bool
}

func (w *ownGuardSwapStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == relayKey && !w.swapped.Load() {
		w.swapped.Store(true)
		now := time.Now().UTC()
		old, _ := w.s.fleet.cards.View(w.id)
		nx := old.Ix()
		nx.CreatedAt = now.Add(3 * time.Second)
		w.s.fleet.cards.TakeID(w.id)
		pendCard(w.s, cardbooktest.Card{Ix: nx, Route: cardbooktest.ReviewedBy("", "server", "conv1", 0, now)})
		return errors.New("relay write down")
	}
	return w.Store.PutSetting(ctx, key, v)
}

func TestOwnGuardRollbackKeepsNewInstance(t *testing.T) {
	st := &ownGuardSwapStore{Store: newFleetMem(), id: "ix_own_rollback"}
	e := newRouteEnv(t, st, true)
	st.s = e.s
	ix := ownGuardPerm(st.id, "worker-1")
	now := time.Now().UTC()
	ownGuardSeedRoute(e, ix, "bg1", e.todo.ID, now)
	o := e.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "server", "bg1", ownGuardHead(ix, now))
	failSupervisionIf(t, o.committed || !o.retryable, "want retryable non-commit, got %+v", o)
	requireSupervisionEqual(t, goneRouteAt(e, ix.ID), "conv1", "rollback clobbered new instance route %q, want conv1")
	if v, _ := e.s.fleet.cards.View(ix.ID); v.RouteTodo() != "" || !v.Ix().CreatedAt.After(ix.CreatedAt) {
		t.Fatalf("new instance inherited stale todo %q, or is not the newer card: %+v", v.RouteTodo(), v.Ix())
	}
}

func TestOwnGuardStrandedPendingOrdering(t *testing.T) {
	st := &writeFailRelayStore{Store: newFleetMem()}
	e := newRouteEnv(t, st, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor, v.BackgroundSupervisorMachineID = "bg1", "mac" })
	g := superviseSignal{Todo: e.todo.ID, Kind: sigAsk, To: "bg1", Key: "k@0", Machine: "server", Session: "worker-1"}
	b := &e.s.supervise
	b.mu.Lock()
	b.init()
	b.setQueuedLocked("bg1", []superviseSignal{g})
	b.mu.Unlock()
	head := relayMsg{Tool: superviseTool, At: time.Now().UTC(), Signals: encodeDigestSignals([]superviseSignal{g})}
	queueRelayTo(e, "bg1", head)
	e.s.relays.mu.Lock()
	if err := e.s.saveRelayLocked(); err != nil {
		e.s.relays.mu.Unlock()
		t.Fatal(err)
	}
	e.s.relays.mu.Unlock()
	st.fail.Store(true)
	e.s.backgroundStranded(context.Background())
	requireSupervisionEqual(t, len(queuedRelays(e.s, "bg1")), 1, "old queue len=%d want 1 preserved after failed pending write")
}

func TestOwnGuardTerminalLegacyNeverClosesReplacement(t *testing.T) {
	for _, at := range []time.Time{time.Now().UTC(), time.Time{}} {
		e := newRouteEnv(t, nil, true)
		old := ownGuardPerm("ix_terminal_legacy", "conv1")
		cur := old
		cur.CreatedAt = old.CreatedAt.Add(time.Hour)
		ownGuardSeedRoute(e, cur, "bg1", "", at)
		head := ownGuardHead(old, at)
		head.CardCreatedAt = time.Time{}
		out := e.s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), "server", "bg1", head)
		failIf(t, out.terminal, "legacy wake at %v closed current card", at)
		live, ok := e.s.pendingIx(cur.ID)
		failIf(t, !ok || !live.CreatedAt.Equal(cur.CreatedAt), "same-ID replacement dismissed at %v", at)
	}
}

func TestOwnGuardTransferRollbackKeepsAdvancedRung(t *testing.T) {
	st := &writeFailRelayStore{Store: newFleetMem()}
	e := newRouteEnv(t, st, true)
	ix := ownGuardPerm("ix_transfer_advance", "worker-1")
	now := time.Now().UTC()
	ownGuardSeedRoute(e, ix, "bg1", e.todo.ID, now)
	st.beforeFailure = func() {
		if at := goneRouteAt(e, ix.ID); at != "lead1" || !cardbooktest.Move(&e.s.fleet.cards, ix.ID, "next", "server") {
			t.Errorf("as the transfer was saved the card was at %q, want lead1", at)
		}
	}
	st.fail.Store(true)
	e.s.supervise.routingMu.Lock()
	err := e.s.retargetPendingAsksLocked(context.Background(), "bg1", "lead1", map[string]bool{e.todo.ID: true})
	e.s.supervise.routingMu.Unlock()
	failIf(t, err == nil, "expected relay checkpoint failure")
	failIf(t, goneRouteAt(e, ix.ID) != "next", "rollback clobbered advanced rung %q, want next", goneRouteAt(e, ix.ID))
}

func TestUnattendedPermissionReviewerTurnError(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	seedHealthyBackgroundReviewer(t, e, "bg1")
	done := e.raise(ix)
	input := cardWakeInput(e.noticeWith("bg1", "interaction_id="+ix.ID))
	waitFor(t, "permission delivered", func() bool { return relayRouteDelivered(e.s, ix.ID, "bg1") && e.s.queuedFor("bg1") == 0 })
	reviewer := unattendedSess("bg1", proto.StatusWorking)
	reviewer.TurnError = "API Error: 503"
	check := func(held bool, items ...proto.Item) {
		t.Helper()
		ownerDeliveryHistory(e.f, "bg1", items...)
		e.s.recoverCardWakes(t.Context(), "server", reviewer)
		e.s.askTick(time.Now())
		shown := e.lastShown(ix.ID)
		failIf(t, shown.Delegating != held || !shown.ExpiresAt.Equal(ix.ExpiresAt) || e.pushesOf(ix.ID) != 0, "want held=%v without a push, got %+v", held, shown)
	}
	check(true, input)
	reviewer.Status = proto.StatusDone
	check(true, input, cardWakeInput("another request"))
	reviewer.TurnErrorResumes = true
	check(true, input)
	reviewer.TurnErrorResumes = false
	check(false, input)
	mustDo(t, e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}))
	answerOf(t, done)
}
