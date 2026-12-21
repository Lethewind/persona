import type { common } from '@kit.AbilityKit';
import type { LockScreenSummaryState } from '../core/LockScreenLiveFormState';
import {
  parseLockScreenState,
  sanitizeLockScreenText
} from '../core/LockScreenLiveFormState';
import { Colors } from '../design/Colors';
import { Strings, tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Wire } from '../models/Wire';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/**
 * Privacy-safe lock-screen LiveView UI rendered inside `PersonaLiveViewLockScreenAbility`.
 * Never renders raw secrets, SSH credentials, tokens, or inline approval buttons.
 */
@Entry
@ComponentV2
struct LiveViewLockScreenPage {
  @Local state: LockScreenSummaryState = parseLockScreenState();
  @Local private env: NativeEnvironment = nativeEnvironment;

  aboutToAppear(): void {
    try {
      const host = this.getUIContext().getHostContext() as common.Context | undefined;
      if (host?.resourceManager) {
        Strings.bind(host.resourceManager);
      }
    } catch (_) {}
    try {
      const storage = this.getUIContext().getSharedLocalStorage();
      const raw = storage ? storage.get<string>('lockScreenStateJson') : '';
      if (raw) {
        this.state = parseLockScreenState(Wire.parse(raw));
      }
    } catch (_) {
      this.state = parseLockScreenState();
    }
  }

  private displayStatusText(): string {
    const clean = sanitizeLockScreenText(this.state.statusLabel);
    if (clean.text && !this.state.redacted) return clean.text;
    if (
      this.state.workingCount === 0 &&
      this.state.pendingCount === 0 &&
      this.state.unreadCount === 0 &&
      this.state.swarmTotalCount === 0 &&
      this.state.swarmWorkingCount === 0 &&
      this.state.meetingPhase === 'none'
    ) {
      return tr('xy2_lockscreen_all_clear');
    }
    return '';
  }

  private displayMeetingText(): string {
    if (this.state.meetingPhase === 'none') return '';
    const clean = sanitizeLockScreenText(this.state.meetingLabel);
    if (clean.text && !this.state.redacted) return clean.text;
    return this.state.meetingPhase === 'live'
      ? tr('xy2_lockscreen_meeting_live')
      : tr('xy2_lockscreen_meeting_upcoming');
  }

  @Builder countPill(label: string, tint: ResourceColor, bg: ResourceColor) {
    Text(label)
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontFeature(Tokens.tabularNumerals)
      .fontWeight(FontWeight.Medium)
      .fontColor(tint)
      .maxLines(1)
      .textOverflow({ overflow: TextOverflow.Ellipsis })
      .padding({ left: Tokens.gap, right: Tokens.gap, top: Tokens.fine, bottom: Tokens.fine })
      .backgroundColor(bg)
      .borderRadius(Tokens.radiusControl)
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph($r('sys.symbol.lock'))
          .fontSize('18vp')
          .fontColor([Colors.secondary])
        Text(tr('xy2_lockscreen_title'))
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Column() {
          this.countPill(
            tr('xy2_lockscreen_working').replace('{count}', String(this.state.workingCount)),
            Colors.working,
            Colors.workingWash
          )
        }.margin({ right: Tokens.spaceS, bottom: Tokens.fine })
        Column() {
          this.countPill(
            tr('xy2_lockscreen_pending').replace('{count}', String(this.state.pendingCount)),
            this.state.pendingCount > 0 ? Colors.needs : Colors.secondary,
            this.state.pendingCount > 0 ? Colors.needsWash : Colors.control
          )
        }.margin({ right: this.state.swarmTotalCount > 0 || this.state.swarmWorkingCount > 0 ? Tokens.spaceS : 0, bottom: Tokens.fine })
        if (this.state.swarmTotalCount > 0 || this.state.swarmWorkingCount > 0) {
          Column() {
            this.countPill(
              tr('xy2_lockscreen_swarm')
                .replace('{working}', String(this.state.swarmWorkingCount))
                .replace('{total}', String(Math.max(this.state.swarmTotalCount, this.state.swarmWorkingCount))),
              Colors.action,
              Colors.accentWell
            )
          }.margin({ bottom: Tokens.fine })
        }
      }
      .width('100%')

      if (this.displayMeetingText()) {
        Text(this.displayMeetingText())
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(this.state.meetingPhase === 'live' ? Colors.positive : Colors.action)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('lockscreen.meeting')
      }

      if (this.displayStatusText()) {
        Text(this.displayStatusText())
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.ink)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('lockscreen.status')
      }

      Text(tr('xy2_lockscreen_unlock_hint'))
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
        .fontColor(Colors.secondary)
        .width('100%')
        .id('lockscreen.unlock_hint')
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .alignItems(HorizontalAlign.Start)
    .id('lockscreen.root')
  }
}
