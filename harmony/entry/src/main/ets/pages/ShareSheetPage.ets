import { common, UIExtensionContentSession } from '@kit.AbilityKit';
import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { systemShare } from '@kit.ShareKit';
import type {
  ShareDraftMode,
  ShareExtensionPayload,
  ShareExtensionState,
  ShareMediaItem,
  ShareTargetOption
} from '../core/ShareExtensionFlow';
import {
  buildDefaultShareTargets,
  buildShareHandoffEnvelope,
  canDispatchConfirmedSend,
  createInitialShareExtensionState,
  hydrateSharePayloadFromSerializedJson,
  mergeSharePrefill,
  normalizeShareExtensionPayload,
  setShareExtensionConfirmArmed,
  setShareExtensionMode
} from '../core/ShareExtensionFlow';
import { Colors } from '../design/Colors';
import { PersonaSectionLabel, PersonaStatusPill } from '../design/NormalizedPrimitives';
import type { PersonaStatusTone } from '../design/NormalizedPrimitives';
import { Strings, tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ShareExtensionPreFill, ShareLaunchBridge } from '../platform/ShareExtensionPreFill';
import { loadShareTargetsFromLocalStore, stageShareHandoff } from '../platform/ShareHandoffStore';
import { HeadlessHubService } from '../xiaoyi/HeadlessHubService';
import { XiaoYiRuntimeContext } from '../xiaoyi/XiaoYiRuntimeContext';

interface ShareEntityChip {
  key: string;
  label: string;
  tone: PersonaStatusTone;
}

function emptyPayload(): ShareExtensionPayload {
  return normalizeShareExtensionPayload([]);
}

@Entry
@ComponentV2
struct ShareSheetPage {
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private shareState: ShareExtensionState = createInitialShareExtensionState(
    emptyPayload(),
    buildDefaultShareTargets(),
    undefined,
    ShareExtensionPreFill.isOcrAvailable()
  );
  @Local private draftInput: string = '';
  @Local private extracting: boolean = false;
  @Local private submitting: boolean = false;
  @Local private statusMessage: string = '';
  @Local private statusIsWarning: boolean = false;

  private session: UIExtensionContentSession | undefined = undefined;
  private bridge: ShareLaunchBridge | undefined = undefined;
  private hostContext: common.UIExtensionContext | undefined = undefined;
  private alive: boolean = true;
  private preFillSeq: number = 0;
  private userEditedDraft: boolean = false;
  private lastProgrammaticDraft: string = '';

  aboutToAppear(): void {
    this.alive = true;
    try {
      const host = this.getUIContext().getHostContext() as common.UIExtensionContext | undefined;
      this.hostContext = host;
      if (host?.resourceManager) {
        Strings.bind(host.resourceManager);
      }
      if (host?.config) {
        nativeEnvironment.update(host.config);
      }
    } catch (_) {}

    const storage = this.getUIContext().getSharedLocalStorage();
    if (storage) {
      this.session = storage.get<UIExtensionContentSession>('shareSession');
      this.bridge = storage.get<ShareLaunchBridge>('shareLaunchBridge');
      const initialJson = this.bridge?.payloadJson || storage.get<string>('sharePayloadJson') || '';
      if (initialJson) {
        this.applyPayloadJson(initialJson);
      }
      if (this.bridge) {
        this.bridge.subscribe((updatedJson: string): void => {
          if (!this.alive) return;
          this.applyPayloadJson(updatedJson);
        });
      }
    }

    if (this.hostContext) {
      loadShareTargetsFromLocalStore(this.hostContext).then((targets: ShareTargetOption[]): void => {
        if (!this.alive || targets.length === 0) return;
        const selectedExists = targets.some((t: ShareTargetOption): boolean => t.id === this.shareState.selectedTargetId);
        this.shareState = {
          payload: this.shareState.payload,
          mode: this.shareState.mode,
          targets: targets,
          selectedTargetId: selectedExists ? this.shareState.selectedTargetId : targets[0].id,
          draftText: this.shareState.draftText,
          todoTitle: this.shareState.todoTitle,
          dueDate: this.shareState.dueDate,
          dueAt: this.shareState.dueAt,
          location: this.shareState.location,
          urls: this.shareState.urls,
          emails: this.shareState.emails,
          ocrText: this.shareState.ocrText,
          ocrApplied: this.shareState.ocrApplied,
          ocrSupported: this.shareState.ocrSupported,
          confirmSendArmed: this.shareState.confirmSendArmed,
          autoSend: false
        };
      }).catch((): void => {});
    }
  }

