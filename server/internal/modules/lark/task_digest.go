package lark

import (
	"cmp"
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The digest window timing shared by the agent completion digest (#19008, agent_digest.go) and the
// Feishu-PR1 scheduled-task digest. A window stays open digestWindow from its first arrival; a card
// may be silently edited for digestRenotify before a fresh summary card is reposted (Feishu edits
// do not notify); a debounced trailing flush posts the closing summary after a burst settles.
const (
	digestWindow   = 30 * time.Minute
	digestRenotify = 10 * time.Minute
	// digestMost is how many recent entries a digest card shows; the total still counts every entry.
	digestMost = 8
	// digestMaxWindows bounds the per-conversation window map: once it reaches this many keys,
	// creating a new window reaps expired, idle (non-dirty) windows so long-running processes do not
	// retain every historical session and its up-to-8 full answers forever.
	digestMaxWindows = 64
)

// digestDriver is the rendering, transport and host side of one kind of digest window. The
// keyedCoalescer owns the window state machine and its locking/generation rules; each kind supplies
// how an entry becomes a card and how cards are posted, edited and bound to a reply target.
type digestDriver[E any] interface {
	digestNow() time.Time
	digestLater(delay time.Duration, f func())
	digestLog(format string, args ...any)
	// renderFirst renders the card for a window's first arrival (the ordinary single-result card).
	renderFirst(ctx context.Context, key string, e E) (*botcard.Card, string)
	// renderSummary renders the coalesced summary from the retained latest entries and the total.
	renderSummary(ctx context.Context, key string, entries []E, total int) (*botcard.Card, string)
	// digestPost posts the card and returns the landed message id and its msg_type
	// (botcard.TypeInteractive for a card, botcard.TypePost/TypeText when the hub degraded to a
	// fallback; "" when the type could not be read). A known non-card kind keeps later PATCHes off
	// that message id.
	digestPost(ctx context.Context, card *botcard.Card, fallback string) (messageID, kind string, err error)
	digestUpdate(ctx context.Context, messageID string, card *botcard.Card) error
	// rememberFirst/rememberSummary bind a posted card so a reply to it routes to the right conversation.
	rememberFirst(ctx context.Context, messageID, key string, e E)
	rememberSummary(ctx context.Context, messageID, key string)
	// flushContext builds the context for a trailing flush (the host base context, the send-as kind
	// and the push timeout).
	flushContext(key string) (context.Context, context.CancelFunc)
	// flushAllowed re-checks the bot switches before the trailing flush posts.
	flushAllowed(ctx context.Context) bool
}

// keyedCoalescer keeps one digest window per key: the agent stream uses one fixed key (its historical
// single window), while task digests key by machine+session so each scheduled-task conversation has
// its own editable card. Each window has its own locks, so a slow post in one key never serializes
// another key. The state machine is the #19008 one extracted verbatim from the agent digest.
type keyedCoalescer[E any] struct {
	window   time.Duration
	renotify time.Duration
	most     int
	driver   digestDriver[E]
	// dedupKey, when set, returns the stable occurrence id of an entry (the task turn's Turn id).
	// A non-empty id already seen in the current window makes a replayed arrival a no-op, so the
	// same turn retried does not count as a second result. nil (the agent stream) disables dedup.
	dedupKey func(E) string

	mu      sync.Mutex
	windows map[string]*digestWindowState[E]
}

// digestWindowState is one key's coalescing state. mu guards the fields; postMu serializes the
// network operations and is always acquired before mu (never the reverse).
type digestWindowState[E any] struct {
	mu           sync.Mutex
	postMu       sync.Mutex
	key          string
	opened       time.Time
	cardPostedAt time.Time
	total        int
	messageID    string
	// messageKind is the landed msg_type of messageID ("" unknown; botcard.TypeInteractive is an
	// editable card; botcard.TypePost/TypeText is a degraded fallback that no card PATCH can target).
	messageKind string
	// nonCard is the effective "messageID is not an editable card" gate: set from a known fallback
	// kind or a confirmed NotCard answer and cleared by a card-kind post or a successful edit. It
	// stays sticky across a replacement whose new kind is unknown, so a fallback storm cannot put a
	// replacement on every arrival.
	nonCard      bool
	entries      []E
	seen         map[string]struct{} // dedup ids already counted in this window
	dirty        bool                // holds arrivals not yet announced by a fresh post
	flushGen     uint64              // monotonic token invalidating superseded PostLater callbacks
	retryAttempt int                 // autonomous unposted-card retries already scheduled in this window
	retryPending bool                // one unposted-card retry timer is currently outstanding
}

func newKeyedCoalescer[E any](window, renotify time.Duration, most int, driver digestDriver[E]) *keyedCoalescer[E] {
	return &keyedCoalescer[E]{
		window: window, renotify: renotify, most: most, driver: driver,
		windows: map[string]*digestWindowState[E]{},
	}
}

// windowFor returns the key's window, creating it once. When the map is at the bound it first reaps
// expired idle windows.
func (c *keyedCoalescer[E]) windowFor(key string) *digestWindowState[E] {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.windows[key]
	if w == nil {
		if len(c.windows) >= digestMaxWindows {
			c.reapExpiredLocked(c.driver.digestNow())
		}
		w = &digestWindowState[E]{key: key}
		c.windows[key] = w
	}
	return w
}

// reapExpiredLocked deletes windows that have outlived the window duration and hold no unannounced
// arrival (dirty). It is called from windowFor once the map is at digestMaxWindows keys. A stale flush
// timer for a reaped key recreates an empty window that no-ops on its generation/entries checks and
// is reaped later. Caller holds c.mu.
func (c *keyedCoalescer[E]) reapExpiredLocked(now time.Time) {
	for k, w := range c.windows {
		w.mu.Lock()
		expired := !w.opened.IsZero() && now.Sub(w.opened) >= c.window && !w.dirty
		w.mu.Unlock()
		if expired {
			delete(c.windows, k)
		}
	}
}

// windowCount reports the number of live windows (tests).
func (c *keyedCoalescer[E]) windowCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.windows)
}

