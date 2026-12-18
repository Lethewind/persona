//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cardSourceConsts are the card ledger source constants of card_layers.go (the const block that holds cardSecretForm).
func cardSourceConsts(t *testing.T) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "card_layers.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		out, holds := map[string]string{}, false
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			for i, n := range vs.Names {
				holds = holds || n.Name == "cardSecretForm"
				if i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					out[n.Name], _ = strconv.Unquote(lit.Value)
				} else if sel, ok := vs.Values[i].(*ast.SelectorExpr); ok {
					if v, ok := map[string]string{"CardSourceSpendingCap": platform.CardSourceSpendingCap, "CardSourceTerminalCooldown": platform.CardSourceTerminalCooldown}[sel.Sel.Name]; ok {
						out[n.Name] = v
					}
				}
			}
		}
		if holds {
			return out
		}
	}
	t.Fatal("card_layers.go has no const block with cardSecretForm")
	return nil
}

// Every source constant has a cardCategories kind in 0-7 (none missing-key 0), and the table names no source that is not a constant.
func TestCardCategoriesCoverEverySource(t *testing.T) {
	consts := cardSourceConsts(t)
	if len(consts) < 30 {
		t.Fatalf("read only %d source constants: %v", len(consts), consts)
	}
	values := map[string]string{}
	for name, v := range consts {
		if other, dup := values[v]; dup {
			t.Errorf("%s and %s are both %q", name, other, v)
		}
		values[v] = name
		cat, ok := cardCategories[v]
		if !ok {
			t.Errorf("source %s (%q) has no kind in cardCategories", name, v)
		}
		if cat < cardCatNone || cat > cardCatSubscribed {
			t.Errorf("source %s has kind %d, want 0-%d", name, cat, cardCatSubscribed)
		}
	}
	for src := range cardCategories {
		if _, ok := values[src]; !ok {
			t.Errorf("cardCategories names %q, which is no source constant", src)
		}
	}
}

// The kinds the decision-rights design gives the sources.
func TestCardCategoriesOfTheSixKinds(t *testing.T) {
	for src, want := range map[string]int{
		cardSecretForm: cardCatInPerson, cardAgentSecretForm: cardCatInPerson,
		cardOutboundWrite: cardCatOutward,
		cardPlanMoney:     cardCatMoney, cardPlanOutward: cardCatOutward, cardPlanIrreversible: cardCatIrreversible,
		cardLeaderNeedsUser: cardCatDirection, cardDecision: cardCatDirection, cardAskEscalated: cardCatDirection,
		cardDecisionDirection: cardCatDirection, cardDecisionOwnerKnows: cardCatOwnerKnows,
		cardOwnerTurnQuestion: cardCatOwnerKnows,
		cardDecisionOutward:   cardCatOutward, cardDecisionIrreversible: cardCatIrreversible,
		cardAskEscalatedDirection: cardCatDirection, cardAskEscalatedOwnerKnows: cardCatOwnerKnows,
		cardAskEscalatedOutward: cardCatOutward, cardAskEscalatedIrreversible: cardCatIrreversible,
		cardTodoRemind: cardCatSubscribed, cardHealthWater: cardCatSubscribed, cardPageAlert: cardCatSubscribed, cardExternalWatch: cardCatSubscribed, cardExternalReceipt: cardCatSubscribed, cardMinutesReady: cardCatSubscribed,
		cardDayRecap: cardCatSubscribed, cardBriefFallback: cardCatSubscribed, cardAgentDone: cardCatSubscribed, cardAgentCardsToOwner: cardCatSubscribed,
		cardConfirmOutbound: cardCatNone, cardSettingsChange: cardCatNone, cardAgentPermission: cardCatNone,
		cardAgentPlan: cardCatNone, cardAgentQuestion: cardCatNone, cardPlanWaiting: cardCatNone, cardAskUser: cardCatNone,
		cardToolPermission: cardCatNone, cardManagerQuestion: cardCatNone, cardTaskFailed: cardCatNone,
		cardUntagged: cardCatNone, "a source nobody named": cardCatNone,
	} {
		if got := cardCategoryOf(src); got != want {
			t.Errorf("%s: kind %d, want %d", src, got, want)
		}
	}
}

