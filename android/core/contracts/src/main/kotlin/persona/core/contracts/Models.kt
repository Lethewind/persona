@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)

package persona.core.contracts

import persona.core.contracts.generated.TodoCardLink
import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.VoiceLintEditReason
import persona.core.contracts.generated.VoiceLintReport
import kotlinx.serialization.SerialName
import kotlinx.serialization.Transient
import kotlinx.serialization.Serializable
import kotlinx.serialization.KeepGeneratedSerializer
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import java.time.Instant
import java.time.OffsetDateTime

// Wire types mirror docs/protocol/protocol.md and tolerate optional enhancements according to D5.

/** How long past its reset a usage-limit wait still counts (the hub's limitResumeGrace). */
internal const val USAGE_LIMIT_GRACE_MS = 10 * 60 * 1000L

/**
 * The time half of a usage-limit line (iOS `usageLimitWhen`): "Resets <time>", "Resumes <time>", or "Resumes after
 * the reset". The assistant's rows and card format it; the shared [Session.interrupted] flag does not.
 */
sealed class UsageLimitWhen {
    /** "Resets <time>": nothing continues the turn on its own. */
    data class Resets(val at: Instant) : UsageLimitWhen()
    /** "Resumes <time>": the Agent or the hub continues it. */
    data class Resumes(val at: Instant) : UsageLimitWhen()
    /** No reset time, and something continues it after the reset. */
    data object AfterReset : UsageLimitWhen()
}

val JsonCodec = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
    encodeDefaults = false
}

/**
 * RFC3339 from the hub; D5 treats dates before 2000, including Go zero time, as unset. A hub running in a local zone
 * sends offsets (`+08:00`), and [Instant.parse] before Android 14 accepts only `Z`, so everything goes through
 * [OffsetDateTime], which takes both: trying [Instant.parse] first threw on every offset, and sorting the inbox by time
 * on the main thread took most of every frame on Android 13 and older (#932).
 */
fun parseTime(s: String?): Instant? {
    if (s.isNullOrEmpty()) return null
    val fast = parseRfc3339Fast(s)
    if (fast != ParseTimeFallback) return fast
    val instant = runCatching { OffsetDateTime.parse(s).toInstant() }.recoverCatching { Instant.parse(s) }.getOrNull()
    return instant?.takeUnless { it.isBefore(EarliestTime) }
}

private val EarliestTime: Instant = Instant.parse("2000-01-01T00:00:00Z")
private const val EARLIEST_EPOCH_SEC: Long = 946_684_800L // 2000-01-01T00:00:00Z
private val ParseTimeFallback: Instant = Instant.MIN

/**
 * Zero-allocation fast path for standard RFC 3339 timestamps (`YYYY-MM-DDTHH:MM:SS[.nanos](Z|±HH:MM)`).
 * Returns [ParseTimeFallback] for non-standard inputs so the caller falls back to `java.time`.
 */
private fun parseRfc3339Fast(s: String): Instant? {
    val len = s.length
    if (len < 20) return ParseTimeFallback
    if (s[4] != '-' || s[7] != '-' || (s[10] != 'T' && s[10] != 't') || s[13] != ':' || s[16] != ':') {
        return ParseTimeFallback
    }
    val year = parseDigits(s, 0, 4)
    val month = parseDigits(s, 5, 2)
    val day = parseDigits(s, 8, 2)
    val hour = parseDigits(s, 11, 2)
    val minute = parseDigits(s, 14, 2)
    val second = parseDigits(s, 17, 2)
    if (year < 0 || month !in 1..12 || day < 1 || hour !in 0..23 || minute !in 0..59 || second !in 0..59) {
        return ParseTimeFallback
    }
    if (day > daysInMonth(year, month)) return ParseTimeFallback

    var idx = 19
    var nano = 0
    if (idx < len && s[idx] == '.') {
        idx++
        val fracStart = idx
        var mult = 100_000_000
        while (idx < len) {
            val d = s[idx] - '0'
            if (d !in 0..9) break
            if (mult == 0) return ParseTimeFallback // >9 fractional digits: fallback
            nano += d * mult
            mult /= 10
            idx++
        }
        if (idx == fracStart) return ParseTimeFallback
    }
    if (idx >= len) return ParseTimeFallback

    val offsetSec: Int
    val tz = s[idx]
    if ((tz == 'Z' || tz == 'z') && idx + 1 == len) {
        offsetSec = 0
    } else if ((tz == '+' || tz == '-') && idx + 6 == len && s[idx + 3] == ':') {
        val offH = parseDigits(s, idx + 1, 2)
        val offM = parseDigits(s, idx + 4, 2)
        if (offH !in 0..18 || offM !in 0..59) return ParseTimeFallback
        val total = offH * 3600 + offM * 60
        if (total > 18 * 3600) return ParseTimeFallback
        offsetSec = if (tz == '+') total else -total
    } else {
        return ParseTimeFallback
    }

    val epochDays = daysFromCivil(year, month, day)
    val epochSec = epochDays * 86_400L + hour * 3600L + minute * 60L + second - offsetSec
    if (epochSec < EARLIEST_EPOCH_SEC) return null
    return Instant.ofEpochSecond(epochSec, nano.toLong())
}

private fun parseDigits(s: String, start: Int, count: Int): Int {
    var acc = 0
    for (i in start until start + count) {
        val d = s[i] - '0'
        if (d !in 0..9) return -1
        acc = acc * 10 + d
    }
    return acc
}

private fun daysInMonth(year: Int, month: Int): Int = when (month) {
    1, 3, 5, 7, 8, 10, 12 -> 31
    4, 6, 9, 11 -> 30
    2 -> if ((year % 4 == 0 && year % 100 != 0) || year % 400 == 0) 29 else 28
    else -> 0
}

/** Howard Hinnant's exact civil-date-to-Unix-epoch-days algorithm. */
private fun daysFromCivil(year: Int, month: Int, day: Int): Long {
    val y = (if (month <= 2) year - 1 else year).toLong()
    val era = (if (y >= 0) y else y - 399) / 400
    val yoe = y - era * 400
    val mp = month + (if (month > 2) -3 else 9)
    val doy = (153L * mp + 2) / 5 + day - 1
    val doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
    return era * 146_097L + doe - 719_468L
}

@KeepGeneratedSerializer
@Serializable(with = MachineSerializer::class)
data class Machine(
    @SerialName("id") val id: String,
    @SerialName("name") val name: String = "",
    @SerialName("kind") val kind: String = "",
    @SerialName("icon") val icon: String? = null,
    @SerialName("ssh_host") val sshHost: String? = null,
    @SerialName("online") val online: Boolean = false,
    @SerialName("error") val error: String? = null,
    @SerialName("hostname") val hostname: String? = null,
    @SerialName("os") val os: String? = null,
    @SerialName("herdr_version") val herdrVersion: String? = null,
    @SerialName("claude_version") val claudeVersion: String? = null,
    @WireTime @SerialName("last_seen") val lastSeen: String? = null,
    val arch: String? = null,
    val home: String? = null,
    @SerialName("node_version") val nodeVersion: String? = null,
    val system: MachineSystem? = null,
    @SerialName("node_mismatch") val nodeMismatch: Boolean? = null,
    /** The terminal engine chosen for this machine (docs/integrations/engines.md); hubs send it always, herdr when never chosen. */
    @SerialName("engine") val engine: String = "herdr",
    /**
     * The terminal hosts this machine enables side by side (#2576 / #3302); empty when none are enabled; null from an older
     * hub that only sent [engine]. Resume in Terminal (#5565) reads the empty set as "no terminal engine".
     */
    @SerialName("engine_hosts") val engineHosts: List<String>? = null,
    /** What the node found there; empty from older hubs and nodes, and while the machine is offline. */
    @SerialName("engines") val engines: List<DetectedEngine> = emptyList(),
    /** The hub is installing its own personad build there ("Redeploy"). */
    @SerialName("deploying") val deploying: Boolean = false,
    /** Why the last "Redeploy" did not work. */
    @SerialName("deploy_error") val deployError: String? = null,
    /** Whether the hub would take a "Redeploy" here (docs/operations/node-update.md); false with [deployReason]; null from older hubs. */
    @SerialName("can_deploy") val canDeploy: Boolean? = null,
    @SerialName("deploy_reason") val deployReason: String? = null,
    /** A redeploy's stage: waiting_idle, transferring, restarting or confirming; null from older hubs. */
    @SerialName("deploy_phase") val deployPhase: String? = null,
    /** ego lite on a Mac while the hub's browser plugin is on (docs/plans/plan-ego-browser.md); absent otherwise. */
    @SerialName("browser") val browser: MachineBrowser? = null,
    /** How Cua Driver is on this Mac (docs/extensions/computer-use.md), while the cua extension is on; null elsewhere. */
    @SerialName("computer") val computer: MachineComputer? = null,
    /** `pending` while it waits for the user to say it is theirs (feature machine_trust); absent: confirmed. */
    @SerialName("trust") val trust: String? = null,
    /** What kind of trouble [error] is: node_service_down | link_offline | never_connected | node_outdated. */
    @SerialName("error_code") val errorCode: String? = null,
    /** The manager it belongs to (docs/assistant/managers.md「Ownership」); null from an older hub: the default manager. */
    @SerialName("manager") val manager: String? = null,
    /** SSH to Persona Link eligibility or progress; absent on older hubs and when there is nothing to show. */
    @WireStrict @SerialName("link_switch") val linkSwitch: MachineLinkSwitch? = null,
    /** The default for new sessions among [engineHosts]. Older hubs describe it with [engine]. */
    @SerialName("engine_default") val engineDefault: String? = null,
    /**
     * "Start new Agents as Orca chats" (#17650, docs/integrations/engines.md "Orca chats as New Agent's default") as the
     * hub sends it ([OrcaChatStarts]'s wire values), only while Orca is in [engineHosts], where it applies; null elsewhere
     * and from older hubs. Read through [orcaChatSwitch].
     */
    @SerialName("orca_chat_starts") val orcaChatStarts: String? = null,
) {
    /** The switch: on or off where the hub sends it; null (no switch) where it does not, and for a value this app does not know. */
    val orcaChatSwitch: Boolean? get() = OrcaChatStarts.of(orcaChatStarts)?.on
    val displayName: String get() = name.ifEmpty { id }
    val pending: Boolean get() = trust == "pending"
}

/**
 * `Machine.orca_chat_starts` (#17650, the hub's `proto.OrcaChatStarts`): a closed set. [of] is null for an absent value
 * and for one this app does not know, so a later state is never shown as on or off.
 */
enum class OrcaChatStarts(val wire: String, val on: Boolean) {
    On("on", true),
    Off("off", false);

    companion object {
        fun of(wire: String?): OrcaChatStarts? = entries.firstOrNull { it.wire == wire }
    }
}

/** `Machine.link_switch`: whether this computer can switch from SSH, or where that switch stands. */
@KeepGeneratedSerializer
@Serializable(with = MachineLinkSwitchSerializer::class)
data class MachineLinkSwitch(
    @SerialName("available") val available: Boolean,
    @SerialName("reason") val reason: String? = null,
    /** checking | installing | connecting | rolling_back | succeeded | failed. */
    @SerialName("phase") val phase: String? = null,
    /** A stable reason or failure code, never presented as raw text. */
    @SerialName("error") val error: String? = null,
    /** True means the hub could not prove the computer returned to SSH. */
    @WireStrict @SerialName("rollback_unconfirmed") val rollbackUnconfirmed: Boolean = false,
    @WireTime @SerialName("at") val at: String? = null,
)

/** `GET /api/v1/machines/{id}/browser` (and the machine's `browser`): ego lite there and how far its setup is. */
@Serializable
data class MachineBrowser(
    @SerialName("enabled") val enabled: Boolean = false,
    @SerialName("installed") val installed: Boolean = false,
    @SerialName("version") val version: String? = null,
    /** Its first-run setup is done; [imported], that setup took another browser's data. */
    @SerialName("set_up") val setUp: Boolean = false,
    @SerialName("imported") val imported: Boolean = false,
    /** Chromium's usage statistics: on | off | unknown. */
    @SerialName("analytics") val analytics: String? = null,
    @SerialName("ready") val ready: Boolean = false,
    @SerialName("note") val note: String? = null,
    @SerialName("screen_sharing") val screenSharing: Boolean = false,
    @SerialName("job") val job: MachineJob? = null,
)

/** Installing or opening something on the machine (the page's buttons): the running one, or the last. */
@Serializable
data class MachineJob(
    /** install | open | grant */
    @SerialName("kind") val kind: String = "",
    /** running | done | failed | cancelled */
    @SerialName("state") val state: String = "",
    @SerialName("step") val step: String? = null,
    @SerialName("error") val error: String? = null,
) {
    val running: Boolean get() = state == "running"
}

/**
 * The hub's `proto.Computer`: whether the user turned operating this Mac on, and what its node found when last asked
 * (only for an enabled one). [accessibility] and [screenRecording] are granted | missing | unknown; [desktop] is
 * active | locked | away; [backend] is `cua` or `lcu` (null/empty from older hubs); [note] says in words what is missing.
 */
@Serializable
data class MachineComputer(
    val enabled: Boolean = false,
    val installed: Boolean = false,
    val version: String? = null,
    val daemon: Boolean = false,
    val accessibility: String? = null,
    @SerialName("screen_recording") val screenRecording: String? = null,
    val desktop: String? = null,
    @SerialName("screen_sharing") val screenSharing: Boolean = false,
    val ready: Boolean = false,
    val note: String? = null,
    val backend: String? = null,
    val chatgpt: Boolean = false,
    @SerialName("no_auto_lock") val noAutoLock: Boolean = false,
    @SerialName("screen_x264") val screenX264: Boolean = false,
    val checked: String? = null,
    val job: MachineJob? = null,
)

/** One app always allowed for the assistant on a Mac (`GET /api/v1/machines/{id}/computer/apps`). */
@Serializable
data class ComputerApp(
    @SerialName("bundle_id") val bundleId: String,
    val name: String,
    val at: String? = null,
)

/**
 * `GET /api/v1/machines/{id}/computer/apps` and `DELETE .../computer/apps/revoke/{bundle}`: the saved approvals,
 * the manager that owns them, and whether the hub confirmed the expected manager (`X-Persona-Computer-Apps-Owner`)
 * so revoking is safe against delayed handovers.
 */
data class ComputerAppsAnswer(
    val apps: List<ComputerApp> = emptyList(),
    val manager: String? = null,
    val ownerVerified: Boolean = true,
)

/**
 * One engine the node looked for on its machine (docs/protocol/protocol.md "Engines"); [name] and [note] are shown as given.
 * [state] (Orca's row only, #17037; proto.EngineState) tells installed-and-stopped from not there: read it through
 * `Engines.state`, which turns a state this build does not know into unknown.
 */
@KeepGeneratedSerializer
@Serializable(with = DetectedEngineSerializer::class)
data class DetectedEngine(
    @SerialName("id") val id: String,
    @SerialName("name") val name: String = "",
    @SerialName("available") val available: Boolean = false,
    @SerialName("version") val version: String? = null,
    @SerialName("note") val note: String? = null,
    @SerialName("state") val state: String? = null,
)

/** Unified agent state computed by the hub (docs/protocol/agent-states.md). */
enum class AgentState(val wire: String, val priority: Int) {
    NeedsYou("needs_you", 0), Unread("unread", 1), Working("working", 2), Idle("idle", 3), Unknown("unknown", 4),
    Offline("offline", 5);

