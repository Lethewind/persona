/**
 * First-message attachment staging for New Agent (#2321), aligned with
 * `apple/Persona/Views/NewChat/NewAgentAttachments.swift` and `web/src/lib/new-agent-delivery.ts`.
 * Stages photos (inline encoded via `ChatAttachments.forwardImage`) and files (uploaded to
 * the chosen computer via `/api/v1/machines/{mid}/files?name=...`), clearing uploaded files
 * when switching computers while keeping photos staged.
 */

import { util } from '@kit.ArkTS';
import { fileIo, picker } from '@kit.CoreFileKit';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import type { ClientModel } from './ClientModel';
import { ChatAttachments, ChatImagePayload } from './ChatAttachments';
import { segment } from './HubRepository';
import { ResourceRow, Wire } from './Wire';
import type { NewAgentLauncherMeta } from '../core/NewAgentStart';
import {
  buildFirstMessageText,
  firstMessageAttachmentHoldKey,
  NEW_AGENT_MAX_FILE_BYTES,
  NEW_AGENT_MAX_STAGED_FILES,
  supportsFirstMessageAttachments,
  validateFirstMessageAttachmentSize
} from '../core/NewAgentStart';
import { tr } from '../design/Strings';

const MAX_READ_BYTES: number = 64 * 1024 * 1024;

@ObservedV2
export class StagedAgentPhoto {
  @Trace id: string = '';
  @Trace name: string = '';
  @Trace mime: string = '';
  @Trace data: string = '';
  @Trace previewUri: string = '';
  constructor(id: string, name: string, mime: string, data: string, previewUri: string) {
    this.id = id;
    this.name = name;
    this.mime = mime;
    this.data = data;
    this.previewUri = previewUri;
  }
}

@ObservedV2
export class StagedAgentFile {
  @Trace id: string = '';
  @Trace name: string = '';
  @Trace remotePath: string = '';
  @Trace size: number = 0;
  @Trace status: string = 'uploading'; // 'uploading' | 'ready' | 'failed'
  @Trace errorKey: string = '';
  constructor(id: string, name: string, size: number = 0, remotePath: string = '', status: string = 'uploading') {
    this.id = id;
    this.name = name;
    this.size = size;
    this.remotePath = remotePath;
    this.status = status;
  }
}

function readUriBytes(uri: string, limitBytes: number): ArrayBuffer {
  const file = fileIo.openSync(uri, fileIo.OpenMode.READ_ONLY);
  try {
    const stat = fileIo.statSync(file.fd);
    if (stat.size <= 0 || stat.size > limitBytes) {
      throw new Error('chat_attachment_file_too_large');
    }
    const buf = new ArrayBuffer(stat.size);
    const read = fileIo.readSync(file.fd, buf);
    return read === stat.size ? buf : buf.slice(0, read);
  } finally {
    try { fileIo.closeSync(file); } catch (_) {}
  }
}

function fileNameFromUri(uri: string, fallback: string): string {
  const decoded = decodeURIComponent(uri);
  const parts = decoded.split(/[\\/]/);
  const last = parts[parts.length - 1] || '';
  return last.trim() || fallback;
}

@ObservedV2
export class NewAgentAttachments {
  @Trace photos: StagedAgentPhoto[] = [];
  @Trace files: StagedAgentFile[] = [];
  @Trace uploadingCount: number = 0;
  @Trace note: string = '';
  @Trace errorKey: string = '';
  private targetMachineKey: string = '';
  private targetMachineName: string = '';
  private sessionEpoch: number = 0;

  get hasItems(): boolean {
    return this.photos.length > 0 || this.files.length > 0 || this.uploadingCount > 0;
  }

  get uploading(): boolean {
    return this.uploadingCount > 0 || this.files.some((f: StagedAgentFile) => f.status === 'uploading');
  }

