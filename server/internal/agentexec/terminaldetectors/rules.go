package terminaldetectors

import (
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/codex/traex"
	"github.com/nwverse/persona/server/internal/host"
)

var (
	claudeAdapter = agentexec.AdapterKey{Family: agentexec.FamilyClaude, Protocol: agentexec.ProtocolCLI}
	codexAdapter  = agentexec.AdapterKey{Family: agentexec.FamilyCodex, Protocol: agentexec.ProtocolAppServer}
	agyAdapter    = agentexec.AdapterKey{Family: agentexec.FamilyAgy, Protocol: agentexec.ProtocolACP}
	traexAdapter  = agentexec.AdapterKey{Family: agentexec.FamilyTraex, Protocol: agentexec.ProtocolCLI}
)

// detectClaude mirrors the canonical host.IsClaudeCmd argv rule plus the node
// --session-id/--resume/-r extraction and the CLAUDE_CODE_SESSION_ID env
// binding. Title is only a fallback when the foreground is not a shell, so a
// stale "Claude Code" title left by an exited program cannot claim the pane.
func detectClaude(snap agentexec.TerminalSnapshot) (agentexec.PaneClaim, bool) {
	argv := snap.ForegroundArgv
	argvClaude := host.IsClaudeCmd(argv) || claudeCLIPathArgv(argv)
	argvID := claudeSessionID(argv)
	envID := ""
	if id := snap.Env["CLAUDE_CODE_SESSION_ID"]; validSessionID(id) {
		envID = id
	}
	hostFamily := hostAppFamily(snap.HostApp)
	titleClaude := isClaudeTitle(snap.Title) || isClaudeTitle(snap.RawTitle)

	if argvClaude {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceArgv, Detail: "claude foreground command"}}
		sid := firstNonEmpty(argvID, envID)
		if envID != "" {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "CLAUDE_CODE_SESSION_ID"})
		}
		if titleClaude {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceTitle, Detail: "Claude Code title"})
		}
		return claim(snap.Ref, claudeAdapter, agentexec.SessionID(sid), agentexec.ConfidenceHigh, ev...), true
	}
	if hostFamily == agentexec.FamilyClaude {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceHostStatus, Detail: "native status app claude"}}
		if envID != "" {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "CLAUDE_CODE_SESSION_ID"})
		}
		return claim(snap.Ref, claudeAdapter, agentexec.SessionID(envID), agentexec.ConfidenceMedium, ev...), true
	}
	if envID != "" || envTruthy(snap.Env["CLAUDECODE"]) {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceEnv, Detail: "Claude environment marker"}}
		return claim(snap.Ref, claudeAdapter, agentexec.SessionID(envID), agentexec.ConfidenceMedium, ev...), true
	}
	if titleClaude && hasNonShellForeground(argv) {
		return claim(snap.Ref, claudeAdapter, "", agentexec.ConfidenceLow,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceTitle, Detail: "default Claude Code title"}), true
	}
	return agentexec.PaneClaim{}, false
}

// claudeCLIPathArgv covers the flag-wrapped node invocation the cheap
// host.IsClaudeCmd argv[1] test misses: the entry script ends in the canonical
// @anthropic-ai/claude-code/cli.js path or is named claude*. It inspects only
// the actual launch positions — argv[0], the entry script of a supported
// interpreter (node/bun, with flags skipped) and the command behind an `env`
// wrapper. A "claude" token anywhere else is an argument to another program
// (`vim claude`, `codex exec claude`) and must never identify Claude Code.
func claudeCLIPathArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if isClaudeCLIProgramToken(argv[0]) {
		return true
	}
	if isJSInterpreter(argvBase(argv[0])) {
		if idx := jsScriptIndex(argv); idx > 0 && isClaudeCLIProgramToken(argv[idx]) {
			return true
		}
	}
	if argvBase(argv[0]) == "env" {
		if idx := envCommandIndex(argv); idx >= 0 {
			if isClaudeCLIProgramToken(argv[idx]) {
				return true
			}
			if isJSInterpreter(argvBase(argv[idx])) {
				rest := argv[idx:]
				if j := jsScriptIndex(rest); j > 0 && isClaudeCLIProgramToken(rest[j]) {
					return true
				}
			}
		}
	}
	return false
}

