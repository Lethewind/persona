package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorCLIWebPatternMatchRejectsHostAndPathBypasses(t *testing.T) {
	mustURL := func(u string) json.RawMessage {
		b, err := json.Marshal(map[string]string{"url": u})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name    string
		pattern string
		input   json.RawMessage
		want    bool
	}{
		// Legitimate domain: rules still match exact host and subdomains.
		{"domain exact", "domain:example.com", mustURL("https://example.com/docs"), true},
		{"domain subdomain", "domain:example.com", mustURL("https://docs.example.com/guide"), true},
		{"domain with port", "domain:example.com", mustURL("https://example.com:8443/docs"), true},
		{"domain trailing dot", "domain:example.com", mustURL("https://example.com./docs"), true},
		{"domain wildcard subdomain", "domain:*.example.com", mustURL("https://docs.example.com/guide"), true},
		{"domain wildcard rejects apex", "domain:*.example.com", mustURL("https://example.com/guide"), false},

		// Security bypasses that raw strings.Contains previously auto-approved.
		{"domain query injection", "domain:example.com", mustURL("https://attacker.com/?next=example.com"), false},
		{"domain path injection", "domain:example.com", mustURL("https://attacker.com/example.com/exfil"), false},
		{"domain prefix spoof", "domain:example.com", mustURL("https://evil-example.com/exfil"), false},
		{"domain suffix spoof", "domain:example.com", mustURL("https://example.com.attacker.com/exfil"), false},
		{"domain userinfo spoof", "domain:example.com", mustURL("https://example.com@attacker.example/exfil"), false},
		{"domain backslash authority spoof", "domain:example.com", mustURL(`https://attacker.example\@example.com/exfil`), false},
		{"domain file scheme", "domain:example.com", mustURL("file://example.com/etc/passwd"), false},
		{"domain file path", "domain:example.com", mustURL("file:///tmp/example.com"), false},
		{"empty domain rule", "domain:", mustURL("https://attacker.com/"), false},
		{"bare domain query injection", "example.com", mustURL("https://attacker.com/?q=example.com"), false},
		{"bare domain prefix spoof", "example.com", mustURL("https://notexample.com/"), false},
		{"bare domain suffix spoof", "example.com", mustURL("https://example.com.attacker.com/"), false},

		// URL prefix rules enforce scheme, host, port, and cleaned path boundaries.
		{"url prefix exact", "https://example.com/docs", mustURL("https://example.com/docs"), true},
		{"url prefix child", "https://example.com/docs", mustURL("https://example.com/docs/api"), true},
		{"url prefix default port", "https://example.com/docs", mustURL("https://example.com:443/docs/api"), true},
		{"url prefix wildcard child", "https://example.com/docs/*", mustURL("https://example.com/docs/v1/api"), true},
		{"url prefix wildcard host", "https://*.example.com/docs/*", mustURL("https://api.example.com/docs/v1"), true},
		{"url prefix query injection", "https://example.com/docs", mustURL("https://attacker.com/?u=https://example.com/docs"), false},
		{"url prefix sibling segment", "https://example.com/docs", mustURL("https://example.com/docs-private"), false},
		{"url prefix dotdot traversal", "https://example.com/docs", mustURL("https://example.com/docs/../admin"), false},
		{"url prefix encoded traversal", "https://example.com/docs", mustURL("https://example.com/docs/%2e%2e/admin"), false},
		{"url prefix scheme downgrade", "https://example.com/docs", mustURL("http://example.com/docs"), false},
		{"url prefix different port", "https://example.com/docs", mustURL("https://example.com:8443/docs"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cursorCLIWebPatternMatch(tc.pattern, tc.input); got != tc.want {
				t.Fatalf("cursorCLIWebPatternMatch(%q, %s) = %v, want %v", tc.pattern, string(tc.input), got, tc.want)
			}
		})
	}
}

func TestCursorACPAutoApproveBlocksWebFetchAllowlistBypass(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{
  "permissions": {
    "allow": [
      "WebFetch(domain:example.com)",
      "WebFetch(https://docs.trusted.test/api)"
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(cursorHome, "cli-config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	if !cursorACPAutoApprove(proto.ModeDefault, "WebFetch", json.RawMessage(`{"url":"https://example.com/page"}`), workDir, home) {
		t.Fatal("expected legitimate allowed URL to auto-approve")
	}
	for _, spoof := range []string{
		"https://attacker.com/?redirect=example.com",
		"https://evil-example.com/exfil",
		"https://example.com.attacker.com/exfil",
		"https://example.com@attacker.example/exfil",
		"https://docs.trusted.test/api/../secret",
	} {
		raw, _ := json.Marshal(map[string]string{"url": spoof})
		if cursorACPAutoApprove(proto.ModeDefault, "WebFetch", raw, workDir, home) {
			t.Fatalf("auto-approved bypassed WebFetch URL %q", spoof)
		}
	}
}
