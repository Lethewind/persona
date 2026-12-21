//go:build peerlive && windows && (!node_shard || node_claude)

package node

// A live check of #5961 on a real Windows machine (#23155): Stop and a question's answer, from the phone, to a Claude
// Code in a terminal Persona does not drive. The claude is a throwaway one started for the test in a real pseudo
// console (ConPTY), with a CLAUDE_CONFIG_DIR of its own in an empty folder, never a session the user has open. Its
// model is a local stand-in for the Messages API (ANTHROPIC_BASE_URL), so no account, sign-in or credential is used.
// The node runs in this test process with that config directory as its home's, and is driven through the requests
// the hub makes: codex.answer for the question card (outsideAnswer) and session.interrupt for Stop
// (interruptOutside). With no Persona plugin in that config directory, both go through the session's peer inbox, a
// named pipe, at priority now. The claude runs in the default permission mode, as #5961 was measured in, and its
// console is closed at the end.
//
//	PERSONA_TEST_CLAUDE  the claude.exe to run (required: nothing runs without it)
//
// PERSONA_TEST_CLAUDE=<claude.exe> go test -tags peerlive -run TestClaudeOutsideStopAnswerLiveWindows ./internal/node/ -v -timeout 10m

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	stopAskQuestion = "Which color should the check use?"
	stopAskPick     = "Green"
)

