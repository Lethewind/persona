package persona.core.domain.tasks

import java.time.Instant
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.parseTime

// A decision the owner can answer on its row (#3804, docs/assistant/todos.md "Decisions the owner can answer"; the web's
// DecisionRow and lib/todos.ts `askOptions`): its options with the recommended one first, the fixed answers that say
// "I can't answer this as asked", and what happens when nobody answers.

const val ASK_DELIVERY_BLOCKED = "blocked"
const val CODE_ANSWER_RECORDED = "answer_recorded"
const val CODE_EXECUTION_PERMISSION_CHANGED = "execution_permission_changed"
const val CODE_PERMISSION_PREVIEW_CHANGED = "permission_preview_changed"

/** True when [error] is HTTP 409 `execution_permission_changed`: never treat as already handled elsewhere. */
fun isExecutionPermissionChanged(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    return coded.status == 409 && coded.code == CODE_EXECUTION_PERMISSION_CHANGED
}

/** True when [error] is HTTP 409 `permission_preview_changed`: never silently auto-start; re-preview first. */
fun isPermissionPreviewChanged(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    return coded.status == 409 && coded.code == CODE_PERMISSION_PREVIEW_CHANGED
}

/**
 * The recorded answer of a blocked round (`delivery == "blocked"`, #25490), kept verbatim without stripping Markdown.
 * Null for any non-blocked round or blank chosen text.
 */
val TodoAsk.blockedChoice: String?
    get() = if (delivery == ASK_DELIVERY_BLOCKED) chosen?.takeIf(String::isNotBlank) else null

/** True when this ask represents a blocked round whose recorded answer failed delivery before anything was typed. */
val TodoAsk.isBlockedDelivery: Boolean
    get() = delivery == ASK_DELIVERY_BLOCKED && !chosen.isNullOrBlank()

/** The recorded answer of a blocked view ask (`OwnerAsk`, #25490), kept verbatim. */
val OwnerAsk.blockedChoice: String?
    get() = if (delivery == ASK_DELIVERY_BLOCKED) chosen?.takeIf(String::isNotBlank) else null

/** True when this view ask represents a blocked round (`delivery == "blocked"`). */
val OwnerAsk.isBlockedDelivery: Boolean
    get() = delivery == ASK_DELIVERY_BLOCKED && !chosen.isNullOrBlank()

/** Resolves a blocked round's recorded answer verbatim from either `todo.ask` or `todo.view.asks` (#25571). */
fun Todo.blockedDecisionChoice(): String? =
    ask?.blockedChoice ?: view?.asks?.firstOrNull { it.isBlockedDelivery }?.blockedChoice

/** Resolves the `OwnerAsk` for a blocked round in `todo.view.asks`, when present. */
fun Todo.blockedViewAsk(): OwnerAsk? =
    view?.asks?.firstOrNull { it.isBlockedDelivery }

/** True when this to-do currently carries a blocked round on either `todo.ask` or `todo.view.asks`. */
val Todo.isBlockedDecision: Boolean
    get() = blockedDecisionChoice() != null

/**
 * Resolves the ask ID (`todo:decision@<asked_at>` or view ask ID) to submit `outcome: "decline"` or resend `chosen`
 * on the asks route (`POST /api/v1/todos/{id}/asks/{ask}/answer`, #25534).
 */
fun Todo.blockedDecisionAskId(): String? {
    val topAsk = ask?.takeIf { it.isBlockedDelivery }
    if (topAsk != null) {
        val matchingView = view?.asks?.firstOrNull {
            it.isBlockedDelivery &&
                it.round?.trim() == topAsk.askedAt.trim() &&
                !it.id.orEmpty().trim().startsWith("step:")
        }
        matchingView?.id?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
        val round = topAsk.askedAt.trim().takeIf(String::isNotEmpty) ?: return null
        return "todo:decision@$round"
    }
    val viewAsk = blockedViewAsk() ?: return null
    viewAsk.id?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
    val round = viewAsk.round?.trim()?.takeIf(String::isNotEmpty) ?: return null
    return "todo:decision@$round"
}

/** Resolves the round timestamp (`asked_at`) for a blocked round across both `todo.ask` and `todo.view.asks`. */
fun Todo.blockedDecisionRound(): String? =
    ask?.takeIf { it.isBlockedDelivery }?.askedAt?.trim()?.takeIf(String::isNotEmpty)
        ?: blockedViewAsk()?.round?.trim()?.takeIf(String::isNotEmpty)
        ?: ask?.askedAt?.trim()?.takeIf(String::isNotEmpty)

