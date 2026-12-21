import { formatCallElapsed } from '../core/VoiceBarLogic';
import type { LiveCallRecord } from '../core/UrgentCallSession';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { IconActions } from '../design/IconActions';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { DeviceFeatures, deviceFeatures } from '../models/DeviceFeatures';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { shellBannerMetrics } from '../models/ShellBannerMetrics';

@ComponentV2
export struct CallReturnPill {
  @Param showVoicePill: boolean = false;
  @Event onReturnVoice: () => void = () => {};
  @Event onReturnUrgent: () => void = () => {};
  @Event onEndRemoteLiveCall: (callId: string) => void = () => {};

  @Local private device: DeviceFeatures = deviceFeatures;
  @Local private urgent: UrgentCallCenter = urgentCallCenter;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private elapsedSeconds: number = 0;

  private ticker: number = -1;

  aboutToAppear(): void {
    this.syncTimer();
    this.ticker = setInterval(() => this.syncTimer(), 1000);
  }

  aboutToDisappear(): void {
    shellBannerMetrics.setCallPillHeight(0);
    if (this.ticker !== -1) {
      clearInterval(this.ticker);
      this.ticker = -1;
    }
  }

  private syncTimer(): void {
    if (this.device.voiceActive && this.device.voiceStartedAt > 0) {
      this.elapsedSeconds = Math.max(0, Math.floor((Date.now() - this.device.voiceStartedAt) / 1000));
    } else {
      this.elapsedSeconds = 0;
    }
  }

  private remoteCalls(): LiveCallRecord[] {
    return this.urgent.remoteLiveCalls();
  }

  private cancel(): void {
    this.device.cancelStarterVoiceCall();
  }

