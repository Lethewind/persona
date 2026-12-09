package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome" // the package's tests declare an outcome
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The assistant manages its own conversations (docs/assistant/assistant.md "Managing its own conversations", the user's ask on 2026-11-01):
// list, read, rename, archive, start one and message another. Archiving only hides a conversation (the app's "Archived"
// lists it, nothing is deleted); the set is the assistant's (settings assistant.archived), so Claude and Codex
// conversations are archived alike. Messages between conversations are queued by the assistant while the receiver
// runs and carry where they come from; a chain of them is cut after a few hops and a few per pair in ten minutes, so
// two conversations can't keep each other going. A hop is a request: its answer adds none (hopLocked, #7391).
//
// The main conversation is the owner's dispatch center (#10099): a request from it is never refused for its hop, it
// goes at the last hop (the receiver may answer, not go further), and what it sends to a leader conversation counts
// only per pair, not against its per-sender cap. A scheduled run that wakes a conversation starts a new chain, at most
// once per conversation per relayWindow (scheduledWake). conversation_new has its own budget, and a start that fails
// gives its place back.

const (
	archivedKey = "assistant.archived"
	relayKey    = "assistant.relay"

	relayMaxHops    = 3                // hops from the user's own message; an answer adds none
	relayPairMax    = 20               // messages from one conversation to another …
	relayFromMax    = 30               // … and from one conversation to any (a cost cap: past it they queue, #10400) …
	relayWindow     = 10 * time.Minute // … in this long
	relayHopMemory  = time.Hour        // a hop count older than this no longer counts (the user has moved on)
	relayNewMax     = 3                // conversations one conversation opens in relayWindow …
	relayNewMainMax = 10               // … and the main conversation, the owner's dispatch center
	// Loops are counted as round trips (#10400): two conversations that turn back to each other more than
	// relayRoundsMax times in relayRoundWindow are cut, until the owner speaks in one of them.
	relayRoundsMax   = 6
	relayRoundWindow = time.Hour
	relayQueueMax    = 5     // messages from one conversation to another waiting for the rate; past it a send is refused
	relayNewKey      = "new" // the (from, relayNewKey) pair counts conversation_new
)

// relayRetryGap is how long a conversation that did not take a message (relayBook.failedAt) waits for the next try.
var relayRetryGap = 30 * time.Second

// relaySetupBackoffMax caps exponential backoff for setup-class relay failures (e.g. launcher_missing, claude_missing).
var relaySetupBackoffMax = supervisequeue.SetupBackoffMax

// relayPlaceholderGoneRetries bounds how many "is gone" answers a queued relay tolerates while the receiver is still
// projected as an offline LogicalPlaceholder (for example right after a restart before an older node reports its
// runtime sessions). Once exhausted, the message leaves the queue and its sender is notified.
var relayPlaceholderGoneRetries = 3

// relayPermanentMaxRetries bounds consecutive permanent RPC failures (archived thread, missing rollout, -32600)
// before the queued relay is retired from delivery and reported instead of retrying every relayRetryGap forever.
var relayPermanentMaxRetries = 3

type convArchived struct {
	MachineID string    `json:"machine_id"`
	At        time.Time `json:"at"`
	By        string    `json:"by"` // user | assistant
}

type archiveBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*convArchived // by session id
}

// archivedLocked reads the set once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (s *Service) archivedLocked(ctx context.Context) bool {
	b := &s.archived
	if b.loaded {
		return true
	}
	m := map[string]*convArchived{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, archivedKey, &m); err != nil {
			s.logf("load archived conversations: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*convArchived{}
	}
	b.m, b.loaded = m, true
	return true
}

// archiveSnapshot returns a read-only snapshot. Archive writers replace the map under prefs.change.
func (s *Service) archiveSnapshot(ctx context.Context) (map[string]*convArchived, error) {
	b := &s.archived
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.archivedLocked(ctx) {
		return nil, errors.New("archived conversations could not be read")
	}
	return b.m, nil
}

// archivedSet is the archived conversations' machines by id; false while the set could not be read.
func (s *Service) archivedSet() (map[string]string, bool) {
	rows, err := s.archiveSnapshot(context.Background())
	if err != nil {
		return nil, false
	}
	out := make(map[string]string, len(rows))
	for id, a := range rows {
		out[id] = a.MachineID
	}
	return out, true
}

func (s *Service) isArchived(id string) bool {
	rows, _ := s.archiveSnapshot(context.Background())
	return rows[id] != nil
}

var errArchiveMain = i18n.Err("assistant-conversations.archive_main")

// errArchiveBackground: the background supervisor is built in and stays listed (supervise_background.go).
var errArchiveBackground = i18n.Err("assistant-conversations.archive_background_supervisor")

// setArchived archives (on) or brings back a conversation; by is who did it. It reports whether anything changed.
func (s *Service) setArchived(ctx context.Context, machine, id string, on bool, by string) (bool, error) {
	if err := s.conversationAvailable(ctx, machine, id); err != nil {
		return false, err
	}
	// Preserve the main chat protection even if a fresh settings read fails.
	if on && s.settings(ctx).Main == id {
		return false, errArchiveMain
	}
	var changed, ended bool
	var before []string
	var next map[string]*convArchived
	_, err := s.updateSettingsSave(ctx, func(v *Settings) error {
		if on && v.Main == id {
			return errArchiveMain
		}
		if on && v.BackgroundSupervisor == id {
			return errArchiveBackground
		}
		rows, err := s.archiveSnapshot(ctx)
		if err != nil {
			return err
		}
		_, was := rows[id]
		changed = was != on
		next = rows
		if changed {
			next = maps.Clone(rows)
			if on {
				next[id] = &convArchived{MachineID: machine, At: time.Now().UTC(), By: by}
			} else {
				delete(next, id)
			}
		}
		// An old archive restored for the first time must also come back unpinned.
		ended = (on || was) && slices.Contains(v.Leaders, id)
		if ended {
			d, _, loaded := s.directionSnapshot(ctx, id)
			if !loaded || d.Outside != nil {
				return errDirectionUnavailable
			}
			before = v.Leaders
			v.Leaders = slices.DeleteFunc(slices.Clone(before), func(l string) bool { return l == id })
		}
		return nil
	}, func(ctx context.Context, st Store, v Settings) error {
		if ended {
			batch, ok := st.(interface {
				PutSettings(context.Context, map[string]any) error
			})
			if !ok {
				return errors.New("archiving a direction needs atomic settings storage")
			}
			s.directionRolesChanged(ctx, before, v.Leaders)
			if err := batch.PutSettings(ctx, map[string]any{settingsKey: v, archivedKey: next}); err != nil {
				return err
			}
		} else if changed {
			if err := st.PutSetting(ctx, archivedKey, next); err != nil {
				return err
			}
		}
		s.archived.mu.Lock()
		s.archived.m = next
		s.archived.mu.Unlock()
		return nil
	})
	if err != nil {
		return false, err
	}
	if ended {
		s.finishEndedDirection(context.WithoutCancel(ctx), id)
		s.settingsChanged(ctx)
	}
	if changed {
		if on {
			s.afterConversationArchived(ctx, machine, id)
		}
		s.publish(ctx)
	}
	return changed, nil
}

func (s *Service) afterConversationArchived(ctx context.Context, machine, id string) {
	recordSessionSeenAt(s, ctx, machine, id, time.Time{})
	_ = s.call(ctx, machine, "assistant.cache_clear", map[string]any{"session_id": id}, nil)
	s.handOverArchivedSide(ctx, id)
	if database, ok := s.store().(*db.DB); ok {
		_, _ = database.PauseConversationShares(context.WithoutCancel(ctx), machine, id, "conversation_archived")
	}
}

// unarchiveOnSend brings an archived conversation back when something is sent to it (the user from the app,
// another conversation): what happens in it should be in the list.
func (s *Service) unarchiveOnSend(machine, id string) bool {
	if !s.isArchived(id) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := s.setArchived(ctx, machine, id, false, titleByUser)
	if err != nil {
		s.logf("unarchive %s: %v", short(id), err)
	}
	return changed
}

// archiveRoutes: POST /api/v1/assistant/conversations/{id}/archive and …/unarchive.
func (s *Service) archiveRoutes() {
	for _, op := range []struct {
		path string
		on   bool
	}{{"archive", true}, {"unarchive", false}} {
		s.handle("POST /api/v1/assistant/conversations/{id}/"+op.path, func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if !validSessionID(id) {
				apierr.Write(w, http.StatusBadRequest, errors.New("invalid conversation id"))
				return
			}
			machine := s.directionMachine(r.Context(), s.settings(r.Context()), id)
			if _, err := s.setArchived(r.Context(), machine, id, op.on, titleByUser); err != nil {
				status := http.StatusInternalServerError
				if errors.Is(err, errArchiveMain) || errors.Is(err, errArchiveBackground) {
					status = http.StatusBadRequest
				}
				apierr.Write(w, status, err)
				return
			}
			apierr.WriteJSON(w, map[string]any{"ok": true, "archived": op.on})
		})
	}
}

var sessionIDRe = lazyre.New(`^[A-Za-z0-9._-]{1,128}$`)
var legacySuperviseEntryIDRe = lazyre.New(`(?m)^\d+\.\s+任务「[^\n]*?」（(todo_[A-Za-z0-9]+)(，链接 [^\n]+)?）：`) // i18n-ignore: pre-signals rendered entry header, not display copy

func validSessionID(id string) bool { return sessionIDRe.MatchString(id) }

// --- messages between conversations ---

