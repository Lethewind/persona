import { hilog } from '@kit.PerformanceAnalysisKit';
import { bundleManager } from '@kit.AbilityKit';
import { BackupExtensionAbility, type BundleVersion, fileIo } from '@kit.CoreFileKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import {
  BACKUP_MANIFEST_FILENAME,
  BACKUP_MANIFEST_MAX_BYTES,
  BACKUP_MANIFEST_TMP_FILENAME,
  BACKUP_SAFE_PREF_STORES,
  type BackupPrimitiveValue,
  buildBackupExtensionResultJson,
  parseAndValidateBackupManifestForRestore,
  resolveSafeBackupFilePath,
  sanitizeBackupManifestForExport
} from '../core/BackupMigrationPolicy';

const DOMAIN: number = 0x0000;
const TAG: string = 'PersonaBackup';

type ManifestReadStatus = 'ok' | 'missing' | 'empty' | 'too_large' | 'io_error';

interface ManifestReadResult {
  status: ManifestReadStatus;
  content: string;
}

interface StoreReadResult {
  stores: Record<string, Record<string, Object>>;
  failedStores: number;
}

interface RestoreStore {
  store: preferences.Preferences;
  entries: Record<string, BackupPrimitiveValue>;
  before: Record<string, preferences.ValueType>;
  attempted: string[];
}

/**
 * Privacy-safe `BackupExtensionAbility`.
 * Exports and restores ONLY positive-allowlisted UI preference keys from allowlisted stores via
 * a bounded, secret-scrubbed UTF-8 JSON manifest (`<= 64 KiB`). Never backs up credentials,
 * databases, recordings, attachments, or demo/health/widget caches, and never logs pref values.
 */
