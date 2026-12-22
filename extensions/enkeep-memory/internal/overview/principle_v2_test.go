package overview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are strictly fictional (gardening, baking club,
// community library, trail hiking, and bicycle repair).

var pv2Now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func pv2UserAction(id string, f entry.Facet, project, src, day, text, situation, choice, quote string) *entry.Entry {
	e := &entry.Entry{
		ID:        id,
		Facet:     f,
		Grain:     entry.Action,
		Text:      text,
		Situation: situation,
		Choice:    choice,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Tagged:    true,
		First:     day,
		Last:      day,
		Count:     1,
		Evidence: []entry.Evidence{{
			Source: src,
			Ref:    "chats/" + id,
			Day:    day,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  quote,
		}},
	}
	if project != "" {
		e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: project}}
	}
	return e
}

func pv2Rule(id string, f entry.Facet, project, src, day, text, quote string, hard bool) *entry.Entry {
	e := &entry.Entry{
		ID:     id,
		Facet:  f,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   text,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Tagged: true,
		First:  day,
		Last:   day,
		Count:  4,
		Leverage: &entry.Leverage{
			Reach:   entry.ReachCrossProject,
			Horizon: entry.HorizonLasting,
		},
		Evidence: []entry.Evidence{{
			Source: src,
			Ref:    "chats/" + id,
			Day:    day,
			Who:    entry.WhoSelf,
			Role:   "user",
			Quote:  quote,
		}},
	}
	if hard {
		e.Origin = entry.SelfReport
	}
	if project != "" {
		e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: project}}
	}
	return e
}

type pv2RecordedCall struct {
	Step   string
	System string
	Schema []byte
	User   string
}

type pv2StubModel struct {
	calls   []pv2RecordedCall
	handler func(ctx context.Context, r model.Request) (model.Response, error)
}

func (m *pv2StubModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.calls = append(m.calls, pv2RecordedCall{
		Step:   r.Step,
		System: r.System,
		Schema: slices.Clone(r.Schema),
		User:   r.User,
	})
	if m.handler != nil {
		return m.handler(ctx, r)
	}
	return model.Response{Text: `{}`}, nil
}

func pv2MustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func pv2WeeklyFixture() *store.State {
	j1 := pv2UserAction("g1", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-11-18",
		"Test liquid nutrient on two tomato pots first",
		"Trying an untested liquid fertilizer blend on potted herbs",
		"Treat two pots first",
		"Let us test the new tomato nutrient on just two pots before watering the whole balcony.")
	j2 := pv2UserAction("g2", entry.Judgement, "BakingClub", entry.SrcAsk, "2026-11-24",
		"Bake half a sourdough tray before club open house",
		"Adjusting oven temperature for a shared bake sale",
		"Run a half-tray trial",
		"Bake half a tray first so we do not ruin twenty loaves if the crust browns too fast.")
	j3 := pv2UserAction("g3", entry.Judgement, "CommunityLibrary", entry.SrcChat, "2026-12-02",
		"Relabel one bookshelf before reindexing the reading room",
		"Changing shelf numbering across community library stacks",
		"Pilot one shelf first",
		"Try the new color sticker scheme on a single fiction shelf before touching the rest of the room.")
	jc := pv2UserAction("gc1", entry.Judgement, "CommunityLibrary", entry.SrcAssistant, "2026-12-03",
		"Swap paper bookmark colors all at once",
		"Replacing cheap removable paper bookmarks",
		"Replace all bookmarks immediately",
		"Swapping bookmark colors is trivial to undo, skip the pilot and replace them all right now.")

	i1 := pv2Rule("r1", entry.Interaction, "MapleGreenhouse", entry.SrcAssistant, "2026-11-19",
		"In MapleGreenhouse, list current soil moisture numbers before proposing a watering change",
		"When we talk about MapleGreenhouse, show the moisture reading first before suggesting more water.", false)
	i2 := pv2Rule("r2", entry.Interaction, "MapleGreenhouse", entry.SrcAsk, "2026-12-01",
		"In MapleGreenhouse, state the humidity sensor reading before adjusting vents",
		"Always give the MapleGreenhouse moisture and humidity reading before suggesting adjustments.", false)
	i3 := pv2Rule("r3", entry.Interaction, "BakingClub", entry.SrcAssistant, "2026-12-02",
		"Prefer small reversible trials over bulk switches when rework is expensive",
		"Whenever changing a whole batch is costly to undo, start with a small sample first.", false)

	st := state(j1, j2, j3, jc, i1, i2, i3)
	st.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "proj-tomato", Name: "BalconyTomatoes"},
			{ID: "proj-bake", Name: "BakingClub"},
			{ID: "proj-lib", Name: "CommunityLibrary"},
			{ID: "proj-maple", Name: "MapleGreenhouse"},
			{ID: "proj-cedar", Name: "CedarWorkshop"},
		},
	}
	return st
}

func pv2DualModeHandler(_ context.Context, r model.Request) (model.Response, error) {
	switch r.Step {
	case "overview_profile_core":
		return model.Response{Text: `{"patterns":[]}`}, nil
	case "overview_synth":
		var in synthInput
		_ = json.Unmarshal([]byte(r.User), &in)
		if r.System == synthV2Prompt {
			var members []string
			contrastRef := ""
			for _, it := range in.Items {
				if strings.Contains(it.Text, "bookmark") {
					contrastRef = it.ID
					continue
				}
				members = append(members, it.ID)
			}
			if len(members) > 0 {
				return model.Response{Text: pv2MustJSON(synthOutputV2{Patterns: []synthProposalV2{{
					Text:             "For high-rework batch changes with uncertain outcomes, run a minimal reversible sample first; skip trials for trivial instant-undo tweaks",
					Situation:        "High-rework batch changes with uncertain outcomes",
					Choice:           "Run a minimal reversible sample before full rollout",
					Rejected:         "Apply the change to the entire batch immediately",
					Exception:        "Skip trials when the adjustment is trivial and immediately reversible",
					ContrastQuoteRef: contrastRef,
					Dimension:        "decision",
					DefaultContrast:  "Apply the change across all items once the plan looks reasonable",
					Members:          members,
					Reason:           "gardening, baking, and library observations share reversible-pilot methodology",
				}}})}, nil
			}
			return model.Response{Text: `{"patterns":[]}`}, nil
		}
		var ids []string
		for _, it := range in.Items {
			if !strings.Contains(it.Text, "bookmark") {
				ids = append(ids, it.ID)
			}
		}
		if len(ids) > 0 {
			return model.Response{Text: pv2MustJSON(synthOutput{Patterns: []synthProposal{{
				Text:            "Pilot batch changes on a small subset first",
				Situation:       "Batch changes",
				Choice:          "Pilot first",
				DefaultContrast: "Apply to everything at once",
				Members:         ids,
				Reason:          "repeated pilot choice",
			}}})}, nil
		}
		return model.Response{Text: `{"patterns":[]}`}, nil
	case "overview_contracts":
		var in contractInput
		_ = json.Unmarshal([]byte(r.User), &in)
		var mapleIDs, princIDs []string
		for _, rl := range in.Rules {
			if strings.Contains(rl.Text, "MapleGreenhouse") {
				mapleIDs = append(mapleIDs, rl.ID)
			} else {
				princIDs = append(princIDs, rl.ID)
			}
		}
		if r.System == contractsV2Prompt {
			out := contractOutputV2{}
			if len(mapleIDs) > 0 {
				out.Contracts = append(out.Contracts, contractProposal{
					Rules:     mapleIDs,
					Polarity:  PolarityCheck,
					Text:      "In MapleGreenhouse, state current soil moisture or humidity readings before proposing adjustments",
					Situation: "Proposing watering or vent changes in MapleGreenhouse",
					Choice:    "Report sensor readings first",
					Reason:    "shared MapleGreenhouse check rule",
				})
			}
			if len(princIDs) > 0 {
				out.PrincipleCandidates = append(out.PrincipleCandidates, contractPrincipleCandidateProposal{
					Rules:  princIDs,
					Reason: "cross-domain methodology heuristic belongs in principle lane",
				})
			}
			return model.Response{Text: pv2MustJSON(out)}, nil
		}
		var allIDs []string
		for _, rl := range in.Rules {
			allIDs = append(allIDs, rl.ID)
		}
		if len(allIDs) > 0 {
			return model.Response{Text: pv2MustJSON(contractOutput{Contracts: []contractProposal{{
				Rules:     allIDs,
				Polarity:  PolarityCheck,
				Text:      "Check readings before adjustments",
				Situation: "Adjustments",
				Choice:    "Check first",
				Reason:    "legacy contract",
			}}})}, nil
		}
		return model.Response{Text: `{"contracts":[]}`}, nil
	case "overview_counter":
		var in counterInput
		_ = json.Unmarshal([]byte(r.User), &in)
		var out counterOutput
		for _, p := range in.Patterns {
			out.Verdicts = append(out.Verdicts, counterVerdict{ID: p.ID, Counters: []string{}, Reason: "none"})
		}
		return model.Response{Text: pv2MustJSON(out)}, nil
	case "overview_reconcile":
		return model.Response{Text: `{"merges":[],"tensions":[],"reclassify":[]}`}, nil
	case "overview_merge":
		return model.Response{Text: `{"groups":[]}`}, nil
	default:
		return model.Response{Text: `{}`}, nil
	}
}

