package inboxreconcile

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Observe consumes already decoded live items and the existing settled page.
// A late page may complete the saved sample once. It is a separate event, not
// another save. The late event carries no repeated stage durations.
func (r *Sessions) Observe(machine, session string, items []proto.Item, logf func(string, ...any)) {
	r.mu.Lock()
	t := r.active[[2]string{machine, session}]
	r.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.reported {
		t.mu.Unlock()
		return
	}
	for i := range items {
		t.stream.observe(&items[i], t.turn)
	}
	var line string
	if t.stream.complete && t.saved {
		t.reported = true
		line = "route=" + t.route + " " + t.stream.fields()
	}
	t.mu.Unlock()
	if line != "" {
		logf("inbox_timing event=runtime %s", line)
	}
}

// All wall intervals here use the node clock. TTFT comes only from the
// observed streaming measurement. An item's TS may be its *completion*.
type streamTiming struct {
	spanMS                       int64
	spanObserved, spanMissing    bool
	prompt, firstText, end, prev time.Time
	seq                          int
	ttft                         string
	matched, complete, bad       bool
	gap, seenText                bool
	open                         map[string]bool
	depth                        int
	busySince                    time.Time
	busy, textBusy               time.Duration
}

func (s *streamTiming) observe(it *proto.Item, turn string) {
	if s.complete {
		return
	}
	if it.Role == "user" && it.Kind != proto.KindToolResult && it.ToolUseID == "" {
		*s = streamTiming{}
		if it.Kind == proto.KindText && !it.Queued && strings.HasSuffix(strings.TrimSpace(it.Text), FormatProcessingPrompt(turn, "", nil)) {
			s.matched, s.prompt, s.prev, s.seq = true, it.TS, it.TS, it.Seq
			s.bad = it.TS.IsZero() || it.Seq <= 0
		}
		return
	}
	if !s.matched {
		return
	}
	if it.Seq <= 0 || it.Seq != s.seq+1 || it.Kind == proto.KindFold {
		// A gap can hide the first text or another input. Only the matching
		// endpoint itself has an independent turn precondition.
		s.gap = true
	}
	clockOK := !it.TS.IsZero() && !it.TS.Before(s.prev)
	if s.gap || !clockOK {
		s.bad = true
	}
	s.seq, s.prev = it.Seq, it.TS
	if it.Role == "assistant" {
		// A node may bind TTFT to thinking or a tool before the first text.
		// Once that text arrives without a measurement, later chunks cannot fill it.
		if !s.gap && !s.seenText && s.ttft == "" && it.TTFTMS != nil && *it.TTFTMS >= 0 && *it.TTFTMS <= (24*time.Hour).Milliseconds() {
			s.ttft = strconv.FormatInt(*it.TTFTMS, 10)
		}
		if it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
			// Omitted, invalid or partial samples must not look like a short span.
			if ms := it.StreamTextSpanMS; ms == nil || *ms < 0 || *ms > (24*time.Hour).Milliseconds()-s.spanMS {
				s.spanMissing = true
			} else {
				s.spanObserved = true
				s.spanMS += *ms
			}
		}
		if !s.gap && it.Kind == proto.KindText && !s.seenText && strings.TrimSpace(it.Text) != "" {
			s.seenText = true
			if clockOK && !it.TS.Before(s.prompt) {
				s.firstText = it.TS
			}
		}
		if it.Kind == proto.KindToolUse && suggestionCall(it, turn) {
			s.complete, s.end = true, it.TS
			_, duplicate := s.open[it.ToolUseID]
			s.bad = s.bad || s.depth != 0 || duplicate || it.ToolUseID == "" || len(it.ToolUseID) > 256
			s.open = nil
			return
		}
	}
	if it.Kind != proto.KindToolUse && it.Kind != proto.KindToolResult {
		return
	}
	// Depth transitions measure the union, including nested and parallel calls.
	// Any unpaired, repeated, clipped or reordered observation loses coverage.
	id := it.ToolUseID
	if s.bad || id == "" || len(id) > 256 {
		s.bad = true
		return
	}
	active, seen := s.open[id]
	if it.Kind == proto.KindToolUse {
		if seen || len(s.open) >= 256 || it.Role != "assistant" {
			s.bad = true
			return
		}
		if s.open == nil {
			s.open = make(map[string]bool)
		}
		s.open[id] = true
		if s.depth == 0 {
			s.busySince = it.TS
		}
		s.depth++
	} else {
		if !active {
			s.bad = true
			return
		}
		s.open[id] = false
		s.depth--
		if s.depth == 0 {
			s.busy += it.TS.Sub(s.busySince)
			if !s.firstText.IsZero() {
				// Clip the union at the first text, even if calls were in flight.
				start := s.busySince
				if start.Before(s.firstText) {
					start = s.firstText
				}
				s.textBusy += it.TS.Sub(start)
			}
		}
	}
}

// A call carrying another processing turn cannot terminate this
// generation window. Read only the precondition, never retain the arguments.
func suggestionCall(it *proto.Item, turn string) bool {
	name, args := it.ToolName, it.ToolInput
	if inner, raw, ok := compat.FoldInnerCall(name, args); ok {
		name, args = inner, raw
	}
	switch compat.MCPToolIdentity(name) {
	case "inbox_suggest", "inbox_draft":
		var input struct {
			Turn string `json:"processing_turn"`
		}
		return json.Unmarshal(args, &input) == nil && input.Turn == turn
	}
	return false
}

func (s streamTiming) fields() string {
	ttft, tools, coverage, rest, textTools := "unknown", "unknown", "unknown", "unknown", "unknown"
	if s.ttft != "" {
		ttft = s.ttft
	}
	span := "unknown"
	if s.complete && !s.bad && !s.end.Before(s.prompt) && s.busy >= 0 && s.busy <= s.end.Sub(s.prompt) {
		coverage = "complete"
		if s.spanObserved && !s.spanMissing {
			span = strconv.FormatInt(s.spanMS, 10)
		}
		if !s.firstText.IsZero() {
			textTools = strconv.FormatInt(s.textBusy.Milliseconds(), 10)
		}
		tools = strconv.FormatInt(s.busy.Milliseconds(), 10)
		rest = strconv.FormatInt((s.end.Sub(s.prompt) - s.busy).Milliseconds(), 10)
	} else if s.bad {
		coverage = "partial"
	}
	// Residual wall time includes scheduling, I/O and reasoning. It is never
	// a model-only measurement, even with a gap-free sequence of tool events.
	return fmt.Sprintf("ttft_ms=%s first_text_item_ms=%s generation_wall_ms=%s text_to_suggest_ms=%s tool_coverage=%s tool_union_ms=%s wall_outside_tools_ms=%s text_tool_union_ms=%s stream_text_span_ms=%s",
		ttft, elapsed(s.prompt, s.firstText), elapsed(s.prompt, s.end), elapsed(s.firstText, s.end), coverage, tools, rest, textTools, span)
}
