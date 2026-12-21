// Structural split for #36078: AssistantConfigUpdate's 88-field generated serializer
// had a single deserialize() over ART's 10000 code-unit compiled-method limit. The public
// data class, its constructor and every wire name/type stay unchanged; decoding and
// encoding are split into these nine small generated projection groups. Keep the field
// lists in lockstep with AssistantConfigUpdate (AssistantSetupTest round-trips all).
package persona.core.contracts.api

import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.buildClassSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put

@Serializable
internal data class AssistantConfigUpdateMachineGroup(
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("launcher") val launcher: String? = null,
    @SerialName("timezone") val timezone: String? = null,
    @SerialName("timezone_picked") val timezonePicked: Boolean? = null,
    @SerialName("notes") val notes: String? = null,
    @SerialName("main") val main: String? = null,
)

@Serializable
internal data class AssistantConfigUpdateConversationGroup(
    @SerialName("main_tasks_quiet") val mainTasksQuiet: Boolean? = null,
    @SerialName("main_background_folded") val mainBackgroundFolded: Boolean? = null,
    @SerialName("recent_task_chats") val recentTaskChats: Boolean? = null,
    @SerialName("conversation_tag_filters") val conversationTagFilters: ConversationTagFilters? = null,
    @SerialName("conversation_groups") val conversationGroups: ConversationGroupsSetting? = null,
    @SerialName("next_suggestions") val nextSuggestions: Boolean? = null,
    @SerialName("main_supervises_own_tasks") val mainSupervisesOwnTasks: Boolean? = null,
    @SerialName("close_ended_terminals") val closeEndedTerminals: Boolean? = null,
)

@Serializable
internal data class AssistantConfigUpdatePermissionsGroup(
    @SerialName("default_permission_mode") val defaultPermissionMode: String? = null,
    @SerialName("agent_card_supervision") val agentCardSupervision: String? = null,
    @SerialName("agent_cards_to_owner") val agentCardsToOwner: Boolean? = null,
    @SerialName("owner_reply_approval") val ownerReplyApproval: Boolean? = null,
    @SerialName("persistent_owner_action_cards") val persistentOwnerActionCards: Boolean? = null,
    @SerialName("owner_reply_approval_phrases") val ownerReplyApprovalPhrases: List<String>? = null,
    @SerialName("conversation_order") val conversationOrder: List<String>? = null,
)

@Serializable
internal data class AssistantConfigUpdateSupervisionMemoryGroup(
    @SerialName("dashboards") val dashboards: Boolean? = null,
    @SerialName("auto_supervision_messages") val autoSupervisionMessages: Boolean? = null,
    @SerialName("auto_supervision_mode") val autoSupervisionMode: AutoSupervisionMode? = null,
    @SerialName("supervision_digest_enabled") val supervisionDigestEnabled: Boolean? = null,
    @SerialName("supervision_batch_minutes") val supervisionBatchMinutes: Int? = null,
    @SerialName("supervision_todo_interval_minutes") val supervisionTodoIntervalMinutes: Int? = null,
    @SerialName("supervision_dedup_window_minutes") val supervisionDedupWindowMinutes: Int? = null,
    @SerialName("memory_extension_standing_bytes") val memoryExtensionStandingBytes: StandingMemoryBytes? = null,
    @SerialName("memory_dreaming") val memoryDreaming: Boolean? = null,
)

@Serializable
internal data class AssistantConfigUpdateOrchestrationPromptsGroup(
    @SerialName("orchestration_policy") val orchestrationPolicy: OrchestrationPolicy? = null,
    @SerialName("prompt_runtime_slim") val promptRuntimeSlim: Boolean? = null,
    @SerialName("prompt_context_dedup") val promptContextDedup: Boolean? = null,
    @SerialName("prompt_worker_slim") val promptWorkerSlim: Boolean? = null,
    @SerialName("schedule_conclusion_relay") val scheduleConclusionRelay: Boolean? = null,
    @SerialName("schedule_launcher_fallback") val scheduleLauncherFallback: Boolean? = null,
    @SerialName("confirm_autonomous") val confirmAutonomous: Boolean? = null,
)

