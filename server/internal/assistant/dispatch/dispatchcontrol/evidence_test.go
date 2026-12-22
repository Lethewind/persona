package dispatchcontrol

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestDispatchExistingArchitectureRole(t *testing.T) {
	tiers := map[string]assistantwire.ModelTier{"core": {Launcher: "a", Model: "default"}}
	if Role("complex_plan", "", tiers) != "" {
		t.Fatal("created absent preset")
	}
	tiers["architecture"] = assistantwire.ModelTier{Candidates: []assistantwire.TierCandidate{{Launcher: "a", Model: "first"}, {Launcher: "b", Model: "second"}}}
	for kind, want := range map[string]string{"complex_plan": "architecture", "architecture": "architecture", "plan": "core", "research": "core", "unknown": ""} {
		if got := Role(kind, "", tiers); got != want {
			t.Errorf("%s got %q", kind, got)
		}
	}
}

func TestDispatchEvidenceBounds(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(time.Minute)
	a := db.TodoAgentRow{MachineID: "box", SessionID: "sid", LinkedAt: start, ReleasedAt: &end}
	want := Receipt{Request: "req", Model: "model", Effort: "high"}
	for _, tc := range []struct {
		at           time.Time
		source       string
		got          Receipt
		valid, known bool
	}{
		{start, "header", want, true, true}, {end, "header", want, false, false},
		{start, "usage_event", Receipt{Request: "other", Model: "model"}, true, false},
		{start, "session", want, true, false}, {start, "none", Receipt{}, true, false},
	} {
		row, ok := Evidence(a, "todo", "attempt", "key", tc.at, want, tc.got, tc.source)
		if ok != tc.valid || (row["served_model"] != nil) != tc.known || row["request_id"] == "req" {
			t.Fatal(row)
		}
	}
}

func TestDispatchPartialServiceReceipt(t *testing.T) {
	now := time.Now()
	a := db.TodoAgentRow{TodoID: "todo", MachineID: "box", SessionID: "sid", LinkedAt: now}
	want := Receipt{Request: "id", Model: "model", Effort: "high"}
	for _, reply := range []Receipt{{Request: "id", Model: "model"}, {Request: "id", Effort: "high"}} {
		row, ok := Evidence(a, "todo", "attempt", "key", now, want, reply, "header")
		if !ok || row["match"] != "unknown" || (row["served_effort"] != nil) != (reply.Effort != "") || (row["served_model"] != nil) != (reply.Model != "") {
			t.Fatal("partial response was completed by inference")
		}
	}
	if _, ok := Evidence(a, "other", "attempt", "key", now, want, want, "header"); ok {
		t.Fatal("wrong binding")
	}
}

func TestDispatchInitialPresetBoundaries(t *testing.T) {
	p := &assistantwire.ModelProfile{ID: "economy", Tiers: map[string]assistantwire.ModelTier{
		"architecture": {Candidates: []assistantwire.TierCandidate{{Launcher: "agy", Model: "gemini-4-neon-xhigh"}, {Launcher: "codex", Model: "codex/gpt-6.3-astra"}}},
		"core":         {Launcher: "claude", Model: "seed"},
	}}
	for _, tc := range []struct {
		kind     string
		explicit bool
		want     string
	}{
		{"complex_plan", false, "neon_xhigh"}, {"research", false, ""}, {"plan", false, "seed"}, {"architecture", true, ""}, {"unknown", false, ""},
	} {
		q := Initial(Snapshot{Kind: tc.kind, Locked: tc.explicit}, Config{}, p, nil)
		if tc.want == "" {
			if !q.Locked {
				t.Fatal(q)
			}
		} else if q.Locked || len(q.Routes) == 0 || q.Routes[0] != tc.want {
			t.Fatal(q)
		}
	}
	delete(p.Tiers, "architecture")
	if q := Initial(Snapshot{Kind: "complex_plan"}, Config{}, p, nil); !q.Locked || len(q.Routes) != 0 {
		t.Fatal(q)
	}
}

func TestDispatchChangedPresetFallsBack(t *testing.T) {
	p := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{"architecture": {Launcher: "agy", Model: "other"}}}
	if q := Initial(Snapshot{Kind: "architecture"}, Config{}, p, nil); !q.Locked || len(q.Routes) != 0 {
		t.Fatal(q)
	}
}

func TestDispatchInitialReviewCandidates(t *testing.T) {
	first := assistantwire.TierCandidate{Launcher: "agy", Model: "gemini-4-neon-medium"}
	next := assistantwire.TierCandidate{Launcher: "codex", Model: "ade/gpt-6.2-sol", Effort: "max"}
	base := Snapshot{Kind: "review", Phase: "initial", Signal: "none", Todo: "t", Requirements: "q", Attempt: "a", Policy: "v1"}
	for _, tc := range []struct {
		name string
		edit func([]assistantwire.TierCandidate)
		want int
	}{
		{"current", nil, 2},
		{"resolved medium", func(c []assistantwire.TierCandidate) { c[0].Effort = "medium" }, 2},
		{"different provider", func(c []assistantwire.TierCandidate) { c[1].Model = "other/gpt-6.2-sol" }, 1},
		{"old seed", func(c []assistantwire.TierCandidate) { c[0].Model = "seed" }, 0},
		{"wrong launcher", func(c []assistantwire.TierCandidate) { c[0].Launcher = "proxy" }, 0},
		{"wrong effort", func(c []assistantwire.TierCandidate) { c[0].Effort = "high" }, 0},
		{"wrong fallback", func(c []assistantwire.TierCandidate) { c[1].Model = "other" }, 1},
		{"wrong fallback launcher", func(c []assistantwire.TierCandidate) { c[1].Launcher = "other" }, 1},
		{"missing max", func(c []assistantwire.TierCandidate) { c[1].Effort = "" }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := []assistantwire.TierCandidate{first, next}
			if tc.edit != nil {
				tc.edit(list)
			}
			p := &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{"review": {Candidates: list}}}
			q := Initial(base, Config{}, p, nil)
			want := []string{"neon_medium", "sol_max"}[:tc.want]
			if !slices.Equal(q.Routes, want) || q.Locked != (tc.want == 0) {
				t.Fatalf("routes %v locked %v", q.Routes, q.Locked)
			}
			old := Config{Routes: map[string][]string{"review": {"seed", "sol_max"}}}
			if stale := Initial(base, old, p, nil); !stale.Locked || len(stale.Routes) != 0 {
				t.Fatal("stale route configuration was accepted")
			}
			raw, err := json.Marshal(Proposal{Schema: 1, Key: q.Key, Revision: q.Revision, Policy: q.Policy, Action: "route", Route: "seed", Reason: "code_review"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Validate(q, raw); err == nil {
				t.Fatal("accepted stale review advice")
			}
		})
	}
}
