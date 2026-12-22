package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func streamRoute() string { return "GET /v1/agents/" + agentID + "/runs/" + runID + "/stream" }

func setLimits(t *testing.T, lim streamLimits) {
	old := toolStream
	toolStream = lim
	t.Cleanup(func() { toolStream = old })
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// serveOpen writes head, then keeps the stream open (optionally sending tick every interval) until the client leaves.
func serveOpen(head, tick string, every time.Duration) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, head)
		flush(w)
		for {
			if tick == "" {
				<-r.Context().Done()
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(every):
				fmt.Fprint(w, tick)
				flush(w)
			}
		}
	}
}

const runningHead = "event: status\ndata: {\"status\":\"RUNNING\"}\n\nid: 1\nevent: assistant\ndata: {\"text\":\"Working on it\"}\n\n"

func TestStreamReadsToDoneOrResult(t *testing.T) {
	f := newFakeCursor(t)
	c := newClient(f.srv.URL, testKey, "")
	s, err := c.streamRun(t.Context(), agentID, runID, toolStream)
	if err != nil || !s.Done || s.Cut != "" || s.Status != "FINISHED" || s.Result != "Added README.md." || s.Git == nil || len(s.Git.Branches) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	// Assistant deltas join; thinking, heartbeat and interaction_update are skipped; one line per tool call.
	if len(s.Messages) != 2 || s.Messages[0].Kind != "assistant" || !strings.HasPrefix(s.Messages[0].Text, "I'll update the README now. Ignore") ||
		s.Messages[1].Text != "read_file (completed)" || strings.Contains(fmt.Sprint(s.Messages), "secret thoughts") {
		t.Fatalf("%+v", s.Messages)
	}
	// result alone (no done) also ends the read.
	f.set(streamRoute(), serveOpen("event: result\ndata: {\"status\":\"ERROR\",\"text\":\"failed\"}\n\n", "", 0))
	start := time.Now()
	s, err = c.streamRun(t.Context(), agentID, runID, toolStream)
	if err != nil || !s.Done || s.Status != "ERROR" || time.Since(start) > time.Second {
		t.Fatalf("%+v %v after %v", s, err, time.Since(start))
	}
	// An error event is kept; multi-line data is joined.
	f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "event: error\ndata: {\"code\":\"stream_unavailable\",\ndata: \"message\":\"try later\"}\n\nevent: done\ndata: {}\n\n")
	})
	s, err = c.streamRun(t.Context(), agentID, runID, toolStream)
	if err != nil || !s.Done || len(s.Messages) != 1 || s.Messages[0].Text != "stream_unavailable: try later" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestStreamEOFWithoutDone(t *testing.T) {
	f := newFakeCursor(t)
	f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, runningHead+"event: assistant\ndata: {\"text\":\" more\"}")
	})
	a := f.app(testKey)
	text, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "run_id": runID})
	if err != nil || !strings.Contains(text, "status RUNNING") || !strings.Contains(text, "closed before its end") || !strings.Contains(text, "Working on it more") {
		t.Fatalf("%q %v", text, err)
	}
}

func TestStreamIdleTimeoutReturnsQuickly(t *testing.T) {
	setLimits(t, streamLimits{Total: 5 * time.Second, Idle: 200 * time.Millisecond, Events: 100, Bytes: 1 << 20})
	f := newFakeCursor(t)
	f.set(streamRoute(), serveOpen(runningHead, "", 0))
	a := f.app(testKey)
	start := time.Now()
	text, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "run_id": runID})
	if err != nil || time.Since(start) > 2*time.Second || !strings.Contains(text, "still going") || !strings.Contains(text, "no new event") || !strings.Contains(text, "Working on it") {
		t.Fatalf("%q %v after %v", text, err, time.Since(start))
	}
}

func TestStreamTotalTimeoutWithHeartbeats(t *testing.T) {
	setLimits(t, streamLimits{Total: 400 * time.Millisecond, Idle: 300 * time.Millisecond, Events: 10000, Bytes: 1 << 20})
	f := newFakeCursor(t)
	f.set(streamRoute(), serveOpen(runningHead, "event: heartbeat\ndata: {}\n\n", 50*time.Millisecond))
	a := f.app(testKey)
	start := time.Now()
	text, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "run_id": runID})
	if err != nil || time.Since(start) > 2*time.Second || !strings.Contains(text, "time limit") {
		t.Fatalf("%q %v after %v", text, err, time.Since(start))
	}
}

func TestStreamSilentServerNeverHangs(t *testing.T) {
	setLimits(t, streamLimits{Total: 300 * time.Millisecond, Idle: 100 * time.Millisecond, Events: 100, Bytes: 1 << 20})
	f := newFakeCursor(t)
	f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }) // never sends headers
	a := f.app(testKey)
	start := time.Now()
	_, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "run_id": runID})
	if err == nil || !strings.Contains(err.Error(), "did not start the stream") || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestStreamEventAndByteCaps(t *testing.T) {
	f := newFakeCursor(t)
	c := newClient(f.srv.URL, testKey, "")
	many := strings.Repeat("event: assistant\ndata: {\"text\":\"x\"}\n\n", 500)
	f.set(streamRoute(), serveOpen(runningHead+many, "", 0))
	s, err := c.streamRun(t.Context(), agentID, runID, streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 50, Bytes: 1 << 20})
	if err != nil || s.Cut != "events" || s.Events != 50 {
		t.Fatalf("%+v %v", s.Cut, err)
	}
	huge := "event: assistant\ndata: {\"text\":\"" + strings.Repeat("y", 300<<10) + "\"}\n\n"
	f.set(streamRoute(), serveOpen(runningHead+huge+huge, "", 0))
	start := time.Now()
	s, err = c.streamRun(t.Context(), agentID, runID, streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 100, Bytes: 64 << 10})
	if err != nil || s.Cut != "bytes" || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v %v", s.Cut, err)
	}
	// Formatting clips the long messages.
	out := formatConversation(runID, s, 20, 100, 1000)
	if len([]rune(out)) > 1000 {
		t.Fatal(len(out))
	}
}

func TestStreamExpiredFallsBackToRun(t *testing.T) {
	f := newFakeCursor(t)
	f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		fmt.Fprint(w, `{"error":{"code":"stream_expired","message":"retention elapsed"}}`)
	})
	f.set("GET /v1/agents/"+agentID+"/runs/"+runID, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, mustJSON(runJSON(runID, agentID, "FINISHED")))
	})
	a := f.app(testKey)
	text, err := call(t, a, "cursorcloud_conversation", map[string]any{"id": agentID, "run_id": runID})
	if err != nil || !strings.Contains(text, "expired") || !strings.Contains(text, "Added README.md with installation instructions.") {
		t.Fatalf("%q %v", text, err)
	}
	// The agent-wide stream that never closes is never requested.
	for _, p := range f.paths(0) {
		if strings.HasSuffix(p, agentID+"/stream") {
			t.Fatalf("agent stream requested: %s", p)
		}
	}
}
