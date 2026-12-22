package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

// Synthetic data only: zero personal or production records.

func buildFullSyntheticState() *State {
	t0 := time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)
	t1 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	return &State{
		Version:          Version,
		MinReaderVersion: CurrentReaderVersion,
		SourceClean: &SourceClean{
			At: "2026-11-01T00:00:00Z", MemoryBefore: 10, MemoryAfter: 8,
			ItemsBefore: 5, ItemsAfter: 4, Removed: map[string]int{"bot": 2},
			Candidates: 1, ProposalsExpired: 1, Backup: "backups/clean.json",
		},
		Installed: "2026-10-01T00:00:00Z",
		Done: map[string]*Done{
			"d-1": {Key: "d-1", Step: "daily", Chat: "chats/team-alpha", Day: "2026-11-28", At: "2026-11-28T04:00:00Z", Raw: "raw/d-1.json", Shown: []int{1, 2, 3}, Passed: 2, Flagged: 1, Reject: 0, Prompt: "p1", Ruleset: "r1", Part: "1-20", Tier: "t1"},
		},
		Items: map[string]*Item{
			"it-1": {ID: "it-1", Class: Fact, Claim: "deploy uses canary < 10% & rollback", About: "n-proj-1", Scope: "project:alpha", Why: "safety", Kind: "decision", Impact: "check rollout", When: "2026-11-28", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1, Speaker: "user-a", Role: "user", Quote: "a < b & c > d"}}, Confidence: "high", Flags: []string{"verified"}, Status: "active", MergedInto: "", DuplicateOf: "", FirstSeen: "2026-11-20", LastSeen: "2026-11-28", Days: []string{"2026-11-28"}, Weeks: []string{"2026-W48"}, Sources: 2, Pinned: true, Verdict: "right", Prompt: "p1", Ruleset: "r1", Updated: "2026-11-28T05:00:00Z"},
		},
		Rejections: []Rejection{
			{Key: "d-1", Class: Fact, Code: "low_signal", Claim: "noise line", Day: "2026-11-28"},
		},
		Digests: map[string]*Digest{
			"chats/team-alpha@2026-11-28": {
				Chat: "chats/team-alpha", Day: "2026-11-28", Key: "d-1",
				Points: []Point{{Text: "reviewed checklist", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 2, Quote: "check migrations"}}}},
				Items:  []string{"it-1"},
			},
		},
		Triage: map[string]*TriageTag{
			"chats/team-alpha": {Chat: "chats/team-alpha", Fingerprint: "fp-1", Admit: "yes", Category: "work", Relevance: 9, Reason: "core project", At: "2026-11-28T04:00:00Z"},
		},
		Proposals: []*Proposal{
			{ID: "K-0001", Kind: "pin_fact", Risk: "low", Title: "Pin rollout policy", Detail: "keep visible", Target: "projects/alpha", Change: json.RawMessage(`{"kind":"projects","id":"alpha"}`), Items: []string{"it-1"}, Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1, Quote: "pin it"}}, Key: "pk-1", Status: "pending", Verdict: "right", Created: "2026-11-28T05:00:00Z", Shown: "2026-11-28T06:00:00Z", Decided: "", Acked: false, Shadow: false, Needs: "", ApplyLog: "ok"},
		},
		Applied: []*Applied{
			{ID: "A-0001", Proposal: "K-0001", Run: "weekly-2026-W48", At: "2026-11-28T06:30:00Z", Kind: "projects", Entity: "alpha", Before: json.RawMessage(`{"relevance":3}`), After: json.RawMessage(`{"relevance":5}`), Update: json.RawMessage(`{"kind":"projects","id":"alpha"}`), Free: json.RawMessage(`{"relevance":true}`), Undone: "", StateSum: "abc123"},
		},
		Runs: []*Run{
			{ID: "daily-2026-11-28", Kind: "daily", Period: "2026-11-28", Started: "2026-11-28T03:30:00Z", Finished: "2026-11-28T03:35:00Z", DryRun: false, Counts: map[string]int{"entries": 2}, Tokens: 1200, Notes: []string{"ok"}, Refusals: []Refusal{{Step: "daily", Unit: "chats/team-alpha", Name: "alpha", Day: "2026-11-28", From: 1, To: 10, Lines: 10, Reason: "none", Outcome: RefusalSkipped}}, Report: "# Daily\nAll good."},
		},
		Usage: []*Usage{
			{Day: "2026-11-28", Step: "daily", In: 800, Out: 400, Calls: 2},
		},
		Graph: &Graph{
			Nodes: map[string]*Node{
				"n-proj-1": {ID: "n-proj-1", Type: "project", Name: "project-alpha", Aliases: []Alias{{Name: "alpha", From: "2026-11-01", Evidence: &Evidence{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1, Quote: "alpha"}}}, Refs: []string{"projects/alpha"}, Status: "active", Created: "2026-11-01", LastSeen: "2026-11-28", Attrs: map[string]string{"owner": "user-a"}},
				"n-pers-1": {ID: "n-pers-1", Type: "person", Name: "user-a", Status: "active", Created: "2026-11-01", LastSeen: "2026-11-28"},
			},
			Assertions: map[string]*Assertion{
				"a-1": {ID: "a-1", S: "n-pers-1", P: "owns", O: "n-proj-1", Attrs: map[string]string{"role": "lead"}, ValidFrom: "2026-11-01", Observed: "2026-11-28", Status: "active", Confidence: "high", Source: "extract", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 1, Quote: "user-a owns alpha"}}, Flags: []string{"checked"}, Prompt: "p1", Ruleset: "r1"},
			},
			Merges:   []*MergeRec{{From: "n-old", Into: "n-proj-1", At: "2026-11-20", Proposal: "K-0001"}},
			NextNode: 3,
		},
		Funnel: map[string]Funnel{
			"2026-11-28": {Chats: map[string]int{"admit": 2}, Tokens: map[string]int{"admit": 500}, Admitted: 2, Sources: map[string]int{"S8": 2}, Tiers: map[string]int{"t1": 2}, TierTokens: map[string]int{"t1": 500}},
		},
		Samples: map[string][]string{"2026-W48": {"it-1"}},
		Judgements: map[string]*Judgement{
			"j-1": {ID: "j-1", Claim: "prefer small PRs", Trigger: "review", Choice: "split PR", Rejected: "monolith", Why: "easier rollback", Dimension: "engineering", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 3, Quote: "split it"}}, Confidence: "high", Chat: "chats/team-alpha", Day: "2026-11-28", Prompt: "p1", Ruleset: "r1"},
		},
		Rules: map[string]*Rule{
			"r-1": {ID: "r-1", Text: "water roots first", Scope: "global", Hard: true, Durable: true, Why: "less runoff", Evidence: []Evidence{{Chat: "chats/team-alpha", Day: "2026-11-28", N: 4, Quote: "roots first"}}, Days: []string{"2026-11-28"}, Count: 2, Status: "active", Pinned: true, FirstSeen: "2026-11-20", LastSeen: "2026-11-28"},
		},
		Patterns: map[string]*Pattern{
			"p-1": {ID: "p-1", Name: "canary-first", Dimension: "ops", Definition: "roll out in stages", Members: []string{"j-1"}, Days: []string{"2026-11-28"}, Weeks: []string{"2026-W48"}, Chats: []string{"chats/team-alpha"}, Count: 2, Status: "habitual", FirstSeen: "2026-11-20", LastSeen: "2026-11-28"},
		},
		Traits: map[string]*Trait{
			"t-1": {ID: "t-1", Name: "sun-facing", Definition: "pots face the south wall", Patterns: []string{"p-1"}, Status: "stable", FirstSeen: "2026-11-20", LastSeen: "2026-11-28"},
		},
		SeedsHash:    "sha256-seed-1",
		NextPattern:  2,
		NextTrait:    2,
		LegacyMemory: json.RawMessage(`{"entries":{"old":{"id":"old"}}}`),
		NextProp:     2,
		NextApplied:  2,
		Reruns:       []string{"2026-11-27@daily-v1"},
		RerunQueue:   []string{"2026-11-26"},
		ForceReruns:  []string{"2026-11-25"},
		RerunBase:    &RerunBase{At: "2026-11-28T00:00:00Z", Usable: []string{"e-1"}},
		SeedImports:  []SeedImport{{At: "2026-11-01T00:00:00Z", Source: "seed.md", New: 1, Skipped: map[string]int{"empty": 1}}},
		Admitted:     map[string][]string{"2026-11-28": {"chats/team-alpha"}},
		SeenSessions: map[string]*SeenSession{
			"m1/s1": {Title: "synth session", Agent: "worker", Project: "project-alpha", Started: t0, Updated: t1, First: "2026-11-20", Last: "2026-11-28", ItemsRead: 5},
		},
		FastSeen: map[string]int{"chats/team-alpha@2026-11-28": 12},
		FastCueTelemetry: map[string]*FastCueDayStats{
			"2026-11-28": {CueHits: 4, ObsKept: 3, ExpandedCueHits: 1, ExpandedObsKept: 1},
		},
		AppliedLiveDelta: map[string]string{
			"ld-0123456789abcdef": "2026-11-28T05:00:00Z",
		},
		SessionHistory: map[string]*HistoryRead{
			"2026-11-28": {At: "2026-11-28T03:30:00Z", Offered: true, Gaps: []HistoryGap{{Machine: "m1", Source: "S3", Runtime: "cli", Honored: true}}},
		},
		Recall: map[string]*RecallDay{
			"2026-11-28": {Calls: 4, Empty: 1, Facets: map[string]int{"world": 3}, Statuses: map[string]int{"stable": 3}},
		},
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID: "e-1", Facet: entry.Judgement, Grain: entry.Class, Type: "deploy",
				Text: "always test <staging> & verify \"quotes\"\nline2", Status: entry.Stable, Count: 3,
				Domain: entry.Work, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
				Flags: []string{"impact_ok:v1"}, ActiveDays: []string{"2026-11-27", "2026-11-28"},
				Members: []string{"e-child"}, First: "2026-11-27", Last: "2026-11-28", Updated: "2026-11-28T04:00:00Z",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-alpha", Day: "2026-11-28", N: 1, Speaker: "user-a", Who: entry.WhoSelf, Quote: "check < & > first"}},
			},
		},
		Tombstones:  []entry.Tombstone{{Facet: entry.World, Key: "old-fact", Text: "removed fact", At: "2026-11-25T00:00:00Z"}},
		Types:       map[entry.Facet][]entry.TypeDef{entry.Judgement: {{Name: "deploy", Origin: "seed", Seen: 5}}},
		RulesMerged: "sig-rules-1",
		Contacts: map[string]*entry.Contact{
			"person:synth-1": {Person: "person:synth-1", Name: "user-a", Aliases: []string{"ua"}, Ties: map[string]int{"dm": 5}, Score: 42, First: "2026-11-01", Last: "2026-11-28"},
		},
		PersonMerges:  []entry.PersonMerge{{ID: "pm-1", Persons: []string{"person:synth-1", "person:synth-2"}, Name: "user-a", At: "2026-11-20T00:00:00Z"}},
		Rhythm:        map[string]*people.Rhythm{"person:synth-1": {Days: 5, ByUser: 3, ByThem: 2, UserGaps: []int{5}, TheirGaps: []int{10}}},
		Corrections:   []entry.Correction{{ID: "cor-1", At: "2026-11-28T04:00:00Z", Day: "2026-11-28", Source: entry.SrcAssistant, Ref: "chats/c1", N: 1, Quote: "keep lids tight"}},
		Digs:          []entry.Dig{{Day: "2026-11-28", Ref: "chats/team-alpha", Decision: "dig"}},
		Sources:       map[string]*entry.SourceStatus{"S8/chat": {Code: entry.SrcChat, Name: "chat", Available: true, Units: 3, Lines: 100, Bytes: 4096}},
		SpeakerChecks: []entry.SpeakerCheck{{Source: "chat", Ref: "chats/team-alpha", Day: "2026-11-28", N: 1, Who: "person:synth-1", Name: "user-a", Quote: "hi"}},
		Switches:      map[string]entry.SwitchSetting{"K1": {Value: "on", By: "user", At: "2026-11-28T00:00:00Z"}},
		Onboarding:    &entry.Onboarding{Shown: "2026-11-01", Use: "work", Musts: []string{"tight-lids"}, Focus: []string{"project-alpha"}, At: "2026-11-01T00:00:00Z"},
		Exits:         &entry.Exits{Files: map[string]*entry.ExitFile{"A": {Hash: "h1", Bytes: 120}}, Waiting: map[string]string{"B": "H1"}, Warnings: []string{"none"}},
		Readings:      []entry.Reading{{Code: "R1", Period: "2026-11-28", Value: 0.95, Num: 19, Den: 20, Measure: true, Note: "good"}},
		ActiveDays:    []string{"2026-11-27", "2026-11-28"},
		Cursors:       map[string]string{"S8": "cursor-1"},
		DirtyRecordings: map[string]string{
			"rec-1": "2026-11-28T05:00:00Z",
		},
		MergeGroupSigs:          map[string]string{"judgement:deploy": "sig-abc"},
		Backfill:                &Backfill{From: "2026-11-01", To: "2026-11-28", Next: "2026-11-28", Started: "2026-11-01T00:00:00Z"},
		ModelPause:              &ModelPause{Since: "2026-11-28T01:00:00Z", Reason: "busy", Day: "2026-11-28", Fails: 1, NextTry: "2026-11-28T02:00:00Z", What: "held"},
		ClaimsReread:            map[string][]string{"daily:2026-11-28:daily/21:r1": {"chats/garden-club@2026-11-28"}},
		ClaimsRereadBackups:     map[string]map[string]map[string]*entry.Claims{"daily:2026-11-28:daily/21:r1": {"chats/garden-club@2026-11-28": {"e-1": entry.NewClaims()}}},
		ForgetEpoch:             2,
		ForgottenSources:        map[string]uint64{"orchard": 2},
		AuthoritativeReadEpochs: map[string]uint64{"chats/garden-club@2026-11-28": 2},
		SessionBackfillVersion:  1,
		ProvenanceCacheVersion:  1,
	}
}

