package curate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are synthetic and generic.

type ruleBackfillTestModel struct {
	calls   int
	efforts []string
	respond func(objects []ruleBackfillObject) (string, error)
}

func (m *ruleBackfillTestModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls++
	m.efforts = append(m.efforts, r.Effort)
	var in struct {
		Objects []ruleBackfillObject `json:"objects"`
	}
	if err := json.Unmarshal([]byte(r.User), &in); err != nil {
		return model.Response{}, err
	}
	if m.respond != nil {
		text, err := m.respond(in.Objects)
		return model.Response{Text: text}, err
	}
	answer := ruleBackfillAnswer{}
	for _, obj := range in.Objects {
		answer.Items = append(answer.Items, ruleBackfillAnswerItem{
			ObjectID:     obj.ObjectID,
			Situation:    "when checking a synthetic verification gate",
			ScenarioTags: []string{entry.ScenarioVerifyGate, entry.ScenarioReport, "unknown_code"},
			CompactText:  "Check the synthetic evidence and record a verifiable result before closing",
		})
	}
	raw, _ := json.Marshal(answer)
	return model.Response{Text: string(raw)}, nil
}

func writeRuleBackfillFixture(t *testing.T, dir string, entries map[string]*entry.Entry, rules map[string]*ledger.LedgerRule) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	for id, e := range entries {
		st.S.Entries[id] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("store.Save: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	ls := ledger.NewState()
	for id, r := range rules {
		ls.Rules[id] = r
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("ledger.SaveState: %v", err)
	}
}

func syntheticBackfillEntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID:      id,
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Type:    "synthetic_procedure",
		Text:    text,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   2,
		First:   "2026-12-01",
		Last:    "2026-12-10",
		Updated: "2026-12-10T00:00:00Z",
	}
}

func syntheticBackfillRule(id, text string, status ledger.RuleStatus) *ledger.LedgerRule {
	return &ledger.LedgerRule{
		ID:             id,
		Kind:           ledger.KindRule,
		Scope:          "global",
		Text:           text,
		CompactText:    "short",
		Status:         status,
		Origin:         ledger.OriginExtracted,
		FirstSeen:      "2026-12-01",
		LastEvidenceAt: "2026-12-10",
	}
}

func snapshotDirectoryFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			out[rel+"/"] = nil
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = raw
		return nil
	})
	if err != nil {
		t.Fatalf("walk state dir: %v", err)
	}
	return out
}

func TestRuleBackfillDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	e := syntheticBackfillEntry("e-backfill-dry", "Check the synthetic gate before closing")
	r := syntheticBackfillRule("lr-backfill-dry", "Check the synthetic gate before closing", ledger.StatusProposed)
	writeRuleBackfillFixture(t, dir, map[string]*entry.Entry{e.ID: e}, map[string]*ledger.LedgerRule{r.ID: r})
	before := snapshotDirectoryFiles(t, dir)

	m := &ruleBackfillTestModel{}
	rep, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{
		StateDir: dir, Model: m, DryRun: true, BatchSize: 1,
		Now: func() time.Time { return time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	if rep.Mode != "dry-run" || rep.UpdatedRules != 1 || rep.UpdatedEntries != 1 {
		t.Fatalf("unexpected preview report: %+v", rep)
	}
	if rep.StateBackups != 0 {
		t.Fatalf("dry-run created backups: %+v", rep)
	}
	after := snapshotDirectoryFiles(t, dir)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("dry-run changed the state directory:\nbefore=%v\nafter=%v", keysOf(before), keysOf(after))
	}
	if m.calls != 2 {
		t.Fatalf("model calls = %d, want 2", m.calls)
	}
	if len(m.efforts) != 2 || m.efforts[0] != "minimal" {
		t.Fatalf("efforts = %v, want minimal", m.efforts)
	}
}