// A source is counted with its kind, a push no source was named for as untagged (none of the six); the pushes
// themselves go out as before.
func TestCardLedgerCountsPushesBySourceAndKind(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	s.noteCard(ctx, cardLeaderNeedsUser, Notification{SessionID: "conv1"})
	s.push(withCard(ctx, cardPlanWaiting), Notification{Title: "a plan waits", SessionID: "conv1"})
	s.push(withCard(ctx, cardPlanWaiting), Notification{Title: "another plan waits", SessionID: "conv1"})
	s.push(ctx, Notification{Title: "from nowhere"})
	sent := 0
	for _, n := range f.pushed() {
		if strings.Contains(n.Title, "plan waits") || n.Title == "from nowhere" {
			sent++
		}
	}
	if sent != 3 {
		t.Fatalf("%d of the pushes went out, want all 3: the ledger only records", sent)
	}
	got := cardsToday(t, s)
	if c := got[cardLeaderNeedsUser]; c.Category != cardCatDirection || c.N != 1 {
		t.Errorf("leader_needs_user = %+v, want kind 1 once", c)
	}
	if c := got[cardPlanWaiting]; c.Category != cardCatNone || c.N != 2 {
		t.Errorf("plan_waiting = %+v, want kind 0 twice", c)
	}
	if c := got[cardUntagged]; c.Category != cardCatNone || c.N != 1 {
		t.Errorf("untagged = %+v, want kind 0 once", c)
	}
}

// The counts are kept in the database: a manager started again reads them.
func TestCardLedgerSurvivesARestart(t *testing.T) {
	st := newFleetMem()
	s, _ := newTaskServiceOn(t, st)
	s.noteCard(context.Background(), cardSecretForm, Notification{SessionID: "lead1"})
	again, _ := newTaskServiceOn(t, st)
	if c := cardsToday(t, again)[cardSecretForm]; c.Category != cardCatInPerson || c.N != 1 {
		t.Fatalf("after a restart secret_form = %+v, want kind 6 once", c)
	}
}