@Serializable
internal data class AssistantConfigUpdateKernelHighlightsGroup(
    @SerialName("tasks_kernel") val tasksKernel: FieldUpdate<Boolean>? = null,
    @SerialName("expected_tasks_kernel") val expectedTasksKernel: Boolean? = null,
    @SerialName("timeline_highlights") val timelineHighlights: Boolean? = null,
    @SerialName("expected_timeline_highlights") val expectedTimelineHighlights: Boolean? = null,
    @SerialName("agents_highlights") val agentsHighlights: Boolean? = null,
    @SerialName("expected_agents_highlights") val expectedAgentsHighlights: Boolean? = null,
    @SerialName("collaboration_roles") val collaborationRoles: Boolean? = null,
    @SerialName("expected_collaboration_roles") val expectedCollaborationRoles: Boolean? = null,
    @SerialName("visual_answers_density") val visualAnswersDensity: String? = null,
    @SerialName("expected_visual_answers_density") val expectedVisualAnswersDensity: String? = null,
    @SerialName("intelligent_ui_v1") val intelligentUiV1: Boolean? = null,
    @SerialName("expected_intelligent_ui_v1") val expectedIntelligentUiV1: Boolean? = null,
)

@Serializable
internal data class AssistantConfigUpdateTodosV2Group(
    @SerialName("kb_topics") val kbTopics: Boolean? = null,
    @SerialName("todos_v2_auto_seen") val todosV2AutoSeen: String? = null,
    @SerialName("todos_v2_pending_review_sla_hours") val todosV2PendingReviewSlaHours: Int? = null,
    @SerialName("todos_v2_can_wait_sla_hours") val todosV2CanWaitSlaHours: Int? = null,
    @SerialName("todos_v2_fold_children") val todosV2FoldChildren: Boolean? = null,
    @SerialName("todos_v2_quiet_hours") val todosV2QuietHours: String? = null,
    @SerialName("todos_v2_digest_window_minutes") val todosV2DigestWindowMinutes: Int? = null,
)

@Serializable
internal data class AssistantConfigUpdateBehaviorNamingCacheGroup(
    @SerialName("interject_background") val interjectBackground: Boolean? = null,
    @SerialName("park_watch_auto_approve") val parkWatchAutoApprove: Boolean? = null,
    @SerialName("readonly_mode") val readonlyMode: String? = null,
    @SerialName("start_requested_tasks") val startRequestedTasks: Boolean? = null,
    @SerialName("delivery_gate") val deliveryGate: String? = null,
    @SerialName("task_lessons") val taskLessons: Boolean? = null,
    @SerialName("agent_auto_naming") val agentAutoNaming: Boolean? = null,
    @SerialName("agent_auto_naming_max") val agentAutoNamingMax: Int? = null,
    @SerialName("agent_auto_naming_interval_hours") val agentAutoNamingIntervalHours: Int? = null,
)

@Serializable
internal data class AssistantConfigUpdateLifecycleCompactGroup(
    @SerialName("cache_keepalive") val cacheKeepalive: Boolean? = null,
    @SerialName("cache_keepalive_minutes") val cacheKeepaliveMinutes: Int? = null,
    @SerialName("cache_keepalive_max") val cacheKeepaliveMax: Int? = null,
    @SerialName("task_workspace_preference") val taskWorkspacePreference: String? = null,
    @SerialName("fold_routine_relay_replies") val foldRoutineRelayReplies: Boolean? = null,
    @SerialName("agent_tasks") val agentTasks: Boolean? = null,
    @SerialName("inbox_signals") val inboxSignals: Boolean? = null,
    @SerialName("inbox_todo_forward") val inboxTodoForward: Boolean? = null,
    @SerialName("idle_close_hours") val idleCloseHours: Int? = null,
    @SerialName("archive_closed_days") val archiveClosedDays: Int? = null,
    @SerialName("claude_interactive") val claudeInteractive: Boolean? = null,
    @SerialName("wait_until") val waitUntil: Boolean? = null,
    @SerialName("accept_goal_landing_check") val acceptGoalLandingCheck: Boolean? = null,
    @SerialName("accept_unlanded_followup_required") val acceptUnlandedFollowupRequired: Boolean? = null,
    @SerialName("handoff_requires_structure") val handoffRequiresStructure: Boolean? = null,
    @SerialName("main_compact_window") val mainCompactWindow: Int? = null,
    @SerialName("idle_auto_compact") val idleAutoCompact: Boolean? = null,
    @SerialName("idle_auto_compact_minutes") val idleAutoCompactMinutes: Int? = null,
    @SerialName("idle_auto_compact_tokens") val idleAutoCompactTokens: Int? = null,
    @SerialName("agy_idle_auto_compact") val agyIdleAutoCompact: Boolean? = null,
    @SerialName("agy_idle_auto_compact_minutes") val agyIdleAutoCompactMinutes: Int? = null,
    @SerialName("agy_idle_auto_compact_tokens") val agyIdleAutoCompactTokens: Int? = null,
    @SerialName("idle_release_minutes") val idleReleaseMinutes: Int? = null,
)