export default class EntryBackupAbility extends BackupExtensionAbility {
  private resolveInstalledVersionCode(): number {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      const ver = info?.versionCode;
      if (typeof ver === 'number' && Number.isSafeInteger(ver) && ver > 0) {
        return ver;
      }
    } catch (_) {}
    return 0;
  }

  private async readAllowlistedStores(): Promise<StoreReadResult> {
    const out: Record<string, Record<string, Object>> = {};
    let failedStores = 0;
    for (let i = 0; i < BACKUP_SAFE_PREF_STORES.length; i++) {
      const storeName = BACKUP_SAFE_PREF_STORES[i];
      try {
        const store = await preferences.getPreferences(this.context, storeName);
        const all = await store.getAll();
        if (all && typeof all === 'object' && !Array.isArray(all)) {
          out[storeName] = all as Record<string, Object>;
        } else {
          failedStores++;
        }
      } catch (_) {
        failedStores++;
      }
    }
    return { stores: out, failedStores: failedStores };
  }

  private unlinkQuietly(filePath: string): void {
    try {
      if (filePath && fileIo.accessSync(filePath)) {
        fileIo.unlinkSync(filePath);
      }
    } catch (_) {}
  }

  private writeFileAtomically(targetPath: string, tmpPath: string, content: string): void {
    let file: fileIo.File | undefined = undefined;
    try {
      // Remove any stale temp file before starting the write.
      this.unlinkQuietly(tmpPath);
      const encoder = new util.TextEncoder();
      const bytes = encoder.encodeInto(content);
      file = fileIo.openSync(tmpPath, fileIo.OpenMode.CREATE | fileIo.OpenMode.READ_WRITE | fileIo.OpenMode.TRUNC);
      let offset = 0;
      while (offset < bytes.byteLength) {
        const sliceBuf = bytes.buffer.slice(
          bytes.byteOffset + offset,
          bytes.byteOffset + bytes.byteLength
        );
        const written = fileIo.writeSync(file.fd, sliceBuf);
        if (typeof written !== 'number' || !Number.isSafeInteger(written) || written <= 0 || written > sliceBuf.byteLength) {
          throw new Error('backup_incomplete_write');
        }
        offset += written;
      }
      fileIo.fsyncSync(file.fd);
      fileIo.closeSync(file);
      file = undefined;
      fileIo.renameSync(tmpPath, targetPath);
      this.unlinkQuietly(tmpPath);
    } catch (_) {
      if (file !== undefined) {
        try {
          fileIo.closeSync(file);
        } catch (_) {}
      }
      this.unlinkQuietly(tmpPath);
      throw new Error('backup_write_failed');
    }
  }

  private readManifestSafely(targetPath: string): ManifestReadResult {
    try {
      if (!fileIo.accessSync(targetPath)) {
        return { status: 'missing', content: '' };
      }
      const stat = fileIo.statSync(targetPath);
      if (!stat || typeof stat.size !== 'number' || !Number.isFinite(stat.size)) {
        return { status: 'io_error', content: '' };
      }
      if (stat.size <= 0) {
        return { status: 'empty', content: '' };
      }
      if (stat.size > BACKUP_MANIFEST_MAX_BYTES) {
        return { status: 'too_large', content: '' };
      }
      const content = fileIo.readTextSync(targetPath, { length: stat.size });
      if (typeof content !== 'string' || !content.trim()) {
        return { status: 'empty', content: '' };
      }
      if (new util.TextEncoder().encodeInto(content).byteLength !== stat.size || content.includes('\uFFFD')) {
        return { status: 'io_error', content: '' };
      }
      return { status: 'ok', content: content };
    } catch (_) {
      return { status: 'io_error', content: '' };
    }
  }

  // Only the named file in application filesDir is in backup_config.includes.
  // fullBackupOnly unpacks it below backupDir/restore, never over live stores.
  private manifestDirectory(restoring: boolean): string {
    const staging = this.context?.backupDir || '';
    if (!resolveSafeBackupFilePath(staging, BACKUP_MANIFEST_FILENAME)) return '';
    // Older extension contexts supplied only a staging directory.
    if (!this.context.getApplicationContext) return staging;
    const files = this.context.getApplicationContext().filesDir;
    if (files !== '/data/storage/el2/base/files') return '';
    return restoring ? staging.replace(/\/+$/, '') + '/restore' + files : files;
  }

  private cleanupTempFiles(): void {
    try {
      const backupDir = this.manifestDirectory(false);
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      this.unlinkQuietly(tmpPath);
    } catch (_) {}
  }

  async onBackup(): Promise<void> {
    await this.onBackupEx('');
  }

  async onBackupEx(_backupInfo: string): Promise<string> {
    try {
      const backupDir = this.manifestDirectory(false);
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      if (!targetPath || !tmpPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const readResult = await this.readAllowlistedStores();
      if (readResult.failedStores > 0) {
        // Never overwrite a known-good manifest with a partial export.
        return buildBackupExtensionResultJson(-1, 'backup_read_incomplete');
      }
      const installedVer = this.resolveInstalledVersionCode();
      if (installedVer <= 0) {
        return buildBackupExtensionResultJson(-1, 'installed_version_unavailable');
      }
      const exported = sanitizeBackupManifestForExport(readResult.stores, Date.now(), installedVer);
      this.writeFileAtomically(targetPath, tmpPath, exported.json);
      hilog.info(
        DOMAIN,
        TAG,
        'backup ok stores=%{public}d keys=%{public}d skipped=%{public}d',
        exported.exportedStores,
        exported.exportedKeys,
        exported.skippedKeys
      );
      return buildBackupExtensionResultJson(0, 'ok');
    } catch (_) {
      this.cleanupTempFiles();
      return buildBackupExtensionResultJson(-1, 'backup_failed');
    }
  }

  private async rollbackSettings(stores: RestoreStore[]): Promise<boolean> {
    let ok = true;
    for (let i = stores.length - 1; i >= 0; i--) {
      const change = stores[i];
      if (change.attempted.length === 0) continue;
      const store = change.store;
      for (const key of change.attempted) {
        try {
          // Do not overwrite a preference changed by another writer since our put.
          if (await store.get(key, '') !== change.entries[key]) continue;
          if (change.before[key] === undefined) await store.delete(key);
          else await store.put(key, change.before[key]);
        } catch (_) {
          ok = false;
        }
      }
      // Even a failed put/flush can mutate the shared cache. Persist every
      // repair and check for missing writes without abandoning earlier stores.
      try {
        await store.flush();
        const after = await store.getAll() as Record<string, preferences.ValueType>;
        for (const key of change.attempted) {
          if (after[key] !== change.before[key]) ok = false;
        }
      } catch (_) {
        ok = false;
      }
    }
    return ok;
  }

  async onRestore(bundleVersion: BundleVersion): Promise<void> {
    await this.onRestoreEx(bundleVersion, '');
  }

  // The legacy and extended callbacks can overlap. Serialize the comparisons
  // with the writes so neither observes a second restore's unflushed cache.
  private restoreQueue: Promise<void> = Promise.resolve();

  onRestoreEx(bundleVersion: BundleVersion, _restoreInfo: string): Promise<string> {
    const sourceCode = bundleVersion?.code ?? 0;
    const result = this.restoreQueue.then((): Promise<string> => this.restoreManifest(sourceCode));
    this.restoreQueue = result.then((): void => {}, (): void => {});
    return result;
  }

  private async restoreManifest(sourceCode: number): Promise<string> {
    try {
      const backupDir = this.manifestDirectory(true);
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      if (!targetPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const readResult = this.readManifestSafely(targetPath);
      if (readResult.status === 'missing') {
        return buildBackupExtensionResultJson(0, 'no_manifest');
      }
      if (readResult.status !== 'ok') {
        hilog.info(DOMAIN, TAG, 'restore manifest error status=%{public}s', readResult.status);
        return buildBackupExtensionResultJson(
          -1,
          readResult.status === 'too_large'
            ? 'manifest_too_large'
            : readResult.status === 'empty'
              ? 'empty_manifest'
              : 'manifest_read_error'
        );
      }
      const installedVer = this.resolveInstalledVersionCode();
      if (installedVer <= 0) {
        hilog.info(DOMAIN, TAG, 'restore rejected reason=installed_version_unavailable');
        return buildBackupExtensionResultJson(-1, 'installed_version_unavailable');
      }
      const validation = parseAndValidateBackupManifestForRestore(
        readResult.content,
        installedVer,
        Date.now(),
        sourceCode
      );
      if (!validation.ok) {
        hilog.info(DOMAIN, TAG, 'restore rejected reason=%{public}s', validation.reason);
        return buildBackupExtensionResultJson(-1, validation.reason);
      }
      // Read every target before the first mutation. A snapshot failure must
      // leave even the stores that were successfully read untouched.
      const stores: RestoreStore[] = [];
      for (const name of Object.keys(validation.entries)) {
        const store = await preferences.getPreferences(this.context, name);
        const before = await store.getAll() as Record<string, preferences.ValueType>;
        if (!before || typeof before !== 'object' || Array.isArray(before)) {
          return buildBackupExtensionResultJson(-1, 'restore_read_failed');
        }
        stores.push({ store, entries: validation.entries[name], before, attempted: [] });
      }
      let appliedKeys = 0;
      try {
        for (const change of stores) {
          // Another writer can edit this store while an earlier store flushes.
          // Compare and apply every key in one synchronous turn so no async yield
          // can slip an intervening edit between checking and writing this store.
          const keys = Object.keys(change.entries);
          const current = change.store.getAllSync() as Record<string, preferences.ValueType>;
          if (!current || typeof current !== 'object' || Array.isArray(current)) throw new Error('restore_read_failed');
          if (keys.some((key: string): boolean => current[key] !== change.before[key])) {
            const rolledBack = await this.rollbackSettings(stores);
            return buildBackupExtensionResultJson(-1, rolledBack ? 'restore_conflict' : 'restore_rollback_failed');
          }
          for (const key of keys) {
            if (change.before[key] === change.entries[key]) continue;
            change.attempted.push(key);
            change.store.putSync(key, change.entries[key]);
            appliedKeys++;
          }
          // A retry may see matching but unflushed values after an undo failure.
          await change.store.flush();
        }
      } catch (_) {
        const rolledBack = await this.rollbackSettings(stores);
        const reason = rolledBack ? 'restore_failed' : 'restore_rollback_failed';
        hilog.info(DOMAIN, TAG, 'restore failed reason=%{public}s', reason);
        return buildBackupExtensionResultJson(-1, reason);
      }
      hilog.info(
        DOMAIN,
        TAG,
        'restore ok stores=%{public}d applied=%{public}d rejected=%{public}d',
        validation.acceptedStores,
        appliedKeys,
        validation.rejectedKeys
      );
      return buildBackupExtensionResultJson(0, 'ok');
    } catch (_) {
      return buildBackupExtensionResultJson(-1, 'restore_failed');
    }
  }

  async onRelease(_scenario: number): Promise<void> {
    this.cleanupTempFiles();
    await Promise.resolve();
  }
}
