import { DocumentScanner, DocumentScannerConfig, DocType, SaveOption } from '@kit.VisionKit';
import { NativeVisionTools } from '../platform/NativeVisionTools';
import { Colors } from '../design/Colors';
import { Tokens } from '../design/Tokens';
import { ButtonStyles } from '../design/Controls';
import { SystemThemeScope } from '../design/ThemeScope';
import { tr } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Symbols } from '../design/Symbols';
import { PhoneStyle } from '../design/PhoneStyle';
import { ComputerScreenPage } from '../components/ComputerScreenPage';
import { MachineDirectory } from '../components/MachineDirectory';
import { WorkspacePlacementTabs } from '../components/WorkspacePlacementTabs';
import { SessionTools } from '../components/SessionTools';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { ActiveRecordingsStore } from '../models/ActiveRecordingsStore';
import type { ActiveHubRecording } from '../core/SupervisionFleet';
import { formatElapsedRecordingClock, recordingDeviceLabelKey } from '../core/SupervisionFleet';
import { ShellBannerMetrics, shellBannerMetrics } from '../models/ShellBannerMetrics';

export function buildIndexDocScannerConfig(docScanType: string, maxPages: number): DocumentScannerConfig {
  const cfg = new DocumentScannerConfig();
  cfg.supportType = docScanType === 'sheet' ? [DocType.SHEET, DocType.DOC] : [DocType.DOC];
  cfg.maxShotCount = Math.max(1, Math.min(20, maxPages));
  cfg.saveOptions = [SaveOption.JPG];
  cfg.isGallerySupported = true;
  return cfg;
}

export function indexSpaceSymbol(kind: string): Resource {
  if (kind === 'persona') return $r('sys.symbol.house');
  if (kind === 'overview') return Symbols.apps;
  if (kind === 'schedules') return $r('sys.symbol.alarm');
  if (kind === 'recordings') return Symbols.agents;
  if (kind === 'projects') return Symbols.folder;
  if (kind === 'agents') return Symbols.agents;
  if (kind === 'inbox') return $r('sys.symbol.inbox');
  if (kind === 'todo') return $r('sys.symbol.list_checkmark');
  if (kind === 'knowledge') return $r('sys.symbol.books_vertical_fill');
  if (kind === 'health') return $r('sys.symbol.heart');
  if (kind === 'devices') return $r('sys.symbol.matebook_and_phone_fill');
  if (kind === 'notifications') return $r('sys.symbol.bell');
  if (kind === 'token_usage' || kind === 'resources') return Symbols.health;
  if (kind === 'settings') return Symbols.gear;
  if (kind === 'applications') return Symbols.apps;
  if (kind === 'collapse') return Symbols.collapse;
  return Symbols.spaces;
}

export function indexSpaceColor(kind: string): ResourceColor {
  if (kind === 'inbox' || kind === 'persona' || kind === 'overview') return Colors.link;
  if (kind === 'todo') return Colors.positive;
  if (kind === 'knowledge') return Colors.ai;
  if (kind === 'health') return Colors.teal;
  if (kind === 'devices' || kind === 'resources') return Colors.working;
  return Colors.secondary;
}

export function indexSpaceTitle(kind: string, profileName: string): string {
  if (kind === 'hub') return profileName || tr('hub');
  if (kind === 'persona') return tr('main_chat');
  if (kind === 'overview') return tr('overview');
  if (kind === 'todo') return tr('todos');
  if (kind === 'health') return tr('phone_drawer_health');
  if (kind === 'schedules') return tr('phone_drawer_schedules');
  if (kind === 'resources') return tr('resources');
  if (kind === 'devices') return tr('phone_machines');
  if (kind === 'notifications') return tr('notif_center_title');
  if (kind === 'token_usage') return tr('token_usage_title');
  if (kind === 'recordings') return tr('knowledge_kind_meetings');
  return tr(kind);
}

@ComponentV2
export struct IndexInChatScreenPanel {
  @Require @Param detailModel: ClientModel;
  @Require @Param row: ResourceRow;
  @Param session: ResourceRow | undefined = undefined;
  @Param active: boolean = false;
  @Param isModal: boolean = false;
  @Param canPopOut: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onPopOut: () => void = () => {};
  @Event onBackToChat: () => void = () => {};
  @Event onHandBack: (session: ResourceRow) => void = (_session: ResourceRow) => {};
  @Event onClose: () => void = () => {};

