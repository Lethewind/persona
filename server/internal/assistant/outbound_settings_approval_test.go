//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/appointments/appointmenttest"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOwnedAppointments(t *testing.T) {
	database := taskRecoveryDatabase(t)
	service, _ := newTaskServiceOn(t, database)
	appointmenttest.Run(t, database, service.fleetHandler(service), appointmentHost{service}.request)
}

func TestOutboundOwnerApprovalCardShowsScopeAndDoesNotSelfApprove(t *testing.T) {
	database := taskRecoveryDatabase(t)
	old, _ := newTaskServiceOn(t, database)
	card := postOutboundSettingsCard(t, old, outboundScopeRequest)
	if !strings.Contains(card.Summary, "oc_example_group") || !strings.Contains(card.Summary, "larkcli") {
		t.Fatalf("missing explicit scope: %s", card.Summary)
	}
	if w := answerOutboundSettingsCard(old, card.ID, false, `{"allow":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("a forwarded non-owner answer must be refused: %d %s", w.Code, w.Body)
	}
	allow := true
	if err := old.resolve(card.ID, proto.Resolution{Allow: &allow}); err == nil {
		t.Fatal("an internal answer must not approve the settings card")
	}
	if _, err := old.nodeInteraction(t.Context(), card); err == nil {
		t.Fatal("a node must not use the settings-card ID namespace")
	}
	before, err := old.standingAuthorizations(t.Context())
	if err != nil || len(before.Authorizations) != 0 {
		t.Fatalf("active before the owner approved: %+v %v", before, err)
	}

	// The original HTTP context is cancelled, and the new process starts with
	// no waiter or closure from the old one. Only the database is shared.
	restarted, _ := newTaskServiceOn(t, database)
	restarted.restoreInteractions(t.Context())
	t.Cleanup(func() {
		restarted.fleet.mu.Lock()
		defer restarted.fleet.mu.Unlock()
		if p := restarted.fleet.interactions[card.ID]; p != nil && p.orphaned != nil {
			p.orphaned.Stop()
		}
	})
	back, ok := restarted.pendingIx(card.ID)
	if !ok || back.Summary != card.Summary {
		t.Fatalf("pending scope was lost on restart: %+v", back)
	}
	if w := serve(restarted, "GET", outboundSettingsPath, ""); !strings.Contains(w.Body.String(), card.ID) {
		t.Fatalf("refresh did not recover the pending approval: %d %s", w.Code, w.Body)
	}
	if w := answerOutboundSettingsCard(restarted, card.ID, true, `{"allow":true}`); w.Code != http.StatusOK {
		t.Fatalf("late owner approval: %d %s", w.Code, w.Body)
	}
	// An older slot can still have the same pending card in memory. The stored
	// outcome and revision must prevent it from writing another grant.
	_ = answerOutboundSettingsCard(old, card.ID, true, `{"allow":true}`)
	readback := serve(restarted, "GET", "/api/v1/assistant/standing-authorizations", "")
	var registry StandingAuthorizations
	if readback.Code != http.StatusOK || json.Unmarshal(readback.Body.Bytes(), &registry) != nil || len(registry.Authorizations) != 1 ||
		registry.Authorizations[0].Messages == nil || registry.Authorizations[0].Messages.Target != "oc_example_group" || registry.Revision != 1 {
		t.Fatalf("one exact grant must survive refresh: %d %s", readback.Code, readback.Body)
	}
	if w := serve(restarted, "GET", outboundSettingsPath+"?approval="+card.ID, ""); !strings.Contains(w.Body.String(), `"status":"approved"`) {
		t.Fatalf("missing approved receipt: %d %s", w.Code, w.Body)
	}
}

func TestOutboundSettingsDeclineAndStaleApproval(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _ := newTaskServiceOn(t, database)
	scope := postOutboundSettingsCard(t, s, outboundScopeRequest)
	other := postOutboundSettingsCard(t, s, strings.ReplaceAll(outboundScopeRequest, "oc_example_group", "oc_other"))
	identity := postOutboundSettingsCard(t, s, `{"identity":"user"}`)
	for _, tc := range []struct {
		id, answer, want string
		code             int
	}{
		{scope.ID, `{"allow":true}`, "approved", http.StatusOK},
		{other.ID, `{"allow":true}`, "failed", http.StatusConflict},
		{identity.ID, `{"allow":false}`, "declined", http.StatusOK},
	} {
		if w := answerOutboundSettingsCard(s, tc.id, true, tc.answer); w.Code != tc.code || tc.code == http.StatusConflict && !strings.Contains(w.Body.String(), "outbound_settings_changed") {
			t.Fatalf("answer %s: %d %s", tc.want, w.Code, w.Body)
		}
		if w := serve(s, "GET", outboundSettingsPath+"?approval="+tc.id, ""); !strings.Contains(w.Body.String(), `"status":"`+tc.want+`"`) {
			t.Fatalf("expected %s, got %d %s", tc.want, w.Code, w.Body)
		}
	}
	list, err := s.standingAuthorizations(t.Context())
	if err != nil || len(list.Authorizations) != 1 || list.Revision != 1 {
		t.Fatalf("stale card changed the registry: %+v %v", list, err)
	}
	if sender, err := s.outboundIdentity(t.Context()); err != nil || sender != "bot" {
		t.Fatalf("declined identity changed the setting: %q %v", sender, err)
	}
	identity = postOutboundSettingsCard(t, s, `{"identity":"user"}`)
	if w := answerOutboundSettingsCard(s, identity.ID, true, `{"allow":true}`); w.Code != http.StatusOK {
		t.Fatalf("approve identity: %d %s", w.Code, w.Body)
	}
	if sender, err := s.outboundIdentity(t.Context()); err != nil || sender != "user" {
		t.Fatalf("approved identity was not applied: %q %v", sender, err)
	}
}

func TestOutboundSettingsOnlyAdvertisesAnswerableCards(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _ := newTaskServiceOn(t, database)
	first := postOutboundSettingsCard(t, s, outboundScopeRequest)
	latest := postOutboundSettingsCard(t, s, `{"identity":"user"}`)
	s.fleet.mu.Lock()
	s.fleet.interactions[latest.ID].claimed = true
	s.fleet.mu.Unlock()
	w := serve(s, "GET", outboundSettingsPath, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), first.ID) || strings.Contains(w.Body.String(), latest.ID) {
		t.Fatalf("should return only the answerable card: %d %s", w.Code, w.Body)
	}
}

func TestOutboundSettingsConcurrentIdentityChangeReturnsConflict(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _ := newTaskServiceOn(t, database)
	card := postOutboundSettingsCard(t, s, `{"identity":"user"}`)
	if err := s.store().PutSetting(t.Context(), outboundIdentityKey, "user"); err != nil {
		t.Fatal(err)
	}
	w := answerOutboundSettingsCard(s, card.ID, true, `{"allow":true}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "outbound_settings_changed") {
		t.Fatalf("stale database write: %d %s", w.Code, w.Body)
	}
	w = serve(s, "GET", outboundSettingsPath+"?approval="+card.ID, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("conflict receipt: %d %s", w.Code, w.Body)
	}
}

