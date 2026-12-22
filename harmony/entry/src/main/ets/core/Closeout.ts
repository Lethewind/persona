/**
 * Pure TypeScript parser and helpers for Agent Closeout cards (`Session.work.closeout`,
 * `Session.work.artifacts`), `closeout.markdown.v1` report stripping, and Hub verification claims.
 * Mirrors `apple/Packages/PersonaWire/Sources/PersonaWire/Closeout.swift`.
 */

export const CLOSEOUT_MARKDOWN_FEATURE: string = 'closeout.markdown.v1';

export type CloseoutStatus = 'done' | 'not_done' | 'blocked';
export type CloseoutSubject = 'merged' | 'deployed';
export type CloseoutClaimState = 'confirmed' | 'contradicted' | 'unchecked' | 'found';

export interface CloseoutChecked {
  readonly merged?: string;
  readonly deployed?: string;
  readonly local_deployment?: boolean;
}

export interface CloseoutData {
  readonly delivery?: string;
  readonly unblock?: string;
  readonly status: CloseoutStatus | string;
  readonly waiting?: string;
  readonly did?: readonly string[];
  readonly merged?: string;
  readonly deployed?: string;
  readonly verified?: string;
  readonly next?: string;
  readonly missing?: string;
  readonly checked?: CloseoutChecked;
}

export interface WorkArtifact {
  readonly kind: string;
  readonly ref: string;
  readonly link?: string;
  readonly label: string;
}

export interface CloseoutClaim {
  readonly said?: boolean;
  readonly found?: boolean;
  readonly state: CloseoutClaimState;
}

export interface SessionCloseoutPresentation {
  readonly closeout: CloseoutData;
  readonly artifacts: readonly WorkArtifact[];
  readonly contradicted: boolean;
  readonly mergedClaim?: CloseoutClaim;
  readonly deployedClaim?: CloseoutClaim;
  readonly localDeployment: boolean;
  readonly hasDetails: boolean;
  readonly missingDetailFields: boolean;
}

const KNOWN_STATUSES: readonly string[] = ['done', 'not_done', 'blocked'];

function asRecord(value: Object | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function trimText(source: Record<string, Object> | undefined, key: string): string {
  const val = source?.[key];
  return typeof val === 'string' ? val.trim() : '';
}

function yesNoBool(value: string | undefined): boolean | undefined {
  if (value === 'yes') return true;
  if (value === 'no') return false;
  return undefined;
}

export function isKnownCloseoutStatus(status: string): boolean {
  return KNOWN_STATUSES.includes(status);
}

export function parseCloseoutData(raw: Object | undefined): CloseoutData | undefined {
  const rec = asRecord(raw);
  if (!rec) return undefined;
  const status = trimText(rec, 'status');
  if (!status) return undefined;

  let did: string[] | undefined = undefined;
  if (Array.isArray(rec['did'])) {
    did = (rec['did'] as Object[])
      .filter((entry: Object) => typeof entry === 'string')
      .map((entry: Object) => (entry as string).trim())
      .filter((entry: string) => entry.length > 0);
  }

  const checkedRec = asRecord(rec['checked']);
  const checked: CloseoutChecked | undefined = checkedRec
    ? {
        merged: trimText(checkedRec, 'merged') || undefined,
        deployed: trimText(checkedRec, 'deployed') || undefined,
        local_deployment: checkedRec['local_deployment'] === true ? true : undefined
      }
    : undefined;

  return {
    delivery: trimText(rec, 'delivery') || undefined,
    unblock: trimText(rec, 'unblock') || undefined,
    status,
    waiting: trimText(rec, 'waiting') || undefined,
    did,
    merged: trimText(rec, 'merged') || undefined,
    deployed: trimText(rec, 'deployed') || undefined,
    verified: trimText(rec, 'verified') || undefined,
    next: trimText(rec, 'next') || undefined,
    missing: trimText(rec, 'missing') || undefined,
    checked
  };
}

function isValidArtifactTcpPort(port: string): boolean {
  if (!/^\d{1,5}$/.test(port)) return false;
  const num = Number(port);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

function isValidArtifactAuthority(authority: string): boolean {
  if (!authority || authority.includes('@') || authority.includes('\\')) return false;
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return false;
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.]+$/.test(inner)) return false;
    const tail = authority.slice(close + 1);
    if (tail && (!tail.startsWith(':') || !isValidArtifactTcpPort(tail.slice(1)))) return false;
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    if (authority.indexOf(':', colonIdx + 1) >= 0) return false;
    if (!isValidArtifactTcpPort(authority.slice(colonIdx + 1))) return false;
    host = authority.slice(0, colonIdx);
  }
  return host.length > 0 && !host.startsWith('.') && !host.endsWith('.') && !host.includes('..') &&
    /^[A-Za-z0-9.-]+$/.test(host);
}

