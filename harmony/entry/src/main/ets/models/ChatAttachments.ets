import { common, wantConstant } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { dataSharePredicates } from '@kit.ArkData';
import { fileIo, fileUri, picker } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import { HttpFailure } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';
import { isHubStateKey } from '../core/StorageOwnership';
import { attachmentExtension, attachmentMimeType, isAttachmentCopyName } from '../core/AttachmentTypes';
import {
  appendLongImageSliceNote,
  chooseLongImageSlices,
  estimateLongImageSliceCount,
  shouldSliceLongImage
} from '../core/LongImageSlices';
import type {
  EncodedLongImageSlice,
  LongImageSliceChoice,
  LongImageSliceNoteSpec,
  LongImageSliceRect,
  LongImageSliceRoom
} from '../core/LongImageSlices';
import { tr } from '../design/Strings';
import { ImageLimits, ResourceRow, Wire } from './Wire';

const MAX_FILES: number = 8;
const PHOTO_PICKER_MAX: number = 500; // PhotoSelectOptions.maxSelectNumber
const MAX_FILE_BYTES: number = 32 * 1024 * 1024;
const MAX_IMAGE_BYTES: number = 64 * 1024 * 1024;
const MAX_IMAGE_PIXELS: number = 40000000;
const PICTURE_BODY_ROOM: number = 1024 * 1024;
const TEXT_LIMIT: number = 100000;
const COPY_CHUNK_BYTES: number = 256 * 1024;
const STORE_NAME: string = 'chat-attachments.db';

interface CopiedFile {
  size: number;
}

interface DecodedAttachmentImage {
  mime: string;
  width: number;
  height: number;
}

interface EncodedAttachmentImage {
  mime: string;
  data: ArrayBuffer;
}

interface AttachmentImageSize {
  width: number;
  height: number;
}

interface UploadOutcomeFlags {
  resultUnknown?: boolean;
  resultPending?: boolean;
}

export const ATTACHMENT_STATUS_PREPARING: string = 'preparing';

@ObservedV2
export class ChatAttachment {
  @Trace id: string = '';
  @Trace kind: string = 'file';
  @Trace name: string = '';
  @Trace localPath: string = '';
  @Trace previewUri: string = '';
  @Trace mime: string = '';
  @Trace size: number = 0;
  @Trace width: number = 0;
  @Trace height: number = 0;
  @Trace status: string = 'selected';
  @Trace remotePath: string = '';
  @Trace remoteName: string = '';
  @Trace overflowReason: string = '';
  @Trace revision: number = 0;
  @Trace sliceCount: number = 0;
}

export class ChatImagePayload {
  mime: string = '';
  data: string = '';
  constructor(mime: string = '', data: string = '') { this.mime = mime; this.data = data; }
}

export class AttachmentRevision {
  id: string = '';
  revision: number = 0;
  constructor(id: string = '', revision: number = 0) { this.id = id; this.revision = revision; }
}

/** The exact selected attachment revisions represented by one prepared message. */
export class AttachmentSendSnapshot {
  target: string = '';
  selectionRevision: number = 0;
  attachments: AttachmentRevision[] = [];
}

/** Captured data the caller sends to the captured repository and target. */
export class PreparedAttachmentSend {
  target: string = '';
  modelTarget: string = '';
  scope: string = '';
  generation: number = 0;
  row: ResourceRow = new ResourceRow();
  repository: HubRepository | undefined;
  text: string = '';
  images: ChatImagePayload[] = [];
  overflowNoticeKey: string = '';
  snapshot: AttachmentSendSnapshot = new AttachmentSendSnapshot();
}

class AttachmentDraft {
  target: string = '';
  selectionRevision: number = 0;
  attachments: ChatAttachment[] = [];
}

class AttachmentOperation {
  model: ClientModel;
  context: common.UIAbilityContext;
  row: ResourceRow;
  modelTarget: string;
  scope: string;
  generation: number;
  pairingRevision: number;
  target: string;
  openRevision: number;
  constructor(model: ClientModel, context: common.UIAbilityContext, row: ResourceRow,
    modelTarget: string, scope: string, generation: number, target: string, openRevision: number) {
    this.model = model; this.context = context; this.row = row; this.modelTarget = modelTarget;
    this.scope = scope; this.generation = generation; this.target = target; this.openRevision = openRevision;
    this.pairingRevision = model.pairingRevision();
  }
}

@ObservedV2
export class ChatAttachments {
  private static transactions: Map<string, Promise<void>> = new Map();
  private static instances: Set<ChatAttachments> = new Set();
  static async forgetHub(context: common.UIAbilityContext, hub: string): Promise<void> {
    const storage = new LocalStore(STORE_NAME), paths: string[] = [];
    const directory = context.filesDir + '/chat-attachments/';
    try {
      await storage.open(context);
      for (const target of ChatAttachments.transactions.keys()) if (isHubStateKey('attachments:' + target, hub)) await ChatAttachments.transactions.get(target);
      for (const key of await storage.keys()) if (isHubStateKey(key, hub)) {
        const data = Wire.parse(await storage.get(key));
        for (const item of Wire.rows(data, 'attachments')) {
          const path = Wire.text(item, 'localPath');
          if (path.startsWith(directory) && isAttachmentCopyName(path.substring(directory.length))) paths.push(path);
        }
      }
      await storage.purgeHub(hub);
      for (const path of paths) { try { fileIo.unlinkSync(path); } catch (_) {} }
    } finally { await storage.close(); }
  }
  static allowHub(hub: string): void { new LocalStore(STORE_NAME).allowHub(hub); }
  /** Repair an acknowledged selection even after its conversation component has been destroyed. */
  static suppressStoredSnapshot(raw: string, target: string): AttachmentSendSnapshot {
    const snapshot = ChatAttachments.storedSnapshot(raw, target);
    for (const instance of ChatAttachments.instances) if (instance.opened && instance.target === snapshot.target) {
      instance.attachments = instance.attachments.filter((item: ChatAttachment) => !snapshot.attachments.some((captured: AttachmentRevision) => captured.id === item.id && captured.revision === item.revision));
      instance.busy = true;
    }
    return snapshot;
  }
  private static storedSnapshot(raw: string, target: string): AttachmentSendSnapshot {
    const data = Wire.parse(raw), snapshot = new AttachmentSendSnapshot();
    snapshot.target = Wire.text(data, 'target'); snapshot.selectionRevision = Wire.number(data, 'selectionRevision');
    const owner = JSON.parse(target) as string[], scope = JSON.parse(owner[0]) as string[], parts = JSON.parse(snapshot.target) as string[];
    if (parts.length !== 4 || parts[0] !== scope[0] || parts[1] !== scope[1] || parts[2] !== owner[2] || parts[3] !== owner[3]) throw new Error('chat_attachment_selection_changed');
    for (const row of Wire.rows(data, 'attachments')) {
      const id = Wire.text(row, 'id'), revision = Wire.number(row, 'revision');
      if (!/^[a-zA-Z0-9-]{1,96}$/.test(id) || !Number.isSafeInteger(revision) || revision < 1) throw new Error('chat_attachment_selection_changed');
      snapshot.attachments.push(new AttachmentRevision(id, revision));
    }
    return snapshot;
  }
  static async commitStoredSnapshot(context: common.UIAbilityContext, raw: string, target: string, valid: () => boolean = (): boolean => true): Promise<void> {
    if (!raw || !valid()) return;
    const snapshot = ChatAttachments.suppressStoredSnapshot(raw, target);
    const holder = new ChatAttachments(); holder.context = context; holder.storageDirectory = holder.ownedDirectory(context);
    try { await holder.openStorage(context); if (!valid()) throw new Error('scope_changed'); if (!await holder.committed(snapshot, valid)) throw new Error('chat_attachment_storage_unavailable'); }
    catch (error) { for (const instance of ChatAttachments.instances) if (valid() && instance.opened && instance.target === snapshot.target) instance.errorKey = 'chat_attachment_storage_unavailable'; throw error as Error; }
    finally { await holder.storage?.close(); }
  }

  @Trace attachments: ChatAttachment[] = [];
  @Trace busy: boolean = false;
  @Trace picking: boolean = false;
  @Trace errorKey: string = '';
  private model: ClientModel | undefined;
  private context: common.UIAbilityContext | undefined;
  private row: ResourceRow | undefined;
  private scope: string = '';
  private target: string = '';
  private modelTarget: string = '';
  private openRevision: number = 0;
  private openRequestRevision: number = 0;
  private selectionRevision: number = 0;
  private opened: boolean = false;
  private restoring: boolean = false;
  private demoMode: boolean = false;
  private demoDirectory: string = '';
  private storageDirectory: string = '';
  private storage: LocalStore | undefined;
  private storageOpening: Promise<LocalStore> | undefined;
  private pendingStorageWrites: Map<string, Promise<void>> = new Map();
  private cancelledPreparingIds: Set<string> = new Set();
  private pasteQueue: Promise<boolean> = Promise.resolve(true);

  hasPreparing(): boolean {
    return this.attachments.some((item: ChatAttachment) => item.status === ATTACHMENT_STATUS_PREPARING);
  }

  private registerPreparingPlaceholder(name: string, previewUri: string = '', id: string = ''): ChatAttachment {
    const placeholder = new ChatAttachment();
    placeholder.id = id || util.generateRandomUUID();
    placeholder.kind = 'image';
    placeholder.name = this.cleanName(name || 'image.png');
    placeholder.previewUri = previewUri;
    placeholder.status = ATTACHMENT_STATUS_PREPARING;
    placeholder.revision = 0;
    this.attachments = this.attachments.concat([placeholder]);
    return placeholder;
  }

  private consumePreparingCancelled(id: string): boolean {
    if (!id) return false;
    const cancelled = this.cancelledPreparingIds.delete(id);
    if (cancelled) {
      this.attachments = this.attachments.filter((item: ChatAttachment) => item.id !== id);
    }
    return cancelled;
  }

  private dropPreparingPlaceholder(id: string): void {
    if (!id) return;
    this.cancelledPreparingIds.delete(id);
    this.attachments = this.attachments.filter(
      (item: ChatAttachment) => !(item.id === id && item.status === ATTACHMENT_STATUS_PREPARING)
    );
  }

  private mergeWithRemainingPreparing(savedAttachments: ChatAttachment[]): ChatAttachment[] {
    const remainingPreparing = this.attachments.filter((item: ChatAttachment) =>
      item.status === ATTACHMENT_STATUS_PREPARING &&
      !this.cancelledPreparingIds.has(item.id) &&
      !savedAttachments.some((saved: ChatAttachment) => saved.id === item.id)
    );
    return remainingPreparing.length > 0 ? savedAttachments.concat(remainingPreparing) : savedAttachments;
  }

