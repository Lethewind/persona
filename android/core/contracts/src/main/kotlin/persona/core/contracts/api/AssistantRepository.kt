package persona.core.contracts.api

import persona.core.contracts.DirectionTree
import persona.core.contracts.ExternalDirection
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import kotlinx.coroutines.flow.StateFlow

/**
 * What a current leader's row shows of its direction (#4352, #6626), from `GET /api/v1/assistant/directions/tree`:
 * [running], anything under it at work (its row's one activity mark), and [needsYou], its tasks waiting on the user (its
 * 「等你 N」). No working count: the mark says it. [canWait] lists deferred owner decisions neutrally and is never part
 * of [needsYou].
 */
data class LeaderCounts(
    val running: Boolean = false,
    val needsYou: Int = 0,
    val canWait: Int = 0,
)

data class AssistantSnapshot(
    val mainSession: SessionKey? = null, val conversations: List<Session> = emptyList(),
    /** Whose conversations these are (docs/assistant/managers.md step 4): the manager the page showed when read; null: the default. */
    val manager: String? = null,
    /** Stable owner identity, including when this manager becomes or ceases to be the default. */
    val managerId: String = manager ?: ManagerRoster.ASSISTANT_MANAGER,
    /**
     * The direction ids (`assistant.leaders`, including explicitly outside directions, docs/assistant/unified-entry.md), in the hub's
     * order: the drawer's 常驻 group. Empty when there are none or from an older hub.
     */
    val leaders: List<String> = emptyList(),
    /**
     * Each direction's name by leader conversation id (`GET /api/v1/assistant/directions/tree`, else the leaders
     * answer's), shown instead of its title.
     */
    val directionNames: Map<String, String> = emptyMap(),
    /**
     * The hub's direction tree (`GET /api/v1/assistant/directions/tree`, #4352), read and parsed in one place
     * (RealAssistantRepository): each direction's open to-dos, their states and agents. Null from an older hub (or before
     * it is read): the drawer keeps its flat rows and no list groups by it.
     */
    val directionTree: DirectionTree? = null,
    /**
     * The built-in background supervisor's conversation id (`background_supervisor` of `GET /api/v1/assistant`, #4927,
     * docs/assistant/unified-entry.md "Background supervisor"): listed, never a direction, never archived or ended from
     * the app. Null until the hub has made it and from an older hub.
     */
    val backgroundSupervisor: String? = null,
    /** Whether scheduled task and background-supervisor chats belong in Recent; null from an older hub. */
    val recentTaskChats: Boolean? = null,
    /** Outside-direction targets from the leaders fallback. A present tree is authoritative for its own directions. */
    val externalDirections: Map<String, ExternalDirection> = emptyMap(),
    /** Saved ordinary-conversation order; null or empty means activity time. Unknown ids are preserved on writes. */
    val conversationOrder: List<String>? = null,
    /** Exact tag-filter entries/order; unsupported on a hub that omitted the field, automatic when its entries are null. */
    val conversationTagFilters: ConversationTagFilters = ConversationTagFilters.Unsupported,
    /** Ordered sidebar conversation groups (#25940); unsupported when omitted by an older hub, unset when entries are null. */
    val conversationGroups: ConversationGroupsSetting = ConversationGroupsSetting.Unsupported,
    /** True only when the live hub and selected manager advertise atomic conditional group writes (`conversation_groups_conditional: true`). */
    val conversationGroupsConditional: Boolean = false,
    /** Chat timeline highlights flag (`timeline_highlights` on `GET /api/v1/assistant`, #18813); null when omitted by an older hub. */
    val timelineHighlights: Boolean? = null,
    /** Agents Highlights tab flag (`agents_highlights` on `GET /api/v1/assistant`, #18803); null when omitted by an older hub. */
    val agentsHighlights: Boolean? = null,
    /** Visual answers density (`visual_answers_density` on `GET /api/v1/assistant`); null when omitted by an older hub. */
    val visualAnswersDensity: String? = null,
    /** Borderless intelligent UI v1 Lab flag (`intelligent_ui_v1` on `GET /api/v1/assistant`); null when omitted by an older hub. */
    val intelligentUiV1: Boolean? = null,
    /** The selected assistant's collaboration roles trial. Null until confirmed or on an older hub. */
    val collaborationRoles: Boolean? = null,
    /**
     * Ordered ordinary pinned conversations for this manager (newest first, #31269).
     * Independent of direction `leaders` and `preferences.pins.sessions`.
     */
    val conversationPins: List<ConversationPin> = emptyList(),
    /** True only when the live hub and selected manager advertise `conversation_pins_supported: true` (#31269). */
    val conversationPinsSupported: Boolean = false,
    /** True only when the live hub and selected manager advertise `conversation_pins_orthogonal: true` (#32533). */
    val conversationPinsOrthogonal: Boolean = false,
    /**
     * Server-authoritative count of unarchived Persona chats for this manager (`sidebar.unarchived_chat_count` on
     * `GET /api/v1/assistant` and `assistant_settings` pushes, #26180). Explicit `0` is preserved; `null` when omitted
     * by an older hub or before the current manager responds.
     */
    val sidebarUnarchivedChatCount: Int? = null,
) {
    /**
     * What each current leader's row shows (the tree's `running` and `counts.needs_you`, #4352, #6626), by conversation
     * id: its spinner while anything under it runs, 「等你 N」. The secretary group is not a leader; empty from an older hub.
     */
    val leaderCounts: Map<String, LeaderCounts>
        get() = directionTree?.leaders.orEmpty().associate { it.id to LeaderCounts(it.running, it.counts.needsYou, it.counts.canWait) }

    /** Explicit outside metadata only; target fields without `external: true` never make a direction visible. */
    fun externalDirection(id: String): ExternalDirection? =
        if (directionTree != null) directionTree.direction(id)?.external else externalDirections[id]

    /** Effective chat timeline highlights mode; absent/null on older hubs safely degrades to false. */
    val timelineHighlightsEnabled: Boolean get() = timelineHighlights == true
    /** Effective Agents Highlights tab mode; absent/null on older hubs safely degrades to false. */
    val agentsHighlightsEnabled: Boolean get() = agentsHighlights == true
    val collaborationRolesEnabled: Boolean get() = collaborationRoles == true
    /** Effective Phase 1 intelligent UI v1 container mode; absent/null on older hubs safely degrades to false. */
    val intelligentUiV1Enabled: Boolean get() = intelligentUiV1 == true
    /** Effective visual answers density (`auto`, `compact`, `text_only`). */
    val effectiveVisualAnswersDensity: VisualAnswersDensity
        get() = VisualAnswersDensity.fromWire(visualAnswersDensity)
}

