package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// streamLimits bound one read of GET /v1/agents/{id}/runs/{runId}/stream. The run stream replays the run from its start
// and closes after done; while the run is still going it stays open, so the read stops at the first of: done, end of
// stream, total time, idle time (no byte), event count or byte count. The agent-wide /v1/agents/{id}/stream never
// closes on its own and is never used.
type streamLimits struct {
	Total, Idle time.Duration
	Events      int
	Bytes       int64
}

var (
	toolStream = streamLimits{Total: 8 * time.Second, Idle: 2 * time.Second, Events: 4000, Bytes: 2 << 20}
	pageStream = streamLimits{Total: 4 * time.Second, Idle: 1500 * time.Millisecond, Events: 2000, Bytes: 1 << 20}
)

const maxStreamLine = 256 << 10

// streamMessage is one entry of the reconstructed conversation: consecutive assistant deltas joined into one message,
// and one line per tool call (updated in place as the call completes).
type streamMessage struct {
	Kind   string // "assistant", "tool" or "error"
	Text   string
	callID string
}

// streamRead is what one bounded read of a run stream saw.
type streamRead struct {
	Messages []streamMessage
	Status   string // the latest status or result status
	Result   string // result.text, the final assistant reply
	Git      *runGit
	Done     bool   // done or result arrived
	Cut      string // why the read stopped early: "time", "idle", "events", "bytes" or "eof" (closed without done)
	Events   int
}

// streamRun reads the run's SSE stream within lim. An HTTP error before the stream starts is returned as an error;
// once events flow, an interruption only sets Cut, and what was read is kept.
func (c *client) streamRun(ctx context.Context, id, runID string, lim streamLimits) (streamRead, error) {
	var out streamRead
	ctx, cancel := context.WithTimeout(ctx, lim.Total)
	defer cancel()
	var mu sync.Mutex
	idled := false
	// The idle clock starts once the answer's headers arrive; until then only the total budget applies.
	idle := time.AfterFunc(lim.Total+time.Second, func() {
		mu.Lock()
		idled = true
		mu.Unlock()
		cancel()
	})
	defer idle.Stop()
	res, err := c.send(ctx, http.MethodGet, runPath(id, runID, "/stream"), nil, nil, "text/event-stream")
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, errRedirect) {
			return out, errStreamSilent
		}
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return out, c.statusError(res.StatusCode, data)
	}
	idle.Reset(lim.Idle)
	counted := &countingReader{r: res.Body, max: lim.Bytes, touch: func() { idle.Reset(lim.Idle) }}
	r := bufio.NewReaderSize(counted, 32<<10)
	var event string
	var data strings.Builder
	dispatch := func() {
		if event == "" && data.Len() == 0 {
			return
		}
		out.Events++
		out.apply(event, data.String())
		event = ""
		data.Reset()
	}
	for !out.Done {
		if out.Events >= lim.Events {
			out.Cut = "events"
			break
		}
		line, err := readLine(r)
		if err != nil {
			mu.Lock()
			wasIdle := idled
			mu.Unlock()
			switch {
			case counted.over:
				out.Cut = "bytes"
			case wasIdle:
				out.Cut = "idle"
			case ctx.Err() != nil:
				out.Cut = "time"
			default:
				dispatch()
				if !out.Done {
					out.Cut = "eof"
				}
			}
			break
		}
		switch {
		case line == "":
			dispatch()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return out, nil
}

var errStreamSilent = errors.New("the run stream did not answer in time")

// readLine reads one line without its end; a line longer than maxStreamLine is cut and the rest skipped.
func readLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		if b.Len() < maxStreamLine {
			b.Write(chunk[:min(len(chunk), maxStreamLine-b.Len())])
		}
		if !isPrefix {
			return b.String(), nil
		}
	}
}

type countingReader struct {
	r     io.Reader
	n     int64
	max   int64
	over  bool
	touch func()
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n >= c.max {
		c.over = true
		return 0, io.EOF
	}
	if int64(len(p)) > c.max-c.n {
		p = p[:c.max-c.n]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if n > 0 {
		c.touch()
	}
	return n, err
}

// apply folds one event into the read. Unknown events, heartbeat, thinking and interaction_update are skipped.
func (s *streamRead) apply(event, data string) {
	switch event {
	case "status":
		var v struct{ Status string }
		if json.Unmarshal([]byte(data), &v) == nil && v.Status != "" {
			s.Status = v.Status
		}
	case "assistant":
		var v struct{ Text string }
		if json.Unmarshal([]byte(data), &v) != nil || v.Text == "" {
			return
		}
		if n := len(s.Messages); n > 0 && s.Messages[n-1].Kind == "assistant" {
			if len(s.Messages[n-1].Text) < 64<<10 {
				s.Messages[n-1].Text += v.Text
			}
			return
		}
		s.Messages = append(s.Messages, streamMessage{Kind: "assistant", Text: v.Text})
	case "tool_call":
		var v struct {
			CallID string `json:"callId"`
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(data), &v) != nil || v.Name == "" {
			return
		}
		text := clipText(oneLine(v.Name), 80) + " (" + clipText(oneLine(v.Status), 20) + ")"
		for i := len(s.Messages) - 1; i >= 0 && v.CallID != ""; i-- {
			if s.Messages[i].Kind == "tool" && s.Messages[i].callID == v.CallID {
				s.Messages[i].Text = text
				return
			}
		}
		s.Messages = append(s.Messages, streamMessage{Kind: "tool", Text: text, callID: v.CallID})
	case "result":
		var v struct {
			Status string  `json:"status"`
			Text   string  `json:"text"`
			Git    *runGit `json:"git"`
		}
		if json.Unmarshal([]byte(data), &v) == nil {
			if v.Status != "" {
				s.Status = v.Status
			}
			s.Result, s.Git = v.Text, v.Git
		}
		s.Done = true
	case "error":
		var v struct{ Code, Message string }
		if json.Unmarshal([]byte(data), &v) == nil {
			s.Messages = append(s.Messages, streamMessage{Kind: "error", Text: clipText(oneLine(strings.TrimSpace(v.Code+": "+v.Message)), 500)})
		}
	case "done":
		s.Done = true
	}
	if len(s.Messages) > 2000 {
		s.Messages = s.Messages[len(s.Messages)-1000:]
	}
}
