package persona.android.di

import androidx.compose.runtime.*
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.currentStateAsState
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import persona.core.contracts.SessionKey
import persona.core.contracts.api.*
import persona.core.data.ChatDataRepositories
import persona.core.data.ScopedHubData
import persona.core.data.PersistentChatRecoveryService
import persona.core.data.todoCache
import persona.core.hub.*
import persona.feature.chat.ChatAppBindings
import persona.feature.chat.ChatWiringSource
import persona.feature.chat.ChatDestination
import persona.feature.chat.ChatRenderStyle
import persona.feature.assistant.*
import persona.android.ui.AppServices
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.Navigator
import javax.inject.Singleton
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.stateIn

@Module
@InstallIn(SingletonComponent::class)
object ChatWiringModule {
    /** Used by every live group binding, not a route-independent singleton HTTP client. */
    internal fun agentShares(connection: OkHttpHubConnection, isCurrent: () -> Boolean): AgentSharesProvider =
        HttpAgentShares(connection, isCurrent)

    @Provides @Singleton
    fun chatWiring(application: android.app.Application, owner: ChatDataOwner, stacks: GroupStacks): ChatWiringSource = object : ChatWiringSource {
        override val current = owner.wiring
        private val byGroup = java.util.concurrent.ConcurrentHashMap<String, kotlinx.coroutines.flow.StateFlow<ChatAppBindings?>>()
        /** The chat services of the session's group (docs/android/android.md "Multiple hubs"); with one group, [current]'s. */
        override fun bindingsFor(session: SessionKey): kotlinx.coroutines.flow.StateFlow<ChatAppBindings?> {
            val namespace = persona.core.contracts.GroupKeys.namespaceOf(session.machineId)
            return byGroup.getOrPut(namespace.orEmpty()) {
                stacks.stacks.map { list -> list.firstOrNull { it.namespace == namespace }?.bindings }
                    .stateIn((application as persona.android.PersonaApp).scope, kotlinx.coroutines.flow.SharingStarted.Eagerly,
                        stacks.stacks.value.firstOrNull { it.namespace == namespace }?.bindings)
            }
        }
    }

    @Provides @Singleton
    fun assistantWiring(owner: ChatDataOwner, services: AppServices, stacks: GroupStacks, conversations: AssistantConversations, managers: HubManagers): AssistantAppWiring = object : AssistantAppWiring {
        @Composable
        override fun Host(navigator: Navigator, content: @Composable () -> Unit) {
            val wiring by owner.wiring.collectAsStateWithLifecycle()
            val session by services.session.collectAsStateWithLifecycle()
            val active = wiring?.takeIf { it.scope.path == session?.identity }
            if (active == null) {
                if (session?.demo != null) content() else androidx.compose.material3.CircularProgressIndicator()
                return
            }
            val phone = session?.phone
            val enabled = phone?.settings?.enabled?.collectAsStateWithLifecycle()?.value
            val lifecycle by LocalLifecycleOwner.current.lifecycle.currentStateAsState()
            val connection by active.connection.state.collectAsStateWithLifecycle()
            val available = remember(phone, enabled, lifecycle, connection) { phone?.registry?.enabledSpecs()?.isNotEmpty() }
            val allMachines by requireNotNull(session).sessions.machines.collectAsStateWithLifecycle()
            // The assistant runs on a machine of the selected group only.
            val selectedNamespace = stacks.selected.collectAsStateWithLifecycle().value?.namespace
            val machines = remember(allMachines, selectedNamespace) {
                allMachines.filter { persona.core.contracts.GroupKeys.namespaceOf(it.id) == selectedNamespace }
            }
            val host = AssistantHostBindings(active.scope.path, active.assistantManagement, active.drafts,
                active.coroutineScope, available, machines, conversations, active.mainSender, hello = active.connection.currentHello,
                connection = active.connection, agentShares = active.agentShares, knowledge = session?.knowledge,
                swarmBoard = active.swarmBoard, chatContent = { key, options ->
                ChatDestination(ChatRoute(key.machineId, key.sessionId,
                    kind = if (options.assistant) ConversationKind.Assistant else ConversationKind.Agent), navigator,
                    renderStyle = if (options.assistant) ChatRenderStyle.Assistant else ChatRenderStyle.Agent,
                    embedded = options.embedded, showTopBar = options.showTopBar,
                    // The conversation's manager is offline: history only, its 最后同步于 where the composer was.
                    historyReadOnly = options.readOnlyNote != null,
                    healthChat = options.healthChat,
                    onLatestItemChanged = options.onLatestItemChanged,
                    historyFooter = options.readOnlyNote?.let { note -> { persona.core.designsystem.JNotice(note, status = persona.core.designsystem.Status.Offline) } },
                    terminalPanes = session?.panes.takeIf { session?.demo == null })
            })
            CompositionLocalProvider(LocalAssistantHost provides host, LocalAssistantManagers provides managers) { key(active.scope.path) { content() } }
        }
    }
}

