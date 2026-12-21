package claude

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// psProcEnv is what the process scan keeps from a running Claude Code's
// environment and command line: its config directory, the API endpoint and
// model a launcher exports, fast-mode/vertex flags, and the command-line
// attributes that attribute a launcher (--mcp-config, --settings, --session-id).
// Every field is exported so the node alias and its white-box tables read them;
// the type itself stays unexported and ProcEnv is its alias, so this package
// grows no app-exported-record count.
type psProcEnv struct {
	ConfigDir       string // CLAUDE_CONFIG_DIR
	BaseURL         string // ANTHROPIC_BASE_URL
	Model           string // ANTHROPIC_MODEL
	FastUnavailable bool   // disabled by the environment or by a provider without fast mode
	Vertex          bool
	// From its command line, not its environment: Cmd says it was kept, MCPConfig
	// is then each --mcp-config value it was started with, NUL-separated ("" for none).
	Cmd       bool
	MCPConfig string
	// Settings is the last file-path --settings argument on the command line, as
	// written ("" for none or inline JSON). The node resolves a relative value
	// against the live process cwd before attribution.
	Settings string
	// SessionID is the session UUID named by --session-id / --resume on the
	// command line (empty for -p one-shots). Used only as a fallback when
	// sessions/<pid>.json is not available.
	SessionID string
}

// ProcEnv is the node process scan's environment/command-line record shape.
type ProcEnv = psProcEnv

// psEnvVarRe matches NAME=value in a NUL- (/proc/<pid>/environ) or
// space-separated (ps -E) environment.
func psEnvVarRe(name string) *lazyre.Regexp {
	return lazyre.New(`(?:^|[\x00\s])` + name + `=([^\x00\s]+)`)
}

var (
	psConfigDirRe   = psEnvVarRe("CLAUDE_CONFIG_DIR")
	psBaseURLRe     = psEnvVarRe("ANTHROPIC_BASE_URL")
	psModelRe       = psEnvVarRe("ANTHROPIC_MODEL")
	psDisableFastRe = psEnvVarRe("CLAUDE_CODE_DISABLE_FAST_MODE")
	psBedrockRe     = psEnvVarRe("CLAUDE_CODE_USE_BEDROCK")
	psFoundryRe     = psEnvVarRe("CLAUDE_CODE_USE_FOUNDRY")
	psVertexRe      = psEnvVarRe("CLAUDE_CODE_USE_VERTEX")
)

// psEnvFlag reports whether an environment variable value represents a truthy flag.
func psEnvFlag(value string) bool {
	switch strings.ToLower(value) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ParseProcEnv picks the variables ProcEnv keeps out of an environment listing.
func ParseProcEnv(env string) ProcEnv {
	get := func(re *lazyre.Regexp) string {
		if m := re.FindStringSubmatch(env); m != nil {
			return m[1]
		}
		return ""
	}
	return ProcEnv{
		ConfigDir: get(psConfigDirRe), BaseURL: get(psBaseURLRe), Model: get(psModelRe),
		FastUnavailable: psEnvFlag(get(psDisableFastRe)) || psEnvFlag(get(psBedrockRe)) || psEnvFlag(get(psFoundryRe)),
		Vertex:          psEnvFlag(get(psVertexRe)),
	}
}

// ParsePSEnv reads `ps -E -o pid=,command=` output: the command line is followed by the environment.
func ParsePSEnv(s string) map[int]ProcEnv {
	out, _ := ParsePSEnvChecked(s)
	return out
}

// ParsePSEnvChecked is ParsePSEnv and whether every non-empty line was a process
// line. A line ps printed but this parser could not identify may have been a
// claude, so the caller must keep roots rather than omit them.
func ParsePSEnvChecked(s string) (map[int]ProcEnv, bool) {
	out := map[int]ProcEnv{}
	complete := true
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			complete = false
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			complete = false
			continue
		}
		if !IsClaudeCmd(f[1:]) {
			continue
		}
		pe := ParseProcEnv(line)
		pe.Cmd, pe.MCPConfig = true, psMCPConfigs(line)
		if settings := psSettingsFlag(line); settings != "" {
			pe.Settings = settings
		}
		out[pid] = pe
	}
	return out, complete
}

// IsClaudeCmd reports whether the command line runs Claude Code: its native
// binary, or its script under node / bun.
func IsClaudeCmd(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch psProgramBaseName(argv[0]) {
	case "claude":
		return true
	case "node", "bun":
		return len(argv) > 1 && strings.Contains(argv[1], "claude")
	}
	return false
}

// psMCPConfigs are the --mcp-config values of a `ps -E` line, NUL-separated:
// the value after " --mcp-config " runs up to the next option, so a path with a
// space in it stays whole.
func psMCPConfigs(line string) string {
	var out []string
	for rest := line; ; {
		i := strings.Index(rest, " --mcp-config ")
		if i < 0 {
			return strings.Join(out, "\x00")
		}
		rest = rest[i+len(" --mcp-config "):]
		end := strings.Index(rest, " -")
		if end < 0 {
			end = len(rest)
		}
		if v := strings.TrimSpace(rest[:end]); v != "" {
			out = append(out, v)
		}
		rest = rest[end:]
	}
}

// psEnvAssignRe matches the next environment assignment in a ps line, so a
// --settings value stops before the environment begins.
var psEnvAssignRe = lazyre.New(`\s[A-Za-z_][A-Za-z0-9_]*=`)

// psSettingsFlag extracts the last file-path --settings value from a
// `ps -E -o pid=,command=` line. Inline JSON objects are ignored.
func psSettingsFlag(line string) string {
	if before, _, ok := strings.Cut(line, " -- "); ok {
		line = before
	}
	var out string
	for rest := line; ; {
		iSp := strings.Index(rest, " --settings ")
		iEq := strings.Index(rest, " --settings=")
		var idx, step int
		switch {
		case iSp >= 0 && (iEq < 0 || iSp < iEq):
			idx, step = iSp, len(" --settings ")
		case iEq >= 0:
			idx, step = iEq, len(" --settings=")
		default:
			out = strings.TrimSpace(out)
			if out == "" || strings.HasPrefix(out, "{") {
				return ""
			}
			return out
		}
		rest = rest[idx+step:]
		end := len(rest)
		if j := strings.Index(rest, " -"); j >= 0 && j < end {
			end = j
		}
		if loc := psEnvAssignRe.FindStringIndex(rest); loc != nil && loc[0] < end {
			end = loc[0]
		}
		if v := strings.TrimSpace(rest[:end]); v != "" {
			out = v
		}
		rest = rest[end:]
	}
}
