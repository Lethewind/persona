package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	titlebook "github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome" // the package's tests declare an outcome
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// list, read, rename, archive, start one and message another. Archiving only hides a conversation (the app's "Archived"
const (
	relayKey        = "assistant.relay"
	relayMaxHops    = autonomy.DefaultRelayMaxHops
	relayPairMax    = 20               // messages from one conversation to another …
	relayFromMax    = 30               // … and from one conversation to any (a cost cap: past it they queue, #10400) …
	relayWindow     = 10 * time.Minute // … in this long
	relayHopMemory  = time.Hour        // a hop count older than this no longer counts (the user has moved on)
	relayNewMax     = 3                // conversations one conversation opens in relayWindow …
	relayNewMainMax = 10               // … and the main conversation, the owner's dispatch center
	// Loops are counted as round trips (#10400): two conversations that turn back to each other more than
	relayRoundsMax   = 6
	relayRoundWindow = time.Hour
	relayQueueMax    = 5     // messages from one conversation to another waiting for the rate; past it a send is refused
	relayNewKey      = "new" // the (from, relayNewKey) pair counts conversation_new
)

// archive is the owner of the archived conversations (conversation/archive). The root gives it its providers.
func (s *Service) archive() *archive.Archive {
	if a := s.archived.Load(); a != nil {
		return a
	}
	h := archiveHost{s}
	s.archived.CompareAndSwap(nil, archive.New(s, h, h, h, h))
	return s.archived.Load()
}

// archiveHost is the archive's settings, conversations, directions and spaces, each method one provider's.
type archiveHost struct{ s *Service }

func (h archiveHost) Main(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h archiveHost) Commit(ctx context.Context, id string, f *archive.Filing) error {
	seat := archiveSeat{id: id}
	_, err := h.s.updateProfile(ctx, func(v *Settings, _ settings.ProfileEdit) error { seat.v = v; return nil }, profileEditOptions{
		leaders: func(leaders *[]string, w settings.ProfileEdit) error {
			seat.leaders = leaders
			return f.Change(ctx, seat, w)
		},
		sideRowOnly: func(Settings) bool { return !f.ProfileChanged() },
		save: func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
			return f.Save(ctx, w, profile)
		}})
	return err
}

func (h archiveHost) Changed(ctx context.Context) { h.s.settingsChanged(ctx) }
func (h archiveHost) Publish(ctx context.Context) { h.s.publish(ctx) }

func (h archiveHost) Available(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h archiveHost) CheckDeleted(ctx context.Context, w archive.Write, machine, id string) error {
	return convpins.CheckDeleted(ctx, w, machine, id, h.s.sameMachine)
}

func (h archiveHost) MarkSeen(ctx context.Context, machine, id string) {
	recordSessionSeenAt(h.s, ctx, machine, id, time.Time{})
}

func (h archiveHost) ClearCache(ctx context.Context, machine, id string) {
	_ = h.s.call(ctx, machine, "assistant.cache_clear", map[string]any{"session_id": id}, nil)
}

func (h archiveHost) HandOver(ctx context.Context, id string) { h.s.handOverArchivedSide(ctx, id) }

func (h archiveHost) Direction(ctx context.Context, id string) (outside, known bool) {
	d, _, known := h.s.directions().Snapshot(ctx, id)
	return d.Outside != nil, known
}

func (h archiveHost) Unavailable() error                    { return errDirectionUnavailable }
func (h archiveHost) Finish(ctx context.Context, id string) { h.s.finishEndedDirection(ctx, id) }

func (h archiveHost) EndSpaceConversation(ctx context.Context, id string) error {
	return h.s.supervisors(ctx).EndSpaceConversation(ctx, id, "archived")
}

func (h archiveHost) CatalogChanged() { h.s.invalidateSpaceCatalog() }

// archiveSeat is conversation id's place in v and in its leaders, which updateProfile hands out for the change.
type archiveSeat struct {
	id      string
	v       *Settings
	leaders *[]string
}

func (p archiveSeat) IsMain() bool         { return p.v.Main == p.id }
func (p archiveSeat) IsBackground() bool   { return p.v.BackgroundSupervisor == p.id }
func (p archiveSeat) LeadsDirection() bool { return slices.Contains(*p.leaders, p.id) }
func (p archiveSeat) StepDown()            { convpins.End(p.leaders, p.id) }
func (p archiveSeat) Unpin() bool          { return convpins.DropPin(&p.v.PinnedConversations, p.id) }

var sessionIDRe = lazyre.New(`^[A-Za-z0-9._-]{1,128}$`)
var legacySuperviseEntryIDRe = lazyre.New(`(?m)^\d+\.\s+任务「[^\n]*?」（(todo_[A-Za-z0-9]+)(，链接 [^\n]+)?）：`) // i18n-ignore: pre-signals rendered entry header, not display copy
func validSessionID(id string) bool                                                                      { return sessionIDRe.MatchString(id) }

// --- messages between conversations ---
type relayMessage = db.RelayMessage[relayRequest, chatReply]
type relayMsg relayMessage

type relayHop struct {
	Hop int       `json:"hop"`
	At  time.Time `json:"at"`
	// LastDeliveryID is the client message id of the delivered A2A event that wrote this hop, when there is one.
	LastDeliveryID string `json:"last_delivery_id,omitempty"`
	// From: the conversation whose request this one works on and has not answered yet (#7391); "" when its work is the
	From string `json:"from,omitempty"`
}

// relayState is what is saved: the queued messages and how far each conversation's current work is from the user.
type relayState struct {
	// DeploymentFailures is admitted atomically with the wake relay; fingerprints expire after 24 hours.
	DeploymentFailures map[string]time.Time  `json:"deployment_failures,omitempty"`
	CardWakes          map[string]cardWake   `json:"card_wakes,omitempty"`
	Queue              map[string][]relayMsg `json:"queue,omitempty"` // by receiver
	Hops               map[string]relayHop   `json:"hops,omitempty"`  // by conversation: the hop of the message it is working on
	// SupervisePending: gathered supervision signals not yet delivered or admitted to Queue. It closes the restart
	SupervisePending map[string]superviseSignal `json:"supervise_pending,omitempty"`
	// LegacyBackground: legacyBackgroundKey(conversation, todo) whose pre-#5732 supervision notice really reached that
	LegacyBackground map[string]bool `json:"legacy_background,omitempty"`
	// Spawned: the conversations conversation_new opened, by id, until they report back or their parent is told
	Spawned map[string]spawnedConv `json:"spawned,omitempty"`
	// Spoke: when the owner last sent each conversation a message, kept for ownerPresentFor (relay_drain.go).
	Spoke map[string]time.Time `json:"spoke,omitempty"`
	// Later: by receiver, what conversation_send with wake: false kept for it, to go in with its next delivered message
	Later map[string][]relayMsg `json:"later,omitempty"`
	// LaterSends freezes quiet-message context for retries under one delivery ID: an assistant.send once_id or a scoped
	LaterSends map[string]relayLaterSend `json:"later_sends,omitempty"`
	// Handed: by direction's lead conversation, when a hand-over of the owner's quoted words last went into it
	Handed map[string]time.Time `json:"handed,omitempty"`
	// Fanout: by sender and target, when sender last woke target by conversation_send within keptwatch.Window
	Fanout map[string]map[string]time.Time `json:"fanout,omitempty"`
	// KeptNotes: kept messages whose senders are still to be told (keptwatch, #22428); an older version drops them.
	KeptNotes []keptwatch.Note `json:"kept_notes,omitempty"`
	// SetupNotified: by conversation, the setup failures its owner was told of once, and the senders told of each.
	SetupNotified map[string][]string `json:"setup_notified,omitempty"`
	// ConsumedConclusions durably remembers consumed routine_done OnceIDs when schedule marker persistence fails.
	ConsumedConclusions map[string]time.Time `json:"consumed_conclusions,omitempty"`
}
type relayBook struct {
	timingOverride     atomic.Pointer[relayTimings]
	daemonAlerts       daemonalert.Book // local daemon alert rate/cooldown state; not persisted (queue state is)
	holdCallbacks      supervisequeue.HoldCallbacks
	cardWakeActions    cardLocks // serialized transcript reconciliation, by conversation
	mu                 sync.Mutex
	loaded             bool
	rows               relayrows.Book // per-conversation storage of st, when in use
	st                 relayState
	rev                int64
	persisted          relayState
	inflight           sync.WaitGroup
	inflightCount      atomic.Int64
	retry              relayrows.Retry                 // a failed best-effort save, cleared by a save or reload
	sent               map[[2]string][]time.Time       // (from, to) -> when; in memory: a restart only resets the rate
	a2aSent            map[[2]string][]time.Time       // peer A2A (from, to) -> when; feeds round-trip cutoff without consuming conversation_send's rate cap
	sending            relay.Occupancy                 // whose queue's head is being sent
	tries              relay.Attempts[relayMsg]        // what the tries of the queued messages came to
	holds              supervisequeue.HoldTimers       // by conversation: drains its queue again when the hold for the owner ends
	deliveredSupervise supervisequeue.DeliveredTracker // guards retirement forwarding against concurrent delivery
	// ownerTurns: the conversations whose round the owner is on, in memory only (#6394). While one is set, every
	ownerTurns map[string]ownerTurn
	// ownerNoticeAnnounced: stable "<session>/<relayMsgID>" keys of verified owner-quote messages already surfaced
	ownerNoticeAnnounced map[string]struct{}
	// replacing: concrete retirement/migration reference count for a background rung: holds it against
	// selection/pruning AND is evidence the backstop sweep may migrate.
	replacing map[string]int
	// drainHolds are TRANSIENT reservations (terminal fallback / announcement) that block selection/prune but are NOT
	// concrete retirement evidence for reconcileStaleBackgroundRungs; replacing stays the retirement marker.
	drainHolds map[string]int
	// woke: by conversation, when a scheduled run last started it a new chain (scheduledWake), in memory like sent.
	woke map[string]time.Time
	// quoted: by target and quoted owner message, when a send carrying it went without counting (#10400): only the
	quoted     map[string]time.Time
	roundsFrom map[string]time.Time
	// external consumes verified local terminal turns; guarded by mu and not persisted.
	external a2ahop.Ledger
	// laterTrack holds bounded in-memory tracking for active owner carries, degraded read-outage sends, and recently
	laterTrack keptwatch.CarryTrack
	now        func() time.Time
	setup      supervisequeue.SetupTracker
	offline    supervisequeue.OfflineTracker
	refusals   safetyrefusal.Gate
	patrol     atomic.Pointer[reconcile.ConversationPatrol]
}

// ownerTurn is one conversation's owner-turn gate (#6394).
type ownerTurn struct {
	clientMsgID       string    // latest owner input, when identified by the sending device
	at                time.Time // when the owner last spoke during it; a later message refreshes the safety limits
	working           bool      // a session list showed the round working
	workingSinceInput bool      // a list showed work since the owner's latest input
	agyStatusUnknown  bool      // the companion can serialize a non-steering send when its status is uncertain
}

func (s *Service) relayLocked(ctx context.Context) bool {
	b := &s.relays
	if b.loaded {
		return true
	}
	b.retry.Clear() // a pending save must not cross a reload after an uncertain commit
	rs := relayState{}
	var rev int64
	if st := s.store(); st != nil {
		var err error
		rev, err = b.rows.Load(ctx, st, relayKey, &rs)
		if err != nil {
			s.logf("load conversation relay: %v", err)
			return false
		}
	}
	normalizeRelayStateMaps(&rs)
	// Older missing-PR events shared the generic report slot. Restore them under their source slot so a new
	pending := make(map[string]superviseSignal, len(rs.SupervisePending))
	for id, g := range rs.SupervisePending {
		if g.Kind == sigReport && (g.DeliveryAssociationPR != "" || strings.HasPrefix(g.Key, "missing-delivery-pr:")) {
			id = g.id()
		}
		if previous, found := pending[id]; !found || g.At.After(previous.At) {
			pending[id] = g
		}
	}
	rs.SupervisePending = pending
	for to, q := range rs.Queue {
		for i := range q {
			if q[i].Continuation && q[i].OnceID == "" {
				// Keep the ID an older manager may already have sent. New
				q[i].OnceID = legacyRelayMsgID(to, q[i])
			}
			s.autonomyEngine().RestoreRelayMark(to, relayMsgID(to, q[i]), q[i].Text, q[i].source(), q[i].DeliveryQueued, q[i].TriedAt, q[i].DoubtedAt) // a restart's taint (autonomy/taint)
			s.autonomyEngine().SetSessionContentTaint("", to, q[i].ContentTaint, time.Now())
		}
		rs.Queue[to] = q
	}
	// Upgrade an old queue in place: structured signals are exact; a pre-signals message still carries its todo ids.
	here := s.settings(ctx)
	for conversation, queue := range rs.Queue {
		for _, msg := range queue {
			if msg.Tool != superviseTool {
				continue
			}
			if signals, structured := decodeDigestSignals(msg.Signals); structured {
				for _, g := range signals {
					// Structured recovery requires explicit per-delivery evidence, not a guess from mutable
					if s.restoredLegacyBackgroundNotice(here, conversation, g) {
						rs.LegacyBackground[legacyBackgroundKey(conversation, g.Todo)] = true
					}
				}
			} else {
				// A pre-signals digest names each assignment in its numbered entry header. IDs in evidence or links
				for _, match := range legacySuperviseEntryIDRe.FindAllStringSubmatch(msg.Text, -1) {
					rs.LegacyBackground[legacyBackgroundKey(conversation, match[1])] = true
				}
			}
		}
	}
	if !s.loadRelayLaterLocked(ctx, &rs, &rev) {
		return false
	}
	persisted := cloneRelayState(rs)
	if s.relayLaterStore() != nil {
		persisted.Later, persisted.LaterSends = nil, nil
	}
	b.rows.SetExcludedHead(s.relayLaterStore() != nil, "later", "later_sends")
	b.st, b.rev, b.persisted, b.loaded = rs, rev, persisted, true
	if len(rs.Fanout) > 0 {
		s.sendFanout.Merge(rs.Fanout, time.Now())
	}
	// Reloading after an uncertain answer commit or handover restore must never overwrite maps already populated.
	writerlease.EnsureMap(&b.sent)
	writerlease.EnsureMap(&b.replacing)
	if b.holds == nil {
		b.holds = supervisequeue.HoldTimers{}
	}
	writerlease.EnsureMap(&b.drainHolds)
	writerlease.EnsureMap(&b.woke)
	writerlease.EnsureMap(&b.quoted)
	writerlease.EnsureMap(&b.roundsFrom)
	writerlease.EnsureMap(&b.ownerTurns)
	return true
}

