package assistant

import (
	"cmp"
	"context"
	"github.com/nwverse/persona/server/internal/assistant/clientapps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/contextbudget"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	assistantsettings "github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// viewErrors and ackViewErrors are the views' ViewErrors and AckViewErrors (views/view_errors.go): the view errors
// Context tells a conversation's next message, and their ack once it is delivered.
func (s *Service) viewErrors(ctx context.Context, p ContextParams) (string, []assistantwire.ViewErrorReceipt) {
	return s.viewsComp().ViewErrors(ctx, p)
}

func (s *Service) ackViewErrors(ctx context.Context, p ContextParams) {
	s.viewsComp().AckViewErrors(ctx, p)
}

func (s *Service) compactionProfile(ctx context.Context, p ContextParams) compaction.CompactionProfile {
	_ = s.ensureTodosLoaded(ctx)
	_, worker := s.openTodoOfAgent(p.MachineID, p.SessionID)
	seat, ok := s.activeSupervisor(ctx, p.SessionID)
	pinned := convpins.HasPin(s.settings(ctx).PinnedConversations, p.SessionID)
	return compaction.Select(worker || (ok && seat.IsSpace()) || pinned || s.isMain(ctx, p.SessionID) || s.isLeader(ctx, p.SessionID) || s.isBackgroundSession(ctx, p.SessionID))
}

// Context is the <persona-context> block a message to conversation p.SessionID starts with (the node asks on every
// message, node/assistant_context.go): who the user is, whether this is the main conversation, and the snapshot; for a
// conversation in a track other than the main space, its track's own short context instead (space_context.go).
// With p.Ack it only confirms what a delivered message carried: its view errors (views/view_errors.go) and the
// background supervisor's announcement.
func (s *Service) Context(ctx context.Context, p ContextParams) ContextResult {
	if len(p.Ack) > 0 {
		// The background supervisor's announcement is confirmed the same way (supervise_background.go).
		if p.Ack = s.announcedBackground(ctx, p.SessionID, p.Ack); len(p.Ack) > 0 {
			s.ackViewErrors(ctx, p)
		}
		return ContextResult{}
	}
	firstAfterClear, _ := ctx.Value(logicalhistory.DirectionClearFirstTurnKey{}).(bool)
	if firstAfterClear || p.RecoveryOnly && p.RecoveryID == "" {
		s.live.standing.Reset(p.MachineID, p.SessionID)
	} else if p.RecoveryID != "" && s.canReadPersonalMemory(ctx, p.MachineID, p.SessionID) {
		s.live.standing.Open(p.MachineID, p.SessionID, p.RecoveryID)
	}
	if taskContext, found := s.taskConversationContext(ctx, p); found {
		return taskContext
	}
	if p.RecoveryOnly {
		if firstAfterClear {
			return ContextResult{}
		}
		return s.compactRecoveryContext(ctx, p)
	}
	background := s.isBackgroundSession(ctx, p.SessionID)
	// The direct prompt profile's main conversation (settings directPromptOn): the direct snapshot, with memory and
	// topics left to the tools (docs/assistant/assistant.md "Prompt profiles").
	direct := !background && s.settings(ctx).directPromptOn() && s.isMain(ctx, p.SessionID)
	// A direction leader under the same profile (leaderDirect): its role line, the direct snapshot of its own scope, and
	// the owner's rulebooks and decisions for it; its role policy and direction notes stay in its system prompt exactly
	// as under the standard profile.
	leaderDirect := !background && !direct && s.leaderDirectOn(ctx, p.SessionID)
	snapshot := ""
	var revision int64
	cleanRound := s.schedule().CleanRoundSession(p.SessionID)
	dedup := memrecall.NewTurnDedup()
	if firstAfterClear {
		snapshot = s.directionClearSnapshotWith(ctx, p.MachineID, p.SessionID, dedup)
	} else if !cleanRound { // a granted schedule's round reads nothing from outside (schedule_grant.go)
		track, suppressMain, mainKnown := s.contextSpace(ctx, p, background)
		ctx = memoryapp.WithTurn(ctx, track, p.Query)
		if track != "" || suppressMain {
			// a conversation in a track other than the main space: its own short context, not the snapshot (space_context.go)
			text := ""
			if track != "" {
				text = s.spaceContext(ctx, track, p.SessionID)
				if text != "" {
					if anchor := s.anchorContext(ctx, track); anchor != "" {
						text = appendSnapshotSection(text, anchor)
					}
					text = s.withStandingMemoryWith(ctx, p.MachineID, p.SessionID, text, dedup)
					text = appendSnapshotSection(text, s.entityMemorySectionWith(ctx, p.MachineID, p.SessionID, p.Query, dedup))
					text = appendSnapshotSection(text, s.topics().Section(ctx, p.MachineID, p.SessionID, track))
				}
			}
			s.beginRecallTurn(ctx, p, dedup)
			return s.contextResult(ctx, p, text, "", false)
		}
		contextbudget.Step(ctx, "snapshot")
		snapshot, revision = s.contextSnapshotRev(ctx, s.snapshotScope(ctx, p.MachineID, p.SessionID), background, s.isMain(ctx, p.SessionID), leaderDirect, mainKnown, p.MachineID, p.SessionID, func() string {
			return s.tierLookup(ctx, p.MachineID, p.SessionID, background)
		})
		contextbudget.Step(ctx, "memory")
		switch {
		case direct: // memory and topics are read with the tools
		case leaderDirect:
			// The owner's rules and decisions for the direction stay; memory, project notes and topics are read with the tools.
			snapshot = appendSnapshotSection(snapshot, s.rulebooks().LeaderSection(ctx, p.MachineID, p.SessionID, dedup, s.ownersPersonal, normalizeMemoryLine))
			snapshot = appendSnapshotSection(snapshot, s.leaderDecisionsSection(ctx, p.MachineID, p.SessionID))
		default:
			snapshot = s.withStandingMemoryWith(ctx, p.MachineID, p.SessionID, snapshot, dedup)
			snapshot = appendSnapshotSection(snapshot, s.entityMemorySectionWith(ctx, p.MachineID, p.SessionID, p.Query, dedup))
			snapshot = s.withLeaderMemoryWith(ctx, p.MachineID, p.SessionID, snapshot, dedup)
			if !background && mainKnown {
				snapshot = appendSnapshotSection(snapshot, s.topics().Section(ctx, p.MachineID, p.SessionID, ""))
			}
		}
	}
	s.beginRecallTurn(ctx, p, dedup)
	contextbudget.Step(ctx, "directions")
	modelLed := s.modelLedOrchestration(ctx)
	c := prompts.AssistantContext{ScheduledWorkPlan: cleanRound && s.settings(ctx).workGuideOn(), ModelLed: modelLed, Autonomous: s.autonomousOrchestration(ctx), Snapshot: snapshot, Owner: s.owner(ctx),
		Main: s.isMain(ctx, p.SessionID), Leader: s.isLeader(ctx, p.SessionID), Background: background, Direct: direct || leaderDirect, Language: answerLanguage(s.hello(ctx).Locale)}
	_, c.ToneCard, _ = s.toneSessionBlock(ctx, p.MachineID, p.SessionID, nil, true) // its own section, sent again only when it changes (H4)
	switch {
	case c.Main:
		cfg := s.settings(ctx)
		c.BackgroundStarted = s.announceBackground(ctx) // until a message carrying it is delivered: its tasks are followed up in the background now (supervise_background.go)
		hidden := s.privateSeats(ctx, cfg.Main)
		now := time.Now()
		dirIDs := s.activeConversationLineIDs(ctx, cfg, cfg.Leaders, hidden, convpins.SnapshotActiveConversationCap)
		names := s.leaderNames(ctx, dirIDs)
		convpins.AnnotateSnapshotNames(dirIDs, names, func(id string) (*assistantwire.LeaderProgressSnapshot, bool) {
			if d := s.directionOf(id); d != nil {
				return d.Progress, d.ConversationOnly
			}
			return nil, false
		}, now)
		c.SpaceSupervisors = s.supervisorSummaries(ctx, now, true)
		livesnapshot.Directions(&c, dirIDs, names, cfg.Main, hidden)
		if !cleanRound && !background && s.autoSupervisionOn(ctx) {
			s.live.mu.Lock()
			snap := s.live.snap
			s.live.mu.Unlock()
			c.Snapshot = appendSnapshotSection(c.Snapshot, livesnapshot.AddRadar(snap, &c, cfg.Main, hidden, time.Now()))
		}
	case c.Leader:
		c.LeaderName = s.leaderNames(ctx, []string{p.SessionID})[p.SessionID]
		c.LeaderStatus = s.directionStatus(ctx, p.SessionID)
	}
	if (c.Main || c.Leader) && !background && !cleanRound {
		c.Snapshot = appendSnapshotSection(c.Snapshot, s.rulebooks().Correction(ctx, p.MachineID, p.SessionID, time.Now()))
	}
	s.notePromptProfile(p.SessionID, c)
	text := prompts.RenderAssistantContext(c)
	if modelLed && (cleanRound || s.runsScheduledTask(ctx, p.SessionID)) && s.visitor(ctx, p.MachineID, p.SessionID) == "" { // not the owner's queue
		if q := s.scheduledWorkQueueBlock(ctx, p.SessionID); q != "" {
			text = strings.TrimRight(text, "\n") + "\n\n" + q
		}
	}
	if firstAfterClear {
		return ContextResult{Text: text, CompactProfile: compaction.Delivery(), CompactInstructions: assistantsettings.ForProfile(ctx, s.store(), answerLanguage(s.hello(ctx).Locale), compaction.Delivery())}
	}
	res := s.contextResult(ctx, p, text, c.BackgroundStarted, cleanRound)
	res.Revision = revision
	return res
}

func (s *Service) beginRecallTurn(ctx context.Context, p ContextParams, sent *memrecall.TurnDedup) {
	contextbudget.BeginTurn(ctx, sent, func(sent *memrecall.TurnDedup) {
		s.live.turnRecall.BeginTurnWithContext(p.SessionID, sent, p.Query, p.Cwd)
	})
}

func (s *Service) directionClearSnapshot(ctx context.Context, machine, session string) string {
	return s.directionClearSnapshotWith(ctx, machine, session, nil)
}

func (s *Service) directionClearSnapshotWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	cfg := s.settings(ctx)
	loc := zoneOf(cfg.Timezone)
	web := s.webBase(ctx)
	open, total := s.snapshotOpenTodos(ctx, web)
	snapshot := prompts.Snapshot{Now: time.Now().In(loc), Zone: loc.String(), NoPhone: true,
		Language: answerLanguage(s.hello(ctx).Locale),
		Tasks:    s.snapshotTasksIncludingRecent(ctx, web, false), OpenTodos: open, OpenTodosTotal: total, OpenTodosLoaded: open != nil}
	if cfg.collaborationRolesOn() {
		s.addSnapshotRoles(ctx, &snapshot)
	}
	if s.isMain(ctx, session) {
		s.addSourceSyncToSnapshot(ctx, &snapshot)
	}
	snapshot = livesnapshot.Visible(snapshot, s.privateSeats(ctx, session), nil)
	text := livesnapshot.Fit(livesnapshot.Scope(snapshot, session), autonomy.SnapshotBudget(cfg.OrchestrationPolicy, snapshotBudget))
	text = appendSnapshotSection(text, prompts.RenderDirectionNotes(s.directionPrompt(ctx, session)))
	text = appendSnapshotSection(text, s.rulebooks().LeaderSection(ctx, machine, session, dedup, s.ownersPersonal, normalizeMemoryLine))
	return appendSnapshotSection(text, s.leaderDecisionsSection(ctx, machine, session))
}

