package nodecmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/builtin"
	"github.com/nwverse/persona/server/internal/agentexec/terminaldetectors"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/errreport/nodeerrors"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/modelrunreg"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/nwverse/persona/server/internal/sysmon"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/tunnel"
	"github.com/nwverse/persona/server/internal/update"
)

// NodeUsage is the node part of the usage, also what `personad node -h` prints.
const NodeUsage = `  personad node --stdio     run the node protocol on stdin/stdout (started by the hub over ssh); with a resident
                           node running on this machine, relay to it instead
  personad node --attach    resident node (launchd, in the login session): serves what --stdio relays, so what it
                           starts can use the login keychain (docs/server/server.md "Persistent node"); set up for tailcat,
                           also reachable by the hub over tailcat
  personad node --attach --supervised
                           the same, run by something other than systemd or launchd that starts it again whenever it
                           exits (a container's entry script, supervisord, runit, s6): the hub can then update it
                           (docs/operations/link.md "Without systemd"). Not for nohup or cron @reboot: nothing restarts those
  personad node tailcat init --hub <key> [--derp-map-url <url>]
                           let the hub reach this machine over tailcat when it cannot ssh here; prints the address
                           for hub.json (docs/server/server.md "Tailcat hole punching")
  personad node tailcat addr
                           print this machine's tailcat address again
  personad node doctor [--json] [--fix]
                           read-only check of this machine's node: node.sock / runtime.sock answer, the generated hook,
                           MCP and plugin files match this binary, the programs they run exist, claude's version, the
                           Mac LaunchAgent's ProcessType, and whether what claude reads at start can be read;
                           --fix rewrites Persona's own generated files, and on a Mac writes ProcessType=Interactive
                           into the LaunchAgent and reloads it (docs/integrations/claude-integration.md "Self-check")
  personad node reset-uid   give this computer a new machine uid (~/.persona/machine-uid): for a virtual machine cloned
                           with another's home directory, which hubs would take for that one (docs/server/mesh.md)
` + agyProfileUsage

// checkNodeStdioArgs accepts what runs the node protocol on stdin/stdout: no argument (as before) or --stdio. Anything
// else is a mistyped subcommand, which would otherwise wait on stdin without a word.
func checkNodeStdioArgs(args []string) error {
	if len(args) == 0 || len(args) == 1 && args[0] == "--stdio" {
		return nil
	}
	return errors.New(i18n.T(i18n.Terminal(), "node-cli.unknown_subcommand", i18n.Args{
		"command": fmt.Sprintf("%q", strings.Join(args, " ")), "program": CommandName(),
	}))
}

// UsageError is a usage mistake: main prints it as it is (no log timestamp) and exits 2 (clitext).
type UsageError = clitext.UsageError

// CommandName is the program's name in what it prints (clitext.CommandName).
func CommandName() string { return clitext.CommandName() }

// Named is a usage text (written with personad) with the program's name as it was run (clitext.Named).
func Named(text string) string { return clitext.Named(text) }

// IsHelpArg: -h or --help.
func IsHelpArg(a string) bool { return clitext.IsHelpArg(a) }

// noExtraArgs refuses arguments after a node subcommand that takes none: reset-uid cannot be undone, so a mistyped
// flag after it must not go ahead as if it were not there.
func noExtraArgs(cmd string, rest []string) error {
	if len(rest) == 0 {
		return nil
	}
	return errors.New(i18n.T(i18n.Terminal(), "node-cli.extra_args", i18n.Args{
		"subcommand": cmd, "arguments": fmt.Sprintf("%q", strings.Join(rest, " ")), "program": CommandName(),
	}))
}

// exitNodeUsage is a usage mistake under `personad node`: the error, the node usage, exit 2.
func exitNodeUsage(err error) {
	fmt.Fprintln(os.Stderr, err)
	fmt.Fprintln(os.Stderr, Named(NodeUsage))
	os.Exit(2)
}

