@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts

import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * Lightweight worker entry inside `GET /api/v1/sessions/{mid}/{sid}/info` (`swarm_workers`).
 * Strictly preserves the legacy `{name, state}` contract.
 */
@KeepGeneratedSerializer
@Serializable(with = SwarmWorkerSerializer::class)
data class SwarmWorker(
    @SerialName("name") val name: String = "",
    @WireEnum("working", "waiting", "stopped", "unknown")
    @SerialName("state") val state: String = "unknown",
)

object SwarmWorkerSerializer : WireSerializer<SwarmWorker>(SwarmWorker.generatedSerializer())

/**
 * Lightweight Swarm summary returned inside `SessionInfo.swarm` or synthesized from `/swarm?summary=1`.
 * `active` counts only workers (`workingCount + waitingCount > 0`) so ended swarms whose coordinator stays
 * idle in mentions mode are not treated as active.
 */
@KeepGeneratedSerializer
@Serializable(with = SwarmSummarySerializer::class)
data class SwarmSummary(
    @SerialName("present") val present: Boolean = false,
    @SerialName("swarm_id") val swarmId: String? = null,
    @SerialName("title") val title: String? = null,
    @SerialName("active") val active: Boolean = false,
    @SerialName("worker_count") val workerCount: Int = 0,
    @SerialName("working_count") val workingCount: Int = 0,
    @SerialName("waiting_count") val waitingCount: Int = 0,
    @SerialName("stopped_count") val stoppedCount: Int = 0,
    @SerialName("member_count") val memberCount: Int = 0,
)

object SwarmSummarySerializer : WireSerializer<SwarmSummary>(SwarmSummary.generatedSerializer())

/** Metadata from `swarm.json`. */
@KeepGeneratedSerializer
@Serializable(with = SwarmMetaSerializer::class)
data class SwarmMeta(
    @SerialName("swarm_id") val swarmId: String? = null,
    @SerialName("title") val title: String? = null,
    @SerialName("backend") val backend: String? = null,
    @SerialName("version") val version: Int? = null,
    @WireTime @SerialName("created_at") val createdAt: String? = null,
)

object SwarmMetaSerializer : WireSerializer<SwarmMeta>(SwarmMeta.generatedSerializer())

/** Top-level Swarm goal (`plan.json -> goal`). */
@KeepGeneratedSerializer
@Serializable(with = SwarmGoalSerializer::class)
data class SwarmGoal(
    @SerialName("title") val title: String? = null,
    @SerialName("line") val line: String? = null,
) {
    val hasContent: Boolean get() = !title.isNullOrBlank() || !line.isNullOrBlank()
}

object SwarmGoalSerializer : WireSerializer<SwarmGoal>(SwarmGoal.generatedSerializer())

/** Logical workstream grouping in `plan.json -> threads`. */
@KeepGeneratedSerializer
@Serializable(with = SwarmThreadSerializer::class)
data class SwarmThread(
    @SerialName("id") val id: String = "",
    @SerialName("title") val title: String? = null,
    @SerialName("goal") val goal: String? = null,
    @SerialName("tasks") val tasks: List<String> = emptyList(),
)

object SwarmThreadSerializer : WireSerializer<SwarmThread>(SwarmThread.generatedSerializer())

/** Swarm plan (`plan.json`). */
@KeepGeneratedSerializer
@Serializable(with = SwarmPlanSerializer::class)
data class SwarmPlan(
    @SerialName("goal") val goal: SwarmGoal? = null,
    @SerialName("tasks") val tasks: Map<String, String> = emptyMap(),
    @SerialName("threads") val threads: List<SwarmThread> = emptyList(),
) {
    val hasContent: Boolean get() = goal?.hasContent == true || tasks.isNotEmpty() || threads.isNotEmpty()
}

object SwarmPlanSerializer : WireSerializer<SwarmPlan>(SwarmPlan.generatedSerializer())