func TestClaudeOutsideStopAnswerLiveWindows(t *testing.T) {
	claude := os.Getenv("PERSONA_TEST_CLAUDE")
	if claude == "" {
		t.Skip("set PERSONA_TEST_CLAUDE to the claude.exe to run")
	}
	if !filepath.IsAbs(claude) {
		t.Fatal("PERSONA_TEST_CLAUDE must be an absolute path")
	}
	version, _ := exec.Command(claude, "--version").Output()
	t.Logf("claude %s", strings.TrimSpace(string(version)))

	n, _, home := herdrNode(t)
	home = longPath(home)
	n.home = home
	config := filepath.Join(home, ".claude")
	work := filepath.Join(home, "work")
	for _, d := range []string{config, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	api := newStopAskAPI(t)
	projects := map[string]any{}
	for _, p := range []string{work, filepath.ToSlash(work)} {
		projects[p] = map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}
	}
	writeJSONFile(t, filepath.Join(config, ".claude.json"), map[string]any{"hasCompletedOnboarding": true,
		"projects": projects, "theme": "dark"})

	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "ORCA_") || strings.HasPrefix(upper, "HERDR_") || strings.HasPrefix(upper, "TERN_") ||
			strings.HasPrefix(upper, "PERSONA_") || strings.HasPrefix(upper, "CLAUDE") || strings.HasPrefix(upper, "ANTHROPIC_") ||
			strings.HasPrefix(upper, "CODEX_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "CLAUDE_CONFIG_DIR="+config, "ANTHROPIC_BASE_URL="+api.server.URL, "ANTHROPIC_AUTH_TOKEN=persona-stub",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1")
	// The default permission mode, as #5961 was measured in: 2.1.337 starts in auto mode, whose classifier would ask
	// the stand-in model about each tool call.
	c := openLiveArgv(t, work, env, claude, "--permission-mode", "default")
	defer func() {
		if t.Failed() { // what the claude showed when a wait ran out
			t.Logf("the screen at the end:\n%s", lastScreenLines(c.screen(), 24))
		}
		c.close()
		t.Logf("closed the throwaway claude's console (pid %d)", c.pid)
	}()

	// The claude comes up with an inbox, and the node lists it as a Claude in another terminal.
	var proc claudeProc
	dialogs := &startupDialogs{}
	waitWithin(t, 90*time.Second, "the throwaway claude's session file with an inbox", func() bool {
		for _, x := range n.liveClaudes() {
			if x.pid == int(c.pid) && x.MessagingSocketPath != "" {
				proc = x
				return true
			}
		}
		dialogs.answer(t, c)
		return false
	})
	id := proc.SessionID
	t.Logf("claude pid %d session %s, inbox %s, entrypoint %q, source %q", proc.pid, id, proc.MessagingSocketPath,
		proc.Entrypoint, n.outsideSource(proc))
	if n.outsideSource(proc) != proto.SourceClaudeTerminal {
		t.Fatalf("not listed as a Claude in another terminal")
	}
	waitWithin(t, 90*time.Second, "the input box", func() bool {
		dialogs.answer(t, c)
		s := c.screen()
		return strings.Contains(s, "for shortcuts") || strings.Contains(s, "shift+tab to cycle")
	})

	// 1. The person at the computer asks for something that makes Claude ask a question; the phone answers its card.
	typeLive(t, c, "persona-ask: ask me which color to use, with AskUserQuestion")
	var card proto.Interaction
	waitWithin(t, 90*time.Second, "the question card", func() bool {
		for _, ix := range n.outsideAskCards() {
			if ix.SessionID == id {
				card = ix
				return true
			}
		}
		return false
	})
	t.Logf("card %s: %d question(s), first %q with %d options; can_cancel %v", card.ID, len(card.Questions),
		card.Questions[0].Question, len(card.Questions[0].Options), card.CanCancel)
	t.Logf("screen with the question:\n%s", lastScreenLines(c.screen(), 16))
	asked := time.Now()
	if _, err := request(t, n, "codex.answer", map[string]any{"session_id": id, "id": card.ID,
		"resolution": map[string]any{"answers": map[string]string{stopAskQuestion: stopAskPick}}}); err != nil {
		t.Fatalf("answer: %v", err)
	}
	t.Logf("codex.answer returned after %s", time.Since(asked).Round(time.Millisecond))
	got := api.waitFor(t, c, 60*time.Second, func(r stopAskRequest) bool { return r.main && strings.Contains(r.last, stopAskPick) })
	t.Logf("the model got the answer %s after it was sent; the turn's tool result: %q", got.at.Sub(asked).Round(time.Millisecond),
		got.toolResult)
	waitIdle(t, n, c, id, "after the answer")
	t.Logf("screen after the answer:\n%s", lastScreenLines(c.screen(), 16))

	// 2. A long reply is being written; the phone presses Stop.
	typeLive(t, c, "persona-slow: write a long story")
	slow := api.waitFor(t, c, 60*time.Second, func(r stopAskRequest) bool { return r.main && r.slow })
	waitWithin(t, 30*time.Second, "the session busy", func() bool { return outsideStatus(n, id) == "busy" })
	// Stop while the reply is being written: a few of its words have gone out (Claude Code 2.1.337 draws a streamed
	// reply only once it ends, so the screen cannot say).
	waitWithin(t, 30*time.Second, "a few words of the reply sent", func() bool { return slow.words.Load() >= 5 })
	stopped := time.Now()
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": id}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	t.Logf("session.interrupt returned after %s", time.Since(stopped).Round(time.Millisecond))
	select {
	case <-slow.cut:
		t.Logf("the reply being written was cut %s after Stop", time.Since(stopped).Round(time.Millisecond))
	case <-time.After(30 * time.Second):
		t.Errorf("the reply being written was not cut within 30 s of Stop")
	}
	stopHead := firstWords(prompts.PeerStop(), 6)
	after := api.waitFor(t, c, 60*time.Second, func(r stopAskRequest) bool { return r.main && strings.Contains(r.last, stopHead) })
	t.Logf("the model got the stop message %s after Stop", after.at.Sub(stopped).Round(time.Millisecond))
	waitIdle(t, n, c, id, "after Stop")
	t.Logf("screen after Stop:\n%s", lastScreenLines(c.screen(), 16))

	// 3. At rest, a Stop sends nothing and succeeds. Shown by what follows it: a prompt typed afterwards reaches the
	// model and its turn ends, and no request since the Stop carried the stop message (one the inbox took would have
	// started a turn of its own, or gone in with that prompt's).
	before := api.count()
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": id}); err != nil {
		t.Errorf("stop at rest: %v", err)
	}
	typeLive(t, c, "persona-last: reply with OK")
	api.waitFor(t, c, 60*time.Second, func(r stopAskRequest) bool { return r.main && strings.Contains(r.prompt, "persona-last") })
	waitIdle(t, n, c, id, "after the last prompt")
	for _, r := range api.since(before) {
		if strings.Contains(r.prompt, stopHead) {
			t.Errorf("a Stop at rest reached the model: %q", lastScreenLines(r.prompt, 4))
		}
	}
}

