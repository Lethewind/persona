package node

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/proto"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal boot helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// Shared test helpers for the node compile shards (W10-1e0, Refs #33387). This file is compiled in every shard: it
// carries no //go:build shard tag and must stay free of Test/Benchmark/Fuzz/Example functions. Helpers referenced by
// more than one shard, or by an untagged test, live here so each `-tags node_shard[,node_<cluster>]` build resolves.

// Process-wide safe defaults for every shard binary. These package-level init hooks used to live in cluster-tagged
// files (herdrstart_test.go -> node_host, claude_start_signin_test.go -> node_claude); a tagged init is absent from
// every other shard, so those binaries could start a real herdr or probe the machine's real Claude. testkit is
// untagged and compiled by every shard, and init is not a Test/Benchmark/Fuzz/Example function, so it keeps the
// helper-only size exemption. Tests that need another answer override the global and restore it via t.Cleanup.
func init() {
	// The package's tests never start a real herdr: a node whose (fake) herdr is down would otherwise run
	// `herdr server` on the machine running the tests. Tests of starting replace it (withLaunchHerdr).
	launchHerdr = func(context.Context, string, string) (<-chan error, error) {
		return nil, errors.New("tests do not start a real herdr")
	}
	herdr.ReportSeq = func() int64 { return 7 } // traces compare reports whole
	// Tests start Claude with its sign-in not known, which the start gate lets through unless a test answers the gate
	// itself. Without this default the probe would ask whatever Claude Code the machine's login shell finds.
	claudeStartAuthOf = func(*Node, context.Context, string, claudeAuthOpts) (proto.ClaudeAuthStatus, error) {
		return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown}, nil
	}
}

// W10-1e2: the Windows native-model test binary is copied/linked to codex.exe and re-executed as a fake CLI. This
// child-mode dispatch used to live in the node_runtime-tagged modelrun_native_windows_test.go; a tagged init is absent
// from every other shard binary, so the dispatch moves here (untagged, every shard compiles it). It is a no-op unless
// the process is actually running as codex.exe with the fixture environment, so on every non-Windows or normal test
// invocation it returns immediately. It must run during init, before TestMain clears agent environments.
func init() {
	if filepath.Base(os.Args[0]) == "codex.exe" && slices.Equal(os.Args[1:], []string{"debug", "models", "--bundled"}) {
		fmt.Println(`{"models":[{"slug":"fixture"}]}`)
		os.Exit(0)
	}
	mode := os.Getenv("PERSONA_TEST_MODEL_NATIVE")
	if mode == "" || filepath.Base(os.Args[0]) != "codex.exe" {
		return
	}
	if mode == "wait" {
		// Run until the node's cancellation kills this process. Wait for a signal rather than a fixed while or
		// select {}: a goroutine waiting for a signal never counts as a deadlock (docs/lessons/testing.md, #17740).
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		<-stop
		os.Exit(0)
	}
	if mode == "quiet" {
		os.Exit(17)
	}
	if mode == "error" {
		fmt.Fprintln(os.Stderr, "error: native CLI refused the request")
		os.Exit(2)
	}
	cwd, _ := os.Getwd()
	in, _ := io.ReadAll(os.Stdin)
	config, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"))
	record := struct {
		Args                       []string
		Cwd, Input, Source, Config string
	}{os.Args[1:], cwd, string(in), os.Getenv(modelSourceEnv), string(config)}
	raw, _ := json.Marshal(record)
	if os.WriteFile(os.Getenv("PERSONA_TEST_MODEL_RECORD"), raw, 0600) != nil {
		os.Exit(3)
	}
	fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}`)
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":1}}`)
	os.Exit(0)
}

// W10-1e2: the codex remote private-Unix-socket fixture needs the Windows protected-DACL directory maker. That
// wiring used to be a tagged init in runtimepipe_windows_test.go (`makePrivateDir = EnsurePrivateDir`); move it here
// so every shard binary has the default. EnsurePrivateDir is windows-only, so route through the cross-platform
// prepareNodeSocketDir (on Windows it is EnsurePrivateDir(parent of the given path)); pass a child name so the
// directory made is the one the caller asked for. On non-Windows leave makePrivateDir nil, preserving the Unix layout.
func init() {
	if runtime.GOOS != "windows" {
		return
	}
	makePrivateDir = func(dir string) error {
		return prepareNodeSocketDir(filepath.Join(dir, "node.sock"))
	}
}

// Set by the Unix external-adapter helper when it stages one copied test binary; empty on Windows and when unused.
var externalAdapterStageDir string