// residentArgs reads what may follow --attach: --supervised and --mac-service, each at most once. Anything else is
// refused rather than ignored: a mistyped flag would leave the node quietly unable to take updates or load its service
// profile.
func residentArgs(args []string) (supervised, macService bool, err error) {
	for _, a := range args {
		switch a {
		case "--supervised":
			if supervised {
				return false, false, fmt.Errorf("node --attach takes only --supervised and --mac-service, not %q (%s node -h for usage)", strings.Join(args, " "), CommandName())
			}
			supervised = true
		case "--mac-service":
			if macService {
				return false, false, fmt.Errorf("node --attach takes only --supervised and --mac-service, not %q (%s node -h for usage)", strings.Join(args, " "), CommandName())
			}
			macService = true
		default:
			return false, false, fmt.Errorf("node --attach takes only --supervised and --mac-service, not %q (%s node -h for usage)", strings.Join(args, " "), CommandName())
		}
	}
	return supervised, macService, nil
}

// residentSigner is this Mac's node signing setting (update.MacSigner): nil without one, or when it cannot be read (logged).
func residentSigner(program string) nodeupdate.Signer {
	s, err := update.MacSignerFromFile(program)
	if err != nil {
		log.Printf("node signing: %v; builds run with the signature they come with", err)
	}
	if s == nil {
		return nil // a nil *Signer in the interface would be a Signer
	}
	return s
}

// residentLogger is the resident's own process logger, over the package log's writer: nodeerrors.Report made that its
// report tee (over the rotating log file under the macOS service, else stderr), so this logger's error lines (tailcat,
// a node update, a reload) become error reports like the rest of the node's.
func residentLogger() *log.Logger { return log.New(log.Writer(), "", log.LstdFlags) }

