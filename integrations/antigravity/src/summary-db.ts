import { lstatSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { DatabaseSync, type StatementSync } from "node:sqlite";

const BASE_COLS = [
  "conversation_id",
  "status",
  "not_fully_idle",
  "killed",
  "step_count",
  "title",
  "workspace_uris",
  "last_modified_time",
] as const;

const OPT_COLS = ["parent_conversation_id", "nesting_depth", "agent_name", "last_user_input_step_index"] as const;

// agy's summary of a conversation (the raw_summary column, a CascadeTrajectorySummary) records how agy ran it in
// trajectory_metadata (field 17): parent_conversation_id (field 5), root_conversation_id (field 6) and
// interaction_mode (field 25: 1 INTERACTIVE for the terminal UI and `agy acp`, 2 NON_INTERACTIVE for print mode
// `agy -p` and non-interactive workflow subagents).
const TRAJECTORY_METADATA = 17;
const PARENT_CONVERSATION_ID = 5;
const ROOT_CONVERSATION_ID = 6;
const INTERACTION_MODE = 25;
const NON_INTERACTIVE = 2;
const UUID_RE = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

// Per-turn generation metadata in conversations/<uuid>.db (table gen_metadata, column data):
//   field 1 (response) -> field 9 (context_window_usage) -> field 10 (context_window_metadata) -> field 4 (max_context_tokens)
//   field 1 (response) -> field 19 (model, base ID such as "gemini-4-neon")
//   field 3 (request)  -> field 28 (model, full ID such as "gemini-4-neon-high")
// Unlike ACP usage_update.size (which reports the nominal catalog limit, google-antigravity/antigravity-cli#2506),
// max_context_tokens holds the backend-enforced effective / auto-compact window (e.g. 512,000) used by `agy` /context.
const GEN_RESPONSE = 1;
const GEN_REQUEST = 3;
const GEN_CONTEXT_USAGE = 9;
const GEN_CONTEXT_METADATA = 10;
const GEN_MAX_CONTEXT_TOKENS = 4;
const GEN_RESPONSE_MODEL = 19;
const GEN_REQUEST_MODEL = 28;
const GEN_MAX_BLOB_BYTES = 16 * 1024 * 1024;
const MIN_EFFECTIVE_WINDOW = 1024;
const MAX_EFFECTIVE_WINDOW = 16 * 1024 * 1024;
const CONTEXT_META_CACHE_MAX = 256;
const GEN_MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}$/;
const EFFORT_TAIL_RE = /-(?:low|medium|high|xhigh|max)$/i;
const ORCHESTRATOR_RE = /^gemini-(?:pro-)?orchestrator(?:-([a-z0-9-]+))?$/i;

export interface ConversationContextMeta {
  maxContextTokens: number;
  model: string;
  requestModel: string;
}

export interface SummaryRawMeta {
  mode: number | undefined;
  parentId: string;
  rootId: string;
}

export interface SummaryLineage {
  parentId: string;
  rootId: string;
  printMode: boolean;
}

export interface TranscriptHeadStep {
  step_index?: unknown;
  type?: unknown;
  source?: unknown;
  content?: unknown;
}

// ORCA_WORKER_PREAMBLE opens the first prompt of every worker an Orca coordinator dispatches (Orca's orchestration).
// Such a conversation reports to its coordinator, so the row lists it as a subagent (docs/integrations/orca.md
// "Mapping", #25242).
export const ORCA_WORKER_PREAMBLE = "You are working inside Orca, a multi-agent IDE. You are a dispatched worker.";

export interface RawSummaryRow {
  conversation_id: string;
  status?: string | number | null;
  not_fully_idle?: unknown;
  killed?: unknown;
  step_count?: number | null;
  title?: string | null;
  workspace_uris?: string | null;
  last_modified_time?: string | number | null;
  parent_conversation_id?: string | null;
  nesting_depth?: number | null;
  agent_name?: string | null;
  last_user_input_step_index?: number | null;
  [key: string]: unknown;
}

export interface SummaryStateRow extends RawSummaryRow {
  WorkspaceURIs: string[];
  scheduledRun: boolean;
}

export interface SummaryStoreStats {
  opens: number;
  closes: number;
  fullScans: number;
  pointLookups: number;
  cacheHits: number;
  reopens: number;
  probes: number;
  modeReads: number;
  contextReads: number;
}

