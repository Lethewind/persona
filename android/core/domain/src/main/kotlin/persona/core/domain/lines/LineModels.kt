package persona.core.domain.lines

import persona.core.contracts.CoreText.Key
import persona.core.contracts.CoreText
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.domain.injectedOf
import java.time.Duration
import java.time.Instant

/** Domain-only additions keep the existing wire Item compatible with its current callers. */
data class LineItem(
    val item: Item, val fold: Fold? = null, val task: TaskNote? = item.task?.let {
        TaskNote(it.kind, it.title, it.status, it.toolUseId, it.taskId, it.detail, it.exitCode, it.outputFile)
    },
    /** Set by [foldCompactions] on the notice that stands for a compaction; the chat draws it as one divider. */
    val compaction: Compaction? = null,
    /** A hub fold's original exchange anchor, retained when its first actual step replaces it. Not a wire ID. */
    val exchangeId: String? = null,
) {
    val id get() = item.id
    val seq get() = item.seq
    val part get() = blockPart(id)
    val kind get() = item.kind
    val text get() = item.text
    val time: Instant? get() = item.ts?.let(::parseLineInstant)
    /** Persona typed it in for the model (a task's notice, a scheduled run…): the chat shows its line, not a bubble. */
    val injected: Injected? by lazy { injectedOf(item) }
    internal val isWork get() = kind in setOf("thinking", "tool_use", "tool_result", "fold") ||
        (kind == "image" && item.toolUseId != null)

    internal fun covers(other: LineItem): Boolean = fold?.let {
        positionCompare(other.seq, other.part, seq, part) >= 0 &&
            positionCompare(other.seq, other.part, it.throughSeq, blockPart(it.throughId)) <= 0
    } ?: false
}

data class Fold(
    val items: Int, val tools: Int, val thoughts: Int,
    val throughSeq: Int, val throughId: String, val until: Instant? = null,
    /** `"background"` for a server cross-turn background summary; null/`"work"` is an ordinary work fold (#35466). */
    val scope: String? = null,
    /** Number of background rounds summarized; 0 when the wire omitted it. */
    val rounds: Int = 0,
    /** Category counts of a background fold, in wire order; empty for ordinary work folds. */
    val categories: List<FoldCategory> = emptyList(),
)

/** One category count inside a server background fold (domain projection of [persona.core.contracts.FoldCategoryCount]). */
data class FoldCategory(val kind: String, val count: Int)

data class TaskNote(
    val kind: String, val title: String, val status: String? = null,
    val toolUseId: String? = null, val taskId: String? = null,
    val detail: String? = null, val exitCode: Int? = null,
    /** Where the task wrote its output on the session's machine ("View output"). */
    val outputFile: String? = null,
) {
    val failed get() = status == "failed" || (exitCode != null && exitCode != 0)
    val terminal get() = status in setOf("completed", "failed", "killed", "stopped", "ended")
}

internal fun blockPart(id: String): Int = id.substringAfterLast('#', "").toIntOrNull() ?: 0
internal fun parseLineInstant(iso: String): Instant? {
    if (iso.isNotEmpty()) {
        val last = iso[iso.length - 1]
        if (last == 'Z' || last == 'z') {
            val fast = persona.core.contracts.parseTime(iso)
            if (fast != null) return fast
        }
    }
    return runCatching { Instant.parse(iso) }.getOrNull()
}
internal fun positionCompare(seq: Int, part: Int, otherSeq: Int, otherPart: Int): Int =
    if (seq == otherSeq) part.compareTo(otherPart) else seq.compareTo(otherSeq)
internal val itemOrder = compareBy<LineItem> { it.seq }.thenBy { it.part }

data class ToolCall(
    val use: LineItem, val result: LineItem?, val images: List<LineItem>,
    /** Launch receipts and every handback retain their own item identity and full-output endpoint. */
    val results: List<LineItem> = listOfNotNull(result),
) {
    val id get() = use.id
    val name get() = use.item.toolName ?: "tool"
    private val agentState get() = results.lastOrNull { it.task?.kind == "agent" }?.task
    val running get() = agentState?.let { !it.terminal } ?: (result == null ||
        (name in setOf("Agent", "Task") && result.text?.let(TaskIndex::isLaunchReceipt) == true))
    val failed get() = agentState?.failed == true || result?.item?.isError == true
}

