package persona.core.contracts.api

import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.MemoryDreamStatus
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

/** Pairing-scoped assistant actions; the composition root supplies the active transport. */
interface AssistantManagement {
    /** Actions bound to one assistant, even if the page's selection changes; null names the default assistant. */
    fun forManager(manager: String?): AssistantManagement = this

    /** Preserve history reads when a manager is resolved through a routed or grouped client. */
    val usageHistory: UsageHistoryApi? get() = this as? UsageHistoryApi
    suspend fun agentHighlights(): List<HighlightSection> = throw UnsupportedOperationException()
    suspend fun knowledgeOverview(): KnowledgeOverview = throw UnsupportedOperationException()

    suspend fun warm()
    /**
     * What the main conversation still needs (GET /api/v1/assistant/readiness, hub feature `assistant_readiness`);
     * [probe] really runs a one-word check (it costs a little, the hub reuses one from the last 30 seconds).
     */
    suspend fun readiness(probe: Boolean = false): AssistantReadiness = throw UnsupportedOperationException("Readiness unavailable")
    suspend fun dismissReadiness(dismissed: Boolean): Unit = throw UnsupportedOperationException("Readiness unavailable")
    // Where the assistant runs (Settings › Assistant). Defaults keep transports and fakes written before the page compiling.
    suspend fun config(): AssistantConfig = throw UnsupportedOperationException("Assistant settings unavailable")
    suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig = throw UnsupportedOperationException("Assistant settings unavailable")
    suspend fun modelRoles(): ModelRolesView = throw ModelRolesUnavailable()
    suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave = throw ModelRolesUnavailable()
    suspend fun deleteModelRole(id: String, revision: Long): ModelRoleSave = throw ModelRolesUnavailable()
    /** The launchers a machine offers (GET /api/v1/machines/{id}/launchers). */
    suspend fun launchers(machineId: String): List<AgentLauncher> = throw UnsupportedOperationException("Assistant settings unavailable")
    /** Only launchers the hub accepts for a Persona conversation; New Agent keeps using [launchers]. */
    suspend fun assistantLaunchers(machineId: String): List<AgentLauncher> = launchers(machineId)
    /** The models of [launcher], null on a hub without the list. */
    suspend fun launcherModels(machineId: String, launcher: String): LauncherModels? = null
    /** The models of [launcher], optionally asking the node to refresh; null on a hub without the list. */
    suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean): LauncherModels? =
        launcherModels(machineId, launcher)
    /**
     * [assistantLaunchers] with the rest of the hub's answer: the main chat's default and what can't run Persona chats
     * there, with why (`GET /api/v1/machines/{id}/launchers?purpose=assistant`): the model panel's providers (#5033, #5055).
     */
    suspend fun assistantLauncherList(machineId: String): AssistantLaunchers = AssistantLaunchers(assistantLaunchers(machineId))
    /** [refresh] asks the hub to refresh launcher discovery. Older transports retain their normal read. */
    suspend fun assistantLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers = assistantLauncherList(machineId)
    /** Main-only default over the ordinary Assistant catalog; old transports retain shared defaults. */
    suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean = false): AssistantLaunchers =
        assistantLauncherList(machineId, refresh)
    /**
     * Scheduled-task launcher catalog and computer-scoped task default
     * (`GET /api/v1/machines/{id}/launchers?purpose=task`). Older transports fall back to [assistantLauncherList].
     */
    suspend fun taskLauncherList(machineId: String, refresh: Boolean = false): AssistantLaunchers =
        assistantLauncherList(machineId, refresh)
    /**
     * Keeps [pick] as what the conversation's next messages run on (`PUT /api/v1/assistant/conversations/{id}/model`,
     * feature `assistant_model_pick`); answers the pick the hub kept. A refusal throws the hub's failure with its words
     * (409 `launcher_out_of_scope`, `launcher_own_service`, `launcher_missing`, `launcher_other_kind`; 400 for a launcher
     * that can't run assistant chats).
     */
    suspend fun setModelPick(session: SessionKey, pick: persona.core.contracts.ModelPick): persona.core.contracts.ModelPick =
        throw UnsupportedOperationException("Model pick unavailable")
    /**
     * Pins or unpins the conversation's pick (`PUT …/conversations/{id}/model {"pinned"}`, feature
     * `assistant_model_pick_pin`): Switch all models then never makes it follow the defaults. Answers the pick with its
     * pin; a conversation without a pick is refused (400).
     */
    suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean): persona.core.contracts.ModelPick =
        throw UnsupportedOperationException("Model pick pin unavailable")
    /** The conversation follows the default again (`DELETE …/conversations/{id}/model`): Follow default, Undo pick. */
    suspend fun clearModelPick(session: SessionKey): Unit = throw UnsupportedOperationException("Model pick unavailable")
    /** `GET /api/v1/assistant/conversations/{id}/model/last-good`: last turn that ended without an error; null when none or 404. */
    suspend fun lastGoodModel(session: SessionKey): LastGoodSpec? = null
    /** `POST /api/v1/assistant/conversations/{id}/model/restore`: restores the last working setup; null on 404. */
    suspend fun restoreLastGoodModel(session: SessionKey): LastGoodRestore? = null
    /**
     * Logical-conversation segment state for explicit cross-engine / runtime switching
     * (`GET /api/v1/assistant/conversations/{id}/segments?machine_id=...`, feature `assistant_segments`).
     */
    suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState =
        throw UnsupportedOperationException("Conversation switch unavailable")
    /**
     * Requests an explicit logical-conversation switch (`POST /api/v1/assistant/conversations/{id}/switch`,
     * feature `assistant_segments`). Retrying after an uncertain failure reuses the same [request] (`operation_id` and
     * `expected_epoch`) so the hub treats it idempotently.
     */
    suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest): Unit =
        throw UnsupportedOperationException("Conversation switch unavailable")
    /**
     * Clears a direction conversation's context in place (`POST /api/v1/assistant/conversations/{id}/clear`,
     * hub feature `assistant_direction_clear`). Returns [DirectionClearAnswer.Receipt] on 200/202 and
     * [DirectionClearAnswer.Refused] on 409 refusals (including two-step `segment_confirmation_required`).
     */
    suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearAnswer =
        throw UnsupportedOperationException("Direction clear unavailable")
    suspend fun endConversation(session: SessionKey)
    /**
     * Compacts an assistant conversation's context now (POST /api/v1/assistant/conversations/{id}/compact, hub feature
     * `assistant_compact`); its progress comes back on the session's `compaction`. A hub that refuses (409: `busy`,
     * `compacting`, `gone`, `unsupported`) throws [AssistantRefused] with its own words.
     */
    suspend fun compactConversation(session: SessionKey): Unit = throw UnsupportedOperationException("Compact context unavailable")
    /**
     * Promotes kept quiet and deferred relayed messages onto the conversation's durable delivery queue
     * (`POST /api/v1/assistant/conversations/{id}/relays/deliver`, `docs/assistant/quiet-relay-delivery.md`).
     *
     * Older hubs without the route (404 without a target-not-found code, 405, or 501) map to
     * [QuietRelayDeliveryResult.Unsupported]; 403 maps to [QuietRelayDeliveryResult.Forbidden];
     * 409 maps to [QuietRelayDeliveryResult.AlreadyDelivering]. Other transport or server errors throw.
     */
    suspend fun deliverQuietRelays(session: SessionKey): QuietRelayDeliveryResult =
        QuietRelayDeliveryResult.Unsupported
    /**
     * Archives an assistant conversation (POST /api/v1/assistant/conversations/{id}/archive): off the list, its data
     * kept; a new message to it brings it back. The hub refuses the main conversation.
     */
    suspend fun archiveConversation(session: SessionKey): Unit = throw UnsupportedOperationException("Archive unavailable")
    /** Brings an archived conversation back into the list (POST /api/v1/assistant/conversations/{id}/unarchive). */
    suspend fun unarchiveConversation(session: SessionKey): Unit = throw UnsupportedOperationException("Unarchive unavailable")
    /**
     * Permanently deletes a non-main assistant conversation (`DELETE /api/v1/assistant/conversations/{id}` with
     * `{"machine_id"}`, hub feature `assistant_conversation_delete`). Idempotent on `conversation_deleted`; refuses
     * protected or busy conversations with [AssistantRefused].
     */
    suspend fun deleteConversation(session: SessionKey): Unit =
        throw UnsupportedOperationException("Delete conversation unavailable")
    /** Replaces a conversation's user-defined labels in one write; an empty list clears them. */
    suspend fun setConversationTags(session: SessionKey, tags: List<String>): Unit =
        throw UnsupportedOperationException("Conversation tags unavailable")
    /**
     * Reads one assistant conversation's knowledge-base project binding and suggestions
     * (`GET /api/v1/assistant/conversations/{id}/project`, #31854).
     * Returns null on older hubs without the route (404 / 405 / 501).
     */
    suspend fun conversationProject(session: SessionKey): ConversationProject? = null
    /**
     * Binds [session] to knowledge-base [project] (slug, name or alias), or unbinds it when [project] is empty
     * (`PUT /api/v1/assistant/conversations/{id}/project`, #31854). Answers the updated binding as saved by the hub.
     */
    suspend fun setConversationProject(session: SessionKey, project: String): ConversationProject =
        throw UnsupportedOperationException("Conversation project unavailable")
    /**
     * Atomically replaces the ordered sidebar conversation group list (`PUT /api/v1/assistant/conversation-groups`,
     * #25940 / #30681) when [expected] matches the manager's current list in order and color.
     */
    suspend fun saveConversationGroups(
        groups: List<ConversationGroup>,
        expected: List<ConversationGroup>,
    ): ConversationGroupAnswer =
        throw UnsupportedOperationException("Conversation groups unavailable")
    /**
     * Moves [session] into [group] (creating the group with optional [color] when new) or removes it from every group
     * when [group] is empty (`PUT /api/v1/assistant/conversations/{id}/group`). Sends `expected_conversation_groups`
     * when [expected] is non-null.
     */
    suspend fun setConversationGroup(
        session: SessionKey,
        group: String,
        color: String? = null,
        expected: List<ConversationGroup>? = null,
    ): ConversationGroupAnswer =
        throw UnsupportedOperationException("Conversation groups unavailable")
    /**
     * Renames a sidebar conversation group from [from] to [to] across the group list, filter entries, and every chat
     * (`POST /api/v1/assistant/conversation-groups/rename`). Refuses taken target names with
     * [ConversationGroupConflictException] (409) and missing source groups with [ConversationGroupNotFoundException] (404).
     */
    suspend fun renameConversationGroup(
        from: String,
        to: String,
        expected: List<ConversationGroup>? = null,
    ): ConversationGroupAnswer =
        throw UnsupportedOperationException("Conversation groups unavailable")
    /**
     * The archived conversations, newest first ("Archived (N)", iOS `archivedConversations`): those `GET /api/v1/assistant?archived=1`
     * marks `archived`, never a health chat. Only the ones their computer still lists (docs/assistant/assistant.md
     * "Managing its own conversations").
     */
    suspend fun archivedConversations(): List<Session> = throw UnsupportedOperationException("Archived chats unavailable")
    /**
     * Chats found by what was said in them (`GET /api/v1/assistant/search?q=&limit=`, hub feature `assistant_search`).
     * Null when this manager has no such route (404, an older build): the app keeps filtering titles and last messages.
     */
    suspend fun searchChats(query: String, limit: Int = 30): AssistantSearchAnswer? =
        throw UnsupportedOperationException("Assistant search unavailable")
    /**
     * Renames a conversation (POST /api/v1/sessions/{mid}/{sid}/rename with `title`): the hub keeps it as the user's own
     * title, which automatic titles no longer replace (docs/assistant/assistant.md "Chat titles").
     */
    suspend fun renameConversation(session: SessionKey, title: String): Unit = throw UnsupportedOperationException("Rename unavailable")
    /**
     * Makes a conversation a leader, 常驻 (POST /api/v1/assistant/directions/{id}/make, #4331): the hub keeps it for every
     * device, and its row comes and goes with the hub's `directions` message (the drawer reads the tree again). It refuses
     * the main conversation, a chat that is already one, and any past the most it allows.
     */
    suspend fun makeDirection(session: SessionKey): Unit = throw UnsupportedOperationException("Directions unavailable")
    /**
     * Ends a conversation's leadership (POST /api/v1/assistant/directions/{id}/end, #4331): it leaves Directions; its open
     * tasks go to the main chat's supervision. The conversation itself stays, an ordinary chat now.
     */
    suspend fun endDirection(session: SessionKey): Unit = throw UnsupportedOperationException("Directions unavailable")
    /**
     * Pins an ordinary conversation for navigation (`POST /api/v1/assistant/conversations/{id}/pin`, #31269).
     * Refusals (role conflict, archived, 50-pin capacity, deleted) throw [AssistantRefused].
     */
    suspend fun pinConversation(session: SessionKey): ConversationPinReceipt =
        throw UnsupportedOperationException("Conversation pins unavailable")
    /**
     * Unpins an ordinary conversation (`DELETE /api/v1/assistant/conversations/{id}/pin`, #31269).
     */
    suspend fun unpinConversation(session: SessionKey): ConversationPinReceipt =
        throw UnsupportedOperationException("Conversation pins unavailable")
    /**
     * Atomically ends a current direction and pins the conversation (`POST /api/v1/assistant/directions/{id}/end-and-pin`,
     * #31269). Never falls back to legacy `/end`.
     */
    suspend fun endDirectionAndPin(session: SessionKey): EndAndPinReceipt =
        throw UnsupportedOperationException("Conversation pins unavailable")
    /**
     * Files [session] under [direction] (`PUT /api/v1/assistant/sessions/{mid}/{sid}/direction`, #32533):
     * a direction id, `""` for standalone (remove from direction), or `null` to clear its filing entry.
     */
    suspend fun fileSessionToDirection(session: SessionKey, direction: String?): DirectionFilingResult =
        throw UnsupportedOperationException("Direction sessions unavailable")
    /**
     * Puts the main conversation away for a new one (POST /api/v1/assistant/main/new, hub feature `assistant_main_new`):
     * it is renamed and archived, and the next message to the main conversation starts a new one. [carrySummary] brings
     * what the old one left; [expect] is the main conversation on screen (a hub where another device replaced it since
     * refuses with `main_changed`, as [AssistantRefused]; `busy` while it answers or compacts).
     */
    suspend fun newMainConversation(carrySummary: Boolean, expect: String?): NewMainResult =
        throw UnsupportedOperationException("New main chat unavailable")
    /**
     * Clears the main conversation's context in place (POST /api/v1/assistant/main/clear, hub feature `assistant_main_clear`,
     * #5095): the hub stops a turn it is on and puts it away as [newMainConversation] does, carrying nothing over, so the
     * next message to the main conversation starts a new one. [expect] as there (`main_changed` as [AssistantRefused]).
     * Answers the conversation put away (empty when there was none).
     */
    suspend fun clearMainConversation(expect: String?): String =
        throw UnsupportedOperationException("Clear context unavailable")
    /** Scheduled tasks (GET /api/v1/assistant/tasks): one table of once / daily / interval tasks, docs/assistant/assistant.md "Scheduled tasks". */
    suspend fun tasks(): List<ScheduledTask>
    /** Scheduled tasks optionally filtered by an exact [tag] (`GET /api/v1/assistant/tasks?tag=…`). */
    suspend fun tasks(tag: String?): List<ScheduledTask> =
        if (tag.isNullOrBlank()) tasks() else ScheduleTags.filterTasks(tasks(), tag)
    /** Creates [task] (no id yet, POST) or saves what the user edits on it (PUT); returns it as the hub has it. */
    suspend fun saveTask(task: ScheduledTask): ScheduledTask
    /** Sparsely updates a scheduled task (`PATCH /api/v1/assistant/tasks/{id}`); only non-null fields are sent. */
    suspend fun patchTask(id: String, patch: ScheduledTaskPatch): ScheduledTask =
        throw UnsupportedOperationException("Patch task unavailable")
    suspend fun deleteTask(id: String)
    /** "Run now": the conversation the run went to. */
    suspend fun runTask(id: String): SessionKey
    /** "New conversation next time": the next run starts a conversation of its own (POST tasks/{id}/fresh). */
    suspend fun freshTask(id: String): ScheduledTask
    /** Validates and previews a 5-field cron expression or alias (`GET /api/v1/assistant/tasks/cron?cron=…`). */
    suspend fun previewCron(expression: String): CronPreview = throw UnsupportedOperationException("Cron preview unavailable")
    /** Revokes one [kind] (or all when null/blank) from a scheduled task's start grant (`DELETE …/tasks/{id}/start-grant`). */
    suspend fun revokeTaskStartGrant(id: String, kind: String? = null): ScheduledTask =
        throw UnsupportedOperationException("Start grant unavailable")
    /** Skips the next scheduled occurrence [at] (raw RFC3339 timestamp from `next_run`) (`POST …/tasks/{id}/skip-next`). */
    suspend fun skipNextTask(id: String, at: String): ScheduledTask =
        throw ScheduleSkipUnsupportedException()
    /** Cancels a pending skip of [at] with [token] (`DELETE …/tasks/{id}/skip-next?at=…&token=…`). */
    suspend fun clearSkipNextTask(id: String, at: String, token: String): ScheduledTask =
        throw ScheduleSkipUnsupportedException()
    suspend fun runs(): List<Run>
    suspend fun notes(): AssistantNotes
    suspend fun setNotes(text: String)
    suspend fun memory(): List<MemoryFile>
    suspend fun saveMemory(name: String, content: String)
    suspend fun memoryCards(): List<MemoryFile> = memory()
    /** The owner's memory organization history. Older hubs and restricted pairings return null. */
    suspend fun memoryDreams(): MemoryDreamStatus? = null
    suspend fun undoMemoryDream(id: String): MemoryDreamStatus = throw UnsupportedOperationException("Memory organization history unavailable")
    /**
     * Pending memory organization suggestions (`GET /api/v1/assistant/memory/dreams/proposals`). Null when the hub or
     * pairing does not offer suggestions (404, 403, 405 or an older transport): the settings page hides the section.
     */
    suspend fun memoryDreamProposals(): MemoryDreamProposalsResponse? = null
    /**
     * Approves one pending suggestion (`POST /api/v1/assistant/memory/dreams/proposals/{id}/approve`). Null when the
     * route is unavailable (404 or 405). Throws [MemoryDreamProposalConflictException] on 409 so the caller rereads
     * the authoritative list without replaying the decision, [MemoryDreamProposalDeniedException] on 422, and
     * [MemoryDreamProposalForbiddenException] on 403.
     */
    suspend fun approveMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? = null
    /** Rejects one pending suggestion (`POST /api/v1/assistant/memory/dreams/proposals/{id}/reject`). */
    suspend fun rejectMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? = null
    suspend fun editMemory(name: String, edit: MemoryEdit): MemoryFile = throw UnsupportedOperationException("Memory editing unavailable")
    suspend fun deleteMemory(name: String)
    /**
     * Saved places (GET /api/v1/assistant/places, #1598 / #9293): home, the office, and other spots reminders use.
     * Defaults keep transports and fakes written before the page compiling.
     */
    suspend fun places(): List<SavedPlace> = throw UnsupportedOperationException("Saved places unavailable")
    /** Adds [place] (no id yet, POST) or saves edits (PUT); returns it as the hub has it. */
    suspend fun savePlace(place: SavedPlace): SavedPlace = throw UnsupportedOperationException("Saved places unavailable")
    suspend fun deletePlace(id: String): Unit = throw UnsupportedOperationException("Saved places unavailable")
    /**
     * The skills on the machine that runs the assistant (GET /api/v1/skills), read only. A hub that cannot read them
     * (no assistant machine, the node did not answer) throws [AssistantRefused] with its own words.
     */
    suspend fun skills(): AssistantSkills = throw UnsupportedOperationException("Skills unavailable")
    /**
     * What "Always allow" remembered in an assistant conversation (GET /api/v1/assistant/conversations/{id}/always,
     * docs/assistant/assistant.md "Always allow in this session"). Null when there is nothing to show here: a hub
     * without the route, or a device that may not use it (404 / 403).
     */
    suspend fun alwaysGrants(session: SessionKey): List<AlwaysGrant>? = null
    /**
     * Revokes one of them (DELETE …/always/{hash}); idempotent. True when the grant is gone but the conversation's
     * running process could not be reset, so it keeps the permission until the user restarts it (`restart_required`).
     */
    suspend fun revokeAlwaysGrant(session: SessionKey, keyHash: String): Boolean =
        throw UnsupportedOperationException("Always-allowed permissions unavailable")

    /**
     * The current assistant's standing authorizations (GET /api/v1/assistant/standing-authorizations).
     * A device without the full-access role is answered 403. Missing fields default; a row without an id is left out.
     */
    suspend fun standingAuthorizations(): persona.core.contracts.StandingAuthorizationList =
        throw UnsupportedOperationException("Standing authorizations unavailable")

    /**
     * Revokes one (DELETE …/standing-authorizations/{id}). The hub answers ok when it is already gone.
     * There is no route that puts a grant back.
     */
    suspend fun revokeStandingAuthorization(id: String): Unit =
        throw UnsupportedOperationException("Standing authorizations unavailable")

    /**
     * Current outward-message settings (`GET /api/v1/assistant/outbound-messages`, #22499), including the
     * off-by-default `agent_communication` toggle and any pending approval card id.
     * Throws [persona.core.contracts.OutboundMessagesUnsupportedException] on older hubs (404/405/501).
     */
    suspend fun outboundMessages(): persona.core.contracts.OutboundMessagesState =
        throw persona.core.contracts.OutboundMessagesUnsupportedException()

    /**
     * Requests an owner-confirmed toggle of `assistant.agent_communication` (`POST /api/v1/assistant/outbound-messages`).
     * Returns `Pending` with `approvalId` while awaiting the owner's permission card, or `Unchanged`.
     */
    suspend fun setAgentCommunication(enabled: Boolean): persona.core.contracts.OutboundApprovalResult =
        throw persona.core.contracts.OutboundMessagesUnsupportedException()

    /**
     * Polls the outcome of an outward-message settings approval card (`GET /api/v1/assistant/outbound-messages?approval={id}`).
     */
    suspend fun outboundApprovalStatus(approvalId: String): persona.core.contracts.OutboundApprovalStatus =
        throw persona.core.contracts.OutboundMessagesUnsupportedException()

    /**
     * Plain-language external watches for the selected assistant (`GET /api/v1/assistant/watches`, #21594).
     * Throws [ExternalWatchesUnsupportedException] on older hubs (404/405/501) and
     * [ExternalWatchesForbiddenException] when the device lacks full access (403).
     */
    suspend fun watches(): persona.core.contracts.ExternalWatchList =
        throw ExternalWatchesUnsupportedException()

    /**
     * Pauses watch [id] (`POST /api/v1/assistant/watches/{id}/pause`). Idempotent for already-paused watches.
     * Throws [ExternalWatchAlreadyCompletedException] on 409 `watch_already_completed`.
     */
    suspend fun pauseWatch(id: String): persona.core.contracts.ExternalWatch =
        throw ExternalWatchesUnsupportedException()

    /**
     * Resumes a paused watch or re-arms a completed one-time watch (`POST /api/v1/assistant/watches/{id}/resume`).
     */
    suspend fun resumeWatch(id: String): persona.core.contracts.ExternalWatch =
        throw ExternalWatchesUnsupportedException()

    /**
     * Deletes watch [id] and its paired binding (`DELETE /api/v1/assistant/watches/{id}`).
     */
    suspend fun deleteWatch(id: String): Unit =
        throw ExternalWatchesUnsupportedException()

    // Domain spaces (#13500, docs/assistant/health.md "Tracks and kinds"): the default manager's routes, so callers use
    // forManager(null). The defaults keep transports and fakes written before them compiling.
    /** Every track, built-in and archived ones included (GET …/tracks); [TracksUnsupported] from an assistant without them. */
    suspend fun tracks(): List<Track> = throw TracksUnsupported()
    /** The kinds a track may be of (GET …/track-kinds); empty when the answer has none. */
    suspend fun trackKinds(): List<TrackKind> = throw UnsupportedOperationException("Track kinds unavailable")
    /** Creates a space (POST …/tracks); answers it as the hub has it. */
    suspend fun createTrack(track: TrackCreate): Track = throw UnsupportedOperationException("Tracks unavailable")
    /** Changes a space (PUT …/tracks/{slug}): only the fields [change] gives; `archived = true` archives it. */
    suspend fun changeTrack(slug: String, change: TrackChange): Track = throw UnsupportedOperationException("Tracks unavailable")
    /** A space's SPACE.md (GET …/tracks/{slug}/space-md). */
    suspend fun spaceMd(slug: String): SpaceMd = throw UnsupportedOperationException("SPACE.md unavailable")
    /**
     * Writes SPACE.md's human area (PUT …/space-md); [baseDigest] is the digest of the content the edit started from. A
     * refusal throws the hub's failure with its status: 409 changed elsewhere, 400 a managed block changed, 503 offline.
     */
    suspend fun writeSpaceMd(slug: String, content: String, baseDigest: String): SpaceMd =
        throw UnsupportedOperationException("SPACE.md unavailable")
    /** The information categories a conversation holds (GET …/conversations/{id}/categories). */
    suspend fun conversationCategories(session: SessionKey): ConversationCategories =
        throw UnsupportedOperationException("Conversation categories unavailable")
    /** Takes categories away from a conversation or puts removed ones back (PUT …/categories); only the user loosens. */
    suspend fun changeConversationCategories(session: SessionKey, add: List<String> = emptyList(), remove: List<String> = emptyList()): ConversationCategories =
        throw UnsupportedOperationException("Conversation categories unavailable")
    /** What every extension the user decided about may read (GET …/extension-trust); null from an assistant without grants. */
    suspend fun extensionTrust(): List<ExtensionTrust>? = null
    /** Sets what extension [id] may read (PUT …/extension-trust/{id}); answers it as the hub kept it. */
    suspend fun setExtensionTrust(id: String, trust: ExtensionTrust): ExtensionTrust =
        throw UnsupportedOperationException("Extension trust unavailable")

    /**
     * Reads one logical conversation's review board (`GET /api/v1/assistant/conversations/{id}/topics`,
     * feature `conversation_topics`). Older or unready managers return `capability = Unavailable`, never zero counts.
     */
    suspend fun conversationTopics(session: SessionKey): persona.core.contracts.ConversationTopicsRead =
        persona.core.contracts.ConversationTopicsRead(capability = persona.core.contracts.ConversationTopicsCapability.Unavailable)

    /** Schedules an asynchronous incremental organization pass (`POST …/topics/refresh`, 202 Accepted). */
    suspend fun refreshConversationTopics(session: SessionKey): Unit =
        throw UnsupportedOperationException("Conversation topics unavailable")

    /** Adds an owner-authored topic synchronously without a model call (`POST …/topics/items`). */
    suspend fun addConversationTopic(
        session: SessionKey,
        input: persona.core.contracts.ConversationTopicAddInput,
    ): persona.core.contracts.ConversationTopicsRead =
        throw UnsupportedOperationException("Conversation topics unavailable")

    /** Applies an owner correction or deletion tombstone synchronously (`PATCH …/topics/items/{item_id}`). */
    suspend fun patchConversationTopic(
        session: SessionKey,
        itemId: String,
        input: persona.core.contracts.ConversationTopicPatchInput,
    ): persona.core.contracts.ConversationTopicsRead =
        throw UnsupportedOperationException("Conversation topics unavailable")

    /** Remembered task-start approval kinds for the current assistant (GET /api/v1/task-trust). */
    suspend fun taskTrust(): List<TaskTrustKind> = throw UnsupportedOperationException("Task trust unavailable")
    /** Forgets one remembered task-start approval kind (DELETE /api/v1/task-trust?key=...). */
    suspend fun revokeTaskTrust(key: String): Unit = throw UnsupportedOperationException("Task trust unavailable")
    /** Directions / leader conversations and their owner notes (GET /api/v1/assistant/leaders). */
    suspend fun leaders(): List<DirectionLeader> = throw UnsupportedOperationException("Leaders unavailable")
    /**
     * Reads one conversation or direction's standing notes (`GET /api/v1/assistant/directions/{id}`, #40579).
     * Returns null when the hub returns 404/405 (older hub or uninitialized conversation).
     */
    suspend fun directionNotes(id: String): DirectionLeader? = null
    /**
     * Writes owner notes for direction or conversation [id] (PUT /api/v1/assistant/directions/{id}/notes).
     * Throws [DirectionNotesConflictException] on 409 `notes_changed` with the hub's current notes & timestamp.
     */
    suspend fun updateDirectionNotes(id: String, notes: String, notesAt: String?): DirectionNotesResult =
        throw UnsupportedOperationException("Direction notes unavailable")
    /** Bound repositories for this assistant (GET /api/v1/assistant/repositories). */
    suspend fun repositories(): RepositoryCatalog = throw UnsupportedOperationException("Repositories unavailable")
    /** Available repository providers (GET /api/v1/assistant/repositories/providers); 404 falls back to built-ins. */
    suspend fun repositoryProviders(): List<RepositoryProvider> = DefaultRepositoryProviders
    /** Previews and normalizes a repository URL before saving (POST /api/v1/assistant/repositories/preview). */
    suspend fun previewRepository(url: String, provider: String = ""): RepositoryPreview =
        throw UnsupportedOperationException("Repositories unavailable")
    /** Binds a new repository (POST /api/v1/assistant/repositories). */
    suspend fun createRepository(input: RepositoryInput): RepositoryBinding =
        throw UnsupportedOperationException("Repositories unavailable")
    /** Updates a bound repository (PUT /api/v1/assistant/repositories/{id}). */
    suspend fun updateRepository(id: String, input: RepositoryInput): RepositoryBinding =
        throw UnsupportedOperationException("Repositories unavailable")
    /** Removes a bound repository and returns a short-lived undo receipt (DELETE /api/v1/assistant/repositories/{id}). */
    suspend fun deleteRepository(id: String): RepositoryRemoval =
        throw UnsupportedOperationException("Repositories unavailable")
    /** Restores a recently removed repository using its undo receipt (POST /api/v1/assistant/repositories/{id}/restore). */
    suspend fun restoreRepository(id: String, receipt: String): RepositoryBinding =
        throw UnsupportedOperationException("Repositories unavailable")

    /** Capability usage analytics and eager budget report (`GET /api/v1/assistant/capabilities/usage`, #28440). */
    suspend fun capabilityUsage(
        window: CapabilityWindow = CapabilityWindow.DAYS_7,
        scene: CapabilityScene = CapabilityScene.MAIN,
    ): CapabilityUsage = throw CapabilityUnsupportedException()

    /** Owner's capability pinning overrides (`GET /api/v1/assistant/capabilities/pinning`, #28440). */
    suspend fun capabilityPinning(): CapabilityPinning = throw CapabilityUnsupportedException()

    /** Updates one, a batch, or resets all capability pinning overrides (`PUT /api/v1/assistant/capabilities/pinning`, #28440). */
    suspend fun updateCapabilityPinning(update: CapabilityPinUpdate): CapabilityPinning =
        throw CapabilityUnsupportedException()

    /** Owner's role-level tool visibility policies (`GET /api/v1/assistant/tool-visibility`, #28440). */
    suspend fun toolVisibility(): ToolVisibilityPolicies = throw CapabilityUnsupportedException()

    /** Saves role-level tool visibility policies (`PUT /api/v1/assistant/tool-visibility`, #28440). */
    suspend fun updateToolVisibility(policies: ToolVisibilityPolicies): ToolVisibilityPolicies =
        throw CapabilityUnsupportedException()

    /** Current compact vs legacy tool surface status (`GET /api/v1/assistant/capabilities/tool-surface`, #28440). */
    suspend fun toolSurface(): ToolSurfaceStatus = throw CapabilityUnsupportedException()

    /** Switches tool surface mode with optimistic concurrency (`PUT /api/v1/assistant/capabilities/tool-surface`, #28440). */
    suspend fun updateToolSurface(mode: ToolSurfaceMode, expectedMode: ToolSurfaceMode): ToolSurfaceStatus =
        throw CapabilityUnsupportedException()

    /** Lists custom and extension managed MCP servers (`GET /api/v1/assistant/capabilities/mcp-servers`, #28440). */
    suspend fun managedMcpServers(): ManagedMcpServers = throw CapabilityUnsupportedException()

    /** Creates, updates, pins, or deletes a managed MCP server (`PUT /api/v1/assistant/capabilities/mcp-servers`, #28440). */
    suspend fun updateManagedMcpServer(update: McpServerUpdate): ManagedMcpServers =
        throw CapabilityUnsupportedException()
}