/**
 * Flat sparse JSON serializer for [AssistantConfigUpdate] backed by the small projection
 * groups. The observable contract is the generated one: identical wire names, null
 * omission under `explicitNulls = false`, and the same nested serializers.
 */
object AssistantConfigUpdateSerializer : KSerializer<AssistantConfigUpdate> {

    override val descriptor: SerialDescriptor = buildClassSerialDescriptor(
        "persona.core.contracts.api.AssistantConfigUpdate",
    ) {
        groupDescriptors().forEach { groupDescriptor ->
            for (index in 0 until groupDescriptor.elementsCount) {
                element(
                    groupDescriptor.getElementName(index),
                    groupDescriptor.getElementDescriptor(index),
                    groupDescriptor.getElementAnnotations(index),
                    groupDescriptor.isElementOptional(index),
                )
            }
        }
    }

    private fun groupDescriptors(): List<SerialDescriptor> = listOf(
        AssistantConfigUpdateMachineGroup.serializer().descriptor,
        AssistantConfigUpdateConversationGroup.serializer().descriptor,
        AssistantConfigUpdatePermissionsGroup.serializer().descriptor,
        AssistantConfigUpdateSupervisionMemoryGroup.serializer().descriptor,
        AssistantConfigUpdateOrchestrationPromptsGroup.serializer().descriptor,
        AssistantConfigUpdateKernelHighlightsGroup.serializer().descriptor,
        AssistantConfigUpdateTodosV2Group.serializer().descriptor,
        AssistantConfigUpdateBehaviorNamingCacheGroup.serializer().descriptor,
        AssistantConfigUpdateLifecycleCompactGroup.serializer().descriptor,
    )

    /** Wire names owned by each projection group, in descriptor order. */
    private val groupKeySets: List<Set<String>> = groupDescriptors().map { descriptor ->
        buildSet {
            for (index in 0 until descriptor.elementsCount) {
                add(descriptor.getElementName(index))
            }
        }
    }

    private val allKnownKeys: Set<String> = groupKeySets.flatten().toSet()

    override fun deserialize(decoder: Decoder): AssistantConfigUpdate {
        val jsonDecoder = decoder as? JsonDecoder
            ?: throw SerializationException("AssistantConfigUpdate requires JSON")
        val obj = jsonDecoder.decodeJsonElement() as? JsonObject
            ?: throw SerializationException("AssistantConfigUpdate requires a JSON object")
        val json = jsonDecoder.json
        // Each projection only knows its own slice of the flat 88-key object. Feed it
        // that slice so a key owned by another group is not seen as unknown when the
        // caller's Json is strict (ignoreUnknownKeys = false). Genuinely unknown top-level
        // keys keep the generated serializer's strict behavior: let a group decoder raise
        // the canonical kotlinx error for the first one.
        if (!json.configuration.ignoreUnknownKeys) {
            val unknownKey = obj.keys.firstOrNull { it !in allKnownKeys }
            if (unknownKey != null) {
                // Let a small group decoder raise kotlinx's canonical strict unknown-key
                // error for the first key the flattened descriptor does not own.
                val probe = JsonObject(mapOf(unknownKey to obj.getValue(unknownKey)))
                val _ = json.decodeFromJsonElement(AssistantConfigUpdateMachineGroup.serializer(), probe)
            }
        }
        val machine = json.decodeFromJsonElement(AssistantConfigUpdateMachineGroup.serializer(), selectGroup(obj, 0))
        val conversation = json.decodeFromJsonElement(AssistantConfigUpdateConversationGroup.serializer(), selectGroup(obj, 1))
        val permissions = json.decodeFromJsonElement(AssistantConfigUpdatePermissionsGroup.serializer(), selectGroup(obj, 2))
        val supervisionMemory = json.decodeFromJsonElement(AssistantConfigUpdateSupervisionMemoryGroup.serializer(), selectGroup(obj, 3))
        val orchestrationPrompts = json.decodeFromJsonElement(AssistantConfigUpdateOrchestrationPromptsGroup.serializer(), selectGroup(obj, 4))
        val kernelHighlights = json.decodeFromJsonElement(AssistantConfigUpdateKernelHighlightsGroup.serializer(), selectGroup(obj, 5))
        val todosV = json.decodeFromJsonElement(AssistantConfigUpdateTodosV2Group.serializer(), selectGroup(obj, 6))
        val behaviorNamingCache = json.decodeFromJsonElement(AssistantConfigUpdateBehaviorNamingCacheGroup.serializer(), selectGroup(obj, 7))
        val lifecycleCompact = json.decodeFromJsonElement(AssistantConfigUpdateLifecycleCompactGroup.serializer(), selectGroup(obj, 8))
        return buildUpdate(machine, conversation, permissions, supervisionMemory, orchestrationPrompts, kernelHighlights, todosV, behaviorNamingCache, lifecycleCompact)
    }

