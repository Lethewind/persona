package hub

import (
	"context"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type trackSettingsStore struct {
	*settingsStore
	tracks []db.Track
}

func (s *trackSettingsStore) Tracks(context.Context) ([]db.Track, error) { return s.tracks, nil }

type ledgerKey struct {
	source   string
	category int
	owner    string
}

func readCardLedgerCounts(t *testing.T, st *settingsStore) map[ledgerKey]int {
	t.Helper()
	var byDay map[string][]assistantwire.CardLedgerCount
	if _, err := st.Setting(context.Background(), "assistant.card_ledger", &byDay); err != nil {
		t.Fatalf("read assistant.card_ledger: %v", err)
	}
	counts := map[ledgerKey]int{}
	for _, rows := range byDay {
		for _, r := range rows {
			if r.Held != 0 || r.N <= 0 {
				t.Fatalf("unexpected held or empty ledger row: %+v", r)
			}
			counts[ledgerKey{r.Source, r.Category, r.Owner}] += r.N
		}
	}
	return counts
}

// End-to-end verification of unified device_control routing over the real hub bus and assistant service:
//  1. Space conversation -> space supervisor -> main (climbing on timeout, never pushing to owner's phone);
//  2. Direction lead (e.g. infra reading UserNotificationCenter) -> main -> interaction_answer Allow/Deny works;
//  3. Main conversation -> independent BackgroundSupervisor (never self-approved, never pushed to owner's phone);
//  4. Owner-six-class device control (1Password, iPhone payment/delete/send_message/password, computer_run delete)
//     pushes straight to the owner, counts in categories 3-6 (0 device_control bugs), and refuses supervisor Allow;
//  5. External OAuth/SSO auth-link questions push straight to the owner and count as category 6 (owner_in_person).
func TestDeviceControlUnifiedEscalationChainOverBus(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(50*time.Millisecond, 200*time.Millisecond, 100*time.Millisecond))

	h := newTestHub(t)
	h.bus.idents = &memIdents{}
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)

	n := newAssistantNode(t, h)
	n.m.info.Home = "/home/me"
	n.m.online = true
	now := time.Now().UTC()
	spaceDir := "/home/me/.persona/tracks/ops"
	editSessions(n.m, func([]proto.Session) []proto.Session {
		return []proto.Session{
			{SessionID: "main-1", MachineID: "server", Assistant: true, Cwd: convDir, Title: "Persona", Status: proto.StatusIdle, UpdatedAt: now},
			{SessionID: "bg-1", MachineID: "server", Assistant: true, Cwd: convDir, Title: "Background", Status: proto.StatusIdle, UpdatedAt: now},
			{SessionID: "lead-ops", MachineID: "server", Assistant: true, Cwd: spaceDir, Space: "ops", Title: "Ops Lead", Status: proto.StatusIdle, UpdatedAt: now},
			{SessionID: "chat-ops", MachineID: "server", Assistant: true, Cwd: spaceDir, Space: "ops", Title: "Ops Research", Status: proto.StatusIdle, UpdatedAt: now},
			{SessionID: "lead-infra", MachineID: "server", Assistant: true, Cwd: convDir, Title: "Infra Lead", Status: proto.StatusIdle, UpdatedAt: now},
		}
	})
	for _, id := range []string{"main-1", "bg-1", "lead-ops", "chat-ops", "lead-infra"} {
		n.known[id] = true
	}

	// A conversation holds one seat: lead-ops the ops space's (the Supervisor projection), lead-infra a direction.
	st := &trackSettingsStore{settingsStore: &settingsStore{vals: map[string][]byte{}},
		tracks: []db.Track{{Slug: "ops", Kind: "orchestration", Title: "Ops", Template: "assistant", Supervisor: "lead-ops"}}}
	if err := st.PutSetting(context.Background(), "assistant", assistant.Settings{
		MachineID:            "server",
		Main:                 "main-1",
		BackgroundSupervisor: "bg-1",
		Leaders:              []string{"lead-infra"},
		Timezone:             "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	a := dialAssistantWithStore(t, h, srv.URL, false, st)
	ctx := context.Background()

	hasRelayTo := func(to, cardID string) bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, s := range n.sends {
			if sid, _ := s["session_id"].(string); sid == to {
				if text, _ := s["text"].(string); strings.Contains(text, "interaction_id="+cardID) {
					return true
				}
			}
		}
		return false
	}

	answerAs := func(self, sessionID, cardID string, allow bool, reason string) proto.ToolResult {
		raw, _ := json.Marshal(map[string]any{
			"machine": "server", "session_id": sessionID, "interaction_id": cardID,
			"allow": allow, "reason": reason,
		})
		return a.svc.Tool(ctx, assistantwire.ToolCall{
			Name: "interaction_answer", MachineID: "server", SessionID: self, Arguments: raw,
		})
	}

	type outcome struct {
		proto.Resolution
		err error
	}
	ask := func(ix proto.Interaction) <-chan outcome {
		done := make(chan outcome, 1)
		go func() {
			res, err := a.svc.AskCard(t.Context(), ix)
			done <- outcome{res, err}
		}()
		return done
	}

	// 1. Space conversation (chat-ops) -> space supervisor (lead-ops) -> climbs to main (main-1) via ask_escalate
	// without why_owner (never pushing to the owner); main cannot escalate to the owner without why_owner; main
	// approves via interaction_answer and receives AnsweredByAssistant.
	spaceCard := proto.Interaction{
		ID: "ix_dc_space", MachineID: "server", SessionID: "chat-ops", Kind: proto.IxPermission,
		ToolName: "computer_run", SessionTitle: "Persona", Cwd: spaceDir,
		Summary:   `Allow operating "Calculator" on "Mac"?`,
		ToolInput: json.RawMessage(`{"machine":"mac","steps":[{"click":{"app":"Calculator","name":"7"}}]}`),
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	spaceDone := ask(spaceCard)
	eventually(t, 5*time.Second, "space device_control relayed to space supervisor lead-ops", func() bool {
		return hasRelayTo("lead-ops", spaceCard.ID)
	})
	// Space supervisor escalates one rung up the chain (without why_owner) -> climbs to main-1, never the owner.
	escArgs, _ := json.Marshal(map[string]any{"interaction_id": spaceCard.ID, "reason": "need main conversation review"})
	if res := a.svc.Tool(ctx, assistantwire.ToolCall{
		Name: "ask_escalate", MachineID: "server", SessionID: "lead-ops", Arguments: escArgs,
	}); res.IsError {
		t.Fatalf("lead-ops could not hand device_control card up the chain: %+v", res)
	}
	eventually(t, 5*time.Second, "space device_control climbed to main-1", func() bool {
		return hasRelayTo("main-1", spaceCard.ID)
	})
	// Main cannot push a non-owner device_control card to the owner without why_owner.
	if res := a.svc.Tool(ctx, assistantwire.ToolCall{
		Name: "ask_escalate", MachineID: "server", SessionID: "main-1", Arguments: escArgs,
	}); !res.IsError {
		t.Fatalf("main-1 escalated non-owner device_control card to owner without why_owner: %+v", res)
	}
	// Self-approval by chat-ops must be refused.
	if res := answerAs("chat-ops", "chat-ops", spaceCard.ID, true, "self"); !res.IsError {
		t.Fatalf("caller self-approved its own device_control card: %+v", res)
	}
	// Approval by main-1 succeeds and returns AnsweredByAssistant.
	if res := answerAs("main-1", "chat-ops", spaceCard.ID, true, "approved calculator action"); res.IsError {
		t.Fatalf("main-1 could not approve climbed device_control card: %+v", res)
	}
	gotSpace := <-spaceDone
	if gotSpace.err != nil || gotSpace.Allow == nil || !*gotSpace.Allow || gotSpace.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("space card resolution = %+v, want assistant allow", gotSpace)
	}

	// 2. Direction lead (lead-infra) reading UserNotificationCenter -> routes to main-1 (even after SessionTitle
	// resolves from "Persona" to "Infra Lead") and honors supervisor denial with reason.
	leadCard := proto.Interaction{
		ID: "ix_dc_lead_unc", MachineID: "server", SessionID: "lead-infra", Kind: proto.IxPermission,
		ToolName: "computer_state", SessionTitle: "Persona", Cwd: convDir,
		Summary:   `Allow reading "UserNotificationCenter" on "Mac"?`,
		ToolInput: json.RawMessage(`{"machine":"mac","app":"UserNotificationCenter"}`),
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
	}
	leadDone := ask(leadCard)
	eventually(t, 5*time.Second, "lead computer_state relayed to main-1", func() bool {
		return hasRelayTo("main-1", leadCard.ID)
	})
	if res := answerAs("main-1", "lead-infra", leadCard.ID, false, "notification read not needed"); res.IsError {
		t.Fatalf("main-1 could not deny lead device_control card: %+v", res)
	}
	gotLead := <-leadDone
	if gotLead.err != nil || gotLead.Allow == nil || *gotLead.Allow || gotLead.AnsweredBy != proto.AnsweredByAssistant || !strings.Contains(gotLead.Reason, "not needed") {
		t.Fatalf("lead card resolution = %+v, want assistant deny with reason", gotLead)
	}

	// 3. Main conversation (main-1) calling computer_state -> routes to independent BackgroundSupervisor (bg-1),
	// refuses main-1 self-approval, and allows bg-1 to approve.
	mainCard := proto.Interaction{
		ID: "ix_dc_main", MachineID: "server", SessionID: "main-1", Kind: proto.IxPermission,
		ToolName: "computer_state", SessionTitle: "Persona", Cwd: convDir,
		Summary:   `Allow reading whole screen on "Mac"?`,
		ToolInput: json.RawMessage(`{"machine":"mac"}`),
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
	}
	mainDone := ask(mainCard)
	eventually(t, 5*time.Second, "main device_control relayed to bg-1", func() bool {
		return hasRelayTo("bg-1", mainCard.ID)
	})
	if res := answerAs("main-1", "main-1", mainCard.ID, true, "self"); !res.IsError {
		t.Fatalf("main-1 self-approved its own device_control card: %+v", res)
	}
	if res := answerAs("bg-1", "main-1", mainCard.ID, true, "approved screen check"); res.IsError {
		t.Fatalf("bg-1 could not approve main-1 device_control card: %+v", res)
	}
	gotMain := <-mainDone
	if gotMain.err != nil || gotMain.Allow == nil || !*gotMain.Allow || gotMain.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("main card resolution = %+v, want bg-1 assistant allow", gotMain)
	}

	// The three supervised cards must leave the ledger empty.
	want := map[ledgerKey]int{}
	checkLedger := func(id string) {
		t.Helper()
		if got := readCardLedgerCounts(t, st.settingsStore); !maps.Equal(got, want) {
			t.Fatalf("%s: ledger = %v, want %v", id, got, want)
		}
	}
	checkLedger(mainCard.ID)

	// Pending is visible before the asynchronous notify request. The hub
	// rejects a push for a resolved card, so wait for this card's entry first.
	awaitPush := func(ix proto.Interaction, source string, category int) {
		t.Helper()
		want[ledgerKey{source, category, ix.SessionID}]++
		eventually(t, 5*time.Second, "ledger entry for "+ix.ID+" ("+source+")", func() bool {
			return maps.Equal(readCardLedgerCounts(t, st.settingsStore), want)
		})
		if p, ok := h.pendingInteraction(ix.ID); !ok || p.Delegating || !p.CreatedAt.Equal(ix.CreatedAt) {
			t.Fatalf("%s no longer pending for the owner", ix.ID)
		}
	}

	// 4. Owner-six-class exceptions go straight to the owner (Delegating=false), refuse supervisor Allow,
	// and record in categories 3-6 with zero category-0 bugs.
	ownerCases := []struct {
		id      string
		tool    string
		summary string
		input   string
		class   proto.DecisionClass
		wantSrc string
		wantCat int
	}{
		{
			id: "ix_dc_1p", tool: "computer_state", summary: `Allow reading "1Password" on "Mac"?`,
			input: `{"machine":"mac","app":"1Password"}`, class: proto.DecisionInPerson,
			wantSrc: "owner_in_person", wantCat: 6,
		},
		{
			id: "ix_dc_pay", tool: "iphone_do", summary: `Tap "Pay $10" in Wallet`,
			input: `{"needs":["payment"]}`, class: proto.DecisionMoney,
			wantSrc: "owner_money", wantCat: 4,
		},
		{
			id: "ix_dc_del", tool: "computer_run", summary: `Click "Delete" in Notes`,
			input:   `{"machine":"mac","steps":[{"click":{"app":"Notes","name":"Delete"}}]}`,
			wantSrc: "owner_irreversible", wantCat: 5,
		},
	}
	for _, tc := range ownerCases {
		ix := proto.Interaction{
			ID: tc.id, MachineID: "server", SessionID: "lead-ops", Kind: proto.IxPermission,
			ToolName: tc.tool, SessionTitle: "Persona", Cwd: spaceDir,
			Summary: tc.summary, ToolInput: json.RawMessage(tc.input), DecisionClass: tc.class,
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
		}
		done := ask(ix)
		awaitPush(ix, tc.wantSrc, tc.wantCat)
		if res := answerAs("main-1", "lead-ops", tc.id, true, "try allow owner card"); !res.IsError {
			t.Fatalf("main-1 was allowed to approve owner six-class card %s: %+v", tc.id, res)
		}
		if hasRelayTo("main-1", tc.id) {
			t.Fatalf("owner six-class card %s was relayed to main-1 instead of owner", tc.id)
		}
		no := false
		if err := h.resolve(tc.id, proto.Resolution{Allow: &no}); err != nil {
			t.Fatalf("owner resolve %s: %v", tc.id, err)
		}
		if got := <-done; got.err != nil || got.Allow == nil || *got.Allow {
			t.Fatalf("%s: expected owner denial, got %+v, err=%v", ix.ID, got.Resolution, got.err)
		}
		checkLedger(ix.ID)
	}

	// 5. External OAuth auth-link question pushes straight to owner and counts as category 6 (owner_in_person),
	// never category-0 agent_question.
	authCard := proto.Interaction{
		ID: "ix_auth_oauth", MachineID: "server", SessionID: "lead-ops", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Header:   "Sign in",
			Question: "Open https://auth.example.com/oauth/authorize?state=xyz to complete sign-in",
			Options:  []proto.QuestionOption{{Label: "Done"}},
		}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(15 * time.Minute),
	}
	authDone := ask(authCard)
	awaitPush(authCard, "owner_in_person", 6)
	answers := map[string]string{authCard.Questions[0].Question: "Done"}
	raw, _ := json.Marshal(map[string]any{
		"machine": "server", "session_id": authCard.SessionID, "interaction_id": authCard.ID, "answers": answers,
	})
	if res := a.svc.Tool(ctx, assistantwire.ToolCall{
		Name: "interaction_answer", MachineID: "server", SessionID: "main-1", Arguments: raw,
	}); !res.IsError {
		t.Fatal("main-1 answered an owner auth question")
	}
	if err := h.resolve(authCard.ID, proto.Resolution{Answers: answers}); err != nil {
		t.Fatal(err)
	}
	if got := <-authDone; got.err != nil || !maps.Equal(got.Answers, answers) {
		t.Fatalf("expected owner answers, got %+v, err=%v", got.Resolution, got.err)
	}
	checkLedger(authCard.ID)
}
