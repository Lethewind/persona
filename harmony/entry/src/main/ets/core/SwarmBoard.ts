/**
 * Pure TypeScript domain contract and helpers for the read-only Live Swarm Board
 * (`#34448`, `#34453`, matching `server/internal/proto/swarm.go` & `web/src/lib/swarm-board.ts`).
 * Zero ArkUI / `@kit.*` imports and ArkTS-strict compliant.
 */

export const SWARM_MAX_LIMIT: number = 500;
export const SWARM_MAX_RETAINED_MESSAGES: number = 500;

export type SwarmMemberStateValue = 'working' | 'waiting' | 'stopped' | 'unknown';

export interface SwarmWorkerView {
  readonly name: string;
  readonly state: SwarmMemberStateValue;
}

export interface SwarmInfoSummaryView {
  readonly present: boolean;
  readonly swarmId: string;
  readonly title: string;
  readonly active: boolean;
  readonly workerCount: number;
  readonly workingCount: number;
  readonly waitingCount: number;
  readonly stoppedCount: number;
  readonly memberCount: number;
}

export interface SwarmPlanThreadView {
  readonly id: string;
  readonly title: string;
  readonly goal: string;
  readonly workerNames: readonly string[];
}

export interface SwarmMemberView {
  readonly name: string;
  readonly role: string;
  readonly state: SwarmMemberStateValue;
  readonly phase: string;
  readonly wakeMode: string;
  readonly desiredState: string;
  readonly workspaceMode: string;
  readonly killed: boolean;
  readonly model: string;
  readonly appliedModel: string;
  readonly desiredModel: string;
  readonly conversationId: string;
  readonly sessionId: string;
  readonly machineId: string;
}

export interface SwarmMessageView {
  readonly seq: number;
  readonly agent: string;
  readonly text: string;
  readonly time: string;
  readonly kind: string;
  readonly requestId: string;
}

export interface SwarmBoardView {
  readonly present: boolean;
  readonly active: boolean;
  readonly machineId: string;
  readonly sessionId: string;
  readonly swarmId: string;
  readonly title: string;
  readonly backend: string;
  readonly goalTitle: string;
  readonly goalLine: string;
  readonly latestSeq: number;
  readonly hasMore: boolean;
  readonly truncated: boolean;
  readonly threads: readonly SwarmPlanThreadView[];
  readonly members: readonly SwarmMemberView[];
  readonly messages: readonly SwarmMessageView[];
  readonly hasMembersField?: boolean;
  readonly hasThreadsField?: boolean;
  readonly hasTitleField?: boolean;
  readonly hasGoalField?: boolean;
  readonly hasLatestSeqField?: boolean;
  readonly hasInvalidSequence?: boolean;
  readonly rawMessageCount?: number;
  readonly rawMinMessageSeq?: number;
  readonly rawMaxMessageSeq?: number;
}

export interface SwarmBoardTarget {
  readonly mid: string;
  readonly sid: string;
  readonly assistant?: boolean;
}

export interface SwarmBoardCounts {
  readonly workerCount: number;
  readonly workingCount: number;
  readonly waitingCount: number;
  readonly stoppedCount: number;
  readonly memberCount: number;
  readonly active: boolean;
}

function asRecord(raw: Object | undefined | null): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function readText(rec: Record<string, Object> | null, key: string): string {
  if (!rec) return '';
  const value = rec[key];
  return typeof value === 'string' ? value.trim() : '';
}

function readRawString(rec: Record<string, Object> | null, key: string): string {
  if (!rec) return '';
  const value = rec[key];
  return typeof value === 'string' ? value : '';
}

function readBool(rec: Record<string, Object> | null, key: string): boolean {
  if (!rec) return false;
  return rec[key] === true;
}

function readInt(rec: Record<string, Object> | null, key: string): number {
  if (!rec) return 0;
  const val = rec[key];
  return typeof val === 'number' && Number.isFinite(val) ? Math.floor(val) : 0;
}

function readSafeNonNegativeInt(rec: Record<string, Object> | null, key: string): number | null {
  if (!rec) return null;
  const val = rec[key];
  if (typeof val !== 'number' || !Number.isSafeInteger(val) || val < 0) {
    return null;
  }
  return val;
}