/** One message a chat was found by (`docs/protocol/protocol.md` "Assistant chat search"). `ranges` are UTF-16 `[start, end)` in [snippet]. */
@Serializable
data class AssistantSearchHit(
    @SerialName("item_id") val itemId: String = "",
    val seq: Int = 0,
    val role: String = "",
    val ts: String? = null,
    val snippet: String = "",
    val ranges: List<List<Int>> = emptyList(),
)

/** One chat the manager's search returned. [titleMatch]: the title matched, so the row opens as usual, with no snippet. */
@Serializable
data class AssistantSearchResult(
    @SerialName("session_id") val sessionId: String = "",
    @SerialName("machine_id") val machineId: String = "",
    val title: String = "",
    val main: Boolean = false,
    val archived: Boolean = false,
    val origin: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("title_match") val titleMatch: Boolean = false,
    val hits: List<AssistantSearchHit> = emptyList(),
    @SerialName("more_hits") val moreHits: Int = 0,
)

@Serializable
data class AssistantSearchIndexed(val done: Int = 0, val total: Int = 0)

@Serializable
data class AssistantSearchAnswer(
    val results: List<AssistantSearchResult> = emptyList(),
    /** Some chats are not in the index yet, or it could not be searched this time. */
    val partial: Boolean = false,
    val indexed: AssistantSearchIndexed? = null,
)

