package persona.android.di

import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.domain.fleet.FleetSummary
import persona.feature.agents.AgentsDraftSource
import persona.feature.agents.AgentsOperationsBindings
import persona.feature.agents.AgentsWiringState
import persona.feature.chat.ChatAppBindings
import persona.core.inbox.InboxRecord
import persona.core.inbox.InboxSnapshot
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.*
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import java.io.File

internal fun acknowledgeGroupNotify(deliveryId: String, connection: (String?) -> HubConnection?): Boolean =
    connection(GroupKeys.namespaceOf(deliveryId))?.acknowledgeNotify(GroupKeys.raw(deliveryId)) ?: false

/**
 * Moves one group's values between its own plain machine ids (what its hubs, data and repositories use) and the ids
 * the merged lists show (GroupKeys: `~<group id>` on every group but the primary one). A null [namespace] is the
 * primary group: every function is then the identity and every wrapper below returns its argument unchanged.
 */
internal class GroupNames(val namespace: String?) {
    val plain: Boolean get() = namespace == null

    fun machineId(raw: String) = GroupKeys.machine(raw, namespace)
    fun key(raw: SessionKey) = GroupKeys.key(raw, namespace)
    fun path(raw: String) = GroupKeys.path(raw, namespace)

    /** Whether a merged-list machine id belongs to this group. */
    fun owns(machineId: String) = GroupKeys.namespaceOf(machineId) == namespace

    fun machine(value: Machine) = if (plain) value else value.copy(id = machineId(value.id), name = value.name.ifEmpty { value.id })
    fun session(value: Session) = if (plain) value else value.copy(
        machineId = machineId(value.machineId),
        parentMachineId = value.parentMachineId?.takeIf(String::isNotBlank)?.let(::machineId),
        foldedUnderMachineId = value.foldedUnderMachineId?.takeIf(String::isNotBlank)?.let(::machineId),
    )
    /** Interaction ids are the hub's own and two hubs can use the same one: other groups' carry the suffix too. */
    fun interactionId(raw: String) = GroupKeys.machine(raw, namespace)
    fun interaction(value: Interaction) = if (plain) value else value.copy(
        id = interactionId(value.id),
        machineId = machineId(value.machineId),
        foldedUnderMachineId = value.foldedUnderMachineId?.takeIf(String::isNotBlank)?.let(::machineId),
    )
    fun rawInteraction(value: Interaction) = if (plain) value else value.copy(
        id = GroupKeys.raw(value.id),
        machineId = rawMachine(value.machineId),
        foldedUnderMachineId = value.foldedUnderMachineId?.takeIf(String::isNotBlank)?.let(::rawMachine),
    )
    fun fleet(value: FleetState) = if (plain) value else value.copy(items = value.items.map { item ->
        // The id is "machine/session": FleetSummary.key opens and answers by its machine part.
        item.copy(id = path(item.id), interaction = item.interaction?.let(::interactionId))
    })
    fun outbox(value: OutboxMessage) = if (plain) value else value.copy(session = key(value.session))
    fun receipt(value: MessageSendReceipt) = if (plain) value else value.copy(session = key(value.session))
    fun draftKey(value: DraftKey) = if (plain || value !is DraftKey.Chat) value else DraftKey.Chat(key(value.session))
    fun draft(value: DraftSnapshot) = if (plain) value else value.copy(key = draftKey(value.key))
    fun metrics(value: MachineMetrics) = if (plain) value else value.copy(machineId = machineId(value.machineId))

    fun preferences(value: HubPreferencesSnapshot) = if (plain) value else HubPreferencesSnapshot(
        preferenceSet(value.pins), preferenceSet(value.mutes), value.seen.mapKeys { path(it.key) })
    fun preferenceSet(value: HubPreferenceSet) = if (plain) value else
        HubPreferenceSet(value.spaces.map(::path), value.sessions.map(::path), value.allowed.mapTo(LinkedHashSet(), ::path))
    fun operationPreferences(value: AgentOperationPreferences) = if (plain) value else
        AgentOperationPreferences(value.spaces.map(::path), value.sessions.map(::path), value.allowed.mapTo(LinkedHashSet(), ::path))

    fun event(value: ServerEvent): ServerEvent = if (plain) value else when (value) {
        is MessageSendStateEvent -> value.copy(machineId = machineId(value.machineId))
        is ItemsEvent -> value.copy(machineId = machineId(value.machineId))
        is SessionsEvent -> value.copy(machineId = machineId(value.machineId), sessions = value.sessions.map(::session))
        is SessionRowEvent -> value.copy(session = session(value.session))
        is MachinesEvent -> value.copy(machines = value.machines.map(::machine))
        is RevsEvent -> value.copy(machineId = machineId(value.machineId))
        is InteractionEvent -> value.copy(interaction = interaction(value.interaction))
        is InteractionResolvedEvent -> value.copy(id = interactionId(value.id))
        is InteractionReansweredEvent -> value.copy(id = interactionId(value.id))
        is NotifyEvent -> value.copy(machineId = machineId(value.machineId), interactionId = value.interactionId?.let(::interactionId),
            id = value.id?.let(::interactionId), deliveryId = value.deliveryId?.let(::interactionId))
        is FleetEvent -> value.copy(fleet = fleet(value.fleet))
        is DeltaEvent -> value.copy(machineId = machineId(value.machineId))
        is ScreenEvent -> value.copy(machineId = machineId(value.machineId))
        is HookEvent -> value.copy(machineId = machineId(value.machineId))
        is TerminalEvent -> value.copy(machineId = machineId(value.machineId))
        is TerminalControlEvent -> value.copy(machineId = machineId(value.machineId))
        is ErrorEvent -> value.copy(machineId = value.machineId?.let(::machineId))
        else -> value
    }

    // Plain values for the group's own services. Ids of another group never reach them (the facades route by suffix).
    fun raw(key: SessionKey) = GroupKeys.rawKey(key)
    fun rawMachine(machineId: String) = GroupKeys.raw(machineId)
    fun rawSession(value: Session) = if (plain) value else value.copy(
        machineId = GroupKeys.raw(value.machineId),
        parentMachineId = value.parentMachineId?.takeIf(String::isNotBlank)?.let(::rawMachine),
        foldedUnderMachineId = value.foldedUnderMachineId?.takeIf(String::isNotBlank)?.let(::rawMachine),
    )
    fun rawDraftKey(value: DraftKey) = if (plain || value !is DraftKey.Chat) value else DraftKey.Chat(raw(value.session))
    fun rawDraft(value: DraftSnapshot) = if (plain) value else value.copy(key = rawDraftKey(value.key))
    fun rawOperationPreferences(value: AgentOperationPreferences) = if (plain) value else
        AgentOperationPreferences(value.spaces.map(GroupKeys::rawPath), value.sessions.map(GroupKeys::rawPath),
            value.allowed.mapTo(LinkedHashSet(), GroupKeys::rawPath))
}

internal fun <T, R> StateFlow<T>.mapIn(scope: CoroutineScope, transform: (T) -> R): StateFlow<R> =
    map(transform).stateIn(scope, SharingStarted.Eagerly, transform(value))

/** A group's chat bindings as the merged chat pages use them. */
internal fun ChatAppBindings.inGroup(names: GroupNames): ChatAppBindings {
    if (names.plain) return this
    val source = this
    return copy(
        drafts = drafts.inGroup(names),
        connection = connection.inGroup(names, coroutineScope),
        actions = actions.inGroup(names),
        composer = composer.inGroup(names, coroutineScope),
        recovery = recovery.inGroup(names),
        assistantManagement = assistantManagement.inGroup(names),
        mainSender = mainSender.inGroup(names, coroutineScope),
        files = files?.inGroup(names),
        draftVersions = { key -> source.draftVersions(names.raw(key)) },
        ports = ports?.inGroup(names),
        // The model panel also uses this provider to read launcher and model lists.
        worktrees = worktrees?.let { provider ->
            val lock = Any()
            var previous: AgentCreationService? = null
            var grouped: AgentCreationService? = null
            val resolve: () -> AgentCreationService? = {
                synchronized(lock) {
                    val service = provider()
                    if (service !== previous) {
                        grouped = service?.inGroup(names)
                        previous = service
                    }
                    grouped
                }
            }
            resolve
        },
        agentShares = agentShares?.inGroup(names),
        review = review?.inGroup(names),
        skillCatalog = skillCatalog?.inGroup(names),
        swarmBoard = swarmBoard?.inGroup(names),
        artifacts = artifacts?.inGroup(names),
    )
}

