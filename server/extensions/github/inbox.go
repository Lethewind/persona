package github

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// Inbox holds one account's unread work, grouped by thread or CI branch.
// Watch drives a single poller. Direct and subscription reads use Collect.
type Inbox struct {
	mu           sync.Mutex
	things       map[string]*wire.InboxThing    // by thread
	seen         map[wire.NotificationID]string // notification id -> the updated_at already read
	lastModified string                         // of the last notifications answer, for If-Modified-Since
	fullAt       time.Time                      // the last read without If-Modified-Since
	ci           map[string]*ciMeta             // CI items, by thread (inbox_ci.go)
	repos        map[string]repoMeta            // repositories' default branches (inbox_ci.go)
	marks        map[string]*readMark           // by thread: whether its thing was read on GitHub
	// epoch is the account epoch (account.go) everything above was read under: what a poll that began under
	// another one read is dropped (enter).
	epoch uint64
	// unsettled: the account changed and the hub has not asked since which of its open items are over (Settle).
	// Until it has, every open item the connector holds no thing of is the account before's. Kept across restarts
	// (accountRecord). polled: the account in use has tried to read its inbox since (poll): only then does Settle
	// close, so a thread both accounts have is held by the time the hub asks, and its item goes on as the new
	// account's instead of being closed with the new account's thing left out. left says things were retired
	// since Watch last looked.
	unsettled bool
	polled    bool
	left      bool
}

// Reset drops the previous account's rows and validators. The host restores
// unsettled from the account record or sets it when changing accounts.
func (st *Inbox) Reset(epoch uint64, unsettled bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.epoch, st.unsettled, st.polled, st.left = epoch, unsettled, false, st.left || len(st.things) > 0 || unsettled
	st.things, st.seen = map[string]*wire.InboxThing{}, map[wire.NotificationID]string{}
	st.ci, st.repos, st.marks = nil, nil, nil
	st.lastModified, st.fullAt = "", time.Time{}
}

// Unsettled says whether the hub may still hold items of the account before.
func (st *Inbox) Unsettled() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.unsettled
}

// enter locks the state for what was read under epoch; false, with the state not locked, when the connector reads
// as another account by now: what was read is not this account's and is dropped.
func (st *Inbox) enter(epoch uint64) bool {
	st.mu.Lock()
	if st.epoch != epoch {
		st.mu.Unlock()
		return false
	}
	return true
}

// Bind keeps every read and write in one poll under the same account epoch.
func (st *Inbox) Bind(ctx context.Context) (context.Context, uint64) {
	if epoch, ok := BoundEpoch(ctx); ok {
		return ctx, epoch
	}
	st.mu.Lock()
	epoch := st.epoch
	st.mu.Unlock()
	return AsEpoch(ctx, epoch), epoch
}

// TakeLeft says whether things were retired since it was last asked and the inbox is ready to settle.
func (st *Inbox) TakeLeft() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.left || (st.unsettled && !st.polled) {
		return false
	}
	st.left = false
	return true
}

// readMark is what says whether a thread's thing was read on GitHub (ApplyNotifications). It lives in memory only,
// like the things; a thread without one is never inferred read.
type readMark struct {
	// notified is the updated_at of the newest notification the thing came from. The thing's At is not always that:
	// the CI follow-up moves it to later runs GitHub sent no notification of. Zero is unknown: nothing is inferred.
	notified time.Time
	// missing counts the list reads in a row the thing was missing from while that notification would have been in
	// them (missedAgain).
	missing int
}

const (
	PollDefault       = 60 * time.Second   // when GitHub does not say (X-Poll-Interval)
	fullEvery         = 10 * time.Minute   // read everything now and then: a notification read on GitHub may not change Last-Modified
	DefaultMaxDetails = 30                 // threads read per poll; the rest wait for the next
	ForgetAfter       = 8 * 24 * time.Hour // things kept for the hub to settle its items, like its own inboxForget
	contextMoves      = 8                  // newest comments / reviews in a thing's context

	NotificationsPage    = 50 // unread notifications per page
	MaxNotificationPages = 5  // pages read per poll; past them the list is incomplete (missedAgain)
	ReadAfter            = 2  // list reads in a row a thing must be missing from to count as read on GitHub (readMark)
)