    companion object {
        fun of(wire: String?, status: String?): AgentState =
            if (wire != null) entries.firstOrNull { it.wire == wire } ?: Unknown else when (status) {
                "blocked" -> NeedsYou
                "working" -> Working
                "done" -> Unread
                "idle" -> Idle
                "offline" -> Offline
                else -> Unknown
            }
    }
}

@KeepGeneratedSerializer
@Serializable(with = LoopInfoSerializer::class)
data class LoopInfo(
    @SerialName("kind") val kind: String = "",
    @SerialName("prompt") val prompt: String? = null,
    @SerialName("interval_seconds") val intervalSeconds: Int? = null,
    @WireTime @SerialName("next_at") val nextAt: String? = null,
    @SerialName("cron") val cron: String? = null,
    val reason: String? = null,
    val ticks: Int? = null,
)

/**
 * A goal the agent keeps working toward until it holds (docs/integrations/agent-goal.md): Claude Code's `/goal`, whose Stop hook
 * checks the condition each time it would stop, or a Codex thread goal.
 */
@KeepGeneratedSerializer
@Serializable(with = GoalInfoSerializer::class)
data class GoalInfo(
    val objective: String = "",
    /** active / paused / blocked / usage_limited / budget_limited / complete (Claude Code's are only active or complete). */
    val status: String = "",
    /** Claude Code's latest check of the condition: why it holds, or what is still missing. */
    val reason: String? = null,
    @SerialName("tokens_used") val tokensUsed: Long? = null,
    /** Codex: the tokens the goal may spend; absent or 0 when there is no budget. */
    @SerialName("token_budget") val tokenBudget: Long? = null,
    /** Time spent on it so far. */
    val seconds: Long? = null,
    @WireTime @SerialName("updated_at") val updatedAt: String? = null,
) {
    val isComplete: Boolean get() = status == "complete"
    /** Still being worked on; anything else has stopped (met, paused, out of budget…). */
    val isActive: Boolean get() = status == "active"
    /** The objective's first non-blank line, for the one-line bar. */
    val headline: String get() = objective.lineSequence().map(String::trim).firstOrNull(String::isNotEmpty) ?: objective.trim()
}

@KeepGeneratedSerializer
@Serializable(with = BackgroundTaskSerializer::class)
data class BackgroundTask(
    @SerialName("id") val id: String = "",
    @SerialName("kind") val kind: String = "",
    @SerialName("description") val description: String? = null,
    @SerialName("command") val command: String? = null,
    @SerialName("output_file") val outputFile: String? = null,
    @WireTime @SerialName("started_at") val startedAt: String? = null,
    /** When a Monitor stops by itself; absent when it does not say. */
    @WireTime @SerialName("expires_at") val expiresAt: String? = null,
    /** A workflow's run (`wf_…`): which of [Session.workflows] it is. */
    @SerialName("run_id") val runId: String? = null,
    /** Retained results have a terminal status, a stop time and, when observed, an exit code. */
    val status: String? = null,
    @WireTime @SerialName("ended_at") val endedAt: String? = null,
    @SerialName("exit_code") val exitCode: Int? = null,
    /** A service it keeps running (a dev server, a watcher): it holds no queued message back and no summary row counts it. */
    val daemon: Boolean = false,
) {
    /** A Workflow run: shown from [Session.workflows] where the hub sends them, never counted twice. */
    val isWorkflow: Boolean get() = kind == "workflow"
    /** A subagent it delegated (the Agent tool), reported by an older runtime as a background entry. */
    val isAgent: Boolean get() = kind == "agent"
    /** Holds queued messages back and counts in a summary row's background counts (the hub's `BlockingBackground`). */
    val isBlocking: Boolean get() = !daemon
}

/**
 * Explicit takeover / continuation capability for a read-only Codex CLI session
 * (`docs/protocol/protocol.md`, #5813). Absent on older hubs and ordinary sessions.
 */
@KeepGeneratedSerializer
@Serializable(with = CodexTakeoverCapabilitySerializer::class)
data class CodexTakeoverCapability(
    val running: Boolean = false,
    @SerialName("can_resume") val canResume: Boolean = false,
    val reason: String? = null,
)

/**
 * Explicit takeover / fork eligibility for a read-only Claude session (`proto.ClaudeTakeover`, w7-f5).
 * Absent on older hubs and ordinary sessions.
 */
@KeepGeneratedSerializer
@Serializable(with = ClaudeTakeoverCapabilitySerializer::class)
data class ClaudeTakeoverCapability(
    val running: Boolean = false,
    @SerialName("can_resume") val canResume: Boolean = false,
    val reason: String? = null,
)

/** Error code returned on 409 when a Codex takeover can only continue in a new session. */
const val CODEX_TAKEOVER_CONTINUE_ONLY = "codex_takeover_continue_only"

/** Result of `GET /api/v1/machines/{mid}/codex/{sid}/takeover`. */
@Serializable
data class CodexTakeoverInfo(
    val running: Boolean = false,
    @SerialName("can_resume") val canResume: Boolean = false,
    val reason: String? = null,
    val token: String = "",
    val cwd: String = "",
    @SerialName("transcript_path") val transcriptPath: String = "",
    @SerialName("continuation_prompt") val continuationPrompt: String = "",
)

/** Request body for `POST /api/v1/machines/{mid}/codex/{sid}/takeover`. */
@Serializable
data class CodexTakeoverRequest(
    val token: String,
    @SerialName("confirm_stop") val confirmStop: Boolean = false,
)

/** Response body for `POST /api/v1/machines/{mid}/codex/{sid}/takeover`. */
@Serializable
data class CodexTakeoverResponse(
    val session: Session,
)

/**
 * What a session with a [Session.sourceKind] allows; a missing field is a refusal (docs/protocol/protocol.md "Codex sources
 * and capabilities"), except the optional ones, whose null keeps the app's own rule.
 */
@KeepGeneratedSerializer
@Serializable(with = SessionCapabilitiesSerializer::class)
data class SessionCapabilities(
    val read: Boolean = false,
    val send: Boolean = false,
    val interrupt: Boolean = false,
    val approve: Boolean = false,
    val terminal: Boolean = false,
    val attach: Boolean = false,
    /** Null on an older hub: the client keeps its agent-based rule instead of treating the field as a refusal. */
    val modes: Boolean? = null,
    /** Explicit takeover / continuation offered for a read-only Codex CLI session (#5813). */
    val takeover: CodexTakeoverCapability? = null,
    /** Explicit takeover / fork offered for a read-only Claude session (`proto.ClaudeTakeover`, w7-f5). */
    @SerialName("claude_takeover") val claudeTakeover: ClaudeTakeoverCapability? = null,
    /** Close the agent, terminal or not (a runtime's session, #6294); null from an older node: the app keeps its terminal rule. */
    val close: Boolean? = null,
    /** Rename it, terminal or not (a runtime's session, #6294); null from an older node: the app keeps its terminal rule. */
    val rename: Boolean? = null,
    /** Switch its model through `POST …/modes`; null from an older node: the app keeps its Claude-in-a-terminal rule. */
    val model: Boolean? = null,
    /** Rewind to before one of your messages; null from an older node: the app keeps its Claude-in-a-terminal rule. */
    val rewind: Boolean? = null,
    /** A rewind may put the files back too ("Code and conversation"); null from an older node: as its [rewind] rule says. */
    @SerialName("rewind_code") val rewindCode: Boolean? = null,
    /** Server supports in-place editing with collapsed read-only history branches (#18238); null on older hubs. */
    @SerialName("edit_in_place") val editInPlace: Boolean? = null,
    /**
     * The permission modes it takes when its agent is not Claude Code (#8261, Paseo's Grok, OpenCode or Codex): `default`,
     * its own approval, and `bypassPermissions` where it has an Allow everything. With two the chat offers a switch
     * between them (`persona.core.domain.sort.listedModes`); null from an older node and wherever Claude Code's modes stand.
     */
    @SerialName("permission_modes") val permissionModes: List<String>? = null,
    /** Reply to asynchronous questions without granting general approval support. */
    @SerialName("answer_questions") val answerQuestions: Boolean = false,
    /** Queue items can be edited, deleted or reordered through `POST …/queue`; null from an older node. */
    @SerialName("queue_edit") val queueEdit: Boolean? = null,
    /** Queued messages can be sent immediately through `POST …/queue/send-now`; null from an older node. */
    @SerialName("queue_send_now") val queueSendNow: Boolean? = null,
    /**
     * A model picked while the Agent works waits for the turn to end instead of being refused (`model_queue`,
     * docs/protocol/protocol.md "Queuing a model change"); null from an older node: the app keeps its busy rule.
     */
    @SerialName("model_queue") val modelQueue: Boolean? = null,
    @SerialName("stop_cause") val stopCause: String? = null,
)

/**
 * A session's work state (docs/assistant/agent-work.md): working, blocked on a named precondition ([on]: user, agent, external,
 * transient), or done; [line] is what the lists show, [wakeAt] when the hub acts next on its own.
 */
@KeepGeneratedSerializer
@Serializable(with = WorkStateSerializer::class)
data class WorkState(
    val phase: String = "",
    /** Unified child-work counts (#29846): managed todos, native subagents, workflows and child sessions. */
    val running: Int? = null,
    @SerialName("needs_you") val needsYou: Int? = null,
    val failed: Int? = null,
    @SerialName("done_recent") val doneRecent: Int? = null,
    @SerialName("just_finished") val justFinished: Boolean = false,
    val on: String? = null,
    val line: String? = null,
    val wait: String? = null,
    val then: String? = null,
    @WireTime @SerialName("wake_at") val wakeAt: String? = null,
    /** When a usage limit that blocked this turn resets, if the session's own time is absent. */
    @WireTime @SerialName("resets_at") val resetsAt: String? = null,
    val attempts: Int? = null,
    val max: Int? = null,
    @SerialName("interaction_id") val interactionId: String? = null,
    val agent: WorkAgent? = null,
    /** What the turn produced (a pull request, a commit, a document), as the hub read it from the final reply. */
    val artifacts: List<WorkArtifact>? = null,
    /** What the agent said of its own work as the turn ended (#3612); null without one and from an older hub. */
    val closeout: Closeout? = null,
    /** The owner put off the work-card decision. */
    val deferred: Boolean = false,
)

/** One thing a turn produced: [kind] pr, commit, branch, doc, build or url (kept as sent), [ref] its link or name. */
@Serializable
data class WorkArtifact(val kind: String = "", val ref: String = "")

/**
 * An agent's closeout (docs/assistant/agent-work.md "Closeout", #3612): the record it ends a turn with. It is the agent's
 * own claim: [status] done, not_done or blocked (anything else is no closeout: [known]), [merged] and [deployed] "yes" or
 * "no" (null when unsaid or not applicable), and [checked], what the hub found when it looked itself. Session lists
 * leave out [did] and [verified].
 */
@Serializable
data class Closeout(
    val status: String = "",
    val waiting: String? = null,
    val did: List<String>? = null,
    val merged: String? = null,
    val deployed: String? = null,
    val verified: String? = null,
    val missing: String? = null,
    val checked: CloseoutChecked? = null,
) {
    /** A status this app knows; a closeout with any other is not shown. */
    val known: Boolean get() = status == "done" || status == "not_done" || status == "blocked"
}

/** What the hub found of a closeout's merged and deployed claims: "yes", "no", or null when it could not tell. */
@Serializable
data class CloseoutChecked(val merged: String? = null, val deployed: String? = null)

@KeepGeneratedSerializer
@Serializable(with = WorkAgentSerializer::class)
data class WorkAgent(
    @SerialName("machine_id") val machineId: String = "",
    @SerialName("session_id") val sessionId: String = "",
    val label: String? = null,
)

@KeepGeneratedSerializer
@Serializable(with = SessionTodoSerializer::class)
data class SessionTodo(
    val id: String = "",
    val title: String = "",
)

/**
 * What Paseo's bridge calls every agent but Claude Code and Codex (integrations/paseo/lib/map.js `appAgent`): its
 * engine's id, never the agent's name. Such a session names its provider by `agent_label` (Paseo's label for it,
 * "Grok") and `launcher` (the provider's id, "grok"); the app never names it after the engine (#8143).
 */
const val PaseoAgent = "paseo"

const val TraeCliDisplayName = "TRAE CLI"

/** Known wire and launcher identifiers for the CLI. The IDE's `trae` identifier is separate. */
fun isTraeCliId(id: String?): Boolean = id == "traex" || id == "traecli" || id == "trae-cli" || id == "trae_cli"

internal fun isTraeCliLabel(label: String): Boolean {
    val normalized = label.trim().lowercase()
    return isTraeCliId(normalized) || normalized == "trae cli"
}

/**
 * The name of an agent the app does not know by its id ([agent]): what the hub calls it ([label], a runtime's own name,
 * "DSH"), else the id. Paseo's [PaseoAgent] is its engine, not the agent: there it is the provider's label, else its
 * launcher (the provider's id), and the engine's name only while neither is known (#8143).
 */
fun unknownAgentName(agent: String?, label: String?, launcher: String?): String {
    val said = label?.trim()?.takeIf(String::isNotEmpty)
    if (agent != PaseoAgent) return said ?: agent.orEmpty()
    val providerLabel = said?.takeUnless { it.equals(PaseoAgent, ignoreCase = true) }
    val providerId = launcher?.trim()?.takeIf(String::isNotEmpty)
    if (isTraeCliId(providerId) && (providerLabel == null || isTraeCliLabel(providerLabel))) {
        return TraeCliDisplayName
    }
    return providerLabel ?: providerId ?: said ?: agent
}

/** A permission mode change recorded by the session's manager (GET …/mode-changes, #10297). */
@Serializable
data class ModeChange(
    /** set, restart_done, restart_failed or restart_dropped. */
    val kind: String = "",
    val from: String? = null,
    val to: String? = null,
    /** For set: now, restart when it takes effect after this turn, resume when saved for next start, or empty from an older node. */
    val applied: String? = null,
    /** Who asked: device, hub or extension. */
    @SerialName("actor_kind") val actorKind: String? = null,
    @SerialName("device_name") val deviceName: String? = null,
    /** Why a queued restart finished as it did; a code, not display text. */
    val reason: String? = null,
    @WireTime val at: String = "",
)

/** Advertised running-session speed tier or native catalog speed tier (`proto.ServiceTier`, #14495). */
@Serializable
data class ServiceTier(
    val id: String,
    val name: String = "",
    val description: String? = null,
)

/** Hub hello feature advertising cross-machine subagent folding, orphan filtering, and parent_machine_id queries. */
const val SESSIONS_CROSS_MACHINE_HIERARCHY = "sessions_cross_machine_hierarchy"

/** Hub hello feature advertising server-computed Agents list space order (`with_space_order=1`, #19150). */
const val SESSIONS_SPACE_ORDER = "sessions_space_order"

