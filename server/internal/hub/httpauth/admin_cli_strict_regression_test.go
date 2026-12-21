package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// ma-review follow-up #35756 (Follows #35756, Refs #34788): the shared CLI config loader must surface a hub.json
// decode error so reset-password stays strict, while setup-code keeps its historical best-effort behavior.

func jsonDecodeError(t *testing.T, body string) error {
	t.Helper()
	var probe struct {
		Listen string `json:"listen"`
	}
	err := json.Unmarshal([]byte(body), &probe)
	if err == nil {
		t.Fatalf("test setup: %q should fail JSON decoding", body)
	}
	return err
}

// [P2] reset-password stops with the historical `hub.json: ...` decode error before prompting or opening the DB.
func TestAdminResetPasswordRejectsCorruptHubJSON(t *testing.T) {
	decodeErr := jsonDecodeError(t, "{not-json")
	deps := CLIDeps{LoadConfig: func(string) (CLIConfig, error) {
		return CLIConfig{Listen: ":18660"}, decodeErr
	}}
	var stdout, stderr bytes.Buffer
	err := AdminResetPassword(context.Background(), t.TempDir(), []string{"--clear"},
		strings.NewReader(""), &stdout, &stderr, deps)
	if err == nil {
		t.Fatal("reset-password must fail on a corrupt hub.json")
	}
	if !strings.HasPrefix(err.Error(), "hub.json:") {
		t.Fatalf("error = %q, want historical %q prefix", err.Error(), "hub.json:")
	}
	// It must be the raw decode failure (errors.Is/As reachable), not the localized missing-config wrapper.
	var cliErr *cliError
	if errors.As(err, &cliErr) {
		t.Fatalf("decode error must not be wrapped as the localized no_hub_config cliError: %v", err)
	}
}

// A missing/unreadable hub.json keeps the localized cliError path for reset-password.
func TestAdminResetPasswordMissingHubJSONIsCliError(t *testing.T) {
	deps := CLIDeps{LoadConfig: func(string) (CLIConfig, error) {
		return CLIConfig{Listen: ":18660"}, os.ErrNotExist
	}}
	var stdout, stderr bytes.Buffer
	err := AdminResetPassword(context.Background(), t.TempDir(), []string{"--clear"},
		strings.NewReader(""), &stdout, &stderr, deps)
	if err == nil {
		t.Fatal("reset-password must fail when hub.json is missing")
	}
	var cliErr *cliError
	if !errors.As(err, &cliErr) {
		t.Fatalf("missing file error = %T %v, want *cliError", err, err)
	}
	if strings.HasPrefix(err.Error(), "hub.json:") {
		t.Fatalf("filesystem error must not use the hub.json decode prefix: %v", err)
	}
}

// [P2] setup-code tolerates a decode error exactly as before: it proceeds with the partial/default config and reports
// the hub as down, instead of returning the config error.
func TestAdminSetupCodeBestEffortOnCorruptHubJSON(t *testing.T) {
	decodeErr := jsonDecodeError(t, `{"listen": 123}`) // field type error, still a decode failure
	deps := CLIDeps{LoadConfig: func(string) (CLIConfig, error) {
		// Empty token makes LoopbackPost fail deterministically with ErrHubNotRunning without any network.
		return CLIConfig{Listen: ":18660", Token: ""}, decodeErr
	}}
	var stdout bytes.Buffer
	err := AdminSetupCode(context.Background(), t.TempDir(), &stdout, deps)
	if err == nil {
		t.Fatal("setup-code must still attempt the loopback call and report the hub as down")
	}
	var cliErr *cliError
	if errors.As(err, &cliErr) {
		t.Fatalf("setup-code must treat a decode error best-effort, not return the config cliError: %v", err)
	}
}

// setup-code still hard-fails on a missing/unreadable hub.json (the pre-existing read-error contract).
func TestAdminSetupCodeMissingHubJSONIsCliError(t *testing.T) {
	deps := CLIDeps{LoadConfig: func(string) (CLIConfig, error) {
		return CLIConfig{Listen: ":18660"}, os.ErrPermission
	}}
	var stdout bytes.Buffer
	err := AdminSetupCode(context.Background(), t.TempDir(), &stdout, deps)
	if err == nil {
		t.Fatal("setup-code must fail when hub.json cannot be read")
	}
	var cliErr *cliError
	if !errors.As(err, &cliErr) {
		t.Fatalf("unreadable file error = %T %v, want *cliError", err, err)
	}
}