internal fun AgentSharesProvider.inGroup(names: GroupNames): AgentSharesProvider {
    if (names.plain) return this
    val provider = this
    return object : AgentSharesProvider {
        override fun forSession(session: SessionKey, manager: String): AgentShares =
            forSession(session, manager, ShareTargetKind.Agent)

        override fun forSession(session: SessionKey, manager: String, kind: ShareTargetKind): AgentShares {
            if (GroupKeys.namespaceOf(session.machineId) != names.namespace) throw AgentShareFailure("session_conflict")
            val api = provider.forSession(names.raw(session), manager, kind)
            return object : AgentShares by api {
                override suspend fun create(request: ShareCreateRequest): ShareCreated {
                    if (request.machine != session.machineId || request.sessionId != session.sessionId) {
                        throw AgentShareFailure("session_conflict")
                    }
                    return api.create(request.copy(machine = names.rawMachine(request.machine)))
                }
            }
        }
    }
}

internal fun SkillCatalogApi.inGroup(names: GroupNames): SkillCatalogApi {
    if (names.plain) return this
    val source = this
    return object : SkillCatalogApi {
        override suspend fun sessionSkills(machineId: String, sessionId: String): SkillCatalogResponse? =
            source.sessionSkills(names.rawMachine(machineId), sessionId)

        override suspend fun assistantSkills(
            machineId: String,
            sessionId: String?,
            launcher: String?,
            manager: String?,
        ): SkillCatalogResponse? =
            source.assistantSkills(names.rawMachine(machineId), sessionId, launcher, manager)
    }
}

internal fun SwarmBoardApi.inGroup(names: GroupNames): SwarmBoardApi {
    if (names.plain) return this
    val source = this
    fun translateResult(result: SwarmBoardReadResult): SwarmBoardReadResult = when (result) {
        is SwarmBoardReadResult.Loaded -> {
            val board = result.board
            SwarmBoardReadResult.Loaded(
                board.copy(
                    machineId = board.machineId?.takeIf(String::isNotBlank)?.let(names::machineId),
                    members = board.members.map { member ->
                        member.copy(
                            machineId = member.machineId?.takeIf(String::isNotBlank)?.let(names::machineId),
                        )
                    },
                ),
            )
        }
        else -> result
    }
    return object : SwarmBoardApi {
        override suspend fun sessionSwarm(
            session: SessionKey,
            sinceSeq: Long,
            limit: Int?,
            summary: Boolean,
        ): SwarmBoardReadResult =
            translateResult(source.sessionSwarm(names.raw(session), sinceSeq, limit, summary))

        override suspend fun assistantSwarm(
            conversationId: String,
            machineId: String?,
            manager: String?,
            sinceSeq: Long,
            limit: Int?,
            summary: Boolean,
        ): SwarmBoardReadResult =
            translateResult(
                source.assistantSwarm(
                    conversationId = conversationId,
                    machineId = machineId?.takeIf(String::isNotBlank)?.let(names::rawMachine),
                    manager = manager,
                    sinceSeq = sinceSeq,
                    limit = limit,
                    summary = summary,
                ),
            )
    }
}

internal fun ArtifactsApi.inGroup(names: GroupNames): ArtifactsApi {
    if (names.plain) return this
    val source = this
    fun translateArtifact(a: Artifact): Artifact = a.copy(
        sourceMachineId = a.sourceMachineId?.takeIf(String::isNotBlank)?.let(names::machineId),
        autoUpdateMachineId = a.autoUpdateMachineId?.takeIf(String::isNotBlank)?.let(names::machineId),
    )
    fun translateDraft(d: ArtifactDraft): ArtifactDraft = d.copy(
        sourceMachineId = d.sourceMachineId?.takeIf(String::isNotBlank)?.let(names::machineId),
    )
    return object : ArtifactsApi {
        override suspend fun getConfig() = source.getConfig()
        override suspend fun listArtifacts() = source.listArtifacts().let { res ->
            res.copy(artifacts = res.artifacts.map(::translateArtifact))
        }
        override suspend fun getArtifactLink(id: String) = source.getArtifactLink(id)
        override suspend fun mintPreviewToken(id: String) = source.mintPreviewToken(id)
        override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest) =
            translateArtifact(source.updateArtifact(id, patch))
        override suspend fun listVersions(id: String) = source.listVersions(id)
        override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long) =
            translateArtifact(source.restoreVersion(id, version, expectedRevision))
        override suspend fun revokeArtifact(id: String, expectedRevision: Long) =
            translateArtifact(source.revokeArtifact(id, expectedRevision))
        override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int) =
            translateArtifact(source.republishArtifact(id, expectedRevision, expiresInDays))
        override suspend fun listDrafts() = source.listDrafts().map(::translateDraft)
        override suspend fun getDraft(draftId: String) = source.getDraft(draftId).let { res ->
            res.copy(draft = translateDraft(res.draft))
        }
        override suspend fun createDraftJson(request: ArtifactDraftJsonRequest) =
            source.createDraftJson(request).let { res -> res.copy(draft = translateDraft(res.draft)) }
        override suspend fun createDraftUpload(
            bytes: ByteArray,
            contentType: String,
            title: String,
            summary: String?,
            networkLevel: ArtifactNetworkLevel?,
            allowDownloads: Boolean?,
            expiresInDays: Int?,
            targetArtifactId: String?,
            draftId: String?,
        ) = source.createDraftUpload(
            bytes = bytes,
            contentType = contentType,
            title = title,
            summary = summary,
            networkLevel = networkLevel,
            allowDownloads = allowDownloads,
            expiresInDays = expiresInDays,
            targetArtifactId = targetArtifactId,
            draftId = draftId,
        ).let { res -> res.copy(draft = translateDraft(res.draft)) }
        override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest) =
            translateArtifact(source.publishDraft(draftId, request))
        override suspend fun declineDraft(draftId: String, expectedRevision: Long) =
            translateDraft(source.declineDraft(draftId, expectedRevision))
        override suspend fun mintOwnerSession(artifactId: String) = source.mintOwnerSession(artifactId)
        override suspend fun revokeAllOwnerSessions(): ArtifactOwnerSessionsRevokeAllResponse =
            source.revokeAllOwnerSessions()
        override suspend fun permanentDeleteArtifact(
            id: String,
            expectedRevision: Long,
        ): ArtifactPermanentDeleteResponse = source.permanentDeleteArtifact(id, expectedRevision)
        override suspend fun listArtifactState(
            id: String,
            scope: ArtifactStateScope,
            prefix: String?,
            limit: Int?,
            cursor: String?,
            includeValues: Boolean,
        ): ArtifactStateListResponse =
            source.listArtifactState(id, scope, prefix, limit, cursor, includeValues)
        override suspend fun getArtifactStateItem(
            id: String,
            scope: ArtifactStateScope,
            key: String,
        ): ArtifactStateItem = source.getArtifactStateItem(id, scope, key)
        override suspend fun deleteArtifactStateItem(
            id: String,
            scope: ArtifactStateScope,
            key: String,
            ifMatchRevision: Long?,
        ): Boolean = source.deleteArtifactStateItem(id, scope, key, ifMatchRevision)
        override suspend fun clearArtifactState(
            id: String,
            scope: ArtifactStateScopeTarget,
        ): Int = source.clearArtifactState(id, scope)
        override suspend fun exportArtifactState(
            id: String,
            scope: ArtifactStateScopeTarget,
        ): ArtifactStateExportResult = source.exportArtifactState(id, scope)
    }
}

internal fun DraftRepository.inGroup(names: GroupNames): DraftRepository {
    if (names.plain) return this
    val source = this
    return object : DraftRepository {
        override val structured get() = source.structured
        override fun observe(key: DraftKey) = source.observe(names.rawDraftKey(key)).map(names::draft)
        override suspend fun read(key: DraftKey) = names.draft(source.read(names.rawDraftKey(key)))
        override suspend fun save(key: DraftKey, text: String, expectedVersion: Long) =
            names.draft(source.save(names.rawDraftKey(key), text, expectedVersion))
        override suspend fun save(key: DraftKey, text: String, expectedVersion: Long,
            attachments: List<DraftAttachment>, sessionVersion: DraftSessionVersion?) =
            names.draft(source.save(names.rawDraftKey(key), text, expectedVersion, attachments, sessionVersion))
        override suspend fun save(key: DraftKey, text: String, expectedVersion: Long,
            attachments: List<DraftAttachment>, sessionVersion: DraftSessionVersion?, hasPickedSavedPrompt: Boolean) =
            names.draft(source.save(names.rawDraftKey(key), text, expectedVersion, attachments, sessionVersion, hasPickedSavedPrompt))
    }
}

