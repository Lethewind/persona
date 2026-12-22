package artifactrules

import (
	"strings"
	"testing"
)

func TestScanSecretsMasksFindings(t *testing.T) {
	findings := ScanSecrets([]File{
		NewFile("index.html", "text/html; charset=utf-8", []byte("<html>\nconst k = 'ghp_1234567890abcdef1234567890abcdef1234';\n</html>")),
		NewFile("key.txt", "text/plain; charset=utf-8", []byte("-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQE...")),
	})
	if len(findings) < 2 {
		t.Fatalf("expected >= 2 secret findings, got %+v", findings)
	}
	for _, f := range findings {
		if strings.Contains(f.Snippet, "1234567890abcdef1234567890abcdef") {
			t.Fatalf("secret snippet was not masked: %+v", f)
		}
		if f.Line < 1 || f.File == "" || f.Rule == "" {
			t.Fatalf("finding metadata incomplete: %+v", f)
		}
	}
}

func TestScanSecretsSkipsBinaryAndEmpty(t *testing.T) {
	if got := ScanSecrets([]File{NewFile("a.txt", "text/plain", []byte("ghp_1234567890abcdef1234567890abcdef1234\x00"))}); len(got) != 0 {
		t.Fatalf("NUL-bearing file must be skipped: %+v", got)
	}
	if got := ScanSecrets([]File{NewFile("a.png", "image/png", []byte("ghp_1234567890abcdef1234567890abcdef1234"))}); len(got) != 0 {
		t.Fatalf("non-text file must be skipped: %+v", got)
	}
	if got := ScanSecrets(nil); len(got) != 0 {
		t.Fatalf("no files -> no findings")
	}
}

func TestScanSecretsPlaceholders(t *testing.T) {
	// A placeholder-looking token is not reported.
	got := ScanSecrets([]File{NewFile("x.txt", "text/plain", []byte("ghp_example1234567890abcdef1234567890abcdef"))})
	for _, f := range got {
		if strings.Contains(strings.ToLower(f.Snippet), "example") {
			t.Fatalf("placeholder should be skipped: %+v", f)
		}
	}
}

func TestIsTextFile(t *testing.T) {
	for _, tc := range []struct {
		path, ct string
		want     bool
	}{
		{"a.html", "text/html", true},
		{"a.js", "application/javascript", true},
		{"a.json", "application/json", true},
		{"a.xml", "application/xml", true},
		{"a.txt", "", true},
		{"a.md", "", true},
		{"a.csv", "", true},
		{"a.svg", "", true},
		{"a.webp", "image/webp", false},
		{"a.png", "image/png", false},
		{"a.wasm", "application/wasm", false},
		{"a.bin", "application/octet-stream", false},
	} {
		if got := IsTextFile(tc.path, tc.ct); got != tc.want {
			t.Errorf("IsTextFile(%q,%q) = %v, want %v", tc.path, tc.ct, got, tc.want)
		}
	}
}

func TestMaskSnippet(t *testing.T) {
	if got := MaskSnippet("abc"); got != "***" {
		t.Errorf("short mask = %q", got)
	}
	if got := MaskSnippet("1234567890123456"); got != "123...56" {
		t.Errorf("medium mask = %q", got)
	}
	long := "ghp_1234567890abcdef1234567890abcdef1234"
	got := MaskSnippet(long)
	if got == long || !strings.HasPrefix(got, "ghp_12") || !strings.HasSuffix(got, "1234") {
		t.Errorf("long mask = %q", got)
	}
}

func TestPlaceholderSecret(t *testing.T) {
	for _, s := range []string{"EXAMPLE", "changeme", "your_api_key", "replace_me", "xxxxxxxx", "dummy-value", "sample"} {
		if !PlaceholderSecret(s) {
			t.Errorf("expected placeholder %q", s)
		}
	}
	if PlaceholderSecret("ghp_1234567890abcdef1234567890abcdef1234") {
		t.Error("real-looking token must not be a placeholder")
	}
}

func TestScanSecretsFindsRealSecretAfterPlaceholderOnSameLine(t *testing.T) {
	realGitToken := "ghp_1234567890abcdef1234567890abcdef1234"
	realAnthropicKey := "sk-" + "ant-a1b2c3d4e5f6g7h8i9j0k1l2m3n4"
	placeholderAnthropicKey := "sk-" + "ant-placeholder1234567890abcdef"
	files := []File{
		NewFile("bundle.js", "application/javascript", []byte(
			`const doc="ghp_example1234567890abcdef1234567890abcdef";const live="`+realGitToken+`";`,
		)),
		NewFile("config.json", "application/json", []byte(
			`{"sample":"`+placeholderAnthropicKey+`","prod":"`+realAnthropicKey+`"}`,
		)),
	}
	got := ScanSecrets(files)
	if len(got) != 2 {
		t.Fatalf("expected 2 findings for real secrets following placeholders on same lines, got %+v", got)
	}
	if got[0].File != "bundle.js" || got[0].Rule != "git_token" || got[0].Line != 1 || got[0].Snippet != MaskSnippet(realGitToken) {
		t.Fatalf("unexpected bundle.js finding: %+v", got[0])
	}
	if got[1].File != "config.json" || got[1].Rule != "api_key_sk_ant" || got[1].Line != 1 || got[1].Snippet != MaskSnippet(realAnthropicKey) {
		t.Fatalf("unexpected config.json finding: %+v", got[1])
	}
}
