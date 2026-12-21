package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// The environment the engines give a pane's processes, naming the pane (node/host*.go set and read the same names).
const (
	HerdrPaneEnv      = "HERDR_PANE_ID"     // classic herdr
	HerdrSessionEnv   = "HERDR_SESSION"     // classic herdr: the named session the pane is in (none: the default server)
	HerdrSocketEnv    = "HERDR_SOCKET_PATH" // classic herdr: its server's socket, in the session's directory
	HerdrCorePaneEnv  = "HC_TERMINAL_ID"    // herdr-core (Herdr App)
	OrcaPaneEnv       = "ORCA_PANE_KEY"     // Orca
	OrcaLegacyPaneEnv = "ORCA_AGENT_PANE"   // older Orca
	TernPaneEnv       = "TERN_PANE"         // Tern
	RexPaneEnv        = "REX_BLOCK"         // Rex
)

// GlobalHookFlag marks the report-only entries the node puts in the user's own Claude Code settings
// (node/globalhooks.go): `<binary> hook --persona-global`.
const GlobalHookFlag = "--persona-global"

// HomeFlag names the data directory, and so the node, of a hook in exec form (`<binary> hook --persona-home <dir>`,
// the live replies plugin's: node/generated.go displayHooks). Claude Code starts that one without a shell, so it cannot
// have PERSONA_HOME in front as the shell-form hooks do.
const HomeFlag = "--persona-home"

// DispatchReadonlyFlag marks the dedicated wildcard PreToolUse hook entry attached only to read-only Claude
// dispatches (node/generated.go). It enforces read-only fail-closed checks without duplicating ordinary hook events.
const DispatchReadonlyFlag = "--dispatch-readonly"

// HookPane is the pane a hook runs in, from its environment, as a stored PaneRef: herdr's HERDR_PANE_ID as it always
// was in the default server, qualified with its session in a named one ("@<session>:w4:p1", herdr.PaneOf, #2196),
// else herdr-core's HC_TERMINAL_ID ("herdr-core:t7"), else Orca's ORCA_PANE_KEY (or its older ORCA_AGENT_PANE:
// "orca:<tabId>:<leafId>"), else Tern's TERN_PANE ("tern:<block>"); "" in none. A node whose own herdr server is a
// named session writes its panes the other way round and translates (node ownPane).
func HookPane(getenv func(string) string) string {
	if p := getenv(HerdrPaneEnv); p != "" {
		return herdr.PaneOf(p, herdr.EnvSession(getenv), "")
	}
	if t := getenv(HerdrCorePaneEnv); t != "" {
		return host.PaneRef{Kind: host.HerdrCore, ID: t}.String()
	}
	for _, v := range []string{OrcaPaneEnv, OrcaLegacyPaneEnv} {
		if k := getenv(v); k != "" {
			return host.PaneRef{Kind: host.Orca, ID: k}.String()
		}
	}
	if b := getenv(TernPaneEnv); b != "" {
		return host.PaneRef{Kind: host.Tern, ID: b}.String()
	}
	if b := getenv(RexPaneEnv); b != "" {
		return host.PaneRef{Kind: host.Rex, ID: b}.String()
	}
	return ""
}

