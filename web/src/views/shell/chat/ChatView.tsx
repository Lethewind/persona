// One conversation: an agent in herdr on one of your computers, or a Persona assistant conversation.
import { lazy, lazyPart } from "../../LazyPart";
import { countUse, withUse, wrapUseItem } from "../../../lib/ui-placement-activation";
import { tagGroupCapsuleStyle } from "../../../lib/extension-ui-colors";
import { useHeaderConversationGroups } from "../../chat/use-header-conversation-groups";
import { useAssistantIdentity } from "../../../lib/assistant-identity";
import { useRpgRoleIcons, type RpgRole } from "../../../ui/RpgRoleIcon";
import { useAssistantTitle, useManagerOffline } from "../../manager-hooks";
import { SessionDetailNotice } from "../../../ui/SessionDetailNotice";
import { defaultManager, sameManager, LinkManager, MANAGER_HEADER, shownManager, useShownManager } from "../../../lib/manager-choice";
import { ReviewSourceContext } from "../../../ui/review-source-context";
import { supervisorHeld, userCards } from "../../../lib/supervisor-held";
import { taskInConversation } from "../../../lib/task-cards";
import { byTime, isMeaningfulTime } from "../../../lib/times";
import { decisionLaterKey } from "../../../lib/assistant-entries";
import { lazy as reactLazy, memo, Suspense, useCallback, useContext, useEffect, useEffectEvent, useId, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ComponentProps, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import { api, ApiError, credentialOwner, errorText, isEdgeAuthError, sessionPath } from "../../../lib/api";
import type { TextAnchor } from "../../../lib/comments";
import { useAgentRows } from "../../../lib/agents";
import { onDemand } from "../../../lib/on-demand";
import { attentionReason, copyableSessionId, externalLink, failureReason, resumeCommand, sessionCan, sessionCanRename, sessionDisplayTab, sessionHasRenameTitle, sessionMenuActions, sourceSubtitle, sessionTitle, sessionTitleDetail, shortPath, activityOf, stateOf, tabLabel, uuid, viewOf, when } from "../../../lib/format";
import { useHerdrTabName } from "../../../lib/agents-display";
import { canAutoRename, startAutoRename, useAgentNaming } from "../../../lib/agent-naming";
import { conversationPage } from "../../../lib/conversation-page";
import type { FormerMainMenuState } from "../../chat/FormerMainMenuLoader";
import { navigate, subscribeRoute, syncRouteAfterReplace, type SessionView } from "../../../lib/router";
import { canResumeOnSend, canShowTerminal, otherView, resumeMessageBody, terminalResume, terminalWaits, useSessionView, viewOnlyRow as isViewOnlyRow } from "../../../lib/session-view";
import { invalidateOverviewPanel } from "../../../lib/use-shortcuts";
import { escapeHint, runShortcut, useEscapeMode } from "../../../lib/shortcuts";
import { useEscapeInterrupt } from "../../../lib/escape-interrupt";
import { openLink } from "../../../lib/links";
import { closePanel, directoryPanelKey, getPanel, openPanel, panelOwner, preloadSidePanel, togglePanel, usePanel, useReportSessionLoading, useSidePanelHeader, type Panel } from "../../../lib/panel";
import { usePhoneNavMode } from "../../../lib/phone-nav";
import { backgroundPanelOf, hasBackgroundWork, isWorkflowsCommand, latestWorkflowRun, openBackgroundPanel, provideBackgroundChat, toggleBackgroundPanel, WORKFLOWS_COMMAND } from "../../../lib/background-panel";
import { executionMachineId, isSwitchedMachine, machineWithHub } from "../../../lib/mesh";
import { sidebarRail, sidebarShown, useLayout } from "../../../lib/layout";
import { hasModes, isMuted, listedModesOf, nativeCodexModes } from "../../../lib/session-actions";
import { detectAutoClassifierFailure } from "../../../lib/auto-classifier-failure";
import { canMarkAgentSeen } from "../../../lib/seen-outbox";
import { isPinned } from "../../../lib/pins";
import { acknowledgeLaunch } from "../../../lib/new-agent-open";
import { isCompleteSessionRow } from "../../../lib/complete-session-rows";
import { useRuntimeSession } from "../../../lib/runtime-session";
import { isBackgroundSupervisor, isBackgroundSupervisorInteraction } from "../../../lib/background-supervisor";
import { askerSilenced, isPassedUpCard, mainChatCards } from "../../../lib/main-chat-cards";
import { channelChoice } from "../../../lib/labs-catalog";
import { canInterruptAgentRow, getSession, getState, hubHas, listenSession, markRead, refresh, refreshAssistant, refreshTodos, taskSessionLookup, upsertSession, useStore, viewSession } from "../../../lib/store";
import type { ChatRecoveryScope, EchoInput } from "../../chat/transcript-catch-up";
import { useStoreRows } from "../../../lib/store-rows";
import { usePublicUIPlacements, usePublicUIPlacementsReadOnly } from "../../../lib/ui-placements-client";
import { LINK_ROUTING_CHOOSE_MACHINE, projectLinkRouting } from "../../../views/link/link-routing-placements";
import { closeLinkRoutingRequest } from "../../../lib/link-routing-picker-state";

const LinkRoutingOverlayHost = lazyOverlay<{
  "data-ui-placement"?: string;
  formFactor?: "compact" | "regular";
  onClose: () => void;
}>(() => import("../../../views/link/LinkRoutingPickerOverlay").then((m) => m.LinkRoutingPickerHost));

// Same local component name as the slots.json binding; the thin wrapper gives the host guard a live local
// composition node while the mount site below keeps the placement attribute and projection gate.
function LinkRoutingPickerHost({
  formFactor,
}: {
  "data-ui-placement"?: string;
  formFactor: "compact" | "regular";
}) {
  const placements = usePublicUIPlacements();
  const projection = useMemo(() => projectLinkRouting(placements, formFactor), [placements, formFactor]);
  return (
    projection.showChooseMachine && (
      <Suspense fallback={null}>
        <LinkRoutingOverlayHost
          data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
          formFactor={formFactor}
          onClose={closeLinkRoutingRequest}
        />
      </Suspense>
    )
  );
}
import { resolvedRegionsOf } from "../../../lib/ui-placements-resolve";
import type { TimelineReadPolicy } from "../../../lib/timeline-policy";
import { useCodexThread, waitsForFirstMessage } from "../../../lib/codex-waiting";
import { useManualRead } from "../../../lib/manual-read";
import { foldRows } from "../../../lib/folded-rows";
import { PREVIEW_FEATURE } from "../../../lib/preview-link";
import { buildSessionTaskIndex, loopCadence, loopNext, stableSubagents, subagentCall, subagentCardKey, subagentTitle, terminalCalls, type TaskIndex } from "../../../lib/tasks";
import { runStep, sameStep, turnDone, type RunStep } from "../../../lib/run-step";
import { stabilizeLines, stableValue } from "../../../lib/stable-lines";
import { spawnedChild, workLineStyle } from "../../../lib/work-groups";
import { echoed, taggedSeen, type Sent } from "../../../lib/echo";
import { AGENT_MESSAGE_HOLD_FEATURE, assertDelivered, isKept, keptBubble, showKept, shownUndelivered, type KeptReply } from "../../../lib/undelivered";
import { useBotChatShut } from "../../../lib/bot-shut";
import type { EphemeralChat } from "../../../lib/ephemeral-chat";
import { acceptOutgoing, canRecoverEdgeAuthToDraft, checkOutbox, claimedLines, degradePendingToUnconfirmed, discardOutbox, FAILED_RETENTION_MS, forgetOutgoing, inSendOrder, isFastSettleCommand, keepFailed, keepInChat, keepOutgoing, mergePlacedFailures, noteWritten, outboxEntry, outboxKey, outboxSent, outboxWentIn, outboxWhileLoading, placeFailed, placeUndelivered, pruneOutboxBefore, registerOutboxRecheck, relayNotice, releaseQueuedOutbox, restoreOutbox, retryCompactionWaiters, retryOutbox, SENT_GRACE_MS, settleOutbox, standsInChat, takeFromChat, type DeliveryReply } from "../../../lib/outbox";
import { useSessionLiveRetry } from "../../../lib/live";
import { effectiveRequestedModel } from "../../../lib/model-change";
import { apiOp } from "../../../lib/ops";
import { beginMessageSend, markMessageQueued, messageFeedback, messageOpen, messageWentIn, observeMessageItems, resumeMessageHandoff, settleMessageEcho, settleMessageWithdrawn, useMessageFeedback, useMessageFeedbackDelivered, useMessageFeedbackFlightId } from "../../../lib/message-send";
import { claimRestore, noteOwnSend, ownSend, withdrawnOwnSend } from "../../../lib/own-sends";
import { conversationKey, pickedLauncher, pickedModel, usePickedLauncher, usePickedModel } from "../../../lib/assistant-chat";
import { splitSkillDraft } from "../../../lib/skill-mentions";
import { openAsk, unlinkAgentFromTodo, waitsForOwner } from "../../../lib/todos";
import { recoverUnsentDraft, sendDraft, type CommentImagePicker } from "../../../lib/drafts";
import { isComposerDraftRecovery, markEdgeAuthRejected } from "../../../lib/composer-outgoing";
import { backgroundSource, projectChatLines, emptyResponseKey, exchangeSteps, exhaustedEmptyOwnerIds, freshWords, isSaidOnDivider, isUserInput, openRecap, parseUserText, retryEmptyAllowed, savedReply, segments, trailingTurnError, unconfirmedEmptyResponses, withoutEmptyResponses, withoutTrailingEmptyResponse, withSessionTurnError, type ChatLine, type UserMessage } from "../../../lib/turns";
import { collectBlockedReviewIds } from "../../../lib/internal-card-review";
import { foldsBackgroundRounds, relayNeedsAttention } from "../../../lib/background-fold";
import { foregroundToolPending, foregroundTurnOf } from "../../../lib/turns";
import type { ActivePendingSignals } from "../../../lib/main-chat-fold";
import type { BackgroundTask, BranchRef, Interaction, Item, Session, Subagent, UndeliveredMessage } from "../../../lib/types";
import { REVIEW_FEATURE, SESSION_REVIEW_FEATURE } from "../../../lib/types";
import { orcaChatRenamesSpace } from "../../../lib/host-abilities";
import { homeSession, spaceLabel } from "../../../lib/space-name";
import { REPIN_AT_BOTTOM, anchoredScroll, followsAgain, isScrollbarPress, jumpLabel, leavesOnKey, leavesOnScrollbarDrag, leavesOnTouch, leavesOnWheel, followsAfterUnfold, TOUCH_INTENT, UNFOLD_PAUSE, type ScrollAnchor } from "../../../lib/disclosure";
import {
  EARLIER_REACH,
  canAutoLoadEarlier,
  canPinEndInLayout,
  clearAtQuery,
  createScrollWriterState,
  decideToEndStrategy,
  SHORT_HOP_GLIDE_MAX_MS,
  SHORT_HOP_OFFSET_MAX_PX,
  writeScrollTop,
  type ScrollMode,
} from "../../../lib/chat-scroll-fsm";
import { Button, copyText, cx, Dialog, IconButton, Loading, Menu, toast, useMenu, useNow, type MenuItem } from "../../../ui/atoms";
import { BackgroundStallHint } from "../../../ui/BackgroundStallHint";
import { Icon } from "../../../ui/icons";
import { subscribe as subscribeLook } from "../../../ui/look";
import { warmMarkdown } from "../../../ui/MarkdownOnDemand";
import { CodeTerminal } from "../../../ui/code-terminal";
import { chatAgents, chatTasks, chatTodoClosed, workspaceSubjectOf } from "../../../lib/workspace-chat";
import { useDirectionOutlineLab, useWorkspaceLab, workspaceLab } from "../../../lib/labs";
import { locateInSidebar, sidebarLocateTarget, type SidebarLocateTarget } from "../../../lib/sidebar-api";
import { HOME_FEATURE } from "../../../lib/shell-entry";
const ArchivedNotice = lazy(() => import("../../../ui/ArchivedNotice"));
const TakeoverAction = lazy(() => import("../../chat/TakeoverAction"));
const ClosedTaskNotice = lazy(() => import("../../chat/ClosedTaskNotice"));
// Put in terminal on a reply's shell code blocks (ui/code-terminal.ts): its own chunk, loaded once one is drawn
const PutInTerminal = lazy(() => import("../../chat/PutInTerminal").then((m) => m.PutInTerminal));
// The first page refused while the chat's computer is updated (#35788): off the first screen, words and all. The
// load-error notice and hint show it in their place, so they keep their conditions and Retry.
const ItemsUpdatingNotice = lazy(() => import("../../chat/ItemsUpdatingNotice"));
// The policy module stays lazy (its projection is not first-screen code); once loaded, later mounts and session
// switches compute their initial read policy during render instead of after an effect changed the fold key.
let timelineReadPolicyCache: typeof import("../../../lib/timeline-policy").timelineReadPolicy | undefined;
const EMPTY_FOLD_CLASSES: ReadonlySet<string> = new Set();
import { scrollBehavior } from "../../../ui/stream/motion";
import { segmentChanges, shiftAbove, type SizeChange } from "../../chat/offscreen";
import { workHeadCover } from "../../chat/work-head";
import type { GlideOptions } from "../../chat/glide";
import { AGENT_COMMANDS, Composer, StopButton, type Outgoing } from "./Composer";
import { CollapsibleComposer } from "./CollapsibleComposer";
import { agentCommands, canClearTerminalSession, canRequestTerminalClear, canUseGoalCommand } from "../../../lib/composer-commands";
import { goalCommand } from "../../../lib/goal-command";
import { compactResendKind } from "../../../lib/api-errors";
import { canStartFreshSession, ASSISTANT_SEGMENTS_FEATURE, COMPACT_FEATURE } from "../../../lib/compaction";
import { canResendFailedTurn, compactResendSupport, failedTurnHasCompletedWork, failedTurnToResend, resolveFailedTurnPayload, type OutgoingPayload } from "../../../lib/compact-resend";
import { CLEAR_MAIN_FEATURE, clearMainContext, isClearCommand, mainCommands } from "../../../lib/main-clear";
import { splitTurnAsks } from "../../../lib/turn-asks";
import { focusedCardKey, focusedFirst } from "../../../lib/card-focus";
import { COMPOSER_INPUT, focusComposerInput, isComposerTypingKey, lostWith } from "../../../lib/dock-focus";
import { showsFailureNote } from "../../chat/failure-note-state";
import { LazyCloseoutCard } from "../../chat/closeout-chunks";
import { shownCloseout } from "../../../lib/closeout";
import { AWAIT_MS, awaitingTurn, cardLine, dockMaxHeight, isTaskNoticeStep, pickupStateForWait, RETRY_IDLE_GRACE_MS, turnStart } from "../../chat/dock";
const ChatEmptyState = lazyPart(() => import("../../chat/ChatEmptyState").then((m) => m.ChatEmptyState));
import { messageStream, preloadInteractiveCards } from "./MessageStream";
import { FoldRow } from "../../chat/FoldRow";
import { ChatHeaderActions, ChatHeaderContribution, type HeaderContribution } from "./ChatHeaderActions";
import { useConversationPanel } from "../../chat/conversation-panel";
import {
  CONVERSATION_ARCHIVE,
  CONVERSATION_ASK_ON_SIDE,
  CONVERSATION_BACKGROUND_ACTIVITY,
  CONVERSATION_BOT_CHATS,
  CONVERSATION_CHAT_WIDTH,
  CONVERSATION_DIRECTION_HANDOFF,
  CONVERSATION_REWIND_LIST,
  CONVERSATION_CLEAR,
  CONVERSATION_COMPACT,
  CONVERSATION_NEW_SEGMENT,
  CONVERSATION_COPY_SESSION_ID,
  CONVERSATION_DELETE,
  CONVERSATION_EXPORT,
  CONVERSATION_FILES,
  CONVERSATION_FIND,
  CONVERSATION_GIT,
  CONVERSATION_EXTENSION_PANELS,
  CONVERSATION_GROUP,
  CONVERSATION_KNOWLEDGE,
  CONVERSATION_LOCATE_IN_SIDEBAR,
  CONVERSATION_MOVE_DIRECTION,
  CONVERSATION_MUTE,
  CONVERSATION_NEW_CHAT,
  CONVERSATION_NEW_MAIN,
  CONVERSATION_PIN,
  CONVERSATION_REVIEW_CHANGES,
  CONVERSATION_RENAME,
  CONVERSATION_AUTO_RENAME,
  CONVERSATION_SESSION_OVERVIEW,
  CONVERSATION_SHARE,
  CONVERSATION_TASKS,
  CONVERSATION_TERMINAL,
  bundledFixedHeader,
  chatWidthControl,
  projectConversationHeaderPlacements,
  resolveConversationHeaderPlacements,
  type ChatHeaderOfferedAction,
  type ChatHeaderPlacement,
} from "../../chat/conversation-header-placements";
import { headerOverflowPlacementIDForKey, isPanelMenuItem } from "../../chat/fixed-chat-placements";
import { CONVERSATION_QUESTION_OUTLINE, projectConversationChrome } from "../../chat/conversation-chrome-placements";
import { ComposerBottomActionSlot, ComposerLayout, ComposerStatus } from "./composer-layout/host";
import { resolveComposerLayout } from "../../chat/composer-layout/resolve";
import { HEADER_SLOT, HEADER_SLOT_END, HEADER_SLOT_START } from "../../chat/header";
import { AgentModelPill, AssistantModelPill, useAssistantTurnFix } from "../../chat/ModelPill";
import { mainDefault, modelList, replyAliases, sessionModelHost, subscribeModelLists, switchRefused } from "../../../lib/session-models";
import { NARROW, PHONE, SHORT, useFinePointer, useMedia } from "../../../lib/viewport";
import { Answer, UserBubble } from "../../chat/SegmentView";
import { SessionAwaitingProvider } from "../../chat/WorkGroup";
import { LatestMessageTime } from "../../chat/latest-message-time";
import { scrollsAFold } from "../../chat/fold-scroll";
import type { CommentMarks as CommentMarksComponent } from "../../chat/CommentMarks";
import { isWorker, recordTeam, shownWorker, teamPanelOf, teamWorkers, useTeamReveal, workerCount } from "../../../lib/team";
import { hubSides, isSide, sidesAmong, SESSIONS_SIDE_FOLD_FEATURE } from "../../../lib/side-fold";
import { doneSideAsk, shownSide, showSide, sidesPanelOf, toggleSides, useSideAsk } from "../../../lib/side-panel";
import { ASSISTANT_ASIDE_FEATURE, askOnTheSide, btwQuestion, canAskOnTheSide, canAskOnTheSideWithImages, isAside, openSideQuestion, restoreSideDraft } from "../../../lib/side-chat";
import { statusWords } from "../../chat/running-status-words";
import { TurnStatusCapsule } from "../../chat/TurnStatusCapsule";
import { useAssistantTokenSpeed } from "../../../lib/assistant-token-speed";
import { latestPlan, usePlanClosed, usePlanOutOfView, withSessionPlan } from "../../chat/latest-plan";
import { ApprovalHostChat, ChatContext, collaborationRolesEnabled, LiveClockContext, type ChatContextValue } from "../../chat/chat-context";
import { addFreshWords, resetFreshWords } from "../../chat/fresh-words";
import { activeBackgroundCommands, backgroundCount, backgroundLine, backgroundWaitLine, heldBackgroundCommands, workflowAgentFor, workflowCalls, workflowCallsKey } from "../../../lib/workflow-reads";
import { backgroundTurn, waitingOnSubagents } from "../../../lib/background-work";
import { doneOverviewSubagentsAsk, doneSubagentLink, doneSubagentPanelAsk, splitSubagentLink, useOverviewSubagentsAsk, useSubagentLink, useSubagentPanelAsk } from "../../../lib/subagent-link";
import { childCall, childCardKey, childOfCall, childPlaces, childRefOfCall, exchangeStarts, placeChildren, type ChildPlace } from "../../../lib/child-cards";
import { useChildRow, useChildSessions } from "../../../lib/use-child-sessions";
import { openExpanded } from "../../chat/expanded";
import { containsInput } from "../../../lib/user-input-entry";
import type { IndexedJump } from "../../chat/ChatNavRail";
import { useChatScrollbar } from "../../chat/useChatScrollbar";
import { ChatLineView, closedRecap, closeRecap, dismissedError, dismissError, ErrorBanner, errorKey, OpenRecapLine, RefusalUpdatesPausedLine } from "../../chat/Lines";
import { CollapsedComposerModel, ItemsLoadErrorHint, ItemsLoadErrorNotice } from "../../after-paint";
import { DeliveryStatusRow } from "../../chat/DeliveryStatusRow";
import { useTranscript } from "../../chat/useTranscript";
import type { FindCarried } from "../../chat/carry-over";
import { DIRECTION_CLEAR_FEATURE, useDirectionClear } from "../../chat/useDirectionClear";
import { useTranscriptWindow } from "../../chat/useTranscriptWindow";
import type { MessageView } from "../../chat/land-message";
import { applyConversationClear, publishTranscript, unpublishTranscript } from "../../chat/transcript-share";
import { useEarlierStretches } from "../../chat/useEarlierStretches";
import { dayRowKey, withDayDividers } from "../../chat/day-dividers";
import type { AutoFreshSection } from "../../chat/AutoFreshSegmentNotice";
import type { ChatRowWithModes, ModeChanges } from "../../chat/mode-changes";
import { DeleteSessionDialog, preloadSessionDialogs, RenameDialog, RenameSpaceDialog, SessionInfoDialog, SideChatDialog, useTitleEditor } from "../../chat/SessionDialogs";
import { PermissionPicker, usePlanMode } from "../../chat/PermissionPicker";
import { sessionLauncher, stoppedClaudeModes } from "../../../lib/model-switch";
import { permissionsCommand } from "../../../lib/permissions-command";
import { agentMenuLayout, isSpatialUi, openAgentSpatial as launchAgentSpatial } from "../../AgentMenus";
import { ChatSidebarButton } from "../../ShellSwitch";
import { archiveOffers, archivedNow, offerSessionDelete, useArchived } from "../../../lib/agent-archive-state";
import { isUltracodeQueued, lostShown, ultracodeQueueDone } from "../../../lib/ultracode-reads";
import { ChatActionsContext, liveValue, registerChatActions, type ChatActions } from "../../chat/chat-actions";
import { preloadQueuePanel, QueueStrip } from "./QueueStrip";
import {
  agentQueuesFollowUp,
  canSteerFollowUp,
  followUpDeliveryMode,
  followUpSendPlan,
  isFollowUpSafetyGuarded,
  type FollowUpDeliveryMode,
  type FollowUpDeliveryOptions,
} from "../../chat/follow-up-delivery";
import type { QueueCandidate, QueueSnapshot } from "../../chat/queue-entries";
import type { KeptWork } from "../../chat/UndeliveredBubbles";
import { echoedMessageIds as collectEchoedMessageIds, messagesInQueue } from "../../chat/queue-dedupe";
import { conversationDeleted } from "../../../lib/conversation-deleted";
import { acceptQueuedIds, isAuthoritativeQueueSnapshot, isQueueSurfaceVisible, ownQueuedSlice, partitionPendingForRender, partitionRestoredQueued, promoteDequeuedToHandoff, QUEUE_RESTORE_RETRY_MS, removeWithdrawnQueuedIds, resetQueueRestoreWait, setQueuedRemoving, syncQueueRestoreWait, withWaitingInputs, type QueueRestoreWaitState } from "../../chat/queue-handoff";
import type { LoadOutcome } from "../../chat/ChatSearch";
import { forgetReveals, undoReveals, useRevealTarget } from "../../chat/search-reveal";
import type { VirtualRowSizeChange } from "../../chat/virtual/VirtualTranscriptRows";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "../../chat/virtual/types";
import { useWidthBucket } from "../../chat/virtual/useWidthBucket";
import { useFlowRowHeights } from "../../chat/virtual/use-flow-row-heights";
import { useRowSwap, type RowSwap } from "../../chat/virtual/row-swap";
import { rowLoading } from "../../../ui/row-loading";
import { anchorContentTop, chatLineRow, captureSemanticAnchor, restoreSemanticAnchor, type SemanticAnchor } from "../../chat/virtual/anchors";
import { openForward, peekJump, takeJump, type ForwardChat, type ForwardPick } from "../../../lib/forward-state";
import { pickParts } from "../../chat/picking-parts";
import type { MessagePick } from "../../../lib/message-pick";
import { lineItemIds, lineOfItem, loadEarlierForSearch, untilStill, type ChatSearchHit } from "../../../lib/chat-search";
import { chatFiles } from "../../../lib/mentions";
import { canRepresentQueued, dedupeQueuedOutbox, matchesInboxHandoff, OutboxBubbles } from "../../chat/OutboxBubbles";
import { useCancelledSends, type AcceptedSend } from "../../chat/use-cancelled-sends";
import { MainRuntimeSlot, PersistentAssistantStatus } from "../../assistant/MainRuntimeSlot";
import { AssistantFace, CompactionStrip, useAssistantMenu } from "../../assistant/AssistantChat";
import { PageBoundary } from "../../PageBoundary";
import { ViewLayer } from "../../session/ViewLayer";
import { conversationTitle } from "../../assistant/conversations";
import { useDirectionName } from "../../../lib/direction-names";
import { canPinConversation, isConversationPinned } from "../../../lib/assistant-conversation-pins";
import { canHandoffDirection } from "../../../lib/direction-handoff-gate";
import { CHAT_PLACE_BOTTOM_GAP, chatPlaceIn, dropChatPlace, firstLineInView, handoffFrom, openTask, type HandoffFrom } from "../../../lib/handoff";
import { mainChatReturnPosition } from "../../../lib/main-chat-return";
import { externalOpening, openerOf } from "../../../lib/conversation-origin-reads";
import { usePersona } from "../../assistant/Persona";
import { agentLabel } from "../../../lib/mentions";
import { ChatStageContext, ChatTail, useChatBar, useComposerAction } from "../../../core/ChatSlots";
import { moduleOn, standaloneOn, useModuleStates, type ChatPageProps } from "../../../core/module-host";
import { SCREEN_PAGE, showsScreen } from "../../../lib/screen-offer";
import { ChatOnlyNote, FailureCard, ReadinessCard, useReadinessGate, type ReadinessGate } from "../../assistant/Readiness";
import { codedFailure, knownAction, refreshReadiness, type CodedFailure } from "../../../lib/readiness";
import { FALLBACK_UNAVAILABLE, recoveryExhausted } from "../../../lib/model-fallback";
import { BASE } from "../../../lib/base";
import { usageLimitLabel } from "../../../lib/usage-limit";
import { usePlainMainChat } from "../../../lib/looks";
import { plainChatLines, plainFeed } from "../../../lib/plain-chat";
import { applyFeedBranchRewind, clearFeedBranchRewind, clearFeedSettledFallback, displayLines, feedCardBranchRewindVerdict, feedClearFence, feedClearFloorAt, feedClearFloorAtNs, feedItemDrawn, lockedByBody, getFeedState, hasRestartNotice, loadedFrom, loadBeforeClearFeed, loadFeed, loadToday, onFeedClearFloor, preloadRoutedAnswer, reconcileFeedBranchRewind, retainFeedConversation, routeTodoId, sendRouted, setFeedClearBoundary, setRoute, startOfDay, useEarlierFeed, useFeed, useFeedClearFloorSeq, type DisplayLine, type FeedBranchRewind, type FeedItem } from "../../../lib/feed";
import { u7ClearFloorInclusive, u7WebItemCausalSeq } from "../../../lib/chat-timeline-u7";
import { useBackgroundActivityFolded, useMessageDisplayMode } from "./message-display-mode";
import { useSessionFullLog } from "./use-session-full-log";
import { splitBackgroundActivity } from "../../../lib/quiet-activity";
import { CardConversation } from "../../../ui/AssistantCard";
import { CardReplyPlaces, cardReplyPlaces } from "../../../lib/card-reply-place";
import { sessionMarkName } from "../../../ui/AgentMark";
import { avatarParts, CodingAgentAvatar } from "../../../ui/CodingAgentAvatar";
import { sessionAgentName } from "../../../lib/agent-kind";
import { AssistantActionBar, DayLine, FeedLineView, QuickResultCard, RouteChip } from "../../assistant/Tasks";
import type { DecisionScroll } from "../../assistant/decision-scroll";
import { groupAssistantLines, HandoffFeedRun, HandoffGroupStateContext, InboxForwardFeedRun } from "../../assistant/Handoff";
import { decisionKey, taskDecisionCards, type DecisionCard } from "../../../lib/decision-pager";
import { isConversationReplyCard } from "../../../lib/conversation-reply-card";
import { currentLanguage, t } from "../../../i18n";
import { lazyDialog, lazyOverlay, OverlayBoundary } from "../../LazyOverlay";
import type { ReviewDraftInput } from "../../../sharing/ReviewShareDialog";
import { AssistantUpdateSlot } from "../../chat/AssistantUpdateSlot";
import { SwarmBoardSlot, SwarmHeaderOwnerContext } from "../../chat/SwarmBoardSlot";
import { ConversationFrame } from "./ConversationFrame";
const BackgroundFoldGroup = lazy(() => import("../../chat/BackgroundFoldGroup").then((m) => m.BackgroundFoldGroup));
import { PinnedAnchorSlot } from "../../chat/PinnedAnchorSlot";
import type { ReturnPosition } from "../../chat/PinnedAnchorBar";
import { registerPinJumper, savedInputTarget, useMessagePins, type MessagePin, type PinJumpTarget } from "../../../lib/message-pin-store";
const PinnedSidePanelAction = lazy(() => import("../../chat/PinnedAnchorBar").then((m) => m.PinnedSidePanelAction));
import { askChoice } from "../../../lib/node-ask";
import type { RewindEditIntent, RewindEditSnapshot } from "../../chat/RewindEditController";

// The terminal view (TerminalPanel and its stream / cell parsing) loads on demand: most visits only read the chat, so it
// stays out of the main chunk. A page that can switch to it fetches it in the background (loadTerminal below), so the
// first switch does not slide in an empty layer.
const loadTerminal = () => import("../../session/TerminalPanel");
// Sharing settings load on their first open, outside the first screen (docs/web/web.md "First screen").
const renderSimplifiedFeedLine = (item: FeedItem) => <FeedLineView item={item} simplified />;
const ChatSearch = lazyDialog(() => import("../../chat/ChatSearch").then((m) => m.ChatSearch));
const DecisionSourceDialog = lazyDialog(() => import("../../chat/DecisionSourceDialog").then((m) => m.DecisionSourceDialog));
const LinkTodoDialog = lazyDialog(() => import("../../LinkTodoDialog").then((m) => m.LinkTodoDialog));
const ConversationGroupDialog = lazyOverlay(() => import("../../ConversationGroupEditor").then((m) => m.default));
const BotChatsDialog = lazyDialog(() => import("../../../pages/bots/BotDialog").then((m) => m.BotChatsDialog));
const DirectionHandoffDialog = lazyDialog(() => import("../../assistant/DirectionHandoffDialog").then((m) => m.DirectionHandoffDialog));
const SharingDialog = lazyOverlay(() => import("../../../sharing/SharingDialog").then((m) => m.default));
const ReviewShareDialog = lazyOverlay(() => import("../../../sharing/ReviewShareDialog").then((m) => m.default));
const TerminalPanel = reactLazy(() => loadTerminal().then((m) => ({ default: m.TerminalPanel })));
const GoalBar = lazy(() => import("../../chat/GoalBar").then((m) => m.GoalBar));
const SessionOverview = reactLazy(() => import("../../chat/SessionOverview").then((m) => ({ default: m.SessionOverview })));
// Full pages opened from a conversation's hand-off card or belonging to an Inbox item load their way-back strip on demand.
const AgentStatusLine = lazy(() => import("./AgentStatusLine").then((m) => m.AgentStatusLine));
const HandoffBack = lazy(() => import("../../chat/HandoffBack").then((m) => m.HandoffBack));
const botHeader = onDemand(() => import("../../chat/BotHeader"));
const InboxBack = lazy(() => import("../../chat/InboxBack").then((m) => m.InboxBack));
// the plan's pill and its flyout load once a plan wants it shown, off the first screen
const PlanPill = lazy(() => import("../../chat/PlanCard").then((m) => m.PlanPill));
// "Wrap up: <item>" over the main conversation's composer (#5932): with the hand-off card's chunk, not the first screen's
const TaskDecision = lazy(() => import("../../assistant/TaskDecision"));
// a chat that is nowhere (a stale or mistyped link): rare, so its notice and words are a chunk of their own
const LazyNotFoundNotice = lazy(() => import("../../chat/NotFoundNotice").then((m) => m.NotFoundNotice));
const SessionChangeStatus = lazy(() => import("../../chat/SessionChangeStatus").then((m) => m.SessionChangeStatus));
// The direction question outline (#38708): placed in Interface layout (core/conversation.question-outline, hidden by
// default) and with its Labs switch on, pinned above a direction's (or the main) conversation; closed, or empty until
// the owner opens it, a slim bar reopens it. Otherwise this chunk is never loaded.
const PinnedOutline = lazy(() => import("../../../pages/direction-outline/PinnedOutline"));
const QueueAcceptance = lazyPart(() => import("../../chat/queue-entries").then((m) => m.QueueAcceptance));
const ContextRestartNotice = lazyPart(() => import("./ContextRestartNotice").then((m) => m.ContextRestartNotice));
const AutoFreshSegmentNotice = lazyPart(() => import("../../chat/AutoFreshSegmentNotice").then((m) => m.AutoFreshSegmentNotice));
const CommandWaitingNotice = lazyPart(() => import("../../chat/CommandWaitingNotice").then((m) => m.CommandWaitingNotice));
// a start stopped on its tab's shell question, answered from here (#10365): only then
const ShellQuestion = lazy(() => import("../../ShellQuestionCard"));
// only in a conversation that moved between Claude Code and Codex (#5054): its earlier sessions, read above the live one
const EarlierStretches = lazy(() => import("../../chat/EarlierStretches"));
const BotmuxComposerNotes = lazy(() => import("../../chat/BotmuxMessages").then((m) => m.BotmuxComposerNotes));
const CodexReadOnlyLine = lazy(() => import("../../chat/CodexReadOnlyLine").then((m) => m.CodexReadOnlyLine));
const ReadOnlyAgentLine = lazy(() => import("./ReadOnlyAgentLine"));
const RunningStatusBar = lazy(() => import("./RunningStatusBar").then((m) => m.RunningStatusBar));
const UltracodeLostNote = lazy(() => import("../../chat/UltracodeLostNote").then((m) => m.UltracodeLostNote));
const ChatNavRail = lazy(() => import("../../chat/ChatNavRail").then((m) => m.ChatNavRail));
const CommentMarks = reactLazy(() => import("../../chat/CommentMarks").then((m) => ({ default: m.CommentMarks })));
const TranscriptWindowPager = lazy(() => import("../../chat/TranscriptWindowPager"));
// Recovery cards are rare: their rendering and words load only when the session actually carries a fallback record.
const ModelFallbackCard = lazy(() => import("../../chat/ModelFallbackCard").then((m) => m.ModelFallbackCard));
const AgyQuotaNotice = lazy(() => import("../../chat/AgyQuotaNotice").then((m) => m.AgyQuotaNotice));
// A message the assistant keeps after it could not go in (#10194) is rare: its status line, Retry and Delete load only in
// a conversation that holds one (#10357). Until they are in it shows as the owner's bubble alone, so it never blinks out.
const SessionReviewMenuItem = lazyPart(() => import("../../chat/SessionReviewMenuItem").then((m) => m.SessionReviewMenuItem));
const TimelineHighlightsMenuItem = lazyPart(() => import("../../chat/TimelineHighlightsMenuItem").then((m) => m.default));
const FormerMainMenuLoader = lazyPart(() => import("../../chat/FormerMainMenuLoader").then((m) => m.FormerMainMenuLoader));
const UndeliveredBubble = lazyPart(() => import("../../chat/UndeliveredBubbles").then((m) => m.UndeliveredBubble));
const DeliveryBanner = lazyPart(() => import("../../chat/UndeliveredBubbles").then((m) => m.DeliveryBanner));
const AutoClassifierBanner = lazyPart(() => import("../../chat/AutoClassifierBanner").then((m) => m.AutoClassifierBanner));
const BackgroundActivity = lazyDialog(() => import("../../chat/BackgroundActivity").then((m) => m.default));
// In-place editing and read-only history branch viewer load lazily off the first screen (#18238).
const RewindEditController = lazy(() => import("../../chat/RewindEditController"), true);
// Candidate checkpoint fork bar loads lazily only while the workspace_checkpoint_rewind Labs switch is on.
const CheckpointForkBar = lazy(() => import("../../chat/CheckpointForkBar").then((m) => m.CheckpointForkBar));

// The bidirectional transcript virtualizer (and @tanstack/react-virtual) loads on demand once a conversation is long
// enough to window, so short chats and the first screen never fetch or parse it.
const VirtualTranscriptRows = lazy(() => import("../../chat/virtual/VirtualTranscriptRows").then((m) => m.VirtualTranscriptRows));
// Below this many transcript rows every row is drawn in flow; from here on the virtualizer mounts and unmounts rows
// by viewport (desktop and touch alike). The chunk is fetched the first time a transcript crosses this.
export const VIRTUAL_TRANSCRIPT_MIN_ROWS = 24;
/** How long after the reader's own wheel, touch or key a scroll still counts as the reader's (#36511). */
const READER_SCROLL_MS = 1_000;

/** Transcript rows in normal flex flow: short conversations, and the fallback shown for the frame the virtualizer chunk
 *  is loading. */
function TranscriptRowsFlow({ rows, scrollEl, preview, virtualRef, swap }: {
  rows: readonly VirtualTranscriptRow[];
  scrollEl: HTMLElement | null;
  preview: { heights: Map<string, number> };
  virtualRef: RefObject<VirtualTranscriptController | null>;
  swap: RowSwap;
}) {
  useRowSwap(scrollEl, swap);
  // Suspense can replace the preview without rendering ActiveChatView again.
  useFlowRowHeights(scrollEl, preview.heights, virtualRef);
  return (
    <>
      {rows.map((row) => (
        <div key={row.key} className="contents" data-line={row.lineId} data-flow-row={row.key}>
          {row.node}
        </div>
      ))}
    </>
  );
}

const NO_FEED: FeedItem[] = [];
const NO_DISPLAY_LINES: DisplayLine[] = [];
const NO_EXPAND_FOLD = async () => false;
const navTargetFailed = () => toast(t("chat-navrail.target_failed"), "error");
type GlideFn = typeof import("../../chat/glide").glide;
let cachedGlide: GlideFn | null = null;
let glideLoad: Promise<GlideFn> | null = null;
function preloadGlide(): Promise<GlideFn> {
  if (cachedGlide) return Promise.resolve(cachedGlide);
  return (glideLoad ??= import("../../chat/glide").then((m) => (cachedGlide = m.glide)));
}
function isScrollbarPointerEvent(sc: HTMLElement, e: PointerEvent): boolean {
  if (e.target !== sc) return false;
  const rect = sc.getBoundingClientRect();
  return isScrollbarPress({
    targetIsView: true,
    clientX: typeof e.clientX === "number" && rect.width > 0 ? e.clientX : undefined,
    rectLeft: rect.left,
    rectRight: rect.right,
    clientWidth: sc.clientWidth,
    offsetWidth: sc.offsetWidth,
    dir: typeof getComputedStyle === "function" ? getComputedStyle(sc).direction : undefined,
  });
}
// A worker's card as its own conversation shows it (#5180): without the fold that makes it "From worker" on its lead's page.
// One copy per card object, so a push that leaves the card alone leaves its copy alone too.
const ownCopies = new WeakMap<Interaction, Interaction>();
function asOwnCard(ix: Interaction): Interaction {
  let c = ownCopies.get(ix);
  if (!c) {
    c = { ...ix, folded_under: undefined, folded_under_machine_id: undefined, folded_as: undefined, folded_side: undefined };
    ownCopies.set(ix, c);
  }
  return c;
}
/** In this chat's own waiting cards (not the Assistant tray's): one of them, and its text fields (styles.css lets the
 *  dock grow for those while the keyboard is up). */
const OWN_CARD = "[data-chat-cards] [data-pending-card]";
const inOwnCard = (el: EventTarget | null) => el instanceof Element && Boolean(el.closest(OWN_CARD));
const isCardField = (el: EventTarget | null) => el instanceof Element && el.matches(`${OWN_CARD} :is(input, textarea)`);
/** How many earlier pages a link to a child loads looking for the exchange its card is in. */
const CHILD_LINK_PAGES = 10;
// no child sessions: no cards, and the exchanges are not walked for where they would go
const NO_PLACES = new Map<string, ChildPlace[]>();
// the assistant has no subagents: one array, so the chat context does not change with every render
const NO_SUBAGENTS: Subagent[] = [];
/** How long a jump waits for layout to settle, and how long a search hit stays lit (Android: 3 s). */
const GIVE_UP_MS = 2000;
const HIT_MS = 3000;
const nextFrame = () => new Promise<void>((r) => requestAnimationFrame(() => r()));

// An earlier A page in A → B → A does not change the live stretch. Read the rendered stretch
// rather than the raw session or the parent's last report, which can trail the child DOM.
function visibleHistoryFront(scroller: HTMLElement, live: number, hasStretches: boolean) {
  const oldest = hasStretches ? scroller.querySelector<HTMLElement>("[data-stretch-index]") : null;
  return {
    live,
    stretch: oldest ? Number(oldest.dataset.stretchIndex) : Infinity,
    stretchSeq: Number(oldest?.dataset.stretchFirst ?? Infinity),
  };
}

type ReadingPlace = { line: string; offset: number };
// Sidebar switches create fresh history entries. Keep only the line and offset in this tab, never a DOM anchor.
const directionPlaces = new Map<string, ReadingPlace & { floor?: number; lastId?: string }>();
type ReadingBlock = { element: HTMLElement; text: string; index: number; offset: number };
type ReadingAnchor = ReadingPlace & { session: string; contentTop: number; readingQuestion: boolean; block?: ReadingBlock };
const REPLY_BLOCK = "[data-answer] :is(p, li, h1, h2, h3, h4, h5, h6, pre, table)";

function currentReplyBlock(row: HTMLElement, block: ReadingBlock): HTMLElement | undefined {
  if (row.contains(block.element) && block.element.textContent?.startsWith(block.text) && block.element.getBoundingClientRect().height) {
    return block.element;
  }
  // Lazy rendering can replace a block. Match its words, using the previous position to disambiguate repeated text.
  const blocks = [...row.querySelectorAll<HTMLElement>(REPLY_BLOCK)];
  const matches = (element: HTMLElement | undefined) =>
    element?.tagName === block.element.tagName && element.textContent === block.text && element.getBoundingClientRect().height > 0;
  return matches(blocks[block.index]) ? blocks[block.index] : blocks.find(matches);
}

function readerScrollDelta(view: HTMLElement, lastTop: number, height: number): number {
  const top = view.scrollTop;
  const delta = top - lastTop;
  // Chromium clamps the position when the scroll range shrinks under it.
  return delta < 0 && top >= Math.max(0, height - view.clientHeight) ? 0 : delta;
}

function withChatRecovery(scope: ChatRecoveryScope, run: (recovery: NonNullable<ChatRecoveryScope["recovery"]>) => void) {
  void import("../../chat/transcript-catch-up").then(({ chatRecovery }) => {
    const recovery = chatRecovery(scope);
    if (recovery) run(recovery);
  }).catch(() => {});
}

function noteRecoveryWithdrawal(scope: ChatRecoveryScope, ids: Iterable<string>) {
  const removed = scope.removed ??= new Set<string>();
  for (const id of ids) removed.add(id.trim().toLowerCase());
  scope.recovery?.withdraw();
}

interface Pending extends QueueCandidate {
  msg: UserMessage;
  recovery?: EchoInput;
  at: number;
  acceptedAt?: number;
  /** The node held it back until an ultracode change waiting for the turn is through (#3428): it goes again then. */
  waits?: boolean;
  /** Its POST has not been answered yet (it may be behind earlier ones): the bubble does not time out. */
  posting?: boolean;
  /** The send was placed in the composer queue. */
  queueing?: boolean;
  /** The POST reports queueing. Keep the row visible while awaiting the queue projection or transcript echo. */
  queued?: boolean;
  /** Confirmed in Session.queued; kept until dequeued, withdrawn, or echoed. */
  queueAccepted?: boolean;
  /** Explicit user Delete/Pull-back in flight for this queued row. */
  removing?: boolean;
  /** Dequeued from Session.queued before transcript echo arrived. */
  handoff?: boolean;
  /** The launcher/model selected when this send started, not a later selection at grace timeout. */
  launcher?: string;
  model?: string;
  /** Edit/rewind identity needed if this pending send degrades into the outbox. */
  meta?: { editGroupId?: string; reuseImagesFromItemId?: string; afterRewind?: boolean };
}

function pendingMessage(id: string, out: Pick<Outgoing, "text" | "images">): Pending["msg"] {
  return {
    id: `pending:${id}`,
    ...parseUserText(out.text),
    images: out.images.map((image, i) => ({ id: `pending:${id}#${i}`, seq: 0, role: "user", kind: "image", image })),
  };
}

const pendingSent = (p: Pending): Sent => ({ id: p.id, text: p.msg.text, images: p.msg.images, at: p.at });
/** What the outbox keeps of a pending send. */
const pendingRecord = (p: Pending) => ({
  id: p.id, text: p.raw, images: p.images ?? [], at: p.at, acceptedAt: p.acceptedAt, launcher: p.launcher, model: p.model,
  editGroupId: p.meta?.editGroupId, reuseImagesFromItemId: p.meta?.reuseImagesFromItemId, afterRewind: p.meta?.afterRewind,
});

/** How many times a message held back for an ultracode change goes again before it is taken as not sent. */
const ULTRACODE_SEND_TRIES = 4;
/** How long after the hub took a stop the button stays blocked if the agent keeps working and sends no status: it may
 *  have ignored it. A settled answer ends the block at once and a status change ends it sooner. */
const STOP_SETTLE_MS = 5_000;
/** Brief settle window after a working turn goes idle so a final assistant reply arriving shortly after the status push does not flash "No response returned". */
const EMPTY_TURN_SETTLE_MS = 1000;
const EMPTY_TURN_RECENT_MS = 30_000;
/** Per chat: the messages whose turn this page saw open (`open`) or already showed as "No response returned"
 *  (`shown`), and the emptyResponse keys a confirming reread has covered (`done`). */
type OpenTurns = { chat: string; open: Set<string>; shown: Set<string>; done: Set<string>; failedAt: Map<string, number>; inFlight: boolean };
const OPEN_TURNS_KEPT = 64;
function newOpenTurns(chat: string): OpenTurns {
  return { chat, open: new Set(), shown: new Set(), done: new Set(), failedAt: new Map(), inFlight: false };
}
/** Adds to a set kept to the newest OPEN_TURNS_KEPT entries. */
function remember(set: Set<string>, value: string) {
  if (set.has(value)) return;
  set.add(value);
  if (set.size > OPEN_TURNS_KEPT) set.delete(set.values().next().value!);
}

/** "Start a new session" (#2137, #5314): the node copies the conversation up to this reply's turn into a new one, which opens here. */
async function forkAt(mid: string, sid: string, itemId: string, assistant: boolean, space?: string, manager?: string) {
  try {
    const r = await api<{ session_id: string }>(`${sessionPath(mid, sid)}/fork`, { method: "POST", json: { at_item_id: itemId } });
    await refresh();
    // a health conversation's branch runs in the health space too (docs/assistant/health.md)
    // a Persona conversation's branch is on its computer and its manager's (lib/conversation-page.ts)
    navigate(!assistant ? { name: "session", mid, sid: r.session_id } : space === "health" ? `/health/${encodeURIComponent(r.session_id)}` : conversationPage(r.session_id, mid, manager));
    toast(t("chat-chatview.forked"), "ok");
  } catch (e) {
    toast(t("chat-chatview.fork_failed", { error: errorText(e) }), "error");
  }
}

/** Fast first-screen check for whether the newest user turn can open the quick ↑ / Esc Esc in-place editor (#18238). */
function hasEditableLastMessage(items: readonly Item[], allowImages: boolean): boolean {
  let entry = "";
  let text = false;
  let img = false;
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i];
    if (it.queued || !isUserInput(it)) continue;
    const e = it.id.split("#")[0];
    if (!entry) entry = e;
    else if (e !== entry) break;
    if (it.full_size || it.from || it.wake || it.injected || it.source || it.before_compact || it.retired_segment) return false;
    if (it.kind === "text" && it.text?.trim()) text = true;
    if (it.kind === "image") img = true;
  }
  return text && (!img || allowImages);
}

/** A session's own pane can return to its chat. An independent Agent, task or link beside it stays open. */
function panelBelongsToAgent(panel: Panel | null, mid: string, sid: string): boolean {
  if (panel?.kind === "subagent") {
    return (panel.parentMid ?? panel.mid) === mid && (panel.parentSid ?? splitSubagentLink(panel.sid)?.parent) === sid;
  }
  const owner = panelOwner(panel);
  if (owner) return owner.mid === mid && owner.sid === sid;
  return Boolean(panel && panel.kind !== "agent" && "sid" in panel && panel.mid === mid && panel.sid === sid);
}

/** In a side panel (TaskPanel, AgentPanel; #3333, iOS #3255; opened while Agents open in the side panel, #5424): the
 *  chat's one-line header is the panel's only one. It closes the panel (× at its end), may stand for the task (its title,
 *  with `sub` in the title's tooltip), starts ⋯ with the panel's own actions and, beside the title, what the panel
 *  puts there (a task's ⌄ to switch between its agents); the same space's other agents are left out. With `page`, a chat
 *  bubble before × opens the Agent shown as its own page (`/s/…`, as from the Agents list) and the panel closes. */
export type PanelChrome = {
  onClose: () => void;
  /** Opens the Agent shown by the panel as its own page. */
  openPage?: React.ReactNode;
  title?: string;
  sub?: string;
  beside?: React.ReactNode;
  /** At the start of the header, before the title: the controls of the page the chat is a pane of (the Tasks page's
   *  pane toggles, #30043). */
  lead?: React.ReactNode;
  /** A small line above the title: what the chat belongs to while that is not on screen (the Tasks page's task, #30043). */
  eyebrow?: React.ReactNode;
} & (
  | { kind: "agent"; items?: [] | [MenuItem] }
  | { kind: "task"; items?: MenuItem[] }
);

const DeletedConversation = lazy(() => import("../../DeletedConversation").then((m) => m.DeletedConversation));

/** The scroll view has no overflow range: a short page (for example one whose rows all sit in Background activity)
 *  never produces a scroll event, so paging cannot rely on the scroll handler alone. */
function fitsViewport(el: HTMLElement): boolean {
  return el.clientHeight > 0 && el.scrollHeight <= el.clientHeight + 1;
}

/** An explicit reader gesture toward older history. Wheel up and the upward navigation keys; touch direction is
 *  handled by the touch-move listener, which this move listener does not receive. */
function isUpwardBrowseGesture(event: Event): boolean {
  if (event instanceof WheelEvent) return event.deltaY < 0;
  if (event instanceof KeyboardEvent) {
    return event.key === "PageUp" || event.key === "Home" || event.key === "ArrowUp";
  }
  return false;
}

/** In a SplitStage layout every pane mounts its own ChatView and registers its own window keydown listener, so one
 *  key event reaches every instance. A key belongs to this ChatView's pane when its target is inside the same
 *  `[data-split-pane]` card; for a key whose target is document.body (focus outside every control), only the pane
 *  marked `data-focused="true"` owns it. A standalone chat has no split-pane ancestor and always owns the key,
 *  including the document.body focus fallback (#25188). */
function keyTargetsThisPane(sc: HTMLElement, target: Element | null): boolean {
  const myPane = sc.closest("[data-split-pane]");
  if (!myPane) return true;
  const targetPane = target?.closest("[data-split-pane]") ?? null;
  if (targetPane) return targetPane === myPane;
  return myPane.getAttribute("data-focused") === "true";
}

/** A deleted chat has no composer or retained transcript, wherever its old link is opened. Nor has one of a bot kept to Orca
 *  (lib/bot-shut.ts): the view goes with its subscription, dialogs and box, and what was typed stays stored. */
export function ChatView(props: Parameters<typeof ActiveChatView>[0]) {
  const shut = useBotChatShut(props.mid, props.sid);
  const deleted = useStore(() => shut || getSession(props.mid, props.sid)?.deleted === true);
  if (deleted) return <Suspense fallback={<div className="flex h-full items-center justify-center"><Loading /></div>}>
    <DeletedConversation mid={props.mid} sid={props.sid} onToggleSidebar={props.onToggleSidebar} onClose={props.panel?.onClose} />
  </Suspense>;
  return <ApprovalHostChat.Provider value={props}><ActiveChatView {...props} /></ApprovalHostChat.Provider>;
}

function ActiveChatView({ mid, sid, ephemeral, assistant, assistantManager, starting: launching, onToggleSidebar, topCenter, inPage, embedded, embeddedPanel, swarmInHeader, panel: chrome, terminalAvailable, banner, offline, mainCache, cache, onNewestItemsRequested, onFirstItemsRead, refreshError, onRefresh, headerActions, landAt: requestedAt, findSource, placeholder: askPlaceholder }: {
  mid: string;
  sid: string;
  assistant?: boolean;
  /** The assistant page's routing owner while this conversation's session row is still loading. */
  assistantManager?: string;
  starting?: boolean;
  onToggleSidebar?: () => void;
  /** Between the title and toolbar on tablets, below them on phones (the shell's "Assistant" | "Agents" switch). */
  topCenter?: React.ReactNode;
  /** The agent's own page (`/s/…`, `/t/…`): its terminal is a view of the middle, switched in place with the header's
   *  "Terminal" | "Chat" and ⌘J (docs/web/web.md "Terminal ⇄ chat"). Elsewhere the chat is all there is. */
  inPage?: boolean;
  /** A worker's conversation in its lead's Team panel (#5180, views/chat/TeamPanel.tsx): no header of its own (the panel's
   *  strip says whose it is), a phone's dock, and Esc there closes the panel rather than stopping the worker. */
  embedded?: boolean;
  ephemeral?: EphemeralChat;
  /** A task's or an Agent's side panel (TaskPanel, AgentPanel): the header is the panel's (PanelChrome). */
  panel?: PanelChrome;
  /** The SidePanel that owns an embedded chat with its own header (a task's or an Agent's under the workspace's tabs,
   *  #30419: Clear Context hands that panel its replacement as it does a chat with the panel's chrome). */
  embeddedPanel?: "team" | "sides" | "subagent" | "task" | "agent";
  /** True when the outer embedded panel header already mounts SwarmBoardSlot, preventing a duplicate inline trigger. */
  swarmInHeader?: boolean;
  /** The work browser has verified that this session has an interactive pane. Standalone chats use their existing policy. */
  terminalAvailable?: boolean;
  /** Under the header: the assistant page's manager switcher (docs/assistant/managers.md "Clients"). */
  banner?: React.ReactNode;
  /** The conversation's manager is offline: what the box says instead, and nothing can be sent. */
  offline?: string;
  /** Only the main conversation keeps its latest page across browser loads. */
  mainCache?: { scope: string; manager?: string };
  /** Unified multi-session page cache; main conversations also mirror to `mainCache`'s localStorage page. */
  cache?: { scope: string; manager?: string; main?: boolean };
  onNewestItemsRequested?: () => void;
  onFirstItemsRead?: () => void;
  refreshError?: string;
  onRefresh?: () => void;
  /** The page's own buttons at the header's end, before the permission mode and ⋯ (Health's New and its past conversations, #4329). */
  headerActions?: HeaderContribution;
  /** A message to open the chat at (`?at=`, a search hit's, #6283): landed on once it is in, paging back for it. */
  landAt?: string;
  /** Locates a drill-down's source as more of this transcript is read. */
  findSource?: (items: readonly Item[]) => string | undefined;
  /** What an idle Persona chat's box asks, in place of the main chat's: a space's own (Health's, docs/assistant/health.md).
   *  The box's other states (offline, queued, unavailable…) say theirs as before. */
  placeholder?: string;
}) {
  const [decisionDrill, setDecisionDrill] = useState<Interaction | null>(null);
  const ownedByOuterSwarmHeader = useContext(SwarmHeaderOwnerContext) || Boolean(swarmInHeader);
  const [sourceTarget, setSourceTarget] = useState<string | null>();
  const sourcePages = useRef(0);
  const landAt = requestedAt || sourceTarget || undefined;
  const embeddedSub = splitSubagentLink(sid);
  const { session: runtimeSession, detail, retry: retryDetail, known: runtimeKnown } = useRuntimeSession(mid, sid, !embeddedSub);
  // A Persona conversation's `/persona/<id>` link need not name its computer: the page then takes it from the assistant's
  // conversation list, which can be stale (a conversation made since, on another computer). "Not found"'s Retry reads
  // that list again first, so the page can find where the conversation runs: a new computer starts a new lookup there,
  // the same one looks again. Only on the person's click, through the same assistant read the page already makes.
  const retryNotFound = useCallback(() => {
    if (!assistant) return retryDetail();
    void Promise.resolve(refreshAssistant()).catch(() => {}).finally(() => retryDetail());
  }, [assistant, retryDetail]);
  const heldSubRow = useChildRow(mid, sid);
  const embeddedParent = useStore((s) => (embeddedSub ? (s.sessions[mid] ?? []).find((x) => x.session_id === embeddedSub.parent) : undefined));
  const syntheticEmbedded = useMemo<Session | undefined>(() => {
    if (!embeddedSub) return undefined;
    const entry = embeddedParent?.subagents?.find((a) => a.id === embeddedSub.agent || a.session_id === sid);
    return {
      machine_id: mid,
      session_id: sid,
      title: entry ? subagentTitle(entry) : embeddedSub.agent,
      cwd: embeddedParent?.cwd ?? "",
      agent: embeddedParent?.agent,
      agent_label: embeddedParent?.agent_label,
      agent_surface: embeddedParent?.agent_surface,
      launcher: embeddedParent?.launcher,
      model: entry?.model,
      status: entry?.running ? "working" : "idle",
      state: entry?.running ? "working" : "idle",
      started_at: entry?.started_at,
      updated_at: entry?.updated_at ?? entry?.started_at,
      is_subagent: true,
      parent_session_id: embeddedSub.parent,
      capabilities: { read: true, send: false, interrupt: false },
    };
  }, [embeddedSub, embeddedParent, mid, sid]);
  const rawSession = syntheticEmbedded ?? (detail.missing && heldSubRow ? heldSubRow : runtimeSession ?? heldSubRow);
  const detailMissing = detail.missing && !syntheticEmbedded && !heldSubRow;
  const noRow = !rawSession || detailMissing;
  const session = noRow ? undefined : rawSession;
  const headerSession = useMemo<Session | undefined>(() => {
    if (!detailMissing || !rawSession) return rawSession;
    const { machine_id, session_id, title, cwd, agent, agent_label, agent_surface, read_only_reason } = rawSession;
    return {
      machine_id, session_id, title, cwd, status: "", agent, agent_label, agent_surface, read_only_reason,
      assistant: Boolean(assistant || rawSession.assistant) || undefined,
      unlisted: true, capabilities: { read: true },
    };
  }, [assistant, detailMissing, rawSession]);
  const state = session ? activityOf(session) : "unknown";
  const idle = state === "idle" || state === "unread";
  const known = Boolean(syntheticEmbedded) || runtimeKnown || Boolean(heldSubRow);
  // Read the same ask as Needs you. The session's current task link wins after a move, including across managers.
  const agentDecision = useStore((s) => {
    if (!inPage || assistant || embedded || !session) return undefined;
    const manager = session.manager || defaultManager();
    const todo = s.todos.find((todo) => !todo.done_at &&
      (session.todo ? todo.id === session.todo.id : (todo.manager || defaultManager()) === manager) &&
      todo.agents?.some((a) => !a.released_at && !a.dismissed_at && a.machine_id === mid && a.session_id === sid));
    return todo && openAsk(todo)?.outcome === "decide" && !todo.ask?.questions?.length && waitsForOwner(todo) ? todo : undefined;
  });
  // The main conversation is always Persona (#1313): not its first message, the node's title for it.
  const assistantInfo = useStore((s) => s.assistant);
  const readOnlySession = useStore((s) => s.readOnlySession);
  // a card waiting anywhere: its chunk comes now, so the chat it is in draws it at once
  const anyCard = useStore((s) => s.interactions.length > 0);
  useEffect(() => {
    if (anyCard) void preloadInteractiveCards().catch(() => {});
  }, [anyCard]);
  const mainConversation = assistantInfo?.main;
  const isMain = Boolean(assistant && (mainCache || sid === mainConversation));
  // The plain main chat (#16898, lib/looks.ts): questions and replies, without tray chips, route chips, permission
  // pill, context meter, finished background rounds or briefing cards (lib/plain-chat.ts).
  const plain = usePlainMainChat() && isMain;
  // Full Agent pages and non-main Persona conversations may offer a way back; side panels, Team panels and the main chat do not.
  const backPage = Boolean(!embedded && !chrome && (inPage || (assistant && !isMain)));
  // A conversation's hand-off strip wins over the Inbox item's when both are present; null keeps it hidden after ✕.
  const [cameFrom, setCameFrom] = useState<HandoffFrom | null | undefined>(() => (backPage ? handoffFrom() : undefined));
  // the main conversation, with a hub that clears its context in place: /clear in its command list (#5095)
  const clearsMain = useStore((s) => Boolean(assistant) && !session?.unlisted && s.assistant?.main === sid && hubHas(s.features, CLEAR_MAIN_FEATURE));
  // an archived agent (lib/agent-archives.ts) is not in the lists: its chat says so and offers Restore
  const storedArchived = useArchived(mid, sid);
  const archivedHere = detailMissing || rawSession?.unlisted ? undefined : storedArchived;
  // its manager offline (several managers): nothing can be sent, wherever it was opened from; the page's own word first
  const ownerOffline = useManagerOffline(rawSession?.manager);
  // the main conversation is titled with the current assistant's name once there are several
  const mainTitle = useAssistantTitle();
  const offlineLine = offline ?? ownerOffline;
  const connOffline = useStore((s) => s.conn === "offline");
  const listed = useStore((s) => (s.sessions[mid] ?? []).find((x) => x.session_id === sid)?.subagents);
  // the same array while nothing a card shows changed (#5602): the context, and every exchange reading it, stay put
  const lastSubagents = useRef<Subagent[] | undefined>(undefined);
  const subagents = stableSubagents(lastSubagents.current, listed);
  lastSubagents.current = subagents;
  const displayMachineId = session ? executionMachineId(session) : mid;
  const machineName = useStore((s) => machineWithHub(displayMachineId, s.machines));
  // An Agent's computer away, on a hub that holds what is sent meanwhile (#10661): the box stays open and says the
  // messages go once it is back, in words from the held bubbles' chunk, off the first screen (UndeliveredBubbles).
  const computerAway = useStore((s) => !assistant && hubHas(s.features, AGENT_MESSAGE_HOLD_FEATURE) && s.machines.find((m) => m.id === mid)?.online === false);
  const [awayLine, setAwayLine] = useState("");
  useEffect(() => {
    if (computerAway) void import("../../chat/UndeliveredBubbles").then((m) => setAwayLine(m.heldPlaceholder(machineName)), () => {});
  }, [computerAway, machineName]);
  // A Codex opened with no first message (lib/codex-waiting.ts): once its thread comes (the message went in from here
  // or its terminal) the row goes and the thread's comes in the same pane, and this page follows it there.
  const waitsFirst = waitsForFirstMessage(session);
  const [waitingRow, setWaitingRow] = useState<Session>();
  useEffect(() => {
    if (waitsFirst && session) setWaitingRow(session);
  }, [waitsFirst, session]);
  const becameThread = useCodexThread(waitingRow?.session_id === sid && waitingRow.machine_id === mid ? waitingRow : undefined);
  useEffect(() => {
    if (becameThread && inPage) navigate({ name: "session", mid, sid: becameThread }, true);
  }, [becameThread, inPage, mid]);
  // a lead's Team panel (#5180, lib/team.ts): opened and closed by itself with cindy's timing; never in a worker's own
  // conversation (embedded), a task's or an Agent's side panel (whose place the Team panel would take) or a Persona chat
  const inPanel = Boolean(chrome);
  const leads = !embedded && !inPanel && !assistant;
  useTeamReveal(mid, sid, session, leads);
  const panel = usePanel();
  // drawn: ⌘⇧↵ (the middle alone) keeps a wide screen's panel open but not drawn, so it shows nothing there
  const maximized = useLayout().maximized;
  const narrowPage = useMedia(NARROW);
  const phoneViewport = useMedia(PHONE);
  const publicPlacements = usePublicUIPlacements();
  const readOnlyPlacements = usePublicUIPlacementsReadOnly();
  const topicsLayout = useMemo(() => publicPlacements && !readOnlyPlacements
    ? { base: publicPlacements, formFactor: phoneViewport ? "compact" : "regular" } as const
    : undefined, [publicPlacements, readOnlyPlacements, phoneViewport]);
  const chromePlacements = useMemo(
    () => projectConversationChrome(publicPlacements, phoneViewport ? "compact" : "regular"),
    [publicPlacements, phoneViewport],
  );
  const linkRoutingProjection = useMemo(
    () => projectLinkRouting(publicPlacements, phoneViewport ? "compact" : "regular"),
    [publicPlacements, phoneViewport],
  );
  const panelDrawn = !maximized || narrowPage;
  const teamOpen = Boolean(leads && panelDrawn && teamPanelOf(panel, mid, sid));
  // its side sessions (#7944, lib/side-fold.ts): in its Side sessions panel, never rows or cards of their own; the panel
  // opens by hand or for a link to one of them (lib/side-panel.ts), never by itself
  const hubFeatures = useStore((s) => s.features);
  const sideFold = hubFeatures.includes(SESSIONS_SIDE_FOLD_FEATURE);
  // a Persona conversation's side chats (lib/side-chat.ts) the same way, on its own page; its button only while it has some
  const asides = useStore((s) => Boolean(assistant) && hubHas(s.features, ASSISTANT_ASIDE_FEATURE));
  const sidesHere = (leads || (asides && !embedded && !inPanel)) && sideFold;
  const sidesOpen = Boolean(sidesHere && panelDrawn && sidesPanelOf(panel, mid, sid));
  const sideAsk = useSideAsk(mid, sid);
  useEffect(() => {
    // after the page's other effects, as the Team panel's link does: App may bring back this session's own panel
    if (sideAsk && sidesHere) queueMicrotask(() => doneSideAsk(mid, sid, sideAsk));
  }, [sideAsk, sidesHere, mid, sid]);
  // a side session's own chat (in its parent's panel): its own children fold under that parent, naming it (folded_side)
  const sideParent = session && isSide(session) ? session.folded_under : undefined;
  // the space's other agents, its child sessions folded into their parents (#5120: a child is never one of them)
  const siblings = useStore((s) => (session?.space_id ? foldRows(s.sessions[mid] ?? []).filter((x) => x.space_id === session.space_id && activityOf(x) !== "offline") : []));
  const shownManager = useShownManager();
  const skillManager = useStore((s) => rawSession?.manager ?? assistantManager ?? s.machines.find((m) => m.id === mid)?.manager) ?? shownManager;
  const collaborationRoles = collaborationRolesEnabled(assistantInfo, skillManager);
  const taskFeed = useFeed((s) => (assistant ? (s.feeds[sid] ?? NO_FEED) : NO_FEED));
  const feedFloorSeq = useFeedClearFloorSeq(sid);
  const feedFence = useFeed(() => feedClearFence(sid));
  const feedFloorAtNs = useFeed(() => feedClearFloorAtNs(sid));
  const decisionPlans = useFeed((s) => assistant ? s.plans : undefined);
  const decisionSlots = useFeed((s) => assistant ? s.taskCards[sid] : undefined);
  const routedDecisions = useStoreRows((s) => assistant && decisionPlans && s.interactions.length ? taskDecisionCards({
    conversation: sid, conversationMachine: mid, main: s.assistant?.main, manager: skillManager, todos: s.todos, interactions: s.interactions,
    lookup: taskSessionLookup(s), feed: taskFeed, plans: decisionPlans, cards: decisionSlots, includeHandoffs: true,
  }) : []);
  // A worker can still be folded under this conversation after its task moved to another supervisor.
  const handedOff = useMemo(() => new Set(routedDecisions.filter((card) => card.handedOff).map((card) => card.interaction)), [routedDecisions]);
  const allTaskDecisions = useMemo(() => routedDecisions.filter((card) => !card.handedOff), [routedDecisions]);
  const mutes = useStore((s) => s.mutes);
  // its own requests and those of the child sessions folded under it (#5120, including cross-machine children via
  // folded_under_machine_id): a child's are answered here, in the order they came, each saying which child asks; a
  // side session's chat (#7944) takes the cards of the rows that belong to it; main chat also surfaces user-facing cards
  // raised by the hidden background supervisor conversation and those passed up to the user from another conversation,
  // unless the user silenced the session that asked
  const ownCard = (ix: Interaction) =>
    (ix.machine_id === mid && (ix.session_id === sid || ix.folded_side === sid)) ||
    ((ix.folded_under_machine_id || ix.machine_id) === mid && ix.folded_under === sid) ||
    (isMain && !embedded && (isBackgroundSupervisorInteraction(assistantInfo, ix, skillManager) || (isPassedUpCard(assistantInfo, ix, skillManager) && !askerSilenced(ix, mutes))));
  const interactions = useStore((s) => s.interactions.filter(ownCard).filter((ix) => !handedOff.has(ix)));
  const answered = useStore((s) => Object.values(s.answered).filter((a) => ownCard(a.ix)));
  const delegated = useStore((s) => Object.values(s.delegated).filter((d) => ownCard(d.ix)));
  // the list as pushed: its updated_at and rev are what tell the page it fell behind (useTranscript)
  const atEnd = useRef(true);
  const scrollMode = useRef<ScrollMode>("following");
  const previewInput = useRef<Sent>(undefined);
  const isFollowing = useCallback(() => atEnd.current && scrollMode.current === "following", []);
  const readingItems = useRef<() => readonly string[] | undefined>(undefined);
  const viewsDown = useRef<(block: string) => number | undefined>(() => undefined);
  const onMainNewestItemsRequested = useCallback(() => {
    onNewestItemsRequested?.();
    warmMarkdown();
  }, [onNewestItemsRequested]);
  // Session-temporary full-log escape hatch from the ··· menu: clearing it restores the default fold. It never
  // persists, and switching conversations returns to the default fold (see useSessionFullLog).
  const { fullLog, toggleFullLog } = useSessionFullLog(sid);
  // The #24004 opt-in detaches routine background rounds into the Background activity drawer; while detached the
  // inline fold request stays off and the drawer projects the rounds itself.
  const detachBackground = isMain && sid === assistantInfo?.main && assistantInfo.main_background_to_notifications === true;
  const backgroundPlacementFolded = useBackgroundActivityFolded();
  const foldPolicyOn = Boolean(assistantInfo ? foldsBackgroundRounds(sid, assistantInfo, backgroundPlacementFolded) : isMain && backgroundPlacementFolded !== false);
  const foldSurface = Boolean((isMain || (assistant && assistantInfo?.leaders?.includes(sid))) && !fullLog && !detachBackground);
  const timelineCapability = hubFeatures.includes("assistant_timeline_v1");
  // Only an adopted timeline replaces the legacy background-fold preference. The server keeps sending the
  // recommended effective_timeline before adoption; using it here would re-fold rounds a user explicitly unfolded.
  const timelineEffective = timelineCapability && publicPlacements?.layout.timeline?.adopted === true
    ? publicPlacements.effective_timeline : undefined;
  const [, setTimelinePolicyLoaded] = useState(false);
  useEffect(() => {
    if (!timelineEffective) return;
    // Publish readiness even when the chunk landed between render and this effect; an unchanged state bails out.
    if (timelineReadPolicyCache) {
      setTimelinePolicyLoaded(true);
      return;
    }
    let current = true;
    void import("../../../lib/timeline-policy").then(({ timelineReadPolicy }) => {
      timelineReadPolicyCache = timelineReadPolicy;
      if (current) setTimelinePolicyLoaded(true);
    }, () => {});
    return () => { current = false; };
  }, [timelineEffective]);
  const timelinePolicy: TimelineReadPolicy | undefined = timelineEffective && timelineReadPolicyCache
    ? timelineReadPolicyCache(timelineEffective, phoneViewport ? "compact" : "regular", publicPlacements?.layout.owner, publicPlacements?.effective !== undefined)
    : undefined;
  const adoptedPolicy = (foldSurface || (assistant && !fullLog && !detachBackground)) ? timelinePolicy : undefined;
  // When an adopted timeline is active (including while the lazy policy chunk loads), client-side round folding is
  // limited strictly to its configured inside classes rather than the legacy global fold switch.
  const adoptedFoldClasses = timelineEffective && assistant && !fullLog && !detachBackground
    ? (adoptedPolicy?.insideClasses ?? EMPTY_FOLD_CLASSES)
    : undefined;
  // Adoption ends the legacy fold_background path, including the first load while the lazy chunk is pending; an
  // all-outside policy stays un-folded too.
  const requestFoldBackground = timelineEffective
    ? Boolean(adoptedPolicy?.foldClasses)
    : foldPolicyOn && foldSurface;
  const live = useTranscript(mid, sid, {
    starting: Boolean(launching), updatedAt: session?.updated_at, rev: session?.rev, clearFloorSeq: session?.clear_floor_seq,
    cache: cache ?? (mainCache ? { ...mainCache, main: true } : undefined), assistant,
    foldBackground: requestFoldBackground,
    timeline: timelineCapability && assistant ? {
      meta: true,
      ...(adoptedPolicy ? { foldClasses: adoptedPolicy.foldClasses, cacheKey: adoptedPolicy.key } : {}),
    } : undefined,
    ephemeral, skipCacheSave: fullLog,
    idle: idle || state === "needs_you", pendingInput: () => previewInput.current,
    onNewestItemsRequested: isMain ? onMainNewestItemsRequested : onNewestItemsRequested, onFirstItemsRead, isFollowing,
    reading: () => readingItems.current?.(),
    viewsDown: useCallback((block: string) => viewsDown.current(block), []),
  });
  const recoveryScope = useMemo<ChatRecoveryScope>(() => ({}), [mid, sid, shownManager, mainCache?.scope]);
  useLayoutEffect(() => {
    recoveryScope.active = true;
    return () => {
      recoveryScope.active = false;
      recoveryScope.recovery?.dispose();
    };
  }, [recoveryScope]);
  const sessionClearScope = `${mid}/${sid}`;
  const clearTargetOnline = useStore((s) => s.machines.find((m) => m.id === displayMachineId)?.online);
  const clearTargetSupport = useStore((s) => s.machines.find((m) => m.id === displayMachineId)?.session_clear);
  const clearTarget = useMemo(
    () => clearTargetOnline === undefined ? undefined : { online: clearTargetOnline, session_clear: clearTargetSupport },
    [clearTargetOnline, clearTargetSupport],
  );
  const canUseSessionClear = !assistant && !readOnlySession && !archivedHere && !session?.unlisted;
  const sessionClearAvailable = canUseSessionClear && canClearTerminalSession(session, hubFeatures, clearTarget);
  const [sessionClearingKey, setSessionClearingKey] = useState<string>();
  const sessionClearing = sessionClearingKey === sessionClearScope;
  const sessionClearInFlight = useRef<string | undefined>(undefined);
  const clearPanelKind = chrome?.kind ?? embeddedPanel;
  const runSessionClear = useCallback(async (confirm: boolean): Promise<boolean> => {
    if (sessionClearInFlight.current === sessionClearScope) return true;
    sessionClearInFlight.current = sessionClearScope;
    setSessionClearingKey(sessionClearScope);
    const activePanel = clearPanelKind ? getPanel() : undefined;
    const panel = clearPanelKind && activePanel?.kind !== clearPanelKind ? null : activePanel;
    try {
      const { clearTerminalSession } = await import("../../../lib/session-clear");
      return await clearTerminalSession(mid, sid, {
        confirm,
        panel,
        onInPlaceReset: () => live.reload?.(),
      });
    } finally {
      if (sessionClearInFlight.current === sessionClearScope) sessionClearInFlight.current = undefined;
      setSessionClearingKey((cur) => (cur === sessionClearScope ? undefined : cur));
    }
  }, [mid, sid, sessionClearScope, clearPanelKind, live]);
  const isDirectionLeader = Boolean(assistant && !isMain && assistantInfo?.leaders?.includes(sid));
  const isPersistentAssistant = isMain || isDirectionLeader;
  const isNonMainAssistant = Boolean(assistant && !isMain);
  const remembersAssistantPlace = Boolean(assistant && !embedded && !chrome && (isMain || isNonMainAssistant));
  // With its Labs switch on (off by default), a direction's conversation and the main one carry the question outline.
  const directionOutlineOn = useDirectionOutlineLab();
  const freshSession = Boolean(assistant && !embedded && !chrome && !readOnlySession && !isMain && !session?.unlisted &&
    hubHas(hubFeatures, "assistant_new_segment") && canStartFreshSession(assistantInfo, session));
  const clears = clearsMain ? "main" : freshSession ? "fresh" : undefined;
  const freshAction = useRef<ReturnType<typeof useAssistantMenu>["newSegment"]>(undefined);
  const resetFeedRewindRef = useRef<() => void>(() => {});
  const directionClearEligible = useStore((s) => Boolean(isDirectionLeader && !freshSession && !embedded && !chrome && session &&
    !session.unlisted && !s.readOnlySession && hubHas(s.features, DIRECTION_CLEAR_FEATURE)));
  const directionClear = useDirectionClear(mid, sid, directionClearEligible, live.history, (receipt) => {
    resetFeedRewindRef.current();
    setFeedClearBoundary(sid, { at: receipt.clear_floor_at, seq: receipt.clear_floor_seq });
    applyConversationClear(mid, sid, receipt.history, receipt.clear_floor_seq);
    void loadFeed(sid);
  }, () => {
    live.reload();
    void refreshAssistant();
  });
  const { transcript: tr, key: windowKey, open: openWindow, close: closeWindow, hasLater, loadingLater, loadLater } = useTranscriptWindow(mid, sid, live, navTargetFailed);
  const detached = windowKey !== undefined;
  // The part before a clear is open: in the live transcript, or in a window a jump opened onto it (#42548). A window
  // onto the part after the clear keeps that part out, also when the live transcript has it open.
  const beforeClearOpen = Boolean(detached ? tr.beforeClear : live.beforeClear);
  const transcriptOwner = useRef<object>({});
  useEffect(() => {
    if (!embedded) publishTranscript(transcriptOwner.current, mid, sid, live);
  }, [embedded, mid, sid, live]);
  useEffect(() => {
    if (embedded) return;
    return () => unpublishTranscript(transcriptOwner.current, mid, sid);
  }, [embedded, mid, sid]);
  // a conversation that moved between Claude Code and Codex (#5054): its earlier sessions read above the live one, as
  // one conversation; without engine_history this is the transcript as it is
  const earlier = useEarlierStretches(mid, sid, assistant || detached ? undefined : session?.engine_history, tr);
  // what the rail's jumps and the search page back through: the live stretch, whose start ends it (#5054)
  const trNow = useRef(tr);
  trNow.current = { ...tr, hasMore: earlier.liveHasMore };
  const chatNow = useRef(`${mid}/${sid}`);
  chatNow.current = `${mid}/${sid}`;
  // The mounted conversation owns late Check refreshes, including a Check started before leaving and returning.
  const recheckTranscript = useCallback(() => {
    if (chatNow.current === `${mid}/${sid}`) {
      const cur = trNow.current;
      void (cur.refresh ?? cur.reload)?.();
    }
  }, [mid, sid]);
  useEffect(() => registerOutboxRecheck(mid, sid, recheckTranscript), [mid, sid, recheckTranscript]);
  const fine = useFinePointer();
  // a Persona conversation's send the hub refused: a card above the composer, not a toast (docs/assistant/onboarding.md 4.4),
  // while its failed bubble (`entry`) is there
  const [sendFailure, setSendFailure] = useState<{ chat: string; failure: CodedFailure; entry: string } | null>(null);
  // the main conversation's setup gate, for deliver (defined before the gate is)
  const blockedRef = useRef<ReadinessGate["blocked"]>(undefined);
  const deliveryModeRef = useRef<FollowUpDeliveryMode>("send");
  const followUpOptionsRef = useRef<FollowUpDeliveryOptions>({
    assistant: false, interject: undefined, backgroundEnded: false, heldBackground: false, cardWaits: false,
  });
  const [pending, setPending] = useState<Pending[]>(() => {
    if (ephemeral) return [];
    const launch = Object.values(getState().launches).find((l) => l.phase === "ready" && l.machineId === mid && l.session?.session_id === sid);
    const out = launch?.outgoing;
    if (!launch || !out || (!out.text && !out.images.length)) return [];
    const id = launch.messageId;
    const at = launch.handoffAt ?? Date.now();
    return [{ id, raw: out.text, images: out.images, before: [], at, acceptedAt: at, msg: pendingMessage(id, out) }];
  });
  const pendingRef = useRef(pending);
  pendingRef.current = pending;
  const [draftRefusal, setDraftRefusal] = useState<{ id: string; draft: string; clearable?: string } | null>(null);
  // what other pages sent here ("Ask Persona", "Hand to AI"…): shown like this page's own sending bubbles (lib/outbox.ts)
  const ownOutbox = useStore((s) => ephemeral ? [] : s.outbox[outboxKey(mid, sid)] ?? []);
  // one on its way whose words the chat has shows no bubble (OutboxEntry.inChat)
  const outbox = useMemo(() => ownOutbox.some(standsInChat) ? ownOutbox.filter((e) => !standsInChat(e)) : ownOutbox, [ownOutbox]);
  const online = useStore((s) => s.conn === "online");
  const outboxConnected = useStore((s) => s.conn === "online" && s.link.networkUp && !s.link.nextTry);
  const cancelBeforePost = useRef(new Map<string, () => void>());
  const cancelQueued = useCallback((id: string) => {
    const cancel = cancelBeforePost.current.get(id);
    if (!cancel) return false;
    cancel();
    return true;
  }, []);
  const queuedAccepted = useCallback((ids: string[]) => {
    const key = outboxKey(mid, sid);
    const now = Date.now();
    for (const id of ids) {
      if (outboxEntry(mid, sid, id)?.state === "failed") continue;
      acceptOutgoing(key, id, now, { queued: true });
      markMessageQueued(mid, sid, id);
    }
    setPending((ps) => acceptQueuedIds(ps, ids));
  }, [mid, sid]);
  const [removingQueuedIds, setRemovingQueuedIds] = useState<ReadonlySet<string>>(() => new Set());
  const queuedRemoving = useCallback((id: string, active: boolean) => {
    setPending((ps) => setQueuedRemoving(ps, id, active));
    setRemovingQueuedIds((prev) => {
      if (prev.has(id) === active) return prev;
      const next = new Set(prev);
      if (active) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);
  // Taken back here, until the row stops naming them.
  const [takenBack, setTakenBack] = useState<readonly string[]>([]);
  const queuedRemoved = useCallback((ids: string[]) => {
    setTakenBack((taken) => [...taken.slice(-20), ...ids]);
    setRemovingQueuedIds((prev) => {
      if (!ids.some((id) => prev.has(id))) return prev;
      const next = new Set(prev);
      for (const id of ids) next.delete(id);
      return next;
    });
    noteRecoveryWithdrawal(recoveryScope, ids);
    const key = outboxKey(mid, sid);
    for (const id of ids) {
      discardOutbox(mid, sid, id);
      forgetOutgoing(key, id);
      settleMessageEcho(mid, sid, id, true);
    }
    setPending((ps) => removeWithdrawnQueuedIds(ps, ids));
  }, [mid, sid, recoveryScope]);
  const { queued, queued_relayed } = session ?? {};
  const ownQueued = useMemo(() => ownQueuedSlice({ queued, queued_relayed }), [queued, queued_relayed]);
  const withdrawnQueuedIds = session?.withdrawn_queued_ids;
  const hydrating = Boolean(session?.source_kind && session.capabilities?.send === undefined && !detail.ready && !detail.legacy && !detailMissing);
  const queueUnverified = session?.capabilities?.queue_unverified === true;
  const incompleteQueue = queueUnverified || typeof session?.waiting === "boolean";
  const queueSnapshotAuthoritative = isAuthoritativeQueueSnapshot(session, {
    online,
    noRow,
    hydrating,
    detailReady: Boolean(detail.ready),
    detailLoading: detail.loading,
    detailError: Boolean(detail.error),
    detailLegacy: detail.legacy,
    completeRow: isCompleteSessionRow(session),
  });
  const [visitPending, setVisitPending] = useState<Pending[]>([]);
  const { optimisticQueue: sendingQueue, shownPending: normalPending, inQueueIds: inQueue, expiringPending } = useMemo(
    () => partitionPendingForRender(pending, ownQueued, state, withdrawnQueuedIds, incompleteQueue),
    [pending, ownQueued, state, withdrawnQueuedIds, incompleteQueue],
  );
  const shownPending = ephemeral ? visitPending : normalPending;
  const draftKey = ephemeral?.draftKey ?? `${mid}/${sid}`;
  const [typingKey, setTypingKey] = useState<string>();
  if (typingKey && typingKey !== draftKey) setTypingKey(undefined);
  const typing = typingKey === draftKey;
  const setTyping = useCallback((focused: boolean) => setTypingKey(focused ? draftKey : undefined), [draftKey]);
  const holdDraftFocus = typing && !readOnlySession && !sessionClearing && !session?.deleted && !session?.archived && !archivedHere;
  const short = useMedia(SHORT);
  // Forward to's Select messages… (#3838) hands the chat its picks (lib/message-pick.ts): while it holds them, each
  // message with a Forward has a checkbox and the bar takes the composer's place (Picking.tsx, which comes with Forward
  // to); they are dropped on Cancel or once they went (every host keys a ChatView by its chat: a new chat starts afresh)
  const [picker, setPicker] = useState<MessagePick>();
  // Lazy controller bridge (#18238): keeps edit state machine + history branch viewer off the first screen.
  const [reCtlState, setReCtl] = useState<RewindEditSnapshot | null>(null);
  const reCtl = reCtlState?.key === draftKey ? reCtlState : null;
  const composerLockedByHistory = Boolean(reCtl?.composerLocked);
  const sessionMachine = useStore((s) => s.machines.find((m) => m.id === mid));
  const canDirectSend = sessionCan(session, "send");
  const resumeOnSend = canResumeOnSend(session, {
    assistant: Boolean(assistant),
    offline: Boolean(offlineLine),
    readOnlySession,
    archived: Boolean(archivedHere),
    subagent: Boolean(embeddedSub),
    machine: sessionMachine,
  });
  const canCompose = canDirectSend || resumeOnSend;
  // External read-only Codex/Claude sessions that cannot send directly (or transparently resume on send) keep a
  // footer takeover bar; stopped resumable Agents show the standard composer directly and keep takeover in ⋯.
  const isCodexSession = Boolean(session && (session.agent === "codex" || session.source_kind === "codex_history" || session.source_kind === "codex_app_server"));
  const codexReadOnlyLine = Boolean(!assistant && !resumeOnSend && !offlineLine && isCodexSession && !canDirectSend && session?.capabilities?.takeover);
  const claudeTakeover = !assistant && !offlineLine && !readOnlySession ? session?.capabilities?.claude_takeover : undefined;
  const rawReadOnlyTakeover = codexReadOnlyLine || Boolean(claudeTakeover && !canDirectSend && !resumeOnSend);
  const footerTakeover = rawReadOnlyTakeover || Boolean(claudeTakeover && !resumeOnSend);
  const readOnlyTakeover = rawReadOnlyTakeover && !holdDraftFocus;
  const [takeoverPending, setTakeoverPending] = useState(false);
  const refusedNoRow = (noRow && !isMain) || hydrating;
  const isAssistant = Boolean(assistant || rawSession?.assistant);
  const childChat = embedded || session?.is_subagent || Boolean(embeddedSub);
  const sessionViewOnly = isViewOnlyRow(session);
  // Keep the focused composer mounted during transient read-only refreshes; blurring or opening read-only shows the read-only line (#36245).
  const viewOnlyRow = (row: Session | undefined) => !holdDraftFocus && isViewOnlyRow(row);
  // Read-only continuation is only for sessions that cannot send directly or resume transparently on send.
  const readOnlyContinue = !childChat && !isAssistant && !readOnlySession && !offlineLine && !refusedNoRow && !waitsFirst &&
    !footerTakeover && !takeoverPending && !resumeOnSend &&
    session && !session.guest && !session.archived && !archivedHere && !session.starting &&
    sessionCan(session, "read") && viewOnlyRow(session);
  const rawReadOnlyContinue = !childChat && !isAssistant && !readOnlySession && !offlineLine && !refusedNoRow && !waitsFirst &&
    !footerTakeover && !takeoverPending && !resumeOnSend &&
    session && !session.guest && !session.archived && !archivedHere && !session.starting &&
    sessionCan(session, "read") && sessionViewOnly;
  const rawChildReadOnly = !footerTakeover && !assistant && !offlineLine && !refusedNoRow && session && !canCompose && childChat;
  const childReadOnly = rawChildReadOnly && !holdDraftFocus;
  // Client ids already shown as rendered user transcript segments (#44101). Only rendered user segments count:
  // a tagged notice or image-only non-segment item must not retire a queued or restored row before its bubble renders.
  const segs = useMemo(() => segments(live.items), [live.items]);
  const echoedMessageIds = useMemo(() => collectEchoedMessageIds(segs), [segs]);
  const baseQueueSurfaceVisible = isQueueSurfaceVisible({
    showQueueStrip: chromePlacements.showQueueStrip,
    hasSession: Boolean(session),
    short,
    pickerOpen: Boolean(picker),
    composerLockedByHistory,
    takeover: false,
    readOnlySession,
    readOnlyContinue: Boolean(readOnlyContinue),
    childReadOnly: Boolean(childReadOnly),
    readOnlyTakeover,
  });
  const {
    unverifiedRestored,
    dequeuedIds: dequeuedRestoredIds,
    hiddenOutboxIds,
    unclaimedQueued,
  } = useMemo(
    () => partitionRestoredQueued(outbox, ownQueued, {
      authoritative: queueSnapshotAuthoritative,
      canShowQueueSurface: baseQueueSurfaceVisible,
      fullQueued: session?.queued,
      removingIds: removingQueuedIds,
      withdrawnIds: withdrawnQueuedIds,
      shownItemIds: echoedMessageIds,
      pending,
      matchInboxHandoff: matchesInboxHandoff,
    }),
    [outbox, ownQueued, queueSnapshotAuthoritative, baseQueueSurfaceVisible, session?.queued, removingQueuedIds, withdrawnQueuedIds, echoedMessageIds, pending],
  );
  // Sends are serialized. If the oldest queue POST is still open when its feedback times out,
  // the socket replay may be missing too. Check the newest page without retrying the write.
  const postingId = sendingQueue.find((p) => p.posting)?.id;
  const postingFeedback = useMessageFeedback(mid, sid, postingId ?? "");
  useEffect(() => {
    if (!postingId || postingFeedback !== "unknown") return;
    const resolved = () => !messageOpen(mid, sid, postingId) || messageFeedback(mid, sid, postingId) !== "unknown";
    live.catchUp?.(resolved, { canRead: () => !resolved() });
  }, [mid, sid, postingId, postingFeedback, live.catchUp]);
  const waitingInputs = session?.capabilities?.queue_withdraw;
  const feedbackExclude = inQueue.size ? inQueue : undefined;
  const sendFeedback = useMessageFeedback(mid, sid, undefined, feedbackExclude);
  const sendFeedbackFlightId = useMessageFeedbackFlightId(mid, sid, undefined, feedbackExclude);
  const sendFeedbackDelivered = useMessageFeedbackDelivered(mid, sid, undefined, feedbackExclude);
  const queueMemory = useRef<QueueSnapshot>(undefined);
  const visibleOutbox = useMemo(() => {
    // the message itself, in the same render: never next to its own bubble, whatever the store settles after
    const filtered = outbox.filter((e) => !echoedMessageIds.has(e.id) && !hiddenOutboxIds.has(e.id));
    const deduped = baseQueueSurfaceVisible ? dedupeQueuedOutbox(filtered, unclaimedQueued) : filtered;
    if (!withdrawnQueuedIds?.length) return deduped;
    const withdrawn = new Set(withdrawnQueuedIds.map((id) => id.trim().toLowerCase()).filter(Boolean));
    return withdrawn.size ? deduped.filter((entry) => !withdrawn.has(entry.id.toLowerCase())) : deduped;
  }, [outbox, echoedMessageIds, hiddenOutboxIds, baseQueueSurfaceVisible, unclaimedQueued, withdrawnQueuedIds]);
  const queueCandidates = useMemo(() => {
    const withdrawn = withdrawnQueuedIds?.length
      ? new Set(withdrawnQueuedIds.map((id) => id.trim().toLowerCase()).filter(Boolean))
      : null;
    return [
      ...pending.filter((p) => !p.handoff && !p.removing && !withdrawn?.has(p.id.toLowerCase())),
      ...outbox
        .filter((e) => canRepresentQueued(e) && !withdrawn?.has(e.id.toLowerCase()))
        .map((e) => ({ id: e.id, raw: e.text, images: e.images, imageCount: e.imageCount, before: [] as string[] })),
    ];
  }, [pending, outbox, withdrawnQueuedIds]);
  // the owner's messages the assistant keeps after they could not go in, from the row: on every device (#10194)
  // (not one this page still draws as sending: the row can come before the send's answer)
  const keptUndelivered = shownUndelivered(session, live.items, pending.map((p) => p.id), (id) => messageWentIn(mid, sid, id));
  const outgoing = shownPending.length + visibleOutbox.filter((e) => e.state !== "failed").length;
  const newestPending = shownPending.at(-1);
  const newestOutbox = visibleOutbox.findLast((entry) => entry.state !== "failed");
  previewInput.current = useMemo(() => newestOutbox && (!newestPending || newestOutbox.at >= newestPending.at)
    ? outboxSent(newestOutbox) : newestPending && pendingSent(newestPending), [newestOutbox, newestPending]);
  const persona = usePersona();
  // what the chat slots are told (core/ChatSlots.tsx): this page's own id (the same chat may be open twice, a page and a
  // side panel), and who answers here
  const pageId = useId();
  const answerer = assistant ? persona.name : session ? agentLabel(session) : "Agent";
  const itemsNow = useRef(live.items);
  itemsNow.current = live.items;
  const readItems = useCallback(() => itemsNow.current, []);
  // the message is in, the hub has not said working yet (#3654): the live row covers that wait too
  const lastSeg = segs[segs.length - 1];
  const activeForeground = useMemo(() => foregroundTurnOf(lastSeg), [lastSeg]);
  // Every tool step across the session's segments, used to assign command-only approval cards once globally.
  const sessionSteps = useMemo(() => segs.flatMap((seg) => exchangeSteps(seg)), [segs]);
  const endedThrough = live.streamEndedThrough;
  const inputAfterPreview = endedThrough !== undefined && endedThrough > 0 &&
    live.items.some((item) => item.seq > endedThrough && !item.withdrawn && (isUserInput(item) || item.wake));
  // A replay can bind to the queued follow-up even though the prior segment already shows the same words.
  const queuedUser = lastSeg?.user;
  const progress = assistant && !outgoing && queuedUser?.queued && !lastSeg.answer &&
    live.streamingInput && userOwnsInput(queuedUser, live.streamingInput) &&
    segs.findLast((seg) => seg.answer || (seg.user && !seg.user.queued))?.answer;
  const savedPreview = progress && !progress.codex_heartbeat_quiet && (live.streamingItemId
    ? (progress.id === live.streamingItemId || progress.id.startsWith(`${live.streamingItemId}#`))
    : progress.text?.trim() === live.streaming.trim());
  const replyPreview = inputAfterPreview || savedPreview ? "" : live.streaming;
  const streamEnded = !inputAfterPreview && (live.streamEnded || state === "needs_you" && Boolean(replyPreview));
  const [awaitNow, setAwaitNow] = useState(() => Date.now());
  // a message whose wait the hub took a stop for (#2450): it is no longer worked on, so Working… and Interrupt go at
  // once instead of after AWAIT_MS; a turn the hub reports later still shows through `state`
  const [stoppedInput, setStoppedInput] = useState<{ chat: string; id: string }>();
  const stoppedTurn = stoppedInput?.chat === chatNow.current ? stoppedInput.id : undefined;
  // An existing background command can keep the row working before the next foreground turn picks up the echo.
  // background_working alone is not proof the foreground is idle; pickupStateForWait only demotes it while this turn
  // has no foreground activity yet, so a live turn keeps the real working state (review P1).
  // A follow-up that joined the running turn opens its own segment, so its tools can sit in an earlier one.
  const toolPending = useMemo(() => foregroundToolPending(segs), [segs]);
  const foregroundThinking = activeForeground?.steps.some((step) => step.kind === "thinking");
  const foregroundActive = Boolean(replyPreview || activeForeground?.answer || foregroundThinking || toolPending);
  // A new tool call or unanswered thought after a turn boundary is foreground work even while the session row
  // still reports background work. Older unresolved tools and thoughts stay outside this check.
  const foregroundWorkPending = Boolean(toolPending ||
    (lastSeg?.foregroundBoundary && foregroundThinking && !activeForeground?.answer));
  const pickupState = pickupStateForWait(state, session?.background_working, foregroundActive);
  const waitInput = activeForeground?.input;
  const inputKey = waitInput ? `${mid}/${sid}/${waitInput.id}` : undefined;
  const status = {
    chat: `${mid}/${sid}`, inputKey, since: session?.state_since, updatedAt: session?.updated_at, seenAt: session?.seen_at,
    foreground: state === "working" && !session?.background_working, idle,
  };
  const previousStatus = useRef<(typeof status & { priorWorking: boolean; priorExit: boolean; outcomeSince?: string }) | undefined>(undefined);
  const previous = previousStatus.current?.chat === status.chat ? previousStatus.current : undefined;
  const newInput = Boolean(inputKey && waitInput === lastSeg?.user && inputKey !== previous?.inputKey && !lastSeg?.user?.queued);
  // A new echo while the same foreground run is still working does not take ownership of that run.
  const priorWorking = Boolean(status.foreground && previous?.foreground && status.since === previous.since &&
    (newInput || previous.priorWorking));
  // Marking a finished session seen can advance state_since without changing the underlying outcome.
  const sameOutcome = status.idle && previous?.idle &&
    (status.since === previous.since || (state === "idle" && status.seenAt && status.seenAt !== previous.seenAt &&
      status.updatedAt === previous.updatedAt));
  const outcomeSince = sameOutcome ? previous.outcomeSince : status.since;
  // The first exit belongs to the prior run unless this input already has transcript evidence of its own.
  const hasAssistantSteps = Boolean(lastSeg?.steps.some((step) => !isTaskNoticeStep(step)));
  const priorExit = Boolean(status.idle && previous?.foreground && (newInput || previous.priorWorking) &&
    !lastSeg?.answer && !hasAssistantSteps && !lastSeg?.blankReply) || Boolean(sameOutcome && previous.priorExit);
  useLayoutEffect(() => {
    previousStatus.current = { ...status, priorWorking, priorExit, outcomeSince };
  });
  const turnFailureActive = Boolean(session?.failure_reason || session?.turn_error || lastSeg?.cut);
  const turnFailure = useMemo(() => (turnFailureActive ? { since: outcomeSince } : undefined), [turnFailureActive, outcomeSince]);
  const hubStateAt = Date.parse(outcomeSince ?? "");
  const [observedInput, setObservedInput] = useState<{ key: string; hubStateAt: number; seenAt: number }>();
  const observedKey = observedInput?.key;
  useLayoutEffect(() => {
    if (inputKey !== observedKey) {
      setObservedInput(inputKey ? { key: inputKey, hubStateAt, seenAt: Date.now() } : undefined);
    }
  }, [inputKey, hubStateAt, observedKey]);
  // The hub can deliver its idle update with the echo or just after it. Wait for it to stay idle
  // through the handoff before offering a retry, since the input and status come from separate streams.
  const idleAt = observedInput && observedKey === inputKey && !priorExit && !live.streaming && status.idle &&
    (hubStateAt > observedInput.hubStateAt || hubStateAt > Date.parse(waitInput?.ts ?? ""))
    ? observedInput.seenAt + RETRY_IDLE_GRACE_MS : undefined;
  const settled = idleAt !== undefined && awaitNow >= idleAt;
  const awaitedTurn = awaitingTurn(activeForeground, pickupState, awaitNow, priorExit && !lastSeg?.cut ? undefined : turnFailure, settled) ? waitInput?.id : undefined;
  const awaiting = awaitedTurn !== undefined && awaitedTurn !== stoppedTurn && !streamEnded;
  const awaitingNow = useRef<string | undefined>(undefined);
  awaitingNow.current = awaiting ? awaitedTurn : undefined;
  const waitStart = awaitedTurn ? waitInput?.ts : undefined;
  const waitUntil = Math.min(Date.parse(waitStart ?? "") + AWAIT_MS, idleAt ?? Infinity);
  useEffect(() => {
    // draw again when the wait runs out, so a message nobody picks up stops looking worked on; once something answers
    // it there is nothing to wait for (and no clock to reset on every streamed item)
    if (Number.isNaN(waitUntil)) return;
    setAwaitNow(Date.now());
    const left = waitUntil - Date.now();
    if (left <= 0) return;
    const timer = window.setTimeout(() => setAwaitNow(Date.now()), left + 10);
    return () => clearTimeout(timer);
  }, [waitUntil]);
  const stopped = Boolean(stoppedTurn && stoppedTurn === waitInput?.id);
  const canShowPreview = state !== "offline" && !stopped && !turnFailure;
  const streaming = Boolean(replyPreview) && !streamEnded && (state === "working" || canShowPreview);
  const compacting = session?.compaction?.state === "running";
  // Compaction can report a working session before there is a reply to show.
  const compactingOnly = compacting && !streaming;
  // Claude Code took the newest message back (#24231): the turn is over the moment the mark arrives, whatever the
  // session says. The hub's idle push comes on its own stream and can land after the items, and the chat must not
  // keep "Thinking" over a message it no longer draws.
  const withdrawnTail = useMemo(() => {
    const last = live.items.findLast((it) => isUserInput(it) && !it.queued && !it.wake);
    return Boolean(last?.withdrawn);
  }, [live.items]);
  const working = !withdrawnTail && (state === "working" || streaming || outgoing > 0 || awaiting);
  // The user's time stays in its row until the finished reply can show its own. An item that lands
  // while the turn is still running otherwise removes a line above the live work and moves it up.
  const latestReply = working ? undefined : lastSeg?.answer;
  const latestTime = latestReply?.ts || lastSeg?.user?.ts;
  // still starting only until the conversation has anything in it: the flag the caller passes may outlive the start
  const starting = Boolean(launching) && !tr.items.length && !tr.streaming && state !== "working";
  // a new conversation with its first message on the way and no transcript yet (#1697): the lines the transcript opens
  // with ("Chat started", today) are there already and no loader goes above the message, so it doesn't move when they come
  const opening = Boolean(assistant) && !tr.items.length && outgoing > 0;

  // ── the middle of an agent's page: its conversation, or its terminal in place (lib/session-view.ts) ──
  const [terminalState, setTerminalState] = useState<"closed" | "open" | { refusedPane?: string }>("closed");
  const refused = typeof terminalState === "object";
  const unsupported = refused || Boolean(session && !sessionCan(session, "terminal"));
  const hasCurrentTerminal = terminalAvailable !== false && !assistant && canShowTerminal(session);
  // Keep a live connection across inventory gaps and temporary history projections. An explicit
  // refusal from the live host or the terminal RPC ends it, even if the page was already open.
  const accessRevoked = !session?.source_kind && session?.status !== "unknown" && session?.capabilities?.terminal === false;
  // A refusal belongs to the pane. A refreshed inventory of the same pane must not start another connection.
  if (refused && hasCurrentTerminal && session?.pane_id && session.pane_id !== terminalState.refusedPane) setTerminalState("closed");
  const termKept = terminalState === "open" && !accessRevoked;
  const canKeepTerminal = Boolean(inPage && !assistant && !refused && (hasCurrentTerminal || termKept));
  const openFiles = () => session && togglePanel({ kind: "files", mid, sid, cwd: session.cwd });
  // Once Chat is shown for this visit (e.g. opened without terminal capability or actively typed in), keep Chat active
  // across passive terminal capability recovery (including Send button mousedown/focus) until the user switches or leaves.
  const [chatHeldKey, setChatHeldKey] = useState<string>();
  if (chatHeldKey && chatHeldKey !== draftKey) setChatHeldKey(undefined);
  const holdChatView = chatHeldKey === draftKey;
  const [view, setView, openView] = useSessionView(mid, sid, canKeepTerminal && !holdChatView && !typing);
  useEffect(() => {
    if (view === "term") {
      setChatHeldKey((cur) => (cur === draftKey ? undefined : cur));
    } else if (inPage && !assistant && (typing || (session && !noRow && !hydrating && !canKeepTerminal))) {
      setChatHeldKey((cur) => (cur === draftKey ? cur : draftKey));
    }
  }, [draftKey, view, inPage, assistant, typing, session, noRow, hydrating, canKeepTerminal]);
  const switchable = Boolean(inPage && !assistant && (canKeepTerminal || view === "term"));
  // The terminal connects when first shown and stays connected while the page is on screen (the chat is hidden under it,
  // not gone: coming back is instant). In the background while chat is shown, it lets the pane go.
  if (canKeepTerminal && view === "term" && !termKept) setTerminalState("open");
  useEffect(() => {
    // a failed prefetch is not an error yet: the lazy load retries it on the switch, under PageBoundary
    if (switchable) loadTerminal().catch(() => {});
  }, [switchable]);
  const viewNow = useRef(view);
  viewNow.current = view;
  useEffect(() => {
    if (!termKept || view === "term") return;
    const drop = () => setTerminalState("closed");
    const hide = () => document.visibilityState === "hidden" && drop();
    document.addEventListener("visibilitychange", hide);
    const timer = hasCurrentTerminal ? setTimeout(drop, 30_000) : 0;
    return () => {
      document.removeEventListener("visibilitychange", hide);
      clearTimeout(timer);
    };
  }, [termKept, view, hasCurrentTerminal]);


  // what the messages' menus, the image viewer and the @ menu read from this chat (chat-actions.ts)
  const items = useRef(tr.items);
  items.current = tr.items;
  const closedTodo = !assistant && !session?.todo && session?.completed_todo;
  const menuTakeoverOnly = Boolean(resumeOnSend && (claudeTakeover || (isCodexSession && session?.capabilities?.takeover)));
  const hasTakeoverController = footerTakeover || menuTakeoverOnly;
  // One TakeoverAction controller lives in CodexReadOnlyLine across Chat <-> Terminal switches so an active
  // confirmation dialog never unmounts; Terminal view and stopped resumable Agents expose Take over + Continue via the Header ⋯ menu.
  const footerTakeoverVisible = footerTakeover && (!switchable || view === "chat");
  const [takeOverRequested, setTakeOverRequested] = useState(false);
  const [continueTakeoverRequested, setContinueTakeoverRequested] = useState(false);
  useEffect(() => {
    setTakeoverPending(false);
    setTakeOverRequested(false);
    setContinueTakeoverRequested(false);
  }, [draftKey]);
  useEffect(() => {
    if (!hasTakeoverController) {
      setTakeOverRequested(false);
      setContinueTakeoverRequested(false);
    }
  }, [hasTakeoverController]);
  const triggerTakeOver = useCallback(() => setTakeOverRequested(true), []);
  const consumeTakeOver = useCallback(() => setTakeOverRequested(false), []);
  const triggerContinueTakeover = useCallback(() => setContinueTakeoverRequested(true), []);
  const consumeContinueTakeover = useCallback(() => setContinueTakeoverRequested(false), []);
  // Opens Terminal directly without writing per-agent view memory (used by ⋯ › Resume in terminal).
  const openTerminal = useCallback(() => openView("term"), [openView]);
  // No row for this chat yet is not "you may not write": the box takes typing and says it is connecting, or, when the hub
  // answered that the session is gone, says that instead. Only the main conversation may already send; every other chat
  // waits for its row, because the node would start an Agent for an id nobody has. A lookup that found nothing leaves
  // `session` a stand-in (useRuntimeSession), which is no row either. Retries are refused along with sends.
  // A runtime's list row can be here before its full detail: without `capabilities.send` yet it says nothing about sending, so
  // the box keeps taking words and Send waits until the detail answers (#11237), as it does with no row at all (computed above).
  // the hub could not say what this chat is (an older hub without the cached row, or a session it no longer has): the
  // notice above the chat says so, and an opening line under it would claim the chat started
  const noDetails = Boolean(detail.error) && noRow;
  const gone = detailMissing && !isMain;
  // Connection grace keeps the chrome online across a socket drop. Only a connected hub can confirm the turn ended.
  // An idle row can also predate the send while admission is still making its way to the session list.
  let outboxSettledAt = 0;
  if (outboxConnected && !offlineLine && session && !noRow && !hydrating && !session.starting && !session.switching) {
    if (clearTargetOnline === false || state === "offline" || session.status === "interrupted") {
      outboxSettledAt = Infinity;
    } else if (!streaming && !compacting && (idle || stateOf(session) === "error")) {
      // The hub names the turn's end only for a triaged Agent. updated_at is the last exchange, and stands still once a turn
      // is over (fleetstate.EndedAt). Never state_since: reading a reply or a hub restart moves it. Unknown: no Resend.
      outboxSettledAt = Date.parse(session.work?.turn_at ?? session.updated_at ?? "") || 0;
    }
  }
  // when this page learnt it: only a receipt read since then may offer Resend
  const outboxSettledSeen = useMemo(() => outboxSettledAt && Date.now(), [outboxSettledAt]);
  const unknownGate = useRef({ isMain, gone: detailMissing });
  unknownGate.current = { isMain, gone: detailMissing };
  // A gone chat is read again a few times by itself (runtime-session.ts), and the notice above it keeps a Retry for after
  const noRowBlock = useMemo(() => (refusedNoRow ? { label: t(gone ? "chat-chatview.session_gone" : "chat-chatview.connecting") } : undefined), [refusedNoRow, gone]);
  // A Persona conversation without a title yet is "New chat", as All chats and the sidebar call it, not its folder's name (#1697)
  const named = rawSession ?? archivedHere;
  // the hub has no such chat and nothing of it is here (no row, no cached lines, no message kept in this browser):
  // "Conversation not found" with the way back, never its id, nor cached content said to be readable
  const notFound = gone && !known && !archivedHere && !tr.loading && tr.items.length === 0 && outbox.length === 0;
  // a leader conversation is its direction, as its sidebar row says, not the hub's "MMDD | kind | prompt" title
  const directionName = useDirectionName(sid);
  const title = isMain ? mainTitle : notFound ? t("chat-chatview.not_found_title") : named ? (directionName ?? (assistant ? conversationTitle(named) : sessionTitle(named))) : assistant ? t("chat-chatview.new_chat") : t("chat-chatview.session");
  const canFork = Boolean(session?.can_fork && !session.unlisted);
  const canPublishReview = !noRow && !session?.unlisted && !session?.deleted;
  const composerBox = useRef<HTMLDivElement>(null);
  // "Rewind to here" and in-place bubble editing (#2436, #18238, #22457): capability-driven across Agent and Assistant chats.
  // Live block code changes on every turn without re-rendering every message's actions; localized lazily off the first screen.
  const isAssistantChat = Boolean(assistant || rawSession?.assistant);
  const workspaceCheckpointFork = assistantInfo?.workspace_checkpoint_rewind === true;
  const composerLayout = useMemo(() => resolveComposerLayout(publicPlacements, phoneViewport ? "compact" : "regular", isAssistantChat ? "assistant" : "agent"),
    [publicPlacements, phoneViewport, isAssistantChat]);
  // One value per element, so the composer's memo holds across pushes (#25590): useState's pair is a new array every render.
  const [bottomActionEl, setBottomActionEl] = useState<HTMLElement | null>(null);
  const bottomActionSlot = useMemo<[HTMLElement | null, (el: HTMLElement | null) => void]>(() => [bottomActionEl, setBottomActionEl], [bottomActionEl]);
  // the replies' shell code blocks offer Put in terminal on a hub that opens My terminals, never to a read-only link;
  // the button checks the rest (docs/web/web.md "Put in terminal")
  const homeTerminals = useStore((s) => s.features.includes(HOME_FEATURE)) && !readOnlySession;
  const codeTerminal = useMemo(
    () => (homeTerminals ? { assistant: isAssistantChat, mid, sid, Action: PutInTerminal } : null),
    [homeTerminals, isAssistantChat, mid, sid],
  );
  const canRewind = Boolean(
    canCompose &&
    !archivedHere &&
    !session?.archived &&
    !session?.guest &&
    !session?.is_subagent &&
    !sid.includes("@") &&
    (isAssistantChat
      ? session?.capabilities?.rewind === true
      : session?.capabilities?.rewind !== undefined
        ? Boolean(session.capabilities.rewind)
        : Boolean(session && !session.source_kind && (!session.agent || session.agent === "claude"))),
  );
  const hasUserQueued =
    (session?.queued?.length ?? 0) > (session?.queued_relayed ?? 0) ||
    Boolean(session?.pending_input) ||
    Boolean(session?.undelivered?.some((m) => m.state === "waiting")) ||
    unverifiedRestored.length > 0 ||
    sendingQueue.length > 0 ||
    Boolean(waitingInputs?.length);
  const rewindOff = !canRewind
    ? "unsupported"
    : !isAssistantChat && (state === "offline" || session?.starting)
      ? "offline"
      : session?.switching
        ? "switching"
        : state === "needs_you" || (session?.pending_interactions ?? 0) > 0
          ? "needs_you"
          : working || (isAssistantChat && session?.starting) || session?.compaction?.state === "running"
            ? "working"
            : hasUserQueued
              ? "queued"
              : "";
  const [rewindLive] = useState(() => liveValue(rewindOff));
  useLayoutEffect(() => rewindLive.set(rewindOff), [rewindLive, rewindOff]);
  // Legacy terminals retain both choices. Assistant conversations never rewind code files.
  const rewindCode = isAssistantChat ? false : (session?.capabilities?.rewind_code ?? !session?.capabilities?.rewind);
  const editInPlaceCap = Boolean(session?.capabilities?.edit_in_place);

  const [reMounted, setReMounted] = useState(false);
  const [reIntent, setReIntent] = useState<RewindEditIntent | null>(null);
  const clearReIntent = useCallback(() => setReIntent(null), []);
  useEffect(() => {
    setReMounted(false);
    setReIntent(null);
    setReCtl((cur) => (cur?.key === draftKey ? cur : null));
  }, [draftKey]);
  const dispatchReIntent = useCallback((next: RewindEditIntent) => {
    setReMounted(true);
    setReIntent(next);
  }, []);
  const viewingHistory = Boolean(reCtl?.viewingHistory);
  // The confirmation of a point and the list of turns (pages/rewind) open in the controller.
  const openRewind = useCallback((itemId?: string) => dispatchReIntent({ kind: "pick_rewind", itemId }), [dispatchReIntent]);
  const rewindListOn = isAssistantChat && canRewind && !viewingHistory;
  const openRewindAt = rewindListOn && session?.capabilities?.rewind_any_point ? openRewind : undefined;
  const editingLast = Boolean(reCtl?.editingSubmitting);
  const startInPlaceEdit = useCallback((msg: UserMessage, editText?: string) => {
    dispatchReIntent({ kind: "edit", msg, editText });
  }, [dispatchReIntent]);
  const editLastMessage = useCallback(() => {
    if (!canRewind || rewindLive.get() || noRow || tr.loading || tr.error || composerLockedByHistory || reCtl?.inPlaceEdit?.targetId) return;
    dispatchReIntent({ kind: "edit_last" });
  }, [canRewind, rewindLive, noRow, tr.loading, tr.error, composerLockedByHistory, reCtl, dispatchReIntent]);
  const openArchivedBranch = useCallback(
    (ref: BranchRef) => new Promise<boolean>((resolve) => dispatchReIntent({ kind: "open_branch", ref, resolve })),
    [dispatchReIntent],
  );
  const mountRewindEdit = Boolean(
    reMounted || reIntent || composerLockedByHistory || (tr.tailBranches && tr.tailBranches.length > 0) || assistantInfo?.workspace_checkpoint_rewind ||
    outbox.some((e) => e.afterRewind) ||
    earlier.liveItems.some((it) => it.branch_group && it.branch_group.total > 1),
  );
  const editableLast = useMemo(() => hasEditableLastMessage(live.items, editInPlaceCap), [live.items, editInPlaceCap]);
  const onEditLastMessage = canRewind && !rewindOff && !noRow && !tr.loading && !tr.error && !composerLockedByHistory && !reCtl?.inPlaceEdit?.targetId && editableLast ? editLastMessage : undefined;
  const inPlaceEditActions = useMemo<ChatActions["inPlaceEdit"]>(() => (
    reCtl?.inPlaceEdit ?? (canRewind && !detached && !viewingHistory ? { start: startInPlaceEdit } : undefined)
  ), [reCtl?.inPlaceEdit, canRewind, detached, viewingHistory, startInPlaceEdit]);
  // the chat a forward comes from, read when Forward is picked (lib/forward.ts): a push does not draw every message again
  const forwardChat = useRef<{ session?: Session; title: string }>({ title });
  forwardChat.current = { session: rawSession ?? archivedHere ?? undefined, title };
  const forwardFrom = useCallback(
    (): ForwardChat => ({ mid, sid, assistant: Boolean(assistant), title: forwardChat.current.title, items: items.current, session: getSession(mid, sid) ?? forwardChat.current.session, machine: getState().machines.find((m) => m.id === mid)?.name }),
    [mid, sid, assistant],
  );
  const endPick = useCallback(() => setPicker(undefined), []);
  useModuleStates();
  const externalReviewOn = moduleOn("external-review");
  const [reviewShare, setReviewShare] = useState<{ open: boolean; draft?: ReviewDraftInput }>({ open: false });
  // one function for the chat's life, so the memoized Header does not draw again on every push
  const manageReviews = useCallback(() => setReviewShare({ open: true }), []);
  // a Persona conversation's side chat: its replies can go back to the conversation it was asked from (ReplyBar)
  const canSideQuestion = useStore((s) => canAskOnTheSide(session, s.features, s.assistant));
  const asideOf = session?.folded_as === "side" || (assistant && session && isAside(session)) ? session?.origin_ref || session?.folded_under : undefined;
  const asideMid = session?.folded_under_machine_id || mid;
  const asideMain = useStore((s) => Boolean(asideOf) && s.assistant?.main === asideOf);
  const asideTitle = useStore(() => (asideOf ? getSession(asideMid, asideOf)?.title ?? "" : ""));
  const parentChat = useMemo(() => (asideOf ? { draftKey: `${asideMid}/${asideOf}`, main: asideMain, title: asideTitle } : undefined), [asideOf, asideMid, asideMain, asideTitle]);
  const openSelectionSide = useCallback<NonNullable<ChatActions["sideQuestion"]>>((quote) => {
    const source = getSession(mid, sid);
    if (source) void openSideQuestion(source, quote).catch((error) => toast(errorText(error), "error"));
  }, [mid, sid]);
  const promoteSelectionSide = useCallback(() => {
    const source = getSession(mid, sid);
    if (source) void import("../../../lib/side-question-promote").then((m) => m.promoteSideQuestion(source)).catch((error) => toast(errorText(error), "error"));
  }, [mid, sid]);
  // Rewind identifies a prompt by target_item_id (or counting from the live end). A detached window cannot supply that, except
  // where any item can be named: then the confirmation opens and does the rewind.
  const rewind = useMemo<ChatActions["rewind"]>(() => (canRewind && (openRewindAt || !detached) && !viewingHistory ? {
    block: rewindLive,
    code: rewindCode,
    editInPlace: editInPlaceCap,
    assistant: isAssistantChat,
    open: openRewindAt,
    compact: narrowPage,
    run: (messageId, text, restore) => new Promise<void>((resolve, reject) => dispatchReIntent({ kind: "rewind_to", messageId, text, restore, resolve, reject })),
    checkpointPreview: (messageId, text, checkpoint) => dispatchReIntent({ kind: "preview_checkpoint_rewind", messageId, text, turn: checkpoint.turn, changed: checkpoint.changed }),
    checkpointFork: (turn: number) => {
      const current = getState().assistant;
      if (current?.workspace_checkpoint_rewind !== true) return;
      void import("../../chat/CheckpointForkDialog").then(
        (m) => m.openCheckpointForkDialog({
          mid, sid, turn,
          manager: session?.manager ?? mainCache?.manager,
          assistant: Boolean(assistant),
          rolesEnabled: current.collaboration_roles === true,
        }),
        (e: unknown) => toast(errorText(e), "error"),
      );
    },
  } : undefined), [canRewind, openRewindAt, narrowPage, detached, viewingHistory, rewindLive, rewindCode, editInPlaceCap, isAssistantChat, dispatchReIntent, mid, sid, session?.manager, mainCache?.manager, assistant]);
  const actions = useMemo<ChatActions>(
    () => ({
      draftKey,
      title,
      sourceManager: session?.manager ?? mainCache?.manager,
      canCompose,
      source: { mid, sid },
      sideQuestion: canSideQuestion ? openSelectionSide : undefined,
      // `now`: the message menu's Select messages (#9469), Forward to's chunk starts picking with it, showing nothing
      forward: (p: ForwardPick, now?: boolean) => openForward({ from: { chat: forwardFrom(), picks: [p] }, select: { first: p, start: setPicker }, now }),
      shareImage: (p: ForwardPick) => void import("./share-image").then(
        (m) => m.openShareMessage(forwardFrom(), p, {
          onPickInChat: () => openForward({ from: { chat: forwardFrom(), picks: [p] }, select: { first: p, start: setPicker }, now: true }),
        }),
        (e: unknown) => toast(errorText(e), "error"),
      ),
      shareSelection: (req) => void import("./share-image").then(
        (m) => {
          const from = forwardFrom();
          const onPickInChat = req.itemId
            ? () => {
              const latest = forwardFrom();
              const item = latest.items.find((it) => it.id === req.itemId);
              const seed: ForwardPick = {
                itemId: req.itemId!,
                text: item?.text ?? req.snapshot.plainText,
                isUser: req.role === "user",
                ts: item?.ts ?? (typeof req.ts === "string" ? req.ts : undefined),
              };
              openForward({ from: { chat: latest, picks: [seed] }, select: { first: seed, start: setPicker }, now: true });
            }
            : undefined;
          return m.openShareSelection(from, { ...req, onPickInChat });
        },
        (e: unknown) => toast(errorText(e), "error"),
      ),
      pick: picker,
      speaker: assistant ? persona.name : "Agent",
      images: () => items.current.filter((i) => i.kind === "image"),
      fork: canFork ? (itemId: string) => void forkAt(mid, sid, itemId, Boolean(assistant), session?.space, session?.manager) : undefined,
      assistant: Boolean(assistant),
      inPlaceEdit: inPlaceEditActions,
      viewingHistory,
      branchSwitchers: reCtl?.branchSwitchers,
      retrySendLabel: reCtl?.retrySendLabel,
      parent: parentChat,
      promoteSideQuestion: parentChat ? promoteSelectionSide : undefined,
      publishReview: ({ markdown, itemId }: { markdown: string; itemId?: string }) =>
        setReviewShare({ open: true, draft: { markdown, itemId, mid, sid, cwd: session?.cwd, defaultTitle: title } }),
    }),
    [parentChat, draftKey, title, session?.manager, session?.cwd, canSideQuestion, openSelectionSide, promoteSelectionSide, mainCache?.manager, canCompose, canFork, viewingHistory, inPlaceEditActions, reCtl?.branchSwitchers, reCtl?.retrySendLabel, mid, sid, assistant, persona.name, forwardFrom, picker],
  );
  const chat = useMemo<ChatActions>(() => ({ ...actions, history: live.history, rewind, publishReview: canPublishReview ? actions.publishReview : undefined }), [actions, live.history, rewind, canPublishReview]);
  // the assistant works on any computer, so its @ menu offers workspaces too
  const skillLauncher = usePickedLauncher(conversationKey(mid, sid));
  const legacyModel = usePickedModel(conversationKey(mid, sid));
  const assistantLauncher = useStore((s) => assistant ? s.assistant?.launcher : undefined);
  const skillEnvironment = JSON.stringify([session?.launcher, session?.model_pick, session?.pending_switch, session?.source_kind, assistantLauncher]);
  const mention = useMemo(() => ({ cwd: session?.cwd, self: draftKey, files: () => chatFiles(items.current), workspaces: Boolean(assistant),
    directions: assistant ? skillManager || true as const : undefined,
    repositories: assistant ? skillManager : undefined,
    roles: collaborationRoles ? skillManager || true as const : undefined,
    skills: { manager: skillManager, session: sid, launcher: assistant ? skillLauncher : undefined, environment: skillEnvironment, agent: !assistant },
  }), [session?.cwd, skillManager, draftKey, assistant, sid, skillLauncher, skillEnvironment, collaborationRoles]);
  const reviewSource = useMemo(() => ({ sid: session?.session_id, assistant: Boolean(assistant) }), [session?.session_id, assistant]);

  const deliveryEchoes = useCallback(() => [
    ...segs.flatMap((seg) => seg.user && !seg.user.injected ? [seg.user] : []),
    ...taggedSeen(live.items),
  ], [segs, live.items]);
  const unanswered = (p: Pending) => p.posting && !p.queueAccepted;
  const unheard = (p: Pending) => unanswered(p) && !messageOpen(mid, sid, p.id);
  const sentOf = (p: Pending): Sent => {
    // A handoff proves the Agent's queue had this send. Until then, an unanswered
    // POST that timed out or lost its listener needs the hub's exact ID.
    const timedOut = unanswered(p) && messageFeedback(mid, sid, p.id) === "unknown";
    const unconfirmed = !p.handoff && (unheard(p) || timedOut);
    return { ...pendingSent(p), idOnly: Boolean(p.waits || unconfirmed) };
  };
  const composerSent = () => pending.map(sentOf);
  useEffect(() => {
    if (ephemeral) {
      const echoed = new Set(deliveryEchoes().map((user) => user.client_msg_id));
      setVisitPending((rows) => rows.some((p) => echoed.has(p.id)) ? rows.filter((p) => !echoed.has(p.id)) : rows);
      return;
    }
    // what a reload interrupted, once the hub's first page can tell what went in (a cached page cannot),
    // and not before this chat is known: a restored bubble's Retry posts without passing through deliver
    if (live.firstRead && !refusedNoRow) restoreOutbox(mid, sid, pending.map((p) => p.id));
    observeMessageItems(mid, sid, live.items);
    const users = deliveryEchoes();
    users.forEach((user) => acknowledgeLaunch(mid, sid, user));
    settleOutbox(mid, sid, users, composerSent());
    // eslint-disable-next-line react-hooks/exhaustive-deps -- a transcript update supplies the delivery evidence
  }, [deliveryEchoes, live.firstRead, refusedNoRow]);

  // Reconcile visible sending bubbles before paint so the reply moves to its saved turn with the echo.
  useLayoutEffect(() => {
    if (ownOutbox.length) settleOutbox(mid, sid, deliveryEchoes(), composerSent());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deliveryEchoes, live.firstRead, refusedNoRow, ownOutbox]); // ownOutbox: a receipt can come after the transcript
  // Only a transcript update answers this page's own sends: at any other change (another message's outbox entry), an
  // earlier message with the same words would take the new one's bubble and hide that its send failed.
  useLayoutEffect(() => {
    if (!pending.length) return;
    const untied = new Map<string, string | undefined>();
    const shown = echoed(pending, deliveryEchoes(), sentOf, claimedLines(mid, sid), (p, user) => {
      if (user.client_msg_id !== p.id) untied.set(p.id, user.id);
      if (!user.id) return;
      if (p.recovery) {
        p.recovery.inputId = user.id;
        (recoveryScope.echoes ??= new Set()).add(user.id);
      } else if (user.id === lastSeg?.user?.id) {
        // The initial message of a newly launched chat still uses empty-turn recovery.
        emptyVerifyRef.current.workingUser = user.id;
      }
    });
    for (const p of pending) if (outboxWentIn(p.id)) shown.add(p); // another view of this chat had it, and its line
    if (!shown.size) return;
    const drop = new Set([...shown].map((p) => p.id));
    const key = outboxKey(mid, sid);
    for (const p of shown) {
      if (unanswered(p) && untied.has(p.id) && !(p.handoff && unheard(p))) keepInChat(mid, sid, pendingRecord(p), untied.get(p.id));
      else {
        discardOutbox(mid, sid, p.id); // a copy another view of this chat brought back
        forgetOutgoing(key, p.id);
        settleMessageEcho(mid, sid, p.id);
      }
    }
    setPending((ps) => ps.filter((p) => !drop.has(p.id)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deliveryEchoes, live.firstRead, refusedNoRow]);

  // Reconcile accepted sends past SENT_GRACE_MS even when the transcript is quiet. Queue reconciliation runs in a
  // layout effect before this timer, so a queue projection can claim a send at the deadline. Slash commands fast-settle,
  // while ordinary user messages degrade into an unconfirmed outbox bubble (Check / Copy / Resend / Delete) instead of
  // vanishing silently until the transcript echoes them, the user removes them, or FAILED_RETENTION_MS expires.
  useEffect(() => {
    const deadlines = [
      ...expiringPending.map((e) => (e.acceptedAt ?? e.at) + SENT_GRACE_MS),
      ...outbox.filter((e) => e.state === "sent" && !e.queued).map((e) => (e.acceptedAt ?? e.at) + SENT_GRACE_MS),
      ...outbox.filter((e) => e.state === "failed" || e.queued).map((e) => e.at + FAILED_RETENTION_MS),
    ];
    if (!deadlines.length) return;
    const timer = setTimeout(() => {
      settleOutbox(mid, sid, []);
      const now = Date.now();
      const timedOut = expiringPending.filter((p) => now - (p.acceptedAt ?? p.at) >= SENT_GRACE_MS);
      if (!timedOut.length) return;
      const key = outboxKey(mid, sid);
      const drop = new Set<string>();
      for (const p of timedOut) {
        drop.add(p.id);
        const images = p.images ?? [];
        if (isFastSettleCommand({ text: p.raw, images })) {
          forgetOutgoing(key, p.id);
        } else {
          degradePendingToUnconfirmed(mid, sid, {
            id: p.id, text: p.raw, images, at: p.at, acceptedAt: p.acceptedAt,
            launcher: p.launcher, model: p.model,
            editGroupId: p.meta?.editGroupId,
            reuseImagesFromItemId: p.meta?.reuseImagesFromItemId,
            afterRewind: p.meta?.afterRewind,
          }, undefined, p.handoff);
        }
      }
      setPending((ps) => ps.filter((p) => !drop.has(p.id)));
    }, Math.max(0, Math.min(...deadlines) - Date.now()));
    return () => clearTimeout(timer);
  }, [mid, sid, assistant, expiringPending, outbox]);

  // A Stop can cancel an accepted send before the model reads it. Its queue row then becomes a Cancelled bubble here,
  // without waiting for the deadline above.
  const acceptedSends = useMemo<AcceptedSend[]>(() => [
    ...pending.filter((p) => !p.waits && !p.removing).map((p) => ({ ...pendingRecord(p), posting: p.posting, queueing: p.queueing || p.queued })),
    ...outbox.filter((e) => e.state === "sent" && !e.wordsOnly && !pending.some((p) => p.id === e.id)).map((e) => ({ ...e, queueing: Boolean(e.queued) })),
  ], [pending, outbox]);
  const recheckSends = useCancelledSends({ mid, sid, state, sends: acceptedSends, onCancelled: (id, patch) => {
    const send = pending.find((p) => p.id === id) ?? outbox.find((e) => e.id === id && e.state === "sent");
    if (!send) return;
    noteRecoveryWithdrawal(recoveryScope, [id]);
    settleMessageWithdrawn(mid, sid, [id]);
    degradePendingToUnconfirmed(mid, sid, "raw" in send ? pendingRecord(send) : send, patch);
    setPending((ps) => ps.filter((p) => p.id !== id));
  } });

  // A message of this tab's that Claude Code took back before answering it (#24231): the chat no longer draws it
  // (lib/turns.ts), its send settled above by its client_msg_id, and its words, pictures and attachments go back into
  // this composer, once, while it is still the newest message here. Only the tab that sent it does this
  // (lib/own-sends.ts); not before the hub's first page, as a cached one may not have the messages after it.
  useEffect(() => {
    if (ephemeral || !live.firstRead || !session || !canCompose) return;
    const chat = `${mid}/${sid}`;
    const newest = (items: Item[]) => {
      const back = withdrawnOwnSend(chat, items);
      // a message sent from here after it, not in the transcript yet, is the newest one now
      const later = back && [...pendingRef.current, ...(getState().outbox[outboxKey(mid, sid)] ?? [])].some((p) => p.id !== back.send.id && p.at > back.send.at);
      return later ? undefined : back;
    };
    if (!newest(live.items)) return;
    void import("../../chat/queue-restore").then((m) => {
      const back = newest(itemsNow.current);
      if (back && claimRestore(chat, back.send.id)) return m.restoreWithdrawn(draftKey, session, back);
    }).catch(() => {}); // a module that did not load claimed nothing: the next look tries again
  }, [live.items, live.firstRead, session, canCompose, mid, sid, draftKey]);

  // seen: on open, when the page comes back to the front, and whenever a turn ends while it is on screen (lib/store.ts
  // viewSession). Background activity is a read-only audit view, not another look at the main timeline.
  const [activityOpen, setActivityOpen] = useState(false);
  const [activityFocus, setActivityFocus] = useState<{ itemId: string; fold?: Item; nonce: number } | null>(null);
  // A narrow menu owns a Back entry. Let its close settle before the activity sheet takes that entry over; opening in
  // the same menu-item call can close the new sheet again (back-close's one-tick hand-off).
  const openActivity = useCallback(() => {
    requestAnimationFrame(() => requestAnimationFrame(() => setActivityOpen(true)));
  }, []);
  useEffect(() => viewSession(mid, sid), [mid, sid]);

  // what came in over the WebSocket after the chat subscribed: the agent's words among it fade in (contract §3); the
  // first page, older pages and unfolded ranges come over HTTP and do not. Outside React (fresh-words.ts): a new reply
  // renders its own words, not every exchange; added before the transcript renders it, so its words mount fading.
  useEffect(() => {
    resetFreshWords(mid, sid);
    const off = listenSession(mid, sid, { items: (e) => addFreshWords(mid, sid, freshWords(items.current, e.items ?? [])) });
    return () => {
      off();
      resetFreshWords(mid, sid);
    };
  }, [mid, sid]);

  // ── scrolling (lib/disclosure.ts "following the end"): the end stays in view until the reader scrolls away from it;
  // older pages landing above keep the view still ──
  const scroller = useRef<HTMLDivElement>(null);
  // the element itself, for the effects that listen on it: once the session arrives the page's frame can change (a
  // terminal to switch to) and React then draws the chat in another element, so listeners left on the first one stop
  // following the end (an agent's page opened by its address did not keep its live text in view, #1309)
  const [scrollEl, setScrollEl] = useState<HTMLDivElement | null>(null);
  useChatScrollbar(scrollEl);
  const scrollRef = useCallback((el: HTMLDivElement | null) => {
    scroller.current = el;
    if (el) setScrollEl(el);
  }, []);
  const virtualRef = useRef<VirtualTranscriptController | null>(null);
  const widthBucket = useWidthBucket(scrollEl);
  const rowSwap = useRef<RowSwap>({});
  // A view here is its height and the reach where older turns load by themselves (`canAutoLoadEarlier`).
  viewsDown.current = (block) => {
    const el = scroller.current, line = `seg:${block}`;
    const top = virtualRef.current ? virtualRef.current.offsetOfLine(line) : chatLineRow(el, line)?.getBoundingClientRect().top;
    return el && top !== undefined ? top / (el.clientHeight + EARLIER_REACH) : undefined;
  };
  const semanticAnchor = useRef<SemanticAnchor | null>(null);
  const decisionScroll = useRef<DecisionScroll>(null);
  const scrollWriter = useRef(createScrollWriterState(0));
  const setScrollTop = useCallback((el: HTMLElement, nextTop: number) => writeScrollTop(el, nextTop, scrollWriter.current), []);
  // the jump's smooth scroll running: its first frames, a few px off the end, do not start following again
  const jumping = useRef(0);
  const [away, setAway] = useState(false);
  // A row a jump brought into view (the rail, a search hit, a comment): it stays `at` px under the view's top while what
  // is around it settles (pictures coming in, exchanges drawn for the first time). Held while the view moves and a
  // moment after; the reader scrolling, or the view going to the end, lets it go.
  const landing = useRef<{ row: Element | Range; at: number; quiet: number } | null>(null);
  const holdLanding = useCallback((ms: number) => {
    const l = landing.current;
    if (!l) return;
    clearTimeout(l.quiet);
    l.quiet = window.setTimeout(() => {
      if (landing.current !== l) return;
      landing.current = null;
      if (scrollMode.current === "landing_target" && !atEnd.current) scrollMode.current = "reading";
    }, ms);
  }, []);
  const land = useCallback((row: Element | Range, at: number) => {
    clearTimeout(landing.current?.quiet);
    landing.current = { row, at, quiet: 0 };
    if (!atEnd.current) scrollMode.current = "landing_target";
    holdLanding(1200);
  }, [holdLanding]);
  const lit = useRef<{ el: HTMLElement; timer: number; lineId?: string } | null>(null);
  const unlight = useCallback(() => {
    if (!lit.current) return;
    clearTimeout(lit.current.timer);
    lit.current.el.removeAttribute("data-search-hit");
    if (lit.current.lineId) virtualRef.current?.unpinLine(lit.current.lineId);
    lit.current = null;
  }, []);
  const lightRow = useCallback((el: HTMLElement) => {
    unlight();
    const ring = (el.matches("[data-user-bubble]") && el.querySelector<HTMLElement>("[data-hit-target]")) || el;
    void ring.getBoundingClientRect(); // picking the same row restarts the highlight
    ring.setAttribute("data-search-hit", "");
    const lineId = ring.closest<HTMLElement>("[data-line]")?.dataset.line;
    if (lineId) virtualRef.current?.pinLine(lineId);
    lit.current = { el: ring, timer: window.setTimeout(unlight, HIT_MS), lineId };
  }, [unlight]);
  // a smooth jump on its way (glide.ts): it reads where to go each frame, and the ResizeObserver leaves the view to it
  const gliding = useRef<(() => void) | null>(null);
  const stopGlide = useCallback(() => {
    const wasGliding = Boolean(gliding.current);
    gliding.current?.();
    gliding.current = null;
    return wasGliding;
  }, []);
  // A pick owns its landing through every page, fold and animation frame. The page read itself is shared.
  const navigation = useRef(0);
  const pendingTarget = useRef<string>(undefined);
  const railRead = useRef<AbortController | null>(null);
  const anchor = useRef<(ScrollAnchor & { el: Element; quiet: number }) | null>(null);
  const unfoldResume = useRef(0);
  const clearDisclosureAnchor = useCallback(() => {
    clearTimeout(unfoldResume.current);
    unfoldResume.current = 0;
    if (anchor.current) {
      clearTimeout(anchor.current.quiet);
      anchor.current = null;
    }
    if (scrollMode.current === "disclosure_anchored") {
      scrollMode.current = atEnd.current ? "following" : "reading";
    }
  }, []);
  // Keep a return position once per conversation opening. A direct message or source link takes priority.
  const sessionKey = `${mid}/${sid}`;
  const directionKey = isNonMainAssistant && !embedded && !chrome
    ? JSON.stringify([cache?.scope, cache?.manager ?? skillManager, sessionKey]) : undefined;
  const targetOnOpen = useMemo(() => landAt || peekJump(mid, sid), [mid, sid, landAt]);
  const opensAtMessage = Boolean(targetOnOpen || findSource);
  const kept = useRef<{ key: string; place?: ReadingPlace; offer?: ReadingPlace; back?: boolean; floor?: number; lastId?: string }>({ key: "" });
  if (kept.current.key !== sessionKey) {
    const saved = assistant && !embedded && !opensAtMessage ? chatPlaceIn() : undefined;
    const remembered = directionKey && !opensAtMessage ? directionPlaces.get(directionKey) : undefined;
    const place = saved?.end ? undefined : saved?.line ? { line: saved.line, offset: saved.offset } : remembered;
    const offer = (isPersistentAssistant || Boolean(remembered)) && mainChatReturnPosition() === "latest";
    const back = Boolean(place && !offer);
    kept.current = {
      key: sessionKey, place: offer ? undefined : place, offer: offer ? place : undefined, back,
      floor: remembered?.floor, lastId: remembered?.lastId,
    };
    if (back) {
      atEnd.current = false;
      scrollMode.current = "reading";
    }
  }
  const [dismissedPlace, setDismissedPlace] = useState<ReadingPlace>();
  const returnPlace = !opensAtMessage && kept.current.offer !== dismissedPlace ? kept.current.offer : undefined;
  const dismissReturnPlace = useCallback(() => {
    if (kept.current.offer) setDismissedPlace(kept.current.offer);
  }, []);
  const keptLateTimer = useRef(0);
  const clearKeptPlace = useCallback(() => {
    clearTimeout(keptLateTimer.current);
    keptLateTimer.current = 0;
    kept.current.place = undefined;
  }, []);
  // After a history told anew: the reader's item under its new name, until its row is drawn and held (`landCarried`).
  const carriedTo = useRef<FindCarried | null>(null);
  const cancelNavigation = useCallback((opts?: { keepPlace?: boolean }) => {
    navigation.current++;
    pendingTarget.current = undefined;
    railRead.current?.abort();
    railRead.current = null;
    stopGlide();
    clearTimeout(jumping.current);
    jumping.current = 0;
    clearTimeout(landing.current?.quiet);
    landing.current = null;
    carriedTo.current = null;
    clearDisclosureAnchor();
    if (!opts?.keepPlace) clearKeptPlace();
    if (scrollMode.current === "jumping_to_end" || scrollMode.current === "landing_target") {
      scrollMode.current = atEnd.current ? "following" : "reading";
    }
  }, [stopGlide, clearDisclosureAnchor, clearKeptPlace]);
  const keptBoundary = useRef<{ key: string; history?: string; floor?: number }>(undefined);
  useLayoutEffect(() => {
    const prev = keptBoundary.current;
    keptBoundary.current = { key: sessionKey, history: live.history, floor: live.clearFloorSeq };
    if (live.clearFloorSeq === undefined || prev?.key === sessionKey && prev.history === live.history && prev.floor === live.clearFloorSeq) return;
    // Returning after an earlier clear is safe within the same boundary. A new clear still cancels the return.
    if (kept.current.floor === live.clearFloorSeq && (prev?.key !== sessionKey || !prev.history)) return;
    if (prev?.key === sessionKey && prev.history && !opensAtMessage) cancelNavigation();
    clearKeptPlace();
    kept.current.offer = undefined;
    kept.current.back = false;
    readingAnchor.current = null;
    dropChatPlace();
  }, [sessionKey, live.history, live.clearFloorSeq, opensAtMessage, cancelNavigation, clearKeptPlace]);
  const [feedNavigation, setFeedNavigation] = useState<string>();
  const prioritizeFeedHistory = useCallback(() => {
    if (isMain) setFeedNavigation(sessionKey);
  }, [isMain, sessionKey]);
  const beginNavigation = useCallback(() => {
    prioritizeFeedHistory();
    dismissReturnPlace();
    kept.current.place = undefined;
    cancelNavigation();
    const run = navigation.current;
    return () => navigation.current === run;
  }, [cancelNavigation, dismissReturnPlace, prioritizeFeedHistory]);
  // Keep the requested destination through StrictMode's effect replay, including a forwarded original.
  // Keep cancelNavigation scoped to session changes so clearing `?at=` never aborts an active landing or jump.
  useLayoutEffect(() => () => cancelNavigation({ keepPlace: true }), [mid, sid, cancelNavigation]);
  useLayoutEffect(() => {
    takeJump(mid, sid);
    if (targetOnOpen) pendingTarget.current = targetOnOpen;
  }, [mid, sid, targetOnOpen]);
  useEffect(() => {
    if (away || detached) void preloadGlide();
  }, [away, detached]);
  const startGlide = useCallback((sc: HTMLElement, aim: () => number, onDone: () => void, options?: GlideOptions) => {
    if (cachedGlide) {
      gliding.current = cachedGlide(sc, aim, onDone, options);
      return;
    }
    let cancelled = false;
    let stopInner: (() => void) | null = null;
    const handle = () => {
      cancelled = true;
      stopInner?.();
    };
    gliding.current = handle;
    void preloadGlide().then((fn) => {
      if (cancelled || !sc.isConnected || gliding.current !== handle) return;
      stopInner = fn(sc, aim, () => {
        if (!cancelled && gliding.current === handle) onDone();
      }, options);
    }, () => {
      if (!cancelled && gliding.current === handle) {
        gliding.current = null;
        setScrollTop(sc, aim());
        onDone();
      }
    });
  }, [setScrollTop]);
  const glideTo = useCallback((aim: () => number) => {
    const sc = scroller.current;
    stopGlide();
    if (!sc) return;
    if (scrollBehavior() === "auto") setScrollTop(sc, aim());
    else startGlide(sc, aim, () => (gliding.current = null), {
      onWrite: (top) => {
        scrollWriter.current.lastTop = top;
      },
    });
  }, [stopGlide, setScrollTop, startGlide]);
  // something came in since the reader left the end: the pill says "New messages"
  const [newSince, setNewSince] = useState(false);
  const readingAnchor = useRef<ReadingAnchor | null>(null);
  useLayoutEffect(() => {
    if (!directionKey) return;
    const opening = kept.current;
    return () => {
      const anchor = readingAnchor.current;
      const place = opening.place ?? (anchor?.session === sessionKey ? anchor : undefined);
      if (!place) directionPlaces.delete(directionKey);
      else directionPlaces.set(directionKey, {
        line: place.line, offset: place.offset, floor: keptBoundary.current?.floor, lastId: opening.lastId,
      });
    };
  }, [directionKey, sessionKey]);
  const captureReadingAnchor = useCallback((el: HTMLDivElement | null) => {
    if (!el || atEnd.current) {
      readingAnchor.current = null;
      semanticAnchor.current = null;
      return;
    }
    const viewTop = el.getBoundingClientRect().top;
    const scrollTop = el.scrollTop;
    const locator = virtualRef.current;
    let line: string | undefined;
    let contentTop: number | undefined;
    if (locator) {
      // Windowed rows: pick the row crossing the view top in the virtualizer's content coordinates, not from a DOM
      // transform that can still lag a measurement commit.
      for (const node of el.querySelectorAll<HTMLElement>("[data-line]")) {
        const id = node.dataset.line;
        if (!id) continue;
        const rect = node.getBoundingClientRect();
        if (!(rect.height > 0)) continue;
        // The slot cache is authoritative; a row missing from it (a commit in flight) must not be placed from a DOM
        // transform that can lag a whole page behind.
        const top = locator.offsetOfLine(id);
        if (top === undefined) continue;
        if (top + rect.height > scrollTop + 0.5) {
          line = id;
          contentTop = top;
          break;
        }
      }
    } else {
      const v = firstLineInView(el);
      line = v.line;
      if (line) contentTop = v.offset + scrollTop;
    }
    // A windowed transcript can briefly show only non-line rows (feed notices, cards carry no data-line): keep the
    // last anchor on a real exchange rather than dropping it, moved by any scroll since it was captured, until the
    // virtualizer mounts exchange rows again.
    if (!line || contentTop === undefined) {
      const saved = readingAnchor.current;
      if (saved?.session === sessionKey) {
        const moved = scrollTop - (saved.contentTop - saved.offset);
        if (moved) {
          saved.offset = saved.contentTop - scrollTop;
          if (saved.block) saved.block.offset -= moved;
        }
      }
      const semantic = semanticAnchor.current;
      if (semantic?.sessionKey === sessionKey) {
        const moved = scrollTop - semantic.scrollTop;
        if (moved) {
          semantic.offset -= moved;
          semantic.scrollTop = scrollTop;
        }
      }
      return;
    }
    const row = chatLineRow(el, line);
    let block: ReadingBlock | undefined;
    if (row) {
      const rowDomTop = row.getBoundingClientRect().top;
      const blocks = [...row.querySelectorAll<HTMLElement>(REPLY_BLOCK)];
      const viewBottom = scrollTop + el.clientHeight;
      for (let index = 0; index < blocks.length; index++) {
        const element = blocks[index]!;
        const rect = element.getBoundingClientRect();
        if (!rect.height || !element.textContent) continue;
        const top = contentTop + (rect.top - rowDomTop);
        if (top >= viewBottom) break;
        if (top + rect.height > scrollTop) {
          block = { element, text: element.textContent, index, offset: top - scrollTop };
          break;
        }
      }
    }
    // Locate the reader before a resize. A late attachment can push the question back
    // into view even though the reader had already scrolled past it.
    const question = !block && row?.querySelector("[data-user-bubble]");
    const readingQuestion = !!question && question.getBoundingClientRect().bottom > viewTop;
    readingAnchor.current = { session: sessionKey, line, offset: contentTop - scrollTop, contentTop, block, readingQuestion };
    semanticAnchor.current = captureSemanticAnchor(row, readingAnchor.current, scrollTop);
  }, [sessionKey]);
  // A scroll that keeps something in place is not the reader's: the anchors go on from here. A window takes them anew at
  // every commit; rows drawn whole only when the browser tells of the scroll, and a window can take over before.
  const moveView = useCallback((el: HTMLDivElement, top: number) => {
    setScrollTop(el, top);
    if (!virtualRef.current) captureReadingAnchor(el);
  }, [captureReadingAnchor, setScrollTop]);
  const keepReadingRow = useCallback((el: HTMLDivElement, row: HTMLElement, saved: ReadingAnchor, viewTop: number, changes: readonly SizeChange[] = []) => {
    // Compare content coordinates so a scroll that precedes its browser event is kept. A windowed row's content top
    // comes from the virtualizer's slot cache: while rows are being measured the DOM transform can lag one commit
    // behind the cache, and compensating by the stale rect would lose that delta.
    const rowTop = row.getBoundingClientRect().top;
    const slot = virtualRef.current?.offsetOfLine(saved.line);
    const contentTop = slot ?? (rowTop - viewTop + el.scrollTop);
    const beforeRow = contentTop - saved.contentTop;
    // How far the reader scrolled since this anchor was captured/updated: `contentTop - offset` is the scrollTop the
    // anchor was taken at. Compensation absorbs layout changes only, never this reader movement.
    const readerMoved = el.scrollTop - (saved.contentTop - saved.offset);
    const block = saved.block && currentReplyBlock(row, saved.block);
    let shift: number;
    let movement = 0;
    let blockContentTop: number | undefined;
    if (saved.block && block) {
      // The row's top stays put when work folds inside it. Restore the paragraph's screen offset
      // from where Chromium put the viewport, including when it has already clamped the old position.
      if (slot === undefined) {
        movement = readerScrollDelta(el, scrollWriter.current.lastTop, el.scrollHeight);
        shift = block.getBoundingClientRect().top - viewTop - saved.block.offset + movement;
      } else {
        movement = readerMoved;
        blockContentTop = slot + (block.getBoundingClientRect().top - rowTop);
        shift = blockContentTop - el.scrollTop - saved.block.offset + movement;
      }
      saved.block.element = block;
    } else {
      saved.block = undefined;
      // Rows without rich reply blocks still use the measured resize of partially visible content.
      // Rendering Markdown can shrink the answer while the question is still at the
      // top of the viewport. That resize is entirely below the reading position.
      const withinView = changes.length && !saved.readingQuestion
        ? shiftAbove(changes.filter((change) => change.top >= rowTop), viewTop + beforeRow) : 0;
      shift = beforeRow + withinView;
    }
    const moved = Math.abs(shift) >= 0.5;
    if (moved) setScrollTop(el, el.scrollTop + shift);
    else if (!block) return;
    saved.contentTop = contentTop;
    saved.offset = contentTop - el.scrollTop;
    // A windowed row's paragraph offset follows the scrollTop just settled (layout and reader movement included).
    if (slot !== undefined && saved.block && blockContentTop !== undefined) saved.block.offset = blockContentTop - el.scrollTop;
    // A plain reply can become rich during this resize. Capture its paragraph now: an
    // attachment can arrive before the scroll event for the compensation is delivered.
    // Also account for any reader movement the write absorbed.
    if (moved && (movement || (!block && slot === undefined && changes.length))) captureReadingAnchor(el);
  }, [captureReadingAnchor, setScrollTop]);
  const follow = useCallback((on: boolean) => {
    atEnd.current = on;
    setAway(!on);
    if (on) {
      clearDisclosureAnchor();
      scrollMode.current = "following";
      setNewSince(false);
      clearTimeout(landing.current?.quiet);
      landing.current = null;
      readingAnchor.current = null;
    } else {
      first.current = false;
      scrollMode.current = landing.current ? "landing_target" : anchor.current ? "disclosure_anchored" : "reading";
      captureReadingAnchor(scroller.current);
    }
  }, [captureReadingAnchor, clearDisclosureAnchor]);
  useLayoutEffect(() => {
    if (!withdrawnQueuedIds?.length) return;
    settleMessageWithdrawn(mid, sid, withdrawnQueuedIds);
    const key = outboxKey(mid, sid);
    const withdrawn = new Set(withdrawnQueuedIds.map((id) => id.trim().toLowerCase()).filter(Boolean));
    if (!withdrawn.size) return;
    noteRecoveryWithdrawal(recoveryScope, withdrawn);
    for (const id of withdrawnQueuedIds) {
      discardOutbox(mid, sid, id);
      forgetOutgoing(key, id);
    }
    for (const entry of ownOutbox) {
      if (withdrawn.has(entry.id.toLowerCase())) {
        discardOutbox(mid, sid, entry.id);
        forgetOutgoing(key, entry.id);
      }
    }
    setPending((ps) => removeWithdrawnQueuedIds(ps, withdrawnQueuedIds));
  }, [withdrawnQueuedIds, mid, sid, ownOutbox, recoveryScope]);
  useLayoutEffect(() => {
    const now = Date.now();
    const { promotedIds } = promoteDequeuedToHandoff(pending, ownQueued, now, withdrawnQueuedIds, incompleteQueue);
    if (!promotedIds.length) return;
    setPending((ps) => promoteDequeuedToHandoff(ps, ownQueued, now, withdrawnQueuedIds, incompleteQueue).nextPending);
    const key = outboxKey(mid, sid);
    const echoes: (() => boolean)[] = [];
    for (const id of promotedIds) {
      const entry = pending.find((p) => p.id === id);
      acceptOutgoing(key, id, now, { queued: false });
      const echoed = resumeMessageHandoff(mid, sid, id, entry?.raw);
      if (echoed) echoes.push(echoed);
    }
    if (echoes.length) live.catchUp?.(() => echoes.every((echoed) => echoed()), { canRead: () => true });
    if (atEnd.current) follow(true);
  }, [pending, ownQueued, withdrawnQueuedIds, incompleteQueue, mid, sid, follow, live.catchUp]);

  // Authoritative dequeue of restored confirmed-queued outbox entries (#44284): hand off cleanly without waiting on a
  // stale send timestamp when the turn is still running, or trigger immediate receipt/transcript reconciliation when idle.
  useLayoutEffect(() => {
    if (!dequeuedRestoredIds.length) return;
    const now = Date.now();
    const active = state === "working" || state === "needs_you";
    const echoes: (() => boolean)[] = [];
    for (const id of dequeuedRestoredIds) {
      const entry = outbox.find((e) => e.id === id);
      if (!entry) continue;
      releaseQueuedOutbox(mid, sid, id, active ? { acceptedAt: now } : undefined);
      if (active) {
        const echoed = resumeMessageHandoff(mid, sid, id, entry.text);
        if (echoed) echoes.push(echoed);
      } else {
        void checkOutbox(mid, sid, id);
      }
    }
    if (echoes.length) live.catchUp?.(() => echoes.every((echoed) => echoed()), { canRead: () => true });
    else live.catchUp?.(() => dequeuedRestoredIds.every((id) => !outboxEntry(mid, sid, id)), { canRead: () => true });
    if (active && atEnd.current) follow(true);
  }, [dequeuedRestoredIds, outbox, state, mid, sid, follow, live.catchUp]);

  // Automatic bounded read-only reconciliation for restored confirmed-queued rows awaiting an authoritative queue
  // snapshot (#44284, #44398). Offline time pauses the wait budget instead of degrading before reconnect; transient
  // missing-row lookups (`detailMissing`) preserve evidence while retries run and only terminal deletion clears early.
  const queueReconcileWait = useRef<{ key: string; wait: QueueRestoreWaitState }>({
    key: draftKey,
    wait: resetQueueRestoreWait(),
  });
  const unverifiedRestoredIds = useMemo(() => unverifiedRestored.map((e) => e.id), [unverifiedRestored]);
  const unverifiedRestoredKey = unverifiedRestoredIds.join("\n");
  const terminalDeleted = Boolean(rawSession?.deleted || conversationDeleted(mid, sid));
  useEffect(() => {
    if (queueReconcileWait.current.key !== draftKey) {
      queueReconcileWait.current = { key: draftKey, wait: resetQueueRestoreWait() };
    }
    if (!unverifiedRestored.length || (queueUnverified && !terminalDeleted)) {
      queueReconcileWait.current.wait = resetQueueRestoreWait();
      return;
    }
    if (terminalDeleted) {
      queueReconcileWait.current.wait = resetQueueRestoreWait();
      for (const id of unverifiedRestoredIds) {
        releaseQueuedOutbox(mid, sid, id, { degrade: true });
        void checkOutbox(mid, sid, id);
      }
      return;
    }
    const now = Date.now();
    const { next, remainingMs } = syncQueueRestoreWait(queueReconcileWait.current.wait, {
      active: true,
      online,
      now,
    });
    queueReconcileWait.current.wait = next;
    if (!online || remainingMs === null) return;
    const timers: ReturnType<typeof setTimeout>[] = [];
    timers.push(setTimeout(() => {
      for (const id of unverifiedRestoredIds) {
        releaseQueuedOutbox(mid, sid, id, { degrade: true });
        void checkOutbox(mid, sid, id);
      }
      live.catchUp?.(() => unverifiedRestoredIds.every((id) => !outboxEntry(mid, sid, id)), { canRead: () => true });
    }, remainingMs));
    if (!queueSnapshotAuthoritative) {
      let elapsed = 0;
      for (const delay of QUEUE_RESTORE_RETRY_MS) {
        elapsed += delay;
        if (elapsed >= remainingMs) break;
        timers.push(setTimeout(() => {
          if (document.visibilityState === "visible") void retryDetail();
        }, elapsed));
      }
    }
    return () => { for (const timer of timers) clearTimeout(timer); };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- bounded timers follow the active unverified id set and connectivity
  }, [draftKey, unverifiedRestoredKey, terminalDeleted, queueUnverified, online, queueSnapshotAuthoritative, mid, sid, retryDetail, live.catchUp]);
  const dragging = useRef(false);
  const pointerButtons = useRef<number | undefined>(undefined);
  const firstLiveSeq = earlier.liveItems[0]?.seq ?? Infinity;
  const hasStretches = Boolean(earlier.host);
  const historyScope = `${sessionKey}/${windowKey ?? 0}`;
  const historyNow = tr.history ?? "";
  const scopeNow = useRef({ scope: historyScope, history: historyNow });
  scopeNow.current = { scope: historyScope, history: historyNow };
  readingItems.current = () => {
    const at = semanticAnchor.current;
    if (atEnd.current || detached || scrollMode.current === "jumping_to_end" || at?.sessionKey !== sessionKey) return undefined;
    const line = linesNow.current.find(({ id }) => id === at.segmentId), ids = [...(at.itemId ? [at.itemId] : []), ...(line ? lineItemIds(line) : [])];
    return ids.length ? ids : undefined;
  };
  const landCarried = useCallback((el: HTMLDivElement) => {
    const to = carriedTo.current?.(el);
    if (!to) return;
    carriedTo.current = null;
    if (!to.row) return;
    land(to.row, to.at);
    if (Math.abs(to.off) >= 0.5) setScrollTop(el, el.scrollTop + to.off);
    captureReadingAnchor(el); // as many turns as before leave the scroll where it was: no event tells of the new names
  }, [land, setScrollTop, captureReadingAnchor]);
  const settledHistory = useRef<{
    el: HTMLDivElement; session: string; scope: string; history: string; replaceEpoch: number; reconcileEpoch: number;
    front: ReturnType<typeof visibleHistoryFront>; items: Item[]; assistantLines: readonly DisplayLine[]; height: number;
    /** A page of the hub's has been the newest one here, not just a saved copy or a fallback page. */
    hub: boolean;
  } | null>(null);
  const restoreReadingAnchor = useCallback((el: HTMLDivElement, viewTop: number, changes?: SizeChange[]) => {
    const settled = settledHistory.current;
    const saved = readingAnchor.current;
    const row = scrollMode.current === "reading" && settled?.el === el &&
      saved?.session === settled.session && (saved.block || settled.assistantLines !== NO_DISPLAY_LINES) &&
      chatLineRow(el, saved.line);
    if (!saved || !row) return false;
    // A windowed exchange anchors by its cache-coordinate semantic row/item (semanticAnchor): that is accurate even
    // while the virtualizer's transforms lag a measurement. This DOM anchor is used only for a reply block inside the
    // exchange (a paragraph the semantic row/item anchor cannot see inside).
    if (!saved.block && virtualRef.current?.offsetOfLine(saved.line) !== undefined) return false;
    keepReadingRow(el, row, saved, viewTop, changes);
    return true;
  }, [keepReadingRow]);
  const suppressAutoEarlier = useRef(false);
  // The reader-move listener is registered once and closes over the first render's loader; this ref always points at
  // the latest loadEarlierNearTop so a gesture on a view that never scrolls pages with current transcript state.
  const loadEarlierNearTopRef = useRef<(scrollingUp?: boolean) => void>(() => {});
  // True while the current suppressAutoEarlier lock was armed by a history rewrite because the replacement page
  // painted a rendered surface (timeline row, pending/outbox bubble or error banner). The zero-surface recovery effect
  // releases this rewrite-origin marker if those surfaces all disappear in a later frame while older history remains.
  // Reader gestures clear only suppressAutoEarlier; they never clear this marker, so a light tap on the last temporary
  // surface cannot cancel the recovery. It is reset on session-key switch, by a rewrite with no visible surface, or by
  // the recovery paging itself (#25188).
  const rewriteGuardArmed = useRef(false);
  // A phone pull-down on a non-scrollable short page pages at most once per touch gesture; reset on touch start/end.
  const touchPullEarlierFired = useRef(false);
  type EarlierRead = {
    el: HTMLDivElement; scope: string; history: string; readers: number; pages: Set<symbol>;
  };
  const earlierRead = useRef<EarlierRead | null>(null);
  const matchEarlierRead = (el: HTMLDivElement, { scope, history }: { scope: string; history: string }) => {
    const a = earlierRead.current;
    if (!a || a.el !== el || a.scope !== scope || (a.history && history && a.history !== history)) return null;
    if (!a.history && history) a.history = history;
    return a;
  };
  const projectedPages = useRef<(symbol | undefined)[]>([]);
  const loadWithScrollAnchor = useCallback(async (load: () => Promise<symbol | undefined>) => {
    const el = scroller.current;
    if (!el) { await load(); return; }
    // Scroll, search and the rail may all wait for the same page. Track it through projection even
    // when one caller finishes early.
    const cur = scopeNow.current;
    const saved = matchEarlierRead(el, cur) ?? (earlierRead.current = { el, ...cur, readers: 0, pages: new Set() });
    saved.readers++;
    try {
      const page = await load();
      if (page && !projectedPages.current.includes(page)) saved.pages.add(page);
    } finally {
      saved.readers--;
      // A successful read can finish before its rows are visible.
      if (!saved.readers && !saved.pages.size && earlierRead.current === saved) earlierRead.current = null;
    }
  }, []);
  const pageToReadingLine = useCallback((line: string, stopped: () => boolean) => loadEarlierForSearch({
    get: () => trNow.current,
    load: async () => {
      await loadWithScrollAnchor(() => trNow.current.loadEarlier({ afterNewest: true }));
      // A large page can finish its request before the React transition has put its rows on screen.
      const read = earlierRead.current;
      const until = performance.now() + GIVE_UP_MS;
      while (read?.pages.size && read === earlierRead.current && !stopped() && performance.now() < until) await nextFrame();
    },
    frame: nextFrame,
    stopped: () => stopped() || Boolean(chatLineRow(scroller.current, line)),
    onPage: () => {},
    joinEarlier: true,
  }), [loadWithScrollAnchor]);
  const first = useRef(true);
  useEffect(() => {
    if (assistant && !embedded) dropChatPlace();
  }, [assistant, embedded, mid, sid]);

  useEffect(() => {
    scrollWriter.current.lastTop = scroller.current?.scrollTop ?? 0;
    dragging.current = false;
    pointerButtons.current = undefined;
    earlierRead.current = null;
    if (readingAnchor.current?.session !== sessionKey) readingAnchor.current = null;
    suppressAutoEarlier.current = false;
    rewriteGuardArmed.current = false;
    touchPullEarlierFired.current = false;
    if (kept.current.back) {
      first.current = false;
      if (kept.current.place) follow(false); // still waiting for its line: not pulled to the end meanwhile
      return;
    }
    first.current = true;
    follow(true);
  }, [sessionKey, follow]);

  useEffect(() => {
    clearTimeout(keptLateTimer.current);
    keptLateTimer.current = 0;
    if (!kept.current.place) return;
    keptLateTimer.current = window.setTimeout(() => {
      keptLateTimer.current = 0;
      const place = kept.current.place;
      if (!place) return;
      kept.current.place = undefined;
      const el = scroller.current;
      if (remembersAssistantPlace && chatLineRow(el, place.line)) return;
      follow(true);
      if (el) setScrollTop(el, el.scrollHeight);
    }, GIVE_UP_MS * 2);
    return () => {
      clearTimeout(keptLateTimer.current);
      keptLateTimer.current = 0;
    };
  }, [mid, sid, follow, remembersAssistantPlace, setScrollTop]);

  useEffect(() => {
    const place = kept.current.place;
    if (!remembersAssistantPlace || opensAtMessage || !place || !live.firstRead || live.replacing) return;
    let disposed = false;
    void pageToReadingLine(place.line, () => disposed || kept.current.place !== place);
    return () => { disposed = true; };
  }, [mid, sid, remembersAssistantPlace, opensAtMessage, live.firstRead, live.replacing, pageToReadingLine]);

  const lastId = live.items.at(-1)?.id;
  useEffect(() => {
    if (!lastId) return;
    if (lastId !== kept.current.lastId && lastId !== live.carried?.last && !atEnd.current && scrollMode.current !== "jumping_to_end") setNewSince(true);
    kept.current.lastId = lastId;
  }, [lastId, sessionKey]);

  // A card that unfolds (#1124): following holds off for UNFOLD_PAUSE while the clicked row stays where it was on
  // screen (anchoredScroll), then picks up again if the end is still near; a long card opened at the end stays put to
  // be read, and the pill brings the end back. Held until the sizes stop changing for a moment, or the reader scrolls.
  useEffect(() => {
    const sc = scroller.current;
    if (!sc) return;
    // the reader scrolled (wheel, finger, keys) while an unfold held following off: the pause does not pull them back
    let moved = false;
    const readerMoves = (e: Event) => {
      moved = true;
      const isPointerDown = e.type === "pointerdown";
      const scrollbarHit = isPointerDown && isScrollbarPointerEvent(sc, e as PointerEvent);
      clearDisclosureAnchor();
      if (!isPointerDown || scrollbarHit) {
        clearKeptPlace();
        // Any reader gesture releases the automatic-paging suppress lock here; the direct paging for a view that fits
        // the viewport is done by the filtered wheel/key/touch handlers below, which first exclude editable targets and
        // scrollable folds (#25188). The rewrite-origin marker is intentionally NOT cleared by a mere touch or key
        // press: a light tap (touchstart without a move) on the sole temporary surface must leave the zero-surface
        // recovery armed so it can page once when that surface is later deduped. The marker clears only on session-key
        // switch, a rewrite that itself has no visible surface, or the recovery effect's own paging.
        suppressAutoEarlier.current = false;
        const wasJump = scrollMode.current === "jumping_to_end";
        stopGlide();
        clearTimeout(jumping.current);
        jumping.current = 0;
        clearTimeout(landing.current?.quiet);
        landing.current = null;
        if (wasJump) follow(false);
        else if (scrollMode.current === "landing_target" && !atEnd.current) scrollMode.current = "reading";
      }
    };
    const onClick = (e: MouseEvent) => {
      const el = e.target instanceof Element ? e.target.closest("button[aria-expanded]") : null;
      if (!el || !sc.contains(el)) return;
      cancelNavigation();
      const was = atEnd.current;
      atEnd.current = false;
      scrollMode.current = "disclosure_anchored";
      captureReadingAnchor(sc);
      moved = false;
      // A disclosure below its contents anchors the card, not the button that moves down when it opens.
      const row = el.closest("[data-disclosure-anchor]") ?? el;
      const a = {
        el: row,
        edge: "top" as const,
        at: row.getBoundingClientRect().top,
        follow: false,
        quiet: 0,
      };
      a.quiet = window.setTimeout(() => {
        if (anchor.current === a) clearDisclosureAnchor();
      }, 1000);
      anchor.current = a;
      unfoldResume.current = window.setTimeout(() => {
        unfoldResume.current = 0;
        if (!was) return;
        if (!followsAfterUnfold({ wasAtEnd: was, readerMoved: moved, gap: sc.scrollHeight - sc.scrollTop - sc.clientHeight })) return follow(false);
        clearDisclosureAnchor();
        follow(true);
        setScrollTop(sc, sc.scrollHeight);
      }, UNFOLD_PAUSE);
    };
    const onHtmlCardResize = (e: Event) => {
      const target = e.target instanceof Element ? e.target : null;
      const card = target?.closest("[data-assistant-card='html']") ?? target;
      if (!card || !sc.contains(card)) return;
      cancelNavigation();
      atEnd.current = false;
      scrollMode.current = "disclosure_anchored";
      captureReadingAnchor(sc);
      moved = false;
      clearTimeout(anchor.current?.quiet);
      const a = {
        el: card,
        edge: "top" as const,
        at: card.getBoundingClientRect().top,
        follow: false,
        quiet: 0,
      };
      a.quiet = window.setTimeout(() => {
        if (anchor.current === a) clearDisclosureAnchor();
      }, 1000);
      anchor.current = a;
    };
    sc.addEventListener("click", onClick, true);
    sc.addEventListener("persona:html-card-resize", onHtmlCardResize);
    for (const ev of ["wheel", "touchstart", "keydown", "pointerdown"]) sc.addEventListener(ev, readerMoves, { passive: true });
    return () => {
      clearDisclosureAnchor();
      sc.removeEventListener("click", onClick, true);
      sc.removeEventListener("persona:html-card-resize", onHtmlCardResize);
      for (const ev of ["wheel", "touchstart", "keydown", "pointerdown"]) sc.removeEventListener(ev, readerMoves);
    };
  }, [follow, scrollEl, stopGlide, captureReadingAnchor, setScrollTop, cancelNavigation, clearDisclosureAnchor, clearKeptPlace]);

  // content that grows by itself (images loading, a live group's steps) keeps the end in view; a held row stays put.
  // A ResizeObserver runs after layout and before paint, so the offset moves in the same frame as the height. The view
  // itself is watched too: what sits under it (the composer growing, the task dock, a question card) makes it shorter
  // without the content changing, and at the end the newest line stays in view. So are the exchanges that skip drawing
  // off screen (watchSegment): one drawn for the first time above the view swaps its guessed height for its own, and
  // the view moves by as much, so what is on screen stays (offscreen.ts).
  const heights = useRef(new WeakMap<Element, number>());
  const resized = useRef<ResizeObserver | null>(null);
  // A scrollTop write during direct manipulation or deceleration cancels native momentum on iOS.
  // Keep measuring, then take the reader's actual position when the native scroll settles.
  const touchScrolling = useRef(false);
  const compensate = useCallback((changes: SizeChange[]) => {
    if (touchScrolling.current && !atEnd.current) return;
    const sc = scroller.current;
    if (!sc) return;
    if (gliding.current || scrollMode.current === "jumping_to_end") return;
    landCarried(sc);
    const height = sc.scrollHeight;
    const settled = settledHistory.current;
    if (settled?.el === sc) settled.height = height;
    const viewTop = sc.getBoundingClientRect().top;
    const l = landing.current;
    if (l && (l.row instanceof Range ? l.row.startContainer : l.row).isConnected) {
      const off = l.row.getBoundingClientRect().top - viewTop - l.at;
      if (Math.abs(off) >= 0.5) {
        moveView(sc, sc.scrollTop + off);
        holdLanding(1200);
      }
      return;
    }
    const a = anchor.current;
    if (a && a.el.isConnected) {
      const r = a.el.getBoundingClientRect();
      const next = anchoredScroll(a, {
        scrollTop: sc.scrollTop, scrollHeight: height, clientHeight: sc.clientHeight,
        viewTop: sc.getBoundingClientRect().top, edgeAt: r.top, elTop: r.top,
      });
      if (Math.abs(next.scrollTop - sc.scrollTop) >= 0.5) moveView(sc, next.scrollTop);
      clearTimeout(a.quiet);
      a.quiet = window.setTimeout(() => {
        if (anchor.current === a) {
          clearTimeout(a.quiet);
          anchor.current = null;
          if (scrollMode.current === "disclosure_anchored") {
            scrollMode.current = atEnd.current ? "following" : "reading";
          }
        }
      }, 600);
      return;
    }
    if (atEnd.current) setScrollTop(sc, height);
    else {
      // A paragraph can move within its own segment. Deferred activity can move whole rows.
      if (restoreReadingAnchor(sc, viewTop, changes)) return;
      const anchorNow = semanticAnchor.current;
      if (anchorNow?.sessionKey === sessionKey && restoreSemanticAnchor(sc, anchorNow, {
        offsetOfLine: (id) => virtualRef.current?.offsetOfLine(id),
      }, (top) => moveView(sc, top))) return;
      const shift = shiftAbove(changes, viewTop);
      if (shift) moveView(sc, sc.scrollTop + shift);
    }
  }, [holdLanding, landCarried, moveView, restoreReadingAnchor, setScrollTop, sessionKey]);
  const [topOverlayEl, setTopOverlayEl] = useState<HTMLDivElement | null>(null);
  const autoEarlierCountRef = useRef(0);
  // When the reader last scrolled by hand (a wheel, a finger, a key): only that re-arms the automatic earlier pages
  // below. The scroll that keeps the reader's place after a page lands is not the reader's (#36511).
  const readerScrolledAt = useRef(0);
  const [autoEarlierExhausted, setAutoEarlierExhausted] = useState(false);
  useEffect(() => {
    autoEarlierCountRef.current = 0;
    setAutoEarlierExhausted(false);
  }, [sessionKey]);
  const [showCollapseEarlierPill, setShowCollapseEarlierPill] = useState(false);
  // What the pill was last set to. Its sync runs from every windowed-row commit (a child's layout effect) and every
  // scroll event: setting the same value again there still renders this whole view, and under a streaming reply
  // those renders chained past React's nested-update limit (#185, the chat replaced by its error page). Only a change
  // is set.
  const collapsePillShown = useRef(false);
  const manualBoundaryRowIndexRef = useRef(-1);
  const collapsePillStateRef = useRef<{
    expanded: boolean;
    searchOpen: boolean;
    section?: AutoFreshSection;
    boundaryKey?: string;
  }>({ expanded: false, searchOpen: false });
  const syncCollapseEarlierPill = useCallback(() => {
    const { expanded, searchOpen, section: currentSection, boundaryKey } = collapsePillStateRef.current;
    const next = !!(expanded && !searchOpen && currentSection && boundaryKey && currentSection.shouldShowCollapseEarlierPill({
      expanded,
      searchOpen,
      scroller: scroller.current,
      boundaryRange: virtualRef.current?.rangeOfKey(boundaryKey),
      boundaryRowIndex: manualBoundaryRowIndexRef.current,
    }));
    if (collapsePillShown.current === next) return;
    collapsePillShown.current = next;
    setShowCollapseEarlierPill(next);
  }, []);

  // A windowed transcript commits its rows on its own: refresh the reading anchor from the DOM that commit produced
  // (a scroll event can arrive before the virtualizer has rendered the new window, so its DOM must not be captured).
  const captureVirtualAnchor = useCallback(() => {
    const el = scroller.current;
    syncCollapseEarlierPill();
    if (!el || atEnd.current || gliding.current || scrollMode.current === "jumping_to_end") return;
    landCarried(el);
    // A resize is reported before the wrapper transform changes. Check the actual
    // jump target again after the new transform commits, before the browser paints.
    if (landing.current) compensate([]);
    captureReadingAnchor(el);
  }, [captureReadingAnchor, compensate, landCarried, syncCollapseEarlierPill]);
  // The bidirectional virtualizer reports each mounted row's slot-to-actual height change here (same compensation path
  // the ResizeObserver used for deferred exchanges before).
  const onVirtualRowSize = useCallback((change: VirtualRowSizeChange) => {
    const rect = change.el.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) return;
    compensate([{ top: rect.top, was: change.was, now: change.now }]);
  }, [compensate]);
  // While a finger moves the text nothing corrects its place (compensate), so no row gives its place up either.
  const holdRows = useCallback(() => touchScrolling.current && !atEnd.current, []);
  const pinLineFor = useCallback((lineId: string | undefined, ms = 2600) => {
    if (!lineId) return;
    const controller = virtualRef.current;
    if (!controller) return;
    controller.pinLine(lineId);
    window.setTimeout(() => controller.unpinLine(lineId), ms);
  }, []);
  const sizes = useCallback(() => (resized.current ??= new ResizeObserver((entries) => {
      if (!scroller.current) return;
      compensate(segmentChanges(entries, heights.current));
    })), [compensate]);
  // A flow section can disappear without another ChatView render when the virtualizer
  // replaces its loading preview. Let React release the observation with the section.
  const watchSegment = useCallback((section: HTMLElement | null) => {
    if (!section || section.closest("[data-virtual-row]")) return;
    const ro = sizes();
    const h = section.getBoundingClientRect().height;
    if (h > 0) heights.current.set(section, h);
    ro.observe(section);
    return () => ro.unobserve(section);
  }, [sizes]);
  useEffect(() => {
    const view = scroller.current;
    const el = view?.firstElementChild;
    if (!view || !el) return;
    const ro = sizes();
    ro.observe(el);
    ro.observe(view);
    return () => {
      ro.unobserve(el);
      ro.unobserve(view);
    };
  }, [scrollEl, sizes]);

  // the reader leaving the end: the wheel or a trackpad going up, a finger pulling the list down, PageUp / ↑ / Home,
  // the scroll bar dragged up (onScroll)
  useEffect(() => {
    const sc = scroller.current;
    if (!sc) return;
    const size = () => ({ scrollHeight: sc.scrollHeight, clientHeight: sc.clientHeight });
    const userScrolls = (leaving: boolean, movement: number | KeyboardEvent) => {
      readerScrolledAt.current = Date.now();
      const wasJump = scrollMode.current === "jumping_to_end";
      cancelNavigation();
      if (leaving || wasJump) follow(false);
      if (!detached && decisionScroll.current?.input(sc, movement)) {
        follow(true);
        setScrollTop(sc, sc.scrollHeight);
      }
    };
    // a wheel or a finger scrolling a folded message (fold-scroll.tsx) stays in it: the chat does not move
    const wheel = (e: WheelEvent) => {
      if (!e.deltaY || scrollsAFold(e.target, sc, e.deltaY)) return;
      // A short page that fits the viewport has no scroll range, so the browser sends no scroll event. After the
      // fold filter above, an explicit wheel-up over the timeline pages older history directly (#25188).
      if (isUpwardBrowseGesture(e) && fitsViewport(sc)) loadEarlierNearTopRef.current(true);
      userScrolls(atEnd.current && leavesOnWheel({ deltaX: e.deltaX, deltaY: e.deltaY, ...size() }),
        Math.abs(e.deltaY) >= Math.abs(e.deltaX) ? e.deltaY : 0);
    };
    let startY: number | null = null;
    let lastY: number | null = null;
    let quiet = 0;
    const finishTouch = () => {
      if (startY !== null || !touchScrolling.current) return;
      touchScrolling.current = false;
      window.clearTimeout(quiet);
      captureReadingAnchor(sc);
    };
    const settleTouch = () => {
      if (startY !== null || !touchScrolling.current) return;
      window.clearTimeout(quiet);
      quiet = window.setTimeout(finishTouch, 160);
    };
    const touchStart = (e: TouchEvent) => {
      window.clearTimeout(quiet);
      startY = lastY = e.touches[0]?.clientY ?? null;
      touchPullEarlierFired.current = false;
    };
    const touchMove = (e: TouchEvent) => {
      const y = e.touches[0]?.clientY;
      if (startY === null || lastY === null || y === undefined) return;
      const movement = lastY - y;
      lastY = y;
      if (!movement || scrollsAFold(e.target, sc, movement)) return;
      touchScrolling.current = true;
      // A phone pulling the list down on a page that fits the viewport produces no scroll event and no scroll range.
      // Past the same intent threshold as the reader-leave gesture, page older history once per touch gesture (#25188).
      if (!touchPullEarlierFired.current && y - startY > TOUCH_INTENT && fitsViewport(sc)) {
        touchPullEarlierFired.current = true;
        loadEarlierNearTopRef.current(true);
      }
      userScrolls(atEnd.current && leavesOnTouch({ startY, y, ...size() }), movement);
    };
    const touchEnd = () => {
      touchPullEarlierFired.current = false;
      startY = null;
      lastY = null;
      settleTouch();
    };
    const key = (e: KeyboardEvent) => {
      const t = e.target instanceof Element ? e.target : null;
      // Keys inside the message editor, composer or any editable node belong to that editor (Home/ArrowUp move the
      // caret); they must never page the transcript (#25188).
      if (t?.closest(`input, textarea, [contenteditable=true], ${COMPOSER_INPUT}`)) return;
      if (!["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(e.key) || e.defaultPrevented) return;
      // Every SplitStage pane mounts a ChatView with its own window keydown listener. Ignore a navigation key that
      // targets another pane, or a body-focused key while this pane is not the focused one, so one PageUp pages only
      // the pane the reader is in. A standalone chat has no split-pane ancestor and always passes (#25188).
      if (!keyTargetsThisPane(sc, t)) return;
      // A key event whose focus is on document.body never passes through the scroller-bound reader-move listener, so
      // the suppress clear that in-list keys get there did not run. An explicit navigation key is the same reader
      // intent; release the automatic-paging suppress lock here before the direct short-page paging below (#25188).
      // The rewrite-origin marker stays armed: the zero-surface recovery effect owns its release.
      suppressAutoEarlier.current = false;
      // On a non-scrollable short page the upward navigation keys cannot move a scroll position; page directly after
      // the editable-target and split-pane filters above so the gesture acts on this pane's timeline only.
      if (isUpwardBrowseGesture(e) && fitsViewport(sc)) loadEarlierNearTopRef.current(true);
      userScrolls(atEnd.current && leavesOnKey({ key: e.key, ...size() }), e);
    };
    const down = (e: PointerEvent) => {
      dragging.current = isScrollbarPointerEvent(sc, e);
      pointerButtons.current = typeof e.buttons === "number" ? e.buttons : undefined;
      if (dragging.current) {
        suppressAutoEarlier.current = false;
        userScrolls(false, 0);
      }
    };
    const up = () => {
      dragging.current = false;
      pointerButtons.current = 0;
    };
    const onPointerMove = (e: PointerEvent) => {
      if (dragging.current && e.buttons === 0) up();
    };
    const onVisibility = () => {
      if (document.visibilityState === "hidden") up();
    };
    // a press the browser takes over (touch, pen, a scroll bar) can end in pointercancel instead of pointerup
    sc.addEventListener("pointercancel", up);
    sc.addEventListener("wheel", wheel, { passive: true });
    sc.addEventListener("scroll", settleTouch, { passive: true });
    sc.addEventListener("scrollend", finishTouch);
    sc.addEventListener("touchstart", touchStart, { passive: true });
    sc.addEventListener("touchmove", touchMove, { passive: true });
    sc.addEventListener("touchend", touchEnd, { passive: true });
    sc.addEventListener("touchcancel", touchEnd, { passive: true });
    sc.addEventListener("pointerdown", down);
    window.addEventListener("pointerup", up);
    window.addEventListener("pointermove", onPointerMove, { passive: true });
    window.addEventListener("blur", up);
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("keydown", key);
    return () => {
      up();
      sc.removeEventListener("wheel", wheel);
      window.clearTimeout(quiet);
      touchScrolling.current = false;
      sc.removeEventListener("scroll", settleTouch);
      sc.removeEventListener("scrollend", finishTouch);
      sc.removeEventListener("touchstart", touchStart);
      sc.removeEventListener("touchmove", touchMove);
      sc.removeEventListener("touchend", touchEnd);
      sc.removeEventListener("touchcancel", touchEnd);
      sc.removeEventListener("pointerdown", down);
      sc.removeEventListener("pointercancel", up);
      window.removeEventListener("pointerup", up);
      window.removeEventListener("pointermove", onPointerMove);
      window.removeEventListener("blur", up);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("keydown", key);
    };
  }, [follow, scrollEl, cancelNavigation, detached, setScrollTop, captureReadingAnchor]);

  const firstPagePaint = useRef<"waiting" | "deferred">(undefined);
  const MAX_AUTO_EARLIER_FILLS = 4;
  const loadEarlierNearTop = (scrollingUp = false) => {
    const el = scroller.current;
    // A pending return starts at scrollTop 0. Let pageToReadingLine own paging until it lands or is cancelled.
    if (!el || collapsed || (remembersAssistantPlace && kept.current.place)) return;
    const saved = matchEarlierRead(el, scopeNow.current);
    if (
      !canAutoLoadEarlier({
        mode: gliding.current ? "jumping_to_end" : anchor.current ? "disclosure_anchored" : scrollMode.current,
        detached,
        scrollTop: el.scrollTop,
        hasMore: earlier.hasMore,
        loadingEarlier: earlier.loadingEarlier,
        loading: tr.loading,
        replacing: Boolean(tr.replacing),
        first: first.current,
        suppressAutoEarlier: suppressAutoEarlier.current,
        hasPendingEarlierRead: Boolean(saved && (saved.readers > 0 || saved.pages.size > 0)),
      })
    ) {
      return;
    }
    if (firstPagePaint.current && !scrollingUp && !earlier.projectedLivePage) {
      firstPagePaint.current = "deferred";
      return;
    }
    const nonScrollable = fitsViewport(el);
    if (scrollingUp) {
      autoEarlierCountRef.current = 0;
      setAutoEarlierExhausted(false);
    } else if (autoEarlierCountRef.current >= MAX_AUTO_EARLIER_FILLS) {
      if (detachBackground) setAutoEarlierExhausted(true);
      return;
    } else {
      autoEarlierCountRef.current += 1;
    }
    if (!atEnd.current && !jumping.current && scrollMode.current !== "landing_target" && !kept.current.place && !pendingTarget.current && nonScrollable) follow(true);
    void loadWithScrollAnchor(earlier.loadEarlier);
  };
  loadEarlierNearTopRef.current = loadEarlierNearTop;

  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    const height = el.scrollHeight;
    const settled = settledHistory.current;
    const delta = readerScrollDelta(el, scrollWriter.current.lastTop, height);
    if (!touchScrolling.current && settled?.el === el && settled.height !== height) {
      settled.height = height;
      // Apply layout compensation before this scroll event captures a fresh anchor.
      restoreReadingAnchor(el, el.getBoundingClientRect().top);
    }
    const gap = height - el.scrollTop - el.clientHeight;
    scrollWriter.current.lastTop = el.scrollTop;
    if (scrollMode.current === "jumping_to_end") {
      syncCollapseEarlierPill();
      return;
    }
    const nonScrollable = fitsViewport(el);
    holdLanding(600);
    if (atEnd.current) {
      if (leavesOnScrollbarDrag({ dragging: dragging.current, delta, gap, buttons: pointerButtons.current })) {
        clearKeptPlace();
        suppressAutoEarlier.current = false;
        follow(false);
      }
    } else if (!detached && !anchor.current && !jumping.current && scrollMode.current !== "landing_target" && !kept.current.place && (nonScrollable || followsAgain({ gap, delta }))) follow(true);
    if (!detached && decisionScroll.current?.moved(el, delta, scrollMode.current, dragging.current && pointerButtons.current !== 0)) {
      setScrollTop(el, height);
    }
    if (returnPlace && !atEnd.current && delta < 0 && gap > CHAT_PLACE_BOTTOM_GAP) dismissReturnPlace();
    // Static (unwindowed) transcripts capture from the scroll event as before; a windowed one refreshes its anchor
    // from the rows each virtualizer commit mounts (`captureVirtualAnchor`), since this event can precede them.
    if (!virtualRef.current && (delta || scrollMode.current !== "reading" || !readingAnchor.current?.block)) captureReadingAnchor(el);
    syncCollapseEarlierPill();
    // Away from the top by the reader's own hand, the automatic pages may fill again; the scroll that keeps the
    // reader's place after an earlier page lands goes past `EARLIER_REACH` too, and re-armed them forever (#36511).
    const byReader = dragging.current || touchScrolling.current || Date.now() - readerScrolledAt.current < READER_SCROLL_MS;
    if (byReader && el.scrollTop >= EARLIER_REACH && autoEarlierCountRef.current > 0) autoEarlierCountRef.current = 0;
    loadEarlierNearTop(byReader && delta < 0);
  };

  const toEnd = useCallback(() => {
    dismissReturnPlace();
    cancelNavigation();
    clearAtQuery(undefined, undefined, syncRouteAfterReplace);
    first.current = false;
    const followJump = () => {
      follow(true);
      decisionScroll.current?.end();
    };
    const el = scroller.current;
    if (!el) {
      followJump();
      return;
    }
    if (closeWindow()) {
      suppressAutoEarlier.current = true;
      followJump();
      return;
    }
    const aim = () => Math.max(0, el.scrollHeight - el.clientHeight);
    const distance = aim() - el.scrollTop;
    // The virtualizer reserves every unmounted row's height, so a jump does not wait for deferred placeholder bodies.
    const strategy = decideToEndStrategy({
      distance,
      clientHeight: el.clientHeight,
      hasDeferredBetween: false,
      reducedMotion: scrollBehavior() === "auto",
    });
    const finishJump = () => {
      gliding.current = null;
      setScrollTop(el, aim());
      followJump();
      setScrollTop(el, aim());
    };
    scrollMode.current = "jumping_to_end";
    atEnd.current = false;
    setAway(false);
    setNewSince(false);
    landing.current = null;
    readingAnchor.current = null;
    suppressAutoEarlier.current = true;
    if (strategy === "instant") {
      setScrollTop(el, aim());
      finishJump();
      return;
    }
    if (strategy === "short_hop_glide") {
      const hopOffset = Math.min(Math.max(el.clientHeight * 0.5, 160), SHORT_HOP_OFFSET_MAX_PX);
      const hopTop = Math.max(el.scrollTop, aim() - hopOffset);
      setScrollTop(el, hopTop);
      startGlide(el, aim, finishJump, {
        maxMs: SHORT_HOP_GLIDE_MAX_MS,
        monotonicDown: true,
        onWrite: (top) => {
          scrollWriter.current.lastTop = top;
        },
      });
      return;
    }
    startGlide(el, aim, finishJump, {
      monotonicDown: true,
      onWrite: (top) => {
        scrollWriter.current.lastTop = top;
      },
    });
  }, [cancelNavigation, closeWindow, dismissReturnPlace, follow, setScrollTop, startGlide]);

  // ── sending ──
  // Recent delivered payloads (keyed by client_msg_id) let compact-and-resend replay the exact text + image bytes;
  // internalCompactIds tracks only `/compact` messages sent by that recovery flow (not user slash commands).
  const deliveredPayloads = useRef(new Map<string, OutgoingPayload>());
  const internalCompactIds = useRef(new Set<string>());
  const [pinSendEpoch, setPinSendEpoch] = useState(0);
  // true: it went, or it stays in the chat as a failed bubble (`failed`); false: it never went and nothing shows it
  const deliver = useCallback(
    async (
      out: Outgoing,
      id: string,
      clearDraft?: string,
      attempt = 0,
      keepInBox = false,
      meta?: { editGroupId?: string; reuseImagesFromItemId?: string; afterRewind?: boolean },
    ): Promise<boolean> => {
      // the main conversation's setup gate holds every path that sends, not only the composer (4.4)
      if (blockedRef.current) {
        blockedRef.current.onClick?.();
        return false;
      }
      const row = getSession(mid, sid);
      const canResume = (target: Session | undefined) => canResumeOnSend(target, {
        assistant: Boolean(assistant),
        offline: Boolean(offlineLine),
        readOnlySession,
        archived: Boolean(archivedHere),
        subagent: Boolean(embeddedSub),
        machine: getState().machines.find((m) => m.id === mid),
      });
      if (row && !unknownGate.current.gone ? (!sessionCan(row, "send") && !canResume(row)) : !unknownGate.current.isMain) {
        toast(sourceSubtitle(session) || t("chat-chatview.session_unavailable"), "error");
        return false;
      }
      if (ephemeral) {
        if (ephemeral.signal.aborted || !sessionCan(row, "send")) return false;
        const plan = followUpSendPlan(row, {
          ...followUpOptionsRef.current, override: out.followUpOverride, sendNow: out.sendNow,
          controlOrEdit: Boolean(out.edit || meta?.afterRewind),
        });
        const p: Pending = { id, raw: out.text, images: out.images, at: Date.now(), posting: true, msg: pendingMessage(id, out) };
        setVisitPending((rows) => [...rows, p]);
        const ok = await ephemeral.send(mid, sid, id, {
          text: out.text, images: out.images.length ? out.images : undefined, steer: plan.steer,
          clear_draft: clearDraft, edit_group_id: meta?.editGroupId, reuse_images_from_item_id: meta?.reuseImagesFromItemId,
        });
        if (ephemeral.signal.aborted) return false;
        setVisitPending((rows) => ok ? rows.map((r) => r.id === id ? { ...r, posting: false } : r) : rows.filter((r) => r.id !== id));
        return ok;
      }
      if (!internalCompactIds.current.has(id)) {
        const recent = deliveredPayloads.current;
        if (recent.size >= 20) recent.delete(recent.keys().next().value!);
        recent.set(id, { text: out.text, images: out.images.map((i) => ({ ...i })) });
        // this tab sent it: if Claude Code takes it back before answering (#24231), it comes back to this composer
        noteOwnSend(`${mid}/${sid}`, id, out);
        setPinSendEpoch((n) => n + 1);
      }
      const flight = beginMessageSend(mid, sid, id, out.text, { hasImages: out.images.length > 0 });
      const controlOrEdit = Boolean(out.edit || meta?.afterRewind) ||
        (out.images.length === 0 && /^\/((compact|exit|quit)$|goal(\s|$))/.test(out.text.trim()));
      const initialPlan = followUpSendPlan(row, {
        ...followUpOptionsRef.current,
        override: out.followUpOverride,
        sendNow: out.sendNow,
        controlOrEdit,
      });
      const queueing = initialPlan.queueing;
      const key = outboxKey(mid, sid);
      const hubKeepsPick = Boolean(assistant && hubHas(getState().features, "assistant_model_pick"));
      const launcher = assistant && !hubKeepsPick ? pickedLauncher(conversationKey(mid, sid)) : undefined;
      const model = assistant && !hubKeepsPick ? pickedModel(conversationKey(mid, sid)) : undefined;
      const recovery: EchoInput = {};
      const p: Pending = { id, raw: out.text, images: out.images, at: Date.now(), posting: true, queueing, recovery,
        launcher, model, meta, msg: pendingMessage(id, out) };
      // a new try: an earlier failure's card no longer applies (its bubble stays, with Retry)
      setSendFailure(null);
      noteWritten(id, p.at);
      setPending((ps) => [...ps.filter((x) => x.id !== id), p]);
      // Quote replies keep an earlier reader's place; at the end, every own message still follows (#10346).
      if (closeWindow()) {
        cancelNavigation();
        suppressAutoEarlier.current = true;
        follow(true);
        clearAtQuery(undefined, undefined, syncRouteAfterReplace);
      } else if (!queueing && (!out.quoteReply || atEnd.current)) {
        cancelNavigation();
        follow(true);
        clearAtQuery(undefined, undefined, syncRouteAfterReplace);
      }
      keepOutgoing(key, {
        id, text: out.text, images: out.images, at: p.at, launcher, model,
        editGroupId: meta?.editGroupId, reuseImagesFromItemId: meta?.reuseImagesFromItemId, afterRewind: meta?.afterRewind,
      });
      // Another assistant was chosen meanwhile, so nobody here hears how the send ended: it is unsure, and its receipt is
      // asked. After a change of account the message is the other one's, and only its bubble goes.
      // The chat's own row says whether the Agent's queue had it, also when this send did not hear of that. Then the queue
      // shows it, whatever the answer says, and its receipt is asked once it left. Gone from there, a line answered it.
      const notHeard = (queued = flight.queued()) => {
        if (!flight.unheard() || flight.settled()) return;
        const mine = flight.request.tokenOwner === credentialOwner(), seen = pendingRef.current.find((x) => x.id === id);
        if (!seen && !outboxEntry(mid, sid, id)) return;
        // As for an answer that is heard: the server has it, so Delete and Edit must ask the server.
        if (mine && (queued || seen?.queueAccepted || seen?.handoff)) return setPending((ps) => ps.map((x) => (x.id === id
          ? { ...x, posting: false, queued: !x.handoff || x.queued, acceptedAt: x.acceptedAt ?? Date.now() } : x)));
        if (mine) keepFailed(mid, sid, pendingRecord(p), new ApiError(502, "", { delivered: "unknown" }));
        setPending((ps) => ps.filter((x) => x.id !== id));
      };
      if (queueing) cancelBeforePost.current.set(id, () => {
        cancelBeforePost.current.delete(id);
        flight.finish("failed");
        forgetOutgoing(key, id);
        setPending((ps) => ps.filter((x) => x.id !== id));
      });
      try {
        const reply = await inSendOrder(key, () => {
          cancelBeforePost.current.delete(id);
          if (!flight.current()) return Promise.resolve(undefined);
          const latest = getSession(mid, sid);
          const target = latest ?? row;
          if (!sessionCan(target, "send") && canResume(target)) {
            return apiOp<({ session?: Session; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>("/sessions", {
              ...flight.request,
              method: "POST",
              opId: id,
              json: resumeMessageBody(mid, sid, target, { text: out.text, images: out.images, id, model }),
            });
          }
          const sendPlan = followUpSendPlan(target, {
            ...followUpOptionsRef.current,
            override: out.followUpOverride,
            sendNow: out.sendNow,
            controlOrEdit,
          });
          const queued = latest?.queued ?? [];
          const before = latest?.queued_relayed ? queued.slice(0, -latest.queued_relayed) : queued;
          setPending((ps) => ps.map((x) => x.id === id ? { ...x, before } : x));
          // the id is the op id too, including while a hub restart is waited out
          return apiOp<({ session?: Session; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>(`${sessionPath(mid, sid)}/messages`, {
            ...flight.request,
            method: "POST",
            opId: id,
            // a switch to another launcher the user picked for this Agent goes with their own message from here, and only
            // with it (#5035): the agent restarts there first
            json: {
              text: out.text,
              images: out.images.length ? out.images : undefined,
              client_msg_id: id,
              clear_draft: clearDraft,
              launcher,
              model,
              apply_switch: !assistant && row?.pending_switch ? true : undefined,
              steer: sendPlan.steer,
              edit_group_id: meta?.editGroupId || undefined,
              reuse_images_from_item_id: meta?.reuseImagesFromItemId || undefined,
            },
          });
        });
        if (!flight.current()) {
          notHeard(reply?.queued || flight.queued());
          return true;
        }
        assertDelivered(reply); // a bare operation receipt is no delivery: in doubt, with Check (#10194)
        if (isKept(reply)) {
          // it did not go in, and the assistant keeps it and sends it by itself: the row's bubble shows it from now on
          flight.finish("failed");
          forgetOutgoing(key, id);
          setPending((ps) => ps.filter((x) => x.id !== id));
          showKept(mid, sid, reply?.undelivered);
          return true;
        }
        flight.finish(reply?.queued ? "queued" : "delivered");
        const acceptedAt = Date.now();
        acceptOutgoing(key, id, acceptedAt, reply?.queued ? { queued: true } : undefined);
        setPending((ps) => ps.map((x) => {
          if (x.id !== id) return x;
          if (x.handoff) return { ...x, posting: false, acceptedAt };
          return {
            ...x,
            posting: false,
            acceptedAt,
            queueing: x.queueAccepted ? true : (reply?.queued ?? x.queueing),
            queued: reply?.queued,
          };
        }));
        // a terminal Agent waiting on a question at the computer reads it only after that is answered (#5890)
        if (reply?.waits_on_computer) toast(t("lib-outbox.waits_on_computer"), "info");
        // your own message went through a Claude's inbox although Persona's plugin is there: it may not count as approval
        const relayed = relayNotice(reply);
        if (relayed) toast(relayed, "info");
        // A Codex's first message can move the conversation to the thread it began (lib/codex-waiting.ts),
        // and a transparent resume returns the live session so subsequent sends use `/messages` immediately.
        const began = reply?.session;
        if (began?.session_id && began.session_id !== sid) {
          upsertSession({ ...began, machine_id: mid });
          if (inPage) navigate({ name: "session", mid, sid: began.session_id }, true);
        } else {
          if (began?.session_id) upsertSession({ ...began, machine_id: mid });
          withChatRecovery(recoveryScope, (tracker) => tracker.accept(mid, sid, id, recovery, acceptedAt,
            reply?.waits_on_computer ? undefined : flight.accepted));
        }
        return true;
      } catch (e) {
        if (flight.current() && !flight.settled() && flight.queued()) {
          flight.finish("queued");
          setPending((ps) => ps.map((x) => (x.id === id ? { ...x, posting: false } : x)));
          return true;
        }
        if (!flight.current() || flight.settled()) {
          notHeard();
          return true;
        }
        flight.finish("failed");
        // An ultracode change waits for the turn (docs/protocol/protocol.md "Claude Code ultracode"): the node holds messages back
        // so the next turn cannot overtake it. The bubble stays and says so, the box is free (and its stop button there),
        // and the message goes again once the change is through, with a new id (the hub keeps its answer to this one).
        if (!assistant && isUltracodeQueued(e) && attempt < ULTRACODE_SEND_TRIES) {
          takeFromChat(mid, sid, id);
          setPending((ps) => [...ps.filter((x) => x.id !== id), { ...(ps.find((x) => x.id === id) ?? p), waits: true }]);
          void ultracodeQueueDone(mid, sid).then((through) => {
            setPending((ps) => ps.filter((x) => x.id !== id));
            if (through) {
              forgetOutgoing(key, id);
              void deliver(out, uuid(), clearDraft, attempt + 1, false, meta);
            } else failed(e, out, p, meta);
          });
          return true;
        }
        setPending((ps) => ps.filter((x) => x.id !== id));
        // An upstream sign-in interception is not a hub outage: recover plain-text sends cleanly to the draft (letting
        // Composer.submit own interactive draft recovery without double-writing), while keeping messages that carry
        // memory-only or structured payload (contexts, uploaded files, images, edit/image metadata) as retryable
        // outbox entries so nothing is lost across sign-in reload.
        if (isEdgeAuthError(e)) {
          const canRecoverDraft = canRecoverEdgeAuthToDraft({
            text: out.text,
            images: out.images,
            editGroupId: meta?.editGroupId,
            reuseImagesFromItemId: meta?.reuseImagesFromItemId,
            afterRewind: meta?.afterRewind,
            quote: Boolean(out.quoteReply || out.restoreCommentDraft),
          });
          if (!canRecoverDraft) {
            failed(e, out, p, meta);
            toast(errorText(e), "error");
            return true;
          }
          forgetOutgoing(key, id);
          if (attempt === 0 && isComposerDraftRecovery(out)) {
            markEdgeAuthRejected(out);
          } else {
            recoverUnsentDraft(draftKey, parseUserText(out.text).text);
          }
          toast(errorText(e), "error");
          return false;
        }
        // an edit's send the node did not take (#4605): nothing went, so the words go back into the box with the node's
        // reason (a draft in Claude's box…), not into a failed bubble whose Retry would send them without the rewind's care.
        // So does a message that was to carry out a switch to another launcher first (#5035, `switch_*`: the launcher
        // went, the agent did not come up there…): the switch is dropped, and sending again sends it where the agent runs
        if ((keepInBox || switchRefused(e)) && e instanceof ApiError && e.body.delivered === "none") {
          forgetOutgoing(key, id);
          toast(errorText(e), "error");
          return false;
        }
        failed(e, out, p, meta);
        return true;
      } finally {
        flight.finish(); // release the request even if an early echo made its late HTTP error irrelevant
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `failed` reads only stable setters and these
    [mid, sid, ephemeral, session, assistant, offlineLine, readOnlySession, archivedHere, embeddedSub, closeWindow, cancelNavigation, follow, inPage, recoveryScope],
  );

  /** Keeps a message that did not go as a failed bubble where it was sent, with why, "Retry" and "Delete", the box empty
   *  (lib/outbox.ts keepFailed; as in the apps, #1122). The bubble says why (lib/outbox.ts failureText), so no toast
   *  repeats it; what needs you more gets more: the computer's draft (a dialog that can clear it), the main
   *  conversation's setup (a card above the composer with what to do). */
  function failed(e: unknown, out: Outgoing, p: Pending, meta?: { editGroupId?: string; reuseImagesFromItemId?: string; afterRewind?: boolean }) {
    keepFailed(mid, sid, {
      id: p.id, text: out.text, images: out.images, at: p.at,
      launcher: p.launcher,
      model: p.model,
      editGroupId: p.meta?.editGroupId ?? meta?.editGroupId,
      reuseImagesFromItemId: p.meta?.reuseImagesFromItemId ?? meta?.reuseImagesFromItemId,
      afterRewind: p.meta?.afterRewind ?? meta?.afterRewind,
    }, e);
    if (e instanceof ApiError && e.code === "input_draft") {
      setDraftRefusal({ id: p.id, draft: String(e.body.draft ?? ""), clearable: typeof e.body.clearable === "string" ? e.body.clearable : undefined });
    } else if (assistant && !(e instanceof ApiError && (e.code === "dialog_open" || e.body.delivered === "unknown" || isEdgeAuthError(e)))) {
      // the card is for a refusal with something to set up first (a code or an action, with its button); a failure with
      // nothing more to it (the hub away, a server error) is the bubble's alone, said once with its one Retry
      const failure = codedFailure(e);
      if (failure.code || knownAction(failure.action)) setSendFailure({ chat: `${mid}/${sid}`, failure, entry: p.id });
      void refreshReadiness({ force: true });
    }
  }

  const compactResendCtl = useRef<AbortController | null>(null);
  const [compactingToResend, setCompactingToResend] = useState(false);
  // Messages the conversation refused while compacting go again by themselves once it is not (#25317); a refusal that
  // arrives after the row already shows compaction over is tried again on a slow tick.
  useEffect(() => {
    if (compacting) return;
    retryCompactionWaiters(mid, sid);
    const tick = setInterval(() => retryCompactionWaiters(mid, sid), 15_000);
    return () => clearInterval(tick);
  }, [compacting, mid, sid]);
  const itemsListeners = useRef(new Set<() => void>());
  useEffect(() => {
    itemsListeners.current.forEach((fn) => fn());
  }, [live.items]);
  const cancelCompactResend = useCallback(() => {
    if (!compactResendCtl.current) return;
    compactResendCtl.current.abort();
    compactResendCtl.current = null;
    setCompactingToResend(false);
  }, []);
  useEffect(() => () => {
    cancelCompactResend();
    deliveredPayloads.current.clear();
    internalCompactIds.current.clear();
  }, [mid, sid, cancelCompactResend]);

  const sendMessage = async (out: Outgoing): Promise<boolean> => {
    if (ephemeral) return deliver(out, uuid(), out.edit?.clearDraft);
    const sideQuestion = !out.edit ? btwQuestion(out.text) : undefined;
    if (!embedded && session && sideQuestion !== undefined && canSideQuestion) {
      if (!sideQuestion && !out.images.length) { await openSideQuestion(session); return true; }
      if (out.images.length && !canAskOnTheSideWithImages(session, hubFeatures)) {
        toast(t("side-question.text_only"), "error");
        return false;
      }
      try {
        const result = await askOnTheSide(session, sideQuestion, currentLanguage(), undefined, out.images);
        showSide(mid, session.folded_under || sid, result.session_id);
        if (result.send_error) {
          restoreSideDraft(`${mid}/${result.session_id}`, sideQuestion, out.images);
          toast(t("chat-sessiondialogs.side_not_sent", { error: result.send_error }), "error");
        }
        return true;
      } catch (error) {
        toast(t("chat-sessiondialogs.side_failed", { error: errorText(error) }), "error");
        return false;
      }
    }
    // /clear in the main conversation clears its context in place, it is not words for Persona (#5095); an edit of the
    // last message stays an edit (its rewind already ran)
    if (!out.edit && isClearCommand(out.text, out.images.length)) {
      if (clears === "main") return clearMainContext(sid);
      if (clears === "fresh") {
        if (!freshAction.current || freshAction.current.disabled) {
          toast(t("assistant-assistantchat.segment_busy"), "error");
          return false;
        }
        freshAction.current.open();
        return true;
      }
      if (directionClear.available || directionClear.busy || directionClear.checking) return directionClear.clear();
      if (sessionClearing || (canUseSessionClear && canRequestTerminalClear(session, hubFeatures))) return runSessionClear(false);
    }
    // /workflows opens the Agent's Background tasks panel at its latest workflow, as cindy's does (#5421): not words for it.
    // Not in a chat drawn inside a panel, whose page shows another session
    if (!assistant && !embedded && !out.edit && isWorkflowsCommand(out.text, out.images.length)) {
      openBackgroundPanel(mid, sid, latestWorkflowRun(session));
      return true;
    }
    // Routed to a task ("Tell "xx""): straight to its agent, not to Persona (docs/assistant/unified-entry.md "Routing").
    // The route endpoint carries text only. An image or file must never silently take the main-chat fallback instead.
    const route = assistant ? getFeedState().routes[sid] : undefined;
    const routedFiles = /<persona-file\b/.test(out.text);
    if (route && (out.images.length > 0 || routedFiles)) {
      const todoId = routeTodoId(route);
      if (!todoId) {
        setRoute(sid, null);
      } else {
        const todo = getState().todos.find((row) => row.id === todoId);
        const choice = await askChoice(
          t("chat-chatview.route_attachment_title", { title: todo?.title ?? "" }),
          t("chat-chatview.route_attachment_body"),
          t("chat-chatview.route_attachment_persona"),
          t("chat-chatview.route_attachment_task"),
        );
        if (choice === "secondary") {
          openTask(todoId);
          return false;
        }
        if (choice !== "primary") return false;
        setRoute(sid, null);
      }
    }
    if (assistant && !out.images.length && !routedFiles && out.text.trim() && getFeedState().routes[sid]) {
      if (splitSkillDraft(out.text).skills.length) {
        toast(t("chat-chatview.skills_route"), "error");
        return false;
      }
      try {
        // in turn: the route is used up by the first message that takes it, and the next one must see that
        if (await inSendOrder(outboxKey(mid, sid), () => sendRouted(sid, out.text))) return true;
      } catch (e) {
        toast(t("chat-chatview.not_delivered", { error: errorText(e) }), "error");
        return false;
      }
    }
    return deliver(out, uuid(), out.edit?.clearDraft, 0, Boolean(out.edit || out.restoreCommentDraft));
  };
  const sendMessageNow = useRef(sendMessage);
  sendMessageNow.current = sendMessage;

  const onSend = async (out: Outgoing): Promise<boolean> => {
    cancelCompactResend();
    if (assistant) dockAbove.current?.dispatchEvent(new Event("persona:composer-send"));
    return sendMessage(out);
  };
  // the composer is memoized: one function, running the latest onSend
  const sendNow = useRef(onSend);
  sendNow.current = onSend;
  const send = useCallback((out: Outgoing) => sendNow.current(out), []);
  // Keep one-click /compact aligned with the composer's send preconditions (no active task route, no setup gate block).
  const hasTaskRoute = useFeed((s) => Boolean(s.routes[sid]));
  useEffect(() => {
    if (assistant && hasTaskRoute) void preloadRoutedAnswer();
  }, [assistant, hasTaskRoute]);
  const compactSession = useCallback(async (): Promise<boolean> => {
    if (blockedRef.current) {
      blockedRef.current.onClick?.();
      return false;
    }
    if (getFeedState().routes[sid]) return false;
    return send({ text: "/compact", images: [] });
  }, [send, sid]);
  const sendGoalMessage = useCallback(async (text: string): Promise<boolean> => {
    if (blockedRef.current) {
      blockedRef.current.onClick?.();
      return false;
    }
    if (getFeedState().routes[sid]) return false;
    return send({ text, images: [] });
  }, [send, sid]);
  // The assistant's tasks (docs/assistant/unified-entry.md): the conversation's feed, and the main one's "Today" card.
  // The cards from before a clear come with that part, in the live transcript or in a window onto it.
  const earlierFeed = useFeed((s) => beforeClearOpen ? s.beforeClearFeeds[sid] ?? NO_FEED : NO_FEED);
  useEffect(() => {
    if (!assistant || !beforeClearOpen) return;
    const ctl = new AbortController();
    void loadBeforeClearFeed(sid, ctl.signal).catch((e: unknown) => {
      if (!ctl.signal.aborted) toast(errorText(e), "error");
    });
    return () => ctl.abort();
  }, [assistant, sid, beforeClearOpen, live.history]);
  useEffect(() => onFeedClearFloor((conversation, floorAt) => {
    if (conversation === sid) pruneOutboxBefore(mid, sid, floorAt);
  }), [mid, sid]);
  // Settled fallback state is scoped to the open conversation and cleared when the chat scope switches away.
  useEffect(() => () => { clearFeedSettledFallback(sid); }, [sid]);
  const feedHistory = live.clearFloorSeq !== undefined ? live.history : undefined;
  useEffect(() => {
    if (!assistant) return;
    const release = retainFeedConversation(sid);
    void loadFeed(sid, { main: isMain });
    if (sid === mainConversation) void loadToday(sid);
    return release;
  }, [assistant, sid, isMain, mainConversation, feedHistory, live.clearFloorSeq]);
  // A clear from another tab or device changes the transcript's clear floor without a receipt here: refresh the feed
  // for the authoritative clear_floor_at and prune abandoned failed outbox entries before it. A floor already known
  // when the transcript anchors is applied immediately too.
  useEffect(() => {
    if (!assistant || live.clearFloorSeq === undefined || !live.firstRead) return;
    const floorAt = feedClearFloorAt(sid);
    if (floorAt !== undefined) pruneOutboxBefore(mid, sid, floorAt);
  }, [assistant, mid, sid, live.clearFloorSeq, live.firstRead]);
  // Its urgent calls (docs/assistant/urgent-call.md), each a row at its time among the feed: read by a module of their own.
  const [calls, setCalls] = useState<FeedItem[]>(NO_FEED);
  useEffect(() => {
    if (!assistant) return;
    let stop: (() => void) | undefined;
    let gone = false;
    void import("../../assistant/urgent-calls").then((m) => {
      if (!gone) stop = m.watchCalls(sid, setCalls);
    }, () => {});
    return () => {
      gone = true;
      stop?.();
      setCalls(NO_FEED);
    };
  }, [assistant, sid]);
  const feed = useMemo(() => calls.length || earlierFeed.length
    ? [...earlierFeed, ...taskFeed, ...calls].sort((a, b) => Date.parse(a.at) - Date.parse(b.at)) : taskFeed, [taskFeed, earlierFeed, calls]);
  // The "Today" card's actions say something to Persona here.
  useEffect(() => {
    if (!assistant) return;
    const say = (e: Event) => {
      const d = (e as CustomEvent<{ mid: string; sid: string; text: string }>).detail;
      if (d.mid === mid && d.sid === sid) void deliver({ text: d.text, images: [] }, uuid());
    };
    window.addEventListener("persona:say", say);
    return () => window.removeEventListener("persona:say", say);
  }, [assistant, mid, sid, deliver]);

  const [stopping, setStopping] = useState(false);
  const stopInFlight = useRef(false); // the press that comes before `stopping` has drawn
  const stopTimer = useRef(0); // an earlier stop's wait must not end a later stop's block
  const stopSeq = useRef(0); // generation guard so an earlier stop or its timer never settles a later stop or chat
  const stopDone = useCallback((seq?: number) => {
    if (seq !== undefined && seq !== stopSeq.current) return;
    stopSeq.current += 1;
    clearTimeout(stopTimer.current);
    stopTimer.current = 0;
    stopInFlight.current = false;
    setStopping(false);
  }, []);
  useEffect(() => {
    stopDone();
    return () => {
      stopSeq.current += 1;
      clearTimeout(stopTimer.current);
      stopTimer.current = 0;
      stopInFlight.current = false;
    };
  }, [mid, sid, stopDone]);
  const interrupt = useCallback(async () => {
    // An offline hub cannot take a stop. The composer's Stop and Esc hide already; this same gate stays inside the
    // callback so a caller that outlived the connection (a ⋯ menu opened while online, a row kept from the last working
    // state) never posts an interrupt to a hub that cannot receive it.
    if (getState().conn === "offline") return;
    const current = getSession(mid, sid);
    if (stopInFlight.current || !current || !canInterruptAgentRow(current, true)) return;
    const seq = ++stopSeq.current;
    clearTimeout(stopTimer.current);
    stopTimer.current = 0;
    stopInFlight.current = true;
    setStopping(true);
    const waited = awaitingNow.current;
    const cancelledQueuedIds = pendingRef.current.filter((p) => p.queueAccepted).map((p) => p.id);
    for (const qid of cancelledQueuedIds) queuedRemoving(qid, true);
    try {
      const { interruptAgent } = await import("../../../lib/interrupt-agent");
      const ack = await interruptAgent(mid, sid);
      if (cancelledQueuedIds.length) queuedRemoved(cancelledQueuedIds);
      recheckSends();
      toast(t("chat-chatview.interrupted"));
      if (waited) setStoppedInput({ chat: `${mid}/${sid}`, id: waited });
      if (seq !== stopSeq.current) return;
      // The hub confirmed the turn ended: unlock now, even before its status push draws the idle row.
      if (ack?.settled === true) stopDone(seq);
      else stopTimer.current = window.setTimeout(() => stopDone(seq), STOP_SETTLE_MS);
    } catch (e) {
      for (const qid of cancelledQueuedIds) queuedRemoving(qid, false);
      toast(t("chat-chatview.interrupt_failed", { error: errorText(e) }), "error");
      stopDone(seq);
    }
  }, [mid, sid, queuedRemoving, queuedRemoved, recheckSends, stopDone]);
  // The chat slots modules fill (core/ChatSlots.tsx, core/module-host.ts ChatSlotComponents): what the page hands them.
  const canSendHere = !offlineLine && canCompose;
  const slotPage = useMemo<ChatPageProps>(
    () => ({ mid, sid, owner: pageId, session, assistant: Boolean(assistant), label: answerer, persona: persona.name, canSend: canSendHere, items: readItems, cards: interactions, onStopAgent: interrupt }),
    [mid, sid, pageId, session, assistant, answerer, persona.name, canSendHere, readItems, interactions, interrupt],
  );
  const composerAction = useComposerAction(slotPage);
  const chatBar = useChatBar(slotPage);
  const [stageEl, setStageEl] = useState<HTMLDivElement | null>(null);
  // a module's bar in the composer's place (a live voice call): the composer and the Assistant's action rows give way
  const takeover = chatBar.taken;
  // Exact QueueStrip visibility across all mount branches (#44398): hide restored/verified outbox bubbles only when a
  // real visible QueueStrip surface is mounted to represent them.
  const canShowQueueSurface = isQueueSurfaceVisible({
    showQueueStrip: chromePlacements.showQueueStrip,
    hasSession: Boolean(session),
    short,
    pickerOpen: Boolean(picker),
    composerLockedByHistory,
    takeover,
    readOnlySession,
    readOnlyContinue: Boolean(readOnlyContinue),
    childReadOnly: Boolean(childReadOnly),
    readOnlyTakeover,
  });
  const restoredOptimisticQueue = useMemo(
    () => [
      ...(canShowQueueSurface ? unverifiedRestored.map((e) => ({
        id: e.id,
        raw: e.text,
        images: e.images,
        imageCount: e.imageCount,
        acceptedAt: e.acceptedAt ?? e.at,
        queued: true as const,
        posting: false as const,
      })) : []),
      ...sendingQueue,
    ],
    [canShowQueueSurface, unverifiedRestored, sendingQueue],
  );
  const optimisticQueue = useMemo(
    () => withWaitingInputs(restoredOptimisticQueue, waitingInputs, new Set([...pending, ...outbox].map((p) => p.id).concat(takenBack))),
    [restoredOptimisticQueue, waitingInputs, pending, outbox, takenBack],
  );
  const hasQueue = Boolean(session?.queued?.length || optimisticQueue.length);
  useLayoutEffect(() => {
    if (!hasQueue) queueMemory.current = undefined;
  }, [hasQueue]);
  const renderedOutbox = useMemo(() => {
    if (canShowQueueSurface === baseQueueSurfaceVisible) return visibleOutbox;
    const filtered = outbox.filter((e) => !echoedMessageIds.has(e.id) && !removingQueuedIds.has(e.id));
    if (!withdrawnQueuedIds?.length) return filtered;
    const withdrawn = new Set(withdrawnQueuedIds.map((id) => id.trim().toLowerCase()).filter(Boolean));
    return withdrawn.size ? filtered.filter((entry) => !withdrawn.has(entry.id.toLowerCase())) : filtered;
  }, [canShowQueueSurface, baseQueueSurfaceVisible, visibleOutbox, outbox, echoedMessageIds, removingQueuedIds, withdrawnQueuedIds]);
  // Ctrl/⌘+Enter in the box: the queue panel's Send now (QueuePanel.tsx), after the message is queued
  const sendQueueNow = useCallback(async () => {
    try {
      const { sendQueuedNow } = await import("../../chat/queue-send-now");
      await sendQueuedNow(mid, sid, session?.manager, session?.capabilities?.queue_revision);
    } catch (e) {
      toast(t("chat-chatview.send_now_failed", { error: errorText(e) }), "error");
    }
  }, [mid, sid, session?.manager, session?.capabilities?.queue_revision]);
  // Once the hub says the turn is over, four kinds of background work draw the last exchange finished (its work folded,
  // any run's card inside it) instead of keeping the turn's "Working…" clock going: first a workflow (#3434), then
  // background subagents (#5030), commands that only wait (#6045), and finally a real background command or Monitor
  // (#7341). A message of yours on its way, streaming, or an answer being written is a turn again.
  const backgroundState = backgroundTurn(session, subagents, { streaming, outgoing: outgoing > 0, awaiting, foregroundPending: foregroundWorkPending });
  const backgroundOnly = backgroundState !== null;
  const isAssistantMode = Boolean(assistant || rawSession?.assistant);
  const roundInput = segs.findLast((seg) => seg.user)?.user;
  const backgroundRound = isAssistantMode && outgoing === 0 && !awaiting &&
    Boolean(roundInput?.source?.kind === "supervision" || roundInput?.rawInput?.some((item) => backgroundSource(item)));
  // Only the session's activity can settle a turn. An injected source changes how the owner's follow-up is sent.
  const backgroundEnded = !foregroundWorkPending && (backgroundOnly ||
    Boolean(!streaming && outgoing === 0 && !awaiting && session && (session.background_working || session.background_waiting || viewOf(session).reason?.kind === "background")));
  const foreground = !backgroundEnded && !backgroundRound;
  const foregroundWorking = !withdrawnTail && ((state === "working" && foreground) || awaiting);
  const canInterrupt = Boolean(!connOffline && sessionCan(session, "interrupt"));
  const canStopForeground = foreground && canInterrupt;
  const canStopBackgroundRound = working && backgroundRound && !backgroundEnded && !offlineLine && canInterrupt;
  const canStopWithEscape = canStopBackgroundRound || (foregroundWorking && canStopForeground);
  const { prompt: escapePrompt, press: pressEscape } = useEscapeInterrupt(mid, sid, roundInput?.id, canStopWithEscape && !stopping && view !== "term");
  // what a kept message waiting for this turn says it waits for, and its Send now: this turn's Interrupt (#29556)
  const keptWork = useMemo<KeptWork>(() => ({
    interrupt: foregroundWorking && canStopForeground && !offlineLine ? interrupt : undefined,
    activity: session?.activity_summary,
    activityAt: session?.activity_at,
  }), [foregroundWorking, canStopForeground, offlineLine, interrupt, session?.activity_summary, session?.activity_at]);

  // The turn can also settle on its own while a stop is in flight: a status that already reads idle or unread ends
  // the wait even before the row's foreground state catches up.
  useEffect(() => {
    if (stopping && (state === "idle" || state === "unread")) stopDone();
  }, [state, stopping, stopDone]);
  useEffect(() => {
    if (!foregroundWorking && !canStopBackgroundRound) stopDone();
  }, [foregroundWorking, canStopBackgroundRound, stopDone]);

  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      // in the terminal view Esc belongs to the program in the terminal; a message still waiting for its turn to start can be
      // stopped as a running turn can, as the Interrupt button shows for both
      // Split cards also embed ChatView. Only their own Escape may pass; panels keep their close shortcut.
      if (inPanel || (embedded && e.key !== "Escape")) return;
      if (e.key === "Escape" && !e.repeat && !e.defaultPrevented && !e.isComposing && e.keyCode !== 229) {
        const target = e.target instanceof Element ? e.target : null;
        if (embedded) {
          const box = composerBox.current;
          if (embeddedPanel || !box?.closest("[data-split-pane]") || !keyTargetsThisPane(box, target)) return;
        }
        if (target?.closest("[data-session-overview]")) return;
        if (!document.querySelector('[role=dialog],[role=menu],[role=alertdialog],[data-queue-wait-inspector="open"]')) {
          // While the tray chunk loads, its capsule can already close it; Escape must never stop the turn instead.
          const tray = target?.closest("[data-chat-pane]")?.querySelector<HTMLButtonElement>("[data-tray-entry][aria-expanded=true]");
          if (tray) {
            if (target?.matches("[data-composer-input]")) {
              e.preventDefault();
              tray.click();
              tray.focus({ preventScroll: true });
            }
            return;
          }
          if (canStopWithEscape && view !== "term") {
            if (pressEscape(e)) void interrupt();
            return;
          }
        }
      }
      // Type-anywhere auto-focus into composer (inspired by Moshi-Web)
      const box = composerBox.current;
      if (view !== "term" && !offlineLine && canCompose && isComposerTypingKey(e, box)) {
        const target = e.target instanceof HTMLElement ? e.target : null;
        if (target && (target.closest(`input, textarea, select, [contenteditable='true'], ${COMPOSER_INPUT}`) || target.isContentEditable)) return;
        if (!box || !keyTargetsThisPane(box, target)) return;
        const field = box.querySelector<HTMLElement>(COMPOSER_INPUT);
        if (field && !field.matches(":disabled,[aria-disabled=true]") && !field.closest("[hidden],[inert],[aria-hidden=true]")) {
          focusComposerInput(field);
        }
      }
    };
    addEventListener("keydown", key);
    return () => removeEventListener("keydown", key);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canStopWithEscape, state, awaiting, session, view, embedded, embeddedPanel, inPanel, canCompose, offlineLine, pressEscape]);

  const lastLive = !detached && working && !backgroundEnded && !compactingOnly && (!tr.loading || tr.items.length > 0);
  // the main conversation's readiness: the card for what is missing, and the send button saying it (4.4)
  const gate = useReadinessGate(isMain);
  blockedRef.current = gate.blocked;
  const failedEntry = sendFailure?.chat === `${mid}/${sid}` ? outbox.find((e) => e.id === sendFailure.entry && e.state === "failed") : undefined;
  const failure = failedEntry ? sendFailure!.failure : null;
  // the hub's word on the last turn's model error, for its card (5.2 turn_error_code)
  const turnFix = useAssistantTurnFix(session, Boolean(assistant));
  // A subscription usage limit: its error card says when it resumes. The clock drops the wait once the grace is past.
  useNow(30_000, session?.turn_error_kind === "usage_limit");
  const limitLine = session ? usageLimitLabel(session) : undefined;
  // a line that comes out the same as last time keeps its object, so a push re-renders only the lines it changed
  // (lib/stable-lines.ts); the task index likewise, or every row reading the context would render again
  const lastLines = useRef<ChatLine[] | undefined>(undefined);
  const pushGrading = useStore((s) => s.pushGrading);
  const { foldBackground } = useMessageDisplayMode({ assistantInfo, sid, isMain }, fullLog);
  // The low-frequency ··· escape hatch is only meaningful where the default fold actually applies.
  const foldLogToggle = useMemo(() => (foldPolicyOn ? { fullLog, onToggle: toggleFullLog } : undefined), [foldPolicyOn, fullLog, toggleFullLog]);
  const assistantPlans = useFeed((s) => (assistant ? s.plans : undefined));
  const assistantLater = useFeed((s) => (assistant ? s.later : undefined));
  // Live to-do settlement status lets the background fold keep running/failed/attention dispatches visible (#36137).
  const assistantTodos = useStore((s) => s.todos);
  const activePending = useMemo<ActivePendingSignals | undefined>(() => {
    if (!assistant) return undefined;
    let activeToolUseIds: Set<string> | undefined;
    let activeInteractionIds: Set<string> | undefined;
    for (const ix of interactions) {
      (activeInteractionIds ??= new Set()).add(ix.id);
      if (ix.tool_use_id) (activeToolUseIds ??= new Set()).add(ix.tool_use_id);
    }
    let activePlanIds: Set<string> | undefined;
    if (assistantPlans) {
      for (const plan of Object.values(assistantPlans)) {
        if (plan.conversation === sid && plan.state === "open") {
          (activePlanIds ??= new Set()).add(plan.id);
        }
      }
    }
    if (!activeToolUseIds && !activeInteractionIds && !activePlanIds) return undefined;
    return { activeToolUseIds, activeInteractionIds, activePlanIds };
  }, [assistant, interactions, assistantPlans, sid]);
  const latestReplyNeedsAttention = Boolean(turnFailure || relayNeedsAttention(session));
  // A reload shows the cached page before the hub's newest page comes (a stalled hub held that read across several
  // reloads, #16214), keeps it when the read failed, shows a degraded durable fallback (`live.partial`), or holds the
  // pre-rewrite view while a replacement page is in flight (`live.replacing`): its unanswered last turn may have a
  // reply the page has not read yet, and Retry there sent the question again (#16286).
  const stale = !detached && (!live.firstRead || Boolean(live.error) || Boolean(live.partial) || Boolean(live.replacing));
  const hasOwnPendingInteraction = (session?.pending_interactions ?? 0) > 0 ||
    interactions.some((ix) => ix.machine_id === mid && ix.session_id === sid);
  const waitingOnUser = !detached && (state === "needs_you" || hasOwnPendingInteraction);
  const stateUnknown = !detached && state === "unknown" && !turnFailure;
  const displayItems = reCtl?.items ?? earlier.liveItems;
  const displayFeed = reCtl?.feed ?? feed;
  const authoritativeItems = earlier.liveItems;
  const liveFeedNow = useRef(feed);
  liveFeedNow.current = feed;
  const feedRewindScope = `${mid}/${sid}`;
  const [feedRewindState, setFeedRewindState] = useState<{ scope: string; rewind: FeedBranchRewind }>();
  const resetFeedRewindState = useCallback(() => {
    setFeedRewindState((current) => (current === undefined ? current : undefined));
  }, []);
  resetFeedRewindRef.current = resetFeedRewindState;
  const feedRewindTrack = useRef<{
    scope: string; epoch: number; history: string; order: string[]; anchors: Map<string, number>; turnIds: Map<string, string>;
    itemsRef?: readonly Item[]; visibleTranscriptMinSeq?: number;
    suppressNext: boolean; transcriptFloor?: number; feedFloor?: number; feedFloorAt?: bigint | null; beforeClear?: boolean;
  } | undefined>(undefined);
  useEffect(() => {
    if (!assistant) return;
    // Only authoritative live transcript changes drive feed rewind mutations. Read-only historical branch previews and
    // optimistic cuts switch displayItems to reCtl.items; they must never retire cards from the shared feed store.
    const earlierHistoryPending = Boolean(tr.hasMore || earlier.liveHasMore);
    const previous = feedRewindTrack.current;
    const sameScope = previous?.scope === feedRewindScope;
    const transcriptBoundaryMoved = Boolean(sameScope && previous && live.clearFloorSeq !== previous.transcriptFloor);
    const feedBoundaryMoved = Boolean(sameScope && previous && feedFloorSeq !== previous.feedFloor);
    const feedFloorAtMoved = Boolean(sameScope && previous && (feedFloorAtNs ?? null) !== (previous.feedFloorAt ?? null));
    const boundaryChanged = transcriptBoundaryMoved || feedBoundaryMoved || feedFloorAtMoved;
    const beforeClearChanged = Boolean(sameScope && previous && beforeClearOpen !== Boolean(previous.beforeClear));
    const stableBoundaries = Boolean(sameScope && previous
      && (live.replaceEpoch ?? 0) === previous.epoch
      && (live.history ?? "") === previous.history
      && live.clearFloorSeq === previous.transcriptFloor
      && feedFloorSeq === previous.feedFloor
      && (feedFloorAtNs ?? null) === (previous.feedFloorAt ?? null)
      && beforeClearOpen === Boolean(previous.beforeClear));
    let anchors = new Map<string, number>();
    let order: string[] = [];
    let turnIds = new Map<string, string>();
    let visibleTranscriptMinSeq: number | undefined;
    let incrementalTail = false;
    if (sameScope && previous && previous.itemsRef === authoritativeItems) {
      // Identity-checked unchanged snapshot: reuse every derived map and boundary value in O(1).
      anchors = previous.anchors;
      order = previous.order;
      turnIds = previous.turnIds;
      visibleTranscriptMinSeq = previous.visibleTranscriptMinSeq;
      incrementalTail = true;
    } else if (sameScope && previous && stableBoundaries && previous.itemsRef
      && previous.itemsRef.length > 0
      && authoritativeItems.length > previous.itemsRef.length
      && authoritativeItems[0] === previous.itemsRef[0]
      && authoritativeItems[previous.itemsRef.length - 1] === previous.itemsRef[previous.itemsRef.length - 1]) {
      // Boundary-checked tail append (live streaming): validate the delta and mutate the derived maps in O(delta).
      const oldLength = previous.itemsRef.length;
      const seen = new Set<string>();
      let validDelta = true;
      for (let index = oldLength; index < authoritativeItems.length; index++) {
        const id = authoritativeItems[index]!.id;
        if (typeof id !== "string" || id.length === 0 || previous.anchors.has(id) || seen.has(id)) {
          validDelta = false;
          break;
        }
        seen.add(id);
      }
      if (validDelta) {
        anchors = previous.anchors;
        order = previous.order;
        turnIds = previous.turnIds;
        visibleTranscriptMinSeq = previous.visibleTranscriptMinSeq;
        for (let index = oldLength; index < authoritativeItems.length; index++) {
          const item = authoritativeItems[index]!;
          anchors.set(item.id, u7WebItemCausalSeq(item));
          order.push(item.id);
          const turnId = typeof item.turn_id === "string" && item.turn_id.length > 0 ? item.turn_id : null;
          if (turnId !== null) turnIds.set(item.id, turnId);
          const transcriptSeq = item.seq ?? u7WebItemCausalSeq(item);
          if (typeof transcriptSeq === "number" && Number.isFinite(transcriptSeq) && transcriptSeq > 0) {
            visibleTranscriptMinSeq = visibleTranscriptMinSeq === undefined
              ? transcriptSeq : Math.min(visibleTranscriptMinSeq, transcriptSeq);
          }
        }
        incrementalTail = true;
      }
    }
    if (!incrementalTail) {
      anchors = new Map<string, number>();
      order = [];
      turnIds = new Map<string, string>();
      visibleTranscriptMinSeq = undefined;
      for (const item of authoritativeItems) {
        anchors.set(item.id, u7WebItemCausalSeq(item));
        order.push(item.id);
        const turnId = typeof item.turn_id === "string" && item.turn_id.length > 0 ? item.turn_id : null;
        if (turnId !== null) turnIds.set(item.id, turnId);
        const transcriptSeq = item.seq ?? u7WebItemCausalSeq(item);
        if (typeof transcriptSeq === "number" && Number.isFinite(transcriptSeq) && transcriptSeq > 0) {
          visibleTranscriptMinSeq = visibleTranscriptMinSeq === undefined
            ? transcriptSeq : Math.min(visibleTranscriptMinSeq, transcriptSeq);
        }
      }
    }
    const orderUnchanged = incrementalTail ? true : Boolean(sameScope && previous
      && previous.order.length === order.length
      && order.every((id, index) => previous.order[index] === id));
    const suppressTransition = Boolean(sameScope && previous?.suppressNext);
    const nextTrack = {
      scope: feedRewindScope,
      epoch: live.replaceEpoch ?? 0,
      history: live.history ?? "",
      order,
      anchors,
      turnIds,
      itemsRef: authoritativeItems,
      visibleTranscriptMinSeq,
      suppressNext: false,
      transcriptFloor: live.clearFloorSeq,
      feedFloor: feedFloorSeq,
      feedFloorAt: feedFloorAtNs ?? null,
      beforeClear: beforeClearOpen,
    };
    feedRewindTrack.current = nextTrack;
    // One idempotent reconciliation path for deferred branch-rewind cards. It is a no-op while the pre-clear history
    // view is active, when no rewind context exists, or when the stored context already matches this snapshot, so it
    // can run on every transcript scope and trim transition without copying or causing a render loop.
    const reconcileDeferredRewind = () => {
      if (beforeClearOpen) return;
      const extended = reconcileFeedBranchRewind(sid, authoritativeItems, earlierHistoryPending);
      if (!extended) return;
      setFeedRewindState((current) => (
        current?.scope === feedRewindScope && current.rewind !== extended
          ? { scope: feedRewindScope, rewind: extended }
          : current
      ));
    };
    // A clear page (two-stage empty page or batched replacement) resets any prior branch-rewind filter instead of
    // creating an empty visibleItemIds rewind that would drop post-clear anchored cards.
    if (anchors.size === 0) {
      clearFeedBranchRewind(sid);
      resetFeedRewindState();
      return;
    }
    if (!previous || !sameScope) {
      resetFeedRewindState();
      reconcileDeferredRewind();
      return;
    }
    if (boundaryChanged) {
      clearFeedBranchRewind(sid);
      resetFeedRewindState();
      if (orderUnchanged) {
        const floorSeq = Math.max(live.clearFloorSeq ?? 0, feedFloorSeq ?? 0);
        const postClearPage = floorSeq > 0 && authoritativeItems.length > 0
          && authoritativeItems.every((item) => (item.seq ?? u7WebItemCausalSeq(item)) > floorSeq);
        const feedLeadsTranscript = live.clearFloorSeq === undefined || feedFloorSeq !== live.clearFloorSeq;
        nextTrack.suppressNext = !postClearPage
          && (transcriptBoundaryMoved || ((feedBoundaryMoved || feedFloorAtMoved) && feedLeadsTranscript));
      }
      return;
    }
    if (beforeClearChanged) {
      // Switching the before-clear history view, in place or by a window a jump opens onto it (#42548), is not a clear
      // boundary or a branch rewrite: reset only the display rewind state and keep the store rewind filter for late stale
      // pages. Leaving before-clear reconciles deferred cards against the
      // already-loaded live transcript snapshot.
      resetFeedRewindState();
      reconcileDeferredRewind();
      return;
    }
    if (previous.order.length === 0) {
      resetFeedRewindState();
      reconcileDeferredRewind();
      return;
    }
    if (incrementalTail) {
      // Unchanged or boundary-checked tail append: the derived order/maps already match the snapshot and no id was
      // removed, so skip rebuilding the index and reconcile deferred cards in place.
      if (suppressTransition) nextTrack.suppressNext = true;
      reconcileDeferredRewind();
      return;
    }
    const previousIndex = new Map(previous.order.map((id, index) => [id, index]));
    const removed = new Set(previous.order.filter((id) => !anchors.has(id)));
    if (!removed.size) {
      if (suppressTransition) nextTrack.suppressNext = true;
      // Older pages loaded while scrolling up (or forward pages of a live turn) extend the stored rewind's visible
      // anchors, so cards anchored to them resolve without the unknown-anchor fallback.
      reconcileDeferredRewind();
      return;
    }
    let lastRetained = -1;
    for (const id of anchors.keys()) {
      const index = previousIndex.get(id);
      if (index !== undefined && index > lastRetained) lastRetained = index;
    }
    if (suppressTransition) {
      // Suppression only covers a full clear-page replacement with no retained prefix. A retained prefix is a real
      // branch rewrite and must run the removed-item retirement checks.
      if (lastRetained < 0) {
        resetFeedRewindState();
        reconcileDeferredRewind();
        return;
      }
      nextTrack.suppressNext = false;
    }
    const epochChanged = (live.replaceEpoch ?? 0) !== previous.epoch;
    const historyChanged = previous.history !== "" && live.history !== "" && previous.history !== live.history;
    const removedTail = [...removed].every((id) => (previousIndex.get(id) ?? -1) > lastRetained);
    if (!epochChanged && !historyChanged && !removedTail) {
      // A non-rewind leading-slice / prefix trim still reconciles deferred cards against the new snapshot without
      // recording a branch rewrite or reloading the feed.
      reconcileDeferredRewind();
      return;
    }
    let toTurn = 0;
    for (const [id, seq] of previous.anchors) if (anchors.has(id)) toTurn = Math.max(toTurn, seq);
    const removedTurnIds = new Set<string>(removed);
    for (const id of removed) {
      const turnId = previous.turnIds.get(id);
      if (turnId) removedTurnIds.add(turnId);
    }
    const survivingTurnIds = new Set<string>();
    for (const id of anchors.keys()) survivingTurnIds.add(id);
    for (const turnId of turnIds.values()) survivingTurnIds.add(turnId);
    const baseRewind: FeedBranchRewind = {
      toTurn,
      anchorCausalSeqs: previous.anchors,
      removedItemIds: removed,
      removedTurnIds,
      visibleItemIds: new Set(anchors.keys()),
      survivingTurnIds,
      earlierHistoryPending,
      ...(visibleTranscriptMinSeq !== undefined ? { visibleTranscriptMinSeq } : {}),
    };
    const retiredCardIds = new Set(liveFeedNow.current.filter((card) => feedCardBranchRewindVerdict(card, baseRewind) === "retire").map((card) => card.id));
    const rewind: FeedBranchRewind = { ...baseRewind, retiredCardIds };
    const appliedRewind = applyFeedBranchRewind(sid, rewind);
    setFeedRewindState({ scope: feedRewindScope, rewind: appliedRewind });
    reconcileDeferredRewind();
    void loadFeed(sid, { main: isMain });
  }, [assistant, authoritativeItems, earlier.liveHasMore, feedFloorAtNs, feedFloorSeq, feedRewindScope, isMain, beforeClearOpen, live.clearFloorSeq,
    live.history, live.replaceEpoch, resetFeedRewindState, sid, tr.hasMore]);
  const activeFeedRewind = feedRewindState?.scope === feedRewindScope ? feedRewindState.rewind : undefined;
  const compactingTail = compactingOnly && !detached && !viewingHistory;
  // Historical windows use their own transcript evidence for model footers.
  const liveModelState = !viewingHistory && !detached;
  const askedModel = liveModelState ? effectiveRequestedModel(session) : undefined;
  // Reuse the pill's catalog without starting a read or following a pending switch. An embedded or direction-leader
  // assistant chat shows the assistant pill without the `assistant` prop, so follow the same classification.
  const replyCatalog = useSyncExternalStore(subscribeModelLists, () => session && askedModel
    ? modelList(isAssistantChat ? displayMachineId : mid, sessionLauncher(session), isAssistantChat ? "assistant" : undefined, sessionModelHost(session)).list
    : undefined, () => undefined);
  const askedAliases = useMemo(() => replyAliases(replyCatalog?.models, askedModel), [askedModel, replyCatalog]);
  const replyModelAgent = liveModelState ? session?.agent : undefined;
  const activeModelFallback = liveModelState ? session?.model_fallback : undefined;
  const reportedModels = liveModelState ? session?.reported_models : undefined;
  const liveStreamingOwner = Boolean(live.streamingInput && streaming);
  const { allLines, inlineBackgroundFold } = useMemo(() => {
    const { lines, inlineBackgroundFold: folded } = projectChatLines(displayItems, {
      live: !viewingHistory && lastLive && (!outgoing || liveStreamingOwner), background: foldBackground, main: isMain, fullLog,
      collaborationRoles, detachBackground, pushGrading, latestReplyNeedsAttention, stale,
      needsYou: waitingOnUser, statusUnknown: stateUnknown, confirmingEmpty: compactingTail,
      activePending, roundLocks: viewingHistory ? undefined : live.roundLocks, roundClasses: viewingHistory ? undefined : live.roundClasses, foldClasses: adoptedFoldClasses, asked: askedModel, askedAliases, replyModelAgent, activeModelFallback, reportedModels,
    });
    const stabilized = stabilizeLines(lastLines.current, lines);
    return {
      allLines: stabilized,
      inlineBackgroundFold: folded || (!detachBackground && !fullLog && (Boolean(adoptedPolicy?.foldClasses) || stabilized.some((line) => line.kind === "background_fold"))),
    };
  }, [displayItems, viewingHistory, lastLive, outgoing, liveStreamingOwner, foldBackground, isMain, fullLog, collaborationRoles,
    detachBackground, pushGrading, adoptedPolicy, adoptedFoldClasses, latestReplyNeedsAttention, stale, waitingOnUser, stateUnknown,
    compactingTail, activePending, live.roundLocks, live.roundClasses, askedModel, askedAliases, replyModelAgent, activeModelFallback, reportedModels]);
  lastLines.current = allLines;
  // The timeline split and the assistant display use the same history boundary: one feed walk per items change.
  const oldestLoadedTime = useMemo(() => loadedFrom(displayItems), [displayItems]);
  const historyFrom = tr.hasMore ? oldestLoadedTime : undefined;
  // Background coverage waits during startup. A reader scrolling back or navigating needs the cards immediately.
  const openingFeed = isMain && !away && feedNavigation !== sessionKey;
  // The part before a clear reads its own cards (earlierFeed above), so the live feed does not page back into it.
  useEarlierFeed(assistant && live.firstRead && !beforeClearOpen ? sid : undefined, oldestLoadedTime, openingFeed);
  // While a transcript is still loading its first page, tr.items is empty and historyFrom is undefined: hold
  // unanchored timelineFeed cards for Assistant chats, and keep the same unanchored state for outbox placement in both
  // chat modes (a send's feedback must not make restored failures look anchored).
  const unanchoredTranscript = tr.loading && !tr.firstRead && !displayItems.length;
  const holdUnanchoredFeed = Boolean(assistant && unanchoredTranscript);
  const insideFeedIds = useMemo(
    () => adoptedPolicy?.inside(displayFeed.filter((item) => feedItemDrawn(item, assistantPlans, assistantLater))),
    [adoptedPolicy, displayFeed, assistantPlans, assistantLater],
  );
  const timelineVerdictIds = useMemo(
    () => adoptedPolicy
      ? new Set(displayFeed.filter((item) => Boolean(item.timeline)).map((item) => item.id))
      : undefined,
    [adoptedPolicy, displayFeed],
  );
  // Unpromoted supervision goes straight to Background activity, including its feed cards and live trace.
  const quiet = useMemo(() => {
    const through = detached && Date.parse(displayItems.at(-1)?.ts ?? "");
    const scoped = holdUnanchoredFeed ? NO_FEED : through === false ? displayFeed : Number.isFinite(through) ? displayFeed.filter((item) => Date.parse(item.at) <= through) : NO_FEED;
    return splitBackgroundActivity(allLines, scoped, historyFrom, {
      plans: assistantPlans, todos: assistantTodos, foldClasses: adoptedFoldClasses, insideFeedIds, timelineVerdictIds,
    });
  }, [allLines, displayFeed, historyFrom, detached, displayItems, holdUnanchoredFeed, assistantPlans, assistantTodos, adoptedFoldClasses, insideFeedIds, timelineVerdictIds]);
  const detachedActivityNow = useRef(quiet.activity);
  detachedActivityNow.current = inlineBackgroundFold
    ? quiet.activity.filter((entry) => entry.line.foldCategory === undefined)
    : quiet.activity;
  const activityFeedByLine = useMemo(() => {
    if (!inlineBackgroundFold || !quiet.activity.length) return undefined;
    return new Map(quiet.activity.map((entry) => [entry.line.id, entry.feed]));
  }, [inlineBackgroundFold, quiet.activity]);
  const timelineSource = useMemo(() => {
    if (!inlineBackgroundFold) return quiet.timeline;
    return allLines.filter((line) => line.kind !== "supervision" || !line.activity || line.foldCategory !== undefined);
  }, [inlineBackgroundFold, quiet.timeline, allLines]);
  const backgroundTail = quiet.timeline.at(-1) !== allLines.at(-1);
  const settledTranscript = !detached && !viewingHistory && !working && !lastLive && !waitingOnUser && !stale;
  const errorSession = settledTranscript && !backgroundTail ? session : undefined;
  const rawTimeline = useMemo(() => withSessionTurnError(timelineSource, errorSession), [timelineSource, errorSession]);
  // Before declaring a settled trailing turn "No response returned", force one bounded, deduplicated full-page reread
  // so in-place completions written at an already-covered seq (such as Antigravity PLANNER_RESPONSE RUNNING -> DONE)
  // are recovered instead of flashing an empty-response fallback, and hold a brief post-working settle window so a
  // final assistant text item arriving shortly after the idle status push does not flash empty.
  const chatScope = `${mid}/${sid}`;
  const pageEpoch = live.pageEpoch ?? 0;
  const emptyVerifyRef = useRef<{
    chat: string;
    activeAtEpoch: number;
    wasWorking: boolean;
    workingUser?: string;
    workingEndedAt?: number;
    wasActiveOrDegraded: boolean;
    episodeWorked: boolean;
    episode: number;
    attempts: Map<string, number>;
    inFlightKey?: string;
  }>({ chat: chatScope, activeAtEpoch: -1, wasWorking: false, wasActiveOrDegraded: false, episodeWorked: false, episode: 0, attempts: new Map() });
  const [emptyConfirmed, setEmptyConfirmed] = useState<{ chat: string; key: string; episode: number; epoch: number } | null>(null);
  const [emptyVerifyFailed, setEmptyVerifyFailed] = useState<{ chat: string; key: string; episode: number; epoch: number } | null>(null);
  const [emptyGraceDone, setEmptyGraceDone] = useState<{ chat: string; key: string; episode: number } | null>(null);
  if (emptyVerifyRef.current.chat !== chatScope) {
    emptyVerifyRef.current = { chat: chatScope, activeAtEpoch: -1, wasWorking: false, wasActiveOrDegraded: false, episodeWorked: false, episode: 0, attempts: new Map() };
  }
  const hasReplyPreview = !detached && !viewingHistory && (!outgoing || Boolean(live.streamingInput)) && Boolean(replyPreview) && streamEnded && canShowPreview;
  const activeOrDegraded = !detached && !viewingHistory && (working || lastLive || hasReplyPreview || waitingOnUser || stateUnknown || Boolean(live.partial) || Boolean(live.replacing));
  if (working !== emptyVerifyRef.current.wasWorking) {
    if (working) emptyVerifyRef.current.attempts.clear();
    else emptyVerifyRef.current.workingEndedAt = Date.now();
  }
  if (working && !outgoing) emptyVerifyRef.current.workingUser = lastSeg?.user?.id;
  emptyVerifyRef.current.wasWorking = working;
  if (activeOrDegraded) {
    if (!emptyVerifyRef.current.wasActiveOrDegraded) {
      emptyVerifyRef.current.episode += 1;
      emptyVerifyRef.current.episodeWorked = working;
    } else if (working) {
      emptyVerifyRef.current.episodeWorked = true;
    }
    if (pageEpoch > emptyVerifyRef.current.activeAtEpoch) emptyVerifyRef.current.activeAtEpoch = pageEpoch;
  } else if (emptyVerifyRef.current.wasActiveOrDegraded && !live.firstRead && pageEpoch === 0) {
    // Transitioned out of active/pending before the initial readPage settled; verify once it lands.
    emptyVerifyRef.current.activeAtEpoch = Math.max(emptyVerifyRef.current.activeAtEpoch, 1);
  }
  emptyVerifyRef.current.wasActiveOrDegraded = activeOrDegraded;
  const rawLast = rawTimeline.at(-1);
  const canVerifyTurn = settledTranscript && !hasReplyPreview && !stateUnknown && !reCtl?.items;
  const emptyCandidateKey = canVerifyTurn &&
    rawLast?.kind === "segment" && rawLast.seg.emptyResponse && rawLast.seg.user
    ? `${rawLast.id}|${rawLast.seg.user.id}`
    : undefined;
  const verifyEpisode = emptyVerifyRef.current.episode;
  const needsPageConfirm = Boolean(
    emptyCandidateKey &&
    Boolean(live.refresh) &&
    (pageEpoch <= emptyVerifyRef.current.activeAtEpoch || Boolean(live.liveUpdatedAfterPage)),
  );
  const alreadyConfirmed = Boolean(
    emptyCandidateKey &&
    emptyConfirmed &&
    emptyConfirmed.chat === chatScope &&
    emptyConfirmed.key === emptyCandidateKey &&
    emptyConfirmed.episode === verifyEpisode &&
    emptyConfirmed.epoch === pageEpoch,
  );
  const confirmFailed = Boolean(
    emptyCandidateKey &&
    emptyVerifyFailed &&
    emptyVerifyFailed.chat === chatScope &&
    emptyVerifyFailed.key === emptyCandidateKey &&
    emptyVerifyFailed.episode === verifyEpisode &&
    emptyVerifyFailed.epoch === pageEpoch,
  );
  const emptyAttempts = emptyCandidateKey ? (emptyVerifyRef.current.attempts.get(emptyCandidateKey) ?? 0) : 0;
  const needsConfirmRead = Boolean(
    emptyCandidateKey &&
    needsPageConfirm &&
    !alreadyConfirmed &&
    !confirmFailed &&
    (emptyAttempts < 2 || emptyVerifyRef.current.inFlightKey === emptyCandidateKey),
  );
  const unverifiedEmpty = Boolean(emptyCandidateKey && needsPageConfirm && !alreadyConfirmed);
  const needsEmptyGrace = Boolean(
    emptyCandidateKey &&
    emptyVerifyRef.current.episodeWorked &&
    Boolean(live.refresh) &&
    !(emptyGraceDone && emptyGraceDone.chat === chatScope && emptyGraceDone.key === emptyCandidateKey && emptyGraceDone.episode === verifyEpisode),
  );
  const confirmingEmpty = unverifiedEmpty || needsEmptyGrace;
  const rawLastUser = rawLast?.kind === "segment" ? rawLast.seg.user?.id : undefined;
  // Only load recovery for an unfinished turn. Narration can look like an answer before the final text is saved.
  const emptyUser = canVerifyTurn && !confirmingEmpty && emptyVerifyRef.current.episodeWorked &&
    rawLastUser === emptyVerifyRef.current.workingUser && Date.now() - (emptyVerifyRef.current.workingEndedAt ?? -Infinity) < EMPTY_TURN_RECENT_MS &&
    rawLast?.kind === "segment" && !rawLast.seg.cut &&
    (emptyCandidateKey || (rawLast.seg.answer && savedReply(live.items)?.id !== rawLast.seg.answer.id)) ? rawLast.seg.user : undefined;
  const watching = !detached && !viewingHistory && !reCtl?.items && live.firstRead;
  useEffect(() => {
    recoveryScope.view = { items: live.items, catchUp: live.catchUp, emptyUser, episode: verifyEpisode,
      idle, notLive: live.notLive, watching, background: foldBackground, wide: fullLog || inlineBackgroundFold, detach: detachBackground };
    if (recoveryScope.recovery) recoveryScope.recovery.sync();
    else if (emptyUser && live.catchUp) withChatRecovery(recoveryScope, (tracker) => tracker.sync());
  }, [recoveryScope, live.items, live.catchUp, live.notLive, emptyUser, verifyEpisode, idle, watching, foldBackground, fullLog, inlineBackgroundFold, detachBackground]);
  // The check above looks only at the last line. A turn this page saw open that ends without its reply in hand can be
  // pushed off the end before that reply is read: a message sent, queued or worked on right after it takes the last
  // line. Such a turn gets one confirming full-page reread (and the settle grace) wherever it sits before it may say
  // "No response returned"; one the check above already showed empty is not asked again.
  const openTurnsRef = useRef<OpenTurns>(newOpenTurns(chatScope));
  if (openTurnsRef.current.chat !== chatScope) openTurnsRef.current = newOpenTurns(chatScope);
  const openTurns = openTurnsRef.current;
  if (rawLast?.kind === "segment" && rawLastUser && !detached && !viewingHistory) {
    if (emptyCandidateKey && !confirmingEmpty) {
      openTurns.open.delete(rawLastUser);
      remember(openTurns.shown, rawLastUser);
    } else if ((rawLast.live || confirmingEmpty) && !openTurns.shown.has(rawLastUser)) {
      remember(openTurns.open, rawLastUser);
    }
  }
  const [, setOpenTurnsChecked] = useState(0);
  const rawLastKey = rawLast ? emptyResponseKey(rawLast) : undefined;
  const activeOutgoingLastKey = !detached && !viewingHistory && !reCtl?.items && outgoing > 0 && rawLastUser &&
    openTurns.open.has(rawLastUser) && ((state === "working" && !session?.background_working) || liveStreamingOwner || hasReplyPreview)
    ? rawLastKey : undefined;
  const unconfirmedEmpty = detached || viewingHistory || reCtl?.items
    ? ""
    : unconfirmedEmptyResponses(rawTimeline, (user) => openTurns.open.has(user))
      // the last line is the check above's, unless a message of this page's is on its way after it
      .filter((key) => (outgoing > 0 || key !== rawLastKey) && key !== activeOutgoingLastKey && key !== emptyCandidateKey && !openTurns.done.has(key))
      .join("\n");
  const lines = useMemo(() => {
    const hidden = new Set(unconfirmedEmpty ? unconfirmedEmpty.split("\n") : []);
    if (activeOutgoingLastKey) hidden.add(activeOutgoingLastKey);
    const unconfirmed = withoutEmptyResponses(rawTimeline, hidden);
    const settled = confirmingEmpty ? withoutTrailingEmptyResponse(unconfirmed) : unconfirmed;
    return plain ? plainChatLines(settled) : settled;
  }, [confirmingEmpty, rawTimeline, unconfirmedEmpty, activeOutgoingLastKey, plain]);

  // --- Derivations shared by grouping and the render-time failed-bubble placement -----------------------------
  // Moved above groupAssistantLines so grouping breaks at the exact same `placed.before` anchors the render uses
  // (no loading-window drift). All inputs (lines, outbox, pending sends, session) are available here.
  const liveSeg = useMemo(() => {
    const live = lines.flatMap((l) => l.kind === "supervision" ? l.lines : [l]).findLast((l) => l.kind === "segment" && l.live);
    return live?.kind === "segment" ? live.seg : undefined;
  }, [lines]);
  const waitingPending = shownPending.some((p) => p.waits);
  const postingPending = shownPending.some((p) => p.posting);
  const prePromoteHandoff = shownPending.some((p) => p.queueAccepted && !p.handoff);
  const handoffPending = prePromoteHandoff || shownPending.some((p) => p.handoff);
  const acceptedPending = !postingPending && shownPending.length > 0 && (state !== "working" || handoffPending) && !liveSeg;
  const hasUnconfirmedOutbox = sendFeedbackFlightId !== undefined
    && renderedOutbox.some((e) => e.id === sendFeedbackFlightId && e.state === "failed" && e.inDoubt);
  const feedbackOwnedByLive = Boolean(liveSeg);
  const sendFeedbackShown = sendFeedback === "unknown"
    ? (feedbackOwnedByLive || hasUnconfirmedOutbox ? "" : sendFeedback)
    : feedbackOwnedByLive ? "" : sendFeedback;
  const hasFeedback = Boolean(
    (!feedbackOwnedByLive && (waitingPending || prePromoteHandoff)) ||
    (sendFeedback !== undefined ? Boolean(sendFeedbackShown) : (!feedbackOwnedByLive && (postingPending || acceptedPending || outbox.some((e) => e.state === "sending") || (starting && outgoing > 0)))),
  );
  const itemsLoadError = !tr.items.length ? (tr.pageError || tr.error) : (tr.anchored === false || tr.pageErrorKind === "edge_auth") ? (tr.pageError ?? "") : "";
  const feedPending = Boolean((tr.loading || live.cacheRefreshing || tr.reloading || tr.retrying) && !itemsLoadError && !detached && !notFound && !viewingHistory);
  const [slowFeedLoad, setSlowFeedLoad] = useState(false);
  const [slowFeedAttempt, setSlowFeedAttempt] = useState(0);
  useEffect(() => {
    setSlowFeedLoad(false);
    if (!feedPending) return;
    const timer = window.setTimeout(() => setSlowFeedLoad(true), 5000);
    return () => window.clearTimeout(timer);
  }, [mid, sid, feedPending, slowFeedAttempt]);
  const showItemsLoadError = Boolean((itemsLoadError || slowFeedLoad) && !detached && !notFound);
  // The hub refused the first page because the chat's computer is being updated (node_updating, #35788).
  const itemsUpdating = tr.pageErrorKind === "updating";
  // Keep empty-transcript "Loading chat" and inline "Processing…" mutually exclusive so at most one loader shows.
  // In embedded side panels (where ItemsLoadErrorHint is omitted), keep the skeleton visible beneath the slow-load
  // retry banner while the initial page is still in flight.
  const loadingChat = tr.loading && !tr.items.length && !opening && !hasFeedback && (!showItemsLoadError || Boolean(embedded && slowFeedLoad && !itemsLoadError));
  useReportSessionLoading(mid, sid, loadingChat || Boolean(slowFeedLoad && !itemsLoadError && !tr.items.length));
  // While the first transcript page is not anchored, restored failed bubbles wait for the transcript; in-flight sends
  // and failures from this page stay visible for immediate feedback.
  const unanchored = loadingChat || holdUnanchoredFeed || unanchoredTranscript;
  // Review turns that lack positive closure (answer or successful terminal tool) or sit by an error, computed on the
  // error-aware raw projection before emptyResponse is cleared. This is state-independent so stale / needs_you /
  // pending / stateUnknown / compactingTail / idle-no-receipt are all covered by the same root criterion.
  const blockedReviewIds = useMemo(() => collectBlockedReviewIds(rawTimeline), [rawTimeline]);

  const liveRefreshRef = useRef(live.refresh);
  liveRefreshRef.current = live.refresh;
  const latestPageEpochRef = useRef(pageEpoch);
  latestPageEpochRef.current = pageEpoch;
  const staleRef = useRef(stale);
  staleRef.current = stale;
  useEffect(() => {
    if (!needsConfirmRead || !emptyCandidateKey) return;
    const refresh = liveRefreshRef.current;
    if (!refresh) return;
    const verify = emptyVerifyRef.current;
    if (verify.inFlightKey === emptyCandidateKey) return;
    const used = verify.attempts.get(emptyCandidateKey) ?? 0;
    if (used >= 2) return;
    verify.attempts.set(emptyCandidateKey, used + 1);
    verify.inFlightKey = emptyCandidateKey;
    let cancelled = false;
    const triggerEpisode = verify.episode;
    const targetChat = chatScope;
    const targetKey = emptyCandidateKey;
    void Promise.resolve()
      .then(() => refresh())
      .then((res) => res !== false, () => false)
      .then((ok) => {
        if (verify.inFlightKey === targetKey) verify.inFlightKey = undefined;
        if (cancelled || emptyVerifyRef.current.chat !== targetChat) return;
        if (!ok || staleRef.current) {
          setEmptyVerifyFailed({ chat: targetChat, key: targetKey, episode: triggerEpisode, epoch: latestPageEpochRef.current });
          return;
        }
        setEmptyVerifyFailed(null);
        setEmptyConfirmed({ chat: targetChat, key: targetKey, episode: triggerEpisode, epoch: latestPageEpochRef.current });
      });
    return () => {
      cancelled = true;
      if (verify.inFlightKey === targetKey) verify.inFlightKey = undefined;
    };
  }, [needsConfirmRead, emptyCandidateKey, chatScope, verifyEpisode, pageEpoch]);
  useEffect(() => {
    if (!needsEmptyGrace || !emptyCandidateKey) return;
    const targetChat = chatScope;
    const targetKey = emptyCandidateKey;
    const targetEpisode = verifyEpisode;
    const timer = window.setTimeout(() => {
      if (emptyVerifyRef.current.chat !== targetChat) return;
      setEmptyGraceDone({ chat: targetChat, key: targetKey, episode: targetEpisode });
    }, EMPTY_TURN_SETTLE_MS);
    return () => clearTimeout(timer);
  }, [needsEmptyGrace, emptyCandidateKey, chatScope, verifyEpisode]);
  const openConfirmKey = stale || !unconfirmedEmpty
    ? ""
    : unconfirmedEmpty.split("\n").filter((key) => openTurns.failedAt.get(key) !== pageEpoch).join("\n");
  useEffect(() => {
    if (!openConfirmKey || openTurns.inFlight) return;
    const refresh = liveRefreshRef.current;
    if (!refresh) return;
    openTurns.inFlight = true;
    const keys = openConfirmKey.split("\n");
    const triggerEpoch = pageEpoch;
    const read = Promise.resolve()
      .then(() => refresh())
      .then((res) => res !== false, () => false);
    const grace = new Promise<void>((resolve) => { window.setTimeout(resolve, EMPTY_TURN_SETTLE_MS); });
    void Promise.all([read, grace]).then(([ok]) => {
      openTurns.inFlight = false;
      if (openTurnsRef.current !== openTurns) return;
      if (!ok || staleRef.current) {
        for (const key of keys) openTurns.failedAt.set(key, triggerEpoch);
        setOpenTurnsChecked((n) => n + 1);
        return;
      }
      for (const key of keys) {
        openTurns.failedAt.delete(key);
        remember(openTurns.done, key);
      }
      setOpenTurnsChecked((n) => n + 1);
    });
  }, [openConfirmKey, openTurns]);
  // a DayLine over the first line of each new calendar day (#8160); day-only keys keep them stable as pages and
  // midnight arrivals land. Days the earlier stretches already open with a divider are not repeated here.
  const dayTaken = useMemo(() => new Set(earlier.stretchDays), [earlier.stretchDays]);
  const dayRows = useMemo(
    () => withDayDividers(lines).filter((row) => {
      const d = dayRowKey(row);
      return d === undefined || !dayTaken.has(d);
    }),
    [lines, dayTaken],
  );
  // the permission mode changes the hub recorded (#10297), each among the rows at its time, read when the chat opens and
  // when its mode or a waiting restart changes, nothing else; their code and words load with an Agent's chat. While older history is
  // still to load (or sits in an earlier engine's stretch), a change from before the first loaded item waits for it.
  const [modes, setModes] = useState<ModeChanges>();
  const modeKey = `${session?.permission_mode}|${session?.bypass_pending}`;
  useEffect(() => {
    if (assistant) return;
    const ctl = new AbortController();
    void import("../../chat/mode-changes").then((kit) => kit.watchModeChanges(mid, sid, modeKey, ctl.signal, kit, setModes), () => {});
    return () => ctl.abort();
  }, [mid, sid, assistant, modeKey]);
  const chatRows: ChatRowWithModes[] = useMemo(
    () => (modes?.scope === `${mid}/${sid}` ? modes.kit.withModeChanges(dayRows, modes.changes, tr.hasMore || earlier.stretches.length > 0 ? earlier.liveItems : undefined) : dayRows),
    [modes, mid, sid, dayRows, tr.hasMore, earlier.stretches.length, earlier.liveItems],
  );
  const feedFrom = assistant ? historyFrom : undefined;
  const sectionScope = !embedded && !chrome && !notFound && !archivedHere && !readOnlySession && !viewingHistory && !detached &&
    (freshSession || (isPersistentAssistant && assistantInfo?.auto_fresh_segment?.enabled &&
      skillManager && assistantInfo.manager === skillManager))
    ? JSON.stringify([skillManager, draftKey, live.clearFloorSeq]) : undefined;
  const [autoFreshSection, setAutoFreshSection] = useState<AutoFreshSection>();
  const section = autoFreshSection?.scope === sectionScope ? autoFreshSection : undefined;
  // The old rows stay up while a history told anew is read, and so do their sections.
  const sectionStart = useRef({ key: sessionKey, seq: Infinity });
  if (!live.replacing || sectionStart.current.key !== sessionKey) {
    sectionStart.current = { key: sessionKey, seq: live.firstRead && !live.replacing ? (tr.hasMore ? firstLiveSeq : 0) : Infinity };
  }
  const oldestSectionSeq = sectionStart.current.seq;
  const [sessionFoldChoice, setSessionFoldChoice] = useState<{ key: string; mode: "expanded" | "collapsed" }>();
  const uncoveredBoundaryRef = useRef<{ key: string; uncovered: boolean } | null>(null);
  const pendingCollapseScrollRef = useRef(false);
  const activeBoundaryKey = section?.manual && section.manual.afterSeq > 0
    ? JSON.stringify([sectionScope, section.manual.ordinal])
    : undefined;
  const settledOldestSeq = live.firstRead && Number.isFinite(oldestSectionSeq)
    ? oldestSectionSeq
    : undefined;
  const boundaryCovered = Boolean(
    activeBoundaryKey && settledOldestSeq !== undefined && settledOldestSeq <= section!.manual!.afterSeq + 1,
  );
  const foldKey = boundaryCovered ? activeBoundaryKey : undefined;
  // Distinguish initial landing (boundary already within the first loaded page -> collapse by default) from a long
  // active segment whose boundary only enters the loaded range after the reader scrolls up to load earlier history
  // (keep expanded automatically so newly paged history does not snap shut mid-scroll).
  if (!activeBoundaryKey) {
    uncoveredBoundaryRef.current = null;
  } else if (settledOldestSeq !== undefined && uncoveredBoundaryRef.current?.key !== activeBoundaryKey) {
    uncoveredBoundaryRef.current = { key: activeBoundaryKey, uncovered: !boundaryCovered };
  }
  const autoExpandedOnScroll = Boolean(
    foldKey && uncoveredBoundaryRef.current?.key === foldKey && uncoveredBoundaryRef.current.uncovered,
  );
  const foldChoice = foldKey && sessionFoldChoice?.key === foldKey ? sessionFoldChoice.mode : undefined;
  const collapsed = Boolean(foldKey && (foldChoice ? foldChoice === "collapsed" : !autoExpandedOnScroll));
  const earlierExpanded = Boolean(foldKey && !collapsed);
  const earlierSegmentCount = section?.manual ? section.boundaries.indexOf(section.manual) + 1 : 0;
  const manualBoundaryRowKey = section?.manualBoundaryKey;
  const collapse = useCallback(() => {
    stopGlide();
    landing.current = null;
    readingAnchor.current = null;
    semanticAnchor.current = null;
    clearKeptPlace();
    pendingCollapseScrollRef.current = true;
    // the pill goes with the section: its sync (a layout effect) hides it before paint
    setSessionFoldChoice(foldKey ? { key: foldKey, mode: "collapsed" } : undefined);
  }, [stopGlide, clearKeptPlace, foldKey]);
  const assistantLines = useMemo(() => {
    if (!assistant || holdUnanchoredFeed) return NO_DISPLAY_LINES;
    // include_before_clear=1 reads the historical segment above the clear boundary, and a jump to an older message can
    // open a window onto it (#42548): project its items and anchored cards without clipping them against the active
    // default clear_floor_seq or after-clear feed fence. A window onto the part after the clear stays clipped.
    const beforeClearHistory = beforeClearOpen;
    const u7ClearFloor = beforeClearHistory ? 0 : u7ClearFloorInclusive(live.clearFloorSeq ?? feedFloorSeq);
    const rows = displayLines(lines, plain ? plainFeed(quiet.timelineFeed) : quiet.timelineFeed, feedFrom, {
      items: displayItems,
      conversation: sid,
      settled: settledTranscript || viewingHistory || turnFailureActive,
      error: turnFailureActive,
      hasMore: Boolean(tr.hasMore),
      clearFloor: u7ClearFloor,
      feedClearFence: beforeClearHistory ? null : feedFence,
      feedClearFloorAtNs: beforeClearHistory ? null : feedFloorAtNs,
      branchRewind: beforeClearHistory || viewingHistory || reCtl?.items ? undefined : activeFeedRewind,
    });
    return section
      ? section.insertDivider(rows, oldestSectionSeq, section, collapsed, earlierExpanded ? collapse : undefined)
      : rows;
  }, [assistant, holdUnanchoredFeed, lines, plain, quiet.timelineFeed, feedFrom, section, oldestSectionSeq, collapsed, earlierExpanded, collapse,
    sid, live.clearFloorSeq, beforeClearOpen, feedFloorSeq, feedFence, feedFloorAtNs, displayItems, settledTranscript, viewingHistory,
    turnFailureActive, tr.hasMore, activeFeedRewind, reCtl?.items]);
  // Place failures against the rendered timeline lines so a collapsed manual fresh-session section cannot hide a
  // selected anchor and orphan its failed bubble (docs/SUPER_RULES.md Rule 5).
  const { placed, placedUndelivered, failedAnchorIds } = useMemo(() => {
    const visibleLines = assistant ? assistantLines.flatMap((d) => (d.kind === "chat" ? [d.line] : [])) : lines;
    const sentAt = (id: string) => ownSend(`${mid}/${sid}`, id)?.at;
    const nextPlaced = placeFailed(visibleLines, unanchored ? outboxWhileLoading(renderedOutbox) : renderedOutbox, historyFrom, sentAt);
    const nextUndelivered = placeUndelivered(visibleLines, detached || viewingHistory ? [] : unanchored ? keptUndelivered.filter((m) => m.state !== "failed") : keptUndelivered, historyFrom, sentAt);
    return {
      placed: nextPlaced,
      placedUndelivered: nextUndelivered,
      failedAnchorIds: nextPlaced.before.size + nextUndelivered.before.size === 0
        ? undefined
        : new Set([...nextPlaced.before.keys(), ...nextUndelivered.before.keys()]),
    };
  }, [assistant, assistantLines, lines, unanchored, renderedOutbox, detached, viewingHistory, keptUndelivered, historyFrom, mid, sid]);
  // A card pushed live has no class or lock yet. Ask once for each; until the answer it stays on the timeline.
  const askedFeedMeta = useRef(new WeakSet<FeedItem>());
  useEffect(() => {
    if (!adoptedPolicy?.foldClasses) return;
    const unread = displayFeed.filter((item) => !item.timeline
      && (lockedByBody(item) || item.kind === "routed")
      && !askedFeedMeta.current.has(item));
    if (!unread.length) return;
    for (const item of unread) askedFeedMeta.current.add(item);
    // The read starts before these cards' own timestamps: a Today briefing is dated at local midnight and would
    // otherwise sit behind the incremental watermark and never receive its verdict.
    const oldest = unread.map((item) => Date.parse(item.at)).filter(Number.isFinite).sort((a, b) => a - b)[0];
    if (oldest !== undefined) void loadFeed(sid, { main: isMain, beforeAt: new Date(oldest - 1).toISOString() });
  }, [adoptedPolicy, displayFeed, sid, isMain]);
  const groupedAssistantLines = useMemo(
    () => (assistant
      ? groupAssistantLines(assistantLines, {
        internalReviews: inlineBackgroundFold && (!adoptedFoldClasses || adoptedFoldClasses.has("settled_dispatch")),
        coalesceBackground: inlineBackgroundFold,
        autoRollover: !adoptedFoldClasses || adoptedFoldClasses.has("auto_rollover"),
        foldClasses: adoptedFoldClasses,
        insideFeedIds,
        timelineVerdictIds,
        plans: assistantPlans,
        todos: assistantTodos,
        failedAnchorIds,
        blockedReviewIds,
      })
      : NO_DISPLAY_LINES),
    [assistant, assistantLines, inlineBackgroundFold, adoptedFoldClasses, insideFeedIds, timelineVerdictIds, assistantPlans, assistantTodos, failedAnchorIds, blockedReviewIds],
  );
  // Whether the replacement page paints any row on the main timeline. A page whose rounds are all unpromoted
  // background rounds is split into Background activity and leaves the timeline empty; the rewrite cascade guard
  // must not lock older-page paging in that case (#25188).
  const timelineHasVisibleRows = assistant ? groupedAssistantLines.length > 0 : chatRows.length > 0;
  // where each card answer sits against its card (plan B, CardReplyNote): a day divider does not come between them
  const cardPlaces = useMemo(() => cardReplyPlaces(groupedAssistantLines.flatMap((d) => (d.kind === "day" ? [] : [d.kind === "chat" ? d.line : null]))), [groupedAssistantLines]);

  // A pending send or a folded/detached background round owns its own working state, leaving the previous reply's bar usable.
  const busySegment = useMemo(() => {
    if (!lastLive || outgoing || backgroundTail) return undefined;
    const index = lines.findLastIndex((line) => line.kind === "segment");
    if (index < 0) return undefined;
    if (lines.slice(index + 1).some((line) => line.kind === "supervision" && line.live)) return undefined;
    return lines[index].id;
  }, [lastLive, outgoing, backgroundTail, lines]);

  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const { projectedLivePage, projectedOtherPage } = earlier;
    projectedPages.current = [projectedLivePage, projectedOtherPage];
    const prevHistory = settledHistory.current;
    const nextReplaceEpoch = tr.replaceEpoch ?? 0;
    const nextReconcileEpoch = tr.reconcileEpoch ?? 0;
    const tailReconciled = prevHistory?.session === sessionKey &&
      nextReplaceEpoch === prevHistory.replaceEpoch &&
      nextReconcileEpoch !== prevHistory.reconcileEpoch;
    const historyRewritten = prevHistory?.session === sessionKey && !tailReconciled && (
      (prevHistory.history !== "" && historyNow !== "" && prevHistory.history !== historyNow) ||
      nextReplaceEpoch !== prevHistory.replaceEpoch
    );
    // Paging and the first HTTP or socket page can all insert history above the reader.
    const front = visibleHistoryFront(el, firstLiveSeq, hasStretches);
    const height = el.scrollHeight;
    const sameView = prevHistory?.el === el && prevHistory.scope === historyScope;
    const prepended = sameView && (
      front.live < prevHistory.front.live || front.stretch < prevHistory.front.stretch ||
      (front.stretch === prevHistory.front.stretch && front.stretchSeq < prevHistory.front.stretchSeq)
    );
    // Older feed entries can become visible when paging reaches the start, or arrive separately from transcript items.
    const rowsChanged = sameView && (prevHistory.items !== tr.items || prevHistory.assistantLines !== assistantLines);
    settledHistory.current = { el, session: sessionKey, scope: historyScope, history: historyNow, replaceEpoch: nextReplaceEpoch, reconcileEpoch: nextReconcileEpoch, front, items: tr.items, assistantLines, height,
      // changing to another conversation, `tr` is still the last one's in the first commit
      hub: (!prevHistory || prevHistory.session === sessionKey) && (tr.anchored !== false || !!prevHistory?.hub) };
    const saved = matchEarlierRead(el, scopeNow.current);
    const liveCommitted = Boolean(saved && projectedLivePage !== undefined && saved.pages.delete(projectedLivePage));
    const otherCommitted = Boolean(saved && projectedOtherPage !== undefined && saved.pages.delete(projectedOtherPage));
    if (!saved || historyRewritten || ((liveCommitted || otherCommitted) && !saved.readers && !saved.pages.size)) earlierRead.current = null;
    if (historyRewritten) {
      stopGlide();
      // The guard stops the post-rewrite pin/clamp from cascading into older pages while the reader's rows are
      // anchored. Keep it locked whenever the replacement page paints a surface the reader actually sees: timeline
      // rows, a rendered pending send, a rendered outbox bubble (raw outbox entries already deduped against
      // session.queued paint no bubble) or the error banner. With no rendered surface and older history still
      // available, arm auto-paging instead so the short-page effect pulls the previous page until a visible message
      // appears or history ends. The marker lets the zero-surface recovery effect release this rewrite-origin lock if
      // its last temporary surface disappears in a later frame, such as an outbox bubble the queue then dedupes (#25188).
      const replacementHasVisibleSurface =
        timelineHasVisibleRows || shownPending.length > 0 || renderedOutbox.length > 0 || Boolean(bannerError);
      // With no page of the hub's before, this is the chat's first one: what it replaces is a saved copy, or nothing
      // when the main chat read it again the way it folds its rounds.
      const guard = prevHistory.hub && replacementHasVisibleSurface;
      suppressAutoEarlier.current = guard || !earlier.hasMore;
      rewriteGuardArmed.current = guard;
    }

    if (pendingCollapseScrollRef.current && collapsed) {
      pendingCollapseScrollRef.current = false;
      stopGlide();
      landing.current = null;
      readingAnchor.current = null;
      semanticAnchor.current = null;
      setScrollTop(el, 0);
      scrollWriter.current.lastTop = el.scrollTop;
      const fits = fitsViewport(el);
      follow(fits);
      if (!fits) captureReadingAnchor(el);
      return;
    }

    const pinEnd = () => {
      setScrollTop(el, height);
      if (tr.items.length) first.current = false;
    };
    const alignRow = (row: Element | Range, offset: number) => {
      const shift = row.getBoundingClientRect().top - el.getBoundingClientRect().top - offset;
      if (Math.abs(shift) < 0.5) return false;
      moveView(el, el.scrollTop + shift);
      return true;
    };
    const place = !opensAtMessage && kept.current.place;
    const row = place && chatLineRow(el, place.line);
    if (place && row) {
      earlierRead.current = null;
      // A conversation can land on its cached row before the newest read. That read can replace a disjoint tail.
      // Keep the target until then so the older page can still be found if the cached row disappears.
      if (!remembersAssistantPlace || live.firstRead) clearKeptPlace();
      alignRow(row, place.offset);
      first.current = false;
      follow(false);
      land(row, place.offset);
    } else if (canPinEndInLayout(scrollMode.current) && !gliding.current && scrollMode.current !== "jumping_to_end") {
      pinEnd();
    } else if (touchScrolling.current && !historyRewritten) {
      captureReadingAnchor(el);
    } else if (historyRewritten || (!gliding.current && !anchor.current && scrollMode.current !== "jumping_to_end" &&
      (prepended || tailReconciled || rowsChanged || scrollMode.current === "reading" && readingAnchor.current?.block))) {
      // Transcript frames and feed entries can insert above the reading row without changing the first seq. Measure
      // the row's offset when either changes. A held jump wins, and the resize observer keeps the same offset as sizes settle.
      const held = !historyRewritten && landing.current;
      const was = semanticAnchor.current, carried = historyRewritten && was?.sessionKey === sessionKey && tr.carried?.place?.(was, lines, tr.items);
      const savedAnchor = readingAnchor.current?.session === sessionKey ? readingAnchor.current : null;
      const anchorRow = savedAnchor && chatLineRow(el, savedAnchor.line);
      if (carried) {
        semanticAnchor.current = { ...carried.anchor, scrollTop: el.scrollTop };
        carriedTo.current = carried.find;
        pinLineFor(carried.anchor.segmentId);
        restoreSemanticAnchor(el, semanticAnchor.current, { offsetOfLine: (id) => virtualRef.current?.offsetOfLine(id) }, (top) => setScrollTop(el, top));
        landCarried(el);
      } else if (held && (held.row instanceof Range ? held.row.startContainer : held.row).isConnected) {
        if (alignRow(held.row, held.at)) holdLanding(1200);
      } else if (savedAnchor && anchorRow) {
        if (!historyRewritten && (assistant || savedAnchor.block)) keepReadingRow(el, anchorRow, savedAnchor, el.getBoundingClientRect().top);
        else if (alignRow(anchorRow, savedAnchor.offset) || historyRewritten) land(anchorRow, savedAnchor.offset);
      } else if (tailReconciled && savedAnchor && virtualRef.current?.offsetOfLine(savedAnchor.line) === undefined && height - el.clientHeight - el.scrollTop <= REPIN_AT_BOTTOM) {
        // The reader's own row went with the changed end, and the last one left is in view: follow from there.
        follow(true);
        pinEnd();
      } else if (!historyRewritten && (prepended || (rowsChanged && savedAnchor && virtualRef.current))) {
        const anchorNow = semanticAnchor.current;
        const rows = { offsetOfLine: (id: string) => virtualRef.current?.offsetOfLine(id) };
        // Known and not moved is where it belongs. The difference in height is for a row nobody can place.
        const known = anchorNow?.sessionKey === sessionKey && anchorContentTop(el, anchorNow, rows) !== undefined;
        if (known) restoreSemanticAnchor(el, anchorNow, rows, (top) => moveView(el, top));
        else if (prepended && prevHistory) moveView(el, el.scrollTop + height - prevHistory.height);
      } else if (historyRewritten) {
        stopGlide();
        follow(true);
        pinEnd();
      } else captureReadingAnchor(el);
      if (!assistant || historyRewritten) scrollWriter.current.lastTop = el.scrollTop;
    } else if (!readingAnchor.current || readingAnchor.current.session !== sessionKey) {
      captureReadingAnchor(el);
    }
  }, [scrollEl, tr.items, assistant, assistantLines, collapsed, earlier.stretches, earlier.projectedLivePage, earlier.projectedOtherPage, earlier.hasMore, pending, shownPending.length, outbox, renderedOutbox.length, placedUndelivered, outgoing, replyPreview, streaming, streamEnded, lastLive, busySegment, lines, interactions.length, historyScope, historyNow, firstLiveSeq, hasStretches, sessionKey, tr.replaceEpoch, tr.reconcileEpoch, tr.anchored, follow, land, landCarried, holdLanding, captureReadingAnchor, keepReadingRow, moveView, setScrollTop, stopGlide, clearKeptPlace, opensAtMessage, remembersAssistantPlace, live.firstRead]);

  const handoffGroupState = useMemo(() => new Map<string, boolean>(), [mid, sid]);
  const linesNow = useRef(lines);
  linesNow.current = lines;
  // In-chat search / deep-link reveals keep the owning exchange mounted while its row is being sought, so the exact
  // item (or its opened fold) can be found even when the virtualizer had it off screen.
  const revealTargetItem = useRevealTarget(`${mid}/${sid}:`);
  const revealLineId = useMemo(() => revealTargetItem ? lineOfItem(lines, tr.items, revealTargetItem) : undefined,
    [revealTargetItem, lines, tr.items]);
  const limitOn = limitLine ? lines.reduce((id, line) => (line.kind === "apiError" ? line.id : id), "") : "";
  const lastTasks = useRef<TaskIndex | undefined>(undefined);
  const tasks = useMemo(() => stableValue(lastTasks.current, buildSessionTaskIndex(tr.items, mid, sid, session)), [tr.items, mid, sid, session]);
  lastTasks.current = tasks;
  // Only lightweight positions are fetched for navigation; older transcript bodies wait for a selection.
  // Persona's chats mark each question's state on the rail (#13021), which then also works on touch screens
  const questionsOn = Boolean(assistant && !embedded);
  const timelineHighlightsOn = assistantInfo?.timeline_highlights === true;
  const [importantOpen, setImportantOpen] = useState(false);
  useEffect(() => { setImportantOpen(false); }, [mid, sid, timelineHighlightsOn]);
  const openImportant = useCallback(() => setImportantOpen(true), []);
  const closeImportant = useCallback(() => setImportantOpen(false), []);
  const railOn = fine || questionsOn || (timelineHighlightsOn && !embedded);
  const stretchStart = earlier.liveItems === tr.items ? undefined : earlier.liveItems[0]?.seq ?? Infinity;
  /** Brings a row (or a run of words) into view in the chat's own scroller (scrollIntoView would also scroll an opening
   *  group's clipped box): following the end stops, and the jump's first frames do not pick it up again (`jumping`). */
  const landRow = useCallback(
    (row: HTMLElement | Range, topOffset: number) => {
      const sc = scroller.current;
      if (!sc) return;
      follow(false);
      clearTimeout(jumping.current);
      jumping.current = window.setTimeout(() => (jumping.current = 0), 1200);
      // a row inside an opened work summary lands below its header stuck at the top (work-head.ts)
      const at = row instanceof Range ? row.startContainer.parentElement : row;
      // Active jump target pin: the exchange being landed on is never recycled while it settles.
      pinLineFor(at?.closest<HTMLElement>("[data-line]")?.dataset.line, 3000);
      if (at) topOffset -= workHeadCover(at);
      land(row, -topOffset);
      glideTo(() => sc.scrollTop + row.getBoundingClientRect().top - sc.getBoundingClientRect().top + topOffset);
    },
    [follow, land, glideTo, pinLineFor],
  );
  const restoreReadingPlace = async (place: ReadingPlace) => {
    const current = beginNavigation();
    const history = trNow.current.history;
    const stopped = () => !current() || Boolean(history && trNow.current.history && history !== trNow.current.history);
    pinLineFor(place.line, 6000);
    const locate = () => chatLineRow(scroller.current, place.line);
    if (!locate() && !trNow.current.firstRead) {
      // The cached tail can be visible before paging is ready. Let the newest read finish first.
      await untilStill({
        locate: () => (locate() || trNow.current.firstRead) ? { y: 0, value: true } : null,
        stillFrames: 0, frame: nextFrame, now: () => performance.now(), cancelled: stopped, giveUpMs: GIVE_UP_MS * 2,
      });
    }
    if (stopped()) return;
    if (!locate()) await pageToReadingLine(place.line, stopped);
    if (stopped()) return;
    const row = locate();
    if (row) landRow(row, -place.offset);
    else toast(t("chat-chatview.search_origin_changed"));
  };
  const railJump = useCallback(
    async (lineId: string, indexed?: IndexedJump, pinItemId?: string) => {
      const current = beginNavigation();
      const target = indexed?.input;
      const epoch = trNow.current.replaceEpoch;
      const cancelled = (allowLoaded = false) =>
        !current() ||
        epoch !== trNow.current.replaceEpoch ||
        (!allowLoaded && Boolean(indexed?.history && trNow.current.history && indexed.history !== trNow.current.history));
      let pinnedLine: string | undefined;
      const locate = () => {
        if (pinItemId && scroller.current) {
          const escaped = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(pinItemId) : pinItemId.replace(/["\\]/g, "\\$&");
          const matches = scroller.current.querySelectorAll<HTMLElement>(`[data-items~="${escaped}"]`);
          const exact = [...matches].find((el) => el.matches("[data-answer], [data-user-bubble]")) ?? matches[0];
          if (exact) return { y: exact.getBoundingClientRect().top, value: exact };
        }
        const owner = target ? lineOfItem(linesNow.current, trNow.current.items, target.id) : lineId;
        const row = owner ? scroller.current?.querySelector<HTMLElement>(`[data-line="${CSS.escape(owner)}"]`)?.firstElementChild : null;
        if (!(row instanceof HTMLElement) && owner && pinnedLine !== owner) {
          pinnedLine = owner;
          pinLineFor(owner, 6000);
        }
        return row instanceof HTMLElement ? { y: row.getBoundingClientRect().top, value: row } : null;
      };
      const landOn = (row: HTMLElement) => {
        landRow(row, -12);
        lightRow(row.matches("[data-answer]") ? row : (row.querySelector<HTMLElement>("[data-hit-target]") ?? row));
        return true;
      };
      if (cancelled(true)) return false;
      const loaded = locate();
      if (loaded) return landOn(loaded.value);
      if (cancelled()) return false;
      if (indexed && !containsInput(trNow.current.items, indexed.input)) {
        const switchView = () => {
          follow(false);
          earlierRead.current = null;
          readingAnchor.current = null;
          first.current = false;
          suppressAutoEarlier.current = true;
        };
        if (detached && containsInput(itemsNow.current, indexed.input)) {
          closeWindow();
          switchView();
        } else {
          const ctl = new AbortController();
          railRead.current = ctl;
          let result;
          try {
            const { readInputWindow } = await import("../../chat/input-navigation");
            if (cancelled()) return false;
            const floor = trNow.current.clearFloorSeq;
            result = await readInputWindow(mid, sid, indexed.input, indexed.history, ctl.signal,
              { beforeClear: floor !== undefined && indexed.input.seq <= floor });
          } catch {
            if (!cancelled()) navTargetFailed();
            return false;
          } finally {
            if (railRead.current === ctl) railRead.current = null;
          }
          if (cancelled()) return false;
          if (result === "stale") { indexed.historyChanged(); return false; }
          if (result === "unsupported") {
            if (detached) {
              closeWindow();
              switchView();
              await nextFrame();
            } else follow(false);
            const deadline = Date.now() + 120_000;
            await loadEarlierForSearch({
              get: () => trNow.current,
              load: () => loadWithScrollAnchor(() => trNow.current.loadEarlier({ waitForRetry: true })),
              frame: nextFrame,
              stopped: () => cancelled() || Date.now() >= deadline || containsInput(trNow.current.items, indexed.input),
              onPage: () => {},
              pages: Number.MAX_SAFE_INTEGER,
              joinEarlier: true,
            });
            if (cancelled()) return false;
            if (!containsInput(trNow.current.items, indexed.input)) { navTargetFailed(); return false; }
          } else {
            switchView();
            openWindow(result, indexed.historyChanged);
          }
        }
      }
      const result = await untilStill<HTMLElement>({
        frame: nextFrame, now: () => performance.now(), cancelled, giveUpMs: GIVE_UP_MS, locate,
      });
      if (result === "cancelled" || cancelled()) return false;
      if (result === "missing") { navTargetFailed(); return false; }
      return landOn(result.value);
    },
    [mid, sid, beginNavigation, detached, closeWindow, openWindow, follow, landRow, lightRow, loadWithScrollAnchor, pinLineFor],
  );
  // the calls with a terminal result: a subagent call without one is one the agent still waits on (the bar's step)
  const callsAnswered = useMemo(() => terminalCalls(tr.items, tasks), [tr.items, tasks]);
  // the live work lines' clocks on screen (WorkGroup's Elapsed): while one ticks, an older hub's guess at a background
  // workflow yields to the turn (the running bar's inBackground)
  const [clocks, setClocks] = useState(0);
  const countClock = useCallback((delta: 1 | -1) => setClocks((n) => n + delta), []);
  // while a message of yours is on its way the live line steps aside (lastLive needs !outgoing): the time stays where it was
  const barClock = useRef(true);
  if (!outgoing) barClock.current = clocks === 0;
  // "Jump to the step that started it" (#2719): open the groups the call is folded in, stop following the end, bring its row to the middle
  // and light it a moment; a call in a folded run of work is fetched first (jump-to-call.ts).
  const expandFold = tr.expandFold;
  const jumpToCall = useCallback(
    async (call: string) => {
      const current = beginNavigation();
      if (viewNow.current === "term") setView("chat");
      // Pin the exchange that owns the call so its folded work can open and be found in the virtual window.
      for (const line of linesNow.current) {
        const segs = line.kind === "segment" ? [line.seg]
          : line.kind === "supervision" ? line.lines.flatMap((child) => child.kind === "segment" ? [child.seg] : []) : [];
        if (segs.some((seg) => seg.steps.some((step) =>
          (step.kind === "tool" && step.use.tool_use_id === call) ||
          (step.kind === "fold" && step.item.fold?.tasks?.some((task) => task.source_tool_use_id === call))
        ))) {
          pinLineFor(line.id, 6000);
          break;
        }
      }
      const found = await import("../../chat/jump-to-call").then(({ landOnCall }) => landOnCall({
        call, scope: `${mid}/${sid}:`, items: items.current, expand: expandFold, current,
        scroller: () => scroller.current, start: () => follow(false), land: landRow,
      }), () => false);
      if (!found && current()) toast(t("chat-chatview.call_not_loaded"));
    },
    [mid, sid, follow, expandFold, landRow, setView, beginNavigation, pinLineFor],
  );
  const jump = useCallback((call: string) => void jumpToCall(call), [jumpToCall]);
  const jumpToPlanChip = useCallback((planId: string) => {
    const current = beginNavigation();
    if (viewNow.current === "term") setView("chat");
    const targetLine = linesNow.current.findLast((line) => line.kind === "segment")?.id;
    if (targetLine) pinLineFor(targetLine, 6000);
    void import("../../chat/plan-step-anchors").then(({ landOnPlanChip }) =>
      landOnPlanChip({ planId, scope: `${mid}/${sid}:`, current, scroller: () => scroller.current, start: () => follow(false), land: landRow }),
    );
  }, [mid, sid, follow, landRow, setView, beginNavigation, pinLineFor]);
  // A link to one of its subagents' conversations (#5030, lib/subagent-link.ts): that subagent's card in view, opened; a
  // workflow agent's, its run's card. Once the chat and its subagents are in; a subagent no longer listed: just the chat.
  const linkedAgent = useSubagentLink(mid, sid);
  useEffect(() => {
    if (!linkedAgent || childOfCall(linkedAgent) || !session || tr.loading || detail.loading) return;
    doneSubagentLink(mid, sid);
    const agent = subagents?.find((a) => a.id === linkedAgent);
    const call = agent ? subagentCall(agent) : workflowAgentFor(session, `${sid}@${linkedAgent}`)?.run.tool_use_id;
    if (!call) return;
    if (agent) openExpanded([subagentCardKey(`${mid}/${sid}:`, call)]);
    jump(call);
  }, [linkedAgent, session, tr.loading, detail.loading, subagents, mid, sid, jump]);
  // its workflow runs by the Workflow call that launched each (#3434): rebuilt only when a run starts or goes, not with
  // each push of a run's progress (the cards read that themselves), so the exchanges do not all render again
  const runs = session?.workflows;
  const wfKey = workflowCallsKey(runs);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const wfCalls = useMemo(() => workflowCalls(runs), [wfKey]);
  // Preserve conversation identity; execution summaries have the same collapsed default everywhere (#2602).
  const lineStyle = workLineStyle(assistant, (session ?? archivedHere)?.assistant);
  // an extension opened this conversation (#3758): "From Lark /agent" under its first message, once the page reaches it
  const openedWith = useMemo(() => (assistant ? externalOpening(session, tr.items, tr.hasMore) : undefined), [assistant, session, tr.items, tr.hasMore]);
  const openingId = openedWith?.id;
  const openingOrigin = openedWith?.origin;
  // and the extension that opened it, whose own icon its mark is once known (#10358)
  const openingBy = openerOf(openingOrigin, session);
  const openingManager = session?.manager;
  // A stopped agent's closeout is a card above the transcript (#3612, CloseoutCard): while it is there, the reply that
  // carried the raw block, the last exchange's, shows without it.
  const closeoutShown = !assistant && Boolean(shownCloseout(session));
  const closeoutSegment = useMemo(() => {
    if (!closeoutShown) return undefined;
    const last = lines.findLast((line) => line.kind === "segment");
    return last?.kind === "segment" ? last.seg : undefined;
  }, [closeoutShown, lines]);
  // The child sessions folded under this one (#5120, a Codex subagent, an Agent a Paseo Agent created): each a card in
  // the exchange during which it started (lib/child-cards.ts). The placement is kept while nothing moves it, so a push
  // for a child redraws only its card, and a streamed item none of the exchanges.
  // read while the row says it has some, or a link to one waits (its parent's rollup may not be in yet)
  const linkedChildRef = linkedAgent ? childRefOfCall(linkedAgent) : undefined;
  const linkedChild = linkedChildRef?.sid;
  // a side's chat reads its own children among its parent's folded rows, while that parent has some besides its sides
  const sideKids = useStore(() => {
    const c = sideParent ? getSession(mid, sideParent)?.children : undefined;
    return Boolean(c && c.total > (c.sides ?? 0));
  });
  const [overviewOpen, setOverviewOpen] = useState(false);
  // the right-hand workspace's Overview tab (#30419, D3, Settings › Labs): the overview drawn into the side panel's place
  // for it (views/shell/overlays/SidePanel.tsx OverviewSlot) instead of beside the chat
  const overviewTab = panel?.kind === "overview" && panel.mid === mid && panel.sid === sid;
  const overviewSlot = useOverviewSlot(overviewTab, mid, sid);
  const [focusSubagents, setFocusSubagents] = useState(0);
  const kids = useChildSessions(mid, sid, (sideParent ? sideKids : Boolean(session?.children?.total) || Boolean(session?.archived) || overviewOpen || overviewTab) || Boolean(linkedChild), true, sideParent);
  // a lead's workers (#5180) are in its Team panel, not cards in its chat, and so are a parent's side sessions in its Side
  // sessions panel (#7944); the rest of what folds under it are child cards
  const childRows = useMemo(() => (kids.rows.some((c) => isWorker(c) || isSide(c)) ? kids.rows.filter((c) => !isWorker(c) && !isSide(c)) : kids.rows), [kids.rows]);
  const workers = useMemo(() => (leads ? teamWorkers(kids.rows) : []), [leads, kids.rows]);
  const sides = useMemo(() => (sidesHere ? sidesAmong(kids.rows) : []), [sidesHere, kids.rows]);
  // the worker the open Team panel shows: its cards are in its own conversation there, so the dock leaves them out (one
  // request in one place on the page, DESIGN_SYSTEM 3.4); every other worker's wait in this dock, marked as theirs. The
  // side the open Side sessions panel shows, the same way (#7944)
  const teamShown = teamOpen ? shownWorker(workers, mid, sid, teamPanelOf(panel, mid, sid)?.worker)?.session_id : undefined;
  const sideShown = sidesOpen ? shownSide(sides, mid, sid, sidesPanelOf(panel, mid, sid)?.side)?.session_id : undefined;
  const seenAt = useRef(new Map<string, string>());
  const lastPlaces = useRef<Map<string, ChildPlace[]> | undefined>(undefined);
  const places = useMemo(
    () => stableValue(lastPlaces.current, childRows.length ? placeChildren(exchangeStarts(lines), childPlaces(childRows, seenAt.current, mid), !tr.hasMore) : NO_PLACES),
    [lines, childRows, tr.hasMore, mid],
  );
  lastPlaces.current = places;
  // A link to a child's own conversation (lib/subagent-link.ts): its card opened, in view, once its row is in. A child
  // that started before the loaded history: earlier pages until its exchange is in (at most CHILD_LINK_PAGES); a child
  // that is not this session's (any more): just the chat.
  const childLinkPages = useRef({ child: "", pages: 0 });
  useEffect(() => {
    // a link followed to its end gives the next one, the same child's again too, its whole budget of earlier pages
    if (!linkedChildRef) childLinkPages.current.child = "";
    if (!linkedChildRef || !session || tr.loading || detail.loading || tr.loadingEarlier) return;
    const matchRow = (c: Session) => c.session_id === linkedChildRef.sid && (!linkedChildRef.mid || c.machine_id === linkedChildRef.mid);
    const matchPlace = (p: ChildPlace) => p.sid === linkedChildRef.sid && (linkedChildRef.mid ? p.mid === linkedChildRef.mid : !p.mid);
    const linkKey = `${linkedChildRef.mid ?? mid}\u0000${linkedChildRef.sid}`;
    if (!childRows.some(matchRow)) {
      if (kids.loaded) doneSubagentLink(mid, sid);
      return;
    }
    const placement = [...places].find(([, ps]) => ps.some(matchPlace));
    if (!placement) {
      const pages = childLinkPages.current;
      if (pages.child !== linkKey) Object.assign(pages, { child: linkKey, pages: 0 });
      if (tr.hasMore && pages.pages++ < CHILD_LINK_PAGES) void tr.loadEarlier();
      else doneSubagentLink(mid, sid);
      return;
    }
    doneSubagentLink(mid, sid);
    if (collaborationRoles) {
      const exchange = lines.find((row) => row.kind === "segment" && row.seg.id === placement[0]);
      const spawn = exchange?.kind === "segment" && exchange.seg.steps.find((step) => spawnedChild(step, linkedChildRef.mid ?? mid, linkedChildRef.sid));
      if (spawn) {
        const call = spawn.use.tool_use_id ?? spawn.use.id;
        openExpanded([subagentCardKey(`${mid}/${sid}:`, call)]);
        jump(call);
        return;
      }
    }
    openExpanded([childCardKey(`${mid}/${sid}:`, linkedChildRef.sid, linkedChildRef.mid)]);
    jump(childCall(linkedChildRef.sid, linkedChildRef.mid));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [linkedAgent, session, tr.loading, tr.loadingEarlier, tr.hasMore, detail.loading, kids.loaded, childRows, places, mid, sid, jump, collaborationRoles, lines]);
  // what runs its subagents: its own agent (a Paseo provider's subagent cards say "Grok", #8142)
  const harness = session && !assistant ? sessionAgentName(session) : undefined;
  // Streaming makes the turn live again, but an Agent's existing wait / subagent bar stays as it was while the answer
  // streams. Only the new command line is withheld there; in a quiet turn the four-kind order decides the bar.
  const commandQueueHeld = session?.agent === "agy" && session.background_waiting === true;
  const wait = commandQueueHeld || (streaming && !outgoing && !awaiting) ? backgroundWaitLine(session) : backgroundState?.kind === "waiting" ? backgroundState.line : null;
  const subtasks = streaming ? waitingOnSubagents(session, subagents) && !outgoing && !awaiting : backgroundState?.kind === "subtasks";
  const command = backgroundState?.kind === "command" ? backgroundState.line : null;
  // In a Persona conversation the message stream already carries the turn's state for its whole life — the sending /
  // preparing feedback while the message is on its way, then the live work line ("Working…", spinner and clock) once the
  // hub accepts it — so the dock never repeats the foreground turn (#6230). The dock bar stays only for work that outlives
  // the turn (a background workflow, subagent, wait or working command: `backgroundOnly`, where the stream shows only
  // quiet fold rows) and, unchanged, for Agent chats, whose dock keeps the full cindy status bar. Gating on the foreground/background
  // phase (not on the live line being mounted) keeps the bar out even while a transcript loads or a state push is in flight.
  // A Persona chat on either route — the Persona tab's prop, or on the generic /s route the session's own assistant
  // flag — so the dock never repeats its foreground turn (#6230). Background work keeps the bar either way.
  const dockBarShown = !compactingOnly && (!isAssistantMode || backgroundOnly);
  const assistantTokenSpeed = useAssistantTokenSpeed();
  const assistantSpeedShown = !compactingOnly && isAssistantMode && !backgroundOnly && assistantTokenSpeed;
  const runningWorking = !withdrawnTail && (state === "working" || awaiting || streaming);
  // The dock handles foreground feedback until the timed work capsule appears. A turn with no expandable work
  // can use that feedback without adding an empty row to the transcript.
  const dockTurnClock = Boolean(chromePlacements.showRunningStatusBar && session && dockBarShown && runningWorking && !backgroundOnly && !wait && !subtasks && !command);
  const ctx = useMemo<ChatContextValue>(
    () => ({ watchSegment, tasks, subagents: assistant ? NO_SUBAGENTS : (subagents ?? NO_SUBAGENTS), scope: `${mid}/${sid}:`, jumpToCall: jump, workflowCalls: wfCalls, lineStyle, collaborationRoles, manager: skillManager, harness, opening: openingId && openingOrigin ? { id: openingId, origin: openingOrigin, opened_by: openingBy, manager: openingManager } : undefined, closeoutSegment: closeoutSegment?.id, children: places, embedded }),
    [watchSegment, tasks, subagents, assistant, mid, sid, jump, wfCalls, lineStyle, collaborationRoles, skillManager, harness, openingId, openingOrigin, openingBy, openingManager, closeoutSegment, places, embedded],
  );
  // ── "Search in chat" (ChatSearch.tsx, Android ChatSearchState): where the reader was when it opened, going to a hit (the
  // rows that hold it open, search-reveal.ts), lit for HIT_MS, and "Back to where you were" ──
  const [search, setSearch] = useState<{ open: boolean; query: string }>({ open: false, query: "" });
  collapsePillStateRef.current = {
    expanded: earlierExpanded,
    searchOpen: search.open,
    section,
    boundaryKey: manualBoundaryRowKey,
  };
  useLayoutEffect(() => {
    syncCollapseEarlierPill();
  }, [earlierExpanded, search.open, section, manualBoundaryRowKey, assistantLines, scrollEl, syncCollapseEarlierPill]);
  useEffect(() => {
    if (!earlierExpanded || !scrollEl) return;
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => syncCollapseEarlierPill());
    ro.observe(scrollEl);
    if (scrollEl.firstElementChild) ro.observe(scrollEl.firstElementChild);
    return () => ro.disconnect();
  }, [earlierExpanded, scrollEl, syncCollapseEarlierPill]);
  const origin = useRef<{ atEnd: boolean; line?: string; offset: number } | null>(null);
  const [picked, setPicked] = useState(false);
  // the ring on the hit gone to: one timer, restarted when another (or the same) row lights
  useEffect(() => {
    setSearch({ open: false, query: "" });
    setPicked(false);
    origin.current = null;
    unlight();
    forgetReveals();
  }, [mid, sid, unlight]);
  const openSearch = useCallback(() => {
    const sc = scroller.current;
    if (sc && !origin.current) {
      // the first line still in view, and how far under the view's top it starts
      origin.current = { atEnd: atEnd.current, ...firstLineInView(sc) };
    }
    setSearch((x) => ({ ...x, open: true }));
  }, []);
  const closeSearch = useCallback(() => {
    setSearch((x) => ({ ...x, open: false }));
    if (!picked) origin.current = null;
  }, [picked]);
  const messageView = useMemo<MessageView>(() => ({
    scope: ctx.scope,
    transcript: () => trNow.current,
    lineFor: (id) => lineOfItem(linesNow.current, trNow.current.items, id),
    beginSeek: () => {
      const sc = scroller.current;
      if (sc) {
        follow(false);
        scrollMode.current = "landing_target";
      }
      return sc;
    },
    endSeek: () => {
      if (!landing.current && scrollMode.current === "landing_target") {
        scrollMode.current = atEnd.current ? "following" : "reading";
      }
    },
    land: (el, sc) => {
      const tall = el.getBoundingClientRect().height > sc.clientHeight;
      clearTimeout(jumping.current);
      jumping.current = window.setTimeout(() => (jumping.current = 0), 1200);
      el.scrollIntoView({ block: tall ? "start" : "center", behavior: "auto" });
      const cover = tall ? workHeadCover(el) : 0; // a tall row in an opened summary starts below its stuck header
      if (cover) sc.scrollTop -= cover;
      scrollWriter.current.lastTop = sc.scrollTop;
      land(el, el.getBoundingClientRect().top - sc.getBoundingClientRect().top);
      lightRow(el);
    },
    openBranch: openArchivedBranch,
    openDetached: (itemId, fold) => {
      if (!detachedActivityNow.current.some((e) => lineItemIds(e.line).includes(itemId))) return false;
      setActivityFocus((prev) => ({ itemId, fold, nonce: (prev?.nonce ?? 0) + 1 }));
      setActivityOpen(true);
      return true;
    },
    openEarlierItem: async (item, current) => {
      const { clearFloorSeq, history, reload } = trNow.current;
      if (clearFloorSeq === undefined || item.seq > clearFloorSeq || !history) return false;
      const ctl = new AbortController();
      railRead.current = ctl;
      try {
        const { readInputWindow } = await import("../../chat/input-navigation");
        if (!current()) return false;
        const result = await readInputWindow(mid, sid, item, history, ctl.signal, { beforeClear: true, exactItem: true });
        if (!current() || ctl.signal.aborted) return false;
        if (result === "stale") { reload(); return false; }
        if (result === "unsupported") return false;
        openWindow(result, reload);
        return true;
      } finally {
        if (railRead.current === ctl) railRead.current = null;
      }
    },
  }), [ctx.scope, follow, lightRow, land, openArchivedBranch, mid, sid, openWindow]);
  // the work the hub folded, fetched for the search while it is open inside lazy ChatSearch (#6281)
  const searchFoldSession = useMemo(() => ({ mid, sid, history: tr.history }), [mid, sid, tr.history]);
  const goTo = useCallback((hit: ChatSearchHit, fold?: Item) => {
    setSearch((x) => ({ ...x, open: false }));
    setPicked(true);
    const current = beginNavigation();
    void import("../../chat/land-message").then(
      ({ landSearchHit }) => landSearchHit(hit.itemId, fold, messageView, current),
      () => { if (current()) toast(t("chat-chatview.search_not_found")); },
    );
  }, [beginNavigation, messageView]);
  const backToOrigin = useCallback(() => {
    const o = origin.current;
    origin.current = null;
    setPicked(false);
    const current = beginNavigation();
    unlight();
    undoReveals();
    const sc = scroller.current;
    if (!sc || !o) return;
    if (o.line) pinLineFor(o.line, 6000);
    if (o.atEnd) return void requestAnimationFrame(() => requestAnimationFrame(() => current() && toEnd()));
    // what the hits opened closes over a few hundred ms (Collapse): keep the origin line where it was until it holds
    void untilStill<true>({
      frame: nextFrame,
      now: () => performance.now(),
      cancelled: () => !current(),
      giveUpMs: GIVE_UP_MS,
      locate: () => {
        const el = o.line ? sc.querySelector<HTMLElement>(`[data-line="${CSS.escape(o.line)}"]`)?.firstElementChild : null;
        if (!el) return null;
        const scTop = sc.getBoundingClientRect().top;
        setScrollTop(sc, sc.scrollTop + el.getBoundingClientRect().top - scTop - o.offset);
        return { y: el.getBoundingClientRect().top - scTop + sc.scrollTop, value: true };
      },
    }).then((r) => r === "missing" && current() && toast(t("chat-chatview.search_origin_changed")));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [beginNavigation, unlight]);
  // "Load earlier and keep searching" (lib/chat-search.ts loadEarlierForSearch): the history's own pages, one after another, the
  // view kept still as each lands above it
  const loadForSearch = useCallback(async (onPage: (n: number) => void, stopped: () => boolean): Promise<LoadOutcome> => {
    prioritizeFeedHistory();
    const history = await import("../../../lib/chat-search-history").catch(() => null);
    if (!history) return t("chat-chatview.search_load_failed");
    return history.loadSearchNotice({
      get: () => trNow.current,
      load: () => loadWithScrollAnchor(() => trNow.current.loadEarlier({ afterNewest: true })),
      frame: nextFrame,
      stopped,
      onPage,
    });
  }, [loadWithScrollAnchor, prioritizeFeedHistory]);
  useEffect(() => {
    if (!findSource || sourceTarget !== undefined || !tr.firstRead || tr.loading || tr.loadingEarlier) return;
    const found = findSource(tr.items);
    if (found || !tr.hasMore || tr.items.length >= 400 || sourcePages.current >= 8) {
      setSourceTarget(found ?? null);
      return;
    }
    sourcePages.current++;
    void loadWithScrollAnchor(async () => {
      const page = await tr.loadEarlier({ afterNewest: true });
      if (!page) setSourceTarget(null);
      return page;
    });
  }, [findSource, sourceTarget, tr.firstRead, tr.loading, tr.loadingEarlier, tr.items, tr.hasMore, tr.loadEarlier, loadWithScrollAnchor]);
  const landTarget = useCallback((target: string, fromLink: boolean, current: () => boolean, comment?: { anchor?: TextAnchor; quote: string; flash: (range?: Range) => void }) => {
    return import("../../chat/land-message").then(({ landMessage, landComment }) => {
      const options = { target, mid, sid, view: messageView, fromLink, current, loadEarlier: (stop: () => boolean) => loadForSearch(() => {}, stop) };
      return comment ? landComment(options, comment.anchor, comment.quote, landRow, lightRow, comment.flash) : landMessage(options);
    }, () => { if (current()) toast(t("chat-chatview.search_not_found")); });
  }, [mid, sid, messageView, loadForSearch, landRow, lightRow]);
  const openDecisionSource = useCallback((card: DecisionCard, target?: string) => {
    if (card.taskTitle !== undefined || (card.interaction.session_id !== "" && (card.interaction.session_id !== sid || card.interaction.machine_id !== mid))) {
      setDecisionDrill(card.interaction);
      return;
    }
    if (target) landTarget(target, false, beginNavigation());
  }, [beginNavigation, landTarget, mid, sid]);
  const visitCommentMessage = useCallback<NonNullable<ComponentProps<typeof CommentMarksComponent>["visitMessage"]>>((anchor, flash, active, quote) => {
    const current = beginNavigation();
    landTarget(anchor?.item ?? "", true, () => current() && active(), { anchor, quote, flash });
  }, [beginNavigation, landTarget]);
  const jumpToTopicItem = useCallback((itemId: string) => {
    landTarget(itemId, true, beginNavigation());
  }, [beginNavigation, landTarget]);
  const savedPins = useMessagePins(mid, sid);
  useEffect(() => {
    if (stale || notFound || !savedPins.some((p) => p.role === "user" && p.ts && /^\d+#\d+$/.test(p.id))) return;
    let active = true;
    void import("../../../lib/message-pins").then(({ relinkMessagePins }) => {
      if (active) relinkMessagePins(mid, sid, tr.items);
    });
    return () => { active = false; };
  }, [mid, sid, savedPins, stale, notFound, tr.items]);
  const jumpToPinnedMessage = useCallback((pin: PinJumpTarget) => {
    const saved = savedPins.find((entry) => entry.id === pin.id);
    const target = saved && savedInputTarget(saved.id, saved.role, saved.ts, saved.generation);
    if (target && target !== pin.id) return landTarget(target, true, beginNavigation());
    const sc = scroller.current;
    if (sc) {
      const escaped = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(pin.id) : pin.id.replace(/["\\]/g, "\\$&");
      const matches = sc.querySelectorAll<HTMLElement>(`[data-items~="${escaped}"]`);
      const exact = [...matches].find((el) => el.matches("[data-answer], [data-user-bubble]")) ?? matches[0];
      if (exact) {
        beginNavigation();
        landRow(exact, -16);
        lightRow(exact.matches("[data-answer]") ? exact : (exact.querySelector<HTMLElement>("[data-hit-target]") ?? exact));
        return;
      }
    }
    return landTarget(pin.id, true, beginNavigation());
  }, [beginNavigation, landRow, lightRow, landTarget, savedPins]);
  useEffect(() => {
    if (notFound || !mid || !sid) return;
    return registerPinJumper(mid, sid, jumpToPinnedMessage);
  }, [notFound, mid, sid, jumpToPinnedMessage]);
  const renderPinExtraActions = useCallback((pin: MessagePin) => (
    <Suspense fallback={null}>
      <PinnedSidePanelAction mid={mid} sid={sid} pin={pin} speaker={actions.speaker} panelDrawn={panelDrawn} />
    </Suspense>
  ), [mid, sid, actions.speaker, panelDrawn]);
  const returnFromPin = useCallback((point: ReturnPosition) => {
    const sc = scroller.current;
    if (!sc) return;
    beginNavigation();
    if (point.line) {
      const row = chatLineRow(sc, point.line);
      if (row) {
        landRow(row, -(point.offset ?? 0));
        return;
      }
    }
    follow(false);
    glideTo(() => point.scrollTop);
  }, [beginNavigation, follow, glideTo, landRow]);
  // a message to open the chat at: a search hit's (`?at=`, #6283) or a forward card's original (#3899, lib/forward.ts
  // jumpWhenOpen). Brought into view once the transcript is in and holds it; one further up is paged back for, as "Load
  // earlier and keep searching" does (at most SEARCH_PAGES pages, the reader scrolling away or another landing stops
  // it); not reached, the chat stays where it opened and says the message is further up.
  useEffect(() => {
    const target = pendingTarget.current;
    if (!target || tr.loading || (isNonMainAssistant || live.clearFloorSeq !== undefined || target.startsWith("star:")) && !tr.firstRead) return;
    pendingTarget.current = undefined;
    const expectedAt = requestedAt;
    const current = beginNavigation();
    void landTarget(target, Boolean(landAt), current).finally(() => {
      if (expectedAt && current()) clearAtQuery(undefined, expectedAt, syncRouteAfterReplace);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- a new landing is a new item asked for, not the items changing
  }, [mid, sid, tr.loading, tr.firstRead, landAt, beginNavigation, landTarget, isNonMainAssistant, live.clearFloorSeq]);
  const rounds = useMemo(() => segs.filter((x) => x.user).length, [segs]);

  // the newest plan of the chat (its header's chip, PlanCard.tsx PlanChip): while that chip is out of view, a pill above
  // the composer. The hub sends it with the calls (#29553); when the call fell before the loaded tail window or arrived
  // live ahead of the transcript (or from an older node), fall back to Session.plan.
  const newestPlan = useMemo(() => latestPlan(segs), [segs]);
  const sessionPlan = session?.plan;
  const planActive = Boolean(working || lastLive);
  const pendingOwner = outgoing > 0;
  const plan = useMemo(
    () => withSessionPlan(newestPlan, sessionPlan, { segs, hasMore: tr.hasMore, working: planActive, pendingOwner }),
    [newestPlan, sessionPlan, segs, tr.hasMore, planActive, pendingOwner],
  );
  const planOut = usePlanOutOfView(scroller, plan?.id);
  // the same plan as its last exchange's header chip (SegmentView `plan`): unless a later message of the user's started
  // another turn
  const headPlan = plan && !plan.superseded ? plan : undefined;
  const planSegLine = headPlan ? lines.findLast((l) => l.kind === "segment") : undefined;
  const planLine = planSegLine?.id;
  const hasPlanChip = Boolean(headPlan && planSegLine && (planSegLine.live || (planSegLine.seg.cut && headPlan.done < headPlan.total)));
  // Close Plan in the pill's flyout hides it until the plan changes (cindy's PinnedPlanPanel)
  const [planClosed, closePlan] = usePlanClosed(`${mid}/${sid}`, plan);
  const lastLine = lines[lines.length - 1];
  const latestReplyLine = latestReply && lines.findLast((line) => (
    line.kind === "segment" ? line.seg.answer?.id === latestReply.id : line.kind === "supervision" && lineItemIds(line).includes(latestReply.id)
  ));
  // After the end marker the last reply can still be waiting for its item. Its text stays visible
  // without keeping the exchange working, even if the host already reported completion.
  // Before the prompt's echo arrives, its reply follows the local bubble instead of replacing the last saved answer.
  const timelinePreview = backgroundTail ? undefined : replyPreview || undefined;
  const endedPreview = streamEnded && canShowPreview;
  const streamingOwnerLine = timelinePreview && live.streamingInput
    ? lines.findLast((line) => lineOwnsInput(line, live.streamingInput!))
    : undefined;
  const previewLine = endedPreview
    ? (streamingOwnerLine ?? lines.findLast((line) => line.kind === "segment" || line.kind === "supervision"))
    : undefined;
  const pendingReply = !detached && !viewingHistory && timelinePreview && !streamingOwnerLine &&
    (outgoing > 0 ? streaming || endedPreview : endedPreview && !previewLine);
  const lineOwnsTimelinePreview = (line: ChatLine) =>
    !detached && (line.kind === "segment" || line.kind === "supervision") &&
    Boolean(streamingOwnerLine ? line === streamingOwnerLine && (streaming || endedPreview) : !outgoing && (line.live && streaming || line === previewLine));
  const wordsFor = (line: ChatLine) => {
    if (detached || (line.kind !== "segment" && line.kind !== "supervision")) return undefined;
    if (lineOwnsTimelinePreview(line)) {
      return timelinePreview;
    }
    if (viewingHistory || state === "offline" || !live.retiredPreviews || line.kind !== "segment" || !line.seg.user) return undefined;
    const { user } = line.seg;
    return live.retiredPreviews[user.id.split("#")[0]] ?? user.rawInput?.map((i) => live.retiredPreviews?.[i.id.split("#")[0]]).find(Boolean);
  };
  const streamingItemIdFor = (line: ChatLine) =>
    live.streamingItemId && lineOwnsTimelinePreview(line) ? live.streamingItemId : undefined;
  // "Retry" on the error banner and the failure note: sends "continue" alone, not what is in the box. Whether it went:
  // deliver can refuse without leaving a bubble (the setup gate, a row that cannot send, a refused launcher switch)
  const retry = useCallback(() => deliver({ text: t("chat-chatview.continue_text"), images: [] }, uuid()), [deliver]);
  const retryEmpty = useCallback(async (user: UserMessage, signal: AbortSignal) => {
    const captured = user.client_msg_id ? deliveredPayloads.current.get(user.client_msg_id) : undefined;
    const resolved = await resolveFailedTurnPayload({ user, captured }, mid, sid, undefined, signal);
    if (signal.aborted || chatNow.current !== `${mid}/${sid}`) return true;
    if (!resolved.ok) return false;
    await deliver(resolved.payload, uuid());
    return true;
  }, [deliver, mid, sid]);
  const emptyExplained = lastLine?.kind === "segment" && Boolean(lastLine.seg.emptyResponse) && hasRestartNotice(feed, lastLine.seg.user);
  const emptyAction = canDirectSend && !working && !waitingOnUser && !stateUnknown && !gate.blocked ? retryEmpty : undefined;
  // After the hub's bounded auto-nudges are spent, the original owner segment keeps emptyResponse but is no longer
  // the last line (the injected nudge segments are). The exhaustion feed notice re-anchors Retry to that owner row.
  const exhaustedEmptyOwners = useMemo(() => exhaustedEmptyOwnerIds(taskFeed), [taskFeed]);
  const emptyRetryFor = useCallback((line: ChatLine) => (
    !detached && !viewingHistory && retryEmptyAllowed(line, lastLine?.id, exhaustedEmptyOwners, lines) ? emptyAction : undefined
  ), [detached, viewingHistory, emptyAction, lastLine?.id, exhaustedEmptyOwners, lines]);
  // the failure notice "Retry" was pressed on: kept here, not in the note, so it stays gone while the session goes through
  // needs-you and back before the hub clears it (iOS ChatView @State retried)
  const [retriedOn, setRetried] = useState<{ chat: string; reason?: string }>();
  const retried = retriedOn?.chat === `${mid}/${sid}` ? retriedOn.reason : undefined;
  const failureNote = Boolean(session && !assistant && showsFailureNote(session, { retried }));
  const botmuxNotes = Boolean(session && !assistant && (failureNote || attentionReason(session) || session.also_open_in?.length));
  const tailErrorLine = trailingTurnError(lines);
  // a turn that failed on the refusal fallback's missing model (#2528): "Continue" would send it to the same model; the
  // main conversation's setup gate would only open its missing step, as it does for every send while it holds (`deliver`)
  const canRetry =
    Boolean(tailErrorLine) && state !== "working" && !outgoing && sessionCan(session, "send") &&
    session?.turn_error_code !== FALLBACK_UNAVAILABLE && session?.turn_error_code !== "compaction_sealed" &&
    compactResendKind(undefined, session?.turn_error_code) === null &&
    session?.turn_error_kind !== "unrecoverable" && !gate.blocked;
  // An exhausted recovery chain (#7824): the last error card names the cause and reset time, and Retry stays offered
  // even for a safeguards-class error the parser calls non-transient. The marker is session-level, so only the last
  // API error line carries it; whether Retry is enabled at all still follows canRetry (idle and able to send).
  const exhausted = tailErrorLine ? recoveryExhausted(session) : null;
  // The model error the chat stopped on (cindy's ErrorBanner, #5313): its last line, over the composer with Retry and ✕,
  // and left out of the chat meanwhile. Not once it is dismissed (remembered in this browser), Retry was pressed on it
  // (gone at once, before "continue" reaches the transcript), something is on its way or being worked on, or the host's
  // failure note already says why the turn stopped; then, and once anything comes after it, it is a card in the chat.
  const errorChat = `${BASE}/${mid}/${sid}`;
  const [errorClosed, setErrorClosed] = useState(() => dismissedError(errorChat));
  useEffect(() => setErrorClosed(dismissedError(errorChat)), [errorChat]);
  const [errorRetried, setErrorRetried] = useState<string>();
  const tailError = !detached ? tailErrorLine : undefined;
  const tailKey = tailError ? `${errorChat}|${errorKey(tailError)}` : "";
  const bannerError =
    tailError && !working && canDirectSend && !failureNote && errorKey(tailError) !== errorClosed && tailKey !== errorRetried ? tailError : undefined;
  // A live retry owns the current error. Keep the transcript intact so a stopped retry can show it again.
  const liveRetry = useSessionLiveRetry(mid, sid, Boolean(tailError && lastLive && state === "working" &&
    !viewingHistory && !backgroundTail && tailError.info.transient !== false));
  const hiddenErrorId = (liveRetry ? tailError : bannerError)?.id;
  const hasVisibleMessage = useMemo(() => groupedAssistantLines.some((row) => {
    if (row.kind !== "chat" || row.line.kind === "supervision" || row.line.id === hiddenErrorId) return false;
    // A page can hold just the folded steps of an exchange whose messages are on other pages.
    return row.line.kind !== "segment" || row.line.seg.user || row.line.seg.answer ||
      row.line.seg.steps.some((step) => step.kind === "image" || step.kind === "visualization");
  }), [groupedAssistantLines, hiddenErrorId]);
  const onFirstVisibleItems = live.onFirstVisibleItems;
  useEffect(() => {
    if (hasVisibleMessage) onFirstVisibleItems?.();
  }, [onFirstVisibleItems, hasVisibleMessage]);

  // History is exhausted and every loaded round is an unpromoted background round split into Background activity:
  // the main timeline has zero rows, so without this note the pane would be a blank white screen (#25188). An outbox
  // entry already deduped against session.queued paints no bubble (it is represented by the queue status), so it does
  // not keep this note away.
  const showQuietBackgroundHint =
    !tr.loading && !tr.error && !starting && !embedded && !viewingHistory &&
    (!earlier.hasMore || (detachBackground && autoEarlierExhausted && !earlier.loadingEarlier)) &&
    Boolean(assistant) && groupedAssistantLines.length === 0 &&
    quiet.activity.length > 0 && !tr.streaming && shownPending.length === 0 && renderedOutbox.length === 0;

  // Right after opening a fresh segment, folding earlier history leaves only the divider line before turn 1.
  // Show a calm inline status notice explaining the segment mode and reassuring the user that earlier messages stay above.
  const hasActiveSegmentContent = groupedAssistantLines.some((row) => row.kind !== "auto_section" && row.kind !== "day");
  const showFreshSessionEmptyNotice = Boolean(
    assistant && section?.manual && !section.pending && collapsed && !hasActiveSegmentContent &&
    !tr.loading && !live.replacing && !tr.error && !starting && !embedded && !viewingHistory &&
    !reCtl?.tailRow && !tr.streaming && shownPending.length === 0 && renderedOutbox.length === 0 &&
    keptUndelivered.length === 0 && !outgoing && !pendingReply,
  );

  const readEarlierAfterPaint = useEffectEvent(() => {
    const deferred = firstPagePaint.current === "deferred";
    firstPagePaint.current = undefined;
    if (deferred) loadEarlierNearTop();
  });
  const waitForFirstPagePaint = useEffectEvent(() => {
    if (!hasVisibleMessage || !earlier.hasMore) return;
    firstPagePaint.current = "waiting";
    // A frame callback runs before paint. Give the committed message a frame before paging.
    let task = 0;
    const frame = requestAnimationFrame(() => {
      task = window.setTimeout(() => readEarlierAfterPaint(), 0);
    });
    return () => {
      cancelAnimationFrame(frame);
      clearTimeout(task);
      firstPagePaint.current = undefined;
    };
  });
  useLayoutEffect(() => {
    if (live.firstRead) return waitForFirstPagePaint();
  }, [sessionKey, live.firstRead]);

  // Short pages may never produce a scroll event. Keep paging until the top is out of reach. A history rewrite can
  // land on an empty main timeline (all rows are hidden background rounds); its epoch/history change must re-run this
  // even when the item array is replaced in the same commit, and the rewrite branch has already released the guard.
  // Someone who goes to the top while the newest page is read (at first, or again as the connection comes) asks for nothing:
  // it is asked once that page is there.
  useEffect(() => {
    loadEarlierNearTop();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tr.items, tr.loading, tr.anchored, tr.pageEpoch, tr.replacing, tr.replaceEpoch, tr.history, earlier.stretches, earlier.hasMore, earlier.loadingEarlier, earlier.loadEarlier, earlier.due, collapsed, detachBackground, timelineHasVisibleRows]);

  // A rewrite guard can be armed by a surface that disappears in a later frame: the temporary outbox bubble of a send
  // the session queue then dedupes, or a pending bubble that settles. Also recovers when enabling detachment on an
  // already-open page collapses all visible rows without changing tr.items (#24004). While that rewrite-origin marker
  // or detachBackground is on and every rendered surface (main timeline rows, pending bubbles, visible outbox bubbles,
  // the error banner) has gone to zero, with older history remaining and nothing loading or erroring, release the lock
  // and page once (#25188).
  useEffect(() => {
    if (timelineHasVisibleRows && autoEarlierExhausted) setAutoEarlierExhausted(false);
  }, [timelineHasVisibleRows, autoEarlierExhausted]);

  useEffect(() => {
    const wasRewrite = rewriteGuardArmed.current;
    if (!wasRewrite && !detachBackground) return;
    if (!wasRewrite && autoEarlierCountRef.current >= MAX_AUTO_EARLIER_FILLS) {
      if (!timelineHasVisibleRows && earlier.hasMore && !earlier.loadingEarlier && !tr.loading && !tr.replacing && !tr.error) {
        setAutoEarlierExhausted(true);
      }
      return;
    }
    if (timelineHasVisibleRows || shownPending.length > 0 || renderedOutbox.length > 0 || bannerError) return;
    if (!earlier.hasMore || earlier.loadingEarlier || tr.loading || tr.replacing || tr.error) return;
    rewriteGuardArmed.current = false;
    suppressAutoEarlier.current = false;
    loadEarlierNearTopRef.current(wasRewrite);
  }, [
    detachBackground, timelineHasVisibleRows, shownPending.length, renderedOutbox.length, bannerError,
    earlier.hasMore, earlier.loadingEarlier, tr.loading, tr.replacing, tr.error,
  ]);
  // the banner's buttons go with it: the keyboard goes back to the composer, not on a touch screen alone (that would raise
  // the keyboard). Called on a press, by when the composer's box (declared below) is there.
  const backToComposer = () => {
    if (fine) focusComposerInput(composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT), { preventScroll: true });
  };
  // gone at once; a retry that did not go brings it back, as nothing else on the page could retry then
  const retryError = (send = retry) => {
    const key = tailKey;
    if (key) setErrorRetried(key);
    backToComposer();
    return send().then((went) => {
      if (!went && key) setErrorRetried((k) => (k === key ? undefined : k));
      return went;
    });
  };
  const dismissBanner = () => {
    if (!tailError) return;
    dismissError(errorChat, errorKey(tailError));
    setErrorClosed(errorKey(tailError));
    backToComposer();
  };
  // A new banner is brought into view in the box over the composer, which scrolls from its top when what is in it is
  // taller than the dock may be (a short phone, the main conversation's setup card and action bar above it): the chat no
  // longer shows the error. Once per error, so a reader scrolling that box is left alone; the chat itself never moves.
  const dockAbove = useRef<HTMLDivElement>(null);
  const [commandReveal, setCommandReveal] = useState<{ id: string; seq: number; pending: boolean }>();
  const commandRevealed = useCallback((id: string) => setCommandReveal((old) => old?.id === id ? { ...old, pending: false } : old), []);
  const bannerKey = bannerError ? errorKey(bannerError) : "";
  useLayoutEffect(() => {
    const box = dockAbove.current;
    const el = bannerKey ? box?.querySelector("[data-error-banner]") : null;
    if (!box || !el) return;
    const b = box.getBoundingClientRect();
    const r = el.getBoundingClientRect();
    const up = r.top - b.top;
    const down = r.bottom - b.bottom;
    if (up < 0) box.scrollTop += up;
    else if (down > 0) box.scrollTop += Math.min(down, up);
  }, [bannerKey]);
  // Claude Code's "while you were away" recap, open in full while it is the newest thing and not closed: the chat's last
  // line, in the flow with the agent's words (#1360: above the composer it covered the end of the reply)
  const recapKey = `${mid}/${sid}`;
  const [recapClosed, setRecapClosed] = useState(() => closedRecap(recapKey));
  useEffect(() => setRecapClosed(closedRecap(recapKey)), [recapKey]);
  const newestRecap = !assistant && lastLine?.kind === "recaps" ? lastLine.items[lastLine.items.length - 1] : undefined;
  const pendingRecap = newestRecap && recapClosed !== newestRecap.id ? newestRecap : undefined;
  const open = useMemo(() => openRecap(lines, pendingRecap), [lines, pendingRecap]);
  const dismissRecap = () => {
    if (!pendingRecap) return;
    closeRecap(recapKey, pendingRecap.id);
    setRecapClosed(pendingRecap.id);
  };
  // On a phone (#1996): what is under the chat stays within about half of the visible height (dock.ts); the keyboard is
  // up while the composer has the focus on a touch screen alone
  const narrow = useMedia(NARROW);
  // a narrow screen's cards fold and its dock keeps to DOCK_MAX (#1282)
  // a worker's conversation in a Team panel (embedded) and a task's or an Agent's side panel are a phone's width, so
  // their docks are one too: unbounded there, a plan with a question and a permission stood taller than the panel (#1282)
  const compactDock = narrow || Boolean(embedded) || inPanel;
  const keyboard = typing && !fine;
  // after a switch the keyboard goes to what is now shown (not on a touch screen: that would raise the keyboard)
  const termLayer = useRef<HTMLDivElement>(null);
  const shown = useRef(view);
  useEffect(() => {
    if (shown.current === view) return;
    shown.current = view;
    if (!fine) return;
    const frame = requestAnimationFrame(() => {
      const field = view === "term" ? termLayer.current?.querySelector("textarea") : composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT);
      field?.focus({ preventScroll: true });
    });
    return () => cancelAnimationFrame(frame);
  }, [view, fine]);
  // A card answered above the composer takes the focused button with it: the keyboard goes back to the composer (#5154).
  // Not on a touch screen alone (that would raise the keyboard), nor when something else took the focus.
  const dockFocus = useRef<Element | null>(null);
  // A card's own field being typed into (#11442): a page made short by Android's keyboard must not fold that card away,
  // until the focus leaves the card (its send arrow or options take it on the tap: folded then, the tap is lost)
  const [cardField, setCardField] = useState(false);
  const onDockFocus = (e: React.FocusEvent) => {
    dockFocus.current = composerBox.current?.contains(e.target) ? null : e.target;
    if (e.target.matches(COMPOSER_INPUT)) setCommandReveal(undefined);
    if (isCardField(e.target)) setCardField(true);
    else if (!inOwnCard(e.target)) setCardField(false);
  };
  const onDockBlur = (e: React.FocusEvent) => {
    if (!inOwnCard(e.relatedTarget)) setCardField(false);
  };
  // Checked after each render only while a control above the composer holds the focus (nothing to do otherwise)
  useEffect(() => {
    if (!dockFocus.current || !lostWith(dockFocus.current, document.activeElement, document.body)) return;
    dockFocus.current = null;
    setCardField(false);
    if (!fine) return;
    const field = composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT);
    // A preview switches to its editor synchronously. Leave the effect first and respect any intervening focus.
    if (field) queueMicrotask(() => {
      if (field.isConnected && document.activeElement === document.body) focusComposerInput(field, { preventScroll: true });
    });
  });
  // the run's time counts from the turn's start, as its "Working…" does (not from the session's last state change)
  const stateSince = session?.state_since;
  const itemsRetrying = Boolean(tr.reloading || tr.retrying || tr.loading);
  const retryItems = () => {
    if (slowFeedLoad && !itemsLoadError) {
      setSlowFeedLoad(false);
      setSlowFeedAttempt((n) => n + 1);
      tr.reload();
      onRefresh?.();
      return;
    }
    if (tr.reloading || tr.retrying || tr.loading) return;
    tr.reload();
    onRefresh?.();
  };
  const processing = !hasFeedback && !loadingChat && isAssistantMode && state === "working" && !backgroundOnly && !compactingOnly &&
    !liveSeg && (tr.loading || (opening && !tr.streaming) || outgoing > 0);
  const feedbackProcessing = sendFeedbackShown === "processing" || processing || ((sendFeedback === undefined || prePromoteHandoff) && acceptedPending);
  const runStart = (liveSeg ? turnStart(liveSeg) : undefined) ?? stateSince;
  // what the turn is doing, for the bar's words (cindy's status): kept as it was while it says the same
  const lastStep = useRef<RunStep | undefined>(undefined);
  const step = useMemo(() => sameStep(lastStep.current, runStep(liveSeg, streaming, subagents, callsAnswered)), [liveSeg, streaming, subagents, callsAnswered]);
  lastStep.current = step;
  const turnMode = isAssistantMode ? "assistant" : "agents";
  const liveLabel = liveSeg ? statusWords(null, step, isAssistantMode).text : undefined;
  // Rows for the bidirectional virtualizer. Exchanges carry identity + measured-height cache key; the other lines
  // (day dividers, feed notices, outbox bubbles) are lightweight and measured the same way.
  const transcriptRows: VirtualTranscriptRow[] = [];
  const pushFailedRows = (id: string, renderUndelivered: (m: UndeliveredMessage) => ReactNode) => {
    const list = placed.before.get(id);
    const outboxByEntry = new Map<string, ReactNode>();
    if (list) {
      for (const entry of list) {
        outboxByEntry.set(entry.id, <OutboxBubbles mid={mid} sid={sid} entries={[entry]} canRetry={!refusedNoRow} settledAt={outboxSettledAt} settledSeen={outboxSettledSeen} hasCurrentTerminal={hasCurrentTerminal} online={online} />);
      }
    }
    for (const item of mergePlacedFailures(list, placedUndelivered.before.get(id))) {
      const isO = item.kind === "outbox";
      transcriptRows.push({
        key: isO ? `failed:outbox:${item.entry.id}` : `undelivered:${item.message.id}`,
        kind: item.kind,
        estimate: 64,
        node: isO ? outboxByEntry.get(item.entry.id) : renderUndelivered(item.message),
      });
    }
  };
  const pushLineRow = (key: string, line: ChatLine, node: ReactNode, extra?: Partial<VirtualTranscriptRow>) => {
    if (line.kind === "segment") {
      const identity = line.id;
      transcriptRows.push({
        key,
        lineId: line.id,
        kind: "segment",
        segment: { identity, seg: line.seg, live: line.live, collaborationRoles },
        node,
        ...extra,
      });
    } else {
      transcriptRows.push({ key, lineId: line.id, kind: line.kind, estimate: isSaidOnDivider(line) ? 0 : 72, node, ...extra });
    }
  };
  const scrollVirtualTo = useCallback((top: number) => {
    const sc = scroller.current;
    if (sc) setScrollTop(sc, top);
  }, [setScrollTop]);
  // Hand only the last bounded preview to the window. Its module owns the persistent fold-aware cache.
  const preview = useMemo(() => ({ sessionKey, widthBucket, heights: new Map<string, number>() }), [sessionKey, widthBucket]);
  // as cindy's: gone once every step is done or a later message of the user's started another turn
  const planPill = plan && planOut && !plan.superseded && !planClosed && plan.done < plan.total ? (
    <Suspense key={plan.id} fallback={null}>
      <PlanPill
        planId={plan.id}
        todos={plan.todos}
        total={plan.total}
        step={plan.step}
        live={lastLive}
        onClose={closePlan}
        segs={segs}
        scope={`${mid}/${sid}:`}
        onJumpCall={jump}
        onJumpPlan={jumpToPlanChip}
        hasPlanChip={hasPlanChip}
      />
    </Suspense>
  ) : null;
  // Persona's own chats too (#3654), and from the moment the message is in, not from the hub's next push
  const background = useMemo(() => backgroundLine(session), [session]);
  const heldBackground = useMemo(
    () => heldBackgroundCommands(session, {
      state,
      backgroundEnded: !foreground,
      streaming: Boolean(streaming),
      outgoing: outgoing > 0,
      awaiting,
      replyFinished: step.kind === "text",
    }),
    [session, state, foreground, streaming, outgoing, awaiting, step.kind],
  );
  const queuedWaitTasks = useMemo(
    () => (heldBackground.length > 0
      ? heldBackground
      : hasQueue && state === "working" && backgroundEnded
        ? activeBackgroundCommands(session)
        : []),
    [heldBackground, hasQueue, state, backgroundEnded, session],
  );
  const showAmbientWait = Boolean(isAssistantMode && !hasQueue && heldBackground.length > 0 && canCompose);
  const openBackgroundTask = useCallback((task: BackgroundTask) => {
    openPanel({ kind: "background", mid, sid, task: task.id });
  }, [mid, sid]);
  // ✓ Done only for a turn that finished: one waiting on you, stopped or cut off by an error keeps its last words
  const done = !detached && turnDone(state, session, tailErrorLine ?? lastLine, tr.items);
  // While the run's status bar shows, the plan's pill sits on its row, at its start: one row instead of a row of pills
  // over the bar (the owner, 2026-12-02). Jump to bottom does not join it: it comes and goes as the reader scrolls, and
  // on the row it moved the bar and cut its width each time (#24239); it floats over the chat's bottom, as without the
  // bar. Without the bar the plan's pill stays as it was, so the dock never grows a row as the reader scrolls. The pills
  // keep one wrapper either way, so a flyout pinned open on the plan's pill stays; a phone on its side keeps its own
  // one-line layout.
  const [barShown, setBarShown] = useState(false);
  const inBarRow = barShown && !short;
  // centred on the row between two equal halves where the conversation is at least 680 px wide (its own width, not the
  // window's: a side panel in a wide window is narrow, #45203); a narrower one keeps them at its start, clear of the
  // time's card, which under 470 px drops its tokens beside the pill (RunningSpeedCard.tsx SPARE)
  const running = chromePlacements.showRunningStatusBar && session && (dockBarShown || assistantSpeedShown || canStopBackgroundRound) ? (
    <Suspense fallback={null}>
      <RunningStatusBar mid={mid} sid={sid} session={session} manager={skillManager} working={runningWorking} done={done} withdrawn={withdrawnTail}
        startedAt={runStart} clock={assistantSpeedShown ? false : barClock.current} plain={isAssistantMode}
        showSpeed={isAssistantMode ? assistantTokenSpeed : undefined}
        items={assistantSpeedShown ? tr.items : undefined}
        step={step}
        background={!backgroundState || backgroundState.kind === "workflow" ? background : null}
        wait={wait} subtasks={subtasks} command={command}
        hideForegroundVerb={assistantSpeedShown ? true : Boolean(dockTurnClock && clocks > 0)}
        backgroundRound={canStopBackgroundRound}
        onStop={canStopBackgroundRound ? interrupt : undefined}
        stopping={stopping} onShown={setBarShown} />
    </Suspense>
  ) : null;
  // The queue can unmount on a push before the request answers. Feedback belongs to the chat, not the queue.
  const queueView = useMemo(() => ({ active: false }), [draftKey, session?.manager]);
  useLayoutEffect(() => {
    queueView.active = true;
    return () => { queueView.active = false; };
  }, [queueView]);
  // Above either shape of the composer, as iOS keeps its queue above the input. A phone on its side keeps it to one
  // line beside the run's status.
  const queue = useMemo(
    () => (chromePlacements.showQueueStrip && session && (hasQueue || showAmbientWait) ? (
      <QueueStrip
        session={session}
        draftKey={draftKey}
        canEdit={canCompose && !readOnlySession && unverifiedRestored.length === 0}
        compact={short}
        persona={assistant ? persona.name : undefined}
        echoedIds={echoedMessageIds}
        pending={queueCandidates}
        optimistic={optimisticQueue}
        memory={queueMemory}
        onAccepted={queuedAccepted}
        onQueueRemoving={queuedRemoving}
        onQueueRemoved={queuedRemoved}
        cancelQueued={cancelQueued}
        isChatActive={() => queueView.active}
        offline={offlineLine ? true : undefined}
        waitTasks={queuedWaitTasks.length > 0 ? queuedWaitTasks : undefined}
        onStopWait={canStopForeground && !offlineLine ? interrupt : undefined}
        stoppingWait={stopping}
        onOpenBackgroundTask={embedded ? undefined : openBackgroundTask}
      />
    ) : null),
    [chromePlacements.showQueueStrip, session, hasQueue, showAmbientWait, draftKey, canCompose, readOnlySession, unverifiedRestored.length, short, assistant, persona.name, echoedMessageIds, queueCandidates, optimisticQueue, queuedAccepted, queuedRemoving, queuedRemoved, cancelQueued, queueView, offlineLine, queuedWaitTasks, canStopForeground, interrupt, stopping, embedded, openBackgroundTask],
  );
  // with the plan's pill showing and no status bar, "Jump to bottom" goes beside it (over the chat, they hid each other);
  // beside the bar it floats, so the bar keeps its place and width (#24239). The plan's pill keeps one wrapper either
  // way, so a flyout pinned open on it stays when the reader scrolls
  const jumpInDock = Boolean(planPill) && !inBarRow;
  const jumpText = away || detached ? jumpLabel(newSince) : "";
  const inlineJump = useMemo(() => jumpText && <JumpPill label={jumpText} onClick={toEnd} inline />, [jumpText, toEnd]);
  const pills = planPill ? (
    <div className={cx("flex shrink-0 items-center gap-2", !inBarRow && "flex-1 justify-center")} data-plan-pills>
      {planPill}
      {jumpInDock && inlineJump}
    </div>
  ) : null;
  // the header and the composer are memoized (a transcript push changes neither): what they get stays the same object
  // until it changes. The assistant's face reads only the last item's role and kind (lib/persona.ts personaState).
  const stopLoop = useCallback((text: string) => void deliver({ text, images: [] }, uuid()), [deliver]);
  // Only report real launching tool_use calls in the parent transcript (exclude synthetic timestamp-placed child cards).
  const hasCall = useCallback((call: string) => itemsNow.current.some((it) => it.kind === "tool_use" && it.tool_use_id === call), []);
  // the Background tasks panel stops the /loop and shows a workflow's or subagent's call through the page showing the chat (#5421, #14323)
  useEffect(() => (assistant || embedded ? undefined : provideBackgroundChat(mid, sid, { stopLoop, jumpToCall: jump, hasCall })), [assistant, embedded, mid, sid, stopLoop, jump, hasCall]);
  // cached content stays up when a read fails: the pill says so, the pinned load-error notice covers unanchored/empty failures
  const refreshFailed = tr.items.length > 0 && !showItemsLoadError ? tr.error || refreshError : undefined;
  const showNotLivePill = !showItemsLoadError && Boolean(tr.notLive || refreshFailed);
  const lastItem = assistant ? live.items.at(-1) : undefined;
  const lastRole = lastItem?.role;
  const lastKind = lastItem?.kind;
  const faceLast = useMemo(() => (lastRole && lastKind ? { role: lastRole, kind: lastKind } : undefined), [lastRole, lastKind]);
  // /clear opens the same chooser as the header. Main and earlier direction hubs keep their own action.
  const commands = useMemo(
    () => {
      const side = !embedded && canSideQuestion ? [{ word: "/btw", text: "/btw ", desc: t("chat-chatview.btw_desc") }] : [];
      if (!assistant) {
        const agent = agentCommands(AGENT_COMMANDS, session, hubFeatures, clearTarget);
        return [...side, ...agent.filter((c) => !(embedded && c.text === WORKFLOWS_COMMAND))];
      }
      const clear = clears || directionClear.available
        ? mainCommands(clears === "fresh" ? t("assistant-assistantchat.segment_menu") : undefined) : [];
      const goal = !session?.unlisted && canUseGoalCommand(session, true) ? [goalCommand()] : [];
      return [...side, ...clear, ...goal, ...(session && !session.unlisted ? [permissionsCommand()] : [])];
    },
    [assistant, clears, directionClear.available, session, hubFeatures, clearTarget, embedded, canSideQuestion],
  );
  // the permission picker after the + (#5324), where the mode can be switched: a Persona conversation whatever its state
  // (the hub applies it, #2416), an agent with modes while it runs; Plan mode is the + panel's check row. An agent that
  // lists its own modes (#8261) gets the picker with those two, and no Plan mode. "Is this a Persona conversation" is
  // `isAssistantChat`, not the page's `assistant` prop: a direction leader's conversation and an embedded chat
  // (`session.assistant`, the Team/Sides panel) reach here without the prop and are Persona conversations all the same.
  const modesOn = Boolean(session && !session.unlisted) && !plain && (isAssistantChat || (hasModes(session) && (activityOf(session!) !== "offline" || stoppedClaudeModes(session))));
  const autoClassifierFailure = useMemo(() => detectAutoClassifierFailure(session, live.items), [session, live.items]);
  const [dismissedClassifierId, setDismissedClassifierId] = useState<string | null>(null);
  const showAutoClassifierBanner = Boolean(session && autoClassifierFailure && dismissedClassifierId !== autoClassifierFailure.id);
  const listedOn = Boolean(session && !session.unlisted) && !plain && !isAssistantChat && (Boolean(listedModesOf(session)) || nativeCodexModes(session!)) && activityOf(session!) !== "offline";
  const leading = useMemo(() => (session && (modesOn || listedOn) ? <PermissionPicker session={session} assistant={isAssistantChat} /> : null), [session, modesOn, listedOn, isAssistantChat]);
  const planMode = usePlanMode(modesOn ? session : undefined, isAssistantChat);
  // the model pill: an Agent's (#5032), a Persona conversation's (#5033, its pick kept for the conversation)
  const trailing = useMemo(() => {
    if (!session || session.unlisted) return null;
    return isAssistantChat ? <AssistantModelPill session={session} /> : <AgentModelPill session={session} />;
  }, [session, isAssistantChat]);

  // The route already identifies the tasks panel while the session is still loading.
  const showConversationTasks = Boolean((assistant || inPage) && !embedded && !chrome && session?.space !== "health");
  const conversationTasksOpen = panel?.kind === "conversation-tasks" && panel.mid === mid && panel.sid === sid;
  const conversationTasks = useMemo<ChatHeaderPlacement | undefined>(() => (showConversationTasks
    ? {
      id: CONVERSATION_TASKS, checked: conversationTasksOpen,
      onSelect: () => togglePanel({ kind: "conversation-tasks", manager: skillManager, mid, sid, workspaceDefault: assistant && workspaceLab() }),
    }
    : undefined), [showConversationTasks, conversationTasksOpen, mid, sid, skillManager, assistant]);
  // the header's Team button (#5180): on a lead with workers, at every width (a phone has no other way to the panel); its dot
  // says a worker needs you while the panel is shut
  const teamCount = leads ? workerCount(session) : 0;
  const teamNeeds = workers.some((w) => stateOf(w) === "needs_you");
  const toggleTeam = useCallback(() => {
    if (teamPanelOf(getPanel(), mid, sid)) return openPanel(null);
    recordTeam(mid, sid, "open");
    openPanel({ kind: "team", mid, sid });
  }, [mid, sid]);
  const team = useMemo(() => (teamCount > 0 ? { open: teamOpen, needs: teamNeeds, onToggle: toggleTeam } : undefined), [teamCount, teamOpen, teamNeeds, toggleTeam]);
  // the header's Side sessions button (#7944): while it has sides, with their count and a dot while one needs you, both
  // from the side rows held here (a side seen here shows at once), else the hub's rollup for them
  const hubSide = sidesHere && session ? hubSides(session) : undefined;
  const sideCount = kids.loaded ? sides.length : Math.max(sides.length, hubSide?.sides ?? 0);
  const sideNeeds = sides.some((w) => stateOf(w) === "needs_you") || (!kids.loaded && (hubSide?.needs_you ?? 0) > 0);
  const toggleSide = useCallback(() => toggleSides(mid, sid, Boolean(sidesPanelOf(getPanel(), mid, sid))), [mid, sid]);
  const sideControl = useMemo(() => (sideCount > 0 ? { count: sideCount, open: sidesOpen, needs: sideNeeds, onToggle: toggleSide } : undefined), [sideCount, sidesOpen, sideNeeds, toggleSide]);
  const subagentPanel = panel?.kind === "subagent" && panelBelongsToAgent(panel, mid, sid) ? panel : undefined;
  const subagentShown = panelDrawn && subagentPanel ? { mid: subagentPanel.mid, sid: subagentPanel.sid } : undefined;
  const subagentMid = subagentShown?.mid;
  const subagentSid = subagentShown?.sid;
  const elsewhere = useCallback((ix: Interaction) =>
    (Boolean(teamShown) && ix.session_id === teamShown) ||
    (Boolean(sideShown) && (ix.session_id === sideShown || ix.folded_side === sideShown)) ||
    Boolean(subagentSid && ix.machine_id === subagentMid && ix.session_id === subagentSid), [teamShown, sideShown, subagentMid, subagentSid]);
  // a worker's or subagent's own cards in its conversation (embedded) are its own there, not "From subagent"
  const docked = useMemo(() => {
    const mine = interactions.filter((ix) => !elsewhere(ix));
    if (embedded) return mine.map((ix) => (ix.machine_id === mid && ix.session_id === sid && ix.folded_under ? asOwnCard(ix) : ix));
    if (isMain) return mainChatCards(assistantInfo, mine, sid, mid, skillManager);
    return mine.map((ix) => (ix.machine_id === mid && ix.session_id === sid && ix.folded_under && isConversationReplyCard(ix) ? asOwnCard(ix) : ix));
  }, [interactions, elsewhere, embedded, isMain, assistantInfo, skillManager, mid, sid]);
  // A card belongs to the visible child pane, To Decide, or the stack. A task request must not appear in two places.
  const turnSplit = useMemo(() => (assistant ? splitTurnAsks(docked, mid, sid) : { turn: [], rest: docked }), [assistant, docked, mid, sid]);
  const taskDecisions = useMemo(() => allTaskDecisions.filter(({ interaction }) => !elsewhere(interaction)), [allTaskDecisions, elsewhere]);
  const [actionBarCapsuleRow, setActionBarCapsuleRow] = useState(false);
  // Use the capsule row's existing height whenever AssistantActionBar renders capsules or decisions so Jump to Bottom
  // cannot cover the last line or resize the viewport.
  const jumpByDecision = Boolean(assistant) && !jumpInDock && !takeover && !picker && !composerLockedByHistory
    && (turnSplit.turn.length > 0 || taskDecisions.length > 0 || actionBarCapsuleRow);
  const taskDecisionKeys = useMemo(() => new Set(taskDecisions.map(({ interaction }) => decisionKey(interaction))), [taskDecisions]);
  const stacked = useMemo(() => turnSplit.rest.filter((ix) => !taskDecisionKeys.has(decisionKey(ix))), [turnSplit.rest, taskDecisionKeys]);
  const trayAsks = useMemo(() => (assistant ? splitTurnAsks(interactions, mid, sid).rest : interactions), [assistant, interactions, mid, sid]);
  // a card its task's supervisor holds is not the user's yet: not in Needs you, in any conversation (#38758)
  const actionBarAsks = useMemo(() => (isMain ? docked : trayAsks).filter((ix) => !taskDecisionKeys.has(decisionKey(ix)) && !supervisorHeld(ix)), [isMain, docked, trayAsks, taskDecisionKeys]);
  // Main watches all tasks in its tray. Only an owning conversation can use the
  // composer's task slot, and live questions take precedence over a saved ask.
  const later = useFeed((s) => s.later);
  const ownerDock = assistant && !isMain && !embedded && !takeover && !picker && !composerLockedByHistory &&
    !docked.length && !allTaskDecisions.length;
  const ownedTasks = useStore((s) => ownerDock ? s.todos : undefined);
  const decisionTodo = useMemo(() => {
    if (!ownedTasks) return agentDecision;
    let oldest: typeof agentDecision;
    for (const todo of ownedTasks) {
      if (!sameManager(todo.manager, skillManager) || !taskInConversation(todo, sid)) continue;
      // A quiet decision follows its current supervisor, just as it does in the Needs you tray.
      if (todo.quiet && todo.supervision?.supervisor !== sid) continue;
      const ask = openAsk(todo);
      if (ask?.outcome !== "decide" || ask.questions?.length || !waitsForOwner(todo) || later[decisionLaterKey(todo)]) continue;
      if (!oldest || byTime(ask.asked_at, oldest.ask?.asked_at) < 0) oldest = todo;
    }
    return oldest;
  }, [ownedTasks, agentDecision, skillManager, sid, later]);
  const decisionKeyHere = decisionTodo && decisionLaterKey(decisionTodo);
  const decisionDeferred = Boolean(decisionKeyHere && later[decisionKeyHere]);
  const [trayOpen, setTrayOpen] = useState(false);
  const [collapsedDecision, setCollapsedDecision] = useState<string>();
  // A card waits in this chat's dock (its own or a child's, a task decision here or in To Decide): the composer offers no
  // suggested reply, so the card stays the one place to answer it (#23226).
  const cardWaits = docked.length > 0 || taskDecisions.length > 0 || Boolean(decisionTodo && !decisionDeferred);
  const waitsForBackground = heldBackground.length > 0 || (state === "working" && commandQueueHeld);
  const mainSetup = useSyncExternalStore(subscribeModelLists, () => isMain ? mainDefault(displayMachineId) : undefined, () => undefined);
  const claudeVersion = useStore((s) => isAssistantMode && session?.agent === "claude"
    ? s.machines.find((m) => m.id === displayMachineId)?.claude_version : undefined);
  const activeManager = mainCache?.manager || session?.manager || shownManager;
  const [interjectOverride, setInterjectOverride] = useState<{ manager: string; value: boolean } | null>(null);
  const [interjectSaving, setInterjectSaving] = useState(false);
  const interjectBusyRef = useRef(false);
  const interjectAvailable = typeof assistantInfo?.interject_background === "boolean" && (assistantInfo.manager || shownManager) === activeManager;
  const interject = interjectAvailable && (
    interjectOverride?.manager === activeManager
      ? interjectOverride.value
      : assistantInfo.interject_background === true
  );
  const interjectStateRef = useRef({ available: false, value: false, manager: shownManager });
  interjectStateRef.current = { available: interjectAvailable, value: interject, manager: activeManager };
  const toggleFollowUpMode = useCallback(() => {
    const { available, value, manager } = interjectStateRef.current;
    if (!available || interjectBusyRef.current) return;
    const next = !value;
    interjectBusyRef.current = true;
    setInterjectSaving(true);
    setInterjectOverride({ manager, value: next });
    void api<{ manager?: string; interject_background?: boolean }>("/assistant", {
      method: "PUT",
      json: { interject_background: next },
      headers: { [MANAGER_HEADER]: manager },
    }).then(async (r) => {
      if ((r.manager && r.manager !== manager) || r.interject_background !== next) {
        throw new Error(t("chat-composer.follow_up_toggle_unconfirmed"));
      }
      await Promise.resolve(refreshAssistant()).catch(() => {});
    }).catch((e) => {
      toast(t("chat-composer.follow_up_toggle_failed", { error: errorText(e) }), "error");
    }).finally(() => {
      interjectBusyRef.current = false;
      setInterjectSaving(false);
      setInterjectOverride((cur) => (cur?.manager === manager && cur.value === next ? null : cur));
    });
  }, []);
  const nextOptions = !isAssistantMode ? undefined : skillLauncher || legacyModel
    ? { launcher: skillLauncher, model: legacyModel }
    : session?.model_pick ?? (mainSetup ? {
      launcher: mainSetup.provider,
      model: mainSetup.model_source !== "launcher" ? mainSetup.model : undefined,
      effort: mainSetup.effort,
      permissionMode: mainSetup.permission_mode,
    } : undefined);
  const followUpOptions: FollowUpDeliveryOptions = {
    assistant: isAssistantMode, interject: interjectAvailable ? interject : undefined,
    backgroundEnded: !foreground, heldBackground: waitsForBackground, cardWaits,
    next: nextOptions, claudeVersion,
  };
  const deliveryMode = followUpDeliveryMode(session, followUpOptions);
  const canSteer = canSteerFollowUp(session, followUpOptions);
  const followUpSafetyGuarded = isFollowUpSafetyGuarded(session, followUpOptions);
  deliveryModeRef.current = deliveryMode;
  followUpOptionsRef.current = followUpOptions;
  useEffect(() => {
    if (deliveryMode === "queue") void preloadQueuePanel().catch(() => {});
  }, [deliveryMode]);
  const routeCardKey = useSyncExternalStore(subscribeRoute, focusedCardKey, () => undefined);
  const routeCardId = routeCardKey?.split("\0")[0];
  const commandInSlot = stacked.some((request) => request.id === commandReveal?.id);
  const answeredHere = teamShown || sideShown || subagentShown ? answered.filter((a) => !elsewhere(a.ix)) : answered;
  const delegatedHere = teamShown || sideShown || subagentShown ? delegated.filter((d) => !elsewhere(d.ix)) : delegated;
  const [pendingCardOpen, setPendingCardOpen] = useState(false);
  const pendingCards = messageStream["core/conversation.interactive-cards"]({
    interactions: focusedFirst(stacked, commandInSlot ? commandReveal?.id : routeCardId),
    answered: answeredHere,
    delegated: delegatedHere,
    offerNext: inPage && !assistant ? { mid, sid } : undefined,
    narrow: compactDock,
    short: short && !cardField,
    keyboard,
    reveal: commandInSlot && commandReveal?.pending === true,
    onDismissKeyboard: () => composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT)?.blur(),
    onOpenChange: setPendingCardOpen,
  });

  // One card slot (#23417): the Agent's own cards block it from going on, so they lead; the task decision its linked
  // task waits on opens from a row under them that says what it is. With only one of the two, no row and no extra press.
  const decisionHere = Boolean(decisionTodo) && !decisionDeferred && (!assistant || (!trayOpen && collapsedDecision !== decisionKeyHere));
  const [decisionOpen, setDecisionOpen] = useState(false);
  const bothWait = Boolean(pendingCards) && decisionHere;
  useEffect(() => {
    if (!bothWait) setDecisionOpen(false);
  }, [bothWait, decisionTodo?.id, decisionTodo?.ask?.asked_at]);
  const showDecision = decisionHere && (!pendingCards || decisionOpen);
  const decisionAsk = decisionTodo && openAsk(decisionTodo);
  // behind the decision, a card its task's supervisor holds is listed but not counted, as in the stack (#38758)
  const owedBehind = userCards(stacked).length;
  const swapRow = bothWait && (
    <FoldRow
      // the same words the stack's own folded row uses, so one row shape says one thing; it counts what it stands for:
      // the decision while the Agent's cards lead, the cards behind it once the decision does
      label={!decisionOpen ? t("chat-interactions.pending", { count: 1 }) : owedBehind ? t("chat-interactions.pending", { count: owedBehind }) : t("chat-interactions.queue_show_all")}
      needs={!decisionOpen || owedBehind > 0}
      detail={decisionOpen
        ? [...stacked].map(cardLine).join(" · ")
        : `${t("assistant-tasks.review_needs_user")} · ${decisionAsk?.headline || decisionAsk?.question || decisionAsk?.verdict || ""}`}
      onClick={() => setDecisionOpen((open) => !open)}
    />
  );

  // No room for a card (a short screen, the keyboard up): the decision folds to one line, as the card stack does. The
  // line gives the room back the same way — dismissing the keyboard, or opening it where the screen is merely short.
  const [unfoldedDecision, setUnfoldedDecision] = useState<string>();
  const foldDecision = short || (assistant && narrow);
  const noCardRoom = keyboard || (foldDecision && unfoldedDecision !== decisionKeyHere) || (!assistant && Boolean(decisionKeyHere) && collapsedDecision === decisionKeyHere);
  useEffect(() => {
    if (!foldDecision && !keyboard) setUnfoldedDecision(undefined);
  }, [foldDecision, keyboard]);
  const decisionSummary = showDecision && noCardRoom && (
    <FoldRow
      label={t("assistant-tasks.review_needs_user")}
      detail={decisionAsk?.headline || decisionAsk?.question || decisionAsk?.verdict || ""}
      onClick={() => {
        if (keyboard) composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT)?.blur();
        else {
          setCollapsedDecision(undefined);
          setUnfoldedDecision(decisionKeyHere);
        }
      }}
    />
  );

  const [assistantDecisionCardShown, setAssistantDecisionCardShown] = useState(false);
  const decisionCardOpen =
    (showDecision && !noCardRoom && Boolean(decisionTodo)) ||
    (Boolean(assistant) && assistantDecisionCardShown && (turnSplit.turn.length > 0 || taskDecisions.length > 0));
  const waitingCardOpen = !picker && !composerLockedByHistory && (
    (!showDecision && stacked.length > 0) || decisionCardOpen
  );
  const dockMax = dockMaxHeight({ compact: compactDock, commandInSlot, waitingCardOpen });

  const overviewId = useId();
  const showOverview = !assistant && !embedded && Boolean(session);
  const overviewSubagentsAsk = useOverviewSubagentsAsk(mid, sid);
  useEffect(() => {
    if (!overviewSubagentsAsk || !showOverview) return;
    doneOverviewSubagentsAsk(mid, sid);
    const activePanel = getPanel();
    if (activePanel && (activePanel.kind === "background" || activePanel.kind === "subagent") && activePanel.from === "overview") {
      openPanel(null);
    }
    if (workspaceLab()) openPanel({ kind: "overview", mid, sid });
    else setOverviewOpen(true);
    setFocusSubagents((n) => n + 1);
  }, [overviewSubagentsAsk, showOverview, mid, sid]);
  const subagentPanelAsk = useSubagentPanelAsk(mid, sid);
  useEffect(() => {
    if (!subagentPanelAsk || embedded) return;
    doneSubagentPanelAsk(mid, sid);
    // Open after useSessionPanels runs on route arrival so the panel is not closed by arrival cleanup.
    queueMicrotask(() => {
      openPanel({
        kind: "subagent",
        mid: subagentPanelAsk.mid,
        sid: subagentPanelAsk.sid,
        parentMid: mid,
        parentSid: sid,
        call: subagentPanelAsk.call,
        from: subagentPanelAsk.from,
      }, { push: false });
    });
  }, [subagentPanelAsk, embedded, mid, sid]);
  useEffect(() => {
    if (!showOverview || !overviewOpen) return;
    // The origin owns both the visible dependent detail and the one Cmd+B remembers. Its closure, including leaving
    // this conversation, invalidates both; while it stays open, Cmd+B can close and restore the detail as usual.
    return () => invalidateOverviewPanel(mid, sid);
  }, [showOverview, overviewOpen, mid, sid]);
  const overview = useMemo(() => showOverview
    ? { id: overviewId, open: overviewOpen, toggle: () => setOverviewOpen((open) => !open) }
    : undefined, [overviewId, overviewOpen, showOverview]);
  // An Agent's Session overview lists its background work. An Assistant conversation has no overview: while it has such
  // work, the button there opens the list of it in the side panel.
  const backgroundNow = useNow(30_000, Boolean(assistant && session?.workflows?.length));
  const backgroundOpen = Boolean(panelDrawn && backgroundPanelOf(panel, mid, sid));
  const backgroundHere = Boolean(assistant && !embedded && session && (backgroundOpen || hasBackgroundWork(session, backgroundNow)));
  const backgroundOverview = useMemo(() => backgroundHere
    ? { background: true, open: backgroundOpen, toggle: () => toggleBackgroundPanel(mid, sid) }
    : undefined, [backgroundHere, backgroundOpen, mid, sid]);
  // drawn from its first opening on, so that it closes with its motion too (SessionOverview)
  const [overviewMounted, setOverviewMounted] = useState(false);
  if (overview?.open && !overviewMounted) setOverviewMounted(true);
  // Its background or subagent detail takes the side panel's space, rather than squeezing the mounted overview and losing its place.
  const overviewDetail = panelDrawn && (backgroundPanelOf(panel, mid, sid)?.from === "overview" || subagentPanel?.from === "overview");
  const composerDisabled = Boolean(offlineLine) || sessionClearing || (!noRow && !hydrating && !canCompose);
  const commentImagesRef = useRef<CommentImagePicker | null>(null);
  const addCommentImages = useCallback<CommentImagePicker>(async (target, files, signal) => {
    await commentImagesRef.current?.(target, files, signal);
  }, []);
  const commentImagePicker = canCompose && !composerDisabled && !editingLast ? addCommentImages : undefined;
  useEffect(() => {
    if (notFound || !mid || !sid) return;
    return registerChatActions(mid, sid, { actions: chat, onAddCommentImages: commentImagePicker });
  }, [notFound, mid, sid, chat, commentImagePicker]);
  const composerBlocked = gate.blocked ?? noRowBlock ?? (section?.pending ? { label: t("assistant-assistantchat.segment_starting") } : undefined);
  const showFollowUpToggle = canSteer && (isAssistantMode || Boolean(session && agentQueuesFollowUp(session))) &&
    interjectAvailable && !readOnlySession && !composerDisabled && !composerBlocked;
  const followUpMode = useMemo(
    () => (showFollowUpToggle ? { steer: interject, busy: interjectSaving, onToggle: toggleFollowUpMode } : undefined),
    [showFollowUpToggle, interject, interjectSaving, toggleFollowUpMode],
  );
  const holdReadOnlyReason = holdDraftFocus && composerDisabled && (!rawReadOnlyTakeover || Boolean(offlineLine))
    ? offlineLine
      ? offlineLine
      : rawReadOnlyContinue && session
        ? `${terminalResume(session) === "available"
            ? t("chat-readonly-agent.stopped")
            : sourceSubtitle(session) || session.read_only_reason || t("chat-readonly-agent.reason")}${sessionMachine?.online === false ? ` ${t("chat-readonly-agent.computer_offline")}` : ""}`
        : sourceSubtitle(session) || session?.read_only_reason || t("chat-chatview.view_only")
    : undefined;
  const expandedHoldReadOnlyReason = holdDraftFocus && composerDisabled && rawReadOnlyTakeover && !offlineLine
    ? claudeTakeover && !claudeTakeover.can_resume
      ? (claudeTakeover.reason === "desktop" ? t("chat-claude-takeover.desktop") : t("chat-claude-takeover.unavailable"))
      : sourceSubtitle(session) || session?.read_only_reason || t("chat-chatview.view_only")
    : undefined;
  const composerPlaceholder = offlineLine || (
    waitsFirst ? t("chat-chatview.codex_first_placeholder") :
    refusedNoRow ? t(gone ? "chat-chatview.session_gone_placeholder" : "chat-chatview.connecting_placeholder") :
    sessionViewOnly && !resumeOnSend ? (holdReadOnlyReason || t("chat-chatview.view_only")) :
    computerAway && awayLine ? awayLine :
    !compacting && waitsForBackground && (isAssistantMode || (session && agentQueuesFollowUp(session))) ? t("chat-chatview.queue_placeholder_background") :
    cardWaits && state !== "offline" ? t("chat-chatview.card_waits_placeholder") :
    deliveryMode === "queue" ? t("chat-chatview.queue_placeholder") :
    deliveryMode === "immediate" ? t("chat-chatview.immediate_placeholder") :
    assistant ? askPlaceholder ?? (tr.items.length > 0 ? t("chat-chatview.reply_placeholder", { name: persona.name }) : t("chat-chatview.ask_placeholder", { name: persona.name })) :
    t("chat-chatview.agent_placeholder")
  );
  const agentCompactBlocked = Boolean(composerDisabled || composerBlocked || hasTaskRoute);
  const canManageGoal = Boolean(
    session && !agentCompactBlocked && !readOnlySession && !viewingHistory && !composerLockedByHistory && !archivedHere &&
    !session.deleted && canUseGoalCommand(session, isAssistant),
  );
  // Assistant compaction calls the hub HTTP endpoint directly, so composer send disables (e.g. offlineLine) do not gate it.
  const compactBlocked = isAssistant
    ? Boolean(gate.blocked || readOnlySession || archivedHere || session?.archived || session?.unlisted || !sessionCan(session, "send"))
    : agentCompactBlocked;
  const compactBusy = Boolean(working || outgoing > 0);
  const showComposerControls = !readOnlySession && !readOnlyContinue && !childReadOnly;
  // Move the same controls out of the hidden editor, not the draft or the queue. Respect More, hidden and bottom-bar placements.
  const foldedSettings = session?.agent === "claude" || session?.agent === "codex";
  const foldPermission = foldedSettings && composerLayout.inComposer.some(({ id }) => id === "core/composer.permission-mode");
  const foldModel = foldedSettings && composerLayout.inComposer.some(({ id }) => id === "core/composer.model");
  const statusProps = !readOnlyTakeover && session ? {
    session, assistant: isAssistant, items: earlier.liveItems, stretch: earlier.host,
    lines: displayItems === earlier.liveItems ? allLines : undefined,
    hasUnloadedHistory: Boolean(earlier.hasMore || earlier.stretches.length > 0),
    onJumpToItem: jumpToTopicItem, compactBlocked, compactBusy,
    onCompact: isAssistant || readOnlySession || archivedHere || session.archived || session.deleted ? undefined : compactSession,
    showSource: !readOnlyContinue,
    noContext: plain,
  } : null;
  const hubSupportsAssistantCompact = useStore((s) => hubHas(s.features, COMPACT_FEATURE));
  const hubSupportsAssistantSegments = useStore((s) => hubHas(s.features, ASSISTANT_SEGMENTS_FEATURE));
  const bannerCompactKind = bannerError ? compactResendKind(bannerError.info.code, session?.turn_error_code) : null;
  const compactResend = compactResendSupport(session, {
    assistant,
    hubSupportsAssistantCompact,
    hubSupportsAssistantSegments,
    errorKind: bannerCompactKind,
    blocked: Boolean(gate.blocked),
    offline: Boolean(offlineLine),
    composerDisabled,
    routed: hasTaskRoute,
    working,
    outgoing: outgoing > 0,
    stopped: resumeOnSend,
  });
  const isBannerCompactResend = bannerCompactKind !== null;
  // the owner's message a safeguards refusal stopped (#38992), sent again only on their press and only while the turn had
  // done nothing yet: work already done must not be done twice. `refusedBanner` is when ErrorBanner says "Send again".
  const refusedBanner = assistant && bannerError?.info.code === "safeguards" && (turnFix ? Boolean(turnFix.resend) : true);
  const resendsRefused = Boolean(refusedBanner && bannerError && canRetry && !failedTurnHasCompletedWork(lines, bannerError.id, session));
  const failedTurnCandidate = useMemo(
    () =>
      (isBannerCompactResend || resendsRefused) && bannerError
        ? failedTurnToResend(lines, bannerError.id, {
            internalCompactIds: internalCompactIds.current,
            captured: deliveredPayloads.current,
          })
        : null,
    [isBannerCompactResend, resendsRefused, bannerError, lines],
  );
  const canOfferCompactResend = Boolean(
    isBannerCompactResend && compactResend.supported && (compactResend.mode === "assistant-fresh-segment" || canResendFailedTurn(failedTurnCandidate)),
  );
  const canResendRefused = resendsRefused && canResendFailedTurn(failedTurnCandidate);
  const resendRefused = async () => {
    const resolved = await resolveFailedTurnPayload(failedTurnCandidate, mid, sid);
    if (chatNow.current !== `${mid}/${sid}`) return true;
    return resolved.ok && deliver(resolved.payload, uuid());
  };
  const bannerKeyNow = useRef("");
  bannerKeyNow.current = bannerError ? tailKey : "";
  const compactAndResend = useCallback(async () => {
    const mode = compactResend.mode;
    if (!canOfferCompactResend || !bannerError || !session || !mode || compactResendCtl.current) return;
    const snapLines = linesNow.current;
    const guard = () => `${chatNow.current}\0${trNow.current.replaceEpoch}\0${trNow.current.history}\0${bannerKeyNow.current}\0${linesNow.current.at(-1)?.id}\0${items.current.at(-1)?.id}`;
    const snap = guard();
    const ctl = new AbortController();
    compactResendCtl.current = ctl;
    setCompactingToResend(true);
    try {
      const { runCompactAndResend } = await import("../../../lib/wait-for-compaction");
      if (ctl.signal.aborted || guard() !== snap) return;
      await runCompactAndResend({
        mid, sid, draftKey, bannerErrorId: bannerError.id, bannerCompactKind, mode,
        session, hubSupportsAssistantSegments, tailKey, signal: ctl.signal, lines: snapLines, candidate: failedTurnCandidate,
        internalCompactIds: internalCompactIds.current, deliveredPayloads: deliveredPayloads.current,
        getItems: () => items.current,
        subscribeItems: (fn) => { itemsListeners.current.add(fn); return () => itemsListeners.current.delete(fn); },
        deliver, sendMessageNow: (payload) => sendMessageNow.current(payload), backToComposer,
        setErrorRetried, notify: toast,
      });
    } catch (error) {
      if (!ctl.signal.aborted) toast(t("assistant-assistantchat.compact_start_failed", { error: errorText(error) }), "error");
    } finally {
      if (compactResendCtl.current === ctl) {
        compactResendCtl.current = null;
        setCompactingToResend(false);
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- backToComposer reads stable refs and fine media state
  }, [canOfferCompactResend, bannerError, bannerCompactKind, session, compactResend.mode, failedTurnCandidate, hubSupportsAssistantSegments, tailKey, mid, sid, draftKey, deliver]);

  const locateTarget = useMemo<SidebarLocateTarget | null>(() => {
    if (chrome || session?.unlisted || (noRow && !isMain)) return null;
    const targetMid = session?.machine_id ?? mid;
    const targetSid = session?.session_id ?? sid;
    if (!targetSid) return null;
    return sidebarLocateTarget({ mid: targetMid, sid: targetSid, assistant, main: isMain });
  }, [chrome, session, noRow, mid, sid, assistant, isMain]);

  const stageCardOpen = waitingCardOpen && (decisionCardOpen || !short || cardField || pendingCardOpen);
  const stageCompact = compactDock && (stageCardOpen || keyboard || cardField);
  const syncStageScroll = useCallback(() => {
    const sc = scroller.current;
    if (!sc || !atEnd.current || gliding.current || scrollMode.current === "jumping_to_end") return;
    setScrollTop(sc, sc.scrollHeight);
  }, [setScrollTop]);
  const stageHost = useMemo(
    () => ({ host: stageEl, visible: view === "chat", compact: stageCompact, narrow: compactDock, syncScroll: syncStageScroll }),
    [stageEl, view, stageCompact, compactDock, syncStageScroll],
  );

  // Runtime status portals into Header's title row via a stable ref callback so Header's memo stays intact on transcript updates.
  const [runtimeSlot, setRuntimeSlot] = useState<HTMLSpanElement | null>(null);
  const persistentStatus = (isMain || isNonMainAssistant) && !embedded && !notFound && (
    <PersistentAssistantStatus sid={sid} manager={session?.manager ?? assistantManager}
      direction={isNonMainAssistant ? session : undefined} section={section?.kind === "auto" ? section.ordinal : undefined}
      showRuntime={chromePlacements.showRunningStatusBar} runtimePortal={runtimeSlot} />
  );

  // The strip is drawn above the composer, so a read-only footer or hidden dock has none (a phone on its side keeps it by the status).
  const queueShown = Boolean(queue) && canShowQueueSurface;
  // Kept as one string, so new words in the transcript do not redraw every line.
  const inQueueKey = useMemo(() => (queueShown ? messagesInQueue(ownQueued, lines).join("\n") : ""), [queueShown, ownQueued, lines]);
  const linesCtx = useMemo<ChatContextValue>(() => (inQueueKey ? { ...ctx, inQueue: inQueueKey.split("\n") } : ctx), [ctx, inQueueKey]);
  const queueAcceptance = !chromePlacements.showQueueStrip && session?.queued?.length ? (
    <Suspense fallback={null}>
      <QueueAcceptance key={draftKey} session={session} pending={queueCandidates} memory={queueMemory} onAccepted={queuedAccepted} />
    </Suspense>
  ) : null;

  const page = (
    <div className={cx("@container/session flex min-h-0 min-w-0 flex-col", embedded ? "flex-1" : "h-full")}>
      {queueAcceptance}
      {!embedded && <Header
        session={headerSession}
        locateTarget={locateTarget}
        starting={starting}
        interactions={interactions}
        overview={overview ?? backgroundOverview}
        title={title}
        direction={directionName !== undefined && !isMain && !notFound}
        freshAction={freshAction}
        directionClear={directionClearEligible && (directionClear.available || directionClear.busy) ? directionClear : undefined}
        sessionClear={sessionClearAvailable || sessionClearing ? { busy: sessionClearing, clear: () => runSessionClear(true) } : undefined}
        machineName={machineName}
        assistant={assistant}
        main={isMain}
        siblings={siblings}
        onToggleSidebar={onToggleSidebar}
        onInterrupt={interrupt}
        last={faceLast}
        onSearch={openSearch}
        onManageReviews={externalReviewOn && canPublishReview ? manageReviews : undefined}
        onImportantTurns={timelineHighlightsOn && !embedded ? openImportant : undefined}
        onRewind={rewindListOn && !embedded ? openRewind : undefined}
        onActivity={isMain ? openActivity : undefined}
        topCenter={topCenter}
        view={switchable ? view : undefined}
        terminalUnavailable={view === "term" && !termKept}
        onView={switchable ? setView : undefined}
        onTerminal={openTerminal}
        viewDot={view === "term" && (interactions.length > 0 || state === "needs_you")}
        termDot={terminalWaits(session, interactions, outbox)}
        actions={headerActions}
        placement={conversationTasks}
        team={team}
        sides={sideControl}
        panel={chrome}
        hideTakeoverButtons={hasTakeoverController || takeoverPending}
        onTakeOver={hasTakeoverController && !footerTakeoverVisible && (claudeTakeover ?? session?.capabilities?.takeover)?.can_resume ? triggerTakeOver : undefined}
        onContinueTakeover={hasTakeoverController && (!claudeTakeover || session?.can_fork) ? triggerContinueTakeover : undefined}
        takeoverBusy={takeoverPending}
        foldLogToggle={foldLogToggle}
        runtimeSlot={(isMain || isNonMainAssistant) && !notFound ? setRuntimeSlot : undefined}
        swarmMid={!notFound ? mid : undefined}
        swarmSid={!notFound ? sid : undefined}
        swarmManager={session?.manager ?? assistantManager}
        swarmWorking={working}
      />}
      <ConversationFrame
        chromePlacements={chromePlacements} session={session} assistantInfo={assistantInfo}
        embedded={embedded} isMain={isMain} notFound={notFound}
        topics={isAssistant && !embedded && !notFound && {
          mid, sid, layout: topicsLayout, manager: session?.manager ?? assistantManager,
          persistentFallback: isMain || directionName !== undefined, onJumpToItem: jumpToTopicItem, onOpenTodo: openTask,
        }}
      >
        {workspaceCheckpointFork && !embedded && !notFound && session && !session.unlisted && (
          <Suspense fallback={null}>
            <CheckpointForkBar key={`${mid}/${sid}`} mid={mid} sid={sid} />
          </Suspense>
        )}
        {isMain && !embedded && <MainRuntimeSlot sid={sid} inline portal={runtimeSlot} />}
        {persistentStatus}
        {isAssistant && !embedded && <AssistantUpdateSlot mid={mid} manager={session?.manager ?? assistantManager} />}
        {embedded && !ownedByOuterSwarmHeader && !notFound && (
          <SwarmBoardSlot
            mid={mid}
            sid={sid}
            assistant={isAssistant}
            manager={session?.manager ?? assistantManager}
            session={session}
            working={working}
            variant="inline"
          />
        )}
      </ConversationFrame>
      {!embedded && banner}
      {showAutoClassifierBanner && session && autoClassifierFailure && (
        <Suspense fallback={null}>
          <AutoClassifierBanner
            session={session}
            canSwitch={modesOn}
            onDismiss={() => setDismissedClassifierId(autoClassifierFailure.id)}
          />
        </Suspense>
      )}
      {backPage && (cameFrom ? <Suspense fallback={null}><HandoffBack onDismiss={() => setCameFrom(null)} /></Suspense> : cameFrom === undefined ? <Suspense fallback={null}><InboxBack key={`${mid}/${sid}`} mid={mid} sid={sid} session={session} /></Suspense> : null)}
      {/* a known session keeps its chat: a failed background read is retried quietly (runtime-session.ts) */}
      {archivedHere ? <Suspense><ArchivedNotice session={archivedHere} /></Suspense> : notFound ? <Suspense fallback={null}><LazyNotFoundNotice assistant={Boolean(assistant)} inPanel={embedded || inPanel} retry={retryNotFound} /></Suspense> : noDetails && <SessionDetailNotice error={detail.error} retry={retryDetail} />}
      {closedTodo && (
        <Suspense><ClosedTaskNotice todo={closedTodo} writable={canCompose} /></Suspense>
      )}

      <div className="session-workspace flex min-h-0 min-w-0 flex-1 flex-col">
      <div data-chat-pane className="relative flex min-h-0 min-w-0 flex-1 flex-col">
      {escapePrompt && (
        <div role="status" className="pointer-events-none absolute inset-x-0 top-3 z-20 flex justify-center">
          <span className="rounded-full bg-ink px-3 py-1.5 text-meta text-surface shadow-card">{t("chat-chatview.escape_again")}</span>
        </div>
      )}
      <ChatStageContext.Provider value={stageHost}>
      {/* A list update can change terminal availability mid-keystroke. Toggling the wrapper
          with that capability would remount the entire transcript and focused composer. */}
      <ViewLayer bare={!inPage || Boolean(assistant)} on={view === "chat"} from="start">
      {/* the conversation, and beside it the column a module's stage may take (a live call's avatar, Side by side); over
          it the stage's cover, under which only the dock stays (styles.css [data-chat-call]) */}
      <div data-chat-call className="relative flex min-h-0 min-w-0 flex-1">
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
      {/* what a stopped agent said of its own work, above the transcript and not part of it (#3612) */}
      {closeoutShown && session && (
        <Suspense fallback={null}>
          <LazyCloseoutCard key={`${mid}/${sid}`} session={session} segment={closeoutSegment} expandFold={tr.expandFold} />
        </Suspense>
      )}
      {mountRewindEdit && (
        <Suspense fallback={null}>
          <RewindEditController
            key={draftKey}
            mid={mid}
            sid={sid}
            assistant={isAssistantChat}
            session={session}
            manager={session?.manager ?? mainCache?.manager}
            canRewind={canRewind}
            detached={detached}
            rewindLive={rewindLive}
            fine={fine}
            outgoing={outgoing}
            liveItems={earlier.liveItems}
            live={live}
            tailBranches={tr.tailBranches}
            feed={feed}
            intent={reIntent}
            onIntentConsumed={clearReIntent}
            onState={setReCtl}
            deliver={deliver}
            scroller={scroller}
            composerBox={composerBox}
            chat={actions}
          />
        </Suspense>
      )}
      {reCtl?.banner}
      {showItemsLoadError && (
        <ItemsLoadErrorNotice
          error={itemsLoadError}
          slow={!itemsLoadError && slowFeedLoad}
          hasCachedContent={tr.items.length > 0}
          kind={tr.pageErrorKind}
          retrying={Boolean(itemsLoadError) && itemsRetrying}
          autoRetryPending={Boolean(itemsLoadError && tr.autoRetryPending)}
          onRetry={retryItems}
          updating={Boolean(itemsLoadError) && itemsUpdating && (
            <Suspense fallback={null}>
              <ItemsUpdatingNotice mid={mid} retrying={itemsRetrying} onRetry={retryItems} />
            </Suspense>
          )}
        />
      )}
      {chromePlacements.showPinnedAnchorBar && !notFound && (
        <PinnedAnchorSlot
          mid={mid}
          sid={sid}
          scroller={scrollEl}
          onJumpToPin={jumpToPinnedMessage}
          onReturnToEnd={toEnd}
          onReturnToPosition={returnFromPin}
          sendEpoch={pinSendEpoch}
          extraActions={!inPanel && !embedded ? renderPinExtraActions : undefined}
        />
      )}
      {chromePlacements.showQuestionOutline && directionOutlineOn && isPersistentAssistant && !embedded && !inPanel && (
        <Suspense fallback={null}><PinnedOutline data-ui-placement={CONVERSATION_QUESTION_OUTLINE} conversation={sid} main={isMain} manager={session?.manager || assistantManager || activeManager} /></Suspense>
      )}
      <div ref={setStageEl} data-chat-stage className="shrink-0 empty:hidden" />
      <div className="relative min-h-0 flex-1">
        <ChatActionsContext.Provider value={chat}>
        <div ref={scrollRef} onScroll={onScroll} data-chat-scroll data-chat-draft-key={draftKey} data-chat-context-window={detached || undefined} className="relative h-full overflow-y-auto [overflow-anchor:none]">
          <div data-chat-content className="mx-auto flex w-full max-w-(--chat-stream-max) flex-col gap-3.5 px-5 pt-7 pb-10 sm:px-8">
            {sectionScope && <Suspense fallback={null}>
              <AutoFreshSegmentNotice mid={mid} sid={sid} manager={skillManager} scope={sectionScope} history={live.history}
                tailSeq={tr.items.at(-1)?.seq ?? 0} onSection={setAutoFreshSection}
                earlierCount={earlierSegmentCount}
                expanded={foldKey ? !collapsed : undefined}
                onToggleExpanded={() => {
                  if (collapsed && foldKey) setSessionFoldChoice({ key: foldKey, mode: "expanded" });
                  else collapse();
                }}
                onCollapse={collapse}
                showFloatingCollapse={showCollapseEarlierPill}
                stackedOverlay
                overlayHost={topOverlayEl} />
            </Suspense>}
            {session?.start_error && (session.start_error_code ? (
              // a refusal with a code (#1642): the hub's whole sentence in the user's language, its remedy last, under a title
              <div role="alert" data-testid="start-error-coded" className="rounded-control bg-inset px-3 py-2 text-[13px]">
                <div className="font-medium text-red">{t("chat-chatview.start_failed_title")}</div>
                <p className="mt-0.5 leading-relaxed text-ink-2 [overflow-wrap:anywhere]">{session.start_error}</p>
              </div>
            ) : <div role="alert" className="rounded-control bg-inset px-3 py-2 text-[13px] text-red">{t("chat-chatview.start_failed", { error: session.start_error })}</div>)}
            {session?.start_error_code === "shell_waiting" && <Suspense fallback={null}><ShellQuestion session={session} /></Suspense>}
            {starting && !tr.loading && !outgoing && <Loading label={t("chat-chatview.starting_agent")} />}
            {!detached && live.firstRead && !live.replacing && live.clearFloorSeq !== undefined && !live.beforeClear && !earlier.hasMore && (
              <div hidden={collapsed}>
                <Suspense fallback={null}>
                  <TranscriptWindowPager direction="before" loading={live.loadingEarlier} disabled={live.loading}
                    label={t("assistant-assistantchat.direction_show_earlier")}
                    onClick={() => void loadWithScrollAnchor(() => live.loadEarlier({ beforeClear: true, waitForRetry: true }))} />
                </Suspense>
              </div>
            )}
            {detached && earlier.hasMore && (
              <Suspense fallback={null}>
                <TranscriptWindowPager direction="before" loading={earlier.loadingEarlier} disabled={loadingLater}
                  onClick={() => void loadWithScrollAnchor(earlier.loadEarlier)} />
              </Suspense>
            )}
            {/* also over a chat whose first page came back empty (#2450): it reads as loaded and empty, not as still loading;
                not under a notice that the chat's details are missing */}
            {/* a Persona chat starts with its first day's line, which says the same: no second label over it */}
            {!foldKey && (live.clearFloorSeq === undefined || live.beforeClear || detached) &&
              !(tr.anchored === false && showItemsLoadError) &&
              ((!earlier.hasMore && !tr.loading && (tr.items.length > 0 || earlier.stretches.length > 0 || (!tr.error && !starting && !session?.start_error && !noDetails))) || opening) && !(assistant && (groupedAssistantLines[0]?.kind === "day" || opening)) && <div className="text-center text-[11.5px] text-ink-3">{session?.cwd && !assistant ? t("chat-chatview.started_in", { path: shortPath(session.cwd) }) : t("chat-chatview.chat_start")}</div>}
            {opening && !dayTaken.has(new Date().toLocaleDateString("sv")) && <DayLine date={startOfDay(Date.now())} />}
            {waitsFirst && !tr.items.length && (
              // a Codex opened with no first message (lib/codex-waiting.ts): it waits for one, from here or its terminal
              <p data-testid="codex-waiting" className="rounded-control bg-inset px-3 py-2 text-[13px] leading-relaxed text-ink-2">
                {t("chat-chatview.codex_waiting", { computer: machineName })}
              </p>
            )}
            {loadingChat && (
              <div role="status" aria-live="polite" data-testid="chat-loading-skeleton" className="flex flex-col gap-3 px-4 py-6">
                <div data-skeleton-row="" className="flex items-center gap-2">
                  <span aria-hidden data-connecting-dot="" className="busy-motion size-2 shrink-0 rounded-full bg-status-needs animate-pulse" />
                  <span aria-hidden className="busy-motion h-3 w-44 max-w-[60%] rounded-chip bg-field animate-pulse" />
                </div>
                <div data-skeleton-row="" className="flex items-center gap-2">
                  <span aria-hidden className="busy-motion h-3 w-64 max-w-full rounded-chip bg-field animate-pulse" />
                </div>
                <span className="sr-only">{starting ? t("chat-chatview.preparing") : t("chat-chatview.loading_chat")}</span>
              </div>
            )}
            {((renderUndelivered: (m: UndeliveredMessage) => ReactNode) => (
              <>
            <LiveClockContext.Provider value={countClock}>
            <LatestMessageTime.Provider value={latestTime}>
            {/* a first page that failed leaves the page blank under the notice: say what still works, Retry in reach (#28383) */}
            {showItemsLoadError && !tr.items.length && !loadingChat && !embedded && !viewingHistory && !displayItems.some((it) => !it.withdrawn) && shownPending.length === 0 && outbox.length === 0 && (
              <ItemsLoadErrorHint
                canCompose={canCompose}
                error={itemsLoadError}
                kind={tr.pageErrorKind}
                slow={!itemsLoadError && slowFeedLoad}
                retrying={Boolean(itemsLoadError) && itemsRetrying}
                onRetry={retryItems}
                updating={Boolean(itemsLoadError) && itemsUpdating && (
                  <Suspense fallback={null}>
                    <ItemsUpdatingNotice mid={mid} hint retrying={itemsRetrying} onRetry={retryItems} />
                  </Suspense>
                )}
              />
            )}
            {!showFreshSessionEmptyNotice && !tr.loading && !tr.error && !starting && !embedded && !viewingHistory && !reCtl?.tailRow && !displayItems.some((it) => !it.withdrawn) && !tr.streaming && shownPending.length === 0 && outbox.length === 0 && (!assistant || feed.length === 0) && (
              <LazyChatEmptyState
                assistant={assistant}
                personaName={persona.name}
                cwd={session?.cwd}
                canCompose={canCompose && !session?.bot /* the starters are about a repository, a bot may be anyone's (#50239) */}
                onPick={(prompt) => void sendDraft(draftKey, { type: "replace", text: prompt })}
              />
            )}
            {showQuietBackgroundHint && (
              <div className="flex flex-col items-center gap-2 px-6 py-16 text-center" data-testid="quiet-background-hint">
                <p className="max-w-[32rem] text-[13px] leading-relaxed text-ink-3">
                  {t("chat-chatview.quiet_background_only_hint")}
                </p>
                <button
                  type="button"
                  data-testid="quiet-background-hint-action"
                  className="text-[13px] font-medium text-ink-2 underline-offset-4 hover:underline"
                  onClick={openActivity}
                >
                  {t("chat-chatview.background_activity")}
                </button>
              </div>
            )}
            <ChatContext.Provider value={linesCtx}>
              <HandoffGroupStateContext.Provider value={handoffGroupState}>
              <CardConversation.Provider value={assistant ? sid : ""}>
              <CardReplyPlaces.Provider value={cardPlaces}>
              <CodeTerminal.Provider value={codeTerminal}>
              {earlier.host && <Suspense fallback={null}><EarlierStretches {...earlier.host} scroller={scrollEl} widthBucket={widthBucket} onRowSizeChange={onVirtualRowSize} holdRows={holdRows} /></Suspense>}
              <SessionAwaitingProvider mid={mid} sid={sid} steps={sessionSteps}>
                {(() => {
                  if (assistant) groupedAssistantLines.forEach((d) => {
                    if (d.kind === "chat") pushFailedRows(d.id, renderUndelivered);
                    if (d.kind === "background_group") {
                      for (const l of d.lines) pushFailedRows(l.id, renderUndelivered);
                      transcriptRows.push({
                        key: d.id,
                        kind: "background_group",
                        members: d.lines.length ? d.lines : undefined,
                        estimate: 72,
                        node: (
                          <Suspense fallback={rowLoading}>
                            <BackgroundFoldGroup id={d.id} lines={d.lines} entries={d.entries} feedByLine={activityFeedByLine} mid={mid} sid={sid}
                              expandFold={viewingHistory ? NO_EXPAND_FOLD : tr.expandFold}
                              expandBackgroundFold={viewingHistory ? undefined : live.expandBackgroundFold}
                              expandBackgroundInnerFold={viewingHistory ? undefined : live.expandBackgroundInnerFold}
                              backgroundFoldCache={viewingHistory ? undefined : live.backgroundFoldCache}
                              streamingFor={viewingHistory ? undefined : wordsFor}
                              streamingItemIdFor={viewingHistory ? undefined : streamingItemIdFor}
                              latestReplyId={!viewingHistory && latestReply && d.lines.some((l) => l.id === latestReplyLine?.id) ? latestReply.id : undefined}
                              dockTurnClock={(!viewingHistory && dockTurnClock) || undefined} liveLabel={(!viewingHistory && liveLabel) || undefined} />
                          </Suspense>
                        ),
                      });
                    } else if (d.kind === "handoff_run") {
                      transcriptRows.push({ key: d.id, kind: "handoff_run", estimate: 80, node: <HandoffFeedRun key={d.id} items={d.items} renderOther={renderSimplifiedFeedLine} /> });
                    } else if (d.kind === "inbox_forward_run") {
                      transcriptRows.push({ key: d.id, kind: "inbox_forward_run", estimate: 80, node: <InboxForwardFeedRun key={d.id} items={d.items} /> });
                    } else if (d.kind === "feed") {
                      transcriptRows.push({ key: d.id, kind: "feed", estimate: feedItemDrawn(d.item, assistantPlans, assistantLater) ? 64 : 0, node: <FeedLineView key={d.id} item={d.item} simplified /> });
                    } else if (d.kind === "quick") {
                      transcriptRows.push({ key: d.id, kind: "quick", estimate: 80, node: <QuickResultCard key={d.id} result={d.result} /> });
                    } else if (d.kind === "day") {
                      transcriptRows.push({ key: d.id, kind: "day", estimate: 24, node: <DayLine key={d.id} date={d.date} /> });
                    } else if (d.kind === "auto_section") {
                      transcriptRows.push({ key: d.id, kind: "auto_section", estimate: 48, node: d.divider });
                    } else if (d.kind === "chat" && d.line.id !== hiddenErrorId) {
                      pushLineRow(d.id, d.line, (
                        <ChatLineView
                          line={d.line}
                          mid={mid}
                          sid={sid}
                          streaming={viewingHistory ? undefined : wordsFor(d.line)}
                          streamingItemId={viewingHistory ? undefined : streamingItemIdFor(d.line)}
                          expandFold={viewingHistory ? NO_EXPAND_FOLD : tr.expandFold}
                          launcher={session?.launcher}
                          fix={d.line.id === tailErrorLine?.id ? turnFix : undefined}
                          turnErrorCode={d.line.id === tailErrorLine?.id ? session?.turn_error_code : undefined}
                          limit={d.line.kind === "apiError" && d.line.id === limitOn ? limitLine : undefined}
                          exhausted={d.line.kind === "apiError" && d.line.id === tailErrorLine?.id ? exhausted : undefined}
                          emptyExplained={d.line.id === lastLine?.id && emptyExplained || undefined}
                          assistant={assistant}
                          bare
                          latestReplyId={!viewingHistory && d.line.id === latestReplyLine?.id ? latestReply?.id : undefined}
                          busy={!viewingHistory && d.line.id === busySegment || undefined}
                          retryEmpty={emptyRetryFor(d.line)}
                          dockTurnClock={!viewingHistory && ("live" in d.line && d.line.live && dockTurnClock) || undefined}
                          liveLabel={!viewingHistory && ("live" in d.line && d.line.live && liveLabel) || undefined}
                          plan={!viewingHistory && d.line.id === planLine ? headPlan : undefined}
                          planSegs={!viewingHistory && d.line.id === planLine ? segs : undefined}
                        />
                      ));
                    }
                  });
                  else chatRows.forEach((row) => {
                    if (row.kind === "day") {
                      transcriptRows.push({ key: row.id, kind: "day", estimate: 24, node: <div data-day-divider={row.id}><DayLine date={row.date} /></div> });
                    } else if (row.kind === "mode") {
                      if (modes) transcriptRows.push({ key: row.id, kind: "mode", estimate: 40, node: <modes.kit.ModeChangeDivider change={row.change} session={session} /> });
                    } else {
                      pushFailedRows(row.line.id, renderUndelivered);
                      if (open?.line === row.line.id) {
                        transcriptRows.push({ key: row.line.id, kind: "recap", estimate: 72, node: <OpenRecapLine key={row.line.id} open={open} onClose={dismissRecap} /> });
                      } else if (row.line.id !== hiddenErrorId) {
                        pushLineRow(row.line.id, row.line, (
                          <ChatLineView
                            line={row.line}
                            // only a live line streams: the others keep their memo
                            mid={mid}
                            sid={sid}
                            streaming={viewingHistory ? undefined : wordsFor(row.line)}
                            streamingItemId={viewingHistory ? undefined : streamingItemIdFor(row.line)}
                            expandFold={viewingHistory ? NO_EXPAND_FOLD : tr.expandFold}
                            turnErrorCode={row.line.id === tailErrorLine?.id ? session?.turn_error_code : undefined}
                            limit={row.line.kind === "apiError" && row.line.id === limitOn ? limitLine : undefined}
                            exhausted={row.line.kind === "apiError" && row.line.id === tailErrorLine?.id ? exhausted : undefined}
                            emptyExplained={row.line.id === lastLine?.id && emptyExplained || undefined}
                            assistant={assistant}
                            bare
                            latestReplyId={!viewingHistory && row.line.id === latestReplyLine?.id ? latestReply?.id : undefined}
                            busy={!viewingHistory && row.line.id === busySegment || undefined}
                            retryEmpty={emptyRetryFor(row.line)}
                            dockTurnClock={!viewingHistory && ("live" in row.line && row.line.live && dockTurnClock) || undefined}
                            liveLabel={!viewingHistory && ("live" in row.line && row.line.live && liveLabel) || undefined}
                            plan={!viewingHistory && row.line.id === planLine ? headPlan : undefined}
                            planSegs={!viewingHistory && row.line.id === planLine ? segs : undefined}
                          />
                        ));
                      }
                    }
                  });
                  manualBoundaryRowIndexRef.current = manualBoundaryRowKey
                    ? transcriptRows.findIndex((row) => row.key === manualBoundaryRowKey)
                    : -1;
                  const flow = { scrollEl, preview, virtualRef, swap: rowSwap.current };
                  return transcriptRows.length >= VIRTUAL_TRANSCRIPT_MIN_ROWS ? (
                    <Suspense fallback={<ChatContext.Provider value={{ ...linesCtx, preparingWindow: true }}><TranscriptRowsFlow {...flow} rows={transcriptRows.slice(-VIRTUAL_TRANSCRIPT_MIN_ROWS)} /></ChatContext.Provider>}>
                      <VirtualTranscriptRows
                        rows={transcriptRows}
                        scroller={scrollEl}
                        swap={rowSwap.current}
                        controllerRef={virtualRef}
                        revealLineId={revealLineId}
                        getReading={() => readingAnchor.current?.session === sessionKey && !atEnd.current && !touchScrolling.current
                          ? readingAnchor.current : null}
                        onRowSizeChange={onVirtualRowSize}
                        holdRows={holdRows}
                        scrollToOffset={scrollVirtualTo}
                        anchors={{ reading: readingAnchor, semantic: semanticAnchor }}
                        measurements={preview}
                        onRowsCommitted={captureVirtualAnchor}
                      />
                    </Suspense>
                  ) : (
                    <TranscriptRowsFlow {...flow} rows={transcriptRows} />
                  );
                })()}
              </SessionAwaitingProvider>
              </CodeTerminal.Provider>
              </CardReplyPlaces.Provider>
              </CardConversation.Provider>
              </HandoffGroupStateContext.Provider>
            </ChatContext.Provider>
            </LatestMessageTime.Provider>
            </LiveClockContext.Provider>
            {showFreshSessionEmptyNotice && section?.renderEmptyNotice(section, Boolean(isDirectionLeader))}
            {/* what is on its way, and failed messages with nothing sent after them, in the order they were written */}
            {!detached && !viewingHistory && [...shownPending.map((p) => ({ at: p.at, el: (
              <div key={p.id} className="flex flex-col gap-3">
                <UserBubble msg={p.msg} mid={mid} sid={sid} pending={Boolean(p.posting)} sendState={p.posting ? "sending" : "sent"}
                  dimmed={Boolean((p.posting && !online) || p.waits)}
                  gutterState={p.waits ? "waiting" : p.posting ? (online ? "sending" : "waiting") : undefined} />
              </div>
            ) })), ...placed.rest.map((e) => ({ at: e.at, el: <OutboxBubbles key={`outbox:${e.id}`} mid={mid} sid={sid} entries={[e]} canRetry={!refusedNoRow} settledAt={outboxSettledAt} settledSeen={outboxSettledSeen} hasCurrentTerminal={hasCurrentTerminal} online={online} /> })),
              ...placedUndelivered.rest.map((m) => ({ at: isMeaningfulTime(m.at) ? Date.parse(m.at) : 0, el: renderUndelivered(m) }))]
              .sort((a, b) => a.at - b.at)
              .map((x) => x.el)}
              </>
            ))((m) => (
              <PageBoundary key={`undelivered:${m.id}`} page="undelivered">
                <Suspense fallback={<UserBubble msg={keptBubble(m)} mid={mid} sid={sid} sendState="failed" />}>
                  <UndeliveredBubble mid={mid} sid={sid} m={m} compacting={compacting} work={keptWork} />
                </Suspense>
              </PageBoundary>
            ))}
            {pendingReply && <Answer streaming={timelinePreview} mid={mid} sid={sid} />}
            {!detached && !viewingHistory && !loadingChat && !pendingReply && (hasFeedback || processing) && (
              <div className="flex items-center gap-2.5" data-message-feedback={sendFeedbackShown || (feedbackProcessing ? "processing" : "sending")}>
                {sendFeedbackShown === "unknown" ? (
                  <DeliveryStatusRow delivered={sendFeedbackDelivered} retrying={itemsRetrying} onRetry={retryItems} />
                ) : (
                  <TurnStatusCapsule
                    mode={turnMode}
                    phase={feedbackProcessing ? "processing" : "sending"}
                    tone="neutral"
                    label={waitingPending ? t("ultracode.send_waits") : feedbackProcessing ? t("chat-segmentview.processing") : starting ? t("chat-chatview.preparing") : online ? t("chat-segmentview.sending") : t("chat-chatview.waiting_for_hub")}
                  />
                )}
              </div>
            )}
            {reCtl?.tailRow}
            {detached ? hasLater && (
              <Suspense fallback={null}>
                <TranscriptWindowPager direction="after" loading={loadingLater} disabled={earlier.loadingEarlier} onClick={loadLater} />
              </Suspense>
            ) : <ChatTail {...slotPage} />}
          </div>
          <OverlayBoundary open onClose={() => {}} ownNotice><Suspense fallback={null}><CommentMarks scroller={scroller} scrollEl={scrollEl} jump={landRow} visitMessage={visitCommentMessage} onAddImages={commentImagePicker} /></Suspense></OverlayBoundary>
        </div>
        {/* NavRail uses the natural right gutter beside the centered transcript, where the user's own messages sit. */}
        {railOn && chromePlacements.showNavRail && (
          <OverlayBoundary open onClose={() => {}} ownNotice>
            <Suspense fallback={null}>
              <ChatNavRail mid={mid} sid={sid} lines={lines} items={earlier.liveItems} retained={detached ? live.items : undefined}
                history={live.history} replaceEpoch={live.replaceEpoch} includeBeforeClear={live.beforeClear} stretchStart={stretchStart} reload={recheckTranscript}
                scroller={scrollEl} onJump={railJump} questionsOn={questionsOn} loading={live.loading} historyLoading={tr.loading || earlier.loadingEarlier || loadingLater} busy={busySegment}
                retainedBusy={detached && working && !backgroundOnly} highlightsOn={timelineHighlightsOn}
                drawerOpen={importantOpen} onCloseDrawer={closeImportant} />
            </Suspense>
          </OverlayBoundary>
        )}
        </ChatActionsContext.Provider>
        {jumpText && !jumpInDock && !jumpByDecision && <JumpPill label={jumpText} onClick={toEnd} />}
        <div
          ref={setTopOverlayEl}
          data-chat-top-overlays
          className="pointer-events-none absolute inset-x-3 top-2 z-20 flex flex-col items-center gap-1.5"
        >
          {!detached && earlier.loadingEarlier && (
            <div data-loading-earlier className="pointer-events-none flex justify-center">
              <Loading label={t("chat-chatview.loading_earlier")} />
            </div>
          )}
          {picked && !search.open && <ReturnPill onClick={backToOrigin} />}
          {showNotLivePill && (
            <NotLivePill
              error={refreshFailed}
              reloading={Boolean(tr.reloading)}
              onReload={() => {
                if (tr.reloading) return;
                tr.reload();
                onRefresh?.();
              }}
              stacked
            />
          )}
          {returnPlace && !search.open && !picked && (
            <ReadingPositionPill onReturn={() => void restoreReadingPlace(returnPlace)} onDismiss={dismissReturnPlace} />
          )}
          {(live.cacheRefreshing || live.savedCopyAt !== undefined) && !viewingHistory && !embedded && (
            <div role="status" data-testid="chat-cache-updating"
              className="pointer-events-none rounded-full border border-line bg-surface px-3 py-1 text-label leading-none whitespace-nowrap text-ink-2 shadow-raised">
              {live.savedCopyAt !== undefined
                ? t("chat-chatview.saved_copy", { time: when(new Date(live.savedCopyAt).toISOString()) })
                : t("chat-chatview.updating")}
            </div>
          )}
        </div>
      </div>

      <div
        data-chat-dock
        // The dock stays in normal flow: the upper box shrinks and scrolls before the composer; neither draws over the chat.
        className="mx-auto flex min-h-0 max-h-(--dock-max) w-full max-w-(--chat-composer-max) flex-col gap-2 px-4 pb-4 sm:px-7 [@media(max-height:500px)]:pb-2"
        style={{ "--dock-max": dockMax } as React.CSSProperties}
        onInput={pendingRecap ? dismissRecap : undefined}
        onFocus={onDockFocus}
        onBlur={onDockBlur}
      >
        {/* everything over the composer: it shrinks and scrolls before the composer does (the composer grew, and its
            cards, task questions and notes stood taller than the dock, drawn up over the chat or pushing it to nothing);
            the box clips what is in it, so its children keep a little room for their shadows (p-1; -m-1 gives it back).
            Its bottom keeps 6 px (pb-1.5, -mb-1.5): the tray entries' row (Tasks.tsx), often last here, reaches 6 px out
            for its touch area, and any more than this box keeps is a scrollbar beside them (#31584) */}
        <div ref={dockAbove} data-chat-dock-above data-scroll-box hidden={Boolean(picker) || composerLockedByHistory} className="-m-1 -mb-1.5 flex min-h-0 shrink flex-col gap-2 overflow-x-hidden overflow-y-auto overscroll-contain p-1 pb-1.5 empty:hidden">
        {/* a phone on its side: the plan's pill, the run's status and the queue share one line. One wrapper either way
            (no box of its own otherwise), so the pill and a flyout pinned on it stay when the phone turns */}
        {(pills || running || (short && queue)) && (
          <div className={short ? "flex shrink-0 items-center gap-2" : "flex min-w-0 items-center gap-2"}>
            {pills && inBarRow && <div aria-hidden className="flex-1 min-w-0 @max-[680px]:hidden" style={{ flexBasis: 0 }} />}
            {pills && <div className={short ? "shrink-0" : "contents"}>{pills}</div>}
            {running && <div className={short ? "shrink-0" : "min-w-0 flex-1 empty:hidden"}>{running}</div>}
            {short && queue && <div className="min-w-0 flex-1">{queue}</div>}
          </div>
        )}
        {assistant && (
          <>
            <AssistantActionBar key={sid} conversation={sid} ownAsks={actionBarAsks} turnAsks={turnSplit.turn} taskDecisions={taskDecisions}
              focusDecision={commandReveal?.pending ? `${commandReveal.id}\0c${commandReveal.seq}` : routeCardKey}
              inCall={takeover} turnItems={turnSplit.turn.length ? tr.items : undefined} openDecisionSource={openDecisionSource} sourceOpen={decisionDrill !== null}
              decisionScroll={decisionScroll} jump={jumpByDecision ? inlineJump : undefined}
              replying={foregroundWorking || (streaming && foreground)} onDecisionCardShownChange={setAssistantDecisionCardShown} onTrayOpenChange={setTrayOpen}
              onCapsuleRowChange={setActionBarCapsuleRow} plain={plain} />
            {!takeover && <RouteChip conversation={sid} />}
            {/* items handed to this conversation that are still open ("Wrap up", #5932) are an entry in the capsule
                row above, not a second row of chips of their own (#24989) */}
          </>
        )}
        {!showDecision && pendingCards}
        {swapRow}
        {(directionClear.busy || sessionClearing) && <Loading label={t("assistant-assistantchat.direction_clear_working")} />}
        {directionClear.error && (
          <div
            key={directionClear.errorId}
            role="alert"
            className="flex min-h-9 items-center gap-2 rounded-[12px] bg-surface px-3 py-1.5 text-tree-row text-ink-2 shadow-card"
            style={{ animation: "fade-up 200ms ease-out both" }}
          >
            <Icon name="warning" size={13} stroke={2.2} className="shrink-0 text-red" />
            <span className="min-w-0 flex-1 break-words">{directionClear.error}</span>
            <IconButton icon="x" label={t("assistant-assistantchat.close")} onClick={directionClear.dismissError} size={24} iconSize={13} />
          </div>
        )}
        {decisionSummary}
        {showDecision && !noCardRoom && decisionTodo && (
          <Suspense fallback={null}>
            <TaskDecision key={`${decisionTodo.manager}/${decisionTodo.id}/${decisionTodo.ask?.asked_at}`} decision={decisionTodo} rowKey={`task:${decisionTodo.id}`} dock
              aside={assistant} onCollapse={() => setCollapsedDecision(decisionKeyHere)} />
          </Suspense>
        )}
        {!assistant && session?.model_fallback && <Suspense fallback={null}><ModelFallbackCard session={session} headless={false} /></Suspense>}
        {session && (assistant || session.compaction) && <CompactionStrip session={session} showAssistantNotices={Boolean(assistant)} />}
        {session?.context_restart_recommended && !archivedHere && (
          <Suspense fallback={null}>
            <ContextRestartNotice key={JSON.stringify([session.manager, mid, sid])} session={session} assistant={assistant} isMain={isMain} isDirectionLeader={isDirectionLeader} embedded={embedded} />
          </Suspense>
        )}
        {/* the failed bubble above has the one Retry; the card says what to set up first */}
        {failure ? <FailureCard failure={failure} onClose={() => setSendFailure(null)} onHelp={gate.help} onConfirm={gate.confirm} /> : <ReadinessCard gate={gate} />}
        <ChatOnlyNote gate={gate} />
        {gate.dialog}
        {session && botmuxNotes && (
          <Suspense fallback={null}>
            <BotmuxComposerNotes session={session} retry={failureNote ? () => {
              const chat = `${mid}/${sid}`;
              const reason = failureReason(session);
              setRetried({ chat, reason });
              void retryError().then((went) => {
                if (!went) setRetried((retry) => retry?.chat === chat && retry.reason === reason ? undefined : retry);
              });
            } : undefined} />
          </Suspense>
        )}
        {/* a resume turned ultracode off (#3428): one line with "Turn back on" */}
        {session && !assistant && lostShown(session, hubFeatures) && (
          <Suspense fallback={null}><UltracodeLostNote session={session} /></Suspense>
        )}
        {chatBar.bar("dock")}
        {/* the error the chat stopped on, right over the composer as cindy places it (#5313); keyed by the error, so a new
            one opens with its details folded */}
        {session?.turn_error_kind === "usage_limit" && (session.launcher === "agy" || session.launcher?.startsWith("agy@")) && bannerError ? (
          <Suspense fallback={null}>
            <AgyQuotaNotice key={`${mid}/${sid}/${errorKey(bannerError)}`} session={session} assistant={isAssistant}
              limit={bannerError.id === limitOn ? limitLine : undefined}
              canPick={!readOnlySession && !archivedHere && !session.guest && !session.unlisted} onDismiss={dismissBanner}
            />
          </Suspense>
        ) : bannerError ? (
          <ErrorBanner
            key={errorKey(bannerError)}
            line={bannerError}
            assistant={assistant}
            limit={bannerError.id === limitOn ? limitLine : undefined}
            launcher={session?.launcher}
            exhausted={exhausted}
            fix={turnFix}
            turnErrorCode={session?.turn_error_code}
            onRetry={turnFix?.resend || refusedBanner ? (canResendRefused ? () => void retryError(resendRefused) : undefined) : canRetry ? () => void retryError() : undefined}
            onEditLastMessage={onEditLastMessage}
            onCompactAndResend={canOfferCompactResend ? () => void compactAndResend() : undefined}
            compactingToResend={compactingToResend || (isAssistant && compacting)}
            refused={{ itemId: bannerError.item.id, items: live.items, open: openRewindAt }}
            onDismiss={dismissBanner}
            pausedUpdates={session?.assistant && session.updates_paused && !detached && !viewingHistory
              ? { session, canEdit: !readOnlySession && !archivedHere && !session.guest, offline: Boolean(offline) }
              : null}
          />
        ) : session?.assistant && session.updates_paused && !detached && !viewingHistory ? (
          <Suspense fallback={null}>
            <RefusalUpdatesPausedLine
              session={session}
              canEdit={!readOnlySession && !archivedHere && !session.guest}
              offline={Boolean(offline)}
            />
          </Suspense>
        ) : null}
        {/* a logical conversation's input that has not gone in (#17431), or a kept message waiting on running background
            tasks: never an idle chat that swallowed a message */}
        {!detached && !viewingHistory && keptUndelivered.some((m) => m.reason || (m.state === "waiting" && !m.computer && m.blocker === "background_tasks")) && (
          <PageBoundary page="undelivered">
            <Suspense fallback={null}><DeliveryBanner mid={mid} sid={sid} list={keptUndelivered} compacting={compacting} /></Suspense>
          </PageBoundary>
        )}
        {/* the goal it works toward, right over the composer as cindy's goal indicator (#5421) */}
        {chromePlacements.showGoalBar && session?.goal && (
          <Suspense fallback={null}>
            <GoalBar goal={session.goal} session={session} assistant={isAssistant} onSendGoalCommand={canManageGoal ? sendGoalMessage : undefined} />
          </Suspense>
        )}
        </div>
        {/* Host-protected Stop control for an active background round when the optional status bar is hidden or in WaitingView (#33413). */}
        {canStopBackgroundRound && (!chromePlacements.showRunningStatusBar || Boolean(wait)) && (
          <div data-background-stop-fallback className="flex shrink-0 items-center justify-end px-2">
            <StopButton stopping={stopping} onStop={interrupt} />
          </div>
        )}
        {composerAction.slot}
        {chatBar.bar("composer")}
        {/* picking messages to forward (#3838): the bar in the composer's place, which stays with its draft */}
        {picker && pickParts.Bar && <pickParts.Bar pick={picker} chat={forwardFrom} onEnd={endPick} />}
        {/* viewing an archived historical branch (#18238): read-only prompt bar, preserving any unsent composer draft */}
        {!picker && reCtl?.readOnlyComposer}
        {/* kept while a call or history view is on (its draft, attachments and quotes stay), the bar in its place */}
        <div ref={composerBox} className="shrink-0" hidden={takeover || Boolean(picker) || composerLockedByHistory}>
        {session && (session.pending_permission_mode || session.bypass_pending || session.pending_effort || session.pending_model ||
          (session.model_pick && composerLayout.visibility["core/composer.model"] !== "hidden") ||
          (leading && nativeCodexModes(session) && !listedModesOf(session) && composerLayout.visibility["core/composer.permission-mode"] !== "hidden")) &&
          <Suspense fallback={null}><SessionChangeStatus session={session} /></Suspense>}
        {(commandQueueHeld || docked.some((request) => request.tool_name === "command_input")) && canDirectSend && (
          <Suspense fallback={null}>
            <CommandWaitingNotice interactions={docked} mid={mid} sid={sid} queueHeld={commandQueueHeld} dock={dockAbove}
              focusId={commandReveal?.pending ? commandReveal.id : undefined} keyboard={keyboard} onFocused={commandRevealed}
              onAnswer={(id) => {
                composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT)?.blur();
                setCommandReveal((old) => ({ id, seq: (old?.seq ?? 0) + 1, pending: true }));
              }} />
          </Suspense>
        )}
        {session && (hasTakeoverController || takeoverPending) && (
          <Suspense fallback={null}>
            <CodexReadOnlyLine
              session={session}
              visible={footerTakeover}
              takeOverRequested={takeOverRequested}
              onTakeOverConsumed={consumeTakeOver}
              continueRequested={continueTakeoverRequested}
              onContinueConsumed={consumeContinueTakeover}
              onPendingChange={setTakeoverPending}
            />
          </Suspense>
        )}
        <ComposerLayout.Provider value={composerLayout}>
        <ComposerBottomActionSlot.Provider value={bottomActionSlot}>
        <ComposerStatus.Provider value={(entry) => statusProps && <Suspense fallback={null}><AgentStatusLine {...statusProps} entry={entry} /></Suspense>}>
        {readOnlySession ? (
          <div role="status" data-readonly-session-composer className="flex flex-wrap items-center gap-x-2 gap-y-1.5 rounded-card bg-inset px-3 py-2 text-xs text-ink-2">
            <span className="min-w-0 flex-1 break-words">{t("chat-chatview.readonly_session_notice")}</span>
          </div>
        ) : readOnlyContinue && session ? (
          <Suspense fallback={null}><ReadOnlyAgentLine session={session} /></Suspense>
        ) : childReadOnly && session ? (
          <div role="status" data-subagent-readonly-line className="flex flex-wrap items-center gap-x-2 gap-y-1.5 rounded-card bg-inset px-3 py-2 text-xs text-ink-2">
            <span className="min-w-0 flex-1 break-words">{sourceSubtitle(session) || session.read_only_reason || t("chat-chatview.view_only")}</span>
          </div>
        ) : !readOnlyTakeover && (
        <CollapsibleComposer
          draftKey={draftKey}
          placeholder={composerPlaceholder}
          isEmptyWelcome={tr.items.length === 0 && !tr.loading && !launching}
          needsImmediateInput={Boolean(waitsFirst || editingLast)}
          loadingDraft={editingLast}
          disabled={composerDisabled}
          top={short ? undefined : queue}
          hideTopWhenCollapsed={!hasQueue}
          collapsedAction={!isAssistantMode && foregroundWorking && canStopForeground
            ? <StopButton stopping={stopping} onStop={interrupt} /> : undefined}
          foldedPermission={foldPermission ? leading : undefined}
          foldedModel={foldModel ? trailing : undefined}
          modelSummary={!foldedSettings && session && !session.unlisted && composerLayout.visibility["core/composer.model"] !== "hidden" ? <CollapsedComposerModel session={session} isAssistantChat={isAssistantChat} /> : undefined}
        >
          {({ autoFocus, top, collapsed }) => (
            <Composer
              draftKey={draftKey}
              draftPreview={isAssistantChat && !session?.space}
              commentImagesRef={commentImagesRef}
              placeholder={composerPlaceholder}
              machineId={mid}
              agent={session?.agent}
              uploadDest={session?.space === "health" ? "health" : undefined}
              working={foregroundWorking}
              needsYou={state === "needs_you" && deliveryMode === "queue"}
              deliveryMode={deliveryMode}
              canSteer={canSteer}
              followUpMode={followUpMode}
              onSend={send}
              onSendNow={!followUpSafetyGuarded && !queueUnverified && unverifiedRestored.length === 0 && session && (session.capabilities?.queue_send_now ?? (assistant || (((session.agent === "claude" || session.agent === "agy" || session.agent === "codex")) && session.source_kind !== "runtime"))) ? sendQueueNow : undefined}
              disabled={composerDisabled}
              keepDraftFocus={holdDraftFocus && composerDisabled}
              footer={holdReadOnlyReason}
              expandedFooter={expandedHoldReadOnlyReason}
              onEditLastMessage={onEditLastMessage}
              loadingDraft={editingLast}
              // Persona's conversations too, the main one included (#1467): the node stops their turn like an agent's
              onStop={canStopForeground && !collapsed ? interrupt : undefined}
              stopping={stopping}
              commands={commands}
              suggestion={session?.suggestion}
              suggestionRisky={session?.suggestion_risky}
              suggestionHidden={cardWaits}
              mention={mention}
              autoFocus={autoFocus}
              carryDraft={Boolean(assistant)}
              onFocusChange={setTyping}
              blocked={composerBlocked}
              leading={collapsed && foldPermission ? null : leading}
              trailing={collapsed && foldModel ? null : trailing}
              planMode={planMode}
              action={composerAction.action}
              top={top}
            />
          )}
        </CollapsibleComposer>
        )}
        </ComposerStatus.Provider>
        {statusProps && (
          <Suspense fallback={null}>
            <AgentStatusLine key={draftKey} {...statusProps} leading={showComposerControls && leading} trailing={showComposerControls && trailing} hasAction={Boolean(showComposerControls && composerAction.action)} />
          </Suspense>
        )}
        </ComposerBottomActionSlot.Provider>
        </ComposerLayout.Provider>
        </div>
      </div>
      </div>
      <div data-chat-stage-side className="flex min-h-0 shrink-0 empty:hidden" />
      <div data-chat-stage-cover className="absolute inset-0 z-20 empty:hidden" />
      </div>
      </ViewLayer>
      </ChatStageContext.Provider>
      {switchable && (termKept || view === "term") && (
        <ViewLayer on={view === "term"} from="end" enter layerRef={termLayer}>
          {/* Files opens beside it (the Files panel, as on the "Terminal" page); the page's header is the panel's, so the panel keeps a toolbar of its own controls ("Single pane" / "Full view"…) */}
          <PageBoundary page={`term:${mid}/${sid}`}>
            <Suspense fallback={<div className="flex h-full items-center justify-center"><Loading /></div>}>
              {termKept ? <TerminalPanel mid={mid} sid={sid} onFiles={session?.cwd ? openFiles : undefined} onClose={() => setView("chat")} onUnsupported={() => setTerminalState({ refusedPane: session?.pane_id })} embedded /> : (
                <div role="status" data-terminal-unavailable className="flex h-full items-center justify-center p-4 text-center text-ink-2">
                  {unsupported ? t("chat-chatview.terminal_unsupported") : t("work-entry.terminal_unavailable")}
                </div>
              )}
            </Suspense>
          </PageBoundary>
        </ViewLayer>
      )}
      </div>
      {decisionDrill && (
        <DecisionSourceDialog key={decisionKey(decisionDrill)} open card={decisionDrill} onClose={() => setDecisionDrill(null)} />
      )}
      {session && showOverview && overviewSlot && createPortal(
        <PageBoundary page={`overview:${mid}/${sid}`}>
          <Suspense fallback={null}>
            <SessionOverview inPanel id={overviewId} session={session} machineName={machineName} items={tr.items} tasks={tasks}
              children={kids.rows} onJumpToCall={jump} focusSubagents={focusSubagents} />
          </Suspense>
        </PageBoundary>,
        overviewSlot,
      )}
      {session && overview && overviewMounted && (
        <PageBoundary page={`overview:${mid}/${sid}`}>
          {/* no stand-in while it loads: one taking room in the chat made it jump twice (it moves in once it is in) */}
          <Suspense fallback={null}>
            <SessionOverview open={overview.open} id={overviewId} session={session} machineName={machineName} items={tr.items} tasks={tasks}
              children={kids.rows} onJumpToCall={jump} focusSubagents={focusSubagents} hidden={overviewDetail} />
          </Suspense>
        </PageBoundary>
      )}
      </div>

      <BackgroundActivity open={activityOpen} onClose={() => { setActivityOpen(false); setActivityFocus(null); }} mid={mid} sid={sid} updatedAt={session?.updated_at} rev={session?.rev} live={lastLive && !outgoing} collaborationRoles={collaborationRoles} focusTarget={activityFocus} seedItems={detachBackground && activityOpen && activityFocus !== null && !detached ? live.items : undefined} seedHistory={detachBackground && activityOpen && activityFocus !== null && !detached ? live.history : undefined} seedHasMore={detachBackground && activityOpen && activityFocus !== null && !detached ? live.hasMore : undefined} />
      <ChatSearch
        open={search.open}
        query={search.query}
        onQuery={(query) => setSearch((x) => ({ ...x, query }))}
        items={earlier.liveItems}
        foldSession={searchFoldSession}
        rounds={rounds}
        hasMore={earlier.liveHasMore}
        onLoadEarlier={loadForSearch}
        onPick={goTo}
        onClose={closeSearch}
      />
      <Dialog
        open={Boolean(draftRefusal)}
        onClose={() => setDraftRefusal(null)}
        title={t("chat-chatview.draft_title")}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDraftRefusal(null)}>
              {t("chat-chatview.not_now")}
            </Button>
            {draftRefusal?.clearable !== undefined && (
              <Button
                tone="primary"
                onClick={() => {
                  const r = draftRefusal!;
                  setDraftRefusal(null);
                  if (!refusedNoRow) void retryOutbox(mid, sid, r.id, r.clearable); // under a new id: the refused one keeps its answer
                }}
              >
                {t("chat-chatview.clear_and_send")}
              </Button>
            )}
          </>
        }
      >
        <p className="text-[13px] leading-relaxed text-ink-2">{t(draftRefusal?.clearable === undefined ? "chat-chatview.draft_on_computer" : "chat-chatview.draft_detail")}</p>
        {draftRefusal?.draft && <pre className="mt-2.5 max-h-40 overflow-auto rounded-[8px] bg-inset px-2.5 py-2 font-mono text-[12px] whitespace-pre-wrap text-ink shadow-hairline">{draftRefusal.draft}</pre>}
      </Dialog>
      {externalReviewOn && reviewShare.open && (
        <ReviewShareDialog
          key={`${mid}/${sid}/${reviewShare.draft?.itemId ?? "list"}`}
          draft={reviewShare.draft}
          onClose={() => setReviewShare({ open: false })}
        />
      )}
    </div>
  );
  // a link tapped in the chat opens what it opens as the chat's manager, and markdown links carry originating session context.
  return (
    <LinkManager.Provider value={session?.manager}>
      <ReviewSourceContext.Provider value={reviewSource}>{page}
        {linkRoutingProjection.showChooseMachine && (
          <Suspense fallback={null}>
            <LinkRoutingPickerHost
              data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
              formFactor={phoneViewport ? "compact" : "regular"}
            />
          </Suspense>
        )}
      </ReviewSourceContext.Provider>
    </LinkManager.Provider>
  );
}

/** Over the chat's top edge when the page keeps getting its items by asking for them, not by push (lib/stale-page.ts). */
export function NotLivePill({ onReload, lower, error, reloading = false, stacked = false }: { onReload: () => void; /** The search's return pill is at the same edge: under it. */ lower?: boolean; error?: string; reloading?: boolean; stacked?: boolean }) {
  return (
    <div
      role="status"
      data-testid="chat-not-live"
      className={stacked ? "pointer-events-auto max-w-full" : (lower ? "absolute top-14 left-1/2 z-20 -translate-x-1/2" : "absolute top-3 left-1/2 z-20 -translate-x-1/2")}
      style={{ animation: "fade-up 150ms ease-out both" }}
    >
      <div className="flex h-8 items-center gap-2 rounded-full border border-line bg-surface px-3 text-label leading-none whitespace-nowrap text-ink-2 shadow-raised">
        <span title={error}>{t(error ? "chat-chatview.refresh_failed" : "chat-chatview.not_live")}</span>
        <button
          type="button"
          disabled={reloading}
          aria-busy={reloading || undefined}
          onClick={onReload}
          className="touch-hit inline-flex cursor-pointer items-center gap-1.5 font-medium text-accent-ink hover:underline disabled:cursor-wait disabled:opacity-60 disabled:no-underline"
        >
          {reloading ? t("chat-chatview.not_live_reloading") : t("chat-chatview.not_live_reload")}
        </button>
      </div>
    </div>
  );
}

function ReadingPositionPill({ onReturn, onDismiss }: { onReturn: () => void; onDismiss: () => void }) {
  return (
    <div className="pointer-events-none flex max-w-full justify-center">
      <div aria-live="polite" className="pointer-events-auto flex max-w-full items-center rounded-full border border-line bg-surface shadow-raised">
        <button
          type="button"
          onClick={onReturn}
          className="flex min-h-11 min-w-0 items-center gap-1.5 rounded-full px-3 py-1.5 text-left text-meta leading-snug font-medium text-ink-2 hover:bg-hover focus-visible:ring-2 focus-visible:ring-ink focus-visible:outline-none"
        >
          <Icon name="cornerUpLeft" size={14} className="shrink-0" />
          <span>{t("chat-chatview.return_to_reading_position")}</span>
        </button>
        <IconButton icon="x" label={t("chat-chatview.dismiss_reading_position")} onClick={onDismiss} className="min-h-11 min-w-11" />
      </div>
    </div>
  );
}

/** After going to a search hit: back to where the reader was when the search opened (Android ReturnChip). */
function ReturnPill({ onClick }: { onClick: () => void }) {
  return (
    <div className="pointer-events-auto max-w-full" style={{ animation: "fade-up 150ms ease-out both" }}>
      <button
        type="button"
        onClick={onClick}
        data-search-return
        className="touch-hit flex h-8 items-center gap-1.5 rounded-full border border-line bg-surface px-3 py-1.5 text-[12px] leading-none font-medium whitespace-nowrap text-ink-2 shadow-raised transition-colors duration-150 hover:bg-hover active:scale-[0.98]"
      >
        <Icon name="arrowLeft" size={14} className="shrink-0" />
        <span className="translate-y-[0.5px]">{t("chat-chatview.search_return")}</span>
      </button>
    </div>
  );
}

/** Away from the end: "New messages" / "Jump to bottom" over the chat's bottom edge (the reference client's JumpToBottomChip). */
function JumpPill({ label, onClick, inline }: { label: string; onClick: () => void; /** In a row (beside the plan's pill), not over the chat. */ inline?: boolean }) {
  return (
    <div aria-live="polite" className={inline ? "shrink-0" : "absolute bottom-3 left-1/2 z-10 -translate-x-1/2"} style={{ animation: "fade-up 150ms ease-out both" }}>
      <button
        type="button"
        onClick={onClick}
        aria-label={label}
        data-jump-pill
        // on the dock's row beside the plan's pill it lies flat as that pill does; over the chat it floats
        className={cx("touch-hit flex h-8 items-center gap-1.5 rounded-full border border-line bg-surface px-3 py-1.5 text-[12px] leading-none font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover active:scale-[0.98]", !inline && "shadow-raised")}
      >
        <Icon name="arrowDown" size={14} className="shrink-0" />
        <span className="translate-y-[0.5px]">{label}</span>
      </button>
    </div>
  );
}

/** Defers mounting the lazy ChatEmptyState to the next frame so it stays off the first-screen bundle and never suspends synchronous mounts. */
function LazyChatEmptyState(props: { assistant?: boolean; personaName: string; cwd?: string; canCompose?: boolean; onPick: (prompt: string) => void }) {
  const [ready, setReady] = useState(false);
  useEffect(() => {
    const id = requestAnimationFrame(() => setReady(true));
    return () => cancelAnimationFrame(id);
  }, []);
  if (!ready) return null;
  return <Suspense fallback={null}><ChatEmptyState {...props} /></Suspense>;
}

// memo: a chat renders again for each transcript item, and the header shows none of them
// One line, as cindy's session header (`SessionContentHeader`, #5421): left to right the pin mark, the /loop mark (cindy's
// schedule badge), the Agent's mark ("Agent runs on {computer}"), and the title (double-click renames it in place); at the
// right end the side panels' buttons (Background tasks, Team, Files), the terminal view, and ⋯. The state is said above the
// composer (the running status bar) and in the sidebar, the git branch in the composer footer, the model is the composer's
// pill, the permission mode the composer's picker; the rest is in ⋯ and Session info.
function useSpatialReady(enabled: boolean): boolean {
  const [spatialReady, setSpatialReady] = useState(
    () => enabled && typeof document !== "undefined" && document.documentElement.dataset.spatialReady === "true",
  );
  useEffect(() => {
    if (!enabled || typeof document === "undefined") {
      setSpatialReady(false);
      return;
    }
    const rootEl = document.documentElement;
    const sync = () => setSpatialReady(rootEl.dataset.spatialReady === "true");
    sync();
    if (typeof MutationObserver === "undefined") return;
    const observer = new MutationObserver(sync);
    observer.observe(rootEl, { attributes: true });
    return () => observer.disconnect();
  }, [enabled]);
  return spatialReady;
}

export const Header = memo(function Header({
  session,
  locateTarget,
  starting = false,
  interactions = [],
  overview,
  title: baseTitle,
  machineName,
  assistant,
  main,
  siblings,
  onToggleSidebar,
  onInterrupt,
  last,
  onSearch,
  onManageReviews,
  onImportantTurns,
  onRewind,
  onActivity,
  topCenter: navigation,
  view,
  onView,
  terminalUnavailable,
  onTerminal,
  viewDot,
  termDot,
  actions,
  placement,
  team: rawTeam,
  sides: rawSides,
  panel: chrome,
  direction = false,
  directionClear,
  freshAction,
  sessionClear,
  hideTakeoverButtons = false,
  onTakeOver,
  onContinueTakeover,
  takeoverBusy = false,
  foldLogToggle,
  runtimeSlot,
  swarmMid,
  swarmSid,
  swarmManager,
  swarmWorking,
}: {
  session?: Session;
  locateTarget?: SidebarLocateTarget | null;
  starting?: boolean;
  interactions?: Interaction[];
  /** background: an Assistant conversation's list of background tasks in the side panel, in the overview's place. */
  overview?: { id?: string; background?: boolean; open: boolean; toggle: () => void };
  title: string;
  machineName: string;
  assistant?: boolean;
  /** The assistant's main conversation: no "Rename". */
  main?: boolean;
  /** A leader conversation, its title its direction's name: no in-place rename of that title (it would rename the
   *  conversation's own title, which the header does not show); ⋯ Rename does that, as the sidebar row's does. */
  direction?: boolean;
  freshAction?: React.Ref<ReturnType<typeof useAssistantMenu>["newSegment"]>;
  directionClear?: { busy: boolean; clear: () => Promise<boolean> };
  sessionClear?: { busy: boolean; clear: () => Promise<boolean> };
  siblings: Session[];
  onToggleSidebar?: () => void;
  onInterrupt: () => void;
  /** The assistant's face: the last item's role and kind. */
  last?: Pick<Item, "role" | "kind">;
  /** "Search in chat" (ChatSearch.tsx). */
  onSearch?: () => void;
  /** Opens external snapshot review management list. */
  onManageReviews?: () => void;
  /** Opens the Important turns drawer when timeline_highlights Labs toggle is enabled (#18867). */
  onImportantTurns?: () => void;
  /** Opens the list of turns to rewind to (a Persona conversation that can be rewound). */
  onRewind?: () => void;
  /** Background supervision, with its full transcript and feed records. */
  onActivity?: () => void;
  topCenter?: React.ReactNode;
  /** On an agent's page with a terminal to show: the view in the middle, and how to change it (the terminal button). */
  view?: SessionView;
  terminalUnavailable?: boolean;
  onView?: (view: SessionView) => void;
  /** Shows the agent's terminal as its stopped line's Terminal does (in place, or its page's terminal view). */
  onTerminal?: () => void;
  /** The conversation has something that wants an answer while the terminal is shown. */
  viewDot?: boolean;
  /** The terminal waits on a dialog while the conversation is shown (lib/session-view.ts terminalWaits, #7343). */
  termDot?: boolean;
  /** The page's own buttons, at the end of the right side (ChatView `headerActions`). */
  actions?: HeaderContribution;
  placement?: ChatHeaderPlacement;
  /** A lead with workers (#5180): its Team panel's button, whether the panel is open, and whether a worker needs you. */
  team?: { open: boolean; needs: boolean; onToggle: () => void };
  /** A session with side sessions (#7944): how many, whether its Side sessions panel is open, whether one needs you. */
  sides?: { count: number; open: boolean; needs: boolean; onToggle: () => void };
  panel?: PanelChrome;
  /** True when the footer CodexReadOnlyLine owns the single TakeoverAction controller, avoiding duplicate top-bar buttons. */
  hideTakeoverButtons?: boolean;
  /** Starts "Take over" from the top-bar ⋯ menu when Terminal view hides the footer bar (avoids narrow-header clipping). */
  onTakeOver?: () => void;
  /** Starts "Continue in a new session" from the top-bar ⋯ menu via the shared TakeoverAction controller. */
  onContinueTakeover?: () => void;
  /** Disables top-bar ⋯ takeover items while a takeover request or confirmation dialog is active. */
  takeoverBusy?: boolean;
  /** Session-temporary full-log toggle for the ··· menu (only shown where default background folding applies). */
  foldLogToggle?: { fullLog: boolean; onToggle: () => void };
  /** Stable ref callback hosting the inline runtime status portal inside the title row (keeps Header memo intact). */
  runtimeSlot?: React.RefCallback<HTMLSpanElement>;
  /** Stable primitive inputs for the lazy Live Swarm Board header trigger (keeps Header memo stable). */
  swarmMid?: string;
  swarmSid?: string;
  swarmManager?: string;
  swarmWorking?: boolean;
}) {
  const preferTab = useHerdrTabName();
  const rpgIcons = useRpgRoleIcons();
  // With bottom tabs the title already names the page. Only reserve space for an actual switch.
  const topCenter = usePhoneNavMode() === "switch" ? navigation : undefined;
  const headerRpgRole: RpgRole | undefined = !rpgIcons
    ? undefined
    : assistant && main
      ? "wizard"
      : direction
        ? "wraith"
        : session && !assistant
          ? rpgIcons.sessionRpgRole(session)
          : undefined;
  const primaryTab = session && !assistant && !direction ? sessionDisplayTab(session, preferTab) : "";
  const bots = botHeader.useModule(Boolean(session?.bot && !assistant));
  const botRow = useAgentRows((rows) => bots?.botRowOf(rows, session));
  const title = (bots && session?.bot && bots.botChatTitle(session, primaryTab || baseTitle)) || primaryTab || baseTitle;
  // Auto Rename asked (#32843): "Renaming…" until the server's new name arrives, as the sidebar row says
  const naming = useAgentNaming(session?.machine_id, session?.session_id);
  const titleDetail = primaryTab && session ? sessionTitleDetail(session, preferTab) : "";
  const identity = useAssistantIdentity();
  const layout = useLayout();
  const narrow = useMedia(NARROW);
  const phone = useMedia(PHONE);
  const headerRef = useRef<HTMLElement>(null);
  const [logicalWidth, setLogicalWidth] = useState(0);
  useLayoutEffect(() => {
    const header = headerRef.current;
    if (!header) return;
    const measure = () => setLogicalWidth(header.offsetWidth);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(header, { box: "border-box" });
    return () => observer.disconnect();
  }, []);
  const publicPlacements = usePublicUIPlacements();
  const projectedPlacements = useMemo(() => publicPlacements &&
    projectConversationHeaderPlacements(publicPlacements.layout, publicPlacements.recommendation, publicPlacements.effective, resolvedRegionsOf(publicPlacements)), [publicPlacements]);
  // A rail and a phone drawer have no assistant head beside the page. Older hubs have a product head instead.
  const headBesidePage = !narrow && sidebarShown(layout) && !sidebarRail(layout) && identity !== null;
  const compactHeaderWidth = logicalWidth > 0 && logicalWidth < 640;
  const headerForm = phone ? "compact" : "regular";
  const projected = projectedPlacements?.[headerForm];
  // until the session is read its manager is not known, unless the page knows it
  const conversationPanel = useConversationPanel(
    !chrome && swarmSid && (session || swarmManager) && !session?.unlisted && session?.space !== "health"
      ? assistant ? { kind: "assistant", sid: swarmSid } : { kind: "agent", sid: swarmSid, mid: swarmMid }
      : null,
    swarmManager,
  );
  const fixed = projected?.fixed ?? bundledFixedHeader;
  const paneEyebrow = (fixed.controls.has("panel-lead") && chrome?.eyebrow) || (bots && session?.bot && !chrome?.title && <bots.BotEyebrow session={session} row={botRow} machineName={machineName} />);
  const pageActions = !chrome && actions?.type === ChatHeaderContribution && fixed.controls.has(actions.props.source) && actions;
  const menu = useMenu();
  // the ⋯ menu's Rename…, Rename space… and Delete… open dialogs from a chunk of their own: on its way once it opens (#10382)
  useEffect(() => {
    if (menu.anchor) preloadSessionDialogs();
  }, [menu.anchor]);
  const tabs = useMenu();
  const panel = usePanel();
  const panelHeader = useSidePanelHeader();
  const mutes = useStore((s) => s.mutes);
  const hubFeatures = useStore((s) => s.features);
  const features = session?.unlisted ? [] : hubFeatures;
  // archived (the Archived page listed it, or it was archived here): the menu offers Restore instead of archive / delete
  const storedArchived = useArchived(session?.machine_id ?? "", session?.session_id ?? "");
  const archived = session?.unlisted ? undefined : storedArchived;
  const [dialog, setDialog] = useState<"info" | "rename" | "space" | "delete" | "side" | "bot-chats" | null>(null);
  // the background supervisor is built in (#5082): not renamed here either, as in its row's menu
  const builtIn = useStore((s) => isBackgroundSupervisor(s.assistant, session?.session_id));
  const muted = Boolean(session && !assistant && isMuted(session, mutes));
  const pinned = useStore((s) => Boolean(session && !session.unlisted && isPinned(session, s.pins)));
  // Use the same on-demand notification action as the Agent row menu.
  const flipMute = () => session && import("../../../lib/agent-actions").then((m) => m.flipMute(session), (e) => toast(errorText(e), "error"));
  const [linkTodoOpen, setLinkTodoOpen] = useState(false);
  const [directionHandoffOpen, setDirectionHandoffOpen] = useState(false);
  const [sharingOpen, setSharingOpen] = useState(false);
  const assistantInfo = useStore((s) => s.assistant);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const groupPlacement = projected?.entries.find(entry => entry.id === CONVERSATION_GROUP);
  const groups = useHeaderConversationGroups(
    assistantInfo,
    assistant && !main && !builtIn && !archived && !session?.unlisted && !readOnlySession ? session : undefined,
    groupPlacement && groupPlacement.visibility !== "hidden" ? menu.anchor : null,
    menu.close,
  );
  // An offline hub cannot take a stop: the ⋯ Interrupt row hides with the composer's Stop, so a row kept from the last
  // working state never offers an action that would post to an unreachable hub (ChatView interrupt gates it again).
  const connOffline = useStore((s) => s.conn === "offline");
  const escapeMode = useEscapeMode();
  const allowed = (session ? sessionMenuActions(session) : []).filter((action) => !(connOffline && action === "stop"));
  // Live link loads with the click (lib/attach-live.ts), off the first screen
  const attach = () => session && import("../../../lib/attach-live").then((m) => m.attachLive(session));
  const manualRead = useManualRead();
  const unread = fixed.menu.has("mark-read") && Boolean(session && !session.unlisted && manualRead && activityOf(session) === "unread");
  const readNow = () => session && markRead(session.machine_id, session.session_id);
  // Resume in terminal (#5521): a stopped Agent comes back in a terminal on its computer. The same action as its stopped
  // line's Resume: the terminal shown as that line's Terminal shows it, then the Resume both share.
  const resumeOffer = useStore((s) => onTerminal ? terminalResume(session, s.machines.find((m) => m.id === session?.machine_id)) : "hidden");
  const flipPin = (target: Session) => import("../../../lib/agent-actions").then((m) => m.flipPin(target), (e) => toast(errorText(e), "error"));
  const resumeHere = () => {
    if (session && onTerminal) void import("../../../lib/agent-resume").then(({ resumeInTerminal }) => resumeInTerminal(session.machine_id, session.session_id, onTerminal));
  };
  // a task's or an Agent's side panel leaves the space's other agents out of ⋯
  const others = chrome || !fixed.menu.has("space-agents") ? [] : siblings.filter((s) => s.session_id !== session?.session_id);
  // Files and Git open in the side panel (docs/web/web.md "Side panel"). The Agent's terminal is
  // the page's other view, switched in place (view / onView)
  const ownPanel = session && panelBelongsToAgent(panel, session.machine_id, session.session_id);
  const here = (kind: Panel["kind"]) => Boolean(ownPanel && panel?.kind === kind);
  // the live screen of the computer the conversation runs on (a switched Persona chat's current one), in the side panel
  // beside it, as the phone opens it from a chat (the owner, 2026-12-04): where that Mac shares its screen
  const executionMid = executionMachineId(session);
  const screenOffered = useStore((s) => {
    const m = executionMid ? s.machines.find((x) => x.id === executionMid) : undefined;
    return Boolean(fixed.controls.has("screen") && m && showsScreen(m) && standaloneOn(SCREEN_PAGE, s));
  });
  const screenOpen = panel?.kind === "screen" && panel.mid === executionMid;
  const openScreen = () => {
    if (!executionMid) return;
    countUse("core/conversation.screen", false, headerForm);
    togglePanel({ kind: "screen", mid: executionMid });
  };
  const showTerminal = Boolean(view && onView);
  const isAgentMenu = Boolean(session && !session.assistant && !assistant && !main && chrome?.kind !== "task");
  // the background supervisor has no side chat (lib/side-chat.ts canAskOnTheSide)
  const bgSupervisor = useStore((s) => s.assistant?.background_supervisor);
  const mainId = useStore((s) => s.assistant?.main);
  const assistantPick = useMemo(() => ({ background_supervisor: bgSupervisor, main: mainId }), [bgSupervisor, mainId]);
  const showSpatialWindow = fixed.controls.has("open-spatial") && Boolean(isAgentMenu && session && isSpatialUi());
  const spatialReady = useSpatialReady(showSpatialWindow);
  const panelVisible = ownPanel && (!layout.maximized || narrow);
  const terminalVisible = showTerminal && view === "term";
  const backToChat = () => {
    if (terminalVisible) onView?.("chat");
    if (panelVisible) closePanel();
    if (overview?.open && !overview.background) overview.toggle();
  };
  const openSideTerminal = panelHeader.openTerminal;
  const openPanelTerminal = chrome && openSideTerminal && session && !showTerminal && !assistant && canShowTerminal(session)
    ? () => {
        countUse("core/conversation.terminal-switch", false, headerForm);
        openSideTerminal(session.machine_id, session.session_id);
      }
    : undefined;
  // Settings › Labs › "Right-hand workspace" (#30419): the side panel's own buttons fold into one Workspace button, in an
  // Agent chat Session overview's place (its first tab, D3), in a Persona chat Tasks'; Files, Screen and Terminal are its
  // tabs (⌘J and ⋯ still switch the middle). Main Chat and Directions resume their own worker instead of the
  // shortcut's last panel, which can belong to another conversation.
  const workspaceEnabled = useWorkspaceLab();
  const workspaceAgent = !chrome && Boolean(overview && !overview.background) && workspaceEnabled;
  const workspace = workspaceAgent || Boolean(!chrome && assistant && placement && workspaceEnabled);
  const toWorkspace = (first: () => void) => ({
    label: t("chat-chatview.workspace"),
    icon: "workspace" as const,
    pressed: Boolean(panel),
    checked: Boolean(panel),
    onSelect: () => { if ((assistant && (main || direction) && !panel) || !runShortcut("right-panel")) first(); },
  });
  const flipView = () => {
    if (!view) return;
    countUse("core/conversation.terminal-switch", false, headerForm);
    onView?.(otherView(view));
  };
  const assistantFiles = useStore((s) => {
    if (!assistant || !session || workspace || chrome || !executionMid) return;
    const sid = session.session_id;
    const leader = direction || assistantInfo?.leaders?.includes(sid);
    if (!main && !leader) return;
    const bound = leader && (session.workspace_cwd?.trim() || session.worktree?.trim() || session.repo_root?.trim());
    if (bound) return { mid: executionMid, sid, cwd: bound };

    const manager = session.manager || assistantInfo?.manager || defaultManager();
    const tasks = chatTasks(s.todos, sid, manager, defaultManager()).filter((todo) => !chatTodoClosed(todo));
    const workers = chatAgents(tasks, s.sessions);
    const followed = workspaceSubjectOf({ persona: true, mid: "", sid: main ? "" : sid });
    const worker = workers.find((a) => a.cwd && a.mid === followed?.mid && a.sid === followed.sid)
      ?? workers.find((a) => a.cwd);
    if (worker?.cwd) return { mid: worker.mid, sid: worker.sid, cwd: worker.cwd };

    const cwd = session.cwd?.trim() || assistantInfo?.cwd?.trim();
    if (cwd) return { mid: executionMid, sid, cwd };
  });
  const files = !assistant && session?.cwd
    ? { mid: session.machine_id, sid: session.session_id, cwd: session.cwd }
    : assistantFiles;
  const showFiles = Boolean(files);
  const filesSelected = assistant
    ? panel?.kind === "files" && !!files && directoryPanelKey(panel) === directoryPanelKey(files)
    : here("files");
  const openFiles = () => {
    if (!files) return;
    const target = { kind: "files" as const, ...files };
    if (assistant) openPanel(filesSelected ? null : target, { push: false });
    else togglePanel(target);
  };
  const openGit = () => session && togglePanel({ kind: "git", mid: session.machine_id, sid: session.session_id, cwd: session.current_cwd || session.current_worktree || session.cwd });
  // the session's dev server, from a browser on its computer (docs/web/preview.md); a hub without previews offers none
  const previews = useStore((s) => !assistant && hubHas(s.features, PREVIEW_FEATURE));
  const openPreview = () => session && togglePanel({ kind: "preview", mid: session.machine_id, sid: session.session_id, cwd: session.cwd });
  const openReview = () => session && togglePanel({ kind: "review", mid: session.machine_id, sid: session.session_id, cwd: session.cwd });
  const reviews = useStore((s) => hubHas(s.features, REVIEW_FEATURE));
  const [sessionReviewItems, setSessionReviewItems] = useState<MenuItem[]>([]);
  const [importantItems, setImportantItems] = useState<MenuItem[]>([]);
  // the comparison this Agent is a run of (#8916, kept in this browser): its module and words load after the first screen,
  // long before ⋯ opens; re-read with the header
  const [compareOf, setCompareOf] = useState<null | ((s: Session) => { id: string; label: string } | undefined)>(null);
  useEffect(() => {
    if (assistant) return;
    let live = true;
    void import("../../../lib/compare-runs").then((m) => { if (live) setCompareOf(() => m.compareMenu); }, () => {});
    return () => { live = false; };
  }, [assistant]);
  const [takeoverLabelsOf, setTakeoverLabelsOf] = useState<null | ((claude?: boolean) => { takeOver: string; continueNew: string })>(null);
  const hasTakeoverMenu = Boolean(onTakeOver || onContinueTakeover);
  useEffect(() => {
    if (!hasTakeoverMenu) return;
    let live = true;
    void import("../../chat/TakeoverAction").then((m) => { if (live) setTakeoverLabelsOf(() => m.takeoverMenuLabels); }, () => {});
    return () => { live = false; };
  }, [hasTakeoverMenu]);
  const takeoverLabels = hasTakeoverMenu && takeoverLabelsOf ? takeoverLabelsOf(Boolean(session?.capabilities?.claude_takeover)) : null;
  const compare = session && compareOf ? compareOf(session) : undefined;
  const othersNeed = others.some((s) => stateOf(s) === "needs_you");
  // the Agent's background work (#5421): the button shows while there is some, the loop mark while a /loop drives it
  const now = useNow(30_000, Boolean(session?.loop && !assistant));
  const running = session && overview ? backgroundCount(session) : 0;
  // a runtime's session renames where its node says it can (capabilities.rename, #6294), as Close goes by capabilities.close
  const canRename = Boolean(session && !main && !builtIn && sessionCanRename(session));
  const renamePrimaryTab = preferTab && Boolean(primaryTab);
  const canEditHeaderName = canRename && (renamePrimaryTab || sessionHasRenameTitle(session));
  const [editing, setEditing] = useState(false);
  const spaceRows: MenuItem[] = siblings
    .slice()
    .sort((a, b) => (a.slot_index ?? 0) - (b.slot_index ?? 0))
    .map((s) => ({
      key: s.session_id,
      label: `${tabLabel(s) || sessionTitle(s)} · ${sessionTitle(s)}`,
      state: activityOf(s),
      checked: s.session_id === session?.session_id,
      onSelect: () => navigate({ name: "session", mid: s.machine_id, sid: s.session_id }),
    }));
  const { items: assistantItems, dialogs: assistantDialogs, newSegment } = useAssistantMenu(assistant && !session?.unlisted ? session : undefined, undefined, direction);
  useImperativeHandle(freshAction, () => newSegment, [newSegment]);
  const assistantKnowledgeItem = assistantItems.find((item) => item.key === "kb");
  const assistantArchiveItem = assistantItems.find((item) => item.key === "archive");
  const assistantCompactItem = assistantItems.find((item) => item.key === "compact");
  const assistantClearItem = assistantItems.find((item) => item.key === "clear");
  const assistantNewMainItem = assistantItems.find((item) => item.key === "newmain");

  const feishu = externalLink(session);
  const linkedTodo = session?.todo ?? session?.completed_todo;
  const resolvedLocateTarget = !chrome
    ? (locateTarget !== undefined ? locateTarget : (!session?.unlisted && session ? sidebarLocateTarget({ mid: session.machine_id, sid: session.session_id, assistant, main }) : undefined))
    : undefined;
  const showNewChatButton = Boolean(assistant && !chrome && session?.space !== "health");
  const agentArchiveOffer = !assistant && session && !archived ? archiveOffers(session, features).archive : "no";
  const openExport = () => session && import("./ExportDialog").then(
    (m) => m.openExportDialog({ session, title, machineName, assistant: Boolean(assistant) }),
    (e: unknown) => toast(errorText(e), "error"),
  );
  const locateLabel = t("chat-chatview.locate_in_sidebar");
  const gitProjectedPinned = Boolean(
    projected?.entries.some(
      (entry) => entry.id === CONVERSATION_GIT && entry.visibility === "pinned",
    ),
  );
  const clearAction = assistantClearItem
    ? {
        label: assistantClearItem.label,
        icon: assistantClearItem.icon ?? ("retry" as const),
        disabled: assistantClearItem.disabled,
        onSelect: assistantClearItem.onSelect,
      }
    : directionClear
      ? {
          label: t("assistant-assistantchat.clear"),
          icon: "retry" as const,
          disabled: directionClear.busy,
          onSelect: () => { void directionClear.clear(); },
        }
      : sessionClear
        ? {
            label: t("assistant-assistantchat.clear"),
            icon: "retry" as const,
            disabled: sessionClear.busy,
            onSelect: () => { void sessionClear.clear(); },
          }
        : undefined;
  let offeredHeaderActions: ChatHeaderOfferedAction[] = [];
  if (placement) {
    const tasks = () => placement.onSelect(CONVERSATION_TASKS);
    offeredHeaderActions.push({
      id: CONVERSATION_TASKS,
      pressed: placement.checked,
      checked: placement.checked,
      onIntent: preloadSidePanel,
      onSelect: tasks,
      ...(workspace && assistant && toWorkspace(tasks)),
    });
  }
  if (resolvedLocateTarget) {
    offeredHeaderActions.push({
      id: CONVERSATION_LOCATE_IN_SIDEBAR,
      label: locateLabel,
      title: null,
      testId: "chat-locate-in-sidebar",
      className: "focus-visible:bg-hover focus-visible:text-ink",
      tooltip: { text: locateLabel, testId: "chat-locate-in-sidebar-tip" },
      onSelect: () => locateInSidebar(resolvedLocateTarget),
    });
  }
  if (overview) {
    const showingSubagent = panelVisible && panel?.kind === "subagent";
    offeredHeaderActions.push({
      id: CONVERSATION_SESSION_OVERVIEW,
      overviewTrigger: true,
      ...(overview.background && { label: t("sidepanel.background"), icon: "activity" as const, transient: true, onIntent: preloadSidePanel }),
      active: showingSubagent,
      pressed: overview.open,
      checked: overview.open,
      ariaDescription: running > 0 ? t("chat-chatview.background_running", { count: running }) : undefined,
      ariaControls: overview.open ? overview.id : undefined,
      badgeCount: running > 0 && !overview.open ? running : undefined,
      onSelect: () => {
        if (showingSubagent) closePanel();
        if (!showingSubagent || !overview.open) overview.toggle();
      },
      // with the running count it had, and the terminal's dot while the terminal waits on a dialog
      ...(workspaceAgent && session && {
        ...toWorkspace(() => openPanel({ kind: "overview", mid: session.machine_id, sid: session.session_id })),
        attentionDot: termDot ? { terminalWaits: true } : undefined,
      }),
    });
  }
  if (showFiles && !workspaceAgent) {
    offeredHeaderActions.push({
      id: CONVERSATION_FILES,
      menuKey: "files",
      active: filesSelected || here("git"),
      checked: filesSelected,
      onSelect: openFiles,
    });
  }
  if (showNewChatButton) {
    offeredHeaderActions.push({
      id: CONVERSATION_NEW_CHAT,
      onSelect: () => navigate({ name: "persona-new" }),
    });
  }
  if (session) {
    offeredHeaderActions.push({
      id: CONVERSATION_SHARE,
      menuKey: "share",
      label: t("chat-chatview.share_button"),
      menuLabel: t("chat-chatview.share"),
      title: t("chat-chatview.share"),
      menuIcon: "link",
      active: sharingOpen,
      onSelect: () => setSharingOpen(true),
    });
  }
  if (session && onSearch) {
    offeredHeaderActions.push({
      id: CONVERSATION_FIND,
      menuKey: "search",
      onSelect: onSearch,
    });
  }
  if (assistantKnowledgeItem) {
    offeredHeaderActions.push({
      id: CONVERSATION_KNOWLEDGE,
      menuKey: "kb",
      label: assistantKnowledgeItem.label,
      onSelect: assistantKnowledgeItem.onSelect,
    });
  }
  if (session && canAskOnTheSide(session, features, assistantPick)) {
    offeredHeaderActions.push({
      id: CONVERSATION_ASK_ON_SIDE,
      menuKey: "side-chat",
      onSelect: () => { void openSideQuestion(session); },
    });
  }
  if (onRewind) {
    offeredHeaderActions.push({
      id: CONVERSATION_REWIND_LIST,
      onSelect: () => onRewind(),
    });
  }
  if (canRename) {
    offeredHeaderActions.push({
      id: CONVERSATION_RENAME,
      menuKey: "rename",
      onSelect: () => setDialog("rename"),
    });
  }
  if (session && !main && !builtIn && canAutoRename(session, features)) {
    offeredHeaderActions.push({
      id: CONVERSATION_AUTO_RENAME,
      menuKey: "auto-rename",
      disabled: naming,
      onSelect: () => startAutoRename(session),
    });
  }
  if (session) {
    offeredHeaderActions.push({
      id: CONVERSATION_EXPORT,
      menuKey: "export",
      onSelect: openExport,
    });
  }
  if (assistantArchiveItem) {
    offeredHeaderActions.push({
      id: CONVERSATION_ARCHIVE,
      menuKey: "archive",
      label: assistantArchiveItem.label,
      onSelect: assistantArchiveItem.onSelect,
    });
  } else if (session && agentArchiveOffer !== "no") {
    offeredHeaderActions.push({
      id: CONVERSATION_ARCHIVE,
      menuKey: "archive",
      disabled: agentArchiveOffer === "busy",
      onSelect: () => { if (agentArchiveOffer !== "busy") void import("../../../lib/agent-archives").then((m) => m.archiveAgent(session, false, m.appArchiveDeps)); },
    });
  }
  if (showTerminal && (phone || workspaceAgent) && !(isAgentMenu && !chrome && terminalVisible)) {
    offeredHeaderActions.push({
      id: CONVERSATION_TERMINAL,
      menuKey: "terminal",
      label: t("lib-terminals.terminal"),
      icon: "terminal",
      checked: view === "term",
      attentionDot: (view === "term" ? viewDot : termDot)
        ? { title: t("chat-chatview.terminal_waits_you"), terminalWaits: view === "chat" }
        : undefined,
      onSelect: flipView,
    });
  } else if (openPanelTerminal && phone) {
    offeredHeaderActions.push({
      id: CONVERSATION_TERMINAL,
      menuKey: "terminal",
      label: t("lib-terminals.terminal"),
      icon: "terminal",
      attentionDot: termDot ? { title: t("chat-chatview.terminal_waits_you"), terminalWaits: true } : undefined,
      onSelect: openPanelTerminal,
    });
  }
  if (assistantCompactItem) {
    offeredHeaderActions.push({
      id: CONVERSATION_COMPACT,
      menuKey: "compact",
      label: assistantCompactItem.label,
      icon: assistantCompactItem.icon ?? "layers",
      disabled: assistantCompactItem.disabled,
      onSelect: assistantCompactItem.onSelect,
    });
  }
  if (newSegment) {
    offeredHeaderActions.push({
      id: CONVERSATION_NEW_SEGMENT,
      menuKey: "new-segment",
      disabled: newSegment.disabled,
      onSelect: newSegment.open,
    });
  }
  if (clearAction) {
    offeredHeaderActions.push({
      id: CONVERSATION_CLEAR,
      menuKey: "clear",
      label: clearAction.label,
      icon: clearAction.icon,
      disabled: clearAction.disabled,
      onSelect: clearAction.onSelect,
    });
  }
  if (assistantNewMainItem) {
    offeredHeaderActions.push({
      id: CONVERSATION_NEW_MAIN,
      menuKey: "newmain",
      label: assistantNewMainItem.label,
      disabled: assistantNewMainItem.disabled,
      onSelect: assistantNewMainItem.onSelect,
    });
  }
  if (groups.available) {
    offeredHeaderActions.push({
      id: CONVERSATION_GROUP,
      buttonRef: groups.buttonRef,
      children: groups.children ?? [],
      active: groups.pinned,
      disabled: !!menu.anchor && !groups.children,
      onSelect: () => menu.openAt(groups.pinned ? null : groups.buttonRef.current),
    });
  }
  const isAssistantLeader = session && assistantInfo?.leaders?.includes(session.session_id);
  const canPinAssistant = session && assistant && !archived && canPinConversation(session, {
    assistant: assistantInfo, main, leader: isAssistantLeader, builtIn, readOnly: readOnlySession,
  });
  // A menu callback can outlive its header, including while the write module loads.
  const pinTarget = useRef<Session | undefined>(undefined);
  useLayoutEffect(() => {
    pinTarget.current = canPinAssistant ? session : undefined;
    return () => { pinTarget.current = undefined; };
  }, [canPinAssistant, session]);
  if (session && (!assistant || canPinAssistant)) {
    const wasPinned = assistant ? isConversationPinned(assistantInfo, session.session_id) : pinned;
    const manager = assistantInfo?.manager || shownManager();
    const current = () => {
      const { machine_id: mid, session_id: sid } = session;
      const target = pinTarget.current;
      if (target?.machine_id !== mid || target.session_id !== sid || target.manager !== session.manager) return false;
      const state = getState();
      const live = getSession(mid, sid);
      return live && manager === shownManager() && state.assistant?.manager === assistantInfo?.manager
        && (!live.manager || live.manager === manager) && !archivedNow(mid, sid)
        && canPinConversation(live, { assistant: state.assistant, main, builtIn, readOnly: state.readOnlySession });
    };
    offeredHeaderActions.push({
      id: CONVERSATION_PIN,
      menuKey: "pin",
      label: wasPinned ? t("chat-chatview.unpin") : t("chat-chatview.pin"),
      icon: "pin",
      pressed: wasPinned,
      onSelect: async () => {
        if (!assistant) return flipPin(session);
        if (!current()) return;
        try {
          const { setConversationPinned } = await import("../../../lib/assistant-conversation-pin-actions");
          if (!current()) return;
          await setConversationPinned(session, !wasPinned);
        } catch (e) {
          toast(t("conversation-menu.pin_failed", { error: errorText(e) }), "error");
        }
        void refreshAssistant().catch(() => {});
      },
    });
  }
  if (session && !assistant) {
    offeredHeaderActions.push({
      id: CONVERSATION_MUTE,
      menuKey: "mute",
      label: muted ? t("chat-chatview.unmute") : t("chat-chatview.mute"),
      icon: muted ? "bell" : "bellOff",
      pressed: muted,
      onSelect: () => { void flipMute(); },
    });
    if (showFiles && (phone || gitProjectedPinned)) {
      offeredHeaderActions.push({
        id: CONVERSATION_GIT,
        menuKey: "git",
        label: "Git",
        icon: "git",
        active: here("git"),
        checked: here("git"),
        onSelect: openGit,
      });
    }
    if (showFiles && reviews) {
      offeredHeaderActions.push({
        id: CONVERSATION_REVIEW_CHANGES,
        menuKey: "review",
        label: t("chat-chatview.review_changes"),
        icon: "pullRequest",
        active: here("review"),
        checked: here("review"),
        onSelect: openReview,
      });
    }
  }
  if (session) {
    offeredHeaderActions.push({
      id: CONVERSATION_COPY_SESSION_ID,
      menuKey: "sid",
      label: t("chat-chatview.copy_session_id"),
      icon: "copy",
      onSelect: () => { void copyText(copyableSessionId(session)); },
    });
  }
  if (session && !archived && offerSessionDelete(session, features)) {
    offeredHeaderActions.push({
      id: CONVERSATION_DELETE,
      menuKey: "delete",
      label: t("chat-chatview.delete_chat"),
      icon: "trash",
      danger: true,
      onSelect: () => setDialog("delete"),
    });
  }
  if (session && onActivity) {
    offeredHeaderActions.push({
      id: CONVERSATION_BACKGROUND_ACTIVITY,
      menuKey: "background-activity",
      onSelect: () => { void BackgroundActivity.preload().then(onActivity, onActivity); },
    });
  }
  if (session && assistant && !main && !builtIn && (direction || isAssistantLeader)) {
    offeredHeaderActions.push({
      id: CONVERSATION_MOVE_DIRECTION,
      menuKey: "move-to-direction",
      label: t("external-sources.direction_details"),
      icon: "target",
      onSelect: () => navigate({ name: "todos", direction: session.session_id, ...(session.manager ? { manager: session.manager } : {}) }),
    });
  }
  if (session && assistant && !archived && canHandoffDirection(session, { assistant: assistantInfo, main, leader: direction, builtIn, readOnly: readOnlySession })) {
    offeredHeaderActions.push({
      id: CONVERSATION_DIRECTION_HANDOFF,
      disabled: session.status === "working" || session.compaction?.state === "running",
      onSelect: () => setDirectionHandoffOpen(true),
    });
  }
  const widthControl = chatWidthControl.useModule(!phone && !compactHeaderWidth && Boolean(projectedPlacements?.regular.entries.some(
    (entry) => entry.id === CONVERSATION_CHAT_WIDTH && entry.visibility !== "hidden",
  )));
  const chatWidth = useSyncExternalStore(subscribeLook, () => widthControl?.chatWidth(), () => undefined);
  if (conversationPanel) {
    offeredHeaderActions.push({
      id: CONVERSATION_EXTENSION_PANELS,
      label: conversationPanel.title,
      icon: conversationPanel.glyph,
      pressed: conversationPanel.shown,
      checked: conversationPanel.shown,
      onIntent: conversationPanel.preload,
      onSelect: conversationPanel.toggle,
    });
  }
  if (widthControl && chatWidth) {
    offeredHeaderActions.push({ id: CONVERSATION_CHAT_WIDTH, ...widthControl.chatWidthAction(chatWidth) });
  }
  const botChats = bots?.botChatsAction(botRow);
  if (botChats) offeredHeaderActions.push({ id: CONVERSATION_BOT_CHATS, ...botChats, onSelect: () => setDialog("bot-chats") });
  if (session?.unlisted) {
    offeredHeaderActions = offeredHeaderActions.filter((a) => a.id !== CONVERSATION_SHARE && a.id !== CONVERSATION_PIN && a.id !== CONVERSATION_MUTE);
  }
  const { toolbar, overflow, overflowIds } = resolveConversationHeaderPlacements(
    logicalWidth,
    offeredHeaderActions,
    projectedPlacements,
    headerForm,
  );
  for (const a of toolbar) {
    if (a.key !== CONVERSATION_GROUP) a.onSelect = withUse(a.key, a.onSelect, false, headerForm);
  }
  const team = rawTeam && { ...rawTeam, onToggle: withUse("core/conversation.team", rawTeam.onToggle, false, headerForm) };
  const sides = rawSides && { ...rawSides, onToggle: withUse("core/conversation.side-sessions", rawSides.onToggle, false, headerForm) };
  const openAgentSpatial = withUse("core/conversation.open-spatial", launchAgentSpatial, false, headerForm);
  const toolbarHasTerminal = toolbar.some((action) => action.key === CONVERSATION_TERMINAL);
  const terminalVariant = terminalUnavailable ? "icon-label" : projected?.entries.find(
    (entry) => entry.id === CONVERSATION_TERMINAL,
  )?.variant;
  const overflowMenuItems: MenuItem[] = overflow.flatMap((action) => {
    // Agent sessions keep their rich archive row (busy detail + hairline) inside chatArchiveItems when placed in More.
    if (action.key === CONVERSATION_ARCHIVE && !assistant && session) return [];
    // Session delete keeps its danger row inside chatArchiveItems when placed in More.
    if (action.key === CONVERSATION_DELETE && session) return [];
    return [{
      key: action.menuKey ?? action.key,
      label: action.menuLabel ?? action.label,
      icon: action.menuIcon ?? action.icon,
      checked: action.checked,
      disabled: action.disabled,
      danger: action.danger,
      detail: action.detail,
      confirm: action.confirm,
      confirmDetail: action.confirmDetail,
      inline: action.inline,
      children: action.children,
      onSelect: action.onSelect,
    }];
  });

  const menuLayout = agentMenuLayout.useModule(Boolean(session && menu.anchor));
  const archiveMenuItems = session && menuLayout
    ? menuLayout.chatArchiveItems(session, features, archived, () => setDialog("delete"))
        .filter(({ key }) => key === "archive" ? overflowIds.has(CONVERSATION_ARCHIVE)
          : key === "delete" ? overflowIds.has(CONVERSATION_DELETE) : fixed.menu.has(key))
    : [];
  const own: MenuItem[] = session
    ? [
        ...(isAgentMenu && !chrome && (panelVisible || terminalVisible || overview?.open)
          ? [{ key: "back-to-chat", label: t("agentmenus.back_to_chat"), icon: "chat" as const, onSelect: backToChat }]
          : []),
        ...(isAgentMenu && canMarkAgentSeen(session, muted)
          // the user's own (#7356): it reads the agent with Manual mark as read on too, as the row's Mark as seen does
          ? [{ key: "seen", label: t("agentmenus.mark_seen"), icon: "check" as const, onSelect: () => markRead(session.machine_id, session.session_id) }]
          : []),
        // the space's other agents (#5421: in ⋯ at every width, as cindy's header has no such button)
        ...(others.length > 0 ? [spaceAgentsItem(others, () => tabs.openAt(menu.anchor))] : []),
        // not twice: an agent's ⋯ has its Mark as seen above, which is the same action
        ...(unread && !(isAgentMenu && canMarkAgentSeen(session, muted)) ? [{ key: "mark-read", label: t("mark-read.action"), icon: "check" as const, onSelect: readNow }] : []),
        ...assistantItems.filter((item) => fixed.menu.has(item.key)),
        ...(onManageReviews ? [{ key: "review-shares", label: t("review-sharing.manage_action"), icon: "external" as const, onSelect: onManageReviews }] : []),
        ...(linkedTodo
          ? [
              {
                key: "todo-detail",
                label: t(session.todo ? "chat-chatview.todo_label" : "chat-chatview.todo_completed_label", { title: linkedTodo.title }),
                icon: "todo" as const,
                onSelect: () => navigate(`/todos?id=${encodeURIComponent(linkedTodo.id)}`),
              },
              ...(session.todo ? [
              {
                key: "unlink-todo",
                label: t("chat-chatview.unlink_todo"),
                icon: "x" as const,
                onSelect: async () => {
                  try {
                    await unlinkAgentFromTodo(linkedTodo.id, session.machine_id, session.session_id);
                    await refreshTodos();
                    await refresh();
                    toast(t("chat-chatview.todo_unlinked"), "ok");
                  } catch (e) {
                    toast(t("chat-chatview.unlink_failed", { error: errorText(e) }), "error");
                  }
                },
              },
              {
                key: "relink-todo",
                label: t("chat-chatview.relink_todo"),
                icon: "todo" as const,
                onSelect: () => setLinkTodoOpen(true),
              },
              ] : []),
            ]
          : !assistant
            ? [
                {
                  key: "link-todo",
                  label: t("chat-chatview.link_todo"),
                  icon: "todo" as const,
                  onSelect: () => setLinkTodoOpen(true),
                },
              ]
            : []),
        ...(allowed.includes("attach") ? [{ key: "attach", label: t("chat-chatview.attach"), icon: "link" as const, onSelect: () => void attach() }] : []),
        // Panel entries already visible as right-toolbar buttons on desktop stay in ⋯ only on phone viewports.
        ...(sides && phone ? [{ key: "sides", label: t("chat-chatview.side_sessions_count", { count: sides.count }), icon: "sideSessions" as const, checked: sides.open, onSelect: sides.onToggle }] : []),
        ...(resumeOffer !== "hidden"
          ? [{ key: "resume-terminal", label: t("chat-chatview.resume_in_terminal"), icon: "play" as const, disabled: resumeOffer === "no_engine", detail: resumeOffer === "no_engine" ? t("chat-chatview.resume_no_engine", { computer: machineName }) : undefined, onSelect: resumeHere }]
          : []),
        ...(onTakeOver && takeoverLabels
          ? [{ key: "takeover", label: takeoverLabels.takeOver, icon: "terminal" as const, disabled: takeoverBusy, onSelect: onTakeOver }]
          : []),
        ...(onContinueTakeover && takeoverLabels
          ? [{ key: "takeover-continue", label: takeoverLabels.continueNew, icon: "compose" as const, disabled: takeoverBusy, onSelect: onContinueTakeover }]
          : []),
        ...overflowMenuItems,
        ...sessionReviewItems,
        // a run of a comparison (#8916): back to its runs' page
        ...(compare ? [{ key: "compare", label: compare.label, icon: "branch" as const, onSelect: () => navigate({ name: "compare", id: compare.id }) }] : []),
        ...(showFiles && previews ? [{ key: "preview", label: t("chat-chatview.preview"), icon: "web" as const, checked: here("preview"), onSelect: openPreview }] : []),
        ...(allowed.includes("stop") ? [{ key: "stop", label: t("chat-chatview.interrupt"), icon: "stop" as const, hint: escapeHint(escapeMode), onSelect: onInterrupt }] : []),
        ...(feishu ? [{ key: "feishu", label: t("chat-chatview.open_in_lark"), icon: "external" as const, onSelect: () => openLink(feishu) }] : []),
        ...importantItems,
        { key: "info", label: t("chat-chatview.session_info"), icon: "info", onSelect: () => setDialog("info") },
        // an Orca native chat's space is its Orca worktree, renamed there like a terminal's (#17053)
        ...(!assistant && session.space_id && !homeSession(session) && (!session.source_kind || orcaChatRenamesSpace(session)) ? [{ key: "space", label: t("chat-chatview.rename_space"), icon: "folder" as const, onSelect: () => setDialog("space") }] : []),
        ...(session.cwd ? [{ key: "cwd", label: t("chat-chatview.copy_folder"), icon: "folder" as const, onSelect: () => copyText(session.cwd) }] : []),
        ...(allowed.includes("resume") ? [{ key: "resume", label: t("chat-chatview.copy_resume_command"), icon: "terminal" as const, onSelect: () => copyText(resumeCommand(session)) }] : []),
      ]
    : overflowMenuItems;
  // Preserve source order. Only the resolver can supply movable rows, even when another caller reuses their keys.
  const menuItems = [
    ...own.filter((item) => item.key === "stop" || item.key === "back-to-chat" ||
      fixed.menu.has(item.key) || overflowMenuItems.includes(item)),
    ...archiveMenuItems,
  ].filter((item) => !session?.unlisted || !/^(?:(?:un|re)?link-todo|space|seen|mark-read|restore|session-review(?:-with)?)$/.test(item.key));
  const panelItems = (chrome?.items ?? []).filter((item) => isPanelMenuItem(item) && fixed.menu.has(item.key));
  // The menu opens once its archive actions and layout arrive. Persona follows the phone's order and sections.
  const laidOut = isAgentMenu || Boolean(assistant && session);
  // a task panel's Agent lists every item in the same sections, the panel's commands among them (the user, 2026-12-11)
  const taskAgentMenu = Boolean(session && !session.assistant && !assistant && !main && chrome?.kind === "task");
  const mainContextMenuOn = useStore((s) => Boolean(
    assistant && main && (s.assistant?.main_context_menu ?? channelChoice(s.assistant, "main_context_menu"))
    && (!session?.manager || !s.assistant?.manager || s.assistant.manager === session.manager),
  ));
  const formerScope = `${session?.manager ?? ""}\0${session?.session_id ?? ""}`;
  const [formerMainMenu, setFormerMainMenu] = useState<FormerMainMenuState>({ scope: "", items: [], loading: false });
  const priorMainItems = formerMainMenu.scope === formerScope ? formerMainMenu.items : [];
  const priorMainsLoading = formerMainMenu.scope === formerScope && formerMainMenu.loading;
  const sessionItems = !menuLayout
    ? menuItems
    : isAgentMenu
      ? menuLayout.groupAgentMenu(menuItems)
      : laidOut
        ? menuLayout.groupAssistantMenu(
            menuItems,
            mainContextMenuOn
              ? { priorMains: priorMainItems, priorMainsLoading }
              : undefined,
          )
        : menuItems;
  let items = menuLayout && taskAgentMenu
    ? menuLayout.listAgentMenu(menuItems, panelItems)
    : panelItems.length && sessionItems.length
      ? [...panelItems, { ...sessionItems[0], divider: true }, ...sessionItems.slice(1)]
      : [...panelItems, ...sessionItems];
  // #35466: the retired top LeaderTimelineBar's Full-log escape hatch survives as this session-only
  // ··· row. It keeps the stable `leader-view-full` key and `leaderView.expand` target of the base
  // menu action, so the governance entry ratchet sees the same action moving off the bar; its state
  // source is now the unified default-fold session override (never persisted, reset per session).
  const leaderView = foldLogToggle
    ? { expanded: foldLogToggle.fullLog, expand: foldLogToggle.onToggle }
    : undefined;
  const leaderLabels = foldLogToggle
    ? { fullLog: foldLogToggle.fullLog ? t("chat-chatview.restore_default_fold") : t("chat-chatview.expand_full_log") }
    : undefined;
  if (leaderView && leaderLabels) {
    if (items.length) items[0] = { ...items[0], divider: true };
    items.unshift({
      key: "leader-view-full",
      label: leaderLabels.fullLog,
      icon: leaderView.expanded ? "list-filter" : "list",
      checkbox: true,
      checked: leaderView.expanded,
      onSelect: leaderView.expand,
    });
  }
  const showMore = items.length > 0 || Boolean(foldLogToggle);
  if (groups.pinned) items = groups.children ?? [];
  const overflowKeyToId = new Map(overflow.map((a) => [a.menuKey ?? a.key, a.key]));
  const wrapHeaderMenu = (list: MenuItem[]): MenuItem[] => list.map((item) => {
    if (groups.pinned) return wrapUseItem(CONVERSATION_GROUP, item, false, headerForm);
    const id = overflowKeyToId.get(item.key)
      ?? (item.key === "archive" ? CONVERSATION_ARCHIVE : item.key === "delete" ? CONVERSATION_DELETE : headerOverflowPlacementIDForKey(item.key));
    if (id) return wrapUseItem(id, item, true, headerForm);
    if (Array.isArray(item.children)) {
      const next = { ...item };
      next.children = wrapHeaderMenu(item.children);
      return next;
    }
    return item;
  });
  const showTakeoverButton = Boolean(
    fixed.controls.has("takeover-button") && !assistant && !hideTakeoverButtons && session && !session.unlisted &&
      (session.agent === "codex" || session.source_kind === "codex_history" || session.source_kind === "codex_app_server"),
  );
  const showTeam = team && fixed.controls.has("team");
  const showSides = sides && fixed.menu.has("sides");
  // The view switch is independent of the phone's Terminal menu row.
  const showSwitch = !toolbarHasTerminal && (terminalVisible || fixed.controls.has("terminal-switch"));
  const hasToolbar = Boolean(
    unread || toolbar.length > 0 || showTeam || showSides || (screenOffered && !workspace) ||
    (showSwitch && ((showTerminal && !workspaceAgent) || openPanelTerminal)) || pageActions || showTakeoverButton || showSpatialWindow,
  );
  const assistantMachine = useStore((s) => (assistant ? s.assistant?.machine_id : undefined));
  const switchedMachine = Boolean(assistant && session && isSwitchedMachine(session, assistantMachine) && machineName);
  const switchedMachineOffline = useStore((s) => Boolean(switchedMachine && session && s.machines.find((m) => m.id === executionMachineId(session))?.online === false));
  const titleClass = "min-w-0 text-card-title font-semibold text-ink";
  const sideLabel = sides ? [t("chat-chatview.side_sessions_count", { count: sides.count }), sides.needs ? t("chat-chatview.side_sessions_needs_you") : ""].filter(Boolean).join(" · ") : "";

  return (
    <>
      {menu.anchor && session && !assistant && (fixed.menu.has("session-review") || fixed.menu.has("session-review-with")) && hubHas(features, SESSION_REVIEW_FEATURE) && (
        <Suspense fallback={null}>
          <SessionReviewMenuItem onItem={setSessionReviewItems} session={session} busy={starting} ix={interactions} />
        </Suspense>
      )}
      {menu.anchor && onImportantTurns && fixed.menu.has("important-turns") && (
        <Suspense fallback={null}>
          <TimelineHighlightsMenuItem onItem={setImportantItems} onOpen={onImportantTurns} />
        </Suspense>
      )}
      {menu.anchor && mainContextMenuOn && (
        <Suspense fallback={null}>
          <FormerMainMenuLoader manager={session?.manager} currentMainId={session?.session_id} scope={formerScope} onChange={setFormerMainMenu} />
        </Suspense>
      )}
      <header ref={headerRef} data-chat-header className={cx(
        "@container relative z-20 flex h-14 shrink-0 items-center gap-2 border-b border-line bg-page/85 px-3 backdrop-blur-md sm:px-4",
        spatialReady && showSpatialWindow && "h-auto min-h-16 py-1",
        Boolean(topCenter) && "max-sm:h-auto max-sm:flex-wrap max-sm:gap-y-3 max-sm:py-3",
      )}>
      <div className={headerSlot(Boolean(topCenter), "start")}>
        {onToggleSidebar && <ChatSidebarButton session={session} counted={!topCenter} onClick={onToggleSidebar} />}
        {chrome && panelHeader.backButton}
        {fixed.controls.has("panel-lead") && chrome?.lead}
      </div>
      {bots && botRow && <bots.BotFace row={botRow} machineName={machineName} />}
      <EyebrowStack eyebrow={paneEyebrow}>
      <div data-chat-title-row className={cx("flex min-w-0", !paneEyebrow && "flex-1", "items-center gap-0.5")}>
        {pinned && !assistant && <span role="img" aria-label={t("chat-chatview.pinned")} title={t("chat-chatview.pinned")} className="mr-1 flex shrink-0 text-ink-3"><Icon name="pin" size={13} /></span>}
        {session?.loop && !assistant && <LoopMark session={session} now={now} onOpen={() => openBackgroundPanel(session.machine_id, session.session_id)} />}
        {session && !assistant && !botRow && <AgentDeviceMark session={session} machineName={machineName} />}
        {rpgIcons && headerRpgRole ? (
          <span data-chat-role-icon={headerRpgRole} className="mr-1.5 flex shrink-0">
            <rpgIcons.RpgRoleIcon role={headerRpgRole} size={26} />
          </span>
        ) : (
          assistant && !headBesidePage && <span data-chat-face className="mr-1.5 flex shrink-0"><AssistantFace session={session} last={last} /></span>
        )}
        {editing && session ? (
          <TitleEditor session={session} title={session.bot?.untitled ? "" : primaryTab ? session.title || baseTitle : title} onDone={() => setEditing(false)} />
        ) : (
          <h1
            onDoubleClick={canEditHeaderName && !chrome?.title && !direction ? () => renamePrimaryTab ? setDialog("rename") : setEditing(true) : undefined}
            title={chrome?.title ? [chrome.title, chrome.sub].filter(Boolean).join(" · ") : [title, titleDetail].filter(Boolean).join("\n")}
            data-chat-title
            className={cx(titleClass, "cursor-default truncate select-none")}
          >
            {chrome?.title || (naming ? t("chat-chatview.auto_renaming") : title)}
          </h1>
        )}
        {!editing && groups.group && (
          <span data-chat-title-group title={groups.group.tag} style={tagGroupCapsuleStyle(groups.group.color)}
            className="ml-1 max-w-36 shrink-0 truncate rounded-chip px-2 py-0.5 text-meta font-medium text-ink @max-sm:max-w-20">
            <span className="sr-only">{t("chat-chatview.tag_group")} </span>{groups.group.tag}
          </span>
        )}
        {!editing && fixed.controls.has("panel-beside") && chrome?.beside}
        {!editing && switchedMachine && session && (
          <span
            data-assistant-execution-machine={session.execution_machine_id}
            title={t(switchedMachineOffline ? "chat-chatview.running_on_computer_offline" : "chat-chatview.running_on_computer", { computer: machineName })}
            aria-label={t(switchedMachineOffline ? "chat-chatview.running_on_computer_offline" : "chat-chatview.running_on_computer", { computer: machineName })}
            className={cx(
              "ml-1.5 inline-flex min-w-0 max-w-44 shrink items-center gap-1 rounded-full bg-field px-2 py-0.5 text-label font-medium text-ink-2 @max-[460px]:max-w-20",
              switchedMachineOffline && "opacity-75",
            )}
          >
            <Icon name="machine" size={11} stroke={2} className="shrink-0 text-ink-3" />
            <span className="truncate">{machineName}</span>
          </span>
        )}
        {!editing && runtimeSlot && <span ref={runtimeSlot} className="contents" />}
        {!editing && session && !assistant && <BackgroundStallHint session={session} className="ml-1.5 max-w-56 shrink rounded-full px-1.5 py-0.5 text-label @max-[800px]:hidden" />}
      </div>
      </EyebrowStack>
      {topCenter && <div className="flex min-w-0 flex-1 justify-center max-sm:order-last max-sm:basis-full lg:hidden">{topCenter}</div>}
      <div className={headerSlot(Boolean(topCenter), "end")}>
      {/* Manual mark as read (#7356): opening it left it Unread; this is how it stops being */}
      {unread && (
        <Button tone="quiet" size="sm" icon="check" onClick={readNow} aria-label={t("mark-read.action")} testId="chat-mark-read">
          <span className="max-sm:sr-only">{t("mark-read.action")}</span>
        </Button>
      )}
      <ChatHeaderActions actions={toolbar} />
      {swarmSid && (
        <SwarmBoardSlot
          mid={swarmMid ?? ""}
          sid={swarmSid}
          assistant={Boolean(assistant || session?.assistant)}
          manager={swarmManager}
          session={session}
          working={swarmWorking}
          variant="header"
        />
      )}
      {showTeam && (
        <span className="relative flex shrink-0">
          <IconButton icon="users" label={team.needs && !team.open ? t("chat-chatview.team_needs_you") : t("chat-chatview.team")} onClick={team.onToggle} active={team.open} />
          {team.needs && !team.open && <span aria-hidden className="pointer-events-none absolute top-0.5 right-0.5 size-2 rounded-full bg-status-needs shadow-[0_0_0_2px_var(--page)]" />}
        </span>
      )}
      {showSides && (
        // its side sessions (#7944): the mark and how many, on one line; the attention dot while one needs you
        <span className="relative flex shrink-0">
          <button
            type="button"
            aria-label={sideLabel}
            title={sideLabel}
            aria-expanded={sides.open}
            data-side-sessions={sides.count}
            onClick={sides.onToggle}
            className={cx(
              "touch-hit flex h-7 shrink-0 items-center gap-1 rounded-[8px] px-1.5 text-label leading-none font-medium whitespace-nowrap tabular-nums transition-[background-color,color,transform] duration-150 active:scale-[0.94]",
              sides.open ? "bg-hover text-ink" : "text-ink-3 hover:bg-hover hover:text-ink",
            )}
          >
            <Icon name="sideSessions" size={15} />
            <span>{sides.count}</span>
          </button>
          {sides.needs && <span aria-hidden data-side-sessions-needs className="pointer-events-none absolute top-0.5 right-0.5 size-2 rounded-full bg-status-needs shadow-[0_0_0_2px_var(--page)]" />}
        </span>
      )}
      {/* at every width, a press away (the owner, 2026-12-04): on a phone too, beside the ⋯ rather than in it */}
      {screenOffered && !workspace && <IconButton icon="monitor" label={t("chat-chatview.screen")} onClick={openScreen} active={screenOpen} />}
      {/* the terminal: one button to the other view at every width (cindy's terminal is one of its right sidebar's tabs) */}
      {view && onView && showSwitch && !workspaceAgent && (terminalVariant === "icon-label" ? (
        <ChatHeaderActions action={{
          key: CONVERSATION_TERMINAL,
          icon: view === "chat" ? "terminal" : "chat",
          label: terminalUnavailable ? t("agentmenus.back_to_chat") : t(view === "chat" ? "lib-terminals.terminal" : "chat-chatview.chat"),
          variant: "icon-label",
          attentionDot: (view === "term" ? viewDot : termDot) ? { title: t("chat-chatview.terminal_waits_you"), terminalWaits: view === "chat" } : undefined,
          onSelect: flipView,
        }} />
      ) : (
        <span className="relative flex shrink-0" title={(view === "term" ? viewDot : termDot) ? t("chat-chatview.terminal_waits_you") : undefined}>
          <IconButton icon={view === "chat" ? "terminal" : "chat"} label={t(view === "chat" ? "lib-terminals.terminal" : "chat-chatview.chat")} onClick={flipView} />
          {(view === "term" ? viewDot : termDot) && <span aria-hidden data-terminal-waits={view === "chat" || undefined} className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-status-needs" />}
        </span>
      ))}
      {openPanelTerminal && showSwitch && (terminalVariant === "icon-label" ? (
        <ChatHeaderActions action={{
          key: CONVERSATION_TERMINAL,
          icon: "terminal",
          label: t("lib-terminals.terminal"),
          variant: "icon-label",
          attentionDot: termDot ? { title: t("chat-chatview.terminal_waits_you"), terminalWaits: true } : undefined,
          onSelect: openPanelTerminal,
        }} />
      ) : (
        <span className="relative flex shrink-0" title={termDot ? t("chat-chatview.terminal_waits_you") : undefined}>
          <IconButton icon="terminal" label={t("lib-terminals.terminal")} onClick={openPanelTerminal} />
          {termDot && <span aria-hidden data-terminal-waits className="pointer-events-none absolute top-0.5 right-0.5 size-1.5 rounded-full bg-status-needs" />}
        </span>
      ))}
      {pageActions}
      {showTakeoverButton && session &&
        <Suspense fallback={null}><TakeoverAction key={`${session.machine_id}:${session.session_id}`} session={session} /></Suspense>}
      {showSpatialWindow && session && (
        <IconButton
          icon="external"
          label={t("agentmenus.open_spatial_window")}
          size={spatialReady ? 60 : undefined}
          iconSize={spatialReady ? 20 : undefined}
          className={spatialReady ? "sp-spatial-action" : undefined}
          onClick={() => void openAgentSpatial(session.machine_id, session.session_id)}
        />
      )}
      {showMore && hasToolbar && (
        <span aria-hidden data-header-divider className="mx-0.5 h-3.5 w-px shrink-0 bg-line" />
      )}
      {showMore && (
        <span className="relative flex shrink-0" title={othersNeed ? t("chat-chatview.more_actions_needs_you") : undefined}>
          <IconButton icon="more" label={t("chat-chatview.more_actions")} aria-haspopup="menu" onClick={menu.open} active={Boolean(menu.anchor) && !groups.pinned} className="text-ink-3" />
          {othersNeed && <span aria-hidden className="pointer-events-none absolute top-0.5 right-0.5 size-2 rounded-full bg-status-needs shadow-[0_0_0_2px_var(--page)]" />}
        </span>
      )}
      {fixed.controls.has("panel-open-page") && chrome?.openPage}
      {chrome && panelHeader.expandButton}
      {chrome && panelHeader.closeButton}
      </div>
      {menu.anchor && (menuLayout || !session) && <Menu anchor={menu.anchor} onClose={menu.close} align="right" items={wrapHeaderMenu(items)} />}
      {tabs.anchor && (
        <Menu
          anchor={tabs.anchor}
          onClose={tabs.close}
          align="right"
          width={360}
          header={session?.space_name ? t("chat-chatview.space_header", { name: spaceLabel(session) ?? session.space_name }) : undefined}
          headerAsWritten
          items={spaceRows}
        />
      )}
      {groups.editor && <ConversationGroupDialog source={groups.editor} conversations={groups.conversations} onClose={groups.closeEditor} />}
      {session && <SessionInfoDialog open={dialog === "info"} onClose={() => setDialog(null)} session={session} machineName={machineName} />}
      {session && <RenameDialog open={dialog === "rename"} onClose={() => setDialog(null)} session={session} />}
      {session && <RenameSpaceDialog open={dialog === "space"} onClose={() => setDialog(null)} session={session} />}
      {session && <DeleteSessionDialog open={dialog === "delete"} onClose={() => setDialog(null)} session={session} machineName={machineName} />}
      {session && botRow && <BotChatsDialog open={dialog === "bot-chats"} row={botRow} sid={session.session_id} onClose={() => setDialog(null)} />}
      {session && <SideChatDialog open={dialog === "side"} onClose={() => setDialog(null)} session={session} />}
      <LinkTodoDialog open={linkTodoOpen} session={session} onClose={() => setLinkTodoOpen(false)} />
      <DirectionHandoffDialog open={directionHandoffOpen} session={session} onClose={() => setDirectionHandoffOpen(false)} />
      {/* the link is titled as this header names the chat, not with a placeholder ("New chat", a folder's name) */}
      {session && sharingOpen && <SharingDialog key={`${session.machine_id}/${session.session_id}/${session.manager ?? ""}`} session={session} targetKind={assistant || main ? "assistant" : "agent"}
        title={main || direction || primaryTab || (assistant ? conversationTitle(session) !== t("assistant-conversations.untitled") : session.title?.trim()) ? title : undefined} onClose={() => setSharingOpen(false)} />}
      {assistantDialogs}
    </header>
    </>
  );
});

/** Before the title (#5421, cindy's AgentDeviceIndicator): the Agent's mark with the signal arc of "on another computer" (an
 *  Agent always runs on one of your computers, never in this page), "Agent runs on {computer}" on hover. While that
 *  computer is offline the mark dims and the hover says it goes on once the computer is back. */
export function AgentDeviceMark({ session, machineName }: { session: Session; machineName: string }) {
  const offline = useStore((s) => s.machines.find((m) => m.id === executionMachineId(session))?.online === false);
  const where = t(offline ? "chat-chatview.agent_device_offline" : "chat-chatview.agent_device", { device: machineName });
  // the engine's name comes with the avatar's tables (ui/CodingAgentAvatar.tsx avatarParts); until then the Agent's own
  const parts = avatarParts.useModule();
  const engine = parts?.resolveHostingEngine(session) ?? null;
  const avatar = parts ? parts.resolveCodingAgentAvatar(session) : null;
  const agent = parts && avatar ? (engine ? parts.codingAgentAvatarLabel(avatar, engine) : avatar.label) : sessionMarkName(session);
  const title = engine ? `${agent} · ${where}` : where;
  // the hover is cindy's sentence (with model/engine prefix when a host is present); the spoken name names all three
  return (
    <span role="img" aria-label={t("chat-chatview.agent_device_label", { agent, where })} title={title} data-agent-device={offline ? "offline" : "online"} className={cx("mr-2 inline-flex shrink-0", offline && "opacity-75")}>
      <CodingAgentAvatar session={session} size={20} markSize={19} ring="page" remote decorative />
    </span>
  );
}

/** Before the title while a /loop drives the Agent (#5421, cindy's schedule badge): the loop's mark; its cadence and next
 *  wake-up on hover; a click opens the Background tasks panel, where the loop is and stops. */
function LoopMark({ session, now, onOpen }: { session: Session; now: number; onOpen: () => void }) {
  const loop = session.loop!;
  const hint = [t("chat-chatview.loop_mark"), loopCadence(loop), loopNext(loop, now)].filter(Boolean).join(" · ");
  return (
    <button type="button" onClick={onOpen} aria-label={hint} title={hint} data-loop-mark className="mr-1 flex size-4 shrink-0 items-center justify-center rounded-[4px] text-ink-3 transition-colors hover:text-ink">
      <Icon name="loop" size={13} />
    </button>
  );
}

/** The side panel's place for the session overview while the workspace's Overview tab shows it (#30419): OverviewSlot in
 *  views/shell/overlays/SidePanel.tsx tells the window when it comes and goes. */
function useOverviewSlot(on: boolean, mid: string, sid: string): HTMLElement | null {
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  useEffect(() => {
    const find = () => setSlot(on ? document.querySelector<HTMLElement>(`[data-overview-slot=${JSON.stringify(`${mid}/${sid}`)}]`) : null);
    find();
    window.addEventListener("persona:overview-slot", find);
    return () => window.removeEventListener("persona:overview-slot", find);
  }, [on, mid, sid]);
  return slot;
}

/** The title being renamed in place (#5421, cindy's SessionRenameInput): Enter or leaving the field saves, Esc cancels
 *  (and keeps Esc from stopping the Agent). An unchanged or empty title saves nothing (useTitleEditor, which a sidebar
 *  row's field shares, #36309). */
function TitleEditor({ session, title, onDone }: { session: Session; title: string; onDone: () => void }) {
  const [value, setValue] = useState(title);
  const field = useTitleEditor(session, title, value, onDone);
  return (
    <input
      ref={field.input}
      value={value}
      aria-label={t("chat-chatview.rename_title")}
      data-chat-title-input
      onChange={(e) => setValue(e.target.value)}
      onBlur={field.commit}
      onKeyDown={field.keys}
      className="h-7 w-72 max-w-[40vw] min-w-0 rounded-control bg-surface px-2 text-card-title font-semibold text-ink shadow-btn outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
    />
  );
}

/** The ⋯ row for the space's other agents (#5421: the header has no "Same space" button at any width): it opens their menu
 *  (`open`, at ⋯), red when one of them needs you. */
export function spaceAgentsItem(others: Session[], open: () => void): MenuItem {
  return {
    key: "space-agents",
    label: t("chat-chatview.same_space_count", { count: others.length }),
    icon: "layers",
    state: others.some((s) => stateOf(s) === "needs_you") ? "needs_you" : undefined,
    onSelect: open,
  };
}

/** A pane's eyebrow line (PanelChrome.eyebrow) stacked above the header's title row; without one, the row alone. */
function EyebrowStack({ eyebrow, children }: { eyebrow?: React.ReactNode; children: React.ReactNode }) {
  if (!eyebrow) return <>{children}</>;
  return <div data-chat-eyebrow-stack className="flex min-w-0 flex-1 flex-col justify-center">{eyebrow}{children}</div>;
}

/** The header's side slots around a switch in its middle (narrow screens, header.ts); wide, or without one, no boxes
 *  at all. */
function headerSlot(centered: boolean, side: "start" | "end"): string {
  if (!centered) return "contents";
  return cx(HEADER_SLOT, side === "start" ? HEADER_SLOT_START : HEADER_SLOT_END, "max-sm:contents lg:contents");
}

/** True when a timeline line owns the echoed user entry id that a live streaming preview is bound to. */
function lineOwnsInput(line: ChatLine, entry: string): boolean {
  if (line.kind === "supervision") return line.lines.some((child) => lineOwnsInput(child, entry));
  return line.kind === "segment" && userOwnsInput(line.seg.user, entry);
}

function userOwnsInput(user: UserMessage | undefined, entry: string): boolean {
  return user?.id.split("#")[0] === entry || Boolean(user?.rawInput?.some((item) => item.id.split("#")[0] === entry));
}