  get readyFilePaths(): string[] {
    return this.files.filter((f: StagedAgentFile) => f.status === 'ready' && !!f.remotePath).map((f: StagedAgentFile) => f.remotePath);
  }

  reset(): void {
    this.sessionEpoch++;
    this.photos = [];
    this.files = [];
    this.uploadingCount = 0;
    this.note = '';
    this.errorKey = '';
    this.targetMachineKey = '';
    this.targetMachineName = '';
  }

  cancelUploads(): void {
    this.sessionEpoch++;
    this.files = this.files.filter((f: StagedAgentFile) => f.status === 'ready');
    this.uploadingCount = 0;
  }

  syncMachine(machineKey: string, machineName: string): void {
    if (!machineKey) return;
    if (!this.targetMachineKey) {
      this.targetMachineKey = machineKey;
      this.targetMachineName = machineName;
      return;
    }
    if (this.targetMachineKey === machineKey) {
      this.targetMachineName = machineName || this.targetMachineName;
      return;
    }
    const hadComputerFiles = this.files.length > 0 || this.uploading;
    const prevName = this.targetMachineName || this.targetMachineKey;
    this.sessionEpoch++;
    this.files = [];
    this.uploadingCount = 0;
    this.targetMachineKey = machineKey;
    this.targetMachineName = machineName;
    if (hadComputerFiles) {
      this.note = tr('start_attachments_computer_switched').replace('{computer}', prevName);
    }
  }

  removePhoto(id: string): void {
    this.photos = this.photos.filter((p: StagedAgentPhoto) => p.id !== id);
    this.errorKey = '';
  }

  removeFile(id: string): void {
    this.files = this.files.filter((f: StagedAgentFile) => f.id !== id);
    this.errorKey = '';
  }

  holdReasonKey(launcher: NewAgentLauncherMeta | undefined): string {
    if (this.files.some((f: StagedAgentFile) => f.status === 'failed')) {
      return 'chat_attachment_upload_failed';
    }
    return firstMessageAttachmentHoldKey(launcher, this.hasItems, this.uploading);
  }

  allowsPicker(launcher: NewAgentLauncherMeta | undefined): boolean {
    return supportsFirstMessageAttachments(launcher);
  }

  async pickPhotos(owner: ClientModel, machineId: string, machineKey: string, machineName: string): Promise<void> {
    this.errorKey = '';
    this.note = '';
    const epoch = this.sessionEpoch;
    let uris: string[];
    try {
      const options = new photoAccessHelper.PhotoSelectOptions();
      options.MIMEType = photoAccessHelper.PhotoViewMIMETypes.IMAGE_TYPE;
      options.maxSelectNumber = 4;
      const result = await new photoAccessHelper.PhotoViewPicker().select(options);
      uris = result.photoUris;
    } catch (_) {
      if (epoch === this.sessionEpoch) this.errorKey = 'chat_attachment_pick_failed';
      return;
    }
    for (const uri of uris) {
      if (epoch !== this.sessionEpoch) return;
      try {
        const rawBytes = readUriBytes(uri, MAX_READ_BYTES);
        if (this.photos.length >= 4) {
          await this.uploadRawFile(owner, machineId, machineKey, machineName, fileNameFromUri(uri, 'photo.jpg'), rawBytes, epoch);
          continue;
        }
        const encoded = await ChatAttachments.forwardImage(rawBytes);
        if (epoch !== this.sessionEpoch) return;
        this.photos = this.photos.concat([
          new StagedAgentPhoto(util.generateRandomUUID(), fileNameFromUri(uri, 'photo.jpg'), encoded.mime, encoded.data, uri)
        ]);
      } catch (err) {
        if (epoch === this.sessionEpoch) {
          this.errorKey = (err instanceof Error && err.message) ? err.message : 'chat_attachment_pick_failed';
        }
      }
    }
  }

