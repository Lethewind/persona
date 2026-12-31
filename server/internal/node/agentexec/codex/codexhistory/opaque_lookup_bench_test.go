package codexhistory

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// Migrated from node/codex_lookup_bench_test.go (Refs #41307, W13-5F).
// BenchmarkOldCodexTranscriptHit measures repeated successful opaque-id lookups over the same old rollouts. The cached
// matches still need their per-call path checks, but must not walk every file again.
func BenchmarkOldCodexTranscriptHit(b *testing.B) {
	home := b.TempDir()
	codex := codexhome.CanonicalHome(filepath.Join(home, ".codex"), home, nil)
	legacy := codexhome.CanonicalHome(filepath.Join(home, "legacy-codex"), home, nil)
	now := time.Now()
	for i := range 5000 {
		day := now.AddDate(0, 0, -(20 + i%300))
		raw := fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
		if i == 0 {
			raw = opaqueRemoteRaw
		}
		writeBenchRollout(b, filepath.Dir(codex), raw, "/w", day, day)
	}
	lookup := NewOpaqueLookup()
	homes := []string{codex}
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
	id := codexhome.SourceID(codex, opaqueRemoteRaw, legacy)
	if got := lookup.Resolve(id, legacy, homes, scan, true); got == "" {
		b.Fatal("the benchmark transcript is missing")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := lookup.Resolve(id, legacy, homes, scan, true); got == "" {
			b.Fatal("the benchmark transcript is missing")
		}
	}
}

// Migrated from node/codex_lookup_bench_test.go (Refs #41307, W13-5F).
// BenchmarkOldCodexTranscriptMissing measures repeated unresolved opaque-id lookups over the same 5,000 old rollouts as
// BenchmarkRolloutsOlder. Before negative-result caching, every call walked every file again.
func BenchmarkOldCodexTranscriptMissing(b *testing.B) {
	home := b.TempDir()
	codex := codexhome.CanonicalHome(filepath.Join(home, ".codex"), home, nil)
	legacy := codexhome.CanonicalHome(filepath.Join(home, "legacy-codex"), home, nil)
	now := time.Now()
	for i := range 5000 {
		day := now.AddDate(0, 0, -(20 + i%300))
		writeBenchRollout(b, filepath.Dir(codex), fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i), "/w", day, day)
	}
	lookup := NewOpaqueLookup()
	homes := []string{codex}
	scan := func(h string) ([]string, bool) { return lookup.ScanPatterns(h), false }
	missing := codexhome.SourceID(codex, "aaaaaaaa-0000-4000-8000-000000000000", legacy)
	if got := lookup.Resolve(missing, legacy, homes, scan, true); got != "" {
		b.Fatalf("unexpected transcript %q", got)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := lookup.Resolve(missing, legacy, homes, scan, true); got != "" {
			b.Fatalf("unexpected transcript %q", got)
		}
	}
}
