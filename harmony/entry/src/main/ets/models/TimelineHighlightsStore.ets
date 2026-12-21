import type { EdgeScrubMark, EdgeScrubSourceLine } from '../core/EdgeScrub';
import { buildEdgeScrubMarks } from '../core/EdgeScrub';
import {
  inputEntryId,
  MAX_INPUT_PREVIEWS,
  overlayLocalHighlights,
  parseUserInputIndex,
  parseUserInputPreviews,
  timelineHighlightsIndexPath,
  timelineHighlightsPreviewPath
} from '../core/TimelineHighlights';
import type {
  HighlightTurnItem,
  LoadedItemOverlayMeta,
  LoadedLineOverlayMeta,
  LocalInteractionOverlayEntry,
  UserInputPosition,
  UserInputRef
} from '../core/TimelineHighlights';
import type { TranscriptItem } from '../core/Domain';
import { questionEntryKey } from '../core/QuestionReads';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import type { ClientModel } from './ClientModel';
import type { StarredStore } from './StarredStore';
import { ChatMessage, Decision, Wire } from './Wire';

export interface HighlightSourceLine {
  readonly id: string;
  readonly message?: ChatMessage;
}

export interface HighlightJumpHost {
  readonly model: ClientModel;
  readonly isActive: () => boolean;
  readonly isMounted: () => boolean;
  readonly lines: readonly HighlightSourceLine[];
  scrollToLine: (lineIndex: number, lineId: string) => void;
  syncTimeline: () => void;
}

/**
 * Reactive per-conversation store for experimental `timeline_highlights`:
 * - Fetches `user_inputs=1&meta_only=1&highlights=1` and on-demand `preview=` excerpts
 * - Enforces the switch-off invariant (zero requests when `model.timelineHighlights !== true`)
 * - Computes local-first overlay turns with `StarredStore` and active pending interactions
 */
@ObservedV2
export class TimelineHighlightsStore {
  @Trace serverInputs: UserInputPosition[] = [];
  @Trace history: string = '';
  @Trace pending: boolean = false;
  @Trace previewRevision: number = 0;
  @Trace jumpingTurnId: string = '';

  private previewCache: Map<string, UserInputPosition> = new Map();
  private previewPending: Set<string> = new Set();
  private previewFailed: Set<string> = new Set();
  private fetchSeq: number = 0;
  private fetchEpoch: number = 0;
  private jumpSeq: number = 0;
  private disposed: boolean = false;
  private scopeKey: string = '';
  private lastUserRev: string = '';
  private fetchTimer: number = -1;

  dispose(): void {
    this.disposed = true;
    this.fetchEpoch++;
    this.jumpSeq++;
    if (this.jumpingTurnId) this.jumpingTurnId = '';
    if (this.fetchTimer !== -1) {
      clearTimeout(this.fetchTimer);
      this.fetchTimer = -1;
    }
    this.fetchSeq++;
  }

  reset(): void {
    this.fetchEpoch++;
    this.jumpSeq++;
    if (this.jumpingTurnId) this.jumpingTurnId = '';
    if (this.fetchTimer !== -1) {
      clearTimeout(this.fetchTimer);
      this.fetchTimer = -1;
    }
    this.fetchSeq++;
    this.scopeKey = '';
    this.lastUserRev = '';
    if (this.serverInputs.length > 0) this.serverInputs = [];
    if (this.history) this.history = '';
    if (this.pending) this.pending = false;
    if (this.previewCache.size > 0) {
      this.previewCache.clear();
      this.previewRevision++;
    }
    this.previewPending.clear();
    this.previewFailed.clear();
  }

