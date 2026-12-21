package persona.core.domain.tasks

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessageSource
import persona.core.contracts.ProtocolCompatibility
import persona.core.contracts.canonicalMcpToolName
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.contracts.stripToolResultTimestampHeaders
import persona.core.domain.injectedOf
import persona.core.domain.isPersonaTool
import persona.core.domain.plainMarkdown
import persona.core.domain.lines.ApiErrorInfo
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.isTurnInterrupt

/**
 * Folding the main conversation's background rounds (#4314, docs/assistant/assistant.md "Background rounds"): a round
 * that another conversation, a scheduled task or a follow-up started is drawn as one line the user can open. Display
 * only: every line stays in the transcript, under that line. [open] holds the fold lines the user opened (the chat's
 * open-line set); [reveal] is an item a search or a link lands on, whose round is drawn open. [rounds]: background rounds
 * fold (the main conversation with the hub's switch on); without it only supervision rounds fold, on Glass
 * ([AssistantConversation.project]'s `inline`, iOS `SupervisionRecordLine`). A routed internal card review
 * ([InternalCardReview], web #22683) folds whatever [rounds] says.
 */
data class BackgroundFolding(
    val open: Set<String> = emptySet(),
    val reveal: String? = null,
    val rounds: Boolean = true,
    /**
     * Unified heterogeneous coalescing (#35466): consecutive folded rounds and server background folds merge into one
     * compact summary row with a total and category breakdown instead of one row per round. Defaults off so the
     * established per-round projection and its tests keep their exact output; the main/direction chat enables it.
     */
    val unified: Boolean = false,
    /** Live pending approval/decision/plan signals for settled-approval collapse under [unified]. */
    val active: ActivePendingSignals? = null,
    /** Leader (direction) focused view: untitled follow-ups stay visible there, matching the web classifier. */
    val leaderFocused: Boolean = false,
) {
    companion object {
        /** The source a folded supervision round stands under: drawn "Handled in the background" (iOS `SupervisionRecordLine`). */
        val supervision = MessageSource("supervision")

        /** The message sources whose rounds fold (the web's `supervisionRound`, widened by #4314). */
        val kinds = setOf("conversation", "followup", "patrol")

        /**
         * The source of a round's first input when that round folds, else null. A follow-up folds only as a scheduled
         * one: never a usage-limit continuation or a wake-up (they carry on the user's own exchange), and never one
         * without a title (nothing to say which task ran).
         */
        fun sourceOf(item: Item): MessageSource? {
            val source = persona.core.domain.sourceOf(item)?.takeIf { !it.ownerVisible && it.kind in kinds } ?: return null
            if (source.kind != "followup") return source
            val injected = persona.core.domain.injectedOf(item)
            if (injected?.kind == "limit_continue" || injected?.state in setOf("limit_continue", "wake")) return null
            return source.takeIf { !it.title.isNullOrBlank() }
        }

        /** The id of the line that stands for the round [roundId] (its first input's id). */
        fun lineId(roundId: String): String = "bg-$roundId"

        /** Whether conversation [sessionId] is the main conversation or one of the hub's leader (direction) conversations. */
        fun supervisesConversation(sessionId: String, main: String?, leaders: Set<String> = emptySet()): Boolean {
            if (sessionId.isBlank()) return false
            if (!main.isNullOrBlank() && sessionId == main) return true
            return sessionId in leaders
        }

        /**
         * Whether conversation [sessionId] folds its background rounds (#4314, #6595): the main conversation or one of
         * the hub's leader (direction) conversations, while the switch is on. A hub that omits the switch means on;
         * an ordinary side conversation never folds.
         */
        fun foldsConversation(sessionId: String, main: String?, on: Boolean, leaders: Set<String>): Boolean =
            on && supervisesConversation(sessionId, main, leaders)
    }
}

/**
 * Effective fold switch for the unified non-user background boundary (#36137), shared by the chat projection, the
 * `fold_background` request hint and the settings editor. The governed `core/message.background-activity` placement
 * leaf is the single governed view of the canonical `assistant.main_background_folded` boolean on current hubs:
 * `hidden` folds background activity (the default), `pinned` expands it. A hub that does not carry the leaf
 * (an older Hub, or a host the leaf is not bound to) falls back to the legacy boolean, whose own default is folded.
 */