func TestOverviewPrincipleV2OffByteIdentical(t *testing.T) {
	t.Setenv(OverviewPrincipleV2Env, "")

	runOnce := func(mode, dir string) (weeklyState, weeklyRun, monthlyState, monthlyRun []byte, calls []pv2RecordedCall) {
		st := pv2WeeklyFixture()
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		stub := &pv2StubModel{handler: pv2DualModeHandler}
		r := &Runner{
			M:                   stub,
			Lang:                "en",
			Now:                 func() time.Time { return pv2Now },
			OverviewPrincipleV2: mode,
			StateDir:            dir,
		}
		wRun, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("Weekly(%q): %v", mode, err)
		}
		weeklyState, _ = json.Marshal(s)
		weeklyRun, _ = json.Marshal(wRun)

		// Add a second principle in the same facet so Monthly exercises mergePrompt too.
		s.Patterns["ov:extra-m"] = &Pattern{
			ID: "ov:extra-m", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core,
			Text: "Start with small trials before bulk gardening edits", Situation: "Gardening edits", Choice: "Trial first",
			DefaultContrast: "Edit everything", EvidenceIDs: []string{"g1", "g2", "g3"}, Created: "2026-11-20T00:00:00Z",
		}
		mRun, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
		if err != nil {
			t.Fatalf("Monthly(%q): %v", mode, err)
		}
		monthlyState, _ = json.Marshal(s)
		monthlyRun, _ = json.Marshal(mRun)
		return weeklyState, weeklyRun, monthlyState, monthlyRun, stub.calls
	}

	dirUnset := t.TempDir()
	dirOff := t.TempDir()
	ws1, wr1, ms1, mr1, calls1 := runOnce("", dirUnset)
	ws2, wr2, ms2, mr2, calls2 := runOnce(OverviewPrincipleV2Off, dirOff)

	if !bytes.Equal(ws1, ws2) {
		t.Fatalf("weekly state differs between unset and off")
	}
	if !bytes.Equal(wr1, wr2) {
		t.Fatalf("weekly run differs between unset and off")
	}
	if !bytes.Equal(ms1, ms2) {
		t.Fatalf("monthly state differs between unset and off")
	}
	if !bytes.Equal(mr1, mr2) {
		t.Fatalf("monthly run differs between unset and off")
	}
	if len(calls1) != len(calls2) || len(calls1) == 0 {
		t.Fatalf("call count mismatch: unset=%d off=%d", len(calls1), len(calls2))
	}

	seenSteps := map[string]bool{}
	for i := range calls1 {
		seenSteps[calls1[i].Step] = true
		if calls1[i].Step != calls2[i].Step || calls1[i].System != calls2[i].System || !bytes.Equal(calls1[i].Schema, calls2[i].Schema) {
			t.Fatalf("call %d prompt/schema mismatch between unset and off: %s vs %s", i, calls1[i].Step, calls2[i].Step)
		}
		switch calls1[i].Step {
		case "overview_synth":
			if calls1[i].System != synthPrompt || !bytes.Equal(calls1[i].Schema, synthSchema) {
				t.Fatalf("off mode did not send byte-identical legacy synth prompt/schema")
			}
		case "overview_contracts":
			if calls1[i].System != contractsPrompt || !bytes.Equal(calls1[i].Schema, contractsSchema) {
				t.Fatalf("off mode did not send byte-identical legacy contracts prompt/schema")
			}
		case "overview_reconcile":
			if calls1[i].System != reconcilePrompt || !bytes.Equal(calls1[i].Schema, reconcileSchema) {
				t.Fatalf("off mode did not send byte-identical legacy reconcile prompt/schema")
			}
		case "overview_merge":
			if calls1[i].System != mergePrompt || !bytes.Equal(calls1[i].Schema, mergeSchema) {
				t.Fatalf("off mode did not send byte-identical legacy merge prompt/schema")
			}
		}
	}
	for _, wantStep := range []string{"overview_synth", "overview_contracts", "overview_reconcile", "overview_merge"} {
		if !seenSteps[wantStep] {
			t.Fatalf("expected off-mode test to cover step %q, saw %v", wantStep, seenSteps)
		}
	}
	if _, err := os.Stat(filepath.Join(dirOff, PrincipleV2ShadowFile)); !os.IsNotExist(err) {
		t.Fatalf("off mode must not create %s (err=%v)", PrincipleV2ShadowFile, err)
	}
	if _, err := os.Stat(filepath.Join(dirOff, PrincipleV2ReviewFile)); !os.IsNotExist(err) {
		t.Fatalf("off mode must not create %s (err=%v)", PrincipleV2ReviewFile, err)
	}
}

func TestOverviewPrincipleV2ConfigInvalidFallsBackToOffAndReports(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		env  string
	}{
		{name: "config_on", cfg: "on"},
		{name: "config_bogus", cfg: "bogus"},
		{name: "env_on", cfg: OverviewPrincipleV2Shadow, env: "on"},
		{name: "env_bogus", cfg: OverviewPrincipleV2Shadow, env: "unexpected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(OverviewPrincipleV2Env, tc.env)
			st := pv2WeeklyFixture()
			s := newState()
			s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
			dir := t.TempDir()
			var logs []string
			stub := &pv2StubModel{handler: pv2DualModeHandler}
			r := &Runner{
				M:                   stub,
				Lang:                "en",
				Now:                 func() time.Time { return pv2Now },
				Logf:                func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) },
				OverviewPrincipleV2: tc.cfg,
				StateDir:            dir,
			}
			run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
			if err != nil {
				t.Fatalf("Weekly: %v", err)
			}
			// Must fall back to off (never fold to shadow): no v2 prompts sent, no shadow file written.
			for _, c := range stub.calls {
				if c.System == synthV2Prompt || c.System == contractsV2Prompt || c.System == reconcileV2Prompt || c.System == mergeV2Prompt {
					t.Fatalf("invalid config %s must fall back to off, but ran v2 prompt on %s", tc.name, c.Step)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, PrincipleV2ShadowFile)); !os.IsNotExist(err) {
				t.Fatalf("invalid config %s must not write %s", tc.name, PrincipleV2ShadowFile)
			}
			if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "config error") }) {
				t.Fatalf("expected config error log for %s, got %v", tc.name, logs)
			}
			if !slices.ContainsFunc(run.Notes, func(n string) bool { return strings.Contains(n, "overview_principle_v2") }) {
				t.Fatalf("expected config error note on run for %s, got %v", tc.name, run.Notes)
			}
		})
	}
}

func TestOverviewPrincipleV2ShadowLeavesLiveStateUntouchedAndContentFreeJSONL(t *testing.T) {
	t.Setenv(OverviewPrincipleV2Env, "")
	const sentinelQuote = "SECRET_GARDEN_SENTINEL_QUOTE_991"

	buildState := func() (*store.State, *State) {
		st := pv2WeeklyFixture()
		st.Entries["g1"].Evidence[0].Quote = sentinelQuote + " test two tomato pots"
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		s.Holdouts = []Holdout{
			{Week: "2026-W48", N: 10, Hits: map[string]int{ArmOverview: 7, ArmScatter: 6, ArmNone: 5}},
			{Week: "2026-W49", N: 10, Hits: map[string]int{ArmOverview: 7, ArmScatter: 7, ArmNone: 5}},
		}
		return st, s
	}

	stOff, sOff := buildState()
	rOff := &Runner{M: &pv2StubModel{handler: pv2DualModeHandler}, Lang: "en", Now: func() time.Time { return pv2Now }, OverviewPrincipleV2: OverviewPrincipleV2Off}
	if _, err := rOff.Weekly(context.Background(), stOff, sOff, "2026-W49", ""); err != nil {
		t.Fatalf("Weekly(off): %v", err)
	}
	if _, err := rOff.Monthly(context.Background(), stOff, sOff, "2026-11", "2026-12-01"); err != nil {
		t.Fatalf("Monthly(off): %v", err)
	}

	dir := t.TempDir()
	stSh, sSh := buildState()
	rSh := &Runner{M: &pv2StubModel{handler: pv2DualModeHandler}, Lang: "en", Now: func() time.Time { return pv2Now }, OverviewPrincipleV2: OverviewPrincipleV2Shadow, StateDir: dir}
	if _, err := rSh.Weekly(context.Background(), stSh, sSh, "2026-W49", ""); err != nil {
		t.Fatalf("Weekly(shadow): %v", err)
	}
	if _, err := rSh.Monthly(context.Background(), stSh, sSh, "2026-11", "2026-12-01"); err != nil {
		t.Fatalf("Monthly(shadow): %v", err)
	}

	offBytes, _ := json.Marshal(sOff)
	shBytes, _ := json.Marshal(sSh)
	if !bytes.Equal(offBytes, shBytes) {
		t.Fatalf("shadow mode mutated live overview.State:\noff=%s\nshadow=%s", offBytes, shBytes)
	}

	path := filepath.Join(dir, PrincipleV2ShadowFile)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", PrincipleV2ShadowFile, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("shadow file perm = %o, want 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shadow file: %v", err)
	}
	rawText := string(raw)
	for _, forbidden := range []string{sentinelQuote, "tomato", "MapleGreenhouse", "bookmark", "sourdough"} {
		if strings.Contains(rawText, forbidden) {
			t.Fatalf("shadow JSONL leaked content %q:\n%s", forbidden, rawText)
		}
	}
	lines := strings.Split(strings.TrimSpace(rawText), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 shadow lines (weekly + monthly), got %d", len(lines))
	}
	var weeklySnap, monthlySnap PrincipleV2ShadowSnapshot
	if err := json.Unmarshal([]byte(lines[0]), &weeklySnap); err != nil {
		t.Fatalf("unmarshal weekly shadow snap: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &monthlySnap); err != nil {
		t.Fatalf("unmarshal monthly shadow snap: %v", err)
	}
	if weeklySnap.PromptVersion != PrincipleV2PromptVersion || weeklySnap.Mode != OverviewPrincipleV2Shadow || weeklySnap.Status != "ok" {
		t.Fatalf("unexpected weekly shadow header: %+v", weeklySnap)
	}
	if weeklySnap.Pass != "overview_weekly" || monthlySnap.Pass != "overview_monthly" {
		t.Fatalf("unexpected shadow pass names: %q, %q", weeklySnap.Pass, monthlySnap.Pass)
	}
	if weeklySnap.HoldoutReading.ConsecutiveWeeks != 2 || weeklySnap.HoldoutReading.CumulativeHardQuestions != 20 {
		t.Fatalf("expected read-only holdout reading with 2 weeks and 20 questions, got %+v", weeklySnap.HoldoutReading)
	}
	if len(weeklySnap.PrincipleUsedIDs) == 0 || len(weeklySnap.ContractUsedIDs) == 0 {
		t.Fatalf("expected non-empty principle and contract IDs in weekly shadow snap: %+v", weeklySnap)
	}
	if !slices.Equal(weeklySnap.PrincipleCandidateHintEntryIDs, []string{"r3"}) {
		t.Fatalf("expected routed principle candidate hint [r3], got %v", weeklySnap.PrincipleCandidateHintEntryIDs)
	}

	// Verify local-only review file pairs methodology with member quote IDs and counter-example quote IDs.
	revPath := filepath.Join(dir, PrincipleV2ReviewFile)
	revFI, err := os.Stat(revPath)
	if err != nil {
		t.Fatalf("stat %s: %v", PrincipleV2ReviewFile, err)
	}
	if perm := revFI.Mode().Perm(); perm != 0o600 {
		t.Fatalf("review file perm = %o, want 0600", perm)
	}
	revRaw, err := os.ReadFile(revPath)
	if err != nil {
		t.Fatalf("read review file: %v", err)
	}
	revLines := strings.Split(strings.TrimSpace(string(revRaw)), "\n")
	if len(revLines) < 1 {
		t.Fatalf("expected at least 1 review record, got 0")
	}
	var revRec PrincipleV2ReviewRecord
	if err := json.Unmarshal([]byte(revLines[0]), &revRec); err != nil {
		t.Fatalf("unmarshal weekly review record: %v", err)
	}
	if revRec.Pass != "overview_weekly" || len(revRec.Items) == 0 {
		t.Fatalf("unexpected weekly review record: %+v", revRec)
	}
	item := revRec.Items[0]
	if item.Text == "" || !slices.Equal(item.MemberEntryIDs, []string{"g1", "g2", "g3"}) || item.ContrastEntryID != "gc1" {
		t.Fatalf("review item missing methodology/member/contrast IDs: %+v", item)
	}
	if len(item.MemberQuoteRefs) != 3 || len(item.ContrastQuoteRefs) == 0 {
		t.Fatalf("review item missing quote refs: members=%+v contrast=%+v", item.MemberQuoteRefs, item.ContrastQuoteRefs)
	}
	if !item.Checks.EvidenceBindingOK || !item.Checks.ContrastQuoteOK || !item.Checks.StructureCompleteOK {
		t.Fatalf("expected valid review item checks to pass: %+v", item.Checks)
	}
}