  aboutToDisappear(): void {
    this.alive = false;
    this.preFillSeq++;
    this.bridge?.unsubscribe();
    this.bridge = undefined;
    this.session = undefined;
  }

  private applyPayloadJson(rawJson: string): void {
    const payload = hydrateSharePayloadFromSerializedJson(rawJson);
    const prevMode = this.shareState.mode;
    const prevTargetId = this.shareState.selectedTargetId;
    const prevArmed = this.shareState.confirmSendArmed;
    const nextState = createInitialShareExtensionState(
      payload,
      this.shareState.targets,
      undefined,
      ShareExtensionPreFill.isOcrAvailable()
    );
    this.shareState = {
      payload: nextState.payload,
      mode: prevMode,
      targets: nextState.targets,
      selectedTargetId: prevTargetId || nextState.selectedTargetId,
      draftText: this.userEditedDraft ? this.draftInput : nextState.draftText,
      todoTitle: nextState.todoTitle,
      dueDate: nextState.dueDate,
      dueAt: nextState.dueAt,
      location: nextState.location,
      urls: nextState.urls,
      emails: nextState.emails,
      ocrText: nextState.ocrText,
      ocrApplied: nextState.ocrApplied,
      ocrSupported: nextState.ocrSupported,
      confirmSendArmed: prevMode === 'send' ? prevArmed : false,
      autoSend: false
    };
    if (!this.userEditedDraft) {
      this.lastProgrammaticDraft = nextState.draftText;
      this.draftInput = nextState.draftText;
    }
    void this.runPreFill(false, true);
  }

  private async runPreFill(runOcr: boolean, forceRestart: boolean = false): Promise<void> {
    if (this.extracting && !runOcr && !forceRestart) return;
    const seq = ++this.preFillSeq;
    const payloadSnapshot = this.shareState.payload;
    this.extracting = true;
    this.statusMessage = '';
    this.statusIsWarning = false;
    try {
      const res = await ShareExtensionPreFill.extractTextAndEntities(payloadSnapshot, runOcr);
      if (!this.alive || seq !== this.preFillSeq) return;
      const merged = mergeSharePrefill(payloadSnapshot, res.ocrText, res.prefill);
      const nextDraft = this.userEditedDraft ? this.draftInput : (merged.draftText || this.draftInput);
      this.shareState = {
        payload: payloadSnapshot,
        mode: this.shareState.mode,
        targets: this.shareState.targets,
        selectedTargetId: this.shareState.selectedTargetId,
        draftText: nextDraft,
        todoTitle: merged.todoTitle,
        dueDate: merged.dueDate,
        dueAt: merged.dueAt,
        location: merged.location,
        urls: merged.urls,
        emails: merged.emails,
        ocrText: merged.ocrText,
        ocrApplied: this.shareState.ocrApplied || runOcr,
        ocrSupported: res.ocrSupported,
        confirmSendArmed: this.shareState.confirmSendArmed,
        autoSend: false
      };
      if (!this.userEditedDraft) {
        this.lastProgrammaticDraft = nextDraft;
        this.draftInput = nextDraft;
      }
      if (runOcr) {
        if (!res.ocrSupported) {
          this.statusMessage = tr('share_ext_ocr_unsupported');
          this.statusIsWarning = true;
        } else if (merged.ocrText.length > 0) {
          this.statusMessage = tr('share_ext_ocr_done_chars').replace('{count}', String(merged.ocrText.length));
        } else if (payloadSnapshot.mediaItems.length > 0) {
          this.statusMessage = tr('share_ext_ocr_done_no_text');
        }
      }
    } finally {
      if (this.alive && seq === this.preFillSeq) this.extracting = false;
    }
  }