internal fun HubConnection.inGroup(names: GroupNames, scope: CoroutineScope): HubConnection {
    if (names.plain) return this
    val source = this
    return object : HubConnection {
        override val state = source.state
        override val currentHello = source.currentHello
        override val resumed get() = source.resumed
        override val events: SharedFlow<ServerEvent> = source.events.map(names::event)
            .shareIn(scope, SharingStarted.WhileSubscribed())
        override fun reconnect() = source.reconnect()
        override fun send(message: JsonObject) = source.send(message)
    }
}

/**
 * A group's terminal as the merged pages use it: keys lose the suffix on the way to its hub (a `pane:` address passes
 * as it is), its stream comes back in merged ids, and its connection and features are that hub's own.
 */
internal fun TerminalTransport.inGroup(names: GroupNames): TerminalTransport {
    if (names.plain) return this
    val source = this
    return object : TerminalTransport {
        override val connection = source.connection
        override val features = source.features
        override val events = source.events.map(names::event)
        override fun subscribe(key: SessionKey, epoch: String?, after: Int, size: TerminalSize?, takeover: Boolean) =
            source.subscribe(names.raw(key), epoch, after, size, takeover)
        override fun subscribeFit(key: SessionKey, epoch: String?, after: Int, size: TerminalSize, takeover: Boolean) =
            source.subscribeFit(names.raw(key), epoch, after, size, takeover)
        override fun unsubscribe(key: SessionKey) = source.unsubscribe(names.raw(key))
        override fun input(key: SessionKey, text: String, size: TerminalSize?, scroll: Int, at: TerminalCellPosition?, click: TerminalCellPosition?) =
            source.input(names.raw(key), text, size, scroll, at, click)
        override suspend fun screen(key: SessionKey) = source.screen(names.raw(key))
        override suspend fun keys(key: SessionKey, keys: List<String>, text: String) = source.keys(names.raw(key), keys, text)
    }
}

internal fun ChatActions.inGroup(names: GroupNames): ChatActions {
    if (names.plain) return this
    val source = this
    return object : ChatActions {
        override suspend fun isMuted(session: Session) = source.isMuted(names.rawSession(session))
        override suspend fun execute(session: Session, action: ChatAction) = source.execute(names.rawSession(session), action)
        override suspend fun verify(session: Session, action: ChatAction) = source.verify(names.rawSession(session), action)
        override suspend fun continueStart(session: Session, choice: String) =
            names.session(source.continueStart(names.rawSession(session), choice))
        override suspend fun editQueue(session: Session, keep: List<Int>) = source.editQueue(names.rawSession(session), keep)
        override suspend fun sendQueuedNow(session: Session) = source.sendQueuedNow(names.rawSession(session))
        override suspend fun retryUndelivered(session: Session, messageId: String) =
            source.retryUndelivered(names.rawSession(session), messageId)
        override suspend fun deleteUndelivered(session: Session, messageId: String) =
            source.deleteUndelivered(names.rawSession(session), messageId)
        override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) =
            source.stopBackgroundAndSendUndelivered(names.rawSession(session), messageId)
        override suspend fun info(session: Session) = source.info(names.rawSession(session))
        override suspend fun completeRow(session: Session) = source.completeRow(names.rawSession(session))?.let(names::session)
        override suspend fun completeRow(session: Session, includeArchived: Boolean) =
            source.completeRow(names.rawSession(session), includeArchived)?.let(names::session)
        override suspend fun childRows(session: Session) = source.childRows(names.rawSession(session)).map(names::session)
        override suspend fun childPage(session: Session, since: String?): SessionListPage {
            val page = source.childPage(names.rawSession(session), since)
            return page.copy(sessions = page.sessions.map(names::session), remove = page.remove.map { encoded ->
                val key = JsonCodec.decodeFromString<List<String>>(encoded)
                require(key.size == 2) { "Invalid session removal key" }
                JsonCodec.encodeToString(listOf(names.machineId(key[0]), key[1]))
            })
        }
        override suspend fun interactionHistory(session: Session) = source.interactionHistory(names.rawSession(session))
            .map { it.copy(interaction = names.interaction(it.interaction)) }
        override suspend fun standingAuthorizations(session: Session) = source.standingAuthorizations(names.rawSession(session))?.let { list ->
            list.translateMachines(names)
        }
        override suspend fun revokeStandingAuthorization(session: Session, id: String) =
            source.revokeStandingAuthorization(names.rawSession(session), id)
        override suspend fun restoreModel(session: Session) = source.restoreModel(names.rawSession(session))
        override suspend fun catalogPrices(ids: List<String>) = source.catalogPrices(ids)
        override suspend fun fork(session: Session, atItemId: String) = source.fork(names.rawSession(session), atItemId)
        override suspend fun privateOutbox(session: Session, command: OutboxCommand) =
            source.privateOutbox(names.rawSession(session), command)
        override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore) = source.rewind(names.rawSession(session), target, restore)
        override suspend fun sendEditedMessage(
            session: Session,
            text: String,
            clientMessageId: String,
            editGroupId: String?,
            reuseImagesFromItemId: String?,
            clearDraft: String?,
        ) = source.sendEditedMessage(
            names.rawSession(session), text, clientMessageId, editGroupId, reuseImagesFromItemId, clearDraft,
        )
        override suspend fun codexTakeoverInfo(session: Session) = source.codexTakeoverInfo(names.rawSession(session))
        override suspend fun codexTakeover(session: Session, token: String, confirmStop: Boolean) =
            names.session(source.codexTakeover(names.rawSession(session), token, confirmStop))
        override suspend fun startCodexContinuation(session: Session, info: CodexTakeoverInfo, operationId: String) =
            when (val r = source.startCodexContinuation(names.rawSession(session), info, operationId)) {
                is AgentStartResult.Created -> AgentStartResult.Created(names.session(r.session))
                else -> r
            }
        override suspend fun codexContinuationOperation(session: Session, operationId: String) =
            when (val r = source.codexContinuationOperation(names.rawSession(session), operationId)) {
                is AgentStartResult.Created -> AgentStartResult.Created(names.session(r.session))
                else -> r
            }
        override suspend fun questionReads(session: SessionKey) = source.questionReads(names.raw(session))
        override suspend fun markQuestionsRead(session: SessionKey, ids: List<String>) =
            source.markQuestionsRead(names.raw(session), ids)
    }
}

internal fun ChatComposerService.inGroup(names: GroupNames, scope: CoroutineScope): ChatComposerService {
    if (names.plain) return this
    val source = this
    fun delivery(value: ComposerDelivery) = value.copy(refusal = value.refusal?.let { it.copy(session = names.key(it.session)) })
    return object : ChatComposerService {
        override val deliveries = source.deliveries.mapIn(scope) { map -> map.mapValues { delivery(it.value) } }
        override suspend fun upload(session: SessionKey, name: String, file: File) = source.upload(names.raw(session), name, file)
        override suspend fun upload(session: SessionKey, name: String, file: File, destination: String) =
            source.upload(names.raw(session), name, file, destination)
        override suspend fun interrupt(session: SessionKey) = source.interrupt(names.raw(session))
        override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) =
            delivery(source.retryRefused(clientMessageId, clearDraft))
    }
}

internal fun ChatRecoveryService.inGroup(names: GroupNames): ChatRecoveryService {
    if (names.plain) return this
    val source = this
    return object : ChatRecoveryService {
        override suspend fun resume(session: Session) = when (val result = source.resume(names.rawSession(session))) {
            is ChatRecoveryResult.Restored -> ChatRecoveryResult.Restored(names.key(result.session))
            else -> result
        }
        override suspend fun reconnect(machineId: String) = source.reconnect(names.rawMachine(machineId))
    }
}

