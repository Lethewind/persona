package main

import (
	"strings"
	"testing"
	"time"
)

func newTestApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	return &app{
		cfg:     hubConfig{},
		dataDir: dir,
		audit:   newAuditLog(dir),
		now:     time.Now,
	}
}

func TestDoctorLoggedOutNative(t *testing.T) {
	a := newTestApp(t)
	d := a.doctor(t.Context())
	if d["logged_in"] != false || d["state"] != "logged_out" {
		t.Fatalf("doctor = %+v", d)
	}
	if d["backend"] != "official_web_api" || d["cli_required"] != false {
		t.Fatalf("doctor backend flags = %+v", d)
	}
	if !strings.Contains(d["message"].(string), "login_start") {
		t.Fatal("login guidance missing")
	}
}

func TestToolsListContainsRequiredTools(t *testing.T) {
	names := map[string]bool{}
	for _, tl := range allTools() {
		names[tl.Name] = true
	}
	for _, want := range []string{
		"personaalipan_doctor", "personaalipan_login_start", "personaalipan_login_poll",
		"personaalipan_whoami", "personaalipan_ls", "personaalipan_mkdir",
		"personaalipan_upload", "personaalipan_share_create", "personaalipan_share_list",
	} {
		if !names[want] {
			t.Errorf("missing tool %s", want)
		}
	}
	for _, banned := range []string{"rm", "delete", "move", "rename", "overwrite"} {
		for n := range names {
			if strings.Contains(n, banned) {
				t.Errorf("v1 must not expose %s tool: %s", banned, n)
			}
		}
	}
}

func TestWriteToolsRequireCardByDefault(t *testing.T) {
	for _, n := range actionTools {
		if !isWriteTool(n.Name) {
			t.Errorf("action tool not classified write: %s", n.Name)
		}
	}
	if !isWriteTool("personaalipan_upload") || !isWriteTool("personaalipan_share_create") {
		t.Fatal("upload/share must be write tools")
	}
}