function readStringArray(rec: Record<string, Object> | null, key: string): string[] {
  if (!rec || !Array.isArray(rec[key])) return [];
  const rawList = rec[key] as Object[];
  const out: string[] = [];
  for (let i = 0; i < rawList.length; i += 1) {
    if (typeof rawList[i] === 'string') {
      const clean = (rawList[i] as string).trim();
      if (clean) out.push(clean);
    }
  }
  return out;
}

/** Normalizes any member state wire string to `working | waiting | stopped | unknown`. */
export function normalizeSwarmState(state: string | undefined | null): SwarmMemberStateValue {
  if (state === 'working' || state === 'waiting' || state === 'stopped') return state;
  return 'unknown';
}

/** True when a session or assistant conversation may expose Swarm Board state. */
export function isSwarmCandidateSession(
  agent: string,
  agentLabel: string,
  launcher: string,
  sourceKind: string,
  assistant: boolean
): boolean {
  if (assistant || sourceKind === 'runtime') return true;
  return /(?:agy|antigravity)/i.test(agent) ||
    /(?:agy|antigravity)/i.test(launcher) ||
    /(?:agy|antigravity)/i.test(agentLabel);
}

/** Builds session or assistant Swarm Board endpoint URL with optional `summary`, `since_seq`, `limit`, and `machine_id`. */
export function swarmBoardPath(
  target: SwarmBoardTarget,
  sinceSeq: number = 0,
  limit?: number,
  summary: boolean = false
): string {
  const sid = (target.sid || '').trim();
  const mid = (target.mid || '').trim();
  if (!sid) return '';
  if (!target.assistant && !mid) return '';

  const base = target.assistant
    ? '/api/v1/assistant/conversations/' + encodeURIComponent(sid) + '/swarm'
    : '/api/v1/sessions/' + encodeURIComponent(mid) + '/' + encodeURIComponent(sid) + '/swarm';

  const params: string[] = [];
  if (summary) params.push('summary=1');
  const safeSince = Number.isSafeInteger(sinceSeq) && sinceSeq > 0 ? sinceSeq : 0;
  if (safeSince > 0) params.push('since_seq=' + String(safeSince));
  if (limit !== undefined && Number.isFinite(limit) && limit >= 0) {
    const capped = Math.min(SWARM_MAX_LIMIT, Math.floor(limit));
    params.push('limit=' + String(capped));
  }
  if (target.assistant && mid) {
    params.push('machine_id=' + encodeURIComponent(mid));
  }
  return params.length > 0 ? base + '?' + params.join('&') : base;
}

/** Parses optional `SessionInfo.swarm` summary payload. */
export function parseSwarmInfoSummary(raw: Object | undefined | null): SwarmInfoSummaryView | null {
  const rec = asRecord(raw);
  if (!rec) return null;
  return {
    present: readBool(rec, 'present'),
    swarmId: readText(rec, 'swarm_id'),
    title: readText(rec, 'title'),
    active: readBool(rec, 'active'),
    workerCount: Math.max(0, readInt(rec, 'worker_count')),
    workingCount: Math.max(0, readInt(rec, 'working_count')),
    waitingCount: Math.max(0, readInt(rec, 'waiting_count')),
    stoppedCount: Math.max(0, readInt(rec, 'stopped_count')),
    memberCount: Math.max(0, readInt(rec, 'member_count'))
  };
}

/** Extracts deduplicated member names from a thread (`tasks` with fallback to `workers`). */
export function threadMemberNames(rawThread: Object | undefined | null): string[] {
  const rec = asRecord(rawThread);
  if (!rec) return [];
  const tasks = readStringArray(rec, 'tasks');
  const workers = tasks.length > 0 ? tasks : readStringArray(rec, 'workers');
  const seen: Set<string> = new Set<string>();
  const out: string[] = [];
  for (let i = 0; i < workers.length; i += 1) {
    const clean = workers[i].trim();
    if (clean && !seen.has(clean)) {
      seen.add(clean);
      out.push(clean);
    }
  }
  return out;
}

