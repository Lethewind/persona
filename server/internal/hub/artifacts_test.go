//go:build !hub_shard || hub_artifacts

package hub

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestArtifactsEndToEndServingIsolationHKDFAndHumanOnly(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
	}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})

	// Create an interactive human device token on a single-user hub (no owner_subjects yet).
	makeDevToken := func(role, kind, machineID string) (string, string) {
		t.Helper()
		raw := "jd_" + randomToken()
		id := "dev_" + randomHex(6)
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{
			ID:        id,
			Name:      "test-" + kind,
			Kind:      kind,
			Role:      role,
			MachineID: machineID,
		}, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		return raw, id
	}
	humanTok, _ := makeDevToken(roleFull, "web", "")
	nodeLinkTok, _ := makeDevToken(roleLink, "link", "box-1")
	nodeFullTok, _ := makeDevToken(roleFull, "link", "box-1")
	mgrTok, _ := makeDevToken(roleFull, "manager", "")
	asstTok, _ := makeDevToken(roleFull, "assistant", "")
	watchTok, _ := makeDevToken(roleAnswer, "watch", "")

	doReq := func(host, method, path, tok, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://"+host+path, bytes.NewReader(body))
		req.Host = host
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Origin", "https://"+host)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Build a multi-file Vite-like zip (dist/index.html, dist/assets/app.js, dist/data.json, dist/icon.svg).
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	addZip := func(name, content string) {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(content))
	}
	addZip("dist/index.html", `<!doctype html><html><body><script type="module" src="./assets/app.js"></script></body></html>`)
	addZip("dist/assets/app.js", `console.log("hello");`)
	addZip("dist/data.json", `{"ok":true}`)
	addZip("dist/icon.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	// Upload zip draft via human device.
	draftRes := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=ViteSite&network=standard", humanTok, "application/zip", zipBuf.Bytes())
	if draftRes.Code != http.StatusCreated {
		t.Fatalf("create draft: got %d body=%s", draftRes.Code, draftRes.Body.String())
	}
	var draftOut struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
			FileCount     int    `json:"file_count"`
		} `json:"draft"`
		PreviewURL string `json:"preview_url"`
	}
	if err := json.Unmarshal(draftRes.Body.Bytes(), &draftOut); err != nil {
		t.Fatalf("unmarshal draft: %v", err)
	}
	if draftOut.Draft.FileCount != 4 {
		t.Fatalf("file_count = %d, want 4", draftOut.Draft.FileCount)
	}
	if !strings.HasPrefix(draftOut.PreviewURL, "https://pages.example.com/p/") {
		t.Fatalf("preview_url = %q, must be on publishing origin /p/", draftOut.PreviewURL)
	}
	previewPath := strings.TrimPrefix(draftOut.PreviewURL, "https://pages.example.com")

	// Pre-publish preview works on publishing origin with exact frame-ancestors and sandbox CSP.
	prevResp := doReq("pages.example.com", http.MethodGet, previewPath, "", "", nil)
	if prevResp.Code != http.StatusOK {
		t.Fatalf("preview GET on publishing origin = %d body=%s", prevResp.Code, prevResp.Body.String())
	}
	if csp := prevResp.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors https://app.example.com;") || !strings.Contains(csp, "sandbox allow-scripts allow-same-origin") {
		t.Fatalf("bad preview CSP: %q", csp)
	}
	if prevResp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("preview Cache-Control = %q, want no-store", prevResp.Header().Get("Cache-Control"))
	}

	// Preview MUST NEVER be served on the App origin (Requirement A).
	prevToken := strings.Trim(strings.TrimPrefix(previewPath, "/p/"), "/")
	if bad := doReq("app.example.com", http.MethodGet, "/api/public/artifacts/preview/"+prevToken+"/", "", "", nil); bad.Code != http.StatusNotFound {
		t.Fatalf("preview on App origin = %d, want 404", bad.Code)
	}

	// Non-human credentials MUST be refused from publishing on a single-user hub (Requirement B).
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": draftOut.Draft.Revision,
		"content_sha256":    draftOut.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	for name, badTok := range map[string]string{
		"master":    h.cfg.Token,
		"node_link": nodeLinkTok,
		"node_full": nodeFullTok,
		"manager":   mgrTok,
		"assistant": asstTok,
		"watch":     watchTok,
	} {
		r := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+draftOut.Draft.DraftID+"/publish", badTok, "application/json", pubBody)
		if r.Code != http.StatusForbidden {
			t.Errorf("publish with %s credential = %d, want 403 (body=%s)", name, r.Code, r.Body.String())
		}
	}

	// Publish with human interactive device succeeds.
	pubRes := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+draftOut.Draft.DraftID+"/publish", humanTok, "application/json", pubBody)
	if pubRes.Code != http.StatusOK {
		t.Fatalf("publish = %d body=%s", pubRes.Code, pubRes.Body.String())
	}
	var pubOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			Revision   int64  `json:"revision"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(pubRes.Body.Bytes(), &pubOut); err != nil {
		t.Fatalf("unmarshal publish: %v", err)
	}
	if !strings.HasPrefix(pubOut.Artifact.URL, "https://pages.example.com/s/") || !strings.HasSuffix(pubOut.Artifact.URL, "/") {
		t.Fatalf("published URL = %q", pubOut.Artifact.URL)
	}
	sitePath := strings.TrimPrefix(pubOut.Artifact.URL, "https://pages.example.com")
	siteToken := strings.Trim(strings.TrimPrefix(sitePath, "/s/"), "/")

	// Preview token is invalidated immediately upon publish.
	if afterPubPrev := doReq("pages.example.com", http.MethodGet, previewPath, "", "", nil); afterPubPrev.Code != http.StatusNotFound {
		t.Fatalf("preview still active after publish: %d", afterPubPrev.Code)
	}

	// Serve index.html, JS module, JSON, and SVG from publishing origin; verify headers.
	for _, tc := range []struct {
		rel, ct string
	}{
		{"", "text/html; charset=utf-8"},
		{"assets/app.js", "text/javascript; charset=utf-8"},
		{"data.json", "application/json; charset=utf-8"},
		{"icon.svg", "image/svg+xml"},
	} {
		r := doReq("pages.example.com", http.MethodGet, sitePath+tc.rel, "", "", nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d", sitePath, tc.rel, r.Code)
		}
		if gotCT := r.Header().Get("Content-Type"); gotCT != tc.ct {
			t.Errorf("%s Content-Type = %q, want %q", tc.rel, gotCT, tc.ct)
		}
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s Cache-Control = %q, want no-store", tc.rel, r.Header().Get("Cache-Control"))
		}
		if r.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s missing nosniff", tc.rel)
		}
		if r.Header().Get("Access-Control-Allow-Origin") != "*" || r.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" {
			t.Errorf("%s CORS/CORP headers missing for opaque sandbox module loading", tc.rel)
		}
		if csp := r.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox allow-scripts allow-same-origin") {
			t.Errorf("%s bad CSP: %q", tc.rel, csp)
		}
	}

	// Host isolation: App API/Admin blocked on publishing origin; published site blocked on App origin; App /s/ preserved.
	if r := doReq("pages.example.com", http.MethodGet, "/api/v1/health", "", "", nil); r.Code != http.StatusNotFound {
		t.Fatalf("/api/v1/health on publishing origin = %d, want 404", r.Code)
	}
	if r := doReq("app.example.com", http.MethodGet, "/api/public/artifacts/site/"+siteToken+"/", "", "", nil); r.Code != http.StatusNotFound {
		t.Fatalf("site served on App origin = %d, want 404", r.Code)
	}
	if r := doReq("pages.example.com", http.MethodGet, "/robots.txt", "", "", nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "Disallow: /") {
		t.Fatalf("/robots.txt = %d %q", r.Code, r.Body.String())
	}

	// HKDF link sealing (Requirement D): raw secret.key must NOT decrypt token_sealed.
	row, err := store.GetArtifactByTokenHash(ctx, hashToken(siteToken))
	if err != nil {
		t.Fatalf("GetArtifactByTokenHash: %v", err)
	}
	rawKey, err := secretkey.ReadKey(filepath.Join(h.cfg.dir, "secret.key"))
	if err != nil {
		t.Fatalf("ReadKey: %v", err)
	}
	if _, err := secretkey.OpenWith(rawKey, row.TokenSealed); err == nil {
		t.Fatalf("raw secret.key decrypted token_sealed; must use HKDF-derived key!")
	}

	// Changing secret.key: public site keeps serving via hash, while copy-link fails cleanly.
	otherKey, _ := secretkey.Fresh()
	if err := secretkey.WriteKeys(filepath.Join(h.cfg.dir, "secret.key"), otherKey); err != nil {
		t.Fatalf("WriteKeys: %v", err)
	}
	if r := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil); r.Code != http.StatusOK {
		t.Fatalf("public site failed after key change: %d", r.Code)
	}
	if r := doReq("app.example.com", http.MethodGet, "/api/v1/artifacts/"+pubOut.Artifact.ArtifactID+"/link", humanTok, "", nil); r.Code != http.StatusConflict {
		t.Fatalf("copy link after key change = %d, want 409 (body=%s)", r.Code, r.Body.String())
	}

	// Missing secret.key: public site still serves 200 OK, copy-link fails cleanly without recreating secret.key.
	if err := os.Remove(filepath.Join(h.cfg.dir, "secret.key")); err != nil {
		t.Fatalf("Remove secret.key: %v", err)
	}
	if r := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil); r.Code != http.StatusOK {
		t.Fatalf("public site failed when secret.key missing: %d", r.Code)
	}
	if r := doReq("app.example.com", http.MethodGet, "/api/v1/artifacts/"+pubOut.Artifact.ArtifactID+"/link", humanTok, "", nil); r.Code != http.StatusConflict {
		t.Fatalf("copy link when secret.key missing = %d, want 409", r.Code)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.dir, "secret.key")); !os.IsNotExist(err) {
		t.Fatalf("opening link must not silently recreate missing secret.key")
	}
	// Restore original key for remaining checks.
	if err := secretkey.WriteKeys(filepath.Join(h.cfg.dir, "secret.key"), rawKey); err != nil {
		t.Fatalf("restore secret.key: %v", err)
	}

	// Uniform 404: unknown token vs revoked site must be byte-identical.
	unknown404 := doReq("pages.example.com", http.MethodGet, "/s/"+strings.Repeat("a", 43)+"/", "", "", nil)
	if unknown404.Code != http.StatusNotFound {
		t.Fatalf("unknown token = %d, want 404", unknown404.Code)
	}

	// Immediate revocation takes effect at once.
	delBody, _ := json.Marshal(map[string]any{"expected_revision": pubOut.Artifact.Revision})
	if r := doReq("app.example.com", http.MethodDelete, "/api/v1/artifacts/"+pubOut.Artifact.ArtifactID, humanTok, "application/json", delBody); r.Code != http.StatusOK {
		t.Fatalf("DELETE artifact = %d body=%s", r.Code, r.Body.String())
	}
	revoked404 := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil)
	if revoked404.Code != http.StatusNotFound || revoked404.Body.String() != unknown404.Body.String() {
		t.Fatalf("revoked 404 differs from unknown 404: got (%d, %q) want (%d, %q)",
			revoked404.Code, revoked404.Body.String(), unknown404.Code, unknown404.Body.String())
	}

	// Republish must also refuse non-human credentials and mint a brand-new link for human.
	repubBody, _ := json.Marshal(map[string]any{"expected_revision": pubOut.Artifact.Revision + 1, "expires_in_days": 7})
	if r := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+pubOut.Artifact.ArtifactID+"/republish", nodeFullTok, "application/json", repubBody); r.Code != http.StatusForbidden {
		t.Fatalf("republish with node credential = %d, want 403", r.Code)
	}
	repubRes := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+pubOut.Artifact.ArtifactID+"/republish", humanTok, "application/json", repubBody)
	if repubRes.Code != http.StatusOK {
		t.Fatalf("republish = %d body=%s", repubRes.Code, repubRes.Body.String())
	}
	var repubOut struct {
		Artifact struct {
			URL string `json:"url"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(repubRes.Body.Bytes(), &repubOut)
	if repubOut.Artifact.URL == pubOut.Artifact.URL {
		t.Fatalf("republish reused old revoked URL %q", repubOut.Artifact.URL)
	}
	// Old link stays 404 forever; new link serves 200 OK.
	if r := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil); r.Code != http.StatusNotFound {
		t.Fatalf("old revoked link came back: %d", r.Code)
	}
	newSitePath := strings.TrimPrefix(repubOut.Artifact.URL, "https://pages.example.com")
	if r := doReq("pages.example.com", http.MethodGet, newSitePath, "", "", nil); r.Code != http.StatusOK {
		t.Fatalf("republished link = %d, want 200", r.Code)
	}
}

