//go:build !hub_shard || hub_artifacts

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// TestPageStorageE2EHarness runs a real throwaway Hub + Postgres + publishing origin
// for scripts/test/page_storage_e2e.mjs (design 12.2 item 3). Skipped in normal `go test` runs.
func TestPageStorageE2EHarness(t *testing.T) {
	if os.Getenv("PERSONA_PAGE_STORAGE_E2E_HARNESS") != "1" {
		t.Skip("set PERSONA_PAGE_STORAGE_E2E_HARNESS=1 (used by scripts/test/page_storage_e2e.mjs)")
	}
	h, srv, store := newBusHub(t)
	dir := h.cfg.dir
	h.cfg.Token = "e2e-page-storage-master-token"

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	appOrigin := fmt.Sprintf("http://localhost:%d", port)
	pagesOrigin := fmt.Sprintf("http://pages.localhost:%d", port)
	h.cfg.PublicURL = appOrigin
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: pagesOrigin}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()

	// Serve the built web app when provided so the real /artifacts/sign-in route runs in Chromium.
	usingBuiltWeb := false
	webDst := filepath.Join(dir, "web")
	if built := strings.TrimSpace(os.Getenv("PERSONA_E2E_WEB_DIST")); built != "" {
		if _, err := os.Stat(filepath.Join(built, "index.html")); err == nil {
			if err := os.Symlink(built, webDst); err != nil {
				t.Fatalf("symlink web dist: %v", err)
			}
			usingBuiltWeb = true
		}
	}
	if !usingBuiltWeb {
		if err := os.MkdirAll(webDst, 0o700); err != nil {
			t.Fatal(err)
		}
		const fallbackApp = `<!doctype html><html><head><meta charset="utf-8"><title>Persona E2E App</title></head><body><h1>Persona E2E</h1><div id="mount"></div><script>
if (location.pathname === "/artifacts/sign-in") {
  const ret = new URLSearchParams(location.search).get("return_to") || "";
  const tok = localStorage.getItem("persona.token") || "";
  if (ret && tok) {
    fetch("/api/v1/artifacts/owner-session", {
      method: "POST",
      headers: { "Content-Type": "application/json", "Authorization": "Bearer " + tok },
      body: JSON.stringify({ return_to: ret })
    }).then((r) => r.json()).then((d) => { if (d && d.claim_url) location.replace(d.claim_url); });
  }
}
</script></body></html>`
		if err := os.WriteFile(filepath.Join(webDst, "index.html"), []byte(fallbackApp), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Count Service-Worker: script fetches refused with 404 without altering handler behavior.
	var swScript404 atomic.Int64
	baseHandler := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		baseHandler.ServeHTTP(cw, r)
		if strings.EqualFold(r.Header.Get("Service-Worker"), "script") && cw.status == http.StatusNotFound {
			swScript404.Add(1)
		}
	})

	// Create a live interactive owner web device token.
	ownerTok := "jd_" + randomToken()
	ownerCredID := "dev_e2e_" + randomHex(6)
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{
		ID:   ownerCredID,
		Name: "e2e-browser",
		Kind: "web",
		Role: roleFull,
	}, hashToken(ownerTok)); err != nil {
		t.Fatalf("create owner device token: %v", err)
	}

	// Helper to publish a test page via the real owner HTTP API.
	apiCall := func(method, path string, body any) (int, []byte) {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req, err := http.NewRequest(method, appOrigin+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + ownerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}, "Origin": {appOrigin}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp.StatusCode, out.Bytes()
	}

	type publishedInfo struct {
		ArtifactID string `json:"artifact_id"`
		Revision   int64  `json:"revision"`
		URL        string `json:"url"`
		Token      string `json:"token"`
	}
	publishPage := func(title, marker string) publishedInfo {
		html := fmt.Sprintf(`<!doctype html>
<html>
<head><meta charset="utf-8"><title>%s</title></head>
<body>
  <h1 id="page-title">%s</h1>
  <div id="page-marker">%s</div>
  <script>
    window.__pageMarker = %q;
    window.__readyPromise = window.persona.storage.ready;
  </script>
</body>
</html>`, title, title, marker, marker)
		const swScript = `self.addEventListener("install", () => self.skipWaiting());`
		code, raw := apiCall(http.MethodPost, "/api/v1/artifact-drafts", map[string]any{
			"title":         title,
			"network_level": "standard",
			"files": []map[string]string{
				{"path": "index.html", "content_text": html},
				{"path": "sw.js", "content_text": swScript},
			},
		})
		if code != http.StatusCreated {
			t.Fatalf("create draft %s: %d %s", title, code, string(raw))
		}
		var draftResp struct {
			Draft struct {
				DraftID       string `json:"draft_id"`
				Revision      int64  `json:"revision"`
				ContentSHA256 string `json:"content_sha256"`
			} `json:"draft"`
		}
		if err := json.Unmarshal(raw, &draftResp); err != nil {
			t.Fatalf("decode draft %s: %v", title, err)
		}
		pCode, pRaw := apiCall(http.MethodPost, "/api/v1/artifact-drafts/"+draftResp.Draft.DraftID+"/publish", map[string]any{
			"expected_revision": draftResp.Draft.Revision,
			"content_sha256":    draftResp.Draft.ContentSHA256,
			"confirmed":         true,
			"expires_in_days":   7,
			"auto_update":       false,
		})
		if pCode != http.StatusOK {
			t.Fatalf("publish %s: %d %s", title, pCode, string(pRaw))
		}
		var pubResp struct {
			Artifact struct {
				ArtifactID string `json:"artifact_id"`
				Revision   int64  `json:"revision"`
				URL        string `json:"url"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(pRaw, &pubResp); err != nil {
			t.Fatalf("decode publish %s: %v", title, err)
		}
		tok := strings.TrimSuffix(strings.TrimPrefix(pubResp.Artifact.URL, pagesOrigin+"/s/"), "/")
		return publishedInfo{
			ArtifactID: pubResp.Artifact.ArtifactID,
			Revision:   pubResp.Artifact.Revision,
			URL:        pubResp.Artifact.URL,
			Token:      tok,
		}
	}

	pageA := publishPage("Page A Tracker", "page-a")
	pageB := publishPage("Page B Checklist", "page-b")

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	ctrlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stop" {
			stopOnce.Do(func() { close(stopCh) })
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sw_script_404s": swScript404.Load(),
		})
	}))
	defer ctrlSrv.Close()

	info, _ := json.Marshal(map[string]any{
		"app_origin":      appOrigin,
		"pages_origin":    pagesOrigin,
		"ctrl_url":        ctrlSrv.URL,
		"token":           ownerTok,
		"using_built_web": usingBuiltWeb,
		"page_a":          pageA,
		"page_b":          pageB,
	})
	fmt.Printf("HARNESS_READY %s\n", string(info))

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	select {
	case <-stopCh:
	case <-ctx.Done():
	}
}