// contextResult is Context's answer with text as its <persona-context> text: with the view errors to report, the
// background supervisor's announcement (backgroundStarted, "" for none) to confirm, the compaction instructions and,
// unless this is a clean round, the compaction recovery.
func (s *Service) contextResult(ctx context.Context, p ContextParams, text, backgroundStarted string, cleanRound bool) ContextResult {
	contextbudget.Step(ctx, "receipts and recovery")
	if !cleanRound && p.MachineID != "" && p.SessionID != "" {
		text = appendSnapshotSection(text, s.approvalDurable().FormatOwnPendingMessageSends(ctx, p.MachineID, p.SessionID, s.physicalAliases))
	}
	errs, receipts := s.viewErrors(ctx, p)
	if backgroundStarted != "" {
		receipts = append(receipts, assistantwire.ViewErrorReceipt{ItemID: backgroundAnnounceReceipt, Digest: backgroundStarted})
	}
	profile := s.compactionProfile(ctx, p)
	out := ContextResult{CompactProfile: profile, Text: text, ViewErrors: errs, Receipts: receipts, CompactInstructions: assistantsettings.ForProfile(ctx, s.store(), answerLanguage(s.hello(ctx).Locale), profile)}
	if !cleanRound {
		if p.PrepareRecovery && p.RecoveryID == "" {
			s.prepareCompactRecovery(ctx, p)
		}
		recovery := s.compactRecoveryContext(ctx, p)
		out.RecoveryID, out.Recovery = recovery.RecoveryID, recovery.Recovery
	}
	return out
}