/** One member (coordinator or worker) on the Swarm roster. */
@KeepGeneratedSerializer
@Serializable(with = SwarmMemberSerializer::class)
data class SwarmMember(
    @SerialName("name") val name: String = "",
    @SerialName("role") val role: String = "",
    @WireEnum("working", "waiting", "stopped", "unknown")
    @SerialName("state") val state: String = "unknown",
    @SerialName("phase") val phase: String? = null,
    @SerialName("wake_mode") val wakeMode: String? = null,
    @SerialName("desired_state") val desiredState: String? = null,
    @SerialName("workspace_mode") val workspaceMode: String? = null,
    @SerialName("killed") val killed: Boolean = false,
    @SerialName("model") val model: String? = null,
    @SerialName("applied_model") val appliedModel: String? = null,
    @SerialName("desired_model") val desiredModel: String? = null,
    @SerialName("conversation_id") val conversationId: String? = null,
    @SerialName("session_id") val sessionId: String? = null,
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("wait_since") val waitSince: Long? = null,
    @SerialName("last_read_seq") val lastReadSeq: Long = 0L,
    @SerialName("last_post_seq") val lastPostSeq: Long = 0L,
) {
    val isCoordinator: Boolean get() = role.equals("coordinator", ignoreCase = true)
    val isWorker: Boolean get() = role.equals("worker", ignoreCase = true) || (!isCoordinator && !name.equals("coordinator", ignoreCase = true))

    /** Preferred model label for display: applied model first, then reported model, then desired model. */
    val displayModel: String?
        get() = appliedModel?.trim()?.takeIf(String::isNotEmpty)
            ?: model?.trim()?.takeIf(String::isNotEmpty)
            ?: desiredModel?.trim()?.takeIf(String::isNotEmpty)

    /** Resolves an openable child session key when `sessionId` and a target machine are known. */
    fun openableSessionKey(boardMachineId: String?, fallbackMachineId: String? = null): SessionKey? {
        val sid = sessionId?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val mid = machineId?.trim()?.takeIf(String::isNotEmpty)
            ?: boardMachineId?.trim()?.takeIf(String::isNotEmpty)
            ?: fallbackMachineId?.trim()?.takeIf(String::isNotEmpty)
            ?: return null
        return SessionKey(mid, sid)
    }
}

object SwarmMemberSerializer : WireSerializer<SwarmMember>(SwarmMember.generatedSerializer())

/**
 * One message posted to the shared Swarm message board (`board.jsonl`).
 * `time` is passed through verbatim (e.g. `"2026-12-17 01:53:16"` or RFC3339) without strict RFC3339 coercion.
 */
@KeepGeneratedSerializer
@Serializable(with = SwarmMessageSerializer::class)
data class SwarmMessage(
    @SerialName("seq") val seq: Long = 0L,
    @SerialName("agent") val agent: String = "",
    @SerialName("text") val text: String = "",
    @SerialName("time") val time: String? = null,
    @SerialName("kind") val kind: String? = null,
    @SerialName("request_id") val requestId: String? = null,
)

object SwarmMessageSerializer : WireSerializer<SwarmMessage>(SwarmMessage.generatedSerializer())

/**
 * Unified read-only Swarm Board payload returned by both:
 * - `GET /api/v1/sessions/{mid}/{sid}/swarm`
 * - `GET /api/v1/assistant/conversations/{id}/swarm`
 */
@KeepGeneratedSerializer
@Serializable(with = SwarmBoardResponseSerializer::class)
data class SwarmBoardResponse(
    @SerialName("present") val present: Boolean = false,
    @SerialName("active") val active: Boolean = false,
    @SerialName("machine_id") val machineId: String? = null,
    @SerialName("session_id") val sessionId: String? = null,
    @SerialName("latest_seq") val latestSeq: Long = 0L,
    @SerialName("has_more") val hasMore: Boolean = false,
    @SerialName("truncated") val truncated: Boolean = false,
    @SerialName("swarm") val swarm: SwarmMeta? = null,
    @SerialName("plan") val plan: SwarmPlan? = null,
    @SerialName("members") val members: List<SwarmMember> = emptyList(),
    @SerialName("messages") val messages: List<SwarmMessage> = emptyList(),
) {
    val workers: List<SwarmMember> get() = members.filter { it.isWorker }

    /** Builds a lightweight [SwarmSummary] from this board response (including `summary=1` probes). */
    fun toSummary(): SwarmSummary {
        if (!present) return SwarmSummary(present = false)
        val workerList = workers
        val working = workerList.count { it.state == "working" }
        val waiting = workerList.count { it.state == "waiting" }
        val stopped = workerList.count { it.state == "stopped" }
        return SwarmSummary(
            present = true,
            swarmId = swarm?.swarmId,
            title = swarm?.title,
            active = active,
            workerCount = workerList.size,
            workingCount = working,
            waitingCount = waiting,
            stoppedCount = stopped,
            memberCount = members.size,
        )
    }
}

object SwarmBoardResponseSerializer : WireSerializer<SwarmBoardResponse>(SwarmBoardResponse.generatedSerializer())

/** Whether [SessionInfo] reports an attached Swarm via either `swarm` or legacy `swarm_workers`. */
val SessionInfo.hasSwarm: Boolean get() = swarm?.present == true || swarmWorkers.isNotEmpty()

/** Returns [SessionInfo.swarm] when present, or synthesizes a summary from legacy [SessionInfo.swarmWorkers]. */
fun SessionInfo.effectiveSwarmSummary(): SwarmSummary? {
    swarm?.takeIf { it.present }?.let { return it }
    if (swarmWorkers.isEmpty()) return null
    val working = swarmWorkers.count { it.state == "working" }
    val waiting = swarmWorkers.count { it.state == "waiting" }
    val stopped = swarmWorkers.count { it.state == "stopped" }
    return SwarmSummary(
        present = true,
        active = (working + waiting) > 0,
        workerCount = swarmWorkers.size,
        workingCount = working,
        waitingCount = waiting,
        stoppedCount = stopped,
        memberCount = swarmWorkers.size,
    )
}
