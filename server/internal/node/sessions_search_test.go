//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// searchTestNode is a node ready to scan both Claude transcripts (under its own ~/.claude/projects, as
// searchClaudeCandidates reads them) and Codex rollouts (under its own ~/.codex, configured as the one Codex home
// searchCodexCandidates/searchCodexAppCandidates read, as every other Codex test configures one with writeRollout).
func searchTestNode(t *testing.T) *Node {
	t.Helper()
	n := codexTestNode(t)
	n.codices = newCodexRegistry()
	n.configureCodex(proto.CodexConfig{Homes: []string{filepath.Join(n.home, ".codex")}})
	return n
}

// listCodexUntil runs the node's session list, as a running node does every second, until it lists Codex thread
// thread, and returns the session id it lists it under. One pass is not always enough: while the node still indexes
// the Codex home in the background, a pass lists the App's chats from its last read of the App database, which is
// empty at first.
func listCodexUntil(t *testing.T, n *Node, thread string) string {
	t.Helper()
	var id string
	waitFor(t, "the node to list Codex thread "+thread, func() bool {
		for _, s := range n.codexSessions(map[string]bool{}) {
			if s.SourceThreadID == thread {
				id = s.SessionID
				return true
			}
		}
		return false
	})
	return id
}

// searchParent is a line's "parentUuid" field: null for the first line of a chain, else the quoted parent uuid —
// the same convention internal/transcript/branch_test.go's tline uses for the same shapes.
func searchParent(p string) string {
	if p == "" {
		return "null"
	}
	return fmt.Sprintf("%q", p)
}

func searchTS(n int) string { return fmt.Sprintf("2026-12-04T10:%02d:%02dZ", n/60, n%60) }

// searchUserLine is one user message, at the top level cwd (as writePersonaTranscript's own lines carry it, which
// claudeAgentEligible's title/cwd read already relies on in other tests).
func searchUserLine(uuid, parent, cwd, text string, n int) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"parentUuid":%s,"timestamp":%q,"cwd":%q,"message":{"role":"user","content":%q}}`,
		uuid, searchParent(parent), searchTS(n), cwd, text)
}

func searchReplyLine(uuid, parent, text string, n int) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"parentUuid":%s,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`,
		uuid, searchParent(parent), searchTS(n), text)
}

func searchTurnEndLine(uuid, parent string, n int) string {
	return fmt.Sprintf(`{"type":"system","subtype":"turn_duration","uuid":%q,"parentUuid":%s,"timestamp":%q,"durationMs":1000}`,
		uuid, searchParent(parent), searchTS(n))
}

// writeSearchTranscript writes a Claude transcript of id under dir (a projects/<project> directory), its lines
// already built (searchUserLine/searchReplyLine/searchTurnEndLine), last modified age ago.
func writeSearchTranscript(t *testing.T, dir, id string, age time.Duration, lines []string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

func findSearchSession(reply devicewire.SessionsSearchReply, id string) *devicewire.SearchSession {
	for i := range reply.Sessions {
		if reply.Sessions[i].SessionID == wireids.SessionID(id) {
			return &reply.Sessions[i]
		}
	}
	return nil
}

// A hit's item_id/seq must be the real coordinates session.items itself uses: sessions.search answers nothing a
// client could not open the normal way (docs/plans/plan-session-search.md "Answer").
func TestSessionsSearchHitOpensThroughSessionItems(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-svc-a")
	const id = "11111111-2222-4333-8444-555555555501"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", "/work/svc-a", "look at the login flow", 1),
		searchReplyLine("a1", "u1", "I will check zephyrlog42 in the handler", 2),
		searchTurnEndLine("t1", "a1", 3),
	})

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "zephyrlog42"})
	if err != nil {
		t.Fatal(err)
	}
	sess := findSearchSession(reply, id)
	if sess == nil || len(sess.Hits) == 0 {
		t.Fatalf("no hit for the session, reply=%+v", reply)
	}
	h := sess.Hits[0]
	if h.ItemID == "" || h.Seq == 0 {
		t.Fatalf("hit is not addressable: %+v", h)
	}

	raw, err := n.handleMethod(t.Context(), "session.items", json.RawMessage(fmt.Sprintf(`{"session_id":%q}`, id)))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("session.items result type %T", raw)
	}
	items, _ := m["items"].([]proto.Item)
	var found *proto.Item
	for i := range items {
		if items[i].ID == string(h.ItemID) && items[i].Seq == h.Seq {
			found = &items[i]
		}
	}
	if found == nil {
		t.Fatalf("hit item_id=%q seq=%d does not open through session.items (items=%+v)", h.ItemID, h.Seq, items)
	}
	if !strings.Contains(found.Text, "zephyrlog42") {
		t.Fatalf("the item session.items opened does not carry the match: %q", found.Text)
	}
}

