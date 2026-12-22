package signals_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic multi-session benchmark corpus for signals.Run:
//   - 200 synthetic sessions served via local httptest.Server HTTP pagination:
//   - 150 ordinary folded sessions (placed first so g.Sessions accumulates early)
//   - 25 hit+fold sessions (6 error folds each -> 150 dig segments)
//   - 20 medium multi-page tool sessions (6 pages x 500 raw work items)
//   - 5 heavy multi-page tool sessions (25 pages x 500 raw work items,
//     placed late so raw unfolded buffering overlaps retained g.Sessions)
//   - 20 synthetic ask_user cards and 100 synthetic memory summaries.
//
// Uses only exported package APIs (package signals_test) so this file copies
// verbatim onto baseline commits for before/after comparison.
const (
	benchPlainSessions     = 150
	benchHitSessions       = 25
	benchToolSessions      = 20
	benchHeavyToolSessions = 5
	benchToolPages         = 6
	benchHeavyToolPages    = 25
	benchPageSize          = 500
	benchTotalSessions     = benchPlainSessions + benchHitSessions + benchToolSessions + benchHeavyToolSessions // 200
	benchCardCount         = 20
	benchMemoryCount       = 100
)

type benchSignalsStagePeak struct {
	vmRSS     uint64
	heapInuse uint64
}

func (p *benchSignalsStagePeak) record(rss, heap uint64) {
	if rss > p.vmRSS {
		p.vmRSS = rss
	}
	if heap > p.heapInuse {
		p.heapInuse = heap
	}
}

func benchSignalsReadProcBytes() (vmHWM, vmRSS uint64) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		var kb uint64
		if _, err := fmt.Sscanf(line, "VmHWM:\t%d kB", &kb); err == nil {
			vmHWM = kb * 1024
		}
		if _, err := fmt.Sscanf(line, "VmRSS:\t%d kB", &kb); err == nil {
			vmRSS = kb * 1024
		}
	}
	return vmHWM, vmRSS
}

func benchSignalsMiB(n uint64) float64 {
	return float64(n) / (1024 * 1024)
}

func writeParityArtifacts(tb testing.TB, outDir, runDir string, reqs []model.Request, res *signals.Result, st *store.State, observed []*entry.Entry) {
	tb.Helper()
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		tb.Fatal(err)
	}
	signalsJSON, err := os.ReadFile(filepath.Join(runDir, "signals.json"))
	if err != nil {
		tb.Fatalf("read signals.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "signals.json"), signalsJSON, 0o600); err != nil {
		tb.Fatal(err)
	}
	writeJSON := func(name string, v any) {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			tb.Fatalf("marshal %s: %v", name, err)
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(filepath.Join(outDir, name), raw, 0o600); err != nil {
			tb.Fatalf("write %s: %v", name, err)
		}
	}
	writeJSON("model_requests.json", reqs)
	writeJSON("result.json", res)
	writeJSON("state_digs.json", st.Digs)
	writeJSON("state_corrections.json", st.Corrections)
	writeJSON("state_sources.json", st.Sources)
	writeJSON("observed_entries.json", observed)
}

func writeHeapProfileFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	runtime.GC()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	werr := pprof.WriteHeapProfile(f)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

type benchSignalsModel struct {
	onFirstCall  func()
	onLastMine   func()
	firstOnce    sync.Once
	lastMineOnce sync.Once
	recordReqs   bool
	reqMu        sync.Mutex
	reqs         []model.Request
	correctCall  atomic.Int64
	digCall      atomic.Int64
	digPlanned   atomic.Int64
	mineCall     atomic.Int64
}