object BackgroundActivityFold {
    const val PLACEMENT_ID = "core/message.background-activity"
    const val REGION_ID = "core/message.process-blocks"

    /**
     * @param visibility the leaf's effective visibility, or null when the Hub does not advertise it.
     * @param legacyFolded the legacy `assistant.main_background_folded` value (default true: folded).
     */
    fun folds(visibility: UIPlacementVisibility?, legacyFolded: Boolean = true): Boolean = when (visibility) {
        UIPlacementVisibility.Hidden -> true
        UIPlacementVisibility.Pinned -> false
        else -> legacyFolded
    }
}

/**
 * One folded background round, drawn as one muted line, `<source> · Reported from the background` (`· Working in the background…`
 * while [live]); while [open] its [lines] follow it unchanged.
 */
data class BackgroundRound(
    val id: String, val source: MessageSource, val live: Boolean, val open: Boolean, val lines: List<ChatLine>,
    val summary: BackgroundSummary? = null,
) {
    /** A quiet supervision round (Glass), drawn "Handled in the background" rather than with a source mention. */
    val supervision: Boolean get() = source.kind == BackgroundFolding.supervision.kind

    /** A routed internal card review ([InternalCardReview]), drawn "Reviewed background card (…)"; [MessageSource.title] is the card's source. */
    val cardReview: Boolean get() = source.kind == InternalCardReview.KIND
}

/** The row localizes review verdicts; other outcomes retain the wording recorded in the transcript. */
data class BackgroundSummary(val text: String, val verdict: ReviewStage? = null, val round: Int? = null)

internal fun backgroundSummary(items: List<Item>, results: Map<String, Item>, source: MessageSource): BackgroundSummary? {
    fun prose(raw: String?): String? = raw?.takeIf(String::isNotBlank)?.let {
        val text = plainMarkdown(ProtocolCompatibility.stripContextBlocks(it, " ", trimTrailingWhitespace = true))
        val points = text.codePointCount(0, text.length)
        (if (points > 96) text.substring(0, text.offsetByCodePoints(0, 95)).trimEnd() + "…" else text)
            .takeIf(String::isNotBlank)
    }
    var review: BackgroundSummary? = null
    for (use in items.asReversed()) {
        if (use.kind != "tool_use") continue
        val result = use.toolUseId?.let(results::get)
        if (result?.isError == true) continue
        val receipt = summaryReceipt(result)
        val args = use.toolInput as? JsonObject
        when (supervisionTool(use.toolName)) {
            "supervision_finish" -> {
                val text = prose(stringField(receipt, "summary")) ?: prose(stringField(args, "summary"))
                if (text != null) return BackgroundSummary(text)
            }
            "task_review" -> if (review == null && result != null) {
                val verdict = stringField(args, "verdict")?.let(::reviewVerdictStage)
                val title = prose(stringField(receipt, "task_title") ?: stringField(receipt, "title") ?: stringField(args, "task_title"))
                val round = ((receipt?.get("round") ?: args?.get("round")) as? JsonPrimitive)?.intOrNull?.takeIf { it > 0 }
                if (verdict != null && title != null) review = BackgroundSummary(title, verdict, round)
            }
        }
    }
    if (review != null) return review
    for (item in items.asReversed()) {
        val injected = injectedOf(item)?.takeUnless { it.state == "supervise" } ?: continue
        for (candidate in listOf(injected.line, injected.title)) {
            val summary = prose(candidate)?.takeUnless { it == source.title }
            if (summary != null) return BackgroundSummary(summary)
        }
    }
    return prose(backgroundReply(items)?.text)?.let { BackgroundSummary(it) }
}

private fun summaryReceipt(result: Item?): JsonObject? =
    result?.text?.let { runCatching { JsonCodec.parseToJsonElement(stripToolResultTimestampHeaders(it)) as? JsonObject }.getOrNull() }

/** Only Persona's visibility tools, not similarly named tools of another MCP server (web `supervisionTool`). */
fun supervisionTool(rawName: String?): String? {
    val name = rawName?.let(::canonicalMcpToolName)
    val bare = if (name != null && name.startsWith("mcp__") && isPersonaTool(name)) name.substringAfterLast("__") else name
    return bare?.takeIf { it in setOf("notify_user", "ask_user", "supervision_finish", "task_review") }
}