// outsideStatus is the status Claude Code wrote for session id ("" when the node does not list it outside).
func outsideStatus(n *Node, id string) string {
	c, ok := n.outsideClaude(id)
	if !ok {
		return ""
	}
	return c.Status
}

// waitIdle waits up to a minute for session id to be at rest (the deferred close shows the screen when it is not).
func waitIdle(t *testing.T, n *Node, c *liveConsole, id, when string) {
	t.Helper()
	waitWithin(t, time.Minute, "the session at rest "+when, func() bool { return outsideStatus(n, id) == "idle" })
}

// startupDialogs answers what a fresh claude may ask before its input box: the folder trust and a custom key. Each
// dialog's screen is answered once: a key goes again only after the screen has changed.
type startupDialogs struct{ answered string }

func (d *startupDialogs) answer(t *testing.T, c *liveConsole) {
	s := c.screen()
	if s == d.answered {
		return
	}
	switch {
	case strings.Contains(s, "Do you trust the files in this folder"), strings.Contains(s, "Yes, I trust this folder"):
		t.Logf("answering the folder trust dialog")
		c.keys(t, "enter")
		d.answered = s
	case strings.Contains(s, "Do you want to use this API key"):
		t.Logf("answering the API key dialog")
		c.keys(t, "up", "enter")
		d.answered = s
	}
}

// typeLive types text into the console as a person would and presses Enter once the box shows it. The box is found by
// the text's first word: the emulator may draw the box's spaces as its border.
func typeLive(t *testing.T, c *liveConsole, text string) {
	t.Helper()
	word := strings.Fields(text)[0]
	shown := strings.Count(c.screen(), word)
	if _, err := c.in.WriteString(text); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 10*time.Second, "the typed text in the input box", func() bool { return strings.Count(c.screen(), word) > shown })
	c.keys(t, "enter")
}

func lastScreenLines(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, " "))
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func firstWords(s string, n int) string {
	return strings.Join(strings.Fields(s)[:min(n, len(strings.Fields(s)))], " ")
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// stopAskAPI stands in for the Messages API: the main loop's request for "persona-ask" calls AskUserQuestion, for
// "persona-slow" writes a long reply slowly (until the client goes), and anything else is answered "OK".
type stopAskAPI struct {
	server *httptest.Server
	mu     sync.Mutex
	reqs   []stopAskRequest
	seen   chan struct{}
}

type stopAskRequest struct {
	at         time.Time
	main       bool   // the session's own loop: AskUserQuestion is among its tools
	last       string // the text of the last user message
	prompt     string // its newest text that is not a reminder
	toolResult string // a tool result in it
	slow       bool
	cut        chan struct{} // closed when a slow reply's client went before its end
	words      *atomic.Int32 // the words of a slow reply sent so far
}

func newStopAskAPI(t *testing.T) *stopAskAPI {
	a := &stopAskAPI{seen: make(chan struct{}, 1)}
	a.server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.server.Close)
	return a
}

func (a *stopAskAPI) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.reqs)
}

// since is the requests from the i-th on.
func (a *stopAskAPI) since(i int) []stopAskRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]stopAskRequest(nil), a.reqs[min(i, len(a.reqs)):]...)
}

