// Package depguard checks what a program links (go list -deps), for the tests that keep the hub's and the manager's
// programs apart (cmd/persona-hub, cmd/persona-manager; docs/server/server.md "Programs").
package depguard

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Module is the server's module path.
const Module = "github.com/nwverse/persona/server/"

// Platforms are the ones the guards check: the four the programs are released for, and Windows, where the server
// builds too (CI's Windows build).
var Platforms = []string{"linux/amd64", "linux/arm64", "darwin/arm64", "darwin/amd64", "windows/amd64"}

// HubOwn are the hub's own package roots: persona-manager links none of them. Every entry is a prefix root
// (IsHubOwn/Under): the entry itself and every package beneath it belong to the hub. In particular "internal/hub"
// covers the whole hub tree, including helpers extracted into internal/hub/<subpkg> (rewind, inboxdelta and the
// rest), so splitting another hub subpackage never touches this list and its merge-conflict line. The match is
// segment-aware, so "internal/hub" does not match the look-alike "internal/hubfoo" or "internal/hubclient".
// The other entries are hub-only packages outside that tree: the hub command, its CLI and edge
// (cmd/persona-hub, hubcli, hubedge), push and the browser push (apns, webpush, pushcrypto, proxyproto), the relay
// contracts and relay, the sharing and password contracts (shareproof, passwordpake), the script injected into
// published pages (pageruntime), publicpage (the visitor-facing public share/unavailable HTML pages, their CSP
// policies and embedded favicons for the public share surface, #26551), and the remaining hub-only helpers
// (lookmedia, mdns, operations/recovery, updatelayers, webasset).
var HubOwn = []string{"cmd/persona-hub", "internal/hub", "internal/hubcli", "internal/hubedge", "internal/apns",
	"internal/lookmedia", "internal/mdns", "internal/operations/recovery", "internal/pageruntime", "internal/passwordpake",
	"internal/proxyproto", "internal/pushcrypto", "internal/relay",
	"internal/relayproto", "internal/publicpage", "internal/shareproof", "internal/updatelayers", "internal/webasset", "internal/webpush",
	// Hub-only leaves whose real link closure the program guard must recognize (allowlist caught up to main drift).
	"internal/db/lockhealth", "internal/hubhealth", "internal/scriptnotify"}

