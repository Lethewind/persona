package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const diagTestDay = "2026-10-27"

func diagWriteFixtureDir(t *testing.T, proposed int, withPortrait bool) string {
	t.Helper()
	dir := pr7WriteStateDir(t)
	if proposed > 0 {
		ls, err := loadLedgerFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < proposed; i++ {
			id := fmt.Sprintf("lr-b%09d", i)
			ls.Rules[id] = &ledger.LedgerRule{
				ID: id, Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
				Text:   fmt.Sprintf("Synthetic proposed boundary rule %02d", i),
				Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
			}
		}
		if err := ledger.SaveState(dir, ls); err != nil {
			t.Fatal(err)
		}
	}
	if withPortrait {
		p := portrait.New("en")
		added := false
		for i := range p.Sections {
			if p.Sections[i].Dimension != entry.PortraitDimGuardrails {
				continue
			}
			p.Sections[i].Claims = append(p.Sections[i].Claims, portrait.PortraitClaim{
				ID: "pt-cccccccccc", Dimension: entry.PortraitDimGuardrails,
				Text: "Synthetic portrait boundary wording", Status: entry.PortraitStatusProposed,
				SourceKind: "synthetic_fixture", UpdatedAt: diagTestDay,
			})
			added = true
			break
		}
		if !added {
			t.Fatal("guardrail portrait section not found")
		}
		if err := portrait.Save(dir, p); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func diagAddGoneEvidenceOverview(t *testing.T, dir string) {
	t.Helper()
	h, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Update(func(s *overview.State) (bool, error) {
		if s.Patterns == nil {
			s.Patterns = map[string]*overview.Pattern{}
		}
		s.Patterns["ov:aaaaaaaaaa"] = &overview.Pattern{
			ID: "ov:aaaaaaaaaa", Facet: string(entry.Interaction), Kind: overview.KindContract,
			Lifecycle: overview.Core, Hard: true, Polarity: overview.PolarityCheck,
			Text:        "Synthetic contract whose backing entry is absent",
			EvidenceIDs: []string{"i-missing00"}, ScenesCount: 2, SourcesCount: 2,
			UniqueQuotes: 2, ActiveWeeks: []string{"2026-W42"},
			Created: diagTestDay, UpdatedAt: diagTestDay,
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func diagSnapshotDir(t *testing.T, dir string) map[string][sha256.Size]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][sha256.Size]byte{}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[de.Name()] = sha256.Sum256(raw)
	}
	return out
}

func diagAssertSnapshotUnchanged(t *testing.T, dir string, before map[string][sha256.Size]byte) {
	t.Helper()
	after := diagSnapshotDir(t, dir)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("state directory changed during an offline refresh:\nbefore=%v\nafter=%v", before, after)
	}
}

func diagCaptureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	runErr := fn()
	os.Stdout = old
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), runErr
}

func diagReadTraceLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"id": true, "kind": true, "disposition": true, "slot": true,
		"exclude_reason": true, "covered_by": true, "wire_bytes": true,
	}
	var out []map[string]any
	for lineNo, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			if len(raw) == 0 {
				return nil
			}
			t.Fatalf("blank trace line %d", lineNo+1)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("trace line %d: %v", lineNo+1, err)
		}
		for key := range obj {
			if !allowed[key] {
				t.Fatalf("trace line %d has forbidden or unknown key %q", lineNo+1, key)
			}
		}
		out = append(out, obj)
	}
	return out
}

func diagTraceByID(lines []map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, line := range lines {
		id, _ := line["id"].(string)
		out[id] = line
	}
	return out
}

func TestExitTraceIDLineFieldsAreTextFree(t *testing.T) {
	typ := reflect.TypeOf(ExitTraceIDLine{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		jsonName := strings.Split(f.Tag.Get("json"), ",")[0]
		for _, name := range []string{f.Name, jsonName} {
			lower := strings.ToLower(name)
			for _, banned := range []string{"text", "quote", "summary", "title", "body", "preview", "wording", "content"} {
				if strings.Contains(lower, banned) {
					t.Fatalf("%s.%s (json %q) contains forbidden token %q", typ.Name(), f.Name, jsonName, banned)
				}
			}
		}
	}
	lines := makeExitTraceIDLines([]entry.ExitTraceItem{{
		ID: "lr-aaaaaaaaaa", Kind: "ledger_rule", Text: "must never be serialized",
		Disposition: entry.ExitDispRecallOnly, ExcludeReason: entry.ExitReasonPendingUserConfirm,
	}}, []memsrc.Candidate{})
	if len(lines) != 1 || lines[0].ID != "lr-aaaaaaaaaa" || lines[0].ExcludeReason != entry.ExitReasonPendingUserConfirm {
		t.Fatalf("unexpected converted trace: %+v", lines)
	}
	raw, err := marshalExitTraceIDLines(lines)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "must never be serialized") {
		t.Fatal("trace serialization leaked the source text")
	}
}