// An Agent's card takes its source from its kind, the manager's own from what ask was told or from its tool.
func TestInputCardSource(t *testing.T) {
	s, _ := newQuietService(t)
	s.cardAsks.Store("ix_own", cardConfirmOutbound)
	for _, tc := range []struct {
		ix        proto.Interaction
		escalated bool
		want      string
	}{{proto.Interaction{ID: "ix_own", Kind: proto.IxPermission, ToolName: "agent_send"}, false, cardConfirmOutbound},
		{proto.Interaction{ID: "ix_a", Kind: proto.IxElicitation}, true, cardAgentSecretForm}, {proto.Interaction{ID: "ix_b", Kind: proto.IxQuestion, Secret: true}, false, cardAgentSecretForm},
		{proto.Interaction{ID: "ix_c", Kind: proto.IxPermission, ToolName: "Bash"}, true, cardAskEscalated}, {proto.Interaction{ID: "ix_d", Kind: proto.IxPermission, ToolName: "Bash"}, false, cardAgentPermission},
		{proto.Interaction{ID: "ix_gate_out", Kind: proto.IxPermission, ToolName: "Feishu", SessionTitle: "Project Chat", OutwardWrite: true}, false, cardOutboundWrite}, // trusted outward write cat 3
		{proto.Interaction{ID: "ix_gate_esc", Kind: proto.IxPermission, ToolName: "Feishu", SessionTitle: "Project Chat", OutwardWrite: true}, true, cardOutboundWrite},
		{proto.Interaction{ID: "ix_gate_persona", Kind: proto.IxPermission, ToolName: "Feishu", SessionTitle: "Persona", OutwardWrite: true}, false, cardOutboundWrite},
		// Text wording alone never elevates an untagged agent permission to outbound_write.
		{proto.Interaction{ID: "ix_untagged_text", Kind: proto.IxPermission, ToolName: "Feishu", SessionTitle: "Project Chat", Summary: "Send a message as you", OutwardWrite: false}, false, cardAgentPermission},
		// Non-permission kinds ignore OutwardWrite.
		{proto.Interaction{ID: "ix_q_out", Kind: proto.IxQuestion, OutwardWrite: true}, false, cardAgentQuestion}, {proto.Interaction{ID: "ix_plan_out", Kind: proto.IxPlan, OutwardWrite: true}, false, cardAgentPlan},
		{proto.Interaction{ID: "ix_e", Kind: proto.IxPlan}, false, cardAgentPlan}, {proto.Interaction{ID: "ix_f", Kind: proto.IxQuestion, ToolName: "ask_user"}, false, cardAskUser}, {proto.Interaction{ID: "ix_g", Kind: proto.IxScreen}, false, cardAgentQuestion},
		{proto.Interaction{ID: "ix_h", Kind: proto.IxPermission, ToolName: "persona_settings", SessionTitle: "Persona", Fields: []proto.Field{{Key: "value"}}}, false, cardSettingsChange}, // settings card
		{proto.Interaction{ID: "ix_i", Kind: proto.IxPermission, ToolName: "repository_add", SessionTitle: "Persona"}, false, cardRepositoryAdd},
		{proto.Interaction{ID: "ix_j", Kind: proto.IxPermission, ToolName: "mail_send", SessionTitle: "Persona"}, false, cardOutboundWrite},
		{proto.Interaction{ID: "ix_k", Kind: proto.IxPermission, ToolName: "github_comment", SessionTitle: "Persona"}, false, cardOutboundWrite},
		{proto.Interaction{ID: "ix_l", Kind: proto.IxPermission, ToolName: "iphone_do", SessionTitle: "Persona"}, false, cardDeviceControl},
		{proto.Interaction{ID: "ix_m", Kind: proto.IxPermission, ToolName: "extension.ui", SessionTitle: "Persona"}, false, cardExtensionApproval}} {
		got := s.inputCardSource(tc.ix, tc.escalated)
		if got != tc.want {
			t.Errorf("%s: source %q, want %q", tc.ix.ID, got, tc.want)
		}
		if _, ok := cardCategories[got]; !ok {
			t.Errorf("source %s has no kind in cardCategories", got)
		}
	}
}