const (
	relayWriteTimeout = 5 * time.Second
	relayWriteBackoff = relay.ResaveAfter
)

// saveRelayLocked writes the relay queue now, under relayWriteTimeout. The write does not end with the manager's run
func (s *Service) saveRelayLocked() error {
	return s.writeRelayLocked(context.WithoutCancel(s.runCtx()))
}

// saveRelayBestEffortLocked schedules retries for recoverable errors and reports the first write to the caller.
func (s *Service) saveRelayBestEffortLocked() (err error) {
	bound := s.boundWriterLease()
	if err = s.saveRelayLocked(); err != nil {
		s.scheduleRelayRetryLocked(bound, err)
	}
	return err
}
func (s *Service) scheduleRelayRetryLocked(bound *db.ManagerWriterLease, err error) {
	b := &s.relays
	b.retry.Schedule(s.runCtx(), bound, err, relayWriteBackoff, &b.mu, s.boundWriterLease, func() bool { return b.loaded },
		b.startInflight, b.endInflight, s.writeRelayLocked)
}
func (s *Service) writeRelayLocked(ctx context.Context) error {
	// An uncertain answer commit may have added a durable relay while this cache was invalidated.
	if !s.relays.loaded {
		return errors.New("the relay queue is not loaded")
	}
	st := s.store()
	if st == nil {
		return nil
	}
	now := time.Now()
	maps.DeleteFunc(s.relays.st.Hops, func(_ string, hp relayHop) bool { return now.Sub(hp.At) > relayHopMemory })
	maps.DeleteFunc(s.relays.st.Spoke, func(id string, at time.Time) bool {
		return now.Sub(at) >= s.relays.timings().present && len(s.relays.st.Queue[id]) == 0
	})
	maps.DeleteFunc(s.relays.st.Spawned, func(_ string, c spawnedConv) bool { return now.Sub(c.At) > spawnedKeep })
	if s.relayLaterStore() == nil {
		s.pruneRelayLaterLocked(now)
	}
	maps.DeleteFunc(s.relays.st.CardWakes, func(_ string, wake cardWake) bool { return now.Sub(wake.Msg.At) >= cardpolicy.CardWakeKeep })
	s.relays.st.Fanout = s.sendFanout.Snapshot(now)
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	_, err := s.commitRelayLocked(ctx, s.relays.st)
	if err != nil {
		s.logf("save conversation relay: %v", err)
	} else {
		s.relays.retry.Clear()
	}
	return err
}

// hopLocked is the hop a message from → to would be, and whether it is an answer: the first message back to the
func (b *relayBook) hopLocked(from, to string, now time.Time) (int, bool) {
	hp, ok := b.st.Hops[from]
	return a2ahop.NextHop(hp.Hop, hp.At, hp.From, ok, to, now, relayHopMemory)
}

// userSpoke: the user sent a message to the conversation, which works for them again (hop 0); what the system has
func (s *Service) userSpoke(id string, clientMsgID ...string) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return
	}
	b.ownerSpokeLocked(id, time.Now(), clientMsgID...)
	b.holdsLocked(&b.st).RetryNow(id)
	b.tries.Spoken(id)
	delete(b.st.Hops, id)
	delete(b.st.Handed, id)       // the owner is in it again: what they ask for there starts as they ask (relay_lead_hold.go)
	b.roundsFrom[id] = time.Now() // the owner is in it again: its round trips count from here (#10400)
	s.saveRelayRowsLocked(id)
}

// relayRoute is who is on each end of a message, as the settings name them (#10099): the main conversation and the
type relayRoute struct {
	fromMain bool     // from is the main conversation
	leaders  []string // the leader conversations, counted per pair only when the main conversation writes to them
	// quote: the owner's message the hub verified this send carries (conversation/message id), written within
	quote string
	// queue: past the rate the message waits for the window instead of being refused (relayAdmit's due).
	queue bool
}

// relayAdmission is what relayAdmit decided for a message.
type relayAdmission struct {
	hop    int
	answer bool
	due    time.Time // past the rate: when the window has room for it (zero: it may go now)
	free   bool      // it carries the owner's words and counted nothing
	count  int       // the count that put it past the rate, what it counts, and its limit
	what   string
	limit  int
}

// relaySentKeep is how long a sent message is remembered: the rates' window and the round trips'.
func relaySentKeep() time.Duration { return max(relayWindow, relayRoundWindow) }

// relayRouteFor reads the route of a message from self from the settings.
func (s *Service) relayRouteFor(ctx context.Context, self string) relayRoute {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.Main != self {
		return relayRoute{}
	}
	return relayRoute{fromMain: true, leaders: s.supervisors(ctx).ActiveIDs(ctx)}
}

// relayAllowed checks the hop and rate limits for a message from → to and counts it when allowed. It returns the
func (s *Service) relayAllowed(from, to string, now time.Time) (int, bool, error) {
	return s.relayAllowedOn(relayRoute{}, from, to, now)
}

// relayAllowedOn is relayAllowed on a route (#10099). The main conversation is never refused for its hop: its request
func (s *Service) relayAllowedOn(r relayRoute, from, to string, now time.Time) (int, bool, error) {
	a, err := s.relayAdmit(r, from, to, now)
	return a.hop, a.answer, err
}

// relayAdmit checks a message from → to and counts it when it may go (#10400):
func (s *Service) relayAdmit(r relayRoute, from, to string, now time.Time) (relayAdmission, error) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return relayAdmission{}, errors.New("the relay state could not be read")
	}
	a, err := s.relayAdmitLocked(r, from, to, now, false)
	if err == nil && a.answer {
		s.saveRelayRowsLocked(from)
	}
	return a, err
}
func (s *Service) relayAdmitLocked(r relayRoute, from, to string, now time.Time, saveAnswer bool) (relayAdmission, error) {
	b := &s.relays
	supervisequeue.PruneSentWindow(b.sent, now, relaySentKeep())
	if r.quote != "" && to != relayNewKey {
		for k, at := range b.quoted {
			if now.Sub(at) > relayHopMemory {
				delete(b.quoted, k)
			}
		}
		key := to + "|" + r.quote
		if _, used := b.quoted[key]; !used {
			b.quoted[key] = now
			return relayAdmission{hop: 1, free: true}, nil
		}
	}
	hop, answer := b.hopLocked(from, to, now)
	if maxHops := s.settings(context.Background()).relayHopLimit(); hop > maxHops {
		if !r.fromMain {
			return relayAdmission{}, fmt.Errorf("not sent: this would be hop %d from the user's own message (at most %d). Tell the user what you have instead", hop, maxHops)
		}
		hop = maxHops
	}
	if to != relayNewKey {
		if n := b.turnsLocked(from, to, now); n > 2*relayRoundsMax {
			return relayAdmission{}, fmt.Errorf("not sent: this conversation and that one have gone back and forth more than %d times in the last %d minutes (no word from the user in between). Stop the exchange and tell the user where it stands", relayRoundsMax, int(relayRoundWindow.Minutes()))
		}
	}
	pairTs, fromTs := supervisequeue.CollectSentWindow(b.sent, from, to, now, relayWindow, r.fromMain, r.leaders)
	a := relayAdmission{hop: hop, answer: answer}
	if to == relayNewKey {
		limit := relayNewMax
		if r.fromMain {
			limit = relayNewMainMax
		}
		if len(pairTs) >= limit {
			return relayAdmission{}, fmt.Errorf("not sent: %d conversations started from this one in the last %d minutes already (at most %d)", len(pairTs), int(relayWindow.Minutes()), limit)
		}
	} else {
		due, count, limit, what := supervisequeue.RelayRateDue(pairTs, fromTs, relayWindow, relayPairMax, relayFromMax, r.fromMain && slices.Contains(r.leaders, to))
		a.count, a.limit = count, limit
		if !due.IsZero() && due.After(now) {
			if !r.queue {
				return relayAdmission{}, fmt.Errorf("not sent: %d %s in the last %d minutes already (at most %d)", a.count, what, int(relayWindow.Minutes()), a.limit)
			}
			waiting := 0
			for _, m := range b.st.Queue[to] {
				if m.From == from && m.Due.After(now) {
					waiting++
				}
			}
			if waiting >= relayQueueMax {
				return relayAdmission{}, relay.BacklogFull(waiting, relayQueueMax)
			}
			a.due, a.what = due, what
		}
	}
	at := now
	if !a.due.IsZero() {
		at = a.due // its place in the window is when it goes in
	}
	b.sent[[2]string{from, to}] = append(b.sent[[2]string{from, to}], at)
	if answer {
		hp := b.st.Hops[from]
		hp.From = "" // answered: another message back is a new request
		b.st.Hops[from] = hp
		if saveAnswer {
			s.saveRelayBestEffortLocked()
		}
	}
	return a, nil
}
func (b *relayBook) turnsLocked(from, to string, now time.Time) int {
	since := now.Add(-relayRoundWindow)
	for _, id := range []string{from, to} {
		if at, ok := b.roundsFrom[id]; ok && at.After(since) {
			since = at
		}
	}
	return supervisequeue.CountRelayTurns(b.sent[[2]string{from, to}], b.sent[[2]string{to, from}], since, now)
}

// relayRefund gives back the place a message from → to counted at took when it did not go (a conversation_new that
func (s *Service) relayRefund(from, to string, at time.Time) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{from, to}
	if i := slices.Index(b.sent[k], at); i >= 0 {
		b.sent[k] = slices.Delete(b.sent[k], i, i+1)
	}
}

// scheduledWake: a scheduled run (a follow-up or routine) went into conversation id, which starts a new chain, as a
func (s *Service) scheduledWake(id string, now time.Time) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return
	}
	if _, ok := b.st.Hops[id]; !ok {
		return // on the user's own chain already
	}
	if at, ok := b.woke[id]; ok && now.Sub(at) < relayWindow {
		return
	}
	b.woke[id] = now
	delete(b.st.Hops, id)
	s.saveRelayBestEffortLocked()
}

// relayText is the message as the receiver gets it (prompts/assistant/relay.md). w says where and when a carried
func relayText(msg relayMsg, w quoteWords) string {
	return prompts.RenderRelay(prompts.Relay{FromID: msg.From, FromTitle: msg.FromTitle, Tool: msg.Tool, Hop: msg.Hop, MaxHops: cmp.Or(w.maxHops, relayMaxHops), Language: w.lang, Priority: msg.Priority, Text: msg.Text, Quote: relayQuoteOf(msg.Quote, w)})
}

// queueRelay keeps a message for a conversation until it may go in: its turn ended and the owner is not talking in it
func (s *Service) queueRelay(to string, msg relayMsg) int {
	n, _ := s.admitRelay(to, msg, msg.Tool == superviseTool || msg.Tool == "conversation_send")
	if n > 0 {
		s.handovers.Set(msg.Handover, relayfold.HandoverQueued, "", nil)
		go s.releaseHeldAsks(to)
	}
	return n
}
func relayWakeMeta(m relayMsg, inDoubt bool) reconcile.WakeMeta {
	sigs, structured := decodeDigestSignals(m.Signals)
	tracked := structured && slices.ContainsFunc(sigs, func(g superviseSignal) bool { return hasTodoDelivery(g) || g.TaskResultID != "" })
	return reconcile.NewWakeMeta(m.Tool, m.From, m.State, m.WakeReason, structured && len(sigs) > 0, tracked,
		!m.TriedAt.IsZero() || m.Looks > 0 || !m.LookAfter.IsZero(), inDoubt || !m.DoubtedAt.IsZero(), m.DeliveryQueued, m.Withdrawn,
		m.Owner, m.Private, m.Quote != nil, m.Handover != "", m.Answers != "", m.Card != "", m.Continuation, m.TodoDeliveryID != "", m.Chat != nil, !m.Due.IsZero()).OnOwnClock(m.Tool == superviseTool && anyDecision(sigs)) // a decision's escalation times its own QueuedAt
}

