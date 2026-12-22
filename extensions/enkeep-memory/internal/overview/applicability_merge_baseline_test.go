package overview

// Pre-change baseline recording test for internal/overview (recorded on
// unmodified origin/main before any applicability_merge changes). Pins
// contracts.md prompt bytes, project.go gate behavior, weekly synthesis /
// contracts / counter / reconcile, and monthly merge / drift / era-close
// outputs. Synthetic English fixtures only, zero real model calls.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type overviewBaselineStubModel struct{}

func (overviewBaselineStubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	switch r.Step {
	case "overview_profile_core":
		var in profileCoreInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Items, func(i, j int) bool { return in.Items[i].ID < in.Items[j].ID })
		out := profileCoreOutput{}
		if len(in.Items) > 0 {
			out.Items = []profileCoreProposal{{
				Kind:    "identity",
				Text:    "Synthetic owner keeps two beehives beside the allotment",
				Members: []string{in.Items[0].ID},
				Reason:  "synthetic profile core",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	case "overview_synth":
		var in synthInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Items, func(i, j int) bool { return in.Items[i].ID < in.Items[j].ID })
		sort.Slice(in.Existing, func(i, j int) bool { return in.Existing[i].ID < in.Existing[j].ID })
		out := synthOutput{}
		if len(in.Items) >= 2 {
			var members []string
			for _, it := range in.Items {
				members = append(members, it.ID)
			}
			ext := ""
			if len(in.Existing) > 0 {
				ext = in.Existing[0].ID
			}
			out.Patterns = []synthProposal{{
				Extends:         ext,
				Text:            "Validate changes via small pilots before broad rollouts",
				Situation:       "Choosing rollout scope for a system change",
				Choice:          "Run a narrow pilot first",
				Rejected:        "Full rollout without staging proof",
				Exception:       "Skip pilot for urgent security hotfixes",
				Dimension:       "decision",
				DefaultContrast: "Roll out directly to all targets",
				HoldsForAnyone:  false,
				Members:         members,
				Reason:          "synthetic principle synthesis",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	case "overview_contracts":
		var in contractInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Rules, func(i, j int) bool { return in.Rules[i].ID < in.Rules[j].ID })
		sort.Slice(in.Existing, func(i, j int) bool { return in.Existing[i].ID < in.Existing[j].ID })
		out := contractOutput{}
		if len(in.Rules) > 0 {
			var rids []string
			for _, rl := range in.Rules {
				rids = append(rids, rl.ID)
			}
			ext := ""
			if len(in.Existing) > 0 {
				ext = in.Existing[0].ID
			}
			out.Contracts = []contractProposal{{
				Extends:   ext,
				Rules:     rids,
				Polarity:  PolarityCheck,
				Text:      "Summarize rollback risks before applying shared configuration changes",
				Situation: "Shared configuration edits",
				Choice:    "Show rollback risks first",
				Exception: "Skip when user explicitly authorizes direct edit",
				Reason:    "synthetic contract synthesis",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	case "overview_counter":
		var in counterInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Patterns, func(i, j int) bool { return in.Patterns[i].ID < in.Patterns[j].ID })
		out := counterOutput{}
		for _, p := range in.Patterns {
			sort.Slice(p.Candidates, func(i, j int) bool { return p.Candidates[i].ID < p.Candidates[j].ID })
			v := counterVerdict{ID: p.ID, Reason: "checked"}
			if len(p.Candidates) > 0 {
				v.Counters = []string{p.Candidates[0].ID}
				v.Exception = "Exception observed during urgent incident triage"
			}
			out.Verdicts = append(out.Verdicts, v)
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	case "overview_reconcile":
		var in reconcileInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Patterns, func(i, j int) bool { return in.Patterns[i].ID < in.Patterns[j].ID })
		out := reconcileOutput{}
		if len(in.Patterns) >= 2 {
			out.Merges = []reconcileMerge{{
				Keep:   in.Patterns[0].ID,
				Merge:  []string{in.Patterns[1].ID},
				Text:   "Consolidated universal summary rule from reconcile pass",
				Reason: "synthetic reconcile merge",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	case "overview_merge":
		var in mergeInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Patterns, func(i, j int) bool { return in.Patterns[i].ID < in.Patterns[j].ID })
		out := mergeOutput{}
		if len(in.Patterns) >= 2 {
			out.Groups = []mergeGroup{{
				Keep:   in.Patterns[0].ID,
				Merge:  []string{in.Patterns[1].ID},
				Text:   "Merged monthly universal contract text",
				Reason: "synthetic monthly merge",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-ov"}, nil
	default:
		return model.Response{Text: `{}`, Model: "stub-ov"}, nil
	}
}

type overviewMergeBaselineSnapshot struct {
	ContractsPromptSHA256 string            `json:"contracts_prompt_sha256"`
	ContractsPromptBytes  int               `json:"contracts_prompt_bytes"`
	GateCases             map[string]string `json:"gate_cases"`
	WeeklyPatterns        []*Pattern        `json:"weekly_patterns"`
	WeeklyCounts          map[string]int    `json:"weekly_counts"`
	MonthlyPatterns       []*Pattern        `json:"monthly_patterns"`
	MonthlyCounts         map[string]int    `json:"monthly_counts"`
}

func compareBaselineGolden(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
	}
}

func sortedBaselinePatterns(s *State) []*Pattern {
	ids := make([]string, 0, len(s.Patterns))
	for id := range s.Patterns {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]*Pattern, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.Patterns[id])
	}
	return out
}

func TestApplicabilityMergeOverviewBaselineGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sum := sha256.Sum256([]byte(contractsPrompt))

	snap := overviewMergeBaselineSnapshot{
		ContractsPromptSHA256: hex.EncodeToString(sum[:]),
		ContractsPromptBytes:  len(contractsPrompt),
		GateCases:             map[string]string{},
	}

	// 1. Loose gate cases in project.go.
	snap.GateCases["single_scene_2_weeks_contract"] = gate(
		&Pattern{Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"e1"}},
		tally{
			projects:     []string{"ProjectAlpha"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10", "u2@2026-11-20"},
			uniqueQuotes: []string{"q1", "q2"},
			weeks:        []string{"2026-W46", "2026-W47"},
		},
	)
	snap.GateCases["single_scene_2_entries_contract"] = gate(
		&Pattern{Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"e1", "e2"}},
		tally{
			projects:     []string{"ProjectAlpha"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10", "u2@2026-11-11"},
			uniqueQuotes: []string{"q1", "q2"},
			weeks:        []string{"2026-W46"},
		},
	)
	snap.GateCases["single_scene_hard_contract"] = gate(
		&Pattern{Facet: string(entry.Interaction), Kind: KindContract, Hard: true, EvidenceIDs: []string{"e1"}},
		tally{
			projects:     []string{"ProjectAlpha"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10"},
			uniqueQuotes: []string{"q1"},
			weeks:        []string{"2026-W46"},
		},
	)
	snap.GateCases["single_scene_user_owned_contract"] = gate(
		&Pattern{Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"e1"}},
		tally{
			projects:     []string{"ProjectAlpha"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10"},
			uniqueQuotes: []string{"q1"},
			weeks:        []string{"2026-W46"},
			hasUserOwned: true,
		},
	)
	snap.GateCases["single_scene_user_owned_principle"] = gate(
		&Pattern{Facet: string(entry.Judgement), Kind: KindPrinciple, Text: "Pilot first", DefaultContrast: "Ship all at once", EvidenceIDs: []string{"e1"}},
		tally{
			projects:     []string{"ProjectAlpha"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10", "u2@2026-11-11"},
			uniqueQuotes: []string{"q1", "q2"},
			weeks:        []string{"2026-W46"},
			hasUserOwned: true,
		},
	)
	snap.GateCases["cross_scene_contract"] = gate(
		&Pattern{Facet: string(entry.Interaction), Kind: KindContract, EvidenceIDs: []string{"e1", "e2"}},
		tally{
			projects:     []string{"ProjectAlpha", "ProjectBeta"},
			groups:       []string{"chat"},
			sources:      []string{"u1@2026-11-10", "u2@2026-11-20"},
			uniqueQuotes: []string{"q1", "q2"},
			weeks:        []string{"2026-W46", "2026-W47"},
		},
	)

	// 2. Weekly overview pass over synthetic state with pre-existing patterns.
	{
		j1 := action("j1", entry.Judgement, "ProjectAlpha", entry.SrcAssistant, "2026-11-12", "pilot before rollout")
		j2 := action("j2", entry.Judgement, "ProjectAlpha", entry.SrcAsk, "2026-11-15", "test narrow scope first")
		j3 := action("j3", entry.Judgement, "ProjectBeta", entry.SrcAssistant, "2026-11-25", "canary before full deploy")
		j4 := action("j4", entry.Judgement, "ProjectBeta", entry.SrcChat, "2026-12-01", "skip pilot during outage")
		j4.Situation = "Choosing rollout scope for a system change"
		j4.Choice = "Ship immediately without pilot"

		i1 := action("i1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-14", "show rollback risks before shared config edits")
		i1.Count = 4
		i1.Leverage = &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}
		i2 := action("i2", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-28", "list rollback steps prior to config edits")
		i2.Count = 4
		i2.Leverage = &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}

		st := state(j1, j2, j3, j4, i1, i2)
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		s.Patterns["ov:exist-p"] = &Pattern{
			ID: "ov:exist-p", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core,
			Text: "Original principle wording before weekly run", Situation: "Rollout scope", Choice: "Start small",
			DefaultContrast: "Roll out directly", EvidenceIDs: []string{"j1", "j2"}, Created: "2026-11-20T00:00:00Z",
		}
		s.Patterns["ov:exist-c"] = &Pattern{
			ID: "ov:exist-c", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
			Text: "Original contract wording before weekly run", Situation: "Config edits", Choice: "List risks",
			EvidenceIDs: []string{"i1"}, Created: "2026-11-20T00:00:00Z",
		}
		r := &Runner{M: overviewBaselineStubModel{}, Lang: "en", Now: func() time.Time { return fixedNow }}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("Weekly: %v", err)
		}
		snap.WeeklyPatterns = sortedBaselinePatterns(s)
		snap.WeeklyCounts = run.Counts
	}

	// 3. Monthly overview pass: merge + drift retire + 90-day era-close.
	{
		e1 := action("m1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize risks first")
		e2 := action("m2", entry.Interaction, "ProjectBeta", entry.SrcAsk, "2026-11-18", "state risks up front")
		e3 := action("m3", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-20", "water the herbs at noon")
		eOld := action("mold", entry.Judgement, "ProjectLegacy", entry.SrcAssistant, "2026-07-01", "legacy project convention")
		eOld2 := action("mold2", entry.Judgement, "ProjectLegacy", entry.SrcAsk, "2026-07-10", "legacy project check")
		eOld3 := action("mold3", entry.Judgement, "ProjectLegacy", entry.SrcChat, "2026-07-15", "legacy project review")

		st := state(e1, e2, e3, eOld, eOld2, eOld3)
		s := newState()
		s.Patterns["ov:m-keep"] = &Pattern{
			ID: "ov:m-keep", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
			Text: "Summarize risks before edits", EvidenceIDs: []string{"m1", "m2"}, Created: "2026-11-01T00:00:00Z",
		}
		s.Patterns["ov:m-dup"] = &Pattern{
			ID: "ov:m-dup", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
			Text: "State risks up front before edits", EvidenceIDs: []string{"m2", "m3"}, Created: "2026-11-05T00:00:00Z",
		}
		s.Patterns["ov:m-era"] = &Pattern{
			ID: "ov:m-era", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core,
			Text: "Follow legacy project convention", DefaultContrast: "Ignore convention",
			EvidenceIDs: []string{"mold", "mold2", "mold3"}, LastEvidence: "2026-07-15", Created: "2026-07-20T00:00:00Z",
		}
		r := &Runner{M: overviewBaselineStubModel{}, Lang: "en", Now: func() time.Time { return fixedNow }}
		run, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
		if err != nil {
			t.Fatalf("Monthly: %v", err)
		}
		snap.MonthlyPatterns = sortedBaselinePatterns(s)
		snap.MonthlyCounts = run.Counts
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareBaselineGolden(t, "overview", filepath.Join("testdata", "applicability_merge_overview_baseline.json"), got)
}
