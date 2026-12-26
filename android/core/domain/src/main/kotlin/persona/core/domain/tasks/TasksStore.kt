package persona.core.domain.tasks

import java.time.Clock
import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.getAndUpdate
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.AssistantSurfaceStreamEvent
import persona.core.contracts.AssistantTrayEvent
import persona.core.contracts.AssistantViewActionEvent
import persona.core.contracts.AssistantViewBlockEvent
import persona.core.contracts.AssistantViewEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.PlanTask
import persona.core.contracts.RuleSuggestion
import persona.core.contracts.RuleSuggestionMade
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskPlanEvent
import persona.core.contracts.Todo
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.TODO_IMAGES_FEATURE
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoSpace
import persona.core.contracts.generated.TodoDecisionGroupsResponse
import persona.core.contracts.TodosEvent
import persona.core.contracts.draftPlaceholder
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.LauncherRetryUnsupportedException
import persona.core.contracts.api.PhoneQuickResults
import persona.core.contracts.api.RepositoryCatalog
import persona.core.contracts.api.RepositoryLinkInput
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.RoutedAnswerResult
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TaskAnswerOutcome
import persona.core.contracts.api.TaskRepositoryInput
import persona.core.contracts.api.TaskRepositorySet
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoReportContent
import persona.core.contracts.api.TodoSendReceiptSource
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.ConversationTray
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSharedBlocker
import persona.core.domain.views.AssistantCardActions
import persona.core.domain.views.AssistantViewStore

/**
 * The to-dos last read from this pairing's hub, kept on the phone (iOS TodoStore's StateCache): a cold start or an open
 * without the hub shows them instead of "No to-dos" until the hub answers.
 */
/** A brief row's durable action result, shared by every copy of the same round in the conversation. */
enum class BriefOutcome {
    Taken,
    Pending,
    RecordedForSupervisor,
    RecordedRefused,
    Completed,
    MarkedHandled,
    AlreadyHandled,
    HubTooOld,
}
fun briefAcceptOutcomeKey(todoId: String, askedAt: String) = "accept:$todoId:$askedAt"
fun briefLaterOutcomeKey(questionId: String) = "later:$questionId"

/**
 * What became of a card's suggested rule answered from here (#4929, docs/assistant/unified-entry.md "A rule after the same
 * answer three times").
 */
sealed interface RuleOutcome {
    /** Always was taken: what it stored ([RuleSuggestionMade.creates]; "" with the setting to turn on instead). */
    data class Made(val made: RuleSuggestionMade) : RuleOutcome

    /** Not now: the line goes, and the hub leaves it out for 30 days. */
    data object NotNow : RuleOutcome

    /** The answers do not earn it any more, or it was answered elsewhere (404): the line goes, nothing was made. */
    data object Gone : RuleOutcome
}

/** The [suggestion] a card carried when it was answered from here, and what became of it. */
data class RuleAnswer(val suggestion: RuleSuggestion, val outcome: RuleOutcome)

/**
 * The key a to-do's decision keeps its suggested rule under: the decision's own round ([askedAt]), so what was answered
 * on one decision is not drawn under the to-do's next one.
 */
fun todoRuleCard(todoId: String, askedAt: String) = "todo:$todoId:$askedAt"

/** The [TasksStore.busy] keys of a card's suggested rule: Always and Not now, one of them at a time. */
fun ruleAlwaysKey(card: String) = "rule-always:$card"
fun ruleNotNowKey(card: String) = "rule-not-now:$card"

interface TodoCache {
    suspend fun read(): List<Todo>?
    suspend fun write(todos: List<Todo>)
}

/** The whole-list projection returned with the window. History pages never replace it. */
data class TodoListMetadata(
    val counts: TodoCounts? = null,
    val sharedBlockers: List<TodoSharedBlocker> = emptyList(),
    val board: TodoBoardProjection? = null,
    val boardsByManager: Map<String, TodoBoardProjection>? = null,
)

data class TodoHistoryState(
    val managers: Set<String?> = emptySet(),
    val loading: Boolean = false,
    val failedManagers: Set<String?> = emptySet(),
)

/** A cursor walks the whole list. Only closed rows belong in the history. */
private fun Todo.isClosedHistoryRow(): Boolean = isClosedForHistory()

private class TodoHistoryProgress(val start: String) {
    var next: String? = start
    var failed = false
    val visited = mutableSetOf<String>()
    val rows = mutableSetOf<String>()
}

/** How long a Today card is held before an open asks the hub again whether its day has moved on (#5194). */
private val todayRecheck = Duration.ofMinutes(10)
private const val maximumFeedPages = 64
private const val MAX_PLANS = 1_000
private const val MAX_FEED_VERSIONS = 8_000
private const val MAX_FEED_ITEMS_PER_CONVERSATION = 2_000
private const val MAX_FEED_TEXT_CHARS = 4_000_000L

/** Default settle window for coalescing bursts of hub `TodosEvent` notifications into one reload. */
private const val defaultTodoEventDebounceMillis = 250L
/** A page can be all open rows already in the window. Skip a few without doing a full history scan. */
private const val todoHistoryPagesPerLoad = 3