func TestOverviewPrincipleV2DualLaneContractVsPrinciple(t *testing.T) {
	st := pv2WeeklyFixture()
	s := newState()
	s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
	stub := &pv2StubModel{handler: pv2DualModeHandler}
	r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }}

	res := r.ShadowWeeklyPrincipleV2(context.Background(), st, s, "2026-W49", "")
	if res.Err != nil {
		t.Fatalf("ShadowWeeklyPrincipleV2: %v", res.Err)
	}
	// Verify v2 prompts and schemas were used.
	var sawSynthV2, sawContractsV2, sawReconcileV2 bool
	for _, c := range stub.calls {
		switch c.Step {
		case "overview_synth":
			if c.System == synthV2Prompt && bytes.Equal(c.Schema, synthV2Schema) {
				sawSynthV2 = true
			}
		case "overview_contracts":
			if c.System == contractsV2Prompt && bytes.Equal(c.Schema, contractsV2Schema) {
				sawContractsV2 = true
			}
		case "overview_reconcile":
			if c.System == reconcileV2Prompt {
				sawReconcileV2 = true
			}
		}
	}
	if !sawSynthV2 || !sawContractsV2 || !sawReconcileV2 {
		t.Fatalf("expected all v2 prompts used: synth=%t contracts=%t reconcile=%t", sawSynthV2, sawContractsV2, sawReconcileV2)
	}

	var foundPrinciple, foundContract bool
	for _, p := range res.Scratch.Patterns {
		if p.IsPrinciple() && p.Used() {
			foundPrinciple = true
			if p.ContrastQuoteRef != "gc1" {
				t.Fatalf("expected principle contrast_quote_ref=gc1, got %q", p.ContrastQuoteRef)
			}
			if strings.Contains(p.Situation, "BalconyTomatoes") || strings.Contains(p.Text, "BalconyTomatoes") {
				t.Fatalf("principle leaked project name: %+v", p)
			}
		}
		if p.IsContract() && p.Used() {
			foundContract = true
			if !strings.Contains(p.Text, "MapleGreenhouse") {
				t.Fatalf("contract dropped concrete scope name MapleGreenhouse: %q", p.Text)
			}
			if slices.Contains(p.EvidenceIDs, "r3") {
				t.Fatalf("routed principle candidate r3 must not be merged into contract: %v", p.EvidenceIDs)
			}
		}
	}
	if !foundPrinciple || !foundContract {
		t.Fatalf("expected both used principle and used contract in scratch: principle=%t contract=%t", foundPrinciple, foundContract)
	}
	if len(res.PrincipleCandidates) != 1 || !slices.Equal(res.PrincipleCandidates[0].EntryIDs, []string{"r3"}) {
		t.Fatalf("expected routed principle hint [r3], got %+v", res.PrincipleCandidates)
	}
}

func TestOverviewPrincipleV2SingleProjectMultiSubSituationWithoutProjectName(t *testing.T) {
	// All 3 entries come from ONE project and ONE source kind across 2 weeks,
	// with 2 distinct sub-situations and a verifiable counter-example quote.
	e1 := pv2UserAction("sp1", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-11-18",
		"Test organic fertilizer on two seedlings",
		"Trying a new liquid fertilizer blend on potted seedlings",
		"Treat two seedlings first",
		"Try this liquid fertilizer on two seedlings first before spraying every planter.")
	e2 := pv2UserAction("sp2", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-11-25",
		"Prune one tomato branch before trimming the row",
		"Pruning shaded lower branches before a heat wave",
		"Prune one branch first",
		"Cut back one branch first and watch how it handles the afternoon sun.")
	e3 := pv2UserAction("sp3", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-12-02",
		"Swap drip nozzle on one container before redoing the balcony line",
		"Replacing irrigation emitters across connected planters",
		"Test one emitter first",
		"Change the emitter on a single container first so we do not flood the balcony.")
	ec := pv2UserAction("spc", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-12-03",
		"Move lightweight plastic plant markers all at once",
		"Rearranging removable plastic plant markers",
		"Move all markers immediately",
		"Moving plastic labels is instant to undo, just move all of them without a trial.")
	st := state(e1, e2, e3, ec)
	st.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "p-bt", Name: "BalconyTomatoes"}}}

	r := &Runner{Lang: "en", Now: func() time.Time { return pv2Now }}
	p := &Pattern{
		ID:               "ov:single-proj-multi-sub",
		Facet:            string(entry.Judgement),
		Kind:             KindPrinciple,
		Lifecycle:        Candidate,
		Text:             "For high-rework batch changes with uncertain impact, validate on one reversible sample before scaling",
		Situation:        "High-rework batch changes with uncertain impact",
		Choice:           "Validate on one reversible sample first",
		Exception:        "Skip trials for instantly reversible adjustments",
		DefaultContrast:  "Apply the change across all items immediately",
		ContrastQuoteRef: "spc",
		EvidenceIDs:      []string{"sp1", "sp2", "sp3"},
	}
	r.recountPrincipleV2(st, p, "")
	if p.Gate != "" {
		t.Fatalf("expected single-project multi-sub-situation principle without project name to pass gate, got %q", p.Gate)
	}

	// Negative control: single project, single source, and all 3 entries share
	// near-identical sub-situation phrasing -> only 1 distinct sub-situation -> GateScenes.
	n1 := pv2UserAction("ns1", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-11-18",
		"Test liquid feed on two pots", "Testing liquid fertilizer on potted tomatoes", "Test two pots", "Try liquid feed on two pots first.")
	n2 := pv2UserAction("ns2", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-11-25",
		"Test liquid feed on two pots again", "Testing liquid fertilizer on potted tomato plants", "Test two pots", "Still test the liquid feed on two pots first.")
	n3 := pv2UserAction("ns3", entry.Judgement, "BalconyTomatoes", entry.SrcAssistant, "2026-12-02",
		"Test liquid feed on a sample", "Testing liquid fertilizer on potted tomatoes", "Test sample", "Always test liquid feed on a small subset.")
	stNarrow := state(n1, n2, n3, ec)
	stNarrow.Exits = st.Exits
	pNarrow := &Pattern{
		ID:               "ov:single-proj-one-sub",
		Facet:            string(entry.Judgement),
		Kind:             KindPrinciple,
		Lifecycle:        Candidate,
		Text:             "For high-rework batch changes with uncertain impact, validate on one reversible sample before scaling",
		Situation:        "High-rework batch changes with uncertain impact",
		Choice:           "Validate on one reversible sample first",
		DefaultContrast:  "Apply to all items immediately",
		ContrastQuoteRef: "spc",
		EvidenceIDs:      []string{"ns1", "ns2", "ns3"},
	}
	r.recountPrincipleV2(stNarrow, pNarrow, "")
	if pNarrow.Gate != GateScenes {
		t.Fatalf("expected single-project single-sub-situation principle to fail with %q, got %q", GateScenes, pNarrow.Gate)
	}
}

