package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/agentref/agentrefadapt"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome" // the package's tests declare an outcome
	"github.com/nwverse/persona/server/internal/i18n"
)

// inboxModule is the Inbox as a module of the assistant's kernel (kernel/seam): New registers it where its routes
// were added, and it registers its routes, its bus methods, its settled-turn and handshake hooks and its part of the
// snapshot, each run where its central line ran (seam_slots.go). The zero inboxModule has no Service; only
// newInboxModule makes one.
type inboxModule struct{ s *Service }

// newInboxModule is the Inbox of s, its book assembled. A nil s is a defect.
func newInboxModule(s *Service) inboxModule {
	if s == nil {
		defect.Raise("assistant.newInboxModule", "the Service is nil")
	}
	s.inbox.assemble(inboxHost{s})
	return inboxModule{s: s}
}

// inboxHost is what the Inbox's book asks of the assistant around it: its base, what the flows keep beside the items
// (Load, Configure, Adopt, Forgotten and the rest of the ledger's flows), and what follows a save.
type inboxHost struct{ s *Service }

func (h inboxHost) Store() Store                    { return h.s.store() }
func (h inboxHost) Now() time.Time                  { return time.Now() }
func (h inboxHost) Lang() i18n.Lang                 { return h.s.lang(context.Background()) }
func (h inboxHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h inboxHost) SameMachine(a, b string) bool    { return h.s.sameMachine(a, b) }
func (h inboxHost) SourceName(source string) string { return h.s.inbox.sourceName(source) }
func (h inboxHost) MessageTarget(source, thread string) (string, bool) {
	return h.s.inbox.sources.MessageTarget(source, thread)
}
func (h inboxHost) Handoffs(ctx context.Context)    { h.s.refreshInboxMainHandoff(ctx) }
func (h inboxHost) ItemsLoaded(ctx context.Context) { h.s.inbox.SyncRuleVisibility(ctx) } // extension-created rules are judged by a live snapshot from the start, not an empty one
func (h inboxHost) Account() int                    { return h.s.inbox.larkDefault() }
func (h inboxHost) Forgotten(id string)             { h.s.inbox.forgotten(id) }
func (h inboxHost) RuleVisibility(ctx context.Context, hasExt bool) (inboxcontext.RuleVisSnapshot, bool) {
	return resolveExtRuleVis(ctx, h.s, hasExt)
}
func (h inboxHost) LoadBeside(ctx context.Context) bool {
	return h.s.loadInboxFolders(ctx) && h.s.loadMailBaselines(ctx)
}

func (h inboxHost) Configure(ctx context.Context) {
	cfg, b := h.s.inboxConfig(ctx), &h.s.inbox
	b.sources.Extends(cfg.Extensions)
	b.larkAccount.Store(int64(cfg.LarkAccount))
}

func (h inboxHost) Changed(ctx context.Context, items []assistantwire.InboxChangedItem) {
	h.s.inboxChanged(ctx, items)
}
func (h inboxHost) Filed(ctx context.Context, update feed.FilingUpdate) {
	h.s.broadcastFiledMessageCards(ctx, update)
}
func (h inboxHost) Arrived() { h.s.wakeExternalInbox() }
func (h inboxHost) Stop(ctx context.Context, conversations []inboxautoagent.HardBrakeTarget) {
	executeInboxHardBrakes(ctx, h.s, conversations)
}
func (h inboxHost) Resume(ctx context.Context)                { h.s.handInbox(ctx) }
func (h inboxHost) Deliver(ctx context.Context, r ledger.Ref) { h.s.deliverNotes(ctx, r) }
func (h inboxHost) Counter() ledger.Counter {
	return inboxNeedsYouCounter{b: &h.s.inbox, hub: h.s.currentHub()}
}

// Name is the Inbox's name in the kernel.
func (inboxModule) Name() seam.ModuleName { return seam.NewModuleName("inbox") }

// Register adds the Inbox's entries through k. A zero inboxModule is a defect.
func (m inboxModule) Register(k seam.Kernel) {
	s := m.s
	if s == nil {
		defect.Raise("assistant.inboxModule.Register", "an inboxModule comes from newInboxModule")
	}
	s.supervise.inboxReminders = m // supervision rechecks its queued reminders with it (supervise_digest.go)
	s.background.RegisterProbe("inbox", s.inbox.hardBrakes.BreakerSnapshots)
	s.routesThrough(k, s.inboxRoutes) // its route functions as they are (inbox_api.go)
	assembly.RegisterInboxTranslationRoutes(k, s.inboxtranslate())
	// The extension manager's calls about the Inbox (assistantwire.MethodInbox*).
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxCollectedMethod, s.inboxCollectedCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxTwinChangedMethod, s.inboxTwinChangedCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxItemMethod, s.inboxItemCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxForgetMethod, s.inboxForgetCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxRepoMutesMethod, s.inboxRepoMutesCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxMutesMethod, s.inboxMutesCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxPostMethod, s.inboxPostCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxTriagePreviewMethod, s.inboxTriagePreviewCall))
	k.Bus(seam.NewTypedBusMethod(assistantwire.InboxUnmuteMethod, s.inboxUnmuteCall))
	k.Tool(seam.NewTool(inboxreconcile.ToolName, s.toolInboxReconcile))
	k.Tool(seam.NewTool(inboxreconcile.ListToolName, s.toolInboxList))
	k.Tool(seam.NewTool(inboxreconcile.GetToolName, s.toolInboxGet))
	k.TurnSettled(s.inboxTurnSettled)
	k.Connected(s.inboxConnected)
	k.Snapshot(s.inboxSnapshot)
}