sealed interface WorkItem {
    val id: String
    val start: Instant?
    val end: Instant?
    val tools: Int get() = 0
    val thoughts: Int get() = 0

    data class Tool(val call: ToolCall) : WorkItem {
        override val id get() = call.id
        override val start get() = call.use.time
        override val end get() = call.result?.time ?: start
        override val tools get() = 1
    }
    data class Thought(val item: LineItem) : WorkItem {
        override val id get() = item.id
        override val start get() = item.time
        override val end get() = item.time
        override val thoughts get() = if (item.kind == "notice") 0 else 1
    }
    data class Folded(val item: LineItem) : WorkItem {
        override val id get() = item.id
        override val start get() = item.time
        override val end get() = item.fold?.until ?: start
        override val tools get() = item.fold?.tools ?: 0
        override val thoughts get() = item.fold?.thoughts ?: 0
    }
    data class Narration(val item: LineItem) : WorkItem {
        override val id get() = "t-" + item.id
        override val start get() = item.time
        override val end get() = item.time
    }
}

data class ChatRow(val type: String, val item: LineItem? = null, val steps: List<WorkItem> = emptyList()) {
    val id get() = item?.id ?: "tools-" + steps.firstOrNull()?.id.orEmpty()
    internal val exchangeId: String get() {
        val first = item ?: when (val step = steps.firstOrNull()) {
            is WorkItem.Tool -> step.call.use
            is WorkItem.Thought -> step.item
            is WorkItem.Folded -> step.item
            is WorkItem.Narration -> step.item
            null -> null
        }
        return first?.exchangeId ?: id
    }
    val isUserInput get() = type == "user" ||
        (type == "image" && item?.item?.role == "user" && item.item.toolUseId == null)
    val start get() = item?.time ?: steps.firstNotNullOfOrNull { it.start }
    val end get() = item?.time ?: steps.asReversed().firstNotNullOfOrNull { it.end }
}

data class ChatTurn(
    val id: String,
    val users: List<ChatRow>, val process: List<ChatRow>, val answer: ChatRow?,
    val trailing: List<ChatRow>, val wakes: List<LineItem>,
    val afterWake: List<ChatRow>, val tail: List<ChatRow>, val ordered: List<ChatRow>,
    val start: Instant?, val end: Instant?,
) {
    val toolCount get() = process.sumOf { it.steps.sumOf(WorkItem::tools) }
    // Turn statistics intentionally include empty thoughts and notices inside tool groups.
    val thoughtCount get() = process.sumOf { row ->
        if (row.type == "thinking") 1 else row.steps.sumOf {
            if (it is WorkItem.Thought) 1 else it.thoughts
        }
    }
    val interimCount get() = process.count { it.type == "reply" }
}

sealed interface ChatLine {
    val id: String
    /** Stable composition identity; a turn's latest reply replaces its predecessor without changing wire identity. */
    val contentKey: String get() = id
    val isInput: Boolean get() = false
    fun holds(messageId: String?): Boolean = messageId != null && when (this) {
        is Row -> row.id == messageId
        is ApiError -> item.id == messageId
        else -> false
    }