// contextState is the last snapshot taken for the live context.
type contextState struct {
	mu                  sync.Mutex
	snap                *prompts.Snapshot
	at                  time.Time
	took, wait, slowest time.Duration // took: how long the read snap came from took; wait, slowest: tests' snapshotWait, snapshotSlowest (0: the consts)
	snapping            chan struct{} // closed when the snapshot being taken is in
	rev                 contextbudget.Revisions
	turnRecall          memrecall.TurnRecallLedger
	standing            memoryapp.Pins
	phone               livesnapshot.PhoneActivity
	profiles            sync.Map // session id → the prompt profile notePromptProfile last logged for it
	// usage: the merged usage accounts read with snap (usageKnown: there is a fleet to ask), turned into the model
	// allowance line at each message's own time (livesnapshot/quota.go), so its countdowns are never as old as the read.
	usage      []proto.UsageAccount
	usageKnown bool
}

// notePromptProfile logs which prompt profile the main conversation's or a direction leader's context has (direct or
// standard, with the role) the first time after a manager start and whenever it changes: the read-only way to tell which
// one such a conversation runs on (docs/assistant/assistant.md "Prompt profiles"). Other conversations are always
// standard and are not logged.
func (s *Service) notePromptProfile(session string, c prompts.AssistantContext) {
	profile, role := "standard", "main"
	if c.Direct {
		profile = "direct"
	}
	switch {
	case c.Background:
		return
	case c.Main:
	case c.Leader:
		role = "leader"
	default:
		return
	}
	if was, _ := s.live.profiles.Swap(session, profile+" "+role); was != profile+" "+role {
		s.logf("assistant: %s prompt profile %s (%s)", session, profile, role)
	}
}

