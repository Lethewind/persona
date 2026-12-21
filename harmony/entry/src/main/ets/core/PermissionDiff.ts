/**
 * Pure TypeScript permission-card diff extraction matching `apple/Persona/Views/Interactions/PermissionDiff.swift`:
 * derives inline colorized hunks for `Edit` (`diff` OR `old_string`/`new_string`), `MultiEdit` (`edits[]`),
 * and `Write` (`content`, `old: ""`), with optional `file_path` header.
 */

export type PermissionDiffLineKind = 'context' | 'add' | 'remove' | 'hunk' | 'file';

export interface PermissionDiffLine {
  readonly kind: PermissionDiffLineKind;
  readonly text: string;
}

export interface PermissionDiffContent {
  readonly lines: readonly PermissionDiffLine[];
  readonly short: readonly PermissionDiffLine[];
  readonly adds: number;
  readonly dels: number;
}

export interface PermissionDiffChange {
  readonly kind: 'edit' | 'unified';
  readonly oldText: string;
  readonly newText: string;
  readonly unified: string;
  readonly content: PermissionDiffContent;
}

export interface PermissionDiff {
  readonly path: string;
  readonly changes: readonly PermissionDiffChange[];
}

export const PERMISSION_DIFF_MAX_LINES = 8;

const DIFF_UNCHANGED_CONTEXT = 2;
const DIFF_FOLD_THRESHOLD = 5;
const DIFF_MAX_DP_CELLS = 160000;

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

/**
 * Match Apple `ToolNaming.tableName`: built-in tools and Persona's own MCP tools resolve to their
 * base name; another server's MCP tool (`mcp__files__Edit`) keeps its full qualified name so it
 * does not masquerade as a built-in file tool.
 */
export function permissionDiffToolBaseName(rawName: string): string {
  const trimmed = (rawName || '').trim();
  if (!trimmed) return '';
  if (trimmed.startsWith('mcp__')) {
    const personaPrefix = 'mcp__persona__';
    if (trimmed.startsWith(personaPrefix)) return trimmed.slice(personaPrefix.length);
    return trimmed;
  }
  return trimmed.replace(/^(?:functions|multi_agent)\./, '');
}

function splitDiffLines(text: string): string[] {
  if (!text) return [];
  const normalized = text.replace(/\r\n?/g, '\n');
  const lines = normalized.split('\n');
  if (lines.length > 0 && lines[lines.length - 1] === '') lines.pop();
  return lines;
}

function isUnifiedFileMetadataHeader(line: string): boolean {
  return line.startsWith('index ') ||
    line.startsWith('old mode ') ||
    line.startsWith('new mode ') ||
    line.startsWith('new file mode ') ||
    line.startsWith('deleted file mode ') ||
    line.startsWith('rename from ') ||
    line.startsWith('rename to ') ||
    line.startsWith('copy from ') ||
    line.startsWith('copy to ') ||
    line.startsWith('similarity index ') ||
    line.startsWith('dissimilarity index ') ||
    line.startsWith('Binary files ');
}

function foldUnchangedRuns(lines: readonly PermissionDiffLine[]): PermissionDiffLine[] {
  const out: PermissionDiffLine[] = [];
  let i = 0;
  while (i < lines.length) {
    if (lines[i].kind !== 'context') {
      out.push(lines[i]);
      i++;
      continue;
    }
    let end = i;
    while (end < lines.length && lines[end].kind === 'context') end++;
    const runLength = end - i;
    const atStart = i === 0;
    const atEnd = end === lines.length;
    const headKeep = atStart ? 0 : DIFF_UNCHANGED_CONTEXT;
    const tailKeep = atEnd ? 0 : DIFF_UNCHANGED_CONTEXT;
    if (runLength <= headKeep + tailKeep + 1 && runLength < DIFF_FOLD_THRESHOLD) {
      for (let k = i; k < end; k++) out.push(lines[k]);
    } else {
      for (let k = 0; k < headKeep && i + k < end; k++) out.push(lines[i + k]);
      const hidden = runLength - headKeep - tailKeep;
      if (hidden > 0) {
        out.push({ kind: 'hunk', text: String(hidden) });
      }
      for (let k = tailKeep; k > 0; k--) {
        if (end - k >= i + headKeep) out.push(lines[end - k]);
      }
    }
    i = end;
  }
  return out;
}