// runResident is `personad node --attach`: it serves local/SSH relays and optional tailcat connections.
// Deployment and update requests drain idle work before exec retains the Unix listener and run lock.
// supervised describes an external supervisor other than systemd or launchd (nodeupdate.Options): a container's entry
// script, or persona-link's scheduled-task supervisor on Windows, where there is no exec and the supervisor starts the
// new program instead.
func runResident(ctx context.Context, b Build, supervised, macService bool) error {
	if macService {
		rotLog, err := initMacServiceResident()
		if err != nil {
			return err
		}
		defer rotLog.Close()
		log.SetOutput(rotLog)
		defer log.SetOutput(os.Stderr)
	}
	nodeerrors.Report(b.Version) // its error lines become error reports for the manager (internal/errreport/nodeerrors)
	// OTLP export when the environment (or a hub.json here) names a Collector; it never waits on one (internal/telemetry).
	defer telemetry.StartNode(b.Version, telemetry.HubBlock(identity.HomeDir()), log.Printf).Stop()
	stop := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	local := node.DefaultLocalConfig()
	dataDir := local.DataDir
	transport, err := node.OpenResidentTransport(ctx, local)
	if err != nil {
		return err
	}
	defer transport.Close()
	updates := make(chan string, 1)
	tailcatUpdate := make(chan struct{}, 1)
	reload := &node.ResidentReload{}
	reload.SetBundleExit(cancel)
	transport.SetReload(reload)
	var updater *nodeupdate.Manager
	updater = nodeupdate.New(b.Version, func(id string) {
		reload.SetUpdateDraining(id, updater.PendingTarget(id))
		updates <- id
	}, nodeupdate.Options{
		Supervised:              supervised,
		RequireResidentHandover: node.ResidentHandoverSupported,
		RequireRuntimePackages:  len(runtimepkg.Embedded()) > 0,
		Signer:                  residentSigner(b.Program),
	})
	defer updater.Close()
	askTailcatRestart := func() {
		select {
		case tailcatUpdate <- struct{}{}:
		default: // repeated tailcat deploys coalesce while waiting for idle work
		}
	}
	// A build another path put here (the hub's ssh deploy script, deploy.sh, install.sh) with a signing certificate set
	// up on this Mac: signed now, and run again before serving, as a rollback is (docs/operations/mac-node-signing.md).
	signed := !updater.RestartRequired() && updater.SignInstalled(ctx)
	if updater.RestartRequired() || signed {
		check, err := residentReplacementInfo(ctx, updater.Executable(), b.Program)
		if err != nil {
			return err
		}
		files, err := prepareResidentRecovery(transport, check)
		if err != nil {
			return err
		}
		if files == nil {
			return spawnResidentReplacement(updater.Executable(), dataDir, transport, nil, log.Default())
		}
		defer files.Close()
		return files.Exec(updater.Executable(), os.Args, os.Environ())
	}
	node.SetResident(b.Program, b.Version)
	logger := residentLogger()
	stopIdleSleepHold := node.StartIdleSleepHold(ctx, logger)
	defer stopIdleSleepHold()
	// Before anything is served: runners an earlier node process handed over are kept for the first connection to take
	// over, and whatever else a crashed, killed or rolled-back node left is reclaimed, or it would hold its
	// conversation (node/runner_handover.go AdoptOrReclaimRunners).
	node.AdoptOrReclaimRunners(ctx, b.Version, logger.Printf)
	handoverPipe := adoptWindowsHandoverStartup(dataDir, logger)
	node.StartClaudePlugin(ctx, logger) // keeps the Persona plugin for Claude Code installed (node/claudeplugin.go)
	tctx, tstop := context.WithCancel(context.Background())
	defer tstop()
	conns, stopped, err := netdiag.ServeTailcat(tctx, logger, askTailcatRestart)
	if err != nil {
		logger.Printf("tailcat: %v (serving relays over ssh only)", err)
	}
	reload.SetLogger(logger)
	type residentHandover struct {
		files    *node.ResidentFiles
		updateID string
	}
	handover := make(chan residentHandover, 1)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	workerDone := make(chan struct{})
	plan := residentHandoverPlan{
		updater:   updater,
		reload:    reload,
		transport: transport,
		logger:    logger,
		program:   b.Program,
	}
	go func() {
		defer close(workerDone)
		for {
			var reason, updateID string
			select {
			case updateID = <-updates:
				reason = "update"
			case <-tailcatUpdate:
				reason = "tailcat update"
			case <-hup:
				reason = "deployment"
			case <-ctx.Done():
				return
			}
			files, ok, stopWorker := plan.attempt(ctx, reason, updateID)
			if stopWorker {
				return
			}
			if !ok {
				continue
			}
			handover <- residentHandover{files: files, updateID: updateID}
			// The exit hands runner-hosted conversations to the next image instead of stopping them
			// (node/runner_handover.go; a no-op when the exit handover gate is closed).
			node.ArmRunnerHandover(updateID)
			cancel() // only now: idle work is reaped and the listener/backlog and run lock have retained duplicates
			return
		}
	}()
	// Process-level capability registry: register the claude/codex/agy model.run
	// adapters once, before any connection is served. It is read-only afterwards and
	// shared by every connection's Node; the adapters stay stateless and receive the
	// per-connection Node on each request.
	driverRegistry := modelrunreg.NewRegistry()
	// The four built-in terminal family detectors share the same process-level
	// registry. Registration is fixed and unique, so a failure is a programming
	// error; the arbitrator reads this Detectors table at scan time.
	if err := terminaldetectors.RegisterBuiltinTerminalDetectors(driverRegistry); err != nil {
		return fmt.Errorf("register builtin terminal detectors: %w", err)
	}
	// The four built-in driver descriptors own their canonical keys as
	// built-in slots, so a relay runtime claiming the same family is arbitrated
	// to the built-in instead of overwriting it (W7-2c).
	if err := builtin.Register(driverRegistry); err != nil {
		return fmt.Errorf("register builtin driver descriptors: %w", err)
	}
	runtimeHost := node.NewRuntimeHost(b.Version, dataDir, local.RuntimePath)
	// Share the process registry so hello'd extension runtimes bridge into the
	// same dynamic tables the Node and model.run resolve (W7-2c).
	runtimeHost.SetDriverRegistry(driverRegistry)
	configureResidentRuntimeHost(runtimeHost, handoverPipe)
	runtimeHost.EnableAutoCompanions()
	err = node.AttachWithTransport(ctx, func() (*node.Node, error) {
		n, err := node.New(b.Version, node.WithCodexUsageCLI(node.SystemCodexUsageCLI), bindMachineProbes, bindTelemetryRelay, bindStopLoss)
		if err == nil {
			n.SetUpdater(updater)
			n.SetResidentReload(reload)
			n.SetDriverRegistry(driverRegistry)
			n.Program = b.Program
			n.Edition = b.Edition
		}
		return n, err
	}, conns, runtimeHost, transport)
	cancel()
	<-workerDone
	tstop()
	<-stopped
	stopIdleSleepHold()
	select {
	case ho := <-handover:
		defer ho.files.Close()
		if stop.Err() != nil {
			if ho.updateID != "" {
				if rbErr := updater.RollbackKeepCurrent(ho.updateID); rbErr != nil {
					logger.Printf("node update: roll back stopped handover: %v", rbErr)
				}
			}
			return nil // an explicit stop wins over a deployment
		}
		if ho.updateID != "" {
			if err := updater.ArmHandover(ho.updateID); err != nil {
				logger.Printf("node update: arm handover deadline: %v", err)
			}
		}
		if ho.files == nil {
			logger.Printf("restarting on %s", updater.Executable())
			restartErr := spawnResidentReplacement(updater.Executable(), dataDir, transport, runtimeHost, logger)
			if restartErr != nil && ho.updateID != "" {
				_ = updater.RollbackKeepCurrent(ho.updateID)
			}
			return restartErr
		}
		logger.Printf("restarting on %s with the retained attach listener", updater.Executable())
		execErr := ho.files.Exec(updater.Executable(), os.Args, os.Environ())
		if execErr != nil && ho.updateID != "" {
			_ = updater.RollbackKeepCurrent(ho.updateID)
		}
		return execErr
	default:
		return err
	}
}