@KeepGeneratedSerializer
@Serializable(with = SessionSerializer::class)
data class Session(
    @SerialName("machine_id") val machineId: String = "",
    @SerialName("session_id") val sessionId: String,
    @SerialName("title") val title: String = "",
    @SerialName("cwd") val cwd: String = "",
    @WireEnum("idle", "working", "blocked", "done", "offline", "interrupted", "unknown")
    @SerialName("status") val status: String = "unknown",
    @SerialName("tab_id") val tabId: String? = null,
    @SerialName("workspace_id") val workspaceId: String? = null,
    @SerialName("agent_name") val agentName: String? = null,
    @SerialName("started_by_persona") val startedByPersona: Boolean = false,
    val effort: String? = null,
    @SerialName("space_kind") val spaceKind: String? = null,
    @SerialName("space_index") val spaceIndex: Int? = null,
    @SerialName("slot_id") val slotId: String? = null,
    @WireTime @SerialName("state_since") val stateSince: String? = null,
    val subagents: List<Subagent>? = null,
    /** The ports the agent's processes serve over HTTP (docs/operations/ports.md "Discovering ports"): a dev server it started. */
    val ports: List<ListeningPort>? = null,
    @SerialName("pane_id") val paneId: String? = null,
    @SerialName("agent") val agent: String? = null,
    /** What the hub calls an agent this app does not know (a runtime's own name, "DSH"; docs/integrations/runtimes.md). */
    @SerialName("agent_label") val agentLabelHint: String? = null,
    /**
     * The client the agent runs in (#6390): "desktop" (Claude's or Codex's desktop app) or "cli" (its command line);
     * absent when the node cannot tell (an SDK, a runtime, an older node). The command line's mark carries </>.
     */
    @SerialName("agent_surface") val agentSurface: String? = null,
    /**
     * Where a session comes from when it is not an agent in a terminal engine: codex_app_server, codex_history,
     * identity_conflict, runtime (docs/protocol/protocol.md "Codex sources and capabilities"). Absent on older sources, which can do everything;
     * a session with a source can only do what [capabilities] explicitly allows (core:domain SessionSource).
     */
    @SerialName("source_kind") val sourceKind: String? = null,
    /** The source's own thread id (Codex): what `codex resume` takes, never the hub's opaque session id. */
    @SerialName("source_thread_id") val sourceThreadId: String? = null,
    @SerialName("source_instance_id") val sourceInstanceId: String? = null,
    @SerialName("parent_thread_id") val parentThreadId: String? = null,
    @SerialName("parent_session_id") val parentSessionId: String? = null,
    /** When [parentSessionId] lives on another computer (cross-machine A2A / dispatch subagent); null for same-machine. */
    @SerialName("parent_machine_id") val parentMachineId: String? = null,
    @SerialName("root_session_id") val rootSessionId: String? = null,
    @SerialName("is_subagent") val isSubagent: Boolean = false,
    /** Introduced by an agent (Codex, Antigravity, Claude, or Persona manager) rather than opened directly by the user. */
    @SerialName("agent_introduced") val agentIntroduced: Boolean = false,
    @SerialName("asking_parent_session_id") val askingParentSessionId: String? = null,
    /** The listed ancestor whose chat owns this child (sessions_hierarchy). */
    @SerialName("folded_under") val foldedUnder: String? = null,
    /** Beside [foldedUnder] when the topmost listed ancestor lives on another computer; null for same-machine folds. */
    @SerialName("folded_under_machine_id") val foldedUnderMachineId: String? = null,
    /** Durable A2A task ID that launched this subagent session; null for peer messages and non-A2A subagents. */
    @SerialName("a2a_task_id") val a2aTaskId: String? = null,
    /** How a subagent session was created: native, a2a, dispatch, runtime, or spawned. */
    @SerialName("subagent_origin") val subagentOrigin: String? = null,
    /** Why a row that is no child folds: [FoldedAs.WORKER] (a tab's worker, #5180) or [FoldedAs.SIDE] (#7944). */
    @SerialName("folded_as") val foldedAs: String? = null,
    /**
     * The nearest side session a folded row belongs to when it folds through one and is not that side itself (a side's
     * own Codex children, #7944): its card and child card are that side's chat's, not the topmost parent's.
     */
    @SerialName("folded_side") val foldedSide: String? = null,
    val children: SessionChildren? = null,
    /**
     * The session on the same machine this one was started from while staying a conversation of its own (a Claude
     * desktop app's side chat or /btw question, #5935). Whether it folds is the hub's [foldedAs], never this.
     */
    @SerialName("parent_agent_id") val parentAgentId: String? = null,
    @WireTime @SerialName("started_at") val startedAt: String? = null,
    /** Why the source only lets the phone read this session. */
    @SerialName("read_only_reason") val readOnlyReason: String? = null,
    val capabilities: SessionCapabilities? = null,
    /** A Codex app-server thread the user already joined live (POST …/attach). */
    val attached: Boolean = false,
    @SerialName("launcher") val launcher: String? = null,
    @SerialName("model") val model: String? = null,
    /**
     * The model this session was last asked to run (started with or picked since, #26534 / #26575):
     * `""` means the launcher's own default; `null` means an older node or an observed session.
     * Distinct from [model], which is what the latest reply reported answering with.
     */
    @SerialName("requested_model") val requestedModel: String? = null,
    /**
     * Configured provider pick -> expected upstream echoed model ID mappings for this session's launcher (#43195).
     * Null when no alias expectation is configured or on older hubs.
     */
    @SerialName("reported_models") val reportedModels: Map<String, String>? = null,
    @SerialName("permission_mode") val permissionMode: String? = null,
    /**
     * Queued permission mode change waiting for a safe boundary (docs/protocol/protocol.md "Session mode changes"):
     * carried separately from [permissionMode] (the effective mode). Never implies a grant; omitted once resolved.
     */
    @SerialName("pending_permission_mode") val pendingPermissionMode: String? = null,
    /**
     * The agent's process can take Allow Everything while it runs (its start flags put the mode in its cycle, read off the
     * process by the node; #1379, #3957). False while unknown and from older hubs: then Allow Everything is a start's choice.
     */
    @SerialName("bypass_available") val bypassAvailable: Boolean = false,
    /**
     * Allow Everything was picked for this terminal Claude Code while it cannot reach it with shift+tab: the node restarts
     * the session in it once its turn is over (#6476, docs/integrations/claude-integration.md "Full access by a restart").
     * Until then the session still runs in [permissionMode]. False from older hubs.
     */
    @SerialName("bypass_pending") val bypassPending: Boolean = false,
    /**
     * The node or runtime degraded an explicit `auto` permission request into `bypassPermissions` because Auto mode
     * is unavailable on this agent/machine (#17279). False on older hubs and for native/explicit `bypassPermissions`.
     */
    @SerialName("auto_degraded") val autoDegraded: Boolean = false,
    @SerialName("assistant") val assistant: Boolean = false,
    /** The hub says the session matches an Agent directory hide rule. Older hubs leave this out. */
    @SerialName("hidden_by_directory") val hiddenByDirectory: Boolean = false,
    /** The user hid this one Agent by hand, without archiving it. Older hubs leave this out. */
    @SerialName("session_hidden") val sessionHidden: Boolean = false,
    /** Conversation-dispatched Agent hidden from the Agents list while remaining under its owning conversation (#40686). */
    @SerialName("hidden_in_agents") val hiddenInAgents: Boolean = false,
    /** A conversation put away in the archive (kept, not listed in active history). */
    @SerialName("archived") val archived: Boolean = false,
    /** When archive state last changed; absent on older hubs. */
    @WireTime @SerialName("archive_changed_at") val archiveChangedAt: String? = null,
    /** Who or what last archived or restored this Agent session; absent on older hubs. */
    @SerialName("archive_source") val archiveSource: ArchiveSource? = null,
    /** Permanent manager tombstone (`DELETE /api/v1/assistant/conversations/{id}`): hidden from lists and read-only tombstones. */
    @SerialName("deleted") val deleted: Boolean = false,
    /** Guest assistant room (never rewindable; degrades edit to Edit as new, #18238). */
    @SerialName("guest") val guest: Boolean = false,
    /** User-defined labels; null on an older hub and where the hub omits an empty set. */
    @SerialName("tags") val tags: List<String>? = null,
    /** The manager it belongs to (docs/assistant/managers.md「Ownership」); null from an older hub: the default manager. */
    @SerialName("manager") val manager: String? = null,
    /**
     * The assistant space it runs in (docs/assistant/health.md "Which space"): "health" for a health chat; absent for the
     * assistant's own chats and from older hubs.
     */
    @SerialName("space") val space: String? = null,
    /**
     * Who opened an assistant conversation (docs/protocol/protocol.md "Origin of assistant chats", #3264): user, channel, inbox, task, spawned,
     * lark_agent, extension, or one this app doesn't know yet; null is the user's (older hubs never say).
     */
    @SerialName("origin") val origin: String? = null,
    /** What it was opened for: the inbox item, the task, the conversation, the channel, the extension. */
    @SerialName("origin_ref") val originRef: String? = null,
    /**
     * The extension whose token opened it (`POST /api/v1/assistant/conversations`, docs/protocol/protocol.md "Origin of
     * assistant chats"); absent for everyone else and from older hubs. Its mark draws that extension's icon (#10358).
     */
    @SerialName("opened_by") val openedBy: String? = null,
    @SerialName("space_id") val spaceId: String? = null,
    @SerialName("space_name") val spaceName: String? = null,
    /** Role of the space this session runs in (`"home"` for My terminals; absent for ordinary spaces and older hubs). */
    @SerialName("space_role") val spaceRole: String? = null,
    @SerialName("slot_name") val slotName: String? = null,
    @SerialName("slot_index") val slotIndex: Int? = null,
    /**
     * The pane's place in its tab (#2320; docs/protocol/agent-states.md "Several panes in one tab"): 0 is the top-left pane, the one
     * the others were split from (the tab's initiator). Absent when the host gives no layout.
     */
    @SerialName("pane_index") val paneIndex: Int? = null,
    /**
     * The main checkout of the repository [cwd] belongs to, when its host knows it (#2840: Paseo keeps its worktrees
     * under its own folder, whose paths name no repository). Group by repository goes by it (core:domain repoOf); older hubs never send it.
     */
    @SerialName("repo_root") val repoRoot: String? = null,
    /** The physical directory given by the node for workspace association, with symlinks resolved. */
    @SerialName("workspace_cwd") val workspaceCwd: String? = null,
    /** The top of the git working tree cwd is in (repoRoot for the main checkout) and its branch, from the node (#1805). */
    @SerialName("worktree") val worktree: String? = null,
    @SerialName("branch") val branch: String? = null,
    @WireEnum("needs_you", "unread", "working", "idle", "offline", "unknown")
    @SerialName("state") val state: String? = AgentState.of(null, status).wire,
    /** Five-phase view computed by the hub (#15397); null on older hubs. */
    @SerialName("view") val view: AgentView? = null,
    @WireTime @SerialName("seen_at") val seenAt: String? = null,
    @SerialName("queued") val queued: List<String>? = null,
    /**
     * A Persona conversation's last this many of [queued] came from other conversations or the system and arrive when
     * the conversation is free (docs/protocol/protocol.md, `queued_relayed`): they are shown, never changed. Absent: none.
     */
    @SerialName("queued_relayed") val queuedRelayed: Int? = null,
    /**
     * Persona-sent client message IDs removed from a native runtime queue before ever executing
     * (docs/protocol/protocol.md, `withdrawn_queued_ids`): settles stale local outbox bubbles and send receipts.
     */
    @SerialName("withdrawn_queued_ids") val withdrawnQueuedIds: List<String>? = null,
    @SerialName("background") val background: List<BackgroundTask>? = null,
    /** A short-lived list of shell and Monitor outcomes. Summary rows and older hubs can omit it. */
    @SerialName("background_ended") val backgroundEnded: List<BackgroundTask>? = null,
    /**
     * Its Workflow runs of the last day, newest first (docs/protocol/agent-states.md "Background workflows and Monitor"): a running one is
     * in [background] too, as kind `workflow`. Older hubs never send it (null).
     */
    val workflows: List<Workflow>? = null,
    @SerialName("loop") val loop: LoopInfo? = null,
    /** The goal it works toward, when one is set (docs/integrations/agent-goal.md); older hubs never send it. */
    val goal: GoalInfo? = null,
    /** The agent's counted task list, as reported by the node. */
    val plan: PlanInfo? = null,
    @WireTime @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("last_text") val lastText: String? = null,
    /** What its last reply asks the user, when its closing words put a question or a decision to them (#5096). */
    @SerialName("asks") val asks: String? = null,
    /**
     * It stopped on a question to the user nobody answered yet (docs/protocol/agent-states.md "Awaiting your reply", #5096): set by the hub
     * on a stopped session (Unread or Seen). Older hubs never send it.
     */
    @SerialName("awaits_reply") val awaitsReply: Boolean = false,
    /** Its latest step when that is a tool call no text came after ("running tests", "reading tasks.go"), and when it started. */
    @SerialName("activity") val activity: String? = null,
    @WireTime @SerialName("activity_at") val activityAt: String? = null,
    /** Its latest turn ended in a model API error (the hub sets it while it is stopped, #1516): its task is interrupted. */
    @SerialName("turn_error") val turnError: String? = null,
    /**
     * What the agent or the hub called [turnError] (docs/protocol/protocol.md): `usage_limit` is a subscription limit
     * until it resets, not a turn to continue as an interruption; `no_output` and `stopped` are the hub's own word on a
     * task Agent's turn with no output (#10187), [turnError] then being its sentence, not an API error. Older hubs never send it.
     */
    @SerialName("turn_error_kind") val turnErrorKind: String? = null,
    /** When a `usage_limit` resets (RFC3339). Absent when that time is not known. */
    @WireTime @SerialName("turn_error_resets_at") val turnErrorResetsAt: String? = null,
    /** The CLI goes on by itself once a usage limit resets. Absent or false: nothing of the CLI will. */
    @SerialName("turn_error_resumes") val turnErrorResumes: Boolean? = null,
    /**
     * What the hub recognized of [turnError] (docs/protocol/protocol.md): not_logged_in, auth_failed, model_route,
     * rate_limited or model_fallback_unavailable (the model Claude Code fell back to after a refusal can't be used, #2528:
     * "Continue" would only go to it again). Older hubs never send it.
     */
    @SerialName("turn_error_code") val turnErrorCode: String? = null,
    /** The refusal fallback still active in this session, as Claude Code recorded it (#2289, #2528). */
    @SerialName("model_fallback") val modelFallback: ModelRefusal? = null,
    /** "Back to the configured model" was asked and no newer reply has come yet (#2528). Not proof it runs. */
    @SerialName("model_restore") val modelRestore: ModelRestore? = null,
    /** Why it waits for the user, in its host's words (a botmux attention's reason); only while it needs you. */
    @SerialName("attention_reason") val attentionReason: String? = null,
    /**
     * Its host stopped the turn on an error it will not retry by itself (a botmux notice), until a message goes to it
     * (docs/protocol/protocol.md). The chat offers a retry over the composer; it is not a wait for the user.
     */
    @SerialName("failure_reason") val failureReason: String? = null,
    /** Where its host shows it (a botmux session's Feishu topic, docs/integrations/engines.md "botmux"); opened only as [externalLink]. */
    @SerialName("external_url") val externalUrl: String? = null,
    /** Where it stands in its work (docs/assistant/agent-work.md): set by the hub once it triaged a stopped turn. */
    val work: WorkState? = null,
    @SerialName("pending_interactions") val pendingInteractions: Int = 0,
    /** "Branch to new chat" works for it (a Claude Code conversation, node/fork.go); older nodes never say so. */
    @SerialName("can_fork") val canFork: Boolean = false,
    @SerialName("rev") val rev: Long? = null,
    @SerialName("suggestion") val suggestion: String? = null,
    /** The suggested message must be reviewed in the composer, never sent in one action; absent on older hubs. */
    @SerialName("suggestion_risky") val suggestionRisky: Boolean = false,
    /** Persona is still opening its tab and starting the agent (docs/protocol/protocol.md "New session"); sends wait for it. */
    @SerialName("starting") val starting: Boolean = false,
    /** Why starting it failed; the session is offline and sends get the same error. */
    @SerialName("start_error") val startError: String? = null,
    /** The coded start remedy, and a terminal question's line/choices when the start waits for an answer. */
    @SerialName("start_error_code") val startErrorCode: String? = null,
    @SerialName("start_error_args") val startErrorArgs: Map<String, String>? = null,
    /** Codex is open in its pane and has no thread until its first message. */
    @SerialName("awaiting_first_message") val awaitingFirstMessage: Boolean = false,
    /**
     * The channels messages came into this conversation from, newest first (`wechat`, `feishu`; docs/extensions/channels.md
     * "Source marks"): the conversation list draws the latest's mark. Older hubs never send it.
     */
    @SerialName("channels") val channels: List<String> = emptyList(),
    val todo: SessionTodo? = null,
    /**
     * The last compaction the user asked for in an assistant conversation (POST …/compact, docs/assistant/assistant.md "Manual compaction"):
     * running, then done or failed. Kept until the next one; older hubs never send it.
     */
    val compaction: SessionCompaction? = null,
    /**
     * Works (or worked) for a quiet task (#1731): the main conversation opened it while "Notify main-chat tasks only in the main chat"
     * was on. No alerts or global badges for it; the main conversation tells the user. Older hubs never send it.
     */
    val quiet: Boolean = false,
    /**
     * The levels [effort] may be set to when they are not Claude Code's: a Codex thread the hub drives through its
     * app-server, where only the effort changes (node/codex_effort.go). Empty for every other session.
     */
    val efforts: List<String> = emptyList(),
    /**
     * Claude Code's ultracode as the node last saw it (docs/protocol/protocol.md "Claude Code ultracode"): null is unknown
     * (no evidence yet, an older node or hub, another agent), not off.
     */
    val ultracode: Boolean? = null,
    /** The node's reason the switch can't be used, was refused or still waits; null when there is none. */
    @SerialName("ultracode_note") val ultracodeNote: String? = null,
    /** A change of it waits for the agent's turn to end (or a draft / dialog in the terminal): a queue flag, not the value. */
    @SerialName("ultracode_pending") val ultracodePending: Boolean = false,
    /** It was on and a resume started it off (#582, docs/protocol/protocol.md "Claude Code ultracode"): the chat offers it back
     *  until it is on again or the notice is dismissed; the hub never turns it back on by itself. */
    @WireTime @SerialName("ultracode_lost_at") val ultracodeLostAt: String? = null,
    /** Present on bounded summary rows; absent on legacy complete rows. */
    val waiting: Boolean? = null,
    @SerialName("background_count") val backgroundCountHint: Int? = null,
    @SerialName("running_subagents") val runningSubagents: Int? = null,
    @SerialName("running_workflows") val runningWorkflowsCount: Int? = null,
    /** Independent shell/Monitor count, excluding workflows and subagents. */
    @SerialName("background_tasks_count") val backgroundTasksCount: Int? = null,
    /** Newest running workflow; bounded list metadata without its agent or phase arrays. */
    @SerialName("workflow_progress") val workflowProgress: Workflow? = null,
    @SerialName("background_working") val backgroundWorking: Boolean? = null,
    /**
     * Working only because of background work that only waits (`sleep`, a `--watch`, `tail -f`; the hub's
     * `background_waiting`, #6045): set only with `state` working. False from older hubs.
     */
    @SerialName("background_waiting") val backgroundWaiting: Boolean = false,
    /**
     * How Persona reaches a Codex in a terminal (docs/integrations/codex.md, "Sessions on the daemon"): `app_server` (joined on
     * its shared app-server) or `terminal` (its screen and session record); [codexRouteNote] says why it is the terminal.
     */
    @SerialName("codex_route") val codexRoute: String? = null,
    @SerialName("codex_route_note") val codexRouteNote: String? = null,
    /**
     * What the model saw in the agent's latest reply, and the model's window (docs/protocol/protocol.md, context usage): null
     * while the node can't tell (no reply yet, a window it does not know, an older node).
     */
    @SerialName("context_tokens") val contextTokens: Long? = null,
    @SerialName("context_window") val contextWindow: Long? = null,
    /** An assistant conversation set to run on the Agent SDK: `agentsdk` while it does; [runtimeFallback] why the node ran the CLI instead. */
    @SerialName("runtime") val runtime: String? = null,
    @SerialName("runtime_fallback") val runtimeFallback: String? = null,
    /**
     * What an assistant chat's next messages run on when it was switched to a model in an app (`PUT …/conversations/{id}/model`,
     * feature `assistant_model_pick`, docs/assistant/model-config.md "A conversation's own model"); null: it follows the
     * default. Summary rows carry it too.
     */
    @SerialName("model_pick") val modelPick: ModelPick? = null,
    /**
     * A running Claude Code Agent's switch to another launcher that the user's next message from the chat carries out
     * (feature `launcher_switch`, docs/protocol/protocol.md "Switching a running Agent to another provider"); null: none
     * waits. [launcher] stays the one it runs on until then. Summary rows leave it out.
     */
    @SerialName("pending_switch") val pendingSwitch: PendingSwitch? = null,
    /**
     * A model picked while this Agent works, waiting for the turn to end (`model_queue`, docs/protocol/protocol.md
     * "Queuing a model change"); null: none waits. Summary rows leave it out; `keepingDetails` keeps the held row's pick.
     */
    @SerialName("pending_model") val pendingModel: QueuedModel? = null,
    /** Active conversation switch and pending input reported by the hub for rewind/edit (#22457). */
    val switching: Boolean = false,
    @SerialName("pending_input") val pendingInput: Boolean = false,
    /** Earlier stretches of this conversation, oldest first, after a handoff to the other engine. */
    @SerialName("engine_history") val engineHistory: List<EngineLeg> = emptyList(),
    /** The manager's current queue. A complete session row without the field has no held messages. */
    val undelivered: List<HeldAgentMessage>? = null,
    /** Terminal host reported by the hub (`herdr`, `herdr-core`, `orca`, `tern`, `rex`, `botmux`); optional on older hubs. */
    @SerialName("host") val host: String? = null,
    /** The acknowledged native speed tier (`default`, `priority`, `fast`, `ultrafast`, …); null while unknown or on an older hub. */
    @SerialName("service_tier") val serviceTier: String? = null,
    /** Advertised live speed choices for this running session; empty on an older hub or when speed switching is unsupported. */
    @SerialName("service_tiers") val serviceTiers: List<ServiceTier> = emptyList(),
    /** Current computer after a logical chat moves. Routing and identity still use [machineId]. */
    @SerialName("execution_machine_id") val executionMachineId: String? = null,
    /** Optional driver capability descriptor for this session's family; omitted by older hubs. */
    @SerialName("driver") val driver: DriverDescriptorWire? = null,
    /** The Orca bot that owns this session, when the hub stamps it (#42034); null for every other session and older hubs. */
    @SerialName("bot") val bot: SessionBot? = null,
    /** The runtime explicitly marked this turn unread again, even if the phone saw it before. */
    @SerialName("runtime_marked_unread") val runtimeMarkedUnread: Boolean = false,
    /** Read-only history returned by /info. Local to an open page, never a list row or a wire flag. */
    @Transient val unlisted: Boolean = false,
) {
    val key: SessionKey get() = SessionKey(machineId, sessionId)
    /** True for an archived non-assistant Agent session kept outside the active list. */
    val isArchivedAgent: Boolean get() = !assistant && archived
    /** True when the session was introduced by an agent or Persona manager rather than opened directly by the user. */
    val isAgentIntroduced: Boolean get() = agentIntroduced || isSubagent
    /** The listed ancestor's key (`folded_under_machine_id` when cross-machine, else `machine_id`); null when not folded. */
    val foldedUnderKey: SessionKey?
        get() = foldedUnder?.takeIf(String::isNotBlank)?.let {
            SessionKey(foldedUnderMachineId?.takeIf(String::isNotBlank) ?: machineId, it)
        }
    /** Direct parent session key (`parent_machine_id` when cross-machine, else `machine_id`); null when absent. */
    val parentKey: SessionKey?
        get() = parentSessionId?.takeIf(String::isNotBlank)?.let {
            SessionKey(parentMachineId?.takeIf(String::isNotBlank) ?: machineId, it)
        }
    /** A chat of the health space ([space]), which the assistant's own lists leave out. */
    val isHealth: Boolean get() = space == persona.core.contracts.api.AssistantSpace.HEALTH
    /** A chat of any space ([space]: health or a domain space, #13500), which the assistant's own lists leave out. */
    val isSpace: Boolean get() = !space.isNullOrEmpty()
    /**
     * The host vocabulary read receipts, notifications, terminal controls and the composer use: an older manager's
     * `state` / `status`, else what the manager's [view] says (agentView, #15397). Lists, counts and badges read the view.
     */
    val agentState: AgentState get() = activityFromView()
    /**
     * The list state of this session and its folded children; its own wire state stays intact. A side session's result
     * not looked at yet makes it unread (`sides_unread`, #7944: sides only; Codex children and workers do not), unless it
     * works itself.
     */
    val foldedState: AgentState get() = when {
        agentState == AgentState.NeedsYou || (children?.needsYou ?: 0) > 0 -> AgentState.NeedsYou
        (children?.working ?: 0) > 0 && agentState != AgentState.Unread &&
            !(agentState == AgentState.Idle && awaitsReply) -> AgentState.Working
        agentState != AgentState.Working && (children?.sidesUnread ?: 0) > 0 -> AgentState.Unread
        else -> agentState
    }
    /** Stopped on a model API error ([turnError]): cut off, not finished (#1516). */
    val interrupted: Boolean get() = work?.deferred != true && !turnError.isNullOrBlank() &&
        (agentState == AgentState.Unread || agentState == AgentState.Idle)

    /**
     * Stopped on a subscription usage limit whose reset is still ahead, or not known (#8237). A known reset more than
     * [USAGE_LIMIT_GRACE_MS] ago is over: the turn reads as interrupted again. [now] is epoch millis.
     */
    fun isUsageLimited(now: Long = System.currentTimeMillis()): Boolean {
        if (turnError.isNullOrBlank() || turnErrorKind != "usage_limit") return false
        if (agentState != AgentState.Unread && agentState != AgentState.Idle) return false
        val at = parseTime(turnErrorResetsAt ?: work?.resetsAt)?.toEpochMilli() ?: return true
        return now <= at + USAGE_LIMIT_GRACE_MS
    }

    /** The CLI said it goes on by itself, or the hub scheduled this limit's continuation. */
    fun usageLimitContinues(): Boolean {
        if (turnErrorResumes == true) return true
        val waiting = work ?: return false
        return waiting.phase == "blocked" && parseTime(waiting.resetsAt) != null && parseTime(waiting.wakeAt) != null
    }

    /**
     * Only the time half of a usage-limit line (iOS `usageLimitWhen`), for a row that already says "Usage Limit".
     * Null when this is not a usage-limit wait, or nothing says when. [now] is epoch millis: callers pass the
     * minute tick, so the line changes at the grace boundary.
     */
    fun usageLimitWhen(now: Long = System.currentTimeMillis()): UsageLimitWhen? {
        if (!isUsageLimited(now)) return null
        val goesOn = usageLimitContinues()
        val at = parseTime(turnErrorResetsAt ?: work?.resetsAt)
        return when {
            at == null && goesOn -> UsageLimitWhen.AfterReset
            at == null -> null
            goesOn -> UsageLimitWhen.Resumes(at)
            else -> UsageLimitWhen.Resets(at)
        }
    }
    val folderName: String get() = compactFolderName(cwd)
    val displayTitle: String get() = when {
        // A bot's chat nobody has named: this app's own words, since its folder is the bot's.
        title.isEmpty() && bot?.untitled == true -> CoreText.of(if (isLive) Key.BotChatNew else Key.BotChatEarlier).shown
        title.isEmpty() || title == "Claude Code" -> folderName.ifEmpty { sessionId.take(8) }
        else -> title
    }
    /** Descriptor-first driver resolution: supplied [driver] wins, else built-in fallback by [sourceKind]/[agent]. */
    val resolvedDriver: DriverDescriptorWire?
        get() = resolveDriver(driver, agent, sourceKind, defaultToClaudeWhenAbsent = true)

    /** Codex in a terminal, or a thread from a Codex app-server / Codex history; descriptor wins when supplied. */
    val isCodex: Boolean
        get() = when {
            driver != null -> driver.family == DriverFamily.Codex
            else -> agent == "codex" || sourceKind == "codex_app_server" || sourceKind == "codex_history" ||
                BuiltinDrivers.byFamilyOrAlias(agent)?.family == DriverFamily.Codex
        }

    /** The launcher's catalog identity when a row omits an explicit launcher (#14889: agy terminal sessions resolve to "agy"). */
    val effectiveLauncher: String
        get() = launcher?.takeIf(String::isNotEmpty) ?: when {
            spaceKind == "codex_app" -> "codex-app"
            driver != null -> when {
                driver.family.known -> driver.family.raw
                else -> driver.runtimeId?.takeIf(String::isNotBlank)
                    ?: driver.family.raw.takeIf(String::isNotBlank)
                    ?: agent?.takeIf(String::isNotBlank)
                    ?: ""
            }
            agent.equals("agy", ignoreCase = true) -> "agy"
            isCodex -> "codex"
            else -> "claude"
        }

    /**
     * Claude Code, or an older hub that does not name the agent: what Claude-only controls (modes, /model, /clear) need.
     * An unknown [driver] family never falls back to Claude.
     */
    val isClaude: Boolean
        get() = when {
            driver != null -> driver.family == DriverFamily.Claude
            else -> !isCodex && (agent.isNullOrEmpty() || agent == "claude" ||
                BuiltinDrivers.byFamilyOrAlias(agent)?.family == DriverFamily.Claude)
        }

    /**
     * Who the user talks to: a Paseo provider by its own name ("My Grok", its launcher id, [unknownAgentName]) even when
     * a descriptor brands the family; the descriptor display name is only the fallback when the row names no provider.
     * Otherwise descriptor display name, then Claude, Codex, a compatible CLI, what the hub calls a runtime's agent
     * ("DSH"), or a Paseo provider by its own name, never the engine's.
     */
    val agentLabel: String
        get() {
            if (agent == PaseoAgent) {
                val provider = unknownAgentName(agent, agentLabelHint, launcher)
                val namesProvider = launcher?.trim()?.isNotEmpty() == true ||
                    agentLabelHint?.trim()?.takeIf { it.isNotEmpty() && !it.equals(PaseoAgent, ignoreCase = true) } != null
                if (namesProvider || driver == null) return provider
                return driver.displayName?.trim()?.takeIf(String::isNotEmpty) ?: provider
            }
            driver?.let { d ->
                d.displayName?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
                return when (d.family) {
                    DriverFamily.Codex -> "Codex"
                    DriverFamily.Traex -> TraeCliDisplayName
                    DriverFamily.Claude -> "Claude"
                    DriverFamily.Agy -> BuiltinDrivers.Agy.displayName.orEmpty()
                    is DriverFamily.Unknown -> unknownAgentName(
                        agent ?: d.family.raw.takeIf(String::isNotBlank),
                        agentLabelHint,
                        launcher,
                    )
                }
            }
            return when {
                isCodex -> "Codex"
                isTraeCliId(agent) -> TraeCliDisplayName
                isClaude -> "Claude"
                else -> unknownAgentName(agent, agentLabelHint, launcher)
            }
        }
    val isLive: Boolean get() = status != "offline"
    /** [failureReason] without the warning sign botmux starts it with (the app draws its own); null when there is none. */
    val failureText: String? get() = failureReason?.let(::failureNoticeText)?.takeIf(String::isNotEmpty)
    /** [externalUrl] when it is an https link (iOS `externalLink`): anything else is not offered to open. */
    val externalLink: String? get() = externalUrl?.trim()?.takeIf { url ->
        runCatching { java.net.URI(url) }.getOrNull()?.let { it.scheme.equals("https", ignoreCase = true) && !it.host.isNullOrEmpty() } == true
    }
    /**
     * What a list row says under the title instead of the last words (iOS `listPreview`): why it waits for you while it
     * does, else what stopped it while it is not working; null otherwise.
     */
    val reasonPreview: String? get() = when {
        agentState == AgentState.NeedsYou && !attentionReason.isNullOrBlank() -> attentionReason.trim()
        agentState != AgentState.Working -> failureText
        else -> null
    }
    /**
     * "Delete conversation" is offered: not running (offline, finished, seen or unknown), not still starting, not the assistant's (those
     * archive). The hub accepts and then hides exactly these (server/internal/hub/deleted_sessions.go `stillDeleted`).
     */
    val canDelete: Boolean get() = !unlisted && !assistant && !starting && status in setOf("offline", "done", "idle", "unknown", "interrupted")
    val updated: Instant? get() = parseTime(updatedAt)
    /**
     * Its workflows still running, newest first. On a summary row (`summary=1`, one with [waiting]) its [workflowProgress],
     * the newest running run without its agents and phases, stands for them (#5888), even when the row kept an older
     * complete row's [workflows] (`keepingDetails`): fresh summary counts win, as in `backgroundWork()`.
     */
    val runningWorkflows: List<Workflow> get() = if (waiting != null) listOfNotNull(workflowProgress?.takeIf { it.isRunning })
        else workflows.orEmpty().filter { it.isRunning }
    /**
     * How much runs in the background without counting a workflow twice: its other background tasks and its running
     * workflows. An older hub sends no [workflows]: every background entry counts, as before.
     */
    val backgroundCount: Int get() = backgroundCountHint ?: if (workflows == null) background.orEmpty().size
        else background.orEmpty().count { !it.isWorkflow } + runningWorkflows.size
    /** The background tasks that are not workflows, where the hub lists those apart ([workflows]). */
    val backgroundTasks: List<BackgroundTask> get() = if (workflows == null) background.orEmpty() else background.orEmpty().filter { !it.isWorkflow }
    /** An older hub says a workflow runs in [background] but sends no [workflows] to show. */
    val legacyWorkflowRunning: Boolean get() = workflows == null && background.orEmpty().any { it.isWorkflow }
}