type relayMsg struct {
	// OnceID preserves a relay's delivery identity when its queued text is refreshed
	// (supervision digest refresh or a consumed detached continuation).
	OnceID string `json:"once_id,omitempty"`
	// The admission identity stays with the delivery even if an untried relay moves to another conversation.
	TodoDeliveryID string `json:"todo_delivery_id,omitempty"`
	// Signals is the structured JSON content of a queued supervision message. It stays comparable with the relay and lets
	// /stop remove one task and regather the others after restart; older messages without it use their embedded task ids.
	Signals   string    `json:"signals,omitempty"`
	From      string    `json:"from"`
	FromTitle string    `json:"from_title"`
	Tool      string    `json:"tool"`
	Text      string    `json:"text"`
	Hop       int       `json:"hop"`
	At        time.Time `json:"at"`
	// Withdrawn marks a supervision message whose remaining text must not be sent or retried. A send already in flight
	// still finishes, but its failed queue head and every later restart drain drop it instead (#5732).
	Withdrawn bool `json:"withdrawn,omitempty"`
	// DoubtedAt is when a supervision send whose answer was lost began. It stays with the queued head across restart
	// until that head is removed, so a late-visible original line can still acknowledge its remaining signals (#5732).
	DoubtedAt time.Time `json:"doubted_at,omitzero"`
	// State is a task notice's state (quiet.go: done | needs | interrupted | failed) or an extension event's severity
	// (extension_event.go: info | warning | critical); "" for other relays.
	State string `json:"state,omitempty"`
	// ReportKind describes a reporting conversation's Agent report without
	// giving it the queue replacement behavior of quiet task notices.
	ReportKind string `json:"report_kind,omitempty"`
	// Key and Title are an extension event's key and title (extension_event.go; From is the extension's id and FromTitle
	// its name); "" for other relays.
	Key   string `json:"key,omitempty"`
	Title string `json:"title,omitempty"`
	// Card identifies the card behind a quiet task's needs notice or a standalone permission relay.
	Card string `json:"card,omitempty"`
	// CardRouted ties a digest card to its current ladder rung.
	CardRouted  bool `json:"card_routed,omitempty"`
	CardRetried bool `json:"card_retried,omitempty"`
	// CardQuestion and CardAnswer carry the owner's original question and
	// answer summary across the follow-up retry so an escalated Needs you
	// to-do keeps full context without re-parsing localized prompt text.
	CardQuestion string `json:"card_question,omitempty"`
	CardAnswer   string `json:"card_answer,omitempty"`
	// Internal marks a message meant only for the assistant, such as a card-ledger report or a card routed away
	// from the owner. queuedRelays leaves it out of the queue shown above the composer; delivery is unchanged. A
	// version that does not know it drops it on its next save: the relay then shows above the composer until it is
	// consumed, as an Urgent message ranks as any other.
	Internal bool `json:"internal,omitempty"`
	// Urgent: a supervision message with a signal that waits on a decision (relay_presence.go). A version that does
	// not know it drops it on its next save: the message then ranks and waits as any other supervision message.
	Urgent bool `json:"urgent,omitempty"`
	// Interject: this supervision message contains a validated decision_reply for a pending round; the node may bring
	// it into a running assistant turn and move foreground work to the background. It is never persisted in the relay queue.
	Interject bool `json:"interject,omitempty"`
	// QueuedAt and Depth are when it was first queued and how long the queue was with it then (the queue wait,
	// availability/availability.go): kept by a message that takes its place (queuedAs).
	QueuedAt time.Time `json:"queued_at,omitzero"`
	Depth    int       `json:"depth,omitempty"`
	// DecisionAt is when it began to wait on a decision, where that is later than QueuedAt: it took the place of a
	// queued message that waited on none (replacing, relay_presence.go).
	DecisionAt time.Time `json:"decision_at,omitzero"`
	// Owner: what the owner themselves just did, their answer on the card of a question asked without waiting
	// (ask_later.go). It is not held for their presence (holdLocked): it is what they are waiting to see taken up. A
	// version that does not know it drops it on its next save: the answer is then held as any late answer is.
	Owner bool `json:"owner,omitempty"`
	// Private renews Just me when the message is actually dispatched, including
	// a result that waited in the durable queue or across a manager restart.
	Private bool `json:"private,omitempty"`
	// Continuation marks a detached approval's one-time retry instruction. Its
	// grant is checked again at the final drain, not only when it was queued.
	Continuation bool `json:"continuation,omitempty"`
	// ContinuationDigest binds that instruction to the exact journal occurrence,
	// not to whichever grant later reuses the interaction ID.
	ContinuationDigest string `json:"continuation_digest,omitempty"`
	// ApprovalResultMarker travels beside Text so old journal results and the
	// body used for relay identity survive upgrades and interrupted delivery.
	ApprovalResultMarker string `json:"approval_result_marker,omitempty"`
	// Answer: it answers a request the receiver sent (hopLocked, #7391), so it starts no exchange of its own: what
	// the receiver sends next costs a hop.
	Answer bool `json:"answer,omitempty"`
	// Due: past the relay rate it waits for the window (relayAdmit, #10400) and goes in no sooner than this, once.
	Due time.Time `json:"due,omitzero"`
	// TriedAt is the start of the earliest try that may have gone in. Save it before sending from the queue.
	// Looks, LookAfter and ConfirmFails keep the transcript check budget, schedule and confirmation-failure cycles
	// across manager restarts.
	TriedAt      time.Time `json:"tried_at,omitzero"`
	Looks        int       `json:"looks,omitempty"`
	LookAfter    time.Time `json:"look_after,omitzero"`
	ConfirmFails int       `json:"confirm_fails,omitempty"`
	// DeliveryQueued records that the logical input queue or runtime accepted this exact send for later execution.
	// Waiting downstream does not consume confirmation retries until relayDeliveryQueuedMaxWait elapses, after which
	// the lock clears back to staleness recheck and bounded confirmation/retirement.
	DeliveryQueued bool `json:"delivery_queued,omitempty"`
	// Quote: the owner's message the sender carried (conversation_send / conversation_new quote), as the hub verified
	// it (relay_quote.go, #3822). A version that does not know it drops it on its next save: the message then goes
	// without the owner's words, as before.
	Quote *relayRequest `json:"quote,omitempty"`
	// Chat: what a chat_reply tells (chat_reply.go, #10777), so a later batch of the same chat merges into it. A version
	// that does not know it drops it on its next save: the message then goes as it is, and the next batch queues its own.
	Chat *chatReply `json:"chat,omitempty"`
	// Handover: the hand-over of the owner's words this conversation_send is, and Answers: the one it answers
	// (relay_handover.go, #11699). A version that does not know them drops them on its next save: the message then ranks as before, its hand-over stays queued until it expires, and the one it answers stays delivered.
	Handover string `json:"handover,omitempty"`
	Answers  string `json:"answers,omitempty"`
	// DeferredWake marks a message in relayState.Later held back by the per-sender wake cap (conversation_fanout.go, #14352). NoWake marks an explicit wake: false silent send, skipped by keptwatch/relay_kept; older versions ignore it and see zero LookBy.
	DeferredWake bool `json:"deferred_wake,omitempty"`
	NoWake       bool `json:"no_wake,omitempty"`
	// WakeAt is the wake_by deadline in the payload JSONB (zero = fanout-cap slot); no migration needed.
	WakeAt time.Time `json:"wake_at,omitzero"`
	// LookBy/LookByTold track 24h unread notices for watched kept sends (keptwatch, #22428); older versions drop them.
	LookBy     time.Time `json:"look_by,omitzero"`
	LookByTold bool      `json:"look_by_told,omitempty"`
	// laterID is the row id in assistant_relay_later when dedicated persistence is active; unexported so JSON and sameRelayValue ignore it.
	laterID int64
}

type relayHop struct {
	Hop int       `json:"hop"`
	At  time.Time `json:"at"`
	// LastDeliveryID is the client message id of the delivered A2A event that wrote this hop, when there is one.
	LastDeliveryID string `json:"last_delivery_id,omitempty"`
	// From: the conversation whose request this one works on and has not answered yet (#7391); "" when its work is the
	// user's, an answer, or a request it answered already. A version that does not know it drops it on its next
	// save: the answer then costs a hop, as every message did.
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
	// window for states (notably needs_user) that the watch cannot reconstruct (#5732).
	SupervisePending map[string]superviseSignal `json:"supervise_pending,omitempty"`
	// LegacyBackground: legacyBackgroundKey(conversation, todo) whose pre-#5732 supervision notice really reached that
	// conversation. Reads also accept the former NUL-delimited in-memory key; only the Postgres-safe form is written.
	// It survives a manager restart, so an old background can finish exactly those tasks and no new main-supervised ones.
	LegacyBackground map[string]bool `json:"legacy_background,omitempty"`
	// Spawned: the conversations conversation_new opened, by id, until they report back or their parent is told
	// (spawned.go, #4669).
	Spawned map[string]spawnedConv `json:"spawned,omitempty"`
	// Spoke: when the owner last sent each conversation a message, kept for ownerPresentFor (relay_presence.go).
	Spoke map[string]time.Time `json:"spoke,omitempty"`
	// Later: by receiver, what conversation_send with wake: false kept for it, to go in with its next delivered message
	// (relay_later.go, #11614, #12867). A version that does not know it drops it on its next save: those acknowledgements
	// are then not read.
	Later map[string][]relayMsg `json:"later,omitempty"`
	// LaterSends freezes quiet-message context for retries under one delivery ID: an assistant.send once_id or a scoped
	// owner client_msg_id (relay_later.go).
	LaterSends map[string]relayLaterSend `json:"later_sends,omitempty"`
	// Handed: by direction's lead conversation, when a hand-over of the owner's quoted words last went into it
	// (relay_lead_hold.go, #11699): until the owner next writes there (userSpoke), what it plans that writes waits for
	// their Start. A version that does not know it drops it on its next save: those plans then start as before.
	Handed map[string]time.Time `json:"handed,omitempty"`
	// Fanout: by sender and target, when sender last woke target by conversation_send within keptwatch.Window
	// (conversation_fanout.go, #14352). Kept across restarts so a restart during a burst preserves the cap.
	Fanout map[string]map[string]time.Time `json:"fanout,omitempty"`
	// KeptNotes: kept messages whose senders are still to be told (keptwatch, #22428); an older version drops them.
	KeptNotes []keptwatch.Note `json:"kept_notes,omitempty"`
	// SetupNotified records setup failure codes already reported once to the owner per conversation.
	SetupNotified map[string][]string `json:"setup_notified,omitempty"`
}

const (
	drainPhaseStarted  uint8 = 1 // conversation showed working or starting while b.draining[id] was held
	drainPhaseFinished uint8 = 2 // conversation later showed non-working while b.draining[id] was still held
)

type relayBook struct {
	cardWakeActions cardLocks // serialized transcript reconciliation, by conversation
	mu              sync.Mutex
	loaded          bool
	st              relayState
	rev             int64
	persisted       relayState
	inflight        sync.WaitGroup
	inflightCount   atomic.Int64
	saveRetry       context.Context           // a failed best-effort save, cleared by a save or reload
	sent            map[[2]string][]time.Time // (from, to) -> when; in memory: a restart only resets the rate
	a2aSent         map[[2]string][]time.Time // peer A2A (from, to) -> when; feeds round-trip cutoff without consuming conversation_send's rate cap
	draining        map[string]bool
	// drainActive counts drainRelays goroutines still running for each conversation, including post-unlock
	// callbacks (such as reportSupervisionUnconfirmed) after draining[id] is cleared. In memory.
	drainActive map[string]int
	// drainingPhase records a working -> non-working turn transition observed while draining[id] is active so a fast
	// turn finishing before the drain goroutine completes still triggers the next queued message. In memory.
	drainingPhase map[string]uint8
	doubted       map[string]time.Time   // by relayMsgID: when a try that ended in doubt began, its line not found then (relay_once.go)
	holds         map[string]*time.Timer // by conversation: drains its queue again when the hold for the owner ends
	stuck         map[string]relayMsg    // by conversation: the message that could not go in at the last drain (pickLocked)
	// failedAt: by conversation, when a delivery into it last failed because it did not take the message (it did not
	// start, its computer was away): that message, when nothing else may go, waits relayRetryGap for its next try. A
	// role-change refusal instead holds every message (roleChange below): passing over the last failed message must not
	// let another one retry that refusal on every session list (#10194, #13918). In memory: a restart tries at once.
	failedAt map[string]time.Time
	// msgFailedAt: by conversation and relayMsgID, when each queued message last failed with a retryable error. Keeps
	// multi-message queues from ping-ponging past relayRetryGap once every eligible message has tried and failed (#17592),
	// while still letting a never-failed message try once without waiting on an earlier failed head (#10194). In memory.
	msgFailedAt map[string]map[string]time.Time
	// msgBackoff: by conversation and relayMsgID, exponential retry backoff overriding relayRetryGap for repeated
	// permanent RPC errors before relayPermanentMaxRetries retires the message. In memory.
	msgBackoff map[string]map[string]time.Duration
	// roleChange: by conversation, a role-change busy refusal waits for the old process's work to end. The value says a
	// session list has shown that work since the refusal. While shown, no message goes; the first later idle list releases
	// at once. If no list ever shows it, failedAt remains the bounded fallback (#13918). In memory, like failedAt.
	roleChange map[string]bool
	// placeholderGone: by relayMsgID, consecutive "is gone" failures observed while the receiver was projected as a
	// LogicalPlaceholder (physical segment not yet listed by its node). In memory; cleared when the head leaves.
	placeholderGone map[string]int
	// permanentFails: by relayMsgID, consecutive permanent RPC failures (archived thread, missing rollout, -32600).
	permanentFails map[string]int
	// placeholderWait: by conversation, a retryable failure occurred while the receiver was a LogicalPlaceholder; when
	// its real physical row appears in a later session list, failedAt is cleared so queued work delivers immediately.
	placeholderWait map[string]bool
	// ownerTurns: the conversations whose round the owner is on, in memory only (#6394). While one is set, every
	// queued message waits, whatever its rank: the owner's own message always goes before the queue. A restart falls
	// back on the persisted Spoke presence window (relay_presence.go).
	ownerTurns map[string]ownerTurn
	// ownerNoticeAnnounced: stable "<session>/<relayMsgID>" keys of verified owner-quote messages already surfaced
	// in a tool-result waiting notice (#18709). In memory only: each queued correction is annotated at most once per
	// hub process, keys are pruned when the message leaves the queue, and a restart may re-announce at most once.
	ownerNoticeAnnounced map[string]struct{}
	// replacing: the background supervisors being replaced (supervise_round.go backgroundOutgrown), in memory: nothing
	// starts going into one, and what would go in straight queues, until what waits for it moved to its replacement or
	// the replacement did not start.
	replacing map[string]bool
	// woke: by conversation, when a scheduled run last started it a new chain (scheduledWake), in memory like sent.
	woke map[string]time.Time
	// quoted: by target and quoted owner message, when a send carrying it went without counting (#10400): only the
	// first such send to a target is free. roundsFrom: by conversation, when the owner last spoke in it; round trips
	// before that are not counted. In memory like sent.
	quoted     map[string]time.Time
	roundsFrom map[string]time.Time
	// external consumes verified local terminal turns; guarded by mu and not persisted.
	external a2ahop.Ledger
	// laterTrack holds bounded in-memory tracking for active owner carries, degraded read-outage sends, and recently
	// consumed external quiet note keys (relay_later.go, keptwatch.CarryTrack).
	laterTrack keptwatch.CarryTrack
	now        func() time.Time
	setup      supervisequeue.SetupTracker
}

