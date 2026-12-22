package github

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func pollInbox(t *testing.T, c *Connector) {
	t.Helper()
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestIncrementalPollUsesSinceAndOnlyFullPollSettles(t *testing.T) {
	f := pagedPR()
	f.prs[api7] = `{"title":"Synthetic issue","state":"open","comments":0}`
	pr := func(stamp string) string {
		return note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, stamp)
	}
	issue := note("2", "assign", "Issue", "https://api.github.com"+api7, t1)
	discussion := note("3", "mention", "Discussion", "", t1)
	now, _ := time.Parse(time.RFC3339, t2)
	// Older than retention, but still unread until a complete list says otherwise.
	issue = strings.Replace(issue, t1, now.Add(-forgetAfter-time.Hour).Format(time.RFC3339), 1)
	f.notifications = "[" + pr(t1) + "," + discussion + "," + issue + "]"
	c := f.server(t)
	c.now = func() time.Time { return now }
	pollInbox(t, c)
	start := now

	f.mu.Lock()
	f.notifications = "[" + strings.Join(append([]string{pr(t2)}, noise(60)...), ",") + "]"
	f.notifications = strings.ReplaceAll(f.notifications, "2026-11-02T10:00:00Z", t1)
	f.queries, f.sinceSeen = nil, nil
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	f.mu.Lock()
	queries, validators := slices.Clone(f.queries), slices.Clone(f.sinceSeen)
	f.mu.Unlock()
	if len(queries) != 1 || len(validators) != 1 || validators[0] == "" {
		t.Fatalf("incremental poll should request one conditional page: queries=%v, headers=%v", queries, validators)
	}
	q, _ := url.ParseQuery(queries[0])
	since, err := time.Parse(time.RFC3339, q.Get("since"))
	if err != nil || !since.Before(start) || start.Sub(since) > time.Minute || q.Get("per_page") != "50" {
		t.Fatalf("incremental query %q should overlap the previous poll start %s", queries[0], start)
	}
	got := things(t, c)
	if !got["example-org/example-repo#12"].At.Equal(start) {
		t.Fatal("incremental poll missed an update at the previous poll boundary")
	}
	if old, ok := got["example-org/example-repo#7"]; !ok || old.Read {
		t.Fatalf("incremental poll settled an absent item: %+v, present=%v", old, ok)
	}
	const discussionThread = "subject:example-org/example-repo@3"
	if d, ok := got[discussionThread]; !ok || d.Read {
		t.Fatalf("incremental poll marked an omitted discussion read: %+v", d)
	}

	f.mu.Lock()
	f.queries, f.sinceSeen = nil, nil
	f.mu.Unlock()
	now = start.Add(fullEvery)
	pollInbox(t, c)
	f.mu.Lock()
	queries, validators = slices.Clone(f.queries), slices.Clone(f.sinceSeen)
	f.mu.Unlock()
	if len(queries) != 2 || strings.Contains(strings.Join(queries, " "), "since=") || strings.Join(validators, "") != "" {
		t.Fatalf("full poll should read both pages without validators: queries=%v, headers=%v", queries, validators)
	}
	got = things(t, c)
	if _, ok := got["example-org/example-repo#7"]; ok {
		t.Fatal("full poll failed to expire an absent item past retention")
	}
	if !got[discussionThread].Read {
		t.Fatal("full poll failed to mark an absent discussion read")
	}
}

func TestIncrementalPollRetriesFailedPage(t *testing.T) {
	f := pagedPR()
	start, _ := time.Parse(time.RFC3339, t1)
	now := start
	f.notifications = "[]"
	c := f.server(t)
	c.now = func() time.Time { return now }
	pollInbox(t, c)

	f.mu.Lock()
	f.notifications = "[" + strings.Join(append(noise(50), note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1)), ",") + "]"
	f.failPage = 2
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if len(things(t, c)) != 0 {
		t.Fatal("item from a failed page was published")
	}

	f.mu.Lock()
	f.failPage, f.notModified = 0, true
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if _, ok := things(t, c)["example-org/example-repo#12"]; !ok {
		t.Fatal("failed page was lost after the next incremental poll")
	}
}