type residentHandoverPlan struct {
	updater     *nodeupdate.Manager
	reload      *node.ResidentReload
	transport   *node.ResidentTransport
	logger      *log.Logger
	program     string
	preflight   func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error)
	prepare     func(context.Context) error
	prepareExec func(nodeupdate.Check) (*node.ResidentFiles, error)
	announce    func(context.Context) error
	// announceTimeout bounds one announcement's wait for the manager's restart-barrier acknowledgement.
	// Zero uses residentHandoverAckTimeout; tests shorten it.
	announceTimeout time.Duration
}

// residentHandoverAckTimeout is the node-side bound for the restart-barrier acknowledgement. The barrier waits for the
// manager's in-flight calls to drain across the attach/link/WebSocket hops and their lanes; on a busy co-located host
// that drain can take several seconds after the bounded Prepare grace paused admission. The previous hard-coded one
// second fired before the drain finished, closed the connection and lost the preflight report. It matches the 30s
// barrier budget the stdio-to-resident move uses. It is only an upper bound: a completed drain returns immediately and
// cancelling the worker context still aborts at once.
var residentHandoverAckTimeout = 30 * time.Second

// residentHandoverUpdateAttempts is the total handover attempts an update id gets when an acknowledgement was
// abandoned (deadline or closed connection). Deployments and tailcat keep the existing unbounded wait for a serving
// connection; an update is bounded so it stays inside the manager's confirmation window. Vars so tests shorten.
var residentHandoverUpdateAttempts = 2

