//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyBusyQueueLifecycleAndClear(t *testing.T) {
	defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
	agyQueuePollEvery = time.Hour

	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

	const prompt = "Also run the linter at the end of this turn"
	var mu sync.Mutex
	screen := "  Running tests...\n"
	f.handle("pane.read", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"read": map[string]any{"text": screen}}
	})
	f.handle("agent.prompt", func(map[string]any) any {
		mu.Lock()
		screen = "  Running tests...\nAlso run the linter... (alt+m to send immediately)\n"
		mu.Unlock()
		return map[string]any{}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": agyTestRow, "text": prompt, "client_msg_id": "msg-queued-1"})
	if err != nil {
		t.Fatalf("busy agy send failed: %v", err)
	}
	if res["ok"] != true || res["queued"] != true {
		t.Fatalf("busy agy send response = %#v, want ok=true queued=true", res)
	}

	findRow := func() *proto.Session {
		for _, s := range listSessions(t, n) {
			if s.SessionID == agyTestRow {
				row := s
				return &row
			}
		}
		return nil
	}

	row := findRow()
	if row == nil {
		t.Fatal("missing agy row")
	}
	if row.Capabilities == nil || row.Capabilities.QueueSendNow == nil || !*row.Capabilities.QueueSendNow ||
		row.Capabilities.QueueEdit == nil || *row.Capabilities.QueueEdit {
		t.Fatalf("unexpected agy queue capabilities: %+v", row.Capabilities)
	}
	// Full prompt is surfaced and deduplicated against the truncated screen preview.
	if !slices.Equal(row.Queued, []string{prompt}) {
		t.Fatalf("Session.Queued = %q, want [%q]", row.Queued, prompt)
	}

	// Once agy consumes the message and writes USER_INPUT to transcript.jsonl, Session.Queued clears cleanly.
	line := fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), prompt)
	if err := os.WriteFile(file, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	screen = "  Running linter...\n"
	mu.Unlock()
	if row = findRow(); len(row.Queued) != 0 {
		t.Fatalf("Session.Queued after USER_INPUT consume = %q, want empty", row.Queued)
	}
	items, _ := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 1 || items[0].ClientMsgID != "msg-queued-1" {
		t.Fatalf("consumed queued item = %+v, want client_msg_id=%q", items, "msg-queued-1")
	}
}

func TestAgyQueueClearsOnIdleAndSendNow(t *testing.T) {
	defer func(d, w time.Duration) { agyQueuePollEvery, sendNowWait = d, w }(agyQueuePollEvery, sendNowWait)
	agyQueuePollEvery = 20 * time.Millisecond
	sendNowWait = 600 * time.Millisecond

	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)

	var mu sync.Mutex
	screen := "  Working...\nTyped in terminal... (alt+m to send immediately)\n"
	f.handle("pane.read", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"read": map[string]any{"text": screen}}
	})
	var keys []string
	f.handle("pane.send_keys", func(p map[string]any) any {
		mu.Lock()
		if ks, ok := p["keys"].([]any); ok {
			for _, k := range ks {
				if s, ok := k.(string); ok {
					keys = append(keys, s)
				}
			}
		}
		screen = "  Working...\n"
		mu.Unlock()
		return map[string]any{}
	})

	// Background screen poll picks up a queued message typed directly in the terminal.
	waitFor(t, "terminal-typed agy queued message", func() bool {
		for _, s := range listSessions(t, n) {
			if s.SessionID == agyTestRow && slices.Equal(s.Queued, []string{"Typed in terminal..."}) {
				return true
			}
		}
		return false
	})

	// session.queue.send_now dispatches alt+m and clears Session.Queued.
	if _, err := request(t, n, "session.queue.send_now", map[string]any{"session_id": agyTestRow}); err != nil {
		t.Fatalf("session.queue.send_now on agy: %v", err)
	}
	mu.Lock()
	gotKeys := slices.Clone(keys)
	mu.Unlock()
	if !slices.Equal(gotKeys, []string{"alt+m"}) {
		t.Fatalf("send_now keys = %q, want [alt+m]", gotKeys)
	}
	for _, s := range listSessions(t, n) {
		if s.SessionID == agyTestRow && len(s.Queued) != 0 {
			t.Fatalf("Session.Queued after send_now = %q, want empty", s.Queued)
		}
	}

	// Returning to idle also clears any tracked queued entries cleanly.
	n.recordAgyQueued(agyTestRow, agyTestPane, "Follow up while busy", nil, []string{"Follow up..."})
	a["agent_status"] = proto.StatusIdle
	seedAgents(t, n, f, a)
	for _, s := range listSessions(t, n) {
		if s.SessionID == agyTestRow && len(s.Queued) != 0 {
			t.Fatalf("Session.Queued while idle = %q, want empty", s.Queued)
		}
	}
}