// windowTotal reports one key's accumulated arrival count (tests and the concurrent-safety check).
func (c *keyedCoalescer[E]) windowTotal(key string) int {
	w := c.windowFor(key)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.total
}

// Add records one result in key's window and runs the delivery decision: the first arrival posts the
// ordinary single-result card; later arrivals edit the active card while it is within renotify, and
// post a fresh summary once renotify has elapsed (or no card is tracked). An update error falls back
// to a fresh summary unless it is rate limiting (the trailing flush is armed instead) or the card is
// gone (the tracked message is forgotten first).
func (c *keyedCoalescer[E]) Add(ctx context.Context, key string, e E) {
	w := c.windowFor(key)
	w.postMu.Lock() // network posts and edits run serialized so arrivals stay ordered per window
	defer w.postMu.Unlock()
	now := c.driver.digestNow()
	w.mu.Lock()
	if w.opened.IsZero() || now.Sub(w.opened) >= c.window {
		w.opened, w.cardPostedAt, w.total, w.messageID, w.entries, w.dirty = now, time.Time{}, 0, "", nil, false
		w.messageKind, w.nonCard = "", false
		w.seen = map[string]struct{}{}
		w.retryAttempt, w.retryPending = 0, false
		w.flushGen++
	}
	// Same occurrence replayed within the window (e.g. a retried mirror of one turn): count it once.
	// The one exception is a first card whose post returned no message id: its entry is still dirty,
	// so an immediate same-turn replay must retry that full card instead of being swallowed by dedup.
	replayingFirst := false
	if c.dedupKey != nil {
		if dk := c.dedupKey(e); dk != "" {
			if w.seen == nil {
				w.seen = map[string]struct{}{}
			}
			if _, dup := w.seen[dk]; dup {
				if w.total != 1 || w.messageID != "" || !w.dirty || len(w.entries) != 1 {
					w.mu.Unlock()
					return
				}
				replayingFirst = true
			} else {
				w.seen[dk] = struct{}{}
			}
		}
	}
	if !replayingFirst {
		w.total++
		w.dirty = true
		if len(w.entries) < c.most {
			w.entries = append(w.entries, e)
		} else {
			copy(w.entries, w.entries[1:])
			w.entries[len(w.entries)-1] = e
		}
	}
	windowOpened := w.opened
	first, messageID, cardPostedAt, nonCard := w.total == 1, w.messageID, w.cardPostedAt, w.nonCard
	entries, total := cloneDigestEntries(w.entries), w.total
	w.mu.Unlock()

	// First in the window: the ordinary single-result card, so one result still reads as before.
	if first {
		if err := c.postFirst(ctx, w, key, e, windowOpened, now); err != nil {
			// TaskDigestMirror has no error return and its production caller does not redrive it.
			// Recover autonomously, while retaining same-turn replay as an immediate recovery path.
			c.armUnpostedRetry(w, key, windowOpened, err)
		}
		return
	}
	card, fallback := c.driver.renderSummary(ctx, key, entries, total)
	if messageID == "" || cardPostedAt.IsZero() || now.Sub(cardPostedAt) >= c.renotify {
		// No card recorded yet, or the current card has only been silently edited for at least
		// renotify (edits do not notify): post a fresh summary card.
		if err := c.postSummary(ctx, w, key, windowOpened, messageID, now, card, fallback, true); err != nil {
			if messageID == "" {
				c.armUnpostedRetry(w, key, windowOpened, err)
			} else if botcard.Transient(err) {
				c.armFlush(w, windowOpened, messageID)
			}
		}
		return
	}
	if nonCard {
		// The tracked message is a known text/rich-text fallback (or was proven not to be a card):
		// a card PATCH can never target it, and posting a replacement on every arrival would build a
		// chain of fallback messages. Coalesce the replacement to the debounced trailing flush, which
		// posts one fresh summary after the burst settles; a replacement that lands as a card clears
		// nonCard and normal in-place editing resumes.
		c.armFlush(w, windowOpened, messageID)
		return
	}
	if err := c.driver.digestUpdate(ctx, messageID, card); err != nil {
		c.driver.digestLog("update: %v", err)
		if botcard.RateLimited(err) {
			// Do not post a replacement under rate limiting; keep the messageID and rely on the
			// trailing flush (or a later arrival) once the burst settles.
			c.armFlush(w, windowOpened, messageID)
			return
		}
		if botcard.NotCard(err) {
			// The target is a fallback/non-card even though its kind was unknown: mark it so later
			// arrivals skip the PATCH. Replace once immediately so the new result is not delayed;
			// the replacement's landed kind decides whether further arrivals edit or debounce.
			w.mu.Lock()
			if w.opened.Equal(windowOpened) && w.messageID == messageID {
				w.nonCard = true
				if w.messageKind == "" {
					w.messageKind = botcard.TypePost // generic non-card marker until the replacement reports its kind
				}
			}
			w.mu.Unlock()
			if err := c.postSummary(ctx, w, key, windowOpened, messageID, now, card, fallback, true); err != nil {
				if botcard.Transient(err) {
					c.armFlush(w, windowOpened, messageID)
				}
			}
			return
		}
		replaceID := messageID
		if botcard.MessageGone(err) {
			// The card was withdrawn or deleted: forget it before reposting so a fallback failure
			// does not keep retrying updates against a gone message.
			w.mu.Lock()
			if w.opened.Equal(windowOpened) && w.messageID == messageID {
				w.messageID = ""
				w.cardPostedAt = time.Time{}
				w.flushGen++
			}
			w.mu.Unlock()
			replaceID = ""
		}
		// Fall back to posting a fresh summary so the result is not silently lost.
		if err := c.postSummary(ctx, w, key, windowOpened, replaceID, now, card, fallback, true); err != nil {
			if replaceID == "" {
				c.armUnpostedRetry(w, key, windowOpened, err)
			} else if botcard.Transient(err) {
				c.armFlush(w, windowOpened, replaceID)
			}
		}
		return
	}
	// The PATCH succeeded: the tracked message is an editable card again.
	w.mu.Lock()
	if w.opened.Equal(windowOpened) && w.messageID == messageID {
		w.nonCard = false
		if w.messageKind != botcard.TypeInteractive {
			w.messageKind = botcard.TypeInteractive
		}
	}
	w.mu.Unlock()
	c.driver.rememberSummary(ctx, messageID, key)
	c.armFlush(w, windowOpened, messageID)
}

