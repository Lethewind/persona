package managerhost

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
)

func genTestHubCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tls")
	cert, fp, err := link.LoadOrCreateHubTLS(dir, []string{"127.0.0.1"}, time.Now().UTC())
	if err != nil {
		t.Fatalf("LoadOrCreateHubTLS: %v", err)
	}
	return cert, fp
}

func startSwappableHubServer(t *testing.T, initial tls.Certificate) (string, *atomic.Pointer[tls.Certificate]) {
	t.Helper()
	var active atomic.Pointer[tls.Certificate]
	active.Store(&initial)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc(bus.Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jb_tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_, _, _ = ws.Read(r.Context())
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return active.Load(), nil
		},
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(tlsLn) }()
	t.Cleanup(func() { _ = httpSrv.Close() })
	return "https://" + ln.Addr().String(), &active
}

func assertHealthOK(t *testing.T, client *http.Client, baseURL string) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/v1/health")
	if err != nil {
		t.Fatalf("GET /api/v1/health failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/health status = %d, want 200", resp.StatusCode)
	}
}

func assertHealthFail(t *testing.T, client *http.Client, baseURL string) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/v1/health")
	if err == nil {
		resp.Body.Close()
		t.Fatalf("expected TLS pin failure, got HTTP %d", resp.StatusCode)
	}
}

func TestPinnedHubClientRotationAndRestartLifecycle(t *testing.T) {
	cert1, fp1 := genTestHubCert(t)
	cert2, fp2 := genTestHubCert(t)
	_, fpEvil := genTestHubCert(t)

	hubURL, activeCert := startSwappableHubServer(t, cert1)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, managerconf.ManagerFile)
	if err := managerconf.WriteManagerConfig(dir, managerconf.ManagerConfig{
		ID:          "mgr-rot",
		Hub:         hubURL,
		HubID:       "hub-1",
		Token:       "jb_tok",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatalf("WriteManagerConfig: %v", err)
	}
	// Add an unrelated section to prove pin persistence never clobbers manager sections.
	if err := managerconf.Edit(cfgPath, func(o *managerconf.Object) error {
		return o.Set("google", map[string]string{"client_id": "keep-me"})
	}); err != nil {
		t.Fatalf("Edit section: %v", err)
	}

	// (a) Start pinned to fp1: HTTP health and WS TokenTaken succeed against cert1.
	client, onHubPins := PinnedHubClient(hubURL, "jb_tok", fp1, "", cfgPath, t.Logf)
	if client == nil || onHubPins == nil {
		t.Fatal("PinnedHubClient returned nil for pinned manager")
	}
	assertHealthOK(t, client, hubURL)
	if err := TokenTaken(context.Background(), hubURL, "jb_tok", client, t.Logf); err != nil {
		t.Fatalf("TokenTaken against cert1: %v", err)
	}

	// (b) Prepare (fp1, fp2) delivered via devices.config: persists fingerprint_next=fp2.
	prepFP, prepNext, ok := DecodeDevicesPins(json.RawMessage(`{"hub_fp":"`+fp1+`","hub_fp_next":"`+fp2+`"}`), false)
	if !ok || prepFP != fp1 || prepNext != fp2 {
		t.Fatalf("DecodeDevicesPins(prepare) = (%q, %q, %v)", prepFP, prepNext, ok)
	}
	onHubPins(prepFP, prepNext)

	got, err := managerconf.ReadManagerConfig(dir)
	if err != nil {
		t.Fatalf("ReadManagerConfig after prepare: %v", err)
	}
	if got.Fingerprint != fp1 || got.FingerprintNext != fp2 {
		t.Fatalf("after prepare manager.json pins = (%q, %q), want (%q, %q)", got.Fingerprint, got.FingerprintNext, fp1, fp2)
	}

	// (c) Anti-MITM: unknown announcedFP (even with fp_next=fp1) MUST be strictly rejected.
	onHubPins(fpEvil, "")
	onHubPins(fpEvil, fp1)
	got, err = managerconf.ReadManagerConfig(dir)
	if err != nil || got.Fingerprint != fp1 || got.FingerprintNext != fp2 {
		t.Fatalf("rogue announcement mutated pins: %+v err=%v", got, err)
	}

	// (d) Hub commits cert2: live HTTP + WS bus dials immediately succeed against cert2.
	activeCert.Store(&cert2)
	client.CloseIdleConnections()
	assertHealthOK(t, client, hubURL)
	if err := TokenTaken(context.Background(), hubURL, "jb_tok", client, t.Logf); err != nil {
		t.Fatalf("live TokenTaken against cert2 before commit event: %v", err)
	}

	// Commit announcement promotes manager.json to (fp2, "") and retires fp1.
	commitFP, commitNext, ok := DecodeDevicesPins(json.RawMessage(`{"devices":{"hub_fp":"`+fp2+`"}}`), true)
	if !ok || commitFP != fp2 || commitNext != "" {
		t.Fatalf("DecodeDevicesPins(hello commit) = (%q, %q, %v)", commitFP, commitNext, ok)
	}
	onHubPins(commitFP, commitNext)

	got, err = managerconf.ReadManagerConfig(dir)
	if err != nil {
		t.Fatalf("ReadManagerConfig after commit: %v", err)
	}
	if got.Fingerprint != fp2 || got.FingerprintNext != "" {
		t.Fatalf("after commit manager.json pins = (%q, %q), want (%q, \"\")", got.Fingerprint, got.FingerprintNext, fp2)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), `"fingerprint_next"`) {
		t.Fatalf("fingerprint_next should be omitted after commit: %s", raw)
	}
	if !strings.Contains(string(raw), `"keep-me"`) {
		t.Fatalf("unrelated section lost after pin update: %s", raw)
	}

	// Old cert1 is now rejected after promotion to fp2.
	activeCert.Store(&cert1)
	client.CloseIdleConnections()
	assertHealthFail(t, client, hubURL)

	// (e) Simulated full process restart reading persisted manager.json connects cleanly to cert2.
	activeCert.Store(&cert2)
	restartedCfg, err := managerconf.ReadManagerConfig(dir)
	if err != nil {
		t.Fatalf("ReadManagerConfig on restart: %v", err)
	}
	restartedClient, _ := PinnedHubClient(restartedCfg.Hub, restartedCfg.Token, restartedCfg.Fingerprint, restartedCfg.FingerprintNext, cfgPath, t.Logf)
	assertHealthOK(t, restartedClient, hubURL)
	if err := TokenTaken(context.Background(), restartedCfg.Hub, restartedCfg.Token, restartedClient, t.Logf); err != nil {
		t.Fatalf("TokenTaken after restart: %v", err)
	}
}

