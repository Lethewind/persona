package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// The inbox (docs/plan-connectors.md「四 · 收件箱」): GitHub's unread notifications that ask something of the user —
// a review request, an @, a new comment or review on their PR / issue, their CI failing, an assignment — one thing
// per PR / issue. Polled (the hub has no public address for webhooks) at the pace GitHub asks for.

type inboxState struct {
	mu           sync.Mutex
	things       map[string]*connector.InboxThing // by thread
	seen         map[string]string                // notification id -> the updated_at already read
	lastModified string                           // of the last notifications answer, for If-Modified-Since
	lastPoll     time.Time                        // start of the last successful notification scan
	fullAt       time.Time                        // start of the last full scan
	ci           map[string]*ciMeta               // CI items, by thread (rules.go)
	repos        map[string]repoMeta              // repositories' default branches (rules.go)
	messages     map[string]inboxMessageRecord
	optionsGen   uint64
	loadedFor    string
	loadedScope  string
	restored     bool
	dirty        bool
}

const pollOverlap = 5 * time.Second

var (
	pollDefault       = 60 * time.Second   // when GitHub does not say (X-Poll-Interval)
	fullEvery         = 10 * time.Minute   // read everything now and then: a notification read on GitHub may not change Last-Modified
	maxDetails        = 30                 // threads read per poll; the rest wait for the next
	notificationPages = 10                 // pages of 50 notifications read per poll (GitHub's largest page)
	forgetAfter       = 8 * 24 * time.Hour // things kept for the hub to settle its items, like its own inboxForget
	contextMoves      = 8                  // newest comments / reviews in a thing's context
	reviewPages       = 10                 // pages of a PR's reviews read (100 each)
)

type notification struct {
	ID        string    `json:"id"`
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updated_at"`
	Subject   struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"` // PullRequest | Issue | CheckSuite | Release | Discussion…
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
		Owner    person `json:"owner"` // an organisation or a person: the row's picture when no one else moved (rowAvatar)
	} `json:"repository"`
}

