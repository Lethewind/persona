package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import persona.core.contracts.Endpoint
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.PairingStage
import persona.core.contracts.api.SshHostKey
import persona.core.demo.DemoHub
import persona.core.demo.fromAssets
import persona.core.hub.HttpChatComposerService
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HttpReviewApi
import persona.core.hub.HttpTasksApi
import persona.core.hub.HubChatTransport
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubNetwork
import persona.core.hub.HubPairingClient
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.PairedHub
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.ui.SpatialImageCache
import java.time.Instant
import java.time.ZoneId
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Coordinates local hub discovery, QR/link/password pairing, SSH tunnel routing, Demo & Live Hub
 * activation/teardown, snapshot reconciliation, and secure hub credential persistence.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialConnectionCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val sshTunnel: SpaceProSshTunnel,
    private val photoCoordinator: SpatialPhotoCoordinator,
    private val approvalCoordinator: SpatialApprovalAndReviewCoordinator,
    private val terminalCoordinator: SpatialTerminalCoordinator,
    private val parityCoordinator: SpatialParityCoordinator,
    private val knowledgeAndFilesCoordinator: SpatialKnowledgeAndFilesCoordinator,
    private val savedPromptsCoordinator: SpatialSavedPromptsCoordinator,
    private val starredMessagesCoordinator: SpatialStarredMessagesCoordinator,
    private val agentLifecycleCoordinator: SpatialAgentLifecycleCoordinator,
    private val messageSendCoordinator: SpatialMessageSendCoordinator,
    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator,
    private val onCancelVoiceListening: () -> Unit,
    private val onEnsureTerminalPreview: (SessionKey) -> Unit,
    private val onRefreshSessionReview: (SessionKey) -> Unit,
) {
    private val pairing = PairingJobs(runtime.hubStorageLock)
    private var pendingExternalPairing: ParsedPairingInput? = null
    private var localProbeJob: Job? = null
    private var noticeCollectorJob: Job? = null
    private var connectionStateJob: Job? = null
    private var routeStateJob: Job? = null
    private var featureStateJob: Job? = null
    private var tunnelStatusJob: Job? = null
    private var snapshotRefreshJob: Job? = null
    private var snapshotSeq: Long = 0L

    private val localProbeHttp: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .connectTimeout(2_500, TimeUnit.MILLISECONDS)
            .readTimeout(2_500, TimeUnit.MILLISECONDS)
            .followRedirects(false)
            .followSslRedirects(false)
            .build()
    }

    private data class Quadruple<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

    private data class LiveHubActivation(
        val generation: Long,
        val connection: OkHttpHubConnection,
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>,
    )

    internal data class SnapshotReconcileResult(
        val newlySelectedAssistant: SessionKey?,
        val departedSubscriptions: SubscriptionWireDelta?,
        val reviewerChanged: Boolean,
        val nextReviewerKey: SessionKey?,
        val sessionsToSubscribe: List<SessionKey>,
        val terminalsToResubscribe: List<SessionKey>,
        val confirmedRemovalKeys: List<SessionKey> = emptyList(),
    )

    fun reconnectHub() {
        synchronized(runtime.hubStorageLock) { runtime.activeLiveConnection }?.reconnect()
    }

    fun requestLiveSnapshotRefresh(
        expectedHubGen: Long? = null,
        onComplete: ((Boolean) -> Unit)? = null,
    ) {
        val launched = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return@synchronized false
            val hubGen = runtime.lifecycleGen
            val connection = runtime.activeLiveConnection ?: return@synchronized false
            val hubScope = runtime.activeHubScope ?: return@synchronized false
            val childScope = runtime.hubCoroutineScope ?: defaultScope
            val chatTransport = runtime.activeChatTransport ?: return@synchronized false
            val messageTransport = runtime.activeMessageTransport as? HttpMessageTransport ?: return@synchronized false
            val terminalTransport = runtime.activeTerminalTransport ?: return@synchronized false
            val inboxTransport = runtime.activeInboxTransport as? HttpInboxAssistantTransport ?: return@synchronized false
            snapshotRefreshJob?.cancel()
            snapshotRefreshJob = childScope.launch {
                var succeeded = false
                try {
                    succeeded = refreshLiveSnapshot(
                        hubGen = hubGen,
                        connection = connection,
                        hubScope = hubScope,
                        childScope = childScope,
                        chatTransport = chatTransport,
                        messageTransport = messageTransport,
                        terminalTransport = terminalTransport,
                        inboxTransport = inboxTransport,
                    )
                } finally {
                    onComplete?.invoke(succeeded)
                }
            }
            true
        }
        if (!launched) {
            onComplete?.invoke(false)
        }
    }

    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? {
        val trimmedToken = fallbackToken.trim().takeIf(String::isNotEmpty) ?: return null
        val webAuth = synchronized(runtime.hubStorageLock) { runtime.activeWebViewAuth }
        return if (webAuth != null) {
            webAuth.prepareSession(hubUrl, trimmedToken, forceRefresh = forceRefresh)
        } else {
            HubWebViewAuth.WebViewAuthSession(token = trimmedToken, tokenId = null, isDedicatedWebToken = false)
        }
    }

    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        synchronized(runtime.hubStorageLock) { runtime.activeUrlSigner }?.signOrNull(target, fresh = fresh)

    fun probeLocalMacHub(endpoint: String = SpatialAppController.DEFAULT_LOCAL_HUB_URL) {
        val normalized = PairingInputParser.normalizeUrl(endpoint)
            ?.takeIf(PairingInputParser::isLoopbackUrl)
            ?: return
        val expectedGen = synchronized(runtime.hubStorageLock) {
            if (state.value.workspaceMode is WorkspaceMode.Live) return
            localProbeJob?.cancel()
            runtime.lifecycleGen
        }
        state.update { current ->
            current.copy(
                localHubProbe = current.localHubProbe.copy(
                    probing = true,
                    endpoint = normalized,
                    lastError = null,
                ),
            )
        }
        val launched = defaultScope.launch(Dispatchers.IO) {
            val result = runCatching {
                val req = Request.Builder().url("$normalized/api/v1/health").get().build()
                localProbeHttp.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IllegalStateException("http_${resp.code}")
                    }
                    val bodyText = resp.body?.string().orEmpty()
                    SpatialHubEndpoints.parseLocalHealthPayload(normalized, bodyText)
                }
            }
            synchronized(runtime.hubStorageLock) {
                if (!isActive || runtime.lifecycleGen != expectedGen) return@launch
                if (state.value.workspaceMode is WorkspaceMode.Live) return@launch
                val nextProbe = result.getOrElse { err ->
                    LocalHubProbeState(
                        probing = false,
                        detected = false,
                        endpoint = normalized,
                        lastError = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                    )
                }
                state.update { it.copy(localHubProbe = nextProbe) }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen == expectedGen) {
                localProbeJob = launched
            } else {
                launched.cancel()
            }
        }
    }

    fun connectDetectedLocalHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        if (restoreSavedHubIfPresent(app)) {
            state.update { it.copy(settingsOpen = false, activeWebDestination = null) }
            return
        }
        val current = state.value
        val link = current.pairingLinkInput.trim()
        val token = current.pairingTokenInput.trim()
        val probeEndpoint = current.localHubProbe.endpoint.ifBlank { SpatialAppController.DEFAULT_LOCAL_HUB_URL }
        if (link.isNotEmpty() && PairingInputParser.parse(link, token) != null) {
            pairFromInputs(app, link, token)
            return
        }
        if (token.isNotEmpty()) {
            pairFromInputs(app, probeEndpoint, token)
            return
        }
        state.update {
            it.copy(
                pairingLinkInput = it.pairingLinkInput.ifBlank { probeEndpoint },
                settingsOpen = true,
                settingsSection = SettingsSection.Connection,
                activeWebDestination = null,
            )
        }
        probeLocalMacHub(probeEndpoint)
    }

    fun pairFromPrivateHandoff(context: Context, link: String) {
        val parsed = PairingInputParser.parse(link)
        if (parsed == null || !PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = true)) {
            state.update { it.copy(autoPairingInProgress = false, pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        pairWithParsed(context = app, parsed = parsed, isAutoPair = true)
    }

    fun startPasswordLogin(context: Context, hubAddress: String) {
        val app = context.applicationContext
        runtime.appContext = app
        if (SpaceProPasswordLogin.normalizeHttpsHubAddress(hubAddress) == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_https_address")) }
            return
        }
        startPairing(app, isAutoPair = false, passwordLogin = true) {
            SpaceProPasswordLogin.login(app, hubAddress)
        }
    }

    fun enterDemo(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        val demoGen: Long
        val childScope: CoroutineScope
        val previousResources: Pair<DemoHub?, OkHttpHubConnection?>
        synchronized(runtime.hubStorageLock) {
            previousResources = teardownActiveHubLocked(cancelPairing = true)
            demoGen = runtime.lifecycleGen
            childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        }
        onCancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        val localizedContext = SpatialLocale.wrapContext(context)
        childScope.launch {
            val demo = DemoHub.fromAssets(localizedContext, childScope)
            val demoReplyText = localizedContext.getString(R.string.spacepro_demo_synthetic_reply)
            val demoTransport = SpaceProDemoTransport(
                delegate = demo,
                hubStorageLock = runtime.hubStorageLock,
                syntheticItems = runtime.demoSyntheticItems,
                state = state,
                replyText = demoReplyText,
            )
            val attached = synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen) {
                    false
                } else {
                    runtime.activeDemoHub = demo
                    runtime.activeChatTransport = demoTransport
                    runtime.activeMessageTransport = demoTransport
                    runtime.activeHubScope = demo.hubScope
                    runtime.activeHubId = null
                    runtime.activeHubUrl = null
                    runtime.activeCandidates = emptyList()
                    runtime.activeToken = null
                    runtime.activeFingerprint = null
                    runtime.activeSystemOrigins = emptySet()
                    true
                }
            }
            if (!attached) {
                demo.close()
                return@launch
            }

            val assistantInfo = runCatching { demo.assistant() }.getOrNull()
            val mainId = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
            val machines = runCatching { demo.machines() }.getOrDefault(emptyList())
            val sessions = runCatching { demo.sessions() }.getOrDefault(emptyList())
            val interactions = runCatching { demo.interactions() }.getOrDefault(emptyList())
            val demoInbox = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrDefault(emptyList())
            val demoNow = Instant.now()
            val demoZone = ZoneId.systemDefault()
            val demoToday = demoNow.atZone(demoZone).toLocalDate()
            val demoTodos = listOf(
                Todo(
                    id = "demo-todo-1",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_review_pr),
                    dueDate = demoToday.toString(),
                    priority = "high",
                    stage = "review",
                    createdAt = demoNow.minusSeconds(3_600L).toString(),
                    updatedAt = demoNow.minusSeconds(1_200L).toString(),
                ),
                Todo(
                    id = "demo-todo-2",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_verify_build),
                    dueDate = demoToday.plusDays(1).toString(),
                    stage = "verify",
                    createdAt = demoNow.minusSeconds(7_200L).toString(),
                    updatedAt = demoNow.minusSeconds(3_600L).toString(),
                ),
                Todo(
                    id = "demo-todo-3",
                    title = localizedContext.getString(R.string.spacepro_demo_todo_ship_notes),
                    doneAt = demoNow.minusSeconds(86_400L).toString(),
                    createdAt = demoNow.minusSeconds(172_800L).toString(),
                    updatedAt = demoNow.minusSeconds(86_400L).toString(),
                ),
            )
            val demoLoads = machines.filter { it.online }.mapIndexed { index, machine ->
                machine.id to MetricSample(
                    t = demoNow.epochSecond,
                    cpu = if (index == 0) 34.0 else 61.0,
                    memUsed = if (index == 0) 18L * 1024L * 1024L * 1024L else 12L * 1024L * 1024L * 1024L,
                    memTotal = 32L * 1024L * 1024L * 1024L,
                )
            }.toMap()
            val initialAssistant = sessions.firstOrNull { it.assistant && it.sessionId == mainId }
                ?: sessions.firstOrNull { it.assistant }
            val demoAssistantItems = initialAssistant?.key?.let { key ->
                runCatching { demo.items(key, persona.core.contracts.api.ItemsQuery()).items }.getOrNull()
            }.orEmpty()
            val demoStarred = SpatialStarredMessagesModel.seedDemoState(
                session = initialAssistant,
                items = demoAssistantItems,
                speakerFallback = localizedContext.getString(R.string.spacepro_app_name),
            )
            val initialAgent = sessions.firstOrNull { !it.assistant }
            val initialScreen = machines.firstOrNull()?.let { m ->
                RemoteScreenTarget(
                    machineId = m.id,
                    machineName = m.displayName,
                    demoMode = true,
                    viewOnly = true,
                    os = RemoteScreenTargets.osOf(m),
                )
            }

            val savedDemoWorkspace = runtime.appContext?.let {
                SpatialWorkspacePrefs.load(it, SpatialAppController.DEMO_WORKSPACE_HUB_ID)
            }
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@launch
                state.update { current ->
                    SpatialUiState(
                        workspaceMode = WorkspaceMode.Demo,
                        primaryDestination = current.primaryDestination,
                        selectedLanguageTag = current.selectedLanguageTag,
                        spatialAppearance = current.spatialAppearance,
                        sidebarCollapsed = savedDemoWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                        overviewWindowOpen = current.overviewWindowOpen,
                        savedWorkspace = savedDemoWorkspace,
                        machines = machines,
                        sessions = sessions,
                        mainAssistantSessionId = mainId,
                        selectedAssistantSessionKey = initialAssistant?.key,
                        selectedAgentSessionKey = initialAgent?.key,
                        pendingInteractions = interactions,
                        remoteScreenTargets = initialScreen?.let { mapOf(it.machineId to it) }.orEmpty(),
                        remoteScreenCredentials = RemoteScreenTargets.demoCredentials,
                        activeRemoteScreenMachineId = initialScreen?.machineId,
                        hubParity = HubParitySnapshot(
                            inboxItems = demoInbox,
                            todos = demoTodos,
                            tokenUsage = SpatialParityCodecs.demoTokenUsage(demoToday),
                            extensions = SpatialParityCodecs.demoExtensions(localizedContext),
                            subscriptions = SpatialParityCodecs.demoSubscriptions(),
                            machineLoads = demoLoads,
                        ),
                        knowledge = SpatialKnowledgeState(
                            selectedKind = KnowledgeKind.Projects,
                            entries = SpatialKnowledgeFilesModel.demoEntries(KnowledgeKind.Projects),
                        ),
                        savedPrompts = SpatialSavedPromptsState(
                            prompts = SpatialSavedPromptsModel.demoPrompts(localizedContext),
                            supported = true,
                        ),
                        starredMessages = demoStarred,
                        agentLifecycle = SpatialAgentLifecycleState(
                            prefsLoaded = true,
                            archivesSupported = true,
                            archivedSessions = SpatialAgentLifecycleModel.demoArchivedSessions(machines, localizedContext),
                            archivesLoaded = true,
                        ),
                    )
                }
                sessionStreamCoordinator.attachHubCollectorsLocked(
                    connection = demo,
                    hubGen = demoGen,
                    activeScope = childScope,
                    chatTransport = demo,
                    hubScope = demo.hubScope,
                )
                noticeCollectorJob?.cancel()
                noticeCollectorJob = childScope.launch {
                    demo.notices.collect { note ->
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.lifecycleGen != demoGen || runtime.activeDemoHub !== demo) return@collect
                            state.update { it.copy(bannerNotice = note) }
                        }
                    }
                }
            }

            initialAssistant?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
            }
            initialAgent?.key?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(key, demoGen, demo, demo.hubScope, childScope)
                onEnsureTerminalPreview(key)
            }

            if (runtime.isCurrentHubGen(demoGen)) {
                demo.reconnect()
            }
        }
    }

    fun exitDemo() {
        val previousResources = synchronized(runtime.hubStorageLock) {
            val resources = teardownActiveHubLocked(cancelPairing = true)
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    savedWorkspace = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        onCancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        probeLocalMacHub()
    }

    fun onQrPairingScanned(context: Context, scannedText: String) {
        val parsed = PairingInputParser.parse(scannedText)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        val app = context.applicationContext
        runtime.appContext = app
        synchronized(runtime.hubStorageLock) {
            if (queueReplacementIfPaired(parsed, SecureHubStore.hasStoredHub(app))) return
            pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
        }
    }

    fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        synchronized(runtime.hubStorageLock) {
            if (!hasStoredHub && state.value.workspaceMode !is WorkspaceMode.Live) return@synchronized false
            if (pendingExternalPairing == null) {
                pendingExternalPairing = parsed
                state.update {
                    it.copy(
                        pendingPairLinkConfirmation = parsed.url,
                        settingsOpen = true,
                        settingsSection = SettingsSection.Connection,
                        pairingStatus = PairingStatus.Idle,
                    )
                }
            }
            true
        }

    fun confirmPendingPairLink(context: Context) {
        synchronized(runtime.hubStorageLock) {
            val parsed = pendingExternalPairing ?: return
            pairWithParsed(context.applicationContext, parsed, isAutoPair = false)
        }
    }

    fun dismissPendingPairLink() {
        synchronized(runtime.hubStorageLock) {
            pendingExternalPairing = null
            state.update { it.copy(pendingPairLinkConfirmation = null) }
        }
    }

    fun pairFromInputs(
        context: Context,
        rawLink: String = state.value.pairingLinkInput,
        manualToken: String = state.value.pairingTokenInput,
    ) {
        val app = context.applicationContext
        runtime.appContext = app
        val parsed = PairingInputParser.parse(rawLink, manualToken)
        if (parsed == null) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_input")) }
            return
        }
        pairWithParsed(context = app, parsed = parsed, isAutoPair = false)
    }

    private fun pairWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        isAutoPair: Boolean,
    ) {
        startPairing(context, isAutoPair, passwordLogin = false) { parsed }
    }

    private fun startPairing(
        context: Context,
        isAutoPair: Boolean,
        passwordLogin: Boolean,
        resolveInput: suspend () -> ParsedPairingInput,
    ) {
        val stage = when {
            passwordLogin -> "password_login"
            isAutoPair -> "auto_pair"
            else -> "probe"
        }
        synchronized(runtime.hubStorageLock) {
            dismissPendingPairLink()
            pairing.start(defaultScope) { attempt ->
                pairing.whileCurrent(attempt) {
                    state.update {
                        it.copy(
                            autoPairingInProgress = isAutoPair,
                            settingsOpen = if (isAutoPair) false else it.settingsOpen,
                            activeWebDestination = if (isAutoPair) null else it.activeWebDestination,
                            pairingStatus = PairingStatus.Connecting(stage),
                        )
                    }
                } ?: return@start
                try {
                    val parsed = resolveInput()
                    currentCoroutineContext().ensureActive()
                    completePairingWithParsed(context, parsed, attempt, isAutoPair)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    pairing.whileCurrent(attempt) {
                        state.update {
                            it.copy(
                                pairingStatus = PairingStatus.Failed(
                                    SpatialErrorFormatting.formatPairingFailure(error, it.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                } finally {
                    pairing.whileCurrent(attempt) {
                        state.update { it.copy(autoPairingInProgress = false) }
                    }
                }
            }
        }
    }

    private suspend fun completePairingWithParsed(
        context: Context,
        parsed: ParsedPairingInput,
        attempt: Job,
        isAutoPair: Boolean,
    ) {
        val isLoopbackInitiated = PairingInputParser.isLoopbackPairing(parsed)
        val paired = pairThroughWay(parsed, attempt)
        val activation = pairing.whileCurrent(attempt) {
            val allowedUrls = SpatialHubEndpoints.pairedHubUrls(paired, SecureHubStore.load(context), isLoopbackInitiated)
            if (allowedUrls.isEmpty()) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("invalid_hub_endpoint"),
                    )
                }
                return@whileCurrent null
            }
            val primaryAddress = allowedUrls.first()
            val filteredCandidates = allowedUrls.drop(1)
            val persisted = persistPairedHub(
                context = context,
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
            )
            if (!persisted) {
                state.update {
                    it.copy(
                        autoPairingInProgress = false,
                        pairingStatus = PairingStatus.Failed("secure_storage_unavailable"),
                    )
                }
                return@whileCurrent null
            }
            connectLiveHubLocked(
                hubId = paired.hubId,
                address = primaryAddress,
                token = paired.token,
                fingerprint = paired.fingerprint,
                deviceId = paired.deviceId,
                candidates = filteredCandidates,
                systemOrigins = paired.systemOrigins,
                landOnAssistant = isAutoPair,
            )
        } ?: return
        onCancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (runtime.isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
    }

    private suspend fun pairThroughWay(parsed: ParsedPairingInput, attempt: Job): PairedHub = sshTunnel.pair(
        addresses = listOf(parsed.url) + parsed.alternates,
        loopbackLink = PairingInputParser.isLoopbackPairing(parsed),
        onTunnel = {
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(SpatialAppController.SSH_TUNNEL_STAGE)) }
            }
        },
    ) { addresses, onStage -> redeemPairing(parsed, addresses, attempt, onStage) }

    private suspend fun redeemPairing(
        parsed: ParsedPairingInput,
        addresses: List<String>,
        attempt: Job,
        onStage: (PairingStage) -> Unit,
    ): PairedHub = HubPairingClient(
        expectedHubId = parsed.hubId,
        fingerprint = parsed.fingerprint,
        addresses = addresses,
        version = BuildConfig.VERSION_NAME,
        systemOrigins = parsed.systemOrigins,
    ).use { client ->
        client.pair(
            token = parsed.token,
            deviceName = SpaceProSshTunnel.DEVICE_NAME,
            deviceId = parsed.deviceId,
        ) { progress ->
            onStage(progress.stage)
            pairing.whileCurrent(attempt) {
                state.update { it.copy(pairingStatus = PairingStatus.Connecting(progress.stage.name)) }
            }
        }
    }

    fun applySshRoute() {
        val (connection, tunnels) = synchronized(runtime.hubStorageLock) {
            val connection = runtime.activeLiveConnection ?: return
            val hubId = runtime.activeHubId ?: return
            val address = runtime.activeHubUrl ?: return
            connection to sshTunnel.tunnelsFor(hubId, address)
        }
        connection.updateTunnels(tunnels)
    }

    fun disconnectHub(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        var previousHubId: String? = null
        val previousResources = synchronized(runtime.hubStorageLock) {
            previousHubId = runtime.activeHubId
            val resources = teardownActiveHubLocked(cancelPairing = true)
            clearPersistedHub(app)
            state.update {
                SpatialUiState(
                    selectedLanguageTag = it.selectedLanguageTag,
                    spatialAppearance = it.spatialAppearance,
                    sidebarCollapsed = it.sidebarCollapsed,
                    overviewWindowOpen = it.overviewWindowOpen,
                    savedWorkspace = null,
                    workspaceMode = WorkspaceMode.Unpaired,
                )
            }
            resources
        }
        onCancelVoiceListening()
        previousResources.first?.close()
        previousResources.second?.close()
        previousHubId?.let { sshTunnel.ways.close(it) }
        probeLocalMacHub()
    }

    private fun connectLiveHubLocked(
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
        landOnAssistant: Boolean = false,
    ): LiveHubActivation? {
        val allowedUrls = SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)
        if (allowedUrls.isEmpty()) {
            state.update { it.copy(pairingStatus = PairingStatus.Failed("invalid_hub_endpoint")) }
            return null
        }
        val activeAddress = allowedUrls.first()
        val previousResources = teardownActiveHubLocked(cancelPairing = false)
        val hubGen = runtime.lifecycleGen
        val childScope = runtime.createHubCoroutineScopeLocked(defaultScope)
        val hubScope = HubScope(hubId, UUID.randomUUID().toString())
        val endpoints = allowedUrls.map { Endpoint(it, if (PairingInputParser.isLoopbackUrl(it)) "lan" else "manual") }
        val config = HubConnectionConfig(
            hubId = hubId,
            fingerprint = fingerprint,
            token = token,
            endpoints = endpoints,
            version = BuildConfig.VERSION_NAME,
            systemOrigins = systemOrigins,
            deviceId = deviceId,
            tunnels = sshTunnel.tunnelsFor(hubId, activeAddress),
        )
        lateinit var chatTransport: HubChatTransport
        lateinit var messageTransport: HttpMessageTransport
        lateinit var terminalTransport: HubTerminalTransport
        lateinit var inboxTransport: HttpInboxAssistantTransport
        val connection = OkHttpHubConnection(
            config = config,
            initialNetwork = HubNetwork(id = "spacepro", available = true),
            onReady = { conn ->
                refreshLiveSnapshot(
                    hubGen = hubGen,
                    connection = conn,
                    hubScope = hubScope,
                    childScope = childScope,
                    chatTransport = chatTransport,
                    messageTransport = messageTransport,
                    terminalTransport = terminalTransport,
                    inboxTransport = inboxTransport,
                )
            },
            connectOnCreation = false,
            ways = sshTunnel.ways,
        )
        chatTransport = HubChatTransport(connection)
        messageTransport = HttpMessageTransport(hubScope, connection, childScope)
        terminalTransport = HubTerminalTransport(connection)
        inboxTransport = HttpInboxAssistantTransport(hubId, connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        val tasksApi = HttpTasksApi(connection)
        val extensionMgmt = HttpExtensionManagement(connection, flowOf(true))
        val composerService = HttpChatComposerService(
            hubScope,
            messageTransport,
            connection,
            token,
            onRetryDelivery = { _, _, _, _ -> },
            onPairingExpired = {},
            isCurrent = { runtime.activeHubScope === hubScope },
        )

        runtime.activeLiveConnection = connection
        runtime.activeWebViewAuth = HubWebViewAuth(connection)
        runtime.activeUrlSigner = HubUrlSigner(connection)
        runtime.activeChatTransport = chatTransport
        runtime.activeMessageTransport = messageTransport
        runtime.activeComposerService = composerService
        runtime.activeImageLimits = { connection.imageLimits.value }
        runtime.activeTerminalTransport = terminalTransport
        runtime.activeInboxTransport = inboxTransport
        runtime.activeTasksApi = tasksApi
        runtime.activeReviewApi = HttpReviewApi(connection) { runtime.isCurrentLiveConnection(hubGen, connection) }
        runtime.activeExtensionManagement = extensionMgmt
        runtime.activeHubScope = hubScope
        runtime.activeHubId = hubId
        runtime.activeHubUrl = activeAddress
        runtime.activeCandidates = allowedUrls.drop(1)
        runtime.activeToken = token
        runtime.activeFingerprint = fingerprint
        runtime.activeSystemOrigins = systemOrigins

        val initialWebAccess = runtime.resolveHubWebAccessLocked()
        val savedHubWorkspace = runtime.appContext?.let { SpatialWorkspacePrefs.load(it, hubId) }

        state.update { current ->
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live(activeAddress, hubId, ConnectionState.Connecting),
                primaryDestination = if (landOnAssistant) PrimaryDestination.Assistant else current.primaryDestination,
                selectedLanguageTag = current.selectedLanguageTag,
                spatialAppearance = current.spatialAppearance,
                sidebarCollapsed = savedHubWorkspace?.sidebarCollapsed ?: current.sidebarCollapsed,
                overviewWindowOpen = current.overviewWindowOpen,
                savedWorkspace = savedHubWorkspace,
                hubWebAccess = initialWebAccess,
                localHubProbe = current.localHubProbe.copy(probing = false),
                remoteScreenCredentials = RemoteScreenTargets.credentialsFor(activeAddress, token, fingerprint, systemOrigins),
            )
        }

        sessionStreamCoordinator.attachHubCollectorsLocked(
            connection = connection,
            hubGen = hubGen,
            activeScope = childScope,
            chatTransport = chatTransport,
            hubScope = hubScope,
        )
        connectionStateJob?.cancel()
        connectionStateJob = childScope.launch {
            connection.state.collect { connState ->
                var reviewsToRefresh = emptyList<SessionKey>()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    val refreshedWeb = runtime.resolveHubWebAccessLocked()
                    state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        val liveUrl = connection.route.value?.endpoint?.url ?: mode.hubAddress
                        if (connState == ConnectionState.Online) {
                            reviewsToRefresh = current.sessionReviews.entries
                                .filter { (_, st) -> st.status?.running == true || st.error != null || st.pickerOpen }
                                .map { it.key }
                        }
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = liveUrl, connectionState = connState),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(liveUrl, token, fingerprint, systemOrigins),
                        )
                    }
                }
                reviewsToRefresh.forEach(onRefreshSessionReview)
            }
        }
        featureStateJob?.cancel()
        featureStateJob = childScope.launch {
            connection.serverFeatures.collect { features ->
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    state.update { it.copy(hubFeatures = features) }
                }
                starredMessagesCoordinator.onHubFeaturesChanged()
                agentLifecycleCoordinator.onHubFeaturesChanged(features, hubGen)
            }
        }
        tunnelStatusJob?.cancel()
        tunnelStatusJob = childScope.launch {
            combine(connection.state, connection.tunnel) { connState, tunnel -> (connState == ConnectionState.Online) to (tunnel != null) }
                .collect { (online, routed) ->
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                        sshTunnel.show(hubId, online, routed)
                    }
                }
        }
        sshTunnel.show(hubId)
        routeStateJob?.cancel()
        routeStateJob = childScope.launch {
            connection.route.collect { route ->
                val url = route?.endpoint?.url ?: return@collect
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return@collect
                    val refreshedWeb = runtime.resolveHubWebAccessLocked()
                    state.update { current ->
                        val mode = current.workspaceMode as? WorkspaceMode.Live ?: return@update current
                        current.copy(
                            workspaceMode = mode.copy(hubAddress = url),
                            hubWebAccess = refreshedWeb,
                            remoteScreenCredentials = RemoteScreenTargets.credentialsFor(url, token, fingerprint, systemOrigins),
                        )
                    }
                }
            }
        }
        return LiveHubActivation(
            generation = hubGen,
            connection = connection,
            previousResources = previousResources,
        )
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun reconcileLiveSnapshotLocked(
        machines: List<Machine>?,
        sessions: List<Session>?,
        interactions: List<Interaction>?,
        mainAssistantId: String? = null,
    ): SnapshotReconcileResult {
        var newlySelectedAssistant: SessionKey? = null
        var departedReviewerKey: SessionKey? = null
        var nextReviewerKey: SessionKey? = null
        var reviewerChanged = false
        // Reconcile against RAW authoritative Hub sessions first so preserved Starred stubs cannot mask removals (P1-#5).
        val confirmedRemovals = if (sessions != null) {
            agentLifecycleCoordinator.reconcileSessionsLocked(sessions, complete = true)
        } else {
            emptyList()
        }
        if (confirmedRemovals.isNotEmpty()) {
            confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
        }
        val mergedSessions = sessions?.let { runtime.mergePreservedSearchSessionsLocked(it) }
        val effectiveMainId = mainAssistantId?.takeIf(String::isNotBlank) ?: state.value.mainAssistantSessionId
        val initialAssistant = mergedSessions?.firstOrNull { it.assistant && it.sessionId == effectiveMainId }
            ?: mergedSessions?.firstOrNull { it.assistant }
        state.update { current ->
            val selected = current.selectedAssistantSessionKey ?: initialAssistant?.key
            newlySelectedAssistant = selected.takeIf { current.selectedAssistantSessionKey == null }
            val refreshed = current.copy(
                machines = machines ?: current.machines,
                sessions = mergedSessions ?: current.sessions,
                mainAssistantSessionId = mainAssistantId?.takeIf(String::isNotBlank) ?: current.mainAssistantSessionId,
                selectedAssistantSessionKey = selected,
            )
            val updated = if (interactions == null) refreshed else refreshed.withPendingInteractions(interactions)
            val previousKey = sessionStreamCoordinator.subwindowSessionKey(current)
            nextReviewerKey = sessionStreamCoordinator.subwindowSessionKey(updated)
            reviewerChanged = interactions != null && current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                (updated.subwindowMode != current.subwindowMode || previousKey != nextReviewerKey)
            departedReviewerKey = previousKey?.takeIf { reviewerChanged && it != nextReviewerKey }
            updated
        }
        val departed = departedReviewerKey?.let { sessionStreamCoordinator.buildCleanupDeltaLocked(listOf(it)) }
        val subPair = synchronized(runtime.terminalGridsLock) {
            sessionStreamCoordinator.snapshotAndTrackReconnectLocked(
                newlySelectedAssistant = newlySelectedAssistant,
                reviewerChanged = reviewerChanged,
                nextReviewerKey = nextReviewerKey,
            )
        }
        return SnapshotReconcileResult(
            newlySelectedAssistant = newlySelectedAssistant,
            departedSubscriptions = departed,
            reviewerChanged = reviewerChanged,
            nextReviewerKey = nextReviewerKey,
            sessionsToSubscribe = subPair.first,
            terminalsToResubscribe = subPair.second,
            confirmedRemovalKeys = confirmedRemovals,
        )
    }

    suspend fun refreshLiveSnapshot(
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: HubTerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
        driftRetryAttempt: Int = 0,
    ): Boolean {
        val (fetchSnapshotSeq, startEventSeq, startInteractionsSeq) = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return false
            snapshotSeq += 1L
            Triple(snapshotSeq, runtime.sessionsEventSeq, runtime.interactionsEventSeq)
        }
        // Parallel snapshot hydration cuts reconnect latency up to 4x vs sequential fetches.
        val (machines, sessions, interactions, assistantInfo) = coroutineScope {
            val m = async { runCatching { chatTransport.machines() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val s = async { runCatching { chatTransport.sessions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val i = async { runCatching { chatTransport.interactions() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            val a = async { runCatching { inboxTransport.assistant() }.onFailure { if (it is CancellationException) throw it }.getOrNull() }
            Quadruple(m.await(), s.await(), i.await(), a.await())
        }
        val mainAssistantId: String? = (assistantInfo?.get("main") as? JsonPrimitive)?.contentOrNull
        val dictationSettings: HubDictationSettings? = assistantInfo?.let(SpatialParityCodecs::parseHubDictationSettings)
        var needDriftRetry = false
        var sessionsReconciled = false
        val reconciled = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return false
            // Drop stale overlapping snapshot fetch when a newer snapshot was already started.
            if (snapshotSeq != fetchSnapshotSeq) return false
            if (dictationSettings != null) {
                state.update { it.copy(dictationSettings = dictationSettings) }
            }
            // Replay any concurrent WebSocket session/interaction deltas onto the HTTP snapshot so neither
            // newer live updates nor other machines' sessions/approvals are dropped.
            val authoritativeSessions = sessions?.let { raw ->
                val replayed = runtime.replaySessionsSinceLocked(raw, startEventSeq)
                if (replayed == null) needDriftRetry = true
                replayed
            }
            val authoritativeInteractions = interactions?.let { raw ->
                val replayed = runtime.replayInteractionsSinceLocked(raw, startInteractionsSeq)
                if (replayed == null) needDriftRetry = true
                replayed
            }
            sessionsReconciled = authoritativeSessions != null
            reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = authoritativeSessions,
                interactions = authoritativeInteractions,
                mainAssistantId = mainAssistantId,
            )
        }
        if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
        reconciled.confirmedRemovalKeys.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
        messageTransport.onReady()
        reconciled.departedSubscriptions?.let(sessionStreamCoordinator::dispatchWireDelta)
        reconciled.newlySelectedAssistant?.let { key ->
            sessionStreamCoordinator.loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = chatTransport,
                hubScope = hubScope,
                activeScope = childScope,
            )
        }
        if (reconciled.reviewerChanged) {
            reconciled.nextReviewerKey?.let { key ->
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        val alreadyLoading = buildSet {
            reconciled.newlySelectedAssistant?.let(::add)
            if (reconciled.reviewerChanged) reconciled.nextReviewerKey?.let(::add)
        }
        reconciled.sessionsToSubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            sessionStreamCoordinator.sendSessionSubscribeIfStillTracked(connection, key, hubGen)
            val needsReconnectRecovery = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == hubGen && runtime.activeHubScope === hubScope &&
                    key !in alreadyLoading &&
                    state.value.itemsLoadBySession[key]?.anchored != true &&
                    state.value.itemsLoadBySession[key]?.errorKind != ItemsErrorKind.Unavailable
            }
            if (needsReconnectRecovery) {
                sessionStreamCoordinator.loadSessionItemsFor(
                    sessionKey = key,
                    hubGen = hubGen,
                    transport = chatTransport,
                    hubScope = hubScope,
                    activeScope = childScope,
                )
            }
        }
        reconciled.terminalsToResubscribe.forEach { key ->
            if (!runtime.isCurrentLiveConnection(hubGen, connection)) return false
            sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = connection,
                terminalTransport = terminalTransport,
                sessionKey = key,
            )
        }
        parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)
        savedPromptsCoordinator.refreshSavedPrompts()
        starredMessagesCoordinator.refreshStarredOnReconnect()
        agentLifecycleCoordinator.refreshPreferences()
        if (needDriftRetry && driftRetryAttempt < 1) {
            return refreshLiveSnapshot(
                hubGen = hubGen,
                connection = connection,
                hubScope = hubScope,
                childScope = childScope,
                chatTransport = chatTransport,
                messageTransport = messageTransport,
                terminalTransport = terminalTransport,
                inboxTransport = inboxTransport,
                driftRetryAttempt = driftRetryAttempt + 1,
            )
        }
        return sessionsReconciled
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun teardownActiveHubLocked(cancelPairing: Boolean = true): Pair<DemoHub?, OkHttpHubConnection?> {
        pendingExternalPairing = null
        runtime.lifecycleGen += 1
        if (cancelPairing) pairing.cancel()
        localProbeJob?.cancel()
        localProbeJob = null
        sessionStreamCoordinator.clearForTeardownLocked()
        parityCoordinator.clearLocked()
        noticeCollectorJob?.cancel()
        connectionStateJob?.cancel()
        routeStateJob?.cancel()
        featureStateJob?.cancel()
        tunnelStatusJob?.cancel()
        snapshotRefreshJob?.cancel()
        snapshotRefreshJob = null
        snapshotSeq += 1L
        runtime.cancelHubScopeLocked()
        tunnelStatusJob = null
        sshTunnel.show(null)
        noticeCollectorJob = null
        connectionStateJob = null
        routeStateJob = null
        featureStateJob = null
        // Clear decoded chat images so prior hub media never persists in RAM across disconnect/switch/demo exit.
        SpatialImageCache.clear()
        // Drop photos held or in-flight from the replaced workspace.
        (state.value.pendingPhotos.values.flatten() + state.value.sendingPhotos.values.flatten())
            .forEach(photoCoordinator::deleteLocalPhoto)
        val previousResources = runtime.clearHandlesForTeardownLocked()
        approvalCoordinator.clearForTeardownLocked()
        knowledgeAndFilesCoordinator.clearLocked()
        savedPromptsCoordinator.clearLocked()
        starredMessagesCoordinator.clearLocked()
        agentLifecycleCoordinator.clearLocked()
        state.update {
            it.copy(
                approvalReceipt = null,
                hubFeatures = emptySet(),
                sessionReviews = emptyMap(),
                secondOpinions = emptyMap(),
                savedPrompts = SpatialSavedPromptsState(),
                starredMessages = SpatialStarredMessagesState(),
                highlightedMessageTarget = null,
                agentLifecycle = SpatialAgentLifecycleState(),
                inboxThreads = emptyMap(),
                inboxDoneHistory = emptyList(),
                inboxDoneHistoryLoading = false,
                knowledge = SpatialKnowledgeState(),
                sessionFilesBySession = emptyMap(),
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
            )
        }
        synchronized(runtime.terminalGridsLock) {
            terminalCoordinator.clearGridsLocked()
            sessionStreamCoordinator.clearTrackedSessionsLocked()
            messageSendCoordinator.clearRetryOpIdsLocked()
        }
        return previousResources
    }

    private fun persistPairedHub(
        context: Context,
        hubId: String,
        address: String,
        token: String,
        fingerprint: String?,
        deviceId: String?,
        candidates: List<String> = emptyList(),
        systemOrigins: Set<String> = emptySet(),
    ): Boolean = SecureHubStore.save(
        context,
        SecureHubStore.StoredHub(
            hubId = hubId,
            address = address,
            token = token,
            fingerprint = fingerprint,
            deviceId = deviceId,
            candidates = candidates,
            systemOrigins = systemOrigins,
        ),
    )

    private fun clearPersistedHub(context: Context) {
        SecureHubStore.clear(context)
    }

    fun restoreSavedHubIfPresent(context: Context): Boolean {
        val activation = synchronized(runtime.hubStorageLock) {
            if (runtime.activeLiveConnection != null || runtime.activeDemoHub != null || pairing.hasAttempt) {
                return runtime.activeLiveConnection != null
            }
            val stored = SecureHubStore.load(context) ?: return false
            connectLiveHubLocked(
                hubId = stored.hubId,
                address = stored.address,
                token = stored.token,
                fingerprint = stored.fingerprint,
                deviceId = stored.deviceId,
                candidates = stored.candidates,
                systemOrigins = stored.systemOrigins,
            ) ?: return false
        }
        onCancelVoiceListening()
        activation.previousResources.first?.close()
        activation.previousResources.second?.close()
        if (runtime.isCurrentLiveConnection(activation.generation, activation.connection)) {
            activation.connection.reconnect()
        }
        return true
    }
}

