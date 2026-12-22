package signals

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// itemsOnlyHub forwards hubapi.Hub, hubapi.HistoryHub, and hubapi.LedgerReader
// while hiding hubapi.ItemsPagedHub so tests can compare production *hubapi.HTTP
// against a non-ItemsPagedHub hub on the exact same wire responses.
type itemsOnlyHub struct {
	inner *hubapi.HTTP
}

func (h *itemsOnlyHub) Sessions(ctx context.Context, since time.Time) ([]hubapi.Session, error) {
	return h.inner.Sessions(ctx, since)
}

func (h *itemsOnlyHub) Items(ctx context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	return h.inner.Items(ctx, machine, session, q)
}

func (h *itemsOnlyHub) Interactions(ctx context.Context, q hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	return h.inner.Interactions(ctx, q)
}

func (h *itemsOnlyHub) Todos(ctx context.Context, since time.Time) ([]hubapi.Todo, error) {
	return h.inner.Todos(ctx, since)
}

func (h *itemsOnlyHub) TodoDecisions(ctx context.Context, id string) ([]hubapi.Decision, error) {
	return h.inner.TodoDecisions(ctx, id)
}

func (h *itemsOnlyHub) AboutMe(ctx context.Context) (string, error) {
	return h.inner.AboutMe(ctx)
}

func (h *itemsOnlyHub) Memories(ctx context.Context, content bool) ([]hubapi.MemoryFile, error) {
	return h.inner.Memories(ctx, content)
}

func (h *itemsOnlyHub) Adoptions(ctx context.Context) ([]hubapi.Adoption, error) {
	return h.inner.Adoptions(ctx)
}

func (h *itemsOnlyHub) Notify(ctx context.Context, title, body string) error {
	return h.inner.Notify(ctx, title, body)
}

func (h *itemsOnlyHub) History(ctx context.Context, since, until time.Time) (hubapi.History, error) {
	return h.inner.History(ctx, since, until)
}

func (h *itemsOnlyHub) Ledger(ctx context.Context, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	return h.inner.Ledger(ctx, q)
}

type diagTestModel struct{}

func (diagTestModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	switch req.Step {
	case "signals_correct":
		return model.Response{Text: `{"verdicts":[]}`}, nil
	case "signals_dig":
		return model.Response{Text: `{"decisions":[{"h":0,"dig":true,"reason":"synthetic dig"}]}`}, nil
	case "signals_mine":
		return model.Response{Text: `{"entries":[]}`}, nil
	default:
		return model.Response{Text: `{}`}, nil
	}
}

var diagTokenRe = regexp.MustCompile(`^[a-z_]+=[0-9]+$`)

func parseDiagLine(t *testing.T, lines []string, prefix string) map[string]int {
	t.Helper()
	var matched []string
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			matched = append(matched, rest)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("expected exactly 1 log line with prefix %q, got %d (all lines: %q)", prefix, len(matched), lines)
	}
	fields := strings.Fields(matched[0])
	if len(fields) == 0 {
		t.Fatalf("empty diagnostic fields for prefix %q", prefix)
	}
	out := make(map[string]int, len(fields))
	for _, f := range fields {
		if !diagTokenRe.MatchString(f) {
			t.Fatalf("diagnostic token %q in %q must be key=<non-negative-integer>", f, prefix+matched[0])
		}
		k, vStr, _ := strings.Cut(f, "=")
		v, err := strconv.Atoi(vStr)
		if err != nil {
			t.Fatalf("parse integer %q: %v", f, err)
		}
		out[k] = v
	}
	return out
}