// QueueWake durably queues a wake notification for conversation to, coalescing repeated
// untried wakes sharing the same (target, reason) key under CAS protection.
func (s *Service) QueueWake(_ context.Context, to, from, fromTitle, tool, wakeReason, text string, at time.Time, signals ...string) (int, error) {
	msg := relayMsg{From: from, FromTitle: fromTitle, Tool: tool, WakeReason: wakeReason, Text: text, At: at.UTC()}
	if len(signals) > 0 {
		msg.Signals = signals[0]
	}
	return s.queueRelayDurable(to, msg)
}

// RunConversationPatrol executes one level-triggered conversation reconciliation sweep.
func (s *Service) RunConversationPatrol(ctx context.Context, now time.Time) reconcile.PatrolReport {
	if h := s.hello(ctx).Assistant; h.Standby || h.DRQuarantine {
		return reconcile.PatrolReport{}
	}
	p := s.relays.patrol.Load()
	if p == nil {
		p = reconcile.NewConversationPatrol(conversationPatrolSource{s})
		if !s.relays.patrol.CompareAndSwap(nil, p) {
			p = s.relays.patrol.Load()
		}
	}
	return p.Sweep(ctx, now)
}

type conversationPatrolSource struct{ s *Service }

func (p conversationPatrolSource) ListPatrolSnapshots(ctx context.Context) ([]reconcile.ConversationPatrolSnapshot, bool) {
	here, pending, b := p.s.settings(ctx), p.s.pendingInteractions(), &p.s.relays
	b.mu.Lock()
	queues, draining, ownerTurns, doubted := map[string][]relayMsg{}, map[string]bool(nil), map[string]ownerTurn(nil), map[string]time.Time(nil)
	relayOK := p.s.relayLocked(ctx)
	if relayOK {
		for id, q := range b.st.Queue {
			if len(q) > 0 {
				queues[id] = slices.Clone(q)
			}
		}
		draining, ownerTurns, doubted = b.sending.All(), maps.Clone(b.ownerTurns), b.tries.Doubts()
	}
	b.mu.Unlock()
	var snaps []reconcile.ConversationPatrolSnapshot
	seen, complete := map[string]bool{}, relayOK
	for _, machine := range p.s.assistantMachines(ctx, here) {
		rows, err := p.s.sessions(ctx, machine)
		if err != nil {
			complete = false
			continue
		}
		for _, c := range rows {
			if !c.Assistant || c.IsAssistantSubagent() || c.IsDeleted() || c.Archived || seen[c.SessionID] {
				continue
			}
			seen[c.SessionID] = true
			m := cmp.Or(c.MachineID, machine)
			mgr := reconcile.InspectPatrolManagerQueue(queues[c.SessionID],
				func(item relayMsg) reconcile.WakeMeta {
					return relayWakeMeta(item, !doubted[relayMsgID(c.SessionID, item)].IsZero())
				},
				func(item relayMsg) time.Time { return cmp.Or(item.QueuedAt, item.At) })
			hasPending := slices.ContainsFunc(pending, func(ix proto.Interaction) bool {
				return ix.SessionID == c.SessionID && p.s.sameMachine(ix.MachineID, m)
			})
			_, guest, guestErr := p.s.guestOf(ctx, m, c.SessionID)
			_, ownerTurn := ownerTurns[c.SessionID]
			snaps = append(snaps, reconcile.NewConversationPatrolSnapshot(m, c.SessionID, c, hasPending, mgr, relayOK,
				time.Time{}, draining[c.SessionID], false, ownerTurn, c.Origin == OriginInbox || guest || guestErr != nil, false))
		}
	}
	return snaps, complete
}
func (p conversationPatrolSource) DrainConversation(_ context.Context, machine, conv string) bool {
	return p.s.drainConversations(machine, []string{conv})
}
func (p conversationPatrolSource) SendQueuedNow(ctx context.Context, machine, conv string) error {
	return p.s.call(ctx, machine, reconcile.MethodSessionQueueSendNow, map[string]any{"session_id": conv}, nil)
}
func (p conversationPatrolSource) Logf(format string, args ...any) { p.s.logf(format, args...) }

func (s *Service) admitRelay(to string, msg relayMsg, durable bool) (int, error) {
	at := relayReceiver{s: s, to: to, now: time.Now().UTC()}
	return relay.Enqueue(context.Background(), relay.NewReceiver(&s.relays.mu, at),
		&relayStock{relayReceiver: at, from: msg.From, tool: msg.Tool}, relayEntry{at, msg}, durable)
}

// relayEntry is msg on its way into the queue (relay.Entry): a wake for the same reason as one that waits joins it, and
// the signals of a supervision message are no longer pending.
type relayEntry struct {
	relayReceiver
	msg relayMsg
}

func (e relayEntry) Message() relayMsg {
	if e.msg.Tool == superviseTool && e.msg.DoubtedAt.IsZero() {
		e.msg.DoubtedAt, _ = e.s.relays.tries.Doubted(e.ID(e.msg)) // a direct send became doubtful before it was queued
	}
	return e.msg
}

func (e relayEntry) Join(queue []relayMsg, inc relayMsg, sending bool) (int, relayMsg, bool) {
	at, _, ok := reconcile.CoalesceWakeIndex(queue, inc, sending, func(m relayMsg) reconcile.WakeMeta {
		return relayWakeMeta(m, e.s.relays.tries.InDoubt(e.ID(m)))
	})
	if !ok {
		return at, inc, false
	}
	cur := queue[at]
	cur.OnceID = cmp.Or(cur.OnceID, e.ID(cur))
	cur.QueuedAt, cur.Depth, cur.Urgent, cur.DecisionAt, cur.At = reconcile.CoalescedTiming(cur.QueuedAt, inc.QueuedAt, cur.At, inc.At, cur.DecisionAt, inc.DecisionAt, e.now, cur.Depth, inc.Depth, cur.Urgent, inc.Urgent)
	if oldSigs, okOld := decodeDigestSignals(cur.Signals); okOld && cur.Tool == superviseTool && inc.Tool == superviseTool {
		if newSigs, okNew := decodeDigestSignals(inc.Signals); okNew {
			merged, _ := supervisequeue.CompactSignals(append(slices.Clone(oldSigs), newSigs...), superviseSignalMeta, mergeTwoSignals)
			cur.Signals = encodeDigestSignals(merged)
		}
	}
	cur.Text, cur.FromTitle, cur.Title, cur.WakeReason = cmp.Or(inc.Text, cur.Text), cmp.Or(inc.FromTitle, cur.FromTitle), cmp.Or(inc.Title, cur.Title), cmp.Or(cur.WakeReason, inc.WakeReason)
	cur.CoalescedCount += 1 + inc.CoalescedCount
	return at, cur, true
}

func (e relayEntry) Apart(queue []relayMsg, inc relayMsg) relayMsg {
	if id := e.ID(inc); inc.OnceID == "" && slices.ContainsFunc(queue, func(m relayMsg) bool { return e.ID(m) == id }) {
		inc.OnceID = fmt.Sprintf("%s-%d-%d", id, e.now.UnixNano(), len(queue))
	}
	return inc
}

func (e relayEntry) Admitted(st *relayState, msg relayMsg) {
	if signals, structured := decodeDigestSignals(msg.Signals); msg.Tool == superviseTool && structured {
		ackSupervisePendingLocked(st.SupervisePending, signals)
	}
}

// queueRelayDurable is the supervision delivery boundary. Unlike best-effort conversation relays, a supervision
func (s *Service) queueRelayDurable(to string, msg relayMsg) (int, error) {
	if !supervisionRelayAllowed(s.supervisionMode(context.Background()), msg) {
		return 0, errSupervisionSuppressed // nothing the mode drops waits in a queue (supervise_switch.go)
	}
	n, err := s.admitRelay(to, msg, true)
	if err != nil {
		return 0, err
	}
	if msg.TodoDeliveryID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), relayWriteTimeout)
		if err := s.noteTodoRelay(ctx, msg, false); err != nil {
			s.logf("to-do Outbox: could not record relay admission: %v", err)
		}
		cancel()
	}
	go s.releaseHeldAsks(to)
	return n, nil
}

func (s *Service) queuedRelays() (map[string][]string, bool) {
	return s.queuedRelaysWith(context.Background())
}
func (s *Service) queuedRelaysWith(ctx context.Context) (map[string][]string, bool) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return nil, false
	}
	if len(b.st.Queue) == 0 && len(b.st.Later) == 0 {
		return nil, true
	}
	out := map[string][]string{}
	for id, q := range b.st.Later { // kept without waking it (relay_later.go): they go in with its next message
		for _, msg := range q {
			if msg.Internal || msg.Tool == superviseTool {
				continue
			}
			if msg.DeferredWake {
				out[id] = append(out[id], "来自「"+msg.FromTitle+"」（稍后唤醒）："+msg.Text) // i18n-ignore: the queue's label, as the others'
				continue
			}
			out[id] = append(out[id], "来自「"+msg.FromTitle+"」（不唤醒）："+msg.Text) // i18n-ignore: the queue's label, as the others'
		}
	}
	for id, q := range b.st.Queue {
		for _, msg := range q {
			if msg.Internal || msg.Tool == superviseTool {
				continue
			}
			if msg.standalonePermission() || msg.Tool == noticeTool || msg.Tool == askAnswerTool || msg.Tool != chatReplyTool && slices.Contains(relayNoticeSourceTools, msg.Tool) { // a quiet task's notice (quiet.go), a question's answer (ask_todo.go): its title is enough
				out[id] = append(out[id], msg.FromTitle+"的通知")
				continue
			}
			if msg.Tool == chatReplyTool { // a chat's new messages (chat_reply.go): their words stay out of the label
				out[id] = append(out[id], msg.FromTitle+"的新消息") // i18n-ignore: the queue's label, as the task notices'
				continue
			}
			if msg.Tool == extensionEventTool || msg.Tool == assistantwire.DaemonAlertTool { // an extension's event (extension_event.go) or daemon alert: who and what
				out[id] = append(out[id], msg.FromTitle+": "+msg.Title)
				continue
			}
			out[id] = append(out[id], "来自「"+msg.FromTitle+"」："+msg.Text)
		}
	}
	return out, true
}

// relayWaitingFor reports whether a conversation has any relay waiting, including one kept only for the assistant.
func (s *Service) relayWaitingFor(id string) (bool, bool) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false, false
	}
	return len(b.st.Queue[id]) > 0 || len(b.st.Later[id]) > 0, true
}

// holdsSupervisionTurn reports whether delivering msg opens a supervised
func (msg relayMsg) holdsSupervisionTurn() bool {
	return msg.Tool == superviseTool || msg.standalonePermission()
}

var relayNoticeSourceTools = []string{
	prFollowupTool, taskEndTool, relayRefusedTool, relaypriority.RelayAlertTool, keptwatch.Tool, pushDeliveryFailedTool, spawnNoticeTool, chatReplyTool, "compact_audit", "promise_check"}

func (msg relayMsg) source() *proto.MessageSource {
	return supervisequeue.RelayMessageSource(msg.Tool, msg.From, msg.FromTitle, msg.State, approvalResultFrom, msg.ApprovalResultMarker, superviseTool, noticeTool, askAnswerTool, extensionEventTool, externalQuietTool, relayNoticeSourceTools, msg.standalonePermission(), msg.Owner, prompts.ParseInjected(msg.Text) == nil,
		msg.Quote != nil, // only a quote the hub verified for this sender (relay_quote.go) is the owner's words
	)
}

// Both the node listing and the current metadata must identify an ordinary session.
func (s *Service) ordinaryAnswerTarget(ctx context.Context, machine, to string) bool {
	if cfg, known := s.savedSettings(ctx); !known || to == "" || to == cfg.Main || to == cfg.BackgroundSupervisor {
		return false
	}
	row, listed := s.nodeSession(machine, to)
	m, found := s.fleetMachine(machine)
	if s.devs == nil {
		list, _, complete, err := s.sessionsMutedWithCompleteness(ctx, machine)
		row, listed, _ = matchListedSession(list, to)
		listed = listed && complete && err == nil
	}
	c, ok := s.session(ctx, machine, to)
	o, read := s.originOf(ctx, to)
	_, guest, err := s.guestOf(ctx, machine, to)
	return listed && (s.devs == nil || found && !fleetIsAssistant(m, row)) && ok && read && o == nil && err == nil && !guest &&
		supervisequeue.OrdinaryAnswerRows(to, row, c, s.isAssistantRow)
}