    private fun selectGroup(obj: JsonObject, groupIndex: Int): JsonObject {
        val keys = groupKeySets[groupIndex]
        val selected = LinkedHashMap<String, kotlinx.serialization.json.JsonElement>()
        for ((key, value) in obj) {
            if (key in keys) selected[key] = value
        }
        return JsonObject(selected)
    }

    override fun serialize(encoder: Encoder, value: AssistantConfigUpdate) {
        val jsonEncoder = encoder as? JsonEncoder
            ?: throw SerializationException("AssistantConfigUpdate requires JSON")
        val json = jsonEncoder.json
        val merged = buildJsonObject {
            json.encodeToJsonElement(AssistantConfigUpdateMachineGroup.serializer(), value.toMachineGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateConversationGroup.serializer(), value.toConversationGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdatePermissionsGroup.serializer(), value.toPermissionsGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateSupervisionMemoryGroup.serializer(), value.toSupervisionMemoryGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateOrchestrationPromptsGroup.serializer(), value.toOrchestrationPromptsGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateKernelHighlightsGroup.serializer(), value.toKernelHighlightsGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateTodosV2Group.serializer(), value.toTodosV2Group())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateBehaviorNamingCacheGroup.serializer(), value.toBehaviorNamingCacheGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
            json.encodeToJsonElement(AssistantConfigUpdateLifecycleCompactGroup.serializer(), value.toLifecycleCompactGroup())
                .jsonObject.forEach { (key, item) -> put(key, item) }
        }
        jsonEncoder.encodeJsonElement(merged)
    }

    private fun AssistantConfigUpdate.toMachineGroup(): AssistantConfigUpdateMachineGroup = AssistantConfigUpdateMachineGroup(
        machineId = this.machineId,
        launcher = this.launcher,
        timezone = this.timezone,
        timezonePicked = this.timezonePicked,
        notes = this.notes,
        main = this.main,
    )

    private fun AssistantConfigUpdate.toConversationGroup(): AssistantConfigUpdateConversationGroup = AssistantConfigUpdateConversationGroup(
        mainTasksQuiet = this.mainTasksQuiet,
        mainBackgroundFolded = this.mainBackgroundFolded,
        recentTaskChats = this.recentTaskChats,
        conversationTagFilters = this.conversationTagFilters,
        conversationGroups = this.conversationGroups,
        nextSuggestions = this.nextSuggestions,
        mainSupervisesOwnTasks = this.mainSupervisesOwnTasks,
        closeEndedTerminals = this.closeEndedTerminals,
    )

    private fun AssistantConfigUpdate.toPermissionsGroup(): AssistantConfigUpdatePermissionsGroup = AssistantConfigUpdatePermissionsGroup(
        defaultPermissionMode = this.defaultPermissionMode,
        agentCardSupervision = this.agentCardSupervision,
        agentCardsToOwner = this.agentCardsToOwner,
        ownerReplyApproval = this.ownerReplyApproval,
        persistentOwnerActionCards = this.persistentOwnerActionCards,
        ownerReplyApprovalPhrases = this.ownerReplyApprovalPhrases,
        conversationOrder = this.conversationOrder,
    )

