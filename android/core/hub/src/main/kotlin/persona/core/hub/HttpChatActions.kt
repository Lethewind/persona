package persona.core.hub

import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.domain.sort.ownQueued
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.SerializationException
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.*
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response

class HttpChatActions internal constructor(
    /** For a rewind (null: [request]): the node walks Claude's /rewind for up to 90 s and the hub waits 100 s to hear why. */
    private val slowRequest: (suspend (String, String, RequestBody?) -> Response)? = null,
    private val request: suspend (String, String, RequestBody?) -> Response,
    /** Slow lane with custom headers (e.g. `X-Persona-Op-Id` on idempotent session starts); falls back to [slowRequest]. */
    private val slowRequestWithHeaders: (suspend (String, String, RequestBody?, Map<String, String>) -> Response)? = null,
    private val crossMachineHierarchy: () -> Boolean = { false },
    /** Normal lane with custom headers (e.g. `X-Persona-Op-Id` on idempotent edit sends); falls back to [request]. */
    private val requestWithHeaders: (suspend (String, String, RequestBody?, Map<String, String>) -> Response)? = null,
    private val sessionsLookup: () -> Boolean = { true },
    private val agentSessionArchives: () -> Boolean = { false },
) : ChatActions {
    internal constructor(
        slowRequest: (suspend (String, String, RequestBody?) -> Response)? = null,
        request: suspend (String, String, RequestBody?) -> Response,
    ) : this(slowRequest, request, null, { false }, null, { true }, { false })

    constructor(connection: OkHttpHubConnection) : this(
        slowRequest = { path, method, body -> connection.request(path, method, body, readTimeoutSeconds = REWIND_READ_TIMEOUT_SECONDS) },
        request = connection::request,
        slowRequestWithHeaders = { path, method, body, headers ->
            connection.request(path, method, body, headers = headers, readTimeoutSeconds = REWIND_READ_TIMEOUT_SECONDS)
        },
        crossMachineHierarchy = { SESSIONS_CROSS_MACHINE_HIERARCHY in connection.serverFeatures.value },
        requestWithHeaders = { path, method, body, headers ->
            connection.request(path, method, body, headers = headers)
        },
        sessionsLookup = { "sessions_lookup" in connection.serverFeatures.value },
        agentSessionArchives = { AgentArchives.FEATURE in connection.serverFeatures.value },
    )

    private val slow get() = slowRequest ?: request
    private suspend fun slowWithHeaders(path: String, method: String, body: RequestBody?, headers: Map<String, String>): Response =
        slowRequestWithHeaders?.invoke(path, method, body, headers) ?: slow(path, method, body)
    private suspend fun fastWithHeaders(path: String, method: String, body: RequestBody?, headers: Map<String, String>): Response =
        requestWithHeaders?.invoke(path, method, body, headers) ?: request(path, method, body)

    private val lock = Mutex()
    private val uncertain = mutableMapOf<Pair<SessionKey, String>, ChatAction>()

    override suspend fun isMuted(session: Session): Boolean = muted(getMutes(), session)

    override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = lock.withLock {
        val key = session.key to kind(action)
        uncertain[key]?.let { previous ->
            if (!verifyLocked(session, previous).isDone) return@withLock ChatActionResult.Unknown
            if (previous == action) return@withLock ChatActionResult.Done
        }
        var sent = false
        try {
            val payload = when (action) {
                is ChatAction.Mute -> {
                    val mutes = getMutes()
                    val id = session.key.path
                    val sessions = strings(mutes, "sessions").toMutableSet()
                    val allowed = strings(mutes, "allowed").toMutableSet()
                    if (action.muted) { sessions.add(id); allowed.remove(id) }
                    else { sessions.remove(id); allowed.add(id) }
                    JsonObject(mutes + mapOf("sessions" to JsonArray(sessions.map(::JsonPrimitive)),
                        "allowed" to JsonArray(allowed.map(::JsonPrimitive))))
                }
                is ChatAction.Rename -> buildJsonObject { put("title", action.title.trim()) }
                is ChatAction.Modes -> buildJsonObject {
                    action.serviceTier?.let { tier ->
                        require(tier.isNotBlank()) { "service_tier must be non-empty" }
                        require(
                            action.launcher == null && action.from == null && action.model == null &&
                                action.permissionMode == null && action.effort == null &&
                                action.ultracode == null && action.dismissUltracodeLost == null
                        ) { "service_tier must be sent alone in its own request" }
                        put("service_tier", tier)
                    } ?: run {
                        action.launcher?.let { put("launcher", it) }
                        action.from?.let { put("from", it) }
                        action.model?.let { put("model", it) }
                        action.permissionMode?.let { put("permission_mode", it) }
                        action.effort?.let { put("effort", it) }
                        action.ultracode?.let { put("ultracode", it) }
                        action.dismissUltracodeLost?.let { put("ultracode_dismiss_lost", it) }
                    }
                }
                else -> buildJsonObject { }
            }
            val path = when (action) {
                is ChatAction.Mute -> api("mutes")
                ChatAction.Delete -> api("sessions", session.machineId, session.sessionId)
                else -> api("sessions", session.machineId, session.sessionId, kind(action))
            }
            val method = when (action) { is ChatAction.Mute -> "PUT"; ChatAction.Delete -> "DELETE"; else -> "POST" }
            val send = if (action is ChatAction.Modes && action.serviceTier != null) slow else request
            sent = true
            val applied = send(path, method,
                if (action == ChatAction.Delete) null else payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                if (action is ChatAction.Modes) parseModesApplied(response.body?.string()) else null
            }
            if (applied != null) ChatActionResult.ModesDone(applied) else ChatActionResult.Done
        } catch (error: CancellationException) {
            if (sent) uncertain[key] = action
            throw error
        } catch (error: Exception) {
            val failure = error as? HubFailure
            val rejected = !sent || failure?.delivered == "none" ||
                (failure?.status in listOf(400, 401, 403, 404, 409, 410, 422, 429) && failure?.delivered != "unknown") ||
                failure?.kind in listOf(HubError.NoNetwork, HubError.PairingExpired)
            if (rejected) ChatActionResult.Failed(CoreText.of(if (failure?.kind == HubError.PairingExpired) Key.PairingExpired else Key.ActionNotDone), cause = error)
            else { uncertain[key] = action; ChatActionResult.Unknown }
        }
    }

    override suspend fun continueStart(session: Session, choice: String): Session {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        val body = buildJsonObject { put("choice", choice) }.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        // The hub may wait 20 seconds for the kept terminal; only a completed 2xx is an answer.
        return slow(api("sessions", session.machineId, session.sessionId, "start", "continue"), "POST", body).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            val answer = JsonCodec.parseToJsonElement(it.body?.string().orEmpty()).jsonObject
            JsonCodec.decodeFromJsonElement(answer["session"] ?: error("no session in the answer"))
        }
    }

    override suspend fun editQueue(session: Session, keep: List<Int>): QueueEdit {
        // An empty keep list is meaningful (delete the only queued message), so the body is written out explicitly.
        val body = buildJsonObject {
            put("keep", JsonArray(keep.map(::JsonPrimitive)))
            if (session.agent == "codex") {
                put("expected_queue", JsonArray(session.queued.orEmpty().take(session.ownQueued).map(::JsonPrimitive)))
            }
        }
        return request(api("sessions", session.machineId, session.sessionId, "queue"), "POST",
            body.toString().toRequestBody("application/json; charset=utf-8".toMediaType())).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            val answer = JsonCodec.parseToJsonElement(it.body!!.string()).jsonObject
            // A queue entry that is not text drops alone; the photos (a Persona conversation's, base64) ride beside it.
            val queue = (answer["queue"] as? JsonArray).orEmpty().filter { item -> item is JsonPrimitive && item.isString }
            JsonCodec.decodeFromJsonElement<QueueEdit>(JsonObject(answer + ("queue" to JsonArray(queue))))
        }
    }

    override suspend fun sendQueuedNow(session: Session) {
        // The node presses the keys and waits for the queue to leave the screen (iOS gives it 30 s): the slow client's timeout covers it.
        slow(api("sessions", session.machineId, session.sessionId, "queue", "send-now"), "POST", ByteArray(0).toRequestBody()).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    override suspend fun retryUndelivered(session: Session, messageId: String) {
        require(session.sessionId.isNotBlank() && messageId.isNotBlank())
        val body = buildJsonObject { }.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        request(api("assistant", "conversations", session.sessionId, "undelivered", messageId, "retry"), "POST", body).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    override suspend fun deleteUndelivered(session: Session, messageId: String) {
        require(session.sessionId.isNotBlank() && messageId.isNotBlank())
        request(api("assistant", "conversations", session.sessionId, "undelivered", messageId), "DELETE", null).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) {
        require(session.sessionId.isNotBlank() && messageId.isNotBlank())
        val body = buildJsonObject { }.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val path = api("assistant", "conversations", session.sessionId, "undelivered", messageId, "stop-background-and-send")
        val headers = session.manager?.trim()?.takeIf(String::isNotEmpty)?.let { mapOf(ManagerHeader to it) } ?: emptyMap()
        // Stopping background tasks on the node can take up to 30 s (`HandleStopAndSend`): use the slow read timeout.
        val response = if (headers.isNotEmpty()) slowWithHeaders(path, "POST", body, headers) else slow(path, "POST", body)
        response.use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    override suspend fun fork(session: Session, atItemId: String): String {
        val body = buildJsonObject { put("at_item_id", atItemId) }
        return request(api("sessions", session.machineId, session.sessionId, "fork"), "POST",
            body.toString().toRequestBody("application/json; charset=utf-8".toMediaType())).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            JsonCodec.parseToJsonElement(it.body!!.string()).jsonObject["session_id"]?.jsonPrimitive?.contentOrNull
                ?.takeIf(String::isNotBlank) ?: throw HubFailure(HubError.Server, "fork returned no session")
        }
    }

    override suspend fun privateOutbox(session: Session, command: OutboxCommand): OutboxView {
        val payload = buildJsonObject {
            put("action", command.action)
            command.revision?.let { put("revision", it) }
            command.id?.let { put("id", it) }
            command.text?.let { put("text", it) }
        }
        return slow(api("sessions", session.machineId, session.sessionId, "focus"), "POST",
            payload.toString().toRequestBody("application/json; charset=utf-8".toMediaType())).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            val view = JsonCodec.decodeFromString<OutboxView>(it.body?.string().orEmpty())
            check(view.session == session.sessionId && view.revision.isNotBlank())
            view
        }
    }

    override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult {
        val body = buildJsonObject {
            put("prompt", target.prompt)
            put("occurrence", target.occurrence)
            put("prompts_after", target.promptsAfter)
            put("restore", restore.wire)
            target.targetItemId?.takeIf(String::isNotBlank)?.let { put("target_item_id", it) }
            target.expectedHistory?.takeIf(String::isNotBlank)?.let { put("expected_history", it) }
            if (target.reason != RewindReason.Rewind) put("reason", target.reason.wire)
        }
        val response = try {
            slow(api("sessions", session.machineId, session.sessionId, "rewind"), "POST",
                body.toString().toRequestBody("application/json; charset=utf-8".toMediaType()))
        } catch (error: HubFailure) { throw rewindFailure(error) }
        return response.use {
            if (!it.isSuccessful) throw rewindFailure(HubFailure.from(it))
            JsonCodec.decodeFromString<RewindResult>(it.body!!.string())
        }
    }

    override suspend fun sendEditedMessage(
        session: Session,
        text: String,
        clientMessageId: String,
        editGroupId: String?,
        reuseImagesFromItemId: String?,
        clearDraft: String?,
    ) {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        require(clientMessageId.isNotBlank())
        val body = buildJsonObject {
            put("text", text)
            put("client_msg_id", clientMessageId)
            editGroupId?.takeIf(String::isNotBlank)?.let { put("edit_group_id", it) }
            reuseImagesFromItemId?.takeIf(String::isNotBlank)?.let { put("reuse_images_from_item_id", it) }
            clearDraft?.let { put("clear_draft", it) }
        }.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        val headers = ProtocolCompatibility.operationHeaders(clientMessageId)
        val path = api("sessions", session.machineId, session.sessionId, "messages")
        fastWithHeaders(path, "POST", body, headers).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    /** The hub's answer to a rewind that did not happen (web `rewindFailure`); a network failure stays what it is. */
    private fun rewindFailure(failure: HubFailure): Exception = when {
        (failure.status == 404 || failure.status == 405) && failure.code != "gone" ->
            RewindFailure(RewindFailure.Reason.HubUnsupported, cause = failure, code = failure.code)
        failure.status == 403 -> RewindFailure(RewindFailure.Reason.NeedsFullDevice, cause = failure, code = failure.code)
        failure.status != null -> RewindFailure(
            RewindFailure.Reason.Refused,
            (failure.detail ?: failure.message).takeUnless { it.isBlank() || it.startsWith("HTTP ") },
            failure,
            code = failure.code,
        )
        else -> failure
    }

    override suspend fun restoreModel(session: Session) {
        // The hub waits up to 30 s for the node: the slow client's timeout covers it.
        slow(api("sessions", session.machineId, session.sessionId, "restore-model"), "POST", ByteArray(0).toRequestBody()).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
        }
    }

    override suspend fun catalogPrices(ids: List<String>): Map<String, ModelPrice?> {
        if (ids.isEmpty()) return emptyMap()
        val body = buildJsonObject { put("ids", JsonArray(ids.map(::JsonPrimitive))) }
        return request(api("launchers", "catalog"), "POST",
            body.toString().toRequestBody("application/json; charset=utf-8".toMediaType())).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            val models = (JsonCodec.parseToJsonElement(response.body!!.string()).jsonObject["models"] as? JsonArray).orEmpty()
            buildMap {
                for (row in models) {
                    val obj = row as? JsonObject ?: continue
                    val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf { it.isNotEmpty() } ?: continue
                    val price = obj["price"]
                    put(id, if (price == null || price is JsonNull) null else JsonCodec.decodeFromJsonElement<ModelPrice>(price))
                }
            }
        }
    }

    override suspend fun codexTakeoverInfo(session: Session): CodexTakeoverInfo {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        return request(api("machines", session.machineId, "codex", session.sessionId, "takeover"), "GET", null).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            JsonCodec.decodeFromString<CodexTakeoverInfo>(response.body?.string().orEmpty())
        }
    }

    override suspend fun codexTakeover(session: Session, token: String, confirmStop: Boolean): Session {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        val body = JsonCodec.encodeToString(CodexTakeoverRequest(token = token, confirmStop = confirmStop))
            .toRequestBody("application/json; charset=utf-8".toMediaType())
        return slow(api("machines", session.machineId, "codex", session.sessionId, "takeover"), "POST", body).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            val adopted = JsonCodec.decodeFromString<CodexTakeoverResponse>(response.body?.string().orEmpty()).session
            if (adopted.machineId.isBlank()) adopted.copy(machineId = session.machineId) else adopted
        }
    }

    override suspend fun startCodexContinuation(session: Session, info: CodexTakeoverInfo, operationId: String): AgentStartResult {
        require(session.machineId.isNotBlank() && info.cwd.isNotBlank())
        val body = CodexContinuationReceipt.startBody(session.machineId, info, session.todo?.id)
        return CodexContinuationReceipt.startWithReconciliation(
            machineId = session.machineId,
            operationId = operationId,
            post = { headers ->
                slowWithHeaders(api("sessions"), "POST", body, headers).use { response ->
                    if (!response.isSuccessful) throw HubFailure.from(response)
                    JsonCodec.parseToJsonElement(response.body?.string().orEmpty()).jsonObject
                }
            },
            fetchOperation = { opId -> codexContinuationOperation(session, opId) },
        )
    }

    override suspend fun codexContinuationOperation(session: Session, operationId: String): AgentStartResult {
        java.util.UUID.fromString(operationId)
        val receipt = try {
            request(api("ops", operationId), "GET", null).use { response ->
                if (!response.isSuccessful) throw HubFailure.from(response)
                JsonCodec.parseToJsonElement(response.body?.string().orEmpty()).jsonObject
            }
        } catch (failure: HubFailure) {
            CodexContinuationReceipt.operationFailure(failure)?.let { return it }
            throw failure
        }
        return CodexContinuationReceipt.receiptOutcome(receipt, session.machineId)
    }

    override suspend fun questionReads(session: SessionKey): QuestionReadsResult<QuestionReadsSnapshot> {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        val path = api("sessions", session.machineId, session.sessionId, "question-reads")
        return try {
            request(path, "GET", null).use { response ->
                if (response.code == 404 || response.code == 405) return QuestionReadsResult.Unsupported
                if (!response.isSuccessful) throw HubFailure.from(response)
                val body = response.body?.string().orEmpty()
                val obj = try {
                    JsonCodec.parseToJsonElement(body) as? JsonObject
                } catch (error: SerializationException) {
                    throw HubFailure(HubError.Protocol, "invalid question-reads payload", cause = error, retryable = true)
                } ?: throw HubFailure(HubError.Protocol, "invalid question-reads payload", retryable = true)
                val since = (obj["since"] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull?.takeIf(String::isNotBlank)
                val rawIds = obj["ids"]
                val ids = when (rawIds) {
                    null, is JsonNull -> emptyList()
                    is JsonArray -> rawIds.mapNotNull { (it as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull }
                    else -> throw HubFailure(HubError.Protocol, "invalid question-reads ids", retryable = true)
                }
                QuestionReadsResult.Ok(QuestionReadsSnapshot(since = since, ids = ids))
            }
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) QuestionReadsResult.Unsupported
            else throw failure
        }
    }

    override suspend fun markQuestionsRead(session: SessionKey, ids: List<String>): QuestionReadsResult<Unit> {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        if (ids.isEmpty()) return QuestionReadsResult.Ok(Unit)
        require(ids.size <= QUESTION_READS_MAX_BATCH) { "question-reads batch exceeds $QUESTION_READS_MAX_BATCH" }
        ids.forEach { id ->
            require(id.isNotEmpty() && id.toByteArray(Charsets.UTF_8).size <= QUESTION_READS_MAX_ID_BYTES) {
                "invalid question-read id"
            }
        }
        val path = api("sessions", session.machineId, session.sessionId, "question-reads")
        val body = buildJsonObject {
            put("ids", JsonArray(ids.map(::JsonPrimitive)))
        }.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        return try {
            request(path, "POST", body).use { response ->
                if (response.code == 404 || response.code == 405) return QuestionReadsResult.Unsupported
                if (!response.isSuccessful) throw HubFailure.from(response)
                val raw = response.body?.string().orEmpty()
                val obj = try {
                    JsonCodec.parseToJsonElement(raw) as? JsonObject
                } catch (error: SerializationException) {
                    throw HubFailure(HubError.Protocol, "invalid question-reads acknowledgement", cause = error, retryable = true)
                }
                if (obj?.get("ok")?.let { it as? JsonPrimitive }?.booleanOrNull != true) {
                    throw HubFailure(HubError.Protocol, "question-reads missing acknowledgement", retryable = true)
                }
                QuestionReadsResult.Ok(Unit)
            }
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) QuestionReadsResult.Unsupported
            else throw failure
        }
    }

    override suspend fun info(session: Session): SessionInfo =
        request(api("sessions", session.machineId, session.sessionId, "info"), "GET", null).use {
            if (!it.isSuccessful) throw HubFailure.from(it)
            JsonCodec.decodeFromString<SessionInfo>(it.body!!.string())
        }

    override suspend fun completeRow(session: Session): Session? = completeRow(session, includeArchived = false)

    override suspend fun completeRow(session: Session, includeArchived: Boolean): Session? {
        if (sessionsLookup()) {
            val url = HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/sessions")
                .addQueryParameter("summary", "0").addQueryParameter("limit", "1")
                .addQueryParameter("machine_id", session.machineId).addQueryParameter("session_id", session.sessionId)
                .apply {
                    if (includeArchived && agentSessionArchives()) addQueryParameter("include_archived", "1")
                }.build()
            val row = try {
                request(url.encodedPath + "?" + url.encodedQuery, "GET", null).use {
                    if (!it.isSuccessful) throw HubFailure.from(it)
                    JsonCodec.decodeFromString<SessionsResponse>(it.body!!.string()).sessions
                        .firstOrNull { candidate ->
                            candidate.sessionId == session.sessionId &&
                                (candidate.machineId.isEmpty() || candidate.machineId == session.machineId)
                        }?.copy(machineId = session.machineId)
                }
            } catch (failure: HubFailure) {
                if (!includeArchived || !isLookupUnsupported(failure)) throw failure
                null
            }
            if (row != null) return row
        }
        if (!includeArchived) return null
        return archivedSessionInfo(session)
    }

    private fun isLookupUnsupported(failure: HubFailure): Boolean =
        failure.status in setOf(404, 405, 501) ||
            failure.code in setOf("unsupported", "unsupported_feature", "not_supported")

    private suspend fun archivedSessionInfo(session: Session): Session? = try {
        request(api("sessions", session.machineId, session.sessionId, "info"), "GET", null).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            decodeArchivedSessionInfo(response.body!!.string(), session)
        }
    } catch (failure: HubFailure) {
        if (failure.status in setOf(404, 405, 501)) null else throw failure
    }

    private fun decodeArchivedSessionInfo(body: String, session: Session): Session? = try {
        val obj = JsonCodec.parseToJsonElement(body) as? JsonObject ?: return null
        if (obj["archived"]?.jsonPrimitive?.booleanOrNull != true) return null
        val normalized = if (obj["session_id"]?.jsonPrimitive?.contentOrNull.isNullOrBlank()) {
            JsonObject(obj + ("session_id" to JsonPrimitive(session.sessionId)))
        } else {
            obj
        }
        val row = JsonCodec.decodeFromJsonElement<Session>(normalized)
        if (row.isArchivedAgent &&
            (row.sessionId.isEmpty() || row.sessionId == session.sessionId) &&
            (row.machineId.isEmpty() || row.machineId == session.machineId)
        ) {
            row.copy(machineId = session.machineId, sessionId = session.sessionId)
        } else {
            null
        }
    } catch (_: SerializationException) {
        null
    } catch (_: IllegalArgumentException) {
        null
    }

    override suspend fun childRows(session: Session): List<Session> = childPage(session).sessions

    override suspend fun childPage(session: Session, since: String?): SessionListPage {
        val rows = mutableListOf<Session>()
        val removed = linkedSetOf<String>()
        val cursors = mutableSetOf<String>()
        var cursor: String? = null
        var revision: String? = null
        var total = 0
        val cross = crossMachineHierarchy()
        do {
            val url = HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/sessions")
                .addQueryParameter("summary", "1").addQueryParameter("limit", "200")
                .apply {
                    if (cross) {
                        addQueryParameter("parent_machine_id", session.machineId)
                        addQueryParameter("parent_session_id", session.sessionId)
                    } else {
                        addQueryParameter("machine_id", session.machineId)
                        addQueryParameter("parent_session_id", session.sessionId)
                    }
                    cursor?.let { addQueryParameter("cursor", it) }
                    since?.let { addQueryParameter("since", it) }
                }.build()
            val page = request(url.encodedPath + "?" + url.encodedQuery, "GET", null).use {
                if (!it.isSuccessful) {
                    val failure = HubFailure.from(it)
                    if (failure.status == 409 && failure.code in setOf("cursor_expired", "revision_expired")) throw SessionListExpired()
                    throw failure
                }
                JsonCodec.decodeFromString<SessionListPage>(it.body!!.string())
            }
            if (revision != null && revision != page.revision) throw HubFailure(HubError.Protocol, retryable = false)
            revision = page.revision
            total = page.total
            rows += page.sessions.map { row ->
                if (row.machineId.isBlank()) row.copy(machineId = session.machineId) else row
            }.filter { row ->
                if (cross) {
                    row.foldedUnderKey == session.key ||
                        (row.foldedUnder.isNullOrBlank() && row.parentKey == session.key)
                } else {
                    row.foldedUnder == session.sessionId && row.machineId == session.machineId
                }
            }
            removed += page.remove
            cursor = if (page.hasMore) {
                page.nextCursor?.takeIf { it.isNotBlank() && cursors.add(it) }
                    ?: throw HubFailure(HubError.Protocol, retryable = false)
            } else null
        } while (cursor != null)
        return SessionListPage(sessions = rows.associateBy { it.key }.values.toList(), remove = removed.toList(),
            revision = revision.orEmpty(), total = total)
    }

    override suspend fun interactionHistory(session: Session): List<InteractionRecord> {
        val url = HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/interactions/history")
            .addQueryParameter("machine_id", session.machineId).addQueryParameter("session_id", session.sessionId)
            .addQueryParameter("limit", HISTORY_LIMIT.toString())
            .apply { session.manager?.takeIf(String::isNotEmpty)?.let { addQueryParameter("manager", it) } }.build()
        return request(url.encodedPath + "?" + url.encodedQuery, "GET", null).use { response ->
            if (response.code == 403 || response.code == 404) return emptyList()
            if (!response.isSuccessful) throw HubFailure.from(response)
            // One row the app can't read leaves the others (iOS decodes each lossily).
            val rows = (JsonCodec.parseToJsonElement(response.body!!.string()) as? JsonObject)?.get("interactions") as? JsonArray
            rows.orEmpty().mapNotNull { row -> runCatching { JsonCodec.decodeFromJsonElement<InteractionRecord>(row) }.getOrNull() }
        }
    }

    override suspend fun standingAuthorizations(session: Session): StandingAuthorizationList? {
        val manager = session.manager?.trim()?.takeIf(String::isNotEmpty)
        val url = HttpUrl.Builder().scheme("https").host("example.com")
            .addPathSegments("api/v1/assistant/standing-authorizations")
            .apply { manager?.let { addQueryParameter(ManagerQuery, it) } }
            .build()
        val path = url.encodedQuery?.let { "${url.encodedPath}?$it" } ?: url.encodedPath
        val headers = manager?.let { mapOf(ManagerHeader to it) } ?: emptyMap()
        return fastWithHeaders(path, "GET", null, headers).use { response ->
            if (response.code == 403 || response.code == 404 || response.code == 405 || response.code == 501) return null
            if (!response.isSuccessful) throw HubFailure.from(response)
            val text = response.body?.string().orEmpty()
            if (text.isBlank()) StandingAuthorizationList() else decodeStandingAuthorizations(JsonCodec.parseToJsonElement(text))
        }
    }

    override suspend fun revokeStandingAuthorization(session: Session, id: String) {
        require(id.isNotBlank())
        val manager = session.manager?.trim()?.takeIf(String::isNotEmpty)
        val url = HttpUrl.Builder().scheme("https").host("example.com")
            .addPathSegment("api").addPathSegment("v1").addPathSegment("assistant")
            .addPathSegment("standing-authorizations").addPathSegment(id)
            .apply { manager?.let { addQueryParameter(ManagerQuery, it) } }
            .build()
        val path = url.encodedQuery?.let { "${url.encodedPath}?$it" } ?: url.encodedPath
        val headers = manager?.let { mapOf(ManagerHeader to it) } ?: emptyMap()
        fastWithHeaders(path, "DELETE", null, headers).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
        }
    }

    override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = lock.withLock {
        verifyLocked(session, uncertain[session.key to kind(action)] ?: action)
    }

    private suspend fun verifyLocked(session: Session, action: ChatAction): ChatActionResult {
        val confirmed = try {
            if (action is ChatAction.Mute) isMuted(session) == action.muted
            else {
                val all = request(api("sessions"), "GET", null).use {
                    JsonCodec.decodeFromString<SessionsResponse>(it.body!!.string()).sessions
                }
                val current = all.firstOrNull { it.key == session.key }
                when (action) {
                    is ChatAction.Rename -> current?.title == action.title.trim()
                    is ChatAction.Modes -> current != null && modesApplied(current, action)
                    ChatAction.Close -> current == null || !current.isLive
                    ChatAction.Interrupt -> current != null && current.status in listOf("idle", "done", "offline")
                    ChatAction.Attach -> current?.attached == true
                    ChatAction.Delete -> current == null
                    else -> false
                }
            }
        } catch (error: CancellationException) { throw error }
        catch (_: Exception) { false }
        return if (confirmed) {
            uncertain.remove(session.key to kind(action))
            ChatActionResult.Done
        } else ChatActionResult.Unknown
    }

    private suspend fun getMutes(): JsonObject = request(api("mutes"), "GET", null).use {
        JsonCodec.parseToJsonElement(it.body!!.string()).jsonObject
    }
    private fun strings(value: JsonObject, name: String) = (value[name] as? JsonArray).orEmpty().mapNotNull { it.jsonPrimitive.contentOrNull }
    private fun muted(value: JsonObject, session: Session): Boolean = session.key.path in strings(value, "sessions") ||
        (session.key.path !in strings(value, "allowed") && !session.spaceName.isNullOrBlank() &&
            "${session.machineId}/${session.spaceName}" in strings(value, "spaces"))
    private fun kind(action: ChatAction) = when (action) {
        ChatAction.Interrupt -> "interrupt"
        is ChatAction.Rename -> "rename"
        is ChatAction.Mute -> "mutes"
        is ChatAction.Modes -> "modes"
        ChatAction.Close -> "close"
        ChatAction.Attach -> "attach"
        ChatAction.Delete -> "delete"
    }
    private fun api(vararg segments: String) = HttpUrl.Builder().scheme("https").host("example.com")
        .addPathSegment("api").addPathSegment("v1").apply { segments.forEach(::addPathSegment) }.build().encodedPath
}