// sendRelay chooses the transport on every attempt, including answers queued by older managers.
func (s *Service) sendRelay(ctx context.Context, machine, to string, msg relayMsg) (superviseRoundReply, bool, error) {
	if machine == "" && msg.Tool == superviseTool {
		machine = s.directionMachineNow(ctx, to)
	}
	ctx, unfence := s.writerLease.Bind(ctx) // through the node call: it ends when the lease is no longer surely ours
	defer unfence()
	if err := context.Cause(ctx); errors.Is(err, db.ErrWriterLeaseLost) {
		return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err) // the next manager sends what is still queued
	}
	if !supervisionRelayAllowed(s.supervisionMode(ctx), msg) {
		return superviseRoundReply{}, false, errSupervisionSuppressed // the last look before the send: a timer or a drain that was already running
	}
	if msg.Tool == superviseTool && s.runtimeWithoutSupervisionPolicy(ctx, machine, to) {
		return superviseRoundReply{}, false, s.supervisionRuntimeRefusal(ctx, machine)
	}
	source, onceID := msg.source(), relayMsgID(to, msg)
	text, spilled, err := s.budgetRelayEvent(ctx, machine, to, onceID, msg)
	if err != nil {
		return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err)
	}
	if source != nil && source.Kind == proto.SourceSupervision {
		if turn := s.ownerResultRelayTurn(ctx, to, msg); turn != "" {
			source.ConversationID, source.TaskResultTurnID = to, turn
		}
	}
	cardWakes := s.cardWakesForRelay(to, onceID, msg)
	if block := s.agyRelayBlock(ctx, machine, to, msg); block != "" {
		ctx = context.WithValue(ctx, agyRelayContextKey{}, agyRelayContext{machine: machine, session: to, onceID: onceID, block: block})
	}
	hold := s.shouldHoldSupervisionPushes(ctx, to, msg)
	method := DeviceAssistantSend
	params := map[string]any{"session_id": to, "text": text, "message_source": source}
	if err := s.tasks.replyImages.LoadSignalImagesToParams(ctx, s.store(), params, msg.DecisionImageRefs); err != nil {
		return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err)
	}
	autonomy.PutContentTaint(params, msg.ContentTaint)
	relaypriority.ApplyRelayInterject(params, msg.Interject, msg.Owner, relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), s.a2aOwnerTurnActive(to, time.Now()),
		msg.InterruptAttempted || relaypriority.DigestSignalsInterruptAttempted(msg.Signals))
	if msg.Tool == askAnswerTool && s.ordinaryAnswerTarget(ctx, machine, to) {
		method, params["client_msg_id"] = DeviceSessionSendOnce, onceID
	} else {
		params["resume_only"], params[holdPushesParam], params["once_id"] = true, hold, onceID
		if err := s.models().Relay(ctx, machine, to, s.conversationModelPurpose(ctx, machine, to), msg.holdsSupervisionTurn(), s.supervisionRoleOf(ctx, to).IsLeader() || s.isTaskConversation(ctx, machine, to) || s.startedByTask(to), params, s.resolveLogicalSendModel); err != nil {
			return superviseRoundReply{}, false, err
		}
	}
	// Keep the attempt ID in the transcript even when the runtime has no logical input receipt.
	if spilled || source != nil || msg.TodoDeliveryID != "" || len(cardWakes) > 0 || strings.TrimSpace(text) != "" && relayWords(text) == "" {
		params["text"] = prompts.RelayMessageText(text, source, onceID)
	}
	if msg.standalonePermission() {
		cfg := s.settings(ctx)
		ix, pending := s.fleet.cards.Woken(msg.wake(to), time.Now())
		if !pending || s.canonical(s.directionMachine(ctx, cfg, to)) != s.canonical(machine) || s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
			return superviseRoundReply{}, false, errStandalonePermissionStale
		}
		ctx = context.WithValue(ctx, routedWakeKey{}, routedWake{To: to, Card: msg.Card, At: msg.At, Routed: msg.CardRouted})
	}
	s.availability().AvailInput(machine, to, relayKind(msg), time.Now())
	var res superviseRoundReply
	background := msg.Tool == superviseTool && s.isBackground(ctx, to)
	var receipt *supervisequeue.Receipt
	if background {
		receipt = supervisequeue.Sending(to, msg.TriedAt)
	}
	if msg.holdsSupervisionTurn() && hold {
		// Register only after admission, but before dispatch: a fast MCP call may precede assistant.send's answer.
		res.holdLease, err = s.holdPushesForLease(ctx, to, supervisionHold{
			Machine: machine, RelayID: onceID, Stalled: stallRefsOf(msg), receipt: receipt})
		if err != nil {
			return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err)
		}
	}
	// A supervision message rendered as a round starts from the first turn (supervise_round.go): what the text says
	round := background && !backgroundKeepsContext(s.settings(ctx)) && prompts.IsSuperviseRound(msg.Text)
	if round {
		params[superviseRoundParam] = true
	}
	if msg.Private {
		// Just me covers the original turn, not a later terminal-result turn.
		s.meetingHooks().JustMeSent(machine, to)
	}
	if len(cardWakes) > 0 {
		if err := s.keepCardWakes(ctx, cardWakes); err != nil {
			if msg.holdsSupervisionTurn() && hold {
				_ = s.rollbackSupervisionHold(ctx, to, res.holdLease)
			}
			return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err)
		}
	}
	// A hand-over of the owner's words into a lead holds its writable plans from before the send (relay_lead_hold.go).
	handed := s.holdForHandover(to, msg)
	// Background, scheduled, supervision, and extension-event turns do not originate from a user's device;
	s.clearConversationOriginDevice(to)
	rollbackFollowup := func() {}
	if msg.Tool == pushDeliveryFailedTool {
		rollbackFollowup = s.deliveryFollowupTurnSent(to)
	} else {
		s.clearDeliveryFollowupTurn(to)
	}
	steerIssuedAt := time.Now().UTC()
	if !msg.fromPerson() {
		ctx = safetyrefusal.Automatic(ctx)
	}
	err = s.call(ctx, machine, method, params, &res)
	if background && res.SessionID != "" {
		s.bindSupervisionReceiver(ctx, to, res.holdLease, res.SessionID, false)
		s.registerBackgroundRoundFork(ctx, machine, res.SessionID, to)
	}
	if err != nil {
		if supervisequeue.IsSteerTimeout(err) {
			go missingReplyOf(s).WatchSteerTimeout(s.runCtx(), machine, to, steerIssuedAt)
		}
		if !relayInDoubt(err) {
			rollbackFollowup()
		}
		if msg.holdsSupervisionTurn() && !relayInDoubt(err) { // in doubt, callers defer and confirm against transcript
			_ = s.rollbackSupervisionHold(ctx, to, res.holdLease)
		}
		handed(err)
		return res, round, supervisequeue.RelaySendError(err, method == DeviceSessionSendOnce, !msg.DoubtedAt.IsZero())
	}
	s.relays.setup.Unreachable().Clear(to) // it took a message: cards go to it again (#38697)
	return res, round, nil
}

// relayDeliveryText sends cards, notices, supervision messages and answers as written.
func relayDeliveryText(msg relayMsg, w quoteWords) string {
	if msg.ApprovalResultMarker != "" {
		return msg.ApprovalResultMarker + "\n" + msg.Text
	}
	if msg.CardRetried || msg.standalonePermission() || msg.Tool == noticeTool || msg.Tool == superviseTool || msg.Tool == askAnswerTool || msg.Tool == extensionEventTool || msg.Tool == assistantwire.DaemonAlertTool || slices.Contains(relayNoticeSourceTools, msg.Tool) {
		return msg.Text
	}
	return relayText(msg, w)
}

// relayDelivered notes a message that went into conversation to: the hop it is working on, or the report turn a
func (s *Service) relayDelivered(ctx context.Context, to string, msg relayMsg) {
	s.relayDeliveredWithLater(ctx, to, msg, true)
}

func (s *Service) relayDeliveredWithLater(ctx context.Context, to string, msg relayMsg, settleLater bool) {
	s.settleRelayLaterCarry(ctx, to, keptwatch.CarryKey(to, relayMsgID(to, msg)), settleLater)
	s.handoffDelivered(to, msg) // what it hands over is taken now (handoffstats)
	if msg.Tool == assistantwire.DaemonAlertTool {
		// Reaching the conversation starts the 10-minute same-key cooldown and returns without NoteReportTurn,
		// so the supervisor's answer gets no automatic phone-push marker from this alert.
		s.relays.daemonAlerts.MarkDelivered(to, msg.From, msg.Key, msg.State, s.relays.daemonAlerts.Clock())
		return
	}
	if msg.standalonePermission() {
		if ix, ok := s.fleet.cards.NoteDelivered(msg.wake(to), time.Now()); ok { // a chain card's rung holds it from now
			s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivered", map[string]any{"id": ix.ID, "to": to})
		}
		return
	}
	if msg.Tool == superviseTool {
		s.backgroundRoundDelivered(ctx, to, msg, time.Now())
		s.askRelayDelivered(to, msg)
		if signals, ok := decodeDigestSignals(msg.Signals); ok {
			s.noteStuckWakeReceived(ctx, to, msg, signals)
			s.markTaskResultOutcome(ctx, signals, assistantwire.TaskResultDelivered)
			s.prMergeWakeTold(ctx, signals)
			s.parkedDueDelivered(ctx, signals)
			s.todoReadyTold(ctx, signals)
			s.parentCloseoutTold(ctx, signals)
			s.noteToldSignals(ctx, to, msg, signals)
		}
		if !s.shouldHoldSupervisionPushes(ctx, to, msg) {
			s.fleet.done.NoteReportTurn(to, time.Now())
		}
		return
	}
	if msg.Tool == chatReplyTool {
		s.chatReplyDelivered(to, msg) // others' words: no hop of any chain; the next one about that chat waits its gap
		return
	}
	if msg.Tool != spawnNoticeTool && slices.Contains(relayNoticeSourceTools, msg.Tool) {
		return // Only a spawned conversation's notice participates in its relay chain.
	}
	if msg.Tool == noticeTool || msg.Tool == askAnswerTool {
		s.fleet.done.NoteReportTurn(to, time.Now()) // the answer to a task's notice (or to the owner's late call) is pushed however quick it was (#3438)
		return
	}
	if msg.Tool == extensionEventTool { // not a hop of any chain; the answer to a warning or a critical one is pushed, an info one's goes by the device's setting
		if msg.State != assistantwire.EventSeverityInfo {
			s.fleet.done.NoteReportTurn(to, time.Now())
		}
		return
	}
	s.handoverWentInRoot(to, msg) // the hand-over of the owner's words it is, or answers (relayfold/handover.go)
	s.noteHandedOver(to, msg)     // and a lead it went into waits for the owner before writable work (relay_lead_hold.go)
	now := time.Now().UTC()
	b := &s.relays
	var told []string
	b.mu.Lock()
	if s.relayLocked(ctx) {
		hp := relayHop{Hop: msg.Hop, At: now, From: msg.From} // a request: its first message back is the answer (hopLocked)
		if msg.Answer {
			// The answer to a question of its own: a request it works on is still to be answered.
			hp.From = ""
			if old, ok := b.st.Hops[to]; ok && now.Sub(old.At) <= relayHopMemory {
				hp.From = old.From
			}
		}
		b.st.Hops[to] = hp
		queue := b.st.Queue[to]
		if !settleLater {
			queue = append([]relayMsg{msg}, queue...) // it went in with a tool's result, and is off the queue already
		}
		told, _ = supervisequeue.Took(b.holdsLocked(&b.st), to, relayMsgID(to, msg), queue, b.sentByLocked(to), false)
		s.saveRelayBestEffortLocked()
	}
	b.mu.Unlock()
	s.tellRelayResumed(ctx, to, told)
}

