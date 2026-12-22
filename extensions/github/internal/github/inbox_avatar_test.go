package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The rows' pictures (nwverse/persona#10931) on made-up accounts: alice, bob and carol are other people, me is the
// account in use, example-org owns the repository. Avatar addresses carry GitHub's version (?v=4), which the ref keeps.

// fixtureNow is the afternoon of the fixtures' day (t1), as TestNotificationsBecomeThings has it.
func fixtureNow() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }

func avatarOf(id string) string { return "https://avatars.example.com/u/" + id + "?v=4" }

func userJSON(login, id string) string {
	return `{"login":"` + login + `","type":"User","avatar_url":"` + avatarOf(id) + `"}`
}

// ownedNote is note with the repository's owner, as GitHub sends it.
func ownedNote(id, reason, typ, url, updated string) string {
	var n map[string]any
	_ = json.Unmarshal([]byte(note(id, reason, typ, url, updated)), &n)
	n["repository"].(map[string]any)["owner"] = map[string]string{"login": "example-org", "type": "Organization", "avatar_url": avatarOf("100")}
	b, _ := json.Marshal(n)
	return string(b)
}

// A row shows the newest move by someone other than the user: past the user's own later comment, a review counts
// like a comment, and with no comment at all opening the thread is the move.
func TestRowAvatarIsTheLatestOtherActor(t *testing.T) {
	f := &fakeNotifications{prs: map[string]string{
		api12: `{"title":"Add the example","state":"open","user":` + userJSON("alice", "1") + `,"body":"示例",` +
			`"html_url":"https://github.com/example-org/example-repo/pull/12","requested_reviewers":[{"login":"me"}]}`,
		"/repos/example-org/example-repo/issues/12": `{"comments":2}`,
		api7: `{"title":"Example bug","state":"open","user":` + userJSON("bob", "2") + `,"body":"出错了",` +
			`"html_url":"https://github.com/example-org/example-repo/issues/7","comments":0}`,
	}, comments: map[string]string{
		"/repos/example-org/example-repo/issues/12/comments": `[` +
			`{"id":1,"user":` + userJSON("bob", "2") + `,"body":"请看一下","created_at":"2026-11-02T08:00:00Z"},` +
			`{"id":2,"user":` + userJSON("me", "9") + `,"body":"我看看","created_at":"2026-11-02T08:40:00Z"}]`,
	}, reviews: map[string][]string{
		"/repos/example-org/example-repo/pulls/12/reviews": {
			`{"id":3,"user":` + userJSON("carol", "3") + `,"state":"APPROVED","body":"","submitted_at":"2026-11-02T08:20:00Z"}`},
	}}
	f.notifications = "[" + strings.Join([]string{
		ownedNote("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1),
		ownedNote("2", "assign", "Issue", "https://api.github.com"+api7, t1),
	}, ",") + "]"
	c := f.server(t)
	c.now = fixtureNow
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := things(t, c)
	if a := got["example-org/example-repo#12"].Avatar; a != "avatar:carol:4" {
		t.Errorf("PR #12 (me, carol, bob, alice, newest first): avatar %q, want carol's", a)
	}
	if a := got["example-org/example-repo#7"].Avatar; a != "avatar:bob:4" {
		t.Errorf("issue #7 opened by bob, no comments: avatar %q, want bob's", a)
	}
}

// When every move on the thread is the user's own, the row shows the repository owner's picture, which Media serves
// at once: from the address the notification gave, and after a restart by asking GitHub for the owner, never from
// the conversation page.
func TestRowAvatarOfTheUsersOwnThreadIsTheRepositoryOwners(t *testing.T) {
	var fetched []string
	img := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetched = append(fetched, r.URL.Path)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG" + r.URL.Path))
	}))
	t.Cleanup(img.Close)
	f := &fakeNotifications{prs: map[string]string{
		api12: `{"title":"My change","state":"open","user":` + userJSON("me", "9") + `,"body":"示例",` +
			`"html_url":"https://github.com/example-org/example-repo/pull/12"}`,
		"/repos/example-org/example-repo/issues/12": `{"comments":1}`,
		"/users/example-org":                        `{"login":"example-org","type":"Organization","avatar_url":"` + img.URL + `/u/100?v=4"}`,
	}, comments: map[string]string{
		"/repos/example-org/example-repo/issues/12/comments": `[{"id":1,"user":` + userJSON("me", "9") + `,"body":"补充说明","created_at":"2026-11-02T08:00:00Z"}]`,
	}}
	n := ownedNote("1", "author", "PullRequest", "https://api.github.com"+api12, t1)
	f.notifications = "[" + strings.ReplaceAll(n, avatarOf("100"), img.URL+"/u/100?v=4") + "]"
	c := f.server(t)
	c.now = fixtureNow
	c.client = img.Client()
	ctx := context.Background()
	if _, _, err := c.poll(ctx); err != nil {
		t.Fatal(err)
	}
	ref := things(t, c)["example-org/example-repo#12"].Avatar
	if ref != "avatar:example-org:4" {
		t.Fatalf("my own PR with only my comment: avatar %q, want the repository owner's", ref)
	}
	if m, err := c.Media(ctx, ref); err != nil || string(m.Data) != "\x89PNG/u/100" {
		t.Fatalf("Media(%s) = %+v %v", ref, m, err)
	}
	c.etags.mu.Lock()
	c.etags.avatars = nil // what a restart forgets
	c.etags.mu.Unlock()
	if m, err := c.Media(ctx, ref); err != nil || string(m.Data) != "\x89PNG/u/100" {
		t.Fatalf("Media(%s) after a restart = %+v %v", ref, m, err)
	}
	for _, r := range f.requests {
		if strings.Contains(r, "/timeline") || strings.Contains(r, "/events") {
			t.Fatalf("the conversation page was read: %v", f.requests)
		}
	}
	if len(fetched) != 2 {
		t.Fatalf("avatar host asked %v", fetched)
	}
}

// A CI failure (GitHub Actions) has nobody behind it: its row shows the repository owner's picture.
func TestRowAvatarOfACIFailureIsTheRepositoryOwners(t *testing.T) {
	f := &fakeCI{branches: map[string]bool{"main": true}}
	f.note("1", "CI workflow run failed for main branch", "example-org/example-repo")
	f.notifications[0]["repository"] = map[string]any{"full_name": "example-org/example-repo", "html_url": "https://github.com/example-org/example-repo",
		"owner": map[string]string{"login": "example-org", "type": "Organization", "avatar_url": avatarOf("100")}}
	c := f.server(t)
	if _, _, err := c.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	th := things(t, c)["ci:example-org/example-repo@main"]
	if th.Sender != "GitHub Actions" || th.Avatar != "avatar:example-org:4" {
		t.Fatalf("CI failure: sender %q avatar %q, want the repository owner's", th.Sender, th.Avatar)
	}
}
