package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

var splitTestNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func splitTestEntry(id string, rows int, era string) *entry.Entry {
	e := &entry.Entry{ID: id, Facet: entry.Workflow, Grain: entry.Action, Text: "synthetic note for " + id}
	for i := 0; i < rows; i++ {
		e.Evidence = append(e.Evidence, entry.Evidence{
			Source:  "S1",
			Ref:     "chat/chat-alpha",
			Day:     fmt.Sprintf("2026-02-%02d", i+1),
			N:       i + 1,
			Speaker: "user-a",
			Role:    "user",
			Quote:   fmt.Sprintf("sample line %d about %s", i, id),
			Era:     era,
		})
	}
	return e
}

// seedSplitStore opens dir and fills every domain the split layout moves out, then saves one state.json.
func seedSplitStore(t *testing.T, dir string) *Store {
	t.Helper()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return splitTestNow }
	st.Lock()
	defer st.Unlock()
	for i := 1; i <= 12; i++ {
		era := ""
		if i%5 == 0 {
			era = entry.EraHistory
		}
		st.PutNewEntry(splitTestEntry(fmt.Sprintf("entry-%03d", i), i%4, era))
	}
	retired := splitTestEntry("entry-013", 3, "")
	retired.Deleted = true
	st.PutNewEntry(retired)
	s := st.S
	s.SeenSessions = map[string]*SeenSession{
		"session-hot": {Title: "proj-001 work", Agent: "agent-a", Updated: splitTestNow.Add(-48 * time.Hour), Last: "2026-02-27"},
		"session-old": {Title: "proj-001 earlier", Agent: "agent-a", Updated: splitTestNow.AddDate(0, -5, 0), Last: "2025-10-01"},
	}
	s.SessionHistory = map[string]*HistoryRead{"2026-02-27": {At: "2026-02-27T10:00:00Z", Offered: true}}
	s.Triage = map[string]*TriageTag{
		"chat-alpha": {Chat: "chat-alpha", Fingerprint: "fp-1", Admit: "yes", Category: "work", Relevance: 3, At: "2026-02-25T08:00:00Z"},
	}
	s.Exits.Projects = []entry.KBProject{{ID: "proj-001", Name: "Project One", Aliases: []string{"p1"}, Dirs: []string{"/work/proj-001"}}}
	s.DirtyRecordings = map[string]string{"rec-001": "kb.changed:minutes_updated"}
	s.Digs = []entry.Dig{{ID: "dig-001", Signal: "keyword", Ref: "agents/host-a/session-hot", Day: "2026-02-27", At: "2026-02-27T11:00:00Z", HitSeq: 4, Hit: "word", Decision: "dig", Entries: []string{"entry-001"}}}
	s.Corrections = []entry.Correction{{ID: "corr-001", At: "2026-02-26T09:00:00Z", Day: "2026-02-26", Source: "S1", Ref: "chat/chat-alpha", Quote: "not like that", Entry: "entry-002"}}
	s.Applied = []*Applied{{ID: "A-0001", Proposal: "K-0001", Run: "run-001", At: "2026-02-27T12:00:00Z", Kind: "note", Entity: "proj-001",
		Before: json.RawMessage(`{"title":"a"}`), After: json.RawMessage(`{"title":"b"}`), Update: json.RawMessage(`{"id":"proj-001"}`), StateSum: "sum-1"}}
	s.Admitted = map[string][]string{"2026-02-27": {"chat/chat-alpha", "chat/chat-beta"}}
	s.Runs = []*Run{
		{ID: "run-001", Kind: "daily", Period: "2026-02-27", Started: "2026-02-27T01:00:00Z", Finished: "2026-02-27T01:05:00Z", Counts: map[string]int{"entries": 3}, Report: "# Daily\nsynthetic report body\n"},
		{ID: "run-002", Kind: "weekly", Period: "2026-W09", Started: "2026-02-28T01:00:00Z", Counts: map[string]int{}, Notes: []string{"note-a"}},
	}
	s.ForgetEpoch = 3
	s.ForgottenSources = map[string]uint64{"chat/chat-old": 2}
	s.AuthoritativeReadEpochs = map[string]uint64{"chat/chat-alpha@2026-02-27": 3}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	return st
}