  refresh(model: ClientModel, isActive: () => boolean, isMounted: () => boolean, soft: boolean = false): void {
    if (this.disposed || !isActive() || !model.connected || !model.isChat() || model.timelineHighlights !== true) {
      this.reset();
      return;
    }

    const machine = model.selected.machine;
    const sid = model.selected.session || model.selected.id;
    if (!machine || !sid) return;
    const key = JSON.stringify([model.scope(), model.connectionGeneration(), model.target()]);
    if (key !== this.scopeKey) {
      this.fetchEpoch++;
      this.jumpSeq++;
      if (this.jumpingTurnId) this.jumpingTurnId = '';
      if (this.fetchTimer !== -1) {
        clearTimeout(this.fetchTimer);
        this.fetchTimer = -1;
      }
      this.lastUserRev = '';
      this.scopeKey = key;
      this.serverInputs = [];
      this.history = '';
      this.pending = false;
      this.previewCache.clear();
      this.previewPending.clear();
      this.previewFailed.clear();
      this.previewRevision++;
    } else if (!soft) {
      this.previewPending.clear();
      this.previewFailed.clear();
    }

    const generation = model.connectionGeneration();
    const scope = model.scope();
    const target = model.target();
    const seq = ++this.fetchSeq;
    const reqScopeKey = this.scopeKey;
    const reqEpoch = this.fetchEpoch;
    const path = timelineHighlightsIndexPath(machine, sid);

    model.repo().call(path, 'GET', {}, '', () => model.owns(generation, scope)).then((result: Record<string, Object>) => {
      if (this.disposed || !isMounted() || !isActive() || this.scopeKey !== reqScopeKey || this.fetchEpoch !== reqEpoch ||
        !model.owns(generation, scope) || model.target() !== target || model.timelineHighlights !== true || seq !== this.fetchSeq) {
        return;
      }
      const parsed = parseUserInputIndex(result);
      if (!parsed) return;
      if (this.history && parsed.history && parsed.history !== this.history) {
        this.previewCache.clear();
        this.previewPending.clear();
        this.previewFailed.clear();
        this.previewRevision++;
      }
      this.history = parsed.history;
      this.pending = parsed.highlights_pending === true;
      this.serverInputs = parsed.inputs;
    }).catch(() => {});
  }

  onActivityChanged(model: ClientModel, isActive: () => boolean, isMounted: () => boolean): void {
    if (this.disposed || !isActive() || model.timelineHighlights !== true || !model.isChat()) return;
    const userMsg = model.messages.slice().reverse().find((m: ChatMessage) => m.role === 'user');
    const ixIds = model.pendingDecisions.map((d: Decision) => d.id + ':' + d.status).join(',');
    const rev = (userMsg ? (userMsg.itemId || userMsg.id) : '') + '|' + ixIds;
    if (rev === this.lastUserRev) return;
    this.lastUserRev = rev;
    if (this.fetchTimer !== -1) clearTimeout(this.fetchTimer);
    this.fetchTimer = setTimeout(() => {
      this.fetchTimer = -1;
      if (!this.disposed && isMounted() && isActive() && model.timelineHighlights === true) {
        this.refresh(model, isActive, isMounted, true);
      }
    }, 250);
  }

  requestPreviewFor(model: ClientModel, isActive: () => boolean, isMounted: () => boolean, itemId: string, seq: number): void {
    if (this.disposed || !isActive() || !model.connected || !model.isChat() || model.timelineHighlights !== true) return;
    if (!itemId || seq <= 0) return;
    if (this.previewCache.has(itemId) || this.previewPending.has(itemId) || this.previewFailed.has(itemId)) {
      return;
    }
    const machine = model.selected.machine;
    const sid = model.selected.session || model.selected.id;
    if (!machine || !sid) return;

    const indexAt = this.serverInputs.findIndex((pos: UserInputPosition) => pos.id === itemId);
    const positions: UserInputRef[] = [];
    if (indexAt >= 0) {
      const start = Math.max(0, indexAt - 4);
      const end = Math.min(this.serverInputs.length, indexAt + 5);
      for (let i = start; i < end && positions.length < MAX_INPUT_PREVIEWS; i++) {
        const cand = this.serverInputs[i];
        if (!this.previewCache.has(cand.id) && !this.previewPending.has(cand.id)) {
          positions.push({ id: cand.id, seq: cand.seq });
        }
      }
    } else {
      positions.push({ id: itemId, seq: seq });
    }
    if (positions.length === 0) return;

    for (const pos of positions) this.previewPending.add(pos.id);
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const target = model.target();
    const expectedHistory = this.history;
    const reqScopeKey = this.scopeKey;
    const reqEpoch = this.fetchEpoch;
    const path = timelineHighlightsPreviewPath(machine, sid, positions, expectedHistory);

    const sameScope = (): boolean => !this.disposed && this.scopeKey === reqScopeKey && this.fetchEpoch === reqEpoch &&
      model.owns(generation, scope) && model.target() === target;

    model.repo().call(path, 'GET', {}, '', () => model.owns(generation, scope)).then((result: Record<string, Object>) => {
      if (!sameScope() || !isMounted() || !isActive() || model.timelineHighlights !== true) {
        return;
      }
      const parsed = parseUserInputPreviews(result);
      if (!parsed) {
        for (const pos of positions) this.previewFailed.add(pos.id);
        return;
      }
      if (expectedHistory && parsed.history && parsed.history !== expectedHistory) {
        this.refresh(model, isActive, isMounted, true);
        return;
      }
      for (const item of parsed.inputs) {
        this.previewCache.set(item.id, item);
      }
      this.previewRevision++;
    }).catch(() => {
      if (!sameScope()) return;
      for (const pos of positions) this.previewFailed.add(pos.id);
    }).finally(() => {
      if (!sameScope()) return;
      for (const pos of positions) this.previewPending.delete(pos.id);
    });
  }

