package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// `personad node doctor` looks at what a node on this machine needs for the sessions Persona starts to reach the
// phone: the sockets hooks and MCP dial, the files claude loads (compared with what this binary would generate)
// and the programs those files run. --fix repairs Persona's own generated files and, on a Mac and outside the
// node, the resident node's LaunchAgent's ProcessType (launchagent.go), disables legacy standalone Antigravity
// agents, and installs, updates or enables Persona's Claude plugin.
// The path-access check (preflight.go) reads what a claude start reads, in a child it kills when a read
// hangs. Background: a redeploy once deleted node.sock and every hook and MCP call fell back to the terminal without a
// word (docs/lessons/server.md).

// Check statuses.
const (
	DoctorOK   = "ok"
	DoctorWarn = "warn"
	DoctorFail = "fail"
)

// Check is one line of the report; the names are stable for scripts.
type check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// State is current / stale / missing for a generated file or directory, "" for the other checks.
	State  string   `json:"state"`
	Detail string   `json:"detail"`
	Hint   string   `json:"hint"`
	Items  []string `json:"items"` // what differs, which commands, ...; never null
}

// Report is what `node doctor` prints (--json: as it is).
type report struct {
	OK     bool    `json:"ok"` // no check failed
	Dir    string  `json:"dir"`
	Checks []Check `json:"checks"`
	// Fixed names what --fix put right: generated files and claude-plugin; on a Mac launchd-process-type when it
	// wrote ProcessType into the LaunchAgent, launchd-reload when it loaded the agent again, and
	// agy-legacy-launchagent when it disabled obsolete standalone Antigravity agents.
	Fixed []string `json:"fixed"`
}

// Options says where to look; DefaultOptions fills them in for this machine (tests give their own).
type options struct {
	// Lang words this run's human-readable fields. Empty keeps the legacy zh-Hans report; it never comes from the
	// resident node's environment.
	Lang i18n.Lang
	Dir  string // the node's directory (~/.persona)
	Bin  string // the program the generated files should run: this binary
	// Sockets: node.sock, runtime.sock and herdr's API socket.
	NodeSock, RuntimeSock, HerdrSock string
	// ClaudeConfigDir is where the user's own Claude Code settings are (read, never written).
	ClaudeConfigDir string
	// ClaudeVersion asks claude's version ("" when unknown); ClaudeProbe, when set, is asked instead and also says
	// whether the shell found no claude at all (claudeProbe), so a version that could not be read this time is not
	// reported as Claude Code missing.
	ClaudeVersion func(context.Context) string
	ClaudeProbe   func(context.Context) (version string, missing bool)
	// LaunchAgent is the resident node's launchd agent on a Mac (NodeLaunchAgentPath; pickNodeLaunchdLabel says which
	// when a Mac keeps its previously installed label); "" elsewhere, and the launchd-process-type check is
	// left out.
	LaunchAgent string
	// LegacyAgyLaunchAgentsDir contains obsolete standalone Antigravity agents; empty omits the check.
	LegacyAgyLaunchAgentsDir string
	// LaunchdTarget is that agent as launchctl names it (gui/<uid>/com.persona.node, or the older label).
	LaunchdTarget string
	// Launchctl runs launchctl and returns its output; nil: launchd is not asked (the check reads the plist only).
	Launchctl func(ctx context.Context, args ...string) (string, error)
	// InsideNode: the doctor runs in the resident node (node.doctor) or under it. --fix then leaves the LaunchAgent
	// alone: loading it again stops the node, and with it the doctor, half way.
	InsideNode bool
	// RestartWait caps the wait, after --fix loaded the agent again, for the new node to answer (0: nodeRestartWait).
	RestartWait time.Duration
	// Preflight is the path-access check (preflight.go); nil leaves it out. It receives this run's language so a
	// terminal --json run can keep the legacy bytes even when the terminal is not Chinese.
	Preflight func(context.Context, i18n.Lang) Check
	// AgyHooksFile is agy's global hooks file (node/agyhooks.go); "" leaves the check out (agy is not here).
	AgyHooksFile string
	// Orca says what this machine has of Orca (orcaEngine); nil leaves the orca check out, and so does an Orca that
	// is not installed.
	Orca func(context.Context) proto.Engine
	// SessionRoutes reports sessions reachable through more than one Persona-side route on this computer
	// (session_routes.go, #12604); nil or returning ok=false leaves the session-routes check out.
	SessionRoutes func(context.Context, i18n.Lang) (Check, bool)
	// CodexHooks checks async observation hooks in discovered homes and connected app-servers; nil omits it.
	CodexHooks func(context.Context, i18n.Lang) (Check, bool)
	// CodexHooksFix repairs Persona's async-only observation hooks in discovered Codex homes; nil skips fixing.
	CodexHooksFix func(context.Context) (bool, error)
	// ClaudePlugin returns the check, whether to include it, and whether --fix repaired it; nil omits it.
	ClaudePlugin func(context.Context, i18n.Lang, bool) (Check, bool, bool)
	// MCPContracts is the in-node doctor's snapshot of whether the hub announced persona_contracts_v1.
	// Standalone doctor leaves it nil, accepting either generated mcp.json and using dual registration for repairs.
	MCPContracts *bool
	// Fix repairs the Claude plugin and stale or missing generated files, and (outside the node) disables legacy
	// Antigravity agents and writes ProcessType=Interactive into the LaunchAgent and loads it again.
	Fix bool

	// The host ports bind the node-owned machinery the checks read or repair. The node root fills every one in its
	// option builders; package-local tests inject fakes. They are narrow function values, so the diagnostic core
	// never imports the node kernel.
	//
	// GenerateFiles builds the generated-file set the binary would write.
	GenerateFiles func(bin, dir string, legacy bool) ([]GeneratedFile, error)
	// AlternateMCP builds the standalone doctor's other valid mcp.json policy.
	AlternateMCP func(bin, dir string) (GeneratedFile, error)
	// WriteFiles writes the repair set under dir.
	WriteFiles func(dir string, files []GeneratedFile) error
	// ExtensionOwner names the installed extension whose package the hook program belongs to ("" when it is not one).
	ExtensionOwner func(dataDir, program string) string
	// SandboxOn reports whether the agent sandbox is enabled and where that came from.
	SandboxOn func(dir string) (on bool, from string)
	// SandboxProbe reports what this machine can run of the sandbox.
	SandboxProbe func() sandbox.Support
	// ReadSandboxStatus returns the last start status per launch location.
	ReadSandboxStatus func(dir string) map[string]SandboxStatus
	// CheckAgyHooks and FixAgyHooks own the Antigravity global hooks file (node/agyhooks.go).
	CheckAgyHooks func(Options) Check
	FixAgyHooks   func(Options) bool
	// LaunchdDomain returns the launchd domain for the current user.
	LaunchdDomain func() string
	// LaunchAgentCheck inspects and renders the resident node's LaunchAgent line.
	LaunchAgentCheck func(context.Context, Options) Check
	// FixLaunchAgent writes ProcessType=Interactive and reloads the agent; it returns the agent's log path.
	FixLaunchAgent func(context.Context, Options) (wrote, reloaded bool, logPath string, err error)
	// WaitForRestart waits for the sockets that answered before a reload to answer again.
	WaitForRestart func(context.Context, Options, Report) []string
}