  async pickFiles(owner: ClientModel, machineId: string, machineKey: string, machineName: string): Promise<void> {
    this.errorKey = '';
    this.note = '';
    const remaining = Math.max(0, NEW_AGENT_MAX_STAGED_FILES - this.files.length);
    if (remaining <= 0) {
      this.errorKey = 'chat_attachment_limit_reached';
      return;
    }
    const epoch = this.sessionEpoch;
    let uris: string[];
    try {
      const selectOptions = new picker.DocumentSelectOptions();
      selectOptions.maxSelectNumber = remaining;
      uris = await new picker.DocumentViewPicker().select(selectOptions);
    } catch (_) {
      if (epoch === this.sessionEpoch) this.errorKey = 'chat_attachment_pick_failed';
      return;
    }
    for (const uri of uris) {
      if (epoch !== this.sessionEpoch) return;
      try {
        const name = fileNameFromUri(uri, 'attachment.bin');
        const bytes = readUriBytes(uri, NEW_AGENT_MAX_FILE_BYTES);
        await this.uploadRawFile(owner, machineId, machineKey, machineName, name, bytes, epoch);
      } catch (err) {
        if (epoch === this.sessionEpoch) {
          this.errorKey = (err instanceof Error && err.message) ? err.message : 'chat_attachment_file_read_failed';
        }
      }
    }
  }

  private async uploadRawFile(
    owner: ClientModel,
    machineId: string,
    machineKey: string,
    machineName: string,
    name: string,
    bytes: ArrayBuffer,
    epoch: number
  ): Promise<void> {
    const problem = validateFirstMessageAttachmentSize(this.files.length, bytes.byteLength);
    if (problem) {
      this.errorKey = problem;
      return;
    }
    this.syncMachine(machineKey, machineName);
    const entry = new StagedAgentFile(util.generateRandomUUID(), name, bytes.byteLength, '', 'uploading');
    this.files = this.files.concat([entry]);
    this.uploadingCount++;
    const scope = owner.scope(), gen = owner.connectionGeneration();
    const admit = (): boolean => epoch === this.sessionEpoch && this.targetMachineKey === machineKey && owner.owns(gen, scope);
    try {
      const receipt = await owner.repo().upload('/api/v1/machines/' + segment(machineId) + '/files?name=' + segment(name), bytes, admit);
      if (!admit()) return;
      const remotePath = Wire.text(receipt, 'path') || name;
      entry.remotePath = remotePath;
      entry.status = 'ready';
      this.files = this.files.slice();
    } catch (err) {
      if (admit()) {
        entry.status = 'failed';
        entry.errorKey = (err instanceof Error && err.message) ? err.message : 'chat_attachment_upload_failed';
        this.errorKey = entry.errorKey;
        this.files = this.files.slice();
      }
    } finally {
      if (epoch === this.sessionEpoch && this.uploadingCount > 0) this.uploadingCount--;
    }
  }

  // Only ready items can be submitted. Keep their membership independent of
  // picker cancellation and sheet teardown while the create request is pending.
  deliveryBatch(): NewAgentAttachments {
    const batch = new NewAgentAttachments();
    batch.photos = this.photos.slice();
    batch.files = this.files.filter((file: StagedAgentFile): boolean => file.status === 'ready');
    return batch;
  }

  needsPostStartDelivery(): boolean {
    return this.photos.length > 0 || this.readyFilePaths.length > 0;
  }

  async deliverAfterCreate(owner: ClientModel, row: ResourceRow, typedPrompt: string, valid: () => boolean): Promise<void> {
    if (!this.needsPostStartDelivery()) return;
    const text = buildFirstMessageText(typedPrompt, '', this.readyFilePaths, this.photos.length);
    const images: Object[] = this.photos.map((p: StagedAgentPhoto): Object => new ChatImagePayload(p.mime, p.data));
    if (!text.trim() && !images.length) return;
    const messageOpId = util.generateRandomUUID();
    await owner.repo().send(row, text, messageOpId, '', images, valid, owner.imageLimits(row).requestBytes);
  }
}