/** One group's machine management as the merged pages use it: plain ids to its hub, the machine it returns suffixed. */
internal fun MachineManagement.inGroup(names: GroupNames): MachineManagement {
    if (names.plain) return this
    val source = this
    return object : MachineManagement {
        override suspend fun launchers(machineId: String) = source.launchers(names.rawMachine(machineId))
        // The machine that read it comes back in the merged ids the pages look machines up by.
        override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) =
            source.launcherQuota(names.rawMachine(machineId), name, refresh).let { a -> a.copy(machine = a.machine?.takeIf { it.isNotBlank() }?.let(names::machineId)) }
        override suspend fun reconnect(machineId: String) = source.reconnect(names.rawMachine(machineId))
        override suspend fun startLinkSwitch(machineId: String) = source.startLinkSwitch(names.rawMachine(machineId))
        override suspend fun rename(machineId: String, name: String) = source.rename(names.rawMachine(machineId), name)
        override suspend fun remove(machineId: String) = source.remove(names.rawMachine(machineId))
        override suspend fun deploy(machineId: String) = source.deploy(names.rawMachine(machineId))
        override suspend fun herdr(machineId: String) = source.herdr(names.rawMachine(machineId))
        override suspend fun startHerdr(machineId: String) = source.startHerdr(names.rawMachine(machineId))
        override suspend fun setEngine(machineId: String, engine: String) = names.machine(source.setEngine(names.rawMachine(machineId), engine))
        override suspend fun setEngineHosts(machineId: String, hosts: List<String>, default: String) =
            names.machine(source.setEngineHosts(names.rawMachine(machineId), hosts, default))
        override suspend fun botmux(machineId: String) = source.botmux(names.rawMachine(machineId))
        override suspend fun setBotmux(machineId: String, on: Boolean) = source.setBotmux(names.rawMachine(machineId), on)
        override suspend fun personaSessionFilter(machineId: String, manager: String?) =
            source.personaSessionFilter(names.rawMachine(machineId), manager)
        override suspend fun setPersonaSessionFilter(
            machineId: String,
            on: Boolean,
            scope: MachinePersonaSessionFilterScope,
            manager: String?,
        ) = source.setPersonaSessionFilter(names.rawMachine(machineId), on, scope, manager)
        override fun personaSessionFilterChanges(machineId: String, manager: String?) =
            source.personaSessionFilterChanges(names.rawMachine(machineId), manager)
        override suspend fun setOrcaChatStarts(machineId: String, on: Boolean) = source.setOrcaChatStarts(names.rawMachine(machineId), on)
        override suspend fun claudeSettings(machineId: String) = source.claudeSettings(names.rawMachine(machineId))
        override suspend fun setClaudeSetting(machineId: String, key: String, value: JsonElement) =
            source.setClaudeSetting(names.rawMachine(machineId), key, value)
        override suspend fun codexSettings(machineId: String) = source.codexSettings(names.rawMachine(machineId))
        override suspend fun setCodexSetting(machineId: String, key: String, value: JsonElement) =
            source.setCodexSetting(names.rawMachine(machineId), key, value)
        override suspend fun agySettings(machineId: String) = source.agySettings(names.rawMachine(machineId))
        override suspend fun setAgySetting(machineId: String, key: String, value: JsonElement) =
            source.setAgySetting(names.rawMachine(machineId), key, value)
        override suspend fun claudeDirs(machineId: String) = source.claudeDirs(names.rawMachine(machineId))
        override suspend fun setBlockedClaudeDirs(machineId: String, blocked: List<String>) =
            source.setBlockedClaudeDirs(names.rawMachine(machineId), blocked)
        override suspend fun claudeLiveReplies(machineId: String) = source.claudeLiveReplies(names.rawMachine(machineId))
        override suspend fun setClaudeLiveReplies(machineId: String, on: Boolean) =
            source.setClaudeLiveReplies(names.rawMachine(machineId), on)
        override suspend fun doctor(machineId: String) = source.doctor(names.rawMachine(machineId))
        override suspend fun fixDoctor(machineId: String) = source.fixDoctor(names.rawMachine(machineId))
        override suspend fun browser(machineId: String) = source.browser(names.rawMachine(machineId))
        override suspend fun setBrowser(machineId: String, enabled: Boolean) = source.setBrowser(names.rawMachine(machineId), enabled)
        override suspend fun browserJob(machineId: String, action: String) = source.browserJob(names.rawMachine(machineId), action)
        override suspend fun computer(machineId: String) = source.computer(names.rawMachine(machineId))
        override suspend fun setComputer(machineId: String, enabled: Boolean) = source.setComputer(names.rawMachine(machineId), enabled)
        override suspend fun computerJob(machineId: String, action: String) = source.computerJob(names.rawMachine(machineId), action)
        override suspend fun computerApps(machineId: String, expectedManager: String?) =
            source.computerApps(names.rawMachine(machineId), expectedManager)
        override suspend fun revokeComputerApp(machineId: String, bundleId: String, expectedManager: String?) =
            source.revokeComputerApp(names.rawMachine(machineId), bundleId, expectedManager)
        override suspend fun usageWindows() = source.usageWindows()
        override suspend fun moveToManager(machineId: String, manager: String) =
            source.moveToManager(names.rawMachine(machineId), manager).let { it.copy(machineId = names.machineId(it.machineId)) }
    }
}