// isClaudeCLIProgramToken reports whether one launch-position token is the
// Claude Code executable or its canonical entry script.
func isClaudeCLIProgramToken(token string) bool {
	lower := strings.ToLower(strings.ReplaceAll(token, "\\", "/"))
	if strings.HasSuffix(lower, "/claude-code/cli.js") {
		return true
	}
	switch argvBase(token) {
	case "claude", "claude.js", "claude.mjs", "claude.cjs":
		return true
	}
	return false
}

// isJSInterpreter reports whether base is a supported JavaScript runtime that
// launches a script as its first positional argument.
func isJSInterpreter(base string) bool {
	switch base {
	case "node", "nodejs", "bun":
		return true
	default:
		return false
	}
}

// envCommandIndex returns the index of the command `env` executes after its
// options and NAME=VALUE assignments, or -1 when no command follows. It only
// skips the small, stable env(1) option grammar; unknown options are treated as
// flags and skipped one token at a time.
func envCommandIndex(argv []string) int {
	i := 1
	for i < len(argv) {
		a := argv[i]
		if a == "--" {
			i++
			// A trailing bare "--" has no command after it: return -1 rather
			// than the out-of-range index len(argv).
			if i >= len(argv) {
				return -1
			}
			return i
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			if _, _, hasInline := strings.Cut(a, "="); !hasInline && envOptionTakesValue(a) {
				i += 2 // option plus its separate value
				continue
			}
			i++
			continue
		}
		if isEnvAssignment(a) {
			i++
			continue
		}
		return i
	}
	return -1
}

func envOptionTakesValue(opt string) bool {
	switch opt {
	case "-u", "--unset", "-C", "--chdir", "-S", "--split-string", "--argv0":
		return true
	default:
		return false
	}
}

// isEnvAssignment reports whether token is a NAME=VALUE environment assignment.
func isEnvAssignment(token string) bool {
	name, _, ok := strings.Cut(token, "=")
	if !ok || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

// claudeSessionID is the snapshot-local port of node.argvSessionID: explicit
// --session-id/--resume/-r before "--", --fork-session invalidates the whole
// extraction, and a resume id wins over a session id.
func claudeSessionID(argv []string) string {
	if len(argv) < 2 {
		return ""
	}
	var sessionID, resumeID string
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if a == "--fork-session" || strings.HasPrefix(a, "--fork-session=") {
			return ""
		}
		switch {
		case a == "--session-id" && i+1 < len(argv):
			i++
			if validSessionID(argv[i]) {
				sessionID = argv[i]
			}
		case strings.HasPrefix(a, "--session-id="):
			if v := strings.TrimPrefix(a, "--session-id="); validSessionID(v) {
				sessionID = v
			}
		case (a == "--resume" || a == "-r") && i+1 < len(argv):
			i++
			if validSessionID(argv[i]) {
				resumeID = argv[i]
			}
		case strings.HasPrefix(a, "--resume="):
			if v := strings.TrimPrefix(a, "--resume="); validSessionID(v) {
				resumeID = v
			}
		case strings.HasPrefix(a, "-r="):
			if v := strings.TrimPrefix(a, "-r="); validSessionID(v) {
				resumeID = v
			}
		}
	}
	return firstNonEmpty(resumeID, sessionID)
}

func isClaudeTitle(title string) bool {
	return strings.TrimSpace(host.StripSpinner(title)) == "Claude Code"
}

