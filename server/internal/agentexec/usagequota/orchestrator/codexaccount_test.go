// Codex auth.json account-label rule migrated verbatim from
// internal/node/usagewindows_account_label_test.go (#33387, W10-1b1). The Node persistence
// contract test TestCodexUsageLabelPersistsWithoutCredentials stays in the root.

package orchestrator_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
)

func TestCodexUsageAccountLabel(t *testing.T) {
	token := func(payload string) string {
		return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".signature"
	}
	for _, tc := range []struct{ name, id, jwt, want string }{
		{"email", "account-a", token(`{"email":"a@example.com","name":"Account A"}`), "a@example.com"},
		{"name fallback", "account-a", token(`{"name":" Work\n Seat "}`), "Work Seat"},
		{"missing label", "account-a", token(`{}`), ""},
		{"wrong account", "account-b", token(`{"email":"a@example.com"}`), ""},
		{"missing identity", "", token(`{"email":"a@example.com"}`), ""},
		{"claim mismatch", "account-a", token(`{"email":"a@example.com","https://api.openai.com/auth":{"chatgpt_account_id":"account-b"}}`), ""},
		{"malformed token", "account-a", "not-a-jwt", ""},
		{"bad base64", "account-a", "header.!.signature", ""},
		{"malformed claims", "account-a", token("{"), ""},
		{"wrong claim type", "account-a", token(`{"email":42}`), ""},
		{"bounded label", "account-a", token(`{"name":"` + strings.Repeat("a", 200) + `"}`), strings.Repeat("a", 128)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			data, err := json.Marshal(map[string]any{"tokens": map[string]string{"account_id": "account-a", "id_token": tc.jwt, "access_token": "secret-access", "refresh_token": "secret-refresh"}, "OPENAI_API_KEY": "secret-key"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "auth.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if got := orchestrator.CodexUsageAccountLabel(home, tc.id); got != tc.want {
				t.Fatalf("label = %q, want %q", got, tc.want)
			}
		})
	}
	home := t.TempDir()
	if got := orchestrator.CodexUsageAccountLabel(home, "account-a"); got != "" {
		t.Fatal("missing auth must omit label")
	}
	for _, data := range []string{"{", strings.Repeat(" ", 64*1024+1)} {
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got := orchestrator.CodexUsageAccountLabel(home, "account-a"); got != "" {
			t.Fatal("invalid auth must omit label")
		}
	}
}
