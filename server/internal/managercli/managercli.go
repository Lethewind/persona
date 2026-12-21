// Package managercli is the managers' command line: `persona-manager <command>` (cmd/persona-manager) and personad's
// `assistant`, `manager …` and `hub tailcat-key` (cmd/personad, the compatibility entry) run the same code. It links
// only the manager's side (docs/server/server.md "Programs"): the hub's commands are internal/hubcli's.
package managercli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/manager"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/memguard"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procs"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/tunnel"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

func init() {
	extmgr.ProvideLocalUsage(usagemeterlocal.PrepareLocalUsage)
}

// Assistant is `assistant [drop-shared-tables … | north-star … | search-reindex | owner-utterances backfill|triage …]`: the
// built-in manager on the hub's bus (the hub starts it, token on stdin), the cleanup of its old tables in the hub's
// database (docs/server/server.md "The default manager's own database"), its north-star readout, its chat search index
// emptied to be read again (docs/assistant/assistant.md "Chat search (#6282)"), or the backfill of the queue of the
// owner's own words (docs/assistant/owner-utterances.md).
func Assistant(ctx context.Context, build update.Build, args []string, stdin io.Reader) error {
	if len(args) > 0 && args[0] == "drop-shared-tables" {
		return assistant.DropSharedCommand(ctx, args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "north-star" {
		return assistant.NorthStarCommand(ctx, args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "search-reindex" {
		return assistant.SearchReindexCommand(ctx, args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "owner-utterances" {
		return ownerUtterances(ctx, args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 {
		return clitext.UsageError("usage: " + clitext.CommandName() + " assistant [drop-shared-tables [--yes] | north-star [--date D] [--split T] [--tz Z] | search-reindex | owner-utterances backfill --since T --until T [--dry-run] [--sample N] | owner-utterances triage --since T --until T (--dry-run --model-file F | [--max-new N] [--rows]) | owner-utterances correct --line ID (--task T | --not-task)]")
	}
	// What a parent left inheritable (an older hub's listening socket) stops here, not in every node, extension and
	// agent the manager starts. Here, not in main: the sandbox's launcher hands its descriptors on by exec.
	osproc.SealInherited()
	// A service of its own starts again in place (manager.RunBuiltin: a new binary, a new token): what the previous
	// image started is this one's child then, and only this reaps it.
	osproc.ReapInherited()
	procs.AtStart() // the hub's cap (or its own, as a service of its own), out of what the manager starts
	// A soft memory limit from the container's, and snapshots of where the memory went past a threshold
	// (docs/operations/profiling.md "Memory guard"): a runaway manager no longer takes its extensions down first.
	memguard.Start(ctx, "assistant", filepath.Join(identity.HomeDir(), "logs", "diagnostics"), log.Printf)
	// OTLP export when the environment or hub.json's "telemetry" names a Collector (internal/telemetry); the computers'
	// names are added once the extensions' manager knows them (extmgr.Manager.Run).
	defer telemetry.Start("persona-manager", build.Version, telemetry.HubBlock(identity.HomeDir()), nil, log.Printf).Stop()
	deploy := identity.Getenv("PERSONA_ASSISTANT_DEPLOY")
	if deploy == assistant.DeployService {
		// A service of its own (its unit says so): on its binding, waiting when the hub refuses it. Not bound is a
		// configuration mistake: exit 2, which its unit does not restart.
		state := upgrade.InstallStateAt(identity.HomeDir())
		err := manager.RunBuiltinWithCutover(ctx, build, os.Stdout, func() error {
			return state.AdmitBuiltin(build.Number)
		}, state.DrainBuiltin)
		var ce manager.ConfigError
		if errors.As(err, &ce) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return err
	}
	if deploy == "child" {
		if err := upgrade.InstallStateAt(identity.HomeDir()).AdmitBuiltin(build.Number); err != nil {
			return err
		}
	}
	var stdinClosed <-chan struct{}
	if stdin != nil && strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_TOKEN")) == "" {
		w := &eofNotifyReader{src: stdin, done: make(chan struct{})}
		stdin = w
		stdinClosed = w.done
	}
	err := runAssistantMain(ctx, build, stdin)
	if errors.Is(err, bus.ErrSuperseded) {
		log.Printf("assistant: superseded by a newer bus connection; standing by until stopped")
		select {
		case <-ctx.Done():
			return nil
		case <-stdinClosed:
			return nil
		}
	}
	return err
}

// runAssistantMain runs the assistant process (overridden in tests).
var runAssistantMain = assistant.Main

type eofNotifyReader struct {
	src  io.Reader
	once sync.Once
	done chan struct{}
}

func (r *eofNotifyReader) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	if err != nil {
		r.once.Do(func() { close(r.done) })
	}
	return n, err
}

// Manager is `manager join|run|install|uninstall|status …`: a manager made in the app (docs/assistant/managers.md).
// A usage mistake prints the usage and exits 2, -h exits 0, and a configuration mistake exits 2: restarting cannot fix
// it, so its service does not (RestartPreventExitStatus=2).
func Manager(ctx context.Context, build update.Build, args []string) error {
	err := manager.Main(ctx, build, args, os.Stdout)
	if code, done := managerExit(err, os.Stderr); done {
		os.Exit(code)
	}
	return err
}

// managerExit is how Manager ends on err: a usage mistake prints what was wrong (a flag's message, when it says) and
// the usage on stderr with exit 2, -h exits 0, a configuration mistake prints it with exit 2. done false: err is the
// caller's to report.
func managerExit(err error, stderr io.Writer) (code int, done bool) {
	var ce manager.ConfigError
	switch {
	case errors.Is(err, manager.ErrUsage):
		if err != manager.ErrUsage { // it says what was wrong
			fmt.Fprintln(stderr, err)
		}
		fmt.Fprint(stderr, clitext.Named(manager.Usage(i18n.Terminal())))
		return 2, true
	case errors.Is(err, manager.ErrHelp):
		return 0, true
	case errors.As(err, &ce):
		fmt.Fprintln(stderr, err)
		return 2, true
	}
	return 0, false
}

// TailcatKey prints the built-in manager's tailcat key, made the first time: the computers reached over tailcat trust
// it (it dials them; managerconf.OwnFile, docs/assistant/managers.md). command is how it was typed ("tailcat-key",
// personad's "hub tailcat-key").
func TailcatKey(command string, args []string) error {
	if len(args) > 0 {
		return clitext.UsageError(clitext.CommandName() + " " + command + " takes no arguments")
	}
	k, err := tunnel.LoadOrCreateHubKey(managerconf.OwnFile(identity.HomeDir(), managerconf.TailcatKey))
	if err != nil {
		return err
	}
	fmt.Println(k.Public())
	return nil
}
