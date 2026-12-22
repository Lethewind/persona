package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

// syncBuf is a log sink a test reads while the call may still write to it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// heardConversation is a ready call on wire w whose upstream frames land in the returned link and whose log in buf.
func heardConversation(t *testing.T, w wire) (*conversation, *recLink, *syncBuf) {
	up, buf := &recLink{left: -1}, &syncBuf{}
	c := captionConversation(t)
	c.pl, c.w, c.ready, c.up, c.outRate = &Plugin{logger: log.New(buf, "", 0)}, w, true, up, 24000
	return c, up, buf
}

func (l *recLink) ofType(typ string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, f := range l.frames {
		if f["type"] == typ {
			out = append(out, f)
		}
	}
	return out
}

func assistantContents(h []pipelineChatMessage) []string {
	var out []string
	for _, m := range h {
		if m.Role == "assistant" {
			out = append(out, m.Content)
		}
	}
	return out
}

func pipelineHeard(t *testing.T, p *pipelineLink, reply, text string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "pipeline.heard", "id": reply, "text": text})
	if err := p.Write(context.Background(), websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

// The pipeline keeps only what the user heard of a reply cut while TTS spoke it: before the barge-in its history has
// the whole reply, after it only the heard sentence, whether the cut came after the reply was kept or before.
func TestPipelineHistoryKeepsOnlyHeardText(t *testing.T) {
	p := &pipelineLink{closed: make(chan struct{}), pendingTools: map[string]bool{}}
	p.history = []pipelineChatMessage{{Role: "user", Content: "tell me a story"}}
	p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: "Once upon a time. The dragon woke up.", reply: "pipe-1"})
	if got := assistantContents(p.history); len(got) != 1 || got[0] != "Once upon a time. The dragon woke up." {
		t.Fatalf("before the barge-in: %q", got)
	}
	pipelineHeard(t, p, "pipe-1", "Once upon a time.")
	if got := assistantContents(p.history); len(got) != 1 || got[0] != "Once upon a time." {
		t.Fatalf("after the barge-in: %q", got)
	}

	// Told before the reply is kept (its stream is still being read): cut as it is kept.
	pipelineHeard(t, p, "pipe-2", "Sure.")
	p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: "Sure. Here is the unheard rest.", reply: "pipe-2"})
	if got := assistantContents(p.history); len(got) != 2 || got[1] != "Sure." {
		t.Fatalf("heard before kept: %q", got)
	}

	// Nothing heard: the reply goes, unless it called a tool (whose result must still follow it).
	p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: "Never played.", reply: "pipe-3"})
	pipelineHeard(t, p, "pipe-3", "")
	tool := []pipelineChatToolCall{{ID: "c1", Type: "function", Function: pipelineChatToolCallFunc{Name: "delegate_task", Arguments: "{}"}}}
	p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: "Let me check.", ToolCalls: tool, reply: "pipe-4"})
	pipelineHeard(t, p, "pipe-4", "")
	got := assistantContents(p.history)
	if len(got) != 3 || got[2] != "" || len(p.history[len(p.history)-1].ToolCalls) != 1 {
		t.Fatalf("nothing heard: %q", got)
	}
	for _, m := range p.history {
		if strings.Contains(m.Content, "unheard") || strings.Contains(m.Content, "Never played") || strings.Contains(m.Content, "dragon") {
			t.Fatalf("unplayed text kept: %+v", p.history)
		}
	}
}

// A cut TTS reply tells a pipeline the pieces whose audio played out; a piece still playing is not heard.
func TestTTSCutTellsPipelineOnlyPlayedPieces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, _ := heardConversation(t, pipelineWire{})
		now := time.Now()
		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{{replyID: "pipe-1", sent: 3 * time.Second, playEnd: now.Add(2 * time.Second),
			pieces: []ttsPieceEnd{{"First sentence.", 500 * time.Millisecond}, {"Second one.", 3 * time.Second}}}}
		c.tellHeardLocked(now) // 1 s of the 3 s sent has played
		c.mu.Unlock()
		synctest.Wait()
		f := up.ofType("pipeline.heard")
		if len(f) != 1 || f[0]["id"] != "pipe-1" || f[0]["text"] != "First sentence." {
			t.Fatalf("heard: %v", f)
		}
	})
}

