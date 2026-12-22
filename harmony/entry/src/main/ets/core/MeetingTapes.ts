/**
 * Pure TypeScript Debug Meeting Tapes Replay & All-Day 24h Rolling Recording engine.
 *
 * Aligned with:
 *   - `apple/Persona/DevMode/MeetingTapesPage.swift`
 *   - `apple/Persona/Recording/MeetingTape.swift`, `MeetingTapeLibrary.swift`, `MeetingReplay.swift`
 *   - `apple/Persona/Recording/RecordingDayView.swift`, `RecordingRollingKeeper.swift`
 */

export const MEETING_TAPE_FORMAT = 'persona-meeting-tape';
export const MEETING_TAPE_REMOTE_DIR = '~/.persona/meeting-tapes';
export const MEETING_TAPE_FILE_NAME = 'tape.json';
export const MEETING_TAPE_SPEEDS: readonly number[] = [1, 1.5, 2, 4];
export const MEETING_TAPE_MAX_AUDIO_SPEED: number = 2;

export const ROLLING_WINDOW_HOURS: number = 24;
export const ROLLING_WINDOW_MS: number = ROLLING_WINDOW_HOURS * 60 * 60 * 1000;
export const ROLLING_ERASE_MINUTES: number = 10;
export const ROLLING_ERASE_MS: number = ROLLING_ERASE_MINUTES * 60 * 1000;
export const ROLLING_PCM_BYTES_PER_SECOND: number = 16000 * 2; // 16 kHz mono 16-bit PCM

export type MeetingTapeEventKind = 'interim' | 'line' | 'topics' | 'highlights' | 'room' | 'problem';

export interface MeetingTapeLine {
  readonly n: number;
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly source: string;
}

export interface MeetingTapeTopic {
  readonly id: string;
  readonly title: string;
  readonly active: boolean;
}

export interface MeetingTapeHighlight {
  readonly id: string;
  readonly text: string;
  readonly at: number;
}

export interface MeetingTapeEvent {
  readonly kind: MeetingTapeEventKind;
  readonly t: number;
  readonly at: number;
  readonly n: number;
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly source: string;
  readonly topics: MeetingTapeTopic[];
  readonly highlights: MeetingTapeHighlight[];
}

export interface MeetingTapeData {
  readonly id: string;
  readonly format: string;
  readonly version: number;
  readonly title: string;
  readonly finalTitle: string;
  readonly startedAt: string;
  readonly audio: string;
  readonly lengthSec: number;
  readonly events: MeetingTapeEvent[];
  readonly sourceKind: 'bundled' | 'local' | 'remote';
  readonly machineName: string;
}

export interface MeetingTapeSummary {
  readonly title: string;
  readonly lengthSec: number;
  readonly lineCount: number;
  readonly topicChanges: number;
  readonly highlightCount: number;
  readonly hasAudio: boolean;
}

export interface MeetingTapeFrame {
  readonly positionSec: number;
  readonly progress: number;
  readonly lines: MeetingTapeLine[];
  readonly interimText: string;
  readonly topics: MeetingTapeTopic[];
  readonly highlights: MeetingTapeHighlight[];
  readonly problem: string;
}

export interface RemoteMeetingTapeEntry {
  readonly id: string;
  readonly machineId: string;
  readonly machineName: string;
  readonly name: string;
  readonly path: string;
  readonly modifiedAt: string;
}

export interface RollingSegment {
  readonly id: string;
  readonly index: number;
  readonly startedAtMs: number;
  readonly endedAtMs: number;
  readonly audioBytes: number;
  readonly text: string;
  readonly kept: boolean;
  readonly filePath: string;
}

export interface RollingRecordingState {
  readonly enabled: boolean;
  readonly startedAtMs: number;
  readonly windowMs: number;
  readonly segments: RollingSegment[];
  readonly erasedCount: number;
  readonly lastErasedAtMs: number;
}

export interface RollingAppendResult {
  readonly state: RollingRecordingState;
  readonly prunedSegments: RollingSegment[];
}

export interface RollingEraseResult {
  readonly state: RollingRecordingState;
  readonly removedSegments: RollingSegment[];
  readonly trimmedBytes: number;
  readonly erasedDurationSec: number;
  readonly cutoffMs: number;
}

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object> | null, key: string): string {
  if (!obj) return '';
  const v = obj[key];
  return typeof v === 'string' ? v : '';
}

