package devices

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

var liveTestBase = time.Unix(1_800_000_000, 0) // five-second aligned

func liveSnap() map[string]liveRateMachine {
	now := liveTestBase.Unix()
	latest := now - 5
	bucket := func(start int64, out int64, req int, sessions int, scopes ...proto.LiveRateScope) proto.LiveRateBucket {
		return proto.LiveRateBucket{Start: start, Out: out, Req: req, Sessions: sessions, Scopes: scopes}
	}
	a := map[int64]proto.LiveRateBucket{
		latest: bucket(latest, 100, 2, 2,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 60, Req: 1},
			proto.LiveRateScope{Model: "codex", Launcher: "codex", Out: 40, Req: 1}),
		now - 10: bucket(now-10, 50, 1, 1,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 50, Req: 1}),
	}
	b := map[int64]proto.LiveRateBucket{
		latest: bucket(latest, 20, 1, 1,
			proto.LiveRateScope{Model: "claude", Launcher: "claude", Out: 20, Req: 1}),
	}
	return map[string]liveRateMachine{
		"a": {buckets: a, supported: true, lastSeen: liveTestBase},
		"b": {buckets: b, supported: true, lastSeen: liveTestBase},
	}
}

func TestBuildLiveRateReportFleetAggregation(t *testing.T) {
	views := []liveMachineView{{ID: "a", Name: "A", Online: true}, {ID: "b", Name: "B", Online: false}}
	rep := buildLiveRateReport(views, liveSnap(), liveRateFilter{}, 180, liveTestBase)

	if rep.BucketSeconds != 5 || len(rep.Points) != 36 || len(rep.RPMPoints) != 36 || len(rep.Sessions) != 36 {
		t.Fatalf("bad series shape: %+v", rep)
	}
	if rep.SeriesStartedAt != liveTestBase.Unix()-180 || rep.SeriesEndedAt != liveTestBase.Unix() {
		t.Fatalf("bad span %d..%d", rep.SeriesStartedAt, rep.SeriesEndedAt)
	}
	if rep.State != "live" || rep.Basis != "output" {
		t.Fatalf("state/basis %q/%q", rep.State, rep.Basis)
	}
	// Latest complete bucket sums a (100) + b (20) = 120 => 24 TPS. The trailing
	// 60s RPM window covers both activity buckets: 2+1 (latest) + 1 (now-10) = 4.
	if rep.LatestTPS != 24 || rep.LatestRPM != 4 || rep.ActiveSessions != 3 {
		t.Fatalf("latest tps/rpm/sessions = %v/%v/%d", rep.LatestTPS, rep.LatestRPM, rep.ActiveSessions)
	}
	// Window output 170 over 180s; requests 4 over 3 min => 4/3 RPM.
	if approx(rep.AvgTPS, 170.0/180) != 0 || approx(rep.TPM, 170.0/3) != 0 {
		t.Fatalf("avg/tpm = %v/%v", rep.AvgTPS, rep.TPM)
	}
	if approx(rep.AvgRPM, 4.0/3) != 0 {
		t.Fatalf("avg_rpm = %v want 4/3", rep.AvgRPM)
	}
	if len(rep.Machines) != 2 || rep.Machines[0].MachineID != "a" || rep.Machines[1].MachineID != "b" {
		t.Fatalf("machines not sorted: %+v", rep.Machines)
	}
	if !rep.Machines[0].Online || rep.Machines[1].Online {
		t.Fatalf("online flags wrong: %+v %+v", rep.Machines[0], rep.Machines[1])
	}
	if rep.Machines[0].Output != 150 || rep.Machines[0].Requests != 3 {
		t.Fatalf("machine a totals %+v", rep.Machines[0])
	}
	models := map[string]proto.LiveRateBreakdown{}
	for _, m := range rep.Models {
		models[m.Name] = m
	}
	if models["claude"].Output != 130 || models["claude"].Requests != 3 {
		t.Fatalf("claude facet %+v", models["claude"])
	}
	if models["codex"].Output != 40 || models["codex"].Requests != 1 {
		t.Fatalf("codex facet %+v", models["codex"])
	}
}

