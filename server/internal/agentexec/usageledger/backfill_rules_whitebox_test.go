package usageledger

// White-box backfill rule tests migrated verbatim from
// internal/node/usage_backfill_test.go (#33387, W10-1b1). The six pure
// chunk/limiter/request/start/plan/week tests exercise the leaf rules directly.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

// ledgerRequestsToMaps replicates the node root's requestsToMaps exactly so
// the map assertions in TestBackfillRequests stay unchanged.
func ledgerRequestsToMaps(reqs []Request) []map[string]any {
	out := make([]map[string]any, len(reqs))
	for i, r := range reqs {
		out[i] = map[string]any{
			"buckets": r.Buckets,
			"through": r.Through,
			"done":    r.Done,
		}
	}
	return out
}

func TestBackfillChunks(t *testing.T) {
	hour := func(h int64, model string) proto.UsageBucket {
		return proto.UsageBucket{Minute: h * 3600, Model: model}
	}
	list := []proto.UsageBucket{hour(1, "a"), hour(1, "b"), hour(1, "c"), hour(2, "a"), hour(3, "a"), hour(3, "b")}
	chunks := Chunks(list, 2)
	// Two buckets a request, but hour 1's three stay together.
	if len(chunks) != 2 || len(chunks[0]) != 3 || len(chunks[1]) != 3 || chunks[1][0].Minute != 2*3600 {
		t.Fatalf("chunks = %v", chunks)
	}
	if c := Chunks(list, 100); len(c) != 1 || len(c[0]) != 6 {
		t.Fatalf("one request = %v", c)
	}
	if c := Chunks(nil, 100); len(c) != 1 || len(c[0]) != 0 {
		t.Fatalf("none = %v", c)
	}
}

// The limiter keeps the reads to its rate, and a connection that ends stops the wait.
func TestBackfillReadLimiter(t *testing.T) {
	l := &Limiter{Rate: 1 << 20, Start: time.Now()}
	started := time.Now()
	if err := l.Wait(context.Background(), 200<<10); err != nil { // 0.2 MB at 1 MB a second
		t.Fatal(err)
	}
	if took := time.Since(started); took < 150*time.Millisecond {
		t.Fatalf("200 KB took %s at 1 MB/s", took)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx, 10<<20); err == nil {
		t.Fatal("waited past the connection's end")
	}
}

// A week's requests: whole hours each saying the last hour it holds; the last says the week is read through the hour
// before its end (hours without usage too) and, for the last week, that the backfill is done; a week without usage is
// one request with no buckets.
func TestBackfillRequests(t *testing.T) {
	end := time.Unix(100*3600, 0)
	hour := func(h int64) proto.UsageBucket { return proto.UsageBucket{Minute: h * 3600, Model: "m"} }
	list := []proto.UsageBucket{hour(10), hour(10), hour(20), hour(30)}
	got := ledgerRequestsToMaps(RequestsSized(list, end, true, 2))
	if len(got) != 2 || got[0]["through"] != int64(10*3600) || got[0]["done"] != false || got[1]["through"] != int64(99*3600) || got[1]["done"] != true {
		t.Fatalf("requests = %v", got)
	}
	if got := ledgerRequestsToMaps(Requests(nil, end, false)); len(got) != 1 || got[0]["through"] != int64(99*3600) || got[0]["done"] != false {
		t.Fatalf("an empty week = %v", got)
	}
}