/** One project a conversation's title and tags suggest (`server/internal/assistantwire/conversation_projects.go`). */
@Serializable
data class ConversationProjectSuggestion(
    val project: String = "",
    val name: String = "",
)

/**
 * One assistant conversation's knowledge-base project binding (`GET`/`PUT /api/v1/assistant/conversations/{id}/project`,
 * #31854). [project] is the bound project slug ("" for none); [suggestions] come only while unbound, best first.
 */
@Serializable
data class ConversationProject(
    @SerialName("conversation_id") val conversationId: String = "",
    @SerialName("machine_id") val machineId: String = "",
    val project: String = "",
    val name: String = "",
    val suggestions: List<ConversationProjectSuggestion> = emptyList(),
)

/** One remembered "Always allow": the tool it covers and when; only the key's hash is stored, not the exact scope. */
@Serializable
data class AlwaysGrant(
    @SerialName("key_hash") val keyHash: String = "",
    @SerialName("tool_name") val toolName: String = "",
    @SerialName("created_at") val createdAt: String? = null,
)

/** Pre-authorized task-start kinds remembered for one scheduled task (`server/internal/assistant/schedule/schedule_grant.go`). */
@Serializable
data class StartGrant(
    val kinds: List<String> = emptyList(),
    @SerialName("granted_at") val grantedAt: String? = null,
)

