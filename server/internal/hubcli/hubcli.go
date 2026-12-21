// Package hubcli is the hub's command line: `persona-hub <command>` (cmd/persona-hub) and `personad hub <command>`
// (cmd/personad, the compatibility entry) run the same code. It links only the hub's side (docs/server/server.md
// "Programs"): the manager's commands are internal/managercli's.
package hubcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// Usage is the hub's commands, as `personad hub …` (clitext.Named puts the program's name in).
const Usage = `  personad hub [run]        run the hub (config ~/.persona/hub.json); behind its edge on Linux and macOS, which
                           holds the ports and switches to a new binary with no restart (docs/operations/hub-restart.md "Blue-green switching")
  personad hub switch [--binary <path>] [--prev <path>] [--timeout 8m] [--hub-only] [--allow-client-incompat] | --to <slot> [--timeout 8m] [--hub-only] | --hold | --unhold | --status
                           have the running edge start <path> (default: the program the hub runs now, personad or
                           persona-hub) and switch to it once it is up, waiting at most --timeout; in external-slots mode,
                           --to <slot> activates a registered standby slot, --hold queues new connections ahead of stopping
                           the old container, and --unhold resumes routing; --status only says what serves now; exit 0
                           switched, 1 it did not (the hub serves on), 3 no edge here (restart the service instead)
                           --hub-only skips requesting an idle reload of this hub's resident node
                           --allow-client-incompat overrides the registered-client compatibility warning during admission
  personad hub setup [--yes] [--listen :18660] [--tls :18662] [--outside] [--no-service | --manager-service] [--json]
                    [--lang en|zh-Hans|ja]
                                           set this machine up as the hub: hub.json, database, service, pairing (docs/assistant/onboarding.md);
                                           --lang: a new hub's language until a device says one (default PERSONA_INSTALL_LANG, set by install.sh);
                                           --manager-service: an existing hub's built-in manager becomes a service of its own (a new one has that);
                                           PERSONA_SPLIT_PROGRAMS=0 keeps its services on personad (not persona-hub, persona-manager)
                                           and stays in their units until setup runs again without it (an installed Mac stays on personad)
  personad hub pair [--legacy | --android] print a pairing QR code and optional Android download link
  personad hub pair --machine <id> [--add [--name <name>]]
                                           print a pairing link for that link machine's persona-link (docs/operations/link.md);
                                           --add adds it to hub.json first when it is not there
  personad hub pair --peer  print a code another hub pairs with this one by (hub mesh, docs/server/mesh.md)
  personad hub peer add <code>|-   pair this hub with the hub whose code it is
  personad hub peer list           the paired hubs and the ones found on the LAN
  personad hub peer remove <hub_id>
                           unpair a hub (its credential is revoked on both sides)
  personad hub peer center [<hub_id>] [--confirm]   make that hub (this one by default) the group's center
  personad hub doctor       check the hub's configuration, network and certificates (read only)
  personad hub tls status [--json] | rotate --prepare [--cert <path> --key <path>] | --commit | --abort [--json]
                           inspect or smoothly rotate the hub's pinned TLS SPKI key pair (fp_next dual-key flow)
  personad hub node revoke <machine-id> [--reason <text>] [--json] | unrevoke <machine-id> [--json] | revoked [--json]
                           immediately revoke or unrevoke a compromised node (old credentials stay permanently revoked)
  personad hub trace [<id> | --recent] [--nodes] [--limit N] [--json]
                           inspect causal trace spans across the hub, connected managers, and optionally nodes (read only)
  personad hub provenance list|history|rollback|staged|approve|reject ...
                           inspect artifact provenance versions, review staged automated overwrites, and roll back snapshots
  personad hub admin …      the admin UI on this machine: access <scope>, reset-password, setup-code (docs/operations/admin.md)
  personad hub manager-mode [child|service]
                           the built-in manager: started by the hub (child, the default) or a service of its own;
                           show it, or set it in hub.json (taken at the hub's next start: personad hub switch)
  personad hub manager-code a one-time code that binds the built-in manager's own service to this hub
                           (service mode; persona-manager join --builtin, docs/assistant/managers.md)
  personad hub assistant-token  print a new bus token for an assistant run elsewhere (hub.json assistant.external)
  personad hub component-token <id> [name]
                           issue or rotate a component bus token and print it
  personad hub carrier-token [id] [name]
                           issue or rotate a carrier bus token and print it (default ID: carrier)`

// Word is how the hub's commands are typed after the program's name in what they print: "hub " for personad
// (`personad hub run`), "" for persona-hub (`persona-hub run`), which sets it.
var Word = "hub "

// Help is the usage text -h prints, and an unknown command after saying so, printed as it is: persona-hub sets its
// own, written with its name (so what it says about personad stays personad). Empty: the hub's commands as
// `personad hub …`, with the program's name in (helpText).
var Help string