internal fun AssistantManagement.inGroup(names: GroupNames): AssistantManagement {
    if (names.plain) return this
    val source = this
    return object : AssistantManagement {
        override fun forManager(manager: String?) = source.forManager(manager).inGroup(names)
        override suspend fun warm() = source.warm()
        // The hub's plain machine ids, as the merged lists name them.
        override suspend fun readiness(probe: Boolean) = source.readiness(probe).let { r ->
            r.copy(machine = r.machine?.let { it.copy(id = names.machineId(it.id)) },
                steps = r.steps.map { step -> step.copy(machine = step.machine?.takeIf(String::isNotBlank)?.let(names::machineId)) })
        }
        override suspend fun dismissReadiness(dismissed: Boolean) = source.dismissReadiness(dismissed)
        override suspend fun config() = source.config().let { cfg ->
            cfg.copy(
                machineId = names.machineId(cfg.machineId),
                conversationPins = cfg.conversationPins.map { pin ->
                    if (pin.machineId.isBlank()) pin else pin.copy(machineId = names.machineId(pin.machineId))
                },
            )
        }
        override suspend fun updateConfig(update: AssistantConfigUpdate) =
            source.updateConfig(update.copy(machineId = update.machineId?.let(names::rawMachine)))
                .let { cfg ->
                    cfg.copy(
                        machineId = names.machineId(cfg.machineId),
                        conversationPins = cfg.conversationPins.map { pin ->
                            if (pin.machineId.isBlank()) pin else pin.copy(machineId = names.machineId(pin.machineId))
                        },
                    )
                }
        override suspend fun launchers(machineId: String) = source.launchers(names.rawMachine(machineId))
        override suspend fun assistantLaunchers(machineId: String) = source.assistantLaunchers(names.rawMachine(machineId))
        override suspend fun assistantLauncherList(machineId: String) = source.assistantLauncherList(names.rawMachine(machineId))
        override suspend fun assistantLauncherList(machineId: String, refresh: Boolean) =
            source.assistantLauncherList(names.rawMachine(machineId), refresh)
        override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean) =
            source.mainAssistantLauncherList(names.rawMachine(machineId), refresh)
        override suspend fun taskLauncherList(machineId: String, refresh: Boolean) =
            source.taskLauncherList(names.rawMachine(machineId), refresh)
        override suspend fun launcherModels(machineId: String, launcher: String) = source.launcherModels(names.rawMachine(machineId), launcher)
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) =
            source.launcherModels(names.rawMachine(machineId), launcher, refresh)
        override suspend fun setModelPick(session: SessionKey, pick: persona.core.contracts.ModelPick) = source.setModelPick(names.raw(session), pick)
        override suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean) = source.setModelPickPinned(names.raw(session), pinned)
        override suspend fun clearModelPick(session: SessionKey) = source.clearModelPick(names.raw(session))
        override suspend fun lastGoodModel(session: SessionKey) = source.lastGoodModel(names.raw(session))?.let { g ->
            g.copy(machine = g.machine.takeIf(String::isNotBlank)?.let(names::machineId).orEmpty())
        }
        override suspend fun restoreLastGoodModel(session: SessionKey) = source.restoreLastGoodModel(names.raw(session))?.let { r ->
            r.copy(lastGood = r.lastGood?.let { g ->
                g.copy(machine = g.machine.takeIf(String::isNotBlank)?.let(names::machineId).orEmpty())
            })
        }
        override suspend fun conversationSwitchState(session: SessionKey) = source.conversationSwitchState(names.raw(session))
        override suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest) =
            source.submitConversationSwitch(
                names.raw(session),
                request.copy(
                    sourceMachineId = names.rawMachine(request.sourceMachineId),
                    machineId = names.rawMachine(request.machineId),
                ),
            )
        override suspend fun endConversation(session: SessionKey) = source.endConversation(names.raw(session))
        override suspend fun compactConversation(session: SessionKey) = source.compactConversation(names.raw(session))
        override suspend fun deliverQuietRelays(session: SessionKey) = source.deliverQuietRelays(names.raw(session))
        override suspend fun archiveConversation(session: SessionKey) = source.archiveConversation(names.raw(session))
        override suspend fun unarchiveConversation(session: SessionKey) = source.unarchiveConversation(names.raw(session))
        override suspend fun deleteConversation(session: SessionKey) = source.deleteConversation(names.raw(session))
        override suspend fun setConversationTags(session: SessionKey, tags: List<String>) = source.setConversationTags(names.raw(session), tags)
        override suspend fun conversationProject(session: SessionKey) =
            source.conversationProject(names.raw(session))?.let { view ->
                view.copy(machineId = view.machineId.takeIf(String::isNotBlank)?.let(names::machineId).orEmpty())
            }
        override suspend fun setConversationProject(session: SessionKey, project: String) =
            source.setConversationProject(names.raw(session), project).let { view ->
                view.copy(machineId = view.machineId.takeIf(String::isNotBlank)?.let(names::machineId).orEmpty())
            }
        override suspend fun saveConversationGroups(
            groups: List<ConversationGroup>,
            expected: List<ConversationGroup>,
        ) = source.saveConversationGroups(groups, expected)
        override suspend fun setConversationGroup(
            session: SessionKey,
            group: String,
            color: String?,
            expected: List<ConversationGroup>?,
        ) = source.setConversationGroup(names.raw(session), group, color, expected)
        override suspend fun renameConversationGroup(
            from: String,
            to: String,
            expected: List<ConversationGroup>?,
        ) = source.renameConversationGroup(from, to, expected)
        override suspend fun archivedConversations() = source.archivedConversations().map(names::session)
        override suspend fun searchChats(query: String, limit: Int) = source.searchChats(query, limit)?.let { answer ->
            answer.copy(results = answer.results.map { result ->
                result.copy(machineId = result.machineId.takeIf { it.isNotBlank() }?.let(names::machineId).orEmpty())
            })
        }
        override suspend fun renameConversation(session: SessionKey, title: String) = source.renameConversation(names.raw(session), title)
        override suspend fun makeDirection(session: SessionKey) = source.makeDirection(names.raw(session))
        override suspend fun endDirection(session: SessionKey) = source.endDirection(names.raw(session))
        override suspend fun pinConversation(session: SessionKey) = source.pinConversation(names.raw(session))
        override suspend fun unpinConversation(session: SessionKey) = source.unpinConversation(names.raw(session))
        override suspend fun endDirectionAndPin(session: SessionKey) = source.endDirectionAndPin(names.raw(session))
        override suspend fun fileSessionToDirection(session: SessionKey, direction: String?) =
            source.fileSessionToDirection(names.raw(session), direction)
        override suspend fun newMainConversation(carrySummary: Boolean, expect: String?) =
            source.newMainConversation(carrySummary, expect)
        override suspend fun clearMainConversation(expect: String?) = source.clearMainConversation(expect)
        private fun TaskExecution.local() =
            copy(machineId = machineId.takeIf { it.isNotBlank() }?.let(names::machineId).orEmpty())
        private fun ScheduledTask.local() =
            copy(machineId = machineId?.takeIf { it.isNotBlank() }?.let(names::machineId),
                runMachineId = runMachineId?.takeIf { it.isNotBlank() }?.let(names::machineId),
                executionMachineId = executionMachineId?.takeIf { it.isNotBlank() }?.let(names::machineId),
                execution = execution?.local(),
                runExecution = runExecution?.local())
        override suspend fun tasks() = source.tasks().map { it.local() }
        override suspend fun tasks(tag: String?) = source.tasks(tag).map { it.local() }
        override suspend fun saveTask(task: ScheduledTask) = source.saveTask(
            task.copy(executionMachineId = task.executionMachineId?.let { id -> if (id.isEmpty()) "" else names.rawMachine(id) }),
        ).local()
        override suspend fun patchTask(id: String, patch: ScheduledTaskPatch) = source.patchTask(id, patch).local()
        override suspend fun deleteTask(id: String) = source.deleteTask(id)
        override suspend fun runTask(id: String) = names.key(source.runTask(id))
        override suspend fun freshTask(id: String) = source.freshTask(id).local()
        override suspend fun previewCron(expression: String) = source.previewCron(expression)
        override suspend fun revokeTaskStartGrant(id: String, kind: String?) = source.revokeTaskStartGrant(id, kind).local()
        override suspend fun skipNextTask(id: String, at: String) = source.skipNextTask(id, at).local()
        override suspend fun clearSkipNextTask(id: String, at: String, token: String) = source.clearSkipNextTask(id, at, token).local()
        override suspend fun runs() = source.runs().map {
            it.copy(
                machineId = it.machineId?.takeIf { id -> id.isNotBlank() }?.let(names::machineId),
                originMachineId = it.originMachineId?.takeIf { id -> id.isNotBlank() }?.let(names::machineId),
                execution = it.execution?.local(),
            )
        }
        override suspend fun notes() = source.notes().let { it.copy(machineId = names.machineId(it.machineId)) }
        override suspend fun setNotes(text: String) = source.setNotes(text)
        override suspend fun memory() = source.memory()
        override suspend fun memoryDreams() = source.memoryDreams()
        override suspend fun undoMemoryDream(id: String) = source.undoMemoryDream(id)
        override suspend fun saveMemory(name: String, content: String) = source.saveMemory(name, content)
        override suspend fun deleteMemory(name: String) = source.deleteMemory(name)
        override suspend fun places() = source.places()
        override suspend fun savePlace(place: SavedPlace) = source.savePlace(place)
        override suspend fun deletePlace(id: String) = source.deletePlace(id)
        override suspend fun skills() = source.skills().let { it.copy(machineId = names.machineId(it.machineId)) }
        override suspend fun alwaysGrants(session: SessionKey) = source.alwaysGrants(names.raw(session))
        override suspend fun revokeAlwaysGrant(session: SessionKey, keyHash: String) = source.revokeAlwaysGrant(names.raw(session), keyHash)
        override suspend fun standingAuthorizations() = source.standingAuthorizations().translateMachines(names)
        override suspend fun revokeStandingAuthorization(id: String) = source.revokeStandingAuthorization(id)
        override suspend fun outboundMessages() = source.outboundMessages()
        override suspend fun setAgentCommunication(enabled: Boolean) = source.setAgentCommunication(enabled)
        override suspend fun outboundApprovalStatus(approvalId: String) = source.outboundApprovalStatus(approvalId)
        override suspend fun watches() = source.watches()
        override suspend fun pauseWatch(id: String) = source.pauseWatch(id)
        override suspend fun resumeWatch(id: String) = source.resumeWatch(id)
        override suspend fun deleteWatch(id: String) = source.deleteWatch(id)
        override suspend fun tracks() = source.tracks()
        override suspend fun trackKinds() = source.trackKinds()
        override suspend fun createTrack(track: persona.core.contracts.api.TrackCreate) = source.createTrack(track)
        override suspend fun changeTrack(slug: String, change: persona.core.contracts.api.TrackChange) = source.changeTrack(slug, change)
        override suspend fun spaceMd(slug: String) = source.spaceMd(slug)
        override suspend fun writeSpaceMd(slug: String, content: String, baseDigest: String) = source.writeSpaceMd(slug, content, baseDigest)
        override suspend fun conversationCategories(session: SessionKey) = source.conversationCategories(names.raw(session))
        override suspend fun changeConversationCategories(session: SessionKey, add: List<String>, remove: List<String>) =
            source.changeConversationCategories(names.raw(session), add, remove)
        override suspend fun extensionTrust() = source.extensionTrust()
        override suspend fun setExtensionTrust(id: String, trust: persona.core.contracts.api.ExtensionTrust) = source.setExtensionTrust(id, trust)
        override suspend fun taskTrust() = source.taskTrust().map { kind ->
            kind.copy(machine = kind.machine.takeIf { it.isNotBlank() }?.let(names::machineId).orEmpty())
        }
        override suspend fun revokeTaskTrust(key: String) = source.revokeTaskTrust(key)
        override suspend fun leaders() = source.leaders()
        override suspend fun updateDirectionNotes(id: String, notes: String, notesAt: String?) =
            source.updateDirectionNotes(id, notes, notesAt)
        override suspend fun repositories() = source.repositories()
        override suspend fun repositoryProviders() = source.repositoryProviders()
        override suspend fun previewRepository(url: String, provider: String) = source.previewRepository(url, provider)
        override suspend fun createRepository(input: persona.core.contracts.api.RepositoryInput) = source.createRepository(input)
        override suspend fun updateRepository(id: String, input: persona.core.contracts.api.RepositoryInput) =
            source.updateRepository(id, input)
        override suspend fun deleteRepository(id: String) = source.deleteRepository(id)
        override suspend fun restoreRepository(id: String, receipt: String) = source.restoreRepository(id, receipt)
        override suspend fun capabilityUsage(window: CapabilityWindow, scene: CapabilityScene) =
            source.capabilityUsage(window, scene)
        override suspend fun capabilityPinning() = source.capabilityPinning()
        override suspend fun updateCapabilityPinning(update: CapabilityPinUpdate) =
            source.updateCapabilityPinning(update)
        override suspend fun toolVisibility() = source.toolVisibility()
        override suspend fun updateToolVisibility(policies: ToolVisibilityPolicies) =
            source.updateToolVisibility(policies)
        override suspend fun toolSurface() = source.toolSurface()
        override suspend fun updateToolSurface(mode: ToolSurfaceMode, expectedMode: ToolSurfaceMode) =
            source.updateToolSurface(mode, expectedMode)
        override suspend fun managedMcpServers() = source.managedMcpServers()
        override suspend fun updateManagedMcpServer(update: McpServerUpdate) =
            source.updateManagedMcpServer(update)
    }
}