/** Live validation & next-run preview for a cron expression (`GET /api/v1/assistant/tasks/cron?cron=…`). */
@Serializable
data class CronPreview(
    val cron: String = "",
    val text: String = "",
    val timezone: String = "",
    @SerialName("next_runs") val nextRuns: List<String> = emptyList(),
)

/**
 * Resolved execution context for a scheduled task (`server/internal/assistant/schedule/schedule_execution.go`).
 * Read-only server view: never sent back in [ScheduledTask.editable].
 */
@Serializable
data class TaskExecution(
    @SerialName("machine_id") val machineId: String = "",
    val launcher: String = "",
    val agent: String? = null,
    val model: String? = null,
    val effort: String? = null,
    val runtime: String? = null,
    val cwd: String? = null,
    @SerialName("permission_mode") val permissionMode: String? = null,
    @SerialName("binding_fingerprint") val bindingFingerprint: String? = null,
    val fingerprint: String? = null,
    @SerialName("legacy_compatible") val legacyCompatible: Boolean = false,
)

/**
 * Durable cross-run state note maintained for a recurring scheduled task (`server/internal/assistant/schedule/schedule_state.go`).
 * Read-only hub projection: edits are sent back sparsely through `state_text` and `state_revision`, never `state_note`.
 */
@Serializable
data class TaskStateNote(
    val text: String = "",
    val revision: Long = 0L,
    @SerialName("updated_at") val updatedAt: String? = null,
)

