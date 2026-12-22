package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestApplyNotificationsPrunesExpiredCIState(t *testing.T) {
	var inbox Inbox
	p := inbox.Poller(nil, Rules{}, InboxIO{Account: func(context.Context) string { return "me" }})

	now := time.Now().UTC()
	expiredThread := CIThread("example-org/example-repo", "old-branch")
	freshThread := CIThread("example-org/example-repo", "active-branch")

	inbox.mu.Lock()
	inbox.things = map[string]*InboxThing{
		expiredThread: {Thread: expiredThread, At: now.Add(-ForgetAfter - time.Hour)},
		freshThread:   {Thread: freshThread, At: now.Add(-time.Hour)},
	}
	inbox.marks = map[string]*readMark{
		expiredThread: {notified: now.Add(-ForgetAfter - time.Hour)},
		freshThread:   {notified: now.Add(-time.Hour)},
	}
	inbox.ci = map[string]*ciMeta{
		expiredThread: {repo: "example-org/example-repo", branch: "old-branch"},
		freshThread:   {repo: "example-org/example-repo", branch: "active-branch"},
	}
	inbox.mu.Unlock()

	p.ApplyNotifications(context.Background(), nil, true, now)

	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if _, ok := inbox.things[expiredThread]; ok {
		t.Errorf("expired CI thread still in st.things")
	}
	if _, ok := inbox.marks[expiredThread]; ok {
		t.Errorf("expired CI thread still in st.marks")
	}
	if _, ok := inbox.ci[expiredThread]; ok {
		t.Errorf("expired CI thread leaked in st.ci")
	}
	if _, ok := inbox.things[freshThread]; !ok {
		t.Errorf("fresh CI thread removed from st.things")
	}
	if _, ok := inbox.ci[freshThread]; !ok {
		t.Errorf("fresh CI thread removed from st.ci")
	}
}

func TestFollowUpCISkipsConcurrentlyPrunedOrCompletedItems(t *testing.T) {
	var inbox Inbox
	now := time.Now().UTC()
	threadA := CIThread("example-org/example-repo", "a-branch")
	threadB := CIThread("example-org/example-repo", "b-branch")
	threadC := CIThread("example-org/example-repo", "c-branch")

	inbox.mu.Lock()
	inbox.things = map[string]*InboxThing{
		threadA: {Thread: threadA, At: now.Add(-time.Hour)},
		threadB: {Thread: threadB, At: now.Add(-ForgetAfter - time.Hour)},
		threadC: {Thread: threadC, At: now.Add(-time.Hour)},
	}
	inbox.marks = map[string]*readMark{
		threadA: {notified: now.Add(-time.Hour)},
		threadB: {notified: now.Add(-ForgetAfter - time.Hour)},
		threadC: {notified: now.Add(-time.Hour)},
	}
	inbox.ci = map[string]*ciMeta{
		threadA: {repo: "example-org/example-repo", branch: "a-branch"},
		threadB: {repo: "example-org/example-repo", branch: "b-branch"},
		threadC: {repo: "example-org/example-repo", branch: "c-branch"},
	}
	inbox.mu.Unlock()

	var p *Poller
	var pruned bool
	req := func(ctx context.Context, method, path string, _ http.Header, out any) (int, http.Header, error) {
		if strings.Contains(path, "b-branch") || strings.Contains(path, "c-branch") {
			t.Fatalf("unexpected follow-up request for pruned/completed branch: %s %s", method, path)
		}
		if !pruned {
			pruned = true
			// Concurrently prune expired threadB and mark threadC done under the same epoch.
			p.ApplyNotifications(ctx, nil, true, now)
			inbox.mu.Lock()
			if tc := inbox.things[threadC]; tc != nil {
				tc.Done = "read"
			}
			inbox.mu.Unlock()
		}
		if strings.Contains(path, "/actions/runs") {
			raw := `{"workflow_runs":[{"name":"ci","status":"completed","conclusion":"success","updated_at":"` + now.Format(time.RFC3339) + `"}]}`
			return http.StatusOK, nil, json.Unmarshal([]byte(raw), out)
		}
		t.Fatalf("unexpected request: %s %s", method, path)
		return http.StatusNotFound, nil, nil
	}
	p = inbox.Poller(req, Rules{}, InboxIO{
		Account:   func(context.Context) string { return "me" },
		RatesLow:  func() bool { return false },
		CIRecheck: time.Minute,
	})

	if !p.FollowUpCI(context.Background()) {
		t.Fatal("expected FollowUpCI to mark a-branch done")
	}
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if got := inbox.things[threadA]; got == nil || got.Done != "read" {
		t.Fatalf("threadA = %+v, want Done=read", got)
	}
	if _, ok := inbox.ci[threadB]; ok {
		t.Fatal("threadB should remain pruned from st.ci")
	}
}

// tierOf is the tier the rules give a PR / issue notification (reason) by who made the newest move, "" when they
// cannot tell (a person's ordinary comment on my PR: the model decides).
func tierOf(reason string, author User, moves []move) (tier string, why string) {
	var last *move
	if len(moves) > 0 {
		last = &moves[len(moves)-1]
	}
	return tierOfMove(reason, author, last)
}

// People's asks need me; bots' are FYI; what the rules cannot tell is the model's.
func TestTierOfPeopleAndBots(t *testing.T) {
	alice, bot := User{Login: "alice"}, User{Login: "ci-bot[bot]", Type: "Bot"}
	for _, tc := range []struct {
		reason string
		author User
		moves  []move
		tier   string
	}{
		{"review_requested", alice, nil, "action"},
		{"review_requested", User{Login: "dependabot[bot]"}, nil, "fyi"},
		{"mention", alice, []move{{who: "bob"}}, "action"},
		{"mention", alice, []move{{who: "ci-bot[bot] (bot)", bot: true}}, "fyi"},
		{"assign", bot, nil, "action"},
		{"team_mention", alice, nil, "fyi"},
		{"author", alice, []move{{who: "bob", state: "CHANGES_REQUESTED"}}, "action"},
		{"author", alice, []move{{who: "bob", state: "APPROVED"}}, "fyi"},
		{"author", alice, []move{{who: "ci-bot[bot] (bot)", bot: true}}, "fyi"},
		{"author", alice, []move{{who: "bob"}}, ""},
	} {
		if tier, _ := tierOf(tc.reason, tc.author, tc.moves); string(tier) != tc.tier {
			t.Errorf("%s %+v: %q, want %q", tc.reason, tc.moves, tier, tc.tier)
		}
	}
}
