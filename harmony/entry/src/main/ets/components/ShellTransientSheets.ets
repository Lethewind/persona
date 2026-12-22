import { ClientModel } from '../models/ClientModel';
import { ResourceRow } from '../models/Wire';
import { DeviceLook } from '../models/DeviceLook';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { Colors } from '../design/Colors';
import { ThemeScope } from '../design/ThemeScope';
import { nativeLookTheme } from '../design/LookTheme';
import { deviceLookInterfaceTint, deviceLookSelectedFilterInk, deviceLookSurface, usesSystemStyleColors } from '../core/DeviceLook';
import { phoneInterfaceStyleID } from '../core/PhoneInterfaceStyle';
import type { DocumentScanRequest, InteractiveDocumentScannerHandler } from '../platform/NativeVisionTools';
import { documentScanBridge } from '../platform/NativeVisionTools';
import type { StarredSnapshot } from '../core/StarredMessages';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { StarredMessagesSheet } from './StarredMessagesSheet';
import { ChatExportSheet } from './ChatExportSheet';
import { ArchivedConversationsSheet } from './ArchivedConversationsSheet';
import { StandingAuthSheet } from './StandingAuthSheet';
import { AssistantSearchSheet } from './AssistantSearchSheet';
import { TokenUsageSheet } from './TokenUsageSheet';
import { SpacesSheet } from './SpacesSheet';
import { DirectionsSheet } from './DirectionsSheet';
import { WeeklyReviewCallSheet } from './WeeklyReviewCallSheet';
import { PushInterceptsSheet } from './PushInterceptsSheet';
import { OwnerApprovalSheet } from './OwnerApprovalSheet';
import { StorageUsageSheet } from './StorageUsageSheet';
import { TerminalsSheet } from './TerminalsSheet';
import { NavigationOrderSheet } from './NavigationOrderSheet';

// Per-window state: the shell can open or dismiss sheets even when their content is not mounted.
@ObservedV2
export class ShellSheetState {
  @Trace tokenUsageOpen: boolean = false;
  @Trace starredSheetShown: boolean = false;
  @Trace exportSheetShown: boolean = false;
  @Trace archivedSheetShown: boolean = false;
  @Trace standingAuthSheetShown: boolean = false;
  @Trace fullSearchSheetShown: boolean = false;
  @Trace autoChatsSheetShown: boolean = false;
  @Trace spacesSheetShown: boolean = false;
  @Trace spacesSheetCanStepBack: boolean = false;
  @Trace spacesSheetBackRevision: number = 0;
  @Trace directionsSheetShown: boolean = false;
  @Trace directionsSheetCanStepBack: boolean = false;
  @Trace directionsSheetBackRevision: number = 0;
  @Trace weeklyReviewSheetShown: boolean = false;
  @Trace weeklyReviewTargetId: string = '';
  @Trace weeklyReviewCallId: string = '';
  @Trace weeklyReviewAutoWalk: boolean = false;
  @Trace pushInterceptsSheetShown: boolean = false;
  @Trace ownerApprovalSheetShown: boolean = false;
  @Trace storageUsageSheetShown: boolean = false;
  @Trace storageUsageRow: ResourceRow | undefined = undefined;
  @Trace terminalsSheetOpen: boolean = false;
  @Trace terminalsMachine: ResourceRow = new ResourceRow();
  @Trace homeTerminalSheetOpen: boolean = false;
  @Trace homeTerminalMachineId: string = '';
  @Trace agentSharingSheetOpen: boolean = false;
  @Trace agentSharingRow: ResourceRow | undefined = undefined;
  @Trace webPublishSheetOpen: boolean = false;
  @Trace speechSetupSheetOpen: boolean = false;
  @Trace topicsSheetShown: boolean = false;
  @Trace topicsConversationId: string = '';
  @Trace closeSpaceSheetOpen: boolean = false;
  @Trace closeSpaceDismissRevision: number = 0;
  @Trace navigationOrderSheetShown: boolean = false;
  @Trace docScanSheetOpen: boolean = false;
  @Trace docScanMaxPages: number = 5;
  @Trace docScanType: 'doc' | 'sheet' = 'doc';
  @Trace docScanGeneration: number = 0;
  private docScanResolve: ((uris: string[]) => void) | undefined = undefined;
  private docScanHandler: InteractiveDocumentScannerHandler | undefined = undefined;

  openWeeklyReviewSheet(reviewId: string = '', callId: string = '', autoWalk: boolean = false): void {
    this.weeklyReviewTargetId = reviewId;
    this.weeklyReviewCallId = callId;
    this.weeklyReviewAutoWalk = autoWalk;
    this.weeklyReviewSheetShown = true;
  }

