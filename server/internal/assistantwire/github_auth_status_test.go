package assistantwire_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGitHubAuthStateValid(t *testing.T) {
	for _, valid := range []assistantwire.GitHubAuthState{
		assistantwire.GitHubAuthReady,
		assistantwire.GitHubAuthMissing,
		assistantwire.GitHubAuthError,
	} {
		if !valid.Valid() {
			t.Errorf("GitHubAuthState(%q).Valid() = false, want true", valid)
		}
	}
	for _, invalid := range []assistantwire.GitHubAuthState{"", "unknown", "READY", "ok"} {
		if invalid.Valid() {
			t.Errorf("GitHubAuthState(%q).Valid() = true, want false", invalid)
		}
	}
}

func TestGitHubAuthStatusJSONContract(t *testing.T) {
	checked := time.Date(2026, 12, 16, 11, 30, 0, 0, time.UTC)
	in := assistantwire.GitHubAuthStatus{
		State:     assistantwire.GitHubAuthMissing,
		Reason:    "cli_shadowed",
		CheckedAt: checked,
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	if len(fields) != 3 {
		t.Fatalf("expected exactly 3 wire fields (state, reason, checked_at), got %v", fields)
	}
	if fields["state"] != "missing" || fields["reason"] != "cli_shadowed" || fields["checked_at"] != "2026-12-16T11:30:00Z" {
		t.Fatalf("unexpected JSON payload: %s", raw)
	}
	for key := range fields {
		if strings.Contains(strings.ToLower(key), "token") || strings.Contains(strings.ToLower(key), "secret") {
			t.Fatalf("wire contract must not include secret fields: %q", key)
		}
	}

	var decoded assistantwire.GitHubAuthStatus
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal struct: %v", err)
	}
	if decoded != in {
		t.Fatalf("roundtrip = %+v, want %+v", decoded, in)
	}
}