// RunHook is `<binary> hook [--persona-home <dir>] [--persona-global]`: a Claude Code hook's input on stdin, what the
// hook prints on stdout (nothing: let the TUI decide). The node writes that command into the settings of the Agents it
// starts and, with GlobalHookFlag, into the user's own (node/generated.go, node/globalhooks.go).
func RunHook(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) {
	if len(args) >= 2 && args[0] == HomeFlag {
		if args[1] != "" {
			_ = os.Setenv("PERSONA_HOME", args[1]) // read by SocketPath, as from a shell-form hook's environment
		}
		args = args[2:]
	}
	if len(args) > 0 && args[0] == AgyFlag { // an entry in the Antigravity CLI's hooks: report only, prints {}
		RunAgyHook(ctx, args[1:], stdin, stdout, os.Getenv)
		return
	}
	if len(args) > 0 && args[0] == CursorFlag { // an entry in the Cursor CLI's user hooks: report only, prints {}
		RunCursorHook(ctx, args[1:], stdin, stdout, os.Getenv)
		return
	}
	readonlyFlag := len(args) > 0 && args[0] == DispatchReadonlyFlag
	if readonlyFlag {
		args = args[1:]
	}
	input, err := io.ReadAll(stdin)
	if err != nil || !json.Valid(input) {
		if readonlyFlag || os.Getenv(DispatchReadonlyEnv) == "1" {
			out := dispatchReadonlyUnavailable(ctx, "PreToolUse")
			_, _ = stdout.Write(append(out, '\n'))
		}
		return
	}
	if len(args) > 0 && args[0] == GlobalHookFlag { // an entry in the user's settings.json: report only
		ReportHook(ctx, input, HookPane(os.Getenv))
		return
	}
	if blockedPersonadRPCBash(input) {
		_, _ = stdout.Write(append(personadRPCDenyOutput(ctx), '\n'))
		return
	}
	if err := persistAssistantShellPATH(input, os.Getenv); err != nil {
		out, _ := json.Marshal(map[string]any{
			"continue":   false,
			"stopReason": i18n.T(i18n.From(ctx), "node-larkgate.shell_env_unavailable"),
		})
		_, _ = stdout.Write(append(out, '\n'))
		return
	}
	if len(args) >= 2 && args[0] == GateWordsFlag && !mentionsGateWord(input, args[1]) {
		return // an Agent's Bash command mentioning none of the gate's words: nothing to ask the node
	}
	if len(args) > 0 && args[0] == CuaOnlyFlag && !runsCua(input) {
		return // an Agent's Bash command that does not run cua-driver: nothing to ask the node
	}
	if isDisplay(input) {
		Display(ctx, input)
		return
	}
	out := runHookRequest(ctx, input, HookPane(os.Getenv), len(args) > 0 && args[0] == ResultContextFlag, readonlyFlag)
	if len(out) == 0 {
		return
	}
	// PreCompact consumes plain stdout. Unwrap only this event's JSON
	// transport string, leaving every structured hook response unchanged.
	if out[0] == '"' {
		var event struct {
			Name string `json:"hook_event_name"`
		}
		var evidence string
		if json.Unmarshal(input, &event) == nil && event.Name == "PreCompact" && json.Unmarshal(out, &evidence) == nil {
			out = []byte(evidence)
		}
	}
	_, _ = stdout.Write(append(out, '\n'))
}

// GateWordsFlag marks the Bash hook of the Agents Persona starts on a Mac (node/generated.go): only a Bash command
// that mentions one of its words (comma-separated) goes to the node's gates (node/cua_gate.go, node/op_gate.go); any
// other returns at once, so the Agent's Bash never waits on the node, not even while it restarts. The words are
// matched as whole words, so "open" and "grep op" do not count as an `op` call.
const GateWordsFlag = "--gate-words"

// CuaOnlyFlag is the older spelling of GateWordsFlag with the one word "cua-driver" (#4349). Settings written by an
// earlier node still carry it; generated.go now writes GateWordsFlag so the op gate is reached too.
const CuaOnlyFlag = "--cua-only"