// postFirst posts the ordinary full first card and tracks it on the window. An empty-ID error is
// returned for the bounded retry; an error carrying a message ID is an ambiguous successful post.
// Caller must hold w.postMu.
func (c *keyedCoalescer[E]) postFirst(ctx context.Context, w *digestWindowState[E], key string, e E, windowOpened, now time.Time) error {
	card, fallback := c.driver.renderFirst(ctx, key, e)
	mid, kind, err := c.driver.digestPost(ctx, card, fallback)
	if err != nil {
		c.driver.digestLog("first card: %v", err)
		if mid == "" {
			return err
		}
		// The card exists despite the ambiguous error. Track it so replay and timers cannot duplicate it.
	}
	w.mu.Lock()
	updated := w.opened.Equal(windowOpened) && w.messageID == ""
	if updated {
		w.messageID = mid
		setPostedKindLocked(w, kind)
		w.cardPostedAt = now
		w.dirty = false
		w.retryAttempt, w.retryPending = 0, false
		w.flushGen++
	}
	w.mu.Unlock()
	c.driver.rememberFirst(ctx, mid, key, e)
	if updated {
		c.armFlush(w, windowOpened, mid)
	}
	return nil
}

// postSummary posts a new summary card and tracks it on the window. When arm is true it also arms
// the trailing flush for the new card. Caller must hold w.postMu.
func (c *keyedCoalescer[E]) postSummary(ctx context.Context, w *digestWindowState[E], key string, windowOpened time.Time, replaceID string, now time.Time, card *botcard.Card, fallback string, arm bool) error {
	mid, kind, err := c.driver.digestPost(ctx, card, fallback)
	if err != nil {
		c.driver.digestLog("summary post: %v", err)
		if mid == "" {
			return err
		}
		// As for the first card, a returned message ID makes this an ambiguous success, not a retryable miss.
	}
	w.mu.Lock()
	updated := w.opened.Equal(windowOpened) && (w.messageID == replaceID || w.messageID == "")
	if updated {
		w.messageID = mid
		setPostedKindLocked(w, kind)
		w.cardPostedAt = now
		w.dirty = false
		w.retryAttempt, w.retryPending = 0, false
		w.flushGen++
	}
	w.mu.Unlock()
	c.driver.rememberSummary(ctx, mid, key)
	if updated && arm {
		c.armFlush(w, windowOpened, mid)
	}
	return nil
}