  openHomeTerminal(machineId: string = ''): void {
    this.homeTerminalMachineId = machineId;
    this.homeTerminalSheetOpen = true;
  }

  dismissChatSheet(): boolean {
    if (this.starredSheetShown) { this.starredSheetShown = false; return true; }
    if (this.exportSheetShown) { this.exportSheetShown = false; return true; }
    if (this.archivedSheetShown) { this.archivedSheetShown = false; return true; }
    if (this.standingAuthSheetShown) { this.standingAuthSheetShown = false; return true; }
    if (this.fullSearchSheetShown) { this.fullSearchSheetShown = false; return true; }
    return false;
  }

  dismissWorkspaceSheet(): boolean {
    if (this.autoChatsSheetShown) { this.autoChatsSheetShown = false; return true; }
    if (this.spacesSheetShown) {
      if (this.spacesSheetCanStepBack) this.spacesSheetBackRevision++;
      else this.spacesSheetShown = false;
      return true;
    }
    if (this.directionsSheetShown) {
      if (this.directionsSheetCanStepBack) this.directionsSheetBackRevision++;
      else this.directionsSheetShown = false;
      return true;
    }
    return false;
  }

  dismissUtilitySheet(): boolean {
    if (this.weeklyReviewSheetShown) { this.weeklyReviewSheetShown = false; return true; }
    if (this.pushInterceptsSheetShown) { this.pushInterceptsSheetShown = false; return true; }
    if (this.ownerApprovalSheetShown) { this.ownerApprovalSheetShown = false; return true; }
    if (this.speechSetupSheetOpen) { this.speechSetupSheetOpen = false; return true; }
    if (this.agentSharingSheetOpen) { this.agentSharingSheetOpen = false; return true; }
    if (this.webPublishSheetOpen) { this.webPublishSheetOpen = false; return true; }
    if (this.homeTerminalSheetOpen) { this.homeTerminalSheetOpen = false; return true; }
    if (this.terminalsSheetOpen) { this.terminalsSheetOpen = false; return true; }
    if (this.storageUsageSheetShown) { this.storageUsageSheetShown = false; return true; }
    if (this.closeSpaceSheetOpen) { this.closeSpaceDismissRevision++; return true; }
    if (this.topicsSheetShown) { this.topicsSheetShown = false; return true; }
    if (this.tokenUsageOpen) { this.tokenUsageOpen = false; return true; }
    if (this.navigationOrderSheetShown) { this.navigationOrderSheetShown = false; return true; }
    return false;
  }

  registerDocumentScanner(): void {
    this.docScanHandler = (request: DocumentScanRequest): Promise<string[]> => {
      if (this.docScanResolve) this.cancelActiveDocScan();
      const nextGen = ++this.docScanGeneration;
      this.docScanMaxPages = request.maxPages;
      this.docScanType = request.docType;
      return new Promise<string[]>((resolve: (uris: string[]) => void): void => {
        this.docScanResolve = (uris: string[]): void => {
          if (nextGen !== this.docScanGeneration && uris.length > 0) {
            resolve([]);
            return;
          }
          resolve(uris);
        };
        this.docScanSheetOpen = true;
      });
    };
    documentScanBridge.registerInteractiveScanner(this.docScanHandler, (): void => this.cancelActiveDocScan());
  }

  unregisterDocumentScanner(): void {
    this.cancelActiveDocScan();
    documentScanBridge.clearInteractiveScanner(this.docScanHandler);
    this.docScanHandler = undefined;
  }

  finishDocScan(uris: string[], expectedGeneration: number): void {
    if (expectedGeneration !== this.docScanGeneration) {
      return;
    }
    const done = this.docScanResolve;
    this.docScanResolve = undefined;
    this.docScanSheetOpen = false;
    if (done) done(uris);
  }

  private cancelActiveDocScan(): void {
    this.docScanGeneration++;
    const done = this.docScanResolve;
    this.docScanResolve = undefined;
    this.docScanSheetOpen = false;
    if (done) done([]);
  }

  modalOptions(wide: boolean, onDisappear: () => void, dragBar: boolean = true): SheetOptions {
    return {
      height: SheetSize.LARGE,
      preferType: wide ? SheetType.CENTER : SheetType.BOTTOM,
      dragBar,
      keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
      showClose: false,
      backgroundColor: Colors.sheetBackground,
      onDisappear
    };
  }

}

// Each theme lives only for the lifetime of its sheet, never for the entire window.
@ComponentV2
struct TransientSheetTheme {
  @Require @Param model: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @BuilderParam content: () => void;

  build() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        this.content()
      }
    }
  }
}