  build() {
    Column({ space: 0 }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph($r('sys.symbol.display'))
          .fontSize('16vp')
          .fontColor([Colors.link])
          .accessibilityLevel('no')
        Text(this.row.title || this.row.id)
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        if (!this.isModal && this.canPopOut) {
          Button(tr('workstation_pop_out_window'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 30 })
            .padding({ left: 10, right: 10 })
            .responseRegion(ButtonStyles.barTouchRegion(30))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .backgroundColor(Colors.needsWash)
            .accessibilityText(tr('workstation_pop_out_screen_title'))
            .onClick(() => this.onPopOut())
            .id('in_chat_screen.popout')
        }
        if (this.session) {
          Button(tr('in_chat_screen_back_to_chat'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 30 })
            .padding({ left: 10, right: 10 })
            .responseRegion(ButtonStyles.barTouchRegion(30))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .backgroundColor(Colors.control)
            .accessibilityText(tr('in_chat_screen_back_to_chat'))
            .onClick(() => this.onBackToChat())
            .id('in_chat_screen.back_to_chat')
        }
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.xmark')).fontSize('14vp').fontColor([Colors.secondary])
        }
        .width(Tokens.controlCompact)
        .height(Tokens.controlCompact)
        .padding(0)
        .responseRegion(ButtonStyles.touchRegion(Tokens.controlCompact))
        .backgroundColor(Colors.control)
        .accessibilityText(tr('in_chat_screen_close'))
        .onClick(() => {
          Haptics.tap();
          this.onClose();
        })
        .id('in_chat_screen.close')
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .backgroundColor(Colors.surface)
      Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      Column() {
        ComputerScreenPage({
          model: this.detailModel,
          row: this.row,
          active: this.active,
          fromSession: this.session,
          onMinimizePip: () => this.onClose(),
          onHandBack: (sessionRow: ResourceRow) => this.onHandBack(sessionRow),
          onClose: () => this.onClose()
        })
      }.width('100%').layoutWeight(1)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.canvas)
    .id(this.isModal ? 'in_chat_screen.sheet' : 'in_chat_screen.split')
  }
}

@ComponentV2
export struct IndexDocScannerModal {
  @Param docScanType: string = 'doc';
  @Param docScanMaxPages: number = 1;
  @Param scanGeneration: number = 0;
  @Event onFinish: (uris: string[], expectedGeneration: number) => void = (_u: string[], _g: number) => {};

  build() {
    SystemThemeScope() {
      Column() {
        if (NativeVisionTools.isDocScanSupported()) {
          DocumentScanner({
            scannerConfig: buildIndexDocScannerConfig(this.docScanType, this.docScanMaxPages),
            onResult: (code: number, _saveType: SaveOption, uris: string[]): void => {
              this.onFinish(code === 200 && Array.isArray(uris) ? uris : [], this.scanGeneration);
            }
          })
            .width('100%')
            .height('100%')
        }
      }
      .width('100%')
      .height('100%')
      .backgroundColor(Colors.canvas)
      .onDisAppear(() => this.onFinish([], this.scanGeneration))
    }
  }
}

@ComponentV2
export struct IndexManagerChoiceRow {
  @Require @Param row: ResourceRow;
  @Param scope: string = '';
  @Param currentManagerId: string = '';
  @Param rosterDefaultId: string = '';
  @Param drawerHasMultipleInstalled: boolean = false;
  @Param managerWellSize: number = 36;
  @Param avatarBgColor: ResourceColor = Colors.link;
  @Param menuTintColor: ResourceColor = Colors.link;
  @Param subtitle: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onSelect: (scope: string, row: ResourceRow) => void = (_s: string, _r: ResourceRow) => {};

