package assistant

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/actionbatchhost"
	"github.com/nwverse/persona/server/internal/assistant/agentprefs"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/spaceorder/spaceorderadapt"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What comes from the nodes is the manager's (docs/server/machines.md "Who handles computer events"). The hub did all of this until the
// manager connected the computers itself; it moved here as it was (fleet_*.go):
//
//   - the interactions (approval / question / plan / screen / Codex cards): made from the nodes' interaction.create
//     and what their sessions show, kept, waited for, answered, expired (fleet_ix*.go);
//   - each Agent's state as the apps get it — the unified state, "Needs you", "Unread" / "Seen", the work and todos it shows —
//     and the session lists (this file, fleet_sessions.go, fleet_seen.go);
//   - the pushes and the Live Activity's content: when a finished turn is worth a push, a card's push, what the
//     activity shows (fleet_push.go, internal/assistant/fleetlive);
//   - the nodes' MCP tools and assistant.lark (fleet_tools.go).
//
// The hub is told what the apps need (assistantwire fleet.*: the lists, the pending interactions, the fleet, the
// pushes to deliver) and keeps the last of them while the manager is away; it relays the apps' answers here
// (fleetRoutes) and delivers the pushes (APNs, the relay, its apps' notify events).

// interactionAdmission serializes first-create history checks and registration
// for one interaction ID without keeping fleet.mu held across database reads.
// refs includes both the holder and waiters, so an idle gate can be removed.
type interactionAdmission struct {
	mu   sync.Mutex
	refs int
}