// ownerTurn is one conversation's owner-turn gate (#6394).
type ownerTurn struct {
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
	b.saveRetry = nil // a pending save must not cross a reload after an uncertain commit
	rs := relayState{}
	var rev int64
	if st := s.store(); st != nil {
		var err error
		if cas, ok := st.(settingRevisionCAS); ok {
			rev, _, err = cas.SettingWithRevision(ctx, relayKey, &rs)
		} else {
			_, err = st.Setting(ctx, relayKey, &rs)
		}
		if err != nil {
			s.logf("load conversation relay: %v", err)
			return false
		}
	}
	if rs.Queue == nil {
		rs.Queue = map[string][]relayMsg{}
	}
	if rs.Hops == nil {
		rs.Hops = map[string]relayHop{}
	}
	if rs.Spawned == nil {
		rs.Spawned = map[string]spawnedConv{}
	}
	if rs.LegacyBackground == nil {
		rs.LegacyBackground = map[string]bool{}
	}
	// Older missing-PR events shared the generic report slot. Restore them under their source slot so a new
	// unrelated error cannot join a retractable condition; the existing dedup fingerprint stays unchanged.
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
				// continuations are pinned before delivery in deliverApprovalResult.
				q[i].OnceID = legacyRelayMsgID(to, q[i])
			}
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
					// task fields or a lineage-shared brief. Ambiguous old queues stay available to main.
					if s.restoredLegacyBackgroundNotice(here, conversation, g) {
						rs.LegacyBackground[legacyBackgroundKey(conversation, g.Todo)] = true
					}
				}
			} else {
				// A pre-signals digest names each assignment in its numbered entry header. IDs in evidence or links
				// are not notices for those tasks and must not become closeout permission after a restart.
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
	b.st, b.rev, b.persisted, b.loaded = rs, rev, persisted, true
	if len(rs.Fanout) > 0 {
		s.sendFanout.Merge(rs.Fanout, time.Now())
	}
	// Reloading after an uncertain answer commit must not forget another message's in-flight drain or owner turn.
	if b.draining == nil {
		b.sent, b.draining, b.replacing, b.holds = map[[2]string][]time.Time{}, map[string]bool{}, map[string]bool{}, map[string]*time.Timer{}
		b.drainingPhase = map[string]uint8{}
		b.doubted = map[string]time.Time{}
		b.woke = map[string]time.Time{}
		b.quoted, b.roundsFrom = map[string]time.Time{}, map[string]time.Time{}
		b.stuck = map[string]relayMsg{}
		b.failedAt = map[string]time.Time{}
		b.msgFailedAt = map[string]map[string]time.Time{}
		b.roleChange = map[string]bool{}
		b.placeholderGone = map[string]int{}
		b.placeholderWait = map[string]bool{}
		b.ownerTurns = map[string]ownerTurn{}
	}
	return true
}

const (
	relayWriteTimeout = 5 * time.Second
	relayWriteBackoff = 2 * time.Second
)

// saveRelayLocked writes the relay queue now, under relayWriteTimeout. The write does not end with the manager's run
// context: a change made while the manager stops still gets its time instead of failing at once (#18491). The retry of
// a failed best-effort save (retryRelaySave) does stop with the run.
func (s *Service) saveRelayLocked() error {
	return s.writeRelayLocked(context.WithoutCancel(s.runCtx()))
}

func (s *Service) saveRelayBestEffortLocked() {
	err := s.saveRelayLocked()
	b := &s.relays
	run := s.runCtx()
	if !db.IsTransientWriteError(err) || run.Err() != nil || (b.saveRetry != nil && b.saveRetry.Err() == nil) {
		return
	}
	ctx, cancel := context.WithTimeout(run, db.BackgroundWriteTimeout)
	b.saveRetry = ctx
	b.startInflight()
	go func() {
		defer b.endInflight()
		defer cancel()
		s.retryRelaySave(ctx)
	}()
}

func (b *relayBook) startInflight() {
	b.inflightCount.Add(1)
	b.inflight.Add(1)
}

func (b *relayBook) endInflight() {
	b.inflightCount.Add(-1)
	b.inflight.Done()
}

// Save the live state under the usual lock so a retry cannot restore an older queue.
// Never block on that lock or hold it between attempts.
func (s *Service) retryRelaySave(ctx context.Context) {
	b := &s.relays
	timer := time.NewTimer(relayWriteBackoff)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if b.mu.TryLock() {
			if !b.loaded || b.saveRetry != ctx || ctx.Err() != nil {
				b.mu.Unlock()
				return
			}
			err := s.writeRelayLocked(ctx)
			b.mu.Unlock()
			if !db.IsTransientWriteError(err) {
				return
			}
		}
		timer.Reset(relayWriteBackoff)
	}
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
	for id, hp := range s.relays.st.Hops {
		if time.Since(hp.At) > relayHopMemory {
			delete(s.relays.st.Hops, id)
		}
	}
	for id, at := range s.relays.st.Spoke {
		// One with messages still queued is drainHeldRelays' to forget, after it handed them on.
		if time.Since(at) >= ownerPresentFor && len(s.relays.st.Queue[id]) == 0 {
			delete(s.relays.st.Spoke, id)
		}
	}
	for id, c := range s.relays.st.Spawned {
		if time.Since(c.At) > spawnedKeep {
			delete(s.relays.st.Spawned, id)
		}
	}
	now := time.Now()
	if s.relayLaterStore() == nil {
		s.pruneRelayLaterLocked(now)
	}
	for id, wake := range s.relays.st.CardWakes {
		if now.Sub(wake.Msg.At) >= cardWakeKeep {
			delete(s.relays.st.CardWakes, id)
		}
	}
	s.relays.st.Fanout = s.sendFanout.Snapshot(now)
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	_, err := s.commitRelayLocked(ctx, s.relays.st)
	if err != nil {
		s.logf("save conversation relay: %v", err)
	} else {
		s.relays.saveRetry = nil
	}
	return err
}

// hopLocked is the hop a message from → to would be, and whether it is an answer: the first message back to the
// conversation whose request from works on keeps the hop from works at (#7391). Every other message is one hop
// further from the user: a new request, one to a third conversation, a second one back, and the one after an answer.
// An answer is owed only for a request, and a request costs a hop, so a chain counts its exchanges, not its
// messages: a conversation can go back and forth with another a few times, and two that keep writing to each other
// are cut after 2 × relayMaxHops messages, however slowly they write. b.mu is held, the state loaded.
func (b *relayBook) hopLocked(from, to string, now time.Time) (int, bool) {
	hp, ok := b.st.Hops[from]
	return a2ahop.NextHop(hp.Hop, hp.At, hp.From, ok, to, now, relayHopMemory)
}

// userSpoke: the user sent a message to the conversation, which works for them again (hop 0); what the system has
// for it waits while they talk (relay_presence.go).
func (s *Service) userSpoke(id string) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return
	}
	b.ownerSpokeLocked(id, time.Now())
	delete(b.st.Hops, id)
	delete(b.st.Handed, id)       // the owner is in it again: what they ask for there starts as they ask (relay_lead_hold.go)
	b.roundsFrom[id] = time.Now() // the owner is in it again: its round trips count from here (#10400)
	s.saveRelayBestEffortLocked()
}

// relayRoute is who is on each end of a message, as the settings name them (#10099): the main conversation and the
// leader conversations. The zero route is an ordinary message between two other conversations.
type relayRoute struct {
	fromMain bool     // from is the main conversation
	leaders  []string // the leader conversations, counted per pair only when the main conversation writes to them
	// quote: the owner's message the hub verified this send carries (conversation/message id), written within
	// relayHopMemory; "" for none. The first send of it to a target is the owner's own request: no rate, no round
	// trip, hop 1 (#10400).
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
	return relayRoute{fromMain: true, leaders: slices.Clone(cfg.Leaders)}
}

// relayAllowed checks the hop and rate limits for a message from → to and counts it when allowed. It returns the
// message's hop and whether it is an answer (hopLocked); an answer that goes uses up from's one free answer.
func (s *Service) relayAllowed(from, to string, now time.Time) (int, bool, error) {
	return s.relayAllowedOn(relayRoute{}, from, to, now)
}

// relayAllowedOn is relayAllowed on a route (#10099). The main conversation is never refused for its hop: its request
// goes at relayMaxHops, so the receiver may answer it but not go further. Its messages to a leader conversation count
// against the per-pair cap only. to == relayNewKey is a conversation_new, with its own per-sender budget.
func (s *Service) relayAllowedOn(r relayRoute, from, to string, now time.Time) (int, bool, error) {
	a, err := s.relayAdmit(r, from, to, now)
	return a.hop, a.answer, err
}

// relayAdmit checks a message from → to and counts it when it may go (#10400):
//   - the owner's verified words (r.quote) go free, once per quoted message and target;
//   - two conversations that turn back to each other more than relayRoundsMax times in relayRoundWindow are cut;
//   - past the per-pair or per-sender rate, a message on a queue route gets the time the window has room for it
//     (due, its place counted then), at most relayQueueMax waiting per pair; on any other route it is refused.
func (s *Service) relayAdmit(r relayRoute, from, to string, now time.Time) (relayAdmission, error) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return relayAdmission{}, errors.New("the relay state could not be read")
	}
	return s.relayAdmitLocked(r, from, to, now, true)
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
	if maxHops := autonomy.RelayMaxHops(s.settings(context.Background()).OrchestrationPolicy, relayMaxHops); hop > maxHops {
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
				return relayAdmission{}, fmt.Errorf("not sent: %d messages to that conversation already wait for the rate (at most %d). Wait for them to go in, or put what you have together in one message", waiting, relayQueueMax)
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
// did not start, #10099).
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
// routine run in a fresh conversation does (#10099). Only once per conversation per relayWindow: a conversation
// cut off by the hops can't schedule itself a minute ahead again and again to keep a loop going. The per-pair and
// per-sender rates hold either way.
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
// quote was written; Service.quoteWords builds it.
func relayText(msg relayMsg, w quoteWords) string {
	return prompts.RenderRelay(prompts.Relay{FromID: msg.From, FromTitle: msg.FromTitle, Tool: msg.Tool, Hop: msg.Hop,
		MaxHops: cmp.Or(w.maxHops, relayMaxHops), Language: w.lang, Text: msg.Text, Quote: relayQuoteOf(msg.Quote, w)})
}

// queueRelay keeps a message for a conversation until it may go in: its turn ended and the owner is not talking in it
// (relay_presence.go). The queue is kept in the order the messages came; drainRelays picks by rank. A turn held by an
// ask_user waiting for the owner lets go of it after a while (ask_release.go).
func (s *Service) queueRelay(to string, msg relayMsg) int {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) {
		b.mu.Unlock()
		return 0
	}
	if msg.Tool == superviseTool && msg.DoubtedAt.IsZero() {
		msg.DoubtedAt = b.doubted[relayMsgID(to, msg)] // a direct send became doubtful before it was queued
	}
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(b.st.Queue[to])+1
	previousQueue, hadQueue := b.st.Queue[to]
	previousPending := maps.Clone(b.st.SupervisePending)
	b.st.Queue[to] = append(b.st.Queue[to], msg)
	if msg.Tool == superviseTool {
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			// Queue admission and outbox acknowledgment share this one durable write (#5732).
			ackSupervisePendingLocked(b.st.SupervisePending, signals)
			if len(b.st.SupervisePending) == 0 {
				b.st.SupervisePending = nil
			}
		}
	}
	if msg.Tool != superviseTool {
		s.saveRelayBestEffortLocked()
	} else if err := s.saveRelayLocked(); err != nil {
		// A supervision queue is not admitted until its queue and outbox acknowledgment are durable together. Restore
		// both memory forms so deliverDigest releases its reservation and leaves the turn untold for recovery (#5732).
		if hadQueue {
			b.st.Queue[to] = previousQueue
		} else {
			delete(b.st.Queue, to)
		}
		b.st.SupervisePending = previousPending
		b.mu.Unlock()
		return 0
	}
	n := len(b.st.Queue[to])
	b.mu.Unlock()
	s.handoverSet(msg.Handover, handoverQueued, "", nil) // a hand-over of the owner's words waits (relay_handover.go)
	go s.releaseHeldAsks(to)
	return n
}