function asNum(obj: Record<string, Object> | null, key: string, fallback: number = 0): number {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

function parseKind(raw: string): MeetingTapeEventKind | null {
  if (raw === 'interim' || raw === 'line' || raw === 'topics' || raw === 'highlights' || raw === 'room' || raw === 'problem') {
    return raw;
  }
  return null;
}

export function clampTapeSpeed(speed: number): number {
  if (!Number.isFinite(speed) || speed <= 0) return 1;
  return Math.min(4, Math.max(0.5, speed));
}

export function shouldPlayTapeSound(speed: number, soundEnabled: boolean): boolean {
  return soundEnabled && clampTapeSpeed(speed) <= MEETING_TAPE_MAX_AUDIO_SPEED;
}

export function formatTapeSpeedLabel(speed: number): string {
  const s = clampTapeSpeed(speed);
  return (Number.isInteger(s) ? String(s) : String(s)) + '×';
}

export function formatTapeClock(seconds: number): string {
  const total = Math.max(0, Math.floor(Number.isFinite(seconds) ? seconds : 0));
  const hrs = Math.floor(total / 3600);
  const mins = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  if (hrs > 0) {
    return String(hrs) + ':' + String(mins).padStart(2, '0') + ':' + String(secs).padStart(2, '0');
  }
  return String(mins).padStart(2, '0') + ':' + String(secs).padStart(2, '0');
}

export function parseMeetingTapeJson(
  rawText: string,
  fallbackId: string = 'tape-local',
  sourceKind: 'bundled' | 'local' | 'remote' = 'local',
  machineName: string = ''
): MeetingTapeData | null {
  let parsed: Object;
  try {
    parsed = JSON.parse(rawText) as Object;
  } catch (_) {
    return null;
  }
  const root = asObj(parsed);
  if (!root) return null;
  const format = asStr(root, 'format');
  if (format !== MEETING_TAPE_FORMAT) return null;
  const version = Math.max(1, Math.trunc(asNum(root, 'version', 1)));
  const title = asStr(root, 'title').trim() || 'Meeting Tape';
  const finalTitle = asStr(root, 'finalTitle').trim() || asStr(root, 'final_title').trim();
  const startedAt = asStr(root, 'startedAt') || asStr(root, 'started_at') || new Date().toISOString();
  const audio = asStr(root, 'audio').trim();
  const endedAfter = asNum(root, 'endedAfter', asNum(root, 'ended_after', -1));
  const duration = asNum(root, 'duration', -1);

  const rawEvents = Array.isArray(root['events']) ? (root['events'] as Object[]) : [];
  const indexed: Array<{ idx: number; event: MeetingTapeEvent }> = [];
  let maxT = 0;

  for (let i = 0; i < rawEvents.length; i++) {
    const ev = asObj(rawEvents[i]);
    if (!ev) continue;
    const kind = parseKind(asStr(ev, 'kind'));
    if (!kind) continue;
    const t = Math.max(0, asNum(ev, 't', 0));
    if (t > maxT) maxT = t;

    const topics: MeetingTapeTopic[] = [];
    if (Array.isArray(ev['topics'])) {
      for (let ti = 0; ti < (ev['topics'] as Object[]).length; ti++) {
        const tobj = asObj((ev['topics'] as Object[])[ti]);
        if (!tobj) continue;
        const topicTitle = asStr(tobj, 'title') || asStr(tobj, 'name');
        if (!topicTitle) continue;
        topics.push({
          id: asStr(tobj, 'id') || ('topic-' + String(ti)),
          title: topicTitle,
          active: tobj['active'] === true || asStr(tobj, 'state') === 'active'
        });
      }
    }

    const highlights: MeetingTapeHighlight[] = [];
    if (Array.isArray(ev['highlights'])) {
      for (let hi = 0; hi < (ev['highlights'] as Object[]).length; hi++) {
        const hobj = asObj((ev['highlights'] as Object[])[hi]);
        if (!hobj) continue;
        const hText = asStr(hobj, 'text') || asStr(hobj, 'summary');
        if (!hText) continue;
        highlights.push({
          id: asStr(hobj, 'id') || ('hl-' + String(hi)),
          text: hText,
          at: Math.max(0, asNum(hobj, 'at', t))
        });
      }
    }

    indexed.push({
      idx: i,
      event: {
        kind,
        t,
        at: Math.max(0, asNum(ev, 'at', t)),
        n: Math.max(0, Math.trunc(asNum(ev, 'n', i + 1))),
        start: Math.max(0, asNum(ev, 'start', t)),
        end: Math.max(0, asNum(ev, 'end', t)),
        text: asStr(ev, 'text'),
        source: asStr(ev, 'source'),
        topics,
        highlights
      }
    });
  }

  indexed.sort((a, b) => (a.event.t !== b.event.t ? a.event.t - b.event.t : a.idx - b.idx));
  const events = indexed.map((item) => item.event);
  const lengthSec = endedAfter >= 0 ? endedAfter : (duration >= 0 ? duration : maxT);

  return {
    id: fallbackId,
    format,
    version,
    title,
    finalTitle,
    startedAt,
    audio,
    lengthSec: Math.max(0, lengthSec),
    events,
    sourceKind,
    machineName
  };
}

export function summarizeMeetingTape(tape: MeetingTapeData): MeetingTapeSummary {
  const lineNums = new Set<number>();
  let topicChanges = 0;
  let highlightCount = 0;
  for (const ev of tape.events) {
    if (ev.kind === 'line') lineNums.add(ev.n);
    else if (ev.kind === 'topics') topicChanges++;
    else if (ev.kind === 'highlights') highlightCount += ev.highlights.length;
  }
  return {
    title: tape.finalTitle || tape.title,
    lengthSec: tape.lengthSec,
    lineCount: lineNums.size,
    topicChanges,
    highlightCount,
    hasAudio: tape.audio.length > 0
  };
}

export function clampTapePosition(tape: MeetingTapeData, sec: number): number {
  if (!Number.isFinite(sec) || sec <= 0) return 0;
  return Math.min(tape.lengthSec, sec);
}

export function advanceTapePosition(
  tape: MeetingTapeData,
  currentSec: number,
  deltaSec: number,
  speed: number
): { readonly position: number; readonly ended: boolean } {
  const clampedSpeed = clampTapeSpeed(speed);
  const basePos = clampTapePosition(tape, currentSec);
  const safeDelta = Number.isFinite(deltaSec) ? Math.max(0, deltaSec) : 0;
  const next = basePos + safeDelta * clampedSpeed;
  if (tape.lengthSec <= 0 || next >= tape.lengthSec) {
    return { position: Math.max(0, tape.lengthSec), ended: true };
  }
  return { position: next, ended: false };
}

/** Deterministic evaluation of the meeting room transcript/topics/highlights frame at `positionSec`. */
export function evaluateTapeFrameAt(tape: MeetingTapeData, positionSec: number): MeetingTapeFrame {
  const pos = clampTapePosition(tape, positionSec);
  const lineByNum = new Map<number, MeetingTapeLine>();
  let interimText = '';
  let interimStart = -1;
  let topics: MeetingTapeTopic[] = [];
  let highlights: MeetingTapeHighlight[] = [];
  let problem = '';

  for (const ev of tape.events) {
    if (ev.t > pos) break;
    if (ev.kind === 'interim') {
      if (ev.text.trim()) {
        interimText = ev.text;
        interimStart = ev.start;
      } else {
        interimText = '';
        interimStart = -1;
      }
    } else if (ev.kind === 'line') {
      if (ev.text.trim()) {
        lineByNum.set(ev.n, {
          n: ev.n,
          start: ev.start,
          end: ev.end,
          text: ev.text,
          source: ev.source
        });
        if (interimText && interimStart >= 0 && interimStart <= ev.end) {
          interimText = '';
          interimStart = -1;
        }
      }
    } else if (ev.kind === 'topics') {
      topics = ev.topics.slice();
    } else if (ev.kind === 'highlights') {
      highlights = ev.highlights.slice();
    } else if (ev.kind === 'problem') {
      problem = ev.text;
    }
  }

  const lines = Array.from(lineByNum.values()).sort((a: MeetingTapeLine, b: MeetingTapeLine) =>
    a.start !== b.start ? a.start - b.start : a.n - b.n
  );

  return {
    positionSec: pos,
    progress: tape.lengthSec > 0 ? Math.max(0, Math.min(1, pos / tape.lengthSec)) : 0,
    lines,
    interimText,
    topics,
    highlights,
    problem
  };
}

export const MEETING_TAPE_MAX_BYTES: number = 32 * 1024 * 1024;

export function buildListRemoteTapesPath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) +
    '/fs?path=' + encodeURIComponent(MEETING_TAPE_REMOTE_DIR) + '&cwd=' + encodeURIComponent('~');
}

