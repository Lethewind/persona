//go:build !node_shard || node_codex

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestOfflineCodexAssistantNegativeCache(t *testing.T) {
	for _, initial := range []string{"missing", "incomplete", "ordinary"} {
		t.Run(initial, func(t *testing.T) {
			n := remoteAssistantTestNode(t)
			id := "6ba86554-c244-4d44-903c-536053727a6d"
			n.state.put(id, sessionState{Launcher: "codex"})
			home := canonicalCodexHome(n.codexHome(), n.home)
			date := time.Now().Format("2006/01/02")
			dir := filepath.Join(home, "sessions", filepath.FromSlash(date))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "rollout-2026-12-03T00-00-00-"+id+".jsonl")
			write := func(cwd string) {
				t.Helper()
				header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{
					"id": id, "cwd": cwd, "originator": codexAssistantClient,
				}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(header, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch initial {
			case "incomplete":
				if err := os.WriteFile(path, []byte(`{"type":"session_meta"`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "ordinary":
				write(n.home)
			}
			if got := n.codexAssistantsAtRestIn(nil, newCodexListPass()); len(got) != 0 {
				t.Fatalf("unexpected offline rows: %+v", got)
			}
			cache := rolloutCacheFor(home)
			cache.lock("test-expire-offline-cache")
			pass := newCodexListPass()
			rows := n.codexAssistantsAtRestIn(nil, pass)
			cache.unlock()
			if pass.homeUnavailable(home) || len(rows) != 0 {
				t.Fatalf("second poll reached the filesystem cache or returned rows: %+v", rows)
			}
			n.codices.mu.Lock()
			miss, ok := n.codices.assistantMisses.peek(id)
			miss.until = time.Now().Add(-time.Second)
			n.codices.assistantMisses.put(id, miss)
			n.codices.mu.Unlock()
			if !ok {
				t.Fatal("first failed lookup was not cached")
			}
			cwd := identity.AssistantDir(n.home)
			write(cwd)
			got := n.resolvedCodexAssistantDir(id, sessionState{}, nil)
			if got != cwd {
				t.Fatalf("directory after the rollout became valid: %q, want %q", got, cwd)
			}
		})
	}
}

func TestOfflineCodexAssistantBackfillKeepsConcurrentState(t *testing.T) {
	n := remoteAssistantTestNode(t)
	id := "75b82392-d04a-4fc6-84d0-8359a1338ba5"
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, id, cwd, nil)
	n.state.put(id, sessionState{Launcher: "codex", Tasks: []string{"previous task"}})
	changedCwd := filepath.Join(n.home, "new-workspace")
	n.takeovers.lockHeld = func(codexSource) bool {
		if !n.state.mu.TryLock() {
			t.Fatal("rollout validation held the state lock")
		}
		n.state.mu.Unlock()
		n.state.update(id, func(st *sessionState) bool {
			st.Cwd = changedCwd
			st.Tasks = []string{"current task"}
			st.AppMode = "plan"
			st.SegmentOperation = "retained-operation"
			return true
		})
		return false
	}
	if got := n.resolvedCodexAssistantDir(id, sessionState{}, nil); got != "" {
		t.Fatalf("restored the previous directory despite a concurrent update: %q", got)
	}
	got, ok := n.state.get(id)
	if !ok || got.Cwd != changedCwd || !slices.Equal(got.Tasks, []string{"current task"}) ||
		got.AppMode != "plan" || got.SegmentOperation != "retained-operation" {
		t.Fatalf("backfill overwrote state: %+v", got)
	}
}