  private entityChips(): ShareEntityChip[] {
    const chips: ShareEntityChip[] = [];
    const dateValue = this.shareState.dueAt || this.shareState.dueDate;
    if (dateValue) {
      chips.push({
        key: 'date:' + dateValue,
        label: tr('share_ext_entity_date').replace('{value}', dateValue),
        tone: 'ai'
      });
    }
    if (this.shareState.location) {
      chips.push({
        key: 'loc:' + this.shareState.location,
        label: tr('share_ext_entity_location').replace('{value}', this.shareState.location),
        tone: 'teal'
      });
    }
    if (this.shareState.urls.length > 0) {
      chips.push({
        key: 'url:' + this.shareState.urls[0],
        label: tr('share_ext_entity_url').replace('{value}', this.shareState.urls[0]),
        tone: 'needs'
      });
    }
    if (this.shareState.emails.length > 0) {
      chips.push({
        key: 'email:' + this.shareState.emails[0],
        label: tr('share_ext_entity_email').replace('{value}', this.shareState.emails[0]),
        tone: 'neutral'
      });
    }
    return chips;
  }

  private mediaBadgeLabel(): string {
    const count = this.shareState.payload.mediaItems.length;
    if (count <= 1) return tr('share_ext_media_badge_one');
    return tr('share_ext_media_badge_many').replace('{count}', String(count));
  }

  private selectMode(mode: ShareDraftMode): void {
    Haptics.selection();
    this.statusMessage = '';
    this.statusIsWarning = false;
    this.shareState = setShareExtensionMode({
      payload: this.shareState.payload,
      mode: this.shareState.mode,
      targets: this.shareState.targets,
      selectedTargetId: this.shareState.selectedTargetId,
      draftText: this.draftInput,
      todoTitle: this.shareState.todoTitle,
      dueDate: this.shareState.dueDate,
      dueAt: this.shareState.dueAt,
      location: this.shareState.location,
      urls: this.shareState.urls,
      emails: this.shareState.emails,
      ocrText: this.shareState.ocrText,
      ocrApplied: this.shareState.ocrApplied,
      ocrSupported: this.shareState.ocrSupported,
      confirmSendArmed: this.shareState.confirmSendArmed,
      autoSend: false
    }, mode);
  }

  private selectTarget(targetId: string): void {
    Haptics.selection();
    this.shareState = {
      payload: this.shareState.payload,
      mode: this.shareState.mode,
      targets: this.shareState.targets,
      selectedTargetId: targetId,
      draftText: this.draftInput,
      todoTitle: this.shareState.todoTitle,
      dueDate: this.shareState.dueDate,
      dueAt: this.shareState.dueAt,
      location: this.shareState.location,
      urls: this.shareState.urls,
      emails: this.shareState.emails,
      ocrText: this.shareState.ocrText,
      ocrApplied: this.shareState.ocrApplied,
      ocrSupported: this.shareState.ocrSupported,
      confirmSendArmed: this.shareState.confirmSendArmed,
      autoSend: false
    };
  }

  private targetSubtitle(target: ShareTargetOption): string {
    if (target.subtitle) return target.subtitle;
    return target.profileId ? tr('share_ext_target_assistant_sub') : tr('share_ext_target_stage_sub');
  }

  private terminateSession(completed: boolean): void {
    const sess = this.session;
    if (!sess) return;
    let code = completed ? 1 : 0;
    try {
      if (canIUse('SystemCapability.Collaboration.SystemShare')) {
        code = completed ? systemShare.ShareAbilityResultCode.CLOSE : systemShare.ShareAbilityResultCode.BACK;
      }
    } catch (_) {}
    try {
      sess.terminateSelfWithResult({ resultCode: code }).catch((): void => {
        try { sess.terminateSelf().catch((): void => {}); } catch (_) {}
      });
    } catch (_) {
      try { sess.terminateSelf().catch((): void => {}); } catch (_) {}
    }
  }

