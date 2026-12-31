import { execFile } from "node:child_process";
import { readdirSync, readFileSync, readlinkSync, statSync } from "node:fs";
import { basename, join } from "node:path";

// An agy CLI in a terminal holds an exclusive flock on presence/<conversation>.lock for as long as it has that
// conversation open, and leaves the empty file behind when it exits; the companion's `agy acp` takes none (#13451).
// The companion only reads that lock. Taking it, even a shared lock for an instant, makes a CLI that opens the
// conversation in that instant warn that it is already open and run its whole session without the lock: agy tries
// LOCK_EX|LOCK_NB once and never again (#14561).
//
// The lock alone does not settle it. An agy that opens a conversation while another process holds its lock runs it
// without one, and never takes it later (#23231). What every agy keeps is a descriptor on brain/<conversation> for each
// conversation it has opened. So a conversation counts as open when an agy outside the companion's own process tree, and
// not an `agy acp`, has its presence lock or its brain directory open. When that cannot be read, it counts as open:
// a refused message is said, a forked conversation is lost (docs/lessons/agents.md).
//
// Linux tells it from /proc/locks and /proc/<pid>/fd. macOS tells it from lsof and ps, too slow to ask on every list:
// the answer is asked off the hot path, kept for a few seconds, and asked afresh for a call that would drive the
// conversation (#18988: without it an idle terminal agy looked free). Windows can only see the file. The node reads the
// same things the same way (server/internal/node/agentexec/agy/panebind).

/** What the companion can tell about an agy CLI on a conversation. */
export type LockState =
  /** no presence file: no agy CLI ever opened the conversation */
  | "missing"
  /** an agy CLI has the conversation open */
  | "held"
  /** a CLI opened the conversation once and nobody has it open now */
  | "free"
  /** there is a presence file and whether an agy has it open cannot be read: taken for open */
  | "unknown"
  /** there is a presence file, and this system offers nothing to read it with (Windows) */
  | "unprobed";

/** How long after another process wrote a conversation it counts as at work there. */
export const CLI_WRITE_MS = 60_000;

/** The files /proc/locks lists with an exclusive flock, each as "<major>:<minor>:<inode>" in decimal. */
export function heldFlocks(text: string): Set<string> {
  const held = new Set<string>();
  for (const line of text.split("\n")) {
    // Linux fs/locks.c: "<id>: FLOCK  ADVISORY  WRITE <pid> <major hex>:<minor hex>:<inode> <start> <end>". A waiter's
    // line puts "->" after the id, so its second field is never FLOCK.
    const fields = line.trim().split(/\s+/);
    if (fields.length < 8 || !/^\d+:$/.test(fields[0]!) || fields[1] !== "FLOCK" || fields[3] !== "WRITE") continue;
    const file = /^([\da-f]+):([\da-f]+):(\d+)$/i.exec(fields[5]!);
    if (file) held.add(`${parseInt(file[1]!, 16)}:${parseInt(file[2]!, 16)}:${BigInt(file[3]!)}`);
  }
  return held;
}

/** A Linux file's device and inode as heldFlocks names them; dev is st_dev as the kernel encodes it (glibc's major/minor). */
export function flockKey(dev: bigint, ino: bigint): string {
  const major = ((dev >> 8n) & 0xfffn) | ((dev >> 32n) & ~0xfffn);
  const minor = (dev & 0xffn) | ((dev >> 12n) & ~0xffn);
  return `${major}:${minor}:${ino}`;
}

/**
 * Whether argv starts an `agy acp`, after the global flags agy takes before its command (panebind.ArgvIsACP). An unknown
 * flag reads as not acp, so a terminal's agy is never left out.
 */
export function argvIsAcp(argv: readonly string[]): boolean {
  const valued = new Set(["settings", "gemini_dir", "app_data_dir", "log-file", "add-dir", "agent", "conversation", "r",
    "resume", "effort", "i", "prompt-interactive", "input-format", "json-schema", "mode", "model", "output-format", "p",
    "print", "prompt", "print-timeout", "project"]);
  const bare = new Set(["c", "continue", "dangerously-skip-permissions", "disable-slash-commands", "new-project",
    "remote-agent", "remote-control", "sandbox"]);
  for (let i = 1; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--") return argv[i + 1] === "acp";
    if (!arg.startsWith("-") || arg === "-") return arg === "acp";
    const flag = arg.replace(/^--?/, "");
    if (!flag || flag.startsWith("-") || flag.startsWith("=")) return false;
    const [name = "", inline] = flag.split(/=(.*)/s);
    if (valued.has(name)) {
      if (inline === undefined) i++;
    } else if (!bare.has(name)) return false;
  }
  return false;
}

