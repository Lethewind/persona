package verify

import (
	"strings"
	"testing"
)

// Credentials of every common shape are found and cut out; what only names where a secret lives, and ordinary
// identifiers (commit hashes, UUIDs, versions, token counts), are not.
func TestSecrets(t *testing.T) {
	join := func(parts ...string) string { return strings.Join(parts, "") }
	for _, s := range []string{
		join("-----BEGIN OPENSSH ", "PRIVATE KEY-----"),
		join("AKIA", "ABCDEFGH", "IJKLMNOP"),
		join("export GH=", "ghp_", "ABCDEFGHIJKLM", "NOPQRSTUVWXYZabcdef123456"),
		join("github_", "pat_", "11ABCDEFG0123456789_", "abcdefghijklmnopqrstuvwxyz"),
		join("key ", "sk-ant-", "api03-", "abcdefghijklmnopqrstuvwxyz0123"),
		join("xoxb-", "123456789012-", "abcdefghijkl"),
		join("AIza", "SyA-", "abcdefghijklmnopqrstuvwxyz0123456"),
		join("Authorization: ", "Bearer ", "abcdefghijklmnopqrstuvwxyz012345"),
		join("eyJhbGciOi", "JIUzI1NiJ9.", "eyJzdWIiOiJ1c2VyLWEifQ.", "abcdefghijklmnop"),
		join("postgres://dev:", "hunter22", "@192.0.2.5:5432/app"),
		join("mongodb+srv://user-a:", "s3cretPass", "@cluster0.example.net/db"),
		join("redis://:", "pa55word", "@cache.example.com:6379"),
		join("password: ", "Tr0ub4dor3x"),
		join("api_key=", "abcd1234efgh"),
		join(`"access_token": "`, "q8fJ2kLm", `9xYz"`),
		join("测试库密码是 ", "Abc12345!"),
		join("令牌：", "x9Yk2L", "mQ7pR4"),
		join("Kq7Zp2Lx9Vb4", "Nc8Md3Fg6Hj1", "Ws5Er0TyA"),
	} {
		if !Secret(s) {
			t.Errorf("not found: %q", s)
		}
		if r := Redact(s); Secret(r) || !strings.Contains(r, Redacted) {
			t.Errorf("redact %q → %q", s, r)
		}
	}
	for _, s := range []string{
		"服务账号 svc-x 的密码在密码管理器的 entry-x 条目",
		"the password for svc-x is in the password manager entry entry-x",
		"token: $GITHUB_TOKEN",
		"api_key=${OPENAI_API_KEY}",
		"password: <hub secret>",
		"commit 3f2a9c1e8b7d6a5f4e3d2c1b0a9f8e7d6c5b4a39 merged",
		"session 00000000-0000-4000-8000-000000000001",
		"model-x via provider-x, max tokens: 6000",
		"token: 120000",
		"https://example.com/docs/setup",
		"git clone git@example.com:org-x/repo-x.git",
		"internal/curate/observeTestHelpers.go",
	} {
		if Secret(s) {
			t.Errorf("false positive: %q", s)
		}
		if Redact(s) != s {
			t.Errorf("redacted without a secret: %q", s)
		}
	}
}