// queueRelayDurable is the supervision delivery boundary. Unlike best-effort conversation relays, a supervision
// signal is accepted only after its queued message and outbox acknowledgment are saved together. A failed write rolls
// both in-memory forms back so the durable failed-start outbox and ordinary pending scheduler retry the same generation.
func (s *Service) queueRelayDurable(to string, msg relayMsg) (int, error) {
	if !supervisionRelayAllowed(s.supervisionMode(context.Background()), msg) {
		return 0, errSupervisionSuppressed // nothing the mode drops waits in a queue (supervise_switch.go)
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) {
		b.mu.Unlock()
		return 0, errors.New("the relay queue cannot be read")
	}
	if msg.Tool == superviseTool && msg.DoubtedAt.IsZero() {
		msg.DoubtedAt = b.doubted[relayMsgID(to, msg)] // a direct send became doubtful before it was queued
	}
	previous := b.st.Queue
	previousPending := maps.Clone(b.st.SupervisePending)
	b.st.Queue = maps.Clone(previous)
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(previous[to])+1
	b.st.Queue[to] = append(slices.Clone(previous[to]), msg)
	if msg.Tool == superviseTool {
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			// Queue admission and outbox acknowledgment share this one durable write (#5732).
			ackSupervisePendingLocked(b.st.SupervisePending, signals)
			if len(b.st.SupervisePending) == 0 {
				b.st.SupervisePending = nil
			}
		}
	}
	if err := s.saveRelayLocked(); err != nil {
		b.st.Queue = previous
		b.st.SupervisePending = previousPending
		b.mu.Unlock()
		return 0, err
	}
	n := len(b.st.Queue[to])
	b.mu.Unlock()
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

// queuedRelays are the texts waiting for a conversation (shown above its composer, like typed-ahead input); false
// while they could not be read.
func (s *Service) queuedRelays() (map[string][]string, bool) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return nil, false
	}
	if len(b.st.Queue) == 0 && len(b.st.Later) == 0 {
		return nil, true
	}
	out := map[string][]string{}
	for id, q := range b.st.Later { // kept without waking it (relay_later.go): they go in with its next message
		for _, msg := range q {
			if msg.Internal {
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
			if msg.Internal {
				continue
			}
			if msg.standalonePermission() || msg.Tool == noticeTool || msg.Tool == askAnswerTool || msg.Tool == spawnNoticeTool || msg.Tool == taskEndTool || msg.Tool == prFollowupTool || msg.Tool == relayRefusedTool || msg.Tool == keptwatch.Tool || msg.Tool == pushDeliveryFailedTool { // a quiet task's notice (quiet.go), a question's answer (ask_todo.go): its title is enough
				out[id] = append(out[id], msg.FromTitle+"的通知")
				continue
			}
			if msg.Tool == superviseTool { // the tasks to follow up (supervise_digest.go)
				out[id] = append(out[id], "督办消息")
				continue
			}
			if msg.Tool == chatReplyTool { // a chat's new messages (chat_reply.go): their words stay out of the label
				out[id] = append(out[id], msg.FromTitle+"的新消息") // i18n-ignore: the queue's label, as the task notices'
				continue
			}
			if msg.Tool == extensionEventTool { // an extension's event (extension_event.go): who and what
				out[id] = append(out[id], msg.FromTitle+": "+msg.Title)
				continue
			}
			out[id] = append(out[id], "来自「"+msg.FromTitle+"」："+msg.Text)
		}
	}
	return out, true
}

// relayWaitingFor reports whether a conversation has any relay waiting, including one kept only for the assistant.
// Conversation deletion uses this rather than queuedRelays, whose labels leave internal relays out of the client UI.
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
// triage turn whose pushes are held until promoted and which may close via
// supervision_finish(visibility="silent").
func (msg relayMsg) holdsSupervisionTurn() bool {
	return msg.Tool == superviseTool || msg.standalonePermission()
}

var relayNoticeSourceTools = []string{
	prFollowupTool, taskEndTool, relayRefusedTool, keptwatch.Tool, pushDeliveryFailedTool, spawnNoticeTool, chatReplyTool,
}

func (msg relayMsg) source() *proto.MessageSource {
	return supervisequeue.RelayMessageSource(
		msg.Tool, msg.From, msg.FromTitle, msg.State, approvalResultFrom, msg.ApprovalResultMarker,
		superviseTool, noticeTool, askAnswerTool, extensionEventTool, externalQuietTool,
		relayNoticeSourceTools, msg.standalonePermission(), msg.watchesCardWake(), prompts.ParseInjected(msg.Text) == nil,
		msg.Quote != nil, // only a quote the hub verified for this sender (relay_quote.go) is the owner's words
	)
}

// deliverRelay sends one message into an assistant conversation and notes the hop it is working on. A quiet task's
// notice (quiet.go) is its own text, and the work it starts is not a hop of any chain.
func (s *Service) deliverRelay(ctx context.Context, machine, to string, msg relayMsg) error {
	_, err := s.deliverRelayWithReply(ctx, machine, to, msg)
	return err
}

func (s *Service) deliverRelayWithReply(ctx context.Context, machine, to string, msg relayMsg) (superviseRoundReply, error) {
	res, round, err := s.sendRelay(ctx, machine, to, msg)
	if err != nil {
		return res, err
	}
	// When a held supervision/routed-card send is accepted into a downstream queue (res.Queued),
	// delivery has not landed in the transcript yet; callers defer the hold and confirm arrival.
	if res.Queued && msg.holdsSupervisionTurn() {
		return res, nil
	}
	if round {
		s.superviseRoundAnswered(to, res)
	}
	s.relayDelivered(ctx, to, msg)
	return res, nil
}

// sendRelay performs the assistant.send RPC for a relayed message without marking supervision delivery complete.
// Supervision callers confirm the user item in the destination transcript before completing delivery (#12567).
func (s *Service) sendRelay(ctx context.Context, machine, to string, msg relayMsg) (superviseRoundReply, bool, error) {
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
	// Logical delivery receipts are internal to the transport. Keep the supervision
	// attempt ID in the transcript envelope so a delayed read can identify it.
	if spilled || msg.holdsSupervisionTurn() || msg.TodoDeliveryID != "" || len(cardWakes) > 0 || strings.TrimSpace(text) != "" && relayWords(text) == "" {
		text = prompts.RelayMessageText(text, source, onceID)
	}
	hold := s.shouldHoldSupervisionPushes(ctx, to, msg)
	params := map[string]any{"session_id": to, "text": text, "message_source": source, "resume_only": true, holdPushesParam: hold,
		"once_id": onceID} // every try of it under one id: the node sends it once (relay_once.go)
	if msg.Interject {
		params["interject_background"] = true
	}
	pick, kept, err := s.models().ReadModelPick(ctx, machine, to)
	if err != nil {
		return superviseRoundReply{}, false, err // unknown is not permission to use a process that still has an older ordinary connection
	}
	if !kept && proto.IsExternalLauncher(pick.Launcher) {
		return superviseRoundReply{}, false, i18n.Err("external-adapter.scope_required") // a kept choice on another machine is not a fallback on this one
	}
	if kept {
		if err := s.models().RelayOnPick(ctx, machine, to, params, pick); err != nil {
			return superviseRoundReply{}, false, err
		}
	} else if s.isBackground(ctx, to) {
		s.backgroundModel(ctx, params) // its own model purpose, on every message as the main chat's is (supervise_background.go)
	} else if s.conversationModelPurpose(ctx, machine, to) == models.PurposeMain {
		s.models().RelayMainModel(ctx, machine, to, params)
	}
	if msg.standalonePermission() {
		cfg := s.settings(ctx)
		ix, pending := s.pendingStandalonePermission(to, msg, time.Now())
		if !pending || s.canonical(s.directionMachine(ctx, cfg, to)) != s.canonical(machine) || s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
			return superviseRoundReply{}, false, errStandalonePermissionStale
		}
		ctx = context.WithValue(ctx, routedWakeKey{}, routedWake{To: to, Card: msg.Card, At: msg.At, Routed: msg.CardRouted})
	}
	s.availability().AvailInput(machine, to, relayKind(msg), time.Now())
	var res superviseRoundReply
	if msg.holdsSupervisionTurn() {
		if hold {
			// Register only after admission, but before dispatch: a fast MCP call may precede assistant.send's answer.
			var lease supervisionHoldLease
			lease, err = s.holdPushesForLease(ctx, to, supervisionHold{
				Machine: machine, RelayID: onceID, Stalled: stallRefsOf(msg),
			})
			res.holdLease = lease
			res.holdAt = lease.at
		} else {
			err = s.noteSideSupervisionPush(ctx, to, msg)
		}
		if err != nil {
			return superviseRoundReply{}, false, beforeNodeWrite(DeviceAssistantSend, err)
		}
	}
	// A supervision message rendered as a round starts from the first turn (supervise_round.go): what the text says
	// and the switch now decide, also for one queued before a restart or a change of the switch, and whatever model runs it.
	round := s.isBackground(ctx, to) && msg.Tool == superviseTool && !backgroundKeepsContext(s.settings(ctx)) && prompts.IsSuperviseRound(msg.Text)
	if round {
		params[superviseRoundParam] = true
	}
	if msg.Private {
		// Just me covers the original turn, not a later terminal-result turn.
		// Renew it at this actual-dispatch boundary so queued and restarted
		// deliveries retain the same protection as immediate ones.
		s.justMeSent(machine, to)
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
	// clear any previous human turn's origin device so it never leaks into this turn's connector calls.
	s.clearConversationOriginDevice(to)
	rollbackFollowup := func() {}
	if msg.Tool == pushDeliveryFailedTool {
		rollbackFollowup = s.deliveryFollowupTurnSent(to)
	} else {
		s.clearDeliveryFollowupTurn(to)
	}
	if err := s.call(ctx, machine, DeviceAssistantSend, params, &res); err != nil {
		if !relayInDoubt(err) {
			rollbackFollowup()
		}
		if msg.holdsSupervisionTurn() && !relayInDoubt(err) { // in doubt, callers defer and confirm against transcript
			_ = s.rollbackSupervisionHold(ctx, to, res.holdLease)
		}
		handed(err)
		return res, round, err
	}
	if s.isBackground(ctx, to) && res.SessionID != "" && res.SessionID != to {
		s.registerBackgroundRoundFork(ctx, machine, res.SessionID, to)
	}
	return res, round, nil
}

// relayDeliveryText sends cards, notices, supervision messages and answers as written.
// A message from another conversation says where it comes from.
func relayDeliveryText(msg relayMsg, w quoteWords) string {
	if msg.ApprovalResultMarker != "" {
		return msg.ApprovalResultMarker + "\n" + msg.Text
	}
	if msg.CardRetried || msg.standalonePermission() || msg.Tool == noticeTool || msg.Tool == superviseTool || msg.Tool == askAnswerTool || msg.Tool == spawnNoticeTool || msg.Tool == taskEndTool || msg.Tool == prFollowupTool ||
		msg.Tool == chatReplyTool || msg.Tool == relayRefusedTool || msg.Tool == keptwatch.Tool || msg.Tool == pushDeliveryFailedTool || msg.Tool == extensionEventTool {
		return msg.Text
	}
	return relayText(msg, w)
}

