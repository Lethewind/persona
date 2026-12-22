package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

type recordingLexiconBaselineCase struct {
	Name   string       `json:"name"`
	Budget int          `json:"budget"`
	State  *store.State `json:"-"`
}

type recordingLexiconBaselineFile struct {
	VerifiedAgainst string            `json:"verified_against"`
	Cases           map[string]string `json:"cases"`
}

func recordingLexiconBaselineCases() []recordingLexiconBaselineCase {
	// Case 1: multiple projects, multiple entries (including nil/deleted and cross-field hits),
	// contacts with Score and Ties fallback, cross-pool deduplication (contact surface kept, max weight wins),
	// and deterministic tie-breaking by strings.Compare.
	multiState := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:c2": {Person: "person:c2", Name: "Lumen Synthis", Aliases: []string{"Lum", "Project Orion"}, Score: 4},
			"person:c1": {Person: "person:c1", Name: "Kappa Synthex", Aliases: []string{"Kix"}, Ties: map[string]int{"chats/a": 3, "chats/b": 2}},
			"person:c3": nil,
			"person:c4": {Person: "person:c4", Name: "Zero Weight Contact"},
		},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "orion", Name: "Project Orion", Aliases: []string{"Orion Core", "ORION-2"}},
				{ID: "kestrel", Name: "Project Kestrel", Aliases: []string{"Kestrel Hub"}},
				{ID: "zephyr", Name: "Project Zephyr", Aliases: []string{"Zeph"}},
				{ID: "unmentioned", Name: "Project Harbor"},
			},
		},
		Entries: map[string]*entry.Entry{
			"e1":  {ID: "e1", Object: "Project Orion rollout", Subject: "release"},
			"e2":  {ID: "e2", Target: "orion-2 migration"},
			"e3":  {ID: "e3", Scopes: []entry.Scope{{Name: "Orion Core"}}},
			"e4":  {ID: "e4", Person: "person:c1", Object: "orion milestone"},
			"e5":  {ID: "e5", Object: "Kestrel Hub latency"},
			"e6":  {ID: "e6", Subject: "kestrel", Target: "dashboard"},
			"e7":  {ID: "e7", Object: "Zeph sync"},
			"e8":  {ID: "e8", Object: "Project Orion deleted hit", Deleted: true},
			"e9":  nil,
			"e10": {ID: "e10", Object: "Project Zephyr", Subject: "cross-field"},
			// Cross-field match: Object ends with "Kes", Subject starts with "trel" (newline stripped by norm.Q).
			"e11": {ID: "e11", Object: "Kes", Subject: "trel"},
		},
	}

	// Case 2: normalization edge cases — NFKC full-width characters, mixed case, punctuation,
	// zero-width characters, single-rune project ID excluded vs 2-rune project ID included,
	// >40-rune surface excluded from output while still scoring project entries, and punctuation-only surface.
	longSurface := "Overlong Synthetic Project Surface Exceeding Forty Runes Limit"
	normState := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:n1": {Person: "person:n1", Name: "  Ｐｓｉ  Ｓａｍｐｌｏ  ", Aliases: []string{"psi\u200bsamplo", "P. Samplo", "!!!"}, Score: 6},
			"person:n2": {Person: "person:n2", Name: "Cygnus\ufeffMockel", Aliases: []string{"CYGNUS-MOCKEL", "cygnus_mockel"}, Score: 3},
		},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "X", Name: "Project Nova", Aliases: []string{"Ｎｏｖａ－９", "nova.9"}},
				{ID: "Q9", Name: "Project Quartz", Aliases: []string{"Q-9"}},
				{ID: "longid", Name: longSurface, Aliases: []string{"Short Alias For Long"}},
				{ID: "punct", Name: "---", Aliases: []string{"***"}},
			},
		},
		Entries: map[string]*entry.Entry{
			// Should NOT match single-rune ID "X" on Project Nova.
			"ne1": {ID: "ne1", Object: "extra x factor"},
			// Matches NFKC alias "Ｎｏｖａ－９" -> "nova9".
			"ne2": {ID: "ne2", Object: "deployed nova9 canary"},
			// Matches 2-rune ID "Q9" on Project Quartz.
			"ne3": {ID: "ne3", Target: "q9 benchmark"},
			"ne4": {ID: "ne4", Subject: "Q\u200b9 follow-up"},
			// Matches the >40-rune project Name even though the long Name itself is excluded from packed output.
			"ne5": {ID: "ne5", Object: longSurface},
			"ne6": {ID: "ne6", Subject: "short alias for long"},
		},
	}

	// Case 3: byte-budget truncation stops at first whole term that cannot fit (even when a shorter later term fits).
	truncState := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:t1": {Person: "person:t1", Name: "Alpha One", Score: 10},
			"person:t2": {Person: "person:t2", Name: "Bravo Two Three Four", Score: 8},
			"person:t3": {Person: "person:t3", Name: "Spectra Longer Term Exceeds Cap", Score: 6},
			"person:t4": {Person: "person:t4", Name: "Zyx", Score: 2},
		},
	}

	// Case 4: degenerate single-term budget smaller than the first term (UTF-8 boundary fallback).
	utf8FallbackState := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:u1": {Person: "person:u1", Name: "ＡｌｐｈａＢｅｔａ", Score: 9},
		},
	}

	// Case 5: dense 1024-byte production-budget truncation with 70 synthetic projects and 10 contacts.
	denseContacts := map[string]*entry.Contact{}
	for i := 1; i <= 10; i++ {
		id := "person:d" + string(rune('a'+i-1))
		denseContacts[id] = &entry.Contact{
			Person:  id,
			Name:    "Synth Member " + string(rune('A'+i-1)),
			Aliases: []string{"SM-" + string(rune('A'+i-1))},
			Score:   20 - i,
		}
	}
	denseProjects := make([]entry.KBProject, 0, 70)
	denseEntries := map[string]*entry.Entry{}
	for i := 1; i <= 70; i++ {
		code := string([]byte{'P', byte('0' + i/10), byte('0' + i%10)})
		name := "Synth Project " + code
		alias := "SP-" + code
		denseProjects = append(denseProjects, entry.KBProject{
			ID:      code,
			Name:    name,
			Aliases: []string{alias},
		})
		hits := (i * 7) % 5
		for h := 0; h < hits; h++ {
			eid := code + "-" + string(rune('a'+h))
			denseEntries[eid] = &entry.Entry{ID: eid, Object: alias + " workstream"}
		}
	}
	denseState := &store.State{
		Contacts: denseContacts,
		Exits:    &entry.Exits{Projects: denseProjects},
		Entries:  denseEntries,
	}

	return []recordingLexiconBaselineCase{
		{Name: "multi_project_multi_entry_default_budget", Budget: DefaultRecordingLexiconBytes, State: multiState},
		{Name: "multi_project_multi_entry_zero_budget", Budget: 0, State: multiState},
		{Name: "aliases_and_normalization", Budget: DefaultRecordingLexiconBytes, State: normState},
		{Name: "budget_truncation_stop_at_first_overflow", Budget: 40, State: truncState},
		{Name: "budget_exact_two_terms", Budget: len("Alpha One") + len(recordingLexSeparator) + len("Bravo Two Three Four"), State: truncState},
		{Name: "budget_degenerate_utf8_fallback", Budget: 7, State: utf8FallbackState},
		{Name: "dense_1024_byte_truncation", Budget: DefaultRecordingLexiconBytes, State: denseState},
		{Name: "nil_state", Budget: DefaultRecordingLexiconBytes, State: nil},
		{Name: "empty_state", Budget: DefaultRecordingLexiconBytes, State: &store.State{}},
	}
}

