package sessionops_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type compactHerdr struct {
	t              *testing.T
	home           string
	sessionID      string
	transcriptPath string

	mu          sync.Mutex
	status      string
	gone        bool
	screen      string
	prompts     []string
	inFlight    int
	maxInFlight int
	onPrompt    func(text string)
}

func startCompactClaudeNode(t *testing.T, sessionID, status string) (*testNode, *compactHerdr) {
	t.Helper()
	// Start a standalone testNode first, then bind our custom herdr socket in its HOME.
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	proj := filepath.Join(home, ".claude", "projects", "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(proj, sessionID+".jsonl")
	now := time.Now().UTC()
	initial := strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"` + now.Add(-2*time.Minute).Format(time.RFC3339) + `","message":{"role":"user","content":"work"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + now.Add(-time.Minute).Format(time.RFC3339) + `","message":{"id":"m1","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":190000},"content":[{"type":"text","text":"done"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d1","parentUuid":"a1","timestamp":"` + now.Add(-50*time.Second).Format(time.RFC3339) + `","durationMs":1000}`,
	}, "\n") + "\n"
	if err := os.WriteFile(tp, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	h := &compactHerdr{
		t:              t,
		home:           home,
		sessionID:      sessionID,
		transcriptPath: tp,
		status:         status,
		screen:         "────\n❯ \n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n",
	}

	sock := filepath.Join(home, "herdr.sock")
	_ = os.Remove(sock)
	listener, err := herdr.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go h.serve(conn)
		}
	}()

	n.engine = "herdr"
	n.configure()
	n.untilRow("compact claude session listed", sessionID, func(s proto.Session) bool {
		return s.SessionID == sessionID && s.ContextTokens == 190000
	})
	return n, h
}

func (h *compactHerdr) serve(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	var asked struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &asked) != nil {
		return
	}
	answer, _ := json.Marshal(map[string]any{"id": asked.ID, "result": h.answer(asked.Method, asked.Params)})
	_, _ = conn.Write(append(answer, '\n'))
}

func (h *compactHerdr) answer(method string, params json.RawMessage) any {
	h.mu.Lock()
	agent := map[string]any{
		"agent": "claude", "agent_status": h.status, "pane_id": pane, "tab_id": "w1:t1", "workspace_id": "w1",
		"cwd": h.home, "agent_session": map[string]any{"kind": "id", "value": h.sessionID},
	}
	gone := h.gone
	screenText := h.screen
	onPrompt := h.onPrompt
	h.mu.Unlock()

	switch method {
	case "session.snapshot":
		agents := []any{agent}
		if gone {
			agents = []any{}
		}
		return map[string]any{"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "panes": agents, "agents": agents}}
	case "agent.get":
		if gone {
			return map[string]any{"error": "pane_not_found"}
		}
		return map[string]any{"agent": agent}
	case "pane.read":
		return map[string]any{"read": map[string]any{"text": screenText}}
	case "agent.prompt", "pane.send_text":
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(params, &p)
		h.mu.Lock()
		h.inFlight++
		if h.inFlight > h.maxInFlight {
			h.maxInFlight = h.inFlight
		}
		h.prompts = append(h.prompts, p.Text)
		h.mu.Unlock()
		if onPrompt != nil {
			onPrompt(p.Text)
		}
		h.mu.Lock()
		h.inFlight--
		h.mu.Unlock()
	}
	return map[string]any{}
}

func (h *compactHerdr) setStatus(status, screen string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if status != "" {
		h.status = status
	}
	if screen != "" {
		h.screen = screen
	}
}

func (h *compactHerdr) setGone(gone bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gone = gone
}

func (h *compactHerdr) gotPrompts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.prompts)
}

