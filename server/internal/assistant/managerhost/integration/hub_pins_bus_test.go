package integration_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestPinnedBusHubSurvivesTLSRotationReconnectAndRestart verifies the full live assistant.BusHub path:
// manager starts pinned to fp1, receives prepare (fp1, fp2) over devices.config (persisting fingerprint_next),
// rejects an unknown announced fp, survives a hub TLS cert hot-swap to fp2 + forced WS reconnect,
// promotes manager.json to (fp2, "") on reconnect hello, and reconnects cleanly after a full restart.
func TestPinnedBusHubSurvivesTLSRotationReconnectAndRestart(t *testing.T) {
	now := time.Now().UTC()
	cert1, fp1, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls1"), []string{"127.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cert2, fp2, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls2"), []string{"127.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fpEvil, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls-evil"), []string{"127.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}

	var activeCert atomic.Pointer[tls.Certificate]
	activeCert.Store(&cert1)

	var pinMu sync.Mutex
	curHubFP, curHubFPNext := fp1, ""
	setHubPins := func(fp, fpNext string) {
		pinMu.Lock()
		curHubFP, curHubFPNext = fp, fpNext
		pinMu.Unlock()
	}

	connReady := make(chan *rpc.Peer, 8)
	mux := http.NewServeMux()
	mux.HandleFunc(bus.Path, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer jb_mgr" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				pinMu.Lock()
				fp, fpNext := curHubFP, curHubFPNext
				pinMu.Unlock()
				return map[string]any{
					"owner": "owner",
					"devices": devicewire.Config{
						HubID:     "hub-1",
						HubFP:     fp,
						HubFPNext: fpNext,
					},
				}, nil
			}
			return map[string]any{}, nil
		}
		select {
		case connReady <- peer:
		case <-r.Context().Done():
			return
		}
		_ = peer.Serve(r.Context(), conn)
	})
	mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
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

	mgrDir := t.TempDir()
	cfgPath := filepath.Join(mgrDir, managerconf.ManagerFile)
	if err := managerconf.WriteManagerConfig(mgrDir, managerconf.ManagerConfig{
		ID:          "mgr-1",
		Hub:         hubURL,
		HubID:       "hub-1",
		Token:       "jb_mgr",
		Fingerprint: fp1,
	}); err != nil {
		t.Fatal(err)
	}

	pinUpdated := make(chan [2]string, 8)
	startManager := func(ctx context.Context) (*assistant.BusHub, chan error) {
		cfg, err := managerconf.ReadManagerConfig(mgrDir)
		if err != nil {
			t.Fatalf("ReadManagerConfig: %v", err)
		}
		noopLog := func(string, ...any) {}
		httpClient, rawOnPins := managerhost.PinnedHubClient(cfg.Hub, cfg.Token, cfg.Fingerprint, cfg.FingerprintNext, cfgPath, noopLog)
		onPins := func(fp, fpNext string) {
			rawOnPins(fp, fpNext)
			if cur, rErr := managerconf.ReadManagerConfig(mgrDir); rErr == nil {
				select {
				case pinUpdated <- [2]string{cur.Fingerprint, cur.FingerprintNext}:
				default:
				}
			}
		}
		bh := assistant.NewBusHub(assistant.BusOptions{
			ID:         cfg.ID,
			Hub:        cfg.Hub,
			Token:      cfg.Token,
			HTTPClient: httpClient,
			OnHubPins:  onPins,
			Deploy:     "external",
			Backoff:    20 * time.Millisecond,
			Logf:       noopLog,
		})
		svc := assistant.New(assistant.Options{Hub: bh, Logf: noopLog, ID: cfg.ID, Modules: []modapi.Module{}})
		done := make(chan error, 1)
		go func() {
			done <- bh.Serve(ctx, svc)
		}()
		return bh, done
	}

	waitPeer := func(label string) *rpc.Peer {
		select {
		case p := <-connReady:
			return p
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for %s bus peer", label)
			return nil
		}
	}
	waitDiskPins := func(wantFP, wantNext string) {
		deadline := time.After(10 * time.Second)
		for {
			if cur, err := managerconf.ReadManagerConfig(mgrDir); err == nil && cur.Fingerprint == wantFP && cur.FingerprintNext == wantNext {
				return
			}
			select {
			case <-pinUpdated:
			case <-deadline:
				cur, err := managerconf.ReadManagerConfig(mgrDir)
				t.Fatalf("timed out waiting for manager.json pins (%q, %q); got %+v err=%v", wantFP, wantNext, cur, err)
			}
		}
	}

	// 1. Start manager #1 pinned to fp1.
	ctx1, cancel1 := context.WithCancel(context.Background())
	bh1, done1 := startManager(ctx1)
	peer1 := waitPeer("initial")
	if err := bh1.WaitConnected(ctx1); err != nil {
		t.Fatalf("WaitConnected initial: %v", err)
	}

	// Drain initial hello notification if queued.
	for len(pinUpdated) > 0 {
		<-pinUpdated
	}

	// 2. Hub prepares fp2 -> sends devices.config; manager persists fingerprint_next=fp2.
	setHubPins(fp1, fp2)
	if err := peer1.Notify(devicewire.EventConfig, devicewire.Config{HubID: "hub-1", HubFP: fp1, HubFPNext: fp2}); err != nil {
		t.Fatalf("notify prepare: %v", err)
	}
	waitDiskPins(fp1, fp2)

	// 3. Adversarial unknown announcedFP via devices.config MUST be rejected.
	if err := peer1.Notify(devicewire.EventConfig, devicewire.Config{HubID: "hub-1", HubFP: fpEvil, HubFPNext: fp1}); err != nil {
		t.Fatalf("notify rogue: %v", err)
	}
	select {
	case got := <-pinUpdated:
		if got[0] != fp1 || got[1] != fp2 {
			t.Fatalf("rogue devices.config altered pins to %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for rogue devices.config delivery")
	}

	// 4. Hub commits cert2 and drops the existing WS connection -> live BusHub reconnects against cert2!
	setHubPins(fp2, "")
	activeCert.Store(&cert2)
	peer1.Close(errors.New("simulate disconnect after tls commit"))

	_ = waitPeer("reconnected-after-commit")
	waitDiskPins(fp2, "")

	// Stop manager #1 cleanly.
	cancel1()
	<-done1

	// 5. Simulate full process restart reading manager.json (now promoted to fp2) -> connects cleanly to cert2!
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	bh2, done2 := startManager(ctx2)
	_ = waitPeer("restarted")
	if err := bh2.WaitConnected(ctx2); err != nil {
		t.Fatalf("WaitConnected after restart: %v", err)
	}
	cancel2()
	<-done2
}