/** The assistant's spaces besides its own (docs/assistant/health.md): their names on the wire (`space`). */
object AssistantSpace {
    const val HEALTH = "health"
}

interface AssistantRepository {
    val assistant: StateFlow<AssistantSnapshot>
    suspend fun refresh()
    /** Apply the setting's optimistic value or rollback to the selected snapshot, when the implementation supports it. */
    suspend fun updateRecentTaskChats(value: Boolean?) {}
    /** Capture the selected assistant for one optimistic write and its later outcome. */
    suspend fun recentTaskChatsUpdater(): suspend (Boolean?) -> Unit = { updateRecentTaskChats(it) }
    suspend fun updateConversationOrder(value: List<String>?) {}
    suspend fun conversationOrderUpdater(): suspend (List<String>?) -> Unit = { updateConversationOrder(it) }
    /** Apply the exact filter preference or its rollback without retargeting a manager switch. */
    suspend fun updateConversationTagFilters(value: ConversationTagFilters) {}
    suspend fun conversationTagFiltersUpdater(): suspend (ConversationTagFilters) -> Unit = {
        updateConversationTagFilters(it)
    }
    /** Apply optimistic conversation group list changes or rollback without retargeting a manager switch. */
    suspend fun updateConversationGroups(value: ConversationGroupsSetting) {}
    suspend fun conversationGroupsUpdater(): suspend (ConversationGroupsSetting) -> Unit = {
        updateConversationGroups(it)
    }
    /** Capture the selected assistant for optimistic ordinary-pin updates and failure rollback. */
    suspend fun conversationPinsUpdater(): suspend (List<ConversationPin>) -> Unit = {}
    /** Apply confirmed assistant settings from `GET`/`PUT /api/v1/assistant` to the matching assistant snapshot immediately. */
    suspend fun applyAssistantConfig(owner: String, config: AssistantConfig) {}
    /**
     * Stage an archive or unarchive intent for [session] on the currently selected assistant, returning a completion
     * callback invoked with `true` once the hub accepts the write or `false` to roll back on failure.
     */
    suspend fun beginConversationArchive(session: SessionKey, archived: Boolean): suspend (Boolean) -> Unit = {}
}
