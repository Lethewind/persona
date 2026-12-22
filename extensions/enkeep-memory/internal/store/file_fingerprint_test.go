package store

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileFingerprintRacySameTickOverwriteAfterWindow(t *testing.T) {
	origNow := fpNow
	t.Cleanup(func() { fpNow = origNow })

	dir := t.TempDir()
	path := filepath.Join(dir, "sidecar.json")
	initial := []byte(`{"item":"terracotta-alpha"}`)
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	fi0, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat initial file: %v", err)
	}
	_, _, ctime0 := statPlatformMeta(fi0)
	baseNano := fi0.ModTime().UnixNano()
	if ctime0 > baseNano {
		baseNano = ctime0
	}
	now := time.Unix(0, baseNano)
	fpNow = func() time.Time { return now }

	raw0, fp0, err := ReadFileWithFingerprint(path)
	if err != nil {
		t.Fatalf("ReadFileWithFingerprint: %v", err)
	}
	if !fp0.Exists || !fp0.Racy || string(raw0) != string(initial) {
		t.Fatalf("unexpected initial fingerprint: exists=%t racy=%t raw=%q", fp0.Exists, fp0.Racy, string(raw0))
	}

	// Simulate a same-size in-place overwrite on a coarse-tick filesystem where mtime and ctime
	// stay on the exact same tick as fp0, and the next check happens >2s later.
	mutated := []byte(`{"item":"terracotta-bravo"}`)
	if len(mutated) != len(initial) {
		t.Fatalf("test setup error: mutated len %d != initial len %d", len(mutated), len(initial))
	}
	if err := os.WriteFile(path, mutated, 0o600); err != nil {
		t.Fatalf("in-place overwrite: %v", err)
	}
	if err := os.Chtimes(path, fi0.ModTime(), fi0.ModTime()); err != nil {
		t.Fatalf("restore mtime: %v", err)
	}
	fiMut, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat mutated file: %v", err)
	}
	_, _, ctimeMut := statPlatformMeta(fiMut)
	// Sync CtimeNano onto fp0 to faithfully emulate a coarse-tick FS where in-place overwrite
	// landed inside the same ctime tick as capture.
	fp0.CtimeNano = ctimeMut

	// Advance clock well past the 2s racy-clean window so only prev.Racy forces content re-verification.
	afterNano := fiMut.ModTime().UnixNano()
	if ctimeMut > afterNano {
		afterNano = ctimeMut
	}
	now = time.Unix(0, afterNano).Add(10 * time.Second)

	changed, raw1, fp1, err := CheckFileChanged(path, fp0)
	if err != nil {
		t.Fatalf("CheckFileChanged after >2s racy overwrite: %v", err)
	}
	if !changed {
		t.Fatal("expected CheckFileChanged=true for same-tick racy overwrite checked >2s later")
	}
	if string(raw1) != string(mutated) {
		t.Fatalf("CheckFileChanged raw = %q, want %q", string(raw1), string(mutated))
	}
	if !fp1.Exists || fp1.Racy {
		t.Fatalf("expected non-racy refreshed fingerprint after >2s, got exists=%t racy=%t", fp1.Exists, fp1.Racy)
	}

	// Clean aging test: capture a fresh racy fingerprint, leave file untouched, age past >2s,
	// verify CheckFileChanged reports unchanged while clearing Racy=false on the returned fingerprint.
	now = time.Unix(0, afterNano)
	_, fpRacy, err := ReadFileWithFingerprint(path)
	if err != nil {
		t.Fatalf("ReadFileWithFingerprint racy capture: %v", err)
	}
	if !fpRacy.Racy {
		t.Fatal("expected fpRacy.Racy == true at file mtime tick")
	}
	now = time.Unix(0, afterNano).Add(10 * time.Second)
	changed, raw2, fpClean, err := CheckFileChanged(path, fpRacy)
	if err != nil {
		t.Fatalf("CheckFileChanged clean aging: %v", err)
	}
	if changed || raw2 != nil {
		t.Fatalf("unchanged file reported changed=%t rawLen=%d", changed, len(raw2))
	}
	if fpClean.Racy {
		t.Fatal("expected CheckFileChanged to clear Racy once file aged past window")
	}
	// Subsequent check with non-racy fpClean hits the fast stat-only path.
	now = now.Add(10 * time.Second)
	changed, raw3, fpFast, err := CheckFileChanged(path, fpClean)
	if err != nil {
		t.Fatalf("CheckFileChanged fast path: %v", err)
	}
	if changed || raw3 != nil || fpFast != fpClean {
		t.Fatalf("fast-path check mismatch: changed=%t rawLen=%d sameFP=%t", changed, len(raw3), fpFast == fpClean)
	}
}