// TestRecordingLexiconMatchesPreFixBaseline asserts byte-for-byte equality against
// testdata/recording_lexicon_baseline.json, captured against the unmodified
// pre-change implementation at 40b8f26652603c700f50ccb39c7c61ffebf0091c.
func TestRecordingLexiconMatchesPreFixBaseline(t *testing.T) {
	baselinePath := filepath.Join("testdata", "recording_lexicon_baseline.json")
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("read baseline %s: %v", baselinePath, err)
	}
	var want recordingLexiconBaselineFile
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("parse baseline %s: %v", baselinePath, err)
	}
	const wantPrefix = "verified prior to merge against the unmodified pre-change implementation at 40b8f26652603c700f50ccb39c7c61ffebf0091c"
	if !strings.HasPrefix(want.VerifiedAgainst, wantPrefix) {
		t.Fatalf("baseline verified_against = %q, want prefix %q", want.VerifiedAgainst, wantPrefix)
	}
	cases := recordingLexiconBaselineCases()
	if len(want.Cases) != len(cases) {
		t.Fatalf("baseline case count = %d, want %d", len(want.Cases), len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := buildRecordingLexicon(tc.State, tc.Budget)
			exp, ok := want.Cases[tc.Name]
			if !ok {
				t.Fatalf("missing baseline case %q", tc.Name)
			}
			if got != exp {
				t.Fatalf("lexicon output drift vs pre-fix baseline (%s):\ngot:  %q\nwant: %q", want.VerifiedAgainst, got, exp)
			}
		})
	}
}

