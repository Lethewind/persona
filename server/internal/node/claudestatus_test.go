//go:build !node_shard || node_claude

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestingClaudeHosts(t *testing.T) {
	for _, kind := range []string{host.Herdr, host.HerdrCore, host.Tern, host.Rex, host.Orca, host.Tmux, host.Botmux} {
		for _, status := range []string{proto.StatusDone, proto.StatusIdle, proto.StatusUnknown, proto.StatusWorking, proto.StatusBlocked} {
			a := host.Agent{Agent: "claude", PaneID: kind + ":pane"}
			want := kind != host.Tmux && kind != host.Botmux && status != proto.StatusWorking && status != proto.StatusBlocked
			if got := restingClaude(a, status); got != want {
				t.Errorf("%s/%s: got %v, want %v", kind, status, got, want)
			}
		}
	}
	for _, a := range []host.Agent{{Agent: "codex", PaneID: "herdr-core:pane"}, {Agent: "claude"}} {
		if restingClaude(a, proto.StatusDone) {
			t.Errorf("unexpected resting Claude: %+v", a)
		}
	}
}

func TestClaudeStatusLiveHosts(t *testing.T) {
	n := &Node{hosts: host.NewRegistry(), agents: map[string]host.Agent{}}
	for _, kind := range []string{host.Herdr, host.HerdrCore, host.Orca, host.Tmux, host.Botmux} {
		pane, want := kind+":pane", kind+":pane"
		if kind == host.Botmux {
			want = ""
		}
		n.agents[sidA] = host.Agent{Agent: "claude", AgentStatus: proto.StatusWorking, PaneID: pane}
		if got := n.livePane(sidA); got != want {
			t.Errorf("%s live pane: got %q, want %q", kind, got, want)
		}
	}
}