func TestPinnedHubClientOfflineCommitRestartAbortAndRejoinGuard(t *testing.T) {
	cert1, fp1 := genTestHubCert(t)
	cert2, fp2 := genTestHubCert(t)
	_, fp3 := genTestHubCert(t)

	hubURL, activeCert := startSwappableHubServer(t, cert2) // hub already committed cert2 while manager was down

	home := t.TempDir()
	// Built-in service binding persisted during prepare (fp1, fp2), then hub committed cert2 offline.
	if err := managerconf.WriteBinding(home, managerconf.Binding{
		Hub:             hubURL,
		HubID:           "hub-1",
		Token:           "jb_tok",
		Fingerprint:     fp1,
		FingerprintNext: fp2,
	}); err != nil {
		t.Fatalf("WriteBinding: %v", err)
	}
	b, err := managerconf.ReadBinding(home)
	if err != nil || b.Fingerprint != fp1 || b.FingerprintNext != fp2 {
		t.Fatalf("ReadBinding = %+v err=%v", b, err)
	}
	cfgPath := managerconf.DefaultFile(home)
	// Startup TokenTaken with dual pins succeeds against cert2 immediately.
	if err := TokenTaken(context.Background(), b.Hub, b.Token, link.Pinned(b.Fingerprint, b.FingerprintNext), t.Logf); err != nil {
		t.Fatalf("startup TokenTaken with dual binding pins: %v", err)
	}
	client, onHubPins := PinnedHubClient(b.Hub, b.Token, b.Fingerprint, b.FingerprintNext, cfgPath, t.Logf)
	assertHealthOK(t, client, hubURL)

	// manager.hello promotes binding on disk to (fp2, "").
	onHubPins(fp2, "")
	b, err = managerconf.ReadBinding(home)
	if err != nil || b.Fingerprint != fp2 || b.FingerprintNext != "" {
		t.Fatalf("ReadBinding after hello promotion = %+v err=%v", b, err)
	}

	// Stage fp3 then abort -> fingerprint_next cleared and cert1 still rejected.
	onHubPins(fp2, fp3)
	b, err = managerconf.ReadBinding(home)
	if err != nil || b.FingerprintNext != fp3 {
		t.Fatalf("stage fp3 failed: %+v err=%v", b, err)
	}
	onHubPins(fp2, "")
	b, err = managerconf.ReadBinding(home)
	if err != nil || b.Fingerprint != fp2 || b.FingerprintNext != "" {
		t.Fatalf("abort fp3 failed: %+v err=%v", b, err)
	}

	// Concurrent re-join changes token on disk -> stale manager onHubPins MUST NOT overwrite new binding.
	if err := managerconf.WriteBinding(home, managerconf.Binding{
		Hub:         hubURL,
		HubID:       "hub-1",
		Token:       "jb_rejoined",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatalf("WriteBinding rejoin: %v", err)
	}
	onHubPins(fp2, fp3)
	b, err = managerconf.ReadBinding(home)
	if err != nil || b.Token != "jb_rejoined" || b.Fingerprint != fp1 || b.FingerprintNext != "" {
		t.Fatalf("stale onHubPins clobbered concurrent rejoin: %+v err=%v", b, err)
	}
	activeCert.Store(&cert1)
	client.CloseIdleConnections()
	assertHealthFail(t, client, hubURL)
}

func TestExternalHubFingerprintNextEnv(t *testing.T) {
	_, fp1 := genTestHubCert(t)
	_, fp2 := genTestHubCert(t)

	t.Setenv("PERSONA_ASSISTANT_HUB", "https://127.0.0.1:18661")
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT", fp1)
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT", fp2)
	hub, gotFP, gotNext, err := ExternalHub("external", "127.0.0.1:18660")
	if err != nil || hub != "https://127.0.0.1:18661" || gotFP != fp1 || gotNext != fp2 {
		t.Fatalf("ExternalHub = (%q, %q, %q, %v)", hub, gotFP, gotNext, err)
	}

	// Same pin as primary clears fp_next.
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT", fp1)
	_, gotFP, gotNext, err = ExternalHub("external", "127.0.0.1:18660")
	if err != nil || gotFP != fp1 || gotNext != "" {
		t.Fatalf("same pin next = (%q, %q, %v)", gotFP, gotNext, err)
	}

	// Malformed next pin rejected.
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT", "not-a-pin")
	if _, _, _, err := ExternalHub("external", "127.0.0.1:18660"); err == nil {
		t.Fatal("expected malformed PERSONA_ASSISTANT_FINGERPRINT_NEXT error")
	}

	// Next pin without primary pin rejected.
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT", "")
	t.Setenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT", fp2)
	if _, _, _, err := ExternalHub("external", "127.0.0.1:18660"); err == nil {
		t.Fatal("expected error when PERSONA_ASSISTANT_FINGERPRINT_NEXT is set without primary")
	}
}

func TestPinnedHubClientSelfHealsAfterTransientDiskFailureAndLogsPromotion(t *testing.T) {
	_, fp1 := genTestHubCert(t)
	_, fp2 := genTestHubCert(t)

	dir := t.TempDir()
	targetDir := filepath.Join(dir, "mounted")
	realPath := filepath.Join(targetDir, managerconf.ManagerFile)
	linkPath := filepath.Join(dir, managerconf.ManagerFile)
	// Point manager.json symlink at an initially unmounted target so prepare write fails transiently.
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}

	var logs []string
	_, onHubPins := PinnedHubClient("https://127.0.0.1:18661", "jb_tok", fp1, "", linkPath, func(format string, args ...any) {
		logs = append(logs, format)
	})
	// 1. Prepare fails transiently on dangling symlink (must not mark persisted).
	onHubPins(fp1, fp2)

	// 2. Mount the target with the original (fp1, "") binding on disk, then commit arrives.
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := managerconf.WriteManagerConfig(targetDir, managerconf.ManagerConfig{
		ID:          "mgr-heal",
		Hub:         "https://127.0.0.1:18661",
		HubID:       "hub-1",
		Token:       "jb_tok",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatal(err)
	}
	onHubPins(fp2, "")

	got, err := managerconf.ReadManagerConfig(targetDir)
	if err != nil || got.Fingerprint != fp2 || got.FingerprintNext != "" {
		t.Fatalf("self-healed manager.json = %+v err=%v", got, err)
	}
	promotedLogged := false
	for _, entry := range logs {
		if strings.Contains(entry, "promoted") {
			promotedLogged = true
		}
	}
	if !promotedLogged {
		t.Fatalf("expected promotion log on self-healed commit, got logs=%v", logs)
	}
}
