import { SystemThemeScope } from '../design/ThemeScope';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow } from '../models/Wire';
import { PhoneBackgroundActivity } from './PhoneBackgroundActivity';
import { PhoneChatForwardPicker } from './PhoneChatForward';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { ConversationGroupActions } from '../models/AllChatActions';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { ShellRoutes } from '../models/ShellRoutes';

const forwardRestingDetent = '56.875%';

// These anchors live for the window, not the currently selected destination.
// The scanner stays on its own generation-keyed anchor in Index.
@ComponentV2
export struct ShellModalSheetsHost {
  @Require @Param model: ClientModel;
  @Require @Param placementFormFactor: UIPlacementFormFactor;
  @Require @Param routes: ShellRoutes;
  @Require @Param chatForward: PhoneChatForward;
  @Require @Param conversationGroupActions: ConversationGroupActions;
  @Require @Param paletteOptions: SheetOptions;
  @Require @Param topicsOptions: SheetOptions;
  @Require @Param compactHeight: number | SheetSize;
  @Param wide: boolean = false;
  @Param topicsShown: boolean = false;
  @Param unpaired: boolean = false;
  @Param choosing: boolean = false;
  @Event onCreateAgent: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Event onForwardNew: () => void = (): void => {};
  @Event onCancelForward: () => void = (): void => {};
  @BuilderParam palette: () => void;
  @BuilderParam editor: () => void;
  @BuilderParam topics: () => void;
  @BuilderParam settings: () => void;
  @BuilderParam permissions: () => void;
  @BuilderParam screen: () => void;

  @Monitor('wide')
  private screenLayoutChanged(): void {
    if (!this.wide && this.routes.inChatScreenOpen) this.routes.screenPhonePresentationToken++;
  }

  @Builder quickPaletteSheet() { this.palette() }
  @Builder groupEditorSheet() { this.editor() }
  @Builder topicsSheetContent() { this.topics() }
  @Builder phoneSettings() { this.settings() }
  @Builder directionPermissionsSheet() { this.permissions() }
  @Builder inChatScreenSheetSystem() { this.screen() }

  @Builder backgroundActivitySheet() {
    SystemThemeScope() {
      if (this.routes.activityRow) {
        PhoneBackgroundActivity({
          model: this.model, placementFormFactor: this.placementFormFactor, row: this.routes.activityRow,
          onClose: (): void => { this.routes.activityVisible = false; },
          onOpen: (row: ResourceRow): void => {
            if (row.kind === 'session' && this.model.section !== 0) this.routes.changeSection(0);
            void this.routes.openLinkedResource(row);
          },
          onLink: (address: string): void => this.routes.openReader(address),
          onScopedLink: (address: string, manager: string): void => this.routes.openReader(address, manager),
          onCreateAgent: (row: ResourceRow): void => {
            this.routes.activityVisible = false;
            this.onCreateAgent(row);
          }
        })
      }
    }
  }

  @Builder forwardPickerContent() {
    SystemThemeScope() {
      PhoneChatForwardPicker({
        source: this.chatForward.isChoosing(this.model) ? this.model : this.routes.detailModel,
        state: this.chatForward,
        onTarget: (row: ResourceRow): void => this.routes.openPickedChat(row),
        onNewAgent: (): void => this.onForwardNew()
      })
    }
  }

  build() {
    Stack() {
      Column().width(0).height(0).bindSheet($$this.routes.quickPaletteOpen, this.quickPaletteSheet(), this.paletteOptions)
      Column().width(0).height(0).bindSheet(this.conversationGroupActions.editor !== undefined, this.groupEditorSheet(), {
        height: SheetSize.LARGE, showClose: false, dragBar: true, backgroundColor: Colors.sheetBackground,
        onWillDismiss: (dismiss: DismissSheetAction): void => { this.conversationGroupActions.editor = undefined; dismiss.dismiss(); } })
      Column().width(0).height(0).bindSheet(this.topicsShown, this.topicsSheetContent(), this.topicsOptions)
      Column().width(0).height(0).bindSheet(this.unpaired && this.routes.phoneSettingsShown, this.phoneSettings(), {
        height: this.wide ? SheetSize.LARGE : this.compactHeight,
        preferType: this.wide ? SheetType.CENTER : SheetType.BOTTOM,
        showClose: false, dragBar: false, backgroundColor: Colors.sheetBackground,
        onWillDismiss: (dismiss: DismissSheetAction): void => {
          if (dismiss.reason === DismissReason.PRESS_BACK && this.routes.phoneSettingsPage) this.routes.backPhoneSetting();
          else { this.routes.phoneSettingsShown = false; dismiss.dismiss(); }
        },
        onDisappear: (): void => { this.routes.phoneSettingsShown = false; }
      })
      Column().width(0).height(0).bindSheet($$this.routes.directionPermissionsVisible,this.directionPermissionsSheet(),{
        title:{title:tr('phone_default_permissions')},height:SheetSize.LARGE,showClose:true,
        onDisappear:(): void => {this.routes.directionPermissionsVisible=false;this.routes.directionPermissionsTarget='';}})
      Column().width(0).height(0).bindSheet($$this.routes.activityVisible, this.backgroundActivitySheet(), {
        height: '97.4%', preferType: SheetType.BOTTOM, dragBar: false, showClose: false,
        onDisappear: (): void => { this.routes.activityVisible = false; this.routes.activityRow = undefined; } })
      Column().width(0).height(0).bindSheet(this.choosing,this.forwardPickerContent(),{
        height:forwardRestingDetent,detents:[forwardRestingDetent,SheetSize.LARGE],
        detentSelection:this.chatForward.expanded ? SheetSize.LARGE : forwardRestingDetent,
        preferType:SheetType.BOTTOM,dragBar:true,showClose:false,
        onDisappear:():void => { this.onCancelForward(); }})
      // Ignore a retiring phone sheet after reopening or moving to split view.
      ForEach([[this.routes.screenGeneration, this.routes.screenPhonePresentationToken]], (presentation: number[]): void => {
        Column().width(0).height(0).bindSheet(this.routes.inChatScreenOpen && !this.wide && !!this.routes.inChatScreenRow &&
          (this.routes.shownName === 'session' || this.routes.shownName === 'conversation'), this.inChatScreenSheetSystem(), {
          height: SheetSize.LARGE, preferType: SheetType.BOTTOM, showClose: false, dragBar: false,
          onWillDismiss: (dismiss: DismissSheetAction): void => {
            if (presentation[0] === this.routes.screenGeneration && presentation[1] === this.routes.screenPhonePresentationToken &&
              !this.wide) this.routes.closeInChatScreen();
            dismiss.dismiss();
          },
          onDisappear: (): void => this.routes.screenDisappeared(presentation[0], presentation[1])
        })
      }, (presentation: number[]): string => presentation.join(':'))
    }.width(0).height(0)
  }
}