type synthLexiconSource struct {
	recent  []wire.KBEntry
	lists   map[string][]wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *synthLexiconSource) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	return s.lists[kind], nil
}

func (s *synthLexiconSource) Recent(_ context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	return s.recent, nil
}

func (s *synthLexiconSource) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{Kind: kind, ID: id}, nil
}

func (s *synthLexiconSource) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}

func (s *synthLexiconSource) Update(_ context.Context, _ wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (s *synthLexiconSource) Owner(_ context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{}, nil
}

func makeSynthRecordingFixture(id, title, day string, updated time.Time) (wire.KBEntry, wire.KBDetail) {
	meta, _ := json.Marshal(map[string]any{
		"id":         id,
		"name":       title,
		"title":      title,
		"started_at": day + "T10:00:00Z",
		"revision":   1,
	})
	e := wire.KBEntry{
		Kind:    "recordings",
		ID:      id,
		Name:    title,
		Updated: updated,
	}
	d := wire.KBDetail{
		Kind:    "recordings",
		ID:      id,
		Meta:    meta,
		Summary: "Synthetic recording summary for " + title + " discussing release milestones.",
	}
	return e, d
}

func makeSynthPersonaChatFixture(id, title string, updated time.Time) (wire.KBEntry, wire.KBDetail) {
	meta, _ := json.Marshal(map[string]any{
		"id":     id,
		"source": "persona",
		"kind":   "assistant",
		"name":   title,
		"mine":   true,
	})
	e := wire.KBEntry{
		Kind:    "chats",
		ID:      id,
		Name:    title,
		Updated: updated,
		Source:  "persona",
		Extra:   "assistant",
	}
	d := wire.KBDetail{
		Kind: "chats",
		ID:   id,
		Meta: meta,
	}
	return e, d
}

func seedSynthProjectsAndEntries(st *store.State, numProjects, numEntries, numContacts int) {
	if numContacts > 0 {
		st.Contacts = map[string]*entry.Contact{}
		for i := 1; i <= numContacts; i++ {
			id := fmt.Sprintf("person:sc-%02d", i)
			st.Contacts[id] = &entry.Contact{
				Person:  id,
				Name:    fmt.Sprintf("Contact Synth %02d", i),
				Aliases: []string{fmt.Sprintf("CS%02d", i)},
				Score:   10 + i,
			}
		}
	}
	projects := make([]entry.KBProject, 0, numProjects)
	for i := 1; i <= numProjects; i++ {
		projects = append(projects, entry.KBProject{
			ID:      fmt.Sprintf("pr%03d", i),
			Name:    fmt.Sprintf("Synth Project %03d", i),
			Aliases: []string{fmt.Sprintf("SP-%03d", i), fmt.Sprintf("Alias %03d", i)},
		})
	}
	st.Exits = &entry.Exits{Projects: projects}
	for i := 1; i <= numEntries; i++ {
		eid := fmt.Sprintf("se-%04d", i)
		projIdx := (i % max(1, numProjects)) + 1
		st.Entries[eid] = &entry.Entry{
			ID:     eid,
			Object: fmt.Sprintf("SP-%03d milestone %d", projIdx, i),
		}
	}
}

// TestRecordingLexiconNormalizationCallCount verifies by exact norm.Q call counts (not wall-clock timing)
// that normalization scales additively as O(entries + project_terms + contact_terms) per build and stays
// invariant to the number of recording units inside RunDaily across prefetch and sequential digestion.
func TestRecordingLexiconNormalizationCallCount(t *testing.T) {
	var calls atomic.Int64
	orig := recordingLexNormFn
	recordingLexNormFn = func(s string) string {
		calls.Add(1)
		return orig(s)
	}
	t.Cleanup(func() { recordingLexNormFn = orig })

	t.Run("single_build_is_additive_not_multiplicative", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			numProjects int
			numEntries  int
			numContacts int
		}{
			{name: "small_10p_50e", numProjects: 10, numEntries: 50, numContacts: 5},
			{name: "medium_40p_200e", numProjects: 40, numEntries: 200, numContacts: 5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &store.State{Entries: map[string]*entry.Entry{}}
				seedSynthProjectsAndEntries(st, tc.numProjects, tc.numEntries, tc.numContacts)
				calls.Store(0)
				out := buildRecordingLexicon(st, DefaultRecordingLexiconBytes)
				got := calls.Load()
				if out == "" {
					t.Fatal("expected non-empty lexicon")
				}
				// Exact expected count: 1 per live entry + 4 per project (Name, >=2-rune ID, 2 Aliases) + 2 per contact (Name, Alias).
				wantExact := int64(tc.numEntries + 4*tc.numProjects + 2*tc.numContacts)
				if got != wantExact {
					t.Fatalf("norm.Q calls = %d, want exact additive count %d (old O(P*E*needles) would exceed %d)",
						got, wantExact, tc.numProjects*tc.numEntries)
				}
			})
		}
	})

	t.Run("run_daily_normalizes_once_regardless_of_recording_count", func(t *testing.T) {
		const day = "2026-12-06"
		updated := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
		now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)
		const numProjects = 12
		const numEntries = 60

		runWithRecordings := func(t *testing.T, workers, numRecs int) int64 {
			t.Helper()
			src := &synthLexiconSource{
				lists:   map[string][]wire.KBEntry{},
				details: map[string]wire.KBDetail{},
				days:    map[string]wire.KBDayResult{},
			}
			// Always include one normal chat so R=0 still executes full RunDaily stage 2.
			ce, cd := makeSynthPersonaChatFixture("persona-count-chat", "Persona Count Chat", updated)
			src.recent = append(src.recent, ce)
			src.details["chats/"+ce.ID] = cd
			src.days[ce.ID+"@"+day] = wire.KBDayResult{
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "14:00 " + norm.Me + ": Always check checksums before release."},
					{N: 2, Text: "14:01 Assistant: Noted."},
				},
			}
			for i := 1; i <= numRecs; i++ {
				rid := fmt.Sprintf("synth-rec-%02d", i)
				re, rd := makeSynthRecordingFixture(rid, fmt.Sprintf("Synth Sync %02d", i), day, updated)
				src.recent = append(src.recent, re)
				src.lists["recordings"] = append(src.lists["recordings"], re)
				src.details["recordings/"+rid] = rd
			}

			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			seedSynthProjectsAndEntries(st.S, numProjects, numEntries, 0)
			cfg := Defaults()
			cfg.Mode = "shadow"
			cfg.Language = "en"
			c := &Curator{
				Src:     src,
				Model:   &stub.Model{},
				St:      st,
				Cfg:     cfg,
				Loc:     time.UTC,
				Now:     func() time.Time { return now },
				Workers: workers,
			}
			calls.Store(0)
			if _, err := c.RunDaily(context.Background(), day, false); err != nil {
				t.Fatalf("RunDaily(workers=%d, numRecs=%d): %v", workers, numRecs, err)
			}
			return calls.Load()
		}

		wantOnce := int64(numEntries + 4*numProjects)
		for _, workers := range []int{1, 4} {
			workers := workers
			t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
				callsR0 := runWithRecordings(t, workers, 0)
				if callsR0 != 0 {
					t.Fatalf("RunDaily(workers=%d) with 0 recordings called recordingLexNormFn %d times, want 0", workers, callsR0)
				}
				callsR1 := runWithRecordings(t, workers, 1)
				if callsR1 != wantOnce {
					t.Fatalf("RunDaily(workers=%d) with 1 recording called recordingLexNormFn %d times, want %d (single pass build)", workers, callsR1, wantOnce)
				}
				callsR6 := runWithRecordings(t, workers, 6)
				if callsR6 != callsR1 {
					t.Fatalf("RunDaily(workers=%d) with 6 recordings called recordingLexNormFn %d times, want identical %d (must not scale with recording count)", workers, callsR6, callsR1)
				}
			})
		}
	})
}

