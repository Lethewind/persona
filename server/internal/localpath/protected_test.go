package localpath

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"pgregory.net/rapid"
)

func TestProtectedFoldersAndFilesByIdentity(t *testing.T) {
	home := t.TempDir()
	rels := []string{".ssh", ".netrc"}
	for _, p := range []string{".ssh/config", ".netrc", "notes/a.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(home, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(home, ".netrc"), filepath.Join(home, "notes", "copy")); err != nil {
		t.Fatal(err)
	}
	stat := func(rel string) os.FileInfo {
		st, err := os.Lstat(filepath.Join(home, rel))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for rel, want := range map[string]bool{".ssh": true, ".netrc": true, "notes/copy": true, "notes/a.txt": false, "notes": false} {
		if got := IsProtected(stat(rel), home, rels); got != want {
			t.Errorf("IsProtected(%s) = %v, want %v", rel, got, want)
		}
	}
	if HomeUnresolved(home, rels) || !HomeUnresolved(filepath.Join(home, "gone"), rels) {
		t.Error("HomeUnresolved")
	}
	for p, want := range map[string]bool{"/x/.ssh": true, "/x/.ssh/config": true, "/x/.netrc": true, "/x/notes/a.txt": false, "/x/a.ssh": false} {
		if got := NamedAnywhere(identity.FoldName(p), rels); got != want {
			t.Errorf("NamedAnywhere(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestProtectedSymlinkedCredentialFoldersAndContainment(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	external := filepath.Join(root, "vault")
	target := filepath.Join(external, "gh-creds")
	unrelated := filepath.Join(home, "notes")
	for _, dir := range []string{filepath.Join(home, ".config"), target, unrelated} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(target, "hosts.yml"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(home, ".config", "gh")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(home, ".ssh")
	if err := os.Symlink(filepath.Join(root, "unmounted", "ssh"), danglingLink); err != nil {
		t.Fatal(err)
	}

	rels := []string{".config/gh", ".ssh"}

	// Both the home parent directory and the external symlink target parent contain protected credentials.
	for _, dir := range []string{home, filepath.Join(home, ".config"), external, target} {
		if !ContainsProtected(dir, home, rels) {
			t.Fatalf("ContainsProtected(%q) = false, want true", dir)
		}
	}
	if ContainsProtected(unrelated, home, rels) {
		t.Fatalf("ContainsProtected(%q) = true, want false", unrelated)
	}

	// Both unresolved symlink paths and resolved target paths must be flagged by IsProtected / ProtectedOnTheWay.
	lst, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if !IsProtected(lst, home, rels) {
		t.Fatal("IsProtected on credential symlink lstat = false, want true")
	}
	if !ProtectedOnTheWay(filepath.Join(linkPath, "hosts.yml"), home, rels) {
		t.Fatal("ProtectedOnTheWay via unresolved symlink path = false, want true")
	}
	if !ProtectedOnTheWay(filepath.Join(target, "hosts.yml"), home, rels) {
		t.Fatal("ProtectedOnTheWay via resolved target path = false, want true")
	}
	aliasLink := filepath.Join(unrelated, "gh-alias")
	if err := os.Symlink(target, aliasLink); err != nil {
		t.Fatal(err)
	}
	if !ProtectedOnTheWay(filepath.Join(aliasLink, "hosts.yml"), home, rels) {
		t.Fatal("ProtectedOnTheWay via alias symlink to protected target = false, want true")
	}
	if ProtectedOnTheWay(filepath.Join(unrelated, "readme.txt"), home, rels) {
		t.Fatal("ProtectedOnTheWay on unrelated file = true, want false")
	}

	// Dangling symlink at a protected path must still be recognized as protected and contained by home.
	danglingStat, err := os.Lstat(danglingLink)
	if err != nil {
		t.Fatal(err)
	}
	if !IsProtected(danglingStat, home, rels) {
		t.Fatal("IsProtected on dangling credential symlink = false, want true")
	}
	if !ContainsProtected(home, home, []string{".ssh"}) {
		t.Fatal("ContainsProtected(home) for dangling .ssh symlink = false, want true")
	}
}

func TestProtectedSymlinkContainmentRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		home := filepath.Join(root, "home")
		vault := filepath.Join(root, "vault")
		unrelated := filepath.Join(home, "public")
		depth := rapid.IntRange(1, 3).Draw(rt, "depth")
		useSymlink := rapid.Bool().Draw(rt, "use_symlink")
		dangling := useSymlink && rapid.Bool().Draw(rt, "dangling")

		parts := make([]string, depth)
		for i := range depth {
			parts[i] = fmt.Sprintf("seg%d", i)
		}
		rel := filepath.ToSlash(filepath.Join(parts...))
		credPath := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(credPath), 0o700); err != nil {
			rt.Fatal(err)
		}
		if err := os.MkdirAll(unrelated, 0o700); err != nil {
			rt.Fatal(err)
		}
		targetDir := filepath.Join(vault, "cred-target")
		if useSymlink {
			if !dangling {
				if err := os.MkdirAll(targetDir, 0o700); err != nil {
					rt.Fatal(err)
				}
			}
			if err := os.Symlink(targetDir, credPath); err != nil {
				rt.Fatal(err)
			}
		} else {
			if err := os.MkdirAll(credPath, 0o700); err != nil {
				rt.Fatal(err)
			}
		}

		rels := []string{rel}
		// Every ancestor from credPath's parent up to home must report ContainsProtected == true.
		for cur := filepath.Dir(credPath); ; cur = filepath.Dir(cur) {
			if !ContainsProtected(cur, home, rels) {
				rt.Fatalf("ContainsProtected(%q, home=%q, rel=%q, symlink=%v, dangling=%v) = false, want true",
					cur, home, rel, useSymlink, dangling)
			}
			if cur == home {
				break
			}
		}
		// Resolved symlink target and its parent must also report ContainsProtected == true when non-dangling.
		if useSymlink && !dangling {
			if !ContainsProtected(vault, home, rels) || !ContainsProtected(targetDir, home, rels) {
				rt.Fatalf("ContainsProtected missed external symlink target %q", targetDir)
			}
			if !ProtectedOnTheWay(filepath.Join(targetDir, "secret.key"), home, rels) {
				rt.Fatalf("ProtectedOnTheWay missed file under symlink target %q", targetDir)
			}
		}
		// Unresolved symlink path and lstat must always be protected.
		lst, err := os.Lstat(credPath)
		if err != nil {
			rt.Fatal(err)
		}
		if !IsProtected(lst, home, rels) {
			rt.Fatalf("IsProtected missed lstat of %q", credPath)
		}
		if !ProtectedOnTheWay(filepath.Join(credPath, "secret.key"), home, rels) {
			rt.Fatalf("ProtectedOnTheWay missed file under %q", credPath)
		}
		// Unrelated sibling directory under home must remain unprotected.
		if ContainsProtected(unrelated, home, rels) {
			rt.Fatalf("ContainsProtected falsely flagged unrelated dir %q", unrelated)
		}
	})
}

func TestProtectedOnTheWaySymlinkSubdirAndDotDot(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	ws := filepath.Join(root, "ws")
	sshKeys := filepath.Join(home, ".ssh", "keys")
	notesDir := filepath.Join(home, "notes")
	for _, dir := range []string{sshKeys, notesDir, ws} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(notesDir, "readme.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(ws, "alias")
	if err := os.Symlink(sshKeys, alias); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(ws, "sym")
	if err := os.Symlink(notesDir, sym); err != nil {
		t.Fatal(err)
	}

	rels := []string{".ssh"}

	if !ProtectedOnTheWay(alias+"/id_rsa", home, rels) {
		t.Fatalf("ProtectedOnTheWay(%q) = false, want true (symlink to protected subdir)", alias+"/id_rsa")
	}
	if !ProtectedOnTheWay(ws+"/sym/../.ssh/id_rsa", home, rels) {
		t.Fatalf("ProtectedOnTheWay(%q) = false, want true (symlink followed by .. into protected dir)", ws+"/sym/../.ssh/id_rsa")
	}
	if ProtectedOnTheWay(ws+"/sym/../notes/readme.txt", home, rels) {
		t.Fatalf("ProtectedOnTheWay(%q) = true, want false (safe non-protected path)", ws+"/sym/../notes/readme.txt")
	}

	// Dangling .ssh symlink followed by sub/.. or .. must still be caught before filepath.Clean collapses "..".
	danglingHome := filepath.Join(root, "dangling-home")
	if err := os.MkdirAll(danglingHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/target", filepath.Join(danglingHome, ".ssh")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		danglingHome + "/.ssh/sub/../hosts.yml",
		danglingHome + "/.ssh/../hosts.yml",
	} {
		if !ProtectedOnTheWay(p, danglingHome, rels) {
			t.Fatalf("ProtectedOnTheWay(%q) = false, want true (dangling symlink with ..)", p)
		}
	}
	if ProtectedOnTheWay(danglingHome+"/safe/hosts.yml", danglingHome, rels) {
		t.Fatalf("ProtectedOnTheWay(%q) = true, want false", danglingHome+"/safe/hosts.yml")
	}
}
