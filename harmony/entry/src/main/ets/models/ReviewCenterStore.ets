import { util } from '@kit.ArkTS';
import {
  MAX_REVIEW_ASSETS,
  MAX_REVIEW_ASSET_BYTES,
  MAX_REVIEW_BODY_BYTES,
  MAX_REVIEW_DIRECT_HTTP_BYTES,
  MAX_REVIEW_TOTAL_ASSET_BYTES,
  REVIEW_OWNER_READ_BUDGET_BYTES,
  REVIEW_OWNER_READ_TRANSFER_MS,
  appendBundleComment,
  applyOptimisticCommentResolution,
  buildReviewCreatePayload,
  buildReviewInviteCreatePayload,
  buildReviewPatchPayload,
  buildReviewReplyPayload,
  buildReviewResolutionPayload,
  canSubmitReviewCreate,
  classifyReviewError,
  compareReviewStamp,
  encodeBytesToBase64,
  encodeUtf8ToBytes,
  extractLocalReviewAssetRefs,
  isReviewDigestNotification,
  parseReviewCommentEvent,
  parseReviewCreateResponse,
  parseReviewDetailResponse,
  parseReviewDigestResponse,
  parseReviewExternalComment,
  parseReviewInviteSummary,
  parseReviewListResponse,
  parseReviewSnapshotSummary,
  reconcileBundleResolution,
  reconcileReviewListSeen,
  reconcileReviewSummary,
  replaceSummaryInList,
  resolveAllowedReviewAssetMime,
  resolveLocalReviewAssetPath,
  resolveReviewPublicUrl,
  isReviewReceiptTime,
  reviewShareCommentsPath,
  reviewShareDigestPath,
  reviewShareInvitePath,
  reviewShareInvitesPath,
  reviewSharePath,
  reviewShareResolutionPath,
  reviewShareSeenPath,
  reviewSharesListPath,
  sanitizeReviewDisplayName,
  sumUnreadReviewComments,
  utf8ByteLength,
  validateReviewPasscode,
  withBundleInvites,
  withBundleReview
} from '../core/ReviewShares';
import type {
  ReviewCommentResolutionStatus,
  ReviewCommentVisibility,
  ReviewCreateResult,
  ReviewDetailBundle,
  ReviewDigestResult,
  ReviewExternalComment,
  ReviewInviteSummary,
  ReviewListFilter,
  ReviewShareDraft,
  ReviewSnapshotSummary
} from '../core/ReviewShares';
import { HttpFailure } from '../platform/HubTransport';
import type { BinaryReadOptions } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { segment } from './HubRepository';
import type { HubRepository } from './HubRepository';
import { Wire } from './Wire';

interface ReviewAssetUploadItem {
  readonly original_ref: string;
  readonly filename: string;
  readonly mime_type: string;
  readonly data_base64: string;
}

function isUnsupportedStatus(error: Object | undefined | null): boolean {
  if (!error || typeof error !== 'object') return false;
  const rec = error as Record<string, Object>;
  const status = typeof rec['status'] === 'number' ? rec['status'] as number : 0;
  return status === 404 || status === 405 || status === 501;
}

function asArray(value: Object | undefined | null): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

// Go omits an empty resolution note; a JSON null or non-string is not an empty note.
function matchesOptionalText(record: Record<string, Object>, key: string, text: string): boolean {
  return record[key] === text || (text === '' && record[key] === undefined);
}

@ObservedV2
export class ReviewCenterStore {
  @Trace reviews: ReviewSnapshotSummary[] = [];
  @Trace selectedId: string = '';
  @Trace detail: ReviewDetailBundle | undefined = undefined;
  @Trace unreadTotal: number = 0;
  @Trace loadingList: boolean = false;
  @Trace loadingDetail: boolean = false;
  @Trace mutating: boolean = false;
  @Trace savingSettingsId: string = '';
  @Trace digestBusy: boolean = false;
  @Trace unsupported: boolean = false;
  @Trace listError: string = '';
  @Trace detailError: string = '';
  @Trace mutationError: string = '';
  @Trace filter: ReviewListFilter = 'all';
  @Trace query: string = '';
  @Trace lastCreatedPublicUrl: string = '';
  @Trace lastCreatedSnapshotId: string = '';
  @Trace lastCreatedPasscode: string = '';
  @Trace lastDigest: ReviewDigestResult | undefined = undefined;
  @Trace urlRevision: number = 0;

  private knownUrlsById: Map<string, string> = new Map<string, string>();
  private retainers: Set<string> = new Set<string>();
  private nextLeaseId: number = 1;
  private boundModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundHub: string = '';
  private boundGeneration: number = -1;
  private boundPairing: number = -1;
  private boundDemo: boolean = false;
  private boundConnected: boolean = false;
  private scopeEpoch: number = 0;
  private listSeq: number = 0;
  private detailSeq: number = 0;
  @Trace private detailView: number = 0;
  private cancelDownload: (() => void) | undefined = undefined;
  private detailMutationVersion: number = 0;
  // A list summary can advance while the visible comment bundle is still downloading.
  private loadedCommentCount: number = 0;
  private detailPage: (() => void) | undefined = undefined;
  private stopObservingEvents: (() => void) | undefined = undefined;