/** A host's failure notice without its leading warning signs (U+26A0, U+FE0F) and spaces, as iOS `Session.failureText`. */
fun failureNoticeText(reason: String): String = reason.trim().trimStart('\u26A0', '\uFE0F').trim()

/** All descendants folded under a listed session, counted by their own states. */
@Serializable
data class SessionChildren(
    val total: Int = 0,
    val working: Int = 0,
    @SerialName("needs_you") val needsYou: Int = 0,
    val workers: Int = 0,
    /**
     * The side sessions among them (`folded_as: "side"`, sessions_side_fold, #7944), by their own states, also counted in
     * the fields above. The app reads them only for a row whose sides it does not hold (core:domain `foldRows`).
     */
    val sides: Int = 0,
    @SerialName("sides_working") val sidesWorking: Int = 0,
    @SerialName("sides_needs_you") val sidesNeedsYou: Int = 0,
    @SerialName("sides_unread") val sidesUnread: Int = 0,
)

/** The hub's `folded_as` values. */
object FoldedAs {
    const val WORKER = "worker"
    /** A side session (a Claude desktop app's side chat or /btw question), folded under its topmost listed parent (#7944). */
    const val SIDE = "side"
}

@KeepGeneratedSerializer
@Serializable(with = SessionCompactionSerializer::class)
data class SessionCompaction(
    @WireEnum("running", "done", "failed", "unknown") val state: String = "unknown",
    val error: String? = null,
    @WireTime @SerialName("started_at") val startedAt: String? = null,
    @WireTime @SerialName("finished_at") val finishedAt: String? = null,
) {
    val running: Boolean get() = state == "running"
    val done: Boolean get() = state == "done"
    val failed: Boolean get() = state == "failed"
}