func appendAgyTranscriptStep(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	line := fmt.Sprintf(`{"step_index":1,"source":"ASSISTANT","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":%q}`+"\n",
		time.Now().UTC().Format(time.RFC3339Nano), content)
	_, writeErr := f.WriteString(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func listSessionsErr(n *Node) ([]proto.Session, error) {
	res, err := n.handle(context.Background(), "sessions.list", json.RawMessage(`{}`))
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return nil, err
	}
	return payload.Sessions, nil
}

// Concurrent sessions.list / agyQueuedFor calls on a busy agy pane must not race on shared
// agyQueuedItem.watch initialization or agySendWatch file-offset state (#16129).
func TestAgyQueuedForConcurrentWatchAccess(t *testing.T) {
	t.Run("concurrent_lazy_watch_init_and_took", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

		const prompt = "Also run the linter at the end of this turn"
		var screenMu sync.Mutex
		screen := "  Running tests...\nAlso run the linter... (alt+m to send immediately)\n"
		f.handle("pane.read", func(map[string]any) any {
			screenMu.Lock()
			defer screenMu.Unlock()
			return map[string]any{"read": map[string]any{"text": screen}}
		})

		n.recordAgyQueued(agyTestRow, agyTestPane, prompt, nil, []string{"Also run the linter..."})

		start := make(chan struct{})
		errCh := make(chan error, 1)
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range 12 {
					_ = n.agyQueuedFor(agyTestRow, agyTestPane)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 12 {
				if err := appendAgyTranscriptStep(file, fmt.Sprintf("progress step %d", i)); err != nil {
					errCh <- err
					return
				}
			}
		}()
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}

		// Unconsumed follow-up must still be tracked (not falsely marked lost by concurrent offset races).
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{prompt}) {
			t.Fatalf("agyQueuedFor() after concurrent transcript growth = %q, want [%q]", got, prompt)
		}

		// Appending the matching USER_INPUT consumes and clears the queued prompt cleanly.
		userLine := fmt.Sprintf(`{"step_index":99,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), prompt)
		fp, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fp.WriteString(userLine); err != nil {
			_ = fp.Close()
			t.Fatal(err)
		}
		if err := fp.Close(); err != nil {
			t.Fatal(err)
		}
		screenMu.Lock()
		screen = "  Running linter...\n"
		screenMu.Unlock()
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
			t.Fatalf("agyQueuedFor() after USER_INPUT consume = %q, want empty", got)
		}
		waitFor(t, "background agy pane poll to finish", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			p := n.agyQueues.byPane[agyTestPane]
			return p == nil || !p.reading
		})
	})

	t.Run("concurrent_list_sessions_with_watch_and_transcript_growth", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		a := agyTestAgent(agyTestPane, home, agyTestID)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")

		const prompt = "Check the diff when this turn finishes"
		f.handle("pane.read", func(map[string]any) any {
			return map[string]any{"read": map[string]any{"text": "  Working...\nCheck the diff... (alt+m to send immediately)\n"}}
		})

		watch := n.watchAgySend(agyTestRow, agyTestPane, prompt, time.Now())
		if watch == nil {
			t.Fatal("watchAgySend returned nil")
		}
		n.recordAgyQueued(agyTestRow, agyTestPane, prompt, watch, []string{"Check the diff..."})

		start := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 7)
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					sessions, err := listSessionsErr(n)
					if err != nil {
						errCh <- err
						return
					}
					found := false
					for _, s := range sessions {
						if s.SessionID == agyTestRow {
							found = true
							if !slices.Equal(s.Queued, []string{prompt}) {
								errCh <- fmt.Errorf("Session.Queued = %q, want [%q]", s.Queued, prompt)
								return
							}
						}
					}
					if !found {
						errCh <- fmt.Errorf("missing session %q in sessions.list", agyTestRow)
						return
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range 12 {
				if err := appendAgyTranscriptStep(file, fmt.Sprintf("working step %d", i)); err != nil {
					errCh <- err
					return
				}
			}
		}()
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})

	t.Run("concurrent_consume_prunes_screen_preview_once", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n := &Node{}
		const pane = "%agy-dup"
		item := &agyQueuedItem{
			text:  "run tests",
			watch: &agySendWatch{seen: true},
			at:    time.Now(),
		}
		p := &agyPaneQueue{
			session:      "initial",
			tracked:      []*agyQueuedItem{item},
			screenQueued: []string{"run tests...", "run tests..."},
			screenAt:     time.Now(),
			reading:      true, // keep background pollAgyPaneQueue off so screenQueued is deterministic
		}
		n.agyQueues.byPane = map[string]*agyPaneQueue{pane: p}

		item.mu.Lock()
		unlock := sync.OnceFunc(item.mu.Unlock)
		var wg sync.WaitGroup
		defer func() {
			unlock()
			wg.Wait()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = n.agyQueuedFor("snap-1", pane)
		}()
		waitFor(t, "first caller to snapshot tracked items", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			return p.session == "snap-1"
		})
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = n.agyQueuedFor("snap-2", pane)
		}()
		waitFor(t, "second caller to snapshot tracked items", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			return p.session == "snap-2"
		})
		unlock()
		wg.Wait()

		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		if len(p.tracked) != 0 {
			t.Fatalf("p.tracked = %d, want 0", len(p.tracked))
		}
		if !slices.Equal(p.screenQueued, []string{"run tests..."}) {
			t.Fatalf("p.screenQueued = %q, want one remaining preview [\"run tests...\"]", p.screenQueued)
		}
	})

	t.Run("stale_consume_does_not_prune_recreated_queue", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n := &Node{}
		const pane = "%agy-recreate"
		oldItem := &agyQueuedItem{
			text:  "run tests",
			watch: &agySendWatch{seen: true},
			at:    time.Now(),
		}
		oldPane := &agyPaneQueue{
			session:      "initial",
			tracked:      []*agyQueuedItem{oldItem},
			screenQueued: []string{"run tests..."},
			screenAt:     time.Now(),
			reading:      true,
		}
		n.agyQueues.byPane = map[string]*agyPaneQueue{pane: oldPane}

		oldItem.mu.Lock()
		unlockOld := sync.OnceFunc(oldItem.mu.Unlock)
		done := make(chan struct{})
		defer func() {
			unlockOld()
			<-done
		}()
		go func() {
			defer close(done)
			_ = n.agyQueuedFor("snap-old", pane)
		}()
		waitFor(t, "stale caller to snapshot old tracked item", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			return oldPane.session == "snap-old"
		})

		n.clearAgyQueue("snap-old", pane)
		n.recordAgyQueued("new-session", pane, "run tests", &agySendWatch{}, []string{"run tests..."})
		n.agyQueues.mu.Lock()
		n.agyQueues.byPane[pane].reading = true
		n.agyQueues.mu.Unlock()

		unlockOld()
		<-done

		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		cur := n.agyQueues.byPane[pane]
		if cur == nil || len(cur.tracked) != 1 || !slices.Equal(cur.screenQueued, []string{"run tests..."}) {
			t.Fatalf("recreated queue was unexpectedly modified by stale consumer: %+v", cur)
		}
	})
}

func TestAgyQueueInFlightPollDoesNotResurrectConsumedPrompt(t *testing.T) {
	defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
	agyQueuePollEvery = time.Hour

	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	waitFor(t, "seed pollAgyPaneQueue to settle", func() bool {
		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		p := n.agyQueues.byPane[agyTestPane]
		return p == nil || !p.reading
	})
	n.clearAgyQueue(agyTestRow, agyTestPane)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	release1 := sync.OnceFunc(func() { close(releaseFirst) })
	defer release1()
	secondEntered := make(chan struct{})
	releaseSecond := make(chan struct{})
	release2 := sync.OnceFunc(func() { close(releaseSecond) })
	defer release2()
	var reads atomic.Int32
	f.handle("pane.read", func(map[string]any) any {
		switch reads.Add(1) {
		case 1:
			close(firstEntered)
			<-releaseFirst
			return map[string]any{"read": map[string]any{
				"text": "  Working...\nCheck the diff... (alt+m to send immediately)\n",
			}}
		case 2:
			close(secondEntered)
			<-releaseSecond
			return map[string]any{"read": map[string]any{
				"text": "  Working...\nTyped in TUI... (alt+m to send immediately)\n",
			}}
		default:
			return map[string]any{"read": map[string]any{"text": "  Working...\n"}}
		}
	})

	watch := &agySendWatch{}
	n.recordAgyQueued(agyTestRow, agyTestPane, "Check the diff when done", watch, []string{"Check the diff..."})
	n.agyQueues.mu.Lock()
	n.agyQueues.byPane[agyTestPane].screenAt = time.Time{}
	n.agyQueues.mu.Unlock()

	if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{"Check the diff when done"}) {
		t.Fatalf("initial agyQueuedFor() = %q, want [Check the diff when done]", got)
	}
	<-firstEntered

	// Prompt is consumed while poll #1 is still in flight with the stale pre-consume screen.
	watch.seen = true
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
		t.Fatalf("agyQueuedFor() after consume = %q, want empty", got)
	}

	release1()
	select {
	case <-secondEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected follow-up repoll after stale in-flight poll finished (reads=%d)", reads.Load())
	}
	// Stale poll #1 has completed and poll #2 is in flight: the consumed prompt must NOT have been resurrected.
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
		t.Fatalf("agyQueuedFor() between stale poll #1 and repoll #2 = %q, want empty", got)
	}
	release2()
	waitFor(t, "pollAgyPaneQueue to finish", func() bool {
		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		p := n.agyQueues.byPane[agyTestPane]
		return p != nil && !p.reading
	})
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{"Typed in TUI..."}) {
		t.Fatalf("agyQueuedFor() after stale poll + repoll = %q, want [Typed in TUI...]", got)
	}
	if nReads := reads.Load(); nReads != 2 {
		t.Fatalf("pane.read calls = %d, want 2", nReads)
	}
}

func TestAgyQueueInFlightPollDoesNotClobberFreshRecord(t *testing.T) {
	defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
	agyQueuePollEvery = time.Hour

	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	waitFor(t, "seed pollAgyPaneQueue to settle", func() bool {
		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		p := n.agyQueues.byPane[agyTestPane]
		return p == nil || !p.reading
	})
	n.clearAgyQueue(agyTestRow, agyTestPane)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFirst) })
	defer release()
	f.handle("pane.read", func(map[string]any) any {
		select {
		case <-firstEntered:
		default:
			close(firstEntered)
		}
		<-releaseFirst
		return map[string]any{"read": map[string]any{"text": "  Working...\n"}}
	})

	if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
		t.Fatalf("initial agyQueuedFor() = %q, want empty", got)
	}
	<-firstEntered

	n.recordAgyQueued(agyTestRow, agyTestPane, "Follow up prompt", &agySendWatch{}, []string{"Follow up...", "Typed locally..."})
	release()

	waitFor(t, "stale pollAgyPaneQueue to finish", func() bool {
		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		p := n.agyQueues.byPane[agyTestPane]
		return p != nil && !p.reading
	})
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{"Follow up prompt", "Typed locally..."}) {
		t.Fatalf("agyQueuedFor() after stale empty poll = %q, want [Follow up prompt, Typed locally...]", got)
	}
}

func TestAgyQueueEmptyIDDoesNotMatchOtherPanes(t *testing.T) {
	n := &Node{}
	n.agyQueues.byPane = map[string]*agyPaneQueue{
		"%p1": {session: "", screenQueued: []string{"one..."}},
		"%p2": {session: "", screenQueued: []string{"two..."}},
	}
	if n.hasAgyQueued("", "%other") {
		t.Fatalf("hasAgyQueued(%q, %q) = true, want false", "", "%other")
	}
	n.clearAgyQueue("", "%p1")
	if !n.hasAgyQueued("", "%p2") {
		t.Fatalf("clearAgyQueue(%q, %q) unexpectedly cleared unrelated pane %q", "", "%p1", "%p2")
	}
}

func TestAgyQueueResetsOnConversationSwitch(t *testing.T) {
	userStep := func(text string) string {
		return fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano), text)
	}

	t.Run("conversation_switch_resets_and_fences_poll", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		const convA = agyTestID
		const convB = "22222222-2222-4222-8222-222222222222"
		_ = agyTestFile(t, n.agyDataRoot(), convA, userStep("start conv A"))
		_ = agyTestFile(t, n.agyDataRoot(), convB, userStep("start conv B"))

		a := agyTestAgent(agyTestPane, home, convA)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		waitFor(t, "seed pollAgyPaneQueue to settle", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			p := n.agyQueues.byPane[agyTestPane]
			return p == nil || !p.reading
		})
		n.clearAgyQueue(agyTestRow, agyTestPane)

		var reads atomic.Int32
		poll1Entered := make(chan struct{})
		releasePoll1 := make(chan struct{})
		release1 := sync.OnceFunc(func() { close(releasePoll1) })
		defer release1()
		f.handle("pane.read", func(map[string]any) any {
			if reads.Add(1) == 1 {
				close(poll1Entered)
				<-releasePoll1
				return map[string]any{"read": map[string]any{"text": "  Working...\nPrompt for conv A... (alt+m to send immediately)\n"}}
			}
			return map[string]any{"read": map[string]any{"text": "  Working...\n"}}
		})

		// Start an in-flight poll for conv A and record a tracked item for conv A.
		_ = n.agyQueuedFor(agyTestRow, agyTestPane)
		<-poll1Entered
		n.recordAgyQueued(agyTestRow, agyTestPane, "Prompt for conv A", &agySendWatch{}, []string{"Prompt for conv A..."})
		if n.hasAgyQueued("agy-w1-other", agyTestPane) {
			t.Fatalf("hasAgyQueued(agy-w1-other, %q) = true while queue belongs to %q, want false", agyTestPane, agyTestRow)
		}

		// Switch the same busy pane to conv B (/new or /resume) while conv A's pane.read poll is still in flight.
		n.mu.Lock()
		ag := n.agents[agyTestRow]
		if ag.AgentSession != nil {
			sCopy := *ag.AgentSession
			sCopy.Value = convB
			ag.AgentSession = &sCopy
		}
		n.agents[agyTestRow] = ag
		for k, list := range n.hostAgents {
			for i := range list {
				if list[i].PaneID == agyTestPane && list[i].AgentSession != nil {
					sCopy := *list[i].AgentSession
					sCopy.Value = convB
					list[i].AgentSession = &sCopy
				}
			}
			n.hostAgents[k] = list
		}
		n.mu.Unlock()

		if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
			t.Fatalf("agyQueuedFor() after switching to conv B = %q, want empty", got)
		}

		// Completing conv A's stale in-flight poll must not leak onto conv B.
		release1()
		waitFor(t, "conv B poll to finish", func() bool {
			n.agyQueues.mu.Lock()
			defer n.agyQueues.mu.Unlock()
			p := n.agyQueues.byPane[agyTestPane]
			return p != nil && p.conversation == convB && !p.reading
		})
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
			t.Fatalf("agyQueuedFor() on conv B after stale conv A poll = %q, want empty", got)
		}
	})

	t.Run("hasAgyQueued_and_recordAgyQueued_ignore_previous_conversation", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		const convA = agyTestID
		const convB = "33333333-3333-4333-8333-333333333333"
		_ = agyTestFile(t, n.agyDataRoot(), convA, userStep("start conv A"))
		_ = agyTestFile(t, n.agyDataRoot(), convB, userStep("start conv B"))

		a := agyTestAgent(agyTestPane, home, convA)
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		n.recordAgyQueued(agyTestRow, agyTestPane, "Old conv A prompt", &agySendWatch{}, []string{"Old conv A prompt..."})

		// Update the pane's reported conversation to conv B directly (before agyQueuedFor runs).
		n.mu.Lock()
		ag := n.agents[agyTestRow]
		if ag.AgentSession != nil {
			sCopy := *ag.AgentSession
			sCopy.Value = convB
			ag.AgentSession = &sCopy
		}
		n.agents[agyTestRow] = ag
		for k, list := range n.hostAgents {
			for i := range list {
				if list[i].PaneID == agyTestPane && list[i].AgentSession != nil {
					sCopy := *list[i].AgentSession
					sCopy.Value = convB
					list[i].AgentSession = &sCopy
				}
			}
			n.hostAgents[k] = list
		}
		n.mu.Unlock()

		if n.hasAgyQueued(agyTestRow, agyTestPane) {
			t.Fatal("hasAgyQueued() = true after pane switched to conv B, want false")
		}
		n.recordAgyQueued(agyTestRow, agyTestPane, "New conv B prompt", &agySendWatch{}, []string{"New conv B prompt..."})
		if got := n.agyQueuedFor(agyTestRow, agyTestPane); !slices.Equal(got, []string{"New conv B prompt"}) {
			t.Fatalf("agyQueuedFor() after recording on conv B = %q, want [New conv B prompt]", got)
		}
	})

	t.Run("first_conversation_bind_preserves_queue", func(t *testing.T) {
		defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
		agyQueuePollEvery = time.Hour

		n, f, home := herdrNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		_ = agyTestFile(t, n.agyDataRoot(), agyTestID, userStep("first conv"))

		// Pane starts without a reported conversation UUID yet.
		a := agyTestAgent(agyTestPane, home, "")
		a["agent_status"] = proto.StatusWorking
		seedAgents(t, n, f, a)
		f.handle("pane.read", func(map[string]any) any {
			return map[string]any{"read": map[string]any{"text": "  Working...\nFirst queued prompt... (alt+m to send immediately)\n"}}
		})
		n.recordAgyQueued(agyTestRow, agyTestPane, "First queued prompt", nil, []string{"First queued prompt..."})

		// Once the first conversation UUID binds, the already-queued prompt must be preserved.
		aWithConv := agyTestAgent(agyTestPane, home, agyTestID)
		aWithConv["agent_status"] = proto.StatusWorking
		f.reply("session.snapshot", snapshot(nil, nil, []any{aWithConv}, nil))
		rows := listSessions(t, n)
		found := false
		for _, s := range rows {
			if s.SessionID == agyTestRow {
				found = true
				if !slices.Equal(s.Queued, []string{"First queued prompt"}) {
					t.Fatalf("Session.Queued after initial conversation bind = %q, want [First queued prompt]", s.Queued)
				}
			}
		}
		if !found {
			t.Fatalf("missing session %q", agyTestRow)
		}
	})
}

func TestAgyQueuePrunesLostWatchOnFirstPass(t *testing.T) {
	defer func(d time.Duration) { agyQueuePollEvery = d }(agyQueuePollEvery)
	agyQueuePollEvery = time.Hour

	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	a := agyTestAgent(agyTestPane, home, agyTestID)
	a["agent_status"] = proto.StatusWorking
	seedAgents(t, n, f, a)
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, "")
	if err := appendAgyTranscriptStep(file, "initial content before rewind"); err != nil {
		t.Fatal(err)
	}
	f.handle("pane.read", func(map[string]any) any {
		return map[string]any{"read": map[string]any{"text": "  Working...\n"}}
	})

	const prompt = "Follow up before rewind"
	watch := n.watchAgySend(agyTestRow, agyTestPane, prompt, time.Now())
	if watch == nil || watch.off == 0 {
		t.Fatalf("expected watch with non-zero offset, got %+v", watch)
	}
	n.recordAgyQueued(agyTestRow, agyTestPane, prompt, watch, []string{"Follow up before rewind..."})

	// Truncate/rewind the transcript so watch.took() marks watch.lost = true and returns false.
	if err := os.Truncate(file, 0); err != nil {
		t.Fatal(err)
	}
	if got := n.agyQueuedFor(agyTestRow, agyTestPane); len(got) != 0 {
		t.Fatalf("first agyQueuedFor() after transcript rewind = %q, want empty", got)
	}
	waitFor(t, "repoll after lost watch to finish", func() bool {
		n.agyQueues.mu.Lock()
		defer n.agyQueues.mu.Unlock()
		p := n.agyQueues.byPane[agyTestPane]
		return p == nil || !p.reading
	})
}