// Shared are the packages both programs link (the wire types, the database, the configuration, identity, the update
// code and its proxy, netproxy): the hub links these and its own, nothing else; a new package the hub needs is put in
// one of the two lists on purpose, never one of the manager's.
// sessionsearch is a pure projection of immutable runtime DTOs for sessionlist;
// it owns no store, route, process, model call or transcript reader. tokenuse is the parsers of token usage that
// transcript uses: pure functions of a record's lines. sessionhistory orders and merges pages. Its historywire
// contract and historyread reader share sessions.history paging over caller-supplied sources, with no store or route.
// modelretry is the classification of a model failure's text (temporary, permanent, an upstream 5xx, an exhausted
// account) and the retry delays: pure functions, no store, route, process or model call. transcript uses the
// classification to mark a turn's upstream errors (#13465).
// conversationlog merges coverage and projects cursors. Its logwire records and logread reader let the shared
// database store bounded items and read them in a caller-owned snapshot. larksyncwire is the Lark
// sync's types and dedup rules (Decide, MergeSources): pure values, no store, route or network call; the shared
// database's sync tables use them. modapi is the stdlib-only module contract shared by prompts, hub and manager
// without pulling in any manager business package. wireids holds generated stdlib-free contract wire ID types shared
// by assistantwire and other wire packages. buswire (the bus methods' names bound to their request and reply types),
// recordingwire (the recording's data types) and repositorywire (the repository identity, provider and workspace-rule
// wire types, pure contract importing only nodeproto and wireids) are contract packages too: the hub's handlers,
// assistantwire and modapi use them.
// The hub's backup quiesce and path validation use the same shared backup infrastructure as the manager; it pulls in
// no manager business package. Upgrade owns install admission, rollback and candidate checks for both programs.
// changelogwire is the What's New response contract shared by the hub, update and assistantwire.
// toolschema is the check of MCP tool input schemas: the hub links internal/extension, which now uses it
// to hold the manifest's mcp_tools declarations to what the stricter model APIs accept.
// toolfold is the folding of Persona MCP tools (which stay direct, their compact schemas): stdlib-only pure functions
// with no store, route, process or model call. The hub links it through toolschema, whose client schema fingerprint
// compacts a schema with it (#31023, #31066).
// cronrule is the shared 5-field cron rule (parse, match and owner-facing words): pure functions with no store,
// route, process or model call; the hub links internal/extension, which validates the manifest's schedules with it.
// sessionhost is the stdlib-only, IO-free persona.handover/v2 contract package linked by internal/proto for
// NodeInfo.Handover; it pulls in no manager business package.
// nodegraphwire is the stdlib-only contract of the L0 Node & Connection graph (its types, sentinel errors and the
// well-formedness checks every store runs): the shared database's NodeGraphStore uses it, and the graph kernel
// (internal/nodegraph, application) stays out of the hub.
// bgjobwire is the contract for read-only background job observations and supervision records (importing sdk/go/wire and
// internal/wireids), shared by internal/db (which persona-hub links) and the manager.
// extension/negotiation is the stdlib-only wire capability negotiation contract linked via internal/extension.
// larkmeetingwire and meetingwire are the provider-neutral/Lark meeting wire contracts shared by hub and managers.
// usagemeter is the pure stdlib agent-usage classifier library; hubclient is the shared HTTP client used by CLI/config helpers.
// sessionhandoff prepares non-task handoff context shared by internal/hub and internal/assistant/startops (importing only shared wire/prompt packages).
// browsersite and secretref are stateless leaf libraries extracted from internal/extension (#35136) for HTTPS origin canonicalization and secret-provider URI scheme parsing; the hub links them via internal/extension.
// captureswire is the quick captures' persistence contract (#35430, importing only assistantwire): internal/db, which persona-hub links, holds its Postgres adapter.
// causaltrace is the stdlib-only bounded causal tracing, sanitized slog adapter, and atomic bus counter leaf library shared across hub, manager, and node.
// timelinewire is the source-neutral timeline display metadata contract shared by manager projections and the hub's session-cache transport.
// db/settingmap is internal/db's shared setting-map SQL helper (#35891).
var Shared = []string{"internal/acceptloop", "internal/agentdesc", "internal/agentviewwire", "internal/aiwire", "internal/apierr", "internal/approval", "internal/assistantwire",
	"internal/bgjobwire", "internal/breakerreg", "internal/browsersite", "internal/bus", "internal/buswire", "internal/captureswire", "internal/causaltrace", "internal/changelogwire", "internal/channel", "internal/clitext", "internal/compat", "internal/connectorwire", "internal/conversationlog",
	"internal/conversationlog/logread", "internal/conversationlog/logwire", "internal/cronrule", "internal/db", "internal/db/settingmap",
	"internal/devicewire", "internal/dialogwire", "internal/errreport", "internal/extension/negotiation", "internal/extwire", "internal/hubclient", "internal/i18n",
	"internal/identity", "internal/kbwire", "internal/larkmeetingwire", "internal/larksyncwire", "internal/lazyre", "internal/link", "internal/linkwire", "internal/mailwire", "internal/managerconf", "internal/meetingwire", "internal/memtrim", "internal/modapi", "internal/modelretry", "internal/netaddr",
	"internal/netproxy", "internal/nodegraphwire", "internal/nodeproto", "internal/operations/backup", "internal/osproc", "internal/pgdocker", "internal/preview", "internal/procinfo", "internal/procs", "internal/prompts",
	"internal/proto", "internal/recordingwire", "internal/repositorywire", "internal/rpc", "internal/screen", "internal/secretkey", "internal/secretref", "internal/sessionhandoff", "internal/sessionhistory",
	"internal/sessionhistory/historyread", "internal/sessionhistory/historywire", "internal/sessionhost", "internal/sessionlist", "internal/sessionorigin", "internal/sessionsearch", "internal/streams",
	"internal/telemetry", "internal/textfmt", "internal/timelinewire", "internal/tokenuse", "internal/toolfold", "internal/toolschema", "internal/transcript", "internal/transcript/diskindex", "internal/update", "internal/upgrade", "internal/usagemeter", "internal/wireids", "internal/workspaceboard"}