@ComponentV2
export struct ShellTransientSheets {
  @Require @Param sheets: ShellSheetState;
  @Require @Param model: ClientModel;
  @Require @Param detailModel: ClientModel;
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Require @Param sidebarDirectionTree: DirectionTreeModel;
  @Require @Param placementFormFactor: UIPlacementFormFactor;
  @BuilderParam autoChats: () => void;
  @Event onOpenOriginal: (star: StarredSnapshot) => void = (_star: StarredSnapshot): void => {};
  @Event onOpenChat: (row: ResourceRow, hit?: string) => void = (_row: ResourceRow, _hit?: string): void => {};
  @Event onOpenResource: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onOpenSpace: (kind: string) => void = (_kind: string): void => {};
  @Event onOpenLink: (url: string) => void = (_url: string): void => {};
  @Event onConversationDeleted: (id: string) => void = (_id: string): void => {};

  private wide(): boolean { return this.placementFormFactor === 'regular'; }

  @Builder autoChatsSheetContent() { this.autoChats() }

  @Builder starredSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      StarredMessagesSheet({
        model: this.model,
        onOpenOriginal: (star: StarredSnapshot): void => this.onOpenOriginal(star),
        onClose: (): void => { this.sheets.starredSheetShown = false; }
      })
    }
  }

  @Builder exportSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      ChatExportSheet({
        model: this.detailModel,
        onClose: (): void => { this.sheets.exportSheetShown = false; }
      })
    }
  }

  @Builder archivedSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      ArchivedConversationsSheet({
        model: this.model, placementFormFactor: this.placementFormFactor,
        onOpen: (row: ResourceRow): void => {
          this.sheets.archivedSheetShown = false;
          this.onOpenChat(row);
        },
        onConversationDeleted: (deletedId: string): void => { this.onConversationDeleted(deletedId); },
        onClose: (): void => { this.sheets.archivedSheetShown = false; }
      })
    }
  }

  @Builder standingAuthSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      StandingAuthSheet({
        model: this.model,
        onClose: (): void => { this.sheets.standingAuthSheetShown = false; }
      })
    }
  }

  @Builder fullSearchSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      AssistantSearchSheet({
        model: this.model,
        onOpen: (row: ResourceRow, itemId: string): void => {
          this.sheets.fullSearchSheetShown = false;
          this.onOpenChat(row, itemId);
        },
        onClose: (): void => { this.sheets.fullSearchSheetShown = false; }
      })
    }
  }

  @Builder tokenUsageSheet() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      TokenUsageSheet({
        model: this.model,
        onClose: (): void => { this.sheets.tokenUsageOpen = false; }
      })
    }
  }

  @Builder spacesSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      SpacesSheet({
        model: this.model,
        backRevision: this.sheets.spacesSheetBackRevision,
        onCanStepBackChange: (canStepBack: boolean): void => { this.sheets.spacesSheetCanStepBack = canStepBack; },
        onOpenConversation: (row: ResourceRow): void => {
          this.sheets.spacesSheetShown = false;
          this.onOpenChat(row);
          if (this.model.connected) this.model.refresh().catch((): void => {});
        },
        onOpenHomeTerminal: (): void => { this.sheets.spacesSheetShown = false; this.sheets.openHomeTerminal(); },
        onClose: (): void => { this.sheets.spacesSheetShown = false; }
      })
    }
  }

  @Builder directionsSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      DirectionsSheet({
        model: this.model,
        treeModel: this.sidebarDirectionTree,
        backRevision: this.sheets.directionsSheetBackRevision,
        onCanStepBackChange: (canStepBack: boolean): void => { this.sheets.directionsSheetCanStepBack = canStepBack; },
        onOpenSession: (row: ResourceRow): void => {
          this.sheets.directionsSheetShown = false;
          this.onOpenChat(row);
        },
        onOpenTask: (taskId: string, title: string): void => { this.onOpenResource(new ResourceRow(taskId, title, 'todo')); },
        onClose: (): void => { this.sheets.directionsSheetShown = false; }
      })
    }
  }

  @Builder weeklyReviewSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      WeeklyReviewCallSheet({
        model: this.model,
        initialReviewId: this.sheets.weeklyReviewTargetId,
        initialCallId: this.sheets.weeklyReviewCallId,
        autoWalk: this.sheets.weeklyReviewAutoWalk,
        onClose: (): void => {
          this.sheets.weeklyReviewSheetShown = false;
          this.sheets.weeklyReviewAutoWalk = false;
        }
      })
    }
  }

  @Builder pushInterceptsSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      PushInterceptsSheet({
        model: this.model,
        onOpenSession: (row: ResourceRow): void => {
          this.sheets.pushInterceptsSheetShown = false;
          this.onOpenChat(row);
        },
        onOpenTodo: (todoId: string): void => {
          this.sheets.pushInterceptsSheetShown = false;
          const todo = this.model.todos.find((r: ResourceRow): boolean => r.id === todoId);
          if (todo) this.onOpenResource(todo);
          else if (this.model.todosPageVisible()) this.onOpenSpace('todo');
        },
        onOpenLink: (url: string): void => {
          this.sheets.pushInterceptsSheetShown = false;
          this.onOpenLink(url);
        },
        onClose: (): void => { this.sheets.pushInterceptsSheetShown = false; }
      })
    }
  }

  @Builder ownerApprovalSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      OwnerApprovalSheet({
        model: this.model,
        onClose: (): void => { this.sheets.ownerApprovalSheetShown = false; }
      })
    }
  }

  @Builder storageUsageSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      StorageUsageSheet({
        model: this.model,
        initialMachine: this.sheets.storageUsageRow,
        onClose: (): void => { this.sheets.storageUsageSheetShown = false; }
      })
    }
  }

  @Builder terminalsSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      TerminalsSheet({
        model: this.model,
        machineId: this.sheets.terminalsMachine.id,
        machineTitle: this.sheets.terminalsMachine.title || this.sheets.terminalsMachine.id,
        onOpenSession: (row: ResourceRow): void => {
          this.sheets.terminalsSheetOpen = false;
          this.onOpenChat(row);
        },
        onOpenHomeSpace: (): void => { this.sheets.terminalsSheetOpen = false; this.sheets.openHomeTerminal(this.sheets.terminalsMachine.id); },
        onClose: (): void => { this.sheets.terminalsSheetOpen = false; }
      })
    }
  }

  @Builder navigationOrderSheetContent() {
    TransientSheetTheme({ model: this.model, look: this.look, environment: this.environment }) {
      NavigationOrderSheet({
        model: this.model,
        onClose: (): void => { this.sheets.navigationOrderSheetShown = false; }
      })
    }
  }

  build() {
    Stack() {
      Column().width(0).height(0).bindSheet($$this.sheets.starredSheetShown, this.starredSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.starredSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.exportSheetShown, this.exportSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.exportSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.archivedSheetShown, this.archivedSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.archivedSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.standingAuthSheetShown, this.standingAuthSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.standingAuthSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.fullSearchSheetShown, this.fullSearchSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.fullSearchSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.autoChatsSheetShown, this.autoChatsSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.autoChatsSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.tokenUsageOpen, this.tokenUsageSheet(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.tokenUsageOpen = false; }, !this.wide()))
      Column().width(0).height(0).bindSheet($$this.sheets.navigationOrderSheetShown, this.navigationOrderSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.navigationOrderSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.spacesSheetShown, this.spacesSheetContent(), {
        height: SheetSize.LARGE,
        preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onWillDismiss: (dismiss: DismissSheetAction): void => {
          if (dismiss.reason === DismissReason.PRESS_BACK && this.sheets.spacesSheetCanStepBack) {
            this.sheets.spacesSheetBackRevision++;
          } else {
            this.sheets.spacesSheetShown = false;
            dismiss.dismiss();
          }
        },
        onDisappear: (): void => { this.sheets.spacesSheetShown = false; this.sheets.spacesSheetCanStepBack = false; }
      })
      Column().width(0).height(0).bindSheet($$this.sheets.directionsSheetShown, this.directionsSheetContent(), {
        height: SheetSize.LARGE,
        preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onWillDismiss: (dismiss: DismissSheetAction): void => {
          if (dismiss.reason === DismissReason.PRESS_BACK && this.sheets.directionsSheetCanStepBack) {
            this.sheets.directionsSheetBackRevision++;
          } else {
            this.sheets.directionsSheetShown = false;
            dismiss.dismiss();
          }
        },
        onDisappear: (): void => { this.sheets.directionsSheetShown = false; this.sheets.directionsSheetCanStepBack = false; }
      })
      Column().width(0).height(0).bindSheet($$this.sheets.weeklyReviewSheetShown, this.weeklyReviewSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.weeklyReviewSheetShown = false; this.sheets.weeklyReviewAutoWalk = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.pushInterceptsSheetShown, this.pushInterceptsSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.pushInterceptsSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.ownerApprovalSheetShown, this.ownerApprovalSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.ownerApprovalSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.storageUsageSheetShown, this.storageUsageSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.storageUsageSheetShown = false; }))
      Column().width(0).height(0).bindSheet($$this.sheets.terminalsSheetOpen, this.terminalsSheetContent(),
        this.sheets.modalOptions(this.wide(), (): void => { this.sheets.terminalsSheetOpen = false; }))
    }.width(0).height(0)
  }
}