type Notification = wire.Notification
type InboxIO = wire.InboxIO
type InboxThing = wire.InboxThing

// Poller reads into the account's Inbox. The host owns the watch loop and the
// durable store. Only a saved round becomes visible to Collect.
type Poller struct {
	inbox   *Inbox
	request Request
	rules   Rules
	io      InboxIO
}

func (st *Inbox) Poller(request Request, rules Rules, hooks InboxIO) *Poller {
	return &Poller{inbox: st, request: request, rules: rules, io: hooks}
}

// Refresh requests a full list even when GitHub's validator has not changed.
func (st *Inbox) Refresh() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.fullAt = time.Time{}
}

// Last reports the in-memory cursor for this thread and account.
func (st *Inbox) Last(thread string, epoch uint64) (string, bool) {
	if !st.enter(epoch) {
		return "", false
	}
	defer st.mu.Unlock()
	t := st.things[thread]
	if t == nil {
		return "", false
	}
	return t.Last, true
}

func (st *Inbox) Replied(thread string, epoch uint64) {
	if st.enter(epoch) {
		if t := st.things[thread]; t != nil {
			t.Done = "replied"
		}
		st.mu.Unlock()
	}
}

// Poll reads the unread notifications (not at all when nothing changed: 304) and returns how long GitHub wants
// the next poll to wait and whether a thing changed. The first page decides: only it carries If-Modified-Since,
// and its Last-Modified and X-Poll-Interval are kept. A rate limit is waited out, not returned: watchOne would
// restart Watch long before GitHub takes another request.
func (c *Poller) Poll(ctx context.Context) (time.Duration, bool, error) {
	if left := c.io.PauseLeft(); left > 0 {
		return left, false, nil // GitHub asked for no requests until then (notePause)
	}
	st := c.inbox
	st.mu.Lock()
	hdr := http.Header{}
	// A thing missing from the last list read is settled by the next one: read in full, not answered with a 304.
	full := time.Since(st.fullAt) >= fullEvery || st.unsure()
	if !full && st.lastModified != "" {
		hdr.Set("If-Modified-Since", st.lastModified)
	}
	// Bind this list and every detail read to the account that supplied the validator.
	epoch := st.epoch
	st.mu.Unlock()
	ctx = AsEpoch(ctx, epoch)

	var ns []Notification
	code, h, err := c.request(ctx, http.MethodGet, notificationsPath(1), hdr, &ns)
	if errors.Is(err, ErrAccountChanged) {
		return 0, false, nil // the next poll reads as the account in use
	}
	if err != nil {
		if left := c.io.PauseLeft(); left > 0 { // a rate limit (request records it: notePause)
			return max(left, PollDefault), false, nil
		}
		return 0, false, err
	}
	wait := parsePollInterval(h.Get("X-Poll-Interval"))
	if code == http.StatusNotModified {
		if st.enter(epoch) {
			st.polled = true
			st.mu.Unlock()
		}
		return wait, false, nil
	}
	ns, complete, pageFailed := c.laterNotifications(ctx, ns)
	moved, retry := c.ApplyNotifications(ctx, ns, complete, time.Now())
	if !st.enter(epoch) {
		return 0, false, nil
	}
	if retry || pageFailed {
		// A 304 for page one would hide the unfinished work. Committed threads
		// remain visible and their stamps suppress duplicate reads on retry.
		st.fullAt = time.Time{}
	} else {
		st.polled = true
		st.lastModified = h.Get("Last-Modified")
		if full {
			st.fullAt = time.Now()
		}
	}
	st.mu.Unlock()
	// One unreadable thread must not prevent follow-up on committed CI items.
	if ctx.Err() == nil && c.FollowUpCI(ctx) {
		moved = true
	}
	return wait, moved, nil
}

func notificationsPath(page int) string {
	return fmt.Sprintf("/notifications?per_page=%d&page=%d", NotificationsPage, page)
}

func parsePollInterval(raw string) time.Duration {
	v := strings.TrimSpace(raw)
	if v == "" {
		return PollDefault
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-") {
			return time.Duration(math.MaxInt64)
		}
		return PollDefault
	}
	if secs <= 0 {
		return PollDefault
	}
	if secs > math.MaxInt64/int64(time.Second) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(secs) * time.Second
}

