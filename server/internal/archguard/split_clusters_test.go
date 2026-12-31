package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A cluster that moved out of a big package (#7891) stays out. Each row is one moved cluster: the old package's directory,
// the subpackage it went to, the file-name prefixes the cluster's files had, and the names it had in the old package
// when they are not the ones the subpackage exports (a rule that moved into a core under its domain's own name). The
// old package may not get such a file back (test files may stay), and may not declare again the names the row lists,
// or, when it lists none, a name the subpackage exports. The subpackage's own size is not limited, and neither is the old package's: only the
// moved parts must not flow back. Add a row in every PR that moves a cluster; never remove one.
var movedClusters = []struct {
	oldPkg, subPkg string
	filePrefixes   []string
	names          []string
}{
	{"node", "node/clipshare", []string{"clipshare"}, nil},
	{"node", "modules/phone-extra/nodeiphone", []string{"iphone"}, nil}, // moved on into the phone-extra module (#14258)
	{"node", "node/nodekit", nil, nil},                                  // helpers shared by the clusters: no file prefix, names only
	{"node", "host", nil, []string{"InertEscape", "DefaultSubmitGap", "ShellProgram", "StripSpinner",
		"IsClaudeCmd", "AgentOfCmd", "FillSpaceDirectories", "PasteGap", "ProgName"}},
	// Wave 4-7 node decomposition under tracking issue #33387 / Plan X+ (docs/architecture/control-plane-evolution.md).
	// These clusters were pulled out of the large flat node root while the root keeps the *Node-coupled wiring: the
	// RuntimeHost fields, the keep/shim shells and the composition calls. The moves were symbol extractions (the root
	// files below stayed as adapters), so broad file prefixes would match the retained shells; each row therefore locks
	// the exported names that left, not the shared stems. The package-count ratchet
	// TestNodeFlatMicroPackagesOnlyShrink caps the total number of children so no further flat micro-package grows.
	// The AdapterKey-indexed driver bridge registry (W5-7, #34702): the per-driver bridge fields RuntimeHost used to
	// carry converged into bridgehub.Registry, Entry and the Key/StateAs helpers. runtimehost.go stays as the root side
	// (the RuntimeHost struct, the bridges field, registerBridges and the typed paseo/orca/cindy/t3code/agy accessors)
	// and runtimehost_hubwait.go keeps the hub-wait wiring; neither declares a bridgehub export again. W8-2c (#33387)
	// folded the flat node/bridgehub micro-package into the agentexec domain as node/agentexec/bridgehub; the cluster
	// stays out of the node root and the guard now pins its coarse-domain home.
	{"node", "node/agentexec/bridgehub", nil, nil},
	// The resident kernel and the session authority/owner routing (#34753): Resident, Router, Sessions, Owner and the
	// private record writer/RecordStore. W6-5 removed the transitional Handle/Table skeletons and the
	// processHotUpgrade container; the root keeps the wiring, which match no prefix and declare none of these
	// exports: node.go holds the Resident field, assistant_keep.go is the live-assistant keep shell (its
	// NewRouter/Router/Sessions are selector calls into this package), attach.go calls resident.New,
	// runner_handover.go owns the concrete RecordStore singleton, assistant.go uses Owner, and
	// resident_reload.go plus resident_transport{,_unix,_other}.go stay root.
	{"node", "node/resident", nil, nil},
	// The unified Agent execution contracts (Wave 1 Track D1, #33403): the purpose-aware launcher resolver, the typed
	// Registry and the orthogonal capability interfaces (ModelInvoker, Starter, Sender, Discoverer, HistoryReader,
	// UsageReader, HookInstaller, Checkpointer, Restorer, …). node root consumes them through eleven files (modelrun.go
	// wires the registry) and keeps the *Node-coupled dispatch; the contract names must not be re-declared in the root.
	// The adapter families live below this package (agentexec/codex, node/agentexec/claude, node/agentexec/agy, …) and are locked
	// by their own rows where the root no longer declares their exports.
	{"node", "node/agentexec", nil, nil},
	// The flat remote-driver bridge over the runtime relay (W7-2b #34718/#34738): Conn, Driver, Cap* capability
	// descriptors and the wire/error types. runtimehost.go is the root caller; the package's New collides with the node
	// constructor and is the exempt component name, so the automatic export check covers the rest.
	{"node", "node/agentexec/remotedriver", nil, nil},
	// The terminal detector SPI and the built-in Claude/Codex/AGY family claimers plus the arbitrator (W7-1g #34705).
	// The root declares none of the detector exports; registration is composed in nodecmd/node.go
	// (RegisterBuiltinTerminalDetectors), and node root reaches the arbitrator through agentexec, so no detector name
	// flows back into the node package.
	{"node", "node/agentexec/terminaldetectors", nil, nil},
	// The pure assistant-recovery strategy, next-model selection, fallback-hold/window timing and usage repair (W5-2
	// #34554). The root keeps the node shell files that adapt the strategy to *Node: assistant_recovery.go,
	// assistant_model_recovery.go, assistant_fallback_hold.go, assistant_fallback_window.go and assistant_usage.go (the
	// last carries the "keeps the node shell" note), with assistant_keep.go, attach.go, node.go and launcherenv.go as
	// callers. Those five file names are the old stems and stay, so only the 82 moved exports are locked.
	{"node", "node/assistantrecovery", nil, nil},
	// The Codex queue extraction (#32591): the queue cache/edit/send-now and native queue rules. The root keeps the
	// same-stem adapters codex_queue_cache.go and codex_native_queue.go (plus codex_registry.go and codex_remote.go as
	// callers); the package's exports are the moved cluster and are absent from the root.
	{"node", "node/codexqueue", nil, nil},
	// The local-extension coarse domain (W8-1b #33387) absorbs the former node/mcpcatalog micro-package whole
	// (CacheKey/Query/Snapshots and the prepare/evict/clear path) and the former node/memoryselect micro-package
	// (guest-only exact memory-file selection), plus the node root's clearest-boundary skill/memory/MCP/plugin pure
	// cores. mcp_tools_changes.go, local_routes.go and tool_visibility.go stay as root wiring. Probe is in
	// autoScanNameSkip because the root still declares its own launcher Probe type in launcherprobe.go (an unrelated
	// family probe); the catalog Probe moved to localext.
	{"node", "node/localext", nil, nil},

	// --- Agent execution families extracted from the node root in Waves 4-7 (#33387) ---
	// The codex adapter family (Wave 4 #34516, #34245): the whole codexask/catalog/discovery/hierarchy/hooks/history/
	// live-tools/models/projects/question/remote-asks/terminal-modes/waiting/approval and global-hooks/traex files moved
	// into node/agentexec/codex (with deeper codex/* cores). Every moved basename survives in root only as a *_shim.go
	// delegation shell, so the prefixes use the exact moved ".go" names: the dot breaks HasPrefix against the "_shim.go"
	// files, while a returned codexask.go would still match. codex_backoff/capability/effort/request_ids/speed stay.
	{"node", "node/agentexec/codex", []string{"codex_apphistory.go", "codex_approval_screen.go", "codexask.go",
		"codex_catalog.go", "codex_discovery.go", "codex_hierarchy.go", "codex_history_lineage.go",
		"codex_instance_claims.go", "codex_question_delivery.go", "codex_question_facts.go", "codex_remote_asks.go",
		"codex_terminal_modes.go", "codex_waiting.go", "codexhook_runner.go", "codexhook_runner_windows.go",
		"codexhooks.go", "codexhooks_trust.go", "codex_projectsdb.go", "codex_live_tools.go",
		"codex_models_cache.go", "globalhooks.go", "traex.go"}, nil},
	// The Cursor ACP bridge/history/interactions/lock/permissions/protocol/route and cursor ask/hooks/pane cluster
	// (#34345) moved whole into node/agentexec/cursor. The root keeps the *_wire.go wiring shells
	// (cursoracp_bridge_wire.go, cursoracp_route_wire.go, cursorask_wire.go, cursor_history_wire.go,
	// cursorhooks_wire.go, cursor_pane_wire.go, cursor_probe_wire.go, cursor_state_wire.go). W6-5 (#33387)
	// deleted the cursor_aliases_gen.go pure-alias shell and its call sites now bind the leaf's exported surface
	// directly (cursor.E…); only the exact moved basenames are prefixes.
	{"node", "node/agentexec/cursor", []string{"cursoracp_bridge.go", "cursoracp_history.go",
		"cursoracp_interactions.go", "cursoracp_lock_unix.go", "cursoracp_lock_windows.go",
		"cursoracp_permissions.go", "cursoracp_protocol.go", "cursoracp_route.go", "cursor_history.go",
		"cursorask.go", "cursorhooks.go", "cursor_pane.go"}, nil},
	// The Cindy bridge call/discovery/prompts/session files moved into node/agentexec/cindy (#34345). The root keeps
	// cindybridge.go (the sole importer) and the bridge registry wiring; the underscore family prefix matches only the
	// moved cindybridge_*.go names and not the retained cindybridge.go.
	{"node", "node/agentexec/cindy", []string{"cindybridge_"}, nil},
	// The t3code bridge call/mcp/models/modes/pictures/questions/queue/titles/transcripts/waiting files moved into
	// node/agentexec/t3code (#34345). The root keeps t3codebridge.go; "t3codebridge_" selects the moved family only.
	{"node", "node/agentexec/t3code", []string{"t3codebridge_"}, nil},
	// The Claude desktop-envs file moved to node/agentexec/claude/desktop and the claude peer dial files to claude/peer
	// (#34322, #34247). The root keeps the same-stem slash/prune/turnask shims (ccplugin_slash.go,
	// claude_overflow_prune.go, claude_refusal_prune.go, claudedesktop_turnask.go) which import the package, so those
	// stems are not prefixes; the exact moved names and the claudepeer_ family are.
	{"node", "node/agentexec/claude", []string{"claude_desktop_envs.go", "claudepeer_other.go",
		"claudepeer_windows.go", "claudepeer_"}, nil},
	// Claude Code's ultracode switch (#33387): what was seen of it per process, the queued switch and the command that
	// makes it. The root keeps ultracodeport.go, which answers what the package asks of the node.
	{"node", "node/agentexec/claude/ultracode", []string{"ultracode.go", "ultracode_history.go"},
		[]string{"ultracodeState", "Book", "Switches", "Evidence", "NewEvidence", "Wanted", "StartsProcess", "UnsupportedCode",
			"wantsUltracode", "ultracodeOutcome", "ultracodeVersionNote", "ultracodeCommand", "readUltracodeHistory"}},
	// The AGY transcript file and the model-run account-stat platform files moved into node/agentexec/agy (#34235, #34336).
	// The root keeps modelrun_agy_pool.go and agyaliases.go as wiring; W6-5 (#33387) deleted the
	// modelrun_agy_account.go pure-alias shell and call sites bind the leaf directly (agy.X), with the node GOOS
	// composition agyEffectiveSignInStamp retained in launchercheck.go. The exact moved basenames are the prefixes.
	{"node", "node/agentexec/agy", []string{"agytranscript.go", "modelrun_agy_stat_unix.go",
		"modelrun_agy_stat_other.go"}, nil},
	// The Hermdr/ORCA terminal host stream/launch/layout/sessions/watch and the orca close platform files moved into
	// node/agentexec/termhost (#34375, #34250). The root keeps hostherdr.go, hostherdrcore*.go, herdrinstall.go,
	// hostorca_procs.go and orca_terminal_close.go as wiring; the W6-5 orca_close_shim*.go forwarders were removed
	// and hostorca.go/launcher_refresh_darwin.go call termhost directly, so the hostherdr/orca_close stems are
	// unsafe; only the exact moved basenames are prefixes.
	{"node", "node/agentexec/termhost", []string{"hostherdrcore_stream.go", "hostherdrcore_launch.go",
		"hostherdr_launch.go", "hostherdr_layout.go", "hostherdr_sessions.go", "hostherdr_stream.go",
		"hostherdr_watch.go", "orca_close_darwin.go", "orca_close_linux.go", "orca_close_other.go"}, nil},
	// The lightweight provider/companion/discovery/disk/family/history/pane/resume/transcript cores (#34242) were
	// extracted as symbols into node/agentexec/light; no root file left wholesale. The root keeps the bridge/wiring files
	// pi.go, pi_providers.go, pifamily.go, kirobridge.go, opencode.go, opencodebridge.go, paseobridge.go, ompdisk.go,
	// omp_history.go, ompresume.go and omp_transcript.go, so no broad family prefix is used; the export check locks the
	// moved names without touching those retained bridges.
	{"node", "node/agentexec/light", nil, nil},
	// The agentutil primitives (#34235) are agentexec cores consumed by the root
	// wiring close_occupant.go, modes.go and start_agent.go; the root declares none
	// of their exports, so the automatic check locks them.
	{"node", "node/agentexec/agentutil", nil, nil},
	// The session-execution / runner-handover split (#33560): routes, queues, deliveries, receipt and stream types and
	// the runner constructors moved to internal/node/sessionexec (W10-2g #33387, from the former top-level
	// internal/sessionexec). Eighteen node-root files import it
	// (assistant_runner.go, runner_handover.go, node.go, node_methods.go and the route_* files). The root
	// keeps its own Admission request descriptor in node_methods.go:28, a separate root-side admission type, so
	// Admission is in autoScanNameSkip; every other immediate export is auto-checked.
	{"node", "node/sessionexec", nil, nil},
	// The Wave-4 Lark gateway extraction (#34265, #33387) moved thirteen root files into the sibling
	// internal/larkgate, now internal/node/larkgate after W10-2c. The root keeps the larkgate.go entry plus the
	// edit/env/host-method/refresh files, gateproxy.go (the *Node side of the gate proxy) and larkcli_runtime.go, so the broad
	// larkgate_ stem is unsafe; each exact moved basename is a prefix and the 375 exported names are additionally
	// auto-checked.
	{"node", "node/larkgate", []string{"larkcli_flags_generated.go", "larkcligate.go", "lark_family.go",
		"larkgate_card_context.go", "larkgate_inline.go", "larkgate_loops.go", "larkgate_normalize.go",
		"larkgate_parse.go", "larkgate_readonly.go", "larkgate_rules.go", "larkgate_summary.go",
		"larkgate_text.go", "larkgate_wrappers.go"}, nil},

	// --- Other recent whole-file node-root moves (safe exact / family prefixes) ---
	// Session search prefilter and snippet rendering moved whole (#31825); sessions_search.go,
	// sessions_search_codexapp.go and sessions_search_scan.go stay as the root scan wiring.
	{"node", "node/sessionsearch", []string{"sessions_search_prefilter.go", "sessions_search_snippet.go"}, nil},
	// The network/diagnostics coarse domain (W8-1c #33387) absorbs the former node/machdiag micro-package whole (the
	// bounded machine diagnosis / cache-cleanup catalog), the former node/tailcatnode micro-package (the tailcat
	// endpoint reader), and the node root's low-coupling port/proxy/expose/tunnel/health/doctor pure cores. The root
	// keeps the *Node-coupled watchers, RPC sockets and launch wiring as thin forwarders. The automatic export check
	// locks every netdiag export out of the root.
	{"node", "node/netdiag", nil, nil},
	// The display inventory moved whole as displays.go into displays (#32156); browser.go, computer.go and
	// lcu_status.go stay as root callers. W8-2c (#33387) folded node/displays into machineops/displays.
	{"node", "node/machineops/displays", []string{"displays"}, nil},
	// The background match helper moved whole from bgmatch.go (#32970); bgscan.go stays as the root scanner caller.
	// W8-2c (#33387) folded node/bgmatch into the transcript leaf domain as transcript/bgmatch.
	{"node", "transcript/bgmatch", []string{"bgmatch"}, nil},
	// The "answer again" turn restart moved whole from assistant_answer_again.go (#29817); assistant.go,
	// assistant_start.go, hooks.go and node.go keep the turn wiring.
	{"node", "node/turnresume", []string{"assistant_answer_again"}, nil},
	// The Lark permission-tier gateway and its pass/readonly/redact parts were retired from the root and re-homed in
	// larkgateport (#16558, retirement #33414); larkgate.go, hooks.go, larkcli_runtime.go and the larkgate_host_methods/
	// usage files stay root. The permission_tier_gateway family must not reappear.
	{"node", "node/larkgateport", []string{"permission_tier_gateway"}, nil},

	// --- Other recent symbol extractions from surviving node-root files (names-only locks) ---
	// Pre-input compaction gate (#33311) extracted from assistant_compact.go / assistant_idle_compact.go, which stay;
	// node.go is the wiring.
	{"node", "node/compactbeforeinput", nil, nil},
	// Compaction liveness (#33733) extracted from the retained compact_before_send.go.
	{"node", "node/compactliveness", nil, nil},
	// Goal-pause coordination (#33849/#33940) extracted from the retained codex_goal_sync.go. W8-2c (#33387) folded
	// node/goalpause into sessionexec/goalpause; W10-2g moved it to node/sessionexec/goalpause.
	{"node", "node/sessionexec/goalpause", nil, nil},
	// The pane bindings and the state of a Codex without a known thread (#33387) were map fields of the root's Node; the
	// root keeps the calls; the book has its own lock.
	{"node", "node/sessionexec/panes", nil, nil},
	// The one order of moving a running agent to another launcher, another CLI or a mode only a new start gives, and the
	// books of it that outlive a connection (#33387). The root keeps the entry points and what each CLI answers for
	// itself (claude_switch.go, codex_switch.go, agy_model_switch.go).
	{"node", "node/sessionexec/switchflow", []string{"engine_switch", "launcher_switch", "mode_restart", "switch_share"}, nil},
	// Hub watch stdio-silence / transcript rendering (#30709); stdio_stop.go and node.go stay root.
	{"node", "node/hubwatch", nil, nil},
	// Checkpoint rewind (#32176), with the captures and their state (#33387), extracted from checkpoint.go, which stays
	// as the port and the RPC entries.
	{"node", "node/checkpointrewind", nil, nil},
	// The node's self-update and its keepers on a Mac (#33387). The root keeps update.go (it binds the connection's
	// update.Service) and update_inventory.go (what its owners answer the update read), so those two names are no prefix.
	// Persona Input: which helper to run, what macOS allows it and the streams' helper processes.
	{"node", "node/machineops/inputhelper", []string{"inputhelper"}, nil},
	// The resident's LaunchAgent (picking, checking, rewriting and reloading it) and the complete update read. The root
	// still declares DoctorOK and DoctorWarn, so the moved names are listed, old spellings included.
	{"node", "node/machineops/doctor", []string{"launchagent", "update_inventory_codex", "update_inventory_argv"}, []string{
		"NodeLaunchAgentPath", "LaunchdProgram", "launchdProgram", "UseLaunchd", "withLaunchd", "launchAgent", "inspectLaunchAgent",
		"checkLaunchAgent", "fixLaunchAgent", "reloadLaunchAgent", "waitForRestart", "pickNodeLaunchdLabel", "runLaunchctl",
		"plistTop", "withProcessType", "CollectUpdateInventory", "InventoryOwners", "ObserveCodexThreads"}},
	// The .app bundle a node runs from: its own updater, and the resident's park while that swaps the bundle.
	{"node", "nodeupdate", []string{"bundle_update"}, []string{"AppBundle", "BundlePark", "BundleUpdate", "appBundleRootForOS",
		"bundleUpdateLauncher", "handleBundleSockRequest", "randomBundleParkToken"}},
	// Steering/queue relay behind the owner turn (#33624); steer.go and the assistant turn/segment/TUI files stay root.
	{"node", "node/steerrest", nil, nil},
	// Subagent lifecycle (#32111) extracted from the retained subagents.go and assistant_*.go shell.
	{"node", "node/subagentlife", nil, nil},
	// Finished subagent/workflow run token usage (#33387) is an application owner under subagentlife; the root
	// agent_usage.go moved whole, while its Node push integration tests stay in root.
	{"node", "node/subagentlife/agentusage", []string{"agent_usage.go"}, nil},
	// The security-gate coarse domain (W8-1d #33387) absorbs the former node/readonlyguard micro-package whole (the
	// pre-execution read-only command classifier, plan-then mode validation and the per-command Check* family), the
	// former node/vizguard micro-package (fail-closed visualization fragment path/symlink/extension/size checks), and
	// the node root's pure secret-redaction engine (secgate.SecretScrubber). W8-2b-1 #33387 moved the inbox read-only Bash
	// four-layer classifier (L0 precheck, mvdan AST whitelist, command/subcommand allowlists, operand and recursive
	// credential scans) into secgate behind the InboxBashHost / InboxGateVerdict port; the root keeps the thin
	// *Node adapter that binds real path/secret predicates and maps the precomputed Lark verdict. The node root
	// command-gate rule engine and the Codex sandbox guard stay in the root for now: they close over the Lark gate
	// shim (a would-be secgate→larkgate import cycle) and the Codex launch wiring, and move with later W8-2b
	// boundary work. The automatic export check locks every secgate export out of the root.
	{"node", "node/secgate", nil, nil},
	// How a secret reaches a command or an Agent (#33387): the hand-offs' keys, tickets, values and scrubber, the password
	// card's commands and the 1Password CLI gate, with all their state. The root keeps secrets_rpc.go, which hands over
	// the requests, whether the node is resident and what it knows of a launcher.
	{"node", "node/secgate/secrets", []string{"op_gate", "secretenv", "secretrun", "secret_fill"}, nil},
	// The ego browser program moved whole into the optional computer-use module (W8-2a #33387): browser.go and the
	// browser_cookies/fill family now live in modules/computer-use/nodebrowser, behind the strongly typed
	// node/computerport BrowserBridge. The root keeps browser_bridge.go (the bridge lookup plus the machine-wide
	// peripheral enrichment) and the builtin.go ego route, and nodekit holds the shared pure helpers; the exact
	// ".go" basenames do not match the retained browser_bridge.go shell. The automatic export check additionally locks
	// the module's eight bridge entry points (Status/Install/Open/Cancel/Call/DownloadInfo/DownloadChunk/Cookies) out
	// of the root, where the same-named core symbols do not exist.
	{"node", "modules/computer-use/nodebrowser", []string{"browser.go", "browser_cookies.go", "browser_fill.go",
		"browser_fill_frame.go", "browser_fill_otp.go", "browser_fill_page.go"}, nil},
	// The CUA/LCU desktop-control cluster moved whole into the optional computer-use module (W8-2a #33387): the
	// computer driver/status/fill/install/extras, the command gate and the LCU installer/MCP/status files now live in
	// modules/computer-use/nodecua behind the strongly typed node/computerport CuaBridge/CuaHostBridge ports. The root
	// keeps cua_host.go (the host-port adapter, the bridge/gate lookup seams and the screen probe) and lcu_peer.go (the
	// peer wiring), so broad "cua"/"lcu" stems would match retained shells; the prefixes are the exact moved ".go"
	// basenames. The automatic export check additionally locks the module's exported entry points out of the root.
	{"node", "modules/computer-use/nodecua", []string{"computer.go", "computer_fill.go", "computer_install.go",
		"cua_extras.go", "cua_gate.go", "lcu_install.go", "lcu_installer_shape.go", "lcu_mcp.go", "lcu_status.go"}, nil},
	// The Screen hardware video stream and Phone Screen cluster moved whole into the optional screen-share module
	// (W8-2a-3 #33387): the live-screen dial/observe registry, the Persona Screen helper orchestration and x264 probe,
	// the RFB pixel-scroll parser and the Phone Screen sessions now live in modules/screen-share/nodescreen behind the
	// strongly typed node/screenport Media/Status/Host/Input ports. The root keeps screenprobe.go (the shared 5900
	// probe desktop/CUA still uses) and the screenport adapters in modules/all/node, and the core Persona Input lifecycle
	// is in node/machineops/inputhelper; the exact ".go" basenames do not match the retained screenprobe.go. The automatic export check
	// additionally locks the module's Service/Status/WrapInput entry points out of the root.
	{"node", "modules/screen-share/nodescreen", []string{"screen.go", "screenhelper.go", "screenlogin.go",
		"screenx264.go", "rfbinput.go", "phonescreen.go"}, nil},
	// The Feishu BotMux terminal-host cluster moved whole into the optional engines-extra module (W8-2b-2 #33387): the
	// CLI observe/dashboard/trigger host, the owner bots.json scan and the structured-turns cache/fetch now live in
	// modules/engines-extra/botmuxhost behind the strongly typed node/engineport Botmux/BotmuxHost port. The root keeps
	// hostbotmux_bridge.go (the *Node wiring, rollout thread scan and turn decoration); the exact ".go" basenames do not
	// match that retained shell. The automatic export check additionally locks the module's Open/FindBin/OwnerCandidates
	// entry points out of the root, where none of those names is declared.
	{"node", "modules/engines-extra/botmuxhost", []string{"hostbotmux.go", "hostbotmux_owner.go", "hostbotmux_turns.go"}, nil},
	// PATH de-duplication/strip (#32493) extracted; toolpath.go stays as the retained root file, so the toolpath prefix is
	// deliberately not used. W8-1a (#33387) folded the flat node/toolpath micro-package into the coarse
	// node/workspace domain; the row now locks its exports against node/workspace.
	{"node", "node/workspace", nil, nil},
	// Transcript index store (#33309) and tail reader (#8026) extracted while the root transcript files remain callers.
	{"node", "node/transcriptindex", nil, nil},
	// Live reply batches and their machine switches (#33387) own their state and rules in the application
	// livereply package; the root keeps livereply_wire.go with the Node hook/push wiring only.
	{"node", "node/transcriptindex/livereply", []string{"livereply.go"}, nil},
	// W8-2c (#33387) folded the flat node/transcripttail reader into sessionexec/transcripttail; W10-2g moved it to
	// node/sessionexec/transcripttail.
	{"node", "node/sessionexec/transcripttail", nil, nil},
	// Assistant TUI submit (#33116) extracted from the retained assistant_tui_*.go family; W12-1 (#40559, Refs #33387)
	// folded it into the coarse node/assistant domain as assistant/tuisubmit.
	{"node", "node/assistant/tuisubmit", nil, nil},
	// Interactive Claude Code bridge, start-mode/fallback rules and owner input-journal recovery (Refs #33387) moved
	// from the assistant_tui_*.go family into assistant/tui behind a narrow Host; the root keeps only the assembly and
	// the two background recovery goroutine entries. The exact moved file names are the prefixes.
	{"node", "node/assistant/tui", []string{"assistant_tui"}, nil},
	// Scoped memory selection (#29628) moved into the coarse node/localext domain by W8-1b (#33387); the localext row
	// above locks its List/File exports out of the root. The visualization guard (#33227) was folded into node/secgate
	// by W8-1d #33387 (see the node/secgate row above).
	{"node", "node/localext", nil, nil},
	// Terminal /model pick (#34244) and Claude session discovery (#32762) extracted from the retained claude root files.
	// The discovery helpers now share node/mcpcatalog with the startup Persona-MCP recovery state (#35329). W8-2c
	// (#33387) folded node/claudemodelpick into node/agentexec/modelswitch/claudemodelpick.
	{"node", "node/agentexec/modelswitch/claudemodelpick", nil, nil},
	// The Agent MCP exposure policy (agent_mcp_policy.go) moved whole into it (#33387).
	{"node", "node/mcpcatalog", []string{"agent_mcp_policy"}, nil},
	// Codex Desktop queue/Windows pipe (#32992), in-place rewrite (#32987) and recycled spare (#32756) extracted while the
	// many retained codex_desktop*.go / codex root files and assistant.go stay as wiring. W8-2c (#33387) deleted the
	// node/codexdesktop compatibility shell: callers now import the implementation directly at node/agentexec/codex/codexdesktop.
	{"node", "node/agentexec/codex/codexdesktop", nil, nil},
	{"node", "node/codexrewrite", nil, nil},
	{"node", "node/codexspare", nil, nil},
	// Echo matching (#34102), git hunk staging (#33223), exact batch-approval gate (#33796), optional launch hook
	// (#31362) and permission-mode runtime extras (#30756) each extracted from retained send/scan, git-tool, lark
	// message, launch and runtimehost/runtimes root files. W8-1a (#33387) folded the flat node/githunk micro-package
	// into the coarse node/workspace domain; the row now locks its exports against node/workspace.
	{"node", "node/echomatch", nil, nil},
	{"node", "node/workspace", nil, nil},
	{"node", "node/actionbatchgate", nil, nil},
	{"node", "node/launchhook", nil, nil},
	{"node", "node/runtimeextras", nil, nil},
	// The delivery evidence repository names and their matching (#35532) first moved into node/workspace/deliveryrepo,
	// then merged into the neutral internal/repositorywire package; node/localext/delivery_verify.go has the
	// verifier registry and the checkout checks. The row locks the names they had in the root out of it.
	{"node", "repositorywire", nil, []string{"normalizeDeliveryRepository", "validDeliveryHost",
		"deliveryRepoRef", "splitDeliveryRepository", "requestDeliveryRepo", "deliveryOriginMatches"}},
	{"assistant", "chatsearch", []string{"search_text"}, nil},
	{"assistant", "assistant/saved", []string{"saved_"}, nil},
	{"assistant", "../extensions/knowledge-history", []string{"kb_history"}, nil}, // moved on into the portable driver (#31852)
	{"knowledgeuihost/historyadapt", "../extensions/knowledge-history", []string{"pace", "retry", "media_staging", "status", "tools", "call", "source", "anchor", "run"}, nil},
	{"assistant", "assistant/archiverecovery", []string{"kb_archive_recovery"}, nil},
	{"assistant", "assistant/kbsent", []string{"kb_sent"}, nil}, // into the knowledge-ui module, now knowledge-history (#14407), back to the core as its own package (#16266)
	{"db", "assistant/repositorystore", []string{"todo_repositories", "workspace_naming", "task_workspaces"}, nil},
	// The needs-you rules (#15250): fleetcount.AgentsNeedsYou decides them, fleetcountadapt renders them, fleetview
	// writes the text they share with the working rows. agentKey and keyOf stay with foldSidesIn until it moves too.
	{"assistant", "assistant/fleetcount", nil, []string{"needer", "needsYou", "waitingSince", "liveCounts", "cardStands",
		"supervisorHeldCard", "supervisorHeldOnly"}},
	{"assistant", "assistant/fleetcount/fleetcountadapt", nil, []string{"needItem", "linkItem"}},
	{"assistant", "assistant/fleetview", nil, []string{"agentTitle", "agentPlace", "interactionDetail", "unixSeconds"}},
	// The knowledge base as the first component on platform.Base (#22547): kb.go, kb_* and its two service files. Each
	// name is a prefix, so kb.go and the service files are listed by their own names, not only by the kb_ prefix.
	{"assistant", "assistant/knowledge", []string{"kb_", "kb.go", "kbhistory_service", "kbrecovery_service"}, nil},
	// The models component (#23574): the models and launcher clusters, the model execution and the launch catalog.
	// The files of those clusters that stay in the root (the model tools, the sources' model, and the construction in
	// agents_start.go) match none of these prefixes.
	{"assistant", "assistant/models", []string{"candidate_", "execution_", "keyrotate", "launch_catalog", "launcher_balance",
		"launcher_fit", "launcher_health", "launcher_kind", "launcher_mainchat", "launcher_model_", "launcher_modes",
		"launcher_purpose", "launcher_repair", "launcher_replacement", "launcher_secrets", "launcher_speed",
		"model_candidates", "model_pick", "model_probe", "model_profiles", "model_rpc", "model_schema", "model_usage",
		"models.go", "models_api_", "models_apply", "models_assign", "models_catalog", "models_check", "models_custom",
		"models_desktop", "models_discover_", "models_edit", "models_external", "models_hub", "models_import",
		"models_launchers", "models_main_", "models_presets", "models_probe", "models_quota", "models_resolve",
		"models_room", "models_routes", "models_run", "models_tier_", "models_via", "capacity.go", "compatibility.go",
		"profile_trial", "purpose_circuit", "schedule_view_memo", "switch_level", "tier_pick"}, nil},
	// The views component (#23800): the cards, the pages and the timeline's highlights and importance judge. The pages'
	// routines went to assistant/pageroutine (the row below); the views construction in bus.go matches none of these
	// prefixes.
	{"assistant", "assistant/views", []string{"pages_actions", "pages_alert", "pages_events", "pages_from_view",
		"pages_history", "pages_overview", "pages_patch", "pages_tool", "pages_ui", "pages_watch_ui", "timeline_highlights",
		"timeline_importance", "view_actions", "views.go", "views_inline"}, nil},
	// The schedule component (#23799): the scheduler, its tasks, runs and delayed waits, a task's execution, delivery,
	// grant and consent, quiet runs, streaks, failure notices and the linked to-do's assessment. The schedule_ files
	// that stay in the root (schedule_direction_todos.go, schedule_ready.go, schedule_round_overlap.go,
	// schedule_todo_evidence.go, schedule_wire.go) match none of these prefixes; the briefing, north-star,
	// availability and health files that stay too are named in scripts/assistant_extract/schedule.map.
	{"assistant", "assistant/schedule", []string{"schedule.go", "schedule_briefing_preflight", "schedule_cas",
		"schedule_check", "schedule_consent", "schedule_cron", "schedule_delivery", "schedule_dispatch", "schedule_execution",
		"schedule_failure_notices", "schedule_grant", "schedule_input", "schedule_limit_retry", "schedule_model",
		"schedule_push", "schedule_quiet", "schedule_skip_next", "schedule_space", "schedule_state", "schedule_streak",
		"schedule_tier", "schedule_todo.go", "schedule_wake_on", "delayed_waits"}, nil},
	// The availability component (#24055): the owner's wait for a reply, what the rounds are spent on, the queue
	// waits, who answers the cards and what supervision costs. kernel/assembly supplies the Host and registers the
	// route; the root's acceptance-book reads and round ledger stay in acceptance.go and conversations.go, matching
	// neither of these names.
	{"assistant", "assistant/availability", []string{"availability.go", "availability_supervision.go"}, nil},
	// The outbound text checks: the @mention parsing and validation of a message_send, the display sanitizing and the
	// size limits, a library with no Host. outbound_privacy.go stays in the root with the privacy screen's setting
	// and model check; only its text rule moved.
	{"assistant", "assistant/outboundtext", []string{"outbound_mentions"}, nil},
	// The translation component (#7891): short texts, a mail by reference and a reply block by block.
	// The inbox's background pass and job checks stay in inbox_collect.go, and the locked stored-translation read and
	// construction port stay in inbox_hub.go; neither matches a prefix here. kernel/assembly supplies the Host.
	{"assistant", "assistant/inboxtranslate", []string{"inbox_translate"}, nil},
	// Durable conversation history (#7891): the reads answered from the database, the stores, the sweep, the archived
	// generation's repair and the routes. kernel/assembly supplies the Host and the background loop. The root's
	// construction, short-name aliases, forwarders and page meta live in logicalhistory_compat.go, and its session and
	// eligibility reads in logical_aliases.go; neither matches a prefix.
	{"assistant", "assistant/durablehistory", []string{"conversation_history"}, nil},
	// Urgent calls (#7891): the settings and their routes, the urgent_call tool and its gates, the ring, the phones'
	// reports and the loop that rings again and reminds. urgent_call_rules.go (the owner's "what counts as urgent"
	// list in persona_settings, built from the settings tool's types, plus construction and presence) stays in the
	// root and matches none of these names. kernel/assembly supplies the Host and registers routes, tool and loop.
	{"assistant", "assistant/urgentcall", []string{"urgent_call.go", "urgent_call_loop", "urgent_call_tool"}, nil},
	// The agent naming component (#7891): the background pass, a requested name, the agent_autoname tool and its
	// receipt, a desktop start's name and the ledger. The naming settings stay in profile.go and profile_write.go;
	// kernel/assembly supplies the Host and registers the route. Neither does a new root agent_naming_<x>.go: no prefix
	// keeps it out, so only a name the component exports, declared again in the root, fails here.
	{"assistant", "assistant/agentnaming", []string{"agent_naming.go", "agent_naming_receipt", "agent_naming_request",
		"agent_naming_tool", "desktop_start_naming"}, nil},
	// The owner style component (#7891): the owner's own words as style samples for a reply draft and the outbound
	// tone adaptation. inbox_visibility.go keeps the accessor and the inbox's visibility rules, and kernel/assembly
	// supplies the Host and registers the tone route through kernel/seam; neither matches a prefix. The root's
	// integration tests of both keep their files' names.
	{"assistant", "assistant/ownerstyle", []string{"owner_style_samples", "outbound_tone"}, nil},
	// The conversation topics (#7891): the board, its organization after settled turns, its routes and events, the
	// context section, the recovery entry and the list's summaries. The root keeps the topics' reads of the to-do and
	// direction state (conversation_topics_todo_*.go), plus the accessor and port construction in service.go; the typed
	// ports and Host adapter live in kernel/assembly/topics.go. None matches these prefixes.
	{"assistant", "assistant/topics", []string{"conversation_topics.go", "conversation_topics_context",
		"conversation_topics_evidence", "conversation_topics_list", "conversation_topics_routes",
		"conversation_topics_worker"}, nil},
	// Logical history (#7891): a logical conversation's history read across its segments, its navigation reads (the
	// user-input previews and the window of items), and the branches a rewind or an edit leaves. Stage 2 (LOGICAL-1,
	// #34788) converged the devices/index state, the clear receipt, the authority/node dispatch, the node events, the
	// undelivered projection, the physical delivery and the held lease into the same component. kernel/assembly supplies
	// the Host/WritePort adapter and registers the two read routes through kernel/seam; logical_calls.go keeps lazy
	// construction and the forwarders the files of #19908's lane and the conversation topics still read it by, and matches
	// none of these prefixes; logical_switch.go stays in the root for the later LOGICAL-2 cut and matches none of the
	// exact moved basenames.
	{"assistant", "assistant/logicalhistory", []string{"logical_history", "logical_navigation",
		"conversation_branches", "logical_devices.go", "logical_clear.go", "logical_authority.go",
		"logical_events.go", "logical_undelivered.go", "logical_delivery.go", "logical_lease.go"}, nil},
	// The managed rulebooks (#7891): the rulebooks' and factbooks' settings, the extensions' managed calls, the
	// rulebook_read tool, the rendering and the copies on computers. settings_tool.go keeps construction and the
	// settings forwarders in the root, kernel/assembly supplies the Host and registers the module, and none matches
	// these prefixes.
	{"assistant", "assistant/rulebooks", []string{"rulebook_", "rulebooks.go", "rulebooks_rpc"}, nil},
	// The conversation switch book (#7891): the conversations_switch tool and routes, the durable batches of logical
	// switches, restore and cancel, the wake, and the marks the automatic batches carry. logical_switch.go keeps the
	// root construction and logical-switch binding; kernel/assembly supplies the Host and registers the routes and
	// tool. The automatic batches that stay in the root (limit_fallback.go,
	// machine_fallback.go; the idle rotation is assistant/autofresh's, an existing Lark /agent conversation's runtime
	// change assistant/larkagentmodel's) match no prefix; the root's conversations_switch_*_test.go integration tests
	// are tests, which this check does not read.
	{"assistant", "assistant/convswitch", []string{"conversations_switch"}, nil},
	// The chat search index (#7891): the index, its sweep and reads, the dropped conversations' rows and the search
	// route. conversation_delete.go keeps construction and the deletion ledger, and kernel/assembly supplies the Host
	// and registers the route and sweep; emptying the index from the command line went to
	// assistant/owndb (its row below), and the root's integration tests keep their files' names.
	{"assistant", "assistant/searchindex", []string{"search_deleted", "search_index", "search_routes"}, nil},
	// The main conversation's readiness (#7891): its steps, the probe and its target, the evidence of a reply, the
	// record and its routes. kernel/assembly supplies the Host and registers the routes; readinessMain stays in
	// fleet_machines.go as the main conversation as its machine lists it, and matches none of these prefixes; the root's
	// integration tests keep their files' names.
	{"assistant", "assistant/readiness", []string{"readiness.go", "readiness_probe_target", "readiness_success"}, nil},
	// The external sources (#7891): the bindings, their policies, routes and tools, the write's durable approval, and
	// the watch rules with their tool and routes. fleet_tools.go keeps construction, the tools' forwarders and the
	// watches' change event in the root, kernel/assembly supplies the Host and registers the two route modules, and
	// the Inbox's delivery of a watch's matches (inbox_external_watch.go) stays in the root; none matches these prefixes.
	{"assistant", "assistant/externalsources", []string{"external_sources.go", "external_sources_durable",
		"external_sources_tools", "external_watch_tools", "external_watches_routes"}, nil},
	// The north star (#7891): what the manager records for it, the readout, its route, the briefing's opening lines
	// and the north-star command. The weekly readout (north_star_weekly.go), which counts the to-do, task and
	// supervise records in their own types, and the send/weekly-command assembly stays in bus.go and
	// north_star_weekly.go and matches neither prefix. kernel/assembly supplies the Host and registers the route.
	{"assistant", "assistant/northstar", []string{"north_star.go", "north_star_cli"}, nil},
	// The kept owner messages (#7891): an owner's message the hub could not hand a conversation, saved, sent once the
	// conversation can start, looked for when its first attempt's outcome is unknown, and its retry and drop routes.
	// relay_later.go keeps construction, the shared lock and the supervisor-settle entries; kernel/assembly supplies
	// the Host and registers the routes and loop through kernel/seam. None matches a prefix.
	{"assistant", "assistant/undelivered", []string{"undelivered.go"}, nil},
	// The notifications log (#7891): the durable log of notify_user's and the scheduled tasks' pushes, the scheduled
	// runs merged into it, the owner's handled state, the hub's late delivery failures and the two routes.
	// push_delivery_followup.go keeps the book's lock and records, the entry the root's writers fill and lazy construction;
	// kernel/assembly supplies the Host and registers the routes through kernel/seam. The delivery follow-ups, owner
	// quotes and snapshot read that share the book match no prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/notifylog", []string{"notifications_log"}, nil},
	// A conversation feed's pages and what an extension's token is shown of it (#7891): the window, the cursor and the
	// open cards of a read, and the scope of the conversations, a feed, its items, plans, digests and task cards.
	// interruptions.go keeps construction, the clear window and the feed as the apps read it, and the forwarders
	// tasks.go and profile.go call; kernel/assembly supplies the Host. None matches these prefixes; the root's
	// integration tests keep their files' names.
	{"assistant", "assistant/feed", []string{"feed_scope", "feed_pagination"}, nil},
	// The fleet's live content (#7891): the Live Activity's content and the island's numbers, Persona Link's "Needs
	// you" summary and the counts view's fill of the same agents. kernel/assembly supplies the Host; liveState and the
	// counts/trays tellers stay in counts_view.go, and fleet_snapshot.go (the session lists' report) stays in the root
	// and matches neither prefix; the root's integration tests keep their names.
	{"assistant", "assistant/fleetlive", []string{"fleet_live", "fleet_attention"}, nil},
	// The knowledge component's second move (#7891): the knowledge history import's layer, its tools and the module's
	// host, and the remote knowledge folders' tools. knowledge_wire.go (the Host, with the day marks and the import's
	// notice the root answers) matches neither prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/knowledge", []string{"knowledge_ui", "knowledge_folders"}, nil},
	// The durable prepared approvals (#7891, #21461): a prepared card's durable descriptor, its executors by family, the
	// claim, a card's end, the restart's read, rehydration and fail-closed reconcile. approvaldurable_wire.go (the Host,
	// the fleet's side of a restored card and the root's own families' executors) is the root's side and matches no
	// prefix; the root's restart tests keep their files' names. Lane A2 (#34788) additionally converged the detached
	// continuation grant book (approval_detached.go's self-contained grant record, book, settings key/TTL/capacity and
	// journal-match rule) into this package as DetachedGrantBook; the root keeps thin *Service adapters and the
	// journal/replay orchestration. The row lists the old root top-level names that left.
	// Lane A3 (#34788) additionally converged the approval clarification journal book, its
	// persistence (same settings key), state transitions and pure projection/predicate rules
	// into JournalBook/JournalEntry; the root keeps the *Service delivery, recovery and finish
	// orchestration and the single approvalBook mutex. The moved top-level names follow.
	// Stage 2 APPR-1 (#34788) moved the clarify/resolve/mirror/pause/replace/owner-detach
	// flows and the per-card prepared state into this package as stateless ClarifyFlow/
	// ResolveFlow plus the Prepared/ClarifyAttempt/ClarifyDelivery/ClarificationOrigin aliases;
	// the approvalBook orchestration itself became JournalFlow. The root keeps one-line
	// delegates under the old method/function names, which therefore stay declared and are not
	// listed here; only the top-level names that disappeared from the root are locked below.
	{"assistant", "assistant/approvaldurable", []string{"approval_durable"}, []string{
		"detachedGrantSetting", "detachedGrantTTL", "detachedGrantKeep",
		"detachedGrant", "detachedGrantBook", "detachedGrantMatchesJournal",
		"approvalJournalKey", "approvalJournalEntry", "approvalJournalOccurrence",
		"sameApprovalJournalOccurrence", "approvalJournalMatches", "approvalJournalInteraction",
		"recoveredApprovalOutcome", "consumedContinuationText",
		// Stage 2 APPR-1: prepared-card state, clarify/origin types and pure notice/mirror rules.
		"preparedApproval", "clarifyAttempt", "clarifyDelivery", "clarificationOrigin",
		"clarificationOriginKey", "approvalBook", "approvalResultRetryDelay",
		"approvalDraftAgeNotice", "applyPreparedStalenessNotice",
		"defaultApprovalMirrorReadTools", "approvalMirrorAssistantReadTools",
	}},
	// The guarded idle-archive clusters (#34788, Lane A4) converged from agent_archive_idle.go into the existing
	// idleclose library: the live observation fingerprint/book, the re-entry close fence book, the candidate-id and
	// pure safety predicates, and the pending-audit outbox book plus its merge/same-outcome rules. The root keeps the
	// *Service orchestration, the persistent settings read/write, HTTP handlers and the to-do/direction lock integration
	// (lockTodoWritingWithIdleFence, lockTodoWritingForSessions, todoProtectedSessions and the open-responsible-to-do
	// checks), and the slim idleArchiveAuditBook now composes the three books under its existing mutex. The moved top-level
	// names follow; idleArchiveAuditBook itself stays in the root as the orchestration struct.
	{"assistant", "assistant/idleclose", []string{}, []string{
		"liveIdleFingerprint", "idleArchiveLiveObs", "liveIdleFingerprintOf",
		"errIdleCloseFenceActive",
		"sessionCandidateIDs", "sessionHasUnresolvedCard", "sessionBusyForIdleArchive",
		"liveSessionStatusSafe", "sessionIsConfirmedOffline", "sessionIsExternalOrDesktop",
		"idleArchivePendingAudit", "idleArchiveAuditMaxEntries",
		"mergeIdleArchiveAuditEntries", "idleArchiveAuditEntrySameOutcome",
	}},
	// The archive record/projection/auto-admission/close-rule clusters (#34788, Lane A5) converged from
	// agent_archives.go, agent_archive_auto.go, agent_archive_close.go and agent_archive_force.go into the existing
	// archiveread library: the wire record and its active/persona/busy/split rules, the row/tail/applied projection and
	// cache construction, the pure to-do link index and auto-archive admission, and the close/unknown-method/refusal-key
	// and confirmation-safe predicates. The root keeps the HTTP handlers, settings read/write, the *Service
	// orchestration, the s.todos collection, the archive book and its persistence, and the forceArchiveRefusal error
	// mapping (which builds root HTTP/i18n errors); agentArchive stays as a type alias to archiveread.Record so the
	// root's maps and literals keep their spelling. The moved top-level names follow (the (s *Service).sessionLinks
	// constructor is a receiver method and is not indexed).
	{"assistant", "assistant/archiveread", []string{}, []string{
		"agentArchiveBusy", "readOnlyCodexWait", "archiveSessionOf", "archiveTail", "splitTail",
		"archiveApplied", "archiveRowOf", "archiveRow", "markAgentArchives", "overlayClosedArchive",
		"lookupArchiveKey", "rowArchive", "tailKeys", "archivedPart", "archiveChangedAt",
		"nextAgentArchiveChangedAt",
		"sessionLinks", "sessionClosed", "wakePending", "autoArchivable", "autoArchiveSource",
		"agentCloseBusy", "isUnknownNodeMethod", "retireRefusalKey", "confirmationArchiveSafe",
	}},
	// Channel plugin receive/generation/answer/admission orchestration converges into the existing channelpace
	// application package (Stage 2 CH-1, #34788). The five root stems channels_plugin.go, channels_runs.go,
	// channels_handler.go, channels_admission.go and channels_stop.go stay as the hexagonal adapters: they own the
	// prog/mu and routing locks, the frozen chanLive/threadBindingRef shapes, persistence/JSON and the map[string]any
	// hub boundary. Most relocated declarations are (s *Service) receiver methods, which this top-level-name index does
	// not cover; the free functions/vars that left the root are locked here. eachChannel's fan-out is now
	// channelpace.InteractionFanout, sameChannelAskOccurrence's canonical form is channelpace.SameAskOccurrence, and
	// clippedContextOpenRe moved verbatim. The root still keeps aliases for the symbols that must stay callable
	// externally (turnOver, stripContext and the channelSendTimeout/featureOn constants), so those are deliberately
	// not listed.
	{"assistant", "assistant/channelpace", nil, []string{
		"eachChannel", "sameChannelAskOccurrence", "clippedContextOpenRe",
	}},
	// The Inbox's chat visibility boundary on the model's tool calls (#7891): which source a chat tool reads, the veto
	// before an Inbox conversation's call and the filter on a global search's or chat list's result. inbox_visibility.go
	// (the Host, and the Inbox's side of the boundary, which reads and writes the Inbox's book under its lock) stays in
	// the root and matches neither prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/inboxvisibility", []string{"inbox_visibility_tools", "inbox_visibility_results"}, nil},
	// The memory dreaming (#7891): the loop that settles the runs a restart left open and runs the preferences and the
	// style passes, and the review routes of the runs and the proposals. kernel/assembly supplies the Host and registers
	// the routes and loop; the two privacy gates stay in memory_entity.go and the settings switch and construction stay
	// in memory_rpc.go, matching no prefix. The root's integration tests keep their files' names. The names are the
	// set's own in the root: the component exports Store and Snapshot, which the root also declares (the platform's
	// Store, the hub's Snapshot).
	{"assistant", "assistant/memorydream", []string{"memory_dream"}, []string{
		"memoryDreamProgress", "memoryDreamRun", "memoryDreamChange", "memoryDreamSource", "memoryDreamKind",
		"memoryDreamState", "memoryDreamReason", "memoryDreamWriteState", "memoryDreamKey", "dreamStyle",
		"dreamNoChange", "dreamChanged", "dreamFailed", "dreamModel", "dreamMemory", "dreamInterrupted",
		"dreamWriteUndone", "dreamWriteConflict", "dreamWriteMissing", "dreamBinding", "newDreamBinding", "dreamHost",
		"memoryDreamStyleKey", "memoryDreamStyleTimeout", "memoryDreamStyleInterval", "memoryDreamStyleMinEdits",
		"memoryDreamStyleMaxEntities", "memoryDreamStyleMaxDiffs", "memoryDreamStyleMaxPages",
		"memoryDreamStyleMaxWatermarks", "memoryDreamStyleLookbackDays", "memoryDreamSentStore",
		"memoryDreamStyleProgress", "memoryDreamStyleEntityState", "dreamStyleEditRow", "dreamStyleEntityRef",
		"dreamStyleCandidate", "dreamBoundaryBucket", "parseDreamStyleEditRow", "extractDreamStyleTarget",
		"isDreamStyleNoisePayload", "cleanDreamStyleDiffSide", "cleanDreamStyleDiffPair", "resolveDreamStyleEntity",
		"expandDreamStylePeopleSiblingsStrict", "verifyDreamStyleProposalRecord", "listMemoryDreamProposals",
		"approveMemoryDreamProposal", "rejectMemoryDreamProposal", "dreamStyleCheckpointKey", "dreamStyleMaxEntities"}},
	// The memory merge report (#7891, #9440): the loop that asks the assistant's computer for its memory-merge runs,
	// writes memory-merge.md and pushes once. kernel/assembly supplies the Host and registers the loop through the
	// kernel; no root wire file or Service.Run line names it. The names are the set's own top-level ones (the check
	// skips methods), which the component keeps unexported under the same names, so the root may not declare them again.
	{"assistant", "assistant/memorymerge", []string{"memory_merge"}, []string{
		"memoryMergeKey", "memoryMergeReportName", "memoryMergeEvery", "memoryMergeProgress", "memoryMergeConflict",
		"memoryMergeRun", "memoryMergeReport", "memoryMergeFence"}},
	// The main conversation's silent-round unread cache (#7891): the cache, the bounded scan of the conversation's tail
	// off the node's read loop, and the main row's decoration from a verdict. fleet_sessions.go keeps the accessor and
	// the scan's page bound under the name supervise_owner_result.go reads; kernel/assembly supplies the Host. The
	// fan-out of conversation_fanout.go also stays in the root and matches no prefix here; the root's integration
	// tests keep their files' names.
	{"assistant", "assistant/convattention", []string{"conversation_attention"}, nil},
	// The idle fresh_segment rotation (#7891): the minute loop and its sweep, the fences, the segment probe, the
	// automatic switch batch, what a settled batch leaves and the last rotation's receipt.
	// auto_fresh_segment_settings.go keeps construction and the policy read from the settings and the manager's
	// config; kernel/assembly supplies the Host and registers the loop. None matches a prefix; the root's integration
	// tests keep their files' names.
	{"assistant", "assistant/autofresh", []string{"auto_fresh_segment.go"}, nil},
	// The main conversation (#42495): its lock, the selection's rules, the handoff, the last execution observation, and
	// the start, clear and idle-rotation flows. main_chat.go keeps the conversion of the settings' fields and one adapter
	// of the root's providers; main_handover.go keeps the to-do transfer. The row lists the set's own top-level names
	// that left, under which the package does not export them; its methods are read by TestMainSelectionHasOneWriter.
	{"assistant", "assistant/conversation/mainchat", []string{"main_auto_rotate", "main_execution"}, []string{"mainBook",
		"mainExecutionBook", "mainExecutionView", "mainHandoffKey", "mainExecutionKey", "maxFormerMains", "markMainAway",
		"idleMainRotation", "mainRotationHistory", "rotationAgeReached", "externalMainStart", "externalMainStartKey",
		"queuedMainVersion", "sameLocation"}},
	// What may leave a conversation (#43445): the gate that decides it and asks the owner once, and the custody boundary
	// it asks. info_use.go keeps their one construction and the adapter of the root's providers; the to-dos' answers are
	// in todo_scope.go and the spaces' in track_registry.go. The rows list the top-level names that left; the methods are
	// read by TestOutboundRulesStayWithTheirOwners.
	{"assistant", "assistant/outboundonce", []string{"outbound_confirm", "outbound_gate"}, []string{"outboundNotDone",
		"ownerConfirmed", "ownerConfirmedKey", "liveAssistant", "privacyDecide", "confirmOutbound", "outboundVerdict"}},
	{"assistant", "assistant/custody/delegation", []string{"custody_boundary"}, []string{"custodyBoundaryInside"}},
	// The walk back to a visitor's root and what a row says it came from (#43445): guest.go steps through the root's
	// records, larkx_dm.go tells what larkx's books keep.
	{"assistant", "assistant/requestrole", []string{"outward_reader"}, []string{"visitorTree", "cameFrom"}},
	// The archived conversations (#43445): the book with its lock and loading, its stored row, and archiving, bringing back
	// and what follows. conversations.go keeps the accessor and one adapter of the root's providers. The row lists the
	// set's own top-level names that left; the rest were Service methods, which the check does not read:
	// TestConversationArchiveHasOneOwner holds the row and the commits that archive.
	{"assistant", "assistant/conversation/archive", nil, []string{"convArchived", "archiveBook", "archivedKey",
		"errArchiveMain", "errArchiveBackground"}},
	// The independent session review (#7891, #1808): the book, its two routes, the tick, the reviewer's turn end and
	// the result card's Send and Dismiss. sessionreview_wire.go (the accessor whose routes service.go binds, the Host,
	// the two reads of the fleet's book that hold its locks, and the forwarders supervise_autoreview.go,
	// supervise_signals.go, fleet_events.go, fleet_ix.go, tools.go and service.go call) is the root's side and matches
	// no prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/sessionreview", []string{"agents_session_review"}, nil},
	// A dashboard page's bound routine (#7891, #13020): the routine following its page, the data grant a routine's run
	// gets for its own page, the run's header and skip checks, and the routine's rule in the owner's words.
	// origins.go keeps construction and the origin/task entries, start.go, schedule_wire.go, dispatch_guard.go and
	// mcp_tools_changes.go keep the other root entries, and kernel/assembly supplies the Host. None matches a prefix;
	// the root's integration tests keep their files' names.
	{"assistant", "assistant/pageroutine", []string{"pages_routine"}, nil},
	// The view errors a conversation's next message tells (#7891): the block built from the view errors its replies drew,
	// peeked for the next message and acked once it is delivered, and the scrub the inline views run on a problem
	// before they record it. They joined the views component as views/view_errors.go; context.go keeps the two
	// forwarders and matches no prefix. The names are the set's own, which the component keeps
	// unexported under the same names, so the root may not declare them again.
	{"assistant", "assistant/views", []string{"context_view_errors"}, []string{"viewErrorStore", "viewErrorReplies",
		"viewErrorLines", "viewErrorRunes", "quotedValue", "plainName", "longToken", "scrubViewError", "viewErrorLine"}},
	// The Core Task's record tools (#7891; step 1 of the move plan on #19908): task_gates, task_links, task_decisions
	// and task_external_run. records_wire.go (the Host and the forwarders that task_tools.go, which #19908's lane owns,
	// calls) is the root's side and matches no prefix; the Core Task's reads and stages (task_reads.go, task_stages.go,
	// task_stage_kind.go) stay in the root.
	{"assistant", "assistant/task/records", []string{"task_tool_records"}, nil},
	// The Core Task's write routes (#7891; step 1 of the move plan on #19908): the task's write routes behind the
	// kernel's setting and an extension's scope, the quiet write, the owner's check, a missing task's 404 and the link
	// routes' errors. taskroutes_wire.go (the Host, the forwarders that service.go, bus.go and #19908's to-do and task
	// files call, and the root's own part of the writes and links) matches no prefix; the root's integration tests keep
	// their files' names.
	{"assistant", "assistant/task/routes", []string{"task_writes", "task_links"}, nil},
	// Tell Health (#7891, #14714): the host side of the claimed extension's delivery and the chat pointers.
	// kernel/assembly supplies the Host; health.go keeps the accessor and training-chat read, and health_layer.go the
	// Health module's adapter. Neither matches the moved prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/healthtell", []string{"health_tell"}, nil},
	// The development update (#7891): the loop with which a manager that runs on its own follows its node's
	// development build and stages its manager program, a leaf package with no Host; main.go calls devupdate.Follow.
	{"assistant", "assistant/devupdate", []string{"development_update"}, nil},
	// The entity graph (#7891): the peer resources and links with the parent links' cycle check, the routes under
	// /api/v1/entities/ and the links a session start asks for. kernel/assembly supplies the Host, registers the
	// routes and the entities.session_links bus method, and keeps the session lists' hiding rule behind a narrow root
	// function; the root's integration tests keep their file's name.
	{"assistant", "assistant/entitylinks", []string{"entity_links"}, nil},
	// The Task Workspace board's projection (#7891; step 2 of the move plan on #19908): the status groups with goal
	// folding, the direction groups, the sidebar tree and counts, the project groups and a to-do's effective direction.
	// todo_board_rows.go (the listed rows as the projection reads them, and the one-line functions the rest of the root
	// calls) and todo_board_contract.go stay in the root and match no prefix.
	// Its read views (the second part of step 2): a to-do's causal trace and journey with the adaptive visual's route,
	// and the merge train's queue view. taskworkspace_wire.go (the Host, a to-do and the merge train's to-dos as the
	// views read them, the merge train's observation times and entries, and the forwarders todos.go,
	// todo_view_routes.go, modules_task_workspace_orchestration.go and conversation_topics_todo_worker.go call) is the
	// root's side and matches no prefix; the root's integration tests keep their files' names. The rest of step 2's
	// second part (the topology writes and ops, the write conflicts, the decision batches, the reorganize and the
	// module's governance and orchestration ports) stays in the root.
	{"assistant", "assistant/task/workspace", []string{"todo_board_projection", "todo_causal_trace", "todo_mergetrain_wiring"}, nil},
	// The execution gates' rules that read no to-do (#7891; step 3 of the move plan on #19908): the shared blockers, a
	// PR reference's normal form, the blocked_by_pr list, the order of resolutions and the delivery gate over a task's
	// target repositories. gates_wire.go (projectRepoGate, the gate states' root names and the forwarders the files of
	// #19908's lane call) and the rest of the gates (todo_blockers_reconcile.go, todo_blocker_pr_watch.go,
	// todo_blockers_routes.go, todo_readiness.go) stay in the root and match neither prefix; the root's integration
	// tests keep their files' names.
	{"assistant", "assistant/task/gates", []string{"todo_blockers_engine", "todo_repo_gate"}, nil},
	// The supervised task's restart recovery (#7891, #16099; step 4 of the move plan on #19908): the checkpoint of a
	// working supervised Agent, its reset, and the sweep that resumes or reports a task a restart interrupted.
	// taskrecovery_wire.go (the Host, what it reads of the to-do book, the boot epoch, and the forwarders that the
	// supervision sweep, the task starts, the reviews and the to-do tools call) is the root's side and matches no
	// prefix; the root's integration tests keep their files' names. The rest of step 4 (the delivery outbox, the PR
	// delivery, the context handoff and snapshot, the plan recovery and the continuation guards) stays in the root.
	{"assistant", "assistant/task/recovery", []string{"todo_recovery"}, nil},
	// The notify decision gate (#7891): which notify_user and phone_notify calls may ring the phone, under push
	// grading too, the internal schedule callers, phone_notify's gate arguments and its held answer; then the hub's
	// low-distraction switch and a track's push_cap. kernel/assembly supplies the Host; push_quiet.go keeps construction,
	// the forwarders fleet_tools.go and tools.go call and the switch's type, while push_delivery_followup.go keeps the
	// owner quotes' bookkeeping on the notifications book; track_attention.go (the forwarders under their old names)
	// matches no prefix. The root's integration tests keep their file's name.
	{"assistant", "assistant/notifygate", []string{"notify_decision_gate"}, nil},
	// The information tagging (#7891): a conversation's categories, the tagging of each turn after it ends and of a text
	// on its way out, with the answers kept and the wait a send settles. kernel/assembly supplies the Host; info_use.go
	// keeps construction, the turn/category entries and the uses of what was tagged, track_registry.go keeps category
	// normalization and track focus, and memory_assemble_entry.go names the component's store types directly. None
	// matches a prefix; the root's integration tests keep their files' names.
	{"assistant", "assistant/infotag", []string{"info_tag"}, nil},
	// The next-message suggestion (#7891): each session's suggestion after a turn, from the agent's final work report
	// or the small model, and how the session lists show it. kernel/assembly supplies the Host; the root calls the
	// component directly from fleet_sessions.go and service.go, and its integration tests keep their file's name.
	{"assistant", "assistant/suggestnext", []string{"suggest_next"}, nil},
	// The supervision's routine digest policy (#7891, #24025; the first part of step 5 of the move plan on #19908): the
	// settings that make the policy, the small model's fail-open urgency verdict, a to-do's P0 priority and when the
	// pending notices are due. supervision_wire.go (the Host, the policy's record, a supervision signal as the policy
	// reads it, the pending priority refresh under the supervise book's lock, and the forwarders the digest, its gate,
	// the signals, the dedup and the settings call) is the root's side and matches no prefix; the root's integration
	// tests keep their files' names.
	// The rest of step 5 (the gate, the batch, the signals, the dedup, the duplicates, the queue and the review
	// delivery) stays in the root.
	{"assistant", "assistant/task/supervision", []string{"supervise_digest_policy"}, nil},
	// Smart Categories (#7891, #21001; step 8 of the move plan on #19908, its first PR): the to-do categories'
	// catalog, the rules that file a to-do after each committed change, the opt-in model queue and the owner's
	// category routes. The component exports Todo, the to-do as its rules read it, and the root keeps its own Todo,
	// so the row lists the cluster's names. todocategories_wire.go (the Host, the signals a to-do's rules match, the
	// categories the to-do lists show and the forwarders the files of #19908's lane call) matches neither prefix; the
	// root's integration tests keep their file's name. The Personal To-dos port and the Reminders import stay in the
	// root.
	{"assistant", "assistant/todo/categories", []string{"todo_categories", "todo_category_"}, []string{
		"todoCategoryBook", "todoCategoryJob", "todoCategoryStore", "todoCategorySettings", "todoCategorySignals",
		"compileTodoCategorySettings", "todoCategoryBody", "todoCategoryOwner", "writeTodoCategoryError",
		"todoCategoryQueueLimit", "todoCategoryStoreWait", "todoCategoryTimeout", "errTodoCategoriesStale",
		"errTodoCategoriesUnavailable", "errTodoCategoryRuleGone", "errTodoCategoryUnknown"}},
	// manager.json's reader (#7891): the sections of the manager's manager.json that the hub's hello used to carry,
	// read, checked and laid over the hello, with the project review's section. main.go, service.go, bus.go, the other
	// callers and the root's tests call ownconfig.Read and ReadCommandGatePolicy directly; the root's tests that go
	// through BusHub or the Service keep ownconfig_test.go.
	{"assistant", "assistant/ownconfig", []string{"ownconfig"}, nil},
	// The transcription for extensions (#7891, #8485): an extension's own audio on the chosen contribution's replay,
	// its jobs, and the job dial the meetings and dictation use too. extensions.go keeps construction and the bus
	// request entry, the Service's fields use the component's job and transcriber types directly, and bus.go,
	// sockets.go and recording_host.go call the component; kernel/assembly supplies the Host. None matches a prefix;
	// the root's integration tests keep their file's name. The prefixes are the moved files' whole names rather than
	// "meeting_transcribe", which names no cluster of its own.
	{"assistant", "assistant/exttranscribe", []string{"extension_transcribe", "meeting_transcribe_ext",
		"meeting_transcribe_job"}, nil},
	// The workout uploads (#7891): the phone's report of a finished workout, its checks, the report task in the Health
	// space with its receipt, and the strength report's prompt assembled when the task runs. health.go makes the
	// component and kernel/assembly supplies its Host and registers RoutesOn while Health is enabled; neither adds a
	// root workouts_ file. health_layer.go (the Health module's adapter) stays in the root; the root's integration tests
	// keep their file's name.
	{"assistant", "assistant/workouts", []string{"workouts"}, nil},
	// The secret cards (#7891): the password card, whose commands the target computer's node runs with the password the
	// user typed, and the 1Password store's one approved write of sealed fields. secret_handoff.go keeps construction,
	// the tool entries, the password card's wait the root's tests shorten and the environment refusal;
	// fleet_sessions.go keeps the session-ledger check, and kernel/assembly supplies the Host. None matches a prefix;
	// the root's integration tests keep their files' names, and secret_fill.go and secret_handoff.go (the hand-off
	// types) stay in the root.
	{"assistant", "assistant/secrets", []string{"secret_store", "secret_run"}, nil},
	// The built-in manager's own database (#7891): where it runs, the provisioning of its database, the one move of its
	// data with the free-space check, the share a manager on the hub's database holds, drop-shared-tables' drop, and
	// search-reindex's work (where the built-in manager runs now, making nothing, and emptying a manager's chat search
	// index), a leaf package with no Host that main.go and owndb_wire.go call. owndb_wire.go (the commands of
	// drop-shared-tables and search-reindex and BuiltinDatabaseURL, which read hub.json, and the forwarder
	// SearchReindex internal/manager calls) matches no prefix; the root's owndb_test.go keeps the database kit its tests
	// share.
	{"assistant", "assistant/owndb", []string{"owndb.go", "drop_shared", "freespace_", "search_reindex"}, nil},
	// The manager's deep-health report (#7891, #18578, #18792): the pool telemetry, aged idle-in-tx, lock waits and the
	// control pool's SELECT 1 that assistant.health_deep answers, beside the pools dbpools configures, a leaf with no
	// Host that bus.go calls.
	{"assistant", "assistant/dbpools", []string{"health_deep"}, nil},
	// The calls going on now on the owner's devices (#7891, #21320): the registry, its routes, the review meeting's call
	// the urgent calls register and the sweep. livecalls_wire.go (the accessor whose routes service.go binds, the Host
	// with the apps' live_calls message, the alias of the registry the Service keeps, and the forwarder the
	// urgent-call review callback in urgent_call_rules.go calls) matches no prefix; the root's integration tests keep
	// their file's name.
	{"assistant", "assistant/livecalls", []string{"live_calls"}, nil},
	// The saved places (#7891, #1598): the places the user names with their coordinates and reminder radius, the routes
	// the app keeps them with and the list_places and save_place tools. savedplaces_wire.go (the accessor whose routes
	// service.go binds, the Host, the alias of the book the Service keeps and the forwarders tools.go calls) matches no
	// prefix; the root's integration tests keep their file's name.
	{"assistant", "assistant/savedplaces", []string{"places"}, nil},
	// An existing Lark /agent conversation following its purpose's model (#7891): the purpose's binding applied to a
	// new input on the same execution, or one automatic switch onto the purpose's launcher queued in the conversation
	// switch book. origins.go keeps the two origin reads, logical_switch.go keeps construction and the logical-engine
	// adaptation, and logical_calls.go keeps the inherited-model key; kernel/assembly supplies the Host. None matches
	// a prefix; the root's models_lark_agent_existing_test.go is a test, which this check does not read.
	{"assistant", "assistant/larkagentmodel", []string{"models_lark_agent_existing"}, nil},
	// The Orca chat default (#7891, #17650): a person's New Agent start that keeps New Agent's default sent to the
	// computer's Orca chat launcher, and default_opens on New Agent's launchers route, in the models component beside
	// the launchers it reads. service.go keeps the OrcaChats interface, kernel/assembly/models.go carries the
	// devices' switch as the Host's OrcaChatStarts, and agents_start.go calls RouteOrcaChat directly. None matches a
	// prefix; the root's integration tests keep their file's name.
	{"assistant", "assistant/models", []string{"orca_chat_default"}, nil},
	// The start routes (#7891): GET /api/v1/assistant/worker-presets (the Agent presets a computer can start, which
	// agent_presets.go reads through MachinePresets) and a launcher's start options, in the models component
	// beside the launchers and tiers they read. Nothing of them stays in the root but the two registrations in New.
	{"assistant", "assistant/models", []string{"start_preset_routes", "session_start_options"}, nil},
	// The Agent presets Agents read before they start one (#7891, #14672): dispatch_read's overview of the presets each
	// computer can start, a2a_sessions' computers and where an a2a_send launch's card says it goes, in the models
	// component beside MachinePresets and the launch catalog they read. agent_presets.go moved whole (dispatchRetry,
	// the a2a store's read, went to a2a.go first); the root's agent_presets_test.go and agent_presets_rows_test.go keep
	// their names (the check does not read tests). The row lists the top-level names that left without a forwarder or
	// an alias: a2a_tools.go keeps the a2aComputer alias, dispatch.go calls PresetsOn and models.WritePresets directly,
	// and presetsOn, a2aComputers and a2aLaunchWhere were Service methods, which the check does not read.
	{"assistant", "assistant/models", []string{"agent_presets"}, []string{"presetsWait", "computerPresets"}},
	// The shared web font choices (#7891, #14476): GET and PUT /api/v1/settings/web-fonts with the two settings they
	// keep and the check of a choice, a leaf with no Host that New binds on s.handle and the store. The row lists the
	// root's old names rather than none: the root declares Routes and Store (its aliases of assistantwire.Routes and
	// platform.Store), which the package exports too. readWebFonts and webFontRoutes were Service methods, which the
	// check does not read: listed, they keep out a function of either name.
	{"assistant", "assistant/webfonts", []string{"web_fonts"}, []string{"webSansKey", "webMonoKey", "webFontChoice",
		"webFonts", "webFontPreset", "readWebFonts", "webFontRoutes"}},
	// The machine resources read (#7891, #29570): GET /api/v1/assistant/machine-resources, a leaf shaped like
	// admissionapi whose one-method Host (the root's machines_list.go, which keeps the snapshots) hands over wire values
	// only; service.go's New binds it with the Service as that Host. The row lists no names: the package exports Host
	// and RegisterRoutes, which the root does not declare, and roleScoped stays the root's (handler.go).
	{"assistant", "assistant/machineresources", []string{"machine_resources_routes"}, nil},
	// The remote image route (#7891, #9473): GET /api/v1/remote-image and manager.json's remote_images.doh, a leaf with
	// no Host beside the library internal/remoteimage. service.go's New binds the route and gives the fetcher the
	// package's DoH itself, through no root forwarder.
	// The row lists the set's own top-level names, which the package keeps unexported, rather than none: the root
	// declares Routes (its alias of assistantwire.Routes), which the package exports too.
	{"assistant", "assistant/remoteimagehttp", []string{"remote_image"}, []string{"queryURL", "writeRemoteImage",
		"writeRemoteImageError"}},
	// The shared resources (#7891, #13110): the lease queue on resource_leases, the mirror of the external runner's
	// queue, the routes under /api/v1/resources, the resource_* tools and the refresh loop, a component on
	// platform.Base. The root keeps the file's name, resource_queue.go, for its side (the accessor, the Host adapter and
	// the forwarders under the old names), so the row has no prefix. It lists the set's own top-level names that left;
	// the rest were Service methods, which the check does not read, or names the root keeps as forwarders.
	{"assistant", "assistant/sharedresources", nil, []string{"resourceDB", "resourceParams"}},
	// The BotMux Owner Union ID (#7891): its read and save, the hand-over to the nodes and the suggestions' route, a
	// component on platform.Base whose accessor and Host adapter are in agents_display.go, beside those of the display
	// settings the id is kept with (assistant/agentprefs, the next row). The row lists the set's own top-level names,
	// which the package keeps unexported (the refusal is its ErrUnionID); the rest were Service methods, which the check
	// does not read.
	{"assistant", "assistant/botmuxowner", []string{"agents_botmux_owner"}, []string{"agentsBotmuxOwnerKey",
		"errBotmuxOwnerUnionID", "botmuxOwnerPush", "botmuxOwnerCandidate", "botmuxOwnerCandidates",
		"botmuxOwnerCandidatesWait", "botmuxOwnerCandidatesMax"}},
	// The Agents display settings (#7891): GET and PUT /api/v1/agents/display-settings, the herdr tab name choice and
	// the cached quiet mode for Agent-introduced Unread, with the fleet book's sub-book of the hub's pins and
	// deleted-session notes, a component on platform.Base that the fleet book holds in one field. The root keeps
	// agents_display.go for its side (the accessor, the Host adapter, the forwarders under the old names and the BotMux
	// Owner Union ID's wire), so the row lists the moved files by their whole names: agents_display_settings.go is the
	// settings' part of agents_display.go under the component's name for it. It lists the set's own top-level names
	// that left, which the package keeps unexported (the answer's record is assistantwire.AgentsDisplay); the rest
	// were Service methods, which the check does not read.
	{"assistant", "assistant/agentprefs", []string{"agents_display_settings.go", "fleet_deleted.go", "fleet_pins.go"},
		[]string{"agentsShowBotmuxKey", "agentsUseHerdrTabNameKey", "agentsSortByActivityKey", "agentsShowFilterKey",
			"agentsKeepSeenUnreadKey", "agentsGroupingKey", "agentsSortKey", "agentsRowStyleKey",
			"agentsHideAgentIntroducedUnreadKey", "agentsDisplay", "readAgentsListView", "hideAgentIntroSharedTTL",
			"hubDeletedEqual"}},
	// The question rail's read marks (#7891, #13021): GET and POST /api/v1/sessions/{mid}/{sid}/question-reads, a
	// component on platform.Base. kernel/assembly supplies the Host and registers the routes; the question cancel's
	// root callers use cardanswer.ErrInvalidQuestionCancel directly. The row has no prefix because the root's test file
	// keeps its name. It lists the set's own top-level names that left, which the package keeps unexported; the rest
	// were Service methods, which the check does not read.
	{"assistant", "assistant/questionreads", nil, []string{"questionReadsPerPost", "questionReadMaxLen",
		"questionReadStore", "errNoQuestionReads", "validQuestionReads"}},
	// The missing reply recovery (#7891): an Assistant conversation whose turn settled with no written answer is asked
	// once to answer again, or gets a notice; a component on platform.Base. The root keeps the file's name,
	// missing_reply.go, for its side (the ledger key of a first message, the accessor, the Host adapter and the
	// forwarders under the old names), so the row has no prefix. It lists the set's own top-level names that left;
	// the rest were Service methods, which the check does not read.
	{"assistant", "assistant/missingreply", nil, []string{"replyInputPrefix", "replyInput", "replyInputStore",
		"missingReplyExchange", "missingFinalReply", "missingReplyStopped"}},
	// The dictation socket (#7891): GET /api/v1/assistant/dictation, the WebSocket an app dictates over, with its frames,
	// limits, stop's wait and two sessions at a time, a component whose accessor and Host adapter are in sockets.go,
	// beside the route table that serves it. The root's dictation_socket_test.go keeps its name (the check does not
	// read tests), and dictation_settings.go matches no prefix. The row lists the set's own top-level names, which the
	// package keeps unexported; the handler was a Service method, which the check does not read.
	{"assistant", "assistant/dictationsocket", []string{"dictation_socket"}, []string{"dictationFrameLimit",
		"dictationAudioLimit", "dictationStopWait", "dictationMessage", "dictationCode", "dictationWrite"}},
	// The MCP wait reporter (#7891): the per-call reporter of an mcp.call that asked for wait updates and the registry
	// of the live calls, a library with no Host. The root keeps the file's name, mcp_wait.go, for its side (the
	// devices' Notify, the Service's methods mcpWaitContext, mcpWaitElicitContext and endMCPWait, and the forwarders
	// under the old names), so the row has no prefix. It lists the set's own top-level names that left, which the
	// package keeps unexported; the rest were Service methods, which the check does not read, or names the root keeps
	// as forwarders.
	{"assistant", "assistant/mcpwaitreport", nil, []string{"mcpWaitEntry", "mcpWaitReporter", "mcpWaitContextKey",
		"mcpWaitFrom", "withMCPWaitReporter", "pushMCPWait"}},
	// The side chats (#7891): POST .../conversations/{id}/aside and .../aside/promote, the opening, its refusals and
	// the side's title, a component whose accessor and Host adapter are in aside_policy.go, beside the side chats'
	// authority, which stays (so the prefixes are aside.go itself and aside_promote, neither of which aside_policy.go
	// matches; the root's tests keep their names, which the check does not read). The row lists the set's own top-level
	// names that left (of them the package exports only DeviceAssistantAsideLink); the root keeps DeviceAssistantAside
	// as a forwarder, and the rest were Service methods, which the check does not read.
	{"assistant", "assistant/aside", []string{"aside.go", "aside_promote"}, []string{"DeviceAssistantAsideLink",
		"asideTextCap", "asideTitleCap", "asideRequest", "asideResult", "asideNodeResult", "asideError", "asideRefused",
		"asideTitle"}},
	// The auth relay (#7891): the extensions are asked to complete an authorization link an Agent stopped at, once the
	// link's source checks out; a component on platform.Base whose accessor and Host adapter are in agents_work.go,
	// beside the triage's texts and turn rule. The root's agents_auth_relay_test.go keeps its name (the check does not
	// read tests). The row lists the set's own top-level names, which the package keeps unexported but the extensions'
	// interface (its Relayer); the rest were Service methods, which the check does not read.
	{"assistant", "assistant/authrelay", []string{"agents_auth_relay"}, []string{"authRelayer", "authRelayWait",
		"relayNotOwnMachine", "relayUnknownSession", "relayNotInSession", "memberKind", "commandPrinted", "commandTool",
		"containsWhole", "relayWhy"}},
	// Built-in GitLab (#7891, #11584): the code host of a task's merge request on gitlab.com and on the instances
	// manager.json names, and the reader of manager.json's repository sections, a leaf with no Host. The root keeps
	// code_host.go (which "code_host_gitlab" does not match) and its tests, which the check does not read. The row
	// lists the file's top-level names as it left (readRepositoryConfig and gitlabHostFor were Service methods until
	// the move's preparation), but errGitLabTokenUnreadable, which the root keeps as a forwarder.
	{"assistant", "assistant/gitlabhost", []string{"code_host_gitlab"}, []string{"repositoryManagerConfig",
		"gitlabInstance", "errRepositoryConfig", "gitlabReviewFunc", "readRepositoryConfig", "gitlabHostFor", "gitlabHost"}},
	// The tool node bounds (#7891, #13196): a model's tool call is marked on its context, and the node calls it makes
	// are bounded per method unless its own code chose a deadline; a call that ran out of its bound ends in an error
	// that names the computer and its node's last report. A library with no Host. The root keeps the file's name,
	// tool_node_wait.go, for its side (the tests' own waits, the computer's name and its resource sample, and the
	// forwarders errNodeSilent and nodeSilentError under the old names), so the row has no prefix. It lists the root's
	// top-level names that left: toolCallKey, isToolCall, toolNodeWait and roundAge keep their names in the package,
	// asToolCall is its AsToolCall, and toolNodeContext, a function only a test called, is its Bound. The rest were
	// Service methods, which the check does not read, or names the root keeps as forwarders.
	{"assistant", "assistant/toolnodewait", nil, []string{"toolCallKey", "asToolCall", "isToolCall", "toolNodeWait",
		"toolNodeContext", "roundAge"}},
	// The inline agent wait (#7891, #10224): the loop agent_send, agent_start and task_plan run after a dispatch, which
	// reads the agent until its reply, a question the input raised, a failure or the deadline settles the outcome. A
	// library with no Host, beside the rules it already held. agent_wait.go moved whole and the root keeps no file of
	// that name (the Service's side is in agent_send_wake.go), so the prefix is the file's full name, which the root's
	// agent_wait_test.go does not change (the check does not read tests). The row lists the root's top-level names that
	// left: agentWaitTarget is the package's Target, and agentWaitInput and agentWaitObservation, the root's wrappers of
	// FindInput and Observe, are gone. agentWaitResult stays as an alias, agentWaitPoll and fixedWaitTarget stay, and
	// the rest were Service methods, which the check does not read.
	{"assistant", "assistant/agentwait", []string{"agent_wait.go"}, []string{"agentWaitTarget", "agentWaitInput",
		"agentWaitObservation"}},
	// The attachments (#7891, #2437): which paths the assistant may hand an agent as the user's attachments, and the
	// hand-off itself, a component on platform.Base whose accessor, Host adapter and forwarders are in
	// file_transfer.go. The root's attachments_*test.go files keep their names (the check does not read tests). The row
	// lists the set's own top-level names that left, which the package keeps unexported (it exports Handed, which the
	// root does not declare, and the root's handedAttachments, cleanAttachments, withAttachments and
	// sanitizeAttachmentName are forwarders); the rest were Service methods, which the check does not read.
	{"assistant", "assistant/attachments", []string{"attachments"}, []string{"attachmentsMost", "attachmentMostBytes",
		"appUploadName", "textPath", "isHomeAttachmentPath", "hasUnsafeAttachmentPath", "attachmentRules",
		"attachmentPathSlashes", "isPathLeftBoundary", "isPathRightDelim", "isPathRightBoundary", "saidContainsPath",
		"replaceAttachmentPaths", "isPicturePath"}},
	// The skill import (#7891): a skill ZIP previewed, installed, cancelled, undone or looked up on the assistant's
	// computer, from POST /api/v1/skills/import and the MCP tool skill_import, a component on platform.Base whose
	// construction and kernel registration are in kernel/assembly; skill_mentions.go keeps the root accessor. The root's
	// skills_import*_test.go and skill_import_tool_test.go keep their names (the check does not read tests). The row
	// lists the set's own top-level names that left, which the package keeps unexported (hooks.go gives the root's tool
	// test the arguments and the answer under other names); the rest were Service methods, which the check does not
	// read.
	{"assistant", "assistant/skillimport", []string{"skills_import", "skill_import_tool"}, []string{"skillImportInput",
		"skillImportOutput", "skillImportTarget", "validSkillImport", "cleanSkillImportError", "writeSkillImportError",
		"skillImportArguments", "skillImportToolError"}},
	// The machine handoff (#7891): POST /api/v1/assistant/machine-handoffs and the loop that moves the owner's agents to
	// another computer, a component whose typed ports and Host adapter are in kernel/assembly/machinehandoff.go and
	// whose root accessor and forwarders are in service.go, beside the to-do book's read
	// (machineHandoffOwnsAgent in agent_control.go) and the main conversation's reservation (ReserveMain in
	// conversation/mainchat).
	// The prefix is the moved file's full name, so the root's machine_*.go files stay out of it. The row lists the set's
	// own top-level names that left, which the package keeps unexported (it exports Store, which the root declares as
	// its alias of platform.Store, and machineHandoffStore is the root's alias of it); the rest were Service methods,
	// which the check does not read.
	{"assistant", "assistant/machinehandoff", []string{"machine_handoff.go"}, []string{"machineHandoffMaxAgents",
		"machineHandoffWait", "machineHandoffAttempt", "machineHandoffRequestIDPattern", "validMachineHandoff",
		"sameMachineHandoff", "countMachineHandoff", "finishMachineHandoffItem"}},
	// The agents switch (#7891, #5973, #6008): agent_switch and agents_switch, which move Claude Code agents to another
	// launcher, and the queue of the busy ones, a component whose Host names what it uses. agents_switch.go moved whole;
	// the root keeps the name agent_switch.go, which the cross-client tracking spec cites, for its side (switchQueue, the
	// Service field's type, now an alias of the component's Queue; the accessor; the Host adapter; the forwarders; and
	// switchStopped, which root files outside the switch read), so the prefix is the moved file's full name and the
	// root's agents_switch_test.go stays. The row lists the set's own top-level names that left, which the package keeps
	// unexported; the rest were Service methods, which the check does not read.
	{"assistant", "assistant/agentswitch", []string{"agents_switch.go"}, []string{"switchQueueKey", "switchQueueMaxAge",
		"switchRetryAfter", "switchParallel", "switchContinued", "switchDone", "switchOnResume", "switchQueued",
		"switchRefused", "agentsSwitchArgs", "switchItem", "limitStopped", "switchWaits", "switchBusy", "switchReport",
		"queuedSwitch", "switchKey", "agentSwitchWait", "agentSwitchArgs", "switchTarget", "errOnLauncherAlready",
		"switchUnsupported"}},
	// The usage-limit waits (#31033): when a subscription's usage limit resets, whether a session waits it out or is
	// taken up after it, when the manager continues, and a failed scheduled run's provider recovery time. usage_limit.go
	// moved whole; the root reads the names it calls through aliases under their old names (fleet.go), so the row lists
	// only the two names that left without one.
	{"assistant", "assistant/limitwait", []string{"usage_limit"}, []string{"usageLimitTurnText", "maxScheduledRecoveryHorizon"}},
	// The Integrations v2 settings compatibility (#31033): integrations_compat.go moved whole and its three callers name
	// the package; the root's route test integrations_compat_test.go stays.
	{"assistant", "assistant/integrationscompat", []string{"integrations_compat"}, []string{"integrationsV2CompatibilityValue",
		"acceptIntegrationsV2Write", "channelExpectedRevision"}},
	// The computers' repository adapters (#7891): the cache of each computer's adapter inventory, the providers it lists
	// and the routing of an adapter call to a computer, a leaf with no Host. The root keeps node_repo_adapters.go for the
	// Service's side (the field type nodeRepoInventoryCache as an alias, the struct the registry holds and its
	// forwarders, the task's computer on the context), so the row has no prefix. It lists the root's top-level names
	// that left under their names; the rest were methods, which the check does not read.
	{"assistant", "assistant/nodeadapters", nil, []string{"nodeRepoInventory", "nodeRepoRegistration", "nodeRepoInventoryTTL",
		"nodeRepoInventoryTimeout"}},
	// The answered record's rules (#7891): a card's items and their limits, and the whole body (cardanswer.FeedBody).
	// The root keeps answered.go (taskAnswered appends the body), so the row has no file prefix; its answeredBody and
	// answeredItem are aliases of assistantwire's FeedAnsweredBody and FeedAnsweredItem, so the row lists only the names
	// that left without one.
	{"assistant", "assistant/cardanswer", nil, []string{"answeredItems", "questionAnswers", "countAnswered", "fitAnswered",
		"answeredTextMax", "answeredTotalMax", "answeredItemsMax"}},
	// Quick capture (#7891, #13502), moved in two steps under tracking #35361. It first left the root whole for
	// assistant/captures, then PR-C3 split that package: the Core READ plane (the GET list projection and
	// BriefLines) stays in assistant/captures, while the WRITE route and the sort/tag/file/push loop moved on into
	// the optional built-in module modules/captures behind internal/captureshost. The root's capture_sort.go stays as
	// the thin seam wiring and the captureSeam adapter and declares none of the locked names. The prefixes are the
	// two files that first left the root whole, by their full names, which capture_sort.go and the root's
	// captures_test.go do not match (the check does not read tests). The row lists the top-level names that left the
	// root across the move (the read names stay unexported in assistant/captures, the write-engine names now live in
	// modules/captures); the rest were Service methods, which the check does not read. No second row locks the
	// assistant/captures -> modules/captures hop: the two packages share the Host/Track/New names across import paths,
	// and that split is held by the layer/import and module-classification guards instead.
	{"assistant", "assistant/captures", []string{"captures.go", "capture_brief.go"}, []string{"captureStore",
		"captureTextMax", "captureURLMax", "captureBodyMax", "captureListMax", "captureClientID", "captureSources",
		"captureKinds", "captureStatuses", "captureStrings", "captureCats", "wireCapture", "captureNoteMax",
		"captureSortTimeout", "captureFileTimeout", "captureAutoFile", "captureMaxAttempts", "captureWorkers",
		"captureBatch", "capturePoll", "captureTitleMax", "captureActions", "captureSortInput", "captureSpace",
		"captureSortAnswer", "captureNote", "sortCaptureWith", "captureSortOf", "errNoTrackInbox", "captureFileName",
		"captureFileContent", "captureLine", "captureBriefRows"}},
	// The attention mode (#7891, #13503): the mode the user sets for a while, its cache and end, the mode the profile
	// reports, whether immersive mode lets a task's question wait, and its routes, a component whose Host embeds
	// platform.Routes. The root keeps the file's name, attention.go, for its side (attentionClock, the Service field's
	// type, now an alias of the component's Clock; the accessor; the Host adapter; and the forwarders under the old
	// names), so the row has no prefix: attention_preferences.go and attentionmetrics are other things. It lists the
	// set's own top-level names that left, which the package keeps unexported; the rest were Service methods, which
	// the check does not read.
	{"assistant", "assistant/attentionmode", nil, []string{"attentionSettingsKey", "attentionCacheTTL", "attentionIdle",
		"attentionFieldMax", "newAttention", "questionInFocus", "errAttentionStore", "attentionErr", "writeAttention"}},
	// The native archive (#7891, #88): the tool's own archive of a session that follows Persona's, its records, retries
	// and refusals, a component whose Host names what it uses. The root keeps the file's name, agent_archive_native.go,
	// for its side (agentNativeBook, the Service field's type, now an alias of the component's Book; the node's methods
	// and the states under their old names; the accessor; the Host adapter; and the forwarders), so the row has no
	// prefix: agent_archives.go, agent_archive_*.go and their tests are other things. It lists the set's own top-level
	// names that left, which the package keeps unexported; the rest were Service methods, which the check does not read.
	{"assistant", "assistant/nativearchive", nil, []string{"agentNativeArchivesKey", "nativeArchiveIdentityConflict",
		"nativeArchiveCallTimeout", "nativeArchiveAwait", "nativeArchiveRetry", "nativeArchiveRetryMost", "agentNativeArchive",
		"nativeArchiveRefusal", "nativeArchiveBackoff"}},
	// The weekly setup block's tier line (#7891, #5805): the tier below the background supervisor's model, what its
	// provider calls a model, what the supervisor's purpose runs on and the count of its settled and reopened
	// acceptances joined the availability component (scripts/assistant_extract/setuptier.map). The root keeps the
	// file's name, setup_suggest_tier.go, for its side (the line's number and the two thresholds as aliases), so the
	// row has no prefix. It lists the root's top-level names that left; setupTierOf was a Service method, which the
	// check does not read.
	{"assistant", "assistant/availability", nil, []string{"tierBelow", "tierModelName", "supervisorTier", "setupTierCount"}},
	// The extension memory read (#7891): what an extension granted assistant.memory.read reads of the assistant's
	// memory, a component that holds no state. The root keeps the file's name, memory_rpc.go, for its side (the
	// accessor, the Host adapter, the forwarder extensionMemory, and memorySpaces, memoryCallError and
	// errMemoryMachineOffline, which stay), so the row has no prefix: memory_*.go are other things. It lists the set's
	// own top-level names that left, which the package keeps unexported; the rest were Service methods, which the check
	// does not read.
	{"assistant", "assistant/memoryread", nil, []string{"memoryIndexFile", "memoryFileWire", "cutUTF8",
		"memoryFrontmatter", "unquoteYAML"}},
	// The fleet's memo of what sessions ask (#7891): what closeout.AskOf found in each session's last words while they
	// stay the same, by machine, and the reader of one decorated list with its rounds (fleetstate.Asks, AsksReader).
	// The root keeps fleet_asks.go for its side (asksMemo, the fleet field's type, and askReader, under their names),
	// so the row has no prefix. It lists the top-level names that left; the rest were methods, which the check does not
	// read.
	{"assistant", "assistant/fleetstate", nil, []string{"askBook", "askRow"}},
	// The cards' history (#7891): GET /api/v1/interactions/history and what an extension's token is shown of the
	// cards, in the feed component beside the scope that reads the same spaces and conversations.
	// interaction_history.go moved whole and no root file keeps its stem (the root's interaction_history_test.go
	// keeps its name; the check does not read tests). The row lists the top-level names that left; the rest were
	// Service methods, which the check does not read (interruptions.go keeps serveInteractionHistory as a forwarder).
	{"assistant", "assistant/feed", []string{"interaction_history"}, []string{"historyRecord", "historyTime",
		"reanswerable"}},
	// The secret fill (#7891, #20352): whether a computer can take a fill of secrets into a page or an app now, why its
	// node cannot take a secret, machines_list's secret_fill fact and the fill's card or Always rules, a component that
	// holds no state. The root keeps the file's name, secret_fill.go, for its side (the accessor, the Host adapter and
	// the forwarders SecretFillReady, ApproveSecretFill and secretNodeMissing), so the row has no prefix. Every name
	// that left was a Service method, which the check does not read, so the row lists none: the root may not declare
	// again a name the package exports.
	{"assistant", "assistant/secretfill", nil, nil},
	// The MCP tool discovery (#7891): the assistant's answer to a personad mcp tool discovery, the revision that names
	// the list and the watch for its next change, a component whose Host adapter and forwarders are in the root's
	// mcp_tools_changes.go, which stays as its side, so the row has no prefix. The set declared no top-level name the
	// root gave up (revisionDiscoveryKey stays as an alias; the rest were Service methods, which the check does not
	// read), so the row lists none, and the root may not declare a name the package exports.
	{"assistant", "assistant/mcpdiscovery", nil, nil},
	// The space close (#7891, #19120): a space's preview, confirmation and undo, a component on the Service's
	// spaceCloses book whose Host names what it uses. The root keeps the file's name, space_close.go, for its side
	// (spaceCloseBook, the Service field's type, now an alias of the component's Book; the outcomes the root's tests
	// compare under their old names; the forwarder spaceCloseRoutes; and the Host adapter), so the row has no prefix:
	// space_close_test.go and the other space_*.go files are other things. It lists the set's own top-level names that
	// left, which the package keeps unexported; the rest were Service methods, which the check does not read.
	{"assistant", "assistant/spaceclose", nil, []string{"spaceCloseTTL", "spaceCloseMaxAgents", "spaceCloseParallel",
		"spaceCloseStatusWait", "spaceCloseWorkspaceMax", "spaceCloseHerdr", "spaceCloseGone", "spaceCloseRequest",
		"spaceCloseAgent", "spaceCloseWorkspace", "spaceClosePreview", "spaceCloseDone", "spaceCloseUndone",
		"spaceClosePlan", "spaceCloseUndo", "spaceCloseError", "spaceCloseRefusal", "spaceCloseListed", "spaceCloseRunning",
		"inSpaceWorkspace", "spaceCloseBusyKey", "workspaceOutsiders", "compactSessionIDs", "spaceCloseWorkspaceFailed",
		"newSpaceCloseToken"}},
	// The tracks and track kinds API (#7891, #13472): the lists of the tracks and the kinds, a track's or a kind's
	// creation and change, a space's supervisor and a new track's rhythms, a component whose Host names what it uses.
	// track_rhythms.go left whole, so it is the row's prefix, by its full name. The root keeps tracks_api.go for its
	// side (the forwarder trackRoutes; trackTitleMax, trackRhythmCreatedBy and wireTrack under their old names;
	// trackRow and kindRow, the registry's rows as the components read them; and the Host adapter), so the row lists
	// the set's own top-level names that left, which the package keeps unexported; the rest were Service methods, which
	// the check does not read.
	{"assistant", "assistant/trackapi", []string{"track_rhythms.go"}, []string{"trackWriteStore", "trackDescriptionMax",
		"trackBodyMax", "wireKind", "checkTrackText", "decodeTrackBody", "rhythmTask"}},
	// The task files (#7891, #10511): the paths a task's Agent hands over, their copies, what each task handed over and
	// the turn's whole answer, a component on the to-do book's taskFiles field whose Host names what it uses. The root
	// keeps the file's name, task_files.go, for its side (taskFileBook, the field's type, now an alias of the
	// component's Book; taskFile, a type over the component's File; taskFilesMost; the accessor; the Host adapter; and
	// the forwarders under their old names), so the row has no prefix: task_files_test.go and the other task_*.go files
	// are other things. It lists the set's own top-level names that left, which the package keeps unexported; the rest
	// were Service methods, which the check does not read.
	{"assistant", "assistant/task/taskfiles", nil, []string{"taskFileMostBytes", "taskFilesMostBytes", "taskFileLine",
		"taskFilePath", "oldNodeUpload"}},
	// A leader's rulebooks in its context (#7891): the section a leader's context snapshot carries, which rulebooks name
	// the leader and the rules that fit a rulebook's snapshot size joined the rulebooks component
	// (scripts/assistant_extract/rulebooksleader.map). The root keeps the file's name, leader_rulebooks.go, for its
	// forwarders leaderRulebooksSectionWith and leaderRulebooksSection, so the row has no prefix. It lists the set's
	// own top-level names that left, which the package keeps unexported.
	{"assistant", "assistant/rulebooks", nil, []string{"rulebookSnapshotMaxBytes", "rulebookHardPriority",
		"rulebookForLeader", "fitRulebookSnapshot", "fitRulebookSnapshotEntries"}},
	// A track's push_cap joined the notify decision gate (#7891, #13472; the notify gate's row, above). The push levels'
	// rules are trackdispatch's; the root's track_attention.go keeps the forwarders other root files call (cappedLevel,
	// cardPush) and gave up pushLevelRank, which only the moved code read, and impliedLevel, which nothing called; the
	// row lists both.
	{"assistant", "assistant/trackdispatch", nil, []string{"pushLevelRank", "impliedLevel"}},
	// The supervision instructions (#7891; item 7 of the 24-hour notice on #19908): which role an assistant
	// conversation supervises as, the policy, role, direct launch and tone card a send, start or warm start carries,
	// and which runtime sessions take a separate policy, a component that holds no state. The root keeps the file's
	// name, supervision_instructions.go, for its side (supervisionStartup, an alias of the component's Startup; the
	// accessor; the forwarders under the names the rest of the package calls; the settings row and the Host adapter),
	// so the row has no prefix: supervision_*.go are other things. It lists the set's own top-level names that left,
	// which the package keeps unexported; the rest were Service methods, which the check does not read.
	{"assistant", "assistant/task/supervisionpolicy", nil, []string{"runtimeSessionSupportsSupervisionPolicy",
		"putDirectLeader"}},
	// The memory ledger's API (#7891): the owner's and an extension's list of the ledger's entries, the wrong mark,
	// the RPC answers, the hub's live read grant and the same-machine proof, a component on the Service's entriesDial
	// field whose Host names what it uses. The root keeps the file's name, entries.go, for its side (entriesRef, the
	// field's type; the accessor; the Host adapter; and BusHub's two ledger calls with their interfaces), so the row
	// has no prefix: the root's entries tests are other things. It lists the set's own
	// top-level names that left (entriesStore is the package's Ledger, entriesQuery stays unexported); the rest were
	// Service methods, which the check does not read.
	{"assistant", "assistant/entries", nil, []string{"entriesStore", "entriesQuery"}},
	// The kb tools (#7891): kb_search, kb_list, kb_get and kb_update, a component that holds no state. tools_apps.go
	// stays, with the interaction and inbox tools and the root's side of the kb tools (toolKB, the Host adapter and
	// kbListRank, whose Chinese label the i18n baseline counts there); the kb part left it through kbtools.go, which
	// the move's preparation split off, so that name, by its full name, is the row's prefix. It lists the set's own
	// top-level names that left, prefix and profileSkip (then outward_reader.go's); the rest were Service methods, which the
	// check does not read.
	{"assistant", "assistant/kbtools", []string{"kbtools.go"}, []string{"prefix", "profileSkip"}},
	// The memory ledger's sources (#7891): the owner's answers to question cards written into the ledger as decisions,
	// with the card's to-do, project, direction and expiry and the answer's behavior event, and the entries tool
	// (decisions_query, decision_record), a component without state whose Host names what it uses.
	// entries_sources.go moved whole and the root's side is in entries.go, so the row lists the moved file by its
	// full name: entries.go and the root's entries tests stay. It lists the set's own top-level names that left
	// (the tag prefixes are the package's TodoTagPrefix and DirectionTagPrefix, which the root's entryTagTodoPrefix
	// and entryTagDirectionPrefix name); the rest were Service methods, which the check does not read.
	{"assistant", "assistant/entrysources", []string{"entries_sources.go"}, []string{"interactionTodoID",
		"entrySourceID", "cardDecisionDefaultTTL"}},
	// The automatic compaction's run (#7891, #14686): the notes of input and turn ends, the session lists, the
	// schedule, the compaction before a relay, the attempt and the idle check of the main conversation and the
	// direction leads, a component over the Service's maincompact book. The run left main_auto_compact.go for
	// autocompact.go in the move's preparation commit and moved whole, so the row's prefix is that file by its full
	// name. The root keeps main_auto_compact.go for its side, so the row lists the one top-level name of the set that
	// left, maincompact's Host adapter; the rest were Service methods, which the check does not read.
	{"assistant", "assistant/autocompact", []string{"autocompact.go"}, []string{"mainAutoCompactHost"}},
	// The extension trust's routes (#7891, #13246): the extensions' trust and category grants, the owners the profile
	// carries, kept between writes, the forget of a removed extension's trust and a conversation's category routes, a
	// component on the Service's extOwners cache whose Host names what it uses. They left extension_trust.go through
	// extension_trust_routes.go, which the move's preparation split off, so that name, by its full name, is the row's
	// prefix: the root keeps extension_trust.go for the read gate and its side of the move (extensionTrustStore and
	// extensionOwnerCache under their old names, aliases of the component's Store and OwnerCache; the accessor; the
	// forwarders; the Host adapter). It lists the set's own top-level name that left, extensionTrustView; the rest were
	// Service methods, which the check does not read.
	{"assistant", "assistant/infoaccess", []string{"extension_trust_routes.go"}, []string{"extensionTrustView"}},
	// The information-use rules (#7891, docs/assistant/health.md "Using information by scene"): the scenes, the
	// rules, what the rules know of a piece of information and the assistant's own rule for each scene, with a
	// track's rules on top, a library with no Host. usage.go moved whole and the root keeps no file of that name (its
	// aliases and usage wiring live in track_kinds.go and extensionGrant in extension_trust.go), so the prefix is the
	// file's full name; the root's usage_test.go keeps its name (the check does not read tests). The row lists the root's top-level name that left, tightened: the root keeps the
	// others under their names, as aliases (scene, usageRule, infoUse, the scenes and the rules), the list scenes and
	// the forwarders usage and baseUsage, and extensionGrant, which only carries a sceneuse.Grant. The space policy
	// followed (#42495): its type, the strictest one and the function that sums it up have no other form in the root.
	{"assistant", "assistant/sceneuse", []string{"usage.go"}, []string{"tightened", "TrackPolicy", "strictPolicy", "policyOf"}},
	// The approval terminal wording and restart-invalidation rules (#34788, Lane A): the result/question/continuation
	// sentence builders, the recovered terminal-status mapping, the restart-notification predicate, the secret-safe
	// interaction summary, clarification question validation and the drafted-age notice moved to cardpolicy's
	// approval_result.go. The root keeps one-line forwarders under the old names (approvalResultText,
	// safeInteractionSummary, validateClarifyQuestion and the rest) so journal/resolve/detached call sites and the
	// root white-box tests stay untouched; the root files themselves stay, so there is no file prefix. The row lists
	// the names the rules export in cardpolicy: the root must not redeclare those exact rule names.
	{"assistant", "assistant/cardpolicy", nil, []string{
		"InvalidationsSummaryRunes", "InvalidationsLabelRunes", "ClarifyQuestionRunes", "DraftAgeAfter",
		"ApprovalResultText", "ApprovalResultTextWithSummary", "QuestionInvalidationText", "ConsumedContinuationText",
		"RecoveredTerminalStatus", "RestartInvalidationNotified", "SafeInteractionSummary",
		"ValidateClarifyQuestion", "DraftAgeNotice", "ApplyStalenessNotice",
		"WaitingResolution", "DetachedContinuationText",
	}},
	// The clean Inbox soft-match equivalence/strength rules and their normalization helpers
	// (#34788, Lane I1) first moved into inboxcontext; Lane I2 converged both soft_match
	// files into the existing read-only snapshot library inboxread. The root keeps lowercase
	// one-line forwarders (softNormalize, softPhrase, softSharedURL, softDistinct,
	// softGroupPhrase, softStrong, softEquivalent, softPlace) so call sites and root
	// white-box/integration tests stay untouched; inbox_soft_match.go remains and matches no
	// file prefix. SoftItem/SoftMessage carry only unexported fields plus constructors. The
	// row lists the exported names that left under the old root spellings.
	{"assistant", "assistant/inboxread", nil, []string{
		"SoftNormalize", "SoftPhrase", "SoftURLs", "SoftSharedURL", "SoftDistinct", "SoftGroupPhrase",
		"SoftMessage", "NewSoftMessage", "SoftItem", "NewSoftItem",
		"SoftPlace", "SoftStrong", "SoftEquivalent",
	}},
	// The legacy Task-2 reply-policy schema validation/route table and the compiled-policy
	// JSON/compile helpers (#34788, Lane I1) first moved into inboxcontext; Lane I2 converged
	// reply_policy_legacy.go and reply_policy_json.go into the existing pure send-classification
	// library inboxsend. The root keeps lowercase forwarders (legacyReplyPolicyConfig,
	// replyPolicyConfigOf, validReplyRoute, validReplyPolicyConfig, strictReplyPolicyCategory,
	// strictReplyPolicyClassifierOutput, compileReplyPolicy and replyRoute's legacy branch) so
	// call sites and root white-box/integration tests stay untouched; inbox_reply_policy.go
	// remains and matches no file prefix. The root's historical ReplyRoute* constants stay as
	// the wire-value aliases and are not in the list.
	{"assistant", "assistant/inboxsend", nil, []string{
		"LegacyReplyRouteOwnerDraft", "LegacyReplyRouteBot", "LegacyReplyRouteOwnerOnly", "LegacyReplyRouteNoReply",
		"LegacyReplyPolicyCategories", "ForcedLegacyReplyRoutes",
		"ReplyPolicyConfigOf", "IsLegacyReplyPolicyConfig",
		"ValidLegacyReplyRoute", "ValidLegacyReplyPolicyConfig", "LegacyReplyRouteFor",
		"ValidReplyPolicyRoute", "ReplyPolicySourceUnion", "CompileReplyPolicyFields",
		"StrictReplyPolicyCategory", "StrictReplyPolicyClassifierOutput",
	}},
	// Pure PR review/comment classification and the no-wake marker (#34788, #35104) moved from
	// inboxcontext into the existing Inbox response/projection library inboxview in Lane I2.
	// pr_feedback.go calls the exported entry points directly; the root declares none of these
	// names, so this row locks the cluster against redeclaration at the assistant root.
	{"assistant", "assistant/inboxview", nil, []string{
		"CommentedReviewLooksInformational", "NormalizedFeedbackLine",
		"FeedbackReportsFailure", "FeedbackLineReportsFailure", "ReviewNoWakeRe",
	}},
	// The uploaded-look package projection (#34788, Lane H1): the pure image/metadata projection that turns validated
	// upload frames into the persona package file set (avatar PNGs, .edit APNG masters, per-state dot frames and the
	// persona.json manifest) moved to hub/lookupload, a library with no Host. look_uploads.go stays in the root for the
	// routes, request validation, refusals and filesystem orchestration, and calls the package through its exported
	// BuildFiles/Render* /MarshalManifest entry points. The row has no file prefix because that file remains; it lists
	// the top-level names that left under their old names. Lane H8 then converged the stateless validation, base64
	// decoding, error mapping, manifest classification and the upload/patch pure planning and frame/color merge into
	// the same package (Refusal/NewRefusal, Names/Text/ParseColorChoice/DecodeBase64/DecodeAndNormalize/MediaErr,
	// IsUploadedManifest, PlanUpload/PreparePatch/PatchPlan.Build); the root keeps the HTTP DTOs, locks, byte reads,
	// disk swaps and broadcasts, plus the lookUploadMaxLooks alias the root test range uses.
	{"hub", "hub/lookupload", nil, []string{
		"lookUploadKind", "lookUploadDotSide", "lookUploadSuper", "lookUploadEditDir",
		"lookUploadSizes", "lookUploadAccent", "lookUploadNeedsYou", "lookUploadDim", "lookUploadZ", "lookUploadWhite",
		"lookUploadSourceColor", "lookUploadSourceState", "lookUploadSource", "lookDotStateManifest",
		"uploadedLookManifest", "ownStateInput", "canvas",
		"buildUploadedLookFiles", "addAvatarFiles", "encodeEditFrames", "renderAutoDotState", "renderOwnDotState",
		"renderDotFrames", "marshalUploadedLookManifest", "scaled", "encodePNG", "lookUploadDot", "withAlpha",
		"grayOut", "inRoundRect", "segmentDist",
		// Lane H8: the stateless request/error/manifest rules and the upload/patch planning names that left the root.
		"lookUploadError", "lookUploadRefusal", "lookUploadNames", "lookUploadText", "parseLookColorChoice",
		"decodeLookBase64", "decodeAndNormalizeLook", "mapLookMediaErr", "isUploadedManifest",
		"lookUploadMaxImage", "lookUploadMaxTotalImages", "lookUploadMinSide", "lookUploadMaxName",
		"lookUploadMaxSub", "lookUploadMaxPixels",
	}},
	// The isolated preview-origin pure rules (#34788, Lane H2/H2b): target-path validation,
	// frame-ancestors CSP build/strip, outbound credential/cookie stripping, response framing,
	// WebSocket/HTML predicates, the master-token hash, the AES-GCM session envelope, the
	// Host/Origin/DNS canonicalizers and the session-cookie constructor moved to
	// hub/previeworigin, a library with no Host. config_preview.go keeps one-line forwarders for
	// the canonicalizers still called by the public/sandbox/artifact/pairing config surfaces (those
	// lowercase names therefore stay declared and are not locked); the preview-only
	// previewHostLabel and setPreviewSessionCookie have no root caller left and are locked out. The
	// wire path and cookie name remain as root aliases, so they are not in the locked name list.
	// The row lists the top-level names that left under their old names.
	//
	// H33 (#34788, follow-up to #41552) then sank the stateful wildcard-origin runtime and its
	// HTTP/WebSocket proxy tunnel into runtime.go: the code/device/session/grant/dial/stream state
	// types and the session/code/dial/cache tuning constants left the root (the runtime is the
	// unexported origin* structs behind the exported Origin* aliases, so the old names below lock
	// against redeclaration). preview_origin.go keeps only the four wire constants, the
	// previewOriginState now/dialTimeout seam, the Hub-bound OriginDeps adapters, originMachine and
	// the thin *Hub forwarders; receiver methods are not top-level names and the retained constants
	// are intentionally absent from the list.
	{"hub", "hub/previeworigin", nil, []string{
		"previewMasterHash", "previewCSPFrameAncestors", "cleanPreviewPath", "isWebSocketUpgrade",
		"previewStrippedCookies", "stripPreviewOutboundCredentials", "applyPreviewResponseHeaders",
		"stripCSPFrameAncestors", "wantsPreviewHTML",
		"previewHostLabel", "setPreviewSessionCookie",
		// H33 runtime, session and proxy-tunnel names that left the hub root under their old names.
		"previewCode", "previewDeviceEntry", "previewSession", "previewGrantResponse",
		"previewDialError", "previewStreamConn",
		"previewSessionTTL", "previewCodeLimit", "previewDialTimeout",
		"previewDeviceCacheTTL", "previewSessionVersion",
	}},
	// The relay quote text rules (#34788, Lane C1): the whitespace-folded byte-preserving excerpt matcher and the
	// quote-carried send-result wording moved from relay_quote.go to relayfold/quote.go, beside the quiet-relay fold
	// index. The root keeps lowercase forwarders (quoteExcerpt, quoteNote) so the quote resolution and the frozen
	// task-decision verification call sites stay untouched; the root must not redeclare the exported rule names.
	{"assistant", "assistant/relayfold", nil, []string{
		"QuoteExcerpt", "QuoteNote", "QuotePlaceName", "QuoteTime",
		// The relay once-id identity rules (#34788, Lane C2) moved from relay_once.go to relayfold/identity.go.
		// The root keeps the relayMsg/relayMsgID/... projections and lowercase forwarders; the exported identity
		// vocabulary must not be redeclared at the root.
		"Identity", "NewIdentity", "MessageID", "LegacyMessageID", "SameLegacyContinuation", "MessageIDText",
	}},
	// The A2A JSON-RPC admission/error rules (#34788, Lane C2) moved from a2a_http.go to relaypriority/a2a_rpc.go,
	// beside the package's other stateless A2A helpers. The root keeps the a2aRPCError DTO, the HTTP handler and
	// lowercase aliases/forwarders; the six session sentinels stay in a2a.go and are injected as RPCErrors.
	{"assistant", "assistant/relaypriority", nil, []string{
		"ProtocolVersion", "JSONRPCVersion", "HTTPRequestAllowed", "ValidRequestID", "ValidHistoryLength",
		"Settled", "RPCFailure", "RPCErrors", "NewRPCErrors", "RoleFull", "RoleScoped",
		"ErrUnsupported", "ErrContent", "ErrPush", "CodeExtendedCard",
	}},
	// The logical input delivery-deadline parser and its accepted bounds (#34788, Lane C1) moved from
	// logical_undelivered.go to logicalrow/deadline.go, beside the undelivered projection it feeds. The root keeps the
	// mutable test/env override variable and the lowercase logicalInputDeadlineFrom forwarder.
	{"assistant", "assistant/logicalrow", nil, []string{
		"InputDeadlineDefault", "InputDeadlineMin", "InputDeadlineMax", "ParseInputDeadline",
	}},
	// The public conversation/agent-share pure rules (#34788, Lane H3): Origin canonicalization and public-address
	// classification/ranking, Host matching, share path/route predicates, anonymous credential stripping, the
	// 48-byte capability token shape, response framing/error-code mapping, first-share eligibility and the HTML
	// meta sanitizer/injector moved into the existing hub/publicshare package. sharing_http.go and sharing_site.go
	// stay in the root for the HTTP handlers, *Hub state/Store/locks, routing and origin-target orchestration, and
	// call the package through its exported CanonicalOrigin/IsPublicOrigin/ShareHeaders/InjectPageMeta/... entry
	// points. The shared public-IP classifier moved with the origin rule as PublicIP; private_network.go calls it.
	// The wire prefix is publicshare.AgentSharePrefix at every root use site; the old root alias is gone, so it is
	// not in the locked name list. The row lists the top-level names that left under their old names.
	//
	// SHARE-1 (#34788, Stage 2 stateful single-writer takeover) then moved the stateful sharing/site/admin/caller
	// cores of sharing_http.go, sharing_site.go, sharing_admin_assistant.go, sharing_caller.go and
	// sharing_authority.go into this same package as the publicshare.Sharing service behind a leaf-only Host port.
	// The root keeps the lazy service constructor and root store interfaces (sharing_host.go), the shared
	// ingress/slots runtime (sharing_runtime.go, also used by review_shares.go) and the root store fakes; the
	// frozen route patterns are registered by the subpackage's own registrars, which mountedRouteSourceDirs
	// scans. Those root-held names (shareRoutingStore, hashToken, ...) are therefore intentionally not listed
	// here. The names below are the free DTOs/state/helpers that no longer exist at the root and must not flow back.
	{"hub", "hub/publicshare", nil, []string{
		"canonicalShareOrigin", "isPublicShareOrigin", "originFromPublicURL", "shareOriginRank",
		"normalizeSharingSite", "matchesShareOriginHost", "isSharePath", "exactPublicShare",
		"isAssistantShareRoute", "publicShareAPIRequest", "wellFormedShareToken", "shareHeaders",
		"shareNotFound", "shareNotFoundResponse", "shareErrorKey", "shareCSP", "sanitizeShareMetaTitle",
		"injectSharePageMeta", "indexASCIICaseInsensitiveBytes", "shareOGDefaultTitle", "shareOGDescription",
		"shareTitleTagRe", "shareSocialTagRe", "firstShareEligible", "publicIP", "sharedCarrier",
		// SHARE-1 stateful takeover names that left the root package.
		"adminManagerOwnerStatus", "adminSessionMachine", "adminSessionRow", "adminSessionsResponse",
		"adminShareRevokeResponse", "isDerivedMachine", "shareMetaCapture", "sharingSiteRecord",
		"sharingSiteSetting", "sharingSiteState", "sharingSiteValue", "viaHubKind",
	}},
	// The published-artifact pure rules (#34788, Lane H4/H5): platform-path/method/write-route predicates, owner
	// cookie naming/filtering/extraction/writing, response security headers and JSON framing, the state list /
	// If-Match / key query parsers and their bounds, ReturnTo validation, online-status and document-navigation
	// predicates, the caller permission rules, the state JSON projections, the HTML head-insertion runtime injector
	// and the secret-content scanner moved from artifacts_state.go, artifacts_inject.go and artifacts_scan.go into
	// hub/artifacts/rules, a library with no Host. artifacts_inject.go and artifacts_scan.go are deleted outright, so
	// their file prefixes are locked too. Lane H5 then moved the whole artifacts_bundle.go ingestion pipeline
	// (MIME allowlist, credential/path hygiene, absolute-asset warnings, file/manifest validation, content digest,
	// ZIP top-level unwrap and safe extraction) into the same package; artifacts_bundle.go is deleted and its prefix
	// locked. artifacts_state.go stays in the root for the HTTP handlers, *Hub state, Store/Bus, rate limiters, wire
	// DTOs and routing, and calls the package through its exported entry points. The bundle pipeline now uses
	// artifactrules.File directly (the root artifactFileInput record is gone); only the rate-limit ingress tests
	// stay in artifacts_bundle_test.go.
	{"hub", "hub/artifacts/rules", []string{"artifacts_inject", "artifacts_scan", "artifacts_bundle"}, []string{
		"isArtifactPlatformPath", "artifactPublishingMethodAllowed", "artifactPublishingWriteRoute",
		"artifactOwnerCookieName", "onlyArtifactOwnerCookie", "artifactOwnerSID", "setArtifactOwnerCookie",
		"artifactOwnerCookie", "artifactOwnerDevCookie", "artifactStateHeader",
		"artifactStateHeaders", "writeArtifactStateJSON", "artifactStateErrKeys", "artifactAuthHeaders",
		"artifactStateListDefault", "artifactStateListMax", "artifactStateValuesMax", "artifactStateValuesBytes",
		"parseArtifactStateList", "parseArtifactIfMatch", "artifactStateKeyParam",
		"artifactModeOwner", "artifactModeVisitor", "artifactModePreview", "artifactStateCaller",
		"artifactOnline", "artifactReturnTo", "artifactDocumentNavigation",
		"isWellFormedArtifactToken",
		"injectArtifactRuntime", "injectArtifactHeadScript", "artifactHeadInsertAt",
		"artifactSecretRule", "artifactSecretRules", "isArtifactTextFile", "isPlaceholderSecret",
		"maskSecretSnippet", "scanArtifactSecrets",
		// Lane H5: the artifacts_bundle.go pipeline names that left under their old root names.
		"artifactFileInput", "artifactAllowedExtMIME", "artifactMIMEForPath", "isArtifactCredentialPath",
		"cleanArtifactRelPath", "rootRelativeAssetRE", "detectAbsoluteAssetWarnings",
		"validateArtifactFiles", "validateArtifactManifestEntries", "computeArtifactContentSHA256",
		"canUnwrapArtifactZipTopDir", "extractArtifactZip",
		// Lane H5 also folded the adjacent stateless expiry/source-kind rules into the package. The root
		// isValidArtifactSHA256 stays as a one-line forwarder to artifactrules.ValidSHA256Hex, like the H4 aliases.
		"parseArtifactExpiryDays", "artifactSourceKindOf", "defaultArtifactSourceKind",
		// Lane H7 (#34788) folded the one-file hub/artifactcsp package whole into this package (BuildCSP and the
		// CSPOffline/CSPStandard/CSPOpen level constants; the root keeps the artifactNet* aliases) and moved the
		// root's pure in-memory artifact limiters here (Ingress/StateLimiter/Rate/RateKey with their bucket
		// state and the six rate presets, plus SourceKey /64 grouping). artifacts_public.go and artifacts_state.go
		// stay as the HTTP handlers and *Hub wiring and call the package through its exported entry points; the
		// white-box limiter tests moved to limiter_test.go and artifacts_bundle_test.go was deleted with them.
		"Build", "Offline", "Standard", "Open",
		"artifactBucket", "artifactIngress", "artifactRate", "artifactRateKey", "artifactStateLimiter",
		"artifactStateMaxActive", "artifactStateBucketsLimit",
		"artifactRateAnonIP", "artifactRateAnonPage", "artifactRateOwner", "artifactRateAuthIP",
		"artifactRatePreview", "artifactRateGuestAppend",
		// Phase 2a (#34788) sank the zero-fixture state rules and projections: the JSON item/list projections,
		// the banner injection, the loopback-origin predicate and the exact wire/error mappings now live in
		// the package (StateItemOf/StateListOf/InjectBanner/IsLoopbackHost/StateBusError/...). The root keeps
		// one-line forwarders for the handler call sites, so only the symbols with no root declaration left
		// are locked here; the moved standalone TestIsPublicArtifactStateRoute moved to state_route_test.go.
		"artifactStateItemOf", "artifactStateListOf", "injectArtifactBanner", "artifactBannerHTML",
		"isLoopbackArtifactHost",
	}}, {
		// Phase 2 Hub artifact state convergence (#34788): the pending-confirmation dual index, page-state commands,
		// blob/upload storage, view-count recovery, assistant draft submission, owner draft lifecycle, version and
		// restore orchestration, owner projections and conversation listing moved into hub/artifacts/app. The root
		// keeps HTTP decoding, owner admission, bus/mesh transport and narrow dependency adapters; the old file stems
		// remain as those adapters, so only the moved entry-point names are locked against flowing back.
		"hub", "hub/artifacts/app", nil, []string{
			"SubmitDraft", "ListConversations", "MatchesCallerSession",
			"ListOwnerDrafts", "GetOwnerDraft", "CreateOwnerDraft", "PublishOwnerDraft",
			"NewOwnerPages", "OwnerPages", "UpdateInput", "VersionDTO",
			"NewPresenter", "Presenter", "Pending", "Operation", "Blobs", "Uploads", "Views", "NewPage",
		}},
	// The Feishu/Lark liaison's stateless rules (#34788, Lane M2 Wave 1) moved from the three
	// collab_lark*.go manager files into the existing collabport neutral port as Lark* rules
	// (command/interjection parsing, mention/seat/roster selection, pair/digest fingerprints,
	// chair and receipt classifications, change validation and preview shaping). The stateful
	// liaison (consent state, delivery queue, bot host interaction, JSON persistence) stays in
	// extmgr to keep the collab core vendor-neutral; collab_lark.go / _consent.go / _delivery.go
	// keep their names and remain the host side, so there is no file prefix. The moved lowercase
	// top-level names must not be redeclared at the manager root; the botcard-bound words adapter
	// and the settings pair adapter intentionally remain.
	{"extmgr", "collabport", nil, []string{
		"collabLarkSeats", "collabLarkTrim", "collabLarkCommand", "splitCollabLarkMembers",
		"collabLarkMemberLabels", "collabLarkAskRe", "collabLarkInterjection", "collabLarkFind",
		"collabLarkDigest", "collabLarkRoster", "collabLarkChair",
		"collabLarkStop", "collabLarkSummary", "collabLarkAsk", "collabLarkTakeover",
		"collabLarkMaxRunes",
	}},
	// Lane H6 (#34788): the zero-*Hub session-list projection rules converged from sessions_list.go into the
	// existing sessionlist transport index package (no new package): the composite machine/session id tuple, the
	// byte-exact runtime summary JSON projection and its MarshalJSONTo shadow, the indexed-row projection/reuse
	// path, fold computation, the same-indexed-full byte check, the own-machine counts/page scope and the
	// supervisor-held card predicate. The root keeps the *Hub index pass, HTTP handlers and locks and calls the
	// package through its exported ListID/RuntimeSummary/IndexedRow/OwnCounts/OwnPage entry points; the old
	// lowercase names must not be redeclared at the root.
	{"hub", "sessionlist", nil, []string{
		"indexedRow", "withUnreadDisplay", "foldedStateWith", "indexedFold",
		"sameIndexedFull", "plainJSONString", "joinedBy", "runtimeListID",
		"runtimeListFields", "runtimeRowSummary", "runtimeSummary",
		"ownCounts", "ownPage", "supervisorHeldCard", "paneSourceKey",
	}},
	// Lane H9 (#34788): the pure push-grading configuration model (three-state Option, strict
	// JSON decode/strong-typed encode, validation and base+extension merge), the pure grading
	// evaluator/decision projection (EvaluateGradingEffective/EvaluateGradingDecision/
	// LegacyGradingReason/WireGradingEffective/...), and the structured todo/concern reservation
	// book (TodoPushBook/ReserveCard/Settle/ResolveTodo/ResolveCard plus the key/card parsers)
	// converged from push_grading_config.go, push_grading_effective.go and push_todo_dedup.go into
	// the existing hub/pushburst library beside its burst limiter and keyless cooldown book. The
	// root keeps the *Pusher wiring, the persisted layer/store/HTTP boundaries, the frozen
	// /api/v1/push/ln-mode route and thin lowercase aliases/forwarders (pushGradingConfig =
	// pushburst.GradingConfig and friends, the pushPolicy -> pushburst.Policy conversion and the
	// Pusher clock injection), so those old lowercase names intentionally remain root seam names
	// and are not listed here. With names left nil the automatic exported-name cross-check locks
	// every pushburst export (GradingConfig/GradingEffective/Option/TodoPushBook/...) from being
	// redeclared as an exported root symbol.
	{"hub", "hub/pushburst", nil, nil},
	// Phase 1a of the terminal architecture blueprint (#34788): the read-only
	// effective push-grading sample split into a pure per-manager resolution
	// library (hub/push/rules: NormalizeManager/Snapshot.ResolveForManager and
	// the Layer/Snapshot aliases) and the concurrent TTL cache engine
	// (hub/push/app: Cache single-flight/generation/fallback state machine over a
	// narrow ReadFunc port). The hub root keeps the Store-backed
	// readPushGradingSnapshot adapter, the historical lowercase aliases
	// (pushGradingLayer/pushGradingSnapshot), the Pusher wiring and the
	// pushGradingEffectiveCache facade; the root declares none of the new
	// exported names (New is the shared component-name allowance).
	{"hub", "hub/push/rules", nil, nil},
	{"hub", "hub/push/app", nil, nil},
	// Hub Stage 2 U1 (#34788): the self-update service discovery, systemd/launchd and process topology, update
	// admission/Edge fences, development-backup browse shapes, database generation inspection, standalone upgrade
	// check, status projection and candidate preflight converged from the eight flat selfupdate_*.go files into the
	// existing hub/updateprogram application package beside its candidate staging and macOS signing. Its
	// coordinator owns the updates' state, lock and work (#42316). The root keeps the updater that embeds it, the ports it
	// reaches the Hub through, how this process stops for a controlled update, and thin lowercase adapters/aliases; those
	// unexported seam names are not exports and so are not listed. With names left nil the automatic exported-name
	// cross-check locks every updateprogram export from being redeclared as an exported root symbol. The one
	// coexistence is the public hub.AdmitDirectSwitch CLI entry hubcli calls; it delegates to the package and is
	// recorded in autoScanNameSkip.
	{"hub", "hub/updateprogram", nil, nil},
	// The system service installer of `personad hub setup` left hub/updateprogram for its own package (#42316). It reads
	// the service files through updateprogram; updateprogram never imports it. The root keeps the setupEnv adapter.
	{"hub", "hub/setupservice", nil, nil},
	// Stage 2 SESS-1 (#34788): the session-list pure convergence core moved from the seven
	// sessions_*.go root stems into the existing hub/sessioncache library beside its transcript
	// tail cache: encoded row/delta projection (SentRow/Encode*/Delta/Unchanged/SameRows), the
	// per-machine KeptBook row cache, catalog project/space aggregation and the origin book
	// (Catalog/BuildCatalog/OriginBook), the space-order merge and query parser (SpaceRef/
	// OrderSpaces/ParseSpaceOrderAsked), the history grant book and query/row filter, the archived
	// row partition collector and ArchivedListItem, the index-pass planning core (PlanIndexPass),
	// the held-needs/counts projection, the cross-fold reconciliation book, the extension scope
	// resolver, the sessions_list feature vocabulary and the hint byte builders. The root keeps
	// the *Hub HTTP handlers, locks, index and Machine state, node/RPC calls and thin lowercase
	// aliases/forwarders (sentSession = sessioncache.SentRow, sessionCatalog = ...Catalog, ...),
	// so those old lowercase seam names intentionally remain and are not listed. With names left
	// nil the automatic exported-name cross-check locks every sessioncache export from being
	// redeclared as an exported root symbol.
	{"hub", "hub/sessioncache", nil, nil},
	// Stage 2 ADMIN-1 (#34788): the nine flat admin_*.go files converged into the existing httpauth application
	// package. The root keeps thin adapters, lowercase wrappers/aliases and route-literal registration shells; the
	// automatic exported-name cross-check locks every other httpauth export out of the root. Four genuine
	// coexistences are recorded in autoScanNameSkip: the public AdminCommand CLI entry, the AdminConfig alias the
	// ~20 root test/config sites construct, and the pre-existing root Machine/Device core types the DTO aliases
	// share a name with (reached by selector in the package).
	{"hub", "hub/httpauth", nil, nil},
	// Stage 2 A2A-1 (#34788, Plan X+): the stateful A2A core single-writer engine moved out of the assistant root
	// into the existing assistant/a2ahop application package: the delivery queue and its ten-minute confirmation
	// window / retry backoff (a2a_delivery.go), the task/body/launch and send-state core (a2a.go), the wake book,
	// rate/coalesce limits and owner-turn hop verification (a2a_wake.go) and the in-session routing book
	// (a2a_inturn.go). Those four root files are deleted, so their exact prefixes are locked against return.
	// The root keeps a thin compatibility bridge: type aliases (a2aTask = a2ahop.Task, a2aWakeBook = a2ahop.WakeBook,
	// inTurnNote = a2ahop.Note, ...), shared error/sentinel variables, status/window constants and the historical
	// *Service delegators in a2ahop_delegators.go. kernel/assembly/a2ahop.go owns the a2ahop.Deps adapter over typed
	// function ports; the root supplies those ports beside the aliases, including the relay-book bodies that must
	// stay under the root's single relay lock. The not-yet-moved HTTP/tools/resolve/read entry points remain too
	// (A2A-2). The names below are left under their old root names and must not be redeclared; names that remain as
	// aliases or lowercase forwarders are intentionally omitted. The old mutable a2aWakeSenderMax package variable
	// became a2ahop.WakeSenderMax (overridable via WakeBook.SenderMax for tests), so its old root name is locked too.
	{"assistant", "assistant/a2ahop", []string{
		"a2a_delivery.go", "a2a.go", "a2a_wake.go", "a2a_inturn.go",
	}, []string{
		"a2aTaskSendable", "a2aActiveDelivery", "a2aTrackedAuthPending", "a2aWaitingReason",
		"a2aInteractionRecorder", "a2aWakeFailure", "a2aWakeKey", "a2aWakeSenderKey",
		"a2aWakeSenderMax", "a2aAssistantWakeAllowed", "a2aCannotDeliverReason",
		"a2aIsManagedWaitingReason", "a2aReportSuperseded",
	}},
	// Stage 2 PEER-1 (#34788): the stateful node dial/link/pair/tunnel/auth core
	// converged into the existing hub/federation application package beside task
	// reads. The root keeps the Hub lifecycle, route registration, store/secrets
	// and thin delegating facades; concrete federation types stay unexported with
	// exported aliases, so the automatic export cross-check locks the capitalized
	// surface while lowercase root aliases keep call sites compiling.
	{"hub", "hub/federation", nil, nil},
	// Hub PR 6 (#34788, PR #39211): markdown section parsing and comment-label enrichment moved from
	// review_sections.go into the nested hub/reviewshares/reviewsections leaf; neither the old file stem
	// nor its helpers may flow back to the hub root.
	{"hub", "hub/reviewshares/reviewsections", []string{"review_sections"}, []string{
		"reviewSectionLabels", "enrichCommentsSectionLabels",
		"parseReviewMarkdownBlocks", "resolveCommentSectionLabelFromBlocks",
	}},
}

const clusterHint = "put the code in the subpackage instead (docs/server/architecture.md, tracking issue #7891)"

// nodeDomainGroupCeiling is the Wave 10 domain-group ceiling: the number of distinct
// canonical device domain groups admitted under internal/node. It is a ceiling, not a
// target, and may only fall as domains converge. W8-2c (#33387) folded ten historical
// flat micro-packages (codexdesktop, claudemodelpick, agygeminidir, opencodeusage,
// transcripttail, goalpause, displays, machinesexec, bridgehub, bgmatch) into existing
// coarse domains as nested subpackages or deleted the codexdesktop shell, taking the
// measured count from 55 to 45.
const nodeDomainGroupCeiling = 45

// nodeChildPackages returns the scanned admission packages that are direct children of internal/node:
// exactly one path segment below the root (internal/node/<domain>). The root package internal/node
// itself is not counted, and neither is a domain-internal second-level package such as
// internal/node/secgate/inboxpolicy (three segments): that nested package is a domain-internal layer
// and is not one of the flat children the micro-package ratchet caps. The
// admission scan (scanInternalPackages) already yields only this depth; the explicit segment check
// keeps the helper correct for any inventory it is handed, including the merge-base path list.
func nodeChildPackages(packages []string) []string {
	var out []string
	for _, p := range packages {
		if strings.HasPrefix(p, "internal/node/") && strings.Count(p, "/") == 2 {
			out = append(out, p)
		}
	}
	return out
}

// nodeContractExecutorRoots are the local executors of plane-neutral Shared
// contract roots. They belong to the device plane but are not Wave 10 domain
// groups.
var nodeContractExecutorRoots = []string{
	"internal/node/taskworkspace/local",
	"internal/node/preview/local",
}

// nodeDomainGroupKey maps a device-plane package path to its canonical Wave 10
// domain group: an internal/node/<group> package keys to <group>. Contract
// executors and paths outside internal/node return "". The match is segment-aware.
func nodeDomainGroupKey(pkg string) string {
	if slices.ContainsFunc(nodeContractExecutorRoots, func(root string) bool { return under(pkg, root) }) {
		return ""
	}
	if rest, ok := strings.CutPrefix(pkg, "internal/node/"); ok {
		if group, _, found := strings.Cut(rest, "/"); found {
			return group
		}
		return rest
	}
	return ""
}

// nodeDeviceDomainGroups returns the sorted set of canonical domain groups present
// in the inventory under internal/node.
func nodeDeviceDomainGroups(packages []string) []string {
	seen := map[string]bool{}
	for _, p := range packages {
		if group := nodeDomainGroupKey(p); group != "" {
			seen[group] = true
		}
	}
	out := make([]string, 0, len(seen))
	for group := range seen {
		out = append(out, group)
	}
	slices.Sort(out)
	return out
}

// nodeDomainGroupFindings is the Wave 10 (#33387) domain-group decision core. It holds
// the unified device-plane group count to nodeDomainGroupCeiling and, with a merge-base
// count, to the group count at the base. Only groups under internal/node count; a
// genuinely new flat fragment raises the count.
func nodeDomainGroupFindings(got, ceiling, baseCount int, hasBase bool) []string {
	var findings []string
	if got > ceiling {
		findings = append(findings, fmt.Sprintf("RULE node-domain-groups the device plane has %d canonical domain groups, above the Wave 10 ceiling %d: "+
			"new device work must sink into an existing internal/node/<domain> group or land a coarse domain together with the "+
			"flat children it folds; do not add a new flat micro-package (Plan C, #33387 W10-1a0)", got, ceiling))
	}
	if hasBase && got > baseCount {
		findings = append(findings, fmt.Sprintf("RULE node-domain-groups the device plane has %d canonical domain groups, more than the %d at the merge base: "+
			"only a genuinely new domain group may raise the count, and that needs the coordinated fold of fragments (#33387 W10-1a0)", got, baseCount))
	}
	return findings
}

// TestNodeFlatMicroPackagesOnlyShrink keeps the node subtree from accumulating more flat micro-packages (Plan X+
// section 3, tracking issue #33387 W8-0; Wave 10 W10-1a0 re-based the count to canonical domain groups). It holds the
// unified device-plane group count to the Wave 10 ceiling and, when a merge base is known, to the count at that base,
// so a change cannot add a domain group relative to main even if it also edits the ceiling. The admission inventory
// in testdata/internal_packages.txt already forbids unregistered children; this test additionally caps the total so
// registration alone cannot keep the scatter growing.
func TestNodeFlatMicroPackagesOnlyShrink(t *testing.T) {
	gotGroups := nodeDeviceDomainGroups(scanInternalPackages(t, os.DirFS(serverDir)))
	if len(gotGroups) == 0 {
		t.Fatal("no device domain groups found under internal/node")
	}
	got := len(gotGroups)
	t.Logf("device plane has %d canonical domain groups (Wave 10 ceiling %d): %v", got, nodeDomainGroupCeiling, gotGroups)
	var baseCount int
	hasBase := false
	if mergeBase := domainMergeBase(t); mergeBase != "" {
		baseText, ok := testdataAtBase(t, mergeBase, internalPackagesBaseline)
		if !ok {
			return // the base predates the inventory; the ceiling above is the guard
		}
		baseRows, problems := parseInternalPackages(baseText)
		if len(problems) > 0 {
			t.Fatalf("testdata/%s at the merge base does not read: %s", internalPackagesBaseline, strings.Join(problems, "; "))
		}
		basePaths := make([]string, 0, len(baseRows))
		for _, row := range baseRows {
			basePaths = append(basePaths, row.pkg)
		}
		baseCount = len(nodeDeviceDomainGroups(basePaths))
		hasBase = true
		t.Logf("device plane has %d canonical domain groups at merge base %s", baseCount, mergeBase[:12])
	}
	for _, finding := range nodeDomainGroupFindings(got, nodeDomainGroupCeiling, baseCount, hasBase) {
		t.Error(guardDiagnostic(t.Name(), finding,
			"Sink the work into an existing internal/node/<domain> group, or land a coarse domain together with the flat children it folds"))
	}
}

// TestNodeChildPackagesDirectOnlyPlanted pins the one-segment definition of
// nodeChildPackages: internal/node/<domain> counts, a domain's own second-level
// subpackage (internal/node/<domain>/<child>) does not. Reverting the helper to a
// bare HasPrefix makes the nested-package assertion fail, which is the clamp this
// guard must not reintroduce.
func TestNodeChildPackagesDirectOnlyPlanted(t *testing.T) {
	packages := []string{
		"internal/node",                           // the root itself is not a child
		"internal/node/clipshare",                 // first-level domain: counted
		"internal/node/secgate",                   // first-level coarse domain: counted
		"internal/node/secgate/inboxpolicy",       // domain-internal second level: not counted
		"internal/node/secgate/inboxpolicy/queue", // deeper still: not counted
		"internal/node/toolpath",                  // first-level flat child: counted
		"internal/nodefoo/clipshare",              // prefix look-alike outside internal/node/: not counted
		"internal/other/clipshare",                // outside the root: not counted
	}
	got := nodeChildPackages(packages)
	want := []string{"internal/node/clipshare", "internal/node/secgate", "internal/node/toolpath"}
	if !slices.Equal(got, want) {
		t.Fatalf("nodeChildPackages = %q, want exactly %q (one segment below internal/node)", got, want)
	}
}

// TestNodeDomainGroupCountingPlanted pins the Wave 10 domain-group semantics
// (#33387 W10-1a0): only internal/node/<group> paths count, a genuinely new flat
// group raises the count, and contract/dual-host roots and retired top-level roots
// are excluded.
func TestNodeDomainGroupCountingPlanted(t *testing.T) {
	// A healthy inventory: node groups, contract executors and dual-host roots.
	packages := []string{
		"internal/node",
		"internal/node/secgate",
		"internal/node/workspace",
		"internal/node/secgate/inboxpolicy", // nested: still maps to the secgate group once
		"internal/node/taskworkspace/local",
		"internal/node/taskworkspace/local/managedworkspace",
		"internal/node/preview/local",
		"internal/taskworkspace", // plane-neutral contract root, never counted
		"internal/preview",
		"internal/usagemeter",
		"internal/usagemeter/local",
		// Prefix look-alikes must not collide.
		"internal/node/agentexecutive",
	}
	groups := nodeDeviceDomainGroups(packages)
	for _, want := range []string{
		"secgate", "workspace", "agentexecutive",
	} {
		if !slices.Contains(groups, want) {
			t.Errorf("domain groups %v must contain %q", groups, want)
		}
	}
	for _, banned := range []string{"taskworkspace", "preview", "usagemeter", "agentexec", "sessionexec", "hooks", "execpolicy", "machineops", "larkgate"} {
		if slices.Contains(groups, banned) {
			t.Errorf("contract/dual-host/retired root %q must not be counted as a node group: %v", banned, groups)
		}
	}
	if got := len(groups); got != 3 {
		t.Fatalf("domain group count = %d (%v), want 3", got, groups)
	}

	// Retired top-level roots no longer map to a group; their node homes do.
	for _, root := range retiredExecutionRoots {
		if group := nodeDomainGroupKey(root + "/codex"); group != "" {
			t.Errorf("retired root %s must not key to group %q", root, group)
		}
	}
	if group := nodeDomainGroupKey("internal/node/agentexec/codex"); group != "agentexec" {
		t.Fatalf("node home must key to agentexec, got %q", group)
	}

	// A genuinely new flat group raises the ceiling + net-zero findings.
	const ceiling = nodeDomainGroupCeiling
	baseline := make([]string, 0, ceiling)
	for i := 0; i < ceiling; i++ {
		baseline = append(baseline, fmt.Sprintf("internal/node/domain%02d", i))
	}
	if f := nodeDomainGroupFindings(ceiling, ceiling, ceiling, true); len(f) != 0 {
		t.Fatalf("exactly at the group ceiling must pass, got %q", f)
	}
	withNew := append(append([]string{}, baseline...), "internal/node/newmicro")
	count := len(nodeDeviceDomainGroups(withNew))
	findings := nodeDomainGroupFindings(count, ceiling, ceiling, true)
	if len(findings) != 2 {
		t.Fatalf("new flat group must raise ceiling + net-zero findings, got %q", findings)
	}
	joined := strings.Join(findings, "\n")
	for _, want := range []string{"above the Wave 10 ceiling 45", "more than the 45 at the merge base"} {
		if !strings.Contains(joined, want) {
			t.Errorf("findings %q miss %q", joined, want)
		}
	}
	// A ceiling-only breach is still reported without a merge base.
	if f := nodeDomainGroupFindings(ceiling+1, ceiling, 0, false); len(f) != 1 ||
		!strings.Contains(f[0], "above the Wave 10 ceiling 45") {
		t.Fatalf("expected one ceiling finding without a base, got %q", f)
	}
}

// componentNames are what every component of the assistant (#22547) exports under the same names as the old package's
// own Service: its constructor and what it is built with. The old package declaring them is not the cluster coming
// back.
var componentNames = []string{"New", "Options"}

// autoScanNameSkip lists identifiers that the moved subpackage exports and the node root also declares, but as an
// unrelated symbol that legitimately stays in the root wiring (a same-named constructor alias, pipe helper or
// request descriptor). The automatic export cross-check must not mistake these pre-existing coexistences for reflow.
// Every entry is keyed by the row's subpackage and names the exact root declaration it coexists with; new entries
// need a comment on the row explaining why the root symbol stays.
var autoScanNameSkip = map[string]map[string]bool{
	"node/agentexec/cursor": {"Launch": true},                                                             // cursor export.go Launch is the ACP launch constructor alias; root managed.go Launch is the managed launch entry
	"node/localext":         {"Probe": true},                                                              // localext.Probe is the catalog probe func (absorbed mcpcatalog); root launcherprobe.go Probe is the launcher probe struct.
	"node/sessionexec":      {"Admission": true},                                                          // subpkg Admission is the route admission; root node_methods.go Admission is the root request descriptor
	"hub/updateprogram":     {"AdmitDirectSwitch": true},                                                  // package AdmitDirectSwitch is the home-rooted rule; root AdmitDirectSwitch is the public hubcli entry delegating to it
	"hub/httpauth":          {"AdminCommand": true, "AdminConfig": true, "Machine": true, "Device": true}, // AdminCommand is the public hubcli CLI wrapper delegating to the package; AdminConfig is the root config alias ~20 test/config sites construct; Machine/Device are pre-existing root core types the moved wire aliases share names with
}

func TestMovedClustersStayOut(t *testing.T) {
	t.Parallel()
	// Many clusters came from the same large package. Parse its sources once per run.
	type sourceIndex struct {
		files    []string
		declared map[string]string // top-level name -> file
	}
	sources := make(map[string]sourceIndex)
	for _, c := range movedClusters {
		old, ok := sources[c.oldPkg]
		if !ok {
			files, err := filepath.Glob(filepath.Join("..", filepath.FromSlash(c.oldPkg), "*.go"))
			if err != nil || len(files) == 0 {
				t.Fatalf("no files in %s: %v", c.oldPkg, err)
			}
			old.declared = make(map[string]string)
			for _, f := range files {
				if strings.HasSuffix(f, "_test.go") {
					continue
				}
				base := filepath.Base(f)
				old.files = append(old.files, base)
				for _, n := range topLevelNames(t, f, false) {
					old.declared[n] = base
				}
			}
			sources[c.oldPkg] = old
		}
		for _, p := range c.filePrefixes {
			for _, base := range old.files {
				if strings.HasPrefix(base, p) {
					t.Errorf("internal/%s/%s is back: its %q cluster lives in internal/%s; %s", c.oldPkg, base, p, c.subPkg, clusterHint)
				}
			}
		}
		for _, n := range c.names {
			if where, ok := old.declared[n]; ok {
				t.Errorf("internal/%s/%s declares %s again, which moved to internal/%s; %s", c.oldPkg, where, n, c.subPkg, clusterHint)
			}
		}
		if c.names != nil {
			continue
		}
		subFiles, err := filepath.Glob(filepath.Join("..", filepath.FromSlash(c.subPkg), "*.go"))
		if err != nil || len(subFiles) == 0 {
			t.Fatalf("no files in %s: %v", c.subPkg, err)
		}
		for _, f := range subFiles {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			for _, n := range topLevelNames(t, f, true) {
				if where, ok := old.declared[n]; ok && !slices.Contains(componentNames, n) && !autoScanNameSkip[c.subPkg][n] {
					t.Errorf("internal/%s/%s declares %s again, which internal/%s exports; %s", c.oldPkg, where, n, c.subPkg, clusterHint)
				}
			}
		}
	}
}

// topLevelNames lists a file's package-level types, functions, constants and variables (no methods); only the exported ones when exported is set.
func topLevelNames(t *testing.T, path string, exported bool) []string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(id *ast.Ident) {
		if id.Name != "_" && id.Name != "init" && (!exported || id.IsExported()) && !slices.Contains(out, id.Name) {
			out = append(out, id.Name)
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				add(d.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					add(s.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						add(n)
					}
				}
			}
		}
	}
	return out
}
