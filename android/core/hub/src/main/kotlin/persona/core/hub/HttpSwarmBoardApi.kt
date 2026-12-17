package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.Response
import persona.core.contracts.GroupKeys
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult

private const val SWARM_BOARD_TIMEOUT_SECONDS = 20L
private const val MAX_SWARM_BOARD_LIMIT = 500

/**
 * Production HTTP transport for the unified read-only Swarm Board API:
 * - Coding Agent & general sessions: `GET /api/v1/sessions/{mid}/{sid}/swarm`
 * - Persona Assistant conversations: `GET /api/v1/assistant/conversations/{id}/swarm`
 *
 * Strips multi-hub group prefixes (`GroupKeys.raw`), tolerates unknown/missing wire fields via [JsonCodec]
 * and [SwarmBoardResponse.serializer], degrades `404/405/410/501` to [SwarmBoardReadResult.Unsupported],
 * and exposes `503`/network errors as retryable [SwarmBoardReadResult.Failed].
 */
class HttpSwarmBoardApi internal constructor(
    private val execute: suspend (
        path: String,
        headers: Map<String, String>,
        readTimeoutSeconds: Long?,
    ) -> Response,
    private val isCurrent: () -> Boolean = { true },
) : SwarmBoardApi {
    constructor(
        connection: OkHttpHubConnection,
        isCurrent: () -> Boolean = { true },
    ) : this(
        execute = { path, headers, readTimeoutSeconds ->
            connection.request(
                path = path,
                method = "GET",
                body = null,
                headers = headers,
                readTimeoutSeconds = readTimeoutSeconds,
            )
        },
        isCurrent = isCurrent,
    )

    override suspend fun sessionSwarm(
        session: SessionKey,
        sinceSeq: Long,
        limit: Int?,
        summary: Boolean,
    ): SwarmBoardReadResult {
        checkCurrent()
        val rawMachine = GroupKeys.raw(session.machineId).trim()
        val cleanSession = session.sessionId.trim()
        if (rawMachine.isEmpty() || cleanSession.isEmpty()) return SwarmBoardReadResult.Unsupported
        val path = sessionSwarmPath(rawMachine, cleanSession, sinceSeq, limit, summary)
        return fetch(path, headers = emptyMap())
    }

    override suspend fun assistantSwarm(
        conversationId: String,
        machineId: String?,
        manager: String?,
        sinceSeq: Long,
        limit: Int?,
        summary: Boolean,
    ): SwarmBoardReadResult = withContext(RequestManager("")) {
        checkCurrent()
        val cleanConversation = conversationId.trim()
        if (cleanConversation.isEmpty()) return@withContext SwarmBoardReadResult.Unsupported
        val rawMachine = machineId?.let { GroupKeys.raw(it).trim() }?.takeIf(String::isNotEmpty)
        val path = assistantSwarmPath(cleanConversation, rawMachine, sinceSeq, limit, summary)
        val headers = manager?.trim()?.takeIf(String::isNotEmpty)
            ?.let { mapOf(ManagerHeader to it) }
            ?: emptyMap()
        fetch(path, headers = headers)
    }

    private suspend fun fetch(path: String, headers: Map<String, String>): SwarmBoardReadResult {
        return try {
            val raw = execute(path, headers, SWARM_BOARD_TIMEOUT_SECONDS).use { response ->
                checkCurrent()
                when (response.code) {
                    404, 405, 410, 501 -> return SwarmBoardReadResult.Unsupported
                    401, 403 -> return SwarmBoardReadResult.Forbidden(failureMessage(HubFailure.from(response)))
                }
                if (!response.isSuccessful) throw HubFailure.from(response)
                response.body?.string().orEmpty()
            }
            val parsed = JsonCodec.decodeFromString(SwarmBoardResponse.serializer(), raw)
            SwarmBoardReadResult.Loaded(parsed)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            when {
                isUnsupported(failure) -> SwarmBoardReadResult.Unsupported
                failure.status == 401 || failure.status == 403 -> SwarmBoardReadResult.Forbidden(failureMessage(failure))
                else -> SwarmBoardReadResult.Failed(failureMessage(failure))
            }
        } catch (error: Exception) {
            SwarmBoardReadResult.Failed(error.message.orEmpty().ifBlank { "Unable to load swarm board" })
        }
    }

    private fun isUnsupported(failure: HubFailure): Boolean =
        failure.status == 404 ||
            failure.status == 405 ||
            failure.status == 410 ||
            failure.status == 501 ||
            (failure.status == 503 && failure.code == "not_supported")

    private fun failureMessage(failure: HubFailure): String =
        failure.detail?.takeIf(String::isNotBlank)
            ?: failure.message.takeIf(String::isNotBlank)
            ?: failure.original?.takeIf(String::isNotBlank)
            ?: "HTTP ${failure.status ?: 0}"

    private fun checkCurrent() {
        if (!isCurrent()) throw CancellationException("Pairing changed")
    }

    private fun sessionSwarmPath(
        rawMachine: String,
        sessionId: String,
        sinceSeq: Long,
        limit: Int?,
        summary: Boolean,
    ): String {
        val built = HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .addPathSegments("api/v1/sessions")
            .addPathSegment(rawMachine)
            .addPathSegment(sessionId)
            .addPathSegment("swarm")
            .applySwarmQuery(sinceSeq = sinceSeq, limit = limit, summary = summary)
            .build()
        return encodedPathAndQuery(built)
    }

    private fun assistantSwarmPath(
        conversationId: String,
        rawMachine: String?,
        sinceSeq: Long,
        limit: Int?,
        summary: Boolean,
    ): String {
        val built = HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .addPathSegments("api/v1/assistant/conversations")
            .addPathSegment(conversationId)
            .addPathSegment("swarm")
            .apply {
                rawMachine?.let { addQueryParameter("machine_id", it) }
            }
            .applySwarmQuery(sinceSeq = sinceSeq, limit = limit, summary = summary)
            .build()
        return encodedPathAndQuery(built)
    }

    private fun HttpUrl.Builder.applySwarmQuery(
        sinceSeq: Long,
        limit: Int?,
        summary: Boolean,
    ): HttpUrl.Builder = apply {
        if (sinceSeq > 0L) addQueryParameter("since_seq", sinceSeq.toString())
        if (limit != null) addQueryParameter("limit", limit.coerceIn(0, MAX_SWARM_BOARD_LIMIT).toString())
        if (summary) addQueryParameter("summary", "1")
    }

    private fun encodedPathAndQuery(url: HttpUrl): String = buildString {
        append(url.encodedPath)
        url.encodedQuery?.takeIf(String::isNotEmpty)?.let { query ->
            append('?')
            append(query)
        }
    }
}
