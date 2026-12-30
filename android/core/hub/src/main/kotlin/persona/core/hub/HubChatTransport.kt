package persona.core.hub

import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.contracts.generated.ExtensionHubCapability
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.decodeFromStream
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.withTimeoutOrNull
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody

/** Shares the selected connection's authenticated HTTP client and route. */
class HubChatTransport internal constructor(
    private val send: suspend (path: String, method: String, body: RequestBody?, headers: Map<String, String>) -> Response,
    /** Waits until the connection is Online, at most the given millis; false when it was not. */
    private val awaitOnline: suspend (Long) -> Boolean = { true },
    private val clockMillis: () -> Long = { System.nanoTime() / 1_000_000 },
    private val newOpId: () -> String = { UUID.randomUUID().toString() },
    /** How long an answer cut off by the connection keeps being retried with the same op id. */
    private val resolveRetryMillis: Long = RESOLVE_RETRY_MILLIS,
    private val hierarchy: () -> Boolean = { false },
    private val crossMachineHierarchy: () -> Boolean = { false },
    private val spaceOrder: () -> Boolean = { false },
    private val sessionsSearch: () -> Boolean = { false },
    private val agentSessionArchives: () -> Boolean = { false },
    private val snapshotPageBytes: Long = 16L shl 20,
    /** Whether the app draws a reply's HTML pages; otherwise the hub names them in the reply's words. */
    drawsPages: Boolean = false,
) : ChatTransport {
    // Said on every read of items and not only in the socket's hello: a read may reach the hub first, and what it brings is kept.
    internal val itemFeatures = mapOf("X-Persona-Features" to
        if (drawsPages) ExtensionHubCapability.TOOL_VIEWS + "," + VisualizationsFeature else ExtensionHubCapability.TOOL_VIEWS)

    constructor(connection: OkHttpHubConnection) : this(
        { path, method, body, headers -> connection.request(path, method, body, headers) },
        { timeout -> withTimeoutOrNull(timeout) { connection.state.first { it == ConnectionState.Online } } != null },
        hierarchy = { "sessions_hierarchy" in connection.serverFeatures.value },
        crossMachineHierarchy = { SESSIONS_CROSS_MACHINE_HIERARCHY in connection.serverFeatures.value },
        spaceOrder = { SESSIONS_SPACE_ORDER in connection.serverFeatures.value },
        sessionsSearch = { SESSIONS_SEARCH_FEATURE in connection.serverFeatures.value },
        agentSessionArchives = { AgentArchives.FEATURE in connection.serverFeatures.value },
        drawsPages = VisualizationsFeature in connection.clientFeatures,
    )

    /** Fixed origins are only available to tests in this module. */
    internal constructor(http: HubHttpClient, endpoint: Endpoint, token: String) : this({ path, method, body, headers ->
        val url = endpoint.baseUrl().hubUrl(path)
        http.client.newCall(Request.Builder().url(url).apply { headers.forEach { (name, value) -> header(name, value) } }
            .header("Authorization", "Bearer $token")
            .method(method, body).build()).awaitResponse().also { response ->
            if (!response.isSuccessful) throw response.use { HubFailure.from(it) }
        }
    })

    private suspend fun request(path: String, method: String, body: RequestBody?) = send(path, method, body, emptyMap())

    // A cut-off request may already have reached the hub: later user retries keep its event ID until a receipt wins.
    private val ownerApprovalAttemptsLock = Any()
    private val ownerApprovalAttempts = mutableMapOf<String, String>()
    private fun ownerApprovalAttemptKey(interaction: Interaction) = interaction.id + "\u0000" + (interaction.createdAt ?: "")

    override suspend fun machines() = getPage<MachinesResponse>(api("machines")).machines
    override suspend fun sessions() = getPage<SessionsResponse>(api("sessions")).sessions

    override suspend fun sessionPage(filter: SessionListFilter, cursor: String?, since: String?): SessionListPage {
        val envelope = setOf("sessions", "has_more", "total")
        return try { bounded(sessionListPath(filter, cursor, since), envelope) }
        catch (failure: HubFailure) {
            if (failure.code != PAGE_TOO_LARGE) throw failure
            bounded(sessionListPath(filter, cursor, since, pageLimit = 1), envelope)
        }
    }

    override suspend fun sessionCounts(filter: SessionListFilter): SessionListCounts =
        bounded(sessionListPath(filter, counts = true), setOf("total", "machine", "project", "group", "state"))

    override suspend fun searchAgentSessions(
        query: String,
        limit: Int,
        includeArchived: Boolean,
    ): List<Session>? {
        val trimmed = query.trim()
        if (!sessionsSearch() || trimmed.isEmpty() || trimmed.toByteArray(Charsets.UTF_8).size > 1024) return null
        val url = path("sessions").apply {
            addQueryParameter("search", trimmed)
            addQueryParameter("summary", "1")
            addQueryParameter("limit", limit.coerceIn(1, 100).toString())
            if (hierarchy()) {
                addQueryParameter("roots", "1")
                if (crossMachineHierarchy()) addQueryParameter("cross_machine_hierarchy", "1")
            }
            if (includeArchived && agentSessionArchives()) addQueryParameter("include_archived", "1")
        }.build()
        val element = try {
            request(url.encodedPath + "?" + url.encodedQuery, "GET", null).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                decodePage<kotlinx.serialization.json.JsonElement>(response.body!!)
            }
        } catch (failure: HubFailure) {
            if (failure.status in setOf(404, 405, 501) || failure.code == "not_supported") return null
            throw failure
        }
        val obj = element as? JsonObject ?: return null
        if (obj["search_hits"] !is JsonObject) return null
        val rows = obj["sessions"] as? JsonArray ?: return null
        return try {
            rows.map { JsonCodec.decodeFromJsonElement<Session>(it) }.filterNot { it.assistant }
        } catch (error: Exception) {
            throw HubFailure(HubError.Protocol, retryable = false, cause = error)
        }
    }

    private fun sessionListPath(
        filter: SessionListFilter,
        cursor: String? = null,
        since: String? = null,
        counts: Boolean = false,
        pageLimit: Int? = null,
    ): String {
        val url = path("sessions").apply {
            // A complete-membership view holds whole rows (`summary=0`), read in the largest pages the hub allows.
            val complete = filter.requiresCompleteMembership && !counts
            addQueryParameter("summary", if (complete) "0" else "1")
            addQueryParameter("limit", (pageLimit ?: if (complete) 200 else 50).toString())
            if (counts) addQueryParameter("counts", "1")
            if (!counts && spaceOrder()) addQueryParameter("with_space_order", "1")
            if (hierarchy()) {
                val cross = crossMachineHierarchy()
                if (filter.parentSessionId != null) {
                    addQueryParameter("parent_session_id", filter.parentSessionId)
                    if (cross && !filter.parentMachineId.isNullOrBlank()) {
                        addQueryParameter("parent_machine_id", filter.parentMachineId)
                    }
                } else if (filter.roots && !filter.requiresCompleteMembership) {
                    addQueryParameter("roots", "1")
                    if (cross) addQueryParameter("cross_machine_hierarchy", "1")
                }
            }
            filter.state?.let { addQueryParameter("state", it) }
            filter.machineId?.let { addQueryParameter("machine_id", it) }
            filter.project?.let { addQueryParameter("project", it) }
            filter.group?.let { addQueryParameter("group", it) }
            filter.source?.let { addQueryParameter("source", it) }
            filter.provider?.let { addQueryParameter("provider", it) }
            if (null in filter.hiddenBotmuxHubs) addQueryParameter("exclude_pane_source", "feishu")
            if (filter.includeHidden) addQueryParameter("include_hidden", "1")
            if (filter.query.isNotEmpty()) addQueryParameter("q", filter.query)
            cursor?.let { addQueryParameter("cursor", it) }
            since?.let { addQueryParameter("since", it) }
        }.build()
        return url.encodedPath + "?" + url.encodedQuery
    }

    /** Only capability failures permit legacy fallback; all other failures remain observable. */
    private suspend inline fun <reified T> bounded(path: String, envelope: Set<String>): T {
        val element = try {
            request(path, "GET", null).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                decodePage<kotlinx.serialization.json.JsonElement>(response.body!!)
            }
        } catch (failure: HubFailure) {
            when {
                failure.status in setOf(404, 405, 501) -> throw SessionListsUnsupported()
                failure.status == 409 && failure.code in setOf("cursor_expired", "revision_expired") ->
                    throw SessionListExpired()
                else -> throw failure
            }
        }
        val obj = element as? JsonObject ?: throw SessionListsUnsupported()
        val revision = (obj["revision"] as? JsonPrimitive)?.takeIf { it.isString }?.content
        if (revision.isNullOrEmpty() || !obj.keys.containsAll(envelope)) throw SessionListsUnsupported()
        return try { JsonCodec.decodeFromJsonElement<T>(obj) }
        catch (error: Exception) { throw HubFailure(HubError.Protocol, retryable = false, cause = error) }
    }
    override suspend fun interactions() = get<InteractionsResponse>(api("interactions")).interactions

    override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
        val url = path("sessions", session.machineId, session.sessionId, "items").apply {
            itemsQueryParameters(query).forEach { (name, value) -> addQueryParameter(name, value) }
        }.build()
        return try { getPage(url.encodedPath + "?" + url.encodedQuery, itemFeatures) }
        catch (failure: HubFailure) {
            if (failure.code != PAGE_TOO_LARGE) throw failure
            val one = url.newBuilder().removeAllQueryParameters("turns").setQueryParameter("limit", "1").build()
            getPage(one.encodedPath + "?" + one.encodedQuery, itemFeatures)
        }
    }

    override suspend fun modeChanges(session: SessionKey): List<ModeChange> {
        val body = request(api("sessions", session.machineId, session.sessionId, "mode-changes"), "GET", null)
            .use { it.body!!.string() }
        val root = try { JsonCodec.parseToJsonElement(body) as? JsonObject }
        catch (error: Exception) { throw HubFailure(HubError.Protocol, retryable = false, cause = error) }
        val records = root?.get("changes") as? JsonArray ?: return emptyList()
        return records.mapNotNull { element ->
            val change = runCatching { JsonCodec.decodeFromJsonElement<ModeChange>(element) }.getOrNull()
                ?: return@mapNotNull null
            change.takeIf { it.kind in MODE_CHANGE_KINDS && parseTime(it.at) != null }
        }
    }

    /**
     * Sends one answer under one op id (#1574): when the connection cuts it off (a hub restarting, a network change),
     * the same answer goes again with the same id once the connection is back, for up to [resolveRetryMillis]; the
     * hub runs it at most once and answers a repeat with the stored outcome.
     */
    override suspend fun resolve(id: String, resolution: Resolution) { resolveOutcome(id, resolution) }

    /**
     * A card that is over answers 200 `already` with the answer that took effect, or 410 with how it ended
     * (docs/protocol/protocol.md, #1673): the first is an outcome, the second an [InteractionGoneException] carrying `status`.
     */
    override suspend fun resolveOutcome(id: String, resolution: Resolution): ResolveOutcome =
        resolveOutcome(id, resolution, handoffCard = false)

    override suspend fun resolveOutcome(id: String, resolution: Resolution, handoffCard: Boolean): ResolveOutcome =
        resolveOutcome(id, resolution, handoffCard, secretRunEnv = false, createdAt = null)

    override suspend fun resolveOutcome(id: String, resolution: Resolution, handoffCard: Boolean, secretRunEnv: Boolean): ResolveOutcome =
        resolveOutcome(id, resolution, handoffCard, secretRunEnv, createdAt = null)

    override suspend fun resolveOccurrence(interaction: Interaction, resolution: Resolution, handoffCard: Boolean): ResolveOutcome =
        resolveOutcome(interaction.id, resolution, handoffCard,
            secretRunEnv = interaction.secretRun?.delivery == "env", createdAt = interaction.createdAt,
            canQueueAnswer = interaction.canQueueAnswer == true)

    override suspend fun resolveSpokenOccurrence(interaction: Interaction, resolution: Resolution): ResolveOutcome =
        resolveOutcome(interaction.id, resolution, handoffCard = false,
            secretRunEnv = interaction.secretRun?.delivery == "env", createdAt = interaction.createdAt,
            canQueueAnswer = interaction.canQueueAnswer == true, spoken = true)

    private suspend fun resolveOutcome(
        id: String, resolution: Resolution, handoffCard: Boolean, secretRunEnv: Boolean, createdAt: String?,
        canQueueAnswer: Boolean = false, spoken: Boolean = false,
    ): ResolveOutcome {
        val path = api("interactions", id, "resolve")
        val body = JsonCodec.encodeToString(resolution)
        val headers = ProtocolCompatibility.operationHeaders(newOpId()) +
            (if (handoffCard && resolution.allow == true) {
                mapOf("X-Persona-Features" to if (secretRunEnv) "secret_run_env" else "secret_handoff")
            } else emptyMap()) +
            (if (createdAt != null) mapOf("X-Persona-Interaction-Created-At" to createdAt) else emptyMap()) +
            (if (canQueueAnswer) mapOf("Prefer" to "respond-async") else emptyMap()) +
            (if (spoken) mapOf("X-Persona-Input-Source" to "voice") else emptyMap())
        val deadline = clockMillis() + resolveRetryMillis
        while (true) {
            try {
                val text = send(path, "POST", body.toRequestBody("application/json; charset=utf-8".toMediaType()), headers)
                    .use { response -> runCatching { response.body?.string() }.getOrNull() }
                return resolveOutcome(text)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val failure = HubFailure.from(error)
                if (failure.status == 409) when (failure.code) {
                    // The hub accepted this answer even without the async preference (#21607).
                    "answer_queued" -> return ResolveOutcome(status = AnswerDelivery.Queued.wire)
                    AnswerDelivery.Unconfirmed.wire -> throw CodexAnswerUnconfirmedException()
                }
                if (failure.status == 410) {
                    if (failure.code == AnswerDelivery.GONE_CODE) throw CodexAnswerGoneException()
                    throw InteractionGoneException(field(failure.body, "status"))
                }
                if (failure.code == "prompt_changed") throw InteractionPromptChangedException()
                val remaining = deadline - clockMillis()
                if (!cutOff(failure) || remaining <= 0) throw error
                delay(RESOLVE_RETRY_PAUSE_MILLIS.coerceAtMost(remaining))
                if (!awaitOnline((deadline - clockMillis()).coerceAtLeast(0))) throw error
            }
        }
    }

    /** Exact text and exact target, with no composer, quote, via, image, launcher or model fields. */
    override suspend fun replyOwnerApproval(interaction: Interaction, phrase: String) {
        require(interaction.ownerApprovalPhrase == phrase) { "The proposal did not advertise this exact reply" }
        val attemptKey = ownerApprovalAttemptKey(interaction)
        val eventID = synchronized(ownerApprovalAttemptsLock) {
            ownerApprovalAttempts.getOrPut(attemptKey) { newOpId() }
        }
        val path = api("sessions", interaction.machineId, interaction.sessionId, "messages")
        val body = JsonObject(buildMap {
            put("text", JsonPrimitive(phrase))
            put("client_msg_id", JsonPrimitive(eventID))
            put("approval_reply_to", JsonPrimitive(interaction.id))
            interaction.createdAt?.let { put("approval_reply_created_at", JsonPrimitive(it)) }
        }).toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val headers = ProtocolCompatibility.operationHeaders(eventID)
        val deadline = clockMillis() + resolveRetryMillis
        while (true) {
            try {
                val text = send(path, "POST", body, headers).use { response -> runCatching { response.body?.string() }.getOrNull() }
                val root = text?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
                val approved = (root?.get("approval_reply") as? JsonPrimitive)?.booleanOrNull == true
                if (approved && field(text, "interaction_id") == interaction.id) {
                    synchronized(ownerApprovalAttemptsLock) { ownerApprovalAttempts.remove(attemptKey) }
                    return
                }
                throw HubFailure(HubError.Protocol, "The hub did not confirm this exact owner reply", retryable = false)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                val failure = HubFailure.from(error)
                val remaining = deadline - clockMillis()
                if (!cutOff(failure) || remaining <= 0) throw error
                delay(RESOLVE_RETRY_PAUSE_MILLIS.coerceAtMost(remaining))
                if (!awaitOnline((deadline - clockMillis()).coerceAtLeast(0))) throw error
            }
        }
    }

    override suspend fun reanswer(id: String, answers: Map<String, String>, manager: String?) {
        val url = path("interactions", id, "reanswer").apply { manager?.takeIf(String::isNotEmpty)?.let { addQueryParameter("manager", it) } }.build()
        val body = JsonObject(mapOf("answers" to JsonObject(answers.mapValues { JsonPrimitive(it.value) }))).toString()
            .toRequestBody("application/json; charset=utf-8".toMediaType())
        request(url.encodedPath + (url.encodedQuery?.let { "?$it" } ?: ""), "POST", body).use { if (!it.isSuccessful) throw HubFailure.from(it) }
    }

    override suspend fun image(session: SessionKey, itemId: String): ByteArray =
        request(api("sessions", session.machineId, session.sessionId, "items", itemId, "image"), "GET", null)
            .use { it.body!!.bytes() }

    override suspend fun visualization(session: SessionKey, itemId: String): String =
        send(api("sessions", session.machineId, session.sessionId, "items", itemId, "visualization"), "GET", null, emptyMap())
            .use { it.body!!.string() }

    override suspend fun fullItem(session: SessionKey, itemId: String): Item =
        get(api("sessions", session.machineId, session.sessionId, "items", itemId, "full"), itemFeatures)

    override suspend fun branch(session: SessionKey, branchId: String): ConversationBranch {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank() && branchId.isNotBlank())
        val url = path("assistant", "conversations", session.machineId, session.sessionId, "branches", branchId)
            .addQueryParameter("fold_work", "1")
            .addQueryParameter("lazy_images", "1")
            .build()
        return send(url.encodedPath + "?" + url.encodedQuery, "GET", null, itemFeatures).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            try { JsonCodec.decodeFromString<ConversationBranch>(response.body!!.string()) }
            catch (error: Exception) { throw HubFailure(HubError.Protocol, retryable = false, cause = error) }
        }
    }

    companion object {
        private const val PAGE_TOO_LARGE = "snapshot_page_too_large"

        /**
         * Ordered `/items` query parameters for [query] (#35466). The order is part of the wire contract asserted by the
         * routing tests; keeping it a pure list lets the fold flags be unit-tested without a server.
         */
        internal fun itemsQueryParameters(query: ItemsQuery): List<Pair<String, String>> = buildList {
            add("lazy_images" to "1")
            when {
                query.afterSeq != null -> add("after_seq" to query.afterSeq.toString())
                query.fromSeq != null -> {
                    add("from_seq" to query.fromSeq.toString())
                    add("through_seq" to query.throughSeq.toString())
                    query.history?.let { add("history" to it) }
                    // Expanding a server background fold asks the hub to keep inner work folded (#35466).
                    if (query.foldWork) add("fold_work" to "1")
                }
                else -> {
                    add("turns" to "2")
                    add("fold_work" to "1")
                    if (query.timelineMeta) add("timeline_meta" to "1")
                    val foldClasses = query.foldClasses
                    when {
                        !foldClasses.isNullOrEmpty() ->
                            add("fold_classes" to foldClasses.map { it.raw }.sorted().joinToString(","))
                        foldClasses == null && query.foldBackground -> add("fold_background" to "1")
                    }
                    if (query.includeBeforeClear) add("include_before_clear" to "1")
                    query.beforeSeq?.let { add("before_seq" to it.toString()) }
                }
            }
        }
        private val MODE_CHANGE_KINDS = setOf("set", "restart_done", "restart_failed", "restart_dropped")
        const val OP_ID_HEADER = "X-Persona-Op-Id"
        const val RESOLVE_RETRY_MILLIS = 60_000L
        /** Between tries: a hub that answers 503 while it stops would otherwise be asked again at once. */
        const val RESOLVE_RETRY_PAUSE_MILLIS = 500L

        /** The hub's 200 or 202 body. An older hub's `{"ok":true}` or empty body is a plain answer. */
        internal fun resolveOutcome(text: String?): ResolveOutcome {
            val body = text?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
                ?: return ResolveOutcome()
            val already = (body["already"] as? JsonPrimitive)?.booleanOrNull == true
            val resolution = body["resolution"]?.takeIf { it is JsonObject }
                ?.let { runCatching { JsonCodec.decodeFromJsonElement<Resolution>(it) }.getOrNull() }
            return ResolveOutcome(already, field(text, "status"), resolution)
        }

        /** A string field of a JSON object body, when there is one. */
        internal fun field(text: String?, name: String): String? = text
            ?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() }
            ?.get(name)?.let { it as? JsonPrimitive }?.takeIf { it.isString }?.content?.takeIf { it.isNotEmpty() }

        /**
         * The connection lost the request (refused, reset, timed out), or something in front of the hub answered
         * 502/503/504 for it. The hub's own errors carry a `code` or say what was `delivered` (503 `assistant_offline`,
         * a node that did not answer): those are answers, not gaps, as the web's `isTransient` (#2768).
         */
        internal fun cutOff(failure: HubFailure) = when (failure.status) {
            null -> failure.kind in setOf(HubError.ConnectionRefused, HubError.Unreachable, HubError.Timeout,
                HubError.Transport, HubError.NoNetwork, HubError.AddressNotFound)
            502, 503, 504 -> failure.code.isNullOrEmpty() && failure.delivered == null
            else -> false
        }
    }

    private suspend inline fun <reified T> get(path: String, headers: Map<String, String> = emptyMap()): T = send(path, "GET", null, headers).use {
        try { JsonCodec.decodeFromString<T>(it.body!!.string()) }
        catch (error: Exception) { throw HubFailure(HubError.Protocol, retryable = false, cause = error) }
    }

    private suspend inline fun <reified T> getPage(path: String, headers: Map<String, String> = emptyMap()): T =
        send(path, "GET", null, headers).use { decodePage<T>(it.body!!) }

    @OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)
    private inline fun <reified T> decodePage(body: ResponseBody): T {
        if (body.contentLength() > snapshotPageBytes || body.source().request(snapshotPageBytes + 1)) {
            throw HubFailure(HubError.Protocol, code = PAGE_TOO_LARGE, retryable = false)
        }
        return try { JsonCodec.decodeFromStream<T>(body.byteStream()) }
        catch (failure: Exception) { throw HubFailure(HubError.Protocol, retryable = false, cause = failure) }
    }

    // Only the encoded path/query are used; the authenticated caller chooses the actual origin.
    private fun path(vararg segments: String) = HttpUrl.Builder().scheme("https").host("example.com")
        .addPathSegment("api").addPathSegment("v1").apply { segments.forEach(::addPathSegment) }
    private fun api(vararg segments: String) = path(*segments).build().encodedPath
}
