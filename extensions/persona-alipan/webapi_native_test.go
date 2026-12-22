package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newNativeTestClient builds a webClient pointed at a test server with a valid
// token file in a temp data dir.
func newNativeTestClient(t *testing.T, h http.Handler) (*app, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	dir := t.TempDir()
	store := &tokenStore{path: dir + "/official-token.json"}
	rec := &webTokenRecord{
		AccessToken:  "at-valid",
		RefreshToken: "rt-1",
		UserID:       "u1",
		Nickname:     "测试",
		DefaultDrive: "drive1",
		ExpireAt:     time.Now().Add(time.Hour),
	}
	if err := store.saveWeb(rec); err != nil {
		t.Fatal(err)
	}
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	wc.userBase = srv.URL
	wc.refreshURL = srv.URL + "/token/refresh"
	a := &app{
		cfg:     hubConfig{},
		dataDir: dir,
		audit:   newAuditLog(dir),
		web:     wc,
		now:     time.Now,
	}
	return a, srv
}

func TestNativeListAndMkdir(t *testing.T) {
	var gotListPath, gotMkdir string
	mux := http.NewServeMux()
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		b, _ := readAll(r)
		gotListPath = string(b)
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"file_id": "f1", "name": "dirA", "type": "folder"},
			{"file_id": "f2", "name": "a.txt", "type": "file", "size": 12},
		}})
	})
	mux.HandleFunc("/adrive/v2/file/createWithFolders", func(w http.ResponseWriter, r *http.Request) {
		b, _ := readAll(r)
		gotMkdir = string(b)
		_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "newid", "file_name": "x", "type": "folder"})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	out, err := a.nativeList(context.Background(), toolArgs{Path: "/"})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["file_count"] != 1 || m["dir_count"] != 1 {
		t.Fatalf("counts %+v", m)
	}
	if !strings.Contains(gotListPath, `"parent_file_id":"root"`) {
		t.Fatalf("list body missing root: %s", gotListPath)
	}

	mk, err := a.nativeMkdir(context.Background(), toolArgs{Path: "/newdir"})
	if err != nil {
		t.Fatal(err)
	}
	if mk.(map[string]any)["file_id"] != "newid" {
		t.Fatalf("mkdir = %+v", mk)
	}
	if !strings.Contains(gotMkdir, `"name":"newdir"`) {
		t.Fatalf("mkdir body = %s", gotMkdir)
	}
}

func TestNativeShareCreateCodeNotAudited(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"file_id": "fld1", "name": "folder", "type": "folder"},
		}})
	})
	mux.HandleFunc("/adrive/v2/share_link/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"share_id": "s1", "share_url": "https://www.aliyundrive.com/s/abc",
			"share_pwd": "9k2p",
		})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	raw, _ := json.Marshal(toolArgs{Path: "/folder", Password: "9k2p"})
	text, err := a.callTool(context.Background(), "personaalipan_share_create", raw, false)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	if m["code"] != "9k2p" || m["url"] != "https://www.alipan.com/s/abc" {
		t.Fatalf("share out = %+v", m)
	}
	recs := a.audit.tail(1)
	if len(recs) != 1 {
		t.Fatalf("audit n=%d", len(recs))
	}
	if strings.Contains(strings.Join(recs[0].Argv, " "), "9k2p") {
		t.Fatalf("audit leaked code: %v", recs[0].Argv)
	}
}

func TestNativeShareList(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/adrive/v3/share_link/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"share_id": "s1", "share_url": "https://www.aliyundrive.com/s/x", "share_pwd": "wxyz",
				"share_name": "pkg", "expiration": "", "status": "enabled"},
		}})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()
	out, err := a.nativeShareList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["count"] != 1 {
		t.Fatalf("list = %+v", m)
	}
	shares := m["shares"].([]shareRecord)
	if shares[0].URL != "https://www.alipan.com/s/x" || shares[0].Code != "wxyz" {
		t.Fatalf("row=%+v", shares[0])
	}
}

func TestTokenRefreshOnExpiry(t *testing.T) {
	var refreshed bool
	mux := http.NewServeMux()
	mux.HandleFunc("/token/refresh", func(w http.ResponseWriter, r *http.Request) {
		refreshed = true
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 3600,
			"user_id": "u1", "nick_name": "测试",
		})
	})
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at-new" {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "AccessTokenExpired", "message": "expired"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"user_id": "u1", "nick_name": "测试"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	store := &tokenStore{path: dir + "/t.json"}
	old := &webTokenRecord{AccessToken: "at-old", RefreshToken: "rt-1", ExpireAt: time.Now().Add(-time.Hour)}
	if err := store.saveWeb(old); err != nil {
		t.Fatal(err)
	}
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	wc.userBase = srv.URL
	wc.refreshURL = srv.URL + "/token/refresh"
	u, err := wc.getUserInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.NickName != "测试" || !refreshed {
		t.Fatalf("u=%+v refreshed=%v", u, refreshed)
	}
}

func readAll(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			break
		}
	}
	return buf, nil
}

func TestIsShareClientGate(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want bool
	}{
		{"live chinese gate", `alipan api Forbidden: {"code":"Forbidden","display_message":"请升级至最新版本使用此功能"}`, true},
		{"generic forbidden without version", `{"code":"Forbidden","message":"Forbidden"}`, false},
		{"other business error", `alipan api InvalidParameter: bad file id`, false},
	}
	for _, tc := range cases {
		if got := isShareClientGate(tc.msg); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

// TestShareCreateUsesResourceDrive pins the 2026-12-18 live root cause:
// default_drive_id is the backup drive, where share_link/create is gated 403;
// the resource drive (resource_drive_id from user host) accepts shares.
func TestShareCreateUsesResourceDrive(t *testing.T) {
	var createBody map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_id": "u1", "default_drive_id": "backup-drive",
			"backup_drive_id": "backup-drive", "resource_drive_id": "resource-drive",
		})
	})
	mux.HandleFunc("/adrive/v3/file/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"file_id": "fld1", "name": "folder", "type": "folder"},
		}})
	})
	mux.HandleFunc("/adrive/v2/share_link/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&createBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"share_id": "s1", "share_url": "https://www.alipan.com/s/abc", "share_pwd": "9k2p",
		})
	})
	a, srv := newNativeTestClient(t, mux)
	defer srv.Close()

	raw, _ := json.Marshal(toolArgs{Path: "/folder", Password: "9k2p"})
	text, err := a.callTool(context.Background(), "personaalipan_share_create", raw, false)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	if m["ok"] != true {
		t.Fatalf("share failed: %s", text)
	}
	if got := createBody["drive_id"]; got != "resource-drive" {
		t.Fatalf("create drive_id=%v want resource-drive; body=%v", got, createBody)
	}
	// The discovered resource drive must be persisted for later calls.
	rec, err := a.web.store.loadWeb()
	if err != nil {
		t.Fatal(err)
	}
	if rec.ResourceDrive != "resource-drive" {
		t.Fatalf("persisted ResourceDrive=%q", rec.ResourceDrive)
	}
}

func TestWorkDriveFallsBackToDefault(t *testing.T) {
	rec := &webTokenRecord{DefaultDrive: "d1"}
	if got := rec.workDrive(); got != "d1" {
		t.Fatalf("workDrive=%q want d1", got)
	}
	rec.ResourceDrive = "d2"
	if got := rec.workDrive(); got != "d2" {
		t.Fatalf("workDrive=%q want d2", got)
	}
}
