package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const recordStateTestT0 int64 = 1767225600000 // 2026-01-01T00:00:00Z, synthetic.

type recordStateTestClock struct{ ms int64 }

func (c *recordStateTestClock) Now() time.Time { return time.UnixMilli(c.ms) }
func (c *recordStateTestClock) Advance(d time.Duration) {
	c.ms += d.Milliseconds()
}

func recordStateTestStore(t *testing.T, dir string, clk *recordStateTestClock, cfgs ...recordStateConfig) *recordStateStore {
	t.Helper()
	s, err := newRecordStateStore(dir, clk.Now, cfgs...)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return s
}

func recordStateTestFeed(t *testing.T, s *recordStateStore, key string, lines []digestLine) recordStateFeedResult {
	t.Helper()
	res, err := s.Feed(key, lines)
	if err != nil {
		t.Fatalf("feed %s: %v", key, err)
	}
	return res
}

func recordStateTestClaim(t *testing.T, s *recordStateStore) recordStateClaim {
	t.Helper()
	claim, ok, err := s.Claim()
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	return claim
}

func recordStateTestNoClaim(t *testing.T, s *recordStateStore) {
	t.Helper()
	claim, ok, err := s.Claim()
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if ok {
		t.Fatalf("unexpected claim for %s attempt %d", claim.RecordKey, claim.Attempt)
	}
}

func recordStateTestComplete(t *testing.T, s *recordStateStore, claim recordStateClaim, digest recordDigest) {
	t.Helper()
	if err := s.Complete(claim, digest); err != nil {
		t.Fatalf("complete %s: %v", claim.RecordKey, err)
	}
}

func recordStateTestLine(id, text string, at, end int64) digestLine {
	return digestLine{ID: id, Text: text, At: at, End: end}
}

func recordStateTestDigest(title, summary string, evidence ...string) recordDigest {
	return recordDigest{
		Title:     title,
		Summary:   digestFact{Text: summary, Evidence: slices.Clone(evidence)},
		Topics:    []digestFact{{Text: "synthetic topic", Evidence: slices.Clone(evidence)}},
		Decisions: []digestFact{},
		Followups: []digestFact{},
	}
}

func recordStateTestReadState(t *testing.T, s *recordStateStore) []byte {
	t.Helper()
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	return raw
}

func TestRecordStateQuiet15AndRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	rawMarker := "synthetic raw transcript alpha"
	lines := []digestLine{recordStateTestLine("clip-1", rawMarker, recordStateTestT0-86_400_000, recordStateTestT0-86_400_000+1000)}

	if _, err := s.Feed("rec-a", lines); !errors.Is(err, errRecordStateInactive) {
		t.Fatalf("pre-consent feed: want inactive, got %v", err)
	}
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	res := recordStateTestFeed(t, s, "rec-a", lines)
	if !res.Changed || res.Duplicate || len(res.Version) != 64 || res.LineCount != 1 {
		t.Fatalf("unexpected feed result: %+v", res)
	}
	if res.QuietAt != recordStateTestT0+15*60*1000 || res.ProvisionalAt != recordStateTestT0+60*60*1000 {
		t.Fatalf("schedule mismatch: quiet=%d provisional=%d", res.QuietAt, res.ProvisionalAt)
	}
	recordStateTestNoClaim(t, s)

	clk.Advance(10 * time.Minute)
	s = recordStateTestStore(t, dir, clk) // restart mid-quiet window
	recordStateTestNoClaim(t, s)
	clk.Advance(4*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim := recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-a" || claim.Version != res.Version || claim.Attempt != 1 || claim.LineCount != 1 || claim.ClaimedAt != recordStateTestT0+15*60*1000 {
		t.Fatalf("unexpected claim: %+v", claim)
	}
	version, err := recordStateContentVersion("rec-a", lines)
	if err != nil || version != claim.Version {
		t.Fatalf("content version mismatch: %q %v vs %q", version, err, claim.Version)
	}
	digest := recordStateTestDigest("synthetic digest title", "synthetic summary", "clip-1")
	recordStateTestComplete(t, s, claim, digest)

	results := s.EligibleResults()
	if len(results) != 1 || results[0].RecordKey != "rec-a" || results[0].Version != res.Version || results[0].Digest.Title != "synthetic digest title" {
		t.Fatalf("unexpected results: %+v", results)
	}
	if results[0].Epoch != s.CurrentEpoch() {
		t.Fatalf("result epoch mismatch")
	}
	// Private state file: 0600 regular, dir 0700, no raw transcript text.
	info, err := os.Lstat(s.path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("state file not private regular: %v %v", info, err)
	}
	dinfo, err := os.Lstat(dir)
	if err != nil || !dinfo.IsDir() || dinfo.Mode().Perm()&0077 != 0 {
		t.Fatalf("state dir not private directory: %v %v", dinfo, err)
	}
	stateRaw := string(recordStateTestReadState(t, s))
	if strings.Contains(stateRaw, rawMarker) {
		t.Fatalf("raw transcript text persisted in state")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != recordStateFileName {
		t.Fatalf("unexpected dir entries: %v %v", entries, err)
	}

	// Dedup after digest: identical re-feed does nothing; restart keeps result.
	clk.Advance(5 * time.Minute)
	again := recordStateTestFeed(t, s, "rec-a", lines)
	if again.Changed || !again.Duplicate || again.Version != res.Version {
		t.Fatalf("expected duplicate feed: %+v", again)
	}
	clk.Advance(60 * time.Minute)
	recordStateTestNoClaim(t, s)
	s = recordStateTestStore(t, dir, clk)
	results = s.EligibleResults()
	if len(results) != 1 || results[0].Version != res.Version || results[0].Digest.Title != "synthetic digest title" {
		t.Fatalf("results after restart: %+v", results)
	}
	recordStateTestNoClaim(t, s)
}

func TestRecordStateHourlyProvisionalDuringGrowth(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	line := func(i int) digestLine {
		at := recordStateTestT0 + int64(i)*1000
		return digestLine{ID: fmt.Sprintf("clip-%d", i), Text: fmt.Sprintf("synthetic growth line %d", i), At: at, End: at + 500}
	}
	var lines []digestLine
	lines = append(lines, line(0))
	recordStateTestFeed(t, s, "rec-growth", lines)

	for i := 1; i <= 5; i++ {
		clk.Advance(10 * time.Minute)
		lines = append(lines, line(i))
		res := recordStateTestFeed(t, s, "rec-growth", []digestLine{line(i)})
		if !res.Changed || res.QuietAt != clk.ms+15*60*1000 || res.ProvisionalAt != recordStateTestT0+60*60*1000 {
			t.Fatalf("growth schedule i=%d: %+v", i, res)
		}
	}
	// Restart mid-growth: the provisional deadline/since must survive disk.
	s = recordStateTestStore(t, dir, clk)
	// Last change was t0+50m: quiet due t0+65m, provisional due t0+60m.
	clk.Advance(9*time.Minute + 30*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(30 * time.Second)
	claim := recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-growth" || claim.Attempt != 1 || claim.LineCount != 6 {
		t.Fatalf("unexpected provisional claim: %+v", claim)
	}
	wantVersion, err := recordStateContentVersion("rec-growth", lines)
	if err != nil || wantVersion != claim.Version {
		t.Fatalf("version helper: %v %q vs %q", err, wantVersion, claim.Version)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic provisional title", "synthetic summary", "clip-0", "clip-5"))

	// Second growth cycle after a completed digest: provisional is anchored at
	// the first change of the cycle (t0+61m), so it fires at t0+121m; continuous
	// changes every 10m keep quiet from firing before that.
	clk.Advance(time.Minute)
	lines = append(lines, line(6))
	res := recordStateTestFeed(t, s, "rec-growth", []digestLine{line(6)})
	if res.ProvisionalAt != recordStateTestT0+121*60*1000 || res.QuietAt != recordStateTestT0+76*60*1000 {
		t.Fatalf("second cycle schedule: %+v", res)
	}
	for i := 7; i <= 11; i++ {
		clk.Advance(10 * time.Minute)
		lines = append(lines, line(i))
		recordStateTestFeed(t, s, "rec-growth", []digestLine{line(i)})
	}
	// Now t0+111m; quiet due t0+126m, provisional due t0+121m.
	clk.Advance(9*time.Minute + 30*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(30 * time.Second)
	claim = recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-growth" || claim.Attempt != 1 || claim.LineCount != 12 {
		t.Fatalf("unexpected second provisional claim: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic second provisional", "synthetic summary", "clip-11"))
}

func TestRecordStateDedupAndEdits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	a := recordStateTestLine("clip-a", "synthetic line a", recordStateTestT0, recordStateTestT0+100)
	b := recordStateTestLine("clip-b", "synthetic line b", recordStateTestT0+200, recordStateTestT0+300)
	v1 := recordStateTestFeed(t, s, "rec-1", []digestLine{a, b})
	if !v1.Changed || v1.LineCount != 2 {
		t.Fatalf("v1 feed: %+v", v1)
	}
	clk.Advance(5 * time.Minute)
	dup := recordStateTestFeed(t, s, "rec-1", []digestLine{b, a})
	if dup.Changed || !dup.Duplicate || dup.Version != v1.Version || dup.QuietAt != v1.QuietAt || dup.QuietAt != recordStateTestT0+15*60*1000 {
		t.Fatalf("duplicate feed reset schedule: %+v", dup)
	}
	clk.Advance(10 * time.Minute) // t0+15m
	claim := recordStateTestClaim(t, s)
	if claim.Version != v1.Version {
		t.Fatalf("claim version: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic v1 title", "synthetic summary", "clip-a"))
	clk.Advance(5 * time.Minute)
	dup = recordStateTestFeed(t, s, "rec-1", []digestLine{a, b})
	if dup.Changed || !dup.Duplicate {
		t.Fatalf("duplicate after digest: %+v", dup)
	}
	recordStateTestNoClaim(t, s)
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v1.Version {
		t.Fatalf("dedup results: %+v", got)
	}

	// Edit same ID: version changes, old digest is replaced immediately, and
	// the quiet timer restarts from the edit time.
	clk.Advance(time.Minute) // t0+21m
	editedA := recordStateTestLine("clip-a", "synthetic line a edited", recordStateTestT0, recordStateTestT0+100)
	v2 := recordStateTestFeed(t, s, "rec-1", []digestLine{editedA})
	if !v2.Changed || v2.Version == v1.Version || v2.QuietAt != clk.ms+15*60*1000 || v2.LineCount != 2 {
		t.Fatalf("edit feed: %+v", v2)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("old digest still eligible after edit: %+v", got)
	}
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim = recordStateTestClaim(t, s)
	if claim.Version != v2.Version || claim.Attempt != 1 {
		t.Fatalf("claim after edit: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic v2 title", "synthetic summary", "clip-b"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v2.Version || got[0].Digest.Title != "synthetic v2 title" {
		t.Fatalf("v2 results: %+v", got)
	}

	// Overlapping batch: duplicate b plus new c; identical duplicates inside a
	// batch are accepted, conflicting duplicates are rejected without change.
	clk.Advance(4 * time.Minute)
	c := recordStateTestLine("clip-c", "synthetic line c", recordStateTestT0+400, recordStateTestT0+500)
	d := recordStateTestLine("clip-d", "synthetic line d", recordStateTestT0+600, recordStateTestT0+700)
	v3 := recordStateTestFeed(t, s, "rec-1", []digestLine{b, c, c, d})
	if !v3.Changed || v3.Version == v2.Version || v3.LineCount != 4 {
		t.Fatalf("overlap feed: %+v", v3)
	}
	conflictA := recordStateTestLine("clip-dup", "synthetic duplicate one", recordStateTestT0+800, recordStateTestT0+900)
	conflictB := recordStateTestLine("clip-dup", "synthetic duplicate two", recordStateTestT0+800, recordStateTestT0+900)
	if _, err := s.Feed("rec-1", []digestLine{conflictA, conflictB}); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("conflicting duplicate in batch: want invalid, got %v", err)
	}
	stateRaw := recordStateTestReadState(t, s)
	var ps recordStatePersistState
	if err := json.Unmarshal(stateRaw, &ps); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if len(ps.Records) != 1 || ps.Records[0].Version != v3.Version || len(ps.Records[0].Lines) != 4 {
		t.Fatalf("conflict mutated state: %+v", ps.Records)
	}
}

func TestRecordStateInFlightInvalidationAndStaleRejection(t *testing.T) {
	t.Run("stale complete", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatalf("activate: %v", err)
		}
		orig := recordStateTestLine("clip-1", "synthetic original", recordStateTestT0, recordStateTestT0+10)
		v1 := recordStateTestFeed(t, s, "rec-a", []digestLine{orig})
		clk.Advance(15 * time.Minute)
		claim1 := recordStateTestClaim(t, s)
		if claim1.Version != v1.Version {
			t.Fatalf("claim1: %+v", claim1)
		}
		clk.Advance(time.Minute)
		edit := recordStateTestLine("clip-1", "synthetic edited", recordStateTestT0, recordStateTestT0+10)
		v2 := recordStateTestFeed(t, s, "rec-a", []digestLine{edit})
		if !v2.Changed || v2.Version == v1.Version {
			t.Fatalf("edit did not change version: %+v", v2)
		}
		recordStateTestNoClaim(t, s)

		err := s.Complete(claim1, recordStateTestDigest("synthetic stale title", "synthetic stale summary", "clip-1"))
		if !errors.Is(err, errRecordStateStale) {
			t.Fatalf("stale complete: want stale, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("stale digest stored: %+v", got)
		}
		clk.Advance(14 * time.Minute) // t0+30m: v2 quiet due at t0+31m
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Minute)
		claim2 := recordStateTestClaim(t, s)
		if claim2.Version != v2.Version || claim2.Attempt != 1 || claim2.Token == claim1.Token {
			t.Fatalf("replacement claim: %+v", claim2)
		}
		recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic v2 title", "synthetic summary", "clip-1"))
		got := s.EligibleResults()
		if len(got) != 1 || got[0].Version != v2.Version || got[0].Digest.Title != "synthetic v2 title" {
			t.Fatalf("replacement results: %+v", got)
		}
	})

	t.Run("stale fail releases without penalizing replacement", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatalf("activate: %v", err)
		}
		orig := recordStateTestLine("clip-1", "synthetic original", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-a", []digestLine{orig})
		clk.Advance(15 * time.Minute)
		claim1 := recordStateTestClaim(t, s)
		clk.Advance(time.Minute)
		edit := recordStateTestLine("clip-1", "synthetic edited", recordStateTestT0, recordStateTestT0+10)
		v2 := recordStateTestFeed(t, s, "rec-a", []digestLine{edit})
		if err := s.Fail(claim1); err != nil {
			t.Fatalf("stale fail: %v", err)
		}
		recordStateTestNoClaim(t, s)
		clk.Advance(14 * time.Minute)
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Minute)
		claim2 := recordStateTestClaim(t, s)
		if claim2.Version != v2.Version || claim2.Attempt != 1 {
			t.Fatalf("replacement after stale fail: %+v", claim2)
		}
		recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic v2 title", "synthetic summary", "clip-1"))
	})

	t.Run("lease reaps stale claim without penalizing replacement", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatalf("activate: %v", err)
		}
		orig := recordStateTestLine("clip-1", "synthetic original", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-a", []digestLine{orig})
		clk.Advance(15 * time.Minute)
		recordStateTestClaim(t, s)
		clk.Advance(time.Minute)
		edit := recordStateTestLine("clip-1", "synthetic edited", recordStateTestT0, recordStateTestT0+10)
		v2 := recordStateTestFeed(t, s, "rec-a", []digestLine{edit})
		clk.Advance(15 * time.Minute) // t0+31m: lease expired at t0+25m, v2 quiet reached
		claim := recordStateTestClaim(t, s)
		if claim.Version != v2.Version || claim.Attempt != 1 {
			t.Fatalf("replacement after lease reap: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic v2 title", "synthetic summary", "clip-1"))
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v2.Version {
			t.Fatalf("results: %+v", got)
		}
	})
}