func TestBuildLiveRateReportFilters(t *testing.T) {
	views := []liveMachineView{{ID: "a"}, {ID: "b"}}
	snap := liveSnap()

	codex := buildLiveRateReport(views, snap, liveRateFilter{model: "codex"}, 180, liveTestBase)
	if codex.LatestTPS != 8 || codex.LatestRPM != 1 { // 40/5, 1 req at latest
		t.Fatalf("codex filter latest %v/%v", codex.LatestTPS, codex.LatestRPM)
	}
	if len(codex.Models) != 1 || codex.Models[0].Name != "codex" {
		t.Fatalf("models facet should narrow to codex: %+v", codex.Models)
	}
	if codex.Machines[0].Output != 40 {
		t.Fatalf("machine a codex output %d", codex.Machines[0].Output)
	}
	// Sessions are bucket-level presence, not attributed to a scope, so the model
	// filter leaves the selected machines' active-session count intact.
	if codex.Machines[0].ActiveSessions != 2 || codex.ActiveSessions != 3 {
		t.Fatalf("session presence should stay bucket-total under a model filter: machine=%d fleet=%d",
			codex.Machines[0].ActiveSessions, codex.ActiveSessions)
	}

	// Combined model+launcher intersection: claude/claude across a and b = 130.
	both := buildLiveRateReport(views, snap, liveRateFilter{model: "claude", launcher: "claude"}, 180, liveTestBase)
	if both.AvgTPS <= 0 || both.Machines[0].Output != 110 || both.Machines[1].Output != 20 {
		t.Fatalf("combined filter totals a=%d b=%d", both.Machines[0].Output, both.Machines[1].Output)
	}

	// Unknown launcher sentinel.
	latestBucket := snap["a"].buckets[liveTestBase.Unix()-5]
	latestBucket.Scopes = append(latestBucket.Scopes,
		proto.LiveRateScope{Model: "m", Launcher: "-", Out: 7, Req: 1})
	snap["a"].buckets[liveTestBase.Unix()-5] = latestBucket
	unknown := buildLiveRateReport(views, snap, liveRateFilter{launcher: "-"}, 180, liveTestBase)
	if unknown.Machines[0].Output != 7 || unknown.Machines[0].Requests != 1 {
		t.Fatalf("unknown launcher filter %+v", unknown.Machines[0])
	}
}

func TestLiveRateIdleAndUnsupported(t *testing.T) {
	// A machine that never sent a frame is unsupported/idle and contributes zeros.
	oldViews := []liveMachineView{{ID: "old", Online: true}}
	rep := buildLiveRateReport(oldViews, map[string]liveRateMachine{}, liveRateFilter{}, 180, liveTestBase)
	if rep.State != "idle" || rep.LatestTPS != 0 || rep.ActiveSessions != 0 {
		t.Fatalf("empty fleet %+v", rep)
	}
	if len(rep.Machines) != 1 || rep.Machines[0].Supported || rep.Machines[0].State != "idle" {
		t.Fatalf("old node should be unsupported/idle: %+v", rep.Machines[0])
	}
	if rep.Machines[0].LastSeenAt != 0 {
		t.Fatalf("never-seen machine must omit last_seen_at, got %d", rep.Machines[0].LastSeenAt)
	}

	// A frame older than the freshness window is idle but still in the series.
	staleViews := []liveMachineView{{ID: "a", Online: true}}
	stale := liveSnap()
	stale["a"] = liveRateMachine{supported: true, lastSeen: liveTestBase.Add(-2 * time.Minute),
		buckets: map[int64]proto.LiveRateBucket{liveTestBase.Unix() - 120: {Start: liveTestBase.Unix() - 120, Out: 10, Req: 1}}}
	rep = buildLiveRateReport(staleViews, stale, liveRateFilter{}, 180, liveTestBase)
	if rep.State != "idle" {
		t.Fatalf("stale machine should be idle: %q", rep.State)
	}
	if rep.Machines[0].State != "idle" {
		t.Fatalf("stale machine row state = %q", rep.Machines[0].State)
	}
}

