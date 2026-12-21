export interface MentionToken {
  readonly start: number;
  readonly end: number;
  readonly query: string;
}

export interface MentionReplacement {
  readonly text: string;
  readonly caret: number;
}

export interface MentionBrowseTarget {
  readonly dir: string;
  readonly typed: string;
  readonly filter: string;
}

export interface MentionFsEntry {
  readonly name: string;
  readonly dir: boolean;
}

export interface MentionWorkspaceItem {
  readonly id: string;
  readonly title: string;
  readonly machineId: string;
  readonly cwd: string;
  readonly branch: string;
  readonly available: boolean;
}

export interface MentionSessionItem {
  readonly machineId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly cwd: string;
  readonly agent: string;
  readonly agentLabel: string;
  readonly sourceKind: string;
  readonly lastText: string;
  readonly updatedAt: string;
  readonly assistant: boolean;
}

export interface MentionDirectionItem {
  readonly id: string;
  readonly name: string;
  readonly title: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly manager: string;
  readonly external: boolean;
  readonly lastText: string;
}

export type MentionGroupKind = 'roles' | 'files' | 'directions' | 'workspaces' | 'sessions';
export type MentionEmptyState = 'reading' | 'reading_roles' | 'no_match_in_folder' | 'no_match' | '';

export interface MentionRoleItem {
  readonly handle: string;
  readonly displayName: string;
  readonly description: string;
  readonly modelSummary: string;
}

export interface MentionRowItem {
  readonly kind: 'role' | 'file' | 'workspace' | 'session' | 'direction';
  readonly group: MentionGroupKind;
  readonly id: string;
  readonly title: string;
  readonly detail: string;
  readonly badge?: string;
  readonly insert?: string;
  readonly dir?: boolean;
  readonly direction?: MentionDirectionItem;
  readonly workspace?: MentionWorkspaceItem;
  readonly session?: MentionSessionItem;
}

export interface MentionContextPayload {
  readonly kind: 'workspace' | 'context';
  readonly title: string;
  readonly url: string;
  readonly text: string;
  readonly direction_id?: string;
  readonly conversation_id?: string;
  readonly session_id?: string;
  readonly machine_id?: string;
  readonly manager?: string;
  readonly machine?: string;
  readonly cwd?: string;
  readonly branch?: string;
}

export interface MentionBuildLabels {
  readonly usedInSession: string;
  readonly sessionFolder: string;
  readonly folder: string;
  readonly asContextPill: string;
  readonly untitled: string;
}

export interface MentionContextLabels {
  readonly workspaceTitle: string;
  readonly workspaceMachine: string;
  readonly quoteCwd: string;
  readonly workspaceBranch: string;
  readonly quoteSession: string;
  readonly quoteDirection?: string;
  readonly quoteLast: string;
  readonly untitled: string;
}

export interface MentionBuildInput {
  readonly query: string;
  readonly cwd?: string;
  readonly isAssistant: boolean;
  readonly roles?: readonly MentionRoleItem[];
  readonly directions?: readonly MentionDirectionItem[];
  readonly selfKey?: string;
  readonly usedPaths: readonly string[];
  readonly dirEntries: readonly MentionFsEntry[];
  readonly workspaces: readonly MentionWorkspaceItem[];
  readonly sessions: readonly MentionSessionItem[];
  readonly machineName: (machineId: string) => string;
  readonly labels: MentionBuildLabels;
}

const MAX_MENTION_ROWS: number = 40;
const EMPTY_PER_GROUP: number = 3;
const TOP_FILES_LIMIT: number = 12;
const GROUP_ITEMS_LIMIT: number = 8;

const MENTION_BEFORE_AT_RE =
  /(^|[\s\uFFFC\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}])@([^\s@\uFFFC]*)$/u;
const MENTION_BOUNDARY_CHAR_RE =
  /[\s\uFFFC\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]/u;

