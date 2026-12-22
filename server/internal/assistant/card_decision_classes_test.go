//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// TestAllAssistantPushesTagCardSource guards every non-test push/deliver call site in internal/assistant and in the
// models, views, schedule, urgentcall and memorymerge components (internal/assistant/<component>, which push through
// their Host, #23574, #23800, #23799, #28063; memorymerge's Host has platform.Base's Push, #7891) so no new untagged
// owner push can quietly slip into card ledger category 0.
func TestAllAssistantPushesTagCardSource(t *testing.T) {
	fset := token.NewFileSet()
	for _, dir := range []string{".", "models", "views", "schedule", "urgentcall", "memorymerge"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
				checkPushesTagCardSource(t, fset, filepath.Join(dir, entry.Name()))
			}
		}
	}
}

// checkPushesTagCardSource is TestAllAssistantPushesTagCardSource on one file.
func checkPushesTagCardSource(t *testing.T, fset *token.FileSet, name string) {
	t.Helper()
	f, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pos := fset.Position(call.Pos())
		switch sel.Sel.Name {
		case "push", "pushResult", "Push":
			// Service.push(ctx, n) / pushResult(ctx, n) and a component's c.host.Push(ctx, n) always take 2
			// arguments (excluding Service.push itself in service.go, the platform.Base forwarder Push in
			// platform_host.go that hands on its caller's ctx, unrelated 1-arg helpers like r.push(kind), and a
			// Push that is no Host's, heap.Push).
			if name == "service.go" || name == "platform_host.go" || len(call.Args) != 2 ||
				sel.Sel.Name == "Push" && !isHostExpr(sel.X) {
				return true
			}
			if !isWithCardExpr(call.Args[0]) {
				t.Errorf("%s:%d: %s call must tag its ledger source with withCard(ctx, ...)", name, pos.Line, sel.Sel.Name)
			}
		case "deliver":
			// Service.deliver is allowed only for NotifyDone (which deliverCard maps to agent_done).
			if len(call.Args) == 0 || !isNotifyDoneExpr(call.Args[0]) {
				t.Errorf("%s:%d: deliver call must use deliverCard(source, ...) unless Notification.Kind is assistantwire.NotifyDone", name, pos.Line)
			}
		}
		return true
	})
}

// isHostExpr says whether expr is a component's Host: c.host.
func isHostExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "host"
}

func isWithCardExpr(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "withCard"
}

func isNotifyDoneExpr(expr ast.Expr) bool {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok := kv.Key.(*ast.Ident)
		if !ok || k.Name != "Kind" {
			continue
		}
		sel, ok := kv.Value.(*ast.SelectorExpr)
		if ok && sel.Sel.Name == "NotifyDone" {
			return true
		}
	}
	return false
}

// TestUntaggedFixesSideHandoverAndHealthTell proves the two previously untagged push sites
// produce zero category-0 ledger entries: sideHandoverNotice no longer pushes to the owner
// (feed notice + internal relay only), and Tell Health's round tags its failure as category 6 (healthtell_wire.go).
func TestUntaggedFixesSideHandoverAndHealthTell(t *testing.T) {
	t.Run("side_handover_no_owner_push", func(t *testing.T) {
		s, f := newQuietService(t)
		ctx := context.Background()
		s.sideHandoverNotice(ctx, Todo{ID: "todo_handover_1", Title: "Fix build"}, "side1", "conv1", "archived")
		if got := f.pushed(); len(got) != 0 {
			t.Fatalf("sideHandoverNotice pushed to owner: %+v", got)
		}
		if !hasRelayFrom(s, "conv1", "side_handover", "Fix build") {
			t.Fatalf("expected internal side_handover relay on conv1, got %+v", laterFor(s, "conv1"))
		}
		for _, msg := range laterFor(s, "conv1") {
			if msg.From == "side_handover" && !msg.Internal {
				t.Fatalf("side_handover relay is not marked internal: %+v", msg)
			}
		}
		if tally := todayLedgerTally(t, s); tally.Total != 0 || tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("sideHandoverNotice recorded ledger entries: %+v", tally)
		}
	})

	t.Run("health_tell_failure_counts_as_in_person", func(t *testing.T) {
		s, f, st := healthTellService(t)
		_ = tellHealth(t, s, "failure-ledger", "private note")
		st.Rows[0].CreatedAt = time.Now().Add(-25 * time.Hour)
		s.healthTell().TellRound(t.Context(), st)
		if len(f.pushed()) != 1 {
			t.Fatalf("expected 1 health failure push, got %d", len(f.pushed()))
		}
		tally := todayLedgerTally(t, s)
		if tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("TellRound recorded category-0 bugs: %+v", tally.Bugs)
		}
		if tally.ByKind[cardCatInPerson] != 1 || tally.BySource[cardCatInPerson][cardHealthTellFailed] != 1 {
			t.Fatalf("TellRound ledger = %+v, want 1 health_tell_failed in category 6", tally)
		}
	})
}

