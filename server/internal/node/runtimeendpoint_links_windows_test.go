//go:build windows && (!node_shard || node_runtime)

package node

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func runtimeEndpointStateDir(t *testing.T, kind string) string {
	t.Helper()
	target := t.TempDir()
	if kind == "directory" {
		return target
	}
	link := filepath.Join(t.TempDir(), "state")
	runtimeEndpointDirectoryLink(t, kind, link, target)
	if err := EnsurePrivateDir(link); err == nil {
		t.Fatal("EnsurePrivateDir accepted a linked directory")
	}
	return link
}

func runtimeEndpointDirectoryLink(t *testing.T, kind, link, target string) {
	t.Helper()
	if kind == "junction" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v: %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
}

func TestRuntimeEndpointRejectsInvalidStateDirectory(t *testing.T) {
	for _, kind := range []string{"file", "symlink-file", "dangling-symlink", "dangling-junction"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			target := filepath.Join(base, "target")
			dir := filepath.Join(base, "state")
			if kind == "file" || kind == "symlink-file" {
				if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
					t.Fatal(err)
				}
				if kind == "file" {
					dir = target
				} else {
					runtimeEndpointDirectoryLink(t, "symlink", dir, target)
				}
			} else {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
				linkKind := "symlink"
				if kind == "dangling-junction" {
					linkKind = "junction"
				}
				runtimeEndpointDirectoryLink(t, linkKind, dir, target)
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(dir)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "runtime.pipe")
			name := runtimePipePrefix + "0123456789abcdef"
			if err := publishRuntimePipe(path, name); err == nil {
				t.Fatal("published through an invalid state directory")
			}
			if err := clearRuntimePipe(path, name); err == nil {
				t.Fatal("cleaned through an invalid state directory")
			}
			after, err := os.Lstat(dir)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("state entry replaced: %v", err)
			}
			if kind == "file" || kind == "symlink-file" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != "unchanged" {
					t.Fatalf("target changed: %q, %v", data, err)
				}
			} else if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing target repaired: %v", err)
			}
		})
	}
}

func TestRuntimeEndpointRejectsLinkedEndpoint(t *testing.T) {
	for _, kind := range []string{"symlink", "dangling-symlink", "junction"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "runtime.pipe")
			target := filepath.Join(t.TempDir(), "target")
			name := runtimePipePrefix + "0123456789abcdef"
			if err := publishRuntimePipe(path, name); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if kind == "junction" {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(target, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
			runtimeEndpointDirectoryLink(t, kind, path, target)
			if kind == "dangling-symlink" {
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := publishRuntimePipe(path, name); err == nil {
				t.Fatal("published over a linked endpoint")
			}
			if err := clearRuntimePipe(path, name); err == nil {
				t.Fatal("cleaned a linked endpoint")
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("endpoint link replaced: %v", err)
			}
			if kind == "symlink" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != name {
					t.Fatalf("link target changed: %q, %v", data, err)
				}
			} else if kind == "dangling-symlink" {
				if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("link target created: %v", err)
				}
			} else if info, err := os.Stat(target); err != nil || !info.IsDir() {
				t.Fatalf("junction target changed: %v", err)
			}
		})
	}
}