/** Clamps a UTF-16 offset cleanly without splitting a surrogate pair. */
export function clampMentionCaret(text: string, caret: number): number {
  let pos = Number.isFinite(caret) ? Math.trunc(caret) : text.length;
  if (pos < 0) pos = 0;
  if (pos > text.length) pos = text.length;
  if (pos > 0 && pos < text.length) {
    const cur = text.charCodeAt(pos);
    const prev = text.charCodeAt(pos - 1);
    if (cur >= 0xDC00 && cur <= 0xDFFF && prev >= 0xD800 && prev <= 0xDBFF) {
      pos--;
    }
  }
  return pos;
}

/** Detects an active `@query` token ending at `caret` on a whitespace/CJK/start boundary. */
export function detectMentionToken(text: string, caret: number = text.length): MentionToken | null {
  const safeCaret = clampMentionCaret(text, caret);
  const before = text.slice(0, safeCaret);
  const match = MENTION_BEFORE_AT_RE.exec(before);
  if (!match) return null;
  const query = match[2];
  const start = before.length - query.length - 1;
  return { start, end: safeCaret, query };
}

/** Replaces an active mention token with `insert` without doubling trailing spaces. */
export function replaceMentionToken(text: string, token: MentionToken, insert: string): MentionReplacement {
  const before = text.slice(0, token.start);
  let after = text.slice(token.end);
  if (insert.endsWith(' ') && after.startsWith(' ')) {
    after = after.slice(1);
  }
  return { text: before + insert + after, caret: before.length + insert.length };
}

/** Inserts an `@` trigger at `caret` (e.g. from the `+` chooser) respecting word boundaries. */
export function insertMentionTrigger(text: string, caret: number = text.length): MentionReplacement {
  const safeCaret = clampMentionCaret(text, caret);
  if (detectMentionToken(text, safeCaret) !== null) {
    return { text, caret: safeCaret };
  }
  const before = text.slice(0, safeCaret);
  const after = text.slice(safeCaret);
  let needsSpace = false;
  if (before.length > 0) {
    const tailCode = before.charCodeAt(before.length - 1);
    const tailChar =
      before.length >= 2 && tailCode >= 0xDC00 && tailCode <= 0xDFFF
        ? before.slice(before.length - 2)
        : before.slice(before.length - 1);
    needsSpace = !MENTION_BOUNDARY_CHAR_RE.test(tailChar);
  }
  const prefix = needsSpace ? ' @' : '@';
  return { text: before + prefix + after, caret: before.length + prefix.length };
}

function asRecord(value: Object | undefined | null): Record<string, Object> | null {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, Object>;
}

/** Extracts unique file paths touched by `tool_use` items, newest first, up to `limit`. */
export function extractUsedFilePaths(items: readonly Object[], limit: number = 12): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (let i = items.length - 1; i >= 0 && out.length < limit; i--) {
    const item = asRecord(items[i]);
    if (!item || item['kind'] !== 'tool_use') continue;
    const input = asRecord(item['tool_input'] ?? item['input']);
    if (!input) continue;
    const rawPath = input['file_path'] ?? input['notebook_path'];
    if (typeof rawPath !== 'string' || !rawPath || seen.has(rawPath)) continue;
    seen.add(rawPath);
    out.push(rawPath);
  }
  return out;
}

/** Resolves a slash-containing `@query` into a directory to list, typed prefix, and filter string. */
export function resolveMentionBrowseTarget(query: string, cwd?: string): MentionBrowseTarget | null {
  const slash = query.lastIndexOf('/');
  if (slash < 0) return null;
  const typed = query.slice(0, slash + 1);
  const filter = query.slice(slash + 1);
  const part = typed.replace(/\/+$/, '');
  let dir = '';
  if (typed.startsWith('/')) {
    dir = part || '/';
  } else if (typed.startsWith('~')) {
    dir = part || '~';
  } else if (cwd) {
    dir = cwd.replace(/\/+$/, '') + '/' + part;
  } else {
    return null;
  }
  return { dir, typed, filter };
}

