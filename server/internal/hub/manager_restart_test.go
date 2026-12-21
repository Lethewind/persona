package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/managerconf"
)

func managerRestartRequest(t *testing.T, srv *httptest.Server, token, id string, status int) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	path := "/api/v1/managers/" + id + "/restart"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status || json.Unmarshal(data, &out) != nil {
		t.Fatalf("POST %s = %d %s (%v), want %d", path, resp.StatusCode, data, err, status)
	}
	return out
}

func TestExternalManagerRestart(t *testing.T) {
	for _, tc := range []struct {
		name, supervised string
	}{{"manual", ""}, {"supervised", "1"}} {
		t.Run(tc.name, func(t *testing.T) {
			h, srv, _ := newBusHub(t)
			const id = "restart-manager"
			tok := busToken(t, h, id, "External assistant")
			managerHome := shortTempDir(t)
			dsn, drop, err := dbtest.Own(t.Context(), os.Getenv(dbtest.Env))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(drop)
			if err := managerconf.WriteManagerConfig(managerHome, managerconf.ManagerConfig{ID: id, Hub: srv.URL, Token: tok, DatabaseURL: dsn}); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			start := func() (chan struct{}, func() error) {
				t.Helper()
				ctx, stop := context.WithCancel(t.Context())
				cmd := exec.CommandContext(ctx, exe, "-test.run=^$")
				cmd.Env = append(os.Environ(), "PERSONA_TEST_MANAGER_DIR="+managerHome, "PERSONA_HOME="+managerHome,
					"PERSONA_DATABASE_URL=", "PERSONA_ASSISTANT_DEPLOY=service", "PERSONA_SUPERVISED="+tc.supervised,
					"INVOCATION_ID=", "XPC_SERVICE_NAME=")
				cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
				done := make(chan struct{})
				if err := cmd.Start(); err != nil {
					stop()
					t.Fatal(err)
				}
				var exited error
				go func() { exited = cmd.Wait(); close(done) }()
				t.Cleanup(func() { stop(); <-done })
				return done, func() error { <-done; return exited }
			}
			done, exitError := start()
			eventually(t, 30*time.Second, "the external manager connected", func() bool { return h.busConnOf(id) != nil })
			if tc.supervised == "" {
				if out := managerRestartRequest(t, srv, h.cfg.Token, id, http.StatusConflict); out["code"] != "not_supervised" {
					t.Fatalf("manual manager refusal = %v", out)
				}
				select {
				case <-done:
					t.Fatal("the manual manager exited after refusing the restart")
				default:
				}
				return
			}
			first := h.busConnOf(id)
			if out := managerRestartRequest(t, srv, h.cfg.Token, id, http.StatusOK); out["ok"] != true || out["manager"] != id || out["mode"] != "service" {
				t.Fatalf("external restart receipt = %v", out)
			}
			select {
			case <-done:
				if err := exitError(); err != nil {
					t.Fatalf("external manager did not exit cleanly: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the external manager did not exit")
			}
			start() // the supervisor starts the same command again
			eventually(t, 30*time.Second, "the restarted external manager reconnected", func() bool {
				c := h.busConnOf(id)
				return c != nil && c != first
			})
		})
	}
}

func TestManagerRestartUnavailable(t *testing.T) {
	h, srv, _ := newBusHub(t)
	const oldID, offlineID = "old-manager", "offline-manager"
	old := startService(t, srv, busToken(t, h, oldID, "Old manager"), assistantwire.MethodHello, map[string]string{"id": oldID, "deploy": "service"})
	var hello assistantwire.Hello
	old.hello(t, &hello)
	busToken(t, h, offlineID, "Offline manager")
	for _, tc := range []struct {
		id, code string
		status   int
	}{
		{"unknown-manager", "no_manager", http.StatusNotFound},
		{offlineID, "assistant_offline", http.StatusServiceUnavailable},
		{oldID, "restart_unsupported", http.StatusConflict},
	} {
		if out := managerRestartRequest(t, srv, h.cfg.Token, tc.id, tc.status); out["code"] != tc.code {
			t.Errorf("%s restart = %v, want code %s", tc.id, out, tc.code)
		}
	}
	mux := h.routes()
	status, token := call(t, mux, http.MethodPost, "/api/v1/auth/tokens", h.cfg.Token, `{"kind":"other","scopes":["agents.read","agents.control"]}`)
	if status != http.StatusOK {
		t.Fatalf("issued scoped token = %d %v", status, token)
	}
	t.Cleanup(func() { _, _ = h.store.RevokeDeviceToken(context.Background(), token["id"].(string)) })
	scoped := token["token"].(string)
	managerRestartRequest(t, srv, scoped, oldID, http.StatusForbidden)
	managerRestartRequest(t, srv, "", oldID, http.StatusUnauthorized)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if status, _ := call(t, mux, method, assistantwire.ModulesPath, scoped, ""); status != http.StatusForbidden {
			t.Errorf("%s modules with scoped token = %d, want 403", method, status)
		}
	}
}