func TestRecordStateBoundedRetriesAndFailureRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	line := recordStateTestLine("clip-1", "synthetic retry line", recordStateTestT0, recordStateTestT0+10)
	v1 := recordStateTestFeed(t, s, "rec-retry", []digestLine{line})
	clk.Advance(15 * time.Minute)
	claim := recordStateTestClaim(t, s)
	if claim.Attempt != 1 {
		t.Fatalf("attempt 1: %+v", claim)
	}
	if err := s.Fail(claim); err != nil {
		t.Fatalf("fail 1: %v", err)
	}
	recordStateTestNoClaim(t, s)
	clk.Advance(30 * time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(30 * time.Second) // +1m backoff
	claim = recordStateTestClaim(t, s)
	if claim.Attempt != 2 {
		t.Fatalf("attempt 2: %+v", claim)
	}
	if err := s.Fail(claim); err != nil {
		t.Fatalf("fail 2: %v", err)
	}
	clk.Advance(time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second) // +2m backoff
	claim = recordStateTestClaim(t, s)
	if claim.Attempt != 3 {
		t.Fatalf("attempt 3: %+v", claim)
	}
	if err := s.Fail(claim); err != nil {
		t.Fatalf("fail 3: %v", err)
	}
	clk.Advance(60 * time.Minute)
	recordStateTestNoClaim(t, s)
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("exhausted results: %+v", got)
	}
	s = recordStateTestStore(t, dir, clk)
	recordStateTestNoClaim(t, s) // exhaustion survives restart

	// New content version resets the retry budget.
	edited := recordStateTestLine("clip-1", "synthetic retry line edited", recordStateTestT0, recordStateTestT0+10)
	v2 := recordStateTestFeed(t, s, "rec-retry", []digestLine{edited})
	if !v2.Changed || v2.Version == v1.Version {
		t.Fatalf("edit after exhaustion: %+v", v2)
	}
	clk.Advance(15 * time.Minute)
	claim = recordStateTestClaim(t, s)
	if claim.Attempt != 1 || claim.Version != v2.Version {
		t.Fatalf("fresh version claim: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic recovered title", "synthetic summary", "clip-1"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v2.Version {
		t.Fatalf("recovered results: %+v", got)
	}

	// Lease expiry counts as the failed attempt and schedules a backoff retry.
	dir2 := filepath.Join(t.TempDir(), "record-digest-v1")
	clk2 := &recordStateTestClock{ms: recordStateTestT0}
	s2 := recordStateTestStore(t, dir2, clk2)
	if err := s2.Activate(); err != nil {
		t.Fatalf("activate2: %v", err)
	}
	recordStateTestFeed(t, s2, "rec-lease", []digestLine{recordStateTestLine("clip-l", "synthetic lease line", recordStateTestT0, recordStateTestT0+10)})
	clk2.Advance(15 * time.Minute)
	claim = recordStateTestClaim(t, s2)
	if claim.Attempt != 1 {
		t.Fatalf("lease claim: %+v", claim)
	}
	clk2.Advance(10 * time.Minute) // lease elapses; reap sets retry at now+1m
	recordStateTestNoClaim(t, s2)
	clk2.Advance(time.Minute)
	claim = recordStateTestClaim(t, s2)
	if claim.Attempt != 2 {
		t.Fatalf("claim after lease expiry: %+v", claim)
	}
	recordStateTestComplete(t, s2, claim, recordStateTestDigest("synthetic lease title", "synthetic summary", "clip-l"))
}

func TestRecordStateRevocationEpochResetAndPostConsent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	oldMarker := "synthetic old conversation line"
	oldLines := []digestLine{recordStateTestLine("clip-old", oldMarker, recordStateTestT0-7*24*60*60*1000, recordStateTestT0-7*24*60*60*1000+1000)}
	if _, err := s.Feed("rec-old", oldLines); !errors.Is(err, errRecordStateInactive) {
		t.Fatalf("pre-consent feed: %v", err)
	}
	if s.Active() || len(s.EligibleResults()) != 0 {
		t.Fatalf("store active before consent")
	}
	recordStateTestNoClaim(t, s)
	if _, err := os.Lstat(filepath.Join(dir, recordStateFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written before consent: %v", err)
	}
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	epoch1 := s.CurrentEpoch()
	if epoch1 <= 0 {
		t.Fatalf("epoch1: %d", epoch1)
	}
	if s.ConsentSince() != recordStateTestT0 {
		t.Fatalf("consent start: want %d, got %d", recordStateTestT0, s.ConsentSince())
	}
	v1 := recordStateTestFeed(t, s, "rec-old", oldLines)
	if err := s.Activate(); err != nil || s.CurrentEpoch() != epoch1 {
		t.Fatalf("idempotent activate reset epoch: %v %d", err, s.CurrentEpoch())
	}
	// Late-arriving old timestamps do not short-circuit the quiet window.
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim := recordStateTestClaim(t, s)
	if claim.Version != v1.Version || claim.Epoch != epoch1 {
		t.Fatalf("old conversation claim: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic old title", "synthetic summary", "clip-old"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Digest.Title != "synthetic old title" {
		t.Fatalf("old conversation result: %+v", got)
	}

	// Create an in-flight claim, then revoke consent.
	lineB := recordStateTestLine("clip-b", "synthetic line b", recordStateTestT0, recordStateTestT0+10)
	vB := recordStateTestFeed(t, s, "rec-b", []digestLine{lineB})
	clk.Advance(15 * time.Minute)
	claimB := recordStateTestClaim(t, s)
	if claimB.Version != vB.Version {
		t.Fatalf("claimB: %+v", claimB)
	}
	clk.Advance(time.Minute)
	if err := s.Revoke(); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if s.Active() || s.CurrentEpoch() != 0 || s.ConsentSince() != 0 {
		t.Fatalf("still active after revoke")
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("results after revoke: %+v", got)
	}
	if _, err := s.Feed("rec-b", []digestLine{lineB}); !errors.Is(err, errRecordStateInactive) {
		t.Fatalf("feed after revoke: %v", err)
	}
	recordStateTestNoClaim(t, s)
	if err := s.Complete(claimB, recordStateTestDigest("synthetic revoked title", "synthetic summary", "clip-b")); err == nil {
		t.Fatalf("revoked claim accepted")
	}
	stateRaw := string(recordStateTestReadState(t, s))
	if strings.Contains(stateRaw, oldMarker) || strings.Contains(stateRaw, "synthetic old title") || strings.Contains(stateRaw, "synthetic line b") {
		t.Fatalf("revoked state retained old content/digest")
	}
	var ps recordStatePersistState
	if err := json.Unmarshal([]byte(stateRaw), &ps); err != nil {
		t.Fatalf("decode revoked state: %v", err)
	}
	if ps.Epoch != 0 || len(ps.Records) != 0 || ps.Inflight != nil {
		t.Fatalf("revoked state not cleared: %+v", ps)
	}

	// Restart remains inactive; reactivation gets a fresh epoch and no backfill.
	s = recordStateTestStore(t, dir, clk)
	if s.Active() || len(s.EligibleResults()) != 0 {
		t.Fatalf("restart resurrected revoked state")
	}
	recordStateTestNoClaim(t, s)
	if err := s.Activate(); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	epoch2 := s.CurrentEpoch()
	if epoch2 <= epoch1 {
		t.Fatalf("epoch did not advance: %d -> %d", epoch1, epoch2)
	}
	if s.ConsentSince() != clk.ms {
		t.Fatalf("reactivation consent start: want %d, got %d", clk.ms, s.ConsentSince())
	}
	clk.Advance(60 * time.Minute)
	recordStateTestNoClaim(t, s)
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("backfill after reactivation: %+v", got)
	}
	// A late-arriving old conversation fed after the new consent is accepted.
	clk.Advance(time.Minute)
	res2 := recordStateTestFeed(t, s, "rec-old", oldLines)
	if !res2.Changed || res2.QuietAt != clk.ms+15*60*1000 {
		t.Fatalf("post-consent old feed: %+v", res2)
	}
	clk.Advance(15 * time.Minute)
	claim2 := recordStateTestClaim(t, s)
	if claim2.Epoch != epoch2 || claim2.Version != res2.Version || claim2.Token == claimB.Token {
		t.Fatalf("new epoch claim: %+v", claim2)
	}
	recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic new epoch title", "synthetic summary", "clip-old"))
	if err := s.Complete(claimB, recordStateTestDigest("synthetic old epoch title", "synthetic summary", "clip-b")); err == nil {
		t.Fatalf("old epoch claim accepted after reactivation")
	}
	got := s.EligibleResults()
	if len(got) != 1 || got[0].Epoch != epoch2 || got[0].Digest.Title != "synthetic new epoch title" {
		t.Fatalf("new epoch results: %+v", got)
	}
}

func TestRecordStateLateArrivingOldConversation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	old := recordStateTestLine("clip-old-1", "synthetic late old line", recordStateTestT0-30*24*60*60*1000, recordStateTestT0-30*24*60*60*1000+1000)
	res := recordStateTestFeed(t, s, "rec-late", []digestLine{old})
	if !res.Changed || res.QuietAt != clk.ms+15*60*1000 {
		t.Fatalf("late old line schedule used line time: %+v", res)
	}
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim := recordStateTestClaim(t, s)
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic late title", "synthetic summary", "clip-old-1"))

	// Another old-conversation line arrives an hour later: it changes the
	// version and restarts quiet from arrival time, not from its old At.
	clk.Advance(time.Hour)
	later := recordStateTestLine("clip-old-2", "synthetic late old line 2", recordStateTestT0-31*24*60*60*1000, recordStateTestT0-31*24*60*60*1000+1000)
	res2 := recordStateTestFeed(t, s, "rec-late", []digestLine{later})
	if !res2.Changed || res2.QuietAt != clk.ms+15*60*1000 {
		t.Fatalf("late old line 2 schedule: %+v", res2)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("stale digest stayed eligible: %+v", got)
	}
	clk.Advance(15 * time.Minute)
	claim2 := recordStateTestClaim(t, s)
	if claim2.Version != res2.Version {
		t.Fatalf("late old line 2 claim: %+v", claim2)
	}
	recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic late title 2", "synthetic summary", "clip-old-2"))
}

func TestRecordStateVersionReplacementAndRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	a := recordStateTestLine("clip-a", "synthetic version a", recordStateTestT0, recordStateTestT0+100)
	b := recordStateTestLine("clip-b", "synthetic version b", recordStateTestT0+200, recordStateTestT0+300)
	v1 := recordStateTestFeed(t, s, "rec-v", []digestLine{a, b})
	clk.Advance(15 * time.Minute)
	claim := recordStateTestClaim(t, s)
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic version 1", "synthetic summary", "clip-a", "clip-b"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v1.Version {
		t.Fatalf("v1 results: %+v", got)
	}

	clk.Advance(5 * time.Minute)
	editedB := recordStateTestLine("clip-b", "synthetic version b edited", recordStateTestT0+200, recordStateTestT0+300)
	v2 := recordStateTestFeed(t, s, "rec-v", []digestLine{editedB})
	if !v2.Changed || v2.Version == v1.Version {
		t.Fatalf("v2 feed: %+v", v2)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("v1 digest eligible after replacement: %+v", got)
	}
	s = recordStateTestStore(t, dir, clk)
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("v1 digest resurrected after restart: %+v", got)
	}
	clk.Advance(15 * time.Minute)
	claim = recordStateTestClaim(t, s)
	if claim.Version != v2.Version {
		t.Fatalf("v2 claim after restart: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic version 2", "synthetic summary", "clip-a", "clip-b"))
	s = recordStateTestStore(t, dir, clk)
	got := s.EligibleResults()
	if len(got) != 1 || got[0].Version != v2.Version || got[0].Digest.Title != "synthetic version 2" {
		t.Fatalf("v2 results after restart: %+v", got)
	}

	// Editing only timestamps is also a version replacement.
	clk.Advance(5 * time.Minute)
	retimedA := recordStateTestLine("clip-a", "synthetic version a", recordStateTestT0+50, recordStateTestT0+150)
	v3 := recordStateTestFeed(t, s, "rec-v", []digestLine{retimedA})
	if !v3.Changed || v3.Version == v2.Version {
		t.Fatalf("retime feed: %+v", v3)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("v2 digest eligible after retime replacement: %+v", got)
	}
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim = recordStateTestClaim(t, s)
	if claim.Version != v3.Version {
		t.Fatalf("v3 claim: %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic version 3", "synthetic summary", "clip-a"))
	got = s.EligibleResults()
	if len(got) != 1 || got[0].Version != v3.Version || got[0].Digest.Title != "synthetic version 3" {
		t.Fatalf("v3 results: %+v", got)
	}
}