// Two words that each live in a different item of the same session must never combine into one hit: sessions.search
// matches an item's own text (chatsearch.Holds on that item alone), never the session's text as a whole.
func TestSessionsSearchDoesNotCombineWordsAcrossItems(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-svc-b")
	const id = "22222222-3333-4444-8555-666666666602"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", "/work/svc-b", "alphaword issue report", 1),
		searchReplyLine("a1", "u1", "betaword fix applied", 2),
		searchTurnEndLine("t1", "a1", 3),
	})

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "alphaword betaword"})
	if err != nil {
		t.Fatal(err)
	}
	if sess := findSearchSession(reply, id); sess != nil {
		t.Fatalf("words from two different items combined into a hit: %+v", sess)
	}
}

// A platform's run is excluded from sessions.search exactly as it is from the session list (agentFiltered); a
// sibling session with the same keyword, not given the platform's marks, still matches — proving the exclusion is
// the eligibility rule, not an accidental miss of the word itself.
func TestSessionsSearchExcludesPlatformFilteredRun(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(n.home, ".bot", "skill-bundles", "v5", "abc")
	const (
		filteredID = "33333333-4444-4555-8666-777777777701"
		mineID     = "33333333-4444-4555-8666-777777777702"
	)
	writeClaudeTranscript(t, dir, filteredID, "fix the quuxmatch93 bug", []string{bundle}, time.Hour)
	writeClaudeTranscript(t, dir, mineID, "fix the quuxmatch93 bug", nil, time.Hour)
	n.listPolicy.SetFilters(platformFilters)
	forgetOfflineScan()
	t.Cleanup(func() { n.listPolicy.SetFilters(nil); forgetOfflineScan() })

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "quuxmatch93"})
	if err != nil {
		t.Fatal(err)
	}
	if findSearchSession(reply, filteredID) != nil {
		t.Fatal("a platform-filtered run was searched")
	}
	if findSearchSession(reply, mineID) == nil {
		t.Fatalf("the user's own matching session is missing: %+v", reply.Sessions)
	}
}

// A branch abandoned by a /rewind (the same shape internal/transcript/branch_test.go's rewound() proves the reader
// leaves out of every page) must never surface a hit: the word that lives only on the abandoned branch stays out,
// the same word on the branch that replaced it still matches.
func TestSessionsSearchExcludesAbandonedRewoundBranch(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-svc-c")
	const id = "44444444-5555-4666-8777-888888888804"
	const cwd = "/work/svc-c"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", cwd, "first question", 1),
		searchReplyLine("a1", "u1", "first answer", 2),
		searchTurnEndLine("t1", "a1", 3),
		searchUserLine("u2", "t1", cwd, "wobblecode on the old branch", 4), // the branch about to be abandoned
		searchReplyLine("a2", "u2", "old branch answer", 5),
		searchTurnEndLine("t2", "a2", 6),
		searchUserLine("u3", "t1", cwd, "wobblecode on the new branch", 7), // /rewind to u1's turn end, second child
		searchReplyLine("a3", "u3", "new branch answer", 8),
		searchTurnEndLine("t3", "a3", 9),
	})

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "wobblecode"})
	if err != nil {
		t.Fatal(err)
	}
	sess := findSearchSession(reply, id)
	if sess == nil {
		t.Fatalf("the word on the branch that replaced the abandoned one never matched: %+v", reply)
	}
	for _, h := range sess.Hits {
		if strings.Contains(h.Snippet, "old branch") {
			t.Fatalf("a hit from the abandoned branch was returned: %+v", h)
		}
	}
	if len(sess.Hits) != 1 {
		t.Fatalf("want exactly one hit (the branch that replaced the abandoned one), got %d: %+v", len(sess.Hits), sess.Hits)
	}
}