// fleetBook is what the manager keeps of it.
type fleetBook struct {
	batchDelivery actionbatchhost.Deliveries
	mu            sync.Mutex
	// cardOwnershipGen monotonic card supervisor/route-ownership changes (transfer, reviewer replacement); migrations
	// resolve ownership off-lock and re-read it in the commit section to abort a destination that moved meanwhile.
	cardOwnershipGen atomic.Uint64
	interactions     map[string]*pending
	admissions       map[string]*interactionAdmission
	cardBurst        *cardburst.Tracker
	seen             map[[2]string]time.Time            // (machine, session) -> when the user last looked at it
	seenLoaded       bool                               // seen holds the table's times (loadSeen succeeded once)
	engagement       map[[2]string]db.SessionEngagement // (machine, session) -> user opens & messages (#18806)
	engagementLoaded bool                               // engagement holds the table's rows (loadEngagement succeeded once)
	stateMarks       fleetstate.Book                    // the published state and when each session entered it
	upstream         map[[2]string]upstreamStreak       // (machine, session) -> consecutive no-work upstream 5xx turns (fleet_upstream.go)
	notified         map[string]time.Time               // assistant conversation -> when it last pushed with notify_user
	// reportSent: assistant conversation -> when a scheduled run or a task notice was sent into it (noteReportTurn):
	// the turn it starts is pushed however short it is.
	reportSent map[string]time.Time
	// cardTell serializes telling the hub a card with checking it is still held (fleet_ix.go tellCard).
	cardTell sync.Mutex
	// A card can be withdrawn while it is being told. Reconnect takes both locks to order its
	// complete inventory with new cards and withdrawals on the same connection.
	cardEnd        sync.Mutex
	codexAnnounced map[string]time.Time // Codex card id -> when it was announced (fleet_ix_codex.go)
	codexEnded     map[string]time.Time // Codex card id -> when the node stopped listing it (fleet_ix_codex.go)
	// An exact occurrence can still be in an in-flight node inventory after its receipt.
	codexAnswered map[string]time.Time
	// screenAnswered: screen card id -> when it was answered (fleet_ix_screen.go screenJustAnsweredLocked)
	screenAnswered map[string]answeredScreen
	// screenDetached: screen card id -> the card its node's connection ended while it was open (fleet_ix_screen.go
	// screenBackLocked): read again off the same dialog once the node is back, it is that card, not a new question.
	screenDetached map[string]screenGone
	// screenHandedBack: screen card id -> the card handed back to the computer (fleet_ix_screen.go screenHandedBackLocked):
	// the same dialog still on screen gets no new card until the agent moves on (#4867).
	screenHandedBack map[string]screenGone
	// handoffBy: hand-off card id -> the approval that claimed it, with the device the hub vouched for (secret_handoff.go:
	// only such an approval counts).
	handoffBy map[string]handoffClaim
	// handoffPush: hand-off card id -> where the hub said its push went (secret_handoff.go), so an expired hand-off
	// can say whether the user's devices could have been alerted.
	handoffPush map[string]handoffPushOutcome
	// Tests shorten these overrides on their own Service before any session list or card comes, so an upgrade loop or a
	// card's route another test left running never reads what this one writes (#4554).
	upgradeEvery, upgradeFor time.Duration  // override screenUpgradeEvery / screenUpgradeFor (0: those; upgradeScreenCard)
	proposalRetry, judgeWait time.Duration  // override reconcileOwnerProposalClaim's 200 ms between tries and approveStandingInteraction's 5 s (0: those)
	upgrades                 sync.WaitGroup // active screen-upgrade loops; database-backed fixtures wait during teardown
	completionRuns           sync.WaitGroup // delayed turn completions already running when a fixture tears down
	resolvedRuns             sync.WaitGroup // answered cards' hooks still running (interactionResolvedSoon)
	followUps                atomic.Int32   // publish's fleet follow-ups still running: tests wait for none, nothing else reads it
	completionTimers         map[*time.Timer]struct{}
	completionStopped        bool // test teardown only: no new delayed completion after the drain starts
	// hooked: Persona's hooks run in the session (a hook event came since the manager started).
	hooked map[[2]string]bool
	// stopSig: the signature of the reply each session's latest Stop ended its turn with; pushedSig: the one a
	// "finished" push was already sent for, cleared when the next prompt comes (stopDuplicate).
	stopSig, pushedSig map[[2]string]string
	turns              *donealert.Turns // "machine/session" -> the turn in progress, for the finished push
	clients            assistantwire.Clients
	prev               map[string]map[string]turnPrev // each machine's list setSessions saw last, by session id
	// prevConn: the node connection (devices' ConnectedAt) each machine's prev list came on.
	// heldRows: the last listed row of each Agent with a held message, by machine and session. These display-only
	// copies recreate a missing row; the devices' inventory stays authoritative for delivery.
	heldRows map[string]map[string]proto.Session
	prevConn map[string]time.Time

	// sent: what is kept of each machine's last session list told the hub (fleet.sessions or fleet.sessions_patch):
	// digests and, for patches, its session ids in order. sentMu covers decoration through delivery (publishList), so
	// the lists reach the hub in order.
	sentMu  sync.Mutex
	sent    sessionspatch.History
	sidebar sidebar.Publisher
	// archived is what was told of each machine's archived rows (fleet.archived, tellArchived), under sentMu.
	archived map[string]archivedSent
	// views and archViews: the arrays the views of each list and of its archived rows told apart are decided in
	// (fleet_views.go), under sentMu.
	views, archViews fleetcountadapt.Views
	// spaces: the arrays the order of each list's spaces is worked out in (toldList), under sentMu.
	spaces spaceorderadapt.Orders
	// shown: the rows awaiting a reply of the list last told the hub for each machine, decorated (the reminders of
	// agents awaiting a reply read them instead of decorating every list each minute, agents_reply.go).
	shownMu sync.Mutex
	shown   map[string][]proto.Session
	// finishedDue: when the first Just finished row of each machine's list, as last decorated to be told, runs out
	// of its window (#9751), under shownMu. Nothing else tells a list again when only time passes (republishFinished).
	finishedDue map[string]time.Time
	// asks: what each session's last words ask, while they stay the same (fleet_asks.go).
	asks asksMemo
	// folds: what each machine's last complete list folded its children under (fleet_fold.go), for the rows and
	// cards sent without the rest of the list. foldMeta / crossParents / crossChildren track only machines
	// participating in cross-machine subagent hierarchies so unrelated machines stay on the local fast path.
	foldMu        sync.Mutex
	folds         map[string]fleetinventory.Fold
	foldMeta      map[string][]fleetinventory.Entry
	crossParents  map[string]map[string]bool // childMachine -> referenced parentMachines
	crossChildren map[string]map[string]bool // parentMachine -> referencing childMachines

	// subagents: durable child (machine, session) -> parent/task provenance restored on demand by visible
	// target identity from a2a_tasks, legacy dispatches, and task_spawn todo agents (subagent_index.go).
	subagentsMu           sync.RWMutex
	subagentsLegacyLoaded bool
	subagents             map[[2]string]subagentLink
	subagentsChecked      map[string]map[string]struct{} // machine -> checked sessionIDs
	subagentsByTask       map[string][2]string
	// prefs: the Agents display settings with the hub's pins and deleted-session notes, made on first use
	// (agents_display.go).
	prefs atomic.Pointer[agentprefs.Component]

	// rep is the last snapshot's parts the session lists show (fleetKeepSnapshot).
	rep fleetReport

	mutesMu sync.Mutex
	mutes   *Pins
	// mutes are the hub's, as fleet.mutes handed them over last (nil: not yet).

	askMu sync.Mutex
	asked map[string]*askedOne // the assistant's own questions and cards on the phone (by interaction id)
	// preparedEnded: when each prepared approval's card last left the pending map (under mu). A snapshot taken before
	// the owner answered can still list the card; within askAgainAfter it must not put the answered card back
	// (reconcilePhoneAsks, #21671).
	preparedEnded map[string]time.Time

	// reanswered: "Change answer" deliveries reserved or sent, by interaction and answers (fleet_delegate.go): each goes once.
	reanswered reanswerReservations

	undelivered heldActs // answers the manager's own Action did not take yet

	live liveState // the Live Activity's content as last told, the counts view's and the trays' (fleetlive_wire.go)

	started  sync.Once
	loops    sync.WaitGroup // expireLoop and the live loop (fleetStart)
	restored sync.Once      // the first reconnect and the first arriving card both wait for prior-process cleanup

	q         fleetQueue // what the nodes' events start for the assistant, in order (fleet_follow.go)
	followMu  sync.Mutex
	follows   map[[2]string]bool // the conversations the channels follow (fleet_follow.go)
	unsettled map[[2]string]bool // follows the devices did not take (fleet_follow.go): the next follow asks them again
	mcpOps    mcpdedup.Deduper
	telemetry *tooltelemetry.Component
}