func TestRecordStateOneInFlightAndOrdering(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	recordStateTestFeed(t, s, "rec-b", []digestLine{recordStateTestLine("b-1", "synthetic b", recordStateTestT0, recordStateTestT0+10)})
	recordStateTestFeed(t, s, "rec-a", []digestLine{recordStateTestLine("a-1", "synthetic a", recordStateTestT0, recordStateTestT0+10)})
	clk.Advance(5 * time.Minute)
	recordStateTestFeed(t, s, "rec-c", []digestLine{recordStateTestLine("c-1", "synthetic c", recordStateTestT0, recordStateTestT0+10)})
	clk.Advance(10 * time.Minute) // t0+15m: rec-a and rec-b due (tie -> rec-a), rec-c due t0+20m
	claim := recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-a" {
		t.Fatalf("ordering: want rec-a, got %+v", claim)
	}
	recordStateTestNoClaim(t, s) // one in flight
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic a title", "synthetic summary", "a-1"))
	claim = recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-b" {
		t.Fatalf("second claim: want rec-b, got %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic b title", "synthetic summary", "b-1"))
	recordStateTestNoClaim(t, s)
	clk.Advance(5 * time.Minute) // t0+20m
	claim = recordStateTestClaim(t, s)
	if claim.RecordKey != "rec-c" {
		t.Fatalf("third claim: want rec-c, got %+v", claim)
	}
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic c title", "synthetic summary", "c-1"))
	got := s.EligibleResults()
	if len(got) != 3 || got[0].RecordKey != "rec-a" || got[1].RecordKey != "rec-b" || got[2].RecordKey != "rec-c" {
		t.Fatalf("result ordering/dedup: %+v", got)
	}
}

func TestRecordStateRestartAbandonsInflightClaim(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatalf("activate: %v", err)
	}
	line := recordStateTestLine("clip-r", "synthetic restart line", recordStateTestT0, recordStateTestT0+10)
	recordStateTestFeed(t, s, "rec-r", []digestLine{line})
	clk.Advance(15 * time.Minute)
	claim1 := recordStateTestClaim(t, s)
	if claim1.Attempt != 1 {
		t.Fatalf("claim1: %+v", claim1)
	}
	s = recordStateTestStore(t, dir, clk) // restart discards the in-flight worker
	claim2 := recordStateTestClaim(t, s)
	if claim2.Attempt != 2 || claim2.Token == claim1.Token || claim2.RecordKey != "rec-r" {
		t.Fatalf("claim after restart: %+v", claim2)
	}
	if err := s.Complete(claim1, recordStateTestDigest("synthetic lost title", "synthetic summary", "clip-r")); err == nil {
		t.Fatalf("claim from before restart accepted")
	}
	recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic restart title", "synthetic summary", "clip-r"))

	// Bounded retries still apply across restarts: with MaxAttempts=2 the
	// second abandoned claim exhausts the version.
	dir2 := filepath.Join(t.TempDir(), "record-digest-v1")
	clk2 := &recordStateTestClock{ms: recordStateTestT0}
	cfg := defaultRecordStateConfig()
	cfg.MaxAttempts = 2
	s2 := recordStateTestStore(t, dir2, clk2, cfg)
	if err := s2.Activate(); err != nil {
		t.Fatalf("activate2: %v", err)
	}
	line2 := recordStateTestLine("clip-r2", "synthetic restart line 2", recordStateTestT0, recordStateTestT0+10)
	recordStateTestFeed(t, s2, "rec-r2", []digestLine{line2})
	clk2.Advance(15 * time.Minute)
	recordStateTestClaim(t, s2)
	s2 = recordStateTestStore(t, dir2, clk2, cfg)
	claimR2 := recordStateTestClaim(t, s2)
	if claimR2.Attempt != 2 {
		t.Fatalf("attempt 2 before exhaustion: %+v", claimR2)
	}
	s2 = recordStateTestStore(t, dir2, clk2, cfg)
	recordStateTestNoClaim(t, s2)
	clk2.Advance(60 * time.Minute)
	recordStateTestNoClaim(t, s2)
	if got := s2.EligibleResults(); len(got) != 0 {
		t.Fatalf("exhausted across restart results: %+v", got)
	}
}