/** Case-insensitive match hiding dotfiles unless `filter` itself starts with `.`. */
export function mentionNameMatches(name: string, filter: string): boolean {
  const f = filter.toLowerCase();
  if (name.startsWith('.') && !f.startsWith('.')) return false;
  return name.toLowerCase().includes(f);
}

/** Ranks matches with prefix hits first, preserving relative order inside each bucket. */
export function rankMentionByPrefix<T>(rows: readonly T[], nameOf: (row: T) => string, filter: string): T[] {
  const f = filter.toLowerCase();
  if (!f) return rows.slice();
  const head: T[] = [];
  const tail: T[] = [];
  for (const row of rows) {
    if (nameOf(row).toLowerCase().startsWith(f)) head.push(row);
    else tail.push(row);
  }
  return head.concat(tail);
}

export function mentionRelPath(path: string, cwd?: string): string {
  if (!cwd) return path;
  const base = cwd.replace(/\/+$/, '');
  return path.startsWith(base + '/') ? path.slice(base.length + 1) : path;
}

export function mentionBaseName(path?: string): string {
  if (!path) return '';
  const cleaned = path.replace(/[\\/]+$/, '');
  if (!cleaned) return '';
  const slash = Math.max(cleaned.lastIndexOf('/'), cleaned.lastIndexOf('\\'));
  return slash >= 0 ? cleaned.slice(slash + 1) : cleaned;
}

export function mentionShortPath(path: string): string {
  const parts = path.replace(/\\/g, '/').split('/').filter((part: string) => part.length > 0);
  return parts.slice(-2).join('/');
}

export function mentionFolderName(cwd?: string): string {
  return cwd && /[^\\/]/.test(cwd) ? mentionBaseName(cwd) : '';
}

export function mentionAgentLabel(s: Pick<MentionSessionItem, 'agent' | 'agentLabel' | 'sourceKind'>): string {
  if (s.agent === 'codex' || s.sourceKind === 'codex_app_server' || s.sourceKind === 'codex_history') return 'Codex';
  if (!s.agent || s.agent === 'claude') return 'Claude';
  return s.agentLabel || s.agent;
}

export function mentionSessionTitle(s: Pick<MentionSessionItem, 'title' | 'cwd'>, untitledLabel: string): string {
  const title = s.title.trim();
  return !title || title === 'Claude Code' ? mentionFolderName(s.cwd) || untitledLabel : title;
}

export function mentionSessionDetail(s: Pick<MentionSessionItem, 'agent' | 'agentLabel' | 'sourceKind' | 'cwd'>): string {
  return [mentionAgentLabel(s), mentionFolderName(s.cwd)].filter((part: string) => part.length > 0).join(' · ');
}

export function mentionWorkspaceTitle(w: Pick<MentionWorkspaceItem, 'title' | 'cwd'>): string {
  return w.title.trim() || mentionFolderName(w.cwd) || w.cwd;
}

export function mentionWorkspaceDetail(w: MentionWorkspaceItem, machineName: string): string {
  return [machineName, mentionShortPath(w.cwd), w.branch].filter((part: string) => part.length > 0).join(' · ');
}

function firstOfEachGroup(rows: readonly MentionRowItem[]): MentionRowItem[] {
  const seen = new Map<string, number>();
  return rows.filter((row: MentionRowItem) => {
    const colon = row.id.indexOf(':');
    const bucket = colon >= 0 ? row.id.slice(0, colon) : row.group;
    const count = seen.get(bucket) ?? 0;
    seen.set(bucket, count + 1);
    return count < EMPTY_PER_GROUP;
  });
}

function roleMentionRank(role: MentionRoleItem, query: string): number {
  const handle = role.handle.toLowerCase();
  if (!query || handle === query) return 0;
  if (handle.startsWith(query)) return 1;
  if (handle.includes(query) || role.displayName.toLowerCase().includes(query)) return 2;
  return role.description.toLowerCase().includes(query) ? 3 : -1;
}

