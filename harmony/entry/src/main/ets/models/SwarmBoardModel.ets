/**
 * Hub state model for the read-only Live Swarm Board (`#34448`, `#34453`).
 */
import { HttpFailure } from '../platform/HubTransport';
import {
  isSwarmUnavailableStatus,
  mergeSwarmMessagesWithStats,
  parseAuthoritativeSwarmBoard,
  SWARM_MAX_LIMIT,
  SWARM_MAX_RETAINED_MESSAGES,
  swarmBoardPath,
  swarmBoardPresentationKey,
  type SwarmBoardTarget,
  type SwarmBoardView,
  type SwarmMessageView
} from '../core/SwarmBoard';
import type { ClientModel } from './ClientModel';

@ObservedV2
export class SwarmBoardModel {
  private static readonly MAX_CATCHUP_PAGES: number = 5;
  @Trace board: SwarmBoardView | null = null;
  @Trace loading: boolean = false;
  @Trace unavailable: boolean = false;
  @Trace forbidden: boolean = false;
  @Trace errorText: string = '';
  @Trace errorCode: string = '';
  @Trace revision: number = 0;
  consecutiveErrors: number = 0;
  recoveryFailed: boolean = false;
  private serial: number = 0;
  @Trace private inFlight: boolean = false;
  private activeTargetKey: string = '';
  private deliveredSeq: number = 0;
  private pendingDuplicateBoundarySeq: number = 0;
  private pendingDuplicateTailFallback: boolean = false;

  get hasVisibleBoard(): boolean {
    return !this.unavailable && !this.forbidden && ((this.board !== null && this.board.present) || this.errorCode !== '');
  }

  get refreshing(): boolean {
    return this.inFlight;
  }

  /** Imperative polling helper (reads private non-`@Trace` cursor fields; do not bind directly in `build()`). */
  get hasPendingCatchup(): boolean {
    return this.pendingDuplicateBoundarySeq > 0 ||
      this.pendingDuplicateTailFallback ||
      (this.board !== null && this.board.present && this.board.hasMore && this.board.latestSeq > this.deliveredSeq);
  }

  /** Cancels in-flight reads without clearing the cached board or cursor when hiding a tab. */
  detach(): void {
    this.serial += 1;
    this.loading = false;
    this.inFlight = false;
  }

  private clearErrorText(): void {
    this.errorText = '';
    this.errorCode = '';
  }

  private clearError(): void {
    this.clearErrorText();
    this.consecutiveErrors = 0;
    this.recoveryFailed = false;
  }

  reset(): void {
    this.serial += 1;
    this.inFlight = false;
    this.board = null;
    this.loading = false;
    this.unavailable = false;
    this.forbidden = false;
    this.clearError();
    this.activeTargetKey = '';
    this.deliveredSeq = 0;
    this.pendingDuplicateBoundarySeq = 0;
    this.pendingDuplicateTailFallback = false;
    this.revision += 1;
  }

  /**
   * Clears the cached board, cursor, and duplicate-recovery state, then fetches a fresh zero-cursor tail snapshot.
   * Throws on HTTP/validation failure, leaving `this.board === null`.
   */
  private async fetchFreshTailOnIdentityChange(
    model: ClientModel,
    target: SwarmBoardTarget,
    safeLimit: number,
    current: () => boolean,
    snapBeforeClear: string
  ): Promise<SwarmBoardView | null> {
    const fullPath = swarmBoardPath(target, 0, safeLimit, false);
    if (!fullPath) return null;
    // Clear the prior swarm's stale board, cursor, and duplicate-boundary state once an identity change is established.
    this.board = null;
    this.deliveredSeq = 0;
    this.pendingDuplicateBoundarySeq = 0;
    this.pendingDuplicateTailFallback = false;
    this.commitRevisionIfChanged(snapBeforeClear);
    const clearSnap = this.presentationSnapshotKey();
    const fullRes = await model.repo().call(fullPath, 'GET', undefined, '', current);
    if (!current()) return null;
    const fullBoard = parseAuthoritativeSwarmBoard(fullRes);
    if (!fullBoard) {
      throw new Error('invalid_swarm_snapshot');
    }
    if (fullBoard.present && !this.isConsistentPositiveLimitPage(fullBoard, 0, safeLimit)) {
      throw new Error('inconsistent_swarm_page');
    }
    this.board = fullBoard;
    this.deliveredSeq = fullBoard.present
      ? Math.max(fullBoard.latestSeq, this.maxMessageSeq(fullBoard.messages))
      : 0;
    this.unavailable = false;
    this.forbidden = false;
    this.clearError();
    this.commitRevisionIfChanged(clearSnap);
    return this.board;
  }