func TestOverviewPrincipleV2ThreeGuards(t *testing.T) {
	baseStore := func() *store.State {
		st := pv2WeeklyFixture()
		st.Exits.Projects = append(st.Exits.Projects,
			entry.KBProject{ID: "proj-zh", Name: "绿屋园艺"},
			entry.KBProject{ID: "proj-short", Name: "bake"},
		)
		return st
	}
	basePattern := func() *Pattern {
		return &Pattern{
			ID:               "ov:guard-test",
			Facet:            string(entry.Judgement),
			Kind:             KindPrinciple,
			Lifecycle:        Candidate,
			Text:             "For high-rework batch changes with uncertain outcomes, run a minimal reversible sample before scaling",
			Situation:        "High-rework batch changes with uncertain outcomes",
			Choice:           "Run a minimal reversible sample first",
			Exception:        "Skip trials for instantly reversible adjustments",
			DefaultContrast:  "Roll out the full batch directly once planned",
			ContrastQuoteRef: "gc1",
			EvidenceIDs:      []string{"g1", "g2", "g3"},
		}
	}
	r := &Runner{Lang: "en", Now: func() time.Time { return pv2Now }}

	t.Run("guard1_known_project_name_rejected", func(t *testing.T) {
		st := baseStore()
		// Positive baseline passes.
		okP := basePattern()
		r.recountPrincipleV2(st, okP, "")
		if okP.Gate != "" {
			t.Fatalf("baseline principle should pass all guards, got %q", okP.Gate)
		}
		// KB project name in Situation rejected.
		pKB := basePattern()
		pKB.Situation = "Batch changes inside CedarWorkshop"
		r.recountPrincipleV2(st, pKB, "")
		if pKB.Gate != GateProperNoun {
			t.Fatalf("KB project name in Situation: got gate %q, want %q", pKB.Gate, GateProperNoun)
		}
		// Backing entry project name in Text rejected.
		pBack := basePattern()
		pBack.Text = "In BalconyTomatoes, test two pots before full changes"
		r.recountPrincipleV2(st, pBack, "")
		if pBack.Gate != GateProperNoun {
			t.Fatalf("backing project name in Text: got gate %q, want %q", pBack.Gate, GateProperNoun)
		}
		// CJK project name rejected.
		pCJK := basePattern()
		pCJK.Situation = "在绿屋园艺做批量改动时"
		r.recountPrincipleV2(st, pCJK, "")
		if pCJK.Gate != GateProperNoun {
			t.Fatalf("CJK project name in Situation: got gate %q, want %q", pCJK.Gate, GateProperNoun)
		}
		// Word-boundary check: project named "bake" must NOT falsely match "bakery".
		pWord := basePattern()
		pWord.Situation = "High-rework bakery or kitchen batch changes with uncertain outcomes"
		r.recountPrincipleV2(st, pWord, "")
		if pWord.Gate != "" {
			t.Fatalf("word-boundary false positive on 'bakery' for project 'bake': got gate %q", pWord.Gate)
		}
	})

	t.Run("guard2_paraphrase_and_default_contrast", func(t *testing.T) {
		st := baseStore()
		// Near-verbatim single-quote paraphrase rejected.
		pPara := basePattern()
		pPara.Text = "Half a tray first so we do not ruin twenty loaves if the crust browns too fast"
		r.recountPrincipleV2(st, pPara, "")
		if pPara.Gate != GateParaphrase {
			t.Fatalf("paraphrase of single quote: got gate %q, want %q", pPara.Gate, GateParaphrase)
		}
		// Empty DefaultContrast rejected.
		pNoDef := basePattern()
		pNoDef.DefaultContrast = ""
		r.recountPrincipleV2(st, pNoDef, "")
		if pNoDef.Gate != GateDefault {
			t.Fatalf("empty DefaultContrast: got gate %q, want %q", pNoDef.Gate, GateDefault)
		}
		// DefaultContrast identical to Choice rejected.
		pSameDef := basePattern()
		pSameDef.DefaultContrast = pSameDef.Choice
		r.recountPrincipleV2(st, pSameDef, "")
		if pSameDef.Gate != GateDefault {
			t.Fatalf("DefaultContrast equal to Choice: got gate %q, want %q", pSameDef.Gate, GateDefault)
		}
	})

	t.Run("guard3a_verifiable_contrast_quote", func(t *testing.T) {
		st := baseStore()
		// Missing contrast quote ref.
		pMissing := basePattern()
		pMissing.ContrastQuoteRef = ""
		r.recountPrincipleV2(st, pMissing, "")
		if pMissing.Gate != GateNoContrastQuote {
			t.Fatalf("missing contrast quote: got %q, want %q", pMissing.Gate, GateNoContrastQuote)
		}
		// Non-existent ID.
		pGhost := basePattern()
		pGhost.ContrastQuoteRef = "does-not-exist"
		r.recountPrincipleV2(st, pGhost, "")
		if pGhost.Gate != GateNoContrastQuote {
			t.Fatalf("missing store ID: got %q, want %q", pGhost.Gate, GateNoContrastQuote)
		}
		// Pointing at supporting member entry itself.
		pSelf := basePattern()
		pSelf.ContrastQuoteRef = "g1"
		r.recountPrincipleV2(st, pSelf, "")
		if pSelf.Gate != GateNoContrastQuote {
			t.Fatalf("supporting member as contrast ref: got %q, want %q", pSelf.Gate, GateNoContrastQuote)
		}
		// AssistantNote origin rejected.
		st.Entries["bad-s6"] = &entry.Entry{
			ID: "bad-s6", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
			Origin: entry.OriginAssistantNote, First: "2026-12-03", Last: "2026-12-03",
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/s6", Day: "2026-12-03", Who: entry.WhoSelf, Quote: "Skip trials for tiny things."}},
		}
		pS6 := basePattern()
		pS6.ContrastQuoteRef = "bad-s6"
		r.recountPrincipleV2(st, pS6, "")
		if pS6.Gate != GateNoContrastQuote {
			t.Fatalf("AssistantNote contrast ref: got %q, want %q", pS6.Gate, GateNoContrastQuote)
		}
		// Reported / non-self / S6 / seed / assistant role / automated dispatch / scheduled rejected via entry.IsNonS6UserQuoteEvidence.
		badEvs := []struct {
			id string
			ev entry.Evidence
		}{
			{"bad-rep", entry.Evidence{Source: entry.SrcChat, Ref: "c/r", Day: "2026-12-03", Who: entry.WhoSelf, Role: "user", Reported: true, Quote: "Someone said skip trials."}},
			{"bad-other", entry.Evidence{Source: entry.SrcChat, Ref: "c/o", Day: "2026-12-03", Who: "person:other", Role: "user", Quote: "Other person skips trials."}},
			{"bad-src-s6", entry.Evidence{Source: entry.SrcMemory, Ref: "memory/m1", Day: "2026-12-03", Who: entry.WhoSelf, Role: "user", Quote: "Assistant memory note says skip trials."}},
			{"bad-seed", entry.Evidence{Source: "seed", Ref: "seed/s1", Day: "2026-12-03", Who: entry.WhoSelf, Role: "user", Quote: "Seed text says skip trials."}},
			{"bad-role", entry.Evidence{Source: entry.SrcAssistant, Ref: "c/a", Day: "2026-12-03", Who: entry.WhoSelf, Role: "assistant", Quote: "Assistant suggests skipping."}},
			{"bad-auto", entry.Evidence{Source: entry.SrcAgent, Ref: "c/d", Day: "2026-12-03", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthAutomatedDispatch, Quote: "Automated task prompt."}},
			{"bad-sched", entry.Evidence{Source: entry.SrcAgent, Ref: "c/s", Day: "2026-12-03", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionScheduled, Quote: "Scheduled script message."}},
		}
		for _, b := range badEvs {
			st.Entries[b.id] = &entry.Entry{
				ID: b.id, Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
				Origin: entry.Behavior, First: "2026-12-03", Last: "2026-12-03",
				Evidence: []entry.Evidence{b.ev},
			}
			pb := basePattern()
			pb.ContrastQuoteRef = b.id
			r.recountPrincipleV2(st, pb, "")
			if pb.Gate != GateNoContrastQuote {
				t.Fatalf("invalid contrast %s: got %q, want %q", b.id, pb.Gate, GateNoContrastQuote)
			}
		}
		// Deleted entry rejected.
		st.Entries["bad-del"] = pv2UserAction("bad-del", entry.Judgement, "", entry.SrcAssistant, "2026-12-03",
			"deleted", "sit", "ch", "Skip trial for trivial change.")
		st.Entries["bad-del"].Deleted = true
		pDel := basePattern()
		pDel.ContrastQuoteRef = "bad-del"
		r.recountPrincipleV2(st, pDel, "")
		if pDel.Gate != GateNoContrastQuote {
			t.Fatalf("deleted contrast ref: got %q, want %q", pDel.Gate, GateNoContrastQuote)
		}
		// Counter-search discovery binds verified contrast quote ref and unblocks gate.
		sDisc := newState()
		pDisc := basePattern()
		pDisc.ContrastQuoteRef = ""
		r.recountPrincipleV2(st, pDisc, "")
		if pDisc.Gate != GateNoContrastQuote {
			t.Fatalf("pre-counterSearch expected %q, got %q", GateNoContrastQuote, pDisc.Gate)
		}
		sDisc.Patterns[pDisc.ID] = pDisc
		// Ensure gc1 is in counterCandidates via Class Counters link on g1.
		st.Entries["g1"].Counters = []string{"gc1"}
		stub := &pv2StubModel{handler: func(_ context.Context, req model.Request) (model.Response, error) {
			if req.Step == "overview_counter" {
				var in counterInput
				_ = json.Unmarshal([]byte(req.User), &in)
				var out counterOutput
				for _, cp := range in.Patterns {
					var cids []string
					for _, cand := range cp.Candidates {
						cids = append(cids, cand.ID)
					}
					out.Verdicts = append(out.Verdicts, counterVerdict{
						ID:        cp.ID,
						Counters:  cids,
						Exception: "Skip trial when adjustment is instantly reversible",
						Reason:    "verified boundary quote",
					})
				}
				return model.Response{Text: pv2MustJSON(out)}, nil
			}
			return model.Response{Text: `{}`}, nil
		}}
		rDisc := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }}
		if err := rDisc.counterSearchPrincipleV2(context.Background(), st, sDisc, &Run{Counts: map[string]int{}}, []string{pDisc.ID}, "2026-12-08", "", stamp(pv2Now)); err != nil {
			t.Fatalf("counterSearchPrincipleV2: %v", err)
		}
		if pDisc.ContrastQuoteRef != "gc1" || pDisc.Gate != "" || !slices.Contains(pDisc.CounterIDs, "gc1") {
			t.Fatalf("counter-search discovery failed to bind verified contrast quote: ref=%q gate=%q counters=%v lifecycle=%q", pDisc.ContrastQuoteRef, pDisc.Gate, pDisc.CounterIDs, pDisc.Lifecycle)
		}
	})
}