func TestArtifactsHumanOnlyRefusalsAllSixActionsAndBus(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()

	// Verify NO bus RPC exists for any of the human-only actions (including permanent delete).
	for _, forbidden := range []string{
		"artifacts.publish",
		"artifacts.draft.publish",
		"artifacts.restore",
		"artifacts.republish",
		"artifacts.update",
		"artifacts.auto_update.enable",
		"artifacts.permanent_delete",
		"artifacts.delete",
	} {
		if _, exists := busMethods[forbidden]; exists {
			t.Fatalf("forbidden bus RPC %q must not exist", forbidden)
		}
	}

	h.cfg.Security.AllowReadOnlySessions = true
	makeDevToken := func(role, kind, machineID string) (string, string) {
		t.Helper()
		raw := "jd_" + randomToken()
		id := "dev_" + randomHex(6)
		dt := db.DeviceToken{
			ID:        id,
			Name:      "test-" + kind,
			Kind:      kind,
			Role:      role,
			MachineID: machineID,
		}
		if role == roleReadOnly {
			exp := time.Now().UTC().Add(time.Hour)
			dt.ExpiresAt = &exp
		}
		if err := store.CreateDeviceToken(ctx, dt, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		return raw, id
	}
	humanTok, _ := makeDevToken(roleFull, "web", "")
	nonHuman := map[string]string{
		"master":    h.cfg.Token,
		"node_link": func() string { tok, _ := makeDevToken(roleLink, "link", "box-1"); return tok }(),
		"node_full": func() string { tok, _ := makeDevToken(roleFull, "link", "box-1"); return tok }(),
		"node_web":  func() string { tok, _ := makeDevToken(roleFull, "web", "box-1"); return tok }(),
		"manager":   func() string { tok, _ := makeDevToken(roleFull, "manager", ""); return tok }(),
		"assistant": func() string { tok, _ := makeDevToken(roleFull, "assistant", ""); return tok }(),
		"extension": func() string { tok, _ := makeDevToken(roleFull, "extension", ""); return tok }(),
		"watch":     func() string { tok, _ := makeDevToken(roleAnswer, "watch", ""); return tok }(),
		"scoped":    func() string { tok, _ := makeDevToken(roleScoped, "web", ""); return tok }(),
		"readonly":  func() string { tok, _ := makeDevToken(roleReadOnly, "readonly", ""); return tok }(),
	}

	doReq := func(method, path, tok, ct string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://app.example.com"+path, bytes.NewReader(body))
		req.Host = "app.example.com"
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Create a draft via manager bus RPC with auto_update opt-in allowed, then test publish + all 6 actions.
	htmlBytes := []byte("<!doctype html><html><body>v1</body></html>")
	sum := sha256.Sum256(htmlBytes)
	shaHex := hex.EncodeToString(sum[:])
	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
	if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
		SHA256: shaHex, TotalBytes: int64(len(htmlBytes)), Offset: 0, Data: htmlBytes, Done: true,
	}); err != nil {
		t.Fatalf("busArtifactsBlobPut: %v", err)
	}
	sub, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID:            "mac-1",
		ConversationID:       "conv-human-only",
		Interactive:          true,
		AllowAutoUpdateOptIn: true,
		Title:                "Test Site",
		NetworkLevel:         artifactNetStandard,
		Files: []assistantwire.ArtifactFileEntry{
			{Path: "index.html", SHA256: shaHex, SizeBytes: int64(len(htmlBytes)), ContentType: "text/html; charset=utf-8"},
		},
	})
	if err != nil || sub.Status != assistantwire.ArtifactSubmitPendingConfirmation {
		t.Fatalf("busArtifactsDraftSubmit = %+v err=%v", sub, err)
	}

	// Action 1: publish draft refused for all non-human credentials.
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": sub.Revision,
		"content_sha256":    sub.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
		"auto_update":       true,
	})
	for name, tok := range nonHuman {
		if r := doReq(http.MethodPost, "/api/v1/artifact-drafts/"+string(sub.DraftID)+"/publish", tok, "application/json", pubBody); r.Code != http.StatusForbidden {
			t.Errorf("publish by %s = %d, want 403", name, r.Code)
		}
	}

	// Human publishes v1, then auto-updates v2 via manager so restore has a target.
	pubRes := doReq(http.MethodPost, "/api/v1/artifact-drafts/"+string(sub.DraftID)+"/publish", humanTok, "application/json", pubBody)
	if pubRes.Code != http.StatusOK {
		t.Fatalf("human publish = %d %s", pubRes.Code, pubRes.Body.String())
	}
	var pubOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			Revision   int64  `json:"revision"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(pubRes.Body.Bytes(), &pubOut)
	artID := pubOut.Artifact.ArtifactID

	htmlV2 := []byte("<!doctype html><html><body>v2</body></html>")
	sum2 := sha256.Sum256(htmlV2)
	sha2 := hex.EncodeToString(sum2[:])
	_, _ = h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
		SHA256: sha2, TotalBytes: int64(len(htmlV2)), Offset: 0, Data: htmlV2, Done: true,
	})
	au, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID:        "mac-1",
		ConversationID:   "conv-human-only",
		Interactive:      true,
		TargetArtifactID: assistantwire.ArtifactID(artID),
		Title:            "Test Site",
		Files:            []assistantwire.ArtifactFileEntry{{Path: "index.html", SHA256: sha2, SizeBytes: int64(len(htmlV2)), ContentType: "text/html; charset=utf-8"}},
	})
	if err != nil || au.Status != assistantwire.ArtifactSubmitAutoUpdated || au.Version != 2 {
		t.Fatalf("auto-update v2 = %+v err=%v", au, err)
	}
	rev := pubOut.Artifact.Revision + 1

	// Actions 2..6: restore, republish, turn auto-update on, widen network, enable downloads.
	restoreBody, _ := json.Marshal(map[string]any{"version": 1, "expected_revision": rev})
	repubBody, _ := json.Marshal(map[string]any{"expected_revision": rev, "expires_in_days": 7})
	autoOnBody, _ := json.Marshal(map[string]any{"expected_revision": rev, "auto_update_enabled": true})
	widenNetBody, _ := json.Marshal(map[string]any{"expected_revision": rev, "network_level": "open"})
	enableDLBody, _ := json.Marshal(map[string]any{"expected_revision": rev, "allow_downloads": true})
	permDelBody, _ := json.Marshal(map[string]any{"expected_revision": rev})

	for name, tok := range nonHuman {
		for action, tc := range map[string]struct {
			method, path string
			body         []byte
		}{
			"restore":          {http.MethodPost, "/api/v1/artifacts/" + artID + "/restore", restoreBody},
			"republish":        {http.MethodPost, "/api/v1/artifacts/" + artID + "/republish", repubBody},
			"auto_update_on":   {http.MethodPatch, "/api/v1/artifacts/" + artID, autoOnBody},
			"widen_network":    {http.MethodPatch, "/api/v1/artifacts/" + artID, widenNetBody},
			"enable_download":  {http.MethodPatch, "/api/v1/artifacts/" + artID, enableDLBody},
			"permanent_delete": {http.MethodPost, "/api/v1/artifacts/" + artID + "/permanent-delete", permDelBody},
		} {
			if r := doReq(tc.method, tc.path, tok, "application/json", tc.body); r.Code != http.StatusForbidden {
				t.Errorf("%s by %s = %d, want 403", action, name, r.Code)
			}
		}
	}
}

func TestArtifactsInteractionResolveAutoUpdateBoundariesAndCrossOwner(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()

	// Set up registered hub with Owner A and Owner B.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatal(err)
	}
	makeEnrolled := func(sub string) (string, string) {
		raw := "jd_" + randomToken()
		id := "dev_" + randomHex(6)
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "phone", Kind: "ios", Role: roleFull}, hashToken(raw)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnrollOwner(ctx, issuer, id, sub, "admin-1", "enroll", 0); err != nil {
			t.Fatal(err)
		}
		return raw, id
	}
	tokA, _ := makeEnrolled(subA.Subject)
	tokB, _ := makeEnrolled(subB.Subject)
	watchRaw := artifactTestDevice(t, store, db.DeviceToken{Name: "watch", Kind: "watch", Role: roleAnswer})

	// Bind assistant manager to Owner A.
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "assistant"}, hashToken("asst-bus-tok-"+randomHex(4))); err != nil {
		t.Fatalf("SaveBusIdentity: %v", err)
	}
	if _, err := store.BindManagerOwner(ctx, issuer, assistantwire.AssistantID, subA.Subject, "admin-1", "bind", 0); err != nil {
		t.Fatalf("BindManagerOwner: %v", err)
	}

	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
	uploadHTML := func(content string) assistantwire.ArtifactFileEntry {
		b := []byte(content)
		s := sha256.Sum256(b)
		hHex := hex.EncodeToString(s[:])
		if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
			SHA256: hHex, TotalBytes: int64(len(b)), Offset: 0, Data: b, Done: true,
		}); err != nil {
			t.Fatalf("blobPut: %v", err)
		}
		return assistantwire.ArtifactFileEntry{Path: "index.html", SHA256: hHex, SizeBytes: int64(len(b)), ContentType: "text/html; charset=utf-8"}
	}

	// Submit draft via bus and bind an iPhone-compatible IxQuestion interaction card.
	f1 := uploadHTML("<!doctype html><html><body>Hello Phone</body></html>")
	sub, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID:            "mac-1",
		ConversationID:       "conv-a",
		Interactive:          true,
		AllowAutoUpdateOptIn: true,
		Title:                "Phone Confirm Test",
		Files:                []assistantwire.ArtifactFileEntry{f1},
	})
	if err != nil || sub.Status != assistantwire.ArtifactSubmitPendingConfirmation {
		t.Fatalf("draft submit: %+v err=%v", sub, err)
	}
	const ixID = "ix_webpub_1"
	const qText = "Publish Phone Confirm Test? [Open preview](https://pages.example.com/p/test/)"
	const optPub = "Publish"
	const optAuto = "Publish and auto-update later edits from this conversation"
	const optNo = "Don't publish"
	if _, err := h.busArtifactsDraftBindCard(ctx, mgrConn, assistantwire.ArtifactDraftBindCardParams{
		DraftID:          sub.DraftID,
		ExpectedRevision: sub.Revision,
		InteractionID:    ixID,
		QuestionText:     qText,
		PublishLabel:     optPub,
		PublishAutoLabel: optAuto,
		DeclineLabel:     optNo,
	}); err != nil {
		t.Fatalf("bind card: %v", err)
	}

	resolveCard := func(tok string, res proto.Resolution) *httptest.ResponseRecorder {
		body, _ := json.Marshal(res)
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/interactions/"+ixID+"/resolve", bytes.NewReader(body))
		req.Host = "app.example.com"
		req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Watch, master token, and Owner B MUST be refused from confirming Owner A's card.
	for name, badTok := range map[string]string{"watch": watchRaw, "master": h.cfg.Token, "owner_b": tokB} {
		r := resolveCard(badTok, proto.Resolution{Answers: map[string]string{qText: optAuto}})
		if r.Code != http.StatusForbidden {
			t.Errorf("resolve card by %s = %d, want 403 (body=%s)", name, r.Code, r.Body.String())
		}
	}

	// Owner A approves via the standard IxQuestion resolution payload (same payload iOS sends).
	okRes := resolveCard(tokA, proto.Resolution{Answers: map[string]string{qText: optAuto}})
	if okRes.Code != http.StatusOK {
		t.Fatalf("owner A resolve card = %d body=%s", okRes.Code, okRes.Body.String())
	}
	var resolvedOut struct {
		Status     string `json:"status"`
		ArtifactID string `json:"artifact_id"`
		AutoUpdate bool   `json:"auto_update"`
		URL        string `json:"url"`
	}
	_ = json.Unmarshal(okRes.Body.Bytes(), &resolvedOut)
	if resolvedOut.Status != "published" || !resolvedOut.AutoUpdate || !strings.HasPrefix(resolvedOut.URL, "https://pages.example.com/s/") {
		t.Fatalf("unexpected resolve response: %+v", resolvedOut)
	}

	// Cross-owner isolation: Owner B cannot read or mutate Owner A's artifact.
	reqB := httptest.NewRequest(http.MethodGet, "https://app.example.com/api/v1/artifacts/"+resolvedOut.ArtifactID, nil)
	reqB.Host = "app.example.com"
	reqB.Header = http.Header{"Authorization": {"Bearer " + tokB}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	wb := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(wb, reqB)
	if wb.Code != http.StatusNotFound {
		t.Fatalf("Owner B GET Owner A artifact = %d, want 404", wb.Code)
	}

	// Auto-update boundary fallbacks via bus draft.submit:
	f2 := uploadHTML("<!doctype html><html><body>Updated</body></html>")
	fSecret := uploadHTML("<!doctype html><html><body>ghp_1234567890abcdef1234567890abcdef1234</body></html>")

	for _, tc := range []struct {
		name       string
		params     assistantwire.ArtifactDraftSubmitParams
		wantReason string
	}{
		{
			name: "different_conversation",
			params: assistantwire.ArtifactDraftSubmitParams{
				MachineID: "mac-1", ConversationID: "conv-other", Interactive: true,
				TargetArtifactID: assistantwire.ArtifactID(resolvedOut.ArtifactID), Title: "Phone Confirm Test", Files: []assistantwire.ArtifactFileEntry{f2},
			},
			wantReason: "conversation_changed",
		},
		{
			name: "unattended_routine",
			params: assistantwire.ArtifactDraftSubmitParams{
				MachineID: "mac-1", ConversationID: "conv-a", Interactive: false, AllowAutoUpdateOptIn: true,
				TargetArtifactID: assistantwire.ArtifactID(resolvedOut.ArtifactID), Title: "Phone Confirm Test", Files: []assistantwire.ArtifactFileEntry{f2},
			},
			wantReason: "unattended_caller",
		},
		{
			name: "network_widening",
			params: assistantwire.ArtifactDraftSubmitParams{
				MachineID: "mac-1", ConversationID: "conv-a", Interactive: true,
				TargetArtifactID: assistantwire.ArtifactID(resolvedOut.ArtifactID), Title: "Phone Confirm Test", NetworkLevel: artifactNetOpen, Files: []assistantwire.ArtifactFileEntry{f2},
			},
			wantReason: "network_escalated",
		},
		{
			name: "downloads_escalation",
			params: assistantwire.ArtifactDraftSubmitParams{
				MachineID: "mac-1", ConversationID: "conv-a", Interactive: true,
				TargetArtifactID: assistantwire.ArtifactID(resolvedOut.ArtifactID), Title: "Phone Confirm Test", DownloadsPolicy: assistantwire.ArtifactDownloadsAllow, Files: []assistantwire.ArtifactFileEntry{f2},
			},
			wantReason: "downloads_escalated",
		},
		{
			name: "secret_hit",
			params: assistantwire.ArtifactDraftSubmitParams{
				MachineID: "mac-1", ConversationID: "conv-a", Interactive: true,
				TargetArtifactID: assistantwire.ArtifactID(resolvedOut.ArtifactID), Title: "Phone Confirm Test", Files: []assistantwire.ArtifactFileEntry{fSecret},
			},
			wantReason: "secret_warning",
		},
	} {
		out, err := h.busArtifactsDraftSubmit(ctx, mgrConn, tc.params)
		if err != nil {
			t.Fatalf("%s: unexpected err=%v", tc.name, err)
		}
		if out.Status != assistantwire.ArtifactSubmitPendingConfirmation || out.FallbackReason != tc.wantReason {
			t.Errorf("%s: got status=%q reason=%q, want pending_confirmation/%q", tc.name, out.Status, out.FallbackReason, tc.wantReason)
		}
		if tc.name == "unattended_routine" && out.AllowAutoUpdateOptIn {
			t.Errorf("unattended routine must have allow_auto_update_opt_in=false")
		}
	}
}

func TestArtifactsAdminTokenlessPauseForceOfflineAndLogMasking(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})

	// Seed admin password & log in over TLS to obtain real __Host-persona_admin cookie + CSRF token.
	pwHash, err := hashAdminPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("hashAdminPassword: %v", err)
	}
	if _, err := store.SetAdminPassword(ctx, pwHash, false); err != nil {
		t.Fatalf("SetAdminPassword: %v", err)
	}
	loginReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/admin/login",
		strings.NewReader(`{"password":"correct-horse-battery-staple"}`))
	loginReq.RemoteAddr = "127.0.0.1:12345"
	loginReq.TLS = &tls.ConnectionState{HandshakeComplete: true}
	loginReq.Host = "app.example.com"
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "https://app.example.com")
	loginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(sw, loginReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("admin login = %d %s", sw.Code, sw.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range sw.Result().Cookies() {
		if c.Name == "__Host-persona_admin" {
			adminCookie = c
		}
	}
	var loginOut struct {
		CSRF string `json:"csrf"`
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &loginOut)
	if adminCookie == nil || loginOut.CSRF == "" {
		t.Fatalf("missing __Host-persona_admin cookie or CSRF token (cookies=%+v body=%s)", sw.Result().Cookies(), sw.Body.String())
	}

	// Publish one site as human owner.
	humanTok := artifactTestDevice(t, store, db.DeviceToken{Name: "web", Kind: "web", Role: roleFull})
	draftReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts?title=SecretLinkSite", strings.NewReader("<!doctype html><html><body>Live</body></html>"))
	draftReq.Host = "app.example.com"
	draftReq.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"text/html"}}
	dw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(dw, draftReq)
	if dw.Code != http.StatusCreated {
		t.Fatalf("draft = %d %s", dw.Code, dw.Body.String())
	}
	var dOut struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
		} `json:"draft"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &dOut)
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": dOut.Draft.Revision,
		"content_sha256":    dOut.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	pubReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+dOut.Draft.DraftID+"/publish", bytes.NewReader(pubBody))
	pubReq.Host = "app.example.com"
	pubReq.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	pw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(pw, pubReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", pw.Code, pw.Body.String())
	}
	var pOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pOut)
	sitePath := strings.TrimPrefix(pOut.Artifact.URL, "https://pages.example.com")
	rawTok := strings.Trim(strings.TrimPrefix(sitePath, "/s/"), "/")

	// Verify log and route masking hides capability tokens while preserving App /s/<mid>/<sid>.
	for _, p := range []string{
		"/s/" + rawTok + "/index.html",
		"/p/" + rawTok + "/",
		publicArtifactSitePrefix + rawTok + "/index.html",
		publicArtifactPreviewPrefix + rawTok + "/",
	} {
		if strings.Contains(loggedPath(p), rawTok) || strings.Contains(routeOf(httptest.NewRequest("GET", p, nil)), rawTok) {
			t.Fatalf("path %q leaked capability token in logs/routeOf", p)
		}
	}
	if got := loggedPath("/s/mac-1/sess-1"); got != "/s/mac-1/sess-1" {
		t.Fatalf("App deep link /s/mac-1/sess-1 was altered to %q", got)
	}

	// Trailing-slash 307 redirect happens before DB lookup for unknown well-formed tokens (no existence oracle).
	unknownTok, _, _ := newArtifactToken()
	redirReq := httptest.NewRequest(http.MethodGet, "https://pages.example.com/s/"+unknownTok, nil)
	redirReq.Host = "pages.example.com"
	rw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(rw, redirReq)
	if rw.Code != http.StatusTemporaryRedirect || rw.Header().Get("Location") != "/s/"+unknownTok+"/" || rw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("no-slash redirect = %d loc=%q cc=%q", rw.Code, rw.Header().Get("Location"), rw.Header().Get("Cache-Control"))
	}

	adminReq := func(method, path, body, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://app.example.com"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.TLS = &tls.ConnectionState{HandshakeComplete: true}
		req.Host = "app.example.com"
		req.AddCookie(adminCookie)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if csrf != "" {
			req.Header.Set("X-Persona-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Admin GET must NEVER expose the link, raw token, token_hash, or token_sealed.
	listW := adminReq(http.MethodGet, "/api/v1/admin/artifacts", "", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("admin list = %d %s", listW.Code, listW.Body.String())
	}
	listBody := listW.Body.String()
	for _, secret := range []string{rawTok, hashToken(rawTok), "token_hash", "token_sealed", pOut.Artifact.URL} {
		if strings.Contains(listBody, secret) {
			t.Fatalf("admin inventory leaked %q in %s", secret, listBody)
		}
	}

	// Missing CSRF on pause write must be rejected 403.
	if w := adminReq(http.MethodPut, "/api/v1/admin/artifacts/pause", `{"paused":true,"reason":"test"}`, ""); w.Code != http.StatusForbidden {
		t.Fatalf("pause without CSRF = %d, want 403", w.Code)
	}

	// Global pause takes effect immediately with uniform 404.
	if w := adminReq(http.MethodPut, "/api/v1/admin/artifacts/pause", `{"paused":true,"reason":"incident"}`, loginOut.CSRF); w.Code != http.StatusOK {
		t.Fatalf("admin pause = %d %s", w.Code, w.Body.String())
	}
	getPublic := func(p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://pages.example.com"+p, nil)
		req.Host = "pages.example.com"
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}
	pausedW := getPublic(sitePath)
	unknownW := getPublic("/s/" + unknownTok + "/")
	if pausedW.Code != http.StatusNotFound || pausedW.Body.String() != unknownW.Body.String() {
		t.Fatalf("paused response (%d, %q) != unknown 404 (%d, %q)", pausedW.Code, pausedW.Body.String(), unknownW.Code, unknownW.Body.String())
	}

	// Resume immediately restores 200 OK.
	if w := adminReq(http.MethodPut, "/api/v1/admin/artifacts/pause", `{"paused":false,"reason":"clear"}`, loginOut.CSRF); w.Code != http.StatusOK {
		t.Fatalf("admin resume = %d %s", w.Code, w.Body.String())
	}
	if w := getPublic(sitePath); w.Code != http.StatusOK {
		t.Fatalf("after resume = %d, want 200", w.Code)
	}

	// Force-offline requires a non-empty reason and revokes immediately.
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+pOut.Artifact.ArtifactID+"/revoke", `{"reason":"  "}`, loginOut.CSRF); w.Code != http.StatusBadRequest {
		t.Fatalf("admin revoke empty reason = %d, want 400", w.Code)
	}
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+pOut.Artifact.ArtifactID+"/revoke", `{"reason":"policy"}`, loginOut.CSRF); w.Code != http.StatusOK {
		t.Fatalf("admin revoke = %d %s", w.Code, w.Body.String())
	}
	if w := getPublic(sitePath); w.Code != http.StatusNotFound {
		t.Fatalf("after admin revoke = %d, want 404", w.Code)
	}
}