func TestIncrementalPollDrainsDetailBudget(t *testing.T) {
	f := pagedPR()
	start, _ := time.Parse(time.RFC3339, t1)
	now := start
	f.notifications = "[]"
	f.prs[api7] = `{"title":"Synthetic issue","state":"open"}`
	c := f.server(t)
	c.now = func() time.Time { return now }
	pollInbox(t, c)

	old := maxDetails
	maxDetails = 1
	t.Cleanup(func() { maxDetails = old })
	f.mu.Lock()
	f.notifications = "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "," +
		note("2", "assign", "Issue", "https://api.github.com"+api7, t1) + "]"
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if got := things(t, c); len(got) != 1 {
		t.Fatalf("first incremental poll should use one detail read, got %d items", len(got))
	}

	f.mu.Lock()
	f.notModified = true
	f.mu.Unlock()
	now = now.Add(time.Minute)
	pollInbox(t, c)
	if got := things(t, c); len(got) != 2 {
		t.Fatalf("second incremental poll missed work left by the detail budget: %+v", got)
	}
}

func TestInboxStateRestoresWithoutReadingDetails(t *testing.T) {
	f, c := cursorSaveFixture(t)
	dir := t.TempDir()
	c.WithDataDir(dir)
	raw := json.RawMessage(`{"muted_repos":["example-org/other"]}`)
	if err := c.SetOptions(raw); err != nil {
		t.Fatal(err)
	}
	pollInbox(t, c)
	want := things(t, c)
	if len(want) != 2 {
		t.Fatalf("initial poll should publish two items, got %d", len(want))
	}

	restarted := f.server(t)
	restarted.now = c.now
	restarted.WithDataDir(dir)
	if got := things(t, restarted); len(got) != 0 {
		t.Fatalf("collect before options replay restored items from a different policy: %+v", got)
	}
	if err := restarted.SetOptions(raw); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	before := len(f.requests)
	f.mu.Unlock()
	if got := things(t, restarted); !reflect.DeepEqual(got, want) {
		t.Fatalf("authenticated collect before polling: got %+v, want %+v", got, want)
	}
	if err := restarted.SetOptions(restarted.Options()); err != nil {
		t.Fatal(err)
	}
	pollInbox(t, restarted)
	f.mu.Lock()
	requests := slices.Clone(f.requests[before:])
	f.mu.Unlock()
	if !slices.Contains(requests, "GET /notifications") || slices.ContainsFunc(requests, func(request string) bool {
		return strings.HasPrefix(request, "GET /repos/")
	}) {
		t.Fatalf("restart should scan notifications without reading unchanged details: %v", requests)
	}
	if got := things(t, restarted); !reflect.DeepEqual(got, want) {
		t.Fatalf("restart changed collected items: got %+v, want %+v", got, want)
	}

	path := filepath.Join(dir, inboxFile)
	marker := time.Unix(1_000_000, 0)
	if err := os.Chtimes(path, marker, marker); err != nil {
		t.Fatal(err)
	}
	pollInbox(t, restarted)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(marker) {
		t.Fatal("unchanged poll rewrote the snapshot")
	}

	f.mu.Lock()
	f.accountID, f.notifications = 2, "[]"
	f.mu.Unlock()
	other := f.server(t)
	other.now = c.now
	other.WithDataDir(dir)
	if err := other.SetOptions(raw); err != nil {
		t.Fatal(err)
	}
	pollInbox(t, other)
	if got := things(t, other); len(got) != 0 {
		t.Fatalf("another account restored private items: %+v", got)
	}
}

