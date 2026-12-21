import { compactWorkspaceMenu } from '../components/WorkspacePlacementTabs';
import { compactWorkspacePlacementID, ShellPlacements, showDirectionBadges } from '../core/ShellHosts';
import { PhoneBackgroundActivity } from '../components/PhoneBackgroundActivity';
import type { ShareHandoffEnvelope } from '../core/ShareExtensionFlow';
import { smoothstepLinearColors } from '../components/EdgeFade';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { PhoneChatForwardPicker, PhoneForwardNewTray } from '../components/PhoneChatForward';
import { PhoneMessageLiftHost } from '../components/PhoneMessageLift';
import { AssistantChatStateMark, AssistantChatTitle } from '../components/AssistantChatMarks';
import { isDirectionLeader } from '../core/ConversationPins';
import { assistantChatSource, assistantChatState, sidebarConversationLabel, sidebarConversationTitle, SidebarTaskHistory } from '../models/AssistantRecentChats';
import { canReorderRecentChat } from '../components/PhoneRecentChatMenu';
import { i18n, intl } from '@kit.LocalizationKit';
import { nativeMeetingServices, NativeMeetingServices } from '../platform/NativeMeetingServices';
import { AgentStartPicker } from '../components/AgentStartPicker';
import { AgentLaunchChoices, builtinLauncherTitle, providerStartModes, LaunchChoice, RecentAgentSetup, rememberAgentSetup, loadAgentSetups, recentLaunchDirectories } from '../models/AgentLaunchChoices';
import { WorktreeSheet } from '../components/WorktreeSheet';
import { completesPhonePeerPan, phonePlaceAtRoot, phonePanIntent, finishesPhonePan } from '../models/PhoneNavigation';
import { phoneWhenText } from '../core/PhoneDate';
import { PhoneMoreOverlay } from '../components/PhoneMoreOverlay';
import { computeMoreOverlayTranslateX, shouldYieldPhonePanToChild } from '../core/AssistantStripSwipe';
import { PhoneConversationSearch } from '../components/PhoneConversationSearch';
import { PhoneAllChats } from '../components/PhoneAllChats';
import { SessionSpaceTabs } from '../components/SessionSpaceTabs';
import { PhoneSessionHeading } from '../components/PhoneSessionHeading';
import { AgentReadingBar } from '../components/AgentReadingBar';
import { AgentReadingHeader } from '../models/AgentReadingHeader';
import { SessionSpace, SessionSpaceTab, sessionSpace, worktreeForSessionSpace } from '../models/SessionSpace';
import { HubDemoVideo } from '../components/HubDemoVideo';
import { PhoneFirstRun } from '../components/PhoneFirstRun';
import { PhonePairingForm } from '../components/PhonePairingForm';
import { PairingSshForm } from '../components/PairingSshForm';
import { PairingSsh } from '../models/PairingSsh';
import { phonePasswordLogin } from '../platform/PhonePasswordLogin';
import { MachineDirectory } from '../components/MachineDirectory';
import { PhoneIconButton, PhoneNavigationIcon, PhoneStyle } from '../design/PhoneStyle';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { phoneAppearancePage, phoneSettingsLink, pushPhoneSetting } from '../core/PhoneSettingsNavigation';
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
import { InboxSourcesNavigation } from '../models/InboxSources';
import { AllChatActions, ChatDirection, ConversationGroupActions } from '../models/AllChatActions';
import type { GroupActionSnapshot } from '../models/AllChatActions';
import { PhoneInboxSources } from '../components/PhoneInboxSources';
import { WorktreeChange, WorktreeActions } from '../models/WorktreeActions';
import { ProjectCatalog, ProjectWorktree, PersonaProject } from '../models/ProjectCatalog';
import { ProjectsPage } from '../components/ProjectsPage';
import { IconActions } from '../design/IconActions';
import { SystemThemeScope, ThemeScope } from '../design/ThemeScope';
import { util } from '@kit.ArkTS';
import { PhoneAgentSettingsPage } from '../components/PhoneAgentSettingsPage';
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
import { resolveInChatScreenMode } from '../core/SupervisionFleet';
import { DemoRepository } from '../models/DemoRepository';
import { isPairingAddress } from '../core/WireCompatibility';
import { scanBarcode, scanCore } from '@kit.ScanKit';
import { BusinessError } from '@kit.BasicServicesKit';
import { RemoteDocumentPage } from '../components/RemoteDocumentPage';
import { TodoWorkspacePage } from '../components/TodoWorkspacePage';
import { KnowledgeWorkspacePage } from '../components/KnowledgeWorkspacePage';
import { HealthWorkspacePage } from '../components/HealthWorkspacePage';
import { NavigationContext } from '../models/NavigationContext';
import { StarredMessagesSheet } from '../components/StarredMessagesSheet';
import { ChatExportSheet } from '../components/ChatExportSheet';
import { ArchivedConversationsSheet } from '../components/ArchivedConversationsSheet';
import type { StarredSnapshot } from '../core/StarredMessages';
import { starredStore } from '../models/StarredStore';
import { LinkReader } from '../components/LinkReader';
import { readerLink, readerHost } from '../platform/ReaderLink';
import { ConfigurationConstant } from '@kit.AbilityKit';
import { DevicePage } from '../components/DevicePage';
import { DeviceFeatures, deviceFeatures } from '../models/DeviceFeatures';
import { WeeklyReviewCallSheet } from '../components/WeeklyReviewCallSheet';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import { SessionTools } from '../components/SessionTools';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { sessionModeAvailable } from '../models/SessionModes';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { KeyboardAvoidMode, SymbolGlyphModifier, CapsuleSegmentButtonV2, SegmentButtonV2Items, ColorMetrics, LengthMetrics, uiMaterial, window, ThemeControl } from '@kit.ArkUI';
import { ClientModel, client, SideLandingTarget } from '../models/ClientModel';
import { pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { parseMemoryDreamSource } from '../core/MemoryDreaming';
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
import { mainConversationData } from '../core/DefaultConversation';
import { AssistantDetailPage } from '../components/AssistantDetailPage';
import { tr, trError } from '../design/Strings';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import { pickRelaySessionIndex, resolveFoldKeyboardShortcut, resolveFoldLayout, resolveFoldShortcut, widthClassFromBreakpoint } from '../core/FoldPosture';
import { CoverContinuityLedger, resolveFoldTargetKey, resolveHoverFlexLayout } from '../core/HoverFlexContinuity';
import type { HoverFlexLayout } from '../core/HoverFlexContinuity';
import type { FoldAdaptiveLayout, FoldPostureKind } from '../core/FoldPosture';
import {
  applyInspectorDragWidth, applyInspectorOpenForPosture, applyInspectorTabForPosture, canDetachCodePane,
  createDefaultWorkstationLayout, createWorkstationHydrationDirty, deserializeWorkstationLayout,
  hasAnyWorkstationDirty, isInspectorMaximizedForPosture, mergeWorkstationLayoutHydration,
  resolvePreferredInspectorWidth, resolvePreferredMasterWidth,
  serializeWorkstationLayout, solveThreePaneBudget, toggleCodeDetached, toggleInspectorMaximize,
  WORKSTATION_LAYOUT_STORAGE_KEY
} from '../core/WorkstationLayout';
import type { ThreePaneBudget, WorkstationHydrationDirty, WorkstationLayoutState } from '../core/WorkstationLayout';
import { planPostureTransition, reconcileHydrationPlan, TriFoldPostureStabilizer } from '../core/TriFoldCockpit';
import type { PostureTransitionPlan } from '../core/TriFoldCockpit';
import { availableWorkstationPanes, cycleWorkstationPane, resolveGlobalShortcut } from '../core/KeyboardShortcuts';
import type { WorkstationPaneId } from '../core/KeyboardShortcuts';
import { formatCrossPaneComposerSnippet, formatCrossPaneDropChipLabel, mergeDroppedTextIntoDraft } from '../core/DragDropPayload';
import type { CrossPaneDropPayload } from '../core/DragDropPayload';
import { canPublishMainSelection, OverflowToastTracker } from '../core/DetachedWindowSync';
import { FoldInspectorPanel } from '../components/FoldInspectorPanel';
import { ShellOverlayHost } from '../components/ShellOverlayHost';
import { ShellHoverDeck } from '../components/ShellHoverDeck';
import {
  compactHeaderUsesCanvas, computePhoneBottomBarRoomVp, computeToastBottomOffsetVp,
  hasAnyShellOverlayOpen, hasCompetingShellModalOverlay, isAdminSettingsPage, isCompactPairingSheet,
  isPhoneHeaderVisible, isPhoneLargeTitle, isPhonePeerMode, isRailMode, isTriFoldPostureKind, isWideShell,
  resolveCompactPeerIndex, resolvePeerIndex, resolveSettingsFamily, resolveSettingsLabelKey,
  resolveSheetTitleKey, shouldShowFoldInspector, shouldShowNarrowSidebarFullscreen, topScrimUsesCanvas, usesCustomSheetHeader
} from '../core/ShellRouteState'; import type { ShellOverlayFlags } from '../core/ShellRouteState';
import { filterSidebarConversationRows } from '../core/SidebarNavigation'; import { isSidebarDerivedNavEnabled, subscribeSidebarDerivedNav, resolveSettingsRouteTarget } from '../core/LabsSettings';
import { QuickCommandEntry } from '../core/QuickCommandPalette';
import { QuickCommandSheet } from '../components/QuickCommandSheet';
import { TokenUsageSheet } from '../components/TokenUsageSheet';
import { OverviewPage } from '../components/OverviewPage';
import { ResourcesPage } from '../components/ResourcesPage';
import { StandingAuthSheet } from '../components/StandingAuthSheet';
import { AssistantSearchSheet } from '../components/AssistantSearchSheet';
import { AutoConversationsSheet } from '../components/AutoConversationsSheet';
import { SpacesSheet } from '../components/SpacesSheet';
import { DirectionsSheet } from '../components/DirectionsSheet';
import { NewConversationGroupItem, SidebarConversationGroups, SidebarGroupList } from '../components/SidebarConversationGroups';
import { ConversationGroupEditorSheet } from '../components/ConversationGroupEditorSheet';
import { SidebarConversationLabel, SidebarDirectionEntry } from '../components/SidebarDirectionEntry';
import { DirectionTreeModel } from '../models/DirectionTreeModel';
import { PushInterceptsSheet } from '../components/PushInterceptsSheet';
import { AssistantNotificationsStore, assistantNotificationsStore } from '../models/AssistantNotificationsStore';
import type { InboxWorkspaceTab } from '../core/InboxHistoryTab';
import { parseInboxHistoryRoute } from '../core/InboxHistoryTab';
import { OwnerApprovalSheet } from '../components/OwnerApprovalSheet';
import { StorageUsageSheet } from '../components/StorageUsageSheet';
import { NativeLiveView, nativeLiveView } from '../platform/NativeLiveView';
import { NativeDesktopStatusBar, nativeDesktopStatusBar } from '../platform/NativeDesktopStatusBar';
import { NativeFloatWindow, nativeFloatWindow } from '../platform/NativeFloatWindow';
import { canShowPopOutControls } from '../core/MultiWindowState';
import { clipboardOfferWatcher, NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import type { DocumentScanRequest, InteractiveDocumentScannerHandler } from '../platform/NativeVisionTools';
import { documentScanBridge } from '../platform/NativeVisionTools';
import { ConversationTopicsSection } from '../components/ConversationTopicsSection';
import { conversationTopicsStore } from '../models/ConversationTopicsStore';
import type { ConversationHeaderLayout } from '../core/ConversationPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { toastCenter } from '../models/ToastCenter';
import { SessionReviewMenuState } from '../models/SessionReviewMenuState';
import { ChatActionEntry, TitleSessionActionsMenu } from '../components/SessionReviewMenu';
import { ConversationHeaderShortcuts, guardConversationLayoutActions, overflowConversationActions, pinnedConversationActions } from '../components/ConversationHeaderShortcuts';
import { isHubStateKey } from '../core/StorageOwnership';
import { isHubPageHidden, parseHiddenHubPages } from '../core/HubModules';
import { harmonySpaceForPageKey, isCanonicalPageHidden } from '../core/SidebarNavigation';
import { ASSISTANT_NEW_SEGMENT_FEATURE, canStartNewSegment } from '../core/AssistantModelSwitchLogic';
import type {
  AgentLaunchDiscardSnapshot,
  AgentStartBlocker,
  NewAgentLauncherMeta,
  RecentSessionFolderCandidate
} from '../core/NewAgentStart';
import { AgentReconnectRetryCoordinator, canDiscardFailedAgentLaunch, classifyAgentLaunchFailure, hasUnsentFailedLaunchContent, matchesDiscardSnapshot, newAgentPermissionDetailKey,
  normalizeDirectoryInput,
  normalizeSubmittedDirectory,
  resolveAgentStartBlocker,
  resolveDefaultAgentFolder,
  resolveNewAgentPermissionModes,
  sentNewAgentPermissionMode,
  supportsFirstMessageAttachments,
  usableProjectFolder,
  validAbsoluteFolder
} from '../core/NewAgentStart';
import { NewAgentAttachments } from '../models/NewAgentAttachments';
import type { StagedAgentFile, StagedAgentPhoto } from '../models/NewAgentAttachments';
import { NavigationOrderSheet } from '../components/NavigationOrderSheet';
import { TerminalsSheet } from '../components/TerminalsSheet';
import { DemoModeStrip, LookSheetScope, Wave40SheetHost, buildWave40ChatActions } from '../components/RemovalActions';
import { isPhoneConnectorSettingsLink } from '../core/ExtensionLinks';
import { supportsHomeTerminal, supportsTerminalsDirectory } from '../core/HomeTerminal';
import { isDeletedConversation } from '../core/RemovalRules';
import { agentWorktreeBranch, agentWorktreeNameHint, worktreeErrorKey } from '../core/AgentWorktree';
import { sessionDisplayTitle } from '../core/SessionNaming';
import { formatSharedDraftText, parseXiaoYiUri } from '../core/XiaoYiRoutes';
import { assistantCardResource } from '../models/AssistantCardLinks';
import { MarkdownRenderHost } from '../components/MarkdownRenderHost';
import {
  IndexActiveRecordingBanner,
  IndexDetachedCodePane,
  IndexDocScannerModal,
  IndexInChatScreenPanel,
  IndexManagerChoiceRow,
  IndexPhoneMachineDirectoryHost,
  indexSpaceColor,
  indexSpaceSymbol,
  indexSpaceTitle
} from './IndexSheetHosts';
import type { IndexPairingHost } from './IndexRouteHelpers';
import {
  bindIndexDeviceAndUrgentCalls,
  classifyIndexPairFailure,
  dispatchPendingContinuation,
  dispatchXiaoYiRoute,
  executeIndexBlockerAction,
  handleIndexAgentConnectivityChanged,
  indexPermissionChoiceTitle,
  resolveIndexShortcutKeyName,
  resolveStarredRowForOpen,
  runForkCurrentChat,
  runIndexApplyShareHandoff,
  runIndexChoosePairingPhoto,
  runIndexConfirmScannedPairing,
  runIndexConnectPairing,
  runIndexExtensionNavigate,
  runIndexPasswordConnect,
  runInterruptSessionFromWorkbench
} from './IndexRouteHelpers';

const forwardRestingDetent = '56.875%';

@Entry
@ComponentV2
struct Index {
  @Local model: ClientModel = client;
  @Local look: DeviceLook = deviceLook;
  @Local private sessionReviewMenu: SessionReviewMenuState = new SessionReviewMenuState();
  @Local private settingsV2Store: SettingsV2StateStore = settingsV2StateStore;
  @Local detailModel: ClientModel = client;
  @Local chatReady: boolean = true;
  @Local detailRoute: string = '';
  @Local detailSelection: string = '';
  private detailOwner: ClientModel | undefined;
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
  @Local extensionTitle: string = '';
  @Local private extensionConversation: ExtensionConversationState = new ExtensionConversationState({ supportsSheet: (): boolean => true, isWide: (): boolean => this.wide(), canPresent: (origin: ExtensionConversationOrigin): boolean => this.shownName === 'extension' && this.detailModel.profile.id === origin.profileId && this.detailModel.profile.manager === origin.managerId && this.applicationAllowed(this.shownParam), resolveContext: () => ({ title: this.extensionTitle || undefined }) });
  @Local todoTitle: string = '';
  @Local todoCreateRevision: number = 0;
  @Local extensionRefreshRevision: number = 0;
  @Local messageLift: PhoneMessageLiftHost = new PhoneMessageLiftHost();
  @Local chatForward: PhoneChatForward = new PhoneChatForward();
  @Local applications: ExtensionNavigation = new ExtensionNavigation();
  @Local shownName: string = '';
  @Local phonePath: string[] = [];
  @Local phoneParam: string = '';
  @Local shownParam: string = '';
  @Local chatMenuActions: ChatActionEntry[] = [];
  @Local chatTitleMenuVisible: boolean = false;
  @Local activityRow: ResourceRow | undefined = undefined;
  @Local activityVisible: boolean = false;
  @Local chatBodyMenuVisible: boolean = false;
  @Local chatMenuRevision: number = 0;
  @Local askSideRequest: number = 0;
  @Local assistantModelRequest: number = 0;
  @Local importantTurnsRequest: number = 0;
  @Local private phoneHeaderHeight: number = 0;
  private routeRevision: number = 0;
  @Local stack: NavPathStack = new NavPathStack();
  @Local breakpoint: WidthBreakpoint = WidthBreakpoint.WIDTH_SM;
  @Local collapsed: boolean = false;
  @Local foldInspectorOpen: boolean = false;
  @Local foldInspectorUserToggled: boolean = false;
  @Local foldWorkbenchTab: number = 0;
  @Local foldWorkbenchTabSignal: number = 0;
  @Local quickPaletteOpen: boolean = false;
  @Local shortcutHudOpen: boolean = false;
  @Local workstationLayout: WorkstationLayoutState = createDefaultWorkstationLayout();
  @Local focusedPane: WorkstationPaneId = 'chat';
  @Local paneFocusRingVisible: boolean = false;
  @Local listKeyboardCommand: string = '';
  @Local listKeyboardSeq: number = 0;
  @Local hoverDecisions: AgentDecisionQueue = new AgentDecisionQueue();
  @Local detachedCodeTab: number = 0;
  @Local detachedCodeWorkspace: SessionWorkspace | undefined = undefined;
  private pendingDropTargetKey: string = '';
  private pendingDropSnippet: string = '';
  private pendingDropNotice: string = '';
  @Local tokenUsageOpen: boolean = false;
  @Local private activeRecordings: ActiveRecordingsStore = activeRecordingsStore;
  @Local private inChatScreenRow: ResourceRow | undefined = undefined;
  @Local private inChatScreenSession: ResourceRow | undefined = undefined;
  @Local private inChatScreenOpen: boolean = false;
  @Local private workbenchInterruptKey: string = '';
  @Local private foldInspectorCollapsedRail: boolean = false;
  @Local private committedFoldLayout: FoldAdaptiveLayout | null = null;
  @Local private committedBpWide: boolean = false;
  private workstationHydrated: boolean = false;
  private workstationHydrating: boolean = false;
  private workstationDirty: WorkstationHydrationDirty = createWorkstationHydrationDirty();
  private lastFoldPosture: FoldPostureKind | '' = '';
  private coverContinuity: CoverContinuityLedger = new CoverContinuityLedger();
  private lastCommittedWide: boolean = false;
  private postureStabilizer: TriFoldPostureStabilizer = new TriFoldPostureStabilizer({
    setTimeout: (fn: () => void, delayMs: number): number => setTimeout(fn, delayMs),
    clearTimeout: (handle: number): void => { clearTimeout(handle); },
    now: (): number => Date.now()
  });
  @Local foldWindowWidthVp: number = 0;
  @Local foldWindowHeightVp: number = 0;
  @Local drawerSearch: string = '';
  @Local drawerSearching: boolean = false;
  @Local projectSearching: boolean = false;
  @Local agentSearching: boolean = false;
  @Local peerDrag: number = 0;
  @Local recentExpanded: boolean = true;
  @Local chatSearchShown: boolean = false;
  @Local startSearchInAgents: boolean = false;
  @Local drawerAgentsExpanded: boolean = false;
  @Local pendingSearchHit: string = '';
  private pendingSearchTarget: string = '';
  @Local drawerFraction: number = 0;
  @Local drawerMounted: boolean = false;
  @Local phoneWidth: number = 0;
  private phoneHeight: number = 0;
  private gestureKind: string = '';
  private gestureScope: string = '';
  private gesturePlace: number = -1;
  private drawerFrom: number = 0;
  private drawerAnimation: number = 0;
  private drawerVelocity: number = 0;
  private drawerTapBlockedUntil: number = 0;
  @Local query: string = '';
  @Local filter: number = 0;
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
  private rowVisibility: Map<string, number> = new Map();
  @Local readerAddress: string = '';
  @Local readerTitle: string = '';
  @Local readerShown: boolean = false;
  @Local sheetKind: string = '';
  @Local showSheet: boolean = false;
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
  @Local private docScanSheetOpen: boolean = false;
  @Local private docScanMaxPages: number = 5;
  @Local private docScanType: 'doc' | 'sheet' = 'doc';
  @Local private docScanGeneration: number = 0;
  private docScanResolve: ((uris: string[]) => void) | undefined = undefined;
  private docScanHandler: InteractiveDocumentScannerHandler | undefined = undefined;
  @Local editingPairSsh: boolean = false;
  private pairingRevision: number = 0;
  @Local scanning: boolean = false;
  private scanRevision: number = 0;
  @Local confirmingScan: boolean = false;
  @Local resourceKind: string = 'todo';
  @Local newTask: string = '';
  @Local agentTabName: string = '';
  @Local creatingAgent: boolean = false;
  @Local agentModel: ClientModel = client;
  @Local agentTodo: ResourceRow | undefined = undefined;
  private agentFormRevision: number = 0;
  @Local launcher: string = '';
  @Local directory: string = '';
  @Local settingsPage: string = '';
  @Local inboxSourcesNav:InboxSourcesNavigation=new InboxSourcesNavigation();
  @Local directionPermissionRoutes:AllChatActions=new AllChatActions();
  @Local conversationGroupActions: ConversationGroupActions = new ConversationGroupActions();
  @Local directionPermissionsVisible:boolean=false;
  @Local private starredSheetShown: boolean = false;
  @Local private exportSheetShown: boolean = false;
  @Local private archivedSheetShown: boolean = false;
  @Local private standingAuthSheetShown: boolean = false;
  @Local private fullSearchSheetShown: boolean = false;
  @Local private autoChatsSheetShown: boolean = false;
  @Local private spacesSheetShown: boolean = false;
  @Local private spacesSheetCanStepBack: boolean = false;
  @Local private spacesSheetBackRevision: number = 0;
  @Local private directionsSheetShown: boolean = false;
  @Local private directionsSheetCanStepBack: boolean = false;
  @Local private directionsSheetBackRevision: number = 0;
  @Local private dismissSearchRevision: number = 0;
  @Local private inboxTabRequest: InboxWorkspaceTab = 'inbox';
  @Local private inboxTabRequestSeq: number = 0;
  @Local private inboxHistoryFocusId: string = '';
  @Local private inboxActiveTab: InboxWorkspaceTab = 'inbox';
  @Local private notificationsStore: AssistantNotificationsStore = assistantNotificationsStore;
  @Local private deviceState: DeviceFeatures = deviceFeatures;
  @Local private urgentCalls: UrgentCallCenter = urgentCallCenter;
  @Local private weeklyReviewSheetShown: boolean = false;
  @Local private weeklyReviewTargetId: string = '';
  @Local private weeklyReviewCallId: string = '';
  @Local private weeklyReviewAutoWalk: boolean = false;
  @Local private pushInterceptsSheetShown: boolean = false;
  @Local private ownerApprovalSheetShown: boolean = false;
  @Local private computerAutoUnlock: boolean = false;
  @Local private computerFromSession: ResourceRow | undefined = undefined;
  @Local private storageUsageSheetShown: boolean = false;
  @Local private storageUsageRow: ResourceRow | undefined = undefined;
  @Local private terminalsSheetOpen: boolean = false;
  @Local private terminalsMachine: ResourceRow = new ResourceRow();
  @Local private homeTerminalSheetOpen: boolean = false;
  @Local private homeTerminalMachineId: string = '';
  @Local private agentSharingSheetOpen: boolean = false;
  @Local private agentSharingRow: ResourceRow | undefined = undefined;
  @Local private webPublishSheetOpen: boolean = false;
  @Local private speechSetupSheetOpen: boolean = false;
  @Local private startInNewWorktree: boolean = false;
  @Local private startWorktreeBranch: string = '';
  @Local private topicsSheetShown: boolean = false;
  @Local private topicsConversationId: string = '';
  @Local private closeSpaceSheetOpen: boolean = false;
  @Local private closeSpaceDismissRevision: number = 0;
  @Local private forkSessionTarget: string = '';
  @Local private navigationOrderSheetShown: boolean = false; @Local private phoneMoreShown: boolean = false; @Local private phoneMoreDragFraction: number = 0; @Local private narrowFullscreen: boolean = false;
  private directionPermissionsTarget:string='';
  private pairingSettingsOwner:string='';
  @Local activeChild: string = '';
  @Local fullscreenComputer: string = '';
  @Local computerOrientation: window.Orientation = window.Orientation.AUTO_ROTATION_RESTRICTED;
  @Local computerReturnOrientation: window.Orientation | undefined = undefined;
  private computerExitTimer: number = -1;
  @Local tool: number = 0;
  private titleMaterial: uiMaterial.Material = uiMaterial.isImmersiveMaterialSupported() ? new uiMaterial.ImmersiveMaterial({ style: uiMaterial.ImmersiveStyle.THIN }) : uiMaterial.Material.empty;
  @Local projectRootRevision: number = 0;
  @Local projectCatalog: ProjectCatalog = new ProjectCatalog();
  @Local agentWorktree: ProjectWorktree | undefined = undefined;
  @Local pickedAgentTree: string = '';
  @Local agentLauncherOptions: string[] = [];
  @Local agentLauncherLabels: string[] = [];
  @Local launchChoices: AgentLaunchChoices = new AgentLaunchChoices();
  @Local agentPanel: string = '';
  @Local agentMachineKey: string = '';
  @Local switchingAgentMachine: boolean = false;
  @Local agentModelId: string = '';
  @Local agentEffort: string = '';
  @Local defaultLauncherName: string = '';
  @Local agentUsesModelSettings: boolean = false;
  @Local agentConfiguredModel: string = '';
  @Local launcherData: Record<string,Object>[] = [];
  @Local blockedLaunchers: LaunchChoice[] = [];
  @Local launchListReady: boolean = false;
  @Local private loadingLaunchers: boolean = false;
  @Local recentSetups: RecentAgentSetup[] = [];
  @Local recentAgentDirectories: LaunchChoice[] = [];
  private agentFormScroll: Scroller = new Scroller();
  private focusedAgentField: string = '';
  private agentFocusScrollOrigin: number = -1;
  private agentFocusLayoutRequest: number = 0;
  @Local agentErrorHeight: number = 0;
  @Local startFailure: string = ''; @Local startFailureUncertain: boolean = false; @Local startFailureDesktopSetup: boolean = false; @Local startFailureDefinitive: boolean = false;
  @Local startWorktree: WorktreeActions = new WorktreeActions();
  private startTreeSource: ProjectWorktree | undefined;
  private machineIntent: number = 0;
  @Local agentPresets: Record<string,Object>[] = [];
  @Local agentTierProfile: string = '';
  @Local agentPreset: string = '';
  @Local agentPermissionMode: string = '';
  @Local newAgentAttachments: NewAgentAttachments = new NewAgentAttachments();
  @Local agentWaitingForReconnect: boolean = false;
  private agentReconnectRetry: AgentReconnectRetryCoordinator = new AgentReconnectRetryCoordinator();
  @Local machineDefaultLabel: string = '';
  private launcherRevision: number = 0;
  @Local agentWorkspace: AgentWorkspace = new AgentWorkspace(undefined,'repo');
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Local liveView: NativeLiveView = nativeLiveView;
  @Local floatWindow: NativeFloatWindow = nativeFloatWindow;
  @Local desktopStatusBar: NativeDesktopStatusBar = nativeDesktopStatusBar;
  @Local spacesShown: boolean = false;
  @Local assistantMenuScope: string = '';
  private assistantMenuEpoch: number = 0;
  @Local assistantMenuNow: number = Date.now();
  private assistantStatusTimer: number = -1;
  @Local phoneSettingsShown: boolean = false;
  @Local phoneSettingsTrail: string[] = [];
  @Computed get phoneSettingsPage(): string { return this.phoneSettingsTrail[this.phoneSettingsTrail.length - 1] || ''; }
  @Local phoneSettingsQuery: string = '';
  private phoneSettingsDepth: number = -1;
  private phoneSettingsOwner: string = '';
  private phoneSettingsReturnRoute: string = 'settings';
  @Local phoneSettingsMachine: ResourceRow | undefined = undefined;
  @Local spacesInset: number = 0;
  private spacesLayoutReady: boolean = false;
  @Local inlineStopIdentity: string = '';
  private defaultMainAttempt: string = '';
  private navigationRestoredScope: string = '';
  private navigationIntent: number = 0;
  private mainReadWaiters: (() => void)[] = [];
  private defaultMainPending: boolean = false;
  private creatingConversations: Map<string, number> = new Map();
  private paths: Map<string, NavPathStack> = new Map();
  private previousPrimary: number = 0;
  private activeScope: string = '';
  private restoring: number = 0;
  private peer(): number { return resolvePeerIndex(this.model.section); }
  private headerHeight(): number { return Tokens.header; }
  @Local pendingInboxHandoff: string = '';
  @Local mainRowVisible: number = 0;
  private mainDestination(name: string, param: Object): boolean {
    if (name !== 'conversation') return false;
    const row = this.routeRow(param);
    return name === 'conversation' && Wire.bool(row.data(), 'navigation_root') && row.id === this.model.mainId && (!row.group || row.group === this.model.profile.id) &&
      (!row.manager || row.manager === this.model.profile.manager) && (!this.model.mainMachineId || row.machine === this.model.mainMachineId);
  }
  private hideChatTitle(name: string, param: Object): boolean {
    if (name !== 'session' && name !== 'conversation') return false;
    if (!Wire.bool(this.routeRow(param).data(), 'navigation_root')) return false;
    if (name === 'session') return this.hideAgentTitle();
    const row = this.routeRow(param), epoch = this.visibilityEpoch;
    const visible = row.id === this.model.mainId && row.machine === this.model.mainMachineId ? this.mainRowVisible : this.rowVisibility.get(this.model.scope() + this.model.target(row)) || 0;
    return name === 'conversation' && this.detailModel === this.model && this.peer() === 0 && this.wide() && !this.rail() &&
      this.model.target() === this.model.target(row) && visible >= 0.99;
  }
  @Builder peerTitle(_main: boolean = false) {
    Row({ space: this.activeFoldLayout.supportsInspector ? 0 : Tokens.gap }) {
      CapsuleSegmentButtonV2({ items: new SegmentButtonV2Items([
        { symbol: Symbols.persona, accessibilityText: tr('persona') },
        { symbol: Symbols.agents, accessibilityText: tr('agents') }]),
        selectedIndex: this.peer(), $selectedIndex: (index: number) => this.selectPeer(index),
        itemSelectedBackgroundColor: ColorMetrics.resourceColor(Colors.action),
        itemSymbolFontColor: ColorMetrics.resourceColor(Colors.secondary),
        itemSelectedSymbolFontColor: ColorMetrics.resourceColor(Colors.onAction),
        itemSymbolFontSize: LengthMetrics.vp(18),
        buttonBackgroundColor: ColorMetrics.resourceColor(Colors.control),
        itemMinHeight: LengthMetrics.vp(38), buttonMinHeight: LengthMetrics.vp(38) })
        .width(84)
        .flexShrink(0)
        .id('shell.peer')
      if (!this.activeFoldLayout.supportsInspector) {
        Blank().layoutWeight(1)
      }
      this.shellMenu()
    }.width('100%').constraintSize({ minHeight: this.headerHeight() })
      .justifyContent(this.activeFoldLayout.supportsInspector ? FlexAlign.SpaceBetween : FlexAlign.Start)
      .padding({ left: this.activeFoldLayout.supportsInspector ? Tokens.spaceS : Tokens.page }).alignItems(VerticalAlign.Center)
  }
  private projectPlace(): boolean {
    return this.model.section === 4;
  }
  @Local meetingServices:NativeMeetingServices=nativeMeetingServices;
  @Monitor('meetingServices.pendingOpen','model.ready')
  meetingReminderRequested():void { this.consumeMeetingReminder(); }
  private consumeMeetingReminder():void {
    if (!this.meetingServices.pendingOpen || !this.model.ready || !this.model.profile.id || this.navigationRestoredScope!==this.model.scope()) return;
    this.meetingServices.pendingOpen=false; this.spacesShown=false;
    if (this.stack.getAllPathName().slice(-1)[0]!=='recordings') this.pushPlace('recordings','');
  }
  @Monitor('model.projectsRequested', 'model.ready')
  projectLaunchChanged(): void { this.consumeProjectLaunch(); }
  private consumeProjectLaunch(): void {
    if (!this.model.projectsRequested || !this.model.ready || !this.model.profile.id || this.navigationRestoredScope !== this.model.scope()) return;
    this.model.projectsRequested = false; this.projectRootRevision++;
    this.navigationIntent++; this.spacesShown = false;
    if (this.model.section !== 4) this.changeSection(4);
    this.stack.clear(); this.savePath(); this.projectCatalog.refresh(this.model);
  }
  private openProjects(): void {
    this.navigationIntent++; this.spacesShown = false;
    if (!this.projectPlace()) this.changeSection(4);
    else { this.stack.clear(); this.savePath(); }
    this.projectCatalog.refresh(this.model);
  }
  private pushPlace(name: string, key: string): void {
    this.stack.pushPath({ name: name, param: key }); this.savePath();
  }
  private browsePeer(index: number): void {
    if (index !== 0 && index !== 1) return;
    this.spacesShown = false; this.phoneMoreShown = false; this.phoneMoreDragFraction = 0;
    if (this.model.section !== index) this.changeSection(index);
    if (index === 1) this.ensureAgentWorkspace();
    else if (!this.stack.size()) this.openMain();
  }

  private mergedPhone():boolean { return !this.wide() && this.look.phoneNavigation === 'merged'; }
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
      PhoneSessionHeading({ model: this.detailModel, space: this.phoneSessionSpace, heading: this.phonePageName(), slim: true,
        expand: () => this.agentReadingHeader.reveal(this.readingHeaderOwner) }).layoutWeight(1)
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
  private syncPhonePath():void {
    this.phonePath = this.stack.getAllPathName().slice();
    const param: Object = this.phonePath.length ? this.stack.getParamByIndex(this.phonePath.length-1) as Object : '';
    this.phoneParam = typeof param === 'string' ? param : '';
  }
  @Computed get phoneTop():string { return this.phonePath[this.phonePath.length-1] || ''; }
  @Computed get phoneAtRoot():boolean {
    if (this.phoneTop === 'resources' && this.phoneParam === 'health' && !this.wide()) return false;
    const isRootChat = this.phonePath.length === 1 && (this.phoneTop === 'session' || this.phoneTop === 'conversation') &&
      Wire.bool(this.routeRow(this.phoneParam).data(),'navigation_root');
    if (this.mergedPhone() && this.model.section === 1 && this.phoneTop === 'session' && isRootChat) return true;
    return phonePlaceAtRoot(this.model.section,this.phonePath,this.phoneTop === 'conversation' && isRootChat);
  }
  private phonePeer(): boolean {
    return isPhonePeerMode(this.mergedPhone(), this.phoneAtRoot, this.model.section);
  }
  private compactPeerIndex(): number { return resolveCompactPeerIndex(this.model.section); }
  private showAllChats(agents:boolean): void {
    this.startSearchInAgents = agents; this.drawerSearching = false;
    if (agents) this.spacesShown = false;
    this.chatSearchShown = true;
  }
  private hitIdentity(row:ResourceRow):string {
    return JSON.stringify([this.model.scope(),row.group || this.model.profile.id,row.manager || this.model.profile.manager,row.kind,row.machine,row.id]);
  }
  private searchHitFor(param:Object):string {
    return this.pendingSearchHit && this.pendingSearchTarget === this.hitIdentity(this.routeRow(param)) ? this.pendingSearchHit : '';
  }
  private decisionToolFor(param: Object): string | undefined {
    const data = this.routeRow(param).data();
    return typeof data['navigation_decision_tool'] === 'string' ? Wire.text(data,'navigation_decision_tool') : undefined;
  }
  private openPickedChat(row:ResourceRow,hit:string = ''): void {
    this.pendingSearchHit = hit; this.pendingSearchTarget = hit ? this.hitIdentity(row) : '';

    this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; this.spacesShown = false; this.drawerSearching = false; this.chatSearchShown = false;
    this.fullSearchSheetShown = false; this.autoChatsSheetShown = false; this.standingAuthSheetShown = false; this.archivedSheetShown = false;
    this.spacesSheetShown = false; this.directionsSheetShown = false; this.pushInterceptsSheetShown = false;
    const section = row.kind === 'session' ? 1 : 0;
    if (this.model.section !== section) this.changeSection(section);
    this.stack.clear();
    this.openRow(row, true);
  }
  private openActivity(): void {
    const row = this.model.mainActivityRow();
    if (!row) return;
    this.activityRow = row;
    this.activityVisible = true;
  }
  @Builder backgroundActivitySheet() { SystemThemeScope() {
    if (this.activityRow) {
      PhoneBackgroundActivity({ model: this.model, placementFormFactor: this.placementFormFactor(), row: this.activityRow,
        onClose: () => { this.activityVisible = false; },
        onOpen: (row: ResourceRow) => {
          if (row.kind === 'session' && this.model.section !== 0) this.changeSection(0);
          this.openLinkedResource(row);
        },
        onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager),
        onCreateAgent: (row: ResourceRow) => { this.activityVisible = false; this.prepareAgent(row); } })
    }
  } }
  @Builder allChatsSheet() { SystemThemeScope() {
    PhoneAllChats({ model: this.model, history: this.sidebarTaskHistory, showDirectionBadges: this.showDirectionBadges,
      keyboardCommand: this.chatSearchShown && !this.startSearchInAgents ? this.listKeyboardCommand : '',
      keyboardSeq: this.chatSearchShown && !this.startSearchInAgents ? this.listKeyboardSeq : 0,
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
        MenuItem({content:tr('inbox_history_link_label')}).onClick(() => { this.openInboxHistory(); }).id('shell.menu.notifications')
        MenuItem({content:tr('weekly_review_title')}).onClick(() => { this.openWeeklyReviewSheet(); }).id('shell.menu.weekly_review')
        if (action) NewConversationGroupItem({ actions: this.conversationGroupActions, action,
          current: (): boolean => this.sidebarMounted && this.compactPeerIndex() === index })
        MenuItem({content:tr('new_chat')}).onClick(() => this.newConversation())
        if (this.model.eligibleLaunchComputers().length > 1) {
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
        if (this.model.mainActivityRow()) {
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
        MenuItem({content:tr('search_sessions')}).onClick(() => this.showAllChats(true))
      }
      MenuItem({content:tr('projects')}).selected(this.model.section === 4).selectIcon(true)
        .onClick(() => this.openProjects()).id('shell.menu.projects')
    }
  }
  private peerSegmentFontSize(): number { return this.environment.isCompactSlab ? 14.5 : 15.5; }
  @Builder placeButton(label:string,index:number,identity:string,action:() => void) {
    if (index === this.compactPeerIndex()) {
      Button(tr(label),{type:ButtonType.Capsule}).width(this.peerSegmentWidth()).constraintSize({minHeight:this.peerSegmentHeight()}).padding({left:6,right:6})
        .fontSize(this.peerSegmentFontSize())
        .minFontScale(Tokens.typeMinScale('buttonPrimary'))
        .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
        .fontWeight(600)
        .labelStyle({maxLines:1,minFontSize:11.5,maxFontSize:this.peerSegmentFontSize(),overflow:TextOverflow.Ellipsis})
        .fontColor(Colors.ink).backgroundColor(Color.Transparent).responseRegion({x:0,y:-4,width:'100%',height:this.peerSegmentHeight()+8})
        .accessibilitySelected(true).accessibilityDescription(index===1 && this.waitingAgentCount ? tr('needs_you')+' '+this.waitingAgentCount : '')
        .bindMenu(this.selectedPeerMenu(index, this.conversationGroupActions.actionSnapshot())).id(identity)
    } else {
      Button(tr(label),{type:ButtonType.Capsule}).width(this.peerSegmentWidth()).constraintSize({minHeight:this.peerSegmentHeight()}).padding({left:6,right:6})
        .fontSize(this.peerSegmentFontSize())
        .minFontScale(Tokens.typeMinScale('buttonPrimary'))
        .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
        .fontWeight(FontWeight.Normal)
        .labelStyle({maxLines:1,minFontSize:11.5,maxFontSize:this.peerSegmentFontSize(),overflow:TextOverflow.Ellipsis})
        .fontColor(Colors.secondary).backgroundColor(Color.Transparent).responseRegion({x:0,y:-4,width:'100%',height:this.peerSegmentHeight()+8})
        .accessibilitySelected(false).accessibilityDescription(index===1 && this.waitingAgentCount ? tr('needs_you')+' '+this.waitingAgentCount : '')
        .onClick(action).id(identity)
    }
  }
  private peerActionSize(): number {
    return this.environment.isCompactSlab
      ? PhoneStyle.formSize(38, 44, this.environment.fontScale)
      : PhoneStyle.formSize(Tokens.controlBar, 57.7, this.environment.fontScale);
  }
  private compactChromeGap(): number { return this.environment.isCompactSlab ? 4 : 6; }
  private compactBarHorizontalPadding(): number { return this.environment.isCompactSlab ? 10 : 16; }
  private sessionActionSize(): number { return PhoneStyle.formSize(44,57.7,this.environment.fontScale); }
  private peerSegmentHeight(): number { return PhoneStyle.formSize(39.7,47.3,this.environment.fontScale); }
  private hasCompactTopicsBadge(): boolean {
    if (this.detailModel.selected.kind !== 'conversation') return false;
    const convId = this.detailModel.selected.session || this.detailModel.selected.id;
    if (!convId) return false;
    if (!(this.phonePeer() && this.compactPeerIndex() === 0 || this.phoneTop === 'conversation')) return false;
    const groupId = this.detailModel.profile.id || (this.detailModel.demo ? 'demo' : '');
    return conversationTopicsStore.cell(groupId, convId).badge.shown;
  }
  private peerSegmentWidth(): number {
    const action = this.peerActionSize();
    const gap = this.compactChromeGap();
    const paletteReserve = this.phonePeer() && this.model.profile.id ? action + gap : 0;
    const topicsReserve = this.hasCompactTopicsBadge() ? (this.environment.isCompactSlab ? 38 : Tokens.controlBar) + gap : 0;
    const showPinned = this.phonePeer() && this.compactPeerIndex() === 0 || this.phoneTop === 'conversation';
    const pinnedCount = showPinned ? this.pinnedChatActions(this.phoneTop, this.phoneParam).length : 0;
    const pinnedReserve = pinnedCount * (action + gap);
    const chromeBudget = this.compactBarHorizontalPadding() * 2 + 2 * action + paletteReserve + topicsReserve + pinnedReserve + 8 + gap * 4;
    const room = (this.phoneWidth - chromeBudget) / 2;
    return Math.max(44, Math.min(PhoneStyle.formSize(98,114,this.environment.fontScale), room));
  }
  private drawerWidth(): number { return Math.min(380, Math.max(1,this.phoneWidth * 0.82)); }
  @Monitor('spacesShown') drawerStateChanged(): void {
    if (!this.spacesShown && !this.wide()) this.assistantMenuScope = '';
    if (this.wide()) { this.drawerFraction = 0; this.drawerMounted = false; this.drawerVelocity = 0; return; }
    const velocity = this.drawerVelocity;
    this.drawerVelocity = 0;
    this.settlePhoneDrawer(this.spacesShown, velocity);
  }
  private settlePhoneDrawer(open:boolean, velocity:number = 0): void {
    const revision = ++this.drawerAnimation;
    if (this.environment.reduceMotion) {
      this.drawerFraction = open ? 1 : 0;
      this.drawerMounted = open;
      return;
    }
    if (open) this.drawerMounted = true;
    const param = Motion.drawer(this.environment.reduceMotion, velocity, this.drawerWidth(), () => {
      if (revision === this.drawerAnimation && !this.spacesShown) this.drawerMounted = false;
    });
    this.getUIContext().animateTo(param, () => this.drawerFraction = open ? 1 : 0);
  }
  private anyOverlayOpen(): boolean {
    return hasAnyShellOverlayOpen(this.shellOverlayFlags());
  }
  private startPhonePan(event:GestureEvent): void {
    this.gestureKind = '';
    if (this.wide() || !this.model.profile.id || this.anyOverlayOpen()) return;
    const finger = event.fingerList[0];
    if (!finger) return;
    const x = finger.localX - event.offsetX, y = finger.localY - event.offsetY;
    this.gestureKind = phonePanIntent(this.mergedPhone() ? -1 : this.compactPeerIndex(),this.phoneAtRoot,this.spacesShown,x,y,this.phoneWidth,this.phoneHeight,event.offsetX,event.offsetY,{navigationMode:this.look.phoneNavigation,moreShown:this.phoneMoreShown,moreEnabled:true});
    this.gestureScope = this.model.scope(); this.gesturePlace = this.model.section;
    this.drawerFrom = this.drawerFraction;
    if (this.mergedPhone() && (this.gestureKind === 'persona' || this.gestureKind === 'agents')) this.gestureKind = '';
    if (this.gestureKind === 'open' || this.gestureKind === 'close') {
      this.drawerAnimation++; this.drawerMounted = true;
    }
  }
  private drawerAcceptsTap():boolean {
    return this.wide() || this.spacesShown && this.gestureKind !== 'close' && Date.now() >= this.drawerTapBlockedUntil;
  }
  private movePhonePan(dx:number): void {
    if (this.environment.reduceMotion) return;
    if (this.gestureKind === 'open' || this.gestureKind === 'close')
      this.drawerFraction = Math.max(0,Math.min(1,this.drawerFrom + dx / this.drawerWidth()));
    else if (this.gestureKind === 'more' || this.gestureKind === 'leave_more') {
      const w = Math.max(this.phoneWidth, 1);
      this.phoneMoreDragFraction = Math.max(0.001, Math.min(1, this.gestureKind === 'more' ? -dx / w : 1 - Math.max(0, dx) / w));
    } else if (this.gestureKind === 'agents' || this.gestureKind === 'persona') {
      const here = this.compactPeerIndex();
      const dir = -1;
      this.peerDrag = Math.max(-here, Math.min(1 - here, dir * dx / Math.max(this.phoneWidth, 1)));
    }
  }
  private endPhonePan(dx:number,vx:number): void {
    const kind = this.gestureKind; this.gestureKind = '';
    if (!kind) return;
    if (kind === 'agents' || kind === 'persona') this.peerDrag = 0;
    if (kind === 'more' || kind === 'leave_more') this.phoneMoreDragFraction = 0;
    if (this.gestureScope !== this.model.scope() || this.model.section !== this.gesturePlace) {
      this.settlePhoneDrawer(this.spacesShown); this.phoneMoreShown = false; return;
    }
    const done = finishesPhonePan(dx,vx,kind === 'open' || kind === 'close' ? this.drawerWidth() : this.phoneWidth);
    if (kind === 'close') this.drawerTapBlockedUntil = Date.now() + 200;
    if (kind === 'open' || kind === 'close') {
      const open = done ? kind === 'open' && dx > 0 || kind === 'close' && dx >= 0 : this.spacesShown;
      if (open !== this.spacesShown) { Haptics.selection(); this.drawerSearching = false; this.drawerVelocity = vx; this.spacesShown = open; }
      else this.settlePhoneDrawer(open, vx);
    } else if (done && (kind === 'more' && dx < 0 || kind === 'leave_more' && dx > 0)) {
      Haptics.selection(); this.phoneMoreShown = kind === 'more';
    } else if (this.phonePeer() && completesPhonePeerPan(kind, dx, vx, this.phoneWidth)) {
      Haptics.selection();
      this.browsePeer(kind === 'agents' ? 1 : 0);
    }
  }
  private judgePhonePan(event: BaseGestureEvent, current: GestureRecognizer, peers: GestureRecognizer[]): GestureJudgeResult {
    if (current.getTag() !== 'phone.shell.pan') return GestureJudgeResult.CONTINUE;
    const dx = (event as PanGestureEvent).offsetX;
    const finger = event.fingerList[0];
    const startX = finger ? finger.localX - dx : -1;
    const leftEdgeOpen = !this.wide() && this.phoneAtRoot && !this.spacesShown && !this.phoneMoreShown && !this.anyOverlayOpen() && dx > 0 && startX >= 0 && startX < 28;
    if (leftEdgeOpen) {
      for (const peer of peers) {
        if (peer.isBuiltIn() && peer instanceof PanRecognizer && peer.getDirection() === PanDirection.Horizontal) peer.preventBegin();
      }
      return GestureJudgeResult.CONTINUE;
    }
    for (const peer of peers) {
      if (!(peer instanceof PanRecognizer)) continue;
      const target = peer.getEventTargetInfo();
      const scrollable = target instanceof ScrollableTargetInfo;
      const isHoriz = (peer.getDirection() & PanDirection.Horizontal) !== 0;
      if (shouldYieldPhonePanToChild(isHoriz, target.getId(), scrollable, scrollable ? target.isBegin() : true, scrollable ? target.isEnd() : true, dx, startX)) {
        return GestureJudgeResult.REJECT;
      }
    }
    return GestureJudgeResult.CONTINUE;
  }
  @Computed get phoneToolParent(): string {
    const parent = this.phonePath.length - 2;
    if (this.phoneTop !== 'tools' || parent < 0 || this.phonePath[parent] !== 'session') return '';
    const value: Object = this.stack.getParamByIndex(parent) as Object;
    if (typeof value !== 'string') return '';
    return this.routeRow(value).key() === this.routeRow(this.phoneParam).key() ? value : '';
  }
  private phonePageName():string {
    if (this.phoneToolParent) return this.chatTitle(this.phoneToolParent);
    if (this.phoneTop) return this.destinationTitleText(this.phoneTop,this.phoneParam);
    return tr(this.model.section === 4 ? 'projects' : this.model.section === 1 ? 'agents' : 'persona');
  }
  @Computed get phoneSessionSpace():SessionSpace {
    const name = this.phoneTop;
    if ((name !== 'session' && !this.phoneToolParent) || this.activeChild !== this.childKey(name,this.phoneParam) ||
      !this.targetReady(name,this.phoneParam) || !this.detailModel.connected) return new SessionSpace();
    const owner = this.detailModel;
    return sessionSpace(owner.selected,owner.sessions,this.projectCatalog.projects,owner.profile.id,owner.profile.manager);
  }
  private switchSessionTab(key:string,from:string,id:string):void {
    const space = this.phoneSessionSpace;
    if (!key || key !== space.key || from !== space.current || id === from || !this.stack.size()) return;
    const tab = space.tabs.find((item:SessionSpaceTab) => item.id === id);
    if (!tab) return;
    const top = this.stack.size()-1;
    const parent = this.phoneToolParent, name = parent ? 'tools' : 'session';
    if (this.stack.getAllPathName()[top] !== name || this.stack.getParamByIndex(top) !== this.phoneParam) return;
    const old = this.routeRow(parent || this.phoneParam), target = this.routeTarget(tab.row,Wire.bool(old.data(),'navigation_root'));
    target.group = this.detailModel.profile.id; target.manager = this.detailModel.profile.manager;
    if (this.model.section === 4) this.projectCatalog.browser.selectedSession = target.key();
    this.pendingSearchTarget = ''; this.pendingSearchHit = ''; this.chatReady = false; this.detailRoute = ''; this.tool = 0;
    if (parent) this.stack.pop(false);
    this.stack.replacePath({name:'session',param:JSON.stringify(target)},false);
    this.savePath();
  }
  private async openSessionSpace(key: string): Promise<void> {
    if (!key || key !== this.phoneSessionSpace.key) return;
    const origin = this.childKey(this.phoneTop, this.phoneParam);
    const selected = this.phoneSessionSpace.current;
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    if (!worktreeForSessionSpace(this.phoneSessionSpace, this.projectCatalog.projects)) await this.projectCatalog.refresh(owner);
    const live = this.phoneSessionSpace;
    if (!owner.owns(generation, scope) || this.activeChild !== origin || key !== live.key || live.current !== selected) return;
    const tree = worktreeForSessionSpace(live, this.projectCatalog.projects);
    if (tree) this.pushPlace('project_tree', tree.key);
  }
  private phoneLargeTitle(): boolean {
    return isPhoneLargeTitle(
      this.phoneTop,
      this.phoneParam,
      this.phonePath.length,
      this.mergedPhone(),
      this.model.section,
      this.settingsKind(this.phoneParam)
    );
  }
  private returnToPhoneSettings(): boolean {
    if (this.phoneSettingsDepth < 0 || this.stack.size() !== this.phoneSettingsDepth + 1 || this.stack.getAllPathName()[this.stack.size() - 1] !== this.phoneSettingsReturnRoute ||
      this.phoneSettingsOwner !== this.model.scope() || this.wide()) return false;
    this.phoneSettingsDepth = -1; this.stack.pop(); this.savePath();
    this.spacesShown = true; this.phoneSettingsShown = true; return true;
  }
  private phoneBack(): void {
    if (!this.stack.size() || this.returnToPhoneSettings()) return;
    this.detailModel.releaseTerminal();
    if (this.model.section >= 2 && this.model.section !== 4 && this.stack.size() === 1) this.changeSection(this.previousPrimary);
    else { this.stack.pop(); this.savePath(); }
  }
  private startFromPlace(): void {
    if (this.projectPlace()) {
      const list = this.stack.getAllPathName(), pos = list.lastIndexOf('project_tree');
      const tree = pos >= 0 ? this.projectCatalog.tree(this.stack.getParamByIndex(pos) as string) : undefined;
      this.prepareAgent(undefined, tree?.canStart ? tree : undefined);
    } else if (this.peer() === 1) this.openSheet('newagent');
    else this.newConversation();
  }
  @Builder phoneHeader() {
    if (this.readingHeaderOwner) AgentReadingBar({state:this.agentReadingHeader,owner:this.readingHeaderOwner,
      covered:():boolean=>this.readingHeaderCovered(),
      onHeightChange: (h: number) => { if (h > 0 && Math.abs(h - this.phoneHeaderHeight) > 0.5) this.phoneHeaderHeight = h; },
      full:():void=>this.themedPhonePlaces(),slim:():void=>this.slimSessionHeader()})
    else this.themedPhonePlaces()
  }
  @Builder themedPhonePlaces() {
    if (this.phoneTop === 'session' || this.phoneToolParent) {
      // A tool push retains the session header outside Navigation. Renew only its
      // native resource scope when appearance changes, leaving both destinations mounted.
      ForEach([this.environment.dark], (dark:boolean) => {
        WithTheme({ theme:nativeLookTheme(this.look,this.model.style,dark), colorMode:dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
          this.compactPlaces()
        }
      }, (dark:boolean) => String(dark))
    } else this.compactPlaces()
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
    return JSON.stringify([kind,this.model.scope(),this.model.connectionGeneration(),this.model.section,this.phoneTop,this.phoneParam,this.navigationIntent,query]);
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
        MenuItem({content:tr('ks_map_title')}).onClick(()=>{if(this.menuCurrent('knowledge'))this.knowledgeMenu.map();}).id('knowledge.map')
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
        if (this.model.mainActivityRow()) {
          MenuItem({content:tr('background_activity')}).onClick(() => { if (this.menuCurrent('inbox')) this.openActivity(); })
            .id('inbox-background-activity')
        }
        if (this.model.features.includes('inbox_sources')) MenuItem({content:tr('phone_inbox_sources')})
          .onClick(()=>{if(this.menuCurrent('inbox') && this.model.connected && this.model.features.includes('inbox_sources'))this.openSettings('phone_inbox_sources');})
          .id('inbox.more.sources')
        if (this.model.mailModuleAllowed()) MenuItem({content:tr('mail_compose')}).enabled(this.canComposeFromMenu())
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
  @Builder compactPlaces() {
    Column() {
      Row({space: this.compactChromeGap()}) {
        ForEach([this.phoneAtRoot ? 'root' : 'back'],(role:string) => {
          if (role === 'root') {
            if (this.phonePeer()) {
              Button({type:ButtonType.Circle}) {
                Stack({alignContent: Alignment.BottomEnd}) {
                  Image(this.look.avatarUri || $r('app.media.phone_persona_face')).width(this.peerActionSize()).height(this.peerActionSize())
                    .objectFit(ImageFit.Cover).borderRadius(this.peerActionSize()/2)
                  if (this.shellHasInboxAction || this.waitingPersonaCardsCount > 0) Circle().width(12).height(12).fill(Colors.needs)
                    .stroke(Colors.canvas).strokeWidth(2).offset({x:-4,y:-4}).accessibilityLevel('no')
                }
              }.width(this.peerActionSize()).height(this.peerActionSize()).padding(0).backgroundColor(Color.Transparent).flexShrink(0)
                .responseRegion(ButtonStyles.touchRegion(this.peerActionSize()))
                .accessibilityText(tr('conversation_spaces'))
                .onClick(() => { this.drawerSearching = false; this.spacesShown = true; }).id('shell.spaces')
            } else {
              PhoneIconButton({symbol:Symbols.spaces,label:tr('conversation_spaces'),identity:'shell.spaces',
                action:() => { this.drawerSearching = false; this.spacesShown = true; }})
            }
          } else {
            PhoneIconButton({symbol:'navigationBack',label:tr('back'),identity:'shell.back',controlDiameter:this.phoneTop === 'session' || this.phoneToolParent ? this.sessionActionSize() : PhoneStyle.bar,action:() => this.phoneBack()})
              .bindContextMenu(this.backHistory(),ResponseType.LongPress)
          }
        },(role:string) => role)
        if (!this.compactPaletteOnRight() && this.model.profile.id) {
          this.quickPaletteButton(this.phoneTop === 'session' || this.phoneToolParent ? this.sessionActionSize() : PhoneStyle.bar)
        }
        if (this.phonePeer()) {
          Blank().layoutWeight(1)
          Stack({alignContent:Alignment.Start}) {
            Row().width(this.peerSegmentWidth()).height(this.peerSegmentHeight()).borderRadius((this.peerSegmentHeight()+8)/2)
              .backgroundColor(Colors.styleID==='beautiful' ? Colors.beautifulSurface : (this.environment.dark ? Colors.sheetControl : Colors.control))
              .shadow({radius:Colors.styleID==='beautiful' ? 2 : 4,color:Colors.peerActionShadow,offsetY:1})
              .translate({x:(this.compactPeerIndex()+this.peerDrag)*this.peerSegmentWidth()})
              .animation(this.peerDrag === 0 ? Motion.state(this.environment.reduceMotion) : undefined)
              .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
            Row() {
            this.placeButton('phone_assistant_title', 0, 'shell.persona', () => this.browsePeer(0))
            Stack({alignContent: Alignment.TopEnd}) {
              this.placeButton('agents', 1, 'shell.agents', () => this.browsePeer(1))
              if (this.waitingAgentCount>0) {
                Text(this.waitingAgentCount>99 ? '99+' : String(this.waitingAgentCount))
                  .fontSize(Tokens.typeSize('badge',this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('badge'))
                  .maxFontScale(Tokens.typeMaxScale('badge'))
                  .fontFeature(Tokens.tabularNumerals)
                  .maxLines(1)
                  .fontWeight(FontWeight.Bold).fontColor(Colors.onAction).textAlign(TextAlign.Center)
                  .constraintSize({minWidth:16,minHeight:16}).padding({left:4,right:4}).borderRadius(9)
                  .backgroundColor(Colors.action).border({width:1.5,color:Colors.canvas,radius:9})
                  .offset({x:2,y:-3}).hitTestBehavior(HitTestMode.None)
                  .accessibilityLevel('no').id('shell.agents.waiting')
              }
            }
            }
          }.padding(4).borderRadius((this.peerSegmentHeight()+8)/2).flexShrink(1)
            .backgroundColor(Colors.styleID==='beautiful' ? Colors.beautifulSegmentSurface : Colors.surface)
            .border({width:PhoneStyle.surfaceEdgeWidth(.5),color:Colors.styleID==='beautiful' ? Colors.beautifulSegmentRim : Colors.styleEdge || Colors.divider,radius:(this.peerSegmentHeight()+8)/2})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
          Blank().layoutWeight(1)
        } else if ((this.phoneTop === 'session' || this.phoneToolParent) && this.activeChild === this.childKey(this.phoneTop,this.phoneParam) && this.targetReady(this.phoneTop,this.phoneParam)) {
          PhoneSessionHeading({model:this.detailModel,space:this.phoneSessionSpace,heading:this.phonePageName(),
            onSheetChange:(shown:boolean) => this.agentReadingHeader.overlay(this.readingHeaderOwner,'info',shown)}).layoutWeight(1)
        } else if (this.phoneTop && !this.phoneLargeTitle()) {
          Text(this.phonePageName()).layoutWeight(1).flexShrink(1)
            .fontSize(Tokens.typeSize('navTitle',this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('navTitle'))
            .maxFontScale(Tokens.typeMaxScale('navTitle'))
            .fontWeight(FontWeight.Bold).fontColor(Colors.ink)
            .textAlign(TextAlign.Center).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        } else Blank().layoutWeight(1)
        if (this.compactPaletteOnRight()) {
          Row({ space: this.compactChromeGap() }) {
            if (this.phonePeer() && this.compactPeerIndex() === 0 || this.phoneTop === 'conversation') {
              this.placedChatTitleActions(this.phoneTop, this.phoneParam, this.peerActionSize())
            }
            if (this.model.profile.id) {
              this.quickPaletteButton(this.phonePeer() ? this.peerActionSize() : PhoneStyle.bar)
            }
            if (this.startActionInTitle()) {
              PhoneIconButton({symbol: this.phonePeer() || this.model.section === 0 ? Symbols.edit : Symbols.plus, label: tr(this.model.section === 0 ? 'new_chat' : 'new_agent'), identity:'shell.new', controlDiameter:this.phonePeer() ? this.peerActionSize() : PhoneStyle.bar, action:() => {
                if (this.startActionInTitle()) this.startFromPlace();
              }})
                .responseRegion(ButtonStyles.touchRegion(this.phonePeer() ? this.peerActionSize() : PhoneStyle.bar))
            }
          }.alignItems(VerticalAlign.Center).flexShrink(0)
        } else if (this.compactChatMenu(this.phoneTop) && !this.mainDestination(this.phoneTop,this.phoneParam)) {
          Row({ space: this.compactChromeGap() }) {
            this.placedChatTitleActions(this.phoneTop, this.phoneParam, this.sessionActionSize())
            if (this.selectedComputer() && (this.detailModel.selected.kind === 'session' || this.detailModel.selected.kind === 'conversation')) {
              PhoneIconButton({
                symbol: $r('sys.symbol.display'),
                label: tr(this.inChatScreenOpen ? 'in_chat_screen_close' : 'in_chat_screen_open'),
                tint: this.inChatScreenOpen ? Colors.link : Colors.ink,
                identity: 'chat.title.screen',
                controlDiameter: this.sessionActionSize(),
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
        } else if (this.phoneTop && !this.phoneLargeTitle()) Blank().width(PhoneStyle.bar)
      }.width('100%').constraintSize({minHeight:50}).padding({left:this.compactBarHorizontalPadding(),right:this.compactBarHorizontalPadding(),top:this.phonePeer() || this.phoneTop === 'session' || this.phoneToolParent ? 2 : 3,
        bottom:this.phoneTop === 'session' || this.phoneToolParent ? 6 : 3}).alignItems(VerticalAlign.Center)
      if ((this.phoneTop === 'session' || this.phoneToolParent) && this.activeChild && this.targetReady(this.phoneTop,this.phoneParam) && this.detailModel.selected.machine) {
        SessionSpaceTabs({space:this.phoneSessionSpace,model:this.detailModel,
          onSheetChange:(shown:boolean) => this.agentReadingHeader.overlay(this.readingHeaderOwner,'siblings',shown),onOpenSpace:(key:string) => this.openSessionSpace(key),onPick:(key:string,from:string,id:string) => this.switchSessionTab(key,from,id)})
      }
      if (this.phoneLargeTitle()) Text(this.phonePageName())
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
  private topScrimUsesCanvas(surface: string): boolean {
    return topScrimUsesCanvas(surface, this.compactHeaderUsesCanvas());
  }
  @Builder phoneTopScrollScrim(surface: string = 'auto') {
    Row()
      .width('100%')
      .height(28)
      .linearGradient({
        direction: GradientDirection.Bottom,
        colors: smoothstepLinearColors(this.topScrimUsesCanvas(surface) ? Colors.canvas : Colors.grouped, true, 0, 8, this.environment.dark)
      })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
      .id('shell.header.top_scrim')
  }
  private parentIndexes():number[] {
    const levels:number[] = [];
    for (let i=this.stack.size()-2; i>=0; i--) levels.push(i);
    return levels;
  }
  @Builder backHistory() {
    Menu() {
      ForEach(this.parentIndexes(),(i:number) => {
        MenuItem({content:this.destinationTitleText(this.stack.getAllPathName()[i],this.stack.getParamByIndex(i) || '')})
          .onClick(() => { if (i < this.stack.size()-1) { this.stack.popToIndex(i); this.savePath(); } }).id('shell.back.level')
      },(i:number) => String(i))
      if (this.model.section === 1 || this.model.section === 4) MenuItem({content:tr(this.model.section === 4 ? 'projects' : 'agents')})
        .onClick(() => { this.stack.clear(); this.savePath(); }).id('shell.back.root')
    }
  }
  private selectPeer(index: number): void {
    if (index === this.model.section) return;
    this.spacesShown = false; this.changeSection(index);
    if (index === 0) this.ensureMainDestination();
  }
  private ensureAgentWorkspace(): void {
    if (!this.agentWorkspace.isBoundTo(this.model)) this.agentWorkspace.open(this.model, this.peer() === 1).catch(() => {});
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
    if (this.model.ready && this.model.connected && !this.wide()) this.ensureAgentWorkspace();
  }
  private ensureMainDestination(): void {
    if (!this.model.ready || !this.model.connected || this.model.section !== 0 || this.navigationRestoredScope !== this.model.scope() || this.showSheet || this.spacesShown || this.stack.size() || this.defaultMainPending || (this.creatingConversations.get(JSON.stringify([this.model.scope(), this.model.connectionGeneration()])) || 0) > 0) return;
    const attempt = JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.mainId, this.model.mainMachineId]);
    if (attempt === this.defaultMainAttempt) return;
    this.defaultMainAttempt = attempt; this.resolveMainDestination();
  }
  private async resolveMainDestination(): Promise<void> {
    if (this.defaultMainPending || !this.model.connected) return;
    const owner = this.model, repo = owner.repo(), generation = owner.connectionGeneration(), scope = owner.scope();
    const stack = this.stack, revision = this.routeRevision, selected = owner.selected.key(), section = owner.section, intent = this.navigationIntent;
    const names = stack.getAllPathName(), pathStamp = JSON.stringify(names.map((name: string, index: number) => [name, stack.getParamByIndex(index)]));
    const valid = (): boolean => this.model === owner && owner.connected && owner.owns(generation, scope) && owner.repo() === repo && this.stack === stack &&
      this.routeRevision === revision && this.navigationIntent === intent && !this.showSheet && !this.spacesShown && owner.section === section && owner.selected.key() === selected &&
      JSON.stringify(stack.getAllPathName().map((name: string, index: number) => [name, stack.getParamByIndex(index)])) === pathStamp;
    this.defaultMainPending = true;
    try {
      const response = await repo.call('/api/v1/assistant');
      if (!valid()) return;
      const data = mainConversationData(response);
      if (!data) return;
      const row = ResourceRow.from(data as Object as Record<string, Object>, 'conversation');
      row.group = owner.profile.id; row.manager = owner.profile.manager;
      if (!valid()) return;
      owner.mainId = row.id; owner.mainMachineId = row.machine;
      this.pushChat(row);
      this.defaultMainAttempt = JSON.stringify([owner.scope(), generation, owner.mainId, owner.mainMachineId]);
    } catch (error) { if (valid()) owner.reportError(error as Error); }
    finally { this.defaultMainPending = false; const waiting = this.mainReadWaiters; this.mainReadWaiters = []; waiting.forEach((resolve: () => void) => resolve()); if (scope !== this.model.scope() || generation !== this.model.connectionGeneration()) this.ensureMainDestination(); }
  }
  private openAssistantCard(itemId: string, kind: string): void {
    const source = this.detailModel.selected;
    if (!itemId || !this.activeChild || !['conversation', 'session'].includes(source.kind)) return;
    const row = NavigationContext.rowFrom(JSON.stringify(source));
    const data = row.data(); data['assistant_item_id'] = itemId; data['assistant_item_kind'] = kind; row.raw = JSON.stringify(data);
    this.stack.pushPath({ name: 'assistant', param: JSON.stringify(row) }); this.savePath();
  }
  @Computed get foldLayout(): FoldAdaptiveLayout {
    const widthVp = this.foldWindowWidthVp > 0 ? this.foldWindowWidthVp : this.phoneWidth;
    const heightVp = this.foldWindowHeightVp > 0 ? this.foldWindowHeightVp : this.phoneHeight;
    return resolveFoldLayout({
      widthClass: widthClassFromBreakpoint(Number(this.breakpoint)),
      windowWidthVp: widthVp,
      windowHeightVp: heightVp,
      isFoldable: this.environment.isFoldable,
      foldStatus: this.environment.foldStatus,
      foldDisplayMode: this.environment.foldDisplayMode,
      nativeHoverAvailable: this.environment.nativeHoverAvailable
    });
  }
  private get activeFoldLayout(): FoldAdaptiveLayout { return this.committedFoldLayout || this.foldLayout; }
  @Computed get hoverSplit(): HoverFlexLayout {
    if (!this.activeFoldLayout.hoverMode || this.environment.creaseHeightPx <= 0) return resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 0, creaseTopVp: 0, creaseHeightVp: 0, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 });
    const heightVp = this.foldWindowHeightVp > 0 ? this.foldWindowHeightVp : this.phoneHeight;
    try {
      const ui = this.getUIContext();
      return resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: heightVp, creaseTopVp: ui.px2vp(this.environment.creaseTopPx), creaseHeightVp: ui.px2vp(this.environment.creaseHeightPx), keyboardHeightVp: ui.px2vp(this.environment.keyboardHeightPx), safeTopVp: ui.px2vp(this.environment.safeTopPx), safeBottomVp: 0 });
    } catch (_) {
      return resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 0, creaseTopVp: 0, creaseHeightVp: 0, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 });
    }
  }
  private openXiaoYiQuick(): void {
    if (this.wide() && this.model.profile.id) {
      this.openSettings('phone_xiaoyi');
    } else {
      this.phoneSettingsQuery = '';
      this.phoneSettingsTrail = pushPhoneSetting([], 'phone_xiaoyi');
      if (this.model.profile.id && !this.wide()) this.spacesShown = true;
      this.phoneSettingsShown = true;
    }
  }
  private async interruptSessionFromWorkbench(row: ResourceRow): Promise<void> {
    await runInterruptSessionFromWorkbench(this.model, row, () => this.workbenchInterruptKey, (k: string) => { this.workbenchInterruptKey = k; });
  }
  private wide(): boolean {
    const bpWide = this.committedFoldLayout !== null ? this.committedBpWide : (this.breakpoint === WidthBreakpoint.WIDTH_LG || this.breakpoint === WidthBreakpoint.WIDTH_XL);
    return isWideShell(bpWide, this.activeFoldLayout.navigationMode);
  }
  private rail(): boolean { return isRailMode(this.wide(), this.cockpitBudget.collapsedRail); }
  private wantsFoldInspector(): boolean {
    return shouldShowFoldInspector(this.wide(), this.activeFoldLayout.supportsInspector, !!this.model.profile.id, this.foldInspectorUserToggled, this.foldInspectorOpen, this.activeFoldLayout.autoShowInspector);
  }
  @Computed get cockpitBudget(): ThreePaneBudget {
    const l = this.activeFoldLayout; const p = l.posture;
    const prefInsp = resolvePreferredInspectorWidth(this.workstationLayout, p, l.inspectorWidth);
    const prefMaster = resolvePreferredMasterWidth(this.workstationLayout, p, l.masterWidth);
    return solveThreePaneBudget({ windowWidthVp: this.effectiveWindowWidthVp(), railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefMaster, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefInsp, wantsInspector: this.wantsFoldInspector(), supportsInspector: l.supportsInspector, userCollapsed: this.collapsed && !this.foldInspectorCollapsedRail });
  }
  private showFoldInspector(): boolean { return this.cockpitBudget.showInspector; }
  private applyPostureTransitionPlan(plan: PostureTransitionPlan): void {
    this.lastFoldPosture = plan.nextPosture; this.foldInspectorOpen = plan.inspectorOpen; this.model.continuationInspectorOpen = plan.inspectorOpen; this.foldInspectorUserToggled = plan.inspectorUserToggled; this.collapsed = plan.collapsed; this.foldInspectorCollapsedRail = plan.inspectorCollapsedRail;
    if (plan.inspectorTabChanged) { this.foldWorkbenchTab = plan.inspectorTab; this.model.continuationWorkbenchTab = plan.inspectorTab; this.foldWorkbenchTabSignal++; }
    if (plan.clearPhoneHeaderHeight) this.phoneHeaderHeight = 0;
    if (plan.clearNarrowFullscreen) { this.narrowFullscreen = false; this.environment.setComputerImmersive(false); }
  }
  private reconcileInspectorRailForProfile(): void {
    if (!this.wantsFoldInspector() && this.foldInspectorCollapsedRail) { this.foldInspectorCollapsedRail = false; this.collapsed = false; }
  }
  private setFoldInspectorOpen(next: boolean): void {
    const l = this.activeFoldLayout;
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.foldInspectorUserToggled = true; this.foldInspectorOpen = next; this.model.continuationInspectorOpen = next;
      if (l.supportsInspector) { this.workstationLayout = applyInspectorOpenForPosture(this.workstationLayout, l.posture, next); if (!this.workstationHydrated) this.workstationDirty.inspectorOpen[l.posture] = true; }
      if (next && l.collapseRailForInspector && !this.collapsed) { this.foldInspectorCollapsedRail = true; this.collapsed = true; }
      else if (!next && this.foldInspectorCollapsedRail) { this.foldInspectorCollapsedRail = false; this.collapsed = false; }
    });
    // Persist user intent after the animated state mutation (deferred until hydration completes).
    if (l.supportsInspector) this.persistWorkstationLayout();
  }
  private toggleFoldInspector(): void {
    Haptics.selection();
    this.setFoldInspectorOpen(!this.wantsFoldInspector());
  }
  private foldPostureLabel(): string {
    const p = this.activeFoldLayout.posture;
    if (p === 'trifold_unfolded') {
      return this.environment.isFoldable ? tr('fold_posture_trifold') : tr('fold_posture_wide_workbench');
    }
    if (p === 'trifold_angled') return tr('fold_posture_trifold_angled');
    if (p === 'book_half_open') return tr('fold_posture_book');
    if (p === 'dual_unfolded') {
      return this.environment.isFoldable ? tr('fold_posture_dual') : tr('fold_posture_wide_workbench');
    }
    if (p === 'hover_tabletop') return tr('fold_posture_hover');
    return '';
  }
  private isTriFoldPosture(): boolean {
    return isTriFoldPostureKind(this.activeFoldLayout.posture);
  }
  private stepFoldRelay(direction: 1 | -1): void {
    const rows = (this.model.directoryReady && this.model.directorySessions.length
      ? this.model.directorySessions
      : this.model.sessions).filter((row: ResourceRow) => {
        if (row.kind !== 'session') return false;
        const data = row.data();
        return !Wire.bool(data, 'archived') && !Wire.bool(data, 'assistant') && !Wire.bool(data, 'hidden_by_directory');
      });
    const states = rows.map((row: ResourceRow) => {
      const data = row.data();
      const raw = row.state || Wire.text(data, 'status');
      if (Wire.bool(data, 'needs_you') || raw === 'needs_you' || raw === 'blocked') return 'needs_you';
      if (Wire.bool(data, 'working') || raw === 'working' || raw === 'running') return 'working';
      if (raw === 'done' || raw === 'unread' || Wire.bool(data, 'unread')) return 'unread';
      return 'idle';
    });
    const currentKey = this.detailModel.selected?.key() || this.model.selected?.key() || '';
    const currentIndex = rows.findIndex((row: ResourceRow) => row.key() === currentKey);
    const nextIndex = pickRelaySessionIndex(states, currentIndex, direction);
    if (nextIndex >= 0 && rows[nextIndex]) {
      Haptics.selection();
      this.openPickedChat(rows[nextIndex]);
    }
  }
  private expandRail(): void {
    Haptics.tap(); const l = this.activeFoldLayout; const p = l.posture;
    const winW = this.effectiveWindowWidthVp();
    const prefM = resolvePreferredMasterWidth(this.workstationLayout, p, l.masterWidth);
    const prefI = resolvePreferredInspectorWidth(this.workstationLayout, p, l.inspectorWidth);
    const withInsp = solveThreePaneBudget({ windowWidthVp: winW, railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefM, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefI, wantsInspector: this.wantsFoldInspector(), supportsInspector: l.supportsInspector, userCollapsed: false });
    const withoutInsp = solveThreePaneBudget({ windowWidthVp: winW, railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefM, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefI, wantsInspector: false, supportsInspector: l.supportsInspector, userCollapsed: false });
    const blockedByInspector = withInsp.collapsedRail && !withoutInsp.collapsedRail;
    let closedInspector = false;
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.collapsed = false;
      this.foldInspectorCollapsedRail = false;
      if (blockedByInspector && l.supportsInspector) {
        this.foldInspectorUserToggled = true; this.foldInspectorOpen = false;
        this.workstationLayout = applyInspectorOpenForPosture(this.workstationLayout, p, false);
        if (!this.workstationHydrated) this.workstationDirty.inspectorOpen[p] = true;
        closedInspector = true;
      }
    });
    if (closedInspector) this.persistWorkstationLayout();
  }
  private effectiveWindowWidthVp(): number {
    return this.foldWindowWidthVp > 0 ? this.foldWindowWidthVp : this.phoneWidth;
  }
  private effectiveMasterWidthVp(): number { return this.cockpitBudget.masterWidth; }
  private effectiveInspectorWidth(): number {
    return this.cockpitBudget.inspectorWidth;
  }
  private canDetachCodeNow(): boolean {
    return canDetachCodePane(
      this.activeFoldLayout.posture,
      widthClassFromBreakpoint(Number(this.breakpoint)),
      this.effectiveWindowWidthVp()
    );
  }
  private showDetachedCodePane(): boolean {
    return this.showFoldInspector() &&
      this.canDetachCodeNow() &&
      this.workstationLayout.codeDetached &&
      this.detailModel.selected?.kind === 'session' &&
      !!this.detailModel.selected?.machine;
  }
  private persistWorkstationLayout(): void {
    if (!this.workstationHydrated) {
      if (this.sidebarMounted && !this.workstationHydrating) void this.hydrateWorkstationLayout();
      return;
    }
    this.model.saveView(WORKSTATION_LAYOUT_STORAGE_KEY, serializeWorkstationLayout(this.workstationLayout)).catch(() => {});
  }
  private handleInspectorResize(width: number, commit: boolean): void {
    const l = this.activeFoldLayout;
    this.workstationLayout = applyInspectorDragWidth(this.workstationLayout, l.posture, width, this.effectiveWindowWidthVp(), this.effectiveMasterWidthVp(), l.detailMin);
    if (!this.workstationHydrated) { this.workstationDirty.widths[l.posture] = true; this.workstationDirty.maximized[l.posture] = true; }
    if (commit) this.persistWorkstationLayout();
  }
  private handleInspectorMaximizeToggle(): void {
    const l = this.activeFoldLayout;
    const result = toggleInspectorMaximize(this.workstationLayout, l.posture, this.effectiveInspectorWidth(), this.effectiveWindowWidthVp(), this.effectiveMasterWidthVp(), l.detailMin);
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.workstationLayout = result.state;
      if (!this.workstationHydrated) { this.workstationDirty.widths[l.posture] = true; this.workstationDirty.maximized[l.posture] = true; this.workstationDirty.restores[l.posture] = true; }
    });
    this.persistWorkstationLayout();
  }
  private handleCodeDetachToggle(): void {
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.workstationLayout = toggleCodeDetached(this.workstationLayout, this.canDetachCodeNow());
      if (!this.workstationHydrated) this.workstationDirty.codeDetached = true;
    });
    this.desktopStatusBar.setCodeDetached(this.workstationLayout.codeDetached || this.floatWindow.codeSubWindowOpen);
    this.persistWorkstationLayout();
  }
  private canPopOutWindowNow(): boolean {
    return !this.environment.isCompactSlab &&
      canShowPopOutControls(this.wide(), this.floatWindow.isPCOrTablet(), this.effectiveWindowWidthVp()) &&
      this.floatWindow.hasWindowStage();
  }
  private canFloatPulseNow(): boolean {
    return !this.environment.isCompactSlab &&
      canShowPopOutControls(this.wide(), this.floatWindow.isPCOrTablet(), this.effectiveWindowWidthVp()) &&
      this.floatWindow.floatViewSupported;
  }
  private async togglePopOutWindow(kind: 'code' | 'terminal' | 'screen', explicitRow?: ResourceRow): Promise<void> {
    const row = kind === 'screen'
      ? (explicitRow || this.inChatScreenRow || this.selectedComputer())
      : (explicitRow || (this.detailModel.selected?.kind === 'session' && this.detailModel.selected?.machine ? this.detailModel.selected : undefined));
    if (!row) return;
    const owner = this.model.directoryOwnerFor(row) || this.detailModel;
    await this.floatWindow.toggleSubWindow({
      kind: kind,
      owner: owner,
      row: row,
      primaryScope: this.model.scope(),
      primaryHubId: this.model.profile?.id || '',
      windowWidthVp: this.effectiveWindowWidthVp()
    });
    if (kind === 'code') {
      this.desktopStatusBar.setCodeDetached(this.floatWindow.codeSubWindowOpen || this.workstationLayout.codeDetached);
    }
  }
  private async toggleFloatPulseWindow(): Promise<void> {
    const opened = await this.floatWindow.toggleFloatPulse({
      hubId: this.model.profile?.id || (this.model.demo ? 'demo' : ''),
      scope: this.model.scope(),
      connected: this.model.connected || this.model.demo,
      needsYou: this.floatWindow.pulseNeedsYou,
      working: this.floatWindow.pulseWorking,
      unread: this.floatWindow.pulseUnread,
      topPendingTitle: this.floatWindow.pulseTopTitle,
      topPendingManager: this.floatWindow.pulseTopManager,
      topPendingMachine: this.floatWindow.pulseTopMachine,
      topPendingSession: this.floatWindow.pulseTopSession
    });
    if (!opened && this.floatWindow.lastErrorCode) {
      if (this.floatWindow.lastErrorCode === 'float_unsupported') {
        toastCenter.info(tr('workstation_float_unsupported'));
      } else if (this.floatWindow.lastErrorCode === 'float_permission_denied') {
        toastCenter.error(tr('workstation_float_permission_denied'));
      } else {
        toastCenter.error(tr('workstation_float_failed'));
      }
    }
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
  private cycleFocusedWorkstationPane(direction: 1 | -1): void {
    const panes = availableWorkstationPanes(this.wide(), this.showFoldInspector());
    const next = cycleWorkstationPane(this.focusedPane, direction, panes);
    this.focusedPane = next;
    this.paneFocusRingVisible = this.wide();
    Haptics.tick();
    if (next === 'chat') {
      try { this.getUIContext().getFocusController().requestFocus('chat.input'); } catch (_) {}
    } else if (next === 'workbench') {
      try { this.getUIContext().getFocusController().requestFocus('fold.workbench.tab.pulse'); } catch (_) {}
    } else if (next === 'master') {
      try { this.getUIContext().getFocusController().requestFocus('shell.peer'); } catch (_) {}
    }
  }
  private dispatchActiveListShortcut(command: string): void {
    this.listKeyboardCommand = command;
    this.listKeyboardSeq++;
  }
  private isListShortcutContextActive(): boolean {
    if (this.hasCompetingModalOverlay()) return false;
    if (this.chatSearchShown && !this.startSearchInAgents) return true;
    if (this.wide()) {
      return this.focusedPane === 'master' || this.shownName === 'resources';
    }
    if (this.shownName === 'resources') return true;
    return !this.phoneTop && (this.model.section === 1 || this.model.section === 2 || this.model.section === 5);
  }
  private handleDropPayloadOnAgent(row: ResourceRow, payload: CrossPaneDropPayload): void {
    const snippet = formatCrossPaneComposerSnippet(payload);
    if (!snippet) return;
    const title = formatCrossPaneDropChipLabel(payload);
    const agentLabel = sessionDisplayTitle(row.title, row.data(), this.model.useHerdrTabName) || tr('agent_untitled');
    this.pendingDropTargetKey = row.key();
    this.pendingDropSnippet = snippet;
    this.pendingDropNotice = tr('dnd_dropped_agent_toast')
      .replace('{agent}', agentLabel)
      .replace('{title}', title);
    this.openPickedChat(row);
    this.flushPendingDropSnippet();
  }
  private handleBatchHandoffPrompt(snippet: string, count: number): void {
    if (!snippet.trim()) return;
    const notice = tr('batch_toast_handoff_ready').replace('{count}', String(count));
    const viewingChatNow = this.detailModel.isChat() && !this.detailModel.draftLoading && this.detailModel.canCompose() &&
      this.wide() && this.shownName !== 'resources';
    if (viewingChatNow) {
      this.detailModel.updateDraft(mergeDroppedTextIntoDraft(this.detailModel.draft, snippet, Tokens.maxMessage));
      toastCenter.success(notice);
      return;
    }
    this.pendingDropTargetKey = '*';
    this.pendingDropSnippet = snippet;
    this.pendingDropNotice = notice;
    this.openSpace('persona');
    if (this.shownName === 'resources' || this.stack.size() === 0) {
      this.ensureMainDestination();
    }
    this.flushPendingDropSnippet();
  }
  @Monitor('detailModel', 'detailModel.selected', 'detailModel.draftLoading', 'detailModel.connected', 'foldWorkbenchTab')
  onDetailDraftReadyForDrop(): void {
    const owner = this.detailModel; const sel = owner.selected;
    if (sel && canPublishMainSelection(owner.connected, owner.demo, owner.profile.id, owner.isChat(), sel.machine || '', sel.session || sel.id || '')) this.floatWindow.publishMainSelection(owner.scope(), owner.profile.id, sel.machine || '', sel.session || sel.id, sel.title || '', this.foldWorkbenchTab);
    this.flushPendingDropSnippet(); this.tryDrainPendingDrops(true);
  }
  private flushPendingDropSnippet(): void {
    if (!this.pendingDropSnippet || !this.detailModel.isChat() || this.detailModel.draftLoading || !this.detailModel.canCompose()) return;
    const targetKey = this.detailModel.selected?.key() || '';
    if (this.pendingDropTargetKey !== '*' && this.pendingDropTargetKey !== targetKey) return;
    const snippet = this.pendingDropSnippet;
    const notice = this.pendingDropNotice;
    this.pendingDropTargetKey = '';
    this.pendingDropSnippet = '';
    this.pendingDropNotice = '';
    this.detailModel.updateDraft(mergeDroppedTextIntoDraft(this.detailModel.draft, snippet, Tokens.maxMessage));
    if (notice) toastCenter.success(notice);
  }
  @Monitor('environment.foldStatus', 'environment.foldDisplayMode', 'environment.creaseHeightPx', 'model.connected', 'model.sessions', 'model.directorySessions')
  syncHoverDeckDecisions(): void {
    if (this.hoverSplit.active && this.model.profile.id && (this.model.connected || this.model.demo)) {
      this.hoverDecisions.reload(this.model).catch(() => {});
    }
  }

  private keyNameForShortcut(event: KeyEvent): string { return resolveIndexShortcutKeyName(event.keyCode); }
  private isCtrlOrMetaPressed(event: KeyEvent): boolean {
    if (event.metaKey > 0) return true;
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Ctrl'])) return true;
    } catch (_) {}
    return false;
  }
  private isShiftPressed(event: KeyEvent): boolean {
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Shift'])) return true;
    } catch (_) {}
    return false;
  }
  private isAltPressed(event: KeyEvent): boolean {
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Alt'])) return true;
    } catch (_) {}
    return false;
  }
  private hasCompetingModalOverlay(): boolean {
    return hasCompetingShellModalOverlay(this.shellOverlayFlags());
  }
  private shellOverlayFlags(): ShellOverlayFlags {
    return {
      phoneSettingsShown: this.phoneSettingsShown,
      activityVisible: this.activityVisible,
      readerShown: this.readerShown,
      directionPermissionsVisible: this.directionPermissionsVisible,
      spacesShown: this.spacesShown,
      showSheet: this.showSheet,
      chatSearchShown: this.chatSearchShown,
      quickPaletteOpen: this.quickPaletteOpen,
      shortcutHudOpen: this.shortcutHudOpen,
      agentSearching: this.agentSearching,
      projectSearching: this.projectSearching,
      chatForwardChoosing: this.chatForward.isChoosing(this.detailModel),
      starredSheetShown: this.starredSheetShown,
      exportSheetShown: this.exportSheetShown,
      archivedSheetShown: this.archivedSheetShown,
      standingAuthSheetShown: this.standingAuthSheetShown,
      fullSearchSheetShown: this.fullSearchSheetShown,
      autoChatsSheetShown: this.autoChatsSheetShown,
      spacesSheetShown: this.spacesSheetShown,
      directionsSheetShown: this.directionsSheetShown,
      weeklyReviewSheetShown: this.weeklyReviewSheetShown,
      urgentCallOverlayVisible: this.urgentCalls.overlayVisible,
      pushInterceptsSheetShown: this.pushInterceptsSheetShown,
      ownerApprovalSheetShown: this.ownerApprovalSheetShown,
      storageUsageSheetShown: this.storageUsageSheetShown,
      topicsSheetShown: this.topicsSheetShown,
      closeSpaceSheetOpen: this.closeSpaceSheetOpen,
      tokenUsageOpen: this.tokenUsageOpen,
      navigationOrderSheetShown: this.navigationOrderSheetShown,
      extensionConversationOpen: this.extensionConversation.visible,
      phoneMoreShown: this.phoneMoreShown,
      chatTitleMenuVisible: this.chatTitleMenuVisible,
      chatBodyMenuVisible: this.chatBodyMenuVisible,
      moduleMenuShown: this.moduleMenuShown,
      messageLiftActive: !!this.messageLift.current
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
    if (entry.category === 'agents') {
      const rows = this.model.directoryReady && this.model.directorySessions.length
        ? this.model.directorySessions
        : this.model.sessions;
      const target = rows.find((row: ResourceRow) =>
        (entry.sessionKey && row.key() === entry.sessionKey) || (entry.sessionId && row.id === entry.sessionId)
      );
      if (target) this.openPickedChat(target);
      return;
    }
    const id = entry.id;
    if (id === 'workspace:persona') {
      this.openSpace('persona');
    } else if (id === 'workspace:agents') {
      this.openSpace('agents');
    } else if (id === 'workspace:inbox') {
      if (this.model.inboxPageVisible()) this.openSpace('inbox');
    } else if (id === 'workspace:todos') {
      if (this.model.todosPageVisible()) this.openSpace('todo');
    } else if (id === 'workspace:knowledge') {
      if (this.model.knowledgePageVisible()) this.openSpace('knowledge');
    } else if (id === 'workspace:health') {
      this.openSpace('health');
    } else if (id === 'workspace:machines') {
      this.routeOverview('resources', 'computers');
    } else if (id === 'workspace:settings') {
      this.openSpace('settings');
    } else if (id === 'action:toggle_workbench') {
      if (this.wide() && this.activeFoldLayout.supportsInspector) this.toggleFoldInspector();
    } else if (id === 'action:workbench_code') {
      if (this.wide() && this.activeFoldLayout.supportsInspector) this.switchFoldWorkbenchTab(1);
    } else if (id === 'action:workbench_machines') {
      if (this.wide() && this.activeFoldLayout.supportsInspector) this.switchFoldWorkbenchTab(2);
    } else if (id === 'action:open_token_usage') {
      this.tokenUsageOpen = true;
    } else if (id === 'action:open_xiaoyi') {
      this.openXiaoYiQuick();
    } else if (id === 'action:toggle_theme') {
      const nextMode = this.environment.dark ? 1 : 2;
      try {
        const saved = await this.model.setAppearance(nextMode);
        if (saved && this.model.appearance === nextMode) this.environment.dark = nextMode === 2;
      } catch (_) {}
    } else if (id === 'action:liveview_preview') {
      if (!this.liveView.enabled) return;
      this.liveView.publishSample('needsYou').then((ok: boolean) => {
        if (!ok) return;
        Haptics.success();
        toastCenter.success(tr('live_view_published_toast'));
      }).catch(() => {});
      this.openSettings('notifications');
    } else if (id === 'action:open_starred') {
      this.starredSheetShown = true;
    } else if (id === 'action:open_archived') {
      this.archivedSheetShown = true;
    } else if (id === 'action:export_chat') {
      this.openChatExport();
    } else if (id === 'action:open_standing_auth') {
      this.standingAuthSheetShown = true;
    } else if (id === 'action:open_full_search') {
      this.fullSearchSheetShown = true;
    } else if (id === 'action:open_all_chats') {
      this.autoChatsSheetShown = true;
    } else if (id === 'action:open_spaces') {
      this.spacesSheetShown = true;
    } else if (id === 'action:open_directions') {
      this.directionsSheetShown = true;
    } else if (id === 'action:open_notifications') {
      this.openInboxHistory();
    } else if (id === 'action:open_push_intercepts') {
      this.pushInterceptsSheetShown = true;
    } else if (id === 'action:open_owner_approval') {
      this.ownerApprovalSheetShown = true;
    } else if (id === 'action:open_storage_map') {
      this.storageUsageRow = undefined;
      this.storageUsageSheetShown = true;
    }
  }
  @Builder quickPaletteButton(diameter: number = PhoneStyle.bar, compactWide: boolean = false) {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(Symbols.search)
        .fontSize(compactWide ? '16vp' : String(Math.round(18 * diameter / PhoneStyle.bar)) + 'vp')
        .fontColor([this.quickPaletteOpen ? Colors.link : Colors.ink])
    }
    .width(diameter)
    .height(diameter)
    .padding(0)
    .flexShrink(0)
    .responseRegion(ButtonStyles.touchRegion(diameter))
    .backgroundColor(
      this.quickPaletteOpen
        ? Colors.selection
        : Colors.styleID === 'glass'
          ? Colors.elevatedGlass
          : Colors.surface
    )
    .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.quickPaletteOpen ? Colors.link : PhoneStyle.floatingBorder(this.environment.dark),
      radius: diameter / 2
    })
    .shadow(PhoneStyle.floatingElevation(this.environment.dark))
    .accessibilityText(tr('quick_palette_title'))
    .bindTips(tr('quick_palette_title'))
    .onClick(() => this.openQuickPalette())
    .id('shell.quick.palette')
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
    this.exportSheetShown = true;
  }
  private openStarredOriginal(star: StarredSnapshot): void {
    this.starredSheetShown = false;
    this.openPickedChat(resolveStarredRowForOpen(star, this.model), star.item_id);
  }
  private async forkCurrentChat(): Promise<void> {
    await runForkCurrentChat(
      this.detailModel,
      (owner, gen, scope, key): boolean => this.detailModel === owner && owner.owns(gen, scope) && owner.selected.key() === key,
      (): string => this.forkSessionTarget,
      (k: string): void => { this.forkSessionTarget = k; },
      (owner, gen, scope): boolean => !!this.detailModel && this.detailModel === owner && owner.owns(gen, scope),
      (row: ResourceRow): void => this.openPickedChat(row)
    );
  }
  @Builder starredSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      StarredMessagesSheet({
        model: this.model,
        onOpenOriginal: (star: StarredSnapshot) => this.openStarredOriginal(star),
        onClose: () => { this.starredSheetShown = false; }
      })
    }
  }
  @Builder exportSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      ChatExportSheet({
        model: this.detailModel,
        onClose: () => { this.exportSheetShown = false; }
      })
    }
  }
  @Builder archivedSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      ArchivedConversationsSheet({
        model: this.model, placementFormFactor: this.placementFormFactor(),
        onOpen: (row: ResourceRow) => {
          this.archivedSheetShown = false;
          this.openPickedChat(row);
        },
        onConversationDeleted: (deletedId: string) => { this.onConversationDeleted(deletedId); },
        onClose: () => { this.archivedSheetShown = false; }
      })
    }
  }
  @Builder standingAuthSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      StandingAuthSheet({
        model: this.model,
        onClose: () => { this.standingAuthSheetShown = false; }
      })
    }
  }
  @Builder fullSearchSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      AssistantSearchSheet({
        model: this.model,
        onOpen: (row: ResourceRow, itemId: string) => {
          this.fullSearchSheetShown = false;
          this.openPickedChat(row, itemId);
        },
        onClose: () => { this.fullSearchSheetShown = false; }
      })
    }
  }
  @Builder autoChatsSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      AutoConversationsSheet({ model: this.model, history: this.sidebarTaskHistory, showDirectionBadges: this.showDirectionBadges,
        onOpen: (row: ResourceRow) => {
          this.autoChatsSheetShown = false;
          this.openPickedChat(row);
        },
        onClose: () => { this.autoChatsSheetShown = false; }
      })
    }
  }
  @Builder tokenUsageSheet() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      TokenUsageSheet({
        model: this.model,
        onClose: () => { this.tokenUsageOpen = false; }
      })
    }
  }
  @Builder spacesSheetContent() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        SpacesSheet({
          model: this.model,
          backRevision: this.spacesSheetBackRevision,
          onCanStepBackChange: (canStepBack: boolean) => { this.spacesSheetCanStepBack = canStepBack; },
          onOpenConversation: (row: ResourceRow) => {
            this.spacesSheetShown = false;
            this.openPickedChat(row);
            if (this.model.connected) this.model.refresh().catch(() => undefined);
          },
          onOpenHomeTerminal: () => { this.spacesSheetShown = false; this.openHomeTerminal(); },
          onClose: () => { this.spacesSheetShown = false; }
        })
      }
    }
  }
  @Builder directionsSheetContent() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        DirectionsSheet({
          model: this.model,
          treeModel: this.sidebarDirectionTree,
          backRevision: this.directionsSheetBackRevision,
          onCanStepBackChange: (canStepBack: boolean) => { this.directionsSheetCanStepBack = canStepBack; },
          onOpenSession: (row: ResourceRow) => {
            this.directionsSheetShown = false;
            this.openPickedChat(row);
          },
          onOpenTask: (taskId: string, title: string) => { void this.openLinkedResource(new ResourceRow(taskId, title, 'todo')); },
          onClose: () => { this.directionsSheetShown = false; }
        })
      }
    }
  }
  private openWeeklyReviewSheet(reviewId: string = '', callId: string = '', autoWalk: boolean = false): void {
    this.weeklyReviewTargetId = reviewId;
    this.weeklyReviewCallId = callId;
    this.weeklyReviewAutoWalk = autoWalk;
    this.weeklyReviewSheetShown = true;
  }
  private isViewingActiveVoiceChat(): boolean {
    if (!this.deviceState.voiceActive) return false;
    if (this.phoneTop !== 'session' && this.phoneTop !== 'conversation' && !this.wide()) return false;
    const row = this.detailModel.selected;
    if (!row) return false;
    const machine = row.machine || (this.detailModel.demo ? 'demo-mac' : '');
    const session = row.session || row.id;
    return this.deviceState.isVoiceBoundTo(machine, session);
  }
  private returnToActiveVoiceChat(): void {
    const machine = this.deviceState.voiceBoundMachine;
    const session = this.deviceState.voiceBoundSession;
    if (!session) return;
    const pool = this.model.conversations.concat(this.model.sessions).concat(this.model.directorySessions);
    const existing = pool.find((r: ResourceRow) =>
      (r.session || r.id) === session && (!machine || !r.machine || r.machine === machine)
    );
    if (existing) {
      this.openPickedChat(existing);
      return;
    }
    const kind = this.deviceState.voiceBoundKind === 'conversation' ? 'conversation' : 'session';
    const fallback = ResourceRow.from(
      Wire.payload(['id', 'session_id', 'machine_id', 'title'], [session, session, machine, this.deviceState.voiceBoundTitle || session]),
      kind
    );
    fallback.machine = machine;
    fallback.session = session;
    this.openPickedChat(fallback);
  }
  @Builder weeklyReviewSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      WeeklyReviewCallSheet({
        model: this.model,
        initialReviewId: this.weeklyReviewTargetId,
        initialCallId: this.weeklyReviewCallId,
        autoWalk: this.weeklyReviewAutoWalk,
        onClose: () => {
          this.weeklyReviewSheetShown = false;
          this.weeklyReviewAutoWalk = false;
        }
      })
    }
  }
  @Builder pushInterceptsSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      PushInterceptsSheet({
        model: this.model,
        onOpenSession: (row: ResourceRow) => {
          this.pushInterceptsSheetShown = false;
          this.openPickedChat(row);
        },
        onOpenTodo: (todoId: string) => {
          this.pushInterceptsSheetShown = false;
          const todo = this.model.todos.find((r: ResourceRow) => r.id === todoId);
          if (todo) this.openLinkedResource(todo);
          else if (this.model.todosPageVisible()) this.openSpace('todo');
        },
        onOpenLink: (url: string) => {
          this.pushInterceptsSheetShown = false;
          this.openReader(url);
        },
        onClose: () => { this.pushInterceptsSheetShown = false; }
      })
    }
  }
  @Builder ownerApprovalSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      OwnerApprovalSheet({
        model: this.model,
        onClose: () => { this.ownerApprovalSheetShown = false; }
      })
    }
  }
  @Builder storageUsageSheetContent() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        StorageUsageSheet({
          model: this.model,
          initialMachine: this.storageUsageRow,
          onClose: () => { this.storageUsageSheetShown = false; }
        })
      }
    }
  }
  private openTerminalsFor(machine?: ResourceRow): void {
    const chosen = machine && machine.id
      ? machine
      : this.model.machines.find((m: ResourceRow): boolean => this.agentMachineOnline(m)) || this.model.machines[0] || new ResourceRow();
    if (!chosen.id) return;
    this.terminalsMachine = chosen;
    this.terminalsSheetOpen = true;
  }
  private openHomeTerminal(machineId: string = ''): void {
    this.homeTerminalMachineId = machineId;
    this.homeTerminalSheetOpen = true;
  }
  private openPhoneConnectorSettings(): void {
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    this.phoneSettingsDepth = -1;
    this.openSettings('phone');
  }
  private async exitDemoMode(): Promise<void> {
    if (this.model.demo && this.model.profile.id) await this.model.forgetProfile(this.model.profile.id).catch(() => {});
  }
  private onConversationDeleted(deletedId: string): void {
    if ((this.detailModel.selected.session || this.detailModel.selected.id) === deletedId) void this.openMain();
  }
  private onMachineRemoved(removedId: string): void {
    if (this.phoneSettingsMachine?.id === removedId) this.phoneSettingsMachine = undefined;
    if (this.terminalsMachine.id === removedId) this.terminalsMachine = new ResourceRow();
    if (this.detailModel.selected.machine === removedId) { this.detailModel.hideConversation(); this.detailModel.selected = new ResourceRow(); }
    if (this.shownName === 'machine_agents' && this.routeRow(this.shownParam).id === removedId) { this.stack.pop(); this.savePath(); }
    if ((this.shownName === 'session' || this.shownName === 'tools') && this.routeRow(this.shownParam).machine === removedId) void this.openMain();
    this.model.refresh().catch(() => {});
  }
  @Builder terminalsSheetContent() {
    WithTheme({ theme: nativeLookTheme(this.look, this.model.style, this.environment.dark), colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT }) {
      ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
        styleID: phoneInterfaceStyleID(this.model.style),
        interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
          this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
        surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
        selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
        TerminalsSheet({
          model: this.model,
          machineId: this.terminalsMachine.id,
          machineTitle: this.terminalsMachine.title || this.terminalsMachine.id,
          onOpenSession: (row: ResourceRow) => {
            this.terminalsSheetOpen = false;
            this.openPickedChat(row);
          },
          onOpenHomeSpace: () => { this.terminalsSheetOpen = false; this.openHomeTerminal(this.terminalsMachine.id); },
          onClose: () => { this.terminalsSheetOpen = false; }
        })
      }
    }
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
          conversationId: this.topicsConversationId || this.detailModel.selected.session || this.detailModel.selected.id,
          onJumpMessage: (itemId: string) => {
            this.topicsSheetShown = false;
            if (itemId) this.openPickedChat(this.detailModel.selected, itemId);
          },
          onOpenTodo: (row: ResourceRow) => {
            this.topicsSheetShown = false;
            this.openLinkedResource(row);
          },
          onClose: () => { this.topicsSheetShown = false; }
        })
      }
    }
  }
  @Builder navigationOrderSheetContent() {
    LookSheetScope({ model: this.model, look: this.look, env: this.environment }) {
      NavigationOrderSheet({
        model: this.model,
        onClose: () => { this.navigationOrderSheetShown = false; }
      })
    }
  }
  private phoneBottomBarRoom(): number { return !this.wide() ? computePhoneBottomBarRoomVp(this.look.phoneNavigation, this.environment.keyboardHeightPx, false) : 0; }
  private toastBottomOffset(): number {
    const ui = this.getUIContext();
    const keyboardVp = this.environment.keyboardHeightPx > 0 ? ui.px2vp(this.environment.keyboardHeightPx) : 0;
    const safeBottomVp = this.environment.safeBottomPx > 0 && this.environment.windowHeightPx > 0
      ? Math.max(0, ui.px2vp(this.environment.windowHeightPx - this.environment.safeBottomPx))
      : 0;
    return computeToastBottomOffsetVp(keyboardVp, safeBottomVp, this.phoneBottomBarRoom());
  }
  private dismissTopOverlay(): boolean {
    if (this.extensionConversation.visible) { this.extensionConversation.dismiss(); return true; }
    if (this.directionPermissionsVisible) { this.directionPermissionsVisible = false; return true; }
    if (this.messageLift.dismiss() || this.closeForwardNavigation()) return true;
    if (this.chatTitleMenuVisible || this.chatBodyMenuVisible) { this.dismissChatActions(); return true; }
    if (this.moduleMenuShown) { this.moduleMenuShown = false; return true; }
    if (this.shortcutHudOpen) { this.shortcutHudOpen = false; return true; }
    if (this.quickPaletteOpen) { this.quickPaletteOpen = false; return true; }
    if (this.starredSheetShown) { this.starredSheetShown = false; return true; }
    if (this.exportSheetShown) { this.exportSheetShown = false; return true; }
    if (this.archivedSheetShown) { this.archivedSheetShown = false; return true; }
    if (this.standingAuthSheetShown) { this.standingAuthSheetShown = false; return true; }
    if (this.fullSearchSheetShown) { this.fullSearchSheetShown = false; return true; }
    if (this.phoneMoreShown) { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; return true; }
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
    if (this.urgentCalls.overlayVisible) {
      if (this.urgentCalls.phase === 'ringing') this.urgentCalls.declineCall().catch(() => {});
      else this.urgentCalls.minimize();
      return true;
    }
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
    if (this.activityVisible) { this.activityVisible = false; this.activityRow = undefined; return true; }
    if (this.readerShown) { this.readerShown = false; return true; }
    if (this.showSheet) {
      if (this.sheetKind === 'newagent' && this.agentPanel) this.closeAgentPanel();
      else if (!this.creatingAgent) this.showSheet = false;
      return true;
    }
    if (this.chatSearchShown) { this.chatSearchShown = false; return true; }
    if (this.agentSearching || this.projectSearching) {
      this.agentSearching = false;
      this.projectSearching = false;
      this.dismissSearchRevision++;
      return true;
    }
    if (this.phoneSettingsShown) {
      if (this.phoneSettingsPage) this.backPhoneSetting();
      else { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; }
      return true;
    }
    if (this.spacesShown) {
      if (this.drawerSearching) this.drawerSearching = false;
      else this.spacesShown = false;
      return true;
    }
    if (this.showFoldInspector()) { this.setFoldInspectorOpen(false); return true; }
    return false;
  }
  private persistFoldWorkbenchTab(tab: number): void {
    const l = this.activeFoldLayout; this.foldWorkbenchTab = tab; this.model.continuationWorkbenchTab = tab;
    if (l.supportsInspector) { this.workstationLayout = applyInspectorTabForPosture(this.workstationLayout, l.posture, tab); if (!this.workstationHydrated) this.workstationDirty.inspectorTabs[l.posture] = true; this.persistWorkstationLayout(); }
  }
  private switchFoldWorkbenchTab(tab: number): void {
    Haptics.selection(); if (!this.showFoldInspector()) this.setFoldInspectorOpen(true);
    this.persistFoldWorkbenchTab(tab); this.model.continuationWorkbenchTab = tab; this.foldWorkbenchTabSignal++;
  }
  private handleFoldKeyEvent(event: KeyEvent): void {
    if (event.type !== KeyType.Down || !this.model.profile.id) return;
    const keyName = this.keyNameForShortcut(event);
    const ctrlOrMeta = this.isCtrlOrMetaPressed(event);
    const shift = this.isShiftPressed(event);
    const alt = this.isAltPressed(event);
    const supportsInspector = this.wide() && this.activeFoldLayout.supportsInspector;
    const legacyAction = resolveFoldShortcut(keyName, ctrlOrMeta, supportsInspector);
    const foldAction = resolveFoldKeyboardShortcut(keyName, ctrlOrMeta, supportsInspector);
    const textInputFocused = this.environment.hasActiveTextInput || this.agentSearching || this.projectSearching || this.drawerSearching || this.showSheet;
    const globalAction = resolveGlobalShortcut({
      key: keyName,
      ctrlOrMeta: ctrlOrMeta,
      shift: shift,
      alt: alt,
      supportsInspector: supportsInspector,
      textInputFocused: textInputFocused,
      paletteOpen: this.quickPaletteOpen,
      listActive: this.isListShortcutContextActive()
    });
    const action = globalAction !== 'none' ? globalAction : foldAction;
    if (action === 'none' && legacyAction === 'none') return;
    if (action === 'toggle_shortcut_hud') {
      this.toggleShortcutHud();
      event.stopPropagation();
    } else if (action === 'cycle_pane_next' || action === 'cycle_pane_prev') {
      if (this.wide()) {
        this.cycleFocusedWorkstationPane(action === 'cycle_pane_next' ? 1 : -1);
        event.stopPropagation();
      }
    } else if (action === 'list_next') {
      this.dispatchActiveListShortcut('next');
      event.stopPropagation();
    } else if (action === 'list_prev') {
      this.dispatchActiveListShortcut('prev');
      event.stopPropagation();
    } else if (action === 'list_done') {
      this.dispatchActiveListShortcut('done');
      event.stopPropagation();
    } else if (action === 'list_primary') {
      this.dispatchActiveListShortcut('primary');
      event.stopPropagation();
    } else if (action === 'list_select_all') {
      this.dispatchActiveListShortcut('select_all');
      event.stopPropagation();
    } else if (action === 'local_search') {
      this.dispatchActiveListShortcut('search');
      event.stopPropagation();
    } else if (action === 'open_palette') {
      this.openQuickPalette();
      event.stopPropagation();
    } else if (action === 'search') {
      Haptics.selection();
      this.showAllChats(this.peer() === 1 || this.projectPlace());
      event.stopPropagation();
    } else if (action === 'new_chat') {
      Haptics.tap();
      this.startFromPlace();
      event.stopPropagation();
    } else if (action === 'toggle_inspector') {
      this.toggleFoldInspector();
      event.stopPropagation();
    } else if (action === 'workbench_pulse') {
      this.switchFoldWorkbenchTab(0);
      event.stopPropagation();
    } else if (action === 'workbench_code') {
      this.switchFoldWorkbenchTab(1);
      event.stopPropagation();
    } else if (action === 'workbench_machines') {
      this.switchFoldWorkbenchTab(2);
      event.stopPropagation();
    } else if (action === 'open_xiaoyi') {
      Haptics.tap();
      this.openXiaoYiQuick();
      event.stopPropagation();
    } else if (action === 'next_unread') {
      this.stepFoldRelay(1);
      event.stopPropagation();
    } else if (action === 'prev_unread') {
      this.stepFoldRelay(-1);
      event.stopPropagation();
    } else if (action === 'dismiss') {
      if (this.dismissTopOverlay()) {
        event.stopPropagation();
      } else if (this.isListShortcutContextActive()) {
        this.dispatchActiveListShortcut('escape');
      }
    }
  }
  private filtered(): ResourceRow[] {
    return this.model.sessions.filter((row: ResourceRow) =>
      (!this.query || (row.title + ' ' + row.path + ' ' + row.machine).toLowerCase().includes(this.query.toLowerCase())) &&
      (this.filter === 0 || this.filter === 1 && row.state === 'needs_you' || this.filter === 2 && row.state === 'working'));
  }
  private hideAgentTitle(): boolean {
    const epoch = this.visibilityEpoch;
    const ratio = this.rowVisibility.get(this.model.scope() + this.model.selected.key()) || 0;
    return this.detailModel === this.model && this.model.section === 1 && this.wide() && !this.rail() && this.model.selected.kind === 'session' && ratio >= 0.99;
  }
  private openReader(address: string, manager: string = ''): void {
    if (isPhoneConnectorSettingsLink(address)) { this.openPhoneConnectorSettings(); return; }
    const historyRoute = parseInboxHistoryRoute(address);
    if (historyRoute) {
      if (historyRoute.tab === 'history') this.openInboxHistory(historyRoute.focus || ''); else this.openSpace('inbox');
      return;
    }
    const xiaoYiRoute = parseXiaoYiUri(address);
    if (xiaoYiRoute) {
      if (xiaoYiRoute.dest === 'inbox_history') { this.openInboxHistory(xiaoYiRoute.focus || ''); return; }
      if (xiaoYiRoute.dest === 'inbox') { this.openSpace('inbox'); return; }
      if (!xiaoYiRoute.manager && manager) xiaoYiRoute.manager = manager;
      this.model.pendingXiaoYiRoute = JSON.stringify(xiaoYiRoute); this.consumeXiaoYiRoute(); return;
    }
    const cardRow = assistantCardResource(address, this.model.profile.id,
      manager || this.model.selected.manager || this.model.profile.manager, this.model.sessions.concat(this.model.conversations));
    if (cardRow) {
      if (!cardRow.title) cardRow.title = tr(cardRow.kind === 'todo' ? 'todos' : cardRow.kind === 'knowledge' ? 'knowledge' : cardRow.kind === 'conversation' ? 'main_chat' : 'agents');
      void this.openLinkedResource(cardRow); return;
    }
    const safe = readerLink(address);
    if (safe) { this.readerAddress = safe; this.readerTitle = readerHost(safe); this.readerShown = true; }
  }
  @Builder spacesSheetContentSystem() { SystemThemeScope() { this.spacesContent() } }
  @Builder inChatScreenSheetSystem() { SystemThemeScope() { this.inChatScreenPanelContent(true) } }
  @Builder readerContent() { SystemThemeScope() { LinkReader({ address: this.readerAddress, onHost: (host: string) => this.readerTitle = host }) } }
  private openSheet(kind: string, connectionStart: string = 'password', pairingAddress: string = ''): void {
    this.navigationIntent++;
    if (kind === 'connect') {
      this.pairingRevision++;
      this.scanRevision++;
      this.clearPairTransport();
      this.scanning = false;
      this.address = pairingAddress;
      this.pairCode = '';
      this.model.error = '';
      this.pairManually = connectionStart === 'manual';
      this.pairByPassword = connectionStart === 'password';
      this.passwordAuthorizing = false;
      phonePasswordLogin.cancel();
    }
    this.readerShown = false;
    if (kind === 'newagent') { this.prepareAgent(); return; }
    this.sheetKind = kind;
    this.showSheet = true;
  }
  private compactPairing(): boolean { return isCompactPairingSheet(this.sheetKind, this.wide()); }
  private usesCustomSheetHeader(): boolean { return usesCustomSheetHeader(this.sheetKind, this.wide()); }
  private sheetTitle(): string { return tr(resolveSheetTitleKey(this.sheetKind)); }
  @Builder sheetContent() { SystemThemeScope() {
    if (this.sheetKind === 'tour') HubDemoVideo({ onDemo: () => { this.showSheet = false; this.model.useDemo(); }, onClose: () => { this.showSheet = false; } })
    else if (this.sheetKind === 'hub') this.workspaceSheet()
    else if (this.sheetKind === 'newagent') this.newAgentForm()
    else if (this.compactPairing() && this.editingPairSsh) {
      PairingSshForm({ draft: this.pairSsh, hubAddress: this.address, onDone: () => { this.editingPairSsh = false; },
        onClose: () => { this.editingPairSsh = false; } })
    } else if (this.compactPairing()) {
      PhonePairingForm({ password: this.pairByPassword, manual: this.pairManually, address: this.address,
        code: this.pairCode, busy: this.model.busy || this.scanning || this.confirmingScan || this.passwordAuthorizing, error: this.model.error ? trError(this.model.error) : '',
        accessExpanded: this.pairAccessExpanded, accessID: this.pairAccessID,
        accessSecret: this.pairAccessSecret, sshLabel: this.pairSsh.label, sshPolicy: this.pairSsh.configuration.routePolicy,
        onAccessExpanded: (value: boolean) => { this.pairAccessExpanded = value; },
        onAccessID: (value: string) => { this.pairAccessID = value; this.pairSsh.cancelAttempt(); },
        onAccessSecret: (value: string) => { this.pairAccessSecret = value; this.pairSsh.cancelAttempt(); },
        onSsh: () => { this.pairSsh.cancelAttempt(); this.editingPairSsh = true; },
        onAddress: (value: string) => { this.address = value; this.pairSsh.cancelAttempt(); }, onCode: (value: string) => { this.pairCode = value; },
        onPassword: (value: boolean) => {
          if (this.pairByPassword !== value) {
            this.pairingRevision++; this.scanRevision++; phonePasswordLogin.cancel();
            this.pairByPassword = value; this.pairSsh.cancelAttempt(); this.model.error = ''; this.passwordAuthorizing = false; this.scanning = false; this.confirmingScan = false;
          }
        },
        onManual: () => { this.scanRevision++; this.confirmingScan = false; this.scanning = false; this.pairManually = true; },
        onPhoto: () => this.choosePairingPhoto(), onScanned: (value: string) => this.confirmScannedPairing(value),
        onClose: () => { this.showSheet = false; },
        onConnect: () => { if (this.pairByPassword) this.passwordConnect(); else this.connect(); } })
    } else this.pairingForm()
  } }
  @Monitor('environment.foldStatus', 'environment.foldDisplayMode', 'environment.windowWidthPx', 'environment.windowHeightPx')
  foldEnvironmentChanged(): void {
    this.updateBreakpoint();
  }
  private updateBreakpoint(): void {
    const ui = this.getUIContext();
    this.breakpoint = ui.getWindowWidthBreakpoint();
    const candidateBpWide = this.breakpoint === WidthBreakpoint.WIDTH_LG || this.breakpoint === WidthBreakpoint.WIDTH_XL;
    if (this.environment.windowWidthPx > 0) this.foldWindowWidthVp = ui.px2vp(this.environment.windowWidthPx);
    if (this.environment.windowHeightPx > 0) this.foldWindowHeightVp = ui.px2vp(this.environment.windowHeightPx);
    this.environment.syncPosture(this.foldWindowWidthVp || this.phoneWidth, this.foldWindowHeightVp || this.phoneHeight, Number(this.breakpoint));
    const candidate = this.foldLayout;
    hilog.info(0x0000, 'PersonaLayout', 'widthBreakpoint=%{public}s posture=%{public}s wide=%{public}s',
      String(this.breakpoint), candidate.posture, String(isWideShell(candidateBpWide, candidate.navigationMode)));
    this.postureStabilizer.submit(candidate, this.effectiveWindowWidthVp(), (nextLayout: FoldAdaptiveLayout) => {
      const prevWide = this.lastCommittedWide; const nextWide = isWideShell(candidateBpWide, nextLayout.navigationMode);
      const captured = this.lastFoldPosture && this.lastFoldPosture !== nextLayout.posture
        ? this.coverContinuity.capture(this.model.scope(), this.detailModel.selected?.key() || this.model.selected?.key() || '', this.detailModel.draft || '', '', 0, this.foldWorkbenchTab, this.focusedPane, this.lastFoldPosture)
        : null;
      this.committedFoldLayout = nextLayout; this.committedBpWide = candidateBpWide; this.lastCommittedWide = nextWide;
      const plan = planPostureTransition({ previousPosture: this.lastFoldPosture, nextLayout, workstation: this.workstationLayout, oldWide: prevWide, nextWide, currentInspectorOpen: this.foldInspectorOpen, currentInspectorUserToggled: this.foldInspectorUserToggled, currentInspectorTab: this.foldWorkbenchTab, currentCollapsed: this.collapsed, currentInspectorCollapsedRail: this.foldInspectorCollapsedRail, hasProfile: !!this.model.profile.id, narrowFullscreen: this.narrowFullscreen });
      this.applyPostureTransitionPlan(plan);
      if (prevWide !== nextWide && nextWide && this.model.section === 1 && this.stack.size() === 0 && this.model.sessions.length) {
        const restored = captured !== null ? this.coverContinuity.restore(this.model.scope(), nextLayout.posture, this.workstationLayout) : null;
        const pickKey = resolveFoldTargetKey(this.model.sessions.map((row: ResourceRow) => row.key()), this.model.selected.key(), restored ? restored.snapshot.selectedKey : '');
        this.openRow(this.model.sessions.find((row: ResourceRow) => row.key() === pickKey) || this.model.sessions[0]);
      }
    }, candidateBpWide);
  }
  private bindDeviceOwner(model: ClientModel): void {
    bindIndexDeviceAndUrgentCalls(
      this.getUIContext(),
      model,
      (reviewId: string, callId: string, autoStart?: boolean): void => this.openWeeklyReviewSheet(reviewId, callId, autoStart),
      (id: string): void => this.onConversationDeleted(id)
    );
  }
  private restoreDeviceOwner(owner: ClientModel): void { if (deviceFeatures.boundTo(owner)) this.bindDeviceOwner(this.model); }
  private finishDocScan(uris: string[], expectedGeneration?: number): void {
    if (expectedGeneration !== undefined && expectedGeneration !== this.docScanGeneration) {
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
  @Builder docScannerSheet() {
    IndexDocScannerModal({
      docScanType: this.docScanType,
      docScanMaxPages: this.docScanMaxPages,
      scanGeneration: this.docScanGeneration,
      onFinish: (uris: string[], expectedGen: number): void => this.finishDocScan(uris, expectedGen)
    })
  }
  private async handleClipboardOfferSend(): Promise<void> {
    const machineName = this.clipboardOffer.activeOffer?.machineName || '';
    const sent = await this.clipboardOffer.sendOfferToMachine(this.model);
    if (sent) {
      toastCenter.success(tr('clipboard_offer_sent_toast').replace('{machine}', machineName));
    } else {
      toastCenter.error(tr('clipboard_offer_send_failed'));
    }
  }
  private async handleClipboardOfferInsert(): Promise<void> {
    const text = await this.clipboardOffer.insertOfferIntoChat();
    if (text) {
      this.detailModel.insertDraftText(text);
      toastCenter.success(tr('clipboard_offer_inserted_toast'));
    }
  }
  // The app's look is ArkUI's default theme, not a WithTheme around the page: a scope records every component first
  // rendered inside it until the scope is destroyed, so one around the app grew until the JS heap ran out (#30971).
  @Computed get rootTheme(): CustomTheme { return nativeLookTheme(this.look, this.model.style, this.environment.dark); }
  @Monitor('rootTheme') rootThemeChanged(): void { ThemeControl.setDefaultTheme(this.rootTheme); }
  aboutToAppear(): void {
    ThemeControl.setDefaultTheme(this.rootTheme);
    this.sidebarMounted = true;
    this.derivedSidebar = isSidebarDerivedNavEnabled();
    this.unsubscribeSidebar = subscribeSidebarDerivedNav((enabled: boolean) => { this.derivedSidebar = enabled; this.derivedFilter = 0; });
    this.sidebarDirectionTree.bind(this.model);
    this.unsubscribeConversationTree = this.look.subscribeSidebarConversationTree((): void => {
      this.sidebarDirectionTree.preferenceChanged();
      this.syncConversationRows();
    });
    this.syncConversationRows(); this.getUIContext().setKeyboardAvoidMode(KeyboardAvoidMode.RESIZE); this.updateBreakpoint(); this.consumePairingLink(); this.restoreScope(); this.consumeNotification(); this.settingsV2Store.sync(this.model);
    void this.hydrateWorkstationLayout();
    this.bindDeviceOwner(this.model);
    this.applications.bind(this.model); this.applications.refresh();
    this.notificationsStore.configure(this.model);
    this.activeRecordings.configure(this.model);
    const host = this.getUIContext().getHostContext();
    this.clipboardOffer.initialize(host).catch(() => {});
    this.docScanHandler = (request: DocumentScanRequest): Promise<string[]> => {
      if (this.docScanResolve) this.cancelActiveDocScan();
      const nextGen = ++this.docScanGeneration;
      this.docScanMaxPages = request.maxPages;
      this.docScanType = request.docType;
      return new Promise<string[]>((resolve) => {
        this.docScanResolve = (uris: string[]) => {
          if (nextGen !== this.docScanGeneration && uris.length > 0) {
            resolve([]);
            return;
          }
          resolve(uris);
        };
        this.docScanSheetOpen = true;
      });
    };
    documentScanBridge.registerInteractiveScanner(this.docScanHandler, () => this.cancelActiveDocScan());
  }
  aboutToDisappear(): void {
    this.postureStabilizer.dispose();
    this.sidebarMounted = false;
    this.unsubscribeSidebar?.(); this.unsubscribeSidebar = undefined;
    this.unsubscribeConversationTree?.(); this.unsubscribeConversationTree = undefined;
    this.conversationGroupActions.close(); this.sidebarDirectionTree.close();
    this.cancelActiveDocScan(); documentScanBridge.clearInteractiveScanner(this.docScanHandler); this.docScanHandler = undefined; this.finishComputerFullscreen(); this.clearPairTransport(); phonePasswordLogin.cancel(); if (this.assistantStatusTimer !== -1) clearInterval(this.assistantStatusTimer); this.agentWorkspace.hide(); this.applications.dispose(); this.extensionConversation.dispose(); this.notificationsStore.dispose(); this.activeRecordings.dispose(); this.sessionReviewMenu.dispose(); this.dismissChatActions();
  }
  private async hydrateWorkstationLayout(): Promise<void> {
    if (this.workstationHydrated || this.workstationHydrating) return;
    this.workstationHydrating = true; let raw = '';
    try { raw = await this.model.loadView(WORKSTATION_LAYOUT_STORAGE_KEY); } catch (_) { this.workstationHydrating = false; return; }
    this.workstationHydrating = false; if (!this.sidebarMounted) return;
    const wasDirty = hasAnyWorkstationDirty(this.workstationDirty); const l = this.activeFoldLayout;
    const openDirty = !!this.workstationDirty.inspectorOpen[l.posture]; const tabDirty = !!this.workstationDirty.inspectorTabs[l.posture];
    if (raw) this.workstationLayout = mergeWorkstationLayoutHydration(deserializeWorkstationLayout(raw), this.workstationLayout, this.workstationDirty);
    this.workstationHydrated = true; if (wasDirty) this.persistWorkstationLayout();
    if (raw && l.supportsInspector && (!openDirty || !tabDirty)) {
      const nextWide = this.wide();
      const plan = planPostureTransition({ previousPosture: '', nextLayout: l, workstation: this.workstationLayout, oldWide: nextWide, nextWide, currentInspectorOpen: this.foldInspectorOpen, currentInspectorUserToggled: openDirty ? this.foldInspectorUserToggled : false, currentInspectorTab: this.foldWorkbenchTab, currentCollapsed: this.collapsed, currentInspectorCollapsedRail: this.foldInspectorCollapsedRail, hasProfile: !!this.model.profile.id, narrowFullscreen: this.narrowFullscreen });
      this.lastCommittedWide = nextWide;
      this.applyPostureTransitionPlan(reconcileHydrationPlan(plan, openDirty, tabDirty, { inspectorOpen: this.foldInspectorOpen, inspectorUserToggled: this.foldInspectorUserToggled, inspectorTab: this.foldWorkbenchTab, collapsed: this.collapsed, inspectorCollapsedRail: this.foldInspectorCollapsedRail }));
    }
  }
  @Monitor('model.profile', 'model.connected', 'model.features') applicationOwnerChanged(): void {
    this.reconcileInspectorRailForProfile(); void this.hydrateWorkstationLayout();
    this.applications.bind(this.model); this.applications.connectionChanged();
    this.notificationsStore.configure(this.model);
    this.activeRecordings.configure(this.model);
  }
  @Monitor('model.todos', 'model.machines') notificationsDestinationChanged(): void {
    this.notificationsStore.refreshDestinations(this.model);
  }
  @Monitor('model.profile') scopeChanged(): void { this.reconcileInspectorRailForProfile(); if (this.activeScope !== this.model.scope()) { this.coverContinuity.clear(); this.extensionConversation.dismiss(); this.closeInChatScreen(); this.floatWindow.reconcileScope(this.model.scope(), this.model.profile.id, this.model.connected || this.model.demo).catch(() => {}); this.tokenUsageOpen = false; this.quickPaletteOpen = false; this.shortcutHudOpen = false; this.hoverDecisions.clear(); this.pendingDropTargetKey = ''; this.pendingDropSnippet = ''; this.pendingDropNotice = ''; this.resetInboxTabToInbox(); this.weeklyReviewSheetShown = false; this.weeklyReviewAutoWalk = false; if (this.urgentCalls.hasActiveCall()) this.urgentCalls.hangUp().catch(() => {}); this.pushInterceptsSheetShown = false; this.standingAuthSheetShown = false; this.homeTerminalSheetOpen = false; this.agentSharingSheetOpen = false; this.webPublishSheetOpen = false; this.speechSetupSheetOpen = false; this.fullSearchSheetShown = false; this.autoChatsSheetShown = false; this.chatForward.end(); this.chatForward.clearNew(); this.pendingSearchHit = ''; this.pendingSearchTarget = ''; this.chatSearchShown = false; this.drawerSearching = false; this.phoneSettingsMachine = undefined; this.phoneSettingsQuery = ''; this.phoneSettingsTrail = []; this.phoneSettingsShown = false; this.phoneSettingsDepth = -1; this.pendingInboxHandoff = ''; this.projectCatalog.clear(); this.agentWorktree = undefined; this.pickedAgentTree = ''; this.agentWorkspace.hide(); this.spacesShown = false; this.dismissChatActions(); this.showSheet = false; this.agentFormRevision++; this.creatingAgent = false; this.agentTodo = undefined; this.readerShown = false; this.readerAddress = ''; this.readerTitle = ''; this.detailModel.hideConversation(); this.detailModel = this.model; this.chatReady = false; this.detailRoute = ''; this.routeRevision++; this.bindDeviceOwner(this.model); } this.syncConversationRows(); this.restoreScope(); this.notificationsStore.configure(this.model); this.activeRecordings.configure(this.model); this.settingsV2Store.sync(this.model); deviceFeatures.context(); }
  @Monitor('model.assistantSettingsRevision') assistantSettingsRevisionChanged(): void { this.settingsV2Store.sync(this.model); }
  @Monitor('phoneSettingsShown') phoneSettingsShownChanged(): void { if (this.phoneSettingsShown) this.settingsV2Store.sync(this.model); }
  @Monitor('desktopStatusBar.quickCommandSignal') desktopQuickCommandTriggered(): void {
    if (!this.model.profile.id || !this.model.ready) return;
    if (this.quickPaletteOpen) {
      this.quickPaletteOpen = false;
      return;
    }
    this.openQuickPalette();
  }
  @Monitor('desktopStatusBar.detachCodeSignal') desktopDetachCodeTriggered(): void {
    if (!this.model.profile.id || !this.model.ready) return;
    if (this.canPopOutWindowNow() && this.detailModel.selected?.kind === 'session' && this.detailModel.selected?.machine) {
      void this.togglePopOutWindow('code');
      return;
    }
    if (this.canDetachCodeNow()) {
      this.handleCodeDetachToggle();
    }
  }
  @Monitor('floatWindow.codeSubWindowOpen') floatCodeWindowChanged(): void { this.desktopStatusBar.setCodeDetached(this.floatWindow.codeSubWindowOpen || this.workstationLayout.codeDetached); }
  private dropOverflowToast: OverflowToastTracker = new OverflowToastTracker(); private tryDrainPendingDrops(notifyOnFull: boolean = true): void { const owner = this.detailModel; const sel = owner.selected; if (!owner.profile.id || !owner.isChat() || owner.draftLoading || !owner.canCompose() || !sel) return; const scope = owner.scope(), hubId = owner.profile.id, machine = sel.machine || '', session = sel.session || sel.id || ''; const res = this.floatWindow.drainFittingDropsForMain(scope, hubId, machine, session, owner.draft, Tokens.maxMessage); if (res.mergedCount > 0) owner.updateDraft(res.nextDraft); if (this.dropOverflowToast.shouldNotify(scope, hubId, machine, session, res.overflowKey, notifyOnFull)) toastCenter.info(tr('composer_drop_limit_reached')); }
  @Monitor('floatWindow.syncRevision') floatSyncRevisionChanged(): void { this.tryDrainPendingDrops(true); }
  @Monitor('detailModel.draft') onDraftSpaceChanged(): void { if (this.floatWindow.syncHub.pendingDropCount > 0) this.tryDrainPendingDrops(false); }
  @Monitor('model', 'model.profile', 'model.connected')
  directionTreeOwnerChanged(): void { if (this.sidebarMounted) this.sidebarDirectionTree.bind(this.model); }
  @Monitor('model.conversations', 'model.mainId', 'model.mainMachineId', 'model.sidebarConfig', 'model.conversationOrder', 'model.connected', 'spacesShown', 'breakpoint', 'collapsed', 'sidebarTaskHistory.revision',
    'sidebarDirectionTree.directionTree', 'sidebarDirectionTree.directionTreeConversationHomes', 'model.assistantSettingsRevision', 'conversationGroupActions.groups', 'conversationGroupActions.busy', 'conversationGroupActions.editor', 'derivedSidebar', 'derivedFilter') conversationsChanged(): void { this.syncConversationRows(); }
  @Monitor('model.appearance') appearanceChanged(): void {
    this.getUIContext().getHostContext()?.getApplicationContext().setColorMode(this.model.appearance === 1 ? ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT : this.model.appearance === 2 ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_NOT_SET);
    if (this.model.appearance === 1) this.environment.dark = false;
    else if (this.model.appearance === 2) this.environment.dark = true;
  }
  @Monitor('detailModel.connected') chatMenuConnectionChanged(): void {
    if (!this.detailModel.connected && (this.chatTitleMenuVisible || this.chatBodyMenuVisible)) this.dismissChatActions();
    if (!this.detailModel.connected && !this.detailModel.demo) {
      this.floatWindow.reconcileScope(this.detailModel.scope(), this.detailModel.profile.id, false).catch(() => {});
    }
  }
  @Monitor('detailModel', 'detailModel.selected', 'detailModel.connected', 'shownName') inChatScreenContextChanged(): void {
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
  @Monitor('model.connected') connectionChanged(): void { if (!this.model.connected && !this.model.demo) { this.floatWindow.reconcileScope(this.model.scope(), this.model.profile.id, false).catch(() => {}); } this.settingsV2Store.sync(this.model); if (this.model.section === 4 || this.model.section === 1 && this.agentWorkspace.groupingMode === 'repo') this.projectCatalog.refresh(this.model); deviceFeatures.context(); this.notificationsStore.configure(this.model); this.activeRecordings.configure(this.model); if (this.model.connected) this.urgentCalls.refreshLiveCalls(this.model).catch(() => {}); if (this.model.connected && this.shownName && this.activeChild === this.childKey(this.shownName, this.shownParam)) this.restoreTarget(this.shownName, this.shownParam); }
  @Monitor('model.forgottenEpoch') forgetNavigation(): void {
    for (const key of this.paths.keys()) if (isHubStateKey('view:' + key, this.model.forgottenProfile)) this.paths.delete(key);
    this.rowVisibility.clear(); this.visibilityEpoch++;
  }
  private async restoreScope(): Promise<void> {
    const scope = this.model.scope(); if (scope === this.activeScope) return;
    this.activeScope = scope; this.stack = this.paths.get(scope + ':' + this.model.section) || new NavPathStack(); this.navigationRestoredScope = ''; this.rowVisibility.clear(); const epoch = ++this.restoring, intent = this.navigationIntent; this.syncPhonePath();
    let view: Record<string, Object>;
    try { view = Wire.parse(await this.model.loadView('navigation')); }
    catch (_) { if (epoch === this.restoring && scope === this.model.scope()) { this.activeScope = ''; this.model.error = 'cache_unavailable'; } return; }
    if (epoch !== this.restoring || scope !== this.model.scope()) return;
    if (intent === this.navigationIntent) this.model.section = Math.max(0, Math.min(11, Wire.number(view, 'section')));
    Wire.rows(view, 'tabs').forEach((tab: Record<string, Object>) => {
      const key = scope + ':' + Wire.number(tab, 'index');
      if (!this.paths.has(key)) { const stack = new NavPathStack();
        Wire.rows(tab, 'routes').forEach((route: Record<string, Object>, index: number) => {
          const name = Wire.text(route, 'name'); let param = Wire.text(route, 'param');
          if (index === 0 && ['session', 'conversation'].includes(name)) { const row = this.routeRow(param), data = row.data(); data['navigation_root'] = true; row.raw = JSON.stringify(data); param = JSON.stringify(row); }
          stack.pushPath({ name: name, param: param }, false);
        });
        this.paths.set(key, stack);
      }
    });
    this.stack = this.paths.get(scope + ':' + this.model.section) || new NavPathStack();
    this.paths.set(scope + ':' + this.model.section, this.stack); this.syncPhonePath();
    this.navigationRestoredScope = scope;
    if (this.meetingServices.pendingOpen && this.model.ready) { this.consumeMeetingReminder(); return; }
    if (this.model.projectsRequested && this.model.ready) { this.consumeProjectLaunch(); return; }
    if (this.model.pendingXiaoYiRoute && this.model.ready) { this.consumeXiaoYiRoute(); return; }
    if (this.model.ready && typeof this.model.hasPendingShareHandoff === 'function' && this.model.hasPendingShareHandoff()) { this.consumeShareHandoff(); return; }
    if (this.model.pendingContinuation && this.model.ready) { this.consumeContinuation(); return; }
    if (intent !== this.navigationIntent) this.savePath();
    if (this.model.section === 2 && !this.model.inboxPageVisible() || this.model.section === 5 && !this.model.todosPageVisible() || this.model.section === 6 && !this.model.knowledgePageVisible()) {
      this.openSpace('persona');
      return;
    }
    if (!this.stack.size() && this.model.section === 0 && this.model.startPageKey && this.model.startPageKey !== 'persona') {
      if (this.model.startPageKey.startsWith('p:')) {
        const rest = this.model.startPageKey.slice(2);
        const slash = rest.indexOf('/');
        const extId = slash > 0 ? rest.slice(0, slash) : '';
        const uiId = slash > 0 && slash < rest.length - 1 ? rest.slice(slash + 1) : '';
        if (extId && uiId && !isHubPageHidden(this.model.startPageKey, this.model.sidebarConfig, this.model.demo) &&
          this.applications.allows(this.model.profile.id, this.model.profile.manager, extId, uiId)) {
          this.ensureMainDestination();
          this.openExtension(this.model, extId, uiId, uiId, '', Wire.payload([], []), extId, uiId);
          return;
        }
      }
      const startSpace = harmonySpaceForPageKey(this.model.startPageKey);
      if (startSpace && startSpace !== 'persona' &&
        !isCanonicalPageHidden(this.model.startPageKey, this.model.sidebarPagesConfig(), parseHiddenHubPages(this.model.sidebarConfig), this.model.demo)) {
        if (startSpace === 'notifications') {
          this.openInboxHistory();
          return;
        }
        if (startSpace === 'token_usage') {
          this.openSpace('resources');
          return;
        }
        if (['agents', 'inbox', 'projects', 'todo', 'knowledge', 'health', 'devices', 'schedules', 'recordings', 'applications', 'overview', 'resources'].includes(startSpace)) {
          this.openSpace(startSpace);
          return;
        }
      }
    }
    if (this.model.section === 2 && !this.stack.size()) this.openResources('inbox');
    else if (this.model.section === 3 && !this.stack.size()) this.openSettingsRoot();
    else if (this.model.section === 4) this.projectCatalog.refresh(this.model);
    else if (this.model.section >= 5 && !this.stack.size()) this.showPlaceRoot(this.model.section);
    else this.ensureMainDestination();
  }
  @Monitor('model.sidebarConfig', 'model.demo') hiddenPagesChanged(): void {
    const viewingInbox = this.model.section === 2 || this.phoneTop === 'inbox' || this.phoneTop === 'resources' && this.phoneParam === 'inbox';
    const viewingTodos = this.model.section === 5 || this.phoneTop === 'todo' || this.phoneTop === 'resources' && this.phoneParam === 'todo';
    const viewingKnowledge = this.model.section === 6 || this.phoneTop === 'knowledge' || this.phoneTop === 'knowledge_meetings' || this.phoneTop === 'resources' && this.phoneParam === 'knowledge';
    if (viewingInbox && !this.model.inboxPageVisible() || viewingTodos && !this.model.todosPageVisible() || viewingKnowledge && !this.model.knowledgePageVisible()) {
      this.openSpace('persona');
    }
  }
  @Monitor('model.pairingLink') pairingChanged(): void { this.consumePairingLink(); }
  @Monitor('model.notificationTarget') notificationChanged(): void { this.consumeNotification(); }
  @Monitor('model.pendingContinuation', 'model.ready', 'model.profile') continuationChanged(): void { this.consumeContinuation(); }
  private consumeContinuation(): void {
    dispatchPendingContinuation({
      model: this.model,
      navigationRestoredScope: this.navigationRestoredScope,
      supportsFoldInspector: this.wide() && this.activeFoldLayout.supportsInspector,
      closeOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; },
      openPickedChat: (row: ResourceRow): void => this.openPickedChat(row),
      openSpace: (space: string): void => this.openSpace(space),
      switchFoldWorkbenchTab: (tab: number): void => this.switchFoldWorkbenchTab(tab), setFoldInspectorOpen: (open: boolean): void => this.setFoldInspectorOpen(open), setFoldWorkbenchTab: (tab: number): void => { this.persistFoldWorkbenchTab(tab); this.foldWorkbenchTabSignal++; }
    });
  }
  @Monitor('model.connected', 'model.demo', 'model.ready', 'model.pendingShareTodoRevision')
  shareTodoConnectionChanged(): void { if (this.model.ready && (this.model.connected || this.model.demo) && typeof this.model.hasPendingShareTodo === 'function' && this.model.hasPendingShareTodo()) void this.model.flushPendingShareTodo(); }
  @Monitor('model.pendingShareHandoffRevision', 'model.ready') shareHandoffChanged(): void { this.consumeShareHandoff(); }
  private consumeShareHandoff(): void {
    if (!this.model.ready || typeof this.model.hasPendingShareHandoff !== 'function' || !this.model.hasPendingShareHandoff()) return;
    if (this.model.profile.id && this.navigationRestoredScope !== this.model.scope()) return;
    const handoff = this.model.consumePendingShareHandoff();
    if (handoff) void this.applyShareHandoff(handoff);
  }
  private async applyShareHandoff(handoff: ShareHandoffEnvelope): Promise<void> {
    await runIndexApplyShareHandoff({
      currentModel: (): ClientModel => this.model,
      closeDrawerOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; },
      openSpace: (space: string): void => { this.openSpace(space); },
      changeSection: (section: number): void => { this.changeSection(section); },
      openRow: (row: ResourceRow, animate: boolean): void => { this.openRow(row, animate); },
      clearStackAndSave: (): void => { this.stack.clear(); this.savePath(); },
      pushChat: (row: ResourceRow): void => { this.pushChat(row); }
    }, handoff);
  }
  @Monitor('model.pendingXiaoYiRoute', 'model.ready') xiaoYiRouteChanged(): void { this.consumeXiaoYiRoute(); }
  private consumeXiaoYiRoute(): void {
    dispatchXiaoYiRoute({
      model: this.model,
      navigationRestoredScope: this.navigationRestoredScope,
      wide: (): boolean => this.wide(),
      closeOverlays: (): void => { this.spacesShown = false; this.phoneSettingsShown = false; },
      openTokenUsage: (): void => { this.tokenUsageOpen = true; },
      openFullSearch: (): void => { this.fullSearchSheetShown = true; },
      openSpace: (space: string): void => this.openSpace(space),
      newConversation: (): void => { void this.newConversation(); },
      routeOverview: (place: string, tab: string): void => this.routeOverview(place, tab),
      openLinkedResource: (row: ResourceRow): void => { void this.openLinkedResource(row); },
      openSpeechSetup: (): void => { this.speechSetupSheetOpen = true; },
      openSettings: (page: string, fromPlace: boolean = false): void => this.openSettings(page, fromPlace),
      openPhoneSettingsPage: (page: string): void => {
        this.phoneSettingsQuery = '';
        this.phoneSettingsTrail = pushPhoneSetting([], page);
        if (this.model.profile.id && !this.wide()) this.spacesShown = true;
        this.phoneSettingsShown = true;
      },
      openInboxHistory: (focus?: string): void => this.openInboxHistory(focus),
      showToast: (message: string): void => { this.getUIContext().getPromptAction().showToast({ message }); },
      openMain: (): Promise<void> => this.openMain()
    });
  }
  private consumeNotification(): void {
    if (!this.model.notificationTarget) return;
    const row = this.routeRow(this.model.notificationTarget); this.model.notificationTarget = '';
    if (!Wire.bool(row.data(), 'archived') && !this.model.sessions.concat(this.model.conversations).some((item: ResourceRow) => item.key() === row.key())) return;
    this.spacesShown = false; this.phoneSettingsShown = false; this.chatSearchShown = false;
    this.changeSection(row.kind === 'conversation' ? 0 : 1); this.openRow(row, false);
  }
  private consumePairingLink(): void {
    const link = this.model.pairingLink;
    if (!link) return;
    this.model.pairingLink = '';
    this.openSheet('connect', 'manual', link);
  }
  private savePath(): void {
    if (this.activeScope !== this.model.scope()) this.restoreScope();
    this.syncPhonePath(); this.navigationIntent++;
    const child = this.projectCatalog.createdSelection;
    if (child && !this.phonePath.some((name:string,i:number) => name === 'project_tree' && this.stack.getParamByIndex(i) === child.key)) {
      this.projectCatalog.createdSelection = undefined;
    }
    const key = this.model.scope() + ':' + this.model.section;
    if (this.navigationRestoredScope === this.model.scope() || this.stack.size() || this.paths.has(key)) this.paths.set(key, this.stack);
    const tabs: Record<string, Object>[] = [];
    for (let index = 0; index < 12; index++) { const stack = this.paths.get(this.model.scope() + ':' + index);
      const routes: Record<string, Object>[] = [];
      stack?.getAllPathName().forEach((name: string, position: number) => routes.push(Wire.payload(['name', 'param'], [name, stack.getParamByIndex(position) as string || ''])));
      tabs.push(Wire.payload(['index', 'routes'], [index, routes]));
    }
    if (this.navigationRestoredScope !== this.model.scope()) return;
    this.model.saveView('navigation', JSON.stringify(Wire.payload(['section', 'tabs'], [this.model.section, tabs]))).catch(() => this.model.error = 'failed');
  }
  private changeSection(index: number): void {
    this.pendingInboxHandoff = ''; this.savePath(); this.routeRevision++; this.activeChild = ''; this.shownName = ''; this.chatReady = false; this.detailRoute = ''; this.detailModel.hideConversation(); this.model.releaseTerminal(); this.model.section = index; this.stack = this.paths.get(this.model.scope() + ':' + index) || new NavPathStack(); this.query = ''; this.filter = 0;
    if (index === 1 && this.wide() && !this.stack.size() && this.model.sessions.length) this.openRow(this.model.sessions[0]);
    if (index === 2) this.model.listResources('inbox'); this.savePath();
  }
  private routeTarget(row: ResourceRow, root: boolean): ResourceRow {
    const copy = NavigationContext.rowFrom(JSON.stringify(row));
    if (copy.kind === 'session' || copy.kind === 'conversation') { const data = copy.data(); data['navigation_root'] = root; copy.raw = JSON.stringify(data); }
    return copy;
  }
  private openRow(row: ResourceRow, root: boolean = true): void {
    const resolved = row.kind === 'session' && typeof this.model.resolveEngineSwitchHome === 'function'
      ? this.model.resolveEngineSwitchHome(row)
      : row;
    const name = NavigationContext.destination(resolved);
    this.chatReady = false; this.detailRoute = '';
    if (resolved.kind === 'session') { this.relatedAnchors.clear(); this.stack.clear(); this.tool = 0; }
    const target = this.routeTarget(resolved, root || !this.stack.size()), data = target.data();
    const handoff = target.kind === 'inbox' && Wire.bool(data, 'open_handoff');
    if (Wire.has(data, 'open_handoff')) { data['open_handoff'] = false; target.raw = JSON.stringify(data); }
    const param = JSON.stringify(target);
    if (handoff) this.pendingInboxHandoff = this.childKey(name, param);
    this.stack.pushPath({ name: name, param: param }); this.savePath();
  }
  private openUnreadSideSession(parentRow: ResourceRow, sideKey: string): void {
    const resolvedParent = parentRow.kind === 'session' && typeof this.model.resolveEngineSwitchHome === 'function'
      ? this.model.resolveEngineSwitchHome(parentRow)
      : parentRow;
    const targetName = NavigationContext.destination(resolvedParent);
    const top = this.stack.size() - 1;
    const topMatches = top >= 0 &&
      this.stack.getAllPathName()[top] === targetName &&
      this.routeRow(this.stack.getParamByIndex(top) as string).key() === resolvedParent.key();
    const applyLanding = (owner: ClientModel): void => {
      const side = owner.sessions.find((item: ResourceRow) => item.key() === sideKey) ||
        this.model.sessions.find((item: ResourceRow) => item.key() === sideKey) ||
        this.agentWorkspace.sideRowsFor(resolvedParent).find((item: ResourceRow) => item.key() === sideKey);
      if (side) {
        owner.sideLanding = new SideLandingTarget(resolvedParent.key(), side);
      }
    };
    const sameActiveOwner = topMatches && this.detailModel.selected.key() === resolvedParent.key() &&
      (!resolvedParent.group || this.detailModel.profile.id === resolvedParent.group) &&
      (!resolvedParent.manager || this.detailModel.profile.manager === resolvedParent.manager);
    if (sameActiveOwner) {
      applyLanding(this.detailModel);
      return;
    }
    void this.model.viewFor(resolvedParent).then((view: ClientModel) => {
      applyLanding(view);
      if (topMatches && this.detailModel === view && view.selected.key() === resolvedParent.key()) return;
      this.openRow(resolvedParent);
    }).catch(() => {
      applyLanding(this.model);
      this.openRow(resolvedParent);
    });
  }
  private async openMachineChat(param: Object, agent: ResourceRow, name: string = 'settings'): Promise<void> {
    const source = this.childKey(name, param), machine = name === 'machine_settings' || name === 'machine_agents' ? this.routeRow(param) : NavigationContext.from(name, param as string).row;
    const stack = this.stack, top = stack.size() - 1;
    if (this.activeChild !== source || top < 0 || stack.getParamByIndex(top) !== param ||
      agent.kind !== 'session' || agent.machine !== machine.id || (agent.group && machine.group && agent.group !== machine.group) ||
      (agent.manager && machine.manager && agent.manager !== machine.manager)) return;
    const root = this.model, generation = root.connectionGeneration(), scope = root.scope(), intent = ++this.navigationIntent;
    const current = (): boolean => this.activeChild === source && this.stack === stack && stack.size() === top + 1 &&
      stack.getParamByIndex(top) === param && this.navigationIntent === intent && root.owns(generation, scope);
    try {
      const view = await root.viewFor(machine);
      const viewGeneration = view.connectionGeneration(), viewScope = view.scope(), pairing = view.pairingRevision();
      const admitted = (): boolean => current() && view.owns(viewGeneration, viewScope) && view.pairingRevision() === pairing;
      if (!admitted() || (agent.group && agent.group !== view.profile.id) || (agent.manager && agent.manager !== view.profile.manager)) return;
      const session = view.sessions.find((row: ResourceRow) => row.kind === 'session' && row.machine === machine.id &&
        row.id === agent.id && (row.session || row.id) === (agent.session || agent.id) &&
        (!row.group || row.group === view.profile.id) && (!row.manager || row.manager === view.profile.manager));
      if (!session) { this.getUIContext().getPromptAction().showToast({ message: tr('request_updated') }); return; }
      const target = this.routeTarget(session, false);
      target.group = view.profile.id; target.manager = view.profile.manager;
      if (view.selected.key() !== target.key() || view.draftLoading) await view.select(target, false, admitted);
      if (!admitted() || view.selected.key() !== target.key() || view.draftLoading) return;
      const next = JSON.stringify(target);
      if (this.detailModel !== view) this.detailModel.hideConversation();
      this.detailModel = view;
      this.markDetailReady(this.childKey('session', next));
      stack.pushPath({ name: 'session', param: next }); this.savePath();
    } catch (error) { if (current()) root.reportError(error as Error); }
  }
  private async openLinkedResource(row: ResourceRow, beforePush?: (destination:string) => boolean, hit: string = ''): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), source = this.activeChild;
    try {
      if (!['inbox', 'todo', 'knowledge', 'file', 'todo_source', 'todo_thread'].includes(row.kind)) await this.model.viewFor(row, row.kind === 'session');
      if (!this.model.owns(generation, scope) || this.activeChild !== source) return;
      const target = this.routeTarget(row, false), name = NavigationContext.destination(target), data = target.data();
      if (beforePush && !beforePush(name)) return;
      this.chatReady = false; this.detailRoute = '';
      const handoff = target.kind === 'inbox' && Wire.bool(data, 'open_handoff');
      if (Wire.has(data, 'open_handoff')) data['open_handoff'] = false; target.raw = JSON.stringify(data);
      const param = JSON.stringify(target);
      if (handoff) this.pendingInboxHandoff = this.childKey(name, param);
      if (hit) {
        this.pendingSearchHit = hit;
        this.pendingSearchTarget = this.hitIdentity(target);
      }
      this.stack.pushPath({ name: name, param: param }); this.savePath();
    } catch (error) { if (this.model.owns(generation, scope) && this.activeChild === source) this.model.reportError(error as Error); }
  }

  private openMemoryDreamSource(name: string, param: Object, href: string): void {
    if (this.activeChild !== this.childKey(name, param)) return;
    const source = parseMemoryDreamSource(href);
    if (!source) return;
    const owner = this.settingsModel(param);
    if (source.manager && owner.profile.manager && source.manager !== owner.profile.manager) return;
    const manager = source.manager || owner.profile.manager;
    const existing = owner.conversations.concat(owner.sessions).find((row: ResourceRow) =>
      row.machine === source.machine && (row.session || row.id) === source.session && (!row.manager || row.manager === manager));
    const row = existing || ResourceRow.from(Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title'],
      [source.session, source.session, source.machine, manager, tr('conversation')]), 'conversation');
    if (!existing) row.group = owner.profile.id;
    void this.openLinkedResource(row, undefined, source.item);
  }
  private relatedAnchors = new Map<string,RelatedReadingPosition>();
  private takeRelatedAnchor(name: string, param: Object): RelatedReadingPosition | undefined {
    const key = this.childKey(name,param), anchor = this.relatedAnchors.get(key);
    this.relatedAnchors.delete(key); return anchor;
  }
  private openRelated(name: string, param: Object, row: ResourceRow, anchor?: RelatedReadingPosition): void {
    const key = this.childKey(name,param);
    if (this.activeChild !== key || !this.targetReady(name,param)) return;
    const current = this.detailModel.selected;
    if (row.machine !== current.machine || row.manager !== this.detailModel.profile.manager || row.group !== this.detailModel.profile.id) return;
    const routes = this.stack.getAllPathName();
    for (let i=routes.length-2;i>=0;i--) {
      if (routes[i] === 'session' && this.routeRow(this.stack.getParamByIndex(i) as string).key() === row.key()) {
        this.stack.popToIndex(i); this.savePath(); return;
      }
    }
    if (anchor) this.relatedAnchors.set(key,anchor);
    this.openLinkedResource(row);
  }
  private openFrom(name: string, param: Object, row: ResourceRow): void {
    if (this.activeChild === this.childKey(name, param)) { if (!row.group) row.group = NavigationContext.from(name, param as string).row.group || this.model.profile.id; this.openLinkedResource(row); }
  }
  private createAgentFrom(name: string, param: Object, row: ResourceRow): void {
    if (this.activeChild === this.childKey(name, param)) this.prepareAgent(row);
  }
  private openComputer(row: ResourceRow, autoUnlock: boolean = false, fromSession?: ResourceRow): void {
    if (row.kind !== 'machine' || !row.id) return;
    const param = JSON.stringify(row), names = this.stack.getAllPathName(), top = names.length - 1;
    let originSession = fromSession;
    if (!originSession && top >= 0 && (names[top] === 'session' || names[top] === 'conversation')) {
      originSession = this.routeRow(this.stack.getParamByIndex(top) as string);
    }
    this.computerAutoUnlock = autoUnlock;
    this.computerFromSession = originSession;
    if (top >= 0 && names[top] === 'computer' && this.stack.getParamByIndex(top) === param) return;
    this.stack.pushPath({ name: 'computer', param: param }); this.savePath();
  }
  private async handBackComputerSession(session: ResourceRow): Promise<void> {
    if (!session.id) return;
    try {
      const owner = this.model.directoryOwnerFor(session) || await this.model.viewFor(session);
      if (!owner.connected && !owner.demo) return;
      const text = tr('screen_handback_message');
      const repo = owner.repo();
      if (owner.demo && repo instanceof DemoRepository) {
        repo.sendLocal(session, text);
        return;
      }
      await repo.send(session, text, util.generateRandomUUID(), '', []);
    } catch (_) { /* ignore handback failure if session or hub closed */ }
  }
  private selectedComputer(): ResourceRow | undefined {
    return this.detailModel.selectedScreenMachine();
  }
  private openInChatScreen(row: ResourceRow, fromSession?: ResourceRow): void {
    if (row.kind !== 'machine' || !row.id) return;
    const mode = resolveInChatScreenMode(this.wide());
    if (mode === 'split' && this.inChatScreenOpen && this.inChatScreenRow?.key() === row.key()) {
      this.closeInChatScreen();
      return;
    }
    const origin = fromSession || (this.detailModel.isChat() ? this.detailModel.selected : undefined);
    this.inChatScreenRow = row;
    this.inChatScreenSession = origin;
    this.inChatScreenOpen = true;
  }
  // Closing hides the panel first. On a phone it is a sheet whose content is drawn from `inChatScreenRow`;
  // clearing that row while the sheet is still sliding down empties it mid-dismissal, and the sheet never
  // finishes closing (#30924). The sheet releases the row in onDisappear; the wide split pane has no sheet.
  private closeInChatScreen(): void {
    this.inChatScreenOpen = false;
    if (this.wide()) this.releaseInChatScreen();
  }
  private releaseInChatScreen(): void {
    if (this.inChatScreenOpen) return;
    this.inChatScreenRow = undefined;
    this.inChatScreenSession = undefined;
  }
  private showInChatSplitScreen(): boolean {
    return this.wide() &&
      resolveInChatScreenMode(this.wide()) === 'split' &&
      (this.shownName === 'session' || this.shownName === 'conversation') &&
      this.inChatScreenOpen &&
      !!this.inChatScreenRow &&
      this.detailModel.connected &&
      !this.fullscreenComputer;
  }
  private otherActiveRecordings(): ActiveHubRecording[] {
    return this.activeRecordings.otherThan(KnowledgeRecording.activeCaptureId());
  }
  private confirmStopWorkspaceRecording(item: ActiveHubRecording): void {
    const owner = this.model;
    const scope = owner.scope(), generation = owner.connectionGeneration();
    this.getUIContext().showAlertDialog({
      title: tr('supervision_meeting_stop_title'),
      message: tr('supervision_meeting_stop_body'),
      primaryButton: { value: tr('supervision_meeting_keep_recording'), action: () => {} },
      secondaryButton: {
        value: tr('supervision_meeting_stop'),
        fontColor: Colors.danger,
        action: () => {
          if (!owner.owns(generation, scope)) return;
          Haptics.attention();
          void this.activeRecordings.stopRecording(owner, item.id).then((state) => {
            if (!owner.owns(generation, scope)) return;
            if (!state && this.activeRecordings.lastError) {
              toastCenter.error(tr(this.activeRecordings.lastError));
            }
          });
        }
      }
    });
  }
  private async handoffResource(row: ResourceRow): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), source = this.activeChild;
    try {
      const target = await this.model.handoff(row);
      if (this.model.owns(generation, scope) && this.activeChild === source) await this.openLinkedResource(target);
    } catch (error) { if (this.model.owns(generation, scope) && this.activeChild === source) this.model.reportError(error as Error); }
  }
  private childKey(name: string, param: Object): string { return name + ':' + (param as string); }
  private pushChat(row: ResourceRow): void {
    const names = this.stack.getAllPathName();
    const index = names.findIndex((name: string, position: number) => name === 'conversation' && this.routeRow(this.stack.getParamByIndex(position) as string).key() === row.key());
    if (index >= 0) this.stack.popToIndex(index);
    else this.stack.pushPath({ name: 'conversation', param: JSON.stringify(this.routeTarget(row, !this.stack.size())) });
    this.savePath();
  }
  private askingInboxSources: string = '';
  private async askFromInboxSources(text:string):Promise<void> {
    const owner=this.model,scope=owner.scope(),generation=owner.connectionGeneration();
    if (!text.trim() || Array.from(text).length>8000 || this.askingInboxSources===scope || !owner.connected || !owner.features.includes('inbox_sources')) return;
    this.askingInboxSources=scope;
    const active=():boolean=>this.model===owner && owner.connected && owner.owns(generation,scope) && owner.features.includes('inbox_sources');
    try {
      const target=owner.mainActivityRow() || await owner.openMain();
      if (!active() || !target.machine || !target.id || target.group && target.group!==owner.profile.id || target.manager && target.manager!==owner.profile.manager) return;
      const path='/api/v1/sessions/'+encodeURIComponent(target.machine)+'/'+encodeURIComponent(target.session || target.id)+'/messages';
      if (owner.operationBlocked(path)) { owner.error='pending_action'; return; }
      await owner.repo().send(target,text,util.generateRandomUUID(),'',[],active);
      if (active()) {
        this.phoneSettingsShown=false; this.spacesShown=false;
        if (owner.section!==0) this.changeSection(0);
        this.stack.clear(); this.defaultMainAttempt=''; await this.openMain();
      }
    } catch (failure) { if (active()) owner.reportError(failure as Error); }
    finally { if (this.askingInboxSources===scope) this.askingInboxSources=''; }
  }
  private async openMain(): Promise<void> {
    this.navigationIntent++; if (this.model.section !== 0) this.changeSection(0);
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), intent = this.navigationIntent, revision = this.routeRevision, stack = this.stack;
    const current = (): boolean => this.model === owner && owner.owns(generation, scope) && owner.section === 0 && intent === this.navigationIntent && revision === this.routeRevision && stack === this.stack;
    while (this.defaultMainPending && current()) await new Promise<void>((resolve) => this.mainReadWaiters.push(resolve));
    if (current()) await this.resolveMainDestination();
  }
  private async newConversation(machineId: string = '', draftText: string = ''): Promise<void> {
    this.navigationIntent++;
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), ownerKey = JSON.stringify([scope, generation]);
    this.creatingConversations.set(ownerKey, (this.creatingConversations.get(ownerKey) || 0) + 1);
    try {
      const row = await owner.newConversation(machineId);
      if (this.model !== owner || !owner.owns(generation, scope)) return;
      if (draftText) {
        if (owner.selected.key() !== row.key() || row.id === owner.mainId) return;
        owner.updateDraft(draftText);
        this.stack.clear();
      }
      this.pushChat(row);
    } catch (error) {
      if (this.model === owner && owner.owns(generation, scope)) owner.reportError(error as Error);
    } finally {
      const remaining = (this.creatingConversations.get(ownerKey) || 1) - 1;
      if (remaining) this.creatingConversations.set(ownerKey, remaining);
      else this.creatingConversations.delete(ownerKey);
    }
  }
  private openResources(kind: string): void { this.resourceKind = kind; this.model.listResources(kind); this.stack.pushPath({ name: 'resources', param: kind }); this.savePath(); }
  private normalizeSettingsPage(page: string): string { return resolveSettingsRouteTarget(page); }
  private openSettings(page: string, contextual: boolean = false): void { page = this.normalizeSettingsPage?.(page) ?? page; if (page === 'navigation_order') { this.spacesShown = false; this.phoneSettingsShown = false; this.navigationOrderSheetShown = true; return; } if (page === 'standing_authorizations') { this.spacesShown = false; this.phoneSettingsShown = false; this.standingAuthSheetShown = true; return; } if (page === 'assistant_notifications') { this.spacesShown = false; this.phoneSettingsShown = false; this.openInboxHistory(); return; } if (page === 'weekly_review') { this.spacesShown = false; this.phoneSettingsShown = false; this.openWeeklyReviewSheet(); return; } if (page === 'push_intercepts') { this.spacesShown = false; this.phoneSettingsShown = false; this.pushInterceptsSheetShown = true; return; } if (page === 'owner_approval') { this.spacesShown = false; this.phoneSettingsShown = false; this.ownerApprovalSheetShown = true; return; } const topIndex = this.stack.size() - 1; if (!contextual && topIndex >= 0 && this.stack.getAllPathName()[topIndex] === 'settings' && this.settingsKind(this.stack.getParamByIndex(topIndex) as Object) === page) { this.spacesShown = false; this.phoneSettingsShown = false; this.settingsPage = page; return; } if (page === 'appearance' || page === 'phone_agent_layout' || page === 'phone_look_layout') this.ensureAgentWorkspace(); this.settingsPage = page; this.stack.pushPath({ name: 'settings', param: NavigationContext.settings(page, contextual ? this.detailModel.selected : undefined) }); this.savePath(); }
  private settingsFamily(page: string): string { return resolveSettingsFamily(page); }
  private isAdminPage(page: string): boolean { return isAdminSettingsPage(page); }
  private settingsLabel(page: string): string { return resolveSettingsLabelKey(page); }
  private adminMenus(name: string, param: Object): NavigationMenuItem[] { return [{ value: tr('refresh'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.arrow_clockwise')).fontColor([Colors.ink]), action: () => { if (this.activeChild === this.childKey(name, param)) this.adminRefreshRevision++; } }]; }
  private settingsTitle(param: Object): string { const descriptor = NavigationContext.from('settings', param as string); return descriptor.scoped && ['extension_detail', 'connector_detail', 'channel_detail', 'extension_catalog','model_purpose'].includes(descriptor.page) ? descriptor.row.title : tr(this.settingsLabel(descriptor.page)); }
  private openSettingsDetail(page: string, row: ResourceRow): void { this.stack.pushPath({ name: 'settings', param: NavigationContext.settings(page, row) }); this.savePath(); }
  private openApplications(): void {
    const param = JSON.stringify([this.model.profile.id, this.model.profile.manager]);
    const found = this.stack.getAllPathName().findIndex((name: string): boolean => name === 'applications');
    if (found >= 0) this.stack.popToIndex(found);
    else this.stack.pushPath({ name: 'applications', param: param });
    this.savePath(); this.applications.refresh();
  }
  private openApplication(entry: ExtensionNavigationEntry): void {
    if (!this.applications.accepts(entry)) return;
    const found = this.stack.getAllPathName().findIndex((name: string): boolean => name === 'applications');
    if (found < 0) return;
    this.stack.popToIndex(found);
    this.openExtension(this.model, entry.extensionId, entry.uiId, entry.title, '', {}, entry.extensionId, entry.uiId);
  }
  private applicationAllowed(param: Object): boolean {
    const row = this.routeRow(param), data = row.data(), root = Wire.text(data, 'navigation_extension');
    return !root || this.applications.allows(row.group, row.manager, root, Wire.text(data, 'navigation_ui'));
  }
  @Monitor('breakpoint', 'collapsed', 'look.navigationMode') extensionConversationViewportChanged(): void { this.extensionConversation.syncViewport(); }
  private openExtension(owner: ClientModel, extensionId: string, uiId: string, title: string, state: string = '', context: Record<string, Object> = Wire.payload([], []), navigationExtension: string = '', navigationUI: string = ''): void {
    if (!extensionId || !uiId || !owner.profile.id) return;
    if (this.stack.getAllPathName().filter((name: string) => name === 'extension').length >= 8) { this.getUIContext().getPromptAction().showToast({ message: tr('extension_ui_stack_limit') }); return; }
    const row = new ResourceRow(extensionId, title || extensionId, 'extension'); row.group = owner.profile.id; row.manager = owner.profile.manager;
    row.raw = JSON.stringify(Wire.payload(['ui', 'state', 'context', 'instance', 'navigation_extension', 'navigation_ui'], [uiId, state, context, util.generateRandomUUID(), navigationExtension, navigationUI]));
    this.stack.pushPath({ name: 'extension', param: JSON.stringify(row) }); this.savePath();
  }
  private async handoffComposeToAssistant(owner: ClientModel, draftText: string): Promise<void> {
    if (!draftText.trim() || Array.from(draftText).length > 8000) return;
    if (owner.profile.id && owner.scope() !== this.model.scope()) {
      await this.model.selectListedManager(owner.profile.manager, this.model.scope());
      if (owner.scope() !== this.model.scope()) return;
    }
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    if (this.model.section !== 0) this.changeSection(0);
    if (this.shownName === 'conversation' && this.detailModel === this.model && this.model.isNewConversation()) {
      this.model.updateDraft(draftText);
      return;
    }
    await this.newConversation('', draftText);
  }
  private extensionNavigate(name: string, param: Object, effect: ExtensionUINavigationEffect): void {
    if (this.activeChild !== this.childKey(name, param) || !this.applicationAllowed(param)) return;
    runIndexExtensionNavigate({
      model: this.model,
      detailModel: this.detailModel,
      openRow: (row: ResourceRow, animate: boolean): void => this.openRow(row, animate),
      openPhoneConnectorSettings: (): void => this.openPhoneConnectorSettings(),
      openExtension: (owner, extId, uiId, title, state, context, navExt, navUi): void => {
        this.openExtension(owner, extId, uiId, title, state, context, navExt, navUi);
      },
      openPickedChat: (row: ResourceRow): void => this.openPickedChat(row),
      openLinkedResource: (row: ResourceRow): void => { void this.openLinkedResource(row); },
      handoffComposeToAssistant: (owner: ClientModel, draftText: string): Promise<void> => this.handoffComposeToAssistant(owner, draftText),
      showToast: (message: string): void => { this.getUIContext().getPromptAction().showToast({ message }); }
    }, param, effect);
  }
  private extensionMenus(name: string, param: Object): NavigationMenuItem[] { return [{ value: tr('refresh'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.arrow_clockwise')).fontColor([Colors.ink]), action: () => { if (this.activeChild === this.childKey(name, param)) this.extensionRefreshRevision++; } }]; }
  private settingsKind(param: Object): string { return NavigationContext.from('settings', param as string).page; }
  private targetReady(name: string, param: Object): boolean {
    if (!this.chatReady || this.detailRoute !== this.childKey(name, param)) return false;
    if (name !== 'session' && name !== 'conversation') return true;
    return this.detailOwner === this.detailModel &&
      this.detailSelection === JSON.stringify([this.detailModel.scope(), this.detailModel.selected.key()]);
  }
  private markDetailReady(key: string): void {
    this.detailOwner = this.detailModel;
    this.detailSelection = JSON.stringify([this.detailModel.scope(), this.detailModel.selected.key()]);
    this.detailRoute = key; this.chatReady = true;
  }
  private settingsModel(param: Object): ClientModel { return NavigationContext.from('settings', param as string).scoped ? this.detailModel : this.model; }
  private clearPairTransport(): void {
    this.confirmingScan = false;
    this.pairSsh.clear(); this.editingPairSsh = false;
    this.pairAccessID = ''; this.pairAccessSecret = ''; this.pairAccessExpanded = false;
  }

  onPageHide(): void {
    if (this.showSheet && this.sheetKind === 'connect') {
      this.pairSsh.cancelAttempt();
      if (!this.scanning && !this.passwordAuthorizing) {
        this.pairingRevision++; this.clearPairTransport();
      }
    }
  }

  private reportPairFailure(error: Error): void {
    const resolved = classifyIndexPairFailure(error);
    this.model.diagnosticCode = resolved.diagnosticCode;
    hilog.error(0x0000, 'PersonaPair', '%{public}s', this.model.diagnosticCode);
    if (resolved.expandAccess) this.pairAccessExpanded = true;
    this.model.error = resolved.errorKey;
  }

  private pairingHost(): IndexPairingHost {
    return {
      uiContext: this.getUIContext(),
      model: this.model,
      pairSsh: this.pairSsh,
      address: this.address,
      pairCode: this.pairCode,
      accessID: this.pairAccessID,
      accessSecret: this.pairAccessSecret,
      getScanning: (): boolean => this.scanning,
      setScanning: (v: boolean): void => { this.scanning = v; },
      nextScanRevision: (): number => ++this.scanRevision,
      getScanRevision: (): number => this.scanRevision,
      getPasswordAuthorizing: (): boolean => this.passwordAuthorizing,
      setPasswordAuthorizing: (v: boolean): void => { this.passwordAuthorizing = v; },
      getConfirmingScan: (): boolean => this.confirmingScan,
      setConfirmingScan: (v: boolean): void => { this.confirmingScan = v; },
      isPasswordActive: (addr: string): boolean => {
        const revision = this.pairingRevision;
        const generation = this.model.connectionGeneration(), scope = this.model.scope();
        return this.showSheet && this.sheetKind === 'connect' && this.pairByPassword &&
          this.address === addr && revision === this.pairingRevision && this.model.owns(generation, scope);
      },
      isScanActive: (rev: number): boolean => {
        const sheet = this.pairingRevision;
        const generation = this.model.connectionGeneration(), scope = this.model.scope();
        return this.showSheet && this.compactPairing() && !this.pairByPassword && !this.pairManually &&
          this.confirmingScan && this.scanRevision === rev && this.pairingRevision === sheet && this.model.owns(generation, scope);
      },
      isPhotoActive: (rev: number): boolean => {
        const pairing = this.pairingRevision;
        const generation = this.model.connectionGeneration(), scope = this.model.scope();
        return rev === this.scanRevision && pairing === this.pairingRevision &&
          this.showSheet && this.sheetKind === 'connect' && !this.pairByPassword && this.model.owns(generation, scope);
      },
      isConnectCurrent: (addr: string, code: string, aid: string, asec: string): boolean => {
        const revision = this.pairingRevision;
        const generation = this.model.connectionGeneration(), scope = this.model.scope();
        return this.pairAccessID === aid && this.pairAccessSecret === asec && this.showSheet &&
          this.sheetKind === 'connect' && revision === this.pairingRevision && this.model.owns(generation, scope) &&
          this.address === addr && this.pairCode === code;
      },
      stillSamePairingRevision: (): boolean => this.showSheet && this.sheetKind === 'connect',
      onPasswordSuccess: (): void => { this.showSheet = false; this.address = ''; this.pairCode = ''; },
      onScannedConfirmed: (value: string): void => {
        this.address = value; this.pairCode = ''; this.model.error = '';
        this.connect();
      },
      redeemPairing: (pairing: Pairing, target: PairingTarget, admit: () => boolean): Promise<void> => this.redeem(pairing, target, admit),
      onPairFailure: (error: Error): void => this.reportPairFailure(error)
    };
  }

  private async passwordConnect(): Promise<void> { await runIndexPasswordConnect(this.pairingHost()); }

  private confirmScannedPairing(value: string): void { runIndexConfirmScannedPairing(this.pairingHost(), value); }

  private async choosePairingPhoto(): Promise<void> { await runIndexChoosePairingPhoto(this.pairingHost()); }

  private async connect(): Promise<void> { await runIndexConnectPairing(this.pairingHost()); }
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
      if (!this.rail() && this.mainDestination(this.shownName, this.shownParam)) {
        this.placedChatTitleActions(this.shownName, this.shownParam, Tokens.chrome, false)
      }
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
  @Builder compactSessionMore() { this.sessionMoreButton(false) }
  @Builder sessionMoreButton(slim:boolean) {
    Button({type:ButtonType.Circle}) {
      Row({space:3}) {
        ForEach([0,1,2], (_dot:number) => {
          Circle().width(3.5).height(3.5).fill(Colors.ink)
        }, (dot:number) => String(dot))
      }
    }.width(slim ? 36 : this.sessionActionSize()).height(slim ? 36 : this.sessionActionSize()).padding(0)
      .backgroundColor(Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface)
      .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .responseRegion(ButtonStyles.touchRegion(slim ? 36 : this.sessionActionSize()))
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:Colors.styleEdge || Colors.hairlineGlass,radius:(slim ? 36 : this.sessionActionSize())/2})
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .accessibilityText(tr('more')).id('chat.title.more')
      .enabled(this.phoneChatActionsReady).onClick(() => this.showChatActions(this.phoneTop,this.phoneParam))
      .bindMenu(this.chatTitleMenuVisible && this.phoneChatActionsReady,this.chatActionsMenu,this.chatMenuOptions(this.chatMenuRevision))
  }
  @Builder destinationMenus(name: string, param: Object) {
    if (!this.mainDestination(name, param)) Row({ space: Tokens.spaceS }) {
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
        if ((name === 'session' || name === 'conversation' || name === 'tools') && this.selectedComputer()) {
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
  private openSettingsRoot(): void { this.stack.pushPath({ name: 'settings_root', param: '' }); this.savePath(); }
  private resetInboxTabToInbox(): void {
    this.inboxTabRequest = 'inbox';
    this.inboxHistoryFocusId = '';
    this.inboxTabRequestSeq++;
    this.inboxActiveTab = 'inbox';
  }
  private openInboxHistory(focus: string = ''): void {
    this.spacesShown = false;
    this.phoneSettingsShown = false;
    if (!this.model.inboxPageVisible()) {
      this.openSpace('persona');
      return;
    }
    this.inboxTabRequest = 'history';
    this.inboxHistoryFocusId = focus.trim();
    this.inboxTabRequestSeq++;
    this.inboxActiveTab = 'history';
    this.openInboxSectionInternal(false);
  }
  private openInboxSectionInternal(resetTab: boolean): void {
    if (resetTab) this.resetInboxTabToInbox();
    const index = 2;
    const before = this.model.section;
    if (before === 0 || before === 1 || before === 4) this.previousPrimary = before;
    if (before !== index) this.changeSection(index);
    else { this.stack.clear(); this.savePath(); }
    if (!this.stack.size()) this.showPlaceRoot(index);
  }
  private routeOverview(kind: string, primary: string = '', secondary: string = ''): void {
    if (kind === 'resources') { const before = this.model.section; if (before === 0 || before === 1 || before === 4) this.previousPrimary = before; this.spacesShown = false; if (before !== 13) this.changeSection(13); else { this.stack.clear(); this.savePath(); } this.pushPlace('resources_hub', primary || 'usage'); }
    else if (kind === 'todos') { const found = primary ? this.model.todos.find((r: ResourceRow) => r.id === primary) : undefined; if (found) this.openLinkedResource(found); else this.openSpace(this.model.todosPageVisible() ? 'todo' : 'persona'); }
    else if (kind === 'knowledge') this.openSpace(this.model.knowledgePageVisible() ? 'knowledge' : 'persona');
    else if (kind === 'schedules') this.openSpace('schedules');
    else if (kind === 'notifications') this.openInboxHistory();
    else if (kind === 'session') { const pool = this.model.directoryReady && this.model.directorySessions.length ? this.model.directorySessions : this.model.sessions; const hit = pool.find((r: ResourceRow) => (!primary || r.machine === primary) && (r.session === secondary || r.id === secondary)); if (hit) this.openPickedChat(hit); else this.openSpace('agents'); }
    else this.openSpace('persona');
  }
  private routeResourcesMachine(name: string, param: Object, action: string, row?: ResourceRow): void {
    const active = this.activeChild === this.childKey(name, param);
    if (action === 'machine' && row) this.pushPlace('machine_agents', JSON.stringify(row));
    else if (action === 'details' && row) this.pushPlace('machine_settings', JSON.stringify(row));
    else if (action === 'computer' && row && active) this.openComputer(row);
    else if (action === 'computer_unlock' && row && active) this.openComputer(row, true);
    else if (action === 'manage') this.pushPlace('machine_settings', '');
    else if (action === 'session' && row) this.openFrom(name, param, row);
    else if (action === 'storage_map' && row) { this.storageUsageRow = row; this.storageUsageSheetShown = true; }
    else if (action === 'terminals' && row) this.openTerminalsFor(row);
  }
  private openSpace(kind: string): void {
    this.phoneSettingsDepth = -1;
    if (kind === 'inbox' && !this.model.inboxPageVisible() || kind === 'todo' && !this.model.todosPageVisible() || kind === 'knowledge' && !this.model.knowledgePageVisible()) {
      kind = 'persona';
    }
    if (kind === 'settings' && !this.wide() && this.spacesShown) {
      this.phoneSettingsMachine = undefined;
      this.phoneSettingsQuery = '';
      this.phoneSettingsTrail = [];
      this.phoneSettingsShown = true; return;
    }
    this.spacesShown = false;
    if (kind === 'projects') this.openProjects();
    else if (kind === 'chats') this.showAllChats(false);
    else if (kind === 'agents') {
      if (this.model.section === 1) { this.stack.clear(); this.savePath(); }
      this.browsePeer(1);
    }
    else if (kind === 'persona') { this.selectPeer(0); this.stack.clear(); this.openMain(); }
    else if (kind === 'health' && !this.wide()) {
      if (this.phoneTop !== 'resources' || this.phoneParam !== 'health') this.openResources('health');
    }
    else if (kind === 'hub') this.openSheet('hub');
    else if (kind === 'notification_settings') { this.openSettings('notifications'); }
    else if (kind === 'notifications') { this.openInboxHistory(); }
    else if (kind === 'inbox') { this.openInboxSectionInternal(true); }
    else if (kind === 'token_usage') { this.tokenUsageOpen = true; }
    else if (kind === 'collapse') { this.foldInspectorCollapsedRail = false; this.collapsed = true; }
    else {
      const normalized = kind === 'machines' ? 'resources' : kind;
      const index = ['persona', 'agents', 'inbox', 'settings', 'projects', 'todo', 'knowledge', 'health', 'devices', 'schedules', 'recordings', 'applications', 'overview', 'resources'].indexOf(normalized);
      if (index < 2) return;
      const before = this.model.section;
      if (before === 0 || before === 1 || before === 4) this.previousPrimary = before;
      if (before !== index) this.changeSection(index);
      else { this.stack.clear(); this.savePath(); }
      if (!this.stack.size()) this.showPlaceRoot(index);
    }
  }
  private showPlaceRoot(index: number): void {
    if (index === 2) this.openResources('inbox');
    else if (index === 3) this.openSettingsRoot();
    else if (index === 5) this.openResources('todo');
    else if (index === 6) this.openResources('knowledge');
    else if (index === 7) this.openResources('health');
    else if (index === 8) this.pushPlace('resources_hub', 'computers');
    else if (index === 9) this.openSettings('schedules');
    else if (index === 10) this.pushPlace('recordings', '');
    else if (index === 11) this.openApplications();
    else if (index === 12) this.pushPlace('overview', '');
    else if (index === 13) this.pushPlace('resources_hub', 'usage');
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
  private managerLine(row: ResourceRow): string {
    const data = row.data(), now = this.assistantMenuScope ? this.assistantMenuNow : Date.now();
    if (row.isInstallingManager()) {
      const expiry = Date.parse(Wire.text(data,'installing'));
      if (!Number.isFinite(expiry)) return tr('admin_manager_installing');
      return expiry <= now ? tr('phone_switcher_expired') : tr('phone_switcher_expiry').replace('{minutes}',String(Math.max(1,Math.round((expiry-now)/60000))));
    }
    if (!Wire.has(data,'online')) return '';
    if (Wire.bool(data,'online')) {
      const host = Wire.text(data,'host');
      return host ? tr('admin_manager_online') + ' · ' + host : tr('admin_manager_online');
    }
    const seen = Date.parse(Wire.text(data,'last_seen'));
    if (!Number.isFinite(seen)) return tr('offline');
    const locale = this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language;
    const seconds = (seen-now)/1000, elapsed = Math.abs(seconds);
    const units: string[] = ['second','minute','hour','day','week','month','year'];
    const sizes: number[] = [1,60,3600,86400,7*86400,30.44*86400,365.25*86400];
    const next = sizes.findIndex((duration: number) => elapsed < duration);
    const index = next < 0 ? sizes.length-1 : Math.max(0,next-1);
    const relative = new intl.RelativeTimeFormat(locale,{numeric:'auto',style:'long'}).format(Math.round(seconds/sizes[index]),units[index]);
    return tr('phone_switcher_synced').replace('{time}',relative);
  }
  private assistantMenuWidth(): number {
    const available = this.phoneWidth || this.getUIContext().px2vp(this.environment.windowWidthPx);
    return Math.min(PhoneStyle.sidebarMetric(300, this.environment.fontScale), Math.max(1, available - 20));
  }
  private assistantMenuTint(): ResourceColor {
    return this.look.accentId === 'style' && usesSystemStyleColors(this.model.style) ? $r('app.color.persona_needs_mark') : Colors.link;
  }
  private assistantWell(): number { return PhoneStyle.sidebarMetric(36, this.environment.fontScale); }
  private assistantAvatarColor(row: ResourceRow): ResourceColor {
    if (row.id === this.model.rosterDefaultId || !this.model.rosterDefaultId) return $r('app.color.persona_switcher_avatar');
    const hues: ResourceColor[] = [Colors.avatarHue0, Colors.avatarHue1, Colors.avatarHue2, Colors.avatarHue3, Colors.avatarHue4];
    const hue = new util.TextEncoder().encodeInto(row.id).reduce((sum: number, byte: number) => sum + byte, 0);
    return hues[hue % hues.length];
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
      managerWellSize: this.assistantWell(),
      avatarBgColor: this.assistantAvatarColor(row),
      menuTintColor: this.assistantMenuTint(),
      subtitle: this.managerLine(row),
      onSelect: (selectedScope: string, selectedRow: ResourceRow): void => {
        this.assistantMenuAction(selectedScope, '', selectedRow);
      }
    })
  }
  @Builder assistantMenuCommand(create: boolean, scope: string) {
    Button({type:ButtonType.Normal}) {
      Row({space:12}) {
        Stack() {
          Circle().width(this.assistantWell()).height(this.assistantWell()).fill(create ? this.assistantMenuTint() : $r('app.color.persona_switcher_ink')).opacity(0.15)
          SymbolGlyph(create ? Symbols.plus : Symbols.gear).fontSize(Tokens.interfaceFontVp(create ? 17 : 19,this.environment.fontScale)).fontWeight(600)
            .fontColor([create ? this.assistantMenuTint() : $r('app.color.persona_switcher_ink')])
        }
        Text(tr(create ? 'phone_new_assistant' : 'phone_manage_assistants') + (create ? '' : '…')).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(create ? 600 : FontWeight.Normal).fontColor(create ? this.assistantMenuTint() : $r('app.color.persona_switcher_ink'))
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
          .width('100%').constraintSize({maxHeight:Math.max(this.assistantWell(),this.getUIContext().px2vp(this.environment.windowHeightPx)*0.52)}).scrollBar(BarState.Auto).id('spaces.assistant_list')
        Divider().color(Colors.divider).strokeWidth(0.33).margin({left:8,right:8,top:4,bottom:4})
      }
      this.assistantMenuCommand(true,scope); this.assistantMenuCommand(false,scope)
      if (shouldShowNarrowSidebarFullscreen(this.wide(), !!this.fullscreenComputer)) Button({type:ButtonType.Normal}) {
        Row({space:12}) {
          Stack() { Circle().width(this.assistantWell()).height(this.assistantWell()).fill($r('app.color.persona_switcher_ink')).opacity(0.15); SymbolGlyph(this.narrowFullscreen ? Symbols.collapse : Symbols.expand).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).fontWeight(600).fontColor([$r('app.color.persona_switcher_ink')]) }
          Text(tr(this.narrowFullscreen ? 'sidebar_exit_fullscreen' : 'sidebar_enter_fullscreen')).fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor($r('app.color.persona_switcher_ink')).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
        }.width('100%').padding({left:8,right:8}).constraintSize({minHeight:PhoneStyle.sidebarMetric(44,this.environment.fontScale)})
      }.width('100%').padding(0).backgroundColor(Color.Transparent).accessibilityText(tr(this.narrowFullscreen ? 'sidebar_exit_fullscreen' : 'sidebar_enter_fullscreen')).onClick(() => this.toggleNarrowFullscreen(scope)).id('spaces.narrow_fullscreen')
    }.width(this.assistantMenuWidth()).padding(8).backgroundColor($r('app.color.persona_switcher_surface')).id('spaces.assistant_panel')
  } }
  private assistantMenuOptions(scope: string, epoch: number): CustomPopupOptions {
    return { builder: (): void => this.drawerManagerMenu(scope), placement: Placement.Bottom, width: this.assistantMenuWidth(),
      offset:{x:3,y:PhoneStyle.formSize(0,-1/3,this.environment.fontScale)}, enableArrow:true, arrowHeight:13, arrowWidth:26, targetSpace:0, radius:16, popupColor:$r('app.color.persona_switcher_surface'),
      backgroundBlurStyle:BlurStyle.NONE, mask:true, autoCancel:true, focusable:true,
      onStateChange:(state:PopupStateChangeParam):void => { if (!state.isVisible && epoch === this.assistantMenuEpoch) this.assistantMenuScope = ''; } };
  }
  @Builder assistantHeading(row: ResourceRow) {
    Row() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 8 }) {
          Stack({ alignContent: Alignment.BottomEnd }) {
            Image(this.look.avatarUri || $r('app.media.phone_persona_face')).width(38).height(38).objectFit(ImageFit.Cover).borderRadius(19)
            if (Wire.has(row.data(), 'online')) Circle().width(10).height(10)
              .fill(Wire.bool(row.data(), 'online') ? Colors.positive : Colors.secondary)
              .stroke(Colors.surface).strokeWidth(2)
          }
          Column({ space: 1 }) {
            Row({ space: 4 }) {
              Text(row.title || row.id).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('navTitle')).maxFontScale(Tokens.navigationTextMaxScale).fontWeight(FontWeight.Bold).fontColor(Colors.ink)
                .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
              SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%')
            if (this.managerLine(row)) Text(this.managerLine(row)).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.navigationTextMaxScale).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%')
          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) })
      }.width('100%').padding(0).backgroundColor(Color.Transparent)
        .accessibilityText([tr('phone_switch_assistant'), row.title || row.id, this.managerLine(row)].filter((s: string) => !!s).join(' · '))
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
  private drawerPlaceSelected(kind: string): boolean {
    if (kind === 'persona' && !this.wide()) {
      return this.peer() === 0 && !!this.model.mainId && this.mainDestination(this.phoneTop, this.phoneParam);
    }
    return this.activeModule() === kind;
  }
  @Builder drawerDivider() {
    ListItem() {
      Divider().color(Colors.divider).strokeWidth(Tokens.divider)
        .margin({left:12,right:12,top:this.wide() ? 4 : 8,bottom:this.wide() ? 6 : 8})
    }
  }
  @Builder spaceRow(kind: string) {
    if (this.matchesDrawer(this.spaceTitle(kind))) ListItem() {
      if (kind === 'persona' && this.look.sidebarConversationTreeEnabled) {
        SidebarDirectionEntry({ model: this.model, tree: this.sidebarDirectionTree, home: 'main', label: this.spaceTitle(kind),
          selected: this.drawerPlaceSelected(kind), onActivate: () => { if (this.drawerAcceptsTap()) this.openSpace(kind); },
          onTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row), content: () => { this.spaceRowLabel(kind); } })
      } else this.spaceRowLabel(kind)
    }.borderRadius(10).backgroundColor(this.drawerPlaceSelected(kind) ? this.wide() ? Colors.control : Colors.phoneDrawerSelection : Color.Transparent)
      .selectable(this.wide()).selected(this.wide() && this.drawerPlaceSelected(kind))
      .accessibilitySelected(this.drawerPlaceSelected(kind))
      .onClick(() => { if ((kind !== 'persona' || !this.look.sidebarConversationTreeEnabled) && this.drawerAcceptsTap()) this.openSpace(kind); }).id('spaces.' + kind)
  }
  @Builder private spaceRowLabel(kind: string) {
      Row({ space: 16 }) {
        SymbolGlyph(this.spaceSymbol(kind)).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.ink]).width(this.drawerMetric(24))
        Text(this.spaceTitle(kind))
          .fontSize(Tokens.typeSize('bodyUi',this.wide() ? Tokens.isCompactWidth(this.activeFoldLayout.masterWidth) : this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
        if ((kind === 'inbox' || kind === 'todo') && this.placeCount(kind) > 0) {
          Text(this.placeCount(kind)>99 ? '99+' : String(this.placeCount(kind)))
            .fontSize(Tokens.typeSize('caption',this.wide() ? Tokens.isCompactWidth(this.activeFoldLayout.masterWidth) : this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .textAlign(TextAlign.Center)
            .constraintSize({ minWidth: 22 })
            .padding({left:6,right:6,top:2,bottom:2}).backgroundColor(Colors.control).borderRadius(16)
            .maxLines(1)
            .accessibilityText(String(this.placeCount(kind))).id('spaces.count.' + kind)
        }
      }.padding({left:12,right:12,top:4,bottom:4}).constraintSize({minHeight:this.drawerMetric(44)}).width('100%')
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
          PhoneIconButton({symbol: $r('sys.symbol.magnifyingglass'), label:tr('search'), identity:'spaces.search_toggle', controlDiameter:this.drawerMetric(46),
            action:() => { if (this.drawerAcceptsTap()) { this.drawerSearch = ''; this.drawerSearching = true; } }})
        }.width('100%').padding({left:20,right:20,top:8,bottom:8})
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
        if (this.wide()) this.spaceRow('settings')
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
        }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.autoChatsSheetShown = true; } }).id('spaces.all_chats')
        if (this.model.connected) {
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.square_stack_3d')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
              Text(tr('spaces_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.spacesSheetShown = true; } }).id('spaces.domain_spaces')
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.pin')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.working]).width(this.drawerMetric(24))
              Text(tr('directions_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.directionsSheetShown = true; } }).id('spaces.directions_sheet')
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph(Symbols.search).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
              Text(tr('assistant_full_search_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.fullSearchSheetShown = true; } }).id('spaces.full_search')
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.checkmark_shield')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.ai]).width(this.drawerMetric(24))
              Text(tr('standing_auth_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.standingAuthSheetShown = true; } }).id('spaces.standing_auth')
          if (this.model.machines.length > 0 && supportsTerminalsDirectory(this.model.features, this.model.demo)) {
            ListItem() {
              Row({ space: 16 }) {
                SymbolGlyph($r('sys.symbol.code')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.teal]).width(this.drawerMetric(24))
                Text(tr(supportsHomeTerminal(this.model.features, this.model.demo) ? 'home_terminal_title' : 'terminals_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
            }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; if (supportsHomeTerminal(this.model.features, this.model.demo)) this.openHomeTerminal(); else this.openTerminalsFor(); } }).id('spaces.terminals')
          }
          if (this.model.connected && (this.model.features.includes('web_publishing') || this.model.demo)) {
            ListItem() {
              Row({ space: 16 }) {
                SymbolGlyph($r('sys.symbol.globe_badge_heart')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.link]).width(this.drawerMetric(24))
                Text(tr('web_publish_title')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
                SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
            }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.webPublishSheetOpen = true; } }).id('spaces.published_pages')
          }
        }
        if (starredStore.isOffered(this.model)) {
          ListItem() {
            Row({ space: 16 }) {
              SymbolGlyph($r('sys.symbol.star')).fontSize(String(this.drawerMetric(this.wide() ? 20 : 22))+'vp').fontColor([Colors.working]).width(this.drawerMetric(24))
              Text(tr('starred_messages')).fontSize(Tokens.typeSize('bodyUi', false)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.width('100%').constraintSize({ minHeight: this.drawerMetric(44) }).padding({ left: 12, right: 12 })
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.starredSheetShown = true; } }).id('spaces.starred')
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
          }.onClick(() => { if (this.drawerAcceptsTap()) { this.spacesShown = false; this.archivedSheetShown = true; } }).id('spaces.archived')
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
      }.width('100%').height('100%').padding({left:this.wide() ? 5 : 8,right:this.wide() ? 5 : 8,bottom:16})
      Row()
        .width('100%')
        .height(16)
        .linearGradient({
          direction: GradientDirection.Bottom,
          colors: [[Colors.surfaceTransparent, 0], [this.wide() ? Colors.surface : Colors.phoneDrawerSurface, 1]]
        })
        .hitTestBehavior(HitTestMode.None)
        .accessibilityLevel('no')
      }.width('100%').layoutWeight(1)
      }
      if (!this.wide()) {
        Row({space:8}) {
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
          Blank().layoutWeight(1)
          PhoneIconButton({symbol:Symbols.gear,label:tr('settings'),identity:'spaces.settings',controlDiameter:this.drawerMetric(46),action:() => { if (this.drawerAcceptsTap()) this.openSpace('settings'); }})
            .bindSheet($$this.phoneSettingsShown, this.phoneSettings(), {height: this.compactFormHeight(),showClose:false,dragBar:false,backgroundColor:Colors.sheetBackground,
              onWillDismiss:(dismiss:DismissSheetAction) => {
                if (dismiss.reason === DismissReason.PRESS_BACK && this.phoneSettingsPage) this.backPhoneSetting();
                else dismiss.dismiss();
              }})
        }.width('100%').padding({left:20,right:20,top:12,bottom:6})
      }
    }.width('100%').height('100%').padding({bottom:this.spacesInset + 12}).backgroundColor(this.wide() ? Colors.surface : Colors.phoneDrawerSurface)
      .id('shell.spaces.content').onAreaChange(() => this.measureSpaces())
  }
  private measureSpaces(): void {
    if (!this.spacesLayoutReady) return;
    const value = nativeSheetInset(this.getUIContext(), 'shell.spaces.content', this.environment.safeBottomPx);
    if (Math.abs(value - this.spacesInset) > 0.1) this.spacesInset = value;
  }
  @Monitor('environment.safeBottomPx') safeBottomChanged(): void { this.measureSpaces(); }
  @Monitor('showSheet', 'spacesShown') modalChanged(): void {
    if (!this.showSheet && this.sheetKind === 'connect') {
      this.pairingRevision++; this.scanRevision++; phonePasswordLogin.cancel();
      this.scanning = false; this.passwordAuthorizing = false; this.clearPairTransport();
    }
    if (!this.showSheet && !this.spacesShown) this.ensureMainDestination();
  }
  private openHistory(): void { this.stack.pushPath({ name: 'history', param: JSON.stringify(this.detailModel.selected) }); this.savePath(); }
  private openTools(path: string = '', tab: number = 0): void { const data = Wire.record(JSON.parse(JSON.stringify(this.detailModel.selected)) as Object); if (path) data['open_file'] = path; if (tab) data['entry_tab'] = tab; this.stack.pushPath({ name: 'tools', param: JSON.stringify(data) }); this.savePath(); }
  private destinationMenuItems(name: string, param: Object): NavigationMenuItem[] {
    if (name === 'knowledge' && this.routeRow(param).path === 'recordings') {
      return [{ value: tr('tags'), symbolIcon: new SymbolGlyphModifier($r('sys.symbol.label')), isEnabled: this.targetReady(name, param),
        action: () => { if (this.activeChild === this.childKey(name, param)) this.recordingEditRevision++; } }];
    }
    if (name === 'settings' && this.isAdminPage(this.settingsKind(param))) return this.adminMenus(name, param);
    if (name === 'extension' && this.applicationAllowed(param)) return this.extensionMenus(name, param);
    if (this.mainDestination(name, param)) return [];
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
    return showDirectionBadges(this.model.publicPlacementRead, this.placementFormFactor(), this.model.conversationPinsOrthogonal());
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
    if (this.mainDestination(name, param)) return this.wide() ? !this.rail() : this.compactPaletteOnRight();
    return this.wide() ? !this.hideChatTitle(name, param) : this.compactChatMenu(name);
  }
  private pinnedChatActions(name: string, param: Object): ChatActionEntry[] {
    return this.hasChatActionTitle(name, param) ?
      pinnedConversationActions(this.chatHeaderLayout, () => this.collectChatActions(name, param)) : [];
  }
  @Builder placedChatTitleActions(name: string, param: Object, diameter: number, showTopicsBadge: boolean = true) {
    ConversationHeaderShortcuts({ model: this.detailModel, layout: this.chatHeaderLayout, actions: this.pinnedChatActions(name, param),
      diameter: diameter, showTopicsBadge: showTopicsBadge,
      onTopics: () => { this.topicsConversationId = this.detailModel.selected.session || this.detailModel.selected.id; this.topicsSheetShown = true; },
      canRun: (menuID: string) => this.pinnedChatActions(name, param).some((action: ChatActionEntry) => action.identity === menuID) })
  }
  @Computed get placedChatMenuActions(): ChatActionEntry[] {
    return compactWorkspaceMenu(this.shellFor(this.detailModel),
      overflowConversationActions(this.chatMenuActions, this.chatHeaderLayout, this.pinnedChatActions(this.shownName, this.shownParam)));
  }
  private placementFormFactor(): UIPlacementFormFactor { return this.wide() ? 'regular' : 'compact'; }
  @Builder chatActionsMenu() {
    TitleSessionActionsMenu({ model: this.detailModel, reviewMenu: this.sessionReviewMenu, actions: this.placedChatMenuActions, revision: this.chatMenuRevision })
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
    if (!deviceFeatures.canStartVoice() && !this.model.demo && deviceFeatures.voiceCallsOffer) this.speechSetupSheetOpen = true;
    else this.openSettings('voice', true);
  }
  private appendWave40ChatActions(owner: ClientModel, valid: () => boolean, sheets: ChatActionEntry[], isMainChat: boolean, isSubagentChat: boolean): void {
    buildWave40ChatActions(this.getUIContext(), owner, valid, sheets, isSubagentChat, (row: ResourceRow) => { this.agentSharingRow = row; this.agentSharingSheetOpen = true; }, (deletedId: string) => { this.onConversationDeleted(deletedId); });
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
    if (owner.connected && owner.selected.kind==='conversation' && owner.repo().isDefaultManager() && this.directionPermissionRoutes.hasFiling() &&
      this.directionPermissionRoutes.directions.some((direction:ChatDirection)=>direction.id===(owner.selected.session || owner.selected.id))) {
      sheets.push({title:tr('phone_default_permissions'),identity:'direction-default-permissions',group:'controls',symbol:$r('sys.symbol.checkmark_shield'),
        action:()=>{ if (valid()) { this.directionPermissionsTarget=JSON.stringify([owner.scope(),owner.selected.key()]);
          this.directionPermissionsVisible=true; } }});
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
    if (main && name === 'conversation' && owner.target(owner.selected) === this.model.target(main)) {
      sheets.push({ title: tr('background_activity'), identity: 'background-activity-menu', group:'workspace', symbol:$r('sys.symbol.bolt'), action: () => { if (valid()) this.openActivity(); } });
    }
    if (owner.isChat() && owner.selected.machine) sheets.push({ title: tr('interaction_history'), group:'workspace', symbol:$r('sys.symbol.clock'), action: () => { if (valid()) this.openHistory(); } });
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
            this.topicsConversationId = owner.selected.session || owner.selected.id;
            this.topicsSheetShown = true;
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
  private showChatActions(name: string, param: Object): void {
    if (this.activeChild !== this.childKey(name, param) || !this.targetReady(name, param)) {
      this.dismissChatActions();
      return;
    }
    this.chatMenuRevision++;
    this.chatMenuActions = guardConversationLayoutActions(this.collectChatActions(name, param), () => this.placedChatMenuActions);
    this.sessionReviewMenu?.syncTarget(this.detailModel);
    if (this.sessionReviewMenu?.eligible(this.detailModel)) { void this.sessionReviewMenu.refresh(this.detailModel); }
    const body = this.mainDestination(name, param) || this.hideChatTitle(name, param);
    this.chatTitleMenuVisible = !body; this.chatBodyMenuVisible = body;
  }
  @Builder sidebarChats(drawer: boolean) {
    SidebarConversationGroups({ model: this.model, actions: this.conversationGroupActions, sections: this.sidebarGroups.sections, groupAction: this.sidebarGroups.action,
      tree: this.sidebarDirectionTree, treeEnabled: this.look.sidebarConversationTreeEnabled, onTreeTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row),
      recent: this.recentConversationRowBindings, order: this.conversationRowBindings, directions: this.directionRowBindings, pinned: this.pinnedConversationRowBindings, drawer, expanded: this.recentExpanded,
      search: drawer ? this.drawerSearch : '', derived: this.derivedSidebar, filter: this.derivedFilter,
      onSelectFilter: (index: number) => { this.derivedFilter = index; },
      selectedKey: this.chatSelectionShown('conversation') && this.detailModel === this.model ? this.model.target() : '',
      label: (row: ResourceRow): string => this.drawerRowLabel(row),
      recentChatMenuAvailable: (binding: BoundRow<ResourceRow>): boolean => canReorderRecentChat(this.model, binding.value, this.conversationRowBindings.length),
      onOpen: (row: ResourceRow) => { if (!drawer) this.openRow(row); else if (this.drawerAcceptsTap()) this.openPickedChat(row); },
      onVisible: (row: ResourceRow, ratio: number) => this.sidebarRowVisible(row, ratio),
      onToggle: () => { if (this.drawerAcceptsTap()) this.recentExpanded = !this.recentExpanded; },
      tile: (binding: BoundRow<ResourceRow>, showState: boolean): void => this.sidebarChatTile(binding, drawer, showState) })
  }
  private sidebarRowVisible(row: ResourceRow, ratio: number): void {
    const key = this.model.scope() + this.model.target(row);
    if (ratio < 0) this.rowVisibility.delete(key); else this.rowVisibility.set(key, ratio);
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
    if (!this.sidebarMounted) return;
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager]);
    this.sidebarTaskHistory.refresh(this.model,this.spacesShown || this.chatSearchShown && !this.startSearchInAgents || this.wide() && !this.rail());
    const filteredConvs = filterSidebarConversationRows(this.model.conversations.filter((c: ResourceRow) => !isDeletedConversation(c.data())), isSidebarDerivedNavEnabled(), (c: ResourceRow) => Wire.bool(c.data(), 'derived'), (c: ResourceRow) => Wire.text(c.data(), 'sidebar_kind', c.kind));
    this.conversationGroupActions.bind(this.model);
    const groups = this.sidebarGroups.project(this.model, filteredConvs, this.sidebarTaskHistory.known(this.model.scope()),
      this.conversationGroupActions, this.derivedSidebar ? this.derivedFilter : -1, this.sidebarDirectionTree.runningConversationIds());
    this.directionRowBindings = reconcileBoundRows(this.directionRowBindings, groups.directions,
      (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    this.pinnedConversationRowBindings = reconcileBoundRows(this.pinnedConversationRowBindings, groups.pinned,
      (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    this.recentConversationRowBindings = reconcileBoundRows(this.recentConversationRowBindings, groups.recent,
      (row: ResourceRow) => row.key(), this.conversationBindingOwner, this.model, this.conversationBindingScope, scope);
    this.conversationRowBindings = this.sidebarGroups.orderBindings;
    this.conversationBindingOwner = this.model;
    this.conversationBindingScope = scope;
  }
  @Builder private drawerNarrowTile(binding: BoundRow<ResourceRow>, showState: boolean = true) {
    Row({space:12}) {
      AssistantChatTitle({title:sidebarConversationTitle(binding.value,tr),source:assistantChatSource(binding.value,this.sidebarTaskHistory.known(this.model.scope())),
        isDirection:isDirectionLeader(Wire.parse(this.model.sidebarConfig), binding.value.session || binding.value.id),
        showDirectionBadges: this.showDirectionBadges, gap:12,identity:'drawer.mark.'+binding.value.id}).layoutWeight(1)
      if (showState || assistantChatState(binding.value) === 'unread' ||
        (assistantChatState(binding.value) === 'needs_you' && Wire.number(binding.value.data(), 'pending_interactions') <= 0)) {
        AssistantChatStateMark({state:assistantChatState(binding.value),identity:'drawer.mark.'+binding.value.id})
      }
    }.width('100%').constraintSize({minHeight:this.drawerMetric(44)}).padding({left:12,right:12})
  }
  private drawerRowLabel(row: ResourceRow): string {
    return sidebarConversationLabel(row,this.sidebarTaskHistory.known(this.model.scope()),
      this.model.language === 'default' ? i18n.System.getSystemLanguage() : this.model.language,Date.now(),tr);
  }
  private openSidebarTreeTarget(row: ResourceRow): void {
    if (!this.drawerAcceptsTap()) return;
    if (row.kind === 'todo') { this.spacesShown = false; this.directionsSheetShown = false; void this.openLinkedResource(row); }
    else this.openPickedChat(row);
  }
  @Builder state() {
    if (this.model.busy) LoadingProgress().height(Tokens.touch).width(Tokens.touch)
    if (this.model.error) {
      ListItem() { Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',Tokens.isCompactWidth(this.activeFoldLayout.masterWidth))).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).padding(Tokens.page) }
    }
  }
  private retryRoot(): void {
    if (this.navigationRestoredScope !== this.model.scope()) { this.activeScope = ''; this.model.error = ''; this.restoreScope(); }
    else if (this.model.connected) { this.model.error = ''; this.defaultMainAttempt = ''; this.model.refresh().then(() => this.ensureMainDestination()); }
    else this.model.foregrounded();
  }
  @Builder connectionState() {
    Row({ space: Tokens.gap }) { Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',Tokens.isCompactWidth(this.activeFoldLayout.masterWidth))).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).layoutWeight(1)
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.retryRoot())
    }.padding(Tokens.inset)
  }
  private isMainChatSelected(): boolean {
    return this.chatSelectionShown('conversation') && this.detailModel === this.model &&
      this.detailModel.selected.id === this.model.mainId && this.detailModel.selected.kind === 'conversation' &&
      (!this.model.mainMachineId || this.detailModel.selected.machine === this.model.mainMachineId);
  }
  @Builder private wideSidebarMainLabel() {
    Row({ space: Tokens.inset }) { Image(this.look.avatarUri || $r('app.media.foreground')).width(Tokens.symbol).height(Tokens.symbol).objectFit(ImageFit.Contain); Text(tr('main_chat')).fontSize(Tokens.typeSize('bodyUi',Tokens.isCompactWidth(this.activeFoldLayout.masterWidth))).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1) }.padding({ left: 12, right: 12, top: Tokens.inset, bottom: Tokens.inset }).constraintSize({ minHeight: Tokens.header }).width('100%')
  }
  @Builder personaList() {
    List() {
      if (this.model.error) ListItem() { this.connectionState() }
      ListItemGroup() {
      ListItem() {
        SidebarDirectionEntry({ model: this.model, tree: this.sidebarDirectionTree, home: 'main', selected: this.isMainChatSelected(),
          onActivate: () => this.openMain(), onTarget: (row: ResourceRow) => this.openSidebarTreeTarget(row), content: () => { this.wideSidebarMainLabel(); },
          onHeaderVisibility: (visible: boolean, ratio: number) => { this.mainRowVisible = visible ? ratio : 0; this.visibilityEpoch++; } })
      }.borderRadius(10).backgroundColor(this.isMainChatSelected() ? Colors.control : Color.Transparent)
        .selectable(true).selected(this.isMainChatSelected()).id('persona.main')
      }.backgroundColor(Colors.surfaceTransparent)
      this.sidebarChats(false)
      ListItem() {
        Divider().strokeWidth(0.5).color(Colors.divider).margin({ left: 12, right: 12, top: 6, bottom: 6 })
      }
      ListItemGroup() {
      ForEach(this.arrangedSpaces('wide'), (kind: string) => {
        this.spaceRow(kind)
      }, (kind: string) => kind)
      }.backgroundColor(Color.Transparent)
    }.width('100%').height('100%').backgroundColor(Colors.phoneDrawerSurface).padding({ left: 8, right: 8, bottom: Tokens.listTail })
  }
  private activeModule(): string {
    if (!this.activeChild) return '';
    const names = this.stack.getAllPathName();
    for (let index = names.length - 1; index >= 0; index--) {
      const name = names[index];
      const value: Object | undefined = this.stack.getParamByIndex(index) as Object | undefined;
      const param = typeof value === 'string' ? value : '';
      if (name === 'overview') return 'overview';
      if (name === 'resources_hub') return 'resources';
      if (name === 'resources') return param;
      if (['todo', 'knowledge', 'inbox'].includes(name)) return name;
      if (name === 'settings_root') return 'settings';
      if (name === 'settings') return this.settingsKind(param) === 'machines' ? 'resources' : 'settings';
      if (name === 'applications' || name === 'extension' && !!Wire.text(this.routeRow(param).data(), 'navigation_extension')) return 'applications';
      if (['conversation', 'session', 'assistant', 'tools', 'history'].includes(name)) return 'chat';
    }
    return '';
  }
  private chatSelectionShown(kind: string): boolean {
    return this.activeModule() === 'chat' && this.stack.getAllPathName().includes(kind);
  }
  private readingAgentDetail(): boolean {
    return this.model.section === 1 && this.detailModel.selected.kind === 'session' &&
      (!!this.activeChild || this.stack.getAllPathName().includes('session'));
  }
  private openAgentRepositoryRoute(kind: string, key: string): void {
    if (this.model.section !== 1) return;
    const tree = this.projectCatalog.tree(key);
    if (kind === 'start') {
      if (tree?.canStart) this.prepareAgent(undefined,tree);
    } else if (kind === 'project_tree' && tree ||
      kind === 'project' && this.projectCatalog.projects.some((project:PersonaProject) => project.key === key) ||
      kind === 'machine_projects' && this.projectCatalog.projects.some((project:PersonaProject) => project.hostKey === key)) {
      this.pushPlace(kind,key);
    }
  }
  @Builder agentsList() {
    AgentListPage({ projectCatalog:this.projectCatalog, placementFormFactor:this.placementFormFactor(), showsNewAgent:true, onNewAgent:() => { this.openSheet('newagent'); },
      forwardState:this.chatForward, onForwardNewAgent:():void => { void this.prepareAgent(undefined,undefined,true); },
      onRepositoryOpen:(kind:string,key:string) => this.openAgentRepositoryRoute(kind,key),
      onRepositoryChanged:(tree:ProjectWorktree,change:WorktreeChange) => { this.worktreeChanged(tree,change,'agent_repositories',():boolean => this.model.section === 1 && this.agentWorkspace.groupingMode === 'repo' && (this.wide() || !this.stack.size())).catch((err:Error) => this.model.reportError(err)); },
      onOpenTodo:(row:ResourceRow) => this.openLinkedResource(row), onSearchMode:(editing:boolean)=>{this.agentSearching=editing;}, onOpenTerminals: () => { this.openTerminalsFor(); }, dismissSearchRevision: this.dismissSearchRevision, closeSpaceDismissRevision: this.closeSpaceDismissRevision, keyboardCommand: this.model.section === 1 ? this.listKeyboardCommand : '', keyboardSeq: this.model.section === 1 ? this.listKeyboardSeq : 0, onDropPayloadOnAgent: (row: ResourceRow, payload: CrossPaneDropPayload) => this.handleDropPayloadOnAgent(row, payload), onCloseSpaceOpenChange: (open: boolean) => { this.closeSpaceSheetOpen = open; }, compactRoot:!this.wide() && !this.rail(), model: this.model, workspace: this.agentWorkspace, retainWorkspace: true, active: this.model.section === 1 && (this.wide() || this.rail() || !this.phoneTop), selectedRow: this.detailModel.selected, selectionVisible: this.chatSelectionShown('session'), rail: this.rail(), readingDetail: this.readingAgentDetail(),
      onOpen: (row: ResourceRow) => this.openRow(row), onOpenUnreadSide: (parentRow: ResourceRow, sideKey: string) => this.openUnreadSideSession(parentRow, sideKey), onVisible: (row: ResourceRow, ratio: number) => {
        this.rowVisibility.set(this.model.scope() + row.key(), ratio); if (row.key() === this.detailModel.selected.key()) this.visibilityEpoch++;
      } })
  }
  @Builder inboxList() {
    InboxWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: this.model, visible: this.model.section === 2, phoneList:!this.wide(), refreshRevision: this.inboxRefreshRevision, toolbarActions:!this.wide() && this.rootModuleMenuKind()==='inbox', composeRevision:this.inboxComposeRevision, keyboardCommand: this.model.section === 2 ? this.listKeyboardCommand : '', keyboardSeq: this.model.section === 2 ? this.listKeyboardSeq : 0, requestedTab: this.inboxTabRequest, tabRequestSeq: this.inboxTabRequestSeq, historyFocusId: this.inboxHistoryFocusId, onTabChanged: (tab: InboxWorkspaceTab) => { this.inboxActiveTab = tab; }, onComposeAvailability:(enabled:boolean) => { if (this.model.section===2 && !this.phoneTop) { this.inboxComposeScope=this.inboxPermissionOwner();this.inboxComposeAvailable=enabled; } }, onChanged: () => this.inboxRefreshRevision++, onOpen: (row: ResourceRow) => this.openRow(row), onOpenResource: (row: ResourceRow) => this.openLinkedResource(row), onOpenHistoryTodo: (todoId: string) => { const todo = this.model.todos.find((r: ResourceRow) => r.id === todoId); if (todo) this.openLinkedResource(todo); else if (this.model.todosPageVisible()) this.openSpace('todo'); }, onOpenHistoryTaskRun: (_taskId: string, _runId?: string) => { this.openSpace('schedules'); }, onOpenHistorySettings: () => { this.openSettings('notifications'); }, onOpenWeeklyReview: (reviewId?: string) => { this.openWeeklyReviewSheet(reviewId || ''); }, onLink: (address: string) => this.openReader(address),
      onHandoff: (row: ResourceRow) => this.openLinkedResource(row), onBatchHandoffPrompt: (snippet: string, count: number) => this.handleBatchHandoffPrompt(snippet, count), onOpenTriageSettings: () => { this.openSettings('triage', false); } })
  }
  private openFromPhoneSettings(page: string): void {
    page = this.normalizeSettingsPage?.(page) ?? page;
    if (page === 'navigation_order') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.navigationOrderSheetShown = true;
      return;
    }
    if (page === 'standing_authorizations') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.standingAuthSheetShown = true;
      return;
    }
    if (page === 'assistant_notifications') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.openInboxHistory();
      return;
    }
    if (page === 'weekly_review') { this.phoneSettingsShown = false; this.spacesShown = false; this.openWeeklyReviewSheet(); return; }
    if (page === 'push_intercepts') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.pushInterceptsSheetShown = true;
      return;
    }
    if (page === 'owner_approval') {
      this.phoneSettingsShown = false;
      this.spacesShown = false;
      this.ownerApprovalSheetShown = true;
      return;
    }
    if (phoneSettingsLink(page)) {
      if (page === 'appearance' || page === 'phone_agent_layout' || page === 'phone_look_layout') this.ensureAgentWorkspace();
      this.phoneSettingsTrail = pushPhoneSetting(this.phoneSettingsTrail, page);
      return;
    }
    if (!this.model.profile.id && ['notifications', 'translation', 'diagnostics'].includes(page)) { if (this.phoneSettingsTrail[this.phoneSettingsTrail.length - 1] !== page) this.phoneSettingsTrail = this.phoneSettingsTrail.concat([page]); return; }
    this.suspendPhoneSettings('settings');
    this.openSettings(page);
  }
  private suspendPhoneSettings(destination:string):void {
    this.phoneSettingsDepth = this.stack.size();
    this.phoneSettingsOwner = this.model.scope();
    this.phoneSettingsReturnRoute = destination;
    this.phoneSettingsShown = false;
    this.spacesShown = false;
  }
  private enterPhoneSettingsMachine(row:ResourceRow):void {
    const profile = this.model.profile;
    if (this.phoneSettingsShown && this.phoneSettingsPage === 'machines' && !this.phoneSettingsMachine &&
        row.id && row.group === profile.id && (!profile.manager || row.manager === profile.manager)) {
      // A new visit must have its own identity even if the directory reuses the same row.
      this.phoneSettingsMachine = NavigationContext.rowFrom(JSON.stringify(row));
    }
  }
  @Computed get phoneSettingsMachineTitle():string {
    const selected = this.phoneSettingsMachine;
    if (!selected) return '';
    return this.model.directoryMachines.find((row:ResourceRow) => row.key() === selected.key())?.title || selected.id;
  }
  private leavePhoneSettingsMachine(destination:string, origin:ResourceRow | undefined):boolean {
    if (!this.phoneSettingsShown || this.phoneSettingsPage !== 'machines' || this.phoneSettingsMachine !== origin) return false;
    this.suspendPhoneSettings(destination);
    return true;
  }
  private backPhoneSetting():void {
    if (this.phoneSettingsPage === 'machines' && this.phoneSettingsMachine) { this.phoneSettingsMachine = undefined; return; }
    if (this.phoneSettingsPage==='phone_inbox_sources' && this.inboxSourcesNav.back()) return;
    this.phoneSettingsTrail=this.phoneSettingsTrail.slice(0,-1);
  }
  @Monitor('detailModel.selected','detailModel.profile','detailModel.connected','detailModel.features','detailModel.sidebarConfig')
  updateDirectionPermissionRoutes():void {
    const owner=this.detailModel;
    if (this.directionPermissionsVisible && (!owner.connected || this.directionPermissionsTarget!==JSON.stringify([owner.scope(),owner.selected.key()]))) this.directionPermissionsVisible=false;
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
    this.openSheet('connect');
  }
  @Monitor('showSheet') restorePairingSettings():void {
    if (this.showSheet || !this.pairingSettingsOwner) return;
    const owner=this.pairingSettingsOwner;this.pairingSettingsOwner='';
    if (owner===this.model.scope() && !this.wide()) { this.spacesShown=true;this.phoneSettingsShown=true; }
  }
  private compactFormHeight(): number | SheetSize {
    if (!this.fullHeightPhone()) return SheetSize.LARGE;
    const ui = this.getUIContext(), env = this.environment;
    // Leave the status area visible and retain a margin above a taller native cutout.
    return ui.px2vp(env.windowHeightPx) - Math.max(Tokens.compactStatusInset, ui.px2vp(env.safeTopPx) + 8);
  }
  private fullHeightPhone(): boolean {
    const ui = this.getUIContext(), env = this.environment;
    const width = ui.px2vp(env.windowWidthPx), height = ui.px2vp(env.windowHeightPx);
    return env.isFullScreen && !env.nativeHoverAvailable && width > 0 && width < 600 && height >= 600 && height > width;
  }
  private compactNavigationInset(): number {
    if (!this.model.profile.id || !this.fullHeightPhone() || this.environment.safeTopPx <= 0) return 0;
    return Math.max(0, Tokens.compactStatusInset - this.getUIContext().px2vp(this.environment.safeTopPx));
  }
  private knowledgeSurface(): boolean {
    return this.phoneTop === 'resources' && this.phoneParam === 'knowledge' ||
      ['knowledge', 'knowledge_meetings', 'recordings'].includes(this.phoneTop);
  }
  private compactInsetEdges(): LayoutSafeAreaEdge[] {
    const bottom = this.model.profile.id && this.fullHeightPhone() && !this.environment.keyboardHeightPx &&
      !this.drawerFraction && !this.chatSearchShown && this.knowledgeSurface();
    return bottom ? [LayoutSafeAreaEdge.TOP, LayoutSafeAreaEdge.BOTTOM] : [LayoutSafeAreaEdge.TOP];
  }
  private compactInsetSurface(): ResourceColor {
    if (!this.model.profile.id || !this.fullHeightPhone()) return Color.Transparent;
    if (this.drawerFraction > 0) return Colors.phoneDrawerSurface;
    if (this.chatSearchShown && this.startSearchInAgents) return Colors.grouped;
    const page = this.phoneTop;
    if (this.knowledgeSurface() || page === 'resources' && (this.phoneParam === 'todo' || this.phoneParam === 'health') || page === 'project_tree' ||
      page === 'settings' && this.settingsKind(this.phoneParam) === 'machines') return Colors.grouped;
    if (!page && (this.projectPlace() ? this.projectSearching : this.model.section === 1)) return Colors.grouped;
    return Color.Transparent;
  }
  @Builder phoneMachineDirectory(selected:ResourceRow | undefined) {
    IndexPhoneMachineDirectoryHost({
      model: this.model,
      selected: selected,
      active: this.phoneSettingsShown && this.phoneSettingsMachine === selected,
      onMachine: (row: ResourceRow) => this.enterPhoneSettingsMachine(row),
      onComputer: (row: ResourceRow) => {
        if (selected && row.key() === selected.key() && this.leavePhoneSettingsMachine('computer', selected)) this.openComputer(row);
      },
      onDetails: (row: ResourceRow) => {
        if (selected && row.key() === selected.key() && this.leavePhoneSettingsMachine('machine_settings', selected))
          this.pushPlace('machine_settings', JSON.stringify(row));
      },
      onManage: () => {
        if (this.leavePhoneSettingsMachine('machine_settings', undefined)) this.pushPlace('machine_settings', '');
      },
      onSession: (row: ResourceRow) => {
        if (selected && row.group === selected.group && row.manager === selected.manager && row.machine === selected.id)
          this.openLinkedResource(row, (destination: string): boolean => this.leavePhoneSettingsMachine(destination, selected));
      },
      onStorageMap: (row: ResourceRow) => {
        this.phoneSettingsShown = false;
        this.spacesShown = false;
        this.storageUsageRow = row;
        this.storageUsageSheetShown = true;
      },
      onTerminals: (row: ResourceRow) => {
        this.phoneSettingsShown = false;
        this.spacesShown = false;
        this.openTerminalsFor(row);
      },
      onRemoved: (machineId: string) => { this.onMachineRemoved(machineId); }
    })
  }
  @Builder phoneSettings() { SystemThemeScope() {
    Column() {
      if (this.phoneSettingsPage || !this.phoneSettingsQuery.trim()) Row() {
        if (this.phoneSettingsPage) PhoneIconButton({symbol:'navigationBack',
          label:this.phoneSettingsPage === 'machines' ? tr(this.phoneSettingsMachine ? 'phone_machines' : 'settings') : tr('back'),identity:'settings.back',
          action:() => { this.backPhoneSetting(); }})
        else PhoneIconButton({symbol:'navigationClose',label:tr('close'),identity:'settings.close',
          action:() => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; }})
        Text(this.phoneSettingsPage === 'machines' ? this.phoneSettingsMachineTitle :
          this.phoneSettingsPage==='phone_inbox_sources' ? this.inboxSourcesNav.title || tr('phone_inbox_sources') :
          this.phoneSettingsPage === 'appearance' ? '' : this.phoneSettingsPage === 'phone_language_options' ? tr('language') : this.phoneSettingsPage ? tr(this.settingsLabel(this.phoneSettingsPage)) : tr('settings'))
          .layoutWeight(1).textAlign(TextAlign.Center)
          .fontSize(Tokens.typeSize('navTitle',this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
          .fontWeight(FontWeight.Bold).fontColor(Colors.ink)
        Blank().width(PhoneStyle.bar)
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
        SettingsDirectory({advanced:true,elevated:true,model:this.model,label:(key:string):string=>this.settingsLabel(key),
          onOpen:(key:string)=>this.openFromPhoneSettings(key)}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_inbox_sources') {
        PhoneInboxSources({model:this.model,navigation:this.inboxSourcesNav,onAsk:(text:string)=>this.askFromInboxSources(text),
          onWeb:(address:string)=>this.openReader(address)}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_default_permissions') {
        List() { PhoneDefaultPermissionSection({model:this.model,elevated:true}) }.width('100%').layoutWeight(1).padding(16)
      } else if (this.phoneSettingsPage==='phone_native_alarms') {
        PhoneAlarmsSettings({elevated:true,active:this.phoneSettingsShown}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='phone_xiaoyi') {
        XiaoYiSettingsPage({model:this.model,elevated:true}).layoutWeight(1)
      } else if (this.phoneSettingsPage==='labs') {
        LabsSettingsPage({model:this.model,active:this.phoneSettingsShown}).layoutWeight(1)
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
              this.suspendPhoneSettings('settings');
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
        SettingsV2View({ elevated: true, model: this.model, category: parseSettingsV2CategoryPage(this.phoneSettingsPage), label: (key: string): string => this.settingsLabel(key), onOpen: (key: string) => this.openFromPhoneSettings(key), onStartFirstChat: () => { this.phoneSettingsShown = false; this.openSpace('persona'); } }).layoutWeight(1)
      } else if (['notifications', 'translation', 'diagnostics'].includes(this.phoneSettingsPage)) {
        SettingsPage({ model: this.model, page: this.phoneSettingsPage, active: this.phoneSettingsShown, agentWorkspace: this.agentWorkspace, onOpen: (key: string) => this.openFromPhoneSettings(key) }).layoutWeight(1)
      } else if (this.phoneSettingsPage) {
        PhoneSettingsOptions({elevated:true,model:this.model,page:this.phoneSettingsPage,label:(key:string):string => this.settingsLabel(key),
          onOpen:(key:string) => this.openFromPhoneSettings(key)}).layoutWeight(1)
      } else Column() { this.settingsRoot(true) }.width('100%').layoutWeight(1)
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('settings.sheet')
  } }
  @Builder private settingsRoot(elevated: boolean) {
    SettingsV2Home({ elevated, model: this.model, initialQuery: elevated ? this.phoneSettingsQuery : '', showDismissSearch: elevated, onQueryChange: (v: string) => { if (elevated) this.phoneSettingsQuery = v; }, onDismissSearch: () => { if (elevated) { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; } }, onStartFirstChat: () => { this.phoneSettingsShown = false; this.openSpace('persona'); }, onPair: () => this.pairFromSettings(), onDemo: () => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; this.model.useDemo(); }, onExitDemo: () => { this.phoneSettingsQuery = ''; this.phoneSettingsShown = false; void this.exitDemoMode(); }, label: (k: string): string => this.settingsLabel(k), onOpen: (k: string) => { if (elevated) this.openFromPhoneSettings(k); else this.openSettings(k); } })
  }
  @Builder settingsList() { this.settingsRoot(false) }
  private async worktreeChanged(tree: ProjectWorktree, change: WorktreeChange, origin: string, atOrigin: () => boolean): Promise<void> {
    const root = this.model, scope = root.scope(), epoch = root.connectionGeneration(), stack = this.stack;
    const names = stack.getAllPathName(), intent = this.navigationIntent, section = this.model.section;
    const source = new ResourceRow(); source.group = tree.group; source.manager = tree.manager;
    const owner = root.directoryOwnerFor(source), ownerEpoch = owner?.connectionGeneration(), ownerScope = owner?.scope();
    const live = (): boolean => root.owns(epoch, scope) && this.model === root;
    const stay = (): boolean => live() && this.stack === stack && this.navigationIntent === intent && this.model.section === section && atOrigin();
    const fromDetail = origin === 'project_tree', browser = origin === 'agent_repositories' ? this.projectCatalog.agentBrowser : this.projectCatalog.browser;
    const created = change.created;
    if (created) {
      if (!created.receiptCurrent?.()) return;
      const available = (): boolean => {
        const machine = root.directoryMachines.find((row:ResourceRow) => row.group === created.group &&
          row.manager === created.manager && row.id === created.machine);
        const known = this.projectCatalog.tree(created.key);
        return !!machine && this.agentMachineOnline(machine) && (!known || known.canStart && known.matchesCreated(created));
      };
      if (owner && available() && stay() && !this.showSheet) {
        this.projectCatalog.selectCreated(created);
        browser.selectedTree = created.key; browser.selectedSession = '';
        if (fromDetail) this.pushPlace('project_tree',created.key);
        const childIntent = this.navigationIntent;
        const stillSelected = (): boolean => live() && created.receiptCurrent?.() === true && available() && !!this.projectCatalog.selectedWorktree(created.key) && this.stack === stack &&
          this.navigationIntent === childIntent && this.model.section === section &&
          (fromDetail ? this.stack.getAllPathName().slice(-1)[0] === 'project_tree' && this.stack.getParamByIndex(this.stack.size()-1) === created.key :
            atOrigin() && browser.selectedTree === created.key);
        void this.prepareAgent(undefined,created,false,stillSelected);
      }
    }
    if (owner && (change.action === 'create' || change.action === 'clean')) {
      try { await this.projectCatalog.saveParent(owner, tree, change.id, change.action === 'create' ? change.path : '', change.parent); }
      catch (_) { /* The host mutation succeeded; its inventory remains authoritative. */ }
    }
    if (!live()) return;
    if (change.action === 'clean' && this.projectCatalog.createdSelection?.key === tree.key) this.projectCatalog.createdSelection = undefined;
    if (change.action === 'clean' && stay()) {
      const index = names.findIndex((name: string, i: number) => name === 'project_tree' && stack.getParamByIndex(i) === tree.key);
      if (index === 0) stack.clear(); else if (index > 0) stack.popToIndex(index - 1);
      this.savePath();
    }
    this.projectCatalog.notice = tr(change.action === 'create' ? 'tree_created' : change.action === 'rename' ? 'tree_renamed' : change.branchRetained ? 'tree_cleaned_branch' : 'tree_cleaned');
    await this.projectCatalog.refresh(root);
    if (change.action === 'create' && !created && change.id !== tree.sourceId && change.parent === tree.sourceId && owner?.connected && ownerEpoch !== undefined && ownerScope !== undefined && owner.owns(ownerEpoch,ownerScope) && stay()) {
      const key = JSON.stringify([tree.group, tree.manager, tree.machine, tree.source, change.id]), actual = this.projectCatalog.tree(key);
      if (actual && actual.cwd === change.path && actual.branch === change.branch) {
        browser.selectedTree = actual.key; browser.selectedSession = '';
        if (fromDetail) this.pushPlace('project_tree',key);
      }
    }
  }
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
          topContentInset: name === 'projects' && this.floatingProjectHeader ? Math.max(this.peerActionSize(), this.peerSegmentHeight()+8) + 4 : 0,
          onMachine: (tree: ProjectWorktree) => this.pushPlace('machine_projects', JSON.stringify([tree.group,tree.manager,tree.machine])),
          onProject: (key: string) => this.pushPlace('project', key),
          onTree: (key: string) => this.pushPlace('project_tree', key),
          onSession: (row: ResourceRow) => this.openLinkedResource(row),
          onStart: (tree: ProjectWorktree) => this.prepareAgent(undefined, tree),
          onChanged: (tree: ProjectWorktree, change: WorktreeChange) => { this.worktreeChanged(tree, change, name, (): boolean => name === 'projects' ? this.projectPlace() && (this.wide() || !this.stack.size()) :
            this.phoneTop === name && this.phoneParam === param).catch((err: Error) => this.model.reportError(err)); },
          onRefresh: () => this.projectCatalog.refresh(this.model) })
  }
  @Builder projectAgentMatches(workspace:AgentWorkspace,tasks:AgentTaskGrouping,decisions:AgentDecisionQueue) {
    AgentListPage({model:this.model,placementFormFactor:this.placementFormFactor(),workspace:workspace,taskGrouping:tasks,decisions:decisions,projectCatalog:this.projectCatalog,externalSearchControls:true,onDropPayloadOnAgent:(row: ResourceRow, payload: CrossPaneDropPayload) => this.handleDropPayloadOnAgent(row, payload),
      compactRoot:true,retainWorkspace:true,active:this.projectPlace(),selectedRow:this.detailModel.selected,
      onOpen:(row:ResourceRow) => this.openLinkedResource(row),onOpenUnreadSide:(parentRow:ResourceRow,sideKey:string) => this.openUnreadSideSession(parentRow,sideKey),onOpenTodo:(row:ResourceRow) => this.openLinkedResource(row)})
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
    List() {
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
    .width('100%')
    .height('100%')
    .alignListItem(ListItemAlign.Center)
    .scrollBar(BarState.Off)
    .padding({ top: 6, bottom: 12 })
    .backgroundColor(Colors.grouped)
    .id('shell.rail.persona_list')
  }
  @Builder railShell() {
    Column() {
      Column({ space: 2 }) {
        Stack({ alignContent: Alignment.TopEnd }) {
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
          if (this.waitingPersonaCardsCount > 0 && this.peer() !== 0) {
            Circle().width(8).height(8).fill(Colors.needs).stroke(Colors.surface).strokeWidth(1.5)
              .offset({ x: -3, y: 3 }).hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
          }
        }

        Stack({ alignContent: Alignment.TopEnd }) {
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
          if (this.waitingAgentCount > 0 && this.peer() !== 1) {
            Circle().width(8).height(8).fill(Colors.needs).stroke(Colors.surface).strokeWidth(1.5)
              .offset({ x: -3, y: 3 }).hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
          }
        }
      }
      .padding(4)
      .margin({ top: 10, bottom: 8 })
      .backgroundColor(Colors.surface)
      .borderRadius(22)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.divider, radius: 22 })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .id('shell.rail.peer')

      Divider().strokeWidth(0.5).color(Colors.divider).width(32)

      Column() {
        if (this.peer() === 1 && !this.projectPlace()) this.agentsList()
        else this.personaRail()
      }.width('100%').layoutWeight(1)

      Divider().strokeWidth(0.5).color(Colors.divider).width(32)

      if (this.model.profile.id) {
        Column() {
          this.quickPaletteButton(40)
        }.padding({ top: 10 })
      }

      Button({ type: ButtonType.Circle }) {
        SymbolGlyph(Symbols.expand).fontSize('16vp').fontColor([Colors.ink])
      }
      .width(40)
      .height(40)
      .padding(0)
      .responseRegion(ButtonStyles.touchRegion(40))
      .margin({ top: 10, bottom: 14 })
      .backgroundColor(Colors.surface)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.divider, radius: 20 })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .accessibilityText(tr('expand'))
      .bindTips(tr('expand'))
      .onClick(() => this.expandRail())
      .id('shell.rail.expand')
    }
    .width('100%')
    .height('100%')
    .alignItems(HorizontalAlign.Center)
    .backgroundColor(Colors.grouped)
    .id('shell.rail')
  }
  @Builder primaryContent() {
    if (this.rail()) {
      this.railShell()
    } else if (this.projectPlace()) {
      ForEach([this.projectRootRevision], (_revision: number) => { this.projectPage('projects', '') }, (revision: number) => String(revision))
    }
    else if (this.peer() === 1) this.agentsList()
    else this.personaList()
  }
  @Builder workspaceSheet() {
    List() {
      ForEach(this.model.profiles, (profile: HubProfile) => { ListItem() { Text(profile.name).fontSize(Tokens.typeSize('bodyUi',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).padding(Tokens.page) }
        .onClick(() => { this.model.selectProfile(profile); this.showSheet = false; }) }, (profile: HubProfile) => profile.id)
      ForEach(this.model.managers, (manager: ResourceRow) => { ListItem() { Text(manager.title).fontSize(Tokens.typeSize('bodyUi',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).padding(Tokens.page) }
        .onClick(() => { this.model.selectManager(manager.id); this.showSheet = false; }) }, (manager: ResourceRow) => manager.id)
      ListItem() { Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('connect')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('connect', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('connect')).bindTips(tr('connect')).onClick(() => { this.showSheet = false; this.openSheet('connect'); }) }
    }.width('100%')
  }
  private async scanPairing(): Promise<void> {
    const host = this.getUIContext().getHostContext(); if (!host || this.scanning) return;
    const revision = ++this.scanRevision, generation = this.model.connectionGeneration(), scope = this.model.scope(); this.scanning = true;
    try {
      const result = await scanBarcode.startScanForResult(host, { scanTypes: [scanCore.ScanType.QR_CODE], enableAlbum: true, enableMultiMode: false });
      if (revision !== this.scanRevision || !this.showSheet || this.sheetKind !== 'connect' || !this.model.owns(generation, scope)) return;
      Pairing.parse(result.originalValue); this.address = result.originalValue; this.pairCode = ''; this.model.error = '';
      this.pairManually = true;
      if (this.compactPairing()) await this.connect();
    } catch (error) { if (revision === this.scanRevision && (error as BusinessError).code !== 1000500002) this.model.error = 'connection_failed'; }
    finally { if (revision === this.scanRevision) this.scanning = false; }
  }
  @Builder pairingForm() {
    Column({ space: Tokens.page }) {
      Row({ space: Tokens.gap }) {
        TextInput({ text: this.address, placeholder: tr('hub_address') })
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onChange((value: string) => this.address = value).id('pair.address').layoutWeight(1)
        if (canIUse('SystemCapability.Multimedia.Scan.ScanBarcode')) Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.qrcode')).fontSize(Tokens.symbolFont).fontColor([Colors.link])
        }.attributeModifier(ButtonStyles.chrome).accessibilityText(tr('scan_qr')).enabled(!this.scanning && !this.model.busy).onClick(() => this.scanPairing()).id('pair.scan')
      }.width('100%')
      TextInput({ text: this.pairCode, placeholder: tr('pair_code') }).type(InputType.Password)
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.pairCode = value).id('pair.code')
      if (this.model.error) Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor($r('app.color.persona_danger'))
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('verify')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('verify', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('verify')).bindTips(tr('verify')).enabled(!!this.address.trim() && (!!this.pairCode.trim() || isPairingAddress(this.address.trim())) && !this.model.busy).onClick(() => this.connect()).id('pair.verify').alignSelf(ItemAlign.End)
    }.padding(Tokens.page).width('100%')
  }
  private agentActionBottom(): number {
    const env = this.environment;
    if (!this.fullHeightPhone()) return 12;
    if (env.keyboardHeightPx > 0) return 16;
    const bottom = env.safeBottomPx > 0 ? this.getUIContext().px2vp(env.windowHeightPx - env.safeBottomPx) : 0;
    return Math.max(34, bottom) + Tokens.gap;
  }
  private createAgentKey(): string {
    if (this.creatingAgent) return 'sending';
    return this.agentModel.operationBlocked('/api/v1/sessions') ? 'result_unknown' : 'create';
  }

  private agentPickerTitle(): string {
    const keys: Record<string,string> = {'workspace':'flow_pick_tree','folder':'directory','launcher':'launcher',
      'model':'flow_model','effort':'flow_effort','permission':'permission_mode','preset':'phone_preset'};
    return tr(keys[this.agentPanel] || 'new_agent');
  }
  private effectiveLauncher(): string { return this.launcher || this.defaultLauncherName; }
  private chosenLauncher(): Record<string,Object> {
    return (this.launcherData || []).find((v:Record<string,Object>) => Wire.text(v,'name') === this.effectiveLauncher()) || {};
  }
  private newAgentLauncherMeta(): NewAgentLauncherMeta | undefined {
    const chosen = this.chosenLauncher();
    const name = Wire.text(chosen, 'name') || this.effectiveLauncher();
    if (!name && !Object.keys(chosen).length) return undefined;
    return {
      name: name,
      agent: Wire.text(chosen, 'agent'),
      agentType: Wire.text(chosen, 'agent_type'),
      source: Wire.text(chosen, 'source'),
      permissionModes: Wire.strings(chosen, 'permission_modes'),
      // omitempty bool: an absent key is false, so Wire.bool already carries the wire truth.
      promptOptional: Wire.bool(chosen, 'prompt_optional'),
      driver: Object.keys(Wire.object(chosen, 'driver')).length > 0 ? Wire.object(chosen, 'driver') : undefined
    };
  }
  private updateAgentEfforts(): void {
    const configured = this.agentUsesModelSettings && this.effectiveLauncher() === this.defaultLauncherName ? this.agentConfiguredModel : '';
    this.launchChoices.updateEfforts(this.agentModelId || configured);
  }
  private startAgentEffort(): string {
    return this.launchChoices.startEfforts(this.chosenLauncher()).includes(this.agentEffort) ? this.agentEffort : '';
  }
  private agentModelHelp(): string {
    const about = tr(this.agentUsesModelSettings ? 'flow_start_model_settings_hint' : 'flow_start_machine_launchers_hint');
    const choices = !this.launchChoices.locked && (this.launchChoices.acceptsTypedModel ||
      this.launchChoices.models.length > 0 || !!this.launchChoices.defaultModelName());
    return choices && !providerStartModes(this.chosenLauncher()) ? tr('flow_start_model_terminal_hint').replace('{about}',about) : about;
  }
  private promptOptional(): boolean {
    const choice = this.chosenLauncher();
    // prompt_optional is an omitempty bool: an absent key is false. An explicit
    // value is authoritative; when absent we must not inherit the Codex family
    // descriptor's direct-start default (codex-app omits the flag and the node
    // rejects a blank start with codex_needs_prompt).
    if (Wire.has(choice, 'prompt_optional')) return Wire.bool(choice, 'prompt_optional');
    // Only non-Codex launchers may start with an empty draft; Codex needs a first message.
    const agent = Wire.text(choice,'agent') || Wire.text(choice,'agent_type') || Wire.text(choice,'name');
    return !!agent && agent !== 'codex';
  }
  private newAgentBlocker(): AgentStartBlocker | undefined {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree();
    const meta = this.newAgentLauncherMeta();
    const attachmentsHold = this.newAgentAttachments?.holdReasonKey(meta) || '';
    const treeRequired = !!(this.agentWorktree || this.pickedAgentTree);
    const hasOnline = this.agentMachines().some((m: ResourceRow) => this.agentMachineOnline(m));
    const launcherBlocked = this.blockedLaunchers.some((v: LaunchChoice) => v.id === this.effectiveLauncher()) ||
      (this.launchListReady && !!this.launcher && !this.agentLauncherOptions.includes(this.launcher));
    return resolveAgentStartBlocker({
      hubConnected: this.agentModel.connected,
      hasMachine: !!machine && this.agentOwnsMachine(machine),
      machineOnline: !!machine && this.agentMachineOnline(machine),
      hasPreset: !!this.agentWorktree,
      hasMachinesShown: this.agentMachines().length > 0,
      hasOnlineMachine: hasOnline,
      defaultsLoaded: (!this.loadingLaunchers && !this.launchChoices.loading) || this.launchListReady || !machine || !this.agentModel.connected,
      loading: this.creatingAgent || this.switchingAgentMachine,
      starting: this.creatingAgent,
      presetNeedsModels: !!this.agentPreset && this.launchChoices.loading,
      cwd: this.directory,
      desktopScratch: false,
      treeRequired: treeRequired,
      treeValid: !treeRequired || (!!tree && tree.canStart && tree.cwd === this.directory),
      launcher: this.effectiveLauncher(),
      unifiedModels: this.agentUsesModelSettings || !this.launchListReady,
      hasLaunchers: this.agentLauncherOptions.length > 0 || !this.launchListReady,
      launcherBlocked: launcherBlocked,
      codexNeedsMessage: !this.promptOptional() && !this.newTask.trim() && !this.chatForward.newFor(this.agentModel) && !(this.newAgentAttachments?.hasItems),
      attachmentsHold: attachmentsHold
    });
  }
  private canStartAgent(): boolean {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree();
    const meta = this.newAgentLauncherMeta();
    const attachmentReady = !this.newAgentAttachments?.uploading &&
      (!this.newAgentAttachments?.hasItems || supportsFirstMessageAttachments(meta)) &&
      !(this.newAgentAttachments?.holdReasonKey(meta));
    return !!machine && this.agentOwnsMachine(machine) && this.agentMachineOnline(machine) && !this.creatingAgent && !this.switchingAgentMachine &&
      this.agentModel.connected && !this.agentModel.operationBlocked('/api/v1/sessions') &&
      !!validAbsoluteFolder(this.directory) && attachmentReady &&
      (!!this.newTask.trim() || this.promptOptional() || !!this.chatForward.newFor(this.agentModel) || !!this.newAgentAttachments?.hasItems) && this.chatForward.newAllows(this.agentModel,this.chosenLauncher()) && (!(this.agentWorktree || this.pickedAgentTree) || !!tree && tree.canStart && tree.cwd === this.directory) &&
      !this.blockedLaunchers.some((v:LaunchChoice) => v.id === this.effectiveLauncher()) &&
      (!this.launchListReady || !this.launcher || this.agentLauncherOptions.includes(this.launcher));
  }
  private permissionChoiceTitle(id: string): string { return indexPermissionChoiceTitle(id); }
  private pickerOptions(): LaunchChoice[] {
    if (this.agentPanel === 'workspace') return [new LaunchChoice('',tr('flow_choose_folder'))].concat(
      this.availableAgentTrees().filter((t:ProjectWorktree) => t.pickerWorkspace).map((t:ProjectWorktree) => new LaunchChoice(t.key,t.title,[t.branch,t.cwd].filter((v:string) => !!v).join(' · '))));
    if (this.agentPanel === 'launcher') return [new LaunchChoice('',tr('phone_launcher_default'),this.machineDefaultLabel)].concat(
      this.agentLauncherOptions.map((value:string,i:number) => new LaunchChoice(value,this.agentLauncherLabels[i] || value,
        Wire.text(this.launcherData.find((v:Record<string,Object>) => Wire.text(v,'name') === value) || {},'agent_type')))).concat(this.blockedLaunchers);
    if (this.agentPanel === 'preset') return [new LaunchChoice('',tr('phone_default_preset'))].concat(
      this.agentPresets.map((v:Record<string,Object>) => new LaunchChoice(Wire.text(v,'name'),Wire.text(v,'name'),
        [Wire.text(v,'launcher'),Wire.text(v,'model'),Wire.text(v,'effort')].filter((label:string) => !!label).join(' · '))));
    if (this.agentPanel === 'model') {
      const hint = this.startModelRow('').detail;
      const detail = [this.effectiveLauncher(),hint === tr('flow_use_default') ? '' : hint].filter((v:string) => !!v).join(' · ');
      return [new LaunchChoice('',tr('admin_default'),detail)].concat(this.launchChoices.locked ? [] : this.launchChoices.models);
    }
    if (this.agentPanel === 'effort') return [new LaunchChoice('',tr('flow_use_default'))].concat(
      this.launchChoices.startEfforts(this.chosenLauncher()).map((v:string) => new LaunchChoice(v,v)));
    if (this.agentPanel === 'permission') {
      const modes = resolveNewAgentPermissionModes(this.newAgentLauncherMeta());
      return [new LaunchChoice('', tr('phone_launcher_default'))].concat(
        modes.map((m) => new LaunchChoice(m.id, m.customLabel || this.permissionChoiceTitle(m.id),
          newAgentPermissionDetailKey(m.id) ? tr(newAgentPermissionDetailKey(m.id)) : '')));
    }
    return [];
  }
  private selectedPickerId(): string {
    if (this.agentPanel === 'workspace') return this.selectedAgentTree()?.key || '';
    if (this.agentPanel === 'launcher') return this.launcher;
    if (this.agentPanel === 'preset') return this.agentPreset;
    if (this.agentPanel === 'permission') return this.agentPermissionMode;
    return this.agentPanel === 'model' ? this.agentModelId : this.agentEffort;
  }
  private openAgentPicker(kind:string): void {
    if (this.switchingAgentMachine || this.creatingAgent || !this.agentOwnsMachine(this.chosenAgentMachine()) ||
      kind === 'model' && !!this.launchChoices.locked ||
      kind === 'effort' && this.launchChoices.startEfforts(this.chosenLauncher()).length === 0 ||
      kind === 'permission' && resolveNewAgentPermissionModes(this.newAgentLauncherMeta()).length === 0) return;
    this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentPanel = kind;
    if (kind === 'workspace' && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
    else if (kind === 'folder') this.browseAgentFolder(this.directory);
    else if (kind === 'model') this.loadAgentModels();
  }
  private loadAgentModels(): void {
    const machine = this.chosenAgentMachine(), launcher = this.effectiveLauncher(), form = this.agentFormRevision, owner = this.agentModel;
    if (!launcher || !machine || !this.agentOwnsMachine(machine)) return;
    this.launchChoices.loadModels(owner,machine.id,launcher,Wire.text(this.chosenLauncher(),'agent_type',Wire.text(this.chosenLauncher(),'agent')) === 'codex').then(() => {
      if (form === this.agentFormRevision && owner === this.agentModel && this.chosenAgentMachine()?.key() === machine.key() &&
          this.effectiveLauncher() === launcher) this.updateAgentEfforts();
    });
  }
  private browseAgentFolder(path:string): void {
    const machine = this.chosenAgentMachine();
    if (machine && this.agentOwnsMachine(machine) && this.agentPanel === 'folder') this.launchChoices.folder(this.agentModel,machine.id,path);
  }
  private chooseAgentOption(value:string): void {
    const refreshModels = this.agentPanel === 'launcher' || this.agentPanel === 'preset';
    if (this.agentPanel === 'workspace') {
      const tree = this.availableAgentTrees().find((t:ProjectWorktree) => t.key === value);
      if (value && (!tree || !tree.pickerWorkspace)) return;
      this.pickedAgentTree = value;
      if (tree) this.directory = normalizeDirectoryInput(tree.cwd);
    } else if (this.agentPanel === 'folder') {
      if (value !== this.launchChoices.path || this.launchChoices.loading) return;
      this.pickedAgentTree = ''; this.directory = normalizeDirectoryInput(value);
    } else if (this.agentPanel === 'launcher') {
      this.launcher = value; this.agentPreset = ''; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.launchChoices.clear();
    } else if (this.agentPanel === 'preset') {
      const preset = this.agentPresets.find((v:Record<string,Object>) => Wire.text(v,'name') === value);
      this.agentPreset = value;
      if (preset) this.launcher = Wire.text(preset,'launcher');
      this.agentModelId = preset ? Wire.text(preset,'model') : ''; this.agentEffort = preset ? Wire.text(preset,'effort') : '';
      this.agentPermissionMode = preset ? Wire.text(preset, 'permission_mode') : '';
      this.launchChoices.clear();
    } else if (this.agentPanel === 'model') {
      if (this.launchChoices.locked && value) return;
      this.agentPreset = ''; this.agentModelId = this.launchChoices.selectedModelId(value); this.updateAgentEfforts();
      this.agentEffort = this.startAgentEffort();
    } else if (this.agentPanel === 'effort') {
      const options = this.launchChoices.startEfforts(this.chosenLauncher());
      if (!options.length || value && !options.includes(value)) return;
      this.agentPreset = ''; this.agentEffort = value;
    } else if (this.agentPanel === 'permission') {
      const options = resolveNewAgentPermissionModes(this.newAgentLauncherMeta());
      if (!options.length || value && !options.some((opt) => opt.id === value)) return;
      this.agentPreset = '';
      this.agentPermissionMode = value;
    }
    this.agentWaitingForReconnect = false;
    this.agentReconnectRetry?.disarm();
    this.closeAgentPanel(); this.saveAgentDraft();
    if (refreshModels) this.loadAgentModels();
  }
  private closeAgentPanel(): void {
    if (this.startWorktree.busy) return;
    this.launchChoices.cancelRead(); this.startWorktree.close(); this.startTreeSource = undefined; this.agentPanel = '';
  }
  private makeChildFromAgent(): void {
    const tree = this.selectedAgentTree();
    if (!tree || !tree.permits('create')) return;
    this.startTreeSource = tree; this.agentPanel = 'worktree'; this.startWorktree.open(this.model,tree,'create');
  }
  private async selectNewAgentTree(check:boolean = false, replay:boolean = false): Promise<void> {
    const source = this.startTreeSource, owner = this.agentModel, form = this.agentFormRevision, root = this.model;
    if (!source) return;
    const change = check ? await this.startWorktree.reconcile(replay) : await this.startWorktree.submit();
    if (!change || form !== this.agentFormRevision || this.agentPanel !== 'worktree' || this.startTreeSource !== source) return;
    await this.projectCatalog.saveParent(owner,source,change.id,change.path,change.parent).catch(() => {});
    await this.projectCatalog.refresh(root);
    if (form !== this.agentFormRevision || this.agentPanel !== 'worktree' || this.startTreeSource !== source) return;
    const key = JSON.stringify([source.group,source.manager,source.machine,source.source,change.id]);
    this.pickedAgentTree = key; this.directory = normalizeDirectoryInput(change.path); this.closeAgentPanel(); this.saveAgentDraft();
    if (!this.projectCatalog.tree(key)) this.startFailure = 'project_gone';
  }
  private startModelRow(picked: string): LaunchChoice {
    const inherited = this.agentUsesModelSettings && this.effectiveLauncher() === this.defaultLauncherName ? this.agentConfiguredModel : '';
    return this.launchChoices.modelPresentation(picked,inherited,this.chosenLauncher(),!!this.launcher,tr);
  }
  private launchRowTitle(key:string): string {
    if (key === 'workspace') return tr('workspace');
    if (key === 'folder') return this.directory ? this.directory.split('/').filter((part:string) => !!part).pop() || '/' : tr('directory');
    if (key === 'preset') return this.agentPreset ? tr('phone_start_named_preset').replace('{preset}',this.agentPreset) : tr('phone_start_preset');
    if (key === 'launcher') return this.launcher || (this.machineDefaultLabel ? tr('admin_default')+' · '+this.machineDefaultLabel : tr('launcher'));
    if (key === 'model') return this.startModelRow(this.agentModelId).title;
    if (key === 'permission') return tr('permission_mode');
    return tr('flow_effort');
  }
  private launchRowDetail(key:string): string {
    if (key === 'workspace') return this.selectedAgentTree()?.title || tr('flow_choose_folder');
    if (key === 'folder') return this.agentPathLabel(this.directory || Wire.text(this.chosenAgentMachine()?.data() || {},'home') || '~');
    if (key === 'preset') return this.agentTierProfile;
    if (key === 'launcher') return this.launcher ? Wire.text(this.chosenLauncher(),'model') : '';
    if (key === 'model') return this.startModelRow(this.agentModelId).detail;
    if (key === 'permission') return this.permissionChoiceTitle(sentNewAgentPermissionMode(this.agentPermissionMode, this.newAgentLauncherMeta()));
    return this.agentEffort || tr('flow_use_default');
  }
  private agentSize(regular: number, largest: number): number {
    return PhoneStyle.formSize(regular,largest,this.environment.fontScale);
  }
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
      Text(this.launchRowDetail('workspace')).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.secondary)
        .constraintSize({maxWidth:'60%'}).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      if (!this.agentWorktree) PhoneOutlineIcon({name:'forward',iconScale:this.agentSize(1,1.35),color:Colors.secondary}).opacity(0.55).id('agent.chevron.workspace')
    }.width('100%').constraintSize({minHeight:this.agentSize(52.33,59.33)}).padding({left:20,right:20})
      .onClick(() => { if (!this.agentWorktree) this.openAgentPicker('workspace'); }).accessibilityGroup(true).id('agent.workspace')
  }
  private selectedTreeKind(tree: ProjectWorktree): string {
    const kind = tr(tree.workspaceKind === 'folder' ? 'phone_session_folder' : tree.main ? 'project_primary' : 'project_worktree');
    return kind+(tree.workspaceKind !== 'folder' && tree.branch && tree.branch !== tree.title ? ' · '+tree.branch : '');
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
        Text(this.launchRowTitle(key)).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody))
          .fontWeight(key==='folder' ? 600 : 400).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        if (this.launchRowDetail(key)) Text(this.launchRowDetail(key)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(key==='folder' ? EllipsisMode.START : EllipsisMode.END)
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (key === 'model' && this.launchChoices.locked) {
        SymbolGlyph($r('sys.symbol.lock')).fontSize(Tokens.interfaceFontVp(15,this.environment.fontScale))
          .fontColor([Colors.secondary]).id('agent.model.lock')
      } else {
        PhoneOutlineIcon({name:'forward',iconScale:this.agentSize(1,1.35),color:Colors.secondary}).opacity(0.55).id('agent.chevron.'+key)
      }
    }.enabled(key !== 'model' || !this.launchChoices.locked).width('100%').constraintSize({minHeight:this.launchRowDetail(key) ? this.agentSize(66.67,81.33) : this.agentSize(52.33,59.33)})
      .padding({left:20,right:20,top:12,bottom:12}).onClick(() => this.openAgentPicker(key)).accessibilityGroup(true).id('agent.'+key)
  }
  @Builder launchDivider() { Divider().strokeWidth(0.5).color(Colors.divider).margin({left:48}) }
  private agentPathLabel(path:string): string {
    const machine = this.chosenAgentMachine(), home = machine ? Wire.text(machine.data(),'home').replace(/\/+$/,'') : '';
    return home && (path === home || path.startsWith(home + '/')) ? '~' + path.slice(home.length) : path;
  }
  private selectRecentDirectory(choice: LaunchChoice): void {
    if (this.agentWorktree || !this.recentAgentDirectories.some((row:LaunchChoice) => row.id === choice.id)) return;
    this.pickedAgentTree = ''; this.directory = choice.id; this.saveAgentDraft();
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
        Text(this.agentPathLabel(choice.id.substring(0,choice.id.lastIndexOf('/')) || '/')).fontSize(Tokens.typeLabel)
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1)
          .textOverflow({overflow:TextOverflow.Ellipsis}).ellipsisMode(EllipsisMode.START)
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (this.recentUsed(choice)) Text(this.recentUsed(choice)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).constraintSize({maxWidth:'40%'}).id('agent.recent_directory.time')
    }.width('100%').constraintSize({minHeight:this.agentSize(66.67,81.33)}).padding({left:20,right:20,top:12,bottom:12})
      .accessibilityGroup(true).accessibilitySelected(this.directory === choice.id)
      .onClick(() => this.selectRecentDirectory(choice)).id('agent.recent_directory')
  }
  private machineChoiceDetail(row:ResourceRow):string {
    if (!this.agentMachineOnline(row)) return tr('offline');
    const group = this.model.profiles.length > 1 ? this.model.groupName(row) : '';
    return group || Wire.text(row.data(),'hostname') || tr('online');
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
    const field = this.focusedAgentField, revision = this.agentFormRevision;
    if (!field || !this.showSheet || this.sheetKind !== 'newagent' || this.agentPanel) return;
    const request = ++this.agentFocusLayoutRequest;
    setTimeout(() => {
      if (this.agentFocusLayoutRequest !== request || this.focusedAgentField !== field || this.agentFormRevision !== revision || !this.showSheet ||
        this.sheetKind !== 'newagent' || this.agentPanel) return;
      try {
        const context = this.getUIContext(), components = context.getComponentUtils();
        const editor = components.getRectangleById(field), form = components.getRectangleById('agent.fields');
        const content = components.getRectangleById('agent.fields.content');
        const action = components.getRectangleById('agent.create');
        if (editor.size.height <= 0 || form.size.height <= 0 || content.size.height <= 0 || action.size.height <= 0) return;
        const available = context.px2vp(action.windowOffset.y - form.windowOffset.y) - 8;
        if (available <= 8) return;
        // The field and its content move together. Their distance remains valid when the
        // keyboard, focus and area callbacks see the same rendered frame more than once.
        const fieldTop = context.px2vp(editor.windowOffset.y - content.windowOffset.y);
        const atTop = fieldTop - 8;
        const atBottom = fieldTop + context.px2vp(editor.size.height) - available;
        const current = this.agentFormScroll.currentOffset().yOffset;
        const origin = this.agentFocusScrollOrigin >= 0 ? this.agentFocusScrollOrigin : current;
        // A multiline editor taller than this viewport can keep its own caret in view.
        const firstOffset = Math.min(atTop, atBottom), lastOffset = Math.max(atTop, atBottom);
        const reveal = Math.min(Math.max(origin, firstOffset), lastOffset);
        const maxOffset = Math.max(0, context.px2vp(content.size.height - form.size.height));
        const target = Math.max(0, Math.min(reveal, maxOffset));
        if (Math.abs(target - current) > context.px2vp(1)) {
          this.agentFormScroll.scrollTo({xOffset:0,yOffset:target});
        }
      } catch (_) { /* The sheet can disappear before the input method completes its layout. */ }
    }, 0);
  }
  private agentDraftAreaChanged(before:Area,after:Area):void {
    if (before.width!==after.width || before.height!==after.height) this.revealFocusedAgentDraft();
  }
  @Monitor('environment.fontScale','environment.keyboardHeightPx') agentDraftEnvironmentChanged():void { this.revealFocusedAgentDraft(); }

  private machineSymbolScale(row: ResourceRow): number {
    if (Wire.text(row.data(),'icon') !== 'laptop') return 1;
    // The laptop uses Swift's title2 symbol (22 to 28 pt). Keep the allocated card slot fixed.
    return this.agentSize(0.97,0.97*28/22)/this.agentSize(1,1.35);
  }
  private machineCardHeight(row: ResourceRow): number {
    return Wire.text(row.data(),'icon') === 'desktop' ? this.agentSize(99,120.67) : this.agentSize(96.67,117.67);
  }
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
          Circle().width(7).height(7).fill(this.agentMachineOnline(row) ? Colors.positive : Colors.secondary)
        }.width('100%')
        Text(row.title || row.id).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontWeight(600).fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        Text(this.machineChoiceDetail(row)).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).id('agent.machine_detail.'+row.id)
      }.width('100%').alignItems(HorizontalAlign.Start).padding(12)
    }.width(this.agentSize(144,181.67)).height(this.machineCardHeight(row)).padding(0).borderRadius(14)
      .backgroundColor(this.sameMachine(row,this.chosenAgentMachine()) ? Colors.selection : Colors.subtle)
      .border({width:this.sameMachine(row,this.chosenAgentMachine()) ? 1.5 : 0,color:Colors.link,radius:14})
      .enabled(this.agentMachineOnline(row) && (!this.agentWorktree || this.sameMachine(row,this.chosenAgentMachine())))
      .accessibilityGroup(true).accessibilityText((row.title || row.id)+' · '+this.machineChoiceDetail(row))
      .accessibilitySelected(this.sameMachine(row,this.chosenAgentMachine())).onClick(() => this.pickAgentMachine(row)).id('agent.machine')
  }
  private agentStartButtonHeight():number {
    return PhoneStyle.formSize(60,69.3,this.environment.fontScale);
  }
  private blockerActionLabel(blocker: AgentStartBlocker): string {
    if (blocker.recovery === 'waitReconnect') {
      return tr(this.agentWaitingForReconnect ? 'cancel' : 'start_blocker_wait_reconnect');
    }
    if (blocker.recovery === 'pickOnlineMachine') return tr('start_blocker_pick_online_machine');
    if (blocker.recovery === 'pickFolder') return tr('start_blocker_choose_folder_btn');
    if (blocker.recovery === 'pickLauncher') return tr('start_blocker_choose_launcher_btn');
    if (blocker.recovery === 'focusPrompt') return tr('start_blocker_write_message_btn');
    return '';
  }
  private runBlockerAction(blocker: AgentStartBlocker): void {
    executeIndexBlockerAction({
      agentModel: this.agentModel,
      agentMachines: (): ResourceRow[] => this.agentMachines(),
      chosenAgentMachine: (): ResourceRow | undefined => this.chosenAgentMachine(),
      agentMachineOnline: (row: ResourceRow): boolean => this.agentMachineOnline(row),
      agentFingerprint: (): string => this.agentFingerprint(),
      agentWaitingForReconnect: this.agentWaitingForReconnect,
      setAgentWaitingForReconnect: (v: boolean): void => { this.agentWaitingForReconnect = v; },
      agentReconnectRetry: this.agentReconnectRetry,
      pickAgentMachine: (row: ResourceRow): Promise<void> => this.pickAgentMachine(row),
      openAgentPicker: (kind: string): void => this.openAgentPicker(kind),
      focusPrompt: (): void => {
        try { this.getUIContext().getFocusController().requestFocus('agent.task'); } catch (_) {}
        this.focusAgentDraft('agent.task');
      }
    }, blocker);
  }
  @Monitor('model.connected', 'agentModel.connected', 'model.machines', 'agentModel.machines')
  newAgentConnectivityChanged(): void {
    if (!this.showSheet || this.sheetKind !== 'newagent') return;
    handleIndexAgentConnectivityChanged({
      agentModel: this.agentModel,
      chosenAgentMachine: (): ResourceRow | undefined => this.chosenAgentMachine(),
      agentMachineOnline: (row: ResourceRow): boolean => this.agentMachineOnline(row),
      switchingAgentMachine: this.switchingAgentMachine,
      creatingAgent: this.creatingAgent,
      launchListReady: this.launchListReady,
      loadingLaunchers: this.loadingLaunchers,
      directory: this.directory,
      pickedAgentTree: this.pickedAgentTree,
      agentPanelOpen: !!this.agentPanel,
      recentDirs: this.recentAgentDirectories.map((r: LaunchChoice) => r.id),
      agentWaitingForReconnect: this.agentWaitingForReconnect,
      agentReconnectRetry: this.agentReconnectRetry,
      agentFingerprint: (): string => this.agentFingerprint(),
      loadAgentLaunchers: (): void => { void this.loadAgentLaunchers(); },
      setDefaultDirectory: (dir: string): void => { this.directory = dir; this.saveAgentDraft(); },
      loadInitialAgentDirectory: (): void => { void this.loadInitialAgentDirectory(); },
      onAutoStartReady: (): void => { this.agentWaitingForReconnect = false; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; void this.autoStartAfterReconnect(); }
    });
  }
  private async autoStartAfterReconnect(): Promise<void> {
    if (!this.showSheet || this.sheetKind !== 'newagent') return;
    if (!this.launchListReady) await this.loadAgentLaunchers();
    if (!this.directory && !this.pickedAgentTree) await this.loadInitialAgentDirectory();
    if (this.showSheet && this.sheetKind === 'newagent' && this.canStartAgent()) {
      await this.createAgent();
    }
  }
  private agentScrollClearance():number {
    const error = this.startFailure ? this.agentErrorHeight + Tokens.gap : 0;
    const blocker = !this.creatingAgent && typeof this.newAgentBlocker === 'function' && this.newAgentBlocker() ? 56 : 0;
    return 14 + 7 + this.agentStartButtonHeight() + this.agentActionBottom() + error + blocker;
  }
  private currentDiscardSnapshot(): AgentLaunchDiscardSnapshot { return { ownerScope: this.agentModel.scope(), generation: this.agentModel.connectionGeneration(), formRevision: this.agentFormRevision, draftKey: this.agentDraftKey(), fingerprint: this.agentFingerprint() }; }
  private canDiscardCurrentAgentLaunch(): boolean { return canDiscardFailedAgentLaunch({ hasFailure: !!this.startFailure, creating: this.creatingAgent, uncertain: this.startFailureUncertain, desktopSetupIncomplete: this.startFailureDesktopSetup, definitive: this.startFailureDefinitive, operationBlocked: this.agentModel.operationBlocked('/api/v1/sessions') }); }
  private hasUnsentAgentLaunchContent(): boolean { return hasUnsentFailedLaunchContent({ prompt: this.newTask, stagedAttachmentCount: (this.newAgentAttachments?.hasItems || this.newAgentAttachments?.uploading || this.newAgentAttachments?.needsPostStartDelivery()) ? 1 : 0, hasForwardedContent: !!this.chatForward.newFor(this.agentModel) }); }
  private closeNewAgentSheet(snapshot?: AgentLaunchDiscardSnapshot): void { if (snapshot && (!this.showSheet || this.sheetKind !== 'newagent' || !matchesDiscardSnapshot(snapshot, this.currentDiscardSnapshot()))) return; this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm(); this.showSheet = false; }
  private cancelFreshNewAgentSheet(): void { this.newAgentAttachments?.cancelUploads(); this.newAgentAttachments?.reset(); this.chatForward.clearNew(); this.closeNewAgentSheet(); }
  private discardFailedAgentLaunch(snapshot?: AgentLaunchDiscardSnapshot): void {
    if ((snapshot && !matchesDiscardSnapshot(snapshot, this.currentDiscardSnapshot())) || !this.canDiscardCurrentAgentLaunch()) return;
    const owner = this.agentModel, draftKey = this.agentDraftKey();
    this.newAgentAttachments?.cancelUploads(); this.newAgentAttachments?.reset(); this.chatForward.clearNew();
    this.newTask = ''; this.agentPermissionMode = ''; this.startInNewWorktree = false; this.startWorktreeBranch = '';
    this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentErrorHeight = 0;
    if (draftKey && owner) owner.saveView(draftKey, '').catch(() => {}); this.closeNewAgentSheet();
  }
  @Builder agentStartFooter() {
    Column({space:Tokens.gap}) {
      if (this.startFailure) Text(this.canDiscardCurrentAgentLaunch() && this.hasUnsentAgentLaunchContent() ? (trError(this.startFailure) + '\n' + tr('agent_launch_discard_hint')) : trError(this.startFailure)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.danger).width('100%').padding(8).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius).id('agent.error').onAreaChange((_old:Area,current:Area) => { const height=Number(current.height); if (Number.isFinite(height) && height >= 0) this.agentErrorHeight=height; })
      if (!this.creatingAgent && !this.canStartAgent() && this.newAgentBlocker()) {
        Row({ space: 8 }) {
          Text(this.agentWaitingForReconnect ? tr('start_blocker_waiting_reconnect') : (this.newAgentBlocker()!.rawMessage || tr(this.newAgentBlocker()!.messageKey)))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary).layoutWeight(1).maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.blockerActionLabel(this.newAgentBlocker()!)) {
            Button(this.blockerActionLabel(this.newAgentBlocker()!), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary')).fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar })
              .onClick(() => { const blocker = this.newAgentBlocker(); if (blocker) this.runBlockerAction(blocker); }).id('agent.blocker.action')
          }
        }.width('100%').padding({ left: 12, right: 12, top: 8, bottom: 8 }).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius).alignItems(VerticalAlign.Center).id('agent.start_blocker')
      }
      Button(tr(this.creatingAgent || this.agentModel.operationBlocked('/api/v1/sessions') ? this.createAgentKey() : 'flow_start_chat'),{type:ButtonType.Capsule})
        .constraintSize({minHeight:this.agentStartButtonHeight()}).width('100%').backgroundColor(Colors.action).fontColor(Colors.onAction)
        .borderWidth(Colors.systemControls ? 0.67 : 0).borderColor(Colors.prominentRim)
        .fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('buttonPrimary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontWeight(FontWeight.Medium)
        .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
        .hitTestBehavior(HitTestMode.Block).enabled(this.canStartAgent()).onClick(() => this.createAgent()).id('agent.create')
    }.width('100%').height('100%').justifyContent(FlexAlign.End)
      .padding({left:24,right:24,top:7,bottom:this.agentActionBottom()}).hitTestBehavior(HitTestMode.Transparent)
  }
  @Builder newAgentForm() {
    if (this.agentPanel === 'worktree') {
      WorktreeSheet({form:this.startWorktree,onCancel:() => this.closeAgentPanel(),onRetry:() => this.makeChildFromAgent(),onSubmit:() => this.selectNewAgentTree(),onReconcile:(replay:boolean) => this.selectNewAgentTree(true,replay)})
    } else if (this.agentPanel) {
      AgentStartPicker({kind:this.agentPanel,choices:this.launchChoices,heading:this.agentPickerTitle(),options:this.pickerOptions(),
        selected:this.selectedPickerId(),manual:this.agentPanel === 'launcher' && !this.launchListReady || this.agentPanel === 'model' && this.launchChoices.acceptsTypedModel,
        back:() => this.closeAgentPanel(),choose:(v:string) => this.chooseAgentOption(v),browse:(path:string) => this.browseAgentFolder(path)})
    } else {
      Column() {
        Row() {
          Button({type:ButtonType.Circle}) { PhoneNavigationIcon({mark:'navigationClose'}) }
            .width(PhoneStyle.bar).height(PhoneStyle.bar).padding(0).backgroundColor(Colors.sheetCard)
            .border({width:0.5,color:Colors.divider,radius:PhoneStyle.bar/2})
            .accessibilityText(tr('cancel')).onClick(() => { if (this.canDiscardCurrentAgentLaunch()) { const snap = this.currentDiscardSnapshot(); if (this.hasUnsentAgentLaunchContent()) { this.getUIContext().showAlertDialog({ title: tr('discard'), message: tr('agent_launch_discard_hint'), primaryButton: { value: tr('close'), action: () => { this.closeNewAgentSheet(snap); } }, secondaryButton: { value: tr('discard'), fontColor: Colors.danger, action: () => { this.discardFailedAgentLaunch(snap); } } }); } else { this.discardFailedAgentLaunch(snap); } } else if (this.startFailure) { this.closeNewAgentSheet(); } else { this.cancelFreshNewAgentSheet(); } }).enabled(!this.creatingAgent).id('agent.cancel')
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
                  Span(this.recentFolderTitle(r)).fontWeight(600).fontColor(Colors.ink)
                  Span(' · '+this.recentMachineTitle(r)).fontColor(Colors.secondary)
                }.fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                Text([r.launcher,r.model,r.preset,r.effort].filter((v:string) => !!v).join(' · ')).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              if (this.agentMachineKey === r.machine && this.directory === r.cwd && this.launcher === r.launcher && this.agentModelId === r.model && this.agentEffort === r.effort)
                SymbolGlyph(Symbols.check).fontSize('16vp').fontColor([Colors.link])
            }.width('100%').padding({left:16,right:16,top:8,bottom:8}).constraintSize({minHeight:48})
              .onClick(() => this.reuseSetup(r)).accessibilityGroup(true).id('agent.recent')
          },(r:RecentAgentSetup) => r.key) }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(14)
        }
        if (!this.agentWorktree) {
          this.agentSectionTitle('phone_machines',!this.agentTodo && this.recentSetups.length > 0)
          Scroll() { Row({space:12}) {
            ForEach(this.agentMachines(),(m:ResourceRow) => this.machineChoice(m),(m:ResourceRow) => m.group + ':' + m.manager + ':' + m.id + ':' + m.title + ':' + m.state + ':' + this.machineChoiceDetail(m))
          } }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).align(Alignment.Start).width('100%')
            .padding({left:16,right:16,top:12,bottom:12}).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
        }
        if (this.agentWorktree) {
          this.agentSectionTitle('project_join_space',false)
          Column() {
            Row({space:12}) {
              SymbolGlyph(Symbols.spaces).fontSize('18vp').fontColor([Colors.link])
              Text(this.agentWorktree.title).fontSize(Tokens.typeBody).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeBody)).fontColor(Colors.ink)
                .layoutWeight(1).id('agent.workspace')
            }.width('100%').padding({left:20,right:20,top:12,bottom:12})
            this.launchDivider()
            Text(this.agentPathLabel(this.agentWorktree.cwd)).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontFamily('monospace')
              .fontColor(Colors.secondary).width('100%').padding({left:20,right:20,top:12,bottom:12}).id('agent.worktree')
          }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          Text(tr('project_join_help')).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontColor(Colors.secondary)
            .width('100%').padding({left:20,right:20,top:6})
        } else if (this.selectedAgentTree() || this.availableAgentTrees().some((t:ProjectWorktree) => t.pickerWorkspace)) {
          Column() {
            this.workspaceOption()
            if (this.selectedAgentTree()) {
              if (this.selectedAgentTree()!.permits('create')) {
                this.launchDivider()
                Button(tr('tree_create'),{buttonStyle:ButtonStyleMode.TEXTUAL}).constraintSize({minHeight:Tokens.touch}).fontSize(Tokens.typeSecondary).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeSecondary)).fontColor(Colors.link).onClick(() => this.makeChildFromAgent()).id('agent.child')
              }
            }
          }.width('100%').alignItems(HorizontalAlign.Start).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
            .margin({top:35})
          if (this.selectedAgentTree()) {
            Column() {
              Text(this.selectedTreeKind(this.selectedAgentTree()!)).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                .fontColor(Colors.secondary).id('agent.worktree.kind')
              Text(this.agentPathLabel(this.selectedAgentTree()!.cwd)).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
                .fontColor(Colors.secondary).id('agent.worktree')
            }.width('100%').alignItems(HorizontalAlign.Start).padding({left:20,right:20,top:6})
          }
        }
        if (!this.selectedAgentTree() && !this.agentWorktree) {
          this.agentSectionTitle('directory',true)
          Column() {
            this.agentOptionRow('folder')
            ForEach(this.recentAgentDirectories.slice(0,6),(row:LaunchChoice) => {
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
                Text(tr('worktree_start_in_new'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: this.startInNewWorktree })
                  .selectedColor(Colors.positive)
                  .onChange((val: boolean) => { this.startInNewWorktree = val; })
                  .id('agent.new_worktree.toggle')
              }.width('100%')
              if (this.startInNewWorktree) {
                TextInput({
                  text: this.startWorktreeBranch,
                  placeholder: agentWorktreeBranch(agentWorktreeNameHint(this.newTask, this.directory))
                })
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusControl)
                  .constraintSize({ minHeight: Tokens.controlTouch })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .onChange((val: string) => { this.startWorktreeBranch = val; })
                  .id('agent.new_worktree.branch')
                Text(tr('worktree_start_help'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .alignItems(HorizontalAlign.Start)
          }
        }
        this.agentSectionTitle('flow_launcher_model_once',true)
        Column() {
          if (this.agentPresets.length) {
            this.agentOptionRow('preset')
            this.launchDivider()
          }
          this.agentOptionRow('launcher')
          if (this.effectiveLauncher()) {
            this.launchDivider()
            this.agentOptionRow('model')
          }
          if (this.launchChoices.startEfforts(this.chosenLauncher()).length > 0) {
            this.launchDivider()
            this.agentOptionRow('effort')
          }
          if (resolveNewAgentPermissionModes(this.newAgentLauncherMeta()).length > 0) {
            this.launchDivider()
            this.agentOptionRow('permission')
          }
        }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(14)
        if (this.agentPermissionMode && newAgentPermissionDetailKey(this.agentPermissionMode)) {
          Text(tr(newAgentPermissionDetailKey(this.agentPermissionMode)))
            .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
            .fontColor(this.agentPermissionMode === 'bypassPermissions' ? Colors.danger : Colors.secondary)
            .width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.permission.help')
        }
        Text(this.agentModelHelp()).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontColor(Colors.secondary)
          .width('100%').padding({left:12,right:12,top:6}).id('agent.model.help')
        this.agentSectionTitle('flow_first_message',true)
        if (this.chatForward.newFor(this.agentModel)) PhoneForwardNewTray({model:this.agentModel,state:this.chatForward})
        TextArea({text:this.newTask,placeholder:tr(this.promptOptional() ? 'flow_draft_optional' : 'task')})
          .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
          .minLines(3).maxLines(10,{overflowMode:MaxLinesMode.SCROLL}).width('100%')
          .constraintSize({minHeight:this.agentSize(94.33,115.67)})
          .fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale)).placeholderFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)})
          .padding({left:16,right:16,top:11,bottom:11}).fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          .onFocus(() => this.focusAgentDraft('agent.task'))
          .onBlur(() => { if (this.focusedAgentField === 'agent.task') this.focusedAgentField = ''; })
          .onChange((v:string) => { this.newTask = v; this.agentReconnectRetry?.onFingerprintChanged(this.agentFingerprint()); this.agentWaitingForReconnect = !!this.agentReconnectRetry?.armed; this.saveAgentDraft(); }).id('agent.task')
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
                  .onClick(() => this.newAgentAttachments?.removePhoto(photo.id))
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
                Text(file.name)
                  .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink).layoutWeight(1).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
                if (file.status === 'uploading') LoadingProgress().width(14).height(14)
                else if (file.status === 'failed') Text(trError(file.errorKey || 'failed'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph(IconActions.symbol('remove')).fontSize('14vp').fontColor([Colors.secondary])
                }.width(24).height(24).padding(0).backgroundColor(Color.Transparent)
                  .responseRegion(ButtonStyles.touchRegion(24))
                  .accessibilityText(tr('remove'))
                  .onClick(() => this.newAgentAttachments?.removeFile(file.id))
                  .id('agent.attach.remove_file.' + file.id)
              }.width('100%').padding({ left: 12, right: 8, top: 6, bottom: 6 }).backgroundColor(Colors.sheetCard).borderRadius(10)
            }, (file: StagedAgentFile) => file.id + ':' + file.status)
          }.width('100%').padding({ top: 8 }).id('agent.attach.files')
        }
        if (this.newAgentAttachments?.note || this.newAgentAttachments?.errorKey) {
          Text(this.newAgentAttachments.note || trError(this.newAgentAttachments.errorKey))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.newAgentAttachments.errorKey ? Colors.danger : Colors.secondary)
            .width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.attach.note')
        }
        if (supportsFirstMessageAttachments(this.newAgentLauncherMeta()) && !this.agentModel.demo) {
          Row({ space: 10 }) {
            Button(tr('photos'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar })
              .enabled(!!this.chosenAgentMachine() && this.agentModel.connected && !this.creatingAgent)
              .onClick(() => {
                const m = this.chosenAgentMachine();
                if (m) void this.newAgentAttachments?.pickPhotos(this.agentModel, m.id, this.machineKey(m), m.title || m.id);
              })
              .id('agent.attach.pick_photos')
            Button(tr('files'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link).constraintSize({ minHeight: Tokens.controlBar })
              .enabled(!!this.chosenAgentMachine() && this.agentModel.connected && !this.creatingAgent)
              .onClick(() => {
                const m = this.chosenAgentMachine();
                if (m) void this.newAgentAttachments?.pickFiles(this.agentModel, m.id, this.machineKey(m), m.title || m.id);
              })
              .id('agent.attach.pick_files')
          }.width('100%').padding({ left: 8, right: 8, top: 4 })
        } else if (!supportsFirstMessageAttachments(this.newAgentLauncherMeta()) && this.newAgentAttachments?.hasItems) {
          Text(tr('start_attachments_launcher_refusal'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%').padding({ left: 12, right: 12, top: 6 }).id('agent.attach.refusal')
        }
        this.agentSectionTitle('flow_start_tab_name',true)
        TextInput({text:this.agentTabName,placeholder:tr('flow_start_tab_name_placeholder')})
          .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
          .fontSize(Tokens.interfaceFontVp(17,this.environment.fontScale))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)})
          .fontColor(Colors.ink).backgroundColor(Colors.sheetCard).borderRadius(PhoneStyle.cardRadius)
          .constraintSize({minHeight:this.agentSize(52.33,59.33)}).width('100%').padding({left:20,right:20})
          .enterKeyType(EnterKeyType.Done).accessibilityText(tr('flow_start_tab_name'))
          .onFocus(() => this.focusAgentDraft('agent.tab_name'))
          .onBlur(() => { if (this.focusedAgentField === 'agent.tab_name') this.focusedAgentField = ''; })
          .onChange((value:string) => { this.agentTabName = value; }).id('agent.tab_name')
        Text(tr('flow_start_tab_name_help')).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
          .fontColor(Colors.secondary).width('100%').padding({left:20,right:20,top:6}).id('agent.tab_name.help')
        if ((this.agentWorktree || this.pickedAgentTree) && !this.selectedAgentTree()) Text(tr('project_gone')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.danger).padding(8)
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
  private async loadAgentLaunchers(): Promise<void> {
    const rev = ++this.launcherRevision, form = this.agentFormRevision, owner = this.agentModel, machine = this.chosenAgentMachine()?.id;
    this.agentLauncherOptions = []; this.agentLauncherLabels = []; this.agentPresets = []; this.agentTierProfile = ''; this.machineDefaultLabel = ''; this.launchListReady = false; this.loadingLaunchers = false; this.launcherData = []; this.blockedLaunchers = []; this.defaultLauncherName = ''; this.agentUsesModelSettings = false; this.agentConfiguredModel = '';
    if (!machine || !owner.connected) return;
    const scope = owner.scope(), epoch = owner.connectionGeneration();
    this.loadingLaunchers = true;
    try {
      const replies = await Promise.all([
        owner.repo().call('/api/v1/machines/' + encodeURIComponent(machine) + '/launchers?purpose=agent.new'),
        owner.repo().call('/api/v1/model-config/purposes/agent.new').catch((): Record<string,Object> => Wire.payload([],[]))
      ]);
      const reply = replies[0];
      if (rev !== this.launcherRevision || form !== this.agentFormRevision || !owner.owns(epoch,scope) || this.chosenAgentMachine()?.id !== machine) return;
      const standard = Wire.object(reply,'default');
      const purpose = Wire.object(replies[1],'purpose'), configured = Wire.object(purpose,'effective');
      this.agentUsesModelSettings = Wire.text(purpose,'id') === 'agent.new';
      const configuredProvider = this.agentUsesModelSettings ? Wire.text(configured,'provider') : '';
      this.agentConfiguredModel = configuredProvider ? Wire.text(configured,'model') : '';
      this.defaultLauncherName = (configuredProvider || Wire.text(standard,'provider')).replace(/^launcher\./,'');
      const machineProvider = Wire.text(standard,'provider').replace(/^launcher\./,''), machineModel = Wire.text(standard,'model');
      const label = machineProvider || machineModel ? [machineProvider,machineModel] : [this.defaultLauncherName,this.agentConfiguredModel];
      this.machineDefaultLabel = label.filter((v:string) => !!v).join(' · ');
      const allowed = Wire.rows(reply, 'launchers').filter((item: Record<string,Object>) => !!Wire.text(item,'name') && !Object.keys(Wire.object(item,'block')).length);
      this.launcherData = allowed; this.launchListReady = Array.isArray(reply['launchers']);
      const blocked = Wire.rows(reply,'launchers').filter((v:Record<string,Object>) => !!Object.keys(Wire.object(v,'block')).length)
        .concat(Wire.rows(reply,'unavailable'));
      this.blockedLaunchers = blocked.filter((v:Record<string,Object>) => !!Wire.text(v,'name')).map((v:Record<string,Object>) => {
        const reason = Wire.text(Wire.object(v,'block'),'reason') || Wire.text(v,'reason') || tr('offline');
        return new LaunchChoice(Wire.text(v,'name'),builtinLauncherTitle(Wire.text(v,'name'),Wire.text(v,'display_name'),Wire.object(v,'driver')),reason,true);
      });
      this.agentLauncherOptions = allowed.map((item: Record<string,Object>) => Wire.text(item,'name'));
      this.agentTierProfile = Wire.text(Wire.object(reply,'tiers_profile'),'name');
      this.agentPresets = Wire.rows(reply,'tiers').filter((v:Record<string,Object>) => !!Wire.text(v,'name') && this.agentLauncherOptions.includes(Wire.text(v,'launcher')));
      this.agentLauncherLabels = allowed.map((item: Record<string,Object>) => builtinLauncherTitle(Wire.text(item,'name'),Wire.text(item,'display_name'),Wire.object(item,'driver')));
      if (!this.agentPanel) this.loadAgentModels();
    } catch (_) { /* Older nodes support entering the existing launcher name directly. */ }
    finally {
      if (rev === this.launcherRevision && form === this.agentFormRevision) {
        this.loadingLaunchers = false;
      }
    }
  }
  private agentDraftKey(): string { return 'new-agent:' + (this.agentWorktree?.key || this.agentTodo?.id || 'standalone'); }
  private async prepareAgent(todo?: ResourceRow, tree?: ProjectWorktree, keepForward: boolean = false, atDestination?: () => boolean, computer?: ResourceRow): Promise<void> {
    if (!keepForward) this.chatForward.clearNew();
    const revision = ++this.agentFormRevision, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => revision === this.agentFormRevision && this.model.owns(generation,scope) && (!atDestination || atDestination());
    this.focusedAgentField = ''; this.agentTabName = '';
    this.startTreeSource = undefined; this.startWorktree.close(); this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.agentPanel = '';
    this.launchChoices.clear(); this.recentSetups = []; this.recentAgentDirectories = []; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.loadingLaunchers = false;
    this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm(); this.newAgentAttachments?.reset();
    this.startInNewWorktree = false; this.startWorktreeBranch = '';
    this.machineIntent++; this.switchingAgentMachine = false; this.agentMachineKey = ''; this.agentPreset = ''; this.projectCatalog.startError = false; this.readerShown = false; this.creatingAgent = false; this.newTask = ''; this.directory = ''; this.launcher = ''; this.agentTodo = todo; this.agentWorktree = undefined; this.pickedAgentTree = '';
    try {
      let owner = computer ? await this.model.viewFor(computer) : todo ? await this.model.viewFor(todo) : this.model;
      if (tree) {
        const machine = this.model.directoryMachines.find((row: ResourceRow) => row.group === tree.group && row.manager === tree.manager && row.id === tree.machine);
        if (!tree.canStart || !machine || !this.agentMachineOnline(machine)) throw new Error('request_updated');
        owner = await this.model.viewFor(machine);
      }
      if (!current()) return;
      this.agentModel = owner; this.agentWorktree = tree;
      if (tree) {
        const index = this.agentMachines().findIndex((row: ResourceRow) => row.id === tree.machine);
        if (index < 0 || !owner.connected) throw new Error('request_updated');
        this.agentMachineKey = this.machineKey(this.agentMachines()[index]);
      }
      if (!tree && !this.projectCatalog.projects.length && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
      const raw = await owner.loadView(this.agentDraftKey());
      if (!current()) return;
      const saved = Wire.parse(raw); this.newTask = Wire.text(saved, 'task', todo ? todo.title + (Wire.text(todo.data(), 'notes') ? '\n\n' + Wire.text(todo.data(), 'notes') : '') : '');
      if (!tree) {
        const index = this.agentMachines().findIndex((row: ResourceRow) => row.id === Wire.text(saved, 'machine') && (!row.group || row.group === owner.profile.id) && (!row.manager || row.manager === owner.profile.manager));
        if (index >= 0) this.agentMachineKey = this.machineKey(this.agentMachines()[index]);
        this.pickedAgentTree = Wire.text(saved, 'tree');
      }
      this.directory = tree ? normalizeDirectoryInput(tree.cwd) : (usableProjectFolder(Wire.text(saved, 'directory')) || '');
      this.launcher = Wire.text(saved, 'launcher'); this.agentPreset = Wire.text(saved,'preset');
      this.agentModelId = Wire.text(saved,'model'); this.agentEffort = Wire.text(saved,'effort');
      if (!this.agentMachineKey) {
        const local = this.agentMachines().filter((m:ResourceRow) => (!m.group || m.group === owner.profile.id) && (!m.manager || m.manager === owner.profile.manager));
        const m = local.find((v:ResourceRow) => v.id === Wire.text(saved,'machine')) || local.find((v:ResourceRow) => this.agentMachineOnline(v));
        if (m) this.agentMachineKey = this.machineKey(m);
      }
      this.sheetKind = 'newagent'; this.showSheet = true;
      if (computer) {
        const index = this.agentMachines().findIndex((candidate: ResourceRow) => this.sameMachine(candidate, computer));
        if (index < 0) throw new Error('request_updated');
        this.agentMachineKey = this.machineKey(this.agentMachines()[index]);
      }
      const first = this.chosenAgentMachine();
      if (first && first.group && (first.group !== owner.profile.id || first.manager !== owner.profile.manager)) this.pickAgentMachine(first,true);
      else { this.loadAgentLaunchers(); this.loadRecentSetups(); }
    } catch (error) { if (current()) {
        if (tree) this.projectCatalog.startError = true;
        this.model.reportError(error as Error);
      } }
  }
  private saveAgentDraft(): void {
    if (this.sheetKind !== 'newagent' || !this.showSheet) return;
    const owner = this.agentModel, generation = owner.connectionGeneration(), scope = owner.scope();
    owner.saveView(this.agentDraftKey(), JSON.stringify(Wire.payload(['task', 'directory', 'launcher', 'machine', 'tree', 'preset','model','effort'], [this.newTask, this.directory, this.launcher, this.chosenAgentMachine()?.id || '', this.pickedAgentTree,this.agentPreset,this.agentModelId,this.agentEffort])))
      .catch(() => { if (owner.owns(generation, scope)) owner.error = 'cache_unavailable'; });
  }
  private machineKey(row:ResourceRow): string {
    return JSON.stringify([row.group || this.agentModel.profile.id,row.manager || this.agentModel.profile.manager,row.id]);
  }
  private sameMachine(a:ResourceRow,b:ResourceRow|undefined):boolean { return !!b && this.machineKey(a) === this.machineKey(b); }
  private agentOwnsMachine(row:ResourceRow|undefined):boolean {
    return !!row && (!row.group || row.group === this.agentModel.profile.id) && (!row.manager || row.manager === this.agentModel.profile.manager);
  }
  private agentMachineOnline(row:ResourceRow):boolean {
    const data = row.data();
    return row.state !== 'offline' && Wire.bool(data,'online',true) && Wire.text(data,'trust') !== 'pending' && !Wire.bool(data,'pending_confirm') && !Wire.bool(data,'pending');
  }
  private agentMachines():ResourceRow[] {
    const owner = this.agentModel;
    if (this.agentWorktree || this.agentTodo) return owner.machines.filter((v:ResourceRow) => !v.manager || v.manager === owner.profile.manager);
    return this.model.directoryMachines.length ? this.model.directoryMachines : owner.machines;
  }
  private async pickAgentMachine(row:ResourceRow,force:boolean = false):Promise<void> {
    if (!this.agentMachineOnline(row) || !force && this.sameMachine(row,this.chosenAgentMachine()) && this.agentOwnsMachine(row) && this.agentModel.connected || this.agentWorktree && row.id !== this.agentWorktree.machine) return;
    const intent = ++this.machineIntent, form = this.agentFormRevision, root = this.model, epoch = root.connectionGeneration(), scope = root.scope();
    this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm();
    this.newAgentAttachments?.syncMachine(this.machineKey(row), row.title || row.id);
    this.agentMachineKey = this.machineKey(row); this.switchingAgentMachine = true; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; this.launcherRevision++;
    this.launchChoices.clear(); this.recentSetups = []; this.recentAgentDirectories = []; this.pickedAgentTree = ''; this.directory = ''; this.launcher = ''; this.agentPreset = ''; this.agentModelId = ''; this.agentEffort = ''; this.agentPermissionMode = ''; this.loadingLaunchers = false;
    try {
      const owner = await root.viewFor(row);
      if (intent !== this.machineIntent || form !== this.agentFormRevision || !root.owns(epoch,scope)) return;
      if (!owner.connected) throw new Error('offline');
      this.agentModel = owner; this.saveAgentDraft(); this.loadAgentLaunchers(); this.loadRecentSetups();
    } catch (error) { if (intent === this.machineIntent && form === this.agentFormRevision) this.startFailure = (error as Error).message || 'offline'; }
    finally { if (intent === this.machineIntent && form === this.agentFormRevision) this.switchingAgentMachine = false; }
  }
  private async loadInitialAgentDirectory(): Promise<void> {
    const machine = this.chosenAgentMachine(), owner = this.agentModel, revision = this.agentFormRevision, intent = this.machineIntent;
    if (!machine || this.agentWorktree || !this.agentOwnsMachine(machine)) return;
    const epoch = owner.connectionGeneration(), scope = owner.scope();
    try {
      const result = await owner.repo().call('/api/v1/machines/'+encodeURIComponent(machine.id)+'/dirs?path=');
      if (owner !== this.agentModel || !owner.owns(epoch,scope) || this.agentFormRevision !== revision || this.machineIntent !== intent ||
        !this.showSheet || this.sheetKind !== 'newagent' || !this.sameMachine(machine,this.chosenAgentMachine())) return;
      this.recentAgentDirectories = recentLaunchDirectories(result);
      if (!this.pickedAgentTree && !this.agentPanel && !usableProjectFolder(this.directory)) {
        const history = (owner.sessions || []).map((row: ResourceRow): RecentSessionFolderCandidate => ({
          machineId: row.machine,
          manager: row.manager,
          group: row.group,
          assistant: Wire.bool(row.data(), 'assistant'),
          archived: Wire.bool(row.data(), 'archived'),
          cwd: row.path || Wire.text(row.data(), 'cwd'),
          updatedAt: Wire.text(row.data(), 'updated_at', Wire.text(row.data(), 'last_at'))
        }));
        this.directory = resolveDefaultAgentFolder({
          saved: this.directory,
          recentDirs: this.recentAgentDirectories.map((item: LaunchChoice) => item.id),
          sessions: history,
          machineId: machine.id,
          machineManager: owner.profile.manager,
          machineGroup: owner.profile.id,
          machineHome: Wire.text(machine.data(), 'home'),
          dirsPath: Wire.text(result, 'path')
        });
      }
    } catch (_) {
      if (owner === this.agentModel && owner.owns(epoch, scope) && !this.pickedAgentTree && !this.agentPanel && !usableProjectFolder(this.directory)) {
        const home = Wire.text(machine.data(), 'home');
        this.directory = resolveDefaultAgentFolder({
          saved: this.directory,
          machineId: machine.id,
          machineManager: owner.profile.manager,
          machineGroup: owner.profile.id,
          machineHome: home
        });
      }
    }
  }
  private async loadRecentSetups():Promise<void> {
    this.loadInitialAgentDirectory();
    const owner = this.agentModel, form = this.agentFormRevision, epoch = owner.connectionGeneration(), scope = owner.scope();
    try {
      const list = loadAgentSetups(await owner.loadView('recent-agent-setups'));
      if (form === this.agentFormRevision && owner === this.agentModel && owner.owns(epoch,scope)) this.recentSetups = list;
    } catch (_) { /* Recent entries are optional. */ }
  }
  private recentFolderTitle(setup:RecentAgentSetup):string {
    const machine = this.agentMachines().find((row:ResourceRow) => this.machineKey(row) === setup.machine);
    const cwd = setup.cwd.replace(/\/+$/,'') || setup.cwd;
    if (machine && cwd === Wire.text(machine.data(),'home') && cwd) return '~';
    return cwd.split('/').filter((part:string) => !!part).pop() || cwd || tr('project_temporary_session');
  }
  private recentMachineTitle(setup:RecentAgentSetup):string {
    return this.agentMachines().find((m:ResourceRow) => this.machineKey(m) === setup.machine)?.title || tr('machines');
  }
  private async reuseSetup(setup:RecentAgentSetup):Promise<void> {
    const row = this.agentMachines().find((m:ResourceRow) => this.machineKey(m) === setup.machine);
    if (!row || !this.agentMachineOnline(row)) { this.startFailure = 'offline'; return; }
    await this.pickAgentMachine(row);
    if (!this.sameMachine(row,this.chosenAgentMachine()) || this.startFailure || !this.showSheet) return;
    this.pickedAgentTree = setup.tree; this.directory = setup.cwd; this.launcher = setup.launcher;
    this.agentModelId = setup.model; this.agentEffort = setup.effort; this.agentPreset = setup.preset; this.saveAgentDraft();
  }
  private availableAgentTrees(): ProjectWorktree[] {
    const machine = this.chosenAgentMachine(), owner = this.agentModel, rows: ProjectWorktree[] = [];
    if (!machine || !this.agentOwnsMachine(machine)) return rows;
    for (const project of this.projectCatalog.projects) {
      for (const tree of project.trees) {
        if (tree.canStart && tree.machine === machine.id && tree.group === owner.profile.id && tree.manager === owner.profile.manager) rows.push(tree);
      }
    }
    return rows;
  }
  private selectedAgentTree():ProjectWorktree|undefined {
    if (this.pickedAgentTree) return this.availableAgentTrees().find((tree:ProjectWorktree) => tree.key === this.pickedAgentTree);
    if (!this.agentWorktree) return undefined;
    const preset = this.agentWorktree;
    if (preset.receiptCurrent && !preset.receiptCurrent()) return undefined;
    const current = preset.receiptCurrent ? this.projectCatalog.selectedWorktree(preset.key) : this.projectCatalog.tree(preset.key);
    return current && current.cwd === preset.cwd && (!preset.receiptCurrent || current.matchesCreated(preset)) ? current : undefined;
  }
  private chosenAgentMachine():ResourceRow|undefined {
    const machines = this.agentMachines();
    if (this.agentMachineKey) return machines.find((row:ResourceRow) => this.machineKey(row) === this.agentMachineKey);
    if (this.agentWorktree) return machines.find((row:ResourceRow) => row.id === this.agentWorktree?.machine);
    return machines.find((row:ResourceRow) => this.agentMachineOnline(row));
  }
  private agentFingerprint(): string { return JSON.stringify([this.agentModel.scope(), this.agentTodo?.id || '', this.chosenAgentMachine()?.id || '', this.newTask, this.agentTabName, this.directory, this.launcher, this.agentModelId, this.agentEffort, this.agentPermissionMode, this.agentWorktree?.key || this.pickedAgentTree, this.selectedAgentTree()?.key || '', this.selectedAgentTree()?.cwd || '', this.startInNewWorktree, this.startWorktreeBranch]); }
  private async createAgent(): Promise<void> {
    const machine = this.chosenAgentMachine(), tree = this.selectedAgentTree(); if (!machine || !this.canStartAgent()) return;
    const owner = this.agentModel, generation = owner.connectionGeneration(), scope = owner.scope(), rootGeneration = this.model.connectionGeneration(), rootScope = this.model.scope(), revision = this.agentFormRevision, fingerprint = this.agentFingerprint(), draftKey = this.agentDraftKey();
    const valid = (): boolean => owner.owns(generation, scope) && this.model.owns(rootGeneration, rootScope) && revision === this.agentFormRevision && this.showSheet && this.sheetKind === 'newagent' && fingerprint === this.agentFingerprint() &&
      (!this.agentWorktree?.receiptCurrent || this.selectedAgentTree()?.canStart === true && !!this.chosenAgentMachine() && this.agentMachineOnline(this.chosenAgentMachine()!));
    this.creatingAgent = true; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false;
    try {
      const effort = this.startAgentEffort();
      const permissionMode = sentNewAgentPermissionMode(this.agentPermissionMode, this.newAgentLauncherMeta());
      let submittedDir = normalizeSubmittedDirectory(this.directory, tree?.cwd);
      let boundWorkspaceId = tree?.boundStart ? tree.sourceId : '';
      let boundHost = tree?.boundStart ? tree.source : '';
      let createdWorktreePath = '';
      let createdWorktreeHost = '';
      if (this.startInNewWorktree && submittedDir && !tree) {
        const added = await WorktreeActions.createAgentWorktree(
          owner,
          machine.id,
          submittedDir,
          this.startWorktreeBranch.trim(),
          agentWorktreeNameHint(this.newTask, submittedDir),
          '',
          this.model.language === 'default' ? '' : this.model.language
        );
        if (added.path) {
          submittedDir = added.path;
          createdWorktreePath = added.path;
        }
        if (added.workspace_id) {
          boundWorkspaceId = added.workspace_id;
          if (!boundHost) boundHost = 'herdr';
          createdWorktreeHost = boundHost;
        }
        if (!valid()) {
          if (createdWorktreePath && owner.connected) {
            WorktreeActions.removeAgentWorktree(owner, machine.id, createdWorktreePath, createdWorktreeHost, true, false).catch(() => {});
          }
          return;
        }
      }
      const hasStagedAttachments = !!this.newAgentAttachments?.needsPostStartDelivery();
      const forwarded = this.chatForward.newFor(owner);
      const hasForwardImages = !!forwarded?.images.length;
      const note = this.newTask;
      const prompt = hasStagedAttachments ? '' : this.chatForward.newPrompt(owner, note);
      let row: ResourceRow;
      try {
        row = await owner.createAgent(prompt, machine, submittedDir, this.launcher, this.agentTodo?.id || '', valid, boundWorkspaceId, boundHost, this.agentModelId, effort, this.agentTabName, '', permissionMode);
      } catch (createErr) {
        if (createdWorktreePath && owner.connected) {
          await WorktreeActions.removeAgentWorktree(owner, machine.id, createdWorktreePath, createdWorktreeHost, true, false).catch(() => {});
        }
        throw createErr instanceof Error ? createErr : new Error(String(createErr));
      }
      if (!owner.owns(generation, scope) || !this.model.owns(rootGeneration, rootScope)) return;

      // Once the Hub has created the session, record setup and dismiss the Start sheet before post-create
      // delivery so a failed attachment upload never causes a duplicate createAgent() on retry.
      const setup = new RecentAgentSetup(); setup.machine = this.machineKey(machine); setup.cwd = submittedDir; setup.tree = tree?.key || '';
      setup.launcher = this.launcher; setup.model = this.agentModelId; setup.effort = effort; setup.preset = this.agentPreset;
      const updated = rememberAgentSetup(this.recentSetups,setup);
      owner.saveView('recent-agent-setups',JSON.stringify(Wire.payload(['entries'],[updated]))).catch(() => {});
      this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm();
      this.showSheet = false; this.newTask = ''; this.agentPermissionMode = ''; this.startInNewWorktree = false; this.startWorktreeBranch = ''; this.startFailure = ''; this.startFailureUncertain = false; this.startFailureDesktopSetup = false; this.startFailureDefinitive = false; owner.saveView(draftKey, '').catch(() => {});
      row.group = owner.profile.id; row.manager = owner.profile.manager;

      const afterCreateValid = (): boolean => owner.owns(generation, scope) && this.model.owns(rootGeneration, rootScope);
      try {
        if (hasStagedAttachments) {
          const typedForStage = hasForwardImages ? '' : this.chatForward.newPrompt(owner, note);
          await this.newAgentAttachments.deliverAfterCreate(owner, row, typedForStage, afterCreateValid);
          if (hasForwardImages && afterCreateValid()) {
            await this.chatForward.afterNew(owner, row, note);
          } else if (forwarded && !hasForwardImages) {
            this.chatForward.clearNew();
          }
        } else {
          await this.chatForward.afterNew(owner, row, note);
        }
      } catch (deliveryError) {
        if (afterCreateValid() && typeof owner.reportError === 'function') {
          owner.reportError(deliveryError as Error);
        }
      } finally {
        this.newAgentAttachments?.reset();
      }
      if (!afterCreateValid()) return;
      if (this.projectPlace() || this.agentTodo) this.openLinkedResource(row); else this.openPickedChat(row);
    } catch (error) { if (valid()) { const errObj = error as Object as Record<string, Object>; const rawErr = (error as Error).message || 'failed'; const c = classifyAgentLaunchFailure({ message: rawErr, code: Wire.text(errObj, 'code'), status: Wire.number(errObj, 'status', 0), resultUnknown: Wire.bool(errObj, 'resultUnknown'), resultPending: Wire.bool(errObj, 'resultPending'), operationBlocked: owner.operationBlocked('/api/v1/sessions') }); this.startFailureUncertain = c.uncertain; this.startFailureDesktopSetup = c.desktopSetupIncomplete; this.startFailureDefinitive = c.definitive; this.startFailure = worktreeErrorKey(rawErr); } }
    finally { if (revision === this.agentFormRevision) this.creatingAgent = false; }
  }
  private routeRow(param: Object): ResourceRow { return NavigationContext.rowFrom(param as string); }
  private chatTitle(param: Object): string {
    const row = this.routeRow(param);
    const current = this.detailModel.sessions.concat(this.detailModel.conversations).find((item: ResourceRow) => item.key() === row.key());
    const target = current || row;
    if (this.detailModel.isAutoRenamingRow(target)) {
      return tr('agent_renaming');
    }
    return sessionDisplayTitle(target.title, target.data(), this.detailModel.useHerdrTabName) || tr(row.kind === 'conversation' ? 'main_chat' : 'agents');
  }
  private async restoreTarget(name: string, param: Object): Promise<void> {
    const descriptor = NavigationContext.from(name, param as string);
    if (!descriptor.scoped) return;
    const key = this.childKey(name, param), revision = ++this.routeRevision, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const keepContent = this.targetReady(name, param);
    if (!keepContent) { this.chatReady = false; this.detailRoute = ''; }
    try {
      let row = descriptor.row; const view = await this.model.viewFor(row, name === 'session');
      if (['session', 'conversation'].includes(row.kind) && !row.machine) {
        let resolved = view.conversations.concat(view.sessions).find((item: ResourceRow) => item.id === row.id || item.session === row.session && !!row.session);
        if (!resolved && view.connected) { await view.refresh(); resolved = view.conversations.concat(view.sessions).find((item: ResourceRow) => item.id === row.id || item.session === row.session && !!row.session); }
        if (!resolved) throw new Error('request_updated'); row = resolved;
      } else if (name === 'session' && row.machine && (row.session || row.id) &&
        typeof view.resolveSessionByIds === 'function' && view.connected &&
        !(view.sessions || []).some((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === (row.session || row.id))) {
        const resolved = await view.resolveSessionByIds(row.machine, row.session || row.id, true);
        if (resolved) row = resolved;
      }
      if (revision !== this.routeRevision || this.activeChild !== key || !this.model.owns(generation, scope)) return;
      if (this.detailModel !== view) this.detailModel.hideConversation();
      this.detailModel = view;
      const ownsRoute = (): boolean => revision === this.routeRevision && this.activeChild === key && this.model.owns(generation, scope);
      const ready = (): void => {
        if (ownsRoute() && view.selected.key() === row.key() && !this.targetReady(name,param)) this.markDetailReady(key);
      };
      if (row.key() !== view.selected.key()) {
        await view.select(row, true, ownsRoute, name === 'session' ? ready : undefined);
      } else if (name === 'session' || name === 'conversation') { if (view.connected) view.showConversation(row); }
      if (!ownsRoute() || view.selected.key() !== row.key()) return;
      ready();
      if (name === 'assistant' || name === 'settings' && descriptor.page === 'voice') view.watchDecisions(true);
    } catch (error) { if (revision === this.routeRevision && this.activeChild === key && this.model.owns(generation, scope)) this.model.reportError(error as Error); }
  }
  private routeShown(name: string, param: Object): void {
    const last = this.stack.size()-1;
    if (last < 0 || this.stack.getAllPathName()[last] !== name || this.stack.getParamByIndex(last) !== param) return;
    this.syncPhonePath();
    if (this.activeChild !== this.childKey(name, param)) this.dismissChatActions();
    this.activeChild = this.childKey(name, param); if (name === 'extension') this.extensionTitle = this.routeRow(param).title; if (name === 'todo') this.todoTitle = this.routeRow(param).title; this.shownName = name; this.shownParam = param as string;
    this.detailModel.watchDecisions(false);
    if (!['session', 'conversation'].includes(name)) this.detailModel.hideConversation(name !== 'tools');
    if (name === 'applications') this.applications.refresh();
    if (['projects','project','project_tree','machine_projects'].includes(name) && !this.projectCatalog.projects.length && !this.projectCatalog.loading) this.projectCatalog.refresh(this.model);
    if (name === 'settings' && this.settingsKind(param) === 'appearance') this.ensureAgentWorkspace();
    const descriptor = NavigationContext.from(name, param as string);
    if (descriptor.scoped) this.restoreTarget(name, param);
    else { this.routeRevision++; this.markDetailReady(this.activeChild); if (name === 'resources') this.model.listResources(param as string); }
  }
  @Builder targetLoading(name: string, param: Object) {
    Column({ space: Tokens.gap }) {
      if (this.model.error) {
        Text(trError(this.model.error)).fontSize(Tokens.typeSize('secondary',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.restoreTarget(name, param))
      } else LoadingProgress().width(Tokens.touch).height(Tokens.touch)
    }.width('100%').height('100%').justifyContent(FlexAlign.Center)
  }
  @Builder destinationTitle(name: string, param: Object) {
    if (this.mainDestination(name, param) && !this.wide()) this.peerTitle(true)
    else Text(this.destinationTitleText(name, param))
      .constraintSize({ minHeight: this.headerHeight() })
      .fontSize(Tokens.typeSize('navTitle', Tokens.isCompactWidth(this.activeFoldLayout.masterWidth)))
      .minFontScale(Tokens.typeMinScale('navTitle'))
      .maxFontScale(Tokens.typeMaxScale('navTitle'))
      .fontWeight(FontWeight.Medium).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
      .padding({ left: this.destinationBackHidden(name, param) ? Tokens.page : 0 })
      .margin({ start: LengthMetrics.vp(this.deviceTitleGap(name, param)) })
  }
  private deviceTitleGap(name: string, param: Object): number {
    if (name !== 'settings' || this.destinationBackHidden(name, param)) return 0;
    const page = this.settingsKind(param);
    return page === 'devices' || page === 'machines' ? Tokens.inset : 0;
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

  private destinationBackHidden(name: string, param: Object): boolean {
    if (this.mainDestination(name, param) || name === 'session' && Wire.bool(this.routeRow(param).data(), 'navigation_root') && this.wide() && this.model.section === 1) return true;
    return this.wide() && this.stack.size() === 1 && this.stack.getAllPathName()[0] === name && this.stack.getParamByIndex(0) === param;
  }
  private destinationTitleText(name: string, param: Object): string {
    if (name === 'computer') return tr('computer_screen_open');
    if (name === 'overview') return tr('overview');
    if (name === 'resources_hub') return tr('resources');
    if (name === 'resources' && param === 'health' && !this.wide()) return tr('phone_drawer_health');
    if (name === 'machine_agents') return this.routeRow(param).title || tr('phone_machines');
    if (name === 'machine_settings') return tr('phone_machine_detail');
    if (name === 'settings' && this.settingsKind(param) === 'machines') return tr('phone_machines');
    if (name === 'recordings') return tr('knowledge_kind_meetings');
    if (name === 'knowledge_meetings') return tr('knowledge');
    if (name === 'knowledge_map') return tr('ks_map_title');
    if (name === 'knowledge' && this.routeRow(param).path === 'recordings') return this.routeRow(param).title || tr('knowledge_kind_recordings');
    if (name === 'projects') return tr('projects');
    if (name === 'machine_projects') return this.projectCatalog.projects.find((row: PersonaProject) => row.hostKey === param)?.machine || tr('phone_machines');
    if (name === 'project') return this.projectCatalog.projects.find((row: PersonaProject) => row.key === param)?.title || tr('projects');
    if (name === 'project_tree') return this.projectCatalog.tree(param as string)?.title || tr('project_worktree');
    if (name === 'settings_root') return tr('settings');
    if (name === 'assistant') return tr(Wire.text(this.routeRow(param).data(), 'assistant_item_kind') === 'plan' ? 'assistant_feed_plan' : 'assistant_feed_receipt');
    return name === 'session' || name === 'conversation' ? this.chatTitle(param) : name === 'resources' ? tr(param === 'todo' ? 'todos' : param === 'inbox' ? 'inbox' : param === 'health' ? 'health_home_title' : 'knowledge') : name === 'applications' ? tr('applications') : name === 'extension' ? this.extensionTitle : name === 'todo' ? this.todoTitle || this.routeRow(param).title || this.routeRow(param).id : name === 'settings' ? this.settingsTitle(param) : name === 'tools' ? tr('workspace') : name === 'history' ? tr('interaction_history') : this.routeRow(param).title || this.routeRow(param).id;
  }
  @Builder destination(name: string, param: Object) {
    NavDestination() {
      Stack({ alignContent: Alignment.Top }) {
      Column() {
      if (['projects','project','project_tree','machine_projects'].includes(name)) {
        this.projectPage(name, param as string)
      } else if (name === 'session' || name === 'conversation') {
        if (this.targetReady(name, param)) Conversation({ onRelated:(row:ResourceRow,anchor?:RelatedReadingPosition) => this.openRelated(name,param,row,anchor), takeReturnAnchor:() => this.takeRelatedAnchor(name,param), onOpenComputer:(row:ResourceRow) => {
          if (this.activeChild === this.childKey(name,param) && this.targetReady(name,param) && this.selectedComputer()?.key() === row.key()) this.openComputer(row);
        }, onOpenInChatScreen:(row:ResourceRow) => {
          if (this.activeChild === this.childKey(name,param) && this.targetReady(name,param) && this.selectedComputer()?.key() === row.key()) this.openInChatScreen(row);
        }, readingHeader:this.agentReadingHeader,headerOwner:this.activeChild===this.childKey(name,param) ? this.readingHeaderOwner : '', onOpenTriage: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', true); }, onOpenVoiceSettings: (settingsPage: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(settingsPage, row); }, liftHost:this.messageLift, forwardState:this.chatForward, onForwardOrigin:(row:ResourceRow,item:string):void => this.openPickedChat(row,item), searchPresented:this.chatSearchShown, searchHitId:this.searchHitFor(param), decisionTool:this.decisionToolFor(param), model: this.detailModel, placementFormFactor: this.placementFormFactor(), onPlace: (kind: string) => { if (this.activeChild === this.childKey(name, param)) this.openSpace(kind); }, admission: (): boolean => this.activeChild === this.childKey(name, param) && this.targetReady(name, param), onOpenFile: (path: string) => this.openTools(path), onOpenTerminal: () => { if (this.activeChild === this.childKey(name, param)) this.openTools('', 2); }, active: this.activeChild === this.childKey(name, param), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager), showContextMenu: this.mainDestination(name, param) || this.hideChatTitle(name, param), onOpenCard: (itemId: string, kind: string) => { if (this.activeChild === this.childKey(name, param) && this.targetReady(name, param)) this.openAssistantCard(itemId, kind); }, onLongDraftHeader: (floating: boolean) => {
          const child = this.childKey(name, param);
          if (floating && this.activeChild === child && this.targetReady(name, param)) this.longDraftIdentity = child;
          else if (!floating && this.longDraftIdentity === child) this.longDraftIdentity = '';
        }, onPrimaryStop: (shown: boolean) => { if (this.activeChild === this.childKey(name, param) && this.targetReady(name, param)) this.inlineStopIdentity = shown ? JSON.stringify([this.detailModel.scope(), this.detailModel.connectionGeneration(), this.detailModel.target()]) : ''; }, onShowActions: () => this.showChatActions(name, param), actionItems: this.placedChatMenuActions, actionsVisible: this.chatBodyMenuVisible && this.activeChild === this.childKey(name, param), actionsRequest: this.chatMenuRevision, sessionReviewMenu: this.sessionReviewMenu, askSideRequest: this.askSideRequest, assistantModelRequest: this.assistantModelRequest, importantTurnsRequest: this.importantTurnsRequest, onHideActions: (request: number) => this.closeChatActions(request) })
        else this.targetLoading(name, param)
      } else if (name === 'history') {
        if (this.targetReady(name, param)) InteractionHistoryPage({ model: this.detailModel, active: this.activeChild === this.childKey(name, param), onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager) })
        else this.targetLoading(name, param)
      } else if (name === 'tools') {
        if (this.targetReady(name, param)) SessionTools({ model: this.detailModel, placementFormFactor: this.placementFormFactor(), phoneSheetHeight:this.compactFormHeight(), initialTab:Wire.number(Wire.parse(param as string),'entry_tab'), onOpenLink: (address: string) => this.openReader(address), initialFile: Wire.text(Wire.parse(param as string), 'open_file'), onWorkspaceReady: (workspace: SessionWorkspace | undefined) => this.detailModel.setWorkspace(workspace) })
        else this.targetLoading(name, param)
      } else if (name === 'applications') {
        ExtensionNavigationPage({ directory: this.applications, onOpen: (entry: ExtensionNavigationEntry): void => { if (this.activeChild === this.childKey(name, param)) this.openApplication(entry); } })
      } else if (name === 'extension') {
        Column() {
          if (!this.applicationAllowed(param)) Row({ space: Tokens.gap }) {
            Text(tr('application_unavailable')).fontSize(Tokens.typeSize('secondary',this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).layoutWeight(1)
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).enabled(!this.applications.loading).onClick(() => this.applications.refresh())
          }.width('100%').padding(Tokens.page)
          Column() {
        if (this.targetReady(name, param)) ExtensionPage({ model: this.detailModel, extensionId: this.routeRow(param).id, uiId: Wire.text(this.routeRow(param).data(), 'ui'), state: Wire.text(this.routeRow(param).data(), 'state'), context: Wire.object(this.routeRow(param).data(), 'context'), active: this.activeChild === this.childKey(name, param), authorized: this.applicationAllowed(param), conversationHost: this.extensionConversation.host, refreshRevision: this.extensionRefreshRevision + (Wire.text(this.routeRow(param).data(), 'navigation_extension') ? this.applications.revision : 0), onTitle: (title: string) => { if (this.activeChild === this.childKey(name, param)) { this.extensionTitle = title; this.extensionConversation.setContext({ title: title || undefined }); } }, onNavigate: (effect: ExtensionUINavigationEffect) => this.extensionNavigate(name, param, effect), onLink: (address: string) => { if (this.activeChild === this.childKey(name, param)) this.openReader(address); }, onBack: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } } })
            else this.targetLoading(name, param)
          }.width('100%').layoutWeight(1).visibility(this.applicationAllowed(param) ? Visibility.Visible : Visibility.None)
        }.width('100%').height('100%')
      } else if (name === 'overview') {
        OverviewPage({ model: this.model, active: this.activeChild === this.childKey(name, param),
          onNavigate: (k: string, a: string, b: string) => { if (this.activeChild === this.childKey(name, param)) this.routeOverview(k, a, b); } })
      } else if (name === 'resources_hub') {
        ResourcesPage({ model: this.model, initialSection: typeof param === 'string' ? param : 'usage', active: this.activeChild === this.childKey(name, param),
          onMachineAction: (k: string, row?: ResourceRow) => this.routeResourcesMachine(name, param, k, row) })
      } else if (name === 'machine_agents' || name === 'settings' && this.settingsKind(param) === 'machines') {
        MachineDirectory({model:this.model,settingsScope:this.model.section === 3 || this.phoneSettingsDepth >= 0, selected:name === 'machine_agents' ? this.routeRow(param) : undefined, active:this.activeChild === this.childKey(name,param),
          onMachine:(row:ResourceRow) => this.routeResourcesMachine(name,param,'machine',row), onDetails:(row:ResourceRow) => this.routeResourcesMachine(name,param,'details',row),
          onComputer:(row:ResourceRow) => this.routeResourcesMachine(name,param,'computer',row), onComputerUnlock:(row:ResourceRow) => this.routeResourcesMachine(name,param,'computer_unlock',row),
          onManage:() => this.routeResourcesMachine(name,param,'manage'), onSession:(row:ResourceRow) => this.routeResourcesMachine(name,param,'session',row),
          onStorageMap:(row:ResourceRow) => this.routeResourcesMachine(name,param,'storage_map',row), onTerminals:(row:ResourceRow) => this.routeResourcesMachine(name,param,'terminals',row), onRemoved:(machineId:string) => this.onMachineRemoved(machineId)})
      } else if (name === 'machine_settings') {
        if (!this.routeRow(param).id || this.targetReady(name,param)) SettingsPage({model:this.routeRow(param).id ? this.detailModel : this.model, initialMachine:this.routeRow(param).id ? this.routeRow(param) : undefined,
          onNewSession:(row:ResourceRow) => { void this.prepareAgent(undefined, undefined, false, () => this.activeChild === this.childKey(name,param), row); }, page:'machines',active:this.activeChild === this.childKey(name,param),onComputer:(row:ResourceRow) => this.openComputer(row),
          onChat:(row:ResourceRow) => { if (this.routeRow(param).id) void this.openMachineChat(param,row,name); else this.openFrom(name,param,row); }})
        else this.targetLoading(name,param)
      } else if (name === 'computer') {
        if (this.targetReady(name, param)) ComputerScreenPage({ model: this.detailModel, row: this.routeRow(param), active: this.activeChild === this.childKey(name, param),
          fullscreen: this.immersiveComputer(name, param), autoUnlock: this.computerAutoUnlock, fromSession: this.computerFromSession, onFullscreen: (shown: boolean) => {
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
            void this.handBackComputerSession(session);
            if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); }
          }, onClose: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } } })
        else this.targetLoading(name, param)
      } else if (name === 'file') {
        if (this.targetReady(name, param)) RemoteDocumentPage({ model: this.detailModel, placementFormFactor: this.placementFormFactor(), row: this.routeRow(param), active: this.activeChild === this.childKey(name, param), onLink: (address: string) => this.openReader(address) })
        else this.targetLoading(name, param)
      } else if (name === 'inbox' || name === 'todo_source' || name === 'todo_thread' || name === 'resources' && param === 'inbox') {
        if (name === 'resources' || this.targetReady(name, param)) InboxWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: name === 'resources' ? this.model : this.detailModel, row: name === 'resources' ? undefined : this.routeRow(param), list: name === 'resources', phoneList: !this.wide() && name === 'resources', visible: this.activeChild === this.childKey(name, param), refreshRevision: this.inboxRefreshRevision, toolbarActions:!this.wide() && this.rootModuleMenuKind()==='inbox', composeRevision:this.inboxComposeRevision, keyboardCommand: name === 'resources' ? this.listKeyboardCommand : '', keyboardSeq: name === 'resources' ? this.listKeyboardSeq : 0, requestedTab: this.inboxTabRequest, tabRequestSeq: this.inboxTabRequestSeq, historyFocusId: this.inboxHistoryFocusId, onTabChanged: (tab: InboxWorkspaceTab) => { this.inboxActiveTab = tab; }, onComposeAvailability:(enabled:boolean) => { if (this.activeChild===this.childKey(name,param) && this.rootModuleMenuKind()==='inbox') { this.inboxComposeScope=this.inboxPermissionOwner();this.inboxComposeAvailable=enabled; } }, handoffRequested: this.pendingInboxHandoff === this.childKey(name, param), onHandoffConsumed: () => { if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = ''; },
          onChanged: () => { if (this.activeChild === this.childKey(name, param)) this.inboxRefreshRevision++; }, onOpen: (row: ResourceRow) => this.openFrom(name, param, row), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onOpenHistoryTodo: (todoId: string) => { const todo = this.model.todos.find((r: ResourceRow) => r.id === todoId); if (todo) this.openLinkedResource(todo); else if (this.model.todosPageVisible()) this.openSpace('todo'); }, onOpenHistoryTaskRun: (_taskId: string, _runId?: string) => { this.openSpace('schedules'); }, onOpenHistorySettings: () => { this.openSettings('notifications'); }, onOpenWeeklyReview: (reviewId?: string) => { this.openWeeklyReviewSheet(reviewId || ''); }, onHandoff: (row: ResourceRow) => this.openFrom(name, param, row), onBatchHandoffPrompt: (snippet: string, count: number) => this.handleBatchHandoffPrompt(snippet, count), onLink: (address: string) => this.openReader(address), onOpenTriageSettings: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', false); } })
        else this.targetLoading(name, param)
      } else if (name === 'todo' || name === 'resources' && param === 'todo') {
        if (name === 'resources' || this.targetReady(name, param)) TodoWorkspacePage({ placementFormFactor: this.placementFormFactor(), model: name === 'resources' ? this.model : this.detailModel, row: name === 'todo' ? this.routeRow(param) : undefined, list: name === 'resources', visible: this.activeChild === this.childKey(name, param),
          phoneList:!this.wide() && name==='resources' && param==='todo', phoneDetail:!this.wide() && name==='todo', createRevision:this.todoCreateRevision, keyboardCommand: name === 'resources' ? this.listKeyboardCommand : '', keyboardSeq: name === 'resources' ? this.listKeyboardSeq : 0,
          onTitle: (title: string) => { if (name === 'todo' && this.activeChild === this.childKey(name, param)) this.todoTitle = title; }, onOpen: (row: ResourceRow) => this.openFrom(name, param, row), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager), onCreateAgent: (todo: ResourceRow) => this.createAgentFrom(name, param, todo), onBatchHandoffPrompt: (snippet: string, count: number) => this.handleBatchHandoffPrompt(snippet, count) })
        else this.targetLoading(name, param)
      } else if (name === 'knowledge_map') {
        if (param === this.model.scope()) PhoneKnowledgeMap({ model:this.model,
          onEntry:(row:ResourceRow)=>this.openFrom(name,param,row), onSelection:()=>{ if (this.activeChild===this.childKey(name,param)) this.pushPlace('settings','phone_knowledge_selection'); } })
      } else if (name === 'knowledge' || name === 'recordings' || name === 'knowledge_meetings' || name === 'resources' && param === 'knowledge') {
        if (name !== 'knowledge' || this.targetReady(name, param)) KnowledgeWorkspacePage({ meetingMenu:name==='recordings' ? this.meetingOptions : undefined,landingMenu:!this.wide() && (name==='knowledge_meetings' || name==='resources' && param==='knowledge') ? this.knowledgeMenu : undefined, initialKind: name === 'recordings' ? 'recordings' : name === 'knowledge_meetings' ? 'meetings' : '', editRevision:this.recordingEditRevision, phoneRecordingDetail:name==='knowledge' && !this.wide(), onOpenMap:() => { if (this.activeChild === this.childKey(name,param)) this.pushPlace('knowledge_map',this.model.scope()); }, onOpenMemory:() => { if (this.activeChild === this.childKey(name,param)) this.openSettings('memory'); }, onAllMeetings:() => { if (this.activeChild === this.childKey(name,param)) this.pushPlace('knowledge_meetings',''); }, model: name !== 'knowledge' ? this.model : this.detailModel, row: name === 'knowledge' ? this.routeRow(param) : undefined, visible: this.activeChild === this.childKey(name, param),
          onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onChat: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address) })
        else this.targetLoading(name, param)
      } else if (name === 'resources' && param === 'health') {
        HealthWorkspacePage({ model: this.model, onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onChat: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address) })
      } else if (name === 'resources' || name === 'resource') {
        if (name === 'resources' || this.targetReady(name, param)) ResourcePage({ model: name === 'resources' ? this.model : this.detailModel, onLink: (address: string) => this.openReader(address), kind: name === 'resources' ? param as string : this.routeRow(param).kind, list: name === 'resources', onOpen: (row: ResourceRow) => this.openFrom(name, param, row),
          onHandoff: (row: ResourceRow) => this.handoffResource(row) })
        else this.targetLoading(name, param)
      } else if (name === 'settings_root') {
        this.settingsList()
      } else if (name === 'assistant') {
        if (this.targetReady(name, param)) AssistantDetailPage({ onOpenTriage: () => { if (this.activeChild === this.childKey(name, param)) this.openSettings('triage', true); }, model: this.detailModel, active: this.activeChild === this.childKey(name, param), itemId: Wire.text(this.routeRow(param).data(), 'assistant_item_id'), kind: Wire.text(this.routeRow(param).data(), 'assistant_item_kind'), onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager), onDeleted: (deletedId: string) => { this.stack.pop(); this.savePath(); this.onConversationDeleted(deletedId); } })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && (this.settingsKind(param) === 'phone' || this.settingsKind(param) === 'voice')) {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) DevicePage({ model: this.settingsModel(param), page: this.settingsKind(param), active: this.activeChild === this.childKey(name, param), onLeave: (owner: ClientModel) => this.restoreDeviceOwner(owner), onLink: (address: string) => this.openReader(address), onScopedLink: (address: string, manager: string) => this.openReader(address, manager), onOpenVoiceSettings: (settingsPage: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(settingsPage, row); } })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && this.settingsKind(param) === 'phone_knowledge_selection') {
        PhoneKnowledgeSelection({model:this.settingsModel(param)})
      } else if (name === 'settings' && this.settingsKind(param) === 'phone_meeting_options') {
        PhoneMeetingSettings({model:this.settingsModel(param)})
      } else if (name==='settings' && this.settingsKind(param)==='phone_settings_advanced') {
        SettingsDirectory({advanced:true,model:this.settingsModel(param),label:(key:string):string=>this.settingsLabel(key),onOpen:(key:string)=>this.openSettings(key)})
      } else if (name==='settings' && this.settingsKind(param)==='phone_inbox_sources') {
        PhoneInboxSources({model:this.settingsModel(param),navigation:this.inboxSourcesNav,onAsk:(text:string)=>this.askFromInboxSources(text),
          onWeb:(address:string)=>this.openReader(address)})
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
        PhoneSettingsOptions({model:this.model,page:this.settingsKind(param),label:(k:string):string => this.settingsLabel(k),onOpen:(k:string) => this.openSettings(k)})
      } else if (name === 'settings' && ['phone_agent_folders', 'phone_claude_config', 'phone_codex_config', 'phone_agy_config', 'phone_agent_followup'].includes(this.settingsKind(param))) {
        PhoneAgentSettingsPage({model:this.settingsModel(param), page:this.settingsKind(param)})
      } else if (name === 'settings' && this.isAdminPage(this.settingsKind(param))) {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) AdminWorkspacePage({ model: this.settingsModel(param), page: this.settingsKind(param) === 'phone_new_assistant' ? 'managers' : this.settingsKind(param), createManagerOnly:this.settingsKind(param) === 'phone_new_assistant', installingManager:NavigationContext.installingManagerFor(param as string,this.model.scope()), row: NavigationContext.from(name, param as string).scoped ? NavigationContext.from(name, param as string).row : undefined, active: this.activeChild === this.childKey(name, param), refreshRevision: this.adminRefreshRevision,
          onOpenResource: (row: ResourceRow) => this.openFrom(name, param, row), onOpenMachine: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail('machines', row); }, onOpenPage: (nextPage: string) => { if (this.activeChild === this.childKey(name, param)) this.openSettings(nextPage, NavigationContext.from(name, param as string).scoped); }, onMemorySource: (href: string) => this.openMemoryDreamSource(name, param, href) })
        else this.targetLoading(name, param)
      } else if (name === 'settings' && this.settingsKind(param) === 'devices') {
        SignedInDevicesPage({ model: this.model, active: this.activeChild === this.childKey(name, param) })
      } else if (name === 'settings' && this.settingsKind(param) === 'ssh') {
        SshSettingsPage({ tunnel: this.settingsModel(param).ssh, active: this.activeChild === this.childKey(name, param),
          onSaved: (): void => { const owner = this.settingsModel(param); if (this.activeChild === this.childKey(name, param)) owner.selectProfile(owner.profile, true); } })
      } else if (name === 'settings') {
        if (!NavigationContext.from(name, param as string).scoped || this.targetReady(name, param)) SettingsPage({ model: phoneAppearancePage(this.settingsKind(param)) || this.settingsKind(param) === 'phone_agent_layout' ? this.model : this.settingsModel(param), onNewSession:(row:ResourceRow) => { void this.prepareAgent(undefined, undefined, false, () => this.activeChild === this.childKey(name,param), row); }, phoneAppearanceRoute:this.settingsKind(param).startsWith('phone_look_') ? this.settingsKind(param) : '',
          placementFormFactor:this.placementFormFactor(), agentLayoutOnly:this.settingsKind(param) === 'phone_agent_layout', agentWorkspace: this.agentWorkspace, onChat: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openLinkedResource(row); }, active: this.activeChild === this.childKey(name, param), page: this.settingsKind(param) === 'phone_agent_layout' || phoneAppearancePage(this.settingsKind(param)) ? 'appearance' : this.settingsKind(param), onDetail: (page: string, row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openSettingsDetail(page, row); }, onExtension: (extensionId: string, uiId: string, title: string) => { if (this.activeChild === this.childKey(name, param)) this.openExtension(this.settingsModel(param), extensionId, uiId, title); }, onBack: () => { if (this.activeChild === this.childKey(name, param)) { this.stack.pop(); this.savePath(); } }, onComputer: (row: ResourceRow) => { if (this.activeChild === this.childKey(name, param)) this.openComputer(row); }, onOpen: (page: string) => this.openSettings(page, NavigationContext.from(name, param as string).scoped), onPair: () => this.pairFromSettings(), onDemo: () => { this.model.useDemo(); }, onExitDemo: () => { void this.exitDemoMode(); }, onStartFirstChat: () => this.openSpace('persona') })
        else this.targetLoading(name, param)
      }
      }.width('100%').height('100%')
      if (this.wide() && !this.immersiveComputer(name, param)) {
        this.phoneTopScrollScrim(name === 'resources' && param === 'inbox' ? 'grouped' : 'canvas')
      }
      }.width('100%').height('100%')
    }.title({ builder: () => this.destinationTitle(name, param), height: this.headerHeight() }, { systemMaterial: this.titleMaterial })
      .hideTitleBar(!this.wide() || this.immersiveComputer(name, param) || this.hideChatTitle(name, param))
      .preferredOrientation(this.screenOrientation(name, param))
      .hideBackButton(this.destinationBackHidden(name, param))
      .backgroundColor(name === 'resources' && param === 'inbox' ? Colors.grouped : Colors.canvas)
      .menus(this.navigationMenus(name, param))
      .onShown(() => this.routeShown(name, param))
      .onHidden(() => { if (name === 'computer' && (this.activeChild === this.childKey(name, param) || this.immersiveComputer(name, param))) {
        this.finishComputerFullscreen(); this.computerReturnOrientation = undefined;
      } if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = ''; if (this.activeChild === this.childKey(name, param)) { this.activeChild = ''; this.dismissChatActions(); } if ((name === 'session' || name === 'conversation') && this.routeRow(param).key() === this.detailModel.selected.key()) this.detailModel.hideConversation(false); if (name === 'assistant') this.detailModel.watchDecisions(false); if (name === 'tools') this.detailModel.releaseTerminal(); })
      .onBackPressed((): boolean => {
        if (this.dismissTopOverlay()) return true;
        if (this.immersiveComputer(name, param)) { this.exitComputerFullscreen(); return true; }
        if (this.returnToPhoneSettings()) return true;
        if (this.pendingInboxHandoff === this.childKey(name, param)) this.pendingInboxHandoff = '';
        this.phoneBack();
        return true;
      })
  }
  private forwardSourceModel(): ClientModel {
    return this.chatForward.isChoosing(this.model) ? this.model : this.detailModel;
  }
  private isForwardChoosing(): boolean {
    return this.chatForward.isChoosing(this.detailModel) || this.chatForward.isChoosing(this.model);
  }
  private closeForwardNavigation(): boolean {
    if (this.isForwardChoosing()) { this.chatForward.cancelPicker(); return true; }
    if (this.chatForward.isPicking(this.detailModel)) { this.chatForward.end(); return true; }
    return false;
  }
  @Monitor('showSheet') forwardFormVisibility(change:IMonitor): void {
    const visible=change.value<boolean>('showSheet');
    if (visible && visible.before && !visible.now && this.sheetKind==='newagent') this.chatForward.clearNew();
  }
  @Builder forwardPickerContent() { SystemThemeScope() {
    PhoneChatForwardPicker({source:this.forwardSourceModel(),state:this.chatForward,onTarget:(row:ResourceRow):void => this.openPickedChat(row),
      onNewAgent:():void => { if (this.chatForward.newFor(this.model)) void this.prepareAgent(undefined,undefined,true); }})
  } }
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
      onDock: () => this.handleCodeDetachToggle(),
      onWorkspaceReady: (ws: SessionWorkspace | undefined) => {
        this.detachedCodeWorkspace = ws;
        if (ws) ws.selectTab(this.detachedCodeTab);
      },
      onOpenLink: (address: string) => this.openReader(address)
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
        canPopOut: this.canPopOutWindowNow(),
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
              windowWidthVp: this.effectiveWindowWidthVp()
            });
          }
        },
        onBackToChat: (): void => {
          const origin = this.inChatScreenSession;
          this.closeInChatScreen();
          if (origin) this.openLinkedResource(origin);
        },
        onHandBack: (sessionRow: ResourceRow): void => {
          void this.handBackComputerSession(sessionRow);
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
        onConfirmStop: (rec: ActiveHubRecording) => this.confirmStopWorkspaceRecording(rec)
      })
    }
  }

  private modalSheetOptions(onDisappear: () => void, dragBar: boolean = true): SheetOptions {
    return {
      height: SheetSize.LARGE,
      preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
      dragBar,
      keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
      showClose: false,
      backgroundColor: Colors.sheetBackground,
      onDisappear
    };
  }

  build() {
    Stack() {
    if (this.drawerFraction > 0 && this.fullHeightPhone() && !this.environment.keyboardHeightPx) {
      Row() {
        Row().width(this.drawerFraction * this.drawerWidth()).height('100%')
          .background(Colors.phoneDrawerSurface, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
        Stack() {
          Row().width('100%').height('100%').background(Colors.canvas, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
          Row().width('100%').height('100%').opacity(this.drawerFraction)
            .background(Colors.subtleScrim, { ignoresLayoutSafeAreaEdges: [LayoutSafeAreaEdge.BOTTOM] })
        }.layoutWeight(1).height('100%')
      }.width('100%').height('100%').hitTestBehavior(HitTestMode.None).accessibilityLevel('no-hide-descendants')
    }
    ThemeScope({ systemControls: this.look.accentId === 'style' && usesSystemStyleColors(this.model.style),
      styleID: phoneInterfaceStyleID(this.model.style),
      interfaceAccent: deviceLookInterfaceTint(this.look.accentId,this.model.style,this.environment.dark,
        this.environment.dark ? this.look.palette(this.model.style).dark : this.look.palette(this.model.style).light),
      surfaces: deviceLookSurface(this.model.style, this.look.accentId, this.environment.dark, this.look.palette(this.model.style)),
      selectedAccentInk: deviceLookSelectedFilterInk(this.look.palette(this.model.style), this.environment.dark) }) {
    Stack({alignContent:Alignment.TopStart}) {
      if (this.model.profile.id && !this.wide() && (this.spacesShown || this.drawerMounted)) {
        Column() { this.spacesContent() }.width(this.drawerWidth()).height('100%').backgroundColor(Colors.canvas)
          .accessibilityLevel(this.spacesShown ? 'auto' : 'no-hide-descendants')
      }
      Stack({alignContent:Alignment.TopStart}) {
    Row() {
    Column() {
      if (!this.model.profile.id) {
        Stack() {
          PhoneFirstRun({error:this.model.error ? trError(this.model.error) : '',pendingCleanup:this.model.pendingCleanupCount>0,
            onScan:()=>this.openSheet('connect', 'scan'),
            onManual:()=>this.openSheet('connect', 'manual'),onDemo:()=>this.openSheet('tour'),onCleanup:()=>this.model.retryCleanup()})
        }.width('100%').height('100%')
          .bindSheet($$this.showSheet, this.sheetContent(), { title: this.usesCustomSheetHeader() ? undefined : {title:this.sheetTitle()}, height: this.sheetKind === 'newagent' || this.compactPairing() ? this.compactFormHeight() : SheetSize.LARGE, keyboardAvoidMode: this.sheetKind === 'newagent' ? SheetKeyboardAvoidMode.RESIZE_ONLY : undefined, showClose: !this.usesCustomSheetHeader(), onWillDismiss:(d:DismissSheetAction) => { if (this.sheetKind === 'newagent' && this.agentPanel) this.closeAgentPanel(); else if (!this.creatingAgent) d.dismiss(); } })
      } else {
        Column() {
          if (this.wide() && this.paneFocusRingVisible && (this.focusedPane === 'master' || this.focusedPane === 'chat')) {
            Row({ space: 0 }) {
              Row()
                .width(this.effectiveMasterWidthVp())
                .height(2)
                .backgroundColor(this.focusedPane === 'master' ? Colors.link : Color.Transparent)
              Row()
                .layoutWeight(1)
                .height(2)
                .backgroundColor(this.focusedPane === 'chat' ? Colors.link : Color.Transparent)
            }
            .width('100%')
            .accessibilityText(tr(this.focusedPane === 'master' ? 'workstation_pane_master' : 'workstation_pane_chat'))
            .id('workstation.pane.focus_ring')
          }
          if (this.model.demo && this.model.profile.id) DemoModeStrip({ onExit: () => { void this.exitDemoMode(); } })
          this.activeRecordingWorkspaceBanner()
          if (!this.wide() && !this.floatingProjectHeader && !this.floatingDraftHeader && (this.phoneTop || this.model.section!==1 || !this.agentSearching) && this.phoneTop !== 'project_tree' && (this.phoneTop || !this.projectPlace() || !this.projectSearching)) this.phoneHeader()
          Navigation(this.stack) { this.primaryContent() }.title({ builder: this.peerTitle, height: this.headerHeight() }, { systemMaterial: this.titleMaterial }).titleMode(NavigationTitleMode.Mini)
            .hideBackButton(true).hideTitleBar(this.rail() || !this.wide()).menus([])
            .backgroundColor(Colors.canvas)
            .toolbarConfiguration([])
            .hideNavBar(!!this.fullscreenComputer).mode(this.wide() && !this.fullscreenComputer ? NavigationMode.Split : NavigationMode.Stack)
            .navBarWidth(this.cockpitBudget.masterWidth)
            .navBarWidthRange(this.cockpitBudget.collapsedRail ? [Tokens.collapsed, Tokens.collapsed] : [this.activeFoldLayout.masterMin, this.activeFoldLayout.masterMax])
            .minContentWidth(this.activeFoldLayout.detailMin).enableDragBar(!this.cockpitBudget.collapsedRail).navDestination(this.destination)
            .onAreaChange(() => this.updateBreakpoint()).width('100%').layoutWeight(1).padding({ bottom: this.phoneBottomBarRoom() })

            .bindSheet($$this.showSheet, this.sheetContent(), { title: this.usesCustomSheetHeader() ? undefined : {title:this.sheetTitle()}, height: this.sheetKind === 'newagent' || this.compactPairing() ? this.compactFormHeight() : SheetSize.LARGE, keyboardAvoidMode: this.sheetKind === 'newagent' ? SheetKeyboardAvoidMode.RESIZE_ONLY : undefined, showClose: !this.usesCustomSheetHeader(), onWillDismiss:(d:DismissSheetAction) => { if (this.sheetKind === 'newagent' && this.agentPanel) this.closeAgentPanel(); else if (!this.creatingAgent) d.dismiss(); }, onDisappear: () => { if (this.sheetKind === 'newagent') { this.newAgentAttachments?.cancelUploads(); this.newAgentAttachments?.reset(); this.agentWaitingForReconnect = false; this.agentReconnectRetry?.disarm(); } } })
          if (this.showDetachedCodePane() && !this.hoverSplit.active) {
            this.detachedWideCodePane()
          }
        }
        .width('100%')
        .height(this.hoverSplit.active ? this.hoverSplit.topPaneHeightVp : 'auto')
        .layoutWeight(this.hoverSplit.active ? 0 : 1)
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
              onStepRelay: (direction: 1 | -1) => this.stepFoldRelay(direction),
              onOpenToolsTab: (tab: number) => this.openTools('', tab),
              onOpenXiaoYi: () => this.openXiaoYiQuick(),
              onToggleInspector: () => this.toggleFoldInspector(),
              onOpenPickedChat: (row: ResourceRow) => this.openPickedChat(row)
            })
          }.width('100%').layoutWeight(1).id('fold.hover.tabletop')
        }
      }
    }.layoutWeight(1).height('100%').backgroundColor(Colors.canvas)
      .accessibilityLevel(this.chatSearchShown || this.spacesShown && !this.wide() ? 'no-hide-descendants' : 'auto')
    if (this.showInChatSplitScreen()) {
      Row() {
        Divider().vertical(true).strokeWidth(Tokens.divider).color(Colors.divider).height('100%')
        Column() {
          this.inChatScreenPanelContent(false)
        }.layoutWeight(1).height('100%')
      }
      .width('42%')
      .constraintSize({ minWidth: 320, maxWidth: 520 })
      .height('100%')
      .backgroundColor(Colors.canvas)
    }
    if (this.showFoldInspector()) {
      FoldInspectorPanel({
        model: this.model,
        detailModel: this.detailModel,
        panelWidth: this.effectiveInspectorWidth(),
        postureLabel: this.foldPostureLabel(),
        postureKind: this.activeFoldLayout.posture,
        windowWidthVp: this.effectiveWindowWidthVp(),
        masterWidthVp: this.effectiveMasterWidthVp(),
        detailMinVp: this.activeFoldLayout.detailMin,
        isMaximized: isInspectorMaximizedForPosture(this.workstationLayout, this.activeFoldLayout.posture),
        canDetachCode: this.canDetachCodeNow(),
        codeDetached: this.workstationLayout.codeDetached,
        canPopOutWindow: this.canPopOutWindowNow(),
        canFloatPulse: this.canFloatPulseNow(),
        floatPulseActive: this.floatWindow.floatPulseActive,
        codeWindowPoppedOut: this.floatWindow.codeSubWindowOpen,
        screenWindowPoppedOut: this.floatWindow.screenSubWindowOpen,
        screenWindowMachineId: this.floatWindow.screenSubWindowMachineId,
        showShortcutHints: this.wide(),
        paneFocused: this.paneFocusRingVisible && this.focusedPane === 'workbench',
        isTriFold: this.isTriFoldPosture(),
        initialTab: this.foldWorkbenchTab,
        tabSignal: this.foldWorkbenchTabSignal,
        pendingInterruptKey: this.workbenchInterruptKey,
        onClose: () => {
          this.setFoldInspectorOpen(false);
        },
        onOpenTools: () => this.openTools(),
        onOpenToolsTab: (tab: number) => {
          if (this.shownName === 'tools') this.detailModel.selectWorkspaceTab(tab);
          else this.openTools('', tab);
        },
        onOpenSession: (row: ResourceRow) => this.openPickedChat(row),
        onStepRelay: (direction: 1 | -1) => this.stepFoldRelay(direction),
        onInterruptSession: (row: ResourceRow) => { this.interruptSessionFromWorkbench(row); },
        onOpenXiaoYi: () => this.openXiaoYiQuick(),
        onOpenTokenUsage: () => { this.tokenUsageOpen = true; },
        onOpenLink: (address: string) => this.openReader(address),
        onResizeWidth: (width: number, commit: boolean) => this.handleInspectorResize(width, commit),
        onToggleMaximize: () => this.handleInspectorMaximizeToggle(),
        onToggleCodeDetach: () => this.handleCodeDetachToggle(),
        onPopOutCodeWindow: () => { void this.togglePopOutWindow('code'); },
        onPopOutScreenWindow: (machine?: ResourceRow) => { void this.togglePopOutWindow('screen', machine); },
        onOpenStorageMap: (machine: ResourceRow) => {
          this.storageUsageRow = machine;
          this.storageUsageSheetShown = true;
        },
        onToggleFloatPulse: () => { void this.toggleFloatPulseWindow(); },
        onOpenShortcutsHud: () => this.toggleShortcutHud(),
        onFocusPane: () => { this.focusedPane = 'workbench'; },
        onTabChanged: (tab: number) => { if (tab !== this.foldWorkbenchTab) this.persistFoldWorkbenchTab(tab); }
      })
    }
    }.width('100%').height('100%')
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
        .borderRadius(this.drawerFraction > 0 && !this.wide() ? 55 : 0).clip(this.drawerFraction > 0 && !this.wide())
        .shadow({radius:this.drawerFraction > 0 && !this.wide() ? 24 : 0,color:Colors.drawerShadow})
        .translate({x:this.wide() ? 0 : this.drawerFraction * this.drawerWidth()})
      if (this.chatSearchShown && this.startSearchInAgents) Column() {
        this.phoneSearch()
      }.width('100%').height('100%').backgroundColor(Colors.grouped).zIndex(2).id('shell.chat_search')
      if (!this.wide() && (this.phoneMoreShown || this.phoneMoreDragFraction > 0)) {
        PhoneMoreOverlay({ spaces: this.arrangedSpaces('drawer'), inboxCount: this.placeCount('inbox'), todoCount: this.placeCount('todo'), hubName: this.model.profile.name, interactive: this.phoneMoreShown && this.phoneMoreDragFraction === 0, onSelectSpace: (kind: string): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; this.openSpace(kind); }, onClose: (): void => { this.phoneMoreShown = false; this.phoneMoreDragFraction = 0; } }).translate({ x: computeMoreOverlayTranslateX(this.phoneMoreDragFraction > 0 ? this.phoneMoreDragFraction : (this.phoneMoreShown ? 1 : 0), this.phoneWidth) }).animation(this.phoneMoreDragFraction === 0 ? Motion.state(this.environment.reduceMotion) : undefined).zIndex(2)
      }
      Column().width(0).height(0)
        .bindSheet(this.chatSearchShown && !this.startSearchInAgents, this.allChatsSheet(), {
          height:this.compactFormHeight(), preferType:SheetType.BOTTOM, showClose:false, dragBar:false, backgroundColor:Colors.canvas,
          onWillDismiss:(dismiss:DismissSheetAction) => { this.chatSearchShown=false; dismiss.dismiss(); }
        })
    }.width('100%').height('100%').padding({top:this.compactNavigationInset()}).clip(true)
      .backgroundColor(this.compactInsetSurface())
      .blur(this.messageLift.current ? this.getUIContext().vp2px(3) : 0)
      .accessibilityLevel(this.messageLift.current ? 'no-hide-descendants' : 'auto')
      .onAreaChange((_old:Area,now:Area) => {
        const nextWidth = Number(now.width);
        const nextHeight = Number(now.height);
        const changed = nextWidth !== this.phoneWidth || nextHeight !== this.phoneHeight;
        this.phoneWidth = nextWidth;
        this.phoneHeight = nextHeight;
        if (changed) this.updateBreakpoint();
      })
      .parallelGesture(PanGesture({fingers:1,direction:PanDirection.Horizontal,distance:12}).tag('phone.shell.pan')
        .onActionStart((event:GestureEvent) => this.startPhonePan(event))
        .onActionUpdate((event:GestureEvent) => this.movePhonePan(event.offsetX))
        .onActionEnd((event:GestureEvent) => this.endPhonePan(event.offsetX,event.velocityX))
        .onActionCancel(() => this.endPhonePan(0,0)))
      .onGestureRecognizerJudgeBegin((event: BaseGestureEvent, current: GestureRecognizer, peers: GestureRecognizer[]) =>
        this.judgePhonePan(event, current, peers), true)
      .bindSheet(this.wide() && this.spacesShown, this.spacesSheetContentSystem(), { title: { title: tr('conversation_spaces') }, height: SheetSize.LARGE, showClose: true,
        onAppear: () => { this.spacesLayoutReady = true; this.measureSpaces(); }, onDisappear: () => { this.spacesLayoutReady = false; if (this.wide()) this.spacesShown = false; } })
    }
    Column().width(0).height(0).bindSheet($$this.quickPaletteOpen, this.quickPaletteSheet(), this.modalSheetOptions(() => { this.quickPaletteOpen = false; }))
    Column().width(0).height(0).bindSheet($$this.starredSheetShown, this.starredSheetContent(), this.modalSheetOptions(() => { this.starredSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.exportSheetShown, this.exportSheetContent(), this.modalSheetOptions(() => { this.exportSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.archivedSheetShown, this.archivedSheetContent(), this.modalSheetOptions(() => { this.archivedSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.standingAuthSheetShown, this.standingAuthSheetContent(), this.modalSheetOptions(() => { this.standingAuthSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.fullSearchSheetShown, this.fullSearchSheetContent(), this.modalSheetOptions(() => { this.fullSearchSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.autoChatsSheetShown, this.autoChatsSheetContent(), this.modalSheetOptions(() => { this.autoChatsSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.tokenUsageOpen, this.tokenUsageSheet(), this.modalSheetOptions(() => { this.tokenUsageOpen = false; }, !this.wide()))
    Column().width(0).height(0).bindSheet($$this.navigationOrderSheetShown, this.navigationOrderSheetContent(), this.modalSheetOptions(() => { this.navigationOrderSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.spacesSheetShown, this.spacesSheetContent(), {
      height: SheetSize.LARGE,
      preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
      dragBar: true,
      keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
      showClose: false,
      backgroundColor: Colors.sheetBackground,
      onWillDismiss: (dismiss: DismissSheetAction) => {
        if (dismiss.reason === DismissReason.PRESS_BACK && this.spacesSheetCanStepBack) {
          this.spacesSheetBackRevision++;
        } else {
          this.spacesSheetShown = false;
          dismiss.dismiss();
        }
      },
      onDisappear: () => { this.spacesSheetShown = false; this.spacesSheetCanStepBack = false; }
    })
    Column().width(0).height(0).bindSheet($$this.directionsSheetShown, this.directionsSheetContent(), {
      height: SheetSize.LARGE,
      preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
      dragBar: true,
      keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
      showClose: false,
      backgroundColor: Colors.sheetBackground,
      onWillDismiss: (dismiss: DismissSheetAction) => {
        if (dismiss.reason === DismissReason.PRESS_BACK && this.directionsSheetCanStepBack) {
          this.directionsSheetBackRevision++;
        } else {
          this.directionsSheetShown = false;
          dismiss.dismiss();
        }
      },
      onDisappear: () => { this.directionsSheetShown = false; this.directionsSheetCanStepBack = false; }
    })
    Column().width(0).height(0).bindSheet($$this.weeklyReviewSheetShown, this.weeklyReviewSheetContent(), this.modalSheetOptions(() => { this.weeklyReviewSheetShown = false; this.weeklyReviewAutoWalk = false; }))
    Column().width(0).height(0).bindSheet($$this.pushInterceptsSheetShown, this.pushInterceptsSheetContent(), this.modalSheetOptions(() => { this.pushInterceptsSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.ownerApprovalSheetShown, this.ownerApprovalSheetContent(), this.modalSheetOptions(() => { this.ownerApprovalSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.storageUsageSheetShown, this.storageUsageSheetContent(), this.modalSheetOptions(() => { this.storageUsageSheetShown = false; }))
    Column().width(0).height(0).bindSheet($$this.terminalsSheetOpen, this.terminalsSheetContent(), this.modalSheetOptions(() => { this.terminalsSheetOpen = false; }))
    Column().width(0).height(0).bindSheet(this.conversationGroupActions.editor !== undefined, this.groupEditorSheet(), {
      height: SheetSize.LARGE, showClose: false, dragBar: true, backgroundColor: Colors.sheetBackground,
      onWillDismiss: (dismiss: DismissSheetAction) => { this.conversationGroupActions.editor = undefined; dismiss.dismiss(); } })
    Column().width(0).height(0).bindSheet($$this.topicsSheetShown, this.topicsSheetContent(), this.modalSheetOptions(() => { this.topicsSheetShown = false; }))
    Column().width(0).height(0).bindSheet(!this.model.profile.id && this.phoneSettingsShown, this.phoneSettings(), {
      height: this.wide() ? SheetSize.LARGE : this.compactFormHeight(),
      preferType: this.wide() ? SheetType.CENTER : SheetType.BOTTOM,
      showClose: false, dragBar: false, backgroundColor: Colors.sheetBackground,
      onWillDismiss: (dismiss: DismissSheetAction) => {
        if (dismiss.reason === DismissReason.PRESS_BACK && this.phoneSettingsPage) this.backPhoneSetting();
        else { this.phoneSettingsShown = false; dismiss.dismiss(); }
      },
      onDisappear: () => { this.phoneSettingsShown = false; }
    })
    Column().width(0).height(0).bindSheet($$this.directionPermissionsVisible,this.directionPermissionsSheet(),{
      title:{title:tr('phone_default_permissions')},height:SheetSize.LARGE,showClose:true,
      onDisappear:()=>{this.directionPermissionsVisible=false;this.directionPermissionsTarget='';}})
    Column().width(0).height(0).bindSheet($$this.activityVisible, this.backgroundActivitySheet(), {
      height: '97.4%', preferType: SheetType.BOTTOM, dragBar: false, showClose: false,
      onDisappear: () => { this.activityVisible = false; this.activityRow = undefined; } })
    Column().width(0).height(0).bindSheet(this.isForwardChoosing(),this.forwardPickerContent(),{
      height:forwardRestingDetent,detents:[forwardRestingDetent,SheetSize.LARGE],
      detentSelection:this.chatForward.expanded ? SheetSize.LARGE : forwardRestingDetent,
      preferType:SheetType.BOTTOM,dragBar:true,showClose:false,
      onDisappear:():void => { if (this.isForwardChoosing()) this.chatForward.cancelPicker(); }})
    Column().width(0).height(0).bindSheet(this.inChatScreenOpen && !this.wide() && !!this.inChatScreenRow && (this.shownName === 'session' || this.shownName === 'conversation'), this.inChatScreenSheetSystem(), {
      height: SheetSize.LARGE,
      preferType: SheetType.BOTTOM,
      showClose: false,
      dragBar: false,
      onWillDismiss: (dismiss: DismissSheetAction) => { this.closeInChatScreen(); dismiss.dismiss(); },
      onDisappear: () => { this.inChatScreenOpen = false; this.releaseInChatScreen(); }
    })
    Column().width(0).height(0).bindSheet($$this.docScanSheetOpen, this.docScannerSheet(), {
      height: SheetSize.LARGE,
      preferType: SheetType.BOTTOM,
      dragBar: false,
      showClose: true,
      backgroundColor: Colors.canvas,
      onDisappear: (): void => { this.finishDocScan([], this.docScanGeneration); }
    })
    ExtensionConversationHostOverlay({ state: this.extensionConversation, model: this.detailModel, look: this.look })
    MarkdownRenderHost()
    Wave40SheetHost({
      model: this.model,
      look: this.look,
      homeTerminalOpen: this.homeTerminalSheetOpen,
      homeTerminalMachineId: this.homeTerminalMachineId,
      agentShareOwner: this.detailModel, agentShareOpen: this.agentSharingSheetOpen,
      agentShareRow: this.agentSharingRow,
      webPublishOpen: this.webPublishSheetOpen,
      speechSetupOpen: this.speechSetupSheetOpen,
      isWide: this.wide(),
      onCloseHomeTerminal: () => { this.homeTerminalSheetOpen = false; },
      onCloseAgentShare: () => { this.agentSharingSheetOpen = false; },
      onCloseWebPublish: () => { this.webPublishSheetOpen = false; },
      onCloseSpeechSetup: () => { this.speechSetupSheetOpen = false; },
      onOpenSession: (row: ResourceRow) => { this.openPickedChat(row); },
      onOpenAllTerminals: (machine?: ResourceRow) => { this.openTerminalsFor(machine); },
      onOpenLink: (address: string) => { this.openReader(address); },
      onOpenAgentById: (machineId: string, sessionId: string) => { this.routeOverview('session', machineId, sessionId); }
    })
    ShellOverlayHost({
      model: this.model,
      look: this.look,
      environment: this.environment,
      clipboardOffer: this.clipboardOffer,
      messageLift: this.messageLift,
      deviceState: this.deviceState,
      urgentCalls: this.urgentCalls,
      isWide: this.wide(),
      supportsInspector: this.activeFoldLayout.supportsInspector,
      compactNavInset: this.compactNavigationInset(),
      toastBottomOffset: this.toastBottomOffset(),
      viewingActiveVoiceChat: this.isViewingActiveVoiceChat(),
      shortcutHudOpen: this.shortcutHudOpen,
      hideHubCompatBanner: !!this.fullscreenComputer || (this.model.hubCompat === 'hubTooOld' && this.shownName === 'settings' && this.settingsPage === 'hub_update'),
      onClipboardSend: () => { void this.handleClipboardOfferSend(); },
      onClipboardInsert: () => { void this.handleClipboardOfferInsert(); },
      onRestorePip: (row: ResourceRow) => {
        this.openComputer(row, false, computerScreenPip.dockedFromSession());
      },
      onReturnVoice: () => this.returnToActiveVoiceChat(),
      onReturnWeeklyReview: (reviewId: string, callId: string) => {
        this.openWeeklyReviewSheet(reviewId, callId, false);
      },
      onCloseShortcutHud: () => { this.shortcutHudOpen = false; },
      onOpenHubUpdate: () => { this.openSettings('hub_update'); }
    })
    }.width('100%').height('100%').backgroundColor(Colors.canvas)
      .background(this.compactInsetSurface(), { ignoresLayoutSafeAreaEdges: this.compactInsetEdges() })
      .onKeyEvent((event: KeyEvent) => this.handleFoldKeyEvent(event))
      .bindSheet($$this.readerShown, this.readerContent(), { title: { title: this.readerTitle }, height: Tokens.readerFull, width: Tokens.readerFull, preferType: SheetType.BOTTOM,
        detents: [Tokens.readerFull, Tokens.readerPartial], enableOutsideInteractive: true, showClose: true })
  }
}