// relayDelivered notes a message that went into conversation to: the hop it is working on, or the report turn a
// notice starts.
func (s *Service) relayDelivered(ctx context.Context, to string, msg relayMsg) {
	s.handoffDelivered(to, msg) // what it hands over is taken now (handoffstats)
	if msg.standalonePermission() {
		if ix, ok := s.pendingStandalonePermission(to, msg, time.Now()); ok {
			if msg.CardRouted {
				s.chainCardDelivered(to, ix.ID, msg.At) // a chain card's rung holds it from now
			}
			s.fleet.mu.Lock()
			if p := s.fleet.interactions[ix.ID]; p != nil && p.route != nil {
				matched := p.route.routedAt.Equal(msg.At)
				if msg.CardRouted {
					matched = p.route.held.Equal(msg.At)
				}
				if matched {
					p.route.delivered = true
				}
			}
			s.fleet.mu.Unlock()
			s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivered", map[string]any{"id": ix.ID, "to": to})
		}
		return
	}
	if msg.Tool == superviseTool {
		s.backgroundRoundDelivered(ctx, to, msg, time.Now())
		s.askRelayDelivered(to, msg)
		if signals, ok := decodeDigestSignals(msg.Signals); ok {
			s.markTaskResultOutcome(ctx, signals, taskResultDelivered)
			s.prMergeWakeTold(ctx, signals)
			s.parkedDueDelivered(ctx, signals)
			s.todoReadyTold(ctx, signals)
			s.parentCloseoutTold(ctx, signals)
		}
		if !s.shouldHoldSupervisionPushes(ctx, to, msg) {
			s.noteReportTurn(to)
		}
		return
	}
	if msg.Tool == taskEndTool || msg.Tool == prFollowupTool || msg.Tool == relayRefusedTool || msg.Tool == keptwatch.Tool || msg.Tool == pushDeliveryFailedTool {
		return // a record for the conversation that planned the task (or a closed task's PR follow-up): no hop of any chain, no push of its own
	}
	if msg.Tool == chatReplyTool {
		s.chatReplyDelivered(to, msg) // others' words: no hop of any chain; the next one about that chat waits its gap
		return
	}
	if msg.Tool == noticeTool || msg.Tool == askAnswerTool {
		s.noteReportTurn(to) // the answer to a task's notice (or to the owner's late call) is pushed however quick it was (#3438)
		return
	}
	if msg.Tool == extensionEventTool { // not a hop of any chain; the answer to a warning or a critical one is pushed, an info one's goes by the device's setting
		if msg.State != assistantwire.EventSeverityInfo {
			s.noteReportTurn(to)
		}
		return
	}
	s.handoverWentIn(to, msg) // the hand-over of the owner's words it is, or answers (relay_handover.go)
	s.noteHandedOver(to, msg) // and a lead it went into waits for the owner before writable work (relay_lead_hold.go)
	now := time.Now().UTC()
	b := &s.relays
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
		s.saveRelayBestEffortLocked()
	}
	b.mu.Unlock()
}

// sameRelayHeadContent compares the message generation, ignoring only the attempt progress the draining writer saves
// before and during its own send. Text, signals, withdrawal and every other content field still have to match exactly.
func sameRelayHeadContent(a, b relayMsg) bool {
	a.TriedAt, b.TriedAt = time.Time{}, time.Time{}
	a.Looks, b.Looks = 0, 0
	a.LookAfter, b.LookAfter = time.Time{}, time.Time{}
	a.DoubtedAt, b.DoubtedAt = time.Time{}, time.Time{}
	a.ConfirmFails, b.ConfirmFails = 0, 0
	a.DeliveryQueued, b.DeliveryQueued = false, false
	return sameRelayValue(a, b)
}

// sameRelayValue compares persisted values, independent of JSON-cloned pointers and time locations or monotonic clocks.
// Keep attempt fields here: callers that own attempt progress explicitly use sameRelayHeadContent instead.
func sameRelayValue(a, b relayMsg) bool {
	normalize := func(m relayMsg) relayMsg {
		m.At = m.At.Round(0).UTC()
		m.QueuedAt = m.QueuedAt.Round(0).UTC()
		m.DecisionAt = m.DecisionAt.Round(0).UTC()
		m.Due = m.Due.Round(0).UTC()
		m.WakeAt = m.WakeAt.Round(0).UTC()
		m.LookBy = m.LookBy.Round(0).UTC()
		m.TriedAt = m.TriedAt.Round(0).UTC()
		m.LookAfter = m.LookAfter.Round(0).UTC()
		m.DoubtedAt = m.DoubtedAt.Round(0).UTC()
		if m.Quote != nil {
			q := *m.Quote
			q.At = q.At.Round(0).UTC()
			m.Quote = &q
		}
		if m.Chat != nil {
			c := *m.Chat
			c.Sent = c.Sent.Round(0).UTC()
			m.Chat = &c
		}
		return m
	}
	return settingJSONEqual(normalize(a), normalize(b))
}

// relayDeliveryCoversHead reports a narrowly narrowed in-flight supervision head: the original send is still live, the
// current head was withdrawn by a confirmation, and every remaining signal was already in that original send. A new or
// changed signal is never covered. The original delivered text proves all of them, so the narrowed head may leave too.
func relayDeliveryCoversHead(id string, current, sent relayMsg) bool {
	if sent.Tool != superviseTool || sent.Withdrawn || !current.Withdrawn || relayMsgID(id, current) != relayMsgID(id, sent) {
		return false
	}
	remaining, currentStructured := decodeDigestSignals(current.Signals)
	delivered, sentStructured := decodeDigestSignals(sent.Signals)
	if !currentStructured || !sentStructured {
		return false
	}
	for _, g := range remaining {
		if !slices.ContainsFunc(delivered, func(old superviseSignal) bool { return old.id() == g.id() && old.Key == g.Key }) {
			return false
		}
	}
	return true
}

// takeRelayHeadLocked removes msg when it is still the queue head and returns the withdrawn signals to replay.
// relays.mu is held; the outbox update and queue removal are saved together by the caller.
func (s *Service) takeRelayHeadLocked(id string, msg relayMsg, replayOK bool) (replay []superviseSignal) {
	b := &s.relays
	q := b.st.Queue[id]
	if len(q) == 0 {
		return nil
	}
	covered := relayDeliveryCoversHead(id, q[0], msg)
	if !sameRelayHeadContent(q[0], msg) && !covered {
		return nil // another writer changed the head: this copy neither removed it nor owns its replay
	}
	if covered {
		// A confirmation re-durable-ized the remaining signals in case the in-flight original never landed. It did land,
		// so its original structured payload acknowledges those retained stretches with the head removal (#5732).
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			ackSupervisePendingLocked(b.st.SupervisePending, signals)
			if len(b.st.SupervisePending) == 0 {
				b.st.SupervisePending = nil
			}
		}
	}
	if replayOK && msg.Withdrawn {
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			// A withdrawn head never delivered this copy. Restore only its remaining signals, atomically with removing the
			// head; a newer durable stretch of the same id still wins (#5732).
			if b.st.SupervisePending == nil {
				b.st.SupervisePending = map[string]superviseSignal{}
			}
			for _, g := range signals {
				cur, exists := b.st.SupervisePending[g.id()]
				if !exists {
					cur = g
					b.st.SupervisePending[g.id()] = cur
				}
				replay = append(replay, cur)
			}
		}
	}
	b.st.Queue[id] = q[1:]
	msgID := relayMsgID(id, msg)
	delete(b.doubted, msgID) // durable and in-memory delivery evidence leave only with the actual head
	delete(b.placeholderGone, msgID)
	delete(b.permanentFails, msgID)
	b.clearMsgFailedLocked(id, msgID)
	if len(b.st.Queue[id]) == 0 {
		delete(b.st.Queue, id)
		delete(b.msgFailedAt, id)
		delete(b.msgBackoff, id)
	}
	return replay
}

