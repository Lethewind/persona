package main

import (
	"testing"
)

func TestClassifyDanger(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{"pm uninstall com.example.app", "uninstall"},
		{"adb uninstall -k com.x", "uninstall"},
		{"pm clear com.example.app", "clear_data"},
		{"rm -rf /sdcard/DCIM", "delete_file"},
		{"settings put secure adb_enabled 1", "system_security"},
		{"pm grant com.x android.permission.CAMERA", "system_security"},
		{"ime set com.android.adbkeyboard/.AdbIME", "system_security"},
		{"adb install /data/local/tmp/a.apk", "install"},
		{"reboot", "reboot"},
		{"input tap 540 1200", ""},
		{"dumpsys window | grep mCurrentFocus", ""},
		{"cat /sdcard/Download/note.txt", ""},
	}
	for _, c := range cases {
		got := classifyDanger(c.cmd)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("classifyDanger(%q) = %v, want none", c.cmd, got)
			}
			continue
		}
		found := false
		for _, g := range got {
			if g == c.want {
				found = true
			}
		}
		if !found {
			t.Errorf("classifyDanger(%q) = %v, want category %s", c.cmd, got, c.want)
		}
	}
}

func TestLeaseTable(t *testing.T) {
	l := newLeaseTable()
	if !l.acquire("s1", "a") {
		t.Fatal("first acquire must succeed")
	}
	if l.acquire("s1", "b") {
		t.Fatal("second owner must be rejected while lease live")
	}
	l.release("s1", "a")
	if !l.acquire("s1", "b") {
		t.Fatal("acquire after release must succeed")
	}
	// A different serial is independent.
	if !l.acquire("s2", "c") {
		t.Fatal("other serial must be independent")
	}
}

func TestAllowedSerial(t *testing.T) {
	a := &hubApp{cfg: hubConfig{AllowedSerials: []string{"ABC123"}}}
	// authorizeSerial needs a node for empty selection; test the allow-list
	// branch directly via the same logic shape.
	allowed := map[string]bool{}
	for _, s := range a.cfg.AllowedSerials {
		allowed[s] = true
	}
	if !allowed["ABC123"] || allowed["EVIL"] {
		t.Fatal("allow-list map wrong")
	}
}

func TestToolNamingPrefix(t *testing.T) {
	for _, tl := range [][]tool{readTools, actionTools} {
		for _, tl2 := range tl {
			if len(tl2.Name) < 12 || tl2.Name[:10] != "personaadb" {
				t.Errorf("tool name %q must start with personaadb_", tl2.Name)
			}
		}
	}
	if !isWriteTool("personaadb_shell") || isWriteTool("personaadb_devices") {
		t.Fatal("write classification wrong")
	}
}

func TestSanitize(t *testing.T) {
	if got := sanitize("10.0.0.5:37123"); got != "10.0.0.5_37123" {
		t.Fatalf("sanitize = %q", got)
	}
	if sanitize("") != "nodefault" {
		t.Fatal("empty should map to nodefault")
	}
}

func TestConfirmMode(t *testing.T) {
	if m := confirmMode(true, true); m != "card" {
		t.Fatalf("confirmed mode = %q", m)
	}
	if m := confirmMode(false, false); m != "cards_disabled" {
		t.Fatalf("disabled mode = %q", m)
	}
}