/** Bare Persona tool name for any first-party tool, so the unified classifier can see urgent_call / task_plan too. */
internal fun personaBareToolName(rawName: String?): String? {
    val name = rawName?.let(::canonicalMcpToolName) ?: return null
    return if (name.startsWith("mcp__") && isPersonaTool(name)) name.substringAfterLast("__") else name
}

/** Whether an `ask_user` call is still waiting for the owner (no result yet, or in the live pending sets). */
fun isActiveAskUserCall(
    use: Item,
    result: Item?,
    active: ActivePendingSignals?,
): Boolean {
    if (result == null) return true
    val id = use.toolUseId
    if (id != null && active?.activeToolUseIds?.contains(id) == true) return true
    val interactionId = result.text?.let { receiptInteractionId(it) }
    return interactionId != null && active?.activeInteractionIds?.contains(interactionId) == true
}

private fun receiptInteractionId(rawText: String): String? = runCatching {
    JsonCodec.parseToJsonElement(stripToolResultTimestampHeaders(rawText)) as? JsonObject
}.getOrNull()?.get("interaction_id")?.let { (it as? JsonPrimitive)?.contentOrNull }

/** Explicit P1 notify without the owner's own words is background news, not a ring (web `backgroundNewsNotice`). */
private fun backgroundNewsNotice(input: JsonObject?): Boolean =
    stringField(input, "push_level") == "P1" && stringField(input, "owner_quote").isNullOrBlank()

/**
 * Single-pass scan of a round for owner-visible signals vs a settled approval/plan. Returns `"owner"` when the round
 * must stay expanded (fail-visible), `"settled"` when an ask/plan resolved and may collapse as settled approval, or
 * null when the round carries neither signal. Ports web `roundSignal`.
 */
fun roundSignal(
    items: List<Item>,
    results: Map<String, Item>,
    active: ActivePendingSignals?,
): String? {
    var settled = false
    for (it in items) {
        // The unified path replaces supervisionVisible's whole-round promotion with this signal scan, so it must keep
        // the injected level="user" supervision fail-visible rule (#35946 follow-up; docs/android/android.md).
        if (it.supervisionUser == true || it.fold?.supervisionUser == true ||
            persona.core.domain.sourceOf(it)?.ownerVisible == true || isTurnInterrupt(it) ||
            it.modelRefusal != null || isTerminalBlockingError(it) ||
            injectedOf(it)?.let { injected -> injected.state == "supervise" && injected.level == "user" } == true
        ) return "owner"
        if (it.kind != "tool_use") continue
        val name = personaBareToolName(it.toolName) ?: continue
        val input = it.toolInput as? JsonObject
        val result = it.toolUseId?.let(results::get)
        if (name == "urgent_call") return "owner"
        if (name == "ask_user") {
            if (isActiveAskUserCall(it, result, active)) return "owner"
            if (result?.isError != true) settled = true
            continue
        }
        // An oversized/truncated task_review row is stored Complete=false. Its arguments cannot prove an internal
        // verdict, so fail closed BEFORE the generic error-result skip (server ownerFacingToolOutcome order).
        if (name == "task_review" && it.stored?.complete == false) return "owner"
        if (result?.isError == true) continue
        if (name == "task_plan") {
            if (result == null) return "owner"
            val receipt = summaryReceipt(result)
            val planId = stringField(receipt, "plan_id") ?: stringField(receipt, "id")
            if (planId != null && active?.activePlanIds?.contains(planId) == true) return "owner"
            settled = true
            continue
        }
        if (name == "notify_user") {
            if (backgroundNewsNotice(input)) continue
            return "owner"
        }
        if (name == "supervision_finish") {
            if (stringField(input, "visibility") == "user" || stringField(summaryReceipt(result ?: it), "visibility") == "user") return "owner"
        } else if (name == "task_review") {
            // Plan A (#36137), aligned with the server's taskReviewIsOwnerFacing: only a verdict that genuinely asks
            // the owner to decide or confirm stays visible. An autonomous accepted closeout (even with a prose
            // conclusion and no background marker) is background activity and folds. A still-unpaired call is a live
            // turn and fails visible (the server's generic unpaired-tool-call boundary).
            if (result == null || taskReviewOwnerFacing(it, result)) return "owner"
        } else if (name == "ask_escalate") {
            // A still-pending escalation fails visible; a settled internal custody-chain escalation is background
            // news. Mirrors the server's internalAskEscalateResult (strict receipt or legacy chain text).
            if (result == null || !internalAskEscalateResult(result)) return "owner"
        }
    }
    return if (settled) "settled" else null
}