  private key(target: string): string { return 'attachments:' + target; }
  private ownedDirectory(context: common.UIAbilityContext): string { return context.filesDir + '/chat-attachments'; }
  private demoCacheDirectory(context: common.UIAbilityContext): string { return context.cacheDir + '/demo-annotations'; }

  private async openStorage(context: common.UIAbilityContext): Promise<LocalStore> {
    if (this.storage) return this.storage;
    if (this.storageOpening) return this.storageOpening;
    const storage = new LocalStore(STORE_NAME);
    this.storageOpening = storage.open(context).then(() => {
      this.storage = storage;
      this.storageOpening = undefined;
      return storage;
    }).catch((error: Error) => {
      this.storageOpening = undefined;
      throw error;
    });
    return this.storageOpening;
  }

  /** Open or restore the draft owned by one immutable Hub + manager + machine + session target. */
  async open(model: ClientModel, context: common.UIAbilityContext, row: ResourceRow,
    admit?: () => boolean): Promise<void> {
    const requestRevision = ++this.openRequestRevision;
    await this.detachCurrent();
    if (requestRevision !== this.openRequestRevision || (admit && !admit())) return;
    this.openRevision++;
    for (let i = 0; i < this.attachments.length; i++) {
      if (this.attachments[i].status === ATTACHMENT_STATUS_PREPARING) {
        this.cancelledPreparingIds.add(this.attachments[i].id);
      }
    }
    this.attachments = [];
    this.selectionRevision = 0;
    this.target = '';
    this.modelTarget = '';
    this.scope = '';
    this.errorKey = '';
    const modelTarget = model.target();
    if (!row.machine || !(row.session || row.id) || model.target(row) !== modelTarget || !model.profile.id) {
      this.errorKey = 'chat_attachment_target_unavailable';
      this.attachments = [];
      return;
    }
    this.model = model;
    this.context = context;
    this.row = row;
    this.scope = model.scope();
    this.modelTarget = modelTarget;
    const hubId = model.profile.hubId || model.profile.id;
    const managerId = row.manager || model.profile.manager;
    if (!hubId) {
      this.errorKey = 'chat_attachment_target_unavailable';
      this.attachments = [];
      return;
    }
    this.target = JSON.stringify([hubId, managerId, row.machine, row.session || row.id]);
    this.storageDirectory = this.ownedDirectory(context);
    this.opened = true;
    ChatAttachments.instances.add(this);
    this.restoring = true;
    this.busy = true;
    this.errorKey = '';
    const operation = this.capture();
    if (!operation) {
      this.opened = false;
      this.restoring = false;
      this.busy = false;
      this.errorKey = 'chat_attachment_target_unavailable';
      return;
    }
    // A restore belongs to its original view and connection, unlike a picker already in progress.
    const current = (): boolean => this.current(operation) && (!admit || admit());
    try {
      const storage = await this.openStorage(context);
      if (!current()) return;
      this.ensureStorageDirectory();
      await this.waitForPendingWrite(operation.target);
      await ChatAttachments.transactions.get(operation.target);
      if (!current()) return;
      const saved = await storage.get(this.key(operation.target));
      if (!current()) return;
      const draft = this.decodeDraft(saved, operation.target);
      this.selectionRevision = draft.selectionRevision;
      const recovered = draft.attachments.map((item: ChatAttachment) => {
        if (item.status === 'uploading' || (item.kind === 'file' && item.status === 'ready' && !item.remotePath)) item.status = 'unknown';
        return item;
      });
      this.attachments = recovered;
      if (recovered.some((item: ChatAttachment) => item.status === 'unknown')) {
        const saved = await this.changeDraft(operation.target, storage, (latest: AttachmentDraft): void => {
          latest.attachments.forEach((item: ChatAttachment) => { if (item.status === 'uploading' || item.kind === 'file' && item.status === 'ready' && !item.remotePath) item.status = 'unknown'; });
        }, current);
        if (current()) this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
      }
      if (!current()) return;
      this.restoring = false;
      this.busy = false;
    } catch (_) {
      if (current()) {
        this.errorKey = 'chat_attachment_storage_unavailable';
        this.restoring = false;
        this.busy = false;
      }
    }
  }

  /** Bind an ephemeral Demo attachment list backed by cacheDir/demo-annotations/. */
  openDemo(model: ClientModel, context: common.UIAbilityContext, row: ResourceRow): void {
    this.openRequestRevision++;
    this.resetDemoState();
    this.opened = false;
    ChatAttachments.instances.delete(this);
    this.restoring = false;
    this.openRevision++;
    this.busy = false;
    this.picking = false;
    this.errorKey = '';
    this.demoMode = true;
    this.model = model;
    this.context = context;
    this.row = row;
    this.scope = model.scope();
    this.modelTarget = model.target();
    this.target = model.target(row);
    this.demoDirectory = this.demoCacheDirectory(context);
  }

  selectionSnapshot(): AttachmentRevision[] {
    return this.attachments.map((item: ChatAttachment) => new AttachmentRevision(item.id, item.revision));
  }

  /** A pending Demo send must not discard a later annotation or its cache file. */
  clearDemo(submitted: AttachmentRevision[]): void {
    if (!this.demoMode) return;
    this.attachments = this.attachments.filter((item: ChatAttachment): boolean => {
      if (!submitted.some((entry: AttachmentRevision) => entry.id === item.id && entry.revision === item.revision)) return true;
      this.removeDemoCopy(item.localPath);
      return false;
    });
  }

  private resetDemoState(): void {
    if (this.demoMode) {
      for (const item of this.attachments) this.removeDemoCopy(item.localPath);
      this.attachments = [];
    }
    this.demoMode = false;
    this.demoDirectory = '';
  }

  /** Detach immediately; every visible mutation is already persisted before publication. */
  async close(): Promise<void> {
    this.openRequestRevision++;
    await this.detachCurrent();
  }

  private async detachCurrent(): Promise<void> {
    // Invalidate every picker/upload operation before yielding to storage I/O.
    this.resetDemoState();
    this.opened = false;
    ChatAttachments.instances.delete(this);
    this.restoring = false;
    this.openRevision++;
    this.busy = false;
    this.picking = false;
    this.attachments = [];
    this.cancelledPreparingIds.clear();
    this.errorKey = '';
    this.model = undefined;
    this.context = undefined;
    this.row = undefined;
    this.scope = '';
    this.target = '';
    this.modelTarget = '';
    this.selectionRevision = 0;

  }

  private async waitForPendingWrite(target: string): Promise<void> {
    const pending = this.pendingStorageWrites.get(target);
    if (pending) await pending;
  }

  private async queueDraftWrite(target: string, raw: string, storage: LocalStore, epoch: number,
    admit: () => boolean = (): boolean => true): Promise<void> {
    const previous = this.pendingStorageWrites.get(target);
    const write: Promise<void> = (previous ? previous.catch(() => {}) : Promise.resolve()).then(async () => {
      if (!admit() || !storage.accepts(this.key(target), epoch)) throw new Error('scope_changed');
      if (raw) await storage.put(this.key(target), raw, epoch);
      else await storage.remove(this.key(target), epoch);
    });
    this.pendingStorageWrites.set(target, write);
    try { await write; } finally {
      if (this.pendingStorageWrites.get(target) === write) this.pendingStorageWrites.delete(target);
    }
  }

