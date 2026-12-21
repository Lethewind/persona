package httpauth

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestServeTLSStatusAndRotateManagedLifecycle(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cert1, fp1, err := link.LoadOrCreateHubTLS(filepath.Join(dir, "tls"), []string{"hub-1.persona.invalid"}, now)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var rotateMu sync.Mutex
	curCert := &cert1
	curFP := fp1
	curFPNext := ""
	changes := 0
	unlockedDuringOnChanged := false

	deps := TLSHandlerDeps{
		RotateMu: &rotateMu,
		Dir:      dir,
		Names:    func() []string { return []string{"hub-1.persona.invalid"} },
		Now:      func() time.Time { return now },
		Snapshot: func() (int, *tls.Certificate, string, string, string) {
			mu.Lock()
			defer mu.Unlock()
			return 18662, curCert, curFP, curFPNext, ""
		},
		SetFPNext: func(fpNext string) {
			mu.Lock()
			curFPNext = fpNext
			mu.Unlock()
		},
		ApplyCommit: func(cert *tls.Certificate, newFP string) {
			mu.Lock()
			curCert, curFP, curFPNext = cert, newFP, ""
			mu.Unlock()
		},
		OnChanged: func() {
			// Item 9: RotateMu MUST be unlocked before OnChanged runs so bus/DB I/O never blocks /tls/status or refreshTLS.
			if rotateMu.TryLock() {
				unlockedDuringOnChanged = true
				rotateMu.Unlock()
			}
			changes++
		},
	}

	// 1. Status is idle.
	rec := httptest.NewRecorder()
	ServeTLSStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/tls/status", nil), deps)
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var st TLSStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || !st.Managed || st.State != linkwire.TLSRotationIdle || st.FP != fp1 || st.FPNext != "" || st.Port != 18662 {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// 2. Commit before prepare returns 409 no_staged_rotation.
	rec = postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationCommit})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_staged_rotation") {
		t.Fatalf("commit before prepare: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Prepare generates hub.next.*, sets fp_next, triggers broadcast AFTER unlocking RotateMu.
	rec = postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare})
	if rec.Code != http.StatusOK {
		t.Fatalf("prepare HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var prepResp TLSRotateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prepResp); err != nil {
		t.Fatal(err)
	}
	if prepResp.State != linkwire.TLSRotationPrepared || prepResp.FP != fp1 || !link.ValidPin(prepResp.FPNext) || prepResp.FPNext == fp1 {
		t.Fatalf("unexpected prepare response: %+v", prepResp)
	}
	if changes != 1 || !unlockedDuringOnChanged {
		t.Fatalf("expected 1 unlocked broadcast after prepare, got changes=%d unlocked=%v", changes, unlockedDuringOnChanged)
	}

	// 4. Status reflects prepared state.
	rec = httptest.NewRecorder()
	ServeTLSStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/tls/status", nil), deps)
	var stPrep TLSStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &stPrep); err != nil {
		t.Fatal(err)
	}
	if stPrep.State != linkwire.TLSRotationPrepared || stPrep.FPNext != prepResp.FPNext || stPrep.PreparedAt.IsZero() {
		t.Fatalf("unexpected prepared status: %+v", stPrep)
	}

	// 5. Commit promotes cert2 in memory, backs up hub.prev.*, clears fp_next, triggers broadcast.
	rec = postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationCommit})
	if rec.Code != http.StatusOK {
		t.Fatalf("commit HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var commitResp TLSRotateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &commitResp); err != nil {
		t.Fatal(err)
	}
	if commitResp.State != linkwire.TLSRotationIdle || commitResp.FP != prepResp.FPNext || commitResp.PreviousFP != fp1 || commitResp.FPNext != "" {
		t.Fatalf("unexpected commit response: %+v", commitResp)
	}
	if curFP != prepResp.FPNext || curFPNext != "" || changes != 2 {
		t.Fatalf("post-commit state curFP=%q curFPNext=%q changes=%d", curFP, curFPNext, changes)
	}

	// 6. Prepare -> Abort clears staged files and fp_next.
	rec = postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare})
	if rec.Code != http.StatusOK {
		t.Fatalf("second prepare HTTP %d: %s", rec.Code, rec.Body.String())
	}
	rec = postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationAbort})
	if rec.Code != http.StatusOK {
		t.Fatalf("abort HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if curFPNext != "" || changes != 4 {
		t.Fatalf("post-abort state curFPNext=%q changes=%d", curFPNext, changes)
	}
}