object SessionCompactionSerializer : WireSerializer<SessionCompaction>(SessionCompaction.generatedSerializer())

data class SessionKey(val machineId: String, val sessionId: String) {
    val path: String get() = "$machineId/$sessionId"
}

@KeepGeneratedSerializer
@Serializable(with = ImagePayloadSerializer::class)
data class ImagePayload(
    @SerialName("mime") val mime: String = "image/png",
    @SerialName("data") val data: String = "",
    @SerialName("lazy") val lazy: Boolean? = null,
    @SerialName("width") val width: Int? = null,
    @SerialName("height") val height: Int? = null,
    val size: Int? = null,
)

/**
 * What one model request used (`proto.TokenUsage`, docs/protocol/protocol.md "Token usage on items"). Counts are tokens;
 * [cacheWrite1h] is the part of [cacheWrite] kept for an hour. [id] (`agent:<id>`) marks one subagent's report, counted
 * once per model and speed. Older nodes omit the list.
 */
@Serializable
data class TokenUsage(
    val id: String? = null,
    val model: String? = null,
    @SerialName("in") val input: Long = 0,
    @SerialName("out") val output: Long = 0,
    @SerialName("cache_read") val cacheRead: Long = 0,
    @SerialName("cache_write") val cacheWrite: Long = 0,
    @SerialName("cache_write_1h") val cacheWrite1h: Long = 0,
    val fast: Boolean = false,
) {
    /** A subagent's or workflow agent's report. Entries with the same id, model and speed are one report. */
    val report: Boolean get() = !id.isNullOrBlank()
}

/**
 * The built-in catalog's reference price in USD per one million tokens (`proto.ModelPrice`). A missing kind is unknown,
 * not free. Input and output are present whenever the catalog has a price.
 */
@Serializable
data class ModelPrice(
    val input: Double? = null,
    val output: Double? = null,
    @SerialName("cache_read") val cacheRead: Double? = null,
    @SerialName("cache_write") val cacheWrite: Double? = null,
    @SerialName("cache_write_1h") val cacheWrite1h: Double? = null,
)

/**
 * Runtime-recorded tool outcome on a `tool_result` [Item] (`proto.ToolOutcome`, docs/protocol/protocol.md "Tool
 * outcomes"). Unknown future statuses decode to `"unknown"` via [WireEnum]; malformed optional fields fall back
 * without dropping the parent item.
 */
@KeepGeneratedSerializer
@Serializable(with = ToolOutcomeSerializer::class)
data class ToolOutcome(
    @WireEnum("ok", "failed", "no_match", "denied", "blocked", "interrupted", "timed_out", "background", "unknown")
    @SerialName("status") val status: String? = null,
    @SerialName("exit_code") val exitCode: Int? = null,
    @SerialName("duration_ms") val durationMs: Long? = null,
)

@KeepGeneratedSerializer
@Serializable(with = ItemSerializer::class)
data class Item(
    @SerialName("id") val id: String,
    @SerialName("seq") val seq: Int = 0,
    @WireTime @SerialName("ts") val ts: String? = null,
    @SerialName("role") val role: String = "",
    @WireEnum("text", "thinking", "tool_use", "tool_result", "notice", "recap", "image", "fold", "turn_duration", "visualization", "unknown")
    @SerialName("kind") val kind: String = "unknown",
    @SerialName("text") val text: String? = null,
    @SerialName("tool_use_id") val toolUseId: String? = null,
    @SerialName("tool_name") val toolName: String? = null,
    @SerialName("tool_input") val toolInput: JsonElement? = null,
    @SerialName("is_error") val isError: Boolean? = null,
    /** The runtime's own outcome on a `tool_result`, when the node recorded one (`proto.ToolOutcome`). */
    @SerialName("outcome") val outcome: ToolOutcome? = null,
    @SerialName("full_size") val fullSize: Int? = null,
    @SerialName("image") val image: ImagePayload? = null,
    @SerialName("queued") val queued: Boolean? = null,
    @SerialName("from") val from: String? = null,
    @SerialName("wake") val wake: Boolean? = null,
    val task: TaskNote? = null,
    val fold: Fold? = null,
    /** A user-visible action hidden in this work range; repeated full items retain it as on iOS. */
    @SerialName("supervision_user") val supervisionUser: Boolean? = null,
    @SerialName("turn_duration") val turnDuration: TurnDuration? = null,
    /** The client message id of the message sent from a phone that this item came from (#968): its text, images,
     *  queued copy, or the notice it became. Older hubs never send it. */
    @SerialName("client_msg_id") val clientMsgId: String? = null,
    /**
     * Claude Code took this message back before answering it (Esc, or Interrupt from an app, before any reply):
     * set by the node on every item of the message (its words and its pictures); absent on older hubs and ordinary
     * items (defaults to false). Kept in the store, never drawn as a sent message or allowed to start a turn
     * (docs/protocol/protocol.md "Withdrawn messages", #24231, #24370).
     */
    @SerialName("withdrawn") val withdrawn: Boolean = false,
    /** On a notice: the context was compacted here (Claude Code's compact_boundary); the chat draws it as a divider. */
    val compact: CompactBoundary? = null,
    /** A message Persona typed in for the model (a task's notice, a scheduled run…), not by the user; the hub marks it
     *  (docs/protocol/protocol.md "Messages injected by Persona"), older hubs do not (core/domain `injectedOf`). */
    val injected: Injected? = null,
    /** Optional provenance for model input that was not typed by the user. Older hubs omit it. */
    val source: MessageSource? = null,
    /** On a notice: a Claude Code model_refusal_* record (#2289, #2528), its public fields only. */
    @SerialName("model_refusal") val modelRefusal: ModelRefusal? = null,
    /**
     * The model that wrote this assistant item as the transcript records it (Claude Code's `message.model`, a Codex turn's
     * model); null where it does not say (user items, older hubs). The chat marks where the replies' model changes by it.
     */
    val model: String? = null,
    /**
     * On a system notice: a silent model switch recorded here (`""` for the launcher default, #26534 / #26575).
     * Folded onto the following reply's model label rather than drawn as a standalone row. Absent on older hubs.
     */
    @SerialName("model_switch") val modelSwitch: String? = null,
    @SerialName("turn_model") val turnModel: String? = null,
    /** What the model requests this item stands for used (#5426). Older hubs omit it. */
    val usage: List<TokenUsage> = emptyList(),
    /**
     * The language the assistant text reply is written in ("zh", "ja", or "en"), read off its words by the node and
     * forwarded by the hub (`server/internal/textlang`, `docs/protocol/protocol.md` "text_lang", #21695, #21713).
     * Absent when the hub cannot tell, on non-assistant items, and from older hubs/nodes.
     */
    @SerialName("text_lang") val textLang: String? = null,
    val narration: Boolean? = null,
    @SerialName("codex_heartbeat_quiet") val codexHeartbeatQuiet: Boolean? = null,
    @SerialName("source_fingerprint") val sourceFingerprint: String? = null,
    /** Out-of-band, read-only views rendered beside this item. */
    @SerialName("tool_views") val toolViews: List<ExtensionView> = emptyList(),
    /** What a BotMux-wrapped message or `botmux send` call says without its wrapper ([Botmux]); older nodes omit it. */
    val botmux: Botmux? = null,
    /** Earlier than the latest context compaction boundary (#18238); cannot rewind or edit in place. */
    @SerialName("before_compact") val beforeCompact: Boolean = false,
    /** Belongs to a retired logical segment before an engine/machine switch (#18238); cannot rewind or edit in place. */
    @SerialName("retired_segment") val retiredSegment: Boolean = false,
    /** Prior edited/rewound versions anchored at this user message (#18238); absent on unedited items and older hubs. */
    @SerialName("branch_group") val branchGroup: BranchGroup? = null,
    /** Durable-copy completeness marker for an oversized/truncated history row (#36137); absent when complete. */
    @SerialName("stored") val stored: StoredItem? = null,
    /** On a `visualization` item: the HTML page the reply shows there. */
    val visualization: Visualization? = null,
)

/** The `client_hello` / `X-Persona-Features` feature that says this app draws a reply's HTML pages ([Visualization]). */
const val VisualizationsFeature = "visualizations"

/**
 * An HTML page a reply shows (`proto.Visualization`, docs/android/android.md "Pages in a reply (#41216)"): the page's
 * file on the session's computer. The page itself is read when it is drawn (`ChatRepository.loadVisualization`).
 * [mode] is the room it was made for, `regular` when the wire names none; the chat gives every page its own width.
 */
@Serializable
data class Visualization(
    val path: String = "",
    @WireEnum("regular", "wide", "unknown") val mode: String = "regular",
    val title: String? = null,
) {
    /** What the page is called: its title on one line, else its file name. */
    val name: String get() = title.orEmpty().trim().replace(blankRuns, " ").ifEmpty { path.substringAfterLast('/').substringAfterLast('\\') }
}

private val blankRuns = Regex("\\s+")

/**
 * Wire `proto.StoredItem`: [complete] is false when the persisted row is truncated, so its arguments cannot prove an
 * internal verdict and the background fold boundary fails visible. The remaining source-locator fields are not needed
 * by the client classifier and are ignored under the lenient wire JSON.
 */
@Serializable
data class StoredItem(
    @SerialName("complete") val complete: Boolean = true,
)

/** One selectable entry inside a [BranchGroup] version switcher (`‹ 1/2 ›`, #18238). */
@KeepGeneratedSerializer
@Serializable(with = BranchVersionSerializer::class)
data class BranchVersion(
    @SerialName("version_index") val versionIndex: Int = 1,
    @SerialName("branch_id") val branchId: String? = null,
    val current: Boolean = false,
    @SerialName("item_id") val itemId: String? = null,
    val kind: String? = null,
    val preview: String? = null,
    @SerialName("item_count") val itemCount: Int? = null,
    @WireTime @SerialName("created_at") val createdAt: String? = null,
    val source: String? = null,
)

/** Overlaid on an active user [Item] when prior edited or rewound versions exist at its anchor (#18238). */
@KeepGeneratedSerializer
@Serializable(with = BranchGroupSerializer::class)
data class BranchGroup(
    @SerialName("group_id") val groupId: String = "",
    @SerialName("anchor_item_id") val anchorItemId: String = "",
    @SerialName("current_index") val currentIndex: Int = 1,
    val total: Int = 1,
    val versions: List<BranchVersion> = emptyList(),
)

/** Detached read-only branch from a pure "Rewind to here" with no replacement message yet (#18238). */
@KeepGeneratedSerializer
@Serializable(with = TailBranchSerializer::class)
data class TailBranch(
    @SerialName("branch_id") val branchId: String = "",
    @SerialName("group_id") val groupId: String = "",
    @SerialName("anchor_item_id") val anchorItemId: String = "",
    val kind: String = "rewind",
    val preview: String? = null,
    @SerialName("item_count") val itemCount: Int = 0,
    @WireTime @SerialName("created_at") val createdAt: String? = null,
    val source: String? = null,
)

/** Lazy-loaded historical branch snapshot (`GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}`, #18238). */
@KeepGeneratedSerializer
@Serializable(with = ConversationBranchSerializer::class)
data class ConversationBranch(
    @SerialName("branch_id") val branchId: String = "",
    @SerialName("group_id") val groupId: String = "",
    @SerialName("anchor_item_id") val anchorItemId: String = "",
    @SerialName("replaced_item_id") val replacedItemId: String = "",
    @SerialName("superseded_by_item_id") val supersededByItemId: String = "",
    @SerialName("version_index") val versionIndex: Int = 1,
    val kind: String = "edit",
    val source: String? = null,
    @SerialName("read_only") val readOnly: Boolean = true,
    val partial: Boolean = false,
    @SerialName("item_count") val itemCount: Int = 0,
    @WireTime @SerialName("created_at") val createdAt: String? = null,
    val items: List<Item> = emptyList(),
    val feed: List<FeedItem> = emptyList(),
)