class TasksStore(
    private val api: TasksApi,
    private val connection: HubConnection,
    private val scope: CoroutineScope,
    private val cache: TodoCache? = null,
    private val clock: Clock = Clock.systemDefaultZone(),
    /** The phone's own delete for Undo on a calendar quick result; null: the cards offer no Undo. */
    private val quickResults: PhoneQuickResults? = null,
    /** Short settle window for coalescing `TodosEvent` bursts; direct `reloadTodos()` still runs immediately. */
    private val todoEventDebounceMillis: Long = defaultTodoEventDebounceMillis,
    private val maxPlans: Int = MAX_PLANS,
    private val maxFeedVersions: Int = MAX_FEED_VERSIONS,
    private val maxFeedItemsPerConversation: Int = MAX_FEED_ITEMS_PER_CONVERSATION,
    private val maxFeedTextChars: Long = MAX_FEED_TEXT_CHARS,
    private val answerDeliveryTracker: TodoAnswerDeliveryTracker = TodoAnswerDeliveryTracker(clock = clock),
    /**
     * When provided (e.g. from pairing-scoped `TodoSendStateRepository.settlements`), that repository owns the single
     * `TodoSendStateEvent` WS subscription and feeds settled records here without double-processing events.
     */
    private val externalTodoSendSettlements: kotlinx.coroutines.flow.SharedFlow<TodoAnswerDeliveryRecord>? = null,
) : TodoDecisionsSource, TodoImagesSource, TodoRepositoriesSource, TodoSendReceiptSource {
    override val todoAnswerDeliveries: StateFlow<Map<String, TodoAnswerDeliveryRecord>> =
        answerDeliveryTracker.todoAnswerDeliveries

    /** Current delivery status recorded for `(todoId, round)`, if any. */
    fun answerDeliveryFor(todoId: String, round: String): TodoAnswerDeliveryRecord? =
        answerDeliveryTracker.deliveryFor(todoId, round)
    /** Created calendar event id -> its Undo state, for as long as this store lives (iOS `TasksStore.undone`). */
    private val _quickResultUndos = MutableStateFlow<Map<Long, QuickResultUndo>>(emptyMap())
    val quickResultUndos: StateFlow<Map<Long, QuickResultUndo>> = _quickResultUndos.asStateFlow()
    private val quickResultLock = Any()
    private val _todos = MutableStateFlow<List<Todo>>(emptyList())
    val todos: StateFlow<List<Todo>> = _todos.asStateFlow()
    private val _todoWindow = MutableStateFlow<List<Todo>>(emptyList())
    val todoWindow: StateFlow<List<Todo>> = _todoWindow.asStateFlow()
    private val _todoListMetadata = MutableStateFlow(TodoListMetadata())
    val todoListMetadata: StateFlow<TodoListMetadata> = _todoListMetadata.asStateFlow()
    private val _todoHistory = MutableStateFlow(TodoHistoryState())
    val todoHistory: StateFlow<TodoHistoryState> = _todoHistory.asStateFlow()
    private val historyByManager = mutableMapOf<String?, TodoHistoryProgress>()
    private val exactTodoIds = mutableSetOf<String>()
    /** The connected hub's declared capabilities; seen controls are absent without `todo_seen`. */
    val features: StateFlow<Set<String>>? = api.features
    /** Guards [answered] with the list: the cached list never replaces one the hub has given. */
    private val todosLock = Any()
    /** The hub's last answer (a list, or an older hub's 404 as none); null until it answers, while the cache shows. */
    private var answered: List<Todo>? = null
    private val acceptedAsks = mutableSetOf<Pair<String, String>>()
    private val settledBlockedAsks = mutableSetOf<Pair<String, String>>()
    private val settledAskIds = mutableSetOf<Pair<String, String>>()
    /** Confirmed writes fence only reads already in flight; a later read may legitimately reopen the task. */
    private val finishedTasks = mutableMapOf<String, Pair<TodoAsk, Todo>>()
    private val writing = Mutex()
    private val refreshingTodos = Mutex()
    private val reloadLock = Any()
    private var reloadWorkerActive = false
    private var reloadDirty = false
    private var reloadImmediate = false
    private var reloadSettleWake: CompletableDeferred<Unit>? = null
    private val agentLookup = TaskAgentLookup(api, scope)
    val agentSessions = agentLookup.sessions
    val agentLookupFailures = agentLookup.failures

    /**
     * Undo is offered for what this phone can take back: its own calendar events. A reminder is not one (Android has no
     * reminders store, so `phone_reminders_create` runs on an iPhone), and neither is a card whose result named no event.
     */
    fun canUndoQuickResult(result: QuickResult): Boolean = quickResults != null && !result.reminder && result.itemId != null

    fun quickResultUndo(result: QuickResult): QuickResultUndo =
        result.itemId?.let { _quickResultUndos.value[it] } ?: QuickResultUndo.Added

    /**
     * Undo on a quick result (iOS `TasksStore.undo(_:)`): the event comes off the phone, with no second permission prompt
     * because the user is undoing the assistant's own write. The card turns Undone as soon as the local delete returned;
     * on failure it stays Added and this is false, so the chat can say so.
     */
    suspend fun undoQuickResult(result: QuickResult): Boolean {
        if (!canUndoQuickResult(result)) return false
        val id = result.itemId ?: return false
        val remove = quickResults ?: return false
        // One delete per card: a second tap while it runs, or after it, changes nothing.
        synchronized(quickResultLock) {
            if ((_quickResultUndos.value[id] ?: QuickResultUndo.Added) != QuickResultUndo.Added) return false
            _quickResultUndos.update { it + (id to QuickResultUndo.Undoing) }
        }
        try {
            remove.removeCalendarEvent(id)
        } catch (cancelled: CancellationException) {
            _quickResultUndos.update { it - id }
            throw cancelled
        } catch (_: Exception) {
            _quickResultUndos.update { it - id }
            return false
        }
        _quickResultUndos.update { it + (id to QuickResultUndo.Undone) }
        return true
    }

    /** Called by the visible conversation; exact lookups never change the Agents list window. */
    fun watchAgents(keys: Set<persona.core.contracts.SessionKey>) = agentLookup.watch(keys)

    /**
     * The whole row of one session, as the hub holds it: list rows are summaries, which carry only where a closeout
     * stands (#3612), not what the agent said it did and verified. Null from a hub without the exact lookup.
     */
    suspend fun sessionDetail(key: persona.core.contracts.SessionKey): persona.core.contracts.Session? = api.taskAgent(key)
    private var written: List<Todo>? = null
    private val _todosSupported = MutableStateFlow(true)
    val todosSupported: StateFlow<Boolean> = _todosSupported.asStateFlow()
    private val _plans = MutableStateFlow<Map<String, TaskPlan>>(emptyMap())
    val plans: StateFlow<Map<String, TaskPlan>> = _plans.asStateFlow()
    private val _feeds = MutableStateFlow<Map<String, List<FeedItem>>>(emptyMap())
    private val feedLock = Any()
    private val feedVersions = LinkedHashMap<String, Long>()
    private val feedChars = mutableMapOf<String, Long>()
    private val activeConversations = mutableMapOf<String, Int>()
    private val fullFeedReads = mutableSetOf<String>()
    val feeds: StateFlow<Map<String, List<FeedItem>>> = _feeds.asStateFlow()
    private val _taskCards = MutableStateFlow<Map<String, List<persona.core.contracts.AssistantTaskCard>>>(emptyMap())
    val taskCards: StateFlow<Map<String, List<persona.core.contracts.AssistantTaskCard>>> = _taskCards.asStateFlow()
    private val _trays = MutableStateFlow<Map<String, ConversationTray>>(emptyMap())
    /** Each conversation's server-sorted tray (#25810): from feed reads and `assistant_tray` events. */
    val trays: StateFlow<Map<String, ConversationTray>> = _trays.asStateFlow()
    /** Conversations whose whole feed has been read once: a live item alone does not make a later load incremental (#4689). */
    private val loaded = MutableStateFlow<Set<String>>(emptySet())
    /** Conversation -> the task the next message goes straight to ("Say to 'xx'"). */
    val routes = MutableStateFlow<Map<String, String>>(emptyMap())
    val busy = MutableStateFlow<Set<String>>(emptySet())
    private val _briefOutcomes = MutableStateFlow<Map<String, BriefOutcome>>(emptyMap())
    val briefOutcomes = _briefOutcomes.asStateFlow()

    /** Transient local state after a 422 `todo_accept_delivery_changed` refusal while reloading `acceptance_recheck`. */
    private val _awaitingAcceptanceRecheck = MutableStateFlow<Map<String, String?>>(emptyMap())
    val awaitingAcceptanceRecheck = _awaitingAcceptanceRecheck.asStateFlow()
    private val _ruleAnswers = MutableStateFlow<Map<String, RuleAnswer>>(emptyMap())
    /**
     * Card -> the answer given here to the suggested rule it carried. Kept by the card, never by the suggestion's id: the
     * hub's ids name a kind and a scope, so the same id comes back on a later card (and, for the delegate, on another
     * manager's), and that card is to be answered on its own. What Always made stays for the card although the hub sends
     * it again without its suggestion; Not now and a stale suggestion last until the hub does ([ruleSettled]).
     */
    val ruleAnswers: StateFlow<Map<String, RuleAnswer>> = _ruleAnswers.asStateFlow()
    /** Message card ids put off with "Later"; another draft for the same inbox item remains visible. */
    val later = MutableStateFlow<Set<String>>(emptySet())
    /** Conversation -> when the Today card was last asked for, and the day of the card the hub gave (null while asking). */
    private val todayLock = Any()
    private val todayAsked = HashMap<String, Pair<Instant, LocalDate?>>()
    /** This hub's assistant cards (docs/assistant/assistant-views.md): live cards, answers and registered reply blocks. */
    val cards = AssistantViewStore()
    val cardActions = AssistantCardActions(api, cards, reload = { load(it, whole = true) })

    private val _lnModeEnabled = MutableStateFlow<Boolean?>(null)
    val lnModeEnabled: StateFlow<Boolean?> = _lnModeEnabled.asStateFlow()
    private val _heldPushes = MutableStateFlow(HeldPushGroups())
    val heldPushes: StateFlow<HeldPushGroups> = _heldPushes.asStateFlow()
    private val _heldPushesLoading = MutableStateFlow(false)
    val heldPushesLoading: StateFlow<Boolean> = _heldPushesLoading.asStateFlow()
    private val _heldPushesFailed = MutableStateFlow(false)
    val heldPushesFailed: StateFlow<Boolean> = _heldPushesFailed.asStateFlow()
    private val heldPushesRevision = java.util.concurrent.atomic.AtomicLong(0L)

    private fun putPlans(plans: Map<String, TaskPlan>) {
        if (plans.isEmpty()) return
        _plans.update { current ->
            val next = LinkedHashMap(current)
            for ((id, plan) in plans) {
                next.remove(id)
                next[id] = plan
            }
            while (next.size > maxPlans) {
                // Open plans and started plans with deferred tasks can still be waiting for confirmation.
                val victim = next.entries.firstOrNull { !it.value.isPendingStart && (it.value.state == "started" || it.value.state == "dismissed") } ?: break
                next.remove(victim.key)
            }
            next
        }
    }

    /** Refresh only while the main Assistant page is visible or a hub reconnects; older responses cannot land late. */
    fun refreshPushIntercepts() {
        scope.launch {
            val ticket = heldPushesRevision.incrementAndGet()
            _heldPushesLoading.value = true
            try {
                val mode = api.lnMode()
                if (ticket != heldPushesRevision.get()) return@launch
                _lnModeEnabled.value = mode?.enabled
                if (mode?.enabled != true) {
                    _heldPushes.value = HeldPushGroups()
                    _heldPushesFailed.value = false
                    return@launch
                }
                val response = api.pushIntercepts()
                if (ticket != heldPushesRevision.get()) return@launch
                val groups = heldPushGroups(response.intercepts, clock)
                if (groups != _heldPushes.value) _heldPushes.value = groups
                _heldPushesFailed.value = false
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                if (ticket != heldPushesRevision.get()) return@launch
                _heldPushesFailed.value = true
                val status = error::class.java.methods.firstOrNull { it.name == "getStatus" }?.invoke(error) as? Int
                if (status == 404 || status == 405 || error.message?.contains("404") == true) {
                    _lnModeEnabled.value = false
                    _heldPushes.value = HeldPushGroups()
                }
            } finally {
                if (ticket == heldPushesRevision.get()) _heldPushesLoading.value = false
            }
        }
    }

    fun reloadTodos() = requestTodosReload(immediate = true)

    fun missingElapsedMs(id: String): Long = clock.millis() - (missingFirstSeen[id] ?: clock.millis())

    /**
     * A plan/feed named an unknown to-do: skip the push settle and read now. Older hubs have no write sequence, so a
     * second explicit read after the grace window is what permits the gone state. Coalesced per id.
     */
    fun ensureTodo(id: String?, writeSeq: Long? = null) {
        if (id.isNullOrEmpty() || _todos.value.any { it.id == id } || !missingEnsureJobs.add(id)) return
        missingFirstSeen.putIfAbsent(id, clock.millis())
        scope.launch {
            try {
                for (attempt in 1..2) {
                    // Every read started after this point gets a ticket; its completion advances todoReadVersion to it.
                    val ticket = todoReadGeneration.get() + 1
                    reloadTodos()
                    val answered = withTimeoutOrNull(15_000) { todoReadVersion.first { it >= ticket } } != null
                    if (!answered || _todos.value.any { it.id == id }) return@launch
                    if (attempt == 1 && writeSeq != null && _todoWriteSeq.value in 1 until writeSeq) continue
                    break
                }
                markLegacyRefetch(id)
                if (writeSeq != null && _todoWriteSeq.value > 0) return@launch
                val wait = (HANDOFF_TODO_LEGACY_GRACE_MS - missingElapsedMs(id)).coerceAtLeast(0)
                delay(wait)
                if (_todos.value.any { it.id == id }) return@launch
                val secondTicket = todoReadGeneration.get() + 1
                reloadTodos()
                val answeredSecond = withTimeoutOrNull(15_000) { todoReadVersion.first { it >= secondTicket } } != null
                if (answeredSecond && _todos.value.none { it.id == id }) markLegacyRefetch(id)
            } finally {
                missingEnsureJobs.remove(id)
            }
        }
    }

    private fun markLegacyRefetch(id: String) {
        _todoLegacyConfirmed.update { it + id }
        _todoLegacyVersion.update { it + 1 }
    }

    private fun ensurePlanTodos(plan: TaskPlan) {
        for (task in plan.tasks) ensureTodo(task.todoId, task.todoWriteSeq)
    }

    /**
     * Single-flight to-do refresh with dirty coalescing:
     * - Leading edge runs immediately so single updates and direct mutations add zero latency.
     * - While a refresh is in flight, any number of concurrent `TodosEvent`s or reload calls
     *   collapse into a single `dirty` flag instead of launching queued coroutines.
     * - Trailing `TodosEvent`-only follow-ups settle briefly ([todoEventDebounceMillis]) to
     *   coalesce burst tails; a direct `reloadTodos()` wakes the settle window immediately.
     */
    private fun requestTodosReload(immediate: Boolean) {
        val launchWorker: Boolean
        val wake: CompletableDeferred<Unit>?
        synchronized(reloadLock) {
            reloadDirty = true
            if (immediate) reloadImmediate = true
            wake = if (immediate) reloadSettleWake else null
            if (reloadWorkerActive) {
                launchWorker = false
            } else {
                reloadWorkerActive = true
                launchWorker = true
            }
        }
        wake?.complete(Unit)
        if (!launchWorker) return
        scope.launch {
            try {
                var firstPass = true
                while (true) {
                    val waitBeforeFetch: Long
                    val settleWake: CompletableDeferred<Unit>?
                    synchronized(reloadLock) {
                        if (!reloadDirty) {
                            reloadWorkerActive = false
                            reloadSettleWake = null
                            return@launch
                        }
                        if (firstPass || reloadImmediate || todoEventDebounceMillis <= 0L) {
                            reloadDirty = false
                            reloadImmediate = false
                            reloadSettleWake = null
                            waitBeforeFetch = 0L
                            settleWake = null
                        } else {
                            val deferred = CompletableDeferred<Unit>()
                            reloadSettleWake = deferred
                            waitBeforeFetch = todoEventDebounceMillis
                            settleWake = deferred
                        }
                    }
                    firstPass = false
                    if (waitBeforeFetch > 0L && settleWake != null) {
                        withTimeoutOrNull(waitBeforeFetch) { settleWake.await() }
                        synchronized(reloadLock) {
                            reloadSettleWake = null
                            if (!reloadDirty) {
                                reloadWorkerActive = false
                                return@launch
                            }
                            reloadDirty = false
                            reloadImmediate = false
                        }
                    }
                    executeTodosReload()
                }
            } finally {
                synchronized(reloadLock) {
                    reloadWorkerActive = false
                    reloadSettleWake = null
                }
            }
        }
    }

    private suspend fun executeTodosReload() {
        refreshingTodos.withLock {
            val readTicket = todoReadGeneration.incrementAndGet()
            _todoRefreshing.value = true
            try {
                val completionsBeforeRead = synchronized(todosLock) { finishedTasks.toMap() }
                val snapshot = api.todoList()
                _todosSupported.value = true
                todosLoaded = true
                synchronized(todosLock) {
                    val shown = snapshot.todos.map { todo ->
                        val completion = finishedTasks[todo.id]?.takeIf { it != completionsBeforeRead[todo.id] }
                        if (completion != null && (todo.ask == null || todo.ask == completion.first)) {
                            completion.second
                        } else {
                            withoutSettledAsks(todo)
                        }
                    }
                    val windowIds = shown.mapTo(HashSet()) { it.id }
                    finishedTasks.keys.retainAll(windowIds)
                    val starts = snapshot.closedCursors.associate { it.manager to it.cursor }
                    historyByManager.keys.retainAll(starts.keys)
                    for ((manager, start) in starts) {
                        if (historyByManager[manager]?.start != start) historyByManager[manager] = TodoHistoryProgress(start)
                    }
                    historyByManager.values.forEach { it.rows.removeAll(windowIds) }
                    if (_todoWindow.value != shown) exactTodoIds.clear()
                    val historyIds = historyByManager.values.flatMapTo(HashSet()) { it.rows }
                    answered = shown
                    // The list first, then the flag, in this block: a card must not see "the list is in" while it
                    // still holds the previous one and call a just-dispatched task gone (#5110).
                    _todos.update { current ->
                        shown + current.filter {
                            it.id !in windowIds && (it.id in exactTodoIds || (it.id in historyIds && it.isClosedHistoryRow()))
                        }
                    }
                    _todoWindow.value = shown
                    _todoListMetadata.value = TodoListMetadata(
                        counts = snapshot.counts,
                        sharedBlockers = snapshot.sharedBlockers,
                        board = snapshot.board,
                        boardsByManager = snapshot.boardsByManager,
                    )
                    publishTodoHistory()
                    todosReady.value = true
                }
                val hasTodoSendState = connection.currentHello.value?.hello?.todoSendState == 1
                val reconciled = answerDeliveryTracker.reconcileWithTodos(
                    todos = snapshot.todos,
                    hasTodoSendState = hasTodoSendState,
                )
                reconciled.forEach { settled ->
                    applyAnswerDeliverySettlement(settled, triggerReload = false)
                }
                dropStaleRoutes()
                remember()
                _todoWriteSeq.value = snapshot.todoWriteSeq ?: 0L
                for (row in snapshot.todos) missingFirstSeen.remove(row.id)
                _todoLegacyConfirmed.update { current -> current - snapshot.todos.map { it.id }.toSet() }
                todoReadVersion.value = readTicket
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val status = error::class.java.methods.firstOrNull { it.name == "getStatus" }?.invoke(error) as? Int
                if (status == 404 || error.message?.contains("404") == true) {
                    _todosSupported.value = false
                    synchronized(todosLock) {
                        answered = emptyList()
                        _todos.value = emptyList()
                        _todoWindow.value = emptyList()
                        _todoListMetadata.value = TodoListMetadata()
                        historyByManager.clear()
                        exactTodoIds.clear()
                        publishTodoHistory()
                        todosReady.value = true
                    }
                    remember()
                    todoReadVersion.value = readTicket
                }
                // Failed reads retain the last confirmed binding; a reconnect or open retries the read.
            } finally {
                _todoRefreshing.value = false
            }
        }
    }

    /** Drops asks this device already saw accepted from a row just read. Called with [todosLock] held. */
    private fun withoutSettledAsks(todo: Todo): Todo {
        var reconciled = todo
        val settledTopAsk = reconciled.ask?.takeIf { ask ->
            val key = reconciled.id to ask.askedAt
            if (ask.isBlockedDelivery) key in settledBlockedAsks else key in acceptedAsks
        }
        if (settledTopAsk != null) {
            reconciled = reconciled.withoutSettledAsk(
                askedAt = settledTopAsk.askedAt,
                clearTopAsk = true,
                clearBlockedAsks = settledTopAsk.isBlockedDelivery,
            )
        }
        val viewAsks = reconciled.view?.asks
        if (!viewAsks.isNullOrEmpty()) {
            for (ownerAsk in viewAsks) {
                val askId = ownerAsk.id.trim()
                if (askId.isNotEmpty() && (reconciled.id to askId) in settledAskIds) {
                    reconciled = reconciled.withoutSettledAsk(
                        askedAt = ownerAsk.round.orEmpty(),
                        askId = askId,
                        clearTopAsk = false,
                        clearBlockedAsks = false,
                    )
                }
            }
        }
        return reconciled
    }

    /** Reads one older batch for the shown assistant, or for each manager if the list is unscoped. */
    fun loadOlderTodos(managers: Set<String?>? = null) {
        fun matches(owner: String?): Boolean = managers == null || owner in managers
        synchronized(todosLock) {
            val state = _todoHistory.value
            if (state.loading || state.managers.none(::matches)) return
            _todoHistory.value = state.copy(loading = true)
        }
        scope.launch {
            try {
                refreshingTodos.withLock {
                    for ((owner, progress) in historyByManager) {
                        if (matches(owner)) loadTodoHistory(owner, progress)
                    }
                }
            } finally {
                synchronized(todosLock) { publishTodoHistory(loading = false) }
            }
        }
    }

    private suspend fun loadTodoHistory(manager: String?, progress: TodoHistoryProgress) {
        repeat(todoHistoryPagesPerLoad) {
            val cursor = progress.next ?: return
            val known = _todos.value.mapTo(HashSet()) { it.id }
            val page = try {
                api.todoHistory(TodoHistoryCursor(manager, cursor))
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                synchronized(todosLock) { progress.failed = true }
                return
            }
            val candidates = page.todos.filter { it.id !in known && it.isClosedHistoryRow() }.distinctBy { it.id }
            val added = synchronized(todosLock) {
                progress.failed = false
                progress.visited.add(cursor)
                progress.next = page.nextCursor?.takeUnless { it.isEmpty() || it in progress.visited }
                if (candidates.isEmpty()) return@synchronized false
                val before = _todos.getAndUpdate { current -> current + candidates.excludingIdsIn(current) }
                val appended = candidates.excludingIdsIn(before)
                progress.rows.addAll(appended.map { it.id })
                appended.isNotEmpty()
            }
            if (added) return
        }
    }

    private fun List<Todo>.excludingIdsIn(other: List<Todo>): List<Todo> {
        val ids = other.mapTo(HashSet()) { it.id }
        return filterNot { it.id in ids }
    }

    /** Called with [todosLock] held. */
    private fun publishTodoHistory(loading: Boolean = _todoHistory.value.loading) {
        val available = historyByManager.filterValues { it.next != null }
        _todoHistory.value = TodoHistoryState(
            managers = available.keys,
            loading = loading,
            failedManagers = available.filterValues { it.failed }.keys,
        )
    }

    /** True while [todo] is only a list summary: its agents and the rest of its detail are not known yet. */
    fun needsDetail(todo: Todo): Boolean = api.todoNeedsDetail(todo)

    /**
     * A detail link can name a closed row outside the window, and a listed row can be a narrow summary. Fetches exactly
     * that row when it is opened.
     */
    suspend fun readTodo(id: String): Todo? = refreshingTodos.withLock {
        val before = _todos.value.firstOrNull { it.id == id }
        if (before != null && !api.todoNeedsDetail(before)) return@withLock before
        val todo = api.todo(id) ?: return@withLock before
        synchronized(todosLock) {
            if (before == null) {
                exactTodoIds.add(todo.id)
                _todos.update { current -> if (current.any { it.id == id }) current else current + todo }
                todo
            } else {
                val detail = withoutSettledAsks(todo)
                fun List<Todo>.withDetail() = map { if (it.id == id) detail.keepingWritesSince(before, it) else it }
                _todos.update { it.withDetail() }
                _todoWindow.update { it.withDetail() }
                _todos.value.firstOrNull { it.id == id } ?: detail
            }
        }
    }

    /** A swipe or a tap can change the row while its detail is on the way: those fields stay as [current] has them. */
    private fun Todo.keepingWritesSince(before: Todo, current: Todo): Todo = copy(
        doneAt = if (current.doneAt == before.doneAt) doneAt else current.doneAt,
        doneBy = if (current.doneBy == before.doneBy) doneBy else current.doneBy,
        seenAt = if (current.seenAt == before.seenAt) seenAt else current.seenAt,
        dueAt = if (current.dueAt == before.dueAt) dueAt else current.dueAt,
        dueDate = if (current.dueDate == before.dueDate) dueDate else current.dueDate,
        priority = if (current.priority == before.priority) priority else current.priority,
        // The Core detail route omits prerequisite topology.
        after = after.ifEmpty { current.after },
    )

    suspend fun readHandoff(todo: String, id: String, manager: String): persona.core.contracts.api.TodoContextHandoff? =
        withManager(todoHandoffOwner(todo, manager)) { api.todoHandoffs(todo).firstOrNull { it.id == id } }

    suspend fun requestHandoff(todo: String, manager: String, request: persona.core.contracts.api.TodoHandoffRequest):
        persona.core.contracts.api.TodoContextHandoff =
        withManager(todoHandoffOwner(todo, manager)) { api.requestTodoHandoff(todo, request) }

    private fun todoHandoffOwner(todo: String, manager: String): String =
        _todos.value.firstOrNull { it.id == todo }?.manager ?: manager

    /**
     * Keeps the hub's latest answer for the next start, one write at a time (two reads can answer out of order); a failed
     * write only costs that start its first paint.
     */
    private suspend fun remember() {
        if (cache == null) return
        writing.withLock {
            val latest = synchronized(todosLock) { answered } ?: return
            if (latest == written) return
            try { cache.write(latest); written = latest }
            catch (e: CancellationException) { throw e }
            catch (_: Exception) { }
        }
    }

    suspend fun createTodo(title: String, notes: String = "", due: TodoDue? = null): Todo {
        val created = api.createTodo(title, notes, due)
        reloadTodos()
        return created
    }

    override val todoImageFeatures: StateFlow<Set<String>>? get() = features

    override val todoImagesSupported: Boolean
        get() = TODO_IMAGES_FEATURE in features?.value.orEmpty()

    override suspend fun createTodoWithImages(
        title: String,
        notes: String,
        due: TodoDue?,
        images: List<TodoImageUpload>,
        operationId: String?,
    ): Todo {
        val created = api.createTodoWithImages(title, notes, due, images, operationId)
        reloadTodos()
        return created
    }

    override suspend fun todoImageBytes(todoId: String, imageId: String, manager: String?): ByteArray =
        api.todoImageBytes(todoId, imageId, manager)

    suspend fun todoReport(todoId: String, reportId: String, manager: String?): TodoReportContent =
        api.todoReport(todoId, reportId, manager)

    suspend fun setTodoDone(todo: Todo, done: Boolean): Todo {
        val before = _todos.value.firstOrNull { it.id == todo.id } ?: todo
        val now = Instant.now().toString()
        val moved = before.copy(doneAt = if (done) now else null, doneBy = if (done) "user" else null)
        _todos.update { list -> list.map { if (it == before) moved else it } }
        return try {
            val updated = api.patchTodo(todo.id, done = done)
            _todos.update { list -> list.map { current ->
                when {
                    current.id != updated.id -> current
                    current == moved || current == before -> updated
                    current.doneAt == moved.doneAt && current.doneBy == moved.doneBy ->
                        current.copy(doneAt = updated.doneAt, doneBy = updated.doneBy, startError = updated.startError)
                    else -> current
                }
            } }
            updated
        } catch (t: Throwable) {
            _todos.update { list -> list.map { current ->
                if (current.id == todo.id && current.doneAt == moved.doneAt && current.doneBy == moved.doneBy)
                    current.copy(doneAt = before.doneAt, doneBy = before.doneBy)
                else current
            } }
            throw t
        }
    }

    /** A swipe and its Undo can finish after the user leaves the list. Undo follows the first save in order. */
    fun setTodoDoneWithUndo(todo: Todo, done: Boolean, onError: (Throwable, Boolean) -> Unit, offerUndo: (() -> Unit) -> Unit) {
        suspend fun save(item: Todo, to: Boolean): Boolean = try {
            setTodoDone(item, to)
            true
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            onError(e, to)
            false
        }
        val write = scope.async(start = CoroutineStart.LAZY) { save(todo, done) }
        offerUndo {
            scope.launch {
                if (!write.await()) return@launch
                val current = _todos.value.firstOrNull { it.id == todo.id } ?: return@launch
                if ((current.doneAt != null) == done) save(current, !done)
            }
        }
        write.start()
    }

    /** The visit outlives Overview's composition. Only acknowledge the row the person actually opened. */
    fun openedFinishedTodo(item: OverviewUnreadItem.TodoFinished) {
        val socket = connection.currentHello.value?.takeUnless { it.hello.readOnly } ?: return
        val todo = item.todo
        if (todo.itemType == "personal") return
        // Use the pairing's scope for the list update and HTTP call. setTodoSeen rolls back on failure.
        act("seen:${todo.id}", onError = {}) {
            if (connection.currentHello.value != socket || _todos.value.singleOrNull { it.id == todo.id } != todo) return@act
            setTodoSeen(todo.id, true, after = item.sortTimeMs)
        }
    }

    /** Got it / Undo (#5707): only seen_at changes, at once; [after] keeps a slow phone's mark after the finish it saw. */
    suspend fun setTodoSeen(id: String, seen: Boolean, after: Long = 0): Todo {
        val before = _todos.value.firstOrNull { it.id == id } ?: error("no to-do $id")
        val seenAt = if (seen) Instant.ofEpochMilli(maxOf(clock.millis(), after)).toString() else null
        _todos.update { list -> list.map { if (it.id == id) it.copy(seenAt = seenAt) else it } }
        return try {
            val updated = api.setTodoSeen(id, seen)
            // The reply can arrive while a separate completion write is pending. It only confirms the seen mark.
            _todos.update { list -> list.map { if (it.id == updated.id && it.seenAt == seenAt) it.copy(seenAt = updated.seenAt) else it } }
            updated
        } catch (t: Throwable) {
            _todos.update { list -> list.map { if (it.id == id && it.seenAt == seenAt) it.copy(seenAt = before.seenAt) else it } }
            throw t
        }
    }

    /**
     * Moves a to-do's due date (#2045, the calendar): drawn there at once, then the hub's answer; a failed save puts
     * back only this to-do, unless something else has changed it since, and throws.
     */
    suspend fun setTodoDue(id: String, due: TodoDue): Todo {
        val before = _todos.value.firstOrNull { it.id == id } ?: error("no to-do $id")
        val moved = before.withDue(due)
        _todos.update { list -> list.map { if (it.id == id) moved else it } }
        return try {
            val updated = api.setTodoDue(id, due)
            _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
            updated
        } catch (t: Throwable) {
            _todos.update { list -> list.map { if (it.id == id && it == moved) before else it } }
            throw t
        }
    }

    /** Clears a to-do's due date (`PATCH /api/v1/todos/{id}` `{due_at: null}`) with optimistic update and rollback. */
    suspend fun clearTodoDue(id: String): Todo {
        val before = _todos.value.firstOrNull { it.id == id } ?: error("no to-do $id")
        val cleared = before.withoutDue()
        _todos.update { list -> list.map { if (it.id == id) cleared else it } }
        return try {
            val updated = api.clearTodoDue(id)
            _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
            updated
        } catch (t: Throwable) {
            _todos.update { list -> list.map { if (it.id == id && it == cleared) before else it } }
            throw t
        }
    }

    /** Updates a to-do's priority (`"high"`, `""` normal, or `"low"`) with optimistic update and rollback. */
    suspend fun setTodoPriority(id: String, priority: String): Todo {
        val before = _todos.value.firstOrNull { it.id == id } ?: error("no to-do $id")
        val normalized = priority.trim()
        val moved = before.copy(priority = normalized.ifEmpty { null })
        _todos.update { list -> list.map { if (it.id == id) moved else it } }
        return try {
            val updated = api.setTodoPriority(id, normalized)
            _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
            updated
        } catch (t: Throwable) {
            _todos.update { list -> list.map { if (it.id == id && it == moved) before else it } }
            throw t
        }
    }

    /** The detail page's due date, reminder and priority (#4636); the list follows the hub's answer. */
    suspend fun setTodoPlan(id: String, plan: persona.core.contracts.TodoPlan): Todo {
        val updated = api.setTodoPlan(id, plan)
        _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
        return updated
    }

    /** Replaces a to-do's prerequisite ids (`PATCH /api/v1/todos/{id}` with `after`); the list follows the hub's answer. */
    suspend fun setTodoAfter(id: String, after: List<String>): Todo {
        val cleaned = after.map(String::trim).filter(String::isNotEmpty).distinct()
        val updated = api.setTodoAfter(id, cleaned)
        _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
        return updated
    }

    suspend fun updateTodo(id: String, title: String? = null, notes: String? = null): Todo {
        val updated = api.patchTodo(id, title = title, notes = notes)
        _todos.update { list -> list.map { if (it.id == updated.id) updated else it } }
        return updated
    }

    suspend fun deleteTodo(id: String) {
        api.deleteTodo(id)
        _todos.update { list -> list.filterNot { it.id == id } }
        dropStaleRoutes()
    }

    /** Routes to to-dos no longer listed (deleted here or on another device) go: their chip is hidden already. */
    private fun dropStaleRoutes() {
        val ids = _todos.value.mapTo(HashSet()) { it.id }
        routes.update { r -> r.filterValues { it in ids }.takeIf { it.size != r.size } ?: r }
    }

    /** A hub's router answers 404 for a route it doesn't have (isLegacySpacesRoute): one from before decisions shows none. */
    override suspend fun decisions(todoId: String): List<persona.core.contracts.TodoDecision>? = try {
        api.todoDecisions(todoId)
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        if (isLegacySpacesRoute(e)) null else throw e
    }

    override suspend fun addDecision(todoId: String, question: String, choice: String, reason: String, supersedesId: String) =
        api.addTodoDecision(todoId, question, choice, reason, supersedesId)

    override suspend fun todoRepositories(todo: Todo): TaskRepositorySet? =
        withContext(RequestManager(todo.manager.orEmpty())) { api.todoRepositories(todo.id) }

    override suspend fun assistantRepositories(todo: Todo): RepositoryCatalog? =
        withContext(RequestManager(todo.manager.orEmpty())) { api.assistantRepositories() }

    override suspend fun setTodoRepositories(
        todo: Todo,
        expectedRevision: Long,
        expectedCatalogRevision: Long,
        repositories: List<TaskRepositoryInput>,
    ): TaskRepositorySet = withContext(RequestManager(todo.manager.orEmpty())) {
        api.setTodoRepositories(todo.id, expectedRevision, expectedCatalogRevision, repositories)
    }.also { reloadTodos() }

    override suspend fun setTodoRepositoryLinks(
        todo: Todo,
        repoId: String,
        expectedRevision: Long,
        links: List<RepositoryLinkInput>,
    ): TaskRepositorySet = withContext(RequestManager(todo.manager.orEmpty())) {
        api.setTodoRepositoryLinks(todo.id, repoId, expectedRevision, links)
    }.also { reloadTodos() }

    override suspend fun submitDecisionBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse {
        if (items.isEmpty()) return TodoDecisionBatchResponse()
        val managerById = _todos.value.associate { it.id to it.manager }
        val grouped = LinkedHashMap<String?, MutableList<TodoDecisionBatchItem>>()
        for (item in items) {
            grouped.getOrPut(managerById[item.todoId]) { mutableListOf() }.add(item)
        }
        val byTodoId = HashMap<String, TodoDecisionBatchResult>(items.size)
        var totalSucceeded = 0
        var totalFailed = 0
        for ((manager, groupItems) in grouped) {
            val response = withManager(manager) { api.submitTodoDecisionsBatch(groupItems) }
            for (result in response.results) {
                byTodoId[result.todoId] = result
            }
            totalSucceeded += response.succeeded
            totalFailed += response.failed
        }
        val orderedResults = items.mapNotNull { byTodoId[it.todoId] }
        if (totalSucceeded > 0) reloadTodos()
        return TodoDecisionBatchResponse(
            results = orderedResults,
            succeeded = totalSucceeded,
            failed = totalFailed,
        )
    }

    override suspend fun resendBlockedDecision(
        todoId: String,
        askedAt: String,
        chosen: String,
        manager: String?,
        askId: String?,
    ): TaskAnswerDelivery {
        val current = _todos.value.firstOrNull { it.id == todoId }
        val resolvedManager = manager ?: current?.manager
        val effectiveAskId = askId?.trim()?.takeIf(String::isNotEmpty) ?: current?.blockedDecisionAskId()
        val useAskRoute = effectiveAskId != null &&
            (effectiveAskId.startsWith("step:") || current?.ask == null || api.features?.value?.contains("todo_asks") == true)
        val opId = java.util.UUID.randomUUID().toString()
        val outcome = try {
            withManager(resolvedManager) {
                if (useAskRoute) {
                    try {
                        val res = api.answerAsk(
                            todoId = todoId,
                            askId = effectiveAskId,
                            answer = persona.core.contracts.generated.TodoAskAnswer(option = chosen),
                            operationId = opId,
                        )
                        TaskAnswerOutcome(TaskAnswerDelivery.fromWire(res.delivered), res.deliveryRef)
                    } catch (err: Throwable) {
                        if (err is CancellationException || !isAskRouteMissing(err) || effectiveAskId.startsWith("step:")) {
                            throw err
                        }
                        api.answerTaskWithOutcome(todoId, askedAt, persona.core.contracts.api.AskAnswer.Option(chosen))
                    }
                } else {
                    api.answerTaskWithOutcome(todoId, askedAt, persona.core.contracts.api.AskAnswer.Option(chosen))
                }
            }
        } catch (err: Throwable) {
            if (isRecordedDeliveryRefusal(err)) {
                recordRefusalOutcome(todoId, askedAt, opId, chosen, err)
                reloadTodos()
            }
            throw err
        }
        val delivery = recordDeliveryOutcome(todoId, askedAt, opId, chosen, outcome)
        val settled = delivery != TaskAnswerDelivery.Pending && delivery != TaskAnswerDelivery.RecordedRefused
        synchronized(todosLock) {
            val isStepAsk = effectiveAskId?.startsWith("step:") == true
            if (settled) {
                if (effectiveAskId != null) {
                    settledAskIds += todoId to effectiveAskId
                }
                if (!isStepAsk && askedAt.isNotBlank()) {
                    acceptedAsks += todoId to askedAt
                    settledBlockedAsks += todoId to askedAt
                }
                _todos.update { rows ->
                    rows.map { row ->
                        if (row.id != todoId) row
                        else {
                            val rowAsk = row.ask
                            val clearTopAsk = !isStepAsk && (
                                (askedAt.isNotBlank() && rowAsk?.askedAt?.trim() == askedAt.trim()) ||
                                    (rowAsk?.isBlockedDelivery == true && (askedAt.isBlank() || rowAsk.askedAt.trim() == askedAt.trim()))
                            )
                            row.withoutSettledAsk(
                                askedAt = askedAt,
                                askId = effectiveAskId,
                                clearTopAsk = clearTopAsk,
                                clearBlockedAsks = effectiveAskId == null,
                            )
                        }
                    }
                }
            }
        }
        reloadTodos()
        return delivery
    }

    override suspend fun declineBlockedDecision(
        todoId: String,
        askId: String,
        manager: String?,
    ): persona.core.contracts.generated.TodoAskAnswered {
        val current = _todos.value.firstOrNull { it.id == todoId }
        val resolvedManager = manager ?: current?.manager
        val askedAt = current?.blockedDecisionRound().orEmpty()
        val reply = withManager(resolvedManager) {
            api.answerAsk(
                todoId = todoId,
                askId = askId,
                answer = persona.core.contracts.generated.TodoAskAnswer(
                    outcome = persona.core.contracts.generated.TodoAskAnswerOutcome.DECLINE,
                ),
                operationId = java.util.UUID.randomUUID().toString(),
            )
        }
        synchronized(todosLock) {
            val trimmedAskId = askId.trim()
            val isStepAsk = trimmedAskId.startsWith("step:")
            if (trimmedAskId.isNotEmpty()) {
                settledAskIds += todoId to trimmedAskId
            }
            if (!isStepAsk && askedAt.isNotBlank()) {
                acceptedAsks += todoId to askedAt
                settledBlockedAsks += todoId to askedAt
            }
            _todos.update { rows ->
                rows.map { row ->
                    if (row.id != todoId) row
                    else {
                        row.withoutSettledAsk(
                            askedAt = askedAt,
                            askId = askId,
                            clearTopAsk = !isStepAsk && row.ask?.isBlockedDelivery == true,
                            clearBlockedAsks = true,
                        )
                    }
                }
            }
        }
        reloadTodos()
        return reply
    }

    override suspend fun decisionGroups(): TodoDecisionGroupsResponse? = try {
        api.todoDecisionGroups()
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        if (isLegacySpacesRoute(e)) null else throw e
    }

    override fun refreshTodos() {
        reloadTodos()
    }

    suspend fun linkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        api.linkTodoAgent(todoId, machineId, sessionId)
        reloadTodos()
    }

    suspend fun unlinkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        api.unlinkTodoAgent(todoId, machineId, sessionId)
        reloadTodos()
    }

    /**
     * A read of the to-dos has answered: until then a missing to-do is still on its way, not gone (#5110).
     * A hub switch builds a new [TasksStore] (`AppServices`), so this starts false again with that hub.
     */
    val todosReady = MutableStateFlow(false)

    /** Write high-water mark of the last complete list answer; 0 from an older hub. */
    private val _todoWriteSeq = MutableStateFlow(0L)
    val todoWriteSeq: StateFlow<Long> = _todoWriteSeq.asStateFlow()
    private val _todoRefreshing = MutableStateFlow(false)
    val todoRefreshing: StateFlow<Boolean> = _todoRefreshing.asStateFlow()
    private val _todoLegacyConfirmed = MutableStateFlow<Set<String>>(emptySet())
    val todoLegacyConfirmed: StateFlow<Set<String>> = _todoLegacyConfirmed.asStateFlow()
    private val _todoLegacyVersion = MutableStateFlow(0)
    val todoLegacyVersion: StateFlow<Int> = _todoLegacyVersion.asStateFlow()
    private val todoReadVersion = MutableStateFlow(0L)
    private val todoReadGeneration = AtomicLong(0)
    private val missingFirstSeen = ConcurrentHashMap<String, Long>()
    private val missingEnsureJobs = ConcurrentHashMap.newKeySet<String>()

    /** A read of the to-dos has answered: until then nothing tells whether the hub knows projects. */
    @Volatile private var todosLoaded = false
    /** The hub answered "Attach to to-do" with its router's 404: it has no such route (iOS TodosLogic.isLegacySpacesRoute). */
    @Volatile private var legacySpaces = false

    /**
     * Whether this hub knows projects on todos (#1616): an older one leaves `spaces` out altogether (iOS supportsSpaces).
     * False until the first read answers, and for good once the hub has no route for it.
     */
    val spacesSupported: Boolean
        get() = todosLoaded && !legacySpaces && _todos.value.let { list -> list.isEmpty() || list.any { it.spaces != null } }

    /**
     * "Attach to to-do" / "Remove from to-do" a whole project. A project is on one todo at a time: linking it takes it, and the agents it
     * brought, off any other first. The change shows at once; the hub then supplies the agents it attached.
     */
    suspend fun setTodoSpace(todoId: String, machineId: String, space: String, linked: Boolean) {
        val before = _todos.value
        val via = "$machineId/$space"
        _todos.update { list ->
            list.map { todo ->
                if (!linked && todo.id != todoId) return@map todo
                val others = todo.spaces?.filterNot { it.machineId == machineId && it.space == space }
                val spaces = if (linked && todo.id == todoId) others.orEmpty() + TodoSpace(machineId, space) else others
                val agents = if (!linked || todo.id != todoId) todo.agents.filterNot { it.source == "space" && it.via == via } else todo.agents
                todo.copy(spaces = spaces, agents = agents)
            }
        }
        try {
            if (linked) api.linkTodoSpace(todoId, machineId, space) else api.unlinkTodoSpace(todoId, machineId, space)
        } catch (t: Throwable) {
            _todos.value = before
            if (isLegacySpacesRoute(t)) legacySpaces = true
            throw t
        } finally {
            reloadTodos()
        }
    }

    /** Chat composition ownership: an active conversation keeps its complete loaded feed and card snapshots. */
    fun retainConversation(conversation: String) {
        if (conversation.isBlank()) return
        synchronized(feedLock) { activeConversations[conversation] = (activeConversations[conversation] ?: 0) + 1 }
        cards.retainConversation(conversation)
    }

    fun releaseConversation(conversation: String) {
        if (conversation.isBlank()) return
        synchronized(feedLock) {
            val count = activeConversations[conversation] ?: 0
            if (count <= 1) activeConversations.remove(conversation) else activeConversations[conversation] = count - 1
        }
        cards.releaseConversation(conversation)
    }

    /**
     * Pulls [conversation]'s feed: the items after the last one held (all of them with [whole] or before its first read; from the
     * oldest unsent message card on while it holds one, whose `filed_at` the hub works out on each read and sends no event for,
     * #5693 - not from the start, as the hub pages oldest first), and every time the full set of its cards, answers and registered blocks.
     */
    fun load(conversation: String, whole: Boolean = false) {
        scope.launch {
            val held = _feeds.value[conversation].orEmpty()
            val unsent = held.indexOfFirst { it.kind == "message" && it.sent == null && it.dismissedAt == null }
            val needsFullRead = synchronized(feedLock) { conversation in fullFeedReads } || cards.needsFullSnapshot(conversation)
            val since = when {
                whole || conversation !in loaded.value || needsFullRead -> null
                unsent >= 0 -> held.take(unsent).lastOrNull { it.at != held[unsent].at }?.at // reads are after `since`: skip ties
                else -> held.lastOrNull()?.at
            }
            val versions = synchronized(feedLock) { feedVersions.toMap() }
            runCatching { readFeedPages(conversation, since) }.onSuccess { res ->
                if (res.plans.isNotEmpty()) putPlans(res.plans)
                res.taskCards?.takeIf { it.isNotEmpty() }?.let { cards ->
                    _taskCards.update { held ->
                        val merged = held[conversation].orEmpty().associateBy { it.id }.toMutableMap()
                        cards.forEach { card ->
                            val old = merged[card.id]
                            val previousAt = AssistantLines.time(old?.updatedAt)
                            val updatedAt = AssistantLines.time(card.updatedAt)
                            if (old == null || previousAt == null || (updatedAt != null && !updatedAt.isBefore(previousAt)))
                                merged[card.id] = card
                        }
                        held + (conversation to merged.values.toList())
                    }
                }
                cards.snapshot(conversation, res.views, res.viewActions, res.viewBlocks)
                res.tray?.let { keepTray(conversation, it) }
                synchronized(feedLock) { fullFeedReads.remove(conversation) }
                cards.clearFullSnapshotNeeded(conversation)
                received(res.items, conversation, versions)
                loaded.update { it + conversation }
            }.onFailure { error ->
                if (error is CancellationException) throw error
                // Do not advance the next read past a partial range, including rows with tied creation times.
                loaded.update { it - conversation }
            }
        }
    }

    private suspend fun readFeedPages(conversation: String, since: String?): FeedResponse {
        val reader = api.feedPages(conversation)
        val seen = HashSet<String>()
        var cursor: String? = null
        var result = FeedResponse()
        repeat(maximumFeedPages) {
            val page = reader.read(since, cursor)
            val heldCards = result.taskCards
            val pageCards = page.taskCards
            val heldTray = result.tray
            val pageTray = page.tray
            result = page.copy(
                items = result.items + page.items,
                plans = result.plans + page.plans,
                views = result.views + page.views,
                viewActions = result.viewActions + page.viewActions,
                viewBlocks = if (page.viewBlocks.isEmpty()) result.viewBlocks else (result.viewBlocks + page.viewBlocks).distinct(),
                taskCards = when {
                    heldCards == null -> pageCards
                    pageCards == null -> heldCards
                    else -> heldCards + pageCards
                },
                tray = when {
                    pageTray == null -> heldTray
                    heldTray == null -> pageTray
                    newerTray(heldTray, pageTray) -> pageTray
                    else -> heldTray
                },
            )
            val next = page.nextCursor
            if (next.isNullOrEmpty()) return result // Missing: an older hub; empty: explicit EOF, even on a full page.
            check(seen.add(next)) { "Repeated feed cursor" }
            cursor = next
        }
        error("Feed page limit exceeded")
    }

    private fun keepTray(conversation: String, tray: ConversationTray) {
        if (conversation.isBlank() || tray.epoch.raw.isBlank() || tray.rev < 0) return
        _trays.update { held ->
            val current = held[conversation]
            if (!newerTray(current, tray)) held else held + (conversation to tray)
        }
    }

    @Volatile private var main: String? = null
    /** The main assistant conversation's id once read: its dock also shows the agents no task stands for (#1113). */
    val mainConversation = MutableStateFlow<String?>(null)

    /**
     * The "Today" card, for the main conversation only (as iOS). A conversation that isn't the one held asks the hub again:
     * "New main chat", a move to another machine or another device replaces the main (#4690).
     */
    fun loadTodayIfMain(conversation: String) {
        scope.launch {
            val id = main.takeIf { it == conversation }
                ?: try { api.mainConversation() } catch (e: CancellationException) { throw e } catch (_: Exception) { null }
                    ?.also { main = it; mainConversation.value = it }
            if (id == conversation) loadToday(conversation)
        }
    }

    /** What [conversation]'s dock shows after its tasks (iOS `DockAgent.shown`); see [dockAgents]. */
    fun agentsOf(conversation: String, sessions: List<Session>): List<Session> =
        dockAgents(conversation, mainConversation.value, sessions, _todos.value, "sessions_hierarchy" in features?.value.orEmpty())

    /**
     * The hub counts the day in the assistant's time zone, which need not be the phone's (#5194): the card is asked
     * again on the phone's new day, and on an open [todayRecheck] after the last ask unless the card's day is already
     * past the phone's (that hub cannot move on before the phone does).
     */
    fun loadToday(conversation: String) {
        val now = clock.instant()
        val today = LocalDate.now(clock)
        synchronized(todayLock) {
            todayAsked[conversation]?.let { (at, day) ->
                // at.atZone(...).toLocalDate(), not LocalDate.ofInstant: that one is Java 9, on Android only from API 34, and this
                // module is plain JVM (no lint, no desugaring), so it built fine and threw NoSuchMethodError on API 30-33 (#5227).
                if (at.atZone(clock.zone).toLocalDate() == today &&
                    (day == null || day > today || now < at + todayRecheck)) return
            }
            todayAsked[conversation] = now to null
        }
        scope.launch {
            try {
                val card = api.today(conversation)
                val parsedDay = card.ref?.let { runCatching { LocalDate.parse(it) }.getOrNull() } ?: today
                synchronized(todayLock) {
                    if (todayAsked[conversation]?.first == now) todayAsked[conversation] = now to parsedDay
                }
                received(listOf(card))
            } catch (cancelled: CancellationException) {
                synchronized(todayLock) {
                    if (todayAsked[conversation] == (now to null)) todayAsked.remove(conversation)
                }
                throw cancelled
            } catch (_: Exception) {
                synchronized(todayLock) {
                    if (todayAsked[conversation] == (now to null)) todayAsked.remove(conversation)
                }
            }
        }
    }

    private fun feedTextChars(item: FeedItem): Long =
        64L + (item.ref?.length ?: 0) + (item.body?.toString()?.length ?: 0)

    private fun received(items: List<FeedItem>, conversation: String? = null, readVersions: Map<String, Long>? = null) = synchronized(feedLock) {
        // A response captured before a write or live update cannot resurrect a dismissed draft or undo an Undo.
        val current = items.filter { readVersions == null || readVersions[it.id] == feedVersions[it.id] }
        // A live card's creation item carries the card as it was then: drawn even if its assistant_view was missed.
        current.filter { it.kind == "view" }.forEach { item ->
            ((item.body as? JsonObject)?.get("view"))?.let { cards.view(item.conversation, it) }
        }
        current.forEach { item ->
            val old = _feeds.value[item.conversation].orEmpty().firstOrNull { it.id == item.id }
            if (old != item) {
                val previousVersion = feedVersions[item.id]
                feedVersions.remove(item.id)
                feedVersions[item.id] = (previousVersion ?: 0L) + 1L
                while (feedVersions.size > maxFeedVersions) {
                    val iterator = feedVersions.entries.iterator()
                    if (!iterator.hasNext()) break
                    iterator.next().also { iterator.remove() }
                }
            }
        }
        var next = _feeds.value
        if (conversation != null && conversation !in next) next = next + (conversation to emptyList())
        for ((c, batch) in current.groupBy { it.conversation }) {
            val previous = next[c].orEmpty()
            val previousById = previous.associateBy(FeedItem::id)
            val merged = AssistantLines.merge(previous, batch)
            var chars = feedChars[c] ?: previous.sumOf(::feedTextChars)
            for (item in batch) {
                previousById[item.id]?.let { chars -= feedTextChars(it) }
                chars += feedTextChars(item)
            }
            var start = 0
            val active = (activeConversations[c] ?: 0) > 0
            // An open chat may scroll back through every loaded card. Only inactive conversations are capped; a later
            // reopen sees fullFeedReads and performs a full read instead of an incremental one at the retained tail.
            if (!active) {
                while (start < merged.size - 1 && (merged.size - start > maxFeedItemsPerConversation || chars > maxFeedTextChars)) {
                    chars -= feedTextChars(merged[start])
                    start++
                }
                if (start > 0) fullFeedReads.add(c)
            }
            val kept = if (start == 0) merged else merged.drop(start)
            feedChars[c] = chars.coerceAtLeast(0L)
            next = next + (c to kept)
        }
        _feeds.value = next
        if (current.any { it.kind == "task" || it.kind == "receipt" }) reloadTodos()
    }

    fun tasksOf(conversation: String): List<Todo> = _todos.value.filter { it.origin == conversation }

    /** The task's agents among [sessions], and its state. */
    fun agentsOf(todo: Todo, sessions: List<Session>): List<Session> =
        agentsOf(todo, sessions.associateBy { it.key })

    fun agentsOf(todo: Todo, sessionsByKey: Map<SessionKey, Session>): List<Session> {
        val exactMap = agentSessions.value
        return todo.activeAgents.filter { it.dismissedAt == null && it.machineId.isNotBlank() && it.sessionId.isNotBlank() }.map { a ->
            val listed = sessionsByKey[a.key]
            val exact = exactMap[a.key]
            when {
                listed != null && exact != null -> if ((exact.rev ?: 0L) > (listed.rev ?: 0L)) exact else listed
                listed != null -> listed
                exact != null -> exact
                else -> Session(
                    machineId = a.machineId, sessionId = a.sessionId, title = a.title.orEmpty(), cwd = a.cwd.orEmpty(),
                    agent = a.agent, state = "offline", status = "offline", startError = a.startError,
                )
            }
        }
    }

    /** Resolves currently loaded [Session] snapshots keyed by [SessionKey] (merging [sessions] with [agentSessions]
     *  by higher rev, without synthesizing offline placeholders for unloaded sessions). */
    fun loadedSessionsByKey(sessions: List<Session>): Map<SessionKey, Session> {
        val exactMap = agentSessions.value
        val merged = LinkedHashMap<SessionKey, Session>(sessions.size + exactMap.size)
        for (session in sessions) {
            merged[session.key] = session
        }
        for ((key, exact) in exactMap) {
            val listed = merged[key]
            if (listed == null || (exact.rev ?: 0L) > (listed.rev ?: 0L)) {
                merged[key] = exact
            }
        }
        return merged
    }

    fun stateOf(todo: Todo, sessions: List<Session>, pending: List<Interaction> = emptyList()): TaskState =
        stateOfAgents(todo, agentsOf(todo, sessions), pending)

    fun stateOfAgents(todo: Todo, agents: List<Session>, pending: List<Interaction> = emptyList()): TaskState {
        val signals = agentSignals(agents, pending)
        return TaskState.of(
            todo = todo,
            agents = signals.states,
            interrupted = signals.interrupted,
            waiting = signals.waiting,
            supervisorWork = signals.supervisorWork,
            nowMs = clock.millis(),
            sessions = agents,
        )
    }

    /** Whether [todo] currently has an active, unsuperseded interrupted agent, even when a pending owner decision
     *  or agent question puts [stateOf] in [TaskState.NeedsYou]. */
    fun isInterrupted(todo: Todo, sessions: List<Session>, pending: List<Interaction> = emptyList()): Boolean =
        isInterruptedAgents(todo, agentsOf(todo, sessions), pending)

    fun isInterruptedAgents(todo: Todo, agents: List<Session>, pending: List<Interaction> = emptyList()): Boolean {
        val signals = agentSignals(agents, pending)
        return TaskState.isInterrupted(todo, signals.states, signals.interrupted, signals.waiting, supervisorWork = signals.supervisorWork)
    }

    private data class AgentSignals(
        val states: List<AgentState>,
        val supervisorWork: Boolean,
        val waiting: Boolean,
        val interrupted: Boolean,
    )

    private fun agentSignals(agents: List<Session>, pending: List<Interaction>): AgentSignals {
        val pendingCards = indexPendingCards(pending)
        val states = agents.map { todoAgentState(it.key, it, pendingCards) }
        val supervisorWork = pendingCards.isNotEmpty() && agents.any { cardOwner(it.key, pendingCards) == CardOwner.Supervisor }
        val waiting = agents.size > 1 && agents.any { it.waitsWithoutBackground() && Interruption.of(it)?.invalid != true }
        val interrupted = agents.any { it.interrupted && (agents.size == 1 || Interruption.of(it)?.invalid == true || !it.waitsWithoutBackground()) }
        return AgentSignals(states, supervisorWork, waiting, interrupted)
    }

    /** The agent to open first: the one waiting for the user, then one cut off (#1516), then working, then the latest. */
    fun lead(todo: Todo, sessions: List<Session>, pending: List<Interaction> = emptyList()): Session? =
        leadOfAgents(agentsOf(todo, sessions), pending)

    fun leadOfAgents(agents: List<Session>, pending: List<Interaction> = emptyList()): Session? {
        val pendingCards = indexPendingCards(pending)
        return agents.minWithOrNull(compareBy<Session>(
            { todoAgentState(it.key, it, pendingCards) != AgentState.NeedsYou },
            { !it.interrupted },
            { todoAgentState(it.key, it, pendingCards).priority },
        ).thenByDescending { it.updatedAt.orEmpty() })
    }

    /** True when the connected hub supports plan permission preview and partial start. */
    val supportsPlanPermissionPreview: Boolean
        get() = persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE in features?.value.orEmpty()

    /** Previews resolved per-task execution permissions before starting [plan] or resuming deferred tasks. */
    suspend fun previewPlanPermissions(
        plan: TaskPlan,
        edits: List<PlanTask>? = null,
        manager: String? = null,
    ): persona.core.contracts.generated.PlanPermissionReview =
        withContext(planOwner(plan, manager)) { api.previewPlanPermissions(plan.id, edits) }

    /** [edits] is "Edit": the plan's tasks as the user changed them, by index (null: as planned). */
    fun startPlan(plan: TaskPlan, remember: Boolean, onError: (Throwable) -> Unit, edits: List<PlanTask>? = null, manager: String? = null) = act(plan.id, onError) {
        val p = withContext(planOwner(plan, manager)) { if (edits == null) api.startPlan(plan.id, remember) else api.startPlan(plan.id, remember, edits) }
        putPlans(mapOf(p.id to p)); reloadTodos()
    }

    /** Starts [plan] (or resumes deferred tasks) with a reviewed permission snapshot from [previewPlanPermissions]. */
    fun startPlanWithPermissions(
        plan: TaskPlan,
        remember: Boolean,
        onError: (Throwable) -> Unit,
        edits: List<PlanTask>? = null,
        permissions: List<persona.core.contracts.generated.TaskPermissionPreview> = emptyList(),
        startReadyOnly: Boolean = false,
        confirmUnverified: List<Int> = emptyList(),
        manager: String? = null,
    ) = act(plan.id, onError) {
        val p = withContext(planOwner(plan, manager)) {
            if (supportsPlanPermissionPreview && permissions.isNotEmpty()) {
                api.startPlanWithPermissions(plan.id, remember, edits, permissions, startReadyOnly, confirmUnverified)
            } else if (edits == null) {
                api.startPlan(plan.id, remember)
            } else {
                api.startPlan(plan.id, remember, edits)
            }
        }
        putPlans(mapOf(p.id to p)); reloadTodos()
    }

    fun dismissPlan(plan: TaskPlan, onError: (Throwable) -> Unit, manager: String? = null) = act(plan.id, onError) {
        val p = withContext(planOwner(plan, manager)) { api.dismissPlan(plan.id) }; _plans.update { it + (p.id to p) }
    }

    /**
     * A plan's routes (`task-plans/<id>/...`) name no conversation, so the hub would take them to the default manager: they
     * name the manager of the plan's conversation (the one a page listed it under), whichever assistant is current, as
     * every other request about another assistant's thing does (docs/assistant/managers.md "Clients"). The conversation's own
     * session row says it ([manager]; it survives a restart, a list's registry doesn't), else the manager a page listed it under.
     * None for the default's.
     */
    private fun planOwner(plan: TaskPlan, manager: String?): kotlin.coroutines.CoroutineContext =
        (manager ?: AssistantManagerChoice.itemHeader(listOf("assistant", "conversations", plan.conversation)))?.let(::RequestManager)
            ?: kotlin.coroutines.EmptyCoroutineContext

    /**
     * "Retry" on a task whose agent did not start (#1396): the hub starts the same task again in the same todo, which it
     * answers reopened - put in at once, so its card shows it starting where it was. Taps while one is on its way do
     * nothing ([busy] under [retryKey]); the hub starts one agent however many arrive. On a task the model service cut
     * off (#1516) it is "Continue": the hub tells its agent to go on, once.
     */
    fun retryTask(todo: Todo, onError: (Throwable) -> Unit) = act(retryKey(todo.id), onError) {
        val t = try {
            withManager(todo.manager) { api.retryTask(todo.id) }
        } catch (error: Throwable) {
            if (isExecutionPermissionChanged(error)) reloadTodos()
            throw error
        }
        _todos.update { list -> list.map { if (it.id == t.id) t else it } }
        reloadTodos()
    }

    /** Hot-swaps the active role of a running role-orchestration pipeline and reloads todos. */
    fun hotSwapRolePipeline(todo: Todo, role: String, reason: String? = null, onError: (Throwable) -> Unit) =
        act("pipeline-swap:${todo.id}", onError) {
            withManager(todo.manager) { api.hotSwapRolePipeline(todo.id, todo.manager, role, reason) }
            reloadTodos()
        }

    /** The current plan/feature-backed launcher suggestion, including a taken-over to-do without `plan_id`. */
    fun launcherForRetry(todo: Todo): String? =
        persona.core.domain.tasks.retryLauncher(planTaskOf(todo, plans.value), features?.value.orEmpty())

    /** Plain and launcher Retry share one busy key and the same returned-to-do reconciliation. */
    fun retryTaskOnLauncher(todo: Todo, launcher: String, onError: (Throwable) -> Unit) {
        if (TASK_RETRY_LAUNCHER_FEATURE !in features?.value.orEmpty()) {
            onError(LauncherRetryUnsupportedException())
            return
        }
        act(retryKey(todo.id), onError) {
            val t = try {
                withManager(todo.manager) { api.retryTaskOnLauncher(todo.id, launcher) }
            } catch (error: Throwable) {
                if (isExecutionPermissionChanged(error)) reloadTodos()
                throw error
            }
            _todos.update { list -> list.map { if (it.id == t.id) t else it } }
            reloadTodos()
        }
    }

    /**
     * Answer the failed start's question once under Retry's busy key. Success updates the returned to-do immediately;
     * a refusal propagates unchanged and leaves the question and the task recoverable. False means one is already running.
     */
    suspend fun answerTaskStart(todo: Todo, choice: String): Boolean {
        val key = retryKey(todo.id)
        if (key in busy.value) return false
        busy.update { it + key }
        try {
            val t = withManager(todo.manager) { api.answerTaskStart(todo.id, choice) }
            _todos.update { list -> list.map { if (it.id == t.id) t else it } }
            reloadTodos()
            return true
        } finally { busy.update { it - key } }
    }

    /**
     * Request an immediate check for [todo]'s displayed parked watch round (`POST /api/v1/todos/{id}/watch/check`).
     * Returns false if another watch control request for the same to-do is already in flight or [parkAt] is blank.
     */
    suspend fun checkTaskWatch(todo: Todo, parkAt: String): Boolean =
        controlTaskWatch(todo, parkAt, stop = false)

    /**
     * Stop periodic checks for [todo]'s displayed parked watch round (`POST /api/v1/todos/{id}/watch/stop`).
     * Marks that watch round stopped locally once accepted and refreshes the to-do list.
     * Returns false if another watch control request for the same to-do is already in flight or [parkAt] is blank.
     */
    suspend fun stopTaskWatch(todo: Todo, parkAt: String): Boolean =
        controlTaskWatch(todo, parkAt, stop = true)

    private suspend fun controlTaskWatch(todo: Todo, parkAt: String, stop: Boolean): Boolean {
        val cleanParkAt = parkAt.trim()
        if (cleanParkAt.isEmpty()) return false
        val key = watchControlKey(todo.id)
        var acquired = false
        busy.update { current ->
            if (key in current) current
            else {
                acquired = true
                current + key
            }
        }
        if (!acquired) return false
        try {
            withManager(todo.manager) {
                if (stop) api.stopTaskWatch(todo.id, cleanParkAt)
                else api.checkTaskWatch(todo.id, cleanParkAt)
            }
            if (stop) {
                synchronized(todosLock) {
                    val markStopped: (Todo) -> Todo = { row ->
                        val wait = row.wait
                        val watch = wait?.watch
                        if (row.id == todo.id && wait != null && watch != null && watch.parkAt == cleanParkAt) {
                            row.copy(wait = wait.copy(watch = watch.copy(stopped = true)))
                        } else row
                    }
                    _todos.update { it.map(markStopped) }
                    answered = answered?.map(markStopped)
                }
            }
            reloadTodos()
            return true
        } finally {
            busy.update { it - key }
        }
    }

    /** Removes a task that does not run (one whose agent never started): its todo goes, and any route to it. */
    fun removeTask(todo: Todo, onError: (Throwable) -> Unit) = act("remove:${todo.id}", onError) {
        api.removeTask(todo.id)
        _todos.update { list -> list.filterNot { it.id == todo.id } }
        routes.update { r -> r.filterValues { it != todo.id } }
        reloadTodos()
    }

    fun acceptTask(todo: Todo, onError: (Throwable) -> Unit, onChanged: () -> Unit) {
        acceptTaskWithDelivery(todo, onError, onChanged) { _ -> }
    }

    /**
     * Accepts the owner's displayed round and reports its delivery state
     * (`Delivered`, `Pending` on `200`/`202 delivered: "pending"`, or `RecordedForSupervisor` on `200 delivered: "none"`).
     *
     * For a decision ask with a recommendation on hubs advertising `todo_asks`, routes through
     * `POST /api/v1/todos/{id}/asks/todo:decision@{askedAt}/answer` with `X-Persona-Op-Id` so `todo_send_state`
     * settles `delivered: "pending"` live while the task stays open; falls back to `POST /api/v1/todos/{id}/accept`
     * on 404/405 or non-decision / older-hub asks.
     */
    fun acceptTaskWithDelivery(
        todo: Todo,
        onError: (Throwable) -> Unit,
        onChanged: () -> Unit,
        onDone: (TaskAnswerDelivery) -> Unit,
    ) {
        val ask = todo.ask ?: return
        if (ask.askedAt.isBlank()) return
        val chosenOption = ask.blockedChoice ?: ask.recommend?.trim()?.takeIf(String::isNotEmpty)
        val useAskRoute = ask.outcome == "decide" &&
            chosenOption != null &&
            api.features?.value?.contains("todo_asks") == true
        val opId = java.util.UUID.randomUUID().toString()
        act("accept:${todo.id}", onError) {
            if (_todos.value.firstOrNull { it.id == todo.id }?.ask != ask) { onChanged(); return@act }
            var usedAskRoute = false
            val outcome = try {
                withManager(todo.manager) {
                    if (useAskRoute) {
                        try {
                            usedAskRoute = true
                            val res = api.answerAsk(
                                todoId = todo.id,
                                askId = "todo:decision@${ask.askedAt}",
                                answer = persona.core.contracts.generated.TodoAskAnswer(option = chosenOption),
                                operationId = opId,
                            )
                            TaskAnswerOutcome(TaskAnswerDelivery.fromWire(res.delivered), res.deliveryRef)
                        } catch (err: Throwable) {
                            if (err is CancellationException || !isAskRouteMissing(err)) {
                                throw err
                            }
                            usedAskRoute = false
                            api.acceptTaskWithDelivery(todo.id, ask.askedAt)
                        }
                    } else {
                        api.acceptTaskWithDelivery(todo.id, ask.askedAt)
                    }
                }
            } catch (error: Throwable) {
                val coded = hubCodedFailure(error)
                if (coded?.status == 422 && coded.code == "todo_accept_delivery_changed") {
                    _awaitingAcceptanceRecheck.update { it + (todo.id to todo.supervision?.updatedAt) }
                    reloadTodos()
                    return@act
                }
                if (isRecordedDeliveryRefusal(error)) {
                    recordRefusalOutcome(todo.id, ask.askedAt, if (usedAskRoute) opId else "", chosenOption, error)
                    reloadTodos()
                }
                throw error
            }
            _awaitingAcceptanceRecheck.update { it - todo.id }
            val delivery = recordDeliveryOutcome(
                todoId = todo.id,
                round = ask.askedAt,
                operationId = if (usedAskRoute) opId else "",
                chosen = chosenOption,
                outcome = outcome,
            )
            onDone(delivery)
            synchronized(todosLock) {
                if (delivery != TaskAnswerDelivery.Pending && delivery != TaskAnswerDelivery.RecordedRefused) {
                    acceptedAsks += todo.id to ask.askedAt
                    _todos.update { rows ->
                        rows.map { if (it.id == todo.id && it.ask == ask) it.withoutSettledAsk(ask.askedAt) else it }
                    }
                }
            }
            reloadTodos()
        }
    }

    /**
     * Accepts the displayed plain verification rounds in the main conversation (`POST /api/v1/todos/accept-verifications`, #21863).
     * Atomically claims the conversation's batch key in [busy] to prevent double submission, clears accepted asks
     * locally for immediate convergence, and refreshes to-dos from the hub on completion. Returns null when already
     * busy or given an empty batch.
     */
    suspend fun acceptVerifications(
        conversation: String,
        items: List<persona.core.contracts.api.AcceptVerificationItem>,
        manager: String? = null,
    ): AcceptVerificationsFeedback? {
        val trimmedConversation = conversation.trim()
        val bounded = items.take(ACCEPT_ALL_VERIFICATIONS_MAX)
        if (trimmedConversation.isEmpty() || bounded.isEmpty()) return null
        val key = acceptVerificationsKey(trimmedConversation)
        var acquired = false
        busy.update { current ->
            if (key in current) current else {
                acquired = true
                current + key
            }
        }
        if (!acquired) return null
        return try {
            val reply = withManager(manager) {
                api.acceptVerifications(trimmedConversation, bounded)
            }
            val acceptedIds = reply.results
                .filter {
                    it.result == persona.core.contracts.api.AcceptVerificationResult.RESULT_ACCEPTED ||
                        it.result == persona.core.contracts.api.AcceptVerificationResult.RESULT_HANDLED
                }
                .mapTo(HashSet()) { it.todoId }
            if (acceptedIds.isNotEmpty()) {
                val sentRoundById = bounded.associate { it.todoId to it.askedAt }
                val completedAt = clock.instant().toString()
                synchronized(todosLock) {
                    for (id in acceptedIds) {
                        sentRoundById[id]?.takeIf(String::isNotBlank)?.let { askedAt ->
                            acceptedAsks += id to askedAt
                        }
                    }
                    _todos.update { rows ->
                        rows.map { todo ->
                            if (todo.id !in acceptedIds) {
                                todo
                            } else {
                                val sentRound = sentRoundById[todo.id]
                                val sameRound = sentRound == null || todo.ask?.askedAt == sentRound
                                if (sameRound) {
                                    todo.copy(
                                        ask = null,
                                        doneAt = todo.doneAt ?: completedAt,
                                    )
                                } else {
                                    todo
                                }
                            }
                        }
                    }
                }
            }
            summarizeAcceptVerifications(reply)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Throwable) {
            summarizeAcceptVerificationsFailure(error)
        } finally {
            reloadTodos()
            busy.update { it - key }
        }
    }

    /**
     * Answers a decision's round as the owner read it (#3804): one of its options, or a fixed response. [onDone] hears
     * whether the hub took it; a stale round answered elsewhere (409 `ask_stale` / plain 409) is not an error, whereas
     * 409 `answer_recorded` (`delivered: "none"`, #25534) is always surfaced to [onError] with the hub's message.
     */
    fun answerTask(todo: Todo, answer: persona.core.contracts.api.AskAnswer, onError: (Throwable) -> Unit,
        onChanged: () -> Unit, onDone: (taken: Boolean) -> Unit) {
        answerTaskWithDelivery(todo, answer, onError, onChanged) { taken, _ -> onDone(taken) }
    }

    /**
     * Answers a decision's round and reports its delivery settlement ([persona.core.contracts.api.TaskAnswerDelivery])
     * alongside whether the hub took it (`taken == false` only for a stale round, never for 409 `answer_recorded`).
     */
    fun answerTaskWithDelivery(
        todo: Todo,
        answer: persona.core.contracts.api.AskAnswer,
        onError: (Throwable) -> Unit,
        onChanged: () -> Unit,
        onDone: (taken: Boolean, delivery: TaskAnswerDelivery) -> Unit,
    ) {
        val ask = todo.ask
        val blockedAskId = todo.blockedDecisionAskId()
        val askedAt = todo.blockedDecisionRound() ?: ask?.askedAt?.takeIf(String::isNotBlank) ?: return
        val decisionAskId = blockedAskId
            ?: ask?.takeIf { it.outcome == "decide" && it.askedAt.isNotBlank() }?.let { "todo:decision@${it.askedAt}" }
        val stepOrViewBlocked = blockedAskId != null && (blockedAskId.startsWith("step:") || ask == null)
        val useAskRoute = decisionAskId != null &&
            (stepOrViewBlocked || api.features?.value?.contains("todo_asks") == true)
        val chosenLabel = (answer as? persona.core.contracts.api.AskAnswer.Option)?.label
        val opId = java.util.UUID.randomUUID().toString()
        act("accept:${todo.id}", onError) {
            val current = _todos.value.firstOrNull { it.id == todo.id }
            if (ask != null && current?.ask != ask && current?.blockedDecisionRound() != askedAt) {
                onChanged(); return@act
            }
            if (ask == null && blockedAskId != null && current != null && current.blockedDecisionAskId() != blockedAskId) {
                onChanged(); return@act
            }
            var usedAskRoute = false
            val (taken, outcome) = try {
                val settled = withManager(todo.manager) {
                    if (useAskRoute) {
                        try {
                            val askAnswer = when (answer) {
                                is persona.core.contracts.api.AskAnswer.Option ->
                                    persona.core.contracts.generated.TodoAskAnswer(
                                        option = answer.label,
                                        executionMode = answer.executionMode?.takeIf(String::isNotBlank),
                                        executionRevision = answer.executionRevision?.takeIf(String::isNotBlank),
                                    )
                                is persona.core.contracts.api.AskAnswer.Response ->
                                    persona.core.contracts.generated.TodoAskAnswer(response = answer.code)
                            }
                            usedAskRoute = true
                            val res = api.answerAsk(
                                todoId = todo.id,
                                askId = decisionAskId,
                                answer = askAnswer,
                                operationId = opId,
                            )
                            TaskAnswerOutcome(TaskAnswerDelivery.fromWire(res.delivered), res.deliveryRef)
                        } catch (err: Throwable) {
                            if (err is CancellationException || !isAskRouteMissing(err) || stepOrViewBlocked) {
                                throw err
                            }
                            usedAskRoute = false
                            api.answerTaskWithOutcome(todo.id, askedAt, answer)
                        }
                    } else {
                        api.answerTaskWithOutcome(todo.id, askedAt, answer)
                    }
                }
                true to settled
            } catch (error: Throwable) {
                if (isExecutionPermissionChanged(error)) {
                    reloadTodos()
                    throw error
                }
                if (isRecordedDeliveryRefusal(error)) {
                    recordRefusalOutcome(todo.id, askedAt, if (usedAskRoute) opId else "", chosenLabel, error)
                    reloadTodos()
                    throw error
                }
                if (error is CancellationException || !isStaleAskConflict(error)) throw error
                false to TaskAnswerOutcome(TaskAnswerDelivery.Delivered)
            }
            val delivery = if (taken) {
                if (answer is persona.core.contracts.api.AskAnswer.Response && outcome.delivery == TaskAnswerDelivery.Delivered) {
                    // Fixed responses ("explain_first", "decide_yourself", "not_what_i_asked") leave the decision
                    // round open on the hub; clear any stale refusal without marking the round permanently delivered.
                    answerDeliveryTracker.clearRound(todo.id, askedAt)
                    outcome.delivery
                } else {
                    recordDeliveryOutcome(todo.id, askedAt, if (usedAskRoute) opId else "", chosenLabel, outcome)
                }
            } else {
                answerDeliveryTracker.clearRound(todo.id, askedAt)
                outcome.delivery
            }
            onDone(taken, delivery)
            val settled = delivery != TaskAnswerDelivery.Pending && delivery != TaskAnswerDelivery.RecordedRefused
            if (taken && settled && answer is persona.core.contracts.api.AskAnswer.Option) synchronized(todosLock) {
                val trimmedBlockedId = blockedAskId?.trim()?.takeIf(String::isNotEmpty)
                if (trimmedBlockedId != null) {
                    settledAskIds += todo.id to trimmedBlockedId
                }
                if (!stepOrViewBlocked && askedAt.isNotBlank()) {
                    acceptedAsks += todo.id to askedAt
                    if (todo.isBlockedDecision) settledBlockedAsks += todo.id to askedAt
                }
                _todos.update { rows ->
                    rows.map { row ->
                        if (row.id == todo.id && (row.ask == ask || row.blockedDecisionRound() == askedAt || (blockedAskId != null && row.blockedDecisionAskId() == blockedAskId))) {
                            row.withoutSettledAsk(
                                askedAt = askedAt,
                                askId = blockedAskId,
                                clearTopAsk = !stepOrViewBlocked,
                                clearBlockedAsks = blockedAskId == null && row.isBlockedDecision,
                            )
                        } else row
                    }
                }
            }
            reloadTodos()
        }
    }

    /**
     * Don't handle on a blocked round (#25534): submits `{"outcome": "decline"}` to the asks route
     * (`POST /api/v1/todos/{id}/asks/{ask}/answer`), handing the recorded answer to the supervisor (`200 answered`,
     * `delivered: "none"`) and removing the round from the asks. Never swallows 409 `answer_recorded`.
     */
    fun declineBlockedAsk(
        todo: Todo,
        onError: (Throwable) -> Unit,
        onChanged: () -> Unit = {},
        onDone: (taken: Boolean, reply: persona.core.contracts.generated.TodoAskAnswered?) -> Unit = { _, _ -> },
    ) {
        val askId = todo.blockedDecisionAskId() ?: return
        val askedAt = todo.blockedDecisionRound().orEmpty()
        val ask = todo.ask
        act("accept:${todo.id}", onError) {
            val current = _todos.value.firstOrNull { it.id == todo.id }
            if (current != null && current.blockedDecisionAskId() != askId) {
                onChanged(); return@act
            }
            val (taken, reply) = try {
                val res = withManager(todo.manager) {
                    api.answerAsk(
                        todoId = todo.id,
                        askId = askId,
                        answer = persona.core.contracts.generated.TodoAskAnswer(
                            outcome = persona.core.contracts.generated.TodoAskAnswerOutcome.DECLINE,
                        ),
                        operationId = java.util.UUID.randomUUID().toString(),
                    )
                }
                true to res
            } catch (error: Throwable) {
                if (error is CancellationException || !isStaleAskConflict(error)) throw error
                false to null
            }
            onDone(taken, reply)
            if (taken) synchronized(todosLock) {
                val trimmedAskId = askId.trim()
                val isStepAsk = trimmedAskId.startsWith("step:")
                if (trimmedAskId.isNotEmpty()) {
                    settledAskIds += todo.id to trimmedAskId
                }
                if (!isStepAsk && askedAt.isNotBlank()) {
                    acceptedAsks += todo.id to askedAt
                    settledBlockedAsks += todo.id to askedAt
                }
                _todos.update { rows ->
                    rows.map { row ->
                        if (row.id != todo.id) row
                        else {
                            row.withoutSettledAsk(
                                askedAt = askedAt,
                                askId = askId,
                                clearTopAsk = !isStepAsk && (row.ask == ask || row.ask?.isBlockedDelivery == true),
                                clearBlockedAsks = true,
                            )
                        }
                    }
                }
            }
            reloadTodos()
        }
    }

    /** Ask the hub to accept the exact round carried by a brief; a superseded round ends in 409. */
    fun acceptBrief(
        todoId: String,
        askedAt: String,
        onError: (Throwable) -> Unit,
        manager: String? = null,
        allowRetry: Boolean = false,
    ) {
        if (todoId.isBlank() || askedAt.isBlank()) return
        val key = briefAcceptOutcomeKey(todoId, askedAt)
        val existing = _briefOutcomes.value[key]
        if (existing != null && !allowRetry && existing != BriefOutcome.RecordedRefused) return
        act("accept:$todoId", onError) {
            try {
                val outcome = withManager(manager) { api.acceptTaskWithDelivery(todoId, askedAt) }
                val delivery = recordDeliveryOutcome(todoId, askedAt, "", null, outcome)
                val briefOutcome = when (delivery) {
                    TaskAnswerDelivery.Pending -> BriefOutcome.Pending
                    TaskAnswerDelivery.RecordedForSupervisor -> BriefOutcome.RecordedForSupervisor
                    TaskAnswerDelivery.RecordedRefused -> BriefOutcome.RecordedRefused
                    TaskAnswerDelivery.Delivered -> BriefOutcome.Taken
                }
                if (delivery != TaskAnswerDelivery.Pending && delivery != TaskAnswerDelivery.RecordedRefused) {
                    synchronized(todosLock) {
                        acceptedAsks += todoId to askedAt
                        _todos.update { rows ->
                            rows.map { if (it.id == todoId && it.ask?.askedAt == askedAt) it.withoutSettledAsk(askedAt) else it }
                        }
                    }
                }
                _briefOutcomes.update { it + (key to briefOutcome) }
                reloadTodos()
            } catch (error: Throwable) {
                val coded = hubCodedFailure(error)
                if (coded?.status == 422 && coded.code == "todo_accept_delivery_changed") {
                    val seenAt = _todos.value.firstOrNull { it.id == todoId }?.supervision?.updatedAt
                    _awaitingAcceptanceRecheck.update { it + (todoId to seenAt) }
                    reloadTodos()
                    return@act
                }
                if (isRecordedDeliveryRefusal(error)) {
                    recordRefusalOutcome(todoId, askedAt, "", null, error)
                    _briefOutcomes.update { it + (key to BriefOutcome.RecordedRefused) }
                    reloadTodos()
                    return@act
                }
                if (!briefActionTerminal(key, error)) throw error
            }
        }
    }

    /** Complete only the decision round still current in the shared to-do list. */
    fun finishBrief(todoId: String, askedAt: String, onError: (Throwable) -> Unit, manager: String? = null) {
        if (todoId.isBlank() || askedAt.isBlank()) return
        val key = briefAcceptOutcomeKey(todoId, askedAt)
        if (key in _briefOutcomes.value) return
        finishDecision(todoId, askedAt, expectedAsk = null, manager = manager, onError = onError,
            onChanged = { _briefOutcomes.update { it + (key to BriefOutcome.AlreadyHandled) } },
            onCompleted = { _briefOutcomes.update { it + (key to BriefOutcome.Completed) } })
    }

    /** Remove a question from the hub's later-briefing queue. */
    fun markBriefHandled(questionId: String, onError: (Throwable) -> Unit, manager: String? = null) {
        if (questionId.isBlank()) return
        val key = briefLaterOutcomeKey(questionId)
        if (key in _briefOutcomes.value) return
        act("later:$questionId", onError) {
            try {
                withManager(manager) { api.markLaterHandled(questionId) }
                _briefOutcomes.update { it + (key to BriefOutcome.MarkedHandled) }
            } catch (error: Throwable) {
                if (!briefActionTerminal(key, error)) throw error
            }
        }
    }

    /**
     * "Always" on the suggested rule [card] carries: the hub counts the answers again and makes the rule only if they
     * still earn it. What it made is kept for the card ([ruleAnswers]); a suggestion that is gone (404) only loses its
     * line. Any other refusal (403 without the full-access role, 409 when the standing authorizations changed meanwhile,
     * 503) goes to [onError] and leaves the line to answer again.
     */
    fun ruleAlways(card: String, suggestion: RuleSuggestion, onError: (Throwable) -> Unit, manager: String? = null) {
        if (!ruleAnswerable(card, suggestion)) return
        act(ruleAlwaysKey(card), onError) {
            try {
                val made = withManager(manager) { api.ruleAlways(suggestion.id) }
                _ruleAnswers.update { it + (card to RuleAnswer(suggestion, RuleOutcome.Made(made))) }
            } catch (error: Throwable) {
                if (!ruleSuggestionGone(card, suggestion, error)) throw error
            }
            reloadTodos()
        }
    }

    /** "Not now" on the suggested rule [card] carries: its line goes at once. */
    fun ruleNotNow(card: String, suggestion: RuleSuggestion, onError: (Throwable) -> Unit, manager: String? = null) {
        if (!ruleAnswerable(card, suggestion)) return
        act(ruleNotNowKey(card), onError) {
            try {
                withManager(manager) { api.ruleNotNow(suggestion.id) }
                _ruleAnswers.update { it + (card to RuleAnswer(suggestion, RuleOutcome.NotNow)) }
            } catch (error: Throwable) {
                if (!ruleSuggestionGone(card, suggestion, error)) throw error
            }
            reloadTodos()
        }
    }

    /**
     * The hub sent [card] without a suggestion: a line put away here (Not now, stale) is settled, and a suggestion the
     * card earns later, under the same id, is drawn again. What Always made stays.
     */
    fun ruleSettled(card: String) {
        _ruleAnswers.update { answers -> if (answers[card]?.outcome is RuleOutcome.Made) answers else answers - card }
    }

    /** Still to answer on [card], with neither of its two actions on the way. */
    private fun ruleAnswerable(card: String, suggestion: RuleSuggestion): Boolean {
        if (suggestion.id.isBlank() || _ruleAnswers.value[card]?.suggestion?.id == suggestion.id) return false
        return ruleAlwaysKey(card) !in busy.value && ruleNotNowKey(card) !in busy.value
    }

    /** A stale suggestion (404) is cleared, not an error to show; cancellation and every other failure are the caller's. */
    private fun ruleSuggestionGone(card: String, suggestion: RuleSuggestion, error: Throwable): Boolean {
        if (error is CancellationException || hubCodedFailure(error)?.status != 404) return false
        _ruleAnswers.update { it + (card to RuleAnswer(suggestion, RuleOutcome.Gone)) }
        return true
    }

    /** 409 (except `answer_recorded` or `recorded: true`) / 404 are terminal answers, not a retry that could repeat a completed action. */
    private fun briefActionTerminal(key: String, error: Throwable): Boolean {
        if (isAnswerRecordedConflict(error) || isRecordedDeliveryRefusal(error)) return false
        val outcome = when (hubCodedFailure(error)?.status) {
            409 -> BriefOutcome.AlreadyHandled
            404 -> BriefOutcome.HubTooOld
            else -> null
        } ?: return false
        _briefOutcomes.update { it + (key to outcome) }
        return true
    }

    private fun recordDeliveryOutcome(
        todoId: String,
        round: String,
        operationId: String,
        chosen: String?,
        outcome: TaskAnswerOutcome,
    ): TaskAnswerDelivery = when (outcome.delivery) {
        TaskAnswerDelivery.Pending -> {
            val record = answerDeliveryTracker.trackPending(
                todoId = todoId,
                round = round,
                operationId = operationId,
                chosen = chosen,
                deliveryRef = outcome.deliveryRef,
            )
            when (record.status) {
                TodoAnswerDeliveryStatus.Delivered -> TaskAnswerDelivery.Delivered
                TodoAnswerDeliveryStatus.RecordedForSupervisor -> TaskAnswerDelivery.RecordedForSupervisor
                TodoAnswerDeliveryStatus.RecordedRefused -> TaskAnswerDelivery.RecordedRefused
                TodoAnswerDeliveryStatus.Pending -> TaskAnswerDelivery.Pending
            }
        }
        TaskAnswerDelivery.RecordedForSupervisor -> {
            answerDeliveryTracker.recordSettled(
                todoId = todoId,
                round = round,
                status = TodoAnswerDeliveryStatus.RecordedForSupervisor,
                operationId = operationId,
                chosen = chosen,
            )
            TaskAnswerDelivery.RecordedForSupervisor
        }
        TaskAnswerDelivery.RecordedRefused -> {
            answerDeliveryTracker.recordRefused(
                todoId = todoId,
                round = round,
                operationId = operationId,
                chosen = chosen,
            )
            TaskAnswerDelivery.RecordedRefused
        }
        TaskAnswerDelivery.Delivered -> {
            answerDeliveryTracker.recordSettled(
                todoId = todoId,
                round = round,
                status = TodoAnswerDeliveryStatus.Delivered,
                operationId = operationId,
                chosen = chosen,
            )
            TaskAnswerDelivery.Delivered
        }
    }

    private fun recordRefusalOutcome(
        todoId: String,
        round: String,
        operationId: String,
        chosen: String?,
        error: Throwable,
    ) {
        val coded = hubCodedFailure(error)
        val machineId = coded?.machineId?.takeIf(String::isNotBlank)
        val sessionId = coded?.sessionId?.takeIf(String::isNotBlank)
        val terminal = if (machineId != null && sessionId != null) {
            SessionKey(machineId, sessionId)
        } else null
        answerDeliveryTracker.recordRefused(
            todoId = todoId,
            round = round,
            operationId = operationId,
            chosen = chosen,
            reason = recordedDeliveryRefusalReason(error),
            dialog = coded?.dialog,
            terminal = terminal,
        )
    }

    /** User completion is not acceptance: no recommendation is sent and no agent is resumed. */
    fun finishTaskNow(todo: Todo, onError: (Throwable) -> Unit, onChanged: () -> Unit) {
        val ask = todo.ask?.takeIf { it.outcome == "decide" } ?: return
        if (todo.isDone || todo.cancelledAt != null) return
        finishDecision(todo.id, ask.askedAt, expectedAsk = ask, manager = todo.manager, onError = onError, onChanged = onChanged)
    }

    /** Both direct-completion entries share the current-round fence and the confirmed local merge. */
    private fun finishDecision(
        todoId: String,
        askedAt: String,
        expectedAsk: TodoAsk?,
        manager: String?,
        onError: (Throwable) -> Unit,
        onChanged: () -> Unit,
        onCompleted: () -> Unit = {},
    ) {
        // Shares acceptance's guard so contradictory actions cannot be submitted together.
        act("accept:$todoId", onError) {
            val current = _todos.value.firstOrNull { it.id == todoId }
            if (current == null) {
                // No hub answer yet is not proof that the round ended; load it and leave the action available.
                if (synchronized(todosLock) { answered != null }) onChanged() else reloadTodos()
                return@act
            }
            val ask = current.ask
            if (ask == null || ask.askedAt != askedAt || ask.outcome != "decide" ||
                expectedAsk != null && ask != expectedAsk || current.isDone || current.cancelledAt != null) {
                onChanged()
                return@act
            }
            val completed = withManager(manager) { api.patchTodo(todoId, done = true) }
            check(completed.id == todoId && completed.isDone) { "Completion was not confirmed" }
            synchronized(todosLock) {
                val confirmed = completed.copy(ask = null)
                finishedTasks[todoId] = ask to confirmed
                _todos.update { rows -> rows.map { if (it.id == todoId && it.ask == ask) confirmed else it } }
                answered = (answered ?: written)?.map { if (it.id == todoId && it.ask == ask) confirmed else it }
            }
            routes.update { routes -> routes.filterValues { it != todoId } }
            remember()
            onCompleted()
            reloadTodos()
        }
    }

    private suspend fun <T> withManager(manager: String?, block: suspend () -> T): T =
        if (manager == null) block() else withContext(RequestManager(manager)) { block() }

    private fun act(id: String, onError: (Throwable) -> Unit, block: suspend () -> Unit) {
        if (id in busy.value) return
        busy.update { it + id }
        scope.launch {
            try { block() }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (error: Throwable) { onError(error) }
            finally { busy.update { it - id } }
        }
    }

    fun setRoute(conversation: String, todoId: String?) {
        routes.update { if (todoId == null) it - conversation else it + (conversation to todoId) }
    }

    /**
     * Sends text straight to the task the conversation is routed to; false when there is none or its to-do is gone.
     * When the routed task has an active decision round (`askedAt`), uses [sendRoutedAnswer] (`routeWithDelivery`
     * with `asked_at` and `X-Persona-Op-Id`) so `delivered: "pending"` settles via `todo_send_state` and `409`
     * `recorded: true` records a retryable refusal while consuming the route.
     */
    suspend fun sendRouted(conversation: String, text: String): Boolean {
        val todoId = routes.value[conversation] ?: return false
        val todo = _todos.value.firstOrNull { it.id == todoId }
        if (todo == null) {
            setRoute(conversation, null)
            return false // the hub would refuse it (409): Persona gets it instead
        }
        val askedAt = todo.ask?.takeIf { it.outcome == "decide" }?.askedAt?.trim()?.takeIf(String::isNotEmpty)
            ?: todo.blockedViewAsk()?.round?.trim()?.takeIf(String::isNotEmpty)
        if (askedAt != null) {
            try {
                sendRoutedAnswer(
                    conversation = conversation,
                    text = text,
                    todoId = todoId,
                    askedAt = askedAt,
                    manager = todo.manager,
                )
            } catch (err: Throwable) {
                if (isRecordedDeliveryRefusal(err)) {
                    routes.update { current -> if (current[conversation] == todoId) current - conversation else current }
                }
                throw err
            }
            routes.update { current -> if (current[conversation] == todoId) current - conversation else current }
            return true
        }
        val routed = api.route(conversation, todoId, text)
        received(listOf(routed))
        routes.update { current -> if (current[conversation] == todoId) current - conversation else current }
        return true
    }

    /**
     * Sends an owner's words to a decision round via `POST /api/v1/assistant/conversations/{id}/route` with `asked_at`
     * and `X-Persona-Op-Id` (#25289), preserving `delivered: "pending"` (tracked through `todo_send_state`) and
     * `409 recorded: true` refusals without collapsing them into plain write failures.
     */
    suspend fun sendRoutedAnswer(
        conversation: String,
        text: String,
        todoId: String,
        askedAt: String,
        manager: String? = null,
        operationId: String = java.util.UUID.randomUUID().toString(),
    ): RoutedAnswerResult {
        val result = try {
            withManager(manager) {
                api.routeWithDelivery(
                    conversation = conversation,
                    todoId = todoId,
                    text = text,
                    askedAt = askedAt,
                    operationId = operationId,
                )
            }
        } catch (err: Throwable) {
            if (isRecordedDeliveryRefusal(err)) {
                recordRefusalOutcome(todoId, askedAt, operationId, text.trim(), err)
                reloadTodos()
            }
            throw err
        }
        if (result.item.id.isNotBlank() && result.item.conversation.isNotBlank()) {
            received(listOf(result.item))
        }
        val effectiveDelivery = recordDeliveryOutcome(
            todoId = todoId,
            round = askedAt,
            operationId = operationId,
            chosen = text.trim(),
            outcome = TaskAnswerOutcome(result.delivery, result.deliveryRef),
        )
        reloadTodos()
        return result.copy(delivery = effectiveDelivery)
    }

    /**
     * "Send" on a message card: the (edited) draft goes out through the inbox; the hub records it on the card, whose
     * `assistant_feed` event draws it sent (put in at once here too). Taps while one is on its way, and on a card
     * already sent or dealt with elsewhere (`filed_at`, #5095), do nothing ([busy] under the card's id); a draft with a
     * blank to fill in is not sent.
     */
    fun sendMessage(card: FeedItem, text: String, onError: (Throwable) -> Unit) {
        val itemId = card.ref ?: return
        val latest = { _feeds.value[card.conversation]?.firstOrNull { it.id == card.id } ?: card }
        if (!latest().canSend) return
        draftPlaceholder(text)?.let { onError(DraftPlaceholderLeft(it)); return }
        act(card.id, onError) {
            api.inboxReply(itemId, text, card.id)
            val now = latest()
            if (now.sent == null) {
                val body = JsonObject(((now.body as? JsonObject) ?: JsonObject(emptyMap())) +
                    mapOf("sent_at" to JsonPrimitive(Instant.now().toString()), "sent" to JsonPrimitive(text)))
                received(listOf(now.copy(body = body)))
            }
        }
    }

    fun putOff(cardId: String) = later.update { it + cardId }

    fun dismissMessage(card: FeedItem, onError: (Throwable) -> Unit, onDismissed: (persona.core.contracts.api.MessageDraftDismissal) -> Unit) {
        val latest = _feeds.value[card.conversation]?.firstOrNull { it.id == card.id } ?: card
        val original = card.field("draft") ?: return
        if (latest.kind != "message" || !latest.canSend || latest.field("draft") != original) return
        act(card.id, onError) {
            val dismissal = api.dismissMessage(card.id, original)
            check(dismissal.item.id == card.id && dismissal.item.conversation == card.conversation)
            synchronized(feedLock) {
                val current = _feeds.value[card.conversation]?.firstOrNull { it.id == card.id } ?: card
                if (current.field("draft") == original && current.sent == null && current.filedAt == null) {
                    received(listOf(dismissal.item))
                    onDismissed(dismissal)
                }
            }
        }
    }

    fun undoDismissMessage(dismissal: persona.core.contracts.api.MessageDraftDismissal, onError: (Throwable) -> Unit) {
        val card = dismissal.item
        val captured = _feeds.value[card.conversation]?.firstOrNull { it.id == card.id } ?: return
        if (captured.field("dismissal_id") != dismissal.dismissalId || captured.sent != null || captured.filedAt != null) return
        act(card.id, onError) {
            val restored = api.undoDismissMessage(card.id, dismissal.dismissalId)
            check(restored.id == card.id && restored.conversation == card.conversation)
            synchronized(feedLock) {
                val current = _feeds.value[card.conversation]?.firstOrNull { it.id == card.id }
                if (current == captured) {
                    later.update { it - card.id }
                    received(listOf(restored))
                }
            }
        }
    }

    private fun onAnswerDeliverySettled(settled: TodoAnswerDeliveryRecord) {
        applyAnswerDeliverySettlement(settled, triggerReload = true)
    }

    private fun applyAnswerDeliverySettlement(
        settled: TodoAnswerDeliveryRecord,
        triggerReload: Boolean,
    ) {
        val briefKey = briefAcceptOutcomeKey(settled.todoId, settled.round)
        _briefOutcomes.update { outcomes ->
            if (outcomes[briefKey] == BriefOutcome.Pending) {
                outcomes + (briefKey to when (settled.status) {
                    TodoAnswerDeliveryStatus.Delivered -> BriefOutcome.Taken
                    TodoAnswerDeliveryStatus.RecordedForSupervisor -> BriefOutcome.RecordedForSupervisor
                    TodoAnswerDeliveryStatus.RecordedRefused -> BriefOutcome.RecordedRefused
                    TodoAnswerDeliveryStatus.Pending -> BriefOutcome.Pending
                })
            } else outcomes
        }
        if (settled.status == TodoAnswerDeliveryStatus.Delivered && settled.round.isNotBlank()) {
            synchronized(todosLock) {
                acceptedAsks += settled.todoId to settled.round
            }
        }
        if (triggerReload) {
            reloadTodos()
        }
    }

    init {
        require(maxPlans > 0 && maxFeedVersions > 0 && maxFeedItemsPerConversation > 0 && maxFeedTextChars > 0)
        if (cache != null) scope.launch(start = CoroutineStart.UNDISPATCHED) {
            val cached = try { cache.read() } catch (e: CancellationException) { throw e } catch (_: Exception) { null }
            if (!cached.isNullOrEmpty()) synchronized(todosLock) {
                if (answered == null && _todos.value.isEmpty()) { written = cached; _todos.value = cached }
            }
        }
        if (externalTodoSendSettlements != null) {
            scope.launch(start = CoroutineStart.UNDISPATCHED) {
                externalTodoSendSettlements.collect(::onAnswerDeliverySettled)
            }
        }
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { e ->
                when (e) {
                    is TodosEvent -> requestTodosReload(immediate = false)
                    is persona.core.contracts.TodoSendStateEvent -> {
                        if (externalTodoSendSettlements == null) {
                            val settled = answerDeliveryTracker.onEvent(e, connection.currentHello.value)
                            if (settled != null) {
                                onAnswerDeliverySettled(settled)
                            }
                        }
                    }
                    is persona.core.contracts.SessionsListEvent -> agentLookup.refresh()
                    is AssistantFeedEvent -> {
                        api.noteFeedOwner(e.item, e.manager)
                        received(listOf(e.item))
                        if (e.item.kind == "task") ensureTodo(e.item.ref, e.item.todoWriteSeq)
                        e.item.plan?.let(::ensurePlanTodos)
                    }
                    is AssistantTrayEvent -> e.tray?.let { keepTray(e.conversation, it) }
                    is TaskPlanEvent -> {
                        putPlans(mapOf(e.plan.id to e.plan))
                        ensurePlanTodos(e.plan)
                    }
                    is AssistantViewEvent -> cards.view(e.conversation, e.view)
                    is AssistantViewActionEvent -> cards.answer(e.conversation, e.action)
                    is AssistantViewBlockEvent -> cards.block(e.conversation, e.key)
                    is AssistantSurfaceStreamEvent -> cards.surfaceStream(e)
                    else -> Unit
                }
            }
        }
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.state.collect {
                if (it == ConnectionState.Online) {
                    reloadTodos()
                    agentLookup.refresh()
                    loaded.value.forEach(::load)
                    refreshPushIntercepts()
                } else {
                    heldPushesRevision.incrementAndGet()
                    _heldPushesLoading.value = false
                }
            }
        }
    }

    companion object {
        /** The [busy] key of a task's "Retry". */
        fun retryKey(todoId: String) = "retry:$todoId"

        /** The [busy] key of a task's parked-watch check/stop actions. */
        fun watchControlKey(todoId: String) = "watch:$todoId"

        /** The [busy] key of a conversation's batch verification acceptance. */
        fun acceptVerificationsKey(conversation: String) = "accept-verifications:$conversation"
    }
}