/** One group's chat services with its plain ids; [group] is the group's connection as the pages see it. */
internal suspend fun createChatWiring(
    data: ScopedHubData, repositories: ChatDataRepositories,
    connection: OkHttpHubConnection, group: persona.core.contracts.api.HubConnection, isCurrent: () -> Boolean,
    usage: suspend () -> List<persona.core.contracts.api.UsageAccount>,
    /** The phone's own delete for Undo on a calendar quick result (iOS `CalendarTool.remove`); null: no Undo. */
    quickResults: PhoneQuickResults? = null,
    translationSettings: TranslationSettings? = null,
): ChatAppBindings {
    fun current() = isCurrent()
    val composer = data.messages.connectComposer { transport ->
        HttpChatComposerService(data.scope, transport, connection, data.credentials.deviceToken,
            onRetryStart = data.messages::beginComposerRetry,
            onRetryDelivery = data.messages::recordComposerDelivery,
            onPairingExpired = { if (current()) connection.revoke() }, isCurrent = ::current,
            onHeld = { session, held -> if (current()) repositories.sessions.showHeld(session, held) })
    }
    return ChatAppBindings(data.scope, data.coroutineScope, data.drafts, group,
        repositories.chats.trackActions(HttpChatActions(connection)), repositories.chats.trackComposer(composer),
        PersistentChatRecoveryService(HttpChatRecoveryService(connection), data.operations, HubChatTransport(connection)),
        RoutedAssistantManagement(data, connection, ::current), data.messages,
        mainUploadTarget = { data.messages.prepareMainConversation() },
        draftVersions = { key -> combine(repositories.chats.observe(key), repositories.sessions.sessions) { chat, sessions ->
            val session = sessions.firstOrNull { it.key == key }
            DraftSessionVersion(chat.history, session?.let {
                listOfNotNull(it.paneId, it.tabId).takeIf { ids -> ids.isNotEmpty() }?.joinToString("|")
            }, replaced = chat.replaced)
        }.distinctUntilChanged() },
        // The photos sent with messages load from the session's machine (Persona' own conversations too).
        files = HubSessionFiles(connection),
        ports = HubPortOpener(connection),
        agentShares = ChatWiringModule.agentShares(connection, ::current),
        worktrees = cachedAgentCreation({ connection.route.value }) { route ->
            HttpAgentCreationService(data.scope.path, route.endpoint.url, connection.token, connection.http.client,
                isCurrent = { current() && connection.route.value == route })
        },
        usage = usage,
        // Recent targets of Forward live in the pairing's own preferences, erased with it (#3901).
        forwardMemory = PreferencesForwardMemory(data.listPreferences),
        tasks = persona.core.domain.tasks.TasksStore(
            persona.core.hub.HttpTasksApi(connection),
            group,
            data.coroutineScope,
            repositories.snapshots.todoCache(),
            quickResults = quickResults,
            answerDeliveryTracker = repositories.todoSendReceipts.tracker,
            externalTodoSendSettlements = repositories.todoSendReceipts.settlements,
        ),
        execution = persona.core.hub.HttpExecutionConfig(connection),
        review = persona.core.hub.HttpReviewApi(connection, ::current),
        uiPlacements = persona.core.hub.UIPlacementsReader(data.coroutineScope, connection),
        translation = HttpTranslationTransport(connection),
        translationSettings = translationSettings,
        skillCatalog = HttpSkillCatalogApi(connection, ::current),
        swarmBoard = HttpSwarmBoardApi(connection, ::current),
        artifacts = HttpArtifactsApi(connection, ::current),
        artifactsHubOrigins = {
            buildSet {
                connection.route.value?.endpoint?.url?.let {
                    persona.core.domain.artifacts.ArtifactOriginSecurity.normalizeOrigin(it)?.let(::add)
                }
                persona.core.domain.artifacts.ArtifactOriginSecurity.normalizeOrigin(data.credentials.hubAddress)?.let(::add)
                for (address in data.credentials.candidateAddresses) {
                    persona.core.domain.artifacts.ArtifactOriginSecurity.normalizeOrigin(address)?.let(::add)
                }
                for (address in connection.knownAddresses()) {
                    persona.core.domain.artifacts.ArtifactOriginSecurity.normalizeOrigin(address)?.let(::add)
                }
            }
        })
}