func TestRecordStateAtomicPrivateStorageAndBounds(t *testing.T) {
	t.Run("atomic write rollback", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("directory permission rollback requires non-root")
		}
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatalf("activate: %v", err)
		}
		lineA := recordStateTestLine("clip-a", "synthetic atomic a", recordStateTestT0, recordStateTestT0+10)
		vA := recordStateTestFeed(t, s, "rec-a", []digestLine{lineA})
		lineB := recordStateTestLine("clip-b", "synthetic atomic b", recordStateTestT0, recordStateTestT0+10)
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatalf("chmod read-only: %v", err)
		}
		_, err := s.Feed("rec-b", []digestLine{lineB})
		if !errors.Is(err, errRecordStateStorage) {
			_ = os.Chmod(dir, 0700)
			if err == nil {
				t.Skip("filesystem allowed write in read-only directory")
			}
			t.Fatalf("feed during storage failure: want storage error, got %v", err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatalf("chmod restore: %v", err)
		}
		// rec-b was rolled back out of memory: only rec-a is claimable.
		clk.Advance(15 * time.Minute)
		claim := recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-a" || claim.Version != vA.Version {
			t.Fatalf("rollback leaked rec-b or lost rec-a: %+v", claim)
		}
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatalf("chmod read-only 2: %v", err)
		}
		err = s.Complete(claim, recordStateTestDigest("synthetic atomic title", "synthetic summary", "clip-a"))
		if !errors.Is(err, errRecordStateStorage) {
			_ = os.Chmod(dir, 0700)
			t.Fatalf("complete during storage failure: want storage error, got %v", err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatalf("chmod restore 2: %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("failed complete kept digest: %+v", got)
		}
		recordStateTestNoClaim(t, s)
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic atomic title", "synthetic summary", "clip-a"))
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != vA.Version {
			t.Fatalf("complete after recovery: %+v", got)
		}
		resB := recordStateTestFeed(t, s, "rec-b", []digestLine{lineB})
		if !resB.Changed {
			t.Fatalf("feed after recovery: %+v", resB)
		}
	})

	t.Run("corrupt and private checks", func(t *testing.T) {
		clk := &recordStateTestClock{ms: recordStateTestT0}
		base := t.TempDir()
		// Invalid JSON
		d1 := filepath.Join(base, "badjson")
		if err := os.Mkdir(d1, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d1, recordStateFileName), []byte("not-json"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d1, clk.Now); !errors.Is(err, errRecordStateCorrupt) {
			t.Fatalf("bad json: want corrupt, got %v", err)
		}
		// Wrong magic
		d2 := filepath.Join(base, "badmagic")
		if err := os.Mkdir(d2, 0700); err != nil {
			t.Fatal(err)
		}
		badMagic := []byte(`{"magic":"wrong","epoch":0,"last_epoch":0,"seq":0,"records":[]}`)
		if err := os.WriteFile(filepath.Join(d2, recordStateFileName), badMagic, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d2, clk.Now); !errors.Is(err, errRecordStateCorrupt) {
			t.Fatalf("bad magic: want corrupt, got %v", err)
		}
		// Loose permissions
		d3 := filepath.Join(base, "loose")
		if err := os.Mkdir(d3, 0700); err != nil {
			t.Fatal(err)
		}
		valid := []byte(`{"magic":"rayneo-record-digest-state-v1","epoch":0,"last_epoch":0,"seq":0,"records":[]}`)
		p3 := filepath.Join(d3, recordStateFileName)
		if err := os.WriteFile(p3, valid, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p3, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d3, clk.Now); !errors.Is(err, errRecordStateStorage) {
			t.Fatalf("loose perms: want storage, got %v", err)
		}
		// Symlink state file
		d4 := filepath.Join(base, "symlink")
		if err := os.Mkdir(d4, 0700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(base, "target.json")
		if err := os.WriteFile(target, valid, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(d4, recordStateFileName)); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d4, clk.Now); !errors.Is(err, errRecordStateStorage) {
			t.Fatalf("symlink state: want storage, got %v", err)
		}
		// Oversized state file
		d5 := filepath.Join(base, "oversize")
		if err := os.Mkdir(d5, 0700); err != nil {
			t.Fatal(err)
		}
		big := make([]byte, 600)
		for i := range big {
			big[i] = ' '
		}
		if err := os.WriteFile(filepath.Join(d5, recordStateFileName), big, 0600); err != nil {
			t.Fatal(err)
		}
		cfg := defaultRecordStateConfig()
		cfg.MaxStateBytes = 512
		if _, err := newRecordStateStore(d5, clk.Now, cfg); !errors.Is(err, errRecordStateCorrupt) {
			t.Fatalf("oversized state: want corrupt, got %v", err)
		}
		// Directory writable check: state file stays private and temp files are gone.
		d6 := filepath.Join(t.TempDir(), "fresh")
		if err := os.Mkdir(d6, 0700); err != nil {
			t.Fatal(err)
		}
		s := recordStateTestStore(t, d6, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		recordStateTestFeed(t, s, "rec-x", []digestLine{recordStateTestLine("clip-x", "synthetic x", recordStateTestT0, recordStateTestT0+10)})
		entries, err := os.ReadDir(d6)
		if err != nil || len(entries) != 1 || entries[0].Name() != recordStateFileName {
			t.Fatalf("temp files left behind: %v %v", entries, err)
		}
		info, err := os.Lstat(filepath.Join(d6, recordStateFileName))
		if err != nil || info.Mode().Perm()&0077 != 0 || !info.Mode().IsRegular() {
			t.Fatalf("state file not private: %v %v", info, err)
		}
		// Loose directory permissions are rejected.
		d7 := filepath.Join(base, "loosedir")
		if err := os.Mkdir(d7, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d7, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d7, clk.Now); !errors.Is(err, errRecordStateStorage) {
			t.Fatalf("loose dir: want storage, got %v", err)
		}
		// Tampering with a persisted line fingerprint breaks the version check.
		raw := recordStateTestReadState(t, s)
		var ps recordStatePersistState
		if err := json.Unmarshal(raw, &ps); err != nil || len(ps.Records) != 1 || len(ps.Records[0].Lines) != 1 {
			t.Fatalf("decode state for tamper: %v %+v", err, ps.Records)
		}
		ps.Records[0].Lines[0].TextHash = strings.Repeat("0", 64)
		tampered, err := json.Marshal(ps)
		if err != nil {
			t.Fatal(err)
		}
		d8 := filepath.Join(base, "tampered")
		if err := os.Mkdir(d8, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d8, recordStateFileName), tampered, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(d8, clk.Now); !errors.Is(err, errRecordStateCorrupt) {
			t.Fatalf("tampered hash: want corrupt, got %v", err)
		}
	})

	t.Run("capacity bounds", func(t *testing.T) {
		clk := &recordStateTestClock{ms: recordStateTestT0}
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		cfg := defaultRecordStateConfig()
		cfg.MaxRecords = 1
		cfg.MaxLinesPerRecord = 2
		s := recordStateTestStore(t, dir, clk, cfg)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		l1 := recordStateTestLine("c1", "synthetic cap 1", recordStateTestT0, recordStateTestT0+10)
		l2 := recordStateTestLine("c2", "synthetic cap 2", recordStateTestT0, recordStateTestT0+10)
		l3 := recordStateTestLine("c3", "synthetic cap 3", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-cap", []digestLine{l1, l2})
		if _, err := s.Feed("rec-cap", []digestLine{l3}); !errors.Is(err, errRecordStateCapacity) {
			t.Fatalf("line limit: want capacity, got %v", err)
		}
		if _, err := s.Feed("rec-other", []digestLine{l1}); !errors.Is(err, errRecordStateCapacity) {
			t.Fatalf("record limit: want capacity, got %v", err)
		}
		s = recordStateTestStore(t, dir, clk, cfg)
		clk.Advance(15 * time.Minute)
		claim := recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-cap" || claim.LineCount != 2 {
			t.Fatalf("state after capacity error: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic cap title", "synthetic summary", "c1"))

		// State byte bound: an over-limit feed fails closed and rolls back.
		dir2 := filepath.Join(t.TempDir(), "record-digest-v1")
		cfg2 := defaultRecordStateConfig()
		cfg2.MaxStateBytes = 512
		cfg2.MaxDigestBytes = 512
		cfg2.MaxLinesPerRecord = 8
		clk2 := &recordStateTestClock{ms: recordStateTestT0}
		s2 := recordStateTestStore(t, dir2, clk2, cfg2)
		if err := s2.Activate(); err != nil {
			t.Fatal(err)
		}
		bigID := strings.Repeat("i", 100)
		bigLines := []digestLine{
			recordStateTestLine(bigID+"1", "synthetic big one", recordStateTestT0, recordStateTestT0+10),
			recordStateTestLine(bigID+"2", "synthetic big two", recordStateTestT0, recordStateTestT0+10),
			recordStateTestLine(bigID+"3", "synthetic big three", recordStateTestT0, recordStateTestT0+10),
		}
		if _, err := s2.Feed("rec-big", bigLines); !errors.Is(err, errRecordStateCapacity) {
			t.Fatalf("state byte limit: want capacity, got %v", err)
		}
		raw := recordStateTestReadState(t, s2)
		if len(raw) > cfg2.MaxStateBytes {
			t.Fatalf("state file exceeded bound: %d > %d", len(raw), cfg2.MaxStateBytes)
		}
		s2 = recordStateTestStore(t, dir2, clk2, cfg2)
		if !s2.Active() || len(s2.EligibleResults()) != 0 {
			t.Fatalf("reload after byte capacity rollback: active=%v", s2.Active())
		}
		clk2.Advance(15 * time.Minute)
		recordStateTestNoClaim(t, s2)
	})
}

func TestRecordStateDigestValidationAndCloneSafety(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	a := recordStateTestLine("clip-a", "synthetic validate a", recordStateTestT0, recordStateTestT0+10)
	b := recordStateTestLine("clip-b", "synthetic validate b", recordStateTestT0+20, recordStateTestT0+30)
	recordStateTestFeed(t, s, "rec-val", []digestLine{a, b})
	clk.Advance(15 * time.Minute)
	claim := recordStateTestClaim(t, s)

	badEvidence := recordStateTestDigest("synthetic bad", "synthetic summary", "clip-missing")
	if err := s.Complete(claim, badEvidence); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("unknown evidence: want invalid, got %v", err)
	}
	recordStateTestNoClaim(t, s) // invalid digest did not consume the claim
	badTitle := recordStateTestDigest("", "synthetic summary", "clip-a")
	if err := s.Complete(claim, badTitle); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("empty title: want invalid, got %v", err)
	}
	tooMany := recordStateTestDigest("synthetic too many", "synthetic summary", "clip-a")
	for i := 0; i < recordStateMaxFacts+1; i++ {
		tooMany.Topics = append(tooMany.Topics, digestFact{Text: "synthetic topic", Evidence: []string{"clip-a"}})
	}
	if err := s.Complete(claim, tooMany); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("too many facts: want invalid, got %v", err)
	}
	tooLong := recordStateTestDigest("synthetic too long", "synthetic summary", "clip-a")
	tooLong.Summary.Text = strings.Repeat("x", recordStateMaxFactRunes+1)
	if err := s.Complete(claim, tooLong); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("too long fact: want invalid, got %v", err)
	}

	good := recordDigest{
		Title:     "synthetic safe title",
		Summary:   digestFact{Text: "synthetic safe summary", Evidence: []string{"clip-a"}},
		Topics:    []digestFact{{Text: "synthetic safe topic", Evidence: []string{"clip-b"}}},
		Decisions: []digestFact{{Text: "synthetic safe decision", Evidence: []string{"clip-a", "clip-b"}}},
		Followups: []digestFact{{Text: "synthetic safe followup", Evidence: []string{"clip-b"}}},
	}
	recordStateTestComplete(t, s, claim, good)
	// Mutating caller-owned slices after Complete must not alter stored state.
	good.Title = "mutated title"
	good.Summary.Evidence[0] = "mutated"
	good.Topics[0].Text = "mutated topic"
	results := s.EligibleResults()
	if len(results) != 1 {
		t.Fatalf("results: %+v", results)
	}
	d := results[0].Digest
	if d.Title != "synthetic safe title" || d.Summary.Evidence[0] != "clip-a" || d.Topics[0].Text != "synthetic safe topic" {
		t.Fatalf("stored digest was aliased/mutated: %+v", d)
	}
	// Mutating a returned digest must not alter stored state either.
	d.Title = "mutated return"
	d.Summary.Evidence[0] = "mutated return"
	again := s.EligibleResults()
	if len(again) != 1 || again[0].Digest.Title != "synthetic safe title" || again[0].Digest.Summary.Evidence[0] != "clip-a" {
		t.Fatalf("returned digest aliased state: %+v", again)
	}
	// Restart keeps the validated digest and rejects any tampered evidence state.
	s = recordStateTestStore(t, dir, clk)
	reloaded := s.EligibleResults()
	if len(reloaded) != 1 || reloaded[0].Digest.Title != "synthetic safe title" {
		t.Fatalf("reloaded digest: %+v", reloaded)
	}
}

