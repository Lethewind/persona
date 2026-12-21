# Profiling a Persona process

Who this is for: maintainers and Agents finding out where a hub, manager or node spends its CPU. Nobody using Persona
needs it, and nothing in the apps turns it on.

The hub (`personad hub`), the manager (`personad assistant`, `persona-manager`), the node (`personad node`,
`persona-node node`) and the other `personad` commands can record a Go CPU profile of themselves on request
(`server/internal/selfprofile`, #19140). It is **off** by default and can only be turned on from the machine the process
runs on: by an environment variable when the process starts, and then a file in the directory it names. Nothing listens
on a port.

The split-out `persona-hub` program has no switch: the packages it may link are a fixed list (`internal/depguard`), and
this one is not on it. A hub run as `personad hub`, as the hub machine runs it, has the switch, and so does the manager
in either form.

## Turning it on

Set `PERSONA_PROFILE_DIR` to an absolute directory in the process's environment and start (or restart) the process. A
process started without it never looks at anything. With it, the process looks in that directory every 5 seconds for a
file named `start`, and logs one line saying so (`selfprofile: put a file named "start" in …`).

Restarting the hub, the manager or a node interrupts what runs there: do it when that is acceptable.

- **A Mac's resident node** (launchd `com.persona.node`, `docs/operations/link.md`):
  `launchctl setenv PERSONA_PROFILE_DIR /tmp/persona-profiles`, then `launchctl kickstart -k gui/$(id -u)/com.persona.node`.
- **The hub machine** (systemd user unit `personad`; the manager and a node the hub starts there inherit its
  environment): `systemctl --user set-environment PERSONA_PROFILE_DIR=/tmp/persona-profiles`, then
  `systemctl --user restart personad`.
- **A node the hub starts over ssh** (`personad node --stdio`): it has the environment of the ssh command on that
  computer, so export the variable in the file the remote shell reads for commands (`~/.zshenv` for zsh; `~/.bashrc` for
  bash on most systems). It takes effect the next time the hub starts that node.
- **A process you start yourself**: `PERSONA_PROFILE_DIR=/tmp/persona-profiles personad …`.

Create the directory first (`mkdir -m 700 /tmp/persona-profiles`). One directory can serve several processes: each
names its files after itself.

## Recording

1. `touch /tmp/persona-profiles/start`: within 5 seconds every process watching the directory starts recording.
2. Let it run through what you want to see (a few minutes of the idle load, a busy period).
3. `rm /tmp/persona-profiles/start`: within 5 seconds each one stops and writes, next to it,
   `<role>-<pid>-<UTC time>.cpu.pprof`, `.heap.pprof` and `.goroutines.txt`. The role is the command (`hub`,
   `assistant`, `node`, `mcp`; `manager` for `persona-manager`).

A recording stops by itself after 10 minutes, even with `start` still there. A `start` left in place records once: to
record again, `touch` it again (a newer modification time) or remove it and create it anew.

Read the CPU profile with Go's tools on any computer (the file carries its function names):
`go tool pprof -top -nodecount=40 <file>.cpu.pprof`, or `go tool pprof -http=127.0.0.1:0 <file>.cpu.pprof` for the
graph in a local browser. Unlike `sample` on macOS, which loses the Go caller of every system call in a stripped
binary, the profile attributes time in system calls (`stat`, `fork`, reading pipes) to the Go code that made them.

## Turning it off

- Stop a recording: remove `start`.
- Stop the watching: remove the variable and restart the process (`launchctl unsetenv PERSONA_PROFILE_DIR` and the same
  `kickstart -k`; `systemctl --user unset-environment PERSONA_PROFILE_DIR` and `restart personad`; take it out of
  `~/.zshenv` / `~/.bashrc` for an ssh-started node).
- Delete the profiles when done (`rm -r /tmp/persona-profiles`).

## Cost and what the files hold

Off, it costs nothing: no goroutine runs. Watching costs one `stat` every 5 seconds. Recording costs what Go's CPU
profiler costs (100 samples a second, a few percent of the profiled work).

The files hold function names, source file paths of the build, call stacks and counts (CPU samples, allocated and live
memory per call site); `.goroutines.txt` lists stacks without argument values. They hold no messages, tokens or other
data the process handles. They are written readable by your user alone (0600); keep them on the machine or share them
only with maintainers.

## Manager bus traffic

Native low-cardinality bus frame and byte counters are always on in memory, exported directly to OTel metrics (when
configured) and exposed in `/api/v1/health/deep` (`bus_counters`) without parsing log lines. Per-minute log summaries
are off by default: set `PERSONA_BUS_STATS=1` in the hub's environment and restart it to additionally log
`bus traffic minute=…` lines. Each line gives the manager ID, connection generation, direction from the hub, and
RPC method or event for a UTC minute. Replies use the request's method with `:resp` and unmatched replies use
`unknown:resp`. The count, total bytes and largest envelope measure serialized RPC messages before WebSocket compression,
excluding transport headers. The hub includes route templates and known device operations where available. The summaries
contain only metadata. Remove the variable and restart the hub to turn per-minute logging off.

## Memory guard

The manager (`persona-manager assistant`, `personad assistant`) also guards its own memory, always on
(`server/internal/memguard`, #23433). A runaway manager used to fill its container until the kernel's OOM killer acted,
and it killed every extension first: they carry a 512 MiB `GOMEMLIMIT` and a higher OOM priority
(`server/internal/extmgr/extension_resources.go`), the manager had neither.

- **Soft memory limit.** At start, when `GOMEMLIMIT` is not set, the manager defaults to a soft memory limit of 60% of its
  cgroup's memory limit (cgroup v2 `memory.max`, v1 `memory.limit_in_bytes`, the tightest on the way up from its own
  cgroup), never below 256 MiB unless that is over 90% of the cgroup's limit. Without a cgroup limit (a Mac, a host
  without one) it sets none. One log line says what it set and why (`memguard: soft memory limit …`). A soft limit turns
  a growing heap into garbage-collection work; a heap that really outgrows the limit still runs out.