export interface SummaryStateStore {
  states(): Map<string, SummaryStateRow>;
  checkedStates(): Map<string, SummaryStateRow>;
  cachedStates(): Map<string, SummaryStateRow> | undefined;
  get(rawId: string): SummaryStateRow | undefined;
  point(rawId: string): SummaryStateRow | undefined;
  printMode(rawId: string, modified: unknown): boolean;
  lineage(rawId: string, modified: unknown): SummaryLineage | undefined;
  contextMeta(rawId: string): ConversationContextMeta | undefined;
  probe(): void;
  invalidate(rawId?: string): void;
  close(): void;
  stamp(): string;
  readonly stats: SummaryStoreStats;
  readonly connected: boolean;
}

export function isAgentIntroducedHead(steps: readonly unknown[] | null | undefined): boolean {
  if (!Array.isArray(steps)) return false;
  for (const step of steps) {
    if (!step || typeof step !== "object") continue;
    const typed = step as TranscriptHeadStep;
    const type = String(typed.type || "").trim().toUpperCase();
    const source = String(typed.source || "").trim().toUpperCase();
    if (!type && !source) continue;
    return (
      type === "SYSTEM_MESSAGE" ||
      type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" ||
      (type === "USER_INPUT" && Boolean(source) && source !== "USER_EXPLICIT" && source !== "SYSTEM")
    );
  }
  return false;
}

// USER_REQUEST_TAG wraps a prompt typed into agy as its transcript stores it: "<USER_REQUEST>\n<the prompt>…" (#25337).
const USER_REQUEST_TAG = "<USER_REQUEST>";

const SCHEDULED_RUN = /^\[(?:LOOP|CRON|SCHEDULED)(?:_[A-Z0-9]+)+\] id=[\w.-]+(?: [a-z_]+=\S+){2}(?:\s|$)/;

// A generated summary can replace the preview with a title. Only consider
// the first line of an explicit request at step zero, never nested examples.
export function isScheduledHead(step: TranscriptHeadStep | undefined): boolean {
  // Match explicitInput for an optional string source. Reject malformed values.
  return step?.step_index === 0 && step.type === "USER_INPUT" &&
    (step.source === undefined || step.source === "" || step.source === "USER_EXPLICIT") &&
    typeof step.content === "string" && step.content.startsWith(USER_REQUEST_TAG + "\n") &&
    SCHEDULED_RUN.test(step.content.slice(USER_REQUEST_TAG.length + 1));
}

// isOrcaWorkerHead: the conversation's first prompt is Orca's dispatch preamble, bare or inside agy's USER_REQUEST tag.
export function isOrcaWorkerHead(steps: readonly unknown[] | null | undefined): boolean {
  if (!Array.isArray(steps)) return false;
  for (const step of steps) {
    if (!step || typeof step !== "object") continue;
    const typed = step as TranscriptHeadStep;
    if (String(typed.type || "").trim().toUpperCase() !== "USER_INPUT") continue;
    if (typeof typed.content !== "string") return false;
    let text = typed.content.trimStart();
    if (text.startsWith(USER_REQUEST_TAG)) text = text.slice(USER_REQUEST_TAG.length).trimStart();
    return text.startsWith(ORCA_WORKER_PREAMBLE);
  }
  return false;
}

function varint(buf: Uint8Array, at: number): [value: number, next: number] | undefined {
  let value = 0;
  for (let shift = 0, i = at; i < buf.length && shift < 64; shift += 7, i++) {
    const byte = buf[i] ?? 0;
    value += (byte & 0x7f) * 2 ** shift;
    if (byte < 0x80) return [value, i + 1];
  }
  return undefined;
}

// protoField is the last value of a top-level field of the protobuf message buf: a number for a varint field, the
// bytes of a length-delimited one. It is undefined when the field is absent or buf is not a well-formed message.
function protoField(buf: Uint8Array, field: number): number | Uint8Array | undefined {
  let found: number | Uint8Array | undefined;
  let i = 0;
  while (i < buf.length) {
    const key = varint(buf, i);
    if (!key) return undefined;
    const number = Math.floor(key[0] / 8);
    const wire = key[0] % 8;
    i = key[1];
    if (wire === 0) {
      const value = varint(buf, i);
      if (!value) return undefined;
      if (number === field) found = value[0];
      i = value[1];
    } else if (wire === 2) {
      const length = varint(buf, i);
      if (!length || length[1] + length[0] > buf.length) return undefined;
      if (number === field) found = buf.subarray(length[1], length[1] + length[0]);
      i = length[1] + length[0];
    } else if (wire === 1) {
      i += 8;
    } else if (wire === 5) {
      i += 4;
    } else {
      return undefined;
    }
  }
  return i === buf.length ? found : undefined;
}

