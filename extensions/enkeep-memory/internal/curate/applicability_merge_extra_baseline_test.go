package curate

// Extended pre-change baseline recording test for internal/curate (recorded on
// unmodified origin/main). Covers abstract lift (both new and extended),
// class-level Merge, consolidate.afterWrong, consolidate.newClass, and
// classNeedsRecount + settleSubset. Synthetic English fixtures only, zero real
// model calls.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type curateExtraAbstractStubModel struct{}

func (curateExtraAbstractStubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	switch r.Step {
	case "abstract":
		var in absInput
		_ = json.Unmarshal([]byte(r.User), &in)
		sort.Slice(in.Classes, func(i, j int) bool { return in.Classes[i].ID < in.Classes[j].ID })
		sort.Slice(in.Abstracts, func(i, j int) bool { return in.Abstracts[i].ID < in.Abstracts[j].ID })
		if len(in.Classes) < 4 || len(in.Abstracts) < 1 {
			return model.Response{Text: `{"abstracts":[]}`, Model: "stub-extra-baseline"}, nil
		}
		props := []absProposal{
			{
				Text:    "Validate assumptions with small reversible pilots before broad changes",
				Default: "Roll out broad changes directly without a small pilot",
				Situations: []absSituation{
					{Name: "release_planning", Members: []string{in.Classes[0].ID, in.Classes[1].ID}},
					{Name: "config_updates", Members: []string{in.Classes[2].ID}},
				},
				Exception: "Emergency security patches bypass staged pilots",
				Reason:    "synthetic abstract lift",
			},
			{
				Extends: in.Abstracts[0].ID,
				Text:    in.Abstracts[0].Text,
				Default: in.Abstracts[0].Default,
				Situations: []absSituation{
					{Name: "release_planning", Members: []string{in.Classes[0].ID, in.Classes[1].ID}},
					{Name: "deploy_checks", Members: []string{in.Classes[3].ID}},
				},
				Reason: "synthetic abstract extend",
			},
		}
		b, _ := json.Marshal(absOutput{Abstracts: props})
		return model.Response{Text: string(b), Model: "stub-extra-baseline"}, nil
	case "review":
		var in reviewInput
		_ = json.Unmarshal([]byte(r.User), &in)
		out := reviewOutput{}
		f := false
		for _, it := range in.Items {
			out.Answers = append(out.Answers, reviewAnswer{ID: it.ID, Anyone: &f, Reason: "distinct preference"})
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-extra-baseline"}, nil
	default:
		return model.Response{Text: `{}`, Model: "stub-extra-baseline"}, nil
	}
}

type curateExtraBaselineSnapshot struct {
	AbstractCounts    map[string]int    `json:"abstract_counts"`
	AbstractEntries   []weeklyEntrySnap `json:"abstract_entries"`
	ClassMergeEntries []weeklyEntrySnap `json:"class_merge_entries"`
	AfterWrongCounts  map[string]int    `json:"after_wrong_counts"`
	AfterWrongEntries []weeklyEntrySnap `json:"after_wrong_entries"`
	NewClassCounts    map[string]int    `json:"new_class_counts"`
	NewClassEntries   []weeklyEntrySnap `json:"new_class_entries"`
	NeedsRecountPre   bool              `json:"needs_recount_pre"`
	NeedsRecountPost  bool              `json:"needs_recount_post"`
	SettleSubsetCnts  map[string]int    `json:"settle_subset_counts"`
	SettleSubsetEntry weeklyEntrySnap   `json:"settle_subset_entry"`
}

func snapAllCurateEntries(st *store.State) []weeklyEntrySnap {
	ids := make([]string, 0, len(st.Entries))
	for id := range st.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]weeklyEntrySnap, 0, len(ids))
	for _, id := range ids {
		e := st.Entries[id]
		out = append(out, weeklyEntrySnap{
			ID: e.ID, Grain: e.Grain, Facet: e.Facet, Text: e.Text, Situation: e.Situation,
			Exception: e.Exception, Status: e.Status, Parent: e.Parent, Members: e.Members,
			MergedInto: e.MergedInto, Scopes: e.Scopes, ScopeDefaulted: e.ScopeDefaulted,
			Impact: e.Impact, Leverage: e.Leverage, Flags: e.Flags,
		})
	}
	return out
}

func compareExtraCurateGolden(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
	}
}