func TestReviewBundleTraceAndRefreshAreReadOnly(t *testing.T) {
	clearAuditOpsEnv(t)
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	dir := diagWriteFixtureDir(t, 25, false)
	diagAddGoneEvidenceOverview(t, dir)
	before := diagSnapshotDir(t, dir)

	out := t.TempDir()
	err := reviewBundleCmd([]string{
		"-state", dir, "-out", out, "-today", diagTestDay,
		"-promote-mode", "active", "-with-refresh",
	})
	if err != nil {
		t.Fatal(err)
	}
	diagAssertSnapshotUnchanged(t, dir, before)

	tracePath := filepath.Join(out, exitTraceIDsFile)
	lines := diagReadTraceLines(t, tracePath)
	byID := diagTraceByID(lines)
	if _, ok := byID["lr-scheme-a"]; !ok {
		t.Fatalf("trace lacks lr-scheme-a: %v", byID)
	}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("lr-b%09d", i)
		line, ok := byID[id]
		if !ok {
			t.Fatalf("trace lacks proposed rule %s (%d lines)", id, len(lines))
		}
		if line["disposition"] != entry.ExitDispUIOnly || line["exclude_reason"] != entry.ExitReasonPendingUserConfirm {
			t.Fatalf("proposed rule %s disposition=%v reason=%v", id, line["disposition"], line["exclude_reason"])
		}
	}
	if len(lines) < 28 {
		t.Fatalf("full trace has %d lines, want at least 28", len(lines))
	}

	// The trace file is deliberately not part of summary.files, so the legacy
	// summary bytes and artifact count remain stable.
	rawSummary, err := os.ReadFile(filepath.Join(out, "summary-v04.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSummary), exitTraceIDsFile) {
		t.Fatal("summary references the auxiliary trace file and would change legacy bytes")
	}
	var sum ReviewBundleSummary
	if err := json.Unmarshal(rawSummary, &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Files) != 7 {
		t.Fatalf("summary.files has %d entries, want the legacy 7", len(sum.Files))
	}
}

func TestReviewBundleDefaultArtifactsMatchLegacyEntryPoint(t *testing.T) {
	clearAuditOpsEnv(t)
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	dir := diagWriteFixtureDir(t, 0, false)
	out := t.TempDir()

	if err := reviewBundleCmd([]string{"-state", dir, "-out", out, "-today", diagTestDay}); err != nil {
		t.Fatal(err)
	}
	names := []string{
		"resident-v04.md", "principles-v04.md", "profile-v04.md", "entities-v04.md",
		"sensitive-v04.md", "coldstart-v04.md", "v05-acceptance.md", "summary-v04.json",
	}
	fromCLI := map[string][]byte{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		fromCLI[name] = raw
	}
	if _, err := generateReviewBundle(dir, out, "zh-Hans", 4096, diagTestDay, "", ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		want, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(fromCLI[name]) != string(want) {
			t.Fatalf("%s differs between default CLI and legacy entry point", name)
		}
	}
}