    private fun AssistantConfigUpdate.toSupervisionMemoryGroup(): AssistantConfigUpdateSupervisionMemoryGroup = AssistantConfigUpdateSupervisionMemoryGroup(
        dashboards = this.dashboards,
        autoSupervisionMessages = this.autoSupervisionMessages,
        autoSupervisionMode = this.autoSupervisionMode,
        supervisionDigestEnabled = this.supervisionDigestEnabled,
        supervisionBatchMinutes = this.supervisionBatchMinutes,
        supervisionTodoIntervalMinutes = this.supervisionTodoIntervalMinutes,
        supervisionDedupWindowMinutes = this.supervisionDedupWindowMinutes,
        memoryExtensionStandingBytes = this.memoryExtensionStandingBytes,
        memoryDreaming = this.memoryDreaming,
    )

    private fun AssistantConfigUpdate.toOrchestrationPromptsGroup(): AssistantConfigUpdateOrchestrationPromptsGroup = AssistantConfigUpdateOrchestrationPromptsGroup(
        orchestrationPolicy = this.orchestrationPolicy,
        promptRuntimeSlim = this.promptRuntimeSlim,
        promptContextDedup = this.promptContextDedup,
        promptWorkerSlim = this.promptWorkerSlim,
        scheduleConclusionRelay = this.scheduleConclusionRelay,
        scheduleLauncherFallback = this.scheduleLauncherFallback,
        confirmAutonomous = this.confirmAutonomous,
    )

    private fun AssistantConfigUpdate.toKernelHighlightsGroup(): AssistantConfigUpdateKernelHighlightsGroup = AssistantConfigUpdateKernelHighlightsGroup(
        tasksKernel = this.tasksKernel,
        expectedTasksKernel = this.expectedTasksKernel,
        timelineHighlights = this.timelineHighlights,
        expectedTimelineHighlights = this.expectedTimelineHighlights,
        agentsHighlights = this.agentsHighlights,
        expectedAgentsHighlights = this.expectedAgentsHighlights,
        collaborationRoles = this.collaborationRoles,
        expectedCollaborationRoles = this.expectedCollaborationRoles,
        visualAnswersDensity = this.visualAnswersDensity,
        expectedVisualAnswersDensity = this.expectedVisualAnswersDensity,
        intelligentUiV1 = this.intelligentUiV1,
        expectedIntelligentUiV1 = this.expectedIntelligentUiV1,
    )

    private fun AssistantConfigUpdate.toTodosV2Group(): AssistantConfigUpdateTodosV2Group = AssistantConfigUpdateTodosV2Group(
        kbTopics = this.kbTopics,
        todosV2AutoSeen = this.todosV2AutoSeen,
        todosV2PendingReviewSlaHours = this.todosV2PendingReviewSlaHours,
        todosV2CanWaitSlaHours = this.todosV2CanWaitSlaHours,
        todosV2FoldChildren = this.todosV2FoldChildren,
        todosV2QuietHours = this.todosV2QuietHours,
        todosV2DigestWindowMinutes = this.todosV2DigestWindowMinutes,
    )

    private fun AssistantConfigUpdate.toBehaviorNamingCacheGroup(): AssistantConfigUpdateBehaviorNamingCacheGroup = AssistantConfigUpdateBehaviorNamingCacheGroup(
        interjectBackground = this.interjectBackground,
        parkWatchAutoApprove = this.parkWatchAutoApprove,
        readonlyMode = this.readonlyMode,
        startRequestedTasks = this.startRequestedTasks,
        deliveryGate = this.deliveryGate,
        taskLessons = this.taskLessons,
        agentAutoNaming = this.agentAutoNaming,
        agentAutoNamingMax = this.agentAutoNamingMax,
        agentAutoNamingIntervalHours = this.agentAutoNamingIntervalHours,
    )

