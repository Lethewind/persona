// This file is the secgate core of the Inbox default-mode read-only Bash proof
// (W8-2b-1, Refs #33387). The four fail-closed layers moved here from the node root's
// inbox_readonly_bash.go; the node root keeps a thin *Node adapter that supplies the
// strongly typed InboxBashHost port and the pre-judged InboxGateVerdict. secgate never
// imports the internal/node root package or larkgate, so the Lark verdict is precomputed
// by the root and handed in as values.
package secgate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

const (
	InboxReadOnlyMaxBytes = 8192
	inboxReadOnlyMaxCmds  = 16
	// inboxContentScanLimit bounds the subtree walk for content-search commands; it mirrors
	// the node root's read-outside grepScanLimit so a tree larger than this fails closed.
	inboxContentScanLimit = 5000
)

// ErrPathResolutionDenied is the port-level fail-closed signal for a symlink/path
// resolution that hit an off-limits or symlink-loop guard. The node adapter maps its
// internal sentinels to this value; secgate never imports the node path guard.
var ErrPathResolutionDenied = errors.New("path resolution denied by security guard")

var (
	inboxBareCmdRe       = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	inboxHelpSubcmdRe    = lazyre.New(`^[A-Za-z0-9+][A-Za-z0-9_+-]{0,63}$`)
	inboxGitAtRevRe      = lazyre.New(`^@(?:(?:\{(?:[0-9]+|u|upstream|push)\})?(?:[~^][0-9]*)*)$`)
	inboxTruncatedNoteRe = lazyre.New(`\n…（已截断，共 [0-9]+ 字节）$`)
	inboxTimeoutArgRe    = lazyre.New(`^[0-9.]+[smh]?$`)
)

// InboxGateCall is the pre-judged shape of one parsed Lark/command-gate call the
// Layer-2 matcher needs. It deliberately carries no larkgate type. Its fields stay
// unexported: callers build it through NewInboxGateCall and secgate reads it in-package,
// so the library ratchet counts no exported-field record.
type InboxGateCall struct {
	cli  bool
	gate int
	args []string
}

// NewInboxGateCall builds one pre-judged gate call.
func NewInboxGateCall(cli bool, gate int, args []string) InboxGateCall {
	return InboxGateCall{cli: cli, gate: gate, args: args}
}

// InboxGateVerdict is the root-computed Layer-0 gate verdict. Clean covers the verdict's
// structural red flags; AllCallsReadOnlyAllowed covers every parsed call's read/allow/
// bypass/download/body preconditions. Calls are the eligible calls matched in Layer 2.
type InboxGateVerdict struct {
	clean                   bool
	allCallsReadOnlyAllowed bool
	calls                   []InboxGateCall
}

// NewInboxGateVerdict builds the root-computed Layer-0 verdict.
func NewInboxGateVerdict(clean, allCallsReadOnlyAllowed bool, calls []InboxGateCall) InboxGateVerdict {
	return InboxGateVerdict{clean: clean, allCallsReadOnlyAllowed: allCallsReadOnlyAllowed, calls: calls}
}

// InboxBashHost is the strongly typed Node environment the classifier runs against. Every
// field is a plain value or a concrete callback; there is no map[string]any and secgate
// never reaches *Node or larkgate. The root adapter binds these to the authoritative Node
// filesystem/secret/read-outside policy. Fields are unexported and configured through
// NewInboxBashHost options, keeping the library's exported-record ratchet at zero.
type InboxBashHost struct {
	// home is n.home; dir is n.dir (the Persona state directory).
	home string
	dir  string

	// realPath is (*Node).realPath: symlink resolution with off-limits/loop sentinels.
	realPath func(p string) (string, error)
	// resolveExisting is the soft longest-existing-ancestor resolver (root realPath).
	resolveExisting func(p string) string

	// secretPathDenied is (*Node).inboxSecretPathDeniedWithMode.
	secretPathDenied func(rawPath, baseCwd string, recursive bool) bool
	// envManaged classifies a prefix-assignment name (custom rule env or managed shell env).
	envManaged func(name string) bool
	// inspectSortArgs reports sort output-file and compress-program execution flags.
	inspectSortArgs func(args []string) (writesFile, runsProgram bool)

	// readGuarded/searchCovers/grepReadsCredentials are the shared root read-outside policy.
	readGuarded          func(path, own, home string, stateDirs []string) bool
	searchCovers         func(dir, home string, stateDirs []string) bool
	grepReadsCredentials func(dir string) bool
	credentialName       func(name string) bool
	joinUncleaned        func(baseCwd, rel string) string
	expandHomeUncleaned  func(p, home string) string
	literalTildePresent  func(baseCwd string) bool
	originalAndResolved  func(path string) []string
}

// InboxBashHostOption configures an InboxBashHost at construction.
type InboxBashHostOption func(*InboxBashHost)

// NewInboxBashHost builds the host port from the supplied callbacks.
func NewInboxBashHost(opts ...InboxBashHostOption) InboxBashHost {
	h := InboxBashHost{}
	for _, opt := range opts {
		if opt != nil {
			opt(&h)
		}
	}
	return h
}

// WithInboxHome binds the Persona home directory (n.home).
func WithInboxHome(v string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.home = v }
}

// WithInboxDir binds the Node working/state directory (n.dir).
func WithInboxDir(v string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.dir = v }
}

// WithInboxRealPath binds symlink resolution with off-limits/loop sentinels.
func WithInboxRealPath(v func(p string) (string, error)) InboxBashHostOption {
	return func(h *InboxBashHost) { h.realPath = v }
}

// WithInboxResolveExisting binds the soft longest-existing-ancestor resolver.
func WithInboxResolveExisting(v func(p string) string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.resolveExisting = v }
}

// WithInboxSecretPathDenied binds the Node secret-path predicate.
func WithInboxSecretPathDenied(v func(rawPath, baseCwd string, recursive bool) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.secretPathDenied = v }
}

// WithInboxEnvManaged binds the executable-env name classifier.
func WithInboxEnvManaged(v func(name string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.envManaged = v }
}

// WithInboxInspectSortArgs binds the sort/compress argument inspector.
func WithInboxInspectSortArgs(v func(args []string) (writesFile, runsProgram bool)) InboxBashHostOption {
	return func(h *InboxBashHost) { h.inspectSortArgs = v }
}

// WithInboxReadGuarded binds the read-outside path guard.
func WithInboxReadGuarded(v func(path, own, home string, stateDirs []string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.readGuarded = v }
}

// WithInboxSearchCovers binds the search-root coverage predicate.
func WithInboxSearchCovers(v func(dir, home string, stateDirs []string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.searchCovers = v }
}

// WithInboxGrepReadsCredentials binds the bounded credential-content scan.
func WithInboxGrepReadsCredentials(v func(dir string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.grepReadsCredentials = v }
}

// WithInboxCredentialName binds the credential-filename classifier.
func WithInboxCredentialName(v func(name string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.credentialName = v }
}

// WithInboxJoinUncleaned binds the symlink-aware uncleaned join.
func WithInboxJoinUncleaned(v func(baseCwd, rel string) string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.joinUncleaned = v }
}

// WithInboxExpandHomeUncleaned binds the uncleaned home expansion.
func WithInboxExpandHomeUncleaned(v func(p, home string) string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.expandHomeUncleaned = v }
}

// WithInboxLiteralTildePresent binds the literal-tilde detector.
func WithInboxLiteralTildePresent(v func(baseCwd string) bool) InboxBashHostOption {
	return func(h *InboxBashHost) { h.literalTildePresent = v }
}

// WithInboxOriginalAndResolved binds the original-plus-resolved path pair provider.
func WithInboxOriginalAndResolved(v func(path string) []string) InboxBashHostOption {
	return func(h *InboxBashHost) { h.originalAndResolved = v }
}