// --- the tools (definitions in prompts/mcp/assistant) ---
func (s *Service) assistantConversation(ctx context.Context, id string) (proto.Session, error) {
	return s.spaceConversation(ctx, id, nil)
}
func (s *Service) spaceConversation(ctx context.Context, id string, in *string) (proto.Session, error) {
	cfg := s.settings(ctx)
	machines := []string{cfg.MachineID}
	if in == nil || *in == "" {
		machines = s.conversationLookupMachines(ctx, cfg, id)
	}
	return s.lookupConversationOnMachines(ctx, machines, id, func(c proto.Session) bool { return in == nil || spaceOf(c) == *in })
}
func (s *Service) conversationLookupMachines(ctx context.Context, cfg Settings, id string) []string {
	machines, seen := []string{cfg.MachineID}, map[string]bool{s.canonical(cfg.MachineID): true}
	add := func(m string) {
		if canon := s.canonical(m); m != "" && !seen[canon] {
			seen[canon], machines = true, append(machines, m)
		}
	}
	if trimmed := strings.TrimSpace(id); trimmed != "" {
		add(s.directionMachine(ctx, cfg, trimmed))
	}
	for _, m := range s.assistantMachines(ctx, cfg) {
		add(m)
	}
	return machines
}
func (s *Service) spaceConversationOnMachine(ctx context.Context, machine, id string, in *string) (proto.Session, error) {
	return s.lookupConversationOnMachines(ctx, []string{machine}, id, func(c proto.Session) bool { return in == nil || spaceOf(c) == *in })
}
func (s *Service) lookupConversationOnMachines(ctx context.Context, machines []string, id string, allow func(proto.Session) bool, readPrefix ...bool) (proto.Session, error) {
	if len(machines) == 0 {
		return proto.Session{}, errors.New("the assistant's machine is not configured")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return proto.Session{}, errors.New("id is required")
	}
	registered := func(prefix string) []proto.Session {
		return slices.DeleteFunc(s.lookupRegisteredConversations(ctx, prefix), func(c proto.Session) bool {
			return !slices.ContainsFunc(machines, func(machine string) bool { return s.sameMachine(c.MachineID, machine) })
		})
	}
	c, err := conversationhistory.Lookup(machines, id, len(readPrefix) > 0 && readPrefix[0], allow,
		func(machine string) ([]proto.Session, error) { return s.sessions(ctx, machine) }, registered, s.canonical,
		func(rows []proto.Session) []proto.Session {
			return s.dedupeAssistantConversations(s.settings(ctx), rows)
		})
	if errors.Is(err, ErrNoDevice) {
		return proto.Session{}, errors.New("the assistant's machine is not configured")
	}
	return c, err
}
func (s *Service) conversations(ctx context.Context, withArchived bool, space string) ([]proto.Session, string) {
	return s.conversationsInScope(ctx, withArchived, space, spaceprofileadapt.DefaultScope(space))
}

// conversationsInScope lists the assistant's conversations matched by scope for callerSpace across this manager's
func (s *Service) conversationsInScope(ctx context.Context, withArchived bool, callerSpace string, scope spaceprofile.ListScope) (list []proto.Session, main string) {
	here := s.settings(ctx)
	for _, machine := range s.assistantMachines(ctx, here) {
		if machine == "" {
			continue
		}
		all, _ := s.sessions(ctx, machine)
		for _, c := range all {
			if !c.Assistant || c.IsAssistantSubagent() || c.IsDeleted() || (!withArchived && c.Archived) {
				continue
			}
			targetSpace := spaceOf(c)
			if s.crossSpaceDenied(ctx, callerSpace, targetSpace) || spaceprofileadapt.CheckListScope(scope, targetSpace) != nil {
				continue
			}
			c.MachineID = cmp.Or(c.MachineID, machine)
			list = append(list, c)
		}
	}
	listedIDs := map[string]bool{}
	for _, c := range list {
		listedIDs[c.SessionID] = true
	}
	for _, c := range s.registeredSpaceSessions(ctx, withArchived) {
		if listedIDs[c.SessionID] {
			continue // never let a DB placeholder replace a row a computer actually listed
		}
		targetSpace := spaceOf(c)
		if s.crossSpaceDenied(ctx, callerSpace, targetSpace) || spaceprofileadapt.CheckListScope(scope, targetSpace) != nil {
			continue
		}
		list = append(list, c)
	}
	if !s.crossSpaceDenied(ctx, callerSpace, "") && spaceprofileadapt.CheckListScope(scope, "") == nil {
		list = s.preserveOfflineConversations(ctx, here, "", list)
	}
	return s.dedupeAssistantConversations(here, list), here.Main
}

// ListScopeIncludes lets the schedule host share the conversation tool's scope validation.
func (scheduleHost) ListScopeIncludes(scope spaceprofile.ListScope, raw string) bool {
	return spaceprofileadapt.CheckListScope(scope, raw) == nil
}

func (s *Service) resolveListScopeJSON(ctx context.Context, self string, raw json.RawMessage) (string, spaceprofile.ListScope, error) {
	callerSpace, _ := s.knownSpace(ctx, self)
	resolved, f := kitoutcome.Unpack(spaceprofileadapt.ResolveListScopeJSON(callerSpace, string(raw)))
	if f != nil {
		return "", resolved, errors.New("invalid scope: use own, main, all, or a space slug")
	}
	return callerSpace, resolved, nil
}

// conversationName is how a conversation is called in tool results and relayed messages.
func conversationName(c proto.Session, main string) string {
	if c.SessionID == main {
		return "主对话"
	}
	if t, ok := supervisequeue.ConversationTitle(c); ok { // not named yet: the folder's name or Claude Code's default
		return t
	}
	return "新对话"
}