// mentionsGateWord: the hook is a Bash PreToolUse whose command mentions one of the words.
func mentionsGateWord(input json.RawMessage, words string) bool {
	var in struct {
		Event     string `json:"hook_event_name"`
		Tool      string `json:"tool_name"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(input, &in) != nil || in.Event != "PreToolUse" || in.Tool != "Bash" {
		return false
	}
	for _, w := range strings.Split(words, ",") {
		if w != "" && mentionsWord(in.ToolInput.Command, w) {
			return true
		}
	}
	return false
}

// mentionsWord checks a shell command after its quotes and escapes are removed: `o'p'` runs the same program as `op`.
func mentionsWord(s, word string) bool {
	if containsWord(s, word) {
		return true
	}
	cleaned := strings.NewReplacer("'", "", "\"", "", "\\", "").Replace(s)
	if containsWord(cleaned, word) {
		return true
	}
	segs, ok := shellcmd.Split(s)
	if !ok {
		return false
	}
	for _, seg := range segs {
		for _, w := range seg.Words {
			if w == word || filepath.Base(w) == word ||
				strings.HasPrefix(w, "$") && strings.EqualFold(strings.Trim(w[1:], "{}"), word) {
				return true
			}
		}
		for _, nested := range seg.Nested {
			if mentionsWord(nested, word) {
				return true
			}
		}
	}
	return false
}

// containsWord: word appears in s between boundaries that are not letters, digits or underscores ("op" in "op vault",
// not in "open"; "cua-driver" in "cua-driver call").
func containsWord(s, word string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		at := i + j
		before := byte(0)
		if at > 0 {
			before = s[at-1]
		}
		after := byte(0)
		if end := at + len(word); end < len(s) {
			after = s[end]
		}
		if !wordByte(before) && !wordByte(after) {
			return true
		}
		i = at + 1
	}
}

func wordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'A' <= b && b <= 'Z' || 'a' <= b && b <= 'z'
}

// runsCua: the hook is a Bash PreToolUse whose command mentions cua-driver.
func runsCua(input json.RawMessage) bool {
	var in struct {
		Event     string `json:"hook_event_name"`
		Tool      string `json:"tool_name"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	return json.Unmarshal(input, &in) == nil && in.Event == "PreToolUse" && in.Tool == "Bash" &&
		mentionsWord(in.ToolInput.Command, "cua-driver")
}

// Hook hands a Claude Code hook's input to the node and returns what the hook should print (nil: let the TUI decide).
// When the node goes away while the phone is deciding (a hub or node restart) it reconnects to the next node with the
// same request for up to ResumeWait: the interaction keeps its id, and the hub keeps it pending through the gap.
// Without a node, opted-in write checks deny and ordinary hooks leave the decision to the TUI. So do they when a resident
// node answers from standby (its manager is away), since nothing checked the write.
func Hook(ctx context.Context, input json.RawMessage, pane string) json.RawMessage {
	return runHookRequest(ctx, input, pane, false, false)
}

// ResultContextFlag is present only in settings that also install both result hooks.
const ResultContextFlag = "--result-context"

func runHookRequest(ctx context.Context, input json.RawMessage, pane string, resultContext, readonlyOnly bool) json.RawMessage {
	var cached struct {
		HookEventName string `json:"hook_event_name"`
		ToolName      string `json:"tool_name"`
	}
	parsed := json.Unmarshal(input, &cached) == nil
	writeBoundary := cached.HookEventName == "PreToolUse" && os.Getenv("PERSONA_MAIN_WRITE_BOUNDARY") == "1"
	dispatchReadonly := readonlyOnly || (os.Getenv(DispatchReadonlyEnv) == "1" && (!parsed || cached.HookEventName == "PreToolUse"))
	if parsed && cached.HookEventName == "PreToolUse" && cached.ToolName == "PowerShell" && !writeBoundary && !dispatchReadonly {
		return json.RawMessage(`{"continue":true}`)
	}
	req := Request{Kind: "hook", Input: input, Pane: pane, Attempt: NewAttempt(), WriteBoundary: writeBoundary, DispatchReadonly: dispatchReadonly, ReadonlyOnly: readonlyOnly, ResultContext: resultContext}
	req.AgentPID, req.AgentStart = AgentOf(input)
	line, err := dialHook(ctx, cached.HookEventName, req, Dial)
	if err != nil {
		if dispatchReadonly {
			return dispatchReadonlyUnavailable(ctx, cached.ToolName)
		}
		if writeBoundary {
			return writeBoundaryUnavailable(ctx, cached.ToolName)
		}
		return nil
	}
	var resp struct {
		Output  json.RawMessage `json:"output"`
		Standby bool            `json:"standby"`
	}
	_ = json.Unmarshal(line, &resp)
	if resp.Standby {
		if dispatchReadonly {
			if out := dispatchReadonlyUnavailable(ctx, cached.ToolName); out != nil {
				return out
			}
		}
		if writeBoundary {
			if out := writeBoundaryUnavailable(ctx, cached.ToolName); out != nil {
				return out
			}
		}
	}
	if len(resp.Output) == 0 || string(resp.Output) == "null" {
		return nil
	}
	return resp.Output
}

// Result hooks have no waiter to resume after a restart. Bound the one
// attempt while allowing the node's one-second event notification to finish.
func dialHook(ctx context.Context, event string, req Request, dial Dialer) ([]byte, error) {
	if event == "SubagentStop" || event == "PreCompact" || event == "PostToolUse" || event == "PostToolUseFailure" {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return dial(ctx, req)
	}
	ctx, cancel := context.WithTimeout(ctx, HookTimeout+ResumeWait)
	defer cancel()
	return DialResumable(ctx, dial, req)
}

// dispatchReadonlyUnavailable fails closed for a read-only dispatch when the node is unreachable
// or in standby: only known read-only built-ins pass; every other tool is denied before execution.
func dispatchReadonlyUnavailable(ctx context.Context, tool string) json.RawMessage {
	switch tool {
	case "Read", "Grep", "Glob", "LS", "NotebookRead", "WebFetch", "WebSearch", "ToolSearch", "AskUserQuestion":
		return nil
	}
	subject := tool
	if subject == "" {
		subject = "unknown"
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny",
		"permissionDecisionReason": i18n.T(i18n.From(ctx), "node-dispatch-readonly.unavailable", i18n.Args{"subject": subject}),
	}})
	return out
}

// writeBoundaryUnavailable is the write boundary's refusal of a write tool that no node could check; nil for any
// other tool, which the TUI decides.
func writeBoundaryUnavailable(ctx context.Context, tool string) json.RawMessage {
	switch tool {
	case "Bash", "PowerShell", "Edit", "Write", "MultiEdit", "NotebookEdit", "edit_file", "write_file":
		out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": "PreToolUse", "permissionDecision": "deny",
			"permissionDecisionReason": i18n.T(i18n.From(ctx), "node-write-boundary.unavailable"),
		}})
		return out
	}
	return nil
}

