//go:build darwin

package larkgate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestFileInfoSysDarwinRestoresOwnerAndTimes guards the macOS regression where
// the extracted FileInfoSys stub returned the zero FileOwner (OK false) even
// after a successful stat. That made SafeLarkCLITempOutputForUID and
// SafeDownloadFilesystemTargetVisit reject existing safe output files. The
// extraction must match the former server/internal/node Darwin fileInfoSys.
func TestFileInfoSysDarwinRestoresOwnerAndTimes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "owner-meta.txt")
	if err := os.WriteFile(path, []byte("lark"), 0o600); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("unexpected stat type %T", info.Sys())
	}

	owner := FileInfoSys(info, path)
	if !owner.OK {
		t.Fatal("FileInfoSys must report OK after a successful Darwin stat")
	}
	if owner.UID != int(raw.Uid) || owner.UID != os.Geteuid() {
		t.Fatalf("UID = %d (raw %d, euid %d)", owner.UID, raw.Uid, os.Geteuid())
	}
	if owner.GID != int(raw.Gid) {
		t.Fatalf("GID = %d (raw %d)", owner.GID, raw.Gid)
	}
	if owner.Ctime.IsZero() {
		t.Fatal("Ctime must be populated from Ctimespec")
	}
	if !owner.BirthKnown || owner.Birth.IsZero() {
		t.Fatalf("Birth must be known from Birthtimespec, got known=%v time=%v", owner.BirthKnown, owner.Birth)
	}

	now := time.Now()
	for name, got := range map[string]time.Time{"Ctime": owner.Ctime, "Birth": owner.Birth} {
		if d := now.Sub(got); d > 10*time.Minute || d < -10*time.Minute {
			t.Errorf("%s %v is not within 10m of now %v", name, got, now)
		}
	}

	if got := FileChangeTime(info); got.IsZero() || !got.Equal(owner.Ctime) {
		t.Fatalf("FileChangeTime = %v, want %v", got, owner.Ctime)
	}
}

// TestFileInfoSysDarwinBadSys keeps the failure contract: a FileInfo whose Sys
// is not *syscall.Stat_t yields OK false rather than a fabricated owner.
func TestFileInfoSysDarwinBadSys(t *testing.T) {
	if got := FileInfoSys(&badSysInfo{}, ""); got.OK {
		t.Fatalf("expected OK false for non-Stat_t Sys, got %+v", got)
	}
	if got := FileChangeTime(&badSysInfo{}); !got.IsZero() {
		t.Fatalf("expected zero change time for non-Stat_t Sys, got %v", got)
	}
}

type withoutDarwinStat struct{ os.FileInfo }

func (withoutDarwinStat) Sys() any { return nil }

func TestDarwinDownloadOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attachment")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	owner := FileInfoSys(info, path)
	if !owner.OK || owner.UID != int(st.Uid) || owner.GID != int(st.Gid) ||
		!owner.Ctime.Equal(time.Unix(st.Ctimespec.Unix())) ||
		!owner.BirthKnown || !owner.Birth.Equal(time.Unix(st.Birthtimespec.Unix())) {
		t.Error("owner and timestamps must come from the supplied stat")
	}
	if !SafeLarkCLITempOutput(path) {
		t.Error("a private file and directory owned by the caller should be eligible")
	}
	if SafeLarkCLITempOutputForUID(path, os.Geteuid()+1, FileInfoSys) {
		t.Error("a different caller must not inherit the owner's access")
	}
	unknown := withoutDarwinStat{info}
	if FileInfoSys(unknown, path) != (FileOwner{}) || !FileChangeTime(unknown).IsZero() {
		t.Error("do not infer missing ownership or timestamps from the path")
	}
}