func TestClaudeStatusTranscriptWorkingOverBlocked(t *testing.T) {
	now := time.Now()
	fresh, since := now.Add(-time.Second), now.Add(-30*time.Second)
	for _, tc := range []struct {
		name           string
		activity, text time.Time
		open, closed   bool
		since          time.Time
		want           bool
	}{
		{"fresh activity", fresh, time.Time{}, true, false, since, true},
		{"text fallback", time.Time{}, fresh, true, false, since, true},
		{"no blocked entry", fresh, fresh, true, false, time.Time{}, false},
		{"no open turn", fresh, fresh, false, false, since, false},
		{"closed turn", fresh, fresh, true, true, since, false},
		{"no activity", time.Time{}, time.Time{}, true, false, since, false},
		{"before blocked", since.Add(-time.Second), fresh, true, false, since, false},
		{"grace boundary", since.Add(10 * time.Second), fresh, true, false, since, false},
		{"past grace", since.Add(10*time.Second + time.Nanosecond), time.Time{}, true, false, since, true},
		{"freshness boundary", now.Add(-45 * time.Second), fresh, true, false, now.Add(-time.Minute), false},
		{"stale text", time.Time{}, now.Add(-time.Minute), true, false, now.Add(-2 * time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := quickMeta{turnOpen: tc.open, turnClosed: tc.closed, turnActivityAt: tc.activity, lastTextAt: tc.text}
			if got := new(Node).claudeTranscriptWorkingOverBlocked(context.Background(), sidA, host.Agent{}, "", m, tc.since, now); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClaudeStatusBlockedRequestsPreventRecovery(t *testing.T) {
	now := time.Now()
	m := quickMeta{turnOpen: true, lastTextAt: now.Add(-time.Second)}
	for name, setup := range map[string]func(*Node){
		"active question": func(n *Node) {
			_, leave := n.activeAsks.Enter(t.Context(), proto.Interaction{SessionID: sidA, Kind: proto.IxQuestion})
			t.Cleanup(func() { leave() })
		},
		"plugin permission": func(n *Node) {
			n.ccPlugins.seedActivePermForTest(sidA)
		},
		"allow dialog":  func(n *Node) { n.allowed.m = map[string]*allowWatch{sidA: {head: "Permission required"}} },
		"cached dialog": func(n *Node) { n.dialogs.m = map[string]*paneDialog{"w1:p1": {at: now, head: "Choose an option"}} },
		"visible dialog": func(n *Node) {
			n.hosts = host.NewRegistry(&screenHost{bareHost: bareHost{kind: host.Herdr}, screen: screenFixture(t, "claude-2.1.309-auto-mode-notice-120.txt")})
		},
		"picker": func(n *Node) {
			n.hosts = host.NewRegistry(&screenHost{bareHost: bareHost{kind: host.Herdr}, screen: screenFixture(t, "claude-2.1.318-help-wrapped-prompt-120.txt")})
		},
		"screen read failure": func(n *Node) { n.hosts = host.NewRegistry() },
	} {
		t.Run(name, func(t *testing.T) {
			n := &Node{hosts: host.NewRegistry(&screenHost{bareHost: bareHost{kind: host.Herdr}, screen: boxed("Working")})}
			if !n.claudeTranscriptWorkingOverBlocked(context.Background(), sidA, host.Agent{PaneID: "w1:p1"}, "", m, now.Add(-30*time.Second), now) {
				t.Fatal("clear screen must allow recovery")
			}
			setup(n)
			if n.claudeTranscriptWorkingOverBlocked(context.Background(), sidA, host.Agent{PaneID: "w1:p1"}, "", m, now.Add(-30*time.Second), now) {
				t.Fatal("unanswered request or unreadable screen must keep blocked")
			}
		})
	}
}

func TestClaudeStatusSessionListHealsStaleBlocked(t *testing.T) {
	n, f, home := herdrNode(t)
	now := time.Now()
	p := filepath.Join(home, "claude.jsonl")
	ts := now.Add(-time.Second).UTC().Format(time.RFC3339Nano)
	body := `{"type":"user","uuid":"u1","message":{"role":"user","content":"Find the bug"},"timestamp":"` + ts + `"}` + "\n" +
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"role":"assistant","content":[{"type":"text","text":"Looking for the bug"}]},"timestamp":"` + ts + `"}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusBlocked, "w1:p1", "w1:t1", "w1", home, ""))
	n.paths = map[string]string{sidA: p}
	n.pathsAt = map[string]time.Time{sidA: now}
	f.setScreen("w1:p1", boxed("Working"))
	if row := paneRow(t, n, sidA); row.Status != proto.StatusBlocked {
		t.Fatalf("initial blocked must remain during grace: %+v", row)
	}
	n.blockedAt[sidA] = now.Add(-30 * time.Second)
	if row := paneRow(t, n, sidA); row.Status != proto.StatusWorking || row.AttentionReason != "" {
		t.Fatalf("fresh Claude transcript must heal stale blocked: %+v", row)
	}
	for _, kind := range []string{host.HerdrCore, host.Tmux, host.Botmux} {
		a := n.agents[sidA]
		a.PaneID = kind + ":pane"
		n.agents[sidA] = a
		n.hosts = host.NewRegistry(&screenHost{bareHost: bareHost{kind: kind}, screen: boxed("Working")})
		want := proto.StatusWorking
		if kind == host.Botmux {
			want = proto.StatusBlocked
		}
		if row := paneRow(t, n, sidA); row.Status != want {
			t.Fatalf("%s stale blocked: got %s, want %s", kind, row.Status, want)
		}
	}
}

// boxed puts rows above a Claude Code input box and its footer, as a screen shows them.
func boxed(rows ...string) string {
	rule := strings.Repeat("─", 60)
	return strings.Join(rows, "\n") + "\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
}

// Screens read off real Claude Code panes (herdr pane read --source visible), with their content replaced.

