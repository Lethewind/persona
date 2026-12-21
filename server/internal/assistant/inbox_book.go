package assistant

import (
	"cmp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// inboxBook is the inbox's state.
type inboxBook struct {
	timings               inboxreconcile.Sessions
	lang                  func() i18n.Lang // the user's language, for the reasons it writes on items (nil: the default)
	larkAccount           int              // lark.account (InboxConfig.LarkAccount); zero is primary account 1
	mu                    sync.Mutex
	items                 map[string]*InboxItem
	once                  sync.Once
	loadMu                sync.Mutex              // one load at a time
	loaded                atomic.Bool             // what the database keeps was read: until then nothing is taken or written
	running               sync.Mutex              // one collection applied at a time
	saving                sync.Mutex              // snapshots and writes in the same order
	needsYouMu            sync.Mutex              // guards needsYou
	needsYou              inboxTeller             // the "Needs you" count's teller (tellInboxNeedsYou)
	scopes                inboxScopeCache         // the extensions' scopes and what each covers, as last read (inbox_scope.go)
	mark                  map[string]uint64       // bumped on each user parent/done mutation of an id, under mu: a rollback's identity check
	filing                map[string]*inboxFiling // pending filing ownership, independent of an unrelated parent change
	epoch                 string                  // the hub's run and its last round applied (InboxRound.Epoch, Seq), under running
	seq                   uint64
	triaging              sync.Mutex          // one triage pass at a time (inbox_triage.go)
	titling               sync.WaitGroup      // merged rows' titles being written (inbox_merge_title.go; tests wait for it)
	handing               sync.Mutex          // one judge / agent pass at a time (inbox_agent.go)
	handAgain             atomic.Bool         // a pass is asked for: the goroutine holding handing runs it (handInbox)
	passHook              func()              // tests: runs as each pass starts
	waitHook              func()              // tests: replaces the poll sleep while suggestFrom waits for startup
	workbenchDraftHook    func()              // tests: runs after Workbench generation and before its card item is reloaded
	onDemandDraftSaveHook func()              // tests: runs after an on-demand draft save attempt, before its failure tombstone
	translating           sync.Mutex          // one translation pass at a time (inboxtranslate_wire.go)
	replies               sync.Map            // item id -> *inboxReply: replies to one item, one at a time (inbox_triage.go)
	handingOff            sync.Map            // item id -> *sync.Mutex: hand-offs of one item, one at a time (inbox_handoff.go)
	botHandoff            sync.Mutex          // one pass forwarding explicit owner bot mentions to the main conversation
	telling               sync.Map            // item id -> *sync.Mutex: deliveries to one item's conversation, one at a time (deliverNotes)
	watchWakes            sync.Map            // session id -> externalWatchWakeMark: active same-chat or dedicated external watch wake (inbox_external_watch.go)
	snapshots             inboxview.Snapshots // the lists answered with a cursor, for GET /api/v1/inbox?since (inbox_delta.go)
	mutes                 []InboxMute
	mutesMu               sync.Mutex // one read-change-save of the kept mutes at a time
	policies              []InboxPolicy
	policiesMu            sync.Mutex // one read-change-save of the kept policies at a time (inbox_policies.go)
	extRuleVis            inboxcontext.RuleVisSnapshot
	folderCfg             InboxFolderConfig
	folderCfgMu           sync.Mutex // one read-change-save of the folder settings at a time (inbox_folders.go)
	foldering             sync.Mutex // one folder pass at a time
	cardSends             cardLocks  // a message card's id → the lock its "Send" holds (sendFromCard)
	// translation is the translation component (internal/assistant/inboxtranslate), with the translations made and the
	// replies being translated: inboxtranslate() reads it and makes it at its first use (inboxtranslate_wire.go).
	translation atomic.Pointer[inboxtranslate.Component]

	// What the rounds and the hub's settings said of the sources (under srcMu, which is taken after mu when both
	// are): the plugins' connectors (their new items are triaged before they enter; InboxConfig.Extensions names them
	// from the start), the built-in ones a round read, how they describe their kinds, every connector's name.
	srcMu      sync.RWMutex
	extensions map[string]bool
	builtin    map[string]bool
	kinds      map[string]string // "<connector>/<kind>" → words
	names      map[string]string
	vias       map[string]inboxVia // a subscription's, by its id (#6222)

	// admitting is one triage of a round's new plugin items at a time (admitInbox): a round meanwhile does not start
	// them again.
	admitting sync.Mutex
	batch     *inboxBatch          // while a collection runs: the items it starts, which enter once triaged
	held      map[string]inboxHeld // by source: the new items its last collection held back (inbox_admit.go)
	// readErrs: the sources the last round could not read, by id, as a short code (assistantwire.ReadFailed…): the
	// apps say which one is behind (InboxTriage.Sources). mailReadErrs: the same of the mail accounts the last mail
	// round could not read, by account id, after the transient-failure grace rounds. Memory only.
	readErrs         map[string]string
	mailReadErrs     map[string]assistantwire.InboxMailFailed
	mailReadFailures map[string]int // consecutive failed mail rounds, capped at mailNoticeFailures
	grouping         inboxGrouping  // the batches being related to events (inbox_group.go)
	// mailAsked: when the mail of an open mail item off its account's page was last looked up (inbox_mail_off_page.go),
	// by item id, under mu: the lookups take the longest unasked first. Memory only.
	mailAsked map[string]time.Time
	// retriaged: the stale "Needs you" items sorted again this run (retriageStale), tried once each. settling: one
	// handled-elsewhere pass at a time; settleAsked: when each item was last looked at by one (inbox_settle.go). Memory
	// only, under mu.
	retriaged     map[string]bool
	settling      sync.Mutex
	settleAsked   map[string]time.Time
	settleSeen    map[string]string // the newest later position the settle model said "open" to, by item
	settleNoGroup map[string]bool   // connector ids known to lack group.tool / messages_around support
	settleGrouped map[string]bool   // connector ids last seen with Group capability enabled
	settlePass    time.Time         // when the last handled-elsewhere pass started
	// pace: when the triage model may be asked again (triagepace): cooldowns, the rule-tiered retries, failed asks.
	pace triagepace.Book
	// mailBaselines: by mail folder key, the baseline, UIDVALIDITY and generation (inbox_mail.go mailBaseline),
	// stored (inboxMailBaselinesKey) when dirty. Under mu.
	mailBaselines      map[string]uint32
	mailBaselinesDirty bool

	cfgMu    sync.Mutex
	cfg      assistantwire.InboxConfig // the hub's (InboxConfigMethod), as last read
	cfgAt    time.Time
	cfgEpoch uint64 // Only a settings notification fences an outstanding fresh read.

	purgedAt time.Time // the last purge of the done items past inboxKeepHistory (purgeInboxHistory), under mu

	listMemo      inboxListMemo              // each listed item's JSON for GET /api/v1/inbox, under mu (inbox_list_memo.go)
	taskLinkCache taskapp.InboxTaskLinkCache // parsed item references for task routing, under mu

	// Scoped routing receives source arrivals under mu and wakes the outbox worker after persistence.
	externalCapture bool
	externalTriage  externalInboxTriager
	externalWake    chan struct{}

	// Deterministic PR/Issue to-do auto-forwarding state (inbox_forward.go).
	forwarding         sync.Mutex
	forwardAgain       atomic.Bool
	forwardStoreMu     sync.Mutex // serializes ledger DB load and save (lock order: forwardStoreMu -> forwardMu)
	forwardMu          sync.Mutex
	forwardLoaded      bool
	forwardGen         uint64
	forwardLedger      map[string]inboxTodoForwardRecord
	forwardPending     map[string]inboxTodoForwardRecord
	forwardInFlight    map[string]bool
	taskTerm           taskapp.TerminalQueue
	autoStarting       map[string]bool                  // due auto-start Agent launches in flight by item id, under mu
	debounceWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when chat debounce elapses
	autoStartWake      inboxautoagent.WakeAlarm         // single coalesced timer waking checkInboxAutoAgents for sub-minute delays
	deliveryWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when deliveryAfter backoff elapses
	activeChats        inboxautoagent.ActiveChatTracker // recent owner direct replies per chat for active-chat cooldown
	closing            inboxreconcile.Closures[*InboxItem]
	hardBrakes         inboxautoagent.HardBrakeQueue // post-commit interrupt / auto-agent stop queue & approval suppression
	sessionReuses      inboxautoagent.ChatSessionReuseTracker
	draftAgentStarting inboxcontext.DraftAgentTracker
}

// inboxVia is what the last round said a subscription reads (the connector's id and the source's name), for the AI
// twin, and the knowledge-base chat of each of its rows' threads while its knowledge base is on (#6222). Memory only:
// every round says it again before any item of it is handled.
type inboxVia struct {
	connector, source string
	chats             map[string]string
}

func (b *inboxBook) init() {
	b.once.Do(func() {
		b.items = map[string]*InboxItem{}
		b.externalWake = make(chan struct{}, 1)
		b.extensions, b.builtin, b.kinds, b.names = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]string{}
		b.vias = map[string]inboxVia{}
		b.retriaged, b.settleAsked, b.settleSeen = map[string]bool{}, map[string]time.Time{}, map[string]string{}
		b.settleNoGroup, b.settleGrouped = map[string]bool{}, map[string]bool{}
		b.autoStarting = map[string]bool{}
	})
}