export function workArtifactLink(ref: string): string | undefined {
  const trimmed = (ref || '').trim();
  if (!trimmed || /[\u0000-\u0020\u007f\s\\]/.test(trimmed)) return undefined;
  if (!/^https?:\/\//i.test(trimmed)) return undefined;
  const afterScheme = trimmed.replace(/^https?:\/\//i, '');
  const authority = afterScheme.split(/[/?#]/, 1)[0];
  if (!isValidArtifactAuthority(authority)) return undefined;
  return trimmed;
}

export function workArtifactLabel(kind: string, ref: string): string {
  const trimmed = (ref || '').trim();
  const link = workArtifactLink(trimmed);
  if (!link) return trimmed;
  const withoutOrigin = link.replace(/^https?:\/\/[^/?#]+/i, '');
  const pathOnly = withoutOrigin.split(/[?#]/, 1)[0];
  const parts = pathOnly.split('/').filter((part: string) => part.length > 0);
  if (kind === 'pr' && parts.length >= 2) {
    const number = parts[parts.length - 1];
    const holder = parts[parts.length - 2];
    if (/^\d+$/.test(number)) {
      if (holder === 'pull') return 'PR #' + number;
      if (holder === 'merge_requests') return 'MR !' + number;
    }
  }
  return link.replace(/^https?:\/\//i, '');
}

export function parseWorkArtifacts(raw: Object | undefined): WorkArtifact[] {
  if (!Array.isArray(raw)) return [];
  const artifacts: WorkArtifact[] = [];
  for (let i = 0; i < raw.length; i++) {
    const rec = asRecord(raw[i] as Object);
    if (!rec) continue;
    const kind = trimText(rec, 'kind') || 'url';
    const ref = trimText(rec, 'ref');
    if (!ref) continue;
    artifacts.push({
      kind,
      ref,
      link: workArtifactLink(ref),
      label: workArtifactLabel(kind, ref)
    });
  }
  return artifacts;
}

export function closeoutClaim(closeout: CloseoutData, subject: CloseoutSubject): CloseoutClaim | undefined {
  const said = yesNoBool(subject === 'merged' ? closeout.merged : closeout.deployed);
  const found = yesNoBool(subject === 'merged' ? closeout.checked?.merged : closeout.checked?.deployed);
  if (said === undefined && found === undefined) return undefined;
  if (said === undefined) return { found, state: 'found' };
  if (found === undefined) return { said, state: 'unchecked' };
  return {
    said,
    found,
    state: said === found ? 'confirmed' : 'contradicted'
  };
}

export function isCloseoutContradicted(closeout: CloseoutData): boolean {
  return (
    closeoutClaim(closeout, 'merged')?.state === 'contradicted' ||
    closeoutClaim(closeout, 'deployed')?.state === 'contradicted'
  );
}

export function shownSessionCloseout(
  sessionData: Record<string, Object> | undefined,
  rowState: string = ''
): SessionCloseoutPresentation | undefined {
  if (!sessionData) return undefined;
  if (sessionData['assistant'] === true || sessionData['is_subagent'] === true) return undefined;
  const sid = trimText(sessionData, 'session_id') || trimText(sessionData, 'id');
  if (sid.includes('@') || trimText(sessionData, 'source_kind') === 'subagent_transcript') return undefined;

  const status = trimText(sessionData, 'status') || rowState;
  const state = trimText(sessionData, 'state') || rowState;
  const work = asRecord(sessionData['work']);
  if (!work) return undefined;
  if (state === 'working' || status === 'working' || trimText(work, 'phase') === 'working') {
    return undefined;
  }

  const closeout = parseCloseoutData(work['closeout']);
  if (!closeout || !isKnownCloseoutStatus(closeout.status)) return undefined;

  const artifacts = parseWorkArtifacts(work['artifacts']);
  const mergedClaim = closeoutClaim(closeout, 'merged');
  const deployedClaim = closeoutClaim(closeout, 'deployed');
  const contradicted = mergedClaim?.state === 'contradicted' || deployedClaim?.state === 'contradicted';
  const hasDetails =
    (closeout.did !== undefined && closeout.did.length > 0) ||
    artifacts.length > 0 ||
    mergedClaim !== undefined ||
    deployedClaim !== undefined ||
    !!closeout.verified ||
    !!closeout.next ||
    !!closeout.missing ||
    !!closeout.delivery ||
    !!closeout.unblock;

  return {
    closeout,
    artifacts,
    contradicted,
    mergedClaim,
    deployedClaim,
    localDeployment: closeout.checked?.local_deployment === true,
    hasDetails,
    missingDetailFields: closeout.did === undefined && closeout.verified === undefined
  };
}

const REPORT_REGEX =
  /(?:^|\n)(### Persona (?:work report|工作报告|作業報告)\r?\n(?:\r?\n)?- Status: (?:done|not_done|blocked)\r?\n- Merged: (?:yes|no|n\/a)\r?\n- Deployed: (?:yes|no|n\/a)\r?\n(?:- (?:Did|Artifact|Delivery|Unblock|Verified|Missing|Waiting|Next): [^\r\n]+\r?\n)*(?:\r?\n)?---)(?=[\t \r\n]*(?:\n<oai-mem-citation>[\s\S]*?<\/oai-mem-citation>[\t \r\n]*)?$)/;
const REPORT_FENCE_REGEX = /^[\t ]*(`{3,}|~{3,})([^\r\n]*)/gm;
const XML_CLOSEOUT_REGEX = /<closeout\b[^>]*>[\s\S]*?<\/closeout>/g;
const FENCE_OPEN_TAIL_REGEX = /(^|\n)[ \t]*(`{3,}|~{3,})[^\n`]*\n[ \t]*$/;
const FENCE_CLOSE_HEAD_REGEX = /^[ \t]*\n[ \t]*(`{3,}|~{3,})[ \t]*(?=\n|$)/;

function insideReportFence(text: string, endIndex: number): boolean {
  const prefix = text.slice(0, endIndex);
  const regex = new RegExp(REPORT_FENCE_REGEX.source, 'gm');
  let open = '';
  let m: RegExpExecArray | null;
  while ((m = regex.exec(prefix)) !== null) {
    const fence = m[1];
    const info = (m[2] || '').trim();
    if (!open) {
      open = fence;
    } else if (fence.startsWith(open) && info.length === 0) {
      open = '';
    }
  }
  return open.length > 0;
}

function matchFinalReport(text: string): RegExpExecArray | undefined {
  if (!text.includes('### Persona ')) return undefined;
  const match = REPORT_REGEX.exec(text);
  if (!match) return undefined;
  const offset = match[0].startsWith('\n') ? match.index + 1 : match.index;
  if (insideReportFence(text, offset)) return undefined;
  return match;
}

export function holdsCloseoutBlock(text: string): boolean {
  if (!text) return false;
  if (matchFinalReport(text)) return true;
  const xml = new RegExp(XML_CLOSEOUT_REGEX.source);
  return xml.test(text);
}

export function stripCloseoutBlock(text: string, complete: boolean = true): string {
  if (!text) return text;
  if (complete) {
    const match = matchFinalReport(text);
    if (match) {
      const start = match[0].startsWith('\n') ? match.index + 1 : match.index;
      const end = match.index + match[0].length;
      const before = text.slice(0, start).trimEnd();
      const after = text.slice(end).trimStart();
      if (!before) return after;
      if (!after) return before;
      return before + '\n\n' + after;
    }
  }

  const xmlRegex = new RegExp(XML_CLOSEOUT_REGEX.source, 'g');
  let lastMatch: RegExpExecArray | undefined = undefined;
  let cur: RegExpExecArray | null;
  while ((cur = xmlRegex.exec(text)) !== null) {
    lastMatch = cur;
  }
  if (!lastMatch) return text;

  let before = text.slice(0, lastMatch.index);
  let after = text.slice(lastMatch.index + lastMatch[0].length);
  const open = FENCE_OPEN_TAIL_REGEX.exec(before);
  const close = FENCE_CLOSE_HEAD_REGEX.exec(after);
  if (open && close && open[2] === close[1]) {
    before = before.slice(0, open.index);
    after = after.slice(close.index + close[0].length);
  }
  before = before.trimEnd();
  after = after.trimStart();
  if (!before) return after;
  if (!after) return before;
  return before + '\n\n' + after;
}