internal fun MainConversationSender.inGroup(names: GroupNames, scope: CoroutineScope): MainConversationSender {
    if (names.plain) return this
    val source = this
    return object : MainConversationSender {
        override val outbox = source.outbox.mapIn(scope) { list -> list.map(names::outbox) }
        override val sendReceipts = source.sendReceipts.mapIn(scope) { list -> list.map(names::receipt) }
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) =
            sendToMain(text, clientMessageId, draft, null)
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?, via: String?) =
            source.sendToMain(text, clientMessageId, draft?.let(names::rawDraft), via)
        override suspend fun mainReplaced(previous: SessionKey) = source.mainReplaced(names.raw(previous))
        override suspend fun mainChanged() = source.mainChanged()
    }
}

internal fun AssistantConversations.inGroup(names: GroupNames, scope: CoroutineScope): AssistantConversations {
    if (names.plain) return this
    val source = this
    return object : AssistantConversations {
        override val assistant = source.assistant.mapIn(scope) { snapshot ->
            snapshot.copy(
                mainSession = snapshot.mainSession?.let(names::key),
                conversations = snapshot.conversations.map(names::session),
                directionTree = snapshot.directionTree?.mapMachines(names::machineId),
                externalDirections = snapshot.externalDirections.mapValues { it.value.mapMachine(names::machineId) },
                conversationPins = snapshot.conversationPins.map { pin ->
                    if (pin.machineId.isBlank()) pin else pin.copy(machineId = names.machineId(pin.machineId))
                },
            )
        }
        override val pinned = source.pinned.mapIn(scope) { keys -> keys.mapTo(LinkedHashSet(), names::key) }
        override suspend fun refresh() = source.refresh()
        override suspend fun updateRecentTaskChats(value: Boolean?) = source.updateRecentTaskChats(value)
        override suspend fun recentTaskChatsUpdater() = source.recentTaskChatsUpdater()
        override suspend fun updateConversationOrder(value: List<String>?) = source.updateConversationOrder(value)
        override suspend fun conversationOrderUpdater() = source.conversationOrderUpdater()
        override suspend fun updateConversationTagFilters(value: ConversationTagFilters) = source.updateConversationTagFilters(value)
        override suspend fun conversationTagFiltersUpdater() = source.conversationTagFiltersUpdater()
        override suspend fun updateConversationGroups(value: ConversationGroupsSetting) = source.updateConversationGroups(value)
        override suspend fun conversationGroupsUpdater() = source.conversationGroupsUpdater()
        override suspend fun conversationPinsUpdater(): suspend (List<ConversationPin>) -> Unit {
            val rawUpdater = source.conversationPinsUpdater()
            return { pins ->
                rawUpdater(pins.map { pin ->
                    if (pin.machineId.isBlank()) pin else pin.copy(machineId = names.rawMachine(pin.machineId))
                })
            }
        }
        override suspend fun applyAssistantConfig(owner: String, config: persona.core.contracts.api.AssistantConfig) =
            source.applyAssistantConfig(owner, config)
        override suspend fun beginConversationArchive(session: SessionKey, archived: Boolean) =
            source.beginConversationArchive(names.raw(session), archived)
        override suspend fun startConversation() = names.key(source.startConversation())
        override suspend fun startConversation(launcher: String) = names.key(source.startConversation(launcher))
        override suspend fun startConversation(pick: persona.core.contracts.ModelPick) = names.key(source.startConversation(pick))
        override suspend fun startConversation(pick: persona.core.contracts.ModelPick, serviceTier: String?) =
            names.key(source.startConversation(pick, serviceTier))
        override suspend fun mainConversationOrNull(manager: String) = source.mainConversationOrNull(manager)?.let(names::key)
        // another manager's main conversation (docs/assistant/managers.md step 4), in this group's merged ids
        override suspend fun mainConversationOf(manager: String) = names.key(source.mainConversationOf(manager))
        override suspend fun spaceConversations(space: String) = source.spaceConversations(space).map(names::session)
        override suspend fun startConversationIn(space: String) = names.key(source.startConversationIn(space))
    }
}

internal fun AgentOperations.inGroup(names: GroupNames): AgentOperations {
    if (names.plain) return this
    val source = this
    return object : AgentOperations {
        override val scope get() = source.scope
        override suspend fun pins() = names.operationPreferences(source.pins())
        override suspend fun mutes() = names.operationPreferences(source.mutes())
        override suspend fun savePins(value: AgentOperationPreferences) = source.savePins(names.rawOperationPreferences(value))
        override suspend fun saveMutes(value: AgentOperationPreferences) = source.saveMutes(names.rawOperationPreferences(value))
        override suspend fun renameSession(key: SessionKey, title: String?, tabName: String?) =
            source.renameSession(names.raw(key), title, tabName)
        override suspend fun renameSpace(machineId: String, workspaceId: String, name: String) =
            source.renameSpace(names.rawMachine(machineId), workspaceId, name)
        override suspend fun closeSession(key: SessionKey) = source.closeSession(names.raw(key))
        override suspend fun attachSession(key: SessionKey) = source.attachSession(names.raw(key))
        override suspend fun interruptSession(key: SessionKey) = source.interruptSession(names.raw(key))
        override suspend fun deleteSession(key: SessionKey) = source.deleteSession(names.raw(key))
        override suspend fun forkSession(key: SessionKey) = source.forkSession(names.raw(key))
        override suspend fun codexTakeoverInfo(key: SessionKey) = source.codexTakeoverInfo(names.raw(key))
        override suspend fun codexTakeover(key: SessionKey, token: String, confirmStop: Boolean) =
            names.session(source.codexTakeover(names.raw(key), token, confirmStop))
        override suspend fun startCodexContinuation(key: SessionKey, info: CodexTakeoverInfo, operationId: String, todoId: String?) =
            when (val r = source.startCodexContinuation(names.raw(key), info, operationId, todoId)) {
                is AgentStartResult.Created -> AgentStartResult.Created(names.session(r.session))
                else -> r
            }
        override suspend fun codexContinuationOperation(key: SessionKey, operationId: String) =
            when (val r = source.codexContinuationOperation(names.raw(key), operationId)) {
                is AgentStartResult.Created -> AgentStartResult.Created(names.session(r.session))
                else -> r
            }
        override suspend fun fullDeviceAccess(machineId: String) = source.fullDeviceAccess(names.rawMachine(machineId))
        override suspend fun previewSpaceClose(machineId: String, request: SpaceClosePreviewRequest) =
            source.previewSpaceClose(names.rawMachine(machineId), request)
        override suspend fun confirmSpaceClose(machineId: String, token: String) =
            source.confirmSpaceClose(names.rawMachine(machineId), token)
        override suspend fun undoSpaceClose(machineId: String, undoToken: String) =
            source.undoSpaceClose(names.rawMachine(machineId), undoToken)
    }
}