// The weeks start at the earliest first line (none before it hold anything), unless a file has no timestamp in its
// head; a week reads only the files that can hold its lines.
func TestBackfillStartAndOverlap(t *testing.T) {
	bindLedgerHost(t)
	since := time.Date(2025, 11, 16, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	mk := func(name, body string, mod time.Time) BackfillFile {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(p)
		return BackfillFile{Path: Path{Path: p, Stat: st, Source: ledgerSource{agent: tokenuse.Claude, parser: usageparse.ClaudeParser()}}, First: FirstTime([]byte(body))}
	}
	a := mk("a.jsonl", ledgerClaudeReply(time.Date(2026, 10, 3, 9, 30, 0, 0, time.UTC), "a", "m", 0, 0, 1, 1), time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC))
	b := mk("b.jsonl", ledgerClaudeReply(time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), "b", "m", 0, 0, 1, 1), time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC))
	if got := Start([]BackfillFile{a, b}, nil, since); !got.Equal(time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("start = %v", got)
	}
	none := mk("c.jsonl", `{"type":"summary"}`+"\n", time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC))
	if got := Start([]BackfillFile{a, none}, nil, since); !got.Equal(since) {
		t.Fatalf("with a file of unknown start = %v, want since", got)
	}
	if got := Start(nil, nil, since); !got.Equal(since) {
		t.Fatalf("no files = %v", got)
	}
	week := func(y int, m time.Month, d int) (time.Time, time.Time) {
		s := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		return s, s.Add(BackfillSlice)
	}
	if s, e := week(2026, 9, 1); a.Overlaps(s, e) { // before its first line
		t.Fatal("a file read for a week before it began")
	}
	if s, e := week(2026, 10, 1); !a.Overlaps(s, e) {
		t.Fatal("a file not read for the week it began in")
	}
	if s, e := week(2026, 10, 10); a.Overlaps(s, e) { // after its last change
		t.Fatal("a file read for a week after it last changed")
	}
	if s, e := week(2026, 10, 10); !none.Overlaps(s, e) {
		t.Fatal("a file of unknown start not read")
	}
}

// What to read of each agent: an older manager's one range for every agent; a newer one's per agent, an agent it did
// not answer for or one that is done left out; from the earliest start to the latest end.
func TestBackfillPlan(t *testing.T) {
	names := []string{"claude", "codex", "pi"}
	old := Status{Range: Range{Since: 100, Before: 900}}
	ranges, since, before, ok := Plan(names, old)
	if !ok || len(ranges) != 3 || ranges["pi"] != old.Range || since.Unix() != 100 || before.Unix() != 900 {
		t.Fatalf("an older manager: %v %v %v %v", ranges, since, before, ok)
	}
	st := Status{Range: Range{Done: true}, Agents: map[string]Range{
		"claude": {Done: true}, "codex": {Done: true}, "pi": {Since: 300, Before: 900}}}
	ranges, since, _, ok = Plan(append(names, "omp"), st)
	if !ok || len(ranges) != 1 || ranges["pi"].Since != 300 || since.Unix() != 300 {
		t.Fatalf("by agent: %v %v %v", ranges, since, ok)
	}
	if _, _, _, ok := Plan(names, Status{Range: Range{Done: true}}); ok {
		t.Fatal("nothing to read")
	}
	var decoded Status
	if err := json.Unmarshal([]byte(`{"done":true,"agents":{"pi":{"done":false,"since":3600,"before":7200}}}`), &decoded); err != nil ||
		!decoded.Done || decoded.Agents["pi"].Before != 7200 {
		t.Fatalf("decoded %+v, %v", decoded, err)
	}
}

// A week keeps each agent's buckets within its range and names the agents whose range it reads.
func TestBackfillWeek(t *testing.T) {
	ranges := map[string]Range{"claude": {Since: 0, Before: 10000}, "pi": {Since: 7200, Before: 10000}}
	// The scan gives a week's buckets only.
	first := []proto.UsageBucket{{Minute: 3600, Agent: "claude"}, {Minute: 3600, Agent: "pi"}}
	second := []proto.UsageBucket{{Minute: 7200, Agent: "pi"}, {Minute: 7200, Agent: "omp"}}
	keep, agents := Week(first, ranges, time.Unix(0, 0), time.Unix(7200, 0))
	if len(keep) != 1 || keep[0].Agent != "claude" || len(agents) != 1 || agents[0] != "claude" {
		t.Fatalf("first week: %+v %v", keep, agents)
	}
	keep, agents = Week(second, ranges, time.Unix(7200, 0), time.Unix(10000, 0))
	if len(keep) != 1 || keep[0].Agent != "pi" || keep[0].Minute != 7200 || len(agents) != 2 {
		t.Fatalf("second week: %+v %v", keep, agents)
	}
}