    private fun AssistantConfigUpdate.toLifecycleCompactGroup(): AssistantConfigUpdateLifecycleCompactGroup = AssistantConfigUpdateLifecycleCompactGroup(
        cacheKeepalive = this.cacheKeepalive,
        cacheKeepaliveMinutes = this.cacheKeepaliveMinutes,
        cacheKeepaliveMax = this.cacheKeepaliveMax,
        taskWorkspacePreference = this.taskWorkspacePreference,
        foldRoutineRelayReplies = this.foldRoutineRelayReplies,
        agentTasks = this.agentTasks,
        inboxSignals = this.inboxSignals,
        inboxTodoForward = this.inboxTodoForward,
        idleCloseHours = this.idleCloseHours,
        archiveClosedDays = this.archiveClosedDays,
        claudeInteractive = this.claudeInteractive,
        waitUntil = this.waitUntil,
        acceptGoalLandingCheck = this.acceptGoalLandingCheck,
        acceptUnlandedFollowupRequired = this.acceptUnlandedFollowupRequired,
        handoffRequiresStructure = this.handoffRequiresStructure,
        mainCompactWindow = this.mainCompactWindow,
        idleAutoCompact = this.idleAutoCompact,
        idleAutoCompactMinutes = this.idleAutoCompactMinutes,
        idleAutoCompactTokens = this.idleAutoCompactTokens,
        agyIdleAutoCompact = this.agyIdleAutoCompact,
        agyIdleAutoCompactMinutes = this.agyIdleAutoCompactMinutes,
        agyIdleAutoCompactTokens = this.agyIdleAutoCompactTokens,
        idleReleaseMinutes = this.idleReleaseMinutes,
    )