// armUnpostedRetry keeps at most one bounded autonomous retry outstanding for an unposted window.
// The shared flushGen fences stale callbacks; permanent failures and ambiguous/successful posts stop recovery.
// Caller must hold w.postMu.
func (c *keyedCoalescer[E]) armUnpostedRetry(w *digestWindowState[E], key string, windowOpened time.Time, err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	if !w.opened.Equal(windowOpened) || w.messageID != "" || !w.dirty || len(w.entries) == 0 {
		w.mu.Unlock()
		return
	}
	if !botcard.Transient(err) {
		w.retryAttempt, w.retryPending = 0, false
		w.flushGen++
		w.mu.Unlock()
		return
	}
	if w.retryPending || w.retryAttempt >= mirrorRetries {
		w.mu.Unlock()
		return
	}
	w.retryAttempt++
	attempt := w.retryAttempt
	w.retryPending = true
	w.flushGen++
	gen := w.flushGen
	w.mu.Unlock()
	c.driver.digestLater(mirrorRetry, func() {
		c.retryUnposted(key, windowOpened, gen, attempt)
	})
}

// retryUnposted retries the retained window after its first post failed. A single turn keeps its full
// first card; if more arrivals joined before the timer fired, the retry carries the complete summary.
// Caller does not hold locks; postMu serializes this with arrivals and trailing flushes.
func (c *keyedCoalescer[E]) retryUnposted(key string, windowOpened time.Time, gen uint64, attempt int) {
	w := c.windowFor(key)
	ctx, cancel := c.driver.flushContext(key)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	w.postMu.Lock()
	defer w.postMu.Unlock()
	w.mu.Lock()
	if w.flushGen != gen || !w.opened.Equal(windowOpened) || w.messageID != "" || !w.dirty || len(w.entries) == 0 ||
		!w.retryPending || w.retryAttempt != attempt {
		w.mu.Unlock()
		return
	}
	w.retryPending = false
	entries, total := cloneDigestEntries(w.entries), w.total
	w.mu.Unlock()
	if !c.driver.flushAllowed(ctx) {
		return
	}
	now := c.driver.digestNow()
	if total == 1 {
		if err := c.postFirst(ctx, w, key, entries[0], windowOpened, now); err != nil {
			c.armUnpostedRetry(w, key, windowOpened, err)
		}
		return
	}
	card, fallback := c.driver.renderSummary(ctx, key, entries, total)
	if err := c.postSummary(ctx, w, key, windowOpened, "", now, card, fallback, false); err != nil {
		c.armUnpostedRetry(w, key, windowOpened, err)
	}
}