// Former chats may have been renamed or resumed. Use replacement order and
func (s *Service) formerMainList(ctx context.Context, self string, list []proto.Session, limit int) (string, error) {
	cfg := s.settings(ctx)
	if self == "" || self != cfg.Main {
		return "", errors.New("former_main is only available to the current main chat")
	}
	var rows []string
	loc := s.location(ctx)
	for _, f := range cfg.Former {
		if len(rows) >= limit {
			break
		}
		if f.SessionID == "" || f.SessionID == self || !slices.ContainsFunc(list, func(c proto.Session) bool {
			return c.SessionID == f.SessionID && s.sameMachine(c.MachineID, f.MachineID)
		}) || s.isAside(ctx, f.SessionID) {
			continue
		}
		rows = append(rows, fmt.Sprintf("- %s · main until %s", f.SessionID, f.Until.In(loc).Format(time.RFC3339)))
	}
	if len(rows) == 0 {
		return "No visible former main chats.", nil
	}
	return strings.Join(rows, "\n"), nil
}
func (s *Service) toolConversationsList(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Query           string `json:"query"`
		Tag             string `json:"tag"`
		IncludeArchived bool   `json:"include_archived"`
		FormerMain      bool   `json:"former_main"`
		Limit           int    `json:"limit"`
	}
	_ = json.Unmarshal(args, &a)
	if a.Limit <= 0 {
		a.Limit = 30
	}
	a.Limit = min(a.Limit, 100)
	callerSpace, scope, err := s.resolveListScopeJSON(ctx, self, args)
	if err != nil {
		return "", err
	}
	list, main := s.conversationsInScope(ctx, a.IncludeArchived || a.FormerMain, callerSpace, scope)
	if a.FormerMain {
		if a.Query != "" || a.Tag != "" {
			return "", errors.New("omit query and tag when using former_main")
		}
		return s.formerMainList(ctx, self, list, a.Limit)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	q := strings.ToLower(strings.TrimSpace(a.Query))
	tag := strings.TrimSpace(a.Tag)
	loc := s.location(ctx)
	var b strings.Builder
	n := 0
	pending := s.pendingInteractions()
	for _, c := range list {
		if c.SessionID != self && s.isAside(ctx, c.SessionID) {
			continue // a side chat folds under its conversation and takes no messages (aside_policy.go)
		}
		name := conversationName(c, main)
		if q != "" && !strings.Contains(strings.ToLower(name+"\n"+c.LastText), q) {
			continue
		}
		if tag != "" && !convtags.HasTag(c, tag) {
			continue
		}
		if n >= a.Limit {
			n++
			continue
		}
		n++
		var marks []string
		if c.SessionID == main {
			marks = append(marks, "main")
		}
		if c.SessionID == self {
			marks = append(marks, "this conversation")
		}
		if c.Status == proto.StatusWorking || c.Starting {
			marks = append(marks, "running")
		} else if mark := s.conversationExecutionViewWith(ctx, c.MachineID, c.SessionID, c, false, pending, false).ListMark(); mark != "" {
			marks = append(marks, mark)
		}
		if c.Archived {
			marks = append(marks, "archived")
		}
		if c.Agent == "codex" {
			marks = append(marks, "codex")
		}
		if seat, ok := s.activeSupervisor(ctx, c.SessionID); ok && seat.IsSpace() {
			marks = append(marks, "leader", "space:"+seat.Space)
		} else if sp := spaceOf(c); sp != callerSpace {
			marks = append(marks, "space:"+cmp.Or(sp, "main"))
		}
		fmt.Fprintf(&b, "- %s 「%s」", c.SessionID, name)
		if len(marks) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(marks, ", "))
		}
		if c.Tags != nil && len(*c.Tags) > 0 {
			fmt.Fprintf(&b, " · tags: %s", strings.Join(*c.Tags, ", "))
		}
		if p := s.convProjects.Project(ctx, s.store(), c.SessionID); p != "" {
			fmt.Fprintf(&b, " · project: %s", p)
		}
		if !c.UpdatedAt.IsZero() {
			fmt.Fprintf(&b, " · last active %s (%s)", c.UpdatedAt.In(loc).Format("01-02 15:04"), ago(c.UpdatedAt))
		}
		if t := oneLine(c.LastText); t != "" {
			fmt.Fprintf(&b, "\n  last: %s", clip(t, 160))
		}
		b.WriteString("\n")
	}
	if n == 0 {
		var filters []string
		if q != "" {
			filters = append(filters, fmt.Sprintf("query %q", a.Query))
		}
		if tag != "" {
			filters = append(filters, fmt.Sprintf("tag %q", tag))
		}
		if len(filters) > 0 {
			return "No conversation matches " + strings.Join(filters, " and ") + ".", nil
		}
		return "No conversations.", nil
	}
	head := fmt.Sprintf("%d conversation(s), newest activity first", n)
	if !a.IncludeArchived {
		head += " (archived ones left out)"
	}
	if tag != "" {
		head += fmt.Sprintf(" (tag %q)", tag)
	}
	if n > a.Limit {
		head += fmt.Sprintf("; the first %d", a.Limit)
	}
	return head + ":\n" + b.String(), nil
}
func (s *Service) toolConversationRead(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID, Segment, Query string
		Turns              int  `json:"turns"`
		IncludeSegments    bool `json:"include_segments"`
		transcriptReadOptions
	}
	_ = json.Unmarshal(args, &a)
	if text, handled, err := s.borrow().Read(ctx, self, args); handled { // borrow_space (#29609)
		return text, err
	}
	if _, err := textfmt.NormalizeTranscriptMode(a.Mode); err != nil {
		return "", err
	}
	c, err := s.accessibleConversationOnMachine(ctx, "", self, a.ID, true)
	if err != nil {
		return "", err
	}
	items, notice, segments, err := s.logicalHistory().ReadConversation(ctx, c, a.Turns, a.IncludeSegments, a.Segment, a.Query)
	if err != nil {
		return "", err
	}
	head := fmt.Sprintf("「%s」 %s (%s)", conversationName(c, s.settings(ctx).Main), c.SessionID, stateNames[c.State]) +
		s.conversationExecutionView(c.MachineID, c.SessionID, c, false).ReadHeaderSuffix(c.State)
	return readTranscriptText(ctx, notice+head, s.logicalHistory().ReadLink(ctx, c.SessionID, a.Query), items, a.transcriptReadOptions) + segments, nil
}
func (s *Service) toolConversationRename(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Topic     string `json:"topic"`
		UserAsked bool   `json:"user_asked"`
	}
	_ = json.Unmarshal(args, &a)
	c, err := s.accessibleConversation(ctx, self, a.ID)
	if err != nil {
		return "", err
	}
	if c.SessionID == s.settings(ctx).Main {
		return "", errors.New("the main conversation is always shown as 主对话: it has no title to change")
	}
	if seat, _ := s.activeSupervisor(ctx, c.SessionID); seat.IsDirection() {
		if d := s.directions().Of(c.SessionID); d != nil && d.NameBy == directionowner.ByUser && !a.UserAsked {
			return "", errors.New("the user named this direction themselves: rename it only when they ask you to, and then pass user_asked")
		}
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = strings.TrimSpace(a.Topic) // compatible with older callers that supplied kind/topic
		}
		if name == "" {
			return "", errors.New("name is required for a direction: use its project-supervisor name without a date or kind prefix")
		}
		raw, _ := json.Marshal(map[string]string{"id": c.SessionID, "name": name})
		return s.toolDirectionName(ctx, self, raw) // retains the existing main-only direction-name permission
	}
	if !slices.Contains(titleKinds, a.Kind) {
		return "", fmt.Errorf("kind must be one of %s", strings.Join(titleKinds, " / "))
	}
	topic := titleTopic(a.Topic)
	if topic == "" {
		return "", errors.New("topic is empty")
	}
	by, started := s.titles.Of(c.SessionID)
	if by == titleByUser && !a.UserAsked {
		return "", fmt.Errorf("the user named this conversation 「%s」 themselves: rename it only when they ask you to, and then pass user_asked", c.Title)
	}
	if started.IsZero() { // started before titles were kept: today's day is the best guess
		started = time.Now()
	}
	title := titlebook.Day(started, s.location(ctx)) + " | " + a.Kind + " | " + topic
	if err := s.confirmCrossSpaceMutation(ctx, self, c, "conversation_rename", title, "rename "+conversationName(c, s.settings(ctx).Main)+" to "+title, args, "nothing changed"); err != nil {
		return "", err
	}
	who := titleByAssistant
	if a.UserAsked {
		who = titleByUser // the user's choice, said in words: it stays like one typed in the app
	}
	if err := s.renameConversation(ctx, c, title, who); err != nil {
		return "", err
	}
	if c.SessionID == self {
		return fmt.Sprintf("Renamed this conversation to 「%s」.", title), nil
	}
	return fmt.Sprintf("Renamed %s to 「%s」.", c.SessionID, title), nil
}
func (s *Service) toolConversationArchive(ctx context.Context, self string, args json.RawMessage, on bool) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(args, &a)
	c, err := s.accessibleConversation(ctx, self, a.ID)
	if err != nil {
		if !on { // an archived conversation may be long out of the node's list: the id alone will do
			if id := strings.TrimSpace(a.ID); s.archive().Has(id) {
				callerSpace, _ := s.knownSpace(ctx, self)
				if !s.crossSpaceDenied(ctx, callerSpace, s.notedSpaces(ctx, []string{id})[id]) {
					_, err := s.archive().Set(ctx, s.settings(ctx).MachineID, id, false, titleByAssistant)
					if err != nil {
						return "", err
					}
					return fmt.Sprintf("Unarchived %s.", id), nil
				}
			}
		}
		return "", err
	}
	name := conversationName(c, s.settings(ctx).Main)
	action := map[bool]string{true: "archive", false: "unarchive"}[on]
	if err := s.confirmCrossSpaceMutation(ctx, self, c, "conversation_"+action, "", action+" "+name, args, "nothing changed"); err != nil {
		return "", err
	}
	changed, err := s.archive().Set(ctx, c.MachineID, c.SessionID, on, titleByAssistant)
	if err != nil {
		return "", err
	}
	switch {
	case !changed && on:
		return fmt.Sprintf("「%s」 was archived already.", name), nil
	case !changed:
		return fmt.Sprintf("「%s」 is not archived.", name), nil
	case !on:
		return fmt.Sprintf("Unarchived 「%s」: it is back in the list.", name), nil
	case c.SessionID == self:
		return "Archived this conversation: it is out of the list (under 已归档). This turn finishes as usual; a new message from the user brings it back.", nil
	}
	return fmt.Sprintf("Archived 「%s」 (under 已归档 in the app; nothing is deleted).", name), nil
}
func (s *Service) toolConversationNew(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Text      string   `json:"text"`
		MachineID string   `json:"machine_id"`
		Tags      []string `json:"tags"`
		Quote     string   `json:"quote"`
		Tier      string   `json:"tier"`
		Pin       bool     `json:"pin"`
		Task      bool     `json:"task"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Text) == "" {
		return "", errors.New("text is empty")
	}
	targetMachine := strings.TrimSpace(a.MachineID)
	if targetMachine != "" {
		d, ok := s.device(ctx, targetMachine)
		if !ok {
			return "", fmt.Errorf("no machine %q", targetMachine)
		}
		targetMachine = d.ID
	}
	// Validate the tags before anything is started: an over-long or over-count call must not leave a conversation
	tags, err := convtags.NormalizeTags(a.Tags)
	if err != nil {
		return "", err
	}
	if err := s.dispatchNewConversationGuard(ctx, self); err != nil {
		return "", err
	}
	from, err := s.relayFrom(ctx, self)
	if err != nil {
		return "", err
	}
	quote, err := s.resolveQuote(ctx, self, a.Quote) // before relayAllowed: a refused quote uses up no rate
	if err != nil {
		return "", err
	}
	var tierChoice models.TierPick
	var speed models.AssistantStartSpeed // the preset's faster speed, where the conversation can start on it
	a.Tier = strings.TrimSpace(a.Tier)
	if a.Tier != "" {
		// Pick the tier's candidate for the computer where the conversation will start.
		tierChoice, err = s.models().PickTierCandidate(ctx, a.Tier, models.TierFacts{Machine: cmp.Or(targetMachine, s.settings(ctx).MachineID)})
		if err != nil {
			return "", err
		}
	}
	preset := tierChoice.Tier
	counted := time.Now()
	hop, _, err := s.relayAllowedOn(s.relayRouteFor(ctx, self), self, relayNewKey, counted) // an opening message is a request, never an answer
	if err != nil {
		return "", err
	}
	started := false
	defer func() {
		if !started {
			s.relayRefund(self, relayNewKey, counted) // nothing started: it costs no place (#10099)
		}
	}()
	msg := relayMsg{From: self, FromTitle: from, Tool: "conversation_new", Text: a.Text, Hop: hop, At: time.Now().UTC(), Quote: quote}
	if quote != nil {
		s.keepQuote(ctx, self, *quote) // before it starts: its first turn may hand out work at once
	}
	sctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	words := s.quoteWords(sctx, quote)
	space, err := s.knownSpace(ctx, self)
	if err != nil {
		return "", err
	}
	event := s.conversationOpeningEvent(sctx, msg)
	c, err := s.startSystemEvent(sctx, targetMachine, event, func(machine, body string) (proto.Session, error) {
		delivery := msg
		delivery.Text, speed = body, s.models().AssistantStartSpeedOf(sctx, cmp.Or(machine, s.settings(sctx).MachineID), preset)
		params := StartParams{Task: a.Task, TaskText: a.Text, Text: prompts.MessageSourceText(relayText(delivery, words), msg.source()), MachineID: machine, Space: space, Origin: OriginSpawned, OriginRef: self, Launcher: preset.Launcher, Model: preset.Model, Effort: preset.Effort, ServiceTier: speed.ServiceTier(), RequireLauncher: a.Tier != "", Visitor: requestrole.NotOwner(ctx), DMVisitor: requestrole.Visitor(ctx)}
		if a.Task {
			return s.startUserWith(sctx, params, s.startSignedIn)
		}
		return s.startSignedIn(sctx, params)
	})
	if err != nil && c.SessionID == "" {
		return "", err
	}
	started = true
	b := &s.relays
	b.mu.Lock()
	pinKept := false
	if s.relayLocked(ctx) {
		b.st.Hops[c.SessionID] = relayHop{Hop: hop, At: time.Now().UTC(), From: self} // its report back is the answer
		// Followed until it reports back: a turn that fails or ends without a word tells self (spawned.go, #4669).
		spawn := spawnedConv{Parent: self, At: time.Now().UTC()}
		if a.Pin {
			spawn.PinMachine = c.MachineID
		}
		b.st.Spawned[c.SessionID] = spawn
		if a.Pin {
			pinKept = s.saveRelayLocked() == nil
		} else {
			s.saveRelayBestEffortLocked()
		}
	}
	b.mu.Unlock()
	s.titleNew(c.MachineID, c.SessionID, time.Now())
	if err != nil {
		return "", err
	}
	note := ""
	if quote != nil {
		note = relayfold.QuoteNote(quote.MessageID, quote.Part)
	}
	lang := s.lang(ctx)
	if a.Tier != "" {
		run := models.ModelTier{Launcher: c.Launcher, Model: c.Model, Effort: c.Effort, Speed: speed.Speed()}
		note += " " + i18n.T(lang, "assistant-conversations.started_on", i18n.Args{"run": run.Runs()}) + speed.Note(lang)
		row := models.ModelRoutingOf(tierChoice, c.MachineID)
		row.SessionID = c.SessionID
		s.models().RecordModelRouting(ctx, row)
		pick := models.ModelPick{MachineID: c.MachineID, Launcher: preset.Launcher, Model: preset.Model, Effort: preset.Effort, At: time.Now().UTC(), Source: assistantwire.ModelPickSourceTier}
		if err := s.models().SetModelPick(sctx, c.SessionID, &pick); err != nil {
			note += " " + i18n.T(lang, "assistant-conversations.pick_save_failed", i18n.Args{"error": err.Error()})
		}
	}
	if a.Pin && pinKept {
		note += " " + i18n.T(lang, "assistant-conversations.pin_requested")
		// A short first turn can finish before the start call returns its session ID.
		if child, ok := s.session(ctx, c.MachineID, c.SessionID); ok && child.Status == proto.StatusDone {
			s.spawnPinAfterTurn(ctx, c.MachineID, c.SessionID)
		}
	} else if a.Pin {
		note += " " + i18n.T(lang, "assistant-conversations.pin_save_failed")
	}
	if len(tags) > 0 {
		if _, err := s.setConversationTags(sctx, c.MachineID, c.SessionID, tags, titleByAssistant); err != nil {
			note += fmt.Sprintf(" Its tags could not be saved: %v", err)
		} else {
			note += " It is born with tags: " + strings.Join(tags, ", ") + "."
		}
	}
	if a.Task {
		note += " Task: " + taskapp.ConversationID(c) + "."
	}
	return fmt.Sprintf("Started conversation %s; it is working on the message now and is named after its first turn. It shows up in the app's sidebar.%s", c.SessionID, note), nil
}
func (s *Service) toolConversationSend(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID        string `json:"id"`
		Text      string `json:"text"`
		Quote     string `json:"quote"`
		Wake      *bool  `json:"wake"`
		WakeBy    string `json:"wake_by"`
		Priority  string `json:"priority"`
		Interrupt bool   `json:"interrupt"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("invalid conversation_send arguments: %w", err)
	}
	if strings.TrimSpace(a.Text) == "" {
		return "", errors.New("text is empty")
	}
	mode, wakeAt, err := keptwatch.ValidateWakeArgs(a.Wake, a.WakeBy, a.Quote, time.Now(), s.location(ctx))
	if err != nil {
		return "", err
	}
	if normP, err := relaypriority.Parse(a.Priority); err != nil {
		return "", err
	} else if mode != keptwatch.WakeImmediate && (normP != "" || a.Interrupt) {
		return "", errors.New("priority and interrupt require waking the receiver: send without wake: false")
	}
	c, err := s.accessibleConversation(ctx, self, a.ID)
	if err != nil {
		return "", err
	}
	if !s.healthOn() && runSpace(c) == SpaceHealth {
		return "", errHealthDisabled
	}
	side, fromSide := ctx.Value(asideCallerKey{}).(asideCallerRef)
	toSource := fromSide && side.source == self && side.source == c.SessionID && side.session != self
	if c.SessionID == self && !toSource {
		return "", errors.New("that is this conversation: you can't send a message to yourself")
	}
	if s.isAside(ctx, c.SessionID) {
		return "", errors.New("that conversation is a read-only side chat: it takes messages only from the owner")
	}
	if c.LogicalPlaceholder && !s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, c.MachineID, c.SessionID) {
		// The registration and durable history may be fully readable, but no listed physical segment can take a write.
		return "", logicalRefusal(ctx, "unlisted")
	}
	if err := s.dispatchSendGuard(ctx, self, c.MachineID, c.SessionID, a.Text); err != nil {
		return "", err
	}
	if err := s.confirmCrossSpaceMutation(ctx, self, c, "conversation_send", a.Text, conversationName(c, s.settings(ctx).Main)+"\n\n"+a.Text, args, "nothing was sent"); err != nil {
		return "", err
	}
	// Authority checks above use the source; relay identity must retain the actual side sender.
	if toSource {
		self = side.session
	}
	from, err := s.relayFrom(ctx, self)
	if err != nil {
		return "", err
	}
	ct := s.autonomyEngine().PropagateTaint(ctx, "", self, nil, a.Text, nil, "", false, time.Now())
	if mode == keptwatch.WakeNever {
		n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: time.Now().UTC(), NoWake: true, ContentTaint: ct})
		if !ok {
			return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
		}
		s.spawnReported(self, c.SessionID) // a quiet report still answers the conversation that opened this one
		s.publish(ctx)                     // the receiver shows it waiting above its composer
		return fmt.Sprintf("Kept for %q without waking it (%d kept there): it goes in with the next message that conversation gets for anything else. No reply will come from it; no need to send it again.", conversationName(c, s.settings(ctx).Main), n), nil
	}
	if mode == keptwatch.WakeByDeadline {
		now := time.Now().UTC() // quiet deadline: kept DeferredWake+WakeAt with a durable wait; natural wake cancels it
		n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: now, DeferredWake: true, WakeAt: wakeAt, ContentTaint: ct})
		if !ok {
			return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
		}
		s.scheduleDeferredWake(ctx, self, c.SessionID, c.MachineID, wakeAt, now)
		s.spawnReported(self, c.SessionID)
		s.publish(ctx)
		return keptwatch.KeptDeadlineAnswer(conversationName(c, s.settings(ctx).Main), n, wakeAt, s.location(ctx), now), nil
	}
	quote, err := s.resolveQuote(ctx, self, a.Quote) // before relayAllowed: a refused quote uses up no rate
	if err != nil {
		return "", err
	}
	cfg := s.settings(ctx)
	route := s.relayRouteFor(ctx, self)
	normPriority, effectiveUrgent, effectiveInterject, err := relaypriority.ValidateRelay(a.Priority, a.Interrupt, quote != nil, route.fromMain, cfg.UrgentRelay)
	if err != nil {
		return "", err
	}
	fanoutChecked, fanoutAccepted := false, false
	var fanoutPrev time.Time
	var fanoutHadPrev bool
	fanoutAt := time.Now()
	if quote == nil && (!cfg.UrgentRelay || !effectiveUrgent) {
		admitted, prev, hadPrev := s.admitFanout(ctx, self, c.SessionID, fanoutAt)
		if !admitted {
			n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: fanoutAt.UTC(), DeferredWake: true, ContentTaint: ct})
			if !ok {
				return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
			}
			due := s.scheduleDeferredWake(ctx, self, c.SessionID, c.MachineID, time.Time{}, fanoutAt)
			s.spawnReported(self, c.SessionID)
			s.publish(ctx)
			return keptwatch.KeptAnswer(conversationName(c, cfg.Main), n, due.Sub(fanoutAt)), nil
		}
		fanoutChecked, fanoutPrev, fanoutHadPrev = true, prev, hadPrev
		defer func() {
			if fanoutChecked && !fanoutAccepted {
				s.sendFanout.Restore(self, c.SessionID, fanoutPrev, fanoutHadPrev, fanoutAt)
			}
		}()
	}
	route.queue = true
	now := time.Now()
	if quote != nil && quote.MessageID != "" && now.Sub(quote.At) <= relayHopMemory {
		route.quote = quote.Conversation + "/" + quote.MessageID // the owner's own request: free once per target (#10400)
	}
	adm, err := s.relayAdmit(route, self, c.SessionID, now)
	if err != nil {
		return "", err
	}
	hop, answer := adm.hop, adm.answer
	msg := relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, Hop: hop, Answer: answer, At: time.Now().UTC(), Quote: quote, ContentTaint: ct}
	if effectiveUrgent {
		msg.Priority = normPriority
	}
	if !adm.due.IsZero() {
		msg.Due = adm.due.UTC()
	}
	if quote != nil {
		s.keepQuote(ctx, self, *quote) // before it goes in: the receiver may hand out work in the turn it starts
	}
	name := conversationName(c, cfg.Main)
	var forget, release func()
	msg.Handover, forget = s.handoverFor(ctx, self, c.SessionID, name, quote)
	defer forget()
	msg.Answers, release = s.handovers.ToAnswer(self, c.SessionID, s.relayHandoverMarks)
	defer release()
	back := ""
	if quote != nil {
		back = relayfold.QuoteNote(quote.MessageID, quote.Part)
	}
	if s.archive().ReopenForMessage(c.MachineID, c.SessionID) {
		back = " It was archived; it is back in the list."
	}
	if !msg.Due.IsZero() {
		n := s.queueRelay(c.SessionID, msg)
		if n == 0 {
			return "", errors.New("not sent: the relay queue could not be read; try again shortly")
		}
		fanoutAccepted = true
		s.publish(ctx)                                 // the receiver shows it waiting above its composer
		s.drainRelays(c.MachineID, []proto.Session{c}) // a timer takes it in when its time comes
		at := msg.Due.In(s.location(ctx))
		return fmt.Sprintf("Queued for %q: %d %s in the last %d minutes already (at most %d). It goes in at about %s (in %d min), once, after what waits before it (%d waiting); no need to send it again.%s", name, adm.count, adm.what, int(relayWindow.Minutes()), adm.limit, at.Format("15:04"), int(math.Ceil(time.Until(msg.Due).Minutes())), n, back), nil
	}
	interject := effectiveInterject && c.Status == proto.StatusWorking && !c.Starting &&
		!s.relayReplacing(c.SessionID) &&
		!s.logicalHistory().DirectionClearInProgress(ctx, c.MachineID, c.SessionID) &&
		relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), s.a2aOwnerTurnActive(c.SessionID, time.Now()), quote != nil)
	running := c.Status == proto.StatusWorking || c.Starting
	if !interject && (running || s.relayWaitsWith(c.SessionID, msg, cfg.UrgentRelay) || s.logicalHistory().DirectionClearInProgress(ctx, c.MachineID, c.SessionID)) {
		n := s.queueRelay(c.SessionID, msg)
		if n == 0 {
			return "", errors.New("not queued: the relay queue could not be read or saved; try again shortly")
		}
		fanoutAccepted = true
		s.spawnReported(self, c.SessionID)
		s.holdConversationInTurn(ctx, c.MachineID, c.SessionID, msg)
		s.publish(ctx) // the receiver shows it waiting above its composer
		if running {
			s.drainIfIdle(ctx, c.MachineID, c.SessionID)
			return fmt.Sprintf("%q is running: the message is queued (%d waiting) for a tool result or delivery after the turn.%s", name, n, back), nil
		}
		s.drainRelays(c.MachineID, []proto.Session{c}) // deliver eligible messages after the current turn
		return fmt.Sprintf("%q has messages waiting: the message is queued (%d waiting) and goes in after them.%s%s", name, n, s.behindHeld(c.SessionID, self), back), nil
	}
	msg.Interject = interject
	kept, err := s.tryDirectRelayWithHold(ctx, c.MachineID, c.SessionID, &msg)
	msg.Interject = false // queued delivery uses the normal turn boundary
	if err == nil {
		fanoutAccepted = true
		s.spawnReported(self, c.SessionID)
		if kept {
			s.publish(ctx)
			return i18n.T(s.lang(ctx), "assistant-conversations.relay_kept_for_next_turn", i18n.Args{"name": name, "note": back}), nil
		}
		if interject {
			return fmt.Sprintf("Sent urgently to %q (%s) by interjecting into its running turn.%s", name, c.SessionID, back), nil
		}
		return fmt.Sprintf("Sent to 「%s」 (%s).%s", name, c.SessionID, back), nil
	}
	f := relayFailureOf(err)
	msg.InterruptAttempted = msg.InterruptAttempted || supervisequeue.IsSteerTimeout(err) // persisted for retry; watcher armed in sendRelay (#33624 Q5/Q6)
	if !msg.DeliveryQueued && f != relayFailedInDoubt && !supervisequeue.Paced(f) && f != supervisequeue.FailureOriginUnavailable {
		return "", err
	}
	if !interject && msg.TriedAt.IsZero() && !errors.Is(err, safetyrefusal.ErrWaits) { // waiting is no failure
		b := &s.relays
		b.mu.Lock()
		b.tries.Missed(c.SessionID, relayMsgID(c.SessionID, msg), time.Now())
		b.mu.Unlock()
	}
	n := s.queueRelay(c.SessionID, msg)
	if n == 0 {
		return "", fmt.Errorf("the relay queue could not be saved: %w", err)
	}
	fanoutAccepted = true
	s.spawnReported(self, c.SessionID)
	s.publish(ctx)
	if !msg.TriedAt.IsZero() {
		s.drainAfter(c.MachineID, c.SessionID, relayLookGap)
		lang := s.lang(ctx)
		if msg.DeliveryQueued {
			return i18n.T(lang, "assistant-conversations.relay_queued_at_receiver", i18n.Args{
				"name": name, "waited": relaypriority.FormatWait(time.Since(msg.TriedAt), lang), "note": back}), nil
		}
		return i18n.T(lang, "assistant-conversations.relay_pending_confirmation", i18n.Args{"name": name, "note": back}), nil
	}
	if interject {
		s.holdConversationInTurn(ctx, c.MachineID, c.SessionID, msg)
		s.drainIfIdle(ctx, c.MachineID, c.SessionID)
	} else {
		s.scheduleQueuedRetry(c.MachineID, c.SessionID, err, self) // the answer below tells self
	}
	return fmt.Sprintf("%q could not take the message now (%v): it is queued (%d waiting) and goes in once it can.%s", name, err, n, back), nil
}