export function buildDownloadRemoteTapeFilePath(machineId: string, filePath: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) +
    '/file/download?path=' + encodeURIComponent(filePath) + '&cwd=' + encodeURIComponent('~');
}

export function parseRemoteTapeListing(
  raw: Record<string, Object> | null | undefined,
  machineId: string,
  machineName: string
): RemoteMeetingTapeEntry[] {
  const root = asObj(raw);
  if (!root) return [];
  const basePath = asStr(root, 'path') || MEETING_TAPE_REMOTE_DIR;
  const entries = Array.isArray(root['entries']) ? (root['entries'] as Object[]) : [];
  const out: RemoteMeetingTapeEntry[] = [];
  for (const item of entries) {
    const obj = asObj(item);
    if (!obj) continue;
    const isDir = obj['dir'] === true || obj['is_dir'] === true || asStr(obj, 'type') === 'dir';
    const name = asStr(obj, 'name').trim();
    if (!isDir || !name || name.startsWith('.') || name.includes('/') || name.includes('\\') || name.includes('\0')) continue;
    const joined = basePath.endsWith('/') ? basePath + name : basePath + '/' + name;
    out.push({
      id: machineId + '/' + joined,
      machineId,
      machineName: machineName || machineId,
      name,
      path: joined,
      modifiedAt: asStr(obj, 'mtime') || asStr(obj, 'modified_at')
    });
  }
  out.sort((a: RemoteMeetingTapeEntry, b: RemoteMeetingTapeEntry) => b.modifiedAt.localeCompare(a.modifiedAt));
  return out;
}

