package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedactOutputRemovesTokensAndCodes(t *testing.T) {
	in := "accessToken: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abcdefghijklmnop\n" +
		"Authorization: Bearer abcdef1234567890ABCDEF\n" +
		"链接：https://www.alipan.com/s/abc 提取码：wxyz\n"
	out := redactOutput(in)
	if strings.Contains(out, "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9") {
		t.Fatal("jwt token leaked")
	}
	if strings.Contains(out, "abcdef1234567890ABCDEF") {
		t.Fatal("bearer token leaked")
	}
	if strings.Contains(out, "wxyz") {
		t.Fatal("share code leaked into redacted output")
	}
	if !strings.Contains(out, "https://www.alipan.com/s/abc") {
		t.Fatal("share URL should remain")
	}
}

func TestAuditNeverStoresCodeOrToken(t *testing.T) {
	dir := t.TempDir()
	a := newAuditLog(dir)
	a.append(auditEntry{
		Time: nowRFC3339(), Tool: "personaalipan_share_create",
		Target: "/secret-folder", OK: true,
	})
	raw, err := os.ReadFile(filepath.Join(dir, "audit", "persona-alipan.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "wxyz") {
		t.Fatal("audit file must not contain share code")
	}
	recs := a.tail(10)
	if len(recs) != 1 || recs[0].Tool != "personaalipan_share_create" {
		t.Fatalf("tail = %+v", recs)
	}
}

func TestConfigDirPermissions(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "aliyunpan_config.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := lockConfigDir(cfg); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(cfg); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %v err=%v", fi.Mode().Perm(), err)
	}
	fi, err := os.Stat(filepath.Join(cfg, "aliyunpan_config.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %v err=%v", fi.Mode().Perm(), err)
	}
}

func TestValidateRemotePath(t *testing.T) {
	if err := validateRemotePath("/a/b"); err != nil {
		t.Fatalf("absolute path rejected: %v", err)
	}
	if err := validateRemotePath("/../etc"); err == nil {
		t.Fatal("path with .. must be rejected")
	}
	if err := validateRemotePath("/a\n; rm"); err == nil {
		t.Fatal("newline path must be rejected")
	}
}
