// Codex auth.json display-label decoding: the local JWT id_token claims are unverified display
// metadata used only to name a signed-in account. The file read and the account-id match live here
// because the rule is pure filesystem/JWT parsing the white-box tests pin.

package orchestrator

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

// CodexUsageAccountLabel renders the display label for the Codex account matching accountID in
// <home>/auth.json. It returns "" when the file is missing/oversized/malformed, the account id
// does not match, or the token claims disagree with the account id.
func CodexUsageAccountLabel(home, accountID string) string {
	if accountID == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(home, "auth.json"))
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if err != nil || len(data) > 64*1024 {
		return ""
	}
	var auth struct {
		Tokens struct {
			AccountID string `json:"account_id"`
			IDToken   string `json:"id_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(data, &auth) != nil || auth.Tokens.AccountID != accountID {
		return ""
	}
	parts := strings.Split(auth.Tokens.IDToken, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Auth  struct {
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	// Claims are unverified display metadata, never authorization or deduplication evidence.
	if json.Unmarshal(payload, &claims) != nil || (claims.Auth.AccountID != "" && claims.Auth.AccountID != accountID) {
		return ""
	}
	if label := usagequota.CleanText(claims.Email, 128); label != "" {
		return label
	}
	return usagequota.CleanText(claims.Name, 128)
}
