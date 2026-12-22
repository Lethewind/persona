/**
 * Voice, dictation, and talk-capsule coordination host extracted from Conversation.ets (#23046).
 *
 * Centralizes VoiceBar mounting, ComposerTalkCapsule / ComposerFieldHoldCatcher state,
 * PhoneDictationControl speech gates, and @Monitor context cleanup while preserving all UI IDs
 * and Wave 31C onOpenVoiceSettings wiring.
 */

import { ClientModel } from '../models/ClientModel';
import { DeviceFeatures, deviceFeatures } from '../models/DeviceFeatures';
import { ResourceRow, Wire } from '../models/Wire';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { PhoneStyle } from '../design/PhoneStyle';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import type { TalkCapsulePhase, TalkReleaseZone } from '../core/TalkCapsuleState';
import {
  ComposerFieldHoldCatcher,
  ComposerTalkCapsuleButton,
  ComposerTalkFloatingBubble,
  ComposerTalkModeButton
} from './ComposerTalkCapsule';
import type { ComposerFieldHoldCallbacks } from './ComposerTalkCapsule';
import { PhoneDictationControl } from './PhoneDictationControl';
import { SpeechSetupSheet } from './SpeechSetupSheet';
import { VoiceBar } from './VoiceBar';

const COMPOSER_GLOW_OUTSET: number = 14;

@ObservedV2
export class ConversationVoiceCoordinator {
  @Trace talkMode: boolean = false;
  @Trace talkOverlayVisible: boolean = false;
  @Trace talkOverlayPhase: TalkCapsulePhase = 'idle';
  @Trace talkOverlayZone: TalkReleaseZone = 'release-send';
  @Trace talkOverlayHeard: string = '';
  @Trace talkOverlayTranscribing: boolean = false;
  @Trace talkOverlayPulse: number = 0;
  @Trace fieldHoldActive: boolean = false;
  readonly fieldHoldCatcher: ComposerFieldHoldCatcher = new ComposerFieldHoldCatcher();
  fieldHoldTouchX: number = 0;
  fieldHoldTouchY: number = 0;

  reset(): void {
    this.talkMode = false;
    this.talkOverlayVisible = false;
    this.talkOverlayHeard = '';
    this.talkOverlayTranscribing = false;
    this.fieldHoldActive = false;
    this.fieldHoldCatcher?.cancel();
  }

  cancelFieldHold(): void {
    const wasFieldHold = this.fieldHoldActive;
    this.fieldHoldActive = false;
    if (wasFieldHold) {
      this.talkOverlayVisible = false;
      this.talkOverlayHeard = '';
      this.talkOverlayTranscribing = false;
    }
    this.fieldHoldCatcher?.cancel();
  }

  canStartVoiceInChat(model: ClientModel, device: DeviceFeatures = deviceFeatures): boolean {
    return device.canStartVoiceInChat(model);
  }

  dictationOwner(model: ClientModel): string {
    return JSON.stringify([model.connectionGeneration(), model.scope(), model.target()]);
  }

  voiceActiveHere(model: ClientModel, device: DeviceFeatures): boolean {
    const row = model.selected;
    if (!row || (row.kind !== 'session' && row.kind !== 'conversation')) return false;
    const machine = row.machine || (model.demo ? 'demo-mac' : '');
    const session = row.session || row.id;
    return device.isVoiceBoundTo(machine, session);
  }

  voiceBarLabel(model: ClientModel): string {
    const row = model.selected;
    if (!row) return tr('persona');
    if (row.kind === 'conversation' || Wire.bool(row.data(), 'assistant')) {
      return model.profile.name || tr('persona');
    }
    return Wire.text(row.data(), 'agent') || Wire.text(row.data(), 'launcher') || row.title || tr('persona');
  }

  applyOverlayState(
    visible: boolean,
    phase: TalkCapsulePhase,
    zone: TalkReleaseZone,
    heard: string,
    transcribing: boolean,
    pulseStep: number,
    fromFieldHold: boolean = false
  ): void {
    if (fromFieldHold) this.fieldHoldActive = visible;
    this.talkOverlayVisible = visible;
    this.talkOverlayPhase = phase;
    this.talkOverlayZone = zone;
    this.talkOverlayHeard = heard;
    this.talkOverlayTranscribing = transcribing;
    this.talkOverlayPulse = pulseStep;
  }