type rankFlipSpyModel struct {
	mu          sync.Mutex
	callOrder   []string
	dailyReqs   map[string][]model.Request
	dailyKeys   map[string][]string
	chatAnswer  string
	emptyAnswer string
}

func (m *rankFlipSpyModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if r.Step != "daily" {
		return model.Response{Text: m.emptyAnswer}, nil
	}
	var parsed struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal([]byte(r.User), &parsed)
	m.mu.Lock()
	if m.dailyReqs == nil {
		m.dailyReqs = map[string][]model.Request{}
		m.dailyKeys = map[string][]string{}
	}
	m.callOrder = append(m.callOrder, parsed.Chat)
	m.dailyReqs[parsed.Chat] = append(m.dailyReqs[parsed.Chat], r)
	m.dailyKeys[parsed.Chat] = append(m.dailyKeys[parsed.Chat], requestKey(r))
	m.mu.Unlock()
	if parsed.Chat == "chats/persona-rank-flip-1" {
		return model.Response{Text: m.chatAnswer}, nil
	}
	return model.Response{Text: m.emptyAnswer}, nil
}

// buildRankFlipDailyFixture constructs a deterministic synthetic English RunDaily fixture where 50
// filler projects fill the 1024-byte recording lexicon budget, leaving room for one cutoff project.
// "Project Cutoff A" (weight 3) starts inside pre-digest L0 while "Project Cutoff B" (weight 2) sits
// outside. High-score chat chats/persona-rank-flip-1 (Score 90) runs before recordings/rec-rank-flip-1
// (Score 65) and observes 3 entries targeting "Project Cutoff B", flipping its post-digest weight to 5 > 3
// so a live re-computation L1 != L0 during sequential digestion would invalidate prefetch's requestKey.
func buildRankFlipDailyFixture(t *testing.T, workers int) (*Curator, *rankFlipSpyModel, string) {
	t.Helper()
	const day = "2026-12-06"
	updated := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Each filler project name is 17 bytes + 3-byte separator = 20 bytes.
	// 50 fillers = 997 bytes (50*17 + 49*3); adding one 16-byte cutoff project ("Project Cutoff A")
	// takes 997 + 3 + 16 = 1016 <= 1024 bytes, while adding a second 16-byte cutoff project would be
	// 1016 + 3 + 16 = 1035 > 1024 bytes.
	projects := make([]entry.KBProject, 0, 52)
	for i := 1; i <= 50; i++ {
		name := fmt.Sprintf("Project Filler %02d", i)
		projects = append(projects, entry.KBProject{ID: fmt.Sprintf("pf%02d", i), Name: name})
		for h := 0; h < 6; h++ {
			eid := fmt.Sprintf("fill-%02d-%d", i, h)
			st.S.Entries[eid] = &entry.Entry{ID: eid, Object: name}
		}
	}
	projects = append(projects,
		entry.KBProject{ID: "cuta", Name: "Project Cutoff A"},
		entry.KBProject{ID: "cutb", Name: "Project Cutoff B"},
	)
	// Seed weights: Project Cutoff A has 2 entries (weight 3); Project Cutoff B has 1 entry (weight 2).
	st.S.Entries["cuta-1"] = &entry.Entry{ID: "cuta-1", Object: "Project Cutoff A"}
	st.S.Entries["cuta-2"] = &entry.Entry{ID: "cuta-2", Object: "Project Cutoff A"}
	st.S.Entries["cutb-1"] = &entry.Entry{ID: "cutb-1", Object: "Project Cutoff B"}
	st.S.Exits = &entry.Exits{Projects: projects}

	l0 := buildRecordingLexicon(st.S, DefaultRecordingLexiconBytes)
	if !strings.Contains(l0, "Project Cutoff A") || strings.Contains(l0, "Project Cutoff B") {
		t.Fatalf("fixture setup failed: L0 must include Project Cutoff A and exclude Project Cutoff B (len=%d): %q", len(l0), l0)
	}

	projectEntries := make([]wire.KBEntry, 0, len(projects))
	for _, p := range projects {
		projectEntries = append(projectEntries, wire.KBEntry{Kind: "projects", ID: p.ID, Name: p.Name})
	}
	ce, cd := makeSynthPersonaChatFixture("persona-rank-flip-1", "Persona Rank Flip Chat", updated)
	re, rd := makeSynthRecordingFixture("rec-rank-flip-1", "Recording Rank Flip Sync", day, updated)
	src := &synthLexiconSource{
		recent: []wire.KBEntry{ce, re},
		lists: map[string][]wire.KBEntry{
			"recordings": {re},
			"projects":   projectEntries,
		},
		details: map[string]wire.KBDetail{
			"chats/" + ce.ID:      cd,
			"recordings/" + re.ID: rd,
		},
		days: map[string]wire.KBDayResult{
			ce.ID + "@" + day: {
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: "16:00 " + norm.Me + ": Always run checksum verification before shipping Project Cutoff B."},
					{N: 2, Text: "16:01 " + norm.Me + ": Always archive release notes when tagging Project Cutoff B."},
					{N: 3, Text: "16:02 " + norm.Me + ": Always verify rollback packages before deploying Project Cutoff B."},
					{N: 4, Text: "16:03 Assistant: Understood."},
				},
			},
		},
	}

	chatAnswer := gAnswer(
		map[string]any{
			"facet":      "workflow",
			"type":       "habit",
			"domain":     "work",
			"confidence": "high",
			"text":       "User always runs checksum verification before shipping Project Cutoff B.",
			"choice":     "Run checksum verification before shipping Project Cutoff B",
			"object":     "Project Cutoff B",
			"scope":      "Project Cutoff B",
			"impact":     map[string]any{"moment": "every_turn", "action": "Include the signed digest gate step when preparing release instructions", "object": "Project Cutoff B"},
			"evidence":   []any{map[string]any{"n": 1, "quote": "Always run checksum verification before shipping Project Cutoff B."}},
		},
		map[string]any{
			"facet":      "workflow",
			"type":       "habit",
			"domain":     "work",
			"confidence": "high",
			"text":       "User always archives release notes when tagging Project Cutoff B.",
			"choice":     "Archive release notes when tagging Project Cutoff B",
			"object":     "Project Cutoff B",
			"scope":      "Project Cutoff B",
			"impact":     map[string]any{"moment": "every_turn", "action": "Prepare an archived changelog bundle during every tag handoff", "object": "Project Cutoff B"},
			"evidence":   []any{map[string]any{"n": 2, "quote": "Always archive release notes when tagging Project Cutoff B."}},
		},
		map[string]any{
			"facet":      "workflow",
			"type":       "habit",
			"domain":     "work",
			"confidence": "high",
			"text":       "User always verifies rollback packages before deploying Project Cutoff B.",
			"choice":     "Verify rollback packages before deploying Project Cutoff B",
			"object":     "Project Cutoff B",
			"scope":      "Project Cutoff B",
			"impact":     map[string]any{"moment": "every_turn", "action": "Confirm a tested recovery archive exists prior to rollout", "object": "Project Cutoff B"},
			"evidence":   []any{map[string]any{"n": 3, "quote": "Always verify rollback packages before deploying Project Cutoff B."}},
		},
	)

	spy := &rankFlipSpyModel{
		chatAnswer:  chatAnswer,
		emptyAnswer: gAnswer(),
	}
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "en"
	c := &Curator{
		Src:     src,
		Model:   spy,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: workers,
	}
	return c, spy, l0
}