function protoUuid(buf: Uint8Array, field: number): string {
  const raw = protoField(buf, field);
  if (!(raw instanceof Uint8Array) || raw.length === 0 || raw.length > 64) return "";
  const text = Buffer.from(raw.buffer, raw.byteOffset, raw.byteLength).toString("utf8").trim();
  return UUID_RE.test(text) ? text.toLowerCase() : "";
}

function protoModel(buf: Uint8Array, field: number): string {
  const raw = protoField(buf, field);
  if (!(raw instanceof Uint8Array) || raw.length === 0 || raw.length > 128) return "";
  const text = Buffer.from(raw.buffer, raw.byteOffset, raw.byteLength).toString("utf8").trim();
  return GEN_MODEL_RE.test(text) ? text : "";
}

export function parseGenMetadataContext(data: unknown): ConversationContextMeta | undefined {
  if (!(data instanceof Uint8Array) || data.length === 0 || data.length > GEN_MAX_BLOB_BYTES) return undefined;
  const response = protoField(data, GEN_RESPONSE);
  if (!(response instanceof Uint8Array)) return undefined;
  const usage = protoField(response, GEN_CONTEXT_USAGE);
  if (!(usage instanceof Uint8Array)) return undefined;
  const meta = protoField(usage, GEN_CONTEXT_METADATA);
  if (!(meta instanceof Uint8Array)) return undefined;
  const maxTokens = protoField(meta, GEN_MAX_CONTEXT_TOKENS);
  if (
    typeof maxTokens !== "number" ||
    !Number.isSafeInteger(maxTokens) ||
    maxTokens < MIN_EFFECTIVE_WINDOW ||
    maxTokens > MAX_EFFECTIVE_WINDOW
  ) {
    return undefined;
  }
  const model = protoModel(response, GEN_RESPONSE_MODEL);
  const request = protoField(data, GEN_REQUEST);
  const requestModel = request instanceof Uint8Array ? protoModel(request, GEN_REQUEST_MODEL) : "";
  return { maxContextTokens: maxTokens, model, requestModel };
}

function normalizeModelBase(id: string | undefined): string {
  const trimmed = typeof id === "string" ? id.trim().toLowerCase() : "";
  if (!trimmed) return "";
  const slash = trimmed.lastIndexOf("/");
  const bare = slash >= 0 ? trimmed.slice(slash + 1) : trimmed;
  return bare.replace(EFFORT_TAIL_RE, "");
}

function modelMatchesGenMeta(meta: ConversationContextMeta, activeModel?: string, usageModel?: string): boolean {
  const active = typeof activeModel === "string" ? activeModel.trim() : "";
  const usage = typeof usageModel === "string" ? usageModel.trim() : "";
  const target = active && ORCHESTRATOR_RE.test(active) ? usage : active || usage;
  if (!target) return true;
  const targetBase = normalizeModelBase(target);
  if (!targetBase) return true;
  const recorded = [meta.requestModel, meta.model].map(normalizeModelBase).filter(Boolean);
  if (!recorded.length) {
    return !active || !usage || normalizeModelBase(active) === normalizeModelBase(usage);
  }
  return recorded.includes(targetBase);
}

// resolveEffectiveContextWindow prefers the smaller positive capacity when agy's local gen_metadata records a
// backend-enforced max_context_tokens for the same model family, while staying compatible when upstream fixes
// ACP usage_update.size or raises the model's effective limit.
export function resolveEffectiveContextWindow(
  reportedWindow: number | undefined,
  meta: ConversationContextMeta | undefined,
  activeModel?: string,
  usageModel?: string,
): number {
  const reported =
    typeof reportedWindow === "number" && Number.isSafeInteger(reportedWindow) && reportedWindow > 0 ? reportedWindow : 0;
  if (!meta || !modelMatchesGenMeta(meta, activeModel, usageModel)) return reported;
  return reported > 0 ? Math.min(reported, meta.maxContextTokens) : meta.maxContextTokens;
}