// liveNode is a node with herdr reporting agent on pane w1:p1 showing screen, reading every 20 ms, and a hub
// connection whose session.live pushes come back on the channel.
func liveNode(t *testing.T, agent map[string]any, screen string) (*Node, *fakeHerdr, <-chan json.RawMessage) {
	t.Helper()
	old := liveEveryNanos.Load()
	liveEveryNanos.Store(int64(20 * time.Millisecond))
	t.Cleanup(func() { liveEveryNanos.Store(old) })
	n, f, _ := herdrNode(t)
	seedAgents(t, n, f, agent)
	f.setScreen("w1:p1", screen)
	all, pw := hubPushes(n)
	t.Cleanup(func() { pw.Close() })
	out := make(chan json.RawMessage, 64)
	go func() {
		for m := range all {
			if m.Event == "session.live" {
				out <- m.Params
			}
		}
	}()
	return n, f, out
}

// startLive runs sidA's status line as the watch pump does, every liveEvery; stop ends the watch as an unwatch does
// (endLive) and waits until it has.
func startLive(t *testing.T, n *Node) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &watch{cancel: cancel, ctx: ctx, id: sidA}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tk := time.NewTicker(liveEvery())
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				n.endLive(w)
				return
			case <-tk.C:
				n.pumpLive(w)
			}
		}
	}()
	t.Cleanup(cancel)
	return func() { cancel(); <-done }
}