func TestHardevalStandingPromoteModeTraceAndReadOnlyRefresh(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	dir := diagWriteFixtureDir(t, 25, true)
	diagAddGoneEvidenceOverview(t, dir)
	before := diagSnapshotDir(t, dir)

	shadowTrace := filepath.Join(t.TempDir(), "shadow.jsonl")
	shadowOut, err := diagCaptureStdout(t, func() error {
		return hardevalStanding([]string{
			"-state", filepath.Join(dir, "state.json"), "-overview", filepath.Join(dir, "overview-state.json"),
			"-ledger", dir, "-portrait", dir, "-as-of", diagTestDay,
			"-room", "4096", "-promote-mode", "shadow", "-with-refresh", "-trace-out", shadowTrace,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	diagAssertSnapshotUnchanged(t, dir, before)

	activeOut, err := diagCaptureStdout(t, func() error {
		return hardevalStanding([]string{
			"-state", filepath.Join(dir, "state.json"), "-overview", filepath.Join(dir, "overview-state.json"),
			"-ledger", dir, "-portrait", dir, "-as-of", diagTestDay,
			"-room", "4096", "-promote-mode", "active", "-with-refresh",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	diagAssertSnapshotUnchanged(t, dir, before)

	noRefreshOut, err := diagCaptureStdout(t, func() error {
		return hardevalStanding([]string{
			"-state", filepath.Join(dir, "state.json"), "-overview", filepath.Join(dir, "overview-state.json"),
			"-ledger", dir, "-portrait", dir, "-as-of", diagTestDay,
			"-room", "4096", "-promote-mode", "shadow",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	const refreshedPatternID = "ov:pattern:aaaaaaaaaa"
	if !strings.Contains(noRefreshOut, refreshedPatternID) {
		t.Fatalf("unrefreshed report should contain %s", refreshedPatternID)
	}
	if strings.Contains(shadowOut, refreshedPatternID) {
		t.Fatalf("-with-refresh did not remove the evidence-gone pattern from the in-memory report")
	}

	standingPrefix := func(out string) string {
		if i := strings.Index(out, "  total:"); i >= 0 {
			return out[:i]
		}
		return out
	}
	if strings.Contains(standingPrefix(shadowOut), "lr-scheme-a") {
		t.Fatalf("shadow standing contains lr-scheme-a:\n%s", standingPrefix(shadowOut))
	}
	if !strings.Contains(standingPrefix(activeOut), "lr-scheme-a") {
		t.Fatalf("active standing lacks lr-scheme-a:\n%s", standingPrefix(activeOut))
	}

	byID := diagTraceByID(diagReadTraceLines(t, shadowTrace))
	scheme, ok := byID["lr-scheme-a"]
	if !ok {
		t.Fatalf("trace lacks lr-scheme-a: %v", byID)
	}
	if scheme["disposition"] == entry.ExitDispStanding {
		t.Fatalf("shadow scheme rule unexpectedly standing: %v", scheme)
	}
	if scheme["exclude_reason"] != entry.ExitReasonPendingUserConfirm {
		t.Fatalf("shadow scheme reason = %v, want %q", scheme["exclude_reason"], entry.ExitReasonPendingUserConfirm)
	}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("lr-b%09d", i)
		if _, ok := byID[id]; !ok {
			t.Fatalf("trace lacks proposed %s", id)
		}
	}
	ptLine, ok := byID["pt-cccccccccc"]
	if !ok {
		t.Fatalf("trace lacks portrait claim pt-cccccccccc (%d lines)", len(byID))
	}
	if ptLine["kind"] != memsrc.TraceKindGuardrail {
		t.Fatalf("portrait guardrail claim kind = %v, want %q", ptLine["kind"], memsrc.TraceKindGuardrail)
	}
	if !strings.Contains(shadowOut, "exit traces (id-only, non-standing):") {
		t.Fatal("diagnostic run did not print the full non-standing table")
	}
}

func TestHardevalStandingTraceKeepsDemotedTombstonedAndGuardrailCoverage(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	dir := t.TempDir()
	st := &store.State{ActiveDays: []string{diagTestDay}, Entries: map[string]*entry.Entry{}}
	rawState, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	ls := ledger.NewState()
	const (
		demotedID = "lr-dddddddddd"
		tombID    = "lr-eeeeeeeeee"
		guardID   = "lg-fffffffff0"
		catID     = "lr-1111111111"
		spaceID   = "lr-2222222222"
		coverA    = "lg-3333333333"
		coverB    = "lg-4444444444"
	)
	addRule := func(id string, kind ledger.RuleKind, status ledger.RuleStatus, text string) *ledger.LedgerRule {
		r := &ledger.LedgerRule{ID: id, Kind: kind, Scope: "global", Polarity: ledger.PolarityCheck, Text: text, Status: status, Origin: ledger.OriginUserAuthored, HardReason: ledger.HardUserConfirmed}
		ls.Rules[id] = r
		return r
	}
	addRule(demotedID, ledger.KindRule, ledger.StatusDemoted, "Synthetic demoted boundary rule")
	addRule(tombID, ledger.KindRule, ledger.StatusHard, "Synthetic tombstoned hard boundary rule")
	guard := addRule(guardID, ledger.KindGuardrail, ledger.StatusHard, "Synthetic standalone guardrail")
	guard.GuardrailExempt = true
	catRule := addRule(catID, ledger.KindRule, ledger.StatusHard, "Synthetic category-gated hard rule referencing clinic prescription dosage")
	catRule.Categories = []string{entry.CatHealth}
	spaceRule := addRule(spaceID, ledger.KindCognitivePattern, ledger.StatusHard, "Synthetic space-gated hard pattern")
	spaceRule.OriginSpace = "space-synthetic"
	for _, id := range []string{coverA, coverB} {
		r := addRule(id, ledger.KindGuardrail, ledger.StatusHard, "Synthetic duplicate guardrail wording")
		r.GuardrailExempt = true
		r.EvidenceIDs = []string{"i-shared0000"}
	}
	ls.RejectedLineages = []entry.LineageTombstone{{MarkedBy: "ledger_retire", LedgerRef: tombID}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	tracePath := filepath.Join(t.TempDir(), "standing-trace.jsonl")
	stdout, err := diagCaptureStdout(t, func() error {
		return hardevalStanding([]string{
			"-state", filepath.Join(dir, "state.json"), "-ledger", dir, "-as-of", diagTestDay,
			"-room", "16384", "-promote-mode", "active", "-trace-out", tracePath,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	byID := diagTraceByID(diagReadTraceLines(t, tracePath))

	demoted := byID[demotedID]
	if demoted["disposition"] != entry.ExitDispExcluded || demoted["exclude_reason"] != entry.ExitReasonDemotedByCounter {
		t.Fatalf("demoted trace = %v", demoted)
	}
	tombed := byID[tombID]
	if tombed["disposition"] != entry.ExitDispRecallOnly || tombed["exclude_reason"] != entry.ExitReasonPendingUserConfirm {
		t.Fatalf("tombstoned hard trace = %v", tombed)
	}
	loaded, err := loadLedgerFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	items := pr7Items(loaded.ExportAllWithPolicy(st, diagTestDay, ledgerPolicyFor("active")))
	if item := items[tombID]; !item.StandingDisqualified {
		t.Fatalf("tombstoned hard projection is not disqualified: %+v", item)
	}
	if guard := byID[guardID]; guard["kind"] != memsrc.TraceKindGuardrail {
		t.Fatalf("guardrail trace = %v", guard)
	}
	for _, id := range []string{catID, spaceID} {
		line := byID[id]
		if line["disposition"] != entry.ExitDispRecallOnly || line["exclude_reason"] != entry.ExitReasonSensitiveSceneGated {
			t.Fatalf("category/space gated trace %s = %v", id, line)
		}
	}
	covered := false
	for _, id := range []string{coverA, coverB} {
		line := byID[id]
		if line["disposition"] == entry.ExitDispCoveredByStanding {
			covered = true
			if line["covered_by"] == "" {
				t.Fatalf("covered guardrail %s has empty covered_by: %v", id, line)
			}
		}
	}
	if !covered {
		t.Fatalf("duplicate guardrails were not coverage-deduplicated: %v / %v", byID[coverA], byID[coverB])
	}
	for _, id := range []string{demotedID, tombID, guardID, catID, spaceID, coverA, coverB} {
		if !strings.Contains(stdout, id) {
			t.Fatalf("non-standing table does not mention %s", id)
		}
	}
}

func TestHardevalDefaultBytesUnaffectedByAmbientPromoteMode(t *testing.T) {
	dir := pr7WriteStateDir(t)
	run := func() string {
		out, err := diagCaptureStdout(t, func() error {
			return hardevalStanding([]string{
				"-state", filepath.Join(dir, "state.json"), "-ledger", dir, "-as-of", diagTestDay, "-room", "4096",
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	clean := run()
	t.Setenv(curate.StandingAutoPromoteEnv, "active")
	withAmbientActive := run()
	if clean != withAmbientActive {
		t.Fatal("ambient promotion mode changed the legacy report even though no new option was supplied")
	}
}

func TestHardevalStandingDefaultOutputGoldenEmptyState(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	dir := t.TempDir()
	st := &store.State{
		ActiveDays: []string{diagTestDay},
		Entries:    map[string]*entry.Entry{},
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) string {
		out, err := diagCaptureStdout(t, func() error {
			args := []string{"-state", statePath, "-as-of", diagTestDay}
			return hardevalStanding(append(args, extra...))
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := "standing set, room 4096 bytes:\n" +
		"  total: 0 lines, 0/4096 bytes (unused 4096 B), lowest score 1000, clipped 0\n" +
		"  buckets: hot=0 (0 B), guardrail=0 (0 B), profile=0 (0 B), principle=0 (0 B), contract=0 (0 B)\n" +
		"  contract polarities: map[] | principle dimensions: map[]\n\n" +
		"patterns:\n"
	if got := run(); got != want {
		t.Fatalf("default output changed:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	if got := run("-with-refresh=false"); got != want {
		t.Fatalf("explicitly disabled refresh changed default output:\n%s", got)
	}
}
