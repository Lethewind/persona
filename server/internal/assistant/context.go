package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/models"
	assistantsettings "github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) compactionProfile(ctx context.Context, p ContextParams) compaction.CompactionProfile {
	_ = s.ensureTodosLoaded(ctx)
	_, worker := s.openTodoOfAgent(p.MachineID, p.SessionID)
	seat, ok := s.activeSupervisor(ctx, p.SessionID)
	return compaction.Select(worker || (ok && seat.IsSpace()) || s.isMain(ctx, p.SessionID) || s.isLeader(ctx, p.SessionID) || s.isBackgroundSession(ctx, p.SessionID))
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
			s.live.turnRecall.BeginTurnWithContext(p.SessionID, dedup, p.Query, p.Cwd)
			return s.contextResult(ctx, p, text, "", false)
		}
		snapshot, revision = s.contextSnapshotRev(ctx, s.snapshotScope(ctx, p.SessionID), background, s.isMain(ctx, p.SessionID), leaderDirect, mainKnown, p.MachineID, p.SessionID, func() string {
			return s.tierLookup(ctx, p.MachineID, p.SessionID, background)
		})
		switch {
		case direct: // memory and topics are read with the tools
		case leaderDirect:
			// The owner's rules and decisions for the direction stay; memory, project notes and topics are read with the tools.
			snapshot = appendSnapshotSection(snapshot, s.leaderRulebooksSectionWith(ctx, p.MachineID, p.SessionID, dedup))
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
	s.live.turnRecall.BeginTurnWithContext(p.SessionID, dedup, p.Query, p.Cwd)
	modelLed := s.modelLedOrchestration(ctx)
	c := prompts.AssistantContext{ScheduledWorkPlan: cleanRound && s.settings(ctx).workGuideOn(), ModelLed: modelLed, Autonomous: s.autonomousOrchestration(ctx), Snapshot: snapshot, Owner: s.owner(ctx),
		Main: s.isMain(ctx, p.SessionID), Leader: s.isLeader(ctx, p.SessionID), Background: background, Direct: direct || leaderDirect, Language: answerLanguage(s.hello(ctx).Locale)}
	_, c.ToneCard, _ = s.toneSessionBlock(ctx, p.MachineID, p.SessionID, nil, true) // its own section, sent again only when it changes (H4)
	switch {
	case c.Main:
		cfg := s.settings(ctx)
		c.BackgroundStarted = s.announceBackground(ctx) // until a message carrying it is delivered: its tasks are followed up in the background now (supervise_background.go)
		names := s.leaderNames(ctx, cfg.Leaders)
		hidden := s.privateSeats(ctx, cfg.Main)
		c.SpaceSupervisors = s.supervisorSummaries(ctx, time.Now(), true)
		livesnapshot.Directions(&c, cfg.Leaders, names, cfg.Main, hidden)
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
	if modelLed && (cleanRound || s.runsScheduledTask(ctx, p.SessionID)) {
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
	text = appendSnapshotSection(text, s.leaderRulebooksSectionWith(ctx, machine, session, dedup))
	return appendSnapshotSection(text, s.leaderDecisionsSection(ctx, machine, session))
}

// contextResult is Context's answer with text as its <persona-context> text: with the view errors to report, the
// background supervisor's announcement (backgroundStarted, "" for none) to confirm, the compaction instructions and,
// unless this is a clean round, the compaction recovery.
func (s *Service) contextResult(ctx context.Context, p ContextParams, text, backgroundStarted string, cleanRound bool) ContextResult {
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
	rev                 contextRevisions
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

func (s *Service) contextSnapshotWithSourceSync(ctx context.Context, scope string, background, main bool, lookup func() string) string {
	text, _ := s.contextSnapshotRev(ctx, scope, background, main, false, true, "", "", lookup)
	return text
}

// contextSnapshotRev is contextSnapshotWithSourceSync and the revision the snapshot's live part was read at
// (contextRevisions). leaderDirect: a direction leader under the direct prompt profile (leaderDirectOn), which gets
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
		case snap == nil || time.Since(at) > snapshotStale:
			limit = slowest // nothing usable yet: wait for the sources' own deadlines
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
	out := livesnapshot.Visible(*snap, s.privateSeats(ctx, self), func(slug string) bool { return slug != viewer.Space && s.privateSupervisor(ctx, slug) })
	out.Now = time.Now().In(zoneOf(cfg.Timezone))
	out.Language = answerLanguage(s.hello(ctx).Locale)
	// The recently notified list is read live (the cached snapshot may be 45 s behind), from the log's in-memory view
	// (never waiting for its lock), and numbered with the read: overlapping sends to one conversation may arrive out of
	// order, and the node drops the older answer (node/assistant_context.go).
	var rev int64
	if mainKnown {
		s.notifiedView(ctx) // a cold log is read before the numbering lock is taken
		rev = cs.rev.readLive(func() {
			s.schedule().FillSnapshot(ctx, "", &out)
			var ok bool
			out.Notified, out.NotifiedTotal, ok = s.readNotified(ctx, time.Now())
			out.NotifiedUnavailable = !ok
		})
	} else {
		rev = cs.rev.readLive(func() {})
	}
	if main && !background {
		s.addSourceSyncToSnapshot(ctx, &out)
		if cfg.directPromptOn() { // the direct prompt profile's main conversation: the time and what needs the owner
			return prompts.RenderSnapshotDirect(livesnapshot.Direct(out, "", false), out.Language), rev
		}
	}
	if leaderDirect && !main && !background {
		// A direction leader under the direct prompt profile (leaderDirectOn): the direct snapshot of the tasks its scope
		// shows. Without a main conversation the scope is "" and the leader sees every task, as under the standard profile.
		return prompts.RenderSnapshotDirect(livesnapshot.Direct(out, scope, true), out.Language), rev
	}
	if cfg.collaborationRolesOn() {
		s.addSnapshotRoles(ctx, &out)
	} else {
		if out.ModelProfile = s.modelProfileContext(ctx); out.ModelProfile != nil && len(out.ModelProfile.Tiers) > 0 && lookup != nil {
			out.ModelProfile.Lookup = lookup()
		}
		out.DefaultCodingAgent = s.models().DefaultCodingAgentSummary(ctx)
	}
	out.Quota = livesnapshot.Quota(usage, usageKnown, out.Now, out.Now.Location()) // the model allowance line (#34143)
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
	return livesnapshot.Fit(out, autonomy.SnapshotBudget(s.settings(ctx).OrchestrationPolicy, snapshotBudget)), rev
}

func (s *Service) addSnapshotRoles(ctx context.Context, out *prompts.Snapshot) {
	profile, err := s.models().RoleSnapshot(ctx)
	if err != nil || profile == nil {
		return
	}
	out.SetRoleCatalog(*profile, models.EffectiveDefaultRole(profile.Tiers, string(profile.DefaultRole)))
}

// tierLookupTools are the tools that tell a model profile's tiers in full (what each runs on and is for), the one in
// toolfold.LegacyCoreTools first.
var tierLookupTools = []string{"model_profiles_list", "model_profile_get"}

// tierLookup is the tool the conversation session on machine can read the tiers of the profile in use with: the first
// of tierLookupTools in its own tool list, "" when the list has neither. With one, its snapshot names the tiers and
// points to the tool; without one it keeps what each tier runs on and is for, since the conversation still picks a
// tier for task_plan by that and has nowhere else to read it (#16606). The list is the one its process is given
// (ToolsFor: the registry less what the conversation's guard and visibility rules take out), and for the background
// supervisor whose rounds start clean the round's (roundTools: the node starts a round with that narrower set,
// supervise_round.go; where it could not and every tool is listed, the tiers' purposes cost only their characters).
// So the answer follows the tool lists: a round that comes to list a lookup gets the short line with no change here.
func (s *Service) tierLookup(ctx context.Context, machine, session string, background bool) string {
	tools := s.ToolsFor(ctx, machine, session)
	if background && !backgroundKeepsContext(s.settings(ctx)) {
		tools = roundTools(tools)
	}
	for _, name := range tierLookupTools {
		if slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name }) {
			return name
		}
	}
	return ""
}