// attempt runs the idle handover, retrying an acknowledgement the hub connection abandoned once a serving connection
// exists. Deployment and tailcat requests retry without a count cap. An update id gets at most
// residentHandoverUpdateAttempts attempts for a fast closed connection; an acknowledgement deadline is terminal on the
// first attempt so the reported failure stays inside the manager confirmation window. Every terminal outcome rolls the
// update back and reports the real reason.
func (p residentHandoverPlan) attempt(ctx context.Context, reason, updateID string) (files *node.ResidentFiles, handover, stop bool) {
	gen := uint64(0)
	if p.reload != nil {
		gen = p.reload.ServingGen()
	}
	for attemptNo := 0; ; attemptNo++ {
		var announceErr error
		finalUpdateAttempt := updateID != "" && attemptNo+1 >= residentHandoverUpdateAttempts
		files, handover, stop, announceErr = p.run(ctx, reason, updateID, finalUpdateAttempt)
		if stop || handover {
			return
		}
		if announceErr == nil {
			return
		}
		abandoned := node.HandoverAckAbandoned(announceErr)
		// An update deadline already spent the generous ack bound on a drain that did not finish; retrying would
		// repeat the grace plus ack and overrun the manager's confirmation window. It is terminal and reports the
		// real reason (replayed to the reconnecting manager). A fast closed connection is the cheap, retryable drop.
		updateDeadline := updateID != "" && errors.Is(announceErr, context.DeadlineExceeded)
		// run finalized every terminal outcome itself: a non-abandoned failure, an update deadline, or the last attempt.
		if !abandoned || updateDeadline || finalUpdateAttempt {
			return
		}
		// A non-final abandoned update attempt (and every deployment/tailcat attempt) is retried after a serving peer.
		if p.logger != nil {
			p.logger.Printf("resident reload: handover was abandoned; retrying once the hub connection is serving (%s)", reason)
		}
		if p.reload == nil || ctx.Err() != nil {
			p.abortHandover(ctx, updateID, announceErr)
			if ctx.Err() != nil {
				return nil, false, true
			}
			return
		}
		if !p.reload.ServingAfter(gen) {
			if err := p.reload.WaitServingAfter(ctx, gen); err != nil {
				p.abortHandover(ctx, updateID, announceErr)
				return nil, false, true
			}
		}
		if p.logger != nil {
			p.logger.Printf("resident reload: retrying the idle restart (%s)", reason)
		}
		gen = p.reload.ServingGen()
	}
}

// abortHandover keeps the current executable after a handover cannot proceed: records the failure for the node update
// state and tells the manager the real reason, or rolls the staged replacement back when reportErr is nil. It is a
// no-op for a deployment/tailcat request (updateID == "").
func (p residentHandoverPlan) abortHandover(ctx context.Context, updateID string, reportErr error) {
	if updateID == "" || p.updater == nil {
		return
	}
	if p.reload != nil {
		p.reload.SetUpdateDraining("", "")
	}
	if reportErr != nil {
		p.updater.PreflightFailed(updateID, reportErr)
		if p.reload != nil {
			p.reload.ReportUpdatePreflightFailure(ctx, updateID, reportErr)
		}
		return
	}
	if err := p.updater.RollbackKeepCurrent(updateID); err != nil && p.logger != nil {
		p.logger.Printf("node update: roll back refused handover: %v", err)
	}
}