func TestFileFingerprintCreateTruncateRenameDeleteAndIdentityMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "garden-sidecar.json")

	// 1. Missing file: Exists == false, and CheckFileChanged reports unchanged.
	raw, fpMissing, err := ReadFileWithFingerprint(path)
	if err != nil {
		t.Fatalf("ReadFileWithFingerprint missing: %v", err)
	}
	if raw != nil || fpMissing.Exists {
		t.Fatalf("expected missing fingerprint, got exists=%t raw=%v", fpMissing.Exists, raw)
	}
	changed, _, fpStillMissing, err := CheckFileChanged(path, fpMissing)
	if err != nil || changed || fpStillMissing.Exists {
		t.Fatalf("missing->missing check: changed=%t exists=%t err=%v", changed, fpStillMissing.Exists, err)
	}

	// 2. Exists: false -> true creation.
	v1 := []byte(`{"greenhouse":"cedar-bench-1"}`)
	if err := os.WriteFile(path, v1, 0o600); err != nil {
		t.Fatalf("create file: %v", err)
	}
	changed, raw1, fp1, err := CheckFileChanged(path, fpMissing)
	if err != nil || !changed || !fp1.Exists || string(raw1) != string(v1) {
		t.Fatalf("false->true create failed: changed=%t exists=%t raw=%q err=%v", changed, fp1.Exists, string(raw1), err)
	}

	// 3. Truncate to zero bytes.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("truncate file: %v", err)
	}
	changed, rawTrunc, fpTrunc, err := CheckFileChanged(path, fp1)
	if err != nil || !changed || !fpTrunc.Exists || fpTrunc.Size != 0 || len(rawTrunc) != 0 {
		t.Fatalf("truncate check failed: changed=%t exists=%t size=%d rawLen=%d err=%v",
			changed, fpTrunc.Exists, fpTrunc.Size, len(rawTrunc), err)
	}

	// 4. Atomic rename with temp-file (dev, ino) capture and StatFingerprintWithHashAndIdentity verification.
	v2 := []byte(`{"greenhouse":"cedar-bench-2"}`)
	tmpPath := filepath.Join(dir, "garden-sidecar.json.tmp")
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("open tmp: %v", err)
	}
	if _, err := f.Write(v2); err != nil {
		_ = f.Close()
		t.Fatalf("write tmp: %v", err)
	}
	fiTmp, err := f.Stat()
	if err != nil {
		_ = f.Close()
		t.Fatalf("stat tmp: %v", err)
	}
	dev, ino := StatIdentity(fiTmp)
	if err := f.Close(); err != nil {
		t.Fatalf("close tmp: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatalf("rename tmp: %v", err)
	}

	changed, rawRename, fpRename, err := CheckFileChanged(path, fpTrunc)
	if err != nil || !changed || !fpRename.Exists || string(rawRename) != string(v2) {
		t.Fatalf("atomic rename check failed: changed=%t exists=%t raw=%q err=%v", changed, fpRename.Exists, string(rawRename), err)
	}

	// Exact identity matches and produces a valid fingerprint with SHA256.
	fpMatch := StatFingerprintWithHashAndIdentity(path, v2, dev, ino)
	if !fpMatch.Exists || fpMatch.SHA256 != sha256.Sum256(v2) {
		t.Fatalf("expected matching identity fingerprint, got %+v", fpMatch)
	}
	// Mismatched size must return zero (Exists == false).
	if fpBadSize := StatFingerprintWithHashAndIdentity(path, []byte("short"), dev, ino); fpBadSize.Exists {
		t.Fatalf("expected Exists==false on size mismatch, got %+v", fpBadSize)
	}
	// Mismatched (dev, ino) must return zero (Exists == false) on Unix platforms with inode identity.
	if dev != 0 || ino != 0 {
		if fpBadIno := StatFingerprintWithHashAndIdentity(path, v2, dev, ino+1); fpBadIno.Exists {
			t.Fatalf("expected Exists==false on inode mismatch, got %+v", fpBadIno)
		}
	}

	// 5. Deletion: Exists: true -> false.
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	changed, rawDel, fpDel, err := CheckFileChanged(path, fpRename)
	if err != nil || !changed || rawDel != nil || fpDel.Exists {
		t.Fatalf("delete check failed: changed=%t raw=%v exists=%t err=%v", changed, rawDel, fpDel.Exists, err)
	}
}