/** Whether a process runs agy, by its program or the script it runs (agyprocs.isAgy). */
export function isAgyArgv(argv: readonly string[], program = "agy"): boolean {
  return argv.slice(0, 2).some(name => {
    const base = basename(name);
    return name !== "" && (base.toLowerCase().startsWith("agy") || base === basename(program));
  });
}

/** One process as the scan sees it. */
export interface Proc {
  pid: number;
  ppid: number;
  argv: string[];
}

/**
 * The agys whose descriptors say they have a conversation open in a terminal: agy processes that are not an `agy acp`
 * and not under self, the companion, whose own agys open brain directories too.
 */
export function terminalAgys(procs: ReadonlyMap<number, Proc>, self: number, program = "agy"): Proc[] {
  const under = (pid: number) => {
    for (let at = pid, steps = 0; at > 1 && steps < 256; steps++) {
      if (at === self) return true;
      const p = procs.get(at);
      if (!p) return false;
      at = p.ppid;
    }
    return false;
  };
  return [...procs.values()].filter(p => p.pid !== self && isAgyArgv(p.argv, program) && !argvIsAcp(p.argv) && !under(p.pid));
}

/**
 * The conversations whose brain directory each path is or lies under: agy keeps brain/<id> open, and may hold a file
 * under it, its transcript or .system_generated, instead (panebind.BrainConversations).
 */
export function brainConversations(paths: Iterable<string>): Set<string> {
  const found = new Set<string>();
  for (const path of paths) {
    const m = /(?:^|\/)brain\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:\/|$)/i.exec(path);
    if (m) found.add(m[1]!.toLowerCase());
  }
  return found;
}

const gone = (error: unknown) => {
  const { code } = error as NodeJS.ErrnoException;
  return code === "ENOENT" || code === "ESRCH";
};

/**
 * Linux: by conversation, the terminal agys that have its brain directory open; null when the processes cannot all be
 * read (one whose descriptors this user cannot see, or no /proc).
 */
export function linuxBrainHolders(procDir: string, self: number, program = "agy"): Map<string, number[]> | null {
  const procs = new Map<number, Proc>();
  let names;
  try {
    names = readdirSync(procDir);
  } catch {
    return null;
  }
  for (const name of names) {
    if (!/^\d+$/.test(name)) continue;
    const pid = Number(name);
    try {
      const argv = readFileSync(join(procDir, name, "cmdline"), "utf8").split("\0").filter(Boolean);
      if (!argv.length) continue; // a kernel thread or a zombie
      const stat = readFileSync(join(procDir, name, "stat"), "utf8");
      procs.set(pid, { pid, ppid: Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]), argv });
    } catch (error) {
      if (!gone(error)) return null;
    }
  }
  const holders = new Map<string, number[]>();
  for (const agy of terminalAgys(procs, self, program)) {
    const fdDir = join(procDir, String(agy.pid), "fd");
    let fds;
    try {
      fds = readdirSync(fdDir);
    } catch (error) {
      if (gone(error)) continue;
      return null;
    }
    const targets: string[] = [];
    for (const fd of fds) {
      try {
        targets.push(readlinkSync(join(fdDir, fd)));
      } catch {} // a descriptor closed meanwhile
    }
    for (const id of brainConversations(targets)) holders.set(id, [...holders.get(id) ?? [], agy.pid]);
  }
  return holders;
}

/** Runs a program: its exit code and output; rejects when it cannot run or times out. */
export type Run = (file: string, args: string[]) => Promise<{ code: number; stdout: string }>;

const defaultRun: Run = (file, args) => new Promise((resolve, reject) => {
  execFile(file, args, { timeout: 2000, maxBuffer: 1 << 20, windowsHide: true }, (error, stdout) => {
    const code = (error as { code?: unknown } | null)?.code;
    if (error && typeof code !== "number") reject(error);
    else resolve({ code: typeof code === "number" ? code : 0, stdout: String(stdout) });
  });
});

/**
 * macOS: whether a terminal agy has any of files open, or anything in or under dirs, by lsof for the files and ps for
 * whose they are; undefined when that cannot be told. lsof exits 1 when one of them is open nowhere, so 1 still answers.
 */