func keysOf(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func TestRuleBackfillApplyRespectsUserEditsAndPersistsEntryContract(t *testing.T) {
	dir := t.TempDir()
	normal := syntheticBackfillRule("lr-backfill-normal", "Verify the synthetic result before reporting it", ledger.StatusProposed)
	locked := syntheticBackfillRule("lr-backfill-locked", "Locked synthetic wording", ledger.StatusActive)
	locked.UserEdited = true
	locked.CompactText = "Locked compact wording"
	locked.Situation = "locked situation"
	locked.Exception = "locked exception"
	e := syntheticBackfillEntry("e-backfill-apply", "Verify the synthetic result before reporting it")
	e.Flags = []string{"durable"}
	evidence := []entry.Evidence{{Source: "S1", Ref: "synthetic/unit/1", Day: "2026-12-10"}}
	e.Evidence = evidence
	userEntry := syntheticBackfillEntry("e-backfill-user-edited", "Original synthetic wording")
	userEntry.User = &entry.UserEdit{Text: "User-edited synthetic wording", At: "2026-12-11"}
	userEntry.Flags = []string{"durable"}
	mapped := syntheticBackfillEntry("e-backfill-mapped", "Already linked synthetic workflow")
	mapped.LedgerRef = normal.ID

	writeRuleBackfillFixture(t, dir,
		map[string]*entry.Entry{e.ID: e, userEntry.ID: userEntry, mapped.ID: mapped},
		map[string]*ledger.LedgerRule{normal.ID: normal, locked.ID: locked})

	m := &ruleBackfillTestModel{}
	rep, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{
		StateDir: dir, Model: m, BatchSize: 2,
		Now: func() time.Time { return time.Date(2026, 12, 14, 2, 3, 4, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	if rep.UpdatedRules != 2 || rep.UpdatedEntries != 1 {
		t.Fatalf("update counts = rules %d entries %d, want 2/1; report=%+v", rep.UpdatedRules, rep.UpdatedEntries, rep)
	}
	if rep.SkippedUserEdited != 1 {
		t.Fatalf("SkippedUserEdited = %d, want only the skipped user-edited entry", rep.SkippedUserEdited)
	}
	if rep.SituationsFilled != 2 || rep.ScenarioTagsFilled != 3 || rep.CompactsFilled != 1 {
		t.Fatalf("field counts situation=%d tags=%d compact=%d", rep.SituationsFilled, rep.ScenarioTagsFilled, rep.CompactsFilled)
	}
	if rep.ModelCalls != 2 {
		t.Fatalf("model calls = %d, want 2", rep.ModelCalls)
	}

	ls, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatalf("ledger.LoadState: %v", err)
	}
	gotNormal := ls.Resolve(normal.ID)
	if gotNormal.Situation == "" || len(gotNormal.ScenarioTags) != 2 || gotNormal.CompactText == "short" {
		t.Fatalf("normal rule not enriched: %+v", gotNormal)
	}
	gotLocked := ls.Resolve(locked.ID)
	if gotLocked.Text != "Locked synthetic wording" || gotLocked.CompactText != "Locked compact wording" ||
		gotLocked.Situation != "locked situation" || gotLocked.Exception != "locked exception" {
		t.Fatalf("user-edited protected fields changed: %+v", gotLocked)
	}
	if want := []string{entry.ScenarioVerifyGate, entry.ScenarioReport}; !reflect.DeepEqual(gotLocked.ScenarioTags, want) {
		t.Fatalf("empty tags on user-edited rule were not supplemented: %v", gotLocked.ScenarioTags)
	}

	st, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	gotEntry := st.Entries[e.ID]
	if gotEntry.Situation == "" {
		t.Fatal("entry situation was not filled")
	}
	if tags := entryScenarioTags(gotEntry.Flags); len(tags) != 2 {
		t.Fatalf("entry scenario flags = %v, want two canonical tags", gotEntry.Flags)
	}
	if !slices.Contains(gotEntry.Flags, "durable") {
		t.Fatalf("unrelated entry flag was removed: %v", gotEntry.Flags)
	}
	gotUserEntry := st.Entries[userEntry.ID]
	if gotUserEntry.Situation != "" || !reflect.DeepEqual(gotUserEntry.Flags, []string{"durable"}) ||
		gotUserEntry.User == nil || gotUserEntry.User.Text != "User-edited synthetic wording" {
		t.Fatalf("user-edited entry changed: %+v", gotUserEntry)
	}
	if gotEntry.Impact.Moment != "report" {
		t.Fatalf("entry moment = %q, want report", gotEntry.Impact.Moment)
	}
	if !reflect.DeepEqual(gotEntry.Evidence, evidence) {
		t.Fatalf("entry evidence changed: %+v", gotEntry.Evidence)
	}
	if st.Entries[mapped.ID].Situation != "" {
		t.Fatal("already-ledger-linked entry should not be backfilled as unmapped")
	}

	matches, err := filepath.Glob(filepath.Join(dir, "state.json"+ruleBackfillBackupSuffix+"*"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("state backup missing: %v %v", matches, err)
	}
	ledgerMatches, _ := filepath.Glob(filepath.Join(dir, ledger.File+ruleBackfillBackupSuffix+"*"))
	if len(ledgerMatches) == 0 {
		t.Fatal("ledger backup missing")
	}
	if _, err := os.Stat(filepath.Join(dir, "backfill-rule-meta-cache.json")); err != nil {
		t.Fatalf("checkpoint cache missing: %v", err)
	}

	// A second pass has no eligible objects and must not call the model again.
	failing := &ruleBackfillTestModel{respond: func(_ []ruleBackfillObject) (string, error) {
		return "", errors.New("model must not be called on settled objects")
	}}
	rep2, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{StateDir: dir, Model: failing})
	if err != nil {
		t.Fatalf("second RunRuleBackfill: %v", err)
	}
	if failing.calls != 0 || rep2.Selected != 0 {
		t.Fatalf("second pass called model: calls=%d selected=%d", failing.calls, rep2.Selected)
	}

	rawReport, _ := json.Marshal(rep)
	for _, forbidden := range []string{"synthetic", normal.ID, locked.ID, e.ID, "locked situation"} {
		if strings.Contains(string(rawReport), forbidden) {
			t.Fatalf("report leaks %q: %s", forbidden, rawReport)
		}
	}
}

func TestRuleBackfillCacheAppliesWithoutModel(t *testing.T) {
	dir := t.TempDir()
	r := syntheticBackfillRule("lr-backfill-cache", "Use the cached synthetic trigger", ledger.StatusProposed)
	writeRuleBackfillFixture(t, dir, nil, map[string]*ledger.LedgerRule{r.ID: r})

	ls := ledger.NewState()
	ls.Rules[r.ID] = r
	targets := collectRuleBackfillTargets(&store.State{Entries: map[string]*entry.Entry{}}, ls, &RuleBackfillReport{}, "zh-Hans")
	if len(targets) != 1 {
		t.Fatalf("targets = %d, want 1", len(targets))
	}
	hash := targets[0].hash
	cache := &ruleBackfillCache{
		Version:       ruleBackfillCacheVersion,
		PromptVersion: ruleBackfillPromptVersion,
		Items: map[string]ruleBackfillCached{
			hash: {
				Done:         true,
				Situation:    "when a cached gate closes",
				ScenarioTags: []string{entry.ScenarioSchedule},
				CompactText:  "Check the cached schedule and record the decision before closing",
			},
		},
	}
	cachePath := filepath.Join(dir, "cache.json")
	if err := saveRuleBackfillCache(cachePath, cache); err != nil {
		t.Fatalf("saveRuleBackfillCache: %v", err)
	}

	rep, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{
		StateDir: dir, CachePath: cachePath, Model: nil,
	})
	if err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	if rep.CacheHits != 1 || rep.ModelCalls != 0 || rep.UpdatedRules != 1 {
		t.Fatalf("unexpected cache report: %+v", rep)
	}
	loaded, lerr := ledger.LoadState(dir)
	if lerr != nil {
		t.Fatalf("ledger.LoadState: %v", lerr)
	}
	got := loaded.Resolve(r.ID)
	if got.Situation != "when a cached gate closes" || len(got.ScenarioTags) != 1 {
		t.Fatalf("cached metadata not applied: %+v", got)
	}
}

func TestRuleBackfillBadBatchDoesNotStopLaterBatches(t *testing.T) {
	dir := t.TempDir()
	bad := syntheticBackfillRule("lr-backfill-bad", "Bad batch synthetic rule", ledger.StatusProposed)
	good := syntheticBackfillRule("lr-backfill-good", "Good batch synthetic rule", ledger.StatusProposed)
	writeRuleBackfillFixture(t, dir, nil, map[string]*ledger.LedgerRule{bad.ID: bad, good.ID: good})

	m := &ruleBackfillTestModel{respond: func(objects []ruleBackfillObject) (string, error) {
		if len(objects) == 1 && strings.Contains(objects[0].Text, "Bad batch") {
			return `{"items":[`, nil
		}
		answer := ruleBackfillAnswer{Items: []ruleBackfillAnswerItem{{
			ObjectID:     objects[0].ObjectID,
			Situation:    "when a good synthetic gate closes",
			ScenarioTags: []string{entry.ScenarioVerifyGate},
			CompactText:  "Verify the good synthetic result and record it before closing",
		}}}
		raw, _ := json.Marshal(answer)
		return string(raw), nil
	}}
	rep, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{
		StateDir: dir, Model: m, BatchSize: 1,
	})
	if err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	if rep.UnreadableBatches != 1 || rep.UpdatedRules != 1 || rep.FailedObjects != 1 {
		t.Fatalf("unexpected failure-isolation report: %+v", rep)
	}
	ls, _ := ledger.LoadState(dir)
	if ls.Resolve(bad.ID).Situation != "" {
		t.Fatal("bad batch rule was partially applied")
	}
	if ls.Resolve(good.ID).Situation == "" {
		t.Fatal("later batch did not apply")
	}
}

func TestRuleBackfillHashChangesWithKeyText(t *testing.T) {
	a := ruleBackfillHash("rule", "id", "first synthetic text")
	b := ruleBackfillHash("rule", "id", "second synthetic text")
	if a == b {
		t.Fatal("hash did not change when key text changed")
	}
}

func TestRuleBackfillHashIncludesLanguageAndEligibilityState(t *testing.T) {
	ruleHash := func(r *ledger.LedgerRule, lang string) string {
		t.Helper()
		ls := ledger.NewState()
		ls.Rules[r.ID] = r
		targets := collectRuleBackfillTargets(&store.State{Entries: map[string]*entry.Entry{}}, ls, &RuleBackfillReport{}, lang)
		if len(targets) != 1 {
			t.Fatalf("targets = %d, want 1", len(targets))
		}
		return targets[0].hash
	}

	base := func() *ledger.LedgerRule {
		r := syntheticBackfillRule("lr-hash-state", "Check the synthetic gate", ledger.StatusProposed)
		r.Situation = "existing synthetic situation"
		r.CompactText = strings.Repeat("查", 10)
		return r
	}
	if got := ruleHash(base(), "zh-Hans"); got == ruleHash(base(), "en") {
		t.Fatal("cache hash did not change with language")
	}

	short := base()
	short.CompactText = "short"
	refined := base()
	if ruleHash(short, "zh-Hans") == ruleHash(refined, "zh-Hans") {
		t.Fatal("cache hash did not change when needCompact changed")
	}

	ordinary := base()
	edited := base()
	edited.UserEdited = true
	if ruleHash(ordinary, "zh-Hans") == ruleHash(edited, "zh-Hans") {
		t.Fatal("cache hash did not change with user_edited")
	}

	e := syntheticBackfillEntry("e-hash-state", "Check the synthetic gate")
	entryHash := func(lang string) string {
		t.Helper()
		targets := collectRuleBackfillTargets(
			&store.State{Entries: map[string]*entry.Entry{e.ID: e}},
			ledger.NewState(), &RuleBackfillReport{}, lang)
		if len(targets) != 1 {
			t.Fatalf("entry targets = %d, want 1", len(targets))
		}
		return targets[0].hash
	}
	before := entryHash("zh-Hans")
	e.Exception = "synthetic exception changed"
	afterException := entryHash("zh-Hans")
	if before == afterException {
		t.Fatal("entry cache hash did not change with exception")
	}
	e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "synthetic-project"}}
	if afterScope := entryHash("zh-Hans"); afterException == afterScope {
		t.Fatal("entry cache hash did not change with scope")
	}
}