/**
 * Wraps [DemoHub] so locally forked or restored Demo Agent sessions support transcript hydration and
 * interactive message sending without failing with `demo_missing` (strictly local to SpacePro Demo mode).
 */
internal class SpaceProDemoTransport(
    private val delegate: DemoHub,
    private val hubStorageLock: Any,
    private val syntheticItems: MutableMap<SessionKey, MutableList<Item>>,
    private val state: MutableStateFlow<SpatialUiState>,
    private val replyText: String,
) : ChatTransport by delegate, MessageTransport by delegate {
    private val seenClientMessageIds = HashMap<String, Unit>()

    override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
        val local = synchronized(hubStorageLock) { syntheticItems[session]?.toList() }
        if (local == null) return delegate.items(session, query)
        val before = query.beforeSeq
        val after = query.afterSeq
        val from = query.fromSeq
        val matches = local.filter {
            (before == null || it.seq < before) &&
                (after == null || it.seq > after) &&
                (from == null || it.seq in from..query.throughSeq!!)
        }
        val forward = query.afterSeq != null || query.fromSeq != null
        val selected = if (forward) matches.take(50) else matches.takeLast(50)
        return ItemsResponse(
            items = selected,
            history = "demo-local",
            fromSeq = query.afterSeq ?: selected.firstOrNull()?.seq,
            toSeq = selected.lastOrNull()?.seq ?: query.afterSeq,
            hasMore = !forward && matches.size > selected.size,
            moreAfter = forward && matches.size > selected.size,
        )
    }

    override suspend fun fullItem(session: SessionKey, itemId: String): Item {
        val local = synchronized(hubStorageLock) { syntheticItems[session]?.firstOrNull { it.id == itemId } }
        return local ?: delegate.fullItem(session, itemId)
    }

    override suspend fun send(request: MessageRequest): MessageTransportResult {
        val localResult = synchronized(hubStorageLock) {
            val list = syntheticItems[request.session] ?: return@synchronized null
            if (request.text.isBlank() || request.clientMessageId.isBlank()) {
                return@synchronized MessageTransportResult.HubError(
                    code = "invalid_request",
                    delivered = "no",
                    error = "Empty message",
                )
            }
            if (seenClientMessageIds.put(request.clientMessageId, Unit) != null) {
                return@synchronized MessageTransportResult.Accepted
            }
            val prevSeq = list.lastOrNull()?.seq ?: 0
            val now = Instant.now().toString()
            val userItem = Item(
                id = request.clientMessageId,
                seq = prevSeq + 1,
                ts = now,
                role = "user",
                kind = "text",
                text = request.text,
            )
            val replyItem = Item(
                id = UUID.randomUUID().toString(),
                seq = prevSeq + 2,
                ts = now,
                role = "assistant",
                kind = "text",
                text = replyText,
            )
            list.add(userItem)
            list.add(replyItem)
            val updatedList = list.toList()
            state.update { current ->
                current.copy(
                    itemsBySession = current.itemsBySession + (request.session to updatedList),
                    sessions = current.sessions.map { row ->
                        if (row.key == request.session) {
                            row.copy(updatedAt = now, lastText = replyText, status = "done")
                        } else {
                            row
                        }
                    },
                )
            }
            MessageTransportResult.Accepted
        }
        return localResult ?: delegate.send(request)
    }
}