/**
 * A Claude Code model_refusal_* record as the hub gives it (server proto.ModelRefusal, #2528): its known fields with
 * values as recorded (unknown ones included) and [text], the refusal's own words. Never the record's line: older hubs
 * also sent it as `raw`, which is not decoded, so it is never shown or kept.
 *
 * The recovery fields are present only when the node projects its own bounded recovery onto this shape (#7824): a
 * runtime-written record never sets them, so they decode to their defaults and older records render unchanged.
 * [recoveryReset] says when the configured model is available again; [recoveryExhausted] marks an exhausted chain
 * (then [fallbackModel] is empty); [recoveryReturning] that the configured model answered a probe and the next request
 * runs on it again; [recoveryTried] lists every model tried, in order, joined by arrows.
 */
@KeepGeneratedSerializer
@Serializable(with = ModelRefusalSerializer::class)
data class ModelRefusal(
    val subtype: String = "",
    @SerialName("original_model") val originalModel: String? = null,
    @SerialName("fallback_model") val fallbackModel: String? = null,
    val category: String? = null,
    val scope: String? = null,
    val explanation: String? = null,
    val text: String? = null,
    @WireTime @SerialName("recovery_reset") val recoveryReset: String? = null,
    @SerialName("recovery_exhausted") val recoveryExhausted: Boolean = false,
    @SerialName("recovery_returning") val recoveryReturning: Boolean = false,
    @SerialName("recovery_tried") val recoveryTried: String? = null,
)

object ModelRefusalSerializer : WireSerializer<ModelRefusal>(ModelRefusal.generatedSerializer())

/** What an assistant chat was switched to in an app (server proto.ModelPick): a launcher and, when picked, its model and effort. */
@KeepGeneratedSerializer
@Serializable(with = ModelPickSerializer::class)
data class ModelPick(
    val launcher: String = "",
    val model: String? = null,
    val effort: String? = null,
    val runtime: String? = null,
    val channel: String? = null,
    /** Pinned (feature `assistant_model_pick_pin`): Switch all models never makes the conversation follow the defaults. */
    val pinned: Boolean = false,
) {
    override fun toString(): String = buildString {
        append("ModelPick(launcher=").append(launcher)
        append(", model=").append(model)
        append(", effort=").append(effort)
        if (runtime != null || channel != null) {
            append(", runtime=").append(runtime)
            append(", channel=").append(channel)
        }
        if (pinned) append(", pinned=true")
        append(')')
    }
}

object ModelPickSerializer : WireSerializer<ModelPick>(ModelPick.generatedSerializer())

/**
 * What POST …/queue answers (docs/protocol/protocol.md, `spec/fixtures/wire/queue.json`): the messages that were queued before
 * the edit, in order ([queue]) and, in a Persona conversation, each one's photos for the composer ([images]: entry i is
 * message i's, null for a message without photos; empty when no message had any).
 */
@KeepGeneratedSerializer
@Serializable(with = QueueEditSerializer::class)
data class QueueEdit(
    val queue: List<String> = emptyList(),
    val images: List<List<ImagePayload>?> = emptyList(),
) {
    /** The photos of the message at [index]; none when it had none. */
    fun imagesOf(index: Int): List<ImagePayload> = images.getOrNull(index).orEmpty()
}

object QueueEditSerializer : WireSerializer<QueueEdit>(QueueEdit.generatedSerializer())

/**
 * A launcher switch waiting for the user's next message (server proto.PendingSwitch): the launcher, the model and effort
 * picked (null: the launcher's default model, the effort it runs with now), the engine when the switch moves the
 * conversation to the other one ([agent], `claude` / `codex`), and when it was picked.
 */
@KeepGeneratedSerializer
@Serializable(with = PendingSwitchSerializer::class)
data class PendingSwitch(
    val launcher: String = "",
    val model: String? = null,
    val effort: String? = null,
    val agent: String? = null,
    @WireTime val at: String? = null,
)

object PendingSwitchSerializer : WireSerializer<PendingSwitch>(PendingSwitch.generatedSerializer())

/**
 * A model picked while the Agent works, waiting for the turn to end (server proto.QueuedModel): the target [model],
 * the [effort] it runs with (null: the model's own), when it was picked, and [error] when the node dropped it after a
 * failed switch (a failed pick is shown, never applied).
 */
@KeepGeneratedSerializer
@Serializable(with = QueuedModelSerializer::class)
data class QueuedModel(
    val model: String = "",
    val effort: String? = null,
    @WireTime val at: String? = null,
    val error: String? = null,
)

object QueuedModelSerializer : WireSerializer<QueuedModel>(QueuedModel.generatedSerializer())

/** The session and cutoff of one earlier stretch of an Agent conversation. */
@KeepGeneratedSerializer
@Serializable(with = EngineLegSerializer::class)
data class EngineLeg(
    @SerialName("session_id") val sessionId: String = "",
    val agent: String = "",
    @WireTime val until: String? = null,
)

object EngineLegSerializer : WireSerializer<EngineLeg>(EngineLeg.generatedSerializer())

/** A pending "back to the configured model" (server proto.ModelRestore): `next_start`, the next start asks for [to]. */
@KeepGeneratedSerializer
@Serializable(with = ModelRestoreSerializer::class)
data class ModelRestore(
    val state: String = "",
    val to: String? = null,
    @WireTime val at: String? = null,
)

object ModelRestoreSerializer : WireSerializer<ModelRestore>(ModelRestore.generatedSerializer())

/** Source titles are business data; clients localize the fallback for each kind. */
@KeepGeneratedSerializer
@Serializable(with = MessageSourceSerializer::class)
data class MessageSource(
    val kind: String = "",
    @SerialName("conversation_id") val conversationId: String? = null,
    val title: String? = null,
    @SerialName("owner_subscribed") val ownerSubscribed: Boolean = false,
    @SerialName("owner_quoted") val ownerQuoted: Boolean = false,
    @SerialName("reaction_id") val reactionId: String? = null,
) {
    val ownerVisible: Boolean get() = ownerSubscribed || ownerQuoted
}

object MessageSourceSerializer : WireSerializer<MessageSource>(MessageSource.generatedSerializer())

/** What a message Persona wrote for the model is: [line] is what the chat shows instead of it. */
@KeepGeneratedSerializer
@Serializable(with = InjectedSerializer::class)
data class Injected(
    /** task_notice | followup | system */
    val kind: String = "",
    /** task_notice: done | needs | interrupted | failed; followup: once | daily | interval | wake; system: lost_tasks */
    val state: String? = null,
    val title: String? = null,
    val machine: String? = null,
    @SerialName("todo_id") val todoId: String? = null,
    val line: String = "",
    /** followup once | daily | interval: what the task asks. */
    val detail: String? = null,
    /** system/supervise: info | triage | user — "user" must stay visible in the chat (web `supervisionVisible`); older hubs omit it. */
    val level: String? = null,
)

object InjectedSerializer : WireSerializer<Injected>(Injected.generatedSerializer())

/** How a compaction came about: [trigger] `manual` (/compact) or `auto`, and the context's size before it. */
@KeepGeneratedSerializer
@Serializable(with = CompactBoundarySerializer::class)
data class CompactBoundary(
    val trigger: String? = null,
    @SerialName("pre_tokens") val preTokens: Long? = null,
)

object CompactBoundarySerializer : WireSerializer<CompactBoundary>(CompactBoundary.generatedSerializer())

@KeepGeneratedSerializer
@Serializable(with = TurnDurationSerializer::class)
data class TurnDuration(
    @SerialName("duration_ms") val durationMs: Long? = null,
    val source: String = "",
    @SerialName("turn_id") val turnId: String? = null,
    @SerialName("parent_uuid") val parentUuid: String? = null,
    @SerialName("user_item_id") val userItemId: String? = null,
)

object TurnDurationSerializer : WireSerializer<TurnDuration>(TurnDuration.generatedSerializer())

@KeepGeneratedSerializer
@Serializable(with = QuestionOptionSerializer::class)
data class QuestionOption(
    @SerialName("label") val label: String = "",
    @SerialName("description") val description: String? = null,
    /** A manager-local answer (`defer`); absent from older hubs and from choices that message the Agent. */
    @SerialName("action") val action: String? = null,
    /** What the option would look like (a mockup, snippet or config; Claude Code AskUserQuestion `preview`). */
    @SerialName("preview") val preview: String? = null,
)

@KeepGeneratedSerializer
@Serializable(with = QuestionSerializer::class)
data class Question(
    @SerialName("question") val question: String = "",
    @SerialName("header") val header: String? = null,
    @SerialName("multi_select") val multiSelect: Boolean = false,
    @SerialName("options") val options: List<QuestionOption> = emptyList(),
    val body: String? = null,
    @SerialName("body_format") val bodyFormat: String? = null,
)

@KeepGeneratedSerializer
@Serializable(with = DialogOptionSerializer::class)
data class DialogOption(@SerialName("key") val key: String = "", @SerialName("label") val label: String = "", @SerialName("detail") val detail: String? = null, @SerialName("kind") val kind: String? = null, val keys: List<String>? = null,
    /** Ticked at the computer (a multi-select box) when the dialog was read. */
    @SerialName("checked") val checked: Boolean = false)

/** A terminal dialog the hub parsed (server/internal/screen). One answer shape for both: a single-choice dialog
 *  answers with [Resolution.option]; a multi-select one ([multi]) ticks options and sends them all in
 *  [Resolution.options], its free text in [Resolution.text]. */
@KeepGeneratedSerializer
@Serializable(with = ScreenDialogSerializer::class)
data class ScreenDialog(
    @SerialName("header") val header: String? = null,
    @SerialName("question") val question: String = "",
    @SerialName("detail") val detail: String? = null,
    @SerialName("options") val options: List<DialogOption> = emptyList(),
    @SerialName("rev") val rev: String = "",
    /** Options are checkboxes, sent together by the submit row, instead of one answer on tap. */
    @SerialName("multi") val multi: Boolean = false,
    /** The submit row's own label ("Submit", or "Next" when another question follows). */
    @SerialName("submit") val submit: String? = null,
    /** Claude Code's command prompt, read off the terminal (#5265); absent on older hubs and other dialogs. */
    @SerialName("command") val command: String? = null,
    @SerialName("description") val description: String? = null,
    @SerialName("warning") val warning: String? = null,
    @SerialName("risk") val risk: String? = null,
    @SerialName("deadline") val deadline: String? = null,
    @SerialName("deadline_action") val deadlineAction: String? = null,
    @WireTime @SerialName("deadline_at") val deadlineAt: String? = null,
)

/** Something a permission card asks to fill in before approving (`proto.Field`, a password); see [Interaction.fields]. */
@KeepGeneratedSerializer
@Serializable(with = InteractionFieldSerializer::class)
data class InteractionField(
    val key: String = "",
    val label: String = "",
    val placeholder: String? = null,
    val secret: Boolean = false,
    val optional: Boolean = false,
)

/**
 * One selectable outbound sending identity on a permission card (`proto.SenderOption`) or `/senders` endpoint.
 * Wire fields mirror the hub's JSON exactly; [available] and [isUserIdentity] are convenience accessors.
 */
@KeepGeneratedSerializer
@Serializable(with = SenderOptionSerializer::class)
data class SenderOption(
    val key: String = "",
    val label: String = "",
    val detail: String? = null,
    val connector: String = "",
    /** `"bot"` or `"user"`. */
    val identity: String = "",
    /** `"group"`, `"owner_dm"`, `"bot_dm"`, or `"unknown"`. */
    @SerialName("chat_scope") val chatScope: String? = null,
    val disabled: Boolean = false,
    @SerialName("unavailable_reason") val unavailableReason: String? = null,
    val hint: String? = null,
) {
    val available: Boolean get() = !disabled
    val isUserIdentity: Boolean get() = identity == "user"
    val isBotIdentity: Boolean get() = identity == "bot"
}

/**
 * Quoted reply shown with an outward message preview (`message_preview.reply_preview`). Every field is optional.
 * The hub sends `reply_preview` as a plain string (`proto.ApprovalMessagePreview.ReplyPreview`), while older
 * payloads and fixtures carry the object shape `{sender, text}`; [MessagePreviewReplySerializer] decodes both.
 */
@KeepGeneratedSerializer
@Serializable(with = MessagePreviewReplySerializer::class)
data class MessagePreviewReply(
    val sender: String? = null,
    val text: String? = null,
)

/**
 * Human-readable content of one outward message a permission card asks to send (`proto.ApprovalMessagePreview`).
 * Every field is optional and additive over older hubs, so a legacy payload without `message_preview` decodes
 * unchanged and unknown nested keys are ignored. The canonical body is [body] (see U1-V1 through U1-V7).
 */
@Serializable
data class MessagePreview(
    @SerialName("target_name") val targetName: String? = null,
    @SerialName("target_id") val targetId: String? = null,
    @SerialName("target_kind") val targetKind: String? = null,
    @SerialName("mentions") val mentions: List<String>? = null,
    @SerialName("body") val body: String? = null,
    @SerialName("truncated") val truncated: Boolean? = null,
    @SerialName("channel") val channel: String? = null,
    @SerialName("operation") val operation: String? = null,
    @SerialName("subject") val subject: String? = null,
    @SerialName("reply_to") val replyTo: String? = null,
    @SerialName("reply_preview") val replyPreview: MessagePreviewReply? = null,
    @SerialName("body_format") val bodyFormat: String? = null,
    @SerialName("body_sha256") val bodySha256: String? = null,
    @SerialName("sender_key") val senderKey: String? = null,
    @SerialName("sender_label") val senderLabel: String? = null,
    @SerialName("sender_identity") val senderIdentity: String? = null,
    @SerialName("attachments") val attachments: List<String>? = null,
    @SerialName("editable") val editable: Boolean? = null,
    @SerialName("original_runes") val originalRunes: Int? = null,
    @SerialName("truncation_reason") val truncationReason: String? = null,
)

/** The context the assistant filled in when it left a question to the user (`proto.Delegate`). */
@KeepGeneratedSerializer
@Serializable(with = DelegateSerializer::class)
data class Delegate(
    @SerialName("what") val what: String? = null,
    @SerialName("why_now") val whyNow: String? = null,
    /** An option's exact label; several questions are joined with a full-width semicolon. */
    @SerialName("recommend") val recommend: String? = null,
    @SerialName("cost") val cost: String? = null,
    @SerialName("reason") val reason: String? = null,
    @WireTime @SerialName("deadline") val deadline: String? = null,
    val links: List<TodoCardLink>? = null,
)

/** Node's static assessment of a command submitted through a command gate; absent on older hubs. */
@Serializable
data class GatedCommandSummary(
    val risk: String = "",
    val script: Boolean = false,
    val references: List<String> = emptyList(),
    @SerialName("line_count") val lineCount: Int = 0,
    @SerialName("local_files") val localFiles: Boolean = false,
)