// TestPersonaSettingsDecisionClassesAndZeroBugs verifies persona_settings confirmation cards
// are stamped with their decision class across all 6 categories, already-authorized reversible
// settings skip pushing, and the card ledger records 0 "none of the six" entries.
func TestPersonaSettingsDecisionClassesAndZeroBugs(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Update setting"})
	ctx := t.Context()
	setSettings(t, e.s, func(v *Settings) { v.Main = "other" })

	cases := []struct {
		key      string
		value    any
		wantSrc  string
		wantKind int
	}{
		{"assistant.review_sample_percent", 99, cardSettingsDirection, cardCatDirection},
		{"assistant.notes", "Prefer concise answers.", cardSettingsOwnerKnows, cardCatOwnerKnows},
		{"assistant.outbound_identity", "user", cardSettingsOutward, cardCatOutward},
		{"assistant.meeting_transcription_default", "hub", cardSettingsMoney, cardCatMoney},
		{"assistant.recording_audio_days", 7, cardSettingsIrreversible, cardCatIrreversible},
	}

	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			rawArgs, _ := json.Marshal(map[string]any{"action": "set", "key": tc.key, "value": tc.value})
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = e.s.toolPersonaSettings(callCtx, ToolCall{MachineID: "server", SessionID: "conv1"}, rawArgs)
			}()
			var ix proto.Interaction
			waitFor(t, "setting card pushed for "+tc.key, func() bool {
				for _, q := range e.s.pendingQuestions() {
					if q.ToolName == "persona_settings" && e.pushesOf(q.ID) == 1 {
						ix = q
						return true
					}
				}
				return false
			})
			if got := e.s.inputCardSource(ix, false); got != tc.wantSrc {
				t.Fatalf("%s: source = %q, want %q (DecisionClass=%q)", tc.key, got, tc.wantSrc, ix.DecisionClass)
			}
			allow := false
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			<-done
			waitFor(t, "setting card ledger recorded for "+tc.key, func() bool {
				return cardsToday(t, e.s)[tc.wantSrc].N >= 1
			})
		})
	}

	// Category 6: mail.accounts add (secret password form stamped by extmgr/hub).
	mailAdd := proto.Interaction{
		ID: "ix_mail_add_form", MachineID: "server", SessionID: "conv1",
		Kind: proto.IxPermission, ToolName: "persona_settings", SessionTitle: "Persona",
		Fields:        []proto.Field{{Key: "password", Label: "Password", Secret: true}},
		DecisionClass: proto.SettingDecisionClass("mail.accounts", "add", true),
		CreatedAt:     time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	mailDone := e.raise(mailAdd)
	waitFor(t, "mail.accounts form pushed", func() bool { return e.pushesOf(mailAdd.ID) == 1 })
	allow := false
	if err := e.s.resolve(mailAdd.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, mailDone)
	waitFor(t, "settings_in_person recorded", func() bool { return cardsToday(t, e.s)[cardSettingsInPerson].N == 1 })

	// Standing authorizations adding an outward message grant classify as category 3 (settings_outward).
	standingClass := standingChangeDecisionClass(nil, []StandingAuthorization{{
		ID:         "g1",
		Actions:    []string{"send"},
		Reversible: true,
		Messages:   &MessageAuthorization{Channel: "larkcli", Scenario: "assistant_message", Identity: "user"},
	}})
	if standingClass != proto.DecisionOutward {
		t.Fatalf("standing message grant class = %q, want %q", standingClass, proto.DecisionOutward)
	}

	e.s.originSet(ctx, "server", "conv1", OriginUser, "", "")
	beforePushes := len(e.f.pushed())
	e.f.hello.Assistant.AutoApproveReversibleSettings = true
	revArgs, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.main_background_folded", "value": true})
	if res := e.s.toolPersonaSettings(ctx, ToolCall{MachineID: "server", SessionID: "conv1"}, revArgs); res.IsError {
		t.Fatalf("auto-approved reversible setting failed: %+v", res)
	}
	if len(e.f.pushed()) != beforePushes {
		t.Fatalf("auto-approved reversible setting sent %d unexpected pushes", len(e.f.pushed())-beforePushes)
	}

	tally := todayLedgerTally(t, e.s)
	if tally.ByKind[cardCatNone] != 0 {
		t.Fatalf("persona_settings ledger recorded category-0 bugs: %+v", tally.Bugs)
	}
	for k := 1; k <= 6; k++ {
		if tally.ByKind[k] != 1 {
			t.Errorf("category %d count = %d, want 1 (tally=%+v)", k, tally.ByKind[k], tally)
		}
	}
}

