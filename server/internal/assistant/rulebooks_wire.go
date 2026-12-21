package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/tonecardstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The managed rulebooks' side of the root package (#7891, internal/assistant/rulebooks): the Host the component
// reaches the rest of the assistant through, and the forwarders by which the rest reads it under the names it had.
// The settings tool's list (settings_tool.go) calls these; a leader's rulebooks in its context are the component's
// LeaderSection, which leader_rulebooks.go forwards to.

// rulebooksRef is the Service's rulebooksComponent field: the rulebooks component and the tone cards (tonecards), each
// made at its first use.
type rulebooksRef struct {
	atomic.Pointer[rulebooks.Component]
	tone atomic.Pointer[tonecards.Component]
}

// tonecards is the Service's tone cards component (internal/assistant/tonecards), made at its first use.
func (s *Service) tonecards() *tonecards.Component {
	if c := s.rulebooksComponent.tone.Load(); c != nil {
		return c
	}
	s.rulebooksComponent.tone.CompareAndSwap(nil, tonecards.New(tonecardsHost{s}).SetChats(tonecardsHost{s}))
	return s.rulebooksComponent.tone.Load()
}

// rulebooks is the Service's rulebooks component (internal/assistant/rulebooks). A Service gets it at its first use, a
// Service a test builds as a literal too, with the empty views the Service's own field had before the move (#7891).
func (s *Service) rulebooks() *rulebooks.Component {
	if c := s.rulebooksComponent.Load(); c != nil {
		return c
	}
	books := rulebooks.New(rulebooksHost{s, s}).WithAdvisor(s.models(), s.directionLeadIDs, s.directionMachineNow, s.outwardReader)
	s.rulebooksComponent.CompareAndSwap(nil, books)
	return s.rulebooksComponent.Load()
}

// LoadRulebooks are the rulebooks the owner set up (rulebooks.Component.LoadRulebooks).
func (s *Service) LoadRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return s.rulebooks().LoadRulebooks(ctx)
}

// The settings assistant.rulebooks and assistant.factbooks, as the settings tool lists them.

func (s *Service) setRulebooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetRulebooks(ctx, raw))
}

func (s *Service) setFactbooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetFactbooks(ctx, raw))
}

// bookChange is the settings tool's change for a change of the books' settings.
func bookChange(c *rulebooks.Change, err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	summary, cardText, apply := c.Parts()
	return &ownChange{summary: summary, cardText: cardText, apply: apply}, nil
}

// rulebooksHost is the rulebooks component's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type rulebooksHost struct {
	platform.Base
	s *Service
}

var _ rulebooks.Host = rulebooksHost{}

func (h rulebooksHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

func (h rulebooksHost) Running() bool { return h.s.running.Load() != nil }

func (h rulebooksHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h rulebooksHost) SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return h.s.settings(ctx).Rulebooks
}

func (h rulebooksHost) SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig {
	return h.s.settings(ctx).Factbooks
}

func (h rulebooksHost) SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Rulebooks = books; return nil })
	return err
}

func (h rulebooksHost) SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Factbooks = books; return nil })
	return err
}

func (h rulebooksHost) SettingsChanged(ctx context.Context) { h.s.settingsChanged(ctx) }

func (h rulebooksHost) OwnMachine(ctx context.Context) string { return h.s.settings(ctx).MachineID }

func (h rulebooksHost) MainConversation(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h rulebooksHost) OwnerReader(ctx context.Context, machine string, session string) bool {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return err == nil && !guest && !isOutwardReader(ctx)
}

func (h rulebooksHost) IsLeader(ctx context.Context, id string) bool {
	return h.s.supervisionRoleOf(ctx, id).IsLeader()
}

func (h rulebooksHost) DirectionProject(ctx context.Context, id string) (string, bool) {
	if d, ok, _ := h.s.directionSnapshot(ctx, id); ok {
		return d.Project, d.EndedAt == nil
	}
	return "", false
}

func (h rulebooksHost) EntriesReadAccess(id string) (bool, bool) { return h.s.entries().ReadAccess(id) }

func (h rulebooksHost) EntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	publisher, ok := h.s.hub.(entriesEventPublisher)
	if !ok {
		return nil
	}
	return publisher.EntriesEvent(assistantwire.EventAssistantEntriesChanged, ev)
}

// tonecardsHost is the tone cards component's Host. A proposal becomes the owner's settings card
// (outbound_settings_approval.go, prefix ix_tone_proposal_) holding the planned change; allowing it commits that.
type tonecardsHost struct{ s *Service }

func (h tonecardsHost) Store() tonecards.Sets {
	switch st := h.s.store().(type) {
	case *repositorystore.Store: // the manager's store (main.go)
		return tonecardstore.New(st.DB)
	case *db.DB:
		return tonecardstore.New(st)
	}
	return nil
}

func (h tonecardsHost) Now() time.Time { return time.Now() }

func (h tonecardsHost) Owner(ctx context.Context) string {
	return strings.TrimSpace(h.s.hello(ctx).Owner)
}

func (h tonecardsHost) AssistantName(ctx context.Context) string { return h.s.hello(ctx).AssistantName }