// Push level follows ownership: non-owner and subscribed cards wait as P1, the six owner classes interrupt as P0; ask_user priority and internal execution questions are both P1.
func TestCardPushLevel(t *testing.T) {
	ask := func(input string) proto.Interaction {
		return proto.Interaction{ID: "ix_ask", Kind: proto.IxQuestion, ToolName: cardAskUser, ToolInput: json.RawMessage(input)}
	}
	cases := []struct {
		name string
		ix   proto.Interaction
		want string
	}{{"agent permission is non-owner", proto.Interaction{ID: "ix_perm", Kind: proto.IxPermission, ToolName: "Bash"}, assistantwire.LevelP1},
		{"agent question is non-owner", proto.Interaction{ID: "ix_question", Kind: proto.IxQuestion, ToolName: "work_card"}, assistantwire.LevelP1}, {"agent plan is non-owner", proto.Interaction{ID: "ix_plan", Kind: proto.IxPlan}, assistantwire.LevelP1},
		{"internal ask_user", ask(`{"decision_scope":"internal"}`), assistantwire.LevelP1}, {"priority ask_user", ask(`{"why_owner":"priority"}`), assistantwire.LevelP1},
		{"acceptance ask_user", ask(`{"why_owner":"acceptance"}`), assistantwire.LevelP0}, {"owner knowledge ask_user", ask(`{"why_owner":"only_owner_knows"}`), assistantwire.LevelP0},
		{"outward ask_user", ask(`{"why_owner":"visible_to_others"}`), assistantwire.LevelP0}, {"irreversible ask_user", ask(`{"why_owner":"irreversible"}`), assistantwire.LevelP0},
		{"personal unlock owner action", ask(`{"owner_action":"personal_unlock"}`), assistantwire.LevelP0},
		{"login owner action", ask(`{"owner_action":"login"}`), assistantwire.LevelP0}, {"second factor owner action", ask(`{"owner_action":"second_factor"}`), assistantwire.LevelP0},
		{"experience check owner action", ask(`{"owner_action":"experience_check"}`), assistantwire.LevelP0}, {"spending owner action", ask(`{"owner_action":"spending"}`), assistantwire.LevelP0},
		{"a secret or form is in person", proto.Interaction{ID: "ix_secret", Kind: proto.IxQuestion, Secret: true}, assistantwire.LevelP0},
		{"an outward write is owner's", proto.Interaction{ID: "ix_out", Kind: proto.IxPermission, OutwardWrite: true}, assistantwire.LevelP0}, {"a trusted direction card", proto.Interaction{ID: "ix_direction", Kind: proto.IxPermission, ToolName: "persona_settings",
			SessionTitle: "Persona", DecisionClass: proto.DecisionDirection}, assistantwire.LevelP0}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cardPushLevel(tc.ix); got != tc.want {
				t.Fatalf("cardPushLevel() = %q, want %q", got, tc.want)
			}
		})
	}
} // The per-category source loop lives in cardpolicy (TestCategoryPushLevelMatrix).
// Day report totals all/six kinds/none-by-source (most first), rows use the table's current kind; sent to main once daily from briefing time, kept quiet: no owner push or session message.
func TestCardLedgerReportGoesToTheMainConversationWithoutAPush(t *testing.T) {
	s, f := newQuietService(t)
	ctx := context.Background()
	loc := s.location(ctx)
	today := time.Now().In(loc)
	yesterday := today.AddDate(0, 0, -1)
	s.countCard(ctx, yesterday, cardCount{Source: cardAgentPermission, Category: cardCatNone, Owner: "lead1", N: 2})
	s.countCard(ctx, yesterday, cardCount{Source: cardDecision, Category: cardCatDirection, Owner: "lead1", N: 1})
	pushes := len(f.pushed())
	sends := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 0
		for _, c := range f.calls {
			if c.Method == DeviceSessionSend {
				n++
			}
		}
		return n
	}
	sent := sends()
	early := time.Date(today.Year(), today.Month(), today.Day(), 0, 1, 0, 0, loc)
	s.reportCardLedger(ctx, early)
	if n := len(laterFor(s, "conv1")); n != 0 {
		t.Fatalf("%d kept before the morning briefing's time", n)
	}
	late := time.Date(today.Year(), today.Month(), today.Day(), 23, 30, 0, 0, loc)
	s.reportCardLedger(ctx, late)
	s.reportCardLedger(ctx, late.Add(10*time.Minute)) // once a day
	kept := laterFor(s, "conv1")
	if len(kept) != 1 {
		t.Fatalf("%d kept for the main conversation, want the one report: %+v", len(kept), kept)
	}
	if !kept[0].Internal {
		t.Error("the card ledger report is not marked internal")
	}
	if shown, _ := s.queuedRelays(); len(shown["conv1"]) != 0 {
		t.Fatalf("the card ledger report is shown above the composer: %v", shown["conv1"])
	}
	if !strings.Contains(kept[0].Text, "Card ledger for "+yesterday.Format(time.DateOnly)) ||
		!strings.Contains(kept[0].Text, "None of the six (each one a bug): 2 — agent_permission×2.") || !strings.Contains(kept[0].Text, "1 goals and direction: 1 — decision×1\n") {
		t.Errorf("report:\n%s", kept[0].Text)
	}
	if n := len(f.pushed()); n != pushes {
		t.Errorf("%d push(es) after the report, want none: it is the main conversation's, not the owner's", n-pushes)
	}
	if n := sends(); n != sent {
		t.Errorf("%d message(s) sent into a session, want none: the report waits without waking anyone", n-sent)
	}
}
func seedDecisionForLedgerTest(s *Service, id, whyOwner string) {
	now := time.Now().UTC()
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos[id] = &Todo{ID: id, Title: "Decision " + id, Origin: "lead1", CreatedAt: now}
	s.todos.mu.Unlock()
	s.accept.mu.Lock()
	s.accept.loaded = true
	if s.accept.asks == nil {
		s.accept.asks = map[string]*acceptAsk{}
	}
	s.accept.asks[id] = &acceptAsk{Conclusion: true, Outcome: outcomeDecide, Reason: "Choose the next step", Recommend: "Option A", WhyOwner: whyOwner, AskedAt: now}
	s.accept.mu.Unlock()
}