// detectCodex recognizes Codex from its argv program (canonical host rule plus
// flag-aware node/bun script lookup), the native CODEX_THREAD_ID env binding
// and the host status app. Codex title is a thread name plus directory, not a
// family literal, so it corroborates an identified claim rather than naming the
// family alone.
func detectCodex(snap agentexec.TerminalSnapshot) (agentexec.PaneClaim, bool) {
	argv := snap.ForegroundArgv
	argvCodex := codexArgv(argv)
	resumeID := codexResumeID(argv)
	envID := ""
	if id := snap.Env["CODEX_THREAD_ID"]; validSessionID(id) {
		envID = id
	}
	hostFamily := hostAppFamily(snap.HostApp)
	titleNamed := codexTitleNamed(snap.Title) || codexTitleNamed(snap.RawTitle)

	if argvCodex {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceArgv, Detail: "codex foreground command"}}
		sid := firstNonEmpty(resumeID, envID)
		if resumeID != "" {
			ev[0].Detail = "codex resume " + resumeID
		}
		if envID != "" {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "CODEX_THREAD_ID"})
		}
		if titleNamed {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceTitle, Detail: "codex thread title"})
		}
		return claim(snap.Ref, codexAdapter, agentexec.SessionID(sid), agentexec.ConfidenceHigh, ev...), true
	}
	if hostFamily == agentexec.FamilyCodex {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceHostStatus, Detail: "native status app codex"}}
		if envID != "" {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "CODEX_THREAD_ID"})
		}
		return claim(snap.Ref, codexAdapter, agentexec.SessionID(envID), agentexec.ConfidenceMedium, ev...), true
	}
	if envID != "" {
		return claim(snap.Ref, codexAdapter, agentexec.SessionID(envID), agentexec.ConfidenceMedium,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "CODEX_THREAD_ID"}), true
	}
	return agentexec.PaneClaim{}, false
}

// codexArgv mirrors the host.AgentOfCmd codex branch and adds the flag-aware
// node/bun script lookup from codexdiscovery.Command without importing the
// heavier discovery package. Shell wrappers (`sh -c`, `ssh host codex`) are
// intentionally not unwrapped, matching the established negatives.
func codexArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if host.AgentOfCmd(argv) == "codex" {
		return true
	}
	b := argvBase(argv[0])
	if b == "codex" {
		return true
	}
	if strings.ContainsAny(argv[0], "/\\") && (strings.HasPrefix(b, "codex-") || strings.HasPrefix(b, "codex_")) {
		return true
	}
	switch b {
	case "node", "nodejs", "bun":
		if idx := jsScriptIndex(argv); idx > 0 {
			sb := argvBase(argv[idx])
			if sb == "codex" || sb == "codex.js" || sb == "codex.mjs" || sb == "codex.cjs" ||
				strings.Contains(strings.ToLower(strings.ReplaceAll(argv[idx], "\\", "/")), "/codex/") {
				return true
			}
		}
	}
	return false
}

// jsScriptIndex returns the index of the first non-flag script token after a
// node/bun runtime, skipping runtime flags and their values. Inline eval/print
// modes return -1.
func jsScriptIndex(argv []string) int {
	runtimeFlagsValue := map[string]bool{
		"-r": true, "--require": true, "--import": true, "--loader": true,
		"--experimental-loader": true, "-C": true, "--conditions": true,
		"--env-file": true, "--env-file-if-exists": true, "--title": true,
		"--max-old-space-size": true, "--eval": true, "--print": true,
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			if i+1 < len(argv) {
				return i + 1
			}
			return -1
		}
		if strings.HasPrefix(a, "-") {
			if a == "-e" || a == "--eval" || a == "-p" || a == "--print" || a == "-c" || a == "--check" ||
				strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print=") {
				return -1
			}
			if !strings.Contains(a, "=") && runtimeFlagsValue[a] && i+1 < len(argv) {
				i++
			}
			continue
		}
		return i
	}
	return -1
}

// codexResumeID extracts the real codex resume form (`codex resume <thread>`,
// including a leading `--remote <endpoint>` / `--no-alt-screen`) and the
// `queue --thread/--resume <id>` desktop form. The broad TRAE-style
// `--resume <id>` top-level flag is not part of codex's grammar but is accepted
// when it carries a valid id because it is unambiguous.
func codexResumeID(argv []string) string {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break // everything after is a prompt, not a resume selector
		}
		switch {
		case a == "resume" && i+1 < len(argv) && validSessionID(argv[i+1]):
			return argv[i+1]
		case a == "--thread" && i+1 < len(argv) && validSessionID(argv[i+1]):
			return argv[i+1]
		case a == "--resume" && i+1 < len(argv) && validSessionID(argv[i+1]):
			return argv[i+1]
		case strings.HasPrefix(a, "--resume="):
			if v := strings.TrimPrefix(a, "--resume="); validSessionID(v) {
				return v
			}
		}
	}
	return ""
}