private const val REWIND_READ_TIMEOUT_SECONDS = 110L
/** As many of a session's cards as the hub gives (iOS `Delegated.historyLimit`): its limit counts permissions too. */
private const val HISTORY_LIMIT = 500

/**
 * Whether [current] shows [action] went through. A switch to another launcher (`launcher_switch`) waits on the row as its
 * `pending_switch` (or was carried out by now), its model and effort being the switch's; the session's own launcher
 * drops the one that waited, and the rest then apply to the session as without it.
 */
internal fun modesApplied(current: Session, action: ChatAction.Modes): Boolean {
    val own = current.effectiveLauncher
    if (action.launcher != null && action.launcher != own) {
        val pending = current.pendingSwitch ?: return false
        return pending.launcher == action.launcher &&
            pending.model.orEmpty().equals(action.model.orEmpty(), ignoreCase = true) &&
            pending.effort.orEmpty() == action.effort.orEmpty()
    }
    return (action.launcher == null || current.pendingSwitch == null) &&
        (action.model?.let { modelMatches(current, it) } != false) &&
        // a queued bypass restart keeps the running mode with bypassPending; cancelling it clears bypassPending
        (action.permissionMode == null ||
            (action.permissionMode == "bypassPermissions" && current.bypassPending) ||
            (current.permissionMode == action.permissionMode && !current.bypassPending)) &&
        (action.effort == null || current.effort == action.effort) &&
        // a queued switch went through too: the node applies it after the turn
        (action.ultracode == null || current.ultracode == action.ultracode || current.ultracodePending) &&
        (action.dismissUltracodeLost == null || current.ultracodeLostAt == null) &&
        (action.serviceTier?.let { sameSpeedTier(current.serviceTier, it) } != false)
}

private fun parseModesApplied(body: String?): String? {
    val text = body?.trim()?.takeIf(String::isNotEmpty) ?: return null
    val obj = runCatching { JsonCodec.parseToJsonElement(text) as? JsonObject }.getOrNull() ?: return null
    return (obj["applied"] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
}

private fun modelMatches(current: Session, requested: String): Boolean {
    if (requested.equals("default", ignoreCase = true)) {
        return current.requestedModel == "" || current.model.equals(requested, ignoreCase = true)
    }
    return current.requestedModel.equals(requested, ignoreCase = true) ||
        current.model.equals(requested, ignoreCase = true)
}

private fun canonicalSpeedTier(tier: String?): String = when (tier?.trim()?.lowercase()) {
    "default" -> "standard"
    "priority" -> "fast"
    else -> tier?.trim()?.lowercase().orEmpty()
}

private fun sameSpeedTier(current: String?, requested: String): Boolean {
    val want = canonicalSpeedTier(requested)
    val got = canonicalSpeedTier(current)
    return got == want || (want == "standard" && got.isEmpty())
}
