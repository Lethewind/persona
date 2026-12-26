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
import persona.core.contracts.TodoDecisionBatchResult
import persona.core.contracts.TodoDecisionResponse
import persona.core.contracts.TodoDecisionsResponse
import persona.core.contracts.TodoDue
import persona.core.contracts.TodoImageUpload
import persona.core.contracts.TodoItemRead
import persona.core.contracts.TodoImagesNotSavedException
import java.io.IOException
import persona.core.contracts.generated.TodoDecisionGroupsResponse
import persona.core.contracts.TodosPageResponse
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantViewAnswer
import persona.core.contracts.api.CreateRepositoryBindings
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.PersonalTodosModule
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
internal const val TASKS_REVISION_HEADER = "X-Persona-Tasks-Revision"
internal const val TASKS_OWNER_ROWS_HEADER = "X-Persona-Tasks-Owner-Rows"
internal const val TASK_OWNER_ROWS_HEADER_SINGULAR = "X-Persona-Task-Owner-Rows"
internal const val TASK_OWNER_ROWS_INCLUDE = "owner_rows"
internal const val TASK_PAGE_LIMIT = "100"
private const val TODO_WRITE_SEQ_HEADER = "X-Persona-Todo-Write-Seq"
private const val TODO_CLOSED_LIMIT = "50"
private const val MAX_BOUNDED_DETAIL_ENRICHMENT = 10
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
internal const val ROUTER_NOT_FOUND_CODE = "not_found"
internal const val ROUTER_METHOD_NOT_ALLOWED_CODE = "method_not_allowed"

internal val ROUTER_STANDARD_NOT_FOUND_MESSAGES = setOf(
    "Not Found",
    "not found",
    "404 page not found",
    "The requested resource was not found.",
    "\u627e\u4e0d\u5230\u8bf7\u6c42\u7684\u5185\u5bb9\u3002", // i18n-ignore: hub router zh-Hans standard status body
    "\u8981\u6c42\u3055\u308c\u305f\u5185\u5bb9\u304c\u898b\u3064\u304b\u308a\u307e\u305b\u3093\u3002", // i18n-ignore: hub router ja standard status body
)

/** ServeMux's raw `http.StatusText(405)` body, which the unwrapped fallback writes verbatim before any handler. */
internal const val ROUTER_PLAIN_METHOD_NOT_ALLOWED = "Method Not Allowed"

