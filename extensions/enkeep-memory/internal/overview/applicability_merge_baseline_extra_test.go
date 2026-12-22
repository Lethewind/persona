package overview

// Second pre-change baseline for internal/overview, recorded on the unmodified
// implementation before the applicability-merge rework. It pins paths the first
// baseline does not reach: the light refresh (mark wrong, mark right, evidence
// merged away, evidence deleted), new principle synthesis, ops runbook routing,
// counter-search overturn, reconcile tension and reclassification (the monthly
// drift retirement is in the drift baseline). The stub model records a digest
// of every system prompt and user payload it is handed. Synthetic English
// fixtures only, zero real model calls.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// extraBaselineCall is the digest of one model request: the step, the system
// prompt bytes, and the user payload canonicalized so that local ids and array
// order do not matter.
type extraBaselineCall struct {
	Step   string `json:"step"`
	System string `json:"system_sha256"`
	User   string `json:"user_sha256"`
}

var extraBaselineLocalID = regexp.MustCompile(`^[a-z]{1,2}[0-9]+$`)

func extraBaselineCanon(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, vv := range x {
			x[k] = extraBaselineCanon(vv)
		}
		return x
	case []any:
		keys := make([]string, len(x))
		for i := range x {
			x[i] = extraBaselineCanon(x[i])
			b, _ := json.Marshal(x[i])
			keys[i] = string(b)
		}
		idx := make([]int, len(x))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return keys[idx[a]] < keys[idx[b]] })
		out := make([]any, len(x))
		for i, j := range idx {
			out[i] = x[j]
		}
		return out
	case string:
		if extraBaselineLocalID.MatchString(x) {
			return "#"
		}
		return x
	}
	return v
}

func extraBaselineDigest(s string) string {
	var v any
	raw := []byte(s)
	if err := json.Unmarshal(raw, &v); err == nil {
		if b, err := json.Marshal(extraBaselineCanon(v)); err == nil {
			raw = b
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

// extraBaselineModel answers every overview step from rules over its input and
// records the digest of each request.
type extraBaselineModel struct {
	mu          sync.Mutex
	calls       []extraBaselineCall
	noReconcile bool
}

func (m *extraBaselineModel) record(r model.Request) {
	sum := sha256.Sum256([]byte(r.System))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, extraBaselineCall{Step: r.Step, System: hex.EncodeToString(sum[:])[:16], User: extraBaselineDigest(r.User)})
}

func (m *extraBaselineModel) sortedCalls() []extraBaselineCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]extraBaselineCall(nil), m.calls...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Step != out[j].Step {
			return out[i].Step < out[j].Step
		}
		if out[i].System != out[j].System {
			return out[i].System < out[j].System
		}
		return out[i].User < out[j].User
	})
	return out
}

func (m *extraBaselineModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.record(r)
	var out any
	switch r.Step {
	case "overview_profile_core":
		var in profileCoreInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Items, func(i, j int) bool { return in.Items[i].Text < in.Items[j].Text })
		o := profileCoreOutput{}
		if len(in.Items) > 0 {
			o.Items = append(o.Items, profileCoreProposal{Kind: "identity",
				Text: "Synthetic owner keeps the community orchard across seasons", Members: []string{in.Items[0].ID}, Reason: "identity"})
		}
		if len(in.Items) > 1 {
			o.Items = append(o.Items, profileCoreProposal{Kind: "boundary",
				Text: "The potting shed stores seed trays rather than baking tins", Members: []string{in.Items[1].ID}, Reason: "boundary"})
		}
		out = o
	case "overview_synth":
		var in synthInput
		_ = json.Unmarshal([]byte(r.User), &in)
		o := synthOutput{}
		if len(in.Items) >= 2 {
			var members []string
			for _, it := range in.Items {
				members = append(members, it.ID)
			}
			sort.Strings(members)
			o.Patterns = []synthProposal{{
				Text:            "Writes the rollback path down before changing anything shared",
				Situation:       "About to change a shared system",
				Choice:          "Write the rollback path first",
				Rejected:        "Change first and improvise a rollback",
				DefaultContrast: "Change directly and fix forward",
				Dimension:       "decision",
				Members:         members,
				Reason:          "new principle",
			}}
		}
		out = o
	case "overview_contracts":
		var in contractInput
		_ = json.Unmarshal([]byte(r.User), &in)
		o := contractOutput{}
		if len(in.Rules) > 0 {
			var rids []string
			for _, rl := range in.Rules {
				rids = append(rids, rl.ID)
			}
			sort.Strings(rids)
			o.Contracts = []contractProposal{{
				Rules:     rids,
				Polarity:  PolarityCheck,
				Text:      "State the blast radius before proposing a shared change",
				Situation: "Proposing a shared change",
				Choice:    "State the blast radius first",
				Reason:    "new contract",
			}}
		}
		out = o
	case "overview_counter":
		var in counterInput
		_ = json.Unmarshal([]byte(r.User), &in)
		o := counterOutput{}
		for _, p := range in.Patterns {
			v := counterVerdict{ID: p.ID, Reason: "checked"}
			if len(p.Candidates) > 0 {
				cs := append([]counterCand(nil), p.Candidates...)
				sort.Slice(cs, func(i, j int) bool { return cs[i].Text < cs[j].Text })
				v.Counters = []string{cs[0].ID}
			}
			if bytes.Contains([]byte(p.Text), []byte("rollback path")) {
				v.Overturned = true
				v.Reason = "overturned by a counter-example"
			}
			o.Verdicts = append(o.Verdicts, v)
		}
		out = o
	case "overview_reconcile":
		var in reconcileInput
		_ = json.Unmarshal([]byte(r.User), &in)
		ps := append([]reconcilePatternInput(nil), in.Patterns...)
		sort.Slice(ps, func(i, j int) bool { return ps[i].Text < ps[j].Text })
		o := reconcileOutput{}
		if m.noReconcile {
			ps = nil
		}
		if len(ps) >= 2 {
			o.Tensions = []reconcileTension{{
				Keep:  ps[0].ID,
				Merge: []string{ps[1].ID},
				Text:  "Weighs speed against safety by the stakes of the change",
				Poles: []Pole{
					{When: "Low-stakes internal change", Choice: "Move fast"},
					{When: "Shared production change", Choice: "Slow down and stage"},
				},
				Reason: "tension",
			}}
		}
		if len(ps) >= 3 {
			o.Reclassify = []reconcileReclassify{{ID: ps[2].ID, TargetKind: KindOpsRunbook, Reason: "reclassify"}}
		}
		out = o
	case "overview_merge":
		out = mergeOutput{}
	default:
		out = map[string]any{}
	}
	b, _ := json.Marshal(out)
	return model.Response{Text: string(b), Model: "stub-extra"}, nil
}

