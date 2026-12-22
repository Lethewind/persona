//go:build linux || darwin

package larkgate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestSafeLarkCLITempOutputUsesRealOwner is the cross-platform regression for
// the macOS FileInfoSys stub that returned OK false after a successful stat.
// With that stub, an existing private resource directory and its owned output
// file were classified as requiring approval even though they are the safe
// local download/QR outputs the CLI is allowed to write.
func TestSafeLarkCLITempOutputUsesRealOwner(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "lark-im-resources")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "image.png")
	if err := os.WriteFile(output, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}

	uid := os.Geteuid()
	if !SafeLarkCLITempOutputForUID(output, uid, FileInfoSys) {
		t.Fatalf("existing private dir and owned output must be safe on %s", runtime.GOOS)
	}

	// A successful stat whose owner metadata is unavailable (OK false) must
	// still deny: the gate cannot prove the output is ours.
	deny := func(os.FileInfo, string) FileOwner { return FileOwner{} }
	if SafeLarkCLITempOutputForUID(output, uid, deny) {
		t.Fatal("OK false owner metadata must deny the output")
	}
}

// TestSafeDownloadFilesystemTargetUsesRealOwner mirrors the temp-output case for
// the download target walk, including the owner check on the resource dir.
func TestSafeDownloadFilesystemTargetUsesRealOwner(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "lark-im-resources")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "download.png")
	if err := os.WriteFile(target, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}

	roots := []string{tmp}
	if real := RealPath(tmp); real != "" && real != tmp {
		roots = append(roots, real)
	}
	if !SafeDownloadFilesystemTargetWith(target, os.Geteuid(), FileInfoSys, roots) {
		t.Fatalf("owned download target under a private temp root must be safe on %s", runtime.GOOS)
	}

	deny := func(os.FileInfo, string) FileOwner { return FileOwner{} }
	if SafeDownloadFilesystemTargetWith(target, os.Geteuid(), deny, roots) {
		t.Fatal("OK false owner metadata must deny the download target")
	}
}