  private lineAnswerExcerpt(lines: readonly HighlightSourceLine[], userLineIndex: number): string {
    for (let i = userLineIndex + 1; i < lines.length; i++) {
      const msg = lines[i].message;
      if (!msg) continue;
      if (msg.role === 'user') break;
      if (msg.role === 'assistant' && !msg.narration && msg.text.trim()) {
        const cleaned = msg.text.replace(/\s+/g, ' ').trim();
        return cleaned.length > 140 ? cleaned.slice(0, 139) + '…' : cleaned;
      }
    }
    return '';
  }

  private lineChangedFilesCount(lines: readonly HighlightSourceLine[], userLineIndex: number): number {
    let count = 0;
    for (let i = userLineIndex + 1; i < lines.length; i++) {
      const msg = lines[i].message;
      if (!msg) continue;
      if (msg.role === 'user') break;
      if (msg.turnChanges && msg.turnChanges.files.length > 0) {
        count += msg.turnChanges.files.length;
      }
    }
    return count;
  }

  buildHighlightTurns(
    model: ClientModel,
    starred: StarredStore,
    lines: readonly HighlightSourceLine[]
  ): HighlightTurnItem[] {
    if (model.timelineHighlights !== true) return [];
    const _previewRev = this.previewRevision;
    const _starIdxRev = starred.indexRevision;
    const _starPendRev = starred.pendingRevision;

    const lineByEntry = new Map<string, number>();
    const loadedLineMeta: LoadedLineOverlayMeta[] = [];
    for (let i = 0; i < lines.length; i++) {
      const msg = lines[i].message;
      if (!msg) continue;
      const itemIds: string[] = [];
      if (msg.itemId) {
        itemIds.push(msg.itemId);
        lineByEntry.set(inputEntryId(msg.itemId), i);
      }
      if (msg.id) {
        itemIds.push(msg.id);
        if (!lineByEntry.has(inputEntryId(msg.id))) lineByEntry.set(inputEntryId(msg.id), i);
      }
      if (msg.work && msg.work.events) {
        for (const ev of msg.work.events) {
          if (ev.id) itemIds.push(ev.id);
        }
      }
      loadedLineMeta.push({ lineId: lines[i].id, itemIds: itemIds });
    }

    const transcript = model.transcriptItems();
    const seqByItemId = new Map<string, number>();
    const itemOverlayMeta: LoadedItemOverlayMeta[] = [];
    for (const it of transcript as readonly TranscriptItem[]) {
      if (it.id && it.seq > 0) seqByItemId.set(inputEntryId(it.id), it.seq);
      const fp = typeof it['source_fingerprint'] === 'string' ? it['source_fingerprint'] as string : undefined;
      itemOverlayMeta.push({
        id: it.id,
        seq: it.seq,
        tool_use_id: it.tool_use_id || it.toolUseId,
        source_fingerprint: fp
      });
    }

    let baseTurns: HighlightTurnItem[] = [];
    if (this.serverInputs.length > 0) {
      baseTurns = this.serverInputs.map((pos: UserInputPosition, idx: number): HighlightTurnItem => {
        const entry = inputEntryId(pos.id);
        const lineIdx = lineByEntry.get(entry) ?? -1;
        const line = lineIdx >= 0 ? lines[lineIdx] : undefined;
        const msg = line?.message;
        const cached = this.previewCache.get(pos.id);
        const rawPreview = (msg?.text || cached?.preview || pos.preview || '').replace(/\s+/g, ' ').trim();
        const preview = rawPreview.length > 96 ? rawPreview.slice(0, 95) + '…' : rawPreview;
        const answer = (lineIdx >= 0 ? this.lineAnswerExcerpt(lines, lineIdx) : '') || cached?.answer || pos.answer || '';
        const changedFiles = (lineIdx >= 0 ? this.lineChangedFilesCount(lines, lineIdx) : 0) || pos.changed_files || 0;
        const attachments = pos.attachments ?? cached?.attachments ??
          (msg ? (msg.imagePaths.length + (msg.imageId ? 1 : 0) + msg.localImageCount) : 0);
        const needsLoad = lineIdx < 0 && !preview && !answer && !attachments;
        return {
          id: pos.id,
          seq: pos.seq,
          ordinal: idx + 1,
          lineId: line?.id,
          lineIndex: lineIdx,
          preview: preview,
          answer: answer || undefined,
          attachments: attachments > 0 ? attachments : undefined,
          marks: pos.marks,
          origin: pos.origin,
          changedFiles: changedFiles > 0 ? changedFiles : undefined,
          loadPreview: needsLoad
        };
      });
    } else {
      const sources: EdgeScrubSourceLine[] = [];
      for (let i = 0; i < lines.length; i++) {
        const msg = lines[i].message;
        if (!msg) continue;
        sources.push({
          id: lines[i].id,
          role: msg.role,
          text: msg.text,
          hasImages: msg.imagePaths.length > 0 || !!msg.imageId || msg.localImageCount > 0
        });
      }
      const fallbackMarks = buildEdgeScrubMarks(sources);
      baseTurns = fallbackMarks.map((mark: EdgeScrubMark): HighlightTurnItem => {
        const line = mark.lineIndex >= 0 && mark.lineIndex < lines.length ? lines[mark.lineIndex] : undefined;
        const msg = line?.message;
        const itemId = msg?.itemId || msg?.id || mark.id;
        const seq = seqByItemId.get(inputEntryId(itemId)) ?? mark.ordinal;
        const answer = mark.lineIndex >= 0 ? this.lineAnswerExcerpt(lines, mark.lineIndex) : '';
        const changedFiles = mark.lineIndex >= 0 ? this.lineChangedFilesCount(lines, mark.lineIndex) : 0;
        return {
          id: itemId,
          seq: seq,
          ordinal: mark.ordinal,
          lineId: mark.id,
          lineIndex: mark.lineIndex,
          preview: mark.text,
          answer: answer || undefined,
          changedFiles: changedFiles > 0 ? changedFiles : undefined
        };
      });
    }

    const machine = model.selected.machine;
    const sid = model.selected.session || model.selected.id;
    const starredEntries = machine && sid
      ? starred.sessionStarOverlayEntries(model, machine, sid)
      : [];
    const interactions: LocalInteractionOverlayEntry[] = [];
    for (const dec of model.pendingDecisions) {
      if (dec.status && dec.status !== 'open' && dec.status !== 'pending') continue;
      const rawObj = Wire.parse(dec.raw);
      const inner = Wire.object(rawObj, 'interaction');
      interactions.push({
        machine_id: dec.machine || Wire.text(rawObj, 'machine_id', Wire.text(inner, 'machine_id')),
        session_id: dec.session || Wire.text(rawObj, 'session_id', Wire.text(inner, 'session_id')),
        kind: dec.kind,
        tool_use_id: Wire.text(rawObj, 'tool_use_id', Wire.text(inner, 'tool_use_id')) || undefined,
        folded_under: Wire.text(rawObj, 'folded_under', Wire.text(inner, 'folded_under')) || undefined,
        folded_side: Wire.text(rawObj, 'folded_side', Wire.text(inner, 'folded_side')) || undefined,
        delegating: Wire.bool(rawObj, 'delegating', Wire.bool(inner, 'delegating', false)),
        mirror_of: Wire.text(rawObj, 'mirror_of', Wire.text(inner, 'mirror_of')) || undefined,
        decision_scope: Wire.text(Wire.object(inner, 'tool_input'), 'decision_scope') || undefined,
        tool_name: Wire.text(rawObj, 'tool_name', Wire.text(inner, 'tool_name')) || undefined
      });
    }

    return overlayLocalHighlights(
      baseTurns,
      loadedLineMeta,
      itemOverlayMeta,
      machine,
      sid,
      starredEntries,
      interactions
    );
  }