// fleetReport is what the session lists are decorated with from the assistant's snapshot.
type fleetReport struct {
	mu           sync.RWMutex
	got          bool
	seedComplete bool
	seq          uint64                 // highest sequenced Snapshot.Seq applied (0: none yet)
	sessions     map[string]SessionView // by session id
	work         map[[2]string]proto.WorkState
	workOn       bool
	links        map[[2]string]TodoLink
	completed    map[[2]string]TodoLink
	originWork   map[string]proto.WorkState // origin conversation -> its todo-only work counts
	quiet        map[[2]string]bool
	marks        map[[2]string][]string  // conversation → the channels its messages came from, newest first
	turns        map[[2]string]time.Time // conversation → when a channel's turn in it was answered (zero: followed now)
	inbox        map[string]bool         // the inbox agents' conversations
	tasks        []TaskView              // the scheduled tasks (nil: not read yet)
	profile      *Profile                // its settings as the hub's features need them (nil: not read yet)
}

// fleetStore is what of the store the fleet keeps (db.DB); a store without it keeps nothing.
type fleetStore interface {
	InsertInteraction(ctx context.Context, ix proto.Interaction) error
	FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) error
	FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (matched, currentTerminal bool, err error)
	InteractionOutcome(ctx context.Context, id string) (status string, res *proto.Resolution, err error)
	Interactions(ctx context.Context, machine, session string, limit int) ([]db.InteractionRecord, error)
	AllowAlways(ctx context.Context, session, tool string, keys []string) error
	AlwaysAllowed(ctx context.Context, session string, keys []string) (bool, error)
	MarkSeen(ctx context.Context, machine, session string, at time.Time) error
	SeenTimes(ctx context.Context) (map[[2]string]time.Time, error)
}

func (s *Service) fleetStore() fleetStore {
	st, ok := s.store().(fleetStore)
	if !ok {
		return nil
	}
	return guardedStore{st}
}

// guardedStore is a store whose fleet methods may not be there after all (a test's store that embeds the interface
// and keeps only some tables): one that is not answers an error, as a database that failed.
type guardedStore struct{ st fleetStore }

