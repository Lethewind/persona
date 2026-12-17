// Client helpers and wire types for the read-only Live Swarm Board (loaded lazily off the first screen).
import { api, ApiError, enc, sessionPath } from "./api";
import { ownerHeaders } from "./manager-choice";
import type { Session } from "./types";

export type SwarmMemberState = "working" | "waiting" | "stopped" | "unknown";

/** Backward-compatible worker item on GET /sessions/:mid/:sid/info. */
export interface SwarmWorker {
  name: string;
  state: SwarmMemberState | (string & {});
}

/** Optional lightweight summary on GET /sessions/:mid/:sid/info. */
export interface SwarmInfoSummary {
  present: boolean;
  swarm_id?: string;
  title?: string;
  active: boolean;
  worker_count: number;
  working_count: number;
  waiting_count: number;
  stopped_count: number;
  member_count: number;
}

export interface SwarmMeta {
  swarm_id?: string;
  title?: string;
  backend?: string;
  version?: number;
  created_at?: string;
}

export interface SwarmPlanGoal {
  title?: string;
  line?: string;
}

export interface SwarmPlanThread {
  id?: string;
  title?: string;
  goal?: string;
  tasks?: string[];
  /** Tolerant alias if a future plan schema names worker refs `workers`. */
  workers?: string[];
}

export interface SwarmPlan {
  goal?: SwarmPlanGoal;
  tasks?: Record<string, string>;
  threads?: SwarmPlanThread[];
}

export interface SwarmMember {
  name: string;
  role?: string;
  state: SwarmMemberState | (string & {});
  phase?: string;
  wake_mode?: string;
  desired_state?: string;
  workspace_mode?: string;
  killed?: boolean;
  model?: string;
  applied_model?: string;
  desired_model?: string;
  conversation_id?: string;
  session_id?: string;
  machine_id?: string;
  wait_since?: number;
  last_read_seq?: number;
  last_post_seq?: number;
}

export interface SwarmMessage {
  seq: number;
  agent: string;
  text: string;
  time?: string;
  kind?: string;
  request_id?: string;
}

export interface SwarmBoardResponse {
  present: boolean;
  active: boolean;
  machine_id?: string;
  session_id?: string;
  latest_seq: number;
  has_more: boolean;
  truncated: boolean;
  swarm?: SwarmMeta;
  plan?: SwarmPlan;
  members: SwarmMember[];
  messages: SwarmMessage[];
}

export interface SwarmBoardTarget {
  mid: string;
  sid: string;
  assistant?: boolean;
  manager?: string;
}

export interface FetchSwarmBoardOptions {
  sinceSeq?: number;
  limit?: number;
  summary?: boolean;
  signal?: AbortSignal;
  lane?: "background";
}

export interface SwarmBoardCounts {
  workerCount: number;
  workingCount: number;
  waitingCount: number;
  stoppedCount: number;
  memberCount: number;
  active: boolean;
}

/** Normalizes any member state wire string to the four known buckets. */
export function normalizeSwarmState(state: string | undefined): SwarmMemberState {
  if (state === "working" || state === "waiting" || state === "stopped") return state;
  return "unknown";
}

/** Whether a session may host an Antigravity Swarm (covers multi-account runtimes such as `agy2` and assistant chats). */
export function isSwarmCandidateSession(session: Pick<Session, "agent" | "agent_label" | "launcher" | "source_kind" | "assistant"> | undefined): boolean {
  if (!session) return false;
  if (session.assistant || session.source_kind === "runtime") return true;
  return /(?:agy|antigravity)/i.test(session.agent ?? "")
    || /(?:agy|antigravity)/i.test(session.launcher ?? "")
    || /(?:agy|antigravity)/i.test(session.agent_label ?? "");
}