  private async openPersonaWithStagedHandoff(forceDraftMode: boolean = false): Promise<void> {
    const host = this.hostContext;
    if (!host) {
      this.terminateSession(false);
      return;
    }
    const token = util.generateRandomUUID().toLowerCase();
    const stateToStage: ShareExtensionState = {
      payload: this.shareState.payload,
      mode: forceDraftMode ? 'draft' : this.shareState.mode,
      targets: this.shareState.targets,
      selectedTargetId: this.shareState.selectedTargetId,
      draftText: this.draftInput,
      todoTitle: this.shareState.todoTitle,
      dueDate: this.shareState.dueDate,
      dueAt: this.shareState.dueAt,
      location: this.shareState.location,
      urls: this.shareState.urls,
      emails: this.shareState.emails,
      ocrText: this.shareState.ocrText,
      ocrApplied: this.shareState.ocrApplied,
      ocrSupported: this.shareState.ocrSupported,
      confirmSendArmed: false,
      autoSend: false
    };
    const envelope = buildShareHandoffEnvelope(stateToStage, token, Date.now());
    await stageShareHandoff(host, envelope);

    const bundleName: string = host.applicationInfo ? host.applicationInfo.name : '';
    try {
      await host.startAbility({
        bundleName: bundleName || undefined,
        abilityName: 'EntryAbility',
        action: 'ohos.want.action.viewData',
        uri: 'persona://open?dest=share&handoffToken=' + encodeURIComponent(token),
        parameters: {
          personaShareHandoffToken: token
        }
      });
    } catch (_) {}
    this.terminateSession(true);
  }

  private async handlePrimaryAction(): Promise<void> {
    if (this.submitting) return;
    const trimmedDraft = this.draftInput.trim();
    if (!trimmedDraft && !this.shareState.payload.hasContent) {
      this.terminateSession(false);
      return;
    }
    this.shareState.draftText = this.draftInput;
    this.submitting = true;
    this.statusMessage = '';
    this.statusIsWarning = false;

    try {
      if (this.shareState.mode === 'send') {
        if (!canDispatchConfirmedSend(this.shareState, true)) {
          this.statusMessage = tr('share_ext_confirm_send_warning');
          this.statusIsWarning = true;
          return;
        }
        const host = this.hostContext;
        if (host) {
          const target = this.shareState.targets.find((t: ShareTargetOption): boolean => t.id === this.shareState.selectedTargetId) ||
            this.shareState.targets[0];
          const hub = new HeadlessHubService(host);
          try {
            const clientMsgId = util.generateRandomUUID().toLowerCase();
            await hub.sendShareMessage(
              trimmedDraft,
              target?.profileId || '',
              target?.managerId || undefined,
              target?.machineId || '',
              target?.sessionId || '',
              clientMsgId
            );
            Haptics.success();
            this.terminateSession(true);
            return;
          } catch (error) {
            this.statusMessage = XiaoYiRuntimeContext.formatError(error as Error) || tr('share_ext_send_fallback_staged');
            this.statusIsWarning = true;
            await this.openPersonaWithStagedHandoff(true);
            return;
          } finally {
            await hub.close();
          }
        }
      }
      await this.openPersonaWithStagedHandoff(false);
    } finally {
      if (this.alive) this.submitting = false;
    }
  }

  private primaryButtonLabel(): string {
    if (this.submitting && this.shareState.mode === 'send') {
      return tr('share_ext_action_sending');
    }
    if (this.shareState.mode === 'send' && this.shareState.confirmSendArmed) {
      return tr('share_ext_action_send_now');
    }
    return tr('share_ext_action_open_persona');
  }