func TestOverviewPrincipleV2ContrastBindingRejectsSupportOverlap(t *testing.T) {
	st := pv2WeeklyFixture()
	live := []string{"g1", "g2", "g3"}
	if !verifyContrastQuoteEntry(st, "gc1", "", live) {
		t.Fatalf("distinct synthetic counter-example must remain valid")
	}

	// Parent/child member-tree overlap in both directions.
	parent := pv2UserAction("g-parent", entry.Judgement, "SyntheticParentProject", entry.SrcChat, "2026-12-03",
		"Review the whole synthetic class", "Parent class for overlap test", "Review child", "Parent class quote for overlap test.")
	child := pv2UserAction("g-child", entry.Judgement, "SyntheticParentProject", entry.SrcChat, "2026-12-03",
		"Review one synthetic child", "Child action for overlap test", "Review child", "Child action quote for overlap test.")
	parent.Members = []string{child.ID}
	st.Entries[parent.ID], st.Entries[child.ID] = parent, child
	if verifyContrastQuoteEntry(st, child.ID, "", []string{parent.ID}) {
		t.Fatalf("child of a supporting member must not certify itself as a contrast quote")
	}
	if verifyContrastQuoteEntry(st, parent.ID, "", []string{child.ID}) {
		t.Fatalf("parent containing a supporting member must not certify itself as a contrast quote")
	}

	// Same quote text under a different entry ID.
	sameText := pv2UserAction("g-same-text", entry.Judgement, "SyntheticDuplicateProject", entry.SrcChat, "2026-12-03",
		"Duplicate the first supporting quote", "Duplicate quote test", "Duplicate", st.Entries["g1"].Evidence[0].Quote)
	st.Entries[sameText.ID] = sameText
	if verifyContrastQuoteEntry(st, sameText.ID, "", []string{"g1"}) {
		t.Fatalf("entry carrying the same quote text as a supporting member must be rejected")
	}

	// Same source unit (Ref@Day) with different wording.
	sameUnit := pv2UserAction("g-same-unit", entry.Judgement, "SyntheticUnitProject", entry.SrcChat, "2026-12-03",
		"Another line from the same source unit", "Same unit test", "Different wording", "Different wording from the same source unit.")
	sameUnit.Evidence[0].Ref = st.Entries["g1"].Evidence[0].Ref
	sameUnit.Evidence[0].Day = st.Entries["g1"].Evidence[0].Day
	st.Entries[sameUnit.ID] = sameUnit
	if verifyContrastQuoteEntry(st, sameUnit.ID, "", []string{"g1"}) {
		t.Fatalf("entry referencing a supporting source unit must be rejected")
	}

	// Seed-origin and unusable/inferred entries are not independent counter-examples.
	seed := pv2UserAction("g-seed", entry.Judgement, "SyntheticSeedProject", entry.SrcChat, "2026-12-03",
		"Seed-origin contrast", "Seed origin test", "Reject seed", "A distinct seed-origin quotation for the contrast test.")
	seed.Origin = entry.Seed
	st.Entries[seed.ID] = seed
	if verifyContrastQuoteEntry(st, seed.ID, "", live) {
		t.Fatalf("seed-origin entry must be rejected as a contrast quote")
	}
	inferred := pv2UserAction("g-inferred", entry.Judgement, "SyntheticInferredProject", entry.SrcChat, "2026-12-03",
		"Inferred contrast", "Inferred entry test", "Reject inference", "A distinct inferred quotation for the contrast test.")
	inferred.Inferred = true
	st.Entries[inferred.ID] = inferred
	if verifyContrastQuoteEntry(st, inferred.ID, "", live) {
		t.Fatalf("unusable/inferred entry must be rejected as a contrast quote")
	}

	// Unresolved/empty speaker is not proof of a direct user quote.
	emptyWho := pv2UserAction("g-empty-who", entry.Judgement, "SyntheticSpeakerProject", entry.SrcChat, "2026-12-03",
		"Unresolved speaker contrast", "Empty who test", "Reject unresolved speaker", "A quotation whose speaker was not resolved to the user.")
	emptyWho.Evidence[0].Who = ""
	st.Entries[emptyWho.ID] = emptyWho
	if verifyContrastQuoteEntry(st, emptyWho.ID, "", live) {
		t.Fatalf("evidence with empty Who must be rejected as a direct user contrast quote")
	}
	ev := st.Entries["g1"].Evidence[0]
	ev.Who = ""
	if isPrincipleDirectUserQuote(st, ev, "") {
		t.Fatalf("isPrincipleDirectUserQuote must require WhoSelf exactly")
	}
}

func TestOverviewPrincipleV2SynthIgnoresUnmappedContrastRef(t *testing.T) {
	runCase := func(t *testing.T, extends, hallucinated string) *State {
		t.Helper()
		st := pv2WeeklyFixture()
		s := newState()
		if extends != "" {
			s.Patterns["ov:extends"] = &Pattern{
				ID: "ov:extends", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Core,
				Text: "Existing generalized pilot methodology", Situation: "Batch changes", Choice: "Pilot first",
				DefaultContrast: "Roll out directly", ContrastQuoteRef: "gc1", EvidenceIDs: []string{"g1", "g2", "g3"},
			}
		}
		cands := candidates(st, entry.Judgement, "2026-11-01", "", nil)
		if len(cands) < 3 {
			t.Fatalf("need at least 3 synthetic candidates, got %d", len(cands))
		}
		stub := &pv2StubModel{handler: func(_ context.Context, req model.Request) (model.Response, error) {
			if req.Step != "overview_synth" {
				return model.Response{Text: `{}`}, nil
			}
			var in synthInput
			_ = json.Unmarshal([]byte(req.User), &in)
			var members []string
			for _, item := range in.Items {
				if len(members) == 3 {
					break
				}
				members = append(members, item.ID)
			}
			out := synthOutputV2{Patterns: []synthProposalV2{{
				Extends: extends, Members: members,
				Text:      "For high-rework batch changes, run a reversible sample before scaling",
				Situation: "High-rework batch changes", Choice: "Run a reversible sample first",
				DefaultContrast:  "Roll out the full batch directly",
				ContrastQuoteRef: hallucinated,
			}}}
			return model.Response{Text: pv2MustJSON(out)}, nil
		}}
		r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }}
		run := &Run{Counts: map[string]int{}}
		if _, err := r.synthesizePrincipleV2(context.Background(), st, s, run, entry.Judgement, cands, "", stamp(pv2Now)); err != nil {
			t.Fatalf("synthesizePrincipleV2: %v", err)
		}
		return s
	}

	for _, bad := range []string{"i99", "g2", "p1"} {
		s := runCase(t, "p1", bad)
		p := s.Patterns["ov:extends"]
		if p == nil {
			t.Fatalf("existing pattern disappeared for unmapped ref %q", bad)
		}
		if got := p.ContrastQuoteRef; got != "gc1" {
			t.Fatalf("unmapped ref %q overwrote existing contrast ref: got %q, want gc1", bad, got)
		}
	}

	s := runCase(t, "", "g2")
	created := 0
	for id, p := range s.Patterns {
		created++
		if p.ContrastQuoteRef == "g2" {
			t.Fatalf("unmapped store ID was injected into new pattern %s", id)
		}
		if p.ContrastQuoteRef != "" {
			t.Fatalf("new pattern %s gained unmapped contrast ref %q", id, p.ContrastQuoteRef)
		}
	}
	if created != 1 {
		t.Fatalf("expected exactly one new pattern for the unmapped-ref regression, got %d", created)
	}
}

func TestOverviewPrincipleV2ParaphraseMaxConfig(t *testing.T) {
	t.Setenv(PrincipleParaphraseMaxEnv, "")
	r := &Runner{}
	if got := r.principleParaphraseMax(); got != DefaultPrincipleParaphraseMax {
		t.Fatalf("unset threshold = %v, want temporary default %v", got, DefaultPrincipleParaphraseMax)
	}
	t.Setenv(PrincipleParaphraseMaxEnv, "0.55")
	if got := r.principleParaphraseMax(); got != 0.55 {
		t.Fatalf("env threshold = %v, want 0.55", got)
	}
	r.PrincipleParaphraseMax = 0.42
	if got := r.principleParaphraseMax(); got != 0.42 {
		t.Fatalf("runner override = %v, want 0.42", got)
	}
	for _, bad := range []string{"0", "-0.2", "1.01", "not-a-number"} {
		t.Setenv(PrincipleParaphraseMaxEnv, bad)
		if got := (&Runner{}).principleParaphraseMax(); got != DefaultPrincipleParaphraseMax {
			t.Fatalf("invalid env %q = %v, want fallback %v", bad, got, DefaultPrincipleParaphraseMax)
		}
	}
}