// contextSnapshot is the live snapshot each message to the assistant starts with: the time, which machines are up,
// agents waiting for the user, unread Feishu chats and the rest of today's meetings. It is taken on every message, so
// it must not hold the message up: the sources are read at most every snapshotFresh, a message waits for a new read
// at most snapshotWait and otherwise goes with the last one (the time is always now). While reads take longer than
// snapshotWait (the last one did), a message does not wait at all: the read it starts would come too late for it
// anyway, and is there for the next message (#8948). Each source has a short deadline; a slow one is left out. The
// sources are read once for every conversation: scope ("" for all of them, snapshotScope) picks the tasks this one's
// lists show, background leaves out what only the main conversation acts on (livesnapshot.Background), and lookup says
// which tool this one reads the profile's tiers with (tierLookup; asked only when the profile in use has tiers, and
// nil or "" keeps what each tier is for in the snapshot).
func (s *Service) contextSnapshot(ctx context.Context, scope string, background bool, lookup func() string) string {
	text, _ := s.contextSnapshotRev(ctx, scope, background, false, false, true, "", "", lookup)
	return text
}

// contextSnapshotRev is contextSnapshot (main: of the main conversation) and the revision the snapshot's live part was read at
// (contextbudget.Revisions). leaderDirect: a direction leader under the direct prompt profile (leaderDirectOn), which gets
// the direct snapshot of its scope. mainKnown: only a conversation known to be in the main space may see its
// schedule and notifications. machine/self ("" for none known) mark the questions this conversation itself asked.
func (s *Service) contextSnapshotRev(ctx context.Context, scope string, background, main, leaderDirect, mainKnown bool, machine, self string, lookup func() string) (string, int64) {
	cs := &s.live
	cs.mu.Lock()
	snap, at, took, most, slowest := cs.snap, cs.at, cs.took, cmp.Or(cs.wait, snapshotWait), cmp.Or(cs.slowest, snapshotSlowest)
	usage, usageKnown := cs.usage, cs.usageKnown
	var wait chan struct{}
	if snap == nil || time.Since(at) >= snapshotFresh {
		if wait = cs.snapping; wait == nil {
			wait = make(chan struct{})
			cs.snapping = wait
			go s.takeSnapshot(wait)
		}
	}
	cs.mu.Unlock()
	if wait != nil {
		limit := most
		switch {
		case snap == nil || time.Since(at) > snapshotStale && time.Since(snap.Now) > snapshotStale:
			limit = slowest // nothing usable yet (one marked outdated, at zero, is as old as its read): wait for the sources' own deadlines
		case took > most:
			limit = 0 // the last read came too late for a message: this one goes with the snapshot it read
		}
		if limit > 0 {
			select {
			case <-wait:
			case <-time.After(limit):
			case <-ctx.Done():
			}
		}
		cs.mu.Lock()
		snap, usage, usageKnown = cs.snap, cs.usage, cs.usageKnown
		cs.mu.Unlock()
	}
	if snap == nil {
		return "", 0
	}
	cfg := s.settings(ctx)
	viewer, _ := s.activeSupervisor(ctx, self)
	hidden := s.privateSeats(ctx, self)
	out := livesnapshot.Visible(*snap, hidden, func(slug string) bool { return slug != viewer.Space && s.privateSupervisor(ctx, slug) })
	loc := zoneOf(cfg.Timezone)
	out.Now = time.Now().In(loc)
	out.Language = answerLanguage(s.hello(ctx).Locale)
	recentConv := cmp.Or(self, scope)
	if recentConv == "" && (main || mainKnown) {
		recentConv = cfg.Main
	}
	// The recently notified list and plan states are read live (the cached snapshot may be 45 s behind or waiting on
	// slow connector refreshes), and numbered with the read: overlapping sends to one conversation may arrive out of
	// order, and the node drops the older answer (node/assistant_context.go).
	if mainKnown {
		s.notifiedView(ctx) // Warm the log before taking the revision lock.
	}
	contextbudget.Step(ctx, "plans and notifications")
	rev := cs.rev.ReadLive(ctx, func() {
		if mainKnown {
			s.schedule().FillSnapshot(ctx, "", &out)
			var ok bool
			out.Notified, out.NotifiedTotal, ok = s.readNotified(ctx, time.Now())
			out.NotifiedUnavailable = !ok
		}
		if background {
			return
		}
		if mainKnown && cfg.Main != "" {
			if plans, total, ok := s.snapshotPlansLive(ctx, loc, out.Now, hidden); ok {
				out.Plans, out.PlansTotal = plans, total
			}
		}
		out.RecentPlans = s.snapshotRecentPlans(ctx, recentConv, loc, out.Now, hidden)
	})
	if main && !background {
		s.addSourceSyncToSnapshot(ctx, &out)
		if cfg.directPromptOn() { // the direct prompt profile's main conversation: the time and what needs the owner
			return prompts.RenderSnapshotDirect(models.BriefingHintsSnapshot(ctx, s.models(), livesnapshot.Direct(out, "", false)), out.Language), rev
		}
	}
	if leaderDirect && !main && !background {
		// A direction leader under the direct prompt profile (leaderDirectOn): the direct snapshot of the tasks its scope
		// shows. Without a main conversation the scope is "" and the leader sees every task, as under the standard profile.
		return prompts.RenderSnapshotDirect(models.BriefingHintsSnapshot(ctx, s.models(), livesnapshot.Direct(out, scope, true)), out.Language), rev
	}
	visitor := s.visitor(ctx, machine, self)
	if cfg.collaborationRolesOn() {
		s.addSnapshotRoles(ctx, &out)
	} else {
		if out.ModelProfile = s.modelProfileContext(ctx); out.ModelProfile != nil && len(out.ModelProfile.Tiers) > 0 && lookup != nil {
			out.ModelProfile.Lookup = lookup()
		}
		out.DefaultCodingAgent = s.models().DefaultCodingAgentSummary(requestrole.WithVisitor(ctx, visitor))
	}
	out.Quota = livesnapshot.Quota(usage, usageKnown, out.Now, out.Now.Location(), s.logicalHistory().PhysicalDevices()) // the model allowance line and coarse guardrails (#34143)
	if background {
		out = livesnapshot.Background(out)
	} else if !main && scope == "" && self != "" && (cfg.Main != "" || s.runsScheduledTask(ctx, self)) {
		out.NoOverview = true
	}
	out = livesnapshot.Scope(out, scope)
	out.Asked = livesnapshot.MarkAskedBy(out.Asked, machine, self)
	if out.NoOverview && cs.phone.Active(machine, self, out.Now) && (!background || backgroundKeepsContext(cfg)) {
		out.NoPhone, out.Apps = false, snap.Apps
	}
	return livesnapshot.Fit(livesnapshot.Visitor(out, visitor != ""), autonomy.SnapshotBudget(s.settings(ctx).OrchestrationPolicy, snapshotBudget)), rev // a visitor's: none of the owner's own life
}