func TestServeTLSRotateValidationStrictJSONExternalAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	ext1 := filepath.Join(t.TempDir(), "ext1")
	ext2 := filepath.Join(t.TempDir(), "ext2")
	now := time.Now().UTC().Truncate(time.Second)
	c1, fp1, err := link.LoadOrCreateHubTLS(ext1, []string{"hub.example.com"}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fp2, err := link.LoadOrCreateHubTLS(ext2, []string{"hub.example.com"}, now)
	if err != nil {
		t.Fatal(err)
	}
	// External certbot-style symlink + 0640 group-readable key must work in external TLS mode!
	if err := os.Chmod(filepath.Join(ext2, "hub.key"), 0o640); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(t.TempDir(), "live")
	if err := os.MkdirAll(symDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symCert := filepath.Join(symDir, "fullchain.pem")
	symKey := filepath.Join(symDir, "privkey.pem")
	if err := os.Symlink(filepath.Join(ext2, "hub.crt"), symCert); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ext2, "hub.key"), symKey); err != nil {
		t.Fatal(err)
	}

	certPath := filepath.Join(dir, "active.crt")
	keyPath := filepath.Join(dir, "active.key")
	copyTLSFile(t, filepath.Join(ext1, "hub.crt"), certPath, 0o600)
	copyTLSFile(t, filepath.Join(ext1, "hub.key"), keyPath, 0o640)

	curCert, curFP, curFPNext := &c1, fp1, ""
	deps := TLSHandlerDeps{
		Dir:      dir,
		CertFile: certPath,
		KeyFile:  keyPath,
		Now:      func() time.Time { return now },
		Snapshot: func() (int, *tls.Certificate, string, string, string) { return 18662, curCert, curFP, curFPNext, "" },
		SetFPNext: func(fpNext string) {
			curFPNext = fpNext
		},
		ApplyCommit: func(cert *tls.Certificate, newFP string) {
			curCert, curFP, curFPNext = cert, newFP, ""
		},
	}

	// Item 9: Unknown JSON field must return 400 (DisallowUnknownFields).
	rawReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/tls/rotate", bytes.NewBufferString(`{"action":"prepare","unknown_field":true}`))
	rawReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ServeTLSRotate(rec, rawReq, deps)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown JSON field: got HTTP %d %s, want 400", rec.Code, rec.Body.String())
	}

	// Bad action / mismatched flags.
	if rec := postRotate(deps, TLSRotateRequest{Action: "bogus"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus action: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationCommit, CertFile: certPath, KeyFile: keyPath}); rec.Code != http.StatusBadRequest {
		t.Fatalf("commit with cert/key: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare, CertFile: certPath}); rec.Code != http.StatusBadRequest {
		t.Fatalf("prepare with only cert: %d %s", rec.Code, rec.Body.String())
	}
	// External TLS without --cert/--key refused.
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "external_tls_requires_files") {
		t.Fatalf("external prepare without files: %d %s", rec.Code, rec.Body.String())
	}
	// Prepare with same key refused.
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare, CertFile: certPath, KeyFile: keyPath}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "same_pin") {
		t.Fatalf("prepare same pin: %d %s", rec.Code, rec.Body.String())
	}
	// Prepare with non-existent external cert returns 400 invalid_tls_files (client input error, not 500).
	if rec := postRotate(deps, TLSRotateRequest{
		Action: linkwire.TLSRotationPrepare, CertFile: filepath.Join(dir, "missing.crt"), KeyFile: filepath.Join(dir, "missing.key"),
	}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_tls_files") {
		t.Fatalf("missing external cert: %d %s", rec.Code, rec.Body.String())
	}
	// Prepare with symlink + 0640 key succeeds AND does NOT copy private key to tls/hub.next.key!
	if rec := postRotate(deps, TLSRotateRequest{
		Action: linkwire.TLSRotationPrepare, CertFile: symCert, KeyFile: symKey,
	}); rec.Code != http.StatusOK || curFPNext != fp2 {
		t.Fatalf("external symlink/0640 prepare: %d %s curFPNext=%q", rec.Code, rec.Body.String(), curFPNext)
	}
	if _, err := os.Stat(filepath.Join(dir, "tls", "hub.next.key")); !os.IsNotExist(err) {
		t.Fatal("external mode copied private key into tls/hub.next.key")
	}
	// Commit before swapping active external files fails with same_pin.
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationCommit}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "same_pin") {
		t.Fatalf("external commit before file swap: %d %s", rec.Code, rec.Body.String())
	}
	// Swap external files to ext2; commit after expiry returns 400 invalid_tls_files.
	copyTLSFile(t, filepath.Join(ext2, "hub.crt"), certPath, 0o600)
	copyTLSFile(t, filepath.Join(ext2, "hub.key"), keyPath, 0o640)
	expiredDeps := deps
	expiredDeps.Now = func() time.Time { return now.Add(400 * 24 * time.Hour) }
	if rec := postRotate(expiredDeps, TLSRotateRequest{Action: linkwire.TLSRotationCommit}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_tls_files") {
		t.Fatalf("external commit expired cert: %d %s", rec.Code, rec.Body.String())
	}
	// Commit within validity succeeds.
	if rec := postRotate(deps, TLSRotateRequest{Action: linkwire.TLSRotationCommit}); rec.Code != http.StatusOK || curFP != fp2 || curFPNext != "" {
		t.Fatalf("external commit after file swap: %d %s curFP=%q curFPNext=%q", rec.Code, rec.Body.String(), curFP, curFPNext)
	}

	// Item 9: port == 0 reports enabled=false, state=idle, zeroed fp/fp_next on status, and 409 tls_disabled on rotate.
	disabled := deps
	disabled.Snapshot = func() (int, *tls.Certificate, string, string, string) { return 0, &c1, fp1, fp2, "" }
	rec = httptest.NewRecorder()
	ServeTLSStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/tls/status", nil), disabled)
	var disSt TLSStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &disSt); err != nil {
		t.Fatal(err)
	}
	if disSt.Enabled || disSt.State != linkwire.TLSRotationIdle || disSt.FP != "" || disSt.FPNext != "" {
		t.Fatalf("disabled status leaked pins or state: %+v", disSt)
	}
	if rec := postRotate(disabled, TLSRotateRequest{Action: linkwire.TLSRotationPrepare}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "tls_disabled") {
		t.Fatalf("disabled TLS rotate: %d %s", rec.Code, rec.Body.String())
	}

	// Item 9: server/OS I/O error maps to 500 tls_rotate_failed.
	ioDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(ioDir, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	ioDeps := deps
	ioDeps.Dir = ioDir
	ioDeps.CertFile, ioDeps.KeyFile = "", ""
	if rec := postRotate(ioDeps, TLSRotateRequest{Action: linkwire.TLSRotationPrepare}); rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "tls_rotate_failed") {
		t.Fatalf("filesystem I/O error should return 500, got %d %s", rec.Code, rec.Body.String())
	}

	// Item 12: corrupt/incomplete staged hub.next.* surfaces rotation_error in status JSON.
	corruptDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(corruptDir, "tls"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "tls", "hub.next.crt"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptDeps := TLSHandlerDeps{
		Dir:      corruptDir,
		Snapshot: func() (int, *tls.Certificate, string, string, string) { return 18662, &c1, fp1, "", "" },
	}
	rec = httptest.NewRecorder()
	ServeTLSStatus(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/tls/status", nil), corruptDeps)
	var corSt TLSStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &corSt); err != nil {
		t.Fatal(err)
	}
	if corSt.RotationDiagnostic == "" {
		t.Fatalf("expected rotation_error diagnostic for corrupt hub.next.crt, got %+v", corSt)
	}
}

