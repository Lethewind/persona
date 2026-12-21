/**
 * Global shell overlay stack extracted from Index.ets (#23046).
 *
 * Preserves exact Z-order layering (90 > 85 > 50 > 40 > 30 > 20), theme wrapping,
 * transparent pass-through hit testing, and all child UI identifiers.
 */

import { ClientModel } from '../models/ClientModel';
import { DeviceFeatures } from '../models/DeviceFeatures';
import { DeviceLook } from '../models/DeviceLook';
import { UrgentCallCenter } from '../models/UrgentCallCenter';
import { ResourceRow } from '../models/Wire';
import { nativeLookTheme } from '../design/LookTheme';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { ClipboardOfferBanner } from './ClipboardOfferBanner';
import { FloatingToastOverlay } from './FloatingToastOverlay';
import { ComputerScreenPipOverlay } from './ComputerScreenPipOverlay';
import { PhoneMessageLiftHost, PhoneMessageLiftHostLayer } from './PhoneMessageLift';
import { CallReturnPill } from './CallReturnPill';
import { computeCallReturnPillTopPadding, isCallReturnPillVisible } from '../core/ShellBannerLayout';
import { ShellBannerMetrics, shellBannerMetrics } from '../models/ShellBannerMetrics';
import { ShortcutCheatSheetHud } from './ShortcutCheatSheetHud';
import { UrgentCallScreen } from './UrgentCallScreen';

@ComponentV2
export struct ShellOverlayHost {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Require @Param clipboardOffer: NativeClipboardOfferWatcher;
  @Require @Param messageLift: PhoneMessageLiftHost;
  @Require @Param deviceState: DeviceFeatures;
  @Require @Param urgentCalls: UrgentCallCenter;
  @Param isWide: boolean = false;
  @Param supportsInspector: boolean = false;
  @Param compactNavInset: number = 0;
  @Param toastBottomOffset: number = 90;
  @Param viewingActiveVoiceChat: boolean = false;
  @Param shortcutHudOpen: boolean = false;
  @Param hideHubCompatBanner: boolean = false;
  @Event onClipboardSend: () => void = () => {};
  @Event onClipboardInsert: () => void = () => {};
  @Event onRestorePip: (row: ResourceRow) => void = () => {};
  @Event onReturnVoice: () => void = () => {};
  @Event onReturnWeeklyReview: (reviewId: string, callId: string) => void = () => {};
  @Event onCloseShortcutHud: () => void = () => {};
  @Event onOpenHubUpdate: () => void = () => {};
  @Local private bannerMetrics: ShellBannerMetrics = shellBannerMetrics;

  private isCallPillActive(): boolean {
    return isCallReturnPillVisible({
      hasProfile: !!this.model.profile.id,
      overlayVisible: this.urgentCalls.overlayVisible,
      voiceActive: this.deviceState.voiceActive,
      viewingActiveVoiceChat: this.viewingActiveVoiceChat,
      hasMinimizedCall: this.urgentCalls.hasMinimizedCall(),
      remoteLiveCallCount: this.urgentCalls.remoteLiveCalls().length,
      starterCallPhase: this.deviceState.starterCallPhase
    });
  }

  @Monitor(
    'model.profile',
    'model.demo',
    'urgentCalls.overlayVisible',
    'urgentCalls.minimized',
    'urgentCalls.activeCall',
    'urgentCalls.liveCalls',
    'deviceState.voiceActive',
    'deviceState.starterCallPhase',
    'viewingActiveVoiceChat',
    'isWide',
    'compactNavInset'
  )
  private syncBannerOverlay(): void {
    this.bannerMetrics.syncCallOverlay(
      this.isCallPillActive(),
      this.isWide,
      this.model.demo,
      this.compactNavInset
    );
  }

  aboutToAppear(): void {
    this.syncBannerOverlay();
  }

  aboutToDisappear(): void {
    this.bannerMetrics.syncCallOverlay(false, this.isWide, this.model.demo, this.compactNavInset);
  }

  private showAppTooOldGuidance(): void {
    const detail = this.model.hubCompatDetail || tr('hub_compat_app_too_old');
    const message = detail + '\n\n' + tr('hub_compat_guidance_dialog_body');
    this.getUIContext().showAlertDialog({
      title: tr('hub_compat_guidance_dialog_title'),
      message: message,
      primaryButton: { value: tr('hub_compat_recheck'), action: () => { void this.model.recheckHubCompatibility(); } },
      secondaryButton: { value: tr('confirm'), action: () => {} }
    });
  }

  private recover(): void {
    Haptics.tap();
    this.showAppTooOldGuidance();
  }

  private retry(): void {
    Haptics.tap();
    void this.model.recheckHubCompatibility();
  }

  private openSettings(): void {
    Haptics.tap();
    this.onOpenHubUpdate();
  }

  private dismiss(): void {
    Haptics.tap();
    this.model.dismissHubCompatNotice();
  }