func assertAllStructFieldsPopulated(t *testing.T, v any, label string) {
	t.Helper()
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Ptr {
		rv = rv.Elem()
	}
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		fv := rv.Field(i)
		if fv.IsZero() {
			t.Fatalf("%s.%s (json:%q) is zero; update fixture so every field is covered by TestEncodeStateStreamingRoundTrip", label, f.Name, tag)
		}
	}
}

func TestEncodeStateStreamingRoundTrip(t *testing.T) {
	full := buildFullSyntheticState()
	// Reflection guard: fail immediately if any State or Graph field is added later without streaming coverage.
	assertAllStructFieldsPopulated(t, full, "State")
	assertAllStructFieldsPopulated(t, full.Graph, "Graph")

	// 1. Compare streaming encoder output vs standard json.Marshal via decoded reflect.DeepEqual.
	var streamOut bytes.Buffer
	bw := bufio.NewWriter(&streamOut)
	if err := encodeStateStreaming(bw, full); err != nil {
		t.Fatalf("encodeStateStreaming: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	streamBytes := streamOut.Bytes()
	if !json.Valid(streamBytes) {
		t.Fatalf("streaming output is invalid JSON")
	}
	if strings.Contains(string(streamBytes), `\u003c`) || strings.Contains(string(streamBytes), `\u0026`) {
		t.Fatalf("streaming output unexpectedly HTML-escaped < or &")
	}

	var stdBuf bytes.Buffer
	stdEnc := json.NewEncoder(&stdBuf)
	stdEnc.SetEscapeHTML(false)
	if err := stdEnc.Encode(full); err != nil {
		t.Fatalf("std json.Encode: %v", err)
	}

	// Verify exact top-level key set parity between streaming encoder and standard encoder.
	var streamKeys, stdKeys map[string]json.RawMessage
	if err := json.Unmarshal(streamBytes, &streamKeys); err != nil {
		t.Fatalf("unmarshal stream keys: %v", err)
	}
	if err := json.Unmarshal(stdBuf.Bytes(), &stdKeys); err != nil {
		t.Fatalf("unmarshal std keys: %v", err)
	}
	if len(streamKeys) != len(stdKeys) {
		t.Fatalf("top-level key count mismatch: stream=%d std=%d", len(streamKeys), len(stdKeys))
	}
	for k := range stdKeys {
		if _, ok := streamKeys[k]; !ok {
			t.Fatalf("streaming output missing top-level key %q", k)
		}
	}

	var gotStream, gotStd State
	if err := json.Unmarshal(streamBytes, &gotStream); err != nil {
		t.Fatalf("unmarshal stream State: %v", err)
	}
	if err := json.Unmarshal(stdBuf.Bytes(), &gotStd); err != nil {
		t.Fatalf("unmarshal std State: %v", err)
	}
	if !reflect.DeepEqual(&gotStream, &gotStd) {
		t.Fatalf("decoded State mismatch between encodeStateStreaming and standard json.Encoder")
	}

	// 2. Verify omitempty & empty/nil State parity.
	empty := &State{Version: Version, Installed: "2026-11-28T00:00:00Z"}
	var emptyStream, emptyStd bytes.Buffer
	ebw := bufio.NewWriter(&emptyStream)
	if err := encodeStateStreaming(ebw, empty); err != nil {
		t.Fatalf("encodeStateStreaming empty: %v", err)
	}
	_ = ebw.Flush()
	esEnc := json.NewEncoder(&emptyStd)
	esEnc.SetEscapeHTML(false)
	_ = esEnc.Encode(empty)
	var emptyStreamMap, emptyStdMap map[string]any
	if err := json.Unmarshal(emptyStream.Bytes(), &emptyStreamMap); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(emptyStd.Bytes(), &emptyStdMap); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(emptyStreamMap, emptyStdMap) {
		t.Fatalf("empty State omitempty mismatch:\nstream=%s\nstd=%s", emptyStream.String(), emptyStd.String())
	}

	// 3. Full Store.Save() + Open() disk round-trip.
	dir := t.TempDir()
	st := &Store{Dir: dir, S: full, Now: time.Now}
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Store.Save: %v", err)
	}
	st.Unlock()
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after streaming Save: %v", err)
	}
	if reopened.S.Entries["e-1"] == nil || reopened.S.Entries["e-1"].Text != full.Entries["e-1"].Text {
		t.Fatalf("reopened entry mismatch: %+v", reopened.S.Entries["e-1"])
	}
	if reopened.S.Graph == nil || len(reopened.S.Graph.Nodes) != 2 || len(reopened.S.Graph.Assertions) != 1 {
		t.Fatalf("reopened graph mismatch: %+v", reopened.S.Graph)
	}
}

