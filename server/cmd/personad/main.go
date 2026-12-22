// Command personad is the Persona server: hub, node, hook and mcp modes in one binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/agentsend"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/chatexport"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kbcli"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/nodecmd"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/operations/dr"
	"github.com/nwverse/persona/server/internal/outboxcli"
	"github.com/nwverse/persona/server/internal/quotacli"
	"github.com/nwverse/persona/server/internal/recordingcli"
	"github.com/nwverse/persona/server/internal/selfprofile"
	"github.com/nwverse/persona/server/internal/settingscli"
	"github.com/nwverse/persona/server/internal/todocli"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/extension/sourcevalidate"
	"github.com/nwverse/persona/server/internal/hubcli"
	"github.com/nwverse/persona/server/internal/managercli"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/relay"
	"github.com/nwverse/persona/server/internal/shareproxy"
	"github.com/nwverse/persona/server/internal/supervise"
	"github.com/nwverse/persona/server/internal/update"
)

// What the build wrote in (-X): the version for people, and for updates (docs/operations/hub-update.md) the channel
// (release / docker / dev), the build number (UTC YYYYMMDDHHMM), where the publisher's dl/ is, the commit it was
// built from ("-dirty" after it with changes not committed: a release has to contain it to be installed by itself),
// and for the Docker image the image it was built as (where to look for newer ones).
var (
	version   = "dev"
	channel   = ""
	build     = ""
	updateURL = ""
	commit    = ""
	image     = ""
)

func buildInfo() update.Build {
	b := update.Make(version, channel, build, updateURL)
	b.Commit, b.Image = commit, image
	return b
}

func usageText() string {
	return `usage:
` + nodecmd.LaunchUsage + `
` + hubcli.Usage + `
  personad hub tailcat-key  print the built-in manager's tailcat key (created the first time), for "node tailcat init --hub"
  personad assistant        the assistant (the Persona tab's) as its own process on the hub's bus; the hub starts it
                           unless hub.json says assistant.external (token: stdin or PERSONA_ASSISTANT_TOKEN)
  personad assistant drop-shared-tables [--yes]  drop the built-in manager's old tables from the hub's database, once
                           its data moved into its own (without --yes: list them)
  personad assistant north-star [--date YYYY-MM-DD] [--split RFC3339] [--tz Area/City] [--brief en] [--weekly]
                           read the interruption and availability north star from the databases, read-only
  personad assistant search-reindex  empty the built-in manager's chat search index: it reads its chats again from
                           the start (personad manager search-reindex for a manager made in the app)
  personad assistant owner-utterances backfill --since RFC3339 --until RFC3339 [--dry-run] [--sample N]
                           fill the queue of the owner's own words for a window from what the manager stores;
                           --dry-run: read-only, print the counts (docs/assistant/owner-utterances.md)
  personad manager join|run|install|uninstall|status|search-reindex
                           another manager made in the app: trade its install code, run it, install it as a service
                           (docs/assistant/managers.md; personad manager for the details)
` + nodecmd.NodeUsage + `
` + nodecmd.Usage() + `
  personad share-http --listen <address> --upstream <loopback HTTP origin> --public-origin <HTTP sharing origin> --hub-config <private configuration>
                           isolated anonymous sharing ingress on a separate unprivileged port (docs/server/agent-sharing.md)
  personad relay [config]   run the push relay (config ~/.persona/relay.json): pushes for hubs without the app's APNs
                           key, payloads sealed to the phone (docs/operations/push-relay.md)
  personad supervise [--manager-only [--hub <hub address>]]
                           the hub and the built-in manager side by side in one container, each started again when it
                           stops (the hub image runs it; docs/operations/docker.md)
` + builtinext.ProgramUsage("personad") + `  personad extension …      extensions on the hub's machine: list, install, upgrade, rollback, enable, disable, config,
                           secret, uninstall, markets (docs/extensions/extensions.md "Command line"; personad extension for the details;
                           also personad ext …, and personad plugin … as before)
` + nodecmd.SysmonUsage + `
` + outboxcli.Usage + `
` + todocli.Usage + `
` + chatexport.Usage + `
` + recordingcli.Usage + `
` + agentsend.Usage + `
` + quotacli.Usage + `
` + hubcli.PoolUsage + `
  personad kb put-doc --id <id> --title <title> --body <text>|--body-file <path|-> [options]
                           write a controlled knowledge-base document as the owner through this machine's Persona node
                           (no token; personad kb put-doc -h; docs/assistant/knowledge.md "Command line")
  personad settings …        list, inspect or change assistant settings and Labs (personad settings -h)
  personad settings fonts …  inspect, preview or apply shared Web font choices (personad settings fonts -h)
  personad backup create|inspect|verify|restore …
                           verified whole-install backup and staged recovery (personad backup <command> -h)
  personad dr keygen|backup|verify|status …
                           encrypted online disaster-recovery backup, isolated verification and status (personad dr <command> -h)
  personad profile export …
                           ` + i18n.T(i18n.Terminal(), "profile-cli.short") + ` (personad profile help)
  personad release manifest|verify|check-next …
                           the publisher's release manifest and checks (scripts/release/publish.sh, docs/operations/hub-update.md "Public publishing")
  personad update-watch <pending>
                           the watchdog the hub starts over its own update (docs/operations/hub-update.md "Updating")
  personad upgrade check   check this build against the local Hub databases (read only)
  personad trace [<id> | --recent] [--nodes] [--limit N] [--json]
                           inspect causal trace spans across the hub, connected managers, and optionally nodes (read only)
  personad version [-v]     the version; -v adds the channel and build number`
}