func TestSelectPairViaWithNextScrubAndAndroidQueryCompat(t *testing.T) {
	now := time.Now().UTC()
	_, fpA1, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "a1"), []string{"a.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fpA2, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "a2"), []string{"a.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fpB1, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "b1"), []string{"b.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fpB2, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "b2"), []string{"b.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Valid fp_next preserved; malformed fp_next scrubbed; reverse-proxied hostname has empty pin slots.
	members := []PairViaMember{
		NewPairViaMember([]string{"https://203.0.113.10:18662"}, 18662, fpA1).WithFPNext(fpA2),
		NewPairViaMember([]string{"https://203.0.113.11:18662"}, 18662, fpB1).WithFPNext("bad-pin"),
		NewPairViaMember([]string{"https://proxy.example.com"}, 18662, fpB1).WithFPNext(fpB2),
	}
	via, viaFP, viaFPNext := SelectPairViaWithNext(members, 2, 4)
	if len(via) != 3 || len(viaFP) != 3 || len(viaFPNext) != 3 {
		t.Fatalf("got via=%v viaFP=%v viaFPNext=%v", via, viaFP, viaFPNext)
	}
	if viaFP[0] != fpA1 || viaFPNext[0] != fpA2 || viaFP[1] != fpB1 || viaFPNext[1] != "" || viaFP[2] != "" || viaFPNext[2] != "" {
		t.Fatalf("unexpected pin alignment: viaFP=%v viaFPNext=%v", viaFP, viaFPNext)
	}
	entries := LinkEntriesWithNext(via, viaFP, viaFPNext)
	if len(entries) != 3 || entries[0].FP != fpA1 || entries[0].FPNext != fpA2 || entries[1].FPNext != "" || entries[2].FPNext != "" {
		t.Fatalf("unexpected link entries: %+v", entries)
	}

	// Item 8: Android N/N-1 persona://pair query compatibility!
	// 1. Single via with staged fp_next -> emits 1 via_fp_next on persona://pair.
	qSingle := url.Values{}
	AppendPairViaQuery(qSingle, []string{"https://203.0.113.10:18662"}, []string{fpA1}, []string{fpA2}, false)
	if got := qSingle["via_fp_next"]; len(got) != 1 || got[0] != fpA2 {
		t.Fatalf("single-via persona://pair via_fp_next = %v, want [%s]", got, fpA2)
	}
	// 2. Multi-via on persona://pair -> emits ZERO via_fp_next keys so N-1 Android HubPairingLink never rejects!
	qMultiPair := url.Values{}
	AppendPairViaQuery(qMultiPair, []string{"https://203.0.113.10:18662", "https://203.0.113.11:18662"}, []string{fpA1, fpB1}, []string{fpA2, fpB2}, false)
	if got := qMultiPair["via_fp_next"]; len(got) != 0 {
		t.Fatalf("multi-via persona://pair must omit via_fp_next for Android N-1 compat, got %v", got)
	}
	// 3. Multi-via on persona://link -> emits all aligned via_fp_next slots.
	qMultiLink := url.Values{}
	AppendPairViaQuery(qMultiLink, []string{"https://203.0.113.10:18662", "https://203.0.113.11:18662"}, []string{fpA1, fpB1}, []string{fpA2, fpB2}, true)
	if got := qMultiLink["via_fp_next"]; len(got) != 2 || got[0] != fpA2 || got[1] != fpB2 {
		t.Fatalf("multi-via persona://link via_fp_next = %v, want [%s %s]", got, fpA2, fpB2)
	}

	// Without any staged fp_next, viaFPNext is nil (omitted on wire).
	_, _, noneNext := SelectPairViaWithNext([]PairViaMember{
		NewPairViaMember([]string{"https://203.0.113.10:18662"}, 18662, fpA1),
	}, 2, 4)
	if noneNext != nil {
		t.Fatalf("expected nil viaFPNext when idle, got %v", noneNext)
	}
}