// fromExtension says whether a connector (an item's source) is a plugin's, as the rounds said: its new items are
// triaged before they enter (inbox_admit.go).
func (b *inboxBook) fromExtension(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.extensions[source]
}

// builtinSource says whether a connector is one of the hub's own, as a round said. A connector's item from a source
// neither a round nor the settings named (the manager just started) has no fallback tier: never noise by default.
func (b *inboxBook) builtinSource(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.builtin[source] && !b.extensions[source]
}

// knowExtensions takes the plugins' connectors the hub's settings name (InboxConfig.Extensions).
func (b *inboxBook) knowExtensions(ids []string) {
	b.srcMu.Lock()
	defer b.srcMu.Unlock()
	for _, id := range ids {
		b.extensions[id] = true
	}
}

// kindWords is how a plugin's connector describes one of its kinds of things ("" when it does not).
func (b *inboxBook) kindWords(source, kind string) string {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.kinds[source+"/"+kind]
}

// userLang is the user's language for what b writes for people.
func (b *inboxBook) userLang() i18n.Lang {
	if b.lang == nil {
		return i18n.Default
	}
	return b.lang()
}

// byRules is an item's reason when its rules, not the model, filed it.
func (b *inboxBook) byRules() string { return i18n.T(b.userLang(), "assistant-inbox.by_rules") }