type extraRefreshStep struct {
	Step     string          `json:"step"`
	Changed  bool            `json:"changed"`
	Patterns json.RawMessage `json:"patterns"`
	Dead     []string        `json:"dead"`
}

type overviewExtraBaselineSnapshot struct {
	WeeklyPatterns  []*Pattern          `json:"weekly_patterns"`
	WeeklyCounts    map[string]int      `json:"weekly_counts"`
	WeeklyCalls     []extraBaselineCall `json:"weekly_calls"`
	MonthlyPatterns []*Pattern          `json:"monthly_patterns"`
	MonthlyCounts   map[string]int      `json:"monthly_counts"`
	MonthlyCalls    []extraBaselineCall `json:"monthly_calls"`
	Refresh         []extraRefreshStep  `json:"refresh"`
}

func emitOrCompareExtraBaseline(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err == nil {
		if string(want) != string(got) {
			t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
		}
		return
	}
	if !os.IsNotExist(err) {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(got)
	_ = gz.Close()
	enc := base64.StdEncoding.EncodeToString(buf.Bytes())
	const chunkSize = 420
	total := (len(enc) + chunkSize - 1) / chunkSize
	for i := 0; i < total; i++ {
		start := i * chunkSize
		end := min(start+chunkSize, len(enc))
		part := enc[start:end]
		idx := i
		t.Run(fmt.Sprintf("chunk_%02d", idx), func(t *testing.T) {
			t.Fatalf("GOLDREC|%s|%02d|%02d|%s", tag, idx, total, part)
		})
	}
}

func extraBaselineWeeklyState() (*store.State, *State) {
	j1 := action("xj1", entry.Judgement, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "write rollback path before shared change")
	j2 := action("xj2", entry.Judgement, "ProjectAlpha", entry.SrcAsk, "2026-11-16", "rollback notes before infra edits")
	j3 := action("xj3", entry.Judgement, "ProjectBeta", entry.SrcAssistant, "2026-11-25", "plan rollback before migrations")
	j4 := action("xj4", entry.Judgement, "ProjectBeta", entry.SrcChat, "2026-12-01", "skip rollback plan for trivial fixes")
	j4.Situation = "About to change a shared system"
	j4.Choice = "Change directly without a rollback plan"

	i1 := action("xi1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-14", "state blast radius before shared change")
	i1.Count = 4
	i1.Leverage = &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}
	i2 := action("xi2", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-28", "say who is affected before config change")
	i2.Count = 4
	i2.Leverage = &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}
	ops := action("xo1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-20", "install tools through homebrew on the build host")
	ops.Count = 4
	ops.Leverage = &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting}

	pr1 := action("xp1", entry.Persona, "", entry.SrcAbout, "2026-11-10", "keeps the community orchard")
	pr1.Origin = entry.SelfReport
	pr1.Type = "role"
	pr2 := action("xp2", entry.Persona, "", entry.SrcAbout, "2026-11-10", "stores seed trays on the potting shelf")
	pr2.Origin = entry.SelfReport
	pr2.Type = "boundary"

	st := state(j1, j2, j3, j4, i1, i2, ops, pr1, pr2)
	s := newState()
	s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
	s.Patterns["ov:x-used-c"] = &Pattern{
		ID: "ov:x-used-c", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "List affected users before config changes", Situation: "Config change", Choice: "List affected users",
		EvidenceIDs: []string{"xi2"}, Created: "2026-11-20T00:00:00Z",
	}
	s.Patterns["ov:x-used-p"] = &Pattern{
		ID: "ov:x-used-p", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core,
		Text: "Keeps changes reversible", Situation: "Shared change", Choice: "Prefer reversible steps",
		DefaultContrast: "Accept irreversible steps", EvidenceIDs: []string{"xj1", "xj3"}, Created: "2026-11-20T00:00:00Z",
	}
	s.Patterns["ov:x-cand-p"] = &Pattern{
		ID: "ov:x-cand-p", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Candidate,
		Text: "Drafts a plan before acting", Situation: "Any change", Choice: "Draft a plan",
		DefaultContrast: "Act first", EvidenceIDs: []string{"xj2"}, Created: "2026-11-21T00:00:00Z",
	}
	return st, s
}