func (h tonecardsHost) Lang(ctx context.Context) assistantwire.ToneLang {
	return assistantwire.ToneLang(h.s.lang(ctx))
}

// InternalSources and OwnerDays are its Chats: what the extensions here say (extmgr) and the owner style's count.
func (h tonecardsHost) InternalSources(ctx context.Context) []string {
	return tonecards.ExtensionSources(ctx, h.s.ext)
}

func (h tonecardsHost) OwnerDays(ctx context.Context, sources []string, chat string, shape assistantwire.ToneChatShape) *int {
	return h.s.ownerstyle().ChatDays(ctx, sources, chat, shape)
}

// Changed: every send resolves from the component's cache, which Commit already refreshed.
func (h tonecardsHost) Changed(context.Context, assistantwire.ToneRevision) {}

// AskOwner puts ask on the owner's phone: an outward decision when the change can reach what is written as the owner.
// An extension has at most toneProposalsEach cards waiting at once, and all extensions 8 (ownerSettingsCard): tone_busy.
func (h tonecardsHost) AskOwner(ctx context.Context, ask tonecards.Ask) (assistantwire.ToneApprovalID, error) {
	class, ix := proto.DecisionOwnerKnows, proto.Interaction{}
	if ask.Outward() {
		class = proto.DecisionOutward
	}
	if n := h.pendingProposals(ask.By()); n >= toneProposalsEach {
		return "", &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "tone card proposals from " + ask.By() + " already wait for the owner"}
	}
	raw, err := json.Marshal(ask)
	if err == nil {
		if ix, err = h.s.ownerSettingsCard(ctx, toneProposalCardPrefix, ask.Summary(h.s.lang(ctx)), raw, class); err == nil {
			h.s.tellApps(ix)
		} else if errors.Is(err, errOwnerCardsBusy) {
			err = &rpc.Error{Code: assistantwire.CodeToneBusy, Message: "too many tone card proposals wait for the owner"}
		}
	}
	return assistantwire.ToneApprovalID(ix.ID), err
}

// toneProposalsEach is how many tone card proposals of one extension may wait for the owner at once.
const toneProposalsEach = 2

// pendingProposals counts the tone card proposals from by still waiting for the owner.
func (h tonecardsHost) pendingProposals(by string) (n int) {
	h.s.fleet.mu.Lock()
	defer h.s.fleet.mu.Unlock()
	for _, p := range h.s.fleet.interactions {
		var ask tonecards.Ask
		if strings.HasPrefix(p.ix.ID, toneProposalCardPrefix) && time.Now().Before(p.ix.ExpiresAt) && json.Unmarshal(p.ix.ToolInput, &ask) == nil && ask.By() == by {
			n++
		}
	}
	return n
}

// Proposal is where the card for id stands, told only to the extension that proposed it (or the owner's device, for
// its own).
func (h tonecardsHost) Proposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
	var rec *db.InteractionRecord
	var ask tonecards.Ask
	if st, ok := h.s.store().(interactionRecorder); ok && strings.HasPrefix(string(id), toneProposalCardPrefix) {
		if rec, _ = st.InteractionRecord(ctx, string(id)); rec != nil && json.Unmarshal(rec.Interaction.ToolInput, &ask) != nil {
			rec = nil
		}
	}
	if rec == nil || ask.By() != assistantwire.ToneCaller(ctx) {
		return assistantwire.ToneProposalStatus{}, &rpc.Error{Code: proto.CodeNotFound, Message: "no such tone card proposal"}
	}
	return h.s.tonecards().ProposalStatus(ctx, id, rec.Status, rec.Interaction.ExpiresAt), nil
}

// commit is the end status and answer the card ix finishes with, answered with answer (outbound_settings_approval.go).
// A tone card proposal whose change this card already saved (an Allow whose finish failed) ends allowed whatever the
// answer now, so the card never reads declined while its change is in effect; an allowed one ends once its change is
// committed, or failed when the cards changed since or the change no longer holds; a denied one holds its extension's
// next proposals back a while (tonecards.Declined). Any other card ends as answered.
func (h tonecardsHost) commit(ctx context.Context, ix proto.Interaction, answer proto.Resolution) (string, proto.Resolution, error) {
	var ask tonecards.Ask
	if !strings.HasPrefix(ix.ID, toneProposalCardPrefix) {
		return endStatus(answer), answer, nil
	} else if err := json.Unmarshal(ix.ToolInput, &ask); err != nil {
		return "", answer, err
	}
	tc, id, allow := h.s.tonecards(), assistantwire.ToneApprovalID(ix.ID), true
	if _, saved := tc.Applied(ctx, id); saved {
		return "resolved", proto.Resolution{Allow: &allow}, nil
	} else if !answer.UserAllowed() {
		if answer.UserDenied() {
			tc.Declined(ask.By())
		}
		return endStatus(answer), answer, nil
	}
	_, err := tc.Commit(ctx, ask, id)
	if re := (*rpc.Error)(nil); errors.As(err, &re) && (re.Code == assistantwire.CodeToneConflict || re.Code == assistantwire.CodeToneInvalid) {
		return "failed", answer, nil
	}
	return endStatus(answer), answer, err
}
