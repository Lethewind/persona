# Updating the node over Persona Link

When a machine connects to the hub actively through Persona Link (`kind: link`), or the hub connects to the computer (`kind: service`), the resident personad is updated over the existing node RPC. Link still only forwards byte streams: no new listening port, no SSH required, and it is not responsible for installing anything.

This updates the executable used by the resident node; it does not update the connector persona-link or its independent Mac helper package. Implementation: `server/internal/devices/deploy_rpc.go`, `server/internal/node/update.go`, `server/internal/nodeupdate/`. The old SSH / tailcat deploy entry points stay.


### Runner nodes and Hub self-update

During a blue-green Hub switch, sessions on a remote resident node (`node_update: true`)
that explicitly announces the optional `node_runner_v1` capability do not block Hub self-update,
including when automatic node updates are enabled. A deploying computer still blocks. Local
nodes, ephemeral nodes, missing capabilities and non-slot restarts keep their existing policy.
This does not authorize a node hot update: that separately requires `node_hot_update_v1`.
There is no protocol-floor change; older hubs ignore the optional capability and newer hubs
keep the conservative behavior for older nodes.


## Usage

The manager selects the program the resident node reports in `node.info` ([link.md](link.md) "The device's program"). A `persona-node` resident requires a `persona-node` package. A `personad` resident, or an older node that omits its program, gets `personad`. The executable path may differ from the program name. For example, a device file named `persona-node` that still runs `personad` receives a `personad` update in place.

Use `persona-link node switch` on the computer to change which program the service runs. The resident preflight checks the replacement's reported program, platform and listener handover support before reloading.

Both `deploy.sh` and the old SSH deploy run the staged `.new` file's `version` command before renaming it over the installed program, over direct and nested SSH alike. A failed check removes the staged file and leaves both the current binary and the resident node process untouched. The old SSH deploy never replaces an installed file that is a script (it starts with `#!`): a `remote_bin` that is a wrapper, setting the node's environment such as `PERSONA_HOME` and then running personad, would otherwise become the plain binary, and the node would start on another data directory and machine uid. It removes the staged file, exits 5, and **Redeploy** says which file is a script; update the personad the wrapper runs by hand. Before it replaces a binary it keeps the old one as `<remote_bin>.prev`. Uploading `personad-<os>-<arch>` and `persona-node-<os>-<arch>` into the hub's node binary directory likewise uses a temporary file and an atomic rename, so a reader never receives a partially written executable.

## Node packages

Hub self-update and `deploy.sh` publish platform packages of `personad`, `persona-node`, `persona-manager` and
`persona-link` by atomic rename. The publisher refreshes the legacy daemon name with a relative symlink, including
replacing prior publisher-owned copies. A node package directory supplied by a release publisher stays under that
publisher's control.

Resident nodes that support in-place updates use the same idle handover on local, SSH, tailcat and Persona Link
connections. A local stdio node takes its manager's build when it starts. The legacy SSH installer signals the main
process of the resident service using the executable it replaced. Nodes that cannot reload through their supervisor
can still be updated through their supported installer.

### Confirmed Web development builds

The Hub tells each independent assistant which development commit it has confirmed, along
with the version and build. An assistant receives no target for a candidate that the Hub
is still trying or has rolled back. For a computer it owns, the assistant selects a package
for that computer's operating system, architecture and running program.

1. Authenticate to the Hub and request the manifest and matching package. Check the target
   identity, archive SHA-256 and unpacked executable SHA-256 before using the package.
   This path works on an assistant host without a compiler.
2. If the manifest has no package for that platform, the assistant can fetch the exact
   40-character commit from `https://github.com/nwverse/persona.git` and check it out
   detached. Git and Go must be available on the **assistant's host**. The assistant
   builds for the target platform and checks the program's version, commit and build.
   A newer `main` and a public release are ineligible for this request.

A failed authentication, download or checksum check stops the update. If a platform is missing and the
assistant lacks Git or Go, provide the matching Hub package or install the missing tools
on the assistant's host, then retry **Redeploy**. The computer keeps its installed program
until a replacement passes verification. A verified package goes through the usual
deployment for that computer. For a Link or service node this includes the idle check,
transfer, restart, confirmation and rollback described below.

In **Settings › Hub**, a computer's row shows its update phase or failure and any reported
package source. **Package from hub** and **Built locally by the assistant** describe how
the assistant obtained the update. The installed version comes from the computer.

### Release packages

For a release source, the manager looks up the computer's OS, architecture and kind of
program in the following order (`server/internal/devices/packages.go`).