  build() {
    Button({ type: ButtonType.Normal }) {
      Row({ space: 12 }) {
        Stack({ alignContent: Alignment.BottomEnd }) {
          Text(Array.from(this.row.title || this.row.id)[0])
            .fontSize(Tokens.interfaceFontVp(17, this.env.fontScale))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontWeight(600)
            .maxLines(1)
            .fontColor($r('app.color.persona_switcher_surface'))
            .textAlign(TextAlign.Center)
            .width(this.managerWellSize)
            .height(this.managerWellSize)
            .backgroundColor(this.avatarBgColor)
            .borderRadius(this.managerWellSize / 2)
          if (this.row.isInstallingManager() || Wire.has(this.row.data(), 'online')) {
            Circle()
              .width(10)
              .height(10)
              .fill(this.row.isInstallingManager()
                ? $r('app.color.persona_dock_warning')
                : Wire.bool(this.row.data(), 'online')
                  ? $r('app.color.persona_switcher_online')
                  : Colors.switcherOffline)
              .stroke($r('app.color.persona_switcher_surface'))
              .strokeWidth(2)
          }
        }
        Column({ space: 2 }) {
          Row({ space: 4 }) {
            Text(this.row.title || this.row.id)
              .fontSize(Tokens.interfaceFontVp(17, this.env.fontScale))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(600)
              .fontColor($r('app.color.persona_switcher_ink'))
              .lineHeight(String(PhoneStyle.formSize(20.33, 27.67, this.env.fontScale)) + 'vp')
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .flexShrink(1)
            if (this.row.id === this.rosterDefaultId && this.drawerHasMultipleInstalled && !this.row.isInstallingManager()) {
              Text(tr('admin_default'))
                .fontSize(Tokens.interfaceFontVp(11, this.env.fontScale))
                .minFontScale(Tokens.typeMinScale('badge'))
                .maxFontScale(Tokens.typeMaxScale('badge'))
                .fontColor(this.menuTintColor)
                .maxLines(1)
                .padding({ left: 4, right: 4 })
                .borderRadius(4)
                .backgroundColor(Colors.control)
            }
          }
          if (this.subtitle) {
            Text(this.subtitle)
              .fontSize(Tokens.interfaceFontVp(12, this.env.fontScale))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .lineHeight(String(PhoneStyle.formSize(14.33, 21.67, this.env.fontScale)) + 'vp')
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        if (this.row.id === this.currentManagerId) {
          SymbolGlyph(Symbols.check)
            .fontSize(Tokens.interfaceFontVp(17, this.env.fontScale))
            .fontColor([this.menuTintColor])
            .id('spaces.assistant_check')
        }
      }.width('100%').padding({ left: 8, right: 8, top: 4, bottom: 4 }).constraintSize({ minHeight: PhoneStyle.sidebarMetric(44, this.env.fontScale) })
    }.width('100%').padding(0).backgroundColor(Color.Transparent)
      .opacity(!this.row.isInstallingManager() && Wire.has(this.row.data(), 'online') && !Wire.bool(this.row.data(), 'online') ? 0.55 : 1)
      .accessibilityText([this.row.title || this.row.id, this.subtitle].filter((text: string) => !!text).join(' · '))
      .accessibilitySelected(this.row.id === this.currentManagerId)
      .onClick(() => this.onSelect(this.scope, this.row))
      .id('spaces.assistant.' + this.row.id)
  }
}

@ComponentV2
export struct IndexPhoneMachineDirectoryHost {
  @Require @Param model: ClientModel;
  @Param selected: ResourceRow | undefined = undefined;
  @Param active: boolean = false;
  @Event onMachine: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onComputer: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onDetails: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onManage: () => void = () => {};
  @Event onSession: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onStorageMap: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onTerminals: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onRemoved: (machineId: string) => void = (_machineId: string) => {};

  build() {
    MachineDirectory({
      model: this.model,
      selected: this.selected,
      settingsScope: true,
      settingsHeading: !this.selected,
      active: this.active,
      onMachine: (row: ResourceRow) => this.onMachine(row),
      onComputer: (row: ResourceRow) => this.onComputer(row),
      onDetails: (row: ResourceRow) => this.onDetails(row),
      onManage: () => this.onManage(),
      onSession: (row: ResourceRow) => this.onSession(row),
      onStorageMap: (row: ResourceRow) => this.onStorageMap(row),
      onTerminals: (row: ResourceRow) => this.onTerminals(row),
      onRemoved: (machineId: string) => this.onRemoved(machineId)
    })
  }
}

@ComponentV2
export struct IndexDetachedCodePane {
  @Require @Param detailModel: ClientModel;
  @Param detachedCodeTab: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onSelectTab: (tab: number) => void = (_tab: number) => {};
  @Event onDock: () => void = () => {};
  @Event onWorkspaceReady: (ws: SessionWorkspace | undefined) => void = (_ws: SessionWorkspace | undefined) => {};
  @Event onOpenLink: (address: string) => void = (_addr: string) => {};

  build() {
    Column({ space: 0 }) {
      Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      Row({ space: Tokens.spaceS }) {
        WorkspacePlacementTabs({
          model: this.detailModel,
          formFactor: 'regular',
          selectedTab: this.detachedCodeTab,
          compact: this.env.isCompactSlab,
          style: 'detached',
          onSelect: (tab: number) => this.onSelectTab(tab)
        })
        Blank().layoutWeight(1)
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.arrow_left_arrow_right')).fontSize('12vp').fontColor([Colors.link])
            Text(tr('workstation_dock_code'))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.link)
              .maxLines(1)
          }
        }
        .constraintSize({ minHeight: 30 })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
        .responseRegion(ButtonStyles.barTouchRegion(30))
        .backgroundColor(Colors.needsWash)
        .accessibilityText(tr('workstation_dock_code'))
        .onClick(() => {
          Haptics.selection();
          this.onDock();
        })
        .id('workstation.code.dock')
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .backgroundColor(Colors.grouped)
      .alignItems(VerticalAlign.Center)

      Column() {
        SessionTools({
          model: this.detailModel,
          placementFormFactor: 'regular',
          initialTab: this.detachedCodeTab,
          compactHeader: true,
          onWorkspaceReady: (ws: SessionWorkspace | undefined) => this.onWorkspaceReady(ws),
          onOpenLink: (address: string) => this.onOpenLink(address)
        })
      }
      .width('100%')
      .layoutWeight(1)
      .backgroundColor(Colors.surface)
    }
    .width('100%')
    .height('44%')
    .backgroundColor(Colors.grouped)
    .id('workstation.code.detached_pane')
  }
}