func extraBaselineMonthlyState() (*store.State, *State) {
	e1 := action("xm1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize risks first")
	e2 := action("xm2", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-18", "state risks up front")
	e3 := action("xm3", entry.Judgement, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "pilot first")
	e4 := action("xm4", entry.Judgement, "ProjectBeta", entry.SrcAsk, "2026-11-19", "sample first")
	e5 := action("xm5", entry.Judgement, "ProjectGamma", entry.SrcChat, "2026-11-26", "canary first")
	st := state(e1, e2, e3, e4, e5)
	s := newState()
	s.Patterns["ov:x-drift-1"] = &Pattern{
		ID: "ov:x-drift-1", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Drifting, DriftMonths: 1,
		Text: "Summarize risks before edits", EvidenceIDs: []string{"xm1", "xm2"}, Created: "2026-10-01T00:00:00Z",
	}
	s.Patterns["ov:x-drift-0"] = &Pattern{
		ID: "ov:x-drift-0", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Drifting,
		Text: "Pilots before rollouts", DefaultContrast: "Roll out directly", EvidenceIDs: []string{"xm3", "xm4", "xm5"},
		Created: "2026-10-01T00:00:00Z",
	}
	s.Patterns["ov:x-core"] = &Pattern{
		ID: "ov:x-core", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core, DriftMonths: 1,
		Text: "Samples before committing", DefaultContrast: "Commit directly", EvidenceIDs: []string{"xm3", "xm5"},
		Created: "2026-10-01T00:00:00Z",
	}
	return st, s
}

func TestApplicabilityMergeOverviewBaselineExtraGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var snap overviewExtraBaselineSnapshot

	{
		st, s := extraBaselineWeeklyState()
		m := &extraBaselineModel{}
		r := &Runner{M: m, Lang: "en", Now: func() time.Time { return fixedNow }}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("Weekly: %v", err)
		}
		snap.WeeklyPatterns = sortedBaselinePatterns(s)
		snap.WeeklyCounts = run.Counts
		snap.WeeklyCalls = m.sortedCalls()
	}

	{
		st, s := extraBaselineMonthlyState()
		m := &extraBaselineModel{noReconcile: true}
		r := &Runner{M: m, Lang: "en", Now: func() time.Time { return fixedNow }}
		run, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
		if err != nil {
			t.Fatalf("Monthly: %v", err)
		}
		snap.MonthlyPatterns = sortedBaselinePatterns(s)
		snap.MonthlyCounts = run.Counts
		snap.MonthlyCalls = m.sortedCalls()
	}

	{
		st := fixture()
		s := newState()
		if _, err := runner(&fakeModel{}).Weekly(context.Background(), st, s, "2026-W47", ""); err != nil {
			t.Fatalf("fixture Weekly: %v", err)
		}
		at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
		step := func(name string) {
			changed := Refresh(st, s, at)
			raw, err := json.Marshal(sortedBaselinePatterns(s))
			if err != nil {
				t.Fatal(err)
			}
			snap.Refresh = append(snap.Refresh, extraRefreshStep{Step: name, Changed: changed,
				Patterns: raw, Dead: append([]string(nil), s.Dead...)})
		}
		step("first")
		step("again")
		st.Entries["cb"].Verdicts = append(st.Entries["cb"].Verdicts, entry.Verdict{Mark: "wrong", By: "user"})
		step("mark_wrong")
		st.Entries["cb"].Verdicts = append(st.Entries["cb"].Verdicts, entry.Verdict{Mark: "right", By: "user"})
		step("mark_right")
		merged := &entry.Entry{ID: "cmerged", Facet: entry.Judgement, Grain: entry.Class, Text: "pilot merged class",
			Situation: "situation pilot merged", Choice: "choice pilot merged", Status: entry.Stable, Origin: entry.Behavior,
			Tagged: true, Count: 4, Members: []string{"a1", "a2", "a3", "a4"}, First: "2026-11-09", Last: "2026-11-19"}
		st.Entries[merged.ID] = merged
		st.Entries["ca"].MergedInto = merged.ID
		st.Entries["cb"].MergedInto = merged.ID
		step("merged_away")
		merged.Deleted = true
		step("deleted")
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	emitOrCompareExtraBaseline(t, "overview_extra", filepath.Join("testdata", "applicability_merge_overview_extra_baseline.json"), got)
}