@KeepGeneratedSerializer
@Serializable(with = InteractionSerializer::class)
data class Interaction(
    @SerialName("id") val id: String,
    @SerialName("machine_id") val machineId: String = "",
    @SerialName("session_id") val sessionId: String = "",
    @SerialName("session_title") val sessionTitle: String? = null,
    @SerialName("folded_under") val foldedUnder: String? = null,
    /** Beside [foldedUnder] when the folded ancestor lives on another computer; null for same-machine folds. */
    @SerialName("folded_under_machine_id") val foldedUnderMachineId: String? = null,
    @SerialName("folded_as") val foldedAs: String? = null,
    /** The side session whose chat this card belongs to when it comes from a row folded through one (#7944). */
    @SerialName("folded_side") val foldedSide: String? = null,
    /** The task its agent works for (docs/assistant/unified-entry.md), named by the hub. */
    @SerialName("task_title") val taskTitle: String? = null,
    @SerialName("cwd") val cwd: String? = null,
    @WireEnum("question", "plan", "permission", "screen", "elicitation", "unknown")
    @SerialName("kind") val kind: String = "unknown",
    @WireTime @SerialName("expires_at") val expiresAt: String? = null,
    @SerialName("tool_use_id") val toolUseId: String? = null,
    val resumable: Boolean? = null,
    @WireTime @SerialName("created_at") val createdAt: String? = null,
    @SerialName("tool_name") val toolName: String? = null,
    @SerialName("questions") val questions: List<Question>? = null,
    /** The runtime can discard this question without answering or interrupting the task. */
    @SerialName("can_cancel") val canCancel: Boolean? = null,
    val reversible: Boolean? = null,
    @SerialName("plan") val plan: String? = null,
    @SerialName("plan_then") val planThen: String? = null,
    @SerialName("tool_input") val toolInput: JsonElement? = null,
    @SerialName("summary") val summary: String? = null,
    @SerialName("screen") val screen: String? = null,
    @SerialName("dialog") val dialog: ScreenDialog? = null,
    @SerialName("secret") val secret: Boolean? = null,
    @SerialName("agent_id") val agentId: String? = null,
    @SerialName("agent_type") val agentType: String? = null,
    @SerialName("mcp_server_name") val mcpServerName: String? = null,
    @SerialName("mcp_config_source") val mcpConfigSource: String? = null,
    val elicitation: Elicitation? = null,
    /** Who asks when it is not Claude Code: "codex", "traex", or an agent runtime's agent ("dsh"; docs/integrations/runtimes.md). */
    val agent: String? = null,
    /** What the hub calls an agent this app does not know ("DSH"). */
    @SerialName("agent_label") val agentLabelHint: String? = null,
    /** What "always allow" allows here; a card from another agent offers it only with this (as on iOS). */
    @SerialName("always_label") val alwaysLabel: String? = null,
    /** The persisted scope granted by this card; absent on older hubs and terminal-only sessions. */
    @SerialName("always_keys") val alwaysKeys: List<String>? = null,
    /**
     * Whether the manager keeps an "always allow" for this card (#3590): false on its own cards, which keep nothing, so
     * they offer only Allow and Deny; true where it does, another agent's card included. Absent (an older hub, an
     * Agents session's card): the card's own rule (`offersAlways` in core:domain).
     */
    @SerialName("always_honored") val alwaysHonored: Boolean? = null,
    /** Why the agent asks for this permission, in its own words (Codex). */
    val reason: String? = null,
    /** Filled in before approving (adding a mail account's password); the hub refuses allow without the required ones. */
    val fields: List<InteractionField>? = null,
    /** Editable outbound text on a permission card (`proto.Interaction.EditableText`); edited_text is only valid when non-empty. */
    @SerialName("editable_text") val editableText: String? = null,
    /** Selectable outbound sending identities on a permission card; when non-empty, "Always allow" is never offered. */
    @SerialName("sender_options") val senderOptions: List<SenderOption>? = null,
    /** Preferred sending identity key among [senderOptions]; empty/disabled means no silent fallback or auto-promotion. */
    @SerialName("default_sender") val defaultSender: String? = null,
    /** Server-computed deterministic voice and fact lint report attached to an outbound approval card. */
    @SerialName("lint_report") val lintReport: VoiceLintReport? = null,
    /** Canonical LF-normalized UTF-8 SHA-256 hex digest of the frozen outbound draft. */
    @SerialName("draft_sha256") val draftSha256: String? = null,
    /** Owning manager, including page permissions; older hubs omit it for the default manager. */
    @SerialName("manager") val manager: String? = null,
    /** The manager's name for the tool, including what this call does where it adds that ("Report to supervisor · Done"). */
    @SerialName("tool_title") val toolTitle: String? = null,
    /** The tool alone, without what this call does, for the scope of "Always allow". */
    @SerialName("tool_name_title") val toolNameTitle: String? = null,
    /** The rule a question a supervisor passed up suggests (#4929); the card comes again without it once it was answered. */
    val suggestion: RuleSuggestion? = null,
    /** A prepared approval whose current deadline is authoritative while the hub keeps it pending; absent on older hubs. */
    @SerialName("can_clarify") val canClarify: Boolean = false,
    /** A server-owned exact proposal; its complete original payload, not an Always rule, is the approval authority. */
    @SerialName("approval_batch_id") val approvalBatchId: String? = null,
    @SerialName("approval_item_id") val approvalItemId: String? = null,
    @SerialName("owner_proposal") val ownerProposal: Boolean? = null,
    @SerialName("no_expiry") val noExpiry: Boolean? = null,
    @SerialName("owner_approval_phrases") val ownerApprovalPhrases: List<String>? = null,
    /** The assistant is still deciding whether it can answer this question; nothing was pushed yet. */
    @SerialName("delegating") val delegating: Boolean = false,
    /** What the assistant filled in when it handed the question to the user. */
    @SerialName("delegate") val delegate: Delegate? = null,
    /** True when the card has no interactive computer terminal or UI to hand back to; absent/false keeps "Leave to computer". */
    @SerialName("no_hand_back") val noHandBack: Boolean = false,
    /** Card to read: only the place that asked takes its answer; hub refuses /resolve (#41220). */
    @SerialName("terminal_only") val terminalOnly: Boolean? = null,
    /** Optional app id with [terminalOnly] (e.g. `"orca"`), omitted when the agent's own terminal takes the answer (#41220). */
    @SerialName("answer_in") val answerIn: String? = null,
    /** The authoritative interaction whose display-only copy this is; absent on the authoritative card. */
    @SerialName("mirror_of") val mirrorOf: String? = null,
    /** The hub sets this for terminal Codex questions whose answers can be queued. */
    @SerialName("can_queue_answer") val canQueueAnswer: Boolean? = null,
    /** The delivery state of the answer to this terminal Codex question. See [AnswerDelivery] (#18270). */
    @SerialName("answer_delivery") val answerDelivery: String? = null,
    /** When the manager accepted the queued answer (RFC 3339, #19397). */
    @WireTime @SerialName("answer_queued_at") val answerQueuedAt: String? = null,
    /** Structured reason why a queued answer is waiting before delivery (#19397). */
    @SerialName("answer_wait_reason") val answerWaitReason: String? = null,
    /** Whether the user may explicitly interrupt the turn to deliver the queued answer now (#19397). */
    @SerialName("can_interrupt_answer") val canInterruptAnswer: Boolean? = null,
    /** Opt-in card rendering format (e.g. `"markdown"`); absent keeps literal text. */
    @SerialName("format") val format: String? = null,
    /** Explicit independent review card report markdown (`tool_name == "persona_session_review"`). */
    @SerialName("review_report") val reviewReport: String? = null,
    @SerialName("review_count") val reviewCount: Int? = null,
    @SerialName("blocking_count") val blockingCount: Int? = null,
    @SerialName("reviewer_session_id") val reviewerSessionId: String? = null,
    @SerialName("reviewer_launcher") val reviewerLauncher: String? = null,
    @SerialName("reviewer_model") val reviewerModel: String? = null,
    @SerialName("review_kind") val reviewKind: ReviewKind? = null,
    @SerialName("review_content_hash") val reviewContentHash: String? = null,
    /** Optional display evidence for a question. Kept as JSON so invalid evidence cannot discard the question. */
    @SerialName("context_view") val contextView: JsonElement? = null,
    /** Node gate assessment for a gated shell command; absent on ordinary cards and older hubs. */
    @SerialName("gated_command") val gatedCommand: GatedCommandSummary? = null,
    /** Manager's shell-grammar proof that the command only reads; absent on older hubs. */
    @SerialName("read_only_command") val readOnlyCommand: Boolean? = null,
    /** True when the hub knows this permission card performs an outward write; absent on older hubs. */
    @SerialName("outward_write") val outwardWrite: Boolean? = null,
    /** Server-stamped classification for built-in approvals; absent on older hubs and ordinary tool cards. */
    @SerialName("decision_class") val decisionClass: String? = null,
    /**
     * The manager requires the owner to open the complete card before Allow is offered (#28614), e.g. an
     * `ix_tone_proposal_` tone proposal. Absent or false keeps the existing quick-Allow behavior; the same flag is
     * mirrored on the generated `PendingCard` shape (`card.requires_review`).
     */
    @SerialName("requires_review") val requiresReview: Boolean = false,
    /** Canonical outward message preview (`proto.ApprovalMessagePreview`); additive and absent on older hubs (U1-V3). */
    @SerialName("message_preview") val messagePreview: MessagePreview? = null,
    /**
     * Client-only outward channel remembered when [degradeOutboundPreview] drops `message_preview`; never serialized
     * and never sent on the wire. Keeps a degraded channel-only outward card fail-closed without a preview payload.
     */
    @kotlinx.serialization.Transient val degradedPreviewChannel: String? = null,
    /** The bot whose chat asks, as `Session.bot`; on the card since its session may be outside the listed page. */
    @SerialName("bot") val bot: SessionBot? = null,
    /**
     * Client-only marker remembering that [degradeOutboundPreview] dropped a canonical preview from an outward card
     * (U1-V3); never serialized and never sent on the wire. Keeps a degraded outward card fail-closed (`Absent` and
     * blocked) even when its only outward signal was `message_preview`.
     */
    @kotlinx.serialization.Transient val degradedOutboundPreview: Boolean = false,
) {
    /** True when this card is an independent review card (`persona_session_review`). */
    val isSessionReview: Boolean get() = kind == "question" && toolName == SESSION_REVIEW_TOOL
    val answerDeliveryState: AnswerDelivery? get() = AnswerDelivery.entries.firstOrNull { it.wire == answerDelivery }
    val answerLocked: Boolean get() = answerDeliveryState?.locksAnswer == true
    val canInterruptQueuedAnswer: Boolean
        get() = answerDeliveryState == AnswerDelivery.Queued && canInterruptAnswer == true

    val sessionKey: SessionKey get() = SessionKey(machineId, sessionId)
    /** Aggregate surfaces count the authoritative request; conversation views still show both cards. */
    val isDisplayMirror: Boolean get() = !mirrorOf.isNullOrEmpty()
    /** The one exact reply this card advertises. Anything else stays an ordinary card action. */
    val ownerApprovalPhrase: String?
        get() = ownerApprovalPhrases?.firstOrNull()?.takeIf {
            kind == "permission" && ownerProposal == true && !approvalBatchId.isNullOrBlank() &&
                machineId.isNotBlank() && sessionId.isNotBlank() && it.isNotBlank()
        }
    /** Only questions are delegated; a direct answer while this is true still wins. */
    val isDelegating: Boolean get() = kind == "question" && delegating
    /** A non-question card held by a task's supervisor (`delegating: true`): not the owner's until escalated (#17453). */
    val isSupervisorHeld: Boolean get() = delegating && kind != "question"
    /** True when only the terminal or another app takes the answer (#41220). */
    val isTerminalOnly: Boolean get() = terminalOnly == true
    /** Normalized lowercase app id when [isTerminalOnly] names a specific app (e.g. `"orca"`), null otherwise (#41220). */
    val answerInApp: String? get() = if (isTerminalOnly) answerIn?.trim()?.lowercase()?.takeIf(String::isNotEmpty) else null
    /** A supported following mode; absent, plan and unknown values keep the legacy approval choices (#3784). */
    val recordedPlanThen: String?
        get() = when (planThen) {
            "default", "acceptEdits", "auto", "bypassPermissions" -> planThen
            else -> null
        }
    /** The page that answers it; resolution still uses this interaction's own id and session. */
    val homeKey: SessionKey
        get() {
            val folded = foldedUnder?.takeIf(String::isNotBlank) ?: return SessionKey(machineId, sessionId)
            return SessionKey(foldedUnderMachineId?.takeIf(String::isNotBlank) ?: machineId, folded)
        }

    /** Asked by an agent other than Claude Code (Codex, a compatible CLI, a runtime's): the card is that agent's, never Claude's. */
    val fromOtherAgent: Boolean get() = !agent.isNullOrEmpty() && agent != "claude"

    /**
     * The agent's name on a card not from Claude Code ("Codex", "a compatible CLI", "DSH", a Paseo provider's "Grok");
     * null for Claude's, and for one that names only Paseo, its engine (a node before #8142 labels every card of Paseo's
     * other providers so): that card reads as one whose agent can't be named (#8143). [fromOtherAgent] says whose card it is.
     * A bot asks by its own name, whichever agent it runs.
     */
    val agentDisplayName: String?
        get() = bot?.name?.trim()?.takeIf(String::isNotEmpty) ?: when (agent) {
            "codex" -> "Codex"
            "traex", "traecli", "trae-cli" -> TraeCliDisplayName
            null, "", "claude" -> null
            PaseoAgent -> agentLabelHint?.trim()?.takeUnless { it.isEmpty() || it.equals(PaseoAgent, ignoreCase = true) }
                ?.let { if (isTraeCliLabel(it)) TraeCliDisplayName else it }
            else -> agentLabelHint?.takeIf(String::isNotBlank) ?: agent
        }

    /**
     * The assistant's password card (`secret_run`, #1137, #1581): commands run on one of the user's computers with a
     * password the user types into the card. Only the card's own form in the conversation or the Agents tab takes the
     * password (Run); every quick entry offers only Deny.
     */
    val isSecretRun: Boolean get() = kind == "permission" && toolName == "secret_run"

    /**
     * A command an agent runs that stopped at a prompt (#14527): its one line is sent as the field `input`, from its
     * own form in the conversation. A node may send the card without fields (the manager adds them), so this is
     * what the answer builder and the card's form key on.
     */
    val isCommandInput: Boolean get() = kind == "permission" && toolName == "command_input"

    /** The manager's one-run secret hand-off (#3962). Only its full card may approve it. */
    val isSecretHandoff: Boolean get() = kind == "permission" && toolName == "secret_handoff"

    /** The allowlisted, provider-described items and run context; never a reference or a secret value. */
    val secretHandoff: SecretHandoffRequest?
        get() {
            if (!isSecretHandoff) return null
            val input = toolInput as? JsonObject
            fun text(key: String, source: JsonObject? = input) =
                (source?.get(key) as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
            // Never hide a malformed variable and leave the remaining secrets approvable: the owner must see every
            // variable covered by this approval, so any unreadable entry invalidates the whole card.
            val rawVariables = input?.get("variables") as? JsonArray ?: return null
            val variables = rawVariables.map { entry ->
                val variable = entry as? JsonObject ?: return null
                val name = text("name", variable)
                if (name.isEmpty()) return null
                SecretHandoffVariable(name, text("provider_name", variable).ifEmpty { text("provider", variable) },
                    text("title", variable))
            }
            return SecretHandoffRequest(variables, text("agent"), text("machine_name"), text("cwd"), text("prompt"))
        }

    /** A password card's computer, purpose, delivery and commands (the commands exactly as sent); null for any other card. */
    val secretRun: SecretRunRequest?
        get() {
            if (!isSecretRun) return null
            val input = toolInput as? JsonObject
            fun text(key: String) = (input?.get(key) as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
            val commands = (input?.get("commands") as? JsonArray).orEmpty()
                .mapNotNull { command -> (command as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank) }
            val delivery = if ((input?.get("delivery") as? JsonPrimitive)?.takeIf { it.isString }?.content == "env") "env" else "stdin"
            return SecretRunRequest(text("machine_name").ifEmpty { text("machine") }, text("purpose"), commands, delivery)
        }

    /** One line for a notification or a list row. */
    val headline: CoreText
        get() = when (kind) {
            // Another agent's card that can't name it says only that it asks (DESIGN_SYSTEM.md 5.6), never "Claude".
            "question" -> questions?.firstOrNull()?.question?.let(CoreText::plain)
                ?: agentDisplayName?.let { CoreText.of(Key.HeadlineQuestion, it) }
                ?: when {
                    fromOtherAgent -> CoreText.of(Key.AskQuestion)
                    agent == "claude" -> CoreText.of(Key.HeadlineQuestion, "Claude")
                    else -> CoreText.of(Key.HeadlineQuestion, "Persona")
                }
            "elicitation" -> CoreText.of(Key.HeadlineElicitation)
            "plan" -> CoreText.of(Key.FleetPlanWaiting)
            // A hand-off's unknown input is never a headline; a password card names its computer.
            "permission" -> if (isSecretHandoff) CoreText.of(Key.HeadlineSecretHandoff) else
                secretRun?.let { CoreText.of(Key.HeadlineSecretRun, it.machine) } ?: run {
                // The manager's title is for people; the raw toolName still decides the card's type and icon.
                val tool: Any = toolTitle?.takeIf(String::isNotBlank) ?: toolDisplayName(toolName) ?: CoreText.of(Key.ToolGeneric)
                val detail = summary?.takeIf { it.isNotBlank() }
                val agent = agentDisplayName
                when {
                    agent != null && detail != null -> CoreText.of(Key.HeadlineAgentPermissionDetail, agent, tool, detail)
                    agent != null -> CoreText.of(Key.HeadlineAgentPermission, agent, tool)
                    detail != null -> CoreText.of(Key.HeadlinePermissionDetail, tool, detail)
                    else -> CoreText.of(Key.HeadlinePermission, tool)
                }
            }
            "screen" -> dialog?.question?.takeIf { it.isNotBlank() }?.let(CoreText::plain) ?: CoreText.of(Key.HeadlineScreen)
            else -> CoreText.of(Key.HeadlineNeedsYou)
        }
}

/** One variable a hand-off offers, and the provider-described item its value comes from. */
data class SecretHandoffVariable(val name: String, val provider: String, val title: String)

/** The complete, non-secret context the owner approves for one Agent run. */
data class SecretHandoffRequest(
    val variables: List<SecretHandoffVariable>,
    val agent: String,
    val machine: String,
    val cwd: String,
    val prompt: String,
)

/** What a password card ([Interaction.isSecretRun], #1137) would run: the computer's name, why, delivery and the commands. */
data class SecretRunRequest(val machine: String, val purpose: String, val commands: List<String>, val delivery: String = "stdin") {
    companion object {
        /** The card's one field, declared by the hub: Run sends the typed password under this key in [Resolution.values]. */
        const val PASSWORD = "password"
    }
}

@Serializable
data class Resolution(
    @SerialName("answers") val answers: Map<String, String>? = null,
    @SerialName("approve") val approve: Boolean? = null,
    @SerialName("mode") val mode: String? = null,
    @SerialName("feedback") val feedback: String? = null,
    @SerialName("allow") val allow: Boolean? = null,
    @SerialName("always") val always: Boolean? = null,
    @SerialName("message") val message: String? = null,
    @SerialName("keys") val keys: List<String>? = null,
    @SerialName("text") val text: String? = null,
    @SerialName("dismiss") val dismiss: Boolean? = null,
    @SerialName("cancel") val cancel: Boolean? = null,
    @SerialName("pre_keys") val preKeys: List<String>? = null,
    @SerialName("option") val option: String? = null,
    /** A multi-select dialog's checked option keys. */
    @SerialName("options") val options: List<String>? = null,
    /** A permission card's field values; only a password card's Run sends one ([SecretRunRequest.PASSWORD]). */
    @SerialName("values") val values: Map<String, String>? = null,
    /** Modified outbound text for a permission card with [Interaction.editableText]; only set on plain allow when actually changed. */
    @SerialName("edited_text") val editedText: String? = null,
    /** Chosen outbound identity key for a permission card with [Interaction.senderOptions]; only set on plain allow. */
    @SerialName("selected_sender") val selectedSender: String? = null,
    /** Explicit owner acknowledgement of blocking voice-lint findings on an unedited allow. */
    @SerialName("ack_hard_blocks") val ackHardBlocks: Boolean? = null,
    /** Canonical SHA-256 hex digest of the exact outbound text approved by the owner. */
    @SerialName("approved_text_sha256") val approvedTextSha256: String? = null,
    /** Optional owner-selected classification of why an outbound draft was edited or declined. */
    @SerialName("edit_reason") val editReason: VoiceLintEditReason? = null,
    /** Who answered when it was not the user in the app (`assistant`); only in a resolution the hub hands back. */
    @SerialName("answered_by") val answeredBy: String? = null,
    /** Why the assistant answered so, beside [answeredBy]; only in a resolution the hub hands back. */
    @SerialName("reason") val reason: String? = null,
    val action: String? = null,
    val content: kotlinx.serialization.json.JsonObject? = null,
    /** Runtime-only exact proposal reply; deliberately never serialized into an ordinary card resolution. */
    @kotlinx.serialization.Transient val ownerApprovalPhrase: String? = null,
)

/** A row of GET /api/v1/interactions/history (iOS `InteractionRecord`): a session's card, how it ended, its answer and when. */
@KeepGeneratedSerializer
@Serializable(with = InteractionRecordSerializer::class)
data class InteractionRecord(
    val interaction: Interaction,
    /** pending, resolved, expired, cancelled or dismissed. */
    val status: String = "",
    val resolution: Resolution? = null,
    @WireTime @SerialName("resolved_at") val resolvedAt: String? = null,
)

object InteractionRecordSerializer : WireSerializer<InteractionRecord>(InteractionRecord.generatedSerializer())

/**
 * A question the assistant answered for the user (iOS `DelegatedAnswer`, docs/assistant/assistant.md "Assistant answers
 * questions first"): the card, what it answered by question text and why, and when (null: unsaid).
 */
data class DelegatedAnswer(val interaction: Interaction, val answers: Map<String, String>, val reason: String, val at: Instant?) {
    val id: String get() = interaction.id

    companion object {
        /** `answered_by` on a question the assistant answered. */
        const val ASSISTANT = "assistant"
    }
}

@Serializable
data class Launcher(@SerialName("name") val name: String, @SerialName("base_url") val baseUrl: String? = null, @SerialName("model") val model: String? = null)

object MachineSerializer : WireSerializer<Machine>(Machine.generatedSerializer())
object MachineLinkSwitchSerializer : WireSerializer<MachineLinkSwitch>(MachineLinkSwitch.generatedSerializer())
object ListeningPortSerializer : WireSerializer<ListeningPort>(ListeningPort.generatedSerializer())

/** A port one of a session's processes listens on and answers HTTP at (`proto.Port`). */
@KeepGeneratedSerializer
@Serializable(with = ListeningPortSerializer::class)
data class ListeningPort(
    val port: Int,
    val addr: String? = null,
    val pid: Int? = null,
    val process: String? = null,
    /** The `<title>` of its `/`, when it answered in time. */
    val title: String? = null,
)
object DetectedEngineSerializer : WireSerializer<DetectedEngine>(DetectedEngine.generatedSerializer())
object LoopInfoSerializer : WireSerializer<LoopInfo>(LoopInfo.generatedSerializer())
object GoalInfoSerializer : WireSerializer<GoalInfo>(GoalInfo.generatedSerializer())
object BackgroundTaskSerializer : WireSerializer<BackgroundTask>(BackgroundTask.generatedSerializer())
object CodexTakeoverCapabilitySerializer : WireSerializer<CodexTakeoverCapability>(CodexTakeoverCapability.generatedSerializer())
object ClaudeTakeoverCapabilitySerializer : WireSerializer<ClaudeTakeoverCapability>(ClaudeTakeoverCapability.generatedSerializer())
object SessionCapabilitiesSerializer : WireSerializer<SessionCapabilities>(SessionCapabilities.generatedSerializer())
object SessionTodoSerializer : WireSerializer<SessionTodo>(SessionTodo.generatedSerializer())
object WorkflowSerializer : WireSerializer<Workflow>(Workflow.generatedSerializer())
object WorkflowAgentSerializer : WireSerializer<WorkflowAgent>(WorkflowAgent.generatedSerializer())
object WorkflowPhaseStatsSerializer : WireSerializer<WorkflowPhaseStats>(WorkflowPhaseStats.generatedSerializer())
object WorkflowToolSerializer : WireSerializer<WorkflowTool>(WorkflowTool.generatedSerializer())
/** The Orca bot that owns a session, when the hub stamps it (`Session.bot`, #42034). [home] marks the bot's open Home Chat. */
@KeepGeneratedSerializer
@Serializable(with = SessionBotSerializer::class)
data class SessionBot(
    val id: String = "",
    val name: String = "",
    val home: Boolean = false,
    /** Nobody has named the chat: its title is only the word its app shows for one, which is dropped when it is read. */
    val untitled: Boolean = false,
    /** The user blocked the bot's folder on its computer: the bot is handled in Orca only ([OrcaOnly]). Absent says nothing. */
    val blocked: Boolean = false,
)
object SessionBotSerializer : WireSerializer<SessionBot>(SessionBot.generatedSerializer())
object SessionSerializer : WireSerializer<Session>(Session.generatedSerializer()) {
    override fun deserialize(decoder: kotlinx.serialization.encoding.Decoder): Session {
        val session = super.deserialize(decoder)
        var result = session
        val raw = result.bot
        if (raw != null) {
            val id = raw.id.trim()
            val name = raw.name.trim()
            val normalized = if (id.isEmpty() && name.isEmpty() && !raw.blocked) null
                else raw.copy(id = id, name = name, untitled = raw.untitled && !raw.home)
            if (normalized != raw) result = result.copy(bot = normalized)
        }
        // "Home" or "Grok Chat" there is no name (#50238): dropped here, no list, search or rename takes it for one. Only the
        // hub knows; a chat somebody gave that very name keeps it.
        if (result.bot?.untitled == true) result = result.copy(title = "")
        if (result.bot?.blocked == true) result = result.inOrcaOnly()
        val pending = result.pendingModel
        if (pending != null) {
            val model = pending.model.trim()
            val effort = pending.effort?.trim()?.takeIf(String::isNotEmpty)
            val error = pending.error?.trim()?.takeIf(String::isNotEmpty)
            val normalized = if (model.isEmpty()) null else QueuedModel(model = model, effort = effort, at = pending.at, error = error)
            if (normalized != pending) result = result.copy(pendingModel = normalized)
        }
        return result
    }
}
object WorkStateSerializer : WireSerializer<WorkState>(WorkState.generatedSerializer())
object WorkAgentSerializer : WireSerializer<WorkAgent>(WorkAgent.generatedSerializer())
object ImagePayloadSerializer : WireSerializer<ImagePayload>(ImagePayload.generatedSerializer())
object BranchVersionSerializer : WireSerializer<BranchVersion>(BranchVersion.generatedSerializer())
object BranchGroupSerializer : WireSerializer<BranchGroup>(BranchGroup.generatedSerializer())
object TailBranchSerializer : WireSerializer<TailBranch>(TailBranch.generatedSerializer())
object ConversationBranchSerializer : WireSerializer<ConversationBranch>(ConversationBranch.generatedSerializer())
object ToolOutcomeSerializer : WireSerializer<ToolOutcome>(ToolOutcome.generatedSerializer())
object ItemSerializer : WireSerializer<Item>(Item.generatedSerializer())
object QuestionOptionSerializer : WireSerializer<QuestionOption>(QuestionOption.generatedSerializer())
object QuestionSerializer : WireSerializer<Question>(Question.generatedSerializer())
object DialogOptionSerializer : WireSerializer<DialogOption>(DialogOption.generatedSerializer())
object ScreenDialogSerializer : WireSerializer<ScreenDialog>(ScreenDialog.generatedSerializer())
object DelegateSerializer : WireSerializer<Delegate>(Delegate.generatedSerializer())
object InteractionSerializer : WireSerializer<Interaction>(Interaction.generatedSerializer()) {
    /**
     * As for the session itself: the title of a bot's chat that nobody has named is no name. Nor is the general word a card has
     * when the hub gives it no title: a bot's card then has none, and says whose it is.
     */
    override fun deserialize(decoder: kotlinx.serialization.encoding.Decoder): Interaction = super.deserialize(decoder).let {
        if (it.isInOrcaOnly) it.inOrcaOnly()
        else if (it.bot != null && (it.bot.untitled && !it.bot.home || isGenericTitle(it.sessionTitle))) it.copy(sessionTitle = null) else it
    }
}
/** What the hub calls a session it gives no title for (its `fleetinventory.GenericTitle`). */
private val genericTitles = setOf("", ".", "persona", "claude code", "assistant")
fun isGenericTitle(title: String?): Boolean = title == null || title.trim().lowercase(java.util.Locale.ROOT) in genericTitles
object InteractionFieldSerializer : WireSerializer<InteractionField>(InteractionField.generatedSerializer())
object SenderOptionSerializer : WireSerializer<SenderOption>(SenderOption.generatedSerializer())

/**
 * Decodes `message_preview.reply_preview` from both wire shapes: the hub's plain string
 * (`proto.ApprovalMessagePreview.ReplyPreview`) becomes [MessagePreviewReply.text], and the legacy object shape
 * `{sender, text}` keeps both fields. Blank strings, missing fields and unexpected shapes degrade to empty fields so
 * a malformed quote never discards its sibling preview fields. Encodes as the object shape.
 */
@OptIn(kotlinx.serialization.InternalSerializationApi::class)
object MessagePreviewReplySerializer : kotlinx.serialization.KSerializer<MessagePreviewReply> {
    private val generated = MessagePreviewReply.generatedSerializer()

    // CONTEXTUAL lets WireSerializer's field cleaner pass a JSON string or object through unchanged; this serializer
    // accepts both shapes. A CLASS descriptor would make the cleaner drop a string reply_preview as malformed.
    override val descriptor: kotlinx.serialization.descriptors.SerialDescriptor =
        kotlinx.serialization.descriptors.buildSerialDescriptor(
            "persona.core.contracts.MessagePreviewReply",
            kotlinx.serialization.descriptors.SerialKind.CONTEXTUAL,
        )

    override fun deserialize(decoder: kotlinx.serialization.encoding.Decoder): MessagePreviewReply {
        val input = decoder as? kotlinx.serialization.json.JsonDecoder
            ?: throw kotlinx.serialization.SerializationException("MessagePreviewReply requires JSON")
        return when (val element = input.decodeJsonElement()) {
            is JsonPrimitive -> if (element.isString) {
                MessagePreviewReply(text = element.content.takeIf(String::isNotBlank))
            } else {
                MessagePreviewReply()
            }
            is JsonObject -> MessagePreviewReply(
                sender = (element["sender"] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.content
                    ?.takeIf(String::isNotBlank),
                text = (element["text"] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.content
                    ?.takeIf(String::isNotBlank),
            )
            else -> MessagePreviewReply()
        }
    }

    override fun serialize(encoder: kotlinx.serialization.encoding.Encoder, value: MessagePreviewReply) =
        encoder.encodeSerializableValue(generated, value)
}