func (p residentHandoverPlan) run(ctx context.Context, reason, updateID string, final bool) (files *node.ResidentFiles, handover, stop bool, announceErr error) {
	if updateID != "" {
		target := p.updater.PendingTarget(updateID)
		if err := p.updater.BeginDrain(updateID); err != nil {
			p.logger.Printf("node update: begin drain: %v", err)
		}
		p.reload.ReportUpdateDraining(ctx, updateID, target)
	}
	// A build a deployment or tailcat put in place runs signed too; an update's commit signed its own.
	p.updater.SignInstalled(ctx)
	abortKeepCurrent := func(reportErr error) {
		p.abortHandover(ctx, updateID, reportErr)
	}
	preflightFn := p.preflight
	if preflightFn == nil {
		preflightFn = preflightResidentReplacement
	}
	check, err := preflightFn(ctx, p.logger, p.updater.Executable(), p.program)
	if err != nil {
		abortKeepCurrent(err)
		return nil, false, false, nil
	}
	// The exit's snapshot lists herdr panes only for a replacement that takes them over (node/sessionhost_herdr.go).
	node.SetHandoverTargetPTY(check != nil && check.PTYHandover)
	p.logger.Printf("restart asked for (%s): draining idle work while attach remains available", reason)
	prepareFn := p.prepare
	if prepareFn == nil {
		prepareFn = p.reload.Prepare
	}
	if err := prepareFn(ctx); err != nil {
		abortKeepCurrent(nil)
		return nil, false, true, nil
	}
	// Windows hands nothing over: its supervisor starts the new program as a new process (nodeupdate.Restart).
	if node.ResidentHandoverSupported {
		prepareExecFn := p.prepareExec
		if prepareExecFn == nil {
			prepareExecFn = p.transport.PrepareExec
		}
		var err error
		if files, err = prepareExecFn(*check); err != nil {
			p.reload.Resume()
			abortKeepCurrent(err)
			p.logger.Printf("resident reload: cannot retain the attach listener; keeping the current node: %v", err)
			return nil, false, false, nil
		}
	}
	if ctx.Err() != nil {
		files.Close()
		abortKeepCurrent(nil)
		return nil, false, true, nil
	}
	announceFn := p.announce
	if announceFn == nil {
		announceFn = p.reload.Announce
	}
	ackTimeout := p.announceTimeout
	if ackTimeout <= 0 {
		ackTimeout = residentHandoverAckTimeout
	}
	announceCtx, end := context.WithTimeout(ctx, ackTimeout)
	err = announceFn(announceCtx)
	end()
	if err != nil {
		files.Close()
		p.reload.Resume()
		p.reload.CancelAnnouncement()
		handoverErr := fmt.Errorf("resident reload handover was not acknowledged: %w", err)
		p.logger.Printf("resident reload: handover was not acknowledged; keeping the current node: %v", err)
		// A retryable abandoned acknowledgement on a non-final update attempt keeps the staged update for the
		// retry. Every terminal outcome rolls back and reports here: a non-abandoned error, an update ack deadline
		// (the drain already consumed the generous bound and must not overrun the manager window), or the last
		// attempt.
		updateDeadline := updateID != "" && errors.Is(err, context.DeadlineExceeded)
		if final || updateDeadline || !node.HandoverAckAbandoned(err) {
			abortKeepCurrent(handoverErr)
		}
		return nil, false, false, err
	}
	return files, true, false, nil
}

// markRestart leaves the restart mark for a node that starts again as a new process (no exec keeps its sockets):
// hooks dialing in the gap wait a few seconds for it (nodeclient/restartmark.go).
func markRestart(logger *log.Logger) {
	if err := node.MarkRestart(); err != nil {
		logger.Printf("restart mark: %v", err)
	}
}

// runNodeTailcat is `personad node tailcat init|addr`.
func runNodeTailcat(ctx context.Context, args []string) error {
	if len(args) == 0 {
		exitNodeUsage(errors.New(i18n.T(i18n.Terminal(), "node-cli.tailcat_subcommand_required", i18n.Args{"program": CommandName()})))
	}
	switch args[0] {
	case "addr":
		if err := noExtraArgs("tailcat addr", args[1:]); err != nil {
			exitNodeUsage(err)
		}
		addr, err := netdiag.TailcatAddr()
		if err != nil {
			return err
		}
		fmt.Println(addr)
		return nil
	case "init":
		fs := flag.NewFlagSet("tailcat init", flag.ContinueOnError)
		hubKey := fs.String("hub", "", "the hub's `key`: what "+CommandName()+" hub tailcat-key prints on the hub's machine")
		derpMap := fs.String("derp-map-url", "", "a DERP map of your own relays instead of Tailscale's public ones")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			exitNodeUsage(errors.New(i18n.T(i18n.Terminal(), "node-cli.tailcat_init_extra_args", i18n.Args{
				"arguments": fmt.Sprintf("%q", strings.Join(fs.Args(), " ")), "program": CommandName(),
			})))
		}
		if *hubKey == "" {
			return fmt.Errorf("--hub is required: run `%s hub tailcat-key` on the hub's machine", CommandName())
		}
		ictx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		k, err := tunnel.InitNodeKey(ictx, tunnel.NodeKeyPath(), *hubKey, *derpMap)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "set up %s (DERP region %d). In the hub's hub.json, this machine's entry gets\n"+
			"  \"tailcat_addr\": the line below (a secret: it lets the hub's key in)\n"+
			"then restart the resident node here (scripts/deploy/node-launchd.sh install) and the hub.\n", tunnel.NodeKeyPath(), k.RegionID)
		fmt.Println(k.Addr())
		return nil
	}
	exitNodeUsage(errors.New(i18n.T(i18n.Terminal(), "node-cli.unknown_tailcat_subcommand", i18n.Args{
		"command": fmt.Sprintf("%q", args[0]), "program": CommandName(),
	})))
	return nil
}