  makeFieldHoldCallbacks(
    model: ClientModel,
    isActive: () => boolean,
    isSendCurrent: () => boolean,
    isComposerAvailable: () => boolean,
    isAdmitted: () => boolean,
    isMounted: () => boolean,
    getHostContext: () => Object | undefined,
    onSendDraft: () => void,
    onRequestInputFocus: () => void
  ): ComposerFieldHoldCallbacks {
    return {
      owner: (): string => this.dictationOwner(model),
      draft: (): string => model.draft,
      active: isActive,
      demo: (): boolean => model.demo,
      language: (): string => model.language,
      chooseLanguage: (): string => model.dictationLocaleForChat(),
      hostContext: getHostContext,
      onStateChange: (
        visible: boolean,
        phase: TalkCapsulePhase,
        zone: TalkReleaseZone,
        heard: string,
        transcribing: boolean,
        pulseStep: number
      ): void => {
        this.applyOverlayState(visible, phase, zone, heard, transcribing, pulseStep, true);
      },
      onSendText: (text: string, owner: string): void => {
        if (owner !== this.dictationOwner(model) || !isSendCurrent() || !isComposerAvailable()) return;
        model.updateDraft(text);
        onSendDraft();
      },
      onEditText: (text: string, owner: string): void => {
        if (owner !== this.dictationOwner(model) || !isSendCurrent() || !isComposerAvailable()) return;
        model.updateDraft(text);
        onRequestInputFocus();
      },
      onAbandonText: (text: string, owner: string): void => {
        if (!isMounted() || owner !== this.dictationOwner(model) || !isAdmitted() || !isComposerAvailable()) return;
        model.updateDraft(text);
      },
      onSwitchKeyboard: (): void => {
        onRequestInputFocus();
      },
      prepareHubDictation: () => model.prepareHubDictationSocketFactory()
    };
  }

  handleFieldLongPress(
    expandedComposer: boolean,
    composerAvailable: boolean,
    draft: string,
    stopEditing: () => void,
    makeCallbacks: () => ComposerFieldHoldCallbacks
  ): void {
    if (!expandedComposer && !this.talkMode && composerAvailable && !draft.trim()) {
      stopEditing();
      this.fieldHoldCatcher.begin(this.fieldHoldTouchX, this.fieldHoldTouchY, makeCallbacks());
    }
  }

  handleFieldTouch(event: TouchEvent, makeCallbacks: () => ComposerFieldHoldCallbacks): void {
    const t = event.touches[0];
    if (!t) return;
    if (event.type === TouchType.Down) {
      this.fieldHoldTouchX = t.windowX;
      this.fieldHoldTouchY = t.windowY;
    } else if (this.fieldHoldCatcher.isActive()) {
      if (event.type === TouchType.Move) {
        this.fieldHoldCatcher.move(t.windowX, t.windowY, makeCallbacks());
      } else if (event.type === TouchType.Up) {
        this.fieldHoldCatcher.end(makeCallbacks());
      } else if (event.type === TouchType.Cancel) {
        this.fieldHoldCatcher.cancel(makeCallbacks());
      }
    }
  }

  insertDictationText(
    model: ClientModel,
    owner: string,
    text: string,
    admitted: boolean
  ): boolean {
    if (owner !== this.dictationOwner(model) || !admitted || model.draftLoading) return false;
    const draft = model.draft;
    const separator = /[a-zA-Z0-9]$/.test(draft) ? ' ' : '';
    if (draft.length + separator.length + text.length > Tokens.maxMessage) return false;
    model.updateDraft(draft + separator + text);
    return true;
  }
}

@ComponentV2
export struct ConversationVoiceHost {
  @Require @Param model: ClientModel;
  @Require @Param coordinator: ConversationVoiceCoordinator;
  @Param device: DeviceFeatures = deviceFeatures;
  @BuilderParam composerBody: () => void;
  @BuilderParam replyGlowOverlay: () => void;
  @Event onComposerAreaChange: (width: number, height: number) => void = () => {};
  @Event onOpenVoiceSettings: (page: string, row: ResourceRow) => void = (_page: string, _row: ResourceRow): void => {};

  private releaseAudioHost: (() => void) | undefined;

  aboutToAppear(): void {
    this.releaseAudioHost = this.device.attachVoiceAudioHost();
  }

  aboutToDisappear(): void {
    this.releaseAudioHost?.();
    this.releaseAudioHost = undefined;
  }

  @Monitor('model.selected', 'model.profile')
  voiceContextChanged(): void {
    this.coordinator.cancelFieldHold();
  }

  @Builder talkFloatingOverlay() {
    Column() {
      ComposerTalkFloatingBubble({
        visible: this.coordinator.talkOverlayVisible,
        phase: this.coordinator.talkOverlayPhase,
        zone: this.coordinator.talkOverlayZone,
        heard: this.coordinator.talkOverlayHeard,
        transcribing: this.coordinator.talkOverlayTranscribing,
        pulseStep: this.coordinator.talkOverlayPulse
      })
    }
    .width('100%')
    .hitTestBehavior(HitTestMode.None)
    .position({ x: 0, y: 0 })
    .markAnchor({ x: 0, y: '100%' })
    .offset({ y: -Tokens.spaceM })
  }