  /**
   * Acquires a component-scoped store lease so multiple views sharing `reviewCenterStore`
   * do not clobber each other on unmount, while the final unmount cleanly tears down observers.
   */
  attach(model: ClientModel, ownsDetail: boolean = false): () => void {
    const lease = 'w43a-' + String(this.nextLeaseId++);
    this.retainers.add(lease);
    this.configure(model);
    let released = false;
    const release = (): void => {
      if (released) return;
      released = true;
      this.retainers.delete(lease);
      if (this.detailPage === release) {
        this.closeShare();
        this.detailPage = undefined;
      }
      if (this.retainers.size === 0) {
        this.dispose();
      }
    };
    if (ownsDetail) {
      this.closeShare();
      this.detailPage = release;
    }
    return release;
  }

  ownsDetailPage(release: (() => void) | undefined): boolean {
    return !!release && this.detailPage === release;
  }

  get selectedVisit(): number { return this.detailView; }

  // A failed read can be retried before a bundle exists. A new visit to the same ID is not the old one.
  captureSelectedVisit(id: string, model: ClientModel): () => boolean {
    const epoch = this.scopeEpoch, view = this.detailView, generation = this.boundGeneration, scope = this.boundScope;
    return (): boolean => !!id && view === this.detailView && this.selectedId === id &&
      this.isScopeCurrent(model, generation, scope, epoch);
  }

  captureDetailVisit(id: string, model: ClientModel): () => boolean {
    const current = this.captureSelectedVisit(id, model);
    return (): boolean => current() && this.detail?.review.id === id;
  }