// TestRunDailyPrefetchHitsWhenEarlierUnitFlipsProjectRank reproduces the boundary case where an
// earlier high-score unit ingests new entries into st.Entries that swap two projects across the
// 1024-byte recording lexicon cutoff. Sharing the pre-digest lexicon across prefetch and sequential
// digestion keeps requestKey identical so sequential digestion hits the prefetched response with
// zero duplicate live model calls.
func TestRunDailyPrefetchHitsWhenEarlierUnitFlipsProjectRank(t *testing.T) {
	c, spy, l0 := buildRankFlipDailyFixture(t, 4)

	var prefetchedLog string
	c.Logf = func(format string, args ...any) {
		if strings.HasPrefix(format, "prefetched ") {
			prefetchedLog = fmt.Sprintf(format, args...)
		}
	}

	if _, err := c.RunDaily(context.Background(), "2026-12-06", false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}

	// Non-vacuous proof: the earlier chat unit genuinely mutated st.Entries enough to flip the cutoff!
	l1 := buildRecordingLexicon(c.St.S, DefaultRecordingLexiconBytes)
	if l1 == l0 || !strings.Contains(l1, "Project Cutoff B") {
		t.Fatalf("test did not trigger mid-run rank flip: L1 must differ from L0 and include Project Cutoff B\nL0=%q\nL1=%q", l0, l1)
	}

	// Assert prefetch hit: the recording unit called the model ONCE (no cache-miss live retry).
	spy.mu.Lock()
	recReqs := spy.dailyReqs["recordings/rec-rank-flip-1"]
	chatReqs := spy.dailyReqs["chats/persona-rank-flip-1"]
	spy.mu.Unlock()
	if len(chatReqs) != 1 {
		t.Fatalf("chat model calls = %d, want 1", len(chatReqs))
	}
	if len(recReqs) != 1 {
		t.Fatalf("recording model calls = %d, want 1 (sequential digestion must hit prefetch cache despite mid-run rank flip)", len(recReqs))
	}
	var payload struct {
		RecordingLexicon string `json:"recording_lexicon"`
	}
	if err := json.Unmarshal([]byte(recReqs[0].User), &payload); err != nil {
		t.Fatalf("unmarshal recording request user JSON: %v", err)
	}
	if payload.RecordingLexicon != l0 {
		t.Fatalf("recording request lexicon drifted from pre-digest L0:\ngot:  %q\nwant: %q", payload.RecordingLexicon, l0)
	}
	if !strings.HasPrefix(prefetchedLog, "prefetched 2 of 2 calls") {
		t.Fatalf("unexpected prefetch summary log: %q", prefetchedLog)
	}
}