func TestArtifactsQuotasAndZipBomb(t *testing.T) {
	// Zip bomb defense: highly compressible zeros exceeding max_site_bytes must be rejected.
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	f, _ := zw.Create("index.html")
	_, _ = f.Write(bytes.Repeat([]byte("A"), 256<<10))
	_ = zw.Close()

	tight := ArtifactsLimitsConfig{MaxSiteBytes: 64 << 10, MaxFileBytes: 64 << 10, MaxFilesPerSite: 10}
	if _, err := artifactrules.ExtractZip(zb.Bytes(), artifactBundleLimits(tight)); err == nil {
		t.Fatalf("expected zip bomb / oversized entry error, got nil")
	}

	// Hub-wide deduplicated quota & per-owner active quota enforced.
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	existingBytes, _, err := store.ArtifactBlobStorageStats(ctx)
	if err != nil {
		t.Fatalf("ArtifactBlobStorageStats: %v", err)
	}
	h.cfg.Artifacts = &ArtifactsConfig{
		PublicOrigin: "https://pages.example.com",
		Limits: ArtifactsLimitsConfig{
			MaxActivePerOwner: 1,
			MaxTotalHubBytes:  existingBytes + 100,
		},
	}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()

	humanTok := artifactTestDevice(t, store, db.DeviceToken{Name: "web", Kind: "web", Role: roleFull})
	postDraft := func(html string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts?title=Q", strings.NewReader(html))
		req.Host = "app.example.com"
		req.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"text/html"}}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// 60-byte HTML uploaded twice fits within 100-byte hub quota because blobs deduplicate. Blobs deduplicate across the
	// whole database, earlier runs included (go test -count=N), so each run's bodies are its own: a body an earlier run
	// stored would already count in existingBytes and cost nothing here.
	html60 := "<!doctype html><html><body>" + randomHex(9) + "</body></html>"
	w1 := postDraft(html60)
	if w1.Code != http.StatusCreated {
		t.Fatalf("draft 1 = %d %s", w1.Code, w1.Body.String())
	}
	w2 := postDraft(html60)
	if w2.Code != http.StatusCreated {
		t.Fatalf("dedup draft 2 = %d %s", w2.Code, w2.Body.String())
	}
	// Distinct 60-byte HTML exceeds 100-byte hub quota -> 409 quota_exceeded.
	html60Other := "<!doctype html><html><body>" + randomHex(9) + "</body></html>"
	if w3 := postDraft(html60Other); w3.Code != http.StatusConflict {
		t.Fatalf("hub storage quota exceeded = %d, want 409 (body=%s)", w3.Code, w3.Body.String())
	}

	// Publishing draft 1 succeeds, publishing draft 2 hits max_active_per_owner=1 -> 409.
	publishDraft := func(w *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		var d struct {
			Draft struct {
				DraftID       string `json:"draft_id"`
				Revision      int64  `json:"revision"`
				ContentSHA256 string `json:"content_sha256"`
			} `json:"draft"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &d)
		body, _ := json.Marshal(map[string]any{
			"expected_revision": d.Draft.Revision,
			"content_sha256":    d.Draft.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
		})
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+d.Draft.DraftID+"/publish", bytes.NewReader(body))
		req.Host = "app.example.com"
		req.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		pw := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(pw, req)
		return pw
	}
	if p1 := publishDraft(w1); p1.Code != http.StatusOK {
		t.Fatalf("publish 1 = %d %s", p1.Code, p1.Body.String())
	}
	if p2 := publishDraft(w2); p2.Code != http.StatusConflict {
		t.Fatalf("publish 2 over max_active_per_owner = %d, want 409 (body=%s)", p2.Code, p2.Body.String())
	}
}

func TestArtifactsMemberHubForwardingAndAdmin409(t *testing.T) {
	center, centerSrv, store := newBusHub(t)
	ctx := t.Context()
	center.cfg.dir = t.TempDir()
	center.cfg.PublicURL = "https://app.example.com"
	center.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	center.public.mu.Lock()
	center.public.id = "center-hub"
	center.public.mu.Unlock()
	center.mesh.running = true
	center.mesh.group = meshGroup{Center: "center-hub", Term: 1}

	// Publish one site on center Hub.
	humanTok := artifactTestDevice(t, store, db.DeviceToken{Name: "web", Kind: "web", Role: roleFull})
	draftReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts?title=MeshSite", strings.NewReader("<!doctype html><html><body>FromCenter</body></html>"))
	draftReq.Host = "app.example.com"
	draftReq.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"text/html"}}
	dw := httptest.NewRecorder()
	centerSrv.Config.Handler.ServeHTTP(dw, draftReq)
	if dw.Code != http.StatusCreated {
		t.Fatalf("draft on center = %d %s", dw.Code, dw.Body.String())
	}
	var dOut struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
		} `json:"draft"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &dOut)
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": dOut.Draft.Revision,
		"content_sha256":    dOut.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	pubReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+dOut.Draft.DraftID+"/publish", bytes.NewReader(pubBody))
	pubReq.Host = "app.example.com"
	pubReq.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	pw := httptest.NewRecorder()
	centerSrv.Config.Handler.ServeHTTP(pw, pubReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("publish on center = %d %s", pw.Code, pw.Body.String())
	}
	var pOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			Revision   int64  `json:"revision"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pOut)
	sitePath := strings.TrimPrefix(pOut.Artifact.URL, "https://pages.example.com")

	// Set up a member hub forwarding to center.servePeerHTTP.
	member := &Hub{
		cfg: &Config{
			dir:       t.TempDir(),
			PublicURL: "https://app.example.com",
			Artifacts: &ArtifactsConfig{PublicOrigin: "https://pages.example.com"},
		},
		logger: log.New(io.Discard, "", 0),
		store:  newMeshStore(),
	}
	member.public.id = "member-hub"
	member.mesh.running = true
	member.mesh.group = meshGroup{Center: "center-hub", Term: 1}
	setAdmin(member, AdminConfig{Access: accessAny})
	link := &peerLink{H: member, HubID: "center-hub", Ctx: ctx}
	member.setupPeerHTTP(link)
	link.Proxy.Transport = registrationTransport(func(req *http.Request) (*http.Response, error) {
		rw := httptest.NewRecorder()
		center.servePeerHTTP(rw, req)
		return rw.Result(), nil
	})
	member.mesh.links = map[string]*peerLink{"center-hub": link}
	member.mesh.view.Store(&meshView{self: "member-hub", hubs: map[string]*viewHub{"center-hub": {next: "center-hub", reachable: true}}})
	memberHandler := member.routes()

	// Member hub serves published site via mesh forward to center Hub.
	mReq := httptest.NewRequest(http.MethodGet, "https://pages.example.com"+sitePath, nil)
	mReq.Host = "pages.example.com"
	mReq.RemoteAddr = "127.0.0.1:4321"
	mw := httptest.NewRecorder()
	memberHandler.ServeHTTP(mw, mReq)
	if mw.Code != http.StatusOK || !strings.Contains(mw.Body.String(), "FromCenter") {
		t.Fatalf("member forward GET = %d body=%q", mw.Code, mw.Body.String())
	}
	if mw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("member forward Cache-Control = %q, want no-store", mw.Header().Get("Cache-Control"))
	}

	// Revoke on center Hub -> member hub immediately returns 404 on the very next request (zero member cache).
	delBody, _ := json.Marshal(map[string]any{"expected_revision": pOut.Artifact.Revision})
	delReq := httptest.NewRequest(http.MethodDelete, "https://app.example.com/api/v1/artifacts/"+pOut.Artifact.ArtifactID, bytes.NewReader(delBody))
	delReq.Host = "app.example.com"
	delReq.Header = http.Header{"Authorization": {"Bearer " + humanTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	dw2 := httptest.NewRecorder()
	centerSrv.Config.Handler.ServeHTTP(dw2, delReq)
	if dw2.Code != http.StatusOK {
		t.Fatalf("revoke on center = %d %s", dw2.Code, dw2.Body.String())
	}
	mwAfter := httptest.NewRecorder()
	memberHandler.ServeHTTP(mwAfter, mReq)
	if mwAfter.Code != http.StatusNotFound {
		t.Fatalf("member forward after center revoke = %d, want 404", mwAfter.Code)
	}

	// Member hub admin artifacts endpoint returns 409 member_hub.
	adminReq := httptest.NewRequest(http.MethodGet, "https://app.example.com/api/v1/admin/artifacts", nil)
	adminReq.Host = "app.example.com"
	aw := httptest.NewRecorder()
	member.adminListArtifacts(aw, adminReq)
	if aw.Code != http.StatusConflict || !strings.Contains(aw.Body.String(), "member_hub") {
		t.Fatalf("member admin artifacts = %d body=%s, want 409 member_hub", aw.Code, aw.Body.String())
	}
	adminDelReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/admin/artifacts/"+pOut.Artifact.ArtifactID+"/permanent-delete",
		strings.NewReader(`{"expected_revision":2,"reason":"cleanup"}`))
	adminDelReq.Host = "app.example.com"
	adw := httptest.NewRecorder()
	member.adminPermanentDeleteArtifact(adw, adminDelReq)
	if adw.Code != http.StatusConflict || !strings.Contains(adw.Body.String(), "member_hub") {
		t.Fatalf("member admin permanent-delete = %d body=%s, want 409 member_hub", adw.Code, adw.Body.String())
	}
}

func TestArtifactsPermanentDeleteUniform404GCAndAudit(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})

	// Admin session for verifying admin endpoints return uniform 404 after deletion.
	pwHash, err := hashAdminPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("hashAdminPassword: %v", err)
	}
	if _, err := store.SetAdminPassword(ctx, pwHash, false); err != nil {
		t.Fatalf("SetAdminPassword: %v", err)
	}
	loginReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/admin/login",
		strings.NewReader(`{"password":"correct-horse-battery-staple"}`))
	loginReq.RemoteAddr = "127.0.0.1:12345"
	loginReq.TLS = &tls.ConnectionState{HandshakeComplete: true}
	loginReq.Host = "app.example.com"
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "https://app.example.com")
	loginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(sw, loginReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("admin login = %d %s", sw.Code, sw.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range sw.Result().Cookies() {
		if c.Name == "__Host-persona_admin" {
			adminCookie = c
		}
	}
	var loginOut struct {
		CSRF string `json:"csrf"`
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &loginOut)
	if adminCookie == nil || loginOut.CSRF == "" {
		t.Fatalf("missing admin cookie or CSRF")
	}

	humanTok := artifactTestDevice(t, store, db.DeviceToken{Name: "web", Kind: "web", Role: roleFull})

	doReq := func(host, method, path, tok, ct string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://"+host+path, bytes.NewReader(body))
		req.Host = host
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}
	adminReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.example.com"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.TLS = &tls.ConnectionState{HandshakeComplete: true}
		req.Host = "app.example.com"
		req.AddCookie(adminCookie)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-Persona-CSRF", loginOut.CSRF)
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Unique bodies so blob GC assertions are isolated from any other test.
	sharedJS := "console.log('shared-" + randomHex(8) + "');"
	exclusiveHTML := "<!doctype html><html><body>exclusive-" + randomHex(8) + "<script src='./shared.js'></script></body></html>"
	draftHTML := "<!doctype html><html><body>draft-" + randomHex(8) + "</body></html>"
	otherHTML := "<!doctype html><html><body>other-" + randomHex(8) + "<script src='./shared.js'></script></body></html>"

	shaOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	shaShared := shaOf(sharedJS)
	shaExcl := shaOf(exclusiveHTML)
	shaDraft := shaOf(draftHTML)

	createAndPublish := func(title, html, js string) (artID string, rev int64, pubURL string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"title": title,
			"files": []map[string]string{
				{"path": "index.html", "content_text": html},
				{"path": "shared.js", "content_text": js},
			},
		})
		dw := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts", humanTok, "application/json", payload)
		if dw.Code != http.StatusCreated {
			t.Fatalf("create draft %q = %d %s", title, dw.Code, dw.Body.String())
		}
		var dOut struct {
			Draft struct {
				DraftID       string `json:"draft_id"`
				Revision      int64  `json:"revision"`
				ContentSHA256 string `json:"content_sha256"`
			} `json:"draft"`
		}
		_ = json.Unmarshal(dw.Body.Bytes(), &dOut)
		pubBody, _ := json.Marshal(map[string]any{
			"expected_revision": dOut.Draft.Revision,
			"content_sha256":    dOut.Draft.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
		})
		pw := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+dOut.Draft.DraftID+"/publish", humanTok, "application/json", pubBody)
		if pw.Code != http.StatusOK {
			t.Fatalf("publish %q = %d %s", title, pw.Code, pw.Body.String())
		}
		var pOut struct {
			Artifact struct {
				ArtifactID string `json:"artifact_id"`
				Revision   int64  `json:"revision"`
				URL        string `json:"url"`
			} `json:"artifact"`
		}
		_ = json.Unmarshal(pw.Body.Bytes(), &pOut)
		return pOut.Artifact.ArtifactID, pOut.Artifact.Revision, pOut.Artifact.URL
	}

	const secretTitle = "Private Financial Model Title"
	art1ID, art1Rev, art1URL := createAndPublish(secretTitle, exclusiveHTML, sharedJS)
	art2ID, _, art2URL := createAndPublish("Surviving Site", otherHTML, sharedJS)
	_ = art2ID

	// Create a pending update draft targeting art1 (captures its preview URL).
	updDraftPayload, _ := json.Marshal(map[string]any{
		"title":              "Pending Update",
		"target_artifact_id": art1ID,
		"html":               draftHTML,
	})
	udw := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts", humanTok, "application/json", updDraftPayload)
	if udw.Code != http.StatusCreated {
		t.Fatalf("pending update draft = %d %s", udw.Code, udw.Body.String())
	}
	var updOut struct {
		Draft struct {
			DraftID string `json:"draft_id"`
		} `json:"draft"`
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(udw.Body.Bytes(), &updOut)
	draftPreviewPath := strings.TrimPrefix(updOut.PreviewURL, "https://pages.example.com")

	// Permanent delete on active page MUST fail with 409 not_revoked.
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+art1ID+"/permanent-delete", humanTok, "application/json",
		[]byte(fmt.Sprintf(`{"expected_revision":%d}`, art1Rev))); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not_revoked"`) {
		t.Fatalf("permanent-delete active = %d %s, want 409 not_revoked", w.Code, w.Body.String())
	}
	// Missing expected_revision -> 400 invalid_request.
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+art1ID+"/permanent-delete", humanTok, "application/json",
		[]byte(`{}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("permanent-delete missing rev = %d %s, want 400", w.Code, w.Body.String())
	}

	// Revoke via existing DELETE endpoint (unchanged semantics).
	revW := doReq("app.example.com", http.MethodDelete, "/api/v1/artifacts/"+art1ID, humanTok, "application/json",
		[]byte(fmt.Sprintf(`{"expected_revision":%d}`, art1Rev)))
	if revW.Code != http.StatusOK {
		t.Fatalf("revoke art1 = %d %s", revW.Code, revW.Body.String())
	}
	var revOut struct {
		Artifact struct {
			Status   string `json:"status"`
			Revision int64  `json:"revision"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(revW.Body.Bytes(), &revOut)
	if revOut.Artifact.Status != "revoked" || revOut.Artifact.Revision != art1Rev+1 {
		t.Fatalf("revoke response = %+v", revOut)
	}

	// Mint an artifact preview token while revoked (valid before permanent delete).
	prevTokW := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+art1ID+"/preview-token", humanTok, "", nil)
	if prevTokW.Code != http.StatusOK {
		t.Fatalf("mint preview token = %d %s", prevTokW.Code, prevTokW.Body.String())
	}
	var prevTokOut struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(prevTokW.Body.Bytes(), &prevTokOut)
	artPreviewPath := strings.TrimPrefix(prevTokOut.PreviewURL, "https://pages.example.com")
	if w := doReq("pages.example.com", http.MethodGet, artPreviewPath, "", "", nil); w.Code != http.StatusOK {
		t.Fatalf("revoked artifact preview before permanent delete = %d, want 200", w.Code)
	}

	// Stale revision fails with 409 revision_conflict.
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+art1ID+"/permanent-delete", humanTok, "application/json",
		[]byte(fmt.Sprintf(`{"expected_revision":%d}`, art1Rev))); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"revision_conflict"`) {
		t.Fatalf("permanent-delete stale rev = %d %s, want 409 revision_conflict", w.Code, w.Body.String())
	}

	// Permanent delete succeeds with current revision.
	permW := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+art1ID+"/permanent-delete", humanTok, "application/json",
		[]byte(fmt.Sprintf(`{"expected_revision":%d}`, revOut.Artifact.Revision)))
	if permW.Code != http.StatusOK {
		t.Fatalf("permanent-delete = %d %s", permW.Code, permW.Body.String())
	}
	var permOut struct {
		ArtifactID string `json:"artifact_id"`
		Deleted    bool   `json:"deleted"`
		AuditID    string `json:"audit_id"`
	}
	_ = json.Unmarshal(permW.Body.Bytes(), &permOut)
	if permOut.ArtifactID != art1ID || !permOut.Deleted || permOut.AuditID == "" {
		t.Fatalf("unexpected permanent-delete response: %+v", permOut)
	}

	// Verify byte-identical 404 (status, headers, and body) between deleted artifact and never-existed IDs on EVERY path.
	assertIdentical404 := func(label string, got, want *httptest.ResponseRecorder) {
		t.Helper()
		if got.Code != http.StatusNotFound || want.Code != http.StatusNotFound {
			t.Fatalf("%s: codes got=%d want=%d (gotBody=%q wantBody=%q)", label, got.Code, want.Code, got.Body.String(), want.Body.String())
		}
		if got.Body.String() != want.Body.String() {
			t.Fatalf("%s: body mismatch got=%q want=%q", label, got.Body.String(), want.Body.String())
		}
		gotHdr := got.Header().Clone()
		wantHdr := want.Header().Clone()
		gotHdr.Del("X-Request-Id")
		gotHdr.Del("X-Persona-Trace-Id")
		wantHdr.Del("X-Request-Id")
		wantHdr.Del("X-Persona-Trace-Id")
		if fmt.Sprintf("%v", gotHdr) != fmt.Sprintf("%v", wantHdr) {
			t.Fatalf("%s: header mismatch got=%v want=%v", label, gotHdr, wantHdr)
		}
	}

	neverID := "art_0000000000000000"
	neverTok, _, _ := newArtifactToken()
	art1SitePath := strings.TrimPrefix(art1URL, "https://pages.example.com")

	// Public share URL (root + subresource) & preview URLs (artifact preview + revoked draft preview).
	assertIdentical404("public_site_root",
		doReq("pages.example.com", http.MethodGet, art1SitePath, "", "", nil),
		doReq("pages.example.com", http.MethodGet, "/s/"+neverTok+"/", "", "", nil))
	assertIdentical404("public_site_asset",
		doReq("pages.example.com", http.MethodGet, art1SitePath+"shared.js", "", "", nil),
		doReq("pages.example.com", http.MethodGet, "/s/"+neverTok+"/shared.js", "", "", nil))
	assertIdentical404("artifact_preview",
		doReq("pages.example.com", http.MethodGet, artPreviewPath, "", "", nil),
		doReq("pages.example.com", http.MethodGet, "/p/"+neverTok+"/", "", "", nil))
	assertIdentical404("draft_preview",
		doReq("pages.example.com", http.MethodGet, draftPreviewPath, "", "", nil),
		doReq("pages.example.com", http.MethodGet, "/p/"+neverTok+"/", "", "", nil))

	// Owner API paths.
	for _, tc := range []struct {
		name, method, suffix, body string
	}{
		{"owner_get", http.MethodGet, "", ""},
		{"owner_link", http.MethodGet, "/link", ""},
		{"owner_versions", http.MethodGet, "/versions", ""},
		{"owner_preview_token", http.MethodPost, "/preview-token", ""},
		{"owner_patch", http.MethodPatch, "", `{"expected_revision":1,"title":"Nope"}`},
		{"owner_revoke", http.MethodDelete, "", `{"expected_revision":1}`},
		{"owner_republish", http.MethodPost, "/republish", `{"expected_revision":1,"expires_in_days":7}`},
		{"owner_restore", http.MethodPost, "/restore", `{"expected_revision":1,"version":1}`},
		{"owner_permanent_delete_again", http.MethodPost, "/permanent-delete", `{"expected_revision":1}`},
	} {
		ct := ""
		if tc.body != "" {
			ct = "application/json"
		}
		assertIdentical404(tc.name,
			doReq("app.example.com", tc.method, "/api/v1/artifacts/"+art1ID+tc.suffix, humanTok, ct, []byte(tc.body)),
			doReq("app.example.com", tc.method, "/api/v1/artifacts/"+neverID+tc.suffix, humanTok, ct, []byte(tc.body)))
	}
	// Creating a new draft targeting the deleted ID returns identical 404 as targeting a never-existed ID.
	targetDeletedDraft, _ := json.Marshal(map[string]any{"title": "T", "target_artifact_id": art1ID, "html": "<html></html>"})
	targetNeverDraft, _ := json.Marshal(map[string]any{"title": "T", "target_artifact_id": neverID, "html": "<html></html>"})
	assertIdentical404("owner_draft_target_deleted",
		doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts", humanTok, "application/json", targetDeletedDraft),
		doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts", humanTok, "application/json", targetNeverDraft))

	// Owner lists omit deleted artifact and its withdrawn pending draft.
	ownerListW := doReq("app.example.com", http.MethodGet, "/api/v1/artifacts", humanTok, "", nil)
	if ownerListW.Code != http.StatusOK || strings.Contains(ownerListW.Body.String(), art1ID) {
		t.Fatalf("owner list still contains deleted artifact: %d %s", ownerListW.Code, ownerListW.Body.String())
	}
	draftListW := doReq("app.example.com", http.MethodGet, "/api/v1/artifact-drafts", humanTok, "", nil)
	if draftListW.Code != http.StatusOK || strings.Contains(draftListW.Body.String(), updOut.Draft.DraftID) {
		t.Fatalf("draft list still contains revoked pending draft: %d %s", draftListW.Code, draftListW.Body.String())
	}

	// Admin API paths: list omits deleted artifact; revoke & permanent-delete return identical 404.
	adminListW := adminReq(http.MethodGet, "/api/v1/admin/artifacts", "")
	if adminListW.Code != http.StatusOK || strings.Contains(adminListW.Body.String(), art1ID) {
		t.Fatalf("admin list still contains deleted artifact: %d %s", adminListW.Code, adminListW.Body.String())
	}
	assertIdentical404("admin_revoke",
		adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+art1ID+"/revoke", `{"reason":"check"}`),
		adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+neverID+"/revoke", `{"reason":"check"}`))
	assertIdentical404("admin_permanent_delete",
		adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+art1ID+"/permanent-delete", `{"expected_revision":1,"reason":"check"}`),
		adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+neverID+"/permanent-delete", `{"expected_revision":1,"reason":"check"}`))

	// Audit entry contains ONLY who, when, action, artifact_id — zero title, content, file names, or URLs.
	audits, err := store.ListArtifactAudit(ctx, h.hubID(), art1ID, 10)
	if err != nil || len(audits) != 1 {
		t.Fatalf("ListArtifactAudit = %+v err=%v", audits, err)
	}
	audDump := fmt.Sprintf("%+v", audits[0])
	for _, forbidden := range []string{secretTitle, "index.html", "shared.js", art1URL, exclusiveHTML} {
		if strings.Contains(audDump, forbidden) {
			t.Fatalf("audit leaked %q in %s", forbidden, audDump)
		}
	}
	if audits[0].Action != "owner_permanent_delete" || audits[0].Reason != "" || audits[0].ArtifactID != art1ID {
		t.Fatalf("unexpected audit row: %+v", audits[0])
	}

	// Sweep reclaims exclusive blobs (from DB and disk) while preserving sharedJS for art2.
	future := time.Now().UTC().Add(2 * time.Hour)
	swept, err := store.SweepArtifactGarbage(ctx, future, future.Add(-time.Hour))
	if err != nil {
		t.Fatalf("SweepArtifactGarbage: %v", err)
	}
	for _, sha := range swept {
		h.removeArtifactBlob(sha)
	}
	if h.artifactBlobExistsOnDisk(shaExcl) || h.artifactBlobExistsOnDisk(shaDraft) {
		t.Fatalf("exclusive blobs were not removed from disk after sweep")
	}
	if !h.artifactBlobExistsOnDisk(shaShared) {
		t.Fatalf("shared blob was removed from disk while art2 still references it")
	}
	// Surviving art2 continues serving normally.
	art2Path := strings.TrimPrefix(art2URL, "https://pages.example.com")
	if w := doReq("pages.example.com", http.MethodGet, art2Path+"shared.js", "", "", nil); w.Code != http.StatusOK || w.Body.String() != sharedJS {
		t.Fatalf("surviving art2 shared.js = %d %q", w.Code, w.Body.String())
	}
}

func TestArtifactsAdminPermanentDeleteAuditAndOwnerNotification(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()
	setAdmin(h, AdminConfig{Access: accessAny})

	// Set up registered hub with Owner A and Owner B and connected WS clients.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-seed", "seed A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-seed", "seed B")
	if err != nil {
		t.Fatal(err)
	}
	makeEnrolled := func(sub string) (rawTok, credID string) {
		rawTok = "jd_" + randomToken()
		credID = "dev_" + randomHex(6)
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credID, Name: "phone", Kind: "phone", Role: roleFull}, hashToken(rawTok)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnrollOwner(ctx, issuer, credID, sub, "admin-seed", "enroll", 0); err != nil {
			t.Fatal(err)
		}
		return rawTok, credID
	}
	tokA, credA := makeEnrolled(subA.Subject)
	_, credB := makeEnrolled(subB.Subject)

	clientA := &client{device: credA, role: roleFull, out: make(chan []byte, 8)}
	clientB := &client{device: credB, role: roleFull, out: make(chan []byte, 8)}
	h.mu.Lock()
	h.clients[clientA] = struct{}{}
	h.clients[clientB] = struct{}{}
	h.mu.Unlock()
	h.onClientMessage(ctx, clientA, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-clientA.out
	h.onClientMessage(ctx, clientB, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-clientB.out

	// Admin login.
	pwHash, err := hashAdminPassword("correct-horse-battery-staple")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetAdminPassword(ctx, pwHash, false); err != nil {
		t.Fatal(err)
	}
	loginReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/admin/login",
		strings.NewReader(`{"password":"correct-horse-battery-staple"}`))
	loginReq.RemoteAddr = "127.0.0.1:12345"
	loginReq.TLS = &tls.ConnectionState{HandshakeComplete: true}
	loginReq.Host = "app.example.com"
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "https://app.example.com")
	loginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(sw, loginReq)
	var adminCookie *http.Cookie
	for _, c := range sw.Result().Cookies() {
		if c.Name == "__Host-persona_admin" {
			adminCookie = c
		}
	}
	var loginOut struct {
		CSRF string `json:"csrf"`
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &loginOut)
	if adminCookie == nil || loginOut.CSRF == "" {
		t.Fatalf("admin login failed: %d %s", sw.Code, sw.Body.String())
	}

	adminReq := func(method, path, body, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://app.example.com"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.TLS = &tls.ConnectionState{HandshakeComplete: true}
		req.Host = "app.example.com"
		req.AddCookie(adminCookie)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if csrf != "" {
			req.Header.Set("X-Persona-CSRF", csrf)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	// Owner A publishes a site.
	const pageTitle = "Owner A Launch Page"
	draftReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts?title="+strings.ReplaceAll(pageTitle, " ", "%20"),
		strings.NewReader("<!doctype html><html><body>AdminDeleteTest</body></html>"))
	draftReq.Host = "app.example.com"
	draftReq.Header = http.Header{"Authorization": {"Bearer " + tokA}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"text/html"}}
	dw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(dw, draftReq)
	if dw.Code != http.StatusCreated {
		t.Fatalf("draft = %d %s", dw.Code, dw.Body.String())
	}
	var dOut struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
		} `json:"draft"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &dOut)
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": dOut.Draft.Revision,
		"content_sha256":    dOut.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
	})
	pubReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+dOut.Draft.DraftID+"/publish", bytes.NewReader(pubBody))
	pubReq.Host = "app.example.com"
	pubReq.Header = http.Header{"Authorization": {"Bearer " + tokA}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	pw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(pw, pubReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", pw.Code, pw.Body.String())
	}
	var pOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			Revision   int64  `json:"revision"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pOut)
	artID := pOut.Artifact.ArtifactID

	// Missing CSRF -> 403; blank reason -> 400 reason_required; missing revision -> 400; active artifact -> 409 not_revoked.
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete", `{"expected_revision":1,"reason":"audit"}`, ""); w.Code != http.StatusForbidden {
		t.Fatalf("admin delete without CSRF = %d, want 403", w.Code)
	}
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete", `{"expected_revision":1,"reason":"  "}`, loginOut.CSRF); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"reason_required"`) {
		t.Fatalf("admin delete blank reason = %d %s, want 400 reason_required", w.Code, w.Body.String())
	}
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete", `{"reason":"audit"}`, loginOut.CSRF); w.Code != http.StatusBadRequest {
		t.Fatalf("admin delete missing rev = %d %s, want 400", w.Code, w.Body.String())
	}
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete", fmt.Sprintf(`{"expected_revision":%d,"reason":"audit"}`, pOut.Artifact.Revision), loginOut.CSRF); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not_revoked"`) {
		t.Fatalf("admin delete active = %d %s, want 409 not_revoked", w.Code, w.Body.String())
	}

	// Admin forces offline first and receives the new revision.
	revW := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/revoke", `{"reason":"Takedown first"}`, loginOut.CSRF)
	if revW.Code != http.StatusOK {
		t.Fatalf("admin revoke = %d %s", revW.Code, revW.Body.String())
	}
	var revResp struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(revW.Body.Bytes(), &revResp)
	if revResp.Revision != pOut.Artifact.Revision+1 {
		t.Fatalf("admin revoke revision = %d, want %d", revResp.Revision, pOut.Artifact.Revision+1)
	}

	// Stale revision fails with 409 revision_conflict.
	if w := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete",
		fmt.Sprintf(`{"expected_revision":%d,"reason":"Retention cleanup"}`, pOut.Artifact.Revision), loginOut.CSRF); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"revision_conflict"`) {
		t.Fatalf("admin delete stale rev = %d %s, want 409 revision_conflict", w.Code, w.Body.String())
	}

	// Permanent delete succeeds, writes minimal audit, and notifies ONLY Owner A.
	const delReason = "Retention cleanup after takedown"
	delW := adminReq(http.MethodPost, "/api/v1/admin/artifacts/"+artID+"/permanent-delete",
		fmt.Sprintf(`{"expected_revision":%d,"reason":%q}`, revResp.Revision, delReason), loginOut.CSRF)
	if delW.Code != http.StatusOK {
		t.Fatalf("admin permanent delete = %d %s", delW.Code, delW.Body.String())
	}
	var delResp struct {
		ArtifactID          string `json:"artifact_id"`
		Deleted             bool   `json:"deleted"`
		Reason              string `json:"reason"`
		AuditID             string `json:"audit_id"`
		NotifiedCredentials int    `json:"notified_credentials"`
	}
	_ = json.Unmarshal(delW.Body.Bytes(), &delResp)
	if delResp.ArtifactID != artID || !delResp.Deleted || delResp.Reason != delReason || delResp.AuditID == "" || delResp.NotifiedCredentials != 1 {
		t.Fatalf("unexpected admin delete response: %+v", delResp)
	}

	// Owner A receives targeted notification; Owner B receives nothing.
	select {
	case raw := <-clientA.out:
		msg := string(raw)
		if !strings.Contains(msg, "artifact_deleted_by_admin") || !strings.Contains(msg, artID) || !strings.Contains(msg, delReason) || !strings.Contains(msg, pageTitle) {
			t.Fatalf("unexpected Owner A notification: %s", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("Owner A did not receive admin permanent-delete notification")
	}
	select {
	case leaked := <-clientB.out:
		t.Fatalf("Owner B must NOT receive Owner A's admin delete notification: %s", leaked)
	default:
	}

	// Verify audit row contains only who, when, action, artifact_id, reason — no title/content/files/URL.
	audits, err := store.ListArtifactAudit(ctx, issuer, artID, 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("ListArtifactAudit = %+v err=%v", audits, err)
	}
	latest := audits[0]
	if latest.Action != "admin_permanent_delete" || latest.ArtifactID != artID || latest.Reason != delReason || latest.Administrator == "" {
		t.Fatalf("unexpected admin audit entry: %+v", latest)
	}
	dump := fmt.Sprintf("%+v", latest)
	for _, forbidden := range []string{pageTitle, "index.html", "AdminDeleteTest", pOut.Artifact.URL} {
		if strings.Contains(dump, forbidden) {
			t.Fatalf("admin audit leaked %q in %s", forbidden, dump)
		}
	}
}

func TestArtifactsSingleOwnerAutoBindAndAssistantUnpublish(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()

	// Single owner subject + enrolled device + ONLY built-in assistant manager (NO manual binding).
	subSolo, err := store.CreateOwnerSubject(ctx, issuer, "Solo Owner", "admin-1", "seed")
	if err != nil {
		t.Fatal(err)
	}
	tokSolo := "jd_" + randomToken()
	devID := "dev_" + randomHex(6)
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: devID, Name: "web", Kind: "web", Role: roleFull}, hashToken(tokSolo)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, devID, subSolo.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "assistant"}, hashToken("asst-solo-"+randomHex(4))); err != nil {
		t.Fatal(err)
	}

	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}
	htmlBytes := []byte("<!doctype html><html><body>Solo AutoBind Page</body></html>")
	sum := sha256.Sum256(htmlBytes)
	hHex := hex.EncodeToString(sum[:])
	if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
		SHA256: hHex, TotalBytes: int64(len(htmlBytes)), Offset: 0, Data: htmlBytes, Done: true,
	}); err != nil {
		t.Fatalf("blobPut: %v", err)
	}

	// 1. Draft submit auto-binds the built-in assistant without any manual Hub Admin step.
	draftRes, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID:      "mac-solo",
		ConversationID: "conv-solo",
		Interactive:    true,
		Files:          []assistantwire.ArtifactFileEntry{{Path: "index.html", SHA256: hHex, SizeBytes: int64(len(htmlBytes)), ContentType: "text/html; charset=utf-8"}},
		Title:          strings.Repeat("页", 67), Summary: strings.Repeat("摘", 334), // 201 and 1002 bytes: each cap ends inside a character
	})
	if err != nil || draftRes.Title != strings.Repeat("页", 66) || draftRes.Summary != strings.Repeat("摘", 333) {
		t.Fatalf("single-owner auto-bind draft submit = (%d-byte title, %d-byte summary, %v), want both cut at a character", len(draftRes.Title), len(draftRes.Summary), err)
	}
	audits, err := store.ManagerOwnerBindingAudits(ctx, issuer, assistantwire.AssistantID)
	if err != nil || len(audits) != 1 || audits[0].Administrator != db.ManagerBindingActorAuto {
		t.Fatalf("expected 1 system:auto audit after web_publish auto-bind, got (%+v, %v)", audits, err)
	}

	// 2. Owner confirms publish (auto_update=false).
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": draftRes.Revision,
		"content_sha256":    draftRes.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
		"auto_update":       false,
	})
	pubReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+string(draftRes.DraftID)+"/publish", bytes.NewReader(pubBody))
	pubReq.Host = "app.example.com"
	pubReq.Header = http.Header{"Authorization": {"Bearer " + tokSolo}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	pw := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(pw, pubReq)
	if pw.Code != http.StatusOK {
		t.Fatalf("publish draft = %d %s", pw.Code, pw.Body.String())
	}
	var pOut struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &pOut); err != nil {
		t.Fatal(err)
	}
	sitePath := strings.TrimPrefix(pOut.Artifact.URL, "https://pages.example.com")

	// Public URL serves 200 before unpublish.
	getSite := func() int {
		r := httptest.NewRequest(http.MethodGet, "https://pages.example.com"+sitePath, nil)
		r.Host = "pages.example.com"
		r.RemoteAddr = "127.0.0.1:4321"
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, r)
		return w.Code
	}
	if code := getSite(); code != http.StatusOK {
		t.Fatalf("public GET before unpublish = %d, want 200", code)
	}

	// 3. Conversation list reports same_conversation=true even with auto_update=false.
	listRes, err := h.busArtifactsConversationList(ctx, mgrConn, assistantwire.ArtifactConversationListParams{
		MachineID: "mac-solo", ConversationID: "conv-solo",
	})
	if err != nil || len(listRes.Artifacts) != 1 || !listRes.Artifacts[0].SameConversation {
		t.Fatalf("conversation list = (%+v, %v), want 1 artifact with same_conversation=true", listRes, err)
	}

	// 4. Non-interactive unpublish is refused; different conversation gets origin_mismatch.
	if _, err := h.busArtifactsUnpublish(ctx, mgrConn, assistantwire.ArtifactUnpublishParams{
		ArtifactID: assistantwire.ArtifactID(pOut.Artifact.ArtifactID), MachineID: "mac-solo", ConversationID: "conv-solo", Interactive: false,
	}); err == nil || !strings.Contains(err.Error(), "interactive") {
		t.Fatalf("non-interactive unpublish err = %v, want forbidden", err)
	}
	if _, err := h.busArtifactsUnpublish(ctx, mgrConn, assistantwire.ArtifactUnpublishParams{
		ArtifactID: assistantwire.ArtifactID(pOut.Artifact.ArtifactID), MachineID: "mac-solo", ConversationID: "conv-other", Interactive: true,
	}); err == nil {
		t.Fatal("different conversation unpublish succeeded, want origin_mismatch")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "origin_mismatch" {
			t.Fatalf("different conversation unpublish err = %v, want origin_mismatch", err)
		}
	}

	// 5. Interactive unpublish from originating conversation succeeds and immediately disables public URL.
	unpubRes, err := h.busArtifactsUnpublish(ctx, mgrConn, assistantwire.ArtifactUnpublishParams{
		ArtifactID: assistantwire.ArtifactID(pOut.Artifact.ArtifactID), MachineID: "mac-solo", ConversationID: "conv-solo", Interactive: true, Reason: strings.Repeat("撤", 167), // 501 bytes
	})
	if err != nil || !unpubRes.Unpublished || unpubRes.Status != assistantwire.ArtifactStatusRevoked {
		t.Fatalf("originating unpublish = (%+v, %v)", unpubRes, err)
	}
	if code := getSite(); code != http.StatusNotFound {
		t.Fatalf("public GET after assistant unpublish = %d, want 404", code)
	}

	// 6. After explicit admin unbind, bus RPCs return manager_owner_unbound with the Hub Admin path.
	if _, err := store.UnbindManagerOwner(ctx, issuer, assistantwire.AssistantID, "admin-1", "disable", 1); err != nil {
		t.Fatal(err)
	}
	_, err = h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID: "mac-solo", ConversationID: "conv-solo", Interactive: true, Title: "Blocked",
		Files: []assistantwire.ArtifactFileEntry{{Path: "index.html", SHA256: hHex, SizeBytes: int64(len(htmlBytes)), ContentType: "text/html; charset=utf-8"}},
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "manager_owner_unbound" || !strings.Contains(re.Message, "Server admin › Sharing › Sharing owners › Assistants") {
		t.Fatalf("unbound draft submit err = %v, want manager_owner_unbound with the Server admin path", err)
	}
}