/** Resolve each operation against the current route and reject late replies from a previous route. */
private class RoutedAssistantManagement(
    private val data: ScopedHubData,
    private val connection: OkHttpHubConnection,
    private val isCurrent: () -> Boolean,
    private val pinnedManager: String? = null,
) : AssistantManagement {
    override fun forManager(manager: String?): AssistantManagement =
        RoutedAssistantManagement(data, connection, isCurrent, manager.orEmpty())

    private fun api(): AssistantManagement {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val route = connection.route.value ?: throw HubFailure(HubError.NoNetwork)
        return HttpAssistantManagement(route.endpoint.url, connection.token, connection.http.client) {
            isCurrent() && connection.route.value === route
        }.let { api -> if (pinnedManager == null) api else api.forManager(pinnedManager) }
    }
    override suspend fun warm() = api().warm()
    override suspend fun readiness(probe: Boolean) = api().readiness(probe)
    override suspend fun dismissReadiness(dismissed: Boolean) = api().dismissReadiness(dismissed)
    override suspend fun config() = api().config()
    override suspend fun updateConfig(update: AssistantConfigUpdate) = api().updateConfig(update)
    override suspend fun modelRoles() = api().modelRoles()
    override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput) = api().saveModelRole(id, input)
    override suspend fun deleteModelRole(id: String, revision: Long) = api().deleteModelRole(id, revision)
    override suspend fun launchers(machineId: String) = api().launchers(machineId)
    override suspend fun assistantLaunchers(machineId: String) = api().assistantLaunchers(machineId)
    override suspend fun assistantLauncherList(machineId: String) = api().assistantLauncherList(machineId)
    override suspend fun assistantLauncherList(machineId: String, refresh: Boolean) = api().assistantLauncherList(machineId, refresh)
    override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean) = api().mainAssistantLauncherList(machineId, refresh)
    override suspend fun taskLauncherList(machineId: String, refresh: Boolean) = api().taskLauncherList(machineId, refresh)
    override suspend fun launcherModels(machineId: String, launcher: String) = api().launcherModels(machineId, launcher)
    override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) = api().launcherModels(machineId, launcher, refresh)
    override suspend fun setModelPick(session: SessionKey, pick: persona.core.contracts.ModelPick) = api().setModelPick(session, pick)
    override suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean) = api().setModelPickPinned(session, pinned)
    override suspend fun clearModelPick(session: SessionKey) = api().clearModelPick(session)
    override suspend fun lastGoodModel(session: SessionKey) = api().lastGoodModel(session)
    override suspend fun restoreLastGoodModel(session: SessionKey) = api().restoreLastGoodModel(session)
    override suspend fun conversationSwitchState(session: SessionKey) = api().conversationSwitchState(session)
    override suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest) =
        api().submitConversationSwitch(session, request)
    override suspend fun endConversation(session: SessionKey) = api().endConversation(session)
    override suspend fun compactConversation(session: SessionKey) = api().compactConversation(session)
    override suspend fun deliverQuietRelays(session: SessionKey) = api().deliverQuietRelays(session)
    override suspend fun archiveConversation(session: SessionKey) = api().archiveConversation(session)
    override suspend fun unarchiveConversation(session: SessionKey) = api().unarchiveConversation(session)
    override suspend fun deleteConversation(session: SessionKey) = api().deleteConversation(session)
    override suspend fun setConversationTags(session: SessionKey, tags: List<String>) = api().setConversationTags(session, tags)
    override suspend fun conversationProject(session: SessionKey) = api().conversationProject(session)
    override suspend fun setConversationProject(session: SessionKey, project: String) = api().setConversationProject(session, project)
    override suspend fun saveConversationGroups(
        groups: List<ConversationGroup>,
        expected: List<ConversationGroup>,
    ) = api().saveConversationGroups(groups, expected)
    override suspend fun setConversationGroup(
        session: SessionKey,
        group: String,
        color: String?,
        expected: List<ConversationGroup>?,
    ) = api().setConversationGroup(session, group, color, expected)
    override suspend fun renameConversationGroup(
        from: String,
        to: String,
        expected: List<ConversationGroup>?,
    ) = api().renameConversationGroup(from, to, expected)
    override suspend fun archivedConversations() = api().archivedConversations()
    override suspend fun searchChats(query: String, limit: Int) = api().searchChats(query, limit)
    override suspend fun renameConversation(session: SessionKey, title: String) = api().renameConversation(session, title)
    override suspend fun makeDirection(session: SessionKey) = api().makeDirection(session)
    override suspend fun endDirection(session: SessionKey) = api().endDirection(session)
    override suspend fun pinConversation(session: SessionKey) = api().pinConversation(session)
    override suspend fun unpinConversation(session: SessionKey) = api().unpinConversation(session)
    override suspend fun endDirectionAndPin(session: SessionKey) = api().endDirectionAndPin(session)
    override suspend fun fileSessionToDirection(session: SessionKey, direction: String?) = api().fileSessionToDirection(session, direction)
    override suspend fun newMainConversation(carrySummary: Boolean, expect: String?) =
        api().newMainConversation(carrySummary, expect)
    override suspend fun clearMainConversation(expect: String?) = api().clearMainConversation(expect)
    override suspend fun tasks() = api().tasks()
    override suspend fun tasks(tag: String?) = api().tasks(tag)
    override suspend fun saveTask(task: ScheduledTask) = api().saveTask(task)
    override suspend fun patchTask(id: String, patch: ScheduledTaskPatch) = api().patchTask(id, patch)
    override suspend fun deleteTask(id: String) = api().deleteTask(id)
    override suspend fun runTask(id: String) = api().runTask(id)
    override suspend fun freshTask(id: String) = api().freshTask(id)
    override suspend fun previewCron(expression: String) = api().previewCron(expression)
    override suspend fun revokeTaskStartGrant(id: String, kind: String?) = api().revokeTaskStartGrant(id, kind)
    override suspend fun skipNextTask(id: String, at: String) = api().skipNextTask(id, at)
    override suspend fun clearSkipNextTask(id: String, at: String, token: String) = api().clearSkipNextTask(id, at, token)
    override suspend fun runs() = api().runs()
    override suspend fun notes() = api().notes()
    override suspend fun setNotes(text: String) = api().setNotes(text)
    override suspend fun memory() = api().memory()
    override suspend fun memoryDreams() = api().memoryDreams()
    override suspend fun undoMemoryDream(id: String) = api().undoMemoryDream(id)
    override suspend fun saveMemory(name: String, content: String) = api().saveMemory(name, content)
    override suspend fun deleteMemory(name: String) = api().deleteMemory(name)
    override suspend fun places() = api().places()
    override suspend fun savePlace(place: SavedPlace) = api().savePlace(place)
    override suspend fun deletePlace(id: String) = api().deletePlace(id)
    override suspend fun skills() = api().skills()
    override suspend fun alwaysGrants(session: SessionKey) = api().alwaysGrants(session)
    override suspend fun revokeAlwaysGrant(session: SessionKey, keyHash: String) = api().revokeAlwaysGrant(session, keyHash)
    override suspend fun standingAuthorizations() = api().standingAuthorizations()
    override suspend fun revokeStandingAuthorization(id: String) = api().revokeStandingAuthorization(id)
    override suspend fun outboundMessages() = api().outboundMessages()
    override suspend fun setAgentCommunication(enabled: Boolean) = api().setAgentCommunication(enabled)
    override suspend fun outboundApprovalStatus(approvalId: String) = api().outboundApprovalStatus(approvalId)
    override suspend fun watches() = api().watches()
    override suspend fun pauseWatch(id: String) = api().pauseWatch(id)
    override suspend fun resumeWatch(id: String) = api().resumeWatch(id)
    override suspend fun deleteWatch(id: String) = api().deleteWatch(id)
    override suspend fun tracks() = api().tracks()
    override suspend fun trackKinds() = api().trackKinds()
    override suspend fun createTrack(track: TrackCreate) = api().createTrack(track)
    override suspend fun changeTrack(slug: String, change: TrackChange) = api().changeTrack(slug, change)
    override suspend fun spaceMd(slug: String) = api().spaceMd(slug)
    override suspend fun writeSpaceMd(slug: String, content: String, baseDigest: String) = api().writeSpaceMd(slug, content, baseDigest)
    override suspend fun conversationCategories(session: SessionKey) = api().conversationCategories(session)
    override suspend fun changeConversationCategories(session: SessionKey, add: List<String>, remove: List<String>) =
        api().changeConversationCategories(session, add, remove)
    override suspend fun extensionTrust() = api().extensionTrust()
    override suspend fun setExtensionTrust(id: String, trust: ExtensionTrust) = api().setExtensionTrust(id, trust)
    override suspend fun taskTrust() = api().taskTrust()
    override suspend fun revokeTaskTrust(key: String) = api().revokeTaskTrust(key)
    override suspend fun leaders() = api().leaders()
    override suspend fun updateDirectionNotes(id: String, notes: String, notesAt: String?) = api().updateDirectionNotes(id, notes, notesAt)
    override suspend fun repositories() = api().repositories()
    override suspend fun repositoryProviders() = api().repositoryProviders()
    override suspend fun previewRepository(url: String, provider: String) = api().previewRepository(url, provider)
    override suspend fun createRepository(input: RepositoryInput) = api().createRepository(input)
    override suspend fun updateRepository(id: String, input: RepositoryInput) = api().updateRepository(id, input)
    override suspend fun deleteRepository(id: String) = api().deleteRepository(id)
    override suspend fun restoreRepository(id: String, receipt: String) = api().restoreRepository(id, receipt)
    override suspend fun capabilityUsage(window: CapabilityWindow, scene: CapabilityScene) =
        api().capabilityUsage(window, scene)
    override suspend fun capabilityPinning() = api().capabilityPinning()
    override suspend fun updateCapabilityPinning(update: CapabilityPinUpdate) =
        api().updateCapabilityPinning(update)
    override suspend fun toolVisibility() = api().toolVisibility()
    override suspend fun updateToolVisibility(policies: ToolVisibilityPolicies) =
        api().updateToolVisibility(policies)
    override suspend fun toolSurface() = api().toolSurface()
    override suspend fun updateToolSurface(mode: ToolSurfaceMode, expectedMode: ToolSurfaceMode) =
        api().updateToolSurface(mode, expectedMode)
    override suspend fun managedMcpServers() = api().managedMcpServers()
    override suspend fun updateManagedMcpServer(update: McpServerUpdate) =
        api().updateManagedMcpServer(update)
}