  @Builder private hubCompatBanner() {
    if (this.model.hubCompat === 'appTooOld') {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('15vp')
            .fontColor([Colors.danger])
            .accessibilityLevel('no')
          Text(tr('hub_compat_app_too_old_title'))
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.danger)
            .layoutWeight(1)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .id('shell.hub_compat.title')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
        Text(this.model.hubCompatDetail || tr('hub_compat_app_too_old'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .width('100%')
          .id('shell.hub_compat.message')
        Text(tr('hub_compat_app_too_old_guidance'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('shell.hub_compat.guidance')
        Row({ space: Tokens.spaceM }) {
          Button(tr('hub_compat_open_guidance'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.recover())
            .id('shell.hub_compat.guide')
          Button(tr('hub_compat_recheck'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.retry())
            .id('shell.hub_compat.recheck')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceXs })
      .backgroundColor(Colors.dangerWash)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.danger, radius: Tokens.radiusCard })
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .id('shell.hub_compat.banner')
    } else {
      Column({ space: Tokens.spaceXxs }) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('15vp')
            .fontColor([Colors.working])
            .accessibilityLevel('no')
          Text(this.model.hubCompatDetail || tr('hub_compat_hub_too_old'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
            .layoutWeight(1)
            .id('shell.hub_compat.message')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
        Row({ space: Tokens.spaceM }) {
          Button(tr('hub_compat_update_hub'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.openSettings())
            .id('shell.hub_compat.update')
          Button(tr('hub_compat_recheck'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.retry())
            .id('shell.hub_compat.recheck')
          Button(tr('hub_compat_dismiss'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .onClick(() => this.dismiss())
            .id('shell.hub_compat.dismiss')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXxs })
      .backgroundColor(Colors.workingWash)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.working, radius: Tokens.radiusCard })
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .id('shell.hub_compat.banner')
    }
  }

  build() {
    Stack({ alignContent: Alignment.TopStart }) {
      Column() {
        if (this.clipboardOffer.activeOffer && !this.clipboardOffer.inlineComposerFocused) {
          Column() {
            ClipboardOfferBanner({
              offer: this.clipboardOffer.activeOffer!,
              busy: this.clipboardOffer.busy,
              onSendToMachine: () => this.onClipboardSend(),
              onInsertToChat: () => this.onClipboardInsert(),
              onDismiss: () => { this.clipboardOffer.dismiss(); }
            })
          }
          .width('100%')
          .padding({ left: 16, right: 16, top: this.isWide ? 12 : Math.max(54, this.compactNavInset + 50), bottom: 6 })
          .alignItems(HorizontalAlign.Center)
          .hitTestBehavior(HitTestMode.Transparent)
        }
        FloatingToastOverlay({
          reconnecting: !!this.model.profile.id && !this.model.demo && !this.model.connected && this.model.hubCompat === 'ok',
          topOffset: this.isWide ? 14 : Math.max(58, this.compactNavInset + 56),
          dockedBottom: !this.isWide,
          bottomOffset: this.toastBottomOffset
        })
      }
      .width('100%')
      .height('100%')
      .alignItems(HorizontalAlign.Center)
      .justifyContent(this.isWide ? FlexAlign.Start : FlexAlign.End)
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(20)

      Stack() {
        ComputerScreenPipOverlay({
          topOffset: this.isWide ? 20 : Math.max(58, this.compactNavInset + 56),
          bottomOffset: this.toastBottomOffset + 16,
          onRestore: (row: ResourceRow): void => {
            this.onRestorePip(row);
          }
        })
      }
      .width('100%')
      .height('100%')
      .hitTestBehavior(HitTestMode.Transparent)
      .zIndex(30)

      if (this.messageLift.current) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            PhoneMessageLiftHostLayer({ content: this.messageLift.current!.content })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(40)
      }

      if (this.isCallPillActive()) {
        Column() {
          CallReturnPill({
            showVoicePill: this.deviceState.voiceActive && !this.viewingActiveVoiceChat,
            onReturnVoice: () => this.onReturnVoice(),
            onReturnUrgent: () => {
              if (this.urgentCalls.activeReviewId) {
                this.onReturnWeeklyReview(this.urgentCalls.activeReviewId, this.urgentCalls.activeReviewCallId);
              } else {
                this.urgentCalls.restore();
              }
            },
            onEndRemoteLiveCall: (callId: string) => {
              this.urgentCalls.endLiveCall(this.model, callId).catch(() => {});
            }
          })
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: computeCallReturnPillTopPadding(this.isWide, this.model.demo, this.compactNavInset, this.bannerMetrics.demoStripHeightVp) })
        .alignItems(HorizontalAlign.Center)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.Transparent)
        .zIndex(50)
      }

      if (this.model.showHubCompatBanner() && !this.hideHubCompatBanner) {
        Column() {
          this.hubCompatBanner()
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: this.isWide ? (this.model.demo ? 46 : 12) : Math.max(54, this.compactNavInset + 50) })
        .alignItems(HorizontalAlign.Center)
        .position({ x: 0, y: 0 })
        .hitTestBehavior(HitTestMode.Transparent)
        .zIndex(60)
      }

      if (this.shortcutHudOpen) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            ShortcutCheatSheetHud({
              supportsInspector: this.isWide && this.supportsInspector,
              isWide: this.isWide,
              onClose: () => this.onCloseShortcutHud()
            })
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(85)
      }

      if (this.urgentCalls.overlayVisible) {
        Column() {
          WithTheme({
            theme: nativeLookTheme(this.look, this.model.style, this.environment.dark),
            colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT
          }) {
            UrgentCallScreen()
          }
        }
        .width('100%')
        .height('100%')
        .zIndex(90)
      }
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.Transparent)
  }
}