func TestInboxStateInvalidSnapshotStartsEmpty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		corrupt func([]byte) []byte
	}{
		{"malformed", func([]byte) []byte { return []byte(`{"version":`) }},
		{"unknown version", func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), `"version":1`, `"version":999`, 1))
		}},
		{"missing things", func(raw []byte) []byte {
			var data map[string]json.RawMessage
			_ = json.Unmarshal(raw, &data)
			delete(data, "things")
			out, _ := json.Marshal(data)
			return out
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, initial := newestMessageFixture(t)
			dir := t.TempDir()
			path := filepath.Join(dir, inboxFile)
			at, _ := time.Parse(time.RFC3339, t2)
			initial.now = func() time.Time { return at }
			initial.WithDataDir(dir)
			pollInbox(t, initial)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if writeErr := os.WriteFile(path, tc.corrupt(raw), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
			c := f.server(t).WithDataDir(dir)
			c.now = initial.now
			if got := things(t, c); len(got) != 0 {
				t.Fatalf("invalid snapshot restored things: %+v", got)
			}
			f.mu.Lock()
			before := len(f.requests)
			f.mu.Unlock()
			pollInbox(t, c)
			f.mu.Lock()
			requests := slices.Clone(f.requests[before:])
			f.mu.Unlock()
			if got := things(t, c); len(got) != 1 || !slices.Contains(requests, "GET "+api12) {
				t.Fatalf("invalid snapshot prevented a fresh read: things=%+v, requests=%v", got, requests)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var version struct{ Version int }
			if decodeErr := json.Unmarshal(saved, &version); decodeErr != nil || version.Version != 1 {
				t.Fatalf("poll did not replace invalid snapshot: version=%d, err=%v", version.Version, decodeErr)
			}
		})
	}
}

func TestInboxStateRestoresCIFollowUp(t *testing.T) {
	f := &fakeCI{}
	f.note("1", "CI workflow run failed for feat/x branch", "example-org/example-repo")
	dir := t.TempDir()
	pollInbox(t, f.server(t).WithDataDir(dir))
	restarted := f.server(t).WithDataDir(dir)
	const thread = "ci:example-org/example-repo@feat/x"
	if got, ok := things(t, restarted)[thread]; !ok || got.Done != "" {
		t.Fatalf("restart should restore an open CI item: %+v", got)
	}
	old := ciRecheck
	ciRecheck = 0
	t.Cleanup(func() { ciRecheck = old })
	f.mu.Lock()
	f.prMerged, f.notifications = true, nil
	f.mu.Unlock()
	pollInbox(t, restarted)
	if got := things(t, restarted)[thread]; got.Done != "read" {
		t.Fatalf("CI follow-up should close the restored item after the PR merges: %+v", got)
	}
}

func TestInboxDetailsRevalidateWithETags(t *testing.T) {
	f, c := newestMessageFixture(t)
	f.mu.Lock()
	f.comments["/repos/example-org/example-repo/issues/12/comments"] = `[{"id":42,"user":{"login":"alex"},"body":"Synthetic comment","created_at":"` + t1 + `"}]`
	f.reviews = map[string][]string{api12 + "/reviews": {`{"id":43,"state":"APPROVED","user":{"login":"blair"},"body":"Synthetic review","submitted_at":"` + t1 + `"}`}}
	f.etags = map[string]string{
		api12: `"pull"`, "/repos/example-org/example-repo/issues/12": `"issue"`,
		"/repos/example-org/example-repo/issues/12/comments": `"comments"`, api12 + "/reviews": `"reviews"`,
	}
	f.mu.Unlock()
	at, _ := time.Parse(time.RFC3339, t2)
	c.now = func() time.Time { return at }
	pollInbox(t, c)
	before := things(t, c)[newestMessageThread]
	replaceNewestMessageData(t, f, c, func() {
		f.notifications = "[" + note("1", "author", "PullRequest", "https://api.github.com"+api12, t2) + "]"
	})
	after := things(t, c)[newestMessageThread]
	f.mu.Lock()
	hits := f.notModifiedDetails
	f.mu.Unlock()
	if hits != 4 || !after.At.After(before.At) || after.Last != before.Last ||
		after.Title != before.Title || after.Context != before.Context || !strings.Contains(after.Context, "Synthetic comment") ||
		!strings.Contains(after.Context, "Synthetic review") {
		t.Fatalf("expected four 304 responses and cached details, got %d responses and %+v", hits, after)
	}
}
