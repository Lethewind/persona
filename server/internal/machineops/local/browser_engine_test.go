package local

// Leaf white-box coverage for the browser write transaction: strict CAS,
// atomic temp-file commit, partial-write/rollback cleanup and path boundary
// containment. These mirror the core assertions of the node root
// TestMachineFilesWriteCASAtomicModeAndGuards and the pre-rename swap tests,
// run directly against the engine with a real filesystem host.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func leafRPCCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected rpc error %q, got nil", want)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != want {
		t.Fatalf("got %v, want rpc code %q", err, want)
	}
}

func leafTempArtifacts(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".persona-mf") {
			left = append(left, e.Name())
		}
	}
	return left
}

func leafSetup(t *testing.T) (home, root string, eng *BrowserEngine) {
	t.Helper()
	base := t.TempDir()
	home = filepath.Join(base, "home")
	root = filepath.Join(home, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	h := newBrowserTestHost(home)
	eng = NewBrowserEngine(h)
	return home, root, eng
}

func TestBrowserWriteCASAtomicMode(t *testing.T) {
	_, root, eng := leafSetup(t)
	notes := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(notes, []byte("line1\nline2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(notes, 0o640); err != nil {
		t.Fatal(err)
	}

	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: notes, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if !prev.Editable || prev.SHA256 == "" {
		t.Fatalf("preview not editable: %+v", prev)
	}

	saved, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           "changed\n",
		ExpectedMtime:  prev.ModTime,
		ExpectedSHA256: prev.SHA256,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(notes); string(got) != "changed\n" {
		t.Fatalf("disk content = %q", got)
	}
	if st, _ := os.Stat(notes); st.Mode().Perm() != 0o640 {
		t.Fatalf("mode not preserved: %o", st.Mode().Perm())
	}
	if saved.SHA256 == prev.SHA256 || saved.Revision == "" {
		t.Fatalf("saved tokens not refreshed: %+v", saved)
	}
	if left := leafTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp artifacts leaked: %v", left)
	}

	// Stale CAS (old tokens) refused and disk untouched.
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path:           notes,
		Root:           root,
		Text:           "stale\n",
		ExpectedMtime:  prev.ModTime,
		ExpectedSHA256: prev.SHA256,
	})
	leafRPCCode(t, err, proto.CodeFileChanged)
	if got, _ := os.ReadFile(notes); string(got) != "changed\n" {
		t.Fatalf("stale CAS mutated file: %q", got)
	}
}

func TestBrowserWriteRequiresCASTokens(t *testing.T) {
	_, root, eng := leafSetup(t)
	p := filepath.Join(root, "a.txt")
	if err := os.WriteFile(p, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.WriteEdit(proto.MachineFileWriteRequest{Path: p, Root: root, Text: "b\n"}); err == nil {
		t.Fatal("missing CAS tokens must be rejected")
	}
}

func TestBrowserWriteBinaryAndOversizeRefused(t *testing.T) {
	_, root, eng := leafSetup(t)
	bin := filepath.Join(root, "blob.bin")
	binBytes := []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}
	if err := os.WriteFile(bin, binBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(bin)
	sum := machinefile.SHA256HexBytes(binBytes)
	_, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path: bin, Root: root, Text: "text",
		ExpectedMtime: st.ModTime().UTC(), ExpectedSHA256: sum,
	})
	leafRPCCode(t, err, proto.CodeMachineFileBinary)

	big := filepath.Join(root, "big.txt")
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), proto.MachineFileEditMaxBytes+64), 0o644); err != nil {
		t.Fatal(err)
	}
	bst, _ := os.Stat(big)
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path: big, Root: root, Text: "x",
		ExpectedMtime: bst.ModTime().UTC(), ExpectedSHA256: machinefile.SHA256HexBytes(bytes.Repeat([]byte("a"), proto.MachineFileEditMaxBytes+64)),
	})
	leafRPCCode(t, err, proto.CodeTooLarge)
}