func (s *Service) addSnapshotRoles(ctx context.Context, out *prompts.Snapshot) {
	profile, err := s.models().RolesShown(ctx)
	if err != nil || profile == nil {
		return
	}
	out.SetRoleCatalog(*profile, models.EffectiveDefaultRole(profile.Tiers, string(profile.DefaultRole)))
}

// tierLookupTools are the tools that tell a model profile's tiers in full (what each runs on and is for), the one in
// toolfold.LegacyCoreTools first.
var tierLookupTools = []string{"model_profiles_list", "model_profile_get"}

func (s *Service) tierLookup(ctx context.Context, machine, session string, background bool) string {
	tools := s.ToolsFor(ctx, machine, session)
	if background && !backgroundKeepsContext(s.settings(ctx)) {
		tools = roundTools(tools)
	}
	return livesnapshot.PickTierLookupTool(tools, tierLookupTools)
}

// snapshotScope: "" (every task) for main, the background supervisor, a scheduled task's own conversation and while
// there is no main conversation; else, and always for a visitor's (on machine), id: the tasks it handed out (#8666).
func (s *Service) snapshotScope(ctx context.Context, machine, id string) string {
	if id == "" || s.visitor(ctx, machine, id) == "" && (s.settings(ctx).Main == "" || s.isMain(ctx, id) || s.isBackgroundSession(ctx, id) || s.runsScheduledTask(ctx, id)) {
		return ""
	}
	return id
}

func (s *Service) leaderDirectOn(ctx context.Context, id string) bool {
	return id != "" && s.settings(ctx).directPromptOn() && s.isLeader(ctx, id) && !s.isMain(ctx, id) &&
		!s.isBackgroundSession(ctx, id) && !s.runsScheduledTask(ctx, id) && !s.isInboxSession(ctx, id)
}

// runsScheduledTask: session is a scheduled task's own conversation (Task.RunSessionID).
func (s *Service) runsScheduledTask(ctx context.Context, session string) bool {
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.RunSessionID == session {
			return true
		}
	}
	return false
}

const (
	snapshotFresh   = 45 * time.Second
	snapshotWait    = 1500 * time.Millisecond
	snapshotStale   = 30 * time.Minute
	snapshotSlowest = 5 * time.Second

	// snapshotBudget: characters of rendered snapshot one message may carry (#3203). The block stays in the
	// conversation, so its size is what every message adds to the context until the next compaction; the node sends
	// only the sections that changed, but after a compaction or a restart it sends all of them again.
	snapshotBudget = livesnapshot.DefaultSnapshotBudget
)

