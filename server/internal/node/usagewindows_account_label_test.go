//go:build !node_shard || node_launcher

package node

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexUsageLabelPersistsWithoutCredentials(t *testing.T) {
	codexCLI := useFakeCodexUsageApp(t)
	home := t.TempDir()
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"seat@example.com"}`))
	auth := `{"tokens":{"account_id":"account-a","id_token":"header.` + payload + `.signature","access_token":"secret-access","refresh_token":"secret-refresh"}}`
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(auth), 0600); err != nil {
		t.Fatal(err)
	}
	writeCodexUsageReply(t, home, `{"accountId":"account-a","rateLimits":{"planType":"prolite","primary":{"usedPercent":25,"windowDurationMins":300}}}`)
	cli, err := codexCLI()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a := readCodexAppUsageWithEnv(ctx, cli, home, codexUsageProxyEnv(ctx))
	if a.Name != "Codex Prolite" || a.AccountLabel != "seat@example.com" || a.AccountKey != codexUsageKey("account-a") {
		t.Fatalf("unexpected account: %+v", a)
	}
	n, _ := testNode(t)
	n.dir = t.TempDir()
	if err := n.writeUsageWindowsFile(map[string]proto.UsageNodeAccount{"codex:source": a}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(n.usageWindowsPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret-access", "secret-refresh", payload, "id_token"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("credential material was persisted")
		}
	}
	n.restoreUsageWindows(time.Now())
	if n.usageWin.accounts["codex:source"].AccountLabel != "seat@example.com" {
		t.Fatal("label lost on restore")
	}
}