func TestBrowserWriteSensitiveConfirm(t *testing.T) {
	home, root, eng := leafSetup(t)
	env := filepath.Join(root, ".env")
	if err := os.WriteFile(env, []byte("TOKEN=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = home
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: env, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path: env, Root: root, Text: "TOKEN=new\n",
		ExpectedMtime: prev.ModTime, ExpectedSHA256: prev.SHA256,
	})
	leafRPCCode(t, err, proto.CodeMachineFileSensitiveConfirm)
	saved, err := eng.WriteEdit(proto.MachineFileWriteRequest{
		Path: env, Root: root, Text: "TOKEN=new\n", ConfirmSensitive: true,
		ExpectedMtime: prev.ModTime, ExpectedSHA256: prev.SHA256,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Sensitive {
		t.Fatal("response must keep sensitive flag")
	}
}

func TestBrowserPathBoundaryEscapesRefused(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	root := filepath.Join(home, "ws")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "escape.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	h := newBrowserTestHost(home)
	eng := NewBrowserEngine(h)

	// A direct ../ escape is refused by the root boundary.
	_, err := eng.List(proto.MachineFileListRequest{Path: filepath.Join(root, "..", "..", "outside"), Root: root})
	leafRPCCode(t, err, proto.CodeMachineFileBoundary)

	// A symlink to outside the root is resolved outside and refused.
	_, err = eng.List(proto.MachineFileListRequest{Path: link, Root: root})
	leafRPCCode(t, err, proto.CodeMachineFileBoundary)
}

func TestBrowserWritePreRenameSwapRefusedAndCleansTemp(t *testing.T) {
	_, root, eng := leafSetup(t)
	target := filepath.Join(root, "plain.txt")
	if err := os.WriteFile(target, []byte("same-len!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: target, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	h := eng.host.(*browserTestHost)
	h.writeBeforeVerify = func() {
		other := filepath.Join(root, "plain-other.txt")
		if err := os.WriteFile(other, []byte("DIFF-LEN!\n"), 0o644); err != nil {
			t.Errorf("write other: %v", err)
			return
		}
		_ = os.Chtimes(other, prev.ModTime, prev.ModTime)
		if err := os.Rename(other, target); err != nil {
			t.Errorf("swap: %v", err)
		}
	}
	_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
		Path: target, Root: root, Text: "edited-plain\n",
		ExpectedMtime: prev.ModTime, ExpectedSHA256: prev.SHA256, ExpectedRevision: prev.Revision,
	})
	leafRPCCode(t, err, proto.CodeFileChanged)
	if got, _ := os.ReadFile(target); string(got) != "DIFF-LEN!\n" {
		t.Fatalf("swapped file clobbered: %q", got)
	}
	if left := leafTempArtifacts(t, root); len(left) > 0 {
		t.Fatalf("temp leaked after swap refusal: %v", left)
	}
}

func TestBrowserCreateRenameDeleteRoundTrip(t *testing.T) {
	_, root, eng := leafSetup(t)
	dir, err := eng.Create(proto.MachineFileCreateRequest{Dir: root, Name: "docs", Kind: "dir", Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if dir.Entry.Kind != proto.MachineFileEntryKindDir {
		t.Fatalf("kind = %s", dir.Entry.Kind)
	}
	file, err := eng.Create(proto.MachineFileCreateRequest{
		Dir: dir.Entry.Path, Name: "a.md", Kind: "file", Root: root, Text: "# hi\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if file.SHA256 == "" {
		t.Fatal("create file missing sha")
	}
	// Duplicate refused.
	_, err = eng.Create(proto.MachineFileCreateRequest{Dir: dir.Entry.Path, Name: "a.md", Kind: "file", Root: root})
	leafRPCCode(t, err, proto.CodeExists)

	moved, err := eng.Rename(proto.MachineFileRenameRequest{
		Path: file.Entry.Path, DestPath: filepath.Join(dir.Entry.Path, "b.md"), Root: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Name != "b.md" {
		t.Fatalf("rename name = %q", moved.Name)
	}

	// The renamed child still lives inside docs: non-empty dir delete refused.
	_, err = eng.Delete(proto.MachineFileDeleteRequest{Path: dir.CanonicalPath, Root: root})
	leafRPCCode(t, err, proto.CodeMachineFileNotEmpty)

	if _, err := eng.Delete(proto.MachineFileDeleteRequest{Path: moved.CanonicalPath, Root: root}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Delete(proto.MachineFileDeleteRequest{Path: dir.CanonicalPath, Root: root}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir.CanonicalPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dir still present: %v", err)
	}
}

func TestBrowserPreviewConcurrentMutationRetries(t *testing.T) {
	_, root, eng := leafSetup(t)
	target := filepath.Join(root, "live.txt")
	if err := os.WriteFile(target, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(target, t0, t0)
	h := eng.host.(*browserTestHost)
	calls := 0
	h.previewAfterRead = func() {
		calls++
		if calls == 1 {
			if err := os.WriteFile(target, []byte("v2\n"), 0o644); err != nil {
				t.Errorf("write: %v", err)
			}
			t1 := t0.Add(2 * time.Second)
			_ = os.Chtimes(target, t1, t1)
		}
	}
	prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: target, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || prev.Text != "v2\n" || !prev.Editable {
		t.Fatalf("retry mismatch calls=%d prev=%+v", calls, prev)
	}
}