/** Parses `SwarmBoard` HTTP response. */
export function parseSwarmBoard(raw: Object | undefined | null): SwarmBoardView {
  const rec = asRecord(raw);
  const swarmRec = asRecord(rec ? rec['swarm'] as Object : null);
  const planRec = asRecord(rec ? rec['plan'] as Object : null);
  const goalRec = asRecord(planRec ? planRec['goal'] as Object : null);

  const threads: SwarmPlanThreadView[] = [];
  if (planRec && Array.isArray(planRec['threads'])) {
    const rawThreads = planRec['threads'] as Object[];
    for (let i = 0; i < rawThreads.length; i += 1) {
      const t = asRecord(rawThreads[i]);
      if (!t) continue;
      threads.push({
        id: readText(t, 'id'),
        title: readText(t, 'title'),
        goal: readText(t, 'goal'),
        workerNames: threadMemberNames(t)
      });
    }
  }

  const members: SwarmMemberView[] = [];
  if (rec && Array.isArray(rec['members'])) {
    const rawMembers = rec['members'] as Object[];
    // Shallow record check only; individual member fields are normalized leniently by parseSwarmBoard().
    for (let i = 0; i < rawMembers.length; i += 1) {
      const m = asRecord(rawMembers[i]);
      if (!m) continue;
      const name = readText(m, 'name');
      if (!name) continue;
      members.push({
        name: name,
        role: readText(m, 'role'),
        state: normalizeSwarmState(readText(m, 'state')),
        phase: readText(m, 'phase'),
        wakeMode: readText(m, 'wake_mode'),
        desiredState: readText(m, 'desired_state'),
        workspaceMode: readText(m, 'workspace_mode'),
        killed: readBool(m, 'killed'),
        model: readText(m, 'model'),
        appliedModel: readText(m, 'applied_model'),
        desiredModel: readText(m, 'desired_model'),
        conversationId: readText(m, 'conversation_id'),
        sessionId: readText(m, 'session_id'),
        machineId: readText(m, 'machine_id')
      });
    }
  }

  let hasInvalidSequence = false;
  let latestSeq = 0;
  let hasLatestSeqField = false;
  if (rec !== null && Object.keys(rec).includes('latest_seq') && rec['latest_seq'] !== undefined && rec['latest_seq'] !== null) {
    const parsedLatest = readSafeNonNegativeInt(rec, 'latest_seq');
    if (parsedLatest === null) {
      hasInvalidSequence = true;
    } else {
      latestSeq = parsedLatest;
      hasLatestSeqField = true;
    }
  }

  const messages: SwarmMessageView[] = [];
  if (rec && Array.isArray(rec['messages'])) {
    const rawMsgs = rec['messages'] as Object[];
    for (let i = 0; i < rawMsgs.length; i += 1) {
      const msg = asRecord(rawMsgs[i]);
      if (!msg) continue;
      const parsedSeq = readSafeNonNegativeInt(msg, 'seq');
      if (parsedSeq === null) {
        hasInvalidSequence = true;
        continue;
      }
      if (parsedSeq <= 0) continue;
      messages.push({
        seq: parsedSeq,
        agent: readText(msg, 'agent'),
        text: readRawString(msg, 'text'),
        time: readText(msg, 'time'),
        kind: readText(msg, 'kind'),
        requestId: readText(msg, 'request_id')
      });
    }
  }

  const merged = mergeSwarmMessagesWithStats([], messages);

  return {
    present: readBool(rec, 'present'),
    active: readBool(rec, 'active'),
    machineId: readText(rec, 'machine_id'),
    sessionId: readText(rec, 'session_id'),
    swarmId: readText(swarmRec, 'swarm_id'),
    title: readText(swarmRec, 'title'),
    backend: readText(swarmRec, 'backend'),
    goalTitle: readText(goalRec, 'title'),
    goalLine: readText(goalRec, 'line'),
    latestSeq: latestSeq,
    hasMore: readBool(rec, 'has_more'),
    truncated: readBool(rec, 'truncated') || merged.evicted,
    threads: threads,
    members: members,
    messages: merged.messages,
    hasMembersField: rec !== null && Object.keys(rec).includes('members'),
    hasThreadsField: planRec !== null && Object.keys(planRec).includes('threads'),
    hasTitleField: swarmRec !== null && Object.keys(swarmRec).includes('title'),
    hasGoalField: goalRec !== null,
    hasLatestSeqField: hasLatestSeqField,
    hasInvalidSequence: hasInvalidSequence
  };
}

/**
 * Parses an authoritative `SwarmBoard` HTTP response (always a JSON object per `proto.SwarmBoard` at
 * `server/internal/proto/swarm.go:169-181` and `server/internal/hub/swarmhttp/swarmhttp.go:61-90`),
 * returning `null` if non-record, missing non-`omitempty` fields when `present === true`, malformed
 * control booleans, non-array non-null `members`/`messages`, or invalid/inconsistent sequence fields.
 */