  private hasBoardIdentityChanged(prev: SwarmBoardView, next: SwarmBoardView): boolean {
    const cursorRegressed =
      next.hasLatestSeqField === true &&
      next.latestSeq < Math.max(this.deliveredSeq, prev.latestSeq);
    const prevSwarm = prev.swarmId.trim();
    const nextSwarm = next.swarmId.trim();
    const swarmPresenceChanged = (prevSwarm !== '') !== (nextSwarm !== '');
    const swarmChanged = prevSwarm !== '' && nextSwarm !== '' && nextSwarm !== prevSwarm;
    const machineChangedUnconfirmed =
      !!prev.machineId && !!next.machineId && next.machineId !== prev.machineId &&
      (prevSwarm === '' || nextSwarm === '');
    return cursorRegressed || swarmPresenceChanged || swarmChanged || machineChangedUnconfirmed;
  }

  private maxMessageSeq(messages: readonly SwarmMessageView[]): number {
    let maxSeq = 0;
    for (let i = 0; i < messages.length; i += 1) {
      if (messages[i].seq > maxSeq) maxSeq = messages[i].seq;
    }
    return maxSeq;
  }

  private isConsistentPositiveLimitPage(page: SwarmBoardView, requestSinceSeq: number, maxLimit: number): boolean {
    const rawCount = page.rawMessageCount !== undefined ? page.rawMessageCount : page.messages.length;
    if (rawCount > maxLimit) {
      return false;
    }
    let pageMin = page.rawMinMessageSeq !== undefined ? page.rawMinMessageSeq : 0;
    let pageMax = page.rawMaxMessageSeq !== undefined ? page.rawMaxMessageSeq : 0;
    if (page.rawMinMessageSeq === undefined || page.rawMaxMessageSeq === undefined) {
      for (let i = 0; i < page.messages.length; i += 1) {
        const seq = page.messages[i].seq;
        if (pageMin === 0 || seq < pageMin) pageMin = seq;
        if (seq > pageMax) pageMax = seq;
      }
    }
    const wireLatest = page.hasLatestSeqField ? page.latestSeq : 0;
    if (requestSinceSeq === 0) {
      // Tail mode (`agyswarm/swarm.go:567-585,644-662`): latestSeq is computed strictly as max(parsed.Seq),
      // and parseAuthoritativeSwarmBoard() rejects malformed messages, so limit > 0 always includes latest_seq.
      return wireLatest === 0 || pageMax === wireLatest;
    }
    // Incremental mode (`agyswarm/swarm.go:616-622`) excludes every message with seq <= since_seq.
    if (rawCount > 0 && pageMin <= requestSinceSeq) {
      return false;
    }
    // Incremental mode (`agyswarm/swarm.go:616-641`): completed pages must deliver up to latest_seq; has_more pages must advance.
    if (!page.hasMore && wireLatest > requestSinceSeq && pageMax < wireLatest) {
      return false;
    }
    if (page.hasMore && pageMax <= requestSinceSeq) {
      return false;
    }
    return true;
  }

  private captureGuard(model: ClientModel): () => boolean {
    const seq = ++this.serial;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    return (): boolean => this.serial === seq && model.owns(gen, scope);
  }