func TestRecordStateGenerationRejectsInFlightRevival(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	lineA := recordStateTestLine("clip-1", "synthetic generation A", recordStateTestT0, recordStateTestT0+10)
	lineB := recordStateTestLine("clip-1", "synthetic generation B", recordStateTestT0, recordStateTestT0+10)
	vA := recordStateTestFeed(t, s, "rec-gen", []digestLine{lineA})
	if vA.Generation != 1 {
		t.Fatalf("initial generation: %+v", vA)
	}
	clk.Advance(15 * time.Minute)
	claim1 := recordStateTestClaim(t, s)
	if claim1.Generation != 1 || claim1.Version != vA.Version {
		t.Fatalf("claim1: %+v", claim1)
	}
	clk.Advance(time.Minute)
	vB := recordStateTestFeed(t, s, "rec-gen", []digestLine{lineB})
	if !vB.Changed || vB.Generation != 2 || vB.Version == vA.Version {
		t.Fatalf("B feed: %+v", vB)
	}
	clk.Advance(time.Minute)
	vA2 := recordStateTestFeed(t, s, "rec-gen", []digestLine{lineA})
	if !vA2.Changed || vA2.Version != vA.Version || vA2.Generation != 3 {
		t.Fatalf("A->B->A feed: %+v (want version %s gen 3)", vA2, vA.Version)
	}
	recordStateTestNoClaim(t, s) // the old generation still occupies the single-flight slot
	// The old claim carries generation 1; even though the content version is A
	// again, Complete must reject it as stale and never revive the old result.
	err := s.Complete(claim1, recordStateTestDigest("synthetic revived title", "synthetic summary", "clip-1"))
	if !errors.Is(err, errRecordStateStale) {
		t.Fatalf("stale A->B->A complete: want stale, got %v", err)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("old claim result stored after A->B->A: %+v", got)
	}
	clk.Advance(14*time.Minute + 59*time.Second) // quiet from revert at t0+17 ends t0+32
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim2 := recordStateTestClaim(t, s)
	if claim2.Version != vA.Version || claim2.Generation != 3 || claim2.Attempt != 1 || claim2.Token == claim1.Token {
		t.Fatalf("replacement claim: %+v", claim2)
	}
	recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic current title", "synthetic summary", "clip-1"))
	got := s.EligibleResults()
	if len(got) != 1 || got[0].Version != vA2.Version || got[0].Digest.Title != "synthetic current title" {
		t.Fatalf("current result: %+v", got)
	}

	// Persist A->B->A with the old claim still in flight, then restart. The
	// stale inflight marker must not make the state file corrupt, and the old
	// claim must not revive after reload.
	dir2 := filepath.Join(t.TempDir(), "record-digest-v1")
	clk2 := &recordStateTestClock{ms: recordStateTestT0}
	s2 := recordStateTestStore(t, dir2, clk2)
	if err := s2.Activate(); err != nil {
		t.Fatal(err)
	}
	vA = recordStateTestFeed(t, s2, "rec-gen", []digestLine{lineA})
	clk2.Advance(15 * time.Minute)
	oldClaim := recordStateTestClaim(t, s2)
	if oldClaim.Generation != 1 || oldClaim.Version != vA.Version {
		t.Fatalf("oldClaim: %+v", oldClaim)
	}
	clk2.Advance(time.Minute)
	if res := recordStateTestFeed(t, s2, "rec-gen", []digestLine{lineB}); res.Generation != 2 {
		t.Fatalf("B feed persisted case: %+v", res)
	}
	clk2.Advance(time.Minute)
	reverted := recordStateTestFeed(t, s2, "rec-gen", []digestLine{lineA})
	if reverted.Version != vA.Version || reverted.Generation != 3 {
		t.Fatalf("revert persisted case: %+v", reverted)
	}
	s2 = recordStateTestStore(t, dir2, clk2) // must reload without corrupt state
	if got := s2.EligibleResults(); len(got) != 0 {
		t.Fatalf("results after restart: %+v", got)
	}
	if err := s2.Complete(oldClaim, recordStateTestDigest("synthetic lost title", "synthetic summary", "clip-1")); err == nil {
		t.Fatalf("claim before restart accepted after A->B->A")
	}
	clk2.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s2)
	clk2.Advance(time.Second)
	claimNew := recordStateTestClaim(t, s2)
	if claimNew.Version != reverted.Version || claimNew.Generation != 3 || claimNew.Attempt != 1 || claimNew.Token == oldClaim.Token {
		t.Fatalf("claim after restart A->B->A: %+v", claimNew)
	}
	recordStateTestComplete(t, s2, claimNew, recordStateTestDigest("synthetic reloaded title", "synthetic summary", "clip-1"))
	got = s2.EligibleResults()
	if len(got) != 1 || got[0].Version != reverted.Version || got[0].Digest.Title != "synthetic reloaded title" {
		t.Fatalf("results after reloaded A->B->A: %+v", got)
	}
	s2 = recordStateTestStore(t, dir2, clk2)
	if len(s2.EligibleResults()) != 1 {
		t.Fatalf("state did not reload after final completion")
	}
}

func TestRecordStateCompleteChecksLeaseExpiryAndRecovers(t *testing.T) {
	t.Run("expired complete rejected and retried", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		line := recordStateTestLine("clip-1", "synthetic lease line", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-lease", []digestLine{line})
		clk.Advance(15 * time.Minute)
		claim1 := recordStateTestClaim(t, s)
		if claim1.Attempt != 1 {
			t.Fatalf("claim1: %+v", claim1)
		}
		clk.Advance(11 * time.Minute) // 1 minute past the 10m lease
		err := s.Complete(claim1, recordStateTestDigest("synthetic late title", "synthetic summary", "clip-1"))
		if !errors.Is(err, errRecordStateExpired) || !errors.Is(err, errRecordStateStale) {
			t.Fatalf("expired complete: want expired+stale, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("expired digest stored: %+v", got)
		}
		recordStateTestNoClaim(t, s)
		clk.Advance(59 * time.Second)
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Second) // 1m retry backoff after expired attempt 1
		claim2 := recordStateTestClaim(t, s)
		if claim2.Attempt != 2 || claim2.Token == claim1.Token {
			t.Fatalf("recovery claim: %+v", claim2)
		}
		recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic recovered title", "synthetic summary", "clip-1"))
		got := s.EligibleResults()
		if len(got) != 1 || got[0].Digest.Title != "synthetic recovered title" {
			t.Fatalf("recovered result: %+v", got)
		}
	})

	t.Run("just before lease deadline succeeds", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		line := recordStateTestLine("clip-1", "synthetic deadline line", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-deadline", []digestLine{line})
		clk.Advance(15 * time.Minute)
		claim := recordStateTestClaim(t, s)
		clk.Advance(9*time.Minute + 59*time.Second)
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic deadline title", "synthetic summary", "clip-1"))
		if got := s.EligibleResults(); len(got) != 1 {
			t.Fatalf("deadline result: %+v", got)
		}
	})

	t.Run("reap then old complete cannot disturb new claim", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		line := recordStateTestLine("clip-1", "synthetic reap line", recordStateTestT0, recordStateTestT0+10)
		recordStateTestFeed(t, s, "rec-reap", []digestLine{line})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		clk.Advance(11 * time.Minute)
		recordStateTestNoClaim(t, s) // Claim reaps the expired lease and schedules retry at +1m
		if err := s.Complete(oldClaim, recordStateTestDigest("synthetic reap old title", "synthetic summary", "clip-1")); err == nil {
			t.Fatalf("old claim accepted after reap")
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("old claim result stored: %+v", got)
		}
		clk.Advance(time.Minute)
		claimNew := recordStateTestClaim(t, s)
		if claimNew.Attempt != 2 || claimNew.Token == oldClaim.Token {
			t.Fatalf("new claim after reap: %+v", claimNew)
		}
		recordStateTestComplete(t, s, claimNew, recordStateTestDigest("synthetic reap new title", "synthetic summary", "clip-1"))
		got := s.EligibleResults()
		if len(got) != 1 || got[0].Digest.Title != "synthetic reap new title" {
			t.Fatalf("new result: %+v", got)
		}
	})
}