func init() {
	hub.RegisterLiveNodeModuleFeature("module.engines-extra")
}

func helpText() string {
	if Help != "" {
		return Help
	}
	return clitext.Named("usage:\n" + Usage)
}

// Hub runs `hub <args…>`: args[0] is the command (run when there is none). Setup that stopped exits 1 (the step that
// stopped said why).
func Hub(ctx context.Context, build update.Build, args []string) error {
	sub := "run"
	if len(args) > 0 {
		sub = args[0]
	}
	rest := []string{}
	if len(args) > 1 {
		rest = args[1:]
	}
	if clitext.IsHelpArg(sub) || sub == "help" { // asked for: the usage on stdout and exit 0, as `persona-hub hub -h`
		fmt.Println(helpText())
		return nil
	}
	switch sub {
	case "run":
		if len(rest) > 0 { // a flag such as --listen would otherwise be dropped and a hub started on hub.json's port
			return clitext.UsageError("usage: " + clitext.CommandName() + " " + Word + "[run]")
		}
		return hub.Serve(ctx, build)
	case "edge": // standalone external-slots edge container (deploy/docker/compose.yaml)
		edgeUsage := "usage: " + clitext.CommandName() + " " + Word + "edge --external-slots"
		fs := flag.NewFlagSet(Word+"edge", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		external := fs.Bool("external-slots", false, "accept externally registered slots over the control socket")
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Println(edgeUsage)
				return nil
			}
			return clitext.UsageError(edgeUsage)
		}
		if fs.NArg() > 0 || !*external {
			return clitext.UsageError(edgeUsage)
		}
		return hub.ServeExternalEdge(ctx, build)
	case "slot": // the hub as its edge runs it (hub_edge.go), or an externally registered container slot (--register)
		if len(rest) == 0 {
			return hub.RunSlot(ctx, build)
		}
		slotUsage := "usage: " + clitext.CommandName() + " " + Word + "slot [--register --slot <name> [--standby]]"
		fs := flag.NewFlagSet(Word+"slot", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		register := fs.Bool("register", false, "register with an external-slots edge over the control socket")
		slotName := fs.String("slot", "", "slot name to register (default PERSONA_HUB_SLOT)")
		standby := fs.Bool("standby", false, "register as standby even if no active slot is serving")
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Println(slotUsage)
				return nil
			}
			return clitext.UsageError(slotUsage)
		}
		if fs.NArg() > 0 {
			return noArguments("slot")
		}
		if !*register {
			return clitext.UsageError(slotUsage)
		}
		name := *slotName
		if name == "" {
			name = os.Getenv(hubedge.EnvSlot)
		}
		if name == "" {
			return clitext.UsageError(clitext.CommandName() + " " + Word + "slot --register requires --slot <name>")
		}
		return hub.RunRegisteredSlot(ctx, build, name, *standby)
	case "preflight": // verified candidate used by the Hub updater
		if len(rest) == 1 && rest[0] == "--export" {
			policy, err := upgrade.PublishedHubPolicy()
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(struct {
				Protocol          int             `json:"protocol"`
				MinClientProtocol int             `json:"min_client_protocol"`
				MinAppBuild       int             `json:"min_app_build"`
				HubPreflight      json.RawMessage `json:"hub_preflight"`
			}{proto.Protocol, proto.MinClientProtocol, proto.MinAppBuild, policy})
		}
		if len(rest) != 0 && (len(rest) != 1 || rest[0] != upgrade.PreflightDatabaseLedgerArg) {
			return noArguments(sub)
		}
		return upgrade.ServeHubPreflight(ctx, os.Stdin, os.Stdout, build.Number)
	case "switch":
		return runHubSwitch(rest)
	case "publish-packages": // deploy.sh passes its verified build directory
		if len(rest) != 1 {
			return usageError("hub publish-packages requires one staging directory")
		}
		preflight, err := upgrade.PublishedHubPolicy()
		if err != nil {
			return err
		}
		return update.PublishPackages(rest[0], identity.NodeBinaryDir(), build, preflight)
	case "sync-local-node": // deploy.sh can restart a Hub without an edge
		if len(rest) != 0 {
			return noArguments(sub)
		}
		return hub.SyncLocalNode(ctx, build.Version, build.Number)
	case "doctor":
		if len(rest) != 0 {
			return noArguments("doctor")
		}
		return doctor(ctx, os.Stdout)
	case "tls":
		return TLS(ctx, rest, os.Stdout)
	case "node":
		return Node(ctx, rest, os.Stdout)
	case "trace":
		return Trace(ctx, rest, os.Stdout)
	case "provenance":
		return Provenance(ctx, rest, os.Stdout)
	case "pair":
		return pair(ctx, rest)
	case "setup": // docs/assistant/onboarding.md 4.1
		err := hub.SetupCommand(ctx, rest, os.Stdout, os.Stderr)
		if errors.Is(err, hub.ErrSetupStopped) {
			os.Exit(1) // the step that stopped said why
		}
		return err
	case "admin":
		return hub.AdminCommand(ctx, rest, os.Stdin, os.Stdout, os.Stderr)
	case "peer":
		return hub.PeerCommand(ctx, rest, os.Stdin, os.Stdout)
	case "manager-mode": // the built-in manager: started by the hub (child) or a service of its own (service)
		return hub.ManagerMode(rest, os.Stdout)
	case "manager-code": // a one-time code that binds the built-in manager's own service (persona-manager join --builtin)
		if len(rest) != 0 {
			return noArguments("manager-code")
		}
		return hub.ManagerCode(ctx, os.Stdout)
	case "assistant-token": // a token for an assistant run elsewhere (hub.json assistant.external, docs/assistant/assistant.md)
		if len(rest) != 0 {
			return noArguments("assistant-token")
		}
		return hub.AssistantToken(ctx, os.Stdout)
	case "component-token", "carrier-token":
		return peerToken(ctx, sub, rest, os.Stdout, hub.PeerToken)
	}
	return clitext.UsageError(fmt.Sprintf("unknown %scommand %q\n%s", Word, sub, helpText()))
}