/** Bundled offline developer sample tape so replay UI can be exercised immediately. */
export function createBundledSampleMeetingTape(): MeetingTapeData {
  const raw = JSON.stringify({
    format: MEETING_TAPE_FORMAT,
    version: 1,
    title: 'Weekly Release Readiness Sync',
    finalTitle: 'Release Readiness & Rollout Plan',
    startedAt: '2026-11-27T09:00:00Z',
    audio: 'sample.m4a',
    endedAfter: 120,
    events: [
      { kind: 'topics', t: 2, topics: [{ id: 't1', title: 'Build & Test Gate', active: true }, { id: 't2', title: 'Rollout Schedule', active: false }] },
      { kind: 'interim', t: 5, start: 4, text: 'Let us review the HarmonyOS release build status...' },
      { kind: 'line', t: 10, n: 1, start: 4, end: 10, text: 'Let us review the HarmonyOS release build status and pending verification checks.', source: 'speaker_1' },
      { kind: 'line', t: 26, n: 2, start: 12, end: 26, text: 'All wire schema checks and host unit tests are green; HAP packaging passes cleanly.', source: 'speaker_2' },
      { kind: 'highlights', t: 32, highlights: [{ id: 'h1', text: 'HAP packaging and wire schema 14/14 checks passed', at: 26 }] },
      { kind: 'topics', t: 50, topics: [{ id: 't1', title: 'Build & Test Gate', active: false }, { id: 't2', title: 'Rollout Schedule', active: true }] },
      { kind: 'interim', t: 56, start: 54, text: 'We should stage rollout at 09:00 weekdays...' },
      { kind: 'line', t: 64, n: 3, start: 54, end: 64, text: 'We should stage the rollout at 09:00 on weekdays and monitor crash-free sessions.', source: 'speaker_1' },
      { kind: 'line', t: 88, n: 4, start: 70, end: 88, text: 'Action item: wire the scheduled cron preview and post-pairing QR verification before cut.', source: 'speaker_2' },
      { kind: 'highlights', t: 92, highlights: [{ id: 'h1', text: 'HAP packaging and wire schema 14/14 checks passed', at: 26 }, { id: 'h2', text: 'Stage weekday 09:00 rollout with monitoring', at: 64 }] },
      { kind: 'line', t: 114, n: 5, start: 96, end: 114, text: 'Agreed. Closing the sync — see everyone at tomorrow morning check-in.', source: 'speaker_1' }
    ]
  });
  return parseMeetingTapeJson(raw, 'bundled-release-sync', 'bundled', '')!;
}

// ============================================================================
// All-Day 24h Rolling Recording Buffer & Erase Last 10 Minutes
// ============================================================================

export function createRollingRecordingState(enabled: boolean = false, startedAtMs: number = 0): RollingRecordingState {
  return {
    enabled,
    startedAtMs,
    windowMs: ROLLING_WINDOW_MS,
    segments: [],
    erasedCount: 0,
    lastErasedAtMs: 0
  };
}

/**
 * Appends a rolling segment and prunes unkept segments older than the 24-hour rolling window.
 */