func TestRecordStateFeedSnapshotDeletesAndInvalidatesDigest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	l1 := recordStateTestLine("clip-a", "synthetic snapshot a", recordStateTestT0+1, recordStateTestT0+2)
	l2 := recordStateTestLine("clip-b", "synthetic snapshot b", recordStateTestT0+3, recordStateTestT0+4)
	l3 := recordStateTestLine("clip-c", "synthetic snapshot c", recordStateTestT0+5, recordStateTestT0+6)
	res, err := s.FeedSnapshot("rec-snap", []digestLine{l1, l2, l3})
	if err != nil || !res.Changed || res.LineCount != 3 || res.Generation != 1 || res.Removed != 0 || res.Deleted {
		t.Fatalf("initial snapshot: %+v %v", res, err)
	}
	v1 := res.Version
	clk.Advance(15 * time.Minute)
	claim := recordStateTestClaim(t, s)
	recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic snapshot v1", "synthetic summary", "clip-a", "clip-b", "clip-c"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != v1 {
		t.Fatalf("v1 results: %+v", got)
	}

	// Remove clip-b in the complete snapshot: version changes, old digest is
	// immediately ineligible and does not come back after restart.
	clk.Advance(5 * time.Minute)
	res2, err := s.FeedSnapshot("rec-snap", []digestLine{l1, l3})
	if err != nil || !res2.Changed || res2.Removed != 1 || res2.LineCount != 2 || res2.Generation != 2 || res2.Version == v1 {
		t.Fatalf("snapshot removal: %+v %v", res2, err)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("old digest eligible after snapshot removal: %+v", got)
	}
	s = recordStateTestStore(t, dir, clk)
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("old digest resurrected after restart: %+v", got)
	}
	dup, err := s.FeedSnapshot("rec-snap", []digestLine{l3, l1})
	if err != nil || dup.Changed || !dup.Duplicate || dup.Version != res2.Version || dup.Generation != 2 {
		t.Fatalf("duplicate snapshot: %+v %v", dup, err)
	}
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim2 := recordStateTestClaim(t, s)
	if claim2.Version != res2.Version || claim2.LineCount != 2 {
		t.Fatalf("v2 claim: %+v", claim2)
	}
	recordStateTestComplete(t, s, claim2, recordStateTestDigest("synthetic snapshot v2", "synthetic summary", "clip-a", "clip-c"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != res2.Version || got[0].Digest.Title != "synthetic snapshot v2" {
		t.Fatalf("v2 results: %+v", got)
	}

	// Edit via snapshot, then remove a line while a claim is in flight: the
	// old claim must be rejected and the replacement version scheduled.
	clk.Advance(5 * time.Minute)
	l3b := recordStateTestLine("clip-c", "synthetic snapshot c edited", recordStateTestT0+5, recordStateTestT0+6)
	res3, err := s.FeedSnapshot("rec-snap", []digestLine{l1, l3b})
	if err != nil || !res3.Changed || res3.Removed != 0 || res3.Generation != 3 || res3.Version == res2.Version {
		t.Fatalf("snapshot edit: %+v %v", res3, err)
	}
	clk.Advance(15 * time.Minute)
	claim3 := recordStateTestClaim(t, s)
	clk.Advance(time.Minute)
	res4, err := s.FeedSnapshot("rec-snap", []digestLine{l1})
	if err != nil || !res4.Changed || res4.Removed != 1 || res4.LineCount != 1 || res4.Generation != 4 {
		t.Fatalf("snapshot removal while in flight: %+v %v", res4, err)
	}
	if err := s.Complete(claim3, recordStateTestDigest("synthetic snapshot stale", "synthetic summary", "clip-a", "clip-c")); !errors.Is(err, errRecordStateStale) {
		t.Fatalf("in-flight snapshot removal complete: want stale, got %v", err)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("stale snapshot digest stored: %+v", got)
	}
	clk.Advance(14*time.Minute + 59*time.Second)
	recordStateTestNoClaim(t, s)
	clk.Advance(time.Second)
	claim4 := recordStateTestClaim(t, s)
	if claim4.Version != res4.Version || claim4.LineCount != 1 || claim4.Generation != 4 {
		t.Fatalf("v4 claim: %+v", claim4)
	}
	recordStateTestComplete(t, s, claim4, recordStateTestDigest("synthetic snapshot v4", "synthetic summary", "clip-a"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Version != res4.Version {
		t.Fatalf("v4 results: %+v", got)
	}

	// Empty snapshot deletes the record and leaves a replay tombstone.
	clk.Advance(time.Minute)
	empty, err := s.FeedSnapshot("rec-snap", nil)
	if err != nil || !empty.Changed || !empty.Deleted || empty.Removed != 1 || empty.LineCount != 0 {
		t.Fatalf("empty snapshot: %+v %v", empty, err)
	}
	if got := s.EligibleResults(); len(got) != 0 {
		t.Fatalf("deleted record still eligible: %+v", got)
	}
	recordStateTestNoClaim(t, s)
	if strings.Contains(string(recordStateTestReadState(t, s)), "synthetic snapshot v4") {
		t.Fatalf("deleted record digest remained on disk")
	}
	replay, err := s.FeedSnapshot("rec-snap", []digestLine{l1})
	if err != nil || replay.Changed || !replay.Duplicate || !replay.Reclaimed || replay.Version != res4.Version {
		t.Fatalf("replay after delete: %+v %v", replay, err)
	}
	if _, err := s.FeedSnapshot("rec-snap", []digestLine{l1, l2}); !errors.Is(err, errRecordStateReclaimed) {
		t.Fatalf("changed replay after delete: want reclaimed, got %v", err)
	}
	clk.Advance(60 * time.Minute)
	recordStateTestNoClaim(t, s)
	if err := s.Reopen("rec-snap"); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	res5, err := s.FeedSnapshot("rec-snap", []digestLine{l1, l2})
	if err != nil || !res5.Changed || res5.Generation <= res4.Generation {
		t.Fatalf("snapshot after reopen: %+v %v", res5, err)
	}
	clk.Advance(15 * time.Minute)
	claim5 := recordStateTestClaim(t, s)
	recordStateTestComplete(t, s, claim5, recordStateTestDigest("synthetic snapshot reopened", "synthetic summary", "clip-a", "clip-b"))
	if got := s.EligibleResults(); len(got) != 1 || got[0].Digest.Title != "synthetic snapshot reopened" {
		t.Fatalf("reopened results: %+v", got)
	}
	s = recordStateTestStore(t, dir, clk)
	if got := s.EligibleResults(); len(got) != 1 || got[0].Digest.Title != "synthetic snapshot reopened" {
		t.Fatalf("reopened reload results: %+v", got)
	}

	// Snapshot deletion while a claim is in flight must still reload cleanly
	// even though the in-flight record no longer exists.
	dir2 := filepath.Join(t.TempDir(), "record-digest-v1")
	clk2 := &recordStateTestClock{ms: recordStateTestT0}
	s2 := recordStateTestStore(t, dir2, clk2)
	if err := s2.Activate(); err != nil {
		t.Fatal(err)
	}
	x := recordStateTestLine("clip-x", "synthetic snapshot x", recordStateTestT0+1, recordStateTestT0+2)
	y := recordStateTestLine("clip-y", "synthetic snapshot y", recordStateTestT0+3, recordStateTestT0+4)
	vxy := recordStateTestFeed(t, s2, "rec-del", []digestLine{x, y})
	clk2.Advance(15 * time.Minute)
	oldClaim := recordStateTestClaim(t, s2)
	clk2.Advance(time.Minute)
	del, err := s2.FeedSnapshot("rec-del", nil)
	if err != nil || !del.Deleted {
		t.Fatalf("delete in-flight record: %+v %v", del, err)
	}
	s2 = recordStateTestStore(t, dir2, clk2) // must reload without corrupt state
	if len(s2.EligibleResults()) != 0 {
		t.Fatalf("in-flight deleted record results: %+v", s2.EligibleResults())
	}
	if err := s2.Complete(oldClaim, recordStateTestDigest("synthetic deleted stale", "synthetic summary", "clip-x")); err == nil {
		t.Fatalf("deleted record old claim accepted")
	}
	rep, err := s2.FeedSnapshot("rec-del", []digestLine{x, y})
	if err != nil || !rep.Duplicate || !rep.Reclaimed || rep.Version != vxy.Version {
		t.Fatalf("deleted record replay: %+v %v", rep, err)
	}
}

func TestRecordStateDefaultCapacityElevenRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	cfg := defaultRecordStateConfig()
	if cfg.MaxLinesPerRecord < 1616 || cfg.MaxRecords < 11 {
		t.Fatalf("default capacity too small: %+v", cfg)
	}
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	counts := []int{1616, 660, 1616, 660, 1616, 660, 1616, 660, 1616, 660, 1616}
	keys := make([]string, len(counts))
	linesByKey := make(map[string][]digestLine, len(counts))
	for i, count := range counts {
		key := fmt.Sprintf("rec-%02d", i)
		keys[i] = key
		lines := make([]digestLine, count)
		base := recordStateTestT0 + int64(i)*1000
		for j := 0; j < count; j++ {
			lines[j] = digestLine{
				ID:   fmt.Sprintf("r%02d-clip-%04d", i, j),
				Text: fmt.Sprintf("synthetic bulk record %d line %d", i, j),
				At:   base + int64(j),
				End:  base + int64(j) + 1,
			}
		}
		res, err := s.Feed(key, lines)
		if err != nil {
			t.Fatalf("feed %s (%d lines): %v", key, count, err)
		}
		if !res.Changed || res.LineCount != count || res.Generation <= int64(i) || len(res.Version) != 64 {
			t.Fatalf("feed %s: %+v", key, res)
		}
		linesByKey[key] = lines
	}
	raw := recordStateTestReadState(t, s)
	if len(raw) > cfg.MaxStateBytes {
		t.Fatalf("state file %d exceeds default bound %d", len(raw), cfg.MaxStateBytes)
	}
	if strings.Contains(string(raw), "synthetic bulk record") {
		t.Fatalf("raw transcript text persisted in large state")
	}
	// Dedup of the complete 1616-line snapshot before restart.
	dup, err := s.FeedSnapshot(keys[0], linesByKey[keys[0]])
	if err != nil || dup.Changed || !dup.Duplicate || dup.LineCount != 1616 {
		t.Fatalf("dedup 1616 snapshot: %+v %v", dup, err)
	}

	// Restart, then claim and complete all 11 records.
	s = recordStateTestStore(t, dir, clk)
	if !s.Active() {
		t.Fatalf("store inactive after restart")
	}
	clk.Advance(15 * time.Minute)
	for i, key := range keys {
		claim, ok, err := s.Claim()
		if err != nil || !ok {
			t.Fatalf("claim %s: ok=%v err=%v", key, ok, err)
		}
		if claim.RecordKey != key || claim.LineCount != counts[i] {
			t.Fatalf("claim %d: want %s/%d, got %+v", i, key, counts[i], claim)
		}
		version, err := recordStateContentVersion(key, linesByKey[key])
		if err != nil || version != claim.Version {
			t.Fatalf("version %s: %v %q vs %q", key, err, version, claim.Version)
		}
		lines := linesByKey[key]
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic bulk title "+key, "synthetic summary", lines[0].ID, lines[len(lines)-1].ID))
	}
	results := s.EligibleResults()
	if len(results) != len(keys) {
		t.Fatalf("results count: want %d, got %d", len(keys), len(results))
	}
	for i, r := range results {
		if r.RecordKey != keys[i] || r.Digest.Title != "synthetic bulk title "+keys[i] {
			t.Fatalf("result %d: %+v", i, r)
		}
	}
	raw = recordStateTestReadState(t, s)
	if len(raw) > cfg.MaxStateBytes {
		t.Fatalf("completed state file %d exceeds default bound %d", len(raw), cfg.MaxStateBytes)
	}
	// Dedup after completion and after restart keeps exactly 11 results.
	dup, err = s.FeedSnapshot(keys[1], linesByKey[keys[1]])
	if err != nil || dup.Changed || !dup.Duplicate || dup.LineCount != 660 {
		t.Fatalf("dedup 660 snapshot: %+v %v", dup, err)
	}
	s = recordStateTestStore(t, dir, clk)
	if got := s.EligibleResults(); len(got) != len(keys) {
		t.Fatalf("reloaded results count: %d", len(got))
	}
}

func TestRecordStateCapacityReclaimAndTombstones(t *testing.T) {
	t.Run("auto reclaim keeps unfinished and blocks replay", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		cfg := defaultRecordStateConfig()
		cfg.MaxRecords = 2
		cfg.MaxTombstones = 4
		s := recordStateTestStore(t, dir, clk, cfg)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		lineA := recordStateTestLine("a-1", "synthetic reclaim a", recordStateTestT0, recordStateTestT0+10)
		lineP := recordStateTestLine("p-1", "synthetic reclaim pending", recordStateTestT0, recordStateTestT0+10)
		lineN := recordStateTestLine("n-1", "synthetic reclaim new", recordStateTestT0, recordStateTestT0+10)
		vA := recordStateTestFeed(t, s, "rec-a", []digestLine{lineA})
		if res := recordStateTestFeed(t, s, "rec-pending", []digestLine{lineP}); !res.Changed {
			t.Fatalf("pending feed: %+v", res)
		}
		clk.Advance(15 * time.Minute)
		claim := recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-a" {
			t.Fatalf("want rec-a claimed first, got %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic reclaim a title", "synthetic summary", "a-1"))
		if got := s.EligibleResults(); len(got) != 1 || got[0].RecordKey != "rec-a" {
			t.Fatalf("results before reclaim: %+v", got)
		}
		// Records are full (completed rec-a + unfinished rec-pending). Feeding a
		// new record automatically reclaims only the completed one.
		resNew := recordStateTestFeed(t, s, "rec-new", []digestLine{lineN})
		if !resNew.Changed {
			t.Fatalf("new record after reclaim: %+v", resNew)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("reclaimed digest still eligible: %+v", got)
		}
		var ps recordStatePersistState
		if err := json.Unmarshal(recordStateTestReadState(t, s), &ps); err != nil {
			t.Fatal(err)
		}
		recKeys := make([]string, 0, len(ps.Records))
		for _, pr := range ps.Records {
			recKeys = append(recKeys, pr.Key)
		}
		if !slices.Equal(recKeys, []string{"rec-new", "rec-pending"}) || len(ps.Tombstones) != 1 || ps.Tombstones[0].Key != "rec-a" || ps.Tombstones[0].Version != vA.Version {
			t.Fatalf("reclaim state mismatch: records=%v tombstones=%+v", recKeys, ps.Tombstones)
		}
		// Replaying the identical old complete snapshot is deduped; changed
		// content for the reclaimed key is refused until Reopen.
		rep, err := s.FeedSnapshot("rec-a", []digestLine{lineA})
		if err != nil || rep.Changed || !rep.Duplicate || !rep.Reclaimed || rep.Version != vA.Version {
			t.Fatalf("replay reclaimed rec-a: %+v %v", rep, err)
		}
		changedA := recordStateTestLine("a-1", "synthetic reclaim a changed", recordStateTestT0, recordStateTestT0+10)
		if _, err := s.FeedSnapshot("rec-a", []digestLine{changedA}); !errors.Is(err, errRecordStateReclaimed) {
			t.Fatalf("changed reclaimed rec-a: want reclaimed, got %v", err)
		}
		s = recordStateTestStore(t, dir, clk, cfg)
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("reload after reclaim results: %+v", got)
		}
		// Complete rec-pending, then Reopen rec-a and feed changed content; the
		// completed rec-pending may be reclaimed, unfinished rec-new must stay.
		claim = recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-pending" {
			t.Fatalf("pending claim: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic reclaim pending title", "synthetic summary", "p-1"))
		if err := s.Reopen("rec-a"); err != nil {
			t.Fatalf("reopen rec-a: %v", err)
		}
		resA := recordStateTestFeed(t, s, "rec-a", []digestLine{changedA})
		if !resA.Changed || resA.Generation <= vA.Generation {
			t.Fatalf("reopened rec-a feed: %+v", resA)
		}
		if err := json.Unmarshal(recordStateTestReadState(t, s), &ps); err != nil {
			t.Fatal(err)
		}
		recKeys = recKeys[:0]
		for _, pr := range ps.Records {
			recKeys = append(recKeys, pr.Key)
		}
		if !slices.Equal(recKeys, []string{"rec-a", "rec-new"}) {
			t.Fatalf("unfinished record was evicted: %v", recKeys)
		}
		if len(ps.Tombstones) != 1 || ps.Tombstones[0].Key != "rec-pending" {
			t.Fatalf("expected rec-pending tombstone: %+v", ps.Tombstones)
		}
		clk.Advance(15 * time.Minute)
		for _, key := range []string{"rec-a", "rec-new"} {
			claim = recordStateTestClaim(t, s)
			if claim.RecordKey != key {
				t.Fatalf("post-reclaim claim %s: %+v", key, claim)
			}
			evidence := "a-1"
			if key == "rec-new" {
				evidence = "n-1"
			}
			recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic post reclaim "+key, "synthetic summary", evidence))
		}
		if got := s.EligibleResults(); len(got) != 2 {
			t.Fatalf("post reclaim results: %+v", got)
		}
	})

	t.Run("explicit reclaim skips unfinished and bounds tombstones", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		cfg := defaultRecordStateConfig()
		cfg.MaxTombstones = 2
		s := recordStateTestStore(t, dir, clk, cfg)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		lineOf := func(id string) digestLine {
			return recordStateTestLine(id, "synthetic explicit "+id, recordStateTestT0, recordStateTestT0+10)
		}
		for _, key := range []string{"r-a", "r-b", "r-c", "r-pending"} {
			recordStateTestFeed(t, s, key, []digestLine{lineOf(key + "-1")})
		}
		clk.Advance(15 * time.Minute)
		for _, key := range []string{"r-a", "r-b", "r-c"} {
			claim := recordStateTestClaim(t, s)
			if claim.RecordKey != key {
				t.Fatalf("explicit setup claim: want %s, got %+v", key, claim)
			}
			recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic explicit "+key, "synthetic summary", key+"-1"))
		}
		res, err := s.Reclaim([]string{"r-pending", "r-b", "r-a", "r-c", "r-missing", "r-b"})
		if err != nil {
			t.Fatalf("reclaim: %v", err)
		}
		if !slices.Equal(res.Reclaimed, []string{"r-a", "r-b", "r-c"}) || !slices.Equal(res.Skipped, []string{"r-missing", "r-pending"}) {
			t.Fatalf("explicit reclaim result: %+v", res)
		}
		if res.Tombstones != 2 {
			t.Fatalf("tombstone bound: %+v", res)
		}
		var ps recordStatePersistState
		if err := json.Unmarshal(recordStateTestReadState(t, s), &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Records) != 1 || ps.Records[0].Key != "r-pending" || len(ps.Tombstones) != 2 {
			t.Fatalf("state after explicit reclaim: records=%+v tombstones=%+v", ps.Records, ps.Tombstones)
		}
		if len(s.EligibleResults()) != 0 {
			t.Fatalf("reclaimed results still eligible")
		}
		s = recordStateTestStore(t, dir, clk, cfg)
		claim := recordStateTestClaim(t, s)
		if claim.RecordKey != "r-pending" {
			t.Fatalf("unfinished record lost: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic explicit pending", "synthetic summary", "r-pending-1"))
		rep, err := s.FeedSnapshot("r-b", []digestLine{lineOf("r-b-1")})
		if err != nil || !rep.Duplicate || !rep.Reclaimed {
			t.Fatalf("retained tombstone replay: %+v %v", rep, err)
		}
	})

	t.Run("byte capacity auto reclaim", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		cfg := defaultRecordStateConfig()
		cfg.MaxRecords = 10
		cfg.MaxLinesPerRecord = 10
		cfg.MaxStateBytes = 1800
		cfg.MaxDigestBytes = 1000
		s := recordStateTestStore(t, dir, clk, cfg)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		bigPrefix := strings.Repeat("b", 60)
		smallPrefix := strings.Repeat("s", 60)
		bigLines := make([]digestLine, 6)
		for i := range bigLines {
			bigLines[i] = recordStateTestLine(fmt.Sprintf("%s%d", bigPrefix, i), fmt.Sprintf("synthetic big %d", i), recordStateTestT0, recordStateTestT0+10)
		}
		bigRes := recordStateTestFeed(t, s, "rec-big", bigLines)
		clk.Advance(15 * time.Minute)
		claim := recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-big" {
			t.Fatalf("big claim: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic byte title", "synthetic summary", bigLines[0].ID))
		if raw := recordStateTestReadState(t, s); len(raw) > cfg.MaxStateBytes {
			t.Fatalf("big state exceeds bound: %d", len(raw))
		}
		smallLines := make([]digestLine, 4)
		for i := range smallLines {
			smallLines[i] = recordStateTestLine(fmt.Sprintf("%s%d", smallPrefix, i), fmt.Sprintf("synthetic small %d", i), recordStateTestT0, recordStateTestT0+10)
		}
		smallRes, err := s.Feed("rec-small", smallLines)
		if err != nil || !smallRes.Changed {
			t.Fatalf("small feed after byte reclaim: %+v %v", smallRes, err)
		}
		if raw := recordStateTestReadState(t, s); len(raw) > cfg.MaxStateBytes {
			t.Fatalf("reclaimed state exceeds bound: %d", len(raw))
		}
		var ps recordStatePersistState
		if err := json.Unmarshal(recordStateTestReadState(t, s), &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Records) != 1 || ps.Records[0].Key != "rec-small" || len(ps.Tombstones) != 1 || ps.Tombstones[0].Key != "rec-big" {
			t.Fatalf("byte reclaim state: records=%+v tombstones=%+v", ps.Records, ps.Tombstones)
		}
		if len(s.EligibleResults()) != 0 {
			t.Fatalf("byte-reclaimed result still eligible")
		}
		s = recordStateTestStore(t, dir, clk, cfg)
		rep, err := s.FeedSnapshot("rec-big", bigLines)
		if err != nil || !rep.Duplicate || !rep.Reclaimed || rep.Version != bigRes.Version {
			t.Fatalf("byte reclaim replay: %+v %v", rep, err)
		}
		clk.Advance(15 * time.Minute)
		claim = recordStateTestClaim(t, s)
		if claim.RecordKey != "rec-small" {
			t.Fatalf("small claim: %+v", claim)
		}
		recordStateTestComplete(t, s, claim, recordStateTestDigest("synthetic small title", "synthetic summary", smallLines[0].ID))
		if got := s.EligibleResults(); len(got) != 1 || got[0].RecordKey != "rec-small" {
			t.Fatalf("small results: %+v", got)
		}
	})
}

