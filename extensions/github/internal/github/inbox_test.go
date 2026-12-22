package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// fakeNotifications is GitHub's notifications and the threads they are about, on made-up data. The test changes
// notifications, prs and comments between polls; the server counts what it was asked.
type fakeNotifications struct {
	mu                 sync.Mutex
	notifications      string
	prs                map[string]string   // path -> JSON
	comments           map[string]string   // path -> JSON
	reviews            map[string][]string // path -> one JSON object per review, served by per_page / page
	notModified        bool                // answer 304 when If-Modified-Since comes
	failPage           int                 // answer this page of the notifications with a 502
	limitedPath        string              // answer this path with a Retry-After rate limit
	rateLeft           string              // X-RateLimit-Remaining of 5000 (default 4000)
	accountID          int
	sinceSeen          []string
	queries            []string
	etags              map[string]string
	notModifiedDetails int
	requests           []string
	posted             []string
}

func (f *fakeNotifications) server(t *testing.T) *Connector {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", cmp.Or(f.rateLeft, "4000"))
		w.Header().Set("X-RateLimit-Reset", "9999999999")
		if r.URL.Path == f.limitedPath {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
			return
		}
		if tag := f.etags[r.URL.Path]; tag != "" && r.Method == http.MethodGet {
			w.Header().Set("ETag", tag)
			if r.Header.Get("If-None-Match") == tag {
				f.notModifiedDetails++
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		switch {
		case r.URL.Path == "/user":
			_, _ = fmt.Fprintf(w, `{"login":"me","id":%d}`, cmp.Or(f.accountID, 1))
		case r.URL.Path == "/notifications":
			f.queries = append(f.queries, r.URL.RawQuery)
			f.sinceSeen = append(f.sinceSeen, r.Header.Get("If-Modified-Since"))
			w.Header().Set("X-Poll-Interval", "90")
			if f.notModified && r.Header.Get("If-Modified-Since") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			// Pages of per_page (at most 50), newest first, the next one named in Link, like GitHub.
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(page, 1)
			if page == f.failPage {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"Server Error"}`))
				return
			}
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			if per <= 0 || per > 50 {
				per = 50
			}
			var all []json.RawMessage
			_ = json.Unmarshal([]byte(f.notifications), &all)
			since := r.URL.Query().Get("since")
			if at, err := time.Parse(time.RFC3339, since); err == nil {
				var filtered []json.RawMessage
				for _, raw := range all {
					var n notification
					if json.Unmarshal(raw, &n) == nil && n.UpdatedAt.After(at) {
						filtered = append(filtered, raw)
					}
				}
				all = filtered
			}
			from, to := min((page-1)*per, len(all)), min(page*per, len(all))
			if to < len(all) {
				q := r.URL.Query()
				q.Set("per_page", strconv.Itoa(per))
				q.Set("page", strconv.Itoa(page+1))
				w.Header().Set("Link", fmt.Sprintf(`<%s/notifications?%s>; rel="next"`, srv.URL, q.Encode()))
			}
			w.Header().Set("Last-Modified", "Mon, 02 Nov 2026 10:00:00 GMT")
			b, _ := json.Marshal(all[from:to])
			_, _ = w.Write(b)
		case r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			f.posted = append(f.posted, r.URL.Path+" "+string(b))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case f.prs[r.URL.Path] != "":
			_, _ = w.Write([]byte(f.prs[r.URL.Path]))
		case f.reviews[r.URL.Path] != nil:
			all := f.reviews[r.URL.Path]
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			if per <= 0 || per > 100 {
				per = 30
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(1, page)
			from, to := min((page-1)*per, len(all)), min(page*per, len(all))
			_, _ = w.Write([]byte("[" + strings.Join(all[from:to], ",") + "]"))
		case f.comments[r.URL.Path] != "":
			_, _ = w.Write([]byte(f.comments[r.URL.Path]))
		case strings.HasSuffix(r.URL.Path, "/comments") || strings.HasSuffix(r.URL.Path, "/reviews"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.check(context.Background())
	return c
}

func note(id, reason, typ, url, updated string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "reason": reason, "updated_at": updated,
		"subject":    map[string]string{"title": "Subject " + id, "url": url, "type": typ},
		"repository": map[string]string{"full_name": "example-org/example-repo", "html_url": "https://github.com/example-org/example-repo"}})
	return string(b)
}

const (
	api12 = "/repos/example-org/example-repo/pulls/12"
	api7  = "/repos/example-org/example-repo/issues/7"
	t1    = "2026-11-02T09:00:00Z"
	t2    = "2026-11-02T09:30:00Z"
)

func openPR(reviewers string) string {
	return `{"title":"Add the example","state":"open","merged":false,"user":{"login":"alice"},"body":"示例描述\n第二行",
		"html_url":"https://github.com/example-org/example-repo/pull/12","requested_reviewers":[` + reviewers + `]}`
}

func things(t *testing.T, c *Connector) map[string]connector.InboxThing {
	out := map[string]connector.InboxThing{}
	list, _ := c.Collect(context.Background())
	for _, th := range list {
		out[th.Thread] = th
	}
	return out
}

func TestUnreadOlderThanRetentionIsNotDropped(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{api12: openPR(`{"login":"me"}`), "/repos/example-org/example-repo/issues/12": `{"comments":0}`}}
	f.notifications = "[" + note("old", "review_requested", "PullRequest", "https://api.github.com"+api12, "2026-11-01T00:00:00Z") + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC) }
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := things(t, c)
	if len(got) != 1 || got["example-org/example-repo#12"].Read {
		t.Fatalf("unread remote notification was discarded: %+v", got)
	}
	f.mu.Lock()
	f.notifications = "[]"
	f.mu.Unlock()
	c.inbox.fullAt = time.Time{}
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got = things(t, c); len(got) != 0 {
		t.Fatalf("read history should retain the original expiry behavior: %+v", got)
	}
}

func TestNotificationsBecomeThings(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{
		api12: openPR(`{"login":"me"}`),
		"/repos/example-org/example-repo/issues/12": `{"comments":1}`,
		api7: `{"title":"Example bug","state":"open","user":{"login":"bob"},"body":"出错了","html_url":"https://github.com/example-org/example-repo/issues/7","comments":0}`,
	}, comments: map[string]string{
		"/repos/example-org/example-repo/issues/12/comments": `[{"user":{"login":"bob"},"body":"请看一下示例","created_at":"2026-11-02T08:59:00Z"}]`,
	}}
	f.notifications = "[" + strings.Join([]string{
		note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1),
		note("2", "assign", "Issue", "https://api.github.com"+api7, t1),
		note("4", "subscribed", "Issue", "https://api.github.com/repos/example-org/example-repo/issues/8", t1),
	}, ",") + "]" // CI: ci_test.go
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }

	wait, moved, err := c.poll(context.Background())
	if err != nil || !moved || wait != 90*time.Second {
		t.Fatalf("poll: %v %v %v", wait, moved, err)
	}
	got := things(t, c)
	if len(got) != 2 {
		t.Fatalf("%d things: %+v", len(got), got)
	}
	pr := got["example-org/example-repo#12"]
	if pr.Kind != "review_requested" || pr.Label != "请你 review" || pr.Tier != "action" || pr.Done != "" || !pr.CanReply ||
		pr.Sender != "bob" || pr.Preview != "请看一下示例" || pr.URL != "https://github.com/example-org/example-repo/pull/12" ||
		pr.ReplyTo != "评论到 example-org/example-repo#12（仓库可见的人都能看到）" || messageLastTime(t, pr.Last) != "2026-11-02T08:59:00Z" ||
		pr.Why != "规则：请你 review" {
		t.Errorf("review request: %+v", pr)
	}
	if !strings.Contains(pr.Context, "GitHub PR example-org/example-repo#12：Add the example") || !strings.Contains(pr.Context, "等这些人 review：me") ||
		!strings.Contains(pr.Context, "bob：\n请看一下示例") {
		t.Errorf("context:\n%s", pr.Context)
	}
	if is := got["example-org/example-repo#7"]; is.Kind != "assign" || is.Sender != "bob" || is.Preview != "出错了" || is.Tier != "action" ||
		is.Last != t1 { // no comment or review yet: the notification names the move
		t.Errorf("assignment: %+v", is)
	}

	// Nothing changed: GitHub answers 304 to If-Modified-Since, nothing is read.
	f.notModified = true
	before := len(f.requests)
	if _, moved, _ := c.poll(context.Background()); moved || len(f.requests) != before+1 || f.sinceSeen[len(f.sinceSeen)-1] == "" {
		t.Fatalf("304: moved %v, %d requests, since %q", moved, len(f.requests)-before, f.sinceSeen)
	}

	// Answered: my comment is the newest; the review request withdrawn without a review: read; the issue is gone
	// from the unread list: read elsewhere.
	f.notModified = false
	c.inbox.fullAt = time.Time{}
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"user":{"login":"bob"},"body":"请看一下示例","created_at":"2026-11-02T08:59:00Z"},
		{"user":{"login":"me"},"body":"看过了","created_at":"2026-11-02T09:29:00Z"}]`
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	c.poll(context.Background())
	got = things(t, c)
	if got["example-org/example-repo#12"].Done != connector.DoneReplied {
		t.Errorf("answered: %+v", got["example-org/example-repo#12"])
	}
	if !got["example-org/example-repo#7"].Read {
		t.Errorf("no longer unread: %+v", got)
	}
}

func TestReviewRequestWithdrawnOrMerged(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{api12: openPR(""), "/repos/example-org/example-repo/issues/12": `{"comments":0}`},
		comments: map[string]string{}}
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	c.poll(context.Background())
	if th := things(t, c)["example-org/example-repo#12"]; th.Done != connector.DoneRead {
		t.Errorf("withdrawn: %+v", th)
	}

	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"user":{"login":"me"},"state":"APPROVED","body":"","submitted_at":"2026-11-02T09:10:00Z"}]`
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)["example-org/example-repo#12"]; th.Done != connector.DoneReplied {
		t.Errorf("reviewed: %+v", th)
	}

	f.prs[api12] = strings.Replace(openPR(`{"login":"me"}`), `"merged":false`, `"merged":true`, 1)
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, "2026-11-02T10:00:00Z") + "]"
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)["example-org/example-repo#12"]; th.Done != connector.DoneRead {
		t.Errorf("merged: %+v", th)
	}
}

// A busy PR has more than a page of reviews (each inline-thread reply is an empty COMMENTED one); the newest
// is on the last page, and is the one that counts.
func TestReviewsPastTheFirstPage(t *testing.T) {
	var rs []string
	for i := range 120 {
		rs = append(rs, fmt.Sprintf(`{"user":{"login":"bob"},"state":"COMMENTED","body":"","submitted_at":"2026-11-01T%02d:%02d:00Z"}`, i/60, i%60))
	}
	f := &fakeNotifications{prs: map[string]string{
		api12: strings.Replace(openPR(""), `"login":"alice"`, `"login":"me"`, 1),
		"/repos/example-org/example-repo/issues/12": `{"comments":0}`,
	}, comments: map[string]string{}, reviews: map[string][]string{
		api12 + "/reviews": append(rs, `{"user":{"login":"carol"},"state":"CHANGES_REQUESTED","body":"Please split this change","submitted_at":"2026-11-02T08:59:00Z"}`),
	}}
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if th := things(t, c)["example-org/example-repo#12"]; th.Tier != connector.TierAction || th.Sender != "carol" ||
		th.Preview != "要求修改 Please split this change" {
		t.Errorf("author: tier %q why %q sender %q preview %q", th.Tier, th.Why, th.Sender, th.Preview)
	}

	// My own review past the first page answers a review request.
	f.prs[api12] = openPR("")
	f.reviews[api12+"/reviews"] = append(rs, `{"user":{"login":"me"},"state":"APPROVED","body":"","submitted_at":"2026-11-02T08:59:00Z"}`)
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)["example-org/example-repo#12"]; th.Done != connector.DoneReplied {
		t.Errorf("reviewed: %+v", th)
	}
}

// With requests running low only the notifications are read.
func TestFewRequestsLeftReadsNoThreads(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{api12: openPR(`{"login":"me"}`)}, comments: map[string]string{}}
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "5000")
	h.Set("X-RateLimit-Remaining", "100")
	h.Set("X-RateLimit-Reset", "9999999999")
	c.noteRate(h)
	if st := c.Status(context.Background()); st.State != connector.StateRateLimited || !strings.Contains(st.Error, "只看通知") {
		t.Fatalf("%+v", st)
	}
	f.mu.Lock()
	before := len(f.requests)
	f.mu.Unlock()
	var ns []notification
	_ = json.Unmarshal([]byte(f.notifications), &ns)
	c.applyNotifications(context.Background(), ns, true, time.Now(), c.authGeneration(), c.inbox.optionsGen)
	if len(f.requests) != before {
		t.Fatalf("threads were read with few requests left: %v", f.requests[before:])
	}
}

// noise is n newer notifications the inbox passes over (subscribed issues), to fill the first pages.
func noise(n int) []string {
	var out []string
	for i := range n {
		out = append(out, note(fmt.Sprintf("s%d", i), "subscribed", "Issue",
			fmt.Sprintf("https://api.github.com/repos/example-org/example-repo/issues/%d", 100+i), "2026-11-02T10:00:00Z"))
	}
	return out
}

func pagedPR() *fakeNotifications {
	return &fakeNotifications{prs: map[string]string{api12: openPR(`{"login":"me"}`), "/repos/example-org/example-repo/issues/12": `{"comments":0}`},
		comments: map[string]string{}}
}

// A review request behind 50 newer notifications is on the second page: it comes in all the same, and only the
// first page is asked with If-Modified-Since.
func TestReviewRequestPastFirstPageComesIn(t *testing.T) {
	f := pagedPR()
	f.notifications = "[" + strings.Join(append(noise(50), note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1)), ",") + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC) }
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := things(t, c)["example-org/example-repo#12"]; !ok {
		t.Fatalf("the review request on the second page is not in the inbox: %v", things(t, c))
	}
	c.inbox.lastModified = "Mon, 02 Nov 2026 10:00:00 GMT"
	f.mu.Lock()
	f.sinceSeen = nil
	f.mu.Unlock()
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sinceSeen) != 2 || f.sinceSeen[0] == "" || f.sinceSeen[1] != "" {
		t.Fatalf("If-Modified-Since by page: %q", f.sinceSeen)
	}
}

// A thing still unread on GitHub but pushed to the second page by newer notifications is not read elsewhere.
func TestUnreadThingPushedToSecondPageStaysUnread(t *testing.T) {
	f := pagedPR()
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	c.poll(context.Background())
	if th, ok := things(t, c)["example-org/example-repo#12"]; !ok || th.Read {
		t.Fatalf("first poll: %+v %v", th, ok)
	}
	f.mu.Lock()
	f.notifications = "[" + strings.Join(append(noise(50), note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1)), ",") + "]"
	f.mu.Unlock()
	c.inbox.fullAt = time.Time{}
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if th := things(t, c)["example-org/example-repo#12"]; th.Read {
		t.Fatalf("still unread on GitHub but marked read: %+v", th)
	}
}

// When the pages stop early (the page cap, a page that fails, requests running low) the unread list is not
// whole, so nothing is marked read elsewhere; a whole read afterwards does.
func TestNotificationPagesStopEarlyMarkNothingRead(t *testing.T) {
	f := pagedPR()
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	c.poll(context.Background())
	f.notifications = "[" + strings.Join(noise(120), ",") + "]" // #12 read on GitHub, but on no page read below
	defer func(n int) { notificationPages = n }(notificationPages)
	for _, tc := range []struct {
		name     string
		pages    int
		fail     int
		rateLeft string
	}{{"page cap", 2, 0, ""}, {"page fails", 10, 2, ""}, {"requests low", 10, 0, "100"}} {
		notificationPages, f.failPage, f.rateLeft = tc.pages, tc.fail, tc.rateLeft
		c.inbox.fullAt = time.Time{}
		if _, _, err := c.poll(context.Background()); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if th := things(t, c)["example-org/example-repo#12"]; th.Read {
			t.Fatalf("%s: marked read from a partial list: %+v", tc.name, th)
		}
	}
	notificationPages, f.failPage, f.rateLeft = 10, 0, ""
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if th := things(t, c)["example-org/example-repo#12"]; !th.Read {
		t.Fatalf("all three pages read: %+v", th)
	}
}

func TestReplyComments(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{}, comments: map[string]string{}}
	f.notifications = "[]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	if err := c.Reply(context.Background(), connector.InboxReply{Thread: "example-org/example-repo#12", Text: "看过了"}); err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 1 || f.posted[0] != `/repos/example-org/example-repo/issues/12/comments {"body":"看过了"}` {
		t.Fatalf("%v", f.posted)
	}
	for _, bad := range []string{"notification:3", "../x#1", "example-org/example-repo#x"} {
		if err := c.Reply(context.Background(), connector.InboxReply{Thread: bad, Text: "x"}); err == nil {
			t.Errorf("%s was replied to", bad)
		}
	}
}

// An @ in a Discussion (GitHub sends no subject URL) or on a commit is a person's, not a CI run: it links to the
// discussions or the commit, and settling does not close it as an old per-notification CI item.
func TestDiscussionAndCommitMentionsAreNotCI(t *testing.T) {
	f := &fakeNotifications{}
	f.notifications = "[" + strings.Join([]string{
		note("77", "mention", "Discussion", "", t1),
		note("78", "mention", "Commit", "https://api.github.com/repos/example-org/example-repo/commits/abc123", t1),
	}, ",") + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	list, _ := c.Collect(context.Background())
	if len(list) != 2 {
		t.Fatalf("%d things: %+v", len(list), list)
	}
	want := map[string][2]string{ // title -> thread, URL
		"Subject 77": {"subject:example-org/example-repo@77", "https://github.com/example-org/example-repo/discussions"},
		"Subject 78": {"subject:example-org/example-repo@78", "https://github.com/example-org/example-repo/commit/abc123"},
	}
	var threads []string
	for _, th := range list {
		w := want[th.Title]
		if th.Thread != w[0] || th.URL != w[1] || th.Kind != "mention" || th.Sender == "GitHub Actions" ||
			strings.Contains(th.Context, "CI") || th.Tier != "action" || th.CanReply {
			t.Errorf("%s: thread %q url %q sender %q tier %q context %q", th.Title, th.Thread, th.URL, th.Sender, th.Tier, th.Context)
		}
		threads = append(threads, th.Thread)
	}
	if over := c.Settle(context.Background(), threads); len(over) != 0 {
		t.Errorf("settled %v", over)
	}
}

// A push or an edit bumps a PR's notification but adds no comment or review: the thing keeps its Last, so the hub
// takes no new message from it; a new review moves Last.
func TestPushOrEditIsNoNewMessage(t *testing.T) {
	const reviewAt, newer = "2026-11-02T09:10:00Z", "2026-11-02T09:40:00Z"
	f := &fakeNotifications{prs: map[string]string{api12: openPR(""), "/repos/example-org/example-repo/issues/12": `{"comments":0}`},
		comments: map[string]string{"/repos/example-org/example-repo/pulls/12/reviews": `[{"user":{"login":"carol"},"state":"COMMENTED",` +
			`"body":"Automated review found 2 issues.","submitted_at":"` + reviewAt + `"}]`}}
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t1) + "]"
	c := f.server(t)
	c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
	c.poll(context.Background())
	pr := things(t, c)["example-org/example-repo#12"]
	if messageLastTime(t, pr.Last) != reviewAt || pr.Preview != "评审了 Automated review found 2 issues." {
		t.Fatalf("after the review: %+v", pr)
	}

	// The author pushes a commit and edits the body: a later notification, no new comment or review.
	f.mu.Lock()
	f.prs[api12] = strings.Replace(openPR(""), "示例描述", "示例描述（改过）", 1)
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	f.mu.Unlock()
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if again := things(t, c)["example-org/example-repo#12"]; again.Last != pr.Last || !strings.Contains(again.Context, "示例描述（改过）") {
		t.Fatalf("a push or edit counted as a new message: Last %q -> %q\n%s", pr.Last, again.Last, again.Context)
	}

	// A new review is a new message.
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/pulls/12/reviews"] = `[{"user":{"login":"carol"},"state":"COMMENTED",` +
		`"body":"Automated review found 2 issues.","submitted_at":"` + reviewAt + `"},{"user":{"login":"carol"},"state":"APPROVED",` +
		`"body":"Looks good now.","submitted_at":"` + newer + `"}]`
	f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, "2026-11-02T09:41:00Z") + "]"
	f.mu.Unlock()
	c.inbox.fullAt = time.Time{}
	c.poll(context.Background())
	if last := things(t, c)["example-org/example-repo#12"]; messageLastTime(t, last.Last) != newer {
		t.Fatalf("a new review kept Last %q", last.Last)
	}
}

func TestInlineOnlyReviewAdvancesLast(t *testing.T) {
	const oldAt, inlineAt = "2026-11-02T09:10:00Z", "2026-11-02T09:40:00Z"
	const prJSON = `{"title":"Example change","state":"open","user":{"login":"example-author"},"body":"Example body","html_url":"https://github.com/example-org/example-repo/pull/12"}`
	const oldReview = `{"user":{"login":"example-reviewer"},"state":"COMMENTED","body":"Example review","submitted_at":"` + oldAt + `"}`
	for _, tt := range []struct {
		name, reviews, comments, body string
	}{
		{name: "older review", reviews: oldReview},
		{name: "older comment", comments: `{"user":{"login":"example-commenter"},"body":"Example comment","created_at":"` + oldAt + `"}`},
		{name: "no previous message"},
		{name: "whitespace body", reviews: oldReview, body: " \n\t"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeNotifications{
				prs: map[string]string{api12: prJSON, "/repos/example-org/example-repo/issues/12": `{"comments":0}`},
				comments: map[string]string{
					api12 + "/reviews": "[" + tt.reviews + "]",
					"/repos/example-org/example-repo/issues/12/comments": "[" + tt.comments + "]",
				},
			}
			if tt.comments != "" {
				f.prs["/repos/example-org/example-repo/issues/12"] = `{"comments":1}`
			}
			f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, "2026-11-02T09:11:00Z") + "]"
			c := f.server(t)
			c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
			if _, _, err := c.poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			before := things(t, c)["example-org/example-repo#12"]
			wantBefore := oldAt
			if tt.reviews == "" && tt.comments == "" {
				wantBefore = "2026-11-02T09:11:00Z"
			}
			if messageLastTime(t, before.Last) != wantBefore {
				t.Fatalf("before inline review: Last %q, want %q", before.Last, wantBefore)
			}

			// A submitted review can carry only inline comments, with no review-level body.
			inline := fmt.Sprintf(`{"user":{"login":"example-inline-reviewer"},"state":"COMMENTED","body":%q,"submitted_at":%q}`, tt.body, inlineAt)
			f.mu.Lock()
			f.comments[api12+"/reviews"] = "[" + strings.TrimPrefix(tt.reviews+",", ",") + inline + "]"
			f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, "2026-11-02T09:41:00Z") + "]"
			f.mu.Unlock()
			c.inbox.fullAt = time.Time{}
			if _, _, err := c.poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			after := things(t, c)["example-org/example-repo#12"]
			if messageLastTime(t, after.Last) != inlineAt {
				t.Errorf("inline-only review: Last %q, want submitted_at %q (not notification time)", after.Last, inlineAt)
			}
			if after.Preview != before.Preview || after.Sender != before.Sender || after.Context != before.Context ||
				after.Tier != before.Tier || after.Why != before.Why || after.Done != before.Done {
				t.Errorf("inline-only review changed display, tier or Done:\nbefore %+v\nafter %+v", before, after)
			}

			for i, change := range []string{"push", "title edit", "body edit", "label change"} {
				f.mu.Lock()
				switch change {
				case "title edit":
					f.prs[api12] = strings.Replace(f.prs[api12], "Example change", "Edited example change", 1)
				case "body edit":
					f.prs[api12] = strings.Replace(f.prs[api12], "Example body", "Edited example body", 1)
				case "label change":
					f.prs[api12] = strings.TrimSuffix(f.prs[api12], "}") + `,"labels":[{"name":"example-label"}]}`
				}
				f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, fmt.Sprintf("2026-11-02T10:%02d:00Z", i)) + "]"
				f.mu.Unlock()
				c.inbox.fullAt = time.Time{}
				if _, _, err := c.poll(context.Background()); err != nil {
					t.Fatal(err)
				}
				again := things(t, c)["example-org/example-repo#12"]
				if again.Last != after.Last {
					t.Errorf("%s: Last %q, want unchanged %q", change, again.Last, inlineAt)
				}
				if change == "title edit" && again.Title != "Edited example change" ||
					change == "body edit" && !strings.Contains(again.Context, "Edited example body") {
					t.Errorf("%s was not refreshed: %+v", change, again)
				}
			}
		})
	}
}

func TestUnsubmittedReviewsDoNotAdvanceLast(t *testing.T) {
	const oldAt = "2026-11-02T09:10:00Z"
	for _, tt := range []struct {
		name, state, submitted string
	}{
		{name: "pending", state: "PENDING", submitted: `,"submitted_at":"2026-11-02T09:40:00Z"`},
		{name: "commented missing time", state: "COMMENTED"},
		{name: "commented null time", state: "COMMENTED", submitted: `,"submitted_at":null`},
		{name: "commented zero time", state: "COMMENTED", submitted: `,"submitted_at":"0001-01-01T00:00:00Z"`},
		{name: "approved missing time", state: "APPROVED"},
		{name: "changes requested missing time", state: "CHANGES_REQUESTED"},
		{name: "dismissed", state: "DISMISSED", submitted: `,"submitted_at":"2026-11-02T09:40:00Z"`},
	} {
		for _, withOlder := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/older=%t", tt.name, withOlder), func(t *testing.T) {
				const notifiedAt = "2026-11-02T09:41:00Z"
				f := &fakeNotifications{
					prs:      map[string]string{api12: openPR(""), "/repos/example-org/example-repo/issues/12": `{"comments":0}`},
					comments: map[string]string{},
				}
				f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, notifiedAt) + "]"
				reviews := fmt.Sprintf(`{"user":{"login":"me"},"state":%q,"body":"Example unsubmitted review"%s}`, tt.state, tt.submitted)
				wantLast := notifiedAt
				if withOlder {
					reviews += `,{"user":{"login":"example-reviewer"},"state":"COMMENTED","body":"Example old review","submitted_at":"` + oldAt + `"}`
					wantLast = oldAt
				}
				f.comments[api12+"/reviews"] = "[" + reviews + "]"
				c := f.server(t)
				c.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }
				if _, _, err := c.poll(context.Background()); err != nil {
					t.Fatal(err)
				}
				got := things(t, c)["example-org/example-repo#12"]
				if messageLastTime(t, got.Last) != wantLast || got.Done != connector.DoneRead || strings.Contains(got.Context, "Example unsubmitted review") {
					t.Errorf("unsubmitted review counted: Last %q (want %q), Done %q, context %q", got.Last, wantLast, got.Done, got.Context)
				}
			})
		}
	}
}
