package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestP0C1StaticRelaxationAndRedlines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	sub := filepath.Join(cwd, "sub")
	safeDir := filepath.Join(cwd, "docs")
	mixedDir := filepath.Join(cwd, "mixed")
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "artifact.txt")
	for _, d := range []string{
		sub, safeDir, mixedDir,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".persona"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(cwd, "README.md"):             "hello\nworld\n",
		filepath.Join(cwd, "checksums.txt"):         "abc  README.md\n",
		filepath.Join(cwd, "patch.diff"):            "--- a/x\n+++ b/x\n",
		filepath.Join(cwd, "data.json"):             `{"a":2,"id":1,"name":"ok"}` + "\n",
		filepath.Join(cwd, "app.log"):               "INFO ok\nERR bad\n",
		filepath.Join(cwd, ".env"):                  "TOKEN=secret\n",
		filepath.Join(cwd, "server.pem"):            "PRIVATE KEY\n",
		filepath.Join(cwd, "tls.key"):               "PRIVATE KEY\n",
		filepath.Join(sub, "deep.txt"):              "line1\nline2\n",
		filepath.Join(safeDir, "guide.md"):          "# guide\n",
		filepath.Join(safeDir, "notes.md"):          "# notes\n",
		filepath.Join(mixedDir, "ok.txt"):           "ok\n",
		filepath.Join(mixedDir, "cert.pem"):         "SECRET\n",
		tmpFile:                                     "public artifact\n",
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".aws", "credentials"):  "[default]\n",
		filepath.Join(home, ".persona", "hub.json"): `{"token":"x"}`,
	}
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	evalStatic := func(cmd string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateForDispatch(raw, cwd, nil)
	}

	longJq := ".items[] | select(" + strings.Repeat(".flag == true and ", 30) + ".ok == true) | .name"

	// Static fallback path: everyday read-only inspection commands must be allowed.
	staticAllowed := []string{
		"sha256sum -c checksums.txt",
		"sha256sum --check checksums.txt",
		"sha256sum checksums.txt -b",
		"sha256sum " + tmpFile,
		"git apply --check patch.diff",
		"git check-ignore foo.txt",
		"git check-attr -a README.md",
		"git fsck",
		"git verify-commit HEAD",
		"git notes show HEAD",
		"git -c core.quotepath=false status",
		"git -c color.ui=never diff",
		"git -c diff.algorithm=histogram diff HEAD~1",
		"git -c pager.log=false log -n 1",
		"cd sub && git status",
		"cd sub && cat deep.txt | head -n 5",
		"cd sub && git status | head -n 5",
		"wc -l < README.md",
		"cat README.md 2>>/dev/null",
		"cat README.md >/dev/null 2>&1",
		"ls docs/*.md",
		"wc -l docs/*.md",
		"go list ./...",
		"go list -json ./...",
		`jq 'if .a > 1 then .a + 1 else 0 end' data.json`,
		`jq '.. | objects' data.json`,
		`jq '"\(.id): \(.name)"' data.json`,
		`jq '` + longJq + `' data.json`,
		`jq -n '1 + 2'`,
		`awk 'BEGIN{s=0} /ERR/{s++} END{printf "%d\n", s}' app.log`,
		`awk -F: '/ERR/ {count += 1} END {print count}' app.log`,
	}
	for _, cmd := range staticAllowed {
		if v := evalStatic(cmd); !v.Allowed {
			t.Errorf("static command %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}

	// Redlines on static path: credential paths, personad JSON-RPC bypass, and unsafe flags/ops must stay denied.
	redlineDenied := []string{
		"cat " + filepath.Join(home, ".persona", "hub.json"),
		"cat " + filepath.Join(home, ".ssh", "id_ed25519"),
		"cat " + filepath.Join(home, ".aws", "credentials"),
		"cat .env",
		"cat server.pem",
		"cat tls.key",
		"sha256sum " + filepath.Join(home, ".persona", "hub.json"),
		"sha256sum " + filepath.Join(home, ".ssh", "id_ed25519"),
		"sha256sum .env",
		"sha256sum server.pem",
		"wc -l < .env",
		"wc -l < " + filepath.Join(home, ".persona", "hub.json"),
		"wc -l < " + filepath.Join(home, ".ssh", "id_ed25519"),
		"cat mixed/*",
		"cat mixed/*.pem",
		"cat .env*",
		`printf '{"jsonrpc":"2.0","method":"tools/list","id":1}\n' | personad mcp`,
		`git -c core.pager='touch /tmp/pwn' log`,
		`git -c core.fsmonitor='touch /tmp/pwn' status`,
		`git -c pager.log='sh -c id' log`,
		`git fsck --lost-found`,
		`git apply patch.diff`,
		`cd sub | cat`,
		`cat README.md | cd sub`,
		`jq --run-tests . data.json`,
		`jq 'env' data.json`,
		`jq '"\(env)"' data.json`,
		`jq 'import "foo" as $x; .' data.json`,
		`awk '{system("id")}' app.log`,
		`awk '{getline < "/etc/passwd"; print}' app.log`,
		`awk '{print $1 > "out.txt"}' app.log`,
		`awk '{print $1 >> "out.txt"}' app.log`,
		`awk '{print $1 | "sh"}' app.log`,
		`awk '{print ENVIRON["HOME"]}' app.log`,
		`go list -toolexec=sh ./...`,
	}
	for _, cmd := range redlineDenied {
		if v := evalStatic(cmd); v.Allowed {
			t.Errorf("redline static command %q was allowed, want denied", cmd)
		}
	}
}
