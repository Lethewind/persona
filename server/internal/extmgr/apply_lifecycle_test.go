package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

func TestUIInvalidateOnlyCurrentRuntimeAfterConcurrentReload(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, uiPackage(t))
	ps := h.extensions
	const id = "example-ui"
	p := ps.reg.SnapshotExact(id)
	old := ps.runtimeAt(id)
	if old == nil || old.proc == nil {
		t.Fatal("no initial runtime")
	}
	stale := old.proc.Spec().OnEvent
	var reloads sync.WaitGroup
	for range 2 {
		reloads.Go(func() { ps.apply(t.Context(), id) })
	}
	reloads.Wait()
	next := ps.runtimeAt(id)
	if next == nil || next.proc == nil || next == old {
		t.Fatal("no replacement runtime after reload")
	}
	next.proc.Spec().OnEvent("ui.invalidate", json.RawMessage(`{"contribution":"nav"}`))
	stale("ui.invalidate", json.RawMessage(`{"contribution":"list"}`))
	ps.tellInvalid(old, p)
	ps.tellInvalid(next, p)

	th := hubOf(h)
	th.mu.Lock()
	defer th.mu.Unlock()
	var invalidated []any
	for _, event := range th.broadcasts {
		if event["type"] == "extension_ui" && event["extension"] == id && event["invalidate"] == true {
			invalidated = append(invalidated, event["id"])
		}
	}
	if len(invalidated) != 1 || invalidated[0] != "nav" {
		t.Fatalf("invalidated contributions after reload: %v", invalidated)
	}
}

func TestUIInvalidateDisabledAndUnknownContributions(t *testing.T) {
	h, _ := extensionTestHub(t)
	installForTest(t, h, uiPackage(t))
	ps := h.extensions
	const id = "example-ui"
	if err := ps.reg.SetContribution(t.Context(), id, "ui", "list", false, "test"); err != nil {
		t.Fatal(err)
	}
	hp := ps.get(id)
	if hp == nil || hp.proc == nil {
		t.Fatal("no runtime after switching off a contribution")
	}
	callback := hp.proc.Spec().OnEvent
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			callback("ui.invalidate", json.RawMessage(`{"contribution":"list"}`))
			callback("ui.invalidate", json.RawMessage(`{"contribution":"unknown"}`))
		})
	}
	wg.Wait()

	logs, _ := ps.stats.of(id).Lines(-1, "ui.invalidate", 100)
	if len(logs) != 1 || !strings.Contains(logs[0].Text, `"unknown"`) {
		t.Fatalf("want one diagnostic for the undeclared contribution, got %v", logs)
	}
}