export async function darwinHeld(files: readonly string[], dirs: readonly string[], self: number, run: Run, program = "agy"): Promise<boolean | undefined> {
  try {
    // +D lists every file open in or below a directory, the directory itself included: agy may hold only a transcript or
    // a .system_generated file under brain/<id> (panebind.BrainConversations).
    const open = await run("/usr/sbin/lsof", ["-n", "-P", "-F", "p", ...dirs.flatMap(dir => ["+D", dir]), "--", ...files]);
    if (open.code !== 0 && open.code !== 1) return undefined;
    const pids = new Set(open.stdout.split("\n").filter(line => /^p\d+$/.test(line)).map(line => Number(line.slice(1))));
    if (!pids.size) return false;
    const listed = await run("/bin/ps", ["-A", "-o", "pid=,ppid=,args="]);
    if (listed.code !== 0) return undefined;
    const procs = new Map<number, Proc>();
    for (const line of listed.stdout.split("\n")) {
      const m = /^\s*(\d+)\s+(\d+)\s+(.*)$/.exec(line);
      if (m) procs.set(Number(m[1]), { pid: Number(m[1]), ppid: Number(m[2]), argv: m[3]!.trim().split(/\s+/) });
    }
    return terminalAgys(procs, self, program).some(p => pids.has(p.pid));
  } catch {
    return undefined;
  }
}

export interface PresenceProbeOptions {
  /** the system to read it on; process.platform when absent */
  platform?: NodeJS.Platform;
  /** where Linux lists processes; /proc when absent, and its locks file the lock table */
  procDir?: string;
  /** the kernel's lock table; <procDir>/locks when absent */
  procLocks?: string;
  /** how long one read answers for every conversation; 3s when absent */
  ttlMs?: number;
  now?: () => number;
  /** the companion's own process, whose agys are left out; process.pid when absent */
  self?: number;
  /** what Persona starts agy as, which counts as agy too */
  program?: string;
  /** runs lsof and ps on macOS */
  run?: Run;
  /** told when a macOS answer that came in changed what a conversation reads */
  onChange?: (conversation: string) => void;
}

export interface PresenceProbe {
  /** What is known now, without waiting. On macOS a recent answer, else "unknown", and a fresh one is asked for. */
  state(conversation: string, dirs: readonly string[]): LockState;
  /**
   * Asked afresh, for a call that would drive the conversation. A promise only where the answer must be asked for
   * (macOS, with a presence file): a call that needs none goes on without yielding, as it did before.
   */
  fresh(conversation: string, dirs: readonly string[]): LockState | Promise<LockState>;
}