func TestRuleBackfillCompactEligibilityAndAssembly(t *testing.T) {
	if !ruleBackfillCompactVague("") || !ruleBackfillCompactVague("short") {
		t.Fatal("empty and very short placeholders should be vague")
	}
	if ruleBackfillCompactVague(strings.Repeat("精", 10)) || ruleBackfillCompactVague(strings.Repeat("练", 15)) {
		t.Fatal("10-15 rune refined wording must not be classified as vague")
	}

	r := syntheticBackfillRule("lr-poles-protected", "Keep both synthetic branches", ledger.StatusActive)
	r.Situation = "existing synthetic situation"
	r.ScenarioTags = []string{entry.ScenarioDecisionTradeoff}
	r.CompactText = "short"
	r.Poles = []ledger.Pole{{When: "first branch", Choice: "act"}, {When: "second branch", Choice: "ask"}}
	ls := ledger.NewState()
	ls.Rules[r.ID] = r
	targets := collectRuleBackfillTargets(&store.State{Entries: map[string]*entry.Entry{}}, ls, &RuleBackfillReport{}, "en")
	if len(targets) != 0 {
		t.Fatalf("rule with Poles and otherwise complete metadata must not need compact rewrite: %+v", targets[0].object)
	}

	zh, ok := assembleRuleBackfillCompact(strings.Repeat("核", 80), "只读查询例外", "zh-Hans")
	if !ok || !strings.Contains(zh, "；例外：只读查询例外") || len([]rune(zh)) > ruleBackfillCompactMax {
		t.Fatalf("zh compact assembly invalid: ok=%v len=%d text=%q", ok, len([]rune(zh)), zh)
	}
	en, ok := assembleRuleBackfillCompact("Verify the synthetic result", "read-only stats", "en")
	if !ok || !strings.Contains(en, "; exception: read-only stats") || len([]rune(en)) > ruleBackfillCompactMax {
		t.Fatalf("en compact assembly invalid: ok=%v len=%d text=%q", ok, len([]rune(en)), en)
	}
	longException := strings.Repeat("例", ruleBackfillCompactMax+5)
	if _, ok := assembleRuleBackfillCompact("short body", longException, "zh-Hans"); ok {
		t.Fatal("an exception that cannot fit within the cap must reject the rewrite")
	}
}