internal fun AgentCreationService.inGroup(names: GroupNames): AgentCreationService {
    if (names.plain) return this
    val source = this
    fun result(value: AgentStartResult) = if (value is AgentStartResult.Created) AgentStartResult.Created(names.session(value.session)) else value
    return object : AgentCreationService {
        override val scope get() = source.scope
        override suspend fun launchers(machineId: String) = source.launchers(names.rawMachine(machineId))
        override suspend fun launcherList(machineId: String) = source.launcherList(names.rawMachine(machineId))
        override suspend fun launcherList(machineId: String, host: String?) = source.launcherList(names.rawMachine(machineId), host)
        override suspend fun directories(machineId: String, path: String) = source.directories(names.rawMachine(machineId), path)
        override suspend fun start(request: AgentStartRequest, operationId: String) =
            result(source.start(request.copy(machineId = names.rawMachine(request.machineId)), operationId))
        override suspend fun operation(operationId: String) = result(source.operation(operationId))
        override suspend fun operation(operationId: String, machineId: String) =
            result(source.operation(operationId, names.rawMachine(machineId)))
        override suspend fun newAgentModel() = source.newAgentModel()
        override suspend fun newAgentModel(machineId: String) = source.newAgentModel(names.rawMachine(machineId))
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) =
            source.launcherModels(names.rawMachine(machineId), launcher, refresh)
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?) =
            source.launcherModels(names.rawMachine(machineId), launcher, refresh, host)
        override suspend fun worktreeStatus(machineId: String, cwd: String, kind: String?) = source.worktreeStatus(names.rawMachine(machineId), cwd, kind)
        override suspend fun addWorktree(machineId: String, cwd: String, nameHint: String, branch: String, kind: String?) =
            source.addWorktree(names.rawMachine(machineId), cwd, nameHint, branch, kind)
        override suspend fun removeWorktree(machineId: String, path: String, deleteBranch: Boolean, force: Boolean, kind: String?) =
            source.removeWorktree(names.rawMachine(machineId), path, deleteBranch, force, kind)
        // Rows name the hub's own machine id: back in the merged one, so the form's filter by machine keeps them.
        override suspend fun workspaces(machineId: String) =
            source.workspaces(names.rawMachine(machineId)).map { it.copy(machineId = names.machineId(it.machineId)) }
        override suspend fun workspaceCatalog(machineId: String) =
            source.workspaceCatalog(names.rawMachine(machineId)).let { catalog ->
                catalog.copy(workspaces = catalog.workspaces.map { it.copy(machineId = names.machineId(it.machineId)) })
            }
        // Worktree actions name the hub's own machine id; their answers carry none.
        override val worktrees = source.worktrees?.let { actions -> routedWorktreeManagement { machine -> actions to names.rawMachine(machine) } }
    }
}

internal fun AgentsWiringState.inGroup(names: GroupNames, scope: CoroutineScope): AgentsWiringState {
    if (names.plain) return this
    val drafts = drafts
    return copy(
        operations = operations?.let { bindings ->
            // The assistant list is the selected group's, already in merged ids.
            AgentsOperationsBindings(bindings.operations.inGroup(names), bindings.assistant) { key ->
                bindings.onSessionClosed(names.raw(key))
            }
        },
        creation = creation?.inGroup(names),
        archives = archives?.inGroup(names),
        agentShares = agentShares?.inGroup(names),
        drafts = drafts?.let { source -> AgentsDraftSource { key -> source.observe(names.raw(key)) } },
        mainSender = mainSender?.inGroup(names, scope),
    )
}

internal fun PortOpener.inGroup(names: GroupNames): PortOpener {
    if (names.plain) return this
    val source = this
    return object : PortOpener {
        override suspend fun open(machineId: String, port: Int, path: String, secure: Boolean, listed: Boolean) =
            source.open(names.rawMachine(machineId), port, path, secure, listed)
        override suspend fun probe(machineId: String, port: Int) = source.probe(names.rawMachine(machineId), port)
    }
}

internal fun ReviewApi.inGroup(names: GroupNames): ReviewApi {
    if (names.plain) return this
    val source = this
    return object : ReviewApi {
        override suspend fun getSessionReviewState(machine: String, session: String) =
            source.getSessionReviewState(names.rawMachine(machine), session)
        override suspend fun startSessionReview(machine: String, session: String, request: SessionReviewRequest) =
            source.startSessionReview(names.rawMachine(machine), session, request)
        override suspend fun getSecondOpinionStatus(manager: String?) =
            source.getSecondOpinionStatus(manager)
        override suspend fun requestSecondOpinion(request: SecondOpinionRequest, manager: String?) =
            source.requestSecondOpinion(
                request.copy(
                    draftTasks = request.draftTasks?.map { task ->
                        task.copy(machine = task.machine.takeIf(String::isNotBlank)?.let(names::rawMachine).orEmpty())
                    },
                ),
                manager,
            )
    }
}

internal fun SessionFiles.inGroup(names: GroupNames): SessionFiles {
    if (names.plain) return this
    val source = this
    return object : SessionFiles {
        override suspend fun directory(machineId: String, cwd: String, path: String) = source.directory(names.rawMachine(machineId), cwd, path)
        override suspend fun file(machineId: String, cwd: String, path: String) = source.file(names.rawMachine(machineId), cwd, path)
        override suspend fun filePreview(machineId: String, cwd: String, path: String) = source.filePreview(names.rawMachine(machineId), cwd, path)
        override suspend fun boundedFile(machineId: String, cwd: String, path: String, budget: InlineFileBudget, preview: Boolean) =
            source.boundedFile(names.rawMachine(machineId), cwd, path, budget, preview)
        override suspend fun status(machineId: String, cwd: String) = source.status(names.rawMachine(machineId), cwd)
        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean) =
            source.diff(names.rawMachine(machineId), cwd, path, staged)
        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int) = source.log(names.rawMachine(machineId), cwd, skip, limit)
        override suspend fun pull(machineId: String, cwd: String) = source.pull(names.rawMachine(machineId), cwd)
        override fun writesGit(machineId: String) = source.writesGit(names.rawMachine(machineId))
        override suspend fun branches(machineId: String, cwd: String) = source.branches(names.rawMachine(machineId), cwd)
        override suspend fun pullRequest(machineId: String, cwd: String) = source.pullRequest(names.rawMachine(machineId), cwd)
        override suspend fun stage(machineId: String, cwd: String, paths: List<String>, unstage: Boolean) =
            source.stage(names.rawMachine(machineId), cwd, paths, unstage)
        override suspend fun commit(machineId: String, cwd: String, message: String) =
            source.commit(names.rawMachine(machineId), cwd, message)
        override suspend fun push(machineId: String, cwd: String, setUpstream: Boolean) =
            source.push(names.rawMachine(machineId), cwd, setUpstream)
        override suspend fun switchBranch(machineId: String, cwd: String, branch: String, create: Boolean, from: String?) =
            source.switchBranch(names.rawMachine(machineId), cwd, branch, create, from)
        override suspend fun stash(machineId: String, cwd: String, request: SessionGitStashRequest) =
            source.stash(names.rawMachine(machineId), cwd, request)
        override suspend fun createPullRequest(machineId: String, cwd: String, request: SessionGitPrCreateRequest) =
            source.createPullRequest(names.rawMachine(machineId), cwd, request)
        override suspend fun mergePullRequest(machineId: String, cwd: String, request: SessionGitPrMergeRequest) =
            source.mergePullRequest(names.rawMachine(machineId), cwd, request)
        override suspend fun show(machineId: String, cwd: String, hash: String) = source.show(names.rawMachine(machineId), cwd, hash)
        override suspend fun stat(machineId: String, cwd: String, paths: List<String>) = source.stat(names.rawMachine(machineId), cwd, paths)
        override fun readsFileInfo(machineId: String) = source.readsFileInfo(names.rawMachine(machineId))
        override suspend fun fileInfo(machineId: String, cwd: String, path: String) = source.fileInfo(names.rawMachine(machineId), cwd, path)
        override fun changesPermissions(machineId: String) = source.changesPermissions(names.rawMachine(machineId))
        override suspend fun chmod(machineId: String, cwd: String, path: String, mode: Int) =
            source.chmod(names.rawMachine(machineId), cwd, path, mode)
        override suspend fun findFiles(machineId: String, directory: String, limit: Int?) =
            source.findFiles(names.rawMachine(machineId), directory, limit)
        override suspend fun download(machineId: String, cwd: String, path: String, into: java.io.File) =
            source.download(names.rawMachine(machineId), cwd, path, into)
        override suspend fun download(
            machineId: String, cwd: String, path: String, into: java.io.File,
            onProgress: (downloaded: Long, total: Long) -> Unit,
        ) = source.download(names.rawMachine(machineId), cwd, path, into, onProgress)
        override suspend fun download(
            machineId: String, cwd: String, path: String, into: java.io.OutputStream,
            onProgress: (downloaded: Long, total: Long) -> Unit,
        ) = source.download(names.rawMachine(machineId), cwd, path, into, onProgress)
        override suspend fun readLogTail(machineId: String, cwd: String, path: String, manager: String?) =
            source.readLogTail(names.rawMachine(machineId), cwd, path, manager)
        override fun comparesVersions(machineId: String) = source.comparesVersions(names.rawMachine(machineId))
        override suspend fun blob(machineId: String, cwd: String, path: String, rev: String) =
            source.blob(names.rawMachine(machineId), cwd, path, rev)
        override suspend fun thumbnail(machineId: String, cwd: String, path: String, size: Int) =
            source.thumbnail(names.rawMachine(machineId), cwd, path, size)
        override suspend fun convertToPdf(machineId: String, cwd: String, path: String) = source.convertToPdf(names.rawMachine(machineId), cwd, path)
        override fun editsFiles(machineId: String) = source.editsFiles(names.rawMachine(machineId))
        override suspend fun rename(machineId: String, cwd: String, path: String, name: String) =
            source.rename(names.rawMachine(machineId), cwd, path, name)
        override suspend fun move(machineId: String, cwd: String, path: String, directory: String, conflict: SessionMoveConflictPolicy?) =
            source.move(names.rawMachine(machineId), cwd, path, directory, conflict)
        override suspend fun move(
            machineId: String,
            cwd: String,
            paths: List<String>,
            directory: String,
            conflict: SessionMoveConflictPolicy?,
        ) = source.move(names.rawMachine(machineId), cwd, paths, directory, conflict)
        override suspend fun trash(machineId: String, cwd: String, paths: List<String>) = source.trash(names.rawMachine(machineId), cwd, paths)
        override suspend fun restore(machineId: String, trashIds: List<String>) = source.restore(names.rawMachine(machineId), trashIds)
        override fun copiesFiles(machineId: String) = source.copiesFiles(names.rawMachine(machineId))
        override suspend fun copy(
            machineId: String,
            cwd: String,
            paths: List<String>,
            directory: String,
            conflict: SessionMoveConflictPolicy?,
            operationId: String?,
        ) = source.copy(names.rawMachine(machineId), cwd, paths, directory, conflict, operationId)
        override fun zipsFiles(machineId: String) = source.zipsFiles(names.rawMachine(machineId))
        override suspend fun zip(
            machineId: String,
            cwd: String,
            paths: List<String>,
            name: String?,
            directory: String?,
            operationId: String?,
        ) = source.zip(names.rawMachine(machineId), cwd, paths, name, directory, operationId)
        override suspend fun fileOperation(machineId: String, operationId: String) =
            source.fileOperation(names.rawMachine(machineId), operationId)
        override fun createsFolders(machineId: String) = source.createsFolders(names.rawMachine(machineId))
        override fun uploadsFiles(machineId: String) = source.uploadsFiles(names.rawMachine(machineId))
        override suspend fun upload(
            machineId: String,
            cwd: String,
            directory: String,
            name: String,
            contentLength: Long,
            openInput: () -> java.io.InputStream,
            conflict: SessionMoveConflictPolicy?,
            onProgress: (uploaded: Long, total: Long) -> Unit,
        ) = source.upload(names.rawMachine(machineId), cwd, directory, name, contentLength, openInput, conflict, onProgress)
        override suspend fun makeFolder(machineId: String, cwd: String, directory: String, name: String) =
            source.makeFolder(names.rawMachine(machineId), cwd, directory, name)
        override fun writesTextFiles(machineId: String) = source.writesTextFiles(names.rawMachine(machineId))
        override suspend fun writeTextFile(
            machineId: String,
            cwd: String,
            path: String,
            text: String,
            options: SessionFileWriteOptions,
        ) = source.writeTextFile(names.rawMachine(machineId), cwd, path, text, options)
        override fun reviewsChanges(machineId: String) = source.reviewsChanges(names.rawMachine(machineId))
        override suspend fun review(machineId: String, cwd: String, target: GitReviewTargetSpec) =
            source.review(names.rawMachine(machineId), cwd, target)
        override fun previewsArchives(machineId: String) = source.previewsArchives(names.rawMachine(machineId))
        override suspend fun archiveList(machineId: String, cwd: String, path: String) =
            source.archiveList(names.rawMachine(machineId), cwd, path)
        override suspend fun downloadArchiveEntry(
            machineId: String, cwd: String, path: String, entry: String, revision: String,
            into: java.io.File, inline: Boolean, onProgress: (downloaded: Long, total: Long) -> Unit,
        ) = source.downloadArchiveEntry(names.rawMachine(machineId), cwd, path, entry, revision, into, inline, onProgress)
        override suspend fun downloadArchiveEntry(
            machineId: String, cwd: String, path: String, entry: String, revision: String,
            into: java.io.OutputStream, inline: Boolean, onProgress: (downloaded: Long, total: Long) -> Unit,
        ) = source.downloadArchiveEntry(names.rawMachine(machineId), cwd, path, entry, revision, into, inline, onProgress)
    }
}