  private primaryButtonEnabled(): boolean {
    if (this.submitting) return false;
    if (this.shareState.mode === 'send') {
      const candidate: ShareExtensionState = {
        payload: this.shareState.payload,
        mode: this.shareState.mode,
        targets: this.shareState.targets,
        selectedTargetId: this.shareState.selectedTargetId,
        draftText: this.draftInput,
        todoTitle: this.shareState.todoTitle,
        dueDate: this.shareState.dueDate,
        dueAt: this.shareState.dueAt,
        location: this.shareState.location,
        urls: this.shareState.urls,
        emails: this.shareState.emails,
        ocrText: this.shareState.ocrText,
        ocrApplied: this.shareState.ocrApplied,
        ocrSupported: this.shareState.ocrSupported,
        confirmSendArmed: this.shareState.confirmSendArmed,
        autoSend: false
      };
      return canDispatchConfirmedSend(candidate, true);
    }
    return this.draftInput.trim().length > 0 || this.shareState.payload.hasContent;
  }

  @Builder modeChip(mode: ShareDraftMode, label: string, testId: string) {
    Button(label, { type: ButtonType.Capsule })
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(this.shareState.mode === mode ? FontWeight.Medium : FontWeight.Regular)
      .backgroundColor(this.shareState.mode === mode ? Colors.action : Colors.control)
      .fontColor(this.shareState.mode === mode ? Colors.onAction : Colors.ink)
      .onClick(() => {
        this.selectMode(mode);
      })
      .id(testId)
  }