  /** Open the native image picker, copy selected media into the app sandbox, then persist the metadata. */
  async choosePhotos(): Promise<void> {
    const operation = this.capture();
    if (!operation || this.busy) return;
    const currentImages = this.attachments.filter((item: ChatAttachment) => item.kind === 'image').length;
    this.busy = true;
    this.errorKey = '';
    let stagedPath: string = '';
    let helper: photoAccessHelper.PhotoAccessHelper | undefined;
    const pendingBatchIds: string[] = [];
    try {
      const options = new photoAccessHelper.PhotoSelectOptions();
      options.MIMEType = photoAccessHelper.PhotoViewMIMETypes.IMAGE_TYPE;
      // Keep the picker available when all inline slots are used. Another photo can travel as a file.
      const remaining = operation.model.imageLimits(operation.row).perMessage - currentImages;
      options.maxSelectNumber = Math.min(PHOTO_PICKER_MAX, Math.max(1, remaining));
      this.picking = true;
      const selected = await new photoAccessHelper.PhotoViewPicker().select(options);
      if (this.current(operation)) this.picking = false;
      if (!this.current(operation) || selected.photoUris.length === 0) return;
      const placeholders: ChatAttachment[] = selected.photoUris.map((uri: string): ChatAttachment => {
        const placeholder = this.registerPreparingPlaceholder(this.pickedName(uri) || 'image', uri);
        pendingBatchIds.push(placeholder.id);
        return placeholder;
      });
      helper = photoAccessHelper.getPhotoAccessHelper(operation.context);
      for (let i = 0; i < selected.photoUris.length; i++) {
        const photoUri = selected.photoUris[i];
        const placeholder = placeholders[i];
        if (!this.current(operation)) return;
        if (this.consumePreparingCancelled(placeholder.id)) continue;
        const predicates = new dataSharePredicates.DataSharePredicates().equalTo('uri', photoUri);
        const result = await helper.getAssets({ fetchColumns: ['uri', 'display_name', 'media_type'], predicates: predicates });
        let asset: photoAccessHelper.PhotoAsset | undefined;
        try {
          if (!this.current(operation)) return;
          if (result.getCount() !== 1) throw new Error('chat_attachment_image_unsupported');
          asset = await result.getFirstObject();
        } finally { result.close(); }
        if (!this.current(operation)) return;
        if (this.consumePreparingCancelled(placeholder.id)) continue;
        if (!asset || asset.photoType !== photoAccessHelper.PhotoType.IMAGE || asset.uri !== photoUri) throw new Error('chat_attachment_image_unsupported');
        const item = new ChatAttachment();
        item.id = placeholder.id; item.kind = 'image'; item.name = this.cleanName(asset.displayName || placeholder.name || 'image');
        item.localPath = this.pathFor(item.id, item.name); stagedPath = item.localPath;
        const copied = this.copyIntoSandbox(asset.uri, item.localPath, MAX_IMAGE_BYTES);
        item.size = copied.size;
        item.previewUri = fileUri.getUriFromPath(item.localPath);
        const info = await this.inspectImage(item.localPath);
        if (!this.current(operation) || this.consumePreparingCancelled(placeholder.id)) {
          this.removeOwnedCopy(item.localPath); stagedPath = '';
          if (!this.current(operation)) return;
          continue;
        }
        item.mime = info.mime; item.width = info.width; item.height = info.height;
        item.sliceCount = estimateLongImageSliceCount(info.width, info.height, operation.model.imageLimits(operation.row).maxSide);
        item.revision = ++this.selectionRevision;
        const storage = await this.openStorage(operation.context);
        if (!this.current(operation) || this.consumePreparingCancelled(placeholder.id)) {
          this.removeOwnedCopy(item.localPath); stagedPath = '';
          if (!this.current(operation)) return;
          continue;
        }
        const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
          item.revision = Math.max(draft.selectionRevision + 1, item.revision); draft.selectionRevision = item.revision;
          draft.attachments = draft.attachments.concat([item]);
        });
        stagedPath = '';
        if (!this.current(operation)) return;
        this.selectionRevision = saved.selectionRevision;
        this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
      }
    } catch (error) {
      if (stagedPath) this.removeOwnedCopy(stagedPath);
      if (this.current(operation)) this.errorKey = this.errorKeyFor(error, 'chat_attachment_pick_failed');
    } finally {
      for (let i = 0; i < pendingBatchIds.length; i++) this.dropPreparingPlaceholder(pendingBatchIds[i]);
      try { await helper?.release(); } catch (_) {}
      if (this.current(operation)) { this.busy = false; this.picking = false; }
    }
  }

  /** The system photo editor receives a read grant; its result is a separate selected attachment. */
  async editPhoto(id: string): Promise<void> {
    const operation = this.capture(), original = this.attachments.find((item: ChatAttachment) => item.id === id);
    if (!operation || this.busy || !original || original.kind !== 'image') return;
    this.busy = true; this.picking = true; this.errorKey = ''; let staged = '';
    try {
      const uri = await new Promise<string>((resolve, reject): void => {
        const callback: common.AbilityStartCallback = {
          onError: (): void => reject(new Error('preview_unavailable')),
          onResult: (result): void => resolve(result.resultCode === 0 ? result.want?.uri || '' : '')
        };
        operation.context.startAbilityByType('photoEditor', Wire.payload(['ability.params.stream', 'ability.want.params.uriPermissionFlag'],
          [[original.previewUri], wantConstant.Flags.FLAG_AUTH_READ_URI_PERMISSION]), callback).catch(() => reject(new Error('preview_unavailable')));
      });
      if (!uri || !this.current(operation)) return;
      const item = new ChatAttachment(); item.id = util.generateRandomUUID(); item.kind = 'image'; item.name = original.name;
      item.localPath = this.pathFor(item.id, item.name); staged = item.localPath;
      item.size = this.copyIntoSandbox(uri, staged, MAX_IMAGE_BYTES).size; item.previewUri = fileUri.getUriFromPath(staged);
      const info = await this.inspectImage(staged); if (!this.current(operation)) return;
      item.mime = info.mime; item.width = info.width; item.height = info.height;
      item.sliceCount = estimateLongImageSliceCount(info.width, info.height, operation.model.imageLimits(operation.row).maxSide);
      const storage = await this.openStorage(operation.context); if (!this.current(operation)) return;
      const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
        item.revision = draft.selectionRevision + 1; draft.selectionRevision = item.revision; draft.attachments.push(item);
      });
      staged = ''; if (this.current(operation)) { this.selectionRevision = saved.selectionRevision; this.attachments = saved.attachments; }
    } catch (error) { if (this.current(operation)) this.errorKey = this.errorKeyFor(error, 'preview_unavailable'); }
    finally { if (staged) this.removeOwnedCopy(staged); if (this.current(operation)) { this.busy = false; this.picking = false; } }
  }

  /** Edit a received image into a new draft attachment bound to its captured chat owner. */
  async editReceivedImage(data: ArrayBuffer, mime: string, expectedTarget: string, expectedScope: string,
    expectedGeneration: number, expectedHub: string): Promise<void> {
    const operation = this.capture();
    if (!operation || this.busy) return;
    const model = operation.model;
    const profile = model.profile;
    const pairingRevision = model.pairingRevision(), profileId = profile.id, profileHub = profile.hubId;
    const profilePin = profile.pin;
    let storage: LocalStore | undefined = this.storage;
    let localEpoch: number | undefined;
    let acceptedGeneration = expectedGeneration;
    let editorPending = false;
    const key = this.key(operation.target);
    const localStoreCurrent = (): boolean => !!storage && localEpoch !== undefined && storage.accepts(key, localEpoch);
    const stableOwnerCurrent = (): boolean => this.current(operation) && operation.modelTarget === expectedTarget &&
      operation.scope === expectedScope && model.scope() === expectedScope && model.target() === expectedTarget &&
      model.pairingRevision() === pairingRevision && model.profile.id === profileId && model.profile.hubId === profileHub &&
      model.profile.pin === profilePin &&
      (model.profile.hubId || model.profile.id) === expectedHub && localStoreCurrent();
    const ownerCurrent = (): boolean => stableOwnerCurrent() && model.connectionGeneration() === acceptedGeneration &&
      model.owns(acceptedGeneration, expectedScope);
    const initialOwnerCurrent = (): boolean => this.receivedOwnerCurrent(operation, expectedTarget, expectedScope,
      expectedGeneration, expectedHub) && stableOwnerCurrent();
    const editorOwnerCurrent = (): boolean => {
      if (!stableOwnerCurrent()) return false;
      const generation = model.connectionGeneration();
      if (generation === acceptedGeneration) return model.owns(acceptedGeneration, expectedScope);
      return editorPending && this.picking && model.owns(generation, expectedScope);
    };
    if (!this.receivedOwnerCurrent(operation, expectedTarget, expectedScope, expectedGeneration, expectedHub)) return;
    if (!data.byteLength || data.byteLength > MAX_IMAGE_BYTES) { this.errorKey = 'chat_attachment_image_too_large'; return; }
    if (mime !== 'image/jpeg' && mime !== 'image/png') { this.errorKey = 'chat_attachment_image_unsupported'; return; }

    this.busy = true;
    this.picking = true;
    this.errorKey = '';
    let stagedSource = '';
    let stagedResult = '';
    let stagedAttachment = '';
    try {
      if (!storage) storage = await this.openStorage(operation.context);
      if (!storage) return;
      if (!this.receivedOwnerCurrent(operation, expectedTarget, expectedScope, expectedGeneration, expectedHub) ||
        model.pairingRevision() !== pairingRevision) return;
      localEpoch = storage.revision(key);
      if (!initialOwnerCurrent()) return;
      const sourceID = util.generateRandomUUID();
      const sourceName = mime === 'image/png' ? 'received.png' : 'received.jpg';
      stagedSource = this.pathFor(sourceID, sourceName);
      this.writeOwnedBytes(data, stagedSource, MAX_IMAGE_BYTES);
      if (!initialOwnerCurrent()) return;
      const sourceInfo = await this.inspectImage(stagedSource);
      if (!initialOwnerCurrent()) return;
      if (sourceInfo.mime !== mime) throw new Error('chat_attachment_image_unsupported');
      const sourceUri = fileUri.getUriFromPath(stagedSource);
      editorPending = true;
      const editedUri = await new Promise<string>((resolve, reject): void => {
        const callback: common.AbilityStartCallback = {
          onError: (): void => reject(new Error('preview_unavailable')),
          onResult: (result): void => resolve(result.resultCode === 0 ? result.want?.uri || '' : '')
        };
        operation.context.startAbilityByType('photoEditor', Wire.payload(['ability.params.stream', 'ability.want.params.uriPermissionFlag'],
          [[sourceUri], wantConstant.Flags.FLAG_AUTH_READ_URI_PERMISSION]), callback)
          .catch(() => reject(new Error('preview_unavailable')));
      });
      if (!editedUri || !editorOwnerCurrent()) return;
      acceptedGeneration = model.connectionGeneration();
      editorPending = false;
      if (!ownerCurrent()) return;

      const resultID = util.generateRandomUUID();
      stagedResult = this.pathFor(resultID, 'received.bin');
      this.copyIntoSandbox(editedUri, stagedResult, MAX_IMAGE_BYTES);
      if (!ownerCurrent()) return;
      const resultInfo = await this.inspectImage(stagedResult);
      if (!ownerCurrent()) return;
      const item = new ChatAttachment();
      item.id = util.generateRandomUUID();
      item.kind = 'image';
      item.name = resultInfo.mime === 'image/png' ? 'image.png' : 'image.jpg';
      item.localPath = this.pathFor(item.id, item.name);
      stagedAttachment = item.localPath;
      item.size = this.copyIntoSandbox(stagedResult, stagedAttachment, MAX_IMAGE_BYTES).size;
      item.previewUri = fileUri.getUriFromPath(item.localPath);
      item.mime = resultInfo.mime;
      item.width = resultInfo.width;
      item.height = resultInfo.height;
      item.sliceCount = estimateLongImageSliceCount(resultInfo.width, resultInfo.height, operation.model.imageLimits(operation.row).maxSide);
      if (!ownerCurrent()) return;
      const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
        item.revision = draft.selectionRevision + 1;
        draft.selectionRevision = item.revision;
        draft.attachments = draft.attachments.concat([item]);
      }, ownerCurrent);
      stagedAttachment = '';
      if (!ownerCurrent()) return;
      this.selectionRevision = saved.selectionRevision;
      this.attachments = saved.attachments;
    } catch (error) {
      if (ownerCurrent()) this.errorKey = this.errorKeyFor(error as Object, 'preview_unavailable');
    } finally {
      editorPending = false;
      if (stagedSource) this.removeOwnedCopy(stagedSource);
      if (stagedResult) this.removeOwnedCopy(stagedResult);
      if (stagedAttachment) this.removeOwnedCopy(stagedAttachment);
      if (this.current(operation)) { this.busy = false; this.picking = false; }
    }
  }

  private fileSlots(attachments: ChatAttachment[]): number {
    return Math.max(0, MAX_FILES - attachments.filter((item: ChatAttachment) => item.kind === 'file').length);
  }

  /** Open the native document picker. Files are copied locally now and uploaded only by prepareSend. */
  async chooseFiles(): Promise<void> {
    const operation = this.capture();
    if (!operation || this.busy) return;
    if (this.fileSlots(this.attachments) === 0) {
      this.errorKey = 'chat_attachment_limit_reached';
      return;
    }
    this.busy = true;
    this.errorKey = '';
    let stagedPath: string = '';
    try {
      const options = new picker.DocumentSelectOptions();
      options.maxSelectNumber = this.fileSlots(this.attachments);
      this.picking = true;
      const uris = await new picker.DocumentViewPicker(operation.context).select(options);
      if (this.current(operation)) this.picking = false;
      if (!this.current(operation)) return;
      for (const uri of uris) {
        if (!this.current(operation)) return;
        const info = fileIo.statSync(uri);
        if (info.size <= 0) throw new Error('chat_attachment_file_read_failed');
        if (info.size > MAX_FILE_BYTES) throw new Error('chat_attachment_file_too_large');
        const item = new ChatAttachment();
        item.id = util.generateRandomUUID(); item.kind = 'file'; item.name = this.pickedName(uri);
        item.mime = attachmentMimeType(item.name);
        item.localPath = this.pathFor(item.id, item.name); stagedPath = item.localPath;
        const copied = this.copyIntoSandbox(uri, item.localPath, MAX_FILE_BYTES);
        item.size = copied.size;
        item.previewUri = '';
        item.status = 'selected';
        item.revision = ++this.selectionRevision;
        const storage = await this.openStorage(operation.context);
        if (!this.current(operation)) { this.removeOwnedCopy(item.localPath); stagedPath = ''; return; }
        const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
          if (this.fileSlots(draft.attachments) === 0) throw new Error('chat_attachment_limit_reached');
          item.revision = Math.max(draft.selectionRevision + 1, item.revision); draft.selectionRevision = item.revision;
          draft.attachments = draft.attachments.concat([item]);
        });
        stagedPath = '';
        if (!this.current(operation)) return;
        this.selectionRevision = saved.selectionRevision; this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
      }
    } catch (error) {
      if (stagedPath) this.removeOwnedCopy(stagedPath);
      if (this.current(operation)) this.errorKey = this.errorKeyFor(error, 'chat_attachment_pick_failed');
    } finally { if (this.current(operation)) { this.busy = false; this.picking = false; } }
  }

  /** Attach validated local/shared URIs dropped onto the composer (SuperHub / system drag-and-drop). */
  async addDroppedUris(uris: readonly string[], admit: () => boolean = (): boolean => true): Promise<number> {
    const operation = this.capture();
    if (!operation || this.busy || uris.length === 0 || !admit()) return 0;
    const current = (): boolean => this.current(operation) && admit();
    this.busy = true;
    this.errorKey = '';
    let stagedPath: string = '';
    let addedCount = 0;
    const placeholders: ChatAttachment[] = uris.map((uri: string): ChatAttachment =>
      this.registerPreparingPlaceholder(this.pickedName(uri) || 'image', uri)
    );
    try {
      for (let i = 0; i < uris.length; i++) {
        const uri = uris[i];
        const placeholder = placeholders[i];
        if (!current()) return addedCount;
        if (this.consumePreparingCancelled(placeholder.id)) continue;
        const name = this.pickedName(uri);
        const id = placeholder.id;
        const localPath = this.pathFor(id, name);
        stagedPath = localPath;
        const copied = this.copyIntoSandbox(uri, localPath, MAX_IMAGE_BYTES);
        const item = new ChatAttachment();
        item.id = id;
        item.name = name;
        item.localPath = localPath;
        item.size = copied.size;
        item.status = 'selected';
        try {
          const decoded = await this.inspectImage(localPath);
          item.kind = 'image';
          item.mime = decoded.mime;
          item.width = decoded.width;
          item.height = decoded.height;
          item.sliceCount = estimateLongImageSliceCount(decoded.width, decoded.height, operation.model.imageLimits(operation.row).maxSide);
          item.previewUri = fileUri.getUriFromPath(localPath);
        } catch (_) {
          if (copied.size > MAX_FILE_BYTES) throw new Error('chat_attachment_file_too_large');
          item.kind = 'file';
          item.mime = attachmentMimeType(name);
          item.previewUri = '';
        }
        if (!current() || this.consumePreparingCancelled(placeholder.id)) {
          this.removeOwnedCopy(item.localPath); stagedPath = '';
          if (!current()) return addedCount;
          continue;
        }
        const storage = await this.openStorage(operation.context);
        if (!current() || this.consumePreparingCancelled(placeholder.id)) {
          this.removeOwnedCopy(item.localPath); stagedPath = '';
          if (!current()) return addedCount;
          continue;
        }
        const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
          if (item.kind === 'file' && this.fileSlots(draft.attachments) === 0) throw new Error('chat_attachment_limit_reached');
          item.revision = Math.max(draft.selectionRevision + 1, ++this.selectionRevision);
          draft.selectionRevision = item.revision;
          draft.attachments = draft.attachments.concat([item]);
        }, admit);
        stagedPath = '';
        if (!current()) return addedCount;
        this.selectionRevision = saved.selectionRevision;
        this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
        addedCount++;
      }
      return addedCount;
    } catch (error) {
      if (stagedPath) this.removeOwnedCopy(stagedPath);
      if (current()) this.errorKey = this.errorKeyFor(error, 'chat_attachment_pick_failed');
      return addedCount;
    } finally {
      for (let i = 0; i < placeholders.length; i++) this.dropPreparingPlaceholder(placeholders[i].id);
      if (this.current(operation)) this.busy = false;
    }
  }

  /** Remove one selected item and only its copy inside this model's own attachment directory. */
  async remove(id: string): Promise<void> {
    const preparingItem = this.attachments.find(
      (item: ChatAttachment) => item.id === id && item.status === ATTACHMENT_STATUS_PREPARING
    );
    if (preparingItem) {
      this.cancelledPreparingIds.add(id);
      this.attachments = this.attachments.filter((item: ChatAttachment) => item.id !== id);
      return;
    }
    if (this.demoMode) {
      if (this.busy) return;
      const removed = this.attachments.find((item: ChatAttachment) => item.id === id);
      if (!removed) return;
      this.attachments = this.attachments.filter((item: ChatAttachment) => item.id !== removed.id);
      this.removeDemoCopy(removed.localPath);
      this.errorKey = '';
      return;
    }
    const operation = this.capture();
    if (!operation || this.busy) return;
    const removed = this.attachments.find((item: ChatAttachment) => item.id === id);
    if (!removed) return;
    this.busy = true;
    try {
      const storage = await this.openStorage(operation.context);
      const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
        draft.attachments = draft.attachments.filter((item: ChatAttachment) => item.id !== removed.id || item.revision !== removed.revision);
      });
      if (this.current(operation)) this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
      this.removeOwnedCopy(removed.localPath);
      if (this.current(operation)) this.errorKey = '';
    } catch (_) { if (this.current(operation)) this.errorKey = 'chat_attachment_storage_unavailable'; }
    finally { if (this.current(operation)) this.busy = false; }
  }

  /** Attach or replace an image attachment from rendered annotation bytes (supports live and Demo modes). */
  async attachAnnotatedImageBytes(data: ArrayBuffer, mime: string, name: string, replaceId?: string, preparingId?: string,
    admit: () => boolean = (): boolean => true): Promise<ChatAttachment | undefined> {
    if (this.busy || !admit()) {
      if (preparingId) this.dropPreparingPlaceholder(preparingId);
      return undefined;
    }
    if (!data || !data.byteLength) {
      if (preparingId) this.dropPreparingPlaceholder(preparingId);
      this.errorKey = 'chat_attachment_file_read_failed';
      return undefined;
    }
    if (data.byteLength > MAX_IMAGE_BYTES) {
      if (preparingId) this.dropPreparingPlaceholder(preparingId);
      this.errorKey = 'chat_attachment_image_too_large';
      return undefined;
    }
    if (mime !== 'image/png' && mime !== 'image/jpeg') {
      if (preparingId) this.dropPreparingPlaceholder(preparingId);
      this.errorKey = 'chat_attachment_image_unsupported';
      return undefined;
    }
    const clean = this.cleanName(name || (mime === 'image/png' ? 'annotated.png' : 'annotated.jpg'));
    const activePreparingId = replaceId ? '' : (preparingId || this.registerPreparingPlaceholder(clean).id);
    if (this.demoMode || this.model?.demo) {
      const host = this.context, owner = this.model;
      if (!host || !owner) {
        if (activePreparingId) this.dropPreparingPlaceholder(activePreparingId);
        return undefined;
      }
      if (!this.demoDirectory) this.demoDirectory = this.demoCacheDirectory(host);
      const revision = this.openRevision, directory = this.demoDirectory;
      const generation = owner.connectionGeneration(), scope = this.scope, target = this.modelTarget;
      const current = (): boolean => this.demoMode && this.openRevision === revision && this.model === owner &&
        owner.owns(generation, scope) && owner.target() === target && admit();
      this.demoMode = true;
      this.busy = true;
      this.errorKey = '';
      let stagedPath = '';
      try {
        const id = activePreparingId || util.generateRandomUUID();
        const localPath = this.demoDirectory + '/' + id + '.' + attachmentExtension(clean);
        stagedPath = localPath;
        const size = this.writeBytesToDirectory(data, localPath, this.demoDirectory, MAX_IMAGE_BYTES);
        const info = await this.inspectImage(localPath);
        if (!current() || (activePreparingId && this.consumePreparingCancelled(activePreparingId))) {
          this.removeDemoCopy(localPath, directory);
          stagedPath = '';
          return undefined;
        }
        const item = new ChatAttachment();
        item.id = id;
        item.kind = 'image';
        item.name = clean;
        item.localPath = localPath;
        item.previewUri = fileUri.getUriFromPath(localPath);
        item.mime = info.mime;
        item.width = info.width;
        item.height = info.height;
        item.sliceCount = estimateLongImageSliceCount(info.width, info.height, this.model ? this.model.imageLimits(this.row || this.model.selected).maxSide : 1600);
        item.size = size;
        item.status = 'selected';
        item.revision = ++this.selectionRevision;
        stagedPath = '';
        if (replaceId) {
          const idx = this.attachments.findIndex((entry: ChatAttachment) => entry.id === replaceId);
          if (idx >= 0) {
            const oldPath = this.attachments[idx].localPath;
            const next = this.attachments.slice();
            next[idx] = item;
            this.attachments = next;
            this.removeDemoCopy(oldPath);
            return item;
          }
        }
        if (activePreparingId) {
          const idx = this.attachments.findIndex((entry: ChatAttachment) => entry.id === activePreparingId);
          if (idx >= 0) {
            const next = this.attachments.slice();
            next[idx] = item;
            this.attachments = next;
            return item;
          }
        }
        this.attachments = this.attachments.concat([item]);
        return item;
      } catch (error) {
        if (stagedPath) this.removeDemoCopy(stagedPath, directory);
        if (current()) this.errorKey = this.errorKeyFor(error as Object, 'chat_attachment_image_unsupported');
        return undefined;
      } finally {
        if (this.openRevision === revision) {
          if (activePreparingId) this.dropPreparingPlaceholder(activePreparingId);
          this.busy = false;
        }
      }
    }

    const operation = this.capture();
    if (!operation) {
      if (activePreparingId) this.dropPreparingPlaceholder(activePreparingId);
      return undefined;
    }
    this.busy = true;
    this.errorKey = '';
    let stagedPath = '';
    let replacedOldPath = '';
    try {
      const id = activePreparingId || util.generateRandomUUID();
      const localPath = this.pathFor(id, clean);
      stagedPath = localPath;
      const size = this.writeOwnedBytes(data, localPath, MAX_IMAGE_BYTES);
      const info = await this.inspectImage(localPath);
      if (!this.current(operation) || !admit() || (activePreparingId && this.consumePreparingCancelled(activePreparingId))) return undefined;
      const item = new ChatAttachment();
      item.id = id;
      item.kind = 'image';
      item.name = clean;
      item.localPath = localPath;
      item.previewUri = fileUri.getUriFromPath(localPath);
      item.mime = info.mime;
      item.width = info.width;
      item.height = info.height;
      item.sliceCount = estimateLongImageSliceCount(info.width, info.height, operation.model.imageLimits(operation.row).maxSide);
      item.size = size;
      item.status = 'selected';
      const storage = await this.openStorage(operation.context);
      if (!this.current(operation) || !admit() || (activePreparingId && this.consumePreparingCancelled(activePreparingId))) return undefined;
      const saved = await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
        if (replaceId) {
          const idx = draft.attachments.findIndex((entry: ChatAttachment) => entry.id === replaceId);
          if (idx >= 0) {
            replacedOldPath = draft.attachments[idx].localPath;
            item.revision = Math.max(draft.selectionRevision + 1, ++this.selectionRevision);
            draft.selectionRevision = item.revision;
            draft.attachments = draft.attachments.map((entry: ChatAttachment, i: number) => i === idx ? item : entry);
            return;
          }
        }
        item.revision = Math.max(draft.selectionRevision + 1, ++this.selectionRevision);
        draft.selectionRevision = item.revision;
        draft.attachments = draft.attachments.concat([item]);
      }, admit);
      stagedPath = '';
      if (replacedOldPath) this.removeOwnedCopy(replacedOldPath);
      if (!this.current(operation) || !admit()) return undefined;
      this.selectionRevision = saved.selectionRevision;
      this.attachments = this.mergeWithRemainingPreparing(saved.attachments);
      return saved.attachments.find((entry: ChatAttachment) => entry.id === item.id) || item;
    } catch (error) {
      if (this.current(operation) && admit()) this.errorKey = this.errorKeyFor(error as Object, 'chat_attachment_image_unsupported');
      return undefined;
    } finally {
      if (activePreparingId) this.dropPreparingPlaceholder(activePreparingId);
      if (stagedPath) this.removeOwnedCopy(stagedPath);
      if (this.current(operation)) this.busy = false;
    }
  }

  /** Read raw bytes of an existing image/file attachment in the app sandbox or Demo cache. */
  readAttachmentBytes(id: string): ArrayBuffer | undefined {
    const item = this.attachments.find((entry: ChatAttachment) => entry.id === id);
    if (!item || !item.localPath) return undefined;
    if (!this.ownedPath(item.localPath) && !this.demoOwnedPath(item.localPath)) return undefined;
    try {
      return this.readSandboxFile(item.localPath, MAX_IMAGE_BYTES);
    } catch (_) {
      return undefined;
    }
  }

  /** Prepare images and upload files for this exact target. Uploads are explicit and never auto-retried if uncertain. */
  async prepareSend(text: string, admit?: () => boolean): Promise<PreparedAttachmentSend> {
    const operation = this.capture();
    if (!operation || this.busy || admit && !admit()) throw new Error('chat_attachment_target_unavailable');
    if (!operation.model.canSend()) throw new Error('chat_attachment_offline');
    const repository = operation.model.repo();
    this.busy = true;
    this.errorKey = '';
    const selected = this.selectionSnapshot();
    try {
      if (this.byteLength(text) > TEXT_LIMIT) throw new Error('chat_attachment_request_too_large');
      const storage = await this.openStorage(operation.context);
      const storageEpoch = storage.revision(this.key(operation.target));
      const latest = await this.changeDraft(operation.target, storage, (_draft: AttachmentDraft): void => {});
      if (!this.connected(operation, repository) || selected.length !== latest.attachments.length ||
        !selected.every((item: AttachmentRevision) => latest.attachments.some((saved: ChatAttachment) => saved.id === item.id && saved.revision === item.revision))) {
        throw new Error('chat_attachment_selection_changed');
      }
      const snapshot = new AttachmentSendSnapshot();
      snapshot.target = operation.target; snapshot.selectionRevision = latest.selectionRevision;
      snapshot.attachments = selected;
      const limits = operation.model.imageLimits(operation.row);
      const imagePayloads: ChatImagePayload[] = [];
      const sliceNotes: LongImageSliceNoteSpec[] = [];
      const filePaths: string[] = [];
      let base64Room = limits.requestBytes - PICTURE_BODY_ROOM;
      let countOverflow = false, sizeOverflow = false;
      for (const item of latest.attachments) {
        if (admit && !admit()) throw new Error('chat_attachment_target_unavailable');
        if (!this.connected(operation, repository)) throw new Error('scope_changed');
        if (item.kind === 'image') {
          // Reevaluate unsent photos against this selection and the hub's current limits.
          if (item.status === 'selected' || item.status === 'failed') {
            // Inspect disk metadata once so stale draft dimensions are repaired durably in both directions.
            const disk = await this.inspectImage(item.localPath);
            if (disk.mime !== item.mime) throw new Error('chat_attachment_image_unsupported');
            const diskSliceCount = estimateLongImageSliceCount(disk.width, disk.height, limits.maxSide);
            if (item.width !== disk.width || item.height !== disk.height || item.sliceCount !== diskSliceCount) {
              item.width = disk.width;
              item.height = disk.height;
              item.sliceCount = diskSliceCount;
              await this.replaceItemAndSave(operation, item);
            }
            // Long scrolling screenshots (> 2:1 and still past maxSide) travel as ordered JPEG slices (#35106).
            const handledAsLong = shouldSliceLongImage(disk.width, disk.height, limits.maxSide);
            if (handledAsLong) {
              const room: LongImageSliceRoom = {
                count: Math.max(0, limits.perMessage - imagePayloads.length),
                bytes: Math.max(0, base64Room)
              };
              let choice: LongImageSliceChoice | undefined;
              if (room.count >= 1 && room.bytes >= 4) {
                choice = await ChatAttachments.encodeLongImageSlices(item.localPath, item.mime, limits, room);
              }
              if (choice && (choice.kind === 'all' || choice.kind === 'prefix')) {
                if (item.overflowReason !== '') {
                  item.overflowReason = '';
                  await this.replaceItemAndSave(operation, item);
                }
                for (let s = 0; s < choice.slices.length; s++) {
                  const sl = choice.slices[s];
                  imagePayloads.push(new ChatImagePayload(sl.mime, sl.data));
                  base64Room -= sl.data.length;
                }
                sliceNotes.push({ attached: choice.slices.length, total: choice.total });
                continue;
              }
              const sliceOverflowReason = choice && choice.why ? choice.why : (room.count < 1 ? 'count' : 'bytes');
              if (item.overflowReason !== sliceOverflowReason) {
                item.overflowReason = sliceOverflowReason;
                await this.replaceItemAndSave(operation, item);
              }
            } else {
              const overCount = imagePayloads.length >= limits.perMessage;
              let encoded: EncodedAttachmentImage | undefined;
              if (!overCount && base64Room >= 4) {
                encoded = await this.encodeImage(item, limits);
              }
              const fits = encoded !== undefined && 4 * Math.ceil(encoded.data.byteLength / 3) <= base64Room;
              const reason = overCount ? 'count' : fits ? '' : 'bytes';
              if (item.overflowReason !== reason) {
                item.overflowReason = reason;
                await this.replaceItemAndSave(operation, item);
              }
              if (fits && encoded) {
                const base64 = new util.Base64Helper().encodeToStringSync(new Uint8Array(encoded.data));
                imagePayloads.push(new ChatImagePayload(encoded.mime, base64));
                base64Room -= base64.length;
                continue;
              }
            }
          }
          // A ready item keeps the cause it was uploaded for: an inline-impossible photo (no upload_attachment
          // feature) has no reason and must not gain a false "too large" notice on every retry (review P1).
          if (item.overflowReason === 'count') countOverflow = true;
          else if (item.overflowReason === 'bytes') sizeOverflow = true;
        }
        filePaths.push(await this.uploadAttachment(item, operation, repository, storage, storageEpoch, admit));
      }
      if (!this.connected(operation, repository)) throw new Error('scope_changed');
      if (admit && !admit()) throw new Error('chat_attachment_target_unavailable');
      let messageText = this.appendPaths(text, filePaths);
      for (let i = 0; i < sliceNotes.length; i++) {
        const note = sliceNotes[i];
        messageText = appendLongImageSliceNote(
          messageText,
          note.attached,
          note.total,
          tr('chat_long_image_note'),
          tr('chat_long_image_note_partial')
        );
      }
      if (this.byteLength(messageText) > TEXT_LIMIT || this.requestBytes(messageText, imagePayloads) > limits.requestBytes)
        throw new Error('chat_attachment_request_too_large');
      if (snapshot.attachments.length !== this.attachments.length || !snapshot.attachments.every((item: AttachmentRevision) =>
        this.attachments.some((selected: ChatAttachment) => selected.id === item.id && selected.revision === item.revision))) throw new Error('chat_attachment_selection_changed');
      const prepared = new PreparedAttachmentSend();
      prepared.target = operation.target; prepared.modelTarget = operation.modelTarget; prepared.scope = operation.scope;
      prepared.generation = operation.generation; prepared.row = operation.row; prepared.repository = repository;
      prepared.text = messageText; prepared.images = imagePayloads; prepared.snapshot = snapshot;
      if (countOverflow && sizeOverflow) prepared.overflowNoticeKey = 'chat_attachment_photos_count_size_as_files';
      else if (countOverflow) prepared.overflowNoticeKey = 'chat_attachment_photos_count_as_files';
      else if (sizeOverflow) prepared.overflowNoticeKey = 'chat_attachment_photos_size_as_files';
      return prepared;
    } catch (error) {
      if (this.current(operation)) this.errorKey = this.errorKeyFor(error, 'chat_attachment_send_failed');
      throw this.asError(error, 'chat_attachment_send_failed');
    } finally { if (this.current(operation)) this.busy = false; }
  }

  /** Clear only revisions captured by a successfully sent payload. */
  async committed(snapshot: AttachmentSendSnapshot, valid: () => boolean = (): boolean => true): Promise<boolean> {
    if (!valid()) return false;
    const storage = this.storage;
    if (!snapshot || !snapshot.target || snapshot.attachments.length === 0) return true;
    if (!storage) return false;
    for (const instance of ChatAttachments.instances) if (instance.opened && instance.target === snapshot.target) {
      instance.attachments = instance.attachments.filter((item: ChatAttachment) => !snapshot.attachments.some((captured: AttachmentRevision) => captured.id === item.id && captured.revision === item.revision));
      instance.busy = true;
    }
    try {
      const removed: ChatAttachment[] = [];
      const saved = await this.changeDraft(snapshot.target, storage, (draft: AttachmentDraft): void => {
        draft.attachments = draft.attachments.filter((item: ChatAttachment) => {
          const exact = snapshot.attachments.some((captured: AttachmentRevision) => captured.id === item.id && captured.revision === item.revision);
          if (exact) removed.push(item);
          return !exact;
        });
      }, valid);
      if (!valid()) return false;
      const keep = saved.attachments;
      const currentTarget = this.opened && this.target === snapshot.target;
      if (currentTarget) this.attachments = keep;
      for (const item of removed) this.removeOwnedCopy(item.localPath);
      for (const instance of ChatAttachments.instances) if (instance.opened && instance.target === snapshot.target) { instance.errorKey = ''; instance.busy = false; }
      return true;
    } catch (_) {
      if (!valid()) return false;
      for (const instance of ChatAttachments.instances) if (instance.opened && instance.target === snapshot.target) { instance.errorKey = 'chat_attachment_storage_unavailable'; instance.busy = true; }
      return false;
    }
  }

  private capture(): AttachmentOperation | undefined {
    if (!this.opened || !this.model || !this.context || !this.row || !this.target) return undefined;
    return new AttachmentOperation(this.model, this.context, this.row, this.modelTarget, this.scope,
      this.model.connectionGeneration(), this.target, this.openRevision);
  }

  private current(operation: AttachmentOperation): boolean {
    return this.opened && this.openRevision === operation.openRevision && this.model === operation.model &&
      this.target === operation.target && operation.model.scope() === operation.scope &&
      operation.model.target() === operation.modelTarget && operation.model.target(operation.row) === operation.modelTarget;
  }

  private receivedOwnerCurrent(operation: AttachmentOperation, expectedTarget: string, expectedScope: string,
    expectedGeneration: number, expectedHub: string): boolean {
    const model = operation.model;
    return this.current(operation) && operation.modelTarget === expectedTarget && operation.scope === expectedScope &&
      operation.generation === expectedGeneration && model.connectionGeneration() === expectedGeneration &&
      model.scope() === expectedScope && model.target() === expectedTarget && model.owns(expectedGeneration, expectedScope) &&
      (model.profile.hubId || model.profile.id) === expectedHub;
  }

  private connected(operation: AttachmentOperation, repository: HubRepository): boolean {
    if (!this.current(operation) || !operation.model.owns(operation.generation, operation.scope) || !operation.model.canSend()) return false;
    try { return operation.model.repo() === repository; } catch (_) { return false; }
  }

  private ensureDirectory(directory: string): void {
    try { fileIo.statSync(directory); }
    catch (_) { fileIo.mkdirSync(directory, true); }
  }

  private ensureStorageDirectory(): void {
    this.ensureDirectory(this.storageDirectory);
  }

  private pathFor(id: string, name: string): string { return this.storageDirectory + '/' + id + '.' + attachmentExtension(name); }

  private ownedPath(path: string): boolean {
    return !!this.storageDirectory && path.startsWith(this.storageDirectory + '/') && isAttachmentCopyName(path.substring(this.storageDirectory.length + 1));
  }

  private demoOwnedPath(path: string, directory: string = this.demoDirectory): boolean {
    return !!directory && path.startsWith(directory + '/') && isAttachmentCopyName(path.substring(directory.length + 1));
  }

  private removeOwnedCopy(path: string): void {
    if (!this.ownedPath(path)) return;
    try { fileIo.unlinkSync(path); } catch (_) { /* An already removed attachment copy is safe. */ }
  }

  private removeDemoCopy(path: string, directory: string = this.demoDirectory): void {
    if (!this.demoOwnedPath(path, directory)) return;
    try { fileIo.unlinkSync(path); } catch (_) { /* An already removed demo attachment copy is safe. */ }
  }

  private writeBytesToDirectory(data: ArrayBuffer, destination: string, directory: string, limit: number): number {
    if (!directory || !destination.startsWith(directory + '/') || !isAttachmentCopyName(destination.substring(directory.length + 1)) || !data.byteLength) {
      throw new Error('chat_attachment_file_read_failed');
    }
    if (data.byteLength > limit) throw new Error('chat_attachment_image_too_large');
    this.ensureDirectory(directory);
    let outputFd = -1;
    try {
      const output = fileIo.openSync(destination, fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.CREATE | fileIo.OpenMode.TRUNC);
      outputFd = output.fd;
      let offset = 0;
      while (offset < data.byteLength) {
        const length = Math.min(COPY_CHUNK_BYTES, data.byteLength - offset);
        const chunk = data.slice(offset, offset + length);
        const written = fileIo.writeSync(outputFd, chunk, { length: length });
        if (written !== length) throw new Error('chat_attachment_file_read_failed');
        offset += length;
      }
      return offset;
    } catch (error) {
      try { fileIo.unlinkSync(destination); } catch (_) {}
      throw this.asError(error as Object, 'chat_attachment_file_read_failed');
    } finally { if (outputFd >= 0) fileIo.closeSync(outputFd); }
  }

  private writeOwnedBytes(data: ArrayBuffer, destination: string, limit: number): number {
    if (!this.ownedPath(destination) || !data.byteLength) throw new Error('chat_attachment_file_read_failed');
    return this.writeBytesToDirectory(data, destination, this.storageDirectory, limit);
  }

  private copyIntoSandbox(source: string, destination: string, limit: number): CopiedFile {
    const info = fileIo.statSync(source);
    if (!Number.isSafeInteger(info.size) || info.size <= 0) throw new Error('chat_attachment_file_read_failed');
    if (info.size > limit) throw new Error(limit === MAX_FILE_BYTES ? 'chat_attachment_file_too_large' : 'chat_attachment_image_too_large');
    this.ensureStorageDirectory();
    const input = fileIo.openSync(source, fileIo.OpenMode.READ_ONLY);
    let outputFd: number = -1;
    try {
      const output = fileIo.openSync(destination, fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.CREATE | fileIo.OpenMode.TRUNC);
      outputFd = output.fd;
      let copied = 0;
      while (copied < info.size) {
        const length = Math.min(COPY_CHUNK_BYTES, info.size - copied);
        const chunk = new ArrayBuffer(length);
        const read = fileIo.readSync(input.fd, chunk, { length: length });
        if (read <= 0 || read > length) throw new Error('chat_attachment_file_read_failed');
        const data = read === length ? chunk : chunk.slice(0, read);
        const written = fileIo.writeSync(outputFd, data, { length: read });
        if (written !== read) throw new Error('chat_attachment_file_read_failed');
        copied += read;
      }
      if (copied !== info.size) throw new Error('chat_attachment_file_read_failed');
      return { size: copied };
    } catch (error) {
      this.removeOwnedCopy(destination);
      throw this.asError(error, 'chat_attachment_file_read_failed');
    } finally {
      if (outputFd >= 0) fileIo.closeSync(outputFd);
      fileIo.closeSync(input.fd);
    }
  }

  private readOwnedFile(path: string, limit: number): ArrayBuffer {
    if (!this.ownedPath(path)) throw new Error('chat_attachment_file_read_failed');
    return this.readSandboxFile(path, limit);
  }

  private readSandboxFile(path: string, limit: number): ArrayBuffer {
    const stat = fileIo.statSync(path);
    if (!Number.isSafeInteger(stat.size) || stat.size <= 0) throw new Error('chat_attachment_file_read_failed');
    if (stat.size > limit) throw new Error('chat_attachment_file_too_large');
    const file = fileIo.openSync(path, fileIo.OpenMode.READ_ONLY);
    try {
      const data = new ArrayBuffer(stat.size);
      let offset = 0;
      while (offset < stat.size) {
        const chunk = new ArrayBuffer(Math.min(COPY_CHUNK_BYTES, stat.size - offset));
        const read = fileIo.readSync(file.fd, chunk, { length: chunk.byteLength });
        if (read <= 0) throw new Error('chat_attachment_file_read_failed');
        new Uint8Array(data, offset, read).set(new Uint8Array(chunk, 0, read));
        offset += read;
      }
      if (offset !== stat.size) throw new Error('chat_attachment_file_read_failed');
      return data;
    } finally { fileIo.closeSync(file.fd); }
  }

  private async inspectImage(path: string): Promise<DecodedAttachmentImage> {
    let source: image.ImageSource | undefined;
    try {
      source = image.createImageSource(path);
      const info = await source.getImageInfo();
      if (info.mimeType !== 'image/jpeg' && info.mimeType !== 'image/png') throw new Error('chat_attachment_image_unsupported');
      if (!Number.isSafeInteger(info.size.width) || !Number.isSafeInteger(info.size.height) || info.size.width <= 0 || info.size.height <= 0 ||
        info.size.width * info.size.height > MAX_IMAGE_PIXELS) throw new Error('chat_attachment_image_too_large');
      return { mime: info.mimeType, width: info.size.width, height: info.size.height };
    } catch (error) {
      if (error instanceof Error && error.message.startsWith('chat_attachment_')) throw error;
      throw new Error('chat_attachment_image_unsupported');
    } finally { await source?.release(); }
  }

  private async uploadAttachment(item: ChatAttachment, operation: AttachmentOperation, repository: HubRepository,
    storage: LocalStore, epoch: number, admit?: () => boolean): Promise<string> {
    if (item.status === 'unknown' || item.status === 'uploading' || (item.status === 'ready' && !item.remotePath))
      throw new Error('chat_attachment_upload_unknown');
    if (item.status === 'ready') return item.remotePath;
    const valid = (): boolean => (!admit || admit()) && this.connected(operation, repository);
    if (!valid()) throw new Error('chat_attachment_offline');
    const limit = item.kind === 'image' ? MAX_IMAGE_BYTES : MAX_FILE_BYTES;
    const bytes = this.readOwnedFile(item.localPath, limit);
    const uploading = this.copyAttachment(item); uploading.status = 'uploading';
    await this.replaceItemAndSave(operation, uploading);
    let receipt: Record<string, Object>;
    try {
      if (!valid()) throw new Error('chat_attachment_offline');
      const path = '/api/v1/machines/' + encodeURIComponent(operation.row.machine) + '/files?name=' +
        encodeURIComponent(item.name);
      const features = operation.model.features;
      let destination = 'terminal';
      if (Wire.text(operation.row.data(), 'space') === 'health') destination = 'health';
      else if (item.kind === 'image') destination = !features.length || features.includes('upload_attachment') ? 'attachment' : '';
      try {
        receipt = await repository.upload(destination ? path + '&dest=' + destination : path, bytes, valid, limit);
      } catch (error) {
        // A hub predating chat uploads can reject the destination before accepting any bytes.
        if (destination !== 'attachment' || !(error instanceof HttpFailure) || error.status !== 400 ||
          error.code !== 'unknown_upload_destination' || error.resultUnknown || error.resultPending || !valid()) {
          throw error instanceof Error ? error : this.asError(error, 'chat_attachment_upload_failed');
        }
        receipt = await repository.upload(path, bytes, valid, limit);
      }
    } catch (error) {
      const failed = this.copyAttachment(item);
      failed.status = this.uncertain(error) ? 'unknown' : 'failed';
      await this.settleUpload(operation, repository, storage, epoch, failed);
      if (failed.status === 'unknown') throw new Error('chat_attachment_upload_unknown');
      throw this.asError(error, 'chat_attachment_upload_failed');
    }
    const ready = this.copyAttachment(item);
    ready.remotePath = Wire.text(receipt, 'path'); ready.remoteName = Wire.text(receipt, 'name');
    ready.status = this.absoluteRemotePath(ready.remotePath) && ready.remoteName ? 'ready' : 'unknown';
    await this.settleUpload(operation, repository, storage, epoch, ready);
    if (ready.status !== 'ready') throw new Error('chat_attachment_upload_unknown');
    return ready.remotePath;
  }

  /** The same native decoder, size ceiling and JPEG packing used for newly picked pictures. */
  static async forwardImage(bytes: ArrayBuffer): Promise<ChatImagePayload> {
    const fallback = new ImageLimits();
    const encoded = await ChatAttachments.encodeSource(image.createImageSource(bytes), '',
      Math.floor((fallback.requestBytes - 200000) * 0.70 / fallback.perMessage), fallback.maxSide);
    if (!encoded) throw new Error('chat_attachment_image_unsupported');
    return new ChatImagePayload(encoded.mime, new util.Base64Helper().encodeToStringSync(new Uint8Array(encoded.data)));
  }

  private async encodeImage(item: ChatAttachment, limits: ImageLimits): Promise<EncodedAttachmentImage | undefined> {
    const source = image.createImageSource(item.localPath);
    let info: image.ImageInfo;
    try {
      info = await source.getImageInfo();
    } catch (_) {
      await source.release().catch((): void => {});
      throw new Error('chat_attachment_image_unsupported');
    }
    if (info.mimeType !== 'image/jpeg' && info.mimeType !== 'image/png' || info.mimeType !== item.mime ||
      info.size.width <= 0 || info.size.height <= 0 || info.size.width * info.size.height > MAX_IMAGE_PIXELS) {
      await source.release().catch((): void => {});
      throw new Error('chat_attachment_image_unsupported');
    }
    const maxDimension = Math.max(info.size.width, info.size.height);
    if (maxDimension <= limits.maxSide && item.size <= limits.imageBytes) {
      const data = this.readOwnedFile(item.localPath, limits.imageBytes);
      await source.release().catch((): void => {});
      return { mime: info.mimeType, data: data };
    }
    // encodeSource owns and releases the source. It resolves to undefined only for a valid photo whose
    // packed bytes still exceed the inline budget; decode/pack failures reject instead of becoming a file.
    return ChatAttachments.encodeSource(source, item.mime, limits.imageBytes, limits.maxSide);
  }

  private static async encodeSource(source: image.ImageSource, expectedMime: string, byteBudget: number,
    maxSide: number = 1600): Promise<EncodedAttachmentImage | undefined> {
    let packer: image.ImagePacker | undefined;
    let pixels: image.PixelMap | undefined;
    try {
      const info = await source.getImageInfo();
      if (expectedMime && (expectedMime !== 'image/jpeg' && expectedMime !== 'image/png' || info.mimeType !== expectedMime))
        throw new Error('chat_attachment_image_unsupported');
      if (info.size.width <= 0 || info.size.height <= 0 || info.size.width * info.size.height > MAX_IMAGE_PIXELS)
        throw new Error('chat_attachment_image_unsupported');
      const maxDimension = Math.max(info.size.width, info.size.height);
      packer = image.createImagePacker();
      const edge = Math.min(maxSide, maxDimension);
      const attempts = edge > 1280 ? 3 : 2;
      let packed = false;
      for (let attempt = 0; attempt < attempts; attempt++) {
        const scale = (attempt === 2 ? 1280 : edge) / maxDimension;
        const desired: AttachmentImageSize = {
          width: Math.max(1, Math.round(info.size.width * scale)),
          height: Math.max(1, Math.round(info.size.height * scale))
        };
        pixels = await source.createPixelMap({ desiredSize: desired });
        const data = await packer.packToData(pixels, { format: 'image/jpeg', quality: attempt === 0 ? 75 : 60 });
        await pixels.release(); pixels = undefined;
        if (data.byteLength > 0) {
          packed = true;
          if (data.byteLength <= byteBudget) return { mime: 'image/jpeg', data: data };
        }
      }
      if (!packed) throw new Error('chat_attachment_image_unsupported');
      // A picked photo that packs but cannot meet the hub's inline byte limit goes back as its untouched file.
      return undefined;
    } catch (error) {
      if (error instanceof Error && error.message.startsWith('chat_attachment_')) throw error;
      throw new Error('chat_attachment_image_unsupported');
    } finally {
      await pixels?.release();
      await packer?.release();
      await source?.release();
    }
  }

  private static async encodeLongImageSlices(
    path: string,
    expectedMime: string,
    limits: ImageLimits,
    room: LongImageSliceRoom
  ): Promise<LongImageSliceChoice | undefined> {
    let source: image.ImageSource | undefined;
    let packer: image.ImagePacker | undefined;
    try {
      source = image.createImageSource(path);
      const info = await source.getImageInfo();
      if (expectedMime && (expectedMime !== 'image/jpeg' && expectedMime !== 'image/png' || info.mimeType !== expectedMime)) {
        throw new Error('chat_attachment_image_unsupported');
      }
      if (info.size.width <= 0 || info.size.height <= 0 || info.size.width * info.size.height > MAX_IMAGE_PIXELS) {
        throw new Error('chat_attachment_image_unsupported');
      }
      if (!shouldSliceLongImage(info.size.width, info.size.height, limits.maxSide)) {
        return undefined;
      }
      const src = source;
      const pkr = image.createImagePacker();
      packer = pkr;
      const encoder = new util.Base64Helper();
      const choice = await chooseLongImageSlices(
        info.size.width,
        info.size.height,
        { maxSide: limits.maxSide, imageBytes: limits.imageBytes },
        room,
        async (rect: LongImageSliceRect, quality: number): Promise<EncodedLongImageSlice | null> => {
          let pixels: image.PixelMap | undefined;
          try {
            pixels = await src.createPixelMap({
              desiredRegion: {
                x: rect.sx,
                y: rect.sy,
                size: { width: rect.sw, height: rect.sh }
              },
              desiredSize: { width: rect.width, height: rect.height },
              cropAndScaleStrategy: image.CropAndScaleStrategy.CROP_FIRST
            });
            const data = await pkr.packToData(pixels, { format: 'image/jpeg', quality: quality });
            if (!data || data.byteLength <= 0) return null;
            const b64 = encoder.encodeToStringSync(new Uint8Array(data));
            return { mime: 'image/jpeg', data: b64, bytes: data.byteLength };
          } catch (_) {
            return null;
          } finally {
            if (pixels) {
              try { await pixels.release(); } catch (_) {}
            }
          }
        }
      );
      if (!choice) throw new Error('chat_attachment_image_unsupported');
      return choice;
    } catch (error) {
      if (error instanceof Error && error.message.startsWith('chat_attachment_')) throw error;
      throw new Error('chat_attachment_image_unsupported');
    } finally {
      if (packer) {
        try { await packer.release(); } catch (_) {}
      }
      if (source) {
        try { await source.release(); } catch (_) {}
      }
    }
  }

  private byteLength(text: string): number { return util.TextEncoder.create('utf-8').encodeInto(text).byteLength; }

  private requestBytes(text: string, images: ChatImagePayload[]): number {
    const body = Wire.payload(['text', 'client_msg_id'], [text, '00000000-0000-0000-0000-000000000000']);
    if (images.length > 0) body['images'] = images.map((item: ChatImagePayload): Object =>
      Wire.payload(['mime', 'data'], [item.mime, '']));
    // Base64 needs no JSON escaping. Count it without making another full copy of the message.
    return this.byteLength(JSON.stringify(body)) + images.reduce((sum: number, item: ChatImagePayload) => sum + item.data.length, 0);
  }

  private appendPaths(text: string, paths: string[]): string {
    if (paths.length === 0) return text;
    const refs = paths.map((path: string) => this.quotePath(path)).join(' ');
    const base = text.trimEnd();
    return base ? base + ' ' + refs : refs;
  }

  private quotePath(path: string): string {
    if (!/[\s'\"]/.test(path)) return path;
    return "'" + path.replace(/'/g, "'\\''") + "'";
  }

  private absoluteRemotePath(path: string): boolean { return path.startsWith('/') || /^[A-Za-z]:[\\/]/.test(path); }

  private uncertain(error: Object): boolean {
    const value = error as Record<string, Object>;
    return value['resultUnknown'] === true || value['resultPending'] === true;
  }

  private errorKeyFor(error: Object, fallback: string): string {
    if (!(error instanceof Error)) return fallback;
    const known = [
      'chat_attachment_image_unsupported', 'chat_attachment_image_too_large', 'chat_attachment_file_too_large',
      'chat_attachment_file_read_failed', 'chat_attachment_upload_unknown', 'chat_attachment_storage_unavailable',
      'chat_attachment_request_too_large', 'chat_attachment_limit_reached', 'chat_attachment_target_unavailable',
      'chat_attachment_offline', 'chat_attachment_selection_changed', 'scope_changed'
    ];
    if (known.includes(error.message)) return error.message === 'scope_changed' ? 'chat_attachment_target_unavailable' : error.message;
    const value = error as UploadOutcomeFlags;
    if (value.resultUnknown === true || value.resultPending === true) return 'chat_attachment_upload_unknown';
    return fallback;
  }

  private asError(value: Object, fallback: string): Error {
    if (value instanceof Error) return value;
    return new Error(fallback);
  }

  private cleanName(value: string): string {
    const cleaned = value.replace(/[\\/\u0000-\u001f\u007f]/g, '_').trim().slice(0, 255);
    return cleaned || 'upload';
  }

  private pickedName(uri: string): string {
    try { return this.cleanName(new fileUri.FileUri(uri).name); }
    catch (_) {
      const leaf = uri.substring(uri.lastIndexOf('/') + 1).split('?')[0];
      try { return this.cleanName(decodeURIComponent(leaf)); } catch (_) { return this.cleanName(leaf); }
    }
  }

  private copyAttachment(item: ChatAttachment): ChatAttachment {
    const copy = new ChatAttachment();
    copy.id = item.id; copy.kind = item.kind; copy.name = item.name; copy.localPath = item.localPath;
    copy.previewUri = item.previewUri; copy.mime = item.mime; copy.size = item.size; copy.width = item.width;
    copy.height = item.height; copy.status = item.status; copy.remotePath = item.remotePath;
    copy.remoteName = item.remoteName; copy.overflowReason = item.overflowReason; copy.revision = item.revision;
    copy.sliceCount = item.sliceCount;
    return copy;
  }

  private async replaceItemAndSave(operation: AttachmentOperation, replacement: ChatAttachment): Promise<void> {
    if (!this.current(operation)) throw new Error('scope_changed');
    const storage = await this.openStorage(operation.context);
    if (!this.current(operation)) throw new Error('scope_changed');
    await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
      const found = draft.attachments.find((item: ChatAttachment) => item.id === replacement.id && item.revision === replacement.revision);
      if (!found) throw new Error('chat_attachment_selection_changed');
      if (found.status !== 'selected' && found.status !== 'failed') throw new Error('chat_attachment_selection_changed');
      draft.attachments = draft.attachments.map((item: ChatAttachment) => item.id === replacement.id && item.revision === replacement.revision ? replacement : item);
    });
    // changeDraft has published the marker to the views that still own it. The caller now either uploads or settles it.
  }

  /** Settle only the captured file revision, even after its view has detached. */
  private async settleUpload(operation: AttachmentOperation, repository: HubRepository, storage: LocalStore,
    epoch: number, replacement: ChatAttachment): Promise<void> {
    const valid = (): boolean => {
      if (!storage.accepts(this.key(operation.target), epoch) ||
        operation.model.target(operation.row) !== operation.modelTarget) return false;
      // A reconnect before dispatch still leaves a retryable local draft under the same pairing.
      if (replacement.status === 'failed' && operation.model.scope() === operation.scope &&
        operation.model.pairingRevision() === operation.pairingRevision) return true;
      if (!operation.model.owns(operation.generation, operation.scope)) return false;
      try { return operation.model.repo() === repository; } catch (_) { return false; }
    };
    await this.changeDraft(operation.target, storage, (draft: AttachmentDraft): void => {
      if (!draft.attachments.some((item: ChatAttachment) => item.id === replacement.id && item.revision === replacement.revision))
        throw new Error('chat_attachment_selection_changed');
      draft.attachments = draft.attachments.map((item: ChatAttachment) => item.id === replacement.id && item.revision === replacement.revision ? replacement : item);
    }, valid);
  }

  private async changeDraft(target: string, storage: LocalStore, change: (draft: AttachmentDraft) => void, admit: () => boolean = (): boolean => true): Promise<AttachmentDraft> {
    const epoch = storage.revision(this.key(target));
    const valid = (): boolean => admit() && storage.accepts(this.key(target), epoch);
    let result = new AttachmentDraft();
    const previous = ChatAttachments.transactions.get(target) || Promise.resolve();
    const work = previous.catch(() => {}).then(async (): Promise<void> => {
      if (!valid()) throw new Error('scope_changed');
      await this.waitForPendingWrite(target);
      result = this.decodeDraft(await storage.get(this.key(target)), target);
      if (!valid()) throw new Error('scope_changed');
      change(result);
      await this.saveDraft(target, result.selectionRevision, result.attachments, storage, epoch, admit);
      if (!storage.accepts(this.key(target), epoch)) throw new Error('scope_changed');
      if (admit()) {
        for (const instance of ChatAttachments.instances) {
          const owner = instance.capture();
          if (instance.target === target && owner && instance.current(owner)) {
            instance.selectionRevision = result.selectionRevision;
            instance.attachments = instance.mergeWithRemainingPreparing(
              result.attachments.map((item: ChatAttachment) => instance.copyAttachment(item))
            );
          }
        }
      }
    });
    const tail = work.catch(() => {});
    ChatAttachments.transactions.set(target, tail);
    try { await work; } finally { if (ChatAttachments.transactions.get(target) === tail) ChatAttachments.transactions.delete(target); }
    return result;
  }

  private async saveDraft(target: string, revision: number, attachments: ChatAttachment[], storage: LocalStore, epoch: number,
    admit: () => boolean = (): boolean => true): Promise<void> {
    let raw = '';
    if (attachments.length > 0) {
      const rows = attachments.map((item: ChatAttachment): Object => Wire.payload(
        ['id', 'kind', 'name', 'localPath', 'previewUri', 'mime', 'size', 'width', 'height', 'status', 'remotePath', 'remoteName', 'overflowReason', 'revision'],
        [item.id, item.kind, item.name, item.localPath, item.previewUri, item.mime, item.size, item.width, item.height,
          item.status, item.remotePath, item.remoteName, item.overflowReason, item.revision]));
      const record = Wire.payload(['target', 'selectionRevision', 'attachments'], [target, revision, rows]);
      raw = JSON.stringify(record);
      if (raw.length > Wire.maxBytes) throw new Error('chat_attachment_limit_reached');
    }
    await this.queueDraftWrite(target, raw, storage, epoch, admit);
  }

  /** Pin the actual collection before the clipboard read, including a same-owner close and reopen. */
  capturePasteOwner(owner: ClientModel, admit?: () => boolean): () => boolean {
    const revision = this.openRevision, target = this.modelTarget, scope = this.scope;
    const generation = owner.connectionGeneration();
    return (): boolean => revision === this.openRevision && this.model === owner && (this.opened || this.demoMode) &&
      !this.restoring && owner.owns(generation, scope) && owner.target() === target && (!admit || admit());
  }

  /** Pack a pasted PixelMap from the system pasteboard as PNG and attach it cleanly inside sandbox storage. */
  async attachPastedPixelMap(pixelMap: Object, admit?: () => boolean): Promise<boolean> {
    const pm = pixelMap as image.PixelMap;
    if (!pm || !this.model) return false;
    const revision = this.openRevision, current = this.capturePasteOwner(this.model, admit);
    if (!current()) return false;
    const placeholder = this.registerPreparingPlaceholder('pasted.png');
    const cancelled = (): boolean => {
      if (current() && !this.consumePreparingCancelled(placeholder.id)) return false;
      if (revision === this.openRevision) this.dropPreparingPlaceholder(placeholder.id);
      return true;
    };
    const task = this.pasteQueue.catch(() => false).then(async (): Promise<boolean> => {
      if (cancelled()) return false;
      let packer: image.ImagePacker | undefined;
      try {
        packer = image.createImagePacker();
        const pngBytes = await packer.packToData(pm, { format: 'image/png', quality: 92 });
        const deadline = Date.now() + 10000;
        while (this.busy && Date.now() < deadline) {
          if (cancelled()) return false;
          await new Promise<void>((resolve: () => void) => { setTimeout(resolve, 25); });
        }
        if (cancelled()) return false;
        const attached = await this.attachAnnotatedImageBytes(pngBytes, 'image/png', 'pasted.png', undefined, placeholder.id, current);
        return !!attached && current();
      } catch (error) {
        if (cancelled()) return false;
        this.dropPreparingPlaceholder(placeholder.id);
        this.errorKey = this.errorKeyFor(error as Object, 'chat_attachment_image_unsupported');
        return false;
      } finally {
        try { await packer?.release(); } catch (_) {}
      }
    });
    this.pasteQueue = task.catch(() => false);
    return task;
  }

  private decodeDraft(raw: string, target: string): AttachmentDraft {
    const draft = new AttachmentDraft(); draft.target = target;
    if (!raw) return draft;
    const data = Wire.parse(raw);
    if (Wire.text(data, 'target') !== target) throw new Error('chat_attachment_storage_unavailable');
    draft.selectionRevision = Wire.number(data, 'selectionRevision');
    draft.attachments = Wire.rows(data, 'attachments').map((value: Record<string, Object>) => {
      const item = new ChatAttachment();
      item.id = Wire.text(value, 'id'); item.kind = Wire.text(value, 'kind'); item.name = Wire.text(value, 'name');
      item.localPath = Wire.text(value, 'localPath'); item.previewUri = Wire.text(value, 'previewUri');
      item.mime = Wire.text(value, 'mime'); item.size = Wire.number(value, 'size'); item.width = Wire.number(value, 'width');
      item.height = Wire.number(value, 'height'); item.status = Wire.text(value, 'status', 'selected');
      item.remotePath = Wire.text(value, 'remotePath'); item.remoteName = Wire.text(value, 'remoteName');
      item.overflowReason = Wire.text(value, 'overflowReason'); item.revision = Wire.number(value, 'revision');
      if (!item.id || !['image', 'file'].includes(item.kind) || !this.ownedPath(item.localPath) || !item.name || item.revision <= 0)
        throw new Error('chat_attachment_storage_unavailable');
      if (item.kind === 'image' && !['image/jpeg', 'image/png'].includes(item.mime)) throw new Error('chat_attachment_storage_unavailable');
      if (item.kind === 'image') {
        const defaultMaxSide = this.model ? this.model.imageLimits(this.row || this.model.selected).maxSide : 1600;
        item.sliceCount = estimateLongImageSliceCount(item.width, item.height, defaultMaxSide);
      }
      if (!['selected', 'uploading', 'ready', 'unknown', 'failed'].includes(item.status)) item.status = 'unknown';
      return item;
    });
    if (draft.attachments.filter((item: ChatAttachment) => item.kind === 'file').length > MAX_FILES)
      throw new Error('chat_attachment_storage_unavailable');
    return draft;
  }
}
