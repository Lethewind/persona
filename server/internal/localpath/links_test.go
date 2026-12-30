package localpath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeWinLinkTarget(t *testing.T) {
	for _, tc := range []struct {
		in     string
		want   string
		wantOK bool
	}{
		{`\??\C:\Users\alice\.claude`, `C:\Users\alice\.claude`, true},
		{`\\?\C:\Users\alice\.persona`, `C:\Users\alice\.persona`, true},
		{`//?/C:/Users/alice/.persona`, `C:\Users\alice\.persona`, true},
		{`//./C:/Users/alice/.ssh`, `C:\Users\alice\.ssh`, true},
		{`\??\C:`, `C:\`, true},
		{`\\?\UNC\server\share\dir`, `\\server\share\dir`, true},
		{`//?/UNC/server/share/dir`, `\\server\share\dir`, true},
		{`\\?\UNC\?\C:\Users\alice\.ssh`, "", false},
		{`\\?\UNC\.\Volume{1234}\secret`, "", false},
		{`\??\Volume{1234-5678}\secret`, "", false},
		{`//./Volume{1234-5678}/secret`, "", false},
		{`\??\C:foo`, "", false},
		{`C:..\.ssh`, "", false},
		{`C:`, "", false},
		{`//?`, "", false},
		{`\??`, "", false},
		{`..\proj`, `..\proj`, true},
		{`\Users\alice\.claude`, `\Users\alice\.claude`, true},
	} {
		got, ok := NormalizeWinLinkTarget(tc.in)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("NormalizeWinLinkTarget(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
		}
	}
	if !IsWinDriveRooted(`\Users\alice\.claude`) || !IsWinDriveRooted(`/Users/alice`) || IsWinDriveRooted(`\\server\share`) || IsWinDriveRooted(`..\proj`) {
		t.Fatal("IsWinDriveRooted classification failed")
	}
	if !isWinAbsPath(`C:\Users\alice`) || !isWinAbsPath(`\\server\share\dir`) || isWinAbsPath(`\Device\HarddiskVolume3\Users`) || isWinAbsPath(`..\proj`) {
		t.Fatal("isWinAbsPath classification failed")
	}
}

func TestIsInsideOrEqualAndWithin(t *testing.T) {
	insideCases := []struct {
		name string
		sub  string
		base string
		want bool
	}{
		{name: "equal_clean", sub: "/work", base: "/work", want: true},
		{name: "equal_trailing_slash_sub", sub: "/work/", base: "/work", want: true},
		{name: "equal_trailing_slash_base", sub: "/work", base: "/work/", want: true},
		{name: "equal_dot_segment", sub: "/work/.", base: "/work", want: true},
		{name: "equal_dotdot_back_to_base", sub: "/work/sub/..", base: "/work", want: true},
		{name: "dotdot_prefixed_child", sub: "/work/..cache", base: "/work", want: true},
		{name: "dotdot_prefixed_nested", sub: "/work/..cache/item", base: "/work", want: true},
		{name: "parent_traversal_outside", sub: "/work/..", base: "/work", want: false},
		{name: "sibling_traversal_outside", sub: "/work/../other", base: "/work", want: false},
		{name: "sibling_prefix_outside", sub: "/work2", base: "/work", want: false},
		{name: "under_root", sub: "/work/a", base: "/", want: true},
		{name: "empty_base", sub: "/work", base: "", want: false},
		{name: "empty_sub", sub: "", base: "/work", want: false},
	}
	for _, tc := range insideCases {
		t.Run("IsInsideOrEqual_"+tc.name, func(t *testing.T) {
			if got := IsInsideOrEqual(tc.sub, tc.base); got != tc.want {
				t.Fatalf("IsInsideOrEqual(%q, %q) = %v, want %v", tc.sub, tc.base, got, tc.want)
			}
		})
	}

	withinCases := []struct {
		name string
		dir  string
		root string
		want bool
	}{
		{name: "child", dir: "/work/sub", root: "/work", want: true},
		{name: "equal_trailing_slash_dir", dir: "/work/", root: "/work", want: true},
		{name: "equal_trailing_slash_root", dir: "/work", root: "/work/", want: true},
		{name: "under_fs_root", dir: "/work/sub", root: "/", want: true},
		{name: "fs_root_itself", dir: "/", root: "/", want: true},
		{name: "relative_not_under_fs_root", dir: "work/sub", root: "/", want: false},
		{name: "dotdot_escape_rejected", dir: "/work/../other", root: "/work", want: false},
		{name: "sibling_prefix_rejected", dir: "/work2", root: "/work", want: false},
		{name: "empty_root_rejected", dir: "/work", root: "", want: false},
		{name: "empty_dir_rejected", dir: "", root: "/work", want: false},
	}
	for _, tc := range withinCases {
		t.Run("Within_"+tc.name, func(t *testing.T) {
			if got := Within(tc.dir, tc.root); got != tc.want {
				t.Fatalf("Within(%q, %q) = %v, want %v", tc.dir, tc.root, got, tc.want)
			}
		})
	}
}

func TestResolveExistingPreservesSymlinkBeforeDotDot(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	outsideSub := filepath.Join(outside, "sub")
	for _, dir := range []string{ws, outsideSub} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsideSub, filepath.Join(ws, "escape")); err != nil {
		t.Fatal(err)
	}
	realOutside, err := filepath.EvalSymlinks(outside)
	if err != nil {
		t.Fatal(err)
	}

	got := ResolveExisting(ws+"/escape/../newsecret.txt", filepath.EvalSymlinks)
	want := filepath.Join(realOutside, "newsecret.txt")
	if got != want {
		t.Fatalf("ResolveExisting(%q) = %q, want %q", ws+"/escape/../newsecret.txt", got, want)
	}

	// Trailing slash on missing path after symlink/.. must still resolve through the symlink.
	gotTrailing := ResolveExisting(ws+"/escape/../missingdir/", filepath.EvalSymlinks)
	wantTrailing := filepath.Join(realOutside, "missingdir")
	if gotTrailing != wantTrailing {
		t.Fatalf("ResolveExisting(%q) = %q, want %q", ws+"/escape/../missingdir/", gotTrailing, wantTrailing)
	}

	// Single-segment relative missing path stops at "." and preserves the missing segment.
	if gotRel := ResolveExisting("rel_missing", filepath.EvalSymlinks); gotRel != "rel_missing" {
		t.Fatalf("ResolveExisting(%q) = %q, want %q", "rel_missing", gotRel, "rel_missing")
	}
	// When eval resolves "." to an absolute cwd, single-segment relative missing path joins onto cwd.
	if gotRelAbs := ResolveExisting("rel_missing", func(p string) (string, error) {
		if p == "." {
			return realOutside, nil
		}
		return "", errors.New("not found")
	}); gotRelAbs != filepath.Join(realOutside, "rel_missing") {
		t.Fatalf("ResolveExisting(%q, cwd-eval) = %q, want %q", "rel_missing", gotRelAbs, filepath.Join(realOutside, "rel_missing"))
	}

	// Root fallback when eval fails on "/".
	if gotRoot := ResolveExisting("/", func(string) (string, error) {
		return "", errors.New("eval failed")
	}); gotRoot != "/" {
		t.Fatalf("ResolveExisting(\"/\", fail) = %q, want %q", gotRoot, "/")
	}
}