// mutedReason is an item's reason when mute name closed it.
func (b *inboxBook) mutedReason(name string) string {
	return i18n.T(b.userLang(), "assistant-inbox.muted", i18n.Args{"name": name})
}

// sourceName is an inbox source for people: Lark (Feishu), mail, a connector's name as the hub last said it.
func (b *inboxBook) sourceName(source string) string {
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	return inboxcontext.CleanSourceName(b.userLang(), source, name)
}

// drop forgets an item, under b.mu, with its reply and delivery locks: they would otherwise stay for the life of the
// hub. A delivery holding or waiting for the lock finds the item gone and stops (deliverNotes).
func (b *inboxBook) drop(id string) {
	b.closing.Finish(b.items[id], false, nil)
	delete(b.items, id)
	b.listMemo.forget(id)
	delete(b.filing, id)
	delete(b.autoStarting, id)
	b.draftAgentStarting.Drop(id)
	b.replies.Delete(id)
	b.telling.Delete(id)
	b.handingOff.Delete(id)
	b.pace.Forget(id)
}

// touched stamps a new per-id parent/done mutation generation under b.mu: a rollback checks its stamp to tell its
// own write apart from a concurrent same-valued one (two reopens, two unlinks), which value equality cannot. The item
// changed, so GET /api/v1/inbox encodes it again (inbox_list_memo.go).
func (b *inboxBook) touched(id string) uint64 {
	b.listMemo.forget(id)
	if b.mark == nil {
		b.mark = map[string]uint64{}
	}
	b.mark[id]++
	return b.mark[id]
}

// ---- helpers ----