    private fun buildUpdate(machine: AssistantConfigUpdateMachineGroup, conversation: AssistantConfigUpdateConversationGroup, permissions: AssistantConfigUpdatePermissionsGroup, supervisionMemory: AssistantConfigUpdateSupervisionMemoryGroup, orchestrationPrompts: AssistantConfigUpdateOrchestrationPromptsGroup, kernelHighlights: AssistantConfigUpdateKernelHighlightsGroup, todosV: AssistantConfigUpdateTodosV2Group, behaviorNamingCache: AssistantConfigUpdateBehaviorNamingCacheGroup, lifecycleCompact: AssistantConfigUpdateLifecycleCompactGroup): AssistantConfigUpdate = AssistantConfigUpdate(
        machineId = machine.machineId,
        launcher = machine.launcher,
        timezone = machine.timezone,
        timezonePicked = machine.timezonePicked,
        notes = machine.notes,
        main = machine.main,
        mainTasksQuiet = conversation.mainTasksQuiet,
        mainBackgroundFolded = conversation.mainBackgroundFolded,
        recentTaskChats = conversation.recentTaskChats,
        conversationTagFilters = conversation.conversationTagFilters,
        conversationGroups = conversation.conversationGroups,
        nextSuggestions = conversation.nextSuggestions,
        mainSupervisesOwnTasks = conversation.mainSupervisesOwnTasks,
        closeEndedTerminals = conversation.closeEndedTerminals,
        defaultPermissionMode = permissions.defaultPermissionMode,
        agentCardSupervision = permissions.agentCardSupervision,
        agentCardsToOwner = permissions.agentCardsToOwner,
        ownerReplyApproval = permissions.ownerReplyApproval,
        persistentOwnerActionCards = permissions.persistentOwnerActionCards,
        ownerReplyApprovalPhrases = permissions.ownerReplyApprovalPhrases,
        conversationOrder = permissions.conversationOrder,
        dashboards = supervisionMemory.dashboards,
        autoSupervisionMessages = supervisionMemory.autoSupervisionMessages,
        autoSupervisionMode = supervisionMemory.autoSupervisionMode,
        supervisionDigestEnabled = supervisionMemory.supervisionDigestEnabled,
        supervisionBatchMinutes = supervisionMemory.supervisionBatchMinutes,
        supervisionTodoIntervalMinutes = supervisionMemory.supervisionTodoIntervalMinutes,
        supervisionDedupWindowMinutes = supervisionMemory.supervisionDedupWindowMinutes,
        memoryExtensionStandingBytes = supervisionMemory.memoryExtensionStandingBytes,
        memoryDreaming = supervisionMemory.memoryDreaming,
        orchestrationPolicy = orchestrationPrompts.orchestrationPolicy,
        promptRuntimeSlim = orchestrationPrompts.promptRuntimeSlim,
        promptContextDedup = orchestrationPrompts.promptContextDedup,
        promptWorkerSlim = orchestrationPrompts.promptWorkerSlim,
        scheduleConclusionRelay = orchestrationPrompts.scheduleConclusionRelay,
        scheduleLauncherFallback = orchestrationPrompts.scheduleLauncherFallback,
        confirmAutonomous = orchestrationPrompts.confirmAutonomous,
        tasksKernel = kernelHighlights.tasksKernel,
        expectedTasksKernel = kernelHighlights.expectedTasksKernel,
        timelineHighlights = kernelHighlights.timelineHighlights,
        expectedTimelineHighlights = kernelHighlights.expectedTimelineHighlights,
        agentsHighlights = kernelHighlights.agentsHighlights,
        expectedAgentsHighlights = kernelHighlights.expectedAgentsHighlights,
        collaborationRoles = kernelHighlights.collaborationRoles,
        expectedCollaborationRoles = kernelHighlights.expectedCollaborationRoles,
        visualAnswersDensity = kernelHighlights.visualAnswersDensity,
        expectedVisualAnswersDensity = kernelHighlights.expectedVisualAnswersDensity,
        intelligentUiV1 = kernelHighlights.intelligentUiV1,
        expectedIntelligentUiV1 = kernelHighlights.expectedIntelligentUiV1,
        kbTopics = todosV.kbTopics,
        todosV2AutoSeen = todosV.todosV2AutoSeen,
        todosV2PendingReviewSlaHours = todosV.todosV2PendingReviewSlaHours,
        todosV2CanWaitSlaHours = todosV.todosV2CanWaitSlaHours,
        todosV2FoldChildren = todosV.todosV2FoldChildren,
        todosV2QuietHours = todosV.todosV2QuietHours,
        todosV2DigestWindowMinutes = todosV.todosV2DigestWindowMinutes,
        interjectBackground = behaviorNamingCache.interjectBackground,
        parkWatchAutoApprove = behaviorNamingCache.parkWatchAutoApprove,
        readonlyMode = behaviorNamingCache.readonlyMode,
        startRequestedTasks = behaviorNamingCache.startRequestedTasks,
        deliveryGate = behaviorNamingCache.deliveryGate,
        taskLessons = behaviorNamingCache.taskLessons,
        agentAutoNaming = behaviorNamingCache.agentAutoNaming,
        agentAutoNamingMax = behaviorNamingCache.agentAutoNamingMax,
        agentAutoNamingIntervalHours = behaviorNamingCache.agentAutoNamingIntervalHours,
        cacheKeepalive = lifecycleCompact.cacheKeepalive,
        cacheKeepaliveMinutes = lifecycleCompact.cacheKeepaliveMinutes,
        cacheKeepaliveMax = lifecycleCompact.cacheKeepaliveMax,
        taskWorkspacePreference = lifecycleCompact.taskWorkspacePreference,
        foldRoutineRelayReplies = lifecycleCompact.foldRoutineRelayReplies,
        agentTasks = lifecycleCompact.agentTasks,
        inboxSignals = lifecycleCompact.inboxSignals,
        inboxTodoForward = lifecycleCompact.inboxTodoForward,
        idleCloseHours = lifecycleCompact.idleCloseHours,
        archiveClosedDays = lifecycleCompact.archiveClosedDays,
        claudeInteractive = lifecycleCompact.claudeInteractive,
        waitUntil = lifecycleCompact.waitUntil,
        acceptGoalLandingCheck = lifecycleCompact.acceptGoalLandingCheck,
        acceptUnlandedFollowupRequired = lifecycleCompact.acceptUnlandedFollowupRequired,
        handoffRequiresStructure = lifecycleCompact.handoffRequiresStructure,
        mainCompactWindow = lifecycleCompact.mainCompactWindow,
        idleAutoCompact = lifecycleCompact.idleAutoCompact,
        idleAutoCompactMinutes = lifecycleCompact.idleAutoCompactMinutes,
        idleAutoCompactTokens = lifecycleCompact.idleAutoCompactTokens,
        agyIdleAutoCompact = lifecycleCompact.agyIdleAutoCompact,
        agyIdleAutoCompactMinutes = lifecycleCompact.agyIdleAutoCompactMinutes,
        agyIdleAutoCompactTokens = lifecycleCompact.agyIdleAutoCompactTokens,
        idleReleaseMinutes = lifecycleCompact.idleReleaseMinutes,
    )
}