/**
 * Sparse partial update for `PATCH /api/v1/assistant/tasks/{id}` (`server/internal/assistant/schedule/schedule.go`).
 *
 * Every property defaults to `null` (omitted on the wire so unchanged hub fields stay untouched).
 * Passing `tags = emptyList()` explicitly emits `"tags":[]` to clear all tags even under `encodeDefaults = false`.
 */
@Serializable
data class ScheduledTaskPatch(
    val title: String? = null,
    val prompt: String? = null,
    val enabled: Boolean? = null,
    val tags: List<String>? = null,
) {
    fun toJson(): JsonObject = buildJsonObject {
        title?.let { put("title", it) }
        prompt?.let { put("prompt", it) }
        enabled?.let { put("enabled", it) }
        tags?.let { list -> put("tags", JsonArray(list.map(::JsonPrimitive))) }
    }
}

/**
 * One scheduled task (docs/protocol/protocol.md `Task`). Read in full from the hub; [editable] is what the app writes back, so the
 * hub's own fields (last / next run, its own conversation, who made it) are never sent.
 */
@Serializable
data class ScheduledTask(
    val id: String = "",
    val title: String = "",
    val prompt: String = "",
    /** Optional user-defined tags (`tags`); empty on older hubs or untagged tasks. */
    val tags: List<String> = emptyList(),
    /**
     * Write-only sparse patch for [tags] when saving via [editable]:
     * - `null`: omit `"tags"` on existing-task updates so unchanged hub tags are preserved.
     * - `emptyList()`: explicitly emit `"tags":[]` to clear all tags on the hub.
     * - non-empty list: explicitly emit `"tags":[...]`.
     */
    @kotlinx.serialization.Transient val tagsPatch: List<String>? = null,
    /** [ONCE] / [DAILY] / [INTERVAL] / [CRON]. */
    @SerialName("repeat") val repeats: String = ONCE,
    /** When true on a repeating task, every run starts a fresh conversation; null on older hubs or when unchanged. */
    @SerialName("fresh_each_run") val freshEachRun: Boolean? = null,
    /** Read-only durable cross-run state note from the hub; never written back in [editable]. */
    @SerialName("state_note") val stateNote: TaskStateNote? = null,
    /** Write-only sparse edit for the task's state note (`state_text`): null omits it, `""` clears it. */
    @SerialName("state_text") val stateText: String? = null,
    /** Write-only optimistic revision (`state_revision`) sent alongside [stateText] on updates. */
    @SerialName("state_revision") val stateRevision: Long? = null,
    /** once: when; interval: the next run. */
    val at: String? = null,
    /** daily: "HH:MM" in the user's time zone. */
    val time: String? = null,
    /** daily: 1 = Monday … 7 = Sunday; empty = every day. */
    val weekdays: List<Int> = emptyList(),
    @SerialName("every_minutes") val everyMinutes: Int = 0,
    val enabled: Boolean = false,
    /** The conversation it came from (on [machineId]): runs go into it. Empty = the task's own conversation. */
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("session_id") val sessionId: String? = null,
    @SerialName("permission_mode") val permissionMode: String? = null,
    val launcher: String? = null,
    val model: String? = null,
    @SerialName("model_revision") val modelRevision: Long? = null,
    val effort: String? = null,
    /** Per-task execution computer override, independent of [machineId] (which belongs to the source conversation). */
    @SerialName("execution_machine_id") val executionMachineId: String? = null,
    /** Per-task working directory override on the selected execution computer. */
    val cwd: String? = null,
    /** Read-only resolved execution context computed by the hub; never written back in [editable]. */
    val execution: TaskExecution? = null,
    /** Read-only hub error describing why execution context could not be resolved; never written back in [editable]. */
    @SerialName("execution_error") val executionError: String? = null,
    /** Read-only execution context used by the task's own conversation; never written back in [editable]. */
    @SerialName("run_execution") val runExecution: TaskExecution? = null,
    @SerialName("created_by") val createdBy: String? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("last_run") val lastRun: String? = null,
    @SerialName("last_session_id") val lastSessionId: String? = null,
    @SerialName("last_status") val lastStatus: String? = null,
    @SerialName("last_error") val lastError: String? = null,
    @SerialName("next_run") val nextRun: String? = null,
    /** Read-only flag indicating whether the viewer can skip the next occurrence; never written back in [editable]. */
    @SerialName("can_skip_next") val canSkipNext: Boolean = false,
    /** Read-only raw RFC3339 timestamp of the pending skipped occurrence; never written back in [editable]. */
    @SerialName("skip_next_at") val skipNextAt: String? = null,
    /** Read-only compare-and-delete token for [skipNextAt]; never written back in [editable]. */
    @SerialName("skip_next_token") val skipNextToken: String? = null,
    /** The task's own conversation, kept by the hub; empty = the next run starts one. */
    @SerialName("run_machine_id") val runMachineId: String? = null,
    @SerialName("run_session_id") val runSessionId: String? = null,
    /**
     * "Push when done": "" (or absent) = push after every run, [PUSH_ASKED] = only what a run sends with notify_user. The hub
     * offers it with the [PUSH_FEATURE] hello feature; an older one leaves it out.
     */
    val push: String? = null,
    /**
     * "When done, put it in the Inbox": "" (or absent) = no row, [INBOX_WORTHY] = only a result worth a look,
     * [INBOX_EVERY] = after every answered run. Independent of [push]; the hub offers it with [INBOX_FEATURE].
     */
    val inbox: String? = null,
    /** cron: "minute hour day-of-month month day-of-week" (or @daily…) in the user's time zone; null on older hubs or non-cron tasks. */
    val cron: String? = null,
    /** Read-only hub wording for [cron] in the reader's language; never written back in [editable]. */
    @SerialName("cron_text") val cronText: String? = null,
    /** Read-only pre-authorized start-grant kinds; revoked via `DELETE …/tasks/{id}/start-grant`, never written back in [editable]. */
    @SerialName("start_grant") val startGrant: StartGrant? = null,
    /** Read-only execution phase of the latest run (`accepted`, `running`, `unconfirmed`, `succeeded`, `failed`, `skipped`); null on older hubs. */
    @SerialName("last_phase") val lastPhase: String? = null,
    /** Read-only timestamp of [lastPhase] during an unresolved run; preferred over [lastRun] when present. */
    @SerialName("last_phase_at") val lastPhaseAt: String? = null,
    /** Read-only upcoming instants from the scheduler. A single nextRun is used on older peers. */
    @SerialName("next_runs") val nextRuns: List<String> = emptyList(),
) {
    val pushesOnlyAsked: Boolean get() = push == PUSH_ASKED

    /** Normalized tags in first-seen order without duplicates or surrounding whitespace. */
    val normalizedTags: List<String> get() = ScheduleTags.normalize(tags)

    /** Resolved execution phase of the latest run summary from the task view (`last_phase` / `last_status`). */
    val resolvedLastPhase: ScheduledRunPhase
        get() = ScheduledRunPhase.resolve(phase = lastPhase, status = lastStatus)

    /** True when a repeating task starts a fresh conversation on every run. */
    val startsFreshEachRun: Boolean get() = repeats != ONCE && freshEachRun == true

    /** True when the hub attached a resolved execution view or the task carries any per-task execution override. */
    val hasTaskExecution: Boolean
        get() = execution != null ||
            !executionMachineId.isNullOrBlank() ||
            !launcher.isNullOrBlank() ||
            !model.isNullOrBlank() ||
            !effort.isNullOrBlank() ||
            !cwd.isNullOrEmpty()

    /**
     * The fields `PUT /api/v1/assistant/tasks/{id}` saves; "" = the default. `cron`, `push`, `inbox`, `fresh_each_run`,
     * `state_text`/`state_revision`, and per-task execution override fields (`execution_machine_id`, `launcher`, `model`,
     * `effort`, `cwd`) go only when non-null, so a hub without them is never sent unknown fields, unchanged values stay
     * untouched, and explicit `""` clears an override or state note. `model_revision` is emitted only alongside execution
     * override fields, and `state_revision` only alongside `state_text`.
     */
    fun editable(): JsonObject = buildJsonObject {
        if (id.isNotBlank()) put("id", id)
        put("title", title)
        put("prompt", prompt)
        put("repeat", repeats)
        at?.takeIf { it.isNotBlank() }?.let { put("at", it) }
        put("time", time.orEmpty())
        put("weekdays", JsonArray(weekdays.map(::JsonPrimitive)))
        put("every_minutes", everyMinutes)
        cron?.let { put("cron", it) }
        put("enabled", enabled)
        put("session_id", sessionId.orEmpty())
        put("permission_mode", permissionMode.orEmpty())
        push?.let { put("push", it) }
        inbox?.let { put("inbox", it) }
        if (repeats != ONCE) {
            freshEachRun?.let { put("fresh_each_run", it) }
            stateText?.let { text ->
                put("state_text", text)
                stateRevision?.let { put("state_revision", it) }
            }
        }
        executionMachineId?.let { put("execution_machine_id", it) }
        launcher?.let { put("launcher", it) }
        model?.let { put("model", it) }
        effort?.let { put("effort", it) }
        cwd?.let { put("cwd", it) }
        val hasExecutionPatch = executionMachineId != null || launcher != null || model != null || effort != null || cwd != null
        if (hasExecutionPatch) modelRevision?.let { put("model_revision", it) }
        val tagsToWrite = tagsPatch ?: tags.takeIf { id.isBlank() && it.isNotEmpty() }
        tagsToWrite?.let { list -> put("tags", JsonArray(list.map(::JsonPrimitive))) }
    }

    companion object {
        const val ONCE = "once"
        const val DAILY = "daily"
        const val INTERVAL = "interval"
        const val CRON = "cron"
        /** Server UTF-8 byte ceiling for `state_text` (`server/internal/assistant/schedule/schedule_state.go`). */
        const val STATE_NOTE_MAX_BYTES = 4096
        /** The hello feature of a hub that runs cron tasks (`repeat = "cron"`, [cron]). */
        const val CRON_FEATURE = "task_cron"
        /** "Only when it asks to" (docs/assistant/assistant.md "Push after running"). */
        const val PUSH_ASKED = "asked"
        /** The hello feature of a hub that reads and writes [push]. */
        const val PUSH_FEATURE = "task_push"
        const val INBOX_WORTHY = "worthy"
        const val INBOX_EVERY = "every"
        /** The hello feature of a hub that reads and writes [inbox]. */
        const val INBOX_FEATURE = "task_inbox"
        /** The hello feature of a hub that supports per-task execution overrides (`execution_machine_id`, `launcher`, `model`, `effort`, `cwd`). */
        const val EXECUTION_FEATURE = "task_execution"
    }
}