// relayFrom is the sending conversation's name (its message's hop is relayAllowed's).
func (s *Service) relayFrom(ctx context.Context, self string) (string, error) {
	if self == "" {
		return "", errors.New("only a Persona conversation can do this")
	}
	name := "另一段对话"
	if c, err := s.assistantConversation(ctx, self); err == nil {
		name = conversationName(c, s.settings(ctx).Main)
	}
	return name, nil
}
func (s *Service) queuedFor(id string) int {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0
	}
	return len(b.st.Queue[id])
}

// selfSpace is the space of conversation self ("" the assistant's own, and for a caller that is no conversation), and
func (s *Service) selfSpace(ctx context.Context, self string) (string, bool) {
	if self == "" {
		return "", true
	}
	if seat, _ := s.activeSupervisor(ctx, self); seat.IsSpace() {
		return seat.Space, true
	}
	machine := s.directionMachine(ctx, s.settings(ctx), self)
	c, ok := s.callerSpaceSession(ctx, machine, self)
	if !ok {
		cwd := s.callerCwd(ctx, machine, self)
		return runSpace(proto.Session{Cwd: cwd}), cwd != ""
	}
	return spaceOf(c), true
}
func (s *Service) knownSpace(ctx context.Context, self string) (string, error) {
	space, _ := s.selfSpace(ctx, self)
	return space, nil
}
func (s *Service) crossSpaceDenied(ctx context.Context, callerSpace, targetSpace string) bool {
	return targetSpace != "" && targetSpace != callerSpace && s.trackPolicy(ctx, targetSpace).DeniesMainRead()
}
func (s *Service) confirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error {
	ok, outcome, err := s.outboundGate().ConfirmTo(ctx, machine, self, targetMachine, targetSession, false, tool, text, summary, args)
	if err == nil && !ok {
		return errors.New(outboundonce.NotDone(outcome, "The user declined on the phone: "+nothing+".", nothing))
	}
	return err
}
func (s *Service) confirmCrossSpaceMutation(ctx context.Context, self string, target proto.Session, tool, text, summary string, args json.RawMessage, nothing string) error {
	callerSpace, known := s.selfSpace(ctx, self)
	mainRelay := callerSpace != "" && tool == "conversation_send" && s.isMain(ctx, target.SessionID)
	if known && !mainRelay && spaceOf(target) == callerSpace {
		return nil
	}
	return s.confirmOutboundOrErr(ctx, "", self, target.MachineID, target.SessionID, tool, text, summary, args, nothing)
}

// borrowHost is spaceborrow's Host: a private space's one-time, read-only borrow by the owner's own main turn (#29609).
type borrowHost struct{ s *Service }          // a named field: an embedded *Service makes the compiler write a wrapper per Service method
func (s *Service) borrow() spaceborrow.Borrow { return spaceborrow.New(borrowHost{s}) }
func (h borrowHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.Call(ctx, device, method, params, out)
}
func (h borrowHost) Lang(ctx context.Context) i18n.Lang { return h.s.Lang(ctx) }
func (h borrowHost) Enabled(ctx context.Context) bool {
	return *cmp.Or(h.s.settings(ctx).CrossSpaceBorrow, new(false))
}
func (h borrowHost) MainCaller(ctx context.Context, self string) (string, bool) {
	cfg := h.s.settings(ctx)
	_, aside := ctx.Value(asideCallerKey{}).(asideCallerRef)
	if self == "" || self != cfg.Main || aside || toolSetOf(ctx) != "" || interactionOrigin(ctx) == OriginInbox || isOutwardReader(ctx) {
		return "", false
	}
	machine := h.s.directionMachine(ctx, cfg, self)
	_, guest, err := h.s.guestOf(ctx, machine, self)
	return machine, machine != "" && err == nil && !guest
}
func (h borrowHost) Isolated(ctx context.Context, space string) bool {
	return h.s.trackPolicy(ctx, space).DeniesMainRead()
}
func (h borrowHost) Conversations(ctx context.Context, space string) []proto.Session {
	list, _ := h.s.conversations(ctx, false, space)
	return list
}
func (h borrowHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.s.ask(withCard(ctx, cardSecretForm), ix)
}
func (s *Service) accessibleConversation(ctx context.Context, self, id string) (proto.Session, error) {
	return s.accessibleConversationOnMachine(ctx, "", self, id)
}
func (s *Service) accessibleConversationOnMachine(ctx context.Context, machine, self, id string, readPrefix ...bool) (proto.Session, error) {
	callerSpace, _ := s.knownSpace(ctx, self)
	machines := []string{machine}
	if machine == "" {
		machines = s.conversationLookupMachines(ctx, s.settings(ctx), id)
	}
	for _, m := range machines {
		if row, ok, err := s.deletedConversation(ctx, m, id); err != nil {
			return proto.Session{}, err
		} else if ok && !s.crossSpaceDenied(ctx, callerSpace, row.Space) {
			return proto.Session{}, s.conversationAvailable(ctx, row.Machine, id)
		}
	}
	return s.lookupConversationOnMachines(ctx, machines, id, func(c proto.Session) bool { return !s.crossSpaceDenied(ctx, callerSpace, spaceOf(c)) }, readPrefix...)
}

// taskConversationHost adapts existing task persistence and conversation delivery; it keeps no additional state.
type taskConversationHost struct{ s *Service }