1. **The hub's own builds on its machine**: the node binary dir (`~/.persona/bin/nodes`, `PERSONA_NODE_BINARIES`: what `deploy.sh` puts there, what a self-updating hub's release brings, what an air-gapped hub's owner drops in) and the bundled dir (`PERSONA_NODE_BUNDLED`: the Docker image's own platform), checked in that order. A local candidate's Go build info must match the requested OS, architecture and program; a mismatched or non-Go file is ignored rather than sent, so the release lookup can supply the right build. `personad-<os>-<arch>` is what `<name>.version` beside it says, or else the hub's version, but only when the hub's version string occurs in the file: a node's self-check compares the version the build was linked with, so a file without it is an older build left in place (a platform the hub's update did not replace, a build a later step of a deploy has not replaced yet) and is skipped for the release (#12958). Finding the string proves nothing (a short version can occur in any build), so this never skips a build that would pass. When a `personad` `.version` sidecar differs from the hub's version and matches a stale hub-published `package-manifest.json` (or a symlinked publisher's `manifest.json`) in the same directory, the manager skips it so lookup falls through to the hub's same-platform binary (`<dataDir>/bin/personad`) or the release feed. When no matching manifest is present, the differing `.version` sidecar is treated as a manual local pin: it keeps fallback semantics (offered only on **Redeploy**, never auto-pushed, and never downgrading a node already running the hub's build or a newer build), logs that a manually pinned local package is in use, exposes `node_pinned: true` on the online machine snapshot (while keeping `node_mismatch: false` on a node already running that pinned build to avoid a Redeploy loop), and leaves `MachineResources` outdated status unknown (`nil`) rather than reporting the pinned node as up to date. A Windows build is `personad-windows-<arch>.exe`; one named without `.exe` (put there before Windows builds kept it) is still taken under the same check. A lookup is looked up again as soon as one of these files or its `.version` changes, not ten minutes later; in the mutable node binary dir `persona-node-<os>-<arch>` counts only when its `.version` says the hub's (`scripts/deploy/deploy.sh` and [private Hub publication](hub-update.md#node-upgrade-policy) put both programs there with their version sidecars), while in the bundled dir (`PERSONA_NODE_BUNDLED`) a `persona-node-<os>-<arch>` without a `.version` sidecar is also taken when it carries the hub's version string (matching bundled `personad-*`, while an explicit mismatched `.version` is still rejected).
2. **The release of the hub's version**, from the hub's `node_packages.url` (`docs/operations/config.md`; default: the hub's update source, `hub.json`'s `update.url` or the build's update URL, the publisher's `dl/`, fetched through `update.proxy` when it has one: `docs/operations/hub-update.md` ("Update source")): `dl/<version>/manifest.json`, which `scripts/release/publish.sh` keeps for every release with its node builds (and under `X.Y.Z` too when the release is the tag `vX.Y.Z`, a Docker image's version). A persona-node device gets the release's persona-node (`latest.json` and the release manifest list it under `nodes`).
   **A source without `dl/<version>/`** (a GitHub repository's `releases/latest/download`, the official update source) answers 404 there, so the manager reads its `latest.json`: when that release is the hub's own version it is the release of the hub's version (2. above, not a fallback, so automatic node updates send it), else the fallback below. A build listed in `latest.json` is downloaded from `dl/<version>/` first and, when that answers 404, from where hub self-update fetches it: on GitHub the release's own tag (`releases/download/v<version>/`), elsewhere beside `latest.json` (`docs/operations/hub-update.md` ("Update source")); it is checked against the same manifest either way. A release published between the lookup and the download therefore cannot replace a GitHub build; from another such source the download fails saying a newer release was published (the source's `latest.json` is read once more to tell), not that the build did not check out, and the next **Redeploy** looks the build up afresh. Through v0.5.3 the manager asked `dl/<version>/` only, so on a GitHub source every lookup failed with "not found".
3. **The fallback, on by default**: with no build of the hub's version anywhere (an `edge`, dev or pull request image), the newest release (`dl/latest.json`) when it has a package for the running program that this manager can drive. The manager checks the manifest's `node_protocol`, `node_protocol_min` and `node_capabilities`, judged like a connected node's handshake (`docs/protocol/protocol.md` ("Node handshake")). Such a node runs another build than the hub, and that is up to date: the machine shows the build it runs, and no update is offered while it runs it. A fallback build is never sent by itself (on connect or after the hub's update): it is offered on the machine's card and sent only on **Redeploy**, as nobody chose to run another version than the hub's. Builds of the hub's own version, its own or its release's, go out by themselves as before when automatic node updates are on (`auto_update_nodes`, below).
4. **Nothing**: **Redeploy** is not offered (`can_deploy` false) and `deploy_reason` says why and what to do, in the app's language.

**Editions** ([core-install.md](core-install.md), "Updates stay core-only"): a node says in `node.info` whether it is
the core edition (`edition: "core"`; a full build and every older node say nothing). The manager reads only its own
edition's manifests (`core-manifest.json`, `core-latest.json` for a core-only hub) and sends a node only a build of
the node's edition: a build in the node binary dir is checked by the build tag its Go build info records, and a node
of the other edition than the hub gets no release build (`deploy_reason` says so). The node checks the staged file
the same way before it replaces its program.

The Persona Link connector a switch from SSH sends ([link.md](link.md) "Switching from SSH") is found the same way, of the hub's version only: `persona-link-<os>-<arch>` in the node binary dir when its `.version` says the hub's (`scripts/deploy/deploy.sh` puts it there beside the node builds), else the release's (`dl/<version>/`, listed under `links` in its manifest), with the same checks and cache. There is no fallback to another release; without one the switch is not offered for that platform (`no_package`).

A fetched build is used only after it checks out, the way hub self-update checks its own (nothing is signed, `docs/operations/hub-update.md` ("Security: no signing")): size and sha256 of the archive and sha256 of the unpacked binary, from the manifest over HTTPS; its Go build info says that OS, architecture and kind of program; on the manager's own platform it runs and its `version -v` says the release's version and build. Other platforms' builds cannot run on the hub. Downloads go through `node_packages.proxy` (an `http://` proxy, `internal/netproxy`; the environment's proxies are not used) with an inactivity timeout (reset on header arrival and each chunk read, so slow links that keep transferring bytes are not cut off by a short total deadline), are staged and checked beside the cache, and land in `<data dir>/cache/nodes/<version>/` with a record of what they are only then (nothing half written is ever used); the cache serves them again, also while the site does not answer. Lookups are remembered for ten minutes, a site that does not answer for one; the machine list never waits for one: it is looked up in the background, the build found before standing meanwhile, and **Redeploy** looks it up afresh. While the site does not answer, the build found or fetched before stands (after a restart, the newest cached fallback this manager drives); a queued update waits, and a node already running what it was sent is confirmed. A mirror must answer 404 for a file it does not have: any other error counts as the site being away.

Windows release downloads keep `.exe` before `.gz` (`personad-windows-amd64.exe.gz`, `persona-node-windows-amd64.exe.gz`), and their unpacked cache files retain `.exe`; only the `.gz` suffix is removed. They are node packages, never a native hub self-update selection. Releases up to v0.9.1 list no Windows `personad` in their manifest (the downloads were added to the GitHub release afterwards), so a hub's own update installs a Windows build into `bin/nodes` only from the next release on; `scripts/deploy/deploy.sh` puts the Windows builds there itself.

### Redeploy and automatic updates

When the web Machines page or machine detail shows a version mismatch, click **Redeploy**. The page then shows **Waiting for idle**, **Transferring**, **Waiting to restart**, **Restarting**, **Confirming** in turn. Finishing the file transfer does not mean success: a fresh redeploy never short-circuits before installing, and the hub confirms completion only after a replacement node process comes up and reports the exact non-empty target version (requiring a new `node_instance_v1` `instance.id` whenever the previous process reported one, and rejecting pre-deploy connections or unreplaced residents on both RPC and SSH / tailcat deploys). Over slow links, `node.update.begin` and each `node.update.chunk` carry a per-step progress timeout rather than a short total transfer deadline, `node.update.commit` keeps its full `nodeupdate.CommitWait` budget independently, and SSH / tailcat uploads are bounded by byte-transfer inactivity rather than a fixed wall-clock cutoff.

The assistant's `machine_redeploy` tool starts this same operation for one machine and waits for its confirmed success or failure. Its wait is separate from the job: canceling the tool call does not cancel the deployment, and the machine card keeps the same phases and result as a button-started update. The tool refuses to target the machine running its own conversation, since that conversation would keep the node busy while waiting for the result; use a conversation on another machine.

- On a release source the target is the matching build described under [Release packages](#release-packages). A Docker Hub reports `v1.2.3-<build time>` for image `1.2.3`. A Web development deployment targets the Hub's confirmed commit, version and build.
- A normal update waits only for what the node's restart would interrupt (#6364): a conversation the node runs headless (the assistant's) that is answering, compacting or waiting on its background tasks, and an Agent still starting. The restart runs the new program in place after stopping the idle headless conversations, which resume on their next message. Terminal Agents (herdr, Orca, Claude Code or Codex started in a terminal) are other processes: they keep running through the update with their background tasks and subagents, their hooks reconnect to the new node, and their cards on the phone stay. The phone loses the computer for a few seconds. The node judges this itself: `sessions.list` answers `update_busy`, the same check `node.update.commit` makes, and the hub waits on it, since a headless conversation's row does not say whether it is busy. The node checks again before installing, in case something started during the transfer. A node that does not announce `node_update_idle` (older builds) still refuses while any Agent works or has background tasks, so the hub waits for that before sending it anything; such a machine needs one update on the computer itself ("First upgrade of an old node") or a moment when nothing runs there.
  Continuous headless work cannot hold this wait open forever. After `assistant.node_update_handoff_grace_seconds` (default 60, 0 disables), the manager's next `sessions.list` carries `update_handoff: true`. The manager and a current node then refuse new `assistant.send` / `assistant.warm` turns with `node_restarting`; unrelated RPCs and already admitted turns continue. When the current turn finishes, transfer begins. The same grace reaches the resident through `node.update.commit`: its drain keeps admission closed after the deadline instead of reopening it between RPCs, while admitted replies and current turns finish. Natural idle still takes the immediate path, and a failed deployment reopens admission.
- Only one update transaction is accepted per machine; a dropped connection does not lose the transaction's mutual exclusion.
- **The ssh relay goes along** (#24327, `server/internal/devices/deploy_relay.go`). On a computer reached over ssh whose node is a resident `persona-node`, an update replaces the resident's executable, not `remote_bin` (`~/.persona/bin/personad`), which the hub starts for each connection and which relays to the resident node, or serves the connection itself while none listens and moves it to one that starts later (#24268). Once the resident node's update succeeded (over the node update RPC or the ssh deploy), the manager reads the relay's `version` over ssh and, only when it differs from the hub's own personad build for that platform, installs that build there the way the ssh deploy does (staged, self-tested, the old one kept as `.prev`). A relay that is a script, an answer it cannot read, no personad build of the hub's version (a stand-in release is never sent there) or a failed install is logged as `[<machine>] relay <path> left …` and leaves the update as it was; a replaced one logs `relay <path>: <new>, was <old>`.
- **A node that does not come back is rolled back** (#24458, `server/internal/devices/deploy_rollback.go`). When a node the hub starts over ssh has not reconnected within the deploy's wait after the install (an automatic update or **Redeploy**), the hub puts `<remote_bin>.prev` back over ssh, only while the installed file still answers `version` with the build it installed, reconnects, and keeps the attempt as failed (**Redeploy** tries again). A node that came back on another build is left as it is.
- **An ssh install that never reached the computer is tried again** (#24458, `server/internal/devices/deploy_ssh_retry.go`). The install over ssh (the deploy of a node the hub starts over ssh, and of a resident node's ssh relay) starts ssh up to 3 times, 3 and then 6 seconds apart, while ssh exits 255 saying it gave up before its session opened: `Connection closed by <address> port <n>` or `Connection reset by …` during the key exchange or authentication, `kex_exchange_identification: …`, a banner exchange that failed or timed out, or `ssh: connect to host …`. Nothing ran on the computer then. A computer whose sshd drops the odd connection (its `MaxStartups` throttle, a per-source penalty) otherwise failed the whole automatic update on one drop and kept its old build until **Redeploy**, as a failed automatic attempt is final (below). The hub's log says each retry (`[<machine id>] install over ssh: …; trying again in 3s (try 2 of 3)`). A connection lost once the session is open (`Connection to <host> closed by remote host.`), a refused key or host key, and the script's own failures are not tried again: the script may already have replaced the binary and kept the old one as `.prev`, which a second run would overwrite with the new build.
- **Automatic node updates are off by default.** In Web development, **Settings › Hub › Update computers automatically** controls deployment after Hub confirmation and when a computer reconnects. The saved setting takes precedence over `hub.json`'s `auto_update_nodes`. With the switch off, open the computer and choose **Redeploy** to update it. See [Runtime node update policy](hub-update.md#runtime-node-update-policy).
- With `auto_update_nodes: true`, after the hub updates itself it updates the online nodes one by one; Link machines that are offline at that moment keep a pending target and continue on their next connection. The connection method is never changed for the sake of an update.
- **Every automatic update takes its turn in one queue** (#28256, `server/internal/devices/fleet_updates.go`): the fleet update after the hub's own, a machine back on another build (`updateOnConnect`, below) and a pending target continued on the next connection. The next update starts only once no other computer is updating, a manual **Redeploy** included, so computers that reconnect together after a hub restart are updated one at a time instead of all restarting at once; bringing them all up to date takes longer than it did. At its turn an update looks again whether it is still due (the computer may have gone offline, been updated meanwhile, or automatic updates may have been switched off). An update that waits for its busy node does not hold the others (below), and one that runs for more than about 17 minutes stops holding them and goes on by itself. Finishing an update already installed (confirming it, waiting for its handover) never waits, and a manual **Redeploy** goes at once.
- With the same policy, a plain deploy is covered too: `scripts/deploy/deploy.sh` writes the binaries and restarts the hub normally (not a self-update), so when a machine connects with a node that is not the build it should run, the hub sends it that build once (`updateOnConnect`; the same for ssh / tailcat and Link), when it is of the hub's own version (a fallback only on **Redeploy**). Each build is tried automatically only once per machine, and the outcome is kept in `node.deploy.<machine id>`; a failed attempt (unreachable, could not install, rolled back) is not pushed again on every reconnect, and a manual **Redeploy** can try again. A build that **succeeded** and that the machine no longer answers on is sent once more (#24544): another node program on the computer answers now, such as a resident node that started after the update and that the ssh relay hands the connection to (#24268), or a build put back by hand. The record marks that second attempt (`resent`), so a machine back on another build after it, or one whose second attempt failed, waits for **Redeploy**; a new hub build starts over.
- **The owner is told when an automatic update fails** (#24921, `server/internal/devices/deploy_notice.go`, `server/internal/assistant/nodeupdate/nodeupdate.go`). A failed automatic attempt is final (nothing above retries it by itself), so when one is kept as failed in `node.deploy.<machine id>` (`auto` in the record; `from` keeps the build the computer ran), the manager pushes the owner once: which computer, from which build to which, in the owner's language. Tapping it opens that computer (`/machines/<id>`), whose card says why and offers **Redeploy**; the reason itself stays off the lock screen. It is an owner-subscribed alert (card ledger source `node_update_failed`), so it rings by default and follows the owner's push grading and attention modes, and it waits in the manager's outbox while the hub is away. One notice per computer and target build, kept across restarts in `node.deploy_notice.<machine id>`: a second failure of the same build (the second attempt after a success), a recovery or a manual **Redeploy** tells nothing more, and a new hub build can be told again. Not told: a **Redeploy**'s failure (whoever pressed it watches the card), an update that only stopped waiting (above), one cut short by the manager stopping, and a queued update the hub's newer build replaced (`devices-deploy.hub_changed`; the computer gets the newer build on its next connection).
- **An automatic update waits for idle on a node that cannot hand over** (#23086, `server/internal/devices/deploy.go` `waitAutoDeployIdle`). A node with no update protocol (a non-resident `personad node --stdio` over ssh, or one over tailcat) stops with its connection, and its headless conversations with it. An automatic update (after the hub's own, or `updateOnConnect`) of such a node shows **Waiting for idle** and asks `sessions.list` every 2 seconds until nothing would be cut, before the upload and again before the reconnect over ssh. A node that reports `update_busy` is trusted. One that does not (every build since #23899 stopped sending it) is judged by what its restart would cut (`deploy_idle.go` `restartCutsWork`, #24458): an Agent still starting, or a session outside a terminal host (a conversation the node runs headless, a host it does not name) at work, with background work, running subagents or a question waiting on the phone. Sessions whose process the node neither runs nor parents do not count (`outlivesNode`): Agents in a terminal host (herdr, the Herdr App, Orca), as for the hub's own update (`server/internal/hub/selfupdate_install.go` `updateBusy`); a runtime engine's Agents (Paseo, Cindy, T3 Code), which the engine's own daemon or app runs while the node only bridges to it; and a Claude Code the node finds running outside Persona's terminals (`source_kind` `claude_cli`: a tmux pane, screen or any terminal of the user's; `claude_desktop`: Claude's desktop app). They go on through the restart and lose only their Persona tool calls for the few seconds the node is away, and a computer with a dozen of them at work would otherwise never be idle. A claude the node does run (the assistant's terminal bridge, a `claude -p` its conversation's shell starts) is that conversation's work, and the conversation's own row holds the update while it works. Claude's own background sessions (`claude_bg`) and the hosts not named here still count. The legacy update protocol still waits on every Agent at work for such a node, as its commit check does. It never sends `update_handoff`, so new turns are not refused meanwhile, and once the node has said it is busy the fleet update moves on to the other machines; idle ones are still updated one by one. Once idle, such an update takes its turn in the queue again, after any computer updating then, and looks once more whether the node is busy. When the wait ends otherwise (the hub stops, the machine goes offline or is not answering, automatic updates are turned off, the hub's version changes), nothing is recorded in `node.deploy.<machine id>` and the next connection tries again. The hub's log tells the wait (`deploy_idle.go` `idleWaitLog`): a line when it starts, naming each session that holds it by the first eight characters of its id, its agent, where it runs and why (`starting`, `working`, `needs you`, `asks on the phone`, `background work`, `subagents`), never its title, folder or text; another when those sessions change, at most once every 10 minutes; and one when it ends, with how long it waited and on whom, for example `[<machine id>] update to build <build> waits for idle: the restart would cut 1 session: 0123abcd (claude, node, working)` and `[<machine id>] update to build <build> stopped waiting for idle after 8h45m1s (context canceled); last held by 1 session: 0123abcd (claude, node, working)`. A wait that finds the computer idle at its first look writes nothing. A manual **Redeploy** goes at once, and one pressed during the wait ends it.
- The hub's task target, progress and result are stored in Postgres settings (`node.deploy.<machine id>`). After a hub restart, accepted tasks can continue; if the hub version has changed, the old target is stopped and the user is told clearly to update again, so an outdated target is never installed.

## First upgrade of an old node

A new protocol cannot make an old node that does not know it update itself. When a machine does not report the update capability, the web page does not offer a button that is bound to fail; it explains that the resident node must first be upgraded once on the computer.

1. Get a personad that includes this capability and fits the machine's OS and architecture, and make sure it includes the features and custom changes this machine uses.
2. On the computer, find where the resident node is actually installed: `bin` in `persona-link node status --json`. Respect the existing service's runtime root, launch arguments and environment; do not guess from the default directory alone.
3. Replace that binary through the original install or deploy channel, then restart the corresponding resident node service. On Linux the standard user service is `personad-node`; on Mac the standard LaunchAgent label is `com.persona.node`.
4. Go back to the Machines page and confirm the node is connected and supports remote updates; later upgrades can then be done from the client.

Reinstalling the independent Persona Link helpers on Mac does not replace an installed resident node automatically; upgrading the connector does not count as doing this step. The first migration should use a node artifact that includes this capability.

Updates are offered only for resident nodes with a supported way to recover the process: systemd or launchd, recognized by the environment they set (`INVOCATION_ID`, `XPC_SERVICE_NAME`), or another supervisor that starts the node again whenever it exits and says so by running it as `node --attach --supervised` (a container's entry script, supervisord, runit, s6 on Linux and macOS, [link.md](link.md) "Without systemd"; persona-link's scheduled-task supervisor on Windows, [windows.md](windows.md) "Updates through the hub"). A stdio node run directly, or a resident process started by hand with nothing to restart it (nohup, cron `@reboot`), shows why it cannot be updated remotely. On macOS under launchd, in-place single-binary updates are refused when the executable runs inside a `.app` bundle (which would break the bundle code seal). Instead, `Persona Link.app`-bundled nodes advertise `mac_bundle_update_v1` and `update_managed_by: "persona_link_app"`, skip automatic Hub single-binary redeploys, and support `node.update.trigger_bundle`, which opens `persona://check-updates` on `Persona Link.app`; Sparkle 2 then performs an atomic bundle update (automatic by default with a menu opt-out, using rolling stable/beta repository appcast feeds) coordinated with `node.sock` `bundle_update.prepare` (60 s park TTL, bounded idle retries) / `bundle_update.commit_exit` (with busy retry/re-park recovery and bundled `persona-node version` check) / `bundle_update.cancel` (`server/internal/node/bundle_update.go`). An old hub lacks the new orchestration logic and must also first be upgraded through its original channel.

## Protocol and install boundaries

`node.info` gains the optional `node_update`, `node_update_reason`, `update_draining` (present with `{id, target}` while a resident node is draining active work for an accepted update), and `edition` (above). Nodes that report draining advertise `node_update_drain_v1` in `capabilities`. Old nodes do not report these fields and are treated as unsupported or legacy-confirming. The existing `POST /api/v1/machines/{mid}/deploy` is unchanged; the machine model gains `can_deploy`, `deploy_reason`, `deploy_phase` (`waiting_idle`, `transferring`, `draining`, `restarting`, `confirming`), and optional `node_pinned` (true while an online node's resolved target build comes from a manually pinned local `.version` sidecar rather than the hub's build or a release fallback), and old clients that ignore the new fields still work.

node RPC:

| Method | Parameters | Result / meaning |
| --- | --- | --- |
| `node.update.begin` | `size`, `sha256`, `version` | `id`, the received `offset`; the same target can be retried |
| `node.update.chunk` | `id`, `offset`, `data` (JSON base64) | the acknowledged `offset`; checks order and size |
| `node.update.abort` | `id` | abandons an uncommitted staged transaction |
| `node.update.commit` | `id`, optional `handoff_grace_seconds` | accepts the install after the integrity, self-test and idle checks pass; restarts only after the success response is written. The grace defaults to 60 seconds when omitted and zero preserves the indefinite natural-idle drain; older nodes ignore the field |
| `node.update.confirm` | `version` | confirmation after the new node reconnects to the hub; must match the running version and the pending target; can be called repeatedly |

The node determines the install target from the real executable and its symlinks; the hub cannot name an arbitrary path to overwrite through parameters. The new file is staged in the same directory and checked for size, SHA-256, OS / architecture and the output of running `version`; then the old version is kept and the file is replaced atomically. A corrupt, truncated or wrong-version file never replaces the existing program. Integrity checking follows the existing release trust model; no new release signing requirement is added. On a Mac whose node has a code signing certificate set up, the checked file is signed before the swap and the transaction records the signed file's sha256 ([mac-node-signing.md](mac-node-signing.md)).

The confirm call follows the trust boundary of the paired hub; HTTP deploy permission is still governed by the existing authentication and role filtering, and the new node RPCs do not widen client permissions.

### Reads during an update

While a deployment runs (`deploying`, `deploy_phase`), the reads a conversation's page makes of that computer through the hub (its history pages, one item whole, its image or visualization, the swarm board, path details) do not wait out their 30-second deadline behind the transfer or the restart (#35788). The manager (`server/internal/devices/deploy_reads.go`) refuses them at once with 503 `node_updating` while the phase is `restarting`. While the program is sent, installed, switched over to or confirmed (`transferring`, `draining`, `switching`, `confirming`) the computer, or its new program, still answers: a read is tried for 5 seconds first and says `node_updating` only when that runs out or the update cuts its connection, and at once when the connection is already down. While an update waits for the computer to be idle (`waiting_idle`, which can take hours) the computer works as usual and its reads are left alone; once the update has ended, succeeded or failed, a computer that is not connected answers offline as before. The 5 seconds is two and a half times the point where a call already counts as slow (2 seconds) and well under the hub's deadline, and it only ever shortens a read. The manager's own reads and every write and send keep their rules: a message is still held or queued as before. The web shows "Updating Persona on this computer" instead of a load error and reads the chat once more when the update ends ([web.md](../web/web.md) "A chat whose computer is being updated").

## Restart and rollback

The update manager belongs to the resident process and is shared by all attach connections. Ending one RPC connection only closes that stream; it cannot stand in for restarting the whole resident node. A normal switch first replies to the commit request, then closes connections and listeners, drains the resident service, and starts the new executable with the original arguments and environment.

When a co-located Hub update has already replaced the shared executable, the resident node can adopt the file if it is
executable and its SHA-256 matches the verified target under the node's signing policy. It removes the redundant upload
and follows the same reload and exact-version confirmation flow. Its confirmation record carries no rollback backup and
keeps startup signing from modifying the shared executable while confirmation is pending. Older targets confirm by
running version and are eligible for adoption when their startup can use the verified file with its existing signature.

If a different valid executable is already on disk when the commit takes its snapshot, the commit backs up that file
and records its version for rollback, even if the resident process still runs an earlier version. An active swap
must finish before another commit can adopt or replace the installed file.

Before draining, the resident checks the installed replacement by running its `node-update-check`. Endpoint protection
on some Macs holds a new executable's first start until its scan ends (about 30 s) and then caches the verdict by
content (#12528), so the first run of a file the process has not seen pass gets up to 60 s; once that file passed, its
later runs get the short limit again (5 s for this preflight, 20 s for the update's own staging and signing checks,
which follow the same rule). Each check is one run, so 60 s is the most it waits, and a replacement that never answers
still fails. A check that ran out of time says `node-update-check timed out after …`, which tells it apart from a
version, platform or program mismatch. `node.update.commit` answers only after the upload's checks, and with a signer those of up to
two signed copies, each a new file. The hub's deploy and its relay therefore wait for that answer for
`nodeupdate.CommitWait` (three first runs, two signings with their checks of the signature, and a margin: 4 min 40 s) and 10 s more, instead of taking a slow scan for a lost
answer and showing a failed check as the two-minute `not_confirmed`. The relay's one client, `scripts/release/promote_node_release.py`, reads
that commit for `COMMIT_WAIT` (300 s), and a hub test keeps it at least the relay's wait. If preflight, handover preparation, or handover announcement (`node.restarting`) fails before `exec`, the resident rolls back the staged executable immediately via `RollbackKeepCurrent`, removes the transaction marker so the watchdog exits without sending `SIGKILL`, keeps serving on the current version, and logs the exact error along with the replacement's reported version, OS, architecture, program and listener handover support when it could read them. For an RPC deployment, the node sends `node.update.preflight_failed` with the transaction `id` and `error` (including when `Announce` fails). The hub ends the matching deploy job with that error, and retrying the same commit ID returns the same error while a new upload can begin immediately. When no failure notification arrives, including from older nodes, the hub keeps the two-minute confirmation timeout. Older hubs ignore the notification.

Once `node.update.commit` succeeds and its reply is written on a `node_update_drain_v1` resident node, the node enters
the `draining` phase (`node.update.draining` event and `node.info.update_draining`) and holds the local rollback
watchdog in draining mode while active work finishes, rather than starting the post-restart confirmation deadline
before handover (#16517). The resident keeps the marker's `draining` flag set and slides its deadline while alive (so
an older backup watchdog from disk drift also stays alive without falsely rolling back a live drain); for an adopted
external binary (#15708) it refreshes only the adoption deadline without ever creating a backup or watchdog. Once
draining finishes, the resident emits `node.restarting` (carrying `{id, target}`) and arms the fresh post-`exec`
rollback deadline right before `exec`. On the hub, the two-minute post-restart confirmation timer (`not_confirmed`)
starts only at that handover (or after a sustained disconnect during `draining`), not on the commit reply. During
`draining`, the hub tolerates brief connection flaps that reconnect with a matching `update_draining` state, resumes
tracking across a hub restart without misclassifying an online draining old-version node as `rolled_back`, and caps
draining at a bounded maximum wait (`devices-deploy.drain_timeout`). Older nodes without `node_update_drain_v1` keep
the legacy post-commit confirmation timer.

An independent recovery process from the old version stays next to the executable; it restores the backup if the new version crashes, fails to start or times out before confirmation. Under systemd it runs in a separate transient unit whose cgroup is independent of the node's, so it does not exit when the node unit's cgroup is cleaned up. The node classifies its own cgroup to choose the manager scope: a user service (`/user.slice`) uses `systemd-run --user`; a system-level unit (including an administrator's custom resource slice) running as root uses `systemd-run --system`. A system-level unit running as an unprivileged account with no reachable user bus is fail-closed: it reports an actionable reason instead of silently spawning a child that `KillMode=control-group` would kill with the node. Operators either run the node as a systemd user service, grant permission to create system transient units, or start it with `--supervised` when a separate supervisor restarts it; the bounded `systemd-run` stderr is included in the error. Under launchd, and under a supervisor declared with `--supervised`, the recovery process is a process detached in a session of its own, outside the node's process group. Replacement is allowed only after the recovery process is ready. The switch itself is the same on Linux and macOS: the node runs the new executable in place (exec, same process id), and the supervisor only matters when the node exits: a crash, or the recovery process stopping a new version that never confirmed, after which the supervisor's restart runs the restored old file. Windows has no exec and will not replace a running program's file: the node moves its file aside, puts the new one in place and exits with `nodeproto.RestartExitCode`, which persona-link's supervisor answers by starting it again at once; the recovery process there is detached and reports itself ready through the transaction marker, and rolls back the same way ([windows.md](windows.md) "Updates through the hub"). The recovery process distinguishes the node from a process that later reused its id by its exact start time, with `ps -o lstart=` as the portable fallback; with a declared supervisor the node checks at startup that `ps` can report it (BusyBox's cannot) and otherwise says why it cannot be updated. Recovery does not depend on the new node starting successfully, nor on the hub being online at the time. The necessary local recovery transaction marker is stored next to the binary, for the same reason as the hub's self-update: recovery must work when the database and remote connections are unavailable; the hub's business state and update tasks are not written to local JSON.

A commit checks the installed file against the snapshot it took before preparing rollback. A rollback checks it against
the replacement the transaction installed. Both read the hash through one open descriptor and recheck the inode, mode,
size and modification time against the path immediately before the rename. A replacement detected between the snapshot
and the swap causes the commit to report `node executable was replaced by another deployment`, clean up its rollback
state and leave the deployed file in place.
The recovery process identifies the node it watches by pid plus an exact start time where the platform gives one (clock
ticks on Linux, microseconds on Mac, the creation time through a process handle on Windows). On Linux and Windows the
check and the kill act on one pinned process instance, so a reused pid is never mistaken for the recorded process.
Markers written by binaries without the exact identity still work through their second-resolution start time.

On Linux, a killed or exited process that has not yet been reaped (state `Z` or `X` in procfs) has no live identity. The node treats such a watchdog as gone and starts a replacement, even if `ps` still reports its old start time. An authoritative missing-process or zombie result never falls back to `ps`; the fallback remains for unavailable exact readings and older transaction markers without an exact start time, after checking that the process is not known to be gone.

After reconnecting, the hub first confirms the node can read sessions normally, then confirms the target version; confirmation can complete even if the original update task vanished because the hub restarted. If a previous deployment record in Postgres (`node.deploy.<machine id>`) had already been marked `failed` (for example after a late confirmation), confirming the matching target version on reconnect updates that persisted record to `succeeded` and clears the stored error so stale `not_confirmed` failures never resurface across later disconnects or hub restarts—provided the reconnected node is not the same unreplaced `previous_instance` from the failed attempt. Until a replacement process is confirmed online, the client keeps the failed or confirming state and does not treat a successful file transfer as a finished update. A failed update of one node does not trigger a rollback of the whole hub.

## Hot update

A current node updates without waiting for any conversation to go idle: every headless conversation (Claude, Codex/TRAE app-server, the Antigravity companion and external adapters) runs in a runner process outside the node's process tree, the node's control plane switches by the in-place exec above (or by the supervisor restart on Windows), and the new image takes the hosts over through the one handover state machine ("Runner adoption" and "Session host handover" below). There is no local on/off switch: session-host hosting is the only spawn path. Nodes older than the session-host version, which do not announce `session_host_v1`, still use the drain and busy-refusal flow described above through the hub's retained legacy deployment path (`devices/deploy_legacy.go`, removed after the fleet completes the V1 → V2 acceptance).

- Every node reports its process instance in `node.info` (`instance: {id, pid, started_at}`, capability `node_instance_v1`; [protocol.md](../protocol/protocol.md) "Node handshake"), and the machine shows it as `node_instance`. A new `id` after a deploy is evidence that the node process really restarted, even though an exec keeps the pid.
- The current node announces `session_host_v1` only when it is a resident node with an updater and the exit handover gate is open: the platform hands sessions over at the exit (in place at the exec on Linux/macOS, through the supervisor's restart of the new program on Windows) and the supervisor lets runners break away from its Job Object (`osproc.CheckRunnerBreakaway`, fail-closed). On Windows the gate stays closed while the Job Object forbids breakaway; runner launch itself also fails closed at the OS level, and the node then announces no handover capability so the hub keeps the legacy deployment. A node announcing `session_host_v1` reports `node.info.handover` after every hot update, an empty generation included. The legacy capability names `node_runner_v1` and `node_hot_update_v1` (`server/internal/nodeproto`) stay defined and in `nodeproto.Reserved` as wire identifiers for older nodes and the retained legacy Hub path; the current node never appends them to its capabilities.
## Socket handover

Hooks, `personad mcp` and runtimes reach the node on `node.sock` and `runtime.sock`. The resident holds
`node-attach.sock.run` from startup through shutdown or exec. A standalone node takes the same lock to claim both
paths together and again for each repair. A late resident can start while standalone still serves and take over
after the existing restart barrier. A relay gives an unresponsive resident a bounded wait and reports the failure.

On Unix, the resident retains a healthy listener while standby and hub connections take turns accepting from it.
Checks compare the path with the entry recorded at bind time. A missing path can be rebound. The node probes a
replacement socket and, after a refused connection, rechecks the directory entry under the lock before removing it.
`node-attach.sock` is checked on the same periodic watchdog and repaired before `exec` if its path vanished or was replaced by an unanswered socket.
At startup the resident can also acquire a standalone hook socket that accepts connections and stops answering the node ping.

- **Unix (in-place exec).** The three-field `PERSONA_NODE_HANDOVER` attach and run-lock ticket keeps its original
  format. For `node.sock` and `runtime.sock`, normal updates and startup rollbacks negotiate an optional ticket via
  `node-update-check`. When the replacement reports `socket_handover_identity`, each handed-over slot in
  `PERSONA_NODE_HANDOVER_SOCKETS` carries the listener descriptor and the device and inode recorded at bind time.
  The sender rechecks each slot before exec. The receiver checks the listener address and the current socket entry
  without connecting or accepting, leaving queued clients for the new image. A mismatched slot goes through the
  usual locked recovery while the other valid slots keep listening.
- **Mixed Unix versions.** A replacement that reports only `socket_handover` receives the legacy descriptor-only
  format after the same sender checks. A replacement that reports neither socket capability receives only the
  attach ticket. On the first upgrade from a sender that provides bare descriptors, the new image discards those
  unverifiable optional slots and recovers the paths under the lock. Clients queued on those slots may need to
  reconnect and retry once. An MCP call already sent follows the usual delivery rules.
- **Windows (and any restart without exec).** The node exits and its supervisor starts the new program as a new process, so the sockets cannot be handed over. Just before it exits for the restart the node writes `node-restarting` beside `node.sock`; the next node removes it as soon as it listens. A hook whose first dial finds no node while a mark younger than 30 s is there retries every 250 ms for up to 5 s (`nodeclient/restartmark.go`) instead of handing its dialog straight back to the terminal; without a mark, or with an older one, one dial decides as before. `personad mcp` already retries a call that was never sent for 15 s.

## Verification

- hub: `TestLinkedDeploy*`, `TestUpdateNodesQueuesOfflineLinkedMachine`, covering chunking, resume position, bad confirm positions, no update while busy, becoming busy before commit, target version confirmation, recovery after a hub restart, and offline targets.
- Unix socket handover: `TestSocketExecKeepsHealthyBacklogs` runs two consecutive execs with queued hook, MCP, runtime
  and attach clients. `TestSocketExecMixedVersions` exercises both directions of the legacy ticket transition.
  `TestFailedExecResumesTheOwnedAcceptLoop` checks live accept loops after a failed exec.
- node / local updater: isolated executable and temporary HOME, covering a complete package, a corrupt package, the wrong version, concurrent requests, resident process restart, confirmation and rollback on failure. Never install or stop the dev machine's real `com.persona.node` service.
- Resident hot-upgrade dual-binary isolation (Wave 6, #33387): `W64_RESIDENT_UPGRADE_E2E=1 go test -count=1 -timeout=20m -run TestResidentUpgrade ./internal/nodecmd/` builds two real node binaries and drives the exec handover across process boundaries — empty inventory, an active stream, legacy kill, watchdog rollback, Codex approval, recovery state and Claude plugin approval (seven cases). It is opt-in because it compiles and spawns binaries; run it whenever the Resident/Node split, handover tables, the shared recovery registry or approval persistence changes. In-process `-race` tests do not substitute for the object-lifetime and exec-isolation evidence.
- ssh install retry: `TestAutomaticUpdateInstallsAgainWhenSSHDropsTheConnectionFirst` (the first ssh is dropped before its session and the automatic update still succeeds), `TestInstallGivesUpAfterItsTries`, `TestInstallIsNotStartedAgainOnceTheSessionOpened` and `TestSSHBeforeSession` (which of ssh's failures are tried again).
- Windows: `TestWindowsSupervisedUpdateConfirmsOrRollsBack` runs the node as persona-link's supervisor does (restarted at once on the restart code): the update confirms after the restart, and an unconfirmed version, one that crashes at startup and a build that cannot take updates on Windows (never records its new pid) are rolled back; `TestReplaceFileMovesARunningProgramAside` and `TestDiscardRetiresAFileInUse` cover the swap of a running program's file and a backup still in use. CI cross-compiles Windows only, so run these on a Windows computer when changing `nodeupdate`.
- Declared supervisor: `TestDeclaredSupervisor*` run the node without systemd's or launchd's environment, as `node --attach --supervised` under a loop that restarts it on exit: the update confirms in place (same pid, no restart, no `systemd-run`), an unconfirmed version and a version that crashes at startup are both rolled back and the old one comes back through the restart, and a `ps` that cannot report start times (BusyBox) is refused with its own reason. Also run as uid 2000 in a Debian container with `--cap-drop ALL`, `no-new-privileges` and `--init`.
- Web: `machine-deploy.test.ts` covers old and new hubs, the update capability and each phase; anonymized data is checked in real screenshots in light / dark, list / detail and narrow screens.
- The full server suite uses an isolated test database on real Postgres and follows the test environment isolation rules in `docs/operations/testing.md`.

## Fixed release bootstrap of one node

A validated full manager release also contains the complete `personad` node executable. It can be reused without rebuilding it or publishing a new global node feed. The release worker accepts `--scope node --node-id <machine> --commit <full source SHA> --artifact-dir <validated directory>`. It requires that directory's original `worker-receipt.json` to say `scope: manager`, `result: validated`, and to match the manifest's source and build. Both archive hashes and embedded executable build information are checked. No build command runs in this scope.

The existing release service can select the same operation through its existing config: `scope: node`, `node_id`, `node_commit`, `node_artifact_dir`, and `node_targets: {"<machine>": {"publisher_config": "/absolute/path/to/node-publisher.json"}}`. The worker still uses the original `state_dir/lock`. It checks by default; installation requires both `node_apply: true` in the worker config and `activation_enabled: true` in the selected publisher config. `--validate-only` always prevents installation. A checked receipt is recorded as `checked` under `last-check.json`, never `confirmed`; it cannot overwrite the activation receipt in `last.json`. The worker records a pending transaction before invoking the publisher. A previous pending, failed or confirmed transaction with the same target identity is retained; installation is not retried automatically, and an explicit `--retry` is required.

The publisher config uses the existing Hub `remote_root`, `credentials_command`, optional `ssh_proxy`, `remote_python` and `release_namespace`. Its `node_target` has exactly `machine_id`, `manager_id`, `machine_uid`, `executable`, `os`, and `arch`, all taken from the selected running node and its registered owner. Its `candidate` pins `source` (full commit), `version`, `binary_sha256`, and `binary_size` to the selected native artifact; a mismatch is rejected before any transfer. It holds the original Hub `.publish.lock`, requires `auto_update_nodes: false`, and prepares only immutable release files. It never changes `bin/nodes`, the Hub release pointer, other node targets, or manager executables. The fixed candidate goes through `node.update.begin/chunk/commit/confirm`, preserving the installed node's own idle check, guardian and rollback. A rejected commit fails; an ambiguous lost reply requires a fresh target handshake and confirmation. Failure to reconnect leaves recovery to the original node guardian.

The Hub must support `POST /api/v1/machines/{mid}/node-update/{action}`. This full-credentials-only relay accepts only `info`, `sessions`, `begin`, `chunk`, `commit`, `abort`, and `confirm`. Each call checks the explicit owner and fresh node UID, executable and platform. It forwards through the existing `devices.call` contract, so the carrying manager needs no new package-selection code. The old node must already advertise `node_update` and enable transactional updates; lacking that capability is an explicit unsupported bootstrap boundary. After replacement, the publisher requires the requested version and `manager_update_inventory_v1` before confirming. A new invocation finding the version already installed fails closed rather than manufacturing native hash transfer proof; retain the original transaction receipt. Node confirmation does not prove a manager is idle or permission defaults have taken effect; obtain fresh manager inventory separately.

An older Hub without this relay fails closed. Upgrade that Hub through its original release service first; upgrading an independent manager first would create a circular prerequisite. The fixed node artifact remains unchanged. Normal Redeploy keeps its existing package ordering, and automatic fleet updates remain disabled throughout this explicit single-target operation.

### Internal runner foundation

Audience: maintainers implementing headless process hosting. This foundation does not change Assistant or Agents
interfaces. Production conversation spawn paths use `noderunner.Prepare`/`Launch`; the earlier opt-in `Start`
helper and its `runnerproto.Config.RunnerHost` switch were removed with the session-host cleanup because session-host
hosting is unconditional.

The pure `internal/noderunner/runnerproto` contract is listed in the architecture guard inventory; the host declares
the application layer and keeps launch options private.

The hidden `personad runner --data-dir <directory> --log-dir <directory> --conv <id> -- <program> [arguments]` command
owns the child's stdin, stdout and stderr. `internal/noderunner` provides the host and client for `runner_v1` over the
local AF_UNIX endpoint `<DataDir>/run/runners/<id>.sock`. IDs contain only ASCII letters, digits, underscores and hyphens
(up to 64 characters). The directory is private (0700); sockets, metadata and output files use 0600. Windows explicitly protects the runtime directory DACL and diagnostic files, granting full access only to the
current account and SYSTEM; descendants inherit that private ACL.
Metadata `<id>.json` contains only `conv`, `pid`, `start_time`, `runner_protocol`, `binary_version`, `socket`, the
child's identity and, when the launcher names it, `runtime` (what the child is: `claude`, ...), never conversation
business state. When the child exits the host also writes its exit evidence `<id>.ended` (0600): its own and the
child's identity, the exit code and the last output and input sequences. The host never removes it; the launching
node's teardown, `Settle` and `Reclaim` do. An existing socket or metadata is not removed to make a duplicate runner start.

Each connection sends a newline-delimited JSON handshake with `conv`, `pid`, `start_time`, `protocol` and `last_seq`.
The host checks its own exact `osproc.ProcIdentity` (the same identity primitive used by the update watchdog) and replies
`ready` or `error`. A new valid controller replaces the previous connection. Output events have `type: output`, a shared
monotonically increasing `seq`, `stream` (`stdout` or `stderr`) and `data` (JSON base64 bytes, excluding the line delimiter).
The client supplies its last applied sequence when reconnecting. The host replays strictly greater sequences and joins
live output under the journal lock. Application-level durable acknowledgement and adoption are later phases.

The memory ring retains at most 256 records and 1 MiB of line data. The private `<id>.events` spill directory holds
JSONL segments of approximately 1 MiB, totaling at most 64 MiB. Oldest complete segments are removed automatically.
A cursor older than retention, or ahead of the host, returns an explicit replay-gap error; bounded retention cannot
promise lossless replay for an indefinitely absent controller. CLI lines above 1 MiB fail closed by stopping the child.
Disk errors also stop the child instead of continuing with unrecorded output. Spill files are removed when the host exits.

Control requests are `input` (base64 `data`, optional `seq`), `signal` (`term` or `kill`), `heartbeat`, `idle` (boolean `idle`) and `exit_idle`.
A numbered input (`seq` above zero) is written to the child at most once: one at or below the last numbered input
written is dropped, so a controller may replay its queue after a handover or a rollback; an unnumbered one is always
written. The `ready` answer carries the last numbered input written (`in_seq`) beside the last output sequence, for a
controller that attaches later to number its inputs above it. The controller sends heartbeats within 90 seconds; the host answers `heartbeat`. `exit_idle` rejects busy children.
An orphan timeout hook (24 hours by default) stops only an explicitly idle child. The initial state is busy. Shutdown
closes stdin, requests group termination, then forces termination after five seconds. A connected client receives final
output followed by `exit`; process exit status is also the runner command's status. Version retirement policy, proxies,
headless migration and node adoption are deliberately outside this foundation.

Detached startup uses a separate Linux user scope when a working user systemd manager is available, otherwise a new
session; macOS uses a new session. Windows requests job breakaway and detached/no-console creation, and the Link
supervisor job permits explicit breakaway while keeping kill-on-close for its ordinary children. Platform survival under
service-manager restarts still requires native integration testing. Runner diagnostics use `runner-<id>.log` and one
rotated backup, each bounded to 4 MiB; child stderr is an output stream and never joins node stderr.

A node that ends cleanly and not for a hot update stops the runners it owns before it exits or execs; one that ends
without that (a crash, `SIGKILL`, the update recovery process stopping a version that never
confirmed) leaves them behind, never marked idle, so the orphan hook never stops them, and their names (socket,
metadata, spill directory, bootstrap rendezvous, gate socket) would refuse every later launch of the conversation.
`noderunner.Reclaim` frees them for a node process that does not own them: it stops a live runner through
`runner_v1` (cache `close`, then `term`), kills it by its exact process identity if it has not ended within 8 seconds,
stops a CLI left running by a runner that died, and removes a name only once nobody accepts on it, the socket last.
A pid reused by another process is never signalled, and a listener that still answers is left with
`ErrEndpointInUse`. The node calls it for one conversation before each runner launch, unless this process still owns
that conversation's runner, and the resident node runs `noderunner.ReclaimAllExcept` once at startup, before it serves,
bounded to 15 seconds: runners of the generation the node is about to take over are left out of the sweep and taken
over instead ("Runner adoption"); every other orphaned runner is reclaimed, including on a node whose exit handover
gate is closed.

### Runner adoption

Audience: maintainers operating resident nodes with the session-host handover
(`server/internal/node/runner_handover.go`, `server/internal/noderunner/adopt.go`). The handover is unconditional on
platforms where the exit gate is open; when the gate is closed the node reclaims runners at startup and the hub uses
the legacy deployment flow.

- **Applied cursor.** The node reads a runner's output through `runnerStreams`: each event is handed whole to its line
  reader, and it counts as applied only once that reader comes back for more, so the cursor never passes a line that has
  not been acted on (both streams share one lock).
- **One state machine.** A hot exit and the takeover after it both go through `sessionhost/handover`'s
  `Coordinator` (Freeze, Snapshot, Spawn, Reattach & Verify, then Commit or Rollback) over the stdio session host
  (`runnerSessionHost`, built on `noderunner.List`, `Probe`, `Attach` and `Reclaim`); what a runtime adds (its
  protocol state, rebuilding its conversation) is its runtime adapter (`runnerRuntime`: headless Claude, and the Codex
  and TRAE CLI app-server in `sessionhost_codex.go`). There is
  no per-platform or per-runtime branch in the handover itself; "Session host handover" has the details.
- **Handover records.** Each runner-hosted conversation the node owns has a record,
  `<DataDir>/run/runner-handover/<conv>.json` (directory 0700, file 0600, written atomically), refreshed at most once a
  second while it changes: the runner's exact pid and start time, the applied cursor, the conversation's process state
  (launcher, directory, mode, effort, model fingerprint, busy flag, background tasks, context size, the answer being
  generated) and its gate addresses (keys of local proxy addresses the CLI already holds; no credentials). It is removed
  when the runner ends in this process. A node killed outright (a crash, the watchdog rolling back an image that never
  confirmed) leaves no generation; the restarted image makes one of the records whose runner still runs
  (`importLegacyRunnerRecords`, the only transitional entry), re-reading at most about a second of output. A hot exit
  still writes the final record, for that path and for an image that predates generations.
- **Hot exit.** `ResidentReload.Prepare` drains admitted RPCs within the handoff grace and pauses admission for the
  exec gap, but never waits for a busy turn or background task: a handover-capable runner-hosted conversation (CLI
  running, runner read by this process, registered, not a warm spare) is handed over, not stopped. When the handover
  is acknowledged the resident arms it (`ArmRunnerHandover`), and the keeper's `stopAll` runs the state
  machine before anything else: its snapshot stage closes each control connection, lets the line readers finish what
  they hold (3 s bound), takes the runtime's state at that exact cursor and writes generation N+1; its spawn stage is the
  exit itself, so `stopAll` goes on once it is there, and stops nothing of what was handed over; the gate socket's
  listener goes with the process. The Antigravity companion and runner-hosted external adapter conversations
  (runtime `external:<adapter id>`) are handed over the same way ("Session host handover"). Processes that are not
  runner-hosted or not handover-capable are reaped by `Prepare`/`stopAll` as before; when the exit gate is closed
  `ArmRunnerHandover` is a no-op and the keeper stops every conversation on exit.
- **Startup.** `AdoptOrReclaimRunners` keeps the sessions of the generation no node took over yet (or of the one made
  from the records), drops every other record, and reclaims every other runner name. The first connection's Node then
  takes the generation over: `Resume` when this image is the update's target, `TakeBack` otherwise. Each session is
  probed and re-dialed with its cursor (the runner replays strictly later events, including those produced while no node
  read); its runtime removes the dead gate socket name and listens on it again at the same path (the runner's forwarder
  retries dialing for 15 s), restores the gate addresses under the same keys, rebuilds the conversation's process and
  puts it in the keeper before `keeper.adopt`. A session whose CLI exited with evidence is rebuilt too while its runner
  still answers, so the end of its answer is replayed, and released otherwise; one its runtime cannot rebuild is
  released.
- **Transaction binding.** For a session-host update, `node.update.commit` records the committed update's runner
  inventory in `<DataDir>/run/runner-handover/update.json`; the commit no longer waits for starting launches or
  draining RPCs and never refuses with `node_update_busy` (the Freeze/Spawn stage bounds in the state machine cover
  the switch window). The hot exit adds what became of each
  (`handed_over`, `finished` before the exit, `stopped`). The image the update targeted reports
  `runners_before` (every runner counted) and `runners_reattached` (taken over by it, or finished before the exit) in
  `node.info` and refuses `node.update.confirm` until the takeover ran and both are equal; a successful confirm drops the
  file. Another version (a rollback, a later update) discards it at startup. The `node_update_busy` code and the
  sessions.list `update_busy` field remain in the protocol for the retained legacy deployment path against older
  nodes.

### Session host handover

Audience: maintainers of the node's handover (`server/internal/node/runner_handover.go`,
`server/internal/sessionhost/handover`, `server/internal/noderunner/sessionhost.go`).

- **Generations.** Each hot exit writes the next generation (`<DataDir>/run/handover/gen-<N>.json`,
  `persona.handover/v2`, one above the last committed, sealed by its digest); `current` names the last one written,
  `committed` the last one a node took its sessions over from. A generation is taken over only when it is exactly one
  above `committed`, its digest matches, every entry was reattached with its process identity unchanged or finished
  with exit evidence (`before == reattached + finished`), and the host holds nothing the generation does not list.
- **Entries.** The stdio host reports each session from the runner's own files: its metadata (host and child identity,
  runtime) and, once the child exited, its `<id>.ended` evidence. The node adds the cursor it let go at (output
  sequence, last input sequence) and the runtime's state (`adapter_blob`; for Claude its handover record).
- **Terminal Agents.** The herdr panes with a detected agent are entries of the pty host
  (`server/internal/node/sessionhost_herdr.go`): `terminal:<agent>`, the pane's shell as the child (a herdr server that
  restarted gave it a new one, and verification fails), the pane id and herdr session in `adapter_blob`. herdr keeps
  the panes, so taking one over only checks it and never rebuilds or releases it. A hot exit lists panes only when the
  replacement's `node-update-check` says `pty_handover`; a node includes the pty host in a take over only when the
  generation lists panes, so a generation from an image without it is verified on its headless sessions alone. A take
  back that fails drops the panes and retries the headless sessions alone.
- **Companions and external adapters** (`server/internal/node/sessionhost_external.go`). The Antigravity companion
  (`companion.mjs`) runs in a runner of its own (runtime `agy-companion`) and is listed under the snapshot's
  `companions`; its adapter state (`persona.agy-companion/v1`) is its instance id, its `runtime.sock` path, the `agy`
  it runs and its package hash. A node taking the generation over has its bridge wait for the take over instead of
  launching another companion (one it launched would be a runner the generation does not list), and supervises the
  companion under the same instance from then on. An external adapter conversation (`persona_ext_*`) launched through
  `startExternalHosted` runs under runtime `external:<adapter id>`; its adapter state (`persona.external-adapter/v1`) is
  the adapter protocol version, adapter and target ids and the target's revision around the conversation's handover
  record, and an image that speaks another protocol, or a record bound to another launcher, releases it instead.
- **A companion's role is a host fact.** The stdio host lists a runner whose recorded runtime is a companion's
  (`companionRuntime`) as a companion entry, so the snapshot a hot exit writes and the list a take over verifies it
  against name it the same way; verification compares sessions and companions as distinct identities and never
  relaxes that.
- **A companion after a crash.** Each companion the node supervises also has a record,
  `<DataDir>/run/runner-handover/companions/<conv>.json` (written when it is supervised, refreshed with the
  conversations' records, removed when it is released or ends in this process): its runner's exact pid and start time,
  the applied cursor and its adapter state. A node killed outright (`SIGKILL`, a crash) leaves the companion running in
  its runner, which reconnects to `runtime.sock` on its own; the restarted image makes a companion entry of the record
  (`importLegacyRunnerRecords`) instead of reclaiming that runner, and takes it over under the same instance.
- **Input sequence.** The node numbers each input of a runner-hosted conversation one above the last the runner wrote
  (`runnerInputs`), and a node that takes a session over starts from the higher of the generation's and the runner's
  own (`in_seq`), so an input replayed after a handover or a rollback never reaches the CLI twice.
- **App-server conversations.** A Codex or TRAE CLI conversation's runner is named by its process key (`proc-<hex>`, the
  session its persona MCP server reports), since a new conversation has no id until `thread/start` answers; its adapter
  state carries the session id, the thread and turn ids, the last request id and the ids the app-server has not
  answered, and every approval or question the node has not answered with its expiry (a ledger of what was read and
  what was written). The node that takes it over numbers its requests above every earlier id, so a late answer to an
  earlier request is dropped, and asks each unanswered approval again: its interaction id is derived from the request,
  so the hub keeps the same card, waiting no longer than the original expiry. Its periodic handover record (written
  under the session id) names no runner, so a node killed outright reclaims app-server runners instead of taking them
  over.
- **Failure.** A `Resume` that fails leaves the generation pending and refuses `node.update.confirm`; the update
  watchdog restores the previous image, which takes the same generation back. A `TakeBack` that fails is final: the
  sessions it could not account for are released, the rest written as the same generation again and taken back once
  more (only when it named such sessions: a digest or generation mismatch would fail the same way), and, should that
  fail too, every session of the generation is released and the generation closed. When the exit handover gate is
  closed, a starting node closes any pending generation and reclaims its sessions.
- **Rollback drill injection.** For controlled rollback exercises, a node started with the explicit drill variable
  `PERSONA_HANDOVER_INJECT_VERIFY_FAIL=1` makes the taking-over image's `Resume` Verify stage return a synthetic
  mismatch wrapping `handover.ErrVerify`, which drives the same automatic chain as a real verification failure: the
  Resume reports `rolled_back` at Verify and keeps `node.update.confirm` refused, the update watchdog restores the
  previous image, and its `TakeBack` recovers the same generation (the Verify hook runs only on Resume/Run, never on
  TakeBack). The variable is read once when the adoption coordinator is built; unset (the default) the hook is nil,
  with no behavior change and no per-request cost. The injection is test/drill-only and carries no session data.
- **Hot exit.** The exit's state machine waits in its spawn stage under a cancellable context; the process is replaced
  there. A node started again in the same process (tests) cancels it first, and its hooks then change nothing.
- **Report.** The takeover's `sessionhost.Report` (counts, digests, missing and unexpected sessions, outcome, failed
  stage and cause) is kept by the node (`handoverReport`) for `node.info.handover`. A session the state machine
  reattached but no runtime could rebuild makes it `rollback_failed` at verify (at rollback for a take back), never
  committed with a missing session.

### Capability-gated Runner handover

All additions are optional and leave the node protocol floor unchanged. Old nodes keep
`waiting_idle` and, when supported, `draining`; missing capabilities never authorize a hot switch.
A node may announce `node_hot_update_v1` only when its commit path bounds starting work to
30 seconds and admitted RPCs to 10 seconds, returning `node_update_busy` before switching
if either cannot safely finish. The hub skips its idle polling only for that capability.
It transfers the package, commits, and displays `deploy_phase: switching` through confirmation.

`node.info.runners` optionally lists `{session, runner_version, protocol, since}`; `since` is
UTC. A node advertising the capability supplies complete inventory and associates handover
evidence with its pending update transaction. It also refuses `node.update.confirm` until that
transaction's Runner handover is complete, so an older hub cannot confirm it prematurely.
The node reports optional integer `runners_before` and `runners_reattached` after handover,
including explicit zeroes for an empty inventory. These count the committed transaction's
Runner inventory, not just processes found by a later scan. A node must retain both counts
until that update is confirmed or rolled back. Runners that finish during handover must still
be accounted for as successfully reattached before their idle retirement. The new instance must
have a different `instance.id`; missing counters, negative counts or unequal counts never
confirm. The hub persists its pre-transfer count and instance with the deployment and requires
the handover inventory to cover that count. It withholds `node.update.confirm` on incomplete
evidence, reports `not_confirmed`, and leaves the existing node watchdog to restore the old binary.
An eager reconnect must never bypass this check. While reattachment is incomplete, the hub
refreshes `node.info` within the existing confirmation deadline so progress after the first
handshake can be confirmed. No new rollback RPC is introduced.

Machine snapshots optionally carry `legacy_runners`, the number of distinct conversations in
reported Runners whose nonempty version differs from the current node version. Offline inventory
is hidden. Machines explains that these conversations continue on the previous version and
switch after finishing; it does not imply that the node update is still waiting for them.
Old clients ignore added fields and unknown phases; new clients keep their generic deployment
fallback for unknown phases. Capability production and Runner retirement are separate node work.