export function parseAuthoritativeSwarmBoard(raw: Object | undefined | null): SwarmBoardView | null {
  const rec = asRecord(raw);
  if (rec === null) return null;
  const keys = Object.keys(rec);
  if (!keys.includes('present') || typeof rec['present'] !== 'boolean') {
    return null;
  }
  const isPresent = rec['present'] === true;
  if (isPresent) {
    if (!keys.includes('active') || !keys.includes('latest_seq') ||
      !keys.includes('has_more') || !keys.includes('truncated') ||
      !keys.includes('members') || !keys.includes('messages')) {
      return null;
    }
  }
  if (keys.includes('active') && typeof rec['active'] !== 'boolean') {
    return null;
  }
  if (keys.includes('has_more') && typeof rec['has_more'] !== 'boolean') {
    return null;
  }
  if (keys.includes('truncated') && typeof rec['truncated'] !== 'boolean') {
    return null;
  }
  let explicitLatestSeq: number | null = null;
  if (keys.includes('latest_seq')) {
    const parsedLatest = readSafeNonNegativeInt(rec, 'latest_seq');
    if (parsedLatest === null) {
      return null;
    }
    explicitLatestSeq = parsedLatest;
  }
  // Go `SwarmBoard.Members` has no `omitempty`, so a nil slice serializes as explicit `null` -> `[]`.
  if (keys.includes('members') && rec['members'] !== null) {
    if (!Array.isArray(rec['members'])) {
      return null;
    }
    const rawMembers = rec['members'] as Object[];
    // Shallow record check only; individual member fields are normalized leniently by parseSwarmBoard().
    for (let i = 0; i < rawMembers.length; i += 1) {
      if (asRecord(rawMembers[i]) === null) return null;
    }
  }
  let rawMessageCount = 0;
  let rawMinMessageSeq = 0;
  let rawMaxMessageSeq = 0;
  // Go `SwarmBoard.Messages` has no `omitempty`, so a nil slice serializes as explicit `null` -> `[]`.
  if (keys.includes('messages') && rec['messages'] !== null) {
    if (!Array.isArray(rec['messages'])) {
      return null;
    }
    const rawMsgs = rec['messages'] as Object[];
    rawMessageCount = rawMsgs.length;
    for (let i = 0; i < rawMsgs.length; i += 1) {
      const msg = asRecord(rawMsgs[i]);
      if (msg === null) return null;
      const seq = readSafeNonNegativeInt(msg, 'seq');
      if (seq === null || seq <= 0) return null;
      if (rawMinMessageSeq === 0 || seq < rawMinMessageSeq) rawMinMessageSeq = seq;
      if (seq > rawMaxMessageSeq) rawMaxMessageSeq = seq;
    }
  }
  // Go computes `latestSeq` over all parsed messages before slicing (`agyswarm/swarm.go:596-641`), so maxMsgSeq > latest_seq is corrupt.
  if (explicitLatestSeq !== null && rawMaxMessageSeq > explicitLatestSeq) {
    return null;
  }
  const parsed = parseSwarmBoard(raw);
  if (parsed.hasInvalidSequence) return null;
  // Explicit field copy is required because ArkTS forbids object spread (`{ ...parsed }`).
  return {
    present: parsed.present,
    active: parsed.active,
    machineId: parsed.machineId,
    sessionId: parsed.sessionId,
    swarmId: parsed.swarmId,
    title: parsed.title,
    backend: parsed.backend,
    goalTitle: parsed.goalTitle,
    goalLine: parsed.goalLine,
    latestSeq: parsed.latestSeq,
    hasMore: parsed.hasMore,
    truncated: parsed.truncated,
    threads: parsed.threads,
    members: parsed.members,
    messages: parsed.messages,
    hasMembersField: parsed.hasMembersField,
    hasThreadsField: parsed.hasThreadsField,
    hasTitleField: parsed.hasTitleField,
    hasGoalField: parsed.hasGoalField,
    hasLatestSeqField: parsed.hasLatestSeqField,
    hasInvalidSequence: parsed.hasInvalidSequence,
    rawMessageCount: rawMessageCount,
    rawMinMessageSeq: rawMinMessageSeq,
    rawMaxMessageSeq: rawMaxMessageSeq
  };
}

export interface SwarmMessagesMergeResult {
  readonly messages: SwarmMessageView[];
  readonly evicted: boolean;
}