// TestAskUserPrivateInternalAndOverdueDeadline verifies:
// 1. Private ("Just me") internal ask_user is rejected at toolAskUser and never pushed to the owner.
// 2. Defense-in-depth in handNonOwnerCard suppresses a private internal ask_user without pushing.
// 3. An expired owner ask_user retains its owner decision source on overdue deadline reminders (0 category-0).
func TestAskUserPrivateInternalAndOverdueDeadline(t *testing.T) {
	t.Run("private_internal_ask_user_rejected_and_suppressed", func(t *testing.T) {
		args := json.RawMessage(`{"decision_scope":"internal","questions":[{"question":"Which flag?","options":[{"label":"A"},{"label":"B"}]}]}`)
		// Just me is the recording module's: where the build leaves it out no turn is private, and the tool would
		// route the question and wait for its answer. The check below on a private card runs in every build.
		t.Run("tool_rejects_during_just_me", func(t *testing.T) {
			needsRecordingModule(t)
			e := newRouteEnv(t, nil, true)
			e.s.justMeSent("server", "conv1")
			e.s.justMeStarted("server", "conv1", true, false)
			if !e.s.justMeNow("server", "conv1") {
				t.Fatal("fixture did not activate Just me turn")
			}
			if _, err := e.s.toolAskUser(context.Background(), "server", "conv1", args); err == nil {
				t.Fatal("private internal ask_user was not rejected by toolAskUser")
			}
			if len(e.f.pushed()) != 0 {
				t.Fatalf("rejected private internal ask_user pushed %d times", len(e.f.pushed()))
			}
		})

		// Defense-in-depth: even if a private internal ask_user reaches announce, handNonOwnerCard closes it without pushing.
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		ix := proto.Interaction{
			ID: "ix_private_internal_ask", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxQuestion, ToolName: "ask_user", Private: true,
			ToolInput: args,
			Questions: []proto.Question{{Question: "Which flag?", Options: []proto.QuestionOption{{Label: "A"}, {Label: "B"}}}},
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		got, err := e.s.waitInteraction(context.Background(), ix)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Dismiss || got.Reason != "internal_private_unavailable" {
			t.Fatalf("private internal ask_user resolution = %+v, want dismiss internal_private_unavailable", got)
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatalf("private internal ask_user pushed %d times", e.pushesOf(ix.ID))
		}
		if tally := todayLedgerTally(t, e.s); tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("private internal ask_user recorded category-0 bugs: %+v", tally.Bugs)
		}
	})

	t.Run("overdue_ask_user_preserves_decision_category", func(t *testing.T) {
		e := newAskTodoEnv(t, nil)
		now := time.Now().UTC()
		past := now.Add(-5 * time.Minute)
		input, _ := json.Marshal(map[string]any{
			"why_owner":  "irreversible",
			"reversible": false,
			"deadline":   past.Format(time.RFC3339Nano),
			"questions":  []map[string]any{{"question": "Delete old backups?", "options": []map[string]any{{"label": "Delete"}, {"label": "Keep"}}}},
		})
		ix := proto.Interaction{
			ID: "ix_overdue_irrev", MachineID: "server", SessionID: "conv1",
			Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: input,
			DecisionClass: proto.DecisionIrreversible,
			Questions:     []proto.Question{{Question: "Delete old backups?", Options: []proto.QuestionOption{{Label: "Delete"}, {Label: "Keep"}}}},
			CreatedAt:     now.Add(-time.Hour), ExpiresAt: now.Add(-10 * time.Minute),
		}
		todo, err := e.s.askExpired(context.Background(), ix)
		if err != nil {
			t.Fatal(err)
		}
		e.s.askTodoDue(context.Background(), todo.ID, false, now)
		waitFor(t, "overdue irreversible ask_user pushed", func() bool {
			return cardsToday(t, e.s)[cardDecisionIrreversible].N == 1
		})
		tally := todayLedgerTally(t, e.s)
		if tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("overdue ask_user fell back to category-0: %+v", tally.Bugs)
		}
		if tally.ByKind[cardCatIrreversible] != 1 {
			t.Fatalf("overdue ask_user ledger = %+v, want 1 in category 5", tally)
		}
	})
}