/**
 * Locally strips a settled top-level or view ask round from [this] before the follow-up hub refresh lands (or when
 * an in-flight read returns a stale snapshot carrying that settled round).
 * - Removes only the matching settled ask from `view.asks`, keeping any remaining unanswered child-step or run asks.
 * - Drops `view` when it was in `NeedsYou` solely for that settled owner decision (`OwnerDecides`/`CanWait` with no
 *   remaining asks), and clears stale `supervision.state == "needs_user"` when the top-level ask is settled so the
 *   task does not stay stuck in waiting groups until the hub refreshes.
 */
internal fun Todo.withoutSettledAsk(
    askedAt: String,
    askId: String? = null,
    clearTopAsk: Boolean = true,
    clearBlockedAsks: Boolean = false,
): Todo {
    val trimmedRound = askedAt.trim()
    val trimmedAskId = askId?.trim()?.takeIf(String::isNotEmpty)
    fun matchesSettled(ownerAsk: OwnerAsk): Boolean {
        val id = ownerAsk.id.trim()
        if (trimmedAskId != null && id == trimmedAskId) return true
        if (clearBlockedAsks && ownerAsk.isBlockedDelivery) {
            if (trimmedAskId != null) return id == trimmedAskId
            if (id.startsWith("step:")) return false
            return trimmedRound.isEmpty() || ownerAsk.round?.trim() == trimmedRound || id == "todo:decision@$trimmedRound"
        }
        if (!clearTopAsk || trimmedRound.isEmpty()) return false
        if (id.startsWith("step:")) return false
        if (id == "todo:decision@$trimmedRound") return true
        return ownerAsk.home == "todo" && ownerAsk.round?.trim() == trimmedRound &&
            (ownerAsk.kind == "decision" || ownerAsk.kind == "verify")
    }
    val updatedView = view?.let { summary ->
        val hadAsks = !summary.asks.isNullOrEmpty()
        val remainingAsks = summary.asks?.filterNot(::matchesSettled)?.takeIf { it.isNotEmpty() }
        val removedAny = hadAsks && (remainingAsks?.size ?: 0) < (summary.asks?.size ?: 0)
        val decisionOnlyView = summary.section == TodoListSection.NeedsYou &&
            (summary.reason == TodoReason.OwnerDecides || summary.reason == TodoReason.CanWait)
        when {
            remainingAsks != null -> summary.copy(asks = remainingAsks)
            decisionOnlyView && (removedAny || !hadAsks) -> null
            removedAny -> summary.copy(asks = null)
            else -> summary
        }
    }
    val sup = supervision
    val updatedSupervision = if (clearTopAsk && updatedView == null && sup?.state == "needs_user") {
        sup.copy(state = "")
    } else {
        sup
    }
    return copy(
        ask = if (clearTopAsk) null else ask,
        supervision = updatedSupervision,
        view = updatedView,
    )
}