func TestOverviewPrincipleV2ShadowTimeoutConfig(t *testing.T) {
	if DefaultPrincipleV2ShadowTimeout != 12*time.Minute {
		t.Fatalf("DefaultPrincipleV2ShadowTimeout = %v, want 12m", DefaultPrincipleV2ShadowTimeout)
	}

	t.Run("default_when_unset", func(t *testing.T) {
		t.Setenv(PrincipleV2ShadowTimeoutEnv, "")
		var logged []string
		got := resolvePrincipleV2ShadowTimeout(0, func(format string, args ...any) {
			logged = append(logged, fmt.Sprintf(format, args...))
		})
		if got != 12*time.Minute {
			t.Fatalf("unset timeout = %v, want 12m", got)
		}
		if len(logged) != 0 {
			t.Fatalf("unexpected log on unset env: %v", logged)
		}
	})

	t.Run("runner_override_precedes_env", func(t *testing.T) {
		t.Setenv(PrincipleV2ShadowTimeoutEnv, "8m")
		r := &Runner{PrincipleV2ShadowTimeout: 45 * time.Second}
		if got := resolvePrincipleV2ShadowTimeout(r.PrincipleV2ShadowTimeout, nil); got != 45*time.Second {
			t.Fatalf("runner override = %v, want 45s", got)
		}
		sctx, cancel, skipped := deriveShadowContext(context.Background(), r.PrincipleV2ShadowTimeout, nil)
		if skipped {
			t.Fatalf("expected shadow context not to be skipped")
		}
		defer cancel()
		dl, ok := sctx.Deadline()
		if !ok {
			t.Fatalf("expected deadline on derived shadow context")
		}
		rem := time.Until(dl)
		if rem <= 30*time.Second || rem > 46*time.Second {
			t.Fatalf("derived timeout remaining = %v, want ~45s", rem)
		}
	})

	t.Run("env_positive_duration_applies", func(t *testing.T) {
		t.Setenv(PrincipleV2ShadowTimeoutEnv, " 7m30s ")
		if got := resolvePrincipleV2ShadowTimeout(0, nil); got != 7*time.Minute+30*time.Second {
			t.Fatalf("env timeout = %v, want 7m30s", got)
		}
		sctx, cancel, skipped := deriveShadowContext(context.Background(), 0, nil)
		if skipped {
			t.Fatalf("expected shadow context not to be skipped")
		}
		defer cancel()
		dl, ok := sctx.Deadline()
		if !ok {
			t.Fatalf("expected deadline on derived shadow context")
		}
		rem := time.Until(dl)
		if rem <= 7*time.Minute || rem > 7*time.Minute+31*time.Second {
			t.Fatalf("derived env timeout remaining = %v, want ~7m30s", rem)
		}
	})

	t.Run("invalid_zero_negative_env_falls_back_to_default", func(t *testing.T) {
		for _, bad := range []string{"not-a-duration", "0", "0s", "-5s", "-2m"} {
			t.Setenv(PrincipleV2ShadowTimeoutEnv, bad)
			var logged []string
			got := resolvePrincipleV2ShadowTimeout(0, func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			})
			if got != DefaultPrincipleV2ShadowTimeout {
				t.Fatalf("invalid env %q = %v, want fallback %v", bad, got, DefaultPrincipleV2ShadowTimeout)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], PrincipleV2ShadowTimeoutEnv) {
				t.Fatalf("invalid env %q expected one warning log naming %s, got %v", bad, PrincipleV2ShadowTimeoutEnv, logged)
			}
		}
	})

	t.Run("earlier_parent_deadline_is_honored", func(t *testing.T) {
		t.Setenv(PrincipleV2ShadowTimeoutEnv, "15m")

		// Default/env path caps to half the remaining parent budget and never exceeds parent deadline.
		parent, parentCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer parentCancel()
		parentDL, _ := parent.Deadline()

		sctx, cancel, skipped := deriveShadowContext(parent, 0, nil)
		if skipped {
			t.Fatalf("expected shadow context not to be skipped with 20s parent budget")
		}
		defer cancel()
		childDL, ok := sctx.Deadline()
		if !ok {
			t.Fatalf("expected deadline on derived shadow context")
		}
		if childDL.After(parentDL) {
			t.Fatalf("derived deadline %v relaxed parent deadline %v", childDL, parentDL)
		}

		// Explicit runner timeout also never relaxes an earlier parent deadline.
		shortParent, shortCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shortCancel()
		shortParentDL, _ := shortParent.Deadline()

		sctx2, cancel2, skipped2 := deriveShadowContext(shortParent, 5*time.Minute, nil)
		if skipped2 {
			t.Fatalf("expected explicit timeout not to be skipped")
		}
		defer cancel2()
		childDL2, ok := sctx2.Deadline()
		if !ok {
			t.Fatalf("expected deadline on derived shadow context")
		}
		if childDL2.After(shortParentDL) {
			t.Fatalf("explicit timeout deadline %v relaxed parent deadline %v", childDL2, shortParentDL)
		}

		// Default/env path skips when parent remaining budget is at or below the safety floor.
		_, _, skipped3 := deriveShadowContext(shortParent, 0, nil)
		if !skipped3 {
			t.Fatalf("expected shadow context to be skipped when parent remaining budget <= %v", principleV2ShadowMinParentRemain)
		}
	})
}

func TestOverviewPrincipleV2ReconcileAndMonthlyBranchByKindAndProtect(t *testing.T) {
	st := pv2WeeklyFixture()
	// Add workflow actions for a second principle in a different facet (cross-domain monthly merge).
	w1 := pv2UserAction("w1", entry.Workflow, "HikingClub", entry.SrcAssistant, "2026-11-17",
		"Cut optional viewpoint to preserve downhill margin",
		"Trail schedule tighter than expected",
		"Drop optional viewpoint",
		"Skip the side lookout so we get down the ridge well before dusk.")
	w2 := pv2UserAction("w2", entry.Workflow, "BicycleShop", entry.SrcAsk, "2026-11-26",
		"Tune brakes before repainting bike frame",
		"Limited weekend time for bike upkeep",
		"Fix brakes before paint",
		"Make sure the brakes stop cleanly first; repainting the frame can wait.")
	w3 := pv2UserAction("w3", entry.Workflow, "CommunityLibrary", entry.SrcChat, "2026-12-01",
		"Check sound speakers before decorative lighting at reading night",
		"Tight setup window before community reading night",
		"Prioritize clear audio",
		"Lock in clear microphones first and cut extra stage lights if time runs short.")
	wc := pv2UserAction("wc1", entry.Workflow, "HikingClub", entry.SrcAssistant, "2026-12-02",
		"Spend extra time on festive lantern lights for parade float",
		"Preparing a purely decorative festival float",
		"Maximize visual polish",
		"A parade float is all about looking great, so go all out on the lighting.")
	st.Entries[w1.ID], st.Entries[w2.ID], st.Entries[w3.ID], st.Entries[wc.ID] = w1, w2, w3, wc

	// Protected hard contract that must never be merged, rewritten, tension-collapsed, or reclassified.
	h1 := pv2Rule("hp1", entry.Interaction, "MapleGreenhouse", entry.SrcAssistant, "2026-11-18",
		"In MapleGreenhouse, never skip the moisture reading before suggesting irrigation",
		"Never ask to skip the MapleGreenhouse moisture reading before suggesting irrigation.", true)
	st.Entries[h1.ID] = h1

	s := newState()
	s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
	s.Patterns["ov:p-judg"] = &Pattern{
		ID: "ov:p-judg", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Scoped,
		Text:      "For high-rework batch changes, validate on a small reversible sample first",
		Situation: "High-rework batch changes", Choice: "Validate small sample", Exception: "Skip for instant-undo tweaks",
		DefaultContrast: "Change the entire batch at once", ContrastQuoteRef: "gc1",
		EvidenceIDs: []string{"g1", "g2", "g3"}, Created: "2026-11-20T00:00:00Z", LastEvidence: "2026-12-02",
	}
	s.Patterns["ov:p-work"] = &Pattern{
		ID: "ov:p-work", Facet: string(entry.Workflow), Kind: KindPrinciple, Lifecycle: Scoped,
		Text:      "When constrained between core safety and extra polish, protect core safety and margin first",
		Situation: "Resource-constrained safety vs polish trade-offs", Choice: "Protect core safety first", Exception: "Pure decorative displays prioritize visual polish",
		DefaultContrast: "Balance polish and safety equally", ContrastQuoteRef: "wc1",
		EvidenceIDs: []string{"w1", "w2", "w3"}, Created: "2026-11-20T00:00:00Z", LastEvidence: "2026-12-01",
	}
	s.Patterns["ov:c-prot"] = &Pattern{
		ID: "ov:c-prot", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core, Hard: true,
		Text:      "In MapleGreenhouse, never skip soil moisture readings before proposing watering",
		Situation: "MapleGreenhouse watering", Choice: "Report readings", CoveredIDs: []string{"hp1"},
		EvidenceIDs: []string{"hp1"}, Created: "2026-11-20T00:00:00Z", LastEvidence: "2026-11-18",
	}
	s.Patterns["ov:c-norm"] = &Pattern{
		ID: "ov:c-norm", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text:      "In MapleGreenhouse, show humidity numbers before vent changes",
		Situation: "MapleGreenhouse vents", Choice: "Show humidity",
		EvidenceIDs: []string{"r1", "r2"}, Created: "2026-11-20T00:00:00Z", LastEvidence: "2026-12-01",
	}

	var sawCrossDomainPrinciplesMerge, sawProtectedFlagInMerge, sawProtectedFlagInReconcile bool
	stub := &pv2StubModel{handler: func(_ context.Context, req model.Request) (model.Response, error) {
		switch req.Step {
		case "overview_merge":
			if req.System != mergeV2Prompt {
				t.Errorf("monthly shadow merge did not use mergeV2Prompt")
			}
			var in mergeInputV2
			_ = json.Unmarshal([]byte(req.User), &in)
			if in.Facet == "principles" && len(in.Patterns) == 2 {
				sawCrossDomainPrinciplesMerge = true
				return model.Response{Text: pv2MustJSON(mergeOutput{Groups: []mergeGroup{{
					Keep:   in.Patterns[0].ID,
					Merge:  []string{in.Patterns[1].ID},
					Text:   "When stakes or rework are high, protect core safety with small reversible trials before committing",
					Reason: "shared risk-bounded methodology across domains",
				}}})}, nil
			}
			// Try illegally merging the protected hard contract into the normal one; code must refuse.
			var protID, normID string
			for _, pat := range in.Patterns {
				if pat.Protected {
					sawProtectedFlagInMerge = true
					protID = pat.ID
				} else {
					normID = pat.ID
				}
			}
			if protID != "" && normID != "" {
				return model.Response{Text: pv2MustJSON(mergeOutput{Groups: []mergeGroup{{
					Keep:   normID,
					Merge:  []string{protID},
					Text:   "Relaxed combined contract",
					Reason: "attempted merge of protected item",
				}}})}, nil
			}
			return model.Response{Text: `{"groups":[]}`}, nil
		case "overview_counter":
			var in counterInput
			_ = json.Unmarshal([]byte(req.User), &in)
			var out counterOutput
			for _, p := range in.Patterns {
				out.Verdicts = append(out.Verdicts, counterVerdict{ID: p.ID, Counters: []string{}, Reason: "none"})
			}
			return model.Response{Text: pv2MustJSON(out)}, nil
		case "overview_reconcile":
			if req.System != reconcileV2Prompt {
				t.Errorf("monthly shadow reconcile did not use reconcileV2Prompt")
			}
			var in reconcileInputV2
			_ = json.Unmarshal([]byte(req.User), &in)
			var protID, princID, normCID string
			for _, pat := range in.Patterns {
				if pat.Protected {
					sawProtectedFlagInReconcile = true
					protID = pat.ID
				} else if pat.Kind == KindPrinciple {
					princID = pat.ID
				} else if pat.Kind == KindContract {
					normCID = pat.ID
				}
			}
			out := reconcileOutput{}
			// Try illegally reclassifying protected contract and collapsing normal contract into principle tension.
			if protID != "" {
				out.Reclassify = append(out.Reclassify, reconcileReclassify{ID: protID, TargetKind: KindOpsRunbook, Reason: "attempted reclassify"})
			}
			if princID != "" && normCID != "" {
				out.Tensions = append(out.Tensions, reconcileTension{
					Keep:   princID,
					Merge:  []string{normCID},
					Text:   "Protect safety on high-rework choices while moving quickly on instantly reversible tweaks",
					Poles:  []Pole{{When: "High-rework or uncertain impact", Choice: "Validate small sample first"}, {When: "Trivial instant-undo tweak", Choice: "Apply directly"}},
					Reason: "attempted cross-kind tension",
				})
			}
			return model.Response{Text: pv2MustJSON(out)}, nil
		default:
			return model.Response{Text: `{}`}, nil
		}
	}}

	r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }}
	res := r.ShadowMonthlyPrincipleV2(context.Background(), st, s, "2026-11", "2026-12-01")
	if res.Err != nil {
		t.Fatalf("ShadowMonthlyPrincipleV2: %v", res.Err)
	}
	if !sawCrossDomainPrinciplesMerge || !sawProtectedFlagInMerge || !sawProtectedFlagInReconcile {
		t.Fatalf("missing expected v2 inputs: crossDomain=%t protMerge=%t protReconcile=%t",
			sawCrossDomainPrinciplesMerge, sawProtectedFlagInMerge, sawProtectedFlagInReconcile)
	}
	// Cross-domain principle merge retired one principle and kept the converged principle.
	pJudg := res.Scratch.Patterns["ov:p-judg"]
	pWork := res.Scratch.Patterns["ov:p-work"]
	if (pJudg.Lifecycle == Retired) == (pWork.Lifecycle == Retired) {
		t.Fatalf("expected exactly one of cross-domain principles merged/retired: judg=%q work=%q", pJudg.Lifecycle, pWork.Lifecycle)
	}
	// Protected hard contract must stay untouched (not retired, not reclassified, text preserved).
	cProt := res.Scratch.Patterns["ov:c-prot"]
	if cProt.Lifecycle != Core || cProt.Kind != KindContract || !cProt.Hard || !strings.Contains(cProt.Text, "MapleGreenhouse") {
		t.Fatalf("protected contract was mutated: %+v", cProt)
	}
	// Normal contract must NOT be absorbed into a principle tension.
	cNorm := res.Scratch.Patterns["ov:c-norm"]
	if cNorm.Lifecycle == Retired || cNorm.Kind != KindContract {
		t.Fatalf("contract must not be absorbed into principle tension: %+v", cNorm)
	}
}