  configure(model: ClientModel): void {
    const scope = model.scope();
    const hub = model.profile.id;
    const generation = model.connectionGeneration();
    const pairing = model.pairingRevision();
    const demo = model.demo;
    const connected = model.connected;

    if (!hub) {
      this.reset(model);
      return;
    }

    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      hub !== this.boundHub ||
      generation !== this.boundGeneration || pairing !== this.boundPairing ||
      demo !== this.boundDemo;

    if (identityChanged) {
      this.detachObserver();
      this.scopeEpoch++;
      this.listSeq++;
      this.retireDetailRead();
      this.detailMutationVersion++;
      this.boundModel = model;
      this.boundScope = scope;
      this.boundHub = hub;
      this.boundGeneration = generation;
      this.boundPairing = pairing;
      this.boundDemo = demo;
      this.boundConnected = connected;
      this.reviews = [];
      this.selectedId = '';
      this.detail = undefined;
      this.unreadTotal = 0;
      this.loadingList = false;
      this.loadingDetail = false;
      this.mutating = false;
      this.savingSettingsId = '';
      this.digestBusy = false;
      this.unsupported = false;
      this.listError = '';
      this.detailError = '';
      this.mutationError = '';
      this.lastCreatedPublicUrl = '';
      this.lastCreatedSnapshotId = '';
      this.lastCreatedPasscode = '';
      this.lastDigest = undefined;
      this.knownUrlsById.clear();
      this.urlRevision++;
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleEvent(model, payload, type);
      });
      if (connected && !demo) {
        void this.refreshList(model);
      }
      return;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      if (connected && !demo) {
        void this.refreshList(model);
      }
    }
  }

  reset(model?: ClientModel): void {
    if (model && this.boundModel && model !== this.boundModel) return;
    this.detachObserver();
    this.scopeEpoch++;
    this.listSeq++;
    this.retireDetailRead();
    this.detailMutationVersion++;
    this.boundModel = undefined;
    this.boundScope = '';
    this.boundHub = '';
    this.boundGeneration = -1;
    this.boundPairing = -1;
    this.boundDemo = false;
    this.boundConnected = false;
    this.reviews = [];
    this.selectedId = '';
    this.detail = undefined;
    this.unreadTotal = 0;
    this.loadingList = false;
    this.loadingDetail = false;
    this.mutating = false;
    this.savingSettingsId = '';
    this.digestBusy = false;
    this.unsupported = false;
    this.listError = '';
    this.detailError = '';
    this.mutationError = '';
    this.lastCreatedPublicUrl = '';
    this.lastCreatedSnapshotId = '';
    this.lastCreatedPasscode = '';
    this.lastDigest = undefined;
    this.knownUrlsById.clear();
    this.urlRevision++;
  }

  dispose(model?: ClientModel): void {
    if (model && this.boundModel && model !== this.boundModel) return;
    this.retainers.clear();
    this.reset(model);
    this.detailPage = undefined;
  }

  private retireDetailRead(): number {
    const seq = ++this.detailSeq;
    const cancel = this.cancelDownload;
    this.cancelDownload = undefined;
    cancel?.();
    return seq;
  }

  closeShare(): void {
    this.detailView++;
    this.retireDetailRead();
    this.detailMutationVersion++;
    this.selectedId = '';
    this.detail = undefined;
    this.loadingDetail = false;
    this.detailError = '';
    this.mutationError = '';
  }

  private detachObserver(): void {
    if (this.stopObservingEvents) {
      try {
        this.stopObservingEvents();
      } catch (_) {}
      this.stopObservingEvents = undefined;
    }
  }

  private resolveModel(explicit?: ClientModel): ClientModel | undefined {
    if (explicit) {
      const changed =
        this.boundModel !== explicit ||
        this.boundScope !== explicit.scope() ||
        this.boundHub !== explicit.profile.id ||
        this.boundGeneration !== explicit.connectionGeneration() || this.boundPairing !== explicit.pairingRevision() ||
        this.boundDemo !== explicit.demo ||
        this.boundConnected !== explicit.connected;
      if (changed) this.configure(explicit);
      return explicit;
    }
    if (this.boundModel) {
      const m = this.boundModel;
      if (
        this.boundScope !== m.scope() ||
        this.boundHub !== m.profile.id ||
        this.boundGeneration !== m.connectionGeneration() || this.boundPairing !== m.pairingRevision() ||
        this.boundDemo !== m.demo ||
        this.boundConnected !== m.connected
      ) {
        this.configure(m);
      }
    }
    return this.boundModel;
  }

  private isScopeCurrent(model: ClientModel, generation: number, scope: string, epoch: number): boolean {
    if (epoch !== this.scopeEpoch) return false;
    if (this.boundModel !== model) return false;
    return this.boundPairing === model.pairingRevision() && this.boundDemo === model.demo && model.owns(generation, scope);
  }

  private handleEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel || model.demo) return;
    if (!model.owns(this.boundGeneration, this.boundScope)) return;
    if (type === 'hello') {
      Promise.resolve().then(() => {
        if (model === this.boundModel && model.owns(this.boundGeneration, this.boundScope) && model.connected && !model.demo) {
          void this.refreshList(model);
        }
      });
      return;
    }
    const signal = isReviewDigestNotification(type, payload);
    if (!signal.shouldRefresh) return;
    void this.refreshList(model);
    if (signal.snapshotId && this.selectedId === signal.snapshotId) {
      void this.openShare(signal.snapshotId, model);
    }
  }

  private ownerActorName(model: ClientModel, overrideName?: string): string {
    const cleanOverride = overrideName ? sanitizeReviewDisplayName(overrideName) : '';
    if (cleanOverride) return cleanOverride;
    const fromProfile = sanitizeReviewDisplayName(model.profile.name);
    return fromProfile || 'Owner';
  }

  baseOrigin(explicit?: ClientModel): string {
    const model = explicit || this.boundModel;
    if (!model) return '';
    const candidate = model.activeRouteUrl() || model.profile.baseUrl || '';
    return candidate.trim().replace(/\/+$/, '');
  }

  knownPublicUrl(snapshotId: string): string {
    const revision = this.urlRevision;
    void revision;
    return this.knownUrlsById.get(snapshotId.trim()) || '';
  }

  rememberPublicUrl(snapshotId: string, rawUrl: string): string {
    const id = snapshotId.trim();
    if (!id) return '';
    const resolved = resolveReviewPublicUrl(this.baseOrigin(), rawUrl);
    if (resolved) {
      this.knownUrlsById.set(id, resolved);
      this.urlRevision++;
    }
    return resolved;
  }

  clearLastCreated(): void {
    this.lastCreatedPublicUrl = '';
    this.lastCreatedSnapshotId = '';
    this.lastCreatedPasscode = '';
    this.mutationError = '';
  }

  private setSummaryList(next: ReviewSnapshotSummary[]): void {
    this.reviews = next;
    this.unreadTotal = sumUnreadReviewComments(next);
  }

  private async requestJson(
    repo: HubRepository,
    path: string,
    method: string,
    body: Record<string, Object>,
    admit: () => boolean
  ): Promise<Record<string, Object>> {
    if (!admit()) throw new HttpFailure(0, 'request_updated', false);
    if (method === 'GET') {
      return await repo.call(path, 'GET', {}, '', admit);
    }
    const repoObj = repo as Object as Record<string, Object>;
    if (typeof repoObj['requestDirect'] === 'function') {
      return await repo.requestDirect(path, method, body);
    }
    return await repo.call(path, method, body, '', admit);
  }

  async refreshList(explicit?: ClientModel): Promise<void> {
    const model = this.resolveModel(explicit);
    if (!model || !model.profile.id) return;
    if (model.demo) {
      this.unsupported = true;
      this.listError = '';
      this.setSummaryList([]);
      return;
    }
    if (!model.connected) {
      this.listError = 'review_share_error_offline';
      return;
    }
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const seq = ++this.listSeq;
    const atRequest = this.reviews;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch) && seq === this.listSeq;
    this.loadingList = true;
    this.listError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharesListPath(), 'GET', {}, admit);
      if (!admit()) return;
      this.unsupported = false;
      this.setSummaryList(reconcileReviewListSeen(this.reviews, parseReviewListResponse(raw), atRequest));
    } catch (error) {
      if (!this.isScopeCurrent(model, generation, scope, epoch) || seq !== this.listSeq) return;
      if (isUnsupportedStatus(error as Object)) {
        this.unsupported = true;
        this.listError = '';
        this.setSummaryList([]);
      } else {
        this.listError = classifyReviewError(error as Object);
      }
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch) && seq === this.listSeq) {
        this.loadingList = false;
      }
    }
  }

  async openShare(id: string, explicit?: ClientModel): Promise<ReviewDetailBundle | undefined> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || !model.profile.id) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const seq = this.retireDetailRead();
    const version = this.detailMutationVersion;
    const atRequest = this.reviews.find((row: ReviewSnapshotSummary) => row.id === cleanId);
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch) &&
      seq === this.detailSeq && version === this.detailMutationVersion;

    if (this.selectedId !== cleanId) this.detailView++;
    if (this.detail && this.detail.review.id !== cleanId) {
      this.detail = undefined;
    }
    this.selectedId = cleanId;
    this.loadingDetail = true;
    this.detailError = '';
    this.mutationError = '';
    try {
      const repo = model.repo();
      const readOptions: BinaryReadOptions = {
        transferMs: REVIEW_OWNER_READ_TRANSFER_MS,
        bindCancel: (cancel: () => void): void => {
          if (this.detailSeq !== seq || !this.isScopeCurrent(model, generation, scope, epoch)) cancel();
          else this.cancelDownload = cancel;
        }
      };
      const response = await repo.transport.requestBytes(reviewSharePath(cleanId), 'GET', undefined,
        'application/json', '', undefined, REVIEW_OWNER_READ_BUDGET_BYTES, readOptions);
      if (!admit()) return undefined;
      if (response.data.byteLength > REVIEW_OWNER_READ_BUDGET_BYTES) throw new HttpFailure(0, 'response_too_large');
      const text = util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(new Uint8Array(response.data));
      const raw = Wire.record(JSON.parse(text) as Object), reviewRecord = asRecord(raw['review']);
      if (Wire.text(reviewRecord, 'id') !== cleanId || typeof reviewRecord['markdown'] !== 'string') throw new HttpFailure(0, 'response_invalid');
      const bundle = parseReviewDetailResponse(raw);
      const current = this.reviews.find((row: ReviewSnapshotSummary) => row.id === cleanId);
      const mergedReview = current ? reconcileReviewSummary(current, bundle.review, current !== atRequest) : bundle.review;
      this.loadedCommentCount = bundle.review.comment_count;
      this.detail = mergedReview === bundle.review ? bundle : withBundleReview(bundle, mergedReview);
      this.setSummaryList(replaceSummaryInList(this.reviews, mergedReview));
      return this.detail;
    } catch (error) {
      if (!admit()) return undefined;
      this.detailError = classifyReviewError(error as Object);
      if (this.detailError === 'response_too_large' || this.detailError === 'review_share_error_forbidden' ||
          this.detailError === 'review_share_error_not_found' || this.detailError === 'review_share_error_unavailable') {
        this.detail = undefined;
      }
      return undefined;
    } finally {
      if (seq === this.detailSeq) {
        this.cancelDownload = undefined;
        if (this.isScopeCurrent(model, generation, scope, epoch)) this.loadingDetail = false;
      }
    }
  }

  // The Hub advances its watermark to POST time, including comments outside the last GET.
  // Only an explicit action on this share may mark all its comments as read.
  async markAllCommentsRead(id: string, explicit?: ClientModel): Promise<boolean> {
    const model = this.boundModel;
    if (!model || (explicit && explicit !== model) || this.mutating || model.demo || !id ||
        this.selectedId !== id || this.detail?.review.id !== id) return false;
    const epoch = this.scopeEpoch, generation = this.boundGeneration, scope = this.boundScope;
    const ownerCurrent = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);
    if (!ownerCurrent()) return false;
    const latest = this.reviews.find((row: ReviewSnapshotSummary) => row.id === id);
    if (Math.max(latest?.comment_count || 0, this.detail.review.comment_count) > this.loadedCommentCount) {
      // The existing endpoint marks through POST time. Never send it for a known stale view.
      const refreshed = await this.openShare(id, model);
      if (refreshed && ownerCurrent() && this.detail === refreshed) this.mutationError = 'w44c_review_new_comments';
      return false;
    }
    const seq = this.detailSeq, version = ++this.detailMutationVersion;
    const detailCurrent = (): boolean => ownerCurrent() && this.detailSeq === seq && this.detailMutationVersion === version;
    this.mutating = true;
    this.mutationError = '';
    try {
      const raw = await this.requestJson(model.repo(), reviewShareSeenPath(id), 'POST', {}, detailCurrent);
      if (!ownerCurrent()) return false;
      const rec = asRecord(raw['review']);
      const unread = rec['unread_comment_count'];
      if (Wire.text(rec, 'id') !== id || !isReviewReceiptTime(Wire.text(rec, 'owner_seen_at')) ||
          typeof unread !== 'number' || !Number.isSafeInteger(unread) || unread < 0) {
        throw new HttpFailure(0, 'review_receipt_unknown');
      }
      const updated = parseReviewSnapshotSummary(rec);
      if (this.reviews.some((row: ReviewSnapshotSummary) => row.id === id)) {
        this.setSummaryList(replaceSummaryInList(this.reviews, updated));
      }
      if (detailCurrent() && this.detail?.review.id === id) {
        this.detail = withBundleReview(this.detail, reconcileReviewSummary(this.detail.review, updated));
      }
      return true;
    } catch (error) {
      if (detailCurrent()) this.mutationError = classifyReviewError(error as Object);
      return false;
    } finally {
      if (ownerCurrent()) this.mutating = false;
    }
  }

  async refreshInvites(id: string, explicit?: ClientModel): Promise<readonly ReviewInviteSummary[]> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo) return [];
    const visit = this.captureDetailVisit(cleanId, model), version = this.detailMutationVersion;
    const admit = (): boolean => visit() && version === this.detailMutationVersion;
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareInvitesPath(cleanId), 'GET', {}, admit);
      if (!admit()) return [];
      const invites: ReviewInviteSummary[] = [];
      for (const item of asArray(raw['invites'])) {
        const parsed = parseReviewInviteSummary(asRecord(item));
        if (parsed.id) invites.push(parsed);
      }
      if (this.detail && this.detail.review.id === cleanId) {
        this.detail = withBundleInvites(this.detail, invites);
      }
      return invites;
    } catch (_) {
      return admit() && this.detail ? this.detail.invites : [];
    }
  }

  private async collectLocalAssets(
    repo: HubRepository,
    draft: ReviewShareDraft,
    admit: () => boolean
  ): Promise<ReviewAssetUploadItem[]> {
    const machine = (draft.source_machine || '').trim();
    const docPath = (draft.source_item_id || '').trim();
    const refs = extractLocalReviewAssetRefs(draft.markdown);
    if (!machine || refs.length === 0 || typeof repo.transport?.requestBytes !== 'function') return [];

    const out: ReviewAssetUploadItem[] = [];
    let totalBytes = 0;
    for (const ref of refs) {
      if (!admit() || out.length >= MAX_REVIEW_ASSETS) break;
      const absPath = resolveLocalReviewAssetPath(docPath, ref, draft.cwd || '');
      if (!absPath) continue;
      try {
        const downloaded = await repo.transport.requestBytes(
          '/api/v1/machines/' + segment(machine) + '/file/download?path=' + segment(absPath)
        );
        if (!admit()) break;
        if (!downloaded || !downloaded.data || downloaded.data.byteLength <= 0 || downloaded.data.byteLength > MAX_REVIEW_ASSET_BYTES) {
          continue;
        }
        if (totalBytes + downloaded.data.byteLength > MAX_REVIEW_TOTAL_ASSET_BYTES) {
          continue;
        }
        const leaf = absPath.split('/').pop() || 'asset';
        const allowedMime = resolveAllowedReviewAssetMime(downloaded.contentType || '', leaf);
        if (!allowedMime) continue;
        totalBytes += downloaded.data.byteLength;
        out.push({
          original_ref: ref,
          filename: leaf,
          mime_type: allowedMime,
          data_base64: encodeBytesToBase64(new Uint8Array(downloaded.data))
        });
      } catch (_) {}
    }
    return out;
  }

  private async sendCreateRequest(
    repo: HubRepository,
    body: Record<string, Object>,
    admit: () => boolean
  ): Promise<Record<string, Object>> {
    if (!admit()) throw new HttpFailure(0, 'request_updated', false);
    const jsonText = JSON.stringify(body);
    const totalBytes = utf8ByteLength(jsonText);
    if (totalBytes > MAX_REVIEW_BODY_BYTES) {
      throw new HttpFailure(0, 'request_too_large', false);
    }
    if (totalBytes <= MAX_REVIEW_DIRECT_HTTP_BYTES) {
      return await this.requestJson(repo, '/api/v1/review-shares', 'POST', body, admit);
    }
    if (typeof repo.transport?.requestBytes === 'function') {
      const encoded = encodeUtf8ToBytes(jsonText);
      const buf = encoded.buffer.slice(encoded.byteOffset, encoded.byteOffset + encoded.byteLength) as ArrayBuffer;
      const res = await repo.transport.requestBytes(
        '/api/v1/review-shares',
        'POST',
        buf,
        'application/json',
        '',
        MAX_REVIEW_BODY_BYTES
      );
      if (!res || !res.data) return {};
      const text = util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(new Uint8Array(res.data));
      return Wire.parse(text);
    }
    throw new HttpFailure(0, 'request_too_large', false);
  }

  async createShare(
    title: string,
    draft: ReviewShareDraft,
    passcode: string,
    expiresInHours: number,
    confirmed: boolean,
    explicit?: ClientModel
  ): Promise<ReviewCreateResult | undefined> {
    const model = this.resolveModel(explicit);
    if (this.mutating) return undefined;
    this.mutationError = '';
    if (!canSubmitReviewCreate({ title, markdown: draft.markdown, passcode, confirmed })) {
      this.mutationError = !confirmed
        ? 'review_share_confirm_required'
        : !validateReviewPasscode(passcode)
          ? 'review_share_passcode_hint'
          : 'review_share_title_required';
      return undefined;
    }
    if (!model || !model.profile.id || model.demo || !model.connected) {
      this.mutationError = 'review_share_error_offline';
      return undefined;
    }

    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.mutating = true;
    try {
      const repo = model.repo();
      const assets = await this.collectLocalAssets(repo, draft, admit);
      if (!admit()) return undefined;
      const body = buildReviewCreatePayload({
        title,
        markdown: draft.markdown,
        source_machine: draft.source_machine,
        source_session: draft.source_session,
        source_item_id: draft.source_item_id,
        supersedes_snapshot_id: draft.supersedes_snapshot_id,
        passcode: passcode || undefined,
        expires_in_hours: expiresInHours > 0 ? expiresInHours : undefined,
        confirmed: true,
        assets
      });
      const raw = await this.sendCreateRequest(repo, body, admit);
      if (!admit()) return undefined;
      const parsed = parseReviewCreateResponse(raw);
      const resolvedUrl = resolveReviewPublicUrl(this.baseOrigin(model), parsed.public_url);
      this.lastCreatedPublicUrl = resolvedUrl;
      this.lastCreatedSnapshotId = parsed.review.id;
      this.lastCreatedPasscode = passcode;
      if (parsed.review.id && resolvedUrl) {
        this.knownUrlsById.set(parsed.review.id, resolvedUrl);
        this.urlRevision++;
      }
      if (parsed.review.id) {
        this.setSummaryList(replaceSummaryInList(this.reviews, parsed.review));
      }
      return {
        review: parsed.review,
        public_url: resolvedUrl
      };
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutating = false;
      }
    }
  }

  async setShareLocked(id: string, locked: boolean, explicit?: ClientModel): Promise<boolean> {
    return this.patchShareSetting(id.trim(), 'locked', locked, buildReviewPatchPayload({ locked }), explicit);
  }

  async updateSharePasscode(id: string, passcode: string, clearPasscode: boolean, explicit?: ClientModel): Promise<boolean> {
    if (!clearPasscode && (!passcode.trim() || !validateReviewPasscode(passcode))) {
      this.mutationError = 'review_share_passcode_hint';
      return false;
    }
    const body = clearPasscode ? buildReviewPatchPayload({ clear_passcode: true }) : buildReviewPatchPayload({ passcode });
    return this.patchShareSetting(id.trim(), 'has_passcode', !clearPasscode, body, explicit);
  }

  private async patchShareSetting(id: string, field: 'locked' | 'has_passcode', expected: boolean,
    body: Record<string, Object>, explicit?: ClientModel): Promise<boolean> {
    const model = this.resolveModel(explicit);
    if (!id || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration(), scope = model.scope(), epoch = this.scopeEpoch, seq = this.detailSeq;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);
    const atRequest = this.reviews.find((r: ReviewSnapshotSummary) => r.id === id);
    this.detailMutationVersion++;
    this.mutating = true;
    this.savingSettingsId = id;
    this.mutationError = '';
    try {
      const raw = await this.requestJson(model.repo(), reviewSharePath(id), 'PATCH', body, admit);
      if (!admit()) return false;
      const rec = asRecord(raw['review']), status = Wire.text(rec, 'status');
      if (rec['id'] !== id || rec[field] !== expected || typeof rec['has_passcode'] !== 'boolean' ||
          typeof rec['locked'] !== 'boolean' || !(status === 'revoked' || status === 'expired' ||
          status === (rec['locked'] ? 'locked' : 'active'))) throw new HttpFailure(0, 'review_receipt_unknown');
      const updated = parseReviewSnapshotSummary(rec);
      const current = this.reviews.find((r: ReviewSnapshotSummary) => r.id === id);
      const accepted = current && current !== atRequest ? reconcileReviewSummary(current, updated, true) : updated;
      if (current) this.setSummaryList(this.reviews.map((r: ReviewSnapshotSummary): ReviewSnapshotSummary => r.id === id ? accepted : r));
      if (seq === this.detailSeq && this.detail?.review.id === id) this.detail = withBundleReview(this.detail, accepted);
      if (field === 'has_passcode' && this.lastCreatedSnapshotId === id) {
        this.lastCreatedPasscode = accepted === updated && accepted.has_passcode ? Wire.text(body, 'passcode') : '';
      }
      return true;
    } catch (error) {
      if (admit() && seq === this.detailSeq && this.selectedId === id) this.mutationError = classifyReviewError(error as Object);
      return false;
    } finally {
      if (admit()) { this.savingSettingsId = ''; this.mutating = false; }
    }
  }

  async revokeShare(id: string, explicit?: ClientModel): Promise<boolean> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    const seq = this.detailSeq, view = this.detailView;
    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharePath(cleanId), 'DELETE', {}, admit);
      if (!admit()) return false;
      const reviewRec = asRecord(raw['review']);
      if (Wire.text(reviewRec, 'id') !== cleanId || Wire.text(reviewRec, 'status') !== 'revoked' ||
          !isReviewReceiptTime(Wire.text(reviewRec, 'revoked_at'))) {
        throw new HttpFailure(0, 'review_receipt_unknown');
      }
      const updated = parseReviewSnapshotSummary(reviewRec);
      this.setSummaryList(replaceSummaryInList(this.reviews, updated));
      if (view === this.detailView && this.detail?.review.id === cleanId) {
        // A GET started during DELETE can outlive this row in the bounded list.
        this.detailMutationVersion++;
        this.detail = withBundleReview(this.detail, updated);
      }
      if (this.lastCreatedSnapshotId === cleanId) {
        this.lastCreatedPasscode = '';
      }
      return true;
    } catch (error) {
      if (admit() && seq === this.detailSeq && this.selectedId === cleanId) this.mutationError = classifyReviewError(error as Object);
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async replyToComment(
    snapshotId: string,
    parent: ReviewExternalComment,
    body: string,
    visibility: ReviewCommentVisibility,
    explicit?: ClientModel,
    authorName?: string
  ): Promise<ReviewExternalComment | undefined> {
    const cleanId = snapshotId.trim();
    const trimmedBody = body.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !trimmedBody || !model || model.demo || this.mutating) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    const seq = this.detailSeq, view = this.detailView;
    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewReplyPayload({
        parent_id: parent.id,
        section_key: parent.section_key,
        body: trimmedBody,
        author_name: this.ownerActorName(model, authorName),
        visibility
      });
      const raw = await this.requestJson(repo, reviewShareCommentsPath(cleanId), 'POST', payload, admit);
      if (!admit()) return undefined;
      const receipt = asRecord(raw['comment']), comment = parseReviewExternalComment(receipt);
      if (!comment.id || receipt['id'] !== comment.id || comment.id === parent.id || receipt['parent_id'] !== parent.id ||
          receipt['body'] !== trimmedBody || receipt['author_role'] !== 'owner' || receipt['visibility'] !== visibility) {
        throw new HttpFailure(0, 'review_receipt_unknown');
      }
      if (view === this.detailView && this.detail?.review.id === cleanId) {
        const existing = this.detail.comments.find((c: ReviewExternalComment) => c.id === comment.id);
        if (existing && (existing.parent_id !== parent.id || existing.author_role !== 'owner' ||
            existing.body !== trimmedBody || existing.visibility !== visibility)) throw new HttpFailure(0, 'review_receipt_unknown');
        if (!existing) {
          this.detailMutationVersion++;
          this.detail = appendBundleComment(this.detail, comment);
          this.setSummaryList(replaceSummaryInList(this.reviews, this.detail.review));
        }
      }
      return comment;
    } catch (error) {
      if (admit() && seq === this.detailSeq && this.selectedId === cleanId) this.mutationError = classifyReviewError(error as Object);
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async updateCommentResolution(
    snapshotId: string,
    commentId: string,
    status: ReviewCommentResolutionStatus,
    note: string,
    explicit?: ClientModel,
    actorName?: string
  ): Promise<boolean> {
    const cleanId = snapshotId.trim();
    const cleanCommentId = commentId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !cleanCommentId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    const seq = this.detailSeq, view = this.detailView, cleanNote = note.trim();
    const inOriginalView = (): boolean => view === this.detailView && this.detail?.review.id === cleanId;
    const prevComment = inOriginalView() ? this.detail?.comments.find((c: ReviewExternalComment) => c.id === cleanCommentId) : undefined;
    const atRequest = this.reviews.find((row: ReviewSnapshotSummary) => row.id === cleanId);
    let pending: ReviewExternalComment | undefined = undefined;
    this.detailMutationVersion++;
    if (prevComment && this.detail) {
      // Optimism belongs to this displayed comment, not to the authoritative list.
      this.detail = applyOptimisticCommentResolution(this.detail, cleanCommentId, status, cleanNote);
      pending = this.detail.comments.find((c: ReviewExternalComment) => c.id === cleanCommentId);
    }

    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewResolutionPayload({
        resolution_status: status,
        resolution_note: note,
        actor_name: this.ownerActorName(model, actorName)
      });
      const raw = await this.requestJson(
        repo,
        reviewShareResolutionPath(cleanId, cleanCommentId),
        'PATCH',
        payload,
        admit
      );
      if (!admit()) return false;
      const receipt = asRecord(raw['comment']), event = asRecord(raw['event']);
      const updatedComment = parseReviewExternalComment(receipt), updatedEvent = parseReviewCommentEvent(event);
      if (receipt['id'] !== cleanCommentId || receipt['resolution_status'] !== status || !matchesOptionalText(receipt, 'resolution_note', cleanNote) ||
          !updatedEvent.id || event['snapshot_id'] !== cleanId || event['comment_id'] !== cleanCommentId || event['actor_role'] !== 'owner' ||
          (event['event_kind'] !== 'status_change' && event['event_kind'] !== 'resolution_note') || event['to_status'] !== status ||
          !matchesOptionalText(event, 'note', cleanNote)) throw new HttpFailure(0, 'review_receipt_unknown');
      if (inOriginalView() && this.detail) {
        const current = this.detail.comments.find((c: ReviewExternalComment) => c.id === cleanCommentId);
        if (current && (current === pending || (isReviewReceiptTime(updatedComment.updated_at) &&
            compareReviewStamp(updatedComment.updated_at, current.updated_at) > 0))) {
          this.detailMutationVersion++;
          this.detail = reconcileBundleResolution(this.detail, updatedComment, updatedEvent);
          if (this.reviews.find((r: ReviewSnapshotSummary) => r.id === cleanId) === atRequest) {
            this.setSummaryList(replaceSummaryInList(this.reviews, this.detail.review));
          } else {
            void this.refreshList(model);
          }
        }
      } else if (this.reviews.some((r: ReviewSnapshotSummary) => r.id === cleanId)) {
        void this.refreshList(model);
      }
      return true;
    } catch (error) {
      if (admit() && inOriginalView() && this.detail) {
        const current = this.detail.comments.find((c: ReviewExternalComment) => c.id === cleanCommentId);
        if (prevComment && pending && current === pending) this.detail = reconcileBundleResolution(this.detail, prevComment);
        if (seq === this.detailSeq || (pending && current === pending)) this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async createInvite(
    snapshotId: string,
    reviewerLabel: string,
    bypassPasscode: boolean,
    expiresInHours: number,
    explicit?: ClientModel
  ): Promise<ReviewInviteSummary | undefined> {
    const cleanId = snapshotId.trim();
    const label = reviewerLabel.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !label || !model || model.demo || this.mutating) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const inOriginalView = this.captureDetailVisit(cleanId, model);
    if (!inOriginalView() || this.detail?.review.status === 'revoked' || this.detail?.review.status === 'expired') return undefined;

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewInviteCreatePayload({
        reviewer_label: label,
        bypass_passcode: bypassPasscode,
        expires_in_hours: expiresInHours > 0 ? expiresInHours : undefined
      });
      const raw = await this.requestJson(repo, reviewShareInvitesPath(cleanId), 'POST', payload, inOriginalView);
      // The submitting editor can settle its draft while hidden. Only the original visit owns its list.
      if (!this.isScopeCurrent(model, generation, scope, epoch)) return undefined;
      const receipt = asRecord(raw['invite']), invite = parseReviewInviteSummary(receipt);
      if (!invite.id || receipt['id'] !== invite.id || receipt['snapshot_id'] !== cleanId ||
          receipt['reviewer_label'] !== label || receipt['bypass_passcode'] !== bypassPasscode ||
          receipt['status'] !== 'active') throw new HttpFailure(0, 'review_receipt_unknown');
      if (inOriginalView() && this.detail) {
        this.detailMutationVersion++;
        const existing = this.detail.invites.find((item: ReviewInviteSummary) => item.id === invite.id);
        if (!existing) this.detail = withBundleInvites(this.detail, [invite].concat(this.detail.invites.slice()));
      }
      return invite;
    } catch (error) {
      if (inOriginalView()) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async revokeInvite(snapshotId: string, inviteId: string, explicit?: ClientModel): Promise<boolean> {
    const cleanId = snapshotId.trim();
    const cleanInviteId = inviteId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !cleanInviteId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const inOriginalView = this.captureDetailVisit(cleanId, model);
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareInvitePath(cleanId, cleanInviteId), 'DELETE', {}, admit);
      if (!admit()) return false;
      const invite = parseReviewInviteSummary(asRecord(raw['invite']));
      if (invite.id && inOriginalView() && this.detail && this.detail.review.id === cleanId) {
        this.detailMutationVersion++;
        const nextInvites = this.detail.invites.map((item: ReviewInviteSummary): ReviewInviteSummary =>
          item.id === invite.id ? invite : item
        );
        this.detail = withBundleInvites(this.detail, nextInvites);
      }
      return true;
    } catch (error) {
      if (inOriginalView()) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async sendDigest(snapshotId: string, explicit?: ClientModel): Promise<ReviewDigestResult | undefined> {
    const cleanId = snapshotId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || this.digestBusy) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.digestBusy = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareDigestPath(cleanId), 'POST', {}, admit);
      if (!admit()) return undefined;
      const digest = parseReviewDigestResponse(raw);
      this.lastDigest = digest;
      return digest;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.digestBusy = false;
    }
  }
}

export const reviewCenterStore = new ReviewCenterStore();