  build() {
    if (this.coordinator.voiceActiveHere(this.model, this.device)) {
      VoiceBar({
        model: this.model,
        label: this.coordinator.voiceBarLabel(this.model),
        onOpenSettings: (page: string, row: ResourceRow) => this.onOpenVoiceSettings(page, row)
      }).width('100%')
    } else if (['opening', 'still_opening', 'hanging_up', 'binding'].includes(this.device.starterCallPhase)) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          LoadingProgress()
            .width(18)
            .height(18)
            .color(Colors.link)
          Text(
            this.device.starterCallPhase === 'hanging_up'
              ? tr('starter_call_hanging_up')
              : this.device.starterCallPhase === 'still_opening'
                ? tr('starter_call_still_opening')
                : this.device.starterCallPhase === 'binding'
                  ? tr('starter_call_calling_label').replace('{label}', this.device.starterCallLabel || tr('persona'))
                  : tr('starter_call_opening')
          )
            .fontSize(Tokens.typeSize('secondary', nativeEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
            .id('chat.voice.dialing.status')
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 34 })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.danger)
            .fontSize(Tokens.typeSize('caption', nativeEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .enabled(this.device.starterCallPhase !== 'hanging_up')
            .onClick(() => this.cancel())
            .id('chat.voice.dialing.cancel')
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(Colors.surface)
        .borderRadius(25)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.75), color: Colors.link, radius: 25 })
        .shadow(PhoneStyle.floatingElevation(nativeEnvironment.dark))
        .id('chat.voice.dialing.bar')
      }
      .width('100%')
    } else {
      Stack() { this.composerBody() }
        .width('100%')
        .onAreaChange((_: Area, area: Area) => {
          this.onComposerAreaChange(Number(area.width), Number(area.height));
        })
        .overlay(this.replyGlowOverlay(), {
          align: Alignment.TopStart,
          offset: { x: -COMPOSER_GLOW_OUTSET, y: -COMPOSER_GLOW_OUTSET }
        })
        .overlay(this.talkFloatingOverlay(), { align: Alignment.TopStart })
    }
  }

  private cancel(): void {
    this.device.cancelStarterVoiceCall();
  }
}

@ComponentV2
export struct ConversationTalkModeControl {
  @Require @Param coordinator: ConversationVoiceCoordinator;
  @Require @Param ink: ResourceColor;
  @Require @Param actionSize: number;
  @Require @Param microphoneSize: number;
  @Param controlsActive: boolean = false;
  @Event onStopEditing: () => void = () => {};
  @Event onRequestInputFocus: () => void = () => {};

  build() {
    ComposerTalkModeButton({
      modeOn: this.coordinator.talkMode,
      ink: this.ink,
      target: this.actionSize,
      symbolSize: this.microphoneSize,
      active: this.controlsActive,
      onToggle: () => {
        const next = !this.coordinator.talkMode;
        this.coordinator.talkMode = next;
        if (next) {
          this.onStopEditing();
        } else {
          this.coordinator.talkOverlayVisible = false;
          this.onRequestInputFocus();
        }
      }
    })
  }
}

@ComponentV2
export struct ConversationTalkCapsuleStrip {
  @Require @Param model: ClientModel;
  @Require @Param coordinator: ConversationVoiceCoordinator;
  @Require @Param actionSize: number;
  @Param controlsActive: boolean = false;
  @Event canSendCurrent: () => boolean = (): boolean => false;
  @Event canAdmission: () => boolean = (): boolean => false;
  @Event isMounted: () => boolean = (): boolean => false;
  @Event isComposerAvailable: () => boolean = (): boolean => false;
  @Event onSendDraft: () => void = () => {};
  @Event onRequestInputFocus: () => void = () => {};

  build() {
    ComposerTalkCapsuleButton({
      owner: this.coordinator.dictationOwner(this.model),
      draft: this.model.draft,
      queued: this.model.agentQueuesMessages(),
      active: this.controlsActive,
      demo: this.model.demo,
      language: this.model.language,
      minHeight: this.actionSize,
      chooseLanguage: () => this.model.dictationLocaleForChat(),
      onStateChange: (
        visible: boolean,
        phase: TalkCapsulePhase,
        zone: TalkReleaseZone,
        heard: string,
        transcribing: boolean,
        pulseStep: number
      ) => {
        this.coordinator.applyOverlayState(visible, phase, zone, heard, transcribing, pulseStep, false);
      },
      onSendText: (text: string, owner: string) => {
        if (owner !== this.coordinator.dictationOwner(this.model) || !this.canSendCurrent() || !this.isComposerAvailable()) return;
        this.coordinator.talkMode = false;
        this.model.updateDraft(text);
        this.onSendDraft();
      },
      onEditText: (text: string, owner: string) => {
        if (owner !== this.coordinator.dictationOwner(this.model) || !this.canSendCurrent() || !this.isComposerAvailable()) return;
        this.coordinator.talkMode = false;
        this.model.updateDraft(text);
        this.onRequestInputFocus();
      },
      onAbandonText: (text: string, owner: string) => {
        if (!this.isMounted() || owner !== this.coordinator.dictationOwner(this.model) || !this.canAdmission() || !this.isComposerAvailable()) return;
        this.coordinator.talkMode = false;
        this.model.updateDraft(text);
      },
      onSwitchKeyboard: () => {
        this.coordinator.talkMode = false;
        this.onRequestInputFocus();
      },
      prepareHubDictation: () => this.model.prepareHubDictationSocketFactory()
    })
  }
}