// isPermanentDetailError reports whether a thread-detail read failed with a
// non-retryable 4xx refusal (a deleted PR or permanently inaccessible repo).
// Transient 5xx, rate limits, timeouts, 401 and network failures stay retryable.
// The transport formats failures as "GitHub <method>: <code> <status text>".
func isPermanentDetailError(err error) bool {
	if err == nil || RateLimited(nil, err) {
		return false
	}
	_, rest, ok := strings.Cut(err.Error(), ": ")
	if !ok {
		return false
	}
	codeStr, _, _ := strings.Cut(rest, " ")
	code, parseErr := strconv.Atoi(codeStr)
	if parseErr != nil {
		return false
	}
	return code >= 400 && code < 500 &&
		code != http.StatusUnauthorized &&
		code != http.StatusProxyAuthRequired &&
		code != http.StatusRequestTimeout &&
		code != http.StatusTooManyRequests
}

// laterNotifications reads the pages after the first one, ns, while they come full, up to MaxNotificationPages, and
// says whether the list is complete (it ended on a short page). A page that fails ends the list incomplete without
// an error: what was read still counts, and the next poll reads again; a rate limit is recorded (request) and
// holds back the threads' details too. So does a pause another read recorded meanwhile: no page is asked for in it.
func (c *Poller) laterNotifications(ctx context.Context, ns []Notification) (items []Notification, complete, failed bool) {
	batch := len(ns)
	for page := 2; page <= MaxNotificationPages && batch == NotificationsPage; page++ {
		if c.io.PauseLeft() > 0 {
			return ns, false, true
		}
		var more []Notification
		if _, _, err := c.request(ctx, http.MethodGet, notificationsPath(page), nil, &more); err != nil {
			return ns, false, true
		}
		ns, batch = append(ns, more...), len(more)
	}
	return ns, batch < NotificationsPage, false
}