    data class Row(val row: ChatRow, override val contentKey: String = row.id) : ChatLine {
        override val id get() = row.id
        override val isInput get() = row.type == "user"
    }
    data class UserImages(val images: List<LineItem>) : ChatLine {
        override val id get() = "img-" + images.first().id
    }
    data class Work(
        override val id: String, val steps: List<WorkItem>, val live: Boolean,
        val start: Instant?, val end: Instant?, val open: Boolean,
    ) : ChatLine {
        val tools get() = steps.sumOf(WorkItem::tools)
        val thoughts get() = steps.sumOf(WorkItem::thoughts)
        val knownFailedTools get() = steps.count { it is WorkItem.Tool && it.call.failed }
        val unresolvedTools get() = steps.count { it is WorkItem.Tool && it.call.running }
        val containsFold get() = steps.any { it is WorkItem.Folded }
        val summary get() = WorkSummary(steps)
        fun elapsedSeconds(now: Instant): Long? = start?.let {
            Duration.between(it, if (live) now else end ?: now).seconds.coerceAtLeast(0)
        }
        fun durationText(now: Instant): CoreText? = elapsedSeconds(now)?.let(::workDuration)
    }
    data class Step(val groupId: String, val step: WorkItem, val first: Boolean) : ChatLine {
        override val id get() = "$groupId/${step.id}"
        val separatorBefore get() = !first
    }
    data class End(val groupId: String, val count: Int) : ChatLine {
        override val id get() = "$groupId-end"
        val separatorBefore get() = true
    }
    data class Wakes(val turn: ChatTurn, val live: Boolean, val drawer: List<ChatLine>) : ChatLine {
        override val id get() = "wk-" + turn.id
    }
    /**
     * An answer or a notice that is a model API error, drawn as a card ([foldApiErrors]); [count] is how many times
     * the same error came in a row, the user's "continue" between them folded in. Keeps the first error's id.
     */
    data class ApiError(val item: LineItem, val info: ApiErrorInfo, val count: Int) : ChatLine {
        override val id get() = item.id
    }
    /** Two or more away recaps in a row, as one line ([foldRecaps]). */
    data class Recaps(val items: List<LineItem>) : ChatLine {
        override val id get() = "rc-" + items.first().id
    }
    /**
     * What an exchange's work looked at, between its work line and its answer ([ViewedImages], iOS `ChatLine.viewed`). Its id
     * stays as pictures come in and the answer changes, so the strip grows sideways in place.
     */
    data class Viewed(override val id: String, val images: List<ViewedImage>) : ChatLine
    /**
     * What an exchange's work sent to Lark ([botmuxReplies]), after its answer: a BotMux chat shows each reply as the
     * agent's message while it decodes (web `BotmuxReplies`). Only exchanges with such replies have one.
     */
    data class BotmuxReplies(override val id: String, val replies: List<BotmuxReply>) : ChatLine
    /** What the assistant's conversation adds to the transcript (docs/assistant/unified-entry.md, `tasks.AssistantLines`): the
     *  hub's feed items, quick results, day lines; [payload] is drawn by the chat's host. */
    data class Extra(override val id: String, val payload: Any) : ChatLine
    /**
     * The replies' model changed here ([ModelChanges], the web's `ModelChangeDivider`, #5055): the exchange after this
     * line was written by [to], the visible one before it by [from], as the transcript names them.
     */
    data class ModelChange(override val id: String, val from: String, val to: String) : ChatLine
    /** The agent continued in the other engine from a handoff or resumed a previous session. */
    data class EngineChanged(override val id: String, val change: EngineChange) : ChatLine
    data class Collaboration(val call: ToolCall, val role: String, val live: Boolean, val open: Boolean) : ChatLine {
        override val id: String get() = "collaboration-${call.use.id}"
    }
    /** A permission mode change recorded outside the transcript, merged at presentation time (#10297). */
    data class ModeChange(override val id: String, val change: persona.core.contracts.ModeChange) : ChatLine
    /**
     * The exchange ended with a user message and no assistant reply text (web `EmptyResponse`, #14014 / #16304 / #16368 /
     * #17298 / #17708): drawn after the turn's work with a muted notice and a Retry action when the session can send.
     */
    data class EmptyResponse(override val id: String, val user: LineItem) : ChatLine
}

data class WorkSummary(val full: List<CoreText>, val short: List<CoreText>) {
    constructor(steps: List<WorkItem>) : this(summary(steps, false), summary(steps, true))
}

private fun summary(steps: List<WorkItem>, short: Boolean): List<CoreText> {
    val calls = steps.sumOf { it.tools } + steps.count { it is WorkItem.Thought && it.item.item.wake == true }
    val thoughts = steps.sumOf { it.thoughts }
    val texts = steps.count { it is WorkItem.Narration }
    val notices = steps.count { it is WorkItem.Thought && it.item.kind == "notice" && it.item.item.wake != true }
    return buildList {
        if (calls > 0) add(CoreText.of(Key.WorkTools, calls))
        if (!short && thoughts > 0) add(CoreText.of(Key.WorkThoughts, thoughts))
        if (!short && texts > 0) add(CoreText.of(Key.WorkReplies, texts))
        if (isEmpty() && notices > 0) add(CoreText.of(Key.WorkNotices, notices))
    }
}