// snapshotScope is whose tasks conversation id's snapshot lists (#8666): "" for every task in the main conversation,
// the background supervisor that follows its tasks up (supervise_background.go), a scheduled task's own conversation
// (a briefing goes over all of them) and while there is no main conversation; else id, for only the tasks it handed
// out or supervises, as agent_control.go othersTask counts them. A leader is such a conversation. The design gives the
// whole list to the main conversation (docs/assistant/todos.md); another conversation that got it took the user's
// question for one of the others' tasks, which crowded its own out of the first rows.
func (s *Service) snapshotScope(ctx context.Context, id string) string {
	if id == "" || s.settings(ctx).Main == "" || s.isMain(ctx, id) || s.isBackgroundSession(ctx, id) || s.runsScheduledTask(ctx, id) {
		return ""
	}
	return id
}

// leaderDirectOn reports whether direction leader id takes the direct prompt profile (docs/assistant/assistant.md
// "Prompt profiles"): the profile is on, id is a leader, and it is not the main conversation, the background supervisor,
// a scheduled task's own conversation or an Inbox conversation, which keep the standard context. The manager's context
// and the node's launch (direct_leader, putSupervisionInstructions) both follow it.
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
	snapshotBudget = 6000
)

// takeSnapshot reads the sources and keeps the result for contextSnapshot; done is closed when it is in.
func (s *Service) takeSnapshot(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(s.live.slowest, snapshotSlowest))
	defer cancel()
	start := time.Now()
	loc := s.location(ctx)
	now := time.Now().In(loc)
	devices, phone, apps := s.devicesAndPhone(ctx)
	snap := prompts.Snapshot{Now: now, Zone: loc.String(), PhoneOnline: phone, Apps: snapshotApps(apps)}
	var wg sync.WaitGroup
	var connectors time.Duration
	wg.Add(1)
	go func() { // one ask for both sections: each connector builds its chats and meetings in one answer
		defer wg.Done()
		t := time.Now()
		live := s.connectorSnapshots(ctx)
		snap.Chats, snap.Calendar = snapshotChats(live), snapshotCalendar(live, now)
		connectors = time.Since(t)
	}()
	var usage []proto.UsageAccount
	usageKnown := s.devs != nil
	if usageKnown {
		wg.Add(1)
		go func() {
			defer wg.Done()
			usage = s.snapshotUsage(ctx)
		}()
	}
	for _, m := range devices {
		snap.Machines = append(snap.Machines, prompts.SnapshotMachine{Name: m.Name, ID: m.ID, Online: m.Online})
	}
	web := s.webBase(ctx) // the agents' and tasks' links (#2194)
	snap.Needs, snap.Unread, snap.Awaiting, snap.Waiting, snap.Done, snap.Muted, snap.Working = s.snapshotAgents(ctx, devices, web)
	snap.Tasks = s.snapshotTasks(ctx, web)
	snap.OpenTodos, snap.OpenTodosTotal = s.snapshotOpenTodos(ctx, web)
	snap.OpenTodosLoaded = snap.OpenTodos != nil
	snap.Approvals = s.snapshotApprovals(ctx, web)
	snap.Unaccepted, snap.UnacceptedTotal = s.snapshotUnaccepted(ctx, loc)
	snap.Plans, snap.PlansTotal = s.snapshotPlans(ctx, loc, now)
	snap.Asked = s.snapshotAsked(ctx)
	if st, ok := s.store().(livesnapshot.HealthReader); ok && s.autoSupervisionOn(ctx) {
		snap.MatterHealth = livesnapshot.ReadHealth(ctx, st, now)
	}
	s.schedule().LoadSchedule(ctx) // warm run history before the radar reads it, even when supervision is off
	if s.autoSupervisionOn(ctx) {
		snap.MatterHealth = append(snap.MatterHealth, livesnapshot.ScheduleHealth(ctx, s.schedule(), now.In(s.location(ctx)), web, s.scheduleFailureTarget,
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

type snapshotAgentGroupKind string

const (
	snapshotAgentOutside  snapshotAgentGroupKind = ""
	snapshotAgentNeedsYou snapshotAgentGroupKind = "needs_you"
	snapshotAgentWorking  snapshotAgentGroupKind = "working"
	snapshotAgentAwaiting snapshotAgentGroupKind = "awaiting"
	snapshotAgentWaiting  snapshotAgentGroupKind = "waiting"
	snapshotAgentDone     snapshotAgentGroupKind = "done"
	snapshotAgentUnread   snapshotAgentGroupKind = "unread"
)

// snapshotAgentGroup is the live snapshot category a session belongs in before muted sessions are separated. The
// empty value means it is not in the snapshot; done and the time-limited categories use UpdatedAt, as the snapshot
// always has (not Work.TurnAt).
func snapshotAgentGroup(c proto.Session, now time.Time) snapshotAgentGroupKind {
	recent := now.Sub(c.UpdatedAt) < 24*time.Hour
	w := c.Work
	switch {
	case c.State == proto.StateNeedsYou, silentRow(c), upstreamRow(c):
		return snapshotAgentNeedsYou // a turn with no output or a persistent upstream stall needs visibility (#10187, #13372)
	case unverifiedAgyTurn(c):
		return snapshotAgentOutside
	case c.State == proto.StateWorking:
		return snapshotAgentWorking
	case c.AwaitsReply && c.State == proto.StateIdle && recent:
		return snapshotAgentAwaiting // seen, its question unanswered (#5096)
	// A decision with no card up (cards off, muted, "Not now") is not "Needs you": the lists, the badges and the Live
	// Activity go by the state (docs/protocol/agent-states.md), so it stays "Unread" with what it waits for, or is seen.
	case w != nil && w.Phase == proto.WorkBlocked && w.On != proto.WaitUser && c.State != proto.StateUnread && recent:
		return snapshotAgentWaiting // the hub waits it out (an unread one is left for the user)
	case w != nil && w.Phase == proto.WorkDone && recent:
		return snapshotAgentDone
	case c.State == proto.StateUnread && recent:
		return snapshotAgentUnread
	default:
		return snapshotAgentOutside
	}
}

// snapshotAgents sorts the agents by what they need: the work state (agents_work.go, docs/assistant/agent-work.md) says what a stopped one
// waits for or concluded. Each has its page in the web app at web ("" for none). The muted ones (the agent or its
// space) are in none of the others: the Live Activity, the Agents badge and the inbox leave them out
// (docs/apple/live-activity.md), so "Needs you" here does too; they are told apart, for when the user asks about them (#4562).
func (s *Service) snapshotAgents(ctx context.Context, devices []Device, web string) (needs, unread, awaiting, waiting, done, muted []prompts.SnapshotAgent,
	working []prompts.SnapshotAgent) {
	now := time.Now()
	lang := s.lang(ctx)
	for _, m := range devices {
		list, off, _ := s.sessionsMuted(ctx, m.ID)
		for _, c := range list {
			if c.Assistant || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			c.State = c.FoldedState()
			a := prompts.SnapshotAgent{Space: runSpace(c), Label: agentLabel(c), Machine: m.ID, Session: short(c.SessionID),
				Link: sessionLink(web, m.ID, c.SessionID, false), Ultracode: ultracodeState(c.Ultracode), Plan: snapshotPlan(c)}
			w := c.Work
			if w != nil && w.Phase != proto.WorkWorking {
				a.Line, a.Closeout = w.Line, snapshotCloseout(w)
			}
			if a.Line == "" && c.AwaitsReply {
				a.Line = c.Asks // what it asks (#5096)
			}
			if silentRow(c) {
				a.Line = c.TurnError // why it is the owner's: no output, or Persona's Stop (#10187)
			} else if upstreamRow(c) {
				a.Line = s.upstreamSnapshotLine(lang, m.ID, c) // persistent upstream 5xx / pool outage (#13372)
			}
			a.Line = clip(oneLine(a.Line), 160)
			// An unread one stopped on the user's decision keeps its row among the unread (#16606).
			a.AsksUser = c.AwaitsReply || w != nil && w.Phase == proto.WorkBlocked && w.On == proto.WaitUser
			group := snapshotAgentGroup(c, now)
			if group == snapshotAgentOutside {
				continue
			}
			if off[c.SessionID] {
				muted = append(muted, a)
				continue
			}
			switch group {
			case snapshotAgentNeedsYou:
				needs = append(needs, a)
			case snapshotAgentWorking:
				working = append(working, a)
			case snapshotAgentAwaiting:
				awaiting = append(awaiting, a)
			case snapshotAgentWaiting:
				waiting = append(waiting, a)
			case snapshotAgentDone:
				done = append(done, a)
			case snapshotAgentUnread:
				unread = append(unread, a)
			}
		}
	}
	return needs, unread, awaiting, waiting, done, muted, working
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

// followingInboxItems returns deep copies of the open matters waiting on the other
// side or back with the user for a follow-up. The normal readiness path loads
// persisted items first, so a cold start is not mistaken for an empty inbox; an
// unavailable store leaves the section out instead. It deliberately does not use
// inboxList or inboxListAt: those stamp arrival times on the items they read. The
// read owner takes the lock and returns caller-owned snapshots; the selection and
// copies write no item, database or chain.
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

// snapshotPlans are the plan cards in the main conversation still waiting for the user's "Start" (#4453), newest first:
// at most five (total: all of them), of the last seven days. A plan has no todo until it starts, so nothing else in
// the snapshot shows it, and the "Morning briefing" could not bring it up.
func (s *Service) snapshotPlans(ctx context.Context, loc *time.Location, now time.Time) ([]prompts.SnapshotPlan, int) {
	main := s.settings(ctx).Main
	if main == "" {
		return nil, 0
	}
	items, plans, err := s.feed(ctx, main, now.Add(-7*24*time.Hour))
	if err != nil {
		return nil, 0
	}
	var out []prompts.SnapshotPlan
	seen := map[string]bool{}
	for i := len(items) - 1; i >= 0; i-- { // newest first
		it := items[i]
		p := plans[it.Ref]
		if it.Kind != feedPlan || seen[it.Ref] || p == nil || p.State != planOpen {
			continue
		}
		seen[it.Ref] = true
		out = append(out, planSnapshotRow(p, loc))
	}
	total := len(out)
	if len(out) > 5 {
		out = out[:5]
	}
	return out, total
}

// ultracodeState preserves unknown separately from a switch explicitly read back as off.
func ultracodeState(v *bool) string {
	if v == nil {
		return ""
	}
	if *v {
		return "on"
	}
	return "off"
}

// Keep every supervisor for privacy checks even when only three titles are shown.
func planSnapshotRow(p *TaskPlan, loc *time.Location) prompts.SnapshotPlan {
	sp := prompts.SnapshotPlan{ID: p.ID, At: p.CreatedAt.In(loc), Tasks: len(p.Tasks)}
	for _, t := range p.Tasks {
		if t.Supervisor != "" {
			sp.Supervisors = append(sp.Supervisors, t.Supervisor)
		}
		if len(sp.Titles) < 3 {
			title := clip(oneLine(t.Title), 30)
			if t.AgyMode != nil && *t.AgyMode != "" {
				title += " [agy:" + *t.AgyMode + "]"
			}
			sp.Titles = append(sp.Titles, title)
		}
	}
	return sp
}

// snapshotQuotaWait: how long a snapshot read waits for the usage accounts (snapshotUsage), well within snapshotWait.
const snapshotQuotaWait = time.Second

// snapshotUsage is the merged usage accounts for a snapshot read. The manager answers from its cache while that is
// fresh, but a refresh asks every online computer and does not stop when ctx does (devices/usagewindows.go), so the
// read waits at most snapshotQuotaWait (or until ctx is done) and then keeps the accounts the last snapshot had: a
// slow computer never holds the other sections up, and the refresh it started is there for the next read.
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
