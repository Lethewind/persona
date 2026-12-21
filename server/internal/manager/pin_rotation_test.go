package manager

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

func genManagerTestCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	cert, fp, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls"), []string{"127.0.0.1"}, time.Now().UTC())
	if err != nil {
		t.Fatalf("LoadOrCreateHubTLS: %v", err)
	}
	return cert, fp
}

func TestJoinAndProbeTokenSupportDualPinRotation(t *testing.T) {
	cert1, fp1 := genManagerTestCert(t)
	cert2, fp2 := genManagerTestCert(t)
	certEvil, fpEvil := genManagerTestCert(t)

	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&cert1)

	var joinReplyFP, joinReplyNext atomic.Value
	joinReplyFP.Store(fp1)
	joinReplyNext.Store(fp2)

	mux := http.NewServeMux()
	mux.HandleFunc(bus.JoinPath, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code    string `json:"code"`
			Builtin bool   `json:"builtin"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		id := "m-rot"
		if req.Builtin {
			id = assistantwire.AssistantID
		}
		res := map[string]any{
			"id":     id,
			"name":   "Rot",
			"token":  "jb_rot",
			"hub_id": "hub-rot",
		}
		if fp, _ := joinReplyFP.Load().(string); fp != "" {
			res["fp"] = fp
		}
		if next, _ := joinReplyNext.Load().(string); next != "" {
			res["fp_next"] = next
		}
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc(bus.Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jb_rot" {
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
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return activeCert.Load(), nil
		},
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(tlsLn) }()
	defer httpSrv.Close()
	hubURL := "https://" + ln.Addr().String()

	// 1. Standalone Join during hub prepare window persists both Fingerprint and FingerprintNext.
	dir := filepath.Join(t.TempDir(), "mgr")
	_, cfg, err := Join(context.Background(), JoinOptions{
		Hub:         hubURL,
		Code:        "mi_1",
		Dir:         dir,
		Fingerprint: fp1,
		CheckDocker: func(context.Context) error { return nil },
	})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if cfg.Fingerprint != fp1 || cfg.FingerprintNext != fp2 {
		t.Fatalf("Join pins = (%q, %q), want (%q, %q)", cfg.Fingerprint, cfg.FingerprintNext, fp1, fp2)
	}
	onDisk, err := managerconf.ReadManagerConfig(dir)
	if err != nil || onDisk.Fingerprint != fp1 || onDisk.FingerprintNext != fp2 {
		t.Fatalf("ReadManagerConfig = %+v err=%v", onDisk, err)
	}

	// 2. Builtin JoinBuiltin during hub prepare window persists both Fingerprint and FingerprintNext.
	home := t.TempDir()
	b, err := JoinBuiltin(context.Background(), JoinOptions{
		Hub:         hubURL,
		Code:        "mi_2",
		Fingerprint: fp1,
	}, home)
	if err != nil {
		t.Fatalf("JoinBuiltin: %v", err)
	}
	if b.Fingerprint != fp1 || b.FingerprintNext != fp2 {
		t.Fatalf("JoinBuiltin pins = (%q, %q), want (%q, %q)", b.Fingerprint, b.FingerprintNext, fp1, fp2)
	}

	// 3. probeToken succeeds after hub commits cert2 using persisted (fp1, fp2), and rejects certEvil.
	activeCert.Store(&cert2)
	if err := probeToken(context.Background(), onDisk); err != nil {
		t.Fatalf("probeToken against rotated cert2 with dual pins: %v", err)
	}
	activeCert.Store(&certEvil)
	if err := probeToken(context.Background(), onDisk); err == nil {
		t.Fatal("probeToken must reject unknown certEvil")
	}

	// 4. Rogue join reply with unknown fp MUST NOT replace operator-supplied fp1.
	activeCert.Store(&cert1)
	joinReplyFP.Store(fpEvil)
	joinReplyNext.Store("")
	dirRogue := filepath.Join(t.TempDir(), "mgr-rogue")
	_, cfgRogue, err := Join(context.Background(), JoinOptions{
		Hub:         hubURL,
		Code:        "mi_3",
		Dir:         dirRogue,
		Fingerprint: fp1,
		CheckDocker: func(context.Context) error { return nil },
	})
	if err != nil {
		t.Fatalf("Join rogue reply: %v", err)
	}
	if cfgRogue.Fingerprint != fp1 || cfgRogue.FingerprintNext != "" {
		t.Fatalf("rogue join reply corrupted pins: (%q, %q)", cfgRogue.Fingerprint, cfgRogue.FingerprintNext)
	}

	// 5. N-1 join reply omitting fp/fp_next keeps operator-supplied fp1 cleanly.
	joinReplyFP.Store("")
	joinReplyNext.Store("")
	dirLegacy := filepath.Join(t.TempDir(), "mgr-legacy")
	_, cfgLegacy, err := Join(context.Background(), JoinOptions{
		Hub:         hubURL,
		Code:        "mi_4",
		Dir:         dirLegacy,
		Fingerprint: fp1,
		CheckDocker: func(context.Context) error { return nil },
	})
	if err != nil {
		t.Fatalf("Join N-1 reply: %v", err)
	}
	if cfgLegacy.Fingerprint != fp1 || cfgLegacy.FingerprintNext != "" {
		t.Fatalf("N-1 join reply pins = (%q, %q), want (%q, \"\")", cfgLegacy.Fingerprint, cfgLegacy.FingerprintNext, fp1)
	}
}

func TestRunBoundManagerRefreshesRotatedPinsBeforeRevokedProbe(t *testing.T) {
	_, fp1 := genManagerTestCert(t)
	_, fp2 := genManagerTestCert(t)

	dir := t.TempDir()
	if err := managerconf.WriteManagerConfig(dir, managerconf.ManagerConfig{
		ID:          "m-rot",
		Hub:         "https://127.0.0.1:18661",
		HubID:       "hub-1",
		Token:       "jb_tok",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatal(err)
	}

	origRun, origRestart, origPoll, origRetry, origProbe := runManagerWith, restart, revokedPoll, revokedRetry, probeToken
	t.Cleanup(func() {
		runManagerWith, restart, revokedPoll, revokedRetry, probeToken = origRun, origRestart, origPoll, origRetry, origProbe
	})
	restart = nil
	revokedPoll = 5 * time.Millisecond
	revokedRetry = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var runs atomic.Int32
	runManagerWith = func(_ context.Context, _ update.Build, d string, _ assistant.MainHooks) error {
		if runs.Add(1) == 1 {
			// Simulate live TLS rotation persisting (fp2, "") to manager.json while the manager ran,
			// right before the token is revoked.
			cfgPath := filepath.Join(d, managerconf.ManagerFile)
			if _, err := managerconf.UpdateHubPins(cfgPath, "https://127.0.0.1:18661", "jb_tok", fp1, fp1, fp2); err != nil {
				return err
			}
			if _, err := managerconf.UpdateHubPins(cfgPath, "https://127.0.0.1:18661", "jb_tok", fp1, fp2, ""); err != nil {
				return err
			}
			return bus.ErrRevoked
		}
		cancel()
		return context.Canceled
	}

	probed := make(chan [2]string, 1)
	probeToken = func(_ context.Context, c *managerconf.ManagerConfig) error {
		select {
		case probed <- [2]string{c.Fingerprint, c.FingerprintNext}:
		default:
		}
		return nil
	}

	err := newEnv(io.Discard).runBoundManager(ctx, update.Build{}, dir, dir, nil, io.Discard)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("runBoundManager: %v", err)
	}
	select {
	case got := <-probed:
		if got[0] != fp2 || got[1] != "" {
			t.Fatalf("probeToken received stale pins (%q, %q), want (%q, \"\")", got[0], got[1], fp2)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probeToken was not called")
	}
}

func TestRunBuiltinBoundRefreshesRotatedPinsBeforeRevokedProbe(t *testing.T) {
	_, fp1 := genManagerTestCert(t)
	_, fp2 := genManagerTestCert(t)

	home := t.TempDir()
	if err := managerconf.WriteBinding(home, managerconf.Binding{
		Hub:         "https://127.0.0.1:18661",
		HubID:       "hub-1",
		Token:       "jb_builtin",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatal(err)
	}

	origAssist, origRestart, origPoll, origRetry, origProbe := runAssistant, restart, revokedPoll, revokedRetry, probeToken
	t.Cleanup(func() {
		runAssistant, restart, revokedPoll, revokedRetry, probeToken = origAssist, origRestart, origPoll, origRetry, origProbe
	})
	restart = nil
	revokedPoll = 5 * time.Millisecond
	revokedRetry = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var runs atomic.Int32
	runAssistant = func(_ context.Context, _ update.Build, _ io.Reader, _ assistant.MainHooks) error {
		if runs.Add(1) == 1 {
			cfgPath := managerconf.DefaultFile(home)
			if _, err := managerconf.UpdateHubPins(cfgPath, "https://127.0.0.1:18661", "jb_builtin", fp1, fp1, fp2); err != nil {
				return err
			}
			if _, err := managerconf.UpdateHubPins(cfgPath, "https://127.0.0.1:18661", "jb_builtin", fp1, fp2, ""); err != nil {
				return err
			}
			return bus.ErrRevoked
		}
		cancel()
		return context.Canceled
	}

	probed := make(chan [2]string, 1)
	probeToken = func(_ context.Context, c *managerconf.ManagerConfig) error {
		select {
		case probed <- [2]string{c.Fingerprint, c.FingerprintNext}:
		default:
		}
		return nil
	}

	err := runBuiltinBound(ctx, update.Build{}, io.Discard, home, managerconf.DefaultDir(home), nil, nil)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("runBuiltinBound: %v", err)
	}
	select {
	case got := <-probed:
		if got[0] != fp2 || got[1] != "" {
			t.Fatalf("builtin probeToken received stale pins (%q, %q), want (%q, \"\")", got[0], got[1], fp2)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("builtin probeToken was not called")
	}
}

func TestJoinedPinsScrubsMalformedNextAndWhitespacePinFailsClosed(t *testing.T) {
	cert1, fp1 := genManagerTestCert(t)
	// Malformed wantFPNext scrubbed when N-1 hub omits replyFP.
	gotFP, gotNext := joinedPins(" "+fp1+" ", "not-a-pin", "", "")
	if gotFP != fp1 || gotNext != "" {
		t.Fatalf("joinedPins(malformed next) = (%q, %q), want (%q, \"\")", gotFP, gotNext, fp1)
	}
	// Duplicate wantFPNext scrubbed.
	gotFP, gotNext = joinedPins(fp1, fp1, "", "")
	if gotFP != fp1 || gotNext != "" {
		t.Fatalf("joinedPins(duplicate next) = (%q, %q), want (%q, \"\")", gotFP, gotNext, fp1)
	}
	// Whitespace-only Fingerprint in redeem stays fail-closed (never falls back to system CA).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert1}})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"m1","name":"M1","token":"jb_1","hub_id":"h1"}`))
	})}
	go func() { _ = srv.Serve(tlsLn) }()
	defer srv.Close()
	if _, err := redeem(context.Background(), JoinOptions{Fingerprint: "   "}, "https://"+ln.Addr().String(), "mi_1"); err == nil {
		t.Fatal("whitespace-only Fingerprint must fail closed in redeem")
	}
}