// summaryMetaOf reads interaction_mode, parent_conversation_id and root_conversation_id from raw_summary's
// trajectory_metadata (field 17). Missing or malformed fields stay empty/undefined.
export function summaryMetaOf(rawSummary: unknown): SummaryRawMeta {
  if (!(rawSummary instanceof Uint8Array)) return { mode: undefined, parentId: "", rootId: "" };
  const metadata = protoField(rawSummary, TRAJECTORY_METADATA);
  if (!(metadata instanceof Uint8Array)) return { mode: undefined, parentId: "", rootId: "" };
  const mode = protoField(metadata, INTERACTION_MODE);
  return {
    mode: typeof mode === "number" ? mode : undefined,
    parentId: protoUuid(metadata, PARENT_CONVERSATION_ID),
    rootId: protoUuid(metadata, ROOT_CONVERSATION_ID),
  };
}

// interactionModeOf is the interaction mode agy recorded in a conversation's raw_summary, or undefined when there is
// none (an older agy, a summary written before the conversation's metadata, a value that does not parse).
export function interactionModeOf(rawSummary: unknown): number | undefined {
  return summaryMetaOf(rawSummary).mode;
}

interface SummaryDbStat {
  id: string;
  stamp: string;
}

function fileStat(target: string): SummaryDbStat {
  try {
    const s = statSync(target, { bigint: true });
    const id = `${s.dev}:${s.ino}`;
    return { id, stamp: `${id}:${s.size}:${s.mtimeNs}` };
  } catch {
    return { id: "", stamp: "-" };
  }
}

function regularFileStat(target: string, ignoreEmpty = false): SummaryDbStat {
  try {
    const s = lstatSync(target, { bigint: true });
    if (!s.isFile() || (ignoreEmpty && s.size === 0n)) return { id: "", stamp: "-" };
    const id = `${s.dev}:${s.ino}`;
    return { id, stamp: `${id}:${s.size}:${s.mtimeNs}` };
  } catch {
    return { id: "", stamp: "-" };
  }
}

export function summaryFileSignature(target: string): string {
  return fileStat(target).stamp;
}

function statSummaryDb(dbPath: string): SummaryDbStat {
  const info = fileStat(dbPath);
  info.stamp += `|wal:${summaryFileSignature(dbPath + "-wal")}`;
  return info;
}

export function summaryStamp(dbPath: string): string {
  return statSummaryDb(dbPath).stamp;
}

function shapedRow(row: RawSummaryRow): SummaryStateRow {
  let workspaceUris: string[] = [];
  if (typeof row.workspace_uris === "string") {
    try {
      const parsed: unknown = JSON.parse(row.workspace_uris);
      if (Array.isArray(parsed)) {
        workspaceUris = parsed.filter((uri): uri is string => typeof uri === "string" && Boolean(uri));
      }
    } catch {
      // Malformed workspace_uris falls back to an empty array.
    }
  }
  // A dispatcher envelope carries a run id and named arguments. Keep neither the
  // preview nor any argument in the cache or on the wire. A title is not evidence.
  const { preview, ...summary } = row;
  const scheduledRun = typeof preview === "string" && SCHEDULED_RUN.test(preview);
  return { ...summary, WorkspaceURIs: workspaceUris, scheduledRun };
}