  build() {
    Column({ space: Tokens.spaceXs }) {
      if (this.urgent.hasMinimizedCall() && this.urgent.activeCall) {
        Row({ space: Tokens.spaceS }) {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceS }) {
              Circle()
                .width(10)
                .height(10)
                .fill(this.urgent.activeReviewId ? Colors.link : Colors.danger)
              Text(this.urgent.activeCall.title || tr('urgent_call_badge'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Text('· ' + formatCallElapsed(this.urgent.elapsedSeconds))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .maxLines(1)
            }
            .width('100%')
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .alignItems(VerticalAlign.Center)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Color.Transparent)
          .constraintSize({ minHeight: Tokens.touch })
          .layoutWeight(1)
          .accessibilityText(tr('call_return_pill_hint'))
          .onClick(() => {
            Haptics.tap();
            this.onReturnUrgent();
          })
          .id('call.return.urgent')

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('voice_end'))
              .fontSize('16vp')
              .fontColor([Colors.onAction])
          }
          .buttonStyle(ButtonStyleMode.EMPHASIZED)
          .backgroundColor(Colors.danger)
          .width(36)
          .height(36)
          .padding(0)
          .responseRegion(ButtonStyles.touchRegion(36))
          .accessibilityText(tr('voice_end'))
          .onClick(() => {
            Haptics.warning();
            this.urgent.hangUp().catch(() => {});
          })
          .id('call.return.urgent.end')
        }
        .width('100%')
        .padding({ left: Tokens.spaceXs, right: Tokens.spaceS, top: 2, bottom: 2 })
        .backgroundColor(Colors.tealWash)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusCapsule)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.75),
          color: this.urgent.activeReviewId ? Colors.link : Colors.danger,
          radius: Tokens.radiusCapsule
        })
        .shadow(PhoneStyle.floatingElevation(this.env.dark))
      }

      if (this.showVoicePill && this.device.voiceActive) {
        Row({ space: Tokens.spaceS }) {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceS }) {
              Circle()
                .width(10)
                .height(10)
                .fill(this.device.voiceMuted ? Colors.secondary : Colors.positive)
              Text(this.device.voiceBoundTitle || tr('voice'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              Text('· ' + formatCallElapsed(this.elapsedSeconds))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .maxLines(1)
              if (this.device.voiceMuted) {
                SymbolGlyph(IconActions.symbol('voice_mute'))
                  .fontSize('14vp')
                  .fontColor([Colors.secondary])
              }
            }
            .width('100%')
            .padding({ left: Tokens.spaceM, right: Tokens.spaceS })
            .alignItems(VerticalAlign.Center)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Color.Transparent)
          .constraintSize({ minHeight: Tokens.touch })
          .layoutWeight(1)
          .accessibilityText(tr('call_return_pill_hint'))
          .onClick(() => {
            Haptics.tap();
            this.onReturnVoice();
          })
          .id('call.return.pill')

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol(this.device.voiceMuted ? 'voice_unmute' : 'voice_mute'))
              .fontSize('16vp')
              .fontColor([this.device.voiceMuted ? Colors.link : Colors.ink])
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(Color.Transparent)
          .width(36)
          .height(36)
          .padding(0)
          .responseRegion(ButtonStyles.touchRegion(36))
          .accessibilityText(tr(this.device.voiceMuted ? 'voice_unmute' : 'voice_mute'))
          .onClick(() => {
            Haptics.tap();
            this.device.setVoiceMuted(!this.device.voiceMuted);
          })
          .id('call.return.mute')

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(IconActions.symbol('voice_end'))
              .fontSize('16vp')
              .fontColor([Colors.onAction])
          }
          .buttonStyle(ButtonStyleMode.EMPHASIZED)
          .backgroundColor(Colors.danger)
          .width(36)
          .height(36)
          .padding(0)
          .responseRegion(ButtonStyles.touchRegion(36))
          .accessibilityText(tr('voice_end'))
          .onClick(() => {
            Haptics.warning();
            this.device.endVoice().catch(() => {});
          })
          .id('call.return.end')
        }
        .width('100%')
        .padding({ left: Tokens.spaceXs, right: Tokens.spaceS, top: 2, bottom: 2 })
        .backgroundColor(Colors.tealWash)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusCapsule)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.75),
          color: Colors.positive,
          radius: Tokens.radiusCapsule
        })
        .shadow(PhoneStyle.floatingElevation(this.env.dark))
      }

      if (this.remoteCalls().length > 0 && !this.device.voiceActive && !this.urgent.hasMinimizedCall()) {
        ForEach(this.remoteCalls().slice(0, 1), (live: LiveCallRecord) => {
          Row({ space: Tokens.spaceS }) {
            Circle().width(8).height(8).fill(Colors.working)
            Text(tr('call_live_elsewhere').replace('{device}', live.device.name || live.device.id || tr('call_live_other_device')))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
            Button(tr('voice_end'), { type: ButtonType.Capsule })
              .controlSize(ControlSize.SMALL)
              .constraintSize({ minHeight: 32 })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: 0, bottom: 0 })
              .responseRegion(ButtonStyles.barTouchRegion(32))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .backgroundColor(Colors.dangerWash)
              .fontColor(Colors.danger)
              .onClick(() => {
                Haptics.warning();
                this.onEndRemoteLiveCall(live.id);
              })
              .id('call.live.remote.end')
          }
          .width('100%')
          .padding({ left: Tokens.spaceM, right: Tokens.spaceS, top: 4, bottom: 4 })
          .backgroundColor(Colors.surface)
          .borderRadius(20)
          .clip(true)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.floatingBorder(this.env.dark),
            radius: 20
          })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }, (live: LiveCallRecord) => live.id + ':' + (live.ending ? '1' : '0'))
      }

      if (['opening', 'still_opening', 'binding'].includes(this.device.starterCallPhase) && !this.device.voiceActive) {
        Row({ space: Tokens.spaceS }) {
          Circle().width(8).height(8).fill(Colors.link)
          Text(tr('starter_call_calling_label').replace('{label}', this.device.starterCallLabel || tr('persona')))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
            .id('call.return.dialing.label')
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 32 })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .responseRegion(ButtonStyles.barTouchRegion(32))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .backgroundColor(Colors.dangerWash)
            .fontColor(Colors.danger)
            .onClick(() => this.cancel())
            .id('call.return.dialing.cancel')
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceS, top: 4, bottom: 4 })
        .backgroundColor(Colors.surface)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusCapsule)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.5),
          color: Colors.link,
          radius: Tokens.radiusCapsule
        })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
      }
    }
    .width('100%')
    .constraintSize({ maxWidth: Tokens.readingMax })
    .onAreaChange((_old: Area, area: Area) => {
      shellBannerMetrics.setCallPillHeight(Number(area.height));
    })
    .id('call.return.container')
  }
}