/** Merges board messages by `seq` (newer copy overwrites), sorted ascending and tracking unique-seq eviction. */
export function mergeSwarmMessagesWithStats(
  existing: readonly SwarmMessageView[],
  incoming: readonly SwarmMessageView[],
  maxRetained: number = SWARM_MAX_RETAINED_MESSAGES
): SwarmMessagesMergeResult {
  const bySeq: Map<number, SwarmMessageView> = new Map<number, SwarmMessageView>();
  for (let i = 0; i < existing.length; i += 1) {
    if (!Number.isSafeInteger(existing[i].seq) || existing[i].seq <= 0) continue;
    bySeq.set(existing[i].seq, existing[i]);
  }
  for (let i = 0; i < incoming.length; i += 1) {
    if (!Number.isSafeInteger(incoming[i].seq) || incoming[i].seq <= 0) continue;
    bySeq.set(incoming[i].seq, incoming[i]);
  }
  const merged = Array.from(bySeq.values());
  merged.sort((a: SwarmMessageView, b: SwarmMessageView) => a.seq - b.seq);
  const cap = maxRetained > 0 ? maxRetained : SWARM_MAX_RETAINED_MESSAGES;
  if (merged.length > cap) {
    return {
      messages: merged.slice(merged.length - cap),
      evicted: true
    };
  }
  return {
    messages: merged,
    evicted: false
  };
}

/** Merges board messages by `seq` (newer copy overwrites), sorted strictly ascending and bounded cleanly. */
export function mergeSwarmMessages(
  existing: readonly SwarmMessageView[],
  incoming: readonly SwarmMessageView[],
  maxRetained: number = SWARM_MAX_RETAINED_MESSAGES
): SwarmMessageView[] {
  return mergeSwarmMessagesWithStats(existing, incoming, maxRetained).messages;
}

/** Computes consistent worker & state counts (coordinator excluded from worker totals). */
export function summarizeSwarmBoard(board: Pick<SwarmBoardView, 'active' | 'members'>): SwarmBoardCounts {
  let workerCount = 0;
  let workingCount = 0;
  let waitingCount = 0;
  let stoppedCount = 0;
  for (let i = 0; i < board.members.length; i += 1) {
    const member = board.members[i];
    if (member.role === 'coordinator') continue;
    workerCount += 1;
    if (member.state === 'working') workingCount += 1;
    else if (member.state === 'waiting') waitingCount += 1;
    else if (member.state === 'stopped') stoppedCount += 1;
  }
  return {
    workerCount: workerCount,
    workingCount: workingCount,
    waitingCount: waitingCount,
    stoppedCount: stoppedCount,
    memberCount: board.members.length,
    active: board.active
  };
}

/** Silently degrade when hub lacks Swarm Board support or session has no Swarm. */
export function isSwarmUnavailableStatus(status: number): boolean {
  return status === 404 || status === 405 || status === 410 || status === 501;
}

/** Filters board messages by sender agent name (case-insensitive exact match). */
export function filterSwarmMessages(
  messages: readonly SwarmMessageView[],
  agentFilter: string
): SwarmMessageView[] {
  const clean = (agentFilter || '').trim().toLowerCase();
  if (!clean) return messages.slice();
  const out: SwarmMessageView[] = [];
  for (let i = 0; i < messages.length; i += 1) {
    if (messages[i].agent.toLowerCase() === clean) out.push(messages[i]);
  }
  return out;
}

function padTwo(n: number): string {
  return n < 10 ? '0' + String(n) : String(n);
}

/** Constant cap of visible non-whitespace messages rendered in the Swarm Board preview. */
export const SWARM_VISIBLE_MESSAGE_LIMIT: number = 8;

/** Selects the last `limit` non-whitespace messages in chronological order without scanning past the visible tail. */
export function selectVisibleSwarmMessages(
  messages: readonly SwarmMessageView[],
  limit: number = SWARM_VISIBLE_MESSAGE_LIMIT
): SwarmMessageView[] {
  const safeLimit = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : SWARM_VISIBLE_MESSAGE_LIMIT;
  const tail: SwarmMessageView[] = [];
  for (let i = messages.length - 1; i >= 0 && tail.length < safeLimit; i -= 1) {
    if (messages[i].text.trim() !== '') {
      tail.push(messages[i]);
    }
  }
  tail.reverse();
  return tail;
}