export function appendRollingSegment(
  state: RollingRecordingState,
  segment: RollingSegment,
  nowMs: number = Date.now()
): RollingAppendResult {
  const cutoff = nowMs - Math.max(60000, state.windowMs);
  const combined = state.segments.concat([segment]);
  const kept: RollingSegment[] = [];
  const prunedSegments: RollingSegment[] = [];
  for (const seg of combined) {
    if (!seg.kept && seg.endedAtMs < cutoff) {
      prunedSegments.push(seg);
    } else {
      kept.push(seg);
    }
  }
  return {
    state: {
      enabled: state.enabled,
      startedAtMs: state.startedAtMs || segment.startedAtMs,
      windowMs: state.windowMs,
      segments: kept,
      erasedCount: state.erasedCount,
      lastErasedAtMs: state.lastErasedAtMs
    },
    prunedSegments
  };
}

/**
 * Safely erases the trailing 10 minutes (or `eraseWindowMs`) from the rolling recording buffer:
 *   - Any segment starting at or after `cutoffMs` is removed completely.
 *   - Any segment straddling `cutoffMs` is truncated proportionally at `cutoffMs` (aligned to 2-byte PCM frames).
 */
export function eraseTrailingRollingWindow(
  state: RollingRecordingState,
  nowMs: number = Date.now(),
  eraseWindowMs: number = ROLLING_ERASE_MS
): RollingEraseResult {
  if (!Number.isFinite(nowMs)) {
    return {
      state,
      removedSegments: [],
      trimmedBytes: 0,
      erasedDurationSec: 0,
      cutoffMs: 0
    };
  }
  const safeWindowMs = Number.isFinite(eraseWindowMs) ? eraseWindowMs : ROLLING_ERASE_MS;
  const windowMs = Math.max(1000, safeWindowMs);
  const cutoffMs = nowMs - windowMs;
  const nextSegments: RollingSegment[] = [];
  const removedSegments: RollingSegment[] = [];
  let trimmedBytes = 0;
  let erasedMs = 0;

  for (const seg of state.segments) {
    if (seg.endedAtMs <= cutoffMs) {
      nextSegments.push(seg);
      continue;
    }
    if (seg.startedAtMs >= cutoffMs) {
      removedSegments.push(seg);
      trimmedBytes += Math.max(0, seg.audioBytes);
      erasedMs += Math.max(0, seg.endedAtMs - seg.startedAtMs);
      continue;
    }
    // Straddling segment: keep only the portion before cutoffMs.
    const fullSpan = Math.max(1, seg.endedAtMs - seg.startedAtMs);
    const keptSpan = Math.max(0, cutoffMs - seg.startedAtMs);
    const keepRatio = Math.max(0, Math.min(1, keptSpan / fullSpan));
    let keptBytes = Math.floor(Math.max(0, seg.audioBytes) * keepRatio);
    keptBytes -= keptBytes % 2; // Align to 16-bit PCM frame boundary
    if (keptBytes > 0 || keptSpan >= 1000) {
      const droppedBytes = Math.max(0, seg.audioBytes - keptBytes);
      trimmedBytes += droppedBytes;
      erasedMs += Math.max(0, seg.endedAtMs - cutoffMs);
      nextSegments.push({
        id: seg.id,
        index: seg.index,
        startedAtMs: seg.startedAtMs,
        endedAtMs: cutoffMs,
        audioBytes: keptBytes,
        text: seg.text,
        kept: seg.kept,
        filePath: seg.filePath
      });
    } else {
      trimmedBytes += Math.max(0, seg.audioBytes);
      erasedMs += Math.max(0, seg.endedAtMs - seg.startedAtMs);
      removedSegments.push(seg);
    }
  }

  const didErase = removedSegments.length > 0 || trimmedBytes > 0;
  return {
    state: {
      enabled: state.enabled,
      startedAtMs: state.startedAtMs,
      windowMs: state.windowMs,
      segments: nextSegments,
      erasedCount: state.erasedCount + (didErase ? 1 : 0),
      lastErasedAtMs: didErase ? nowMs : state.lastErasedAtMs
    },
    removedSegments,
    trimmedBytes,
    erasedDurationSec: Math.round(erasedMs / 1000),
    cutoffMs
  };
}

export function totalRollingDurationSec(segments: readonly RollingSegment[]): number {
  let totalMs = 0;
  for (const seg of segments) {
    totalMs += Math.max(0, seg.endedAtMs - seg.startedAtMs);
  }
  return Math.floor(totalMs / 1000);
}

export function totalRollingBytes(segments: readonly RollingSegment[]): number {
  let bytes = 0;
  for (const seg of segments) {
    bytes += Math.max(0, seg.audioBytes);
  }
  return bytes;
}