func TestNodePackageRejectsReplacedSourceAtSameVersion(t *testing.T) {
	h, _ := extensionTestHub(t)
	ps := h.extensions
	dir := helperPackage(t)
	old, err := ps.reg.AddDev(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := ps.nodePackage(old, "darwin-arm64")
	if err != nil {
		t.Fatal(err)
	}
	opened, err := ps.openNodePackage(old, "darwin-arm64", before)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if err := os.WriteFile(filepath.Join(dir, "node", "helper-mac"), []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	next, err := ps.reg.AddDev(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ps.nodePackage(old, "darwin-arm64"); !errors.Is(err, errNodeVersionGone) {
		t.Errorf("retired source package error = %v", err)
	}
	after, err := ps.nodePackage(next, "darwin-arm64")
	if err != nil {
		t.Fatal(err)
	}
	if after.digest == before.digest {
		t.Fatal("same-version reload reused the old package bytes")
	}
	if f, err := ps.openNodePackage(old, "darwin-arm64", before); !errors.Is(err, errNodeVersionGone) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("opening a retired archive: %v", err)
	}
	digest := sha256.New()
	n, err := io.Copy(digest, opened)
	if err != nil || n != before.size || fmt.Sprintf("%x", digest.Sum(nil)) != before.digest {
		t.Fatalf("a transfer that already opened the old archive saw different bytes: size=%d err=%v", n, err)
	}
}

func TestUpgradeRollbackOnlyRestoresAfterCommit(t *testing.T) {
	for _, name := range []string{"committed", "failed", "superseded before callback"} {
		t.Run(name, func(t *testing.T) {
			h, store := extensionTestHub(t)
			ps, ctx := h.extensions, t.Context()
			const id = "example-ui"
			dir := uiPackage(t)
			installForTest(t, h, dir)
			writeUIData(t, h, "memory.json", "before")
			archive, _, err := ps.reg.BackupData(id, "1.0.0")
			if err != nil {
				t.Fatal(err)
			}
			upgrade := func(version string) {
				t.Helper()
				setUIVersion(t, dir, version)
				pv, err := ps.reg.Preview(ctx, "dir:"+dir, id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.installExtensionPlan(ctx, id, pv.ID, pv.Digest, nil, "test"); err != nil {
					t.Fatal(err)
				}
			}
			upgrade("1.1.0")
			p, hp := ps.reg.SnapshotExact(id), ps.runtimeAt(id)
			if hp == nil || hp.proc == nil {
				t.Fatal("no runtime after upgrade")
			}
			ready, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := hp.proc.Wait(ready); err != nil {
				t.Fatal(err)
			}
			wantVersion, wantData := "1.1.0", "after"
			writeUIData(t, h, "memory.json", wantData)
			switch name {
			case "committed":
				wantVersion, wantData = "1.0.0", "before"
				changed := ps.reg.OnChange
				ps.reg.OnChange = func(c extension.Change) {
					if c.Kind == "rolled_back" {
						ps.apply(ctx, id)
						if ps.runtimeAt(id) != hp {
							t.Error("reloaded the previous version before restoring its data")
						}
					}
					changed(c)
				}
			case "failed":
				store.mu.Lock()
				store.failPut = true
				store.mu.Unlock()
			case "superseded before callback":
				changed := ps.reg.OnChange
				ps.reg.OnChange = func(c extension.Change) {
					if c.Kind != "upgraded" {
						changed(c)
					}
				}
				upgrade("1.2.0")
				wantVersion = "1.2.0"
			}
			verdict, _ := ps.rollBackUpgrade(ctx, p, hp, &pendingBackup{from: "1.0.0", to: "1.1.0", backup: archive}, "test failure")
			wantVerdict := watchRollbackFailed
			switch name {
			case "committed":
				wantVerdict = watchRolledBack
			case "superseded before callback":
				wantVerdict = watchSuperseded
			}
			if verdict != wantVerdict {
				t.Fatalf("rollback verdict = %v, want %v", verdict, wantVerdict)
			}
			if version, data := installedVersion(h), readUIData(h, "memory.json"); version != wantVersion || data != wantData {
				t.Fatalf("version/data = %q/%q, want %q/%q", version, data, wantVersion, wantData)
			}
		})
	}
}

func TestExtensionLifecycleRevokesCrashedRunToken(t *testing.T) {
	h, _ := extensionTestHub(t)
	dir := uiPackage(t)
	editManifest(t, dir, func(m map[string]any) {
		m["permissions"].(map[string]any)["hub"] = []string{"kb.read"}
	})
	installForTest(t, h, dir)
	hp := h.extensions.get("example-ui")
	if hp == nil || hp.proc == nil {
		t.Fatal("no scoped runtime")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := hp.proc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	hash := func() string {
		h.extTokens.mu.Lock()
		defer h.extTokens.mu.Unlock()
		return h.extTokens.byExt["example-ui"]
	}
	first := hash()
	if _, ok := h.extTokens.lookupHash(first); !ok {
		t.Fatal("first run has no live token")
	}
	if err := hp.proc.Call(ctx, "test.exit", nil, nil); err == nil {
		t.Fatal("exiting the process unexpectedly answered the call")
	}
	eventually(t, time.Second, "crashed run loses its token before the next start", func() bool {
		state, _ := hp.proc.Status()
		return state == host.StateError && hash() == ""
	})
	eventually(t, 6*time.Second, "restarted extension has a fresh token", func() bool {
		next := hash()
		return hp.proc.Ready() && next != "" && next != first
	})
	if _, ok := h.extTokens.lookupHash(first); ok {
		t.Fatal("the crashed run's token became live again")
	}
}
