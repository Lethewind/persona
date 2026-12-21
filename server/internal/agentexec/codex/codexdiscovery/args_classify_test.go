package codexdiscovery_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
)

func TestCodexProcessArgsMatching(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		wantOK       bool
		wantEndpoint string
		wantDesktop  bool
	}{
		// Non-Codex processes carrying "app-server" must never match.
		{
			name:   "unrelated binary with app-server",
			args:   []string{"/usr/local/bin/other-daemon", "app-server"},
			wantOK: false,
		},
		{
			name:   "unrelated binary with app-server and listen",
			args:   []string{"/usr/local/bin/other-daemon", "app-server", "--listen", "ws://127.0.0.1:4500"},
			wantOK: false,
		},
		{
			name:   "python module with app-server",
			args:   []string{"/usr/bin/python3", "-m", "mytool", "app-server"},
			wantOK: false,
		},
		{
			name:   "grep searching for app-server",
			args:   []string{"grep", "app-server", "/tmp/debug.log"},
			wantOK: false,
		},
		{
			name:   "ssh forwarding codex app-server",
			args:   []string{"/usr/bin/ssh", "example.com", "codex", "app-server"},
			wantOK: false,
		},
		{
			name:   "shell command string mentioning codex app-server",
			args:   []string{"/bin/sh", "-c", "codex app-server"},
			wantOK: false,
		},
		{
			name:   "node running unrelated script with app-server",
			args:   []string{"/usr/local/bin/node", "/opt/other/server.js", "app-server"},
			wantOK: false,
		},
		{
			name:   "node eval mentioning app-server",
			args:   []string{"node", "-e", "console.log('codex app-server')"},
			wantOK: false,
		},
		{
			name:   "unrelated macOS app bundle with app-server",
			args:   []string{"/Applications/Other.app/Contents/MacOS/Other", "app-server"},
			wantOK: false,
		},

		// Real Codex invocations: direct binaries, Windows paths, Node/Bun wrappers, and GUI apps.
		{
			name:         "direct codex binary with app-server",
			args:         []string{"/usr/local/bin/codex", "app-server"},
			wantOK:       true,
			wantEndpoint: "stdio://",
		},
		{
			name:         "direct codex binary with global flags before app-server",
			args:         []string{"/usr/local/bin/codex", "-c", "model=o3", "--profile", "dev", "app-server", "--listen=ws://127.0.0.1:4500"},
			wantOK:       true,
			wantEndpoint: "ws://127.0.0.1:4500",
		},
		{
			name:         "windows codex.exe path with app-server",
			args:         []string{`C:\Users\dev\AppData\Local\codex.exe`, "app-server", "--listen", "ws://127.0.0.1:4500"},
			wantOK:       true,
			wantEndpoint: "ws://127.0.0.1:4500",
		},
		{
			name:         "windows packaged OpenAI.Codex app-server stdio",
			args:         []string{`C:\Program Files\WindowsApps\OpenAI.Codex_1.0.0_x64__abc\app\codex.exe`, "app-server"},
			wantOK:       true,
			wantEndpoint: "stdio://",
			wantDesktop:  true,
		},
		{
			name:         "windows packaged OpenAI.Codex app-server with listen",
			args:         []string{`C:\Program Files\WindowsApps\OpenAI.Codex_1.0.0_x64__abc\app\codex.exe`, "app-server", "--listen", "127.0.0.1:5555"},
			wantOK:       true,
			wantEndpoint: "127.0.0.1:5555",
			wantDesktop:  true,
		},
		{
			name:         "windows packaged OpenAI.Codex GUI without app-server",
			args:         []string{`C:\Program Files\WindowsApps\OpenAI.Codex_1.0.0_x64__abc\Codex.exe`},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  true,
		},
		{
			name:         "node wrapper launching codex.js app-server",
			args:         []string{"/usr/local/bin/node", "/usr/local/lib/node_modules/@openai/codex/bin/codex.js", "app-server"},
			wantOK:       true,
			wantEndpoint: "stdio://",
		},
		{
			name:         "node wrapper with runtime flags launching codex.mjs app-server",
			args:         []string{"node", "--no-warnings", "--require", "/opt/preload.js", "/opt/codex/bin/codex.mjs", "app-server", "--listen", "unix:///tmp/codex.sock"},
			wantOK:       true,
			wantEndpoint: "unix:///tmp/codex.sock",
		},
		{
			name:         "bun wrapper launching codex CLI without app-server",
			args:         []string{"bun", "/opt/codex/bin/codex.cjs", "resume", "thread-1"},
			wantOK:       true,
			wantEndpoint: "",
		},
		{
			name:         "node wrapper launching bundled desktop codex.js app-server",
			args:         []string{"/usr/local/bin/node", "/Applications/Codex.app/Contents/Resources/codex.js", "app-server"},
			wantOK:       true,
			wantEndpoint: "stdio://",
			wantDesktop:  true,
		},

		// Codex CLI where "app-server" is NOT the subcommand must stay matched as Codex without endpoint.
		{
			name:         "codex exec passing app-server as argument",
			args:         []string{"/usr/local/bin/codex", "exec", "app-server"},
			wantOK:       true,
			wantEndpoint: "",
		},
		{
			name:         "codex global flag value named app-server",
			args:         []string{"/usr/local/bin/codex", "-C", "app-server"},
			wantOK:       true,
			wantEndpoint: "",
		},
		{
			name:         "codex positional app-server after double dash",
			args:         []string{"/usr/local/bin/codex", "--", "app-server"},
			wantOK:       true,
			wantEndpoint: "",
		},
		{
			name:         "codex exec with listen flag but no app-server subcommand",
			args:         []string{"/usr/local/bin/codex", "exec", "--listen", "ws://127.0.0.1:4500"},
			wantOK:       true,
			wantEndpoint: "",
		},
		{
			name:         "codex app-server ignores listen after double dash",
			args:         []string{"/usr/local/bin/codex", "app-server", "--", "--listen", "ws://127.0.0.1:4500"},
			wantOK:       true,
			wantEndpoint: "stdio://",
		},

		// Proxy and daemon subcommands must never be classified as local Desktop GUI or stdio:// servers.
		{
			name:         "bundled codex app-server proxy is not desktop or stdio",
			args:         []string{"/Applications/Codex.app/Contents/Resources/codex", "app-server", "proxy", "--remote", "ws://127.0.0.1:4500"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  false,
		},
		{
			name:         "bundled ChatGPT codex app-server proxy is not desktop or stdio",
			args:         []string{"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex", "app-server", "--analytics-default-enabled", "proxy"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  false,
		},
		{
			name:         "CLI codex app-server proxy is not stdio",
			args:         []string{"/usr/local/bin/codex", "app-server", "proxy"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  false,
		},
		{
			name:         "bundled codex app-server daemon is not desktop or stdio",
			args:         []string{"/Applications/Codex.app/Contents/Resources/codex", "app-server", "daemon", "start"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  false,
		},
		{
			name:         "bundled codex daemon subcommand is not desktop",
			args:         []string{"/Applications/Codex.app/Contents/Resources/codex", "daemon"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  false,
		},
		{
			name:         "CLI codex app-server daemon with explicit listen retains listen endpoint",
			args:         []string{"/usr/local/bin/codex", "app-server", "daemon", "--listen", "unix:///tmp/codex.sock"},
			wantOK:       true,
			wantEndpoint: "unix:///tmp/codex.sock",
			wantDesktop:  false,
		},

		// macOS ChatGPT.app bundled Codex (Aperitif) GUI recognition.
		{
			name:         "macOS ChatGPT bundled Codex (Aperitif).app GUI",
			args:         []string{"/Applications/ChatGPT.app/Contents/Helpers/Codex (Aperitif).app/Contents/MacOS/Codex (Aperitif)"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  true,
		},
		{
			name:         "macOS ChatGPT Contents/MacOS/Codex (Aperitif) GUI",
			args:         []string{"/Applications/ChatGPT.app/Contents/MacOS/Codex (Aperitif)"},
			wantOK:       true,
			wantEndpoint: "",
			wantDesktop:  true,
		},
		{
			name:   "macOS plain ChatGPT GUI is not Codex",
			args:   []string{"/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := codexdiscovery.ParseArgs(4242, tc.args, "")
			if ok != tc.wantOK {
				t.Fatalf("codexdiscovery.ParseArgs(%q) ok = %v, want %v (proc=%+v)", tc.args, ok, tc.wantOK, p)
			}
			if !ok {
				return
			}
			if p.Endpoint != tc.wantEndpoint || p.Desktop != tc.wantDesktop {
				t.Fatalf("codexdiscovery.ParseArgs(%q) = (endpoint=%q, desktop=%v), want (endpoint=%q, desktop=%v)",
					tc.args, p.Endpoint, p.Desktop, tc.wantEndpoint, tc.wantDesktop)
			}
		})
	}
}

func TestReassemblePSCommand(t *testing.T) {
	files := map[string]bool{
		"/Applications/Sample App.app/bin/codex":          true,
		"/Applications/My Codex.app/Contents/MacOS/Codex": true,
		"/usr/local/bin/node":                             true,
		"/Applications/Sample App.app/Resources/codex.js": true,
		"/bin/cp": true,
	}
	isFile := func(p string) bool { return files[p] }

	t.Run("space-containing codex binary path", func(t *testing.T) {
		fields := []string{"/Applications/Sample", "App.app/bin/codex", "app-server", "CODEX_HOME=/tmp/h"}
		got := codexdiscovery.ReassemblePSCommand(fields, isFile)
		want := []string{"/Applications/Sample App.app/bin/codex", "app-server", "CODEX_HOME=/tmp/h"}
		if !slices.Equal(got, want) {
			t.Fatalf("reassemblePSCommand = %q, want %q", got, want)
		}
		p, ok := codexdiscovery.ParseArgs(101, got, "CODEX_HOME=/tmp/h")
		if !ok || p.Endpoint != "stdio://" || p.Home != "/tmp/h" {
			t.Fatalf("codexProcessArgs = (%+v, %v)", p, ok)
		}
	})

	t.Run("space-containing node script path", func(t *testing.T) {
		fields := []string{"/usr/local/bin/node", "--no-warnings", "/Applications/Sample", "App.app/Resources/codex.js", "app-server"}
		got := codexdiscovery.ReassemblePSCommand(fields, isFile)
		want := []string{"/usr/local/bin/node", "--no-warnings", "/Applications/Sample App.app/Resources/codex.js", "app-server"}
		if !slices.Equal(got, want) {
			t.Fatalf("reassemblePSCommand = %q, want %q", got, want)
		}
		p, ok := codexdiscovery.ParseArgs(102, got, "")
		if !ok || p.Endpoint != "stdio://" {
			t.Fatalf("codexProcessArgs = (%+v, %v)", p, ok)
		}
	})

	t.Run("existing non-codex binary does not merge argument tokens", func(t *testing.T) {
		fields := []string{"/bin/cp", "dir/codex", "app-server"}
		got := codexdiscovery.ReassemblePSCommand(fields, isFile)
		if !slices.Equal(got, fields) {
			t.Fatalf("reassemblePSCommand = %q, want %q", got, fields)
		}
		if p, ok := codexdiscovery.ParseArgs(103, got, ""); ok {
			t.Fatalf("non-codex command unexpectedly matched: %+v", p)
		}
	})
}