func TestParseLiveWindow(t *testing.T) {
	cases := map[string]int{
		"": 180, "180s": 180, "3m": 180, "600s": 600, "10m": 600,
		"1800s": 1800, "30m": 1800, "300": 300, "12m": 720,
	}
	for in, want := range cases {
		got, err := parseLiveWindow(in)
		if err != nil || got != want {
			t.Fatalf("parseLiveWindow(%q) = %d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"175s", "2m", "1801s", "abc", "0s", "100s"} {
		if _, err := parseLiveWindow(in); err == nil {
			t.Fatalf("expected error for %q", in)
		}
	}
}

func TestLiveRateBookApplyFullDeltaForget(t *testing.T) {
	b := newLiveRateBook()
	now := time.Now()
	b.apply("a", proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{
		{Start: now.Unix() - 5, Out: 10, Req: 1}, {Start: now.Unix() - 10, Out: 5, Req: 1}}}, now)
	snap := b.snapshot()
	if len(snap["a"].buckets) != 2 || !snap["a"].supported {
		t.Fatalf("full apply %+v", snap["a"])
	}
	// Delta replaces one bucket's whole value and adds a new one.
	b.apply("a", proto.LiveRateFrame{Buckets: []proto.LiveRateBucket{{Start: now.Unix() - 5, Out: 99, Req: 3}}}, now)
	snap = b.snapshot()
	if snap["a"].buckets[now.Unix()-5].Out != 99 || snap["a"].buckets[now.Unix()-5].Req != 3 {
		t.Fatalf("delta upsert %+v", snap["a"].buckets[now.Unix()-5])
	}
	if len(snap["a"].buckets) != 2 {
		t.Fatalf("delta must not drop untouched buckets, got %d", len(snap["a"].buckets))
	}
	b.forget("a")
	if len(b.snapshot()) != 0 {
		t.Fatal("forget should drop the machine")
	}
}

func TestLiveRateRoute(t *testing.T) {
	d := newTestDevices(t)
	entry, _ := json.Marshal(MachineConfig{ID: "a", Name: "A", Kind: kindLink})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{entry}})
	now := time.Now()
	latest := alignLiveStart(now.Unix()) - 5
	frame := proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{{
		Start: latest, Out: 100, Req: 2, Sessions: 1,
		Scopes: []proto.LiveRateScope{{Model: "opus", Launcher: "claude", Out: 100, Req: 2}},
	}}}
	raw, _ := json.Marshal(frame)
	d.onLiveRate("a", raw, now)

	mux := http.NewServeMux()
	d.liveRateRoutes(mux)
	get := func(target string) (int, proto.LiveRateReport) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		var rep proto.LiveRateReport
		_ = json.Unmarshal(rec.Body.Bytes(), &rep)
		return rec.Code, rep
	}

	code, rep := get("/api/v1/machines/live-rate")
	if code != 200 || rep.BucketSeconds != 5 || len(rep.Points) != 36 {
		t.Fatalf("default route %d %+v", code, rep)
	}
	if len(rep.Machines) != 1 || !rep.Machines[0].Supported || rep.Machines[0].Output != 100 || rep.Machines[0].Requests != 2 {
		t.Fatalf("machine breakdown %+v", rep.Machines)
	}
	if len(rep.Models) != 1 || rep.Models[0].Name != "opus" {
		t.Fatalf("models %+v", rep.Models)
	}

	if code, rep = get("/api/v1/machines/live-rate?window=10m"); code != 200 || len(rep.Points) != 120 {
		t.Fatalf("10m window %d points=%d", code, len(rep.Points))
	}
	if code, _ = get("/api/v1/machines/live-rate?window=bogus"); code != http.StatusBadRequest {
		t.Fatalf("bad window code=%d", code)
	}
	if code, _ = get("/api/v1/machines/live-rate?machine=ghost"); code != http.StatusNotFound {
		t.Fatalf("unknown machine code=%d", code)
	}
	if code, rep = get("/api/v1/machines/live-rate?machine=a&model=opus"); code != 200 || rep.Machines[0].Output != 100 {
		t.Fatalf("machine+model filter %d %+v", code, rep.Machines)
	}
	if code, rep = get("/api/v1/machines/live-rate?model=nope"); code != 200 || rep.Machines[0].Output != 0 {
		t.Fatalf("non-matching model should be zero, got %d %+v", code, rep.Machines[0])
	}
}

func TestLiveRateAbsorbedMachineResolvesToOwner(t *testing.T) {
	d := newTestDevices(t)
	mk := func(id string) json.RawMessage {
		b, _ := json.Marshal(MachineConfig{ID: id, Name: id, Kind: kindLink})
		return b
	}
	d.Configure(devicewire.Config{Machines: []json.RawMessage{mk("box"), mk("link")}})
	owner, absorbed := d.cfgMachine("box"), d.cfgMachine("link")
	if owner == nil || absorbed == nil {
		t.Fatal("expected both configured machines")
	}
	// UID grouping absorbed "link" into the physical "box"; the canonical roster
	// order contains only the owner.
	d.fleet.mu.Lock()
	d.fleet.init()
	d.fleet.absorbed[absorbed] = owner
	d.fleet.order = []*Machine{owner}
	d.fleet.mu.Unlock()

	now := time.Now()
	latest := alignLiveStart(now.Unix()) - 5
	frame := proto.LiveRateFrame{Full: true, Buckets: []proto.LiveRateBucket{{
		Start: latest, Out: 100, Req: 2, Sessions: 1,
	}}}
	raw, _ := json.Marshal(frame)
	d.onLiveRate("box", raw, now) // events are keyed by the resolved owner id

	mux := http.NewServeMux()
	d.liveRateRoutes(mux)
	get := func(target string) (int, proto.LiveRateReport) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		var rep proto.LiveRateReport
		_ = json.Unmarshal(rec.Body.Bytes(), &rep)
		return rec.Code, rep
	}

	code, rep := get("/api/v1/machines/live-rate")
	if code != 200 {
		t.Fatalf("fleet code=%d", code)
	}
	if len(rep.Machines) != 1 || string(rep.Machines[0].MachineID) != "box" {
		t.Fatalf("absorbed entry must not add a row: %+v", rep.Machines)
	}

	// Querying the absorbed id resolves to the owner's ring instead of an empty one.
	code, rep = get("/api/v1/machines/live-rate?machine=link")
	if code != 200 || len(rep.Machines) != 1 || string(rep.Machines[0].MachineID) != "box" || rep.Machines[0].Output != 100 {
		t.Fatalf("absorbed machine filter must resolve to owner: code=%d %+v", code, rep.Machines)
	}
}

func approx(a, b float64) float64 {
	if a-b > 1e-9 || b-a > 1e-9 {
		return 1
	}
	return 0
}