  build() {
    Column({ space: 0 }) {
      Row({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.xmark'))
            .fontSize(Tokens.symbolFont)
            .fontColor([Colors.ink])
        }
        .width(Tokens.controlBar)
        .height(Tokens.controlBar)
        .backgroundColor(Colors.control)
        .accessibilityText(tr('share_ext_close_a11y'))
        .onClick(() => {
          Haptics.tap();
          this.terminateSession(false);
        })
        .id('share.ext.close')

        Column({ space: Tokens.spaceXxs }) {
          Text(tr('share_ext_header_title'))
            .fontSize(Tokens.typeSize('navTitle', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('navTitle'))
            .maxFontScale(Tokens.typeMaxScale('navTitle'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Text(tr('share_ext_header_subtitle'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Center)

        Blank().width(Tokens.controlBar).accessibilityLevel('no')
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceS })
      .alignItems(VerticalAlign.Center)

      Divider().strokeWidth(Tokens.divider).color(Colors.hairlineGlass)

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          PersonaSectionLabel({ text: tr('share_ext_preview_section') })

          Column({ space: Tokens.spaceS }) {
            if (!this.shareState.payload.hasContent) {
              Text(tr('share_ext_empty_content'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              if (this.shareState.payload.title) {
                Text(this.shareState.payload.title)
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .width('100%')
                  .maxLines(2)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              if (this.shareState.payload.url) {
                Text(this.shareState.payload.url)
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.link)
                  .width('100%')
                  .maxLines(2)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              if (this.shareState.payload.mediaItems.length > 0) {
                Flex({
                  wrap: FlexWrap.Wrap,
                  alignItems: ItemAlign.Center,
                  alignContent: FlexAlign.Center,
                  space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
                }) {
                  PersonaStatusPill({
                    tone: 'teal',
                    label: this.mediaBadgeLabel(),
                    symbol: $r('sys.symbol.picture'),
                    identity: 'share.ext.media_badge'
                  })
                  ForEach(this.shareState.payload.mediaItems, (item: ShareMediaItem) => {
                    PersonaStatusPill({
                      tone: 'neutral',
                      label: item.fileName
                    })
                  }, (item: ShareMediaItem) => item.uri)
                }.width('100%')
              }
            }

            if (this.shareState.payload.rejectedUris.length > 0) {
              Text(tr('share_ext_rejected_uri_notice').replace('{count}', String(this.shareState.payload.rejectedUris.length)))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs)
                .width('100%')
            }

            if (this.shareState.payload.hasContent) {
              Flex({
                wrap: FlexWrap.Wrap,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
              }) {
                Button(this.extracting ? tr('share_ext_running_ocr_button') : tr('share_ext_run_ocr_button'), {
                  type: ButtonType.Capsule
                })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.link)
                  .enabled(!this.extracting)
                  .onClick(() => {
                    Haptics.tap();
                    void this.runPreFill(true);
                  })
                  .id('share.ext.run_ocr')

                ForEach(this.entityChips(), (chip: ShareEntityChip) => {
                  PersonaStatusPill({
                    tone: chip.tone,
                    label: chip.label
                  })
                }, (chip: ShareEntityChip) => chip.key)
              }.width('100%')
            }

            if (this.statusMessage) {
              Text(this.statusMessage)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.statusIsWarning ? Colors.needs : Colors.positive)
                .width('100%')
            }
          }
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.sheetCard)
          .borderRadius(Tokens.radiusCard)
          .alignItems(HorizontalAlign.Start)

          PersonaSectionLabel({ text: tr('share_ext_draft_section') })

          TextArea({
            text: this.draftInput,
            placeholder: tr('share_ext_draft_placeholder')
          })
            .width('100%')
            .constraintSize({ minHeight: 96 })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusCard)
            .padding(Tokens.spaceM)
            .onChange((val: string): void => {
              if (val !== this.lastProgrammaticDraft) {
                this.userEditedDraft = true;
              }
              this.draftInput = val;
              this.shareState.draftText = val;
            })
            .id('share.ext.draft_input')

          PersonaSectionLabel({ text: tr('share_ext_target_section') })

          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
          }) {
            ForEach(this.shareState.targets, (target: ShareTargetOption) => {
              Button({ type: ButtonType.Capsule }) {
                Column({ space: 0 }) {
                  Text(target.label)
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.shareState.selectedTargetId === target.id ? Colors.onAction : Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                  Text(this.targetSubtitle(target))
                    .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(this.shareState.selectedTargetId === target.id ? Colors.onAction : Colors.secondary)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }.alignItems(HorizontalAlign.Start)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .backgroundColor(this.shareState.selectedTargetId === target.id ? Colors.action : Colors.control)
              .onClick(() => {
                this.selectTarget(target.id);
              })
              .id('share.ext.target.' + target.id)
            }, (target: ShareTargetOption) => target.id)
          }.width('100%')

          PersonaSectionLabel({ text: tr('share_ext_mode_section') })

          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
          }) {
            this.modeChip('draft', tr('share_ext_mode_draft'), 'share.ext.mode.draft')
            this.modeChip('todo', tr('share_ext_mode_todo'), 'share.ext.mode.todo')
            this.modeChip('send', tr('share_ext_mode_send'), 'share.ext.mode.send')
          }.width('100%')

          if (this.shareState.mode === 'send') {
            Row({ space: Tokens.spaceS }) {
              Column({ space: Tokens.spaceXxs }) {
                Text(tr('share_ext_confirm_send_toggle'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .width('100%')
                Text(tr('share_ext_confirm_send_warning'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.needs)
                  .width('100%')
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              Toggle({ type: ToggleType.Switch, isOn: this.shareState.confirmSendArmed })
                .accessibilityText(tr('share_ext_confirm_send_toggle_a11y'))
                .onChange((isOn: boolean): void => {
                  Haptics.selection();
                  this.shareState = setShareExtensionConfirmArmed(this.shareState, isOn);
                })
                .id('share.ext.confirm_send_toggle')
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.needsWash)
            .borderRadius(Tokens.radiusCard)
            .alignItems(VerticalAlign.Center)
          }
        }
        .width('100%')
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
        .alignItems(HorizontalAlign.Start)
      }
      .layoutWeight(1)
      .width('100%')
      .scrollBar(BarState.Off)

      Divider().strokeWidth(Tokens.divider).color(Colors.hairlineGlass)

      Flex({
        wrap: FlexWrap.Wrap,
        justifyContent: FlexAlign.End,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
      }) {
        Button(tr('share_ext_action_cancel'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .backgroundColor(Colors.control)
          .fontColor(Colors.ink)
          .onClick(() => {
            Haptics.tap();
            this.terminateSession(false);
          })
          .id('share.ext.cancel')

        Button(this.primaryButtonLabel(), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
          .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonPrimary'))
          .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .enabled(this.primaryButtonEnabled())
          .onClick(() => {
            Haptics.tap();
            void this.handlePrimaryAction();
          })
          .id('share.ext.submit')
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('share.ext.root')
  }
}