// A continued Codex thread's older physical rollout is searched for its own hits, but the thread is still one
// session, and a hit from its older segment carries no item_id/seq: session.items cannot open it directly, it
// opens the thread at its newest file (docs/plans/plan-session-search.md "A continued Codex thread is one session").
func TestSessionsSearchCodexOlderSegmentCountsTheThreadOnce(t *testing.T) {
	n := searchTestNode(t)
	cwd := t.TempDir()
	const threadID = "01234567-89ab-47cd-8eab-012345678901"
	day1 := time.Now().Add(-48 * time.Hour)
	day2 := time.Now().Add(-1 * time.Hour)
	writeRollout(t, n.home, threadID, cwd, day1, day1,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"ribcasefirst segment old text"}]}}}`)
	writeRollout(t, n.home, threadID, cwd, day2, day2,
		`{"timestamp":"2026-01-02T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[{"type":"text","text":"unrelated new segment text"}]}}}`)

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "ribcasefirst"})
	if err != nil {
		t.Fatal(err)
	}
	var found []devicewire.SearchSession
	for _, s := range reply.Sessions {
		if s.SessionID == wireids.SessionID(threadID) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("a continued thread must count once, got %d entries: %+v", len(found), found)
	}
	sess := found[0]
	if len(sess.Hits) == 0 {
		t.Fatalf("no hit in the older segment: %+v", sess)
	}
	h := sess.Hits[0]
	if h.Segment != "older" {
		t.Fatalf("hit.Segment = %q, want %q", h.Segment, "older")
	}
	if h.ItemID != "" || h.Seq != 0 {
		t.Fatalf("an older-segment hit must not be addressable through session.items: %+v", h)
	}
}

// A Codex App chat with no rollout (its history projected from the App's own database, codex_apphistory.go) must
// itself be searched, not just refreshed: codexAppSearchCandidate carries the projected file's own path
// (sessions_search_codexapp.go), which searchCandidateHits needs to ever open it at all.
func TestSessionsSearchFindsHitsInACodexAppChatWithNoRollout(t *testing.T) {
	noFakeCodexBus(t)
	n := searchTestNode(t)
	home := n.codexHome()
	project := t.TempDir()
	updated := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	writeCodexApp(t, home, project, codexAppSchema+codexAppRow(appChat, "", project, "App chat", updated, 0))
	writeCodexHistory(t, home, []historyTurn{{thread: appChat, id: "turn-1", status: "completed", ordinal: 1,
		items: [][2]string{userItem("u1", "marmowave appears only in the app chat's own history")}}})
	// The node's session list (every second on a running node) registers the chat before any search can ask for it.
	listCodexUntil(t, n, appChat)

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "marmowave"})
	if err != nil {
		t.Fatal(err)
	}
	sess := findSearchSession(reply, appChat)
	if sess == nil {
		t.Fatalf("no hit in the Codex App chat with no rollout: %+v", reply)
	}
	if sess.Harness != "codex_app" {
		t.Fatalf("Harness = %q, want codex_app", sess.Harness)
	}
	if len(sess.Hits) == 0 || !strings.Contains(sess.Hits[0].Snippet, "marmowave") {
		t.Fatalf("hits = %+v", sess.Hits)
	}
}

// The per-session hit cap (searchMaxHitsPerSession) bounds the answer, and MoreHits counts what the cap left out —
// sessions.search never silently drops a further match without saying so.
func TestSessionsSearchCapsHitsPerSessionAndCountsMoreHits(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-cap")
	const id = "66666666-7777-4888-8999-000000000006"
	var lines []string
	parent := ""
	ts := 1
	for i := 0; i < 5; i++ {
		u, a := fmt.Sprintf("u%d", i), fmt.Sprintf("a%d", i)
		lines = append(lines, searchUserLine(u, parent, "/work/cap", fmt.Sprintf("zotcap entry %d", i), ts))
		ts++
		lines = append(lines, searchReplyLine(a, u, fmt.Sprintf("zotcap reply %d", i), ts))
		ts++
		parent = a
	}
	writeSearchTranscript(t, dir, id, time.Hour, lines)

	reply, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "zotcap"})
	if err != nil {
		t.Fatal(err)
	}
	sess := findSearchSession(reply, id)
	if sess == nil {
		t.Fatalf("no session found: %+v", reply)
	}
	if len(sess.Hits) != sessionexec.SearchMaxHitsPerSession {
		t.Fatalf("len(Hits) = %d, want the cap %d", len(sess.Hits), sessionexec.SearchMaxHitsPerSession)
	}
	if sess.MoreHits == 0 {
		t.Fatal("MoreHits = 0, want the matches the cap left out counted")
	}
}