const ruleBackfillColdEntryID = "e-backfill-cold-old"

func buildRuleBackfillColdTier(t *testing.T, dir string, hot ...*entry.Entry) {
	t.Helper()
	t.Setenv("ENKEEP_COLD_TIER", "on")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.Entries[ruleBackfillColdEntryID] = &entry.Entry{
		ID: ruleBackfillColdEntryID, Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
		Text: "Old synthetic ephemeral note for cold-tier selection", Status: entry.Candidate,
		Origin: entry.Behavior, Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
		First: "2026-01-01", Last: "2026-01-02", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "synthetic/old", Day: "2026-01-02"}},
	}
	for _, e := range hot {
		st.S.Entries[e.ID] = e
	}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save before Retier: %v", err)
	}
	if err := st.Retier("2026-12-14"); err != nil {
		st.Unlock()
		t.Fatalf("Retier: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func coldTierGeneration(t *testing.T, dir string) uint64 {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen cold store: %v", err)
	}
	defer st.Close()
	if !st.HasColdTier() || st.ColdLoaded() {
		t.Fatalf("expected unloaded cold tier: has=%v loaded=%v", st.HasColdTier(), st.ColdLoaded())
	}
	man := st.ColdManifest()
	if man == nil {
		t.Fatal("cold manifest missing")
	}
	return man.Generation
}