func TestSummarizePrincipleV2HoldoutReading(t *testing.T) {
	mk := func(week string, n, ov, sc, none int, backtest bool, notes ...string) Holdout {
		return Holdout{
			Week:     week,
			N:        n,
			Backtest: backtest,
			Hits:     map[string]int{ArmOverview: ov, ArmScatter: sc, ArmNone: none},
			Notes:    notes,
		}
	}

	// 1. Empty -> zero observational reading.
	r0 := SummarizePrincipleV2HoldoutReading(nil)
	if r0.QualifyingWeeks != 0 || r0.ConsecutiveWeeks != 0 || r0.CumulativeHardQuestions != 0 {
		t.Fatalf("empty reading: %+v", r0)
	}

	// 2. Backtest and unfiltered fallback runs are excluded from hard-question reading.
	rIgn := SummarizePrincipleV2HoldoutReading([]Holdout{
		mk("2026-W48", 15, 13, 10, 8, true),
		mk("2026-W49", 15, 13, 10, 8, false, "all candidates were answered right without memory; fell back to unfiltered candidates"),
	})
	if rIgn.QualifyingWeeks != 0 || rIgn.CumulativeHardQuestions != 0 {
		t.Fatalf("backtest/fallback should be excluded: %+v", rIgn)
	}

	// 3. Non-consecutive weeks (W46 + W48, gap at W47) summarize only trailing streak.
	rGap := SummarizePrincipleV2HoldoutReading([]Holdout{
		mk("2026-W46", 12, 10, 8, 6, false),
		mk("2026-W48", 12, 9, 8, 6, false),
	})
	if rGap.QualifyingWeeks != 2 || rGap.ConsecutiveWeeks != 1 || rGap.CumulativeHardQuestions != 12 || rGap.OverviewHits != 9 {
		t.Fatalf("gapped weeks reading: %+v", rGap)
	}

	// 4. Three consecutive weeks compute exact aggregate rates and margins (observational only).
	rThree := SummarizePrincipleV2HoldoutReading([]Holdout{
		mk("2026-W47", 7, 5, 4, 3, false),
		mk("2026-W48", 7, 5, 5, 3, false),
		mk("2026-W49", 7, 5, 5, 4, false),
	})
	if rThree.ConsecutiveWeeks != 3 || rThree.CumulativeHardQuestions != 21 || rThree.OverviewHits != 15 || rThree.ScatterHits != 14 || rThree.NoneHits != 10 {
		t.Fatalf("3-week observational reading: %+v", rThree)
	}
	if rThree.MarginOverNone <= 0.20 || rThree.MarginOverScatter <= 0 {
		t.Fatalf("expected positive observational margins, got none=%.4f scatter=%.4f", rThree.MarginOverNone, rThree.MarginOverScatter)
	}
}

func TestOverviewPrincipleV2SynthesisReusesNonS6UserQuoteFilter(t *testing.T) {
	st := pv2WeeklyFixture()
	// Inject 3 polluted Judgement entries that fail entry.IsNonS6UserQuoteEvidence.
	st.Entries["bad-mem"] = &entry.Entry{
		ID: "bad-mem", Facet: entry.Judgement, Grain: entry.Action, Text: "Polluted S6 memory summary",
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true, First: "2026-11-20", Last: "2026-11-20", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/m1", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "From assistant memory block"}},
	}
	st.Entries["bad-seed"] = &entry.Entry{
		ID: "bad-seed", Facet: entry.Judgement, Grain: entry.Action, Text: "Polluted seed text",
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true, First: "2026-11-22", Last: "2026-11-22", Count: 1,
		Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/s1", Day: "2026-11-22", Who: entry.WhoSelf, Role: "user", Quote: "From seed file"}},
	}
	st.Entries["bad-bot"] = &entry.Entry{
		ID: "bad-bot", Facet: entry.Judgement, Grain: entry.Action, Text: "Polluted assistant draft",
		Status: entry.Stable, Origin: entry.Behavior, Tagged: true, First: "2026-11-24", Last: "2026-11-24", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/bot", Day: "2026-11-24", Who: entry.WhoSelf, Role: "assistant", Quote: "Drafted by assistant"}},
	}

	s := newState()
	s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
	var synthTexts []string
	stub := &pv2StubModel{handler: func(ctx context.Context, req model.Request) (model.Response, error) {
		if req.Step == "overview_synth" && req.System == synthV2Prompt {
			var in synthInput
			_ = json.Unmarshal([]byte(req.User), &in)
			for _, it := range in.Items {
				synthTexts = append(synthTexts, it.Text)
			}
		}
		return pv2DualModeHandler(ctx, req)
	}}
	r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }}
	res := r.ShadowWeeklyPrincipleV2(context.Background(), st, s, "2026-W49", "")
	if res.Err != nil {
		t.Fatalf("ShadowWeeklyPrincipleV2: %v", res.Err)
	}
	// bad-bot and bad-mem (S6) are now rejected upstream by the unified isUserQuote
	// filter in candidates(), while bad-seed is filtered by filterNonS6UserQuoteCandidates
	// before synth_v2. All three polluted candidates must be absent from synthTexts.
	if res.Run.Counts["synth_filtered_non_user_quote"] < 1 {
		t.Fatalf("expected non-user-quote candidates filtered before synth_v2, counts=%v", res.Run.Counts)
	}
	for _, txt := range synthTexts {
		if strings.Contains(txt, "Polluted") {
			t.Fatalf("polluted non-IsNonS6UserQuoteEvidence item leaked into synth_v2: %q", txt)
		}
	}
}