func (m *benchSignalsModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	if m.onFirstCall != nil {
		m.firstOnce.Do(m.onFirstCall)
	}
	if m.recordReqs {
		m.reqMu.Lock()
		m.reqs = append(m.reqs, req)
		m.reqMu.Unlock()
	}
	switch req.Step {
	case "signals_correct":
		m.correctCall.Add(1)
		var in struct {
			Messages []struct {
				I    int    `json:"i"`
				Text string `json:"text"`
			} `json:"messages"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		type verdict struct {
			I          int    `json:"i"`
			Correction bool   `json:"correction"`
			IssueKey   string `json:"issue_key"`
			IssueText  string `json:"issue_text"`
		}
		out := struct {
			Verdicts []verdict `json:"verdicts"`
		}{Verdicts: []verdict{}}
		for _, msg := range in.Messages {
			if strings.Contains(msg.Text, "never clamp the lathe guard") {
				out.Verdicts = append(out.Verdicts, verdict{
					I:          msg.I,
					Correction: true,
					IssueKey:   "lathe-guard-check",
					IssueText:  "Check lathe guard alignment before clamping",
				})
			}
		}
		raw, _ := json.Marshal(out)
		return model.Response{Text: string(raw), InTokens: 200, OutTokens: 20}, nil
	case "signals_dig":
		m.digCall.Add(1)
		var in struct {
			Hits []struct {
				H int `json:"h"`
			} `json:"hits"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		m.digPlanned.Add(int64(len(in.Hits)))
		type dec struct {
			H       int    `json:"h"`
			Dig     bool   `json:"dig"`
			Reason  string `json:"reason"`
			From    int    `json:"from_seq"`
			Through int    `json:"through_seq"`
		}
		out := struct {
			Decisions []dec `json:"decisions"`
		}{Decisions: make([]dec, 0, len(in.Hits))}
		for _, h := range in.Hits {
			out.Decisions = append(out.Decisions, dec{H: h.H, Dig: true, Reason: "bench synthetic dig"})
		}
		raw, _ := json.Marshal(out)
		return model.Response{Text: string(raw), InTokens: 200, OutTokens: 40}, nil
	case "signals_mine":
		n := m.mineCall.Add(1)
		if m.onLastMine != nil && m.digPlanned.Load() > 0 && n == m.digPlanned.Load() {
			m.lastMineOnce.Do(m.onLastMine)
		}
		var in struct {
			Title string `json:"session_title"`
			Calls []struct {
				ResultSeq int `json:"result_seq"`
			} `json:"calls"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		if in.Title >= "Carpentry Hit Bench 001" && in.Title <= "Carpentry Hit Bench 005" && len(in.Calls) > 0 && in.Calls[0].ResultSeq > 0 {
			out := map[string]any{
				"entries": []map[string]any{{
					"facet":   "tools",
					"kind":    "pitfall",
					"object":  "bench-clamp",
					"text":    "Recalibrate greenhouse bench clamp before testing",
					"pitfall": "bench clamp drift",
					"seq":     in.Calls[0].ResultSeq,
					"quote":   "greenhouse-bench-segment-output--",
				}},
			}
			raw, _ := json.Marshal(out)
			return model.Response{Text: string(raw), InTokens: 200, OutTokens: 40}, nil
		}
		return model.Response{Text: `{"entries":[]}`, InTokens: 200, OutTokens: 10}, nil
	default:
		return model.Response{Text: `{}`, InTokens: 20, OutTokens: 10}, nil
	}
}

type benchSignalsServer struct {
	*httptest.Server
	rawMu    sync.Mutex
	rawTotal int64
	rawSess  map[string]int64
}

func (s *benchSignalsServer) resetRawStats() {
	s.rawMu.Lock()
	s.rawTotal = 0
	s.rawSess = map[string]int64{}
	s.rawMu.Unlock()
}

func (s *benchSignalsServer) addRawBytes(id string, n int) {
	s.rawMu.Lock()
	s.rawTotal += int64(n)
	s.rawSess[id] += int64(n)
	s.rawMu.Unlock()
}

func (s *benchSignalsServer) rawStats() (totalBytes, maxSessionBytes int64) {
	s.rawMu.Lock()
	defer s.rawMu.Unlock()
	totalBytes = s.rawTotal
	for _, n := range s.rawSess {
		if n > maxSessionBytes {
			maxSessionBytes = n
		}
	}
	return totalBytes, maxSessionBytes
}

type benchPackEntry struct {
	off    int64
	length int64
}

func newBenchSignalsServer(tb testing.TB, dayStart time.Time) *benchSignalsServer {
	tb.Helper()
	// Pre-serialize every synthetic HTTP response once into a temporary pack file
	// before BenchmarkSignalsRunMemory calls runtime.GC() and b.ResetTimer(), so
	// the local test server replays bytes via io.NewSectionReader without
	// allocating per-request json.Marshal buffers or inflating process live heap.
	toolPad := strings.Repeat("orchard-bench-tool-payload-data-", 64)
	heavyPad := strings.Repeat("orchard-heavy-tool-stream-payload-", 92)
	plainPad := strings.Repeat("bakery-bench-folded-summary-line-", 150)
	hitPad := strings.Repeat("carpentry-bench-session-notes-log-", 120)
	segPad := strings.Repeat("greenhouse-bench-segment-output--", 50)

	packPath := filepath.Join(tb.TempDir(), "bench-corpus.bin")
	wf, err := os.Create(packPath)
	if err != nil {
		tb.Fatalf("create bench corpus pack: %v", err)
	}
	entries := make(map[string]benchPackEntry, 450)
	var writeOff int64
	addRaw := func(key string, raw []byte) {
		n, werr := wf.Write(raw)
		if werr != nil {
			_ = wf.Close()
			tb.Fatalf("write bench corpus entry %s: %v", key, werr)
		}
		entries[key] = benchPackEntry{off: writeOff, length: int64(n)}
		writeOff += int64(n)
	}
	addJSON := func(key string, body any) {
		raw, merr := json.Marshal(body)
		if merr != nil {
			_ = wf.Close()
			tb.Fatalf("marshal bench corpus entry %s: %v", key, merr)
		}
		addRaw(key, raw)
	}

	// Session order: plain -> hit -> medium tool -> heavy tool, so heavy
	// multi-page unfolded tool sessions run after g.Sessions is populated.
	sessionsList := make([]map[string]any, 0, benchTotalSessions)
	addSess := func(id, title string, idx int) {
		st := dayStart.Add(time.Duration(idx) * time.Minute)
		sessionsList = append(sessionsList, map[string]any{
			"machine_id": "bench-host",
			"session_id": id,
			"title":      title,
			"agent":      "synth",
			"started_at": st.Format(time.RFC3339),
			"updated_at": st.Add(5 * time.Minute).Format(time.RFC3339),
			"status":     "done",
		})
	}
	idx := 0
	for i := 1; i <= benchPlainSessions; i++ {
		idx++
		addSess(fmt.Sprintf("s-plain-%03d", i), fmt.Sprintf("Bakery Fold Bench %03d", i), idx)
	}
	for i := 1; i <= benchHitSessions; i++ {
		idx++
		addSess(fmt.Sprintf("s-hit-%03d", i), fmt.Sprintf("Carpentry Hit Bench %03d", i), idx)
	}
	for i := 1; i <= benchToolSessions; i++ {
		idx++
		addSess(fmt.Sprintf("s-tool-%03d", i), fmt.Sprintf("Orchard Tool Bench %03d", i), idx)
	}
	for i := 1; i <= benchHeavyToolSessions; i++ {
		idx++
		addSess(fmt.Sprintf("s-heavy-%03d", i), fmt.Sprintf("Orchard Heavy Tool Bench %03d", i), idx)
	}

	for offset := 0; offset < len(sessionsList); offset += 200 {
		end := min(offset+200, len(sessionsList))
		hasMore := end < len(sessionsList)
		nextCursor := ""
		if hasMore {
			nextCursor = strconv.Itoa(end)
		}
		addJSON(fmt.Sprintf("sessions:%d", offset), map[string]any{
			"sessions":    sessionsList[offset:end],
			"has_more":    hasMore,
			"next_cursor": nextCursor,
		})
	}

	cardsList := make([]map[string]any, 0, benchCardCount)
	for i := 1; i <= benchCardCount; i++ {
		at := dayStart.Add(time.Duration(10+i) * time.Minute).Format(time.RFC3339)
		cardsList = append(cardsList, map[string]any{
			"interaction": map[string]any{
				"id":         fmt.Sprintf("card-%02d", i),
				"machine_id": "bench-host",
				"session_id": fmt.Sprintf("s-plain-%03d", i),
				"kind":       "ask_user",
				"created_at": at,
				"questions": []map[string]any{{
					"question": fmt.Sprintf("Bench question %02d about orchard shed crates?", i),
				}},
			},
			"status": "resolved",
			"resolution": map[string]any{
				"answered_by": "user",
				"answers":     map[string]string{fmt.Sprintf("Bench question %02d about orchard shed crates?", i): "Keep wooden crates dry"},
			},
		})
	}
	addJSON("interactions:first", map[string]any{"interactions": cardsList})
	addJSON("interactions:empty", map[string]any{"interactions": []any{}})
	addJSON("todos", map[string]any{"todos": []any{}})
	addJSON("items:empty", map[string]any{"items": []any{}, "more_after": false})

	// Shared medium tool session pages (identical across all s-tool-* sessions).
	toolTotal := benchToolPages * benchPageSize
	for after := 0; after < toolTotal; after += benchPageSize {
		startSeq := after + 1
		endSeq := min(after+benchPageSize, toolTotal)
		items := make([]map[string]any, 0, endSeq-startSeq+1)
		for seq := startSeq; seq <= endSeq; seq++ {
			ts := dayStart.Add(time.Duration(seq) * time.Millisecond).Format(time.RFC3339Nano)
			switch {
			case seq == 1:
				items = append(items, map[string]any{
					"id": "u1", "seq": seq, "ts": ts, "role": "user", "kind": "text",
					"text": "Review orchard drip line notes.",
				})
			case seq == toolTotal:
				items = append(items, map[string]any{
					"id": "a-end", "seq": seq, "ts": ts, "role": "assistant", "kind": "text",
					"text": "Drip line notes reviewed.",
				})
			case seq%2 == 0:
				items = append(items, map[string]any{
					"id": fmt.Sprintf("tu-%d", seq), "seq": seq, "ts": ts,
					"role": "assistant", "kind": "tool_use", "tool_name": "Bash",
					"tool_use_id": fmt.Sprintf("c-%d", seq),
					"tool_input":  map[string]any{"cmd": "inspect-line", "pad": toolPad},
				})
			default:
				items = append(items, map[string]any{
					"id": fmt.Sprintf("tr-%d", seq), "seq": seq, "ts": ts,
					"role": "user", "kind": "tool_result",
					"tool_use_id": fmt.Sprintf("c-%d", seq-1), "text": toolPad,
				})
			}
		}
		addJSON(fmt.Sprintf("tool:%d", after), map[string]any{"items": items, "more_after": endSeq < toolTotal})
	}

	// Shared heavy tool session pages (identical across all s-heavy-* sessions).
	heavyTotal := benchHeavyToolPages * benchPageSize
	for after := 0; after < heavyTotal; after += benchPageSize {
		startSeq := after + 1
		endSeq := min(after+benchPageSize, heavyTotal)
		items := make([]map[string]any, 0, endSeq-startSeq+1)
		for seq := startSeq; seq <= endSeq; seq++ {
			ts := dayStart.Add(time.Duration(seq) * time.Millisecond).Format(time.RFC3339Nano)
			switch {
			case seq == 1:
				items = append(items, map[string]any{
					"id": "hu1", "seq": seq, "ts": ts, "role": "user", "kind": "text",
					"text": "Review heavy orchard harvest pipeline.",
				})
			case seq == 2:
				items = append(items, map[string]any{
					"id": "hth2", "seq": seq, "ts": ts, "role": "assistant", "kind": "thinking",
					"text": "Planning heavy harvest check: " + heavyPad,
				})
			case seq == 3:
				items = append(items, map[string]any{
					"id": "he3", "seq": seq, "ts": ts, "role": "assistant", "kind": "tool_use",
					"tool_name": "Edit", "tool_use_id": "hc-3",
					"tool_input": map[string]any{"file_path": "/orchard/heavy.go", "pad": heavyPad},
				})
			case seq == 4:
				items = append(items, map[string]any{
					"id": "he4", "seq": seq, "ts": ts, "role": "assistant", "kind": "tool_use",
					"tool_name": "Edit", "tool_use_id": "hc-4",
					"text": `{"file_path":"/orchard/heavy-fallback.go"}`,
				})
			case seq == heavyTotal:
				items = append(items, map[string]any{
					"id": "ha-end", "seq": seq, "ts": ts, "role": "assistant", "kind": "text",
					"text": "Heavy harvest pipeline reviewed.",
				})
			case seq%2 == 1:
				items = append(items, map[string]any{
					"id": fmt.Sprintf("htu-%d", seq), "seq": seq, "ts": ts,
					"role": "assistant", "kind": "tool_use", "tool_name": "Bash",
					"tool_use_id": fmt.Sprintf("hc-%d", seq),
					"tool_input":  map[string]any{"cmd": "inspect-heavy", "pad": heavyPad},
				})
			default:
				items = append(items, map[string]any{
					"id": fmt.Sprintf("htr-%d", seq), "seq": seq, "ts": ts,
					"role": "user", "kind": "tool_result",
					"tool_use_id": fmt.Sprintf("hc-%d", seq-1), "text": heavyPad,
				})
			}
		}
		addJSON(fmt.Sprintf("heavy:%d", after), map[string]any{"items": items, "more_after": endSeq < heavyTotal})
	}

	// Ordinary folded sessions (s-plain-001..150).
	for i := 1; i <= benchPlainSessions; i++ {
		id := fmt.Sprintf("s-plain-%03d", i)
		corrSess := id >= "s-plain-001" && id <= "s-plain-005"
		items := make([]map[string]any, 0, 20)
		for seq := 1; seq <= 20; seq++ {
			ts := dayStart.Add(time.Duration(seq) * time.Second).Format(time.RFC3339)
			role := "assistant"
			txt := plainPad
			if seq%2 == 1 {
				role = "user"
				if corrSess && seq == 3 {
					txt = "No, that's wrong, never clamp the lathe guard without checking alignment. " + plainPad
				}
			}
			items = append(items, map[string]any{
				"id": fmt.Sprintf("%s-%d", id, seq), "seq": seq, "ts": ts,
				"role": role, "kind": "text", "text": txt,
			})
		}
		addJSON("plain:"+id, map[string]any{"items": items, "more_after": false})
	}

	// Hit+fold sessions (s-hit-001..025) and their 6 unfolded dig segments each.
	buildSeg := func(id string, from, through int) map[string]any {
		count := min(through-from+1, 30)
		items := make([]map[string]any, 0, count)
		for k := 0; k < count; k++ {
			seq := from + k
			ts := dayStart.Add(time.Duration(seq) * time.Second).Format(time.RFC3339)
			if k%2 == 0 {
				items = append(items, map[string]any{
					"id": fmt.Sprintf("%s-tu-%d", id, seq), "seq": seq, "ts": ts,
					"role": "assistant", "kind": "tool_use", "tool_name": "Bash",
					"tool_use_id": fmt.Sprintf("c-%d", seq),
					"tool_input":  map[string]any{"cmd": "check-greenhouse", "pad": segPad},
				})
			} else {
				items = append(items, map[string]any{
					"id": fmt.Sprintf("%s-tr-%d", id, seq), "seq": seq, "ts": ts,
					"role": "user", "kind": "tool_result",
					"tool_use_id": fmt.Sprintf("c-%d", seq-1), "text": segPad, "is_error": k == 1,
				})
			}
		}
		return map[string]any{"items": items, "more": false}
	}
	for i := 1; i <= benchHitSessions; i++ {
		id := fmt.Sprintf("s-hit-%03d", i)
		items := make([]map[string]any, 0, 18)
		for f := 0; f < 6; f++ {
			base := f*50 + 1
			ts0 := dayStart.Add(time.Duration(base) * time.Second).Format(time.RFC3339)
			ts1 := dayStart.Add(time.Duration(base+5) * time.Second).Format(time.RFC3339)
			ts2 := dayStart.Add(time.Duration(base+45) * time.Second).Format(time.RFC3339)
			userText := "Please check carpentry bench clamp again. " + hitPad
			if f > 0 {
				userText = "Continuing bench calibration step. " + hitPad
			}
			items = append(items,
				map[string]any{
					"id": fmt.Sprintf("%s-u-%d", id, base), "seq": base, "ts": ts0,
					"role": "user", "kind": "text", "text": userText,
				},
				map[string]any{
					"id": fmt.Sprintf("%s-f-%d", id, base+5), "seq": base + 5, "ts": ts1,
					"role": "assistant", "kind": "fold",
					"fold": map[string]any{
						"items": 30, "tools": 3, "through_seq": base + 40,
						"errors": 1, "tool_names": []string{"Bash", "Edit"},
						"changes": []map[string]any{{"path": "/carpentry/bench.go"}},
					},
				},
				map[string]any{
					"id": fmt.Sprintf("%s-a-%d", id, base+45), "seq": base + 45, "ts": ts2,
					"role": "assistant", "kind": "text", "text": "Bench clamp recalibrated. " + hitPad,
				},
			)
			addJSON(fmt.Sprintf("seg:%s:%d:%d", id, base+5, base+40), buildSeg(id, base+5, base+40))
		}
		addJSON("hit:"+id, map[string]any{"items": items, "more_after": false})
	}

	if err := wf.Close(); err != nil {
		tb.Fatalf("close bench corpus pack: %v", err)
	}
	rf, err := os.Open(packPath)
	if err != nil {
		tb.Fatalf("open bench corpus pack: %v", err)
	}
	tb.Cleanup(func() { _ = rf.Close() })

	copyPool := sync.Pool{
		New: func() any {
			b := make([]byte, 32<<10)
			return &b
		},
	}

	bs := &benchSignalsServer{rawSess: map[string]int64{}}
	replayEntry := func(w http.ResponseWriter, key string) (int64, bool) {
		e, ok := entries[key]
		if !ok {
			return 0, false
		}
		bp := copyPool.Get().(*[]byte)
		_, _ = io.CopyBuffer(w, io.NewSectionReader(rf, e.off, e.length), *bp)
		copyPool.Put(bp)
		return e.length, true
	}
	replayGatherPage := func(w http.ResponseWriter, id, key string) {
		n, ok := replayEntry(w, key)
		if !ok {
			n, _ = replayEntry(w, "items:empty")
		}
		bs.addRawBytes(id, int(n))
	}

	bs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/sessions":
			offset := 0
			if c := r.URL.Query().Get("cursor"); c != "" {
				offset, _ = strconv.Atoi(c)
			}
			if _, ok := replayEntry(w, fmt.Sprintf("sessions:%d", offset)); !ok {
				_, _ = w.Write([]byte(`{"sessions":[],"has_more":false,"next_cursor":""}`))
			}
			return

		case r.URL.Path == "/api/v1/interactions/history":
			if r.URL.Query().Get("before_id") != "" {
				_, _ = replayEntry(w, "interactions:empty")
				return
			}
			_, _ = replayEntry(w, "interactions:first")
			return

		case r.URL.Path == "/api/v1/todos":
			_, _ = replayEntry(w, "todos")
			return

		case strings.HasPrefix(r.URL.Path, "/api/v1/sessions/bench-host/") && strings.HasSuffix(r.URL.Path, "/items"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/bench-host/"), "/items")
			q := r.URL.Query()
			if throughStr := q.Get("through_seq"); throughStr != "" {
				from, _ := strconv.Atoi(q.Get("from_seq"))
				through, _ := strconv.Atoi(throughStr)
				if _, ok := replayEntry(w, fmt.Sprintf("seg:%s:%d:%d", id, from, through)); !ok {
					_ = json.NewEncoder(w).Encode(buildSeg(id, from, through))
				}
				return
			}

			after, _ := strconv.Atoi(q.Get("after_seq"))
			switch {
			case strings.HasPrefix(id, "s-tool-"):
				replayGatherPage(w, id, fmt.Sprintf("tool:%d", after))
				return

			case strings.HasPrefix(id, "s-heavy-"):
				replayGatherPage(w, id, fmt.Sprintf("heavy:%d", after))
				return

			case strings.HasPrefix(id, "s-plain-"):
				if after > 0 {
					replayGatherPage(w, id, "items:empty")
					return
				}
				replayGatherPage(w, id, "plain:"+id)
				return

			case strings.HasPrefix(id, "s-hit-"):
				if after > 0 {
					replayGatherPage(w, id, "items:empty")
					return
				}
				replayGatherPage(w, id, "hit:"+id)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	tb.Cleanup(bs.Close)
	return bs
}

// BenchmarkSignalsRunMemory runs one synthetic multi-session signals.Run pass
// (200 sessions via real hubapi.HTTP pagination against httptest.Server,
// Workers=4).
// Splits memory sampling at the first Model.Complete call (shared identically
// by baseline and optimized implementations with zero production hooks):
//   - gather_{vmrss,heapinuse}_MiB (signals.gather + HTTP pagination)
//   - post_gather_{vmrss,heapinuse}_MiB (ledger + screen + dig)
//   - total_vmhwm_MiB, total_{vmrss,heapinuse,alloc}_MiB
//   - raw_unfolded_{total,max_session}_MiB (wire JSON bytes before client folding)
//
// Optional env vars (no-ops when unset):
//   - ENKEEP_SIGNALS_PARITY_OUT: writes the 7 canonical JSON artifacts for
//     byte-for-byte baseline-vs-head diffing on the full benchmark corpus.
//   - ENKEEP_SIGNALS_HEAPPROF_DIR: writes gather_end.pprof and
//     post_gather_peak.pprof heap profiles (intended for a dedicated profiling
//     pass rather than timed memory rounds).
//
// Intended for explicit manual invocation with -benchtime=1x; default go test skips benchmarks.
func BenchmarkSignalsRunMemory(b *testing.B) {
	const (
		day     = "2026-08-15"
		workers = 4
	)
	dayStart := time.Date(2026, 8, 15, 8, 0, 0, 0, time.UTC)
	now := time.Date(2026, 8, 16, 4, 0, 0, 0, time.UTC)
	parityOut := os.Getenv("ENKEEP_SIGNALS_PARITY_OUT")
	heapProfDir := os.Getenv("ENKEEP_SIGNALS_HEAPPROF_DIR")

	srv := newBenchSignalsServer(b, dayStart)
	memories := make([]hubapi.MemoryFile, benchMemoryCount)
	for i := range memories {
		memories[i] = hubapi.MemoryFile{
			Name:        fmt.Sprintf("orchard-note-%03d.md", i+1),
			Description: fmt.Sprintf("Synthetic orchard bench memory note %03d", i+1),
			Created:     dayStart.Add(-24 * time.Hour),
		}
	}

	var (
		lastGather     benchSignalsStagePeak
		lastPostGather benchSignalsStagePeak
		lastTotal      benchSignalsStagePeak
		lastTotalHWM   uint64
		lastTotalAlloc uint64
		lastFoldBytes  int
		lastSegBytes   int
		lastDigs       int
		lastRawTotal   int64
		lastRawMaxSess int64
	)

	runtime.GC()
	debug.FreeOSMemory()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		srv.resetRawStats()
		dir := b.TempDir()
		st := &store.State{
			Entries: map[string]*entry.Entry{},
		}
		var observed []*entry.Entry
		h := &hubapi.HTTP{
			Base:   srv.URL,
			Token:  "tok-bench",
			Client: srv.Client(),
			Call: func(_ context.Context, method string, _ any, out any) error {
				if method == "assistant.memory" {
					raw, _ := json.Marshal(map[string]any{"entries": memories})
					return json.Unmarshal(raw, out)
				}
				return &hubapi.WaitingHub{Change: "H2"}
			},
		}

		var (
			mu          sync.Mutex
			phase       int32 // 0 = gather, 1 = post_gather (ledger + screen + dig)
			sawBoundary atomic.Bool
			gatherPeak  benchSignalsStagePeak
			postPeak    benchSignalsStagePeak
			totalPeak   benchSignalsStagePeak
			totalHWM    uint64
			profErr     error
		)
		sample := func(ph int32) {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			hwm, rss := benchSignalsReadProcBytes()
			mu.Lock()
			if hwm > totalHWM {
				totalHWM = hwm
			}
			totalPeak.record(rss, ms.HeapInuse)
			if ph == 0 {
				gatherPeak.record(rss, ms.HeapInuse)
			} else {
				postPeak.record(rss, ms.HeapInuse)
			}
			mu.Unlock()
		}

		wantProf := heapProfDir != "" && i == b.N-1
		recordProfErr := func(err error) {
			if err == nil {
				return
			}
			mu.Lock()
			if profErr == nil {
				profErr = err
			}
			mu.Unlock()
		}

		stubM := &benchSignalsModel{
			recordReqs: parityOut != "" && i == b.N-1,
			onFirstCall: func() {
				sample(0)
				if wantProf {
					recordProfErr(writeHeapProfileFile(filepath.Join(heapProfDir, "gather_end.pprof")))
				}
				sawBoundary.Store(true)
				atomic.StoreInt32(&phase, 1)
				sample(1)
			},
		}
		if wantProf {
			stubM.onLastMine = func() {
				recordProfErr(writeHeapProfileFile(filepath.Join(heapProfDir, "post_gather_peak.pprof")))
			}
		}

		stopSample := make(chan struct{})
		sampleDone := make(chan struct{})
		go func() {
			defer close(sampleDone)
			tk := time.NewTicker(5 * time.Millisecond)
			defer tk.Stop()
			for {
				sample(atomic.LoadInt32(&phase))
				select {
				case <-stopSample:
					return
				case <-tk.C:
				}
			}
		}()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		sample(0)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		res, err := signals.Run(ctx, st, day, signals.Options{
			Hub:   h,
			Model: stubM,
			Lang:  "en",
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Dir:   dir,
			Observe: func(e *entry.Entry, _ string) string {
				observed = append(observed, e)
				return fmt.Sprintf("e-bench-%d", len(observed))
			},
			Run:     "run-bench",
			Workers: workers,
		})
		cancel()
		sample(atomic.LoadInt32(&phase))
		runtime.ReadMemStats(&msAfter)
		close(stopSample)
		<-sampleDone

		if err != nil {
			b.Fatalf("signals.Run: %v", err)
		}
		if profErr != nil {
			b.Fatalf("write heap profile: %v", profErr)
		}
		if !sawBoundary.Load() {
			b.Fatal("did not observe first Model.Complete boundary between gather and post_gather")
		}
		rawTotal, rawMaxSess := srv.rawStats()
		if rawTotal < 250<<20 || rawMaxSess < 30<<20 {
			b.Fatalf("synthetic raw unfolded bytes too small: total=%d max_session=%d", rawTotal, rawMaxSess)
		}
		if res.FoldBytes < 12<<20 {
			b.Fatalf("synthetic FoldBytes = %d (< 12 MiB), corpus scale too small", res.FoldBytes)
		}
		if res.Digs != 150 || res.SegmentBytes < 5<<20 {
			b.Fatalf("synthetic digs=%d SegmentBytes=%d, want 150 digs and >=5 MiB", res.Digs, res.SegmentBytes)
		}
		if res.Corrections != 5 || len(res.NewEntries) != 1 || len(res.Mined) != 30 || len(observed) != 31 {
			b.Fatalf("synthetic summary corrections=%d new_entries=%d mined=%d observed=%d, want 5 / 1 / 30 / 31",
				res.Corrections, len(res.NewEntries), len(res.Mined), len(observed))
		}
		if parityOut != "" && i == b.N-1 {
			stubM.reqMu.Lock()
			reqs := append([]model.Request(nil), stubM.reqs...)
			stubM.reqMu.Unlock()
			// Canonical sort by full serialized model.Request so concurrent
			// Workers=4 requests diff byte-for-byte deterministically across all fields.
			type canonicalReq struct {
				key string
				req model.Request
			}
			canon := make([]canonicalReq, len(reqs))
			for idx, r := range reqs {
				raw, err := json.Marshal(r)
				if err != nil {
					b.Fatalf("marshal model.Request[%d]: %v", idx, err)
				}
				canon[idx] = canonicalReq{key: string(raw), req: r}
			}
			sort.Slice(canon, func(a, c int) bool { return canon[a].key < canon[c].key })
			sortedReqs := make([]model.Request, len(canon))
			for idx, c := range canon {
				sortedReqs[idx] = c.req
			}
			writeParityArtifacts(b, parityOut, dir, sortedReqs, res, st, observed)
		}

		lastGather, lastPostGather, lastTotal = gatherPeak, postPeak, totalPeak
		lastTotalHWM = totalHWM
		lastTotalAlloc = msAfter.TotalAlloc - msBefore.TotalAlloc
		lastFoldBytes, lastSegBytes, lastDigs = res.FoldBytes, res.SegmentBytes, res.Digs
		lastRawTotal, lastRawMaxSess = rawTotal, rawMaxSess
	}

	b.ReportMetric(benchSignalsMiB(lastGather.vmRSS), "gather_vmrss_MiB")
	b.ReportMetric(benchSignalsMiB(lastGather.heapInuse), "gather_heapinuse_MiB")
	b.ReportMetric(benchSignalsMiB(lastPostGather.vmRSS), "post_gather_vmrss_MiB")
	b.ReportMetric(benchSignalsMiB(lastPostGather.heapInuse), "post_gather_heapinuse_MiB")
	b.ReportMetric(benchSignalsMiB(lastTotalHWM), "total_vmhwm_MiB")
	b.ReportMetric(benchSignalsMiB(lastTotal.vmRSS), "total_vmrss_MiB")
	b.ReportMetric(benchSignalsMiB(lastTotal.heapInuse), "total_heapinuse_MiB")
	b.ReportMetric(benchSignalsMiB(lastTotalAlloc), "total_alloc_MiB")
	b.ReportMetric(benchSignalsMiB(uint64(lastFoldBytes)), "fold_bytes_MiB")
	b.ReportMetric(benchSignalsMiB(uint64(lastSegBytes)), "segment_bytes_MiB")
	b.ReportMetric(benchSignalsMiB(uint64(lastRawTotal)), "raw_unfolded_total_MiB")
	b.ReportMetric(benchSignalsMiB(uint64(lastRawMaxSess)), "raw_unfolded_max_session_MiB")
	b.ReportMetric(float64(lastDigs), "digs")
}

// TestSignalsRunArtifactsParityDump runs signals.Run end-to-end through real
// hubapi.HTTP pagination over a deterministic synthetic corpus covering
// cross-page streaming folding (thinking-first run, empty tool_input Text
// fallback, >10 tools, server KindFold separation), correction judging, cards,
// todos, memories, and all four ask() return paths (early empty return, mine
// error, mine parse error, and mined quote verification).
//
// When ENKEEP_SIGNALS_PARITY_OUT is set, writes all canonical JSON artifacts
// (signals.json, model_requests.json, result.json, state_digs.json,
// state_corrections.json, state_sources.json, observed_entries.json) for
// byte-for-byte baseline-vs-head diffing across two worktrees. Uses only
// exported APIs so this file copies verbatim onto baseline commits.
func TestSignalsRunArtifactsParityDump(t *testing.T) {
	const day = "2026-08-15"
	dayStart := time.Date(2026, 8, 15, 8, 0, 0, 0, time.UTC)
	now := time.Date(2026, 8, 16, 4, 0, 0, 0, time.UTC)
	ts := func(sec int) string { return dayStart.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }

	// Session 1: multi-page raw work items (pageSize=3) with thinking-first run,
	// Edit empty tool_input Text fallback, >10 tools, errors, and server KindFold.
	s1Items := []map[string]any{
		{"id": "p1", "seq": 1, "ts": ts(1), "role": "user", "kind": "text", "text": "Inspect orchard drip valves"},
		{"id": "p2-think", "seq": 2, "ts": ts(2), "role": "assistant", "kind": "thinking", "text": "planning valve check"},
		{"id": "p3", "seq": 3, "ts": ts(3), "role": "assistant", "kind": "tool_use", "tool_name": "Read", "tool_use_id": "c1", "tool_input": map[string]any{"path": "/orchard/v.go"}},
		{"id": "p4", "seq": 4, "ts": ts(4), "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c2", "tool_input": map[string]any{"file_path": "/orchard/shed.go"}},
		{"id": "p5", "seq": 5, "ts": ts(5), "role": "user", "kind": "tool_result", "tool_use_id": "c2", "text": "failed", "is_error": true},
		{"id": "p6", "seq": 6, "ts": ts(6), "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c3", "text": `{"file_path":"/orchard/fallback.go"}`},
		{"id": "p7", "seq": 7, "ts": ts(7), "role": "user", "kind": "tool_result", "tool_use_id": "c3", "text": "failed", "outcome": map[string]any{"status": "failed"}},
		{"id": "p8", "seq": 8, "ts": ts(8), "role": "assistant", "kind": "tool_use", "tool_name": "Write", "tool_use_id": "c4", "tool_input": map[string]any{"file_path": "/orchard/shed.go"}},
		{"id": "p9", "seq": 9, "ts": ts(9), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "c5", "tool_input": map[string]any{"cmd": "echo ok"}},
		{"id": "p10", "seq": 10, "ts": ts(10), "role": "assistant", "kind": "tool_use", "tool_name": "Grep", "tool_use_id": "c6", "tool_input": map[string]any{"q": "v"}},
		{"id": "p11", "seq": 11, "ts": ts(11), "role": "assistant", "kind": "tool_use", "tool_name": "Glob", "tool_use_id": "c7", "tool_input": map[string]any{"q": "*"}},
		{"id": "p12", "seq": 12, "ts": ts(12), "role": "assistant", "kind": "tool_use", "tool_name": "ToolA", "tool_use_id": "c8", "tool_input": map[string]any{"k": 1}},
		{"id": "p13", "seq": 13, "ts": ts(13), "role": "assistant", "kind": "tool_use", "tool_name": "ToolB", "tool_use_id": "c9", "tool_input": map[string]any{"k": 2}},
		{"id": "p14", "seq": 14, "ts": ts(14), "role": "assistant", "kind": "tool_use", "tool_name": "ToolC", "tool_use_id": "c10", "tool_input": map[string]any{"k": 3}},
		{"id": "p15", "seq": 15, "ts": ts(15), "role": "assistant", "kind": "tool_use", "tool_name": "ToolD", "tool_use_id": "c11", "tool_input": map[string]any{"k": 4}},
		{"id": "p16", "seq": 16, "ts": ts(16), "role": "assistant", "kind": "tool_use", "tool_name": "ToolE", "tool_use_id": "c12", "tool_input": map[string]any{"k": 5}},
		{"id": "p17", "seq": 17, "ts": ts(17), "role": "assistant", "kind": "text", "text": "Valves inspected."},
		{"id": "p18", "seq": 18, "ts": ts(18), "role": "assistant", "kind": "fold", "fold": map[string]any{"items": 2, "tools": 2, "through_seq": 19, "errors": 1, "tool_names": []string{"Bash", "Edit"}}},
		{"id": "p20", "seq": 20, "ts": ts(20), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "c13", "tool_input": map[string]any{"cmd": "echo tail"}},
		{"id": "p21", "seq": 21, "ts": ts(21), "role": "user", "kind": "tool_result", "tool_use_id": "c13", "text": "tail err", "is_error": true},
	}

	// Session 2: four separated error folds exercising all four ask() return paths.
	s2Items := []map[string]any{
		{"id": "d-f0", "seq": 10, "ts": ts(10), "role": "assistant", "kind": "fold", "fold": map[string]any{"items": 2, "tools": 2, "through_seq": 12, "errors": 1, "tool_names": []string{"Bash"}}},
		{"id": "d-f1", "seq": 100, "ts": ts(100), "role": "assistant", "kind": "fold", "fold": map[string]any{"items": 3, "tools": 2, "through_seq": 103, "errors": 1, "tool_names": []string{"Bash"}}},
		{"id": "d-f2", "seq": 200, "ts": ts(200), "role": "assistant", "kind": "fold", "fold": map[string]any{"items": 3, "tools": 2, "through_seq": 203, "errors": 1, "tool_names": []string{"Bash"}}},
		{"id": "d-u3", "seq": 299, "ts": ts(299), "role": "user", "kind": "text", "text": "Check pottery kiln sensor"},
		{"id": "d-f3", "seq": 300, "ts": ts(300), "role": "assistant", "kind": "fold", "fold": map[string]any{"items": 3, "tools": 2, "through_seq": 303, "errors": 1, "tool_names": []string{"Bash"}}},
	}
	s2Segs := map[int][]map[string]any{
		10: {
			{"id": "seg0-th1", "seq": 10, "ts": ts(10), "role": "assistant", "kind": "thinking", "text": "quiet thought 1"},
			{"id": "seg0-th2", "seq": 11, "ts": ts(11), "role": "assistant", "kind": "thinking", "text": "quiet thought 2"},
		},
		100: {
			{"id": "seg1-tu", "seq": 100, "ts": ts(100), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "sc1", "tool_input": map[string]any{"cmd": "fail-mine"}},
			{"id": "seg1-tr", "seq": 101, "ts": ts(101), "role": "user", "kind": "tool_result", "tool_use_id": "sc1", "text": "timeout err", "is_error": true},
		},
		200: {
			{"id": "seg2-tu", "seq": 200, "ts": ts(200), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "sc2", "tool_input": map[string]any{"cmd": "bad-json"}},
			{"id": "seg2-tr", "seq": 201, "ts": ts(201), "role": "user", "kind": "tool_result", "tool_use_id": "sc2", "text": "parse err", "is_error": true},
		},
		300: {
			{"id": "seg3-tu", "seq": 300, "ts": ts(300), "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "sc3", "tool_input": map[string]any{"cmd": "check-kiln"}},
			{"id": "seg3-tr", "seq": 301, "ts": ts(301), "role": "user", "kind": "tool_result", "tool_use_id": "sc3", "text": "kiln thermocouple drifted", "is_error": true},
			{"id": "seg3-th", "seq": 302, "ts": ts(302), "role": "assistant", "kind": "thinking", "text": "drift confirmed"},
		},
	}

	// Session 3: correction trigger.
	s3Items := []map[string]any{
		{"id": "c-a1", "seq": 1, "ts": ts(1), "role": "assistant", "kind": "text", "text": "Should I open the north shed vent?"},
		{"id": "c-u2", "seq": 2, "ts": ts(2), "role": "user", "kind": "text", "text": "No, that's wrong, never open the north vent before noon."},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sessions": []map[string]any{
					{"machine_id": "bench-host", "session_id": "s-tool-multi", "title": "Orchard Valves", "agent": "synth", "started_at": ts(0), "updated_at": ts(30), "status": "done"},
					{"machine_id": "bench-host", "session_id": "s-dig-paths", "title": "Pottery Kiln", "agent": "synth", "started_at": ts(5), "updated_at": ts(310), "status": "done"},
					{"machine_id": "bench-host", "session_id": "s-corr", "title": "Greenhouse Vents", "agent": "synth", "started_at": ts(10), "updated_at": ts(20), "status": "done"},
				},
				"has_more": false,
			})
		case "/api/v1/interactions/history":
			if r.URL.Query().Get("before_id") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"interactions": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"interactions": []map[string]any{{
					"interaction": map[string]any{
						"id": "card-p1", "machine_id": "bench-host", "session_id": "s-corr", "kind": "ask_user",
						"created_at": ts(15), "questions": []map[string]any{{"question": "Which hose for orchard bed?"}},
					},
					"status":     "resolved",
					"resolution": map[string]any{"answered_by": "user", "answers": map[string]string{"Which hose for orchard bed?": "Use the blue hose"}},
				}},
			})
		case "/api/v1/todos":
			reopened := dayStart.Add(12 * time.Second)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"todos": []map[string]any{{
					"id": "todo-p1", "title": "Inspect orchard trellis", "updated_at": ts(15), "reopened_at": reopened,
				}},
			})
		case "/api/v1/sessions/bench-host/s-tool-multi/items":
			q := r.URL.Query()
			if q.Get("through_seq") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "more": false})
				return
			}
			after, _ := strconv.Atoi(q.Get("after_seq"))
			var rem []map[string]any
			for _, it := range s1Items {
				if it["seq"].(int) > after {
					rem = append(rem, it)
				}
			}
			more := len(rem) > 3
			if more {
				rem = rem[:3]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": rem, "more_after": more})
		case "/api/v1/sessions/bench-host/s-dig-paths/items":
			q := r.URL.Query()
			if q.Get("through_seq") != "" {
				from, _ := strconv.Atoi(q.Get("from_seq"))
				_ = json.NewEncoder(w).Encode(map[string]any{"items": s2Segs[from], "more": false})
				return
			}
			if q.Get("after_seq") != "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "more_after": false})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": s2Items, "more_after": false})
		case "/api/v1/sessions/bench-host/s-corr/items":
			if r.URL.Query().Get("after_seq") != "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "more_after": false})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": s3Items, "more_after": false})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var reqs []model.Request
	parityModel := &parityScriptModel{
		complete: func(req model.Request) (model.Response, error) {
			reqs = append(reqs, req)
			switch req.Step {
			case "signals_correct":
				return model.Response{Text: `{"verdicts":[{"i":0,"correction":true,"issue_key":"north-vent-noon","issue_text":"Never open the north greenhouse vent before noon"}]}`}, nil
			case "signals_dig":
				var in struct {
					Title string `json:"session_title"`
					Hits  []struct {
						H int `json:"h"`
					} `json:"hits"`
				}
				_ = json.Unmarshal([]byte(req.User), &in)
				type dec struct {
					H      int    `json:"h"`
					Dig    bool   `json:"dig"`
					Reason string `json:"reason"`
				}
				out := struct {
					Decisions []dec `json:"decisions"`
				}{}
				for _, h := range in.Hits {
					out.Decisions = append(out.Decisions, dec{H: h.H, Dig: in.Title == "Pottery Kiln", Reason: "parity check"})
				}
				raw, _ := json.Marshal(out)
				return model.Response{Text: string(raw)}, nil
			case "signals_mine":
				switch {
				case strings.Contains(req.User, "fail-mine"):
					return model.Response{}, errors.New("simulated mine failure")
				case strings.Contains(req.User, "bad-json"):
					return model.Response{Text: "{broken-mine-json"}, nil
				case strings.Contains(req.User, "kiln thermocouple drifted"):
					return model.Response{Text: `{"entries":[{"facet":"tools","kind":"pitfall","object":"kiln-sensor","text":"Check pottery kiln thermocouple before firing","pitfall":"thermocouple drift","seq":301,"quote":"kiln thermocouple drifted"}]}`}, nil
				default:
					return model.Response{Text: `{"entries":[]}`}, nil
				}
			default:
				return model.Response{Text: `{}`}, nil
			}
		},
	}

	dir := t.TempDir()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	var observed []*entry.Entry
	h := &hubapi.HTTP{
		Base:   srv.URL,
		Token:  "tok-parity",
		Client: srv.Client(),
		Call: func(_ context.Context, method string, _ any, out any) error {
			if method == "assistant.memory" {
				raw, _ := json.Marshal(map[string]any{"entries": []hubapi.MemoryFile{
					{Name: "orchard.md", Description: "Orchard schedule", Created: dayStart.Add(-24 * time.Hour)},
				}})
				return json.Unmarshal(raw, out)
			}
			return &hubapi.WaitingHub{Change: "H2"}
		},
	}

	res, err := signals.Run(context.Background(), st, day, signals.Options{
		Hub:   h,
		Model: parityModel,
		Lang:  "en",
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Dir:   dir,
		Observe: func(e *entry.Entry, _ string) string {
			observed = append(observed, e)
			return fmt.Sprintf("e-obs-%d", len(observed))
		},
		Run:     "run-parity",
		Workers: 1,
	})
	if err != nil {
		t.Fatalf("signals.Run: %v", err)
	}
	// Verify all four ask() return paths were exercised and Lines totals 2+2+2+4=10.
	src := st.Sources[entry.SrcTools+"/segments"]
	if src == nil || src.Units != 4 || src.Lines != 10 {
		t.Fatalf("st.Sources[tools/segments] = %+v, want Units=4 Lines=10", src)
	}
	if len(observed) != 1 || res.Corrections != 1 || res.Digs != 4 {
		t.Fatalf("unexpected parity summary: observed=%d corrections=%d digs=%d", len(observed), res.Corrections, res.Digs)
	}

	outDir := os.Getenv("ENKEEP_SIGNALS_PARITY_OUT")
	if outDir == "" {
		outDir = t.TempDir()
	}
	writeParityArtifacts(t, outDir, dir, reqs, res, st, observed)
}

type parityScriptModel struct {
	complete func(model.Request) (model.Response, error)
}

func (m *parityScriptModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	return m.complete(req)
}