// armFlush schedules a debounced trailing summary for messageID. Host.PostLater has no cancel handle,
// so each arm increments flushGen and superseded callbacks exit as no-ops. Caller must hold w.postMu.
func (c *keyedCoalescer[E]) armFlush(w *digestWindowState[E], windowOpened time.Time, messageID string) {
	if messageID == "" {
		return
	}
	w.mu.Lock()
	if !w.opened.Equal(windowOpened) || w.messageID != messageID {
		w.mu.Unlock()
		return
	}
	w.flushGen++
	gen := w.flushGen
	w.mu.Unlock()
	c.driver.digestLater(c.renotify, func() {
		c.flush(w.key, windowOpened, messageID, gen)
	})
}

// flush posts a closing summary when a burst stopped after silent edits on messageID. It does not
// re-arm a timer, avoiding periodic reposts while idle.
func (c *keyedCoalescer[E]) flush(key string, windowOpened time.Time, messageID string, gen uint64) {
	w := c.windowFor(key)
	ctx, cancel := c.driver.flushContext(key)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	w.postMu.Lock()
	defer w.postMu.Unlock()
	w.mu.Lock()
	if w.flushGen != gen || !w.opened.Equal(windowOpened) || w.messageID != messageID || !w.dirty || len(w.entries) == 0 {
		w.mu.Unlock()
		return
	}
	entries, total := cloneDigestEntries(w.entries), w.total
	w.mu.Unlock()
	if !c.driver.flushAllowed(ctx) {
		return
	}
	card, fallback := c.driver.renderSummary(ctx, key, entries, total)
	c.postSummary(ctx, w, key, windowOpened, messageID, c.driver.digestNow(), card, fallback, false)
}

func cloneDigestEntries[E any](in []E) []E {
	return append([]E(nil), in...)
}

// setPostedKindLocked records the landed msg_type of a newly tracked message. A known card clears
// the non-card gate; a known fallback type sets it. An unknown kind ("") leaves the gate as it is:
// a NotCard-confirmed fallback stays coalesced across a replacement whose type could not be read,
// while a normal card post with an unreadable type keeps the ordinary edit attempt.
// Caller holds w.mu.
func setPostedKindLocked[E any](w *digestWindowState[E], kind string) {
	w.messageKind = kind
	switch kind {
	case botcard.TypeInteractive:
		w.nonCard = false
	case "":
		// keep the existing gate
	default:
		w.nonCard = true
	}
}

// digestMessageKind reads the landed msg_type of a just-posted digest message. The hub's post
// chain knows the final type (a refused card degrades to post/text), and the message read is the
// authoritative record; an empty result means "unknown" and the PATCH/NotCard path still covers it.
func digestMessageKind(ctx context.Context, s core, messageID string) string {
	if messageID == "" {
		return ""
	}
	items, err := s.botMessages(ctx, messageID)
	if err != nil || len(items) == 0 {
		return ""
	}
	return items[0].MsgType
}

// ---- scheduled-task digest (Feishu-PR1) ----

