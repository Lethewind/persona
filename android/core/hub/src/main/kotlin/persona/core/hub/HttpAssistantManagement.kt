package persona.core.hub

import persona.core.contracts.JsonCodec
import persona.core.contracts.OutboundApprovalResult
import persona.core.contracts.OutboundApprovalStatus
import persona.core.contracts.OutboundMessagesState
import persona.core.contracts.OutboundMessagesUnsupportedException
import persona.core.contracts.decodeExternalWatchEnvelope
import persona.core.contracts.decodeExternalWatchList
import persona.core.contracts.decodeOutboundApprovalResult
import persona.core.contracts.decodeOutboundMessagesState
import persona.core.contracts.decodeStandingAuthorizations
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.*
import persona.core.contracts.generated.MemoryDreamStatus
import kotlinx.coroutines.CancellationException
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.*
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.IOException
import java.util.concurrent.TimeUnit

/** Construct per pairing using the shared routed, pinned client; reject stale responses after unpairing. */
class HttpAssistantManagement private constructor(
    baseUrl: String,
    private val token: String,
    client: OkHttpClient,
    private val isCurrent: () -> Boolean,
    private val pinnedManager: String?,
) : AssistantManagement, UsageHistoryApi {
    constructor(
        baseUrl: String, token: String, client: OkHttpClient, isCurrent: () -> Boolean = { true },
    ) : this(baseUrl, token, client, isCurrent, null)

    private val base = baseUrl.toHttpUrl()
    private val http = client.newBuilder().followRedirects(false).followSslRedirects(false)
        .retryOnConnectionFailure(false).build()
    /** "Run now" answers once the hub has started the conversation (it allows itself two minutes), like starting an agent. */
    private val runHttp = http.newBuilder().readTimeout(130, TimeUnit.SECONDS).build()
    /** Compacting may start the conversation's process first, and "New main chat" reads what the old one left: the hub allows a minute. */
    private val compactHttp = http.newBuilder().readTimeout(70, TimeUnit.SECONDS).build()
    /** Switching or clearing a conversation's model allows up to 30 s on the hub (`model_pick.go`). */
    private val modelPickHttp = http.newBuilder().readTimeout(MODEL_PICK_TIMEOUT_SECONDS, TimeUnit.SECONDS).build()
    /** Asking a node to start a CLI and list its models allows up to 70 s on the hub (`models_launchers_routes.go`). */
    private val modelsHttp = http.newBuilder().readTimeout(MODELS_TIMEOUT_SECONDS, TimeUnit.SECONDS).build()

    override fun forManager(manager: String?): HttpAssistantManagement =
        HttpAssistantManagement(base.toString(), token, http, isCurrent, manager.orEmpty())

    private fun checkScope() { if (!isCurrent()) throw CancellationException("Pairing changed") }

    private suspend fun request(
        method: String, segments: List<String>, body: JsonElement? = null, client: OkHttpClient = http,
        query: Map<String, String> = emptyMap(),
        manager: String? = pinnedManager,
    ): JsonObject {
        checkScope()
        val url = base.newBuilder().apply {
            segments.forEach(::addPathSegment)
            query.forEach { (name, value) -> addQueryParameter(name, value) }
            manager?.let { setQueryParameter(ManagerQuery, it) }
        }.build().withRequestManager()
        val payload = body?.toString()?.toRequestBody("application/json".toMediaType())
            ?: if (method == "POST") ByteArray(0).toRequestBody(null) else null
        val request = Request.Builder().url(url).header("Authorization", "Bearer $token")
            .apply { manager?.takeIf(String::isNotBlank)?.let { header(ManagerHeader, it) } }
            .method(method, payload).build()
        return client.newCall(request).awaitResponse().use { response ->
            checkScope()
            if (!response.isSuccessful) throw HubFailure.from(response)
            val text = response.body?.string().orEmpty()
            if (text.isBlank()) buildJsonObject { } else JsonCodec.parseToJsonElement(text).jsonObject
        }
    }

    private suspend fun assistant(method: String = "GET", vararg path: String, body: JsonElement? = null) =
        request(method, listOf("api", "v1", "assistant") + path, body)

    private inline fun <reified T> JsonObject.list(name: String): List<T> =
        (this[name] as? JsonArray).orEmpty().map { JsonCodec.decodeFromJsonElement<T>(it) }

    override suspend fun warm() { assistant("POST", "warm", body = buildJsonObject { }) }
    override suspend fun alwaysGrants(session: SessionKey): List<AlwaysGrant>? = try {
        assistant("GET", "conversations", session.sessionId, "always").list("grants")
    } catch (failure: HubFailure) {
        // A hub before the route, or a device without full access: no list to show, nothing to fix.
        if (failure.status == 404 || failure.status == 403) null else throw failure
    }
    // The hub asks the conversation's computer to reset it first (up to 10 s) before it answers.
    override suspend fun revokeAlwaysGrant(session: SessionKey, keyHash: String): Boolean =
        (request("DELETE", listOf("api", "v1", "assistant", "conversations", session.sessionId, "always", keyHash), client = compactHttp)
            ["restart_required"] as? JsonPrimitive)?.booleanOrNull ?: false

    override suspend fun standingAuthorizations() = decodeStandingAuthorizations(assistant("GET", "standing-authorizations"))

    override suspend fun revokeStandingAuthorization(id: String) {
        require(id.isNotBlank())
        // One path segment, so a slash or a question mark in an id cannot change the route.
        assistant("DELETE", "standing-authorizations", id)
    }

    override suspend fun outboundMessages(): OutboundMessagesState = try {
        decodeOutboundMessagesState(assistant("GET", "outbound-messages"))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
            throw OutboundMessagesUnsupportedException(failure.message)
        }
        throw failure
    }

    override suspend fun setAgentCommunication(enabled: Boolean): OutboundApprovalResult = try {
        decodeOutboundApprovalResult(
            assistant("POST", "outbound-messages", body = buildJsonObject { put("agent_communication", enabled) }),
        )
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
            throw OutboundMessagesUnsupportedException(failure.message)
        }
        throw failure
    }

    override suspend fun outboundApprovalStatus(approvalId: String): OutboundApprovalStatus {
        require(approvalId.isNotBlank())
        return try {
            decodeOutboundApprovalResult(
                request("GET", listOf("api", "v1", "assistant", "outbound-messages"), query = mapOf("approval" to approvalId)),
            ).status
        } catch (failure: HubFailure) {
            if (failure.status == 405 || failure.status == 501) {
                throw OutboundMessagesUnsupportedException(failure.message)
            }
            throw failure
        }
    }

    override suspend fun watches(): persona.core.contracts.ExternalWatchList = try {
        decodeExternalWatchList(assistant("GET", "watches"))
    } catch (failure: HubFailure) {
        when (failure.status) {
            403 -> throw ExternalWatchesForbiddenException(failure.message)
            404, 405, 501 -> throw ExternalWatchesUnsupportedException(failure.message)
            else -> throw failure
        }
    }

    override suspend fun pauseWatch(id: String): persona.core.contracts.ExternalWatch {
        require(id.isNotBlank())
        val answer = watchMutation(pause = true) {
            assistant("POST", "watches", id, "pause", body = buildJsonObject { })
        }
        return decodeExternalWatchEnvelope(answer)
            ?: throw HubFailure(HubError.Protocol, "watch missing", retryable = false)
    }

    override suspend fun resumeWatch(id: String): persona.core.contracts.ExternalWatch {
        require(id.isNotBlank())
        val answer = watchMutation(pause = false) {
            assistant("POST", "watches", id, "resume", body = buildJsonObject { })
        }
        return decodeExternalWatchEnvelope(answer)
            ?: throw HubFailure(HubError.Protocol, "watch missing", retryable = false)
    }

    override suspend fun deleteWatch(id: String) {
        require(id.isNotBlank())
        watchMutation(pause = false) {
            assistant("DELETE", "watches", id)
        }
    }

    private inline fun <T> watchMutation(pause: Boolean, block: () -> T): T = try {
        block()
    } catch (failure: HubFailure) {
        when {
            failure.status == 403 -> throw ExternalWatchesForbiddenException(failure.message)
            failure.status == 404 -> throw ExternalWatchNotFoundException(failure.message)
            pause && failure.status == 409 &&
                (failure.code == "watch_already_completed" || failure.message == "watch_already_completed") ->
                throw ExternalWatchAlreadyCompletedException(failure.message)
            else -> throw failure
        }
    }

    // Domain spaces (#13500, docs/web/web.md "Domain spaces (#13500)"): a slug or id is one path segment, so a slash in it cannot
    // change the route. A hub before tracks answers 404 / 405, or a list without `tracks`.
    override suspend fun tracks(): List<Track> {
        val answer = try { assistant("GET", "tracks") } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) throw TracksUnsupported() else throw failure
        }
        if (answer["tracks"] !is JsonArray) throw TracksUnsupported()
        return answer.list("tracks")
    }
    override suspend fun trackKinds(): List<TrackKind> = assistant("GET", "track-kinds").list("kinds")
    override suspend fun createTrack(track: TrackCreate): Track = JsonCodec.decodeFromJsonElement(
        assistant("POST", "tracks", body = JsonCodec.encodeToJsonElement(TrackCreate.serializer(), track)))
    override suspend fun changeTrack(slug: String, change: TrackChange): Track {
        require(slug.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            assistant("PUT", "tracks", slug, body = JsonCodec.encodeToJsonElement(TrackChange.serializer(), change)))
    }
    override suspend fun spaceMd(slug: String): SpaceMd {
        require(slug.isNotBlank())
        return JsonCodec.decodeFromJsonElement(assistant("GET", "tracks", slug, "space-md"))
    }
    override suspend fun writeSpaceMd(slug: String, content: String, baseDigest: String): SpaceMd {
        require(slug.isNotBlank())
        return JsonCodec.decodeFromJsonElement(assistant("PUT", "tracks", slug, "space-md", body = buildJsonObject {
            put("content", content)
            put("base_digest", baseDigest)
        }))
    }
    override suspend fun conversationCategories(session: SessionKey): ConversationCategories {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(assistant("GET", "conversations", session.sessionId, "categories"))
    }
    override suspend fun changeConversationCategories(session: SessionKey, add: List<String>, remove: List<String>): ConversationCategories {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(assistant("PUT", "conversations", session.sessionId, "categories", body = buildJsonObject {
            if (add.isNotEmpty()) put("add", JsonArray(add.map { JsonPrimitive(it) }))
            if (remove.isNotEmpty()) put("remove", JsonArray(remove.map { JsonPrimitive(it) }))
        }))
    }
    override suspend fun extensionTrust(): List<ExtensionTrust>? {
        val answer = try { assistant("GET", "extension-trust") } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) return null else throw failure
        }
        if (answer["items"] !is JsonArray) return null
        return answer.list("items")
    }
    override suspend fun setExtensionTrust(id: String, trust: ExtensionTrust): ExtensionTrust {
        require(id.isNotBlank())
        return JsonCodec.decodeFromJsonElement(assistant("PUT", "extension-trust", id, body = buildJsonObject {
            put("trust", trust.trust)
            put("categories", JsonArray(trust.categories.map { JsonPrimitive(it) }))
        }))
    }
    // The hub waits up to 12 s for the computer's self-check, and a probe runs a real one-word turn on top of it.
    override suspend fun readiness(probe: Boolean): AssistantReadiness = JsonCodec.decodeFromJsonElement(
        request("GET", listOf("api", "v1", "assistant", "readiness"), client = if (probe) runHttp else http,
            query = if (probe) mapOf("probe" to "1") else emptyMap()))
    override suspend fun dismissReadiness(dismissed: Boolean) {
        assistant("POST", "readiness", "dismiss", body = buildJsonObject { put("dismissed", dismissed) })
    }
    override suspend fun config(): AssistantConfig = JsonCodec.decodeFromJsonElement(assistant())
    override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig =
        JsonCodec.decodeFromJsonElement(assistant("PUT", body = JsonCodec.encodeToJsonElement(update)))

    override suspend fun modelRoles(): ModelRolesView = roleRequest("GET")

    override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave {
        require(id.isNotBlank() && input.revision >= 0)
        require(input.previousId != SUPERVISE_ROLE || id == SUPERVISE_ROLE)
        require(id == SUPERVISE_ROLE || !input.inherit)
        require(id != SUPERVISE_ROLE || input.default != true)
        return writeModelRole { roleRequest("PUT", id, body = input.toJson()) }
    }

    override suspend fun deleteModelRole(id: String, revision: Long): ModelRoleSave {
        require(id.isNotBlank() && id != SUPERVISE_ROLE && revision >= 0)
        return writeModelRole { roleRequest("DELETE", id, query = mapOf("revision" to revision.toString())) }
    }

    private suspend fun roleRequest(
        method: String,
        id: String? = null,
        body: JsonObject? = null,
        query: Map<String, String> = emptyMap(),
    ): ModelRolesView {
        // Settings and chat hide the feature from their shared snapshot. Recheck the selected
        // assistant before sending a request from a sheet or composer that may have been open.
        val config = config()
        val owner = config.manager?.takeIf(String::isNotBlank)
        if (config.collaborationRoles != true ||
            (pinnedManager?.isNotBlank() == true && owner != null && owner != pinnedManager)
        ) throw ModelRolesUnavailable()
        return JsonCodec.decodeFromJsonElement(
            request(
                method,
                listOf("api", "v1", "model-roles") + listOfNotNull(id),
                body,
                query = query,
                manager = owner ?: pinnedManager.orEmpty(),
            ),
        )
    }

    private suspend fun writeModelRole(write: suspend () -> ModelRolesView): ModelRoleSave = try {
        ModelRoleSave.Saved(write())
    } catch (failure: HubFailure) {
        if (failure.status == 409) ModelRoleSave.Conflict else throw failure
    }

    override suspend fun launchers(machineId: String): List<AgentLauncher> {
        require(machineId.isNotBlank())
        return request("GET", listOf("api", "v1", "machines", machineId, "launchers")).list("launchers")
    }
    override suspend fun assistantLaunchers(machineId: String): List<AgentLauncher> {
        require(machineId.isNotBlank())
        return request("GET", listOf("api", "v1", "machines", machineId, "launchers"),
            query = mapOf("purpose" to "assistant")).list("launchers")
    }
    override suspend fun launcherModels(machineId: String, launcher: String): LauncherModels? =
        launcherModels(machineId, launcher, refresh = false)
    override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean): LauncherModels? = try {
        require(machineId.isNotBlank() && launcher.isNotBlank())
        JsonCodec.decodeFromJsonElement(request("GET",
            listOf("api", "v1", "machines", machineId, "launchers", launcher, "models"),
            client = modelsHttp,
            query = buildMap {
                put("purpose", "assistant")
                if (refresh) put("refresh", "1")
            }))
    } catch (failure: HubFailure) {
        if (failure.status == 404) null else throw failure
    }
    override suspend fun endConversation(session: SessionKey) {
        request("POST", listOf("api", "v1", "sessions", session.machineId, session.sessionId, "close"), buildJsonObject { })
    }
    override suspend fun compactConversation(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        refusals {
            request("POST", listOf("api", "v1", "assistant", "conversations", session.sessionId, "compact"), buildJsonObject {
                if (session.machineId.isNotBlank()) put("machine_id", session.machineId)
            }, compactHttp)
        }
    }
    override suspend fun deliverQuietRelays(session: SessionKey): QuietRelayDeliveryResult {
        require(session.sessionId.isNotBlank())
        val answer = try {
            assistant("POST", "conversations", session.sessionId, "relays", "deliver")
        } catch (failure: HubFailure) {
            return when {
                failure.status == 403 ->
                    QuietRelayDeliveryResult.Forbidden(code = failure.code, detail = failure.detail ?: failure.message)
                failure.status == 409 ->
                    QuietRelayDeliveryResult.AlreadyDelivering(code = failure.code, detail = failure.detail ?: failure.message)
                failure.status == 405 || failure.status == 501 ||
                    (failure.status == 404 && failure.code !in setOf("not_found", "conversation_not_found")) ||
                    failure.code in setOf("unsupported", "unsupported_feature", "not_supported") ->
                    QuietRelayDeliveryResult.Unsupported
                else -> throw failure
            }
        } catch (error: SerializationException) {
            throw HubFailure(HubError.Protocol, "invalid relay delivery payload", cause = error, retryable = false)
        } catch (error: IllegalArgumentException) {
            throw HubFailure(HubError.Protocol, "invalid relay delivery payload", cause = error, retryable = false)
        }
        val response = try {
            JsonCodec.decodeFromJsonElement<QuietRelayDeliveryResponse>(answer)
        } catch (error: SerializationException) {
            throw HubFailure(HubError.Protocol, "invalid relay delivery payload", cause = error, retryable = false)
        }
        val count = response.queuedCount
        if (count == null || count < 0) {
            throw HubFailure(HubError.Protocol, "invalid relay delivery count", retryable = false)
        }
        return if (count == 0) QuietRelayDeliveryResult.NoneWaiting else QuietRelayDeliveryResult.Admitted(count)
    }
    override suspend fun assistantLauncherList(machineId: String): AssistantLaunchers = assistantLauncherList(machineId, refresh = false)
    override suspend fun assistantLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers {
        require(machineId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(request("GET", listOf("api", "v1", "machines", machineId, "launchers"),
            query = buildMap {
                put("purpose", "assistant")
                if (refresh) put("refresh", "1")
            }))
    }
    override suspend fun mainAssistantLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers {
        val shared = assistantLauncherList(machineId, refresh)
        val own: AssistantLaunchers = try {
            JsonCodec.decodeFromJsonElement(request("GET", listOf("api", "v1", "machines", machineId, "launchers"),
                query = mapOf("purpose" to "assistant.main")))
        } catch (failure: HubFailure) {
            if (failure.status == 404) return shared else throw failure
        }
        return shared.copy(default = own.default ?: shared.default)
    }
    override suspend fun taskLauncherList(machineId: String, refresh: Boolean): AssistantLaunchers {
        require(machineId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(request("GET", listOf("api", "v1", "machines", machineId, "launchers"),
            query = buildMap {
                put("purpose", "task")
                if (refresh) put("refresh", "1")
            }))
    }
    override suspend fun setModelPick(session: SessionKey, pick: persona.core.contracts.ModelPick): persona.core.contracts.ModelPick {
        require(session.sessionId.isNotBlank() && pick.launcher.isNotBlank())
        val answer = request(
            method = "PUT",
            segments = listOf("api", "v1", "assistant", "conversations", session.sessionId, "model"),
            body = buildJsonObject {
                put("launcher", pick.launcher)
                pick.model?.takeIf(String::isNotBlank)?.let { put("model", it) }
                pick.effort?.takeIf(String::isNotBlank)?.let { put("effort", it) }
                pick.runtime?.takeIf(String::isNotBlank)?.let { put("runtime", it) }
                pick.channel?.takeIf(String::isNotBlank)?.let { put("channel", it) }
                if (session.machineId.isNotBlank()) put("machine_id", session.machineId)
            },
            client = modelPickHttp,
        )
        return (answer["model_pick"] as? JsonObject)?.let { JsonCodec.decodeFromJsonElement<persona.core.contracts.ModelPick>(it) } ?: pick
    }
    override suspend fun setModelPickPinned(session: SessionKey, pinned: Boolean): persona.core.contracts.ModelPick {
        require(session.sessionId.isNotBlank())
        val answer = request(
            method = "PUT",
            segments = listOf("api", "v1", "assistant", "conversations", session.sessionId, "model"),
            body = buildJsonObject {
                put("pinned", pinned)
                if (session.machineId.isNotBlank()) put("machine_id", session.machineId)
            },
            client = modelPickHttp,
        )
        return (answer["model_pick"] as? JsonObject)?.let { JsonCodec.decodeFromJsonElement<persona.core.contracts.ModelPick>(it) }
            ?: throw IllegalStateException("model_pick missing")
    }
    override suspend fun clearModelPick(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        val _ = request(
            method = "DELETE",
            segments = listOf("api", "v1", "assistant", "conversations", session.sessionId, "model"),
            query = buildMap { if (session.machineId.isNotBlank()) put("machine_id", session.machineId) },
            client = modelPickHttp,
        )
    }
    override suspend fun lastGoodModel(session: SessionKey): LastGoodSpec? = try {
        require(session.sessionId.isNotBlank())
        val answer = request(
            method = "GET",
            segments = listOf("api", "v1", "assistant", "conversations", session.sessionId, "model", "last-good"),
            client = modelPickHttp,
        )
        (answer["last_good"] as? JsonObject)?.let { JsonCodec.decodeFromJsonElement<LastGoodSpec>(it) }
    } catch (failure: HubFailure) {
        if (failure.status == 404) null else throw failure
    }
    override suspend fun restoreLastGoodModel(session: SessionKey): LastGoodRestore? = try {
        require(session.sessionId.isNotBlank())
        val answer = request(
            method = "POST",
            segments = listOf("api", "v1", "assistant", "conversations", session.sessionId, "model", "restore"),
            body = buildJsonObject { },
            client = modelPickHttp,
        )
        JsonCodec.decodeFromJsonElement<LastGoodRestore>(answer)
    } catch (failure: HubFailure) {
        if (failure.status == 404) null else throw failure
    }
    override suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            request(
                "GET",
                listOf("api", "v1", "assistant", "conversations", session.sessionId, "segments"),
                query = mapOf("machine_id" to session.machineId),
            ),
        )
    }
    override suspend fun submitConversationSwitch(session: SessionKey, request: ConversationSwitchRequest) {
        require(
            session.sessionId.isNotBlank() &&
                request.operationId.isNotBlank() &&
                request.expectedEpoch >= 1 &&
                request.sourceMachineId.isNotBlank() &&
                request.machineId.isNotBlank() &&
                request.launcher.isNotBlank(),
        )
        request(
            "POST",
            listOf("api", "v1", "assistant", "conversations", session.sessionId, "switch"),
            body = buildJsonObject {
                put("operation_id", request.operationId)
                put("expected_epoch", request.expectedEpoch)
                put("source_machine_id", request.sourceMachineId)
                put("machine_id", request.machineId)
                put("launcher", request.launcher)
                request.model?.takeIf(String::isNotBlank)?.let { put("model", it) }
                request.effort?.takeIf(String::isNotBlank)?.let { put("effort", it) }
                request.permissionMode?.takeIf(String::isNotBlank)?.let { put("permission_mode", it) }
            },
            client = compactHttp,
        )
    }
    override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearAnswer {
        require(
            session.sessionId.isNotBlank() &&
                request.machineId.isNotBlank() &&
                request.operationId.isNotBlank() &&
                request.expectedEpoch >= 1,
        )
        checkScope()
        val url = base.newBuilder().apply {
            listOf("api", "v1", "assistant", "conversations", session.sessionId, "clear").forEach(::addPathSegment)
            pinnedManager?.let { setQueryParameter(ManagerQuery, it) }
        }.build().withRequestManager()
        val payload = buildJsonObject {
            put("machine_id", request.machineId)
            put("operation_id", request.operationId)
            put("expected_epoch", request.expectedEpoch)
            request.confirmationToken?.takeIf(String::isNotBlank)?.let { put("confirmation_token", it) }
        }.toString().toRequestBody("application/json".toMediaType())
        val httpRequest = Request.Builder().url(url).header("Authorization", "Bearer $token")
            .apply { pinnedManager?.takeIf(String::isNotBlank)?.let { header(ManagerHeader, it) } }
            .post(payload).build()
        return compactHttp.newCall(httpRequest).awaitResponse().use { response ->
            checkScope()
            if (response.isSuccessful) {
                val text = response.body?.string().orEmpty()
                if (text.isBlank()) {
                    throw HubFailure(HubError.Protocol, "Empty direction clear response", status = response.code, retryable = false)
                }
                val receipt = try {
                    JsonCodec.decodeFromString<DirectionClearReceipt>(text)
                } catch (error: SerializationException) {
                    throw HubFailure(HubError.Protocol, "Invalid direction clear response", status = response.code, retryable = false, cause = error)
                }
                DirectionClearAnswer.Receipt(response.code, receipt)
            } else if (response.code == 409) {
                val failure = HubFailure.from(response)
                val refusal = failure.body?.takeIf(String::isNotBlank)?.let { raw ->
                    runCatching { JsonCodec.decodeFromString<DirectionClearRefusal>(raw) }.getOrNull()
                }
                if (refusal != null && refusal.code.raw.isNotBlank()) DirectionClearAnswer.Refused(refusal) else throw failure
            } else {
                throw HubFailure.from(response)
            }
        }
    }
    override suspend fun archiveConversation(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        assistant("POST", "conversations", session.sessionId, "archive", body = buildJsonObject { })
    }
    override suspend fun unarchiveConversation(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        assistant("POST", "conversations", session.sessionId, "unarchive", body = buildJsonObject { })
    }
    override suspend fun deleteConversation(session: SessionKey) {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        val answer = try {
            request(
                "DELETE",
                listOf("api", "v1", "assistant", "conversations", session.sessionId),
                body = buildJsonObject { put("machine_id", session.machineId) },
            )
        } catch (failure: HubFailure) {
            // Another device already deleted it: authoritative tombstone, never inferred from a generic 404.
            if (failure.infoOutcome(session) == InfoOutcome.Deleted) return
            val code = failure.code
            if ((failure.status == 400 || failure.status == 409) && !code.isNullOrBlank()) {
                throw AssistantRefused(code, failure.message)
            }
            throw failure
        }
        val ok = (answer["ok"] as? JsonPrimitive)?.booleanOrNull == true
        val deleted = (answer["deleted"] as? JsonPrimitive)?.booleanOrNull == true
        if (!answer.matchesSession(session) || !ok || !deleted) {
            throw HubFailure(HubError.Protocol, "hub did not confirm conversation deletion", retryable = false)
        }
    }
    override suspend fun setConversationTags(session: SessionKey, tags: List<String>) {
        require(session.sessionId.isNotBlank())
        assistant("PUT", "conversations", session.sessionId, "tags", body = buildJsonObject {
            put("tags", JsonArray(tags.map(::JsonPrimitive)))
        })
    }
    override suspend fun conversationProject(session: SessionKey): ConversationProject? {
        require(session.sessionId.isNotBlank())
        return try {
            JsonCodec.decodeFromJsonElement(
                assistant("GET", "conversations", session.sessionId, "project"),
            )
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405 || failure.status == 501) null else throw failure
        }
    }
    override suspend fun setConversationProject(session: SessionKey, project: String): ConversationProject {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            assistant("PUT", "conversations", session.sessionId, "project", body = buildJsonObject {
                put("project", project)
            }),
        )
    }
    override suspend fun saveConversationGroups(
        groups: List<ConversationGroup>,
        expected: List<ConversationGroup>,
    ): ConversationGroupAnswer = JsonCodec.decodeFromJsonElement(
        conversationGroupErrors {
            assistant("PUT", "conversation-groups", body = buildJsonObject {
                put("conversation_groups", encodeConversationGroups(groups))
                put("expected_conversation_groups", encodeConversationGroups(expected))
            })
        },
    )
    override suspend fun setConversationGroup(
        session: SessionKey,
        group: String,
        color: String?,
        expected: List<ConversationGroup>?,
    ): ConversationGroupAnswer {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            conversationGroupErrors {
                assistant("PUT", "conversations", session.sessionId, "group", body = buildJsonObject {
                    put("group", group.trim())
                    color?.trim()?.takeIf(String::isNotEmpty)?.let { put("color", it) }
                    expected?.let { put("expected_conversation_groups", encodeConversationGroups(it)) }
                })
            },
        )
    }
    override suspend fun renameConversationGroup(
        from: String,
        to: String,
        expected: List<ConversationGroup>?,
    ): ConversationGroupAnswer {
        val trimmedFrom = from.trim()
        val trimmedTo = to.trim()
        require(trimmedFrom.isNotEmpty() && trimmedTo.isNotEmpty())
        return JsonCodec.decodeFromJsonElement(
            conversationGroupErrors {
                assistant("POST", "conversation-groups", "rename", body = buildJsonObject {
                    put("from", trimmedFrom)
                    put("to", trimmedTo)
                    expected?.let { put("expected_conversation_groups", encodeConversationGroups(it)) }
                })
            },
        )
    }
    private fun encodeConversationGroups(groups: List<ConversationGroup>): JsonArray =
        JsonArray(groups.map { JsonCodec.encodeToJsonElement(ConversationGroup.serializer(), it) })
    private inline fun <T> conversationGroupErrors(block: () -> T): T = try {
        block()
    } catch (failure: HubFailure) {
        when {
            failure.status == 409 -> throw ConversationGroupConflictException(failure.message, failure.code, failure)
            failure.status == 404 -> throw ConversationGroupNotFoundException(failure.message, failure.code, failure)
            failure.delivered == "unknown" || failure.code == "assistant_in_doubt" ->
                throw ConversationGroupUnconfirmedException(failure.message, failure.status, failure.code, failure)
            else -> throw failure
        }
    }
    override suspend fun searchChats(query: String, limit: Int): AssistantSearchAnswer? = try {
        val q = query.trim().take(200)
        if (q.isEmpty()) AssistantSearchAnswer()
        else JsonCodec.decodeFromJsonElement(request("GET", listOf("api", "v1", "assistant", "search"),
            query = mapOf("q" to q, "limit" to limit.coerceIn(1, 50).toString())))
    } catch (failure: HubFailure) {
        if (failure.status == 404) null else throw failure
    }
    override suspend fun archivedConversations(): List<Session> {
        val out = request("GET", listOf("api", "v1", "assistant"), query = mapOf("archived" to "1"))
        val machine = (out["machine_id"] as? JsonPrimitive)?.contentOrNull.orEmpty()
        return out.list<Session>("conversations").filter { it.archived && !it.deleted && it.space.isNullOrBlank() }
            .map { it.copy(machineId = it.machineId.ifEmpty { machine }) }
            .sortedByDescending { it.updated }
    }
    override suspend fun renameConversation(session: SessionKey, title: String) {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank() && title.isNotBlank())
        request("POST", listOf("api", "v1", "sessions", session.machineId, session.sessionId, "rename"),
            buildJsonObject { put("title", title) })
    }
    override suspend fun makeDirection(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        assistant("POST", "directions", session.sessionId, "make", body = buildJsonObject { })
    }
    override suspend fun endDirection(session: SessionKey) {
        require(session.sessionId.isNotBlank())
        assistant("POST", "directions", session.sessionId, "end", body = buildJsonObject { })
    }
    override suspend fun pinConversation(session: SessionKey): ConversationPinReceipt {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            pinRefusals { assistant("POST", "conversations", session.sessionId, "pin") },
        )
    }
    override suspend fun unpinConversation(session: SessionKey): ConversationPinReceipt {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            pinRefusals { assistant("DELETE", "conversations", session.sessionId, "pin") },
        )
    }
    override suspend fun endDirectionAndPin(session: SessionKey): EndAndPinReceipt {
        require(session.sessionId.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            pinRefusals { assistant("POST", "directions", session.sessionId, "end-and-pin") },
        )
    }
    override suspend fun fileSessionToDirection(session: SessionKey, direction: String?): DirectionFilingResult {
        require(session.machineId.isNotBlank() && session.sessionId.isNotBlank())
        val payload = buildJsonObject {
            put("direction", direction?.let(::JsonPrimitive) ?: JsonNull)
        }
        return JsonCodec.decodeFromJsonElement(
            refusals { assistant("PUT", "sessions", session.machineId, session.sessionId, "direction", body = payload) },
        )
    }
    override suspend fun newMainConversation(carrySummary: Boolean, expect: String?): NewMainResult {
        val body = buildJsonObject {
            put("carry", if (carrySummary) "summary" else "none")
            expect?.takeIf(String::isNotBlank)?.let { put("expect", it) }
        }
        val out = refusals { request("POST", listOf("api", "v1", "assistant", "main", "new"), body, compactHttp) }
        return NewMainResult((out["archived"] as? JsonPrimitive)?.contentOrNull.orEmpty(),
            (out["carried"] as? JsonPrimitive)?.booleanOrNull == true)
    }
    override suspend fun clearMainConversation(expect: String?): String {
        val body = buildJsonObject { expect?.takeIf(String::isNotBlank)?.let { put("expect", it) } }
        val out = refusals { request("POST", listOf("api", "v1", "assistant", "main", "clear"), body, compactHttp) }
        return (out["archived"] as? JsonPrimitive)?.contentOrNull.orEmpty()
    }
    /** A 409 with a code is the hub refusing the action for a reason it words itself ("Answering", "Main chat already changed"…). */
    private inline fun <T> refusals(block: () -> T): T = try { block() } catch (failure: HubFailure) {
        val code = failure.code
        if (failure.status == 409 && !code.isNullOrBlank()) throw AssistantRefused(code, failure.message)
        throw failure
    }
    /** Pin and conversion routes refuse conflicts (409) and tombstones (410) with stable error codes. */
    private inline fun <T> pinRefusals(block: () -> T): T = try { block() } catch (failure: HubFailure) {
        val code = failure.code
        if ((failure.status == 409 || failure.status == 410) && !code.isNullOrBlank()) {
            throw AssistantRefused(code, failure.message)
        }
        throw failure
    }
    override suspend fun tasks(): List<ScheduledTask> = tasks(tag = null)
    override suspend fun tasks(tag: String?): List<ScheduledTask> {
        val trimmed = tag?.let(ScheduleTags::trim)?.takeIf(String::isNotEmpty)
        return request(
            "GET",
            listOf("api", "v1", "assistant", "tasks"),
            query = trimmed?.let { mapOf("tag" to it) }.orEmpty(),
        ).list("tasks")
    }
    private fun JsonObject.task(): ScheduledTask = JsonCodec.decodeFromJsonElement(getValue("task"))
    override suspend fun saveTask(task: ScheduledTask): ScheduledTask =
        if (task.id.isBlank()) assistant("POST", "tasks", body = task.editable()).task()
        else assistant("PUT", "tasks", taskId(task.id), body = task.editable()).task()
    override suspend fun patchTask(id: String, patch: ScheduledTaskPatch): ScheduledTask =
        assistant("PATCH", "tasks", taskId(id), body = patch.toJson()).task()
    private fun taskId(id: String): String {
        require(id.isNotBlank() && '/' !in id && '\\' !in id && id != "." && id != "..")
        return id
    }
    override suspend fun deleteTask(id: String) { assistant("DELETE", "tasks", taskId(id)) }
    private fun JsonObject.session(): SessionKey {
        val machine = getValue("machine_id").jsonPrimitive.content
        val session = getValue("session_id").jsonPrimitive.content
        require(machine.isNotBlank() && session.isNotBlank())
        return SessionKey(machine, session)
    }
    override suspend fun runTask(id: String) =
        request("POST", listOf("api", "v1", "assistant", "tasks", taskId(id), "run"), buildJsonObject { }, runHttp).session()
    override suspend fun freshTask(id: String): ScheduledTask =
        assistant("POST", "tasks", taskId(id), "fresh", body = buildJsonObject { }).task()
    override suspend fun previewCron(expression: String): CronPreview =
        JsonCodec.decodeFromJsonElement(
            request("GET", listOf("api", "v1", "assistant", "tasks", "cron"), query = mapOf("cron" to expression)),
        )
    override suspend fun revokeTaskStartGrant(id: String, kind: String?): ScheduledTask {
        val body = kind?.trim()?.takeIf(String::isNotEmpty)?.let { buildJsonObject { put("kind", it) } }
        return assistant("DELETE", "tasks", taskId(id), "start-grant", body = body).task()
    }
    override suspend fun skipNextTask(id: String, at: String): ScheduledTask {
        require(at.isNotBlank())
        return skipNextRequest {
            assistant("POST", "tasks", taskId(id), "skip-next", body = buildJsonObject { put("at", at) }).task()
        }
    }
    override suspend fun clearSkipNextTask(id: String, at: String, token: String): ScheduledTask {
        require(at.isNotBlank() && token.isNotBlank())
        return skipNextRequest {
            request(
                method = "DELETE",
                segments = listOf("api", "v1", "assistant", "tasks", taskId(id), "skip-next"),
                query = mapOf("at" to at, "token" to token),
            ).task()
        }
    }
    private inline fun <T> skipNextRequest(block: () -> T): T = try {
        block()
    } catch (failure: HubFailure) {
        when {
            failure.status == 404 || failure.status == 405 || failure.status == 501 ->
                throw ScheduleSkipUnsupportedException(failure.message)
            failure.status == 409 || failure.code == "schedule_skip_changed" ->
                throw ScheduleSkipConflictException(failure.message)
            else -> throw failure
        }
    }
    override suspend fun runs(): List<Run> =
        JsonCodec.decodeFromJsonElement<RunHistory>(assistant("GET", "runs")).effectiveRuns()
    override suspend fun notes(): AssistantNotes = JsonCodec.decodeFromJsonElement(assistant())
    override suspend fun setNotes(text: String) { assistant("PUT", body = buildJsonObject { put("notes", text) }) }
    override suspend fun memory(): List<MemoryFile> = assistant("GET", "memory").list("files")
    override suspend fun memoryCards(): List<MemoryFile> =
        request("GET", listOf("api", "v1", "assistant", "memory"), query = mapOf("view" to "cards")).list("files")
    override suspend fun memoryDreams(): MemoryDreamStatus? = try {
        JsonCodec.decodeFromJsonElement(assistant("GET", "memory", "dreams"))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 403 || failure.status == 405) null else throw failure
    }
    override suspend fun undoMemoryDream(id: String): MemoryDreamStatus = try {
        JsonCodec.decodeFromJsonElement(assistant("POST", "memory", "dreams", memoryName(id), "undo", body = buildJsonObject { }))
    } catch (failure: HubFailure) {
        // A refusal could carry more history than the bounded error body. Read the authoritative result.
        if (failure.status == 409) memoryDreams() ?: throw failure else throw failure
    }
    override suspend fun memoryDreamProposals(): MemoryDreamProposalsResponse? = try {
        JsonCodec.decodeFromJsonElement(assistant("GET", "memory", "dreams", "proposals"))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 403 || failure.status == 405) null else throw failure
    } catch (_: SerializationException) {
        // A malformed payload cannot be shown safely; hide the section instead of failing the memory page.
        null
    } catch (_: IllegalArgumentException) {
        null
    }
    override suspend fun approveMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? =
        decideMemoryDreamProposal(id, "approve")
    override suspend fun rejectMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? =
        decideMemoryDreamProposal(id, "reject")
    private suspend fun decideMemoryDreamProposal(id: String, action: String): MemoryDreamProposalDecisionResponse? = try {
        JsonCodec.decodeFromJsonElement(
            assistant("POST", "memory", "dreams", "proposals", proposalId(id), action, body = buildJsonObject { }),
        )
    } catch (failure: HubFailure) {
        when {
            failure.status == 404 || failure.status == 405 -> null
            failure.status == 403 -> throw MemoryDreamProposalForbiddenException(failure.message)
            failure.status == 409 -> throw MemoryDreamProposalConflictException(failure.code, failure.message)
            failure.status == 422 -> throw MemoryDreamProposalDeniedException(failure.message)
            else -> throw failure
        }
    } catch (error: SerializationException) {
        throw HubFailure(HubError.Protocol, "invalid memory suggestion response", cause = error, retryable = false)
    }
    private fun memoryName(name: String): String {
        require(name.isNotBlank() && name != "." && name != ".." && '/' !in name && '\\' !in name)
        return name
    }
    private fun proposalId(id: String): String {
        require(id.isNotBlank() && id != "." && id != "..")
        return id
    }
    override suspend fun saveMemory(name: String, content: String) {
        assistant("PUT", "memory", memoryName(name), body = buildJsonObject { put("content", content) })
    }
    override suspend fun editMemory(name: String, edit: MemoryEdit): MemoryFile =
        JsonCodec.decodeFromJsonElement(assistant("PATCH", "memory", memoryName(name), body = buildJsonObject {
            put("revision", edit.revision)
            edit.title?.let { put("title", it) }
            edit.category?.let { put("category", it) }
            edit.body?.let { put("body", it) }
        }))
    override suspend fun deleteMemory(name: String) { assistant("DELETE", "memory", memoryName(name)) }
    override suspend fun places(): List<SavedPlace> = assistant("GET", "places").list("places")
    private fun placeId(id: String): String {
        require(id.isNotBlank() && id != "." && id != ".." && '/' !in id && '\\' !in id)
        return id
    }
    private fun SavedPlace.writeBody(): JsonObject = buildJsonObject {
        put("name", name)
        put("address", address)
        put("latitude", latitude)
        put("longitude", longitude)
        put("radius_meters", radiusMeters)
    }
    override suspend fun savePlace(place: SavedPlace): SavedPlace {
        val body = place.writeBody()
        val out = if (place.id.isBlank()) assistant("POST", "places", body = body)
        else assistant("PUT", "places", placeId(place.id), body = body)
        return JsonCodec.decodeFromJsonElement(out.getValue("place"))
    }
    override suspend fun deletePlace(id: String) { assistant("DELETE", "places", placeId(id)) }
    override suspend fun skills(): AssistantSkills = try {
        val out = request("GET", listOf("api", "v1", "skills"))
        AssistantSkills((out["machine_id"] as? JsonPrimitive)?.contentOrNull.orEmpty(), (out["machine"] as? JsonPrimitive)?.contentOrNull,
            out.list<AgentSkill>("skills").filter { it.name.isNotBlank() })
    } catch (failure: HubFailure) {
        // 409 (no machine runs the assistant) and 502 (its node did not answer) carry the hub's reason, fit to show.
        val code = failure.code
        if ((failure.status == 409 || (failure.status ?: 0) >= 500) && !code.isNullOrBlank()) throw AssistantRefused(code, failure.message)
        throw failure
    }

    override suspend fun agentHighlights() = try {
        request("GET", listOf("api", "v1", "agents", "highlights")).highlightSections()
    } catch (error: HubFailure) {
        if (error.status == 404 || error.status == 405) throw UnsupportedOperationException(error)
        throw error
    }

    override suspend fun knowledgeOverview() =
        request("GET", listOf("api", "v1", "kb", "stats")).knowledgeOverview()

    override suspend fun usageDays(days: Int): UsageDays {
        require(days in 1..371) { "days is 1 to 371" }
        val answer = request("GET", listOf("api", "v1", "usage", "days"), query = mapOf("days" to days.toString()))
        return JsonCodec.decodeFromJsonElement(answer.getValue("usage"))
    }

    override suspend fun usageHours(days: Int): UsageHours {
        require(days in 1..7) { "days is 1 to 7" }
        val answer = request("GET", listOf("api", "v1", "usage", "hours"), query = mapOf("days" to days.toString()))
        return JsonCodec.decodeFromJsonElement(answer.getValue("usage"))
    }

    override suspend fun usageProjects(): UsageProjects? = try {
        val answer = request("GET", listOf("api", "v1", "usage", "projects"))
        JsonCodec.decodeFromJsonElement<UsageProjects>(answer.getValue("usage")).takeIf { it.ranges.isNotEmpty() }
    } catch (failure: HubFailure) {
        if (failure.status == 404) null else throw failure
    }

    override suspend fun usageProjectDetail(key: String): UsageProjectDetail {
        require(key.isNotBlank()) { "project key is required" }
        val answer = request("GET", listOf("api", "v1", "usage", "projects", "detail"), query = mapOf("key" to key))
        return JsonCodec.decodeFromJsonElement(answer.getValue("usage"))
    }

    override suspend fun usageAnnualReview(year: Int?): AnnualReview? {
        if (year != null) require(year >= 2020) { "year must be >= 2020" }
        return try {
            val query = year?.let { mapOf("year" to it.toString()) } ?: emptyMap()
            val answer = request("GET", listOf("api", "v1", "usage", "annual-review"), query = query)
            JsonCodec.decodeFromJsonElement<AnnualReview>(answer)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 501 || failure.status == null) null else throw failure
        } catch (_: IOException) {
            null
        }
    }

    override suspend fun markAnnualReviewSeen(year: Int): Int? {
        require(year >= 2020) { "year must be >= 2020" }
        return try {
            val answer = request(
                "PUT",
                listOf("api", "v1", "usage", "annual-review", "seen"),
                body = buildJsonObject { put("year", year) },
            )
            JsonCodec.decodeFromJsonElement<AnnualReviewSeenReply>(answer).seenYear
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 501 || failure.status == 403 || failure.status == null) null
            else throw failure
        } catch (_: IOException) {
            null
        }
    }

    override suspend fun conversationTopics(session: SessionKey): persona.core.contracts.ConversationTopicsRead {
        require(session.sessionId.isNotBlank()) { "session id is required" }
        return try {
            JsonCodec.decodeFromJsonElement(assistant("GET", "conversations", session.sessionId, "topics"))
        } catch (failure: HubFailure) {
            val code = failure.code
            if (failure.status == 503 || (failure.status == 404 && code.isNullOrBlank())) {
                persona.core.contracts.ConversationTopicsRead(
                    capability = persona.core.contracts.ConversationTopicsCapability.Unavailable,
                )
            } else if (!code.isNullOrBlank()) {
                throw AssistantRefused(code, failure.message)
            } else {
                throw failure
            }
        }
    }

    override suspend fun refreshConversationTopics(session: SessionKey) {
        require(session.sessionId.isNotBlank()) { "session id is required" }
        try {
            assistant("POST", "conversations", session.sessionId, "topics", "refresh", body = buildJsonObject { })
        } catch (failure: HubFailure) {
            val code = failure.code
            if (!code.isNullOrBlank()) throw AssistantRefused(code, failure.message)
            throw failure
        }
    }

    override suspend fun addConversationTopic(
        session: SessionKey,
        input: persona.core.contracts.ConversationTopicAddInput,
    ): persona.core.contracts.ConversationTopicsRead {
        require(session.sessionId.isNotBlank()) { "session id is required" }
        val payload = buildJsonObject {
            put("expected_version", input.expectedVersion)
            put("title", input.title)
            put("status", input.status.raw)
            input.resolution?.takeIf(String::isNotBlank)?.let { put("resolution", it) }
        }
        return try {
            JsonCodec.decodeFromJsonElement(assistant("POST", "conversations", session.sessionId, "topics", "items", body = payload))
        } catch (failure: HubFailure) {
            val code = failure.code
            if (!code.isNullOrBlank()) throw AssistantRefused(code, failure.message)
            throw failure
        }
    }

    override suspend fun patchConversationTopic(
        session: SessionKey,
        itemId: String,
        input: persona.core.contracts.ConversationTopicPatchInput,
    ): persona.core.contracts.ConversationTopicsRead {
        require(session.sessionId.isNotBlank()) { "session id is required" }
        require(itemId.isNotBlank()) { "topic id is required" }
        val payload = buildJsonObject {
            put("expected_version", input.expectedVersion)
            input.title?.let { put("title", it) }
            input.status?.let { put("status", it.raw) }
            input.resolution?.let { put("resolution", it) }
            input.deleted?.let { put("deleted", it) }
        }
        return try {
            JsonCodec.decodeFromJsonElement(
                assistant("PATCH", "conversations", session.sessionId, "topics", "items", itemId, body = payload),
            )
        } catch (failure: HubFailure) {
            val code = failure.code
            if (!code.isNullOrBlank()) throw AssistantRefused(code, failure.message)
            throw failure
        }
    }

    override suspend fun taskTrust(): List<TaskTrustKind> = try {
        request("GET", listOf("api", "v1", "task-trust")).list("kinds")
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) throw GovernanceUnsupportedException("Task trust unavailable") else throw failure
    }

    override suspend fun revokeTaskTrust(key: String) {
        require(key.isNotBlank())
        request("DELETE", listOf("api", "v1", "task-trust"), query = mapOf("key" to key))
    }

    override suspend fun leaders(): List<DirectionLeader> = try {
        assistant("GET", "leaders").list("leaders")
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) throw GovernanceUnsupportedException("Leaders unavailable") else throw failure
    }

    override suspend fun directionNotes(id: String): DirectionLeader? {
        require(id.isNotBlank() && '/' !in id && '\\' !in id)
        return try {
            JsonCodec.decodeFromJsonElement<DirectionLeader>(assistant("GET", "directions", id))
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) null else throw failure
        }
    }

    override suspend fun updateDirectionNotes(id: String, notes: String, notesAt: String?): DirectionNotesResult {
        require(id.isNotBlank() && '/' !in id && '\\' !in id)
        checkScope()
        val url = base.newBuilder().apply {
            listOf("api", "v1", "assistant", "directions", id, "notes").forEach(::addPathSegment)
            pinnedManager?.let { setQueryParameter(ManagerQuery, it) }
        }.build().withRequestManager()
        val payload = buildJsonObject {
            put("notes", notes)
            put("notes_at", notesAt?.let(::JsonPrimitive) ?: JsonNull)
        }.toString().toRequestBody("application/json".toMediaType())
        val req = Request.Builder().url(url).header("Authorization", "Bearer $token")
            .apply { pinnedManager?.takeIf(String::isNotBlank)?.let { header(ManagerHeader, it) } }
            .put(payload).build()
        return http.newCall(req).awaitResponse().use { response ->
            checkScope()
            val text = response.body?.string().orEmpty()
            if (response.code == 409) {
                val obj = runCatching { JsonCodec.parseToJsonElement(text).jsonObject }.getOrNull()
                if ((obj?.get("code") as? JsonPrimitive)?.contentOrNull == "notes_changed") {
                    val msg = (obj["error"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
                        ?: "Direction notes changed elsewhere"
                    val curNotes = (obj["notes"] as? JsonPrimitive)?.contentOrNull.orEmpty()
                    val curAt = (obj["notes_at"] as? JsonPrimitive)?.contentOrNull
                    throw DirectionNotesConflictException(msg, curNotes, curAt)
                }
            }
            if (!response.isSuccessful) {
                val parsed = runCatching { JsonCodec.parseToJsonElement(text).jsonObject }.getOrNull()
                val msg = (parsed?.get("error") as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank)
                    ?: "HTTP ${response.code}"
                val code = (parsed?.get("code") as? JsonPrimitive)?.contentOrNull
                throw HubFailure(HubError.Protocol, msg, status = response.code, code = code)
            }
            val obj = if (text.isBlank()) buildJsonObject { } else JsonCodec.parseToJsonElement(text).jsonObject
            JsonCodec.decodeFromJsonElement(obj)
        }
    }

    override suspend fun repositories(): RepositoryCatalog = try {
        JsonCodec.decodeFromJsonElement(assistant("GET", "repositories"))
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) throw GovernanceUnsupportedException("Repositories unavailable") else throw failure
    }

    override suspend fun repositoryProviders(): List<RepositoryProvider> = try {
        assistant("GET", "repositories", "providers").list<RepositoryProvider>("providers")
            .ifEmpty { DefaultRepositoryProviders }
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405) DefaultRepositoryProviders else throw failure
    }

    override suspend fun previewRepository(url: String, provider: String): RepositoryPreview {
        val body = buildJsonObject {
            put("url", url.trim())
            put("provider", provider.trim())
        }
        return JsonCodec.decodeFromJsonElement(assistant("POST", "repositories", "preview", body = body))
    }

    private fun repoId(id: String): String {
        require(id.isNotBlank() && id != "." && id != ".." && '/' !in id && '\\' !in id)
        return id
    }

    override suspend fun createRepository(input: RepositoryInput): RepositoryBinding =
        JsonCodec.decodeFromJsonElement(assistant("POST", "repositories", body = input.toJson()).getValue("repository"))

    override suspend fun updateRepository(id: String, input: RepositoryInput): RepositoryBinding =
        JsonCodec.decodeFromJsonElement(assistant("PUT", "repositories", repoId(id), body = input.toJson()).getValue("repository"))

    override suspend fun deleteRepository(id: String): RepositoryRemoval =
        JsonCodec.decodeFromJsonElement(assistant("DELETE", "repositories", repoId(id)))

    override suspend fun restoreRepository(id: String, receipt: String): RepositoryBinding {
        require(receipt.isNotBlank())
        return JsonCodec.decodeFromJsonElement(
            assistant("POST", "repositories", repoId(id), "restore", body = buildJsonObject { put("receipt", receipt) })
                .getValue("repository"),
        )
    }

    private fun explicitCapabilityManager(): String =
        pinnedManager?.trim()?.takeIf(String::isNotEmpty) ?: ManagerRoster.ASSISTANT_MANAGER

    private suspend inline fun <T> capabilityCall(
        onSensitiveLocked: Boolean = false,
        onToolSurfaceConflict: Boolean = false,
        block: () -> T,
    ): T = try {
        block()
    } catch (failure: HubFailure) {
        when {
            failure.status == 404 || failure.status == 405 || failure.status == 501 ->
                throw CapabilityUnsupportedException(failure.message)
            failure.status == 403 ->
                throw CapabilityForbiddenException(failure.message)
            onSensitiveLocked && failure.status == 422 ->
                throw CapabilitySensitiveLockedException(failure.message)
            onToolSurfaceConflict && failure.status == 409 ->
                throw ToolSurfaceConflictException(failure.code, failure.message)
            else -> throw failure
        }
    }

    override suspend fun capabilityUsage(
        window: CapabilityWindow,
        scene: CapabilityScene,
    ): CapabilityUsage {
        require(window != CapabilityWindow.UNKNOWN) { "Capability window must be known" }
        require(scene != CapabilityScene.UNKNOWN) { "Capability scene must be known" }
        return capabilityCall {
            decodeCapabilityUsage(
                request(
                    method = "GET",
                    segments = listOf("api", "v1", "assistant", "capabilities", "usage"),
                    query = mapOf("window" to window.wire, "scene" to scene.wire),
                    manager = explicitCapabilityManager(),
                ),
            )
        }
    }

    override suspend fun capabilityPinning(): CapabilityPinning = capabilityCall {
        decodeCapabilityPinning(
            request(
                method = "GET",
                segments = listOf("api", "v1", "assistant", "capabilities", "pinning"),
                manager = explicitCapabilityManager(),
            ),
        )
    }

    override suspend fun updateCapabilityPinning(update: CapabilityPinUpdate): CapabilityPinning =
        capabilityCall(onSensitiveLocked = true) {
            decodeCapabilityPinning(
                request(
                    method = "PUT",
                    segments = listOf("api", "v1", "assistant", "capabilities", "pinning"),
                    body = update.toJson(),
                    manager = explicitCapabilityManager(),
                ),
            )
        }

    override suspend fun toolVisibility(): ToolVisibilityPolicies = capabilityCall {
        decodeToolVisibilityEnvelope(
            request(
                method = "GET",
                segments = listOf("api", "v1", "assistant", "tool-visibility"),
                manager = explicitCapabilityManager(),
            ),
        )
    }

    override suspend fun updateToolVisibility(policies: ToolVisibilityPolicies): ToolVisibilityPolicies =
        capabilityCall {
            decodeToolVisibilityEnvelope(
                request(
                    method = "PUT",
                    segments = listOf("api", "v1", "assistant", "tool-visibility"),
                    body = encodeToolVisibilityEnvelope(policies),
                    manager = explicitCapabilityManager(),
                ),
            )
        }

    override suspend fun toolSurface(): ToolSurfaceStatus = capabilityCall {
        decodeToolSurfaceStatus(
            request(
                method = "GET",
                segments = listOf("api", "v1", "assistant", "capabilities", "tool-surface"),
                manager = explicitCapabilityManager(),
            ),
        )
    }

    override suspend fun updateToolSurface(
        mode: ToolSurfaceMode,
        expectedMode: ToolSurfaceMode,
    ): ToolSurfaceStatus {
        require(mode != ToolSurfaceMode.UNKNOWN) { "Tool surface mode must be known" }
        require(expectedMode != ToolSurfaceMode.UNKNOWN) { "Expected tool surface mode must be known" }
        return capabilityCall(onToolSurfaceConflict = true) {
            decodeToolSurfaceStatus(
                request(
                    method = "PUT",
                    segments = listOf("api", "v1", "assistant", "capabilities", "tool-surface"),
                    body = ToolSurfaceUpdate(mode = mode, expectedMode = expectedMode).toJson(),
                    manager = explicitCapabilityManager(),
                ),
            )
        }
    }

    override suspend fun managedMcpServers(): ManagedMcpServers = capabilityCall {
        decodeManagedMcpServers(
            request(
                method = "GET",
                segments = listOf("api", "v1", "assistant", "capabilities", "mcp-servers"),
                manager = explicitCapabilityManager(),
            ),
        )
    }

    override suspend fun updateManagedMcpServer(update: McpServerUpdate): ManagedMcpServers =
        capabilityCall {
            decodeManagedMcpServers(
                request(
                    method = "PUT",
                    segments = listOf("api", "v1", "assistant", "capabilities", "mcp-servers"),
                    body = update.toJson(),
                    manager = explicitCapabilityManager(),
                ),
            )
        }

    companion object {
        internal const val MODEL_PICK_TIMEOUT_SECONDS = 40L
        internal const val MODELS_TIMEOUT_SECONDS = 75L
    }
}