// ApplyNotifications stages the newest unread move per thread. A failed save
// publishes nothing. A partial read can publish completed threads and still
// request an unconditional retry for the remainder.
func (c *Poller) ApplyNotifications(ctx context.Context, ns []Notification, complete bool, now time.Time) (moved, retry bool) {
	st := c.inbox
	ctx, epoch := st.Bind(ctx)
	me := c.io.Account(ctx)
	budget := c.io.MaxDetails
	var oldest time.Time
	for _, n := range ns {
		if oldest.IsZero() || n.UpdatedAt.Before(oldest) {
			oldest = n.UpdatedAt
		}
	}
	unread := map[string]bool{}
	seen := map[wire.NotificationID]string{}
	pending := map[string]*wire.InboxThing{}
	ciUpdates := map[string]*ciMeta{}
	recheckCI := map[string]bool{}
	o := c.rules
	for _, n := range ns {
		kind, label := classify(n)
		thread, run, parsed := NotificationThread(n.Subject.URL, string(n.ID)), CIRun{}, false
		if kind == wire.InboxCIFailed {
			if run, parsed = ParseCI(n.Subject.Title); parsed {
				thread = CIThread(n.Repository.FullName, run.Branch())
			}
		}
		// Unread on GitHub, whatever the inbox makes of it below (a reason it leaves out, a muted repository).
		unread[thread] = true
		if c.io.Include != nil && !c.io.Include(n.Repository.FullName, string(kind)) {
			continue
		}
		if kind == "" || o.Muted(n.Repository.FullName) || kind == wire.InboxCIFailed && (!parsed || o.BranchExclusion(run.Branch()) != Included) {
			continue
		}
		stamp := n.UpdatedAt.UTC().Format(time.RFC3339)
		if ctx.Err() != nil {
			return false, true
		}
		if !st.enter(epoch) {
			return false, false
		}
		knownStamp, stagedSeen := seen[n.ID]
		if !stagedSeen {
			knownStamp = st.seen[n.ID]
		}
		known := knownStamp == stamp
		// Notifications come newest first and a CI thread gathers many: one older than the thread's thing is an
		// earlier move, and the thing keeps the newest (InboxThing.At).
		staged := pending[thread]
		previous := staged
		if previous == nil {
			previous = st.things[thread]
		}
		older := !known && previous != nil && n.UpdatedAt.Before(previous.At)
		st.mu.Unlock()
		if older {
			seen[n.ID] = stamp
		}
		if known || older {
			continue
		}
		if budget == 0 || c.io.RatesLow() { // checked per thread: a detail read may have run into a rate limit
			budget, retry = 0, true
			continue
		}
		budget--
		var thing wire.InboxThing
		var err error
		switch {
		case kind == wire.InboxCIFailed && !run.Failed():
			// A run of the branch that did not fail (succeeded, cancelled): after a success the follow-up checks in
			// this poll whether the branch's item is over (FollowUpCI: every workflow's newest run).
			seen[n.ID] = stamp
			if run.Succeeded() {
				recheckCI[thread] = true
			}
			continue
		case kind == wire.InboxCIFailed:
			var meta *ciMeta
			thing, meta, err = c.describeCI(ctx, n, run, me)
			if err == nil {
				if meta == nil {
					seen[n.ID] = stamp
					continue
				}
				ciUpdates[thread] = meta
				delete(recheckCI, thread)
			}
		default:
			var last string
			if staged != nil {
				last = staged.Last
			}
			thing, err = c.describe(ctx, n, me, last, epoch)
		}
		if err != nil {
			// A deleted or permanently inaccessible thread must not hold the poll
			// watermark back; transient failures keep the list for an immediate retry.
			if c.io.RatesLow() || !isPermanentDetailError(err) {
				retry = true
				continue
			}
			// Remember this notification's stamp: otherwise every later poll spends
			// the bounded detail budget on the same permanent refusal. A changed
			// updated_at is a new stamp and is read once more.
			seen[n.ID] = stamp
			continue
		}
		thing.Thread, thing.Kind, thing.Label = thread, kind, label
		last := thing.Last // describe's newest comment or review names a PR's or issue's move; else the notification
		if last == "" {
			last = stamp
		}
		thing.Last = MarkLast(last, epoch)
		if previous != nil && previous.Last != thing.Last {
			// This Inbox has already observed the thread with the current program.
			thing.LegacyLast = ""
		}
		thing.Tags = append(tagsOf(n, run, kind, thing.Sender), thing.Tags...)
		seen[n.ID] = stamp
		pending[thread] = &thing
	}
	if !st.enter(epoch) {
		return false, false
	}
	cursors := make(map[string]MessageRecord, len(pending))
	for thread, thing := range pending {
		if previous := st.things[thread]; previous != nil && previous.Last == thing.Last {
			continue
		}
		if strings.HasPrefix(UnmarkedLast(thing.Last), MessageLastPrefix) {
			cursors[thread] = MessageRecord{Last: thing.Last, Seen: thing.At}
		}
	}
	st.mu.Unlock()
	if ctx.Err() != nil {
		return false, true
	}
	if len(cursors) > 0 {
		if err := c.io.SaveCursors(ctx, cursors, epoch, now); err != nil {
			return false, true
		}
	}
	if !st.enter(epoch) {
		return false, false
	}
	defer st.mu.Unlock()
	if st.things == nil {
		st.things, st.seen = map[string]*wire.InboxThing{}, map[wire.NotificationID]string{}
	}
	for id, stamp := range seen {
		st.seen[id] = stamp
	}
	if len(pending) > 0 && st.marks == nil {
		st.marks = make(map[string]*readMark, len(pending))
	}
	for thread, thing := range pending {
		st.things[thread] = thing
		st.marks[thread] = &readMark{notified: thing.At}
	}
	if len(ciUpdates) > 0 && st.ci == nil {
		st.ci = make(map[string]*ciMeta, len(ciUpdates))
	}
	for thread, meta := range ciUpdates {
		st.ci[thread] = meta
	}
	for thread := range recheckCI {
		if m := st.ci[thread]; m != nil {
			m.checked = time.Time{}
		}
	}
	moved = len(pending) > 0
	for thread, t := range st.things {
		if now.Sub(t.At) > ForgetAfter {
			delete(st.things, thread)
			delete(st.marks, thread)
			delete(st.ci, thread)
			continue
		}
		if m := st.marks[thread]; m != nil && m.missedAgain(t, !unread[thread] && !t.Read && t.Done == "", complete, oldest) {
			t.Read, moved = true, true
		}
	}
	return moved, retry
}