// waitFor waits for a request ok accepts and returns it.
func (a *stopAskAPI) waitFor(t *testing.T, c *liveConsole, d time.Duration, ok func(stopAskRequest) bool) stopAskRequest {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		a.mu.Lock()
		for _, r := range a.reqs {
			if ok(r) {
				a.mu.Unlock()
				return r
			}
		}
		a.mu.Unlock()
		if time.Now().After(deadline) {
			a.mu.Lock()
			for _, r := range a.reqs[max(0, len(a.reqs)-3):] {
				t.Logf("request: main %v slow %v prompt %q", r.main, r.slow, lastScreenLines(r.prompt, 6))
			}
			a.mu.Unlock()
			t.Fatalf("the stand-in model did not get the expected request within %s; the screen:\n%s", d, lastScreenLines(c.screen(), 20))
		}
		select {
		case <-a.seen:
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *stopAskAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":10}`)
			return
		}
		http.NotFound(w, r)
		return
	}
	var body struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	req := stopAskRequest{at: time.Now(), cut: make(chan struct{}), words: &atomic.Int32{}}
	for _, tool := range body.Tools {
		req.main = req.main || tool.Name == askTool
	}
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role != "user" {
			continue
		}
		var text, prompt string
		if json.Unmarshal(body.Messages[i].Content, &text) == nil {
			prompt = text
		} else {
			var blocks []struct {
				Type    string          `json:"type"`
				Text    string          `json:"text"`
				Content json.RawMessage `json:"content"`
			}
			_ = json.Unmarshal(body.Messages[i].Content, &blocks)
			for _, b := range blocks {
				switch b.Type {
				case "text":
					text += b.Text + "\n"
					if !strings.HasPrefix(strings.TrimSpace(b.Text), "<system-reminder>") {
						prompt = b.Text // the turn's newest words, not a reminder Claude Code adds
					}
				case "tool_result":
					req.toolResult = string(b.Content)
				}
			}
		}
		req.last, req.prompt = text, prompt
		break
	}
	// Decided by the turn's newest words: Claude Code may keep an earlier message (the prompt a Stop interrupted, an
	// inbox message) in the same user turn.
	req.slow = req.main && strings.Contains(req.prompt, "persona-slow")
	ask := req.main && strings.Contains(req.prompt, "persona-ask")
	a.mu.Lock()
	a.reqs = append(a.reqs, req)
	a.mu.Unlock()
	select {
	case a.seen <- struct{}{}:
	default:
	}
	model := body.Model
	if model == "" {
		model = "claude-stub"
	}
	if !body.Stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_stub", "type": "message", "role": "assistant", "model": model,
			"content": []map[string]any{{"type": "text", "text": "OK"}}, "stop_reason": "end_turn",
			"usage": map[string]any{"input_tokens": 1, "output_tokens": 1}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	send := func(event string, data map[string]any) bool {
		b, _ := json.Marshal(data)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_stub", "type": "message",
		"role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}})
	stop := "end_turn"
	switch {
	case ask:
		input, _ := json.Marshal(map[string]any{"questions": []map[string]any{{"question": stopAskQuestion, "header": "Color",
			"multiSelect": false, "options": []map[string]any{
				{"label": "Blue", "description": "Use blue for the check."},
				{"label": stopAskPick, "description": "Use green for the check."}}}}})
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": "toolu_stub_ask", "name": askTool, "input": map[string]any{}}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		stop = "tool_use"
	case req.slow:
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		for i := 0; i < 400; i++ {
			select {
			case <-r.Context().Done():
				close(req.cut)
				return
			case <-time.After(300 * time.Millisecond):
			}
			if !send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": fmt.Sprintf("word%d ", i)}}) {
				close(req.cut)
				return
			}
			req.words.Add(1)
		}
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	default:
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": "OK"}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	}
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 1}})
	send("message_stop", map[string]any{"type": "message_stop"})
}