/**
 * Closed-set execution phase of a scheduled run (`server/internal/assistantwire/schedule_phase.go`).
 *
 * Unknown future wire strings decode to [Unknown] rather than crashing or being misclassified as [Succeeded].
 */
sealed interface ScheduledRunPhase {
    data object Accepted : ScheduledRunPhase
    data object Running : ScheduledRunPhase
    data object Unconfirmed : ScheduledRunPhase
    data object Succeeded : ScheduledRunPhase
    data object Failed : ScheduledRunPhase
    data object Skipped : ScheduledRunPhase
    /** Legacy hub `status: "ok"` record without a phase (receipt and completion were indistinguishable). */
    data object LegacyRan : ScheduledRunPhase
    /** Future phase string not yet understood by this client; always treated as unresolved/unconfirmed, never success. */
    data class Unknown(val wire: String) : ScheduledRunPhase

    /** True only when the server confirmed execution completed. */
    val isConfirmedSuccess: Boolean get() = this == Succeeded

    /** True only when execution definitely failed (never true for unconfirmed or unknown phases). */
    val isDefiniteFailure: Boolean get() = this == Failed

    /** True when execution is acknowledged, underway, or its outcome has not been confirmed. */
    val isUnresolved: Boolean
        get() = this == Accepted || this == Running || this == Unconfirmed || this is Unknown

    companion object {
        const val WIRE_ACCEPTED = "accepted"
        const val WIRE_RUNNING = "running"
        const val WIRE_UNCONFIRMED = "unconfirmed"
        const val WIRE_SUCCEEDED = "succeeded"
        const val WIRE_FAILED = "failed"
        const val WIRE_SKIPPED = "skipped"

        /**
         * Classifies a scheduled run or task summary from wire fields, matching `web/src/lib/routines.ts` (`runPhase`):
         * - `delivery_unknown == true` is always [Unconfirmed], even if legacy `status` is `"failed"` or `"ok"`.
         * - Known `phase` wire values map 1:1.
         * - Unknown non-blank `phase` strings map to [Unknown] (unresolved, never [Succeeded]).
         * - Absent/blank `phase` falls back to legacy `status`: `"failed"` -> [Failed], `"skipped"` -> [Skipped],
         *   `"ok"` -> [Succeeded] if `quiet == true` else [LegacyRan], anything else -> [Unconfirmed].
         */
        fun resolve(
            phase: String?,
            status: String?,
            deliveryUnknown: Boolean = false,
            quiet: Boolean = false,
        ): ScheduledRunPhase {
            if (deliveryUnknown) return Unconfirmed
            val normalized = phase?.trim()?.takeIf { it.isNotEmpty() }
            if (normalized != null) {
                return when (normalized) {
                    WIRE_ACCEPTED -> Accepted
                    WIRE_RUNNING -> Running
                    WIRE_UNCONFIRMED -> Unconfirmed
                    WIRE_SUCCEEDED -> Succeeded
                    WIRE_FAILED -> Failed
                    WIRE_SKIPPED -> Skipped
                    else -> Unknown(normalized)
                }
            }
            return when (status?.trim()) {
                "failed" -> Failed
                "skipped" -> Skipped
                "ok" -> if (quiet) Succeeded else LegacyRan
                else -> Unconfirmed
            }
        }
    }
}

/**
 * Response envelope for `GET /api/v1/assistant/runs` (`docs/protocol/protocol.md`).
 *
 * Newer hubs emit [runStates] whenever any record is unresolved or has `delivery_unknown`, while keeping [runs]
 * restricted to legacy terminal records so older clients never misrender receipts as success.
 */
@Serializable
data class RunHistory(
    val runs: List<Run> = emptyList(),
    @SerialName("run_states") val runStates: List<Run>? = null,
) {
    /** Complete run list (newest first): prefers [runStates] when present, else falls back to legacy [runs]. */
    fun effectiveRuns(): List<Run> = runStates ?: runs
}