// codexTitleNamed reports whether a title has the codex "<thread name> | <dir>"
// shape (the last ASCII " | " split). It is a corroboration signal only.
func codexTitleNamed(title string) bool {
	return strings.LastIndex(title, " | ") > 0
}

// detectAgy recognizes the Antigravity CLI. The interactive `agy` TUI is a
// dedicated per-pane writer; `agy acp` is the shared Agent-Client-Protocol
// companion server and is flagged SharedWriter so the arbitrator refuses to
// bind it to one terminal without an exclusive conversation argv.
func detectAgy(snap agentexec.TerminalSnapshot) (agentexec.PaneClaim, bool) {
	argv := snap.ForegroundArgv
	isAgy := len(argv) > 0 && argvBase(argv[0]) == "agy"
	convArg := agyConversationID(argv)
	envConv := ""
	if id := snap.Env["ANTIGRAVITY_CONVERSATION_ID"]; validUUID(id) {
		envConv = id
	}
	hostFamily := hostAppFamily(snap.HostApp)

	// ACP parsing scans argument positions for "acp", so it must only run when
	// the executable itself is agy; otherwise `vim acp` or `codex ... acp` would
	// be misread as the shared Agy ACP writer.
	if isAgy && agyArgvIsACP(argv) {
		// Shared companion writer: never a single-pane claim on its own.
		c := claim(snap.Ref, agyAdapter, agentexec.SessionID(firstNonEmpty(convArg, envConv)),
			agentexec.ConfidenceHigh,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceWriterLock, Detail: "shared agy acp companion"})
		c.SharedWriter = true
		return c, true
	}
	if isAgy {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceArgv, Detail: "agy foreground command"}}
		sid := firstNonEmpty(convArg, envConv)
		if convArg != "" {
			ev[0].Detail = "agy --conversation " + convArg
		}
		if envConv != "" {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "ANTIGRAVITY_CONVERSATION_ID"})
		}
		return claim(snap.Ref, agyAdapter, agentexec.SessionID(sid), agentexec.ConfidenceHigh, ev...), true
	}
	if envConv != "" {
		return claim(snap.Ref, agyAdapter, agentexec.SessionID(envConv), agentexec.ConfidenceMedium,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceEnv, Detail: "ANTIGRAVITY_CONVERSATION_ID"}), true
	}
	if hostFamily == agentexec.FamilyAgy {
		return claim(snap.Ref, agyAdapter, agentexec.SessionID(envConv), agentexec.ConfidenceMedium,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceHostStatus, Detail: "native status app antigravity"}), true
	}
	return agentexec.PaneClaim{}, false
}

// agyConversationID extracts an explicit conversation from
// --conversation/-r/--resume flags, validating the strict UUID grammar the
// agy pane path uses.
func agyConversationID(argv []string) string {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if v, ok := strings.CutPrefix(a, "--conversation="); ok && validUUID(v) {
			return v
		}
		if v, ok := strings.CutPrefix(a, "-r="); ok && validUUID(v) {
			return v
		}
		switch a {
		case "--conversation", "-r", "--resume", "-resume":
			if i+1 < len(argv) && validUUID(argv[i+1]) {
				return argv[i+1]
			}
		}
	}
	return ""
}