// drainRelays delivers the next queued message to every conversation of the machine that is not running (called
// whenever its list changes: a turn that just ended, or the hub starting with messages still queued). Next is the
// best-ranked message the owner's presence does not hold (relay_presence.go); it is moved to the head of the queue,
// where the message going in is. A conversation whose messages are all held is drained again when the first hold
// ends.
func (s *Service) drainRelays(machine string, list []proto.Session) {
	if s.stopping.Load() {
		return
	}
	if !s.autoSupervisionOn(context.Background()) {
		// A node that reconnects may still hold supervision input in its conversations' queues from before the switch was
		// turned off (supervise_switch.go); the switch applies to them as soon as they are listed again.
		go s.cancelNodeSupervision(context.Background(), machine, slices.Clone(list))
	}
	ctx := context.Background()
	cfg := s.settings(ctx)
	leads := s.queueLeads(ctx)
	placeholders := make([]bool, len(list))
	undeliveredWaiting := make([]bool, len(list))
	for i := range list {
		if list[i].LogicalPlaceholder {
			placeholders[i] = true
		} else if list[i].Assistant && list[i].Cwd == "" && list[i].Space == "" {
			placeholders[i] = s.isLogicalOfflineRow(list[i])
		}
		undeliveredWaiting[i] = s.hasWaitingUndelivered(list[i].SessionID) || s.directionClearInProgress(ctx, machine, list[i].SessionID) || s.isShadowedAssistant(cfg, machine, list[i].SessionID)
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) || len(b.st.Queue) == 0 {
		b.mu.Unlock()
		return
	}
	type dueRelay struct {
		id          string
		background  bool // the list used for this try showed background work
		placeholder bool // the receiver's active physical segment was not yet in the node's session list
	}
	var due []dueRelay
	held := map[string]time.Duration{}
	now := b.clock()
	b.ownerRoundsSeenLocked(list, now)
	for i, c := range list {
		id := c.SessionID
		if len(b.st.Queue[id]) == 0 || b.replacing[id] || undeliveredWaiting[i] {
			continue
		}
		if b.draining[id] {
			if b.drainingPhase == nil {
				b.drainingPhase = map[string]uint8{}
			}
			if c.Status == proto.StatusWorking || c.Starting {
				b.drainingPhase[id] = drainPhaseStarted
			} else if b.drainingPhase[id] == drainPhaseStarted {
				b.drainingPhase[id] = drainPhaseFinished
			}
			continue
		}
		placeholder := placeholders[i]
		if !placeholder && b.placeholderWait[id] {
			delete(b.placeholderWait, id)
			delete(b.failedAt, id)
			delete(b.msgFailedAt, id)
			delete(b.msgBackoff, id)
			delete(b.stuck, id)
		}
		background := backgroundRunning(c)
		sawWork, waiting := b.roleChange[id]
		if waiting && (c.Status == proto.StatusWorking || c.Starting || background) {
			// A role-change refusal is an event gate, not a poll: the first list with all of the old process's work over
			// releases it. This also covers background tasks, which do not make the node's foreground Status working.
			b.roleChange[id] = true
			continue
		}
		if c.Status == proto.StatusWorking || c.Starting {
			continue
		}
		if waiting && sawWork {
			delete(b.roleChange, id)
			delete(b.failedAt, id) // work completion is the retry event; do not add another gap after it
			delete(b.msgFailedAt, id)
			delete(b.msgBackoff, id)
			waiting = false
		}
		i, wait := b.pickLocked(id, leads[id], now)
		if i < 0 {
			held[id] = wait
			continue
		}
		if c.Status == proto.StatusBlocked && b.st.Queue[id][i].Continuation {
			continue // The runtime may still be holding the original request.
		}
		last, stuck := b.stuck[id]
		if waiting || (stuck && b.st.Queue[id][i] == last) {
			// A role-change refusal belongs to the conversation: pickLocked passing over b.stuck must not let two
			// messages alternate around the gap (#13918). Other failures keep their per-message fairness (#10194).
			want := relayRetryGap
			if d := b.msgBackoff[id][relayMsgID(id, b.st.Queue[id][i])]; d > want {
				want = d
			}
			if gap := want - now.Sub(b.failedAt[id]); gap > 0 {
				held[id] = gap
				continue
			}
		}
		b.frontLocked(id, i)
		b.draining[id] = true
		if b.drainActive == nil {
			b.drainActive = map[string]int{}
		}
		b.drainActive[id]++
		delete(b.drainingPhase, id)
		due = append(due, dueRelay{id: id, background: background, placeholder: placeholder})
	}
	for range due {
		b.startInflight()
	}
	b.mu.Unlock()
	for id, wait := range held {
		s.drainAfter(machine, id, wait)
	}
	for _, next := range due {
		go func(id string, background, placeholder bool) {
			defer b.endInflight()
			defer func() {
				b.mu.Lock()
				if b.drainActive[id] <= 1 {
					delete(b.drainActive, id)
				} else {
					b.drainActive[id]--
				}
				b.mu.Unlock()
			}()
			// A transfer must finish before a supervision drain selects its routing state.
			s.supervise.routingMu.RLock()
			defer s.supervise.routingMu.RUnlock()
			b.mu.Lock()
			q := b.st.Queue[id]
			if len(q) == 0 {
				delete(b.draining, id)
				delete(b.drainingPhase, id)
				b.mu.Unlock()
				return
			}
			msg := q[0]
			original := msg
			b.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			// A needs notice may have been answered on the phone after it queued while the agent's node still
			// reported blocked (#4332): ask the task once more right before it would interrupt. A node that cannot
			// be reached is not an answer, so its notice stays queued for a later drain.
			stale, keep := msg.Withdrawn || s.chatReplyStale(ctx, msg), false
			if !stale && msg.Tool == noticeTool && msg.Signals != "" {
				// A resolved association retires its notice even when a previous send is in doubt.
				// Unresolved notices retain their normal reconciliation and retry identity.
				if signals, valid := decodeDigestSignals(msg.Signals); valid && len(signals) == 1 && signals[0].DeliveryAssociationPR != "" {
					if task, found, err := s.todo(ctx, signals[0].Todo); err == nil && found {
						stale = s.deliveryAssociationResolved(ctx, task, signals[0].DeliveryAssociationPR)
					}
				}
			}
			if !stale && msg.standalonePermission() {
				// A restored card gets a fresh route. An old wake must leave before its
				// transcript lookup can delay the current wake behind it.
				_, pending := s.pendingStandalonePermission(id, msg, time.Now())
				stale = !pending
			}
			if !stale && msg.Tool == noticeTool && msg.State == "needs" {
				// The loading read covers a hub restart whose first drain runs before the todos were read in:
				// an unreadable todo is unknown, so the notice is delivered as without the recheck.
				if t, ok, _ := s.todo(ctx, msg.From); ok && t.Quiet {
					if waits, known := s.taskNeedsRecheck(ctx, t); !known {
						keep = true
					} else if !waits {
						stale = true
					}
				}
			}
			var err error
			var retry time.Duration
			landed := false
			previousLooks := msg.Looks
			wasDeliveryQueued := msg.DeliveryQueued
			if !stale && !keep && (!msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero()) {
				if msg.TriedAt.IsZero() {
					msg.TriedAt = msg.DoubtedAt
				}
				var lookWait time.Duration
				landed, lookWait = s.lookForRelay(machine, id, &msg)
				if !landed && (msg.DeliveryQueued || msg.Looks < relayLookLimit) {
					keep, retry = true, lookWait
				}
			}
			// Once a queued delivery ages past relayDeliveryQueuedMaxWait, recheck supervision staleness immediately
			// so resolved or obsolete digests retire quietly on the first recovery drain without burning extra looks.
			if !stale && keep && !landed && wasDeliveryQueued && !msg.DeliveryQueued && msg.Tool == superviseTool {
				checked, digestStale, digestKeep, _ := s.recheckQueuedDigestDetailed(ctx, id, original)
				if digestStale {
					stale, keep, retry = true, false, 0
				} else if !digestKeep {
					updated := checked
					updated.TriedAt = msg.TriedAt
					updated.Looks = msg.Looks
					updated.LookAfter = msg.LookAfter
					updated.DeliveryQueued = msg.DeliveryQueued
					original, msg = checked, updated
				}
			}
			suppressed := false       // it was not sent because automatic supervision messages are off (supervise_switch.go)
			confirmExhausted := false // an unconfirmed supervision head hit supervisionConfirmRetryLimit and is retired
			if !stale && !keep && !landed && msg.Tool == superviseTool {
				var checked relayMsg
				var triedMismatch bool
				checked, stale, keep, triedMismatch = s.recheckQueuedDigestDetailed(ctx, id, original)
				if !stale && !keep {
					original, msg = checked, checked
				} else if triedMismatch {
					if previousLooks < relayLookLimit {
						// First pass reaching relayLookLimit: keep the exact uncertain payload and schedule a follow-up look.
						retry = relayLookGap
					} else {
						msg.ConfirmFails++
						if msg.ConfirmFails >= supervisionConfirmRetryLimit {
							confirmExhausted = true
							stale, keep, retry = true, false, 0
						} else {
							retry = relayLookGap
						}
					}
				}
			}
			if !stale && !keep && !landed && msg.Tool == prFollowupTool {
				// Pre-upgrade queued follow-ups also become quiet. A delivery
				// already in doubt was checked above under its original identity.
				quiet := msg
				quiet.OnceID = relayMsgID(id, original)
				_, stale = s.keepRelayLater(id, quiet)
				keep = !stale
				if keep {
					retry = relayRetryGap
				}
			}
			compactDeferred := false
			compactTracked := false
			if !stale && !keep && !landed {
				if wait, hold, tracked := s.maybeCompactMainBeforeRelay(ctx, machine, id, msg, true); hold {
					keep, retry, compactDeferred, compactTracked = true, wait, true, tracked
				}
			}
			if !stale && !keep && !landed {
				msg, retry, err = s.tryQueuedApprovalRelay(ctx, machine, id, &original)
				keep = retry > 0
				if relaySuppressed(err) { // restored after a restart or a reconnect, or left by a withdrawal that did not reach it
					stale, suppressed, keep, retry, err = true, true, false, 0, nil // leaves unsent: nothing replayed, nobody pushed
				} else if errors.Is(err, errSupervisionConfirmExhausted) {
					confirmExhausted = true
					stale, keep, retry, err = true, false, 0, nil
				} else if errors.Is(err, errStandalonePermissionStale) {
					stale, err = true, nil
				}
			}
			cancel()
			// Withdrawing the text does not erase an earlier send's outcome. If its in-doubt line has since landed, the
			// original mixed digest already carried every remaining signal, so none of them may be replayed (#5732).
			landed = landed || msg.Withdrawn && s.relayLanded(machine, id, msg)
			// What the failure says (relayFailureOf): refused for good, it leaves the queue once unless its kind keeps it
			// (relayRefused), and then is what follows; gone, it leaves; any other, it is tried again after a gap.
			var failure relayFailure
			refused, stays := false, false
			var then func(context.Context)
			if confirmExhausted {
				s.logf("relay to %s: supervision send unconfirmed after %d confirmation cycle(s); retiring stuck queue head", short(id), msg.ConfirmFails)
				then = func(ctx context.Context) {
					s.markRelayTaskResultOutcome(ctx, msg, taskResultUnconfirmed)
					s.reportSupervisionUnconfirmed(ctx, machine, id)
				}
			}
			var permBackoff time.Duration
			if err != nil && !keep {
				failure = relayFailureOf(err)
				if failure == relayFailedRefused {
					refused = true
					stays, then = s.relayRefused(machine, id, msg, err)
				} else if failure != relayFailedInDoubt && failure != relayFailedGone {
					if permCode, perm := relayPermanentRPCError(err); perm {
						msgID := relayMsgID(id, msg)
						b.mu.Lock()
						if b.permanentFails == nil {
							b.permanentFails = map[string]int{}
						}
						b.permanentFails[msgID]++
						fails := b.permanentFails[msgID]
						b.mu.Unlock()
						if fails >= relayPermanentMaxRetries {
							s.logf("relay to %s: permanent RPC error (%s) persisted after %d attempts (%v); stopping delivery", short(id), permCode, fails, err)
							failure = relayFailedRefused
							refused = true
							stays, then = s.relayRefused(machine, id, msg, &rpc.Error{Code: permCode, Message: err.Error()})
						} else if relayRetryGap > 0 {
							permBackoff = relayRetryGap << (fails - 1)
							if retry < permBackoff {
								retry = permBackoff
							}
						}
					}
				}
			}
			deferGone := false
			if err != nil && !keep && failure == relayFailedGone && placeholder {
				b.mu.Lock()
				if b.placeholderGone == nil {
					b.placeholderGone = map[string]int{}
				}
				msgID := relayMsgID(id, msg)
				b.placeholderGone[msgID]++
				deferGone = b.placeholderGone[msgID] < relayPlaceholderGoneRetries
				b.mu.Unlock()
			}
			leaves := stale || refused && !stays || !keep && (err == nil || (failure == relayFailedGone && !deferGone))
			if leaves && err != nil && failure == relayFailedGone {
				// Dropped: a hand-over it carried will not be tried again, marked before the queue without it is saved.
				s.handoverEnded(msg.Handover, handoverGone)
				switch {
				case msg.Tool == "conversation_send" || msg.Tool == "conversation_new":
					then = func(ctx context.Context) { s.tellRelayRefused(ctx, machine, id, msg, handoverGone) }
				case msg.Tool == superviseTool:
					then = func(ctx context.Context) { s.markRelayTaskResultOutcome(ctx, msg, taskResultUnconfirmed) }
				case msg.Tool == askAnswerTool && !strings.HasPrefix(msg.From, approvalResultFrom):
					// Preserve an owner's card answer when a side conversation is gone by moving it to the main conversation,
					// matching askTarget and relayRefused. When the main conversation itself is gone (or unset), drop it.
					here := s.settings(context.Background())
					if here.Main != "" && here.Main != id && s.moveRelay(here.Main, msg) {
						mainMachine := here.mainRouteMachine()
						then = func(ctx context.Context) {
							s.publish(ctx)
							if c, ok := s.session(ctx, mainMachine, here.Main); ok && c.Status != proto.StatusWorking && !c.Starting {
								s.drainRelays(mainMachine, []proto.Session{c})
							}
						}
					}
				}
			}
			b.mu.Lock()
			delete(b.draining, id)
			turnEndedDuringDrain := b.drainingPhase[id] == drainPhaseFinished
			delete(b.drainingPhase, id)
			// An inline answer may have committed while this send was in flight. Apply its result to the loaded queue.
			if !b.loaded {
				reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				loaded := s.relayLocked(reloadCtx)
				cancel()
				if !loaded {
					s.drainAfterLocked(machine, id, relayRetryGap)
					b.mu.Unlock()
					return
				}
			}
			delete(b.stuck, id)
			delete(b.failedAt, id)
			delete(b.roleChange, id)
			delete(b.placeholderWait, id)
			if (err == nil && !stale && !keep) || landed {
				delete(b.msgFailedAt, id)
				delete(b.msgBackoff, id)
				delete(b.permanentFails, relayMsgID(id, msg))
				b.setup.Clear(id)
				if next, cleared := supervisequeue.ClearSetupNotice(b.st.SetupNotified, id); cleared {
					b.st.SetupNotified = next
					if !leaves {
						s.saveRelayBestEffortLocked()
					}
				}
			}
			if err != nil && !keep && !leaves && failure != relayFailedInDoubt {
				now := b.clock()
				b.failedAt[id] = now
				b.recordMsgFailedLocked(id, msg, now)
				if failure == relayFailedSetup {
					setupWait, notify := s.recordSetupFailureLocked(machine, id, err, now)
					if retry < setupWait {
						retry = setupWait
					}
					if notify != nil {
						prevThen := then
						then = func(ctx context.Context) {
							if prevThen != nil {
								prevThen(ctx)
							}
							notify(ctx)
						}
					}
				}
				if permBackoff > 0 {
					b.recordMsgBackoffLocked(id, msg, permBackoff)
				}
				if placeholder {
					if b.placeholderWait == nil {
						b.placeholderWait = map[string]bool{}
					}
					b.placeholderWait[id] = true
					if deferGone && retry == 0 {
						retry = relayRetryGap
					}
				}
				if roleChangeBusy(err) {
					// If this try's own list already showed background work, the next all-idle list is its completion
					// event. Otherwise one active list must be seen first; absent that, relayRetryGap is the fallback.
					b.roleChange[id] = background
				}
			}
			taken := false
			var replay []superviseSignal
			if leaves {
				beforeRetirement := cloneRelayState(b.st)
				queuedBefore := len(b.st.Queue[id])
				replay = s.takeRelayHeadLocked(id, msg, !landed && !refused && !suppressed && !confirmExhausted)
				taken = len(b.st.Queue[id]) < queuedBefore
				if taken {
					if saveErr := s.saveRelayLocked(); saveErr != nil {
						// A lost commit reply is ambiguous. Reload before selecting again; never announce a durable removal.
						b.st = beforeRetirement
						b.loaded = false
						taken, replay = false, nil
						s.drainAfterLocked(machine, id, relayWriteBackoff)
					} else if slices.ContainsFunc(b.st.Queue[id], func(m relayMsg) bool { return relayMsgID(id, m) == relayMsgID(id, msg) }) {
						// CAS replay preserved a concurrently changed content generation under the same delivery identity.
						taken, replay = false, nil
						s.logf("relay to %s: head changed during retirement save; reselecting after %s", short(id), relayWriteBackoff)
						s.drainAfterLocked(machine, id, relayWriteBackoff)
					} else {
						s.logf("relay to %s: queue head retired and saved", short(id))
					}
				} else if len(b.st.Queue[id]) > 0 {
					// Another writer replaced the head while this send was outside the lock. The current head still needs
					// its own delivery decision; this copy neither acknowledges it nor records a delivered receipt.
					s.logf("relay to %s: head changed before retirement; reselecting after %s", short(id), relayWriteBackoff)
					s.drainAfterLocked(machine, id, relayWriteBackoff)
				}
			} else {
				if q := b.st.Queue[id]; len(q) > 0 && sameRelayValue(q[0], original) && !sameRelayValue(q[0], msg) {
					q[0] = msg
					s.saveRelayBestEffortLocked()
				}
				if !compactDeferred {
					b.stuck[id] = msg // the next drain takes another one first (pickLocked)
				}
			}
			if retry > 0 {
				s.drainAfterLocked(machine, id, retry)
			} else if err != nil && !keep && !leaves && !refused && failure != relayFailedInDoubt && relayRetryGap > 0 {
				s.drainAfterLocked(machine, id, relayRetryGap)
			}
			moreQueued := len(b.st.Queue[id]) > 0
			headGone := taken || (stale && !slices.ContainsFunc(b.st.Queue[id], func(m relayMsg) bool { return relayMsgID(id, m) == relayMsgID(id, msg) }))
			b.mu.Unlock()
			if compactTracked && !s.mainAutoCompactInFlight(machine, id) {
				s.drainAfter(machine, id, 0)
			}
			if len(replay) > 0 {
				s.restoreDigest(replay, time.Time{}, time.Time{})
			}
			if taken && !stale && err == nil {
				s.availability().AvailQueueDelivered(machine, id, relayKind(msg), msg.QueuedAt, msg.Depth, time.Now())
			}
			if headGone && (stale || confirmExhausted || refused || (err != nil && failure == relayFailedGone)) && msg.holdsSupervisionTurn() {
				s.dropPendingSupervisionHold(context.Background(), id, relayMsgID(id, msg))
			}
			if headGone {
				s.publish(context.Background()) // it no longer shows waiting
			}
			if (confirmExhausted || stale && msg.Tool == superviseTool) && headGone {
				s.schedulePendingSupervision() // unblock supervision signals that waited behind the retired head
			}
			if suppressed {
				s.logf("relay to %s: supervision message suppressed, automatic supervision messages are off", short(id))
			}
			if then != nil {
				then(context.Background())
			}
			if stale || refused && !stays || (taken && err == nil && moreQueued && turnEndedDuringDrain) {
				if list, err := s.sessions(context.Background(), machine); err == nil {
					s.drainRelays(machine, list) // a message queued behind the stale, refused, or already-finished turn is due as well
				}
			} else if !keep && err != nil && !refused { // relayRefused logged a refusal
				s.logf("relay to %s: %v", short(id), err)
			}
		}(next.id, next.background, next.placeholder)
	}
}