  toEdgeScrubMarks(turns: readonly HighlightTurnItem[]): EdgeScrubMark[] {
    return turns.map((turn: HighlightTurnItem): EdgeScrubMark => {
      const label = turn.preview ||
        (turn.attachments ? tr('important_turns_attachments').replace('{count}', String(turn.attachments)) : '') ||
        tr('important_turns_turn').replace('{index}', String(turn.ordinal));
      return {
        id: turn.lineId || turn.id,
        lineIndex: turn.lineIndex ?? -1,
        ordinal: turn.ordinal,
        text: label,
        preview: `${turn.ordinal}. ${label}`,
        itemId: turn.id,
        seq: turn.seq,
        marks: turn.marks,
        origin: turn.origin,
        answerExcerpt: turn.answer,
        changedFiles: turn.changedFiles,
        attachments: turn.attachments,
        loadPreview: turn.loadPreview
      };
    });
  }

  private findTurnLineIndex(lines: readonly HighlightSourceLine[], itemId: string): number {
    if (!itemId) return -1;
    const entry = inputEntryId(itemId);
    for (let i = 0; i < lines.length; i++) {
      const msg = lines[i].message;
      if (!msg) continue;
      const msgId = msg.itemId || msg.id;
      if (msgId === itemId || (msgId && inputEntryId(msgId) === entry) || lines[i].id === itemId) return i;
    }
    return -1;
  }