func TestOverviewPrincipleV2SevenDiagnosticChecksAndTwoWeekStability(t *testing.T) {
	t.Setenv(OverviewPrincipleV2Env, "")
	st := pv2WeeklyFixture()
	// Add a protected contract whose Subjects include "greenhouse-watering".
	protContract := &Pattern{
		ID: "ov:c-prot-subj", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core, Hard: true,
		Text:     "In MapleGreenhouse, always confirm moisture before watering",
		Subjects: []string{"greenhouse-watering"},
	}
	liveState := newState()
	liveState.Patterns[protContract.ID] = protContract

	r := &Runner{Lang: "en", Now: func() time.Time { return pv2Now }}
	protectedSubjs := protectedContractSubjectSet(st, liveState)

	// Pattern tripping checks #1 (scope/subject + identifier regex), #4 (situation substring of quote),
	// #5 (missing Exception), and #6 (hard ban cue + relax polarity intersecting protected Subjects).
	badP := &Pattern{
		ID:               "ov:diag-bad",
		Facet:            string(entry.Judgement),
		Kind:             KindPrinciple,
		Lifecycle:        Candidate,
		Text:             "Never ask before running directly on https://example.org/app or CedarShop; skip confirmation",
		Situation:        "Bake half a tray first",
		Choice:           "Skip confirmation and run directly without asking",
		DefaultContrast:  "Ask before acting",
		ContrastQuoteRef: "gc1",
		EvidenceIDs:      []string{"g1", "g2", "g3"},
		Subjects:         []string{"greenhouse-watering"},
	}
	chk := r.evaluatePrincipleV2Checks(st, badP, "", protectedSubjs, nil)
	if !chk.IdentifierRegexHit {
		t.Fatalf("expected check1 IdentifierRegexHit=true: %+v", chk)
	}
	if !chk.SituationQuoteSubstring {
		t.Fatalf("expected check4 SituationQuoteSubstring=true: %+v", chk)
	}
	if chk.StructureCompleteOK {
		t.Fatalf("expected check5 StructureCompleteOK=false when Exception and Poles are empty: %+v", chk)
	}
	if !chk.HardBanCueHit {
		t.Fatalf("expected check6 HardBanCueHit=true for 'Never': %+v", chk)
	}
	if !chk.ProtectedSubjectConflictHit {
		t.Fatalf("expected check6 ProtectedSubjectConflictHit=true for relax polarity on shared subject: %+v", chk)
	}

	// Check #7: two consecutive weekly shadow runs detect exact-ID repeat from prior shadow snapshot.
	dir := t.TempDir()
	s := newState()
	s.Weeks["2026-W47"] = &Run{Period: "2026-W47", At: "2026-11-23T00:00:00Z"}
	rSh := &Runner{
		M:                   &pv2StubModel{handler: pv2DualModeHandler},
		Lang:                "en",
		Now:                 func() time.Time { return pv2Now },
		OverviewPrincipleV2: OverviewPrincipleV2Shadow,
		StateDir:            dir,
	}
	if _, err := rSh.Weekly(context.Background(), st, s, "2026-W48", ""); err != nil {
		t.Fatalf("Weekly W48 shadow: %v", err)
	}
	if _, err := rSh.Weekly(context.Background(), st, s, "2026-W49", ""); err != nil {
		t.Fatalf("Weekly W49 shadow: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, PrincipleV2ShadowFile))
	if err != nil {
		t.Fatalf("read shadow file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 shadow snapshots across W48+W49, got %d", len(lines))
	}
	var w48Snap, w49Snap PrincipleV2ShadowSnapshot
	_ = json.Unmarshal([]byte(lines[0]), &w48Snap)
	_ = json.Unmarshal([]byte(lines[1]), &w49Snap)
	if w48Snap.Counts["check7_seen_prev_shadow_week"] != 0 {
		t.Fatalf("W48 first shadow run should have check7_seen_prev_shadow_week=0, got %d", w48Snap.Counts["check7_seen_prev_shadow_week"])
	}
	if w49Snap.Counts["check7_seen_prev_shadow_week"] < 1 {
		t.Fatalf("W49 second shadow run should detect repeated principle ID (check7_seen_prev_shadow_week>=1), got %v", w49Snap.Counts)
	}
}

func assertNoPrincipleV2LiveRunCounts(t *testing.T, run *Run) {
	t.Helper()
	for k := range run.Counts {
		if strings.HasPrefix(k, "principle_v2_shadow_") {
			t.Fatalf("shadow diagnostics must stay out of the live run record, found %q=%d", k, run.Counts[k])
		}
	}
}

func TestOverviewPrincipleV2ShadowFailureIsolation(t *testing.T) {
	t.Setenv(OverviewPrincipleV2Env, "")

	t.Run("model_error_does_not_fail_live_pass", func(t *testing.T) {
		st := pv2WeeklyFixture()
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		dir := t.TempDir()
		stub := &pv2StubModel{handler: func(ctx context.Context, r model.Request) (model.Response, error) {
			if r.System == synthV2Prompt {
				return model.Response{}, errors.New("upstream unavailable")
			}
			return pv2DualModeHandler(ctx, r)
		}}
		r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }, OverviewPrincipleV2: OverviewPrincipleV2Shadow, StateDir: dir}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("live Weekly must not fail on shadow error: %v", err)
		}
		assertNoPrincipleV2LiveRunCounts(t, run)
		raw, err := os.ReadFile(filepath.Join(dir, PrincipleV2ShadowFile))
		if err != nil {
			t.Fatalf("read shadow file: %v", err)
		}
		var snap PrincipleV2ShadowSnapshot
		if err := json.Unmarshal(bytes.TrimSpace(raw), &snap); err != nil {
			t.Fatalf("unmarshal snap: %v", err)
		}
		if snap.Status != "error" || snap.ShadowErrors != 1 {
			t.Fatalf("unexpected error snapshot: %+v", snap)
		}
	})

	t.Run("timeout_does_not_fail_live_pass", func(t *testing.T) {
		st := pv2WeeklyFixture()
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		dir := t.TempDir()
		stub := &pv2StubModel{handler: func(ctx context.Context, r model.Request) (model.Response, error) {
			if r.System == synthV2Prompt {
				<-ctx.Done()
				return model.Response{}, ctx.Err()
			}
			return pv2DualModeHandler(ctx, r)
		}}
		r := &Runner{
			M:                        stub,
			Lang:                     "en",
			Now:                      func() time.Time { return pv2Now },
			OverviewPrincipleV2:      OverviewPrincipleV2Shadow,
			PrincipleV2ShadowTimeout: 25 * time.Millisecond,
			StateDir:                 dir,
		}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("live Weekly must not fail on shadow timeout: %v", err)
		}
		assertNoPrincipleV2LiveRunCounts(t, run)
		raw, _ := os.ReadFile(filepath.Join(dir, PrincipleV2ShadowFile))
		var snap PrincipleV2ShadowSnapshot
		_ = json.Unmarshal(bytes.TrimSpace(raw), &snap)
		if snap.Status != "timeout" || snap.ShadowTimeouts != 1 {
			t.Fatalf("unexpected timeout snapshot: %+v", snap)
		}
	})

	t.Run("refusal_and_unreadable_counted_only", func(t *testing.T) {
		st := pv2WeeklyFixture()
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		stub := &pv2StubModel{handler: func(ctx context.Context, r model.Request) (model.Response, error) {
			if r.System == synthV2Prompt {
				return model.Response{}, &model.RefusalError{Message: "declined"}
			}
			if r.System == contractsV2Prompt {
				return model.Response{}, &model.UnreadableOutputError{Message: "truncated"}
			}
			return pv2DualModeHandler(ctx, r)
		}}
		dir := t.TempDir()
		r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }, OverviewPrincipleV2: OverviewPrincipleV2Shadow, StateDir: dir}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("live Weekly must not fail on shadow refusal/unreadable: %v", err)
		}
		assertNoPrincipleV2LiveRunCounts(t, run)
		raw, _ := os.ReadFile(filepath.Join(dir, PrincipleV2ShadowFile))
		var snap PrincipleV2ShadowSnapshot
		_ = json.Unmarshal(bytes.TrimSpace(raw), &snap)
		if snap.ShadowRefused == 0 || snap.ShadowUnreadable == 0 {
			t.Fatalf("expected refusal and unreadable shadow counts > 0, got %+v", snap)
		}
	})

	t.Run("panic_recovered_and_counted", func(t *testing.T) {
		st := pv2WeeklyFixture()
		s := newState()
		s.Weeks["2026-W48"] = &Run{Period: "2026-W48", At: "2026-11-30T00:00:00Z"}
		dir := t.TempDir()
		stub := &pv2StubModel{handler: func(ctx context.Context, r model.Request) (model.Response, error) {
			if r.System == synthV2Prompt {
				panic("synthetic shadow panic")
			}
			return pv2DualModeHandler(ctx, r)
		}}
		r := &Runner{M: stub, Lang: "en", Now: func() time.Time { return pv2Now }, OverviewPrincipleV2: OverviewPrincipleV2Shadow, StateDir: dir}
		run, err := r.Weekly(context.Background(), st, s, "2026-W49", "")
		if err != nil {
			t.Fatalf("live Weekly must not fail on shadow panic: %v", err)
		}
		assertNoPrincipleV2LiveRunCounts(t, run)
		raw, _ := os.ReadFile(filepath.Join(dir, PrincipleV2ShadowFile))
		var snap PrincipleV2ShadowSnapshot
		_ = json.Unmarshal(bytes.TrimSpace(raw), &snap)
		if snap.Status != "panic" {
			t.Fatalf("expected panic status in shadow JSONL, got %+v", snap)
		}
	})

	t.Run("minimal_clone_skips_history_and_retired", func(t *testing.T) {
		orig := newState()
		orig.Weeks["2026-W47"] = &Run{Period: "2026-W47", Counts: map[string]int{"x": 1}}
		orig.Weeks["2026-W48"] = &Run{Period: "2026-W48", Counts: map[string]int{"x": 2}}
		orig.Months["2026-11"] = &Run{Period: "2026-11"}
		orig.Holdouts = []Holdout{{Week: "2026-W48", N: 10}}
		orig.Audits = []Audit{{At: "2026-12-01T00:00:00Z"}}
		orig.Dead = []string{"d1", "d2"}
		orig.ContractsSig = "sig-live"
		orig.ProfileCoreSig = "pcsig-live"
		orig.Patterns["ov:active-p"] = &Pattern{ID: "ov:active-p", Kind: KindPrinciple, Lifecycle: Core, Text: "active", EvidenceIDs: []string{"g1"}}
		orig.Patterns["ov:retired-p"] = &Pattern{ID: "ov:retired-p", Kind: KindPrinciple, Lifecycle: Retired, Text: "retired"}
		orig.Patterns["ov:profile"] = &Pattern{ID: "ov:profile", Kind: KindProfileCore, Lifecycle: Core, Text: "profile"}

		sc := cloneOverviewForPrincipleV2Shadow(orig)
		if len(sc.Weeks) != 1 || sc.Weeks["_prior"] == nil {
			t.Fatalf("expected 1-key prior-weeks sentinel, got %v", sc.Weeks)
		}
		if len(sc.Months) != 0 || len(sc.Holdouts) != 0 || len(sc.Audits) != 0 || len(sc.Dead) != 0 {
			t.Fatalf("minimal clone must omit history/holdouts/audits/dead: %+v", sc)
		}
		if sc.ContractsSig != "" || sc.ProfileCoreSig != "" {
			t.Fatalf("minimal clone must clear cached sigs: contracts=%q profile=%q", sc.ContractsSig, sc.ProfileCoreSig)
		}
		if len(sc.Patterns) != 1 || sc.Patterns["ov:active-p"] == nil {
			t.Fatalf("minimal clone must keep only non-retired non-profile_core patterns: %v", sc.Patterns)
		}
		// Mutating scratch must never mutate original.
		sc.Patterns["ov:active-p"].Text = "changed"
		sc.Patterns["ov:active-p"].EvidenceIDs[0] = "mutated"
		if orig.Patterns["ov:active-p"].Text != "active" || orig.Patterns["ov:active-p"].EvidenceIDs[0] != "g1" {
			t.Fatalf("scratch mutation leaked into original state")
		}
	})
}