func assertRuleBackfillColdIntact(t *testing.T, dir string, generation uint64, coldFiles map[string][]byte) {
	t.Helper()
	afterFiles := snapshotDirectoryFiles(t, filepath.Join(dir, store.ColdDirName))
	if !reflect.DeepEqual(coldFiles, afterFiles) {
		t.Fatal("cold-tier files changed during backfill")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen after backfill: %v", err)
	}
	defer st.Close()
	if !st.HasColdTier() || st.ColdLoaded() {
		t.Fatalf("cold tier was loaded or removed: has=%v loaded=%v", st.HasColdTier(), st.ColdLoaded())
	}
	if man := st.ColdManifest(); man == nil || man.Generation != generation {
		t.Fatalf("cold generation changed: before=%d after=%v", generation, man)
	}
	if st.S.Entries[ruleBackfillColdEntryID] != nil {
		t.Fatal("cold entry was inlined into hot state")
	}
	st.Lock()
	_, ok, err := st.LookupColdOnly(ruleBackfillColdEntryID)
	st.Unlock()
	if err != nil || !ok {
		t.Fatalf("cold entry unreadable after backfill: ok=%v err=%v", ok, err)
	}
}

func TestRuleBackfillColdTierHotSavePreservesGeneration(t *testing.T) {
	dir := t.TempDir()
	hot := syntheticBackfillEntry("e-backfill-hot", "Verify the synthetic hot result before closing")
	hot.Last = "2026-12-10"
	buildRuleBackfillColdTier(t, dir, hot)
	generation := coldTierGeneration(t, dir)
	coldFiles := snapshotDirectoryFiles(t, filepath.Join(dir, store.ColdDirName))

	m := &ruleBackfillTestModel{}
	if _, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{StateDir: dir, Model: m}); err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	assertRuleBackfillColdIntact(t, dir, generation, coldFiles)

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open hot state: %v", err)
	}
	got := st.S.Entries[hot.ID]
	st.Close()
	if got == nil || got.Situation == "" || len(entryScenarioTags(got.Flags)) == 0 {
		t.Fatalf("hot entry was not updated: %+v", got)
	}
}