// Projects only effective fields rendered by SwarmBoardPanel (goalTitle || goalLine and t.title || t.goal || t.id; goal is never shown beside title).
/** Builds a presentation-only key over rendered Swarm Board fields and the visible message window. */
export function swarmBoardPresentationKey(board: SwarmBoardView | null): string {
  if (!board) return '';
  const tally = summarizeSwarmBoard(board);
  const threadsOut = board.threads.map((t: SwarmPlanThreadView): Object => [t.id, t.title || t.goal || t.id, t.workerNames]);
  const membersOut = board.members.map((m: SwarmMemberView): Object => [
    m.sessionId || m.conversationId || m.name,
    m.name,
    m.role,
    m.state,
    m.appliedModel || m.model
  ]);
  const visibleOut = selectVisibleSwarmMessages(board.messages).map((m: SwarmMessageView): Object => [
    m.seq,
    m.agent,
    m.time,
    m.text
  ]);
  return JSON.stringify([
    board.present,
    board.active,
    board.title,
    board.goalTitle || board.goalLine,
    [tally.workingCount, tally.workerCount],
    threadsOut,
    membersOut,
    visibleOut
  ]);
}

/** Formats a board timestamp concisely (`HH:MM:SS` today, `MM-DD HH:MM` other days); falls back to raw text. */
export function formatSwarmMessageTime(raw: string, nowMs: number = Date.now()): string {
  const clean = (raw || '').trim();
  if (!clean) return '';
  const ms = Date.parse(clean);
  if (!Number.isFinite(ms)) return clean;
  const d = new Date(ms);
  const now = new Date(nowMs);
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  if (sameDay) {
    return padTwo(d.getHours()) + ':' + padTwo(d.getMinutes()) + ':' + padTwo(d.getSeconds());
  }
  return padTwo(d.getMonth() + 1) + '-' + padTwo(d.getDate()) + ' ' + padTwo(d.getHours()) + ':' + padTwo(d.getMinutes());
}

export interface SwarmMemberSessionRef {
  readonly mid: string;
  readonly sid: string;
}

export interface SwarmFleetEntry {
  readonly key: string;
  readonly mid: string;
  readonly sid: string;
  readonly title: string;
  readonly swarmTitle: string;
  readonly active: boolean;
  readonly workingCount: number;
  readonly waitingCount: number;
  readonly workerCount: number;
}

/** Resolves the navigable child session reference for a Swarm member, or null when incomplete. */
export function resolveSwarmMemberTarget(
  member: SwarmMemberView,
  fallbackMachineId: string = ''
): SwarmMemberSessionRef | null {
  const sid = (member.sessionId || '').trim() || (member.conversationId || '').trim();
  const mid = (member.machineId || '').trim() || (fallbackMachineId || '').trim();
  if (!sid || !mid) return null;
  return { mid, sid };
}

/**
 * Extracts a lightweight Swarm summary from a session/conversation record, preferring the typed
 * `swarm` object (explicit `present: false` suppresses legacy fallback) and falling back to
 * legacy `swarm_workers` arrays for N-1 Hubs without a typed summary.
 */
export function extractSwarmFleetSummary(
  rowData: Record<string, Object> | undefined | null
): SwarmInfoSummaryView | null {
  if (!rowData) return null;
  const typed = parseSwarmInfoSummary(rowData['swarm']);
  if (typed !== null) {
    return typed.present ? typed : null;
  }
  const workersRaw = rowData['swarm_workers'];
  if (!Array.isArray(workersRaw) || workersRaw.length === 0) return null;
  let workerCount = 0;
  let workingCount = 0;
  let waitingCount = 0;
  let stoppedCount = 0;
  for (let i = 0; i < workersRaw.length; i += 1) {
    const entry = asRecord(workersRaw[i]);
    if (!entry) continue;
    const name = readText(entry, 'name');
    if (!name) continue;
    workerCount += 1;
    const state = normalizeSwarmState(readText(entry, 'state'));
    if (state === 'working') workingCount += 1;
    else if (state === 'waiting') waitingCount += 1;
    else if (state === 'stopped') stoppedCount += 1;
  }
  if (workerCount === 0) return null;
  return {
    present: true,
    swarmId: '',
    title: '',
    active: (workingCount + waitingCount) > 0,
    workerCount,
    workingCount,
    waitingCount,
    stoppedCount,
    memberCount: workerCount
  };
}
