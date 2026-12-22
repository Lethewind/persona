package persona.core.contracts.api

import persona.core.contracts.CodexTakeoverInfo
import persona.core.contracts.CoreText
import persona.core.contracts.ModelPrice
import persona.core.contracts.QueueEdit
import persona.core.contracts.Session
import persona.core.contracts.SessionInfo
import persona.core.contracts.SessionKey

sealed interface ChatAction {
    data object Interrupt : ChatAction
    data class Rename(val title: String) : ChatAction
    data class Mute(val muted: Boolean) : ChatAction
    /** [ultracode]: Claude Code's ultracode switch, sent on its own (docs/protocol/protocol.md "Claude Code ultracode"). */
    data class Modes(val permissionMode: String? = null, val effort: String? = null, val ultracode: Boolean? = null,
        /** Take the after-resume ultracode notice away (`ultracode_dismiss_lost`, #582). */
        val dismissUltracodeLost: Boolean? = null,
        /** The model Claude Code in a terminal switches to (`/model <id>`, typed by the node), switched before the rest. */
        val model: String? = null,
        /**
         * Another launcher of the session's engine: a switch the user's next message carries out (feature
         * `launcher_switch`); the session's own launcher drops one that waits. [from] is the launcher the app saw it on.
         */
        val launcher: String? = null,
        val from: String? = null,
        /** Native speed tier sent in its own standalone `POST …/modes` request (`session.speed`, #14495). */
        val serviceTier: String? = null) : ChatAction
    data object Close : ChatAction
    /** Join a Codex app-server thread live (POST …/attach); only for a session whose capabilities offer it. */
    data object Attach : ChatAction
    /** "Delete conversation" (DELETE /sessions/{mid}/{sid}): out of every app's list, the transcript stays; only for `Session.canDelete`. */
    data object Delete : ChatAction
}

sealed interface ChatActionResult {
    data object Done : ChatActionResult
    /** A `POST …/modes` response that reported how the change was applied (`"now"`, `"restart"`, `"resume"`). */
    data class ModesDone(val applied: String) : ChatActionResult
    data object Unknown : ChatActionResult
    data class Failed(val reason: CoreText, val cause: Throwable? = null) : ChatActionResult

    companion object {
        const val APPLIED_NOW = "now"
        const val APPLIED_RESTART = "restart"
        const val APPLIED_RESUME = "resume"
    }
}

val ChatActionResult.isDone: Boolean
    get() = this is ChatActionResult.Done || this is ChatActionResult.ModesDone

val ChatActionResult.modesApplied: String?
    get() = (this as? ChatActionResult.ModesDone)?.applied

/** Scope one instance to the paired hub. Unknown operations must be verified before another of the same kind. */
interface ChatActions {
    suspend fun privateOutbox(session: Session, command: OutboxCommand): OutboxView =
        throw UnsupportedOperationException()

    suspend fun isMuted(session: Session): Boolean
    suspend fun execute(session: Session, action: ChatAction): ChatActionResult
    suspend fun verify(session: Session, action: ChatAction): ChatActionResult

    /** Answer the failed start's terminal question (feature `start_continue`), returning the session the hub kept. */
    suspend fun continueStart(session: Session, choice: String): Session =
        throw UnsupportedOperationException("Session start answers unavailable")

    /**
     * Pull everything queued while the agent works back out and re-queue the indexes in [keep], in order
     * (POST …/queue, the node's session.queue.edit); returns what was queued before the edit and, in a Persona conversation,
     * the photos each message carried ([QueueEdit.images]). Not idempotent and not deduplicated by the hub: a failure is
     * reported, never retried.
     */
    suspend fun editQueue(session: Session, keep: List<Int>): QueueEdit =
        throw UnsupportedOperationException("Queued message management unavailable")

    /**
     * "Send now" (`docs/protocol/protocol.md`, POST …/queue/send-now): the agent takes everything queued at once instead of at its next step,
     * through Claude Code's own send-now, which the node presses (a command it runs goes on in the background, a reply it
     * writes starts again with the messages). Only for `Session.steersQueue`. Refusals are 409 with a `code`
     * (nothing_queued, send_now_unsupported, send_now_unrecognized, send_now_in_doubt, node_outdated) and the hub's words
     * for it in the reader's language. Not idempotent: a failure is reported, never retried.
     */
    suspend fun sendQueuedNow(session: Session): Unit = throw UnsupportedOperationException("Send now unavailable")

    /** Retry a kept assistant message that gave up (POST …/assistant/conversations/{id}/undelivered/{msg}/retry). */
    suspend fun retryUndelivered(session: Session, messageId: String): Unit =
        throw UnsupportedOperationException("Kept message retry unavailable")

    /** Never send a kept assistant message again (DELETE …/assistant/conversations/{id}/undelivered/{msg}). */
    suspend fun deleteUndelivered(session: Session, messageId: String): Unit =
        throw UnsupportedOperationException("Kept message deletion unavailable")