func TestRecordStateDigestModelAlignedLimits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "record-digest-v1")
	clk := &recordStateTestClock{ms: recordStateTestT0}
	s := recordStateTestStore(t, dir, clk)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	lineA := recordStateTestLine("clip-a", "synthetic aligned a", recordStateTestT0, recordStateTestT0+10)
	lineB := recordStateTestLine("clip-b", "synthetic aligned b", recordStateTestT0+20, recordStateTestT0+30)
	recordStateTestFeed(t, s, "rec-limits", []digestLine{lineA, lineB})
	clk.Advance(15 * time.Minute)
	claim := recordStateTestClaim(t, s)

	emptySummary := recordDigest{Title: "synthetic title", Summary: digestFact{Text: "synthetic summary"}}
	if err := s.Complete(claim, emptySummary); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("empty summary evidence: want invalid, got %v", err)
	}
	emptyTopic := recordDigest{
		Title:   "synthetic title",
		Summary: digestFact{Text: "synthetic summary", Evidence: []string{"clip-a"}},
		Topics:  []digestFact{{Text: "synthetic topic"}},
	}
	if err := s.Complete(claim, emptyTopic); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("empty topic evidence: want invalid, got %v", err)
	}
	titleLong := recordStateTestDigest(strings.Repeat("题", recordStateMaxTitleRunes+1), "synthetic summary", "clip-a")
	if err := s.Complete(claim, titleLong); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("title over 80 runes: want invalid, got %v", err)
	}
	factLong := recordStateTestDigest("synthetic title", strings.Repeat("事", recordStateMaxFactRunes+1), "clip-a")
	if err := s.Complete(claim, factLong); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("fact over 2000 runes: want invalid, got %v", err)
	}
	evLong := make([]string, recordStateMaxEvidence+1)
	for i := range evLong {
		evLong[i] = "clip-a"
	}
	evOver := recordDigest{
		Title:   "synthetic title",
		Summary: digestFact{Text: "synthetic summary", Evidence: evLong},
	}
	if err := s.Complete(claim, evOver); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("evidence over 256: want invalid, got %v", err)
	}
	factsOver := recordDigest{
		Title:   "synthetic title",
		Summary: digestFact{Text: "synthetic summary", Evidence: []string{"clip-a"}},
	}
	for i := 0; i < recordStateMaxFacts+1; i++ {
		factsOver.Topics = append(factsOver.Topics, digestFact{Text: "synthetic topic", Evidence: []string{"clip-b"}})
	}
	if err := s.Complete(claim, factsOver); !errors.Is(err, errRecordStateInvalid) {
		t.Fatalf("facts over 64: want invalid, got %v", err)
	}
	recordStateTestNoClaim(t, s) // invalid digests kept the claim in flight

	// Boundary values accepted: 80-rune title, 2000-rune fact, 64 facts,
	// 256 evidence entries, each citing existing line IDs.
	ev256 := make([]string, recordStateMaxEvidence)
	for i := range ev256 {
		ev256[i] = "clip-a"
	}
	facts64 := make([]digestFact, recordStateMaxFacts)
	for i := range facts64 {
		facts64[i] = digestFact{Text: "合成主题", Evidence: []string{"clip-b"}}
	}
	good := recordDigest{
		Title:   strings.Repeat("题", recordStateMaxTitleRunes),
		Summary: digestFact{Text: strings.Repeat("事", recordStateMaxFactRunes), Evidence: ev256},
		Topics:  facts64,
	}
	recordStateTestComplete(t, s, claim, good)
	results := s.EligibleResults()
	if len(results) != 1 || len([]rune(results[0].Digest.Title)) != 80 || len(results[0].Digest.Topics) != 64 || len(results[0].Digest.Summary.Evidence) != 256 {
		t.Fatalf("boundary digest not stored: %+v", results)
	}
	s = recordStateTestStore(t, dir, clk)
	if got := s.EligibleResults(); len(got) != 1 || len([]rune(got[0].Digest.Title)) != 80 {
		t.Fatalf("boundary digest reload: %+v", got)
	}
}