// HubExceptions are manager-side packages the hub still links, and may only shrink: internal/extension (and what it
// pulls in) for the looks the hub serves and the database's extension types, until extensions are a part of their own.
var HubExceptions = []string{"internal/extension", "internal/extension/egress", "internal/extension/sandbox",
	"internal/extension/sourcevalidate"}

// Deps are the module's packages the package in dir links on goos/goarch, relative to the module
// ("internal/hub"). It skips the test without a go tool.
func Deps(t *testing.T, dir, goos, goarch string) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps (%s/%s): %v", goos, goarch, err)
	}
	var deps []string
	for _, dep := range strings.Fields(string(out)) {
		if rel, ok := strings.CutPrefix(dep, Module); ok {
			deps = append(deps, rel)
		}
	}
	return deps
}

// Under: pkg is p or a package under it.
func Under(pkg, p string) bool { return pkg == p || strings.HasPrefix(pkg, p+"/") }

// IsHubOwn reports whether pkg is a HubOwn entry or a package beneath one. HubOwn is prefix-matched, symmetrically
// on both program guards: the manager must not link the whole hub tree, and the hub may link it.
func IsHubOwn(pkg string) bool {
	return slices.ContainsFunc(HubOwn, func(root string) bool { return Under(pkg, root) })
}

// NodeAgentExecRoot is the Wave 10 (#33387) device-plane home of the agentexec
// execution domain. W10-1 sinks the top-level internal/agentexec tree into
// internal/node/<domain>; the descriptor table itself stays plane-neutral in
// Shared internal/agentdesc. This constant is the forward boundary the manager
// link guard pins before and during that move.
const NodeAgentExecRoot = "internal/node/agentexec"

// IsNodeAgentExec reports whether pkg is the re-homed device-execution root or a
// package beneath it. The match is segment-aware, so the look-alike
// "internal/node/agentexecutive" does not match.
func IsNodeAgentExec(pkg string) bool { return Under(pkg, NodeAgentExecRoot) }

// ManagerForbiddenDeviceDep reports whether a package the persona-manager binary
// links is a device-execution dependency the control plane must not reach.
//
// Wave 10 keeps the manager's control/descriptor path on the Shared
// internal/agentdesc leaf and forbids it from linking the re-homed device
// execution root internal/node/agentexec directly or transitively. The legacy
// top-level internal/agentexec contract and its thin builtin forwarding shell
// remain reachable by the embedded local node (persona-manager node), so only
// the new node-namespaced execution root is forbidden here. The check is a
// forward tripwire: the root does not exist until the W10-1 sink, at which point
// any manager dependency that pulls it is reported.
func ManagerForbiddenDeviceDep(pkg string) bool { return IsNodeAgentExec(pkg) }

// DualHostCollectors are device-local collector leaves that run inside BOTH the
// manager process (which embeds the local node for `persona-manager node`) and
// the standalone node, and that Wave 10 (#33387 Plan C) deliberately leaves at
// their top-level path instead of moving under internal/node/<domain>. They are
// not in Shared because the hub never links them; they are named here so the
// plane classification and the link guards agree on their dual-host status.
//
// usagemeter/local is the local agent-usage rollout/transcript collector; its
// parent internal/usagemeter is the pure Shared classifier (listed in Shared).
var DualHostCollectors = []string{"internal/usagemeter/local"}

// IsDualHostCollector reports whether pkg is a registered dual-host collector or
// a package beneath one.
func IsDualHostCollector(pkg string) bool {
	return slices.ContainsFunc(DualHostCollectors, func(root string) bool { return Under(pkg, root) })
}

// HubAllowed reports whether persona-hub may link pkg. HubOwn entries match by prefix; Shared and HubExceptions
// stay exact entries, so a subpackage of a shared or exception root is allowed only when it is listed itself.
func HubAllowed(pkg string) bool {
	return slices.Contains(Shared, pkg) || slices.Contains(HubExceptions, pkg) || IsHubOwn(pkg)
}