    /**
     * Stop running background tasks or monitors holding back a kept assistant message and send it immediately
     * (POST …/assistant/conversations/{id}/undelivered/{msg}/stop-background-and-send).
     */
    suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String): Unit =
        throw UnsupportedOperationException("Stop background tasks and send unavailable")

    /**
     * "Branch to new chat" (#2137, POST …/fork): the node copies the conversation up to the end of [atItemId]'s turn (a reply's
     * transcript item, `<uuid>#<n>`) into a new session on the same machine; returns its session id. Only for
     * `Session.canFork`. Not idempotent: a failure is reported, never retried.
     */
    suspend fun fork(session: Session, atItemId: String): String = throw UnsupportedOperationException("Fork unavailable")

    /**
     * "Rewind to here" (#2436, #18238, POST …/rewind): truncates conversation context (or code+conversation when allowed)
     * to before [target]. Up to a minute and a half (the node walks the TUI). Not idempotent: a failure is reported, never retried.
     */
    suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult =
        throw UnsupportedOperationException("Rewind unavailable")

    /**
     * Send the replacement message for an in-place edit (`POST /api/v1/sessions/{mid}/{sid}/messages`, #18238) after
     * [rewind] has succeeded. Carries `client_msg_id` / `X-Persona-Op-Id` for idempotency and optional [editGroupId],
     * [reuseImagesFromItemId], and [clearDraft]. Retrying on failure calls only this method, never [rewind].
     */
    suspend fun sendEditedMessage(
        session: Session,
        text: String,
        clientMessageId: String,
        editGroupId: String? = null,
        reuseImagesFromItemId: String? = null,
        clearDraft: String? = null,
    ): Unit = throw UnsupportedOperationException("In-place edit send unavailable")

    /** What the node reads from the session's transcript (GET …/info). */
    suspend fun info(session: Session): SessionInfo = throw UnsupportedOperationException("Session info unavailable")

    /**
     * The session's complete row (`GET /api/v1/sessions?summary=0&machine_id=…&session_id=…`, docs/protocol/protocol.md
     * "Bounded Agents lists"): what a list's summary row leaves out, such as `pending_switch`. Callers ask only on a hub
     * that lists `sessions_lookup` (an older one ignores the keys and answers a page of other sessions); null when the
     * hub has no such row.
     */
    suspend fun completeRow(session: Session): Session? = null

    /**
     * Complete row lookup optionally opting into archived Agent rows (`include_archived=1`) with an older-hub `/info`
     * fallback when the hub omits archived rows from `/api/v1/sessions`.
     */
    suspend fun completeRow(session: Session, includeArchived: Boolean): Session? = completeRow(session)

    /** Every depth folded under this parent; callers gate on sessions_hierarchy. */
    suspend fun childRows(session: Session): List<Session> = emptyList()

    /** A complete baseline or delta for the same parent filter, including its committed checkpoint and removals. */
    suspend fun childPage(session: Session, since: String? = null): SessionListPage =
        SessionListPage(sessions = childRows(session))

    /**
     * The session's cards and how each ended (GET /api/v1/interactions/history, iOS `DelegatedHistoryModel`), for Session
     * info's questions the assistant answered. A hub that keeps the history from this device (403) or has none (404) gives none.
     */
    suspend fun interactionHistory(session: Session): List<persona.core.contracts.InteractionRecord> = emptyList()

    /**
     * Standing authorizations on the hub/manager owning [session] (`GET /api/v1/assistant/standing-authorizations`),
     * used by Session Info to inspect scoped Agent communication grants.
     * Returns null when the route is unavailable (404/405/501) or the device lacks full access (403).
     */
    suspend fun standingAuthorizations(session: Session): persona.core.contracts.StandingAuthorizationList? = null

    /**
     * Revokes one standing authorization (`DELETE /api/v1/assistant/standing-authorizations/{id}`) on the hub/manager
     * owning [session].
     */
    suspend fun revokeStandingAuthorization(session: Session, id: String): Unit =
        throw UnsupportedOperationException("Standing authorizations unavailable")

    /**
     * "Back to the configured model" after a refusal fallback (#2528, POST …/restore-model, no body): the node closes a
     * Persona conversation's idle headless process so its next start uses the configured model. Sends no message; the
     * session's next push carries `model_restore`. Refusals are 409 with a `code` (restore_busy, restore_unsupported,
     * restore_nothing, restore_unknown, restore_gone, node_outdated). Not retried.
     */
    suspend fun restoreModel(session: Session): Unit = throw UnsupportedOperationException("Restore model unavailable")

    /**
     * Reference prices for model ids (`POST /api/v1/launchers/catalog`, at most 100 ids). A model the catalog answers
     * without a price is present and null; a model it leaves out is absent. Throws when the hub cannot be asked.
     */
    suspend fun catalogPrices(ids: List<String>): Map<String, ModelPrice?> =
        throw UnsupportedOperationException("Catalog unavailable")

    /** Inspect whether a read-only Codex CLI session can be resumed or continued (`GET /api/v1/machines/{mid}/codex/{sid}/takeover`). */
    suspend fun codexTakeoverInfo(session: Session): CodexTakeoverInfo =
        throw UnsupportedOperationException("Codex takeover unavailable")

    /** Explicitly take over a read-only Codex CLI session (`POST /api/v1/machines/{mid}/codex/{sid}/takeover`). */
    suspend fun codexTakeover(session: Session, token: String, confirmStop: Boolean): Session =
        throw UnsupportedOperationException("Codex takeover unavailable")

    /** Start an independent Codex continuation session carrying the source transcript extract and linked to-do under [operationId]. */
    suspend fun startCodexContinuation(session: Session, info: CodexTakeoverInfo, operationId: String): AgentStartResult =
        throw UnsupportedOperationException("Codex continuation unavailable")

    /** Reconcile an unconfirmed Codex continuation start (`GET /api/v1/ops/{operationId}`). */
    suspend fun codexContinuationOperation(session: Session, operationId: String): AgentStartResult =
        throw UnsupportedOperationException("Codex continuation receipt unavailable")

    /**
     * Load the conversation's per-question read marks (`GET /api/v1/sessions/{mid}/{sid}/question-reads`,
     * docs/protocol/protocol.md "Question reads", #18592). Older hubs without the route (HTTP 404/405) return
     * [QuestionReadsResult.Unsupported]; transient network or server errors throw.
     */
    suspend fun questionReads(session: SessionKey): QuestionReadsResult<QuestionReadsSnapshot> =
        QuestionReadsResult.Unsupported

    /**
     * Record completed answers as read (`POST /api/v1/sessions/{mid}/{sid}/question-reads`, at most
     * [QUESTION_READS_MAX_BATCH] ids per request). Older hubs without the route (HTTP 404/405) return
     * [QuestionReadsResult.Unsupported]; transient network or server errors throw.
     */
    suspend fun markQuestionsRead(session: SessionKey, ids: List<String>): QuestionReadsResult<Unit> =
        QuestionReadsResult.Unsupported
}