export function createSummaryStateStore(dbPath: string, { strict = false } = {}): SummaryStateStore {
  const stats: SummaryStoreStats = {
    opens: 0,
    closes: 0,
    fullScans: 0,
    pointLookups: 0,
    cacheHits: 0,
    reopens: 0,
    probes: 0,
    modeReads: 0,
    contextReads: 0,
  };
  const convDir = join(dirname(dbPath), "conversations");
  const contextCache = new Map<string, { stamp: string; meta: ConversationContextMeta | undefined }>();
  let db: DatabaseSync | undefined;
  let identity: string | undefined;
  let allStmt: StatementSync | undefined;
  let oneStmt: StatementSync | undefined;
  let probeStmt: StatementSync | undefined;
  let modeStmt: StatementSync | undefined;
  let snapshot: Map<string, SummaryStateRow> | undefined;
  let snapshotStamp: string | undefined;
  // A conversation's raw_summary metadata by its last_modified_time: the list asks for every conversation on each
  // pass, and the summary blob is read again only for one agy has updated since.
  const modes = new Map<string, { modified: string; meta: SummaryRawMeta }>();

  function closeConnection(): void {
    if (db) {
      try {
        db.close();
      } catch {
        // Ignore close errors while resetting stale handles.
      }
      stats.closes++;
    }
    db = undefined;
    allStmt = undefined;
    oneStmt = undefined;
    probeStmt = undefined;
    modeStmt = undefined;
    identity = undefined;
    modes.clear();
  }

  function connection(prefetched?: SummaryDbStat): DatabaseSync | undefined {
    const { id } = prefetched ?? fileStat(dbPath);
    if (!id) {
      closeConnection();
      return undefined;
    }
    if (db && identity === id) return db;
    if (db) {
      closeConnection();
      stats.reopens++;
    }
    const opened = new DatabaseSync(dbPath, { readOnly: true });
    try {
      opened.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");
      const tableInfo = opened.prepare("PRAGMA table_info(conversation_summaries)").all() as Array<{ name?: string }>;
      const have = new Set(tableInfo.map((row) => row.name));
      const cols: string[] = [...BASE_COLS, ...OPT_COLS.filter((col) => have.has(col))];
      if (have.has("preview")) cols.push("substr(preview,1,192) AS preview");
      const allSql = `SELECT ${cols.join(", ")} FROM conversation_summaries`;
      const nextAll = opened.prepare(allSql);
      const nextOne = opened.prepare(`${allSql} WHERE conversation_id = ?`);
      const nextProbe = opened.prepare("SELECT 1 FROM conversation_summaries LIMIT 1");
      const nextMode = have.has("raw_summary")
        ? opened.prepare("SELECT raw_summary FROM conversation_summaries WHERE conversation_id = ?")
        : undefined;
      db = opened;
      identity = id;
      allStmt = nextAll;
      oneStmt = nextOne;
      probeStmt = nextProbe;
      modeStmt = nextMode;
      stats.opens++;
      return db;
    } catch (error) {
      try {
        opened.close();
      } catch {
        // Ignore cleanup close error before rethrowing probe failure.
      }
      throw error;
    }
  }

  function states(prefetched?: SummaryDbStat): Map<string, SummaryStateRow> {
    const info = prefetched ?? statSummaryDb(dbPath);
    const stamp = info.stamp;
    if (snapshot && stamp === snapshotStamp) {
      stats.cacheHits++;
      return snapshot;
    }
    try {
      const conn = connection(info);
      if (!conn || !allStmt) {
        if (strict) throw new Error("Native summary database unavailable");
        snapshot = new Map();
        snapshotStamp = stamp;
        return snapshot;
      }
      const rows = allStmt.all() as unknown as RawSummaryRow[];
      const map = new Map(rows.map((row) => [row.conversation_id, shapedRow(row)]));
      if (strict && map.size !== rows.length) throw new Error("Duplicate native summary");
      for (const rawId of modes.keys()) if (!map.has(rawId)) modes.delete(rawId);
      stats.fullScans++;
      snapshot = map;
      snapshotStamp = stamp;
      return map;
    } catch (error) {
      snapshot = undefined;
      snapshotStamp = undefined;
      closeConnection();
      throw error;
    }
  }

  function cachedStates(): Map<string, SummaryStateRow> | undefined {
    if (snapshot && summaryStamp(dbPath) === snapshotStamp) return snapshot;
    return undefined;
  }

  function probe(prefetched?: SummaryDbStat): void {
    try {
      const conn = connection(prefetched);
      if (conn && probeStmt) {
        probeStmt.get();
        stats.probes++;
      }
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function checkedStates(): Map<string, SummaryStateRow> {
    const info = statSummaryDb(dbPath);
    const map = states(info);
    probe(info);
    return map;
  }

  function point(rawId: string): SummaryStateRow | undefined {
    try {
      const conn = connection();
      if (!conn || !oneStmt) return undefined;
      const row = oneStmt.get(rawId) as RawSummaryRow | undefined;
      stats.pointLookups++;
      return row ? shapedRow(row) : undefined;
    } catch (error) {
      closeConnection();
      throw error;
    }
  }

  function get(rawId: string): SummaryStateRow | undefined {
    const fresh = cachedStates();
    return fresh ? fresh.get(rawId) : point(rawId);
  }

  function readRawMeta(rawId: string, modified: unknown): SummaryRawMeta | undefined {
    if (modified === undefined || modified === null) return undefined;
    const key = String(modified);
    let entry = modes.get(rawId);
    if (!entry || entry.modified !== key) {
      try {
        const conn = connection();
        if (!conn || !modeStmt) return undefined;
        const row = modeStmt.get(rawId) as { raw_summary?: unknown } | undefined;
        stats.modeReads++;
        entry = { modified: key, meta: summaryMetaOf(row?.raw_summary) };
        modes.set(rawId, entry);
      } catch {
        closeConnection();
        return undefined;
      }
    }
    return entry.meta;
  }

  // printMode says agy ran the conversation in print mode (`agy -p`); modified is its summary row's
  // last_modified_time, absent when it has no row. It is false whenever that is not known, including a database
  // without raw_summary and a failed read: a conversation is never left out of the list on a guess.
  function printMode(rawId: string, modified: unknown): boolean {
    return readRawMeta(rawId, modified)?.mode === NON_INTERACTIVE;
  }

  function lineage(rawId: string, modified: unknown): SummaryLineage | undefined {
    const meta = readRawMeta(rawId, modified);
    if (!meta) return undefined;
    return { parentId: meta.parentId, rootId: meta.rootId, printMode: meta.mode === NON_INTERACTIVE };
  }

  function rememberContext(
    key: string,
    stamp: string,
    meta: ConversationContextMeta | undefined,
  ): ConversationContextMeta | undefined {
    contextCache.delete(key);
    contextCache.set(key, { stamp, meta });
    while (contextCache.size > CONTEXT_META_CACHE_MAX) {
      const oldest = contextCache.keys().next().value;
      if (oldest === undefined) break;
      contextCache.delete(oldest);
    }
    return meta;
  }

  // contextMeta reads the latest gen_metadata row from conversations/<rawId>.db on demand, cached by (.db, .db-wal)
  // file identity + size + mtime so unchanged sessions incur no SQLite open. Missing DBs, symlinks, schema drift,
  // or transient SQLite busy errors fall back cleanly without throwing.
  function contextMeta(rawId: string): ConversationContextMeta | undefined {
    if (typeof rawId !== "string" || !UUID_RE.test(rawId)) return undefined;
    const key = rawId.toLowerCase();
    const convDbPath = join(convDir, `${rawId}.db`);
    const dbInfo = regularFileStat(convDbPath);
    if (!dbInfo.id) {
      contextCache.delete(key);
      return undefined;
    }
    const stamp = `${dbInfo.stamp}|wal:${regularFileStat(`${convDbPath}-wal`, true).stamp}`;
    const cached = contextCache.get(key);
    if (cached && cached.stamp === stamp) return cached.meta;
    let convDb: DatabaseSync | undefined;
    try {
      convDb = new DatabaseSync(convDbPath, { readOnly: true });
      convDb.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");
      const row = convDb
        .prepare(`SELECT data FROM gen_metadata WHERE length(data) <= ${GEN_MAX_BLOB_BYTES} ORDER BY idx DESC LIMIT 1`)
        .get() as { data?: unknown } | undefined;
      stats.contextReads++;
      return rememberContext(key, stamp, parseGenMetadataContext(row?.data));
    } catch (error) {
      const msg = String((error as { message?: unknown })?.message ?? "");
      if (/no such table/i.test(msg)) {
        stats.contextReads++;
        return rememberContext(key, stamp, undefined);
      }
      return cached?.meta;
    } finally {
      if (convDb) {
        try {
          convDb.close();
        } catch {
          // Ignore close errors on read-only conversation probes.
        }
      }
    }
  }

  function invalidate(rawId?: string): void {
    snapshot = undefined;
    snapshotStamp = undefined;
    if (rawId === undefined) {
      modes.clear();
      contextCache.clear();
    } else {
      modes.delete(rawId);
      contextCache.delete(rawId.toLowerCase());
    }
  }

  function close(): void {
    closeConnection();
    invalidate();
  }

  return {
    states,
    checkedStates,
    cachedStates,
    get,
    point,
    printMode,
    lineage,
    contextMeta,
    probe,
    invalidate,
    close,
    stamp: () => summaryStamp(dbPath),
    stats,
    get connected(): boolean {
      return db !== undefined;
    },
  };
}