/** Translates one inbox record's group-local machine IDs into the merged multi-hub namespace. */
internal fun InboxRecord.inGroup(names: GroupNames): InboxRecord {
    if (names.plain) return this
    val translatedAgent = agent?.let { a ->
        a.copy(machineId = a.machineId?.takeIf(String::isNotBlank)?.let(names::machineId))
    }
    val translatedHandling = event.handling?.let { h ->
        h.copy(machineId = h.machineId?.takeIf(String::isNotBlank)?.let(names::machineId))
    }
    val translatedChain = event.chain.map { entry ->
        val link = entry.link
        if (link != null && link.type == "session" && !link.machineId.isNullOrBlank()) {
            entry.copy(link = link.copy(machineId = names.machineId(link.machineId!!)))
        } else entry
    }
    val translatedLinkedTasks = event.linkedTasks.map { task ->
        val rawMachine = task.leaderMachineId?.takeIf(String::isNotBlank)
        if (rawMachine != null) task.copy(leaderMachineId = names.machineId(rawMachine)) else task
    }
    return copy(
        agent = translatedAgent,
        event = event.copy(
            handling = translatedHandling,
            chain = translatedChain,
            linkedTasks = translatedLinkedTasks,
        ),
    )
}

/** The inbox items and Persona outbox of the selected group, whose own transports speak plain ids. */
internal fun InboxSnapshot.inGroup(names: GroupNames) = if (names.plain) this else copy(
    records = records.map { it.inGroup(names) },
)

/**
 * Keeps [group]'s latest fleet (in its own plain ids, pushed or fetched) translated by [names], forgets groups no
 * longer in [open], and returns the merged fleet of every open group.
 */
internal fun MutableMap<String, FleetState>.putFleet(group: String, names: GroupNames, fleet: FleetState,
    open: List<String>, selected: String?): FleetState {
    this[group] = names.fleet(fleet)
    val ids = (open + group).distinct()
    keys.retainAll(ids.toSet())
    return mergeFleets(ids.mapNotNull { this[it] }, selected?.let { this[it] })
}

/** Forgets the fleets of groups no longer in [open]; the merged fleet of the rest when that dropped one, else null. */
internal fun MutableMap<String, FleetState>.retainFleets(open: List<String>, selected: String?): FleetState? {
    if (!keys.retainAll(open.toSet())) return null
    return mergeFleets(open.mapNotNull { this[it] }, selected?.let { this[it] })
}

/**
 * The fleet the ongoing notification shows, over every group: counts add up, the most urgent phase wins, items
 * follow one another with every group's requests first (iOS FleetMerge), since only the first few are drawn. One
 * group's fleet is passed through as it is.
 */
internal fun mergeFleets(fleets: List<FleetState>, selected: FleetState?): FleetState {
    if (fleets.size == 1) return fleets.single()
    val base = selected ?: fleets.firstOrNull() ?: return FleetState()
    val needsYou = fleets.sumOf { it.needsYou }
    val working = fleets.sumOf { it.working }
    val unread = fleets.sumOf { it.unread }
    val phase = when {
        needsYou > 0 -> "needsYou"
        working > 0 -> "working"
        fleets.any { it.phase == "done" } -> "done"
        else -> base.phase
    }
    val (requests, others) = fleets.flatMap { it.items }.partition(FleetSummary::needsYou)
    return base.copy(phase = phase, needsYou = needsYou, working = working, unread = unread,
        items = requests + others, workingSince = fleets.mapNotNull { it.workingSince }.minOrNull())
}

private fun StandingAuthorizationList.translateMachines(names: GroupNames): StandingAuthorizationList =
    copy(authorizations = authorizations.map { grant ->
        val translatedMessages = grant.messages?.let { messages ->
            val translatedDelegation = messages.delegation?.let { scope ->
                scope.copy(machineId = scope.machineId.takeIf { it.isNotBlank() }?.let(names::machineId).orEmpty())
            }
            messages.copy(delegation = translatedDelegation)
        }
        grant.copy(
            machineId = grant.machineId.takeIf { it.isNotBlank() }?.let(names::machineId).orEmpty(),
            messages = translatedMessages,
        )
    })