private fun workDuration(s: Long): CoreText = when {
    s < 60 -> CoreText.of(Key.DurationSeconds, s)
    s < 3600 -> if (s % 60 == 0L) CoreText.of(Key.DurationMinutes, s / 60) else CoreText.of(Key.DurationMinutesSeconds, s / 60, s % 60)
    else -> CoreText.of(Key.DurationHoursMinutes, s / 3600, s % 3600 / 60)
}

data class Frozen(val seq: Int, val part: Int, val liveTurnId: String? = null)
/**
 * Suppression guards for [ChatLine.EmptyResponse], derived purely from session metadata, transcript readiness, and
 * pending interaction state (web #16304, #16368, #17298, #17708).
 */
data class EmptyResponseGuards(
    /** Items may predate the transcript (cached page before verified read, initial load, or load error). */
    val stale: Boolean = false,
    /** Latest turn is paused waiting on the user (`needs_you`, `blocked`, or an open pending interaction on this session). */
    val needsYou: Boolean = false,
    /** Latest turn's runtime state is unknown (`status == "unknown"`, `AgentState.Unknown`, `ReasonHostUnknown`, or null session). */
    val statusUnknown: Boolean = false,
    /** Context compaction is currently running on this session (`session.compaction?.running == true`). */
    val compacting: Boolean = false,
    /** A reply item is currently streaming live text that may not yet be reflected in structural items. */
    val streaming: Boolean = false,
) {
    /** Whether the latest turn must suppress [ChatLine.EmptyResponse] and Retry affordances. */
    val suppressesLatest: Boolean get() = stale || needsYou || statusUnknown || compacting || streaming
}

data class LineOptions(
    val liveTurnId: String? = null, val openWork: Set<String> = emptySet(), val frozen: Frozen? = null,
    val pendingInteractionIds: List<String>? = null,
    /** The agent is at work (working or blocked on you): the last turn is the running one, see [chatLines]. */
    val live: Boolean = false,
    /**
     * The items may predate what the transcript holds (a cached page before its newest verified read, while loading, or
     * after a read error): no turn is marked empty until a verified read confirms it (web `stale`, #16304).
     */
    val stale: Boolean = false,
    /**
     * The latest turn is paused waiting for the user (`needs_you`, `blocked`, or pending interaction on this session):
     * suppresses [ChatLine.EmptyResponse] on the latest turn only while keeping `live = false` (web `needsYou`, #17298).
     */
    val needsYou: Boolean = false,
    /**
     * The session's live state is currently unknown (`status == "unknown"` or `ReasonHostUnknown`): suppresses
     * [ChatLine.EmptyResponse] on the latest turn only until a definite settled state lands (web `statusUnknown`, #17708).
     */
    val statusUnknown: Boolean = false,
    /**
     * Context compaction is currently running on this session (`session.compaction?.running == true`): suppresses
     * [ChatLine.EmptyResponse] on the latest turn only while compaction is in flight.
     */
    val compacting: Boolean = false,
    /**
     * A reply item is currently streaming live text: suppresses [ChatLine.EmptyResponse] on the latest turn only.
     */
    val streaming: Boolean = false,
    val collaborationRoles: Boolean = false,
) {
    fun withEmptyResponseGuards(guards: EmptyResponseGuards): LineOptions = copy(
        stale = guards.stale,
        needsYou = guards.needsYou,
        statusUnknown = guards.statusUnknown,
        compacting = guards.compacting,
        streaming = guards.streaming,
    )
}
data class ChatFooter(val interactionIds: List<String>) {
    val placement get() = "above_composer"
    val partOfTranscript get() = false
}
data class ChatSnapshot(
    val lines: List<ChatLine>, val turns: List<ChatTurn>, val tasks: TaskIndex, val footer: ChatFooter? = null,
    /** The turn drawn as running; a frozen window keeps it (`Frozen.liveTurnId`). */
    val liveTurnId: String? = null,
)