func (h taskConversationHost) Lang(ctx context.Context) i18n.Lang { return h.s.lang(ctx) }
func (h taskConversationHost) Load(ctx context.Context) error     { return h.s.ensureTodosLoaded(ctx) }
func taskConversationLinks(task Todo) []db.TodoAgentRow {
	links := make([]db.TodoAgentRow, 0, len(task.Agents))
	for _, a := range task.Agents {
		links = append(links, db.TodoAgentRow{MachineID: a.MachineID, SessionID: a.SessionID, Via: a.Via, DismissedAt: a.DismissedAt})
	}
	return links
}
func taskConversationRead(task Todo) taskapp.ConversationTask {
	return taskapp.RestoreConversationTask(db.TodoRow{ID: task.ID, Title: task.Title, Notes: task.Notes, Origin: task.Origin}, taskConversationLinks(task), task.Supervision != nil, task.DoneAt != nil || task.CancelledAt != nil)
}
func (h taskConversationHost) Find(id string) (taskapp.ConversationTask, bool) {
	task, exists := h.s.todoNow(id)
	return taskConversationRead(task), exists
}
func (h taskConversationHost) Insert(ctx context.Context, id, request string, session proto.Session) (taskapp.ConversationTask, error) {
	row := h.s.newTaskTodoRow(ctx, id, clip(oneLine(request), 140), request, session.SessionID, "", "", "", "", "")
	row.ItemType = db.ItemTypeTask
	task, err := h.s.insertTodo(ctx, row)
	return taskConversationRead(task), err
}
func (h taskConversationHost) Link(ctx context.Context, id string, session proto.Session) error {
	task, _ := h.s.todoNow(id)
	return h.s.linkTodoAgentMembership(ctx, id, session.MachineID, session.SessionID, task.Title, session.Cwd, session.Agent, "", "manual", taskapp.ConversationVia, todoAgentLinkMode{started: true})
}
func (h taskConversationHost) Supervisor(ctx context.Context, session proto.Session) string {
	space, known := h.s.conversationSpace(ctx, session.SessionID)
	if session.SessionID == "" || !known || h.s.privateSupervisor(ctx, space) || driftTrackPolicyBlocked(h.s.trackPolicy(ctx, space)) {
		return ""
	}
	if rs := runSpace(session); rs != "" && rs != space && (h.s.privateSupervisor(ctx, rs) || driftTrackPolicyBlocked(h.s.trackPolicy(ctx, rs))) {
		return ""
	}
	return h.s.settings(ctx).Main
}
func (h taskConversationHost) Supervise(ctx context.Context, id, origin string) error {
	return h.s.superviseTodo(ctx, id, origin, nil, 0)
}
func (h taskConversationHost) Overview(ctx context.Context, id, origin string) {
	if _, err := h.s.appendFeed(ctx, origin, feedTask, id, nil); err != nil {
		h.s.logf("task %s: overview: %v", id, err)
	}
}
func (h taskConversationHost) Send(ctx context.Context, p StartParams, session proto.Session) error {
	text := p.Text
	if p.Origin == "" || p.Origin == OriginUser {
		text = prompts.ProtectUserMessage(text)
	}
	params := map[string]any{"session_id": session.SessionID, "text": text, "client_msg_id": taskapp.ConversationMessageID(session)}
	if len(p.Images) > 0 {
		params["images"] = p.Images
	}
	params, err := h.s.SendParams(ctx, SendParams{MachineID: session.MachineID, SessionID: session.SessionID, Params: params})
	if err != nil {
		return err
	}
	return h.s.sendOnce(ctx, session.MachineID, params)
}
func (h taskConversationHost) Archive(ctx context.Context, session proto.Session) {
	_, _ = h.s.archive().Set(ctx, session.MachineID, session.SessionID, true, titleByUser)
}
func (h taskConversationHost) Start(ctx context.Context, p StartParams, start func(context.Context, StartParams) (proto.Session, error)) (proto.Session, error) {
	return h.s.startUserWith(ctx, p, start)
}
func (h taskConversationHost) Tasks() []taskapp.ConversationTask {
	h.s.todos.mu.RLock()
	defer h.s.todos.mu.RUnlock()
	tasks := make([]taskapp.ConversationTask, 0)
	for _, task := range h.s.todos.todos {
		tasks = append(tasks, taskConversationRead(*task))
	}
	return tasks
}
func (h taskConversationHost) Root(ctx context.Context, session string) string {
	return h.s.logicalSessionRoot(ctx, session)
}
func (s *Service) taskConversationOf(ctx context.Context, machine, session string) (Todo, bool, error) {
	id, found, err := taskapp.ConversationOf(ctx, taskConversationHost{s}, machine, session)
	task, _ := s.todoNow(id)
	return task, found, err
}
func taskConversationBinding(task Todo) (SessionRef, bool) {
	return taskapp.ConversationBinding(task.ID, taskConversationLinks(task))
}

// availStartedBy: the manager itself started machine's assistant conversation session for source
// (supervise_background.go, supervise_background_test.go).
func (s *Service) availStartedBy(machine, session, source string, now time.Time) {
	s.availability().AvailStartedBy(machine, session, source, now)
}

const (
	// roundEvent and roundOther are the round the metrics record and the source of one nobody saw start
	// (supervise_background_test.go).
	roundEvent = availability.RoundEvent
	roundOther = availability.RoundOther
	// askByOwner is a card the owner answered (supervise_withdraw_needs_user_test.go).
	askByOwner = availability.AskByOwner
	// taskReviewedEvent is the review a conversation or a task leader's agent gave (tasks_test.go,
	// schedule_todo_escalation_test.go).
	taskReviewedEvent = availability.TaskReviewedEvent
)

func (s *Service) availability() *availability.Component {
	if c := s.avail.c.Load(); c != nil {
		return c
	}
	s.avail.c.CompareAndSwap(nil, assembly.NewAvailability(s, s, s, assembly.AvailabilityPorts{
		AssistantConversation: s.assistantCwdConversation,
		CloseRound:            s.availRoundEnds,
		ConversationMachine:   s.directionMachineNow,
		IsBackground:          s.isBackground,
		IsLeader:              func(ctx context.Context, id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() },
		IsMain:                s.isMain,
		Models:                s.models,
		OpenRound:             s.availRoundOpen,
		OpenTasks:             s.availOpenTasks,
		QueuedConversations:   s.availabilityQueued,
		RenameRound:           s.availRoundRenamed,
		StartRound:            s.availRoundStarts,
		TaskAsks:              s.availAsks,
		WorkEvent:             s.workEvent,
		WorkEvents:            s.availWorkEvents,
	}))
	return s.avail.c.Load()
}

// availRound is one round of an assistant conversation: who started it (the round* constants and the message
// sources) and when it started.
type availRound struct {
	source  string
	started time.Time
}

// availBook is the root's side of the availability metrics in one Service field: the rounds the manager saw, in
// memory (a restart loses the round under way), and the component that reads them. The component's own book stands
// beside it and reaches the rounds through the four methods below, which take this book's lock on their own; a caller
// of theirs holds no lock of it.
type availBook struct {
	mu     sync.Mutex
	rounds map[[2]string]availRound // the rounds under way
	ended  map[[2]string]availRound // each conversation's latest round that ended (availLastRound)
	// c is the availability component, made on first use (availability()).
	c atomic.Pointer[availability.Component]
}

// init makes the maps on first use; with b.mu held.
func (b *availBook) init() {
	if b.rounds == nil {
		b.rounds, b.ended = map[[2]string]availRound{}, map[[2]string]availRound{}
	}
}

// availRoundOpen is the round under way in machine's conversation session: who started it and when; false when none
// is.
func (s *Service) availRoundOpen(machine, session string) (source string, started time.Time, open bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	round, open := b.rounds[[2]string{machine, session}]
	return round.source, round.started, open
}

// availRoundStarts notes a round from source starting in machine's conversation session at at, in place of any round
// still in the book for it.
func (s *Service) availRoundStarts(machine, session, source string, at time.Time) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	b.rounds[[2]string{machine, session}] = availRound{source: source, started: at}
}

// availRoundRenamed makes the round of machine's new conversation session to's when it is from's (a round seen
// starting before its source was known): the open one, else, with none open, the latest that ended (a first message
// a usage limit refused at once can end before its start answers); false when there is none or it has another source.
func (s *Service) availRoundRenamed(machine, session, from, to string) bool {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	k := [2]string{machine, session}
	book := b.rounds
	round, found := book[k]
	if !found {
		book = b.ended
		round, found = book[k]
	}
	if !found || round.source != from {
		return false
	}
	round.source = to
	book[k] = round
	return true
}

// availRoundEnds takes the round of machine's conversation session out of the book as it ends and keeps it as the
// conversation's latest (availLastRound): who started it and when; false when none was under way.
func (s *Service) availRoundEnds(machine, session string) (source string, started time.Time, ok bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]string{machine, session}
	round, ok := b.rounds[k]
	if !ok {
		return source, started, false
	}
	b.init()
	delete(b.rounds, k)
	b.ended[k] = round
	return round.source, round.started, true
}

// availLastRound is machine's assistant conversation session's latest round that ended, as this manager saw it start
// (its source: who started it); false when none ended since the manager started.
func (s *Service) availLastRound(machine, session string) (availRound, bool) {
	b := &s.avail
	b.mu.Lock()
	defer b.mu.Unlock()
	round, ok := b.ended[[2]string{machine, session}]
	return round, ok
}

// acceptedAsk is one answered task card as the root reads it out: the availability read takes its own
// availability.TaskAsk, which goes with the metrics (#24055).
type acceptedAsk struct {
	kind, who string
	after     float64
}

// availabilityAsks are the answered task cards since since, for supervise_withdraw_needs_user_test.go, which reads
// them by these names (#19908 owns that file).
func (s *Service) availabilityAsks(ctx context.Context, since time.Time) []acceptedAsk {
	var out []acceptedAsk
	for _, a := range s.availAsks(ctx, since) {
		out = append(out, acceptedAsk{kind: a.Kind, who: a.Who, after: a.After})
	}
	return out
}

// availAsks are the task cards (a supervised task's decision or conclusion, a deployed task's "Please verify") asked
// since since and answered, as the acceptance book still has them: by the owner, the task's supervisor, or by default
// at a reversible decision's deadline. A card whose task was closed or asked again is no longer in the book.
func (s *Service) availAsks(ctx context.Context, since time.Time) []availability.TaskAsk {
	var out []availability.TaskAsk
	for _, a := range s.accept.Passed(ctx, since) {
		t := availability.TaskAsk{Kind: "verify", Who: availability.AskByOwner, After: max(a.AcceptedAt.Sub(a.AskedAt).Seconds(), 0)}
		switch {
		case a.IsDecision():
			t.Kind = "decision"
		case a.Conclusion:
			t.Kind = "conclusion"
		}
		switch {
		case a.ByDefault:
			t.Who = availability.AskWhoDefault
		case a.BySupervisor, a.ByAssistant:
			t.Who = availability.AskWhoSupervisor
		case a.Superseded:
			// Its supervisor moved on or took it back (supersedeDecision): ended without the owner's answer, never theirs.
			t.Who = availability.AskWhoDismissed
		}
		out = append(out, t)
	}
	return out
}

// availabilityQueued are the conversations with system messages waiting now.
func (s *Service) availabilityQueued(ctx context.Context, now time.Time) []availability.QueuedNow {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	var out []availability.QueuedNow
	for id, q := range b.st.Queue {
		if len(q) == 0 {
			continue
		}
		oldest := now
		for _, msg := range q {
			at := msg.QueuedAt
			if at.IsZero() {
				at = msg.At
			}
			if !at.IsZero() && at.Before(oldest) {
				oldest = at
			}
		}
		out = append(out, availability.QueuedNow{Conversation: id, Depth: len(q), OldestSeconds: now.Sub(oldest).Seconds()})
	}
	b.mu.Unlock()
	for i := range out {
		out[i].Main = s.isMain(ctx, out[i].Conversation)
	}
	slices.SortFunc(out, func(a, b availability.QueuedNow) int {
		return cmp.Or(cmp.Compare(b.OldestSeconds, a.OldestSeconds), cmp.Compare(a.Conversation, b.Conversation))
	})
	return out
}

// availWorkEvents are the work events since since, oldest first; false when the assistant runs without a database.
func (s *Service) availWorkEvents(ctx context.Context, since time.Time) ([]db.WorkEvent, bool, error) {
	st := s.workDB()
	if st == nil {
		return nil, false, nil
	}
	events, err := st.WorkEvents(ctx, since)
	return events, true, err
}

// availOpenTasks is how many tasks are open now; -1 when the to-dos are not loaded.
func (s *Service) availOpenTasks() int {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if !s.todos.loaded {
		return -1
	}
	n := 0
	for _, t := range s.todos.todos {
		if t != nil && t.DoneAt == nil && !t.Cancelled() {
			n++
		}
	}
	return n
}