/** Resolves the terminal target for a blocked round: explicit `resume_terminal`, else the blocked view ask's run. */
fun Todo.blockedDecisionTerminal(): SessionKey? {
    ask?.resumeTerminal?.let { term ->
        if (term.machineId.raw.isNotBlank() && term.sessionId.raw.isNotBlank()) {
            return SessionKey(term.machineId.raw, term.sessionId.raw)
        }
    }
    blockedViewAsk()?.run?.let { run ->
        if (run.machineId.raw.isNotBlank() && run.sessionId.raw.isNotBlank()) {
            return SessionKey(run.machineId.raw, run.sessionId.raw)
        }
    }
    return null
}

/** True when [error] is HTTP 409 `answer_recorded` (`delivered: "none"`, #25534): must surface hub's message. */
fun isAnswerRecordedConflict(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    return coded.status == 409 && coded.code == CODE_ANSWER_RECORDED
}

/** True when [error] is a 409 meaning the round was already answered elsewhere (never `answer_recorded` or `recorded: true`). */
fun isStaleAskConflict(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    if (coded.status != 409 || coded.recorded) return false
    return coded.code == "ask_stale" || coded.code.isNullOrBlank() || coded.code == "conflict"
}

/** True when [error] is a refusal where the hub kept the recorded answer (`recorded: true`, `delivered: "none"`, #25289). */
fun isRecordedDeliveryRefusal(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    return coded.recorded && coded.delivered == "none"
}

/** Readable refusal reason from a `recorded: true` refusal when no terminal dialog title is provided. */
fun recordedDeliveryRefusalReason(error: Throwable): String? {
    val coded = hubCodedFailure(error) ?: return null
    if (!coded.recorded || coded.delivered != "none") return null
    val dialog = coded.dialog?.trim()?.takeIf(String::isNotEmpty)
    if (dialog != null) return null
    val msg = error.message?.trim()?.takeIf { it.isNotEmpty() && !it.startsWith("HTTP ") }
    return msg ?: coded.code?.trim()?.takeIf(String::isNotEmpty)
}

/** True when an older manager lacks `POST /api/v1/todos/{id}/asks/{ask}/answer` (405, or 404 without route codes). */
fun isAskRouteMissing(error: Throwable): Boolean {
    val coded = hubCodedFailure(error) ?: return false
    if (coded.status == 405) return true
    if (coded.status == 404) {
        return coded.code != "todo_not_found" && coded.code != "ask_not_found"
    }
    return false
}

/**
 * The options of a decision that can be answered on its row: a decision with at least two of them, each with a label.
 * None for any other ask, and for one from a hub that predates them: those keep their one button.
 */
val TodoAsk.decisionOptions: List<TodoDecisionOption>
    get() {
        if (outcome != "decide") return emptyList()
        val labelled = options.orEmpty().filter { it.label.isNotBlank() }
        return if (labelled.size >= 2) labelled else emptyList()
    }

/** The fixed answers of a decision, in the order every client lists them. */
enum class AskResponse(val code: String) {
    DecideYourself("decide_yourself"), NotWhatIAsked("not_what_i_asked"), ExplainFirst("explain_first")
}

/** The fixed answers this hub takes for the ask; none from a hub that does not know them. */
val TodoAsk.fixedResponses: List<AskResponse>
    get() = AskResponse.entries.filter { responses?.contains(it.code) == true }

/**
 * A step that cannot be undone, or that other people will see, takes two presses: the first arms the option
 * ("Confirm: <option>"), the second answers.
 */
val TodoAsk.confirmsOptions: Boolean get() = whyOwner == "irreversible" || whyOwner == "visible_to_others"

/** What happens when nobody answers a decision. */
sealed interface AskDefault {
    /** The recommendation is taken at [at]. */
    data class TakenAt(val at: Instant) : AskDefault

    /** It is never taken by default: it waits for the owner. */
    data object Never : AskDefault
}

/** The recommendation is taken at the deadline, or never; null when the hub said neither (or gave no readable deadline). */
val TodoAsk.fallback: AskDefault?
    get() = when (default) {
        "never" -> AskDefault.Never
        "taken" -> parseTime(deadline)?.let(AskDefault::TakenAt)
        else -> null
    }

/** What is to be decided: the decision's own sentence, else its verdict line (an older hub's ask). */
val TodoAsk.asked: String get() = question?.takeIf(String::isNotBlank) ?: verdict