// nextLive is the next session.live's live (nil for null), failing after a second.
func nextLive(t *testing.T, ch <-chan json.RawMessage) *proto.SessionLive {
	t.Helper()
	select {
	case raw := <-ch:
		var p struct {
			SessionID string             `json:"session_id"`
			Live      *proto.SessionLive `json:"live"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.SessionID != sidA {
			t.Fatalf("session.live %s", raw)
		}
		return p.Live
	case <-time.After(time.Second):
		t.Fatal("no session.live")
		return nil
	}
}

func noLive(t *testing.T, ch <-chan json.RawMessage, within time.Duration) {
	t.Helper()
	select {
	case raw := <-ch:
		t.Fatalf("unexpected session.live %s", raw)
	case <-time.After(within):
	}
}

// A working Claude's line goes out when it changes (not when only the read time does), and null once it stops.
func TestWatchLivePushesChangesAndEnds(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ Frosting… (3s · ↓ 1.2k tokens)"))
	stop := startLive(t, n)
	if l := nextLive(t, pushes); l == nil || l.ElapsedS != 3 || l.TokensDown != 1200 || l.At == "" {
		t.Fatalf("first: %+v", l)
	}
	noLive(t, pushes, 150*time.Millisecond) // read again and again, the same line
	f.setScreen("w1:p1", boxed("✻ Frosting… (4s · ↓ 1.3k tokens · thinking)"))
	if l := nextLive(t, pushes); l == nil || l.ElapsedS != 4 || !l.Thinking {
		t.Fatalf("changed: %+v", l)
	}
	setAgentStatus(n, sidA, proto.StatusIdle)
	if l := nextLive(t, pushes); l != nil {
		t.Fatalf("stopped: %+v, want null", l)
	}
	noLive(t, pushes, 100*time.Millisecond)
	stop()
	noLive(t, pushes, 50*time.Millisecond) // null was sent already
}

// An early generic retry becomes detailed when Claude knows the error. Later attempt numbers go out even though the
// retry has no elapsed-time field to change.
func TestWatchLivePublishesGenericThenDetailedRetryAttempts(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ API Error · retrying in 1s · attempt 1/10"))
	stop := startLive(t, n)
	defer stop()
	wantRetry := func(message string, attempt int) {
		t.Helper()
		l := nextLive(t, pushes)
		if l == nil {
			t.Fatal("want retry, got null")
		}
		got, at := *l, l.At
		got.At = ""
		want := proto.SessionLive{RetryError: message, RetryAttempt: attempt, RetryMax: 10}
		if at == "" || got != want {
			t.Fatalf("retry: got %+v at %q, want %+v", got, at, want)
		}
	}
	wantRetry("API Error", 1)
	for _, attempt := range []int{5, 6, 7} {
		f.setScreen("w1:p1", boxed("✻ 429 Synthetic rate limit for retry capture · retrying in 4s · attempt "+strconv.Itoa(attempt)+"/10"))
		wantRetry("429 Synthetic rate limit for retry capture", attempt)
	}
}

// Ordinary work replaces the retry instead of retaining its error or counts.
func TestWatchLiveNormalWorkReplacesRetry(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ 500 Synthetic upstream failure for retry capture · retrying in 5s · attempt 4/10"))
	stop := startLive(t, n)
	defer stop()
	if l := nextLive(t, pushes); l == nil || l.RetryError != "500 Synthetic upstream failure for retry capture" {
		t.Fatalf("retry: %+v", l)
	}
	f.setScreen("w1:p1", boxed("✻ Frosting… (8s · ↓ 1.2k tokens)"))
	l := nextLive(t, pushes)
	if l == nil {
		t.Fatal("want ordinary work, got null")
	}
	got := *l
	got.At = ""
	want := proto.SessionLive{Verb: "Frosting", ElapsedS: 8, TokensDown: 1200}
	if got != want {
		t.Fatalf("ordinary work: got %+v, want %+v", got, want)
	}
}

// A retry keeps the last ordinary metrics even though its banner has no counters of its own.
func TestWatchLiveRetryKeepsOrdinaryMetrics(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ Frosting… (16s · ↓ 22.8k tokens · thought for 3s · thinking)"))
	stop := startLive(t, n)
	defer stop()
	if l := nextLive(t, pushes); l == nil || l.TokensDown != 22800 || !l.Thinking {
		t.Fatalf("ordinary: %+v", l)
	}
	f.setScreen("w1:p1", boxed("✻ 429 Synthetic rate limit for retry capture · retrying in 30s · attempt 5/10"))
	l := nextLive(t, pushes)
	if l == nil {
		t.Fatal("want retry, got null")
	}
	got := *l
	got.At = ""
	want := proto.SessionLive{Verb: "Frosting", ElapsedS: 16, TokensDown: 22800, ThoughtS: 3,
		RetryError: "429 Synthetic rate limit for retry capture", RetryAttempt: 5, RetryMax: 10}
	if got != want {
		t.Fatalf("retry metrics: got %+v, want %+v", got, want)
	}
}

// Interrupting the retry, ending its turn, and ending the watch all clear a retry that was published.
func TestWatchLiveClearsRetry(t *testing.T) {
	for _, how := range []string{"line gone", "turn end", "unwatch"} {
		t.Run(how, func(t *testing.T) {
			n, f, pushes := liveNode(t, workingClaude(), boxed("✻ 429 Synthetic rate limit for retry capture · retrying in 4s · attempt 5/10"))
			stop := startLive(t, n)
			defer stop()
			if l := nextLive(t, pushes); l == nil || l.RetryError == "" {
				t.Fatalf("retry: %+v", l)
			}
			switch how {
			case "line gone":
				f.setScreen("w1:p1", boxed("⏺ Done."))
			case "turn end":
				setAgentStatus(n, sidA, proto.StatusIdle)
			case "unwatch":
				stop()
			}
			if l := nextLive(t, pushes); l != nil {
				t.Fatalf("%s: %+v, want null", how, l)
			}
		})
	}
}

// Retry support keeps the existing watched-session read: one-second cadence, a three-second read timeout, and 60
// visible lines. It needs no other screen-reading loop.
func TestWatchLiveRetryKeepsReadBounds(t *testing.T) {
	if liveEvery() != time.Second || liveReadTimeout != 3*time.Second || liveLines != 60 {
		t.Fatalf("live bounds: every %v, timeout %v, lines %d", liveEvery(), liveReadTimeout, liveLines)
	}
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ API Error · retrying in 1s · attempt 1/10"))
	f.reset()
	stop := startLive(t, n)
	defer stop()
	if l := nextLive(t, pushes); l == nil {
		t.Fatal("want retry, got null")
	}
	stop()
	reads := 0
	for _, c := range f.calls() {
		if c.Method != "pane.read" {
			continue
		}
		reads++
		if c.Params["pane_id"] != "w1:p1" || c.Params["source"] != "visible" || c.Params["lines"] != float64(60) {
			t.Fatalf("unbounded live read: %s", c.String())
		}
	}
	if reads == 0 {
		t.Fatal("retry did not use the watched-session screen read")
	}
}

// The line going away is null; a watch that ends with a line out ends it with null.
func TestWatchLiveNullWhenLineGoesAndWatchEnds(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ Frosting… (3s)"))
	stop := startLive(t, n)
	if nextLive(t, pushes) == nil {
		t.Fatal("want the line")
	}
	f.setScreen("w1:p1", boxed("⏺ Done."))
	if l := nextLive(t, pushes); l != nil {
		t.Fatalf("line gone: %+v", l)
	}
	f.setScreen("w1:p1", boxed("✻ Frosting… (5s)"))
	if nextLive(t, pushes) == nil {
		t.Fatal("want the line back")
	}
	stop()
	if l := nextLive(t, pushes); l != nil {
		t.Fatalf("watch ended: %+v, want null", l)
	}
}

// A pane that cannot be read keeps what was sent and says nothing until it can.
func TestWatchLiveReadFailureKeepsLast(t *testing.T) {
	n, f, pushes := liveNode(t, workingClaude(), boxed("✻ Frosting… (3s)"))
	startLive(t, n)
	if nextLive(t, pushes) == nil {
		t.Fatal("want the line")
	}
	f.handle("pane.read", func(map[string]any) any { return herdrFail{Code: "internal", Message: "boom"} })
	noLive(t, pushes, 150*time.Millisecond)
}

// session.watch starts the reads and session.unwatch ends them with null.
func TestWatchStartsAndEndsLive(t *testing.T) {
	n, _, pushes := liveNode(t, workingClaude(), boxed("✻ Frosting… (3s)"))
	writeTranscript(t, n.home, "/tmp/s", sidA, time.Now(), `{"type":"ai-title","aiTitle":"t"}`)
	if err := n.watch(sidA, 0); err != nil {
		t.Fatal(err)
	}
	if l := nextLive(t, pushes); l == nil || l.Verb != "Frosting" {
		t.Fatalf("watched: %+v", l)
	}
	n.unwatch(sidA)
	if l := nextLive(t, pushes); l != nil {
		t.Fatalf("unwatched: %+v, want null", l)
	}
}

// A working Claude in the Herdr app (herdr-core, plain-text screens) gets its status line too (#3904).
func TestWatchLiveOnHerdrCore(t *testing.T) {
	old := liveEveryNanos.Load()
	liveEveryNanos.Store(int64(20 * time.Millisecond))
	t.Cleanup(func() { liveEveryNanos.Store(old) })
	n, _, hc, home := hcNode(t)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 4242, sidA)
	hc.setTerminals(hcTerminal("t1", "claude-code", "working", 4242, "claude", hcCwd, "", "", ""))
	if m := byID(listSessions(t, n)); m[sidA].Status != proto.StatusWorking {
		t.Fatalf("not working: %+v", m[sidA])
	}
	hc.setScreen("t1", boxed("✻ Frosting… (7s · ↓ 2.1k tokens · thinking)"))
	all, pw := hubPushes(n)
	t.Cleanup(func() { pw.Close() })
	pushes := make(chan json.RawMessage, 64)
	go func() {
		for m := range all {
			if m.Event == "session.live" {
				pushes <- m.Params
			}
		}
	}()
	stop := startLive(t, n)
	defer stop()
	if l := nextLive(t, pushes); l == nil || l.Verb != "Frosting" || l.ElapsedS != 7 || l.TokensDown != 2100 || !l.Thinking {
		t.Fatalf("herdr-core line: %+v", l)
	}
}
