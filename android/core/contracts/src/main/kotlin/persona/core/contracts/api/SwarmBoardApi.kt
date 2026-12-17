package persona.core.contracts.api

import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse

/** Result of reading a Swarm Board snapshot or incremental slice. */
sealed interface SwarmBoardReadResult {
    data class Loaded(val board: SwarmBoardResponse) : SwarmBoardReadResult

    /** Hub or node does not expose the route (404 / 405 / 410 / 501) or conversation is hidden. */
    data object Unsupported : SwarmBoardReadResult

    /** Access denied by hub permissions (401 / 403). */
    data class Forbidden(val message: String) : SwarmBoardReadResult

    /** Retryable offline (503), network, or server error. */
    data class Failed(val message: String) : SwarmBoardReadResult
}

/**
 * Read-only Swarm Board API supporting both Coding Agent sessions and Persona Assistant conversations:
 * - `GET /api/v1/sessions/{mid}/{sid}/swarm`
 * - `GET /api/v1/assistant/conversations/{id}/swarm`
 */
interface SwarmBoardApi {
    suspend fun sessionSwarm(
        session: SessionKey,
        sinceSeq: Long = 0L,
        limit: Int? = null,
        summary: Boolean = false,
    ): SwarmBoardReadResult

    suspend fun assistantSwarm(
        conversationId: String,
        machineId: String? = null,
        manager: String? = null,
        sinceSeq: Long = 0L,
        limit: Int? = null,
        summary: Boolean = false,
    ): SwarmBoardReadResult
}