/** Roles come first when supplied. Explicit file browsing continues to show only the current folder. */
export function buildMentionRows(input: MentionBuildInput): MentionRowItem[] {
  const target = resolveMentionBrowseTarget(input.query, input.cwd);
  if (target !== null) {
    const matching = input.dirEntries.filter((entry: MentionFsEntry) => mentionNameMatches(entry.name, target.filter));
    const dirs = rankMentionByPrefix(
      matching.filter((entry: MentionFsEntry) => entry.dir),
      (entry: MentionFsEntry) => entry.name,
      target.filter,
    );
    const files = rankMentionByPrefix(
      matching.filter((entry: MentionFsEntry) => !entry.dir),
      (entry: MentionFsEntry) => entry.name,
      target.filter,
    );
    return dirs
      .concat(files)
      .slice(0, MAX_MENTION_ROWS)
      .map((entry: MentionFsEntry): MentionRowItem => ({
        kind: 'file',
        group: 'files',
        id: 'fs:' + target.typed + entry.name,
        title: entry.dir ? entry.name + '/' : entry.name,
        detail: target.typed,
        insert: '@' + target.typed + entry.name + (entry.dir ? '/' : ' '),
        dir: entry.dir,
      }));
  }

  const q = input.query.toLowerCase();
  const roles = (input.roles ?? [])
    .filter((role: MentionRoleItem) => roleMentionRank(role, q) >= 0)
    .sort((a: MentionRoleItem, b: MentionRoleItem) => roleMentionRank(a, q) - roleMentionRank(b, q))
    .map((role: MentionRoleItem): MentionRowItem => ({
      kind: 'role',
      group: 'roles',
      id: 'role:' + role.handle,
      title: '@' + role.handle,
      detail: role.description.trim() || role.modelSummary,
      insert: '@' + role.handle + ' '
    }));
  const out: MentionRowItem[] = [];
  const used = new Set<string>();

  for (const path of input.usedPaths) {
    const rel = mentionRelPath(path, input.cwd);
    if (q && !rel.toLowerCase().includes(q)) continue;
    used.add(rel);
    const slash = rel.lastIndexOf('/');
    out.push({
      kind: 'file',
      group: 'files',
      id: 'used:' + path,
      title: slash >= 0 ? rel.slice(slash + 1) : rel,
      detail: slash > 0 ? rel.slice(0, slash) : input.labels.usedInSession,
      insert: '@' + rel + ' ',
      dir: false,
    });
  }

  const topEntries = input.dirEntries.filter(
    (entry: MentionFsEntry) => mentionNameMatches(entry.name, q) && !used.has(entry.name),
  );
  const topOrdered = rankMentionByPrefix(
    topEntries.filter((entry: MentionFsEntry) => entry.dir),
    (entry: MentionFsEntry) => entry.name,
    q,
  )
    .concat(
      rankMentionByPrefix(
        topEntries.filter((entry: MentionFsEntry) => !entry.dir),
        (entry: MentionFsEntry) => entry.name,
        q,
      ),
    )
    .slice(0, TOP_FILES_LIMIT);

  for (const entry of topOrdered) {
    out.push({
      kind: 'file',
      group: 'files',
      id: 'top:' + entry.name,
      title: entry.dir ? entry.name + '/' : entry.name,
      detail: entry.dir ? input.labels.folder : input.labels.sessionFolder,
      insert: '@' + entry.name + (entry.dir ? '/' : ' '),
      dir: entry.dir,
    });
  }

  if (input.isAssistant) {
    const directions = (input.directions ?? []).filter((d: MentionDirectionItem) =>
      d.machineId + '/' + d.sessionId !== input.selfKey && (!q || [d.name, d.title, d.id, d.sessionId]
        .some((value: string) => value.toLowerCase().includes(q))));
    for (const direction of rankMentionByPrefix(directions, (d: MentionDirectionItem) => d.name, q).slice(0, GROUP_ITEMS_LIMIT)) {
      out.push({
        kind: 'direction', group: 'directions', id: 'direction:' + direction.id,
        title: direction.name, detail: direction.title === direction.name ? '' : direction.title,
        badge: input.labels.asContextPill, direction
      });
    }

    const seenWorkspaces = new Set<string>();
    const matchedWorkspaces = input.workspaces.filter((w: MentionWorkspaceItem) => {
      if (!w.cwd) return false;
      const key = w.machineId + '\n' + w.cwd.replace(/\/+$/, '');
      if (seenWorkspaces.has(key)) return false;
      seenWorkspaces.add(key);
      if (!q) return true;
      const fields = [mentionWorkspaceTitle(w), w.cwd, input.machineName(w.machineId), w.branch];
      return fields.some((field: string) => field.toLowerCase().includes(q));
    });
    const rankedWorkspaces = rankMentionByPrefix(
      matchedWorkspaces,
      (w: MentionWorkspaceItem) => mentionWorkspaceTitle(w),
      q,
    );
    const orderedWorkspaces = rankedWorkspaces
      .filter((w: MentionWorkspaceItem) => w.available !== false)
      .concat(rankedWorkspaces.filter((w: MentionWorkspaceItem) => w.available === false))
      .slice(0, GROUP_ITEMS_LIMIT);

    for (const workspace of orderedWorkspaces) {
      out.push({
        kind: 'workspace',
        group: 'workspaces',
        id: 'workspace:' + (workspace.id || workspace.machineId + ':' + workspace.cwd),
        title: mentionWorkspaceTitle(workspace),
        detail: mentionWorkspaceDetail(workspace, input.machineName(workspace.machineId)),
        badge: input.labels.asContextPill,
        workspace,
      });
    }
  }

  const matchedSessions = input.sessions
    .filter((s: MentionSessionItem) => !s.assistant && s.machineId + '/' + s.sessionId !== input.selfKey)
    .filter((s: MentionSessionItem) => {
      if (!q) return true;
      const title = mentionSessionTitle(s, input.labels.untitled).toLowerCase();
      const detail = mentionSessionDetail(s).toLowerCase();
      return title.includes(q) || detail.includes(q);
    })
    .sort((a: MentionSessionItem, b: MentionSessionItem) => {
      const ta = a.updatedAt ? Date.parse(a.updatedAt) : 0;
      const tb = b.updatedAt ? Date.parse(b.updatedAt) : 0;
      return (Number.isFinite(tb) ? tb : 0) - (Number.isFinite(ta) ? ta : 0);
    })
    .slice(0, GROUP_ITEMS_LIMIT);

  for (const session of matchedSessions) {
    out.push({
      kind: 'session',
      group: 'sessions',
      id: 'session:' + session.machineId + '/' + session.sessionId,
      title: mentionSessionTitle(session, input.labels.untitled),
      detail: mentionSessionDetail(session),
      badge: input.labels.asContextPill,
      session,
    });
  }

  const limited = input.query.trim().length > 0 ? out : firstOfEachGroup(out);
  return roles.concat(limited).slice(0, MAX_MENTION_ROWS);
}

