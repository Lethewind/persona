import type { common } from '@kit.AbilityKit';
import { Colors } from '../design/Colors';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { Strings, tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import type { ResourceRow } from '../models/Wire';
import type { DetachedWindowKind } from '../core/MultiWindowState';
import { isDetachedWindowKind } from '../core/MultiWindowState';
import { Haptics } from '../platform/Haptics';
import { NativeDesktopStatusBar, nativeDesktopStatusBar } from '../platform/NativeDesktopStatusBar';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { NativeFloatWindow, nativeFloatWindow } from '../platform/NativeFloatWindow';
import { readerLink } from '../platform/ReaderLink';
import { ComputerScreenPage } from './ComputerScreenPage';
import { PersonaEmptyState } from './PersonaEmptyState';
import { SessionTools } from './SessionTools';

function readLocalString(storage: LocalStorage | undefined, key: string, fallback: string = ''): string {
  if (!storage) return fallback;
  const val = storage.get<string>(key);
  return typeof val === 'string' ? val : fallback;
}

function readLocalNumber(storage: LocalStorage | undefined, key: string, fallback: number = 0): number {
  if (!storage) return fallback;
  const val = storage.get<number>(key);
  return typeof val === 'number' && Number.isFinite(val) ? val : fallback;
}

/**
 * Shared ArkUI V2 content rendered inside both API 26 `@ohos.window.floatView`
 * Always-on-Top Live Fleet Pulse mini-windows and `windowStage.createSubWindow`
 * detached multi-windows (`Code` workbench, `Terminal`, and `ComputerScreen`).
 */
@ComponentV2
export struct DetachedWindowContent {
  @Local mode: string = 'code';
  @Local hubId: string = '';
  @Local manager: string = '';
  @Local scope: string = '';
  @Local machineId: string = '';
  @Local sessionId: string = '';
  @Local title: string = '';
  @Local tab: number = 0;
  @Local openedAtMs: number = 0;

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private floatWindow: NativeFloatWindow = nativeFloatWindow;
  @Local private desktopStatusBar: NativeDesktopStatusBar = nativeDesktopStatusBar;
  @Local private ownerModel: ClientModel | undefined = undefined;
  @Local private boundRow: ResourceRow | undefined = undefined;

  aboutToAppear(): void {
    try {
      const host = this.getUIContext().getHostContext() as common.Context | undefined;
      if (host?.resourceManager) {
        Strings.bind(host.resourceManager);
      }
    } catch (_) {}

    try {
      const storage = this.getUIContext().getSharedLocalStorage();
      this.mode = readLocalString(storage, 'mode', 'code');
      this.hubId = readLocalString(storage, 'hubId', '');
      this.manager = readLocalString(storage, 'manager', '');
      this.scope = readLocalString(storage, 'scope', '');
      this.machineId = readLocalString(storage, 'machineId', '');
      this.sessionId = readLocalString(storage, 'sessionId', '');
      this.title = readLocalString(storage, 'title', tr('persona'));
      this.tab = readLocalNumber(storage, 'tab', 0);
      this.openedAtMs = readLocalNumber(storage, 'openedAtMs', 0);
    } catch (_) {}

    this.reconcileOwnerBinding();
  }

  @Monitor('floatWindow.codeSubWindowOpen', 'floatWindow.terminalSubWindowOpen', 'floatWindow.screenSubWindowOpen')
  onSubWindowFlagsChanged(): void {
    this.reconcileOwnerBinding();
  }

  @Monitor('floatWindow.syncRevision')
  onSyncRevisionChanged(): void {
    if (this.mode !== 'float_pulse') {
      const res = this.floatWindow.syncHub.reconcileDetachedTarget(this.scope, this.hubId, this.machineId, this.sessionId, false);
      if (res.action === 'close') {
        this.closeSelfIfStillLive();
        return;
      }
      if (res.targetTitle) {
        this.title = res.targetTitle;
      }
    }
    this.reconcileOwnerBinding();
  }

  private closeSelfIfStillLive(): void {
    this.floatWindow.closeSubWindowIfIdentityMatches(this.activeKind(), {
      hubId: this.hubId,
      scope: this.scope,
      machineId: this.machineId,
      sessionId: this.sessionId,
      openedAtMs: this.openedAtMs
    }).catch(() => {});
  }

  private reconcileOwnerBinding(): void {
    if (this.mode === 'float_pulse') return;
    const kind: DetachedWindowKind = isDetachedWindowKind(this.mode) ? this.mode : 'code';
    const owner = this.floatWindow.resolveOwner(this.scope, this.hubId);
    const row = owner ? this.floatWindow.resolveDetachedRow(kind, this.scope, this.machineId, this.sessionId) : undefined;
    this.ownerModel = owner;
    this.boundRow = row;
    if (!owner || !row) {
      this.closeSelfIfStillLive();
    }
  }

  private detachedKindLabel(): string {
    if (this.mode === 'terminal') return tr('workstation_detached_terminal_label');
    if (this.mode === 'screen') return tr('workstation_detached_screen_label');
    return tr('workstation_detached_code_label');
  }

  private activeKind(): DetachedWindowKind {
    return isDetachedWindowKind(this.mode) ? this.mode : 'code';
  }

  private openMainFromFloat(): void {
    Haptics.selection();
    const payload: Record<string, Object> | undefined =
      !this.desktopStatusBar.projection.redacted &&
      this.floatWindow.pulseTopMachine &&
      this.floatWindow.pulseTopSession &&
      this.floatWindow.pulseHubId
        ? Wire.payload(
            ['profile', 'manager', 'machine', 'session'],
            [
              this.floatWindow.pulseHubId,
              this.floatWindow.pulseTopManager,
              this.floatWindow.pulseTopMachine,
              this.floatWindow.pulseTopSession
            ]
          )
        : undefined;
    this.floatWindow.focusMainWindow(payload).catch(() => {});
  }

  @Builder
  private pulsePill(count: number, label: string, tint: ResourceColor, wash: ResourceColor, identity: string) {
    Row({ space: Tokens.spaceXs }) {
      Circle().width(7).height(7).fill(tint)
      Text(String(count))
        .fontSize(Tokens.typeSize('caption', true))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.ink)
        .maxLines(1)
      Text(label)
        .fontSize(Tokens.typeSize('label', true))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .backgroundColor(count > 0 ? wash : Colors.control)
    .borderRadius(Tokens.radiusControl)
    .accessibilityGroup(true)
    .accessibilityText(label + ' ' + String(count))
    .id(identity)
  }

  @Builder
  private floatPulseContent() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Circle()
          .width(8)
          .height(8)
          .fill(
            this.floatWindow.pulseNeedsYou > 0
              ? Colors.needs
              : this.floatWindow.pulseWorking > 0
                ? Colors.working
                : this.floatWindow.pulseConnected
                  ? Colors.positive
                  : Colors.tertiary
          )
        Text(tr('workstation_float_pulse_title'))
          .fontSize(Tokens.typeSize('secondary', true))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        Button(tr('workstation_float_open_main'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('label', true))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .accessibilityText(tr('workstation_float_open_main'))
          .onClick((): void => this.openMainFromFloat())
          .id('float.pulse.open')
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.xmark')).fontSize('13vp').fontColor([Colors.secondary])
        }
        .width(Tokens.controlBar)
        .height(Tokens.controlBar)
        .padding(0)
        .backgroundColor(Colors.control)
        .accessibilityText(tr('close'))
        .onClick((): void => {
          Haptics.tap();
          this.floatWindow.closeFloatPulse().catch(() => {});
        })
        .id('float.pulse.close')
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      if (this.desktopStatusBar.projection.redacted) {
        Text(tr('desktop_statusbar_locked'))
          .fontSize(Tokens.typeSize('caption', true))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('float.pulse.locked')
      } else {
        Row({ space: Tokens.spaceXs }) {
          this.pulsePill(this.floatWindow.pulseNeedsYou, tr('needs_you'), Colors.needs, Colors.needsWash, 'float.pulse.needs')
          this.pulsePill(this.floatWindow.pulseWorking, tr('working'), Colors.working, Colors.workingWash, 'float.pulse.working')
          this.pulsePill(this.floatWindow.pulseUnread, tr('agent_group_unread'), Colors.unread, Colors.unreadWash, 'float.pulse.unread')
          if (this.floatWindow.pulseSwarmCount > 0) {
            this.pulsePill(this.floatWindow.pulseSwarmCount, tr('swarm_board_title'), Colors.working, Colors.workingWash, 'float.pulse.swarm')
          }
        }
        .width('100%')

        if (this.floatWindow.pulseTopTitle) {
          Text(this.floatWindow.pulseTopTitle)
            .fontSize(Tokens.typeSize('caption', true))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.ink)
            .fontWeight(FontWeight.Medium)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('float.pulse.top_pending')
        }
      }
    }
    .width('100%')
    .height('100%')
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.75),
      color: PhoneStyle.floatingBorder(this.env.dark),
      radius: Tokens.radiusCard
    })
    .id('float.pulse.root')
  }

  @Builder
  private subWindowHeader() {
    Row({ space: Tokens.spaceS }) {
      PersonaStatusPill({ tone: 'teal', label: this.detachedKindLabel() })
      Text(this.title || tr('persona'))
        .fontSize(Tokens.typeSize('secondary', false))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Bold)
        .fontColor(Colors.ink)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .layoutWeight(1)

      Button(tr('workstation_detached_focus_main'), { type: ButtonType.Capsule })
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .fontSize(Tokens.typeSize('label', false))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Medium)
        .backgroundColor(Colors.control)
        .fontColor(Colors.link)
        .accessibilityText(tr('workstation_detached_focus_main'))
        .onClick((): void => {
          Haptics.tap();
          this.floatWindow.focusMainWindow().catch(() => {});
        })
        .id('detached.window.focus_main')

      Button(tr('workstation_dock_window'), { type: ButtonType.Capsule })
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .fontSize(Tokens.typeSize('label', false))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Medium)
        .backgroundColor(Colors.needsWash)
        .fontColor(Colors.link)
        .accessibilityText(tr('workstation_dock_window'))
        .onClick((): void => {
          Haptics.selection();
          this.floatWindow.closeSubWindow(this.activeKind()).catch(() => {});
        })
        .id('detached.window.dock')
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(Colors.surface)
    .alignItems(VerticalAlign.Center)
    .id('detached.window.header')
  }

  build() {
    if (this.mode === 'float_pulse') {
      this.floatPulseContent()
    } else {
      Column({ space: 0 }) {
        this.subWindowHeader()
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)

        if (!this.ownerModel || !this.boundRow) {
          Column() {
            PersonaEmptyState({
              symbol: Symbols.apps,
              title: tr('workstation_detached_unavailable'),
              message: tr('workstation_dock_window'),
              actionLabel: tr('close'),
              compact: true,
              identity: 'detached.window.unavailable',
              onAction: (): void => {
                this.floatWindow.closeSubWindow(this.activeKind()).catch(() => {});
              }
            })
          }
          .width('100%')
          .layoutWeight(1)
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
          .backgroundColor(Colors.canvas)
        } else if (this.mode === 'screen') {
          Column() {
            ComputerScreenPage({
              model: this.ownerModel,
              row: this.boundRow,
              active: true,
              onClose: (): void => {
                this.floatWindow.closeSubWindow('screen').catch(() => {});
              },
              onMinimizePip: (): void => {
                this.floatWindow.closeSubWindow('screen').catch(() => {});
              },
              onHandBack: (_session: ResourceRow): void => {
                this.floatWindow.closeSubWindow('screen').catch(() => {});
              }
            })
          }
          .width('100%')
          .layoutWeight(1)
          .backgroundColor(Colors.canvas)
          .id('detached.window.screen')
        } else {
          Column() {
            SessionTools({
              model: this.ownerModel, placementFormFactor: 'regular',
              initialTab: this.tab,
              compactHeader: true,
              onOpenLink: (address: string): void => {
                const safe = readerLink(address);
                if (!safe) return;
                try {
                  const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
                  host?.openLink(safe).catch(() => {});
                } catch (_) {}
              }
            })
          }
          .width('100%')
          .layoutWeight(1)
          .backgroundColor(Colors.surface)
          .id('detached.window.code')
        }
      }
      .width('100%')
      .height('100%')
      .backgroundColor(Colors.canvas)
      .id('detached.window.root')
    }
  }
}