// Run runs the checks. With opts.Fix it first puts right what it may (the generated files and Claude plugin; outside the node, the
// LaunchAgent's ProcessType and legacy Antigravity agents), then checks again.
func Run(ctx context.Context, opts Options) Report {
	if opts.Lang == "" {
		opts.Lang = i18n.Default
	} else {
		opts.Lang = i18n.Resolve(string(opts.Lang))
	}
	if pre := opts.Preflight; pre != nil { // read once: nothing a fix does changes what it reads
		var once sync.Once
		var c Check
		opts.Preflight = func(ctx context.Context, lang i18n.Lang) Check {
			once.Do(func() { c = pre(ctx, lang) })
			return c
		}
	}
	rep := doctorChecks(ctx, opts)
	if !opts.Fix {
		return rep
	}
	fixed := slices.Clone(rep.Fixed)
	var failed []Check
	var stale []string
	if !opts.InsideNode && opts.FixAgyHooks != nil && opts.FixAgyHooks(opts) {
		fixed = append(fixed, AgyHooksCheckName)
	}
	for _, c := range rep.Checks {
		if c.Name == legacyAgyLaunchAgentCheck && !opts.InsideNode && fixLegacyAgyLaunchAgents(ctx, opts, c.Items) {
			fixed = append(fixed, legacyAgyLaunchAgentCheck)
		}
		if c.Name == codexHooksCheckName && c.Status != DoctorOK && opts.CodexHooksFix != nil {
			if repaired, err := opts.CodexHooksFix(ctx); err == nil && repaired {
				fixed = append(fixed, codexHooksCheckName)
			}
		}
		if name, ok := StaleCheckName(c); ok {
			stale = append(stale, name)
		}
	}
	if len(stale) > 0 {
		if err := fixGenerated(opts); err != nil {
			failed = append(failed, Check{Name: "fix", Status: DoctorFail,
				Detail: i18n.T(opts.Lang, "node-doctor.fix_regenerate_failed", i18n.Args{"error": err.Error()}),
				Hint:   i18n.T(opts.Lang, "node-doctor.fix_regenerate_hint", i18n.Args{"dir": opts.Dir}), Items: []string{}})
		} else {
			fixed = append(fixed, stale...)
		}
	}
	var notBack []string
	logPath := ""
	if opts.LaunchAgent != "" && !opts.InsideNode && opts.FixLaunchAgent != nil {
		wrote, reloaded, lp, err := opts.FixLaunchAgent(ctx, opts)
		if err != nil {
			failed = append(failed, Check{Name: "fix", Status: DoctorFail, Detail: err.Error(),
				Hint: i18n.T(opts.Lang, "node-doctor.fix_reinstall_hint"), Items: []string{opts.LaunchAgent}})
		}
		if wrote {
			fixed = append(fixed, LaunchdCheckName)
		}
		if reloaded {
			fixed = append(fixed, LaunchdReloadedName)
			// bootstrap returns before the new node listens: checked at once, its sockets would look dead.
			notBack, logPath = opts.WaitForRestart(ctx, opts, rep), lp
		}
	}
	if len(fixed) == 0 && len(failed) == 0 {
		return rep
	}
	rep = doctorChecks(ctx, opts)
	NotBack(&rep, notBack, opts.RestartWait, logPath, opts.Lang)
	rep.Fixed = append(rep.Fixed, fixed...)
	if len(failed) > 0 {
		rep.Checks = append(rep.Checks, failed...)
		rep.OK = false
	}
	return rep
}