// inboxCollectedCall is inbox.collected: what one collection read of the sources (inbox_collect.go).
func (s *Service) inboxCollectedCall(ctx context.Context, p assistantwire.InboxRound) (assistantwire.InboxAck, error) {
	return assistantwire.InboxAck{}, s.InboxCollected(ctx, p)
}

// inboxItemCall is inbox.item: one item as it is stored, for an extension's inbox_item slot.
func (s *Service) inboxItemCall(ctx context.Context, p assistantwire.InboxItemParams) (assistantwire.InboxItemResult, error) {
	raw, ok := s.InboxItemJSON(ctx, string(p.ID))
	return assistantwire.InboxItemResult{Item: raw, OK: ok}, nil
}

// inboxForgetCall is inbox.forget: the user deleted a source's data, so its items go too.
func (s *Service) inboxForgetCall(ctx context.Context, p assistantwire.InboxForgetParams) (assistantwire.InboxForgetResult, error) {
	n, err := s.InboxForget(ctx, p.Source)
	return assistantwire.InboxForgetResult{Deleted: n}, err
}

// inboxRepoMutesCall is inbox.repo_mutes: a source's muted repositories, set first when asked (inbox_mutes.go).
func (s *Service) inboxRepoMutesCall(ctx context.Context, p assistantwire.InboxRepoMutes) (assistantwire.InboxRepoMutesResult, error) {
	repos, err := s.InboxRepoMutes(ctx, p)
	return assistantwire.InboxRepoMutesResult{Repos: repos}, err
}

// inboxMutesCall is inbox.mutes: the mutes, one source's when it names one, for the Inbox Sources pages.
func (s *Service) inboxMutesCall(ctx context.Context, p assistantwire.InboxMutesParams) (assistantwire.InboxMutesResult, error) {
	mutes, err := s.InboxSourceMutes(ctx, p.Source)
	return assistantwire.InboxMutesResult{Mutes: mutes}, err
}

// inboxPostCall is inbox.post: whether the assistant may put its conversations into the Inbox, set first when asked
// (inbox_post.go).
func (s *Service) inboxPostCall(ctx context.Context, p assistantwire.InboxPostParams) (assistantwire.InboxPostResult, error) {
	if p.On != assistantwire.InboxPostLeftOut {
		on := p.On == assistantwire.InboxPostOn
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.InboxPost = &on; return nil }); err != nil {
			return assistantwire.InboxPostResult{}, err
		}
	}
	return assistantwire.InboxPostResult{On: s.inboxPostOn(ctx)}, nil
}

// inboxTriagePreviewCall is inbox.triage_preview: the triage model's verdicts on a subscription's dry-run items
// (inbox_triage_preview.go).
func (s *Service) inboxTriagePreviewCall(ctx context.Context, p assistantwire.InboxTriagePreview) (assistantwire.InboxTriagePreviewResult, error) {
	return assistantwire.InboxTriagePreviewResult{Verdicts: s.InboxTriagePreview(ctx, p)}, nil
}

// inboxUnmuteCall is inbox.unmute: the user unmuted one on the Inbox Sources pages; what it filed stays done.
func (s *Service) inboxUnmuteCall(ctx context.Context, p assistantwire.InboxUnmuteParams) (assistantwire.InboxAck, error) {
	return assistantwire.InboxAck{}, s.InboxUnmute(ctx, string(p.ID))
}

// inboxTurnSettled is the Inbox's settled-turn hook: when an open item's agent entry links agent, the Agent's stop is
// recorded on the items that link it (inboxAgentTurnSettled, inbox_agent_stopped.go), which goes on with that link's
// ids as the item stored them.
func (s *Service) inboxTurnSettled(ctx context.Context, agent agentref.Ref) {
	if s.inboxReady(ctx) != nil {
		return
	}
	if link, ok := s.inboxAgentLinkTo(agent); ok {
		s.inboxAgentTurnSettled(ctx, link.MachineID, link.SessionID)
	}
}

// inboxAgentLinkTo is the session link of an open item's agent entry that names agent, if one does. A link whose ids
// name no session never matches. Callers have checked inboxReady.
func (s *Service) inboxAgentLinkTo(agent agentref.Ref) (record.InboxChainLink, bool) {
	for _, link := range s.inbox.OpenAgentLinks() {
		linked, f := kitoutcome.Unpack(agentrefadapt.FromWire(SessionRef{MachineID: link.MachineID, SessionID: link.SessionID}))
		if f == nil && linked.IsSame(agent) {
			return link, true
		}
	}
	return record.InboxChainLink{}, false
}

// inboxConnected is the Inbox's handshake hook: the "Needs you" count, which the hub keeps of this connection only
// (inbox_store.go). What is stored is read now if nothing read it yet, so the roster has the number before the first
// round.
func (s *Service) inboxConnected(ctx context.Context) {
	if s.inboxReady(ctx) == nil {
		s.tellInboxNeedsYou()
	}
}

// inboxSnapshot is the Inbox's part of the snapshot: what the hub shows of it (inboxReport). The snapshot is partial
// when it could not be read.
func (s *Service) inboxSnapshot(ctx context.Context, snap *assistantwire.Snapshot) {
	snap.Inbox = s.inboxReport(ctx)
	snap.Partial = snap.Partial || snap.Inbox == nil
}
