package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlin.coroutines.EmptyCoroutineContext
import kotlinx.serialization.json.decodeFromJsonElement
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxFolded
import persona.core.contracts.api.MailReplyTarget
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HttpMachineMetricsApi
import persona.core.hub.OkHttpHubConnection
import java.time.Instant
import java.util.UUID

/**
 * Coordinates Hub parity snapshot hydration (Inbox, To-dos, Machine loads, Usage, Extensions),
 * optimistic native workbench mutations with error rollback, New Assistant chat creation,
 * and lazy chat-image fetches — strictly guarded by [hubStorageLock] and monotonic hub generations.
 */
internal class SpatialParityCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeChatTransportLocked: () -> ChatTransport?,
    private val activeInboxTransportLocked: () -> InboxAssistantTransport?,
    private val activeTasksApiLocked: () -> TasksApi?,
    private val activeExtensionManagementLocked: () -> HttpExtensionManagement?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentHubGen: (Long) -> Boolean,
    private val isCurrentLiveConnection: (Long, OkHttpHubConnection) -> Boolean,
    private val onSelectAssistantSession: (SessionKey, Long?, SessionKey?) -> Unit,
    private val onInvalidateMetricsHistoryLocked: () -> Unit = {},
    private val onNextTelemetryOrderSeqLocked: () -> Long = { 0L },
    private val onCanApplyGlobalMetricsUnsupportedLocked: (dashboardOrderSeq: Long) -> Boolean = { true },
    private val onDeferGlobalMetricsUnsupportedLocked: (dashboardOrderSeq: Long) -> Unit = {},
    private val onCanApplyDashboardHourForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanApplyDashboardSampleForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanApplyDashboardUsageForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onCanOmitMachineInDashboardLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> true },
    private val onHasNewerInFlightHourHistoryForMachineLocked: (machineId: String, dashboardOrderSeq: Long) -> Boolean = { _, _ -> false },
    private val onDashboardMetricsAppliedLocked: (
        presentMachineIds: Set<String>,
        authoritativeHourIds: Set<String>,
        authoritativeSampleIds: Set<String>,
        authoritativeUsageIds: Set<String>,
        dashboardOrderSeq: Long,
        invalidateOmitted: Boolean,
        deferredEmptyHourClearIds: Set<String>,
        nonEmptyHourUpdatedIds: Set<String>,
        omittedKnownIds: Set<String>,
    ) -> Unit = { _, _, _, _, _, _, _, _, _ -> },
) {
    private var paritySyncJob: Job? = null
    private var metricsCacheHubGen: Long = -1L
    private var metricsCache: HttpMachineMetricsApi.Cache = HttpMachineMetricsApi.Cache()
    /**
     * Bounded per-machine ring of decoded `MachineMetrics` object identities observed from [metricsCache]
     * in this hub generation. Recorded immediately when `dashboard()` returns (even if the parity coroutine
     * is later cancelled while awaiting unrelated requests) so cached 503 repeats can never look authoritative.
     */
    private val seenDashboardInstancesByMachine = HashMap<String, ArrayDeque<persona.core.contracts.MachineMetrics>>()

    private fun metricsCacheForHubLocked(hubGen: Long): HttpMachineMetricsApi.Cache {
        if (metricsCacheHubGen != hubGen) {
            metricsCacheHubGen = hubGen
            metricsCache = HttpMachineMetricsApi.Cache()
            seenDashboardInstancesByMachine.clear()
        }
        return metricsCache
    }

    /** Resets the HTTP metrics fallback cache (preserving observed-instance identity tracking across in-flight calls). Caller MUST hold [hubStorageLock]. */
    internal fun resetMetricsHttpCacheLocked() {
        metricsCache = HttpMachineMetricsApi.Cache()
    }

    /** Records decoded dashboard instances immediately under [hubStorageLock] and returns newly decoded machine IDs. */
    internal fun classifyAndRecordDashboardFetchLocked(
        hubGen: Long,
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>,
    ): Set<String> {
        metricsCacheForHubLocked(hubGen)
        val freshlyDecoded = HashSet<String>(fullMetrics.size)
        fullMetrics.forEach { (id, incoming) ->
            val ring = seenDashboardInstancesByMachine.getOrPut(id) { ArrayDeque() }
            val alreadySeen = ring.any { it === incoming }
            if (!alreadySeen) {
                freshlyDecoded.add(id)
                ring.addLast(incoming)
                while (ring.size > MAX_SEEN_CACHE_INSTANCES_PER_MACHINE) ring.removeFirst()
            }
        }
        return freshlyDecoded
    }

    private data class DashboardFetchOutcome(
        val machines: Map<String, persona.core.contracts.MachineMetrics>,
        val freshlyDecodedIds: Set<String>,
    )

    private var paritySyncSeq: Long = 0L
    /** Non-null from lock reservation until coroutine completion so concurrent automatic refreshes coalesce atomically. */
    private var paritySyncInFlightSeq: Long? = null
    private val inboxThreadJobs = mutableMapOf<String, Job>()
    private val inboxThreadSeq = mutableMapOf<String, Long>()

    /** Cancels any in-flight parity refresh and inbox thread loads; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        paritySyncSeq += 1L
        paritySyncInFlightSeq = null
        paritySyncJob?.cancel()
        paritySyncJob = null
        inboxThreadJobs.values.forEach { it.cancel() }
        inboxThreadJobs.clear()
        inboxThreadSeq.clear()
    }

    /** Refreshes Hub parity snapshot (Inbox, To-dos, Machine loads, Usage, Extensions) for native workbenches. */
    fun refreshHubParity(coalesceIfActive: Boolean = false) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val demo: DemoHub?
        val childScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            childScope = activeScopeLocked() ?: defaultScope
        }
        if (connection != null) {
            refreshHubParityFor(hubGen, connection, childScope, coalesceIfActive = coalesceIfActive)
            return
        }
        if (demo != null) {
            childScope.launch(Dispatchers.IO) {
                val refreshed = runCatching { SpatialParityCodecs.parseInboxItems(demo.inbox()) }.getOrNull() ?: return@launch
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeDemoHubLocked() !== demo) return@launch
                    state.update { current ->
                        // Keep local stateful demo mutations & Wave 36 enrichments across demo parity refreshes.
                        val prevById = current.hubParity.inboxItems.associateBy { it.id }
                        val merged = refreshed.map { item ->
                            val prev = prevById[item.id] ?: return@map item
                            item.copy(
                                done = prev.done,
                                doneBy = prev.doneBy,
                                unread = prev.unread,
                                version = prev.version ?: item.version,
                                folder = prev.folder,
                                folderBy = prev.folderBy,
                                suggestion = prev.suggestion,
                                muteOptions = prev.muteOptions.ifEmpty { item.muteOptions },
                                linkedStatusLine = prev.linkedStatusLine ?: item.linkedStatusLine,
                            )
                        }
                        current.copy(hubParity = current.hubParity.copy(inboxItems = merged, loading = false))
                    }
                }
            }
        }
    }

    fun refreshHubParityFor(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
        coalesceIfActive: Boolean = false,
    ) {
        val seq: Long
        val inbox: InboxAssistantTransport?
        val tasks: TasksApi?
        val extMgmt: HttpExtensionManagement?
        val token: String?
        val baseUrl: String?
        val hubMetricsCache: HttpMachineMetricsApi.Cache
        val dashboardOrderSeq: Long
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return
            if (coalesceIfActive && (paritySyncInFlightSeq != null || paritySyncJob?.isActive == true)) return
            paritySyncSeq += 1L
            seq = paritySyncSeq
            paritySyncInFlightSeq = seq
            paritySyncJob?.cancel()
            paritySyncJob = null
            inbox = activeInboxTransportLocked()
            tasks = activeTasksApiLocked()
            extMgmt = activeExtensionManagementLocked()
            token = activeTokenLocked()
            baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked()
            hubMetricsCache = metricsCacheForHubLocked(hubGen)
            dashboardOrderSeq = onNextTelemetryOrderSeqLocked()
            state.update { it.copy(hubParity = it.hubParity.copy(loading = true)) }
        }

        val job = childScope.launch(Dispatchers.IO, start = CoroutineStart.LAZY) {
            try {
                coroutineScope {
                val inboxDeferred = async {
                    if (inbox == null) null
                    else runCatching { SpatialParityCodecs.parseInboxItems(inbox.inbox("0", InboxFolded.Include)) }.getOrNull()
                }
                val todoListDeferred = async {
                    if (tasks == null) null
                    else runCatching { tasks.todoList() }.getOrNull()
                }
                val usageDeferred = async {
                    if (token == null || baseUrl == null) null
                    else runCatching {
                        val assistantMgmt = HttpAssistantManagement(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                        )
                        coroutineScope {
                            val daysReq = async { runCatching { assistantMgmt.usageDays(30).days }.getOrNull() }
                            val hoursReq = async { runCatching { assistantMgmt.usageHours(7) }.getOrNull() }
                            val projectsReq = async { runCatching { assistantMgmt.usageProjects() }.getOrNull() }
                            val days = daysReq.await() ?: return@coroutineScope null
                            SpatialParityCodecs.summarizeTokenUsage(
                                days = days,
                                activeWindowsCount = 0,
                                hourlyUsage = hoursReq.await(),
                                projectUsage = projectsReq.await(),
                            )
                        }
                    }.getOrNull()
                }
                val extensionsListingDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.listing() }.getOrNull()
                }
                val subscriptionsDeferred = async {
                    if (extMgmt == null) null
                    else runCatching { extMgmt.subscriptionSummary() }.getOrNull()
                }
                val metricsDeferred = async {
                    if (token == null || baseUrl == null) null
                    else try {
                        val dashboard = HttpMachineMetricsApi(
                            baseUrl = baseUrl,
                            token = token,
                            client = connection.http.client,
                            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
                            cache = hubMetricsCache,
                        ).dashboard()
                        val byMachine = dashboard.machines.associateBy { it.machineId }
                        val freshlyDecodedIds = synchronized(hubStorageLock) {
                            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                                emptySet()
                            } else {
                                classifyAndRecordDashboardFetchLocked(hubGen, byMachine)
                            }
                        }
                        Result.success(DashboardFetchOutcome(byMachine, freshlyDecodedIds))
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (err: Exception) {
                        Result.failure<DashboardFetchOutcome>(err)
                    }
                }

                val inboxItems = inboxDeferred.await()
                val todoSnapshot = todoListDeferred.await()
                val usage = usageDeferred.await()
                val extensionsListing = extensionsListingDeferred.await()
                val subscriptions = subscriptionsDeferred.await()
                val metricsResult = metricsDeferred.await()
                val metricsOutcome = metricsResult?.getOrNull()
                val fullMetrics = metricsOutcome?.machines
                val freshlyDecodedIds = metricsOutcome?.freshlyDecodedIds
                val metricsUnsupported = metricsResult?.exceptionOrNull() is persona.core.contracts.api.MetricsUnavailable

                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen ||
                        activeLiveConnectionLocked() !== connection ||
                        paritySyncSeq != seq
                    ) return@coroutineScope
                    applyParityResultLocked(
                        hubGen = hubGen,
                        dashboardOrderSeq = dashboardOrderSeq,
                        inboxItems = inboxItems,
                        todos = todoSnapshot?.todos,
                        todoClosedCursors = todoSnapshot?.closedCursors,
                        usage = usage,
                        extensions = extensionsListing?.extensions,
                        extensionsCanInstall = extensionsListing?.canInstall,
                        extensionsMarketsEnabled = extensionsListing?.markets,
                        subscriptions = subscriptions,
                        fullMetrics = fullMetrics,
                        freshlyDecodedIds = freshlyDecodedIds,
                        metricsUnsupported = metricsUnsupported,
                    )
                }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (paritySyncInFlightSeq == seq) {
                        paritySyncInFlightSeq = null
                    }
                    if (paritySyncSeq == seq) {
                        paritySyncJob = null
                    }
                }
            }
        }
        val shouldStart = synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                paritySyncSeq == seq
            ) {
                paritySyncJob = job
                true
            } else {
                if (paritySyncInFlightSeq == seq) {
                    paritySyncInFlightSeq = null
                }
                job.cancel()
                false
            }
        }
        if (shouldStart) {
            job.start()
        }
    }

    /** Applies a parity/dashboard result under [hubStorageLock] with cache-repeat and cross-request order fencing. */
    internal fun applyParityResultLocked(
        hubGen: Long,
        dashboardOrderSeq: Long,
        inboxItems: List<InboxItemSummary>? = null,
        todos: List<Todo>? = null,
        todoClosedCursors: List<TodoHistoryCursor>? = null,
        usage: TokenUsageSummary? = null,
        extensions: List<persona.core.contracts.api.HubExtension>? = null,
        extensionsCanInstall: Boolean? = null,
        extensionsMarketsEnabled: Boolean? = null,
        subscriptions: List<persona.core.contracts.api.SubscriptionSummaryLine>? = null,
        fullMetrics: Map<String, persona.core.contracts.MachineMetrics>? = null,
        freshlyDecodedIds: Set<String>? = null,
        metricsUnsupported: Boolean = false,
    ) {
        metricsCacheForHubLocked(hubGen)
        val applyGlobalUnsupported = metricsUnsupported && onCanApplyGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        val decodedIds = if (!metricsUnsupported && fullMetrics != null) {
            freshlyDecodedIds ?: classifyAndRecordDashboardFetchLocked(hubGen, fullMetrics)
        } else {
            emptySet()
        }
        // If any returned machine instance came from HttpMachineMetricsApi.Cache (manager 503 fallback),
        // the dashboard payload is partial and MUST NOT authorize removing omitted machines.
        val membershipAuthoritative = !metricsUnsupported && fullMetrics != null &&
            (fullMetrics.isEmpty() || decodedIds.size == fullMetrics.size)
        val authoritativeHourIds = if (!metricsUnsupported && fullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardHourForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        val authoritativeSampleIds = if (!metricsUnsupported && fullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardSampleForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        val authoritativeUsageIds = if (!metricsUnsupported && fullMetrics != null) {
            decodedIds.filterTo(HashSet()) { id ->
                onCanApplyDashboardUsageForMachineLocked(id, dashboardOrderSeq)
            }
        } else {
            emptySet()
        }
        if (applyGlobalUnsupported) {
            resetMetricsHttpCacheLocked()
            onInvalidateMetricsHistoryLocked()
        } else if (metricsUnsupported) {
            onDeferGlobalMetricsUnsupportedLocked(dashboardOrderSeq)
        } else if (fullMetrics != null) {
            val prevMetrics = state.value.hubParity.machineMetrics
            val deferredEmptyHourClearIds = authoritativeHourIds.filterTo(HashSet()) { id ->
                fullMetrics[id]?.points.isNullOrEmpty() &&
                    onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
            }
            val nonEmptyHourUpdatedIds = decodedIds.filterTo(HashSet()) { id ->
                val incomingPts = fullMetrics[id]?.points.orEmpty()
                incomingPts.isNotEmpty() && (
                    id in authoritativeHourIds ||
                        SpatialMachineTelemetryModel.hasStrictlyFresherPoints(
                            prevMetrics[id]?.points.orEmpty(),
                            incomingPts,
                        )
                    )
            }
            val omittedKnownIds = if (membershipAuthoritative) {
                buildSet {
                    addAll(prevMetrics.keys)
                    addAll(state.value.hubParity.machineLoads.keys)
                    addAll(state.value.machineTelemetry.historyByMachine.keys)
                }.filterTo(HashSet()) { it !in fullMetrics }
            } else {
                emptySet()
            }
            onDashboardMetricsAppliedLocked(
                decodedIds,
                authoritativeHourIds,
                authoritativeSampleIds,
                authoritativeUsageIds,
                dashboardOrderSeq,
                membershipAuthoritative,
                deferredEmptyHourClearIds,
                nonEmptyHourUpdatedIds,
                omittedKnownIds,
            )
        }
        state.update { current ->
            val prev = current.hubParity
            val mergedMetrics = when {
                applyGlobalUnsupported -> emptyMap()
                !metricsUnsupported && fullMetrics != null -> buildMap(fullMetrics.size) {
                    fullMetrics.forEach { (id, incoming) ->
                        val existing = prev.machineMetrics[id]
                        val allowHour = id in authoritativeHourIds
                        val allowSample = id in authoritativeSampleIds
                        val allowUsage = id in authoritativeUsageIds
                        val canClearHour = allowHour && !onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
                        val incomingLatest = incoming.latest
                        val existingLatest = existing?.latest
                        val timestampFresherSample = id in decodedIds &&
                            incomingLatest != null &&
                            existingLatest != null &&
                            incomingLatest.t > existingLatest.t
                        val timestampFresherHour = id in decodedIds &&
                            SpatialMachineTelemetryModel.hasStrictlyFresherPoints(
                                existing?.points.orEmpty(),
                                incoming.points,
                            )
                        val baseMerged = when {
                            canClearHour && allowSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = true,
                                authoritativeDashboard = true,
                            )
                            allowHour && allowSample -> {
                                // A newer 1h history load is still in flight: clear latest=null immediately when
                                // authoritative so 6h/24h history without latest cannot trap obsolete loads, while
                                // still guarding empty 1h points against premature clearing.
                                val merged = SpatialMachineTelemetryModel.mergeFreshMetrics(
                                    existing = existing,
                                    incoming = incoming,
                                    incomingPointsAreHour = true,
                                    authoritativeDashboard = true,
                                )
                                val nextPoints = if (incoming.points.isEmpty()) {
                                    existing?.points.orEmpty()
                                } else {
                                    merged.points
                                }
                                merged.copy(points = nextPoints)
                            }
                            allowHour && timestampFresherSample -> {
                                val merged = SpatialMachineTelemetryModel.mergeFreshMetrics(
                                    existing = existing,
                                    incoming = incoming,
                                    incomingPointsAreHour = true,
                                    authoritativeDashboard = false,
                                )
                                val nextPoints = if (canClearHour && incoming.points.isEmpty()) emptyList() else merged.points
                                merged.copy(points = nextPoints)
                            }
                            allowHour -> {
                                // Newer telemetry already updated latest/loads; update only the 1h series.
                                val base = existing ?: incoming.copy(latest = null, usage = null, points = emptyList())
                                val nextPoints = when {
                                    incoming.points.isNotEmpty() -> SpatialMachineTelemetryModel.mergeFreshPoints(base.points, incoming.points)
                                    canClearHour -> emptyList()
                                    else -> base.points
                                }
                                base.copy(points = nextPoints)
                            }
                            allowSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = timestampFresherHour,
                                authoritativeDashboard = true,
                            )
                            timestampFresherSample -> SpatialMachineTelemetryModel.mergeFreshMetrics(
                                existing = existing,
                                incoming = incoming,
                                incomingPointsAreHour = timestampFresherHour,
                                authoritativeDashboard = false,
                            )
                            timestampFresherHour -> existing?.copy(
                                // Only 1h sparkline points qualify as fresher: update points alone so an
                                // authoritatively cleared latest=null sample is never resurrected.
                                points = SpatialMachineTelemetryModel.mergeFreshPoints(existing.points, incoming.points),
                            )
                            else -> existing
                        }
                        val finalMerged = when {
                            baseMerged == null -> if (allowUsage && incoming.usage != null) {
                                incoming.copy(latest = null, points = emptyList())
                            } else {
                                null
                            }
                            allowUsage -> baseMerged.copy(usage = incoming.usage)
                            else -> baseMerged.copy(usage = existing?.usage)
                        }
                        if (finalMerged != null) put(id, finalMerged)
                    }
                    prev.machineMetrics.forEach { (id, existing) ->
                        val protectedByNewer = !membershipAuthoritative ||
                            !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                        if (id !in fullMetrics && protectedByNewer) {
                            put(id, existing)
                        }
                    }
                }
                else -> prev.machineMetrics
            }
            val mergedLoads = when {
                applyGlobalUnsupported -> emptyMap()
                !metricsUnsupported && fullMetrics != null -> buildMap(fullMetrics.size) {
                    fullMetrics.forEach { (id, incoming) ->
                        val existingLoad = prev.machineLoads[id]
                        val freshLoad = incoming.latest
                        val timestampFresherLoad = id in decodedIds &&
                            freshLoad != null &&
                            existingLoad != null &&
                            freshLoad.t > existingLoad.t
                        when {
                            id in authoritativeSampleIds && freshLoad != null ->
                                put(id, SpatialMachineTelemetryModel.mergeFreshLoad(existingLoad, freshLoad))
                            id in authoritativeSampleIds -> Unit
                            timestampFresherLoad -> put(id, freshLoad)
                            existingLoad != null -> put(id, existingLoad)
                        }
                    }
                    prev.machineLoads.forEach { (id, existingLoad) ->
                        val protectedByNewer = !membershipAuthoritative ||
                            !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                        if (id !in fullMetrics && protectedByNewer) {
                            put(id, existingLoad)
                        }
                    }
                }
                else -> prev.machineLoads
            }
            val nextTelemetry = when {
                applyGlobalUnsupported -> current.machineTelemetry.copy(
                    metricsUnsupported = true,
                    historyByMachine = emptyMap(),
                )
                !metricsUnsupported && fullMetrics != null -> {
                    val reconciledHistory = buildMap {
                        current.machineTelemetry.historyByMachine.forEach { (id, hist) ->
                            val protectedByNewer = !membershipAuthoritative ||
                                !onCanOmitMachineInDashboardLocked(id, dashboardOrderSeq)
                            val keepPresent = id in fullMetrics || protectedByNewer
                            if (!keepPresent) return@forEach
                            val canClearHour = id in authoritativeHourIds && !onHasNewerInFlightHourHistoryForMachineLocked(id, dashboardOrderSeq)
                            val incomingHour = fullMetrics[id]?.points.orEmpty()
                            val timestampFresherHistHour = id in decodedIds &&
                                hist.selectedRange == persona.core.contracts.MetricRange.Hour &&
                                !hist.unsupported &&
                                SpatialMachineTelemetryModel.hasStrictlyFresherPoints(hist.points, incomingHour)
                            val updated = if (id in authoritativeHourIds &&
                                hist.selectedRange == persona.core.contracts.MetricRange.Hour &&
                                (canClearHour || incomingHour.isNotEmpty())
                            ) {
                                val freshHour = mergedMetrics[id]?.points.orEmpty()
                                val nextPoints = if (freshHour.isNotEmpty()) {
                                    if (hist.unsupported) {
                                        freshHour
                                    } else {
                                        SpatialMachineTelemetryModel.mergeFreshPoints(hist.points, freshHour)
                                    }
                                } else {
                                    emptyList()
                                }
                                hist.copy(
                                    points = nextPoints,
                                    unsupported = false,
                                    error = null,
                                )
                            } else if (timestampFresherHistHour) {
                                hist.copy(
                                    points = SpatialMachineTelemetryModel.mergeFreshPoints(hist.points, incomingHour),
                                )
                            } else {
                                hist
                            }
                            put(id, updated)
                        }
                    }
                    val hasAuthoritativeDashboardResponse = fullMetrics.isEmpty() || decodedIds.isNotEmpty()
                    current.machineTelemetry.copy(
                        metricsUnsupported = if (hasAuthoritativeDashboardResponse) false else current.machineTelemetry.metricsUnsupported,
                        historyByMachine = reconciledHistory,
                    )
                }
                else -> current.machineTelemetry
            }
            val nextTodos = todos ?: prev.todos
            val nextHistoryTodos = if (todos != null && current.todosWorkbench.historyTodos.isNotEmpty()) {
                val primaryIds = todos.mapTo(HashSet(todos.size)) { it.id }
                current.todosWorkbench.historyTodos.filterNot { it.id in primaryIds }
            } else {
                current.todosWorkbench.historyTodos
            }
            current.copy(
                hubParity = HubParitySnapshot(
                    inboxItems = inboxItems ?: prev.inboxItems,
                    todos = nextTodos,
                    todoClosedCursors = todoClosedCursors ?: prev.todoClosedCursors,
                    directions = prev.directions,
                    tokenUsage = usage ?: prev.tokenUsage,
                    extensions = extensions ?: prev.extensions,
                    extensionsCanInstall = extensionsCanInstall ?: prev.extensionsCanInstall,
                    extensionsMarketsEnabled = extensionsMarketsEnabled ?: prev.extensionsMarketsEnabled,
                    subscriptions = subscriptions ?: prev.subscriptions,
                    machineLoads = mergedLoads,
                    machineMetrics = mergedMetrics,
                    loading = false,
                ),
                todosWorkbench = if (nextHistoryTodos !== current.todosWorkbench.historyTodos) {
                    current.todosWorkbench.copy(historyTodos = nextHistoryTodos)
                } else {
                    current.todosWorkbench
                },
                machineTelemetry = nextTelemetry,
            )
        }
    }

    private companion object {
        const val MAX_SEEN_CACHE_INSTANCES_PER_MACHINE = 8
    }

    /** Marks an Inbox item done or reopens it across active & done-history lists with optimistic feedback and rollback. */
    fun setInboxItemDone(itemId: String, done: Boolean) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val targetItem: InboxItemSummary
        var existedInMain = false
        var existedInHistory = false
        synchronized(hubStorageLock) {
            if (itemId in state.value.mutatingInboxIds ||
                itemId in state.value.inboxWorkbench.actingItemIds ||
                state.value.inboxWorkbench.bulkRunning
            ) return
            hubGen = currentGenLocked()
            inbox = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            val fromMain = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
            val fromHistory = state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            existedInMain = fromMain != null
            existedInHistory = fromHistory != null
            targetItem = fromMain ?: fromHistory ?: return
            val optimisticItem = targetItem.copy(done = done, unread = if (done) false else targetItem.unread)
            state.update { current ->
                val updatedMain = if (existedInMain) {
                    current.hubParity.inboxItems.map { item -> if (item.id == itemId) optimisticItem else item }
                } else if (!done) {
                    listOf(optimisticItem) + current.hubParity.inboxItems
                } else {
                    current.hubParity.inboxItems
                }
                val updatedHistory = if (existedInHistory) {
                    if (!done) current.inboxDoneHistory.filterNot { it.id == itemId }
                    else current.inboxDoneHistory.map { item -> if (item.id == itemId) optimisticItem else item }
                } else {
                    current.inboxDoneHistory
                }
                current.copy(
                    hubParity = current.hubParity.copy(inboxItems = updatedMain),
                    inboxDoneHistory = updatedHistory,
                    mutatingInboxIds = if (isDemo) current.mutatingInboxIds else current.mutatingInboxIds + itemId,
                )
            }
        }
        if (isDemo) return
        val liveInbox = inbox ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update { current ->
                        current.copy(mutatingInboxIds = current.mutatingInboxIds - itemId)
                    }
                }
            }
            return
        }
        val mgrCtx = targetItem.manager?.let(::RequestManager) ?: EmptyCoroutineContext
        activeScope.launch {
            runCatching { withContext(mgrCtx) { liveInbox.setDone(targetItem.hubId, done) } }
                .onSuccess {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { it.copy(mutatingInboxIds = it.mutatingInboxIds - itemId) }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            val restoredMain = if (existedInMain) {
                                current.hubParity.inboxItems.map { if (it.id == itemId) targetItem else it }
                            } else {
                                current.hubParity.inboxItems.filterNot { it.id == itemId }
                            }
                            val restoredHistory = if (existedInHistory) {
                                if (current.inboxDoneHistory.any { it.id == itemId }) {
                                    current.inboxDoneHistory.map { if (it.id == itemId) targetItem else it }
                                } else {
                                    listOf(targetItem) + current.inboxDoneHistory
                                }
                            } else {
                                current.inboxDoneHistory
                            }
                            current.copy(
                                hubParity = current.hubParity.copy(inboxItems = restoredMain),
                                inboxDoneHistory = restoredHistory,
                                mutatingInboxIds = current.mutatingInboxIds - itemId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Creates a new To-do item from the native spatial To-dos workbench. */
    fun createTodo(title: String) {
        val trimmed = title.trim()
        if (trimmed.isEmpty()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingTodo) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            if (isDemo) {
                val nowIso = Instant.now().toString()
                val localTodo = Todo(
                    id = "demo-todo-${UUID.randomUUID()}",
                    title = trimmed,
                    createdAt = nowIso,
                    updatedAt = nowIso,
                )
                state.update { current ->
                    current.copy(hubParity = current.hubParity.copy(todos = listOf(localTodo) + current.hubParity.todos))
                }
                return
            }
            if (tasks == null) return
            state.update { it.copy(creatingTodo = true) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.createTodo(title = trimmed) }
                .onSuccess { created ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            val withoutDup = current.hubParity.todos.filterNot { it.id == created.id }
                            current.copy(
                                creatingTodo = false,
                                hubParity = current.hubParity.copy(todos = listOf(created) + withoutDup),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                creatingTodo = false,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Completes or reopens a To-do (primary or paged-in history) with optimistic feedback and error rollback on Live hubs. */
    fun setTodoDone(todoId: String, done: Boolean) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val previousTodo: Todo
        val wasHistoryOnly: Boolean
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds || todoId in state.value.todosWorkbench.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && state.value.workspaceMode == WorkspaceMode.Demo
            activeScope = activeScopeLocked() ?: defaultScope
            val mainHit = state.value.hubParity.todos.firstOrNull { it.id == todoId }
            val historyHit = if (mainHit == null) {
                state.value.todosWorkbench.historyTodos.firstOrNull { it.id == todoId }
            } else {
                null
            }
            previousTodo = mainHit ?: historyHit ?: return
            wasHistoryOnly = mainHit == null
            val nowIso = Instant.now().toString()
            val optimistic = previousTodo.copy(
                doneAt = if (done) nowIso else null,
                updatedAt = nowIso,
                reopenedAt = if (!done) nowIso else previousTodo.reopenedAt,
            )
            state.update { current ->
                val nextPrimary: List<Todo>
                val nextHistory: List<Todo>
                if (!wasHistoryOnly) {
                    nextPrimary = current.hubParity.todos.map { if (it.id == todoId) optimistic else it }
                    nextHistory = current.todosWorkbench.historyTodos
                } else if (!done) {
                    nextHistory = current.todosWorkbench.historyTodos.filterNot { it.id == todoId }
                    nextPrimary = listOf(optimistic) + current.hubParity.todos.filterNot { it.id == todoId }
                } else {
                    nextPrimary = current.hubParity.todos
                    nextHistory = current.todosWorkbench.historyTodos.map { if (it.id == todoId) optimistic else it }
                }
                current.copy(
                    hubParity = current.hubParity.copy(todos = nextPrimary),
                    todosWorkbench = current.todosWorkbench.copy(historyTodos = nextHistory),
                    mutatingTodoIds = if (isDemo) current.mutatingTodoIds else current.mutatingTodoIds + todoId,
                )
            }
        }
        if (isDemo) return
        val restoreTodoLocked: (SpatialUiState) -> SpatialUiState = { current ->
            if (wasHistoryOnly) {
                val restoredHistory = (current.todosWorkbench.historyTodos.filterNot { it.id == todoId } + previousTodo)
                    .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
                current.copy(
                    mutatingTodoIds = current.mutatingTodoIds - todoId,
                    hubParity = current.hubParity.copy(
                        todos = current.hubParity.todos.filterNot { it.id == todoId },
                    ),
                    todosWorkbench = current.todosWorkbench.copy(historyTodos = restoredHistory),
                )
            } else {
                current.copy(
                    mutatingTodoIds = current.mutatingTodoIds - todoId,
                    hubParity = current.hubParity.copy(
                        todos = current.hubParity.todos.map { if (it.id == todoId) previousTodo else it },
                    ),
                )
            }
        }
        val liveTasks = tasks ?: run {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update(restoreTodoLocked)
                }
            }
            return
        }
        activeScope.launch {
            runCatching { liveTasks.patchTodo(id = todoId, done = done) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            val keepInHistory = wasHistoryOnly && updated.isDone
                            val nextPrimary = if (keepInHistory) {
                                current.hubParity.todos.filterNot { it.id == todoId }
                            } else if (current.hubParity.todos.any { it.id == todoId }) {
                                current.hubParity.todos.map { if (it.id == todoId) updated else it }
                            } else {
                                listOf(updated) + current.hubParity.todos
                            }
                            val nextHistory = if (keepInHistory) {
                                (current.todosWorkbench.historyTodos.filterNot { it.id == todoId } + updated)
                                    .sortedByDescending { it.done?.toEpochMilli() ?: it.updated?.toEpochMilli() ?: Long.MIN_VALUE }
                            } else {
                                current.todosWorkbench.historyTodos.filterNot { it.id == todoId }
                            }
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(todos = nextPrimary),
                                todosWorkbench = current.todosWorkbench.copy(historyTodos = nextHistory),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            restoreTodoLocked(current).copy(
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Retries a failed task To-do on the Live hub. */
    fun retryTodoTask(todoId: String) {
        if (todoId.isBlank()) return
        val hubGen: Long
        val tasks: TasksApi?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasks = activeTasksApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
        }
        val liveTasks = tasks ?: return
        activeScope.launch {
            runCatching { liveTasks.retryTask(todoId) }
                .onSuccess { updated ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onSuccess
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                hubParity = current.hubParity.copy(
                                    todos = current.hubParity.todos.map { if (it.id == todoId) updated else it },
                                ),
                            )
                        }
                    }
                }
                .onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen) return@onFailure
                        state.update { current ->
                            current.copy(
                                mutatingTodoIds = current.mutatingTodoIds - todoId,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                            )
                        }
                    }
                }
        }
    }

    /** Starts a fresh Assistant conversation via the Hub (or DemoHub) and switches straight into it. */
    fun createNewAssistantChat() {
        val hubGen: Long
        val inbox: InboxAssistantTransport?
        val demo: DemoHub?
        val chatTransport: ChatTransport?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.creatingAssistantChat) return
            hubGen = currentGenLocked()
            inbox = activeInboxTransportLocked()
            demo = activeDemoHubLocked()
            chatTransport = activeChatTransportLocked()
            activeScope = activeScopeLocked() ?: defaultScope
            if (inbox == null && demo == null) return
            state.update { it.copy(creatingAssistantChat = true) }
        }
        activeScope.launch {
            val result = runCatching {
                val payload = if (demo != null) demo.createConversation(main = false) else inbox!!.createConversation(main = false)
                val decoded = payload["session"]?.let { el ->
                    runCatching { JsonCodec.decodeFromJsonElement<Session>(el) }.getOrNull()
                }
                decoded ?: run {
                    val refreshed = chatTransport?.sessions().orEmpty()
                    refreshed.firstOrNull { it.assistant && it.sessionId != state.value.mainAssistantSessionId }
                        ?: refreshed.firstOrNull { it.assistant }
                }
            }
            result.onSuccess { created ->
                var selectedKey: SessionKey? = null
                var previousKey: SessionKey? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onSuccess
                    previousKey = state.value.activeAssistantSession?.key ?: state.value.selectedAssistantSessionKey
                    state.update { current ->
                        if (created == null) {
                            current.copy(creatingAssistantChat = false)
                        } else {
                            selectedKey = created.key
                            val nextSessions = listOf(created) + current.sessions.filterNot { it.key == created.key }
                            current.copy(
                                creatingAssistantChat = false,
                                sessions = nextSessions,
                                primaryDestination = PrimaryDestination.Assistant,
                                selectedAssistantSessionKey = created.key,
                                settingsOpen = false,
                                activeWebDestination = null,
                                forceWebParity = false,
                            )
                        }
                    }
                }
                selectedKey?.let { key ->
                    onSelectAssistantSession(key, hubGen, previousKey?.takeIf { it != key })
                }
            }.onFailure { err ->
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen) return@onFailure
                    state.update { current ->
                        current.copy(
                            creatingAssistantChat = false,
                            bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag),
                        )
                    }
                }
            }
        }
    }

    /** Loads full bytes for a lazy chat image item through the active [ChatTransport], guarded by hub generation. */
    suspend fun loadChatImage(
        sessionKey: SessionKey,
        itemId: String,
        expectedHubGen: Long? = null,
    ): ByteArray? {
        if (itemId.isBlank()) return null
        val (hubGen, transport) = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return null
            currentGenLocked() to activeChatTransportLocked()
        }
        val activeTransport = transport ?: return null
        val bytes = runCatching { activeTransport.image(sessionKey, itemId) }.getOrNull() ?: return null
        if (!isCurrentHubGen(hubGen)) return null
        return bytes.takeIf { it.isNotEmpty() }
    }

    /**
     * Searches assistant conversation history via `HttpAssistantManagement.searchChats` on Live hubs,
     * falling back cleanly to local assistant session search in Demo mode.
     */
    suspend fun searchAssistantChats(
        query: String,
        limit: Int = 20,
        expectedHubGen: Long? = null,
    ): List<persona.core.contracts.api.AssistantSearchResult> {
        val trimmed = query.trim()
        if (trimmed.length < 2) return emptyList()
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val token: String?
        val baseUrl: String?
        val isDemo: Boolean
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return emptyList()
            hubGen = currentGenLocked()
            connection = activeLiveConnectionLocked()
            token = activeTokenLocked()
            baseUrl = connection?.route?.value?.endpoint?.url ?: activeHubUrlLocked()
            isDemo = activeDemoHubLocked() != null && connection == null
        }
        if (isDemo) {
            val needle = trimmed.lowercase()
            return synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen) return emptyList()
                state.value.assistantSessions.mapNotNull { session ->
                    val titleHit = session.displayTitle.lowercase().contains(needle)
                    val bodyHit = session.lastText?.lowercase()?.contains(needle) == true
                    if (!titleHit && !bodyHit) return@mapNotNull null
                    persona.core.contracts.api.AssistantSearchResult(
                        sessionId = session.sessionId,
                        machineId = session.machineId,
                        title = session.displayTitle,
                        main = session.sessionId == state.value.mainAssistantSessionId,
                        updatedAt = session.updatedAt,
                        titleMatch = titleHit,
                        hits = if (bodyHit && !titleHit) {
                            listOf(
                                persona.core.contracts.api.AssistantSearchHit(
                                    snippet = session.lastText.orEmpty().trim().take(120),
                                ),
                            )
                        } else {
                            emptyList()
                        },
                    )
                }.take(limit.coerceIn(1, 50))
            }
        }
        if (connection == null || token == null || baseUrl == null) return emptyList()
        val answer = runCatching {
            HttpAssistantManagement(
                baseUrl = baseUrl,
                token = token,
                client = connection.http.client,
                isCurrent = { isCurrentLiveConnection(hubGen, connection) },
            ).searchChats(trimmed, limit)
        }.getOrNull() ?: return emptyList()
        if (!isCurrentLiveConnection(hubGen, connection)) return emptyList()
        return answer.results
    }

    /** Loads recent messages and checked mail reply metadata for an expanded Inbox item, fenced by per-item sequence. */
    fun loadInboxThread(itemId: String, feedId: String? = null) {
        if (itemId.isBlank()) return
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val itemSummary: InboxItemSummary?
        val seq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            itemSummary = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
                ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            inboxThreadJobs.remove(itemId)?.cancel()
            seq = (inboxThreadSeq[itemId] ?: 0L) + 1L
            inboxThreadSeq[itemId] = seq
            state.update { current ->
                val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to prev.copy(
                            loading = true,
                            loadError = null,
                            mailReplyTarget = prev.mailReplyTarget ?: itemSummary?.mailReplyTarget,
                        )
                    ),
                )
            }
        }
        if (isDemo || transport == null) {
            state.update { current ->
                val item = current.hubParity.inboxItems.firstOrNull { it.id == itemId }
                    ?: current.inboxDoneHistory.firstOrNull { it.id == itemId }
                val existing = current.inboxThreads[itemId]?.messages.orEmpty()
                val seeded = if (existing.isNotEmpty()) existing else listOfNotNull(
                    item?.preview?.takeIf(String::isNotBlank)?.let { body ->
                        InboxThreadMessage(
                            id = "demo-$itemId",
                            sender = item.sender?.takeIf(String::isNotBlank) ?: item.source,
                            text = body,
                            ts = item.updatedAt,
                        )
                    },
                )
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to SpatialInboxThreadState(messages = seeded, loading = false, loadError = null)
                    ),
                )
            }
            return
        }
        val effectiveFeedId = feedId?.takeIf(String::isNotBlank) ?: itemSummary?.feedId?.takeIf(String::isNotBlank)
        val hubItemId = itemSummary?.hubId ?: itemId.substringBefore('\u001F')
        val manager = itemSummary?.manager
        val mgrCtx = manager?.let(::RequestManager) ?: EmptyCoroutineContext
        val job = activeScope.launch {
            val result = runCatching {
                withContext(mgrCtx) {
                    val root = if (!effectiveFeedId.isNullOrBlank()) {
                        transport.messages(effectiveFeedId, around = null, before = null, after = null)
                    } else {
                        transport.item(hubItemId)
                    }
                    val messages = SpatialParityCodecs.parseInboxThreadMessages(root)
                    val target = SpatialParityCodecs.parseMailReplyTarget(root) ?: itemSummary?.mailReplyTarget
                    messages to target
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || inboxThreadSeq[itemId] != seq) return@launch
                inboxThreadJobs.remove(itemId)
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    val next = if (result.isSuccess) {
                        val (msgs, target) = result.getOrThrow()
                        prev.copy(
                            messages = msgs,
                            loading = false,
                            loadError = null,
                            mailReplyTarget = target ?: prev.mailReplyTarget,
                        )
                    } else {
                        prev.copy(
                            loading = false,
                            loadError = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(inboxThreads = current.inboxThreads + (itemId to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentHubGen(hubGen) && inboxThreadSeq[itemId] == seq) {
                inboxThreadJobs[itemId] = job
            } else {
                job.cancel()
            }
        }
    }

    /**
     * Replies inline to an Inbox item via `POST /api/v1/inbox/{id}/reply` (passing only `itemId` per contract)
     * or checked `replyMail` with `MailReplyTarget` for mail items. Preserves the draft on failure and merges
     * the server-returned Inbox item status on success.
     */
    fun replyToInboxItem(itemId: String, feedId: String? = null, rawText: String) {
        val text = rawText.trim()
        if (itemId.isBlank() || text.isEmpty()) return
        val clientId = java.util.UUID.randomUUID().toString()
        val optimisticMsg = InboxThreadMessage(id = "local-$clientId", sender = "", text = text, ts = Instant.now().toString())
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        val itemSummary: InboxItemSummary?
        val mailTarget: MailReplyTarget?
        val isMailItem: Boolean
        synchronized(hubStorageLock) {
            if (state.value.inboxThreads[itemId]?.replying == true) return
            hubGen = currentGenLocked()
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            itemSummary = state.value.hubParity.inboxItems.firstOrNull { it.id == itemId }
                ?: state.value.inboxDoneHistory.firstOrNull { it.id == itemId }
            val existingThread = state.value.inboxThreads[itemId]
            mailTarget = existingThread?.mailReplyTarget ?: itemSummary?.mailReplyTarget
            isMailItem = itemSummary?.source?.equals("mail", ignoreCase = true) == true
            if (!isDemo && transport != null && isMailItem && mailTarget == null) {
                // Mail items require a verified MailReplyTarget so collection cannot redirect replies to a newer UID.
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    current.copy(
                        inboxThreads = current.inboxThreads + (
                            itemId to prev.copy(
                                replyError = SpatialErrorFormatting.formatUserFacingError(
                                    persona.core.contracts.api.MailReplyTargetChanged(),
                                    current.selectedLanguageTag,
                                ),
                                failedReplyText = text,
                            )
                        ),
                    )
                }
                return
            }
            // Cancel any older thread fetch so it cannot clobber the optimistic reply.
            inboxThreadJobs.remove(itemId)?.cancel()
            inboxThreadSeq[itemId] = (inboxThreadSeq[itemId] ?: 0L) + 1L
            state.update { current ->
                val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                current.copy(
                    inboxThreads = current.inboxThreads + (
                        itemId to prev.copy(
                            messages = prev.messages + optimisticMsg,
                            replying = !isDemo && transport != null,
                            replyError = null,
                            failedReplyText = null,
                        )
                    ),
                )
            }
        }
        if (isDemo || transport == null) return
        val hubItemId = itemSummary?.hubId ?: itemId.substringBefore('\u001F')
        val manager = itemSummary?.manager
        val mgrCtx = manager?.let(::RequestManager) ?: EmptyCoroutineContext
        activeScope.launch {
            val result = runCatching {
                withContext(mgrCtx) {
                    if (isMailItem && mailTarget != null) {
                        transport.replyMail(itemId = hubItemId, text = text, clientId = clientId, target = mailTarget)
                    } else {
                        // HttpInboxAssistantTransport.reply strictly requires exactly one of itemId or feedId.
                        transport.reply(itemId = hubItemId, feedId = null, text = text, clientId = clientId)
                    }
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    val prev = current.inboxThreads[itemId] ?: SpatialInboxThreadState()
                    if (result.isSuccess) {
                        val responseJson = result.getOrThrow()
                        val updatedItem = SpatialParityCodecs.parseSingleInboxItem(responseJson, manager)
                        val refreshedTarget = SpatialParityCodecs.parseMailReplyTarget(responseJson)
                            ?: updatedItem?.mailReplyTarget
                            ?: prev.mailReplyTarget
                        val nextMainItems = if (updatedItem != null) {
                            if (current.hubParity.inboxItems.any { it.id == updatedItem.id }) {
                                current.hubParity.inboxItems.map { if (it.id == updatedItem.id) updatedItem else it }
                            } else {
                                current.hubParity.inboxItems
                            }
                        } else {
                            current.hubParity.inboxItems
                        }
                        current.copy(
                            hubParity = current.hubParity.copy(inboxItems = nextMainItems),
                            inboxThreads = current.inboxThreads + (
                                itemId to prev.copy(
                                    replying = false,
                                    replyError = null,
                                    failedReplyText = null,
                                    mailReplyTarget = refreshedTarget,
                                )
                            ),
                        )
                    } else {
                        current.copy(
                            inboxThreads = current.inboxThreads + (
                                itemId to prev.copy(
                                    messages = prev.messages.filterNot { it.id == optimisticMsg.id },
                                    replying = false,
                                    replyError = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                                    failedReplyText = text,
                                )
                            ),
                        )
                    }
                }
            }
        }
    }

    /** Loads completed Inbox history across active managers on demand via `HttpInboxAssistantTransport.doneHistory`. */
    fun loadInboxDoneHistory(limit: Int = 30) {
        val hubGen: Long
        val transport: InboxAssistantTransport?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (state.value.inboxDoneHistoryLoading) return
            hubGen = currentGenLocked()
            transport = activeInboxTransportLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && transport != null) {
                state.update { it.copy(inboxDoneHistoryLoading = true) }
            }
        }
        if (isDemo || transport == null) return
        activeScope.launch {
            val result = runCatching {
                val managers: List<String?> = runCatching { transport.inboxManagers() }
                    .getOrNull()
                    ?.takeIf { it.isNotEmpty() }
                    ?: listOf(null)
                val merged = LinkedHashMap<String, InboxItemSummary>()
                var anySucceeded = false
                var firstError: Throwable? = null
                for (mgr in managers) {
                    val pageResult = runCatching {
                        val root = transport.doneHistory(manager = mgr, before = null, beforeId = null, limit = limit)
                        SpatialParityCodecs.parseInboxItems(root, fallbackManager = mgr).map { it.copy(done = true) }
                    }
                    val pageErr = pageResult.exceptionOrNull()
                    if (pageErr is CancellationException) throw pageErr
                    if (pageResult.isSuccess) {
                        anySucceeded = true
                        pageResult.getOrThrow().forEach { item -> merged.putIfAbsent(item.id, item) }
                    } else if (firstError == null) {
                        firstError = pageErr
                    }
                }
                if (!anySucceeded && firstError != null) throw firstError
                merged.values.toList()
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    if (result.isSuccess) {
                        current.copy(
                            inboxDoneHistory = result.getOrThrow(),
                            inboxDoneHistoryLoading = false,
                        )
                    } else {
                        current.copy(
                            inboxDoneHistoryLoading = false,
                            bannerNotice = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                }
            }
        }
    }

    /** Submits a quick-answer option for a To-do's active `ask` prompt (`answerTaskWithOutcome`), matching `askedAt`. */
    fun answerTodoAsk(todoId: String, askedAt: String, optionLabel: String) {
        if (todoId.isBlank() || optionLabel.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId && (askedAt.isBlank() || t.ask?.askedAt == askedAt)) t.copy(ask = null, stage = "develop") else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        activeScope.launch {
            val result = runCatching {
                tasksApi.answerTaskWithOutcome(
                    todoId = todoId,
                    askedAt = askedAt,
                    answer = persona.core.contracts.api.AskAnswer.Option(optionLabel),
                )
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        current.hubParity.todos.map { t ->
                            if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null) else t
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
        }
    }

    /** Starts or dismisses an open task plan attached to a To-do (`startPlan` / `dismissPlan`), respecting returned plan state. */
    fun resolveTodoPlan(planId: String, todoId: String, start: Boolean) {
        if (planId.isBlank() || todoId.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId) t.copy(planId = null, stage = if (start) "develop" else t.stage) else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        activeScope.launch {
            val result = runCatching {
                if (start) tasksApi.startPlan(planId, remember = false)
                else tasksApi.dismissPlan(planId)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        val returnedPlan = result.getOrThrow()
                        val planState = returnedPlan.state.trim().lowercase()
                        current.hubParity.todos.map { t ->
                            if (t.id != todoId || t.planId != planId) {
                                t
                            } else if (start) {
                                // Started plan moves out of the "plan" stage; keep historical planId if server kept it.
                                t.copy(stage = if (t.stage == "plan") "develop" else t.stage, planId = if (planState == "started" || planState == "unknown") null else t.planId)
                            } else if (planState == "dismissed" || planState == "unknown") {
                                t.copy(planId = null)
                            } else if (planState == "started") {
                                // Server returned an already-started plan; move out of open-plan stage without claiming dismissal.
                                t.copy(stage = if (t.stage == "plan") "develop" else t.stage)
                            } else {
                                t
                            }
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
        }
    }

    /** Accepts a To-do's brief delivery round via `TasksApi.acceptTaskWithDelivery`, matching `askedAt` and refreshing server truth. */
    fun acceptTodoDelivery(todoId: String, askedAt: String) {
        if (todoId.isBlank() || askedAt.isBlank()) return
        val hubGen: Long
        val tasksApi: TasksApi?
        val isDemo: Boolean
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (todoId in state.value.mutatingTodoIds) return
            hubGen = currentGenLocked()
            tasksApi = activeTasksApiLocked()
            isDemo = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null
            activeScope = activeScopeLocked() ?: defaultScope
            if (!isDemo && tasksApi != null) {
                state.update { it.copy(mutatingTodoIds = it.mutatingTodoIds + todoId) }
            }
        }
        if (isDemo || tasksApi == null) {
            val now = Instant.now().toString()
            state.update { current ->
                val updated = current.hubParity.todos.map { t ->
                    if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null, doneAt = now) else t
                }
                current.copy(hubParity = current.hubParity.copy(todos = updated))
            }
            return
        }
        var shouldRefresh = false
        activeScope.launch {
            val result = runCatching { tasksApi.acceptTaskWithDelivery(todoId, askedAt) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                shouldRefresh = result.isSuccess
                state.update { current ->
                    val nextTodos = if (result.isSuccess) {
                        current.hubParity.todos.map { t ->
                            // Only clear the accepted round's ask; authoritative done_at comes from parity refresh.
                            if (t.id == todoId && t.ask?.askedAt == askedAt) t.copy(ask = null) else t
                        }
                    } else {
                        current.hubParity.todos
                    }
                    current.copy(
                        mutatingTodoIds = current.mutatingTodoIds - todoId,
                        hubParity = current.hubParity.copy(todos = nextTodos),
                        bannerNotice = if (result.isFailure) {
                            SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        } else {
                            current.bannerNotice
                        },
                    )
                }
            }
            if (shouldRefresh) refreshHubParity()
        }
    }
}
