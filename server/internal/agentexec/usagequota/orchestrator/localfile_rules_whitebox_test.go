//go:build darwin || linux

// Local registered-source file rules migrated verbatim from
// internal/node/usagewindows_local_file_test.go (#33387, W10-1b1): the snapshot parse/normalize
// cases and the POSIX scan permission/path/count bounds. The Node refresh/persistence contract
// tests stay in the root.

package orchestrator_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaMakeLocalUsageSourceDir(t *testing.T, stateDir string) string {
	t.Helper()
	dir := filepath.Join(stateDir, "usage", "sources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func quotaWriteLocalUsageFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func quotaLocalUsageFixture(at time.Time, data string) string {
	return fmt.Sprintf(`{"provider":"my-provider","name":"Custom plan","plan":"Standard","sampled_at":%q,%s}`, at.Format(time.RFC3339Nano), data)
}

func TestParseLocalUsageFileNormalizesWindows(t *testing.T) {
	now := time.Date(2026, 2, 14, 10, 20, 0, 0, time.UTC)
	sample := now.Add(-time.Hour).In(time.FixedZone("fixture", 5*60*60+30*60))
	reset := now.Add(time.Hour).In(sample.Location())
	a, ok := orchestrator.ParseLocalUsageFile([]byte(quotaLocalUsageFixture(sample, fmt.Sprintf(
		`"windows":[{"window_minutes":21600,"used_percent":12.5,"resets_at":%q},
		{"window_minutes":300,"used_percent":100,"model":"Example model"},
		{"window_minutes":60,"used_percent":5,"resets_at":%q}]`,
		reset.Format(time.RFC3339), now.Format(time.RFC3339)))), now)
	if !ok || a.Balance != nil || !a.SampledAt.Equal(sample) || a.SampledAt.Location() != time.UTC || len(a.Windows) != 2 {
		t.Fatalf("sample was rejected or failed normalization: %+v", a)
	}
	first, second := a.Windows[0], a.Windows[1]
	if first.Label != "5h" || first.Model != "Example model" || first.UsedPercent != 100 || first.ResetsAt != nil ||
		second.Label != "15d" || second.UsedPercent != 12.5 || second.ResetsAt == nil ||
		second.ResetsAt.Location() != time.UTC || !second.ResetsAt.Equal(reset) {
		t.Fatalf("windows were not sorted and normalized: %+v", a.Windows)
	}
}

func TestParseLocalUsageFileAcceptsBalancesAndClears(t *testing.T) {
	now := time.Now().UTC()
	for _, amount := range []string{"0", "-1.2300", "90909090.0001"} {
		t.Run(amount, func(t *testing.T) {
			a, ok := orchestrator.ParseLocalUsageFile([]byte(quotaLocalUsageFixture(now, fmt.Sprintf(
				`"balance":{"amount":%q,"currency":"EUR"}`, amount))), now)
			if !ok || a.Balance == nil || a.Balance.Amount != amount || a.Balance.Currency != "EUR" || len(a.Windows) != 0 {
				t.Fatalf("balance was not preserved: %+v", a)
			}
		})
	}
	if a, ok := orchestrator.ParseLocalUsageFile([]byte(quotaLocalUsageFixture(now, `"windows":[]`)), now); !ok || a.Balance != nil || len(a.Windows) != 0 {
		t.Fatalf("clear was not accepted: %+v, %v", a, ok)
	}
}

func TestParseLocalUsageFileRejectsMalformedSnapshots(t *testing.T) {
	now := time.Now().UTC()
	valid := quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":10}]`)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"invalid syntax", `{"provider":`},
		{"extra object", valid + ` {}`},
		{"unknown field", quotaLocalUsageFixture(now, `"windows":[],"origin":"ignored"`)},
		{"invalid provider", strings.Replace(valid, "my-provider", "../provider", 1)},
		{"missing name", strings.Replace(valid, `"name":"Custom plan",`, "", 1)},
		{"blank name", strings.Replace(valid, "Custom plan", " ", 1)},
		{"missing timestamp", strings.Replace(valid, fmt.Sprintf(`"sampled_at":%q,`, now.Format(time.RFC3339Nano)), "", 1)},
		{"future timestamp", quotaLocalUsageFixture(now.Add(6*time.Minute), `"windows":[]`)},
		{"expired timestamp", quotaLocalUsageFixture(now.Add(-orchestrator.MaxAge-time.Minute), `"windows":[]`)},
		{"missing data", strings.Replace(valid, `,"windows":[{"window_minutes":300,"used_percent":10}]`, "", 1)},
		{"null windows", quotaLocalUsageFixture(now, `"windows":null`)},
		{"nonpositive minutes", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":0,"used_percent":10}]`)},
		{"oversized window", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":5256001,"used_percent":10}]`)},
		{"missing percent", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300}]`)},
		{"null percent", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":null}]`)},
		{"negative percent", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":-0.01}]`)},
		{"percent out of range", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":100.01}]`)},
		{"percent overflow", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":1e308}]`)},
		{"bad reset", quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":10,"resets_at":"next week"}]`)},
		{"too many windows", quotaLocalUsageFixture(now, `"windows":[`+
			strings.Repeat(`{"window_minutes":300,"used_percent":1},`, 32)+`{"window_minutes":300,"used_percent":1}]`)},
		{"amount as number", quotaLocalUsageFixture(now, `"balance":{"amount":12.30,"currency":"USD"}`)},
		{"amount in exponent form", quotaLocalUsageFixture(now, `"balance":{"amount":"1e2","currency":"USD"}`)},
		{"invalid currency", quotaLocalUsageFixture(now, `"balance":{"amount":"12.30","currency":"usd"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := orchestrator.ParseLocalUsageFile([]byte(tc.body), now); ok {
				t.Errorf("accepted malformed snapshot: %+v", got)
			}
		})
	}
}

func TestReadLocalUsageFilesChecksPathsAndFileBounds(t *testing.T) {
	stateDir := t.TempDir()
	dir := quotaMakeLocalUsageSourceDir(t, stateDir)
	now := time.Now().UTC()
	body := quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":15}]`)
	otherDir := t.TempDir()
	other := filepath.Join(otherDir, "outside.json")
	quotaWriteLocalUsageFixture(t, other, body, 0o600)
	if err := os.Symlink(other, filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, filepath.Join(dir, "hard-link.json")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "a-fifo.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "oversize.json"),
		body+strings.Repeat(" ", orchestrator.LocalFileMaxBytes), 0o600)
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "readable.json"), body, 0o644)
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "UPPERCASE.json"), body, 0o600)
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, ".hidden.json"), body, 0o600)
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "partial.tmp"), body, 0o600)
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "custom-plan.json"), body, 0o600)

	got := orchestrator.ReadLocalUsageFiles(t.Context(), stateDir, now)
	if len(got) != 1 {
		t.Fatalf("want only the private regular source: %+v", got)
	}
	for key, account := range got {
		if key != account.SourceKey || !strings.HasPrefix(key, "local-file:") || account.ReadingSource != proto.UsageReadingLocalFile ||
			account.Provider != "my-provider" || len(account.Windows) != 1 || account.Windows[0].UsedPercent != 15 {
			t.Fatalf("wrong source metadata: %q, %+v", key, account)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := orchestrator.ReadLocalUsageFiles(ctx, stateDir, now); len(got) != 0 {
		t.Fatalf("a canceled scan returned sources: %+v", got)
	}
}

func TestReadLocalUsageFilesRequiresPrivateDirectories(t *testing.T) {
	stateDir := t.TempDir()
	dir := quotaMakeLocalUsageSourceDir(t, stateDir)
	usageDir := filepath.Dir(dir)
	now := time.Now().UTC()
	quotaWriteLocalUsageFixture(t, filepath.Join(dir, "custom-plan.json"),
		quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":5}]`), 0o600)

	for _, parent := range []string{usageDir, dir} {
		if err := os.Chmod(parent, 0o750); err != nil {
			t.Fatal(err)
		}
		if got := orchestrator.ReadLocalUsageFiles(t.Context(), stateDir, now); len(got) != 0 {
			t.Errorf("read source through directory with non-private mode: %+v", got)
		}
		if err := os.Chmod(parent, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	moved := filepath.Join(stateDir, "moved-sources")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if got := orchestrator.ReadLocalUsageFiles(t.Context(), stateDir, now); len(got) != 0 {
		t.Fatalf("read through a linked sources directory: %+v", got)
	}
}

func TestReadLocalUsageFilesLimitsSourceCount(t *testing.T) {
	stateDir := t.TempDir()
	dir := quotaMakeLocalUsageSourceDir(t, stateDir)
	now := time.Now().UTC()
	body := quotaLocalUsageFixture(now, `"windows":[{"window_minutes":300,"used_percent":5}]`)
	for i := range orchestrator.LocalFileMaxSources + 1 {
		quotaWriteLocalUsageFixture(t, filepath.Join(dir, fmt.Sprintf("plan-%02d.json", i)), body, 0o600)
	}
	if got := orchestrator.ReadLocalUsageFiles(t.Context(), stateDir, now); len(got) != orchestrator.LocalFileMaxSources {
		t.Fatalf("read %d files, want at most %d valid sources", len(got), orchestrator.LocalFileMaxSources)
	}
}
