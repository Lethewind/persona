package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestNotificationsOnlyTokenAllowsReadOnlyGraphQL(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "notifications")
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"login":"me","id":1}`))
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"me"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.check(context.Background())
	if c.canWrite() {
		t.Fatal("notifications-only token was treated as writable")
	}

	var out struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	if err := c.graphQL(context.Background(), `query { viewer { login } }`, nil, &out); err != nil || out.Viewer.Login != "me" {
		t.Fatalf("read-only GraphQL was blocked: %+v %v", out, err)
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("GraphQL query posts=%d, want 1", got)
	}

	mutation := `mutation($id: ID!) { resolveReviewThread(input: {threadId: $id}) { thread { id } } }`
	if err := c.graphQL(context.Background(), mutation, nil, &out); !errors.Is(err, errWritePermission) {
		t.Fatalf("GraphQL mutation error=%v, want write permission refusal", err)
	}
	comment := json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"ok"}`)
	if _, err := c.Do(context.Background(), "github_comment", comment); !errors.Is(err, errWritePermission) {
		t.Fatalf("REST write error=%v, want write permission refusal", err)
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("blocked writes reached GitHub; posts=%d", got)
	}
}

func TestReadOnlyGraphQLClassification(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{`query { viewer { login } }`, true},
		{`{ viewer { login } }`, true},
		{`query { viewer { login } } # mutation in a comment`, true},
		{`query { search(query: "mutation", type: ISSUE, first: 1) { issueCount } }`, true},
		{`query($mutation: String!) { viewer { login } }`, true},
		{`mutation { addStar(input: {}) { clientMutationId } }`, false},
		{`query { viewer { login } } mutation { addStar(input: {}) { clientMutationId } }`, false},
		{`subscription { viewer { login } }`, false},
	} {
		body, _ := json.Marshal(struct {
			Query string `json:"query"`
		}{Query: tc.query})
		if got := readOnlyGraphQL(body); got != tc.want {
			t.Errorf("readOnlyGraphQL(%q)=%v, want %v", tc.query, got, tc.want)
		}
	}
	if readOnlyGraphQL([]byte(`{"query":`)) || readOnlyGraphQL([]byte(`{}`)) {
		t.Fatal("malformed or empty GraphQL request was allowed as read-only")
	}
}

func setQuota(h http.Header, resource string, left, limit int, reset time.Time) {
	if resource != "" {
		h.Set("X-RateLimit-Resource", resource)
	}
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(left))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
}

func TestNoteRateByResourceIgnoresNonCoreQuotas(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		resource           string
		left, limit        int
		coreLow, searchLow bool
	}{
		{"core", 100, 5000, true, false},
		{"", 100, 5000, true, false},
		{"core", 4900, 5000, false, false},
		{"search", 2, 30, false, true},
		{"graphql", 10, 5000, false, false},
	} {
		c := &Connector{authGen: 1}
		h := http.Header{}
		setQuota(h, tc.resource, tc.left, tc.limit, reset)
		c.noteRateFor(1, h)
		if c.ratesLow() != tc.coreLow || c.searchQuotaLow() != tc.searchLow {
			t.Errorf("%q: core low=%v search low=%v, want %v/%v", tc.resource, c.ratesLow(), c.searchQuotaLow(), tc.coreLow, tc.searchLow)
		}
	}

	c := &Connector{authGen: 1}
	core := http.Header{}
	setQuota(core, "core", 100, 5000, reset)
	c.noteRateFor(1, core)
	graphQL := http.Header{}
	setQuota(graphQL, "graphql", 4900, 5000, time.Now().Add(2*time.Hour))
	c.noteRateFor(1, graphQL)
	if !c.ratesLow() || c.limitedUntil(time.Now()).Unix() != reset.Unix() {
		t.Fatal("a successful GraphQL quota answer cleared or replaced the core-low state")
	}
}

func TestLimitedUntilUsesLaterCoreResetOrPause(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	c := &Connector{authGen: 1, rateLow: true, rateReset: reset}
	if got := c.limitedUntil(now); !got.Equal(reset) {
		t.Fatalf("limitedUntil=%v, want core reset %v", got, reset)
	}
	paused := now.Add(10 * time.Minute)
	c.pausedUntil = paused
	if got := c.limitedUntil(now); !got.Equal(reset) {
		t.Fatalf("limitedUntil=%v, want later core reset %v", got, reset)
	}
	c.rateLow = false
	if got := c.limitedUntil(now); !got.Equal(paused) {
		t.Fatalf("limitedUntil=%v, want pause end %v", got, paused)
	}
}

func TestInboxPollAndDetailsWaitForPause(t *testing.T) {
	f := &fakeNotifications{
		notifications: "[" + note("1", "review_requested", "PullRequest", "https://api.github.com"+api12, t1) + "]",
		prs:           map[string]string{api12: openPR(`{"login":"me"}`)},
		comments:      map[string]string{},
		limitedPath:   "/notifications",
	}
	c := f.server(t)
	wait, moved, err := c.poll(context.Background())
	if err != nil || moved || wait < 9*time.Minute {
		t.Fatalf("rate-limited first poll: wait=%s moved=%v err=%v", wait, moved, err)
	}
	f.mu.Lock()
	before := len(f.requests)
	f.mu.Unlock()
	wait, moved, err = c.poll(context.Background())
	if err != nil || moved || wait < 9*time.Minute {
		t.Fatalf("paused poll: wait=%s moved=%v err=%v", wait, moved, err)
	}
	assertNoNewRequests(t, f, before)

	// A pause recorded by another read also stops this round's thread details.
	c.mu.Lock()
	c.pausedUntil = time.Now().Add(10 * time.Minute)
	c.mu.Unlock()
	var ns []notification
	if err := json.Unmarshal([]byte(f.notifications), &ns); err != nil {
		t.Fatal(err)
	}
	_, _, moreDetails := c.applyNotifications(context.Background(), ns, true, time.Now(), c.authGeneration(), c.inbox.optionsGen)
	if !moreDetails {
		t.Fatal("skipped details were not left for the next poll")
	}
	assertNoNewRequests(t, f, before)
}

func assertNoNewRequests(t *testing.T, f *fakeNotifications, before int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != before {
		t.Fatalf("requests during pause: %v", f.requests[before:])
	}
}
