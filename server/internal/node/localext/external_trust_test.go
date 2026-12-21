//go:build !windows

package localext

import (
	"os"
	"syscall"
	"testing"
)

type externalRulesFakeFileInfo struct {
	os.FileInfo
	stat syscall.Stat_t
	mode os.FileMode
}

func (i externalRulesFakeFileInfo) Sys() any          { return &i.stat }
func (i externalRulesFakeFileInfo) Mode() os.FileMode { return i.mode }
func (i externalRulesFakeFileInfo) IsDir() bool       { return i.mode.IsDir() }

func TestExternalAdapterOwnerChecks(t *testing.T) {
	// A real stat supplies the embedded FileInfo; only the UID and mode are
	// overridden, matching the node-root white-box table.
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		uid  uint32
		mode os.FileMode
		dir  bool
		want bool
	}{
		{"current owner", uint32(os.Geteuid()), 0o600, false, true},
		{"root owner", 0, 0o644, false, true},
		{"other owner", uint32(os.Geteuid()) + 10, 0o600, false, false},
		{"group writable", uint32(os.Geteuid()), 0o660, false, false},
		{"group writable ancestor", uint32(os.Geteuid()), os.ModeDir | 0o770, true, false},
		{"other writable", uint32(os.Geteuid()), 0o602, false, false},
		{"trusted temp ancestor", 0, os.ModeDir | os.ModeSticky | 0o777, true, true},
		{"unsafe ancestor", 0, os.ModeDir | 0o777, true, false},
		{"untrusted sticky ancestor", uint32(os.Geteuid()) + 10, os.ModeDir | os.ModeSticky | 0o777, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := externalRulesFakeFileInfo{FileInfo: info, stat: syscall.Stat_t{Uid: tc.uid}, mode: tc.mode}
			if got := TrustedInfo(fake, tc.dir, false); got != tc.want {
				t.Fatalf("trusted = %v, want %v", got, tc.want)
			}
		})
	}
}