// TestBusHubDevicesConfigBeforeOnHelloPreservesNewerPins verifies that a devices.config event delivered
// on the same connection before manager.hello completes is never overwritten by the older hello snapshot
// (both prepare-before-hello and abort-before-hello).
func TestBusHubDevicesConfigBeforeOnHelloPreservesNewerPins(t *testing.T) {
	now := time.Now().UTC()
	cert1, fp1, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls1"), []string{"127.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cert2, fp2, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls2"), []string{"127.0.0.1"}, now)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		initFPNext     string
		configFPNext   string
		helloFPNext    string
		wantFPNext     string
		wantCert2Valid bool
	}{
		{
			name:           "prepare_before_hello_preserved",
			initFPNext:     "",
			configFPNext:   fp2,
			helloFPNext:    "",
			wantFPNext:     fp2,
			wantCert2Valid: true,
		},
		{
			name:           "abort_before_hello_preserved",
			initFPNext:     fp2,
			configFPNext:   "",
			helloFPNext:    fp2,
			wantFPNext:     "",
			wantCert2Valid: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var activeCert atomic.Pointer[tls.Certificate]
			activeCert.Store(&cert1)

			configApplied := make(chan struct{}, 2)
			mux := http.NewServeMux()
			mux.HandleFunc(bus.Path, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer jb_mgr" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
				conn := bus.NewConn(r.Context(), ws)
				peer := rpc.New("test-hub", conn)
				peer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
					if method == assistantwire.MethodHello {
						// Deliver newer devices.config BEFORE answering manager.hello with the older snapshot.
						if err := peer.Notify(devicewire.EventConfig, devicewire.Config{
							HubID:     "hub-1",
							HubFP:     fp1,
							HubFPNext: tc.configFPNext,
						}); err != nil {
							return nil, err
						}
						select {
						case <-configApplied:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
						return map[string]any{
							"owner": "owner",
							"devices": devicewire.Config{
								HubID:     "hub-1",
								HubFP:     fp1,
								HubFPNext: tc.helloFPNext,
							},
						}, nil
					}
					return map[string]any{}, nil
				}
				_ = peer.Serve(r.Context(), conn)
			})
			mux.HandleFunc("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"ok":true}`))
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

			mgrDir := t.TempDir()
			cfgPath := filepath.Join(mgrDir, managerconf.ManagerFile)
			if err := managerconf.WriteManagerConfig(mgrDir, managerconf.ManagerConfig{
				ID:              "mgr-race",
				Hub:             hubURL,
				HubID:           "hub-1",
				Token:           "jb_mgr",
				Fingerprint:     fp1,
				FingerprintNext: tc.initFPNext,
			}); err != nil {
				t.Fatal(err)
			}

			noopLog := func(string, ...any) {}
			httpClient, rawOnPins := managerhost.PinnedHubClient(hubURL, "jb_mgr", fp1, tc.initFPNext, cfgPath, noopLog)
			var onPinsCalls atomic.Int32
			onPins := func(fp, fpNext string) {
				rawOnPins(fp, fpNext)
				if onPinsCalls.Add(1) == 1 {
					select {
					case configApplied <- struct{}{}:
					default:
					}
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			bh := assistant.NewBusHub(assistant.BusOptions{
				ID:         "mgr-race",
				Hub:        hubURL,
				Token:      "jb_mgr",
				HTTPClient: httpClient,
				OnHubPins:  onPins,
				Deploy:     "external",
				Backoff:    20 * time.Millisecond,
				Logf:       noopLog,
			})
			svc := assistant.New(assistant.Options{Hub: bh, Logf: noopLog, ID: "mgr-race", Modules: []modapi.Module{}})
			done := make(chan error, 1)
			go func() { done <- bh.Serve(ctx, svc) }()

			if err := bh.WaitConnected(ctx); err != nil {
				t.Fatalf("WaitConnected: %v", err)
			}

			// Verify manager.hello did NOT invoke OnHubPins a second time with the stale snapshot.
			if gotCalls := onPinsCalls.Load(); gotCalls != 1 {
				t.Fatalf("OnHubPins called %d times, want 1 (stale hello must be skipped)", gotCalls)
			}
			got, err := managerconf.ReadManagerConfig(mgrDir)
			if err != nil {
				t.Fatalf("ReadManagerConfig: %v", err)
			}
			if got.Fingerprint != fp1 || got.FingerprintNext != tc.wantFPNext {
				t.Fatalf("persisted pins = (%q, %q), want (%q, %q)", got.Fingerprint, got.FingerprintNext, fp1, tc.wantFPNext)
			}

			// Verify live HTTP client trust matches the newer devices.config state against cert2.
			activeCert.Store(&cert2)
			httpClient.CloseIdleConnections()
			resp, err := httpClient.Get(hubURL + "/api/v1/health")
			if tc.wantCert2Valid {
				if err != nil {
					t.Fatalf("expected live client to trust cert2 after prepare-before-hello: %v", err)
				}
				resp.Body.Close()
			} else if err == nil {
				resp.Body.Close()
				t.Fatal("expected live client to reject cert2 after abort-before-hello")
			}

			cancel()
			<-done
		})
	}
}