// inboxBash is the per-decision engine: one host port plus the gate configuration and
// pre-judged verdict for a single command.
type inboxBash struct {
	h       InboxBashHost
	gates   []proto.CommandGate
	verdict InboxGateVerdict
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// pathWithin reports whether p is dir or inside dir using the same lexical separator
// rule as the node root's taskworkspace/local.Within.
func pathWithin(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// CheckInboxLocalCommand runs the Category A/B local read-only command classifier used
// by the Cursor probe seam and the node adapter. It needs no gate verdict.
func CheckInboxLocalCommand(h InboxBashHost, cmd string, args []string, baseCwd string, pipedIn bool) bool {
	b := &inboxBash{h: h}
	return b.inboxReadOnlyLocalCommand(cmd, args, baseCwd, pipedIn)
}

// CheckInboxPathAllowed runs the Layer-3 path guard for one operand.
func CheckInboxPathAllowed(h InboxBashHost, arg, baseCwd string, recursive bool) bool {
	b := &inboxBash{h: h}
	return b.inboxReadOnlyPathAllowed(arg, baseCwd, recursive)
}

// InboxHelpOrVersionAllowed is the exported help/version fast-path rule used by root
// white-box tests and the thin adapter.
func InboxHelpOrVersionAllowed(words []string, gates []proto.CommandGate) bool {
	return inboxHelpOrVersionAllowed(words, gates)
}

// inboxLocalReadOnlyBash proves that a Bash command run by an origin:inbox default-mode session is strictly
// local and read-only through four fail-closed layers:
//   - Layer 0: size, truncation, gate verdict, and read-only gate-call preconditions
//   - Layer 1: strict mvdan.cc/sh/v3/syntax Bash AST allowlist (no expansions, substitutions, subshells, assignments, or file writes)
//   - Layer 2: strict command, subcommand, and flag allowlist (help/version, audited local read-only commands, allowed read-only gate calls)
//   - Layer 3: per-operand and implicit-directory credential and sensitive-path checks (original + symlink-resolved paths)
//
// Any command that cannot be statically proven safe returns false and falls back to the ordinary permission card
// without restoring whole-tool Bash Always grants (#15267).
func CheckInboxBash(h InboxBashHost, command, cwd, launchCwd string, gates []proto.CommandGate, verdict InboxGateVerdict) bool {
	// Layer 0: preconditions.
	if len(command) == 0 || len(command) > InboxReadOnlyMaxBytes || inboxTruncatedNoteRe.MatchString(command) {
		return false
	}
	if !verdict.clean || !verdict.allCallsReadOnlyAllowed {
		return false
	}

	// Layer 1: strict Bash AST structure allowlist.
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) == 0 {
		return false
	}
	astSafe := true
	var calls []*syntax.CallExpr
	pipedCalls := make(map[*syntax.CallExpr]bool)
	syntax.Walk(tree, func(node syntax.Node) bool {
		if !astSafe || node == nil {
			return false
		}
		switch x := node.(type) {
		case *syntax.File, *syntax.Word, *syntax.Lit:
		case *syntax.SglQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.DblQuoted:
			if x.Dollar {
				astSafe = false
				return false
			}
		case *syntax.Stmt:
			if x.Background || x.Coprocess || x.Cmd == nil {
				astSafe = false
				return false
			}
			for _, r := range x.Redirs {
				if !inboxReadOnlyRedirAllowed(r) {
					astSafe = false
					return false
				}
			}
		case *syntax.BinaryCmd:
			if x.Op != syntax.Pipe && x.Op != syntax.PipeAll && x.Op != syntax.AndStmt && x.Op != syntax.OrStmt {
				astSafe = false
				return false
			}
			if (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && x.Y != nil {
				if c, ok := x.Y.Cmd.(*syntax.CallExpr); ok {
					pipedCalls[c] = true
				}
			}
		case *syntax.Assign:
			// Prefix assignments are structurally safe here; the name policy against
			// the matched gate's AllowedEnv is enforced in Layer 2.
			if !readonlycmd.StaticAssignSafe(x) {
				astSafe = false
				return false
			}
		case *syntax.CallExpr:
			// An empty arg list is a bare assignment statement or an empty call, never
			// an executable read-only command. Prefix assignments are narrowed to a
			// matched gate's declared AllowedEnv in Layer 2.
			if len(x.Args) == 0 {
				astSafe = false
				return false
			}
			calls = append(calls, x)
		case *syntax.Redirect:
			// Validated on *syntax.Stmt above.
		default:
			astSafe = false
			return false
		}
		return astSafe
	})
	if !astSafe || len(calls) == 0 || len(calls) > inboxReadOnlyMaxCmds {
		return false
	}

	// Layer 2 & 3: per-command allowlist, argument audit, and per-operand path guard.
	baseCwd := firstNonEmpty(cwd, launchCwd)
	b := &inboxBash{h: h, gates: gates, verdict: verdict}
	for _, call := range calls {
		words, ok := literalOnlyWords(call.Args)
		if !ok || len(words) == 0 {
			return false
		}
		words, lookupOnly, ok := inboxUnwrapCommandWrappers(words)
		if !ok {
			return false
		}
		if lookupOnly {
			// `command -v/-V` is a lookup, never a gate call, so no prefix assignment.
			if len(call.Assigns) != 0 {
				return false
			}
			continue
		}
		if !b.inboxReadOnlySimpleCommand(words, baseCwd, pipedCalls[call], call.Assigns) {
			return false
		}
	}
	return true
}

// inboxUnwrapCommandWrappers strips bounded read-only timeout/command wrappers or handles
// read-only POSIX lookup forms (`command -v`/`-V <name>...`).
func inboxUnwrapCommandWrappers(words []string) (inner []string, lookupOnly bool, ok bool) {
	usedTimeout, usedCommand := false, false
	for len(words) > 0 {
		switch words[0] {
		case "timeout":
			if usedTimeout || len(words) < 3 || !inboxTimeoutArgRe.MatchString(words[1]) {
				return nil, false, false
			}
			usedTimeout = true
			words = words[2:]
		case "command":
			if usedCommand || len(words) < 2 {
				return nil, false, false
			}
			usedCommand = true
			rest := words[1:]
			if rest[0] == "-v" || rest[0] == "-V" {
				rest = rest[1:]
				if len(rest) > 0 && rest[0] == "--" {
					rest = rest[1:]
				}
				if len(rest) == 0 || len(rest) > 16 {
					return nil, false, false
				}
				for _, op := range rest {
					if !inboxBareCmdRe.MatchString(op) {
						return nil, false, false
					}
				}
				return nil, true, true
			}
			if rest[0] == "-p" {
				rest = rest[1:]
			}
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
				return nil, false, false
			}
			words = rest
		default:
			return words, false, true
		}
	}
	return nil, false, false
}

// inboxReadOnlyRedirAllowed accepts only inert stderr/stdout duplication (2>&1, 1>&2) and discarding output to
// /dev/null (>/dev/null, >>/dev/null, >|/dev/null, 1>/dev/null, 1>>/dev/null, 1>|/dev/null, 2>/dev/null,
// 2>>/dev/null, 2>|/dev/null, &>/dev/null, &>>/dev/null). All writes/appends/clobbers to any other path, heredocs,
// input redirects, and inherited file descriptors (N != 1, 2) are rejected.
func inboxReadOnlyRedirAllowed(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil || r.Word == nil {
		return false
	}
	target, ok := literalOnlyWord(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.DplOut:
		if r.N == nil {
			return target == "2"
		}
		return (r.N.Value == "2" && target == "1") || (r.N.Value == "1" && target == "2")
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut:
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		return target == "/dev/null"
	case syntax.RdrAll, syntax.AppAll:
		return r.N == nil && target == "/dev/null"
	default:
		return false
	}
}

// literalOnlyWords and literalOnlyWord are the node-root aliases of the shared
// readonlycmd strict literal extraction; the policy lives with its unit tests there.
func literalOnlyWords(args []*syntax.Word) ([]string, bool) {
	return readonlycmd.LiteralWords(args)
}

func literalOnlyWord(word *syntax.Word) (string, bool) {
	return readonlycmd.LiteralWord(word)
}

func hasUnescapedShellGlobOrBrace(s string) bool {
	return readonlycmd.HasUnescapedGlobOrBrace(s)
}

// inboxReadOnlySimpleCommand checks one simple command against Categories C (already-allowed read-only gate calls),
// A (bare --help / --version), and B (audited local read-only commands). assigns are the call's shell prefix
// assignments; they are accepted only for a matched command gate whose AllowedEnv declares every name.
func (b *inboxBash) inboxReadOnlySimpleCommand(words []string, baseCwd string, pipedIn bool, assigns []*syntax.Assign) bool {
	if len(words) == 0 {
		return false
	}
	cmd := words[0]
	if cmd == "" || strings.Contains(cmd, "/") || strings.Contains(cmd, `\`) || strings.HasPrefix(cmd, "=") {
		return false
	}

	gateIdx := -1
	if len(assigns) != 0 {
		// Prefix assignments stay forbidden for every non-gate command (including lark-cli,
		// help/version and local utilities) and for gates that do not explicitly allow each name.
		if cmd == "lark-cli" {
			return false
		}
		gateIdx = larkgateport.GateIndex(b.gates, cmd)
		if gateIdx < 0 || !b.inboxGateAssignsAllowed(assigns, b.gates[gateIdx], baseCwd) {
			return false
		}
	}

	// Category C: already-parsed, rule-allowed read-only lark-cli or command-gate call.
	if cmd == "lark-cli" {
		return inboxReadOnlyLarkCLICall(words[1:], b.verdict) || inboxHelpOrVersionAllowed(words, b.gates)
	}
	if gateIdx = larkgateport.GateIndex(b.gates, cmd); gateIdx >= 0 {
		return inboxReadOnlyGateCall(gateIdx, words, b.verdict)
	}

	// Category A: bare command name + 0..3 safe subcommands + single terminal help/version flag.
	if inboxHelpOrVersionAllowed(words, b.gates) {
		return true
	}

	// Category B: audited local read-only inspection and filtering commands.
	return b.inboxReadOnlyLocalCommand(cmd, words[1:], baseCwd, pipedIn)
}

func inboxReadOnlyLarkCLICall(args []string, verdict InboxGateVerdict) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		key, _, _ := strings.Cut(a, "=")
		switch {
		case key == "-o", key == "--output", strings.HasPrefix(a, "-o"),
			key == "--profile":
			return false
		}
	}
	for _, c := range verdict.calls {
		if c.cli && slices.Equal(c.args, args) {
			return true
		}
	}
	return false
}

func inboxReadOnlyGateCall(gateIdx int, words []string, verdict InboxGateVerdict) bool {
	if len(words) < 3 || !larkgateport.StaticReadRequest(words[1:]) {
		return false
	}
	return slices.ContainsFunc(verdict.calls, func(c InboxGateCall) bool {
		return !c.cli && c.gate == gateIdx
	})
}

// inboxGateAssignsAllowed adapts the pure readonlycmd assignment policy to the host's
// authoritative executable-env classifier and filesystem secret guard.
func (b *inboxBash) inboxGateAssignsAllowed(assigns []*syntax.Assign, gate proto.CommandGate, baseCwd string) bool {
	return readonlycmd.GateAssignsAllowed(assigns, gate, baseCwd, readonlycmd.NewEnvGuard(
		b.h.envManaged,
		func(raw, cwd string) bool {
			// Path-like env values must pass the full Layer-3 operand guard, not just the
			// narrow secret classifier, so credential-name files such as ".env" are denied.
			return !b.inboxReadOnlyPathAllowed(raw, cwd, false)
		},
	))
}

var inboxHelpMultiSubcmdCommands = map[string]bool{
	"git":      true,
	"go":       true,
	"lark-cli": true,
	"personad": true,
}

// inboxHelpAllowedCommands is the strict allowlist of bare commands permitted on the
// --help / -h / --version / -V fast path (Category B audited local read-only commands plus
// lark-cli and personad). Any command outside this allowlist (including shells, interpreters,
// exec wrappers such as xcrun/arch/caffeinate/sandbox-exec, alternative runtimes such as pypy3,
// network CLIs, destructive tools, and unknown binaries) fails closed.
var inboxHelpAllowedCommands = map[string]bool{
	// Multi-subcommand CLIs (0..3 safe subcommands allowed).
	"git": true, "go": true, "lark-cli": true, "personad": true,
	// Category B single-layer audited read-only utilities (exact 2-word form only).
	"pwd": true, "uname": true, "whoami": true, "uptime": true, "nproc": true,
	"hostname": true, "free": true, "id": true, "which": true, "type": true,
	"basename": true, "dirname": true, "date": true, "echo": true, "true": true, "false": true,
	"cat": true, "head": true, "tail": true, "wc": true, "nl": true,
	"cut": true, "tr": true, "column": true, "fold": true, "fmt": true, "expand": true, "unexpand": true,
	"rev": true, "tac": true, "strings": true, "file": true, "stat": true,
	"realpath": true, "readlink": true, "sha1sum": true, "sha256sum": true, "sha512sum": true, "shasum": true, "md5sum": true,
	"diff": true, "cmp": true, "comm": true, "paste": true,
	"ls": true, "tree": true, "du": true, "df": true,
	"sort": true, "uniq": true, "sed": true, "jq": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true,
	"fd": true, "fdfind": true, "find": true,
}

func inboxHelpOrVersionAllowed(words []string, gates []proto.CommandGate) bool {
	if len(words) < 2 || len(words) > 5 {
		return false
	}
	cmd := words[0]
	if !inboxBareCmdRe.MatchString(cmd) || !inboxHelpAllowedCommands[cmd] {
		return false
	}
	if cmd != "lark-cli" && larkgateport.GateIndex(gates, cmd) >= 0 {
		return false
	}
	last := words[len(words)-1]
	switch last {
	case "--help", "-h", "--version", "-V":
	default:
		return false
	}
	if !inboxHelpMultiSubcmdCommands[cmd] {
		return len(words) == 2
	}
	for _, sub := range words[1 : len(words)-1] {
		if !inboxHelpSubcmdRe.MatchString(sub) || strings.Contains(sub, "..") {
			return false
		}
	}
	return true
}

func (b *inboxBash) inboxReadOnlyLocalCommand(cmd string, args []string, baseCwd string, pipedIn bool) bool {
	switch cmd {
	case "pwd":
		return inboxCheckOnlyBoolFlags(args, map[string]bool{"-L": true, "-P": true})
	case "uname":
		return inboxCheckSimpleFlags(args, "asnrvmpio", map[string]bool{
			"--all": false, "--kernel-name": false, "--nodename": false,
			"--kernel-release": false, "--kernel-version": false, "--machine": false,
			"--processor": false, "--hardware-platform": false, "--operating-system": false,
		}, 0, 0, nil)
	case "whoami", "uptime", "nproc":
		return inboxCheckSimpleFlags(args, "ps", map[string]bool{
			"--all": false, "--ignore": true, "--pretty": false, "--since": false,
		}, 0, 0, nil)
	case "hostname":
		return inboxCheckSimpleFlags(args, "sfiIda", map[string]bool{
			"--short": false, "--fqdn": false, "--ip-address": false,
			"--all-ip-addresses": false, "--domain": false, "--alias": false,
		}, 0, 0, nil)
	case "free":
		return inboxCheckSimpleFlags(args, "bkmghtwl", map[string]bool{
			"--bytes": false, "--kibi": false, "--mebi": false, "--gibi": false,
			"--tebi": false, "--kilo": false, "--mega": false, "--giga": false,
			"--human": false, "--si": false, "--total": false, "--wide": false, "--lohi": false,
		}, 0, 0, nil)
	case "id":
		return inboxCheckSimpleFlags(args, "ugGnra", map[string]bool{
			"--user": false, "--group": false, "--groups": false, "--name": false, "--real": false,
		}, 0, 1, func(op string) bool {
			return inboxBareCmdRe.MatchString(op)
		})
	case "which", "type":
		return inboxCheckSimpleFlags(args, "aptPfs", nil, 1, 16, func(op string) bool {
			return inboxBareCmdRe.MatchString(op)
		})
	case "basename", "dirname":
		return b.inboxCheckPathNameUtil(cmd, args, baseCwd)
	case "date":
		return CheckDate(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "echo":
		// Layer 1 already guarantees every argument is a static literal (no expansions, substitutions, globs, or file writes).
		return true
	case "true", "false":
		return len(args) == 0
	case "cat":
		return CheckFileReader(args, baseCwd, "nbseEtTvAu", "", map[string]bool{
			"--number": false, "--number-nonblank": false, "--squeeze-blank": false,
			"--show-ends": false, "--show-tabs": false, "--show-all": false, "--show-nonprinting": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "head":
		return CheckHead(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "tail":
		return CheckTail(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "wc":
		return CheckFileReader(args, baseCwd, "lwcmL", "", map[string]bool{
			"--lines": false, "--words": false, "--bytes": false, "--chars": false,
			"--max-line-length": false, "--total": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "nl":
		return CheckFileReader(args, baseCwd, "p", "bdfhilnsvw", map[string]bool{
			"--body-numbering": true, "--section-delimiter": true, "--footer-numbering": true,
			"--header-numbering": true, "--line-increment": true, "--join-blank-lines": true,
			"--number-format": true, "--no-renumber": false, "--number-separator": true,
			"--starting-line-number": true, "--number-width": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "cut":
		return CheckFileReader(args, baseCwd, "nsz", "bcdf", map[string]bool{
			"--bytes": true, "--characters": true, "--delimiter": true, "--fields": true,
			"--complement": false, "--only-delimited": false, "--output-delimiter": true, "--zero-terminated": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "tr":
		return inboxCheckSimpleFlags(args, "cCdst", map[string]bool{
			"--complement": false, "--delete": false, "--squeeze-repeats": false, "--truncate-set1": false,
		}, 1, 2, nil)
	case "column":
		return CheckFileReader(args, baseCwd, "txneLJd", "socNORTWH", map[string]bool{
			"--table": false, "--separator": true, "--output-separator": true, "--output-width": true,
			"--fillrows": false, "--json": false, "--table-columns": true, "--table-noheadings": false,
			"--table-right": true, "--table-truncate": true, "--table-hide": true, "--table-wrap": true,
			"--table-empty-lines": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "fold":
		return CheckFileReader(args, baseCwd, "bs", "w", map[string]bool{
			"--bytes": false, "--spaces": false, "--width": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "fmt":
		return CheckFmt(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "expand":
		return CheckFileReader(args, baseCwd, "i", "t", map[string]bool{
			"--initial": false, "--tabs": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "unexpand":
		return CheckFileReader(args, baseCwd, "a", "t", map[string]bool{
			"--all": false, "--first-only": false, "--tabs": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "rev":
		return CheckFileReader(args, baseCwd, "", "", nil, false, false, b.inboxReadOnlyPathAllowed)
	case "tac":
		return CheckFileReader(args, baseCwd, "br", "s", map[string]bool{
			"--before": false, "--regex": false, "--separator": true,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "strings":
		return CheckStrings(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "file":
		return CheckFileReader(args, baseCwd, "biILhszkN0", "", map[string]bool{
			"--brief": false, "--mime": false, "--mime-type": false, "--mime-encoding": false,
			"--dereference": false, "--no-dereference": false, "--keep-going": false,
			"--no-pad": false, "--print0": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "stat":
		// Reject -f fail-closed: GNU stat -f (--file-system) is boolean while BSD/macOS stat -f takes a format argument.
		return CheckFileReader(args, baseCwd, "Ltxsrl", "c", map[string]bool{
			"--dereference": false, "--format": true, "--printf": true, "--terse": false, "--file-system": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "realpath", "readlink":
		return CheckRealpathReadlink(cmd, args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "sha1sum", "sha224sum", "sha256sum", "sha384sum", "sha512sum", "b2sum", "shasum", "md5sum", "md5":
		return CheckChecksum(cmd, args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "diff":
		return CheckDiff(args, baseCwd, b.inboxReadOnlyPathAllowed, b.inboxReadOnlyContentSearchPathAllowed)
	case "cmp":
		return CheckFileReader(args, baseCwd, "blsv", "in", map[string]bool{
			"--print-bytes": false, "--ignore-initial": true, "--verbose": false,
			"--bytes": true, "--quiet": false, "--silent": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "comm":
		return CheckFileReader(args, baseCwd, "123z", "", map[string]bool{
			"--check-order": false, "--nocheck-order": false, "--output-delimiter": true,
			"--total": false, "--zero-terminated": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "paste":
		return CheckFileReader(args, baseCwd, "sz", "d", map[string]bool{
			"--delimiters": true, "--serial": false, "--zero-terminated": false,
		}, false, false, b.inboxReadOnlyPathAllowed)
	case "ls":
		return CheckLS(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "tree":
		return CheckTree(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "du":
		return CheckDU(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "df":
		return CheckDF(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "sort":
		writesFile, runsProgram := b.h.inspectSortArgs(args)
		return !writesFile && !runsProgram && CheckSort(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "uniq":
		return larkgateport.SafeUniqArgs(args) && CheckUniq(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "sed":
		return CheckSed(args, baseCwd, inboxSedScriptReadsOnly, b.inboxReadOnlyPathAllowed)
	case "jq":
		return CheckJQ(args, baseCwd, pipedIn, inboxJqFilterUsesEnvOrImport, b.inboxReadOnlyPathAllowed)
	case "grep", "egrep", "fgrep":
		return CheckGrep(args, baseCwd, b.inboxReadOnlyPathAllowed, b.inboxReadOnlyContentSearchPathAllowed)
	case "rg":
		return CheckRG(args, baseCwd, pipedIn, b.inboxReadOnlyPathAllowed, b.inboxReadOnlyContentSearchPathAllowed)
	case "fd", "fdfind":
		return CheckFD(args, baseCwd, b.inboxReadOnlyPathAllowed, b.inboxResolveFDBaseDir)
	case "find":
		return CheckFind(args, baseCwd, b.inboxReadOnlyPathAllowed)
	case "git":
		return b.inboxCheckGit(args, baseCwd)
	case "go":
		return CheckGo(args, baseCwd, b.inboxReadOnlyPathAllowed)
	default:
		return false
	}
}

func inboxCheckOnlyBoolFlags(args []string, allowed map[string]bool) bool {
	for _, a := range args {
		if !allowed[a] {
			return false
		}
	}
	return true
}

func inboxCheckSimpleFlags(args []string, shortBool string, longFlags map[string]bool, minPos, maxPos int, checkPos func(string) bool) bool {
	var pos []string
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			key, _, inline := strings.Cut(arg, "=")
			takesVal, ok := longFlags[key]
			if !ok {
				return false
			}
			if takesVal {
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			} else if inline {
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for j := 1; j < len(arg); j++ {
				if !strings.ContainsRune(shortBool, rune(arg[j])) {
					return false
				}
			}
			continue
		}
		pos = append(pos, arg)
	}
	if len(pos) < minPos || (maxPos >= 0 && len(pos) > maxPos) {
		return false
	}
	if checkPos != nil {
		for _, p := range pos {
			if !checkPos(p) {
				return false
			}
		}
	}
	return true
}

func (b *inboxBash) inboxCheckPathNameUtil(cmd string, args []string, baseCwd string) bool {
	var pos []string
	afterEnd := false
	seenOperand := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			if seenOperand {
				return false
			}
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "--") {
			if seenOperand {
				return false
			}
			key, _, inline := strings.Cut(arg, "=")
			switch key {
			case "--zero":
				if inline {
					return false
				}
			case "--multiple":
				if cmd != "basename" || inline {
					return false
				}
			case "--suffix":
				if cmd != "basename" {
					return false
				}
				if !inline {
					if i+1 >= len(args) {
						return false
					}
					i++
				}
			default:
				return false
			}
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if seenOperand {
				return false
			}
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'z':
				case 'a':
					if cmd != "basename" {
						return false
					}
				case 's':
					if cmd != "basename" {
						return false
					}
					if j+1 == len(arg) {
						if i+1 >= len(args) {
							return false
						}
						i++
					}
					j = len(arg)
				default:
					return false
				}
			}
			continue
		}
		seenOperand = true
		pos = append(pos, arg)
	}
	if len(pos) == 0 {
		return false
	}
	for _, p := range pos {
		if !b.inboxReadOnlyPathAllowed(p, baseCwd, false) {
			return false
		}
	}
	return true
}

// inboxSedScriptReadsOnly verifies a sed script uses only read-only, non-executing,
// non-file-reading commands (delegating to the allowlist scanner in larkgateport.SedScriptReadsOnly).
func inboxSedScriptReadsOnly(code string) bool {
	return larkgateport.SedScriptReadsOnly(code)
}

// inboxJqFilterUsesEnvOrImport reports whether a jq filter may invoke the env builtin, read $ENV,
// or load modules via import/include (including inside \(...) string interpolations or {$ENV} shorthand).
// It distinguishes string literals ("env"), field access (.env), literal object keys/shorthand ({env: expr},
// {name, env} which reads .env), and lowercase user variables ($env), while failing closed on unclosed strings,
// unbalanced delimiters, NUL bytes, backslash-newline comment continuations (jq 1.8+), or bare CR.
func inboxJqFilterUsesEnvOrImport(filter string) bool {
	if strings.IndexByte(filter, 0) >= 0 {
		return true
	}
	type jqFrame struct {
		kind      byte
		expectKey bool
	}
	var stack []jqFrame
	inString := false
	isIdentStart := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isIdentCont := func(b byte) bool { return isIdentStart(b) || (b >= '0' && b <= '9') }
	clearObjKey := func() {
		if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
			stack[len(stack)-1].expectKey = false
		}
	}
	// skipComment advances past a '#' comment to (not including) '\n', failing closed on bare CR
	// or a trailing backslash before newline (jq 1.8.0+ Tcl-style multiline comment continuation).
	skipComment := func(pos int) (int, bool) {
		for pos < len(filter) && filter[pos] != '\n' {
			if filter[pos] == '\r' {
				if pos+1 >= len(filter) || filter[pos+1] != '\n' {
					return pos, true
				}
				if pos > 0 && filter[pos-1] == '\\' {
					return pos, true
				}
				pos++
				break
			}
			pos++
		}
		if pos < len(filter) && filter[pos] == '\n' && pos > 0 && filter[pos-1] == '\\' {
			return pos, true
		}
		return pos, false
	}
	nextNonTriviaEndsObjKey := func(pos int) (bool, bool) {
		for pos < len(filter) {
			switch filter[pos] {
			case ' ', '\t', '\n':
				pos++
			case '\r':
				if pos+1 >= len(filter) || filter[pos+1] != '\n' {
					return false, true
				}
				pos++
			case '#':
				var bad bool
				pos, bad = skipComment(pos)
				if bad {
					return false, true
				}
			case ':':
				return pos+1 >= len(filter) || filter[pos+1] != ':', false
			case ',', '}':
				return true, false
			default:
				return false, false
			}
		}
		return false, false
	}

	for i := 0; i < len(filter); {
		if inString {
			c := filter[i]
			switch c {
			case '\\':
				if i+1 >= len(filter) || filter[i+1] == '\n' || filter[i+1] == '\r' {
					return true
				}
				if filter[i+1] == '(' {
					stack = append(stack, jqFrame{kind: 's'})
					inString = false
					i += 2
					continue
				}
				i += 2
			case '"':
				inString = false
				i++
			case '\n', '\r':
				return true
			default:
				i++
			}
			continue
		}

		c := filter[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n':
			i++
		case c == '\r':
			if i+1 >= len(filter) || filter[i+1] != '\n' {
				return true
			}
			i++
		case c == '#':
			var bad bool
			i, bad = skipComment(i)
			if bad {
				return true
			}
		case c == '"':
			clearObjKey()
			inString = true
			i++
		case c == '{':
			clearObjKey()
			stack = append(stack, jqFrame{kind: '{', expectKey: true})
			i++
		case c == '}':
			if len(stack) == 0 || stack[len(stack)-1].kind != '{' {
				return true
			}
			stack = stack[:len(stack)-1]
			i++
		case c == '[':
			clearObjKey()
			stack = append(stack, jqFrame{kind: '['})
			i++
		case c == ']':
			if len(stack) == 0 || stack[len(stack)-1].kind != '[' {
				return true
			}
			stack = stack[:len(stack)-1]
			i++
		case c == '(':
			clearObjKey()
			stack = append(stack, jqFrame{kind: '('})
			i++
		case c == ')':
			if len(stack) == 0 {
				return true
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top.kind == 's' {
				inString = true
			} else if top.kind != '(' {
				return true
			}
			i++
		case c == ',':
			if len(stack) > 0 && stack[len(stack)-1].kind == '{' {
				stack[len(stack)-1].expectKey = true
			}
			i++
		case c == ':':
			clearObjKey()
			i++
		case c == '$':
			clearObjKey()
			start := i + 1
			j := start
			for j < len(filter) && isIdentCont(filter[j]) {
				j++
			}
			if filter[start:j] == "ENV" {
				return true
			}
			i = j
		case c >= '0' && c <= '9':
			clearObjKey()
			for i < len(filter) && filter[i] >= '0' && filter[i] <= '9' {
				i++
			}
			if i < len(filter) && filter[i] == '.' && i+1 < len(filter) && filter[i+1] >= '0' && filter[i+1] <= '9' {
				i++
				for i < len(filter) && filter[i] >= '0' && filter[i] <= '9' {
					i++
				}
			}
			if i < len(filter) && (filter[i] == 'e' || filter[i] == 'E') {
				exp := i + 1
				if exp < len(filter) && (filter[exp] == '+' || filter[exp] == '-') {
					exp++
				}
				if exp < len(filter) && filter[exp] >= '0' && filter[exp] <= '9' {
					i = exp
					for i < len(filter) && filter[i] >= '0' && filter[i] <= '9' {
						i++
					}
				}
			}
		case isIdentStart(c):
			atObjKey := len(stack) > 0 && stack[len(stack)-1].kind == '{' && stack[len(stack)-1].expectKey
			clearObjKey()
			start := i
			for i < len(filter) && isIdentCont(filter[i]) {
				i++
			}
			ident := filter[start:i]
			if ident == "env" || ident == "import" || ident == "include" {
				prevWasFieldDot := start > 0 && filter[start-1] == '.' && (start < 2 || filter[start-2] != '.')
				if prevWasFieldDot {
					continue
				}
				if atObjKey {
					endsKey, bad := nextNonTriviaEndsObjKey(i)
					if bad || !endsKey {
						return true
					}
					continue
				}
				return true
			}
		default:
			clearObjKey()
			i++
		}
	}
	return inString || len(stack) != 0
}

func (b *inboxBash) inboxResolveFDBaseDir(val, baseCwd string) (string, bool) {
	if strings.HasPrefix(val, "~") && b.h.literalTildePresent(baseCwd) {
		return "", false
	}
	if !b.inboxReadOnlyPathAllowed(val, baseCwd, true) {
		return "", false
	}
	joined := b.inboxJoinBase(baseCwd, val, b.h.home)
	if !filepath.IsAbs(joined) {
		return "", false
	}
	resolved, err := b.h.realPath(joined)
	if err != nil || resolved == "" || !filepath.IsAbs(resolved) {
		return "", false
	}
	if st, serr := os.Stat(resolved); serr != nil || !st.IsDir() {
		return "", false
	}
	return resolved, true
}

func (b *inboxBash) inboxCheckGit(args []string, baseCwd string) bool {
	gitCwd := baseCwd
	i := 0
	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch {
		case arg == "-C":
			if i+1 >= len(args) {
				return false
			}
			i++
			dir := args[i]
			if strings.HasPrefix(dir, "~") && b.h.literalTildePresent(gitCwd) {
				return false
			}
			if b.inboxHasCredentialSegment(dir) || !b.inboxReadOnlyPathAllowed(dir, gitCwd, true) {
				return false
			}
			gitCwd = b.inboxJoinBase(gitCwd, dir, b.h.home)
		case strings.HasPrefix(arg, "-C") && len(arg) > 2:
			dir := arg[2:]
			if strings.HasPrefix(dir, "~") {
				return false
			}
			if b.inboxHasCredentialSegment(dir) || !b.inboxReadOnlyPathAllowed(dir, gitCwd, true) {
				return false
			}
			gitCwd = b.inboxJoinBase(gitCwd, dir, b.h.home)
		case arg == "-v":
			if i != len(args)-1 {
				return false
			}
			return b.inboxReadOnlyPathAllowed(gitCwd, baseCwd, true)
		case IsReadOnlyGitGlobalFlag(arg):
		default:
			// Explicitly rejects -c, --config-env, --exec-path, --upload-pack, --git-dir, --work-tree, etc.
			return false
		}
		i++
	}
	if i >= len(args) {
		return false
	}
	// Verify the effective git directory itself is not a credential directory or sensitive ancestor.
	if !b.inboxReadOnlyPathAllowed(gitCwd, baseCwd, true) {
		return false
	}
	sub := args[i]
	subArgs := args[i+1:]
	switch sub {
	case "version":
		return CheckGitVersion(subArgs)
	case "status":
		return b.inboxCheckGitStatus(subArgs, gitCwd)
	case "log", "shortlog":
		return b.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "show":
		return b.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "diff", "diff-tree", "diff-index", "diff-files", "range-diff":
		return b.inboxCheckGitLogShowDiff(sub, subArgs, gitCwd)
	case "branch":
		return inboxCheckGitBranch(subArgs)
	case "tag":
		return inboxCheckGitTag(subArgs)
	case "symbolic-ref":
		return inboxCheckGitSymbolicRef(subArgs)
	case "stash":
		return b.inboxCheckGitStash(subArgs, gitCwd)
	case "worktree":
		return inboxCheckGitWorktree(subArgs)
	case "reflog":
		return b.inboxCheckGitReflog(subArgs, gitCwd)
	case "grep":
		return CheckGitGrep(
			subArgs,
			gitCwd,
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, true) },
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, true) },
			b.inboxReadOnlyContentSearchPathAllowed,
		)
	case "blame", "annotate":
		return CheckGitBlame(
			subArgs,
			func(val string) bool {
				return !b.inboxHasCredentialSegment(val) && b.inboxReadOnlyPathAllowed(val, gitCwd, false)
			},
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, false) },
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, false) },
		)
	case "cat-file":
		return CheckGitCatFile(
			subArgs,
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, false) },
		)
	case "ls-tree":
		return CheckGitLsTree(
			subArgs,
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, true) },
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, true) },
		)
	case "ls-files":
		return CheckGitLsFiles(
			subArgs,
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, true) },
		)
	case "count-objects":
		return CheckGitCountObjects(subArgs)
	case "submodule":
		return CheckGitSubmodule(
			subArgs,
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, true) },
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, true) },
		)
	case "rev-parse", "rev-list", "describe", "merge-base", "name-rev", "for-each-ref", "show-ref", "cherry":
		return CheckGitReadOnlyPlumbing(
			sub,
			subArgs,
			func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, false) },
			func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, false) },
		)
	default:
		return false
	}
}

func (b *inboxBash) inboxJoinBase(baseCwd, dir, home string) string {
	if dir != strings.TrimSpace(dir) {
		return ""
	}
	expanded := b.h.expandHomeUncleaned(dir, home)
	if filepath.IsAbs(expanded) || baseCwd == "" {
		return expanded
	}
	return b.h.joinUncleaned(baseCwd, expanded)
}

func (b *inboxBash) inboxHasCredentialSegment(p string) bool {
	if p == "" {
		return false
	}
	check := func(s string) bool {
		for _, seg := range strings.Split(strings.ReplaceAll(s, "\\", "/"), "/") {
			if seg != "" && b.h.credentialName(seg) {
				return true
			}
		}
		return false
	}
	return check(p) || check(filepath.Clean(p))
}

func inboxHasPathTraversalSegment(p string) bool {
	slash := filepath.ToSlash(strings.ReplaceAll(p, "\\", "/"))
	return slash == ".." || strings.HasPrefix(slash, "../") || strings.HasSuffix(slash, "/..") || strings.Contains(slash, "/../")
}

func inboxStripGitRevSuffix(tok string) string {
	if len(tok) <= 1 {
		return tok
	}
	cut := -1
	if idx := strings.IndexAny(tok[1:], "~^"); idx >= 0 {
		cut = idx + 1
	}
	if idx := strings.Index(tok[1:], "@{"); idx >= 0 {
		if cut < 0 || idx+1 < cut {
			cut = idx + 1
		}
	}
	if cut > 0 {
		return tok[:cut]
	}
	return tok
}

// inboxGitPathspecAllowed validates a pure git pathspec (after "--", in git status/ls-files, or the extracted
// path portion of rev:path / -L range:file). Magic pathspecs, wildcards, traversals, and any credential or
// sensitive path fail closed.
func (b *inboxBash) inboxGitPathspecAllowed(arg, gitCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || inboxTruncatedNoteRe.MatchString(arg) {
		return false
	}
	if strings.HasPrefix(arg, ":") {
		return false
	}
	if strings.ContainsAny(arg, "*?[]\\") || inboxHasPathTraversalSegment(arg) {
		return false
	}
	if b.inboxHasCredentialSegment(arg) {
		return false
	}
	return b.inboxReadOnlyPathAllowed(arg, gitCwd, recursive)
}

func (b *inboxBash) inboxGitSingleTokenAllowed(tok, gitCwd string, recursive bool) bool {
	if tok == "" || tok != strings.TrimSpace(tok) || strings.ContainsRune(tok, 0) || inboxTruncatedNoteRe.MatchString(tok) {
		return false
	}
	if strings.HasPrefix(tok, ":") || strings.ContainsAny(tok, "*?[]\\") || inboxHasPathTraversalSegment(tok) {
		return false
	}
	checkTok := tok
	if strings.HasPrefix(checkTok, "^") {
		if len(checkTok) == 1 {
			return false
		}
		rest := checkTok[1:]
		if strings.HasPrefix(rest, "^") || strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "/") ||
			strings.HasPrefix(rest, "~") || strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, ".") {
			return false
		}
		checkTok = rest
	}
	if inboxGitAtRevRe.MatchString(checkTok) {
		return true
	}
	if larkgateport.MentionsConfigPath(checkTok) || b.inboxHasCredentialSegment(checkTok) {
		return false
	}
	if !b.inboxReadOnlyPathAllowed(checkTok, gitCwd, recursive) {
		return false
	}
	if baseTok := inboxStripGitRevSuffix(checkTok); baseTok != "" && baseTok != checkTok {
		if larkgateport.MentionsConfigPath(baseTok) || b.inboxHasCredentialSegment(baseTok) {
			return false
		}
		if !b.inboxReadOnlyPathAllowed(baseTok, gitCwd, recursive) {
			return false
		}
	}
	return true
}

// inboxGitOperandAllowed validates any positional git operand before "--" (revision, revision range,
// rev:path, :stage:path, or DWIM pathspec). Every operand and every extracted path component is routed
// through Layer 3 so credential-named files (including dotless names like id_rsa), rev:path forms, and
// magic pathspecs cannot bypass the credential guard.
func (b *inboxBash) inboxGitOperandAllowed(arg, gitCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || inboxTruncatedNoteRe.MatchString(arg) {
		return false
	}
	if strings.ContainsAny(arg, "*?[]\\") {
		return false
	}
	if strings.Contains(arg, ":") {
		if strings.Contains(arg, "..") {
			return false
		}
		if strings.HasPrefix(arg, ":(") || strings.HasPrefix(arg, ":!") ||
			strings.HasPrefix(arg, ":^") || strings.HasPrefix(arg, ":/") {
			return false
		}
		if larkgateport.MentionsConfigPath(arg) || b.inboxHasCredentialSegment(arg) {
			return false
		}
		if strings.HasPrefix(arg, ":") {
			if !b.inboxReadOnlyPathAllowed(arg, gitCwd, recursive) {
				return false
			}
			// Only allow explicit stage-index syntax :0:<path>..:3:<path>; reject shorthand :<path> and magic forms.
			if len(arg) < 4 || arg[1] < '0' || arg[1] > '3' || arg[2] != ':' {
				return false
			}
			pathPart := arg[3:]
			if pathPart == "" || strings.Contains(pathPart, ":") || strings.HasPrefix(pathPart, "/") || strings.HasPrefix(pathPart, "~") {
				return false
			}
			return b.inboxGitPathspecAllowed(pathPart, gitCwd, recursive)
		}
		revPart, pathPart, _ := strings.Cut(arg, ":")
		if revPart == "" || pathPart == "" || strings.Contains(pathPart, ":") {
			return false
		}
		if strings.HasPrefix(pathPart, "/") || strings.HasPrefix(pathPart, "~") {
			return false
		}
		if !inboxGitAtRevRe.MatchString(revPart) && !b.inboxReadOnlyPathAllowed(arg, gitCwd, recursive) {
			return false
		}
		if !b.inboxGitSingleTokenAllowed(revPart, gitCwd, false) {
			return false
		}
		return b.inboxGitPathspecAllowed(pathPart, gitCwd, recursive)
	}
	if strings.Contains(arg, "..") {
		if inboxHasPathTraversalSegment(arg) {
			return false
		}
		sep := ".."
		if strings.Contains(arg, "...") {
			sep = "..."
		}
		left, right, _ := strings.Cut(arg, sep)
		if (left == "" && right == "") || strings.Contains(left, "..") || strings.Contains(right, "..") {
			return false
		}
		for _, side := range []string{left, right} {
			if side == "" {
				continue
			}
			if strings.HasPrefix(side, ".") || strings.HasPrefix(side, "/") || strings.HasPrefix(side, "~") {
				return false
			}
			if !b.inboxGitSingleTokenAllowed(side, gitCwd, recursive) {
				return false
			}
		}
		return true
	}
	return b.inboxGitSingleTokenAllowed(arg, gitCwd, recursive)
}

func (b *inboxBash) inboxCheckGitStatus(args []string, gitCwd string) bool {
	return CheckGitStatus(args, func(p string) bool {
		return b.inboxGitPathspecAllowed(p, gitCwd, true)
	})
}

func (b *inboxBash) inboxCheckGitLogShowDiff(sub string, args []string, gitCwd string) bool {
	return CheckGitLogShowDiff(
		sub,
		args,
		func(p string) bool { return b.inboxGitPathspecAllowed(p, gitCwd, false) },
		func(op string) bool { return b.inboxGitOperandAllowed(op, gitCwd, false) },
	)
}

func inboxCheckGitBranch(args []string) bool {
	return CheckGitBranch(args)
}

func inboxCheckGitTag(args []string) bool {
	return CheckGitTag(args)
}

func (b *inboxBash) inboxCheckGitStash(args []string, gitCwd string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "list":
		return b.inboxCheckGitLogShowDiff("log", args[1:], gitCwd)
	case "show":
		return b.inboxCheckGitLogShowDiff("stash-show", args[1:], gitCwd)
	default:
		return false
	}
}

func inboxCheckGitWorktree(args []string) bool {
	if len(args) == 0 || args[0] != "list" {
		return false
	}
	for _, arg := range args[1:] {
		switch arg {
		case "-v", "--verbose", "--porcelain", "-z":
		default:
			return false
		}
	}
	return true
}

func (b *inboxBash) inboxCheckGitReflog(args []string, gitCwd string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "list":
		return len(args) == 1
	case "exists":
		return len(args) == 2 && !strings.HasPrefix(args[1], "-") && b.inboxGitOperandAllowed(args[1], gitCwd, false)
	case "expire", "delete", "drop", "write":
		return false
	case "show":
		args = args[1:]
	}
	return b.inboxCheckGitLogShowDiff("log", args, gitCwd)
}

func inboxCheckGitSymbolicRef(args []string) bool {
	posCount := 0
	afterEnd := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterEnd && arg == "--" {
			afterEnd = true
			continue
		}
		if !afterEnd && strings.HasPrefix(arg, "-") {
			switch arg {
			case "-q", "--quiet", "--short", "--no-recurse", "--recurse":
			default:
				// Rejects -d, --delete, -m.
				return false
			}
			continue
		}
		posCount++
	}
	return posCount <= 1
}

// inboxReadOnlyPathAllowed is Layer 3: every explicit path operand, path-taking flag value, and implicit search
// directory must pass lark-cli config checks, inboxSecretPathDeniedWithMode (which resolves symlinks before lexical
// clean and blocks sensitive ancestors in recursive mode), readGuarded, searchCovers (when recursive), and
// isInboxExtraForbiddenReadPath. A word the host's filepath misreads (Windows: /proc, /c/Users) is never joined to baseCwd.
func (b *inboxBash) inboxReadOnlyPathAllowed(arg, baseCwd string, recursive bool) bool {
	if arg == "" || arg != strings.TrimSpace(arg) || strings.ContainsRune(arg, 0) || inboxTruncatedNoteRe.MatchString(arg) || shellcmd.HostMisreads(arg) {
		return false
	}
	// Reject @response-file operands (e.g. GNU binutils strings @list) and file: URIs fail-closed.
	if strings.HasPrefix(arg, "@") || strings.HasPrefix(strings.ToLower(arg), "file:") {
		return false
	}
	// Reject ~otheruser syntax; allow "~" and "~/..." only when home is known.
	if strings.HasPrefix(arg, "~") && (b.h.home == "" || arg != "~" && !strings.HasPrefix(arg, "~/")) {
		return false
	}
	if larkgateport.MentionsConfigPath(arg) {
		return false
	}
	if b.h.secretPathDenied(arg, baseCwd, recursive) {
		return false
	}

	// Build candidate uncleaned paths: if arg starts with "~", validate the uncleaned $HOME expansion and,
	// whenever baseCwd contains a literal "~" entry (or cannot be safely checked), also validate the literal
	// relative path under baseCwd (because Bash does not tilde-expand quoted '~/...' or --flag=~/...).
	var uncleanedList []string
	expanded := b.h.expandHomeUncleaned(arg, b.h.home)
	if filepath.IsAbs(expanded) {
		uncleanedList = append(uncleanedList, expanded)
		if strings.HasPrefix(arg, "~") {
			if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
				return false
			}
			if b.h.literalTildePresent(baseCwd) {
				uncleanedList = append(uncleanedList, b.h.joinUncleaned(baseCwd, arg))
			}
		}
	} else {
		if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
			return false
		}
		uncleanedList = append(uncleanedList, b.h.joinUncleaned(baseCwd, expanded))
	}

	stateDirs := []string{b.h.dir, identity.DataDir(b.h.home)}
	for _, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return false
		}
		candidates := b.h.originalAndResolved(clean)
		for _, probe := range []string{uncleaned, clean} {
			real, err := b.h.realPath(probe)
			if err != nil && errors.Is(err, ErrPathResolutionDenied) {
				return false
			}
			if real != "" && !slices.Contains(candidates, real) {
				candidates = append(candidates, real)
			}
		}
		for _, cand := range candidates {
			if larkgateport.MentionsConfigPath(cand) {
				return false
			}
			if b.h.readGuarded(cand, "", b.h.home, stateDirs) {
				return false
			}
			if recursive && b.h.searchCovers(cand, b.h.home, stateDirs) {
				return false
			}
			if b.isInboxExtraForbiddenReadPath(cand, b.h.home, recursive) {
				return false
			}
		}
	}
	return true
}

// inboxReadOnlyContentSearchPathAllowed runs Layer 3 on a path operand or implicit directory for commands that read
// file contents across directories (rg, grep -r, diff, git grep). If the resolved target is a directory, it walks the
// subtree fail-closed (reusing grepReadsCredentials plus symlink, lark-config, secret-path, and error checks).
func (b *inboxBash) inboxReadOnlyContentSearchPathAllowed(arg, baseCwd string, recursive bool) bool {
	if !b.inboxReadOnlyPathAllowed(arg, baseCwd, recursive) {
		return false
	}
	var uncleanedList []string
	expanded := b.h.expandHomeUncleaned(arg, b.h.home)
	if filepath.IsAbs(expanded) {
		uncleanedList = append(uncleanedList, expanded)
		if strings.HasPrefix(arg, "~") && b.h.literalTildePresent(baseCwd) {
			uncleanedList = append(uncleanedList, b.h.joinUncleaned(baseCwd, arg))
		}
	} else {
		if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
			return false
		}
		uncleanedList = append(uncleanedList, b.h.joinUncleaned(baseCwd, expanded))
	}
	stateDirs := []string{b.h.dir, identity.DataDir(b.h.home)}
	for i, uncleaned := range uncleanedList {
		clean := filepath.Clean(uncleaned)
		if !filepath.IsAbs(uncleaned) || !filepath.IsAbs(clean) {
			return false
		}
		target := clean
		for _, probe := range []string{uncleaned, clean} {
			real, err := b.h.realPath(probe)
			if err != nil && errors.Is(err, ErrPathResolutionDenied) {
				return false
			}
			if real != "" {
				target = real
				break
			}
		}
		fi, err := os.Stat(target)
		if err != nil {
			// For a secondary literal "<baseCwd>/~/..." probe when arg started with "~", ENOENT is normal
			// (no literal "~" directory exists in baseCwd); otherwise fail closed.
			if i > 0 && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return false
		}
		if fi.IsDir() && b.inboxContentTreeDenied(target, stateDirs) {
			return false
		}
	}
	return true
}

// inboxContentTreeDenied returns true when a directory tree that a content-search utility would read contains any
// credential-named file, lark-cli config path, Persona space, guarded/secret path, symlink to a sensitive path or
// directory, unreadable entry, or more than grepScanLimit entries.
func (b *inboxBash) inboxContentTreeDenied(dir string, stateDirs []string) bool {
	if b.h.grepReadsCredentials(dir) {
		return true
	}
	count := 0
	denied := false
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			denied = true
			return fs.SkipAll
		}
		count++
		if count > inboxContentScanLimit {
			denied = true
			return fs.SkipAll
		}
		if b.h.credentialName(d.Name()) || larkgateport.MentionsConfigPath(p) {
			denied = true
			return fs.SkipAll
		}
		if p != dir {
			if d.IsDir() && identity.SpaceOf(p) != "" {
				denied = true
				return fs.SkipAll
			}
			if b.h.readGuarded(p, "", b.h.home, stateDirs) || b.isInboxExtraForbiddenReadPath(p, b.h.home, d.IsDir()) {
				denied = true
				return fs.SkipAll
			}
			if b.h.secretPathDenied(p, dir, d.IsDir()) {
				denied = true
				return fs.SkipAll
			}
		}
		if d.Type()&fs.ModeSymlink != 0 {
			resolved, rerr := b.h.realPath(p)
			if rerr != nil || resolved == "" {
				denied = true
				return fs.SkipAll
			}
			if !b.inboxReadOnlyPathAllowed(resolved, dir, false) {
				denied = true
				return fs.SkipAll
			}
			tfi, serr := os.Stat(resolved)
			if serr != nil || tfi.IsDir() {
				denied = true
				return fs.SkipAll
			}
		}
		return nil
	})
	return walkErr != nil || denied
}

var inboxHomeForbiddenFiles = map[string]bool{
	".bashrc": true, ".bash_profile": true, ".bash_login": true, ".bash_logout": true, ".bash_history": true,
	".zshrc": true, ".zprofile": true, ".zlogin": true, ".zlogout": true, ".zshenv": true, ".zsh_history": true,
	".profile": true, ".cshrc": true, ".tcshrc": true, ".kshrc": true, ".sh_history": true, ".history": true,
	".lesshst": true, ".python_history": true, ".node_repl_history": true, ".psql_history": true,
	".mysql_history": true, ".sqlite_history": true, ".gitconfig": true, ".git-credentials": true,
}

func (b *inboxBash) isInboxExtraForbiddenReadPath(cand, home string, recursive bool) bool {
	clean := filepath.Clean(cand)
	lowerSlash := strings.ToLower(filepath.ToSlash(clean))
	if lowerSlash == "/proc" || strings.HasPrefix(lowerSlash, "/proc/") {
		return true
	}
	if lowerSlash == "/sys" || strings.HasPrefix(lowerSlash, "/sys/") {
		return true
	}
	if (lowerSlash == "/dev" || strings.HasPrefix(lowerSlash, "/dev/")) && lowerSlash != "/dev/null" {
		return true
	}
	if recursive && clean == "/" {
		return true
	}
	if home == "" {
		return false
	}
	homeClean := filepath.Clean(home)
	homes := []string{homeClean}
	if realHome := b.h.resolveExisting(homeClean); realHome != "" && realHome != homeClean {
		homes = append(homes, realHome)
	}
	for _, h := range homes {
		if !pathWithin(clean, h) {
			continue
		}
		if clean == h {
			if recursive {
				return true
			}
			continue
		}
		rel, err := filepath.Rel(h, clean)
		if err != nil || rel == "." {
			return recursive
		}
		relSlash := filepath.ToSlash(rel)
		top, rest, hasRest := strings.Cut(relSlash, "/")
		if top == ".config" {
			// Block ~/.config as a recursive root and direct access under ~/.config.
			return true
		}
		if !hasRest && rest == "" && inboxHomeForbiddenFiles[strings.ToLower(top)] {
			return true
		}
	}
	return false
}