func TestApplicabilityMergeCurateExtraBaselineGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var snap curateExtraBaselineSnapshot

	// 1. Abstract lift: both abstract_new and abstract_extended passing AbstractGate.
	{
		c, _ := newCurator(t, curateExtraAbstractStubModel{}, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-20", "2026-11-22", "2026-12-01", "2026-12-02", "2026-12-06"}

		c.St.S.Entries["cls-j1"] = &entry.Entry{
			ID: "cls-j1", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Run a narrow pilot before full rollout", Situation: "Release planning", Choice: "Start with a pilot",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "Run a narrow pilot first"}},
		}
		c.St.S.Entries["cls-j2"] = &entry.Entry{
			ID: "cls-j2", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Verify staging telemetry before wide deployment", Situation: "Release verification", Choice: "Check staging metrics",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Check staging metrics first"}},
		}
		c.St.S.Entries["cls-j3"] = &entry.Entry{
			ID: "cls-j3", Facet: entry.Judgement, Grain: entry.Class, Type: "config",
			Text: "Stage configuration changes on one node first", Situation: "Config updates", Choice: "Canary one node",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
			ActiveDays: []string{"2026-11-20", "2026-12-01"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Canary one node first"}},
		}
		c.St.S.Entries["cls-j4"] = &entry.Entry{
			ID: "cls-j4", Facet: entry.Judgement, Grain: entry.Class, Type: "deploy",
			Text: "Verify rollback checklist before production rollout", Situation: "Production deploy", Choice: "Confirm rollback steps",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-22", Last: "2026-12-02",
			ActiveDays: []string{"2026-11-22", "2026-12-02"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true, OriginVersion: "daily/21@rules/5",
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j4", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", Quote: "Confirm rollback steps first"}},
		}
		c.St.S.Entries["abs-ext"] = &entry.Entry{
			ID: "abs-ext", Facet: entry.Judgement, Grain: entry.Abstract,
			Text: "Prefer reversible validation steps before broad rollout", Default: "Apply changes everywhere immediately",
			Situations: []string{"release_planning"}, Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"cls-j1"}, First: "2026-11-10", Last: "2026-11-20",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}

		run := &store.Run{ID: "weekly-abs-extra", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
		if err := c.runLiftAbstracts(context.Background(), curateExtraAbstractStubModel{}, "2026-12-06", run, nil, false); err != nil {
			t.Fatalf("runLiftAbstracts: %v", err)
		}
		if run.Counts["abstract_new"] < 1 || run.Counts["abstract_extended"] < 1 {
			t.Fatalf("expected abstract_new>=1 and abstract_extended>=1, got %+v", run.Counts)
		}
		snap.AbstractCounts = run.Counts
		snap.AbstractEntries = snapAllCurateEntries(c.St.S)
	}

	// 2. Class-level Curator.Merge (with members, counters, scopes, and parent abstract rewrite).
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		c.St.S.Entries["act-m1"] = &entry.Entry{
			ID: "act-m1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Show diff summary first in alpha", Status: entry.Stable, Origin: entry.Behavior,
			Parent: "cls-into", First: "2026-11-10", Last: "2026-11-10", Count: 1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Show diff summary first"}},
		}
		c.St.S.Entries["act-m2"] = &entry.Entry{
			ID: "act-m2", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Show diff summary first general", Status: entry.Stable, Origin: entry.Behavior,
			Parent: "cls-from", First: "2026-11-15", Last: "2026-11-15", Count: 1,
			OriginVersion: "daily/21@rules/5",
			Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm2", Day: "2026-11-15", Who: entry.WhoSelf, Role: "user", Quote: "Show diff summary first"}},
		}
		c.St.S.Entries["act-cnt"] = &entry.Entry{
			ID: "act-cnt", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Skipped diff summary once", Status: entry.Candidate, Origin: entry.Behavior,
			First: "2026-11-16", Last: "2026-11-16", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cmc", Day: "2026-11-16", Who: entry.WhoSelf, Role: "user", Quote: "Skip summary here"}},
		}
		c.St.S.Entries["cls-into"] = &entry.Entry{
			ID: "cls-into", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
			Text: "Show diff summary before edits", Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"act-m1"}, First: "2026-11-10", Last: "2026-11-10", Count: 1,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}
		c.St.S.Entries["cls-from"] = &entry.Entry{
			ID: "cls-from", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
			Text: "Present diff summary before edits", Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"act-m2"}, Counters: []string{"act-cnt"}, First: "2026-11-15", Last: "2026-11-15", Count: 1,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		}
		c.St.S.Entries["abs-ref"] = &entry.Entry{
			ID: "abs-ref", Facet: entry.Interaction, Grain: entry.Abstract,
			Text: "Always explain changes before applying", Default: "Apply edits silently",
			Status: entry.Stable, Origin: entry.Behavior, Members: []string{"cls-from"},
			First: "2026-11-15", Last: "2026-11-15",
		}
		if err := c.Merge("cls-from", "cls-into", "class baseline merge", "run-cls-merge"); err != nil {
			t.Fatalf("class Merge: %v", err)
		}
		snap.ClassMergeEntries = snapAllCurateEntries(c.St.S)
	}

	// 3. consolidate.afterWrong and consolidate.newClass.
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		wrongCls := &entry.Entry{
			ID: "cls-wrong", Facet: entry.Interaction, Grain: entry.Class, Type: "style",
			Text: "Use verbose status logs", Status: entry.Candidate, Origin: entry.Behavior,
			Verdicts: []entry.Verdict{{Mark: ActWrong, At: "2026-11-10T00:00:00Z", By: "user"}},
		}
		actAfter := &entry.Entry{
			ID: "act-after", Facet: entry.Interaction, Grain: entry.Action, Type: "style",
			Text: "Label the tomato seedlings by row", Status: entry.Candidate, Origin: entry.Behavior,
			First: "2026-12-01", Last: "2026-12-01", Count: 1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/aw1", Day: "2026-12-01", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Label the tomato seedlings by row"}},
		}
		c.St.S.Entries[wrongCls.ID] = wrongCls
		c.St.S.Entries[actAfter.ID] = actAfter
		runAW := &store.Run{ID: "run-aw", Counts: map[string]int{}}
		c.afterWrong(actAfter, wrongCls, runAW)
		snap.AfterWrongCounts = runAW.Counts
		snap.AfterWrongEntries = snapAllCurateEntries(c.St.S)
	}
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		actNew := &entry.Entry{
			ID: "act-new", Facet: entry.Workflow, Grain: entry.Action, Type: "checks",
			Text: "Run verification before deploy", Situation: "Before deploying", Choice: "Verify first",
			Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			First: "2026-12-01", Last: "2026-12-01", Count: 1,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/nc1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Run verification before deploy"}},
		}
		c.St.S.Entries[actNew.ID] = actNew
		runNC := &store.Run{ID: "run-nc", Counts: map[string]int{}}
		byKey := map[string]string{}
		c.newClass(actNew, &consNew{
			Key:       "k-checks",
			Type:      "checks",
			Text:      "Run verification checks before deploying",
			Situation: "Before deploying",
			Choice:    "Verify first",
		}, byKey, runNC)
		snap.NewClassCounts = runNC.Counts
		snap.NewClassEntries = snapAllCurateEntries(c.St.S)
	}

	// 4. classNeedsRecount + settleSubset.
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-20", "2026-12-01", "2026-12-06"}
		c.St.S.Entries["act-r1"] = &entry.Entry{
			ID: "act-r1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Attach rollback plan step 1", Status: entry.Candidate, Origin: entry.Behavior,
			Parent: "cls-rec", First: "2026-11-10", Last: "2026-11-10", Count: 1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/sr1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback plan"}},
		}
		c.St.S.Entries["act-r2"] = &entry.Entry{
			ID: "act-r2", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Attach rollback plan step 2", Status: entry.Candidate, Origin: entry.Behavior,
			Parent: "cls-rec", First: "2026-11-20", Last: "2026-11-20", Count: 1,
			OriginVersion: "daily/21@rules/5",
			Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/sr2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback plan"}},
		}
		clsRec := &entry.Entry{
			ID: "cls-rec", Facet: entry.Interaction, Grain: entry.Class, Type: "rollback",
			Text: "Attach rollback plan before edits", Status: entry.Candidate, Origin: entry.Behavior,
			Members: []string{"act-r1", "act-r2"}, First: "2026-11-10", Last: "2026-11-10", Count: 1,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}
		c.St.S.Entries[clsRec.ID] = clsRec

		snap.NeedsRecountPre = classNeedsRecount(c.St.S, clsRec, tally(c.St.S, clsRec))
		runSS := &store.Run{ID: "run-ss", Counts: map[string]int{}}
		c.settleSubset("2026-12-06", runSS, map[string]bool{clsRec.ID: true})
		got := c.St.S.Entries[clsRec.ID]
		snap.NeedsRecountPost = classNeedsRecount(c.St.S, got, tally(c.St.S, got))
		snap.SettleSubsetCnts = runSS.Counts
		snap.SettleSubsetEntry = weeklyEntrySnap{
			ID: got.ID, Grain: got.Grain, Facet: got.Facet, Text: got.Text, Status: got.Status,
			Members: got.Members, Scopes: got.Scopes, ScopeDefaulted: got.ScopeDefaulted,
			Impact: got.Impact, Flags: got.Flags,
		}
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareExtraCurateGolden(t, "CURATE_EXTRA", filepath.Join("testdata", "applicability_merge_curate_extra_baseline.json"), got)
}