/**
 * Whether a settled `task_review` call genuinely asks the owner to decide or confirm (server
 * `taskReviewIsOwnerFacing` under Plan A). An oversized row stored incomplete carries truncated arguments and is
 * fail-closed (server `ownerFacingToolOutcome`'s `Stored.Complete` guard); a missing/non-object argument block leaves
 * the verdict unknown and also fails closed. An error outcome is not a successful owner verdict (terminal errors are
 * guarded earlier).
 */
private fun taskReviewOwnerFacing(use: Item, result: Item?): Boolean {
    if (use.stored?.complete == false) return true
    if (result == null || result.isError == true) return false
    val args = decodeTaskReviewArgs(use.toolInput as? JsonObject) ?: return true
    return when (args.verdict) {
        "needs_user" -> true
        "accepted" -> args.userCheck
        "parked", "rework" -> taskReviewEscalatedToOwner(result)
        else -> false
    }
}

/** Decoded `task_review` arguments with Go's `json.Unmarshal` zero/type semantics. */
private data class TaskReviewArgs(val verdict: String, val userCheck: Boolean)

/**
 * Strictly decode the `task_review` arguments like Go unmarshalling into `struct { Verdict string; UserCheck bool }`
 * (#36137 review). A present-but-wrong-typed `verdict` (number/boolean/object/array) or `user_check` (string,
 * number, …) is a decode error and the caller fails closed to owner. A missing or JSON-null field takes the zero
 * value (`""` / `false`), so a plain accepted closeout still folds. Unknown sibling fields are ignored as Go ignores
 * them. Returns null when the object itself is absent or a field has the wrong type.
 */