var errNoTable = errors.New("the store does not keep this")

func guard(err *error) {
	if recover() != nil {
		*err = errNoTable
	}
}

func (g guardedStore) InsertInteraction(ctx context.Context, ix proto.Interaction) (err error) {
	defer guard(&err)
	return g.st.InsertInteraction(ctx, ix)
}

// interactionDeadlineUpdater is the durable counterpart of publishing an extended prepared-approval deadline.
// A store that keeps interaction history but cannot update it must not leave the database advertising a stale expiry.
type interactionDeadlineUpdater interface {
	UpdateInteractionDeadline(ctx context.Context, id string, created, expires time.Time) error
}

func (g guardedStore) UpdateInteractionDeadline(ctx context.Context, id string, created, expires time.Time) (err error) {
	defer guard(&err)
	st, ok := g.st.(interactionDeadlineUpdater)
	if !ok {
		return errNoTable
	}
	return st.UpdateInteractionDeadline(ctx, id, created, expires)
}

func (s *Service) updateInteractionDeadline(ctx context.Context, id string, created, expires time.Time) error {
	st := s.fleetStore()
	if st == nil {
		return nil // no interaction table: the in-memory card is the only card
	}
	return st.(interactionDeadlineUpdater).UpdateInteractionDeadline(ctx, id, created, expires)
}

// resolvedInteractionInserter is the atomic history write and final outcome update used by reversible-setting
// auto-approval. A store without both fails closed: the setting is not changed without its queryable decision record.
type resolvedInteractionInserter interface {
	InsertResolvedInteraction(ctx context.Context, ix proto.Interaction, res *proto.Resolution) error
	MarkResolvedInteractionOutcome(ctx context.Context, id string, created time.Time, outcome string, at time.Time) error
}

func (g guardedStore) InsertResolvedInteraction(ctx context.Context, ix proto.Interaction, res *proto.Resolution) (err error) {
	defer guard(&err)
	st, ok := g.st.(resolvedInteractionInserter)
	if !ok {
		return errNoTable
	}
	return st.InsertResolvedInteraction(ctx, ix, res)
}

func (g guardedStore) MarkResolvedInteractionOutcome(ctx context.Context, id string, created time.Time, outcome string, at time.Time) (err error) {
	defer guard(&err)
	st, ok := g.st.(resolvedInteractionInserter)
	if !ok {
		return errNoTable
	}
	return st.MarkResolvedInteractionOutcome(ctx, id, created, outcome, at)
}

func (g guardedStore) FinishInteraction(ctx context.Context, id, status string, res *proto.Resolution) (err error) {
	defer guard(&err)
	return g.st.FinishInteraction(ctx, id, status, res)
}

func (g guardedStore) FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (matched, currentTerminal bool, err error) {
	defer guard(&err)
	return g.st.FinishInteractionOccurrence(ctx, ix, status, res)
}

func (g guardedStore) InteractionOutcome(ctx context.Context, id string) (status string, res *proto.Resolution, err error) {
	defer guard(&err)
	return g.st.InteractionOutcome(ctx, id)
}

func (g guardedStore) Interactions(ctx context.Context, machine, session string, limit int) (out []db.InteractionRecord, err error) {
	defer guard(&err)
	return g.st.Interactions(ctx, machine, session, limit)
}

// lateAnswerer is a store that records an answer given after a card expired (db.DB); one without it records none.
type lateAnswerer interface {
	LateAnswer(ctx context.Context, id string, answers map[string]string, by, reason string) (bool, error)
}

func (g guardedStore) LateAnswer(ctx context.Context, id string, answers map[string]string, by, reason string) (ok bool, err error) {
	defer guard(&err)
	l, has := g.st.(lateAnswerer)
	if !has {
		return false, errNoTable
	}
	return l.LateAnswer(ctx, id, answers, by, reason)
}

// interactionPager is a store that pages the history by time (db.DB); one without it answers errNoTable.
type interactionPager interface {
	InteractionsPage(ctx context.Context, q db.InteractionQuery) (db.InteractionPage, error)
}

func (g guardedStore) InteractionsPage(ctx context.Context, q db.InteractionQuery) (out db.InteractionPage, err error) {
	defer guard(&err)
	p, ok := g.st.(interactionPager)
	if !ok {
		return out, errNoTable
	}
	return p.InteractionsPage(ctx, q)
}