internal val ROUTER_STANDARD_METHOD_NOT_ALLOWED_MESSAGES = setOf(
    ROUTER_PLAIN_METHOD_NOT_ALLOWED,
    "This operation is not supported.",
    "\u5f53\u524d\u64cd\u4f5c\u4e0d\u53d7\u652f\u6301\u3002", // i18n-ignore: hub router zh-Hans standard 405 body
    "\u3053\u306e\u64cd\u4f5c\u306f\u30b5\u30dd\u30fc\u30c8\u3055\u308c\u3066\u3044\u307e\u305b\u3093\u3002", // i18n-ignore: hub router ja standard 405 body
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
    @Volatile private var cachedTodoList: CachedTodoList? = null
    /** Core tasks whose detail has been read, with the `updated_at` it was read at. */
    private val detailRevisions = java.util.concurrent.ConcurrentHashMap<String, String>()
    private val taskDomains = java.util.concurrent.ConcurrentHashMap<String, TaskDomain>()
    private val knownTodos = java.util.concurrent.ConcurrentHashMap<String, Todo>()

    private enum class TaskDomain { TASK, PERSONAL, LEGACY }

    private data class CachedTodoList(
        val snapshot: TodoListSnapshot,
        val bounded: Boolean,
        val revision: String?,
        val etag: String?,
        val core: Boolean = false,
        val singleActivePage: List<CoreTaskRowWire>? = null,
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
        legacyBody: JsonElement? = body,
        slow: Boolean = false,
        headers: Map<String, String> = emptyMap(),
        manager: String? = null,
        query: Map<String, String> = emptyMap(),
    ): JsonObject {
        val possibleTaskId = newSegments.getOrNull(1)
        if (newSegments.firstOrNull() == "tasks" && possibleTaskId != null &&
            (taskDomains[possibleTaskId] == TaskDomain.PERSONAL || knownTodos[possibleTaskId]?.itemType == "personal")
        ) {
            throw UnsupportedOperationException("This operation is only available for tasks")
        }
        val scopedHeaders = if (manager.isNullOrBlank()) headers else headers + managerHeaders(manager)
        val execute: suspend () -> JsonObject = {
            try {
                call(path(*newSegments.toTypedArray(), query = query), method, body, slow, scopedHeaders)
            } catch (failure: HubFailure) {
                if (!failure.allowsLegacyTwinRetry()) throw failure
                call(path(*legacySegments.toTypedArray(), query = query), method, legacyBody, slow, scopedHeaders)
            }
        }
        return if (manager.isNullOrBlank()) execute() else withContext(RequestManager(manager)) { execute() }
    }

    /**
     * Whether a 404 is provably from the router before any handler ran. An uncoded answer must carry the router's
     * exact standard status text (including ServeMux's plain "404 page not found"); a coded answer must use the generic
     * [ROUTER_NOT_FOUND_CODE] and that same standard text. A handler's bare `not_found` with a domain sentence is
     * excluded, so it never replays.
     */
    private fun HubFailure.isRouterRouteMissing(): Boolean {
        if (status != 404) return false
        val standardMessage = message.trim() in ROUTER_STANDARD_NOT_FOUND_MESSAGES ||
            body?.trim().orEmpty() in ROUTER_STANDARD_NOT_FOUND_MESSAGES
        if (code.isNullOrEmpty()) return standardMessage
        return code == ROUTER_NOT_FOUND_CODE && standardMessage
    }

    /**
     * Whether a 405 is provably from ServeMux's method mismatch before any handler ran. Two wire shapes qualify:
     * the unwrapped plain-text fallback (no JSON code and the exact standard "Method Not Allowed" body) and the
     * `jsonRouteErrors` JSON answer (generic [ROUTER_METHOD_NOT_ALLOWED_CODE] plus the exact standard status text or
     * its `Accept-Language` translation). A handler 405 - a business code, or `method_not_allowed` with a domain
     * sentence such as "accept verifications are disabled" - matches neither and is never replayed.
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
     * `*UnsupportedException` mappings). A handler business miss - a domain code or a generic code with a domain
     * message - is not route absence and propagates with its real words. 501 is the older "not implemented" answer.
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
        val ownerRows: Boolean

        data class NotModified(
            val revision: String?,
            val etag: String?,
            val writeSeq: Long? = null,
            override val ownerRows: Boolean = false,
        ) : StreamGetResult<Nothing>

        data class Ok<T>(
            val value: T,
            val revision: String?,
            val etag: String?,
            val writeSeq: Long? = null,
            override val ownerRows: Boolean = false,
        ) : StreamGetResult<T>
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
        revisionHeader: String = TODO_REVISION_HEADER,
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
                val revision = response.header(revisionHeader)?.takeIf(String::isNotBlank)
                val writeSeq = response.header(TODO_WRITE_SEQ_HEADER)?.toLongOrNull()
                val etag = response.header("ETag")?.takeIf(String::isNotBlank)
                val ownerRows = response.header(TASKS_OWNER_ROWS_HEADER) == "1" ||
                    response.header(TASK_OWNER_ROWS_HEADER_SINGULAR) == "1"
                if (response.code == 304 && ifNoneMatch != null) {
                    return@withPermit StreamGetResult.NotModified(revision, etag, writeSeq, ownerRows)
                }
                if (!response.isSuccessful) throw HubFailure.from(response)
                StreamGetResult.Ok(decodeStream(response, deserializer, empty), revision, etag, writeSeq, ownerRows)
            }
        }
    }

    private suspend fun <T> streamGet(
        path: String,
        deserializer: DeserializationStrategy<T>,
        extraHeaders: Map<String, String> = emptyMap(),
        revisionHeader: String = TODO_REVISION_HEADER,
        empty: () -> T,
    ): Pair<T, String?> = when (
        val result = streamGetConditional(
            path, deserializer, null, extraHeaders, revisionHeader = revisionHeader, empty = empty,
        )
    ) {
        is StreamGetResult.Ok -> result.value to result.revision
        is StreamGetResult.NotModified -> error("Unexpected 304 without If-None-Match")
    }

    private suspend fun isRevisionCurrent(revision: String, core: Boolean): Pair<Boolean, Long?> = withContext(Dispatchers.IO) {
        try {
            val segments = if (core) listOf("tasks", "revision") else listOf("todos", "revision")
            requestWithOptions(
                path(*segments.toTypedArray()),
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

    private fun legacyTodoPath(vararg suffix: String, query: Map<String, String> = emptyMap()): String =
        path(*(listOf("todos") + suffix.toList()).toTypedArray(), query = query)

    private suspend fun fetchLegacyTodosStreaming(cached: CachedTodoList?, supportsRevision: Boolean): CachedTodoList {
        suspend fun fetch(bounded: Boolean): CachedTodoList {
            val sameRead = cached?.takeIf { it.bounded == bounded && !it.core }
            val query = if (bounded) mapOf("closed_limit" to TODO_CLOSED_LIMIT) else emptyMap()
            return when (val result = streamGetConditional(
                legacyTodoPath(query = query),
                TodosPageResponse.serializer(),
                ifNoneMatch = sameRead?.etag,
            ) { TodosPageResponse() }) {
                is StreamGetResult.NotModified -> {
                    val previous = requireNotNull(sameRead)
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
                    core = false,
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

    private sealed interface CoreTaskFetch {
        data class Pages(
            val rows: List<CoreTaskRowWire>,
            val revision: String?,
            val etag: String?,
            val singleActivePage: List<CoreTaskRowWire>?,
            val historyCursor: String? = null,
        ) : CoreTaskFetch

        /** An N-1 manager ignored `include=owner_rows`, so the complete legacy ledger is required. */
        data object UseLegacy : CoreTaskFetch
    }

    private fun coreListQuery(
        cursor: String?,
        filter: String? = "active",
        limit: String = TASK_PAGE_LIMIT,
    ): Map<String, String> = buildMap {
        put("include", TASK_OWNER_ROWS_INCLUDE)
        put("limit", limit)
        if (filter != null) put("filter", filter)
        if (!cursor.isNullOrBlank()) put("cursor", cursor)
    }

    private suspend fun fetchCoreTodoPages(cached: CachedTodoList?): CoreTaskFetch {
        val previous = cached?.takeIf { it.core }
        var cursor: String? = null
        var first = true
        val rows = ArrayList<CoreTaskRowWire>()
        var revision: String? = null
        var etag: String? = null
        var singleActivePage: List<CoreTaskRowWire>? = null
        val visited = HashSet<String>()
        while (true) {
            val pageCursor = cursor
            val result = streamGetConditional(
                path("tasks", query = coreListQuery(pageCursor)),
                CoreTaskPageWire.serializer(),
                ifNoneMatch = if (first && previous?.singleActivePage != null) previous.etag else null,
                revisionHeader = TASKS_REVISION_HEADER,
            ) { CoreTaskPageWire() }
            if (!result.ownerRows) return CoreTaskFetch.UseLegacy
            if (result is StreamGetResult.NotModified) {
                // This ETag covers only the active page. A closed task's seen_at can change on
                // another device without changing any active row or count.
                singleActivePage = requireNotNull(previous?.singleActivePage)
                rows += singleActivePage
                revision = result.revision
                etag = result.etag ?: previous.etag
                break
            }
            val ok = result as StreamGetResult.Ok<CoreTaskPageWire>
            val next = ok.value.nextCursor?.takeIf { it.isNotBlank() }
            if (first) {
                revision = ok.revision
                etag = ok.etag
                if (next == null) singleActivePage = ok.value.tasks
            }
            rows += ok.value.tasks
            if (next == null) break
            if (!visited.add(next) || next == pageCursor) {
                throw HubFailure(HubError.Protocol, message = "Repeated task page cursor")
            }
            cursor = next
            first = false
        }
        // Match the legacy list's bounded closed window. Its continuation is a global, manager-less keyset cursor;
        // todoHistory replays the same filter, owner-rows opt-in and page size when the owner asks for older rows.
        val closedResult = streamGetConditional(
            path("tasks", query = coreListQuery(null, filter = "closed", limit = TODO_CLOSED_LIMIT)),
            CoreTaskPageWire.serializer(),
            revisionHeader = TASKS_REVISION_HEADER,
        ) { CoreTaskPageWire() }
        if (!closedResult.ownerRows) return CoreTaskFetch.UseLegacy
        val closed = closedResult as? StreamGetResult.Ok<CoreTaskPageWire>
            ?: return CoreTaskFetch.UseLegacy
        rows += closed.value.tasks
        return CoreTaskFetch.Pages(
            rows = rows,
            historyCursor = closed.value.nextCursor?.takeIf { it.isNotBlank() },
            revision = revision,
            etag = etag,
            singleActivePage = singleActivePage,
        )
    }

    private data class PersonalTarget(val manager: String?, val stamp: String?)

    private fun personalTargets(cached: CachedTodoList?): List<PersonalTarget> {
        val roster = AssistantManagerChoice.roster()
        if (roster != null) {
            val entries = roster.installed.filter { entry ->
                val features = entry.moduleFeatures
                features == null || PersonalTodosModule.FEATURE in features
            }
            if (entries.isEmpty()) {
                // A roster that explicitly reports every installed manager as module-off is an empty Personal read,
                // not an unknown one. An empty/unusable roster keeps the unscoped default attempt below.
                if (roster.installed.isNotEmpty()) return emptyList()
            } else {
                return entries.map { entry ->
                    val isDefault = entry.id == roster.defaultManagerId
                    PersonalTarget(
                        manager = entry.id,
                        stamp = entry.id.takeUnless { isDefault && !roster.isMulti },
                    )
                }
            }
        }
        val defaultId = AssistantManagerChoice.current.value.defaultId.ifBlank { ManagerRoster.ASSISTANT_MANAGER }
        val selected = AssistantManagerChoice.current.value.manager
        val knownOwners = cached?.snapshot?.todos.orEmpty().mapNotNull { it.manager?.takeIf(String::isNotBlank) }.toSet()
        if (knownOwners.isEmpty() && selected == null && defaultId == ManagerRoster.ASSISTANT_MANAGER) {
            return listOf(PersonalTarget(null, null))
        }
        return (knownOwners + defaultId + selected.orEmpty()).filter { it.isNotBlank() }.distinct().map { id ->
            PersonalTarget(id, id.takeUnless { it == defaultId && knownOwners.size <= 1 && selected == null })
        }
    }

    private data class PersonalRead(
        val todos: List<Todo>,
        val due: TodoBoardDue?,
        val dueByManager: Map<String, TodoBoardDue>,
        val servedManagers: Set<String>,
    )

    private fun defaultManagerId(): String =
        AssistantManagerChoice.current.value.defaultId.ifBlank { ManagerRoster.ASSISTANT_MANAGER }

    private fun personalOwnerKey(manager: String?): String =
        manager?.takeIf(String::isNotBlank) ?: defaultManagerId()

    private suspend fun callForManager(
        manager: String?,
        path: String,
        method: String = "GET",
        body: JsonElement? = null,
        headers: Map<String, String> = emptyMap(),
    ): JsonObject {
        val scopedHeaders = headers + managerHeaders(manager)
        val execute: suspend () -> JsonObject = { call(path, method, body, headers = scopedHeaders) }
        return if (manager.isNullOrBlank()) execute() else withContext(RequestManager(manager)) { execute() }
    }

    private suspend fun fetchPersonalTodos(cached: CachedTodoList?): PersonalRead {
        val rows = ArrayList<Todo>()
        var due: TodoBoardDue? = null
        val byManager = LinkedHashMap<String, TodoBoardDue>()
        val servedManagers = HashSet<String>()
        for (target in personalTargets(cached)) {
            val response = try {
                callForManager(
                    target.manager,
                    path("modules", PersonalTodosModule.ID, "items"),
                )
            } catch (failure: HubFailure) {
                // A missing/disabled module is an explicit Core-only mode. 403, timeouts, 5xx and business failures
                // propagate: swallowing them would replace the previous Personal rows with an empty list.
                if (failure.isUnsupportedTaskRoute()) continue
                throw failure
            }
            val items = when (val value = response["items"]) {
                null -> JsonArray(emptyList())
                is JsonArray -> value
                else -> throw HubFailure(HubError.Protocol)
            }
            servedManagers += personalOwnerKey(target.manager)
            for (element in items) {
                val row = try {
                    personalTodoFromJson(element, target.stamp)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (error: Exception) {
                    throw HubFailure(HubError.Protocol, cause = error)
                } ?: continue
                rows += rememberTodo(
                    row,
                    TaskDomain.PERSONAL,
                    target.stamp ?: row.manager,
                    routeManager = target.manager ?: target.stamp ?: row.manager,
                )
            }
            val pageDue = response["due"]?.let { value ->
                try {
                    JsonCodec.decodeFromJsonElement<TodoBoardDue>(value)
                } catch (cancelled: CancellationException) {
                    throw cancelled
                } catch (_: Exception) {
                    null
                }
            }
            if (pageDue != null) {
                val boardManager = personalOwnerKey(target.manager)
                due = mergeTodoDue(due, pageDue)
                byManager[boardManager] = mergeTodoDue(byManager[boardManager], pageDue)!!
            }
        }
        return PersonalRead(rows.distinctBy { it.id }, due, byManager, servedManagers)
    }

    private fun rememberTodo(
        row: Todo,
        domain: TaskDomain,
        owner: String? = row.manager,
        routeManager: String? = owner,
    ): Todo {
        val stamped = if (!owner.isNullOrBlank() && row.manager != owner) row.copy(manager = owner) else row
        if (stamped.id.isNotBlank()) {
            taskDomains[stamped.id] = domain
            knownTodos[stamped.id] = stamped
            if (routeManager != null || AssistantManagerChoice.itemManager(listOf("todos", stamped.id)) == null) {
                AssistantManagerChoice.noteItem(listOf("todos", stamped.id), routeManager)
            }
        }
        return stamped
    }

    private fun rememberDetail(row: Todo, owner: String?): Todo {
        val remembered = rememberTodo(row, TaskDomain.TASK, owner)
        detailRevisions[remembered.id] = remembered.updatedAt.orEmpty()
        return remembered
    }

    /** An unchanged list answers from [cachedTodoList], which must not put the narrow row back over a read detail. */
    private suspend fun cacheDetail(row: Todo) = todosFetchLock.withLock {
        val cached = cachedTodoList?.takeIf { it.core } ?: return@withLock
        if (cached.snapshot.todos.none { it.id == row.id }) return@withLock
        val rows = cached.snapshot.todos.map { if (it.id == row.id) row else it }
        cachedTodoList = cached.copy(snapshot = cached.snapshot.copy(todos = rows, counts = rows.dualDomainCounts()))
    }

    override fun todoNeedsDetail(todo: Todo): Boolean {
        // Personal and legacy rows arrive whole. A row from the disk cache has no recorded domain yet.
        val domain = taskDomains[todo.id]
        if (domain == TaskDomain.PERSONAL || domain == TaskDomain.LEGACY) return false
        if (todo.itemType != "task" || cachedTodoList?.core == false) return false
        return detailRevisions[todo.id] != todo.updatedAt.orEmpty()
    }

    private suspend fun readBoundedCoreDetail(id: String, manager: String?, previous: Todo?): Todo? {
        return try {
            val response = callForManager(manager, path("tasks", id))
            val raw = response["task"] as? JsonObject ?: return null
            val merged = mergeCoreTaskDetail(previous, raw, manager)?.takeIf { it.id == id } ?: return null
            rememberDetail(merged, manager ?: merged.manager)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.kind == HubError.PairingExpired) throw failure
            null
        } catch (_: Exception) {
            null
        }
    }

    private suspend fun mergeCoreRows(rows: List<CoreTaskRowWire>, previous: CachedTodoList?): List<Todo> {
        val merged = ArrayList<Todo>(rows.size)
        var detailReads = 0
        for (row in rows) {
            val old = knownTodos[row.id] ?: previous?.snapshot?.todos?.firstOrNull { it.id == row.id }
            val owner = row.manager ?: old?.manager
            var next = row.mergeInto(old, owner)
            if (detailReads < MAX_BOUNDED_DETAIL_ENRICHMENT && row.needsBoundedDetail(old, detailRevisions.containsKey(row.id))) {
                detailReads++
                readBoundedCoreDetail(row.id, owner, old)?.let {
                    next = it
                }
            }
            merged += rememberTodo(next, TaskDomain.TASK, owner)
        }
        return merged
    }

    private fun coreSnapshot(
        coreRows: List<Todo>,
        personal: PersonalRead,
        previous: CachedTodoList?,
        nextCursor: String?,
        writeSeq: Long?,
    ): TodoListSnapshot {
        val coreIds = coreRows.mapTo(HashSet()) { it.id }
        val previousPersonal = previous?.snapshot?.todos.orEmpty().filter { row ->
            taskDomains[row.id] == TaskDomain.PERSONAL || row.itemType == "personal"
        }
        // A manager whose optional module was absent/off, or which was not enumerated, keeps its last rows. A
        // successful response for that manager is authoritative and replaces its previous set.
        val retainedPersonal = previousPersonal.filter { row ->
            personalOwnerKey(row.manager) !in personal.servedManagers
        }
        val personalRows = (retainedPersonal + personal.todos).distinctBy { it.id }
        val rows = coreRows + personalRows.filterNot { it.id in coreIds }
        val cursors = nextCursor?.takeIf(String::isNotBlank)?.let { listOf(TodoHistoryCursor(null, it)) }.orEmpty()
        val previousBoard = previous?.snapshot?.board
        val previousBoards = previous?.snapshot?.boardsByManager
        var mergedDue = personal.due
        if (previousBoards != null) {
            for ((manager, projection) in previousBoards) {
                if (manager !in personal.servedManagers) {
                    mergedDue = mergeTodoDue(mergedDue, projection.due)
                }
            }
        } else if (personal.servedManagers.isEmpty()) {
            mergedDue = previousBoard?.due
        }
        val board = when {
            previousBoard != null || mergedDue != null -> (previousBoard ?: TodoBoardProjection()).copy(due = mergedDue)
            else -> null
        }
        val boards = LinkedHashMap<String, TodoBoardProjection>()
        previousBoards?.forEach { (manager, projection) ->
            boards[manager] = if (manager in personal.servedManagers) {
                projection.copy(due = personal.dueByManager[manager])
            } else {
                projection
            }
        }
        personal.dueByManager.forEach { (manager, due) ->
            boards[manager] = (boards[manager] ?: TodoBoardProjection()).copy(due = due)
        }
        return TodoListSnapshot(
            todos = rows,
            counts = rows.dualDomainCounts(),
            sharedBlockers = previous?.snapshot?.sharedBlockers.orEmpty(),
            closedCursors = cursors,
            todoWriteSeq = writeSeq ?: previous?.snapshot?.todoWriteSeq,
            board = board,
            boardsByManager = boards.takeIf { it.isNotEmpty() },
        )
    }

    private fun coreNotModifiedSnapshot(
        previous: CachedTodoList,
        personal: PersonalRead,
    ): TodoListSnapshot {
        val coreRows = previous.snapshot.todos.filter { row ->
            taskDomains[row.id] != TaskDomain.PERSONAL && row.itemType != "personal"
        }
        val cursor = previous.snapshot.closedCursors.firstOrNull()?.cursor
        return coreSnapshot(coreRows, personal, previous, cursor, previous.snapshot.todoWriteSeq)
    }

    override suspend fun todos(): List<Todo> = todoList().todos

    // Suppress page-specific manager pins: the list and revision cover every manager.
    override suspend fun todoList(): TodoListSnapshot = withContext(RequestManager("")) {
        todosFetchLock.withLock {
            val supportsRevision = features?.value?.contains(TODO_REVISION_FEATURE) == true
            val cached = cachedTodoList
            val revision = cached?.revision
            if (cached != null && revision != null && (cached.core || supportsRevision)) {
                val (current, writeSeq) = isRevisionCurrent(revision, cached.core)
                if (current) {
                    if (!cached.core) {
                        val snapshot = cached.snapshot.withWriteSeq(writeSeq)
                        if (snapshot !== cached.snapshot) cachedTodoList = cached.copy(snapshot = snapshot)
                        return@withLock snapshot
                    }
                    // Core 304 still refreshes Personal independently; a failed Personal read throws and leaves the
                    // previous cache intact instead of publishing a Core-only empty Personal set.
                    val personal = fetchPersonalTodos(cached)
                    val snapshot = coreNotModifiedSnapshot(cached, personal)
                    val refreshed = cached.copy(snapshot = snapshot)
                    cachedTodoList = refreshed
                    return@withLock snapshot
                }
            }

            val coreFetch = try {
                fetchCoreTodoPages(cached)
            } catch (failure: HubFailure) {
                if (!failure.allowsLegacyTwinRetry()) throw failure
                CoreTaskFetch.UseLegacy
            }
            val fetched = when (coreFetch) {
                is CoreTaskFetch.UseLegacy -> fetchLegacyTodosStreaming(cached, supportsRevision)
                is CoreTaskFetch.Pages -> {
                    val personal = fetchPersonalTodos(cached)
                    val coreRows = mergeCoreRows(coreFetch.rows, cached)
                    val snapshot = coreSnapshot(
                        coreRows,
                        personal,
                        cached,
                        coreFetch.historyCursor,
                        null,
                    )
                    CachedTodoList(
                        snapshot = snapshot,
                        bounded = true,
                        revision = coreFetch.revision,
                        etag = coreFetch.etag,
                        core = true,
                        singleActivePage = coreFetch.singleActivePage,
                    )
                }
            }
            if (!fetched.core && fetched.snapshot !== cached?.snapshot) {
                fetched.snapshot.todos.forEach { row ->
                    val domain = if (row.itemType == "personal") TaskDomain.PERSONAL else TaskDomain.LEGACY
                    rememberTodo(row, domain, row.manager)
                }
            }
            cachedTodoList = fetched
            fetched.snapshot
        }
    }

    private suspend fun legacyTodoHistory(cursor: TodoHistoryCursor): TodoHistoryPage {
        val (page, _) = streamGet(
            legacyTodoPath(query = mapOf("limit" to TODO_CLOSED_LIMIT, "cursor" to cursor.cursor)),
            TodosPageResponse.serializer(),
            extraHeaders = managerHeaders(cursor.manager),
        ) { TodosPageResponse() }
        val rows = page.todos.map { todo ->
            val row = if (todo.manager == null && cursor.manager != null) todo.copy(manager = cursor.manager) else todo
            rememberTodo(row, TaskDomain.LEGACY, row.manager)
        }
        val next = page.nextCursor.takeIf { page.hasMore == true && !it.isNullOrBlank() }
        return TodoHistoryPage(rows, next)
    }

    override suspend fun todoHistory(cursor: TodoHistoryCursor): TodoHistoryPage = withContext(RequestManager("")) {
        val core = cachedTodoList?.core == true
        if (!core) return@withContext legacyTodoHistory(cursor)
        try {
            val result = streamGetConditional(
                path("tasks", query = coreListQuery(cursor.cursor, filter = "closed", limit = TODO_CLOSED_LIMIT)),
                CoreTaskPageWire.serializer(),
                extraHeaders = managerHeaders(cursor.manager),
                revisionHeader = TASKS_REVISION_HEADER,
            ) { CoreTaskPageWire() }
            if (!result.ownerRows) return@withContext legacyTodoHistory(cursor)
            val page = (result as StreamGetResult.Ok).value
            val rows = page.tasks.map { wire ->
                val old = knownTodos[wire.id]
                val owner = wire.manager ?: cursor.manager ?: old?.manager
                rememberTodo(wire.mergeInto(old, owner), TaskDomain.TASK, owner)
            }
            TodoHistoryPage(rows, page.nextCursor?.takeIf(String::isNotBlank))
        } catch (failure: HubFailure) {
            if (!failure.allowsLegacyTwinRetry()) throw failure
            legacyTodoHistory(cursor)
        }
    }

    private suspend fun streamDomainItem(
        manager: String?,
        segments: List<String>,
    ): DomainItemEnvelope {
        val execute: suspend () -> DomainItemEnvelope = {
            streamGet(
                path(*segments.toTypedArray()),
                DomainItemEnvelope.serializer(),
                extraHeaders = managerHeaders(manager),
            ) { DomainItemEnvelope() }.first
        }
        return if (manager.isNullOrBlank()) execute() else withContext(RequestManager(manager)) { execute() }
    }

    private suspend fun streamLegacyTodo(manager: String?, id: String): Todo? {
        val execute: suspend () -> Todo? = {
            streamGet(
                legacyTodoPath(id),
                TodoItemRead.serializer(),
                extraHeaders = managerHeaders(manager),
            ) { TodoItemRead() }.first.todo
        }
        val row = if (manager.isNullOrBlank()) execute() else withContext(RequestManager(manager)) { execute() }
        return row?.takeIf { it.id == id }?.let {
            val owner = it.manager ?: manager
            rememberTodo(if (it.manager == owner) it else it.copy(manager = owner), TaskDomain.LEGACY, owner)
        }
    }

    override suspend fun todo(id: String): Todo? = withContext(RequestManager("")) {
        val stampPath = listOf("todos", id)
        val knownDomain = taskDomains[id]
        val knownManager = AssistantManagerChoice.itemManager(stampPath)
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
        var legacy = knownDomain == TaskDomain.LEGACY
        for (manager in managers) {
            val owner = manager ?: knownManager
            if (!legacy && knownDomain != TaskDomain.PERSONAL) {
                try {
                    val envelope = streamDomainItem(owner, listOf("tasks", id))
                    val raw = envelope.task
                    if (raw != null) {
                        val row = mergeCoreTaskDetail(knownTodos[id], raw, owner)?.takeIf { it.id == id }
                        if (row != null) {
                            val detail = rememberDetail(row, owner ?: row.manager)
                            cacheDetail(detail)
                            return@withContext detail
                        }
                    }
                } catch (failure: HubFailure) {
                    when {
                        failure.allowsLegacyTwinRetry() -> legacy = true
                        failure.status == 404 -> Unit
                        failure.status == 503 && failure.code == "assistant_offline" -> {
                            offline = failure
                            continue
                        }
                        else -> throw failure
                    }
                }
            }
            if (!legacy && knownDomain != TaskDomain.TASK) {
                try {
                    val envelope = streamDomainItem(owner, listOf("modules", PersonalTodosModule.ID, "items", id))
                    val row = envelope.item?.let { personalTodoFromJson(it, owner) }?.takeIf { it.id == id }
                    if (row != null) return@withContext rememberTodo(row, TaskDomain.PERSONAL, owner ?: row.manager)
                } catch (failure: HubFailure) {
                    when {
                        knownDomain == TaskDomain.PERSONAL && failure.allowsLegacyTwinRetry() -> legacy = true
                        failure.status == 404 || failure.status == 405 || failure.status == 501 -> Unit
                        failure.status == 503 && failure.code == "assistant_offline" -> offline = failure
                        else -> throw failure
                    }
                }
            }
            if (legacy) {
                try {
                    val row = streamLegacyTodo(owner, id)
                    if (row != null) return@withContext row
                } catch (failure: HubFailure) {
                    when {
                        failure.status == 404 -> continue
                        failure.status == 503 && failure.code == "assistant_offline" -> offline = failure
                        else -> throw failure
                    }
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

    private fun createTodoBody(
        title: String,
        notes: String,
        due: TodoDue?,
        repositoryBindings: CreateRepositoryBindings? = null,
        images: List<TodoImageUpload>? = null,
    ): JsonObject = buildJsonObject {
        put("title", title)
        put("notes", notes)
        when (due) {
            is TodoDue.At -> put("due_at", due.at.toString())
            is TodoDue.Day -> put("due_date", due.day.toString())
            null -> Unit
        }
        repositoryBindings?.let { put("repository_bindings", it.toJson()) }
        images?.let {
            put("images", JsonCodec.encodeToJsonElement(ListSerializer(TodoImageUpload.serializer()), it))
        }
    }

    private suspend fun createTodoRequest(
        owner: String?,
        body: JsonObject,
        operationId: String? = null,
    ): Pair<JsonObject, TaskDomain> {
        val headers = operationId?.trim()?.takeIf(String::isNotEmpty)?.let { mapOf(OP_ID_HEADER to it) }.orEmpty()
        val response = callTasksTwin(
            listOf("tasks"),
            listOf("todos"),
            method = "POST",
            body = body,
            headers = headers,
            manager = owner,
        )
        val domain = if (response["task"] != null) TaskDomain.TASK else TaskDomain.LEGACY
        return response to domain
    }

    private fun createdTodo(response: JsonObject, domain: TaskDomain, owner: String?): Todo {
        val raw = (response["task"] ?: response["todo"]) as? JsonObject
            ?: throw HubFailure(HubError.Protocol, message = "No to-do in create response")
        val id = (raw["id"] as? JsonPrimitive)?.content?.takeIf(String::isNotBlank)
            ?: throw HubFailure(HubError.Protocol, message = "Created to-do has no id")
        val made = mergeTodoWrite(null, raw, id, owner)
        return rememberTodo(made, domain, made.manager ?: owner)
    }

    // A new to-do is the current assistant's (the client names it on POST), or the one the caller named for it.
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
        val (response, domain) = createTodoRequest(owner, createTodoBody(title, notes, due, repositoryBindings))
        return createdTodo(response, domain, owner)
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
        val (response, domain) = createTodoRequest(
            owner,
            createTodoBody(title, notes, due, images = images),
            operationId,
        )
        val state = (response["state"] as? JsonPrimitive)?.content
        if (state == "pending" || state == "unknown") {
            throw IllegalStateException("To-do create is unconfirmed")
        }
        var made = createdTodo(response, domain, owner)
        fun imagesMatch(row: Todo): Boolean = row.images.size == images.size && images.all { wanted ->
            row.images.any { saved -> saved.id == wanted.id && saved.mime == wanted.mime }
        }
        if (!imagesMatch(made) && domain == TaskDomain.TASK) {
            // TaskWritten is deliberately narrow and has no images. Confirm a successful create through detail before
            // deciding that the upload was lost; a failed/uncertain detail read never triggers a compensating delete.
            val detail = try {
                val envelope = streamDomainItem(owner, listOf("tasks", made.id))
                (envelope.task ?: envelope.todo)?.let { raw ->
                    mergeTodoWrite(made, raw, made.id, owner)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (failure: HubFailure) {
                if (failure.status == 404) null else throw IOException("Could not confirm uploaded images", failure)
            }
            if (detail != null) made = rememberTodo(detail, domain, detail.manager ?: owner)
        }
        if (!imagesMatch(made)) {
            try {
                deleteTodo(made.id)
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
        return made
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

    /**
     * Resolves an id before a domain-specific mutation. Unknown ids are identified with read-only detail requests;
     * a Personal id is never sent to a Core write route and vice versa. Only a proven N-1 router absence selects the
     * legacy twin, and no write has been issued at this point.
     */
    private suspend fun resolveWriteDomain(id: String): TaskDomain {
        taskDomains[id]?.let { return it }
        when (knownTodos[id]?.itemType) {
            "personal" -> return TaskDomain.PERSONAL.also { taskDomains[id] = it }
            "task" -> return TaskDomain.TASK.also { taskDomains[id] = it }
        }
        val manager = taskOwnerSelector(id)
        var coreMissing: HubFailure? = null
        try {
            val envelope = streamDomainItem(manager, listOf("tasks", id))
            val raw = envelope.task ?: envelope.todo
            if (raw != null) {
                mergeTodoWrite(knownTodos[id], raw, id, manager).also {
                    rememberTodo(it, TaskDomain.TASK, it.manager ?: manager)
                }
                return TaskDomain.TASK
            }
        } catch (failure: HubFailure) {
            when {
                failure.allowsLegacyTwinRetry() || failure.status == 501 -> {
                    taskDomains[id] = TaskDomain.LEGACY
                    return TaskDomain.LEGACY
                }
                failure.status == 404 -> coreMissing = failure
                else -> throw failure
            }
        }
        try {
            val raw = streamDomainItem(
                manager,
                listOf("modules", PersonalTodosModule.ID, "items", id),
            ).item
            if (raw != null) {
                val row = personalTodoFromJson(raw, manager)
                if (row != null) rememberTodo(row, TaskDomain.PERSONAL, row.manager ?: manager)
                taskDomains[id] = TaskDomain.PERSONAL
                return TaskDomain.PERSONAL
            }
        } catch (failure: HubFailure) {
            if (failure.status != 404 && failure.status != 405 && failure.status != 501) throw failure
        }
        throw coreMissing ?: HubFailure(HubError.Protocol, message = "Task detail contained no item")
    }

    private suspend fun requireTaskForWorkspace(id: String) {
        if (resolveWriteDomain(id) == TaskDomain.PERSONAL) {
            throw UnsupportedOperationException("Task workspace governance does not accept personal items")
        }
    }

    private suspend fun writeDomainTodo(
        id: String,
        method: String,
        coreSegments: List<String>,
        legacySegments: List<String>,
        body: JsonElement?,
        transform: (Todo, Todo?) -> Todo = { row, _ -> row },
    ): Todo {
        val domain = resolveWriteDomain(id)
        val owner = taskOwnerSelector(id)
        val previous = knownTodos[id]
        val response = withContext(RequestManager(owner ?: "")) {
            when (domain) {
                TaskDomain.PERSONAL -> call(
                    path("modules", PersonalTodosModule.ID, "items", id),
                    method,
                    body,
                    headers = managerHeaders(owner),
                )
                TaskDomain.LEGACY -> call(
                    legacyTodoPath(*legacySegments.toTypedArray()),
                    method,
                    body,
                    headers = managerHeaders(owner),
                )
                TaskDomain.TASK -> callTasksTwin(
                    coreSegments,
                    legacySegments,
                    method = method,
                    body = body,
                    manager = owner,
                )
            }
        }
        val raw = when (domain) {
            TaskDomain.PERSONAL -> response["item"] ?: response["todo"]
            TaskDomain.TASK -> response["task"] ?: response["todo"]
            TaskDomain.LEGACY -> response["todo"]
        } as? JsonObject ?: throw HubFailure(HubError.Protocol, message = "No to-do in write response")
        val made = when (domain) {
            TaskDomain.PERSONAL -> personalTodoFromJson(raw, owner)
                ?: throw HubFailure(HubError.Protocol, message = "Personal item is schedule-only")
            TaskDomain.TASK -> mergeTodoWrite(previous, raw, id, owner)
            TaskDomain.LEGACY -> JsonCodec.decodeFromJsonElement(Todo.serializer(), raw)
        }
        val changed = transform(made, previous)
        return rememberTodo(changed, domain, changed.manager ?: previous?.manager ?: owner)
    }

    override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo {
        val body = buildJsonObject {
            title?.let { put("title", it) }
            notes?.let { put("notes", it) }
            done?.let { put("done", it) }
        }
        return writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), body) { row, before ->
            when (done) {
                false -> row.copy(
                    doneAt = null,
                    cancelledAt = null,
                    doneBy = null,
                    doneReason = null,
                    cancelledReason = null,
                    view = row.view?.copy(
                        phase = persona.core.contracts.generated.TodoPhase.Todo,
                        section = persona.core.contracts.generated.TodoListSection.Todo,
                    ),
                )
                true -> if (before != null && !before.isDone && !before.isCancelled) row.copy(
                    view = row.view?.copy(
                        phase = persona.core.contracts.generated.TodoPhase.Ready,
                        section = persona.core.contracts.generated.TodoListSection.JustFinished,
                        seen = null,
                    ),
                ) else row
                null -> row
            }
        }
    }

    override suspend fun setTodoSeen(id: String, seen: Boolean): Todo {
        if (resolveWriteDomain(id) == TaskDomain.PERSONAL) {
            // Personal items have no Just-finished queue or seen endpoint; their existing row is already the whole state.
            return knownTodos[id] ?: throw HubFailure(HubError.Protocol, message = "Personal item was not cached")
        }
        return writeDomainTodo(
            id,
            if (seen) "PUT" else "DELETE",
            listOf("tasks", id, "seen"),
            listOf("todos", id, "seen"),
            if (seen) JsonObject(emptyMap()) else null,
        ) { row, _ ->
            val view = row.view
            if (seen && view?.section == persona.core.contracts.generated.TodoListSection.JustFinished) {
                row.copy(
                    view = view.copy(
                        phase = persona.core.contracts.generated.TodoPhase.Done,
                        section = persona.core.contracts.generated.TodoListSection.Done,
                        seen = true,
                    ),
                )
            } else {
                row
            }
        }
    }

    override suspend fun setTodoPlan(id: String, plan: persona.core.contracts.TodoPlan): Todo =
        writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), todoPlanBody(plan)) { row, _ ->
            val dueApplied = plan.due?.let(row::withDue) ?: row.withoutDue()
            dueApplied.copy(
                remindAt = plan.remindAt?.toString(),
                priority = plan.priority.trim().takeIf { it.isNotEmpty() && it != "normal" },
            )
        }

    override suspend fun setTodoAfter(id: String, after: List<String>): Todo {
        if (resolveWriteDomain(id) == TaskDomain.PERSONAL) {
            throw UnsupportedOperationException("Prerequisites belong to a task, not a personal item")
        }
        val body = buildJsonObject { put("after", JsonArray(after.map(::JsonPrimitive))) }
        return writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), body) { row, _ ->
            row.copy(after = after)
        }
    }

    override suspend fun setTodoDue(id: String, due: TodoDue): Todo =
        writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), buildJsonObject {
            when (due) {
                is TodoDue.At -> put("due_at", due.at.toString())
                is TodoDue.Day -> put("due_date", due.day.toString())
            }
        }) { row, _ -> row.withDue(due) }

    override suspend fun clearTodoDue(id: String): Todo =
        writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), buildJsonObject {
            put("due_at", JsonNull)
            put("due_date", JsonNull)
        }) { row, _ -> row.withoutDue() }

    override suspend fun setTodoPriority(id: String, priority: String): Todo =
        writeDomainTodo(id, "PATCH", listOf("tasks", id), listOf("todos", id), buildJsonObject {
            put("priority", priority)
        }) { row, _ -> row.copy(priority = priority.trim().takeIf { value -> value.isNotEmpty() && value != "normal" }) }

    /** One to-do's answer comes from its manager unstamped: it keeps the manager its list showed it under. */
    private fun stamped(todo: Todo): Todo =
        if (todo.manager != null) todo else todo.copy(manager = AssistantManagerChoice.itemHeader(listOf("todos", todo.id)))

    override suspend fun deleteTodo(id: String) {
        val domain = resolveWriteDomain(id)
        val owner = taskOwnerSelector(id)
        withContext(RequestManager(owner ?: "")) {
            when (domain) {
                TaskDomain.PERSONAL -> call(
                    path("modules", PersonalTodosModule.ID, "items", id),
                    "DELETE",
                    headers = managerHeaders(owner),
                )
                TaskDomain.LEGACY -> call(
                    legacyTodoPath(id),
                    "DELETE",
                    headers = managerHeaders(owner),
                )
                TaskDomain.TASK -> callTasksTwin(
                    listOf("tasks", id),
                    listOf("todos", id),
                    method = "DELETE",
                    manager = owner,
                )
            }
        }
        taskDomains.remove(id)
        knownTodos.remove(id)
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

    override suspend fun todoRepositories(todoId: String): TaskRepositorySet? {
        if (resolveWriteDomain(todoId) == TaskDomain.PERSONAL) return null
        return try {
            JsonCodec.decodeFromJsonElement(callTasksTwin(
                listOf("modules", "task-workspace", "tasks", todoId, "repositories"),
                listOf("todos", todoId, "repositories"),
                method = "GET",
                manager = taskOwnerSelector(todoId),
            ))
        } catch (failure: HubFailure) {
            if ((failure.status == 404 || failure.status == 405) && failure.code != "task_repositories_not_found") null
            else throw failure
        }
    }

    override suspend fun setTodoRepositories(
        todoId: String,
        expectedRevision: Long,
        expectedCatalogRevision: Long,
        repositories: List<TaskRepositoryInput>,
    ): TaskRepositorySet {
        requireTaskForWorkspace(todoId)
        return JsonCodec.decodeFromJsonElement(
            callTasksTwin(
                listOf("modules", "task-workspace", "tasks", todoId, "repositories"),
                listOf("todos", todoId, "repositories"),
                "PUT",
                buildJsonObject {
                    put("expected_revision", expectedRevision)
                    put("expected_catalog_revision", expectedCatalogRevision)
                    put("repositories", JsonArray(repositories.map(TaskRepositoryInput::toJson)))
                },
                manager = taskOwnerSelector(todoId),
            ),
        )
    }

    override suspend fun setTodoRepositoryLinks(
        todoId: String,
        repoId: String,
        expectedRevision: Long,
        links: List<RepositoryLinkInput>,
    ): TaskRepositorySet {
        requireTaskForWorkspace(todoId)
        return JsonCodec.decodeFromJsonElement(
            callTasksTwin(
                listOf("modules", "task-workspace", "tasks", todoId, "repositories", repoId, "links"),
                listOf("todos", todoId, "repositories", repoId, "links"),
                "PUT",
                buildJsonObject {
                    put("expected_revision", expectedRevision)
                    put("links", JsonArray(links.map(RepositoryLinkInput::toJson)))
                },
                manager = taskOwnerSelector(todoId),
            ),
        )
    }

    override suspend fun assistantRepositories(): RepositoryCatalog? = try {
        JsonCodec.decodeFromJsonElement(call(path("assistant", "repositories")))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) null else throw failure
    }

    override suspend fun submitTodoDecisionsBatch(items: List<TodoDecisionBatchItem>): TodoDecisionBatchResponse {
        val byManager = LinkedHashMap<String?, MutableList<TodoDecisionBatchItem>>()
        for (item in items) {
            if (resolveWriteDomain(item.todoId) == TaskDomain.PERSONAL) {
                throw UnsupportedOperationException("Decision batches accept tasks, not personal items")
            }
            byManager.getOrPut(taskOwnerSelector(item.todoId)) { mutableListOf() }.add(item)
        }
        val results = ArrayList<TodoDecisionBatchResult>()
        var succeeded = 0
        var failed = 0
        for ((manager, group) in byManager) {
            val body = buildJsonObject {
                put("items", JsonArray(group.map { item ->
                    val encoded = JsonCodec.encodeToJsonElement(TodoDecisionBatchItem.serializer(), item).jsonObject
                    JsonObject(encoded.mapKeys { (key, _) -> if (key == "todo_id") "task_id" else key })
                }))
            }
            val legacyBody = JsonCodec.encodeToJsonElement(
                TodoDecisionBatchRequest.serializer(),
                TodoDecisionBatchRequest(group),
            )
            val response = withContext(RequestManager(manager ?: "")) {
                callTasksTwin(
                    listOf("modules", "task-workspace", "decisions", "batch"),
                    listOf("todos", "decisions", "batch"),
                    method = "POST",
                    body = body,
                    legacyBody = legacyBody,
                    manager = manager,
                )
            }
            val firstResult = (response["results"] as? JsonArray)?.firstOrNull() as? JsonObject
            if (firstResult?.containsKey("task_id") == true) {
                val decoded = JsonCodec.decodeFromJsonElement(WorkspaceDecisionBatchWire.serializer(), response)
                results += decoded.results.map { result ->
                    TodoDecisionBatchResult(
                        todoId = result.taskId,
                        ok = result.ok,
                        status = result.error?.status ?: result.status,
                        error = result.error?.message?.takeIf(String::isNotBlank) ?: result.error?.code,
                    )
                }
                succeeded += decoded.succeeded
                failed += decoded.failed
            } else {
                val decoded = JsonCodec.decodeFromJsonElement(TodoDecisionBatchResponse.serializer(), response)
                results += decoded.results
                succeeded += decoded.succeeded
                failed += decoded.failed
            }
        }
        return TodoDecisionBatchResponse(results, succeeded, failed)
    }

    override suspend fun todoDecisionGroups(): TodoDecisionGroupsResponse? = try {
        val response = callTasksTwin(
            listOf("modules", "task-workspace", "decisions", "groups"),
            listOf("todos", "decisions", "groups"),
            method = "GET",
        )
        val legacyShape = (response["groups"] as? JsonArray).orEmpty().any { group ->
            group is JsonObject && group.containsKey("todo_ids")
        }
        if (legacyShape) {
            JsonCodec.decodeFromJsonElement(TodoDecisionGroupsResponse.serializer(), response)
        } else {
            JsonCodec.decodeFromJsonElement(WorkspaceDecisionGroupsWire.serializer(), response).toLegacyGroups()
        }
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
        confirmUnverified: List<Int>,
    ): TaskPlan =
        plan(call(path("task-plans", id, "permission-start"), "POST", buildJsonObject {
            tasks?.let { put("tasks", JsonCodec.encodeToJsonElement(ListSerializer(PlanTask.serializer()), it)) }
            put("remember", remember)
            put("permissions", JsonCodec.encodeToJsonElement(ListSerializer(persona.core.contracts.generated.TaskPermissionPreview.serializer()), permissions))
            if (startReadyOnly) put("start_ready_only", true)
            if (confirmUnverified.isNotEmpty()) put("confirm_unverified", JsonArray(confirmUnverified.map(::JsonPrimitive)))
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
