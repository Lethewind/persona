package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

func TestUsageChangesDiscovery(t *testing.T) {
	st, bf := fixture(t)
	res := call(t, st, bf, `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`+"\n")
	for _, item := range res["result"].(map[string]any)["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] != "usage_changes" {
			continue
		}
		schema := tool["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if schema["additionalProperties"] != false || !reflect.DeepEqual(schema["required"], []any{"dim"}) || len(props) != 8 {
			t.Fatalf("incorrect scope: %v", schema)
		}
		end := props["end_date"].(map[string]any)
		if end["type"] != "string" || end["format"] != "date" {
			t.Errorf("end_date: %v", end)
		}
		for key, want := range map[string][]string{
			"metric": {"tokens", "in", "out", "cache_write", "cache_read", "req"},
			"dim":    {"model", "machine", "launcher"},
		} {
			var got []string
			for _, v := range props[key].(map[string]any)["enum"].([]any) {
				got = append(got, v.(string))
			}
			if !slices.Equal(want, got) {
				t.Errorf("%s: %v", key, got)
			}
		}
		for key, want := range map[string][2]float64{"n": {5, 20}, "days": {7, 90}} {
			input := props[key].(map[string]any)
			if input["minimum"] != 1.0 || input["default"] != want[0] || input["maximum"] != want[1] {
				t.Errorf("%s limits: %v", key, input)
			}
		}
		return
	}
	t.Fatal("missing usage_changes tool")
}

func TestUsageChangesThroughServeWithHistoricalHourlyData(t *testing.T) {
	st := store.Open("")
	at := func(days int) int64 { return nowAt().AddDate(0, 0, -days).Unix() }
	_, err := st.Merge("a", []store.Bucket{
		{Minute: at(14), Model: "m", Input: 30, Requests: 1},
		{Minute: at(14) + 60, Model: "m", Input: 10, Requests: 1},
		{Minute: at(7), Model: "m", Output: 50, Requests: 3},
		{Minute: at(1), Model: "m", Launcher: "cli", CacheRead: 500, Requests: 1},
		{Minute: at(0), Model: "m", Input: 10000, Requests: 1},
	}, loc)
	if err != nil {
		t.Fatal(err)
	}
	got := usageReply(t, st, `{"name":"usage_changes","arguments":{"dim":"model","launcher":""}}`)
	if got["time_zone"] != loc.String() || got["n"] != 5.0 || got["metric"] != "tokens" ||
		got["days"] != 7.0 || got["dim"] != "model" || got["launcher"] != "" || got["total_groups"] != 1.0 {
		t.Fatalf("incorrect defaults or scope: %v", got)
	}
	prev, recent := got["previous"].(map[string]any), got["recent"].(map[string]any)
	if prev["start_date"] != "2026-10-30" || prev["end_date"] != "2026-11-05" || prev["hourly_days"] != 1.0 ||
		recent["start_date"] != "2026-11-06" || recent["end_date"] != "2026-11-12" || recent["recorded_days"] != 1.0 ||
		prev["total"].(map[string]any)["token_count"] != 40.0 || recent["total"].(map[string]any)["token_count"] != 50.0 {
		t.Fatalf("wrong window: %v", got)
	}
	row := got["increases"].(map[string]any)["top"].([]any)[0].(map[string]any)
	if row["name"] != "m" || row["seen"] != "both" || row["metric_delta"] != 10.0 ||
		got["delta"].(map[string]any)["req"] != 1.0 || !reflect.DeepEqual(got["decreases"].(map[string]any)["top"], []any{}) {
		t.Fatalf("missing exact change or empty list: %v", got)
	}
	all := usageReply(t, st, `{"name":"usage_changes","arguments":{"dim":"launcher","metric":"cache_read","model":"m","machine":"a","n":1}}`)
	leader := all["increases"].(map[string]any)["top"].([]any)[0].(map[string]any)
	if leader["name"] != "cli" || leader["metric_delta"] != 500.0 || all["launcher"] != nil ||
		all["unchanged"].(map[string]any)["groups"] != 1.0 || all["total_groups"] != 2.0 {
		t.Fatalf("launcher drill-down: %v", all)
	}
}