/** Reads whether an agy CLI has a conversation open, without taking its lock. dirs: where its presence and brain may be. */
export function createPresenceProbe(opts: PresenceProbeOptions = {}): PresenceProbe {
  const platform = opts.platform ?? process.platform, procDir = opts.procDir ?? "/proc";
  const procLocks = opts.procLocks ?? join(procDir, "locks"), ttlMs = opts.ttlMs ?? 3000, now = opts.now ?? Date.now;
  const self = opts.self ?? process.pid, program = opts.program ?? "agy", run = opts.run ?? defaultRun;
  const files = (conversation: string, dirs: readonly string[]) => {
    const locks: { path: string; dev: bigint; ino: bigint }[] = [];
    let unreadable = false;
    for (const dir of new Set(dirs)) {
      const path = join(dir, "presence", `${conversation}.lock`);
      try {
        const st = statSync(path, { bigint: true });
        if (!st.isDirectory()) locks.push({ path, dev: st.dev, ino: st.ino });
      } catch (error) {
        if (!gone(error) && (error as NodeJS.ErrnoException).code !== "ENOTDIR") unreadable = true;
      }
    }
    return { locks, unreadable, brains: [...new Set(dirs)].map(dir => join(dir, "brain", conversation)) };
  };
  // Linux: one read of the lock table and of the processes answers every conversation for ttlMs.
  let table: Set<string> | null = null, tableAt = -Infinity;
  let holders: Map<string, number[]> | null = null, holdersAt = -Infinity;
  const linux = (conversation: string, dirs: readonly string[], fresh: boolean): LockState => {
    const { locks, unreadable } = files(conversation, dirs);
    if (!locks.length) return unreadable ? "unknown" : "missing";
    const at = now();
    if (fresh || at - tableAt >= ttlMs) {
      try {
        table = heldFlocks(readFileSync(procLocks, "utf8"));
      } catch {
        table = null;
      }
      tableAt = at;
    }
    // The file is stat-ed before the table is read, as the node does: a CLI that creates the file and takes its lock
    // after the read leaves it missing here, never free.
    if (table && locks.some(lock => table!.has(flockKey(lock.dev, lock.ino)))) return "held";
    if (fresh || at - holdersAt >= ttlMs) {
      holders = linuxBrainHolders(procDir, self, program);
      holdersAt = at;
    }
    if (!holders) return "unknown";
    // Every agy that has the conversation open keeps its brain directory open, the one holding the lock too: when no
    // terminal agy has it, nobody has the conversation open, even where the lock table cannot be read. A presence file
    // that could not be read leaves that open, as on macOS: refuse rather than fork (docs/lessons/agents.md, #23231).
    if (holders.get(conversation.toLowerCase())?.length) return "held";
    return unreadable ? "unknown" : "free";
  };
  // macOS: answers by conversation, each asked at most once at a time.
  const answers = new Map<string, { state: LockState; at: number }>(), asking = new Map<string, Promise<LockState>>();
  const darwin = (conversation: string, dirs: readonly string[]): Promise<LockState> => {
    const pending = asking.get(conversation);
    if (pending) return pending;
    const { locks, unreadable, brains } = files(conversation, dirs);
    if (!locks.length && !unreadable) return Promise.resolve("missing");
    const asked = (async (): Promise<LockState> => {
      const existing = brains.filter(path => {
        try { return statSync(path).isDirectory(); } catch { return false; }
      });
      const held = await darwinHeld(locks.map(lock => lock.path), existing, self, run, program);
      return held === undefined || unreadable && !held ? "unknown" : held ? "held" : "free";
    })().then(state => {
      const before = answers.get(conversation)?.state;
      answers.set(conversation, { state, at: now() });
      if (answers.size > 512) answers.delete(answers.keys().next().value!);
      if (before !== undefined && before !== state) opts.onChange?.(conversation);
      return state;
    }).finally(() => asking.delete(conversation));
    asking.set(conversation, asked);
    return asked;
  };
  const other = (conversation: string, dirs: readonly string[]): LockState => {
    const { locks, unreadable } = files(conversation, dirs);
    // Windows sees only the file; one that cannot be read may be a CLI's, and is taken for open.
    return unreadable ? "unknown" : locks.length ? "unprobed" : "missing";
  };
  return {
    state(conversation, dirs) {
      if (platform === "linux") return linux(conversation, dirs, false);
      if (platform !== "darwin") return other(conversation, dirs);
      const { locks, unreadable } = files(conversation, dirs);
      if (!locks.length && !unreadable) return "missing";
      const answer = answers.get(conversation);
      if (answer && now() - answer.at < ttlMs) return answer.state;
      void darwin(conversation, dirs).catch(() => {});
      // Until the new answer comes, one that said held still holds; anything else cannot be told.
      return answer?.state === "held" ? "held" : "unknown";
    },
    fresh(conversation, dirs) {
      if (platform === "linux") return linux(conversation, dirs, true);
      if (platform !== "darwin") return other(conversation, dirs);
      const { locks, unreadable } = files(conversation, dirs);
      return !locks.length && !unreadable ? "missing" : darwin(conversation, dirs);
    },
  };
}

/** What a presence lock and the conversation's last write say about an agy CLI on it. */
export interface CliPresence {
  state: LockState;
  /** an agy CLI has it open, or that cannot be told; on Windows only while another process wrote it in the last minute */
  open: boolean;
  /** another process than the companion wrote it in the last minute, while a CLI has it open or may have */
  writing: boolean;
  /** the CLI closed it, or nobody wrote it for a minute */
  settled: boolean;
  /** when writing stops counting, 0 when not writing */
  quietAt: number;
}

/**
 * The CLI's part in a conversation from what the probe read and when its files were last written (0: never, or not
 * known). ownWrite: the companion's own turn may have written them. undefined for a conversation no CLI ever opened.
 */
export function cliPresence(state: LockState, writtenAt: number, now: number, ownWrite: boolean): CliPresence | undefined {
  if (state === "missing") return undefined;
  const recent = writtenAt > 0 && now - writtenAt < CLI_WRITE_MS;
  const writing = state !== "free" && recent && !ownWrite;
  return {
    state,
    open: state === "held" || state === "unknown" || state === "unprobed" && writing,
    writing,
    settled: state === "free" || writtenAt > 0 && !recent,
    quietAt: writing ? writtenAt + CLI_WRITE_MS : 0,
  };
}