// Pushes count only after NotifyRequest succeeds: held (Held==true) raise the separate Held tally, not totals/Bugs; failed count in neither; legacy zero-value result (Held==false) counts as pushed.
func TestCardLedgerSkipsHeldPushes(t *testing.T) {
	st := newFleetMem()
	s, f := newTaskServiceOn(t, st)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = ""; v.Leaders = nil }) // Disable non-owner routing so remindReply hits the fallback NotifyRequest path directly.
	seedDecisionForLedgerTest(s, "todo_held", whyPriority)
	f.mu.Lock() // 1) Hub push grading holds every push (err == nil && res.Held == true).
	f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
	f.mu.Unlock()
	if _, err := s.pushResult(withCard(ctx, cardAskHeld), Notification{Title: "held reminder", SessionID: "conv1"}); err != nil {
		t.Fatalf("pushResult held: %v", err)
	}
	s.deliverCard(cardAgentDone, Notification{Kind: assistantwire.NotifyDone, Title: "done held", SessionID: "sess1"})
	waitFor(t, "deliverCard held recorded", func() bool { return cardsToday(t, s)[cardAgentDone].Held == 1 })
	if sent, err := s.pushDecisionErr(ctx, "todo_held"); err != nil || !sent {
		t.Fatalf("pushDecisionAbout held: sent=%v err=%v", sent, err)
	}
	if _, err := (healthHost{s: s}).Notify(ctx, Notification{Kind: assistantwire.NotifyHealthWater, Title: "water", SessionID: "conv1"}); err != nil {
		t.Fatalf("healthHost.Notify held: %v", err)
	}
	if err := s.remindReply("mac", proto.Session{SessionID: "sess_reply", Title: "Agent", Asks: "ready?", UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("remindReply held: %v", err)
	}
	recNote := Notification{ID: "ntf_minutes_rec1_1", Kind: NotifyPush, Title: "Minutes", SessionID: "conv1"}
	if err := (recordingHost{s: s}).Notify(ctx, recNote); err != nil {
		t.Fatalf("recordingHost.Notify held: %v", err)
	}
	(recordingHost{s: s}).NoteCard(ctx, cardMinutesReady, recNote)
	got := cardsToday(t, s)
	for _, src := range []string{cardAskHeld, cardAgentDone, cardDecisionDirection, cardHealthWater, cardAgentReply, cardMinutesReady} {
		c := got[src]
		if c.N != 0 || c.Held != 1 {
			t.Errorf("held %s = %+v, want N=0 Held=1", src, c)
		}
	}
	day := time.Now().In(s.location(ctx)).Format(time.DateOnly)
	rows := s.cardsOn(ctx, day)
	tally := tallyCards(rows)
	if tally.Total != 0 || len(tally.Bugs) != 0 || tally.Held != 6 {
		t.Fatalf("held-only tally = %+v, want Total=0 Bugs=0 Held=6", tally)
	}
	report := cardLedgerReport(day, rows)
	if !strings.Contains(report, "Pushed to the owner's phone: 0.") || !strings.Contains(report, "None of the six (each one a bug): 0.") ||
		!strings.Contains(report, "Held by push grading (not pushed to phone): 6 — ") || strings.Contains(report, "platform defect") {
		t.Fatalf("unexpected held-only report:\n%s", report)
	}
	again, _ := newTaskServiceOn(t, st) // Held counts survive a restart through assistant.card_ledger.
	if c := cardsToday(t, again)[cardAskHeld]; c.N != 0 || c.Held != 1 {
		t.Fatalf("after restart ask_held = %+v, want N=0 Held=1", c)
	}
	errLogged := make(chan struct{}, 1) // 2) NotifyRequest errors record in neither N nor Held.
	prevLog := s.logf
	s.logf = func(format string, args ...any) {
		if strings.HasPrefix(format, "assistant: push:") {
			select {
			case errLogged <- struct{}{}:
			default:
			}
		}
		if prevLog != nil {
			prevLog(format, args...)
		}
	}
	f.mu.Lock()
	f.notifyResult = NotifyResult{}
	f.refuseNotify = errors.New("hub refused")
	f.mu.Unlock()
	if _, err := s.pushResult(withCard(ctx, cardTodoRemind), Notification{Title: "err remind", SessionID: "conv1"}); err == nil {
		t.Fatal("expected pushResult error")
	}
	s.deliverCard(cardBriefFallback, Notification{Kind: assistantwire.NotifyDone, Title: "err brief", SessionID: "sess2"})
	select {
	case <-errLogged:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for deliverCard error log")
	}
	if _, err := s.pushDecisionErr(ctx, "todo_held"); err == nil {
		t.Fatal("expected pushDecisionAbout error")
	}
	if _, err := (healthHost{s: s}).Notify(ctx, Notification{Kind: assistantwire.NotifyHealthWater, Title: "water err", SessionID: "conv1"}); err == nil {
		t.Fatal("expected healthHost.Notify error")
	}
	if err := s.remindReply("mac", proto.Session{SessionID: "sess_reply_err", Title: "Agent", Asks: "ready?", UpdatedAt: time.Now().UTC()}); err == nil {
		t.Fatal("expected remindReply error")
	}
	afterErr := cardsToday(t, s)
	if c := afterErr[cardTodoRemind]; c.N != 0 || c.Held != 0 {
		t.Errorf("failed todo_remind = %+v, want N=0 Held=0", c)
	}
	if c := afterErr[cardBriefFallback]; c.N != 0 || c.Held != 0 {
		t.Errorf("failed brief_fallback = %+v, want N=0 Held=0", c)
	}
	if c := afterErr[cardDecisionDirection]; c.N != 0 || c.Held != 1 {
		t.Errorf("failed decision_direction = %+v, want unchanged N=0 Held=1", c)
	}
	if c := afterErr[cardHealthWater]; c.N != 0 || c.Held != 1 {
		t.Errorf("failed health_water = %+v, want unchanged N=0 Held=1", c)
	}
	if c := afterErr[cardAgentReply]; c.N != 0 || c.Held != 1 {
		t.Errorf("failed agent_reply = %+v, want unchanged N=0 Held=1", c)
	}
	f.mu.Lock() // 3) Legacy hub response (zero-value NotifyResult, Held == false) counts as pushed to phone.
	f.refuseNotify = nil
	f.notifyResult = NotifyResult{}
	f.mu.Unlock()
	if _, err := s.pushResult(withCard(ctx, cardTodoRemind), Notification{Title: "ok remind", SessionID: "conv1"}); err != nil {
		t.Fatalf("pushResult ok: %v", err)
	}
	if c := cardsToday(t, s)[cardTodoRemind]; c.N != 1 || c.Held != 0 || c.Category != cardCatSubscribed {
		t.Fatalf("legacy ok todo_remind = %+v, want N=1 Held=0 cat=%d", c, cardCatSubscribed)
	}
}