// drainIfIdle rechecks conversation id on machine after queueing a relay when the caller saw it working or starting:
// if its turn finished between the initial status read and queueRelay, the session-list update already ran against an
// empty queue, so drain immediately instead of stranding the message on an idle conversation.
func (s *Service) drainIfIdle(ctx context.Context, machine, id string) {
	if machine == "" || id == "" {
		return
	}
	if c, ok := s.session(ctx, machine, id); ok && c.Status != proto.StatusWorking && !c.Starting {
		s.ownerRoundsSeen([]proto.Session{c}) // an observed idle boundary also releases a missed owner-turn end
		s.drainRelays(machine, []proto.Session{c})
	}
}

func (s *Service) recordSetupFailureLocked(machine, id string, err error, now time.Time) (time.Duration, func(context.Context)) {
	code, _ := relayErrCode(err)
	b := &s.relays
	wait := b.setup.Record(id, machine, code, relayRetryGap, relaySetupBackoffMax, now)
	if !s.relayLocked(context.Background()) {
		return wait, nil
	}
	next, newly := supervisequeue.MarkSetupNotice(b.st.SetupNotified, id, code)
	if !newly {
		return wait, nil
	}
	b.st.SetupNotified = next
	s.saveRelayBestEffortLocked()
	return wait, func(ctx context.Context) { s.reportRelaySetupHeld(ctx, machine, id, code, err) }
}

func (s *Service) scheduleQueuedRetry(machine, id string, err error) {
	if machine == "" || id == "" || err == nil {
		return
	}
	if relayFailureOf(err) == relayFailedSetup {
		b := &s.relays
		b.mu.Lock()
		now := b.clock()
		wait, notify := s.recordSetupFailureLocked(machine, id, err, now)
		if b.failedAt != nil {
			b.failedAt[id] = now
		}
		if wait > 0 {
			s.drainAfterLocked(machine, id, wait)
		}
		b.mu.Unlock()
		if notify != nil {
			go notify(context.Background())
		}
		return
	}
	if relayRetryGap > 0 {
		s.drainAfter(machine, id, relayRetryGap)
	}
}

func (s *Service) resumeSetupRelays(ctx context.Context, machine, sid string, clearNotice bool) {
	b := &s.relays
	b.mu.Lock()
	if !clearNotice && b.setup.Len() == 0 {
		b.mu.Unlock()
		return
	}
	match := func(conv, recordedMachine string) bool {
		if sid != "" {
			return conv == sid
		}
		return machine == "" || recordedMachine == "" || s.sameMachine(recordedMachine, machine)
	}
	convs, machines := b.setup.ClearMatching(match)
	if clearNotice && s.relayLocked(ctx) && len(b.st.SetupNotified) > 0 {
		changed := false
		for _, conv := range slices.Collect(maps.Keys(b.st.SetupNotified)) {
			if match(conv, "") {
				var c bool
				b.st.SetupNotified, c = supervisequeue.ClearSetupNotice(b.st.SetupNotified, conv)
				changed = changed || c
			}
		}
		if changed {
			s.saveRelayBestEffortLocked()
		}
	}
	type wakeTarget struct{ id, machine string }
	var wake []wakeTarget
	for i, id := range convs {
		b.clearRetryLocked(id)
		if b.loaded && len(b.st.Queue[id]) > 0 && !b.draining[id] {
			wake = append(wake, wakeTarget{id: id, machine: machines[i]})
		}
	}
	b.mu.Unlock()
	for _, w := range wake {
		if m := cmp.Or(w.machine, s.conversationMachine(ctx, w.id, ""), s.settings(ctx).MachineID); m != "" {
			s.drainAfter(m, w.id, 0)
		}
	}
}

// --- the tools (definitions in prompts/mcp/assistant) ---

// assistantConversation finds an assistant conversation by full id or prefix on the assistant's machine.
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

func (s *Service) lookupConversationOnMachines(ctx context.Context, machines []string, id string, allow func(proto.Session) bool) (proto.Session, error) {
	if len(machines) == 0 {
		return proto.Session{}, errors.New("the assistant's machine is not configured")
	}
	primary, err := s.sessions(ctx, machines[0])
	if errors.Is(err, ErrNoDevice) {
		return proto.Session{}, errors.New("the assistant's machine is not configured")
	}
	if err != nil {
		return proto.Session{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return proto.Session{}, errors.New("id is required")
	}
	seen := map[[2]string]bool{}
	var found []proto.Session
	scan := func(machine string, list []proto.Session) (proto.Session, bool) {
		for _, c := range list {
			mid := cmp.Or(c.MachineID, machine)
			key := [2]string{s.canonical(mid), c.SessionID}
			if seen[key] {
				continue
			}
			seen[key] = true
			if !c.Assistant || allow != nil && !allow(c) {
				continue
			}
			c.MachineID = mid
			if c.SessionID == id {
				return c, true
			}
			if len(id) >= 8 && strings.HasPrefix(c.SessionID, id) {
				found = append(found, c)
			}
		}
		return proto.Session{}, false
	}
	if c, ok := scan(machines[0], primary); ok {
		return c, nil
	}
	for _, m := range machines[1:] {
		extra, err := s.sessions(ctx, m)
		if err != nil {
			continue
		}
		if c, ok := scan(m, extra); ok {
			return c, nil
		}
	}
	found = s.dedupeAssistantConversations(s.settings(ctx), found)
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return proto.Session{}, fmt.Errorf("no conversation %q (conversations_list has the ids)", id)
	}
	return proto.Session{}, fmt.Errorf("%q is the start of %d conversations: give more of the id", id, len(found))
}

func (s *Service) conversations(ctx context.Context, withArchived bool, space string) ([]proto.Session, string) {
	return s.conversationsInScope(ctx, withArchived, space, spaceprofileadapt.DefaultScope(space))
}

// conversationsInScope lists the assistant's conversations matched by scope for callerSpace across this manager's
// computers, excluding spaces denied to cross-space readers (DenyMainRead).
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
			if s.crossSpaceDenied(ctx, callerSpace, targetSpace) || !listScopeIncludes(scope, targetSpace) {
				continue
			}
			c.MachineID = cmp.Or(c.MachineID, machine)
			list = append(list, c)
		}
	}
	return s.dedupeAssistantConversations(here, list), here.Main
}

func listScopeIncludes(scope spaceprofile.ListScope, raw string) bool {
	slug, f := kitoutcome.Unpack(spaceprofileadapt.SlugOf(raw))
	return f == nil && scope.Includes(slug)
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
	// Not named yet: the node's title is then the directory's name ("assistant") or Claude Code's default.
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return "新对话"
}