// ctxCountdown is a context.Context whose Err() turns non-nil after a fixed number of calls, so a test can make
// sessionsSearchScan's own budget check (ctx.Err() at the top of its loop) fire after a chosen number of
// candidates without racing a real wall-clock deadline.
type ctxCountdown struct {
	context.Context
	left atomic.Int32
}

func newCtxCountdown(n int32) *ctxCountdown {
	c := &ctxCountdown{Context: context.Background()}
	c.left.Store(n)
	return c
}

func (c *ctxCountdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// Running out of budget mid-scan must answer partial, and searched_back_to must name how far back the scan actually
// reached (the oldest candidate it finished before stopping), not the whole node's history.
func TestSessionsSearchBudgetExhaustionReportsPartialAndSearchedBackTo(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-budget")
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("88888888-9999-4aaa-8bbb-%012d", i)
		writeSearchTranscript(t, dir, id, time.Duration(i+1)*time.Hour, []string{
			searchUserLine("u1", "", "/work/budget", "budgetword candidate", 1),
			searchReplyLine("a1", "u1", "looking at it now", 2), // an assistant reply, or claudeAgentEligible reads
			// the transcript as a hook probe that never produced output (agent_session_eligible.go) and drops it.
		})
	}
	// Discovery itself checks ctx too (searchCandidates/searchClaudeCandidates/searchCodexCandidates/
	// searchCodexAppCandidates): with 5 Claude files, 1 configured Codex home and 1 configured Codex App home, that
	// is 5+1+1 ctx.Err() calls, plus one more right after discovery in sessionsSearchScan itself — 8 calls just to
	// get into the main loop. 10 lets two candidates be fully searched (SearchedBackTo set) before the 11th call,
	// the third candidate's own loop-top check, trips.
	ctx := newCtxCountdown(10)
	words := []string{"budgetword"}
	reply := n.sessionsSearchScan(ctx, words, devicewire.SessionsSearchParams{Query: "budgetword"}, sessionexec.SearchDefaultLimit)
	if !reply.Partial {
		t.Fatalf("Partial = false, want true: %+v", reply)
	}
	if reply.SearchedBackTo.IsZero() {
		t.Fatal("SearchedBackTo is zero, want the oldest candidate actually searched")
	}
}

// One sessions.search call per node at a time: a new call cancels and replaces whatever one is still running, and
// the superseded call answers the superseded error code rather than a part-built result.
func TestSessionsSearchNewCallSupersedesOldOne(t *testing.T) {
	n := searchTestNode(t)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-many")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const total = 2500
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("99999999-0000-4111-8222-%012d", i)
		writeClaudeTranscript(t, dir, id, "ordinary work item", nil, time.Duration(i+1)*time.Second)
	}

	errc := make(chan error, 1)
	go func() {
		_, err := n.sessionsSearch(context.Background(), devicewire.SessionsSearchParams{Query: "ordinary", BudgetMS: int(sessionexec.SearchMaxBudget / time.Millisecond)})
		errc <- err
	}()

	waitFor(t, "the first search to become the node's active one", func() bool {
		return n.searchBook.Active() != nil
	})

	if _, err := n.sessionsSearch(context.Background(), devicewire.SessionsSearchParams{Query: "ordinary"}); err != nil {
		var re *rpc.Error
		if !(errors.As(err, &re) && re.Code == sessionexec.CodeSearchSuperseded) {
			t.Fatalf("the second (newer) search itself failed: %v", err)
		}
	}

	select {
	case err := <-errc:
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != sessionexec.CodeSearchSuperseded {
			t.Fatalf("old search error = %v, want *rpc.Error{Code: %q}", err, sessionexec.CodeSearchSuperseded)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the superseded search never returned")
	}
}