// Decisions and ask_escalate map to fixed per-why_owner sources (1/2/3/5), keeping legacy cardDecision/cardAskEscalated/cardLeaderNeedsUser for 8-day historical JSON rows.
func TestDecisionAndEscalatedCategorizedByWhyOwner(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	cases := []struct {
		why             string
		wantDecisionSrc string
		wantEscSrc      string
		wantCat         int
	}{{whyPriority, cardDecisionDirection, cardAskEscalatedDirection, cardCatDirection}, {whyAcceptance, cardDecisionDirection, cardAskEscalatedDirection, cardCatDirection},
		{whyOnlyOwnerKnow, cardDecisionOwnerKnows, cardAskEscalatedOwnerKnows, cardCatOwnerKnows}, {whyVisible, cardDecisionOutward, cardAskEscalatedOutward, cardCatOutward},
		{whyIrreversible, cardDecisionIrreversible, cardAskEscalatedIrreversible, cardCatIrreversible}, {"", cardDecision, cardAskEscalated, cardCatDirection}, {"unknown_legacy", cardDecision, cardAskEscalated, cardCatDirection}}
	for i, tc := range cases {
		todoID := "todo_why_" + strconv.Itoa(i)
		seedDecisionForLedgerTest(s, todoID, tc.why)
		if sent, err := s.pushDecisionErr(ctx, todoID); err != nil || !sent {
			t.Fatalf("why=%q pushDecisionAbout: sent=%v err=%v", tc.why, sent, err)
		}
		if got := decisionCardSource(tc.why); got != tc.wantDecisionSrc {
			t.Errorf("decisionCardSource(%q) = %q, want %q", tc.why, got, tc.wantDecisionSrc)
		}
		if got := cardCategoryOf(tc.wantDecisionSrc); got != tc.wantCat {
			t.Errorf("cardCategoryOf(%q) = %d, want %d", tc.wantDecisionSrc, got, tc.wantCat)
		}
		if got := escalatedCardSource(tc.why); got != tc.wantEscSrc {
			t.Errorf("escalatedCardSource(%q) = %q, want %q", tc.why, got, tc.wantEscSrc)
		}
		if got := cardCategoryOf(tc.wantEscSrc); got != tc.wantCat {
			t.Errorf("cardCategoryOf(%q) = %d, want %d", tc.wantEscSrc, got, tc.wantCat)
		}
		perm := proto.Interaction{ID: "ix_esc_" + strconv.Itoa(i), Kind: proto.IxPermission, ToolName: "Bash"}
		if got := s.inputCardSourceWithWhy(perm, true, tc.why); got != tc.wantEscSrc {
			t.Errorf("inputCardSourceWithWhy(%q) = %q, want %q", tc.why, got, tc.wantEscSrc)
		}
	}
	if got := s.inputCardSourceWithWhy(proto.Interaction{ID: "ix_sec", Kind: proto.IxQuestion, Secret: true}, true, whyPriority); got != cardAgentSecretForm { // secret/outward beats escalated
		t.Errorf("secret escalated = %q, want %q", got, cardAgentSecretForm)
	}
	if got := s.inputCardSourceWithWhy(proto.Interaction{ID: "ix_out", Kind: proto.IxPermission, OutwardWrite: true}, true, whyPriority); got != cardOutboundWrite {
		t.Errorf("outward escalated = %q, want %q", got, cardOutboundWrite)
	}
	got := cardsToday(t, s)
	for src, want := range map[string]struct{ cat, n int }{
		cardDecisionDirection:  {cardCatDirection, 2}, // priority + acceptance
		cardDecisionOwnerKnows: {cardCatOwnerKnows, 1}, cardDecisionOutward: {cardCatOutward, 1}, cardDecisionIrreversible: {cardCatIrreversible, 1},
		cardDecision: {cardCatDirection, 2}, // "" + unknown_legacy
	} {
		if c := got[src]; c.Category != want.cat || c.N != want.n {
			t.Errorf("ledger[%s] = %+v, want cat=%d n=%d", src, c, want.cat, want.n)
		}
	}
}
