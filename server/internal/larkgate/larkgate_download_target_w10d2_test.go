package larkgate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLarkDownloadTargetHardening(t *testing.T) {
	needsLarkGate(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix path ownership and permission checks")
	}

	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_1 --type image`

	t.Run("sharedTempRootOf includes os.TempDir and its resolved path", func(t *testing.T) {
		if got := SharedTempRootOf("/TMP/sub/out.png"); got != "/TMP" {
			t.Fatalf("SharedTempRootOf(/TMP/sub/out.png) = %q, want %q", got, "/TMP")
		}
		base := t.TempDir()
		realTmp := filepath.Join(base, "private-var-folders-T")
		if err := os.MkdirAll(realTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		linkTmp := filepath.Join(base, "var-folders-T")
		if err := os.Symlink(realTmp, linkTmp); err != nil {
			t.Fatal(err)
		}
		origRoots := DownloadSharedTempRoots
		DownloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { DownloadSharedTempRoots = origRoots })
		t.Setenv("TMPDIR", linkTmp+string(os.PathSeparator))

		if got := SharedTempRootOf(filepath.Join(linkTmp, "sub", "out.png")); got != linkTmp {
			t.Fatalf("SharedTempRootOf(linkTmp/sub/out.png) = %q, want %q", got, linkTmp)
		}
		wantReal := RealPath(realTmp)
		if got := SharedTempRootOf(filepath.Join(wantReal, "sub", "out.png")); got != wantReal {
			t.Fatalf("SharedTempRootOf(realTmp/sub/out.png) = %q, want %q", got, wantReal)
		}
		if got := SharedTempRootOf(filepath.Join(linkTmp+"2", "out.png")); got != "" {
			t.Fatalf("SharedTempRootOf(sibling prefix) = %q, want empty", got)
		}

		// Under custom TMPDIR, group-writable (0770) and symlink subdirs must be rejected as isUnderTmp,
		// while private 0700 subdirs remain allowed.
		groupDir := filepath.Join(realTmp, "group_writable")
		if err := os.MkdirAll(groupDir, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(groupDir, 0o770); err != nil {
			t.Fatal(err)
		}
		if SafeDownloadFilesystemTarget(filepath.Join(linkTmp, "group_writable", "out.png")) {
			t.Fatal("group-writable subdir under custom TMPDIR must be rejected")
		}
		if SafeDownloadFilesystemTarget(filepath.Join(wantReal, "group_writable", "out.png")) {
			t.Fatal("group-writable subdir under resolved custom TMPDIR must be rejected")
		}
		privDir := filepath.Join(realTmp, "private_dir")
		if err := os.MkdirAll(privDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if !SafeDownloadFilesystemTarget(filepath.Join(wantReal, "private_dir", "out.png")) {
			t.Fatal("private 0700 subdir under resolved custom TMPDIR should be allowed")
		}
	})

	t.Run("non-sticky world-writable dirs outside temp roots are rejected", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		work := filepath.Join(home, "work")
		publicDir := filepath.Join(home, "public")
		nestedDir := filepath.Join(publicDir, "nested")
		stickyDir := filepath.Join(home, "sticky")
		for _, d := range []string{work, publicDir, nestedDir, stickyDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(publicDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stickyDir, os.ModeSticky|0o777); err != nil {
			t.Fatal(err)
		}

		// Simulate home outside any temp root (like real $HOME on Linux/macOS).
		origRoots := DownloadSharedTempRoots
		DownloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { DownloadSharedTempRoots = origRoots })
		otherTmp := filepath.Join(base, "other-tmp")
		if err := os.MkdirAll(otherTmp, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", otherTmp)

		if SafeDownloadFilesystemTarget(filepath.Join(publicDir, "out.png")) {
			t.Fatal("direct output inside non-sticky 0777 dir outside temp roots must be rejected")
		}
		if SafeDownloadFilesystemTarget(filepath.Join(nestedDir, "out.png")) {
			t.Fatal("nested output under non-sticky 0777 ancestor outside temp roots must be rejected")
		}
		if !SafeDownloadFilesystemTarget(filepath.Join(work, "out.png")) {
			t.Fatal("private 0700 dir under home should be allowed")
		}
		if !SafeDownloadFilesystemTarget(filepath.Join(stickyDir, "out.png")) {
			t.Fatal("sticky 01777 dir outside temp roots should be allowed")
		}
	})

	t.Run("symlinked dir under home into unsafe temp or world-writable dir is rejected", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		downloads := filepath.Join(home, "Downloads")
		work := filepath.Join(home, "work")
		fakeTmp := filepath.Join(base, "fake-tmp")
		unsafeTmpGroup := filepath.Join(fakeTmp, "unsafe_0770")
		unsafeTmpWorld := filepath.Join(fakeTmp, "unsafe_0777")
		privTmp := filepath.Join(fakeTmp, "priv_0700")
		homeWorld := filepath.Join(home, "world_writable")
		for _, d := range []string{downloads, work, unsafeTmpGroup, unsafeTmpWorld, privTmp, homeWorld} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(unsafeTmpGroup, 0o770); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeTmpWorld, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(homeWorld, 0o777); err != nil {
			t.Fatal(err)
		}
		dropGroup := filepath.Join(downloads, "drop_group")
		dropWorld := filepath.Join(downloads, "drop_world")
		dropHomeWorld := filepath.Join(downloads, "drop_home_world")
		dropPrivTmp := filepath.Join(downloads, "drop_priv_tmp")
		dropWork := filepath.Join(downloads, "drop_work")
		// Multi-hop symlink hopping through an unsafe temp dir back to safe work.
		tmpHop := filepath.Join(unsafeTmpGroup, "hop")
		dropMultiHop := filepath.Join(downloads, "drop_multihop")
		// Symlink inside private temp dir reached through home symlink.
		privTmpHop := filepath.Join(privTmp, "inner_hop")
		for _, link := range [][2]string{
			{unsafeTmpGroup, dropGroup},
			{unsafeTmpWorld, dropWorld},
			{homeWorld, dropHomeWorld},
			{privTmp, dropPrivTmp},
			{work, dropWork},
			{work, tmpHop},
			{tmpHop, dropMultiHop},
			{work, privTmpHop},
		} {
			if err := os.Symlink(link[0], link[1]); err != nil {
				t.Fatal(err)
			}
		}

		origRoots := DownloadSharedTempRoots
		DownloadSharedTempRoots = []string{"/private/var/tmp", "/private/tmp", "/var/tmp"}
		t.Cleanup(func() { DownloadSharedTempRoots = origRoots })
		t.Setenv("TMPDIR", fakeTmp)

		opts := larkDownloadOpts{RelaxedPath: true, Cwd: work, Home: home}
		for _, tc := range []struct {
			name string
			out  string
			want bool
		}{
			{"symlink to group-writable temp subdir", filepath.Join(dropGroup, "out.png"), false},
			{"symlink to group-writable temp subdir missing nested", filepath.Join(dropGroup, "newsub", "out.png"), false},
			{"symlink to world-writable temp subdir", filepath.Join(dropWorld, "out.png"), false},
			{"symlink to home non-sticky world-writable dir", filepath.Join(dropHomeWorld, "out.png"), false},
			{"multi-hop symlink through unsafe temp dir", filepath.Join(dropMultiHop, "out.png"), false},
			{"symlink inside private temp dir", filepath.Join(dropPrivTmp, "inner_hop", "out.png"), false},
			{"symlink to private temp dir", filepath.Join(dropPrivTmp, "out.png"), true},
			{"symlink to safe work dir", filepath.Join(dropWork, "out.png"), true},
		} {
			if got := SafeRelaxedLarkDownloadOutput(tc.out, opts); got != tc.want {
				t.Errorf("%s (%s): got %v, want %v", tc.name, tc.out, got, tc.want)
			}
		}
	})

	t.Run("case-folded startup paths and macOS LaunchAgents are rejected", func(t *testing.T) {

		// Direct unit checks for case-folded home prefix and safe sibling paths.
		home := t.TempDir()
		if !IsSystemOrShellStartupPath("/users/alice/.bashrc", "/Users/Alice") {
			t.Fatal("case-folded home prefix dotfile must be rejected")
		}
		if !IsSystemOrShellStartupPath("/USERS/ALICE/.CONFIG/fish/config.fish", "/Users/Alice") {
			t.Fatal("case-folded home prefix .CONFIG must be rejected")
		}
		if !IsSystemOrShellStartupPath("/users/alice/Library/LaunchAgents/a.plist", "/Users/Alice") {
			t.Fatal("case-folded home prefix LaunchAgents must be rejected")
		}
		if IsSystemOrShellStartupPath(filepath.Join(home, "Library", "Caches", "img.png"), home) {
			t.Fatal("~/Library/Caches should not be treated as a startup path")
		}
		if IsSystemOrShellStartupPath(filepath.Join(home, ".local", "share", "img.png"), home) {
			t.Fatal("~/.local/share should not be treated as a startup path")
		}
	})

	t.Run("symlinked dir to other-owner temp subdir and safeLarkCLITempOutput existing file owner", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		downloads := filepath.Join(home, "Downloads")
		fakeTmp := filepath.Join(base, "fake-tmp")
		otherTmpDir := filepath.Join(fakeTmp, "other_user_dir")
		for _, d := range []string{downloads, otherTmpDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		dropOther := filepath.Join(downloads, "drop_other")
		if err := os.Symlink(otherTmpDir, dropOther); err != nil {
			t.Fatal(err)
		}

		uid := os.Geteuid()
		roots := DownloadTempRootsFor([]string{"/private/var/tmp", "/private/tmp", "/var/tmp"}, fakeTmp)
		samePath := func(a, b string) bool {
			ca, cb := filepath.Clean(a), filepath.Clean(b)
			return ca == cb || RealPath(ca) == RealPath(cb)
		}
		otherOwnerOf := func(info os.FileInfo, p string) FileOwner {
			if samePath(p, otherTmpDir) {
				return FileOwner{UID: uid + 1, OK: true}
			}
			return FileInfoSys(info, p)
		}
		if SafeDownloadFilesystemTargetWith(filepath.Join(dropOther, "out.png"), uid, otherOwnerOf, roots) {
			t.Fatal("symlink into another user's temp subdir must be rejected")
		}
		if !SafeDownloadFilesystemTargetWith(filepath.Join(dropOther, "out.png"), uid, FileInfoSys, roots) {
			t.Fatal("symlink into current user's private temp subdir should be allowed")
		}

		// Defect 5: safeLarkCLITempOutput must verify ownership of an existing regular target file.
		resDir := filepath.Join(fakeTmp, "lark-im-resources")
		if err := os.MkdirAll(resDir, 0o700); err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(resDir, "image.png")
		if err := os.WriteFile(existing, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !SafeLarkCLITempOutputForUID(existing, uid, FileInfoSys) {
			t.Fatal("existing regular file owned by current user should be allowed")
		}
		fileOwnedByOther := func(info os.FileInfo, p string) FileOwner {
			if samePath(p, existing) {
				return FileOwner{UID: uid + 1, OK: true}
			}
			return FileInfoSys(info, p)
		}
		if SafeLarkCLITempOutputForUID(existing, uid, fileOwnedByOther) {
			t.Fatal("existing regular file owned by another user must be rejected")
		}
		fileOwnerUnknown := func(info os.FileInfo, p string) FileOwner {
			if samePath(p, existing) {
				return FileOwner{}
			}
			return FileInfoSys(info, p)
		}
		if SafeLarkCLITempOutputForUID(existing, uid, fileOwnerUnknown) {
			t.Fatal("existing regular file with unknown owner must be rejected")
		}
	})
}