func splitFingerprint(t *testing.T, st *State) *SplitFingerprint {
	t.Helper()
	fp, err := ComputeSplitFingerprint(st, splitTestNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func splitFileSum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func splitTopLevel(t *testing.T, dir string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	return top
}

func migrateSplit(t *testing.T, st *Store, o SplitMigrateOptions) (*SplitMigrateReport, error) {
	t.Helper()
	st.Lock()
	defer st.Unlock()
	return st.MigrateToSplit(o)
}

func TestStateSplitAutoMigrate_ZeroLossAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	stances := filepath.Join(dir, "stances-state.json")
	if err := os.WriteFile(stances, []byte(`{"version":1,"stances":{"proj-001":"steady"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stancesSum := splitFileSum(t, stances)
	st := seedSplitStore(t, dir)
	before := splitFingerprint(t, st.S)

	rep, err := migrateSplit(t, st, SplitMigrateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Migrated || !st.SplitActive() {
		t.Fatalf("migration report = %+v, active = %v", rep, st.SplitActive())
	}
	if !rep.StancesUnchanged || splitFileSum(t, stances) != stancesSum {
		t.Fatal("stances-state.json changed")
	}
	if rep.Backup == "" {
		t.Fatal("no backup of the single-file state")
	}
	if _, err := os.Stat(rep.Backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if d := before.Diff(rep.Fingerprint); d != "" {
		t.Fatalf("baseline differs from the state: %s", d)
	}
	for _, f := range []string{SplitManifestName, LedgerGraphFile, LedgerSeenSessionsFile, LedgerSeenArchiveFile, LedgerTriageFile,
		LedgerKBProjectsFile, LedgerDirtyRecordingsFile, LedgerDigsFile, LedgerCorrectionsFile, LedgerAppliedFile,
		LedgerAdmittedFile, LedgerRunsIndexFile, LedgerEpochsFile, "archive/run-reports/run-001.md"} {
		if _, err := os.Stat(splitPath(dir, f)); err != nil {
			t.Fatalf("split file %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "corrections.jsonl")); err == nil {
		t.Fatal("the split wrote the settle corrections.jsonl")
	}
	top := splitTopLevel(t, dir)
	if wantMRV := fmt.Sprintf("%d", SplitReaderVersion); string(top["min_reader_version"]) != wantMRV {
		t.Fatalf("min_reader_version = %s, want %s", top["min_reader_version"], wantMRV)
	}
	if _, ok := top[splitCoreMarkKey]; !ok {
		t.Fatal("split state.json has no split mark")
	}
	for _, k := range []string{"graph", "seen_sessions", "session_history", "triage", "dirty_recordings", "digs", "corrections", "applied", "admitted", "runs", "forget_epoch", "forgotten_sources"} {
		if _, ok := top[k]; ok {
			t.Fatalf("split state.json still holds %q", k)
		}
	}
	man, err := ReadSplitManifest(dir)
	if err != nil || man == nil {
		t.Fatalf("manifest: %v", err)
	}
	if man.SchemaVersion != SplitSchemaVersion || man.MinReaderVersion != SplitReaderVersion || man.Baseline == nil {
		t.Fatalf("manifest = %+v", man)
	}
	for f, row := range man.Files {
		if row.SHA256 != splitFileSum(t, splitPath(dir, f)) {
			t.Fatalf("manifest sha256 of %s does not match the file", f)
		}
	}

	// Idempotent: a second migration does nothing, and a save without changes rewrites no sidecar.
	again, err := migrateSplit(t, st, SplitMigrateOptions{})
	if err != nil || !again.AlreadySplit || again.Migrated {
		t.Fatalf("second migration = %+v, %v", again, err)
	}
	evPath := evidenceGenPath(dir, man.Evidence.Gen)
	evSum := splitFileSum(t, evPath)
	ledgerSum := splitFileSum(t, splitPath(dir, LedgerDigsFile))
	st.Lock()
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	if splitFileSum(t, evPath) != evSum || splitFileSum(t, splitPath(dir, LedgerDigsFile)) != ledgerSum {
		t.Fatal("a save without changes rewrote a sidecar")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopened (serving) and offline loads see exactly the state that was split.
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if !re.SplitActive() {
		t.Fatal("reopened store is not split")
	}
	if d := before.Diff(splitFingerprint(t, re.S)); d != "" {
		t.Fatalf("reopened state differs: %s", d)
	}
	if re.S.MinReaderVersion > CurrentReaderVersion {
		t.Fatalf("in-memory min_reader_version = %d", re.S.MinReaderVersion)
	}
	if got := re.S.Runs[0].Report; got != "# Daily\nsynthetic report body\n" {
		t.Fatalf("run report = %q", got)
	}
	off, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	off.init(splitTestNow)
	if d := before.Diff(splitFingerprint(t, off)); d != "" {
		t.Fatalf("offline load differs: %s", d)
	}

	// A change after the split goes through the sidecars and is read back.
	re.Lock()
	re.Now = func() time.Time { return splitTestNow }
	e := re.MutateEntry("entry-003")
	e.Evidence = append(e.Evidence, entry.Evidence{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-02-28", N: 9, Role: "user", Quote: "one more line"})
	re.S.Digs = append(re.S.Digs, entry.Dig{ID: "dig-002", Signal: "keyword", Ref: "agents/host-a/session-hot", Day: "2026-02-28", Decision: "skip"})
	if err := re.Save(); err != nil {
		t.Fatal(err)
	}
	changed := splitFingerprint(t, re.S)
	re.Unlock()
	re2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re2.Close()
	if d := changed.Diff(splitFingerprint(t, re2.S)); d != "" {
		t.Fatalf("change after the split not read back: %s", d)
	}
	if n := len(re2.S.Entries["entry-003"].Evidence); n != 4 {
		t.Fatalf("entry-003 evidence rows = %d, want 4", n)
	}
}

func TestStateSplitCrashRecovery(t *testing.T) {
	stop := errors.New("synthetic crash")
	for _, tc := range []struct {
		name string
		o    SplitMigrateOptions
	}{
		{"after sidecars", SplitMigrateOptions{AfterSidecarsHook: func() error { return stop }}},
		{"before swap", SplitMigrateOptions{BeforeSwapHook: func() error { return stop }}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st := seedSplitStore(t, dir)
			before := splitFingerprint(t, st.S)
			stateSum := splitFileSum(t, filepath.Join(dir, "state.json"))
			if _, err := migrateSplit(t, st, tc.o); !errors.Is(err, stop) {
				t.Fatalf("migration error = %v, want the synthetic crash", err)
			}
			if st.SplitActive() {
				t.Fatal("an aborted migration left the store split")
			}
			if splitFileSum(t, filepath.Join(dir, "state.json")) != stateSum {
				t.Fatal("an aborted migration changed state.json")
			}
			for _, f := range []string{SplitManifestName, splitPendingStateName} {
				if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
					t.Fatalf("an aborted migration left %s", f)
				}
			}
			st.Close()
			re, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer re.Close()
			if re.SplitActive() {
				t.Fatal("reopened after an aborted migration as split")
			}
			if d := before.Diff(splitFingerprint(t, re.S)); d != "" {
				t.Fatalf("state after an aborted migration differs: %s", d)
			}
		})
	}

	t.Run("killed before swap", func(t *testing.T) {
		// A process killed between the manifest and the swap leaves the manifest and the pending core behind.
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		before := splitFingerprint(t, st.S)
		var pending []byte
		_, err := migrateSplit(t, st, SplitMigrateOptions{BeforeSwapHook: func() error {
			b, rerr := os.ReadFile(filepath.Join(dir, splitPendingStateName))
			pending = b
			if rerr != nil {
				return rerr
			}
			return stop
		}})
		if !errors.Is(err, stop) || len(pending) == 0 {
			t.Fatalf("migration error = %v, pending %d bytes", err, len(pending))
		}
		st.Close()
		if err := os.WriteFile(filepath.Join(dir, splitPendingStateName), pending, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SplitManifestName), []byte(`{"schema_version":3,"min_reader_version":3,"files":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		re, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if re.SplitActive() {
			t.Fatal("a single-file state.json opened as split")
		}
		if _, err := os.Stat(filepath.Join(dir, splitPendingStateName)); err == nil {
			t.Fatal("the pending core was not removed on open")
		}
		if d := before.Diff(splitFingerprint(t, re.S)); d != "" {
			t.Fatalf("state after a killed migration differs: %s", d)
		}
		re.Now = func() time.Time { return splitTestNow }
		if rep, err := migrateSplit(t, re, SplitMigrateOptions{}); err != nil || !rep.Migrated {
			t.Fatalf("migration after a killed one = %+v, %v", rep, err)
		}
		re.Close()
	})

	t.Run("torn sidecar appends", func(t *testing.T) {
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
			t.Fatal(err)
		}
		st.Lock()
		e := st.MutateEntry("entry-007")
		e.Evidence = append(e.Evidence, entry.Evidence{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-02-28", N: 7, Role: "user", Quote: "appended line"})
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		committed := splitFingerprint(t, st.S)
		gen := st.split.ev.gen
		st.Unlock()
		st.Close()
		// A later save crashed mid-append: a partial record past the committed length, a torn JSONL line.
		for _, f := range []string{evidenceGenPath(dir, gen), splitPath(dir, LedgerDigsFile), splitPath(dir, LedgerAppliedFile)} {
			fh, err := os.OpenFile(f, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fh.WriteString(`{"id":"entry-001","ev":[{"source":"S1"`); err != nil {
				t.Fatal(err)
			}
			fh.Close()
		}
		re, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if d := committed.Diff(splitFingerprint(t, re.S)); d != "" {
			t.Fatalf("torn appends changed the state: %s", d)
		}
		re.Now = func() time.Time { return splitTestNow }
		re.Lock()
		e2 := re.MutateEntry("entry-007")
		e2.Text = "edited after a torn append"
		if err := re.Save(); err != nil {
			t.Fatal(err)
		}
		edited := splitFingerprint(t, re.S)
		re.Unlock()
		re.Close()
		re2, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer re2.Close()
		if d := edited.Diff(splitFingerprint(t, re2.S)); d != "" {
			t.Fatalf("save after a torn append not read back: %s", d)
		}
	})

	t.Run("staged history entries", func(t *testing.T) {
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
			t.Fatal(err)
		}
		h := splitTestEntry("entry-h01", 2, entry.EraHistory)
		st.Lock()
		if err := st.StageHistoryEntries([]*entry.Entry{h}); err != nil {
			t.Fatal(err)
		}
		st.PutNewEntry(h)
		st.Unlock()
		st.Close() // killed before the checkpoint save
		re, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := re.S.Entries["entry-h01"]
		if got == nil || len(got.Evidence) != 2 {
			t.Fatalf("staged history entry not recovered: %+v", got)
		}
		re.Lock()
		if err := re.Save(); err != nil {
			t.Fatal(err)
		}
		re.Unlock()
		if n := re.HistoryStagedBytes(); n != 0 {
			t.Fatalf("staging log after a covering save = %d bytes, want 0", n)
		}
		re.Close()
	})
}

func TestStateRehydrate_RoundTripZeroLoss(t *testing.T) {
	dir := t.TempDir()
	st := seedSplitStore(t, dir)
	before := splitFingerprint(t, st.S)
	baseVersion := st.S.MinReaderVersion
	if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	splitSum := splitFileSum(t, filepath.Join(dir, "state.json"))

	dry, err := RehydrateSplit(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if !dry.Split || !dry.DryRun || dry.Rehydrated {
		t.Fatalf("dry run = %+v", dry)
	}
	if splitFileSum(t, filepath.Join(dir, "state.json")) != splitSum || !SplitManifestExists(dir) {
		t.Fatal("a dry run changed the split state")
	}

	rep, err := RehydrateSplit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Rehydrated || !rep.Equal || !rep.RemovedSplit {
		t.Fatalf("rehydrate = %+v", rep)
	}
	if rep.Before.LiveEntriesSHA256 != rep.After.LiveEntriesSHA256 || rep.Before.LiveEntries != rep.After.LiveEntries {
		t.Fatal("live entries differ after rehydration")
	}
	if SplitManifestExists(dir) {
		t.Fatal("split-manifest.json left beside the single state.json")
	}
	for _, d := range []string{LedgerDirName, EvidenceDirName} {
		if _, err := os.Stat(filepath.Join(dir, d)); err == nil {
			t.Fatalf("%s left beside the single state.json", d)
		}
	}
	top := splitTopLevel(t, dir)
	if _, ok := top[splitCoreMarkKey]; ok {
		t.Fatal("rehydrated state.json still carries the split mark")
	}
	var mrv int
	if raw, ok := top["min_reader_version"]; ok {
		if err := json.Unmarshal(raw, &mrv); err != nil {
			t.Fatal(err)
		}
	}
	if mrv != baseVersion || checkMinReaderVersion(mrv) != nil {
		t.Fatalf("rehydrated min_reader_version = %d, want %d (readable by a single-file reader)", mrv, baseVersion)
	}
	single, err := LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	single.init(splitTestNow)
	if d := before.Diff(splitFingerprint(t, single)); d != "" {
		t.Fatalf("round trip lost data: %s", d)
	}
	if single.Runs[0].Report == "" {
		t.Fatal("run report not inline again")
	}
	if !reflect.DeepEqual(single.Exits.Projects, []entry.KBProject{{ID: "proj-001", Name: "Project One", Aliases: []string{"p1"}, Dirs: []string{"/work/proj-001"}}}) {
		t.Fatalf("kb projects = %+v", single.Exits.Projects)
	}
	again, err := RehydrateSplit(dir, false)
	if err != nil || again.Split || again.Rehydrated {
		t.Fatalf("rehydrating a single state.json = %+v, %v", again, err)
	}
}

func TestMinReaderVersionRejectsDowngrade(t *testing.T) {
	dir := t.TempDir()
	st := seedSplitStore(t, dir)
	if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	statePath := filepath.Join(dir, "state.json")
	var mrv int
	if err := json.Unmarshal(splitTopLevel(t, dir)["min_reader_version"], &mrv); err != nil {
		t.Fatal(err)
	}
	// A binary that predates the split reads min_reader_version against its own reader version and refuses.
	if mrv <= CurrentReaderVersion || checkMinReaderVersion(mrv) == nil {
		t.Fatalf("split min_reader_version = %d does not stop a single-file reader", mrv)
	}

	// Without its manifest the split core is refused, never read as a state missing its tables.
	if err := os.Rename(filepath.Join(dir, SplitManifestName), filepath.Join(dir, SplitManifestName+".aside")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "min_reader_version") {
		t.Fatalf("Open without the manifest = %v, want a min_reader_version error", err)
	}
	if _, err := Load(statePath); err == nil || !strings.Contains(err.Error(), "min_reader_version") {
		t.Fatalf("Load without the manifest = %v, want a min_reader_version error", err)
	}
	if err := os.Rename(filepath.Join(dir, SplitManifestName+".aside"), filepath.Join(dir, SplitManifestName)); err != nil {
		t.Fatal(err)
	}

	// A version beyond the split layout is refused even with a manifest.
	future := t.TempDir()
	futureVer := SplitReaderVersion + 1
	if err := os.WriteFile(filepath.Join(future, SplitManifestName), []byte(fmt.Sprintf(`{"schema_version":%d,"min_reader_version":%d}`, futureVer, futureVer)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(future, "state.json"), []byte(fmt.Sprintf(`{"version":2,"min_reader_version":%d,"installed":"2026-03-01T00:00:00Z"}`, futureVer)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(future); err == nil || !strings.Contains(err.Error(), "min_reader_version") {
		t.Fatalf("Open of a future state = %v", err)
	}

	// After state-rehydrate the single-file reader accepts the state again.
	if _, err := RehydrateSplit(dir, false); err != nil {
		t.Fatal(err)
	}
	mrv = 0
	if raw, ok := splitTopLevel(t, dir)["min_reader_version"]; ok {
		if err := json.Unmarshal(raw, &mrv); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkMinReaderVersion(mrv); err != nil {
		t.Fatalf("rehydrated state refused by a single-file reader: %v", err)
	}
}

func TestEvidenceSidecar_LazyLoadAndQuoteResolution(t *testing.T) {
	dir := t.TempDir()
	// An active quotes sidecar: the saves externalize inline quotes into it.
	if err := os.WriteFile(filepath.Join(dir, QuotesSidecarFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := seedSplitStore(t, dir)
	inline := map[string][]entry.Evidence{}
	for id, e := range st.S.Entries {
		inline[id] = append([]entry.Evidence(nil), e.Evidence...)
	}
	inlineQuotes := map[string][]string{}
	for id, rows := range inline {
		for _, ev := range rows {
			inlineQuotes[id] = append(inlineQuotes[id], st.S.QuoteOf(ev))
		}
	}
	if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := st.EvidenceReadCount(); n != 0 {
		t.Fatalf("a serving store read evidence from disk %d times", n)
	}
	st.Close()
	path := filepath.Join(dir, "state.json")
	lazy, err := LoadHotReadOnlyLazyEvidence(path)
	if err != nil {
		t.Fatal(err)
	}
	full, err := LoadHotReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}

	// Paging reads the representative row only: no evidence/ read.
	external := 0
	for id, e := range lazy.Entries {
		if e.Text == "" {
			t.Fatalf("%s has no text", id)
		}
		if len(inline[id]) >= evidenceExternalMin {
			external++
			if len(e.Evidence) != 1 {
				t.Fatalf("%s carries %d rows in a lazy load, want the representative one", id, len(e.Evidence))
			}
		}
	}
	if external == 0 {
		t.Fatal("no entry has externalized evidence")
	}
	if n := lazy.EvidenceDiskReads(); n != 0 {
		t.Fatalf("paging read evidence from disk %d times", n)
	}

	for id, want := range inline {
		e := lazy.Entries[id]
		got := lazy.EntryEvidence(e)
		if len(got) != len(want) {
			t.Fatalf("%s: %d rows, want %d", id, len(got), len(want))
		}
		fe := full.Entries[id]
		if !reflect.DeepEqual(got, full.EntryEvidence(fe)) || !reflect.DeepEqual(got, fe.Evidence) {
			t.Fatalf("%s: lazy evidence differs from the hydrated evidence", id)
		}
		for i, ev := range got {
			if q := lazy.QuoteOf(ev); q != inlineQuotes[id][i] {
				t.Fatalf("%s row %d quote = %q, want %q", id, i, q, inlineQuotes[id][i])
			}
		}
	}
	if lazy.EvidenceDiskReads() == 0 {
		t.Fatal("EntryEvidence did not read the sidecar for externalized entries")
	}
	if n := full.EvidenceDiskReads(); n != 0 {
		t.Fatalf("a hydrated load read evidence from disk %d times", n)
	}
}

// TestSplitSave_EncodesOnlyChangedEvidence checks that a split save encodes only the evidence records of entries that
// changed since the previous save, and skips the graph file while the sealed graph is unchanged.
func TestSplitSave_EncodesOnlyChangedEvidence(t *testing.T) {
	dir := t.TempDir()
	st := seedSplitStore(t, dir)
	if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	st.Lock()
	ev := st.split.ev
	external := 0
	for _, e := range st.S.Entries {
		if evidenceExternal(e) {
			external++
		}
	}
	save := func(want int, why string) {
		t.Helper()
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if ev.lastEncoded != want {
			st.Unlock()
			t.Fatalf("%s: encoded %d evidence records, want %d", why, ev.lastEncoded, want)
		}
	}
	st.ReadProjection(splitTestNow)
	save(external, "first save after publishing")
	save(0, "unchanged save")
	if st.split.graphPtr == nil || st.split.graphPtr != st.S.Graph {
		st.Unlock()
		t.Fatal("an unchanged sealed graph is not remembered")
	}

	e := st.MutateEntry("entry-003")
	e.Evidence = append(e.Evidence, entry.Evidence{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-03-01", N: 9, Role: "user"})
	save(1, "one entry mutated after the publish")
	save(1, "a mutated entry that is not published yet is encoded again")
	st.ReadProjection(splitTestNow)
	save(1, "the published copy is new to the sidecar")
	save(0, "unchanged save after the publish")

	g := st.MutateGraph()
	g.NextNode++
	save(0, "a graph change")
	if st.split.graphPtr != nil {
		st.Unlock()
		t.Fatal("an unsealed graph must be encoded on every save")
	}
	// Every evidenceFullRescanEvery-th diff encodes every record again.
	for ev.diffs != evidenceFullRescanEvery-1 {
		save(0, "unchanged save")
	}
	save(external, "periodic full rescan")
	st.Unlock()

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if got := len(re.S.Entries["entry-003"].Evidence); got != 4 {
		t.Fatalf("entry-003 has %d evidence rows after reopening, want 4", got)
	}
	if re.S.Graph == nil || re.S.Graph.NextNode != g.NextNode {
		t.Fatalf("graph change lost: %+v", re.S.Graph)
	}
}

func seedRichSyntheticSplitStore(t *testing.T, dir string) *Store {
	t.Helper()
	st := seedSplitStore(t, dir)
	st.Lock()
	defer st.Unlock()

	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}
	// Populate > evidenceSparseEvery externalized entries across statuses to exercise multi-block sparse indices.
	for i := 20; i <= 105; i++ {
		rows := (i % 4) + 1
		era := ""
		if i%9 == 0 {
			era = entry.EraHistory
		}
		e := splitTestEntry(fmt.Sprintf("entry-%03d", i), rows, era)
		e.Status = statuses[i%len(statuses)]
		if i%11 == 0 {
			e.Deleted = true
		}
		st.PutNewEntry(e)
	}
	st.S.Graph = &Graph{
		Nodes: map[string]*Node{
			"n-proj-1": {ID: "n-proj-1", Type: "project", Name: "proj-001", Status: "active"},
		},
		Assertions: map[string]*Assertion{
			"a-1": {ID: "a-1", S: "n-proj-1", P: "uses", O: "n-proj-1", Status: "active"},
		},
		NextNode: 2,
	}
	// Add a pre-archived run (empty inline report whose body already lives in archive/run-reports).
	st.S.Runs = append(st.S.Runs, &Run{
		ID:       "run-archived",
		Kind:     "daily",
		Period:   "2026-01-15",
		Started:  "2026-01-15T01:00:00Z",
		Finished: "2026-01-15T01:02:00Z",
	})
	if err := os.MkdirAll(filepath.Join(dir, "archive", "run-reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "archive", "run-reports", "run-archived.md"), []byte("# Archived\nkept body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestVerifySplitStateStreaming_ExactEquivalence(t *testing.T) {
	dir := t.TempDir()
	st := seedRichSyntheticSplitStore(t, dir)
	if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Persist a KBProjectsCache alongside Projects to verify cache fields do not perturb fingerprint equivalence.
	if _, err := st.UpdateKBProjectsFile(nil, &KBProjectsCache{
		FullReconciledAt: "2026-03-01T12:00:00Z",
		Entries:          []KBProjectCacheEntry{{ID: "proj-001", Name: "Project One"}},
	}); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(dir, "state.json")
	streamFP, err := verifySplitStateStreaming(dir, statePath, splitTestNow)
	if err != nil {
		t.Fatalf("verifySplitStateStreaming: %v", err)
	}
	fullState, err := loadSplitStateFile(dir, statePath, splitTestNow)
	if err != nil {
		t.Fatalf("loadSplitStateFile: %v", err)
	}
	fullFP, err := ComputeSplitFingerprint(fullState, splitTestNow, nil)
	if err != nil {
		t.Fatalf("ComputeSplitFingerprint: %v", err)
	}
	if !reflect.DeepEqual(streamFP, fullFP) {
		t.Fatalf("streaming fingerprint != full fingerprint\nstream=%+v\nfull=  %+v\ndiff=%s", streamFP, fullFP, streamFP.Diff(fullFP))
	}

	// Mutate an entry after migration so the evidence sidecar grows an unsorted tail, then re-verify equivalence.
	st.Lock()
	e := st.MutateEntry("entry-025")
	e.Evidence = append(e.Evidence, entry.Evidence{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-03-01", N: 99, Role: "user", Quote: "tail row"})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	streamTailFP, err := verifySplitStateStreaming(dir, statePath, splitTestNow)
	if err != nil {
		t.Fatalf("verifySplitStateStreaming with tail: %v", err)
	}
	fullTailState, err := loadSplitStateFile(dir, statePath, splitTestNow)
	if err != nil {
		t.Fatalf("loadSplitStateFile with tail: %v", err)
	}
	fullTailFP, err := ComputeSplitFingerprint(fullTailState, splitTestNow, nil)
	if err != nil {
		t.Fatalf("ComputeSplitFingerprint with tail: %v", err)
	}
	if !reflect.DeepEqual(streamTailFP, fullTailFP) {
		t.Fatalf("streaming tail fingerprint != full tail fingerprint\nstream=%+v\nfull=  %+v\ndiff=%s", streamTailFP, fullTailFP, streamTailFP.Diff(fullTailFP))
	}
}

func TestVerifySplitStateStreaming_TamperDetectionAndRollback(t *testing.T) {
	tampers := []struct {
		name   string
		tamper func(t *testing.T, dir string)
	}{
		{
			name: "evidence_jsonl",
			tamper: func(t *testing.T, dir string) {
				p := evidenceGenPath(dir, 1)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				nb := strings.Replace(string(b), "sample line 0", "tampered line", 1)
				if nb == string(b) {
					t.Fatal("failed to locate target string in evidence sidecar")
				}
				if err := os.WriteFile(p, []byte(nb), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "evidence_idx",
			tamper: func(t *testing.T, dir string) {
				p := evidenceIdxPath(dir, 1)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				var idx evidenceIndexFile
				if err := json.Unmarshal(b, &idx); err != nil {
					t.Fatal(err)
				}
				idx.SortedSHA256 = strings.Repeat("0", 64)
				nb, err := json.Marshal(&idx)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, nb, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "split_manifest",
			tamper: func(t *testing.T, dir string) {
				p := filepath.Join(dir, SplitManifestName)
				man, err := ReadSplitManifest(dir)
				if err != nil || man == nil {
					t.Fatal(err)
				}
				man.Seq++
				b, err := json.MarshalIndent(man, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, b, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "ledger_digs",
			tamper: func(t *testing.T, dir string) {
				p := splitPath(dir, LedgerDigsFile)
				if err := os.WriteFile(p, []byte(`{"id":"dig-tampered","decision":"skip"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "ledger_dirty_recordings",
			tamper: func(t *testing.T, dir string) {
				p := splitPath(dir, LedgerDirtyRecordingsFile)
				if err := os.WriteFile(p, []byte(`{"rec-tampered":"forged"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "run_report_body",
			tamper: func(t *testing.T, dir string) {
				p := filepath.Join(dir, "archive", "run-reports", "run-001.md")
				if err := os.WriteFile(p, []byte("# Tampered\ncorrupted body\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range tampers {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st := seedSplitStore(t, dir)
			defer st.Close()
			stateBefore := splitFileSum(t, filepath.Join(dir, "state.json"))

			_, err := migrateSplit(t, st, SplitMigrateOptions{
				AfterSidecarsHook: func() error {
					tc.tamper(t, dir)
					return nil
				},
			})
			if err == nil {
				t.Fatalf("expected tamper %q to abort MigrateToSplit, got nil error", tc.name)
			}
			if st.SplitActive() {
				t.Fatalf("tamper %q left store split", tc.name)
			}
			if got := splitFileSum(t, filepath.Join(dir, "state.json")); got != stateBefore {
				t.Fatalf("tamper %q modified state.json", tc.name)
			}
			for _, f := range []string{SplitManifestName, splitPendingStateName} {
				if _, serr := os.Stat(filepath.Join(dir, f)); serr == nil {
					t.Fatalf("tamper %q left %s behind", tc.name, f)
				}
			}
		})
	}

	t.Run("tamper_pending_core_entry", func(t *testing.T) {
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		defer st.Close()
		if _, err := migrateSplit(t, st, SplitMigrateOptions{}); err != nil {
			t.Fatal(err)
		}
		// In v5 split layout, hot entries live in entries/hot-entries-gen-<N>.jsonl. Tampering with one
		// entry's text (even preserving byte length) must be detected by streaming verification.
		man, err := ReadSplitManifest(dir)
		if err != nil || man == nil || man.HotEntries.Gen <= 0 {
			t.Fatalf("ReadSplitManifest: man=%+v err=%v", man, err)
		}
		hotPath := hotEntriesGenPath(dir, man.HotEntries.Gen)
		raw, err := os.ReadFile(hotPath)
		if err != nil {
			t.Fatal(err)
		}
		tampered := strings.Replace(string(raw), "synthetic note for entry-001", "tampered! note for entry-001", 1)
		if tampered == string(raw) {
			t.Fatal("failed to locate entry text in v5 hot entries sidecar")
		}
		if err := os.WriteFile(hotPath, []byte(tampered), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), splitTestNow); err == nil {
			t.Fatal("verifySplitStateStreaming accepted tampered v5 hot entries sidecar")
		}
	})
}

func TestStateSplitInterruptedLeftovers_IdempotentCleanupAndSingleBackup(t *testing.T) {
	dir := t.TempDir()
	st := seedRichSyntheticSplitStore(t, dir)
	before := splitFingerprint(t, st.S)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	stateBytes, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an interrupted prior migration killed before step 5 swap.
	if err := os.WriteFile(filepath.Join(dir, splitPendingStateName), []byte(`{"partial":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SplitManifestName), []byte(`{"schema_version":3,"min_reader_version":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	evDir := filepath.Join(dir, EvidenceDirName)
	if err := os.MkdirAll(evDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"hot-evidence-gen-1.jsonl": "stale gen1\n",
		"hot-evidence-gen-1.idx":   "{}",
		"hot-evidence-gen-2.jsonl": "stale gen2\n",
		".tmp-ev":                  "partial",
		"orphan.dat":               "junk",
	} {
		if err := os.WriteFile(filepath.Join(evDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ledDir := filepath.Join(dir, LedgerDirName)
	if err := os.MkdirAll(ledDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"digs.jsonl":            "corrupt-json\n",
		"runs-index.json":       `{"runs":[],"inline":["run-stale-orphan","run-001"]}`,
		"dirty-recordings.json": `{"rec-001":"kb.changed:minutes_updated","rec-oob":"kb.changed:recap"}`,
		".tmp-led":              "partial",
		"orphan-ledger.json":    "{}",
	} {
		if err := os.WriteFile(filepath.Join(ledDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rrDir := filepath.Join(dir, "archive", "run-reports")
	if err := os.WriteFile(filepath.Join(rrDir, "run-stale-orphan.md"), []byte("stale orphan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rrDir, ".tmp-rep"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rrDir, "run-001.md"), []byte("stale inline body\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create 3 pre-split backups: one exact match of state.json, two stale ones.
	matchingBak := filepath.Join(dir, splitBackupPrefix+"20260301T100000Z")
	staleBak1 := filepath.Join(dir, splitBackupPrefix+"20260301T090000Z")
	staleBak2 := filepath.Join(dir, splitBackupPrefix+"20260301T080000Z")
	if err := os.WriteFile(matchingBak, stateBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBak1, []byte(`{"stale":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBak2, stateBytes[:len(stateBytes)-1], 0o600); err != nil {
		t.Fatal(err)
	}

	re, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after interrupted migration: %v", err)
	}
	defer re.Close()
	if re.SplitActive() {
		t.Fatal("single-file state.json with leftover manifest opened as split")
	}
	for _, f := range []string{splitPendingStateName, SplitManifestName} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("Open did not remove leftover %s", f)
		}
	}
	if re.S.DirtyRecordings["rec-oob"] != "kb.changed:recap" {
		t.Fatalf("Open lost out-of-band dirty recording: %+v", re.S.DirtyRecordings)
	}

	re.Now = func() time.Time { return splitTestNow }
	rep, err := migrateSplit(t, re, SplitMigrateOptions{})
	if err != nil || !rep.Migrated || !re.SplitActive() {
		t.Fatalf("MigrateToSplit after leftovers = %+v, %v", rep, err)
	}
	if rep.Backup != matchingBak {
		t.Fatalf("expected backup reuse %s, got %s", matchingBak, rep.Backup)
	}
	baks, err := filepath.Glob(filepath.Join(dir, splitBackupPrefix+"*"))
	if err != nil || len(baks) != 1 || baks[0] != matchingBak {
		t.Fatalf("pre-split backups = %v, want single reused %s", baks, matchingBak)
	}

	// Verify evidence/ holds strictly gen 1 jsonl + idx.
	evEnts, err := os.ReadDir(evDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(evEnts) != 2 {
		t.Fatalf("evidence/ entries = %d, want 2 (jsonl + idx)", len(evEnts))
	}
	for _, de := range evEnts {
		if de.Name() != "hot-evidence-gen-1.jsonl" && de.Name() != "hot-evidence-gen-1.idx" {
			t.Fatalf("unexpected file in evidence/: %s", de.Name())
		}
	}
	// Verify ledger/ has no orphan or temp files.
	for _, gone := range []string{".tmp-led", "orphan-ledger.json"} {
		if _, err := os.Stat(filepath.Join(ledDir, gone)); err == nil {
			t.Fatalf("leftover ledger file %s not cleaned", gone)
		}
	}
	// Verify archive/run-reports/ cleaned orphan & temp, refreshed run-001, and preserved pre-archived run-archived.
	for _, gone := range []string{"run-stale-orphan.md", ".tmp-rep"} {
		if _, err := os.Stat(filepath.Join(rrDir, gone)); err == nil {
			t.Fatalf("leftover run report %s not cleaned", gone)
		}
	}
	if got, err := os.ReadFile(filepath.Join(rrDir, "run-001.md")); err != nil || string(got) != "# Daily\nsynthetic report body\n" {
		t.Fatalf("run-001.md = %q, %v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(rrDir, "run-archived.md")); err != nil || string(got) != "# Archived\nkept body\n" {
		t.Fatalf("pre-existing archived run report damaged: %q, %v", string(got), err)
	}

	// Verify reopened state matches original state plus the out-of-band dirty recording.
	re2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re2.Close()
	if !re2.SplitActive() {
		t.Fatal("reopened store after clean migration is not split")
	}
	if re2.S.DirtyRecordings["rec-oob"] != "kb.changed:recap" {
		t.Fatalf("rec-oob missing after split reopen: %+v", re2.S.DirtyRecordings)
	}
	if re2.S.Entries["entry-050"] == nil || len(re2.S.Entries["entry-050"].Evidence) == 0 {
		t.Fatal("rich entries missing after split reopen")
	}
	if before.Entries != rep.Fingerprint.Entries || before.EntriesSHA256 != rep.Fingerprint.EntriesSHA256 {
		t.Fatalf("entries fingerprint changed: before=%+v after=%+v", before, rep.Fingerprint)
	}
}

func TestBackupStateForSplit_ReusesIdenticalAndPrunesStale(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, []byte(`{"version":2,"installed":"2026-03-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := backupStateForSplit(dir, splitTestNow)
	if err != nil {
		t.Fatal(err)
	}
	// Second call with unchanged state.json reuses the exact same backup path.
	second, err := backupStateForSplit(dir, splitTestNow.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("expected identical backup reuse %s, got %s", first, second)
	}
	// Modify state.json; backupStateForSplit writes a new backup and deletes the old one (max 1 retained).
	if err := os.WriteFile(statePath, []byte(`{"version":2,"installed":"2026-03-02T00:00:00Z","next_proposal":5}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	third, err := backupStateForSplit(dir, splitTestNow.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatalf("expected a new backup after state.json changed, still got %s", third)
	}
	baks, err := filepath.Glob(filepath.Join(dir, splitBackupPrefix+"*"))
	if err != nil || len(baks) != 1 || baks[0] != third {
		t.Fatalf("backups = %v, want single %s", baks, third)
	}
}

func TestMigrateToSplit_ContextCancelAndConcurrentDirtyRecordings(t *testing.T) {
	t.Run("context_cancel_before_swap", func(t *testing.T) {
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		defer st.Close()
		stateBefore := splitFileSum(t, filepath.Join(dir, "state.json"))
		ctx, cancel := context.WithCancel(context.Background())

		_, err := migrateSplit(t, st, SplitMigrateOptions{
			Context: ctx,
			AfterSidecarsHook: func() error {
				cancel()
				return nil
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if st.SplitActive() {
			t.Fatal("cancelled migration left store split")
		}
		if splitFileSum(t, filepath.Join(dir, "state.json")) != stateBefore {
			t.Fatal("cancelled migration modified state.json")
		}
		for _, f := range []string{SplitManifestName, splitPendingStateName, EvidenceDirName} {
			if _, serr := os.Stat(filepath.Join(dir, f)); serr == nil {
				t.Fatalf("cancelled migration left %s behind", f)
			}
		}
	})

	t.Run("concurrent_dirty_recordings_during_migration", func(t *testing.T) {
		dir := t.TempDir()
		st := seedSplitStore(t, dir)
		defer st.Close()

		stopCh := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_ = st.MarkRecordingsDirtyDurable(map[string]string{
					fmt.Sprintf("rec-conc-%02d", i): "kb.changed:minutes_updated",
				})
				select {
				case <-stopCh:
					return
				case <-time.After(time.Millisecond):
				}
			}
		}()

		rep, err := migrateSplit(t, st, SplitMigrateOptions{
			AfterSidecarsHook: func() error {
				time.Sleep(10 * time.Millisecond)
				return nil
			},
		})
		close(stopCh)
		wg.Wait()

		if err != nil || !rep.Migrated || !st.SplitActive() {
			t.Fatalf("migration with concurrent dirty recordings = %+v, %v", rep, err)
		}
		side := st.DirtyRecordingsSidecar()
		if side["rec-001"] == "" || side["rec-conc-00"] == "" {
			t.Fatalf("dirty recordings lost after concurrent migration: %+v", side)
		}
	})
}