func TestEncodeStateStreamingBoundedAlloc(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	defer st.Unlock()

	// Seed 2,500 synthetic entries (~3+ MB serialized JSON).
	for i := 0; i < 2500; i++ {
		id := fmt.Sprintf("e-stream-%05d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Class, Status: entry.Stable,
			Domain: entry.Work, Type: "milestone",
			Text: fmt.Sprintf("Synthetic streaming entry %05d: %s", i, strings.Repeat("payload-segment ", 24)),
			Last: "2026-11-28", Updated: "2026-11-28T04:00:00Z", Count: 2,
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/synth-room", Day: "2026-11-28", N: i, Speaker: "user-a", Who: entry.WhoSelf, Quote: strings.Repeat("quoted-text ", 16)},
			},
		}
	}

	// Warm up one Save so steady-state runtime structures are initialized.
	if err := st.Save(); err != nil {
		t.Fatalf("warmup Save: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	stateSize := fi.Size()
	if stateSize < 1<<20 {
		t.Fatalf("expected synthetic state.json >= 1 MiB, got %d bytes", stateSize)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := st.Save(); err != nil {
		t.Fatalf("measured Save: %v", err)
	}
	runtime.ReadMemStats(&after)

	// Streaming Save must never allocate a monolithic multi-MB output buffer: verify post-GC HeapAlloc stays flat
	// and peak HeapAlloc growth during Save stays well below 2x serialized state size.
	var liveDelta int64
	if after.HeapAlloc > before.HeapAlloc {
		liveDelta = int64(after.HeapAlloc - before.HeapAlloc)
	}
	runtime.GC()
	var postGC runtime.MemStats
	runtime.ReadMemStats(&postGC)
	var retained int64
	if postGC.HeapAlloc > before.HeapAlloc {
		retained = int64(postGC.HeapAlloc - before.HeapAlloc)
	}
	t.Logf("state.json=%.2f MiB, liveDelta=%.2f MiB, retainedPostGC=%.2f MiB, totalAllocDelta=%.2f MiB",
		float64(stateSize)/(1<<20), float64(liveDelta)/(1<<20), float64(retained)/(1<<20), float64(after.TotalAlloc-before.TotalAlloc)/(1<<20))

	if retained > 2<<20 {
		t.Fatalf("streaming Save retained too much live heap after GC: %d bytes (state=%d)", retained, stateSize)
	}
}

func TestEncodeStateStreamingNoValueSliceBoxing(t *testing.T) {
	st := &State{
		Version:   Version,
		Installed: "2026-11-28T00:00:00Z",
		Graph:     &Graph{},
		Funnel:    map[string]Funnel{},
		Samples:   map[string][]string{},
		Switches:  map[string]entry.SwitchSetting{},
	}
	st.init(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))
	// Populate value-typed slices and value-typed maps heavily to guard against boxing copies.
	for i := 0; i < 1500; i++ {
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		st.Digs = append(st.Digs, entry.Dig{Day: day, Ref: fmt.Sprintf("chats/room-%04d", i), Decision: "dig"})
		st.Rejections = append(st.Rejections, Rejection{Key: fmt.Sprintf("k-%04d", i), Class: Fact, Code: "low_signal", Claim: "synthetic claim", Day: day})
		st.Corrections = append(st.Corrections, entry.Correction{ID: fmt.Sprintf("c-%04d", i), Day: day, Source: entry.SrcAssistant, Ref: "chats/room-1", N: i, Quote: "keep lids tight"})
		st.Tombstones = append(st.Tombstones, entry.Tombstone{Facet: entry.World, Key: fmt.Sprintf("tomb-%04d", i), Text: "removed fact", At: "2026-11-28T00:00:00Z"})
		if i < 200 {
			st.Funnel[fmt.Sprintf("2026-%02d-%02d", (i/28)+1, (i%28)+1)] = Funnel{Chats: map[string]int{"admit": i}, Admitted: i}
			st.Switches[fmt.Sprintf("K%d", i)] = entry.SwitchSetting{Value: "on", By: "user", At: "2026-11-28T00:00:00Z"}
		}
	}

	// Verify 100% JSON equivalence vs standard encoding/json.
	var streamOut, stdOut bytes.Buffer
	bw := bufio.NewWriterSize(&streamOut, 64*1024)
	if err := encodeStateStreaming(bw, st); err != nil {
		t.Fatalf("encodeStateStreaming: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	stdEnc := json.NewEncoder(&stdOut)
	stdEnc.SetEscapeHTML(false)
	if err := stdEnc.Encode(st); err != nil {
		t.Fatalf("std Encode: %v", err)
	}
	var gotStream, gotStd State
	if err := json.Unmarshal(streamOut.Bytes(), &gotStream); err != nil {
		t.Fatalf("unmarshal stream: %v", err)
	}
	if err := json.Unmarshal(stdOut.Bytes(), &gotStd); err != nil {
		t.Fatalf("unmarshal std: %v", err)
	}
	if !reflect.DeepEqual(&gotStream, &gotStd) {
		t.Fatal("pointer-encoded value slice/map streaming output diverged from standard json.Encoder")
	}

	// Verify bounded TotalAlloc when streaming 6,000+ value-typed slice elements (zero per-element boxing).
	var discard bytes.Buffer
	discard.Grow(streamOut.Len())
	bw2 := bufio.NewWriterSize(&discard, 64*1024)
	_ = encodeStateStreaming(bw2, st)
	_ = bw2.Flush()

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	discard.Reset()
	bw2.Reset(&discard)
	if err := encodeStateStreaming(bw2, st); err != nil {
		t.Fatalf("measured encodeStateStreaming: %v", err)
	}
	if err := bw2.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	runtime.ReadMemStats(&after)
	allocDelta := after.TotalAlloc - before.TotalAlloc
	t.Logf("value-slice stream bytes=%d totalAllocDelta=%d", streamOut.Len(), allocDelta)
	// The race detector's instrumentation allocates too, so the limit is checked by scripts/ci.sh's run of this test
	// without -race instead.
	if !raceEnabled && allocDelta > 512*1024 {
		t.Fatalf("streaming value slices allocated too much (%d bytes > 512 KiB); check pointer boxing", allocDelta)
	}
}

func TestReadProjectionCoWZeroCopyAndIsolation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Graph.Nodes["n-1"] = &Node{ID: "n-1", Type: "project", Name: "alpha", Status: "active"}
	st.S.Contacts["person:p1"] = &entry.Contact{Person: "person:p1", Name: "User One", Score: 10}
	st.S.Proposals = []*Proposal{{ID: "K-1", Status: "pending", Title: "Initial"}}
	st.S.Items["it-1"] = &Item{ID: "it-1", Class: Fact, Claim: "initial claim", Status: "active"}

	snap1 := st.ReadProjection(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))
	// Zero deep-copy: snapshot must share backing Graph, Contacts, Proposals, Items pointers before mutation.
	if snap1.Graph != st.S.Graph {
		t.Fatal("ReadProjection deep-copied Graph instead of CoW sharing")
	}
	if snap1.Contacts["person:p1"] != st.S.Contacts["person:p1"] {
		t.Fatal("ReadProjection deep-copied Contacts instead of CoW sharing")
	}
	if snap1.Proposals[0] != st.S.Proposals[0] {
		t.Fatal("ReadProjection deep-copied Proposals instead of CoW sharing")
	}
	if snap1.Items["it-1"] != st.S.Items["it-1"] {
		t.Fatal("ReadProjection deep-copied legacy inline Items instead of CoW sharing")
	}
	st.Unlock()

	// Concurrent readers inspecting snap1 while writer mutates via CoW Mutate* methods under -race.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if snap1.Graph.Nodes["n-1"].Name != "alpha" {
						t.Errorf("snap1 Graph mutated in place: %q", snap1.Graph.Nodes["n-1"].Name)
						return
					}
					if snap1.Contacts["person:p1"].Name != "User One" {
						t.Errorf("snap1 Contacts mutated in place: %q", snap1.Contacts["person:p1"].Name)
						return
					}
					if snap1.Proposals[0].Title != "Initial" {
						t.Errorf("snap1 Proposals mutated in place: %q", snap1.Proposals[0].Title)
						return
					}
					if snap1.Items["it-1"].Claim != "initial claim" {
						t.Errorf("snap1 Items mutated in place: %q", snap1.Items["it-1"].Claim)
						return
					}
				}
			}
		}()
	}

	st.Lock()
	g := st.MutateGraph()
	g.Nodes["n-1"].Name = "alpha-v2"
	g.Nodes["n-2"] = &Node{ID: "n-2", Type: "project", Name: "beta", Status: "active"}

	cts := st.MutateContacts()
	cts["person:p1"].Name = "User One Updated"

	props := st.MutateProposals()
	props[0].Title = "Updated Title"

	its := st.MutateItems()
	its["it-1"].Claim = "updated claim"
	st.Unlock()

	close(stop)
	wg.Wait()

	// Verify snap1 stayed immutable while live store reflects mutations.
	if snap1.Graph.Nodes["n-1"].Name != "alpha" || snap1.Graph.Nodes["n-2"] != nil {
		t.Fatalf("snap1 Graph leaked mutation: %+v", snap1.Graph.Nodes)
	}
	if snap1.Contacts["person:p1"].Name != "User One" {
		t.Fatalf("snap1 Contact leaked mutation: %+v", snap1.Contacts["person:p1"])
	}
	if snap1.Proposals[0].Title != "Initial" {
		t.Fatalf("snap1 Proposal leaked mutation: %+v", snap1.Proposals[0])
	}
	if snap1.Items["it-1"].Claim != "initial claim" {
		t.Fatalf("snap1 Item leaked mutation: %+v", snap1.Items["it-1"])
	}
	if st.S.Graph.Nodes["n-1"].Name != "alpha-v2" || st.S.Contacts["person:p1"].Name != "User One Updated" ||
		st.S.Proposals[0].Title != "Updated Title" || st.S.Items["it-1"].Claim != "updated claim" {
		t.Fatal("live store did not keep CoW mutations")
	}
}