// TestAskEscalateWhyOwnerSplitsLedgerCategories verifies toolAskEscalate wires why_owner
// into inputCardSourceWithWhy so escalated agent permissions/questions land in categories 1, 2, 3, and 5.
func TestAskEscalateWhyOwnerSplitsLedgerCategories(t *testing.T) {
	cases := []struct {
		whyOwner string
		wantSrc  string
		wantCat  int
	}{
		{"priority", cardAskEscalatedDirection, cardCatDirection},
		{"only_owner_knows", cardAskEscalatedOwnerKnows, cardCatOwnerKnows},
		{"visible_to_others", cardAskEscalatedOutward, cardCatOutward},
		{"irreversible", cardAskEscalatedIrreversible, cardCatIrreversible},
	}
	for _, tc := range cases {
		t.Run(tc.whyOwner, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askQuestion("ix_esc_"+tc.whyOwner, "worker-1")
			done := e.raise(ix)
			waitFor(t, "routed to supervisor", func() bool {
				e.s.fleet.mu.Lock()
				defer e.s.fleet.mu.Unlock()
				p := e.s.fleet.interactions[ix.ID]
				return p != nil && p.route != nil
			})
			raw, _ := json.Marshal(map[string]any{
				"todo_id":        e.todo.ID,
				"reason":         "Needs owner decision",
				"recommend":      "A",
				"why_owner":      tc.whyOwner,
				"p0":             true,
				"prior_decision": "none", "new_context": "new case",
			})
			if _, err := e.s.toolAskEscalate(context.Background(), "lead1", raw); err != nil {
				t.Fatalf("toolAskEscalate(%s): %v", tc.whyOwner, err)
			}
			waitFor(t, "escalated card pushed", func() bool { return e.pushesOf(ix.ID) == 1 })
			waitFor(t, "escalated ledger recorded", func() bool { return cardsToday(t, e.s)[tc.wantSrc].N == 1 })
			tally := todayLedgerTally(t, e.s)
			if tally.ByKind[cardCatNone] != 0 {
				t.Fatalf("escalated card recorded category-0 bugs: %+v", tally.Bugs)
			}
			if tally.ByKind[tc.wantCat] != 1 {
				t.Fatalf("escalated card ledger = %+v, want 1 in category %d", tally, tc.wantCat)
			}
			if err := e.s.resolve(ix.ID, proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "A"}}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

// A node cannot attach manager-owned evidence or spoof its way past supervisor routing.
func TestNodeInteractionStripsSpoofedDecisionClass(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()
	ix := proto.Interaction{
		ID: "ix_spoofed_node", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
		DecisionClass: proto.DecisionIrreversible, ContextView: []byte(`{"fallback":"Untrusted evidence"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	done := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.nodeInteraction(context.Background(), ix)
		done <- r
	}()
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	if shown := e.lastShown(ix.ID); shown.DecisionClass != "" || len(shown.ContextView) != 0 || !shown.Delegating {
		t.Fatalf("nodeInteraction kept spoofed metadata or failed to delegate: %+v", shown)
	}
	if e.pushesOf(ix.ID) != 0 {
		t.Fatalf("spoofed node permission pushed %d times", e.pushesOf(ix.ID))
	}
	allow := true
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// TestGenuineOwnerDecisionsPushAndHaveZeroLedgerBugs proves genuine owner decisions across all
// six classes (direction, only owner knows, outward as owner, money, irreversible, only owner in person)
// push normally to the owner and produce zero category-0 entries in the card ledger.
func TestGenuineOwnerDecisionsPushAndHaveZeroLedgerBugs(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	trustScreen := proto.Interaction{
		ID: "scr_owner_trust", MachineID: "mac", SessionID: "standalone-scr",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Quick safety check: Is this a project you trust?",
			Rev:      "r1",
			Options: []screen.Option{
				{Key: "1", Label: "Yes, I trust this folder", Keys: []string{"enter"}},
				{Key: "2", Label: "No, exit", Keys: []string{"down", "enter"}},
			},
		},
	}
	trustScreen.DecisionClass = ownercard.ScreenClass(trustScreen)

	deleteScreen := proto.Interaction{
		ID: "scr_owner_delete", MachineID: "mac", SessionID: "standalone-scr2",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Remove directory?",
			Command:  "rm -rf ./dist",
			Risk:     screen.RiskDelete,
			Warning:  "Deletes files",
			Rev:      "r2",
			Options: []screen.Option{
				{Key: "1", Label: "Yes", Keys: []string{"enter"}},
				{Key: "2", Label: "No", Keys: []string{"down", "enter"}},
			},
		},
	}
	deleteScreen.DecisionClass = ownercard.ScreenClass(deleteScreen)

	cards := []struct {
		ix      proto.Interaction
		wantSrc string
		wantCat int
	}{
		// 1: goals & direction
		{proto.Interaction{ID: "ix_dir_todo", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "todo_complete", SessionTitle: "Persona", DecisionClass: proto.DecisionDirection,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerDirection, cardCatDirection},
		// 2: only the owner knows
		{proto.Interaction{ID: "ix_knows_sub", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "subscription_save", SessionTitle: "Persona", DecisionClass: proto.DecisionOwnerKnows,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerKnows, cardCatOwnerKnows},
		// 3: outward as the owner (message_send + connector mail_send)
		{proto.Interaction{ID: "ix_out_msg", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "message_send", SessionTitle: "Persona", OutwardWrite: true, DecisionClass: proto.DecisionOutward,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOutboundWrite, cardCatOutward},
		{proto.Interaction{ID: "ix_out_mail", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "mail_send", SessionTitle: "Persona", OutwardWrite: true, DecisionClass: proto.DecisionOutward,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOutboundWrite, cardCatOutward},
		// 4: money
		{proto.Interaction{ID: "ix_money_buy", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "store_purchase", SessionTitle: "Persona", DecisionClass: proto.DecisionMoney,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerMoney, cardCatMoney},
		// 5: irreversible (cloud_host_action, mail_delete, todo_delete, RiskDelete screen)
		{proto.Interaction{ID: "ix_irrev_cloud", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "cloud_host_action", SessionTitle: "Persona", DecisionClass: proto.DecisionIrreversible,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerIrreversible, cardCatIrreversible},
		{proto.Interaction{ID: "ix_irrev_mail", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "mail_delete", SessionTitle: "Persona", DecisionClass: proto.DecisionIrreversible,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerIrreversible, cardCatIrreversible},
		{deleteScreen, cardOwnerIrreversible, cardCatIrreversible},
		// 6: only the owner in person (extension.ui, computer_lcu question, folder trust screen)
		{proto.Interaction{ID: "ix_person_ui", MachineID: "server", SessionID: "conv1", Kind: proto.IxPermission,
			ToolName: "extension.ui", SessionTitle: "Persona", DecisionClass: proto.DecisionInPerson,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerInPerson, cardCatInPerson},
		{proto.Interaction{ID: "ix_person_lcu", MachineID: "server", SessionID: "conv1", Kind: proto.IxQuestion,
			SessionTitle: "Persona", DecisionClass: proto.DecisionInPerson,
			Questions: []proto.Question{{Question: "Allow Calendar access?", Options: []proto.QuestionOption{{Label: "Allow"}, {Label: "Deny"}}}},
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, cardOwnerInPerson, cardCatInPerson},
		{trustScreen, cardOwnerInPerson, cardCatInPerson},
	}

	var dones []struct {
		id  string
		res proto.Resolution
		ch  <-chan proto.Resolution
	}
	allow := false
	for _, tc := range cards {
		if got := e.s.inputCardSource(tc.ix, false); got != tc.wantSrc {
			t.Fatalf("%s: inputCardSource = %q, want %q", tc.ix.ID, got, tc.wantSrc)
		}
		if e.s.internalCard(tc.ix) {
			t.Fatalf("%s: genuine owner card was classified as internal", tc.ix.ID)
		}
		ch := e.raise(tc.ix)
		waitFor(t, fmt.Sprintf("owner card %s pushed", tc.ix.ID), func() bool { return e.pushesOf(tc.ix.ID) == 1 })
		res := proto.Resolution{Allow: &allow}
		switch tc.ix.Kind {
		case proto.IxQuestion:
			res = proto.Resolution{Answers: map[string]string{tc.ix.Questions[0].Question: tc.ix.Questions[0].Options[0].Label}}
		case proto.IxScreen:
			res = proto.Resolution{Option: "2"}
		}
		dones = append(dones, struct {
			id  string
			res proto.Resolution
			ch  <-chan proto.Resolution
		}{tc.ix.ID, res, ch})
	}

	// Wait until all 11 owner pushes are recorded in the ledger.
	waitFor(t, "all owner cards recorded in ledger", func() bool {
		return todayLedgerTally(t, e.s).Total == len(cards)
	})
	tally := todayLedgerTally(t, e.s)
	if tally.ByKind[cardCatNone] != 0 {
		t.Fatalf("genuine owner cards produced category-0 ledger bugs: %+v", tally.Bugs)
	}
	for k, want := range map[int]int{
		cardCatDirection:    1,
		cardCatOwnerKnows:   1,
		cardCatOutward:      2,
		cardCatMoney:        1,
		cardCatIrreversible: 3,
		cardCatInPerson:     3,
	} {
		if tally.ByKind[k] != want {
			t.Errorf("category %d = %d, want %d (tally=%+v)", k, tally.ByKind[k], want, tally)
		}
	}
	for _, d := range dones {
		if err := e.s.resolve(d.id, d.res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, d.ch)
	}
}

type outboundSettingsMem struct {
	*fleetMem
}

func (m *outboundSettingsMem) FinishSettingInteraction(context.Context, string, string, proto.Resolution, *db.ApprovedSetting) (string, error) {
	return "resolved", nil
}

// TestOutboundSettingsApprovalStampsDecisionClass verifies createOutboundSettingsCard stamps
// every outward-message settings card (scope, identity, privacy) so none fall back to category-0 settings_change.
func TestOutboundSettingsApprovalStampsDecisionClass(t *testing.T) {
	st := &outboundSettingsMem{fleetMem: newFleetMem()}
	s, _ := newTaskServiceOn(t, st)

	cases := []struct {
		name      string
		body      string
		wantClass proto.DecisionClass
		wantSrc   string
	}{
		{"scope", outboundScopeRequest, proto.DecisionOutward, cardSettingsOutward},
		{"identity", `{"identity":"user"}`, proto.DecisionOutward, cardSettingsOutward},
		{"privacy", `{"privacy":"rules_only"}`, proto.DecisionDirection, cardSettingsDirection},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			card := postOutboundSettingsCard(t, s, tc.body)
			if card.DecisionClass != tc.wantClass {
				t.Fatalf("DecisionClass = %q, want %q", card.DecisionClass, tc.wantClass)
			}
			if got := s.inputCardSource(card, false); got != tc.wantSrc {
				t.Fatalf("inputCardSource = %q, want %q", got, tc.wantSrc)
			}
			if got := ownCardSource(card); got != tc.wantSrc {
				t.Fatalf("ownCardSource = %q, want %q", got, tc.wantSrc)
			}
		})
	}
}

// TestMemoryStandingBytesAndExtensionSettingsZeroCategoryZero pins guided cardless behavior for
// assistant.memory_extension_standing_bytes while confirming owner-approved settings and extension.<id> writes
// still push to the phone and record categories 1 and 2 with 0 settings_change bugs.
func TestMemoryStandingBytesAndExtensionSettingsZeroCategoryZero(t *testing.T) {
	e, ctx := newRouteEnv(t, nil, true), context.Background()
	e.f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Update memory bytes"})
	rawArgs, _ := json.Marshal(map[string]any{"action": "set", "key": memoryExtensionStandingSettingKey, "value": 16384})
	res := e.s.toolPersonaSettings(ctx, ToolCall{MachineID: "server", SessionID: "conv1"}, rawArgs)
	if got := e.s.settings(ctx).MemoryExtensionStandingBytes; res.IsError || len(e.s.pendingQuestions()) != 0 || got == nil || *got != 16384 {
		t.Fatalf("memory standing bytes guided write failed: %+v (pending=%d got=%v)", res, len(e.s.pendingQuestions()), got)
	}
	leaderArgs, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leader_acceptance_prompt", "value": "Check every criterion."})
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = e.s.toolPersonaSettings(callCtx, ToolCall{MachineID: "server", SessionID: "conv1"}, leaderArgs)
	}()
	var leaderIX proto.Interaction
	waitFor(t, "leaders card pushed", func() bool {
		for _, q := range e.s.pendingQuestions() {
			if q.ToolName == "persona_settings" && e.pushesOf(q.ID) == 1 {
				leaderIX = q
				return true
			}
		}
		return false
	})
	if leaderIX.DecisionClass != proto.DecisionDirection {
		t.Fatalf("leaders DecisionClass = %q, want %q", leaderIX.DecisionClass, proto.DecisionDirection)
	}
	allow := false
	if err := e.s.resolve(leaderIX.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	<-done
	waitFor(t, "settings_direction recorded", func() bool { return cardsToday(t, e.s)[cardSettingsDirection].N == 1 })

	// 2. extension.<id> setting card (as stamped by extmgr/self_settings.go via SettingDecisionClass).
	extSetting := proto.Interaction{
		ID: "ix_ext_setting_mem", MachineID: "server", SessionID: "conv1",
		Kind: proto.IxPermission, ToolName: "persona_settings", SessionTitle: "Persona",
		Summary:       "Extension memory limit: 4096 -> 16384",
		DecisionClass: proto.SettingDecisionClass("extension.enkeep-memory", "set", false),
		CreatedAt:     time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	extDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.askHub(ctx, extSetting)
		extDone <- r
	}()
	waitFor(t, "extension setting card pushed", func() bool { return e.pushesOf(extSetting.ID) == 1 })
	if err := e.s.resolve(extSetting.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, extDone)
	waitFor(t, "settings_owner_knows recorded", func() bool { return cardsToday(t, e.s)[cardSettingsOwnerKnows].N == 1 })

	tally := todayLedgerTally(t, e.s)
	if tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardSettingsChange] != 0 {
		t.Fatalf("settings_change regressions recorded category-0 bugs: %+v", tally.Bugs)
	}
	if tally.ByKind[cardCatDirection] != 1 || tally.ByKind[cardCatOwnerKnows] != 1 {
		t.Fatalf("unexpected ledger tally: %+v", tally)
	}
}

// TestUnparsedAndNonSupervisableScreenCardsClassifyInPerson verifies that terminal screen cards
// a supervisor cannot read or answer (unparsed Dialog==nil, free-text-only, empty question, or private)
// stamp DecisionInPerson at createScreenInteraction so they record category 6 (owner_in_person) instead
// of category-0 agent_question, while ordinary parsed dialogs stay untagged and route to supervisors.
func TestUnparsedAndNonSupervisableScreenCardsClassifyInPerson(t *testing.T) {
	t.Run("screenDecisionClass_matrix", func(t *testing.T) {
		cases := []struct {
			name string
			ix   proto.Interaction
			want proto.DecisionClass
		}{
			{
				name: "unparsed_raw_screen",
				ix:   proto.Interaction{Kind: proto.IxScreen, Screen: "Press any key to continue..."},
				want: proto.DecisionInPerson,
			},
			{
				name: "free_text_only_dialog",
				ix: proto.Interaction{
					Kind: proto.IxScreen,
					Dialog: &screen.Dialog{
						Question: "Enter verification code:",
						Options:  []screen.Option{{Key: "1", Label: "Type something", Kind: screen.KindTypeSomething}},
					},
				},
				want: proto.DecisionInPerson,
			},
			{
				name: "empty_question_dialog",
				ix: proto.Interaction{
					Kind: proto.IxScreen,
					Dialog: &screen.Dialog{
						Question: "   ",
						Options:  []screen.Option{{Key: "1", Label: "Yes"}},
					},
				},
				want: proto.DecisionInPerson,
			},
			{
				name: "private_ordinary_dialog",
				ix: proto.Interaction{
					Kind:    proto.IxScreen,
					Private: true,
					Dialog: &screen.Dialog{
						Question: "Select environment?",
						Options:  []screen.Option{{Key: "1", Label: "Staging"}, {Key: "2", Label: "Prod"}},
					},
				},
				want: proto.DecisionInPerson,
			},
			{
				name: "private_delete_dialog_keeps_irreversible",
				ix: proto.Interaction{
					Kind:    proto.IxScreen,
					Private: true,
					Dialog: &screen.Dialog{
						Question: "Delete database?",
						Risk:     screen.RiskDelete,
						Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
					},
				},
				want: proto.DecisionIrreversible,
			},
			{
				name: "secret_screen_keeps_agent_secret_form",
				ix:   proto.Interaction{Kind: proto.IxScreen, Secret: true, Screen: "Password:"},
				want: "",
			},
			{
				name: "ordinary_parsed_dialog_stays_routable",
				ix: proto.Interaction{
					Kind: proto.IxScreen,
					Dialog: &screen.Dialog{
						Question: "Make auto mode your default permission mode?",
						Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
					},
				},
				want: "",
			},
			{
				name: "non_screen_returns_empty",
				ix:   proto.Interaction{Kind: proto.IxQuestion, Summary: "Which branch?"},
				want: "",
			},
		}
		for _, tc := range cases {
			if got := ownercard.ScreenClass(tc.ix); got != tc.want {
				t.Errorf("%s: ownercard.ScreenClass = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	t.Run("unparsed_screen_after_upgrade_window_counts_in_person_zero_bugs", func(t *testing.T) {
		ft, n := newCardFleet(t, false)
		s := ft.s
		shortScreenUpgrade(s)
		s.fleet.upgradeFor = 100 * time.Millisecond // the window's length is not what this checks, only what happens after it
		n.setScreen("Waiting for interactive terminal confirmation...\n")
		blockSession(ft, proto.Session{SessionID: "s-unparsed", Agent: "claude"})

		waitFor(t, "unparsed screen card created", func() bool {
			_, ok := s.pendingIx("scr_mac_s-unparsed")
			return ok
		})
		ix, ok := s.pendingIx("scr_mac_s-unparsed")
		if !ok {
			t.Fatal("missing unparsed screen card")
		}
		if ix.DecisionClass != proto.DecisionInPerson {
			t.Fatalf("unparsed screen DecisionClass = %q, want %q", ix.DecisionClass, proto.DecisionInPerson)
		}
		if got := s.inputCardSource(ix, false); got != cardOwnerInPerson {
			t.Fatalf("unparsed screen inputCardSource = %q, want %q", got, cardOwnerInPerson)
		}
		waitFor(t, "unparsed screen pushed and counted as owner_in_person", func() bool {
			return cardsToday(t, s)[cardOwnerInPerson].N == 1
		})
		tally := todayLedgerTally(t, s)
		if tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentQuestion] != 0 {
			t.Fatalf("unparsed screen produced category-0 bugs: %+v", tally.Bugs)
		}
		if tally.ByKind[cardCatInPerson] != 1 {
			t.Fatalf("unparsed screen ledger = %+v, want 1 in category 6", tally)
		}
		s.finishInteraction(ix.ID)
	})
}

// TestNodeAndCodexPermissionDecisionClassAndAntiSpoofing verifies:
//  1. Six-class node/Codex permissions reserved for the owner by userApproval stamp DecisionClass
//     at ingress so they push normally with approval intact and count in categories 3/4/5 (0 agent_permission).
//  2. Ordinary permissions, local file edits, and Skill loads stay untagged and route to supervisors.
//  3. Spoofed DecisionClass/OutwardWrite from untrusted nodes/Codex cannot bypass supervisor routing.
func TestNodeAndCodexPermissionDecisionClassAndAntiSpoofing(t *testing.T) {
	t.Run("permissionClass_matrix", func(t *testing.T) {
		cases := []struct {
			name string
			ix   proto.Interaction
			want proto.DecisionClass
		}{
			{
				name: "bash_delete_word",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete user records permanently"},
				want: proto.DecisionIrreversible,
			},
			{
				name: "bash_outward_word",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"gh pr comment 12 --body ok"}`)},
				want: proto.DecisionOutward,
			},
			{
				name: "bash_money_word",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "购买云主机套餐"}, // i18n-ignore: synthetic owner-decision test payload
				want: proto.DecisionMoney,
			},
			{
				name: "tool_verb_delete",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "records_delete"},
				want: proto.DecisionIrreversible,
			},
			{
				name: "tool_verb_buy",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "plan_purchase"},
				want: proto.DecisionMoney,
			},
			{
				name: "tool_verb_send",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "chat_send"},
				want: proto.DecisionOutward,
			},
			{
				name: "ordinary_bash_stays_untagged",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"set -euo pipefail\nNAS_HOST=example.local\nssh $NAS_HOST uptime"}`)},
				want: "",
			},
			{
				name: "skill_load_stays_untagged",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Skill", ToolInput: json.RawMessage(`{"skill":"check","args":"不发送邮件"}`)}, // i18n-ignore: synthetic skill payload
				want: "",
			},
			{
				name: "local_file_edit_stays_untagged",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Write", ToolInput: json.RawMessage(`{"content":"delete old comment"}`)},
				want: "",
			},
			{
				name: "secret_permission_keeps_secret_form",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete", Secret: true},
				want: "",
			},
			{
				name: "outward_write_keeps_outbound_write",
				ix:   proto.Interaction{Kind: proto.IxPermission, ToolName: "Feishu", OutwardWrite: true, Summary: "delete"},
				want: "",
			},
		}
		for _, tc := range cases {
			if got := permissionClass(tc.ix); got != tc.want {
				t.Errorf("%s: permissionClass = %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	t.Run("nodeInteraction_six_class_pushes_with_zero_agent_permission_bugs", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		del := proto.Interaction{
			ID: "ix_node_delete", MachineID: "mac", SessionID: "standalone-agent",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete user records permanently",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		done := make(chan proto.Resolution, 1)
		go func() {
			r, _ := e.s.nodeInteraction(context.Background(), del)
			done <- r
		}()
		waitFor(t, "six-class delete permission pushed", func() bool { return e.pushesOf(del.ID) == 1 })
		waitFor(t, "owner_irreversible recorded", func() bool { return cardsToday(t, e.s)[cardOwnerIrreversible].N == 1 })
		if got := e.lastShown(del.ID); got.DecisionClass != proto.DecisionIrreversible || got.Delegating {
			t.Fatalf("delete permission shown = %+v, want DecisionIrreversible non-delegating", got)
		}
		tally := todayLedgerTally(t, e.s)
		if tally.ByKind[cardCatNone] != 0 || tally.Bugs[cardAgentPermission] != 0 {
			t.Fatalf("six-class delete permission produced category-0 bugs: %+v", tally.Bugs)
		}
		allow := false
		if err := e.s.resolve(del.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})

	t.Run("syncCodexInteractions_strips_spoofing_and_stamps_six_class", func(t *testing.T) {
		e := newRouteEnv(t, nil, true)
		now := time.Now().UTC()
		spoofedPerm := proto.Interaction{
			ID: "cx_spoof_perm", SessionID: "standalone-codex",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
			DecisionClass: proto.DecisionIrreversible,
			CreatedAt:     now, ExpiresAt: now.Add(time.Hour),
		}
		spoofedQ := proto.Interaction{
			ID: "cx_spoof_q", SessionID: "standalone-codex-q",
			Kind: proto.IxQuestion, OutwardWrite: true, DecisionClass: proto.DecisionOutward, ContextView: []byte(`{"fallback":"Untrusted evidence"}`),
			Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}, {Label: "dev"}}}},
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		realDelete := proto.Interaction{
			ID: "cx_real_del", SessionID: "standalone-codex-del",
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete archived snapshots permanently",
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		params, _ := json.Marshal(map[string]any{
			"interactions": []proto.Interaction{spoofedPerm, spoofedQ, realDelete},
		})
		e.s.syncCodexInteractions("mac", params)

		e.noticeWith("conv1", "interaction_id="+spoofedPerm.ID)
		waitFor(t, "spoofed codex question routed to conv1", func() bool {
			return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+spoofedQ.ID)
		})
		waitFor(t, "real codex delete pushed to owner", func() bool { return e.pushesOf(realDelete.ID) == 1 })
		waitFor(t, "codex delete recorded as owner_irreversible", func() bool {
			return cardsToday(t, e.s)[cardOwnerIrreversible].N == 1
		})
		e.settle()

		if shown := e.lastShown(spoofedPerm.ID); shown.DecisionClass != "" || !shown.Delegating {
			t.Fatalf("syncCodexInteractions did not strip spoofed DecisionClass: %+v", shown)
		}
		if shown := e.lastShown(spoofedQ.ID); shown.DecisionClass != "" || shown.OutwardWrite || len(shown.ContextView) != 0 || !shown.Delegating {
			t.Fatalf("syncCodexInteractions did not strip spoofed question flags: %+v", shown)
		}
		if e.pushesOf(spoofedPerm.ID) != 0 || e.pushesOf(spoofedQ.ID) != 0 {
			t.Fatalf("spoofed codex cards pushed: perm=%d q=%d", e.pushesOf(spoofedPerm.ID), e.pushesOf(spoofedQ.ID))
		}
		tally := todayLedgerTally(t, e.s)
		if tally.ByKind[cardCatNone] != 0 {
			t.Fatalf("codex cards recorded category-0 bugs: %+v", tally.Bugs)
		}
	})
}