func (s *Service) toolConversationsList(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Query           string `json:"query"`
		Tag             string `json:"tag"`
		IncludeArchived bool   `json:"include_archived"`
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
	list, main := s.conversationsInScope(ctx, a.IncludeArchived, callerSpace, scope)
	sort.SliceStable(list, func(i, j int) bool { return list[i].UpdatedAt.After(list[j].UpdatedAt) })
	q := strings.ToLower(strings.TrimSpace(a.Query))
	tag := strings.TrimSpace(a.Tag)
	loc := s.location(ctx)
	var b strings.Builder
	n := 0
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
		}
		if c.Archived {
			marks = append(marks, "archived")
		}
		if c.Agent == "codex" {
			marks = append(marks, "codex")
		}
		if sp := spaceOf(c); sp != callerSpace {
			marks = append(marks, "space:"+cmp.Or(sp, "main"))
		}
		fmt.Fprintf(&b, "- %s 「%s」", c.SessionID, name)
		if len(marks) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(marks, ", "))
		}
		if c.Tags != nil && len(*c.Tags) > 0 {
			fmt.Fprintf(&b, " · tags: %s", strings.Join(*c.Tags, ", "))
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
		ID    string `json:"id"`
		Turns int    `json:"turns"`
		transcriptReadOptions
	}
	_ = json.Unmarshal(args, &a)
	if _, err := textfmt.NormalizeTranscriptMode(a.Mode); err != nil {
		return "", err
	}
	c, err := s.accessibleConversation(ctx, self, a.ID)
	if err != nil {
		return "", err
	}
	if a.Turns <= 0 {
		a.Turns = 2
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, c.MachineID, DeviceSessionItems, map[string]any{"session_id": c.SessionID, "turns": min(a.Turns, 10)}, &res); err != nil {
		return "", err
	}
	head := fmt.Sprintf("「%s」 %s (%s)", conversationName(c, s.settings(ctx).Main), c.SessionID, stateNames[c.State])
	return readTranscriptText(ctx, head, sessionLink(s.webBase(ctx), c.MachineID, c.SessionID, true), res.Items, a.transcriptReadOptions), nil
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
	if s.isLeader(ctx, c.SessionID) {
		if d := s.directionOf(c.SessionID); d != nil && d.NameBy == directionByUser && !a.UserAsked {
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
	by, started := s.titleOf(c.SessionID)
	if by == titleByUser && !a.UserAsked {
		return "", fmt.Errorf("the user named this conversation 「%s」 themselves: rename it only when they ask you to, and then pass user_asked", c.Title)
	}
	if started.IsZero() { // started before titles were kept: today's day is the best guess
		started = time.Now()
	}
	title := titleDay(started, s.location(ctx)) + " | " + a.Kind + " | " + topic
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
			if id := strings.TrimSpace(a.ID); s.isArchived(id) {
				callerSpace, _ := s.knownSpace(ctx, self)
				if !s.crossSpaceDenied(ctx, callerSpace, s.notedSpaces(ctx, []string{id})[id]) {
					_, err := s.setArchived(ctx, s.settings(ctx).MachineID, id, false, titleByAssistant)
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
	changed, err := s.setArchived(ctx, c.MachineID, c.SessionID, on, titleByAssistant)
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
	// behind it.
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
	var preset models.ModelTier
	var tierChoice models.TierPick
	a.Tier = strings.TrimSpace(a.Tier)
	if a.Tier != "" {
		// Pick the tier's candidate for the computer where the conversation will start.
		tierChoice, err = s.models().PickTierCandidate(ctx, a.Tier, models.TierFacts{Machine: cmp.Or(targetMachine, s.settings(ctx).MachineID)})
		if err != nil {
			return "", err
		}
		preset = tierChoice.Tier
	}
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
	event := s.relaySystemEvent(sctx, relayMsgID(relayNewKey, msg), msg)
	c, err := s.startSystemEvent(sctx, targetMachine, event, func(machine, body string) (proto.Session, error) {
		delivery := msg
		delivery.Text = body
		return s.startSignedIn(sctx, StartParams{Text: prompts.MessageSourceText(relayText(delivery, words), msg.source()), MachineID: machine, Space: space, Origin: OriginSpawned, OriginRef: self,
			Launcher: preset.Launcher, Model: preset.Model, Effort: preset.Effort, RequireLauncher: a.Tier != ""})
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
	note := quoteNote(quote)
	lang := s.lang(ctx)
	if a.Tier != "" {
		run := models.ModelTier{Launcher: c.Launcher, Model: c.Model, Effort: c.Effort}
		note += " " + i18n.T(lang, "assistant-conversations.started_on", i18n.Args{"run": run.Runs()})
		row := models.ModelRoutingOf(tierChoice, c.MachineID)
		row.SessionID = c.SessionID
		s.models().RecordModelRouting(ctx, row)
		pick := models.ModelPick{MachineID: c.MachineID, Launcher: preset.Launcher, Model: preset.Model, Effort: preset.Effort, At: time.Now().UTC()}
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
	return fmt.Sprintf("Started conversation %s; it is working on the message now and is named after its first turn. It shows up in the app's sidebar.%s", c.SessionID, note), nil
}

func (s *Service) toolConversationSend(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		ID     string `json:"id"`
		Text   string `json:"text"`
		Quote  string `json:"quote"`
		Wake   *bool  `json:"wake"`
		WakeBy string `json:"wake_by"`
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
	c, err := s.accessibleConversation(ctx, self, a.ID)
	if err != nil {
		return "", err
	}
	side, fromSide := ctx.Value(asideCallerKey{}).(asideCallerRef)
	toSource := fromSide && side.source == self && side.source == c.SessionID && side.session != self
	if c.SessionID == self && !toSource {
		return "", errors.New("that is this conversation: you can't send a message to yourself")
	}
	if s.isAside(ctx, c.SessionID) {
		return "", errors.New("that conversation is a read-only side chat: it takes messages only from the owner")
	}
	if c.LogicalPlaceholder && !s.isZeroTurnPlaceholderConversation(ctx, c.MachineID, c.SessionID) {
		// Its active physical segment is gone. Keep the durable conversation readable, but never manufacture a new execution segment or queue a message for an identity that no longer exists.
		return "", logicalRefusal(ctx, "unavailable")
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
	if mode == keptwatch.WakeNever {
		n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: time.Now().UTC(), NoWake: true})
		if !ok {
			return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
		}
		s.spawnReported(self, c.SessionID) // a quiet report still answers the conversation that opened this one
		s.publish(ctx)                     // the receiver shows it waiting above its composer
		return fmt.Sprintf("Kept for %q without waking it (%d kept there): it goes in with the next message that conversation gets for anything else. No reply will come from it; no need to send it again.",
			conversationName(c, s.settings(ctx).Main), n), nil
	}
	if mode == keptwatch.WakeByDeadline {
		now := time.Now().UTC() // quiet deadline: kept DeferredWake+WakeAt with a durable wait; natural wake cancels it
		n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: now, DeferredWake: true, WakeAt: wakeAt})
		if !ok {
			return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
		}
		s.scheduleDeferredWake(ctx, self, c.SessionID, c.MachineID, wakeAt, now)
		s.spawnReported(self, c.SessionID)
		s.publish(ctx)
		return keptwatch.KeptDeadlineAnswer(conversationName(c, s.settings(ctx).Main), n, wakeAt, s.location(ctx), now), nil
	}
	fanoutChecked, fanoutAccepted := false, false
	var fanoutPrev time.Time
	var fanoutHadPrev bool
	fanoutAt := time.Now()
	if strings.TrimSpace(a.Quote) == "" {
		admitted, prev, hadPrev := s.admitFanout(ctx, self, c.SessionID, fanoutAt)
		if !admitted {
			n, ok := s.keepRelayLater(c.SessionID, relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, At: fanoutAt.UTC(), DeferredWake: true})
			if !ok {
				return "", errors.New("not kept: the relay state could not be read or saved; try again shortly")
			}
			due := s.scheduleDeferredWake(ctx, self, c.SessionID, c.MachineID, time.Time{}, fanoutAt)
			s.spawnReported(self, c.SessionID)
			s.publish(ctx)
			return keptwatch.KeptAnswer(conversationName(c, s.settings(ctx).Main), n, due.Sub(fanoutAt)), nil
		}
		fanoutChecked, fanoutPrev, fanoutHadPrev = true, prev, hadPrev
		defer func() {
			if fanoutChecked && !fanoutAccepted {
				s.sendFanout.Restore(self, c.SessionID, fanoutPrev, fanoutHadPrev, fanoutAt)
			}
		}()
	}
	quote, err := s.resolveQuote(ctx, self, a.Quote) // before relayAllowed: a refused quote uses up no rate
	if err != nil {
		return "", err
	}
	route := s.relayRouteFor(ctx, self)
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
	msg := relayMsg{From: self, FromTitle: from, Tool: "conversation_send", Text: a.Text, Hop: hop, Answer: answer, At: time.Now().UTC(), Quote: quote}
	if !adm.due.IsZero() {
		msg.Due = adm.due.UTC()
	}
	if quote != nil {
		s.keepQuote(ctx, self, *quote) // before it goes in: the receiver may hand out work in the turn it starts
	}
	name := conversationName(c, s.settings(ctx).Main)
	var forget, release func()
	msg.Handover, forget = s.handoverFor(ctx, self, c.SessionID, name, quote)
	defer forget()
	msg.Answers, release = s.handoverToAnswer(self, c.SessionID)
	defer release()
	back := quoteNote(quote)
	if s.unarchiveOnSend(c.MachineID, c.SessionID) {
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
		return fmt.Sprintf("Queued for %q: %d %s in the last %d minutes already (at most %d). It goes in at about %s (in %d min), once, after what waits before it (%d waiting); no need to send it again.%s",
			name, adm.count, adm.what, int(relayWindow.Minutes()), adm.limit, at.Format("15:04"), int(math.Ceil(time.Until(msg.Due).Minutes())), n, back), nil
	}
	if running := c.Status == proto.StatusWorking || c.Starting; running || s.relayWaits(c.SessionID, msg) || s.directionClearInProgress(ctx, c.MachineID, c.SessionID) {
		n := s.queueRelay(c.SessionID, msg)
		if n > 0 {
			fanoutAccepted = true
			s.spawnReported(self, c.SessionID) // a conversation conversation_new opened reports back (spawned.go)
			// X7/G22: hold the cross-conversation message for the receiver's next in-turn tool block; the durable queue is the end-of-turn fallback.
			s.holdConversationInTurn(ctx, c.SessionID, msg)
		}
		s.publish(ctx) // the receiver shows it waiting above its composer
		if running {
			if n > 0 {
				s.drainIfIdle(ctx, c.MachineID, c.SessionID)
			}
			return fmt.Sprintf("%q is running: the message is queued (%d waiting) and goes in when its current turn ends.%s", name, n, back), nil
		}
		s.drainRelays(c.MachineID, []proto.Session{c}) // what may go goes; the rest when the hold for the user ends
		return fmt.Sprintf("%q has messages waiting, or the user is talking in it: the message is queued (%d waiting) and goes in after them.%s", name, n, back), nil
	}
	if err := s.tryDirectRelay(ctx, c.MachineID, c.SessionID, &msg); err != nil {
		if f := relayFailureOf(err); f != relayFailedInDoubt && f != relayFailedNotNow {
			// Back to the sender, nothing queued: a refusal for good, a conversation that is gone, a setup the owner fixes, the manager's own refusal (its model or connection gone, a pick that cannot be read), and, until #11393's decision 1 says otherwise, a conversation at work or away (relayFailedBusy). Fail closed.
			return "", err
		}
		// It could not take the message now (it did not start, its computer is away, the answer did not come): kept in its queue and tried again, under the same once_id, until it goes in (#10194). Never dropped.
		b := &s.relays
		b.mu.Lock()
		if b.failedAt != nil && !relayInDoubt(err) {
			now := time.Now()
			b.failedAt[c.SessionID] = now
			b.recordMsgFailedLocked(c.SessionID, msg, now)
		}
		b.mu.Unlock()
		n := s.queueRelay(c.SessionID, msg)
		if n == 0 {
			return "", err
		}
		fanoutAccepted = true
		s.spawnReported(self, c.SessionID)
		s.publish(ctx)
		s.drainAfter(c.MachineID, c.SessionID, relayRetryGap)
		return fmt.Sprintf("%q could not take the message now (%v): it is queued (%d waiting) and goes in once it can.%s", name, err, n, back), nil
	}
	fanoutAccepted = true
	s.spawnReported(self, c.SessionID)
	return fmt.Sprintf("Sent to 「%s」 (%s).%s", name, c.SessionID, back), nil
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

func (s *Service) hasNonPreemptibleQueuedRelay(id string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining[id] {
		return true
	}
	if !s.relayLocked(context.Background()) {
		return false
	}
	for _, msg := range b.st.Queue[id] {
		if !isMainAutoCompactPreemptibleRelay(msg, true) {
			return true
		}
	}
	return false
}

// selfSpace is the space of conversation self ("" the assistant's own, and for a caller that is no conversation), and
// whether it could be told (the assistant's machine lists it or attests its launch directory).
func (s *Service) selfSpace(ctx context.Context, self string) (string, bool) {
	if self == "" {
		return "", true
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
	return targetSpace != "" && targetSpace != callerSpace && s.trackPolicy(ctx, targetSpace).DenyMainRead
}

func (s *Service) confirmOutboundOrErr(ctx context.Context, machine, self, targetMachine, targetSession, tool, text, summary string, args json.RawMessage, nothing string) error {
	ok, outcome, err := s.confirmOutboundTo(ctx, machine, self, targetMachine, targetSession, false, tool, text, summary, args)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(outboundNotDone(outcome, "The user declined on the phone: "+nothing+".", nothing))
	}
	return nil
}

func (s *Service) confirmCrossSpaceMutation(ctx context.Context, self string, target proto.Session, tool, text, summary string, args json.RawMessage, nothing string) error {
	if callerSpace, _ := s.knownSpace(ctx, self); spaceOf(target) == callerSpace {
		return nil
	}
	return s.confirmOutboundOrErr(ctx, "", self, target.MachineID, target.SessionID, tool, text, summary, args, nothing)
}

func (s *Service) accessibleConversation(ctx context.Context, self, id string) (proto.Session, error) {
	return s.accessibleConversationOnMachine(ctx, "", self, id)
}

func (s *Service) accessibleConversationOnMachine(ctx context.Context, machine, self, id string) (proto.Session, error) {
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
	return s.lookupConversationOnMachines(ctx, machines, id, func(c proto.Session) bool { return !s.crossSpaceDenied(ctx, callerSpace, spaceOf(c)) })
}