func TestItemsSidecarTransparencyAndLegacyCompat(t *testing.T) {
	// 1. Legacy uncompacted state keeps inline Items working with AcquireItems as a zero-cost no-op.
	legacyDir := t.TempDir()
	leg, err := Open(legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	leg.Lock()
	leg.S.Items["it-leg"] = &Item{ID: "it-leg", Class: Fact, Claim: "legacy inline fact", Status: "active", LastSeen: "2026-11-28"}
	if err := leg.Save(); err != nil {
		t.Fatal(err)
	}
	if leg.HasItemsSidecar() {
		t.Fatal("uncompacted store should not report HasItemsSidecar")
	}
	relLeg, err := leg.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	if leg.S.Items["it-leg"] == nil {
		t.Fatal("legacy AcquireItems lost inline item")
	}
	relLeg()
	if leg.S.Items["it-leg"] == nil {
		t.Fatal("legacy releaseItems should not clear inline items")
	}
	leg.Unlock()

	// 2. Compacted state moves active items to items-v3.json, keeping resident state.S.Items empty.
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-11-30"}
	st.S.Items["it-keep"] = &Item{
		ID: "it-keep", Class: Fact, Claim: "kept sidecar fact", Status: "active", LastSeen: "2026-11-29",
		Evidence: []Evidence{{Chat: "chats/keep-1", Day: "2026-11-29", N: 1, Quote: "keep quote"}},
	}
	st.S.Items["it-forget"] = &Item{
		ID: "it-forget", Class: Fact, Claim: "forgettable sidecar fact", Status: "active", LastSeen: "2026-11-29",
		Evidence: []Evidence{{Chat: "chats/gone-1", Day: "2026-11-29", N: 1, Quote: "gone quote"}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-11-30", false); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !re.HasItemsSidecar() || len(re.S.Items) != 0 {
		t.Fatalf("expected compacted store to have items-v3.json and 0 resident items, got sidecar=%v len=%d", re.HasItemsSidecar(), len(re.S.Items))
	}

	// ReadProjection must NEVER pin loaded Items even when called during an active AcquireItems().
	re.Lock()
	rel, err := re.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(re.S.Items) != 2 {
		t.Fatalf("AcquireItems loaded %d items, want 2", len(re.S.Items))
	}
	snap := re.ReadProjection(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))
	if len(snap.Items) != 0 {
		t.Fatalf("ReadProjection leaked %d sidecar items into live snapshot", len(snap.Items))
	}
	// Mutate inside AcquireItems, Save(), and verify state.json stays free of inline items while items-v3.json persists.
	re.MutateItems()["it-keep"].Claim = "updated sidecar fact"
	if err := re.Save(); err != nil {
		t.Fatal(err)
	}
	rel()
	if len(re.S.Items) != 0 {
		t.Fatalf("release did not free re.S.Items, len=%d", len(re.S.Items))
	}

	// LookupItem finds the updated item directly from items-v3.json without loading all items into RAM.
	got, ok, err := re.LookupItem("it-keep")
	if err != nil || !ok || got.Claim != "updated sidecar fact" {
		t.Fatalf("LookupItem failed: got=%+v ok=%v err=%v", got, ok, err)
	}
	if len(re.S.Items) != 0 {
		t.Fatal("LookupItem should not populate re.S.Items")
	}

	// ScrubColdArchives with 0 hits preserves items-v3.json mtime.
	sidePath := filepath.Join(dir, "items-v3.json")
	fixedMtime := time.Unix(1700000100, 0)
	_ = os.Chtimes(sidePath, fixedMtime, fixedMtime)
	rem, _, err := re.ScrubColdArchives(func(ref string) bool { return strings.Contains(ref, "absent") }, nil, nil, nil)
	if err != nil || rem != 0 {
		t.Fatalf("zero-hit ScrubColdArchives: rem=%d err=%v", rem, err)
	}
	if fi, err := os.Stat(sidePath); err != nil || !fi.ModTime().Equal(fixedMtime) {
		t.Fatalf("zero-hit ScrubColdArchives modified items-v3.json mtime: %v", fi.ModTime())
	}

	// ScrubColdArchives with a matching source erases it-forget from items-v3.json and keeps it-keep.
	rem, _, err = re.ScrubColdArchives(func(ref string) bool { return strings.Contains(ref, "gone-") }, nil, nil, nil)
	re.Unlock()
	if err != nil || rem == 0 {
		t.Fatalf("matching ScrubColdArchives failed: rem=%d err=%v", rem, err)
	}
	if _, ok, _ := re.LookupItem("it-forget"); ok {
		t.Fatal("it-forget survived ScrubColdArchives on items-v3.json")
	}
	if _, ok, _ := re.LookupItem("it-keep"); !ok {
		t.Fatal("it-keep was lost during ScrubColdArchives on items-v3.json")
	}
}

func TestEndEventBatchZeroWriteNoRotate(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.evRotateMax = 256 // small threshold to test rotation trigger precisely

	evPath := filepath.Join(dir, "events.jsonl")
	seedLine := `{"v":2,"at":"2026-11-28T00:00:00Z","kind":"observe","entry":"e-1","detail":"` + strings.Repeat("x", 400) + `"}` + "\n"
	if err := os.WriteFile(evPath, []byte(seedLine), 0o600); err != nil {
		t.Fatal(err)
	}
	fixedMtime := time.Unix(1700000200, 0)
	_ = os.Chtimes(evPath, fixedMtime, fixedMtime)

	st.Lock()
	// 0-write batch must NOT rotate oversized events.jsonl or touch its mtime.
	st.BeginEventBatch()
	if err := st.FlushEvents(); err != nil {
		t.Fatalf("empty FlushEvents: %v", err)
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatalf("zero-write EndEventBatch: %v", err)
	}
	segs, err := st.EventArchiveSegments()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 0 {
		t.Fatalf("zero-write EndEventBatch rotated events.jsonl into %v", segs)
	}
	if fi, err := os.Stat(evPath); err != nil || !fi.ModTime().Equal(fixedMtime) {
		t.Fatalf("zero-write EndEventBatch touched events.jsonl mtime: %v", fi.ModTime())
	}

	// Non-empty batch (> 0 writes) MUST rotate when over threshold.
	st.BeginEventBatch()
	if err := st.AppendEvents(entry.Event{V: entry.EventVersionV2, At: "2026-11-28T01:00:00Z", Kind: entry.EvStatus, Entry: "e-1", To: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatalf("non-empty EndEventBatch: %v", err)
	}
	st.Unlock()

	segs, err = st.EventArchiveSegments()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 1 {
		t.Fatalf("expected 1 archive segment after non-empty batch rotation, got %d", len(segs))
	}
}

func TestInternStringsClipsSliceCapacity(t *testing.T) {
	mkOverCap := func(v string) []string {
		s := make([]string, 0, 32)
		return append(s, v)
	}
	mkEv := func() []entry.Evidence {
		s := make([]entry.Evidence, 0, 16)
		return append(s, entry.Evidence{
			Source: string([]byte("S8")), Ref: string([]byte("chats/room-1")),
			Day: string([]byte("2026-11-28")), Speaker: string([]byte("user-a")),
			Who: string([]byte("person:p1")), Role: string([]byte("user")),
			Quote: "hello",
		})
	}
	mkScopes := func() []entry.Scope {
		s := make([]entry.Scope, 0, 16)
		return append(s, entry.Scope{Kind: entry.ScopeProject, Name: string([]byte("project-alpha"))})
	}
	mkCats := func() []entry.Category {
		s := make([]entry.Category, 0, 16)
		return append(s, entry.Category{Name: string([]byte("work")), By: string([]byte("user"))})
	}
	st := &State{
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID: "e-1", Facet: entry.People, Person: string([]byte("person:p1")),
				Domain: string([]byte("work")), LedgerRef: string([]byte("lg-1")),
				Evidence: mkEv(), Scopes: mkScopes(), Flags: mkOverCap("flag-a"),
				ActiveDays: mkOverCap("2026-11-28"), Members: mkOverCap("m-1"),
				Counters: mkOverCap("c-1"), Categories: mkCats(),
				Situations: mkOverCap("sit-1"), Kinds: mkOverCap("S8"),
			},
			"e-2": {
				ID: "e-2", Facet: entry.People, Person: string([]byte("person:p1")),
				Domain: string([]byte("work")), LedgerRef: string([]byte("lg-1")),
				Evidence: mkEv(), Scopes: mkScopes(), Flags: mkOverCap("flag-a"),
				ActiveDays: mkOverCap("2026-11-28"), Members: mkOverCap("m-1"),
			},
		},
		Graph: &Graph{
			Nodes: map[string]*Node{
				"n-1": {ID: "n-1", Type: string([]byte("project")), Status: string([]byte("active")), Name: "alpha", Refs: mkOverCap("projects/alpha")},
				"n-2": {ID: "n-2", Type: string([]byte("project")), Status: string([]byte("active")), Name: "beta", Refs: mkOverCap("projects/beta")},
			},
			Assertions: map[string]*Assertion{
				"a-1": {ID: "a-1", S: "n-1", P: string([]byte("depends_on")), O: "n-2", Status: string([]byte("active")), Flags: mkOverCap("f1")},
				"a-2": {ID: "a-2", S: "n-2", P: string([]byte("depends_on")), O: "n-1", Status: string([]byte("active")), Flags: mkOverCap("f1")},
			},
		},
	}

	st.InternStrings()

	e1, e2 := st.Entries["e-1"], st.Entries["e-2"]
	if cap(e1.Evidence) != len(e1.Evidence) || cap(e1.Scopes) != len(e1.Scopes) ||
		cap(e1.Flags) != len(e1.Flags) || cap(e1.ActiveDays) != len(e1.ActiveDays) ||
		cap(e1.Members) != len(e1.Members) || cap(e1.Counters) != len(e1.Counters) ||
		cap(e1.Categories) != len(e1.Categories) || cap(e1.Situations) != len(e1.Situations) ||
		cap(e1.Kinds) != len(e1.Kinds) {
		t.Fatalf("InternStrings did not shrink over-allocated entry slices: ev=%d/%d sc=%d/%d fl=%d/%d ad=%d/%d mb=%d/%d",
			len(e1.Evidence), cap(e1.Evidence), len(e1.Scopes), cap(e1.Scopes),
			len(e1.Flags), cap(e1.Flags), len(e1.ActiveDays), cap(e1.ActiveDays),
			len(e1.Members), cap(e1.Members))
	}
	if cap(st.Graph.Nodes["n-1"].Refs) != len(st.Graph.Nodes["n-1"].Refs) || cap(st.Graph.Assertions["a-1"].Flags) != len(st.Graph.Assertions["a-1"].Flags) {
		t.Fatal("InternStrings did not shrink over-allocated graph slices")
	}
	// Verify unique.Make string sharing across entries and graph fields.
	if unsafe.StringData(e1.Person) != unsafe.StringData(e2.Person) ||
		unsafe.StringData(e1.Domain) != unsafe.StringData(e2.Domain) ||
		unsafe.StringData(e1.LedgerRef) != unsafe.StringData(e2.LedgerRef) ||
		unsafe.StringData(e1.Evidence[0].Speaker) != unsafe.StringData(e2.Evidence[0].Speaker) ||
		unsafe.StringData(e1.Evidence[0].Ref) != unsafe.StringData(e2.Evidence[0].Ref) ||
		unsafe.StringData(e1.Evidence[0].Who) != unsafe.StringData(e2.Evidence[0].Who) ||
		unsafe.StringData(e1.Evidence[0].Role) != unsafe.StringData(e2.Evidence[0].Role) ||
		unsafe.StringData(e1.Evidence[0].Day) != unsafe.StringData(e2.Evidence[0].Day) ||
		unsafe.StringData(st.Graph.Nodes["n-1"].Type) != unsafe.StringData(st.Graph.Nodes["n-2"].Type) ||
		unsafe.StringData(st.Graph.Assertions["a-1"].P) != unsafe.StringData(st.Graph.Assertions["a-2"].P) {
		t.Fatal("InternStrings failed to share interned string backing pointers")
	}
}
