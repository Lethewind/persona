//go:build !node_shard || node_claude

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// benchFanoutNode builds C distinct temporary config roots, each live for one
// pid, matching a large review fleet's discovery shape.
func benchFanoutNode(b *testing.B, rootsN, pidsN int) *Node {
	b.Helper()
	home := b.TempDir()
	n := &Node{home: home, dir: b.TempDir(), paths: map[string]string{}, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return map[int]procEnv{} }
	roots := make([]string, 0, rootsN)
	byPID := make(map[int]string, pidsN)
	for i := 0; i < rootsN; i++ {
		r := filepath.Join(home, fmt.Sprintf("cfg-%03d", i))
		if err := os.MkdirAll(r, 0o700); err != nil {
			b.Fatal(err)
		}
		roots = append(roots, r)
		byPID[1000+i] = r
	}
	// Additional live pids reuse roots, as several claude processes can share a config.
	for i := rootsN; i < pidsN; i++ {
		byPID[2000+i] = roots[i%rootsN]
	}
	n.cdirs.mu.Lock()
	n.cdirs.found = roots
	n.cdirs.byPID = byPID
	n.cdirs.scanned = time.Now()
	n.cdirs.scanComplete = true
	n.cdirs.mu.Unlock()
	return n
}

func BenchmarkClaudeSessionSearchDirsFanout160x175(b *testing.B) {
	n := benchFanoutNode(b, 160, 175)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = n.claudeSessionSearchDirs()
	}
}

func BenchmarkDiscoverClaudeDirsFanout160x175(b *testing.B) {
	n := benchFanoutNode(b, 160, 175)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = n.existingClaudeDirs()
	}
}