  private markQuestionRead(model: ClientModel, line: HighlightSourceLine | undefined): void {
    const rawKey = line?.message?.itemId || line?.message?.id || '';
    const qKey = rawKey ? questionEntryKey(rawKey) : '';
    if (qKey && model.isChat()) void model.markQuestionAnswersRead([qKey], model.selected);
  }

  async jumpToTurn(host: HighlightJumpHost, itemId: string, lineIndexHint: number, seqHint: number = 0): Promise<void> {
    Haptics.tap();
    const jumpSeq = ++this.jumpSeq;
    if (lineIndexHint >= 0 && lineIndexHint < host.lines.length) {
      if (this.jumpingTurnId) this.jumpingTurnId = '';
      const line = host.lines[lineIndexHint];
      host.scrollToLine(lineIndexHint, line.id);
      this.markQuestionRead(host.model, line);
      return;
    }
    const owner = host.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const target = owner.target();
    this.jumpingTurnId = itemId;
    const stillCurrent = (): boolean => !this.disposed && this.jumpSeq === jumpSeq && host.isMounted() && host.isActive() &&
      host.model === owner && owner.owns(generation, scope) && owner.target() === target && owner.timelineHighlights === true;
    try {
      for (let page = 0; page < 25; page++) {
        if (!stillCurrent()) return;
        const foundIdx = this.findTurnLineIndex(host.lines, itemId);
        if (foundIdx >= 0) {
          const line = host.lines[foundIdx];
          host.scrollToLine(foundIdx, line.id);
          this.markQuestionRead(owner, line);
          return;
        }
        if (!owner.hasMoreMessages || !owner.connected || (seqHint > 0 && owner.oldestTranscriptSeq > 0 && owner.oldestTranscriptSeq <= seqHint)) break;
        if (!await owner.loadOlder()) break;
        if (!stillCurrent()) return;
        host.syncTimeline();
      }
    } finally {
      if (this.jumpSeq === jumpSeq && this.jumpingTurnId === itemId) this.jumpingTurnId = '';
    }
  }
}