// Watch polls the notifications until ctx ends, saying ScopeInbox when a thing changed.
func (c *Connector) Watch(ctx context.Context, changed func(connector.Scope)) error {
	for {
		wait := pollDefault
		if c.signedIn() {
			w, moved, err := c.poll(ctx)
			if err != nil {
				return err
			}
			if moved {
				changed(connector.ScopeInbox)
			}
			wait = max(w, pollDefault)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// poll reads the unread notifications (not at all when nothing changed: 304), follows up the open CI items that are
// due, and returns how long GitHub wants the next poll to wait and whether a thing changed. They come 50 to a page,
// newest first: poll follows the pages up to notificationPages (only the first while requests run low).
func (c *Connector) poll(ctx context.Context) (time.Duration, bool, error) {
	if left := c.pauseLeft(); left > 0 {
		return left, false, nil // a 429 or rate-limited 403 asked for no requests until then
	}
	started := c.now()
	gen := c.authGeneration()
	st := &c.inbox
	st.mu.Lock()
	c.restoreInboxLocked()
	optionsGen := st.optionsGen
	hdr := http.Header{}
	path := "/notifications?per_page=50"
	full := st.lastPoll.IsZero() || started.Before(st.lastPoll) || started.Sub(st.fullAt) >= fullEvery
	if !full {
		path += "&since=" + url.QueryEscape(st.lastPoll.Add(-pollOverlap).UTC().Format(time.RFC3339))
		if st.lastModified != "" {
			hdr.Set("If-Modified-Since", st.lastModified)
		}
	}
	st.mu.Unlock()

	var ns []notification
	code, h, err := c.request(ctx, http.MethodGet, path, hdr, nil, &ns)
	if err != nil {
		if left := c.pauseLeft(); left > 0 {
			return max(left, pollDefault), false, nil // wait out the limit instead of restarting Watch immediately
		}
		return 0, false, err
	}
	complete := code != http.StatusNotModified
	for page, ph := 1, h; code != http.StatusNotModified; page++ {
		next, more := nextPage(ph, c.api)
		if !more {
			break
		}
		if next == "" || page == notificationPages || c.ratesLow() {
			complete = false
			break
		}
		var batch []notification
		var pageCode int
		pageCode, ph, err = c.request(ctx, http.MethodGet, next, nil, nil, &batch)
		if err != nil || pageCode == http.StatusNotModified {
			complete = false // what was read still comes in; the rest next time
			break
		}
		ns = append(ns, batch...)
	}
	wait := pollDefault
	if s, parseErr := strconv.Atoi(h.Get("X-Poll-Interval")); parseErr == nil && s > 0 {
		wait = time.Duration(s) * time.Second
	}
	if c.authGeneration() != gen {
		return wait, false, nil
	}

	var moved, retry, moreDetails bool
	if code != http.StatusNotModified {
		moved, retry, moreDetails = c.applyNotifications(ctx, ns, full && complete, started, gen, optionsGen)
	}
	st.mu.Lock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		st.mu.Unlock()
		return wait, false, nil
	}
	if retry {
		// The same notification must be fetched again even when GitHub's Last-Modified is unchanged.
		st.lastModified = ""
		st.mu.Unlock()
		return wait, false, nil
	}
	switch {
	case code == http.StatusNotModified:
		st.lastPoll = started
	case (complete && !moreDetails) || (full && err == nil):
		st.lastPoll, st.lastModified = started, h.Get("Last-Modified")
		if full {
			st.fullAt = started
		}
	default:
		// Keep the old watermark and retry missing pages or budgeted details without a validator.
		st.lastModified = ""
	}
	st.mu.Unlock()
	// Open CI items are followed up even when the notifications return 304.
	if c.followUpCI(ctx) {
		moved = true
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		return wait, false, nil
	}
	if code == http.StatusNotModified {
		st.pruneInboxThings(started, nil, false)
	}
	c.saveInboxLocked()
	moved = moved || st.restored
	st.restored = false
	return wait, moved, nil
}

// applyNotifications reads the threads that moved (at most maxDetails, none while requests run low) and, when ns
// is every unread notification (whole), marks those no longer unread as read elsewhere. A cursor store failure
// leaves the round unpublished and asks poll to fetch the notifications again.
func (c *Connector) applyNotifications(ctx context.Context, ns []notification, whole bool, now time.Time, gen, optionsGen uint64) (moved, retry, moreDetails bool) {
	st := &c.inbox
	me := c.Status(ctx).Account
	budget := maxDetails
	unread := map[string]bool{}
	seen := map[string]string{}
	pending := map[string]*connector.InboxThing{}
	pendingCI := map[string]*ciMeta{}
	o, f := c.options(), c.inboxFilter()
	for _, n := range ns {
		if o.muted(n.Repository.FullName) {
			continue
		}
		kind, label := classify(n)
		if kind == "" || !f.lets(n.Repository.FullName, kind) {
			continue
		}
		thread := threadOf(n)
		var run ciRun
		if kind == "ci_failed" {
			var ok bool
			if run, ok = parseCI(n.Subject.Title); !ok || o.ignoredBranch(run.branch) || o.ci() == CIOff {
				continue
			}
			thread = ciThread(n.Repository.FullName, run.branch)
		}
		unread[thread] = true
		stamp := n.UpdatedAt.UTC().Format(time.RFC3339)
		st.mu.Lock()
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
		if budget == 0 || c.ratesLow() { // checked per thread: a detail read may have hit the limit
			moreDetails = true
			continue
		}
		budget--
		var thing connector.InboxThing
		var err error
		switch {
		case kind == "ci_failed" && !run.failed():
			// A run of the branch that did not fail (succeeded, cancelled): after a success the follow-up checks in
			// this poll whether the branch's item is over (followUpCI: every workflow's newest run).
			seen[n.ID] = stamp
			if run.status == "succeeded" {
				if meta := pendingCI[thread]; meta != nil {
					meta.checked = time.Time{}
				} else {
					pendingCI[thread] = nil // Check the existing item again if it is open.
				}
			}
			continue
		case kind == "ci_failed":
			var meta *ciMeta
			thing, meta, err = c.describeCI(ctx, n, run, me, o)
			if err == nil {
				if meta == nil {
					seen[n.ID] = stamp
					continue
				}
				pendingCI[thread] = meta
			}
		default:
			var last string
			if staged != nil {
				last = staged.Last
			}
			thing, err = c.describe(ctx, n, me, last)
		}
		if err != nil {
			continue // read again next time
		}
		thing.Thread, thing.Kind, thing.Label = thread, kind, label
		if thing.Last == "" { // describe's newest comment or review names a PR's or issue's move; else the notification
			thing.Last = stamp
		}
		thing.Tags = tagsOf(n, run, kind, thing.Sender)
		seen[n.ID] = stamp
		pending[thread] = &thing
	}

	cursors := make(map[string]messageCursorUpdate, len(pending))
	for thread, thing := range pending {
		if strings.HasPrefix(thing.Last, messageLastPrefix) {
			cursors[thread] = messageCursorUpdate{last: thing.Last, notifiedAt: thing.At}
		}
	}
	if err := c.saveMessageCursors(ctx, me, cursors, now.UTC(), gen); err != nil {
		return false, true, false
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if c.authGeneration() != gen || st.optionsGen != optionsGen {
		return false, false, false
	}
	if st.things == nil {
		st.things = map[string]*connector.InboxThing{}
	}
	if st.seen == nil {
		st.seen = map[string]string{}
	}
	for id, stamp := range seen {
		if st.seen[id] != stamp {
			st.seen[id], st.dirty = stamp, true
		}
	}
	for thread, thing := range pending {
		st.things[thread] = thing
	}
	for thread, meta := range pendingCI {
		if meta != nil {
			if st.ci == nil {
				st.ci = map[string]*ciMeta{}
			}
			st.ci[thread] = meta
		} else if known := st.ci[thread]; known != nil {
			known.checked = time.Time{}
		}
	}
	moved = len(pending) != 0
	st.dirty = st.dirty || moved
	if whole {
		st.pruneInboxSeen(now, ns)
	}
	reconciled := st.pruneInboxThings(now, unread, whole)
	return moved || reconciled, false, moreDetails
}

func (st *inboxState) pruneInboxSeen(now time.Time, ns []notification) {
	listed := make(map[string]bool, len(ns))
	for _, n := range ns {
		listed[n.ID] = true
	}
	for id, stamp := range st.seen {
		if listed[id] {
			continue
		}
		if at, err := time.Parse(time.RFC3339, stamp); err != nil || now.Sub(at) > forgetAfter {
			delete(st.seen, id)
			st.dirty = true
		}
	}
}

func (st *inboxState) pruneInboxThings(now time.Time, unread map[string]bool, whole bool) (moved bool) {
	for thread, t := range st.things {
		if !t.Read && t.Done == "" && (!whole || unread[thread]) {
			// An open item may predate retention. Only a full scan can confirm
			// that its notification is gone.
			continue
		}
		switch {
		case now.Sub(t.At) > forgetAfter:
			delete(st.things, thread)
			delete(st.ci, thread)
			st.dirty = true
		case whole && !unread[thread] && !t.Read && t.Done == "":
			t.Read, moved = true, true
			st.dirty = true
		}
	}
	return moved
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextPage is the path of the next page a list answer's Link header names, and whether it names one. A next page
// outside api (not GitHub's own) is not followed: "", true.
func nextPage(h http.Header, api string) (string, bool) {
	m := linkNext.FindStringSubmatch(h.Get("Link"))
	if m == nil {
		return "", false
	}
	if !strings.HasPrefix(m[1], api+"/") {
		return "", true
	}
	return strings.TrimPrefix(m[1], api), true
}

// tagsOf is what a notification's thing is about: its repository, who made the newest move (a person's PR / issue
// move; CI has nobody), a CI failure's branch.
func tagsOf(n notification, run ciRun, kind, sender string) []connector.Tag {
	repo := n.Repository.FullName
	tags := []connector.Tag{{Key: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}}
	if kind == "ci_failed" {
		return append(tags, connector.Tag{Key: connector.TagBranch, Value: run.branch, Name: run.branch})
	}
	if sender != "" {
		tags = append(tags, connector.Tag{Key: connector.TagSender, Value: strings.ToLower(sender), Name: sender})
	}
	return tags
}

// classify says whether a notification is for the inbox: its kind and its tag. The tier is the rules' (describe,
// describeCI).
func classify(n notification) (kind, label string) {
	switch n.Reason {
	case "review_requested":
		return "review_requested", "请你 review"
	case "mention":
		return "mention", "@我"
	case "team_mention":
		return "team_mention", "@了你的团队"
	case "assign":
		return "assign", "分配给你"
	case "author":
		if n.Subject.Type == "PullRequest" {
			return "author", "你的 PR 有新动静"
		}
		if n.Subject.Type == "Issue" {
			return "author", "你的 issue 有新动静"
		}
	case "ci_activity":
		if n.Subject.Type == "CheckSuite" || n.Subject.URL == "" {
			return "ci_failed", "CI 失败"
		}
	}
	return "", ""
}

var (
	subjectURL = regexp.MustCompile(`/repos/([^/]+/[^/]+)/(?:issues|pulls)/(\d+)$`)
	commitURL  = regexp.MustCompile(`/repos/[^/]+/[^/]+/commits/([0-9a-fA-F]+)$`)
)

// threadOf is the PR / issue a notification is about ("example-org/example-repo#12"), so a review request and an @
// on the same PR are one thing; anything else (a Discussion, a commit) is its own notification. These are not
// "notification:<id>": that is what CI items were before they were merged per branch, and Settle closes those.
func threadOf(n notification) string {
	if m := subjectURL.FindStringSubmatch(n.Subject.URL); m != nil {
		return m[1] + "#" + m[2]
	}
	return subjectThread(n.Repository.FullName, n.ID)
}

func subjectThread(repo, id string) string { return "subject:" + repo + "@" + id }

// move is a comment or a review, for the preview and the context.
type move struct {
	id              string
	who, verb, text string
	at              time.Time
	bot             bool
	state           string // a review's: APPROVED, CHANGES_REQUESTED, COMMENTED
	by              user   // who made it, for the row's picture (rowAvatar)
}

// isBot: an app's account (dependabot[bot], a CI bot).
func isBot(u user) bool { return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]") }

// describe reads what the notification is about: the PR / issue, its newest comments and reviews, whether it is
// over (merged, closed, the review request withdrawn) or the user has answered.
func (c *Connector) describe(ctx context.Context, n notification, me, previousLast string) (connector.InboxThing, error) {
	t := connector.InboxThing{Title: n.Subject.Title, At: n.UpdatedAt}
	m := subjectURL.FindStringSubmatch(n.Subject.URL)
	if m == nil { // a Discussion (GitHub gives no URL for it), a commit, a release: only its title to show
		t.Preview, t.URL = n.Subject.Title, n.Repository.HTMLURL
		switch sha := commitURL.FindStringSubmatch(n.Subject.URL); {
		case n.Subject.Type == "Discussion":
			t.URL += "/discussions"
		case sha != nil:
			t.URL += "/commit/" + sha[1]
		}
		t.Context = fmt.Sprintf("GitHub 仓库 %s 的 %s：%s\n%s", n.Repository.FullName, n.Subject.Type, n.Subject.Title, t.URL)
		t.Tier, t.Why = tierOf(n.Reason, user{}, nil)
		t.Avatar = c.ownerAvatar(n) // nobody's move was read: the repository's picture
		return t, nil
	}
	repo, number := m[1], m[2]
	var it struct {
		Title     string `json:"title"`
		State     string `json:"state"`
		User      user   `json:"user"`
		Body      string `json:"body"`
		HTMLURL   string `json:"html_url"`
		Comments  int    `json:"comments"`
		Merged    bool   `json:"merged"`
		Locked    bool   `json:"locked"`
		Reviewers []user `json:"requested_reviewers"`
		Teams     []struct {
			Slug string `json:"slug"`
		} `json:"requested_teams"`
	}
	pr := n.Subject.Type == "PullRequest"
	path := fmt.Sprintf("/repos/%s/issues/%s", repo, number)
	if pr {
		path = fmt.Sprintf("/repos/%s/pulls/%s", repo, number)
	}
	if _, err := c.getWithETag(ctx, path, &it, 0); err != nil {
		return t, err
	}
	if pr { // a PR's conversation comments are counted on its issue
		var iss struct {
			Comments int `json:"comments"`
		}
		if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/issues/%s", repo, number), &iss, 0); err != nil {
			return t, err
		}
		it.Comments = iss.Comments
	}
	var moves, messages []move
	var cs []comment
	page := max(1, (it.Comments+99)/100)
	if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/issues/%s/comments?per_page=100&page=%d", repo, number, page), &cs, 0); err != nil {
		return t, err
	}
	for _, cm := range cs {
		message := move{id: fmt.Sprintf("comment:%d", cm.ID), who: who(cm.User), text: strings.TrimSpace(cm.Body), at: cm.CreatedAt, bot: isBot(cm.User), by: cm.User}
		moves = append(moves, message)
		messages = append(messages, message)
	}
	reviewed := false
	if pr {
		// Reviews come oldest first, with no count to jump to the last page by, and every reply in an inline thread
		// is one: read on until a short page, so the newest review and my own are seen on a busy PR.
		var rs []comment
		for page := 1; page <= reviewPages; page++ {
			var p []comment
			if _, err := c.getWithETag(ctx, fmt.Sprintf("/repos/%s/pulls/%s/reviews?per_page=100&page=%d", repo, number, page), &p, 0); err != nil {
				return t, err
			}
			if rs = append(rs, p...); len(p) < 100 {
				break
			}
		}
		for _, r := range rs {
			verb := map[string]string{"APPROVED": "批准了", "CHANGES_REQUESTED": "要求修改", "COMMENTED": "评审了"}[r.State]
			if verb == "" || r.SubmittedAt.IsZero() {
				continue
			}
			message := move{id: fmt.Sprintf("review:%d", r.ID), who: who(r.User), verb: verb, text: strings.TrimSpace(r.Body), at: r.SubmittedAt, bot: isBot(r.User), state: r.State, by: r.User}
			messages = append(messages, message)
			if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
				continue
			}
			if strings.EqualFold(r.User.Login, me) {
				reviewed = true
			}
			moves = append(moves, message)
		}
	}
	sort.SliceStable(moves, func(i, j int) bool { return moves[i].at.Before(moves[j].at) })
	t.Avatar = c.rowAvatar(moves, it.User, n, me)

	what := "issue"
	if pr {
		what = "PR"
	}
	ref := repo + "#" + number
	t.Title, t.URL = it.Title, it.HTMLURL
	t.ReplyTo, t.CanReply = "评论到 "+ref+"（仓库可见的人都能看到）", !it.Locked
	t.Sender, t.Preview = it.User.String(), firstLine(it.Body)
	if !strings.HasPrefix(previousLast, messageLastPrefix) {
		previousLast = c.previousMessageLast(ctx, threadOf(n), me)
	}
	lastStamp, newestID := newestMessageLast(messages, previousLast)
	t.Last = lastStamp
	var last move
	if len(moves) > 0 {
		last = moves[len(moves)-1]
		for i := len(moves) - 1; newestID != "" && i >= 0; i-- {
			if moves[i].id == newestID {
				last = moves[i]
				break
			}
		}
		t.Sender, t.Preview = last.who, strings.TrimSpace(last.verb+" "+firstLine(last.text))
	}

	switch {
	case it.Merged || it.State == "closed":
		t.Done = connector.DoneRead
	case len(moves) > 0 && strings.EqualFold(strings.TrimSuffix(last.who, " (bot)"), me):
		t.Done = connector.DoneReplied
	case n.Reason == "review_requested" && len(it.Teams) == 0 && !hasLogin(it.Reviewers, me):
		// no longer asked: reviewed (answered) or the request withdrawn
		if reviewed {
			t.Done = connector.DoneReplied
		} else {
			t.Done = connector.DoneRead
		}
	}

	t.Tier, t.Why = tierOf(n.Reason, it.User, moves)

	var b strings.Builder
	state := it.State
	if it.Merged {
		state = "merged"
	}
	fmt.Fprintf(&b, "GitHub %s %s：%s\n状态：%s · 作者 %s", what, ref, it.Title, state, it.User)
	if rv := logins(it.Reviewers); rv != "" {
		fmt.Fprintf(&b, " · 等这些人 review：%s", rv)
	}
	fmt.Fprintf(&b, "\n%s\n\n描述：\n%s", it.HTMLURL, cut(strings.TrimSpace(it.Body), 1500, "（没有描述）"))
	if len(moves) > 0 {
		from := max(0, len(moves)-contextMoves)
		fmt.Fprintf(&b, "\n\n最近的评论和 review（旧的在前，共 %d 条）：", len(moves))
		for _, mv := range moves[from:] {
			fmt.Fprintf(&b, "\n\n%s %s", day(mv.at), mv.who)
			if mv.verb != "" {
				b.WriteString(" " + mv.verb)
			}
			if mv.text != "" {
				b.WriteString("：\n" + cut(mv.text, 600, ""))
			}
		}
	}
	t.Context = b.String()
	return t, nil
}

func hasLogin(us []user, login string) bool {
	for _, u := range us {
		if strings.EqualFold(u.Login, login) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > 140 {
		s = string(r[:140]) + "…"
	}
	return s
}

// Collect returns the recent things restored at startup and kept up to date by Watch.
func (c *Connector) Collect(context.Context) ([]connector.InboxThing, error) {
	st := &c.inbox
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.dataDir != "" && !c.restoreInboxLocked() {
		return []connector.InboxThing{}, nil
	}
	out := make([]connector.InboxThing, 0, len(st.things))
	for _, t := range st.things {
		out = append(out, c.stamped(*t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

var threadRef = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#(\d+)$`)

// Reply comments the text on the PR / issue (the user pressed send on it).
func (c *Connector) Reply(ctx context.Context, r connector.InboxReply) error {
	thread, text := r.Thread, r.Text
	m := threadRef.FindStringSubmatch(thread)
	if m == nil || !validRepo(m[1]) {
		return fmt.Errorf("%s cannot be replied to", thread)
	}
	body, _ := json.Marshal(map[string]string{"body": text})
	if _, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%s/comments", m[1], m[2]), nil, body, nil); err != nil {
		return err
	}
	n, _ := strconv.Atoi(m[2])
	c.forget(m[1], n)
	st := &c.inbox
	st.mu.Lock()
	if t := st.things[thread]; t != nil && t.Done != connector.DoneReplied {
		t.Done = connector.DoneReplied
		st.dirty = true
	}
	st.mu.Unlock()
	return nil
}

// tierOf is the tier the rules give a PR / issue notification (reason) by who made the newest move, "" when they
// cannot tell (a person's ordinary comment on my PR: the model decides).
func tierOf(reason string, author user, moves []move) (tier connector.Tier, why string) {
	var last *move
	if len(moves) > 0 {
		last = &moves[len(moves)-1]
	}
	byBot := isBot(author)
	if last != nil {
		byBot = last.bot
	}
	switch reason {
	case "review_requested":
		if isBot(author) {
			return connector.TierFYI, "规则：机器人的 PR 请你 review"
		}
		return connector.TierAction, "规则：请你 review"
	case "mention":
		if byBot {
			return connector.TierFYI, "规则：机器人 @ 了你"
		}
		return connector.TierAction, "规则：真人 @ 了你"
	case "assign":
		return connector.TierAction, "规则：分配给你"
	case "team_mention":
		return connector.TierFYI, "规则：@ 的是你所在的团队"
	case "author":
		switch {
		case last == nil:
			return "", ""
		case last.bot:
			return connector.TierFYI, "规则：机器人在你的 PR / issue 上留言"
		case last.state == "CHANGES_REQUESTED":
			return connector.TierAction, "规则：要求修改"
		case last.state == "APPROVED":
			return connector.TierFYI, "规则：批准了"
		}
	}
	return "", ""
}