@Serializable
data class Run(
    val id: String = "",
    val kind: String = "",
    val title: String = "",
    val at: String? = null,
    val status: String = "",
    val error: String? = null,
    val manual: Boolean = false,
    @SerialName("session_id") val sessionId: String? = null,
    @SerialName("machine_id") val machineId: String? = null,
    /** The routine's or follow-up's id; one routine's history is the runs that carry it. */
    @SerialName("ref_id") val refId: String = "",
    /** When it was meant to run; [at] after this is how late it ran. */
    val due: String? = null,
    /** Execution evidence phase (`accepted`, `running`, `unconfirmed`, `succeeded`, `failed`, `skipped`); null on older hubs. */
    val phase: String? = null,
    /** True when delivery could not be confirmed (lost receipt); suppresses resend and renders as unconfirmed. */
    @SerialName("delivery_unknown") val deliveryUnknown: Boolean = false,
    /** Source conversation's machine ID when execution chat is not recorded. */
    @SerialName("origin_machine_id") val originMachineId: String? = null,
    /** Source conversation's session ID when execution chat is not recorded. */
    @SerialName("origin_session_id") val originSessionId: String? = null,
    /** True when the owner explicitly skipped this occurrence. */
    @SerialName("owner_skipped") val ownerSkipped: Boolean = false,
    /** True when the run ended cleanly with nothing to report (#20495); [summary] holds its one-line note. */
    val quiet: Boolean = false,
    /** Optional one-line summary for a quiet completion or outcome note. */
    val summary: String? = null,
    /** Optional fallback marker (`"legacy_task_execution"`). */
    @SerialName("compatibility_fallback") val compatibilityFallback: String? = null,
    /** Optional conversation routing mode (`"source"`, `"resumed"`, `"new"`). */
    val conversation: String? = null,
    /** Optional reason when a different conversation was selected. */
    @SerialName("conversation_reason") val conversationReason: String? = null,
    /** Optional resolved execution context snapshot for this run. */
    val execution: TaskExecution? = null,
) {
    /** Resolved execution phase; unknown future wire phases decode to [ScheduledRunPhase.Unknown], never [ScheduledRunPhase.Succeeded]. */
    val resolvedPhase: ScheduledRunPhase
        get() = ScheduledRunPhase.resolve(
            phase = phase,
            status = status,
            deliveryUnknown = deliveryUnknown,
            quiet = quiet,
        )
}

@Serializable
data class AssistantNotes(
    val notes: String? = null,
    @SerialName("notes_effective") val effective: String = "",
    @SerialName("machine_id") val machineId: String = "",
)

@Serializable
data class MemoryFile(
    val name: String = "",
    val content: String = "",
    @SerialName("updated_at") val updatedAt: String? = null,
    val card: MemoryCard? = null,
)

@Serializable
data class MemoryCard(
    val title: String,
    val body: String,
    val category: String? = null,
    val description: String? = null,
    val revision: String? = null,
    @SerialName("edit_metadata") val editMetadata: Boolean = false,
)

data class MemoryEdit(val revision: String, val title: String? = null, val category: String? = null, val body: String? = null)

/** What "New main chat" did: the conversation put away ([archived], empty when there was none) and whether any of it carries over. */
data class NewMainResult(val archived: String = "", val carried: Boolean = false)

/**
 * Current logical-conversation segment state (`GET /api/v1/assistant/conversations/{id}/segments?machine_id=...`,
 * feature `assistant_segments`).
 */
@Serializable
data class ConversationSwitchState(
    val enabled: Boolean = false,
    val epoch: Long = 0,
    @SerialName("supervision_required") val supervisionRequired: Boolean = false,
    @SerialName("direction_clear") val directionClear: Boolean = false,
)

/**
 * Turn-scoped direction clear request (`POST /api/v1/assistant/conversations/{id}/clear`,
 * hub feature `assistant_direction_clear`). Preserved across retries after an uncertain transport failure so the
 * hub handles replays idempotently.
 */
@Serializable
data class DirectionClearRequest(
    @SerialName("machine_id") val machineId: String,
    @SerialName("operation_id") val operationId: String,
    @SerialName("expected_epoch") val expectedEpoch: Long,
    @SerialName("confirmation_token") val confirmationToken: String? = null,
)

/** Durable switch lifecycle phase reported by a direction clear receipt (`assistantwire.DirectionClearPhase`). */
@Serializable(with = DirectionClearPhaseSerializer::class)
sealed interface DirectionClearPhase {
    val raw: String

    data object Preparing : DirectionClearPhase { override val raw: String = "preparing" }
    data object Prepared : DirectionClearPhase { override val raw: String = "prepared" }
    data object Active : DirectionClearPhase { override val raw: String = "active" }
    data object Accepted : DirectionClearPhase { override val raw: String = "accepted" }
    data object Rejected : DirectionClearPhase { override val raw: String = "rejected" }
    data object InDoubt : DirectionClearPhase { override val raw: String = "in_doubt" }

    /** A phase value this client does not know, preserved with its exact wire string. */
    data class Unknown(override val raw: String) : DirectionClearPhase

    companion object {
        val ALL: List<DirectionClearPhase> = listOf(Preparing, Prepared, Active, Accepted, Rejected, InDoubt)

        fun of(raw: String): DirectionClearPhase = when (raw) {
            "preparing" -> Preparing
            "prepared" -> Prepared
            "active" -> Active
            "accepted" -> Accepted
            "rejected" -> Rejected
            "in_doubt" -> InDoubt
            else -> Unknown(raw)
        }
    }
}

object DirectionClearPhaseSerializer : KSerializer<DirectionClearPhase> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.DirectionClearPhase", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): DirectionClearPhase = DirectionClearPhase.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: DirectionClearPhase) = encoder.encodeString(value.raw)
}

/** Observed physical session status reported by the node in a direction clear refusal (`assistantwire.DirectionClearTurnStatus`). */
@Serializable(with = DirectionClearTurnStatusSerializer::class)
sealed interface DirectionClearTurnStatus {
    val raw: String

    data object Idle : DirectionClearTurnStatus { override val raw: String = "idle" }
    data object Working : DirectionClearTurnStatus { override val raw: String = "working" }
    data object Blocked : DirectionClearTurnStatus { override val raw: String = "blocked" }
    data object Done : DirectionClearTurnStatus { override val raw: String = "done" }
    data object Interrupted : DirectionClearTurnStatus { override val raw: String = "interrupted" }
    data object Offline : DirectionClearTurnStatus { override val raw: String = "offline" }

    /** A status value this client does not know, preserved with its exact wire string. */
    data class Unknown(override val raw: String) : DirectionClearTurnStatus

    companion object {
        val ALL: List<DirectionClearTurnStatus> = listOf(Idle, Working, Blocked, Done, Interrupted, Offline)

        fun of(raw: String): DirectionClearTurnStatus = when (raw) {
            "idle" -> Idle
            "working" -> Working
            "blocked" -> Blocked
            "done" -> Done
            "interrupted" -> Interrupted
            "offline" -> Offline
            else -> Unknown(raw)
        }
    }
}

object DirectionClearTurnStatusSerializer : KSerializer<DirectionClearTurnStatus> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.DirectionClearTurnStatus", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): DirectionClearTurnStatus = DirectionClearTurnStatus.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: DirectionClearTurnStatus) = encoder.encodeString(value.raw)
}

/** Structured turn-level refusal reason reported inside [DirectionClearTurn] (`assistantwire.SegmentTurnRefusal`). */
@Serializable(with = DirectionClearTurnReasonSerializer::class)
sealed interface DirectionClearTurnReason {
    val raw: String

    data object TurnChanged : DirectionClearTurnReason { override val raw: String = "segment_turn_changed" }
    data object TurnUnverified : DirectionClearTurnReason { override val raw: String = "segment_turn_unverified" }
    data object ConfirmationExpired : DirectionClearTurnReason { override val raw: String = "segment_confirmation_expired" }
    data object InteractionPending : DirectionClearTurnReason { override val raw: String = "segment_interaction_pending" }
    data object BackgroundWork : DirectionClearTurnReason { override val raw: String = "segment_background_work" }
    data object Busy : DirectionClearTurnReason { override val raw: String = "busy" }
    data object InterruptUnconfirmed : DirectionClearTurnReason { override val raw: String = "segment_interrupt_unconfirmed" }

    /** A reason value this client does not know, preserved with its exact wire string. */
    data class Unknown(override val raw: String) : DirectionClearTurnReason