func TestSignalsRunDiagLogsProductionWiringAndOutputParity(t *testing.T) {
	const day = "2026-08-15"
	dayStart := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC)
	now := time.Date(2026, 8, 16, 4, 0, 0, 0, time.UTC)

	mustJSON := func(v any) []byte {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	userMsg1 := "Please remember to shut the bakery oven damper."
	agentMsg1 := "Noted, damper closed."
	userMsg2 := "Also log the gauge pressure."
	userMsg3 := "Check orchard drip valve"

	noFoldPage := mustJSON(map[string]any{
		"items": []map[string]any{
			{"id": "nf-1", "seq": 1, "ts": "2026-08-15T09:01:00Z", "role": "user", "kind": "text", "text": userMsg1},
			{"id": "nf-2", "seq": 2, "ts": "2026-08-15T09:01:10Z", "role": "assistant", "kind": "text", "text": agentMsg1},
			{"id": "nf-3", "seq": 3, "ts": "2026-08-15T09:01:20Z", "role": "user", "kind": "text", "text": userMsg2},
		},
		"more_after": false,
	})
	foldPage1 := mustJSON(map[string]any{
		"items": []map[string]any{
			{"id": "fm-1", "seq": 1, "ts": "2026-08-15T09:02:00Z", "role": "user", "kind": "text", "text": userMsg3},
			{"id": "fm-2", "seq": 2, "ts": "2026-08-15T09:02:05Z", "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c1", "tool_input": map[string]any{"file_path": "/orchard/valve.go"}},
			{"id": "fm-3", "seq": 3, "ts": "2026-08-15T09:02:10Z", "role": "user", "kind": "tool_result", "tool_use_id": "c1", "text": "valve stuck", "is_error": true},
		},
		"more_after": true,
	})
	foldPage2 := mustJSON(map[string]any{
		"items": []map[string]any{
			{"id": "fm-4", "seq": 4, "ts": "2026-08-15T09:02:15Z", "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "c2", "tool_input": map[string]any{"cmd": "retest-valve", "pad": strings.Repeat("p", 512)}},
			{"id": "fm-5", "seq": 5, "ts": "2026-08-15T09:02:20Z", "role": "user", "kind": "tool_result", "tool_use_id": "c2", "text": "ok"},
			{"id": "fm-6", "seq": 6, "ts": "2026-08-15T09:02:25Z", "role": "assistant", "kind": "text", "text": "Valve checked."},
		},
		"more_after": false,
	})
	digSegPage := mustJSON(map[string]any{
		"items": []map[string]any{
			{"id": "fm-2", "seq": 2, "ts": "2026-08-15T09:02:05Z", "role": "assistant", "kind": "tool_use", "tool_name": "Edit", "tool_use_id": "c1", "tool_input": map[string]any{"file_path": "/orchard/valve.go"}},
			{"id": "fm-3", "seq": 3, "ts": "2026-08-15T09:02:10Z", "role": "user", "kind": "tool_result", "tool_use_id": "c1", "text": "valve stuck", "is_error": true},
			{"id": "fm-4", "seq": 4, "ts": "2026-08-15T09:02:15Z", "role": "assistant", "kind": "tool_use", "tool_name": "Bash", "tool_use_id": "c2", "tool_input": map[string]any{"cmd": "retest-valve"}},
			{"id": "fm-5", "seq": 5, "ts": "2026-08-15T09:02:20Z", "role": "user", "kind": "tool_result", "tool_use_id": "c2", "text": "ok"},
		},
		"more": false,
	})
	errPage := []byte(`{"error":"backend busy","code":"unavailable"}`)

	sessionsResp := mustJSON(map[string]any{
		"sessions": []map[string]any{
			{
				"machine_id": "m1", "session_id": "s-nofold", "title": "Bakery Damper Note",
				"agent": "synth", "started_at": dayStart.Add(1 * time.Minute).Format(time.RFC3339),
				"updated_at": dayStart.Add(2 * time.Minute).Format(time.RFC3339), "status": "done",
			},
			{
				"machine_id": "m1", "session_id": "s-fold-multi", "title": "Orchard Valve Check",
				"agent": "synth", "started_at": dayStart.Add(3 * time.Minute).Format(time.RFC3339),
				"updated_at": dayStart.Add(4 * time.Minute).Format(time.RFC3339), "status": "done",
			},
			{
				"machine_id": "m1", "session_id": "s-err", "title": "Greenhouse Error Session",
				"agent": "synth", "started_at": dayStart.Add(5 * time.Minute).Format(time.RFC3339),
				"updated_at": dayStart.Add(6 * time.Minute).Format(time.RFC3339), "status": "done",
			},
		},
		"has_more": false,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/sessions":
			_, _ = w.Write(sessionsResp)
		case "/api/v1/interactions/history":
			_, _ = w.Write([]byte(`{"interactions":[]}`))
		case "/api/v1/todos":
			_, _ = w.Write([]byte(`{"todos":[]}`))
		case "/api/v1/sessions/m1/s-nofold/items":
			_, _ = w.Write(noFoldPage)
		case "/api/v1/sessions/m1/s-fold-multi/items":
			if r.URL.Query().Get("through_seq") != "" {
				_, _ = w.Write(digSegPage)
				return
			}
			if r.URL.Query().Get("after_seq") == "3" {
				_, _ = w.Write(foldPage2)
				return
			}
			_, _ = w.Write(foldPage1)
		case "/api/v1/sessions/m1/s-err/items":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(errPage)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	// Hand-computed expectations from the fixed synthetic wire payloads above.
	wantNoFoldItems := []hubapi.Item{
		{ID: "nf-1", Seq: 1, At: time.Date(2026, 8, 15, 9, 1, 0, 0, time.UTC), Kind: hubapi.KindUser, Text: userMsg1},
		{ID: "nf-2", Seq: 2, At: time.Date(2026, 8, 15, 9, 1, 10, 0, time.UTC), Kind: hubapi.KindAgent, Text: agentMsg1},
		{ID: "nf-3", Seq: 3, At: time.Date(2026, 8, 15, 9, 1, 20, 0, time.UTC), Kind: hubapi.KindUser, Text: userMsg2},
	}
	wantNoFoldBytes := len(mustJSON(wantNoFoldItems))
	wantRawItemsBytes := len(noFoldPage) + len(foldPage1) + len(foldPage2) + len(errPage)
	wantMaxSessRawBytes := max(len(noFoldPage), max(len(foldPage1)+len(foldPage2), len(errPage)))
	wantMaxPageRawBytes := max(len(noFoldPage), max(len(foldPage1), max(len(foldPage2), len(errPage))))
	// Three in-day user messages: userMsg1 (no prior), userMsg2 (prior=agentMsg1), userMsg3 (no prior).
	wantUserOwnBytes := len(userMsg1) + len(userMsg2) + len(agentMsg1) + len(userMsg3)

	// Construct the production hub via hubapi.FromEnv(), matching app.go startup wiring.
	t.Setenv("PERSONA_HUB_URL", srv.URL)
	t.Setenv("PERSONA_HUB_TOKEN", "tok-diag-placeholder")
	prodHTTP := hubapi.FromEnv()
	if prodHTTP == nil {
		t.Fatal("hubapi.FromEnv() returned nil with env vars set")
	}
	prodHTTP.Client = srv.Client()
	var prodHub hubapi.Hub = prodHTTP

	plainHTTP := hubapi.FromEnv()
	plainHTTP.Client = srv.Client()
	var plainHub hubapi.Hub = &itemsOnlyHub{inner: plainHTTP}

	runOnce := func(h hubapi.Hub) (*Result, *store.State, []byte, []string) {
		dir := t.TempDir()
		st := &store.State{Entries: map[string]*entry.Entry{}}
		var mu sync.Mutex
		var logs []string
		res, err := Run(context.Background(), st, day, Options{
			Hub:   h,
			Model: diagTestModel{},
			Lang:  "en",
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Dir:   dir,
			Logf: func(format string, args ...any) {
				mu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				mu.Unlock()
			},
			Workers: 1,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		sideBytes, err := os.ReadFile(filepath.Join(dir, sideFile))
		if err != nil {
			t.Fatalf("read %s: %v", sideFile, err)
		}
		return res, st, sideBytes, logs
	}

	resProd, stProd, sideProd, logsProd := runOnce(prodHub)
	resPlain, stPlain, sidePlain, logsPlain := runOnce(plainHub)

	// Verify byte-for-byte output parity between ItemsPagedHub and plain Hub.
	if !bytes.Equal(mustJSON(resProd), mustJSON(resPlain)) {
		t.Fatalf("Result JSON mismatch:\nprod:  %s\nplain: %s", mustJSON(resProd), mustJSON(resPlain))
	}
	if !bytes.Equal(sideProd, sidePlain) {
		t.Fatalf("signals.json mismatch:\nprod:  %s\nplain: %s", sideProd, sidePlain)
	}
	if !bytes.Equal(mustJSON(stProd), mustJSON(stPlain)) {
		t.Fatalf("State JSON mismatch:\nprod:  %s\nplain: %s", mustJSON(stProd), mustJSON(stPlain))
	}

	// Verify pure-integer diagnostic log contract for production *hubapi.HTTP.
	gatherDiag := parseDiagLine(t, logsProd, "signals diag gather: ")
	ledgerDiag := parseDiagLine(t, logsProd, "signals diag ledger: ")
	digDiag := parseDiagLine(t, logsProd, "signals diag dig: ")

	wantGatherKeys := []string{
		"sessions", "fold_bytes", "raw_items_bytes", "max_sess_raw_bytes",
		"max_page_raw_bytes", "nofold_fold_bytes", "vm_rss_kib",
		"heap_alloc_kib", "heap_inuse_kib",
	}
	if len(gatherDiag) != len(wantGatherKeys) {
		t.Fatalf("gather diag keys = %v, want exact keys %v", gatherDiag, wantGatherKeys)
	}
	for _, k := range wantGatherKeys {
		if _, ok := gatherDiag[k]; !ok {
			t.Fatalf("gather diag missing key %q in %v", k, gatherDiag)
		}
	}
	if gatherDiag["sessions"] != 2 {
		t.Fatalf("gather sessions = %d, want 2", gatherDiag["sessions"])
	}
	if gatherDiag["fold_bytes"] != resProd.FoldBytes || gatherDiag["fold_bytes"] <= 0 {
		t.Fatalf("gather fold_bytes = %d, want %d (>0)", gatherDiag["fold_bytes"], resProd.FoldBytes)
	}
	if gatherDiag["raw_items_bytes"] != wantRawItemsBytes || gatherDiag["raw_items_bytes"] <= 0 {
		t.Fatalf("gather raw_items_bytes = %d, want %d", gatherDiag["raw_items_bytes"], wantRawItemsBytes)
	}
	if gatherDiag["max_sess_raw_bytes"] != wantMaxSessRawBytes || gatherDiag["max_sess_raw_bytes"] <= 0 {
		t.Fatalf("gather max_sess_raw_bytes = %d, want %d", gatherDiag["max_sess_raw_bytes"], wantMaxSessRawBytes)
	}
	if gatherDiag["max_page_raw_bytes"] != wantMaxPageRawBytes || gatherDiag["max_page_raw_bytes"] <= 0 {
		t.Fatalf("gather max_page_raw_bytes = %d, want %d", gatherDiag["max_page_raw_bytes"], wantMaxPageRawBytes)
	}
	if gatherDiag["nofold_fold_bytes"] != wantNoFoldBytes || gatherDiag["nofold_fold_bytes"] <= 0 {
		t.Fatalf("gather nofold_fold_bytes = %d, want %d", gatherDiag["nofold_fold_bytes"], wantNoFoldBytes)
	}
	if gatherDiag["heap_alloc_kib"] <= 0 || gatherDiag["heap_inuse_kib"] <= 0 {
		t.Fatalf("gather heap metrics must be positive: %v", gatherDiag)
	}
	if runtime.GOOS == "linux" && gatherDiag["vm_rss_kib"] <= 0 {
		t.Fatalf("gather vm_rss_kib = %d on linux, want > 0", gatherDiag["vm_rss_kib"])
	}

	if len(ledgerDiag) != 2 || ledgerDiag["user_msgs"] != 3 || ledgerDiag["user_own_bytes"] != wantUserOwnBytes {
		t.Fatalf("ledger diag = %v, want user_msgs=3 user_own_bytes=%d", ledgerDiag, wantUserOwnBytes)
	}

	wantDigKeys := []string{"digs", "segment_bytes", "vm_rss_kib", "heap_alloc_kib", "heap_inuse_kib"}
	if len(digDiag) != len(wantDigKeys) {
		t.Fatalf("dig diag keys = %v, want exact keys %v", digDiag, wantDigKeys)
	}
	if digDiag["digs"] != 1 || digDiag["segment_bytes"] != resProd.SegmentBytes || digDiag["segment_bytes"] <= 0 {
		t.Fatalf("dig diag = %v, want digs=1 segment_bytes=%d", digDiag, resProd.SegmentBytes)
	}
	if digDiag["heap_alloc_kib"] <= 0 || digDiag["heap_inuse_kib"] <= 0 {
		t.Fatalf("dig heap metrics must be positive: %v", digDiag)
	}
	if runtime.GOOS == "linux" && digDiag["vm_rss_kib"] <= 0 {
		t.Fatalf("dig vm_rss_kib = %d on linux, want > 0", digDiag["vm_rss_kib"])
	}

	// Verify non-ItemsPagedHub fallback reports 0 (unavailable) for HTTP raw byte metrics.
	plainGatherDiag := parseDiagLine(t, logsPlain, "signals diag gather: ")
	if plainGatherDiag["raw_items_bytes"] != 0 || plainGatherDiag["max_sess_raw_bytes"] != 0 || plainGatherDiag["max_page_raw_bytes"] != 0 {
		t.Fatalf("non-ItemsPagedHub raw byte metrics = %v, want 0 (unavailable)", plainGatherDiag)
	}
	if plainGatherDiag["sessions"] != 2 || plainGatherDiag["nofold_fold_bytes"] != wantNoFoldBytes {
		t.Fatalf("non-ItemsPagedHub session/nofold diag = %v, want sessions=2 nofold_fold_bytes=%d", plainGatherDiag, wantNoFoldBytes)
	}
	plainLedgerDiag := parseDiagLine(t, logsPlain, "signals diag ledger: ")
	if plainLedgerDiag["user_msgs"] != 3 || plainLedgerDiag["user_own_bytes"] != wantUserOwnBytes {
		t.Fatalf("non-ItemsPagedHub ledger diag = %v, want user_msgs=3 user_own_bytes=%d", plainLedgerDiag, wantUserOwnBytes)
	}
	plainDigDiag := parseDiagLine(t, logsPlain, "signals diag dig: ")
	if plainDigDiag["digs"] != 1 || plainDigDiag["segment_bytes"] != resPlain.SegmentBytes {
		t.Fatalf("non-ItemsPagedHub dig diag = %v, want digs=1 segment_bytes=%d", plainDigDiag, resPlain.SegmentBytes)
	}

	// Verify diagnostic lines carry zero session identifiers, dates, or message text.
	for _, line := range append(append([]string(nil), logsProd...), logsPlain...) {
		if !strings.HasPrefix(line, "signals diag ") {
			continue
		}
		for _, forbidden := range []string{"s-nofold", "s-fold-multi", "s-err", day, "damper", "orchard", "valve", "gauge"} {
			if strings.Contains(line, forbidden) {
				t.Fatalf("diagnostic line %q leaked non-integer content %q", line, forbidden)
			}
		}
	}
}

func TestReadVmRSSKiB(t *testing.T) {
	got := readVmRSSKiB()
	if runtime.GOOS == "linux" {
		if got <= 0 {
			t.Fatalf("readVmRSSKiB() = %d on linux, want > 0", got)
		}
		return
	}
	if got < 0 {
		t.Fatalf("readVmRSSKiB() = %d, want >= 0", got)
	}
}