func doctorChecks(ctx context.Context, opts Options) Report {
	rep := Report{Dir: opts.Dir, Fixed: []string{}}
	add := func(c Check) {
		if c.Items == nil {
			c.Items = []string{}
		}
		rep.Checks = append(rep.Checks, c)
	}
	var pre chan Check
	if opts.Preflight != nil { // reads in a child of its own, alongside the other checks
		pre = make(chan Check, 1)
		go func() { pre <- opts.Preflight(ctx, opts.Lang) }()
	}
	add(checkNodeSocketIn(ctx, opts.NodeSock, opts.Lang))
	add(checkRuntimeSocketIn(ctx, opts.RuntimeSock, opts.Lang))
	for _, c := range checkGenerated(opts) {
		add(c)
	}
	add(checkCommandPathsIn(opts.Dir, opts.Lang))
	add(checkClaudeVersionIn(ctx, opts.claudeProbe(), opts.Lang))
	if opts.ClaudePlugin != nil {
		if c, ok, fixed := opts.ClaudePlugin(ctx, opts.Lang, opts.Fix); ok {
			add(c)
			if fixed {
				rep.Fixed = append(rep.Fixed, "claude-plugin")
			}
		}
	}
	add(checkHerdrIn(ctx, opts.HerdrSock, opts.Lang))
	if opts.Orca != nil {
		if c, ok := checkOrcaIn(ctx, opts.Orca, opts.Lang); ok {
			add(c)
		}
	}
	add(checkGlobalPermissionHooksIn(opts.ClaudeConfigDir, opts.Dir, opts.Lang, opts.ExtensionOwner))
	if opts.AgyHooksFile != "" && opts.CheckAgyHooks != nil {
		add(opts.CheckAgyHooks(opts))
	}
	if c, ok := checkLegacyAgyLaunchAgents(opts); ok {
		add(c)
	}
	add(checkAgentSandbox(opts.Dir, opts.Lang, opts.SandboxOn, opts.SandboxProbe, opts.ReadSandboxStatus))
	if opts.CodexHooks != nil {
		if c, ok := opts.CodexHooks(ctx, opts.Lang); ok {
			add(c)
		}
	}
	if opts.LaunchAgent != "" && opts.LaunchAgentCheck != nil {
		add(opts.LaunchAgentCheck(ctx, opts))
	}
	if opts.SessionRoutes != nil {
		if c, ok := opts.SessionRoutes(ctx, opts.Lang); ok {
			add(c)
		}
	}
	if pre != nil {
		add(<-pre)
	}
	rep.OK = ReportOK(rep.Checks)
	return rep
}

// ReportOK reports whether no check failed: warn and ok never fail the machine report.
func ReportOK(checks []Check) bool {
	return !slices.ContainsFunc(checks, func(c Check) bool { return c.Status == DoctorFail })
}

// CountStatuses tallies checks by status for the text summary.
func CountStatuses(checks []Check) map[string]int {
	counts := map[string]int{}
	for _, c := range checks {
		counts[c.Status]++
	}
	return counts
}

// StaleCheckName reports whether a check needs regeneration after --fix: a
// generated file group in the stale or missing state.
func StaleCheckName(c Check) (string, bool) {
	if c.State == "stale" || c.State == "missing" {
		return c.Name, true
	}
	return "", false
}