func doctor(ctx context.Context, out io.Writer) error {
	if err := hub.Doctor(ctx, out); err != nil {
		return err
	}
	if st, err := hubedge.Status(hub.ControlPath()); err == nil && st.EdgeReplaced {
		fmt.Fprintln(out, i18n.T(i18n.Terminal(), "hub-cli.edge_replaced"))
	}
	return nil
}

// noArguments is the usage mistake of arguments after a command that takes none.
func noArguments(command string) error {
	return clitext.UsageError(clitext.CommandName() + " " + Word + command + " takes no arguments")
}

// UpdateWatch is `update-watch <pending.json>`: the old binary's watchdog over the hub's own update.
func UpdateWatch(ctx context.Context, args []string) error { return runUpdateWatch(ctx, args) }

// pair is `hub pair`: an argument mistake is a clitext.UsageError (exit 2), found before hub.json is read; ctx (the
// command's, Ctrl-C) ends the wait for the hub.
func pair(ctx context.Context, args []string) error {
	l := i18n.Terminal()
	flags := flag.NewFlagSet(Word+"pair", flag.ContinueOnError)
	legacy := flags.Bool("legacy", false, i18n.T(l, "hub-cli.pair_flag_legacy"))
	android := flags.Bool("android", false, i18n.T(l, "hub-cli.pair_flag_android"))
	machine := flags.String("machine", "", i18n.T(l, "hub-cli.pair_flag_machine"))
	add := flags.Bool("add", false, i18n.T(l, "hub-cli.pair_flag_add"))
	name := flags.String("name", "", i18n.T(l, "hub-cli.pair_flag_name"))
	peer := flags.Bool("peer", false, i18n.T(l, "hub-cli.pair_flag_peer"))
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return clitext.UsageError(pairUsage()) // flag printed what was wrong and the flags
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case flags.NArg() != 0:
		return clitext.UsageError(fmt.Sprintf("%s takes no positional arguments (got %q)\n%s", pairCommand(), flags.Arg(0), pairUsage()))
	case *peer && (set["machine"] || *legacy || *android || *add || set["name"]):
		return clitext.UsageError("--peer cannot be combined with --machine, --legacy, --android, --add or --name\n" + pairUsage())
	case *peer:
		return hub.PairPeer(ctx)
	case set["machine"] && *machine == "":
		return clitext.UsageError("--machine needs a machine id\n" + pairUsage())
	case *machine != "" && (*legacy || *android):
		return clitext.UsageError("--machine cannot be combined with --legacy or --android\n" + pairUsage())
	case (*add || *name != "") && *machine == "":
		return clitext.UsageError("--add and --name go with --machine\n" + pairUsage())
	case *name != "" && !*add:
		return clitext.UsageError("--name goes with --add\n" + pairUsage())
	case *legacy && *android:
		return clitext.UsageError("--android needs a temporary token, so it cannot be combined with --legacy\n" + pairUsage())
	case *machine != "":
		return hub.PairMachine(ctx, *machine, *add, *name)
	}
	return hub.Pair(ctx, *legacy, *android)
}

func pairCommand() string { return commandName() + " " + Word + "pair" }

// pairUsage is `hub pair`'s three forms.
func pairUsage() string {
	c := pairCommand()
	return "usage: " + c + " [--legacy | --android]\n" +
		"       " + c + " --machine <id> [--add [--name <name>]]\n" +
		"       " + c + " --peer"
}

func usageError(s string) error { return clitext.UsageError(s) }

func commandName() string { return clitext.CommandName() }