func TestNetworkViewUsesAtomicTLSPins(t *testing.T) {
	called := 0
	a := New(Deps{
		Listen:         ":18660",
		Public:         func() PublicView { return PublicView{TLSListen: ":18662"} },
		Security:       func() SecurityView { return SecurityView{} },
		File:           func() AdminConfig { return AdminConfig{Access: AccessLoopback} },
		Env:            func() *AdminConfig { return nil },
		Disk:           func() (*DiskConfigView, error) { return nil, nil },
		Scope:          func() AdminScope { return AdminScope{Access: AccessLoopback} },
		TLSPins:        func() (int, string, string) { called++; return 18662, "fp-cur", "fp-nxt" },
		Endpoints:      func() []EndpointView { return nil },
		RequestLang:    func(*http.Request) i18n.Lang { return i18n.En },
		PendingRestart: func(i18n.Lang) RestartView { return RestartView{} },
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/network", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	view := a.NetworkView(req)
	tlsObj, ok := view["tls"].(map[string]any)
	if !ok || called != 1 || tlsObj["fp"] != "fp-cur" || tlsObj["fp_next"] != "fp-nxt" {
		t.Fatalf("NetworkView atomic TLSPins: called=%d tls=%#v", called, view["tls"])
	}
}

func TestTLSRotateBlockedDuringDRQuarantine(t *testing.T) {
	if AllowedAdminWriteDuringDR("/api/v1/admin/cli/tls/rotate") {
		t.Fatal("CLI TLS rotate must be refused while DR quarantine is active")
	}
	if AllowedAdminWriteDuringDR("/api/v1/admin/tls/rotate") {
		t.Fatal("admin TLS rotate must be refused while DR quarantine is active")
	}
}

func postRotate(deps TLSHandlerDeps, req TLSRotateRequest) *httptest.ResponseRecorder {
	b, _ := json.Marshal(req)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/tls/rotate", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ServeTLSRotate(rec, r, deps)
	return rec
}

func copyTLSFile(t *testing.T, src, dst string, perm os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, perm); err != nil {
		t.Fatal(err)
	}
}
