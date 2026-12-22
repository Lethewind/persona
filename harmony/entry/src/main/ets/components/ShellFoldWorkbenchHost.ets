import { ClientModel } from '../models/ClientModel';
import { ResourceRow } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { isInspectorMaximizedForPosture } from '../core/WorkstationLayout';
import { FoldInspectorPanel } from './FoldInspectorPanel';
import { NativeFloatWindow } from '../platform/NativeFloatWindow';
import { ShellWorkstation } from '../models/ShellWorkstation';

// Keep the pane identities stable across posture changes. Index supplies the
// governed navigation, hover deck and screen controls as live builders.
@ComponentV2
export struct ShellFoldWorkbenchHost {
  @Require @Param model: ClientModel;
  @Require @Param detailModel: ClientModel;
  @Require @Param workstation: ShellWorkstation;
  @Require @Param floatWindow: NativeFloatWindow;
  @Param shownName: string = '';
  @Param workbenchInterruptKey: string = '';
  @BuilderParam panes: () => void;
  @Event onOpenTools: (tab: number) => void = (_tab: number): void => {};
  @Event onOpenSession: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onInterrupt: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onOpenXiaoYi: () => void = (): void => {};
  @Event onOpenTokenUsage: () => void = (): void => {};
  @Event onOpenLink: (address: string) => void = (_address: string): void => {};
  @Event onOpenStorageMap: (machine: ResourceRow) => void = (_machine: ResourceRow): void => {};
  @Event onOpenShortcutsHud: () => void = (): void => {};

  build() {
    Row() {
      this.panes()
      if (this.workstation.showFoldInspector()) {
        FoldInspectorPanel({
          model: this.model,
          detailModel: this.detailModel,
          panelWidth: this.workstation.effectiveInspectorWidth(),
          postureLabel: this.workstation.foldPostureLabel(),
          postureKind: this.workstation.activeFoldLayout.posture,
          windowWidthVp: this.workstation.effectiveWindowWidthVp(),
          masterWidthVp: this.workstation.effectiveMasterWidthVp(),
          detailMinVp: this.workstation.activeFoldLayout.detailMin,
          isMaximized: isInspectorMaximizedForPosture(this.workstation.workstationLayout, this.workstation.activeFoldLayout.posture),
          canDetachCode: this.workstation.canDetachCodeNow(),
          codeDetached: this.workstation.workstationLayout.codeDetached,
          canPopOutWindow: this.workstation.canPopOutWindowNow(),
          canFloatPulse: this.workstation.canFloatPulseNow(),
          floatPulseActive: this.floatWindow.floatPulseActive,
          codeWindowPoppedOut: this.floatWindow.codeSubWindowOpen,
          screenWindowPoppedOut: this.floatWindow.screenSubWindowOpen,
          screenWindowMachineId: this.floatWindow.screenSubWindowMachineId,
          showShortcutHints: this.workstation.wide(),
          paneFocused: this.workstation.paneFocusRingVisible && this.workstation.focusedPane === 'workbench',
          isTriFold: this.workstation.isTriFoldPosture(),
          initialTab: this.workstation.foldWorkbenchTab,
          tabSignal: this.workstation.foldWorkbenchTabSignal,
          pendingInterruptKey: this.workbenchInterruptKey,
          onClose: (): void => {
            this.workstation.setFoldInspectorOpen(false);
          },
          onOpenTools: (): void => this.onOpenTools(0),
          onOpenToolsTab: (tab: number): void => {
            if (this.shownName === 'tools') this.detailModel.selectWorkspaceTab(tab);
            else this.onOpenTools(tab);
          },
          onOpenSession: (row: ResourceRow): void => this.onOpenSession(row),
          onStepRelay: (direction: 1 | -1): void => this.workstation.stepFoldRelay(direction),
          onInterruptSession: (row: ResourceRow): void => { this.onInterrupt(row); },
          onOpenXiaoYi: (): void => this.onOpenXiaoYi(),
          onOpenTokenUsage: (): void => { this.onOpenTokenUsage(); },
          onOpenLink: (address: string): void => this.onOpenLink(address),
          onResizeWidth: (width: number, commit: boolean): void => this.workstation.handleInspectorResize(width, commit),
          onToggleMaximize: (): void => this.workstation.handleInspectorMaximizeToggle(),
          onToggleCodeDetach: (): void => this.workstation.handleCodeDetachToggle(),
          onPopOutCodeWindow: (): void => { void this.workstation.togglePopOutWindow('code'); },
          onPopOutScreenWindow: (machine?: ResourceRow): void => { void this.workstation.togglePopOutWindow('screen', machine); },
          onOpenStorageMap: (machine: ResourceRow): void => {
            this.onOpenStorageMap(machine);
          },
          onToggleFloatPulse: (): void => { void this.workstation.toggleFloatPulseWindow(); },
          onOpenShortcutsHud: (): void => this.onOpenShortcutsHud(),
          onFocusPane: (): void => { this.workstation.focusedPane = 'workbench'; },
          onTabChanged: (tab: number): void => { if (tab !== this.workstation.foldWorkbenchTab) this.workstation.persistFoldWorkbenchTab(tab); }
        })
      }
    }.width('100%').height('100%')
  }
}

@ComponentV2
export struct ShellFoldTopPane {
  @Require @Param workstation: ShellWorkstation;
  @BuilderParam navigation: () => void;

  build() {
    Column() {
      this.navigation()
    }
    .width('100%')
    .height(this.workstation.hoverSplit.active ? this.workstation.hoverSplit.topPaneHeightVp : 'auto')
    .layoutWeight(this.workstation.hoverSplit.active ? 0 : 1)
  }
}

@ComponentV2
export struct ShellFoldScreenPane {
  @BuilderParam screen: () => void;

  build() {
    Row() {
      Divider().vertical(true).strokeWidth(Tokens.divider).color(Colors.divider).height('100%')
      Column() {
        this.screen()
      }.layoutWeight(1).height('100%')
    }
    .width('42%')
    .constraintSize({ minWidth: 320, maxWidth: 520 })
    .height('100%')
    .backgroundColor(Colors.canvas)
  }
}
