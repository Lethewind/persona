//go:build !node_shard || node_claude

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkReadClaudeDesktopIndex(b *testing.B) {
	home := b.TempDir()
	dataDir := filepath.Join(home, "Claude")
	oldDirs := claudeDesktopDirs
	claudeDesktopDirs = func(string) []string { return []string{dataDir} }
	b.Cleanup(func() { claudeDesktopDirs = oldDirs })

	leaf := filepath.Join(dataDir, "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		b.Fatal(err)
	}
	write := func(name string, data []byte) {
		b.Helper()
		if err := os.WriteFile(filepath.Join(leaf, name), data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	for i := range 200 {
		id := fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", i)
		write("local_"+id+".json", []byte(fmt.Sprintf(`{"cliSessionId":%q}`, id)))
	}
	for i := range 170 {
		write(fmt.Sprintf("deleted_bbbbbbbb-0000-4000-8000-%012d", i), nil)
	}
	for i := range 30 {
		write(fmt.Sprintf("other-%02d", i), nil)
	}

	// Measure repeat index reads as in the list poll, after the existing entry cache is warm.
	if index := readClaudeDesktopIndex(home); index.Entries != 200 || len(index.Deleted) != 170 {
		b.Fatalf("index has %d entries and %d deleted IDs, want 200 and 170", index.Entries, len(index.Deleted))
	}
	b.ReportAllocs()
	for b.Loop() {
		readClaudeDesktopIndex(home)
	}
}