// threadIndex is the items (and the running round's) by thread, for a collection that looks up one thread per
// thing: openFor on each scanned the whole inbox, a week of chats for each of Feishu's few hundred unread ones.
// key is the item's thread among the ones looked up, false for an item of another source; in, when set, says whether
// key(it) is thread, ok, without making the key (openFor asks it of each item filed under a thread). Under b.mu.
type threadIndex struct {
	key func(*InboxItem) (string, bool)
	in  func(it *InboxItem, thread string) bool
	by  map[string][]*InboxItem
}

func (b *inboxBook) threads(key func(*InboxItem) (string, bool)) *threadIndex {
	x := &threadIndex{key: key, by: map[string][]*InboxItem{}}
	b.each(x.file)
	return x
}

// file files an item threads meets: each comes once, so it is not looked for first, as note does.
func (x *threadIndex) file(it *InboxItem) {
	if k, ok := x.key(it); ok {
		x.by[k] = append(x.by[k], it)
	}
}

// note files it under its thread: an item added, or one whose thread may have changed. An entry under a thread it
// has left is skipped by the lookups.
func (x *threadIndex) note(it *InboxItem) {
	if k, ok := x.key(it); ok && !slices.Contains(x.by[k], it) {
		x.by[k] = append(x.by[k], it)
	}
}

// openFor finds the open item of a thread (one this round started too); done is the newest done one. A thread can
// have two open items (an older one moved back after a newer one started): the newest gathers what comes next, the
// same one every collection, so the older one does not become a copy of it (#3796).
func (x *threadIndex) openFor(thread string) (open, done *InboxItem) {
	for _, it := range x.by[thread] {
		if !x.under(it, thread) {
			continue
		}
		if it.DoneAt == nil { // a member of a merged row is collected into as any open row (inbox_merge.go)
			if open == nil || newerItem(it, open) {
				open = it
			}
		} else if done == nil || it.UpdatedAt.After(done.UpdatedAt) {
			done = it
		}
	}
	return open, done
}

// under says whether it is still filed under thread: its thread may have changed since it was.
func (x *threadIndex) under(it *InboxItem, thread string) bool {
	if x.in != nil {
		return x.in(it, thread)
	}
	k, ok := x.key(it)
	return ok && k == thread
}

// newerItem: a holds a later move than b (by its time, then its id, so a tie picks the same one every time).
func newerItem(a, b *InboxItem) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ID > b.ID
}

// each calls f for every item, and every item the running round started, under b.mu.
func (b *inboxBook) each(f func(*InboxItem)) {
	for _, it := range b.items {
		f(it)
	}
	if b.batch != nil {
		for _, it := range b.batch.items {
			f(it)
		}
	}
}

// has says whether an item (or one the running round started) has id, under b.mu.
func (b *inboxBook) has(id string) bool {
	_, ok := b.items[id]
	return ok || b.batch != nil && b.batch.items[id] != nil
}

// add keeps an item a collection starts (from: the source it came from), under b.mu. A plugin connector's, while a
// normal round runs, goes to the round's batch and enters the list once triaged (admitInbox).
// Explicit recovery saves its selected items first so the scoped triage and handoff can find them.
func (b *inboxBook) add(from string, it *InboxItem) {
	if b.batch == nil || b.batch.only != nil || !b.fromExtension(from) {
		b.publishItem(it.ID, it)
		return
	}
	b.batch.items[it.ID] = it
	b.batch.from[it.ID] = from
}

// readSource notes that the running round read a source: its held-back count is recomputed after the round.
func (b *inboxBook) readSource(id, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.batch != nil {
		b.batch.read[id] = name
	}
}

// inboxChatTitle returns the best known display title for a Lark chat feed from Inbox items, or "".
func (s *Service) inboxChatTitle(feed string) string {
	if feed == "" {
		return ""
	}
	ib := &s.inbox
	ib.mu.Lock()
	defer ib.mu.Unlock()
	for _, it := range ib.items {
		if it == nil {
			continue
		}
		if it.Lark != nil && it.Lark.FeedID == feed {
			if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
				return title
			}
		}
		if it.Connector != nil {
			for _, tag := range it.Connector.Tags {
				if tag.Key == connector.TagChat && tag.Value == feed {
					if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
						return title
					}
				}
			}
		}
	}
	return ""
}