func TestOutboundPrivacySettingsRequireOwnerAndPersist(t *testing.T) {
	s, _ := newTaskServiceOn(t, taskRecoveryDatabase(t))
	read := func(mode string) {
		t.Helper()
		if w := serve(s, "GET", outboundSettingsPath, ""); w.Code != http.StatusOK ||
			!strings.Contains(w.Body.String(), `"privacy":"`+mode+`"`) {
			t.Fatalf("expected privacy mode %s: %d %s", mode, w.Code, w.Body)
		}
	}
	read(privacyCombined)
	stale := postOutboundSettingsCard(t, s, `{"privacy":"model_only"}`)
	card := postOutboundSettingsCard(t, s, `{"privacy":"rules_only"}`)
	if w := answerOutboundSettingsCard(s, card.ID, false, `{"allow":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("non-owner changed privacy: %d %s", w.Code, w.Body)
	}
	read(privacyCombined)
	if w := answerOutboundSettingsCard(s, card.ID, true, `{"allow":true}`); w.Code != http.StatusOK {
		t.Fatalf("owner approval failed: %d %s", w.Code, w.Body)
	}
	read(privacyRules)
	if w := answerOutboundSettingsCard(s, stale.ID, true, `{"allow":true}`); w.Code != http.StatusConflict {
		t.Fatalf("stale proposal changed privacy: %d %s", w.Code, w.Body)
	}
	read(privacyRules)
}

// A tone card proposal (style.propose) is the owner's settings card (ix_tone_proposal_): nothing changes until the
// owner allows it on a device of their own; no extension token, internal answer or node can; a denied one changes
// nothing; an allowed one commits the next revision; one planned on an older revision fails. Only the proposing
// extension follows it (style.proposal).
func TestToneProposalCardCommitsOnlyOnTheOwnersAllow(t *testing.T) {
	s, _ := newTaskServiceOn(t, taskRecoveryDatabase(t))
	ctx := assistantwire.WithToneCaller(t.Context(), "example-style")
	call := func(ctx context.Context, method string, params any) (any, error) {
		t.Helper()
		raw, _ := json.Marshal(params)
		out, ok, err := s.tonecards().Request(ctx, method, raw)
		if !ok {
			t.Fatalf("%s is not the tone cards'", method)
		}
		return out, err
	}
	other := assistantwire.WithToneCaller(t.Context(), "example-other")
	propose := func(ctx context.Context, name string, use assistantwire.ToneDefaultUse, class proto.DecisionClass) proto.Interaction {
		t.Helper()
		out, err := call(ctx, assistantwire.MethodStylePropose, assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{{
			Name: name, Rules: "Short sentences, no emoji.", Source: assistantwire.ToneCardSourceHandWritten, DefaultUse: use}}})
		status, _ := out.(assistantwire.ToneProposalStatus)
		if err != nil || status.State != assistantwire.ToneProposalPending || !strings.HasPrefix(string(status.Approval), toneProposalCardPrefix) {
			t.Fatalf("propose %s: %+v %v", name, out, err)
		}
		card, ok := s.pendingIx(string(status.Approval))
		if !ok || !outboundSettingsCard(card) || card.DecisionClass != class || card.Summary == "" || card.ExpiresAt.Sub(card.CreatedAt) != outboundSettingsCardTTL {
			t.Fatalf("missing owner card for %s: %+v", name, card)
		}
		t.Cleanup(func() {
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			if p := s.fleet.interactions[card.ID]; p != nil && p.orphaned != nil {
				p.orphaned.Stop()
			}
		})
		return card
	}
	state := func(ctx context.Context, card proto.Interaction) assistantwire.ToneProposalStatus {
		t.Helper()
		out, err := call(ctx, assistantwire.MethodStyleProposal, assistantwire.ToneProposalQuery{Approval: assistantwire.ToneApprovalID(card.ID)})
		status, _ := out.(assistantwire.ToneProposalStatus)
		if err != nil {
			t.Fatalf("style.proposal %s: %v", card.ID, err)
		}
		return status
	}
	casual := propose(ctx, "my tone - casual", assistantwire.ToneDefaultUseOutwardCasual, proto.DecisionOutward)
	owner := propose(ctx, "my tone - owner", assistantwire.ToneDefaultUseOwner, proto.DecisionOwnerKnows)
	stale := propose(other, "my tone - later", "", proto.DecisionOwnerKnows)
	var re *rpc.Error // two cards of one extension wait at most
	if _, err := call(ctx, assistantwire.MethodStylePropose, assistantwire.ToneProposal{Cards: []assistantwire.ToneCardDraft{{
		Name: "third", Rules: "Short.", Source: assistantwire.ToneCardSourceHandWritten}}}); !errors.As(err, &re) || re.Code != assistantwire.CodeToneBusy {
		t.Fatalf("a third proposal while two wait: %v, want tone_busy", err)
	}

	if w := answerOutboundSettingsCard(s, casual.ID, false, `{"allow":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("a forwarded non-owner answer must be refused: %d %s", w.Code, w.Body)
	}
	allow := true
	if err := s.resolve(casual.ID, proto.Resolution{Allow: &allow}); err == nil {
		t.Fatal("an internal answer must not allow a tone card proposal")
	}
	if _, err := s.nodeInteraction(t.Context(), casual); err == nil {
		t.Fatal("a node must not use the tone proposal card ID namespace")
	}
	if rev := s.tonecards().Revision(ctx); rev != 0 || state(ctx, casual).State != assistantwire.ToneProposalPending {
		t.Fatalf("changed before the owner allowed it: revision %d", rev)
	}
	if _, err := call(other, assistantwire.MethodStyleProposal, assistantwire.ToneProposalQuery{Approval: assistantwire.ToneApprovalID(casual.ID)}); !errors.As(err, &re) || re.Code != proto.CodeNotFound {
		t.Fatalf("another extension follows the proposal: %v", err)
	}

	if w := answerOutboundSettingsCard(s, owner.ID, true, `{"allow":false}`); w.Code != http.StatusOK {
		t.Fatalf("deny: %d %s", w.Code, w.Body)
	}
	if got := state(ctx, owner); got.State != assistantwire.ToneProposalDeclined || s.tonecards().Revision(ctx) != 0 {
		t.Fatalf("a denied proposal: %+v, revision %d", got, s.tonecards().Revision(ctx))
	}
	if _, err := call(ctx, assistantwire.MethodStylePropose, assistantwire.ToneProposal{Retire: []assistantwire.ToneCardID{"tc_00000000000000ff"}}); !errors.As(err, &re) || re.Code != assistantwire.CodeToneBusy {
		t.Fatalf("a proposal right after the owner declined one: %v, want tone_busy", err)
	}
	// Its change saved by its own card before the card was finished (an Allow whose finish failed): a Deny now still
	// ends the card allowed, never declined while the change is in effect.
	var ask tonecards.Ask
	if err := json.Unmarshal(casual.ToolInput, &ask); err != nil {
		t.Fatal(err)
	}
	if _, err := s.tonecards().Commit(ctx, ask, assistantwire.ToneApprovalID(casual.ID)); err != nil {
		t.Fatal(err)
	}
	if w := answerOutboundSettingsCard(s, casual.ID, true, `{"allow":false}`); w.Code != http.StatusOK {
		t.Fatalf("deny after its change was saved: %d %s", w.Code, w.Body)
	}
	if rec, _ := s.store().(interactionRecorder).InteractionRecord(ctx, casual.ID); rec == nil || rec.Resolution == nil || !rec.Resolution.UserAllowed() {
		t.Fatalf("a card whose change is in effect finished as %+v", rec)
	}
	if got := state(ctx, casual); got.State != assistantwire.ToneProposalApplied || got.Revision != 1 || s.tonecards().Revision(ctx) != 1 {
		t.Fatalf("an allowed proposal: %+v, revision %d", got, s.tonecards().Revision(ctx))
	}
	res := s.tonecards().Resolve(ctx, assistantwire.TonePlace{Surface: assistantwire.ToneSurfaceChannelReply,
		Audience: assistantwire.ToneAudienceContact, Setting: assistantwire.ToneSettingFamiliar})
	if res.Card == nil || res.Card.Name != "my tone - casual" || res.Level != assistantwire.ToneLevelSetting {
		t.Fatalf("the next resolution does not speak with the allowed card: %+v", res)
	}
	const resolvePath = "/api/v1/style/resolve?surface=channel_reply&audience=contact&setting=familiar"
	for role, want := range map[string]int{"": http.StatusOK, roleExtension: http.StatusOK, "answer": http.StatusForbidden} {
		if w := serveAs(s, role, "GET", resolvePath, ""); w.Code != want || want == http.StatusOK && !strings.Contains(w.Body.String(), `"name":"my tone - casual"`) {
			t.Fatalf("GET /api/v1/style/resolve as %q: %d %s", role, w.Code, w.Body)
		}
	}
	if w := answerOutboundSettingsCard(s, stale.ID, true, `{"allow":true}`); w.Code != http.StatusConflict {
		t.Fatalf("a proposal planned on an older revision: %d %s", w.Code, w.Body)
	}
	if got := state(other, stale); got.State != assistantwire.ToneProposalFailed || s.tonecards().Revision(ctx) != 1 {
		t.Fatalf("a stale proposal: %+v, revision %d", got, s.tonecards().Revision(ctx))
	}
}

func TestInboxAutomationDocumentCardAppliesOnOwnerApproval(t *testing.T) {
	database := taskRecoveryDatabase(t)
	s, _ := newTaskServiceOn(t, database)
	doc := `{"enabled":false,"sources":[],"scripts":[],"rules":[]}`
	id, err := s.CreateAutomationCard(context.Background(), json.RawMessage(doc))
	if err != nil || !strings.HasPrefix(id, inboxrun.CardPrefix) {
		t.Fatalf("create card %q: %v", id, err)
	}
	if w := answerOutboundSettingsCard(s, id, true, `{"allow":true}`); w.Code != http.StatusOK {
		t.Fatalf("owner approval %d %s", w.Code, w.Body)
	}
	s.approvals.Sends.Wait()
	var entries []approvaldurable.JournalEntry
	if _, err := s.Store().Setting(t.Context(), approvaldurable.JournalSetting, &entries); err != nil || len(entries) != 0 || approvalResultRetryScheduled(s) {
		t.Fatalf("web approval still queued for delivery: %d entries, err=%v", len(entries), err)
	}
	var got map[string]any
	if ok, err := s.Store().Setting(context.Background(), inboxrun.ConfigKey, &got); err != nil || !ok {
		t.Fatalf("config not applied: ok=%v err=%v", ok, err)
	}
}