// taskDigestKeySep separates machine and session in a task window key; IDs never contain NUL.
const taskDigestKeySep = "\x00"

// taskDigestKey is the per-conversation window identity: one digest card stream per scheduled-task
// conversation in the owner DM. Thread-delivered task mirrors bypass the coalescer and keep their
// topic path.
func taskDigestKey(to assistantwire.SessionRef) string {
	return to.MachineID + taskDigestKeySep + to.SessionID
}

// taskDigestEntry is one routine task result retained in a task window.
type taskDigestEntry struct {
	to     assistantwire.SessionRef
	label  string    // the localized task/source label (first-card header and thread title)
	head   string    // one-line row title (the turn's short question, else the label)
	text   string    // the full answer Markdown (the first card renders it whole; summary panels carry it folded)
	turnID string    // turn.Turn occurrence id, for same-turn replay dedup
	at     time.Time // arrival time (the table's machine·time cell and the metric age)
}

// TaskDigestMirror coalesces one routine scheduled-task result turn into the per-conversation digest
// window. Core has already applied feishutier.Classify and the feishu.task_digest.enabled kill
// switch; decisions, asks, P0/error/failure turns and the kill-switch-off path call Mirror instead.
// Language is resolved from the host context as the agent digest does.
func (l *Layer) TaskDigestMirror(ctx context.Context, to assistantwire.LarkMirror, turn assistantwire.LarkMirrorTurn) {
	s := l.chat()
	ctx, cancel := context.WithTimeout(s.sendAs(ctx, "task", to.MachineID, to.SessionID), pushTimeout)
	defer cancel()
	f, ready := s.feishuFeatures(ctx)
	if !ready || !f.Pushes && to.ThreadChatID == "" {
		return
	}
	// The DM digest discards group destinations and bypasses notification companions.
	if to.ThreadChatID != "" || s.noticesTaken(ctx) {
		l.Mirror(ctx, to, s.botLang(ctx), turn)
		return
	}
	label := strings.TrimSpace(oneLine(to.Label))
	entry := taskDigestEntry{
		to:     to.SessionRef,
		label:  label,
		head:   clip(cmp.Or(strings.TrimSpace(turn.Question), label), 80),
		text:   turn.Answer,
		turnID: turn.Turn,
		at:     s.h.PostNow(),
	}
	l.tasks.Add(ctx, taskDigestKey(to.SessionRef), entry)
}

// taskDigestDriver adapts the task window to the shared coalescer's driver interface.
type taskDigestDriver struct{ l *Layer }

func (d taskDigestDriver) core() core { return d.l.chat() }

func (d taskDigestDriver) digestNow() time.Time { return d.core().h.PostNow() }

func (d taskDigestDriver) digestLater(delay time.Duration, f func()) {
	d.core().h.PostLater(delay, f)
}

func (d taskDigestDriver) digestLog(format string, args ...any) {
	d.core().h.Logf("bots: task digest: "+format, args...)
}

// The first arrival uses the normal mirror layout when it fits a single editable card.
func (d taskDigestDriver) renderFirst(ctx context.Context, _ string, e taskDigestEntry) (*botcard.Card, string) {
	s := d.core()
	lang := s.botLang(ctx)
	cards := answerCards(ctx, lang, s.linkNamer(ctx), e.text, false, nil, "", nil, nil)
	if len(cards) != 1 {
		return taskDigestCard(lang, s, ctx, []taskDigestEntry{e}, 1)
	}
	s.finishMirrorCards(ctx, cards, e.to, e.label, e.text)
	return cards[0].card, cards[0].fallback
}

func (d taskDigestDriver) renderSummary(ctx context.Context, _ string, entries []taskDigestEntry, total int) (*botcard.Card, string) {
	return taskDigestCard(d.core().botLang(ctx), d.core(), ctx, entries, total)
}

func (d taskDigestDriver) digestPost(ctx context.Context, card *botcard.Card, fallback string) (string, string, error) {
	s := d.core()
	mid, err := s.botPost(ctx, "", card, fallback)
	if err != nil {
		return mid, "", err
	}
	return mid, digestMessageKind(ctx, s, mid), nil
}

