//go:build windows && (!node_shard || node_codex)

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexAssistantWindowsExtendedLengthRolloutPath(t *testing.T) {
	n := codexTestNode(t)
	n.codices = newCodexRegistry()
	home := sessionScopePath(t.TempDir())
	n.configureCodex(proto.CodexConfig{Homes: []string{home}, LegacyHome: home})

	asstDir := identity.AssistantDir(n.home)
	if err := os.MkdirAll(asstDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const threadID = "01961234-5678-7000-8000-000000000010"
	rollout := filepath.Join(home, "sessions", "2026", "12", "14", "rollout-2026-12-14T10-00-00-"+threadID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	verbatimRollout := `\\?\` + rollout
	verbatimCwd := `\\?\` + asstDir
	metaLine := fmt.Sprintf(`{"timestamp":"2026-12-14T10:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"persona","source":"vscode"}}`+"\n", threadID, verbatimCwd)
	if err := os.WriteFile(rollout, []byte(metaLine), 0o600); err != nil {
		t.Fatal(err)
	}

	if !codexAssistantRolloutIn(home, verbatimRollout) {
		t.Fatalf("codexAssistantRolloutIn(%q, %q) = false, want true", home, verbatimRollout)
	}
	if !pathWithin(verbatimRollout, home) || !pathWithin(strings.ToLower(verbatimRollout), home) {
		t.Fatalf("pathWithin(%q, %q) = false, want true", verbatimRollout, home)
	}
	if got := realPath(verbatimRollout); got != rollout {
		t.Fatalf("realPath(%q) = %q, want %q", verbatimRollout, got, rollout)
	}

	// Registering the assistant thread directly from an app-server \\?\ path succeeds and strips the prefix.
	sid := n.registerCodexAssistant(home, threadID, verbatimRollout)
	if sid != threadID {
		t.Fatalf("registerCodexAssistant returned %q, want %q", sid, threadID)
	}
	if src, ok := n.codexSource(sid); !ok || src.path != rollout {
		t.Fatalf("registered source = %+v (ok=%v), want path %q", src, ok, rollout)
	}

	// Simulate state_5.sqlite reporting \\?\... on a subsequent registerCodexAppThreads pass.
	codexAppDBs.Lock()
	prev := codexAppDBs.byHome[home]
	codexAppDBs.byHome[home] = &codexAppDB{
		at:       time.Now(),
		realHome: home,
		gen:      1,
		byID: map[string]codexAppThread{
			threadID: {ID: threadID, RolloutPath: verbatimRollout, Cwd: verbatimCwd, Originator: "persona", Source: "vscode"},
		},
	}
	codexAppDBs.Unlock()
	t.Cleanup(func() {
		codexAppDBs.Lock()
		if prev == nil {
			delete(codexAppDBs.byHome, home)
		} else {
			codexAppDBs.byHome[home] = prev
		}
		codexAppDBs.Unlock()
	})

	n.registerCodexAppThreads(home, nil)
	if src, ok := n.codexSource(sid); !ok || src.path != rollout {
		t.Fatalf("after registerCodexAppThreads, source = %+v (ok=%v), want path %q", src, ok, rollout)
	}

	// Even if a registry entry was already poisoned with \\?\, registerCanonicalCodex, codexAssistantResumeSource,
	// and listedCodexSource all resolve and heal it to the canonical path.
	n.codices.mu.Lock()
	n.codices.threads[sid] = codexSource{home: home, thread: threadID, path: verbatimRollout}
	n.codices.mu.Unlock()

	if gotID := n.registerCanonicalCodex(home, threadID, rollout); gotID != sid {
		t.Fatalf("registerCanonicalCodex id = %q, want %q", gotID, sid)
	}
	if src, _ := n.codexSource(sid); src.path != rollout {
		t.Fatalf("registerCanonicalCodex failed to heal verbatim path: got %q, want %q", src.path, rollout)
	}

	n.codices.mu.Lock()
	n.codices.threads[sid] = codexSource{home: home, thread: threadID, path: verbatimRollout}
	n.codices.mu.Unlock()

	resumed, ok := n.codexAssistantResumeSource(sid, nil)
	if !ok || resumed.path != rollout {
		t.Fatalf("codexAssistantResumeSource = (%+v, %v), want path %q", resumed, ok, rollout)
	}

	n.codices.mu.Lock()
	n.codices.threads[sid] = codexSource{home: home, thread: threadID, path: verbatimRollout}
	n.codices.mu.Unlock()

	listed, visible := n.listedCodexSource(sid, codexSource{home: home, thread: threadID, path: verbatimRollout}, newCodexListPass())
	if !visible || listed.path != rollout {
		t.Fatalf("listedCodexSource = (%+v, %v), want visible path %q", listed, visible, rollout)
	}

	if cwd := n.verifiedCodexAssistantDir(sid, resumed, nil, nil); cwd != filepath.Clean(asstDir) {
		t.Fatalf("verifiedCodexAssistantDir = %q, want %q", cwd, filepath.Clean(asstDir))
	}
}
