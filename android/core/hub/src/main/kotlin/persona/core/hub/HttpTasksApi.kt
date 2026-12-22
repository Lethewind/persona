package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import kotlinx.serialization.DeserializationStrategy
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.decodeFromStream
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.LnModeResponse
import persona.core.contracts.PushIntercept
import persona.core.contracts.PushInterceptsResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import kotlinx.serialization.builtins.ListSerializer
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoDecision
import persona.core.contracts.TodoDecisionBatchItem
import persona.core.contracts.TodoDecisionBatchRequest
import persona.core.contracts.TodoDecisionBatchResponse
import persona.core.contracts.TodoDecisionResponse
import persona.core.contracts.TodoDecisionsResponse
import persona.core.contracts.TodoCausalTraceResponse
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.TodoItemRead
import persona.core.contracts.TodoImagesNotSavedException
import java.io.IOException
import persona.core.contracts.generated.TodoDecisionGroupsResponse
import persona.core.contracts.TodosPageResponse
import persona.core.contracts.generated.TodoBoardRead
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantViewAnswer
import persona.core.contracts.api.CreateRepositoryBindings
import persona.core.contracts.api.RepositoryCatalog
import persona.core.contracts.api.RepositoryLinkInput
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SessionChanges
import persona.core.contracts.api.SessionListExpired
import persona.core.contracts.api.SessionListPage
import persona.core.contracts.api.TaskRepositoryInput
import persona.core.contracts.api.TaskRepositorySet
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.api.TodoHistoryPage
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.api.TodoReportContent
import persona.core.contracts.api.TodoReportTooLargeException
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.ExtensionAssistantHTMLActionInput
import persona.core.contracts.generated.ExtensionAssistantHTMLOpenResult
import persona.core.contracts.generated.ExtensionViewAction
import persona.core.contracts.generated.ExtensionViewActionInput
import persona.core.contracts.generated.ExtensionViewChangedError

private const val START_ANSWER_READ_TIMEOUT_SECONDS = 30L
private const val TODO_REVISION_FEATURE = "todo_revision"
private const val TODO_REVISION_HEADER = "X-Persona-Todos-Revision"
private const val TODO_WRITE_SEQ_HEADER = "X-Persona-Todo-Write-Seq"
private const val TODO_CLOSED_LIMIT = "50"
private const val MAX_TODO_IMAGE_DOWNLOAD_BYTES = 8L * 1024L * 1024L
private const val MAX_TODO_REPORT_DOWNLOAD_BYTES = 4L * 1024L * 1024L
private const val OP_ID_HEADER = "X-Persona-Op-Id"

/**
 * The hub router's generic code for a pattern it does not match (`jsonRouteErrors` in `server/internal/hub/errors.go`
 * replaces the ServeMux fallback with `apierr.StatusCode`): a missing pattern is 404 `not_found`.
 *
 * The code alone is NOT a proof of a router miss: handlers answer a business miss with the same bare code
 * (`apierr.Write(404, err)` derives `not_found`) but a domain sentence such as "todo not found". The router instead
 * writes the exact standard status text, localized to the request's `Accept-Language`; `apierr` only translates that
 * exact standard text, so a domain sentence is never rewritten. Android sends `en` / `zh-Hans` / `ja`, hence the
 * pinned catalog strings below (identical in the N-1 v0.20.0 and current hubs; pinned server-side by
 * `TestFallbackRouteLanguage`). The unlocalized "Not Found" covers a missing/unknown language and direct callers.
 *
 * A bare 404 with no JSON code is the older plain ServeMux fallback, which also ran no handler. Domain handlers always
 * emit a code. These are the only write-replay triggers (#34278 ARK P2; docs/protocol/rolling-upgrade-compatibility.md:
 * a side-effecting request must not be retried under the other name after a failure).
 *
 * A 405 is replayable only with the same pre-handler proof. On an N-1 hub the literal route `POST /tasks/accept-verifications`
 * collides with the method-specific wildcard `GET/PATCH/DELETE /tasks/{id}`: ServeMux rejects it before any handler runs.
 * The raw fallback is the exact plain text "Method Not Allowed"; the JSON router wrapper instead emits code
 * `method_not_allowed` with the standard status text localized by `apierr` (pinned by the hub's
 * `TestFallbackRouteLanguage`, identical in v0.20.0 and main). A handler 405 carries a business code or a domain
 * sentence and is never replayed. 501 stays non-replayable.
 */
private const val ROUTER_NOT_FOUND_CODE = "not_found"
private const val ROUTER_METHOD_NOT_ALLOWED_CODE = "method_not_allowed"

private val ROUTER_STANDARD_NOT_FOUND_MESSAGES = setOf(
    "Not Found",
    "The requested resource was not found.",
    "找不到请求的内容。", // i18n-ignore: hub router zh-Hans standard status body
    "要求された内容が見つかりません。", // i18n-ignore: hub router ja standard status body
)

/** ServeMux's raw `http.StatusText(405)` body, which the unwrapped fallback writes verbatim before any handler. */
private const val ROUTER_PLAIN_METHOD_NOT_ALLOWED = "Method Not Allowed"

private val ROUTER_STANDARD_METHOD_NOT_ALLOWED_MESSAGES = setOf(
    ROUTER_PLAIN_METHOD_NOT_ALLOWED,
    "This operation is not supported.",
    "当前操作不受支持。", // i18n-ignore: hub router zh-Hans standard 405 body
    "この操作はサポートされていません。", // i18n-ignore: hub router ja standard 405 body
)

/** Pre-business-handler gates that refuse before the write executes, so the legacy twin may be tried once. */
private val PRE_HANDLER_WRITE_CODES = setOf("tasks_contracts_unavailable")

/** The feature a feed read declares: the app clips the feed itself, so a read without since gets all of it (#23048). */
internal const val FeedFullFeature = "feed_full"

private val JsonMediaType = "application/json".toMediaType()

internal data class TasksRequestOptions(
    val headers: Map<String, String> = emptyMap(),
    val buffered: Boolean = true,
    val slow: Boolean = false,
    val allowNotModified: Boolean = false,
)