// takeSnapshot reads the sources and keeps the result for contextSnapshot; done is closed when it is in.
func (s *Service) takeSnapshot(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(s.live.slowest, snapshotSlowest))
	defer cancel()
	start := time.Now()
	loc := s.location(ctx)
	now := time.Now().In(loc)
	devices, phone, apps := s.devicesAndPhone(ctx)
	snap := prompts.Snapshot{Now: now, Zone: loc.String(), PhoneOnline: phone, Apps: clientapps.SnapshotApps(apps)}
	// A message may be waiting for this read: the slowest sources are read side by side, each filling its own fields.
	var wg sync.WaitGroup
	var connectors time.Duration
	wg.Go(func() { // one ask for both sections: each connector builds its chats and meetings in one answer
		t := time.Now()
		live := s.connectorSnapshots(ctx)
		snap.Chats, snap.Calendar = snapshotChats(live), snapshotCalendar(live, now)
		connectors = time.Since(t)
	})
	var usage []proto.UsageAccount
	usageKnown := s.devs != nil
	if usageKnown {
		wg.Go(func() { usage = s.snapshotUsage(ctx) })
	}
	for _, m := range devices {
		snap.Machines = append(snap.Machines, prompts.SnapshotMachine{Name: m.Name, ID: m.ID, Online: m.Online})
	}
	web := s.webBase(ctx)        // the agents' and tasks' links (#2194)
	_ = s.ensureTodosLoaded(ctx) // a first load also corrects the to-dos it read: done before anything below reads them
	wg.Go(func() { snap.Tasks = s.snapshotTasks(ctx, web) })
	wg.Go(func() { snap.Plans, snap.PlansTotal = s.snapshotPlans(ctx, loc, now) })
	wg.Go(func() { snap.MatterHealth = s.snapshotMatterHealth(ctx, now, web) })
	snap.Needs, snap.Unread, snap.Awaiting, snap.Waiting, snap.Done, snap.Muted, snap.Working = s.snapshotAgents(ctx, devices, web)
	snap.OpenTodos, snap.OpenTodosTotal = s.snapshotOpenTodos(ctx, web)
	snap.OpenTodosLoaded = snap.OpenTodos != nil
	snap.Approvals = s.snapshotApprovals(ctx, web)
	snap.Unaccepted, snap.UnacceptedTotal = s.snapshotUnaccepted(ctx, loc)
	snap.Asked = s.snapshotAsked(ctx)
	snap.FollowingEnabled = s.inboxConfig(ctx).Agent.Enabled && s.inboxReady(ctx) == nil
	if snap.FollowingEnabled {
		snap.Following, snap.FollowingTotal = s.snapshotFollowing(ctx, loc)
	}
	if e, err := s.knowledge.Get(ctx); err == nil {
		snap.KB = e.PromptContext(ctx, 6, 8)
	}
	wg.Wait()
	took := time.Since(start)
	if most := cmp.Or(s.live.wait, snapshotWait); took > most {
		// Messages go with the snapshot before this one meanwhile (contextSnapshot); the connectors' share says
		// whether a connector's live state is what is slow.
		s.logf("assistant: live snapshot: the read took %s (connectors %s), longer than a message waits (%s): messages go with the last one",
			took.Round(time.Millisecond), connectors.Round(time.Millisecond), most)
	}

	cs := &s.live
	cs.mu.Lock()
	cs.snap, cs.at, cs.took, cs.snapping = &snap, time.Now(), took, nil
	cs.usage, cs.usageKnown = usage, usageKnown
	cs.mu.Unlock()
	close(done)
}

// snapshotMatterHealth is what the matter radar shows: the open matters, handoffs and jobs, and the scheduled reviews
// that failed.
func (s *Service) snapshotMatterHealth(ctx context.Context, now time.Time, web string) (health []prompts.MatterObservation) {
	if st, ok := s.store().(livesnapshot.HealthReader); ok && s.autoSupervisionOn(ctx) {
		health = livesnapshot.ReadHealth(ctx, st, now)
	}
	s.schedule().LoadSchedule(ctx) // warm run history before the radar reads it, even when supervision is off
	if s.autoSupervisionOn(ctx) {
		health = append(health, livesnapshot.ScheduleHealth(ctx, s.schedule(), now.In(s.location(ctx)), web, s.scheduleFailureTarget,
			func(id string) livesnapshot.TodoFacts {
				t, _ := s.todoNow(id)
				facts := livesnapshot.TodoFacts{ID: assistantwire.RadarTodoID(t.ID), Title: t.Title, Origin: t.Origin,
					Done: !scheduleTodoOpen(t), Supervisor: supervisorOf(t)}
				if v := t.Supervision; v != nil {
					facts.FollowedUpAt, facts.ResumedAt = v.FollowedUpAt, v.ResumedAt
					if v.Progress != nil {
						facts.ProgressAt = &v.Progress.At
					}
				}
				return facts
			}, func(id string) string { return s.originDisplayName(ctx, s.settings(ctx), id) })...)
	}
	return health
}

// snapshotStale makes the next message take a new snapshot (what it holds just changed).
func (s *Service) snapshotStale() {
	cs := &s.live
	cs.mu.Lock()
	cs.at = time.Time{}
	cs.mu.Unlock()
}

// snapshotOld makes the next message take a new snapshot, waiting for it no longer than for any snapshot past
// snapshotFresh: what changed (a scheduled run's outcome) is news, but the snapshot held is not wrong to read meanwhile.
func (s *Service) snapshotOld() {
	cs := &s.live
	cs.mu.Lock()
	if old := time.Now().Add(-snapshotFresh); cs.at.After(old) {
		cs.at = old
	}
	cs.mu.Unlock()
}

func (s *Service) resetLiveSnapshot() {
	cs := &s.live
	cs.mu.Lock()
	cs.snap, cs.at = nil, time.Time{}
	cs.mu.Unlock()
}