    companion object {
        val ALL: List<DirectionClearTurnReason> = listOf(
            TurnChanged,
            TurnUnverified,
            ConfirmationExpired,
            InteractionPending,
            BackgroundWork,
            Busy,
            InterruptUnconfirmed,
        )

        fun of(raw: String): DirectionClearTurnReason = when (raw) {
            "segment_turn_changed" -> TurnChanged
            "segment_turn_unverified" -> TurnUnverified
            "segment_confirmation_expired" -> ConfirmationExpired
            "segment_interaction_pending" -> InteractionPending
            "segment_background_work" -> BackgroundWork
            "busy" -> Busy
            "segment_interrupt_unconfirmed" -> InterruptUnconfirmed
            else -> Unknown(raw)
        }
    }
}

object DirectionClearTurnReasonSerializer : KSerializer<DirectionClearTurnReason> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.DirectionClearTurnReason", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): DirectionClearTurnReason = DirectionClearTurnReason.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: DirectionClearTurnReason) = encoder.encodeString(value.raw)
}

/** Closed set of HTTP 409 refusal codes returned by `POST /api/v1/assistant/conversations/{id}/clear`. */
@Serializable(with = DirectionClearRefusalCodeSerializer::class)
sealed interface DirectionClearRefusalCode {
    val raw: String

    data object ConfirmationRequired : DirectionClearRefusalCode { override val raw: String = "segment_confirmation_required" }
    data object ConfirmationExpired : DirectionClearRefusalCode { override val raw: String = "segment_confirmation_expired" }
    data object TurnChanged : DirectionClearRefusalCode { override val raw: String = "segment_turn_changed" }
    data object TurnUnverified : DirectionClearRefusalCode { override val raw: String = "segment_turn_unverified" }
    data object InteractionPending : DirectionClearRefusalCode { override val raw: String = "segment_interaction_pending" }
    data object BackgroundWork : DirectionClearRefusalCode { override val raw: String = "segment_background_work" }
    data object Busy : DirectionClearRefusalCode { override val raw: String = "busy" }
    data object InterruptUnconfirmed : DirectionClearRefusalCode { override val raw: String = "segment_interrupt_unconfirmed" }
    data object EpochChanged : DirectionClearRefusalCode { override val raw: String = "segment_clear_epoch_changed" }
    data object Unsupported : DirectionClearRefusalCode { override val raw: String = "segment_clear_unsupported" }
    data object Ineligible : DirectionClearRefusalCode { override val raw: String = "segment_clear_ineligible" }
    data object Unavailable : DirectionClearRefusalCode { override val raw: String = "segment_clear_unavailable" }
    data object NotLoggedIn : DirectionClearRefusalCode { override val raw: String = "segment_clear_not_logged_in" }

    /** A refusal code from a newer hub this client does not know, preserved with its exact wire string. */
    data class Unknown(override val raw: String) : DirectionClearRefusalCode

    companion object {
        val ALL: List<DirectionClearRefusalCode> = listOf(
            ConfirmationRequired,
            ConfirmationExpired,
            TurnChanged,
            TurnUnverified,
            InteractionPending,
            BackgroundWork,
            Busy,
            InterruptUnconfirmed,
            EpochChanged,
            Unsupported,
            Ineligible,
            Unavailable,
            NotLoggedIn,
        )

        fun of(raw: String): DirectionClearRefusalCode = when (raw) {
            "segment_confirmation_required" -> ConfirmationRequired
            "segment_confirmation_expired" -> ConfirmationExpired
            "segment_turn_changed" -> TurnChanged
            "segment_turn_unverified" -> TurnUnverified
            "segment_interaction_pending" -> InteractionPending
            "segment_background_work" -> BackgroundWork
            "busy" -> Busy
            "segment_interrupt_unconfirmed" -> InterruptUnconfirmed
            "segment_clear_epoch_changed" -> EpochChanged
            "segment_clear_unsupported" -> Unsupported
            "segment_clear_ineligible" -> Ineligible
            "segment_clear_unavailable" -> Unavailable
            "segment_clear_not_logged_in" -> NotLoggedIn
            else -> Unknown(raw)
        }
    }
}

object DirectionClearRefusalCodeSerializer : KSerializer<DirectionClearRefusalCode> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.DirectionClearRefusalCode", PrimitiveKind.STRING)

    override fun deserialize(decoder: Decoder): DirectionClearRefusalCode = DirectionClearRefusalCode.of(decoder.decodeString())

    override fun serialize(encoder: Encoder, value: DirectionClearRefusalCode) = encoder.encodeString(value.raw)
}

/** Current physical turn state reported by the node in a direction clear refusal. */
@Serializable
data class DirectionClearTurn(
    val status: DirectionClearTurnStatus = DirectionClearTurnStatus.Unknown(""),
    @SerialName("turn_id") val turnId: String = "",
    @SerialName("expires_at") val expiresAt: String = "",
    val reason: DirectionClearTurnReason? = null,
)

/** Receipt from `POST /api/v1/assistant/conversations/{id}/clear` (HTTP 200 accepted or HTTP 202 in progress). */
@Serializable
data class DirectionClearReceipt(
    @SerialName("operation_id") val operationId: String = "",
    val epoch: Long = 0,
    val phase: DirectionClearPhase = DirectionClearPhase.Unknown(""),
    val history: String = "",
    @SerialName("clear_floor_at") val clearFloorAt: String = "",
    @SerialName("clear_floor_seq") val clearFloorSeq: Int? = null,
)

/** Refusal payload from `POST /api/v1/assistant/conversations/{id}/clear` (HTTP 409). */
@Serializable
data class DirectionClearRefusal(
    @SerialName("operation_id") val operationId: String = "",
    val epoch: Long = 0,
    val code: DirectionClearRefusalCode = DirectionClearRefusalCode.Unknown(""),
    val message: String = "",
    val error: String = "",
    val state: DirectionClearTurn? = null,
    @SerialName("confirmation_token") val confirmationToken: String = "",
) {
    /** Hub-authored message text, preferring `message` over fallback `error`. */
    val displayMessage: String get() = message.trim().ifEmpty { error.trim() }
}

/** Structured outcome of `POST /api/v1/assistant/conversations/{id}/clear`. */
sealed interface DirectionClearAnswer {
    data class Receipt(val status: Int, val receipt: DirectionClearReceipt) : DirectionClearAnswer
    data class Refused(val refusal: DirectionClearRefusal) : DirectionClearAnswer
}

/**
 * Explicit logical-conversation switch request (`POST /api/v1/assistant/conversations/{id}/switch`,
 * feature `assistant_segments`). Preserved across retries after an uncertain failure so the hub handles replays
 * idempotently.
 */
@Serializable
data class ConversationSwitchRequest(
    @SerialName("operation_id") val operationId: String,
    @SerialName("expected_epoch") val expectedEpoch: Long,
    @SerialName("source_machine_id") val sourceMachineId: String,
    @SerialName("machine_id") val machineId: String,
    val launcher: String,
    val model: String? = null,
    val effort: String? = null,
    @SerialName("permission_mode") val permissionMode: String? = null,
)

/** The hub refused an assistant action (409 with a `code`); [message] is the hub's own words, fit to show as they are. */
class AssistantRefused(val code: String, message: String) : Exception(message)

/** Thrown when an older hub does not support skipping a scheduled task's next run (404 / 405 / 501). */
class ScheduleSkipUnsupportedException(message: String = "Skip next run unavailable") : Exception(message)

/** Thrown when a scheduled task's skip target changed before the hub applied the request (409 `schedule_skip_changed`). */
class ScheduleSkipConflictException(message: String = "Schedule changed") : Exception(message)

/** Thrown when an older hub does not serve `/api/v1/assistant/watches` (404 / 405 / 501). */
class ExternalWatchesUnsupportedException(message: String = "Watching for you unavailable") : Exception(message)

/** Thrown when this device does not have full access to view or manage watches (403). */
class ExternalWatchesForbiddenException(message: String = "Needs full access") : Exception(message)

/** Thrown when pausing a one-time watch that has already triggered (409 `watch_already_completed`). */
class ExternalWatchAlreadyCompletedException(message: String = "This one-time watch has already triggered.") : Exception(message)

/** Thrown when a watch mutation targets an id that no longer exists on the hub (404 `watch_not_found`). */
class ExternalWatchNotFoundException(message: String = "Watch not found") : Exception(message)

/** One skill as the assistant's machine lists it: a directory with SKILL.md; [source] is `user` or `builtin`. */
@Serializable
data class AgentSkill(val name: String = "", val description: String? = null, val source: String = "user") {
    val builtin: Boolean get() = source == "builtin"
}

/** GET /api/v1/skills: the machine that runs the assistant and its skills. */
@Serializable
data class AssistantSkills(
    @SerialName("machine_id") val machineId: String = "",
    val machine: String? = null,
    val skills: List<AgentSkill> = emptyList(),
)