// CommandOptions builds the machine-specific Options for a CLI run. The node
// root supplies DefaultOptions; tests inject fixtures.
type CommandOptions func() (Options, error)

// PreflightChild runs the path-access read in the child process the doctor
// spawns; the node root owns the child entry point.
type PreflightChild func(args []string, out io.Writer)

// RunCommand is `personad node doctor [--json] [--fix]`: it parses the flags,
// builds options through defaults and prints the report to out. It says whether
// a check failed (the caller exits non-zero then).
func RunCommand(ctx context.Context, args []string, out io.Writer, defaults CommandOptions, child PreflightChild) (failed bool, err error) {
	if len(args) > 0 && args[0] == PreflightChildArg { // the preflight's reads, in a child of the doctor's (preflight.go)
		if child != nil {
			child(args[1:], out)
		}
		return false, nil
	}
	lang := i18n.Terminal()
	flags := flag.NewFlagSet("node doctor", flag.ContinueOnError)
	asJSON := flags.Bool("json", false, i18n.T(lang, "node-doctor.flag_json"))
	fix := flags.Bool("fix", false, i18n.T(lang, "node-doctor.flag_fix"))
	if err := flags.Parse(args); err != nil {
		return false, err
	}
	if flags.NArg() != 0 {
		return false, errors.New(i18n.T(lang, "node-doctor.positional_arguments"))
	}
	if *asJSON {
		// JSON is machine output: every human field keeps its legacy zh-Hans bytes, including a preflight answer
		// requested from the resident node. The terminal language is used only for flag help and argument errors.
		lang = i18n.Default
	}
	opts, err := defaults()
	if err != nil {
		return false, err
	}
	opts.Fix = *fix
	opts.Lang = lang
	rep := Run(ctx, opts)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return !rep.OK, enc.Encode(rep)
	}
	PrintIn(out, rep, lang)
	return !rep.OK, nil
}

// PreflightChildArg is the hidden CLI argument that runs the path-access read in a child.
const PreflightChildArg = "--preflight-child"

// Print writes the legacy zh-Hans text report. New display paths choose their language explicitly.
func Print(out io.Writer, rep Report) {
	PrintIn(out, rep, i18n.Default)
}

// PrintIn writes rep, one line per check: label | name: what was found; what to do about it.
func PrintIn(out io.Writer, rep Report, lang i18n.Lang) {
	fmt.Fprintln(out, i18n.T(lang, "node-doctor.title", i18n.Args{"dir": rep.Dir}))
	counts := CountStatuses(rep.Checks)
	for _, c := range rep.Checks {
		args := i18n.Args{"label": doctorLabel(lang, c.Status), "name": c.Name, "detail": c.Detail}
		key := "node-doctor.check_line"
		if c.Hint != "" && c.Status != DoctorOK {
			key = "node-doctor.check_line_hint"
			args["hint"] = c.Hint
		}
		fmt.Fprintln(out, i18n.T(lang, key, args))
	}
	var regenerated []string
	for _, f := range rep.Fixed {
		switch f {
		case LaunchdCheckName:
			fmt.Fprintln(out, i18n.T(lang, "node-doctor.fixed_launchd"))
		case LaunchdReloadedName:
			fmt.Fprintln(out, i18n.T(lang, "node-doctor.fixed_reloaded"))
		case "claude-plugin":
			fmt.Fprintln(out, i18n.T(lang, "node-doctor.fixed_claude_plugin"))
		case legacyAgyLaunchAgentCheck:
			fmt.Fprintln(out, i18n.T(lang, "node-doctor.fixed_agy_legacy_launchagent"))
		default:
			regenerated = append(regenerated, f)
		}
	}
	if len(regenerated) > 0 {
		fmt.Fprintln(out, i18n.T(lang, "node-doctor.fixed_regenerated", i18n.Args{
			"items": strings.Join(regenerated, i18n.T(lang, "node-doctor.list_separator")),
		}))
	}
	fmt.Fprintln(out, i18n.T(lang, "node-doctor.summary", i18n.Args{
		"total": len(rep.Checks), "ok": counts[DoctorOK], "warn": counts[DoctorWarn], "fail": counts[DoctorFail],
	}))
}

func doctorLabel(lang i18n.Lang, status string) string {
	key := map[string]string{
		DoctorOK: "node-doctor.label_ok", DoctorWarn: "node-doctor.label_warn", DoctorFail: "node-doctor.label_fail",
	}[status]
	if key == "" {
		return ""
	}
	return i18n.T(lang, key)
}

// Exported aliases of the unexported wire shapes. An alias declares no
// app-exported-record: the JSON tags and field names stay byte-identical.
type (
	Check   = check
	Report  = report
	Options = options
)