- **Snapshots.** Once a minute it reads the Go runtime's own metrics. When the memory in use (what the soft limit counts)
  passes 75% of the soft limit (half the cgroup's limit without one), it writes a heap profile and its goroutines' stacks
  to `logs/diagnostics/` in the runtime home, named `<UTC time>-assistant-<pid>.heap.pprof` and `.goroutines.txt`, at
  most once every 10 minutes, keeping the newest 5 snapshots, and logs one line with the sizes, the goroutine count and
  the snapshot's name. Read them as above: `go tool pprof -top -sample_index=inuse_space <file>.heap.pprof`.

The files hold what the profiles above hold, nothing else; nothing listens on a port. The environment of the manager
tunes it, each value a non-negative integer where 0 turns that part off:

| Variable | Default | What it sets |
| --- | --- | --- |
| `GOMEMLIMIT` | unset | Go's own; when set, the manager keeps it and sets no limit of its own |
| `PERSONA_MANAGER_MEMORY_MB` | unset | the soft limit in MiB instead of a share of the cgroup's limit |
| `PERSONA_MANAGER_MEMORY_PERCENT` | `60` | the share of the cgroup's limit (at most 95) |
| `PERSONA_MANAGER_SHARED_EXTENSIONS` | `0` | For two or more extension processes sharing the cgroup, the default manager percentage is `floor(200 / (extension count + 2))` (minimum 1%, subject to the heap floor). This default also sets a GC target of 50 unless `GOGC` is set. Explicit memory limits or percentages bypass both defaults. |
| `PERSONA_MANAGER_SNAPSHOT_MB` | 75% of the soft limit | the memory in use, in MiB, past which a snapshot is written |
