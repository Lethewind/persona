package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseOpenToken(t *testing.T) {
	raw := []byte(`{"access_token":"at","refresh_token":"rt","expires_in":7200,
		"token_type":"Bearer","user_id":"u1","default_drive_id":"d1","nick_name":"n"}`)
	rec, err := parseOpenToken(raw, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "at" || rec.RefreshToken != "rt" || rec.DriveID != "d1" {
		t.Fatalf("rec=%+v", rec)
	}
	if !rec.valid() {
		t.Fatal("fresh token must be valid")
	}

	bad := []byte(`{"code":"InvalidGrant","message":"bad"}`)
	if _, err := parseOpenToken(bad, time.Now()); err == nil {
		t.Fatal("expected error for token without access_token")
	}
}

func TestOpenCreateShareContract(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "open-at", "refresh_token": "open-rt", "expires_in": 3600,
		})
	})
	mux.HandleFunc("/adrive/v1.0/openFile/createShare", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"share_id": "sid1", "share_url": "https://www.alipan.com/s/sid1",
			"share_pwd": "ab12", "expiration": "", "status": "enabled",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "open-at", ExpireAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL

	got, err := c.createShare(context.Background(), "drive1", []string{"f1"}, "ab12")
	if err != nil {
		t.Fatal(err)
	}
	if got.ShareID != "sid1" || got.SharePwd != "ab12" || !strings.Contains(got.ShareURL, "alipan.com/s/sid1") {
		t.Fatalf("share=%+v", got)
	}
	if gotAuth != "Bearer open-at" {
		t.Fatalf("auth=%q", gotAuth)
	}
	if gotBody["driveId"] != "drive1" {
		t.Fatalf("driveId camelCase missing: %v", gotBody)
	}
	ids, _ := gotBody["fileIdList"].([]any)
	if len(ids) != 1 || ids[0] != "f1" {
		t.Fatalf("fileIdList=%v", gotBody["fileIdList"])
	}
	if gotBody["sharePwd"] != "ab12" || gotBody["expiration"] != "" {
		t.Fatalf("pwd/expiration wrong: %v", gotBody)
	}
}

func TestOpenAuthStartMissingCredentials(t *testing.T) {
	dir := t.TempDir()
	sess := newOpenAuthSession(newOpenClient(openCredentials{}, &tokenStore{path: filepath.Join(dir, "t.json")}), dir, time.Now)
	out, err := sess.start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != "missing_app_credentials" {
		t.Fatalf("out=%v", out)
	}
}

func TestOpenTokenStorePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "official-token.json")
	store := &tokenStore{path: path}
	if err := store.saveOpen(&openTokenRecord{AccessToken: "x", ExpireAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(openTokenPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%o", info.Mode().Perm())
	}
	got, err := store.loadOpen()
	if err != nil || got.AccessToken != "x" {
		t.Fatalf("load=%+v err=%v", got, err)
	}
}