/** Server limits for `POST /api/v1/sessions/{mid}/{sid}/question-reads`. */
const val QUESTION_READS_MAX_BATCH = 200
const val QUESTION_READS_MAX_ID_BYTES = 256

/** Per-question read marks loaded from the hub for a conversation. */
@kotlinx.serialization.Serializable
data class QuestionReadsSnapshot(
    val since: String? = null,
    val ids: List<String> = emptyList(),
)

/** Outcome of a hub `question-reads` call: either a value or HTTP 404/405 (older hub / unsupported route). */
sealed interface QuestionReadsResult<out T> {
    data class Ok<T>(val value: T) : QuestionReadsResult<T>
    data object Unsupported : QuestionReadsResult<Nothing>
}

/** What "Rewind to here" restores: the conversation alone, or the files changed after the message too. */
enum class RewindRestore(val wire: String) { Conversation("conversation"), CodeAndConversation("code_and_conversation") }

/** Whether a rewind was triggered directly ("rewind") or as phase 1 of an in-place edit ("edit", #18238). */
enum class RewindReason(val wire: String) { Rewind("rewind"), Edit("edit") }

/**
 * One of your messages to rewind before (docs/protocol/protocol.md "Rewinding to a message"): its text, occurrence from the
 * end (1 = the last), how many user messages came after it, and optional exact [targetItemId], optimistic-lock
 * [expectedHistory], and [reason] (#18238).
 */
data class RewindTarget(
    val prompt: String,
    val occurrence: Int,
    val promptsAfter: Int,
    val targetItemId: String? = null,
    val expectedHistory: String? = null,
    val reason: RewindReason = RewindReason.Rewind,
)

/** A rewind that went through: whether files went back ([codeRestored]), input box state, and optional saved branch metadata (#18238). */
@kotlinx.serialization.Serializable
data class RewindResult(
    val prompt: String = "",
    val restore: String = "",
    @kotlinx.serialization.SerialName("code_restored") val codeRestored: Boolean = false,
    @kotlinx.serialization.SerialName("input_cleared") val inputCleared: Boolean = false,
    @kotlinx.serialization.SerialName("branch_id") val branchId: String? = null,
    @kotlinx.serialization.SerialName("branch_group_id") val branchGroupId: String? = null,
    val history: String? = null,
)

/**
 * A rewind the hub or node turned down: [reason] says which way, [hubMessage] is the node's own words for a refusal
 * (dialog_open, rewind_mismatch…, already in the user's language), and [code] is the wire error code when provided.
 * Network failures are thrown as they are.
 */
class RewindFailure(
    val reason: Reason,
    val hubMessage: String? = null,
    cause: Throwable? = null,
    val code: String? = null,
) : Exception(hubMessage ?: reason.name, cause) {
    enum class Reason {
        /** The hub has no rewind route yet (404 / 405). */
        HubUnsupported,
        /** Only a full device may rewind (403). */
        NeedsFullDevice,
        /** The node refused (409 and its code), or the hub said no otherwise. */
        Refused,
    }
}