// sessions.search is registered under its plural, dot-separated name (never "session.search", which node_methods.go
// treats as session-bound and panics registering through nodeRPC — the whole package failing to even load would
// already prove that broken); dispatching it through the node's method table must not panic, and the node must
// announce the capability a manager checks before relying on the method.
func TestSessionsSearchRegisteredWithoutPanicAndAnnouncesCapability(t *testing.T) {
	n := searchTestNode(t)
	if !slices.Contains(n.capabilities(), nodeproto.SessionsSearch) {
		t.Fatal("the node does not announce sessions_search_v1")
	}
	dir := filepath.Join(n.home, ".claude", "projects", "-work-reg")
	const id = "77777777-8888-4999-8aaa-000000000007"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", "/work/reg", "check the quixreg marker", 1),
		searchReplyLine("a1", "u1", "found it", 2),
	})

	raw, err := n.handle(t.Context(), devicewire.MethodSessionsSearch, json.RawMessage(`{"query":"quixreg"}`))
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := raw.(devicewire.SessionsSearchReply)
	if !ok {
		t.Fatalf("registered sessions.search result type %T", raw)
	}
	if findSearchSession(reply, id) == nil {
		t.Fatalf("sessions.search dispatched through the method table found nothing: %+v", reply)
	}
}

// Privacy (docs/plans/plan-session-search.md "Privacy and redaction"): whatever sessions.search logs about a call
// must never carry the query text or a hit's own snippet text — only facts about the call (counts, timings), never
// its content.
func TestSessionsSearchNeverLogsQueryOrSnippetText(t *testing.T) {
	n := searchTestNode(t)
	var logged bytes.Buffer
	n.logger = log.New(&logged, "", 0)
	dir := filepath.Join(n.home, ".claude", "projects", "-work-privacy")
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-00000000000a"
	writeSearchTranscript(t, dir, id, time.Hour, []string{
		searchUserLine("u1", "", "/work/privacy", "the quietspell94 token must stay out of any log line", 1),
	})

	if _, err := n.sessionsSearch(t.Context(), devicewire.SessionsSearchParams{Query: "quietspell94"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "quietspell94") {
		t.Fatalf("the raw query/snippet text reached the log: %q", logged.String())
	}
}

// BenchmarkSessionsSearchScan measures one sessions.search scan over a synthetic corpus of ordinary Claude
// sessions, most never matching the query: go test -bench BenchmarkSessionsSearchScan -benchtime=5x
// ./internal/node -run '^$'.
func BenchmarkSessionsSearchScan(b *testing.B) {
	n := codexTestNode(b)
	n.codices = newCodexRegistry()
	n.configureCodex(proto.CodexConfig{Homes: []string{filepath.Join(n.home, ".codex")}})
	dir := filepath.Join(n.home, ".claude", "projects", "-work-bench")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		b.Fatal(err)
	}
	const total = 1000
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("bbbbbbbb-cccc-4ddd-8eee-%012d", i)
		body := searchUserLine("u1", "", "/work/bench", fmt.Sprintf("ordinary turn %d about unrelated things", i), 1) + "\n" +
			searchReplyLine("a1", "u1", fmt.Sprintf("ordinary reply %d, nothing special here", i), 2) + "\n"
		if i == total-1 { // exactly one session actually carries the benchmark's own query word
			body = searchUserLine("u1", "", "/work/bench", "benchneedle marks the one matching session", 1) + "\n" +
				searchReplyLine("a1", "u1", "benchneedle acknowledged", 2) + "\n"
		}
		p := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			b.Fatal(err)
		}
		at := time.Now().Add(-time.Duration(i+1) * time.Minute)
		if err := os.Chtimes(p, at, at); err != nil {
			b.Fatal(err)
		}
	}

	ctx := b.Context()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := n.sessionsSearch(ctx, devicewire.SessionsSearchParams{Query: "benchneedle"}); err != nil {
			b.Fatal(err)
		}
	}
}