// TestRunDailyWorkersOneVsFourSameRecordingRequestKeys pins that single-threaded (Workers=1, no prefetch)
// and concurrent (Workers=4, with prefetch) RunDaily send the exact same request keys and request JSON
// to the model for the same batch, even when an earlier unit mutates st.Entries across the cutoff boundary.
func TestRunDailyWorkersOneVsFourSameRecordingRequestKeys(t *testing.T) {
	c1, spy1, l0 := buildRankFlipDailyFixture(t, 1)
	if _, err := c1.RunDaily(context.Background(), "2026-12-06", false); err != nil {
		t.Fatalf("RunDaily(Workers=1): %v", err)
	}
	// Pin explicit sequential execution order (not merely implicit triage score 90 > 65): the chat unit
	// must execute and mutate st.Entries strictly before the recording unit is digested.
	wantOrder := []string{"chats/persona-rank-flip-1", "recordings/rec-rank-flip-1"}
	spy1.mu.Lock()
	gotOrder := append([]string(nil), spy1.callOrder...)
	spy1.mu.Unlock()
	if len(gotOrder) != len(wantOrder) || gotOrder[0] != wantOrder[0] || gotOrder[1] != wantOrder[1] {
		t.Fatalf("Workers=1 daily call order = %v, want %v", gotOrder, wantOrder)
	}
	if l1 := buildRecordingLexicon(c1.St.S, DefaultRecordingLexiconBytes); l1 == l0 || !strings.Contains(l1, "Project Cutoff B") {
		t.Fatalf("Workers=1 test did not trigger mid-run rank flip: L1=%q", l1)
	}

	c4, spy4, _ := buildRankFlipDailyFixture(t, 4)
	if _, err := c4.RunDaily(context.Background(), "2026-12-06", false); err != nil {
		t.Fatalf("RunDaily(Workers=4): %v", err)
	}
	if l1 := buildRecordingLexicon(c4.St.S, DefaultRecordingLexiconBytes); l1 == l0 || !strings.Contains(l1, "Project Cutoff B") {
		t.Fatalf("Workers=4 test did not trigger mid-run rank flip: L1=%q", l1)
	}

	for _, ref := range []string{"chats/persona-rank-flip-1", "recordings/rec-rank-flip-1"} {
		k1 := spy1.dailyKeys[ref]
		k4 := spy4.dailyKeys[ref]
		if len(k1) != 1 || len(k4) != 1 {
			t.Fatalf("%s call counts: Workers=1 got %d, Workers=4 got %d (want 1 each)", ref, len(k1), len(k4))
		}
		if k1[0] != k4[0] {
			t.Fatalf("%s requestKey mismatch between Workers=1 and Workers=4:\nWorkers=1: %s\nWorkers=4: %s", ref, k1[0], k4[0])
		}
		if spy1.dailyReqs[ref][0].User != spy4.dailyReqs[ref][0].User {
			t.Fatalf("%s request User JSON differs between Workers=1 and Workers=4", ref)
		}
	}
}

