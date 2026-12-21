// White-box rule tests moved from the node root package; the PS-env
// process parser tests move with the pure parser core they cover.

package claude

import "testing"

func TestParsePSEnv(t *testing.T) {
	out := ParsePSEnv("" +
		"  101 /home/me/.local/bin/claude --settings /p/a/settings.json --mcp-config /h/.persona/mcp.json --allowedTools x TERM=xterm CLAUDE_CONFIG_DIR=/p/a SHELL=/bin/zsh\n" +
		"  102 claude --resume x HOME=/home/me\n" + // the default directory: kept for its command line (offlauncher.go)
		"  103 node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js CLAUDE_CONFIG_DIR=/p/b\n" +
		"  104 /bin/zsh -c run CLAUDE_CONFIG_DIR=/p/c\n" + // a shell a claude started: not claude
		"garbage\n")
	want := map[int]ProcEnv{
		101: {ConfigDir: "/p/a", Cmd: true, MCPConfig: "/h/.persona/mcp.json", Settings: "/p/a/settings.json"}, // its --settings (#22771)
		102: {Cmd: true},
		103: {ConfigDir: "/p/b", Cmd: true},
	}
	if len(out) != len(want) || out[101] != want[101] || out[102] != want[102] || out[103] != want[103] {
		t.Fatalf("got %v", out)
	}
}

func TestParsePSEnvChecked(t *testing.T) {
	if _, complete := ParsePSEnvChecked("  101 claude CLAUDE_CONFIG_DIR=/p/a\n"); !complete {
		t.Fatal("a well-formed process line made the scan incomplete")
	}
	if _, complete := ParsePSEnvChecked("  101 claude CLAUDE_CONFIG_DIR=/p/a\ngarbage\n"); complete {
		t.Fatal("an unparsed non-empty line was treated as complete")
	}
}

func TestParsePSEnvLauncherVars(t *testing.T) {
	out := ParsePSEnv("" +
		"  201 claude --resume x ANTHROPIC_BASE_URL=https://gw.example.com/api ANTHROPIC_MODEL=model-a HOME=/home/me\n" +
		"  202 claude ANTHROPIC_BASE_URL=https://gw.example.com/api CLAUDE_CONFIG_DIR=/p/a\n" +
		"  203 claude MY_ANTHROPIC_MODEL=nope HOME=/home/me\n" + // another variable's suffix: not ours
		"  204 /bin/zsh ANTHROPIC_MODEL=model-a\n") // not claude
	want := map[int]ProcEnv{
		201: {BaseURL: "https://gw.example.com/api", Model: "model-a", Cmd: true},
		202: {ConfigDir: "/p/a", BaseURL: "https://gw.example.com/api", Cmd: true},
		203: {Cmd: true},
	}
	if len(out) != len(want) || out[201] != want[201] || out[202] != want[202] || out[203] != want[203] {
		t.Fatalf("got %v", out)
	}
	// /proc/<pid>/environ is NUL-separated.
	if e := ParseProcEnv("HOME=/h\x00ANTHROPIC_MODEL=model-b\x00ANTHROPIC_BASE_URL=https://other.example.com\x00"); e != (ProcEnv{BaseURL: "https://other.example.com", Model: "model-b"}) {
		t.Fatalf("environ: %+v", e)
	}
}