// reportTimeout is how long a report-only hook waits for the node; it asks for nothing, so a node that does not
// answer at once is not worth holding the process for.
const reportTimeout = 3 * time.Second

// ReportHook hands a global report-only hook's input to the node and returns at once when there is nothing to report
// to: not in a pane Persona knows, or no node socket. It prints nothing either way (the entries are async).
func ReportHook(ctx context.Context, input json.RawMessage, pane string) {
	if pane == "" {
		return
	}
	if !hasNodeSocket() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	req := Request{Kind: "hook", Input: input, Pane: pane, ReportOnly: true}
	req.AgentPID, req.AgentStart = AgentOf(input) // the counters need it as much as a plugin hook's do
	_, _ = Dial(ctx, req)
}

// DisplayEvent is the hook event that carries a reply's lines as Claude Code shows them: only the Agents Persona starts
// have it, in their live replies plugin while the machine's setting is on (node/hooksplugin.go, node/livereply.go).
const DisplayEvent = "MessageDisplay"

// displayWait bounds a MessageDisplay hook. Claude Code shows the lines only once its MessageDisplay hooks are done,
// "async" or not (2.1.319), so the hook hands them to the node and goes: a node that does not take them at once costs
// the terminal no more than this. A node answers before it does anything with them, within a millisecond; a hook that
// gave up after writing them still had them taken.
const displayWait = 150 * time.Millisecond

// isDisplay says whether a hook's input is a MessageDisplay one.
func isDisplay(input json.RawMessage) bool {
	if !bytes.Contains(input, []byte(DisplayEvent)) {
		return false
	}
	var in struct {
		Event string `json:"hook_event_name"`
	}
	return json.Unmarshal(input, &in) == nil && in.Event == DisplayEvent
}

// Display hands a MessageDisplay hook's input to the node, which answers as soon as it has it, and prints nothing: what
// the hook prints would replace the lines on the terminal. No node, or one that does not answer in displayWait: the
// lines are not streamed, nothing else changes.
func Display(ctx context.Context, input json.RawMessage) {
	if !hasNodeSocket() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, displayWait)
	defer cancel()
	_, _ = Dial(ctx, Request{Kind: "hook.display", Input: input})
}

// HookAncestors bounds how far up from a hook's parent AgentOf looks for its claude (a launcher, a shell, a wrapper).
const HookAncestors = 6

// AgentOf finds the claude this hook process runs under (FindAgent), by the session id in its input.
func AgentOf(input json.RawMessage) (pid int, start string) {
	var who struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(input, &who)
	home, _ := os.UserHomeDir()
	return FindAgent(who.SessionID, os.Getppid(), ClaudeDir(home), procinfo.Parent)
}

// FindAgent finds the claude a hook runs under: walking up from the hook's parent, the first process whose
// sessions/<pid>.json names this session. That file is Claude Code's own, so a shell, a launcher or a wrapper in between
// is never taken for it. The process' start comes with it where the platform can tell (start is "" otherwise). Not
// finding it (the file is written a few seconds after claude starts, or this is not a claude) is pid 0.
func FindAgent(sessionID string, from int, dir string, parent func(int) (int, error)) (pid int, start string) {
	if sessionID == "" {
		return 0, ""
	}
	for i, p := 0, from; i < HookAncestors && p > 1; i++ {
		if ReadClaudeSessionID(filepath.Join(dir, "sessions", strconv.Itoa(p)+".json")) == sessionID {
			return p, procinfo.StartMark(p)
		}
		next, err := parent(p)
		if err != nil {
			return 0, ""
		}
		p = next
	}
	return 0, ""
}

// ClaudeDir is the default Claude Code directory for home: $CLAUDE_CONFIG_DIR, else ~/.claude.
func ClaudeDir(home string) string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(home, ".claude")
}

// ValidSessionID says whether id looks like a Claude Code session id (a UUID; the node's validID too): 8 to 64 hex
// digits and hyphens, as `^[0-9a-fA-F-]{8,64}$` says. Every character it allows is one byte, so counting bytes is
// counting characters. A loop, not that regexp: the session list checks each row's id every second, and the match
// was about 8% of a resting node's CPU.
func ValidSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch c := id[i]; {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F', c == '-':
		default:
			return false
		}
	}
	return true
}

// ReadClaudeSessionID reads the session id out of a claude's sessions/<pid>.json ("" when missing or invalid).
func ReadClaudeSessionID(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var f struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(b, &f) != nil || !ValidSessionID(f.SessionID) {
		return ""
	}
	return f.SessionID
}