/** The unified entry's routes on the active pairing (docs/protocol/protocol.md "Tasks and the chat feed"). */
class HttpTasksApi internal constructor(
    private val requestWithOptions: suspend (path: String, method: String, body: JsonElement?, options: TasksRequestOptions) -> Response,
    override val features: kotlinx.coroutines.flow.StateFlow<Set<String>>? = null,
) : TasksApi {
    internal constructor(
        request: suspend (path: String, method: String, body: JsonElement?) -> Response,
        features: kotlinx.coroutines.flow.StateFlow<Set<String>>? = null,
        slowRequest: (suspend (path: String, method: String, body: JsonElement?) -> Response)? = null,
    ) : this({ path, method, body, options ->
        (if (options.slow) slowRequest ?: request else request)(path, method, body)
    }, features)

    /** On [connection], whose hello's features say what its cards may do. */
    constructor(connection: OkHttpHubConnection) : this({ path, method, body, options ->
        connection.request(
            path = path,
            method = method,
            body = body?.toString()?.toRequestBody(JsonMediaType),
            headers = options.headers,
            buffered = options.buffered,
            readTimeoutSeconds = if (options.slow) START_ANSWER_READ_TIMEOUT_SECONDS else null,
            allowNotModified = options.allowNotModified,
        )
    }, connection.serverFeatures)

    private val todosFetchLock = Mutex()
    private var cachedTodoList: CachedTodoList? = null

    private data class CachedTodoList(
        val snapshot: TodoListSnapshot,
        val bounded: Boolean,
        val revision: String?,
        val etag: String?,
    )

    private suspend fun call(
        path: String,
        method: String = "GET",
        body: JsonElement? = null,
        slow: Boolean = false,
        headers: Map<String, String> = emptyMap(),
    ): JsonObject =
        requestWithOptions(path, method, body, TasksRequestOptions(headers = headers, slow = slow)).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            val text = it.body?.string().orEmpty()
            if (text.isBlank()) JsonObject(emptyMap()) else JsonCodec.parseToJsonElement(text).jsonObject
        }

    /**
     * Wave 1/2 of the `/api/v1/todos` retirement (#34278): call the Core `/tasks` twin first and, on an N-1 hub that only
     * knows the legacy `/todos` prefix, retry the identical call once at [legacySegments]. Wave 0 mounts the very same
     * handler at both patterns, so the request and response contract is unchanged.
     *
     * This is a WRITE-safe twin call. A side-effecting request may cross prefixes only when the first answer is provably
     * from the router before any handler ran ([HubFailure.isRouterRouteMissing] / [HubFailure.isRouterMethodNotAllowed])
     * or from a pre-handler capability gate ([PRE_HANDLER_WRITE_CODES]); a handler business 404/405/501 is rethrown
     * without a second execution. When [manager] names the recorded owner, the selector is sent both as
     * `X-Persona-Manager` and as the coroutine `RequestManager` so the connection's `?manager=` agrees with the header
     * (mirrors `ManagerTaskHttp`); it is applied to both attempts.
     * The last failure (the legacy call when the twin is absent) is what callers map to their unsupported error.
     */
    private suspend fun callTasksTwin(
        newSegments: List<String>,
        legacySegments: List<String>,
        method: String = "POST",
        body: JsonElement? = null,
        slow: Boolean = false,
        headers: Map<String, String> = emptyMap(),
        manager: String? = null,
        query: Map<String, String> = emptyMap(),
    ): JsonObject {
        val scopedHeaders = if (manager.isNullOrBlank()) headers else headers + managerHeaders(manager)
        val execute: suspend () -> JsonObject = {
            try {
                call(path(*newSegments.toTypedArray(), query = query), method, body, slow, scopedHeaders)
            } catch (failure: HubFailure) {
                if (!failure.allowsLegacyTwinRetry()) throw failure
                call(path(*legacySegments.toTypedArray(), query = query), method, body, slow, scopedHeaders)
            }
        }
        return if (manager.isNullOrBlank()) execute() else withContext(RequestManager(manager)) { execute() }
    }

    /**
     * Whether a 404 is provably from the router before any handler ran. A missing JSON code is the pre-`jsonRouteErrors`
     * plain ServeMux fallback. With the generic [ROUTER_NOT_FOUND_CODE], the message must be the router's localized
     * standard status text; a handler's bare `not_found` carries a domain sentence and is excluded, so it never replays.
     */
    private fun HubFailure.isRouterRouteMissing(): Boolean {
        if (status != 404) return false
        if (code.isNullOrEmpty()) return true
        return code == ROUTER_NOT_FOUND_CODE && message.trim() in ROUTER_STANDARD_NOT_FOUND_MESSAGES
    }

    /**
     * Whether a 405 is provably from ServeMux's method mismatch before any handler ran. Two wire shapes qualify:
     * the unwrapped plain-text fallback (no JSON code and the exact standard "Method Not Allowed" body) and the
     * `jsonRouteErrors` JSON answer (generic [ROUTER_METHOD_NOT_ALLOWED_CODE] plus the exact standard status text or
     * its `Accept-Language` translation). A handler 405 — a business code, or `method_not_allowed` with a domain
     * sentence such as "accept verifications are disabled" — matches neither and is never replayed.
     */
    private fun HubFailure.isRouterMethodNotAllowed(): Boolean {
        if (status != 405) return false
        if (code.isNullOrEmpty()) {
            return body?.trim() == ROUTER_PLAIN_METHOD_NOT_ALLOWED
        }
        return code == ROUTER_METHOD_NOT_ALLOWED_CODE &&
            message.trim() in ROUTER_STANDARD_METHOD_NOT_ALLOWED_MESSAGES
    }

    /**
     * Whether a failed `/tasks` write may be safely re-issued once at `/todos`: the router's pre-handler 404 or 405
     * signature, or a pre-handler capability gate. A handler business refusal (including a bare `not_found`/
     * `method_not_allowed` with a domain message) and 501 are thrown without a second execution.
     */
    private fun HubFailure.allowsLegacyTwinRetry(): Boolean =
        isRouterRouteMissing() || isRouterMethodNotAllowed() || code in PRE_HANDLER_WRITE_CODES

    /**
     * Whether a final failure means this Hub/Manager simply does not implement the route (feature detection for the
     * `*UnsupportedException` mappings). A handler business miss — a domain code or a generic code with a domain
     * message — is not route absence and propagates with its real words. 501 is the older "not implemented" answer.
     * The replay gate [allowsLegacyTwinRetry] is stricter: a router 405 is first retried at `/todos`; this mapping
     * only sees the failure left after that attempt (or a non-replayable structured 405).
     */
    private fun HubFailure.isUnsupportedTaskRoute(): Boolean = when (status) {
        404 -> isRouterRouteMissing()
        405 -> code.isNullOrEmpty() || code == ROUTER_METHOD_NOT_ALLOWED_CODE
        501 -> true
        else -> false
    }

    /**
     * The recorded owner of a task under its stable `todos/<id>` stamp (every merged list/detail notes it), suppressed
     * for the default manager or when unknown: then no selector is sent and the hub routes to its default. Core `/tasks`
     * writes require this explicit selector because the new write relay routes by manager (#34278 ARK P2).
     */
    private fun taskOwnerSelector(todoId: String): String? =
        AssistantManagerChoice.itemHeader(listOf("todos", todoId))

    /** The recorded owner of a conversation's card actions, under the feed's `assistant/conversations/<id>` stamp. */
    private fun conversationOwnerSelector(conversation: String): String? =
        AssistantManagerChoice.itemHeader(listOf("assistant", "conversations", conversation))

    @OptIn(ExperimentalSerializationApi::class)
    private fun <T> decodeStream(response: Response, deserializer: DeserializationStrategy<T>, empty: () -> T): T {
        val body = response.body ?: return empty()
        return body.byteStream().buffered().use { input ->
            while (true) {
                input.mark(1)
                val first = input.read()
                if (first == -1) return@use empty()
                if (first != 9 && first != 10 && first != 13 && first != 32) {
                    input.reset()
                    break
                }
            }
            JsonCodec.decodeFromStream(deserializer, input)
        }
    }

    private sealed interface StreamGetResult<out T> {
        data class NotModified(val revision: String?, val etag: String?, val writeSeq: Long? = null) : StreamGetResult<Nothing>
        data class Ok<T>(val value: T, val revision: String?, val etag: String?, val writeSeq: Long? = null) : StreamGetResult<T>
    }

    /**
     * Stream a potentially large JSON response on [Dispatchers.IO] without buffering the full body or
     * materializing a whole-response `JsonObject` DOM, serialized behind the shared decode gate (#1446).
     * When [ifNoneMatch] is provided, 304 Not Modified short-circuits without decoding a body.
     */
    private suspend fun <T> streamGetConditional(
        path: String,
        deserializer: DeserializationStrategy<T>,
        ifNoneMatch: String? = null,
        extraHeaders: Map<String, String> = emptyMap(),
        empty: () -> T,
    ): StreamGetResult<T> = withContext(Dispatchers.IO) {
        HttpInboxAssistantTransport.jsonDecodeGate.withPermit {
            currentCoroutineContext().ensureActive()
            val headers = (if (ifNoneMatch != null) mapOf("If-None-Match" to ifNoneMatch) else emptyMap()) + extraHeaders
            val options = TasksRequestOptions(
                headers = headers,
                buffered = false,
                allowNotModified = ifNoneMatch != null,
            )
            requestWithOptions(path, "GET", null, options).use { response ->
                val revision = response.header(TODO_REVISION_HEADER)?.takeIf(String::isNotBlank)
                val writeSeq = response.header(TODO_WRITE_SEQ_HEADER)?.toLongOrNull()
                val etag = response.header("ETag")?.takeIf(String::isNotBlank)
                if (response.code == 304 && ifNoneMatch != null) {
                    return@withPermit StreamGetResult.NotModified(revision, etag, writeSeq)
                }
                if (!response.isSuccessful) throw HubFailure.from(response)
                StreamGetResult.Ok(decodeStream(response, deserializer, empty), revision, etag, writeSeq)
            }
        }
    }

    private suspend fun <T> streamGet(
        path: String,
        deserializer: DeserializationStrategy<T>,
        extraHeaders: Map<String, String> = emptyMap(),
        empty: () -> T,
    ): Pair<T, String?> = when (val result = streamGetConditional(path, deserializer, null, extraHeaders, empty)) {
        is StreamGetResult.Ok -> result.value to result.revision
        is StreamGetResult.NotModified -> error("Unexpected 304 without If-None-Match")
    }

    private suspend fun isTodoRevisionCurrent(revision: String): Pair<Boolean, Long?> = withContext(Dispatchers.IO) {
        try {
            requestWithOptions(
                path("todos", "revision"),
                "GET",
                null,
                TasksRequestOptions(
                    headers = mapOf("If-None-Match" to revision),
                    buffered = false,
                    allowNotModified = true,
                ),
            ).use {
                (it.code == 304) to it.header(TODO_WRITE_SEQ_HEADER)?.toLongOrNull()
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.kind == HubError.PairingExpired) throw failure
            false to null
        } catch (_: Exception) {
            false to null
        }
    }

    private fun path(vararg segments: String, query: Map<String, String> = emptyMap()): String {
        val url = HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1")
        segments.forEach { url.addPathSegment(it) }
        query.forEach { (k, v) -> url.addQueryParameter(k, v) }
        val built = url.build()
        return built.encodedPath + (built.encodedQuery?.let { "?$it" } ?: "")
    }

    override suspend fun lnMode(): LnModeResponse =
        JsonCodec.decodeFromJsonElement<LnModeResponse>(call(path("push", "ln-mode")))

    override suspend fun pushIntercepts(): PushInterceptsResponse {
        val rows = call(path("push", "intercepts"))["intercepts"]?.jsonArray?.mapNotNull {
            runCatching { JsonCodec.decodeFromJsonElement<PushIntercept>(it) }.getOrNull()
        }.orEmpty()
        return PushInterceptsResponse(rows)
    }

    override suspend fun taskAgent(key: persona.core.contracts.SessionKey): persona.core.contracts.Session? {
        if (features?.value?.contains("sessions_lookup") != true) return null
        val response = call(path("sessions", query = mapOf("summary" to "0", "limit" to "1",
            "machine_id" to key.machineId, "session_id" to key.sessionId)))
        return JsonCodec.decodeFromJsonElement<persona.core.contracts.SessionsResponse>(response)
            .sessions.firstOrNull { it.key == key }
    }

    /**
     * Summary rows of the unfiltered changes, only their identities kept, directory-hidden rows included as an exact
     * lookup finds them. No [since]: the counts answer's revision, which leaves no frozen page behind on the hub (a
     * one-row page of a longer list would).
     */
    override suspend fun sessionChanges(since: String?): SessionChanges? {
        if (features?.value?.contains("sessions_list") != true) return null
        if (since == null) {
            val counts = sessionList(mapOf("summary" to "1", "counts" to "1", "include_hidden" to "1"))
            return (counts["revision"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotEmpty() }
                ?.let { SessionChanges(it.content, emptySet()) }
        }
        val touched = mutableSetOf<SessionKey>()
        var cursor: String? = null
        while (true) {
            val query = mapOf("summary" to "1", "limit" to "200", "include_hidden" to "1", "since" to since) +
                (cursor?.let { mapOf("cursor" to it) } ?: emptyMap())
            val page = JsonCodec.decodeFromJsonElement<SessionListPage>(sessionList(query))
            if (page.revision.isEmpty()) return null
            page.sessions.mapTo(touched) { it.key }
            page.remove.forEach { encoded ->
                runCatching { JsonCodec.decodeFromString<List<String>>(encoded) }.getOrNull()
                    ?.takeIf { it.size == 2 }?.let { touched += SessionKey(it[0], it[1]) }
            }
            if (!page.hasMore) return SessionChanges(page.revision, touched)
            val next = requireNotNull(page.nextCursor) { "Missing session delta cursor" }
            require(next != cursor) { "Repeated session delta cursor" }
            cursor = next
        }
    }

    private suspend fun sessionList(query: Map<String, String>): JsonObject = try {
        call(path("sessions", query = query))
    } catch (failure: HubFailure) {
        if (failure.status == 409 && failure.code in setOf("cursor_expired", "revision_expired")) throw SessionListExpired()
        throw failure
    }

    private fun TodosPageResponse.snapshot(): TodoListSnapshot {
        val cursors = closedCursors?.mapNotNull { (manager, continuation) ->
            continuation.nextCursor.takeIf { continuation.hasMore && it.isNotBlank() }
                ?.let { TodoHistoryCursor(manager, it) }
        } ?: listOfNotNull(
            closedNextCursor?.takeIf { closedHasMore != false && it.isNotBlank() }
                ?.let { TodoHistoryCursor(null, it) },
        )
        return TodoListSnapshot(
            todos = todos,
            counts = counts,
            sharedBlockers = sharedBlockers.orEmpty(),
            closedCursors = cursors,
            todoWriteSeq = todoWriteSeq,
            board = board,
            boardsByManager = boardsByManager,
        )
    }

    /** Preserve snapshot identity on an unchanged 304 for callers and [todoList]'s cache check. */
    private fun TodoListSnapshot.withWriteSeq(seq: Long?): TodoListSnapshot =
        if (seq == null || seq == todoWriteSeq) this else copy(todoWriteSeq = seq)

    private suspend fun fetchTodosStreaming(cached: CachedTodoList?, supportsRevision: Boolean): CachedTodoList {
        suspend fun fetch(bounded: Boolean): CachedTodoList {
            val sameRead = cached?.takeIf { it.bounded == bounded }
            val query = if (bounded) mapOf("closed_limit" to TODO_CLOSED_LIMIT) else emptyMap()
            return when (val result = streamGetConditional(
                path("todos", query = query),
                TodosPageResponse.serializer(),
                ifNoneMatch = sameRead?.etag,
            ) { TodosPageResponse() }) {
                is StreamGetResult.NotModified -> {
                    val previous = requireNotNull(sameRead)
                    // An answer with no revision may be partial or have raced an update. Its ETag still applies.
                    previous.copy(
                        snapshot = previous.snapshot.withWriteSeq(result.writeSeq),
                        revision = result.revision.takeIf { supportsRevision },
                        etag = result.etag ?: previous.etag,
                    )
                }
                is StreamGetResult.Ok -> CachedTodoList(
                    snapshot = result.value.snapshot().copy(
                        todoWriteSeq = result.writeSeq ?: result.value.todoWriteSeq,
                    ),
                    bounded = bounded,
                    revision = result.revision.takeIf { supportsRevision },
                    etag = result.etag,
                )
            }
        }

        // Most older hubs ignore closed_limit and stream a complete list in the requested representation.
        // A hub that rejects the extra parameter can still serve its original unbounded route.
        return try {
            fetch(bounded = true)
        } catch (failure: HubFailure) {
            val unsupported = failure.status == 501 ||
                (failure.status == 400 && failure.code in setOf("invalid_todo_closed_limit", "todos_pagination_manager_required"))
            if (!unsupported) throw failure
            fetch(bounded = false)
        }
    }

    override suspend fun todos(): List<Todo> = todoList().todos

    // Suppress page-specific manager pins: the list and revision cover every manager.
    override suspend fun todoList(): TodoListSnapshot = withContext(RequestManager("")) {
        todosFetchLock.withLock {
            val supportsRevision = features?.value?.contains(TODO_REVISION_FEATURE) == true
            val cached = cachedTodoList
            val revision = cached?.revision
            if (cached != null && revision != null && supportsRevision) {
                val (current, writeSeq) = isTodoRevisionCurrent(revision)
                if (current) {
                    val snapshot = cached.snapshot.withWriteSeq(writeSeq)
                    if (snapshot !== cached.snapshot) cachedTodoList = cached.copy(snapshot = snapshot)
                    return@withLock snapshot
                }
            }
            val fetched = fetchTodosStreaming(cached, supportsRevision)
            if (fetched.snapshot !== cached?.snapshot) {
                // Each row's manager also routes its mutations and detail reads.
                fetched.snapshot.todos.forEach { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
            }
            cachedTodoList = fetched
            fetched.snapshot
        }
    }

    override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = withContext(RequestManager("")) {
        val (page, _) = streamGet(
            path("todos", query = mapOf("limit" to TODO_CLOSED_LIMIT, "cursor" to cursor.cursor)),
            TodosPageResponse.serializer(),
            extraHeaders = managerHeaders(cursor.manager),
        ) { TodosPageResponse() }
        val rows = page.todos.map { todo ->
            val row = if (todo.manager == null && cursor.manager != null) todo.copy(manager = cursor.manager) else todo
            AssistantManagerChoice.noteItem(listOf("todos", row.id), row.manager)
            row
        }
        val next = page.nextCursor.takeIf { page.hasMore == true && !it.isNullOrBlank() }
        TodoHistoryPage(rows, next)
    }

    override suspend fun todo(id: String): Todo? = withContext(RequestManager("")) {
        val pathSegments = listOf("todos", id)
        val knownManager = AssistantManagerChoice.itemManager(pathSegments)
        val defaultManager = AssistantManagerChoice.current.value.defaultId
        val firstManager = knownManager?.takeUnless { it == defaultManager }
        val managers = if (knownManager != null) {
            listOf(firstManager)
        } else {
            val olderOwners = todosFetchLock.withLock {
                cachedTodoList?.snapshot?.closedCursors.orEmpty().mapNotNull { it.manager }
            }
            listOf(null) + olderOwners.filterNot { it == defaultManager }.distinct()
        }
        var offline: HubFailure? = null
        for (manager in managers) {
            try {
                val (answer, _) = streamGet(
                    path("todos", id),
                    TodoItemRead.serializer(),
                    extraHeaders = managerHeaders(manager),
                ) { TodoItemRead() }
                val row = answer.todo?.takeIf { it.id == id } ?: return@withContext null
                val owner = row.manager ?: manager ?: knownManager
                if (owner != null) AssistantManagerChoice.noteItem(pathSegments, owner)
                return@withContext if (row.manager == owner) row else row.copy(manager = owner)
            } catch (failure: HubFailure) {
                when {
                    failure.status == 404 -> continue
                    failure.status == 503 && failure.code == "assistant_offline" -> offline = failure
                    else -> throw failure
                }
            }
        }
        // An unknown older to-do can be under a different manager than the default.
        // An unavailable candidate leaves the result unconfirmed.
        offline?.let { throw it }
        null
    }

    override suspend fun todoHandoffs(id: String): List<persona.core.contracts.api.TodoContextHandoff> =
        JsonCodec.decodeFromJsonElement<persona.core.contracts.api.TodoHandoffList>(
            callTasksTwin(
                listOf("tasks", id, "handoffs"),
                listOf("todos", id, "handoffs"),
                method = "GET",
                manager = taskOwnerSelector(id),
            ),
        ).handoffs

    override suspend fun requestTodoHandoff(
        id: String,
        request: persona.core.contracts.api.TodoHandoffRequest,
    ): persona.core.contracts.api.TodoContextHandoff {
        val body = JsonCodec.encodeToJsonElement(persona.core.contracts.api.TodoHandoffRequest.serializer(), request)
        try {
            return JsonCodec.decodeFromJsonElement<persona.core.contracts.api.TodoHandoffResponse>(
                // The task twin pluralizes the collection (/tasks/{id}/handoffs); the legacy route stays singular.
                callTasksTwin(
                    listOf("tasks", id, "handoffs"),
                    listOf("todos", id, "handoff"),
                    body = body,
                    slow = true,
                    manager = taskOwnerSelector(id),
                ),
            ).handoff
        } catch (failure: HubFailure) {
            // A start refusal can still return the persisted receipt and its delivery outcome.
            if (!request.preview) {
                val record = failure.body?.let {
                    runCatching { JsonCodec.decodeFromString<persona.core.contracts.api.TodoHandoffResponse>(it).handoff }.getOrNull()
                }
                if (record?.deliveryStatus != null) return record
            }
            throw failure
        }
    }

    // A new to-do is the current assistant's (the client names it on `POST todos`), or the one the caller named for it
    // (a RequestManager: an agent's own assistant when it is linked at once; "" the default's).
    override suspend fun createTodo(title: String, notes: String, due: TodoDue?): Todo =
        createTodo(title, notes, due, repositoryBindings = null)

    override suspend fun createTodo(
        title: String,
        notes: String,
        due: TodoDue?,
        repositoryBindings: CreateRepositoryBindings?,
    ): Todo {
        val named = kotlinx.coroutines.currentCoroutineContext()[persona.core.contracts.api.RequestManager]
        val owner = if (named != null) named.id.ifEmpty { null } else AssistantManagerChoice.current.value.manager
        val made: Todo = JsonCodec.decodeFromJsonElement(call(path("todos"), "POST", buildJsonObject {
            put("title", title)
            put("notes", notes)
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
                null -> Unit
            }
            repositoryBindings?.let { put("repository_bindings", it.toJson()) }
        })["todo"] ?: error("no todo in the answer"))
        return (if (made.manager == null) made.copy(manager = owner) else made)
            .also { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
    }

    private fun managerHeaders(manager: String?): Map<String, String> {
        val clean = manager?.trim().orEmpty()
        return if (clean.isNotEmpty()) mapOf(ManagerHeader to clean) else emptyMap()
    }

    override suspend fun createTodoWithImages(
        title: String,
        notes: String,
        due: TodoDue?,
        images: List<TodoImageUpload>,
        operationId: String?,
    ): Todo {
        if (images.isEmpty()) return createTodo(title, notes, due)
        val named = kotlinx.coroutines.currentCoroutineContext()[persona.core.contracts.api.RequestManager]
        val owner = if (named != null) named.id.ifEmpty { null } else AssistantManagerChoice.current.value.manager
        val headers = buildMap {
            operationId?.trim()?.takeIf(String::isNotEmpty)?.let { put(OP_ID_HEADER, it) }
        }
        val response = call(path("todos"), "POST", buildJsonObject {
            put("title", title)
            put("notes", notes)
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
                null -> Unit
            }
            put("images", JsonCodec.encodeToJsonElement(ListSerializer(TodoImageUpload.serializer()), images))
        }, headers = headers)
        val state = (response["state"] as? JsonPrimitive)?.content
        if (state == "pending" || state == "unknown") {
            throw IllegalStateException("To-do create is unconfirmed")
        }
        val todoElement = response["todo"] ?: throw IllegalStateException("To-do create is unconfirmed")
        val made: Todo = JsonCodec.decodeFromJsonElement(todoElement)
        if (made.id.isBlank()) throw IllegalStateException("To-do create is unconfirmed")
        val persisted = made.images
        val matches = persisted.size == images.size && images.all { wanted ->
            persisted.any { saved -> saved.id == wanted.id && saved.mime == wanted.mime }
        }
        if (!matches) {
            // The owner stamp is only recorded on success below, so the compensating delete must carry the explicit
            // owner resolved from the created record/request rather than the recorded-item selector.
            try {
                callTasksTwin(
                    listOf("tasks", made.id),
                    listOf("todos", made.id),
                    method = "DELETE",
                    manager = made.manager ?: owner,
                )
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                throw TodoImagesNotSavedException(
                    cleanupFailed = true,
                    message = "The hub created a to-do without its images and couldn't remove it.",
                )
            }
            throw TodoImagesNotSavedException(
                cleanupFailed = false,
                message = "The hub didn't save the images.",
            )
        }
        return (if (made.manager == null) made.copy(manager = owner) else made)
            .also { AssistantManagerChoice.noteItem(listOf("todos", it.id), it.manager) }
    }

    override suspend fun todoImageBytes(todoId: String, imageId: String, manager: String?): ByteArray =
        withContext(Dispatchers.IO) {
            val options = TasksRequestOptions(headers = managerHeaders(manager), buffered = false)
            // The image twin serves the identical bytes handler; fall back to /todos only on a provable pre-handler
            // router miss/gate, never on a handler 404 (missing image) which must surface to the caller.
            val prefixes = listOf(
                listOf("tasks", todoId, "images", imageId),
                listOf("todos", todoId, "images", imageId),
            )
            var lastRouterFailure: HubFailure? = null
            for (index in prefixes.indices) {
                try {
                    return@withContext requestWithOptions(
                        path(*prefixes[index].toTypedArray()), "GET", null, options,
                    ).use { response ->
                        if (!response.isSuccessful) throw HubFailure.from(response)
                        val body = response.body ?: throw IOException("Empty todo image response")
                        if (body.contentLength() > MAX_TODO_IMAGE_DOWNLOAD_BYTES ||
                            body.source().request(MAX_TODO_IMAGE_DOWNLOAD_BYTES + 1)
                        ) {
                            throw IOException("Todo image too large")
                        }
                        val bytes = body.source().buffer.readByteArray()
                        if (bytes.isEmpty()) throw IOException("Empty todo image response")
                        bytes
                    }
                } catch (failure: HubFailure) {
                    lastRouterFailure = failure
                    if (index == prefixes.lastIndex || !failure.allowsLegacyTwinRetry()) throw failure
                }
            }
            throw lastRouterFailure ?: IOException("Empty todo image response")
        }

    /**
     * Reads one bounded report body. The explicit empty [RequestManager] suppresses both an ambient manager and any
     * list stamp; only a non-blank [manager] argument adds `X-Persona-Manager`, matching the web report page.
     */
    override suspend fun todoReport(todoId: String, reportId: String, manager: String?): TodoReportContent =
        withContext(Dispatchers.IO + RequestManager("")) {
            val options = TasksRequestOptions(headers = managerHeaders(manager), buffered = false)
            val prefixes = listOf(
                listOf("tasks", todoId, "reports", reportId),
                listOf("todos", todoId, "reports", reportId),
            )
            var lastRouterFailure: HubFailure? = null
            for (index in prefixes.indices) {
                try {
                    return@withContext requestWithOptions(
                        path(*prefixes[index].toTypedArray()), "GET", null, options,
                    ).use { response ->
                        if (!response.isSuccessful) throw HubFailure.from(response)
                        val body = response.body ?: throw IOException("Empty todo report response")
                        currentCoroutineContext().ensureActive()
                        val source = body.source()
                        if (body.contentLength() > MAX_TODO_REPORT_DOWNLOAD_BYTES ||
                            source.request(MAX_TODO_REPORT_DOWNLOAD_BYTES + 1)
                        ) {
                            throw TodoReportTooLargeException()
                        }
                        val bytes = source.buffer.readByteArray()
                        currentCoroutineContext().ensureActive()
                        TodoReportContent(bytes, body.contentType()?.toString().orEmpty())
                    }
                } catch (failure: HubFailure) {
                    lastRouterFailure = failure
                    if (index == prefixes.lastIndex || !failure.allowsLegacyTwinRetry()) throw failure
                }
            }
            throw lastRouterFailure ?: IOException("Empty todo report response")
        }

    override suspend fun todoCausalTrace(todoId: String, manager: String?): TodoCausalTraceResponse? = try {
        val decoded = JsonCodec.decodeFromJsonElement<TodoCausalTraceResponse>(
            call(path("todos", todoId, "trace"), headers = managerHeaders(manager)),
        )
        decoded.copy(
            todoId = decoded.todoId.ifBlank { todoId },
            count = if (decoded.count > 0 || decoded.events.isEmpty()) decoded.count else decoded.events.size,
        )
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        // Older hubs without `/trace` (plain 404) or hubs with `todos_v2` disabled (409) degrade gracefully.
        if (failure.status == 409 || (failure.status == 404 && failure.code != "todo_not_found")) null else throw failure
    }

    override suspend fun todoBoard(manager: String?): TodoBoardRead? = try {
        val headers = managerHeaders(manager)
        val options = TasksRequestOptions(headers = headers, buffered = false)
        withContext(Dispatchers.IO) {
            HttpInboxAssistantTransport.jsonDecodeGate.withPermit {
                currentCoroutineContext().ensureActive()
                requestWithOptions(
                    path("todos", query = mapOf("closed_limit" to TODO_CLOSED_LIMIT)),
                    "GET",
                    null,
                    options,
                ).use { response ->
                    if (!response.isSuccessful) throw HubFailure.from(response)
                    decodeStream(response, TodoBoardRead.serializer()) { TodoBoardRead() }
                }
            }
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        if (failure.status == 404 || failure.status == 409 || failure.status == 501) null else throw failure
    }

    override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            title?.let { put("title", it) }
            notes?.let { put("notes", it) }
            done?.let { put("done", it) }
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoSeen(id: String, seen: Boolean): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id, "seen"), if (seen) "PUT" else "DELETE",
            if (seen) JsonObject(emptyMap()) else null)["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoPlan(id: String, plan: persona.core.contracts.TodoPlan): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", todoPlanBody(plan))["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoAfter(id: String, after: List<String>): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            put("after", JsonArray(after.map(::JsonPrimitive)))
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoDue(id: String, due: TodoDue): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
            }
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun clearTodoDue(id: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            put("due_at", JsonNull)
        })["todo"] ?: error("no todo in the answer")))

    override suspend fun setTodoPriority(id: String, priority: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(call(path("todos", id), "PATCH", buildJsonObject {
            put("priority", priority)
        })["todo"] ?: error("no todo in the answer")))

    /** One to-do's answer comes from its manager unstamped: it keeps the manager its list showed it under. */
    private fun stamped(todo: Todo): Todo =
        if (todo.manager != null) todo else todo.copy(manager = AssistantManagerChoice.itemHeader(listOf("todos", todo.id)))

    override suspend fun deleteTodo(id: String) {
        callTasksTwin(
            listOf("tasks", id),
            listOf("todos", id),
            method = "DELETE",
            manager = taskOwnerSelector(id),
        )
    }

    override suspend fun todoDecisions(todoId: String): List<TodoDecision> =
        JsonCodec.decodeFromJsonElement<TodoDecisionsResponse>(
            callTasksTwin(
                listOf("tasks", todoId, "decisions"),
                listOf("todos", todoId, "decisions"),
                method = "GET",
                manager = taskOwnerSelector(todoId),
                query = mapOf("all" to "1"),
            ),
        ).decisions.orEmpty()

    override suspend fun addTodoDecision(todoId: String, question: String, choice: String, reason: String, supersedesId: String): TodoDecision =
        JsonCodec.decodeFromJsonElement<TodoDecisionResponse>(
            callTasksTwin(
                listOf("tasks", todoId, "decisions"),
                listOf("todos", todoId, "decisions"),
                body = buildJsonObject {
                    put("question", question.trim())
                    put("choice", choice.trim())
                    reason.trim().takeIf { it.isNotEmpty() }?.let { put("reason", it) }
                    supersedesId.takeIf { it.isNotEmpty() }?.let { put("supersedes_id", it) }
                },
                manager = taskOwnerSelector(todoId),
            ),
        ).decision

    override suspend fun todoRepositories(todoId: String): TaskRepositorySet? = try {
        JsonCodec.decodeFromJsonElement(call(path("todos", todoId, "repositories")))
    } catch (failure: HubFailure) {
        if ((failure.status == 404 || failure.status == 405) && failure.code != "task_repositories_not_found") null
        else throw failure
    }

    override suspend fun setTodoRepositories(
        todoId: String,
        expectedRevision: Long,
        expectedCatalogRevision: Long,
        repositories: List<TaskRepositoryInput>,
    ): TaskRepositorySet = JsonCodec.decodeFromJsonElement(
        call(
            path("todos", todoId, "repositories"),
            "PUT",
            buildJsonObject {
                put("expected_revision", expectedRevision)
                put("expected_catalog_revision", expectedCatalogRevision)
                put("repositories", JsonArray(repositories.map(TaskRepositoryInput::toJson)))
            },
        ),
    )

    override suspend fun setTodoRepositoryLinks(
        todoId: String,
        repoId: String,
        expectedRevision: Long,
        links: List<RepositoryLinkInput>,
    ): TaskRepositorySet = JsonCodec.decodeFromJsonElement(
        call(
            path("todos", todoId, "repositories", repoId, "links"),
            "PUT",
            buildJsonObject {
                put("expected_revision", expectedRevision)
                put("links", JsonArray(links.map(RepositoryLinkInput::toJson)))
            },
        ),
    )

    override suspend fun assistantRepositories(): RepositoryCatalog? = try {
        JsonCodec.decodeFromJsonElement(call(path("assistant", "repositories")))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) null else throw failure
    }

    override suspend fun submitTodoDecisionsBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse {
        val body = JsonCodec.encodeToJsonElement(TodoDecisionBatchRequest.serializer(), TodoDecisionBatchRequest(items))
        return JsonCodec.decodeFromJsonElement<TodoDecisionBatchResponse>(
            call(path("todos", "decisions", "batch"), "POST", body),
        )
    }

    override suspend fun todoDecisionGroups(): TodoDecisionGroupsResponse? = try {
        JsonCodec.decodeFromJsonElement<TodoDecisionGroupsResponse>(call(path("todos", "decisions", "groups")))
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (failure: HubFailure) {
        if (failure.kind == HubError.PairingExpired) throw failure
        // Older hubs (404) or hubs with todos_v2 disabled (409 todos_v2_disabled) fall back cleanly to flat queue.
        if (failure.status == 404 || failure.status == 409) null else throw failure
    }

    override suspend fun linkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        callTasksTwin(
            listOf("tasks", todoId, "agents", machineId, sessionId),
            listOf("todos", todoId, "agents", machineId, sessionId),
            method = "PUT",
            body = JsonObject(emptyMap()),
            manager = taskOwnerSelector(todoId),
        )
    }

    override suspend fun unlinkTodoAgent(todoId: String, machineId: String, sessionId: String) {
        callTasksTwin(
            listOf("tasks", todoId, "agents", machineId, sessionId),
            listOf("todos", todoId, "agents", machineId, sessionId),
            method = "DELETE",
            manager = taskOwnerSelector(todoId),
        )
    }

    override suspend fun linkTodoSpace(todoId: String, machineId: String, space: String) {
        callTasksTwin(
            listOf("tasks", todoId, "spaces", machineId, space),
            listOf("todos", todoId, "spaces", machineId, space),
            method = "PUT",
            body = JsonObject(emptyMap()),
            manager = taskOwnerSelector(todoId),
        )
    }

    override suspend fun unlinkTodoSpace(todoId: String, machineId: String, space: String) {
        callTasksTwin(
            listOf("tasks", todoId, "spaces", machineId, space),
            listOf("todos", todoId, "spaces", machineId, space),
            method = "DELETE",
            manager = taskOwnerSelector(todoId),
        )
    }

    private val feedOwners = java.util.concurrent.ConcurrentHashMap<String, String>()
    private val conversationOwners = java.util.concurrent.ConcurrentHashMap<String, String>()

    override fun noteFeedOwner(item: FeedItem, manager: String?) {
        val owner = persona.core.contracts.pushManager(manager)
        feedOwners[item.id] = owner
        conversationOwners[item.conversation] = owner
    }

    private fun feedOwner(conversation: String): String = conversationOwners[conversation]
        ?: AssistantManagerChoice.itemManager(listOf("assistant", "conversations", conversation))
        ?: AssistantManagerChoice.current.value.defaultId

    override suspend fun feed(conversation: String, since: String?): FeedResponse =
        readFeed(conversation, since, null, feedOwner(conversation), paginated = false)

    override fun feedPages(conversation: String): persona.core.contracts.api.FeedPageReader {
        val owner = feedOwner(conversation)
        var snapshotLoaded = false
        return persona.core.contracts.api.FeedPageReader { since, cursor ->
            val skipSnapshot = cursor != null && snapshotLoaded
            readFeed(conversation, since, cursor, owner, paginated = true, skipSnapshot = skipSnapshot).also {
                if (cursor == null) snapshotLoaded = true
            }
        }
    }

    @OptIn(ExperimentalSerializationApi::class)
    private suspend fun readFeed(
        conversation: String,
        since: String?,
        cursor: String?,
        owner: String,
        paginated: Boolean,
        skipSnapshot: Boolean = false,
    ): FeedResponse {
        val query = buildMap {
            if (paginated) put(ManagerQuery, owner)
            if (cursor != null) {
                put("cursor", cursor)
                if (skipSnapshot) put("snapshot", "0")
            } else {
                if (paginated) put("paginate", "1")
                since?.let { put("since", it) }
            }
        }
        // This app clips the feed to its loaded history itself (AssistantLines.lines, earliest), so a read without since
        // gets all of it; a client that does not declare it gets the last day plus open cards (#23048).
        val (response, _) = streamGet(
            path("assistant", "conversations", conversation, "feed", query = query),
            FeedResponse.streamingSerializer(),
            mapOf("X-Persona-Features" to FeedFullFeature),
        ) { FeedResponse() }
        response.items.forEach { feedOwners.putIfAbsent(it.id, owner) }
        conversationOwners.putIfAbsent(conversation, owner)
        return response
    }

    override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = startPlan(id, remember, null)

    override suspend fun startPlan(id: String, remember: Boolean, tasks: List<PlanTask>?): TaskPlan =
        plan(call(path("task-plans", id, "start"), "POST", buildJsonObject {
            tasks?.let { put("tasks", JsonCodec.encodeToJsonElement(ListSerializer(PlanTask.serializer()), it)) }
            put("remember", remember)
        }))

    override suspend fun previewPlanPermissions(
        id: String,
        tasks: List<PlanTask>?,
    ): persona.core.contracts.generated.PlanPermissionReview =
        JsonCodec.decodeFromJsonElement(
            persona.core.contracts.generated.PlanPermissionReview.serializer(),
            call(path("task-plans", id, "permission-preview"), "POST", buildJsonObject {
                tasks?.let { put("tasks", JsonCodec.encodeToJsonElement(ListSerializer(PlanTask.serializer()), it)) }
            }),
        )

    override suspend fun startPlanWithPermissions(
        id: String,
        remember: Boolean,
        tasks: List<PlanTask>?,
        permissions: List<persona.core.contracts.generated.TaskPermissionPreview>,
        startReadyOnly: Boolean,
    ): TaskPlan =
        plan(call(path("task-plans", id, "permission-start"), "POST", buildJsonObject {
            tasks?.let { put("tasks", JsonCodec.encodeToJsonElement(ListSerializer(PlanTask.serializer()), it)) }
            put("remember", remember)
            put("permissions", JsonCodec.encodeToJsonElement(ListSerializer(persona.core.contracts.generated.TaskPermissionPreview.serializer()), permissions))
            if (startReadyOnly) put("start_ready_only", true)
        }))

    override suspend fun dismissPlan(id: String): TaskPlan = plan(call(path("task-plans", id, "dismiss"), "POST", JsonObject(emptyMap())))

    override suspend fun retryTask(todoId: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(callTasksTwin(
            listOf("tasks", todoId, "retry"),
            listOf("todos", todoId, "retry"),
            body = JsonObject(emptyMap()),
            manager = taskOwnerSelector(todoId),
        )["todo"] ?: error("no todo in the answer")))

    override suspend fun retryTaskOnLauncher(todoId: String, launcher: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(callTasksTwin(
            listOf("tasks", todoId, "retry"),
            listOf("todos", todoId, "retry"),
            body = buildJsonObject {
                put("launcher", launcher)
            },
            manager = taskOwnerSelector(todoId),
        )["todo"] ?: error("no todo in the answer")))

    override suspend fun hotSwapRolePipeline(todoId: String, manager: String?, role: String, reason: String?) {
        callTasksTwin(
            listOf("tasks", todoId, "pipeline", "hot-swap"),
            listOf("todos", todoId, "pipeline", "hot-swap"),
            body = buildJsonObject {
                put("role", role)
                if (!reason.isNullOrBlank()) put("reason", reason)
            },
            manager = manager?.takeIf(String::isNotBlank) ?: taskOwnerSelector(todoId),
        )
    }

    override suspend fun answerTaskStart(todoId: String, choice: String): Todo =
        stamped(JsonCodec.decodeFromJsonElement(callTasksTwin(
            listOf("tasks", todoId, "start", "answer"),
            listOf("todos", todoId, "start", "answer"),
            body = buildJsonObject {
                put("choice", choice)
            },
            slow = true,
            manager = taskOwnerSelector(todoId),
        )["todo"] ?: error("no todo in the answer")))

    override suspend fun checkTaskWatch(todoId: String, parkAt: String) {
        controlTaskWatch(todoId, "check", parkAt)
    }

    override suspend fun stopTaskWatch(todoId: String, parkAt: String) {
        controlTaskWatch(todoId, "stop", parkAt)
    }

    private suspend fun controlTaskWatch(todoId: String, action: String, parkAt: String) {
        try {
            callTasksTwin(
                listOf("tasks", todoId, "watch", action),
                listOf("todos", todoId, "watch", action),
                method = "POST",
                body = buildJsonObject {
                    put("park_at", parkAt)
                },
                manager = taskOwnerSelector(todoId),
            )
        } catch (failure: HubFailure) {
            if (failure.isUnsupportedTaskRoute()) {
                throw persona.core.contracts.api.TaskWatchUnsupportedException()
            }
            throw failure
        }
    }

    override suspend fun acceptTask(todoId: String, askedAt: String) {
        acceptTaskWithDelivery(todoId, askedAt)
    }

    override suspend fun acceptTaskWithDelivery(
        todoId: String,
        askedAt: String,
    ): persona.core.contracts.api.TaskAnswerOutcome {
        val response = callTasksTwin(
            listOf("tasks", todoId, "accept"),
            listOf("todos", todoId, "accept"),
            body = buildJsonObject { put("asked_at", askedAt) },
            manager = taskOwnerSelector(todoId),
        )
        return parseAnswerOutcome(response)
    }

    override suspend fun acceptVerifications(
        conversation: String,
        items: List<persona.core.contracts.api.AcceptVerificationItem>,
    ): persona.core.contracts.api.AcceptVerificationsResponse {
        val normalized = items.map { item ->
            persona.core.contracts.api.AcceptVerificationItem(
                todoId = item.todoId.trim(),
                askedAt = item.askedAt?.trim()?.takeIf(String::isNotEmpty),
            )
        }
        val body = JsonCodec.encodeToJsonElement(
            persona.core.contracts.api.AcceptVerificationsRequest.serializer(),
            persona.core.contracts.api.AcceptVerificationsRequest(
                conversation = conversation.trim(),
                items = normalized,
            ),
        )
        return try {
            JsonCodec.decodeFromJsonElement(
                persona.core.contracts.api.AcceptVerificationsResponse.serializer(),
                callTasksTwin(
                    listOf("tasks", "accept-verifications"),
                    listOf("todos", "accept-verifications"),
                    method = "POST",
                    body = body,
                    slow = true,
                    manager = conversationOwnerSelector(conversation),
                ),
            )
        } catch (failure: HubFailure) {
            if (failure.isUnsupportedTaskRoute()) {
                throw persona.core.contracts.api.AcceptVerificationsUnsupportedException()
            }
            throw failure
        }
    }

    override suspend fun answerTask(todoId: String, askedAt: String, answer: persona.core.contracts.api.AskAnswer) {
        answerTaskWithDelivery(todoId, askedAt, answer)
    }

    override suspend fun answerTaskWithDelivery(
        todoId: String,
        askedAt: String,
        answer: persona.core.contracts.api.AskAnswer,
    ): persona.core.contracts.api.TaskAnswerDelivery =
        answerTaskWithOutcome(todoId, askedAt, answer).delivery

    override suspend fun answerTaskWithOutcome(
        todoId: String,
        askedAt: String,
        answer: persona.core.contracts.api.AskAnswer,
    ): persona.core.contracts.api.TaskAnswerOutcome {
        val response = callTasksTwin(
            listOf("tasks", todoId, "accept"),
            listOf("todos", todoId, "accept"),
            body = buildJsonObject {
                put("asked_at", askedAt)
                when (answer) {
                    is persona.core.contracts.api.AskAnswer.Option -> {
                        put("option", answer.label)
                        answer.executionMode?.takeIf(String::isNotBlank)?.let { put("execution_mode", it) }
                        answer.executionRevision?.takeIf(String::isNotBlank)?.let { put("execution_revision", it) }
                    }
                    is persona.core.contracts.api.AskAnswer.Response -> put("response", answer.code)
                }
            },
            manager = taskOwnerSelector(todoId),
        )
        return parseAnswerOutcome(response)
    }

    private fun parseAnswerOutcome(response: JsonObject): persona.core.contracts.api.TaskAnswerOutcome {
        val delivered = (response["delivered"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        val deliveryRef = (response["delivery_ref"] as? JsonPrimitive)?.takeIf { it.isString && it.content.isNotBlank() }?.content
        return persona.core.contracts.api.TaskAnswerOutcome(
            delivery = persona.core.contracts.api.TaskAnswerDelivery.fromWire(delivered),
            deliveryRef = deliveryRef,
        )
    }

    override suspend fun answerAsk(
        todoId: String,
        askId: String,
        answer: persona.core.contracts.generated.TodoAskAnswer,
        operationId: String?,
    ): persona.core.contracts.generated.TodoAskAnswered {
        require(askId.isNotBlank())
        val headers = buildMap {
            operationId?.trim()?.takeIf(String::isNotEmpty)?.let { put(OP_ID_HEADER, it) }
        }
        val body = JsonCodec.encodeToJsonElement(persona.core.contracts.generated.TodoAskAnswer.serializer(), answer)
        return JsonCodec.decodeFromJsonElement(
            persona.core.contracts.generated.TodoAskAnswered.serializer(),
            callTasksTwin(
                listOf("tasks", todoId, "asks", askId, "answer"),
                listOf("todos", todoId, "asks", askId, "answer"),
                body = body,
                slow = true,
                headers = headers,
                manager = taskOwnerSelector(todoId),
            ),
        )
    }

    override suspend fun markLaterHandled(questionId: String) {
        call(path("later", questionId, "handled"), "POST", JsonObject(emptyMap()))
    }

    override suspend fun ruleAlways(suggestionId: String): persona.core.contracts.RuleSuggestionMade =
        JsonCodec.decodeFromJsonElement(call(path("assistant", "rule-suggestions", suggestionId, "always"), "POST", JsonObject(emptyMap())))

    override suspend fun ruleNotNow(suggestionId: String) {
        call(path("assistant", "rule-suggestions", suggestionId, "not-now"), "POST", JsonObject(emptyMap()))
    }

    override suspend fun removeTask(todoId: String) {
        deleteTodo(todoId)
    }

    override suspend fun route(conversation: String, todoId: String, text: String): FeedItem =
        routeWithDelivery(conversation, todoId, text).item

    override suspend fun routeWithDelivery(
        conversation: String,
        todoId: String,
        text: String,
        askedAt: String?,
        operationId: String?,
    ): persona.core.contracts.api.RoutedAnswerResult {
        val headers = buildMap {
            operationId?.trim()?.takeIf(String::isNotEmpty)?.let { put(OP_ID_HEADER, it) }
        }
        val response = call(
            path = path("assistant", "conversations", conversation, "route"),
            method = "POST",
            body = buildJsonObject {
                put("todo_id", todoId)
                put("text", text)
                askedAt?.trim()?.takeIf(String::isNotEmpty)?.let { put("asked_at", it) }
            },
            headers = headers,
        )
        val outcome = parseAnswerOutcome(response)
        return persona.core.contracts.api.RoutedAnswerResult(
            item = item(response),
            delivery = outcome.delivery,
            deliveryRef = outcome.deliveryRef,
        )
    }

    override suspend fun today(conversation: String): FeedItem =
        item(call(path("assistant", "conversations", conversation, "today"), "POST", JsonObject(emptyMap())))

    override suspend fun mainConversation(): String? =
        (call(path("assistant"))["main"] as? kotlinx.serialization.json.JsonPrimitive)?.content?.takeIf(String::isNotBlank)

    override suspend fun inboxReply(itemId: String, text: String, card: String?) {
        call(path("inbox", itemId, "reply"), "POST", buildJsonObject { put("text", text); card?.let { put("card", it) } })
    }

    override suspend fun dismissMessage(cardId: String, draft: String): persona.core.contracts.api.MessageDraftDismissal {
        val owner = feedOwners[cardId] ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
        feedOwners[cardId] = owner
        val response = call(path("assistant", "feed", cardId, "dismiss", query = mapOf("manager" to owner)), "POST", buildJsonObject { put("draft", draft) })
        val token = (response["dismissal_id"] as? kotlinx.serialization.json.JsonPrimitive)?.content?.takeIf(String::isNotBlank)
            ?: error("no dismissal token in the answer")
        return persona.core.contracts.api.MessageDraftDismissal(item(response), token)
    }

    override suspend fun undoDismissMessage(cardId: String, dismissalId: String): FeedItem =
        item(call(path("assistant", "feed", cardId, "undo-dismiss", query = mapOf("manager" to
            (feedOwners[cardId] ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER))), "POST", buildJsonObject { put("dismissal_id", dismissalId) }))

    override suspend fun viewAction(conversation: String, key: String, input: ExtensionViewActionInput): AssistantViewAnswer =
        cardCall(path("assistant", "conversations", conversation, "views", key, "actions"),
            JsonCodec.encodeToJsonElement(ExtensionViewActionInput.serializer(), input))

    override suspend fun viewHtmlAction(conversation: String, key: String, input: ExtensionAssistantHTMLActionInput): AssistantViewAnswer =
        cardCall(path("assistant", "conversations", conversation, "views", key, "html-actions"),
            JsonCodec.encodeToJsonElement(ExtensionAssistantHTMLActionInput.serializer(), input))

    /**
     * A card's action: the recorded answer, an accepted non-locking response (`{"ok": true}`), an HTML page's checked
     * link, or one of the two card-state 409s (`already_answered`, `view_changed`) with what their body carries.
     * Any other refusal (e.g. `409 task_started`, `503 hand_off_failed`) is thrown as [HubFailure].
     */
    private suspend fun cardCall(path: String, body: JsonElement): AssistantViewAnswer {
        val o = try { call(path, "POST", body) } catch (failure: HubFailure) {
            if (failure.status != 409) throw failure
            val error = failure.body?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
            return when (failure.code) {
                "already_answered" -> AssistantViewAnswer.AlreadyAnswered(
                    error?.get("action")?.let { runCatching { JsonCodec.decodeFromJsonElement(ExtensionViewAction.serializer(), it) }.getOrNull() })
                // view_changed, or an older hub's plain conflict for the same version check.
                "view_changed", "conflict", null -> {
                    val changed = error?.let { runCatching { JsonCodec.decodeFromJsonElement(ExtensionViewChangedError.serializer(), it) }.getOrNull() }
                    AssistantViewAnswer.ViewChanged(changed?.version?.takeIf { it > 0 }, changed?.view)
                }
                else -> throw failure
            }
        }
        if (o["open"] != null) {
            val open = JsonCodec.decodeFromJsonElement(ExtensionAssistantHTMLOpenResult.serializer(), o)
            if (open.open.isEmpty() || open.version <= 0) error("no checked link in the answer")
            return AssistantViewAnswer.Open(open.open, open.version)
        }
        o["action"]?.let { action ->
            return AssistantViewAnswer.Recorded(JsonCodec.decodeFromJsonElement(ExtensionViewAction.serializer(), action))
        }
        if ((o["ok"] as? JsonPrimitive)?.booleanOrNull == true) return AssistantViewAnswer.Handled
        error("no action in the answer")
    }

    private fun plan(o: JsonObject): TaskPlan = JsonCodec.decodeFromJsonElement(o["plan"] ?: error("no plan in the answer"))
    private fun item(o: JsonObject): FeedItem = JsonCodec.decodeFromJsonElement(o["item"] ?: error("no item in the answer"))
}

/** The PATCH body of a to-do's plan (#4636), as iOS `TodoPlanChange` encodes it: every field sent, null clears. */
internal fun todoPlanBody(plan: persona.core.contracts.TodoPlan) = buildJsonObject {
    when (val due = plan.due) {
        null -> put("due_at", JsonNull)
        is TodoDue.At -> put("due_at", due.at.toString())
        is TodoDue.Day -> put("due_date", due.day.toString())
    }
    put("remind_at", plan.remindAt?.toString()?.let(::JsonPrimitive) ?: JsonNull)
    put("priority", plan.priority)
}