func TestRuleBackfillNoEntryChangeDoesNotTouchStateWithColdTier(t *testing.T) {
	dir := t.TempDir()
	hot := syntheticBackfillEntry("e-backfill-complete", "Complete synthetic hot metadata")
	hot.Last = "2026-12-10"
	hot.Situation = "existing synthetic situation"
	hot.Flags = []string{ruleBackfillScenarioFlag + entry.ScenarioReport}
	buildRuleBackfillColdTier(t, dir, hot)
	writeRuleBackfillFixture(t, dir, nil, map[string]*ledger.LedgerRule{
		"lr-backfill-rule-only": syntheticBackfillRule("lr-backfill-rule-only", "Rule-only synthetic update", ledger.StatusProposed),
	})
	generation := coldTierGeneration(t, dir)
	coldFiles := snapshotDirectoryFiles(t, filepath.Join(dir, store.ColdDirName))
	statePath := filepath.Join(dir, "state.json")
	beforeState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state before: %v", err)
	}

	if _, err := RunRuleBackfill(context.Background(), RuleBackfillOptions{
		StateDir: dir, Model: &ruleBackfillTestModel{},
	}); err != nil {
		t.Fatalf("RunRuleBackfill: %v", err)
	}
	afterState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state after: %v", err)
	}
	if !reflect.DeepEqual(beforeState, afterState) {
		t.Fatal("state.json changed when only ledger rules needed updates")
	}
	assertRuleBackfillColdIntact(t, dir, generation, coldFiles)
}

func TestRuleBackfillCancelBetweenBatchesKeepsColdTierIntact(t *testing.T) {
	dir := t.TempDir()
	a := syntheticBackfillEntry("e-backfill-cancel-a", "First synthetic cancel batch")
	b := syntheticBackfillEntry("e-backfill-cancel-b", "Second synthetic cancel batch")
	a.Last, b.Last = "2026-12-10", "2026-12-10"
	buildRuleBackfillColdTier(t, dir, a, b)
	generation := coldTierGeneration(t, dir)
	coldFiles := snapshotDirectoryFiles(t, filepath.Join(dir, store.ColdDirName))

	ctx, cancel := context.WithCancel(context.Background())
	m := &ruleBackfillTestModel{}
	m.respond = func(objects []ruleBackfillObject) (string, error) {
		cancel()
		answer := ruleBackfillAnswer{}
		for _, obj := range objects {
			answer.Items = append(answer.Items, ruleBackfillAnswerItem{
				ObjectID:     obj.ObjectID,
				Situation:    "when a canceled batch gate closes",
				ScenarioTags: []string{entry.ScenarioVerifyGate},
			})
		}
		raw, _ := json.Marshal(answer)
		return string(raw), nil
	}
	_, err := RunRuleBackfill(ctx, RuleBackfillOptions{StateDir: dir, Model: m, BatchSize: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	assertRuleBackfillColdIntact(t, dir, generation, coldFiles)

	st, oerr := store.Open(dir)
	if oerr != nil {
		t.Fatalf("reopen after cancellation: %v", oerr)
	}
	gotA := st.S.Entries[a.ID]
	gotB := st.S.Entries[b.ID]
	st.Close()
	if gotA == nil || gotA.Situation == "" {
		t.Fatalf("first committed batch missing update: %+v", gotA)
	}
	if gotB == nil {
		t.Fatal("second hot entry missing after cancellation")
	}
	if gotB.Situation != "" {
		t.Fatalf("unprocessed second batch changed: %+v", gotB)
	}
}