  private targetKey(model: ClientModel, target: SwarmBoardTarget): string {
    return JSON.stringify([
      model.connectionGeneration(),
      model.scope(),
      target.assistant ? 'a' : 's',
      target.mid.trim(),
      target.sid.trim()
    ]);
  }

  // SwarmBoardPanel renders unavailable, forbidden, errorCode !== '' (localized swarm_load_failed), and board — never errorText.
  private presentationSnapshotKey(): string {
    return JSON.stringify([
      this.unavailable,
      this.forbidden,
      this.errorCode,
      swarmBoardPresentationKey(this.board)
    ]);
  }

  private commitRevisionIfChanged(prevSnap: string): void {
    if (this.presentationSnapshotKey() !== prevSnap) {
      this.revision += 1;
    }
  }

  async refreshBoard(
    model: ClientModel,
    target: SwarmBoardTarget,
    incremental: boolean = false,
    limit: number = 200,
    allowDemo: boolean = false
  ): Promise<SwarmBoardView | null> {
    if (!model.connected || (model.demo && !allowDemo)) {
      this.reset();
      return null;
    }
    const nextKey = this.targetKey(model, target);
    if (nextKey !== this.activeTargetKey) {
      this.serial += 1;
      this.inFlight = false;
      this.activeTargetKey = nextKey;
      this.board = null;
      this.loading = false;
      this.unavailable = false;
      this.forbidden = false;
      this.clearError();
      this.deliveredSeq = 0;
      this.pendingDuplicateBoundarySeq = 0;
      this.pendingDuplicateTailFallback = false;
      this.revision += 1;
      incremental = false;
    }
    const safeLimit = Number.isFinite(limit) && limit >= 0
      ? Math.min(SWARM_MAX_LIMIT, Math.floor(limit))
      : 200;
    const metadataOnly = safeLimit === 0;
    // Treat a zero cursor as a fresh tail read so has_more doesn't trigger forward catch-up on tail snapshots.
    const useIncremental = incremental && this.board !== null && (this.deliveredSeq > 0 || metadataOnly);
    // pendingDuplicateBoundarySeq is cleared when !page.hasMore or pageMax > pendingDuplicateBoundarySeq,
    // so including it here cannot stall pendingDuplicateTailFallback indefinitely.
    const hasForwardBacklog = useIncremental && !metadataOnly && (
      this.pendingDuplicateBoundarySeq > 0 ||
      (this.board !== null && this.board.hasMore && this.board.latestSeq > this.deliveredSeq)
    );
    const hasPendingBoundary = useIncremental && !metadataOnly && this.pendingDuplicateBoundarySeq > 0;
    const canOverlapReplayPending = hasPendingBoundary && safeLimit >= 2 && this.pendingDuplicateBoundarySeq > 1;
    const recoverPendingTail = useIncremental && !metadataOnly && (
      (hasPendingBoundary && !canOverlapReplayPending) ||
      (this.pendingDuplicateTailFallback && !hasForwardBacklog)
    );
    const initialSinceSeq = canOverlapReplayPending
      ? this.pendingDuplicateBoundarySeq - 1
      : ((useIncremental && !recoverPendingTail) ? this.deliveredSeq : 0);
    const path = swarmBoardPath(target, initialSinceSeq, safeLimit, false);
    if (!path) {
      this.serial += 1;
      this.inFlight = false;
      this.board = null;
      this.loading = false;
      this.unavailable = false;
      this.forbidden = false;
      this.clearError();
      this.deliveredSeq = 0;
      this.pendingDuplicateBoundarySeq = 0;
      this.pendingDuplicateTailFallback = false;
      this.revision += 1;
      return null;
    }

    const current = this.captureGuard(model);
    const seq = this.serial;
    const prevSnap = this.presentationSnapshotKey();
    // Every successful apply path, target identity change, and reset() explicitly clears errorText and errorCode.
    this.inFlight = true;
    if (!useIncremental) {
      this.loading = true;
    }
    try {
      const res = await model.repo().call(path, 'GET', undefined, '', current);
      if (!current()) return null;
      const parsedPage = parseAuthoritativeSwarmBoard(res);
      if (!parsedPage) {
        throw new Error('invalid_swarm_snapshot');
      }
      let page = parsedPage;
      if (!page.present) {
        this.board = page;
        this.deliveredSeq = 0;
        this.pendingDuplicateBoundarySeq = 0;
        this.pendingDuplicateTailFallback = false;
        this.unavailable = false;
        this.forbidden = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return this.board;
      }
      const initialRawCount = page.rawMessageCount !== undefined ? page.rawMessageCount : page.messages.length;
      if (initialRawCount > safeLimit) {
        throw new Error('inconsistent_swarm_page');
      }
      if (metadataOnly && this.board) {
        const identityChanged = this.hasBoardIdentityChanged(this.board, page);
        if (identityChanged) {
          // Never mix a new swarm identity or regressed cursor with cached messages from the prior swarm.
          this.board = {
            present: page.present,
            active: page.active,
            machineId: page.machineId || this.board.machineId,
            sessionId: page.sessionId || this.board.sessionId,
            swarmId: page.swarmId,
            title: page.hasTitleField ? page.title : '',
            backend: page.backend,
            goalTitle: page.hasGoalField ? page.goalTitle : '',
            goalLine: page.hasGoalField ? page.goalLine : '',
            latestSeq: page.latestSeq,
            hasMore: page.hasMore || page.latestSeq > 0,
            truncated: page.truncated,
            threads: page.threads,
            members: page.members,
            messages: []
          };
          this.deliveredSeq = 0;
          this.pendingDuplicateBoundarySeq = 0;
          this.pendingDuplicateTailFallback = false;
          this.unavailable = false;
          this.forbidden = false;
          this.clearError();
          this.commitRevisionIfChanged(prevSnap);
          return this.board;
        }
        // Explicit limit=0 returns cursor/header metadata only; preserve cached messages and deliveredSeq,
        // while treating non-message fields as the current snapshot (`agyswarm/swarm.go:398-448`).
        this.board = {
          present: page.present,
          active: page.active,
          machineId: page.machineId || this.board.machineId,
          sessionId: page.sessionId || this.board.sessionId,
          swarmId: page.swarmId,
          title: page.title,
          backend: page.backend,
          goalTitle: page.goalTitle,
          goalLine: page.goalLine,
          latestSeq: page.hasLatestSeqField ? Math.max(this.board.latestSeq, page.latestSeq) : this.board.latestSeq,
          hasMore: page.hasMore,
          truncated: this.board.truncated || page.truncated,
          threads: page.threads,
          members: page.members,
          messages: this.board.messages
        };
        this.unavailable = false;
        this.forbidden = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return this.board;
      }
      if (recoverPendingTail && this.board) {
        if (!this.isConsistentPositiveLimitPage(page, 0, safeLimit)) {
          throw new Error('inconsistent_swarm_page');
        }
        if (this.hasBoardIdentityChanged(this.board, page)) {
          this.board = page;
          this.deliveredSeq = Math.max(page.latestSeq, this.maxMessageSeq(page.messages));
          this.pendingDuplicateBoundarySeq = 0;
          this.pendingDuplicateTailFallback = false;
          this.unavailable = false;
          this.forbidden = false;
          this.clearError();
          this.commitRevisionIfChanged(prevSnap);
          return this.board;
        }
        const retryMax = this.maxMessageSeq(page.messages);
        let minRetrySeq = Number.POSITIVE_INFINITY;
        for (let ri = 0; ri < page.messages.length; ri += 1) {
          const seq = page.messages[ri].seq;
          if (seq < minRetrySeq) {
            minRetrySeq = seq;
          }
        }
        const retryGapTruncated = page.hasMore &&
          page.messages.length > 0 &&
          minRetrySeq > this.deliveredSeq + 1;
        const retryLatest = page.hasLatestSeqField ? page.latestSeq : 0;
        const retryMerged = mergeSwarmMessagesWithStats(this.board.messages, page.messages, SWARM_MAX_RETAINED_MESSAGES);
        this.deliveredSeq = Math.max(this.deliveredSeq, retryMax, retryLatest);
        this.pendingDuplicateBoundarySeq = 0;
        this.pendingDuplicateTailFallback = false;
        this.board = {
          present: page.present,
          active: page.active,
          machineId: page.machineId || this.board.machineId,
          sessionId: page.sessionId || this.board.sessionId,
          swarmId: page.swarmId,
          title: page.title,
          backend: page.backend,
          goalTitle: page.goalTitle,
          goalLine: page.goalLine,
          latestSeq: Math.max(this.board.latestSeq, retryLatest, retryMax),
          hasMore: false,
          truncated: this.board.truncated || page.truncated || retryGapTruncated || retryMerged.evicted,
          threads: page.threads,
          members: page.members,
          messages: retryMerged.messages
        };
        this.unavailable = false;
        this.forbidden = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return this.board;
      }
      if (!useIncremental || !this.board) {
        if (!metadataOnly && !this.isConsistentPositiveLimitPage(page, 0, safeLimit)) {
          throw new Error('inconsistent_swarm_page');
        }
        this.board = page;
        this.deliveredSeq = metadataOnly ? 0 : Math.max(page.latestSeq, this.maxMessageSeq(page.messages));
        if (!metadataOnly) {
          this.pendingDuplicateBoundarySeq = 0;
          this.pendingDuplicateTailFallback = false;
        }
        this.unavailable = false;
        this.forbidden = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return this.board;
      }

      // This model always requests non-summary boards (`summary=false`), so `ReadBoard()` always includes
      // `swarm` when `mergedMeta != Zero`. Upstream `agyswarm/swarm.go:567-598,616-641` slices without prior
      // seq deduplication. For intermediate `has_more` catch-up pages with `safeLimit >= 2 && pageMax > 1 &&
      // requestSinceSeq < pageMax - 1`, advance with a bounded 1-seq overlap (`since_seq = pageMax - 1`; note
      // `safeLimit === 2` therefore progresses ~1 seq/page by design to catch split duplicates) and persist
      // `pendingDuplicateBoundarySeq` immediately so interruptions/errors/supersessions and `MAX_CATCHUP_PAGES`
      // resume cleanly from `pageMax - 1`. Deferred `pendingDuplicateTailFallback` runs only once forward
      // backlog catch-up has reached the known high-water mark so avoidable gaps are never introduced.
      let reconciledDuplicateTail = false;
      let recoveryFailed = false;
      let nextCatchupSinceSeq = initialSinceSeq;
      for (let pageIndex = 0; pageIndex < SwarmBoardModel.MAX_CATCHUP_PAGES; pageIndex += 1) {
        const loopPrevSnap = this.presentationSnapshotKey();
        const requestSinceSeq = pageIndex === 0 ? initialSinceSeq : nextCatchupSinceSeq;
        if (pageIndex > 0) {
          const catchUpPath = swarmBoardPath(target, requestSinceSeq, safeLimit, false);
          if (!catchUpPath) return null;
          const nextRes = await model.repo().call(catchUpPath, 'GET', undefined, '', current);
          if (!current()) return null;
          const nextPage = parseAuthoritativeSwarmBoard(nextRes);
          if (!nextPage) {
            throw new Error('invalid_swarm_snapshot');
          }
          page = nextPage;
          if (!page.present) {
            this.board = page;
            this.deliveredSeq = 0;
            this.pendingDuplicateBoundarySeq = 0;
            this.pendingDuplicateTailFallback = false;
            this.unavailable = false;
            this.forbidden = false;
            this.clearError();
            this.commitRevisionIfChanged(loopPrevSnap);
            return this.board;
          }
          const pageRawCount = page.rawMessageCount !== undefined ? page.rawMessageCount : page.messages.length;
          if (pageRawCount > safeLimit) {
            throw new Error('inconsistent_swarm_page');
          }
        }

        const identityChanged = this.hasBoardIdentityChanged(this.board, page);
        if (identityChanged) {
          return await this.fetchFreshTailOnIdentityChange(model, target, safeLimit, current, loopPrevSnap);
        }

        const pageMax = this.maxMessageSeq(page.messages);
        const wireLatest = page.hasLatestSeqField ? page.latestSeq : 0;
        if (!this.isConsistentPositiveLimitPage(page, requestSinceSeq, safeLimit)) {
          throw new Error('inconsistent_swarm_page');
        }
        const merged = mergeSwarmMessagesWithStats(this.board.messages, page.messages, SWARM_MAX_RETAINED_MESSAGES);
        const prevDelivered = this.deliveredSeq;
        // Advance incremental cursor only to highest delivered message when more pages remain.
        const nextDelivered = page.hasMore
          ? Math.max(prevDelivered, pageMax)
          : Math.max(prevDelivered, pageMax, wireLatest);
        this.deliveredSeq = nextDelivered;
        this.board = {
          present: page.present,
          active: page.active,
          machineId: page.machineId || this.board.machineId,
          sessionId: page.sessionId || this.board.sessionId,
          swarmId: page.swarmId,
          title: page.title,
          backend: page.backend,
          goalTitle: page.goalTitle,
          goalLine: page.goalLine,
          latestSeq: Math.max(this.board.latestSeq, wireLatest, pageMax),
          hasMore: page.hasMore,
          truncated: this.board.truncated || page.truncated || merged.evicted,
          threads: page.threads,
          members: page.members,
          messages: merged.messages
        };
        this.unavailable = false;
        this.forbidden = false;
        this.clearErrorText();
        this.commitRevisionIfChanged(loopPrevSnap);
        const detectableDuplicateBoundary = page.hasMore &&
          page.hasLatestSeqField &&
          wireLatest > 0 &&
          pageMax === wireLatest;
        if (this.pendingDuplicateBoundarySeq > 0 && !detectableDuplicateBoundary) {
          if (page.hasMore &&
            pageMax === this.pendingDuplicateBoundarySeq &&
            requestSinceSeq === this.pendingDuplicateBoundarySeq - 1) {
            // Overlap replay stayed at the known boundary while more messages remain (possible 3rd+ copy):
            // allow forward catch-up now, but keep a tail fallback for the next incremental refresh.
            this.pendingDuplicateTailFallback = true;
            this.pendingDuplicateBoundarySeq = 0;
          } else if (!page.hasMore || pageMax > this.pendingDuplicateBoundarySeq) {
            this.pendingDuplicateBoundarySeq = 0;
          }
        }
        if (detectableDuplicateBoundary && !reconciledDuplicateTail) {
          reconciledDuplicateTail = true;
          this.pendingDuplicateBoundarySeq = pageMax;
          const useOverlapReplay = safeLimit >= 2 && pageMax > 1 && requestSinceSeq !== pageMax - 1;
          const recoverySinceSeq = useOverlapReplay ? pageMax - 1 : 0;
          const recoveryPath = swarmBoardPath(target, recoverySinceSeq, safeLimit, false);
          if (!recoveryPath) {
            break;
          }
          const preTailSnap = this.presentationSnapshotKey();
          let identityChangeStarted = false;
          try {
            const tailRes = await model.repo().call(recoveryPath, 'GET', undefined, '', current);
            if (!current()) return null;
            const tailPage = parseAuthoritativeSwarmBoard(tailRes);
            if (!tailPage) {
              throw new Error('invalid_swarm_snapshot');
            }
            if (!tailPage.present) {
              this.board = tailPage;
              this.deliveredSeq = 0;
              this.pendingDuplicateBoundarySeq = 0;
              this.pendingDuplicateTailFallback = false;
              this.unavailable = false;
              this.forbidden = false;
              this.clearError();
              this.commitRevisionIfChanged(preTailSnap);
              return this.board;
            }
            if (!this.isConsistentPositiveLimitPage(tailPage, recoverySinceSeq, safeLimit)) {
              throw new Error('inconsistent_swarm_page');
            }
            if (this.hasBoardIdentityChanged(this.board, tailPage)) {
              if (useOverlapReplay) {
                identityChangeStarted = true;
                return await this.fetchFreshTailOnIdentityChange(model, target, safeLimit, current, preTailSnap);
              }
              this.board = tailPage;
              this.deliveredSeq = Math.max(tailPage.latestSeq, this.maxMessageSeq(tailPage.messages));
              this.pendingDuplicateBoundarySeq = 0;
              this.pendingDuplicateTailFallback = false;
              this.unavailable = false;
              this.forbidden = false;
              this.clearError();
              this.commitRevisionIfChanged(preTailSnap);
              return this.board;
            }
            const tailMax = this.maxMessageSeq(tailPage.messages);
            let minTailSeq = Number.POSITIVE_INFINITY;
            for (let ti = 0; ti < tailPage.messages.length; ti += 1) {
              const seq = tailPage.messages[ti].seq;
              if (seq < minTailSeq) {
                minTailSeq = seq;
              }
            }
            // Compare against `nextDelivered` (which already includes the merged incremental page),
            // not `prevDelivered`, so contiguous duplicate-boundary tails are not falsely marked truncated.
            const tailGapTruncated = !useOverlapReplay &&
              tailPage.hasMore &&
              tailPage.messages.length > 0 &&
              minTailSeq > nextDelivered + 1;
            const tailLatest = tailPage.hasLatestSeqField ? tailPage.latestSeq : 0;
            const tailMerged = mergeSwarmMessagesWithStats(this.board.messages, tailPage.messages, SWARM_MAX_RETAINED_MESSAGES);
            // Retain unresolved boundary even if newer seqs arrived (tailLatest > pageMax), because
            // overlap replay remaining entirely at pageMax may still hide a 3rd+ copy.
            const stillSameBoundaryOverflow = useOverlapReplay && tailPage.hasMore && tailMax === pageMax;
            this.deliveredSeq = tailPage.hasMore
              ? Math.max(this.deliveredSeq, tailMax)
              : Math.max(this.deliveredSeq, tailMax, tailLatest);
            if (stillSameBoundaryOverflow) {
              this.pendingDuplicateTailFallback = true;
              this.pendingDuplicateBoundarySeq = 0;
            } else {
              this.pendingDuplicateBoundarySeq = 0;
              if (!useOverlapReplay) {
                this.pendingDuplicateTailFallback = false;
              }
            }
            this.board = {
              present: tailPage.present,
              active: tailPage.active,
              machineId: tailPage.machineId || this.board.machineId,
              sessionId: tailPage.sessionId || this.board.sessionId,
              swarmId: tailPage.swarmId,
              title: tailPage.title,
              backend: tailPage.backend,
              goalTitle: tailPage.goalTitle,
              goalLine: tailPage.goalLine,
              latestSeq: Math.max(this.board.latestSeq, tailLatest, tailMax),
              hasMore: useOverlapReplay ? tailPage.hasMore : false,
              truncated: this.board.truncated || tailPage.truncated || tailGapTruncated || tailMerged.evicted,
              threads: tailPage.threads,
              members: tailPage.members,
              messages: tailMerged.messages
            };
            this.unavailable = false;
            this.forbidden = false;
            this.clearErrorText();
            this.commitRevisionIfChanged(preTailSnap);
            if (useOverlapReplay && tailPage.hasMore &&
              (tailMax > pageMax || (tailPage.hasLatestSeqField && tailLatest > pageMax))) {
              const overlapFromTail = safeLimit >= 2 && tailMax > 1 && recoverySinceSeq < tailMax - 1 && tailMax > pageMax;
              if (overlapFromTail) {
                this.pendingDuplicateBoundarySeq = tailMax;
              }
              nextCatchupSinceSeq = overlapFromTail ? tailMax - 1 : this.deliveredSeq;
              continue;
            }
            break;
          } catch (tailErr) {
            if (!current()) return null;
            if (identityChangeStarted) {
              throw tailErr instanceof Error ? tailErr : new Error(String(tailErr));
            }
            if (tailErr instanceof HttpFailure && (tailErr.status === 403 || isSwarmUnavailableStatus(tailErr.status))) {
              throw tailErr;
            }
            // Opportunistic recovery failed: retain the healthy already-merged board without permanently
            // tainting `truncated`, clear stale error banners, and retry from the boundary on next refresh.
            this.pendingDuplicateBoundarySeq = pageMax;
            if (this.board !== null) {
              this.board = {
                present: this.board.present,
                active: this.board.active,
                machineId: this.board.machineId,
                sessionId: this.board.sessionId,
                swarmId: this.board.swarmId,
                title: this.board.title,
                backend: this.board.backend,
                goalTitle: this.board.goalTitle,
                goalLine: this.board.goalLine,
                latestSeq: this.board.latestSeq,
                hasMore: true,
                truncated: this.board.truncated,
                threads: this.board.threads,
                members: this.board.members,
                messages: this.board.messages
              };
            }
            recoveryFailed = true;
            this.recoveryFailed = true;
            this.consecutiveErrors += 1;
            this.unavailable = false;
            this.forbidden = false;
            this.clearErrorText();
            this.commitRevisionIfChanged(preTailSnap);
            break;
          }
        }
        if (!page.hasMore) {
          this.pendingDuplicateBoundarySeq = 0;
          break;
        }
        const useOverlapNext = safeLimit >= 2 && pageMax > 1 && requestSinceSeq < pageMax - 1;
        if (useOverlapNext) {
          // Persist the overlap boundary immediately before dispatching the next page so an interruption
          // (error, supersession, or MAX_CATCHUP_PAGES) still resumes from pageMax - 1 on the next refresh.
          // The earlier `if (!current()) return null;` check guarantees a superseded request cannot write here.
          this.pendingDuplicateBoundarySeq = pageMax;
        } else if (safeLimit >= 2 && requestSinceSeq === pageMax - 1) {
          // Overlap page remained entirely at pageMax while more messages exist: keep tail fallback once caught up.
          this.pendingDuplicateTailFallback = true;
        }
        nextCatchupSinceSeq = useOverlapNext ? pageMax - 1 : nextDelivered;
        if (nextCatchupSinceSeq <= requestSinceSeq) {
          break;
        }
      }
      if (!recoveryFailed) {
        this.consecutiveErrors = 0;
        this.recoveryFailed = false;
      }
      return this.board;
    } catch (error) {
      if (!current()) return null;
      if (error instanceof HttpFailure && isSwarmUnavailableStatus(error.status)) {
        this.unavailable = true;
        this.forbidden = false;
        this.board = null;
        this.deliveredSeq = 0;
        this.pendingDuplicateBoundarySeq = 0;
        this.pendingDuplicateTailFallback = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return null;
      }
      if (error instanceof HttpFailure && error.status === 403) {
        this.forbidden = true;
        this.unavailable = false;
        this.board = null;
        this.deliveredSeq = 0;
        this.pendingDuplicateBoundarySeq = 0;
        this.pendingDuplicateTailFallback = false;
        this.clearError();
        this.commitRevisionIfChanged(prevSnap);
        return null;
      }
      this.unavailable = false;
      this.forbidden = false;
      if (error instanceof HttpFailure) {
        this.errorText = error.userMessage || '';
      } else {
        this.errorText = '';
      }
      this.errorCode = 'swarm_load_failed';
      this.consecutiveErrors += 1;
      this.commitRevisionIfChanged(prevSnap);
      return this.board;
    } finally {
      if (this.serial === seq) {
        this.loading = false;
        this.inFlight = false;
      }
    }
  }
}