/** Builds the read-only Swarm Board API path for either Coding Agent sessions or Persona Assistant conversations. */
export function swarmBoardPath(target: SwarmBoardTarget, opts: Pick<FetchSwarmBoardOptions, "sinceSeq" | "limit" | "summary"> = {}): string {
  const base = target.assistant
    ? `/assistant/conversations/${enc(target.sid)}/swarm`
    : `${sessionPath(target.mid, target.sid)}/swarm`;
  const params = new URLSearchParams();
  if (opts.summary) params.set("summary", "1");
  if (opts.sinceSeq !== undefined && opts.sinceSeq > 0) params.set("since_seq", String(Math.floor(opts.sinceSeq)));
  if (opts.limit !== undefined && opts.limit >= 0) params.set("limit", String(Math.floor(opts.limit)));
  if (target.assistant && target.mid) params.set("machine_id", target.mid);
  const query = params.toString();
  return query ? `${base}?${query}` : base;
}

/** Fetches the read-only Swarm Board (full, incremental, or lightweight summary). */
export async function fetchSwarmBoard(target: SwarmBoardTarget, opts: FetchSwarmBoardOptions = {}): Promise<SwarmBoardResponse> {
  const path = swarmBoardPath(target, opts);
  const headers = target.assistant && target.manager ? ownerHeaders(target.manager) : undefined;
  const raw = await api<Partial<SwarmBoardResponse>>(path, {
    headers,
    signal: opts.signal,
    lane: opts.lane,
    dedupe: false,
  });
  return {
    present: Boolean(raw?.present),
    active: Boolean(raw?.active),
    machine_id: raw?.machine_id,
    session_id: raw?.session_id,
    latest_seq: typeof raw?.latest_seq === "number" && Number.isFinite(raw.latest_seq) ? raw.latest_seq : 0,
    has_more: Boolean(raw?.has_more),
    truncated: Boolean(raw?.truncated),
    swarm: raw?.swarm,
    plan: raw?.plan,
    members: Array.isArray(raw?.members) ? raw.members : [],
    messages: Array.isArray(raw?.messages) ? raw.messages : [],
  };
}

/** HTTP status codes that indicate Swarm Board is unsupported, hidden, or gone and should silently degrade. */
export function isSwarmUnavailableError(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.status === 405 || error.status === 410 || error.status === 501);
}

/** Merges incremental board messages by `seq` (newer copy wins on collision), returned strictly ascending. */
export function mergeSwarmMessages(existing: readonly SwarmMessage[], incoming: readonly SwarmMessage[]): SwarmMessage[] {
  if (!incoming.length) return existing.length ? [...existing] : [];
  if (!existing.length) return [...incoming].sort((a, b) => a.seq - b.seq);
  const bySeq = new Map<number, SwarmMessage>();
  for (const msg of existing) bySeq.set(msg.seq, msg);
  for (const msg of incoming) bySeq.set(msg.seq, msg);
  return [...bySeq.values()].sort((a, b) => a.seq - b.seq);
}

/** Extracts worker list referenced by a plan thread (`tasks` with fallback to `workers`). */
export function threadMemberNames(thread: SwarmPlanThread | undefined): string[] {
  if (!thread) return [];
  const raw = Array.isArray(thread.tasks) && thread.tasks.length ? thread.tasks : (Array.isArray(thread.workers) ? thread.workers : []);
  return [...new Set(raw.filter((name): name is string => typeof name === "string" && name.trim().length > 0))];
}

/** Computes consistent worker and activity counts from a SwarmBoardResponse (only `role !== "coordinator"` count as workers). */
export function summarizeSwarmBoard(board: Pick<SwarmBoardResponse, "active" | "members">): SwarmBoardCounts {
  let workerCount = 0;
  let workingCount = 0;
  let waitingCount = 0;
  let stoppedCount = 0;
  for (const member of board.members) {
    if (member.role === "coordinator") continue;
    workerCount++;
    const st = normalizeSwarmState(member.state);
    if (st === "working") workingCount++;
    else if (st === "waiting") waitingCount++;
    else if (st === "stopped") stoppedCount++;
  }
  return {
    workerCount,
    workingCount,
    waitingCount,
    stoppedCount,
    memberCount: board.members.length,
    active: board.active || (workingCount + waitingCount > 0),
  };
}