func (g guardedStore) AllowAlways(ctx context.Context, session, tool string, keys []string) (err error) {
	defer guard(&err)
	return g.st.AllowAlways(ctx, session, tool, keys)
}

func (g guardedStore) AlwaysAllowed(ctx context.Context, session string, keys []string) (ok bool, err error) {
	defer guard(&err)
	return g.st.AlwaysAllowed(ctx, session, keys)
}

func (g guardedStore) MarkSeen(ctx context.Context, machine, session string, at time.Time) (err error) {
	defer guard(&err)
	return g.st.MarkSeen(ctx, machine, session, at)
}

func (g guardedStore) SeenTimes(ctx context.Context) (out map[[2]string]time.Time, err error) {
	defer guard(&err)
	return g.st.SeenTimes(ctx)
}

// sessionEngagementStore is the optional durable backing for session engagement tracking (#18806).
type sessionEngagementStore interface {
	RecordSessionOpened(ctx context.Context, machine, session string, at time.Time, openEMA float64) error
	RecordSessionUserMessage(ctx context.Context, machine, session string, at time.Time) error
	SessionEngagements(ctx context.Context) (map[[2]string]db.SessionEngagement, error)
}

func (g guardedStore) RecordSessionOpened(ctx context.Context, machine, session string, at time.Time, openEMA float64) (err error) {
	defer guard(&err)
	st, ok := g.st.(sessionEngagementStore)
	if !ok {
		return errNoTable
	}
	return st.RecordSessionOpened(ctx, machine, session, at, openEMA)
}

func (g guardedStore) RecordSessionUserMessage(ctx context.Context, machine, session string, at time.Time) (err error) {
	defer guard(&err)
	st, ok := g.st.(sessionEngagementStore)
	if !ok {
		return errNoTable
	}
	return st.RecordSessionUserMessage(ctx, machine, session, at)
}

func (g guardedStore) SessionEngagements(ctx context.Context) (out map[[2]string]db.SessionEngagement, err error) {
	defer guard(&err)
	st, ok := g.st.(sessionEngagementStore)
	if !ok {
		return nil, errNoTable
	}
	return st.SessionEngagements(ctx)
}

// fleetOn: the manager carries the machines (its process has the devices; unit tests without them have no fleet).
func (s *Service) fleetOn() bool { return s.devs != nil }

// fleetStart starts the fleet's loops, once. The seen times are read again on each call until they could be: a
// database that failed while the manager started does not leave every session the user had looked at unread.
// restoreInteractions stays once: expiring the stale rows later would cancel the ones created since.
//
// The loops end with ctx or the service's run, whichever is first (#16215: run on, they read an ended run's closed store
// and told the hub an old fleet), and fleet.loops waits for them. The one-time reads still finish if the run ends.
func (s *Service) fleetStart(ctx context.Context) {
	if !s.fleetOn() {
		return
	}
	once := context.WithoutCancel(ctx)
	s.fleet.started.Do(func() {
		s.restoreInteractions(once)
		loops, stop := context.WithCancel(ctx)
		context.AfterFunc(s.runCtx(), stop)
		s.fleet.loops.Go(func() { s.expireLoop(loops) })
		s.fleet.loops.Go(func() { s.fleetLive().Loop(loops) })
	})
	s.loadSeen(once)
	s.loadEngagement(once)
}

// ---- the states (docs/protocol/agent-states.md) ----

// The state projections live in fleetstate; the root reads them under their old
// names (the same alias pattern as the limitwait block below).
var (
	agentState                 = fleetstate.AgentState
	seenFinishedTurn           = fleetstate.SeenFinishedTurn
	stateWithBackground        = fleetstate.StateWithBackground
	stalledAfterTurn           = fleetstate.StalledAfterTurn
	backgroundWaiting          = fleetstate.BackgroundWaiting
	backgroundStalledShellOnly = fleetstate.BackgroundStalledShellOnly
	backgroundIsWork           = fleetstate.BackgroundIsWork
	awaitsReply                = fleetstate.AwaitsReply
	workState                  = fleetstate.WorkState
	managerWaits               = fleetstate.ManagerWaits
)