// keepTranscript has the terminal write what it is given to the transcript, as Claude does: a send ends once it finds its text there.
func (h *compactHerdr) keepTranscript() {
	h.mu.Lock()
	h.onPrompt = func(text string) {
		f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		if text == "/compact" {
			_, _ = f.WriteString(`{"type":"system","subtype":"compact_boundary","uuid":"cb1","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `"}` + "\n")
			return
		}
		line, _ := json.Marshal(map[string]any{
			"type": "user", "uuid": "u-" + text, "timestamp": time.Now().UTC().Format(time.RFC3339),
			"message": map[string]any{"role": "user", "content": text},
		})
		_, _ = f.Write(append(line, '\n'))
	}
	h.mu.Unlock()
}

func decodeCompactEvents(raw []string) []nodeproto.CompactDeliveryEvent {
	out := make([]nodeproto.CompactDeliveryEvent, 0, len(raw))
	for _, s := range raw {
		var ev nodeproto.CompactDeliveryEvent
		if json.Unmarshal([]byte(s), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out
}

func TestSessionSendCompactHeldSerializedFIFO(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	n, h := startCompactClaudeNode(t, sid, proto.StatusWorking)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	h.mu.Lock()
	h.onPrompt = func(text string) {
		if text == "/compact" {
			f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.WriteString(`{"type":"system","subtype":"compact_boundary","uuid":"cb1","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `"}` + "\n")
				_ = f.Close()
			}
			return
		}
		if text == "first" {
			firstOnce.Do(func() { close(firstEntered) })
			<-releaseFirst
		}
		if f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			line, _ := json.Marshal(map[string]any{
				"type": "user", "uuid": "u-" + text, "timestamp": time.Now().UTC().Format(time.RFC3339),
				"message": map[string]any{"role": "user", "content": text},
			})
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
	h.mu.Unlock()

	r1 := n.ask("session.send", sid, map[string]any{"text": "first", "compact_if_full": true, "client_msg_id": "m1"})
	r2 := n.ask("session.send", sid, map[string]any{"text": "second", "compact_if_full": true, "client_msg_id": "m2"})
	for _, r := range []reply{r1, r2} {
		if !strings.Contains(r.result, `"compact_after_turn":true`) || !strings.Contains(r.result, `"queued":true`) {
			t.Fatalf("expected queued compact_after_turn reply, got %+v", r)
		}
	}

	// End the active turn; first must start and block on releaseFirst while second stays queued.
	h.setStatus(proto.StatusIdle, "")
	n.must("sessions.list", map[string]any{})
	select {
	case <-firstEntered:
	case <-time.After(patience):
		t.Fatal("timed out waiting for first held send to deliver")
	}

	// While first is blocked in onPrompt, second must not have entered yet.
	for _, p := range h.gotPrompts() {
		if p == "second" {
			t.Fatal("second held send overtook first before first finished")
		}
	}
	close(releaseFirst)

	n.until("both compact delivery events", func() bool {
		return len(decodeCompactEvents(n.events(nodeproto.EventCompactDelivery))) == 2
	})
	evs := decodeCompactEvents(n.events(nodeproto.EventCompactDelivery))
	if !evs[0].Delivered || evs[0].ClientMsgID != "m1" || !evs[1].Delivered || evs[1].ClientMsgID != "m2" {
		t.Fatalf("unexpected delivery events: %+v", evs)
	}
	h.mu.Lock()
	maxInFlight := h.maxInFlight
	h.mu.Unlock()
	if maxInFlight != 1 {
		t.Fatalf("held sends overlapped: maxInFlight=%d", maxInFlight)
	}
	var nonCompact []string
	for _, p := range h.gotPrompts() {
		if p != "/compact" {
			nonCompact = append(nonCompact, p)
		}
	}
	if !slices.Equal(nonCompact, []string{"first", "second"}) {
		t.Fatalf("delivered order = %v, want [first second]", nonCompact)
	}
}

func TestSessionSendCompactAfterTurnOutcomeEvents(t *testing.T) {
	t.Run("failure", func(t *testing.T) {
		const sid = "22222222-2222-4222-8222-222222222222"
		n, h := startCompactClaudeNode(t, sid, proto.StatusWorking)
		r := n.ask("session.send", sid, map[string]any{"text": "held-fail", "compact_if_full": true, "client_msg_id": "msg-fail-1"})
		if !strings.Contains(r.result, `"compact_after_turn":true`) {
			t.Fatalf("expected compact_after_turn reply, got %+v", r)
		}

		// Close the terminal so waitTurnEnd fails after goneTicks.
		h.setGone(true)
		n.must("sessions.list", map[string]any{})
		n.until("compact delivery failure event", func() bool {
			for _, ev := range decodeCompactEvents(n.events(nodeproto.EventCompactDelivery)) {
				if ev.SessionID == sid && ev.ClientMsgID == "msg-fail-1" && !ev.Delivered && strings.Contains(ev.Error, "stopped before its turn ended") {
					return true
				}
			}
			return false
		})
	})

	t.Run("success", func(t *testing.T) {
		const sid = "33333333-3333-4333-8333-333333333333"
		n, h := startCompactClaudeNode(t, sid, proto.StatusWorking)
		h.mu.Lock()
		h.onPrompt = func(text string) {
			f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return
			}
			defer f.Close()
			if text == "/compact" {
				_, _ = f.WriteString(`{"type":"system","subtype":"compact_boundary","uuid":"cb1","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `"}` + "\n")
				return
			}
			line, _ := json.Marshal(map[string]any{
				"type": "user", "uuid": "u-" + text, "timestamp": time.Now().UTC().Format(time.RFC3339),
				"message": map[string]any{"role": "user", "content": text},
			})
			_, _ = f.Write(append(line, '\n'))
		}
		h.mu.Unlock()

		r := n.ask("session.send", sid, map[string]any{"text": "held-ok", "compact_if_full": true, "client_msg_id": "msg-ok-1"})
		if !strings.Contains(r.result, `"compact_after_turn":true`) {
			t.Fatalf("expected compact_after_turn reply, got %+v", r)
		}

		h.setStatus(proto.StatusIdle, "")
		n.must("sessions.list", map[string]any{})
		n.until("compact delivery success event", func() bool {
			for _, ev := range decodeCompactEvents(n.events(nodeproto.EventCompactDelivery)) {
				if ev.SessionID == sid && ev.ClientMsgID == "msg-ok-1" && ev.Delivered && ev.Error == "" {
					return true
				}
			}
			return false
		})
		// The manager gives its mark to the turn after this report: held behind a turn, or behind the compaction's own.
		reported := func(message string) func() bool {
			return func() bool {
				return slices.Contains(n.events("session.turn"), `{"session_id":"`+sid+`","client_msg_id":"`+message+`","held":true}`)
			}
		}
		n.until("the held message's report", reported("msg-ok-1"))
		f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(`{"type":"assistant","uuid":"a9","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `","message":{"id":"m9","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":190000},"content":[{"type":"text","text":"done"}]}}` + "\n" +
			`{"type":"system","subtype":"turn_duration","uuid":"d9","parentUuid":"a9","timestamp":"` + time.Now().UTC().Format(time.RFC3339) + `","durationMs":1000}` + "\n")
		_ = f.Close()
		n.untilRow("the full context again", sid, func(s proto.Session) bool { return s.ContextTokens == 190000 })
		if r := n.ask("session.send", sid, map[string]any{"text": "inline-ok", "compact_if_full": true, "client_msg_id": "msg-inline-1"}); r.result == "" {
			t.Fatalf("%+v", r)
		}
		n.until("the report of the message behind its own compaction", reported("msg-inline-1"))
	})
}

func TestSessionSendClaudeNativeCompactAndScreenSignals(t *testing.T) {
	t.Run("skips redundant /compact after large compact_boundary summary", func(t *testing.T) {
		const sid = "44444444-4444-4444-8444-444444444444"
		n, h := startCompactClaudeNode(t, sid, proto.StatusIdle)

		now := time.Now().UTC()
		summary := strings.Repeat("summary ", 60*1024)
		f, err := os.OpenFile(h.transcriptPath, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(
			`{"type":"system","subtype":"compact_boundary","uuid":"cb1","timestamp":"` + now.Format(time.RFC3339) + `","compactMetadata":{"trigger":"auto","preTokens":190000}}` + "\n" +
				`{"type":"user","uuid":"s1","parentUuid":"cb1","isCompactSummary":true,"timestamp":"` + now.Add(time.Second).Format(time.RFC3339) + `","message":{"role":"user","content":"` + summary + `"}}` + "\n",
		)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}

		h.keepTranscript()
		r := n.ask("session.send", sid, map[string]any{"text": "follow up", "compact_if_full": true})
		if r.code != "" || !strings.Contains(r.result, `"ok":true`) {
			t.Fatalf("session.send failed: %+v", r)
		}
		got := h.gotPrompts()
		if slices.Contains(got, "/compact") || !slices.Equal(got, []string{"follow up"}) {
			t.Fatalf("expected only [follow up] without redundant /compact, got %v", got)
		}
	})

	t.Run("claude spinner screen triggers hold even while agent_status lags as idle", func(t *testing.T) {
		const sid = "55555555-5555-4555-8555-555555555555"
		n, h := startCompactClaudeNode(t, sid, proto.StatusIdle)
		h.setStatus(proto.StatusIdle, "✻ Compacting conversation… (4s · esc to interrupt)\n────\n❯ \n────\n  ⏵⏵ bypass permissions on · esc to interrupt\n")

		r := n.ask("session.send", sid, map[string]any{"text": "after spinner", "compact_if_full": true, "client_msg_id": "m-spin"})
		if !strings.Contains(r.result, `"compact_after_turn":true`) {
			t.Fatalf("expected Claude spinner screen to trigger compact_after_turn hold, got %+v", r)
		}
		// Let the turn finish so the held goroutine drains cleanly before cleanup.
		h.keepTranscript()
		h.setStatus(proto.StatusIdle, "────\n❯ \n────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n")
		n.until("held spinner send delivered", func() bool {
			return len(decodeCompactEvents(n.events(nodeproto.EventCompactDelivery))) == 1
		})
	})
}