// ownToolsRule is the --allowedTools of a Claude Agent Persona starts without its plugin: the Agent's own Persona tools
// under both registered names (agentAllowedTools); with the plugin the no-ask rule of the current version's office
// script follows (pluginToolsRule).
var ownToolsRule = strings.Join(compat.MCPAllowedToolNames(assistantwire.AgentOwnTools, true), ",")

// effectMethods are the herdr calls that change what the user's terminal shows or runs.
var effectMethods = []string{"workspace.create", "tab.create", "pane.send_input", "pane.send_text", "pane.send_keys",
	"agent.prompt", "pane.close", "tab.close"}

var orcaRule = strings.Repeat("─", 120)

var autoApprovePolicy = proto.CommandGatePolicy{}

var powerShellLiteralUnescaper = strings.NewReplacer("''", "'", "‘‘", "‘", "’’", "’", "‚‚", "‚", "‛‛", "‛")

var powerShellStartLineRE = regexp.MustCompile(`^& (` + powerShellLiteralPattern + `)(?:; \$null = ` + powerShellLiteralPattern + `)?$`)

// The envelope parser/take rule live in agentexec/claude/peer; the fake inbox
// reuses the exact core expression so its fixture behavior cannot drift.
var claudeEnvelopeRe = peer.EnvelopeRe

// portProbeAgents are the User-Agents of the port probe of any node a machine may run: today's, and that of a node
// installed before the Persona-only rename (#6079), which keeps sending it until it is replaced.
var portProbeAgents = []string{localport.Agent, compat.PortProbeAgent}

// sendAllowed is the kind of rule that stops confirming sends in a conversation (docs/assistant/assistant.md "Lark: skill supplied by the Lark extension", Gate).
var sendAllowed = proto.LarkRule{Method: "POST", Path: "/conversations/*/messages", Action: "allow"}

// The staged copy lives under GOTMPDIR, where testing.T.TempDir creates fixture directories, so later fixtures can
// hard-link it instead of copying the whole test binary again. TestMain removes the directory at exit.
var externalAdapterStagedHelper = sync.OnceValues(func() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "external-adapter-helper-*")
	if err != nil {
		return "", err
	}
	externalAdapterStageDir = dir
	helper := filepath.Join(dir, "adapter-helper")
	return helper, copyExternalAdapterHelper(self, helper)
})

func newTestNode(t *testing.T) *Node {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	n.bin = "/opt/example/personad"
	n.logger = log.New(io.Discard, "", 0)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return n
}

// The hub's answer when the conversation's last reply drew a view that failed its check (assistant/views/view_errors.go).
var viewErrorsAnswer = map[string]any{
	"text":                "- 现在：测试时间",
	"view_errors":         "<persona-view-errors>\nexample problem\n</persona-view-errors>",
	"view_error_receipts": []map[string]any{{"item_id": "item-1", "digest": "d1"}},
}

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata")

// listT0 is when the fixtures' sessions were last used, give or take a few minutes: fixed, so their lists are too.
var listT0 = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

// codexCatalogBody is a Codex model catalog as a gateway serves it: a listed model with levels, one that takes none,
// and a hidden one.
var codexCatalogBody = catalogJSON(catalogEntry("example-big", "list", "low", "high"), catalogEntry("example-plain", "list"),
	catalogEntry("example-hidden", "hide", "low"))

// makePrivateDir makes a directory this user's alone where mode bits can't say it (EnsurePrivateDir on Windows, set by
// runtimepipe_windows_test.go).
var makePrivateDir func(dir string) error

// The made-up turn a pane is in the middle of: the last turn completed, the user wrote again, Codex ran a command and
// is compacting its context (it has written the compaction, not yet anything after it).
var turnAfterTurn = []string{
	event("task_started"),
	`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"第一轮"}]}}}`,
	event("task_complete"),
	event("task_started"),
	`{"timestamp":"2026-01-01T00:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[{"type":"text","text":"再看一下主分支"}]}}}`,
	`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c1","command":["git","status"],"aggregated_output":"clean","exit_code":0}}}`,
	`{"timestamp":"2026-01-01T00:00:04Z","type":"compacted","payload":{"message":""}}`,
	`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction","id":"cc1"}}}`,
}

// windowsHoldOpen holds a file open from another process on Windows (set by codex_desktop_windows_test.go).
var windowsHoldOpen func(t *testing.T, path string) int

// --- W10-1e5 codex cluster shared helpers (Refs #33387) ---
// Moved, not copied, from codex* shard-tagged test files so every shard compiles them.

var cxStamp = regexp.MustCompile(`"timestamp":"[^"]+"`)
