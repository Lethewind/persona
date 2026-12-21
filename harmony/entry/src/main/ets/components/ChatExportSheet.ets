import type { WorkInspectionStep } from '../core/Domain';
import { systemEmphasisColors } from '../design/LookTheme';
import { workExportText } from '../core/WorkPresentation';
import { common } from '@kit.AbilityKit';
import { uniformTypeDescriptor } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { pasteboard } from '@kit.BasicServicesKit';
import { fileIo, fileUri } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { systemShare } from '@kit.ShareKit';
import {
  CHAT_EXPORT_DEFAULT_LIMIT,
  ChatExportMessageInput,
  ChatExportResult,
  exportChatToMarkdown
} from '../core/ChatExport';
import {
  buildChatExportCard,
  ChatExportCardMessage,
  ChatExportCardModel,
  ChatExportMode
} from '../core/ChatExportCard';
import { chatTrace } from '../core/ChatDiagnostics';
import { containsSensitiveShareData } from '../core/HarmonySharePayload';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { IconActions } from '../design/IconActions';
import { PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { ChatMessage, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { buildFileSharedData, buildTextSharedData, nativeHarmonyShare } from '../platform/NativeHarmonyShare';
import { MarkdownText } from './MarkdownText';

/**
 * Conversation export preview & share/copy sheet (Markdown + PNG Share Card `#9468`)
 * aligned with iOS `ChatExportSheet.swift` and `ChatExportRenderer.swift`.
 */
@ComponentV2
export struct ChatExportSheet {
  @Require @Param model: ClientModel;
  @Event onClose: () => void = () => {};

  @Local private mode: ChatExportMode = 'markdown';
  @Local private includeTimestamps: boolean = true;
  @Local private includeWorkSteps: boolean = false;
  @Local private cardDark: boolean = nativeEnvironment.dark;
  @Local private sharing: boolean = false;
  @Local private mounted: boolean = true;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private traceCaptureEnabled: boolean = false;
  @Local private traceEntryCount: number = 0;
  @Local private capturedTraceKey: string = '';
  private traceCurrent: () => boolean = (): boolean => false;
  private stopTraceObserver: (() => void) | undefined;
  private harmonyShareId: string = 'chat-export:' + util.generateRandomUUID();

  aboutToAppear(): void {
    this.mounted = true;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    const owner = this.model;
    if (host?.applicationInfo?.debug === true && owner.isChat() && owner.selected.id) {
      const key = owner.target(), generation = owner.connectionGeneration(), scope = owner.scope();
      this.capturedTraceKey = key;
      this.traceCurrent = (): boolean => this.mounted && this.model === owner && owner.owns(generation, scope) && owner.target() === key;
      this.stopTraceObserver = chatTrace.observe(key, (enabled: boolean, count: number): void => {
        this.traceCaptureEnabled = enabled;
        this.traceEntryCount = count;
      });
    }
    const winId = nativeHarmonyShare.resolveWindowId(this.getUIContext());
    if (winId > 0) {
      nativeHarmonyShare.register(this.harmonyShareId, winId, async () => {
        if (!this.mounted) return { clarifyMessage: tr('harmony_share_empty') };
        if (this.model.demo) return { clarifyMessage: tr('harmony_share_demo_blocked') };
        const snapshotOwner = this.model;
        const snapshotKey = snapshotOwner.target();
        const snapshotTitle = this.chatTitle;
        const appBundleName = host?.applicationInfo?.name || '';
        if (this.mode === 'card') {
          const snapshotCard = this.cardModel;
          const cardHasSensitive = containsSensitiveShareData(snapshotTitle) ||
            containsSensitiveShareData(snapshotCard.subtitle) ||
            containsSensitiveShareData(snapshotCard.machineName) ||
            containsSensitiveShareData(snapshotCard.modelName) ||
            containsSensitiveShareData(snapshotCard.badgeText) ||
            containsSensitiveShareData(snapshotCard.footerText) ||
            snapshotCard.messages.some((m: ChatExportCardMessage): boolean =>
              containsSensitiveShareData(m.speaker) || containsSensitiveShareData(m.text));
          if (snapshotCard.messages.length === 0 || cardHasSensitive) {
            return { clarifyMessage: tr('harmony_share_empty') };
          }
          const pngUri = await this.captureCardPngUri();
          if (!this.mounted || this.model !== snapshotOwner || this.model.demo ||
            this.model.target() !== snapshotKey || this.mode !== 'card') {
            return { clarifyMessage: tr('harmony_share_empty') };
          }
          const fileData = pngUri
            ? buildFileSharedData(uniformTypeDescriptor.UniformDataType.PNG, pngUri, snapshotTitle, '', appBundleName)
            : undefined;
          if (fileData) return { data: fileData };
        }
        const textData = buildTextSharedData(snapshotTitle, this.exported.markdown);
        if (!textData) return { clarifyMessage: tr('harmony_share_empty') };
        return { data: textData };
      });
    }
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.stopTraceObserver?.();
    this.stopTraceObserver = undefined;
    this.capturedTraceKey = '';
    this.traceCurrent = (): boolean => false;
    this.sharing = false;
    nativeHarmonyShare.unregister(this.harmonyShareId);
  }

  private async captureCardPngUri(): Promise<string> {
    let pixelMap: image.PixelMap | undefined = undefined;
    let packer: image.ImagePacker | undefined = undefined;
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      if (!context || !context.cacheDir) return '';
      pixelMap = await this.getUIContext().getComponentSnapshot().get('chat.export.card.canvas');
      packer = image.createImagePacker();
      const pngBuffer = await packer.packToData(pixelMap, { format: 'image/png', quality: 100 });
      const filePath = this.prepareExportDir(context, '.png');
      const file = fileIo.openSync(filePath, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
      try {
        fileIo.writeSync(file.fd, pngBuffer);
      } finally {
        fileIo.closeSync(file);
      }
      return fileUri.getUriFromPath(filePath);
    } catch (_) {
      return '';
    } finally {
      try { await packer?.release(); } catch (_) {}
      try { await pixelMap?.release(); } catch (_) {}
    }
  }

  @Computed get chatTitle(): string {
    return this.model.selected.title || tr('conversation');
  }

  private workText(step: WorkInspectionStep): string {
    if (step.kind === 'narration') return step.item.text || '';
    if (step.kind === 'fold') return tr('work_summary') + ' · ' + (step.toolCount + step.thoughtCount);
    return workExportText(step.use, step.results, tr('work_summary'));
  }

  @Computed get exportInputs(): ChatExportMessageInput[] {
    return this.model.messages.map((msg: ChatMessage): ChatExportMessageInput => ({
      id: msg.id,
      role: msg.role,
      text: msg.text,
      work: msg.work?.inspectionSteps.map((step: WorkInspectionStep) => this.workText(step)).filter((text: string) => !!text).join('\n\n'),
      toolCount: msg.toolCount,
      thoughtCount: msg.thoughtCount,
      at: msg.at
    }));
  }

  @Computed get exported(): ChatExportResult {
    const data = this.model.selected.data();
    const machineName = this.model.machineName(this.model.selected.machine) || this.model.selected.machine;
    const modelName = Wire.text(data, 'model') || Wire.text(data, 'launcher');
    const assistantSpeaker = this.model.selected.kind === 'conversation'
      ? tr('persona')
      : (Wire.text(data, 'slot_name') || Wire.text(data, 'launcher') || tr('assistant'));

    return exportChatToMarkdown(this.exportInputs, {
      title: this.chatTitle,
      machineName: machineName,
      modelName: modelName,
      userSpeaker: tr('chat_lift_me'),
      assistantSpeaker: assistantSpeaker,
      workLabel: tr('work_summary'),
      includeTimestamps: this.includeTimestamps,
      includeWorkSteps: this.includeWorkSteps,
      limit: CHAT_EXPORT_DEFAULT_LIMIT,
      truncatedNotice: tr('export_truncated_notice')
    });
  }

  @Computed get cardModel(): ChatExportCardModel {
    const data = this.model.selected.data();
    const machineName = this.model.machineName(this.model.selected.machine) || this.model.selected.machine;
    const modelName = Wire.text(data, 'model') || Wire.text(data, 'launcher');
    const assistantSpeaker = this.model.selected.kind === 'conversation'
      ? tr('persona')
      : (Wire.text(data, 'slot_name') || Wire.text(data, 'launcher') || tr('assistant'));

    return buildChatExportCard(this.exportInputs, {
      title: this.chatTitle,
      machineName: machineName,
      modelName: modelName,
      userSpeaker: tr('chat_lift_me'),
      assistantSpeaker: assistantSpeaker,
      includeTimestamps: this.includeTimestamps,
      limit: CHAT_EXPORT_DEFAULT_LIMIT,
      truncatedNotice: tr('export_truncated_notice'),
      footerText: tr('persona')
    });
  }

  private cardBgColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkBg : Colors.exportCardLightBg;
  }

  private cardSurfaceColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkSurface : Colors.exportCardLightSurface;
  }

  private cardInkColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkInk : Colors.exportCardLightInk;
  }

  private cardSecondaryColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkSecondary : Colors.exportCardLightSecondary;
  }

  private cardBubbleColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkBubble : Colors.exportCardLightBubble;
  }

  private cardOnBubbleColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkOnBubble : Colors.exportCardLightOnBubble;
  }

  private cardBorderColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkBorder : Colors.exportCardLightBorder;
  }

  private cardBrandFillColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkSelection : Colors.exportCardLightSelection;
  }

  private cardBrandInkColor(): ResourceColor {
    return this.cardDark ? Colors.exportCardDarkBubble : Colors.exportCardLightBubble;
  }

  private cardMarkdownTheme(dark: boolean): CustomTheme {
    const ink = dark ? Colors.exportCardDarkInk : Colors.exportCardLightInk;
    const secondary = dark ? Colors.exportCardDarkSecondary : Colors.exportCardLightSecondary;
    const bubble = dark ? Colors.exportCardDarkBubble : Colors.exportCardLightBubble;
    const bg = dark ? Colors.exportCardDarkBg : Colors.exportCardLightBg;
    // Built on the system emphasis, as before the app's look became the default theme (#30971).
    const colors = systemEmphasisColors();
    colors.fontPrimary = ink; colors.fontSecondary = secondary; colors.fontEmphasize = bubble; colors.compBackgroundTertiary = bg;
    const darkColors = systemEmphasisColors();
    darkColors.fontPrimary = Colors.exportCardDarkInk; darkColors.fontSecondary = Colors.exportCardDarkSecondary;
    darkColors.fontEmphasize = Colors.exportCardDarkBubble; darkColors.compBackgroundTertiary = Colors.exportCardDarkBg;
    return { colors, darkColors };
  }

  @Builder bottomScrollFade(fadeStart: ResourceColor, fadeEnd: ResourceColor) {
    Row()
      .width('100%')
      .height(32)
      .linearGradient({
        direction: GradientDirection.Bottom,
        colors: [
          [fadeStart, 0],
          [fadeEnd, 1]
        ]
      })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
  }

  private copyMarkdown(toastKey: string = 'export_copied_toast'): void {
    try {
      pasteboard.getSystemPasteboard().setDataSync(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, this.exported.markdown)
      );
      Haptics.success();
      toastCenter.success(tr(toastKey));
    } catch (_) {
      Haptics.error();
      toastCenter.error(tr('failed'));
    }
  }

  private copyDiagnostics(): void {
    if (!this.traceCurrent()) return;
    const payload = chatTrace.text(this.capturedTraceKey, tr('wave44d_trace_entries'));
    if (!payload) return;
    try {
      pasteboard.getSystemPasteboard().setDataSync(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, payload)
      );
      Haptics.success();
      toastCenter.success(tr('wave44d_trace_copied'));
    } catch (_) {
      Haptics.error();
      toastCenter.error(tr('failed'));
    }
  }

  private toggleTraceCapture(enabled: boolean): void {
    if (this.traceCurrent()) chatTrace.setEnabled(this.capturedTraceKey, enabled);
  }

  private prepareExportDir(context: common.UIAbilityContext, extension: string): string {
    const dir = context.cacheDir + '/chat-export';
    let names: string[];
    try {
      if (!fileIo.accessSync(dir)) fileIo.mkdirSync(dir, true);
      names = fileIo.listFileSync(dir);
    } catch (_) {
      throw new Error('cache_unavailable');
    }
    for (const name of names) {
      if (!name.endsWith(extension)) continue;
      const oldPath = dir + '/' + name;
      try {
        if (Date.now() - fileIo.statSync(oldPath).mtime * 1000 > 86400000) fileIo.unlinkSync(oldPath);
      } catch (_) {}
    }
    const safeBase = (this.chatTitle.replace(/[^a-zA-Z0-9\u4e00-\u9fa5_-]+/g, '-').replace(/^-+|-+$/g, '') || 'chat-export').slice(0, 48);
    return dir + '/' + safeBase + '-' + util.generateRandomUUID().slice(0, 8) + extension;
  }

  private async shareMarkdown(): Promise<void> {
    if (!this.mounted || this.sharing || !this.exported.markdown) return;
    this.sharing = true;
    let filePath = '';
    let shared = false;
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      if (context && context.cacheDir) {
        filePath = this.prepareExportDir(context, '.md');
        const encoded = new util.TextEncoder().encodeInto(this.exported.markdown);
        const file = fileIo.openSync(filePath, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
        try {
          fileIo.writeSync(file.fd, encoded.buffer as ArrayBuffer);
        } finally {
          fileIo.closeSync(file);
        }
        const record: systemShare.SharedRecord = {
          utd: uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
          uri: fileUri.getUriFromPath(filePath),
          title: this.chatTitle
        };
        await new systemShare.ShareController(new systemShare.SharedData(record)).show(context, {});
        if (!this.mounted) return;
        shared = true;
        Haptics.success();
      }
    } catch (_) {
      if (filePath && !shared) {
        try { fileIo.unlinkSync(filePath); } catch (_) {}
      }
    } finally {
      if (this.mounted) this.sharing = false;
    }
    if (!this.mounted) return;
    if (!shared) {
      this.copyMarkdown();
    }
  }

  private async shareCardImage(): Promise<void> {
    if (!this.mounted || this.sharing || this.cardModel.messages.length === 0) return;
    this.sharing = true;
    let pixelMap: image.PixelMap | undefined = undefined;
    let packer: image.ImagePacker | undefined = undefined;
    let filePath = '';
    let fileWritten = false;
    let shared = false;
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      pixelMap = await this.getUIContext().getComponentSnapshot().get('chat.export.card.canvas');
      if (!this.mounted) return;
      packer = image.createImagePacker();
      const pngBuffer = await packer.packToData(pixelMap, { format: 'image/png', quality: 100 });
      if (!this.mounted) return;
      if (context && context.cacheDir) {
        filePath = this.prepareExportDir(context, '.png');
        const file = fileIo.openSync(filePath, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
        try {
          fileIo.writeSync(file.fd, pngBuffer);
          fileWritten = true;
        } finally {
          fileIo.closeSync(file);
        }
        const record: systemShare.SharedRecord = {
          utd: uniformTypeDescriptor.UniformDataType.PNG,
          uri: fileUri.getUriFromPath(filePath),
          title: this.chatTitle
        };
        await new systemShare.ShareController(new systemShare.SharedData(record)).show(context, {});
        if (!this.mounted) return;
        shared = true;
        Haptics.success();
      }
    } catch (_) {
      if (this.mounted && fileWritten && !shared) {
        toastCenter.show(tr('export_card_saved_fallback'));
      }
    } finally {
      try { await packer?.release(); } catch (_) {}
      try { await pixelMap?.release(); } catch (_) {}
      if (this.mounted) this.sharing = false;
    }
    if (!this.mounted) return;
    if (!shared && !fileWritten) {
      this.copyMarkdown('export_card_snapshot_fallback');
    }
  }

  @Builder modeSegmentButton(targetMode: ChatExportMode, label: string, identity: string) {
    Button(label, { type: ButtonType.Capsule })
      .layoutWeight(1)
      .constraintSize({ minHeight: Tokens.controlCompact })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
      .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
      .fontWeight(this.mode === targetMode ? 600 : FontWeight.Normal)
      .fontColor(this.mode === targetMode ? Colors.ink : Colors.secondary)
      .backgroundColor(this.mode === targetMode ? Colors.surface : Color.Transparent)
      .shadow(this.mode === targetMode
        ? { radius: 4, color: Colors.floatingShadow, offsetY: 1 }
        : { radius: 0, color: Color.Transparent })
      .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
      .enabled(!this.sharing)
      .onClick(() => {
        if (!this.sharing && this.mode !== targetMode) {
          Haptics.selection();
          this.mode = targetMode;
        }
      })
      .id(identity)
  }

  @Builder cardThemeButton(dark: boolean, label: string, symbol: Resource, identity: string) {
    Button({ type: ButtonType.Capsule }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(symbol)
          .fontSize(Tokens.cappedFontVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor([this.cardDark === dark ? Colors.ink : Colors.secondary])
        Text(label)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(this.cardDark === dark ? 600 : FontWeight.Medium)
          .fontColor(this.cardDark === dark ? Colors.ink : Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: Tokens.controlCompact })
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .backgroundColor(this.cardDark === dark ? Colors.surface : Color.Transparent)
    .shadow(this.cardDark === dark
      ? { radius: 4, color: Colors.floatingShadow, offsetY: 1 }
      : { radius: 0, color: Color.Transparent })
    .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
    .enabled(!this.sharing)
    .onClick(() => {
      if (!this.sharing && this.cardDark !== dark) {
        Haptics.selection();
        this.cardDark = dark;
      }
    })
    .id(identity)
  }

  @Builder optionRow(label: string, checked: boolean, id: string, onChange: (value: boolean) => void) {
    Row({ space: Tokens.spaceM }) {
      Text(label)
        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
        .layoutWeight(1)
        .maxLines(2)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
      Toggle({ type: ToggleType.Switch, isOn: checked })
        .selectedColor(Colors.action)
        .accessibilityText(label)
        .onChange((isOn: boolean) => {
          Haptics.tap();
          onChange(isOn);
        })
        .id(id)
    }
    .width('100%')
    .constraintSize({ minHeight: Tokens.controlBar })
    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .alignItems(VerticalAlign.Center)
  }

  @Builder shareCardCanvas() {
    Column({ space: Tokens.spaceM }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          Text(this.cardModel.footerText)
            .fontSize(Tokens.cappedFontVp('badge', 1, false))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.cardBrandInkColor())
            .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs + 1, bottom: Tokens.spaceXxs + 1 })
            .backgroundColor(this.cardBrandFillColor())
            .borderRadius(Tokens.radiusCapsule)
            .border({ width: Tokens.divider, color: this.cardBorderColor(), radius: Tokens.radiusCapsule })
            .maxLines(1)
            .flexShrink(0)
          if (this.cardModel.badgeText) {
            Text(this.cardModel.badgeText)
              .fontSize(Tokens.cappedFontVp('label', 1, false))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Medium)
              .fontColor(this.cardSecondaryColor())
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
              .backgroundColor(this.cardSurfaceColor())
              .borderRadius(Tokens.radiusCapsule)
              .border({ width: Tokens.divider, color: this.cardBorderColor(), radius: Tokens.radiusCapsule })
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
          }
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        Text(this.cardModel.title)
          .fontSize(Tokens.cappedFontVp('pageTitle', 1, false))
          .lineHeight(Tokens.typeLineHeightVp('pageTitle', 1, false))
          .fontWeight(FontWeight.Bold)
          .fontColor(this.cardInkColor())
          .width('100%')

        if (this.cardModel.subtitle) {
          Text(this.cardModel.subtitle)
            .fontSize(Tokens.cappedFontVp('caption', 1, false))
            .lineHeight(Tokens.typeLineHeightVp('caption', 1, false))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(this.cardSecondaryColor())
            .width('100%')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)

      Divider().strokeWidth(Tokens.divider).color(this.cardBorderColor())

      Column({ space: Tokens.spaceM }) {
        ForEach(this.cardModel.messages, (msg: ChatExportCardMessage) => {
          if (msg.role === 'user') {
            Column({ space: Tokens.spaceXxs }) {
              Text(msg.text)
                .fontSize(Tokens.cappedFontVp('secondary', 1, false))
                .lineHeight(Tokens.typeLineHeightVp('secondary', 1, false))
                .fontColor(this.cardOnBubbleColor())
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
                .backgroundColor(this.cardBubbleColor())
                .borderRadius(Tokens.radiusBubble)
                .constraintSize({ maxWidth: '84%' })
              if (msg.timeLabel) {
                Text(msg.timeLabel)
                  .fontSize(Tokens.cappedFontVp('label', 1, false))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(this.cardSecondaryColor())
              }
            }
            .width('100%')
            .alignItems(HorizontalAlign.End)
          } else {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceS }) {
                Text(msg.speaker)
                  .fontSize(Tokens.cappedFontVp('label', 1, false))
                  .fontWeight(FontWeight.Bold)
                  .fontColor(this.cardSecondaryColor())
                  .layoutWeight(1)
                if (msg.timeLabel) {
                  Text(msg.timeLabel)
                    .fontSize(Tokens.cappedFontVp('label', 1, false))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(this.cardSecondaryColor())
                }
              }
              .width('100%')

              ForEach([this.cardDark], (dark: boolean) => {
                WithTheme({
                  colorMode: dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT,
                  theme: this.cardMarkdownTheme(dark)
                }) {
                  MarkdownText({
                    text: msg.text,
                    chatReply: true,
                    compactHeadings: true,
                    fixedType: true,
                    nativeTextSelection: false,
                    forceTheme: dark ? 'dark' : 'light'
                  })
                }
              }, (dark: boolean) => String(dark))
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .alignItems(HorizontalAlign.Start)
            .backgroundColor(this.cardSurfaceColor())
            .borderRadius(Tokens.radiusCard)
            .border({ width: Tokens.divider, color: this.cardBorderColor(), radius: Tokens.radiusCard })
          }
        }, (msg: ChatExportCardMessage) => msg.id)
      }
      .width('100%')

      Divider().strokeWidth(Tokens.divider).color(this.cardBorderColor())

      Row({ space: Tokens.spaceS }) {
        Text(this.cardModel.footerText)
          .fontSize(Tokens.cappedFontVp('label', 1, false))
          .fontWeight(FontWeight.Bold)
          .fontColor(this.cardSecondaryColor())
        if (this.cardModel.badgeText) {
          Text('· ' + this.cardModel.badgeText)
            .fontSize(Tokens.cappedFontVp('label', 1, false))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(this.cardSecondaryColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .width('100%')
      .justifyContent(FlexAlign.Center)
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(this.cardBgColor())
    .borderRadius(Tokens.radiusSheetCard)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.cardBorderColor(),
      radius: Tokens.radiusSheetCard
    })
    .id('chat.export.card.canvas')
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('export_chat'),
        subtitle: this.chatTitle,
        closeIdentity: 'export.close',
        showDivider: true,
        onClose: () => this.onClose()
      })

      Column({ space: Tokens.spaceM }) {
        Row({ space: Tokens.spaceXs }) {
          this.modeSegmentButton('markdown', tr('export_mode_markdown'), 'export.mode.markdown')
          this.modeSegmentButton('card', tr('export_mode_card'), 'export.mode.card')
        }
        .width('100%')
        .padding(Tokens.spaceXs)
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusCapsule)

        if (this.mode === 'card') {
          Column({ space: 0 }) {
            this.optionRow(tr('export_include_timestamps'), this.includeTimestamps, 'export.toggle.timestamps', (v: boolean) => {
              this.includeTimestamps = v;
            })
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            Row() {
              Row({ space: Tokens.spaceXxs }) {
                this.cardThemeButton(false, tr('export_card_theme_light'), $r('sys.symbol.sun_max'), 'export.card.theme.light')
                this.cardThemeButton(true, tr('export_card_theme_dark'), $r('sys.symbol.moon'), 'export.card.theme.dark')
              }
              .width('100%')
              .padding(Tokens.spaceXs)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusCapsule)
            }
            .width('100%')
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceS })
          }
          .width('100%')
          .backgroundColor(Colors.sheetCard)
          .borderRadius(Tokens.radiusCard)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: Colors.hairlineGlass,
            radius: Tokens.radiusCard
          })

          if (this.cardModel.omittedMessagesCount > 0) {
            Text(tr('export_card_omitted_notice').replace('{count}', String(this.cardModel.messages.length)))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .width('100%')
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
          }

          Scroll() {
            Column() {
              this.shareCardCanvas()
            }
            .width('100%')
            .padding({ bottom: Tokens.spaceL })
          }
          .width('100%')
          .layoutWeight(1)
          .scrollBar(BarState.Auto)
          .overlay(this.bottomScrollFade(Colors.sheetBackgroundTransparent, Colors.sheetBackground), { align: Alignment.Bottom })

          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              if (this.sharing) {
                LoadingProgress().width(15).height(15).color(Colors.onAction)
              } else {
                SymbolGlyph($r('sys.symbol.share'))
                  .fontSize(Tokens.cappedFontVp('buttonSecondary', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor([Colors.onAction])
              }
              Text(tr('export_card_save_share'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.onAction)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlBar })
          .backgroundColor(Colors.action)
          .enabled(!this.sharing && this.cardModel.messages.length > 0)
          .onClick(() => { void this.shareCardImage(); })
          .id('export.card.share')
        } else {
          Column({ space: 0 }) {
            this.optionRow(tr('export_include_timestamps'), this.includeTimestamps, 'export.toggle.timestamps', (v: boolean) => {
              this.includeTimestamps = v;
            })
            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            this.optionRow(tr('export_include_work_steps'), this.includeWorkSteps, 'export.toggle.work', (v: boolean) => {
              this.includeWorkSteps = v;
            })
            if (this.capturedTraceKey && this.traceCurrent()) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              this.optionRow(tr('wave44d_trace_debug_toggle'), this.traceCaptureEnabled, 'export.toggle.trace', (v: boolean) => {
                this.toggleTraceCapture(v);
              })
            }
          }
          .width('100%')
          .backgroundColor(Colors.sheetCard)
          .borderRadius(Tokens.radiusCard)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: Colors.hairlineGlass,
            radius: Tokens.radiusCard
          })

          if (this.traceCaptureEnabled && this.traceCurrent()) {
            Row({ space: Tokens.spaceS }) {
              Text(tr('wave44d_trace_entries').replace('{count}', String(this.traceEntryCount)))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .layoutWeight(1)
              Button({ type: ButtonType.Capsule }) {
                Text(tr('wave44d_trace_copy'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .accessibilityText(tr('wave44d_trace_copy'))
              .enabled(this.traceEntryCount > 0)
              .onClick(() => this.copyDiagnostics())
              .id('export.copy.trace')
            }
            .width('100%')
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
            .alignItems(VerticalAlign.Center)
          }

          Row({ space: Tokens.spaceS }) {
            Text(tr('export_preview_count').replace('{count}', String(this.exported.messageCount)))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .layoutWeight(1)
            if (this.exported.truncatedCount > 0) {
              PersonaStatusPill({
                tone: 'working',
                label: tr('export_truncated_badge').replace('{count}', String(this.exported.truncatedCount))
              })
            }
          }
          .width('100%')
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })

          Scroll() {
            Text(this.exported.markdown)
              .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .fontFamily('monospace')
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.ink)
              .width('100%')
              .copyOption(CopyOptions.LocalDevice)
              .id('export.preview.text')
          }
          .width('100%')
          .layoutWeight(1)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.codeSurface)
          .borderRadius(Tokens.radiusCard)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: Colors.hairlineGlass,
            radius: Tokens.radiusCard
          })
          .scrollBar(BarState.Auto)
          .overlay(this.bottomScrollFade(Colors.codeSurfaceTransparent, Colors.codeSurface), { align: Alignment.Bottom })

          Row({ space: Tokens.spaceS }) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph(IconActions.symbol('copy'))
                  .fontSize(Tokens.cappedFontVp('buttonSecondary', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor([Colors.onAction])
                Text(tr('export_copy_markdown'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.onAction)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
            }
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .backgroundColor(Colors.action)
            .onClick(() => this.copyMarkdown())
            .id('export.copy')

            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                if (this.sharing) {
                  LoadingProgress().width(15).height(15).color(Colors.ink)
                } else {
                  SymbolGlyph($r('sys.symbol.share'))
                    .fontSize(Tokens.cappedFontVp('buttonSecondary', this.env.fontScale, this.env.isCompactSlab))
                    .fontColor([Colors.ink])
                }
                Text(tr('export_save_share'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
            }
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .backgroundColor(Colors.control)
            .enabled(!this.sharing)
            .onClick(() => { void this.shareMarkdown(); })
            .id('export.share')
          }
          .width('100%')
        }
      }
      .width('100%')
      .layoutWeight(1)
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('export.sheet')
  }
}