@ComponentV2
export struct IndexActiveRecordingBanner {
  @Require @Param recordings: ActiveHubRecording[];
  @Require @Param activeRecordings: ActiveRecordingsStore;
  @Local private bannerMetrics: ShellBannerMetrics = shellBannerMetrics;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Event onOpenRecordings: () => void = () => {};
  @Event onConfirmStop: (rec: ActiveHubRecording) => void = (_rec: ActiveHubRecording) => {};

  build() {
    Column({ space: 6 }) {
      ForEach(this.recordings.slice(0, 1), (rec: ActiveHubRecording) => {
        Row({ space: 8 }) {
          Circle().width(8).height(8).fill(Colors.danger).flexShrink(0)
          Column({ space: 1 }) {
            Text(tr('supervision_meeting_now_on').replace('{device}', tr(recordingDeviceLabelKey(rec.device))))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            Text([rec.name || tr('knowledge_kind_meetings'), formatElapsedRecordingClock(rec.startedAtMs)].filter((v: string) => !!v).join(' · '))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          Button(tr('open'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 30 })
            .padding({ left: 10, right: 10 })
            .responseRegion(ButtonStyles.barTouchRegion(30))
            .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.link)
            .backgroundColor(Colors.control)
            .onClick(() => {
              Haptics.tap();
              this.onOpenRecordings();
            })
            .id('shell.active_recording.open')
          if (this.activeRecordings.isStopping(rec.id)) {
            Text(tr('supervision_meeting_stopping'))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .id('shell.active_recording.stopping')
          } else {
            Button(tr('supervision_meeting_stop'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: 30 })
              .padding({ left: 10, right: 10 })
              .responseRegion(ButtonStyles.barTouchRegion(30))
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.danger)
              .backgroundColor(Colors.dangerWash)
              .onClick(() => {
                Haptics.attention();
                this.onConfirmStop(rec);
              })
              .id('shell.active_recording.stop')
          }
        }
        .width('100%')
        .padding({ left: 12, right: 10, top: 8, bottom: 8 })
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        .shadow(PhoneStyle.cardElevation(this.env.dark))
        .id('shell.active_recording.banner')
      }, (rec: ActiveHubRecording) => rec.id + ':' + rec.name + ':' + (this.activeRecordings.isStopping(rec.id) ? '1' : '0'))
    }
    .width('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: this.bannerMetrics.activeRecordingBannerTopPadding(Tokens.spaceXs), bottom: Tokens.spaceXs })
  }
}