func TestUsageChangesOnPeakDate(t *testing.T) {
	st := store.Open("")
	start := time.Date(2026, time.November, 10, 0, 0, 0, 0, loc)
	if _, err := st.Merge("desk", []store.Bucket{
		{Minute: start.Add(-time.Hour).Unix(), Model: "alpha", Input: 800, Requests: 3},
		{Minute: start.Add(-time.Minute).Unix(), Model: "beta", Input: 50, Requests: 2},
		{Minute: start.Unix(), Model: "alpha", Input: 800, Requests: 4},
		{Minute: start.Add(24*time.Hour - time.Minute).Unix(), Model: "beta", Input: 50, CacheRead: 400, Requests: 10},
		{Minute: start.AddDate(0, 0, 1).Unix(), Model: "alpha", Input: 900, Requests: 7},
	}, loc); err != nil {
		t.Fatal(err)
	}
	peak := usageReply(t, st, `{"name":"usage_top","arguments":{"range":"7d","dim":"day","n":1}}`)
	date := peak["top"].([]any)[0].(map[string]any)["name"].(string)
	if date != "2026-11-10" {
		t.Fatal(peak)
	}
	const startQuery = `{"name":"usage_changes","arguments":{"days":1,"end_date":"`
	got := usageReply(t, st, startQuery+date+`","dim":"model"}}`)
	prev, recent := got["previous"].(map[string]any), got["recent"].(map[string]any)
	if prev["end_date"] != "2026-11-09" || recent["end_date"] != date || recent["recorded_days"] != 1.0 ||
		recent["total"].(map[string]any)["token_count"] != 1250.0 || got["delta"].(map[string]any)["token_count"] != 400.0 {
		t.Fatalf("wrong periods or totals: %v", got)
	}
	rows := got["increases"].(map[string]any)["top"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["name"] != "beta" || rows[0].(map[string]any)["metric_delta"] != 400.0 {
		t.Fatalf("wrong contributor: %v", rows)
	}
	requests := usageReply(t, st, startQuery+date+`","dim":"machine","model":"beta","metric":"req"}}`)
	row := requests["increases"].(map[string]any)["top"].([]any)[0].(map[string]any)
	if row["name"] != "desk" || row["metric_delta"] != 8.0 {
		t.Fatalf("wrong filtered request change: %v", row)
	}
}

func TestUsageChangesHiddenTiesByDirection(t *testing.T) {
	st := store.Open("")
	// Two request increases tie, but the same sum of decreases has a unique leader.
	for i, delta := range []int{10, 10, 2, -10, -6, -6} {
		name := string(rune('a' + i))
		if _, err := st.Merge("desk", []store.Bucket{
			{Minute: nowAt().AddDate(0, 0, -2).Unix(), Model: name, Requests: 15},
			{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: name, Requests: 15 + delta, Input: int64(i + 1)},
		}, loc); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Merge("laptop", []store.Bucket{
		{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: "outside", Requests: 10},
	}, loc); err != nil {
		t.Fatal(err)
	}

	const query = `{"name":"usage_changes","arguments":{"dim":"model","machine":"desk","metric":"req","days":1,`
	short := usageReply(t, st, query+`"n":1}}`)
	up, down := short["increases"].(map[string]any), short["decreases"].(map[string]any)
	if up["omitted_ties"] != 1.0 || up["other_groups"] != 2.0 || down["other_groups"] != 2.0 ||
		up["other_delta"].(map[string]any)["req"] != 12.0 || down["other_delta"].(map[string]any)["req"] != -12.0 {
		t.Fatalf("unexpected hidden changes: %v", short)
	}
	if _, ok := down["omitted_ties"]; ok {
		t.Fatalf("unique largest decrease reported as a tie: %v", down)
	}
	longer := usageReply(t, st, query+`"n":2}}`)
	if _, ok := longer["increases"].(map[string]any)["omitted_ties"]; ok ||
		longer["decreases"].(map[string]any)["omitted_ties"] != 1.0 {
		t.Fatalf("only the second largest decrease should have a hidden tie: %v", longer)
	}
}

func TestUsageChangesHistoricalWindow(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Just before local midnight on a 25-hour Sunday. It is already Monday in UTC.
	now := time.Date(2026, time.November, 2, 4, 59, 0, 0, time.UTC)
	reads := 0
	s := server{loc: zone, st: store.Open(""), now: func() time.Time { reads++; return now }}
	result, err := s.run("usage_changes", json.RawMessage(`{"dim":"model","days":2,"end_date":"2026-03-08"}`))
	if err != nil {
		t.Fatal(err)
	}
	r := result.(usage.ChangeReport)
	if reads != 1 || r.Previous.StartDate != "2026-03-05" || r.Previous.EndDate != "2026-03-06" ||
		r.Recent.StartDate != "2026-03-07" || r.Recent.EndDate != "2026-03-08" || r.Recent.RecordedDays != 0 {
		t.Fatalf("wrong window across spring forward: %+v, clock reads %d", r, reads)
	}
	s.st = nil // Invalid dates must fail before reading history.
	for _, date := range []string{"2026-11-01", "2026-11-02", "2026-02-29", "2026-1-01", ""} {
		if _, err := s.run("usage_changes", json.RawMessage(`{"dim":"model","end_date":"`+date+`"}`)); err == nil {
			t.Errorf("accepted end_date %q", date)
		}
	}
}

func TestUsageChangesRejectsInvalidScopeBeforeTakingASnapshot(t *testing.T) {
	s := server{now: func() time.Time { t.Fatal("invalid argument reached the clock"); return nowAt() }}
	for _, args := range []string{
		`{}`, `null`, `[]`, `{"dim":"day"}`, `{"dim":"model","metric":"amount"}`,
		`{"dim":"model","days":-1}`, `{"dim":"model","days":0}`, `{"dim":"model","days":91}`,
		`{"dim":"model","n":0}`, `{"dim":"model","n":21}`, `{"dim":"model","days":1.5}`,
		`{"dim":"model","machine":null}`, `{"dim":"model","launcher":null}`,
		`{"dim":"model","launcher":"  "}`, `{"dim":"launcher","model":""}`,
		`{"dim":"machine","machine":"a\n"}`, `{"dim":"machine","machine":30}`,
		`{"dim":"machine","Machine":"a"}`, `{"dim":"model","range":"today"}`,
		`{"dim":"model","end_date":null}`, `{"dim":"model","end_date":12}`,
	} {
		if _, err := s.run("usage_changes", json.RawMessage(args)); err == nil {
			t.Errorf("unexpected success: %s", args)
		}
	}
}

func TestUsageChangesOneClockReadAndNoBudgetOrUsageWrites(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(dir)
	_, err := st.Merge("a", []store.Bucket{{Minute: nowAt().AddDate(0, 0, -1).Unix(), Model: "alpha", Input: 100}}, loc)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, entry := range entries {
			raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[entry.Name()] = string(raw)
		}
		return files
	}
	before := snapshot()
	reads := 0
	s := server{loc: loc, st: st, bf: budget.Open(dir), now: func() time.Time { reads++; return nowAt().AddDate(0, 0, reads-1) }}
	report, err := s.run("usage_changes", json.RawMessage(`{"dim":"model","days":90,"n":20}`))
	if err != nil || reads != 1 {
		t.Fatalf("reads %d, error %v", reads, err)
	}
	got := report.(usage.ChangeReport)
	if got.Recent.Total.TokenCount != 100 || got.Recent.EndDate != "2026-11-12" || !reflect.DeepEqual(before, snapshot()) {
		t.Fatalf("inconsistent snapshot or unexpected write: %+v", got)
	}
}

func TestUsageChangesUnavailableStoreHidesPrivatePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "usage.json"), []byte("bad data"), 0600); err != nil {
		t.Fatal(err)
	}
	res := call(t, store.Open(dir), budget.Open(""), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_changes","arguments":{"dim":"model"}}}`+"\n")
	result := res["result"].(map[string]any)
	if result["isError"] != true || result["structuredContent"] != nil || strings.Contains(toolText(t, res), dir) {
		t.Fatalf("failure exposed a path or a partial report: %v", res)
	}
}
