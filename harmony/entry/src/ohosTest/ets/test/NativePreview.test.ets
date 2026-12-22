import { describe, it, expect } from '@ohos/hypium';
import { util } from '@kit.ArkTS';
import { fileIo, fileUri } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { filePreview } from '@kit.PreviewKit';
import { previewAttachment } from '../../../main/ets/platform/NativePreview';
import { uniformTypeDescriptor } from '@kit.ArkData';
import type { ContinuationScope, ContinuationStateInput } from '../../../main/ets/core/ContinuationState';
import { CONTINUATION_MAX_BYTES, decodeContinuationState, encodeContinuationState } from '../../../main/ets/core/ContinuationState';
import { buildMultiRecordShareBundle } from '../../../main/ets/core/HarmonySharePayload';
import type { ShareRecordInput } from '../../../main/ets/core/SharePayload';
import { buildShareHandoffEnvelope, createInitialShareExtensionState, normalizeIncomingShare,
  normalizeShareExtensionPayload } from '../../../main/ets/core/ShareExtensionFlow';
import { cancelShareHandoff, claimPendingShareHandoff, stageShareHandoff } from '../../../main/ets/platform/ShareHandoffStore';
import { nativeTestContext } from './NativeContext';

function saveFixture(path: string, bytes: ArrayBuffer): void {
  const file = fileIo.openSync(path, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
  try { expect(fileIo.writeSync(file.fd, bytes)).assertEqual(bytes.byteLength); } finally { fileIo.closeSync(file.fd); }
}
async function visiblePreview(path: string, name: string, mime: string): Promise<void> {
  const context = nativeTestContext(); let opened = false;
  try {
    await previewAttachment(context, path, name, mime); opened = true;
    await new Promise<void>((resolve) => setTimeout(resolve, 7000));
  } finally { if (opened) await filePreview.closePreview(context); }
}
export default function nativePreviewTests(): void {
  describe('NativePreview', (): void => {
    it('continuation_round_trip_keeps_the_scoped_reading_position_and_draft', 0, (): void => {
      const scope: ContinuationScope = { profileScope: 'hub-a', managerId: 'mgr-a', demoMode: false };
      const input: ContinuationStateInput = {
        section: 1, routeKind: 'conversation', machineId: 'computer', sessionId: 'chat-a',
        profileScope: scope.profileScope, managerId: scope.managerId, draftPreview: 'Review this',
        scroll: { id: 'message:42', offset: -21.5, atEnd: false }
      };
      const raw = encodeContinuationState(input);
      const state = decodeContinuationState(raw, scope);
      expect(state?.sessionId).assertEqual('chat-a');
      expect(state?.draftPreview).assertEqual('Review this');
      expect(state?.scroll?.offset).assertEqual(-21.5);
      scope.managerId = 'mgr-b';
      expect(decodeContinuationState(raw, scope) === undefined).assertTrue();
      input.draftPreview = '📝'.repeat(2000);
      const large = encodeContinuationState(input);
      expect(large.length > 0 && new util.TextEncoder().encodeInto(large).byteLength <= CONTINUATION_MAX_BYTES).assertTrue();
    });
    it('sandbox_handoff_consumes_once_and_leaves_the_source_owned_by_the_caller', 0, async (): Promise<void> => {
      const context = nativeTestContext();
      const token = util.generateRandomUUID();
      const path = context.filesDir + '/' + token + '.txt';
      try {
        saveFixture(path, new util.TextEncoder().encodeInto('Share review').buffer as ArrayBuffer);
        const uri = fileUri.getUriFromPath(path);
        const records: ShareRecordInput[] = [{ uri: uri, utd: 'general.file', title: 'Share review' }];
        const payload = normalizeShareExtensionPayload(records);
        expect(payload.mediaUris.length).assertEqual(1);
        const envelope = buildShareHandoffEnvelope(createInitialShareExtensionState(payload), token);
        expect(await stageShareHandoff(context, envelope)).assertTrue();
        const first = await claimPendingShareHandoff(context, token, {
          profileId: 'hub-a', managerId: 'mgr-a', retryAt: (_deadline: number): void => {}
        });
        expect(first?.envelope.mediaUris[0]).assertEqual(uri);
        expect(first?.envelope.mode).assertEqual('draft');
        expect(first?.envelope.autoSend).assertEqual(false);
        expect((await claimPendingShareHandoff(context, token)) === undefined).assertTrue();
        expect(await first?.acknowledge()).assertTrue();
        expect(await stageShareHandoff(context, envelope)).assertEqual(false);
        expect(fileIo.accessSync(path)).assertTrue();
      } finally {
        await cancelShareHandoff(context, token);
        try { fileIo.unlinkSync(path); } catch (_) {}
      }
      expect(fileIo.accessSync(path)).assertEqual(false);
    });
    it('multi_file_sdk_utds_round_trip_without_unsafe_or_duplicate_uris', 0, (): void => {
      let png = '', pdf = '', text = '', link = '';
      try {
        if (canIUse('SystemCapability.DistributedDataManager.UDMF.Core')) {
          png = uniformTypeDescriptor.UniformDataType.PNG;
          pdf = uniformTypeDescriptor.UniformDataType.PDF;
          text = uniformTypeDescriptor.UniformDataType.PLAIN_TEXT;
          link = uniformTypeDescriptor.UniformDataType.HYPERLINK;
        }
      } catch (_) {}
      expect(png).assertEqual('general.png');
      expect(pdf).assertEqual('com.adobe.pdf');
      const photo = 'file://media/Photo/1/page.png';
      const report = 'file://docs/storage/Documents/report.pdf';
      const records: ShareRecordInput[] = [
        { utd: png, uri: photo }, { utd: pdf, uri: report }, { utd: png, uri: photo },
        { utd: text, content: 'Review' }, { utd: link, content: 'https://example.org/report' },
        { utd: png, uri: 'file://docs/%252e%252e/page.png' }
      ];
      const payload = normalizeIncomingShare(records);
      expect(payload.mediaItems.length).assertEqual(2);
      expect(payload.mediaItems[0].isImage).assertTrue();
      expect(payload.mediaItems[1].utd).assertEqual(pdf);
      expect(payload.rejectedUris.length).assertEqual(1);
      const bundle = buildMultiRecordShareBundle(false, 'Review', payload.text, payload.url,
        [{ uri: photo, utd: png }, { uri: report, utd: pdf }]);
      expect(bundle.records.length).assertEqual(4);
      expect(bundle.records[3].utd).assertEqual(pdf);
    });
    it('selected_text_uses_the_native_preview_service_with_a_typed_sandbox_copy', 0, async (): Promise<void> => {
      const context = nativeTestContext(), directory = context.filesDir + '/chat-attachments';
      try { fileIo.mkdirSync(directory); } catch (_) {}
      const path = directory + '/' + util.generateRandomUUID() + '.txt';
      const data = new util.TextEncoder().encodeInto('HARMONY_NATIVE_PREVIEW_OK\nSynthetic attachment preview.\n');
      try { saveFixture(path, data.buffer as ArrayBuffer); await visiblePreview(path, 'Native text preview.txt', 'text/plain'); }
      finally { try { fileIo.unlinkSync(path); } catch (_) {} }
    });
    it('native_png_and_jpeg_decode_encode_and_preview_use_sandbox_paths', 0, async (): Promise<void> => {
      const context = nativeTestContext(), directory = context.filesDir + '/chat-attachments';
      try { fileIo.mkdirSync(directory); } catch (_) {}
      const pngPath = directory + '/' + util.generateRandomUUID() + '.png', jpegPath = directory + '/' + util.generateRandomUUID() + '.jpg';
      let source: image.ImageSource | undefined, pixels: image.PixelMap | undefined, packer: image.ImagePacker | undefined, jpeg: image.ImageSource | undefined;
      try {
        const data = new util.Base64Helper().decodeSync('iVBORw0KGgoAAAANSUhEUgAAAQAAAAEACAYAAABccqhmAAADxUlEQVR4nO3UMRGAMAAEwSihRglyqBGBpsjBRrCQ7ovfYh3c3Bj3WvQ65kOxkQ4QA8AAMAAMAAPAADAADAADwAAwAAwAA8AAMAAMAAPAADAADAADwAAwAAwAA8AAMAAMAAPAADAADAADwAAwAAyAdIAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYQLl0gBgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABhAuXSAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGEC5dIAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYQLl0gBgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABhAuXSAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGwM4A1jwXvb7rpZgBlEsHiAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAGUSweIAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAZRLB4gBYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABlEsHiAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAGUSweIAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAZRLB4gBYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABlEsHiAFgABgABoABYAAYAAaAAWAAGAAGgAFgABgABoABYAAYAAaAAWAAGAAGwL4fNMemyz93QXsAAAAASUVORK5CYII=');
        saveFixture(pngPath, data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength) as ArrayBuffer);
        source = image.createImageSource(pngPath); const pngInfo = await source.getImageInfo();
        expect(pngInfo.mimeType).assertEqual('image/png'); expect(pngInfo.size.width).assertEqual(256); expect(pngInfo.size.height).assertEqual(256);
        pixels = await source.createPixelMap({ desiredSize: { width: 256, height: 256 } });
        packer = image.createImagePacker(); const encoded = await packer.packToData(pixels, { format: 'image/jpeg', quality: 75 });
        expect(encoded.byteLength > 0).assertTrue(); saveFixture(jpegPath, encoded);
        jpeg = image.createImageSource(jpegPath); const jpegInfo = await jpeg.getImageInfo();
        expect(jpegInfo.mimeType).assertEqual('image/jpeg'); expect(jpegInfo.size.width).assertEqual(256);
        await visiblePreview(pngPath, 'Native image preview.png', 'image/png');
        await visiblePreview(jpegPath, 'Native image preview.jpg', 'image/jpeg');
      } finally {
        await jpeg?.release(); await packer?.release(); await pixels?.release(); await source?.release();
        try { fileIo.unlinkSync(pngPath); } catch (_) {} try { fileIo.unlinkSync(jpegPath); } catch (_) {}
      }
    });
  });
}