export function buildEditDiffContent(oldText: string, newText: string): PermissionDiffContent {
  const oldLines = splitDiffLines(oldText);
  const newLines = splitDiffLines(newText);
  const m = oldLines.length;
  const n = newLines.length;

  let prefix = 0;
  while (prefix < m && prefix < n && oldLines[prefix] === newLines[prefix]) prefix++;
  let suffix = 0;
  while (suffix < m - prefix && suffix < n - prefix && oldLines[m - 1 - suffix] === newLines[n - 1 - suffix]) {
    suffix++;
  }

  const lines: PermissionDiffLine[] = [];
  for (let i = 0; i < prefix; i++) lines.push({ kind: 'context', text: oldLines[i] });

  const midOld = oldLines.slice(prefix, m - suffix);
  const midNew = newLines.slice(prefix, n - suffix);
  let adds = 0;
  let dels = 0;

  if (midOld.length === 0 && midNew.length === 0) {
    // identical
  } else if (midOld.length * midNew.length > DIFF_MAX_DP_CELLS) {
    for (const line of midOld) {
      lines.push({ kind: 'remove', text: line });
      dels++;
    }
    for (const line of midNew) {
      lines.push({ kind: 'add', text: line });
      adds++;
    }
  } else {
    const om = midOld.length;
    const nn = midNew.length;
    const cols = nn + 1;
    const dp = new Int32Array((om + 1) * cols);
    for (let i = om - 1; i >= 0; i--) {
      for (let j = nn - 1; j >= 0; j--) {
        if (midOld[i] === midNew[j]) {
          dp[i * cols + j] = dp[(i + 1) * cols + (j + 1)] + 1;
        } else {
          const down = dp[(i + 1) * cols + j];
          const right = dp[i * cols + (j + 1)];
          dp[i * cols + j] = down >= right ? down : right;
        }
      }
    }
    let i = 0;
    let j = 0;
    while (i < om || j < nn) {
      if (i < om && j < nn && midOld[i] === midNew[j]) {
        lines.push({ kind: 'context', text: midOld[i] });
        i++;
        j++;
      } else if (i < om && (j === nn || dp[(i + 1) * cols + j] >= dp[i * cols + (j + 1)])) {
        lines.push({ kind: 'remove', text: midOld[i] });
        dels++;
        i++;
      } else if (j < nn) {
        lines.push({ kind: 'add', text: midNew[j] });
        adds++;
        j++;
      }
    }
  }

  for (let i = m - suffix; i < m; i++) lines.push({ kind: 'context', text: oldLines[i] });

  return {
    lines,
    short: foldUnchangedRuns(lines),
    adds,
    dels
  };
}

export function buildUnifiedDiffContent(diffText: string): PermissionDiffContent {
  const rawLines = splitDiffLines(diffText);
  const lines: PermissionDiffLine[] = [];
  let adds = 0;
  let dels = 0;
  let oldRemaining = 0;
  let newRemaining = 0;

  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i];
    const hunk = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(line);
    if (hunk) {
      oldRemaining = Number(hunk[2] ?? '1');
      newRemaining = Number(hunk[4] ?? '1');
      lines.push({ kind: 'hunk', text: line });
      continue;
    }
    const isFileHeader = line.startsWith('diff --git ') ||
      (oldRemaining === 0 && newRemaining === 0 && (
        isUnifiedFileMetadataHeader(line) ||
        (line.startsWith('--- ') && (rawLines[i + 1] ?? '').startsWith('+++ ')) ||
        (line.startsWith('+++ ') && (rawLines[i - 1] ?? '').startsWith('--- '))
      ));
    if (isFileHeader) {
      oldRemaining = 0;
      newRemaining = 0;
      lines.push({ kind: 'file', text: line });
      continue;
    }
    if (line.startsWith('+')) {
      if (newRemaining > 0) newRemaining--;
      adds++;
      lines.push({ kind: 'add', text: line.slice(1) });
    } else if (line.startsWith('-')) {
      if (oldRemaining > 0) oldRemaining--;
      dels++;
      lines.push({ kind: 'remove', text: line.slice(1) });
    } else if (line.startsWith(' ')) {
      if (oldRemaining > 0) oldRemaining--;
      if (newRemaining > 0) newRemaining--;
      lines.push({ kind: 'context', text: line.slice(1) });
    } else if (line.length === 0) {
      if (oldRemaining > 0) oldRemaining--;
      if (newRemaining > 0) newRemaining--;
      lines.push({ kind: 'context', text: '' });
    } else {
      lines.push({ kind: 'context', text: line });
    }
  }

  return {
    lines,
    short: lines,
    adds,
    dels
  };
}

function makeEditChange(entry: Record<string, Object>): PermissionDiffChange | undefined {
  const oldText = typeof entry['old_string'] === 'string' ? (entry['old_string'] as string) : '';
  const newText = typeof entry['new_string'] === 'string' ? (entry['new_string'] as string) : '';
  if (!oldText && !newText) return undefined;
  return {
    kind: 'edit',
    oldText,
    newText,
    unified: '',
    content: buildEditDiffContent(oldText, newText)
  };
}

export function extractPermissionDiff(
  kind: string,
  toolName: string,
  toolInput: Record<string, Object> | undefined
): PermissionDiff | undefined {
  if (kind !== 'permission' || !toolInput) return undefined;
  const input = asRecord(toolInput);
  const base = permissionDiffToolBaseName(toolName);
  const changes: PermissionDiffChange[] = [];

  if (base === 'Edit') {
    if (typeof input['diff'] === 'string') {
      const unified = input['diff'] as string;
      if (unified.trim().length > 0) {
        changes.push({
          kind: 'unified',
          oldText: '',
          newText: '',
          unified,
          content: buildUnifiedDiffContent(unified)
        });
      }
    } else {
      const edit = makeEditChange(input);
      if (edit) changes.push(edit);
    }
  } else if (base === 'MultiEdit') {
    const edits = input['edits'];
    if (Array.isArray(edits)) {
      for (const item of edits as Object[]) {
        const edit = makeEditChange(asRecord(item));
        if (edit) changes.push(edit);
      }
    }
  } else if (base === 'Write') {
    const content = typeof input['content'] === 'string' ? (input['content'] as string) : '';
    if (content.length > 0) {
      changes.push({
        kind: 'edit',
        oldText: '',
        newText: content,
        unified: '',
        content: buildEditDiffContent('', content)
      });
    }
  }

  if (changes.length === 0) return undefined;
  const filePath = typeof input['file_path'] === 'string' ? (input['file_path'] as string) : '';
  return {
    path: filePath,
    changes
  };
}

export function permissionDiffTotals(diff: PermissionDiff): { readonly adds: number; readonly dels: number } {
  let adds = 0;
  let dels = 0;
  for (const c of diff.changes) {
    adds += c.content.adds;
    dels += c.content.dels;
  }
  return { adds, dels };
}