func (s *Service) updateToolLanguage(ctx context.Context) bool {
	language := s.toolLanguage(ctx)
	s.prefs.mu.Lock()
	defer s.prefs.mu.Unlock()
	changed := s.prefs.mcpLanguage != language
	s.prefs.mcpLanguage = language
	return changed
}

// ProfileChanged reloads after a profile or model edit. External defaults
// use the narrower projections at the point where the hello is merged.
func (s *Service) ProfileChanged(ctx context.Context) {
	s.resetLiveSnapshot()
	s.prefs.profile.Expire()
	if s.updateToolLanguage(ctx) {
		s.mcpChanges.Notify()
	}
	s.models().InvalidateLauncherListCache("")
	s.resumeSetupRelays(ctx, "", "", false)
	// A manager.json pin may have changed the supervision interval even though the saved settings did not.
	s.rescheduleSupervision()
}

const (
	snapshotAgentOutside  = livesnapshot.AgentOutside
	snapshotAgentNeedsYou = livesnapshot.AgentNeedsYou
	snapshotAgentAwaiting = livesnapshot.AgentAwaiting
	snapshotAgentDone     = livesnapshot.AgentDone
	snapshotAgentUnread   = livesnapshot.AgentUnread
)

func snapshotAgentGroup(c proto.Session, now time.Time) string {
	return livesnapshot.AgentGroup(c, now, silentRow(c), upstreamRow(c), unverifiedAgyTurn(c))
}

func (s *Service) snapshotAgents(ctx context.Context, devices []Device, web string) (needs, unread, awaiting, waiting, done, muted []prompts.SnapshotAgent, working []prompts.SnapshotAgent) {
	now, lang := time.Now(), s.lang(ctx)
	var buckets livesnapshot.AgentBuckets
	for _, m := range devices {
		list, off, _ := s.sessionsMuted(ctx, m.ID)
		for _, c := range list {
			if c.Assistant || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			c.State = c.FoldedState()
			a := prompts.SnapshotAgent{Space: runSpace(c), Label: agentLabel(c), Machine: m.ID, Session: short(c.SessionID),
				Link: sessionLink(web, m.ID, c.SessionID, false), Ultracode: ultracodeState(c.Ultracode), Plan: snapshotPlan(c)}
			var closeout *prompts.SnapshotAgentCloseout
			var upLine string
			if c.Work != nil && c.Work.Phase != proto.WorkWorking {
				closeout = snapshotCloseout(c.Work)
			}
			silent, upstream := silentRow(c), upstreamRow(c)
			if !silent && upstream {
				upLine = s.upstreamSnapshotLine(lang, m.ID, c)
			}
			a.Line, a.Closeout, a.AsksUser = livesnapshot.BuildAgentLine(c, closeout, upLine, silent, upstream)
			buckets.AddAgent(a, snapshotAgentGroup(c, now), off[c.SessionID])
		}
	}
	return buckets.Lists()
}

// connectorSnapshots are the live states of the hub's signed-in connectors that keep one (connector.Snapshot: a chat
// service through a plugin; app.call connectors.snapshots), waited for 3 seconds; those that do not answer in time are
// left out.
func (s *Service) connectorSnapshots(ctx context.Context) []connector.SnapshotData {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var res struct {
		Snapshots []connector.SnapshotData `json:"snapshots"`
	}
	if err := s.appCall(ctx, AppConnectors, ConnectorsSnapshots, map[string]any{"tz": s.location(ctx).String()}, &res); err != nil {
		return nil
	}
	return res.Snapshots
}

func snapshotChats(live []connector.SnapshotData) *prompts.SnapshotChats {
	return livesnapshot.Chats(live)
}
func snapshotCalendar(live []connector.SnapshotData, now time.Time) *prompts.SnapshotCalendar {
	return livesnapshot.Calendar(live, now)
}

// followingInboxItems returns deep copies of open inbox matters waiting on follow-up without mutating state.
func (s *Service) followingInboxItems(ctx context.Context) []InboxItem {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.followingItemsLocked()
}

// followingViews maps listed following copies to the read package's pure view.
func followingViews(items []InboxItem) []inboxread.FollowView {
	views := make([]inboxread.FollowView, 0, len(items))
	for _, it := range items {
		var since *time.Time
		if it.Handling != nil && it.Handling.Since != nil {
			t := *it.Handling.Since
			since = &t
		}
		views = append(views, inboxread.NewFollowView(it.ID, it.Title, it.Where, it.Now, it.open(),
			it.Now == NowFollowUpAsk, it.Now == NowCheckDue, it.Follow, since))
	}
	return views
}

// snapshotFollowing is the main conversation's short view of the matters being followed, earliest check first and
// those without a check time last. The total counts every selected matter, not only the five lines the snapshot shows.
func (s *Service) snapshotFollowing(ctx context.Context, loc *time.Location) ([]prompts.SnapshotFollowing, int) {
	return inboxread.SnapshotFollowing(followingViews(s.followingInboxItems(ctx)), loc)
}

