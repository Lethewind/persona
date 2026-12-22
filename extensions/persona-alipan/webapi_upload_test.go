package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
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

func TestUploadFileChunkedFlow(t *testing.T) {
	var putBodies []string
	var putContentTypes []string
	var completed bool
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
		var req createProofReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.PartInfoList) != 1 {
			t.Errorf("parts=%d want 1", len(req.PartInfoList))
		}
		if req.ContentHashName != "sha1" || req.PreHash == "" {
			t.Errorf("prehash/sha1 missing: %+v", req)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"file_id": "f-up", "upload_id": "u-up",
			"part_info_list": []map[string]any{{"part_number": 1, "upload_url": "http://" + r.Host + "/put/1"}},
		})
	})
	mux.HandleFunc("/put/1", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		putBodies = append(putBodies, string(b))
		// The signed OSS URL is pre-signed with an empty Content-Type; the
		// client must not send one or OSS returns SignatureDoesNotMatch.
		putContentTypes = append(putContentTypes, r.Header.Get("Content-Type"))
		w.WriteHeader(200)
	})
	mux.HandleFunc("/v2/file/complete", func(w http.ResponseWriter, r *http.Request) {
		completed = true
		_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f-up"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	store := &tokenStore{path: dir + "/t.json"}
	_ = store.saveWeb(&webTokenRecord{AccessToken: "at", RefreshToken: "rt", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour)})
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	wc.userBase = srv.URL
	wc.refreshURL = srv.URL + "/token/refresh"

	local := filepath.Join(dir, "hello.txt")
	content := []byte("hello upload")
	if err := os.WriteFile(local, content, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := wc.uploadFile(context.Background(), "d", "parent", local, "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if res.FileID != "f-up" || res.Size != int64(len(content)) || res.UploadedParts != 1 {
		t.Fatalf("res=%+v", res)
	}
	if !completed || len(putBodies) != 1 || putBodies[0] != string(content) {
		t.Fatalf("completed=%v puts=%d", completed, len(putBodies))
	}
	if len(putContentTypes) != 1 || putContentTypes[0] != "" {
		t.Fatalf("put content-type must be empty for signed OSS URL, got %q", putContentTypes)
	}
}

func TestUploadRapidDetection(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"file_id": "f-rapid", "rapid_upload": true, "rapid_upload_ok": true,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	store := &tokenStore{path: dir + "/t.json"}
	_ = store.saveWeb(&webTokenRecord{AccessToken: "at", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour)})
	wc := newWebClient(store)
	wc.apiBase = srv.URL
	local := filepath.Join(dir, "x.bin")
	_ = os.WriteFile(local, []byte("abc"), 0o600)
	res, err := wc.uploadFile(context.Background(), "d", "p", local, "x.bin")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rapid || res.FileID != "f-rapid" {
		t.Fatalf("res=%+v", res)
	}
}

func TestHashPrefixSHA1(t *testing.T) {
	h := sha1.Sum([]byte("abc"))
	want := hex.EncodeToString(h[:])
	f := strings.NewReader("abcdef")
	got, err := hashPrefixSHA1(f, 3)
	if err != nil || got != want {
		t.Fatalf("got=%q err=%v want=%s", got, err, want)
	}
}