func isHelpArg(a string) bool {
	return nodecmd.IsHelpArg(a) || a == "-help" || a == "help"
}

func main() {
	modelhttp.SetVersion(version)
	hubclient.SetVersion(version)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, named(usageText()))
		os.Exit(2)
	}
	if isHelpArg(os.Args[1]) { // asked for: stdout and exit 0, as persona-hub and persona-manager
		if len(os.Args) > 2 {
			fmt.Fprintln(os.Stderr, named(usageText()))
			os.Exit(2)
		}
		fmt.Println(named(usageText()))
		return
	}
	if os.Args[1] == sandbox.ValidationRunCommand {
		os.Exit(sandbox.RunValidation(os.Args[2:]))
	}
	if os.Args[1] == sourcevalidate.Command {
		os.Exit(sourcevalidate.Run(os.Args[2:], os.Stdin, os.Stdout))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if os.Args[1] == sandbox.RunCommand { // an extension's sandbox (docs/extensions/extensions.md "Sandbox"); it passes signals on itself
		stop()
		os.Exit(sandbox.Run(os.Args[2:], os.Stderr))
	}
	switch os.Args[1] { // a read-only command must also stay clear of the profile writer
	case "upgrade":
		finish(hubcli.Upgrade(ctx, os.Args[2:], os.Stdout))
		return
	case "profile":
		finish(runProfile(ctx, os.Args[2:], os.Stdout))
		return
	case "quota":
		finish(quotacli.Run(ctx, os.Args[2:], os.Stdout))
		return
	case "trace":
		finish(hubcli.TraceTopLevel(ctx, os.Args[2:], os.Stdout))
		return
	}
	selfprofile.Start(os.Args[1]) // only with PERSONA_PROFILE_DIR (docs/operations/profiling.md)
	var err error
	if handled, nerr := nodecmd.Run(ctx, stop, os.Args[1:], nodecmd.Build{Version: version, Program: nodeproto.ProgramPersonad, Edition: update.ThisEdition}); handled {
		finish(nerr)
		return
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		versionUsage := "usage: " + commandName() + " version [-v]"
		if os.Args[1] == "version" && len(os.Args) == 3 && isHelpArg(os.Args[2]) {
			fmt.Println(versionUsage)
			break
		}
		if len(os.Args) == 2 {
			fmt.Println(version)
			break
		}
		if os.Args[1] == "version" && len(os.Args) == 3 && os.Args[2] == "-v" {
			fmt.Println(version)
			b := buildInfo()
			fmt.Printf("channel %s, build %d\n", b.Channel, b.Number)
			break
		}
		err = usageError(versionUsage)
	case "todo":
		err = todocli.Run(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "outbox":
		err = outboxcli.Run(ctx, os.Args[2:], os.Stdout)
	case "agent":
		err = agentsend.Run(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	case "chat":
		err = chatexport.Run(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "recordings":
		err = recordingcli.Run(ctx, os.Args[2:], os.Stdout)
	case "kb": // `personad kb put-doc`: credential-free owner KB write through the local node (internal/kbcli)
		os.Exit(kbcli.Main(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	case "settings":
		err = settingscli.Settings(ctx, os.Args[2:], os.Stdout)
	case "pool": // execution pools over the hub's /api/v1/execution/pools (internal/hubcli/pool.go)
		err = hubcli.Pool(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "backup":
		err = backup.Run(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "dr":
		err = dr.Run(ctx, os.Args[2:], os.Stdout, os.Stderr)
	case "release":
		err = runRelease(os.Args[2:])
	case "update-watch": // the old binary watching an update come up (hub/selfupdate.go)
		err = hubcli.UpdateWatch(ctx, os.Args[2:])
	case "hub":
		if len(os.Args) > 2 && os.Args[2] == "tailcat-key" { // the built-in manager's key, as before (managercli)
			err = managercli.TailcatKey("hub tailcat-key", os.Args[3:])
			break
		}
		err = hubcli.Hub(ctx, buildInfo(), os.Args[2:])
	case "assistant": // the assistant as its own process on the hub's bus (the hub starts it, docs/assistant/assistant.md)
		err = managercli.Assistant(ctx, buildInfo(), os.Args[2:], os.Stdin)
	case "manager": // a manager made in the app: join, run, install as a service (docs/assistant/managers.md)
		err = managercli.Manager(ctx, buildInfo(), os.Args[2:])
	case "share-http":
		err = shareproxy.Run(ctx, os.Args[2:], os.Stderr)
	case "relay":
		relayUsage := "usage: " + commandName() + " relay [config]"
		if len(os.Args) == 3 && (nodecmd.IsHelpArg(os.Args[2]) || os.Args[2] == "-help" || os.Args[2] == "help") {
			fmt.Println(relayUsage)
			break
		}
		if len(os.Args) > 3 || (len(os.Args) == 3 && strings.HasPrefix(os.Args[2], "-")) { // only the config path: flags or anything after it would be ignored
			err = usageError(relayUsage)
			break
		}
		path := filepath.Join(identity.HomeDir(), "relay.json")
		if len(os.Args) > 2 {
			path = os.Args[2]
		}
		err = relay.Run(ctx, path)
	case "supervise": // the hub image's: the hub and the built-in manager side by side (docs/operations/docker.md)
		if err = supervise.Run(ctx, os.Args[2:], os.Stderr); errors.Is(err, supervise.ErrStopped) {
			os.Exit(1) // it said why in its log
		}
	case "extension", "ext", "plugin": // plugin: its name before #1844
		err = extmgr.ExtensionCommand(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	default:
		// A built-in module's extension program (`personad volc`), when this build has the module
		// (internal/builtinext; docs/architecture/core-and-modules.md "Provider seams").
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if len(os.Args) == 3 && isHelpArg(os.Args[2]) {
				fmt.Println("usage: " + commandName() + " " + os.Args[1])
				break
			}
			if len(os.Args) > 2 {
				// The read-only manifest probe is the one argument a built-in
				// subcommand accepts. Answer it here from the manifest the module
				// registered with builtinext: the same embedded bytes the
				// standalone program answers through ext.Main (its
				// answeredManifest probe is identity for the bundled manifests,
				// which carry no source-only tags/icon), followed by the same
				// single newline. This keeps runners whose Run only calls
				// ext.Serve (mail, github, cache-monitor, imessage) out of the
				// stdio loop, where `manifest` would otherwise block on stdin or
				// end in a non-zero EOF exit instead of printing the probe.
				if len(os.Args) == 3 && os.Args[2] == "manifest" {
					if manifest, ok := standardBuiltinManifest(os.Args[1]); ok {
						_, _ = os.Stdout.Write(append(append([]byte(nil), manifest...), '\n'))
						break
					}
					// A program registered without a manifest descriptor (voice)
					// owns its own probe: present it with the same argv shape as
					// the standalone binary (`<program> manifest`).
					os.Args = []string{os.Args[0], "manifest"}
				} else {
					err = usageError(commandName() + " " + os.Args[1] + " takes no arguments")
					break
				}
			}
			err = run(ctx, version)
			break
		}
		fmt.Fprintln(os.Stderr, named(usageText()))
		os.Exit(2)
	}
	finish(err)
}

// standardBuiltinManifest returns the embedded manifest registered for a
// standard extension subcommand. A zero module switch set treats every
// compiled-in module as on: the read-only probe answers what this binary ships
// even when a runtime `modules` switch would disable the extension, and only a
// build tag that removes the module removes the subcommand itself.
func standardBuiltinManifest(name string) ([]byte, bool) {
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if desc.Subcommand == name && len(desc.Manifest) > 0 {
			return desc.Manifest, true
		}
	}
	return nil, false
}

// finish reports how a command ended: a usage mistake with exit 2, -h with 0, any other error fatally.
func finish(err error) {
	if errors.Is(err, settingscli.ErrProtected) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	if errors.Is(err, agentsend.ErrUnconfirmed) || errors.Is(err, hubcli.ErrUpgradeCheck) {
		os.Exit(1) // the command already printed its result
	}
	if errors.Is(err, quotacli.ErrUnavailable) {
		os.Exit(2) // the command already printed its result
	}
	var ue usageError
	if errors.As(err, &ue) { // a usage mistake: what to type instead, exit 2 like the other usage mistakes
		fmt.Fprintln(os.Stderr, string(ue))
		os.Exit(2)
	}
	if errors.Is(err, flag.ErrHelp) { // -h on a subcommand's flags: the flag package printed its help, nothing failed
		os.Exit(0)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// The usage helpers are the device commands' (nodecmd): one name for the program in all it prints.
type usageError = nodecmd.UsageError

func commandName() string      { return nodecmd.CommandName() }
func named(text string) string { return nodecmd.Named(text) }