func TestArtifactsAgentSessionEndToEndProvenanceAndAutoUpdateIsolation(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})
	issuer := h.hubID()

	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner AG", "admin-1", "test")
	if err != nil {
		t.Fatal(err)
	}
	ownerTok := "jd_" + randomToken()
	devID := "dev_" + randomHex(6)
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: devID, Name: "iphone", Kind: "ios", Role: roleFull}, hashToken(ownerTok)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, devID, subA.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager, Name: "assistant"}, hashToken("asst-ag-tok-"+randomHex(4))); err != nil {
		t.Fatalf("SaveBusIdentity: %v", err)
	}
	if _, err := store.BindManagerOwner(ctx, issuer, assistantwire.AssistantID, subA.Subject, "admin-1", "bind", 0); err != nil {
		t.Fatalf("BindManagerOwner: %v", err)
	}
	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}

	uploadHTML := func(body string) assistantwire.ArtifactFileEntry {
		raw := []byte(body)
		sum := sha256.Sum256(raw)
		digest := hex.EncodeToString(sum[:])
		if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
			SHA256: digest, TotalBytes: int64(len(raw)), Offset: 0, Data: raw, Done: true,
		}); err != nil {
			t.Fatalf("blob put: %v", err)
		}
		return assistantwire.ArtifactFileEntry{
			Path: "index.html", SHA256: digest, SizeBytes: int64(len(raw)),
			ContentType: assistantwire.ArtifactMIME("text/html; charset=utf-8"),
		}
	}

	f1 := uploadHTML("<!doctype html><html><body>Agent v1</body></html>")
	sub, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:           assistantwire.ArtifactSourceAgentSession,
		MachineID:            "mac-dev",
		SourceMachineName:    "Dev Mac",
		ConversationID:       "ag-sess-1",
		SourceSessionTitle:   "Build Landing Page",
		SourceTodoID:         "todo_77",
		SourceTodoTitle:      "Ship launch site",
		Interactive:          true,
		AllowAutoUpdateOptIn: true,
		Title:                "Launch Preview",
		Summary:              "Drafted by coding agent",
		Files:                []assistantwire.ArtifactFileEntry{f1},
	})
	if err != nil {
		t.Fatalf("busArtifactsDraftSubmit: %v", err)
	}
	if sub.Status != assistantwire.ArtifactSubmitPendingConfirmation || !sub.AllowAutoUpdateOptIn {
		t.Fatalf("first Agent submit must require owner confirmation: %+v", sub)
	}

	// GET /api/v1/artifact-drafts exposes stable provenance fields for Web & iOS.
	reqDrafts := httptest.NewRequest(http.MethodGet, "https://app.example.com/api/v1/artifact-drafts", nil)
	reqDrafts.Host = "app.example.com"
	reqDrafts.Header = http.Header{"Authorization": {"Bearer " + ownerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	wd := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(wd, reqDrafts)
	if wd.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifact-drafts = %d %s", wd.Code, wd.Body.String())
	}
	var draftsOut struct {
		Drafts []artifactDraftDTO `json:"drafts"`
	}
	if err := json.Unmarshal(wd.Body.Bytes(), &draftsOut); err != nil || len(draftsOut.Drafts) != 1 {
		t.Fatalf("drafts decode: %+v err=%v", draftsOut, err)
	}
	d0 := draftsOut.Drafts[0]
	if d0.SourceKind != string(assistantwire.ArtifactSourceAgentSession) ||
		d0.SourceMachineID != "mac-dev" || d0.SourceMachineName != "Dev Mac" ||
		d0.SourceSessionID != "ag-sess-1" || d0.SourceSessionTitle != "Build Landing Page" ||
		d0.SourceTodoID != "todo_77" || d0.SourceTodoTitle != "Ship launch site" {
		t.Fatalf("draft DTO provenance mismatch: %+v", d0)
	}

	// Owner confirms publish with auto_update=true via human-only HTTP endpoint.
	pubBody, _ := json.Marshal(map[string]any{
		"expected_revision": sub.Revision,
		"content_sha256":    sub.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   7,
		"auto_update":       true,
	})
	pubReq := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/v1/artifact-drafts/"+string(sub.DraftID)+"/publish", bytes.NewReader(pubBody))
	pubReq.Host = "app.example.com"
	pubReq.Header = http.Header{"Authorization": {"Bearer " + ownerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	wp := httptest.NewRecorder()
	srv.Config.Handler.ServeHTTP(wp, pubReq)
	if wp.Code != http.StatusOK {
		t.Fatalf("publish draft = %d %s", wp.Code, wp.Body.String())
	}
	var pubOut struct {
		Artifact artifactDTO `json:"artifact"`
	}
	if err := json.Unmarshal(wp.Body.Bytes(), &pubOut); err != nil {
		t.Fatalf("decode publish: %v", err)
	}
	art := pubOut.Artifact
	if art.SourceKind != assistantwire.ArtifactSourceAgentSession ||
		art.SourceMachineID != "mac-dev" || art.SourceMachineName != "Dev Mac" ||
		art.SourceSessionID != "ag-sess-1" || art.SourceSessionTitle != "Build Landing Page" ||
		art.SourceTodoID != "todo_77" || art.SourceTodoTitle != "Ship launch site" ||
		!art.AutoUpdateEnabled || art.AutoUpdateSourceKind != assistantwire.ArtifactSourceAgentSession ||
		art.AutoUpdateMachineID != "mac-dev" || art.AutoUpdateConversation != "ag-sess-1" {
		t.Fatalf("published artifact DTO provenance/auto-update mismatch: %+v", art)
	}

	artID := assistantwire.ArtifactID(art.ArtifactID)

	// Same Agent session auto-updates silently when no boundary widened.
	f2 := uploadHTML("<!doctype html><html><body>Agent v2</body></html>")
	autoRes, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		SourceKind:       assistantwire.ArtifactSourceAgentSession,
		MachineID:        "mac-dev",
		ConversationID:   "ag-sess-1",
		Interactive:      true,
		TargetArtifactID: artID,
		Title:            "Launch Preview",
		Files:            []assistantwire.ArtifactFileEntry{f2},
	})
	if err != nil {
		t.Fatalf("same agent session auto-update: %v", err)
	}
	if autoRes.Status != assistantwire.ArtifactSubmitAutoUpdated || autoRes.Version != 2 {
		t.Fatalf("expected auto_updated v2, got %+v", autoRes)
	}

	// Assistant conversation OR different Agent session OR network/download escalation MUST fall back to confirmation.
	f3 := uploadHTML("<!doctype html><html><body>Agent v3</body></html>")
	for _, tc := range []struct {
		name       string
		params     assistantwire.ArtifactDraftSubmitParams
		wantReason string
	}{
		{
			name: "assistant_cannot_inherit_agent_auto_update",
			params: assistantwire.ArtifactDraftSubmitParams{
				SourceKind: assistantwire.ArtifactSourceAssistantTool, MachineID: "mac-dev", ConversationID: "ag-sess-1",
				Interactive: true, TargetArtifactID: artID, Title: "Launch Preview", Files: []assistantwire.ArtifactFileEntry{f3},
			},
			wantReason: "conversation_changed",
		},
		{
			name: "other_agent_session_cannot_auto_update",
			params: assistantwire.ArtifactDraftSubmitParams{
				SourceKind: assistantwire.ArtifactSourceAgentSession, MachineID: "mac-dev", ConversationID: "ag-sess-other",
				Interactive: true, TargetArtifactID: artID, Title: "Launch Preview", Files: []assistantwire.ArtifactFileEntry{f3},
			},
			wantReason: "conversation_changed",
		},
		{
			name: "agent_cannot_widen_network",
			params: assistantwire.ArtifactDraftSubmitParams{
				SourceKind: assistantwire.ArtifactSourceAgentSession, MachineID: "mac-dev", ConversationID: "ag-sess-1",
				Interactive: true, TargetArtifactID: artID, Title: "Launch Preview",
				NetworkLevel: artifactNetOpen, Files: []assistantwire.ArtifactFileEntry{f3},
			},
			wantReason: "network_escalated",
		},
		{
			name: "agent_cannot_enable_downloads",
			params: assistantwire.ArtifactDraftSubmitParams{
				SourceKind: assistantwire.ArtifactSourceAgentSession, MachineID: "mac-dev", ConversationID: "ag-sess-1",
				Interactive: true, TargetArtifactID: artID, Title: "Launch Preview",
				DownloadsPolicy: assistantwire.ArtifactDownloadsAllow, Files: []assistantwire.ArtifactFileEntry{f3},
			},
			wantReason: "downloads_escalated",
		},
	} {
		out, err := h.busArtifactsDraftSubmit(ctx, mgrConn, tc.params)
		if err != nil {
			t.Fatalf("%s: unexpected err=%v", tc.name, err)
		}
		if out.Status != assistantwire.ArtifactSubmitPendingConfirmation || out.FallbackReason != tc.wantReason {
			t.Errorf("%s: got status=%q reason=%q, want pending_confirmation/%q", tc.name, out.Status, out.FallbackReason, tc.wantReason)
		}
	}

	// Conversation list honors source_kind when computing SameConversation.
	listSame, err := h.busArtifactsConversationList(ctx, mgrConn, assistantwire.ArtifactConversationListParams{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "mac-dev",
		ConversationID: "ag-sess-1",
	})
	if err != nil || len(listSame.Artifacts) != 1 || !listSame.Artifacts[0].SameConversation || listSame.Artifacts[0].SourceKind != assistantwire.ArtifactSourceAgentSession {
		t.Fatalf("listSame = %+v err=%v", listSame, err)
	}
	listWrongKind, err := h.busArtifactsConversationList(ctx, mgrConn, assistantwire.ArtifactConversationListParams{
		SourceKind:     assistantwire.ArtifactSourceAssistantTool,
		MachineID:      "mac-dev",
		ConversationID: "ag-sess-1",
	})
	if err != nil || len(listWrongKind.Artifacts) != 1 || listWrongKind.Artifacts[0].SameConversation {
		t.Fatalf("listWrongKind must not match SameConversation: %+v err=%v", listWrongKind, err)
	}

	if listSame.Artifacts[0].SourceSessionID != wireids.SessionID("ag-sess-1") || listSame.Artifacts[0].SourceTodoID != wireids.TodoID("todo_77") {
		t.Fatalf("list provenance mismatch: %+v", listSame.Artifacts[0])
	}

	// Agent list is scoped to the caller's own (agent_session, machine, session): another Agent session
	// sees neither ag-sess-1's published artifact nor its pending drafts, and cannot withdraw them.
	listOtherAgent, err := h.busArtifactsConversationList(ctx, mgrConn, assistantwire.ArtifactConversationListParams{
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "mac-dev",
		ConversationID: "ag-sess-other",
	})
	if err != nil {
		t.Fatalf("listOtherAgent: %v", err)
	}
	if len(listOtherAgent.Artifacts) != 0 {
		t.Fatalf("other Agent session must not enumerate unrelated artifacts: %+v", listOtherAgent.Artifacts)
	}
	// Earlier fallback test created one pending draft for ag-sess-other and two for ag-sess-1 (plus one for assistant_tool).
	for _, dr := range listOtherAgent.Drafts {
		if dr.SourceKind != assistantwire.ArtifactSourceAgentSession || dr.SourceMachineID != "mac-dev" || dr.SourceSessionID != "ag-sess-other" {
			t.Fatalf("other Agent session listed foreign draft: %+v", dr)
		}
	}
	if len(listSame.Drafts) == 0 {
		t.Fatalf("expected ag-sess-1 to see its own pending drafts")
	}
	agSess1DraftID := listSame.Drafts[0].DraftID
	if _, err := h.busArtifactsDraftWithdraw(ctx, mgrConn, assistantwire.ArtifactDraftWithdrawParams{
		DraftID:        agSess1DraftID,
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "mac-dev",
		ConversationID: "ag-sess-other",
	}); err == nil {
		t.Fatalf("other Agent session must not withdraw ag-sess-1's draft")
	}
	wdRes, err := h.busArtifactsDraftWithdraw(ctx, mgrConn, assistantwire.ArtifactDraftWithdrawParams{
		DraftID:        agSess1DraftID,
		SourceKind:     assistantwire.ArtifactSourceAgentSession,
		MachineID:      "mac-dev",
		ConversationID: "ag-sess-1",
	})
	if err != nil || !wdRes.Withdrawn {
		t.Fatalf("owner Agent session withdraw own draft = %+v err=%v", wdRes, err)
	}
}