// supersededCutoffs maps the to-do book to fleetstate's cutoff rule (read-only,
// never loads the book). The cutoff is the close/release time; waits after it are
// fresh activity and stay visible.
func (s *Service) supersededCutoffs(opts ...inventoryOption) map[[2]string]time.Time {
	for _, opt := range opts {
		if opt.round != nil {
			return opt.round.cutoffs
		}
	}
	s.todos.mu.RLock()
	tasks := make([]fleetstate.OwnedTask, 0, len(s.todos.todos))
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		agents := make([]fleetstate.OwnedAgent, 0, len(t.Agents))
		for _, a := range t.Agents {
			agents = append(agents, fleetstate.NewOwnedAgentAt(a.MachineID, a.SessionID, a.ReleasedAt, a.DismissedAt))
		}
		tasks = append(tasks, fleetstate.NewOwnedTaskAt(t.closedForGood(), t.DoneAt, agents))
	}
	s.todos.mu.RUnlock()
	return fleetstate.SupersededCutoffs(tasks)
}

func (s *Service) supervisedWorkerLauncherFailure(ctx context.Context, sess proto.Session) bool {
	if !launcherTurnFailed(sess) {
		return false
	}
	t, ok := s.taskOf(ctx, sess.MachineID, sess.SessionID)
	return ok && t.Supervision != nil
}

// A pending card can outlive its turn. The node's reply is inspected before the
// primary needs-you state masks its turn error; a blocked tool may still carry
// earlier text. The projection lives in fleetstate; the quiet-mark and scheduled
// quiet verdicts are root knowledge.
func (s *Service) pendingUnseenResult(sess *proto.Session, quiet map[string]quietMark) bool {
	mark, ok := quiet[sess.SessionID]
	return fleetstate.PendingUnseenResult(sess, ok && mark.holds(*sess), s.schedule().QuietRunHolds(*sess))
}

// turnError's classification moved to fleetstate with the other turn projection
// helpers (#needs-you-superseded); the root reads it under its old name.
var turnError = fleetstate.TurnError

var (
	launcherTurnFailed      = models.LauncherTurnFailed
	latestTurnError         = models.LatestTurnError
	turnErrorCode           = models.TurnErrorCode
	sessionTurnErrorCode    = models.SessionTurnErrorCode
	signedOut               = models.SignedOut
	userTurnError           = models.UserTurnError
	runtimeStepDesync       = models.RuntimeStepDesync
	upstreamInvalidArgument = models.UpstreamInvalidArgument
	turnErrorTransient      = models.TurnErrorTransient
	transientRateLimited    = models.TransientRateLimited
)

// The usage-limit waits moved into limitwait whole (#31033); the root reads them under their old names.
var (
	decorateLimit            = limitwait.DecorateLimit
	usageLimitReset          = limitwait.UsageLimitReset
	usageLimitWaiting        = limitwait.UsageLimitWaiting
	limitTakenUp             = limitwait.LimitTakenUp
	limitLookAgain           = limitwait.LimitLookAgain
	limitContinueAt          = limitwait.LimitContinueAt
	providerRecoveryEligible = limitwait.ProviderRecoveryEligible
	providerRecoveryAt       = limitwait.ProviderRecoveryAt
)

const (
	limitContinueAfter  = limitwait.LimitContinueAfter
	limitContinueSpread = limitwait.LimitContinueSpread
	limitResumeGrace    = limitwait.LimitResumeGrace
	maxLimitContinues   = limitwait.MaxLimitContinues
)

// fillStateMarks keeps the mark update and hook cleanup under the fleet lock.
func (s *Service) fillStateMarks(machine string, list []proto.Session, now time.Time, mode fleetstate.FillMode) {
	f := &s.fleet
	f.mu.Lock()
	counts := f.stateMarks.Fill(machine, list, now, mode, func(key [2]string) { delete(f.hooked, key) })
	logBatch := s.logf != nil && f.stateMarks.AllowLog(machine, now, counts)
	f.mu.Unlock()
	if logBatch {
		counts.Log(machine, len(list), s.logf)
	}
}

func backgroundRunning(sess proto.Session) bool { return todoruntime.BackgroundRunning(sess) }