// TestDirectDigestRequestComputesLexiconOnDemand verifies that direct single-unit callers of
// digestRequest (without a pass-level shared lexicon) still compute the recording lexicon on demand.
func TestDirectDigestRequestComputesLexiconOnDemand(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seedSynthProjectsAndEntries(st.S, 3, 6, 2)
	cfg := Defaults()
	cfg.Language = "en"
	c := &Curator{St: st, Cfg: cfg, Loc: time.UTC}
	u := &Unit{
		Ref:    "recordings/direct-rec-1",
		Entity: "recordings",
		Day:    "2026-12-06",
		Meta:   kbsrc.Meta{ID: "direct-rec-1", Name: "Direct Recording", Kind: "recording"},
		Lines:  []norm.Line{{N: 1, Speaker: norm.Me, Body: "Direct recording transcript line."}},
	}
	d := triage.Decision{Chat: u.Ref, Action: triage.Include, Tier: triage.TierEngaged, Shown: map[int]bool{1: true}}
	req, _ := c.digestRequest(c.builder(u.Day, nil), u, d, nil, &known{})

	var payload struct {
		RecordingLexicon string `json:"recording_lexicon"`
	}
	if err := json.Unmarshal([]byte(req.User), &payload); err != nil {
		t.Fatalf("unmarshal direct digestRequest User JSON: %v", err)
	}
	want := buildRecordingLexicon(st.S, DefaultRecordingLexiconBytes)
	if want == "" || payload.RecordingLexicon != want {
		t.Fatalf("direct digestRequest recording_lexicon = %q, want %q", payload.RecordingLexicon, want)
	}
}
