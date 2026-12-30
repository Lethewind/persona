package persona.core.data

import persona.core.contracts.CoreText.Key
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.data.ContinuityAdapter.Input
import persona.core.data.ContinuityAdapter.Batch
import persona.core.domain.ContinuityReducer.Gap
import persona.core.domain.ContinuitySync.Action
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.serialization.json.*
import java.util.concurrent.atomic.AtomicBoolean
import java.util.logging.Level
import java.util.logging.Logger

/**
 * Owns continuity for one pairing. Message bodies synchronize only for observed chats, chats closed within
 * [releaseAfterMillis] (still subscribed, so switching back is warm) and chats whose sent messages
 * [awaitingTranscript] still waits to see. Four other idle entries stay for warm navigation, the most recently closed
 * kept; at most 64 entries exist and a 65th simultaneous observer is rejected. These are policy limits, not measurements.
 * An entry nobody observes keeps only its newest [unobservedItems] (#21189): a running agent's turn pushed thousands of
 * items into chats closed minutes before, and paging back reads what was dropped again.
 */
class HubChatRepository(
    private val transport: ChatTransport,
    private val connection: HubConnection,
    private val cache: ChatItemsCache,
    private val sessions: SessionsRepository,
    private val scope: CoroutineScope,
    private val foreground: StateFlow<Boolean> = MutableStateFlow(true),
    private val seen: (suspend (SessionKey) -> Unit)? = null,
    /** Told the session's transcript whenever it gains items (the outbox finds the messages sent from here in it). */
    private val transcript: (suspend (SessionKey, List<Item>) -> Unit)? = null,
    /** Sessions with a sent message not yet seen in their transcript: they keep syncing while closed. */
    private val awaitingTranscript: Flow<Set<SessionKey>> = emptyFlow(),
    /** How long a closed chat stays subscribed; 0 unsubscribes at once. */
    private val releaseAfterMillis: Long = 0,
    /** Streamed text publishes its first chunk at once, then at most once per this window; the turn's end publishes at once. */
    private val deltaPublishWindowMillis: Long = 50,
    /** How many of its newest items a chat nobody observes keeps; the hub's catch-up page holds as many. */
    private val unobservedItems: Int = UNOBSERVED_ITEMS,
    private val continuityFactory: (String, (ContinuityAdapter.Applied) -> Unit) -> ContinuityAdapter = ContinuityAdapters::create,
    /** Bounded backoff delays (ms) for retryable `/items` tail-load failures (#22336); injectable for deterministic tests. */
    private val itemsAutoRetryDelaysMillis: LongArray = ITEMS_AUTO_RETRY_DELAYS_MS,
) : ChatRepository, StructuralChatRepository {
    private class Entry(val key: SessionKey, val scope: CoroutineScope) {
        lateinit var continuity: ContinuityAdapter
        var appliedContinuity = ContinuityAdapter.State()
        val reducer get() = if (continuity.asynchronous) appliedContinuity else continuity.state
        val patches by lazy { kotlinx.coroutines.channels.Channel<ContinuityAdapter.Applied>(kotlinx.coroutines.channels.Channel.UNLIMITED) }
        val realtime = ChatRealtimeState(key)
        val operations = mutableMapOf<Long, CompletableDeferred<List<Action>>>()
        var nextOperation = 0L
        val activeFolds = mutableSetOf<String>()
        val inputs = Mutex()
        /** Transport epoch follows submitted history, not the possibly older applied frame. Guarded by [inputs]. */
        var submittedHistory: String? = null
        var historyGeneration = 0L
        val older = Mutex()
        val lock = Mutex()
        val requests = Mutex()
        val saving = Mutex()
        /** An items event's save is waiting for [saving]; later events ride on it (it reads the state once it starts). */
        val persistPending = AtomicBoolean(false)
        val reconciliations = mutableMapOf<CompletableDeferred<Unit>, Long>()
        var followupCoverage: Int? = null
        var followupPages = 0
        val ready = CompletableDeferred<Unit>()
        val state = MutableStateFlow(ChatSnapshot(verified = false))
        var subscribed = false
        var subscriptionReady = CompletableDeferred<Unit>()
        var seenHistory: String? = null
        var references = 0
        /** Closed, but still subscribed until [release] runs. */
        var lingering = false
        var release: Job? = null
        /** Order of the last close; the most recently closed idle entries are kept. */
        var closedAt = 0L
        var awaited = false
        var opening: Job? = null
        var timer: Job? = null
        var lastSeen: Item? = null
        var previousSession: Session? = null
        var currentSessions: List<Session>? = null
        var machineOnline: Boolean? = null
        var closeConfirmed = false
        var listedGone = false
        var stopRequested = false
        var turnDurationSeconds: Long? = null
        var durationAfterSeq: Int = 0
        var lastUserId: String? = null
        var eventError: String? = null
        var errorAfterOperation = 0L
        var observedTranscript: List<Item>? = null
        var durationItems: List<Item>? = null
        var durations: Map<String, RecordedDuration> = emptyMap()
        var durationSeconds: Map<String, Long> = emptyMap()
        /** Back online or reopened and no live delta since: the empty delta that ends a turn may have been missed. */
        var reconnected = false
        /** The open streaming window (see [scheduleDeltaPublish]); null when none is open. Guarded by [lock]. */
        var deltaWindow: Job? = null
        /** A delta arrived since the window's last publish. Guarded by [lock]. */
        var deltaDirty = false
        /**
         * Committed snapshot held on screen while a history rewrite awaits its replacement page
         * (matching web `useTranscript.ts` `replacing`), so intermediate empty or partial states
         * never wipe loaded messages, drop `hasOlder`, reset live drafts, or overwrite the disk cache.
         * Guarded by [lock].
         */
        var replacing: ChatSnapshot? = null
        /** Live streaming delta buffered while [replacing] holds the previous history on screen. Guarded by [lock]. */
        var pendingReplacementDelta: DeltaEvent? = null
        var pendingReplacementDeltaEnded = false
        /**
         * Nothing has come from the hub for this chat yet: its first page is on its way, or was refused as not_loaded
         * and waits for the watch ([notLoadedWait]). With nothing cached the chat shows its loading state meanwhile, not
         * an empty chat (#8321).
         */
        var firstPagePending = true
        /** The open's first read was refused as not_loaded ([awaitWatch]): ends the wait if no items come first. */
        var notLoadedWait: Job? = null
        /** Detached pure-rewind branches from the latest page or items push (#18238). Guarded by [lock]. */
        var tailBranches: List<TailBranch> = emptyList()
        var tailBranchesHistory: String? = null
        /** True only after an authoritative (non-fallback) latest page or catch-up committed. Written under [lock]. */
        @Volatile var anchored = false
        /** True when disk cache restore populated non-empty items for this entry. Guarded by [lock]. */
        var restoredFromCache = false
        /** True when displayed items came from a degraded `fallback: true` page. Guarded by [lock]. */
        var partial = false
        /** Tail `/items` load failure shown when empty or unanchored (#22336). Guarded by [lock]. */
        var pageError: String? = null
        var pageErrorKind: ItemsErrorKind? = null
        var retrying = false
        var autoRetryPending = false
        var autoRetryDeferred = false
        var autoRetryAttempts = 0
        var autoRetryJob: Job? = null
        /** Incremented on each authoritative latest/reload page commit; guarded by [lock]. */
        var pageEpoch = 0L
        /** True when non-fallback live push or catch-up items landed after the last latest page; guarded by [lock]. */
        var liveUpdatedAfterPage = false
        /** Coalesces concurrent silent confirmation rereads ([confirmLatest]); guarded by [lock]. */
        var confirmingLatest: CompletableDeferred<Unit>? = null
        /** Tracks async page/backlog metadata until `consumeAsync` applies the operation. */
        val pendingPageMeta = mutableMapOf<Long, PendingPageMeta>()
        val pendingBacklogFallbacks = mutableMapOf<Long, Boolean>()
        val pendingLivePushItems = mutableSetOf<Long>()
        val pendingUnanchoredIncremental = mutableSetOf<Long>()
        /** Source-authoritative timeline metadata keyed by entry ID, replaced on latest/reload and merged on older pages. */
        val timelineEntries = LinkedHashMap<String, persona.core.contracts.generated.TimelineEntryMeta>()
        /** Exclusive transcript lower bound (`clear_floor_seq`) after a direction clear; null when inactive. Guarded by [lock]. */
        var clearFloorSeq: Int? = null
        /** History generation owning [clearFloorSeq]. Guarded by [lock]. */
        var clearFloorHistory: String? = null
        /** Retired pre-clear history ID ignored on late frames so stale pushes never roll back a committed clear. Guarded by [lock]. */
        var retiredClearHistory: String? = null
        /** True once the user explicitly enters before-clear paging (`include_before_clear=1`). Guarded by [lock]. */
        var showingBeforeClear: Boolean = false
        /** Next `before_seq` cursor for continuation pages in before-clear mode; null when exhausted or inactive. Guarded by [lock]. */
        var beforeClearNextSeq: Int? = null
        /** Memory-only pre-clear transcript items (`seq <= clearFloorSeq`); never written to the default disk cache. Guarded by [lock]. */
        var beforeClearItems: List<Item> = emptyList()
    }

    private data class PendingPageMeta(
        val fallback: Boolean = false,
        val moreAfter: Boolean = false,
        val reloadOrLatest: Boolean = false,
        val after: Boolean = false,
        val hasItems: Boolean = false,
        val timelineEntries: List<persona.core.contracts.generated.TimelineEntryMeta>? = null,
        val replaceTimelineEntries: Boolean = false,
        val clearFloorSeq: Int? = null,
        val clearFloorHistory: String? = null,
        val updateClearFloor: Boolean = false,
        val authoritativeReload: Boolean = false,
    )

    private val entries = LinkedHashMap<SessionKey, Entry>(64, 0.75f, true)
    private val images = ImageBytesCache()
    private val backgroundSlots = Semaphore(3)
    private var closes = 0L

    /**
     * Session-level background-fold request policy (#35466, #37328), set by the chat UI for main and direction
     * conversations. Kept outside [entries] so a released/evicted entry keeps the policy for the next cold open.
     */
    private val backgroundFoldPolicy =
        java.util.concurrent.ConcurrentHashMap<SessionKey, persona.core.contracts.api.BackgroundFoldRequest>()

    override suspend fun setBackgroundFoldRequest(session: SessionKey, enabled: Boolean) =
        setBackgroundFoldPolicy(session, persona.core.contracts.api.BackgroundFoldRequest.Legacy(enabled))

    override suspend fun setBackgroundFoldPolicy(
        session: SessionKey,
        policy: persona.core.contracts.api.BackgroundFoldRequest,
    ) {
        val previous = backgroundFoldPolicy.put(session, policy)
            ?: persona.core.contracts.api.BackgroundFoldRequest.Legacy(false)
        // Any real policy change re-reads with the new hint so the snapshot and server fold placeholders rebuild
        // cleanly in every direction (Legacy <-> Timeline, fold_classes changes, on <-> off). Repeated same values
        // are no-ops.
        if (previous != policy) {
            val entry = existing(session) ?: return
            dispatch(entry, listOf(Action.FetchLatest()))
        }
    }

    /** Latest / `before_seq` list query carrying the session's background-fold policy; never used for after_seq/range. */
    private fun listQuery(
        session: SessionKey,
        beforeSeq: Int? = null,
        includeBeforeClear: Boolean = false,
    ): ItemsQuery =
        when (val policy = backgroundFoldPolicy[session]) {
            is persona.core.contracts.api.BackgroundFoldRequest.Timeline ->
                ItemsQuery(
                    beforeSeq = beforeSeq,
                    timelineMeta = true,
                    foldClasses = policy.foldClasses,
                    includeBeforeClear = includeBeforeClear,
                )
            is persona.core.contracts.api.BackgroundFoldRequest.Legacy ->
                ItemsQuery(
                    beforeSeq = beforeSeq,
                    foldBackground = policy.enabled,
                    includeBeforeClear = includeBeforeClear,
                )
            null -> ItemsQuery(
                beforeSeq = beforeSeq,
                foldBackground = false,
                includeBeforeClear = includeBeforeClear,
            )
        }

    override suspend fun loadBackgroundFoldPage(session: SessionKey, fromSeq: Int, throughSeq: Int): ItemsResponse =
        transport.items(session, ItemsQuery(fromSeq = fromSeq, throughSeq = throughSeq, foldWork = true))

    init {
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { event ->
                when (event) {
                    is ItemsEvent -> existing(SessionKey(event.machineId, event.sessionId))?.let { entry ->
                        entry.ready.await()
                        synchronized(entries) { if (entry.subscribed) entry.subscriptionReady.complete(Unit) }
                        val staleRetired = entry.lock.withLock {
                            val retired = entry.retiredClearHistory
                            if (retired != null && event.history == retired) {
                                true
                            } else {
                                val floorChanged = adoptClearFloorLocked(
                                    entry,
                                    incomingHistory = event.history,
                                    incomingFloor = event.clearFloorSeq,
                                    authoritativeReload = event.backlog && !event.fallback,
                                )
                                if (floorChanged && entry.continuity.asynchronous) publish(entry)
                                false
                            }
                        }
                        if (staleRetired) return@let
                        event.tailBranches?.let { branches ->
                            entry.lock.withLock {
                                val changed = entry.tailBranches != branches
                                entry.tailBranches = branches
                                entry.tailBranchesHistory = event.history ?: entry.reducer.history
                                if (changed && entry.continuity.asynchronous) publish(entry)
                            }
                        }
                        val pushPlan = entry.lock.withLock {
                            val unanchoredIncremental = !event.backlog && event.hasMore == null && !entry.anchored
                            when {
                                event.backlog && event.fallback -> {
                                    val effectiveHasMore = entry.reducer.hasMore != false || event.hasMore == true
                                    PushPlan.Fallback(Input.Older(event.items, hasMore = effectiveHasMore))
                                }
                                unanchoredIncremental -> {
                                    // Non-authoritative incremental WS push while unanchored (regardless of pageError
                                    // or fromSeq) must NEVER advance covered, clear pageError, or abort auto-retry.
                                    if (event.items.isEmpty()) {
                                        PushPlan.Ignore
                                    } else if (entry.reducer.covered == 0 && !entry.reducer.loadedOnce) {
                                        val maxSeq = event.items.maxOf { it.seq }.coerceAtLeast(1)
                                        PushPlan.UnanchoredIncremental(
                                            Input.Push(Batch(event.items, history = null, fromSeq = 1, toSeq = maxSeq,
                                                backlog = false, hasMore = null, moreAfter = false)),
                                        )
                                    } else {
                                        val preservedHasMore = entry.reducer.hasMore != false
                                        PushPlan.UnanchoredIncremental(Input.Older(event.items, hasMore = preservedHasMore))
                                    }
                                }
                                else -> PushPlan.Normal(
                                    Input.Push(Batch(event.items, event.history, event.fromSeq, event.toSeq,
                                        event.backlog, event.hasMore, event.moreAfter, committedToSeq = event.committedToSeq)),
                                    backlogFallback = if (event.backlog) event.fallback else null,
                                )
                            }
                        }
                        when (pushPlan) {
                            PushPlan.Ignore -> Unit
                            is PushPlan.Fallback -> {
                                if (entry.continuity.asynchronous) {
                                    acceptAsync(entry, pushPlan.input, backlogFallback = true)
                                    entry.lock.withLock {
                                        entry.partial = true
                                        firstPageIn(entry)
                                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                        publish(entry, verified = false)
                                    }
                                } else {
                                    entry.lock.withLock {
                                        entry.continuity.accept(pushPlan.input)
                                        entry.partial = true
                                        if (pushPlan.input.items.isNotEmpty()) entry.replacing = null
                                        firstPageIn(entry)
                                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                        publish(entry, verified = false)
                                    }
                                }
                            }
                            is PushPlan.UnanchoredIncremental -> {
                                // Unanchored incremental WS pushes carry only live tail updates, not the first page;
                                // never call firstPageIn(entry), which would clear firstPagePending and cancel notLoadedWait (#32010).
                                if (entry.continuity.asynchronous) {
                                    acceptAsync(entry, pushPlan.input, unanchoredIncremental = true)
                                } else {
                                    entry.lock.withLock {
                                        entry.continuity.accept(pushPlan.input)
                                        publish(entry, verified = false)
                                    }
                                }
                            }
                            is PushPlan.Normal -> {
                                val actions = if (entry.continuity.asynchronous) {
                                    acceptAsync(
                                        entry,
                                        pushPlan.input,
                                        backlogFallback = pushPlan.backlogFallback,
                                        livePushItems = !event.backlog && !event.fallback && event.items.isNotEmpty(),
                                    )?.requests.orEmpty()
                                } else pushSynchronous(entry, pushPlan.input, fallback = event.fallback)
                                dispatch(entry, actions)
                                if (!entry.continuity.asynchronous && !event.fallback && entry.lock.withLock { entry.anchored } &&
                                    entry.persistPending.compareAndSet(false, true)
                                ) entry.scope.launch { persist(entry) }
                            }
                        }
                    }
                    is DeltaEvent -> existing(SessionKey(event.machineId, event.sessionId))?.let { entry ->
                        entry.ready.await()
                        entry.lock.withLock {
                            if (entry.replacing != null) {
                                entry.reconnected = false
                                if (!event.turnFinished) {
                                    entry.pendingReplacementDelta = event
                                    entry.pendingReplacementDeltaEnded = false
                                } else {
                                    entry.stopRequested = false
                                    entry.deltaWindow?.cancel()
                                    entry.deltaWindow = null
                                    entry.pendingReplacementDeltaEnded = true
                                    requestSync(entry.key)
                                }
                                return@withLock
                            }
                            entry.realtime.delta(event, entry.reducer.items)
                            entry.reconnected = false
                            if (!event.turnFinished) {
                                entry.turnDurationSeconds = null
                                entry.durationAfterSeq = entry.reducer.items.lastOrNull()?.seq ?: 0
                                scheduleDeltaPublish(entry)
                            }
                            else {
                                entry.stopRequested = false
                                // The turn's end publishes now; a window left open would hold the next turn's first chunk.
                                entry.deltaWindow?.cancel()
                                entry.deltaWindow = null
                                requestSync(entry.key)
                                publish(entry)
                            }
                        }
                    }
                    is ScreenEvent -> update(SessionKey(event.machineId, event.sessionId)) { entry ->
                        entry.realtime.screen(event, entry.reducer.items)
                        if (event.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
                    }
                    // Every open session records the call, but only the one showing its row is rebuilt (#5341).
                    is ToolCallEvent -> retainedEntries().forEach { entry -> entry.lock.withLock {
                        if (entry.realtime.tool(event, entry.reducer.items)) publish(entry)
                    } }
                    is HookEvent -> update(SessionKey(event.machineId, event.sessionId)) { entry ->
                        if (event.event == "Stop") {
                            entry.stopRequested = false
                            entry.realtime.finish()
                        }
                        requestSync(entry.key)
                    }
                    // The hub's own failure for the chat (a backlog it could not read): said, and a first page no longer awaited.
                    is ErrorEvent -> when (event.code) {
                        SocketSnapshot.ItemsPageRequired, SocketSnapshot.RefreshVisible -> {
                            val keys = synchronized(entries) {
                                entries.values.filter {
                                    (it.references > 0 || it.lingering || it.awaited) &&
                                        (event.machineId == null || event.machineId == it.key.machineId) &&
                                        (event.sessionKey == null || event.sessionKey == it.key)
                                }.map { it.key }
                            }
                            keys.forEach(::requestSync)
                        }
                        else -> event.sessionKey?.let { key -> update(key) {
                            if (it.continuity.asynchronous) recordAsyncError(it, event.error.ifBlank { DataText.of(Key.UnknownError) })
                            else it.eventError = event.error.ifBlank { DataText.of(Key.UnknownError) }
                            firstPageIn(it)
                        } }
                    }
                    is SessionsEvent -> retainedEntries().filter { it.key.machineId == event.machineId }.forEach { entry ->
                        entry.lock.withLock {
                            if (sessions !is HubSessionsRepository && connection.state.value == ConnectionState.Online)
                                entry.currentSessions = event.sessions.map { it.copy(machineId = event.machineId) }
                            publish(entry)
                        }
                    }
                    is MachinesEvent -> retainedEntries().forEach { entry -> entry.lock.withLock {
                        if (sessions !is HubSessionsRepository && connection.state.value == ConnectionState.Online)
                            entry.machineOnline = event.machines.firstOrNull { it.id == entry.key.machineId }?.online
                        publish(entry)
                    } }
                    is RevsEvent -> event.revs.keys.forEach { sid -> requestSync(SessionKey(event.machineId, sid)) }
                    else -> Unit
                }
            }
        }
        scope.launch {
            connection.state.collect { state ->
                val active = synchronized(entries) { entries.values.filter { it.references > 0 || it.lingering } }
                if (state == ConnectionState.Online) {
                    active.forEach { entry -> entry.scope.launch {
                        entry.ready.await()
                        if (entry.continuity.asynchronous) {
                            entry.lock.withLock { entry.reconnected = true }
                            dispatch(entry, acceptAsync(entry, Input.Reconnect)?.requests.orEmpty())
                        } else dispatch(entry, entry.lock.withLock {
                            entry.reconnected = true
                            entry.continuity.accept(Input.Reconnect)!!.requests
                        })
                        catchUp(entry)
                        entry.lock.withLock { if (foreground.value) resumeAutoRetryLocked(entry) }
                    } }
                } else retainedEntries().forEach { entry ->
                    synchronized(entries) { entry.subscribed = false; entry.subscriptionReady = CompletableDeferred() }
                    entry.lock.withLock {
                        entry.currentSessions = null
                        entry.machineOnline = null
                        pauseAutoRetryLocked(entry)
                        publish(entry, verified = false)
                    }
                }
            }
        }
        scope.launch {
            var previous = emptyMap<SessionKey, Long?>()
            val verified = (sessions as? HubSessionsRepository)?.verifiedLists ?: MutableStateFlow(VerifiedSessionLists())
            combine(sessions.sessions, verified) { list, _ -> list }.collect { list ->
                list.forEach { session ->
                    if (session.rev != previous[session.key]) requestSync(session.key)
                }
                retainedEntries().forEach { entry -> entry.lock.withLock {
                    publish(entry)
                } }
                previous = list.associate { it.key to it.rev }
            }
        }
        scope.launch {
            foreground.collect { isForeground ->
                if (isForeground) {
                    if (connection.state.value == ConnectionState.Online) {
                        retainedEntries().forEach { entry ->
                            requestSync(entry.key)
                            entry.scope.launch {
                                entry.ready.await()
                                entry.lock.withLock { resumeAutoRetryLocked(entry) }
                            }
                        }
                    }
                } else {
                    retainedEntries().forEach { entry ->
                        entry.scope.launch {
                            entry.ready.await()
                            entry.lock.withLock {
                                pauseAutoRetryLocked(entry)
                                publish(entry)
                            }
                        }
                    }
                }
            }
        }
        scope.launch {
            awaitingTranscript.distinctUntilChanged().collect { keys ->
                synchronized(entries) {
                    entries.values.forEach { it.awaited = it.key in keys }
                    keys.filter { it !in entries && (entries.size < 64 || entries.values.any { e -> e.references == 0 }) }
                        .forEach { entry(it).awaited = true }
                    trimIdleEntries()
                }
                keys.forEach(::requestSync)
            }
        }
    }

    /** Reconcile only observed sessions; HTTP catch-up drains every forward page. */
    suspend fun reconcileOpened() = coroutineScope {
        val active = synchronized(entries) { entries.values.filter { it.references > 0 } }
        active.map { entry -> async {
            entry.ready.await()
            entry.opening?.join()
            entry.timer?.cancelAndJoin()
            synchronized(entries) { entry.subscribed = false }
            if (entry.continuity.asynchronous) reconcileAsync(entry)
            else {
                entry.lock.withLock {
                    entry.continuity.accept(Input.FillFailed)
                    publish(entry, verified = false)
                    dispatch(entry, entry.continuity.accept(Input.Reconnect)!!.requests)
                }
                catchUp(entry)
                entry.state.first { it.verified }
            }
        } }.awaitAll()
        Unit
    }

    /** Wrap the paired hub's action service so confirmed operations update the same snapshot. */
    fun trackActions(delegate: ChatActions): ChatActions = object : ChatActions {
        override suspend fun isMuted(session: Session) = delegate.isMuted(session)
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult {
            val result = delegate.execute(session, action)
            recordAction(session, action, result)
            return result
        }
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult {
            val result = delegate.verify(session, action)
            recordAction(session, action, result, verified = true)
            return result
        }
        override suspend fun continueStart(session: Session, choice: String): Session = delegate.continueStart(session, choice)
        override suspend fun editQueue(session: Session, keep: List<Int>) = delegate.editQueue(session, keep)
        override suspend fun sendQueuedNow(session: Session) = delegate.sendQueuedNow(session)
        override suspend fun retryUndelivered(session: Session, messageId: String) = delegate.retryUndelivered(session, messageId)
        override suspend fun deleteUndelivered(session: Session, messageId: String) = delegate.deleteUndelivered(session, messageId)
        override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) =
            delegate.stopBackgroundAndSendUndelivered(session, messageId)
        override suspend fun info(session: Session) = delegate.info(session)
        override suspend fun lookupLink(session: Session) = delegate.lookupLink(session)
        override suspend fun completeRow(session: Session) = delegate.completeRow(session)
        override suspend fun completeRow(session: Session, includeArchived: Boolean) =
            delegate.completeRow(session, includeArchived)
        override suspend fun childRows(session: Session) = delegate.childRows(session)
        override suspend fun childPage(session: Session, since: String?) = delegate.childPage(session, since)
        override suspend fun interactionHistory(session: Session) = delegate.interactionHistory(session)
        override suspend fun standingAuthorizations(session: Session) = delegate.standingAuthorizations(session)
        override suspend fun revokeStandingAuthorization(session: Session, id: String) = delegate.revokeStandingAuthorization(session, id)
        override suspend fun restoreModel(session: Session) = delegate.restoreModel(session)
        override suspend fun catalogPrices(ids: List<String>) = delegate.catalogPrices(ids)
        override suspend fun fork(session: Session, atItemId: String): String {
            // A finished streamed reply keeps showing its draft id; the node only knows the transcript one (#5305).
            val entry = existing(session.key)
            return delegate.fork(session, entry?.lock?.withLock { entry.realtime.canonicalId(atItemId) } ?: atItemId)
        }
        override suspend fun privateOutbox(session: Session, command: OutboxCommand) =
            delegate.privateOutbox(session, command)
        override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore) = delegate.rewind(session, target, restore)
        override suspend fun sendEditedMessage(
            session: Session,
            text: String,
            clientMessageId: String,
            editGroupId: String?,
            reuseImagesFromItemId: String?,
            clearDraft: String?,
        ) = delegate.sendEditedMessage(session, text, clientMessageId, editGroupId, reuseImagesFromItemId, clearDraft)
        override suspend fun codexTakeoverInfo(session: Session) = delegate.codexTakeoverInfo(session)
        override suspend fun codexTakeover(session: Session, token: String, confirmStop: Boolean) = delegate.codexTakeover(session, token, confirmStop)
        override suspend fun startCodexContinuation(session: Session, info: CodexTakeoverInfo, operationId: String) =
            delegate.startCodexContinuation(session, info, operationId)
        override suspend fun codexContinuationOperation(session: Session, operationId: String) =
            delegate.codexContinuationOperation(session, operationId)
        override suspend fun questionReads(session: SessionKey) = delegate.questionReads(session)
        override suspend fun markQuestionsRead(session: SessionKey, ids: List<String>) =
            delegate.markQuestionsRead(session, ids)
    }

    /** The composer shares interruption state with menu actions. Failed requests leave it unchanged. */
    fun trackComposer(delegate: ChatComposerService): ChatComposerService = object : ChatComposerService by delegate {
        override suspend fun upload(session: SessionKey, name: String, file: java.io.File, destination: String): String =
            delegate.upload(session, name, file, destination)

        override suspend fun interrupt(session: SessionKey) {
            delegate.interrupt(session)
            update(session) { it.stopRequested = true }
        }
    }

    /** Only recorded durations may be supplied; never derive them from message timestamps. */
    suspend fun recordTurnDuration(session: SessionKey, seconds: Long?) {
        require(seconds == null || seconds >= 0)
        update(session) { it.turnDurationSeconds = seconds }
    }

    private suspend fun recordAction(session: Session, action: ChatAction, result: ChatActionResult, verified: Boolean = false) {
        update(session.key) { entry ->
            if (entry.previousSession == null) entry.previousSession = session
            if (result.isDone) when (action) {
                ChatAction.Interrupt -> entry.stopRequested = !verified
                ChatAction.Close -> entry.closeConfirmed = true
                else -> Unit
            }
        }
    }

    /** Existing consumers keep seeing each delta as a complete, immutable snapshot. */
    @OptIn(ExperimentalCoroutinesApi::class)
    override fun observe(session: SessionKey): Flow<ChatSnapshot> = observeStructure(session).flatMapLatest { snapshot ->
        val live = snapshot.liveText
        if (live.isEmpty()) flowOf(snapshot)
        else combine(live.map { (id, text) -> text.map { value -> id to value } }) { values ->
            val updates = values.toMap()
            snapshot.copy(items = snapshot.items.map { item ->
                updates[item.id]?.takeIf { it != item.text.orEmpty() }?.let { item.copy(text = it) } ?: item
            })
        }
    }

    override fun observeStructure(session: SessionKey): Flow<ChatSnapshot> = flow {
        var retained = false
        try {
            cache.retain(session)
            retained = true
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Throwable) {
            logger.log(Level.WARNING, "Chat cache retain failed; continuing without cache", failure)
            clearCacheQuietly(session)
        }
        try {
            val entry = synchronized(entries) {
                val entry = entry(session)
                entry.references++
                if (entry.references == 1) {
                    // Reopened while still subscribed and anchored: live events kept it current, no cold open needed.
                    val warm = entry.lingering && entry.subscribed && entry.anchored
                    entry.release?.cancel()
                    entry.release = null
                    entry.lingering = false
                    if (!warm && entry.opening?.isActive != true) entry.opening = entry.scope.launch {
                        entry.ready.await()
                        // Cold opens always verify against a folded latest page, including when cache exists.
                        entry.lock.withLock {
                            entry.reconnected = true
                            if (!entry.anchored && !entry.restoredFromCache && entry.pageError == null && !entry.partial) {
                                entry.firstPagePending = true
                                publish(entry, verified = false)
                            }
                        }
                        latest(entry, initial = true)
                        dispatch(entry, if (entry.continuity.asynchronous) acceptAsync(entry, Input.Reconnect)?.requests.orEmpty()
                            else entry.lock.withLock { entry.continuity.accept(Input.Reconnect)!!.requests })
                    }
                }
                entry
            }
            try { emitAll(entry.state) }
            finally {
                synchronized(entries) {
                    entry.references--
                    if (entry.references == 0) {
                        entry.closedAt = ++closes
                        if (releaseAfterMillis > 0) {
                            entry.lingering = true
                            entry.release = entry.scope.launch {
                                delay(releaseAfterMillis)
                                synchronized(entries) { if (entry.references == 0) release(entry) }
                            }
                        } else release(entry)
                    }
                }
            }
        } finally {
            if (retained) withContext(NonCancellable) {
                try {
                    cache.release(session)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (failure: Throwable) {
                    logger.log(Level.WARNING, "Chat cache release failed; clearing session cache", failure)
                    clearCacheQuietly(session)
                }
            }
        }
    }

    /** Latest arrival, independent of the merged UI publish window. */
    internal fun liveText(session: SessionKey): String? =
        existing(session)?.let { entry -> entry.realtime.currentText(entry.reducer.items) }

    /** Keep this send subscribed before POST, including while the main queue is binding its first conversation. */
    suspend fun withSendSubscription(session: SessionKey, send: suspend () -> persona.core.contracts.api.MessageTransportResult): persona.core.contracts.api.MessageTransportResult = coroutineScope {
        val mounted = CompletableDeferred<Unit>()
        val observer = launch(start = CoroutineStart.UNDISPATCHED) { observe(session).collect { mounted.complete(Unit) } }
        try {
            // Older hubs may send no initial items event. Bound this barrier and retain the legacy HTTP/outbox fallback.
            withTimeoutOrNull(3_000) {
                mounted.await()
                val ready = synchronized(entries) {
                    val entry = entries[session] ?: return@synchronized null
                    if (!entry.subscribed) entry.subscribed = connection.send(buildJsonObject {
                        envelope("subscribe", session).forEach { (key, value) -> put(key, value) }
                        put("lazy_images", true); put("fold_work", true)
                    })
                    entry.subscriptionReady
                }
                ready?.await()
            }
            send()
        } finally { observer.cancelAndJoin() }
    }

    override suspend fun modeChanges(session: SessionKey): List<ModeChange> = transport.modeChanges(session)

    override suspend fun earlierEnginePage(session: SessionKey, beforeSeq: Int?): ItemsResponse? =
        try {
            transport.items(session, ItemsQuery(beforeSeq = beforeSeq))
        } catch (error: CancellationException) {
            throw error
        } catch (error: Exception) {
            if (missingHistory(error) != null) null else throw error
        }


    override suspend fun retryLatest(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        val started = entry.lock.withLock {
            if (entry.retrying) return@withLock false
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            entry.autoRetryAttempts = 0
            entry.retrying = true
            publish(entry)
            true
        }
        if (!started) return
        try {
            latest(entry, initial = !entry.anchored, allowWatchOnNotLoaded = false)
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    entry.retrying = false
                    publish(entry)
                }
            }
        }
    }

    override suspend fun confirmLatest(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        val (inflight, owns) = entry.lock.withLock {
            val current = entry.confirmingLatest
            if (current != null) current to false
            else CompletableDeferred<Unit>().also { entry.confirmingLatest = it } to true
        }
        if (!owns) {
            inflight.await()
            return
        }
        try {
            val anchored = entry.lock.withLock { entry.anchored }
            if (entry.continuity.asynchronous) {
                val applied = CompletableDeferred<Unit>()
                val startOp = synchronized(entry.operations) { entry.nextOperation }
                entry.lock.withLock { entry.reconciliations[applied] = startOp }
                try {
                    val queued = latestAsync(
                        entry,
                        initial = !anchored,
                        allowWatchOnNotLoaded = false,
                        silentOnError = anchored,
                    )
                    if (queued) withTimeoutOrNull(3_000) { applied.await() }
                } finally {
                    withContext(NonCancellable) {
                        entry.lock.withLock { entry.reconciliations.remove(applied) }
                    }
                }
            } else {
                latestPage(
                    entry,
                    initial = !anchored,
                    allowWatchOnNotLoaded = false,
                    silentOnError = anchored,
                )
            }
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    if (entry.confirmingLatest === inflight) entry.confirmingLatest = null
                }
                inflight.complete(Unit)
            }
        }
    }

    override suspend fun applyDirectionClear(session: SessionKey, history: String, clearFloorSeq: Int) {
        if (history.isBlank() || clearFloorSeq < 0) {
            retryLatest(session)
            return
        }
        val entry = existing(session)
        if (entry == null) {
            clearCacheQuietly(session)
            return
        }
        entry.ready.await()
        val accepted = entry.lock.withLock {
            val currentFloor = entry.clearFloorSeq
            if (currentFloor != null && clearFloorSeq < currentFloor) {
                false
            } else if (history == entry.retiredClearHistory) {
                false
            } else {
                val previousHistory = entry.clearFloorHistory ?: entry.reducer.history
                if (previousHistory != null && previousHistory != history) {
                    entry.retiredClearHistory = previousHistory
                }
                entry.clearFloorSeq = clearFloorSeq
                entry.clearFloorHistory = history
                entry.showingBeforeClear = false
                entry.beforeClearNextSeq = null
                entry.beforeClearItems = emptyList()
                entry.replacing = null
                entry.pendingReplacementDelta = null
                entry.pendingReplacementDeltaEnded = false
                entry.realtime.reset()
                entry.timelineEntries.clear()
                entry.tailBranches = emptyList()
                entry.tailBranchesHistory = history
                entry.lastSeen = null
                entry.eventError = null
                true
            }
        }
        if (!accepted) return
        clearCacheQuietly(session)
        if (entry.continuity.asynchronous) {
            acceptAsync(
                entry,
                Input.Reload(emptyList(), history, clearFloorSeq, hasMore = false),
                pageMeta = PendingPageMeta(
                    reloadOrLatest = true,
                    timelineEntries = emptyList(),
                    replaceTimelineEntries = true,
                    clearFloorSeq = clearFloorSeq,
                    clearFloorHistory = history,
                    updateClearFloor = true,
                    authoritativeReload = true,
                ),
            )
        } else {
            entry.lock.withLock {
                entry.continuity.accept(Input.Reload(emptyList(), history, clearFloorSeq, hasMore = false))
                entry.pageEpoch++
                entry.liveUpdatedAfterPage = false
                markAnchoredLocked(entry)
                publish(entry, verified = true)
            }
        }
        retryLatest(session)
    }

    override suspend fun loadBeforeClearHistory(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        loadBeforeClearPage(entry, initial = true)
    }

    override suspend fun loadOlder(session: SessionKey) {
        val entry = existing(session) ?: return
        entry.ready.await()
        val pageBeforeClear = entry.lock.withLock {
            entry.reducer.hasMore != true && entry.showingBeforeClear && entry.beforeClearNextSeq != null
        }
        if (pageBeforeClear) {
            loadBeforeClearPage(entry, initial = false)
            return
        }
        if (entry.continuity.asynchronous) { loadOlderAsync(entry); return }
        entry.requests.withLock {
            val (action, history) = entry.lock.withLock {
                val action = entry.continuity.accept(Input.LoadOlder)!!.requests.firstOrNull()?.also {
                    entry.state.update { it.copy(loadingOlder = true, error = null) }
                }
                action to entry.reducer.history
            }
            val fetch = action as? Action.FetchOlder ?: return
            try {
                val page = transport.items(session, listQuery(session, fetch.beforeSeq))
                var reloadForNewClear = false
                entry.lock.withLock {
                    val activeFloor = entry.clearFloorSeq
                    val clearFloorMoved = page.clearFloorSeq != null &&
                        activeFloor != null &&
                        page.clearFloorSeq != activeFloor &&
                        (entry.retiredClearHistory == null || page.history != entry.retiredClearHistory)
                    if (clearFloorMoved) {
                        adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = false)
                        entry.continuity.accept(Input.OlderFailed)
                        reloadForNewClear = true
                    } else if (history != entry.reducer.history || page.history != null && history != null && page.history != history) {
                        entry.continuity.accept(Input.OlderFailed)
                    } else {
                        if (page.clearFloorSeq != null && entry.clearFloorSeq == null) {
                            adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = false)
                        }
                        page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                        entry.continuity.accept(Input.Older(page.items, page.hasMore))
                    }
                    publish(entry)
                }
                if (reloadForNewClear) dispatch(entry, listOf(Action.FetchLatest()))
                else persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                val missing = missingHistory(error) != null
                entry.lock.withLock {
                    if (missing && history == entry.reducer.history) {
                        entry.continuity.accept(Input.Older(emptyList(), hasMore = false))
                        publish(entry)
                    }
                    entry.state.update { it.copy(error = DataText.of(Key.ChatHistoryFailed)) }
                }
                if (missing) persist(entry)
            }
            finally { withContext(NonCancellable) { entry.lock.withLock {
                entry.continuity.accept(Input.OlderFailed)
                entry.state.update { it.copy(loadingOlder = false) }
            } } }
        }
    }

    private suspend fun loadOlderAsync(entry: Entry) {
        entry.older.withLock {
            var generation: Long? = null
            try {
                val initial = entry.inputs.withLock { entry.historyGeneration to entry.submittedHistory }
                generation = initial.first
                val history = initial.second
                val action = awaitActionsAsync(entry, Input.LoadOlder, generation)?.singleOrNull() as? Action.FetchOlder ?: return@withLock
                entry.lock.withLock { entry.state.update { it.copy(loadingOlder = true, error = null) } }
                val page = transport.items(entry.key, listQuery(entry.key, action.beforeSeq))
                currentCoroutineContext().ensureActive()
                val clearFloorMoved = entry.lock.withLock {
                    val activeFloor = entry.clearFloorSeq
                    val moved = page.clearFloorSeq != null &&
                        activeFloor != null &&
                        page.clearFloorSeq != activeFloor &&
                        (entry.retiredClearHistory == null || page.history != entry.retiredClearHistory)
                    if (moved) {
                        adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = false)
                        publish(entry)
                    } else if (page.clearFloorSeq != null && activeFloor == null) {
                        adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = false)
                    }
                    moved
                }
                if (clearFloorMoved) {
                    dispatch(entry, listOf(Action.FetchLatest()))
                    return@withLock
                }
                val stale = page.history != null && history != null && page.history != history
                if (!stale) {
                    awaitActionsAsync(
                        entry,
                        Input.Older(page.items, page.hasMore),
                        generation,
                        pageMeta = PendingPageMeta(timelineEntries = page.timelineEntries),
                    )
                }
                entry.lock.withLock { publish(entry) }
                persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                if (missingHistory(error) != null && generation != null) {
                    awaitActionsAsync(entry, Input.Older(emptyList(), hasMore = false), generation)
                    entry.lock.withLock { publish(entry) }
                    persist(entry)
                }
                entry.lock.withLock {
                    recordAsyncError(entry, DataText.of(Key.ChatHistoryFailed))
                    entry.state.update { it.copy(error = entry.eventError) }
                }
            }
            finally { withContext(NonCancellable) {
                acceptAsync(entry, Input.OlderFailed)
                entry.lock.withLock { entry.state.update { it.copy(loadingOlder = false) } }
            } }
        }
    }

    private suspend fun loadBeforeClearPage(entry: Entry, initial: Boolean) {
        val gate = if (entry.continuity.asynchronous) entry.older else entry.requests
        gate.withLock {
            val request = entry.lock.withLock {
                val floor = entry.clearFloorSeq ?: return@withLock null
                if (floor <= 0 || floor == Int.MAX_VALUE) return@withLock null
                val beforeSeq = if (initial) {
                    if (entry.showingBeforeClear) return@withLock null
                    floor + 1
                } else {
                    if (entry.reducer.hasMore == true || !entry.showingBeforeClear) return@withLock null
                    entry.beforeClearNextSeq ?: return@withLock null
                }
                val expectedHistory = entry.clearFloorHistory ?: entry.reducer.history
                entry.state.update { it.copy(loadingOlder = true, error = null) }
                Triple(floor, beforeSeq, expectedHistory)
            } ?: return@withLock
            val (floor, beforeSeq, expectedHistory) = request
            try {
                val page = transport.items(
                    entry.key,
                    listQuery(entry.key, beforeSeq = beforeSeq, includeBeforeClear = true),
                )
                currentCoroutineContext().ensureActive()
                var reloadForNewClear = false
                entry.lock.withLock {
                    if (entry.clearFloorSeq != floor) return@withLock
                    if (expectedHistory != null && entry.reducer.history != null && entry.reducer.history != expectedHistory) {
                        return@withLock
                    }
                    val pageFloor = page.clearFloorSeq
                    if (pageFloor != null && pageFloor != floor) {
                        if (pageFloor > floor &&
                            (entry.retiredClearHistory == null || page.history != entry.retiredClearHistory)
                        ) {
                            adoptClearFloorLocked(entry, page.history, pageFloor, authoritativeReload = false)
                            reloadForNewClear = true
                            publish(entry)
                        }
                        return@withLock
                    }
                    if (page.history != null && expectedHistory != null && page.history != expectedHistory) {
                        return@withLock
                    }
                    entry.showingBeforeClear = true
                    val olderItems = page.items.filter { it.seq <= floor }
                    entry.beforeClearItems = mergeBeforeClearItems(entry.beforeClearItems, olderItems, floor)
                    val nextCandidate = page.fromSeq?.let { it + 1 } ?: page.items.minOfOrNull { it.seq }
                    entry.beforeClearNextSeq = if (page.hasMore) {
                        nextCandidate?.takeIf { it in 1 until beforeSeq }
                    } else {
                        null
                    }
                    page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                    publish(entry)
                }
                if (reloadForNewClear) dispatch(entry, listOf(Action.FetchLatest()))
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val missing = missingHistory(error) != null
                entry.lock.withLock {
                    if (missing) {
                        entry.beforeClearNextSeq = null
                        publish(entry)
                    }
                    if (entry.continuity.asynchronous) recordAsyncError(entry, DataText.of(Key.ChatHistoryFailed))
                    entry.state.update { it.copy(error = DataText.of(Key.ChatHistoryFailed)) }
                }
            } finally {
                withContext(NonCancellable) {
                    entry.lock.withLock { entry.state.update { it.copy(loadingOlder = false) } }
                }
            }
        }
    }

    override suspend fun loadRange(session: SessionKey, fromSeq: Int, throughSeq: Int): List<Item> {
        require(fromSeq >= 0 && throughSeq >= fromSeq)
        val out = mutableListOf<Item>()
        var from = fromSeq
        repeat(20) {
            val page = transport.items(session, ItemsQuery(fromSeq = from, throughSeq = throughSeq))
            out += page.items
            val last = page.items.lastOrNull()?.seq
            if (!page.more || last == null || last >= throughSeq) return out.distinctBy { it.id }
            val next = last + 1
            if (next <= from) return out.distinctBy { it.id }
            from = next
        }
        return out.distinctBy { it.id }
    }

    override suspend fun handoffRangePage(session: SessionKey, fromSeq: Int, throughSeq: Int, history: String?): ItemsResponse =
        transport.items(session, ItemsQuery(fromSeq = fromSeq, throughSeq = throughSeq, history = history))

    override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> {
        require(fromSeq >= 0 && toSeq >= fromSeq)
        val entry = existing(session) ?: return emptyList()
        entry.ready.await()
        if (entry.continuity.asynchronous) return expandFoldAsync(entry, fromSeq, toSeq)
        return entry.requests.withLock {
            val fold = entry.lock.withLock { entry.reducer.items.firstOrNull {
                it.kind == "fold" && it.seq == fromSeq && it.fold?.throughSeq == toSeq
            } } ?: return@withLock emptyList()
            val history = entry.lock.withLock { entry.reducer.history }
            var actions = entry.lock.withLock { entry.continuity.accept(Input.OpenFold(fold.id))!!.requests }
            val work = mutableListOf<Item>()
            try {
                while (actions.isNotEmpty()) {
                    val action = actions.single() as Action.FetchRange
                    val page = transport.items(session, ItemsQuery(fromSeq = action.fromSeq, throughSeq = action.throughSeq))
                    check(page.items.none { it.kind == "fold" } &&
                        if (page.more) page.items.lastOrNull()?.seq?.let { it >= action.fromSeq && it < action.throughSeq } == true
                        else work.isNotEmpty() || page.items.isNotEmpty())
                    actions = entry.lock.withLock {
                        check(history == entry.reducer.history)
                        check(page.history == null || history == null || page.history == history)
                        work += page.items
                        entry.continuity.accept(Input.Range(page.items, page.more))!!.requests
                    }
                }
                entry.lock.withLock { publish(entry) }
                persist(entry)
                work.distinctBy { it.id }
            } finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.RangeFailed()) } } }
        }
    }

    private suspend fun expandFoldAsync(entry: Entry, fromSeq: Int, toSeq: Int): List<Item> {
        val fold = entry.lock.withLock { entry.reducer.items.firstOrNull {
            it.kind == "fold" && it.seq == fromSeq && it.fold?.throughSeq == toSeq
        } } ?: return emptyList()
        if (!synchronized(entry.activeFolds) { entry.activeFolds.add(fold.id) }) return emptyList()
        // Downloaded items by id, latest page wins: a changed fold's refetch replaces its discarded first page.
        val work = LinkedHashMap<String, Item>()
        try {
            val (generation, history) = entry.inputs.withLock { entry.historyGeneration to entry.submittedHistory }
            var actions = awaitActionsAsync(entry, Input.OpenFold(fold.id), generation) ?: return emptyList()
            while (actions.isNotEmpty()) {
                val action = actions.single() as Action.FetchRange
                val page = transport.items(entry.key, ItemsQuery(fromSeq = action.fromSeq, throughSeq = action.throughSeq))
                currentCoroutineContext().ensureActive()
                check(page.items.none { it.kind == "fold" } &&
                    if (page.more) page.items.lastOrNull()?.seq?.let { it >= action.fromSeq && it < action.throughSeq } == true
                    else work.isNotEmpty() || page.items.isNotEmpty())
                entry.lock.withLock {
                    check(history == entry.reducer.history)
                    check(page.history == null || history == null || page.history == history)
                }
                page.items.forEach { work[it.id] = it }
                // A changed fold can request another page even when HTTP more=false. Only the applied Ack ends it.
                val next = awaitActionsAsync(entry, Input.Range(page.items, page.more, fold.id), generation) ?: return emptyList()
                val nextRange = next.singleOrNull() as? Action.FetchRange
                val restarted = nextRange != null && (!page.more || page.items.lastOrNull()?.seq?.let { nextRange.fromSeq != it + 1 } != false)
                if (restarted) work.clear()
                actions = next
            }
            // Like the synchronous path, return what was downloaded even if a push removed the fold meanwhile.
            entry.lock.withLock { publish(entry) }
            persist(entry)
            return work.values.toList()
        } finally { withContext(NonCancellable) {
            try { acceptAsync(entry, Input.RangeFailed(fold.id)) }
            finally { synchronized(entry.activeFolds) { entry.activeFolds.remove(fold.id) } }
        } }
    }

    override suspend fun loadImage(session: SessionKey, itemId: String): ByteArray {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return images.get("${session.path}:$canonical") { transport.image(session, canonical) }
    }
    override suspend fun loadVisualization(session: SessionKey, itemId: String): String {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return images.get("${session.path}:$canonical/visualization") { transport.visualization(session, canonical).encodeToByteArray() }
            .decodeToString()
    }
    override suspend fun fullText(session: SessionKey, itemId: String): String {
        val entry = existing(session)
        val canonical = entry?.lock?.withLock { entry.realtime.canonicalId(itemId) } ?: itemId
        return transport.fullItem(session, canonical).text.orEmpty()
    }

    override suspend fun branch(session: SessionKey, branchId: String): ConversationBranch =
        transport.branch(session, branchId)

    override suspend fun markSeen(session: SessionKey, itemId: String) {
        val entry = existing(session) ?: return
        entry.lock.withLock {
            if (!entry.state.value.verified || !foreground.value || connection.state.value != ConnectionState.Online) return
            val canonical = entry.realtime.canonicalId(itemId)
            val item = entry.reducer.items.firstOrNull { it.id == canonical } ?: return
            val last = entry.lastSeen
            if (last != null && compareValuesBy(item, last, { it.seq }, { part(it) }) <= 0) return
            val prior = entry.state.value
            entry.lastSeen = item
            entry.state.update { it.copy(lastSeenMessageId = entry.realtime.displayId(item.id)) }
            try {
                if (seen != null) seen.invoke(session)
                else check(connection.send(envelope("seen", session))) { "Read receipt was not sent" }
            } catch (failure: Exception) {
                entry.lastSeen = last
                entry.state.value = prior
                throw failure
            }
        }
    }

    private fun entry(key: SessionKey): Entry = synchronized(entries) {
        entries.getOrPut(key) {
            if (entries.size >= 64) {
                val victim = entries.values.firstOrNull { it.references == 0 }
                    ?: error("Too many active chat sessions")
                entries.remove(victim.key)
                victim.ready.complete(Unit)
                victim.scope.cancel()
            }
            Entry(key, CoroutineScope(scope.coroutineContext + SupervisorJob(scope.coroutineContext[Job]))).also { entry ->
                entry.continuity = continuityFactory(key.path) { result -> entry.patches.trySend(result) }
                if (entry.continuity.asynchronous) entry.scope.launch { consumeAsync(entry) }
                entry.scope.coroutineContext[Job]?.invokeOnCompletion { entry.continuity.close() }
                entry.scope.launch {
                try {
                    val cached = cache.load(key)
                    val input = Input.Restore(ContinuityAdapter.State(cached.items, cached.history, cached.covered, cached.hasMore))
                    if (entry.continuity.asynchronous) {
                        acceptAsync(entry, input)
                        entry.lock.withLock {
                            entry.restoredFromCache = cached.items.isNotEmpty()
                            publish(entry, verified = false)
                        }
                    } else entry.lock.withLock {
                        entry.continuity.accept(input)
                        entry.restoredFromCache = cached.items.isNotEmpty()
                        publish(entry, verified = false)
                    }
                } catch (cancelled: CancellationException) { throw cancelled }
                catch (failure: Throwable) {
                    // The latest page can recover an unavailable or corrupt disk cache.
                    logger.log(Level.WARNING, "Chat cache restore failed; clearing session cache", failure)
                    clearCacheQuietly(key)
                }
                finally { entry.ready.complete(Unit) }
            } }
        }
    }

    private fun existing(key: SessionKey): Entry? = synchronized(entries) { entries[key] }

    private fun retainedEntries(): List<Entry> = synchronized(entries) { entries.values.toList() }

    /** Called holding [entries]: stops a closed chat's live updates. */
    private fun release(entry: Entry) {
        entry.lingering = false
        entry.release = null
        entry.opening?.cancel()
        entry.timer?.cancel()
        entry.notLoadedWait?.cancel() // the next open reads again, and waits again if it has to
        entry.autoRetryJob?.cancel()
        entry.autoRetryJob = null
        entry.autoRetryPending = false
        entry.autoRetryDeferred = false
        entry.subscribed = false
        connection.send(envelope("unsubscribe", entry.key))
        entry.scope.launch { entry.lock.withLock { if (trimUnobserved(entry)) publish(entry) } }
        trimIdleEntries()
    }

    /**
     * Called holding [Entry.lock]: drops all but the newest [unobservedItems] of a chat no page observes, whether it
     * lingers, waits for a sent message's transcript or stays idle for warm navigation. True when it dropped some; the
     * caller publishes, so the snapshot no longer holds them either.
     */
    private fun trimUnobserved(entry: Entry): Boolean =
        synchronized(entries) { entry.references == 0 } && entry.continuity.trimOlder(unobservedItems)

    /** Metadata and unread counts come from the session list; closed chats need no message-body prefetch. */
    private fun trimIdleEntries() = synchronized(entries) {
        val idle = entries.values.filter { it.references == 0 && !it.lingering && !it.awaited }.sortedBy { it.closedAt }
        idle.dropLast(4).forEach { victim ->
            entries.remove(victim.key)
            victim.ready.complete(Unit)
            victim.scope.cancel()
        }
    }

    private suspend fun update(key: SessionKey, change: (Entry) -> Unit) {
        val entry = existing(key) ?: return
        entry.ready.await()
        entry.lock.withLock { change(entry); publish(entry) }
    }

    /**
     * Called holding [Entry.lock] after a streamed chunk was applied. The first chunk of a burst publishes at once; chunks
     * that arrive while the window is open only mark it dirty, and its end publishes the latest state once. The window
     * repeats while chunks keep arriving and closes after a quiet window, so a later chunk publishes at once again.
     */
    private fun scheduleDeltaPublish(entry: Entry) {
        entry.deltaDirty = true
        if (entry.deltaWindow?.isActive == true) return
        entry.deltaDirty = false
        publish(entry)
        entry.deltaWindow = entry.scope.launch {
            while (true) {
                delay(deltaPublishWindowMillis)
                val quiet = entry.lock.withLock {
                    if (!entry.deltaDirty) { entry.deltaWindow = null; true }
                    else { entry.deltaDirty = false; publish(entry); false }
                }
                if (quiet) return@launch
            }
        }
    }

    private fun requestSync(key: SessionKey) {
        if (connection.state.value != ConnectionState.Online) return
        val entry = synchronized(entries) {
            entries[key]?.takeIf { it.references > 0 || it.lingering || it.awaited } ?: return
        }
        entry.scope.launch {
            entry.ready.await()
            val actions = if (entry.continuity.asynchronous) {
                entry.lock.withLock { entry.followupCoverage = null; entry.followupPages = 0 }
                acceptAsync(entry, Input.HubChanged)?.requests.orEmpty()
            } else entry.lock.withLock { entry.continuity.accept(Input.HubChanged)!!.requests }
            dispatch(entry, actions)
        }
    }

    private fun needsReplacementFetch(requests: List<Action>): Boolean =
        requests.any { it is Action.FetchLatest || it is Action.FetchAfter }

    /**
     * Called holding [Entry.lock] after a continuity transition.
     *
     * When a history change resets or truncates an already populated transcript while a replacement
     * fetch (`FetchLatest` or `FetchAfter`) is still pending, keep the last committed snapshot on
     * screen until the replacement completes (matching web `useTranscript.ts` `replacing`). The held
     * snapshot keeps its own `canonicalItemIds` (#23181), so display IDs and canonical lookups stay
     * paired with the rows actually on screen.
     *
     * [released] ends the hold outright: an authoritative reload, or a degraded fallback page that
     * carries the new history's rows, replaces what is shown.
     */
    private fun updateReplacing(
        entry: Entry,
        previousHistory: String?,
        state: ContinuityAdapter.State,
        requests: List<Action>,
        released: Boolean,
        contentApplied: Boolean,
        gap: Gap,
        follow: Boolean = false,
        zeroOriginComplete: Boolean = false,
    ) {
        if (released) {
            entry.replacing = null
            return
        }
        val historyChanged = previousHistory != null && state.history != null && state.history != previousHistory
        val pending = needsReplacementFetch(requests)
        if (historyChanged && pending) {
            if (entry.replacing == null && entry.state.value.items.isNotEmpty()) {
                entry.replacing = entry.state.value
                entry.deltaWindow?.cancel()
                entry.deltaWindow = null
                entry.deltaDirty = false
            }
            return
        }
        if (entry.replacing != null) {
            val overtaken = state.items.any { it.seq > state.covered }
            val complete = contentApplied && !pending && !follow && !overtaken && gap == Gap.None &&
                (state.covered > 0 || zeroOriginComplete)
            if (complete) entry.replacing = null
        }
    }

    private suspend fun pushSynchronous(entry: Entry, input: Input.Push, fallback: Boolean = false): List<Action> = entry.lock.withLock {
        val previousHistory = entry.reducer.history
        val result = entry.continuity.accept(input)!!
        val isAuthoritativeBacklog = input.batch.backlog && !fallback
        if (isAuthoritativeBacklog) {
            markAnchoredLocked(entry)
            entry.eventError = null
            entry.pageEpoch++
            entry.liveUpdatedAfterPage = false
        } else if (input.batch.backlog && fallback) {
            entry.partial = true
        } else {
            if (!fallback && input.batch.items.isNotEmpty()) entry.liveUpdatedAfterPage = true
            if (entry.anchored && entry.pageError == null) entry.eventError = null
        }
        firstPageIn(entry)
        updateReplacing(entry, previousHistory, result.state, result.requests, released = fallback && input.batch.items.isNotEmpty(),
            contentApplied = !fallback, gap = result.gap,
            zeroOriginComplete = input.batch.fromSeq == 0 && !input.batch.moreAfter)
        publish(entry, verified = !fallback && result.verified && (isAuthoritativeBacklog || entry.state.value.verified))
        result.requests
    }

    private suspend fun consumeAsync(entry: Entry) {
        for (result in entry.patches) {
            if (result.diagnosticOnly) continue
            var persistable = true
            val continueFill = entry.lock.withLock {
                val previousHistory = entry.appliedContinuity.history
                entry.appliedContinuity = result.state
                var hasAuthoritativeBacklog = false
                var hasAuthoritativeReload = false
                var hasNonFallbackAfter = false
                var hasNonFallbackAfterItems = false
                var hasLivePushItems = false
                var hasMoreAfterPage = false
                var hasFallbackPage = false
                var timelineEntriesChanged = false
                var clearFloorChanged = false
                var timelineUpdates: MutableList<PendingPageMeta>? = null
                var clearFloorUpdates: MutableList<PendingPageMeta>? = null
                val unanchoredOpIds = mutableSetOf<Long>()
                synchronized(entry.operations) {
                    result.operations.forEach { op ->
                        entry.pendingPageMeta.remove(op.id)?.let { meta ->
                            if (meta.fallback) {
                                hasFallbackPage = true
                            } else {
                                if (meta.moreAfter) hasMoreAfterPage = true
                                if (meta.reloadOrLatest) hasAuthoritativeReload = true
                                else if (meta.after) {
                                    hasNonFallbackAfter = true
                                    if (meta.hasItems) hasNonFallbackAfterItems = true
                                }
                            }
                            if (meta.timelineEntries != null) {
                                (timelineUpdates ?: mutableListOf<PendingPageMeta>().also { timelineUpdates = it }).add(meta)
                            }
                            if (meta.updateClearFloor) {
                                (clearFloorUpdates ?: mutableListOf<PendingPageMeta>().also { clearFloorUpdates = it }).add(meta)
                            }
                        }
                        entry.pendingBacklogFallbacks.remove(op.id)?.let { fb ->
                            if (fb) hasFallbackPage = true else hasAuthoritativeBacklog = true
                        }
                        if (entry.pendingLivePushItems.remove(op.id)) {
                            hasLivePushItems = true
                        }
                        if (entry.pendingUnanchoredIncremental.remove(op.id)) {
                            unanchoredOpIds.add(op.id)
                        }
                    }
                }
                timelineUpdates?.forEach { meta ->
                    val entries = meta.timelineEntries ?: return@forEach
                    if (meta.replaceTimelineEntries) {
                        if (entry.timelineEntries.values.toList() != entries) timelineEntriesChanged = true
                        entry.timelineEntries.clear()
                        entries.forEach { entry.timelineEntries[it.id.raw] = it }
                    } else {
                        entries.forEach {
                            if (entry.timelineEntries.put(it.id.raw, it) != it) timelineEntriesChanged = true
                        }
                    }
                }
                clearFloorUpdates?.forEach { meta ->
                    if (adoptClearFloorLocked(
                            entry,
                            incomingHistory = meta.clearFloorHistory,
                            incomingFloor = meta.clearFloorSeq,
                            authoritativeReload = meta.authoritativeReload,
                        )
                    ) {
                        clearFloorChanged = true
                    }
                }
                // Lazy: an ordinary Ack settles nothing and must not walk the whole transcript (ContinuityWorkBudgetTest).
                val overtaken by lazy(LazyThreadSafetyMode.NONE) { result.state.items.any { it.seq > result.state.covered } }
                val hasFill = result.requests.any { it is Action.FetchAfter || it is Action.FetchLatest }
                val authoritativeAfter = (result.afterApplied || hasNonFallbackAfter) &&
                    !hasFallbackPage && !hasMoreAfterPage && !hasFill && !overtaken &&
                    result.gap == Gap.None && result.verified
                val authoritativeReload = hasAuthoritativeReload && !hasFallbackPage && !hasFill && !overtaken
                val hasAuthoritativePage = hasAuthoritativeBacklog || authoritativeAfter || authoritativeReload
                if (hasAuthoritativeReload || hasAuthoritativeBacklog) {
                    entry.pageEpoch++
                    entry.liveUpdatedAfterPage = false
                } else if (!hasFallbackPage && (hasLivePushItems || hasNonFallbackAfterItems)) {
                    entry.liveUpdatedAfterPage = true
                }
                if (hasAuthoritativePage) {
                    markAnchoredLocked(entry)
                    if (result.operations.any { it.content && it.id > entry.errorAfterOperation }) entry.eventError = null
                } else if (hasFallbackPage) {
                    entry.partial = true
                    persistable = false
                } else if (!entry.anchored) {
                    // Unanchored incremental pushes or intermediate multi-page catchUp pages never clear errors or persist.
                    persistable = false
                } else if (result.contentApplied && entry.pageError == null) {
                    if (result.operations.any { it.content && it.id > entry.errorAfterOperation }) entry.eventError = null
                }
                val hasNonUnanchoredContent = if (result.operations.isEmpty()) result.contentApplied && unanchoredOpIds.isEmpty()
                    else result.operations.any { it.content && it.id !in unanchoredOpIds }
                if (hasAuthoritativePage || hasFallbackPage || hasNonUnanchoredContent) firstPageIn(entry)
                val settled = result.afterApplied || result.reloadApplied
                val follow = settled && !hasFill && (overtaken || entry.continuity.behind) &&
                    entry.followupPages < 8 && (entry.followupCoverage == null || result.state.covered > entry.followupCoverage!!)
                updateReplacing(entry, previousHistory, result.state, result.requests,
                    released = result.reloadApplied || (hasFallbackPage && result.contentApplied && result.state.items.isNotEmpty()),
                    contentApplied = result.contentApplied && !hasFallbackPage,
                    gap = result.gap, follow = follow,
                    zeroOriginComplete = result.afterApplied && result.verified)
                if (result.stateChanged || result.contentApplied || hasAuthoritativePage || hasFallbackPage || timelineEntriesChanged || clearFloorChanged)
                    publish(entry, verified = entry.anchored && !entry.partial && result.verified && entry.eventError == null && entry.pageError == null)
                if (!settled) return@withLock false
                if (follow) { entry.followupPages++; entry.followupCoverage = result.state.covered }
                if (result.verified && entry.eventError == null && !overtaken && !hasFill && entry.replacing == null) {
                    entry.followupPages = 0; entry.followupCoverage = null
                    val receipt = result.operations.filter { it.fillResponse }.maxOfOrNull { it.id }
                    if (receipt != null) entry.reconciliations.entries.removeAll { (ready, startedAfter) ->
                        (receipt > startedAfter).also { if (it) ready.complete(Unit) }
                    }
                }
                follow
            }
            result.operations.forEach { operation ->
                synchronized(entry.operations) { entry.operations[operation.id] }?.complete(operation.requests)
            }
            // FetchRange (initial OpenFold, continuation and changed-fold Range) and FetchOlder are owned by
            // their awaitActionsAsync operations, never by generic catch-up dispatch.
            dispatch(entry, result.requests.filterNot { it is Action.FetchRange || it is Action.FetchOlder })
            if (continueFill) dispatch(entry, acceptAsync(entry, Input.ContinueFill)?.requests.orEmpty())
            if (persistable && result.stateChanged && entry.persistPending.compareAndSet(false, true)) entry.scope.launch { persist(entry) }
        }
    }

    private fun recordAsyncError(entry: Entry, error: String) {
        entry.eventError = error
        entry.errorAfterOperation = synchronized(entry.operations) { entry.nextOperation }
    }

    private suspend fun reconcileAsync(entry: Entry) {
        val completion = CompletableDeferred<Unit>()
        entry.lock.withLock {
            entry.reconciliations[completion] = synchronized(entry.operations) { entry.nextOperation }
            entry.followupCoverage = null; entry.followupPages = 0
            publish(entry, verified = false)
        }
        try {
            dispatch(entry, acceptAsync(entry, Input.Reconnect)?.requests.orEmpty())
            catchUpAsync(entry)
            completion.await()
        } finally { withContext(NonCancellable) {
            entry.lock.withLock { entry.reconciliations.remove(completion) }
        } }
    }

    private suspend fun acceptAsync(
        entry: Entry,
        input: Input,
        operation: Long? = null,
        pageMeta: PendingPageMeta? = null,
        backlogFallback: Boolean? = null,
        livePushItems: Boolean = false,
        unanchoredIncremental: Boolean = false,
    ) = entry.inputs.withLock {
        acceptAsyncLocked(
            entry,
            input,
            operation,
            pageMeta = pageMeta,
            backlogFallback = backlogFallback,
            livePushItems = livePushItems,
            unanchoredIncremental = unanchoredIncremental,
        )
    }

    /** Holding inputs. Commit metadata only after queue success. */
    private suspend fun acceptAsyncLocked(
        entry: Entry,
        input: Input,
        operation: Long?,
        onAccepted: () -> Unit = {},
        pageMeta: PendingPageMeta? = null,
        backlogFallback: Boolean? = null,
        livePushItems: Boolean = false,
        unanchoredIncremental: Boolean = false,
    ): ContinuityAdapter.Applied? {
        val id = operation ?: synchronized(entry.operations) { ++entry.nextOperation }
        synchronized(entry.operations) {
            if (pageMeta != null) entry.pendingPageMeta[id] = pageMeta
            if (backlogFallback != null) entry.pendingBacklogFallbacks[id] = backlogFallback
            if (livePushItems) entry.pendingLivePushItems.add(id)
            if (unanchoredIncremental) entry.pendingUnanchoredIncremental.add(id)
        }
        val result = entry.continuity.accept(input, id)
        if (result != null) {
            synchronized(entry.operations) {
                entry.pendingPageMeta.remove(id)
                entry.pendingBacklogFallbacks.remove(id)
                entry.pendingLivePushItems.remove(id)
                entry.pendingUnanchoredIncremental.remove(id)
            }
        }
        onAccepted()
        val history = when (input) {
            is Input.Restore -> input.state.history
            is Input.Push -> input.batch.history
            is Input.Latest -> input.batch.history
            is Input.After -> input.batch.history
            is Input.Reload -> input.history
            else -> null
        }
        if (input is Input.Restore || history != null && history != entry.submittedHistory) {
            entry.historyGeneration++
            entry.submittedHistory = history
        }
        return result
    }

    private suspend fun awaitActionsAsync(
        entry: Entry,
        input: Input,
        generation: Long? = null,
        pageMeta: PendingPageMeta? = null,
    ): List<Action>? {
        val ready = CompletableDeferred<List<Action>>()
        val id = synchronized(entry.operations) { (++entry.nextOperation).also { entry.operations[it] = ready } }
        return try {
            withTimeoutOrNull(3_000) {
                var stale = false
                val result = entry.inputs.withLock {
                    if (generation != null && generation != entry.historyGeneration) { stale = true; null }
                    else acceptAsyncLocked(entry, input, id, pageMeta = pageMeta)
                }
                if (stale) null else result?.requests ?: ready.await()
            }
        } finally {
            synchronized(entry.operations) { entry.operations.remove(id) }
        }
    }

    private fun dispatch(entry: Entry, actions: List<Action>) {
        actions.forEach { action -> when (action) {
            is Action.Subscribe -> synchronized(entries) {
                if (entry.references > 0 && !entry.subscribed) entry.subscribed = connection.send(buildJsonObject {
                    envelope("subscribe", entry.key).forEach { (key, value) -> put(key, value) }
                    put("lazy_images", true); put("fold_work", action.foldWork)
                    action.sinceSeq?.let { put("since_seq", it) }
                })
            }
            is Action.FetchAfter -> entry.scope.launch {
                // Match iOS: no settling delay on a real gap. `requests` and the in-flight gate collapse duplicates.
                // The continuity already opened this read (its gate is closed): run it rather than ask again.
                var first: List<Action>? = listOf(action)
                do {
                    catchUp(entry, first)
                    first = null
                } while (!entry.continuity.asynchronous && entry.lock.withLock { entry.continuity.behind })
            }
            is Action.FetchLatest -> entry.scope.launch { latest(entry) }
            is Action.FetchRange, is Action.FetchOlder -> if (!entry.continuity.asynchronous)
                error("Unexpected standalone continuity action: $action")
        } }
    }

    private data class FillStamp(val history: String?, val generation: Long)
    private data class PageApplication(val accepted: Boolean, val actions: List<Action>?)

    private suspend fun fillStampAsync(entry: Entry) = entry.inputs.withLock {
        FillStamp(entry.submittedHistory, entry.historyGeneration)
    }

    private suspend fun queuePageAsync(
        entry: Entry,
        stamp: FillStamp,
        page: ItemsResponse,
        input: Input,
        reloadOrLatest: Boolean,
        handedOff: () -> Unit,
    ): PageApplication = entry.inputs.withLock {
        val history = entry.submittedHistory
        if ((stamp.generation != entry.historyGeneration || stamp.history != history) && page.history != history)
            return@withLock PageApplication(false, null)
        val meta = PendingPageMeta(
            fallback = page.fallback,
            moreAfter = page.moreAfter,
            reloadOrLatest = reloadOrLatest,
            after = !reloadOrLatest,
            hasItems = page.items.isNotEmpty(),
            timelineEntries = if (reloadOrLatest) page.timelineEntries else null,
            replaceTimelineEntries = reloadOrLatest,
            clearFloorSeq = page.clearFloorSeq,
            clearFloorHistory = page.history,
            updateClearFloor = !page.fallback && (reloadOrLatest || page.clearFloorSeq != null),
            authoritativeReload = reloadOrLatest && !page.fallback,
        )
        val result = acceptAsyncLocked(entry, input, null, handedOff, pageMeta = meta)
        PageApplication(true, result?.requests)
    }

    private suspend fun latest(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
    ) = latestPage(entry, initial = initial, allowWatchOnNotLoaded = allowWatchOnNotLoaded, silentOnError = false)

    /**
     * When cold-opening a session restored from disk cache, background fold grouping may differ between the cached
     * snapshot and the first network page (for example, legacy fold vs adopted timeline `fold_classes`, or a policy
     * updated while offline). In that case replace the whole window cleanly via [Input.Reload] once the first network
     * page arrives so two groupings are never merged, while keeping the cached snapshot visible until then.
     */
    private fun shouldReplaceRestoredCache(entry: Entry, page: ItemsResponse): Boolean {
        if (!entry.restoredFromCache) return false
        val policyFolds = when (val policy = backgroundFoldPolicy[entry.key]) {
            is persona.core.contracts.api.BackgroundFoldRequest.Timeline -> true
            is persona.core.contracts.api.BackgroundFoldRequest.Legacy -> policy.enabled
            null -> false
        }
        val cachedHasBackgroundFold = entry.reducer.items.any {
            it.kind == "fold" && it.fold?.scope == "background"
        }
        val pageHasTimelineOrBackgroundFold = page.timelineEntries.isNotEmpty() ||
            page.items.any { it.kind == "fold" && it.fold?.scope == "background" }
        return policyFolds || cachedHasBackgroundFold || pageHasTimelineOrBackgroundFold
    }

    private suspend fun latestPage(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
        silentOnError: Boolean = false,
    ) {
        if (entry.continuity.asynchronous) {
            latestAsync(entry, initial, allowWatchOnNotLoaded, silentOnError)
            return
        }
        entry.requests.withLock {
            try {
                val history = entry.lock.withLock { entry.reducer.history }
                val page = transport.items(entry.key, listQuery(entry.key))
                var shouldPersist = false
                entry.lock.withLock {
                    if (page.history != null && page.history == entry.retiredClearHistory) {
                        dispatch(entry, listOf(Action.FetchLatest()))
                        return@withLock
                    }
                    if (history != entry.reducer.history && page.history != entry.reducer.history) {
                        dispatch(entry, listOf(Action.FetchLatest()))
                        return@withLock
                    }
                    entry.tailBranches = page.tailBranches
                    entry.tailBranchesHistory = page.history
                    firstPageIn(entry)
                    if (page.fallback) {
                        // Degraded fallback page merges display items via Input.Older so covered & loadedOnce never
                        // advance, hasMore stays true whenever history start is unproven, pageError stays intact,
                        // cache is never persisted, and bounded auto-retry continues within its 3-attempt budget.
                        val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                        entry.continuity.accept(Input.Older(page.items, hasMore = effectiveHasMore))
                        entry.partial = true
                        if (page.items.isNotEmpty()) entry.replacing = null
                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) {
                            scheduleAutoRetryLocked(entry)
                        }
                        publish(entry, verified = false)
                    } else {
                        adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = true)
                        val previousHistory = entry.reducer.history
                        val replaceCache = initial && shouldReplaceRestoredCache(entry, page)
                        val result = if (initial && !replaceCache) entry.continuity.accept(Input.Latest(Batch(page.items, page.history,
                            toSeq = page.toSeq, hasMore = page.hasMore, committedToSeq = page.committedToSeq)))!!
                        else entry.continuity.accept(Input.Reload(page.items, page.history, page.toSeq, page.hasMore,
                            committedToSeq = page.committedToSeq))!!
                        val overtaken = result.state.items.any { it.seq > result.state.covered }
                        if (!overtaken && !entry.continuity.behind) {
                            markAnchoredLocked(entry)
                        }
                        entry.pageEpoch++
                        entry.liveUpdatedAfterPage = false
                        entry.timelineEntries.clear()
                        page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                        entry.eventError = null
                        shouldPersist = true
                        updateReplacing(entry, previousHistory, result.state, emptyList(), released = true,
                            contentApplied = true, gap = result.gap)
                        publish(entry, verified = !overtaken)
                        if (overtaken || entry.continuity.behind) dispatch(entry, entry.continuity.accept(Input.HubChanged)!!.requests)
                    }
                }
                if (shouldPersist) persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) {
                if (!silentOnError) entry.lock.withLock {
                    if (allowWatchOnNotLoaded && notLoaded(error)) awaitWatch(entry)
                    else {
                        firstPageIn(entry)
                        recordTailFailureLocked(entry, error)
                    }
                }
            }
            finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.FillFailed) } } }
        }
    }

    private suspend fun latestAsync(
        entry: Entry,
        initial: Boolean = false,
        allowWatchOnNotLoaded: Boolean = initial,
        silentOnError: Boolean = false,
    ): Boolean = entry.requests.withLock {
        var ownsTransfer = true
        var queued = false
        try {
            val stamp = fillStampAsync(entry)
            val page = transport.items(entry.key, listQuery(entry.key))
            currentCoroutineContext().ensureActive()
            if (entry.lock.withLock { page.history != null && page.history == entry.retiredClearHistory }) {
                dispatch(entry, listOf(Action.FetchLatest()))
                ownsTransfer = false
                return@withLock false
            }
            if (page.fallback) {
                val effectiveHasMore = entry.lock.withLock { entry.reducer.hasMore != false || page.hasMore }
                acceptAsync(entry, Input.Older(page.items, hasMore = effectiveHasMore), pageMeta = PendingPageMeta(fallback = true))
                entry.lock.withLock {
                    entry.tailBranches = page.tailBranches
                    entry.tailBranchesHistory = page.history
                    entry.partial = true
                    firstPageIn(entry)
                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) {
                        scheduleAutoRetryLocked(entry)
                    }
                    publish(entry, verified = false)
                }
                return@withLock false
            }
            val replaceCache = initial && entry.lock.withLock { shouldReplaceRestoredCache(entry, page) }
            val input = if (initial && !replaceCache) Input.Latest(Batch(page.items, page.history, toSeq = page.toSeq,
                hasMore = page.hasMore, committedToSeq = page.committedToSeq))
                else Input.Reload(page.items, page.history, page.toSeq, page.hasMore, committedToSeq = page.committedToSeq)
            val result = queuePageAsync(entry, stamp, page, input, reloadOrLatest = true) { ownsTransfer = false }
            if (!result.accepted) {
                dispatch(entry, listOf(Action.FetchLatest()))
                ownsTransfer = false // Ownership moved to the replacement transfer.
            } else {
                queued = true
                entry.lock.withLock {
                    val changed = entry.tailBranches != page.tailBranches
                    entry.tailBranches = page.tailBranches
                    entry.tailBranchesHistory = page.history
                    if (changed) publish(entry)
                }
                if (result.actions != null) {
                    dispatch(entry, result.actions)
                    persist(entry)
                }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) {
            if (!silentOnError) entry.lock.withLock {
                if (allowWatchOnNotLoaded && notLoaded(error)) awaitWatch(entry)
                else {
                    firstPageIn(entry)
                    recordTailFailureLocked(entry, error, async = true)
                }
            }
        } finally { withContext(NonCancellable) {
            if (ownsTransfer) acceptAsync(entry, Input.FillFailed)
        } }
        queued
    }

    /**
     * The open's first read was refused as not_loaded: the agent's engine let it go, and its runtime reads it only while
     * its chat is watched (Paseo, docs/integrations/paseo.md "Content", #8132). The subscribe that follows this read loads
     * it, and the hub's backlog brings the page a second or three later. Until then the chat keeps its loading state, not
     * the refusal (#8321): any items event ends the wait, the hub's error for the chat says why it can't, and after
     * [NOT_LOADED_WAIT_MILLIS] with neither the chat says it could not sync. Called holding [Entry.lock].
     */
    private fun awaitWatch(entry: Entry) {
        entry.firstPagePending = true
        entry.eventError = null // a wait of an earlier open that ran out
        entry.notLoadedWait?.cancel()
        entry.notLoadedWait = entry.scope.launch {
            delay(NOT_LOADED_WAIT_MILLIS)
            entry.lock.withLock {
                if (!entry.firstPagePending) return@withLock
                entry.firstPagePending = false
                if (entry.continuity.asynchronous) recordAsyncError(entry, DataText.of(Key.ChatSyncFailed))
                else entry.eventError = DataText.of(Key.ChatSyncFailed)
                publish(entry, verified = false)
            }
        }
        publish(entry, verified = false)
    }

    /** Something came from the hub for the chat (a page, items, its error): no first page pends. Holding [Entry.lock]. */
    private fun firstPageIn(entry: Entry) {
        entry.firstPagePending = false
        entry.notLoadedWait?.cancel()
        entry.notLoadedWait = null
    }

    private fun notLoaded(error: Throwable) = hubCodedFailure(error)?.code == NOT_LOADED

    /** A history read the node answered as gone: terminal for paging, with the hub's own sentence for the chat. */
    private fun missingHistory(error: Throwable): String? {
        val coded = hubCodedFailure(error) ?: return null
        if (coded.status != 404 || coded.code != NOT_FOUND) return null
        return (coded as? Throwable)?.message?.takeIf { it.isNotBlank() } ?: DataText.of(Key.ChatSyncFailed)
    }

    /** Holding [Entry.lock]: clears tail failure state and cancels any armed auto-retry once an authoritative page commits. */
    private fun markAnchoredLocked(entry: Entry) {
        entry.anchored = true
        entry.partial = false
        entry.pageError = null
        entry.pageErrorKind = null
        entry.autoRetryJob?.cancel()
        entry.autoRetryJob = null
        entry.autoRetryPending = false
        entry.autoRetryDeferred = false
        entry.autoRetryAttempts = 0
    }

    /** Holding [Entry.lock]: records a `/items` tail-load failure and arms bounded short-backoff auto-retry if retryable. */
    private fun recordTailFailureLocked(entry: Entry, error: Throwable, async: Boolean = false) {
        val classification = classifyItemsError(error)
        val missing = missingHistory(error)
        val legacyError = missing ?: DataText.of(Key.ChatSyncFailed)
        if (async) recordAsyncError(entry, legacyError) else entry.eventError = missing
        if (entry.reducer.items.isEmpty() || !entry.anchored) {
            entry.pageError = classification.message
            entry.pageErrorKind = classification.kind
            if (classification.retryable) {
                scheduleAutoRetryLocked(entry)
            } else {
                entry.autoRetryJob?.cancel()
                entry.autoRetryJob = null
                entry.autoRetryPending = false
                entry.autoRetryDeferred = false
            }
        }
        publish(entry, verified = false)
        // Preserve legacy `error` string for existing callers when `eventError` is null on non-404 errors.
        if (entry.state.value.error == null) {
            entry.state.update { it.copy(loading = false, error = legacyError, verified = false) }
        }
    }

    /** Holding [Entry.lock]: true when the session still needs bounded recovery retries. */
    private fun needsAutoRetryLocked(entry: Entry): Boolean =
        !entry.anchored && (entry.pageError != null || entry.partial) && entry.pageErrorKind != ItemsErrorKind.Unavailable

    /** Holding [Entry.lock]: arms the next bounded backoff timer (`2s -> 5s -> 10s`, max 3 attempts) when visible & online. */
    private fun scheduleAutoRetryLocked(entry: Entry) {
        if (entry.autoRetryAttempts >= itemsAutoRetryDelaysMillis.size) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            return
        }
        val active = synchronized(entries) { entry.references > 0 }
        if (!active || !needsAutoRetryLocked(entry)) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = false
            return
        }
        if (!foreground.value || connection.state.value != ConnectionState.Online) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            entry.autoRetryDeferred = true
            return
        }
        if (entry.autoRetryJob?.isActive == true) return
        val delayMs = itemsAutoRetryDelaysMillis[entry.autoRetryAttempts]
        entry.autoRetryDeferred = false
        entry.autoRetryPending = true
        entry.autoRetryJob = entry.scope.launch {
            delay(delayMs)
            runAutoRetry(entry)
        }
    }

    /** Holding [Entry.lock]: pauses an armed retry timer while offline or backgrounded. */
    private fun pauseAutoRetryLocked(entry: Entry) {
        if (entry.autoRetryJob?.isActive == true || entry.autoRetryPending) {
            entry.autoRetryJob?.cancel()
            entry.autoRetryJob = null
            entry.autoRetryPending = false
            if (needsAutoRetryLocked(entry)) {
                entry.autoRetryDeferred = true
            }
        }
    }

    /** Holding [Entry.lock]: resumes a deferred auto-retry once back online and in the foreground. */
    private fun resumeAutoRetryLocked(entry: Entry) {
        if (!entry.autoRetryDeferred) return
        if (needsAutoRetryLocked(entry)) {
            scheduleAutoRetryLocked(entry)
            publish(entry)
        } else {
            entry.autoRetryDeferred = false
        }
    }

    private suspend fun runAutoRetry(entry: Entry) {
        val shouldRun = entry.lock.withLock {
            entry.autoRetryJob = null
            val active = synchronized(entries) { entry.references > 0 }
            if (!active || !needsAutoRetryLocked(entry) || entry.retrying ||
                entry.autoRetryAttempts >= itemsAutoRetryDelaysMillis.size
            ) {
                entry.autoRetryPending = false
                entry.autoRetryDeferred = false
                publish(entry)
                return@withLock false
            }
            if (!foreground.value || connection.state.value != ConnectionState.Online) {
                entry.autoRetryPending = false
                entry.autoRetryDeferred = true
                publish(entry)
                return@withLock false
            }
            entry.autoRetryAttempts++
            entry.autoRetryPending = false
            entry.retrying = true
            publish(entry)
            true
        }
        if (!shouldRun) return
        try {
            latest(entry, initial = !entry.anchored, allowWatchOnNotLoaded = false)
        } finally {
            withContext(NonCancellable) {
                entry.lock.withLock {
                    entry.retrying = false
                    publish(entry)
                }
            }
        }
    }

    /** [first]: a read the continuity already issued; without it, [ContinuityAdapter.Input.ContinueFill] opens one. */
    private suspend fun catchUp(entry: Entry, first: List<Action>? = null) {
        if (entry.continuity.asynchronous) { catchUpAsync(entry, first); return }
        entry.requests.withLock {
            var actions = first ?: entry.lock.withLock { entry.continuity.accept(Input.ContinueFill)!!.requests }
            try {
                while (actions.isNotEmpty()) {
                    actions = when (val action = actions.single()) {
                        is Action.FetchAfter -> {
                            val history = entry.lock.withLock { entry.reducer.history }
                            val page = transport.items(entry.key, ItemsQuery(afterSeq = action.afterSeq))
                            entry.lock.withLock {
                                if (page.history != null && page.history == entry.retiredClearHistory) {
                                    return@withLock listOf(Action.FetchLatest())
                                }
                                if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                    return@withLock listOf(Action.FetchLatest())
                                }
                                if (!page.fallback && page.clearFloorSeq != null) {
                                    adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = false)
                                }
                                if (page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                                    entry.tailBranches = page.tailBranches
                                    entry.tailBranchesHistory = page.history
                                }
                                firstPageIn(entry)
                                if (page.fallback) {
                                    val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                                    entry.continuity.accept(Input.Older(page.items, hasMore = effectiveHasMore))
                                    entry.partial = true
                                    if (page.items.isNotEmpty()) entry.replacing = null
                                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                    publish(entry, verified = false)
                                    emptyList()
                                } else {
                                    val previousHistory = entry.reducer.history
                                    val result = entry.continuity.accept(Input.After(Batch(page.items, page.history,
                                        page.fromSeq, page.toSeq, moreAfter = page.moreAfter, committedToSeq = page.committedToSeq)))!!
                                    if (page.items.isNotEmpty()) entry.liveUpdatedAfterPage = true
                                    val overtaken = result.state.items.any { it.seq > result.state.covered }
                                    val caughtUp = !page.moreAfter && result.gap == Gap.None && !overtaken && result.requests.isEmpty()
                                    if (caughtUp) {
                                        markAnchoredLocked(entry)
                                        entry.eventError = null
                                    }
                                    val nextRequests = if (result.requests.isEmpty() && overtaken)
                                        entry.continuity.accept(Input.ContinueFill)!!.requests else result.requests
                                    updateReplacing(entry, previousHistory, result.state, nextRequests, released = false,
                                        contentApplied = true, gap = result.gap,
                                        zeroOriginComplete = page.fromSeq == 0 && !page.moreAfter)
                                    publish(entry, verified = caughtUp && result.verified)
                                    nextRequests
                                }
                            }
                        }
                        is Action.FetchLatest -> {
                            val history = entry.lock.withLock { entry.reducer.history }
                            val page = transport.items(entry.key, listQuery(entry.key))
                            entry.lock.withLock {
                                if (page.history != null && page.history == entry.retiredClearHistory) {
                                    return@withLock listOf(Action.FetchLatest())
                                }
                                if (history != entry.reducer.history && page.history != entry.reducer.history) {
                                    return@withLock listOf(Action.FetchLatest())
                                }
                                entry.tailBranches = page.tailBranches
                                entry.tailBranchesHistory = page.history
                                firstPageIn(entry)
                                if (page.fallback) {
                                    val effectiveHasMore = entry.reducer.hasMore != false || page.hasMore
                                    entry.continuity.accept(Input.Older(page.items, hasMore = effectiveHasMore))
                                    entry.partial = true
                                    if (page.items.isNotEmpty()) entry.replacing = null
                                    if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                                    publish(entry, verified = false)
                                    emptyList()
                                } else {
                                    adoptClearFloorLocked(entry, page.history, page.clearFloorSeq, authoritativeReload = true)
                                    val previousHistory = entry.reducer.history
                                    val result = entry.continuity.accept(Input.Reload(page.items, page.history, page.toSeq,
                                        page.hasMore, committedToSeq = page.committedToSeq))!!
                                    val overtaken = result.state.items.any { it.seq > result.state.covered }
                                    val settledTail = !overtaken && !entry.continuity.behind
                                    if (settledTail) {
                                        markAnchoredLocked(entry)
                                        entry.eventError = null
                                    }
                                    entry.pageEpoch++
                                    entry.liveUpdatedAfterPage = false
                                    entry.timelineEntries.clear()
                                    page.timelineEntries.forEach { entry.timelineEntries[it.id.raw] = it }
                                    updateReplacing(entry, previousHistory, result.state, emptyList(), released = true,
                                        contentApplied = true, gap = result.gap)
                                    publish(entry, verified = settledTail)
                                    if (overtaken || entry.continuity.behind) entry.continuity.accept(Input.ContinueFill)!!.requests else emptyList()
                                }
                            }
                        }
                        else -> error("Unexpected catch-up action: $action")
                    }
                }
                if (entry.lock.withLock { entry.anchored && !entry.partial }) persist(entry)
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Exception) { entry.lock.withLock {
                // While the open waits for the watch (awaitWatch), a catch-up its runtime refuses alike says nothing new.
                if (entry.notLoadedWait?.isActive != true || !notLoaded(error)) {
                    recordTailFailureLocked(entry, error)
                }
            } }
            finally { withContext(NonCancellable) { entry.lock.withLock { entry.continuity.accept(Input.FillFailed) } } }
        }
    }

    private suspend fun catchUpAsync(entry: Entry, first: List<Action>? = null) = entry.requests.withLock {
        var ownsTransfer = first?.isNotEmpty() == true
        try {
            var actions = first ?: acceptAsync(entry, Input.ContinueFill)?.requests.orEmpty()
            while (actions.isNotEmpty()) {
                ownsTransfer = true
                val action = actions.single()
                val stamp = fillStampAsync(entry)
                val page = when (action) {
                    is Action.FetchAfter -> transport.items(entry.key, ItemsQuery(afterSeq = action.afterSeq))
                    is Action.FetchLatest -> transport.items(entry.key, listQuery(entry.key))
                    else -> error("Unexpected catch-up action: $action")
                }
                currentCoroutineContext().ensureActive()
                if (entry.lock.withLock { page.history != null && page.history == entry.retiredClearHistory }) {
                    actions = listOf(Action.FetchLatest())
                    continue
                }
                if (page.fallback) {
                    val effectiveHasMore = entry.lock.withLock { entry.reducer.hasMore != false || page.hasMore }
                    acceptAsync(entry, Input.Older(page.items, hasMore = effectiveHasMore), pageMeta = PendingPageMeta(fallback = true))
                    entry.lock.withLock {
                        if (action is Action.FetchLatest || page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                            entry.tailBranches = page.tailBranches
                            entry.tailBranchesHistory = page.history
                        }
                        entry.partial = true
                        firstPageIn(entry)
                        if (entry.pageErrorKind != ItemsErrorKind.Unavailable) scheduleAutoRetryLocked(entry)
                        publish(entry, verified = false)
                    }
                    break
                }
                val input = when (action) {
                    is Action.FetchAfter -> Input.After(Batch(page.items, page.history, page.fromSeq, page.toSeq,
                        moreAfter = page.moreAfter, committedToSeq = page.committedToSeq))
                    else -> Input.Reload(page.items, page.history, page.toSeq, page.hasMore, committedToSeq = page.committedToSeq)
                }
                val result = queuePageAsync(entry, stamp, page, input, reloadOrLatest = action is Action.FetchLatest) { ownsTransfer = false }
                if (!result.accepted) { actions = listOf(Action.FetchLatest()); continue }
                if (action is Action.FetchLatest || page.tailBranches.isNotEmpty() || (page.history != null && page.history != entry.tailBranchesHistory)) {
                    entry.lock.withLock {
                        val changed = entry.tailBranches != page.tailBranches
                        entry.tailBranches = page.tailBranches
                        entry.tailBranchesHistory = page.history
                        if (changed) publish(entry)
                    }
                }
                // A queued response belongs to the applied callback, including any subsequent transport.
                actions = result.actions ?: break
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (error: Exception) { entry.lock.withLock {
            if (entry.notLoadedWait?.isActive != true || !notLoaded(error)) {
                recordTailFailureLocked(entry, error, async = true)
            }
        } } finally { withContext(NonCancellable) {
            if (ownsTransfer) acceptAsync(entry, Input.FillFailed)
        } }
    }

    private suspend fun persist(entry: Entry) = entry.saving.withLock {
        // From here an event's change may be missing from the snapshot below, so the next event starts another save.
        entry.persistPending.set(false)
        val snapshot = entry.lock.withLock {
            // A held replacement keeps the previous history on screen; its intermediate empty state is never saved.
            if (entry.replacing != null) return@withLock null
            // Every page, catch-up and push of a chat saves through here: one nobody observes stops growing.
            if (trimUnobserved(entry)) publish(entry)
            entry.reducer.cacheSnapshot()
        } ?: return@withLock
        try {
            cache.save(entry.key, snapshot)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Throwable) {
            logger.log(Level.WARNING, "Chat cache save failed", failure)
        }
    }

    private suspend fun clearCacheQuietly(session: SessionKey) = withContext(NonCancellable) {
        try {
            cache.clear(session)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Throwable) {
            // Best-effort cleanup; the hub remains authoritative.
        }
    }

    private fun publish(entry: Entry, verified: Boolean = entry.state.value.verified) {
        (sessions as? HubSessionsRepository)?.verifiedLists?.value?.let { authority ->
            entry.currentSessions = authority.sessions[entry.key.machineId]
            entry.machineOnline = authority.machines?.firstOrNull { it.id == entry.key.machineId }?.online
        }
        val held = entry.replacing
        val metadata = entry.currentSessions?.firstOrNull { it.key == entry.key }
            ?: sessions.sessions.value.firstOrNull { it.key == entry.key }
        val previous = metadata ?: entry.previousSession
        if (metadata != null) entry.previousSession = metadata
        val machineOnline = entry.machineOnline.takeIf { connection.state.value == ConnectionState.Online }
        // Ended and replaced stay latched while lists are unknown; a verified list that drops the session and later
        // lists it again (resume reuses the id, #4986) undoes them, a confirmed close included.
        var relisted = false
        entry.currentSessions?.takeIf { machineOnline == true }?.let { current ->
            val listed = current.firstOrNull { it.key == entry.key }
            if (listed == null || listed.status == "offline") entry.listedGone = true
            else if (entry.listedGone) {
                entry.listedGone = false
                entry.closeConfirmed = false
                relisted = true
            }
        }
        if (held != null) {
            val runtime = previous?.let {
                SessionRuntimeState.map(it, entry.currentSessions, machineOnline,
                    closeConfirmed = entry.closeConfirmed, stopRequested = entry.stopRequested,
                    recordedTurnDurationSeconds = held.turnDurationSeconds)
            } ?: SessionRuntimeState(turnDurationSeconds = held.turnDurationSeconds)
            if (runtime.ended || metadata?.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
            entry.state.update {
                held.copy(
                    loading = false,
                    loadingOlder = it.loadingOlder,
                    error = entry.eventError,
                    verified = false,
                    ended = runtime.ended || (it.ended && !relisted),
                    replaced = runtime.replaced || (it.replaced && !relisted),
                    stopping = runtime.stopping,
                    pageError = entry.pageError,
                    pageErrorKind = entry.pageErrorKind,
                    retrying = entry.retrying,
                    autoRetryPending = entry.autoRetryPending,
                )
            }
            return
        }
        if (entry.seenHistory != entry.reducer.history) {
            if (entry.seenHistory != null) {
                entry.realtime.reset()
                entry.turnDurationSeconds = null
                entry.durationAfterSeq = 0
            }
            if (entry.tailBranchesHistory != entry.reducer.history) {
                entry.tailBranches = emptyList()
                entry.tailBranchesHistory = entry.reducer.history
            }
            if (entry.reducer.history != null &&
                entry.clearFloorHistory != null &&
                entry.reducer.history != entry.clearFloorHistory
            ) {
                entry.showingBeforeClear = false
                entry.beforeClearNextSeq = null
                entry.beforeClearItems = emptyList()
            }
            entry.lastSeen = null
            entry.seenHistory = entry.reducer.history
        }
        val recorded = if (entry.showingBeforeClear && entry.beforeClearItems.isNotEmpty()) {
            mergeBeforeClearItems(entry.beforeClearItems, entry.reducer.items, entry.clearFloorSeq)
        } else {
            entry.reducer.items
        }
        if (entry.pendingReplacementDelta != null || entry.pendingReplacementDeltaEnded) {
            val bufferedDelta = entry.pendingReplacementDelta
            val bufferedEnd = entry.pendingReplacementDeltaEnded
            entry.pendingReplacementDelta = null
            entry.pendingReplacementDeltaEnded = false
            if (bufferedDelta != null) entry.realtime.delta(bufferedDelta, recorded)
            if (bufferedEnd) entry.realtime.finish()
        }
        val userId = recorded.lastOrNull { it.startsRecordedTurn }?.id
        if (entry.lastUserId != userId) {
            if (entry.lastUserId != null) entry.turnDurationSeconds = null
            entry.lastUserId = userId
        }
        if (entry.durationItems !== recorded) {
            entry.durationItems = recorded
            entry.durations = recordedTurnDurations(recorded)
            entry.durationSeconds = entry.durations.mapValues { it.value.seconds }
        }
        val durations = entry.durations
        durations[userId]?.takeIf { it.seq > entry.durationAfterSeq }?.let { entry.turnDurationSeconds = it.seconds }
        val runtime = previous?.let {
            SessionRuntimeState.map(it, entry.currentSessions, machineOnline,
                closeConfirmed = entry.closeConfirmed, stopRequested = entry.stopRequested,
                recordedTurnDurationSeconds = entry.turnDurationSeconds)
        } ?: SessionRuntimeState(turnDurationSeconds = entry.turnDurationSeconds)
        if (runtime.ended || metadata?.status in listOf("idle", "done", "offline", "blocked")) entry.stopRequested = false
        val seenAt = parseTime(metadata?.seenAt)
        val lastSeen = entry.lastSeen?.id ?: recorded.lastOrNull {
            seenAt != null && parseTime(it.ts)?.let { time -> time <= seenAt } == true
        }?.id
        // Only the hub's fresh list counts (cleared while offline); a session missing from it is left alone. While it
        // still works the hub resends its live text, so the draft stays and is overwritten in place.
        if (entry.reconnected && entry.currentSessions?.firstOrNull { it.key == entry.key }?.status
                ?.let { it != "working" && it != "blocked" } == true) {
            entry.realtime.finish()
            entry.reconnected = false
        }
        val items = entry.realtime.structuralItems(recorded)
        entry.realtime.publishLiveText(recorded)
        // Loading while the hub has not answered for the chat yet and nothing was restored from disk cache:
        // an unanchored incremental push or live draft arriving before the first page must not hide initial loading (#32010).
        val initialLoading = entry.firstPagePending && (items.isEmpty() || (!entry.anchored && !entry.restoredFromCache))
        val hasOlder = entry.reducer.hasMore == true || (entry.showingBeforeClear && entry.beforeClearNextSeq != null)
        entry.state.update { it.copy(items = items, loading = initialLoading,
            history = entry.reducer.history,
            streamingItemIds = entry.realtime.streamingItemIds(),
            liveText = entry.realtime.liveText(),
            canonicalItemIds = entry.realtime.canonicalItemIds(),
            hasOlder = hasOlder, olderBoundaryKnown = entry.reducer.hasMore != null,
            error = entry.eventError, verified = verified,
            lastSeenMessageId = lastSeen?.let(entry.realtime::displayId),
            ended = runtime.ended || (it.ended && !relisted), replaced = runtime.replaced || (it.replaced && !relisted),
            stopping = runtime.stopping, turnDurationSeconds = runtime.turnDurationSeconds,
            recordedTurnDurations = entry.durationSeconds,
            tailBranches = entry.tailBranches,
            pageError = entry.pageError,
            pageErrorKind = entry.pageErrorKind,
            anchored = entry.anchored,
            partial = entry.partial,
            retrying = entry.retrying,
            autoRetryPending = entry.autoRetryPending,
            pageEpoch = entry.pageEpoch,
            liveUpdatedAfterPage = entry.liveUpdatedAfterPage,
            timelineEntries = entry.timelineEntries.values.toList(),
            clearFloorSeq = entry.clearFloorSeq,
            showingBeforeClear = entry.showingBeforeClear,
            beforeClearNextSeq = entry.beforeClearNextSeq) }
        // However the items came (an event, a page, a catch-up), a message sent from here that is in them is shown.
        val observed = recorded
        if (transcript != null && observed.isNotEmpty() && observed != entry.observedTranscript) {
            entry.observedTranscript = observed
            entry.scope.launch {
                try { transcript.invoke(entry.key, observed) }
                catch (cancelled: CancellationException) { throw cancelled }
                catch (_: Exception) { entry.observedTranscript = null }
            }
        }
    }

    private fun adoptClearFloorLocked(
        entry: Entry,
        incomingHistory: String?,
        incomingFloor: Int?,
        authoritativeReload: Boolean,
    ): Boolean {
        if (incomingFloor != null && incomingFloor >= 0) {
            val floorChanged = entry.clearFloorSeq != incomingFloor
            val historyChanged = incomingHistory != null &&
                entry.clearFloorHistory != null &&
                entry.clearFloorHistory != incomingHistory
            if (floorChanged || historyChanged) {
                if (historyChanged) {
                    entry.retiredClearHistory = entry.clearFloorHistory
                }
                entry.clearFloorSeq = incomingFloor
                entry.clearFloorHistory = incomingHistory ?: entry.reducer.history
                entry.showingBeforeClear = false
                entry.beforeClearNextSeq = null
                entry.beforeClearItems = emptyList()
                return true
            }
            if (entry.clearFloorHistory == null && incomingHistory != null) {
                entry.clearFloorHistory = incomingHistory
            }
            return false
        }
        if (authoritativeReload &&
            incomingFloor == null &&
            entry.clearFloorSeq != null &&
            incomingHistory != null &&
            incomingHistory != entry.clearFloorHistory
        ) {
            entry.clearFloorSeq = null
            entry.clearFloorHistory = null
            entry.showingBeforeClear = false
            entry.beforeClearNextSeq = null
            entry.beforeClearItems = emptyList()
            return true
        }
        return false
    }

    private fun mergeBeforeClearItems(beforeClear: List<Item>, current: List<Item>, floor: Int?): List<Item> {
        if (beforeClear.isEmpty()) return current
        val kept = LinkedHashMap<String, Item>(beforeClear.size + current.size)
        beforeClear.forEach { item ->
            if (floor == null || item.seq <= floor) kept[item.id] = item
        }
        current.forEach { item -> kept[item.id] = item }
        return kept.values.sortedWith(compareBy<Item> { it.seq }.thenBy { part(it) })
    }

    private fun envelope(type: String, session: SessionKey) = buildJsonObject {
        put("type", type); put("machine_id", session.machineId); put("session_id", session.sessionId)
    }
    private fun part(item: Item) = item.id.substringAfterLast('#').toIntOrNull() ?: 0

    private sealed interface PushPlan {
        data object Ignore : PushPlan
        data class Fallback(val input: Input.Older) : PushPlan
        data class UnanchoredIncremental(val input: Input) : PushPlan
        data class Normal(val input: Input.Push, val backlogFallback: Boolean?) : PushPlan
    }

    companion object {
        /** The code of a read that would start the agent: one its engine let go, read only while watched (#8132). */
        private const val NOT_LOADED = "not_loaded"
        private const val NOT_FOUND = "not_found"
        /**
         * How long an open whose first read was refused as not_loaded waits for the watch ([awaitWatch]): the web's read
         * time (`READ_TIMEOUT_MS`), past the hub's own limits for a backlog (10 s for the watch, then 30 s for the read),
         * so the hub's error for the chat comes first.
         */
        internal const val NOT_LOADED_WAIT_MILLIS = 45_000L
        /** The items an unobserved chat keeps: as many as the hub's catch-up page (`server/internal/node/node.go`, `f.After`). */
        internal const val UNOBSERVED_ITEMS = 500
        /** Bounded short-backoff retry delays (`2s -> 5s -> 10s`, max 3 attempts) matching web `useTranscript.ts` (#22336). */
        internal val ITEMS_AUTO_RETRY_DELAYS_MS = longArrayOf(2_000L, 5_000L, 10_000L)
        private val logger: Logger = Logger.getLogger(HubChatRepository::class.java.name)

        private val NON_RETRYABLE_ITEM_CODES = setOf(
            "assistant_offline",
            "agent_stopped",
            "conversation_deleted",
            "not_found",
            "not_loaded",
            "session_not_found",
            "forbidden",
            "unauthorized",
            "pairing_expired",
            "incompatible",
            "tls_required",
        )

        private val NON_RETRYABLE_HUB_MESSAGES = setOf(
            "PairingExpired",
            "CertificateMismatch",
            "Incompatible",
            "HubMismatch",
            "TlsRequired",
        )

        internal data class ItemsErrorClassification(
            val kind: ItemsErrorKind,
            val retryable: Boolean,
            val message: String,
        )

        /** Classifies `/items` tail-load failures into Timeout / Failed (retryable) vs Unavailable (non-retryable). */
        internal fun classifyItemsError(error: Throwable): ItemsErrorClassification {
            val coded = hubCodedFailure(error)
            val status = coded?.status
            val code = coded?.code
            val causes = generateSequence(error) { it.cause }.take(16).toList()
            val codedMessage = (coded as? Throwable)?.message
            val isTimeout = status == 408 || status == 504 ||
                code in setOf("timeout", "request_timeout", "gateway_timeout") ||
                causes.any { it is java.net.SocketTimeoutException || it is TimeoutCancellationException } ||
                causes.any { it is java.io.InterruptedIOException && it.message?.contains("timeout", ignoreCase = true) == true } ||
                (coded != null && status == null && (error.message == "Timeout" || codedMessage == "Timeout"))
            if (isTimeout) {
                return ItemsErrorClassification(ItemsErrorKind.Timeout, retryable = true, message = DataText.of(Key.ApiTimeout))
            }
            val isNonRetryable = (code != null && code in NON_RETRYABLE_ITEM_CODES) ||
                (status != null && status in 400..499 && status != 408 && status != 429) ||
                causes.any { it is java.security.cert.CertificateException || it is javax.net.ssl.SSLPeerUnverifiedException } ||
                (coded != null && status == null && codedMessage in NON_RETRYABLE_HUB_MESSAGES)
            if (isNonRetryable) {
                val msg = codedMessage?.takeIf { it.isNotBlank() && !it.startsWith("HTTP ") && it !in NON_RETRYABLE_HUB_MESSAGES }
                    ?: DataText.of(Key.ChatSyncFailed)
                return ItemsErrorClassification(ItemsErrorKind.Unavailable, retryable = false, message = msg)
            }
            return ItemsErrorClassification(ItemsErrorKind.Failed, retryable = true, message = DataText.of(Key.ChatSyncFailed))
        }
    }
}