// A realtime call whose replies TTS speaks (text-only output) cannot truncate text items: nothing is sent, and the log
// says the history keeps the reply whole.
func TestTTSCutOnRealtimeDegradesWithALog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, up, buf := heardConversation(t, realtimeWire{})
		c.mu.Lock()
		c.ttsTurns = []*ttsCallTurn{{replyID: "resp_1", sent: time.Second, playEnd: time.Now().Add(time.Second)}}
		c.tellHeardLocked(time.Now())
		c.mu.Unlock()
		synctest.Wait()
		if n := len(up.ofType("conversation.item.truncate")) + len(up.ofType("pipeline.heard")); n != 0 {
			t.Fatalf("sent %d frames", n)
		}
		if !strings.Contains(buf.String(), "reply resp_1 cut: what of it was heard cannot be told to the service") {
			t.Fatalf("log: %q", buf.String())
		}
	})
}

// End to end on a pipeline call: the model's whole reply streams before TTS has spoken it, the app cuts it in its second
// sentence, and the next chat request carries only the first sentence as the model's line.
func TestPipelineBargeInAfterTheReplyKeepsOnlyItsPlayedSentence(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	hub := agentHub(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/audio/voices", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"voices":[{"id":"af_heart","name":"Heart"}],"default":"af_heart"}`)
	})
	mux.HandleFunc("POST /v1/audio/speech", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		frames := 10 // 200 ms for the first sentence, 8 s for the second
		if strings.Contains(fmt.Sprint(body["input"]), "Second") {
			frames = 400
		}
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		_, _ = w.Write(bytes.Repeat(pcmTone(480, 2000), frames))
	})
	ttsSrv := httptest.NewServer(mux)
	t.Cleanup(ttsSrv.Close)
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"text":""}`)
	}))
	t.Cleanup(sttSrv.Close)

	asked := make(chan []pipelineChatMessage, 2)
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req pipelineChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) == 0 {
			return
		}
		if last := req.Messages[len(req.Messages)-1]; last.Content == "Tell me two things" || last.Content == "What did you just say?" {
			asked <- req.Messages
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		reply := "First sentence is short. Second sentence is much longer and keeps the speaker busy for quite a while."
		if last := req.Messages[len(req.Messages)-1]; last.Content != "Tell me two things" {
			reply = "I said the first sentence."
		}
		writeSSEData(w, flusher, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": reply}}}})
		writeSSEData(w, flusher, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(chatSrv.Close)

	cfg, err := Merge(Sources{Form: json.RawMessage(fmt.Sprintf(`{"dialect": "pipeline", "url": %q, "default_model": "local-llm",
		"stt_url": %q, "tts_url": %q, "tts_default_voice": "af_heart"}`, chatSrv.URL+"/v1", sttSrv.URL+"/v1", ttsSrv.URL))})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	a := dialApp(t, testPlugin(t, cfg, hub.server(t)), boundStart("a1", map[string]any{"voice": "af_heart"}))
	a.until(ofType("ready"))
	a.send(map[string]any{"type": "text", "text": "Tell me two things"})
	<-asked
	for got := 0; got < 50; { // the first sentence and the start of the second reach the app
		select {
		case <-a.audio:
			got++
		case <-a.frames:
		case <-time.After(10 * time.Second):
			t.Fatal("no TTS audio")
		}
	}
	time.Sleep(600 * time.Millisecond) // sleep-ok: the app plays 600 ms of wall-clock speech before the cut (200 ms sentence heard, 8 s one not)
	a.send(map[string]any{"type": "interrupt"})
	a.send(map[string]any{"type": "text", "text": "What did you just say?"})
	select {
	case msgs := <-asked:
		got := assistantContents(msgs)
		if len(got) != 1 || got[0] != "First sentence is short." {
			t.Fatalf("the model's line after the barge-in: %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no second chat request")
	}
}