func TestRecordStateDeleteRecreateGenerationNeverReuses(t *testing.T) {
	lineA := recordStateTestLine("clip-1", "synthetic recreate A", recordStateTestT0, recordStateTestT0+10)
	lineB := recordStateTestLine("clip-1", "synthetic recreate B modified", recordStateTestT0, recordStateTestT0+10)

	t.Run("same content recreate rejects old complete without restart", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		first := recordStateTestFeed(t, s, "rec-recreate", []digestLine{lineA})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		if oldClaim.Generation != first.Generation || oldClaim.Version != first.Version {
			t.Fatalf("old claim: %+v first: %+v", oldClaim, first)
		}
		clk.Advance(time.Minute)
		del, err := s.FeedSnapshot("rec-recreate", nil)
		if err != nil || !del.Deleted {
			t.Fatalf("delete: %+v %v", del, err)
		}
		if err := s.Reopen("rec-recreate"); err != nil {
			t.Fatalf("reopen: %v", err)
		}
		again, err := s.FeedSnapshot("rec-recreate", []digestLine{lineA})
		if err != nil || !again.Changed || again.Version != first.Version || again.Generation <= oldClaim.Generation {
			t.Fatalf("same-content recreate: %+v %v old=%+v", again, err, oldClaim)
		}
		// The stale claim still occupies the single-flight slot.
		recordStateTestNoClaim(t, s)
		if err := s.Complete(oldClaim, recordStateTestDigest("synthetic revived title", "synthetic summary", "clip-1")); !errors.Is(err, errRecordStateStale) {
			t.Fatalf("old complete after same-content recreate: want stale, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("deleted task revived: %+v", got)
		}
		if strings.Contains(string(recordStateTestReadState(t, s)), "synthetic revived title") {
			t.Fatalf("stale digest was persisted")
		}
		// The recreated record still follows its own quiet timer and can be claimed.
		clk.Advance(14*time.Minute + 59*time.Second)
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Second)
		newClaim := recordStateTestClaim(t, s)
		if newClaim.RecordKey != "rec-recreate" || newClaim.Version != again.Version || newClaim.Generation != again.Generation || newClaim.Attempt != 1 || newClaim.Token == oldClaim.Token {
			t.Fatalf("new claim after recreate: %+v", newClaim)
		}
		recordStateTestComplete(t, s, newClaim, recordStateTestDigest("synthetic recreated title", "synthetic summary", "clip-1"))
		got := s.EligibleResults()
		if len(got) != 1 || got[0].Version != again.Version || got[0].Digest.Title != "synthetic recreated title" {
			t.Fatalf("recreated results: %+v", got)
		}
		s = recordStateTestStore(t, dir, clk)
		if got := s.EligibleResults(); len(got) != 1 || got[0].Digest.Title != "synthetic recreated title" {
			t.Fatalf("recreated reload results: %+v", got)
		}
	})

	t.Run("modified content recreate old fail does not pollute new record", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		recordStateTestFeed(t, s, "rec-recreate", []digestLine{lineA})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		clk.Advance(time.Minute)
		if _, err := s.FeedSnapshot("rec-recreate", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Reopen("rec-recreate"); err != nil {
			t.Fatal(err)
		}
		changedFeed, err := s.FeedSnapshot("rec-recreate", []digestLine{lineB})
		if err != nil || !changedFeed.Changed || changedFeed.Generation <= oldClaim.Generation || changedFeed.Version == oldClaim.Version {
			t.Fatalf("modified recreate: %+v %v old=%+v", changedFeed, err, oldClaim)
		}
		if err := s.Fail(oldClaim); err != nil {
			t.Fatalf("stale fail: %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("results after stale fail: %+v", got)
		}
		// Fail of the stale claim released only the slot; the replacement keeps
		// attempt 1 and schedules after its own 15-minute quiet period.
		clk.Advance(14*time.Minute + 59*time.Second)
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Second)
		newClaim := recordStateTestClaim(t, s)
		if newClaim.RecordKey != "rec-recreate" || newClaim.Version != changedFeed.Version || newClaim.Generation != changedFeed.Generation || newClaim.Attempt != 1 {
			t.Fatalf("claim after stale fail: %+v", newClaim)
		}
		recordStateTestComplete(t, s, newClaim, recordStateTestDigest("synthetic modified title", "synthetic summary", "clip-1"))
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != changedFeed.Version {
			t.Fatalf("modified results: %+v", got)
		}
		s = recordStateTestStore(t, dir, clk)
		if got := s.EligibleResults(); len(got) != 1 || got[0].Digest.Title != "synthetic modified title" {
			t.Fatalf("modified reload results: %+v", got)
		}
	})

	t.Run("same content recreate restart before settle stays loadable", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		first := recordStateTestFeed(t, s, "rec-recreate", []digestLine{lineA})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		clk.Advance(time.Minute)
		if _, err := s.FeedSnapshot("rec-recreate", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Reopen("rec-recreate"); err != nil {
			t.Fatal(err)
		}
		again, err := s.FeedSnapshot("rec-recreate", []digestLine{lineA})
		if err != nil || !again.Changed || again.Version != first.Version || again.Generation <= oldClaim.Generation {
			t.Fatalf("recreate before restart: %+v %v", again, err)
		}
		// Validation is not relaxed: a persisted generation_seq lower than the
		// recreated record's generation must still be rejected as corrupt.
		raw := recordStateTestReadState(t, s)
		var ps recordStatePersistState
		if err := json.Unmarshal(raw, &ps); err != nil {
			t.Fatal(err)
		}
		if ps.GenerationSeq < again.Generation {
			t.Fatalf("generation sequence not persisted above recreated generation: %+v", ps)
		}
		ps.GenerationSeq = oldClaim.Generation
		tampered, err := json.Marshal(ps)
		if err != nil {
			t.Fatal(err)
		}
		badDir := filepath.Join(t.TempDir(), "bad-gen-seq")
		if err := os.Mkdir(badDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badDir, recordStateFileName), tampered, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := newRecordStateStore(badDir, clk.Now); !errors.Is(err, errRecordStateCorrupt) {
			t.Fatalf("lowered generation sequence: want corrupt, got %v", err)
		}
		// Restart while the old generation-1 claim is still persisted as in-flight.
		s = recordStateTestStore(t, dir, clk)
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("results right after restart: %+v", got)
		}
		if err := s.Complete(oldClaim, recordStateTestDigest("synthetic stale after restart", "synthetic summary", "clip-1")); !errors.Is(err, errRecordStateClaim) {
			t.Fatalf("old complete after restart: want claim error, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("old complete polluted restarted record: %+v", got)
		}
		clk.Advance(14*time.Minute + 59*time.Second)
		recordStateTestNoClaim(t, s)
		clk.Advance(time.Second)
		newClaim := recordStateTestClaim(t, s)
		if newClaim.RecordKey != "rec-recreate" || newClaim.Version != again.Version || newClaim.Generation != again.Generation || newClaim.Attempt != 1 {
			t.Fatalf("claim after restarted recreate: %+v", newClaim)
		}
		recordStateTestComplete(t, s, newClaim, recordStateTestDigest("synthetic restarted recreate title", "synthetic summary", "clip-1"))
		s = recordStateTestStore(t, dir, clk)
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != again.Version || got[0].Digest.Title != "synthetic restarted recreate title" {
			t.Fatalf("restarted recreate results: %+v", got)
		}
	})

	t.Run("modified content recreate restart rejects old complete and fail", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		s := recordStateTestStore(t, dir, clk)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		recordStateTestFeed(t, s, "rec-recreate", []digestLine{lineA})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		clk.Advance(time.Minute)
		if _, err := s.FeedSnapshot("rec-recreate", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Reopen("rec-recreate"); err != nil {
			t.Fatal(err)
		}
		changedFeed, err := s.FeedSnapshot("rec-recreate", []digestLine{lineB})
		if err != nil || !changedFeed.Changed || changedFeed.Generation <= oldClaim.Generation || changedFeed.Version == oldClaim.Version {
			t.Fatalf("modified recreate before restart: %+v %v", changedFeed, err)
		}
		s = recordStateTestStore(t, dir, clk)
		if err := s.Complete(oldClaim, recordStateTestDigest("synthetic stale modified restart", "synthetic summary", "clip-1")); !errors.Is(err, errRecordStateClaim) {
			t.Fatalf("old complete after modified restart: want claim error, got %v", err)
		}
		if err := s.Fail(oldClaim); !errors.Is(err, errRecordStateClaim) {
			t.Fatalf("old fail after modified restart: want claim error, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("results polluted after modified restart: %+v", got)
		}
		clk.Advance(15 * time.Minute)
		newClaim := recordStateTestClaim(t, s)
		if newClaim.RecordKey != "rec-recreate" || newClaim.Version != changedFeed.Version || newClaim.Generation != changedFeed.Generation || newClaim.Attempt != 1 {
			t.Fatalf("claim after modified restart: %+v", newClaim)
		}
		recordStateTestComplete(t, s, newClaim, recordStateTestDigest("synthetic modified restart title", "synthetic summary", "clip-1"))
		s = recordStateTestStore(t, dir, clk)
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != changedFeed.Version {
			t.Fatalf("modified restart results: %+v", got)
		}
	})

	t.Run("tombstone eviction then same key recreate keeps generation monotonic", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "record-digest-v1")
		clk := &recordStateTestClock{ms: recordStateTestT0}
		cfg := defaultRecordStateConfig()
		cfg.MaxTombstones = 1
		s := recordStateTestStore(t, dir, clk, cfg)
		if err := s.Activate(); err != nil {
			t.Fatal(err)
		}
		first := recordStateTestFeed(t, s, "rec-evict", []digestLine{lineA})
		clk.Advance(15 * time.Minute)
		oldClaim := recordStateTestClaim(t, s)
		if oldClaim.Generation != first.Generation {
			t.Fatalf("evict old claim: %+v first: %+v", oldClaim, first)
		}
		clk.Advance(time.Minute)
		if _, err := s.FeedSnapshot("rec-evict", nil); err != nil {
			t.Fatal(err)
		}
		otherLine := recordStateTestLine("other-1", "synthetic other tombstone", recordStateTestT0+100, recordStateTestT0+110)
		recordStateTestFeed(t, s, "rec-other", []digestLine{otherLine})
		clk.Advance(time.Second)
		if _, err := s.FeedSnapshot("rec-other", nil); err != nil {
			t.Fatal(err)
		}
		var ps recordStatePersistState
		if err := json.Unmarshal(recordStateTestReadState(t, s), &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Tombstones) != 1 || ps.Tombstones[0].Key != "rec-other" {
			t.Fatalf("tombstone eviction setup: %+v", ps.Tombstones)
		}
		// No Reopen: the tombstone for rec-evict was evicted, so the same key can
		// be recreated directly and must still get a generation above the old claim.
		again, err := s.FeedSnapshot("rec-evict", []digestLine{lineA})
		if err != nil || !again.Changed || again.Version != first.Version || again.Generation <= oldClaim.Generation {
			t.Fatalf("evicted-tombstone recreate: %+v %v old=%+v", again, err, oldClaim)
		}
		recordStateTestNoClaim(t, s)
		if err := s.Complete(oldClaim, recordStateTestDigest("synthetic evicted revived", "synthetic summary", "clip-1")); !errors.Is(err, errRecordStateStale) {
			t.Fatalf("old complete after eviction recreate: want stale, got %v", err)
		}
		if got := s.EligibleResults(); len(got) != 0 {
			t.Fatalf("old complete revived evicted key: %+v", got)
		}
		clk.Advance(15 * time.Minute)
		newClaim := recordStateTestClaim(t, s)
		if newClaim.RecordKey != "rec-evict" || newClaim.Version != again.Version || newClaim.Generation != again.Generation || newClaim.Attempt != 1 {
			t.Fatalf("claim after eviction recreate: %+v", newClaim)
		}
		recordStateTestComplete(t, s, newClaim, recordStateTestDigest("synthetic eviction title", "synthetic summary", "clip-1"))
		s = recordStateTestStore(t, dir, clk, cfg)
		if got := s.EligibleResults(); len(got) != 1 || got[0].Version != again.Version || got[0].Digest.Title != "synthetic eviction title" {
			t.Fatalf("eviction results after reload: %+v", got)
		}
	})
}