/** Resolves the openable sub-session `(mid, sid)` for a member when provided by the backend. */
export function resolveMemberSessionTarget(
  member: Pick<SwarmMember, "session_id" | "machine_id">,
  board: Pick<SwarmBoardResponse, "machine_id"> | null | undefined,
  fallbackMid: string,
): { mid: string; sid: string } | null {
  const sid = member.session_id?.trim();
  if (!sid) return null;
  const mid = member.machine_id?.trim() || board?.machine_id?.trim() || fallbackMid.trim();
  if (!mid) return null;
  return { mid, sid };
}

export interface SwarmMessageFilter {
  member?: string | null;
  thread?: SwarmPlanThread | null;
  newOnly?: boolean;
  baselineSeq?: number;
}

/** Filters shared board messages by selected member, selected thread's members, and/or "new since opened" threshold. */
export function filterSwarmMessages(messages: readonly SwarmMessage[], filter: SwarmMessageFilter): SwarmMessage[] {
  const threadAgents = filter.thread ? new Set(threadMemberNames(filter.thread)) : null;
  return messages.filter((msg) => {
    if (filter.newOnly && msg.seq <= (filter.baselineSeq ?? 0)) return false;
    if (filter.member && msg.agent !== filter.member) return false;
    if (threadAgents && threadAgents.size > 0 && !threadAgents.has(msg.agent)) return false;
    return true;
  });
}

const LONG_MESSAGE_CHARS = 560;
const LONG_MESSAGE_LINES = 12;
const LONG_GOAL_CHARS = 140;

/** Whether a board message is long enough to start collapsed so verbose briefs/reports do not drown the feed. */
export function isLongSwarmMessage(text: string): boolean {
  if (!text) return false;
  if (text.length > LONG_MESSAGE_CHARS) return true;
  let lines = 1;
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) === 10 && ++lines > LONG_MESSAGE_LINES) return true;
  }
  return false;
}

/** Whether a plan goal summary line should default to a 2-line clamp with an expand toggle. */
export function isLongSwarmGoal(text: string | undefined): boolean {
  if (!text) return false;
  return text.length > LONG_GOAL_CHARS || text.includes("\n");
}

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

/** Formats a board timestamp concisely: `HH:MM:SS` for today, `MM-DD HH:MM` for other days; falls back to raw text. */
export function formatSwarmMessageTime(raw: string | undefined, now: Date = new Date()): string {
  const value = raw?.trim();
  if (!value) return "";

  const sameDay = (y: number, m: number, d: number) =>
    y === now.getFullYear() && m === now.getMonth() + 1 && d === now.getDate();

  // Plain local/board format: "YYYY-MM-DD HH:MM:SS" (without explicit TZ offset)
  const plain = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2}))?$/.exec(value);
  if (plain) {
    const [, y, m, d, hh, mm, ss] = plain;
    if (sameDay(Number(y), Number(m), Number(d))) {
      return ss ? `${hh}:${mm}:${ss}` : `${hh}:${mm}`;
    }
    return `${m}-${d} ${hh}:${mm}`;
  }

  // ISO-8601 with timezone (e.g. "2026-12-17T06:52:08Z")
  const parsed = new Date(value);
  if (!Number.isNaN(parsed.getTime())) {
    const y = parsed.getFullYear();
    const m = parsed.getMonth() + 1;
    const d = parsed.getDate();
    const hh = pad2(parsed.getHours());
    const mm = pad2(parsed.getMinutes());
    const ss = pad2(parsed.getSeconds());
    if (sameDay(y, m, d)) return `${hh}:${mm}:${ss}`;
    return `${pad2(m)}-${pad2(d)} ${hh}:${mm}`;
  }

  return value;
}