// missedAgain counts the unread list just read (newest first; oldest is its oldest notification) for t, the thread's
// thing, gone from it (not in it, nor read or done already), and says whether t now counts as read on GitHub: gone
// from ReadAfter list reads in a row that would have had its own newest notification, being complete or reaching
// past that notification. GitHub pages by offset, not from a snapshot: a notification read, or moved to the top by
// new activity, while the poll is between pages shifts the rest, so one still unread can be on no page once (the next
// poll reads the list in full at once: unsure). A thing the CI follow-up moved past its notification never counts:
// GitHub sent no notification of the later run, so reading an earlier one says nothing of it. st.mu is held.
func (m *readMark) missedAgain(t *wire.InboxThing, gone, complete bool, oldest time.Time) bool {
	listed := complete || !oldest.IsZero() && m.notified.After(oldest)
	if !gone || !listed || m.notified.IsZero() || t.At.After(m.notified) {
		m.missing = 0
		return false
	}
	if m.missing++; m.missing < ReadAfter {
		return false
	}
	m.missing = 0
	return true
}

// unsure says whether a thing was missing from the last list read without counting as read yet (missedAgain). st.mu
// is held.
func (st *Inbox) unsure() bool {
	for _, m := range st.marks {
		if m.missing > 0 {
			return true
		}
	}
	return false
}

// Collect returns committed rows in stable order without moving any cursor.
func (st *Inbox) Collect() []InboxThing {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]InboxThing, 0, len(st.things))
	for _, t := range st.things {
		out = append(out, *t)
	}
	// Oldest first, with ties ordered by thread.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Thread < out[j].Thread
	})
	return out
}

// ApplyRules resets the notification filter and closes items the new rules exclude.
func (st *Inbox) ApplyRules(o Rules) {
	st.mu.Lock()
	st.seen, st.fullAt = map[wire.NotificationID]string{}, time.Time{}
	for thread, t := range st.things {
		if why := o.over(thread); why != "" && t.Done == "" {
			t.Done, t.Why = "read", why
		}
	}
	st.mu.Unlock()
}

// over maps the matching rule to the existing Inbox explanation.
func (o Rules) over(thread string) string {
	switch o.Exclusion(thread) {
	case LegacyNotification:
		return "GitHub 降噪：CI 失败改为按分支合并成一条"
	case IgnoredBranch:
		return "GitHub：自动分支的 CI 不提醒"
	case DisabledCI:
		return "GitHub：CI 失败已设为不提醒"
	case MutedRepo:
		return "GitHub：仓库已静音"
	}
	return ""
}

// Settle closes the hub's open GitHub items the current rules leave out: CI items made one per notification
// (before CI failures were merged per branch), muted repositories, branches and CI the user does not want.
//
// After a change of account it also closes the items of the account before (#7832): once the account in use has
// tried to read its inbox, and until the hub has asked once, every open item the connector holds no thing of. The hub's items come only from the things it was handed, and
// it asks in the same round it takes them, so an item of the account in use has its thing here when the hub first
// asks, and whatever has none was read as the account before: answered through Persona, older than things are
// kept, or from before a restart. A thread both accounts have is held, so its item stays: the hub gives it the
// new account's thing as a new move (MarkLast).
//
// That it is done is saved before the hub is told (keepSettled), and it is done once. So whatever goes wrong
// around it (the save fails, the manager stops, the answer is lost) leaves items of the account before open,
// which cannot be answered, and never closes one of the account in use.
func (st *Inbox) Settle(threads []string, o Rules, previousAccount string, keepSettled func(uint64) bool) (map[string]string, bool) {
	out := map[string]string{}
	st.mu.Lock()
	epoch, closing := st.epoch, st.unsettled && st.polled && len(threads) > 0
	st.mu.Unlock()
	if closing {
		closing = keepSettled(epoch)
	}
	st.mu.Lock()
	closing = closing && st.unsettled && st.epoch == epoch
	for _, t := range threads {
		if why := o.over(t); why != "" {
			out[t] = why
		} else if closing && st.things[t] == nil {
			out[t] = previousAccount
		}
	}
	if closing {
		st.unsettled = false
	}
	st.mu.Unlock()
	return out, closing
}
