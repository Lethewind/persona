package node

import (
	"errors"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxReadOnlyMaxBytes is the root test/script alias of the secgate Layer-0 size bound.
const inboxReadOnlyMaxBytes = secgate.InboxReadOnlyMaxBytes

// inboxBashHost binds the secgate Inbox read-only Bash core to the authoritative Node
// environment: home/state directories, symlink resolution, the Node secret-path guard,
// the executable-env classifier, and the shared read-outside policy predicates. The core
// stays free of imports from the internal/node root package and the larkgate engine.
func (n *Node) inboxBashHost() secgate.InboxBashHost {
	return secgate.NewInboxBashHost(
		secgate.WithInboxHome(n.home),
		secgate.WithInboxDir(n.dir),
		secgate.WithInboxRealPath(func(p string) (string, error) {
			real, err := n.realPath(p)
			if err != nil && (errors.Is(err, errOffLimits) || errors.Is(err, errTooManyLinks)) {
				return real, secgate.ErrPathResolutionDenied
			}
			return real, err
		}),
		secgate.WithInboxResolveExisting(realPath),
		secgate.WithInboxSecretPathDenied(n.inboxSecretPathDeniedWithMode),
		secgate.WithInboxEnvManaged(func(name string) bool { return cmdrules.IsExecEnvName(name) || larkShellManaged(name) }),
		secgate.WithInboxInspectSortArgs(inspectSortArgs),
		secgate.WithInboxReadGuarded(readGuarded),
		secgate.WithInboxSearchCovers(searchCovers),
		secgate.WithInboxGrepReadsCredentials(grepReadsCredentials),
		secgate.WithInboxCredentialName(credentialName),
		secgate.WithInboxJoinUncleaned(inboxJoinUncleaned),
		secgate.WithInboxExpandHomeUncleaned(inboxExpandHomeUncleaned),
		secgate.WithInboxLiteralTildePresent(inboxLiteralTildePresent),
		secgate.WithInboxOriginalAndResolved(inboxOriginalAndResolved),
	)
}

// inboxLocalReadOnlyBash proves that a Bash command run by an origin:inbox default-mode
// session is strictly local and read-only through the four fail-closed layers implemented
// in server/internal/node/secgate/inbox_readonly_bash.go. This adapter precomputes the
// Lark gate verdict (the one piece that closes over internal/node/larkgate) into the strong
// typed secgate.InboxGateVerdict and supplies the Node host.
func (n *Node) inboxLocalReadOnlyBash(command, cwd, launchCwd string, cfg proto.AssistantLark, v larkVerdict) bool {
	clean := len(v.Deny) == 0 && !v.CliWrite && len(v.Unread) == 0 && !v.Unparsed && !v.Dynamic && !v.Unsure
	allCallsReadOnlyAllowed := true
	calls := make([]secgate.InboxGateCall, 0, len(v.Calls))
	for _, c := range v.Calls {
		if !larkCallRead(cfg.Gates, c) || larkDecision(cfg, c) != "allow" || !larkCallCanBypass(cfg.Gates, c) ||
			c.IsCLIResourceDownload() || c.FileBody || c.QueryUnknown || c.DataInQuery {
			allCallsReadOnlyAllowed = false
		}
		calls = append(calls, secgate.NewInboxGateCall(c.CLI, c.Gate, c.Args))
	}
	verdict := secgate.NewInboxGateVerdict(clean, allCallsReadOnlyAllowed, calls)
	return secgate.CheckInboxBash(n.inboxBashHost(), command, cwd, launchCwd, cfg.Gates, verdict)
}

// inboxReadOnlyLocalCommand delegates the Category A/B local read-only command classifier
// (used by the Cursor probe seam) to the secgate core.
func (n *Node) inboxReadOnlyLocalCommand(cmd string, args []string, baseCwd string, pipedIn bool) bool {
	return secgate.CheckInboxLocalCommand(n.inboxBashHost(), cmd, args, baseCwd, pipedIn)
}

// inboxReadOnlyPathAllowed delegates the Layer-3 path guard (used by the Cursor probe and
// pathguard climb tests) to the secgate core with the Node host bound.
func (n *Node) inboxReadOnlyPathAllowed(arg, baseCwd string, recursive bool) bool {
	return secgate.CheckInboxPathAllowed(n.inboxBashHost(), arg, baseCwd, recursive)
}

// inboxHelpOrVersionAllowed keeps the root white-box test entry point; the rule itself lives
// in secgate.
func inboxHelpOrVersionAllowed(words []string, gates []proto.CommandGate) bool {
	return secgate.InboxHelpOrVersionAllowed(words, gates)
}

// inboxSedScriptReadsOnly keeps the root AST test entry point; the allowlist scanner lives
// in node/larkgateport.
func inboxSedScriptReadsOnly(code string) bool {
	return larkgateport.SedScriptReadsOnly(code)
}
