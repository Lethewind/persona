package devices

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesNullEvidenceDistinguishesUnknownFromZero pins contract §8:
// missing evidence must serialize as JSON null, while a measured zero/false
// from a real ledger stays a concrete value.
func TestTaskOutcomesNullEvidenceDistinguishesUnknownFromZero(t *testing.T) {
	base := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(3 * time.Hour)
	link := base.Add(-30 * time.Minute)
	minute := base

	shard := func(id, session string) (db.UsageBucketRow, db.UsageSessionShardRow) {
		b := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/" + id,
			Input: 10, Output: 5, Requests: 1}
		s := db.UsageSessionShardRow{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/" + id, SessionID: session,
			Input: 10, Output: 5, Requests: 1}
		return b, s
	}
	ub, us := shard("u_unknown", "su")
	zb, zs := shard("u_zero", "sz")
	fb, fs := shard("u_fail", "sf")

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{ub, zb, fb},
		shards:  []db.UsageSessionShardRow{us, zs, fs},
		agents: []db.TodoAgentRow{
			{TodoID: "u_unknown", MachineID: "m1", SessionID: "su", LinkedAt: link},
			{TodoID: "u_zero", MachineID: "m1", SessionID: "sz", LinkedAt: link},
			{TodoID: "u_fail", MachineID: "m1", SessionID: "sf", LinkedAt: link},
		},
		todos: []db.TodoRow{
			{ID: "u_unknown", CreatedAt: link},
			{ID: "u_zero", CreatedAt: link, DoneAt: ptrTime(base.Add(30 * time.Minute)), DoneBy: db.DoneByReview},
			{ID: "u_fail", CreatedAt: link, DoneAt: ptrTime(base.Add(40 * time.Minute)), DoneBy: db.DoneByReview},
		},
		sup: []db.TodoSupervisionRow{
			{TodoID: "u_zero", State: "accepted",
				Reviews: json.RawMessage(`[{"at":"2026-12-16T09:30:00Z","verdict":"accepted"}]`)},
			{TodoID: "u_fail", State: "accepted",
				Reviews: json.RawMessage(`[{"at":"2026-12-16T09:20:00Z","verdict":"rework","quality_defect":true,"round":1},{"at":"2026-12-16T09:40:00Z","verdict":"accepted"}]`)},
		},
		firstDispatches: map[string]time.Time{
			"u_unknown": link, "u_zero": link, "u_fail": link,
		},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]devicewire.UsageTaskOutcome{}
	for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
		byID[string(tw.TodoID)] = tw.Outcome
	}

	unk := byID["u_unknown"]
	if unk.FirstPass != nil {
		t.Fatalf("unknown first_pass must be null, got %v", *unk.FirstPass)
	}
	if unk.Retries != nil {
		t.Fatalf("unproven retries must be null, got %v", *unk.Retries)
	}
	if unk.QualityReworks != nil {
		t.Fatalf("unknown quality_reworks must be null without ledger, got %v", *unk.QualityReworks)
	}
	if unk.AcceptanceCount != nil {
		t.Fatalf("unknown acceptance_count must be null without ledger, got %v", *unk.AcceptanceCount)
	}

	z := byID["u_zero"]
	if z.FirstPass == nil || !*z.FirstPass {
		t.Fatalf("zero-rework accepted task first_pass must be true: %+v", z.FirstPass)
	}
	if z.QualityReworks == nil || *z.QualityReworks != 0 {
		t.Fatalf("measured zero reworks must serialize as 0: %v", z.QualityReworks)
	}
	if z.AcceptanceCount == nil || *z.AcceptanceCount != 1 {
		t.Fatalf("acceptance_count must be 1: %v", z.AcceptanceCount)
	}

	f := byID["u_fail"]
	if f.FirstPass == nil || *f.FirstPass {
		t.Fatalf("first rework then accepted must be a real first_pass=false: %v", f.FirstPass)
	}
	if f.QualityReworks == nil || *f.QualityReworks != 1 {
		t.Fatalf("quality_reworks must be 1: %v", f.QualityReworks)
	}

	raw, err := json.Marshal(ans)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"first_pass":null`, `"retries":null`, `"quality_reworks":null`, `"acceptance_count":null`} {
		if !strings.Contains(s, want) {
			t.Fatalf("JSON missing %s", want)
		}
	}
}