// sysmonMaxCount caps `sysmon [n]` at a day of 10-second samples: a bigger n never ends in practice, and the
// largest ints overflowed n+1 in the summary.
const sysmonMaxCount = 8640

// sysmonCount reads `sysmon [n]`: how many samples after the first, 3 when not given.
func sysmonCount(args []string) (int, error) {
	if len(args) == 0 {
		return 3, nil
	}
	n, err := strconv.Atoi(args[0])
	if len(args) > 1 || err != nil || n < 0 {
		return 0, fmt.Errorf("usage: %s sysmon [n]   (n: how many 10-second samples after the first, 0 or more)", CommandName())
	}
	if n > sysmonMaxCount {
		return 0, fmt.Errorf("%s sysmon: n is at most %d (a day of 10-second samples), not %d", CommandName(), sysmonMaxCount, n)
	}
	return n, nil
}

// sysmonSamples calls sample 1 + n times, one `every` apart, and says how many it took: fewer when ctx ends
// (Ctrl-C), which also cuts the wait in between short.
func sysmonSamples(ctx context.Context, n int, every time.Duration, sample func()) int {
	taken := 0
	for i := 0; i <= n && ctx.Err() == nil; i++ {
		if i > 0 {
			t := time.NewTimer(every)
			select {
			case <-ctx.Done():
				t.Stop()
				return taken
			case <-t.C:
			}
		}
		sample()
		taken++
	}
	return taken
}

// runSysmon shows what a node would report (docs/server/machines.md), and the CPU time it took: how the collection cost
// in the docs was measured.
func runSysmon(ctx context.Context, n int) {
	enc := json.NewEncoder(os.Stdout)
	start := time.Now()
	_ = enc.Encode(sysmon.ReadSystem(ctx))
	fmt.Printf("system info: %v\n", time.Since(start).Round(time.Millisecond))
	c := sysmon.NewCollector(ctx)
	defer c.Close()
	cpu0 := osproc.CPUTime()
	began := time.Now()
	var took, health time.Duration
	home, _ := os.UserHomeDir()
	paths := netdiag.HealthPaths(home, identity.DataDir(home), nil)
	taken := sysmonSamples(ctx, n, 10*time.Second, func() {
		t := time.Now()
		s := c.Sample(t)
		took += time.Since(t)
		// the machine problems (docs/server/machines.md "Health problems"): a node reads them every third sample
		t = time.Now()
		s.Problems = sysmon.Health(paths)
		health += time.Since(t)
		_ = enc.Encode(s)
	})
	if taken == 0 {
		fmt.Println("0 samples: stopped before the first")
		return
	}
	cpu := osproc.CPUTime() - cpu0
	wall := time.Since(began)
	fmt.Printf("%d samples: %v each; %s CPU %v over %v (%.3f%%), not counting iostat / vm_stat on macOS\n",
		taken, (took / time.Duration(taken)).Round(time.Microsecond), CommandName(), cpu.Round(time.Millisecond), wall.Round(time.Second),
		100*cpu.Seconds()/wall.Seconds())
	fmt.Printf("machine problems: %v each read\n", (health / time.Duration(taken)).Round(time.Microsecond))
}

// resetMachineUID makes a new ~/.persona/machine-uid; the node picks it up when it starts again.
func resetMachineUID() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	uid, err := node.ResetMachineUID(identity.DataDir(home))
	if err != nil {
		return err
	}
	fmt.Println(uid)
	fmt.Fprintln(os.Stderr, i18n.T(i18n.Terminal(), "node-cli.reset_uid"))
	return nil
}