export function resolveMentionEmptyState(
  rowsCount: number,
  loading: boolean,
  hasBrowseTarget: boolean,
): MentionEmptyState {
  if (rowsCount > 0) return '';
  if (loading) return 'reading';
  if (hasBrowseTarget) return 'no_match_in_folder';
  return 'no_match';
}

export function buildWorkspaceMentionContext(
  workspace: MentionWorkspaceItem,
  machineName: string,
  labels: MentionContextLabels,
): MentionContextPayload {
  const title = mentionWorkspaceTitle(workspace);
  const lines: string[] = [
    labels.workspaceTitle.replace('{title}', () => title),
    labels.workspaceMachine.replace('{machine}', () => machineName),
    labels.quoteCwd.replace('{cwd}', () => workspace.cwd),
  ];
  if (workspace.branch) {
    lines.push(labels.workspaceBranch.replace('{branch}', () => workspace.branch));
  }
  const payload: MentionContextPayload = workspace.branch
    ? {
        kind: 'workspace',
        title,
        url: '',
        text: lines.join('\n'),
        machine: workspace.machineId,
        cwd: workspace.cwd,
        branch: workspace.branch,
      }
    : {
        kind: 'workspace',
        title,
        url: '',
        text: lines.join('\n'),
        machine: workspace.machineId,
        cwd: workspace.cwd,
      };
  return payload;
}