// snapshotPlans returns pending main-conversation plan cards (at most five, last seven days).
func (s *Service) snapshotPlans(ctx context.Context, loc *time.Location, now time.Time) ([]prompts.SnapshotPlan, int) {
	plans, total, _ := s.snapshotPlansLive(ctx, loc, now, nil)
	return plans, total
}

func (s *Service) snapshotPlansLive(ctx context.Context, loc *time.Location, now time.Time, hidden map[string]bool) ([]prompts.SnapshotPlan, int, bool) {
	main := s.settings(ctx).Main
	if main == "" {
		return nil, 0, false
	}
	items, plans, err := s.feed(ctx, main, now.Add(-7*24*time.Hour))
	if err != nil {
		return nil, 0, false
	}
	var views []livesnapshot.PlanView
	seen := map[string]bool{}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		p := plans[it.Ref]
		if it.Kind != feedPlan || seen[it.Ref] || p == nil || p.State != planOpen {
			continue
		}
		seen[it.Ref] = true
		views = append(views, s.planViewOf(p, false))
	}
	out, total := livesnapshot.BuildOpenPlans(views, loc, hidden)
	return out, total, true
}

func (s *Service) planViewOf(p *TaskPlan, withLive bool) livesnapshot.PlanView {
	tasks := make([]livesnapshot.PlanTaskView, len(p.Tasks))
	for i, t := range p.Tasks {
		var agyMode string
		if t.AgyMode != nil {
			agyMode = *t.AgyMode
		}
		var inFlight, failedStart, done, hasAgent bool
		if withLive && !t.Skipped && t.TodoID != "" {
			inFlight = s.taskStartInFlight(t.TodoID)
			if todo, ok := s.todoNow(t.TodoID); ok {
				failedStart, done, hasAgent = todo.failedStart(), todo.DoneAt != nil, todoHasStartedAgent(todo)
			}
		}
		tasks[i] = livesnapshot.NewPlanTaskView(t.Title, t.Supervisor, agyMode, t.OwnerStarted, t.Skipped, t.TodoID, t.Queue != nil, t.Error, inFlight, failedStart, done, hasAgent)
	}
	return livesnapshot.NewPlanView(p.ID, p.State, p.Resolution, p.CreatedAt, p.UpdatedAt, tasks)
}

func (s *Service) snapshotRecentPlans(ctx context.Context, conv string, loc *time.Location, now time.Time, hidden map[string]bool) []prompts.SnapshotRecentPlan {
	if conv == "" {
		return nil
	}
	plans, err := s.conversationPlans(ctx, conv)
	if err != nil || len(plans) == 0 {
		return nil
	}
	views := make([]livesnapshot.PlanView, 0, len(plans))
	for _, p := range plans {
		if p != nil {
			views = append(views, s.planViewOf(p, true))
		}
	}
	return livesnapshot.BuildRecentPlans(views, now, loc, hidden)
}

func ultracodeState(v *bool) string { return livesnapshot.UltracodeState(v) }
func planSnapshotRow(p *TaskPlan, loc *time.Location) prompts.SnapshotPlan {
	var nilSvc *Service
	return livesnapshot.PlanRow(nilSvc.planViewOf(p, false), loc)
}

// snapshotQuotaWait: how long a snapshot read waits for the usage accounts (snapshotUsage), well within snapshotWait.
const snapshotQuotaWait = time.Second

// snapshotUsage reads merged usage accounts up to snapshotQuotaWait, falling back to cached usage.
func (s *Service) snapshotUsage(ctx context.Context) []proto.UsageAccount {
	got := make(chan []proto.UsageAccount, 1)
	go func() { got <- s.models().UsageAccounts(context.WithoutCancel(ctx)) }()
	timer := time.NewTimer(snapshotQuotaWait)
	defer timer.Stop()
	select {
	case accounts := <-got:
		return accounts
	case <-timer.C:
	case <-ctx.Done():
	}
	cs := &s.live
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.usage
}

func (s *Service) taskConversationContext(ctx context.Context, p ContextParams) (ContextResult, bool) {
	task, found, err := s.taskConversationOf(ctx, p.MachineID, p.SessionID)
	if err != nil {
		s.logf("task context: %v", err)
		return ContextResult{}, true // never replace an unreadable task context with the global snapshot
	}
	if !found {
		return ContextResult{}, false
	}
	space, _, known := s.contextSpace(ctx, p, false)
	if !known || s.spaceProfile(ctx, space).ContextMode == "none" {
		return s.contextResult(ctx, p, "", "", true), true
	}
	ctx = memoryapp.WithTurn(ctx, space, p.Query)
	text := taskapp.ConversationContext(answerLanguage(s.hello(ctx).Locale), task.ID, task.Title, task.Notes, task.DoneAt != nil || task.CancelledAt != nil)
	dedup := memrecall.NewTurnDedup()
	text = s.withStandingMemoryWith(ctx, p.MachineID, p.SessionID, text, dedup)
	text = appendSnapshotSection(text, s.entityMemorySectionWith(ctx, p.MachineID, p.SessionID, p.Query, dedup))
	s.beginRecallTurn(ctx, p, dedup)
	return s.contextResult(ctx, p, text, "", true), true
}