// agyArgvIsACP is the snapshot-local port of node.agyArgvIsACP: skip known
// leading global flags, fail closed on unknown flags or missing values, and
// require a positional "acp".
func agyArgvIsACP(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			return i+1 < len(argv) && argv[i+1] == "acp"
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return arg == "acp"
		}
		trimmed := arg[1:]
		if strings.HasPrefix(trimmed, "-") {
			trimmed = trimmed[1:]
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "=") {
			return false
		}
		name, _, hasInline := strings.Cut(trimmed, "=")
		switch name {
		case "settings", "gemini_dir", "app_data_dir", "log-file", "add-dir", "agent",
			"conversation", "r", "resume", "effort", "i", "prompt-interactive",
			"input-format", "json-schema", "mode", "model", "output-format",
			"p", "print", "prompt", "print-timeout", "project":
			if !hasInline {
				i++
			}
		case "c", "continue", "dangerously-skip-permissions", "disable-slash-commands",
			"new-project", "remote-agent", "remote-control", "sandbox":
		default:
			return false
		}
	}
	return false
}

// detectTraex uses the shared, already-tested traex protocol core for resume
// extraction and app-server detection, and applies the writer-lock precedence
// the node pass固化: explicit resume argv beats a dedicated per-terminal writer,
// which beats a shared app-server writer that can never bind one pane alone.
func detectTraex(snap agentexec.TerminalSnapshot) (agentexec.PaneClaim, bool) {
	argv := snap.ForegroundArgv
	unwrapped := traex.UnwrapRunner(argv)
	program := len(unwrapped) > 0 && traex.IsProgram(unwrapped[0])
	resumeID := traex.ResumedIDFromArgs(argv, false, nil, nil)
	appServer := traex.AppServerArgs(argv)
	hostFamily := hostAppFamily(snap.HostApp)

	var direct, shared []agentexec.WriterBinding
	for _, w := range snap.Writers {
		if w.Shared {
			shared = append(shared, w)
		} else {
			direct = append(direct, w)
		}
	}

	// 1. Explicit foreground resume/conversation is the strongest, exclusive.
	if resumeID != "" {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceArgv, Detail: "traex resume " + resumeID}}
		if len(direct) > 0 && len(direct[0].SessionIDs) > 0 {
			ev = append(ev, agentexec.ClaimEvidence{Kind: agentexec.EvidenceWriterLock, Detail: "per-pane writer lock"})
		}
		return claim(snap.Ref, traexAdapter, agentexec.SessionID(resumeID), agentexec.ConfidenceHigh, ev...), true
	}

	// 2. A dedicated per-terminal writer lock binds this pane. Include the argv
	//    program as corroboration when present so argv stays the top evidence.
	if len(direct) > 0 && len(direct[0].SessionIDs) > 0 {
		ev := []agentexec.ClaimEvidence{{Kind: agentexec.EvidenceWriterLock, Detail: "per-pane writer lock"}}
		if program {
			ev = append([]agentexec.ClaimEvidence{{Kind: agentexec.EvidenceArgv, Detail: "traex foreground command"}}, ev...)
		}
		return claim(snap.Ref, traexAdapter, direct[0].SessionIDs[0], agentexec.ConfidenceHigh, ev...), true
	}

	// 3. A shared app-server / cross-terminal writer never binds a pane alone;
	//    emit the claim flagged shared so the arbitrator fails closed with a
	//    structured rejection reason.
	if appServer || len(shared) > 0 {
		sid := agentexec.SessionID("")
		detail := "shared app-server writer"
		if len(shared) > 0 && len(shared[0].SessionIDs) > 0 {
			sid = shared[0].SessionIDs[0]
		}
		if appServer {
			detail = "traex app-server argv"
		}
		c := claim(snap.Ref, traexAdapter, sid, agentexec.ConfidenceHigh,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceWriterLock, Detail: detail})
		c.SharedWriter = true
		return c, true
	}

	// 4. A recognized traex foreground program with no conversation id.
	if program {
		return claim(snap.Ref, traexAdapter, "", agentexec.ConfidenceHigh,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceArgv, Detail: "traex foreground command"}), true
	}

	// 5. Native host status app as a medium family hint.
	if hostFamily == agentexec.FamilyTraex {
		return claim(snap.Ref, traexAdapter, "", agentexec.ConfidenceMedium,
			agentexec.ClaimEvidence{Kind: agentexec.EvidenceHostStatus, Detail: "native status app traex"}), true
	}
	return agentexec.PaneClaim{}, false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
