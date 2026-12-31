import { phoneWhenText } from '../core/PhoneDate';
import { compactWorkspaceMenu } from '../components/WorkspacePlacementTabs';
import { compactWorkspacePlacementID, ShellPlacements, showDirectionBadges } from '../core/ShellHosts';
import type { ShareHandoffClaim } from '../core/ShareExtensionFlow';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { PhoneForwardNewTray } from '../components/PhoneChatForward';
import { PhoneMessageLiftHost } from '../components/PhoneMessageLift';
import { AssistantChatStateMark, AssistantChatTitle } from '../components/AssistantChatMarks';
import { assistantChatSidebarState, assistantChatSource, assistantChatState, sidebarConversationLabel, sidebarConversationTitle, SidebarTaskHistory } from '../models/AssistantRecentChats';
import { canReorderRecentChat } from '../components/PhoneRecentChatMenu';
import { i18n } from '@kit.LocalizationKit';
import { AgentStartPicker } from '../components/AgentStartPicker';
import { LaunchChoice, RecentAgentSetup } from '../models/AgentLaunchChoices';
import { WorktreeSheet } from '../components/WorktreeSheet';
import { phonePlaceAtRoot } from '../models/PhoneNavigation';
import { KeyboardDockFilter, projectSwipeCommit } from '../core/GestureKeyboardPhysics';
import { PhoneMoreOverlay } from '../components/PhoneMoreOverlay';
import { computeMoreOverlayTranslateX, drawerPanTravel } from '../core/AssistantStripSwipe';
import { PhoneConversationSearch } from '../components/PhoneConversationSearch';
import { PhoneAllChats } from '../components/PhoneAllChats';
import { SessionSpaceTabs } from '../components/SessionSpaceTabs';
import { PhoneSessionHeading } from '../components/PhoneSessionHeading';
import { AgentReadingBar } from '../components/AgentReadingBar';
import { AgentReadingHeader } from '../models/AgentReadingHeader';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { compactSwarmDigest, SwarmCompact } from '../models/SwarmCompact';
import type { SwarmBoardCounts } from '../core/SwarmBoard';
import { SessionSpace } from '../models/SessionSpace';
import { HubDemoVideo } from '../components/HubDemoVideo';
import { PhoneFirstRun } from '../components/PhoneFirstRun';
import { PhonePairingForm } from '../components/PhonePairingForm';
import { PairingSshForm } from '../components/PairingSshForm';
import { PairingSsh } from '../models/PairingSsh';
import { phonePasswordLogin } from '../platform/PhonePasswordLogin';
import { perfSpaceForSection, SpaceSwitchPerfSession } from '../platform/ScrollPerfSession';
import { MachineDirectory } from '../components/MachineDirectory';
import { PhoneIconButton, PhoneNavigationIcon, PhoneStyle } from '../design/PhoneStyle';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { phoneAppearancePage, pushPhoneSetting } from '../core/PhoneSettingsNavigation';
import type { AssistantLaunchComputer } from '../core/MultiComputerLaunch';
import { SettingsDirectory, PhoneSettingsOptions } from '../components/SettingsDirectory';
import { SharingAddressSettings } from '../components/SharingAddress';
import { SettingsV2Home, SettingsV2View } from '../components/SettingsV2View';
import { isSettingsV2CategoryPage, parseSettingsV2CategoryPage } from '../core/SettingsV2Registry';
import { settingsV2StateStore, SettingsV2StateStore } from '../models/SettingsV2State';
import { IntegrationsV2Page } from '../components/IntegrationsV2Page';
import { PhoneAlarmsSettings } from '../components/PhoneAlarmsSettings';
import { XiaoYiSettingsPage } from '../components/XiaoYiSettingsPage';
import { PhoneSettingsDevicePages } from '../components/PhoneSettingsDevicePages';
import { PhoneDefaultPermissionSection } from '../components/PhoneDefaultPermissionSection';
import { AllChatActions, ChatActionTarget, ConversationGroupActions, type GroupActionSnapshot } from '../models/AllChatActions';
import { PhoneInboxSources } from '../components/PhoneInboxSources';
import { WorktreeChange } from '../models/WorktreeActions';
import { ProjectCatalog, ProjectWorktree } from '../models/ProjectCatalog';
import { ProjectsPage } from '../components/ProjectsPage';
import { IconActions } from '../design/IconActions';
import { SystemThemeScope, ThemeScope } from '../design/ThemeScope';
import { PhoneAgentSettingsPage } from '../components/PhoneAgentSettingsPage';
import { extractTemplateLinkParameter, sectionForAgentConsoleTab, type AgentConsoleTab } from '../core/NativeTemplates';
import { NativeTemplateStore, nativeTemplateStore } from '../platform/NativeTemplateStore';
import { PhoneMeetingSettings } from '../components/PhoneMeetingSettings';
import { MeetingInputChoice, PhoneMeetingOptions } from '../models/PhoneMeetingOptions';
import { KnowledgeLandingMenu } from '../models/KnowledgeListPresentation';
import { PhoneKnowledgeMap } from '../components/PhoneKnowledgeMap';
import { PhoneKnowledgeSelection } from '../components/PhoneKnowledgeSelection';
import { AdminWorkspacePage } from '../components/AdminWorkspacePage';
import { ExtensionPage } from '../components/ExtensionPage';
import { ExtensionConversationHostOverlay } from '../components/ExtensionConversationSheet';
import { ExtensionNavigationPage } from '../components/ExtensionNavigationPage';
import { ExtensionNavigation, ExtensionNavigationEntry } from '../models/ExtensionNavigation';
import { ExtensionConversationState } from '../models/ExtensionConversationState';
import type { ExtensionConversationOrigin } from '../core/ExtensionConversation';
import type { ExtensionUINavigationEffect } from '../models/ExtensionUI';
import { ComputerScreenPage } from '../components/ComputerScreenPage';
import { computerScreenPip } from '../models/ComputerScreenPip';
import { ActiveRecordingsStore, activeRecordingsStore } from '../models/ActiveRecordingsStore';
import { KnowledgeRecording } from '../models/KnowledgeRecording';
import type { ActiveHubRecording } from '../core/SupervisionFleet';
import { RemoteDocumentPage } from '../components/RemoteDocumentPage';
import { TodoWorkspacePage } from '../components/TodoWorkspacePage';
import { KnowledgeWorkspacePage } from '../components/KnowledgeWorkspacePage';
import { HealthRoutePage } from '../components/health/HealthRoutePage';
import { NavigationContext } from '../models/NavigationContext';
import type { StarredSnapshot } from '../core/StarredMessages';
import { starredStore } from '../models/StarredStore';
import { LinkReader } from '../components/LinkReader';
import { ConfigurationConstant } from '@kit.AbilityKit';
import { DevicePage } from '../components/DevicePage';
import { DeviceFeatures, deviceFeatures } from '../models/DeviceFeatures';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import { SessionTools } from '../components/SessionTools';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { sessionModeAvailable } from '../models/SessionModes';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { UIContext, KeyboardAvoidMode, SymbolGlyphModifier, LengthMetrics, uiMaterial, window, ThemeControl } from '@kit.ArkUI';
import { ClientModel, client } from '../models/ClientModel';
import { ResourceRow, HubProfile, Wire } from '../models/Wire';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { Pairing, PairingTarget } from '../platform/Pairing';
import { Conversation } from '../components/Conversation';
import { AgentListPage } from '../components/AgentListPage';
import { InteractionHistoryPage } from '../components/InteractionHistoryPage';
import { InboxWorkspacePage } from '../components/InboxWorkspacePage';
import { inboxTier } from '../models/InboxWorkspace';
import { ResourcePage } from '../components/ResourcePage';
import { SignedInDevicesPage } from '../components/SignedInDevicesPage';
import { SettingsPage } from '../components/SettingsPage';
import { LabsSettingsPage } from '../components/LabsSettingsPage';
import { AssistantWatchesPage } from '../components/AssistantWatchesPage';
import { SshSettingsPage } from '../components/SshSettingsPage';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { nativeLookTheme } from '../design/LookTheme';
import { deviceLookInterfaceTint, deviceLookSelectedFilterInk, deviceLookSurface, usesSystemStyleColors } from '../core/DeviceLook';
import { phoneInterfaceStyleID } from '../core/PhoneInterfaceStyle';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { Symbols } from '../design/Symbols';
import type { RelatedReadingPosition } from '../core/ConversationReading';
import { ButtonStyles } from '../design/Controls';
import { AgentWorkspace } from '../models/AgentWorkspace';
import { AgentTaskGrouping } from '../models/AgentTaskGrouping';
import { AgentDecisionQueue } from '../models/AgentDecisionQueue';
import { nativeEnvironment, NativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { AssistantDetailPage } from '../components/AssistantDetailPage';
import { tr, trError } from '../design/Strings';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import type { HoverFlexLayout } from '../core/HoverFlexContinuity';
import type { FoldAdaptiveLayout } from '../core/FoldPosture';
import { resolveCompactPeerSegmentPadding, resolveSplitMasterMinWidthVp, unfoldedSidebarFooterBottomVp, unfoldedSidebarFooterCapsuleVp } from '../core/FoldChromeLayout';
import { conversationTopicsStore } from '../models/ConversationTopicsStore';
import type { ThreePaneBudget } from '../core/WorkstationLayout';
import type { CrossPaneDropPayload } from '../core/DragDropPayload';
import { canPublishMainSelection, OverflowToastTracker } from '../core/DetachedWindowSync';
import { ShellOverlayHost } from '../components/ShellOverlayHost';
import { ShellHoverDeck } from '../components/ShellHoverDeck';
import { PostureScrollContinuity, type ContinuationTarget } from '../core/ContinuationState';
import { compactHeaderUsesCanvas, computePhoneBottomBarRoomVp, hasAnyShellOverlayOpen, hasCompetingShellModalOverlay, isCompactPairingSheet, isPhoneHeaderVisible, isPhoneLargeTitle, isPhonePeerMode, isRailMode, planWidePairingReconciliation, resolveCompactPeerIndex, resolvePeerIndex, resolveSheetTitleKey, resolveSplitEmptyDetailState, shouldShowNarrowSidebarFullscreen, topScrimUsesCanvas, usesCustomSheetHeader, type ShellOverlayFlags, type SplitEmptyDetailState } from '../core/ShellRouteState';
import { filterSidebarConversationRows } from '../core/SidebarNavigation';
import { isSidebarDerivedNavEnabled, parseSidebarDerivedNavEnabled, setSidebarDerivedNavEnabled, SIDEBAR_DERIVED_NAV_STORAGE_KEY, subscribeSidebarDerivedNav } from '../core/LabsSettings';
import { QuickCommandEntry } from '../core/QuickCommandPalette';
import { QuickCommandSheet } from '../components/QuickCommandSheet';
import { OverviewPage } from '../components/OverviewPage';
import { ResourcesPage } from '../components/ResourcesPage';
import { OverviewModel } from '../models/OverviewModel';
import { ResourcesModel } from '../models/ResourcesModel';
import { observeClientConnection, observeClientDirectory } from '../models/ClientConnectionObserver';
import { computeSecondaryHubSignature, SpaceModelHoist, type SpaceHoistIdentity } from '../core/SpaceModelHoist';
import { AutoConversationsSheet } from '../components/AutoConversationsSheet';
import { NewConversationGroupItem, SidebarConversationGroups, SidebarGroupList } from '../components/SidebarConversationGroups';
import { ConversationGroupEditorSheet } from '../components/ConversationGroupEditorSheet';
import { SidebarConversationLabel, SidebarDirectionEntry } from '../components/SidebarDirectionEntry';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { AssistantNotificationsStore, assistantNotificationsStore } from '../models/AssistantNotificationsStore';
import type { InboxWorkspaceTab } from '../core/InboxHistoryTab';
import { NativeLiveView, nativeLiveView } from '../platform/NativeLiveView';
import { NativeDesktopStatusBar, nativeDesktopStatusBar } from '../platform/NativeDesktopStatusBar';
import { NativeFloatWindow, nativeFloatWindow } from '../platform/NativeFloatWindow';
import { clipboardOfferWatcher, NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { ConversationTopicsSection } from '../components/ConversationTopicsSection';
import type { ConversationHeaderLayout } from '../core/ConversationPlacements';
import { compactPinnedExtraCount, hasPinnedTopicsAction, headerMenuActionVisible, regionActionVisibility } from '../core/ConversationPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { toastCenter } from '../models/ToastCenter';
import { SessionReviewMenuState } from '../models/SessionReviewMenuState';
import { ChatActionEntry, TitleSessionActionsMenu } from '../components/SessionReviewMenu';
import { ConversationHeaderShortcuts, guardConversationLayoutActions, overflowConversationActions, pinnedConversationActions } from '../components/ConversationHeaderShortcuts';
import { isHubStateKey } from '../core/StorageOwnership';
import { ASSISTANT_NEW_SEGMENT_FEATURE, canStartNewSegment, pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { type AgentStartBlocker, type NewAgentLauncherMeta, newAgentPermissionDetailKey, resolveNewAgentPermissionModes, supportsFirstMessageAttachments } from '../core/NewAgentStart';
import { revealFocusedAgentDraft, type AgentDraftFocusRect } from '../core/AgentDraftFocus';
import { agentActionBottom, agentMachineCardHeight, agentMachineSymbolScale, compactSessionTitlePadding } from '../core/AgentLaunchLayout';
import { NewAgentAttachments, type StagedAgentFile, type StagedAgentPhoto } from '../models/NewAgentAttachments';
import { DemoModeStrip, LookSheetScope, Wave40SheetHost, buildWave40ChatActions } from '../components/RemovalActions';
import { supportsHomeTerminal, supportsTerminalsDirectory } from '../core/HomeTerminal';
import { isDeletedConversation } from '../core/RemovalRules';
import { agentWorktreeBranch, agentWorktreeNameHint } from '../core/AgentWorktree';
import { MarkdownRenderHost } from '../components/MarkdownRenderHost';
import { IndexActiveRecordingBanner, IndexDetachedCodePane, IndexDocScannerModal, IndexInChatScreenPanel, IndexManagerChoiceRow, IndexPhoneMachineDirectoryHost, indexSpaceSymbol, indexSpaceColor, indexSpaceTitle } from './IndexSheetHosts';
import type { IndexExtensionNavHost, IndexPairingHost } from './IndexRouteHelpers';
import {
  bindIndexDeviceAndUrgentCalls, classifyIndexPairFailure, dispatchPendingContinuation, dispatchXiaoYiRoute,
  indexPermissionChoiceTitle, resolveIndexShortcutKeyName, resolveStarredRowForOpen, runForkCurrentChat,
  runIndexApplyShareHandoff, runIndexChoosePairingPhoto, runIndexConfirmScannedPairing, runIndexConnectPairing,
  runIndexExtensionNavigate, runIndexPasswordConnect, runInterruptSessionFromWorkbench
} from './IndexRouteHelpers';
import { ShellWorkstation } from '../models/ShellWorkstation';
import { ShellPhoneNavigation } from '../models/ShellPhoneNavigation';
import { ShellSheetState, ShellTransientSheets } from '../components/ShellTransientSheets';
import { executeShellQuickCommand } from '../models/ShellNavigationCommands';
import { ShellNavigationHost, ShellDrawerLabel, ShellAssistantLabel, ShellPeerTitle,
  ShellPhonePlaces, ShellPeerSegment, ShellTopScrim, ShellDrawerBackdrop } from '../components/ShellNavigationHost';
import { ShellBannerOverlayHost, activeVoiceTarget, isViewingActiveVoiceChat, toastBottomOffset,
  sendClipboardOffer, insertClipboardOffer, confirmStopWorkspaceRecording } from '../components/ShellBannerOverlayHost';
import { ShellFoldWorkbenchHost, ShellFoldTopPane, ShellFoldScreenPane } from '../components/ShellFoldWorkbenchHost';
import { ShellModalSheetsHost } from '../components/ShellModalSheetsHost';
import { ShellRoutes } from '../models/ShellRoutes';
import { ShellAgentLaunch } from '../models/ShellAgentLaunch';
import { PhoneChatsController } from '../models/PhoneChatsController';
import type { PhoneBarCard, PhoneChatChoice, PhoneChatResumeTarget } from '../core/PhoneChats';

@Entry
@ComponentV2
struct Index {
  @Local model: ClientModel = client.windowModel();
  @Local look: DeviceLook = deviceLook;
  @Local private phoneChats: PhoneChatsController = new PhoneChatsController(deviceLook);
  @Local private sessionReviewMenu: SessionReviewMenuState = new SessionReviewMenuState();
  @Local private settingsV2Store: SettingsV2StateStore = settingsV2StateStore;
  @Local private routes: ShellRoutes = new ShellRoutes({
    model: (): ClientModel => this.model,
    wide: (): boolean => this.wide(),
    showSheet: (): boolean => this.showSheet,
    fullscreenComputer: (): string => this.fullscreenComputer,
    consumeContinuation: (): void => this.consumeContinuation(),
    consumeShareHandoff: (): void => this.consumeShareHandoff(),
    consumeXiaoYiRoute: (): void => this.consumeXiaoYiRoute(),
    dismissChatActions: (): void => this.dismissChatActions(),
    openSheet: (kind: string, mode?: string, address?: string): void => this.openSheet(kind, mode, address),
    openTerminalsFor: (row: ResourceRow): void => this.openTerminalsFor(row),
    prepareAgent: (todo?: ResourceRow, tree?: ProjectWorktree, keepForward?: boolean, current?: () => boolean): void => { void this.launch.prepareAgent(todo, tree, keepForward, current); },
    agentMachineOnline: (row: ResourceRow): boolean => this.launch.agentMachineOnline(row),
    collapseRail: (): void => this.workstation.collapseRail(),
    closeMore: (): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; },
    closeChatPickers: (): void => {
      this.sheets.fullSearchSheetShown = false; this.sheets.autoChatsSheetShown = false; this.sheets.standingAuthSheetShown = false; this.sheets.archivedSheetShown = false;
      this.sheets.spacesSheetShown = false; this.sheets.directionsSheetShown = false; this.sheets.pushInterceptsSheetShown = false;
    },
    releaseTerminalMachine: (id: string): void => { if (this.sheets.terminalsMachine.id === id) this.sheets.terminalsMachine = new ResourceRow(); },
    openStorage: (row: ResourceRow): void => { this.sheets.storageUsageRow = row; this.sheets.storageUsageSheetShown = true; },
    showToast: (message: string): void => this.showRouteToast(message),
    openNavigationOrder: (): void => { this.sheets.navigationOrderSheetShown = true; },
    openStandingAuth: (): void => { this.sheets.standingAuthSheetShown = true; },
    openPushIntercepts: (): void => { this.sheets.pushInterceptsSheetShown = true; },
    openOwnerApproval: (): void => { this.sheets.ownerApprovalSheetShown = true; },
    openTokenUsage: (): void => { this.sheets.tokenUsageOpen = true; },
    openWeeklyReview: (): void => this.sheets.openWeeklyReviewSheet()
  });
  @Local private launch: ShellAgentLaunch = new ShellAgentLaunch({
    model: (): ClientModel => this.model,
    projectCatalog: (): ProjectCatalog => this.projectCatalog,
    chatForward: (): PhoneChatForward => this.chatForward,
    navigationIntent: (): number => this.routes.navigationIntent,
    promptOptional: (): boolean => this.promptOptional(),
    permissionTitle: (id: string): string => indexPermissionChoiceTitle(id),
    closeReader: (): void => { this.routes.clearReader(); },
    projectPlace: (): boolean => this.projectPlace(),
    openLinkedResource: (row: ResourceRow): void => { void this.openLinkedResource(row); },
    openPickedChat: (row: ResourceRow): void => this.openPickedChat(row)
  });

  // A detached callback must never borrow another window's context.
  private attachedUI?: UIContext;
  private windowUI(): UIContext {
    try { return this.getUIContext(); }
    catch (error) {
      if (this.attachedUI) return this.attachedUI;
      throw error as Error;
    }
  }
  private overlayToastBottom(): number {
    try { return toastBottomOffset(this.getUIContext(), this.environment, this.phoneBottomBarRoom()); }
    catch (_) { return this.phoneBottomBarRoom(); }
  }
  private liftedBlur(): number {
    try { return this.messageLift.current ? this.getUIContext().vp2px(3) : 0; }
    catch (_) { return 0; }
  }
  private managerListHeight(): number {
    try { return Math.max(this.phone.assistantWell(), this.getUIContext().px2vp(this.environment.windowHeightPx) * 0.52); }
    catch (_) { return this.phone.assistantWell(); }
  }
  private showRouteToast(message: string): void {
    try { this.getUIContext().getPromptAction().showToast({ message }); }
    catch (_) { /* The owning window may have closed. */ }
  }
  // Live projections keep ArkUI control bindings and native guard predicates on the page.
  private get detailModel(): ClientModel { return this.routes.detailModel; }
  private set detailModel(value: ClientModel) { this.routes.detailModel = value; }
  private get shownName(): string { return this.routes.shownName; }
  private get shownParam(): string { return this.routes.shownParam; }
  private get activeChild(): string { return this.routes.activeChild; }
  private set activeChild(value: string) { this.routes.activeChild = value; }
  private get stack(): NavPathStack { return this.routes.stack; }
  private get phoneParam(): string { return this.routes.phoneParam; }
  private get phonePath(): string[] { return this.routes.phonePath; }
  private get phoneTop(): string { return this.routes.phoneTop; }
  private get phoneToolParent(): string { return this.routes.phoneToolParent; }
  private get phoneSessionSpace(): SessionSpace { return this.routes.phoneSessionSpace; }
  private get spacesShown(): boolean { return this.routes.spacesShown; }
  private set spacesShown(value: boolean) { this.routes.spacesShown = value; }
  private get phoneSettingsShown(): boolean { return this.routes.phoneSettingsShown; }
  private set phoneSettingsShown(value: boolean) { this.routes.phoneSettingsShown = value; }
  private get phoneSettingsPage(): string { return this.routes.phoneSettingsPage; }
  private get agentWorkspace(): AgentWorkspace { return this.routes.agentWorkspace; }
  private get projectCatalog(): ProjectCatalog { return this.routes.projectCatalog; }
  private get applications(): ExtensionNavigation { return this.routes.applications; }
  private get chatSearchShown(): boolean { return this.routes.chatSearchShown; }
  private set chatSearchShown(value: boolean) { this.routes.chatSearchShown = value; }
  private get drawerSearching(): boolean { return this.routes.drawerSearching; }
  private set drawerSearching(value: boolean) { this.routes.drawerSearching = value; }
  private get startSearchInAgents(): boolean { return this.routes.startSearchInAgents; }
  private get inChatScreenOpen(): boolean { return this.routes.inChatScreenOpen; }
  private get inChatScreenRow(): ResourceRow | undefined { return this.routes.inChatScreenRow; }
  private get inChatScreenSession(): ResourceRow | undefined { return this.routes.inChatScreenSession; }
  private get quickPaletteOpen(): boolean { return this.routes.quickPaletteOpen; }
  private set quickPaletteOpen(value: boolean) { this.routes.quickPaletteOpen = value; }
  private get phoneSettingsMachine(): ResourceRow | undefined { return this.routes.phoneSettingsMachine; }
  private set phoneSettingsMachine(value: ResourceRow | undefined) { this.routes.phoneSettingsMachine = value; }
  private get phoneSettingsTrail(): string[] { return this.routes.phoneSettingsTrail; }
  private set phoneSettingsTrail(value: string[]) { this.routes.phoneSettingsTrail = value; }
  private get phoneSettingsQuery(): string { return this.routes.phoneSettingsQuery; }
  private set phoneSettingsQuery(value: string) { this.routes.phoneSettingsQuery = value; }
  private get readerShown(): boolean { return this.routes.readerShown; }
  private set readerShown(value: boolean) { this.routes.readerShown = value; }
  private get readerTitle(): string { return this.routes.readerTitle; }
  private set readerTitle(value: string) { this.routes.readerTitle = value; }
  private get readerAddress(): string { return this.routes.readerAddress; }
  private set readerAddress(value: string) { this.routes.readerAddress = value; }
  private get pendingInboxHandoff(): string { return this.routes.pendingInboxHandoff; }
  private set pendingInboxHandoff(value: string) { this.routes.pendingInboxHandoff = value; }
  private get inboxActiveTab(): InboxWorkspaceTab { return this.routes.inboxActiveTab; }
  private set inboxActiveTab(value: InboxWorkspaceTab) { this.routes.inboxActiveTab = value; }
  private get settingsPage(): string { return this.routes.settingsPage; }
  private set settingsPage(value: string) { this.routes.settingsPage = value; }
  private get creatingAgent(): boolean { return this.launch.creatingAgent; }
  private set creatingAgent(value: boolean) { this.launch.creatingAgent = value; }
  private get agentModel(): ClientModel { return this.launch.agentModel; }
  private get agentWorktree(): ProjectWorktree | undefined { return this.launch.agentWorktree; }
  private set agentWorktree(value: ProjectWorktree | undefined) { this.launch.agentWorktree = value; }
  private get agentTodo(): ResourceRow | undefined { return this.launch.agentTodo; }
  private set agentTodo(value: ResourceRow | undefined) { this.launch.agentTodo = value; }
  private get recentSetups(): RecentAgentSetup[] { return this.launch.recentSetups; }
  private get startInNewWorktree(): boolean { return this.launch.startInNewWorktree; }
  private set startInNewWorktree(value: boolean) { this.launch.startInNewWorktree = value; }
  private get directory(): string { return this.launch.directory; }
  private set directory(value: string) { this.launch.directory = value; }
  private get newAgentAttachments(): NewAgentAttachments { return this.launch.newAgentAttachments; }
  private get showSheet(): boolean { return this.launch.showSheet; }
  private set showSheet(value: boolean) { this.launch.showSheet = value; }
  private get sheetKind(): string { return this.launch.sheetKind; }
  private set sheetKind(value: string) { this.launch.sheetKind = value; }
  private get pickedAgentTree(): string { return this.launch.pickedAgentTree; }
  private get agentPanel(): string { return this.launch.agentPanel; }
  private get focusedAgentField(): string { return this.launch.focusedAgentField; }
  private set focusedAgentField(value: string) { this.launch.focusedAgentField = value; }
  private get agentFormRevision(): number { return this.launch.agentFormRevision; }
  private set agentFormRevision(value: number) { this.launch.agentFormRevision = value; }
  private projectPlace(): boolean { return this.routes.projectPlace(); }
  private childKey(name: string, param: Object): string { return this.routes.childKey(name, param); }
  private settingsKind(param: Object): string { return this.routes.settingsKind(param); }
  private targetReady(name: string, param: Object): boolean { return this.routes.targetReady(name, param); }
  private routeRow(param: Object): ResourceRow { return this.routes.routeRow(param); }
  private openReader(address: string, manager: string = '', owner?: ClientModel): void { const tp = extractTemplateLinkParameter(address); if (tp) { nativeTemplateStore.openPendingLink(tp); this.consumePendingNativeTemplate(); return; } this.routes.openReader(address, manager, owner); }
  private openSettings(page: string, contextual: boolean = false): void { this.routes.openSettings(page, contextual); }
  private openPickedChat(row:ResourceRow,hit:string = ''): void { this.phoneChats.activeMoreShown = false; this.phoneChats.cancelBarEdit(); if (this.phoneChats.isActiveLayout(this.wide(), !!this.model.profile.id) && row.kind === 'conversation') this.phoneChats.noteConversationSelected(this.model, row); this.routes.openPickedChat(row, hit); }
  private readonly spaceSwitchPerf: SpaceSwitchPerfSession = new SpaceSwitchPerfSession();
  private trySwitchUIContext(): UIContext | undefined {
    try { return this.windowUI(); } catch (err) { console.warn('perf:switch_ui_context', err instanceof Error ? err.name : 'error'); return undefined; }
  }
  private openSpace(kind: string): void {
    const prev = perfSpaceForSection(this.model.section, this.inboxActiveTab === 'history', this.phoneSettingsShown);
    this.reconcileSpaceModels(); this.routes.openSpace(kind);
    const next = perfSpaceForSection(this.model.section, this.inboxActiveTab === 'history', this.phoneSettingsShown);
    if (prev !== next) this.spaceSwitchPerf.beginSwitch(prev, next, this.trySwitchUIContext());
  }
  private openLinkedResource(row: ResourceRow, beforePush?: (destination:string) => boolean, hit: string = ''): Promise<void> { return this.routes.openLinkedResource(row, beforePush, hit); }
  private openFrom(name: string, param: Object, row: ResourceRow): void { this.routes.openFrom(name, param, row); }
  private settingsModel(param: Object): ClientModel { return this.routes.settingsModel(param); }
  private mainDestination(name: string, param: Object): boolean { return this.routes.mainDestination(name, param); }
  private savePath(): void { this.routes.savePath(); }
  private selectedComputer(): ResourceRow | undefined { return this.routes.selectedComputer(); }
  private drawerPlaceSelected(kind: string): boolean { return this.routes.drawerPlaceSelected(kind); }
  private pushPlace(name: string, key: string): void { this.routes.pushPlace(name, key); }
  private openTools(path: string = '', tab: number = 0): void { this.routes.openTools(path, tab); }
  private openFromPhoneSettings(page: string): void { this.routes.openFromPhoneSettings(page); }
  private showAllChats(agents:boolean): void { this.routes.showAllChats(agents); }
  private openInboxHistory(focus: string = ''): void { this.routes.openInboxHistory(focus); }
  private openProjects(): void { this.routes.openProjects(); }
  private browsePeer(index: number): void { this.routes.browsePeer(index); }
  private phoneBack(): void { this.routes.phoneBack(); }
  private openMain(): Promise<void> { return this.routes.openMain(); }
  private openRow(row: ResourceRow, root: boolean = true): void { this.routes.openRow(row, root); }
  private changeSection(index: number): void { this.routes.changeSection(index); }
  private selectPeer(index: number): void { this.routes.selectPeer(index); }
  private ensureMainDestination(force: boolean = false): void { this.routes.ensureMainDestination(force); }
  private newConversation(machineId: string = '', draftText: string = ''): Promise<void> { return this.routes.newConversation(machineId, draftText); }
  private closeInChatScreen(): void { this.routes.closeInChatScreen(); }
  private openComputer(row: ResourceRow, autoUnlock: boolean = false, fromSession?: ResourceRow): void { this.routes.openComputer(row, autoUnlock, fromSession); }
  private openSettingsDetail(page: string, row: ResourceRow): void { this.routes.openSettingsDetail(page, row); }
  private backPhoneSetting(): void { this.routes.backPhoneSetting(); }
  private chatSelectionShown(kind: string): boolean { return this.routes.chatSelectionShown(kind); }
  private openInChatScreen(row: ResourceRow, fromSession?: ResourceRow): void { this.routes.openInChatScreen(row, fromSession); }
  private newAgentBlocker(): AgentStartBlocker | undefined { return this.launch.newAgentBlocker(); }
  private canStartAgent(): boolean { return this.launch.canStartAgent(); }
  private blockerActionLabel(blocker: AgentStartBlocker): string { return this.launch.blockerActionLabel(blocker); }
  private selectedAgentTree(): ProjectWorktree|undefined { return this.launch.selectedAgentTree(); }
  private availableAgentTrees(): ProjectWorktree[] { return this.launch.availableAgentTrees(); }
  private newAgentLauncherMeta(): NewAgentLauncherMeta | undefined { return this.launch.newAgentLauncherMeta(); }

  @Local adminRefreshRevision: number = 0;
  @Local inboxRefreshRevision: number = 0;
  @Local inboxComposeRevision:number=0;
  @Local inboxComposeAvailable:boolean=false;
  private inboxComposeScope:string='';
  @Local meetingOptions:PhoneMeetingOptions=new PhoneMeetingOptions();
  @Local knowledgeMenu:KnowledgeLandingMenu=new KnowledgeLandingMenu();
  @Local moduleMenuShown:boolean=false;
  @Local moduleMenuOwner:string='';
  @Local moduleMenuKind:string='';
  @Local recordingEditRevision: number = 0;
  @Local private extensionConversation: ExtensionConversationState = new ExtensionConversationState({ supportsSheet: (): boolean => true, isWide: (): boolean => this.wide(), canPresent: (origin: ExtensionConversationOrigin): boolean => this.shownName === 'extension' && this.detailModel.profile.id === origin.profileId && this.detailModel.profile.manager === origin.managerId && this.routes.applicationAllowed(this.shownParam), resolveContext: () => ({ title: this.routes.extensionTitle || undefined }) });
  @Local todoCreateRevision: number = 0;
  @Local extensionRefreshRevision: number = 0;
  @Local messageLift: PhoneMessageLiftHost = new PhoneMessageLiftHost();
  @Local chatForward: PhoneChatForward = new PhoneChatForward();
  @Local chatMenuActions: ChatActionEntry[] = [];
  @Local chatTitleMenuVisible: boolean = false;
  @Local chatBodyMenuVisible: boolean = false;
  @Local chatMenuRevision: number = 0;
  @Local askSideRequest: number = 0;
  @Local assistantModelRequest: number = 0;
  @Local importantTurnsRequest: number = 0;
  @Local private phoneHeaderHeight: number = 0;
  @Local shortcutHudOpen: boolean = false;
  @Local hoverDecisions: AgentDecisionQueue = new AgentDecisionQueue();
  @Local detachedCodeTab: number = 0;
  @Local detachedCodeWorkspace: SessionWorkspace | undefined = undefined;
  @Local private sheets: ShellSheetState = new ShellSheetState();
  @Local private templateStore: NativeTemplateStore = nativeTemplateStore;
  @Local private activeRecordings: ActiveRecordingsStore = activeRecordingsStore;
  @Local private workbenchInterruptKey: string = '';
  @Local drawerSearch: string = '';
  @Local projectSearching: boolean = false;
  @Local agentSearching: boolean = false;
  @Local recentExpanded: boolean = true;
  @Local drawerAgentsExpanded: boolean = false;
  @Local sidebarTaskHistory: SidebarTaskHistory = new SidebarTaskHistory();
  @Local directionRowBindings: BoundRow<ResourceRow>[] = [];
  @Local pinnedConversationRowBindings: BoundRow<ResourceRow>[] = [];
  /** All reorderable chats; the Recent projection can omit rows or include running tree homes. */
  @Local conversationRowBindings: BoundRow<ResourceRow>[] = [];
  @Local recentConversationRowBindings: BoundRow<ResourceRow>[] = [];
  @Local sidebarGroups: SidebarGroupList = new SidebarGroupList();
  @Local derivedSidebar: boolean = isSidebarDerivedNavEnabled();
  @Local derivedFilter: number = 0;
  private unsubscribeSidebar?: () => void;
  private sidebarMounted: boolean = false;
  @Local private sidebarDirectionTree: DirectionTreeModel = new DirectionTreeModel();
  private conversationBindingOwner: Object | undefined;
  private conversationBindingScope: string = '';
  private unsubscribeConversationTree: (() => void) | undefined;
  @Local visibilityEpoch: number = 0;
  @Local address: string = '';
  @Local pairCode: string = '';
  @Local pairManually: boolean = false;
  @Local pairByPassword: boolean = false;
  @Local passwordAuthorizing: boolean = false;
  @Local pairAccessExpanded: boolean = false;
  @Local pairAccessID: string = '';
  @Local pairAccessSecret: string = '';
  @Local pairSsh: PairingSsh = new PairingSsh();
  @Local private clipboardOffer: NativeClipboardOfferWatcher = clipboardOfferWatcher;
  @Local editingPairSsh: boolean = false;
  private pairingRevision: number = 0;
  @Local scanning: boolean = false;
  private scanRevision: number = 0;
  @Local confirmingScan: boolean = false;
  @Local verifyingTrust: boolean = false;
  private requestingCameraPermission: boolean = false;
  private scanAllowWide: boolean = false; private compactScanActive: boolean = false;
  @Local directionPermissionRoutes:AllChatActions=new AllChatActions();
  @Local conversationGroupActions: ConversationGroupActions = new ConversationGroupActions();
  @Local private dismissSearchRevision: number = 0;
  @Local private notificationsStore: AssistantNotificationsStore = assistantNotificationsStore;
  private readonly spaceModels: SpaceModelHoist<OverviewModel, ResourcesModel> = new SpaceModelHoist<OverviewModel, ResourcesModel>(
    (): OverviewModel => new OverviewModel(),
    (): ResourcesModel => new ResourcesModel()
  );
  @Local private hoistedOverview: OverviewModel = this.spaceModels.overviewModel;
  @Local private hoistedResources: ResourcesModel = this.spaceModels.resourcesModel;
  private releaseSpaceModelDirectory: (() => void) | undefined = undefined;
  private spaceModelDirectoryRoot: Object | undefined = undefined;
  private releaseSpaceModelConnections: Array<() => void> = [];
  private spaceModelObservedOwners: ClientModel[] = [];
  private releaseSpaceModelObservers(): void {
    this.releaseSpaceModelDirectory?.(); this.releaseSpaceModelDirectory = undefined; this.spaceModelDirectoryRoot = undefined;
    for (const dispose of this.releaseSpaceModelConnections) dispose();
    this.releaseSpaceModelConnections = []; this.spaceModelObservedOwners = [];
  }
  private bindSpaceModelConnection(): void {
    if (this.spaceModelDirectoryRoot !== this.model || !this.releaseSpaceModelDirectory) {
      this.releaseSpaceModelDirectory?.(); this.spaceModelDirectoryRoot = this.model;
      this.releaseSpaceModelDirectory = observeClientDirectory(this.model, (): void => { this.reconcileSpaceModels(); });
    }
    const targets: ClientModel[] = [this.model];
    const dirOwners: ClientModel[] = typeof this.model.directoryOwners === 'function' ? this.model.directoryOwners() : [];
    for (const owner of dirOwners) { if (!targets.includes(owner)) targets.push(owner); }
    const same = targets.length === this.spaceModelObservedOwners.length &&
      targets.every((owner: ClientModel, idx: number): boolean => owner === this.spaceModelObservedOwners[idx]);
    if (same) return;
    for (const dispose of this.releaseSpaceModelConnections) dispose();
    this.releaseSpaceModelConnections = []; this.spaceModelObservedOwners = targets;
    for (const owner of targets) {
      this.releaseSpaceModelConnections.push(observeClientConnection(owner, (): void => { this.reconcileSpaceModels(); }));
    }
  }
  private spaceHoistIdentity(): SpaceHoistIdentity {
    const owners: ClientModel[] = typeof this.model.directoryOwners === 'function' ? this.model.directoryOwners() : [];
    const ownerEntries = owners.map((o: ClientModel): string => `${o.scope()}@${o.connectionGeneration()}#${o.connected ? 1 : 0}`);
    const profileIds = Array.isArray(this.model.profiles) ? this.model.profiles.map((p: HubProfile): string => p.id) : [];
    return {
      ownerToken: this.model, hubId: this.model.profile.id, managerId: this.model.profile.manager,
      demo: this.model.demo, scope: this.model.scope(), generation: this.model.connectionGeneration(),
      secondarySignature: computeSecondaryHubSignature(typeof this.model.forgottenEpoch === 'number' ? this.model.forgottenEpoch : 0, ownerEntries, profileIds)
    };
  }
  private reconcileSpaceModels(): void {
    this.bindSpaceModelConnection();
    this.spaceModels.reconcile(this.spaceHoistIdentity());
    if (this.hoistedOverview !== this.spaceModels.overviewModel) this.hoistedOverview = this.spaceModels.overviewModel;
    if (this.hoistedResources !== this.spaceModels.resourcesModel) this.hoistedResources = this.spaceModels.resourcesModel;
  }
  @Local private deviceState: DeviceFeatures = deviceFeatures;
  @Local private urgentCalls: UrgentCallCenter = urgentCallCenter;
  @Local private forkSessionTarget: string = '';
  @Local private phoneMoreShown: boolean = false; @Local private phoneMoreDragFraction: number = 0; @Local private narrowFullscreen: boolean = false;
  private pairingSettingsOwner:string='';
  @Local fullscreenComputer: string = '';
  @Local computerOrientation: window.Orientation = window.Orientation.AUTO_ROTATION_RESTRICTED;
  @Local computerReturnOrientation: window.Orientation | undefined = undefined;
  private computerExitTimer: number = -1;
  private titleMaterial: uiMaterial.Material = uiMaterial.isImmersiveMaterialSupported() ? new uiMaterial.ImmersiveMaterial({ style: uiMaterial.ImmersiveStyle.THIN }) : uiMaterial.Material.empty;
  private agentFormScroll: Scroller = new Scroller();
  private agentFocusScrollOrigin: number = -1;
  private agentFocusLayoutRequest: number = 0;
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Local liveView: NativeLiveView = nativeLiveView;
  @Local floatWindow: NativeFloatWindow = nativeFloatWindow;
  @Local desktopStatusBar: NativeDesktopStatusBar = nativeDesktopStatusBar;
  @Local assistantMenuScope: string = '';
  private assistantMenuEpoch: number = 0;
  @Local assistantMenuNow: number = Date.now();
  private assistantStatusTimer: number = -1;
  @Local spacesInset: number = 0;
  private spacesLayoutReady: boolean = false;
  @Local inlineStopIdentity: string = '';
  private peer(): number { return resolvePeerIndex(this.model.section); }
  private headerHeight(): number { return Tokens.header; }
  @Local mainRowVisible: number = 0;
  private hideChatTitle(name: string, param: Object): boolean {
    if (name !== 'session' && name !== 'conversation') return false;
    if (!Wire.bool(this.routeRow(param).data(), 'navigation_root')) return false;
    if (name === 'session') return this.hideAgentTitle();
    const row = this.routeRow(param);
    void this.visibilityEpoch;
    const visible = row.id === this.model.mainId && row.machine === this.model.mainMachineId ? this.mainRowVisible : this.routes.rowVisibility.get(this.model.scope() + this.model.target(row)) || 0;
    return name === 'conversation' && this.detailModel === this.model && this.peer() === 0 && this.wide() && !this.rail() &&
      this.model.target() === this.model.target(row) && visible >= 0.99;
  }
  @Builder peerTitle(_main: boolean = false) {
    ShellPeerTitle({ peer: this.peer(), supportsInspector: this.activeFoldLayout.supportsInspector,
      selectPeer: (index: number): void => this.selectPeer(index), shellMenu: (): void => this.shellMenu() })
  }
  @Monitor('routes.meetingServices.pendingOpen','model.ready')
  meetingReminderRequested():void { this.routes.consumeMeetingReminder(); }
  @Monitor('model.projectsRequested', 'model.ready')
  projectLaunchChanged(): void { this.routes.consumeProjectLaunch(); }

  private mergedPhone():boolean { return !this.wide() && this.look.phoneNavigation === 'merged'; }
  private phoneChatsOn(): boolean { return this.phoneChats.isActiveLayout(this.wide(), !!this.model.profile.id); }
  private phoneChatsBarOn(): boolean { return this.phoneChats.isBarVisible(this.wide(), !!this.model.profile.id, this.environment.keyboardHeightPx, this.spacesShown, this.phoneSettingsShown, this.phoneAtRoot); }
  private syncPhoneChatsCatalog(): void { if (this.phoneChatsOn()) this.phoneChats.refreshBarCatalog(this.model, this.applications.visible, (k: string): string => this.spaceTitle(k), (k: string): number => k === 'agents' ? this.waitingAgentCount : (k === 'inbox' || k === 'todo' ? this.placeCount(k) : 0), tr('phone_chats_tab_chats'), tr('phone_strip_more'), this.waitingPersonaCardsCount); }
  private applyPhoneChatsResume(target: PhoneChatResumeTarget): void { if (!this.phoneChatsOn()) return; if (target.kind === 'conversation' && target.key) { const row = this.phoneChats.findConversationRow(this.model, target.key); if (row) { this.routes.openPickedChat(row); return; } } if (target.kind === 'starter') { void this.newConversation(); return; } this.openSpace('persona'); }
  private handlePhoneChatsToggle(next: boolean): Promise<boolean> { return this.phoneChats.toggleTrial(next, this.model, this.wide(), this.detailModel.selected, (t: PhoneChatResumeTarget): void => this.applyPhoneChatsResume(t), (sec: number, choice: PhoneChatChoice): void => { if (choice.kind === 'conversation') { const row = this.phoneChats.findConversationRow(this.model, choice.key); if (row) { this.routes.openPickedChat(row); return; } } if (sec !== this.model.section) this.changeSection(sec); }, (): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; this.spacesShown = false; }, (): void => this.syncPhoneChatsCatalog()); }
  private openPhoneChatsTab(card: PhoneBarCard): void { this.spacesShown = false; if (card.id === 'more') { this.phoneChats.activeMoreShown = true; this.syncPhoneChatsCatalog(); return; } this.phoneChats.activeMoreShown = false; this.phoneChats.cancelBarEdit(); if (card.id === 'assistant') { if (this.model.section !== 0) this.browsePeer(0); return; } this.openSpace(card.spaceKind); }
  @Monitor('look.phoneChatsEnabled', 'model.profile', 'model.connected', 'model.conversations', 'model.section', 'workstation.breakpoint') onPhoneChatsContextChanged(): void { if (!this.phoneChatsOn()) { this.phoneChats.activeMoreShown = false; this.phoneChats.cancelBarEdit(); return; } this.syncPhoneChatsCatalog(); if (this.phoneChats.reconcileAfterDirectoryUpdate(this.model) === 'fallback_main') this.openSpace('persona'); void this.phoneChats.syncScope(this.model, this.wide()).then((t) => { if (t && this.phoneChatsOn() && this.model.section === 0 && !this.phoneChats.activeMoreShown) this.applyPhoneChatsResume(t); }); }
  @Local longDraftIdentity: string = '';
  @Local agentReadingHeader:AgentReadingHeader=new AgentReadingHeader();
  @Computed get readingHeaderOwner():string {
    if (this.wide() || this.phoneTop!=='session' || this.floatingDraftHeader || !this.phoneChatActionsReady ||
      this.mainDestination(this.phoneTop,this.phoneParam) || this.detailModel.selected.kind!=='session' ||
      Wire.bool(this.detailModel.selected.data(),'assistant')) return '';
    return JSON.stringify([this.activeChild,this.detailModel.scope(),this.detailModel.connectionGeneration(),this.detailModel.target()]);
  }
  private readingHeaderCovered():boolean {
    return this.showSheet || this.spacesShown || this.phoneSettingsShown || this.chatSearchShown || this.chatTitleMenuVisible ||
      this.chatBodyMenuVisible || !!this.messageLift.current || this.chatForward.isPicking(this.detailModel) ||
      this.chatForward.isChoosing(this.detailModel) || this.environment.keyboardHeightPx>0;
  }
  @Builder slimSessionHeader() {
    Row({ space: Tokens.spaceS }) {
      Button({ type: ButtonType.Circle }) {
        SymbolGlyph(Symbols.collapse).fontSize(Tokens.interfaceFontVp(16, this.environment.fontScale)).fontColor([Colors.ink])
      }.width(36).height(36).padding(0)
        .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
        .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.styleEdge || Colors.hairlineGlass, radius: 18 })
        .shadow(PhoneStyle.floatingElevation(this.environment.dark))
        .responseRegion(ButtonStyles.touchRegion(36))
        .accessibilityText(tr(this.phoneAtRoot ? 'conversation_spaces' : 'back'))
        .onClick(() => { if (this.phoneAtRoot) { this.drawerSearching = false; this.spacesShown = true; } else this.phoneBack(); })
        .bindContextMenu(this.backHistory(), ResponseType.LongPress).id(this.phoneAtRoot ? 'shell.spaces' : 'shell.back')
      PhoneSessionHeading({ model: this.detailModel, space: this.phoneSessionSpace, heading: this.routes.phonePageName(), slim: true,
        expand: () => this.agentReadingHeader.reveal(this.readingHeaderOwner) }).layoutWeight(1)
      this.swarmStatus()
      this.sessionMoreButton(true)
    }.width('100%').constraintSize({ minHeight: AgentReadingHeader.slimHeight }).padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: 2, bottom: 2 }).alignItems(VerticalAlign.Center).backgroundColor(Colors.canvas)
  }
  @Computed get floatingDraftHeader(): boolean {
    return this.fullHeightPhone() && this.phoneTop === 'session' && !!this.longDraftIdentity &&
      this.longDraftIdentity === this.activeChild;
  }
  @Computed get floatingProjectHeader(): boolean {
    return this.model.profile.id.length > 0 && !this.wide() && !this.mergedPhone() &&
      this.projectPlace() && !this.phoneTop && !this.projectSearching;
  }
  @Computed get phoneAtRoot():boolean {
    if (this.phoneTop === 'resources' && this.phoneParam === 'health' && !this.wide()) return false;
    const isRootChat = this.phonePath.length === 1 && (this.phoneTop === 'session' || this.phoneTop === 'conversation') &&
      Wire.bool(this.routeRow(this.phoneParam).data(),'navigation_root');
    if (this.mergedPhone() && this.model.section === 1 && this.phoneTop === 'session' && isRootChat) return true;
    return phonePlaceAtRoot(this.model.section,this.phonePath,this.phoneTop === 'conversation' && isRootChat);
  }
  private phonePeer(): boolean {
    if (this.phoneChatsOn()) return false;
    return isPhonePeerMode(this.mergedPhone(), this.phoneAtRoot, this.model.section);
  }
  private compactPeerIndex(): number { return resolveCompactPeerIndex(this.model.section); }
  private openActivity(): void {
    const row = this.model.mainActivityRow();
    if (!row) return;
    this.routes.activityRow = row;
    this.routes.activityVisible = true;
  }
  @Builder allChatsSheet() { SystemThemeScope() {
    PhoneAllChats({ model: this.model, history: this.sidebarTaskHistory, showDirectionBadges: this.showDirectionBadges,
      keyboardCommand: this.chatSearchShown && !this.startSearchInAgents ? this.workstation.listKeyboardCommand : '',
      keyboardSeq: this.chatSearchShown && !this.startSearchInAgents ? this.workstation.listKeyboardSeq : 0,
      onClose:() => this.chatSearchShown = false,
      onOpen:(row:ResourceRow) => this.openPickedChat(row)})
  } }
  @Builder phoneSearch() {
    PhoneConversationSearch({model:this.model,initialAgents:this.startSearchInAgents,
      onCancel:() => this.chatSearchShown = false, onOpen:(row:ResourceRow,hit:string) => this.openPickedChat(row,hit)})
  }
  @Builder selectedPeerMenu(index:number, action: GroupActionSnapshot | undefined) {
    Menu() {
      if (index === 0) {
        MenuItem({content:tr('main_chat')}).onClick(() => { this.stack.clear(); this.openMain(); })
        MenuItem({ content: tr('flow_all_chats'), labelInfo: this.model.allChatsTotal() }).onClick(() => this.showAllChats(false)).id('shell.menu.chats')
        if (this.shellEntryVisible('core/shell.peer-menu', 'core/shell.peer-notifications')) MenuItem({content:tr('inbox_history_link_label')}).onClick(() => { this.openInboxHistory(); }).id('shell.menu.notifications')
        if (this.model.isWeeklyReviewModuleAllowed()) {
          MenuItem({content:tr('weekly_review_title')}).onClick(() => { this.sheets.openWeeklyReviewSheet(); }).id('shell.menu.weekly_review')
        }
        if (action) NewConversationGroupItem({ actions: this.conversationGroupActions, action,
          current: (): boolean => this.sidebarMounted && this.compactPeerIndex() === index })
        MenuItem({content:tr('new_chat')}).onClick(() => this.newConversation())
        if (this.model.eligibleLaunchComputers().length > 1 &&
          this.shellEntryVisible('core/shell.peer-menu', 'core/shell.new-chat-machine')) {
          MenuItemGroup({ header: tr('launch_computer_new_chat_on') }) {
            ForEach(this.model.eligibleLaunchComputers(), (comp: AssistantLaunchComputer) => {
              MenuItem({
                content: comp.name + (comp.isDefault ? ' · ' + tr('launch_computer_default_badge') : '')
              })
                .onClick(() => this.newConversation(comp.id))
                .id('shell.menu.new_chat_machine.' + comp.id)
            }, (comp: AssistantLaunchComputer) => comp.id)
          }
        }
        if (this.model.mainActivityRow() && this.headerMenuEntryVisible('background-activity-menu')) {
          MenuItem({content:tr('background_activity')}).onClick(() => this.openActivity()).id('background-activity-menu')
        }
      } else {
        if (this.model.section === 4) {
          MenuItem({content:tr('agents')}).onClick(() => this.browsePeer(1)).id('shell.menu.agents')
        } else {
          ForEach(['all','needsYou','unread','working'],(value:string) => {
            MenuItem({content:tr(value === 'needsYou' ? 'needs_you' : value === 'unread' ? 'agent_group_unread' : value)})
              .selected(this.agentWorkspace.quickFilter === value).selectIcon(true).onClick(() => this.agentWorkspace.setQuickFilter(value))
          },(value:string) => value)
          ForEach(['avatar','compact','cards','list'],(mode:string) => {
            MenuItem({content:tr('phone_agent_display_'+mode)})
              .selected(this.look.agentDisplay === mode).selectIcon(true)
              .onClick(() => { this.look.setAgentDisplay(mode); }).id('shell.agents.display.'+mode)
          },(mode:string) => mode)
        }
        if (this.shellEntryVisible('core/shell.peer-menu', 'core/shell.search-sessions')) MenuItem({content:tr('search_sessions')}).onClick(() => this.showAllChats(true))
      }
      MenuItem({content:tr('projects')}).selected(this.model.section === 4).selectIcon(true)
        .onClick(() => this.openProjects()).id('shell.menu.projects')
    }
  }
  @Builder placeButton(label:string,index:number,identity:string,action:() => void) {
    if (index === this.compactPeerIndex()) {
      Button(tr(label),{type:ButtonType.Capsule}).width(this.phone.peerSegmentWidth()).constraintSize({minHeight:this.phone.peerSegmentHeight()}).padding({left:this.environment.isCompactSlab ? 4 : 6,right:this.environment.isCompactSlab ? 4 : 6})
        .fontSize(this.phone.peerSegmentFontSize())
        .minFontScale(Tokens.typeMinScale('buttonPrimary'))
        .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
        .fontWeight(600)
        .labelStyle({maxLines:1,minFontSize:11.5,maxFontSize:this.phone.peerSegmentFontSize(),overflow:TextOverflow.Ellipsis})
        .fontColor(Colors.ink).backgroundColor(Color.Transparent).responseRegion({x:0,y:-4,width:'100%',height:this.phone.peerSegmentHeight()+8})
        .accessibilitySelected(true).accessibilityDescription(index===1 && this.waitingAgentCount ? tr('needs_you')+' '+this.waitingAgentCount : '')
        .bindMenu(this.selectedPeerMenu(index, this.conversationGroupActions.actionSnapshot())).id(identity)
    } else {
      Button(tr(label),{type:ButtonType.Capsule}).width(this.phone.peerSegmentWidth()).constraintSize({minHeight:this.phone.peerSegmentHeight()}).padding({left:this.environment.isCompactSlab ? 4 : 6,right:this.environment.isCompactSlab ? 4 : 6})
        .fontSize(this.phone.peerSegmentFontSize())
        .minFontScale(Tokens.typeMinScale('buttonPrimary'))
        .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
        .fontWeight(FontWeight.Normal)
        .labelStyle({maxLines:1,minFontSize:11.5,maxFontSize:this.phone.peerSegmentFontSize(),overflow:TextOverflow.Ellipsis})
        .fontColor(Colors.secondary).backgroundColor(Color.Transparent).responseRegion({x:0,y:-4,width:'100%',height:this.phone.peerSegmentHeight()+8})
        .accessibilitySelected(false).accessibilityDescription(index===1 && this.waitingAgentCount ? tr('needs_you')+' '+this.waitingAgentCount : '')
        .onClick(action).id(identity)
    }
  }
  @Local private compactSwarm: SwarmCompact = new SwarmCompact();
  private swarmOwner(): ClientModel | undefined {
    return this.environment.foreground && this.phoneChatActionsReady &&
      (this.phoneTop === 'session' || this.phoneTop === 'conversation') && this.detailModel.selected.kind === this.phoneTop
      ? this.detailModel : undefined;
  }
  @Computed get compactSwarmKey(): string { return compactSwarmDigest(this.swarmOwner()); }
  @Monitor('compactSwarmKey', 'routes.detailModel')
  syncCompactSwarm(): void { this.compactSwarm.bind(this.swarmOwner()); }
  @Computed get compactSwarmStatus(): SwarmBoardCounts | undefined {
    const owner = this.swarmOwner();
    if (!owner) return undefined;
    if (this.phonePeer() && !this.phone.peerHasRoomForSwarm(compactPinnedExtraCount(this.chatHeaderLayout))) return undefined;
    return this.compactSwarm.counts(owner);
  }
  @Builder swarmStatus() {
    if (this.compactSwarmStatus) {
      PersonaStatusPill({
        identity: 'chat.swarm.status', showDot: true, tone: this.compactSwarmStatus.active ? 'working' : 'neutral',
        label: String(this.compactSwarmStatus.workerCount),
        expansionLabel: tr('swarm_compact_status').replace('{count}', String(this.compactSwarmStatus.workerCount))
          .replace('{state}', tr(this.compactSwarmStatus.active ? 'swarm_state_working' : 'swarm_state_stopped')),
        onExpand: (): void => {
          const owner = this.swarmOwner();
          if (owner) this.compactSwarm.expand(owner);
        }
      })
    }
  }
  private openSwarmWorker(row: ResourceRow): void {
    const owner = this.swarmOwner();
    if (!owner || row.group !== owner.profile.id || row.manager !== owner.profile.manager) return;
    const generation = owner.connectionGeneration(), scope = owner.scope(), source = owner.target();
    void this.openLinkedResource(row, (): boolean => this.swarmOwner() === owner && owner.owns(generation, scope) &&
      owner.target() === source);
  }
  @Local private phone: ShellPhoneNavigation = new ShellPhoneNavigation({
    model: this.model, look: this.look, environment: this.environment,
    detail: (): ClientModel => this.detailModel, phoneTop: (): string => this.phoneTop,
    pinnedCount: (): number => this.pinnedChatActions(this.phoneTop, this.phoneParam).length + (this.compactSwarmStatus ? 1 : 0) + (this.compactPersonaMainMore() ? 1 : 0),
    peerPinnedBaseline: (): number => this.compactPeerPinnedBaseline(),
    topicsPinned: (): boolean => hasPinnedTopicsAction(this.chatHeaderLayout),
    hasCompactMore: (): boolean => this.compactPersonaMainMore(),
    getUIContext: (): UIContext => this.windowUI(), wide: (): boolean => this.wide(),
    phoneAtRoot: (): boolean => this.phoneAtRoot, phonePeer: (): boolean => this.phonePeer(),
    overlayOpen: (): boolean => this.anyOverlayOpen(), spacesShown: (): boolean => this.spacesShown,
    setSpacesShown: (shown: boolean): void => { this.drawerSearching = false; this.spacesShown = shown; },
    moreShown: (): boolean => this.phoneMoreShown,
    setMoreShown: (shown: boolean): void => { this.phoneMoreShown = shown; },
    setMoreDrag: (fraction: number): void => { this.phoneMoreDragFraction = fraction; },
    browsePeer: (index: number): void => this.browsePeer(index),
    menuTime: (): number => this.assistantMenuScope ? this.assistantMenuNow : Date.now(), phoneChatsActive: (): boolean => this.phoneChatsOn()
  });
  @Computed get drawerFraction(): number { return this.phone.drawerFraction; }
  private drawerDrag: boolean = false;
  private drawerWasOpen: boolean = false;
  private startShellPan(event: GestureEvent): void {
    const before = this.phone.drawerFraction;
    this.drawerWasOpen = this.spacesShown;
    this.phone.startPhonePan(event);
    // Probe with bounded travel. Only a drawer changes its fraction; peers need the raw offset.
    const travel = drawerPanTravel(event.offsetX, this.phone.drawerWidth(), this.drawerWasOpen) || event.offsetX;
    this.phone.movePhonePan(travel);
    this.drawerDrag = this.phone.drawerFraction !== before;
    if (!this.drawerDrag && travel !== event.offsetX) this.phone.movePhonePan(event.offsetX);
  }
  private finishShellPan(event: GestureEvent): void {
    if (!this.drawerDrag) { this.phone.endPhonePan(event.offsetX,event.velocityX); return; }
    this.drawerDrag = false;
    const width = this.phone.drawerWidth(), open = this.drawerWasOpen;
    const distance = (open ? -1 : 1) * event.offsetX;
    if (open !== this.spacesShown || !(distance > 0)) { this.phone.endPhonePan(0,0); return; }
    const decision = projectSwipeCommit((open ? width : 0) + event.offsetX, event.velocityX, width, open);
    // Send an endpoint, not a second partially projected drag. The owner retains
    // scope checks, tap blocking, haptics and Motion.drawer's critically damped spring.
    const travel = decision.open === open ? 0 : (open ? -width : width);
    this.phone.endPhonePan(travel, decision.velocity * width);
  }
  @Monitor('routes.spacesShown') drawerStateChanged(): void {
    if (!this.spacesShown && !this.wide()) this.assistantMenuScope = '';
    this.phone.drawerStateChanged();
  }
  private drawerAcceptsTap(): boolean { return this.phone.drawerAcceptsTap(); }
  private anyOverlayOpen(): boolean {
    return hasAnyShellOverlayOpen(this.shellOverlayFlags());
  }
  private phoneLargeTitle(): boolean { return isPhoneLargeTitle(this.phoneTop, this.phoneParam, this.phonePath.length, this.mergedPhone(), this.model.section, this.settingsKind(this.phoneParam)); }
  private safeBottomInsetVp(): number { try { const ui: UIContext = this.windowUI(); return this.environment.safeBottomInsetVp((px: number): number => ui.px2vp(px)); } catch (_) { return this.environment.safeBottomInsetVp(); } }
  @Builder phoneHeader() {
    if (this.readingHeaderOwner) AgentReadingBar({state:this.agentReadingHeader,owner:this.readingHeaderOwner,
      covered:():boolean=>this.readingHeaderCovered(),
      onHeightChange: (h: number) => { if (h > 0 && Math.abs(h - this.phoneHeaderHeight) > 0.5) this.phoneHeaderHeight = h; },
      full:():void=>this.themedPhonePlaces(),slim:():void=>this.slimSessionHeader()})
    else this.themedPhonePlaces()
  }
  @Builder themedPhonePlaces() {
    ShellPhonePlaces({ model: this.model, look: this.look, environment: this.environment,
      session: this.phoneTop === 'session' || !!this.phoneToolParent, compactPlaces: (): void => this.compactPlaces() })
  }
  private rootModuleMenuKind():string {
    if (this.phoneTop==='recordings' && this.meetingOptions.available) return 'recordings';
    if (this.phoneTop==='knowledge_meetings') return 'knowledge';
    if (this.phoneTop==='resources' && this.phoneParam==='knowledge') return 'knowledge';
    if (this.phoneTop==='resources' && this.phoneParam==='inbox') return this.inboxActiveTab==='history' ? '' : 'inbox';
    return this.model.section===2 && !this.phoneTop && this.inboxActiveTab!=='history' ? 'inbox' : '';
  }
  private menuOwner(kind:string):string {
    const query=kind==='knowledge' ? this.knowledgeMenu?.query || '' : '';
    return JSON.stringify([kind,this.model.scope(),this.model.connectionGeneration(),this.model.section,this.phoneTop,this.phoneParam,this.routes.navigationIntent,query]);
  }
  private inboxPermissionOwner():string { return JSON.stringify([this.model.scope(),this.model.connectionGeneration()]); }
  private canComposeFromMenu():boolean { return this.model.connected && this.inboxComposeAvailable && this.inboxComposeScope===this.inboxPermissionOwner(); }
  private menuCurrent(kind:string):boolean {
    return this.rootModuleMenuKind()===kind && !this.spacesShown && this.moduleMenuKind===kind && this.moduleMenuOwner===this.menuOwner(kind);
  }
  @Builder rootModuleMenu() {
    Menu() {
      if (this.moduleMenuKind==='knowledge') {
        MenuItem({content:tr('all')}).selectIcon(true).selected(!this.knowledgeMenu.selected)
          .accessibilitySelected(!this.knowledgeMenu.selected)
          .onClick(()=>{if(this.menuCurrent('knowledge')) this.knowledgeMenu.choose('');}).id('knowledge.filter.all')
        if (this.knowledgeMenu.tags.length) MenuItemGroup({header:tr('knowledge_frequent_tags')}) {
          ForEach(this.knowledgeMenu.tags,(tag:string)=>{
            MenuItem({content:'#'+tag}).selectIcon(true).selected(this.knowledgeMenu.selected===tag)
              .accessibilitySelected(this.knowledgeMenu.selected===tag)
              .onClick(()=>{if(this.menuCurrent('knowledge')) this.knowledgeMenu.choose(tag);}).id('knowledge.filter.'+tag)
          },(tag:string)=>tag)
        }
        if (this.shellEntryVisible('core/knowledge.toolbar', 'core/knowledge.map')) MenuItem({content:tr('ks_map_title')}).onClick(()=>{if(this.menuCurrent('knowledge'))this.knowledgeMenu.map();}).id('knowledge.map')
      } else if (this.moduleMenuKind==='recordings') {
        if (this.meetingOptions.allowsPrivate) MenuItem({content:tr('phone_meeting_private')}).contentFont({size:Tokens.interfaceFontVp(16,this.environment.fontScale)}).selected(this.meetingOptions.marked).selectIcon(true).accessibilitySelected(this.meetingOptions.marked)
          .onClick(()=>{if(this.menuCurrent('recordings'))this.meetingOptions.togglePrivate();}).id('recordings.options.private')
        MenuItemGroup({header:tr('language')}) {
          if (this.meetingOptions.reading) MenuItem({content:tr('loading')}).enabled(false)
          else if (this.meetingOptions.languageAvailable) MenuItem({content:tr('meeting_language_chinese')}).contentFont({size:Tokens.interfaceFontVp(16,this.environment.fontScale)}).selected(true).selectIcon(true).enabled(false)
            .id('recordings.options.language.zh-CN')
          else MenuItem({content:tr('meeting_language_unavailable')}).onClick(()=>{if(this.menuCurrent('recordings'))this.meetingOptions.prepare();})
            .id('recordings.options.language.retry')
        }
        if (this.meetingOptions.inputs.length) MenuItemGroup({header:tr('meeting_input_label')}) {
          MenuItem({content:tr('meeting_input_automatic')}).contentFont({size:Tokens.interfaceFontVp(16,this.environment.fontScale)}).selected(this.meetingOptions.selectedInput<0).selectIcon(true)
            .onClick(()=>{if(this.menuCurrent('recordings'))this.meetingOptions.selectInput(-1);}).id('recordings.options.input.auto')
          ForEach(this.meetingOptions.inputs,(input:MeetingInputChoice)=>{
            MenuItem({content:input.bluetooth ? input.name || tr('meeting_bluetooth_input') : tr('meeting_phone_input')})
              .selected(this.meetingOptions.selectedInput===input.id).selectIcon(true)
              .onClick(()=>{if(this.menuCurrent('recordings'))this.meetingOptions.selectInput(input.id);}).id('recordings.options.input.'+input.id)
          },(input:MeetingInputChoice)=>String(input.id))
        }
      } else if (this.moduleMenuKind==='inbox') {
        // Independent inbox-surface copy. It is intentionally not bound to
        // core/conversation.background-activity: hiding the chat header entry
        // must not remove this inbox module-menu item.
        if (this.model.mainActivityRow()) {
          MenuItem({content:tr('background_activity')}).onClick(() => { if (this.menuCurrent('inbox')) this.openActivity(); })
            .id('inbox-background-activity')
        }
        if (this.model.features.includes('inbox_sources') && this.shellEntryVisible('core/inbox.list-toolbar', 'core/inbox.sources')) MenuItem({content:tr('phone_inbox_sources')})
          .onClick(()=>{if(this.menuCurrent('inbox') && this.model.connected && this.model.features.includes('inbox_sources'))this.openSettings('phone_inbox_sources');})
          .id('inbox.more.sources')
        if (this.model.mailModuleAllowed() && this.shellEntryVisible('core/inbox.list-toolbar', 'core/inbox.compose')) MenuItem({content:tr('mail_compose')}).enabled(this.canComposeFromMenu())
          .onClick(()=>{if(this.menuCurrent('inbox') && this.canComposeFromMenu())this.inboxComposeRevision++;}).id('inbox.more.compose')
        MenuItem({content:tr('refresh')}).enabled(this.model.connected)
          .onClick(()=>{if(this.menuCurrent('inbox') && this.model.connected)this.inboxRefreshRevision++;}).id('inbox.more.refresh')
      }
    }
  }
  private openModuleMenu(kind:string,owner:string):void {
    if (this.spacesShown || this.rootModuleMenuKind()!==kind || this.menuOwner(kind)!==owner) return;
    this.moduleMenuKind=kind;this.moduleMenuOwner=owner;
    if (kind==='recordings') this.meetingOptions.prepare();
    this.moduleMenuShown=true;
  }
  private closeModuleMenu(owner:string):void {
    if (this.moduleMenuOwner===owner) this.moduleMenuShown=false;
  }
  @Builder phoneModuleMore(kind:string,owner:string) {
    Button({type:ButtonType.Circle}) {
      Row({space:3}) {
        ForEach([0,1,2], (_dot:number) => {
          Circle().width(3.5).height(3.5).fill(Colors.ink)
        }, (dot:number) => String(dot))
      }
    }.width(PhoneStyle.bar).height(PhoneStyle.bar).padding(0)
      .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
      .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.environment.dark),radius:PhoneStyle.bar/2})
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .accessibilityText(tr(kind==='recordings' ? 'meeting_start_options' : 'more'))
      .id(kind==='recordings' ? 'recordings.options' : kind==='knowledge' ? 'knowledge.filters' : 'inbox.more')
      .onClick(()=>this.openModuleMenu(kind,owner))
      .bindMenu(this.moduleMenuShown && this.moduleMenuKind===kind && this.moduleMenuOwner===owner,this.rootModuleMenu,
        {placement:Placement.BottomRight,onDisappear:()=>this.closeModuleMenu(owner)})
  }
  private compactPaletteOnRight(): boolean {
    return this.phonePeer() || this.projectPlace() && (!this.phoneTop || this.phoneTop === 'project' || this.phoneTop === 'project_tree') || this.mergedPhone() && this.phoneAtRoot && (this.model.section === 0 || this.model.section === 1 && !this.phoneTop);
  }
  private compactTopicsReserve(): number {
    const owner = this.detailModel;
    if (this.phoneTop !== 'conversation' || owner.selected.kind !== 'conversation') return 0;
    const convId = owner.selected.session || owner.selected.id;
    const groupId = owner.profile.id || (owner.demo ? 'demo' : '');
    return convId && (hasPinnedTopicsAction(this.chatHeaderLayout) || conversationTopicsStore.cell(groupId, convId).badge.shown)
      ? (this.environment.isCompactSlab ? 38 : Tokens.controlBar) : 0;
  }
  private compactSessionTitlePadding(): Padding {
    const paletteOnRight = this.compactPaletteOnRight();
    const topicsReserve = this.compactTopicsReserve();
    const rawPinned = this.pinnedChatActions(this.phoneTop, this.phoneParam).length;
    const pinnedCount = Math.max(0, rawPinned - (topicsReserve > 0 && hasPinnedTopicsAction(this.chatHeaderLayout) ? 1 : 0));
    return compactSessionTitlePadding({ action: this.phone.sessionActionSize(), gap: this.phone.compactChromeGap(), minTouch: Tokens.touch, minSpace: Tokens.spaceS, width: this.phone.phoneWidth, horizontalPadding: this.phone.compactBarHorizontalPadding(), pinnedCount, hasScreenAction: !paletteOnRight && !!this.selectedComputer() && this.screenEntryVisible() && (this.detailModel.selected.kind === 'session' || this.detailModel.selected.kind === 'conversation'), swarm: !!this.compactSwarmStatus, extraTrailingAction: paletteOnRight && this.startActionInTitle() ? (this.phonePeer() ? this.phone.peerActionSize() : PhoneStyle.bar) : 0, topicsReserve });
  }
  private compactTitleSidePadding(): number { return Math.max(PhoneStyle.bar, this.phone.peerActionSize()) + this.phone.compactChromeGap() + (this.compactSwarmStatus ? 56 : 0); }
  private compactPeerSegmentPadding(): Padding { return resolveCompactPeerSegmentPadding(this.phone.peerSegmentFitsCentered(), this.phone.peerActionSize(), this.phone.compactChromeGap(), this.phone.peerTrailingChromeWidth()); }
  private compactPeerSwarmReserved(): boolean {
    if (!this.phone.peerHasRoomForSwarm(compactPinnedExtraCount(this.chatHeaderLayout))) return false;
    return !!this.compactSwarmStatus ||
      (this.phonePeer() && this.detailModel.selected.kind === 'conversation' && this.compactSwarm.hasPeerSwarm(this.detailModel));
  }
  private compactPeerPinnedBaseline(): number {
    return 1 + compactPinnedExtraCount(this.chatHeaderLayout) + (this.compactPeerSwarmReserved() ? 1 : 0);
  }
  private compactPersonaMainMore(): boolean { return this.compactPaletteOnRight() && this.compactChatMenu(this.phoneTop) && this.phoneTop === 'conversation' && this.mainDestination(this.phoneTop, this.phoneParam); }
  @Builder compactPlaces() {
    Column() {
      Stack({ alignContent: Alignment.Center }) {
        if (this.phonePeer()) {
          Row() {
            ShellPeerSegment({ phone: this.phone, environment: this.environment, peer: this.compactPeerIndex(),
              waitingAgentCount: this.waitingAgentCount,
              persona: (): void => this.placeButton('phone_assistant_title', 0, 'shell.persona', (): void => this.browsePeer(0)),
              agents: (): void => this.placeButton('agents', 1, 'shell.agents', (): void => this.browsePeer(1)) })
          }.width('100%').justifyContent(FlexAlign.Center).padding(this.compactPeerSegmentPadding())
        } else if ((this.phoneTop === 'session' || this.phoneToolParent) && this.activeChild === this.childKey(this.phoneTop,this.phoneParam) && this.targetReady(this.phoneTop,this.phoneParam)) {
          Row() {
            PhoneSessionHeading({model:this.detailModel,space:this.phoneSessionSpace,heading:this.routes.phonePageName(),
              onSheetChange:(shown:boolean) => this.agentReadingHeader.overlay(this.readingHeaderOwner,'info',shown)})
          }.width('100%').padding(this.compactSessionTitlePadding())
        } else if (this.phoneTop && !this.phoneLargeTitle()) {
          Text(this.routes.phonePageName()).width('100%').padding(this.phoneTop === 'conversation' ? this.compactSessionTitlePadding() : { left: this.compactTitleSidePadding(), right: this.compactTitleSidePadding() })
            .fontSize(Tokens.typeSize('navTitle',this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('navTitle'))
            .maxFontScale(Tokens.typeMaxScale('navTitle'))
            .fontWeight(FontWeight.Bold).fontColor(Colors.ink)
            .textAlign(TextAlign.Center).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
            .hitTestBehavior(HitTestMode.None)
        }
        Row({space: this.phone.compactChromeGap()}) {
          ForEach([this.phoneAtRoot ? 'root' : 'back'],(role:string) => {
            if (role === 'root') {
              if (this.phonePeer()) {
                Button({type:ButtonType.Circle}) {
                  Stack({alignContent: Alignment.BottomEnd}) {
                    Image(this.look.avatarUri || $r('app.media.phone_persona_face')).width(this.phone.peerActionSize()).height(this.phone.peerActionSize())
                      .objectFit(ImageFit.Cover).borderRadius(this.phone.peerActionSize()/2)
                    if (this.shellHasInboxAction || this.waitingPersonaCardsCount > 0) Circle().width(12).height(12).fill(Colors.needs)
                      .stroke(Colors.canvas).strokeWidth(2).offset({x:-4,y:-4}).accessibilityLevel('no')
                  }
                }.width(this.phone.peerActionSize()).height(this.phone.peerActionSize()).padding(0).backgroundColor(Color.Transparent).flexShrink(0)
                  .responseRegion(ButtonStyles.touchRegion(this.phone.peerActionSize()))
                  .accessibilityText(tr('conversation_spaces'))
                  .onClick(() => { this.drawerSearching = false; this.spacesShown = true; }).id('shell.spaces')
              } else {
                PhoneIconButton({symbol:this.phoneChatsOn() ? 'navigationHistory' : Symbols.spaces,label:tr(this.phoneChatsOn() ? 'phone_chats_history' : 'conversation_spaces'),identity:'shell.spaces',
                  action:() => { this.drawerSearching = false; this.spacesShown = true; }})
              }
            } else {
              PhoneIconButton({symbol:'navigationBack',label:tr('back'),identity:'shell.back',controlDiameter:this.phoneTop === 'session' || this.phoneToolParent ? this.phone.sessionActionSize() : PhoneStyle.bar,action:() => this.phoneBack()})
                .bindContextMenu(this.backHistory(),ResponseType.LongPress)
            }
          },(role:string) => role)
          Blank().layoutWeight(1).hitTestBehavior(HitTestMode.None)
          this.swarmStatus()
          if (this.compactPaletteOnRight()) {
            Row({ space: this.phone.compactChromeGap() }) {
              if (this.phonePeer() && this.compactPeerIndex() === 0 || this.phoneTop === 'conversation') {
                this.placedChatTitleActions(this.phoneTop, this.phoneParam, this.phone.peerActionSize())
              }
              if (this.startActionInTitle()) {
                PhoneIconButton({symbol: this.phonePeer() || this.model.section === 0 ? Symbols.edit : Symbols.plus, label: tr(this.model.section === 0 ? 'new_chat' : 'new_agent'), identity:'shell.new', controlDiameter:this.phonePeer() ? this.phone.peerActionSize() : PhoneStyle.bar, action:() => {
                  if (this.startActionInTitle()) this.routes.startFromPlace();
                }})
                  .responseRegion(ButtonStyles.touchRegion(this.phonePeer() ? this.phone.peerActionSize() : PhoneStyle.bar))
              }
              if (this.compactPersonaMainMore()) { this.compactSessionMore() }
            }.alignItems(VerticalAlign.Center).flexShrink(0)
          } else if (this.compactChatMenu(this.phoneTop) && !this.mainDestination(this.phoneTop,this.phoneParam)) {
            Row({ space: this.phone.compactChromeGap() }) {
              this.placedChatTitleActions(this.phoneTop, this.phoneParam, this.phone.sessionActionSize())
              if (this.selectedComputer() && this.screenEntryVisible() &&
                (this.detailModel.selected.kind === 'session' || this.detailModel.selected.kind === 'conversation')) {
                PhoneIconButton({
                  symbol: $r('sys.symbol.display'),
                  label: tr(this.inChatScreenOpen ? 'in_chat_screen_close' : 'in_chat_screen_open'),
                  tint: this.inChatScreenOpen ? Colors.link : Colors.ink,
                  identity: 'chat.title.screen',
                  controlDiameter: this.phone.sessionActionSize(),
                  action: () => {
                    const comp = this.selectedComputer();
                    if (comp) this.openInChatScreen(comp);
                  }
                })
              }
              this.compactSessionMore()
            }.alignItems(VerticalAlign.Center).flexShrink(0)
          } else if (this.phoneTop === 'resources' && this.phoneParam === 'todo') {
            PhoneIconButton({symbol:Symbols.plus, label:tr('phone_todo_new'), tint:Colors.link, identity:'todos.add',
              action:() => { if (this.activeChild===this.childKey('resources','todo')) this.todoCreateRevision++; }})
          } else if (this.rootModuleMenuKind()) {
            ForEach([this.rootModuleMenuKind()],(kind:string) => {
              this.phoneModuleMore(kind,this.menuOwner(kind))
            },(kind:string) => this.menuOwner(kind))
          } else if (this.activeChild && this.destinationMenuItems(this.shownName, this.shownParam).length) {
            this.destinationMenus(this.shownName, this.shownParam)
          }
        }.width('100%').alignItems(VerticalAlign.Center).hitTestBehavior(HitTestMode.Transparent)
      }.width('100%').constraintSize({minHeight:50}).padding({left:this.phone.compactBarHorizontalPadding(),right:this.phone.compactBarHorizontalPadding(),top:this.phonePeer() || this.phoneTop === 'session' || this.phoneToolParent ? 2 : 3,
        bottom:this.phoneTop === 'session' || this.phoneToolParent ? 6 : 3})
      if ((this.phoneTop === 'session' || this.phoneToolParent) && this.activeChild && this.targetReady(this.phoneTop,this.phoneParam) && this.detailModel.selected.machine) {
        SessionSpaceTabs({space:this.phoneSessionSpace,model:this.detailModel,
          onSheetChange:(shown:boolean) => this.agentReadingHeader.overlay(this.readingHeaderOwner,'siblings',shown),onOpenSpace:(key:string) => this.routes.openSessionSpace(key),onPick:(key:string,from:string,id:string) => this.routes.switchSessionTab(key,from,id)})
      }
      if (this.phoneLargeTitle()) Text(this.routes.phonePageName())
        .fontSize(Tokens.typeSize('largeTitle',this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('largeTitle'))
        .maxFontScale(Tokens.typeMaxScale('largeTitle'))
        .fontWeight(FontWeight.Bold).fontColor(Colors.ink)
        .width('100%').maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}).padding({left:PhoneStyle.page,right:PhoneStyle.page,top:4,bottom:8}).id('shell.page_title')
    }.width('100%').backgroundColor(this.floatingProjectHeader || this.floatingDraftHeader ? Color.Transparent :
      this.compactHeaderUsesCanvas() ? Colors.canvas : Colors.grouped)
      .onAreaChange((_old: Area, area: Area) => {
        const h = Number(area.height);
        if (h > 0 && Math.abs(h - this.phoneHeaderHeight) > 0.5) this.phoneHeaderHeight = h;
      })
  }
  private compactHeaderUsesCanvas(): boolean {
    return compactHeaderUsesCanvas(this.phonePeer(), this.model.section, this.phoneTop, !!this.phoneToolParent);
  }
  private phoneHeaderVisible(): boolean {
    return isPhoneHeaderVisible(this.wide(), this.phoneTop, this.model.section, this.agentSearching, this.projectPlace(), this.projectSearching);
  }
  @Builder phoneTopScrollScrim(surface: string = 'auto') {
    ShellTopScrim({ canvas: topScrimUsesCanvas(surface, this.compactHeaderUsesCanvas()), dark: this.environment.dark })
  }
  @Builder backHistory() {
    Menu() {
      ForEach(this.routes.parentIndexes(),(i:number) => {
        MenuItem({content:this.routes.destinationTitleText(this.stack.getAllPathName()[i],this.stack.getParamByIndex(i) || '')})
          .onClick(() => { if (i < this.stack.size()-1) { this.stack.popToIndex(i); this.savePath(); } }).id('shell.back.level')
      },(i:number) => String(i))
      if (this.model.section === 1 || this.model.section === 4) MenuItem({content:tr(this.model.section === 4 ? 'projects' : 'agents')})
        .onClick(() => { this.stack.clear(); this.savePath(); }).id('shell.back.root')
    }
  }
  @Computed get waitingAgentCount():number {
    const bound=this.agentWorkspace.isBoundTo(this.model);
    return this.model.agentsNeedsYouTotal((row:ResourceRow, space:string) => bound && this.agentWorkspace.isMuted(row,space));
  }
  @Computed get waitingPersonaCardsCount():number {
    return this.model.personaCardsTotal();
  }
  @Monitor('model.ready', 'model.mainId', 'model.mainMachineId', 'model.connected') mainAvailabilityChanged(): void {
    this.ensureMainDestination();
    if (this.model.ready && this.model.connected && !this.wide()) this.routes.ensureAgentWorkspace();
  }
  private postureScroll: PostureScrollContinuity = new PostureScrollContinuity();
  private activePostureScrollTarget(): ContinuationTarget | undefined {
    const owner = this.detailModel, row = owner.selected;
    if (!row || (row.kind !== 'conversation' && row.kind !== 'session')) return undefined;
    const sessionId = row.session || row.id, profileScope = owner.demo ? 'demo' : owner.profile.id;
    return row.machine && sessionId && profileScope ? { profileScope, managerId: owner.demo ? '' : owner.profile.manager, demoMode: owner.demo, routeKind: row.kind, machineId: row.machine, sessionId } : undefined;
  }
  private restorePostureContinuity(selectedKey: string, draftText: string): void {
    const owner = this.detailModel;
    const saved = this.postureScroll.consume({ profileScope: owner.demo ? 'demo' : owner.profile.id, managerId: owner.demo ? '' : owner.profile.manager, demoMode: owner.demo });
    const sameChat = owner.isChat() && (!selectedKey || (owner.selected?.key() || '') === selectedKey);
    if (draftText && saved && sameChat && !owner.draftLoading && !owner.draft) owner.updateDraft(draftText);
    else if (draftText && saved && !owner.draft && (!sameChat || owner.draftLoading)) owner.setPendingContinuationDraft(saved.target.profileScope, saved.target.machineId, saved.target.sessionId, draftText, saved.target.managerId);
  }
  @Local private workstation: ShellWorkstation = new ShellWorkstation({
    model: (): ClientModel => this.model, detailModel: (): ClientModel => this.detailModel,
    ui: (): UIContext => this.windowUI(), environment: this.environment,
    floatWindow: this.floatWindow, desktopStatusBar: this.desktopStatusBar,
    phoneWidth: (): number => this.phone.phoneWidth, phoneHeight: (): number => this.phone.phoneHeight,
    narrowFullscreen: (): boolean => this.narrowFullscreen,
    clearPhoneHeaderHeight: (): void => { this.phoneHeaderHeight = 0; },
    clearNarrowFullscreen: (): void => { this.narrowFullscreen = false; this.environment.setComputerImmersive(false); },
    shownName: (): string => this.shownName, openPersona: (): void => this.openSpace('persona'),
    ensureMainDestination: (force?: boolean): void => this.ensureMainDestination(force),
    capturePostureScroll: (): [string, number] => this.postureScroll.capture(this.activePostureScrollTarget()),
    restorePostureContinuity: (selectedKey: string, draftText: string): void => this.restorePostureContinuity(selectedKey, draftText),
    clearPostureScroll: (): void => this.postureScroll.clear(),
    sidebarMounted: (): boolean => this.sidebarMounted, stackEmpty: (): boolean => this.stack.size() === 0,
    screenRow: (): ResourceRow | undefined => this.inChatScreenRow || this.selectedComputer(),
    relayRows: (): ResourceRow[] => this.foldRelayRows(),
    openPickedChat: (row: ResourceRow): void => this.openPickedChat(row),
    openRow: (row: ResourceRow): void => this.openRow(row),
    keyName: (keyCode: number): string => resolveIndexShortcutKeyName(keyCode),
    textInputFocused: (): boolean => this.environment.hasActiveTextInput || this.agentSearching || this.projectSearching || this.drawerSearching || this.showSheet,
    listActive: (): boolean => this.isListShortcutContextActive(),
    paletteOpen: (): boolean => this.quickPaletteOpen,
    toggleShortcutHud: (): void => this.toggleShortcutHud(),
    openQuickPalette: (): void => this.openQuickPalette(),
    search: (): void => this.showAllChats(this.peer() === 1 || this.projectPlace()),
    startFromPlace: (): void => this.routes.startFromPlace(),
    openXiaoYiQuick: (): void => this.routes.openXiaoYiQuick(),
    dismissTopOverlay: (): boolean => this.dismissTopOverlay()
  });
  private get activeFoldLayout(): FoldAdaptiveLayout { return this.workstation.activeFoldLayout; }
  private get hoverSplit(): HoverFlexLayout { return this.workstation.hoverSplit; }
  private get cockpitBudget(): ThreePaneBudget { return this.workstation.cockpitBudget; }
  private async interruptSessionFromWorkbench(row: ResourceRow): Promise<void> {
    await runInterruptSessionFromWorkbench(this.model, row, () => this.workbenchInterruptKey, (k: string) => { this.workbenchInterruptKey = k; });
  }
  private wide(): boolean { return this.workstation.wide(); }
  private rail(): boolean { return isRailMode(this.wide(), this.cockpitBudget.collapsedRail); }
  private showFoldInspector(): boolean { return this.workstation.showFoldInspector(); }
  private toggleFoldInspector(): void { this.workstation.toggleFoldInspector(); }
  private expandRail(): void { this.workstation.expandRail(); }
  private foldRelayRows(): ResourceRow[] {
    return (this.model.directoryReady && this.model.directorySessions.length ? this.model.directorySessions : this.model.sessions).filter((row: ResourceRow) => {
      if (row.kind !== 'session') return false;
      const data = row.data();
      return !Wire.bool(data, 'archived') && !Wire.bool(data, 'assistant') && !Wire.bool(data, 'hidden_by_directory');
    });
  }
  private toggleShortcutHud(): void {
    if (!this.model.profile.id) return;
    if (this.shortcutHudOpen) {
      Haptics.tap();
      this.shortcutHudOpen = false;
      return;
    }
    if (this.quickPaletteOpen) this.quickPaletteOpen = false;
    if (this.hasCompetingModalOverlay()) return;
    Haptics.selection();
    this.shortcutHudOpen = true;
  }
  private isListShortcutContextActive(): boolean {
    if (this.hasCompetingModalOverlay()) return false;
    if (this.chatSearchShown && !this.startSearchInAgents) return true;
    if (this.wide()) {
      return this.workstation.focusedPane === 'master' || this.shownName === 'resources';
    }
    if (this.shownName === 'resources') return true;
    return !this.phoneTop && (this.model.section === 1 || this.model.section === 2 || this.model.section === 5);
  }
  @Monitor('routes.detailModel', 'routes.detailModel.selected', 'routes.detailModel.draftLoading', 'routes.detailModel.connected', 'workstation.foldWorkbenchTab')
  onDetailDraftReadyForDrop(): void {
    const owner = this.detailModel; const sel = owner.selected;
    if (sel && canPublishMainSelection(owner.connected, owner.demo, owner.profile.id, owner.isChat(), sel.machine || '', sel.session || sel.id || '')) this.floatWindow.publishMainSelection(owner.scope(), owner.profile.id, sel.machine || '', sel.session || sel.id, sel.title || '', this.workstation.foldWorkbenchTab);
    this.workstation.flushPendingDropSnippet(); this.tryDrainPendingDrops(true);
  }
  @Monitor('environment.foldStatus', 'environment.foldDisplayMode', 'environment.creaseHeightPx', 'model.connected', 'model.sessions', 'model.directorySessions')
  syncHoverDeckDecisions(): void {
    if (this.hoverSplit.active && this.model.profile.id && (this.model.connected || this.model.demo)) {
      this.hoverDecisions.reload(this.model).catch(() => {});
    }
  }

  private hasCompetingModalOverlay(): boolean {
    return hasCompetingShellModalOverlay(this.shellOverlayFlags());
  }
  private shellOverlayFlags(): ShellOverlayFlags {
    return {
      phoneSettingsShown: this.phoneSettingsShown, activityVisible: this.routes.activityVisible, readerShown: this.readerShown, directionPermissionsVisible: this.routes.directionPermissionsVisible,
      spacesShown: this.spacesShown, showSheet: this.showSheet, chatSearchShown: this.chatSearchShown, quickPaletteOpen: this.quickPaletteOpen, shortcutHudOpen: this.shortcutHudOpen,
      agentSearching: this.agentSearching, projectSearching: this.projectSearching, chatForwardChoosing: this.chatForward.isChoosing(this.detailModel),
      starredSheetShown: this.sheets.starredSheetShown, exportSheetShown: this.sheets.exportSheetShown, archivedSheetShown: this.sheets.archivedSheetShown,
      standingAuthSheetShown: this.sheets.standingAuthSheetShown, fullSearchSheetShown: this.sheets.fullSearchSheetShown, autoChatsSheetShown: this.sheets.autoChatsSheetShown,
      spacesSheetShown: this.sheets.spacesSheetShown, directionsSheetShown: this.sheets.directionsSheetShown, weeklyReviewSheetShown: this.sheets.weeklyReviewSheetShown,
      urgentCallOverlayVisible: this.urgentCalls.overlayVisible, pushInterceptsSheetShown: this.sheets.pushInterceptsSheetShown, ownerApprovalSheetShown: this.sheets.ownerApprovalSheetShown,
      storageUsageSheetShown: this.sheets.storageUsageSheetShown, topicsSheetShown: this.sheets.topicsSheetShown, closeSpaceSheetOpen: this.sheets.closeSpaceSheetOpen,
      tokenUsageOpen: this.sheets.tokenUsageOpen, navigationOrderSheetShown: this.sheets.navigationOrderSheetShown, extensionConversationOpen: this.extensionConversation.visible,
      phoneMoreShown: this.phoneMoreShown, chatTitleMenuVisible: this.chatTitleMenuVisible, chatBodyMenuVisible: this.chatBodyMenuVisible,
      moduleMenuShown: this.moduleMenuShown, messageLiftActive: !!this.messageLift.current
    };
  }
  private openQuickPalette(): void {
    if (!this.model.profile.id || this.hasCompetingModalOverlay()) return;
    if (this.chatSearchShown) this.chatSearchShown = false;
    if (this.chatTitleMenuVisible || this.chatBodyMenuVisible) this.dismissChatActions();
    Haptics.selection();
    this.quickPaletteOpen = true;
  }
  private async executeQuickCommand(entry: QuickCommandEntry): Promise<void> {
    this.quickPaletteOpen = false;
    return executeShellQuickCommand(entry, {
      model: () => this.model, environment: () => this.environment, liveView: () => this.liveView,
      openPickedChat: (row: ResourceRow): void => this.openPickedChat(row), openSpace: (space: string): void => this.openSpace(space),
      openComputers: (): void => this.routes.routeOverview('resources', 'computers'),
      supportsWorkbench: (): boolean => this.wide() && this.activeFoldLayout.supportsInspector,
      toggleInspector: (): void => this.toggleFoldInspector(), switchWorkbenchTab: (tab: number): void => this.workstation.switchFoldWorkbenchTab(tab),
      openTokenUsage: (): void => { this.sheets.tokenUsageOpen = true; }, openXiaoYi: (): void => this.routes.openXiaoYiQuick(),
      liveViewPublished: (): void => { Haptics.success(); toastCenter.success(tr('live_view_published_toast')); },
      openNotificationSettings: (): void => this.openSettings('notifications'),
      openStarred: (): void => { this.sheets.starredSheetShown = true; }, openArchived: (): void => { this.sheets.archivedSheetShown = true; },
      exportChat: (): void => this.openChatExport(), openStandingAuth: (): void => { this.sheets.standingAuthSheetShown = true; },
      openFullSearch: (): void => { this.sheets.fullSearchSheetShown = true; }, openAllChats: (): void => { this.sheets.autoChatsSheetShown = true; },
      openSpaces: (): void => { this.sheets.spacesSheetShown = true; }, openDirections: (): void => { this.sheets.directionsSheetShown = true; },
      openInboxHistory: (): void => this.openInboxHistory(), openPushIntercepts: (): void => { this.sheets.pushInterceptsSheetShown = true; },
      openOwnerApproval: (): void => { this.sheets.ownerApprovalSheetShown = true; }, openStorageMap: (): void => { this.sheets.storageUsageRow = undefined; this.sheets.storageUsageSheetShown = true; }
    });
  }
  private paletteEntryVisible(): boolean {
    return regionActionVisibility(this.model.publicPlacementRead, this.placementFormFactor(),
      'core/navigation.sidebar-header', 'core/navigation.quick-palette') !== 'hidden';
  }
  @Builder quickPaletteButton(diameter: number = PhoneStyle.bar, compactWide: boolean = false) {
    if (this.paletteEntryVisible()) {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(Symbols.search)
        .fontSize(compactWide ? '16vp' : String(Math.round(18 * diameter / PhoneStyle.bar)) + 'vp')
        .fontColor([this.quickPaletteOpen ? Colors.link : Colors.ink])
    }.width(diameter).height(diameter).padding(0).flexShrink(0).responseRegion(ButtonStyles.touchRegion(diameter))
      .backgroundColor(this.quickPaletteOpen ? Colors.selection : (Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface))
      .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.quickPaletteOpen ? Colors.link : PhoneStyle.floatingBorder(this.environment.dark), radius: diameter / 2 })
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .accessibilityText(tr('quick_palette_title')).bindTips(tr('quick_palette_title'))
      .onClick(() => this.openQuickPalette()).id('shell.quick.palette')
    }
  }
  @Builder quickPaletteSheet() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        QuickCommandSheet({
          model: this.model,
          placementFormFactor: this.placementFormFactor(),
          promptDraftVisible: this.detailModel === this.model &&
            (this.shownName === 'conversation' || this.shownName === 'session') && this.targetReady(this.shownName, this.shownParam),
          showWorkbench: this.wide() && this.activeFoldLayout.supportsInspector,
          showLiveView: this.liveView.enabled,
          showExportChat: this.detailModel.isChat() && this.detailModel.messages.length > 0,
          showShortcuts: this.wide(),
          autoFocus: this.wide(),
          onSelectEntry: (entry: QuickCommandEntry) => this.executeQuickCommand(entry),
          onClose: () => { this.quickPaletteOpen = false; }
        })
      }
    }
  }
  private openChatExport(): void {
    if (!this.detailModel.isChat()) return;
    this.sheets.exportSheetShown = true;
  }
  private openStarredOriginal(star: StarredSnapshot): void {
    this.sheets.starredSheetShown = false;
    this.openPickedChat(resolveStarredRowForOpen(star, this.model), star.item_id);
  }
  private async forkCurrentChat(): Promise<void> {
    await runForkCurrentChat(
      this.detailModel,
      (owner: ClientModel, gen: number, scope: string, key: string): boolean => this.detailModel === owner && owner.owns(gen, scope) && owner.selected.key() === key,
      (): string => this.forkSessionTarget,
      (k: string): void => { this.forkSessionTarget = k; },
      (owner: ClientModel, gen: number, scope: string): boolean => !!this.detailModel && this.detailModel === owner && owner.owns(gen, scope),
      (row: ResourceRow): void => this.openPickedChat(row)
    );
  }
  @Builder autoChatsSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      AutoConversationsSheet({ model: this.model, history: this.sidebarTaskHistory, showDirectionBadges: this.showDirectionBadges,
        onOpen: (row: ResourceRow) => {
          this.sheets.autoChatsSheetShown = false;
          this.openPickedChat(row);
        },
        onClose: () => { this.sheets.autoChatsSheetShown = false; }
      })
    }
  }
  private returnToActiveVoiceChat(): void {
    const target = activeVoiceTarget(this.deviceState, this.model);
    if (target) this.openPickedChat(target);
  }
  private openTerminalsFor(machine?: ResourceRow): void {
    const chosen = machine && machine.id
      ? machine
      : this.model.machines.find((m: ResourceRow): boolean => this.launch.agentMachineOnline(m)) || this.model.machines[0] || new ResourceRow();
    if (!chosen.id) return;
    this.sheets.terminalsMachine = chosen;
    this.sheets.terminalsSheetOpen = true;
  }
  private async exitDemoMode(): Promise<void> {
    if (!this.model.demo) return;
    this.spacesShown = false; this.phoneSettingsShown = false; this.showSheet = false; this.stack.clear();
    await this.model.forgetProfile('demo').catch(() => {});
  }
  @Builder topicsSheetContent() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        ConversationTopicsSection({
          model: this.detailModel,
          conversationId: this.sheets.topicsConversationId || this.detailModel.selected.session || this.detailModel.selected.id,
          onJumpMessage: (itemId: string) => {
            this.sheets.topicsSheetShown = false;
            if (itemId) this.openPickedChat(this.detailModel.selected, itemId);
          },
          onOpenTodo: (row: ResourceRow) => {
            this.sheets.topicsSheetShown = false;
            this.openLinkedResource(row);
          },
          onClose: () => { this.sheets.topicsSheetShown = false; }
        })
      }
    }
  }
  private readonly dockFilter: KeyboardDockFilter = new KeyboardDockFilter();
  private dockTimer: number = -1;
  private dockHidden: boolean = false;
  @Local private dockHeightPx: number = 0;
  @Local private heldViewportVp: number = 0;
  @Monitor('environment.windowWidthPx', 'environment.windowHeightPx', 'environment.foldStatus', 'environment.foldDisplayMode', 'environment.foreground')
  private resetDockViewport(): void {
    this.dockFilter.reset(this.environment.windowHeightPx);
    this.sampleDockHeight();
  }
  @Monitor('environment.keyboardHeightPx', 'environment.activeTextInputCount')
  private sampleDockHeight(): void {
    if (this.dockTimer !== -1) clearTimeout(this.dockTimer);
    this.dockTimer = -1;
    const env = this.environment, now = Date.now();
    this.dockHeightPx = this.dockHidden || !env.foreground ? this.dockFilter.update(0, now, true) :
      this.dockFilter.observe(env.keyboardHeightPx, now, env.activeTextInputCount > 0, this.getUIContext().px2vp(env.keyboardHeightPx));
    this.heldViewportVp = this.dockFilter.heldViewportVp;
    if (!this.dockFilter.pending) return;
    this.dockTimer = setTimeout((): void => this.sampleDockHeight(), this.dockFilter.remainingMs(now));
  }
  private phoneBottomBarRoom(): number {
    if (this.wide()) return 0;
    const room = (this.phoneChats && this.phoneChatsBarOn && this.phoneChatsBarOn()) ? this.phoneChats.tabBarHeightVp() : computePhoneBottomBarRoomVp(this.look.phoneNavigation, this.dockHeightPx, false);
    // RESIZE already owns the IME inset. Hold only space actually returned by
    // the window on either side of IME zero, never a second keyboard-height inset.
    if (!this.heldViewportVp) return room;
    const expansion = Math.max(0, this.phone.phoneHeight - this.heldViewportVp);
    return room + Math.min(expansion, this.getUIContext().px2vp(this.dockHeightPx));
  }
  private dismissTopOverlay(): boolean {
    if (this.extensionConversation.visible) { this.extensionConversation.dismiss(); return true; }
    if (this.routes.directionPermissionsVisible) { this.routes.directionPermissionsVisible = false; return true; }
    if (this.messageLift.dismiss() || this.closeForwardNavigation()) return true;
    if (this.chatTitleMenuVisible || this.chatBodyMenuVisible) { this.dismissChatActions(); return true; }
    if (this.moduleMenuShown) { this.moduleMenuShown = false; return true; }
    if (this.shortcutHudOpen) { this.shortcutHudOpen = false; return true; }
    if (this.quickPaletteOpen) { this.quickPaletteOpen = false; return true; }
    if (this.sheets.dismissChatSheet()) return true;
    if (this.phoneChats.editingBar) { this.phoneChats.cancelBarEdit(); return true; }
    if (this.phoneChats.activeMoreShown) { this.phoneChats.activeMoreShown = false; return true; }
    if (this.phoneMoreShown) { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; return true; }
    if (this.sheets.dismissWorkspaceSheet()) return true;
    if (this.urgentCalls.overlayVisible) { if (this.urgentCalls.phase === 'ringing') this.urgentCalls.declineCall().catch(() => {}); else this.urgentCalls.minimize(); return true; }
    if (this.sheets.dismissUtilitySheet()) return true;
    if (this.routes.activityVisible) { this.routes.activityVisible = false; this.routes.activityRow = undefined; return true; }
    if (this.readerShown) { this.routes.clearReader(); return true; }
    if (this.showSheet) { if (this.sheetKind === 'newagent' && this.agentPanel) this.launch.closeAgentPanel(); else if (!this.creatingAgent) this.showSheet = false; return true; }
    if (this.chatSearchShown) { this.chatSearchShown = false; return true; }
    if (this.agentSearching || this.projectSearching) { this.agentSearching = false; this.projectSearching = false; this.dismissSearchRevision++; return true; }
    if (this.phoneSettingsShown) { if (this.phoneSettingsPage) this.backPhoneSetting(); else { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; } return true; }
    if (this.spacesShown) { if (this.drawerSearching) this.drawerSearching = false; else this.spacesShown = false; return true; }
    if (this.showFoldInspector()) { this.workstation.setFoldInspectorOpen(false); return true; }
    return false;
  }
  private hideAgentTitle(): boolean {
    void this.visibilityEpoch;
    const ratio = this.routes.rowVisibility.get(this.model.scope() + this.model.selected.key()) || 0;
    return this.detailModel === this.model && this.model.section === 1 && this.wide() && !this.rail() && this.model.selected.kind === 'session' && ratio >= 0.99;
  }
  @Builder spacesSheetContentSystem() { SystemThemeScope() { this.spacesContent() } }
  @Builder inChatScreenSheetSystem() { SystemThemeScope() { this.inChatScreenPanelContent(true) } }
  @Builder readerContent() { SystemThemeScope() { LinkReader({ address: this.readerAddress, signedUrl: this.routes.readerSigned, onResign: (): Promise<string> => this.routes.resignReaderAddress(), onHost: (host: string) => this.readerTitle = host }) } }
  private openSheet(kind: string, connectionStart: string = 'password', pairingAddress: string = ''): void {
    this.routes.navigationIntent++;
    if (this.sheetKind === 'newagent' && kind !== 'newagent') { this.launch.clearFormTransientState(); this.agentFormRevision++; this.creatingAgent = false; }
    if (kind === 'connect') {
      this.pairingRevision++; this.scanRevision++; this.clearPairTransport(); this.scanning = false; this.requestingCameraPermission = false;
      this.address = pairingAddress; this.pairCode = ''; this.model.error = '';
      this.pairManually = connectionStart === 'manual'; this.pairByPassword = !this.wide() && connectionStart === 'password';
      this.passwordAuthorizing = false; phonePasswordLogin.cancel();
    }
    this.routes.clearReader();
    if (kind === 'newagent') { this.launch.prepareAgent(); return; }
    this.sheetKind = kind; this.showSheet = true;
  }
  private compactPairing(): boolean { return isCompactPairingSheet(this.sheetKind, this.wide()); }
  private usesCustomSheetHeader(): boolean { return usesCustomSheetHeader(this.sheetKind, this.wide()); }
  private sheetTitle(): string { return tr(resolveSheetTitleKey(this.sheetKind)); }
  private formSheetOptions(paired: boolean): SheetOptions {
    const kind = this.sheetKind;
    const revision = this.agentFormRevision;
    return {
      title: this.usesCustomSheetHeader() ? undefined : { title: this.sheetTitle() },
      height: kind === 'newagent' || this.compactPairing() ? this.phone.compactFormHeight() : SheetSize.LARGE,
      keyboardAvoidMode: kind === 'newagent' ? SheetKeyboardAvoidMode.RESIZE_ONLY : undefined,
      showClose: !this.usesCustomSheetHeader(),
      onWillDismiss: (dismiss: DismissSheetAction): void => {
        if (kind !== this.sheetKind || (kind === 'newagent' && revision !== this.agentFormRevision)) return;
        if (kind === 'newagent' && this.agentPanel) this.launch.closeAgentPanel();
        else if (!this.creatingAgent) dismiss.dismiss();
      },
      onDisappear: (): void => {
        if (paired && kind === 'newagent') this.launch.formDisappeared(revision);
      }
    };
  }
  @Builder sheetContent() { SystemThemeScope() {
    if (this.sheetKind === 'tour') HubDemoVideo({ onDemo: () => { this.showSheet = false; this.model.useDemo(); }, onClose: () => { this.showSheet = false; } })
    else if (this.sheetKind === 'hub') this.workspaceSheet()
    else if (this.sheetKind === 'newagent') this.newAgentForm()
    else if (this.compactPairing() && this.editingPairSsh) {
      PairingSshForm({ draft: this.pairSsh, hubAddress: this.address, onDone: () => { this.editingPairSsh = false; },
        onClose: () => { this.editingPairSsh = false; } })
    } else {
      PhonePairingForm({ wide: !this.compactPairing(), password: this.compactPairing() && this.pairByPassword, manual: !this.compactPairing() || this.pairManually, address: this.address,
        code: this.pairCode, busy: this.model.busy || this.scanning || this.confirmingScan || this.verifyingTrust || this.passwordAuthorizing, error: this.model.error ? trError(this.model.error) : '',
        accessExpanded: this.compactPairing() && this.pairAccessExpanded, accessID: this.compactPairing() ? this.pairAccessID : '',
        accessSecret: this.compactPairing() ? this.pairAccessSecret : '', sshLabel: this.compactPairing() ? this.pairSsh.label : '', sshPolicy: this.compactPairing() ? this.pairSsh.configuration.routePolicy : '',
        onAccessExpanded: (value: boolean) => { if (this.compactPairing()) this.pairAccessExpanded = value; },
        onAccessID: (value: string) => { if (this.compactPairing()) { this.pairAccessID = value; this.pairSsh.cancelAttempt(); } },
        onAccessSecret: (value: string) => { if (this.compactPairing()) { this.pairAccessSecret = value; this.pairSsh.cancelAttempt(); } },
        onSsh: () => { if (this.compactPairing()) { this.pairSsh.cancelAttempt(); this.editingPairSsh = true; } },
        onAddress: (value: string) => { this.address = value; this.pairSsh.cancelAttempt(); }, onCode: (value: string) => { this.pairCode = value; },
        onPassword: (value: boolean) => {
          if (this.compactPairing() && this.pairByPassword !== value) {
            this.pairingRevision++; this.scanRevision++; phonePasswordLogin.cancel();
            this.pairByPassword = value; this.pairSsh.cancelAttempt(); this.model.error = ''; this.passwordAuthorizing = false; this.scanning = false; this.confirmingScan = false; this.verifyingTrust = false; this.requestingCameraPermission = false;
          }
        },
        onManual: () => { this.scanRevision++; this.confirmingScan = false; this.verifyingTrust = false; this.requestingCameraPermission = false; this.scanning = false; this.pairManually = true; },
        onSystemScan: () => { void this.choosePairingPhoto(true, this.wide()); },
        onPhoto: () => this.choosePairingPhoto(false), onScanned: (value: string) => this.confirmScannedPairing(value),
        onPermissionPrompt: (active: boolean) => { this.requestingCameraPermission = active; },
        onClose: () => {
          this.pairingRevision++; this.scanRevision++; phonePasswordLogin.cancel(); this.pairSsh.cancelAttempt();
          this.scanning = false; this.confirmingScan = false; this.verifyingTrust = false; this.requestingCameraPermission = false; this.passwordAuthorizing = false;
          this.showSheet = false;
        },
        onConnect: () => { if (this.compactPairing() && this.pairByPassword) this.passwordConnect(); else this.connect(); } })
    }
  } }
  @Monitor('environment.foldStatus', 'environment.foldDisplayMode', 'environment.windowWidthPx', 'environment.windowHeightPx')
  foldEnvironmentChanged(): void { this.workstation.updateBreakpoint(); this.reconcileWidePairingState(); }
  private bindDeviceOwner(model: ClientModel): void {
    try {
      bindIndexDeviceAndUrgentCalls(
        this.getUIContext(),
        model,
        (reviewId: string, callId: string, autoStart?: boolean): void => this.sheets.openWeeklyReviewSheet(reviewId, callId, autoStart),
        (id: string): void => this.routes.onConversationDeleted(id)
      );
    } catch (error) { model.reportError(error as Error); }
  }
  private restoreDeviceOwner(owner: ClientModel): void { if (deviceFeatures.boundTo(owner)) this.bindDeviceOwner(this.model); }
  @Builder docScannerSheet(generation: number) {
    IndexDocScannerModal({
      docScanType: this.sheets.docScanType,
      docScanMaxPages: this.sheets.docScanMaxPages,
      scanGeneration: generation,
      onFinish: (uris: string[], expectedGen: number): void => this.sheets.finishDocScan(uris, expectedGen)
    })
  }
  // The app's look is ArkUI's default theme, not a WithTheme around the page: a scope records every component first
  // rendered inside it until the scope is destroyed, so one around the app grew until the JS heap ran out (#30971).
  @Computed get rootTheme(): CustomTheme { return nativeLookTheme(this.look, this.model.style, this.environment.dark); }
  @Monitor('rootTheme') rootThemeChanged(): void { ThemeControl.setDefaultTheme(this.rootTheme); }
  aboutToAppear(): void {
    ThemeControl.setDefaultTheme(this.rootTheme);
    this.resetDockViewport();
    this.sidebarMounted = true;
    this.syncDerivedSidebarState();
    this.unsubscribeSidebar = subscribeSidebarDerivedNav(() => { this.syncDerivedSidebarState(); });
    if (this.model.profile?.id && typeof this.model.captureView === 'function') {
      const gen = this.model.connectionGeneration(), scope = this.model.scope();
      this.model.captureView(SIDEBAR_DERIVED_NAV_STORAGE_KEY).read().then((raw: string) => {
        if (this.sidebarMounted && this.model.owns(gen, scope)) setSidebarDerivedNavEnabled(parseSidebarDerivedNavEnabled(raw));
      }).catch(() => {});
    }
    this.reconcileSpaceModels();
    this.sidebarDirectionTree.bind(this.model);
    this.unsubscribeConversationTree = this.look.subscribeSidebarConversationTree((): void => {
      this.sidebarDirectionTree.preferenceChanged();
      this.syncConversationRows();
    });
    this.syncConversationRows();
    try {
      this.attachedUI = this.getUIContext();
      this.attachedUI.setKeyboardAvoidMode(KeyboardAvoidMode.RESIZE);
    } catch (_) { /* Keep the system keyboard policy when unavailable. */ }
    this.workstation.updateBreakpoint(); this.routes.consumePairingLink(); this.consumePendingNativeTemplate(); this.routes.restoreScope(); this.routes.consumeNotification(); this.settingsV2Store.sync(this.model);
    void this.workstation.hydrateWorkstationLayout();
    this.bindDeviceOwner(this.model);
    this.applications.bind(this.model); this.applications.refresh();
    this.notificationsStore.configure(this.model);
    this.activeRecordings.configure(this.model);
    try {
      const host = this.getUIContext().getHostContext();
      this.clipboardOffer.initialize(host).catch((): void => {});
    } catch (_) { /* Clipboard offers require a live window. */ }
    this.sheets.registerDocumentScanner();
    this.syncCompactSwarm();
  }
  aboutToDisappear(): void {
    this.spaceSwitchPerf.dispose();
    this.dockHidden = true; this.sampleDockHeight();
    this.compactSwarm.dispose();
    this.workstation.dispose();
    this.attachedUI = undefined;
    this.sidebarMounted = false;
    this.unsubscribeSidebar?.(); this.unsubscribeSidebar = undefined;
    this.unsubscribeConversationTree?.(); this.unsubscribeConversationTree = undefined;
    this.conversationGroupActions.close(); this.sidebarDirectionTree.close();
    this.sheets.unregisterDocumentScanner(); this.finishComputerFullscreen(); this.clearPairTransport(); phonePasswordLogin.cancel(); if (this.assistantStatusTimer !== -1) clearInterval(this.assistantStatusTimer); this.agentWorkspace.hide(); this.applications.dispose(); this.extensionConversation.dispose(); this.notificationsStore.dispose(); this.activeRecordings.dispose(); this.sessionReviewMenu.dispose(); this.releaseSpaceModelObservers(); this.spaceModels.retire(); this.dismissChatActions();
  }
  @Monitor('model', 'model.profile', 'model.connected', 'model.features', 'model.demo', 'model.forgottenEpoch', 'model.profiles') applicationOwnerChanged(): void {
    this.reconcileSpaceModels();
    this.workstation.reconcileInspectorRailForProfile(); void this.workstation.hydrateWorkstationLayout();
    this.applications.bind(this.model); this.applications.connectionChanged();
    this.notificationsStore.configure(this.model);
    this.activeRecordings.configure(this.model);
  }
  @Monitor('model.todos', 'model.machines') notificationsDestinationChanged(): void {
    this.notificationsStore.refreshDestinations(this.model);
  }
  @Monitor('model.profile') scopeChanged(): void { if (typeof this.reconcileSpaceModels === 'function') this.reconcileSpaceModels(); this.workstation.reconcileInspectorRailForProfile(); if (this.routes.activeScope !== this.model.scope()) { this.workstation.clearContinuity(); this.extensionConversation.dismiss(); this.closeInChatScreen(); this.floatWindow.reconcileScope(this.model.scope(), this.model.profile.id, this.model.connected || this.model.demo).catch(() => {}); this.sheets.tokenUsageOpen = false; this.quickPaletteOpen = false; this.shortcutHudOpen = false; this.hoverDecisions.clear(); this.workstation.clearPendingDrop(); this.routes.resetInboxTabToInbox(); this.sheets.weeklyReviewSheetShown = false; this.sheets.weeklyReviewAutoWalk = false; if (this.urgentCalls.hasActiveCall()) this.urgentCalls.hangUp().catch(() => {}); this.sheets.pushInterceptsSheetShown = false; this.sheets.standingAuthSheetShown = false; this.sheets.homeTerminalSheetOpen = false; this.sheets.agentSharingSheetOpen = false; this.sheets.webPublishSheetOpen = false; this.sheets.fullSearchSheetShown = false; this.sheets.autoChatsSheetShown = false; this.chatForward.end(); this.chatForward.clearNew(); this.routes.pendingSearchHit = ''; this.routes.pendingSearchTarget = ''; this.chatSearchShown = false; this.drawerSearching = false; this.phoneSettingsMachine = undefined; this.phoneSettingsQuery = ''; this.phoneSettingsTrail = []; this.phoneSettingsShown = false; this.routes.phoneSettingsDepth = -1; this.pendingInboxHandoff = ''; this.projectCatalog.clear(); this.agentWorktree = undefined; this.launch.pickedAgentTree = ''; this.agentWorkspace.hide(); this.spacesShown = false; this.dismissChatActions(); this.showSheet = false; this.launch.clearFormTransientState(); this.agentFormRevision++; this.creatingAgent = false; this.agentTodo = undefined; this.routes.clearReader(); this.detailModel.hideConversation(); this.detailModel = this.model; this.routes.chatReady = false; this.routes.detailRoute = ''; this.routes.routeRevision++; this.bindDeviceOwner(this.model); } this.syncConversationRows(); this.routes.restoreScope(); this.notificationsStore.configure(this.model); this.activeRecordings.configure(this.model); this.settingsV2Store.sync(this.model); deviceFeatures.context(); }
  @Monitor('model.assistantSettingsRevision') assistantSettingsRevisionChanged(): void { this.settingsV2Store.sync(this.model); }
  @Monitor('routes.phoneSettingsShown') phoneSettingsShownChanged(): void { if (this.phoneSettingsShown) this.settingsV2Store.sync(this.model); }
  @Monitor('desktopStatusBar.quickCommandSignal') desktopQuickCommandTriggered(): void {
    if (!this.model.profile.id || !this.model.ready) return;
    if (this.quickPaletteOpen) {
      this.quickPaletteOpen = false;
      return;
    }
    this.openQuickPalette();
  }
  @Monitor('desktopStatusBar.detachCodeSignal') desktopDetachCodeTriggered(): void {
    this.workstation.desktopDetachCodeTriggered();
  }
  @Monitor('floatWindow.codeSubWindowOpen') floatCodeWindowChanged(): void { this.desktopStatusBar.setCodeDetached(this.floatWindow.codeSubWindowOpen || this.workstation.workstationLayout.codeDetached); }
  private dropOverflowToast: OverflowToastTracker = new OverflowToastTracker(); private tryDrainPendingDrops(notifyOnFull: boolean = true): void { const owner = this.detailModel; const sel = owner.selected; if (!owner.profile.id || !owner.isChat() || owner.draftLoading || !owner.canCompose() || !sel) return; const scope = owner.scope(), hubId = owner.profile.id, machine = sel.machine || '', session = sel.session || sel.id || ''; const res = this.floatWindow.drainFittingDropsForMain(scope, hubId, machine, session, owner.draft, Tokens.maxMessage); if (res.mergedCount > 0) owner.updateDraft(res.nextDraft); if (this.dropOverflowToast.shouldNotify(scope, hubId, machine, session, res.overflowKey, notifyOnFull)) toastCenter.info(tr('composer_drop_limit_reached')); }
  @Monitor('floatWindow.syncRevision') floatSyncRevisionChanged(): void { this.tryDrainPendingDrops(true); }
  @Monitor('routes.detailModel.draft') onDraftSpaceChanged(): void { if (this.floatWindow.syncHub.pendingDropCount > 0) this.tryDrainPendingDrops(false); }
  @Monitor('model', 'model.profile', 'model.connected')
  directionTreeOwnerChanged(): void { if (this.sidebarMounted) this.sidebarDirectionTree.bind(this.model); }
  private syncDerivedSidebarState(): void {
    const next = typeof this.model?.sidebarThreeColumnEnabled === 'function'
      ? this.model.sidebarThreeColumnEnabled(this.wide() ? 'regular' : 'compact')
      : isSidebarDerivedNavEnabled();
    if (this.derivedSidebar !== next) {
      this.derivedSidebar = next;
      this.derivedFilter = 0;
    }
  }
  @Monitor('model.publicPlacementRead', 'model.legacySidebarDerivedNavServer', 'workstation.breakpoint')
  sidebarLayoutVariantChanged(): void {
    this.syncDerivedSidebarState(); this.reconcileWidePairingState();
    if (this.sidebarGroups.budgetChanged(this.model, this.placementFormFactor())) this.syncConversationRows();
  }
  @Monitor('model.conversations', 'model.mainId', 'model.mainMachineId', 'model.sidebarConfig', 'model.conversationOrder', 'model.connected', 'routes.spacesShown', 'workstation.breakpoint', 'workstation.collapsed', 'sidebarTaskHistory.revision',
    'sidebarDirectionTree.directionTree', 'sidebarDirectionTree.directionTreeConversationHomes', 'model.assistantSettingsRevision', 'conversationGroupActions.groups', 'conversationGroupActions.busy', 'conversationGroupActions.editor', 'derivedSidebar', 'derivedFilter') conversationsChanged(): void { this.syncConversationRows(); }
  @Monitor('model.appearance') appearanceChanged(): void {
    try {
      this.getUIContext().getHostContext()?.getApplicationContext().setColorMode(this.model.appearance === 1 ? ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT : this.model.appearance === 2 ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_NOT_SET);
    } catch (_) { /* The window may already be leaving. */ }
    if (this.model.appearance === 1) this.environment.dark = false;
    else if (this.model.appearance === 2) this.environment.dark = true;
  }
  @Monitor('routes.detailModel.connected') chatMenuConnectionChanged(): void {
    if (!this.detailModel.connected && (this.chatTitleMenuVisible || this.chatBodyMenuVisible)) this.dismissChatActions();
    if (!this.detailModel.connected && !this.detailModel.demo) {
      this.floatWindow.reconcileScope(this.detailModel.scope(), this.detailModel.profile.id, false).catch(() => {});
    }
  }
  @Monitor('routes.detailModel', 'routes.detailModel.selected', 'routes.detailModel.connected', 'routes.shownName') inChatScreenContextChanged(): void {
    if (!this.inChatScreenOpen) return;
    const onChatRoute = this.shownName === 'session' || this.shownName === 'conversation';
    const sessionMismatch = !!this.inChatScreenSession && this.detailModel.selected.key() !== this.inChatScreenSession.key();
    const machineMismatch = !!this.inChatScreenRow && this.detailModel.selected.machine !== this.inChatScreenRow.id;
    if (!onChatRoute || !this.detailModel.connected || !this.detailModel.isChat() || sessionMismatch || machineMismatch) {
      this.closeInChatScreen();
    }
  }
  @Monitor('model.directorySessions', 'model.directoryMachines') projectDirectoryChanged(): void {
    if (this.model.section === 4 || this.model.section === 1 && this.agentWorkspace.groupingMode === 'repo') this.projectCatalog.syncRows(this.model);
  }
  @Monitor('model.connected') connectionChanged(): void { if (!this.model.connected && !this.model.demo) { this.floatWindow.reconcileScope(this.model.scope(), this.model.profile.id, false).catch(() => {}); } this.settingsV2Store.sync(this.model); if (this.model.section === 4 || this.model.section === 1 && this.agentWorkspace.groupingMode === 'repo') this.projectCatalog.refresh(this.model); deviceFeatures.context(); this.notificationsStore.configure(this.model); this.activeRecordings.configure(this.model); if (this.model.connected) this.urgentCalls.refreshLiveCalls(this.model).catch(() => {}); if (this.model.connected && this.shownName && this.activeChild === this.childKey(this.shownName, this.shownParam)) this.routes.restoreTarget(this.shownName, this.shownParam); }
  @Monitor('model.forgottenEpoch') forgetNavigation(): void {
    for (const key of this.routes.paths.keys()) if (isHubStateKey('view:' + key, this.model.forgottenProfile)) this.routes.paths.delete(key);
    this.routes.rowVisibility.clear(); this.visibilityEpoch++;
  }
  @Monitor('model.sidebarConfig', 'model.demo') hiddenPagesChanged(): void {
    const viewingInbox = this.model.section === 2 || this.phoneTop === 'inbox' || this.phoneTop === 'resources' && this.phoneParam === 'inbox';
    const viewingTodos = this.model.section === 5 || this.phoneTop === 'todo' || this.phoneTop === 'resources' && this.phoneParam === 'todo';
    const viewingKnowledge = this.model.section === 6 || this.phoneTop === 'knowledge' || this.phoneTop === 'knowledge_meetings' || this.phoneTop === 'resources' && this.phoneParam === 'knowledge';
    if (viewingInbox && !this.model.inboxPageVisible() || viewingTodos && !this.model.todosPageVisible() || viewingKnowledge && !this.model.knowledgePageVisible()) {
      this.openSpace('persona');
    }
  }
  @Monitor('model.pairingLink') pairingChanged(): void { this.routes.consumePairingLink(); }
  @Monitor('templateStore.pendingLink') pendingNativeTemplateChanged(): void { this.consumePendingNativeTemplate(); }
  private consumePendingNativeTemplate(): void { if (!this.templateStore.pendingLink) return; this.spacesShown = false; this.phoneSettingsQuery = ''; if (!this.wide()) { this.phoneSettingsTrail = pushPhoneSetting([], 'phone_agent_templates'); this.phoneSettingsShown = true; } else { this.openSettings('phone_agent_templates'); } }
  private selectAgentConsoleTab(tab: AgentConsoleTab): void { this.spacesShown = false; this.phoneSettingsShown = false; if (tab === 'main_chat') { this.openSpace('persona'); } else if (tab === 'agents') { this.openSpace('agents'); } else { const s = sectionForAgentConsoleTab(tab); if (this.model.section !== s) this.changeSection(s); else { this.stack.clear(); this.savePath(); } if (!this.stack.size()) { this.stack.pushPath({ name: 'settings_root', param: '' }); this.savePath(); } } }
  private handleNativeTemplateApplied(): void { this.phoneSettingsShown = false; this.phoneSettingsTrail = []; this.phoneSettingsQuery = ''; this.spacesShown = false; this.openSpace('persona'); }
  @Monitor('model.notificationTarget') notificationChanged(): void { this.routes.consumeNotification(); }
  @Monitor('model.pendingContinuation', 'model.ready', 'model.profile') continuationChanged(): void { this.consumeContinuation(); }
  private consumeContinuation(): void {
    dispatchPendingContinuation({
      model: this.model, navigationRestoredScope: this.routes.navigationRestoredScope, supportsFoldInspector: this.wide() && this.activeFoldLayout.supportsInspector,
      closeOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; }, openPickedChat: (row: ResourceRow): void => this.openPickedChat(row),
      openSpace: (space: string): void => this.openSpace(space), switchFoldWorkbenchTab: (tab: number): void => this.workstation.switchFoldWorkbenchTab(tab),
      setFoldInspectorOpen: (open: boolean): void => this.workstation.setFoldInspectorOpen(open), setFoldWorkbenchTab: (tab: number): void => { this.workstation.persistFoldWorkbenchTab(tab); this.workstation.foldWorkbenchTabSignal++; }
    });
  }
  @Monitor('model.connected', 'model.demo', 'model.ready', 'model.pendingShareTodoRevision')
  shareTodoConnectionChanged(): void { if (this.model.ready && (this.model.connected || this.model.demo) && typeof this.model.hasPendingShareTodo === 'function' && this.model.hasPendingShareTodo()) void this.model.flushPendingShareTodo(); }
  @Monitor('model.pendingShareHandoffRevision', 'model.ready') shareHandoffChanged(): void { this.consumeShareHandoff(); }
  private consumeShareHandoff(): void {
    if (!this.model.ready || typeof this.model.hasPendingShareHandoff !== 'function' || !this.model.hasPendingShareHandoff()) return;
    if (this.model.profile.id && this.routes.navigationRestoredScope !== this.model.scope()) return;
    const handoff = this.model.consumePendingShareHandoff();
    if (handoff) void this.applyShareHandoff(handoff);
  }
  private async applyShareHandoff(handoff: ShareHandoffClaim): Promise<void> {
    await runIndexApplyShareHandoff({
      currentModel: (): ClientModel => this.model, closeDrawerOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; },
      openSpace: (space: string): void => { this.openSpace(space); }, changeSection: (section: number): void => { this.changeSection(section); },
      openRow: (row: ResourceRow, animate: boolean): void => { this.openRow(row, animate); }, clearStackAndSave: (): void => { this.stack.clear(); this.savePath(); },
      pushChat: (row: ResourceRow): void => { this.routes.pushChat(row); }
    }, handoff);
  }
  @Monitor('model.pendingXiaoYiRoute', 'model.ready') xiaoYiRouteChanged(): void { this.consumeXiaoYiRoute(); }
  private consumeXiaoYiRoute(): void {
    dispatchXiaoYiRoute({
      model: this.model, navigationRestoredScope: this.routes.navigationRestoredScope, wide: (): boolean => this.wide(),
      closeOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; }, openTokenUsage: (): void => { this.sheets.tokenUsageOpen = true; },
      openFullSearch: (): void => { this.sheets.fullSearchSheetShown = true; }, openSpace: (space: string): void => this.openSpace(space),
      newConversation: (): void => { void this.newConversation(); }, routeOverview: (place: string, tab: string): void => this.routes.routeOverview(place, tab),
      openLinkedResource: (row: ResourceRow): void => { void this.openLinkedResource(row); }, openSettings: (page: string, fromPlace: boolean = false): void => this.openSettings(page, fromPlace),
      openPhoneSettingsPage: (page: string): void => { this.phoneSettingsQuery = ''; this.phoneSettingsTrail = pushPhoneSetting([], page); if (this.model.profile.id && !this.wide()) this.spacesShown = true; this.phoneSettingsShown = true; },
      openInboxHistory: (focus?: string): void => this.openInboxHistory(focus), showToast: (message: string): void => this.showRouteToast(message), openMain: (): Promise<void> => this.openMain()
    });
  }
  private createAgentFrom(name: string, param: Object, row: ResourceRow): void {
    if (this.activeChild === this.childKey(name, param)) this.launch.prepareAgent(row);
  }
  private otherActiveRecordings(): ActiveHubRecording[] {
    return this.activeRecordings.otherThan(KnowledgeRecording.activeCaptureId());
  }
  private adminMenus(name: string, param: Object): NavigationMenuItem[] { return [{ value: tr('refresh'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.arrow_clockwise')).fontColor([Colors.ink]), action: () => { if (this.activeChild === this.childKey(name, param)) this.adminRefreshRevision++; } }]; }
  @Monitor('workstation.breakpoint', 'workstation.collapsed', 'look.phoneNavigation') extensionConversationViewportChanged(): void { this.extensionConversation.syncViewport(); }
  private extensionNavHost(owner: ClientModel): IndexExtensionNavHost {
    return {
      model: this.model, detailModel: owner, openRow: (row: ResourceRow, animate: boolean): void => this.openRow(row, animate),
      openPhoneConnectorSettings: (): void => this.routes.openPhoneConnectorSettings(),
      openExtension: (targetOwner: ClientModel, extId: string, uiId: string, title: string, state: string,
        context: Record<string, Object>, navExt: string, navUi: string): void => { this.routes.openExtension(targetOwner, extId, uiId, title, state, context, navExt, navUi); },
      openPickedChat: (row: ResourceRow): void => this.openPickedChat(row),
      openLinkedResource: (row: ResourceRow): void => { void this.openLinkedResource(row); },
      handoffComposeToAssistant: (targetOwner: ClientModel, draftText: string): Promise<void> => this.routes.handoffComposeToAssistant(targetOwner, draftText),
      showToast: (message: string): void => this.showRouteToast(message)
    };
  }
  private healthExtensionNavigate(name: string, param: Object, owner: ClientModel, effect: ExtensionUINavigationEffect): void {
    if (this.activeChild !== this.childKey(name, param)) return;
    const navRow = new ResourceRow('health', 'Health', 'extension');
    navRow.group = owner.profile.id; navRow.manager = owner.profile.manager;
    if (owner.profile.id === this.model.profile.id && owner.profile.manager === this.model.profile.manager) {
      navRow.raw = JSON.stringify(Wire.payload(['navigation_extension', 'navigation_ui'], ['health', 'home']));
    }
    runIndexExtensionNavigate(this.extensionNavHost(owner), JSON.stringify(navRow), effect);
  }
  private extensionNavigate(name: string, param: Object, effect: ExtensionUINavigationEffect): void {
    if (this.activeChild === this.childKey(name, param) && this.routes.applicationAllowed(param)) runIndexExtensionNavigate(this.extensionNavHost(this.detailModel), param, effect);
  }
  private extensionMenus(name: string, param: Object): NavigationMenuItem[] { return [{ value: tr('refresh'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.arrow_clockwise')).fontColor([Colors.ink]), action: () => { if (this.activeChild === this.childKey(name, param)) this.extensionRefreshRevision++; } }]; }
  private clearPairTransport(): void {
    this.confirmingScan = false; this.verifyingTrust = false; this.scanAllowWide = false; this.compactScanActive = false;
    this.pairSsh.clear(); this.editingPairSsh = false;
    this.pairAccessID = ''; this.pairAccessSecret = ''; this.pairAccessExpanded = false;
  }
  private reconcileWidePairingState(): boolean {
    const plan = planWidePairingReconciliation({ isWideConnect: this.showSheet && this.sheetKind === 'connect' && this.wide(), pairByPassword: this.pairByPassword, passwordAuthorizing: this.passwordAuthorizing, editingPairSsh: this.editingPairSsh, pairAccessID: this.pairAccessID, pairAccessSecret: this.pairAccessSecret, pairAccessExpanded: this.pairAccessExpanded, pairSshConfigured: this.pairSsh.configured, verifyingTrust: this.verifyingTrust, confirmingScan: this.confirmingScan, compactScanActive: this.compactScanActive, scanAllowWide: this.scanAllowWide });
    if (!plan.reconcile) return false;
    if (plan.bumpPairingRevision) this.pairingRevision++; if (plan.cancelPasswordLogin) phonePasswordLogin.cancel();
    if (plan.retireCompactScan) { this.scanRevision++; this.scanning = false; this.confirmingScan = false; this.compactScanActive = false; this.scanAllowWide = false; }
    this.pairByPassword = false; this.passwordAuthorizing = false; if (plan.clearTransport) this.clearPairTransport(); else { this.editingPairSsh = false; this.pairAccessExpanded = false; }
    return true;
  }

  onPageShow(): void { this.dockHidden = false; this.resetDockViewport(); }
  onPageHide(): void {
    this.dockHidden = true; this.sampleDockHeight();
    if (this.showSheet && this.sheetKind === 'connect') {
      if (!this.verifyingTrust) this.pairSsh.cancelAttempt();
      if (!this.scanning && !this.passwordAuthorizing && !this.requestingCameraPermission && !this.verifyingTrust) {
        this.pairingRevision++; this.clearPairTransport();
      }
    }
  }

  private reportPairFailure(error: Error): void {
    const resolved = classifyIndexPairFailure(error, this.compactPairing() && (!!this.pairAccessID.trim() || !!this.pairAccessSecret.trim()));
    this.model.diagnosticCode = resolved.diagnosticCode; hilog.error(0x0000, 'PersonaPair', '%{public}s', this.model.diagnosticCode);
    if (resolved.expandAccess && this.compactPairing()) this.pairAccessExpanded = true;
    this.model.error = resolved.errorKey;
  }

  private pairingHost(): IndexPairingHost {
    const model = this.model, revision = this.pairingRevision;
    const generation = model.connectionGeneration(), scope = model.scope();
    const sameSheet = (): boolean => this.model === model && this.showSheet && this.sheetKind === 'connect' && revision === this.pairingRevision;
    const sameScope = (): boolean => sameSheet() && model.scope() === scope;
    const sameAttempt = (): boolean => sameSheet() && model.owns(generation, scope);
    const wideMode = !this.compactPairing();
    return {
      uiContext: this.windowUI(),
      model,
      pairSsh: wideMode ? undefined : this.pairSsh,
      address: this.address,
      pairCode: this.pairCode,
      accessID: wideMode ? '' : this.pairAccessID,
      accessSecret: wideMode ? '' : this.pairAccessSecret,
      getScanning: (): boolean => this.scanning,
      setScanning: (v: boolean): void => { this.scanning = v; },
      nextScanRevision: (): number => ++this.scanRevision,
      getScanRevision: (): number => this.scanRevision,
      getPasswordAuthorizing: (): boolean => this.passwordAuthorizing,
      setPasswordAuthorizing: (v: boolean): void => { this.passwordAuthorizing = v; },
      getConfirmingScan: (): boolean => this.confirmingScan,
      setConfirmingScan: (v: boolean): void => { this.confirmingScan = v; if (!v) this.scanAllowWide = false; },
      setVerifyingTrust: (v: boolean): void => { this.verifyingTrust = v; },
      setScanAllowWide: (v: boolean): void => { this.scanAllowWide = v; },
      isPasswordActive: (addr: string): boolean => sameScope() && this.pairByPassword && this.address === addr,
      isScanActive: (rev: number): boolean => {
        const modeOk = this.scanAllowWide ? true : this.compactPairing() && !this.pairByPassword && !this.pairManually;
        return sameScope() && modeOk && this.confirmingScan && this.scanRevision === rev;
      },
      isPhotoActive: (rev: number): boolean =>
        sameScope() && rev === this.scanRevision && (!this.compactPairing() || !this.pairByPassword),
      isConnectCurrent: (addr: string, code: string, aid: string, asec: string): boolean =>
        sameAttempt() && (wideMode ? !this.pairAccessID && !this.pairAccessSecret : this.pairAccessID === aid && this.pairAccessSecret === asec) &&
        this.address === addr && this.pairCode === code,
      stillSamePairingRevision: sameSheet,
      onPasswordSuccess: (): void => { this.showSheet = false; this.address = ''; this.pairCode = ''; },
      onScannedConfirmed: (value: string): void => {
        this.address = value; this.pairCode = ''; this.model.error = '';
        this.connect();
      },
      redeemPairing: (pairing: Pairing, target: PairingTarget, admit: () => boolean): Promise<void> => this.redeem(pairing, target, admit),
      onPairFailure: (error: Error): void => this.reportPairFailure(error)
    };
  }

  private async passwordConnect(): Promise<void> { if (this.reconcileWidePairingState() || !this.compactPairing()) return; await runIndexPasswordConnect(this.pairingHost()); }
  private confirmScannedPairing(value: string): void { runIndexConfirmScannedPairing(this.pairingHost(), value); }
  private async choosePairingPhoto(useSystemScan: boolean = false, allowWide: boolean = false): Promise<void> {
    if (!allowWide) this.compactScanActive = true;
    try { await runIndexChoosePairingPhoto(this.pairingHost(), useSystemScan, allowWide); } finally { if (!allowWide) this.compactScanActive = false; }
  }
  private async connect(): Promise<void> { this.reconcileWidePairingState(); await runIndexConnectPairing(this.pairingHost()); }
  private async redeem(pairing: Pairing, target: PairingTarget, admit: () => boolean): Promise<void> {
    const revision = this.pairingRevision, address = this.address, code = this.pairCode;
    try {
      await this.model.pair(pairing, target, admit);
      if (this.sheetKind === 'connect' && revision === this.pairingRevision && this.address === address && this.pairCode === code && this.model.profile.id === target.hubId) { this.pairCode = ''; this.address = ''; this.showSheet = false; }
    } catch (error) { if (admit()) { this.pairSsh.cancelAttempt(); this.reportPairFailure(error as Error); } }
  }
  private menus(): NavigationMenuItem[] {
    if (this.rail()) return [];
    return [
      { value: tr(this.peer() === 1 ? 'new_agent' : 'new_chat'), symbolIcon: new SymbolGlyphModifier(Symbols.plus), action: () => this.peer() === 1 ? this.openSheet('newagent') : this.newConversation() },
      { value: tr('conversation_spaces'), symbolIcon: new SymbolGlyphModifier(Symbols.spaces), action: () => this.spacesShown = true }
    ];
  }
  @Builder shellMenu() {
    Row({ space: this.activeFoldLayout.supportsInspector ? Tokens.spaceXs : Tokens.spaceS }) {
      if (!this.rail() && this.model.profile.id) {
        this.quickPaletteButton(36, true)
      }
      if (!this.rail()) ForEach(this.menus(), (item: NavigationMenuItem, index: number) => {
        if (index !== 0 || this.startActionInTitle()) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(index === 0 ? Symbols.plus : Symbols.spaces).fontSize('16vp').fontColor([Colors.ink]) }
          .width(36).height(36).padding(0).flexShrink(0)
          .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.styleEdge || Colors.hairlineGlass, radius: 18 })
          .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          .responseRegion(ButtonStyles.touchRegion(36))
          .accessibilityText(item.value as string).onClick(() => {
            if (index !== 0 || this.startActionInTitle()) { Haptics.tap(); item.action?.(); }
          }).id(index === 0 ? 'shell.new' : 'shell.spaces')
        }
      })
      if (!this.rail() && this.wide() && this.activeFoldLayout.supportsInspector) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.info_circle')).fontSize('16vp').fontColor([this.showFoldInspector() ? Colors.link : Colors.ink])
        }.width(36).height(36).padding(0).flexShrink(0)
          .responseRegion(ButtonStyles.touchRegion(36))
          .backgroundColor(this.showFoldInspector() ? Colors.selection : (Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface))
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.showFoldInspector() ? Colors.link : (Colors.styleEdge || Colors.hairlineGlass), radius: 18 })
          .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          .accessibilityText(tr('fold_inspector_title'))
          .onClick(() => this.toggleFoldInspector())
          .id('shell.fold.inspector')
      }
    }.constraintSize({ minHeight: this.headerHeight() }).alignItems(VerticalAlign.Center).padding({ right: this.activeFoldLayout.supportsInspector ? Tokens.spaceS : Tokens.page }).flexShrink(0)
  }
  @Builder navigationMenus(name: string, param: Object) {
    if (this.wide()) this.destinationMenus(name, param)
  }
  private compactChatMenu(name: string): boolean {
    return !this.wide() && (name === 'session' || name === 'tools' || name === 'conversation');
  }
  @Computed get phoneChatActionsReady(): boolean {
    return this.compactChatMenu(this.phoneTop) && this.activeChild === this.childKey(this.phoneTop,this.phoneParam) &&
      this.targetReady(this.phoneTop,this.phoneParam);
  }
  private sessionMoreSize(slim: boolean): number { return slim ? 36 : (this.phonePeer() ? this.phone.peerActionSize() : this.phone.sessionActionSize()); }
  @Builder compactSessionMore() { this.sessionMoreButton(false) }
  @Builder sessionMoreButton(slim:boolean) {
    Button({type:ButtonType.Circle}) {
      Row({space:3}) {
        ForEach([0,1,2], (_dot:number) => {
          Circle().width(3.5).height(3.5).fill(Colors.ink)
        }, (dot:number) => String(dot))
      }
    }.width(this.sessionMoreSize(slim)).height(this.sessionMoreSize(slim)).padding(0)
      .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
      .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .responseRegion(ButtonStyles.touchRegion(this.sessionMoreSize(slim)))
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:Colors.styleEdge || Colors.hairlineGlass,radius:this.sessionMoreSize(slim)/2})
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .accessibilityText(tr('more')).id('chat.title.more')
      .enabled(this.phoneChatActionsReady).onClick(() => this.showChatActions(this.phoneTop,this.phoneParam))
      .bindMenu(this.chatTitleMenuVisible && this.phoneChatActionsReady,this.chatActionsMenu,this.chatMenuOptions(this.chatMenuRevision))
  }
  @Builder destinationMenus(name: string, param: Object) {
    if (!this.mainDestination(name, param) || this.wide()) Row({ space: Tokens.spaceS }) {
      if (name === 'session' || name === 'conversation') {
        this.placedChatTitleActions(name, param, Tokens.chrome)
      }
      if (name==='knowledge' && this.routeRow(param).path==='recordings') {
        Button({type:ButtonType.Circle}) {
          SymbolGlyph($r('sys.symbol.label')).fontSize(Tokens.symbolFont).fontColor([Colors.link])
        }.width(Tokens.chrome).height(Tokens.chrome).padding(0)
          .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.styleEdge || Colors.hairlineGlass, radius: Tokens.chrome / 2 })
          .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
          .accessibilityText(tr('tags')).enabled(this.targetReady(name,param)).onClick(() => {
            if (this.activeChild===this.childKey(name,param) && this.targetReady(name,param)) this.recordingEditRevision++;
          }).id('destination.action.0')
      } else {
        if ((name === 'session' || name === 'conversation' || name === 'tools') &&
          this.selectedComputer() && this.screenEntryVisible()) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph($r('sys.symbol.display'))
              .fontSize(Tokens.symbolFont)
              .fontColor([this.inChatScreenOpen ? Colors.link : Colors.ink])
          }.width(Tokens.chrome).height(Tokens.chrome).padding(0)
            .backgroundColor(this.inChatScreenOpen ? Colors.selection : (Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface))
            .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.inChatScreenOpen ? Colors.link : (Colors.styleEdge || Colors.hairlineGlass), radius: Tokens.chrome / 2 })
            .shadow(PhoneStyle.floatingElevation(this.environment.dark))
            .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
            .accessibilityText(tr(this.inChatScreenOpen ? 'in_chat_screen_close' : 'in_chat_screen_open'))
            .bindTips(tr(this.inChatScreenOpen ? 'in_chat_screen_close' : 'in_chat_screen_open'))
            .onClick(() => {
              const comp = this.selectedComputer();
              if (comp) this.openInChatScreen(comp);
            })
            .id('chat.title.screen')
        }
        ForEach(this.destinationMenuItems(name, param), (item: NavigationMenuItem, index: number) => {
        Button({ type: ButtonType.Circle }) {
          if (item.symbolIcon) SymbolGlyph().attributeModifier(item.symbolIcon).fontSize(Tokens.symbolFont).fontColor([Colors.ink])
          else if (name === 'session' || name === 'conversation' || name === 'tools') {
            Row({ space: 3 }) {
              ForEach([0, 1, 2], (_dot: number) => {
                Circle().width(3.5).height(3.5).fill(Colors.ink)
              }, (dot: number) => String(dot))
            }
          } else Image(item.icon).width(Tokens.symbol).height(Tokens.symbol).fillColor(Colors.ink)
        }.width(Tokens.chrome).height(Tokens.chrome).padding(0)
          .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.styleEdge || Colors.hairlineGlass, radius: Tokens.chrome / 2 })
          .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
          .accessibilityText(item.value as string).enabled(item.isEnabled !== false).onClick(() => item.action?.())
          .id(name === 'session' || name === 'conversation' || name === 'tools' ? 'chat.title.more' : 'destination.action.' + String(index))
          .bindMenu((name === 'session' || name === 'conversation' || name === 'tools') && this.chatTitleMenuVisible && this.activeChild === this.childKey(name, param),
            this.chatActionsMenu, this.chatMenuOptions(this.chatMenuRevision))
      })
      }
      if (this.rail() && this.activeFoldLayout.supportsInspector && (name === 'session' || name === 'conversation' || name === 'tools')) {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.info_circle')).fontSize(Tokens.symbolFont).fontColor([this.showFoldInspector() ? Colors.link : Colors.ink])
        }.width(Tokens.chrome).height(Tokens.chrome).padding(0)
          .backgroundColor(this.showFoldInspector() ? Colors.selection : (Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface))
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.showFoldInspector() ? Colors.link : (Colors.styleEdge || Colors.hairlineGlass), radius: Tokens.chrome / 2 })
          .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
          .accessibilityText(tr('fold_inspector_title'))
          .onClick(() => this.toggleFoldInspector())
          .id('fold.inspector.toggle')
      }
    }.height(this.headerHeight()).alignItems(VerticalAlign.Center).padding({ right: this.wide() ? Tokens.page : 0 })
  }
  private spaceSymbol(kind: string): Resource { return indexSpaceSymbol(kind); }
  private spaceColor(kind: string): ResourceColor { return indexSpaceColor(kind); }
  private spaceTitle(kind: string): string { return indexSpaceTitle(kind, this.model.profile.name); }
  private matchesDrawer(text: string): boolean { return !this.drawerSearch.trim() || text.toLowerCase().includes(this.drawerSearch.trim().toLowerCase()); }
  @Computed get drawerManagers(): ResourceRow[] {
    return this.model.listedManagers();
  }
  @Computed get drawerManager(): ResourceRow | undefined {
    return this.drawerManagers.find((row: ResourceRow) => row.id === this.model.profile.manager && !row.isInstallingManager());
  }
  @Computed get drawerHasMultipleInstalled(): boolean {
    return this.drawerManagers.filter((row: ResourceRow) => !row.isInstallingManager()).length > 1;
  }
  @Monitor('assistantMenuScope') assistantStatusClock(): void {
    if (this.assistantStatusTimer !== -1) clearInterval(this.assistantStatusTimer);
    this.assistantStatusTimer = -1;
    if (this.assistantMenuScope) {
      this.assistantMenuNow = Date.now();
      this.assistantStatusTimer = setInterval(() => { this.assistantMenuNow = Date.now(); },15000);
    }
  }
  private assistantMenuAction(scope: string, destination: string, row?: ResourceRow): void {
    if (!scope || this.assistantMenuScope !== scope || this.model.scope() !== scope || !this.drawerAcceptsTap()) return;
    this.assistantMenuScope = '';
    if (row) {
      const target = this.drawerManagers.find((item: ResourceRow) => item.id === row.id);
      if (!target) return;
      if (!target.isInstallingManager()) { this.model.selectListedManager(target.id,scope); return; }
      this.spacesShown = false;
      this.settingsPage = 'managers';
      this.stack.pushPath({name:'settings',param:NavigationContext.installingManager(scope,target.id)});
      this.savePath(); return;
    }
    this.spacesShown = false;
    this.openSettings(destination);
  }
  @Builder managerChoice(row: ResourceRow, scope: string) {
    IndexManagerChoiceRow({
      row,
      scope,
      currentManagerId: this.model.profile.manager,
      rosterDefaultId: this.model.rosterDefaultId,
      drawerHasMultipleInstalled: this.drawerHasMultipleInstalled,
      managerWellSize: this.phone.assistantWell(),
      avatarBgColor: this.phone.assistantAvatarColor(row),
      menuTintColor: this.phone.assistantMenuTint(),
      subtitle: this.phone.managerLine(row),
      onSelect: (selectedScope: string, selectedRow: ResourceRow): void => {
        this.assistantMenuAction(selectedScope, '', selectedRow);
      }
    })
  }
  private assistantCommandsVisible(): boolean {
    return this.shellEntryVisible('core/spaces.assistant-menu', 'core/spaces.new-assistant') ||
      this.shellEntryVisible('core/spaces.assistant-menu', 'core/spaces.manage-assistants');
  }
  @Builder assistantMenuCommand(create: boolean, scope: string) {
    if (this.shellEntryVisible('core/spaces.assistant-menu', create ? 'core/spaces.new-assistant' : 'core/spaces.manage-assistants')) Button({type:ButtonType.Normal}) {
      Row({space:12}) {
        Stack() {
          Circle().width(this.phone.assistantWell()).height(this.phone.assistantWell()).fill(create ? this.phone.assistantMenuTint() : $r('app.color.persona_switcher_ink')).opacity(0.15)
          SymbolGlyph(create ? Symbols.plus : Symbols.gear).fontSize(Tokens.interfaceFontVp(create ? 17 : 19,this.environment.fontScale)).fontWeight(600)
            .fontColor([create ? this.phone.assistantMenuTint() : $r('app.color.persona_switcher_ink')])
        }
        Text(tr(create ? 'phone_new_assistant' : 'phone_manage_assistants') + (create ? '' : '…')).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(create ? 600 : FontWeight.Normal).fontColor(create ? this.phone.assistantMenuTint() : $r('app.color.persona_switcher_ink'))
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
      }.width('100%').padding({left:8,right:8}).constraintSize({minHeight:PhoneStyle.sidebarMetric(44,this.environment.fontScale)})
    }.width('100%').padding(0).backgroundColor(Color.Transparent)
      .onClick(() => this.assistantMenuAction(scope,create ? 'phone_new_assistant' : 'managers'))
      .id(create ? 'spaces.new_assistant' : 'spaces.manage_assistants')
  }
  private toggleNarrowFullscreen(scope: string): void { if (!scope || this.assistantMenuScope !== scope || this.model.scope() !== scope || !this.drawerAcceptsTap()) return; this.assistantMenuScope = ''; this.narrowFullscreen = !this.narrowFullscreen; this.environment.setComputerImmersive(this.narrowFullscreen); }
  @Builder drawerManagerMenu(scope: string) { SystemThemeScope() {
    Column() {
      if (this.drawerManagers.length) {
        Scroll() { Column() { ForEach(this.drawerManagers,(row:ResourceRow) => { this.managerChoice(row,scope); },(row:ResourceRow) => row.key()) }.width('100%') }
          .width('100%').constraintSize({maxHeight:this.managerListHeight()}).scrollBar(BarState.Auto).id('spaces.assistant_list')
        if (this.assistantCommandsVisible()) Divider().color(Colors.divider).strokeWidth(0.33).margin({left:8,right:8,top:4,bottom:4})
      }
      this.assistantMenuCommand(true,scope); this.assistantMenuCommand(false,scope)
      if (shouldShowNarrowSidebarFullscreen(this.wide(), !!this.fullscreenComputer)) Button({type:ButtonType.Normal}) {
        Row({space:12}) {
          Stack() { Circle().width(this.phone.assistantWell()).height(this.phone.assistantWell()).fill($r('app.color.persona_switcher_ink')).opacity(0.15); SymbolGlyph(this.narrowFullscreen ? Symbols.collapse : Symbols.expand).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).fontWeight(600).fontColor([$r('app.color.persona_switcher_ink')]) }
          Text(tr(this.narrowFullscreen ? 'sidebar_exit_fullscreen' : 'sidebar_enter_fullscreen')).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor($r('app.color.persona_switcher_ink')).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
        }.width('100%').padding({left:8,right:8}).constraintSize({minHeight:PhoneStyle.sidebarMetric(44,this.environment.fontScale)})
      }.width('100%').padding(0).backgroundColor(Color.Transparent).accessibilityText(tr(this.narrowFullscreen ? 'sidebar_exit_fullscreen' : 'sidebar_enter_fullscreen')).onClick(() => this.toggleNarrowFullscreen(scope)).id('spaces.narrow_fullscreen')
    }.width(this.phone.assistantMenuWidth()).padding(8).backgroundColor($r('app.color.persona_switcher_surface')).id('spaces.assistant_panel')
  } }
  private assistantMenuOptions(scope: string, epoch: number): CustomPopupOptions {
    return { builder: (): void => this.drawerManagerMenu(scope), placement: Placement.Bottom, width: this.phone.assistantMenuWidth(),
      offset:{x:3,y:PhoneStyle.formSize(0,-1/3,this.environment.fontScale)}, enableArrow:true, arrowHeight:13, arrowWidth:26, targetSpace:0, radius:16, popupColor:$r('app.color.persona_switcher_surface'),
      backgroundBlurStyle:BlurStyle.NONE, mask:true, autoCancel:true, focusable:true,
      onStateChange:(state:PopupStateChangeParam):void => { if (!state.isVisible && epoch === this.assistantMenuEpoch) this.assistantMenuScope = ''; } };
  }
  @Builder assistantHeading(row: ResourceRow) {
    Row() {
      Button({ type: ButtonType.Normal }) {
        ShellAssistantLabel({ row, look: this.look, subtitle: this.phone.managerLine(row), minHeight: this.drawerMetric(44) })
      }.width('100%').padding(0).backgroundColor(Color.Transparent)
        .accessibilityText([tr('phone_switch_assistant'), row.title || row.id, this.phone.managerLine(row)].filter((s: string) => !!s).join(' · '))
        .onClick(() => { if (this.drawerAcceptsTap()) { Haptics.tap(); this.assistantMenuEpoch++; this.assistantMenuScope = this.model.scope(); } })
        .bindPopup(!!this.assistantMenuScope && this.assistantMenuScope === this.model.scope(),this.assistantMenuOptions(this.assistantMenuScope,this.assistantMenuEpoch)).id('spaces.assistant_switcher')
    }.layoutWeight(1).clip(true).justifyContent(FlexAlign.Start)
  }
  @Computed get drawerAgentRows():ResourceRow[] {
    if (!this.mergedPhone()) return [];
    return this.model.directorySessions.filter((r:ResourceRow) => !Wire.bool(r.data(),'assistant') && !Wire.bool(r.data(),'archived') && !Wire.bool(r.data(),'is_subagent'))
      .sort((a:ResourceRow,b:ResourceRow) => (Date.parse(Wire.text(b.data(),'updated_at')) || 0) - (Date.parse(Wire.text(a.data(),'updated_at')) || 0));
  }
  @Computed get shellHasInboxAction(): boolean {
    if (!this.model.inboxPageVisible()) return false;
    return this.model.inbox.some((row:ResourceRow) => !row.isDone() && inboxTier(row.data()) === 'action');
  }
  private placeCount(kind:string): number {
    if (kind === 'inbox') return this.model.inbox.filter((row:ResourceRow) => !row.isDone() &&
      inboxTier(row.data()) === 'action' && !Wire.bool(row.data(),'read')).length;
    return this.model.phoneTodoBadge();
  }
  private drawerMetric(points: number): number {
    return this.wide() ? points : PhoneStyle.sidebarMetric(points,this.environment.fontScale);
  }
  @Builder drawerDivider() {
    ListItem() {
      Divider().color(Colors.divider).strokeWidth(Tokens.divider)
        .margin({left:12,right:12,top:this.wide() ? 4 : 8,bottom:this.wide() ? 6 : 8})
    }
  }
  @Builder spaceRow(kind: string, inDrawer: boolean = true) {
    if (this.matchesDrawer(this.spaceTitle(kind))) ListItem() {
      if (kind === 'persona' && this.look.sidebarConversationTreeEnabled) {
        SidebarDirectionEntry({ model: this.model, tree: this.sidebarDirectionTree, home: 'main', label: this.spaceTitle(kind),
          selected: this.drawerPlaceSelected(kind), onActivate: () => { if (!inDrawer || this.drawerAcceptsTap()) this.openSpace(kind); },
          onTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row, inDrawer), content: () => { this.spaceRowLabel(kind); } })
      } else this.spaceRowLabel(kind)
    }.borderRadius(10).backgroundColor(this.drawerPlaceSelected(kind) ? this.wide() ? Colors.control : Colors.phoneDrawerSelection : Color.Transparent)
      .selectable(this.wide()).selected(this.wide() && this.drawerPlaceSelected(kind))
      .accessibilitySelected(this.drawerPlaceSelected(kind))
      .onClick(() => { if ((kind !== 'persona' || !this.look.sidebarConversationTreeEnabled) && (!inDrawer || this.drawerAcceptsTap())) this.openSpace(kind); }).id('spaces.' + kind)
  }
  @Builder private spaceRowLabel(kind: string) {
    ShellDrawerLabel({ symbol: this.spaceSymbol(kind), title: this.spaceTitle(kind), kind,
      count: kind === 'inbox' || kind === 'todo' ? this.placeCount(kind) : 0,
      wide: this.wide(), fontScale: this.environment.fontScale,
      compact: this.wide() ? Tokens.isCompactWidth(this.activeFoldLayout.masterWidth) : this.environment.isCompactSlab })
  }
  private arrangedSpaces(context: 'drawer' | 'wide' | 'rail'): string[] {
    let available: string[];
    if (context === 'drawer') {
      available = this.wide() || this.mergedPhone()
        ? ['overview', 'agents', 'projects', 'recordings', 'inbox', 'todo', 'schedules', 'knowledge', 'health', 'resources', 'applications']
        : ['overview', 'recordings', 'inbox', 'todo', 'schedules', 'knowledge', 'health', 'resources', 'applications'];
    } else if (context === 'wide') {
      available = ['overview', 'inbox', 'todo', 'knowledge', 'health', 'resources', 'applications', 'settings'];
    } else {
      available = ['overview', 'inbox', 'todo', 'knowledge', 'health', 'resources', 'settings'];
    }
    const gated = available.filter((kind: string) => {
      if (kind === 'inbox') return this.model.inboxPageVisible();
      if (kind === 'todo') return this.model.todosPageVisible();
      if (kind === 'knowledge') return this.model.knowledgePageVisible();
      if (kind === 'applications') return this.applications.visible;
      return true;
    });
    return this.model.arrangedSidebarSpaces(gated);
  }

  @Builder spacesContent() {
    Column() {
      if (!this.wide() && !this.drawerSearching) {
        Row({ space: 8 }) {
          if (this.drawerManager) this.assistantHeading(this.drawerManager)
          else Text(tr('persona')).fontSize(Tokens.typeSize('display', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('display')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSize('display', this.environment.isCompactSlab))).fontWeight(FontWeight.Bold).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
          PhoneIconButton({symbol: $r('sys.symbol.magnifyingglass'), label:tr('search'), identity:'spaces.search_toggle', controlDiameter:this.drawerMetric(40),
            action:() => { if (this.drawerAcceptsTap()) { this.drawerSearch = ''; this.drawerSearching = true; } }})
        }.width('100%').padding({left:16,right:16,top:8,bottom:8})
      }
      if (!this.wide() && this.drawerSearching) {
        PhoneConversationSearch({model:this.model,inline:true,showScopes:this.mergedPhone() || this.model.section === 1 || this.model.section === 4,
          onCancel:() => this.drawerSearching = false,onOpen:(row:ResourceRow,hit:string) => this.openPickedChat(row,hit)}).layoutWeight(1)
      } else {
      Stack({ alignContent: Alignment.Bottom }) {
      List() {
        this.spaceRow('persona')
        this.drawerDivider()
        ForEach(this.arrangedSpaces('drawer'), (kind: string) => {
          if (kind === 'inbox') {
            if (this.model.inboxPageVisible()) this.spaceRow('inbox')
          } else if (kind === 'todo') {
            if (this.model.todosPageVisible()) this.spaceRow('todo')
          } else {
            this.spaceRow(kind)
          }
        }, (kind: string) => kind)
        if (!this.wide()) this.drawerDivider()
        if (this.wide() && this.model.arrangedSidebarSpaces(['settings']).includes('settings')) this.spaceRow('settings')
        this.sidebarChats(true)
        ListItem() {
          Row({ space: 16 }) {
            SymbolGlyph(Symbols.persona).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.ink]).width(this.drawerMetric(24))
            Text(tr('flow_all_chats')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
            if (this.model.allChatsTotal()) {
              Text(this.model.allChatsTotal())
                .fontSize(Tokens.typeSize('secondary', false))
                .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary).maxLines(1)
                .accessibilityText(tr('phone_all_chats_total').replace('{count}', this.model.allChatsTotal()))
                .id('spaces.all_chats.total')
            }
            SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
          }
            .width('100%').constraintSize({minHeight:this.drawerMetric(44)}).padding({left:12,right:12})
        }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.autoChatsSheetShown = true; } }).id('spaces.all_chats')
        if (this.model.connected) {
          if (this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-spaces')) ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.square_stack_3d')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
              Text(tr('spaces_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.spacesSheetShown = true; } }).id('spaces.domain_spaces')
          if (this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-directions')) ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.pin')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.working]).width(this.drawerMetric(24))
              Text(tr('directions_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.directionsSheetShown = true; } }).id('spaces.directions_sheet')
          if (this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-full-search')) ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph(Symbols.search).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
              Text(tr('assistant_full_search_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.fullSearchSheetShown = true; } }).id('spaces.full_search')
          if (this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-standing-auth')) ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.checkmark_shield')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.ai]).width(this.drawerMetric(24))
              Text(tr('standing_auth_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.standingAuthSheetShown = true; } }).id('spaces.standing_auth')
          if (this.model.machines.length > 0 && supportsTerminalsDirectory(this.model.features, this.model.demo)) {
            ListItem() {
              Row({ space: 16 }) {
                SymbolGlyph($r('sys.symbol.code')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.teal]).width(this.drawerMetric(24))
                Text(tr(supportsHomeTerminal(this.model.features, this.model.demo) ? 'home_terminal_title' : 'terminals_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
            }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; if (supportsHomeTerminal(this.model.features, this.model.demo)) this.sheets.openHomeTerminal(); else this.openTerminalsFor(); } }).id('spaces.terminals')
          }
          if (this.model.connected && (this.model.features.includes('web_publishing') || this.model.demo) && this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-published-pages')) {
            ListItem() {
              Row({ space: 16 }) {
                SymbolGlyph($r('sys.symbol.globe_badge_heart')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
                Text(tr('web_publish_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
            }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.webPublishSheetOpen = true; } }).id('spaces.published_pages')
          }
        }
        if (starredStore.isOffered(this.model) && this.shellEntryVisible('core/navigation.drawer-actions', 'core/navigation.drawer-starred')) {
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.star')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.working]).width(this.drawerMetric(24))
              Text(tr('starred_messages')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.starredSheetShown = true; } }).id('spaces.starred')
        }
        if (this.model.connected) {
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.archivebox')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.secondary]).width(this.drawerMetric(24))
              Text(tr('archived_chats')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              if (this.model.conversations.filter((row: ResourceRow) => Wire.bool(row.data(), 'archived') && !isDeletedConversation(row.data())).length > 0) {
                Text(String(this.model.conversations.filter((row: ResourceRow) => Wire.bool(row.data(), 'archived') && !isDeletedConversation(row.data())).length))
                  .fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              }
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.sheets.archivedSheetShown = true; } }).id('spaces.archived')
        }
        if (this.mergedPhone() && this.drawerAgentRows.length) {
          ListItem() {
            Row() {
              Text(tr('agents')).fontSize(Tokens.typeSectionHeader).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600).fontColor(Colors.secondary).layoutWeight(1)
              Text(String(this.drawerAgentRows.length)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              SymbolGlyph(this.drawerAgentsExpanded ? Symbols.down : Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({minHeight:44}).padding({left:12,right:12}).onClick(() => { if (this.drawerAcceptsTap()) this.drawerAgentsExpanded = !this.drawerAgentsExpanded; }).id('spaces.agent_group')
          }
          if (this.drawerAgentsExpanded) ForEach(this.drawerAgentRows.slice(0,12),(r:ResourceRow) => {
            ListItem() {
              Row({space:16}) {
                SymbolGlyph(Symbols.agent).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.secondary]).width(this.drawerMetric(24))
                Column({space:2}) {
                  Text(r.title || tr('agents')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                  Text(Wire.text(r.data(),'last_text') || r.path).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              }.padding({left:12,right:12,top:5,bottom:5}).width('100%').constraintSize({minHeight:42})
            }.onClick(() => { if (this.drawerAcceptsTap()) this.openPickedChat(r); }).accessibilityGroup(true).id('spaces.agent')
          },(r:ResourceRow) => r.key() + ':' + r.title + ':' + r.state + ':' + Wire.text(r.data(),'last_text'))
        }
        if (this.wide() || this.mergedPhone()) this.spaceRow('hub')
        if (this.wide() && !this.rail()) this.spaceRow('collapse')
      }.scrollBar(BarState.Off).width('100%').height('100%').padding({left:this.wide() ? 5 : 8,right:this.wide() ? 5 : 8,bottom:36})
      Row()
        .width('100%')
        .height(36)
        .linearGradient({
          direction: GradientDirection.Bottom,
          colors: [[this.wide() ? Colors.surfaceTransparent : Colors.phoneDrawerSurfaceTransparent, 0], [this.wide() ? Colors.surface : Colors.phoneDrawerSurface, 1]]
        })
        .hitTestBehavior(HitTestMode.None)
        .accessibilityLevel('no')
      }.width('100%').layoutWeight(1)
      }
      Row({space:8}) {
        if (!this.wide()) {
          Button({type:ButtonType.Capsule}) {
            Row({space:6}) {
              SymbolGlyph(Symbols.edit).fontSize('16vp').fontColor([Colors.onAction])
              Text(tr('phone_new_chat_title'))
                .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                .fontWeight(600).fontColor(Colors.onAction)
            }
          }.constraintSize({minHeight:this.drawerMetric(46)}).padding({left:24,right:24,top:8,bottom:8}).backgroundColor(Colors.action).accessibilityText(tr('phone_new_chat_title'))
            .onClick(() => { if (!this.drawerAcceptsTap()) return; this.spacesShown = false; if (this.model.section !== 0) this.changeSection(0); this.newConversation(); }).id('spaces.new')
        }
        Blank().layoutWeight(1)
        PhoneIconButton({symbol:Symbols.gear,label:tr('settings'),identity:'spaces.settings',controlDiameter:this.spacesSettingsDiameter(),action:() => { if (this.wide()) { this.spacesShown = false; this.openSpace('settings'); } else if (this.drawerAcceptsTap()) this.openSpace('settings'); }})
          .bindSheet($$this.routes.phoneSettingsShown, this.phoneSettings(), {height: this.phone.compactFormHeight(),showClose:false,dragBar:false,backgroundColor:Colors.sheetBackground,
            onWillDismiss:(dismiss:DismissSheetAction) => {
              if (dismiss.reason === DismissReason.PRESS_BACK && this.phoneSettingsPage) this.backPhoneSetting();
              else dismiss.dismiss();
            }})
      }.width('100%').padding(this.wide() ? {left:16,right:16,top:8,bottom:4} : {left:20,right:20,top:12,bottom:6})
    }.width('100%').height('100%').padding({bottom:this.spacesFooterBottom()}).backgroundColor(this.wide() ? Colors.surface : Colors.phoneDrawerSurface)
      .id('shell.spaces.content').onAreaChange(() => this.measureSpaces())
  }
  private spacesFooterBottom(): number { return unfoldedSidebarFooterBottomVp(this.activeFoldLayout.posture, this.wide() && this.activeFoldLayout.isFoldableSplit, this.environment.keyboardHeightPx > 0, this.safeBottomInsetVp(), this.spacesInset + 12, this.environment.isFoldable, this.wide() ? 4 : 6, this.spacesInset, this.environment.fontScale); }
  private spacesSettingsDiameter(): number { return unfoldedSidebarFooterCapsuleVp(this.activeFoldLayout.posture, this.wide() && this.activeFoldLayout.isFoldableSplit, this.environment.keyboardHeightPx > 0, this.safeBottomInsetVp(), this.drawerMetric(this.wide() ? 40 : 46), this.environment.isFoldable); }
  private railExpandDiameter(): number { return unfoldedSidebarFooterCapsuleVp(this.activeFoldLayout.posture, this.wide() && this.activeFoldLayout.isFoldableSplit, this.environment.keyboardHeightPx > 0, this.safeBottomInsetVp(), 40, this.environment.isFoldable); }
  private railFooterBottom(): number { return unfoldedSidebarFooterBottomVp(this.activeFoldLayout.posture, this.wide() && this.activeFoldLayout.isFoldableSplit, this.environment.keyboardHeightPx > 0, this.safeBottomInsetVp(), 14, this.environment.isFoldable, 0, 0, this.environment.fontScale); }
  private sidebarListBottom(): number { return unfoldedSidebarFooterBottomVp(this.activeFoldLayout.posture, this.wide() && this.activeFoldLayout.isFoldableSplit, this.environment.keyboardHeightPx > 0, this.safeBottomInsetVp(), Tokens.listTail, this.environment.isFoldable, 0, 0, this.environment.fontScale); }
  private splitMasterMinWidth(): number { return resolveSplitMasterMinWidthVp(this.activeFoldLayout.masterMin, this.activeFoldLayout.masterMax, this.activeFoldLayout.detailMin, this.workstation.effectiveWindowWidthVp()); }
  private measureSpaces(): void {
    if (!this.spacesLayoutReady) return;
    try {
      const value = nativeSheetInset(this.getUIContext(), 'shell.spaces.content', this.environment.safeBottomPx);
      if (Math.abs(value - this.spacesInset) > 0.1) this.spacesInset = value;
    } catch (_) { /* Keep the last measurement during dismissal. */ }
  }
  @Monitor('environment.safeBottomPx') safeBottomChanged(): void { this.measureSpaces(); }
  @Monitor('launch.showSheet', 'routes.spacesShown') modalChanged(): void {
    if (!this.showSheet && this.sheetKind === 'connect') {
      this.pairingRevision++; this.scanRevision++; phonePasswordLogin.cancel();
      this.scanning = false; this.passwordAuthorizing = false; this.clearPairTransport();
    }
    if (!this.showSheet && !this.spacesShown) this.ensureMainDestination();
  }
  private destinationMenuItems(name: string, param: Object): NavigationMenuItem[] {
    if (name === 'knowledge' && this.routeRow(param).path === 'recordings') {
      return [{ value: tr('tags'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.label')), isEnabled: this.targetReady(name, param),
        action: () => { if (this.activeChild === this.childKey(name, param)) this.recordingEditRevision++; } }];
    }
    if (name === 'settings' && this.routes.isAdminPage(this.settingsKind(param))) return this.adminMenus(name, param);
    if (name === 'extension' && this.routes.applicationAllowed(param)) return this.extensionMenus(name, param);
    if (this.mainDestination(name, param) && !this.wide()) return [];
    if (name === 'session' || name === 'conversation' || name === 'tools' && !this.wide()) return [{ value: tr('more'), icon: $r('sys.media.ohos_ic_public_more'), isEnabled: this.targetReady(name, param), action: () => this.showChatActions(name, param) }];
    return [];
  }
  private chatMenuOptions(revision: number): MenuOptions {
    return { onDisappear: () => this.closeChatActions(revision) };
  }
  private shellFor(owner: ClientModel): ShellPlacements {
    return new ShellPlacements(owner.publicPlacementRead, this.placementFormFactor());
  }
  @Computed get showDirectionBadges(): boolean {
    return false && showDirectionBadges(this.model.publicPlacementRead, this.placementFormFactor(), this.model.conversationPinsOrthogonal());
  }
  @Computed get chatHeaderLayout(): ConversationHeaderLayout {
    return this.shellFor(this.detailModel).header;
  }
  private startActionInTitle(): boolean {
    if (this.model.section === 0) return this.shellFor(this.model).newChatInTitle;
    if (this.model.section !== 1) return true;
    return this.shellFor(this.model).newAgentInTitle;
  }
  private hasChatActionTitle(name: string, param: Object): boolean {
    if (this.mainDestination(name, param)) return this.wide() ? true : this.compactPaletteOnRight();
    return this.wide() ? !this.hideChatTitle(name, param) : this.compactChatMenu(name);
  }
  private pinnedChatActions(name: string, param: Object): ChatActionEntry[] {
    return this.hasChatActionTitle(name, param) ?
      pinnedConversationActions(this.chatHeaderLayout, () => this.collectChatActions(name, param)) : [];
  }
  @Builder placedChatTitleActions(name: string, param: Object, diameter: number, showTopicsBadge: boolean = true) {
    ConversationHeaderShortcuts({ model: this.detailModel, layout: this.chatHeaderLayout, actions: this.pinnedChatActions(name, param),
      diameter: diameter, showTopicsBadge: showTopicsBadge,
      onTopics: () => { this.sheets.topicsConversationId = this.detailModel.selected.session || this.detailModel.selected.id; this.sheets.topicsSheetShown = true; },
      canRun: (menuID: string) => this.pinnedChatActions(name, param).some((action: ChatActionEntry) => action.identity === menuID) })
  }
  @Computed get placedChatMenuActions(): ChatActionEntry[] {
    return compactWorkspaceMenu(this.shellFor(this.detailModel),
      overflowConversationActions(this.chatMenuActions, this.chatHeaderLayout, this.pinnedChatActions(this.shownName, this.shownParam)));
  }
  private placementFormFactor(): UIPlacementFormFactor { return this.wide() ? 'regular' : 'compact'; }
  private headerMenuEntryVisible(identity: string): boolean {
    return headerMenuActionVisible(this.model.publicPlacementRead, this.placementFormFactor(), identity);
  }
  private shellEntryVisible(regionId: string, entryId: string): boolean {
    return regionActionVisibility(this.model.publicPlacementRead, this.placementFormFactor(), regionId, entryId) !== 'hidden';
  }
  private screenEntryVisible(): boolean {
    return regionActionVisibility(this.model.publicPlacementRead, this.placementFormFactor(),
      'core/conversation.header-actions',
      'core/conversation.screen') !== 'hidden';
  }
  @Builder chatActionsMenu() {
    TitleSessionActionsMenu({ model: this.detailModel, placementFormFactor: this.placementFormFactor(), reviewMenu: this.sessionReviewMenu, actions: this.placedChatMenuActions, revision: this.chatMenuRevision })
  }
  private closeChatActions(revision: number): void {
    if (revision !== this.chatMenuRevision) return;
    this.chatTitleMenuVisible = false; this.chatBodyMenuVisible = false;
  }
  private dismissChatActions(): void {
    this.chatMenuRevision++; this.chatTitleMenuVisible = false; this.chatBodyMenuVisible = false; this.chatMenuActions = [];
    this.sessionReviewMenu?.syncTarget(this.detailModel);
  }
  private async triggerDetailAutoRename(owner: ClientModel): Promise<void> {
    const target = owner.selected;
    const label = target.title || tr('agent_untitled');
    const err = await owner.autoRenameAgent(target);
    if (err && this.detailModel === owner) {
      Haptics.error();
      toastCenter.error(trError(err) + ' · ' + label);
    }
  }
  private openVoiceAction(): void {
    this.openSettings('voice', true);
  }
  private appendWave40ChatActions(owner: ClientModel, valid: () => boolean, sheets: ChatActionEntry[], isMainChat: boolean, isSubagentChat: boolean): void {
    try {
      buildWave40ChatActions(this.getUIContext(), owner, valid, sheets, isSubagentChat, (row: ResourceRow): void => { this.sheets.agentSharingRow = row; this.sheets.agentSharingSheetOpen = true; }, (deletedId: string): void => { this.routes.onConversationDeleted(deletedId); });
    } catch (_) { /* No action can be presented without its window. */ }
    const d = owner.selected.data(), sid = (owner.selected.session || owner.selected.id || '').trim(), bg = Wire.text(Wire.parse(owner.sidebarConfig), 'background_supervisor');
    if (owner.selected.kind === 'conversation' && !!sid && canStartNewSegment({ supportsNewSegment: Array.isArray(owner.features) && owner.features.includes(ASSISTANT_NEW_SEGMENT_FEATURE), demo: owner.demo, isAssistantConversation: true, isMainChat: isMainChat || (!!owner.mainId && sid === owner.mainId), isBackgroundSupervisor: (!!bg && sid === bg) || Wire.bool(d, 'supervisor') || Wire.text(d, 'origin') === 'supervisor', archived: Wire.bool(d, 'archived'), guest: Wire.bool(d, 'guest'), paneId: Wire.text(d, 'pane_id'), isSubagent: isSubagentChat, viewerRole: owner.viewerRole })) sheets.push({ title: tr('assistant_new_segment_action'), identity: 'chat.actions.new_segment', group: 'chat', symbol: $r('sys.symbol.arrow_clockwise'), action: () => { if (valid()) this.assistantModelRequest++; } });
  }
  private collectChatActions(name: string, param: Object): ChatActionEntry[] {
    const owner = this.detailModel, key = owner.selected.key(), generation = owner.connectionGeneration(), scope = owner.scope();
    const valid = (): boolean => this.activeChild === this.childKey(name, param) && this.targetReady(name, param) &&
      this.detailModel === owner && owner.owns(generation, scope) && owner.selected.key() === key;
    if (!valid()) return [];
    const sheets: ChatActionEntry[] = [];
    if (this.mainDestination(name, param)) {
      sheets.push({ title: tr('new_chat'), identity: 'chat.actions.new_chat', group: 'chat', symbol: Symbols.edit,
        action: () => { if (valid()) this.newConversation(); } });
    }
    const computer = this.selectedComputer();
    if (owner.connected && owner.selected.kind==='conversation' && owner.features.includes('direction_sessions') &&
      owner.repo().isDefaultManager() && this.directionPermissionRoutes.isDirection(new ChatActionTarget(owner, owner.selected))) {
      sheets.push({title:tr('phone_default_permissions'),identity:'direction-default-permissions',group:'controls',symbol:$r('sys.symbol.checkmark_shield'),
        action:()=>{ if (valid()) { this.routes.directionPermissionsTarget=JSON.stringify([owner.scope(),owner.selected.key()]);
          this.routes.directionPermissionsVisible=true; } }});
    }
    if (computer) sheets.push({ title: tr('session_computer_screen'), identity: 'session.mode.computer_screen', group:'workspace', symbol:$r('sys.symbol.display'), action: () => {
      if (!valid()) return;
      const current = this.selectedComputer();
      if (current && current.key() === computer.key()) this.openComputer(current);
    } });
    if (!this.wide() && owner.selected.machine && (name === 'session' || name === 'tools')) {
      if (name === 'tools') sheets.push({title: tr('session_back_to_chat'), identity: 'session.mode.chat', group:'workspace', symbol:Symbols.persona,
        action: () => { if (valid()) this.phoneBack(); }});
      const tabs: Map<string, number> = new Map<string, number>([['terminal', 2], ['git', 1], ['files', 0], ['preview', 4]]);
      const symbols: Map<string, Resource> = new Map<string, Resource>([['terminal', $r('sys.symbol.code')],
        ['git', $r('sys.symbol.arrow_triangle_merge')], ['files', Symbols.folder], ['preview', $r('sys.symbol.eye')]]);
      tabs.forEach((pick: number, label: string) => {
        const identity = (label === 'git' || label === 'files' && name === 'tools' ? 'workspace.mode.' : 'session.mode.') + label;
        sheets.push({title: tr(label), identity, group:'workspace', symbol:symbols.get(label), action: () => {
          const id = compactWorkspacePlacementID(identity);
          if (!valid() || (id && this.shellFor(owner).workspaceTabs.visibility.get(id) !== 'more')) return;
          if (name === 'tools') owner.selectWorkspaceTab(pick);
          else this.openTools('', pick);
        }});
      });
    }
    const main = this.model.mainActivityRow();
    if (main && name === 'conversation' && owner.target(owner.selected) === this.model.target(main) &&
      this.headerMenuEntryVisible('background-activity-menu')) {
      sheets.push({ title: tr('background_activity'), identity: 'background-activity-menu', group:'workspace', symbol:$r('sys.symbol.bolt'), action: () => { if (valid()) this.openActivity(); } });
    }
    if (owner.isChat() && owner.selected.machine) sheets.push({ title: tr('interaction_history'), group:'workspace', symbol:$r('sys.symbol.clock'), action: () => { if (valid()) this.routes.openHistory(); } });
    if (owner.selected.machine && (this.wide() || name === 'conversation')) sheets.push({ title: tr('workspace'), group:'workspace', symbol:Symbols.apps, action: () => { if (valid()) this.openTools(); } });
    const canEdit = owner.connected && !owner.demo;
    if (owner.selected.kind !== 'session' || canEdit && sessionModeAvailable(owner.selected, 'permission_mode')) sheets.push({ title: tr('permissions'), group:'controls', symbol:$r('sys.symbol.checkmark_shield'), action: () => { if (valid()) this.openSettings('session_permissions', true); } });
    sheets.push({ title: tr('voice'), group:'controls', symbol:$r('sys.symbol.mic'), action: () => {
      if (!valid()) return;
      if (typeof this.openVoiceAction === 'function') this.openVoiceAction();
      else this.openSettings('voice', true);
    } });
    if (canEdit && sessionModeAvailable(owner.selected, 'effort')) sheets.push({ title: tr('effort'), group:'controls', symbol:$r('sys.symbol.slider_horizontal_2'), action: () => { if (valid()) this.openSettings('session_effort', true); } });
    if (canEdit && sessionModeAvailable(owner.selected, 'model')) sheets.push({ title: tr('model'), group:'controls', symbol:$r('sys.symbol.square_stack_3d'), action: () => { if (valid()) this.openSettings('session_model', true); } });
    if (owner.connected && owner.selected.kind === 'conversation' && Array.isArray(owner.features) && pickerAvailable(true, owner.features)) {
      sheets.push({
        title: tr('model'),
        identity: 'chat.actions.assistant_model',
        group: 'controls',
        symbol: $r('sys.symbol.square_stack_3d'),
        action: () => { if (valid()) { this.assistantModelRequest++; } }
      });
    }
    if ((canEdit || owner.demo) && sessionModeAvailable(owner.selected, 'service_tier')) sheets.push({ title: tr('session_speed'), identity: 'chat.actions.speed', group:'controls', symbol:$r('sys.symbol.bolt'), action: () => { if (valid()) this.openSettings('session_speed', true); } });
    if (owner.selected.kind === 'conversation' && (owner.selected.session || owner.selected.id)) {
      sheets.push({
        title: tr('topics_title'),
        identity: 'chat.actions.topics',
        group: 'chat',
        symbol: $r('sys.symbol.list_bullet'),
        action: () => {
          if (valid()) {
            this.sheets.topicsConversationId = owner.selected.session || owner.selected.id;
            this.sheets.topicsSheetShown = true;
          }
        }
      });
    }
    if (owner.isChat() && owner.timelineHighlights) {
      sheets.push({ title: tr('important_turns_title'), identity: 'chat.actions.important_turns', group: 'chat', symbol: Symbols.spaces, action: () => { if (valid()) { this.importantTurnsRequest++; } } });
    }
    if (owner.isChat() && owner.messages.length > 0) {
      sheets.push({ title: tr('export_chat'), identity: 'chat.actions.export', group:'chat', symbol:$r('sys.symbol.share'), action: () => { if (valid()) this.openChatExport(); } });
    }
    if (owner.selected.kind === 'session' && owner.canAutoRenameAgent(owner.selected)) {
      sheets.push({
        title: tr(owner.isAutoRenamingRow(owner.selected) ? 'agent_renaming' : 'agent_auto_rename'),
        identity: 'chat.actions.autoname',
        group: 'chat',
        symbol: $r('sys.symbol.wand_and_stars'),
        action: () => { if (valid() && !owner.isAutoRenamingRow(owner.selected)) { void this.triggerDetailAutoRename(owner); } }
      });
    }
    const sid = owner.selected.session || owner.selected.id;
    const selectedData = owner.selected.data();
    const isSubagentChat = sid.includes('@') || Wire.bool(selectedData, 'is_subagent') || Wire.text(selectedData, 'source_kind') === 'subagent_transcript';
    const isMainChat = owner.selected.kind === 'conversation' && sid === owner.mainId && (!owner.mainMachineId || owner.selected.machine === owner.mainMachineId);
    if (typeof owner.canAskOnTheSide === 'function' && owner.canAskOnTheSide(owner.selected)) {
      sheets.push({
        title: tr('ask_on_side'),
        identity: 'chat.actions.ask_side',
        group: 'chat',
        symbol: $r('sys.symbol.message'),
        action: () => { if (valid()) { this.askSideRequest++; } }
      });
    }
    if (owner.connected && owner.isChat() && !isMainChat && !isSubagentChat && owner.selected.machine && (owner.demo || Wire.bool(selectedData, 'can_fork'))) {
      sheets.push({ title: tr('fork_continue_new_chat'), identity: 'chat.actions.fork', group:'chat', symbol:$r('sys.symbol.arrowshape_turn_up_right'), action: () => { if (valid()) { void this.forkCurrentChat(); } } });
    }
    if (typeof this.appendWave40ChatActions === 'function') {
      this.appendWave40ChatActions(owner, valid, sheets, isMainChat, isSubagentChat);
    }
    const identity = JSON.stringify([owner.scope(), owner.connectionGeneration(), owner.target()]);
    if (owner.canStop() && this.inlineStopIdentity !== identity) sheets.push({ title: tr('stop'), group:'chat', symbol:$r('sys.symbol.stop_circle'), action: () => { if (valid()) owner.stop(valid); } });
    return sheets;
  }
  private showChatActions(name: string, param: Object, fromBody: boolean = false): void {
    if (this.activeChild !== this.childKey(name, param) || !this.targetReady(name, param)) {
      this.dismissChatActions();
      return;
    }
    this.chatMenuRevision++;
    this.chatMenuActions = guardConversationLayoutActions(this.collectChatActions(name, param), () => this.placedChatMenuActions);
    this.sessionReviewMenu?.syncTarget(this.detailModel);
    if (this.sessionReviewMenu?.eligible(this.detailModel)) { void this.sessionReviewMenu.refresh(this.detailModel); }
    const hiddenTitle = this.mainDestination(name, param) || this.hideChatTitle(name, param);
    const body = hiddenTitle && (fromBody || !this.hasChatActionTitle(name, param));
    this.chatTitleMenuVisible = !body; this.chatBodyMenuVisible = body;
  }
  @Builder sidebarChats(drawer: boolean) {
    SidebarConversationGroups({ model: this.model, actions: this.conversationGroupActions, sections: this.sidebarGroups.sections, groupAction: this.sidebarGroups.action,
      tree: this.sidebarDirectionTree, treeEnabled: this.look.sidebarConversationTreeEnabled, onTreeTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row, drawer),
      recent: this.recentConversationRowBindings, order: this.conversationRowBindings, directions: this.directionRowBindings, pinned: this.pinnedConversationRowBindings, drawer, expanded: this.recentExpanded,
      search: drawer ? this.drawerSearch : '', derived: this.derivedSidebar, filter: this.derivedFilter,
      onSelectFilter: (index: number) => { this.derivedFilter = index; },
      selectedKey: this.chatSelectionShown('conversation') && this.detailModel === this.model ? this.model.target() : '',
      label: (row: ResourceRow): string => this.drawerRowLabel(row),
      recentChatMenuAvailable: (binding: BoundRow<ResourceRow>): boolean => canReorderRecentChat(this.model, binding.value, this.conversationRowBindings.length),
      onOpen: (row: ResourceRow) => { if (!drawer) this.openRow(row); else if (this.drawerAcceptsTap()) this.openPickedChat(row); },
      onVisible: (row: ResourceRow, ratio: number) => this.sidebarRowVisible(row, ratio),
      onToggle: () => { if (!drawer || this.drawerAcceptsTap()) this.recentExpanded = !this.recentExpanded; },
      tile: (binding: BoundRow<ResourceRow>, showState: boolean): void => this.sidebarChatTile(binding, drawer, showState) })
  }
  private sidebarRowVisible(row: ResourceRow, ratio: number): void {
    const key = this.model.scope() + this.model.target(row);
    if (ratio < 0) this.routes.rowVisibility.delete(key); else this.routes.rowVisibility.set(key, ratio);
    if (ratio < 0 || this.model.target() === this.model.target(row)) this.visibilityEpoch++;
  }
  @Builder sidebarChatTile(binding: BoundRow<ResourceRow>, drawer: boolean, showState: boolean) {
    if (drawer && !this.wide()) this.drawerNarrowTile(binding, showState)
    else SidebarConversationLabel({ model: this.model, row: binding.value, showDirectionBadges: this.showDirectionBadges, compact: Tokens.isCompactWidth(this.activeFoldLayout.masterWidth), showDetail: drawer })
  }
  @Builder groupEditorSheet() { SystemThemeScope() {
    if (this.conversationGroupActions.editor) ConversationGroupEditorSheet({ actions: this.conversationGroupActions,
      target: this.conversationGroupActions.editor, choices: this.sidebarGroups.choices })
  } }
  private syncConversationRows(): void {
    if (!this.sidebarMounted || (!this.wide() && !this.spacesShown && !this.conversationGroupActions.editor)) return;
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager]);
    this.sidebarTaskHistory.refresh(this.model,this.spacesShown || this.chatSearchShown && !this.startSearchInAgents || this.wide() && !this.rail());
    const derivedActive = this.model?.sidebarThreeColumnEnabled?.(this.wide() ? 'regular' : 'compact') ?? isSidebarDerivedNavEnabled();
    const filteredConvs = filterSidebarConversationRows(this.model.conversations.filter((c: ResourceRow) => !isDeletedConversation(c.readData())), derivedActive, (c: ResourceRow) => Wire.bool(c.readData(), 'derived'), (c: ResourceRow) => Wire.text(c.readData(), 'sidebar_kind', c.kind));
    this.conversationGroupActions.bind(this.model);
    const groups = this.sidebarGroups.project(this.model, filteredConvs, this.sidebarTaskHistory.known(this.model.scope()),
      this.conversationGroupActions, this.derivedSidebar ? this.derivedFilter : -1, this.sidebarDirectionTree.runningConversationIds(), this.wide() ? 'regular' : 'compact');
    const nextDir = reconcileBoundRows(this.directionRowBindings, groups.directions, (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    if (nextDir !== this.directionRowBindings) this.directionRowBindings = nextDir;
    const nextPin = reconcileBoundRows(this.pinnedConversationRowBindings, groups.pinned, (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    if (nextPin !== this.pinnedConversationRowBindings) this.pinnedConversationRowBindings = nextPin;
    const nextRec = reconcileBoundRows(this.recentConversationRowBindings, groups.recent, (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    if (nextRec !== this.recentConversationRowBindings) this.recentConversationRowBindings = nextRec;
    if (this.conversationRowBindings !== this.sidebarGroups.orderBindings) this.conversationRowBindings = this.sidebarGroups.orderBindings;
    this.conversationBindingOwner = this.model; this.conversationBindingScope = scope;
  }
  private drawerChatState(row: ResourceRow): string {
    const id = row.session || row.id;
    const node = this.sidebarDirectionTree.node('pinned', id) || this.sidebarDirectionTree.node('conversation', id);
    return assistantChatSidebarState(row, node?.running === true);
  }
  @Builder private drawerNarrowTile(binding: BoundRow<ResourceRow>, showState: boolean = true) {
    Row({space:12}) {
      AssistantChatTitle({title:sidebarConversationTitle(binding.value,tr),source:assistantChatSource(binding.value,this.sidebarTaskHistory.known(this.model.scope())),
        isDirection: false,
        showDirectionBadges: this.showDirectionBadges, gap:12,identity:'drawer.mark.'+binding.value.id}).layoutWeight(1)
      if (showState || assistantChatState(binding.value) === 'unread' ||
        (assistantChatState(binding.value) === 'needs_you' && Wire.number(binding.value.readData(), 'pending_interactions') <= 0)) {
        AssistantChatStateMark({state:this.drawerChatState(binding.value),identity:'drawer.mark.'+binding.value.id})
      }
    }.width('100%').constraintSize({minHeight:this.drawerMetric(44)}).padding({left:12,right:12})
  }
  private drawerRowLabel(row: ResourceRow): string {
    return sidebarConversationLabel(row,this.sidebarTaskHistory.known(this.model.scope()),
      this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language,Date.now(),tr);
  }
  private openSidebarTreeTarget(row: ResourceRow, inDrawer: boolean = true): void {
    if (inDrawer && !this.drawerAcceptsTap()) return;
    if (row.kind === 'todo') { this.spacesShown = false; this.sheets.directionsSheetShown = false; void this.openLinkedResource(row); }
    else this.openPickedChat(row);
  }
  @Builder connectionState() {
    Row({ space: Tokens.gap }) { Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',Tokens.isCompactWidth(this.activeFoldLayout.masterWidth))).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).layoutWeight(1)
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.routes.retryRoot())
    }.padding(Tokens.inset)
  }
  @Builder private wideSidebarMainLabel() {
    Row({ space: Tokens.inset }) { Image(this.look.avatarUri || $r('app.media.foreground')).width(Tokens.symbol).height(Tokens.symbol).objectFit(ImageFit.Contain); Text(tr('main_chat')).fontSize(Tokens.typeSize('bodyUi',Tokens.isCompactWidth(this.activeFoldLayout.masterWidth))).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(1).wordBreak(WordBreak.BREAK_ALL).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1) }.padding({ left: 12, right: this.sidebarDirectionTree.sidebarConversationTreesEnabled() ? 4 : 12, top: Tokens.inset, bottom: Tokens.inset }).constraintSize({ minHeight: Tokens.header }).width('100%')
  }
  @Builder mainEntry() {
    SidebarDirectionEntry({ model: this.model, tree: this.sidebarDirectionTree, home: 'main', selected: this.routes.isMainChatSelected(),
      onActivate: () => this.openMain(), onTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row, false), content: () => { this.wideSidebarMainLabel(); },
      onHeaderVisibility: (visible: boolean, ratio: number) => { this.mainRowVisible = visible ? ratio : 0; this.visibilityEpoch++; } })
  }
  @Builder widePlaces() {
    ForEach(this.arrangedSpaces('wide'), (kind: string) => {
      this.spaceRow(kind, false)
    }, (kind: string) => kind)
  }
  @Builder agentsList() {
    AgentListPage({ projectCatalog:this.projectCatalog, placementFormFactor:this.placementFormFactor(), showsNewAgent:true, onNewAgent:() => { this.openSheet('newagent'); },
      forwardState:this.chatForward, onForwardNewAgent:():void => { void this.launch.prepareAgent(undefined,undefined,true); },
      onRepositoryOpen:(kind:string,key:string) => this.routes.openAgentRepositoryRoute(kind,key),
      onRepositoryChanged:(tree:ProjectWorktree,change:WorktreeChange) => { this.routes.worktreeChanged(tree,change,'agent_repositories',():boolean => this.model.section === 1 && this.agentWorkspace.groupingMode === 'repo' && (this.wide() || !this.stack.size())).catch((err:Error) => this.model.reportError(err)); },
      onOpenTodo:(row:ResourceRow) => this.openLinkedResource(row), onSearchMode:(editing:boolean)=>{this.agentSearching=editing;}, onOpenTerminals: () => { this.openTerminalsFor(); }, dismissSearchRevision: this.dismissSearchRevision, closeSpaceDismissRevision: this.sheets.closeSpaceDismissRevision, keyboardCommand: this.model.section === 1 ? this.workstation.listKeyboardCommand : '', keyboardSeq: this.model.section === 1 ? this.workstation.listKeyboardSeq : 0, onDropPayloadOnAgent: (row: ResourceRow, payload: CrossPaneDropPayload) => this.workstation.handleDropPayloadOnAgent(row, payload), onCloseSpaceOpenChange: (open: boolean) => { this.sheets.closeSpaceSheetOpen = open; }, compactRoot:!this.wide() && !this.rail(), model: this.model, workspace: this.agentWorkspace, retainWorkspace: true, active: this.model.section === 1 && (this.wide() || this.rail() || !this.phoneTop), selectedRow: this.detailModel.selected, selectionVisible: this.chatSelectionShown('session'), rail: this.rail(), readingDetail: this.routes.readingAgentDetail(),
      onOpen: (row: ResourceRow) => this.openRow(row), onOpenUnreadSide: (parentRow: ResourceRow, sideKey: string) => this.routes.openUnreadSideSession(parentRow, sideKey), onVisible: (row: ResourceRow, ratio: number) => {
        this.routes.rowVisibility.set(this.model.scope() + row.key(), ratio); if (row.key() === this.detailModel.selected.key()) this.visibilityEpoch++;
      } })
  }
  @Builder inboxList() {
    InboxWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: this.model, visible: this.model.section === 2, phoneList:!this.wide(), refreshRevision: this.inboxRefreshRevision, toolbarActions:!this.wide() && this.rootModuleMenuKind()==='inbox', composeRevision:this.inboxComposeRevision, keyboardCommand: this.model.section === 2 ? this.workstation.listKeyboardCommand : '', keyboardSeq: this.model.section === 2 ? this.workstation.listKeyboardSeq : 0, requestedTab: this.routes.inboxTabRequest, tabRequestSeq: this.routes.inboxTabRequestSeq, historyFocusId: this.routes.inboxHistoryFocusId, onTabChanged: (tab: InboxWorkspaceTab) => { this.inboxActiveTab = tab; }, onComposeAvailability:(enabled:boolean) => { if (this.model.section===2 && !this.phoneTop) { this.inboxComposeScope=this.inboxPermissionOwner();this.inboxComposeAvailable=enabled; } }, onChanged: () => this.inboxRefreshRevision++, onOpen: (row: ResourceRow) => this.openRow(row), onOpenResource: (row: ResourceRow) => this.openLinkedResource(row), onOpenHistoryTodo: (todoId: string) => { const todo = this.model.todos.find((r: ResourceRow) => r.id === todoId); if (todo) this.openLinkedResource(todo); else if (this.model.todosPageVisible()) this.openSpace('todo'); }, onOpenHistoryTaskRun: (_taskId: string, _runId?: string) => { this.openSpace('schedules'); }, onOpenHistorySettings: () => { this.openSettings('notifications'); }, onOpenWeeklyReview: (reviewId?: string) => { this.sheets.openWeeklyReviewSheet(reviewId || ''); }, onLink: (address: string) => this.openReader(address),
      onHandoff: (row: ResourceRow) => this.openLinkedResource(row), onBatchHandoffPrompt: (snippet: string, count: number) => this.workstation.handleBatchHandoffPrompt(snippet, count), onOpenTriageSettings: () => { this.openSettings('triage', false); } })
  }
  @Monitor('routes.detailModel.selected','routes.detailModel.profile','routes.detailModel.connected','routes.detailModel.features','routes.detailModel.sidebarConfig')
  updateDirectionPermissionRoutes():void {
    const owner=this.detailModel;
    if (this.routes.directionPermissionsVisible && (!owner.connected || this.routes.directionPermissionsTarget!==JSON.stringify([owner.scope(),owner.selected.key()]))) this.routes.directionPermissionsVisible=false;
    if (owner.connected && owner.selected.kind==='conversation' && owner.features.includes('direction_sessions') && owner.repo().isDefaultManager())
      this.directionPermissionRoutes.bind(owner);
    else this.directionPermissionRoutes.close();
  }
  @Builder directionPermissionsSheet() { SystemThemeScope() {
    List() { PhoneDefaultPermissionSection({model:this.detailModel,elevated:true}) }
      .width('100%').height('100%').padding({left:16,right:16,top:20,bottom:24}).backgroundColor(Colors.sheetBackground)
      .id('settings.direction.default_permissions')
  } }
  private pairFromSettings():void {
    if (this.phoneSettingsShown) {
      this.pairingSettingsOwner=this.model.scope();this.phoneSettingsShown=false;this.spacesShown=false;
    }
    this.openSheet('connect', 'scan');
  }
  @Monitor('launch.showSheet') restorePairingSettings():void {
    if (this.showSheet || !this.pairingSettingsOwner) return;
    const owner=this.pairingSettingsOwner;this.pairingSettingsOwner='';
    if (owner===this.model.scope() && !this.wide()) { this.spacesShown=true;this.phoneSettingsShown=true; }
  }
  private fullHeightPhone(): boolean { return this.phone.fullHeightPhone(); }
  private knowledgeSurface(): boolean {
    return this.phoneTop === 'resources' && this.phoneParam === 'knowledge' ||
      ['knowledge', 'knowledge_meetings', 'recordings'].includes(this.phoneTop);
  }
  private compactInsetEdges(): LayoutSafeAreaEdge[] {
    const bottom = this.model.profile.id && this.fullHeightPhone() && !this.environment.keyboardHeightPx &&
      (this.drawerFraction > 0 || !this.chatSearchShown && this.knowledgeSurface());
    return bottom ? [LayoutSafeAreaEdge.TOP, LayoutSafeAreaEdge.BOTTOM] : [LayoutSafeAreaEdge.TOP];
  }
  private compactInsetSurface(): ResourceColor {
    if (!this.model.profile.id || !this.fullHeightPhone()) return Color.Transparent;
    if (this.drawerFraction > 0) return Colors.phoneDrawerSurface;
    if (this.chatSearchShown && this.startSearchInAgents) return Colors.grouped;
    const page = this.phoneTop;
    if (this.knowledgeSurface() || page === 'overview' || page === 'resources_hub' ||
      page === 'resources' && (this.phoneParam === 'todo' || this.phoneParam === 'health' || this.phoneParam === 'inbox') ||
      page === 'project_tree' ||
      page === 'settings' && (this.settingsKind(this.phoneParam) === 'machines' || this.settingsKind(this.phoneParam) === 'schedules')) return Colors.grouped;
    if (!page && (this.projectPlace() ? this.projectSearching : this.model.section === 1)) return Colors.grouped;
    return Color.Transparent;
  }
  @Builder phoneMachineDirectory(selected:ResourceRow | undefined) {
    IndexPhoneMachineDirectoryHost({
      model: this.model, placementFormFactor: this.placementFormFactor(),
      selected: selected,
      active: this.phoneSettingsShown && this.phoneSettingsMachine === selected,
      onMachine: (row: ResourceRow) => this.routes.enterPhoneSettingsMachine(row),
      onComputer: (row: ResourceRow) => {
        if (selected && row.key() === selected.key() && this.routes.leavePhoneSettingsMachine('computer', selected)) this.openComputer(row);
      },
      onDetails: (row: ResourceRow) => {
        if (selected && row.key() === selected.key() && this.routes.leavePhoneSettingsMachine('machine_settings', selected))
          this.pushPlace('machine_settings', JSON.stringify(row));
      },
      onManage: () => {
        if (this.routes.leavePhoneSettingsMachine('machine_settings', undefined)) this.pushPlace('machine_settings', '');
      },
      onSession: (row: ResourceRow) => {
        if (selected && row.group === selected.group && row.manager === selected.manager && row.machine === selected.id)
          this.openLinkedResource(row, (destination: string): boolean => this.routes.leavePhoneSettingsMachine(destination, selected));
      },
      onStorageMap: (row: ResourceRow) => {
        this.phoneSettingsShown = false;
        this.spacesShown = false;
        this.sheets.storageUsageRow = row;
        this.sheets.storageUsageSheetShown = true;
      },
      onTerminals: (row: ResourceRow) => {
        this.phoneSettingsShown = false;
        this.spacesShown = false;
        this.openTerminalsFor(row);
      },
      onRemoved: (machineId: string) => { this.routes.onMachineRemoved(machineId); }
    })
  }
  @Builder phoneSettings() { SystemThemeScope() {
    Column() {
      if (this.phoneSettingsPage || !this.phoneSettingsQuery.trim()) Row() {
        if (this.phoneSettingsPage) PhoneIconButton({symbol:'navigationBack',
          label:this.phoneSettingsPage === 'machines' ? tr(this.phoneSettingsMachine ? 'phone_machines' : 'settings') : tr('back'),identity:'settings.back',
          elevated:true,
          action:() => { this.backPhoneSetting(); }})
        else Blank().width(PhoneStyle.bar)
        Text(this.phoneSettingsPage === 'machines' ? this.routes.phoneSettingsMachineTitle :
          this.phoneSettingsPage==='phone_inbox_sources' ? this.routes.inboxSourcesNav.title || tr('phone_inbox_sources') :
          this.phoneSettingsPage === 'appearance' ? '' : this.phoneSettingsPage === 'phone_language_options' ? tr('language') : this.phoneSettingsPage ? tr(this.routes.settingsLabel(this.phoneSettingsPage)) : tr('settings'))
          .layoutWeight(1).textAlign(TextAlign.Center)
          .fontSize(Tokens.typeSize('navTitle',this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
          .fontWeight(FontWeight.Bold).fontColor(Colors.ink)
        if (!this.phoneSettingsPage) PhoneIconButton({symbol:'navigationClose',label:tr('close'),identity:'settings.close',
          elevated:true,tint:Colors.link,
          action:() => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; }})
        else Blank().width(PhoneStyle.bar)
      }.width('100%').padding({left:PhoneStyle.page,right:PhoneStyle.page,top:16,bottom:10})
      if (this.phoneSettingsPage === 'machines') {
        Stack() {
          Column() { this.phoneMachineDirectory(undefined) }.width('100%').height('100%')
            .visibility(this.phoneSettingsMachine ? Visibility.Hidden : Visibility.Visible)
          if (this.phoneSettingsMachine) this.phoneMachineDirectory(this.phoneSettingsMachine)
        }.width('100%').layoutWeight(1)
      } else if (phoneAppearancePage(this.phoneSettingsPage)) {
        SettingsPage({model:this.model,page:'appearance',phoneAppearanceRoute:this.phoneSettingsPage,active:this.phoneSettingsShown,
          placementFormFactor:this.placementFormFactor(),
          agentWorkspace:this.agentWorkspace,onOpen:(key:string) => this.openFromPhoneSettings(key)}).layoutWeight(1)
      } else if (this.phoneSettingsPage === 'phone_knowledge_selection') {
        PhoneKnowledgeSelection({model:this.model}).layoutWeight(1)
      } else if (this.phoneSettingsPage === 'phone_meeting_options') {
        PhoneMeetingSettings({model:this.model}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_settings_advanced') {
        SettingsDirectory({advanced:true,elevated:true,model:this.model,label:(key:string):string=>this.routes.settingsLabel(key),
          onOpen:(key:string)=>this.openFromPhoneSettings(key)}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_inbox_sources') {
        PhoneInboxSources({model:this.model,navigation:this.routes.inboxSourcesNav,onAsk:(text:string)=>this.routes.askFromInboxSources(text),
          onWeb:(address:string)=>this.openReader(address)}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_default_permissions') {
        List() { PhoneDefaultPermissionSection({model:this.model,elevated:true}) }.width('100%').layoutWeight(1).padding(16)
      } else if (this.phoneSettingsPage==='phone_native_alarms') {
        PhoneAlarmsSettings({elevated:true,active:this.phoneSettingsShown}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_xiaoyi') {
        XiaoYiSettingsPage({model:this.model,elevated:true}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='labs') {
        LabsSettingsPage({model:this.model,active:this.phoneSettingsShown,look:this.look,onPhoneChatsToggle:(enabled:boolean):Promise<boolean>=>this.handlePhoneChatsToggle(enabled)}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='assistant_watches') {
        AssistantWatchesPage({model:this.model,active:this.phoneSettingsShown,elevated:true}).layoutWeight(1)
      } else if (this.phoneSettingsPage === 'integrations') {
        IntegrationsV2Page({
          model: this.model,
          active: this.phoneSettingsShown,
          onOpenLegacyTarget: (targetPage: string, targetId: string, targetTitle: string) => {
            if (targetPage === 'phone_inbox_sources') {
              this.phoneSettingsTrail = pushPhoneSetting(this.phoneSettingsTrail, 'phone_inbox_sources');
            } else if (targetPage) {
              const row = new ResourceRow(targetId, targetTitle || targetId, 'settings_detail');
              row.group = this.model.profile.id;
              row.manager = this.model.profile.manager || this.model.rosterDefaultId;
              this.routes.suspendPhoneSettings('settings');
              this.openSettingsDetail(targetPage, row);
            }
          }
        }).layoutWeight(1)
      } else if (this.phoneSettingsPage === 'sharing_links') {
        SharingAddressSettings({ model: this.model, active: this.phoneSettingsShown }).layoutWeight(1)
      } else if (['phone_hubs','phone_pairing','about','storage','phone_live_screen','phone_health_reports'].includes(this.phoneSettingsPage)) {
        PhoneSettingsDevicePages({model:this.model,elevated:true,page:this.phoneSettingsPage,
          onOpen:(key:string)=>this.openFromPhoneSettings(key),onPair:()=>this.pairFromSettings()}).layoutWeight(1)
      } else if (isSettingsV2CategoryPage(this.phoneSettingsPage)) {
        SettingsV2View({ elevated: true, model: this.model, category: parseSettingsV2CategoryPage(this.phoneSettingsPage), label: (key: string): string => this.routes.settingsLabel(key), onOpen: (key: string) => this.openFromPhoneSettings(key), onStartFirstChat: () => { this.phoneSettingsShown = false; this.openSpace('persona'); } }).layoutWeight(1)
      } else if (['notifications', 'translation', 'diagnostics'].includes(this.phoneSettingsPage)) {
        SettingsPage({ model: this.model, page: this.phoneSettingsPage, active: this.phoneSettingsShown, agentWorkspace: this.agentWorkspace, onOpen: (key: string) => this.openFromPhoneSettings(key) }).layoutWeight(1)
      } else if (this.phoneSettingsPage) {
        PhoneSettingsOptions({elevated:true,model:this.model,page:this.phoneSettingsPage,label:(key:string):string => this.routes.settingsLabel(key),
          onOpen:(key:string) => this.openFromPhoneSettings(key),onTemplateApplied:() => this.handleNativeTemplateApplied()}).layoutWeight(1)
      } else Column() { this.settingsRoot(true) }.width('100%').layoutWeight(1)
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('settings.sheet')
  } }
  @Builder private settingsRoot(elevated: boolean) {
    SettingsV2Home({ elevated, active: elevated ? this.phoneSettingsShown && !this.phoneSettingsPage : this.activeChild === this.childKey('settings_root', ''), model: this.model, initialQuery: elevated ? this.phoneSettingsQuery : '', showDismissSearch: elevated, onQueryChange: (v: string) => { if (elevated) this.phoneSettingsQuery = v; }, onDismissSearch: () => { if (elevated) { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; } }, onStartFirstChat: () => { this.phoneSettingsShown = false; this.openSpace('persona'); }, onPair: () => this.pairFromSettings(), onDemo: () => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; this.model.useDemo(); }, onExitDemo: () => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; void this.exitDemoMode(); }, label: (k: string): string => this.routes.settingsLabel(k), onOpen: (k: string) => { if (elevated) this.openFromPhoneSettings(k); else this.openSettings(k); } })
  }
  @Builder settingsList() { this.settingsRoot(false) }
  // Selection marks the detail open beside the repository column. A stack navigation has no adjacent detail.
  @Computed get adjacentProjectItem(): string {
    if (!this.wide() || this.activeChild !== this.childKey(this.shownName, this.shownParam)) return '';
    if (this.shownName === 'project_tree') return 'tree:' + this.shownParam;
    if ((this.shownName === 'session' || this.shownName === 'tools') && this.targetReady(this.shownName, this.shownParam) &&
      this.detailModel.selected.kind === 'session') return 'session:' + this.detailModel.selected.key();
    return '';
  }
  @Builder projectPage(name: string, param: string) {
    ProjectsPage({ model: this.model, placementFormFactor: this.placementFormFactor(), catalog: this.projectCatalog, searchWorkspace: this.agentWorkspace, page: name, target: param as string,
          groupedSearchRows:(workspace:AgentWorkspace,tasks:AgentTaskGrouping,decisions:AgentDecisionQueue):void => this.projectAgentMatches(workspace,tasks,decisions),
          compact: !this.wide(), adjacentItem: this.adjacentProjectItem, onBack: () => this.phoneBack(), onSearchMode: (active: boolean) => { this.projectSearching = active; }, dismissSearchRevision: this.dismissSearchRevision,
          isMuted: (row: ResourceRow): boolean => this.agentWorkspace.isMuted(row),
          topContentInset: name === 'projects' && this.floatingProjectHeader ? Math.max(this.phone.peerActionSize(), this.phone.peerSegmentHeight()+8) + 4 : 0,
          onMachine: (tree: ProjectWorktree) => this.pushPlace('machine_projects', JSON.stringify([tree.group,tree.manager,tree.machine])),
          onProject: (key: string) => this.pushPlace('project', key),
          onTree: (key: string) => this.pushPlace('project_tree', key),
          onSession: (row: ResourceRow) => this.openLinkedResource(row),
          onStart: (tree: ProjectWorktree) => this.launch.prepareAgent(undefined, tree),
          onChanged: (tree: ProjectWorktree, change: WorktreeChange) => { this.routes.worktreeChanged(tree, change, name, (): boolean => name === 'projects' ? this.projectPlace() && (this.wide() || !this.stack.size()) :
            this.phoneTop === name && this.phoneParam === param).catch((err: Error) => this.model.reportError(err)); },
          onRefresh: () => this.projectCatalog.refresh(this.model) })
  }
  @Builder projectAgentMatches(workspace:AgentWorkspace,tasks:AgentTaskGrouping,decisions:AgentDecisionQueue) {
    AgentListPage({model:this.model,placementFormFactor:this.placementFormFactor(),workspace:workspace,taskGrouping:tasks,decisions:decisions,projectCatalog:this.projectCatalog,externalSearchControls:true,onDropPayloadOnAgent:(row: ResourceRow, payload: CrossPaneDropPayload) => this.workstation.handleDropPayloadOnAgent(row, payload),
      compactRoot:true,retainWorkspace:true,active:this.projectPlace(),selectedRow:this.detailModel.selected,
      onOpen:(row:ResourceRow) => this.openLinkedResource(row),onOpenUnreadSide:(parentRow:ResourceRow,sideKey:string) => this.routes.openUnreadSideSession(parentRow,sideKey),onOpenTodo:(row:ResourceRow) => this.openLinkedResource(row)})
  }
  @Builder railSpaceButton(kind: string) {
      ListItem() {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(this.spaceSymbol(kind))
            .fontSize('18vp')
            .fontColor([this.drawerPlaceSelected(kind) ? Colors.link : Colors.ink])
        }
        .width(40)
        .height(40)
        .padding(0)
        .responseRegion(ButtonStyles.touchRegion(40))
        .backgroundColor(this.drawerPlaceSelected(kind) ? Colors.selection : Colors.surface)
        .border({
          width: this.drawerPlaceSelected(kind) ? 1.5 : PhoneStyle.surfaceEdgeWidth(0.5),
          color: this.drawerPlaceSelected(kind) ? Colors.link : Colors.divider,
          radius: 20
        })
        .accessibilityText(this.spaceTitle(kind))
        .accessibilitySelected(this.drawerPlaceSelected(kind))
        .bindTips(this.spaceTitle(kind))
        .onClick(() => { Haptics.selection(); this.openSpace(kind); })
        .id('shell.rail.space.' + kind)
      }.width('100%').padding({ top: 4, bottom: 4 })
  }
  @Builder personaRail() {
    ListItem() {
      Button({ type: ButtonType.Circle }) {
        Image(this.look.avatarUri || $r('app.media.foreground'))
          .width(34).height(34).objectFit(ImageFit.Cover).borderRadius(17)
      }
      .width(40)
      .height(40)
      .padding(0)
      .responseRegion(ButtonStyles.touchRegion(40))
      .backgroundColor(Colors.surface)
      .border({
        width: this.chatSelectionShown('conversation') && this.detailModel.selected.id === this.model.mainId ? 2 : PhoneStyle.surfaceEdgeWidth(0.5),
        color: this.chatSelectionShown('conversation') && this.detailModel.selected.id === this.model.mainId ? Colors.link : Colors.divider,
        radius: 20
      })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .accessibilityText(tr('main_chat'))
      .bindTips(tr('main_chat'))
      .onClick(() => { Haptics.selection(); this.openMain(); })
      .id('shell.rail.main')
    }.width('100%').padding({ top: 4, bottom: 4 })
    ForEach(this.arrangedSpaces('rail'), (kind: string) => {
      if (kind === 'inbox') {
        if (this.model.inboxPageVisible()) this.railSpaceButton('inbox')
      } else if (kind === 'todo') {
        if (this.model.todosPageVisible()) this.railSpaceButton('todo')
      } else {
        this.railSpaceButton(kind)
      }
    }, (kind: string) => kind)
  }
  @Builder railPersonaButton() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(Symbols.persona)
        .fontSize('17vp')
        .fontColor([this.peer() === 0 && !this.projectPlace() ? Colors.onAction : Colors.secondary])
    }
    .width(36)
    .height(34)
    .padding(0)
    .responseRegion({ x: -4, y: -9, width: Tokens.controlBar, height: Tokens.controlBar })
    .backgroundColor(this.peer() === 0 && !this.projectPlace() ? Colors.action : Color.Transparent)
    .accessibilityText(tr('persona'))
    .accessibilitySelected(this.peer() === 0 && !this.projectPlace())
    .bindTips(tr('persona'))
    .onClick(() => { Haptics.selection(); this.selectPeer(0); })
    .id('shell.rail.persona')
  }
  @Builder railAgentsButton() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(Symbols.agents)
        .fontSize('17vp')
        .fontColor([this.peer() === 1 && !this.projectPlace() ? Colors.onAction : Colors.secondary])
    }
    .width(36)
    .height(34)
    .padding(0)
    .responseRegion({ x: -4, y: -1, width: Tokens.controlBar, height: Tokens.controlBar })
    .backgroundColor(this.peer() === 1 && !this.projectPlace() ? Colors.action : Color.Transparent)
    .accessibilityText(tr('agents'))
    .accessibilitySelected(this.peer() === 1 && !this.projectPlace())
    .bindTips(tr('agents'))
    .onClick(() => { Haptics.selection(); this.selectPeer(1); })
    .id('shell.rail.agents')
  }
  @Builder railExpandButton() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(Symbols.expand).fontSize('16vp').fontColor([Colors.ink])
    }
    .width(this.railExpandDiameter())
    .height(this.railExpandDiameter())
    .padding(0)
    .responseRegion(ButtonStyles.touchRegion(this.railExpandDiameter()))
    .margin({ top: 10, bottom: this.railFooterBottom() })
    .backgroundColor(Colors.surface)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.divider, radius: this.railExpandDiameter() / 2 })
    .shadow(PhoneStyle.cardElevation(this.environment.dark))
    .accessibilityText(tr('expand'))
    .bindTips(tr('expand'))
    .onClick(() => this.expandRail())
    .id('shell.rail.expand')
  }
  private showSplitEmptyDetail(): boolean { return this.wide() && !this.fullscreenComputer && !this.phonePath.length; }
  private splitEmptyState(): SplitEmptyDetailState {
    return resolveSplitEmptyDetailState({ connected: this.model.connected, demo: this.model.demo, peer: this.peer(), projectPlace: this.projectPlace(), modelError: this.model.error, projectCatalogPartial: this.projectCatalog.partial, hasProjects: this.projectCatalog.projects.length > 0 });
  }
  private splitEmptySymbol(): Resource {
    const kind = this.splitEmptyState().symbol;
    return kind === 'folder' ? Symbols.folder : kind === 'agents' ? Symbols.agents : Symbols.persona;
  }
  @Builder private splitEmptyDetail() {
    Row() {
      Column().width(this.cockpitBudget.masterWidth).height('100%')
        .backgroundColor(this.rail() || this.peer() === 1 || this.projectPlace() ? Colors.grouped : Colors.phoneDrawerSurface)
        .accessibilityLevel('no')
      Column({ space: 10 }) {
        Stack({ alignContent: Alignment.Center }) {
          if (this.splitEmptyState().loading) LoadingProgress().width(22).height(22).color(Colors.secondary)
          else SymbolGlyph(this.splitEmptySymbol()).fontSize('22vp').fontColor([Colors.secondary]).accessibilityLevel('no')
        }.width(48).height(48).borderRadius(Tokens.radiusControl + 2).backgroundColor(Colors.surface)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(this.environment.dark), radius: Tokens.radiusControl + 2 }).shadow(PhoneStyle.cardElevation(this.environment.dark))
        Text(tr(this.splitEmptyState().titleKey)).fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(FontWeight.Medium).fontColor(Colors.ink).textAlign(TextAlign.Center).constraintSize({ maxWidth: 320 })
        Text(trError(this.splitEmptyState().messageKey)).fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary).textAlign(TextAlign.Center).constraintSize({ maxWidth: 320 })
      }.layoutWeight(1).height('100%').padding(Tokens.page).justifyContent(FlexAlign.Center).alignItems(HorizontalAlign.Center)
        .backgroundColor(Colors.canvas).accessibilityGroup(true).accessibilityLevel('yes').id('shell.split.detail_empty')
    }.width('100%').height('100%').hitTestBehavior(HitTestMode.None)
  }
  @Builder primaryContent() {
    ShellNavigationHost({
      model: this.model, environment: this.environment, rail: this.rail(), peer: this.peer(),
      projectPlace: this.projectPlace(), projectRootRevision: this.routes.projectRootRevision,
      waitingPersonaCardsCount: this.waitingPersonaCardsCount, waitingAgentCount: this.waitingAgentCount,
      mainSelected: this.routes.isMainChatSelected(), sidebarBottomVp: this.sidebarListBottom(),
      personaButton: (): void => this.railPersonaButton(), agentsButton: (): void => this.railAgentsButton(),
      expandButton: (): void => this.railExpandButton(), palette: (): void => this.quickPaletteButton(40),
      agentsList: (): void => this.agentsList(), projectRoot: (): void => this.projectPage('projects', ''),
      railEntries: (): void => this.personaRail(), connectionState: (): void => this.connectionState(),
      mainEntry: (): void => this.mainEntry(), sidebarChats: (): void => this.sidebarChats(false),
      widePlaces: (): void => this.widePlaces()
    })
  }
  @Builder workspaceSheet() {
    List() {
      ForEach(this.model.profiles, (profile: HubProfile) => { ListItem() { Text(profile.name).fontSize(Tokens.typeSize('bodyUi',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).padding(Tokens.page) }
        .onClick(() => { this.model.selectProfile(profile); this.showSheet = false; }) }, (profile: HubProfile) => profile.id)
      ForEach(this.model.managers, (manager: ResourceRow) => { ListItem() { Text(manager.title).fontSize(Tokens.typeSize('bodyUi',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).padding(Tokens.page) }
        .onClick(() => { this.model.selectManager(manager.id); this.showSheet = false; }) }, (manager: ResourceRow) => manager.id)
      ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('connect')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('connect', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('connect')).bindTips(tr('connect')).onClick(() => { this.showSheet = false; this.openSheet('connect', 'scan'); }) }
    }.width('100%')
  }
  private agentActionBottom(): number {
    return agentActionBottom(this.environment.keyboardHeightPx, this.environment.safeBottomPx, this.environment.windowHeightPx, this.fullHeightPhone(), (pixels: number): number => this.getUIContext().px2vp(pixels), Tokens.gap);
  }
  private agentSize(regular: number, largest: number): number { return PhoneStyle.formSize(regular,largest,this.environment.fontScale); }
  @Builder agentSectionTitle(key: string, followsGroup: boolean) {
    Row() {
      Text(tr(key)).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSize('bodyUi', false))).fontWeight(600).fontColor(Colors.secondary)
        .maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis})
    }.width('100%').constraintSize({minHeight:this.agentSize(40.33,47.67)}).padding({left:20,right:20,top:10,bottom:4})
      .margin({top:followsGroup ? 17.67 : 0}).id('agent.section.'+key)
  }
  @Builder workspaceOption() {
    Row({space:12}) {
      Text(tr('workspace')).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontColor(Colors.ink)
        .layoutWeight(1).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      Text(this.launch.launchRowDetail('workspace')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.secondary)
        .constraintSize({maxWidth:'60%'}).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      if (!this.agentWorktree) PhoneOutlineIcon({name:'forward',iconScale:this.agentSize(1,1.35),color:Colors.secondary}).opacity(0.55).id('agent.chevron.workspace')
    }.width('100%').constraintSize({minHeight:this.agentSize(52.33,59.33)}).padding({left:20,right:20})
      .onClick(() => { if (!this.agentWorktree) this.launch.openAgentPicker('workspace'); }).accessibilityGroup(true).id('agent.workspace')
  }
  @Builder agentOptionRow(key:string) {
    Row({space:10}) {
      Stack() {
        if (key === 'preset' || key === 'launcher') {
          PhoneOutlineIcon({name:'cube',iconScale:(key === 'preset' ? 1 : 0.82)*this.agentSize(1,1.35)})
        } else if (key === 'model') {
          PhoneOutlineIcon({name:'sparkles',iconScale:this.agentSize(1,1.35)})
        } else {
          SymbolGlyph(key === 'folder' ? $r('sys.symbol.folder_fill') : key === 'effort' ? Symbols.health : Symbols.apps)
            .fontSize(Tokens.interfaceFontVp(18,this.environment.fontScale)).fontColor([Colors.link])
        }
      }.width(this.agentSize(key==='preset' ? 30 : 21,key==='preset' ? 38 : 29)).id('agent.row_icon.'+key)
      Column({space:2}) {
        Text(this.launch.launchRowTitle(key)).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody))
          .fontWeight(key==='folder' ? 600 : 400).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        if (this.launch.launchRowDetail(key)) Text(this.launch.launchRowDetail(key)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(key==='folder' ? EllipsisMode.START : EllipsisMode.END)
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (key === 'model' && this.launch.launchChoices.locked) {
        SymbolGlyph($r('sys.symbol.lock')).fontSize(Tokens.interfaceFontVp(15,this.environment.fontScale))
          .fontColor([Colors.secondary]).id('agent.model.lock')
      } else {
        PhoneOutlineIcon({name:'forward',iconScale:this.agentSize(1,1.35),color:Colors.secondary}).opacity(0.55).id('agent.chevron.'+key)
      }
    }.enabled(key !== 'model' || !this.launch.launchChoices.locked).width('100%').constraintSize({minHeight:this.launch.launchRowDetail(key) ? this.agentSize(66.67,81.33) : this.agentSize(52.33,59.33)})
      .padding({left:20,right:20,top:12,bottom:12}).onClick(() => this.launch.openAgentPicker(key)).accessibilityGroup(true).id('agent.'+key)
  }
  @Builder launchDivider() { Divider().strokeWidth(0.5).color(Colors.divider).margin({left:48}) }
  private promptOptional(): boolean {
    const choice = this.launch.chosenLauncher();
    if (Wire.has(choice, 'prompt_optional')) return Wire.bool(choice, 'prompt_optional');
    const agent = Wire.text(choice,'agent') || Wire.text(choice,'agent_type') || Wire.text(choice,'name');
    return !!agent && agent !== 'codex';
  }
  private selectRecentDirectory(choice: LaunchChoice): void {
    if (this.agentWorktree || !this.launch.recentAgentDirectories.some((row:LaunchChoice): boolean => row.id === choice.id)) return;
    this.launch.pickedAgentTree = ''; this.directory = choice.id; this.launch.saveAgentDraft();
  }
  private recentUsed(choice: LaunchChoice): string {
    const locale = this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language;
    return phoneWhenText(choice.description, Date.now(), locale);
  }
  @Builder recentDirectory(choice: LaunchChoice) {
    Row({space:8}) {
      SymbolGlyph(this.directory === choice.id ? $r('sys.symbol.checkmark_circle_fill') : $r('sys.symbol.clock_arrow_2_circlepath'))
        .fontSize(Tokens.interfaceFontVp(18,this.environment.fontScale)).fontColor([this.directory === choice.id ? Colors.link : Colors.secondary])
        .width(this.agentSize(20,27))
      Column({space:2}) {
        Text(choice.title).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontColor(Colors.ink)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        Text(this.launch.agentPathLabel(choice.id.substring(0,choice.id.lastIndexOf('/')) || '/')).fontSize(Tokens.typeLabel)
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1)
          .textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(EllipsisMode.START)
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (this.recentUsed(choice)) Text(this.recentUsed(choice)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).constraintSize({maxWidth:'40%'}).id('agent.recent_directory.time')
    }.width('100%').constraintSize({minHeight:this.agentSize(66.67,81.33)}).padding({left:20,right:20,top:12,bottom:12})
      .accessibilityGroup(true).accessibilitySelected(this.directory === choice.id)
      .onClick(() => this.selectRecentDirectory(choice)).id('agent.recent_directory')
  }
  private focusAgentDraft(field:string):void {
    this.focusedAgentField = field;
    try { this.agentFocusScrollOrigin = this.agentFormScroll.currentOffset().yOffset; }
    catch (_) { this.agentFocusScrollOrigin = -1; }
    this.revealFocusedAgentDraft();
  }
  private agentFormWillScroll(source:ScrollSource):void {
    if (source === ScrollSource.DRAG || source === ScrollSource.SCROLL_BAR || source === ScrollSource.OTHER_USER_INPUT) {
      this.agentFocusScrollOrigin = -1;
      this.agentFocusLayoutRequest++;
    }
  }
  private revealFocusedAgentDraft(): void {
    revealFocusedAgentDraft({
      readState: () => ({ field: this.focusedAgentField, revision: this.agentFormRevision, layoutRequest: this.agentFocusLayoutRequest, visible: this.showSheet && this.sheetKind === 'newagent', panel: this.agentPanel, origin: this.agentFocusScrollOrigin }),
      nextLayoutRequest: (): number => ++this.agentFocusLayoutRequest,
      measure: (id: string): AgentDraftFocusRect => { const r = this.getUIContext().getComponentUtils().getRectangleById(id); return { top: r.windowOffset.y, height: r.size.height }; },
      px2vp: (pixels: number): number => this.getUIContext().px2vp(pixels), currentScroll: (): number => this.agentFormScroll.currentOffset().yOffset,
      scrollTo: (offset: number): void => this.agentFormScroll.scrollTo({ xOffset: 0, yOffset: offset }) });
  }
  private agentDraftAreaChanged(before:Area,after:Area):void {
    if (before.width!==after.width || before.height!==after.height) this.revealFocusedAgentDraft();
  }
  @Monitor('environment.fontScale','environment.keyboardHeightPx') agentDraftEnvironmentChanged():void { this.revealFocusedAgentDraft(); }

  private machineSymbolScale(row: ResourceRow): number { return agentMachineSymbolScale(Wire.text(row.data(), 'icon'), (regular: number, large: number): number => this.agentSize(regular, large)); }
  private machineCardHeight(row: ResourceRow): number { return agentMachineCardHeight(Wire.text(row.data(), 'icon'), (regular: number, large: number): number => this.agentSize(regular, large)); }
  @Builder machineChoice(row:ResourceRow) {
    Button({type:ButtonType.Normal}) {
      Column({space:8}) {
        Row() {
          if (['server','laptop','desktop'].includes(Wire.text(row.data(),'icon'))) {
            // ArkUI's Shape can keep the old path transform when a mounted card changes its Dynamic Type size.
            ForEach([this.agentSize(1,1.35)],(iconScale:number) => {
              PhoneOutlineIcon({name:Wire.text(row.data(),'icon'),iconScale:iconScale,color:Colors.ink})
                .scale({x:this.machineSymbolScale(row),y:this.machineSymbolScale(row),centerX:0,centerY:0})
                .id('agent.machine_icon.'+row.id)
            },(iconScale:number):string => String(iconScale))
          } else {
            SymbolGlyph(Symbols.machine).fontSize(Tokens.interfaceFontVp(22,this.environment.fontScale)).fontColor([Colors.ink])
          }
          Blank().layoutWeight(1)
          Circle().width(7).height(7).fill(this.launch.agentMachineOnline(row) ? Colors.positive : Colors.secondary)
        }.width('100%')
        Text(row.title || row.id).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontWeight(600).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        Text(this.launch.machineChoiceDetail(row)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).id('agent.machine_detail.'+row.id)
      }.width('100%').alignItems(HorizontalAlign.Start).padding(12)
    }.width(this.agentSize(144,181.67)).height(this.machineCardHeight(row)).padding(0).borderRadius(14)
      .backgroundColor(this.launch.sameMachine(row,this.launch.chosenAgentMachine()) ? Colors.selection : Colors.subtle)
      .border({width:this.launch.sameMachine(row,this.launch.chosenAgentMachine()) ? 1.5 : 0,color:Colors.link,radius:14})
      .enabled(this.launch.agentMachineOnline(row) && (!this.agentWorktree || this.launch.sameMachine(row,this.launch.chosenAgentMachine())))
      .accessibilityGroup(true).accessibilityText((row.title || row.id)+' · '+this.launch.machineChoiceDetail(row))
      .accessibilitySelected(this.launch.sameMachine(row,this.launch.chosenAgentMachine())).onClick(() => this.launch.pickAgentMachine(row)).id('agent.machine')
  }
  private agentStartButtonHeight():number { return PhoneStyle.formSize(60,69.3,this.environment.fontScale); }
  private runBlockerAction(blocker: AgentStartBlocker): void {
    this.launch.recoverBlocker(blocker, (): void => {
      try { this.getUIContext().getFocusController().requestFocus('agent.task'); } catch (_) {} this.focusAgentDraft('agent.task'); });
  }
  @Monitor('model.connected', 'launch.agentModel.connected', 'model.machines', 'launch.agentModel.machines')
  newAgentConnectivityChanged(): void {
    if (this.showSheet && this.sheetKind === 'newagent') this.launch.connectivityChanged();
  }
  private agentScrollClearance():number {
    const error = this.launch.startFailure ? this.launch.agentErrorHeight + Tokens.gap : 0;
    const blocker = !this.creatingAgent && typeof this.newAgentBlocker === 'function' && this.newAgentBlocker() ? 56 : 0;
    return 14 + 7 + this.agentStartButtonHeight() + this.agentActionBottom() + error + blocker;
  }
  @Builder agentStartFooter() {
    Column() {
      Column({space:Tokens.gap}) {
        if (this.launch.startFailure) Text(this.launch.canDiscardCurrentAgentLaunch() && this.launch.hasUnsentAgentLaunchContent() ? (trError(this.launch.startFailure) + '\n' + tr('agent_launch_discard_hint')) : trError(this.launch.startFailure)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.danger).width('100%').padding(8).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius).id('agent.error').onAreaChange((_old:Area,current:Area) => { const height=Number(current.height); if (Number.isFinite(height) && height >= 0) this.launch.agentErrorHeight=height; })
        if (!this.creatingAgent && !this.canStartAgent() && this.newAgentBlocker()) {
          Row({ space: 8 }) {
            Text(this.launch.agentWaitingForReconnect ? tr('start_blocker_waiting_reconnect') : (this.newAgentBlocker()!.rawMessage || tr(this.newAgentBlocker()!.messageKey))).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary).layoutWeight(1).maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
            if (this.blockerActionLabel(this.newAgentBlocker()!)) {
              Button(this.blockerActionLabel(this.newAgentBlocker()!), { buttonStyle: ButtonStyleMode.TEXTUAL }).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary')).fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar }).onClick(() => { const blocker = this.newAgentBlocker(); if (blocker) this.runBlockerAction(blocker); }).id('agent.blocker.action')
            }
          }.width('100%').padding({ left: 12, right: 12, top: 8, bottom: 8 }).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius).alignItems(VerticalAlign.Center).id('agent.start_blocker')
        }
        Button(tr(this.creatingAgent || this.agentModel.operationBlocked('/api/v1/sessions') ? this.launch.createAgentKey() : 'flow_start_chat'),{type:ButtonType.Capsule}).constraintSize({minHeight:this.agentStartButtonHeight()}).width('100%').backgroundColor(Colors.action).fontColor(Colors.onAction).borderWidth(Colors.systemControls ? 0.67 : 0).borderColor(Colors.prominentRim).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('buttonPrimary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontWeight(FontWeight.Medium).labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis}).hitTestBehavior(HitTestMode.Block).enabled(this.canStartAgent()).onClick(() => this.launch.createAgent()).id('agent.create')
      }.width('100%').backgroundColor(Colors.sheetBackground).border({ width: { top: 0.5 }, color: Colors.divider }).padding({left:24,right:24,top:10,bottom:this.agentActionBottom()}).hitTestBehavior(HitTestMode.Block)
    }.width('100%').height('100%').justifyContent(FlexAlign.End).hitTestBehavior(HitTestMode.Transparent)
  }
  @Builder newAgentForm() {
    if (this.agentPanel === 'worktree') {
      WorktreeSheet({form:this.launch.startWorktree,onCancel:() => this.launch.closeAgentPanel(),onRetry:() => this.launch.makeChildFromAgent(),onSubmit:() => this.launch.selectNewAgentTree(),onReconcile:(replay:boolean) => this.launch.selectNewAgentTree(true,replay)})
    } else if (this.agentPanel) {
      AgentStartPicker({kind:this.agentPanel,choices:this.launch.launchChoices,heading:this.launch.agentPickerTitle(),options:this.launch.pickerOptions(),
        selected:this.launch.selectedPickerId(),manual:this.agentPanel === 'launcher' && !this.launch.launchListReady || this.agentPanel === 'model' && this.launch.launchChoices.acceptsTypedModel,
        back:() => this.launch.closeAgentPanel(),choose:(v:string) => this.launch.chooseAgentOption(v),browse:(path:string) => this.launch.browseAgentFolder(path)})
    } else {
      Column() {
        Row() {
          Button({type:ButtonType.Circle}) { PhoneNavigationIcon({mark:'navigationClose'}) }
            .width(PhoneStyle.bar).height(PhoneStyle.bar).padding(0).backgroundColor(Colors.sheetCard)
            .border({width:0.5,color:Colors.divider,radius:PhoneStyle.bar/2})
            .accessibilityText(tr('cancel')).onClick((): void => {
              if (this.launch.canDiscardCurrentAgentLaunch()) {
                const snap = this.launch.currentDiscardSnapshot();
                if (this.launch.hasUnsentAgentLaunchContent()) {
                  try {
                    this.getUIContext().showAlertDialog({
                      title: tr('discard'), message: tr('agent_launch_discard_hint'),
                      primaryButton: { value: tr('close'), action: (): void => this.launch.closeNewAgentSheet(snap) },
                      secondaryButton: { value: tr('discard'), fontColor: Colors.danger,
                        action: (): void => this.launch.discardFailedAgentLaunch(snap) }
                    });
                  } catch (error) { this.model.reportError(error as Error); }
                } else this.launch.discardFailedAgentLaunch(snap);
              } else if (this.launch.startFailure) this.launch.closeNewAgentSheet();
              else this.launch.cancelFreshNewAgentSheet();
            }).enabled(!this.creatingAgent).id('agent.cancel')
          Text(tr('phone_new_chat_title')).fontSize(17).maxFontScale(Tokens.chromeFontMaxScale).maxLines(2).fontWeight(600).minFontScale(Tokens.typeMinScale('navTitle')).fontColor(Colors.ink).textAlign(TextAlign.Center).layoutWeight(1)
          Blank().width(PhoneStyle.bar)
        }.width('100%').padding({left:PhoneStyle.page,right:PhoneStyle.page,top:16,bottom:10})
        Stack({alignContent:Alignment.Bottom}) {
          this.agentStartFields()
          if (this.environment.keyboardHeightPx > 0) {
            Rect().width('100%').height(this.agentActionBottom()).fill(Colors.sheetBackground)
              .hitTestBehavior(HitTestMode.Block).accessibilityLevel('no').id('agent.keyboard.inset')
          }
          this.agentStartFooter()
        }.width('100%').layoutWeight(1).clip(true)
      }.width('100%').height('100%').backgroundColor(Colors.sheetBackground)
    }
  }
  @Builder agentStartFields() {
    Scroll(this.agentFormScroll) {
      Column() {
        if (!this.agentWorktree && !this.agentTodo && this.recentSetups.length) {
          this.agentSectionTitle('flow_recent_setups',false)
          Column() { ForEach(this.recentSetups.slice(0,3),(r:RecentAgentSetup) => {
            Row({space:12}) {
              SymbolGlyph(Symbols.folder).fontSize('17vp').fontColor([Colors.link])
              Column({space:2}) {
                Text() {
                  Span(this.launch.recentFolderTitle(r)).fontWeight(600).fontColor(Colors.ink)
                  Span(' · '+this.launch.recentMachineTitle(r)).fontColor(Colors.secondary)
                }.fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                Text([r.launcher,r.model,r.preset,r.effort].filter((v:string) => !!v).join(' · ')).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              if (this.launch.agentMachineKey === r.machine && this.directory === r.cwd && this.launch.launcher === r.launcher && this.launch.agentModelId === r.model && this.launch.agentEffort === r.effort)
                SymbolGlyph(Symbols.check).fontSize('16vp').fontColor([Colors.link])
            }.width('100%').padding({left:16,right:16,top:8,bottom:8}).constraintSize({minHeight:48})
              .onClick(() => this.launch.reuseSetup(r)).accessibilityGroup(true).id('agent.recent')
          },(r:RecentAgentSetup) => r.key) }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(14)
        }
        if (!this.agentWorktree) {
          this.agentSectionTitle('phone_machines',!this.agentTodo && this.recentSetups.length > 0)
          Scroll() { Row({space:12}) {
            ForEach(this.launch.agentMachines(),(m:ResourceRow) => this.machineChoice(m),(m:ResourceRow) => m.group + ':' + m.manager + ':' + m.id + ':' + m.title + ':' + m.state + ':' + this.launch.machineChoiceDetail(m))
          } }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).align(Alignment.Start).width('100%')
            .padding({left:16,right:16,top:12,bottom:12}).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
        }
        if (this.agentWorktree) {
          this.agentSectionTitle('project_join_space',false)
          Column() {
            Row({space:12}) {
              SymbolGlyph(Symbols.spaces).fontSize('18vp').fontColor([Colors.link])
              Text(this.agentWorktree.title).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontColor(Colors.ink)
                .layoutWeight(1).id('agent.workspace.locked')
            }.width('100%').padding({left:20,right:20,top:12,bottom:12})
            this.launchDivider()
            Text(this.launch.agentPathLabel(this.agentWorktree.cwd)).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontFamily('monospace')
              .fontColor(Colors.secondary).width('100%').padding({left:20,right:20,top:12,bottom:12}).id('agent.worktree.locked')
          }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          Text(tr('project_join_help')).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontColor(Colors.secondary)
            .width('100%').padding({left:20,right:20,top:6})
        } else if (this.selectedAgentTree() || this.availableAgentTrees().some((t:ProjectWorktree) => t.pickerWorkspace)) {
          Column() {
            this.workspaceOption()
            if (this.selectedAgentTree()) {
              if (this.selectedAgentTree()!.permits('create')) {
                this.launchDivider()
                Button(tr('tree_create'),{buttonStyle:ButtonStyleMode.TEXTUAL}).constraintSize({minHeight:Tokens.touch}).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.link).onClick(() => this.launch.makeChildFromAgent()).id('agent.child')
              }
            }
          }.width('100%').alignItems(HorizontalAlign.Start).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
            .margin({top:35})
          if (this.selectedAgentTree()) {
            Column() {
              Text(this.launch.selectedTreeKind(this.selectedAgentTree()!)).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                .fontColor(Colors.secondary).id('agent.worktree.kind')
              Text(this.launch.agentPathLabel(this.selectedAgentTree()!.cwd)).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                .fontColor(Colors.secondary).id('agent.worktree')
            }.width('100%').alignItems(HorizontalAlign.Start).padding({left:20,right:20,top:6})
          }
        }
        if (!this.selectedAgentTree() && !this.agentWorktree) {
          this.agentSectionTitle('directory',true)
          Column() {
            this.agentOptionRow('folder')
            ForEach(this.launch.recentAgentDirectories.slice(0,6),(row:LaunchChoice) => {
              Stack({alignContent:Alignment.TopStart}) {
                this.recentDirectory(row)
                Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({left:this.agentSize(48,55),right:20})
                  .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
              }.width('100%')
            },(row:LaunchChoice) => row.id)
          }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)

          if ((this.directory.trim().length > 0 || this.agentModel.demo) && !this.pickedAgentTree) {
            this.agentSectionTitle('worktree_section_title', true)
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceM }) {
                Text(tr('worktree_start_in_new')).fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: this.startInNewWorktree }).selectedColor(Colors.positive)
                  .onChange((val: boolean) => { this.startInNewWorktree = val; }).id('agent.new_worktree.toggle')
              }.width('100%')
              if (this.startInNewWorktree) {
                TextInput({ text: this.launch.startWorktreeBranch, placeholder: agentWorktreeBranch(agentWorktreeNameHint(this.launch.newTask, this.directory)) })
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink).backgroundColor(Colors.control).borderRadius(Tokens.radiusControl)
                  .constraintSize({ minHeight: Tokens.controlTouch }).padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .onChange((val: string) => { this.launch.startWorktreeBranch = val; }).id('agent.new_worktree.branch')
                Text(tr('worktree_start_help')).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary).width('100%')
              }
            }.width('100%').padding(Tokens.spaceM).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius).alignItems(HorizontalAlign.Start)
          }
        }
        this.agentSectionTitle('flow_launcher_model_once',true)
        Column() {
          if (this.launch.agentPresets.length) {
            this.agentOptionRow('preset')
            this.launchDivider()
          }
          this.agentOptionRow('launcher')
          if (this.launch.effectiveLauncher()) {
            this.launchDivider()
            this.agentOptionRow('model')
          }
          if (this.launch.launchChoices.startEfforts(this.launch.chosenLauncher()).length > 0) {
            this.launchDivider()
            this.agentOptionRow('effort')
          }
          if (resolveNewAgentPermissionModes(this.newAgentLauncherMeta()).length > 0) {
            this.launchDivider()
            this.agentOptionRow('permission')
          }
        }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(14)
        if (this.launch.agentPermissionMode && newAgentPermissionDetailKey(this.launch.agentPermissionMode)) {
          Text(tr(newAgentPermissionDetailKey(this.launch.agentPermissionMode)))
            .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
            .fontColor(this.launch.agentPermissionMode === 'bypassPermissions' ? Colors.danger : Colors.secondary)
            .width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.permission.help')
        }
        Text(this.launch.agentModelHelp()).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontColor(Colors.secondary)
          .width('100%').padding({left:12,right:12,top:6}).id('agent.model.help')
        this.agentSectionTitle('flow_first_message',true)
        if (this.chatForward.newFor(this.agentModel)) PhoneForwardNewTray({model:this.agentModel,state:this.chatForward}).enabled(!this.creatingAgent)
        TextArea({text:this.launch.newTask,placeholder:tr(this.promptOptional() ? 'flow_draft_optional' : 'task')})
          .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
          .minLines(3).maxLines(10,{overflowMode:MaxLinesMode.SCROLL}).width('100%')
          .constraintSize({minHeight:this.agentSize(94.33,115.67)})
          .fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).placeholderFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)})
          .padding({left:16,right:16,top:11,bottom:11}).fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          .onFocus(() => this.focusAgentDraft('agent.task'))
          .onBlur(() => { if (this.focusedAgentField === 'agent.task') this.focusedAgentField = ''; })
          .onChange((v:string) => { this.launch.newTask = v; this.launch.agentReconnectRetry?.onFingerprintChanged(this.launch.agentFingerprint()); this.launch.agentWaitingForReconnect = !!this.launch.agentReconnectRetry?.armed; this.launch.saveAgentDraft(); }).id('agent.task')
        if (this.newAgentAttachments.photos.length > 0) {
          Row({ space: 8 }) {
            ForEach(this.newAgentAttachments.photos, (photo: StagedAgentPhoto) => {
              Stack({ alignContent: Alignment.TopEnd }) {
                Image(photo.previewUri).width(54).height(54).objectFit(ImageFit.Cover).borderRadius(8)
                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph($r('sys.symbol.xmark')).fontSize('10vp').fontColor([Color.White])
                }.width(18).height(18).padding(0).backgroundColor(Colors.mediaBadge)
                  .responseRegion(ButtonStyles.touchRegion(18))
                  .accessibilityText(tr('remove'))
                  .enabled(!this.creatingAgent).onClick(() => this.newAgentAttachments?.removePhoto(photo.id))
                  .id('agent.attach.remove_photo.' + photo.id)
              }
            }, (photo: StagedAgentPhoto) => photo.id)
          }.width('100%').padding({ top: 8 }).id('agent.attach.photos')
        }
        if (this.newAgentAttachments?.files?.length) {
          Column({ space: 4 }) {
            ForEach(this.newAgentAttachments.files, (file: StagedAgentFile) => {
              Row({ space: 8 }) {
                SymbolGlyph(Symbols.document).fontSize('15vp').fontColor([Colors.link])
                Text(file.name).fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink).layoutWeight(1).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
                if (file.status === 'uploading') LoadingProgress().width(14).height(14)
                else if (file.status === 'failed') Text(trError(file.errorKey || 'failed')).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.danger)
                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph(IconActions.symbol('remove')).fontSize('14vp').fontColor([Colors.secondary])
                }.width(24).height(24).padding(0).backgroundColor(Color.Transparent).responseRegion(ButtonStyles.touchRegion(24))
                  .accessibilityText(tr('remove')).enabled(!this.creatingAgent).onClick(() => this.newAgentAttachments?.removeFile(file.id))
                  .id('agent.attach.remove_file.' + file.id)
              }.width('100%').padding({ left: 12, right: 8, top: 6, bottom: 6 }).backgroundColor(Colors.sheetCard).borderRadius(10)
            }, (file: StagedAgentFile) => file.id + ':' + file.status)
          }.width('100%').padding({ top: 8 }).id('agent.attach.files')
        }
        if (this.newAgentAttachments?.note || this.newAgentAttachments?.errorKey) {
          Text(this.newAgentAttachments.note || trError(this.newAgentAttachments.errorKey)).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.newAgentAttachments.errorKey ? Colors.danger : Colors.secondary).width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.attach.note')
        }
        if (supportsFirstMessageAttachments(this.newAgentLauncherMeta()) && !this.agentModel.demo) {
          Row({ space: 10 }) {
            Button(tr('photos'), { buttonStyle: ButtonStyleMode.TEXTUAL }).fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar })
              .enabled(!!this.launch.chosenAgentMachine() && this.agentModel.connected && !this.creatingAgent)
              .onClick(() => { const m = this.launch.chosenAgentMachine(); if (m) void this.newAgentAttachments?.pickPhotos(this.agentModel, m.id, this.launch.machineKey(m), m.title || m.id); })
              .id('agent.attach.pick_photos')
            Button(tr('files'), { buttonStyle: ButtonStyleMode.TEXTUAL }).fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar })
              .enabled(!!this.launch.chosenAgentMachine() && this.agentModel.connected && !this.creatingAgent)
              .onClick(() => { const m = this.launch.chosenAgentMachine(); if (m) void this.newAgentAttachments?.pickFiles(this.agentModel, m.id, this.launch.machineKey(m), m.title || m.id); })
              .id('agent.attach.pick_files')
          }.width('100%').padding({ left: 8, right: 8, top: 4 })
        } else if (!supportsFirstMessageAttachments(this.newAgentLauncherMeta()) && this.newAgentAttachments?.hasItems) {
          Text(tr('start_attachments_launcher_refusal')).fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger).width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.attach.refusal')
        }
        this.agentSectionTitle('flow_start_tab_name',true)
        TextInput({text:this.launch.agentTabName,placeholder:tr('flow_start_tab_name_placeholder')})
          .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
          .fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)})
          .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          .constraintSize({minHeight:this.agentSize(52.33,59.33)}).width('100%').padding({left:20,right:20})
          .enterKeyType(EnterKeyType.Done).accessibilityText(tr('flow_start_tab_name'))
          .onFocus(() => this.focusAgentDraft('agent.tab_name'))
          .onBlur(() => { if (this.focusedAgentField === 'agent.tab_name') this.focusedAgentField = ''; })
          .onChange((value:string) => { this.launch.agentTabName = value; }).id('agent.tab_name')
        Text(tr('flow_start_tab_name_help')).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
          .fontColor(Colors.secondary).width('100%').padding({left:20,right:20,top:6}).id('agent.tab_name.help')
        if ((this.agentWorktree || this.launch.pickedAgentTree) && !this.selectedAgentTree()) Text(tr('project_gone')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.danger).padding(8)
      }.width('100%').alignItems(HorizontalAlign.Start).padding({left:16,right:16,bottom:this.agentScrollClearance()}).id('agent.fields.content')
        .onAreaChange((before:Area,after:Area) => this.agentDraftAreaChanged(before,after))
    }.width('100%').height('100%').align(Alignment.TopStart).id('agent.fields')
      .onAreaChange((before:Area,after:Area) => this.agentDraftAreaChanged(before,after))
      .onWillScroll((_x:number,_y:number,_state:ScrollState,source:ScrollSource):void => this.agentFormWillScroll(source))
      .onScrollStop(() => {
        if (this.focusedAgentField && this.agentFocusScrollOrigin >= 0 && this.environment.keyboardHeightPx > 0)
          this.revealFocusedAgentDraft();
      })
  }
  @Builder targetLoading(name: string, param: Object) {
    Column({ space: Tokens.gap }) {
      if (this.model.error) {
        Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.routes.restoreTarget(name, param))
      } else LoadingProgress().width(Tokens.touch).height(Tokens.touch)
    }.width('100%').height('100%').justifyContent(FlexAlign.Center)
  }
  @Builder destinationTitle(name: string, param: Object) {
    if (this.mainDestination(name, param) && !this.wide()) this.peerTitle(true)
    else Text(this.routes.destinationTitleText(name, param))
      .constraintSize({ minHeight: this.headerHeight() })
      .fontSize(Tokens.typeSize('navTitle', Tokens.isCompactWidth(this.activeFoldLayout.masterWidth)))
      .minFontScale(Tokens.typeMinScale('navTitle'))
      .maxFontScale(Tokens.typeMaxScale('navTitle'))
      .fontWeight(FontWeight.Medium).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
      .padding({ left: this.routes.destinationBackHidden(name, param) ? Tokens.page : 0 })
      .margin({ start: LengthMetrics.vp(this.routes.deviceTitleGap(name, param)) })
  }
  private immersiveComputer(name: string, param: Object): boolean {
    return name === 'computer' && this.fullscreenComputer === this.childKey(name, param);
  }

  private screenOrientation(name: string, param: Object): window.Orientation | undefined {
    if (name !== 'computer') return undefined;
    return this.immersiveComputer(name, param) ? this.computerOrientation : this.computerReturnOrientation;
  }

  private finishComputerFullscreen(): void {
    if (this.computerExitTimer !== -1) clearTimeout(this.computerExitTimer);
    this.computerExitTimer = -1;
    this.fullscreenComputer = ''; this.narrowFullscreen = false;
    // The rotation back is done: let the page follow the device again instead of the orientation captured on entry.
    this.computerReturnOrientation = undefined;
    this.environment.setComputerImmersive(false);
  }

  @Monitor('environment.windowWidthPx')
  computerWindowChanged(): void {
    if (this.computerExitTimer !== -1 && this.environment.viewingOrientation() === this.computerReturnOrientation) this.finishComputerFullscreen();
  }

  private exitComputerFullscreen(): void {
    if (this.computerExitTimer !== -1 || this.computerReturnOrientation === undefined ||
      this.environment.viewingOrientation() === this.computerReturnOrientation) { this.finishComputerFullscreen(); return; }
    // Rotate back while Navigation still owns the whole window. A split destination cannot request orientation.
    this.computerOrientation = this.computerReturnOrientation;
    this.computerExitTimer = setTimeout((): void => this.finishComputerFullscreen(), 1000);
  }

  @Builder destination(name: string, param: Object) {
    NavDestination() {
      Stack({ alignContent: Alignment.Top }) {
      Column() {
      if (['projects','project','project_tree','machine_projects'].includes(name)) {
        this.projectPage(name, param as string)
      } else if (name === 'session' || name === 'conversation') {
        if (this.targetReady(name, param)) Conversation({
          compactSwarm: this.compactSwarm,
          onSwarmWorker: (row: ResourceRow): void => {
            if (this.activeChild === this.childKey(name, param) && this.targetReady(name, param)) this.openSwarmWorker(row);
          },
          onRelated:(row:ResourceRow,anchor?:RelatedReadingPosition) => this.routes.openRelated(name,param,row,anchor), takeReturnAnchor:() => this.routes.takeRelatedAnchor(name,param), onOpenComputer:(row:ResourceRow) => {
          if (this.activeChild === this.childKey(name,param) && this.targetReady(name,param) && this.selectedComputer()?.key() === row.key()) this.openComputer(row);
        }, onOpenInChatScreen:(row:ResourceRow) => {
          if (this.activeChild === this.childKey(name,param) && this.targetReady(name,param) && this.selectedComputer()?.key() === row.key()) this.openInChatScreen(row);
        }, readingHeader:this.agentReadingHeader,headerOwner:this.activeChild===this.childKey(name,param) ? this.readingHeaderOwner : '', onOpenTriage: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', true); }, onOpenVoiceSettings: (settingsPage: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(settingsPage, row); }, liftHost:this.messageLift, forwardState:this.chatForward, onForwardOrigin:(row:ResourceRow,item:string):void => this.openPickedChat(row,item), searchPresented:this.chatSearchShown, searchHitId:this.routes.searchHitFor(param), decisionTool:this.routes.decisionToolFor(param), model: this.detailModel, placementFormFactor: this.placementFormFactor(), onPlace: (kind: string) => { if (this.activeChild === this.childKey(name, param)) this.openSpace(kind); }, admission: (): boolean => this.activeChild === this.childKey(name, param) && this.targetReady(name, param), onOpenFile: (path: string) => this.openTools(path), onOpenTerminal: () => { if (this.activeChild === this.childKey(name, param)) this.openTools('', 2); }, active: this.activeChild === this.childKey(name, param), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address, '', this.detailModel), onScopedLink: (address: string, manager: string) => this.openReader(address, manager, this.detailModel), showContextMenu: this.mainDestination(name, param) || this.hideChatTitle(name, param), onOpenCard: (itemId: string, kind: string) => { if (this.activeChild === this.childKey(name, param) && this.targetReady(name, param)) this.routes.openAssistantCard(itemId, kind); }, onLongDraftHeader: (floating: boolean) => {
          const child = this.childKey(name, param);
          if (floating && this.activeChild === child && this.targetReady(name, param)) this.longDraftIdentity = child;
          else if (!floating && this.longDraftIdentity === child) this.longDraftIdentity = '';
        }, onPrimaryStop: (shown: boolean) => { if (this.activeChild === this.childKey(name, param) && this.targetReady(name, param)) this.inlineStopIdentity = shown ? JSON.stringify([this.detailModel.scope(), this.detailModel.connectionGeneration(), this.detailModel.target()]) : ''; }, onShowActions: () => this.showChatActions(name, param, true), actionItems: this.placedChatMenuActions, actionsVisible: this.chatBodyMenuVisible && this.activeChild === this.childKey(name, param), actionsRequest: this.chatMenuRevision, sessionReviewMenu: this.sessionReviewMenu, askSideRequest: this.askSideRequest, assistantModelRequest: this.assistantModelRequest, importantTurnsRequest: this.importantTurnsRequest, onHideActions: (request: number) => this.closeChatActions(request) })
        else this.targetLoading(name, param)
      } else if (name === 'history') {
        if (this.targetReady(name, param)) InteractionHistoryPage({ model: this.detailModel, active: this.activeChild === this.childKey(name, param), onLink: (address: string) => this.openReader(address, '', this.detailModel), onScopedLink: (address: string, manager: string) => this.openReader(address, manager, this.detailModel) })
        else this.targetLoading(name, param)
      } else if (name === 'tools') {
        if (this.targetReady(name, param)) SessionTools({ model: this.detailModel, placementFormFactor: this.placementFormFactor(), phoneSheetHeight:this.phone.compactFormHeight(), initialTab:Wire.number(Wire.parse(param as string),'entry_tab'), onOpenLink: (address: string) => this.openReader(address, '', this.detailModel), initialFile: Wire.text(Wire.parse(param as string), 'open_file'), onWorkspaceReady: (workspace: SessionWorkspace | undefined) => this.detailModel.setWorkspace(workspace) })
        else this.targetLoading(name, param)
      } else if (name === 'applications') {
        ExtensionNavigationPage({ directory: this.applications, onOpen: (entry: ExtensionNavigationEntry): void => { if (this.activeChild === this.childKey(name, param)) this.routes.openApplication(entry); } })
      } else if (name === 'extension') {
        Column() {
          if (!this.routes.applicationAllowed(param)) Row({ space: Tokens.gap }) {
            Text(tr('application_unavailable')).fontSize(Tokens.typeSize('secondary',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).layoutWeight(1)
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).enabled(!this.applications.loading).onClick(() => this.applications.refresh())
          }.width('100%').padding(Tokens.page)
          Column() {
        if (this.targetReady(name, param)) ExtensionPage({ model: this.detailModel, extensionId: this.routeRow(param).id, uiId: Wire.text(this.routeRow(param).data(), 'ui'), state: Wire.text(this.routeRow(param).data(), 'state'), context: Wire.object(this.routeRow(param).data(), 'context'), active: this.activeChild === this.childKey(name, param), authorized: this.routes.applicationAllowed(param), conversationHost: this.extensionConversation.host, refreshRevision: this.extensionRefreshRevision + (Wire.text(this.routeRow(param).data(), 'navigation_extension') ? this.applications.revision : 0), onTitle: (title: string) => { if (this.activeChild === this.childKey(name, param)) { this.routes.extensionTitle = title; this.extensionConversation.setContext({ title: title || undefined }); } }, onNavigate: (effect: ExtensionUINavigationEffect) => this.extensionNavigate(name, param, effect), onLink: (address: string) => { if (this.activeChild === this.childKey(name, param)) this.openReader(address, '', this.detailModel); }, onBack: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } } })
            else this.targetLoading(name, param)
          }.width('100%').layoutWeight(1).visibility(this.routes.applicationAllowed(param) ? Visibility.Visible : Visibility.None)
        }.width('100%').height('100%')
      } else if (name === 'overview') {
        OverviewPage({ model: this.model, overviewModel: this.hoistedOverview, active: this.activeChild === this.childKey(name, param),
          onNavigate: (k: string, a: string, b: string) => { if (this.activeChild === this.childKey(name, param)) this.routes.routeOverview(k, a, b); } })
      } else if (name === 'resources_hub') {
        ResourcesPage({ model: this.model, placementFormFactor: this.placementFormFactor(), resourcesModel: this.hoistedResources, initialSection: typeof param === 'string' ? param : 'usage', active: this.activeChild === this.childKey(name, param),
          onMachineAction: (k: string, row?: ResourceRow) => this.routes.routeResourcesMachine(name, param, k, row) })
      } else if (name === 'machine_agents' || name === 'settings' && this.settingsKind(param) === 'machines') {
        MachineDirectory({model:this.model,placementFormFactor:this.placementFormFactor(),settingsScope:this.model.section === 3 || this.routes.phoneSettingsDepth >= 0, selected:name === 'machine_agents' ? this.routeRow(param) : undefined, active:this.activeChild === this.childKey(name,param),
          onMachine:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'machine',row), onDetails:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'details',row),
          onComputer:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'computer',row), onComputerUnlock:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'computer_unlock',row),
          onManage:() => this.routes.routeResourcesMachine(name,param,'manage'), onSession:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'session',row),
          onStorageMap:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'storage_map',row), onTerminals:(row:ResourceRow) => this.routes.routeResourcesMachine(name,param,'terminals',row), onRemoved:(machineId:string) => this.routes.onMachineRemoved(machineId)})
      } else if (name === 'machine_settings') {
        if (!this.routeRow(param).id || this.targetReady(name,param)) SettingsPage({model:this.routeRow(param).id ? this.detailModel : this.model, initialMachine:this.routeRow(param).id ? this.routeRow(param) : undefined,
          onNewSession:(row:ResourceRow) => { void this.launch.prepareAgent(undefined, undefined, false, () => this.activeChild === this.childKey(name,param), row); }, page:'machines',active:this.activeChild === this.childKey(name,param),onComputer:(row:ResourceRow) => this.openComputer(row),
          onChat:(row:ResourceRow) => { if (this.routeRow(param).id) void this.routes.openMachineChat(param,row,name); else this.openFrom(name,param,row); }})
        else this.targetLoading(name,param)
      } else if (name === 'computer') {
        if (this.targetReady(name, param)) ComputerScreenPage({ model: this.detailModel, row: this.routeRow(param), active: this.activeChild === this.childKey(name, param),
          fullscreen: this.immersiveComputer(name, param), autoUnlock: this.routes.computerAutoUnlock, fromSession: this.routes.computerFromSession, onFullscreen: (shown: boolean) => {
            if (this.activeChild === this.childKey(name, param)) {
              if (shown) {
                this.computerReturnOrientation = this.environment.viewingOrientation();
                this.environment.setComputerImmersive(true);
                this.computerOrientation = window.Orientation.AUTO_ROTATION_RESTRICTED;
                this.fullscreenComputer = this.childKey(name, param);
              } else this.exitComputerFullscreen();
            }
          }, onRotate: (landscape: boolean) => {
            if (this.immersiveComputer(name, param)) this.computerOrientation = landscape ? window.Orientation.LANDSCAPE : window.Orientation.PORTRAIT;
          }, onMinimizePip: () => {
            if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); }
          }, onHandBack: (session: ResourceRow) => {
            void this.routes.handBackComputerSession(session);
            if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); }
          }, onClose: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } } })
        else this.targetLoading(name, param)
      } else if (name === 'file') {
        if (this.targetReady(name, param)) RemoteDocumentPage({ model: this.detailModel, placementFormFactor: this.placementFormFactor(), row: this.routeRow(param), active: this.activeChild === this.childKey(name, param), onLink: (address: string) => this.openReader(address, '', this.detailModel) })
        else this.targetLoading(name, param)
      } else if (name === 'inbox' || name === 'todo_source' || name === 'todo_thread' || name === 'resources' && param === 'inbox') {
        if (name === 'resources' || this.targetReady(name, param)) InboxWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: name === 'resources' ? this.model : this.detailModel, row: name === 'resources' ? undefined : this.routeRow(param), list: name === 'resources', phoneList: !this.wide() && name === 'resources', visible: this.activeChild === this.childKey(name, param), refreshRevision: this.inboxRefreshRevision, toolbarActions:!this.wide() && this.rootModuleMenuKind()==='inbox', composeRevision:this.inboxComposeRevision, keyboardCommand: name === 'resources' ? this.workstation.listKeyboardCommand : '', keyboardSeq: name === 'resources' ? this.workstation.listKeyboardSeq : 0, requestedTab: this.routes.inboxTabRequest, tabRequestSeq: this.routes.inboxTabRequestSeq, historyFocusId: this.routes.inboxHistoryFocusId, onTabChanged: (tab: InboxWorkspaceTab) => { this.inboxActiveTab = tab; }, onComposeAvailability:(enabled:boolean) => { if (this.activeChild===this.childKey(name,param) && this.rootModuleMenuKind()==='inbox') { this.inboxComposeScope=this.inboxPermissionOwner();this.inboxComposeAvailable=enabled; } }, handoffRequested: this.pendingInboxHandoff === this.childKey(name, param), onHandoffConsumed: () => { if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = ''; },
          onChanged: () => { if (this.activeChild === this.childKey(name, param)) this.inboxRefreshRevision++; }, onOpen: (row: ResourceRow) => this.openFrom(name, param, row), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onOpenHistoryTodo: (todoId: string) => { const todo = this.model.todos.find((r: ResourceRow) => r.id === todoId); if (todo) this.openLinkedResource(todo); else if (this.model.todosPageVisible()) this.openSpace('todo'); }, onOpenHistoryTaskRun: (_taskId: string, _runId?: string) => { this.openSpace('schedules'); }, onOpenHistorySettings: () => { this.openSettings('notifications'); }, onOpenWeeklyReview: (reviewId?: string) => { this.sheets.openWeeklyReviewSheet(reviewId || ''); }, onHandoff: (row: ResourceRow) => this.openFrom(name, param, row), onBatchHandoffPrompt: (snippet: string, count: number) => this.workstation.handleBatchHandoffPrompt(snippet, count), onLink: (address: string) => this.openReader(address, '', name === 'resources' ? this.model : this.detailModel), onOpenTriageSettings: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', false); } })
        else this.targetLoading(name, param)
      } else if (name === 'todo' || name === 'resources' && param === 'todo') {
        if (name === 'resources' || this.targetReady(name, param)) TodoWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: name === 'resources' ? this.model : this.detailModel, row: name === 'todo' ? this.routeRow(param) : undefined, list: name === 'resources', visible: this.activeChild === this.childKey(name, param),
          phoneList:!this.wide() && name==='resources' && param==='todo', phoneDetail:!this.wide() && name==='todo', createRevision:this.todoCreateRevision, keyboardCommand: name === 'resources' ? this.workstation.listKeyboardCommand : '', keyboardSeq: name === 'resources' ? this.workstation.listKeyboardSeq : 0,
          onTitle: (title: string) => { if (name === 'todo' && this.activeChild === this.childKey(name, param)) this.routes.todoTitle = title; }, onOpen: (row: ResourceRow) => this.openFrom(name, param, row), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address, '', name === 'resources' ? this.model : this.detailModel), onScopedLink: (address: string, manager: string) => this.openReader(address, manager, name === 'resources' ? this.model : this.detailModel), onCreateAgent: (todo: ResourceRow) => this.createAgentFrom(name, param, todo), onBatchHandoffPrompt: (snippet: string, count: number) => this.workstation.handleBatchHandoffPrompt(snippet, count) })
        else this.targetLoading(name, param)
      } else if (name === 'knowledge_map') {
        if (param === this.model.scope()) PhoneKnowledgeMap({ model:this.model,
          onEntry:(row:ResourceRow)=>this.openFrom(name,param,row), onSelection:()=>{ if (this.activeChild===this.childKey(name,param)) this.pushPlace('settings','phone_knowledge_selection'); } })
      } else if (name === 'knowledge' || name === 'recordings' || name === 'knowledge_meetings' || name === 'resources' && param === 'knowledge') {
        if (name !== 'knowledge' || this.targetReady(name, param)) KnowledgeWorkspacePage({ meetingMenu:name==='recordings' ? this.meetingOptions : undefined,landingMenu:!this.wide() && (name==='knowledge_meetings' || name==='resources' && param==='knowledge') ? this.knowledgeMenu : undefined, initialKind: name === 'recordings' ? 'recordings' : name === 'knowledge_meetings' ? 'meetings' : '', editRevision:this.recordingEditRevision, phoneRecordingDetail:name==='knowledge' && !this.wide(), onOpenMap:() => { if (this.activeChild === this.childKey(name,param)) this.pushPlace('knowledge_map',this.model.scope()); }, onOpenMemory:() => { if (this.activeChild === this.childKey(name,param)) this.openSettings('memory'); }, onAllMeetings:() => { if (this.activeChild === this.childKey(name,param)) this.pushPlace('knowledge_meetings',''); }, onOpenExtensionMarket:() => { if (this.activeChild === this.childKey(name,param)) this.openSettings('extensions'); }, model: name !== 'knowledge' ? this.model : this.detailModel, row: name === 'knowledge' ? this.routeRow(param) : undefined, visible: this.activeChild === this.childKey(name, param),
          onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onChat: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address, '', name !== 'knowledge' ? this.model : this.detailModel) })
        else this.targetLoading(name, param)
      } else if (name === 'resources' && param === 'health') {
        HealthRoutePage({ model: this.model, applications: this.applications, active: this.activeChild === this.childKey(name, param),
          conversationHost: this.extensionConversation.host, refreshRevision: this.extensionRefreshRevision,
          onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onChat: (row: ResourceRow) => this.openFrom(name, param, row),
          onLink: (address: string) => this.openReader(address),
          onOpenHealthSettings: () => { if (this.activeChild === this.childKey(name, param)) this.routes.openHealthSettings(); },
          onExtensionNavigate: (owner: ClientModel, effect: ExtensionUINavigationEffect) => this.healthExtensionNavigate(name, param, owner, effect),
          onBack: () => { if (this.activeChild === this.childKey(name, param)) this.phoneBack(); } })
      } else if (name === 'resources' || name === 'resource') {
        if (name === 'resources' || this.targetReady(name, param)) ResourcePage({ model: name === 'resources' ? this.model : this.detailModel, onLink: (address: string) => this.openReader(address, '', name === 'resources' ? this.model : this.detailModel), kind: name === 'resources' ? param as string : this.routeRow(param).kind, list: name === 'resources', onOpen: (row: ResourceRow) => this.openFrom(name, param, row),
          onHandoff: (row: ResourceRow) => this.routes.handoffResource(row) })
        else this.targetLoading(name, param)
      } else if (name === 'settings_root') {
        this.settingsList()
      } else if (name === 'assistant') {
        if (this.targetReady(name, param)) AssistantDetailPage({ onOpenTriage: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', true); }, model: this.detailModel, active: this.activeChild === this.childKey(name, param), itemId: Wire.text(this.routeRow(param).data(), 'assistant_item_id'), kind: Wire.text(this.routeRow(param).data(), 'assistant_item_kind'), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address, '', this.detailModel), onScopedLink: (address: string, manager: string) => this.openReader(address, manager, this.detailModel), onDeleted: (deletedId: string) => { this.stack.pop(); this.savePath(); this.routes.onConversationDeleted(deletedId); } })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && (this.settingsKind(param) === 'phone' || this.settingsKind(param) === 'voice')) {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) DevicePage({ model: this.settingsModel(param), page: this.settingsKind(param), active: this.activeChild === this.childKey(name, param), onLeave: (owner: ClientModel) => this.restoreDeviceOwner(owner), onLink: (address: string) => this.openReader(address, '', this.settingsModel(param)), onScopedLink: (address: string, manager: string) => this.openReader(address, manager), onOpenVoiceSettings: (settingsPage: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(settingsPage, row); } })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && this.settingsKind(param) === 'phone_knowledge_selection') {
        PhoneKnowledgeSelection({model:this.settingsModel(param)})
      } else if (name === 'settings' && this.settingsKind(param) === 'phone_meeting_options') {
        PhoneMeetingSettings({model:this.settingsModel(param)})
      } else if (name==='settings' && this.settingsKind(param)==='phone_settings_advanced') {
        SettingsDirectory({advanced:true,model:this.settingsModel(param),label:(key:string):string=>this.routes.settingsLabel(key),onOpen:(key:string)=>this.openSettings(key)})
      } else if (name==='settings' && this.settingsKind(param)==='phone_inbox_sources') {
        PhoneInboxSources({model:this.settingsModel(param),navigation:this.routes.inboxSourcesNav,onAsk:(text:string)=>this.routes.askFromInboxSources(text),
          onWeb:(address:string)=>this.openReader(address, '', this.settingsModel(param))})
      } else if (name==='settings' && this.settingsKind(param)==='phone_default_permissions') {
        List() { PhoneDefaultPermissionSection({model:this.settingsModel(param)}) }.width('100%').height('100%').padding(16)
      } else if (name==='settings' && this.settingsKind(param)==='phone_native_alarms') {
        PhoneAlarmsSettings({active:this.activeChild===this.childKey(name,param)})
      } else if (name==='settings' && this.settingsKind(param)==='phone_xiaoyi') {
        XiaoYiSettingsPage({model:this.settingsModel(param)})
      } else if (name === 'settings' && this.settingsKind(param) === 'sharing_links') {
        SharingAddressSettings({ model: this.settingsModel(param), active: this.activeChild === this.childKey(name, param) })
      } else if (name==='settings' && ['phone_hubs','phone_pairing','about','storage','phone_live_screen','phone_health_reports'].includes(this.settingsKind(param))) {
        PhoneSettingsDevicePages({model:this.settingsModel(param),page:this.settingsKind(param),onOpen:(key:string)=>this.openSettings(key),onPair:()=>this.pairFromSettings()})
      } else if (name === 'settings' && ['phone_agent_options','phone_language_options'].includes(this.settingsKind(param))) {
        PhoneSettingsOptions({model:this.model,page:this.settingsKind(param),label:(k:string):string => this.routes.settingsLabel(k),onOpen:(k:string) => this.openSettings(k)})
      } else if (name === 'settings' && ['phone_agent_folders', 'phone_claude_config', 'phone_codex_config', 'phone_agy_config', 'phone_agent_followup', 'phone_agent_templates'].includes(this.settingsKind(param))) {
        PhoneAgentSettingsPage({model:this.settingsModel(param), page:this.settingsKind(param), onTemplateApplied:() => this.handleNativeTemplateApplied(), onOpenPage:(nextPage:string) => { if (this.activeChild === this.childKey(name, param)) this.openSettings(nextPage, NavigationContext.from(name, param as string).scoped); }})
      } else if (name === 'settings' && this.routes.isAdminPage(this.settingsKind(param))) {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) AdminWorkspacePage({ model: this.settingsModel(param), page: this.settingsKind(param) === 'phone_new_assistant' ? 'managers' : this.settingsKind(param), createManagerOnly:this.settingsKind(param) === 'phone_new_assistant', installingManager:NavigationContext.installingManagerFor(param as string,this.model.scope()), row: NavigationContext.from(name, param as string).scoped ? NavigationContext.from(name, param as string).row : undefined, active: this.activeChild === this.childKey(name, param), refreshRevision: this.adminRefreshRevision,
          onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onOpenMachine: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail('machines', row); }, onOpenPage: (nextPage: string) => { if (this.activeChild === this.childKey(name, param)) this.openSettings(nextPage, NavigationContext.from(name, param as string).scoped); }, onMemorySource: (href: string) => this.routes.openMemoryDreamSource(name, param, href) })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && this.settingsKind(param) === 'devices') {
        SignedInDevicesPage({ model: this.model, active: this.activeChild === this.childKey(name, param) })
      } else if (name === 'settings' && this.settingsKind(param) === 'ssh') {
        SshSettingsPage({ tunnel: this.settingsModel(param).ssh, active: this.activeChild === this.childKey(name, param),
          onSaved: (): void => { const owner = this.settingsModel(param); if (this.activeChild === this.childKey(name, param)) owner.selectProfile(owner.profile, true); } })
      } else if (name === 'settings') {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) SettingsPage({ model: phoneAppearancePage(this.settingsKind(param)) || this.settingsKind(param) === 'phone_agent_layout' ? this.model : this.settingsModel(param), onNewSession:(row:ResourceRow) => { void this.launch.prepareAgent(undefined, undefined, false, () => this.activeChild === this.childKey(name,param), row); }, phoneAppearanceRoute:this.settingsKind(param).startsWith('phone_look_') ? this.settingsKind(param) : '',
          placementFormFactor:this.placementFormFactor(), agentLayoutOnly:this.settingsKind(param) === 'phone_agent_layout', agentWorkspace: this.agentWorkspace, onChat: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openLinkedResource(row); }, active: this.activeChild === this.childKey(name, param), page: this.settingsKind(param) === 'phone_agent_layout' || phoneAppearancePage(this.settingsKind(param)) ? 'appearance' : this.settingsKind(param), onDetail: (page: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(page, row); }, onExtension: (extensionId: string, uiId: string, title: string) => { if (this.activeChild === this.childKey(name, param)) this.routes.openExtension(this.settingsModel(param), extensionId, uiId, title); }, onBack: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } }, onComputer: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openComputer(row); }, onOpen: (page: string) => this.openSettings(page, NavigationContext.from(name, param as string).scoped), onPair: () => this.pairFromSettings(), onDemo: () => { this.model.useDemo(); }, onExitDemo: () => { void this.exitDemoMode(); }, onStartFirstChat: () => this.openSpace('persona') })
        else this.targetLoading(name, param)
      }
      }.width('100%').height('100%')
      if (this.wide() && !this.immersiveComputer(name, param)) {
        this.phoneTopScrollScrim(name === 'resources' && param === 'inbox' ? 'grouped' : 'canvas')
      }
      }.width('100%').height('100%')
    }.title({ builder: () => this.destinationTitle(name, param), height: this.headerHeight() }, { systemMaterial: this.titleMaterial })
      .hideTitleBar(!this.wide() || this.immersiveComputer(name, param) || (this.hideChatTitle(name, param) && !this.mainDestination(name, param)))
      .preferredOrientation(this.screenOrientation(name, param))
      .hideBackButton(this.routes.destinationBackHidden(name, param))
      .backgroundColor(name === 'resources' && param === 'inbox' ? Colors.grouped : Colors.canvas)
      .menus(this.navigationMenus(name, param))
      .onShown(() => this.routes.routeShown(name, param))
      .onHidden(() => { if (name === 'computer' && (this.activeChild === this.childKey(name, param) || this.immersiveComputer(name, param))) {
        this.finishComputerFullscreen(); this.computerReturnOrientation = undefined;
      } if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = ''; if (this.activeChild === this.childKey(name, param)) { this.activeChild = ''; this.dismissChatActions(); } if ((name === 'session' || name === 'conversation') && this.routeRow(param).key() === this.detailModel.selected.key()) this.detailModel.hideConversation(false); if (name === 'assistant') this.detailModel.watchDecisions(false); if (name === 'tools') this.detailModel.releaseTerminal(); })
      .onBackPressed((): boolean => {
        if (this.dismissTopOverlay()) return true;
        if (this.immersiveComputer(name, param)) { this.exitComputerFullscreen(); return true; }
        if (this.routes.returnToPhoneSettings()) return true;
        if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = '';
        this.phoneBack();
        return true;
      })
  }
  private isForwardChoosing(): boolean {
    return this.chatForward.isChoosing(this.detailModel) || this.chatForward.isChoosing(this.model);
  }
  private closeForwardNavigation(): boolean {
    if (this.isForwardChoosing()) { this.chatForward.cancelPicker(); return true; }
    if (this.chatForward.isPicking(this.detailModel)) { this.chatForward.end(); return true; }
    return false;
  }
  @Monitor('launch.showSheet') forwardFormVisibility(change:IMonitor): void {
    const visible=change.value<boolean>('launch.showSheet');
    if (visible && visible.before && !visible.now && this.sheetKind==='newagent') this.chatForward.clearNew();
  }
  onBackPress(): boolean {
    return this.dismissTopOverlay();
  }

  @Builder detachedWideCodePane() {
    IndexDetachedCodePane({
      detailModel: this.detailModel,
      detachedCodeTab: this.detachedCodeTab,
      onSelectTab: (tab: number) => {
        this.detachedCodeTab = tab;
        this.detachedCodeWorkspace?.selectTab(tab);
      },
      onDock: () => this.workstation.handleCodeDetachToggle(),
      onWorkspaceReady: (ws: SessionWorkspace | undefined) => {
        this.detachedCodeWorkspace = ws;
        if (ws) ws.selectTab(this.detachedCodeTab);
      },
      onOpenLink: (address: string) => this.openReader(address, '', this.detailModel)
    })
  }

  @Builder inChatScreenPanelContent(isModal: boolean) {
    if (this.inChatScreenRow) {
      IndexInChatScreenPanel({
        detailModel: this.detailModel,
        row: this.inChatScreenRow,
        session: this.inChatScreenSession,
        active: this.inChatScreenOpen && (this.shownName === 'session' || this.shownName === 'conversation'),
        isModal,
        canPopOut: this.workstation.canPopOutWindowNow() && this.detailModel.screenShareAllowedFor(this.inChatScreenRow),
        onPopOut: (): void => {
          const target = this.inChatScreenRow;
          this.closeInChatScreen();
          if (target) {
            const owner = this.model.directoryOwnerFor(target) || this.detailModel;
            void this.floatWindow.openSubWindow({
              kind: 'screen',
              owner,
              row: target,
              primaryScope: this.model.scope(),
              primaryHubId: this.model.profile?.id || '',
              windowWidthVp: this.workstation.effectiveWindowWidthVp()
            });
          }
        },
        onBackToChat: (): void => {
          const origin = this.inChatScreenSession;
          this.closeInChatScreen();
          if (origin) this.openLinkedResource(origin);
        },
        onHandBack: (sessionRow: ResourceRow): void => {
          void this.routes.handBackComputerSession(sessionRow);
          this.closeInChatScreen();
        },
        onClose: (): void => this.closeInChatScreen()
      })
    }
  }

  @Builder activeRecordingWorkspaceBanner() {
    if (this.model.profile.id && this.otherActiveRecordings().length > 0 && this.phoneTop !== 'recordings') {
      IndexActiveRecordingBanner({
        recordings: this.otherActiveRecordings(),
        activeRecordings: this.activeRecordings,
        onOpenRecordings: () => this.openSpace('recordings'),
        onConfirmStop: (rec: ActiveHubRecording): void => {
          try { confirmStopWorkspaceRecording(this.getUIContext(), this.model, this.activeRecordings, rec); }
          catch (error) { this.model.reportError(error as Error); }
        }
      })
    }
  }

  @Builder demoBanner() {
    if (this.model.demo && this.model.profile.id) DemoModeStrip({ onExit: () => { void this.exitDemoMode(); } })
  }
  build() {
    Stack() {
    if (this.drawerFraction > 0 && this.fullHeightPhone() && !this.environment.keyboardHeightPx) {
      ShellDrawerBackdrop({ phone: this.phone })
    }
    ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
      styleID: phoneInterfaceStyleID(this.model.style),
      interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
        this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
      surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
      selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
    Stack({alignContent:Alignment.TopStart}) {
      if (this.model.profile.id && !this.wide() && !this.phoneChatsOn() && (this.spacesShown || this.phone.drawerMounted)) {
        Column() { this.spacesContent() }.width(this.phone.drawerWidth()).height('100%').backgroundColor(Colors.phoneDrawerSurface)
          .expandSafeArea([SafeAreaType.SYSTEM], [SafeAreaEdge.TOP, SafeAreaEdge.BOTTOM])
          .accessibilityLevel(this.spacesShown ? 'auto' : 'no-hide-descendants')
      }
      Stack({alignContent:Alignment.TopStart}) {
        ShellFoldWorkbenchHost({
          model: this.model, detailModel: this.detailModel, workstation: this.workstation, floatWindow: this.floatWindow,
          shownName: this.shownName, workbenchInterruptKey: this.workbenchInterruptKey,
          onOpenTools: (tab: number): void => this.openTools('', tab),
          onOpenSession: (row: ResourceRow): void => this.openPickedChat(row),
          onInterrupt: (row: ResourceRow): void => { void this.interruptSessionFromWorkbench(row); },
          onOpenXiaoYi: (): void => this.routes.openXiaoYiQuick(),
          onOpenTokenUsage: (): void => { this.sheets.tokenUsageOpen = true; },
          onOpenLink: (address: string): void => this.openReader(address, '', this.detailModel),
          onOpenStorageMap: (machine: ResourceRow): void => {
            this.sheets.storageUsageRow = machine;
            this.sheets.storageUsageSheetShown = true;
          },
          onOpenShortcutsHud: (): void => this.toggleShortcutHud()
        }) {
          Column() {
            if (!this.model.profile.id) {
              Stack() {
                PhoneFirstRun({error:this.model.error ? trError(this.model.error) : '',pendingCleanup:this.model.pendingCleanupCount>0,
                  onScan: (): void => this.openSheet('connect', 'scan'),
                  onManual: (): void => this.openSheet('connect', 'manual'),onDemo: (): void => this.openSheet('tour'),onCleanup: (): void => { void this.model.retryCleanup(); }})
              }.width('100%').height('100%')
                .bindSheet($$this.launch.showSheet, this.sheetContent(), this.formSheetOptions(false))
            } else {
              ShellFoldTopPane({ workstation: this.workstation }) {
                ShellBannerOverlayHost({ workstation: this.workstation,
                  demo: (): void => this.demoBanner(), activeRecording: (): void => this.activeRecordingWorkspaceBanner() })
                if (!this.wide() && !this.floatingProjectHeader && !this.floatingDraftHeader && (this.phoneTop || this.model.section!==1 || !this.agentSearching) && this.phoneTop !== 'project_tree' && (this.phoneTop || !this.projectPlace() || !this.projectSearching)) this.phoneHeader()
                Stack({ alignContent: Alignment.TopStart }) {
                  if (this.showSplitEmptyDetail()) {
                    this.splitEmptyDetail()
                  }
                  Navigation(this.stack) { this.primaryContent() }.title({ builder: this.peerTitle, height: this.headerHeight() }, { systemMaterial: this.titleMaterial }).titleMode(NavigationTitleMode.Mini)
                    .hideBackButton(true).hideTitleBar(this.rail() || !this.wide()).menus([])
                    .backgroundColor(this.showSplitEmptyDetail() ? Color.Transparent : Colors.canvas)
                    .toolbarConfiguration([])
                    .hideNavBar(!!this.fullscreenComputer).mode(this.wide() && !this.fullscreenComputer ? NavigationMode.Split : NavigationMode.Stack)
                    .navBarWidth(this.cockpitBudget.masterWidth)
                    .navBarWidthRange(this.cockpitBudget.collapsedRail ? [Tokens.collapsed, Tokens.collapsed] : [this.splitMasterMinWidth(), this.activeFoldLayout.masterMax])
                    .minContentWidth(this.activeFoldLayout.detailMin).enableDragBar(!this.cockpitBudget.collapsedRail).navDestination(this.destination)
                    .onAreaChange((): void => this.workstation.updateBreakpoint()).width('100%').height('100%').padding({ bottom: this.phoneBottomBarRoom() })

                    .bindSheet($$this.launch.showSheet, this.sheetContent(), this.formSheetOptions(true))
                }.width('100%').layoutWeight(1)
                if (this.workstation.showDetachedCodePane() && !this.hoverSplit.active) {
                  this.detachedWideCodePane()
                }
              }
              if (this.hoverSplit.active) {
                Row().width('100%').height(this.hoverSplit.creaseBandVp).backgroundColor(Colors.grouped).id('fold.hover.crease')
                Column() {
                  ShellHoverDeck({
                    model: this.model,
                    detailModel: this.detailModel,
                    environment: this.environment,
                    hoverDecisions: this.hoverDecisions,
                    hoverActive: this.hoverSplit.active,
                    isWide: this.wide(),
                    supportsInspector: this.activeFoldLayout.supportsInspector,
                    deckHeightVp: this.hoverSplit.bottomPaneHeightVp,
                    deckDensity: this.hoverSplit.density,
                    onStepRelay: (direction: 1 | -1): void => this.workstation.stepFoldRelay(direction),
                    onOpenToolsTab: (tab: number): void => this.openTools('', tab),
                    onOpenXiaoYi: (): void => this.routes.openXiaoYiQuick(),
                    onToggleInspector: (): void => this.toggleFoldInspector(),
                    onOpenPickedChat: (row: ResourceRow): void => this.openPickedChat(row)
                  })
                }.width('100%').layoutWeight(1).id('fold.hover.tabletop')
              }
            }
          }.layoutWeight(1).height('100%').backgroundColor(Colors.canvas)
            .accessibilityLevel(this.chatSearchShown || this.spacesShown && !this.wide() ? 'no-hide-descendants' : 'auto')
          if (this.routes.showInChatSplitScreen()) {
            ShellFoldScreenPane({ screen: (): void => this.inChatScreenPanelContent(false) })
          }
        }
      if (this.floatingProjectHeader || this.floatingDraftHeader) Column() {
        this.phoneHeader()
        this.phoneTopScrollScrim()
      }.width('100%')
        .backgroundBlurStyle(BlurStyle.COMPONENT_THIN).hitTestBehavior(HitTestMode.Transparent)
        .accessibilityLevel(this.spacesShown || this.chatSearchShown ? 'no-hide-descendants' : 'auto')
      else if (this.model.profile.id && this.phoneHeaderVisible() && this.phoneHeaderHeight > 0 && !this.readingHeaderCovered()) {
        Row() {
          this.phoneTopScrollScrim()
        }.width('100%').margin({ top: this.phoneHeaderHeight }).hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
      }
      if (this.drawerFraction > 0 && !this.wide()) Row().width('100%').height('100%')
        .backgroundColor(Colors.subtleScrim)
        .opacity(this.drawerFraction)
        .onClick(() => this.spacesShown = false).accessibilityText(tr('close')).id('spaces.dismiss')
      }.width('100%').height('100%').backgroundColor(Colors.canvas)
        .scale({ x: 1, y: this.wide() || this.phoneChatsOn() ? 1 : 1 - this.drawerFraction * 0.035 })
        .borderRadius(this.drawerFraction > 0 && !this.wide() && !this.phoneChatsOn() ? 32 : 0).clip(this.drawerFraction > 0 && !this.wide() && !this.phoneChatsOn())
        .border(this.drawerFraction > 0 && !this.wide() && !this.phoneChatsOn() ? { width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: 32 } : { width: 0 })
        .shadow({radius:this.drawerFraction > 0 && !this.wide() && !this.phoneChatsOn() ? 24 : 0,color:Colors.drawerShadow})
        .translate({x:this.wide() || this.phoneChatsOn() ? 0 : this.drawerFraction * this.phone.drawerWidth()})
      if (this.chatSearchShown && this.startSearchInAgents) Column() {
        this.phoneSearch()
      }.width('100%').height('100%').backgroundColor(Colors.grouped).zIndex(2).id('shell.chat_search')
      if (!this.wide() && (this.phoneMoreShown || this.phoneMoreDragFraction > 0)) {
        PhoneMoreOverlay({ model: this.model, spaces: this.arrangedSpaces('drawer'), inboxCount: this.placeCount('inbox'), todoCount: this.placeCount('todo'), hubName: this.model.profile.name, interactive: this.phoneMoreShown && this.phoneMoreDragFraction === 0, onSelectSpace: (kind: string): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; this.openSpace(kind); }, onClose: (): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; } }).translate({ x: computeMoreOverlayTranslateX(this.phoneMoreDragFraction > 0 ? this.phoneMoreDragFraction : (this.phoneMoreShown ? 1 : 0), this.phone.phoneWidth) }).animation(this.phoneMoreDragFraction === 0 ? Motion.state(this.environment.reduceMotion) : undefined).zIndex(2)
      }
      Column().width(0).height(0)
        .bindSheet(this.chatSearchShown && !this.startSearchInAgents, this.allChatsSheet(), {
          height:this.phone.compactFormHeight(), preferType:SheetType.BOTTOM, showClose:false, dragBar:false, backgroundColor:Colors.canvas,
          onWillDismiss:(dismiss:DismissSheetAction) => { this.chatSearchShown=false; dismiss.dismiss(); }
        })
    }.width('100%').height('100%').padding({top:this.phone.compactNavigationInset()}).clip(true)
      .backgroundColor(this.compactInsetSurface())
      .blur(this.liftedBlur())
      .accessibilityLevel(this.messageLift.current ? 'no-hide-descendants' : 'auto')
      .onAreaChange((_old:Area,now:Area) => {
        this.dockFilter.noteViewport(Number(now.height), Date.now(), this.environment.windowHeightPx);
        this.sampleDockHeight();
        if (this.phone.updateSize(now)) this.workstation.updateBreakpoint();
      })
      .parallelGesture(PanGesture({fingers:1,direction:PanDirection.Horizontal,distance:12}).tag('phone.shell.pan')
        .onActionStart((event:GestureEvent) => this.startShellPan(event))
        .onActionUpdate((event:GestureEvent) => this.phone.movePhonePan(this.drawerDrag ?
          drawerPanTravel(event.offsetX, this.phone.drawerWidth(), this.drawerWasOpen) : event.offsetX))
        .onActionEnd((event:GestureEvent) => this.finishShellPan(event))
        .onActionCancel(() => { this.drawerDrag = false; this.phone.endPhonePan(0,0); }))
      .onGestureRecognizerJudgeBegin((event: BaseGestureEvent, current: GestureRecognizer, peers: GestureRecognizer[]) =>
        this.phone.judgePhonePan(event, current, peers), true)
      .bindSheet(this.wide() && this.spacesShown, this.spacesSheetContentSystem(), { title: { title: tr('conversation_spaces') }, height: SheetSize.LARGE, showClose: true,
        onAppear: () => { this.spacesLayoutReady = true; this.measureSpaces(); }, onDisappear: () => { this.spacesLayoutReady = false; if (this.wide()) this.spacesShown = false; } })
    }
    ShellTransientSheets({
      sheets: this.sheets, model: this.model, detailModel: this.detailModel,
      look: this.look, environment: this.environment, sidebarDirectionTree: this.sidebarDirectionTree,
      placementFormFactor: this.placementFormFactor(),
      autoChats: (): void => this.autoChatsSheetContent(),
      onOpenOriginal: (star: StarredSnapshot): void => this.openStarredOriginal(star),
      onOpenChat: (row: ResourceRow, hit?: string): void => this.openPickedChat(row, hit),
      onOpenResource: (row: ResourceRow): void => { void this.openLinkedResource(row); },
      onOpenSpace: (kind: string): void => this.openSpace(kind),
      onOpenLink: (url: string): void => this.openReader(url),
      onConversationDeleted: (id: string): void => this.routes.onConversationDeleted(id)
    })
    ShellModalSheetsHost({
      model: this.model, placementFormFactor: this.placementFormFactor(),
      routes: this.routes, chatForward: this.chatForward, conversationGroupActions: this.conversationGroupActions,
      wide: this.wide(), compactHeight: this.phone.compactFormHeight(), unpaired: !this.model.profile.id,
      paletteOptions: this.sheets.modalOptions(this.wide(), (): void => { this.quickPaletteOpen = false; }),
      topicsShown: this.sheets.topicsSheetShown,
      topicsOptions: this.sheets.modalOptions(this.wide(), (): void => { this.sheets.topicsSheetShown = false; }),
      choosing: this.isForwardChoosing(),
      onCancelForward: (): void => { if (this.isForwardChoosing()) this.chatForward.cancelPicker(); },
      palette: (): void => this.quickPaletteSheet(), editor: (): void => this.groupEditorSheet(),
      topics: (): void => this.topicsSheetContent(), settings: (): void => this.phoneSettings(),
      permissions: (): void => this.directionPermissionsSheet(), screen: (): void => this.inChatScreenSheetSystem(),
      onCreateAgent: (row: ResourceRow): void => { void this.launch.prepareAgent(row); },
      onForwardNew: (): void => { if (this.chatForward.newFor(this.model)) void this.launch.prepareAgent(undefined, undefined, true); }
    })
    // A retiring sheet must not write back visibility or dismiss its replacement.
    ForEach([this.sheets.docScanGeneration], (generation: number) => {
      Column().width(0).height(0).bindSheet(this.sheets.docScanSheetOpen, this.docScannerSheet(generation), {
        height: SheetSize.LARGE,
        preferType: SheetType.BOTTOM,
        dragBar: false,
        showClose: true,
        backgroundColor: Colors.canvas,
        onDisappear: (): void => this.sheets.finishDocScan([], generation)
      })
    }, (generation: number) => String(generation))
    ExtensionConversationHostOverlay({ state: this.extensionConversation, model: this.detailModel, look: this.look })
    MarkdownRenderHost()
    Wave40SheetHost({
      model: this.model, look: this.look, homeTerminalOpen: this.sheets.homeTerminalSheetOpen, homeTerminalMachineId: this.sheets.homeTerminalMachineId,
      agentShareOwner: this.detailModel, agentShareOpen: this.sheets.agentSharingSheetOpen, agentShareRow: this.sheets.agentSharingRow,
      webPublishOpen: this.sheets.webPublishSheetOpen, isWide: this.wide(),
      onCloseHomeTerminal: () => { this.sheets.homeTerminalSheetOpen = false; }, onCloseAgentShare: () => { this.sheets.agentSharingSheetOpen = false; }, onCloseWebPublish: () => { this.sheets.webPublishSheetOpen = false; },
      onOpenSession: (row: ResourceRow) => { this.openPickedChat(row); }, onOpenAllTerminals: (machine?: ResourceRow) => { this.openTerminalsFor(machine); },
      onOpenLink: (address: string) => { this.openReader(address); }, onOpenAgentById: (machineId: string, sessionId: string) => { this.routes.routeOverview('session', machineId, sessionId); }
    })
    ShellOverlayHost({
      model: this.model, look: this.look, environment: this.environment, clipboardOffer: this.clipboardOffer,
      messageLift: this.messageLift, deviceState: this.deviceState, urgentCalls: this.urgentCalls, isWide: this.wide(),
      supportsInspector: this.activeFoldLayout.supportsInspector, compactNavInset: this.phone.compactNavigationInset(), toastBottomOffset: this.overlayToastBottom(),
      viewingActiveVoiceChat: isViewingActiveVoiceChat(this.deviceState, this.detailModel, this.phoneTop, this.wide()), shortcutHudOpen: this.shortcutHudOpen,
      hideHubCompatBanner: !!this.fullscreenComputer || (this.model.hubCompat === 'hubTooOld' && this.shownName === 'settings' && this.settingsPage === 'hub_update'),
      onClipboardSend: (): void => { void sendClipboardOffer(this.clipboardOffer, this.model); }, onClipboardInsert: (): void => { void insertClipboardOffer(this.clipboardOffer, (): ClientModel => this.detailModel); },
      onRestorePip: (row: ResourceRow) => { this.openComputer(row, false, computerScreenPip.dockedFromSession()); }, onReturnVoice: () => this.returnToActiveVoiceChat(),
      onReturnWeeklyReview: (reviewId: string, callId: string) => { this.sheets.openWeeklyReviewSheet(reviewId, callId, false); },
      onCloseShortcutHud: () => { this.shortcutHudOpen = false; }, onOpenHubUpdate: () => { this.openSettings('hub_update'); },
      consoleMainBadge: this.waitingPersonaCardsCount, consoleAgentsBadge: this.waitingAgentCount, onSelectConsoleTab: (tab: AgentConsoleTab) => this.selectAgentConsoleTab(tab),
      phoneChatsController: this.phoneChats, phoneChatsTaskHistory: this.sidebarTaskHistory, phoneChatsGroupActions: this.conversationGroupActions,
      phoneChatsActive: this.phoneChatsOn(), phoneChatsShowBar: this.phoneChatsBarOn(), phoneChatsShowHistory: this.phoneChatsOn() && (this.spacesShown || this.phone.drawerMounted),
      phoneChatsHistoryProgress: this.drawerFraction > 0 ? this.drawerFraction : (this.spacesShown ? 1 : 0), phoneChatsActiveChoiceId: this.phoneChats.activeTabId(this.model.section),
      phoneChatsSelectedKey: this.detailModel === this.model && this.detailModel.selected.kind === 'conversation' ? (this.detailModel.selected.session || this.detailModel.selected.id) : '',
      phoneChatsBottomRoomVp: this.phoneBottomBarRoom(), onPhoneChatsSelectTab: (card: PhoneBarCard) => this.openPhoneChatsTab(card),
      onPhoneChatsBeginDragFromBar: () => { if (!this.phoneChats.activeMoreShown) { this.phoneChats.activeMoreShown = true; this.syncPhoneChatsCatalog(); } },
      onPhoneChatsUnpinQuick: (card: PhoneBarCard) => { const wasActive = this.phoneChats.activeTabId(this.model.section) === card.id; if (this.phoneChats.unpinOutsideEdit(card.id, this.model, []) && wasActive) this.phoneChats.activeMoreShown = true; },
      onPhoneChatsOpenHistory: () => { this.drawerSearching = false; this.spacesShown = true; }, onPhoneChatsCloseHistory: () => { this.spacesShown = false; },
      onPhoneChatsOpenChat: (row: ResourceRow) => this.openPickedChat(row),
      onPhoneChatsOpenMain: () => { this.spacesShown = false; this.phoneChats.activeMoreShown = false; const r = this.model.mainId ? this.phoneChats.findConversationRow(this.model, { group: this.model.profile.id, machine: this.model.mainMachineId || '', session: this.model.mainId }) : undefined; if (r) this.phoneChats.noteConversationSelected(this.model, r); this.openSpace('persona'); },
      onPhoneChatsNewChat: () => { this.spacesShown = false; this.phoneChats.activeMoreShown = false; this.phoneChats.noteConversationSelected(this.model, null); void this.newConversation(); },
      onPhoneChatsOpenSettings: () => { this.phoneSettingsMachine = undefined; this.phoneSettingsQuery = ''; this.phoneSettingsTrail = []; this.phoneSettingsShown = true; },
      onPhoneChatsOpenAllChats: () => { this.spacesShown = false; this.sheets.autoChatsSheetShown = true; }, onPhoneChatsConfirmEdit: () => { this.phoneChats.confirmBarEdit(this.model, []); }
    })
    }.width('100%').height('100%').backgroundColor(Colors.canvas)
      .background(this.compactInsetSurface(), { ignoresLayoutSafeAreaEdges: this.compactInsetEdges() })
      .onKeyEvent((event: KeyEvent) => this.workstation.handleFoldKeyEvent(event))
      .bindSheet($$this.routes.readerShown, this.readerContent(), { title: { title: this.readerTitle }, height: Tokens.readerFull, width: Tokens.readerFull, preferType: SheetType.BOTTOM,
        detents: [Tokens.readerFull, Tokens.readerPartial], enableOutsideInteractive: true, showClose: true,
        onDisappear: (): void => { if (!this.routes.readerShown) this.routes.clearReader(); } })
  }
}
