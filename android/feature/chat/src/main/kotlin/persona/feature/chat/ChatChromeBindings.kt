package persona.feature.chat

import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SessionFiles
import persona.core.domain.sort.SessionRenamer
import persona.core.navigation.DecisionSource
import dagger.hilt.EntryPoint
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent

/** The app supplies hub-scoped services and navigation without introducing feature-to-app dependencies. */
data class ChatChromeBindings(
    val covered: Boolean = false,
    val requestId: String? = null,
    /** A child link opens its parent's work summary and this card. */
    val childSessionId: String? = null,
    val onFiles: (() -> Unit)? = null,
    val onGit: (() -> Unit)? = null,
    val gitLabel: String = "Git",
    val actions: ChatActions? = null,
    val connection: HubConnection? = null,
    /** Worktree status and removal for Close Agent / Delete Chat (#4532), by the group's own machine ids; null: none offered. */
    val worktrees: (() -> persona.core.contracts.api.AgentCreationService?)? = null,
    val onOpenSession: ((SessionKey) -> Unit)? = null,
    /** Opens a subagent's full detail view without redirecting back to its parent. */
    val onOpenSubagent: ((SessionKey) -> Unit)? = null,
    /** Opens Session Overview focused on its Subagents section (e.g. from parent-row rollup tap). */
    val openSubagents: Boolean = false,
    /**
     * Opens a side session's own chat over this one (#7944, `ChatRoute.side`): from the header's Side sessions, and
     * when a link to a side landed on its parent. Null: sides are not offered.
     */
    val onOpenSide: ((SessionKey) -> Unit)? = null,
    /** The waiting pane became a thread: replace this page's route, preserving its Back destination. */
    val onFollowSession: ((SessionKey) -> Unit)? = null,
    /**
     * The cards other agents wait on you with, in the Persona home's order, and how one opens: its chat with that card
     * first. With both, an agent's chat that has just answered its last card offers the next one (#4325).
     */
    val waiting: List<WaitingRequest> = emptyList(),
    val onOpenRequest: ((SessionKey, requestId: String) -> Unit)? = null,
    val decisionSource: DecisionSource? = null,
    /** A task's source chat opens over the pager and keeps the Assistant's selection. */
    val onOpenDecisionSource: ((SessionKey, toolUseId: String?) -> Unit)? = null,
    /** Opens an assistant conversation (a branch of the Persona conversation, web `forkAt`); null: assistant branches are not offered. */
    val onOpenAssistant: ((SessionKey) -> Unit)? = null,
    val onConnectionDetails: (() -> Unit)? = null,
    val renamer: SessionRenamer? = null,
    /** Read-only access to the session's machine: the photos sent with messages (`<attached_images>`) load from it. */
    val files: SessionFiles? = null,
    /** The hub group identity for scoping local machine-file caches across multi-hub sessions. */
    val hubScope: String = "",
    /** Opens the session's machine's ports on the phone (docs/operations/ports.md); null: port links open as plain pages. */
    val ports: persona.core.contracts.api.PortOpener? = null,
    /**
     * Opens a path from a message or a tool card in the session's files pane, scrolled to its line (`a.kt:12`) when
     * it names one; null: paths are not offered.
     */
    val onOpenPath: ((path: String, line: Int?) -> Unit)? = null,
    /** Opens an absolute file path on a paired computer inside the app (`persona://file/<machine>/<path>`). */
    val onOpenMachineFile: ((machineId: String, path: String) -> Unit)? = null,
    /** The assistant conversation's tasks (docs/assistant/unified-entry.md); null for an agent's chat. */
    val tasks: persona.core.domain.tasks.TasksStore? = null,
    val onOpenTodo: ((String) -> Unit)? = null,
    val assistantManagement: persona.core.contracts.api.AssistantManagement? = null,
    val execution: persona.core.contracts.api.ExecutionConfig? = null,
    val inboxTrays: persona.core.contracts.api.AssistantInboxTrays? = null,
    val inboxScope: String? = null,
    val agentShares: (() -> persona.core.contracts.api.AgentShares)? = null,
    /** Opens what fixes a turn's model error ([TurnErrorFix]): the model's set-up, or the [launcher]'s provider; null: no button. */
    val onFixModel: ((action: persona.core.designsystem.ReadinessActionId, launcher: String?, manager: String?) -> Unit)? = null,
    /**
     * Opens the settings page a briefing's recommended mechanism is turned on at (#5085), for the conversation's
     * [manager]; null: the recommended-setup rows have no button.
     */
    val onOpenSetup: ((page: persona.core.contracts.BriefSetupPage, manager: String?) -> Unit)? = null,
    /** The manager's main conversation id, when known before [tasks] or [assistantManagement] resolves. */
    val mainConversation: String? = null,
    /**
     * The hub's leader (direction) conversations for this manager (#6595): their patrol, supervision and relayed
     * rounds fold like the main conversation's. Empty from an older hub or a non-assistant surface.
     */
    val leaderConversations: Set<String> = emptySet(),
    /** Parent/child rows resolved for a cold link outside the root page; not list membership. */
    val lookupRows: List<persona.core.contracts.Session> = emptyList(),
    /** Fork copies into a new session without mutating the source, so a stopped history preview may still provide it. */
    val forkActions: ChatActions? = actions,
    /** Explicit Codex takeover / continuation actions, also available when previewing an offline codex_history session. */
    val takeoverActions: ChatActions? = actions,
    /** Hub setting `use_herdr_tab_name`: promotes the herdr tab name to main title and uses the unified Rename dialog (#13899). */
    val preferHerdrTabName: Boolean = false,
    /** Independent session review and second-opinion API for this hub group; null when read-only or unavailable. */
    val review: persona.core.contracts.api.ReviewApi? = null,
    /** Whether the assistant that owns this chat enabled collaboration roles in Labs. */
    val collaborationRolesEnabled: Boolean = false,
    val handoffTasks: persona.core.domain.tasks.TasksStore? = null,
    val handoffManager: String = "",
    /** Reply translation transport (`POST /api/v1/translate/message`) scoped to this chat's hub group; null when unavailable. */
    val translation: persona.core.contracts.api.TranslationTransport? = null,
    /** Optional reply translation target override; null or blank falls back to the interface language. */
    val translationTarget: String? = null,
    /** Default display mode (Bilingual vs Translation only) and persistence callback for reply translations. */
    val replyTranslationMode: persona.core.contracts.api.ReplyTranslationMode =
        persona.core.contracts.api.ReplyTranslationMode.Bilingual,
    val onReplyTranslationModeChange: ((persona.core.contracts.api.ReplyTranslationMode) -> Unit)? = null,
    /** Archived Agent restore service for archived Agent transcripts; null when unavailable. */
    val archives: persona.core.contracts.api.AgentArchives? = null,
    /** Called after restoring an archived Agent from its transcript notice so callers can refresh or leave preview. */
    val onArchivedRestored: ((SessionKey) -> Unit)? = null,
    /** Skill catalog queries scoped to this conversation's hub group; null when unavailable. */
    val skillCatalog: persona.core.contracts.api.SkillCatalogApi? = null,
    /** Read-only Live Swarm Board API scoped to this conversation's hub group; null when unavailable. */
    val swarmBoard: persona.core.contracts.api.SwarmBoardApi? = null,
    /** Mentionable Assistant directions projected from the loaded snapshot for this manager; empty outside Assistant chats. */
    val directionMentions: List<DirectionMention> = emptyList(),
    /** Home-space terminal panes API for Put in terminal on shell code blocks; null when unavailable. */
    val terminalPanes: persona.core.contracts.api.TerminalPanes? = null,
    /** Opens the native Home Terminal space, optionally targeting [machineId] and [terminalId]. */
    val onOpenHomeTerminal: ((machineId: String?, terminalId: String?) -> Unit)? = null,
    /** Opens an Agent session's terminal (for blocked decision rounds and terminal recovery); null when unavailable. */
    val onOpenTerminal: ((SessionKey) -> Unit)? = null,
    /**
     * Ask in a direction conversation (#33365): prefill [quote] into [targetSessionId]'s composer without sending and
     * open that assistant chat. The app resolves the session's machine and navigation; null when unavailable.
     */
    val onAskDecisionInChat: ((targetSessionId: String, quote: String) -> Unit)? = null,
)

/** Where a branch made by "Branch to new chat" opens: an assistant's branch is an assistant conversation, an agent's an agent chat. */
internal fun ChatChromeBindings.forkOpener(style: ChatRenderStyle): ((SessionKey) -> Unit)? =
    if (style == ChatRenderStyle.Assistant) onOpenAssistant else onOpenSession

/** The page of [key]'s conversation; [assistant] opens it as an assistant conversation whatever the session list says yet. */
fun conversationRoute(key: SessionKey, assistant: Boolean = false) = persona.core.navigation.ChatRoute(
    key.machineId, key.sessionId, kind = if (assistant) persona.core.navigation.ConversationKind.Assistant else null)

@EntryPoint
@InstallIn(SingletonComponent::class)
interface ChatRenameServices {
    fun sessionRenamer(): SessionRenamer
}
