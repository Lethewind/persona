import { Want } from '@kit.AbilityKit';
import { systemShare } from '@kit.ShareKit';
import type { ShareParseResult, ShareRecordInput } from '../core/SharePayload';
import { shareDraftRoute } from '../core/SharePayload';
import { validProviderBatch } from '../platform/ShareFileAccess';
import type { ShareExtensionPayload } from '../core/ShareExtensionFlow';
import { MAX_SHARE_EXT_RECORDS, normalizeIncomingShare } from '../core/ShareExtensionFlow';
import { Wire } from '../models/Wire';

export const SEND_DATA_ACTION: string = 'ohos.want.action.sendData';

/**
 * Extract shared content from an incoming HarmonyOS ShareKit / sendData Want.
 * Falls back cleanly to Want parameters/URI when ShareKit is unavailable.
 */
export class ShareReceiver {
  static isShareWant(want: Want): boolean {
    return want.action === SEND_DATA_ACTION;
  }

  private static async readRecords(want: Want): Promise<ShareRecordInput[] | undefined> {
    try {
      if (!canIUse('SystemCapability.Collaboration.SystemShare')) return [];
      const sharedData = await systemShare.getSharedData(want);
      const raw = sharedData.getRecords();
      if (!Array.isArray(raw) || raw.length > MAX_SHARE_EXT_RECORDS) return undefined;
      const records: ShareRecordInput[] = [];
      for (const item of raw) {
        if (!item) return undefined;
        records.push({ utd: item.utd, content: item.content, uri: item.uri, title: item.title, description: item.description });
      }
      return records;
    } catch (_) {
      return [];
    }
  }

  static async readPayload(want: Want): Promise<ShareExtensionPayload> {
    const records = await ShareReceiver.readRecords(want);
    if (!records) return normalizeIncomingShare([]);
    const payload = normalizeIncomingShare(records, want.uri || '', Wire.record(want.parameters));
    return await validProviderBatch(payload.mediaUris) ? payload : normalizeIncomingShare([]);
  }

  static async parseWant(want: Want): Promise<ShareParseResult> {
    return shareDraftRoute(await ShareReceiver.readPayload(want));
  }
}