func (d taskDigestDriver) digestUpdate(ctx context.Context, messageID string, card *botcard.Card) error {
	return d.core().botUpdateCard(ctx, messageID, card)
}

// rememberFirst binds the full first card to the task conversation under the task label, exactly as
// postMirror binds a per-run mirror card (so a reply continues that task).
func (d taskDigestDriver) rememberFirst(ctx context.Context, messageID, _ string, e taskDigestEntry) {
	d.core().rememberBotThread(messageID, botTarget{Kind: targetPersona, MachineID: e.to.MachineID, SessionID: e.to.SessionID}, e.label)
}

func (d taskDigestDriver) rememberSummary(ctx context.Context, messageID, key string) {
	d.rememberDigestThread(ctx, messageID, key)
}

// rememberDigestThread binds an edited/renotify digest summary card to its task conversation under
// the digest title.
func (d taskDigestDriver) rememberDigestThread(ctx context.Context, messageID, key string) {
	machine, session, _ := strings.Cut(key, taskDigestKeySep)
	s := d.core()
	s.rememberBotThread(messageID, botTarget{Kind: targetPersona, MachineID: machine, SessionID: session},
		i18n.T(s.botLang(ctx), "assistant-feishu_cards.task_digest_title"))
}

func (d taskDigestDriver) flushContext(key string) (context.Context, context.CancelFunc) {
	machine, session, _ := strings.Cut(key, taskDigestKeySep)
	s := d.core()
	base := s.h.RunCtx()
	if base == nil {
		base = context.Background()
	}
	return context.WithTimeout(s.sendAs(base, "task", machine, session), pushTimeout)
}

func (d taskDigestDriver) flushAllowed(ctx context.Context) bool {
	f, ready := d.core().feishuFeatures(ctx)
	return ready && f.Pushes
}

// taskDigestCard renders a per-conversation task digest through the Feishu-PR3a semantic
// taskResultCard: a priority-color header + tag, the metric header (total/runs/errors/age), a
// root-level native table of the latest runs (colored status options, lark_md title+deep link,
// machine·time, page_size≤10), the FULL answer in one folded panel per row (email-masked, with a
// budget-driven shorten/drop degradation) and a separated action row (a switch-to-conversation
// primary callback plus the PageBtn deep link). The coalescer uses this from the second arrival
// on; the window's first arrival keeps renderFirst's full Mirror-style answer card (F1).
func taskDigestCard(l i18n.Lang, s core, ctx context.Context, entries []taskDigestEntry, total int) (*botcard.Card, string) {
	title := i18n.T(l, "assistant-feishu_cards.task_digest_title") + " · " + strconv.Itoa(total)
	now := s.h.PostNow()

	// Every entry in one window shares the window key (machine+session), so the conversation
	// deep link and the switch callback are the same for the whole card.
	var link string
	var primary, page botcard.Button
	if len(entries) > 0 {
		first := entries[0]
		if u := digestButtonURL(s.openButton(ctx, first.to.MachineID, first.to.SessionID)); u != "" {
			link = u
			page = botcard.PageBtn(i18n.T(l, "assistant-feishu_cards.link_conversation"), u)
		}
		primary = botcard.Btn(i18n.T(l, "assistant-feishu_cards.task_result_continue"), botcard.Primary, map[string]any{
			"a": "switch", "k": targetPersona,
			"m": first.to.MachineID, "s": first.to.SessionID,
			// The callback value is part of the card JSON audited by Feishu: mask any email in
			// the task label so an address in the name cannot trigger 230028 EMAIL_ADDRESS.
			"t": clip(oneLine(maskEmails(first.label)), 30),
		})
	}

	rows := make([]taskResultEntry, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, taskResultEntry{
			level:   taskResultLevel(e.text),
			title:   e.head,
			link:    link,
			machine: e.to.MachineID,
			at:      e.at,
			answer:  e.text,
		})
	}
	return taskResultCard(taskResultInput{
		lang:    l,
		now:     now,
		title:   title,
		tag:     i18n.T(l, "assistant-feishu_cards.task_result_tag"),
		total:   total,
		entries: rows,
		primary: primary,
		page:    page,
	})
}