func TestArtifactsOwnerUploadNewVersionInPlace(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	issuer := h.hubID()

	// Registered hub with two owners so we verify strict same-owner isolation on target_artifact_id.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	makeEnrolled := func(subject string) string {
		t.Helper()
		id := "dev_" + randomHex(6)
		raw := "jd_" + randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Name: "web", Kind: "web", Role: roleFull}, hashToken(raw)); err != nil {
			t.Fatalf("CreateDeviceToken: %v", err)
		}
		if _, err := store.EnrollOwner(ctx, issuer, id, subject, "admin-1", "enroll", 0); err != nil {
			t.Fatalf("EnrollOwner: %v", err)
		}
		t.Cleanup(func() { _, _ = store.RevokeDeviceToken(context.Background(), id) })
		return raw
	}
	tokA := makeEnrolled(subA.Subject)
	tokB := makeEnrolled(subB.Subject)

	doReq := func(host, method, path, tok, contentType string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://"+host+path, bytes.NewReader(body))
		req.Host = host
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	makeZip := func(files map[string]string) []byte {
		t.Helper()
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, content := range files {
			fw, err := zw.Create(name)
			if err != nil {
				t.Fatalf("zip create %s: %v", name, err)
			}
			_, _ = fw.Write([]byte(content))
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("zip close: %v", err)
		}
		return buf.Bytes()
	}

	// 1. Publish v1 via HTML upload (30-day lifetime).
	d1 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?title=Release+Notes&summary=Initial+summary&network=offline&allow_downloads=true&expires_in_days=30", tokA, "text/html",
		[]byte("<!doctype html><html><body>Version 1</body></html>"))
	if d1.Code != http.StatusCreated {
		t.Fatalf("v1 draft = %d %s", d1.Code, d1.Body.String())
	}
	var d1Out artifactDraftDetailResponse
	_ = json.Unmarshal(d1.Body.Bytes(), &d1Out)
	p1Body, _ := json.Marshal(map[string]any{
		"expected_revision": d1Out.Draft.Revision,
		"content_sha256":    d1Out.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   30,
	})
	p1 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d1Out.Draft.DraftID+"/publish", tokA, "application/json", p1Body)
	if p1.Code != http.StatusOK {
		t.Fatalf("v1 publish = %d %s", p1.Code, p1.Body.String())
	}
	var artV1 artifactSingleResponse
	_ = json.Unmarshal(p1.Body.Bytes(), &artV1)
	if artV1.Artifact.URL == "" || artV1.Artifact.ExpiresAt == nil {
		t.Fatalf("v1 artifact missing URL or expiry: %+v", artV1.Artifact)
	}
	origURL := artV1.Artifact.URL
	origExp := *artV1.Artifact.ExpiresAt
	sitePath := strings.TrimPrefix(origURL, "https://pages.example.com")

	// 2. Upload v2 in place via binary HTML upload with target_artifact_id (omits title/network/downloads/expires_in_days -> inherits from target).
	d2 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+artV1.Artifact.ArtifactID, tokA, "text/html",
		[]byte("<!doctype html><html><body>Version 2 HTML</body></html>"))
	if d2.Code != http.StatusCreated {
		t.Fatalf("v2 binary HTML draft = %d %s", d2.Code, d2.Body.String())
	}
	var d2Out artifactDraftDetailResponse
	_ = json.Unmarshal(d2.Body.Bytes(), &d2Out)
	if d2Out.Draft.Title != "Release Notes" || d2Out.Draft.Summary != "Initial summary" || d2Out.Draft.NetworkLevel != artifactNetOffline || !d2Out.Draft.AllowDownloads {
		t.Fatalf("v2 did not inherit target defaults: %+v", d2Out.Draft)
	}
	p2Body, _ := json.Marshal(map[string]any{
		"expected_revision": d2Out.Draft.Revision,
		"content_sha256":    d2Out.Draft.ContentSHA256,
		"confirmed":         true,
	})
	p2 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d2Out.Draft.DraftID+"/publish", tokA, "application/json", p2Body)
	if p2.Code != http.StatusOK {
		t.Fatalf("v2 publish = %d %s", p2.Code, p2.Body.String())
	}
	var artV2 artifactSingleResponse
	_ = json.Unmarshal(p2.Body.Bytes(), &artV2)
	if artV2.Artifact.URL != origURL || artV2.Artifact.CurrentVersion != 2 {
		t.Fatalf("v2 url=%q ver=%d, want %q v2", artV2.Artifact.URL, artV2.Artifact.CurrentVersion, origURL)
	}
	if artV2.Artifact.ExpiresAt == nil || !artV2.Artifact.ExpiresAt.Equal(origExp) {
		t.Fatalf("v2 expiry = %v, want preserved %v", artV2.Artifact.ExpiresAt, origExp)
	}
	if w := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Version 2 HTML") {
		t.Fatalf("public site after v2 = %d %q", w.Code, w.Body.String())
	}

	// 3. Upload v3 in place via binary ZIP upload with target_artifact_id, titled 67 CJK characters (201 bytes).
	zipBytes := makeZip(map[string]string{
		"index.html": "<!doctype html><html><body>Version 3 ZIP<script src=\"./app.js\"></script></body></html>",
		"app.js":     "console.log('v3');",
	})
	d3 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?title="+strings.Repeat("%E9%A1%B5", 67)+"&target_artifact_id="+artV1.Artifact.ArtifactID, tokA, "application/zip", zipBytes)
	if d3.Code != http.StatusCreated {
		t.Fatalf("v3 binary ZIP draft = %d %s", d3.Code, d3.Body.String())
	}
	var d3Out artifactDraftDetailResponse
	_ = json.Unmarshal(d3.Body.Bytes(), &d3Out)
	p3Body, _ := json.Marshal(map[string]any{
		"expected_revision": d3Out.Draft.Revision,
		"content_sha256":    d3Out.Draft.ContentSHA256,
		"confirmed":         true,
	})
	p3 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d3Out.Draft.DraftID+"/publish", tokA, "application/json", p3Body)
	if p3.Code != http.StatusOK {
		t.Fatalf("v3 publish = %d %s", p3.Code, p3.Body.String())
	}
	var artV3 artifactSingleResponse
	_ = json.Unmarshal(p3.Body.Bytes(), &artV3)
	if artV3.Artifact.URL != origURL || artV3.Artifact.CurrentVersion != 3 || artV3.Artifact.Title != strings.Repeat("页", 66) {
		t.Fatalf("v3 url=%q ver=%d title=%q, want %q v3 and 66 characters", artV3.Artifact.URL, artV3.Artifact.CurrentVersion, artV3.Artifact.Title, origURL)
	}
	if w := doReq("pages.example.com", http.MethodGet, sitePath+"app.js", "", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "v3") {
		t.Fatalf("public zip asset after v3 = %d %q", w.Code, w.Body.String())
	}

	// 4. Upload v4 in place via JSON pasted HTML with target_artifact_id.
	d4Body, _ := json.Marshal(map[string]any{
		"title":              "Release Notes v4",
		"target_artifact_id": artV1.Artifact.ArtifactID,
		"html":               "<!doctype html><html><body>Version 4 Pasted</body></html>",
	})
	d4 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts", tokA, "application/json", d4Body)
	if d4.Code != http.StatusCreated {
		t.Fatalf("v4 JSON draft = %d %s", d4.Code, d4.Body.String())
	}
	var d4Out artifactDraftDetailResponse
	_ = json.Unmarshal(d4.Body.Bytes(), &d4Out)
	p4Body, _ := json.Marshal(map[string]any{
		"expected_revision": d4Out.Draft.Revision,
		"content_sha256":    d4Out.Draft.ContentSHA256,
		"confirmed":         true,
	})
	p4 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d4Out.Draft.DraftID+"/publish", tokA, "application/json", p4Body)
	if p4.Code != http.StatusOK {
		t.Fatalf("v4 publish = %d %s", p4.Code, p4.Body.String())
	}
	var artV4 artifactSingleResponse
	_ = json.Unmarshal(p4.Body.Bytes(), &artV4)
	if artV4.Artifact.URL != origURL || artV4.Artifact.CurrentVersion != 4 {
		t.Fatalf("v4 url=%q ver=%d, want %q v4", artV4.Artifact.URL, artV4.Artifact.CurrentVersion, origURL)
	}

	// 5. Version history records owner-published entries and supports rollback to v1 under the same link.
	vw := doReq("app.example.com", http.MethodGet, "/api/v1/artifacts/"+artV1.Artifact.ArtifactID+"/versions", tokA, "", nil)
	if vw.Code != http.StatusOK {
		t.Fatalf("versions = %d %s", vw.Code, vw.Body.String())
	}
	var vers artifactVersionsResponse
	_ = json.Unmarshal(vw.Body.Bytes(), &vers)
	if len(vers.Versions) != 4 {
		t.Fatalf("versions len = %d, want 4", len(vers.Versions))
	}
	for _, v := range vers.Versions {
		if v.ByKind != "owner" {
			t.Fatalf("version %d by_kind = %q, want owner", v.Version, v.ByKind)
		}
	}
	rbBody, _ := json.Marshal(map[string]any{"version": 1, "expected_revision": artV4.Artifact.Revision})
	rb := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+artV1.Artifact.ArtifactID+"/restore", tokA, "application/json", rbBody)
	if rb.Code != http.StatusOK {
		t.Fatalf("restore v1 = %d %s", rb.Code, rb.Body.String())
	}
	var artV5 artifactSingleResponse
	_ = json.Unmarshal(rb.Body.Bytes(), &artV5)
	if artV5.Artifact.URL != origURL || artV5.Artifact.CurrentVersion != 5 {
		t.Fatalf("v5 after restore url=%q ver=%d, want %q v5", artV5.Artifact.URL, artV5.Artifact.CurrentVersion, origURL)
	}
	if w := doReq("pages.example.com", http.MethodGet, sitePath, "", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Version 1") {
		t.Fatalf("public site after restore = %d %q", w.Code, w.Body.String())
	}

	// 6. Cross-owner binary/JSON target_artifact_id MUST fail closed with 404 not_found.
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+artV1.Artifact.ArtifactID, tokB, "text/html",
		[]byte("<!doctype html><html><body>Hijack</body></html>")); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"not_found"`) {
		t.Fatalf("cross-owner binary HTML target = %d %s, want 404 not_found", w.Code, w.Body.String())
	}
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+artV1.Artifact.ArtifactID, tokB, "application/zip", zipBytes); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"not_found"`) {
		t.Fatalf("cross-owner binary ZIP target = %d %s, want 404 not_found", w.Code, w.Body.String())
	}

	// 7. Revoked target MUST fail immediately on binary HTML/ZIP/JSON draft creation with 409 not_active.
	revBody, _ := json.Marshal(map[string]any{"expected_revision": artV5.Artifact.Revision})
	if rw := doReq("app.example.com", http.MethodDelete, "/api/v1/artifacts/"+artV1.Artifact.ArtifactID, tokA, "application/json", revBody); rw.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rw.Code, rw.Body.String())
	}
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+artV1.Artifact.ArtifactID, tokA, "text/html",
		[]byte("<!doctype html><html><body>After revoke</body></html>")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not_active"`) {
		t.Fatalf("revoked target binary HTML = %d %s, want 409 not_active", w.Code, w.Body.String())
	}
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+artV1.Artifact.ArtifactID, tokA, "application/zip", zipBytes); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not_active"`) {
		t.Fatalf("revoked target binary ZIP = %d %s, want 409 not_active", w.Code, w.Body.String())
	}

	// 8. Expired target MUST also fail immediately with 409 not_active.
	expAt := time.Now().UTC().Add(-time.Hour)
	expDraft, err := store.CreateArtifactDraft(ctx, db.ArtifactDraftInput{
		Issuer: issuer, OwnerSubject: subA.Subject, SourceKind: "owner_upload", Title: "Soon Expired",
		NetworkLevel: artifactNetStandard, ManifestJSON: json.RawMessage(`[]`), ContentSHA256: "exp-sha",
		TotalBytes: 1, FileCount: 0, ExpiresAt: time.Now().UTC().Add(time.Hour), Now: time.Now().UTC(),
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft expired fixture: %v", err)
	}
	expArt, err := store.PublishArtifactDraft(ctx, db.ArtifactPublishInput{
		DraftID: expDraft.DraftID, Issuer: issuer, OwnerSubject: subA.Subject,
		ExpectedRevision: expDraft.Revision, ContentSHA256: expDraft.ContentSHA256,
		TokenHash: "th_" + randomHex(8), TokenSealed: "sealed-exp", ExpiresAt: &expAt, ExpiresAtSet: true,
		MaxActivePerUser: 50, MaxVersions: 20, Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft expired fixture: %v", err)
	}
	if w := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts?target_artifact_id="+expArt.ArtifactID, tokA, "text/html",
		[]byte("<!doctype html><html><body>After expire</body></html>")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"not_active"`) {
		t.Fatalf("expired target binary HTML = %d %s, want 409 not_active", w.Code, w.Body.String())
	}
}

func TestArtifactsUnavailablePagesFaviconsAndNegotiation(t *testing.T) {
	h := newTestHub(t)
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	handler := h.artifactsDispatcher(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Browser requests on publish root, malformed links, and unknown/revoked tokens return the branded localized 404 HTML.
	unknownTok, _, err := newArtifactToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		lang string
		want string
	}{
		{"/", "en-US", "Link unavailable — Persona"},
		{"/s/truncated", "zh-CN", "链接不存在或已失效"},
		{"/s/" + unknownTok + "/", "ja-JP", "リンクは無効です — Persona"},
		{"/p/" + unknownTok + "/", "en-US", "This link doesn&#39;t exist or is no longer available"},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://pages.example.com"+tc.path, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req.Header.Set("Accept-Language", tc.lang)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404", tc.path, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s Content-Type = %q, want text/html", tc.path, ct)
		}
		if !strings.Contains(w.Body.String(), tc.want) || !strings.Contains(w.Body.String(), `href="/favicon.ico"`) {
			t.Fatalf("%s body missing %q or favicon: %s", tc.path, tc.want, w.Body.String())
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'none'") || strings.Contains(csp, "unsafe-inline") {
			t.Fatalf("%s unexpected unavailable CSP: %s", tc.path, csp)
		}
	}

	// JSON requests, API paths on publish origin, and direct internal artifact paths on non-artifact hosts return JSON 404.
	for _, tc := range []struct {
		method string
		url    string
		accept string
	}{
		{http.MethodGet, "https://pages.example.com/", "application/json"},
		{http.MethodGet, "https://pages.example.com/s/" + unknownTok + "/", "application/json"},
		{http.MethodGet, "https://pages.example.com/api/v1/health", "text/html"},
		{http.MethodPost, "https://pages.example.com/s/" + unknownTok + "/", "text/html"},
		{http.MethodGet, "https://app.example.com/api/public/artifacts/site/" + unknownTok + "/", "text/html"},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s %s = %d %q, want 404 JSON", tc.method, tc.url, w.Code, w.Header().Get("Content-Type"))
		}
	}

	// Publish origin serves Persona favicons.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/favicon-light.png", "image/png"},
		{"/favicon-dark.png", "image/png"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://pages.example.com"+tc.path, nil))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != tc.ct || w.Body.Len() == 0 {
			t.Fatalf("publish favicon %s: status=%d ct=%q len=%d", tc.path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
}

func TestArtifactsUpdatePreservesExpiryAndSummaryAndDraftReuseAndRestoreActiveOnly(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()

	tokA := artifactTestDevice(t, store, db.DeviceToken{
		Name: "Owner Web", Role: roleFull, Kind: "web",
	})
	mgrConn := &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: bus.RoleManager}}

	doReq := func(host, method, path, tok, ct string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://"+host+path, bytes.NewReader(body))
		req.Host = host
		if tok != "" {
			req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(w, req)
		return w
	}

	uploadBlob := func(html string) assistantwire.ArtifactFileEntry {
		raw := []byte(html)
		sum := sha256.Sum256(raw)
		hexSum := hex.EncodeToString(sum[:])
		if _, err := h.busArtifactsBlobPut(ctx, mgrConn, assistantwire.ArtifactBlobPutParams{
			SHA256: hexSum, TotalBytes: int64(len(raw)), Offset: 0, Data: raw, Done: true,
		}); err != nil {
			t.Fatalf("blob put: %v", err)
		}
		return assistantwire.ArtifactFileEntry{
			Path: "index.html", SHA256: hexSum, SizeBytes: int64(len(raw)), ContentType: "text/html; charset=utf-8",
		}
	}

	// 1. G7: Upload -> Preview -> Back -> Preview (with draft_id) -> Publish leaves ZERO pending drafts.
	firstDraft := doReq("app.example.com", http.MethodPost,
		"/api/v1/artifact-drafts?title=Release+Notes&summary=Important+v1+summary&expires_in_days=1",
		tokA, "text/html", []byte("<!doctype html><html><body>Draft 1</body></html>"))
	if firstDraft.Code != http.StatusCreated {
		t.Fatalf("first draft = %d %s", firstDraft.Code, firstDraft.Body.String())
	}
	var d1 artifactDraftDetailResponse
	_ = json.Unmarshal(firstDraft.Body.Bytes(), &d1)
	oldPreviewPath := strings.TrimPrefix(d1.PreviewURL, "https://pages.example.com")

	reusedDraft := doReq("app.example.com", http.MethodPost,
		"/api/v1/artifact-drafts?draft_id="+d1.Draft.DraftID+"&title=Release+Notes&summary=Important+v1+summary&expires_in_days=1",
		tokA, "text/html", []byte("<!doctype html><html><body>Draft 1 revised</body></html>"))
	if reusedDraft.Code != http.StatusOK {
		t.Fatalf("reused draft = %d %s", reusedDraft.Code, reusedDraft.Body.String())
	}
	var d1Rev2 artifactDraftDetailResponse
	_ = json.Unmarshal(reusedDraft.Body.Bytes(), &d1Rev2)
	if d1Rev2.Draft.DraftID != d1.Draft.DraftID || d1Rev2.Draft.Revision != d1.Draft.Revision+1 {
		t.Fatalf("reused draft id/rev = %s/%d, want %s/%d", d1Rev2.Draft.DraftID, d1Rev2.Draft.Revision, d1.Draft.DraftID, d1.Draft.Revision+1)
	}
	if w := doReq("pages.example.com", http.MethodGet, oldPreviewPath, "", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("old preview after reuse = %d, want 404", w.Code)
	}
	newPreviewPath := strings.TrimPrefix(d1Rev2.PreviewURL, "https://pages.example.com")
	if w := doReq("pages.example.com", http.MethodGet, newPreviewPath, "", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Draft 1 revised") {
		t.Fatalf("new preview after reuse = %d %q", w.Code, w.Body.String())
	}

	pub1Body, _ := json.Marshal(map[string]any{
		"expected_revision": d1Rev2.Draft.Revision,
		"content_sha256":    d1Rev2.Draft.ContentSHA256,
		"confirmed":         true,
		"expires_in_days":   1,
	})
	pub1 := doReq("app.example.com", http.MethodPost, "/api/v1/artifact-drafts/"+d1Rev2.Draft.DraftID+"/publish", tokA, "application/json", pub1Body)
	if pub1.Code != http.StatusOK {
		t.Fatalf("publish v1 = %d %s", pub1.Code, pub1.Body.String())
	}
	var artV1 artifactSingleResponse
	_ = json.Unmarshal(pub1.Body.Bytes(), &artV1)
	if artV1.Artifact.ExpiresAt == nil {
		t.Fatalf("v1 missing expires_at: %+v", artV1.Artifact)
	}
	origExp := *artV1.Artifact.ExpiresAt

	// Pending drafts list must be empty (no orphan left behind).
	listDraftsW := doReq("app.example.com", http.MethodGet, "/api/v1/artifact-drafts", tokA, "", nil)
	var listDraftsOut artifactDraftListResponse
	_ = json.Unmarshal(listDraftsW.Body.Bytes(), &listDraftsOut)
	if len(listDraftsOut.Drafts) != 0 {
		t.Fatalf("pending drafts after reuse+publish = %d, want 0", len(listDraftsOut.Drafts))
	}

	// 2. G5: Assistant submits v2 without title/summary/expiry -> inherits all three and preserves 1-day expiry on card confirm.
	f2 := uploadBlob("<!doctype html><html><body>Version 2</body></html>")
	sub2, err := h.busArtifactsDraftSubmit(ctx, mgrConn, assistantwire.ArtifactDraftSubmitParams{
		MachineID: "mac-1", ConversationID: "conv-1", Interactive: true, AllowAutoUpdateOptIn: true,
		TargetArtifactID: assistantwire.ArtifactID(artV1.Artifact.ArtifactID),
		Files:            []assistantwire.ArtifactFileEntry{f2},
	})
	if err != nil {
		t.Fatalf("busArtifactsDraftSubmit v2: %v", err)
	}
	if sub2.Status != assistantwire.ArtifactSubmitPendingConfirmation {
		t.Fatalf("v2 status = %q, want pending_confirmation", sub2.Status)
	}
	if sub2.Title != "Release Notes" || sub2.Summary != "Important v1 summary" {
		t.Fatalf("v2 title/summary = %q/%q, want inherited target values", sub2.Title, sub2.Summary)
	}
	if sub2.SuggestedExpiryDays != assistantwire.ArtifactExpiryKeepCurrent {
		t.Fatalf("v2 suggested_expiry_days = %d, want %d", sub2.SuggestedExpiryDays, assistantwire.ArtifactExpiryKeepCurrent)
	}
	if !sub2.CurrentExpiresAt.Equal(origExp) || sub2.CurrentExpiryLongTerm {
		t.Fatalf("v2 current expiry = %v (long=%v), want %v", sub2.CurrentExpiresAt, sub2.CurrentExpiryLongTerm, origExp)
	}

	// GET draft also carries current_expires_at and suggested_expiry_days=-1.
	getDraftW := doReq("app.example.com", http.MethodGet, "/api/v1/artifact-drafts/"+string(sub2.DraftID), tokA, "", nil)
	var getDraftOut artifactDraftDetailResponse
	_ = json.Unmarshal(getDraftW.Body.Bytes(), &getDraftOut)
	if getDraftOut.Draft.SuggestedExpiryDays != assistantwire.ArtifactExpiryKeepCurrent || !getDraftOut.Draft.CurrentExpiresAt.Equal(origExp) {
		t.Fatalf("GET draft update metadata = %+v", getDraftOut.Draft)
	}

	// Confirm via interaction gate (iOS / question card path) -> must preserve origExp (NOT reset to 7 days) and preserve summary!
	ixID := "art_keep_" + randomHex(4)
	if _, err := h.busArtifactsDraftBindCard(ctx, mgrConn, assistantwire.ArtifactDraftBindCardParams{
		DraftID: sub2.DraftID, ExpectedRevision: sub2.Revision, InteractionID: wireids.InteractionID(ixID),
		QuestionText: "Update?", PublishLabel: "Publish", DeclineLabel: "Don't publish",
	}); err != nil {
		t.Fatalf("bind card v2: %v", err)
	}
	resBody, _ := json.Marshal(proto.Resolution{Answers: map[string]string{"Update?": "Publish"}})
	resW := doReq("app.example.com", http.MethodPost, "/api/v1/interactions/"+ixID+"/resolve", tokA, "application/json", resBody)
	if resW.Code != http.StatusOK {
		t.Fatalf("resolve card v2 = %d %s", resW.Code, resW.Body.String())
	}
	getArtW := doReq("app.example.com", http.MethodGet, "/api/v1/artifacts/"+artV1.Artifact.ArtifactID, tokA, "", nil)
	var artV2 artifactSingleResponse
	_ = json.Unmarshal(getArtW.Body.Bytes(), &artV2)
	if artV2.Artifact.CurrentVersion != 2 || artV2.Artifact.Summary != "Important v1 summary" {
		t.Fatalf("v2 version/summary = %d/%q, want 2/'Important v1 summary'", artV2.Artifact.CurrentVersion, artV2.Artifact.Summary)
	}
	if artV2.Artifact.ExpiresAt == nil || !artV2.Artifact.ExpiresAt.Equal(origExp) {
		t.Fatalf("v2 expiry = %v, want preserved %v", artV2.Artifact.ExpiresAt, origExp)
	}

	// 3. D12: Revoked page refuses version restore with 409 not_active.
	revBody, _ := json.Marshal(map[string]any{"expected_revision": artV2.Artifact.Revision})
	revW := doReq("app.example.com", http.MethodDelete, "/api/v1/artifacts/"+artV2.Artifact.ArtifactID, tokA, "application/json", revBody)
	if revW.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", revW.Code, revW.Body.String())
	}
	var artRev artifactSingleResponse
	_ = json.Unmarshal(revW.Body.Bytes(), &artRev)

	restoreBody, _ := json.Marshal(map[string]any{"version": 1, "expected_revision": artRev.Artifact.Revision})
	restoreW := doReq("app.example.com", http.MethodPost, "/api/v1/artifacts/"+artRev.Artifact.ArtifactID+"/restore", tokA, "application/json", restoreBody)
	if restoreW.Code != http.StatusConflict || !strings.Contains(restoreW.Body.String(), `"not_active"`) {
		t.Fatalf("restore revoked = %d %s, want 409 not_active", restoreW.Code, restoreW.Body.String())
	}
}

// artifactTestDevice stores a device token for this test under a fresh id, fails the test if it cannot, and revokes it
// when the test ends; it returns the bearer token. The tests share one database across runs (go test -count=N), so a
// fixed id would collide with the token an earlier run left and, with the error dropped, the new bearer would get a 401.
func artifactTestDevice(t *testing.T, store *db.DB, tok db.DeviceToken) string {
	t.Helper()
	tok.ID = "dev_" + randomHex(6)
	raw := "jd_" + randomToken()
	if err := store.CreateDeviceToken(t.Context(), tok, hashToken(raw)); err != nil {
		t.Fatalf("CreateDeviceToken(%s): %v", tok.ID, err)
	}
	t.Cleanup(func() {
		if _, err := store.RevokeDeviceToken(context.Background(), tok.ID); err != nil {
			t.Errorf("RevokeDeviceToken(%s): %v", tok.ID, err)
		}
	})
	return raw
}

func TestHandleArtifactsBlobPutConcurrentNoRace(t *testing.T) {
	h := &Hub{
		cfg: &Config{
			PublicURL: "https://app.example.com",
			Artifacts: &ArtifactsConfig{PublicOrigin: "https://pages.example.com"},
		},
	}
	caller := artifactBusCaller{managerID: assistantwire.AssistantID}
	ctx := t.Context()

	payload := []byte("0123456789abcdef")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	for i := 0; i < 200; i++ {
		res0, err := h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
			SHA256:     digest,
			TotalBytes: int64(len(payload)),
			Offset:     0,
			Data:       payload[:4],
			Done:       false,
		})
		if err != nil || res0.SizeBytes != 4 || res0.Complete {
			t.Fatalf("iter %d chunk 0 = (%+v, %v), want SizeBytes=4 Complete=false", i, res0, err)
		}

		start := make(chan struct{})
		var g1Done atomic.Bool
		var wg sync.WaitGroup
		wg.Add(2)

		var res1, res2 assistantwire.ArtifactBlobPutResult
		var err1 error
		var got2 bool

		go func() {
			defer wg.Done()
			defer g1Done.Store(true)
			<-start
			res1, err1 = h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
				SHA256:     digest,
				TotalBytes: int64(len(payload)),
				Offset:     4,
				Data:       payload[4:8],
				Done:       false,
			})
		}()

		go func() {
			defer wg.Done()
			<-start
			for {
				r, err := h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
					SHA256:     digest,
					TotalBytes: int64(len(payload)),
					Offset:     8,
					Data:       payload[8:12],
					Done:       false,
				})
				if err == nil {
					res2 = r
					got2 = true
					return
				}
				if g1Done.Load() {
					return
				}
			}
		}()

		close(start)
		wg.Wait()

		if err1 != nil {
			t.Fatalf("iter %d chunk 1 err = %v", i, err1)
		}
		if res1.SizeBytes != 8 || res1.Complete {
			t.Fatalf("iter %d chunk 1 = %+v, want SizeBytes=8 Complete=false", i, res1)
		}
		if got2 && (res2.SizeBytes != 12 || res2.Complete) {
			t.Fatalf("iter %d chunk 2 = %+v, want SizeBytes=12 Complete=false", i, res2)
		}
	}
}