private fun decodeTaskReviewArgs(args: JsonObject?): TaskReviewArgs? {
    if (args == null) return null
    val verdict = when (val value = args["verdict"]) {
        null, JsonNull -> ""
        else -> (value as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull ?: return null
    }
    val userCheck = when (val value = args["user_check"]) {
        null, JsonNull -> false
        // kotlinx 1.12 `booleanOrNull` also accepts quoted "true"/"false"; Go's json.Unmarshal rejects a string
        // for a bool field, so a quoted value must fail decoding (and the round stays owner-visible) (#36137 r2).
        else -> (value as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull ?: return null
    }
    return TaskReviewArgs(verdict, userCheck)
}

/**
 * Whether a `task_review` receipt shows the server converted a postponed/reworked review into an owner decision
 * (server `taskReviewEscalatedToOwner`): explicit owner-asked text, a `needs_user`/`owner_action` receipt, or the
 * legacy rework-ladder handoff string.
 */
fun taskReviewEscalatedToOwner(result: Item?): Boolean {
    if (result == null) return false
    val raw = stripToolResultTimestampHeaders(result.text.orEmpty()).trim()
    if (raw.isEmpty()) return false
    if (raw.contains("The owner was asked whether to postpone it") ||
        raw.contains("waits for the user") ||
        raw.contains("started on the next model candidate")
    ) return true
    if (!raw.startsWith("{")) return false
    val obj = runCatching { JsonCodec.parseToJsonElement(raw) as? JsonObject }.getOrNull() ?: return false
    val needsUser = (obj["needs_user"] as? JsonPrimitive)?.booleanOrNull == true
    val ownerAction = (obj["owner_action"] as? JsonPrimitive)?.booleanOrNull == true
    return needsUser || ownerAction || stringField(obj, "verdict") == "needs_user"
}

// Legacy pre-JSON escalateChainAskLocked / climbTaskAsks results the server still recognizes (#36137 parity).
private val legacyStandaloneChainEscalateRe =
    Regex("""^The card went one level up its custody chain, to [^\s.]+\.$""")
private val legacySpaceChainEscalateRe =
    Regex("""^[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.$""")

/**
 * Whether an `ask_escalate` result is an internal custody-chain escalation rather than an owner-facing ask
 * (server `internalAskEscalateResult`). The strict JSON receipt is exactly `{"background": true}` with an optional
 * string `message`; historical plain-text chain receipts match the two legacy patterns.
 */
fun internalAskEscalateResult(result: Item): Boolean {
    val raw = stripToolResultTimestampHeaders(result.text.orEmpty()).trim()
    if (raw.isEmpty()) return false
    if (raw.startsWith("{") || raw.startsWith("[")) {
        return parseInternalAskEscalateJSON(raw)
    }
    return legacyStandaloneChainEscalateRe.matches(raw) || legacySpaceChainEscalateRe.matches(raw)
}

/**
 * Strict whole-object `ask_escalate` receipt check aligned with the server `parseInternalAskEscalateJSON`
 * (fold_supervision.go): accepts exactly `{"background": true}` with an optional string `message`, and rejects
 * duplicate keys — including escape-encoded duplicates such as `"back\u0067round"` which decode to the same key —
 * non-object JSON, trailing tokens, a missing/non-true `background`, a non-string `message`, or any extra key.
 * kotlinx's JsonObject keeps the last value for duplicate keys, so the raw key stream is scanned here before decode.
 */
internal fun parseInternalAskEscalateJSON(body: String): Boolean {
    val scanner = StrictReceiptScanner(body)
    scanner.skipWhitespace()
    if (scanner.peek() != '{') return false
    scanner.advance() // consume '{'
    val seen = HashSet<String>()
    var backgroundOK = false
    scanner.skipWhitespace()
    if (scanner.peek() == '}') {
        scanner.advance()
        scanner.skipWhitespace()
        return scanner.atEnd() && backgroundOK
    }
    while (true) {
        scanner.skipWhitespace()
        val key = scanner.readJsonString() ?: return false
        if (!seen.add(key)) return false // duplicate (or escape-duplicate) key
        scanner.skipWhitespace()
        if (scanner.peek() != ':') return false
        scanner.advance()
        scanner.skipWhitespace()
        when (key) {
            "background" -> {
                if (!scanner.consumeLiteral("true")) return false
                backgroundOK = true
            }
            "message" -> if (scanner.readJsonString() == null) return false
            else -> return false // any unknown key fails closed
        }
        scanner.skipWhitespace()
        when (scanner.peek()) {
            ',' -> {
                scanner.advance()
                scanner.skipWhitespace()
                // A trailing comma before '}' is malformed.
                if (scanner.peek() == '}') return false
            }
            '}' -> {
                scanner.advance()
                scanner.skipWhitespace()
                return scanner.atEnd() && backgroundOK
            }
            else -> return false
        }
    }
}

/** Minimal escape-aware JSON token scanner for the closed `ask_escalate` receipt schema. */
private class StrictReceiptScanner(private val text: String) {
    private var pos = 0

    fun peek(): Char? = text.getOrNull(pos)
    fun atEnd(): Boolean = pos >= text.length
    fun advance() { pos++ }

    fun skipWhitespace() {
        while (pos < text.length && text[pos] in " \t\r\n") pos++
    }

    fun consumeLiteral(literal: String): Boolean {
        if (pos + literal.length > text.length || text.regionMatches(pos, literal, 0, literal.length)) {
            pos += literal.length
            return true
        }
        return false
    }

    /** Reads a JSON string at the current position (must start with `"`), decoding escapes; null on malformed input. */
    fun readJsonString(): String? {
        if (peek() != '"') return null
        pos++
        val out = StringBuilder()
        while (pos < text.length) {
            val c = text[pos++]
            when {
                c == '"' -> return out.toString()
                // Go's encoding/json rejects unescaped U+0000-U+001F control characters inside a string literal;
                // accepting a raw newline would let a malformed receipt smuggle background:true past fail-closed (#36137 r2).
                c < ' ' -> return null
                c != '\\' -> out.append(c)
                else -> {
                    if (pos >= text.length) return null
                    when (val escape = text[pos++]) {
                        '"' -> out.append('"')
                        '\\' -> out.append('\\')
                        '/' -> out.append('/')
                        'b' -> out.append('\b')
                        'f' -> out.append('\u000C')
                        'n' -> out.append('\n')
                        'r' -> out.append('\r')
                        't' -> out.append('\t')
                        'u' -> {
                            if (pos + 4 > text.length) return null
                            val code = text.substring(pos, pos + 4).toIntOrNull(16) ?: return null
                            pos += 4
                            if (Character.isHighSurrogate(code.toChar()) && pos + 6 <= text.length &&
                                text[pos] == '\\' && text[pos + 1] == 'u'
                            ) {
                                val low = text.substring(pos + 2, pos + 6).toIntOrNull(16) ?: return null
                                if (Character.isLowSurrogate(low.toChar())) {
                                    out.appendCodePoint(Character.toCodePoint(code.toChar(), low.toChar()))
                                    pos += 6
                                } else {
                                    out.append(code.toChar())
                                }
                            } else {
                                out.append(code.toChar())
                            }
                        }
                        else -> return null
                    }
                }
            }
        }
        return null
    }
}

// Canonical hub transcript markers the server's terminalInterruptOrAPIError gates on (#36137 parity).
private const val API_ERROR_NOTICE_PREFIX = "API 错误：" // i18n-ignore: hub transcript marker
private const val API_RETRYING_SUFFIX = "（正在重试）" // i18n-ignore: hub retry-in-progress marker

// Anchored start markers of the server's assistantwire.APIErrorMarkers / refusalMarkers (the structured
// ApiErrorInfo parser already covers the "API Error:" and canonical context-too-long shapes).
private val terminalCutoffPrefixes = listOf(
    "There's an issue with the selected model",
    "Failed to authenticate",
    "OAuth token has expired",
    "Invalid API key",
    "Not logged in ·",
    "Request too large",
    "Please run /login",
    "Login expired ·",
    "OAuth token revoked ·",
    "Login reached its time limit ·",
)

// assistantwire.UsageLimitText: Claude Code's subscription usage/quota line and the gateway/Antigravity quota lines.
private val usageLimitLineRe =
    Regex("""^You(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b""")
private val agyQuotaLineRe =
    Regex("""^(?:⚠\uFE0F?[ \t]*)?(?:RESOURCE_EXHAUSTED(?: \(code 429\))?:[ \t]*)?(?:Individual|Third-party) quota reached\b""")
private const val gatewayQuotaPrefix =
    "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at "

// assistantwire.unsupportedAccountModel: a model the account cannot use, emitted as the whole answer line.
private val unsupportedAccountModelRe =
    Regex("""^The '[^'\r\n]+' model is not supported when using [^\r\n]+$""")

// assistantwire.InlineMediaBudgetCanonicalLine: the bare (or API Error/API 错误-prefixed) inline-media budget line.
private val inlineMediaBudgetCanonicalLineRe = Regex(
    """(?i)^(?:(?:pre-invocation hook:[^\n]*:\s*)?(?:resolving message\[\d+\]\s+media:\s*)?mediaresolve:|request inline media budget exceeded\b)[^\n]*(?:inline media budget exceeded|request media exceeds limit)[^\n]*$""",
)

private fun usageLimitText(text: String): Boolean {
    val trimmed = text.trim()
    if (usageLimitLineRe.containsMatchIn(trimmed) || agyQuotaLineRe.containsMatchIn(trimmed)) return true
    // GatewayQuotaText strips a leading "API Error:" (and surrounding space) before matching its own prefix.
    val gateway = trimmed.removePrefix("API Error:").trim()
    return gateway.startsWith(gatewayQuotaPrefix)
}

private fun inlineMediaBudgetCanonicalLine(text: String): Boolean {
    val trimmed = text.trim()
    val body = when {
        trimmed.startsWith("API Error:") -> trimmed.removePrefix("API Error:").trim()
        trimmed.startsWith(API_ERROR_NOTICE_PREFIX) -> trimmed.removePrefix(API_ERROR_NOTICE_PREFIX).trim() // i18n-ignore
        else -> trimmed
    }
    return inlineMediaBudgetCanonicalLineRe.containsMatchIn(body)
}

/** Whether text is a terminal model failure / cutoff answer the server keeps as a hard fold boundary. */
private fun terminalCutoffText(text: String?): Boolean {
    val value = text?.trim().orEmpty()
    if (value.isEmpty()) return false
    // ApiErrorInfo.parse covers "API Error:" lines, the canonical "Prompt is too long" line and the sealed-compaction
    // marker (CutOff's sealed prefix + UnrecoverableTurnErrorCode branch).
    if (ApiErrorInfo.parse(value) != null) return true
    if (terminalCutoffPrefixes.any { value.startsWith(it) }) return true
    return usageLimitText(value) ||
        unsupportedAccountModelRe.containsMatchIn(value) ||
        inlineMediaBudgetCanonicalLine(value)
}

/**
 * A terminal blocking error that must stay visible (server `terminalInterruptOrAPIError`): a terminal (non-retrying)
 * hub API-error notice, or a failed / cut-off assistant answer. The plain interrupt notice is already caught by
 * [isTurnInterrupt]. A retry-in-progress notice and ordinary recoverable tool errors are not terminal.
 */
internal fun isTerminalBlockingError(it: Item): Boolean {
    if (it.kind == "notice" && !it.text.isNullOrEmpty() && it.task == null && it.wake != true) {
        val text = it.text!!.trimEnd(' ', '\t', '\r', '\n')
        // The hub's Chinese retry notice carries the retrying suffix and must not split the run.
        if (text.startsWith(API_ERROR_NOTICE_PREFIX)) return !text.endsWith(API_RETRYING_SUFFIX)
        return terminalCutoffText(text)
    }
    if (it.role == "assistant" && it.kind == "text" && it.narration != true) {
        if (it.isError == true) return true
        return terminalCutoffText(it.text)
    }
    return false
}

/**
 * The unified category a folded background round belongs to (#35466), or null when fail-visible rules keep it open.
 * [source] is the round's provenance source; [active] carries live pending cards. A round whose only owner signal is
 * a now-settled ask/plan is classified [BackgroundFoldCategories.SETTLED_APPROVAL].
 */
fun unifiedRoundCategory(
    ordered: List<Item>,
    results: Map<String, Item>,
    source: MessageSource?,
    active: ActivePendingSignals?,
    leaderFocused: Boolean = false,
): String? {
    if (ordered.isEmpty()) return null
    // Interruptions and refusals are terminal and always stay expanded (roundSignal marks them owner).
    val signal = roundSignal(ordered, results, active)
    if (signal == "owner") return null
    val firstInput = ordered.firstOrNull { it.role == "user" && it.kind == "text" }
    val injected = firstInput?.let(::injectedOf)
    val sourceKind = source?.kind
    var category: String? = when {
        sourceKind == BackgroundFolding.supervision.kind ||
            (source == null && injected?.state == "supervise") -> BackgroundFoldCategories.SUPERVISION
        sourceKind == "conversation" -> BackgroundFoldCategories.CONVERSATION
        sourceKind == "patrol" || sourceKind == "followup" -> {
            // Usage-limit continuations and wakes carry on the owner's exchange and never fold; untitled follow-ups
            // stay visible in the leader focused view (web backgroundFoldCategory).
            if (injected?.kind == "limit_continue" || injected?.state in setOf("limit_continue", "limit_fallback", "wake")) null
            else if (leaderFocused && sourceKind == "followup" && source.title.isNullOrBlank()) null
            else BackgroundFoldCategories.PATROL
        }
        sourceKind == "scheduled_task" || sourceKind == "routine" || sourceKind == "schedule" ->
            BackgroundFoldCategories.SCHEDULED_TASK
        injected?.kind == "extension_event" ->
            if (injected.state == "info") BackgroundFoldCategories.EXTENSION else null
        injected?.kind == "task_notice" ->
            if (injected.state == "done") BackgroundFoldCategories.NOTICE else null
        sourceKind == "notice" -> BackgroundFoldCategories.NOTICE
        sourceKind == InternalCardReview.KIND -> BackgroundFoldCategories.INTERNAL_REVIEW
        else -> null
    }
    if (category == null) return null
    return if (signal == "settled") BackgroundFoldCategories.SETTLED_APPROVAL else category
}


/**
 * Whether a round must stay shown (web `supervisionVisible`, #1988): it told or asked the user something (a successful
 * `ask_user` / `notify_user`, or an `ask_user` still waiting while the round runs), ended in a task review verdict card
 * (`accepted` / `needs_user`), finished its supervision with user visibility, the hub's fold says so, or the round's
 * injected supervision is marked `level="user"`. A finished round with a final reply also stays shown unless it
 * successfully finished silent. Arguments alone never prove success. [results] maps a tool call's id to its result.
 */
fun supervisionVisible(ordered: List<Item>, results: Map<String, Item>, live: Boolean): Boolean {
    if (ordered.any {
            it.supervisionUser == true || it.fold?.supervisionUser == true || persona.core.domain.sourceOf(it)?.ownerVisible == true ||
                isTurnInterrupt(it) || isTerminalBlockingError(it) ||
                injectedOf(it)?.let { injected -> injected.state == "supervise" && injected.level == "user" } == true
        }) return true
    var silent = false
    for (use in ordered) {
        if (use.kind != "tool_use") continue
        val name = supervisionTool(use.toolName) ?: continue
        val result = use.toolUseId?.let(results::get)
        // The incomplete-stored guard precedes both the missing-result and error skips, matching the server
        // ownerFacingToolOutcome ordering (an oversized truncated task_review fails closed regardless of outcome).
        if (name == "task_review" && use.stored?.complete == false) return true
        if (result == null) {
            // ask_user waits for a person before it has a result; never bury its pending answer card.
            if (name == "ask_user" && live) return true
            continue
        }
        if (result.isError == true) continue
        when (name) {
            // Plan A (#36137): an autonomous accepted closeout without owner confirmation is background, matching
            // roundSignal/taskReviewOwnerFacing and the server boundary.
            "task_review" -> if (taskReviewOwnerFacing(use, result)) return true
            "supervision_finish" -> {
                // A failed or malformed receipt does not decide visibility.
                val receipt = summaryReceipt(result)
                when (stringField(receipt, "visibility")) {
                    "user" -> return true
                    "silent" -> silent = true
                }
            }
            else -> return true
        }
    }
    return !live && !silent && backgroundReply(ordered) != null
}

private fun backgroundReply(ordered: List<Item>): Item? {
    val last = ordered.lastOrNull {
        isAnswerText(it) || it.kind == "tool_use" || it.kind == "thinking" || it.kind == "fold" ||
            it.wake == true || it.modelRefusal != null || isTurnInterrupt(it)
    } ?: return null
    return last.takeIf { isAnswerText(it) && it.narration != true && it.codexHeartbeatQuiet != true }
}

private fun isAnswerText(item: Item): Boolean =
    item.role == "assistant" && item.kind == "text" && !item.text.isNullOrBlank()

private fun stringField(obj: JsonObject?, key: String): String? =
    (obj?.get(key) as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

/** A group of Needs you rows under the conversation that supervises them ([conversation]: its session id). */
data class NeedsYouGroup(val conversation: String, val entries: List<NeedsYouEntry>)

/**
 * Needs you grouped by supervising conversation (#4314): while folding is on and the task rows come from more than one
 * conversation (a to-do's `origin`), one group per conversation, [conversation]'s own first and the others in the order
 * their first row comes. A row that is not a task, and a task without an origin, is [conversation]'s. Rows keep their
 * order within a group, and the rows are the same ones: the count does not change. Otherwise one group, as before.
 */
fun needsYouGroups(needsYou: List<NeedsYouEntry>, conversation: String, folded: Boolean): List<NeedsYouGroup> {
    fun owner(entry: NeedsYouEntry): String =
        (entry as? NeedsYouEntry.Task)?.todo?.origin?.takeIf(String::isNotBlank) ?: conversation
    val origins = needsYou.filterIsInstance<NeedsYouEntry.Task>().map(::owner).distinct()
    if (!folded || origins.size < 2) return listOf(NeedsYouGroup(conversation, needsYou))
    val byOwner = needsYou.groupBy(::owner)
    val order = listOf(conversation) + byOwner.keys.filter { it != conversation }
    return order.map { NeedsYouGroup(it, byOwner[it].orEmpty()) }
}
