package hubcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/linkwire"
)

func TestTLSCLIValidationAndHelp(t *testing.T) {
	ctx := context.Background()
	for _, bad := range [][]string{
		nil,
		{"bogus"},
		{"status", "extra"},
		{"rotate"},
		{"rotate", "--prepare", "--commit"},
		{"rotate", "--commit", "--abort"},
		{"rotate", "--commit", "--cert", "a.crt", "--key", "a.key"},
		{"rotate", "--abort", "--cert", "a.crt", "--key", "a.key"},
		{"rotate", "--prepare", "--cert", "a.crt"},
		{"rotate", "--prepare", "--key", "a.key"},
		{"rotate", "--prepare", "extra"},
	} {
		var out bytes.Buffer
		err := tlsWithTarget(ctx, "hub ", bad, &out, nil)
		var ue clitext.UsageError
		if !errors.As(err, &ue) {
			t.Errorf("args %v: got err=%v, want UsageError", bad, err)
		}
	}

	for _, help := range [][]string{{"-h"}, {"--help"}, {"help"}, {"status", "-h"}, {"rotate", "--help"}} {
		var out bytes.Buffer
		if err := tlsWithTarget(ctx, "hub ", help, &out, nil); err != nil {
			t.Errorf("help %v: unexpected err=%v", help, err)
		}
		if !strings.Contains(out.String(), "tls status") || !strings.Contains(out.String(), "tls rotate --prepare") {
			t.Errorf("help %v: unexpected usage output %q", help, out.String())
		}
	}
}

func TestTLSCLIRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var lastMethod, lastPath, lastAuth, lastContentType string
	var lastReq tlsRotatePayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		lastContentType = r.Header.Get("Content-Type")
		switch r.URL.Path {
		case "/api/v1/admin/cli/tls/status":
			_ = json.NewEncoder(w).Encode(tlsStatusPayload{
				Enabled:            true,
				Managed:            true,
				State:              linkwire.TLSRotationPrepared,
				Port:               18662,
				FP:                 "fp-active",
				FPNext:             "fp-next",
				PreparedAt:         now,
				CertExpiresAt:      now.Add(365 * 24 * time.Hour),
				RotationDiagnostic: "staged key mismatch",
			})
		case "/api/v1/admin/cli/tls/rotate":
			if err := json.NewDecoder(r.Body).Decode(&lastReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			resp := tlsRotateResult{
				Action:        lastReq.Action,
				State:         linkwire.TLSRotationIdle,
				FP:            "fp-active",
				CertExpiresAt: now.Add(365 * 24 * time.Hour),
			}
			switch lastReq.Action {
			case linkwire.TLSRotationPrepare:
				resp.State = linkwire.TLSRotationPrepared
				resp.FPNext = "fp-next"
				resp.PreparedAt = now
			case linkwire.TLSRotationCommit:
				resp.FP = "fp-next"
				resp.PreviousFP = "fp-active"
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	target := &tlsCallTarget{baseURL: srv.URL, token: "master-secret", transport: srv.Client().Transport}
	ctx := context.Background()

	// 1. status (text)
	var out bytes.Buffer
	if err := tlsWithTarget(ctx, "hub ", []string{"status"}, &out, target); err != nil {
		t.Fatalf("status: %v", err)
	}
	if lastMethod != http.MethodGet || lastPath != "/api/v1/admin/cli/tls/status" || lastAuth != "Bearer master-secret" {
		t.Fatalf("unexpected request: %s %s auth=%q", lastMethod, lastPath, lastAuth)
	}
	if !strings.Contains(out.String(), "State: prepared") || !strings.Contains(out.String(), "FP Next: fp-next") || !strings.Contains(out.String(), "Rotation Error: staged key mismatch") {
		t.Fatalf("unexpected status text:\n%s", out.String())
	}

	// 2. status --json
	out.Reset()
	if err := tlsWithTarget(ctx, "hub ", []string{"status", "--json"}, &out, target); err != nil {
		t.Fatalf("status --json: %v", err)
	}
	var st tlsStatusPayload
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st.FPNext != "fp-next" {
		t.Fatalf("status json=%q err=%v", out.String(), err)
	}

	// 3. rotate --prepare --cert rel.crt --key rel.key (resolves to absolute paths)
	out.Reset()
	if err := tlsWithTarget(ctx, "hub ", []string{"rotate", "--prepare", "--cert", "rel.crt", "--key", "rel.key"}, &out, target); err != nil {
		t.Fatalf("rotate --prepare: %v", err)
	}
	if lastMethod != http.MethodPost || lastPath != "/api/v1/admin/cli/tls/rotate" || lastContentType != "application/json" {
		t.Fatalf("unexpected rotate request: %s %s ct=%q", lastMethod, lastPath, lastContentType)
	}
	if lastReq.Action != linkwire.TLSRotationPrepare || !filepath.IsAbs(lastReq.CertFile) || !filepath.IsAbs(lastReq.KeyFile) {
		t.Fatalf("unexpected rotate payload: %+v", lastReq)
	}
	if !strings.Contains(out.String(), "Action: prepare") || !strings.Contains(out.String(), "FP Next: fp-next") {
		t.Fatalf("unexpected prepare text:\n%s", out.String())
	}

	// 4. rotate --commit --json
	out.Reset()
	if err := tlsWithTarget(ctx, "hub ", []string{"rotate", "--commit", "--json"}, &out, target); err != nil {
		t.Fatalf("rotate --commit: %v", err)
	}
	var commitRes tlsRotateResult
	if err := json.Unmarshal(out.Bytes(), &commitRes); err != nil || commitRes.FP != "fp-next" || commitRes.PreviousFP != "fp-active" {
		t.Fatalf("commit json=%q err=%v", out.String(), err)
	}

	// 5. rotate --abort
	out.Reset()
	if err := tlsWithTarget(ctx, "hub ", []string{"rotate", "--abort"}, &out, target); err != nil {
		t.Fatalf("rotate --abort: %v", err)
	}
	if lastReq.Action != linkwire.TLSRotationAbort || !strings.Contains(out.String(), "State: idle") {
		t.Fatalf("abort payload=%+v out=%q", lastReq, out.String())
	}
}

func TestLoadLocalHubTLSTargetEnvAndEmptyToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", ":19999")

	// Empty token in hub.json must be rejected cleanly.
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen":":18660","token":"   "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadLocalHubTLSTarget(); err == nil || !strings.Contains(err.Error(), "no master token") {
		t.Fatalf("empty token err = %v, want no master token", err)
	}

	// Valid token + PERSONA_LISTEN override via identity.Getenv.
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen":":18660","token":"secret-tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	listen, tok, err := loadLocalHubTLSTarget()
	if err != nil || listen != ":19999" || tok != "secret-tok" {
		t.Fatalf("got (%q, %q, %v), want (:19999, secret-tok, nil)", listen, tok, err)
	}
}