@ComponentV2
export struct ConversationVoiceStartButton {
  @Require @Param model: ClientModel;
  @Param device: DeviceFeatures = deviceFeatures;
  @Require @Param ink: ResourceColor;
  @Require @Param actionSize: number;
  @Param controlsActive: boolean = false;
  @Event onStopEditing: () => void = () => {};
  @Local private speechSetupOpen: boolean = false;

  @Builder speechSetupSheetContent() {
    if (this.device.voiceCallsOffer) {
      SpeechSetupSheet({
        offer: this.device.voiceCallsOffer,
        onSubmit: async (key: string): Promise<void> => {
          await this.device.submitCallsSpeechSetup(key);
        },
        onDone: () => {
          this.speechSetupOpen = false;
        },
        onClose: () => {
          this.speechSetupOpen = false;
        }
      })
    }
  }

  build() {
    if (this.device.canStartVoiceInChat(this.model)) {
      Row() {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.phone_fill'))
            .fontSize('18vp')
            .fontColor([this.ink])
        }
        .attributeModifier(ButtonStyles.quiet)
        .width(this.actionSize)
        .height(this.actionSize)
        .padding(0)
        .responseRegion(ButtonStyles.touchRegion(this.actionSize))
        .accessibilityText(
          !this.device.canStartVoice() && !this.model.demo && this.device.voiceCallsOffer
            ? tr('speech_setup_button').replace('{service}', this.device.voiceCallsOffer.name)
            : tr('voice_start')
        )
        .bindTips(
          !this.device.canStartVoice() && !this.model.demo && this.device.voiceCallsOffer
            ? tr('speech_setup_button').replace('{service}', this.device.voiceCallsOffer.name)
            : tr('voice_start')
        )
        .enabled(this.controlsActive)
        .onClick(() => {
          Haptics.impactMedium();
          this.onStopEditing();
          if (!this.device.canStartVoice() && !this.model.demo && this.device.voiceCallsOffer) {
            this.speechSetupOpen = true;
            return;
          }
          this.device.startVoiceInChat(this.model).catch(() => {});
        })
        .id('chat.voice.start')

        Column().width(0).height(0).bindSheet($$this.speechSetupOpen, this.speechSetupSheetContent(), {
          height: SheetSize.LARGE,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.speechSetupOpen = false; }
        })
      }
    }
  }
}

@ComponentV2
export struct ConversationDictationButton {
  @Require @Param model: ClientModel;
  @Require @Param coordinator: ConversationVoiceCoordinator;
  @Require @Param ink: ResourceColor;
  @Require @Param actionSize: number;
  @Require @Param microphoneSize: number;
  @Param resting: boolean = false;
  @Param controlsActive: boolean = false;
  @Param sending: boolean = false;
  @Param showButton: boolean = true;
  @Param openRequest: number = 0;
  @Event canSendCurrent: () => boolean = (): boolean => false;
  @Event isComposerAvailable: () => boolean = (): boolean => false;
  @Event onRequestInputFocus: () => void = () => {};

  build() {
    PhoneDictationControl({
      owner: this.coordinator.dictationOwner(this.model),
      ink: this.ink,
      target: this.actionSize,
      resting: this.resting,
      symbolSize: this.microphoneSize,
      active: this.controlsActive,
      showButton: this.showButton,
      openRequest: this.openRequest,
      language: this.model.language,
      chooseLanguage: () => this.model.dictationLocaleForChat(),
      onListeningIn: (locale: string) => this.model.rememberDictationLocale(locale),
      allowed: (owner: string) => owner === this.coordinator.dictationOwner(this.model) && this.canSendCurrent() && this.isComposerAvailable(),
      keyboard: () => this.onRequestInputFocus(),
      prepareHubDictation: () => this.model.prepareHubDictationSocketFactory(),
      insert: (text: string, owner: string): boolean => {
        const admitted = this.canSendCurrent() && this.isComposerAvailable() && !this.sending;
        return this.coordinator.insertDictationText(this.model, owner, text, admitted);
      }
    })
  }
}