export function buildSessionMentionContext(
  session: MentionSessionItem,
  labels: MentionContextLabels,
): MentionContextPayload {
  const title = mentionSessionTitle(session, labels.untitled);
  const agent = mentionAgentLabel(session);
  const lines: string[] = [
    labels.quoteSession.replace(/\{title\}|\{agent\}/g, (token: string): string =>
      token === '{title}' ? title : agent
    ),
    labels.quoteCwd.replace('{cwd}', () => session.cwd),
  ];
  const last = session.lastText.trim();
  if (last) {
    const clipped = Array.from(last).slice(0, 600).join('');
    lines.push(labels.quoteLast.replace('{text}', () => clipped));
  }
  return {
    kind: 'context',
    title,
    url: 'persona://session/' + encodeURIComponent(session.machineId) + '/' + encodeURIComponent(session.sessionId),
    text: lines.join('\n'),
  };
}

export function buildDirectionMentionContext(direction: MentionDirectionItem, labels: MentionContextLabels): MentionContextPayload {
  const lines = [(labels.quoteDirection || '{title}').replace('{title}', () => direction.name)];
  const excerpt = Array.from(direction.lastText.trim()).slice(0, 600).join('');
  if (excerpt) lines.push(labels.quoteLast.replace('{text}', () => excerpt));
  return {
    kind: 'context', title: direction.name,
    url: 'persona://session/' + encodeURIComponent(direction.machineId) + '/' + encodeURIComponent(direction.sessionId),
    text: lines.join('\n'), direction_id: direction.id, machine_id: direction.machineId, session_id: direction.sessionId,
    conversation_id: direction.external ? undefined : direction.sessionId, manager: direction.manager || undefined
  };
}

function normPath(value: string): string {
  if (!value) return '';
  const stripped = value.replace(/\/+$/, '');
  return stripped || '/';
}

/** Checks whether `existing` draft contexts already contain `candidate` to avoid duplicate attachments. */
export function isDuplicateMentionContext(
  existing: readonly Record<string, Object>[],
  candidate: MentionContextPayload,
): boolean {
  for (const item of existing) {
    const kind = typeof item['kind'] === 'string' ? (item['kind'] as string) : '';
    if (kind !== candidate.kind) continue;
    if (candidate.kind === 'workspace') {
      const machine = typeof item['machine'] === 'string' ? (item['machine'] as string) : '';
      const cwd = typeof item['cwd'] === 'string' ? (item['cwd'] as string) : '';
      const branch = typeof item['branch'] === 'string' ? (item['branch'] as string) : '';
      if (
        machine === (candidate.machine || '') &&
        normPath(cwd) === normPath(candidate.cwd || '') &&
        branch === (candidate.branch || '')
      ) {
        return true;
      }
    } else {
      const url = typeof item['url'] === 'string' ? (item['url'] as string) : '';
      const title = typeof item['title'] === 'string' ? (item['title'] as string) : '';
      const text = typeof item['text'] === 'string' ? (item['text'] as string) : '';
      // A direction can refer to the same session as a separate Agent chip.
      if (candidate.direction_id || item['direction_id']) {
        if (candidate.direction_id && item['direction_id'] === candidate.direction_id && url === candidate.url &&
          (item['manager'] || '') === (candidate.manager || '')) return true;
        continue;
      }
      if (candidate.url && url === candidate.url) return true;
      if (!candidate.url && title === candidate.title && text === candidate.text) return true;
    }
  }
  return false;
}
