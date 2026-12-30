package persona.feature.chat

import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.DirectionClearAnswer
import persona.core.contracts.api.DirectionClearPhase
import persona.core.contracts.api.DirectionClearReceipt
import persona.core.contracts.api.DirectionClearRefusal
import persona.core.contracts.api.DirectionClearRefusalCode
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.parseTime
import persona.core.designsystem.InlineTone
import persona.core.designsystem.JDialog
import persona.core.designsystem.JInlineStatus
import persona.core.designsystem.JTextButton
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.Tokens
import java.time.Instant
import java.util.UUID

/** Hub capability advertising turn-scoped direction clear (`POST /api/v1/assistant/conversations/{id}/clear`). */
const val DirectionClearFeature = "assistant_direction_clear"

internal const val DirectionClearPollMillis = 1_500L
internal const val DirectionClearMaxPolls = 40

/** Active-turn confirmation returned by `409 segment_confirmation_required`. */
data class DirectionClearConfirmation(
    val operationId: String,
    val expectedEpoch: Long,
    val token: String,
    val turnId: String,
    val expiresAt: Instant,
) {
    /** Short turn suffix shown in the confirmation copy (matching Web and Apple). */
    val shortTurnId: String get() = turnId.takeLast(12)
}

/**
 * Composer-facing bridge for direction chat `/clear` (`assistant_direction_clear`, #48782):
 * - [offered] controls whether `/clear` appears in the `/` suggestion list and title menu.
 * - [interceptsSend] stays true while eligibility is still probing, a clear is in flight, or an uncertain attempt
 *   can be retried, so bare `/clear` never falls through to raw session send on an eligible direction conversation.
 */
@Stable
class DirectionChatClear(
    private val offeredProvider: () -> Boolean,
    private val interceptsProvider: () -> Boolean,
    private val clear: (onStart: () -> Unit, onFailed: () -> Unit) -> Unit,
) {
    val offered: Boolean get() = offeredProvider()
    val interceptsSend: Boolean get() = interceptsProvider()

    fun request(onStart: () -> Unit = {}, onFailed: () -> Unit = {}) {
        clear(onStart, onFailed)
    }
}

val LocalDirectionChatClear = compositionLocalOf<DirectionChatClear?> { null }
val LocalDirectionClearController = compositionLocalOf<DirectionClearController?> { null }

/**
 * Coordinates eligibility probing, idempotent `POST /api/v1/assistant/conversations/{id}/clear`, 202 polling,
 * two-step active-turn confirmation (`409 segment_confirmation_required`), refusal messaging, and transcript reload
 * for a direction conversation.
 */
@Stable
class DirectionClearController(
    private val scope: CoroutineScope,
    private val resources: Resources,
    private val onCleared: suspend () -> Unit = {},
    private val onRefresh: suspend () -> Unit = {},
    private val onSuccessNotice: (String) -> Unit = {},
    private val now: () -> Instant = { Instant.now() },
    private val newOperationId: () -> String = { UUID.randomUUID().toString() },
    private val delayMillis: suspend (Long) -> Unit = { delay(it) },
    private val maxPolls: Int = DirectionClearMaxPolls,
) {
    var checking by mutableStateOf(false)
        private set
    var directionClear by mutableStateOf(false)
        private set
    var epoch by mutableLongStateOf(0L)
        private set
    var probeSettled by mutableStateOf(false)
        private set
    var busy by mutableStateOf(false)
        private set
    var confirmation by mutableStateOf<DirectionClearConfirmation?>(null)
        private set
    var statusMessage by mutableStateOf<String?>(null)
        private set
    var statusTone by mutableStateOf(InlineTone.Failed)
        private set
    var canRetry by mutableStateOf(false)
        private set

    private var targetSession: SessionKey? = null
    private var targetApi: AssistantManagement? = null
    private var targetEligible by mutableStateOf(false)
    private var targetKey: String = ""
    private var attempt: DirectionClearRequest? = null
    private var pendingOnFailed: (() -> Unit)? = null
    private var probeJob: Job? = null
    private var clearJob: Job? = null
    private var chatReloadHook: (suspend (DirectionClearReceipt) -> Unit)? = null

    val eligible: Boolean get() = targetEligible && targetSession != null && targetApi != null
    val offered: Boolean get() = eligible && probeSettled && directionClear && epoch > 0L
    val interceptsSend: Boolean get() = eligible && (offered || checking || busy || canRetry || !probeSettled)

    val composerBridge: DirectionChatClear = DirectionChatClear(
        offeredProvider = { offered },
        interceptsProvider = { interceptsSend },
        clear = { onStart, onFailed -> requestClear(onStart = onStart, onFailed = onFailed) },
    )

    /** Attaches the embedded [ChatScreen]'s transcript reload callback while the conversation is mounted. */
    fun attachChatReload(hook: (suspend (DirectionClearReceipt) -> Unit)?) {
        chatReloadHook = hook
    }

    /**
     * Binds the controller to the currently visible conversation and hub capability state.
     * Switching conversations or losing eligibility cancels any in-flight probe/clear and clears stale notices.
     */
    fun bind(session: SessionKey?, api: AssistantManagement?, eligible: Boolean, scopeKey: String = "") {
        val nextKey = if (eligible && session != null && api != null) {
            "$scopeKey|${session.machineId}|${session.sessionId}|${System.identityHashCode(api)}"
        } else {
            ""
        }
        if (nextKey == targetKey && targetEligible == (nextKey.isNotEmpty())) return
        resetAll()
        targetKey = nextKey
        if (nextKey.isNotEmpty()) {
            targetSession = session
            targetApi = api
            targetEligible = true
            startProbe()
        }
    }

    /** Re-queries `/segments` for the current target conversation. */
    fun refreshEligibility() {
        if (!eligible) return
        startProbe()
    }

    /**
     * Starts a direction clear (from `/clear` in the composer or the title menu).
     * When an uncertain previous attempt is pending retry, replays the same `operation_id` idempotently.
     */
    fun requestClear(onStart: () -> Unit = {}, onFailed: () -> Unit = {}) {
        val session = targetSession ?: return
        val api = targetApi ?: return
        if (!targetEligible || busy || confirmation != null) return
        onStart()
        pendingOnFailed = onFailed
        val existingAttempt = attempt
        if (existingAttempt != null && canRetry) {
            launchClear(session, api, existingAttempt)
            return
        }
        clearJob?.cancel()
        busy = true
        statusMessage = null
        canRetry = false
        clearJob = scope.launch {
            val request = try {
                val activeEpoch = if (probeSettled && directionClear && epoch > 0L) {
                    epoch
                } else {
                    val probed = api.conversationSwitchState(session)
                    directionClear = probed.directionClear
                    epoch = probed.epoch
                    probeSettled = true
                    if (directionClear && epoch > 0L) epoch else 0L
                }
                if (activeEpoch <= 0L) {
                    busy = false
                    statusTone = InlineTone.Failed
                    statusMessage = resources.getString(R.string.chat_direction_clear_failed_generic)
                    failPending()
                    return@launch
                }
                DirectionClearRequest(
                    machineId = session.machineId,
                    operationId = newOperationId(),
                    expectedEpoch = activeEpoch,
                )
            } catch (cancelled: CancellationException) {
                busy = false
                throw cancelled
            } catch (error: Exception) {
                busy = false
                statusTone = InlineTone.Failed
                statusMessage = formatClearFailure(error)
                failPending()
                return@launch
            }
            attempt = request
            executeClear(session, api, request)
        }
    }

    /** Confirms interrupting the active turn shown in [confirmation] and resubmits the same `operation_id`. */
    fun confirm() {
        val shown = confirmation ?: return
        val session = targetSession ?: return
        val api = targetApi ?: return
        if (busy) return
        confirmation = null
        if (!shown.expiresAt.isAfter(now())) {
            handleLocalExpiry(session, api)
            return
        }
        val request = DirectionClearRequest(
            machineId = session.machineId,
            operationId = shown.operationId,
            expectedEpoch = shown.expectedEpoch,
            confirmationToken = shown.token,
        )
        attempt = request
        launchClear(session, api, request)
    }

    /** Called by the dialog expiry timer if [shown] expires while waiting for user input. */
    fun expire(shown: DirectionClearConfirmation) {
        if (confirmation != shown) return
        if (shown.expiresAt.isAfter(now())) return
        val session = targetSession
        val api = targetApi
        confirmation = null
        if (session != null && api != null) {
            handleLocalExpiry(session, api)
        } else {
            attempt = null
            statusTone = InlineTone.Caution
            statusMessage = resources.getString(R.string.chat_direction_clear_expired)
            failPending()
        }
    }

    /** Cancels the active-turn confirmation dialog and restores the `/clear` draft if it came from the composer. */
    fun cancelConfirmation() {
        if (confirmation == null) return
        confirmation = null
        attempt = null
        failPending()
    }

    /** Replays the previous uncertain `operation_id` to confirm whether the hub completed the clear. */
    fun retry() {
        val session = targetSession ?: return
        val api = targetApi ?: return
        val body = attempt ?: return
        if (busy || !canRetry) return
        launchClear(session, api, body)
    }

    fun dismiss() {
        statusMessage = null
        if (!canRetry) attempt = null
        canRetry = false
    }

    fun dispose() {
        probeJob?.cancel()
        clearJob?.cancel()
        probeJob = null
        clearJob = null
        chatReloadHook = null
        pendingOnFailed = null
    }

    private fun resetAll() {
        probeJob?.cancel()
        clearJob?.cancel()
        probeJob = null
        clearJob = null
        targetSession = null
        targetApi = null
        targetEligible = false
        targetKey = ""
        checking = false
        directionClear = false
        epoch = 0L
        probeSettled = false
        busy = false
        confirmation = null
        statusMessage = null
        canRetry = false
        attempt = null
        pendingOnFailed = null
    }

    private fun startProbe() {
        val session = targetSession ?: return
        val api = targetApi ?: return
        val expectedKey = targetKey
        probeJob?.cancel()
        checking = true
        probeJob = scope.launch {
            try {
                val state = api.conversationSwitchState(session)
                if (targetKey != expectedKey) return@launch
                directionClear = state.directionClear
                epoch = state.epoch
                probeSettled = true
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                // Keep probeSettled=false on transient failure so bare /clear still intercepts and re-probes on demand.
            } finally {
                if (targetKey == expectedKey) checking = false
            }
        }
    }

    private fun launchClear(session: SessionKey, api: AssistantManagement, request: DirectionClearRequest) {
        clearJob?.cancel()
        busy = true
        statusMessage = null
        canRetry = false
        clearJob = scope.launch {
            executeClear(session, api, request)
        }
    }

    private fun handleLocalExpiry(session: SessionKey, api: AssistantManagement) {
        attempt = null
        statusTone = InlineTone.Caution
        statusMessage = resources.getString(R.string.chat_direction_clear_expired)
        failPending()
        scope.launch {
            refreshStateAndConversation(session, api)
        }
    }

    private suspend fun executeClear(session: SessionKey, api: AssistantManagement, request: DirectionClearRequest) {
        val expectedKey = targetKey
        try {
            val polls = maxPolls.coerceAtLeast(1)
            for (poll in 0 until polls) {
                if (poll > 0) delayMillis(DirectionClearPollMillis)
                when (val answer = api.clearDirection(session, request)) {
                    is DirectionClearAnswer.Receipt -> {
                        if (targetKey != expectedKey) return
                        when (interpretReceipt(answer.receipt, request.operationId)) {
                            ReceiptOutcome.Accepted -> {
                                attempt = null
                                pendingOnFailed = null
                                canRetry = false
                                statusMessage = null
                                busy = false
                                if (answer.receipt.epoch > 0L) epoch = answer.receipt.epoch
                                onSuccessNotice(resources.getString(R.string.chat_direction_clear_done))
                                reloadAfterClear(session, api, answer.receipt)
                                return
                            }
                            ReceiptOutcome.InProgress -> continue
                            ReceiptOutcome.Unknown -> {
                                // A newer hub may introduce an intermediate HTTP 202 phase; keep polling it, and
                                // treat any other unrecognized phase as an uncertain status with idempotent re-check.
                                if (answer.status == 202) continue
                                busy = false
                                canRetry = true
                                statusTone = InlineTone.Caution
                                statusMessage = resources.getString(R.string.chat_direction_clear_check)
                                failPending()
                                return
                            }
                            ReceiptOutcome.Rejected -> {
                                attempt = null
                                canRetry = false
                                busy = false
                                statusTone = InlineTone.Failed
                                statusMessage = resources.getString(R.string.chat_direction_clear_failed_generic)
                                failPending()
                                return
                            }
                            ReceiptOutcome.Invalid -> {
                                busy = false
                                canRetry = true
                                statusTone = InlineTone.Caution
                                statusMessage = resources.getString(R.string.chat_direction_clear_check)
                                failPending()
                                return
                            }
                        }
                    }
                    is DirectionClearAnswer.Refused -> {
                        if (targetKey != expectedKey) return
                        handleRefusal(session, api, request, answer.refusal)
                        return
                    }
                }
            }
            if (targetKey != expectedKey) return
            busy = false
            canRetry = true
            statusTone = InlineTone.Caution
            statusMessage = resources.getString(R.string.chat_direction_clear_check)
            failPending()
        } catch (cancelled: CancellationException) {
            if (targetKey == expectedKey) busy = false
            throw cancelled
        } catch (error: Exception) {
            if (targetKey != expectedKey) return
            busy = false
            val terminalClientError = (hubCodedFailure(error)?.status ?: 0) in 400..499
            if (terminalClientError) {
                attempt = null
                canRetry = false
                statusTone = InlineTone.Failed
                statusMessage = formatClearFailure(error)
            } else {
                // Keep the same operation_id for idempotent check-again after network / 5xx uncertainty.
                canRetry = true
                statusTone = InlineTone.Caution
                statusMessage = resources.getString(R.string.chat_direction_clear_check)
            }
            failPending()
        }
    }

    private suspend fun handleRefusal(
        session: SessionKey,
        api: AssistantManagement,
        request: DirectionClearRequest,
        refusal: DirectionClearRefusal,
    ) {
        val turnId = refusal.state?.turnId?.trim().orEmpty()
        val expiresAt = parseTime(refusal.state?.expiresAt)
        val token = refusal.confirmationToken.trim()
        if (refusal.code == DirectionClearRefusalCode.ConfirmationRequired &&
            request.confirmationToken == null &&
            turnId.isNotEmpty() &&
            expiresAt != null &&
            expiresAt.isAfter(now()) &&
            token.isNotEmpty()
        ) {
            busy = false
            confirmation = DirectionClearConfirmation(
                operationId = request.operationId,
                expectedEpoch = request.expectedEpoch,
                token = token,
                turnId = turnId,
                expiresAt = expiresAt,
            )
            return
        }
        attempt = null
        canRetry = false
        busy = false
        statusTone = when (refusal.code) {
            DirectionClearRefusalCode.ConfirmationExpired,
            DirectionClearRefusalCode.TurnChanged,
            DirectionClearRefusalCode.InteractionPending,
            DirectionClearRefusalCode.EpochChanged,
            -> InlineTone.Caution
            DirectionClearRefusalCode.ConfirmationRequired,
            DirectionClearRefusalCode.TurnUnverified,
            DirectionClearRefusalCode.BackgroundWork,
            DirectionClearRefusalCode.Busy,
            DirectionClearRefusalCode.InterruptUnconfirmed,
            DirectionClearRefusalCode.Unsupported,
            DirectionClearRefusalCode.Ineligible,
            DirectionClearRefusalCode.Unavailable,
            DirectionClearRefusalCode.NotLoggedIn,
            is DirectionClearRefusalCode.Unknown,
            -> InlineTone.Failed
        }
        statusMessage = formatRefusal(refusal)
        when (refusal.code) {
            DirectionClearRefusalCode.Ineligible,
            DirectionClearRefusalCode.Unsupported,
            -> {
                directionClear = false
                probeSettled = true
            }
            DirectionClearRefusalCode.ConfirmationExpired,
            DirectionClearRefusalCode.TurnChanged,
            DirectionClearRefusalCode.EpochChanged,
            DirectionClearRefusalCode.InteractionPending,
            DirectionClearRefusalCode.ConfirmationRequired,
            -> refreshStateAndConversation(session, api)
            DirectionClearRefusalCode.TurnUnverified,
            DirectionClearRefusalCode.BackgroundWork,
            DirectionClearRefusalCode.Busy,
            DirectionClearRefusalCode.InterruptUnconfirmed,
            DirectionClearRefusalCode.Unavailable,
            DirectionClearRefusalCode.NotLoggedIn,
            is DirectionClearRefusalCode.Unknown,
            -> Unit
        }
        failPending()
    }

    private suspend fun reloadAfterClear(
        session: SessionKey,
        api: AssistantManagement,
        receipt: DirectionClearReceipt,
    ) {
        val expectedKey = targetKey
        try {
            val probed = api.conversationSwitchState(session)
            if (targetKey == expectedKey) {
                directionClear = probed.directionClear
                epoch = probed.epoch
                probeSettled = true
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
        }
        try {
            chatReloadHook?.invoke(receipt)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
        }
        try {
            onCleared()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
        }
    }

    private suspend fun refreshStateAndConversation(session: SessionKey, api: AssistantManagement) {
        val expectedKey = targetKey
        try {
            val probed = api.conversationSwitchState(session)
            if (targetKey == expectedKey) {
                directionClear = probed.directionClear
                epoch = probed.epoch
                probeSettled = true
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
        }
        try {
            onRefresh()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
        }
    }

    private fun failPending() {
        val cb = pendingOnFailed
        pendingOnFailed = null
        cb?.invoke()
    }

    private fun formatRefusal(refusal: DirectionClearRefusal): String = when (refusal.code) {
        DirectionClearRefusalCode.ConfirmationExpired -> resources.getString(R.string.chat_direction_clear_expired)
        DirectionClearRefusalCode.TurnChanged -> {
            val base = resources.getString(R.string.chat_direction_clear_turn_changed)
            val turnId = refusal.state?.turnId?.trim().orEmpty()
            if (turnId.isEmpty()) base
            else "$base ${resources.getString(R.string.chat_direction_clear_current_turn, turnId.takeLast(12))}"
        }
        DirectionClearRefusalCode.InteractionPending -> resources.getString(R.string.chat_direction_clear_pending)
        DirectionClearRefusalCode.ConfirmationRequired,
        DirectionClearRefusalCode.TurnUnverified,
        DirectionClearRefusalCode.BackgroundWork,
        DirectionClearRefusalCode.Busy,
        DirectionClearRefusalCode.InterruptUnconfirmed,
        DirectionClearRefusalCode.EpochChanged,
        DirectionClearRefusalCode.Unsupported,
        DirectionClearRefusalCode.Ineligible,
        DirectionClearRefusalCode.Unavailable,
        DirectionClearRefusalCode.NotLoggedIn,
        is DirectionClearRefusalCode.Unknown,
        -> {
            val detail = refusal.displayMessage
            if (detail.isEmpty()) resources.getString(R.string.chat_direction_clear_failed_generic)
            else resources.getString(R.string.chat_direction_clear_failed, detail)
        }
    }

    private fun formatClearFailure(error: Exception): String {
        val detail = error.message?.trim().orEmpty()
        return if (detail.isEmpty()) resources.getString(R.string.chat_direction_clear_failed_generic)
        else resources.getString(R.string.chat_direction_clear_failed, detail)
    }

    private enum class ReceiptOutcome { Accepted, InProgress, Rejected, Unknown, Invalid }

    private fun interpretReceipt(receipt: DirectionClearReceipt, expectedOpId: String): ReceiptOutcome {
        if (receipt.operationId.isNotEmpty() && receipt.operationId != expectedOpId) return ReceiptOutcome.Invalid
        return when (val phase = receipt.phase) {
            DirectionClearPhase.Accepted -> {
                val floor = receipt.clearFloorSeq
                if (receipt.history.isNotEmpty() && floor != null && floor >= 0 && parseTime(receipt.clearFloorAt) != null) {
                    ReceiptOutcome.Accepted
                } else {
                    ReceiptOutcome.Invalid
                }
            }
            DirectionClearPhase.Preparing,
            DirectionClearPhase.Prepared,
            DirectionClearPhase.Active,
            DirectionClearPhase.InDoubt,
            -> ReceiptOutcome.InProgress
            DirectionClearPhase.Rejected -> ReceiptOutcome.Rejected
            is DirectionClearPhase.Unknown -> if (phase.raw.isEmpty()) ReceiptOutcome.Invalid else ReceiptOutcome.Unknown
        }
    }
}

/**
 * Creates and binds a [DirectionClearController] for a conversation host (e.g. `AssistantScreen`).
 * Named without a `remember` prefix so large screen composables stay within the Compose remember budget.
 */
@Composable
fun assistantDirectionClearController(
    session: SessionKey?,
    api: AssistantManagement?,
    eligible: Boolean,
    scopeKey: String = "",
    onCleared: suspend () -> Unit = {},
    onRefresh: suspend () -> Unit = {},
    onSuccessNotice: (String) -> Unit = {},
): DirectionClearController {
    val scope = rememberCoroutineScope()
    val resources = LocalResources.current
    val currentCleared by rememberUpdatedState(onCleared)
    val currentRefresh by rememberUpdatedState(onRefresh)
    val currentNotice by rememberUpdatedState(onSuccessNotice)
    val controller = remember(scope, resources) {
        DirectionClearController(
            scope = scope,
            resources = resources,
            onCleared = { currentCleared() },
            onRefresh = { currentRefresh() },
            onSuccessNotice = { currentNotice(it) },
        )
    }
    LaunchedEffect(controller, session, api, eligible, scopeKey) {
        controller.bind(session = session, api = api, eligible = eligible, scopeKey = scopeKey)
    }
    DisposableEffect(controller) {
        onDispose { controller.dispose() }
    }
    return controller
}

/**
 * Provides direction clear support inside [ChatScreen]:
 * - When embedded in `AssistantScreen`, reuses [LocalDirectionClearController] and attaches transcript/session reload.
 * - When opened standalone (without `AssistantScreen`), creates a page-scoped controller for direction leaders so
 *   typing `/clear` in standalone direction chats also routes to `assistant_direction_clear`.
 */
@Composable
internal fun ChatDirectionClearBridge(
    session: SessionKey,
    api: AssistantManagement?,
    leaderConversations: Set<String>,
    mainConversation: String?,
    readOnly: Boolean,
    assistantChat: Boolean,
    hubScope: String,
    onReloadChat: suspend (DirectionClearReceipt?) -> Unit,
    onNotice: (String) -> Unit,
    content: @Composable (controller: DirectionClearController?, ownsDialog: Boolean) -> Unit,
) {
    val hosted = LocalDirectionClearController.current
    val preProvidedBridge = LocalDirectionChatClear.current
    val currentReload by rememberUpdatedState(onReloadChat)
    if (hosted != null) {
        DisposableEffect(hosted, session) {
            hosted.attachChatReload { receipt -> currentReload(receipt) }
            onDispose { hosted.attachChatReload(null) }
        }
        content(hosted, false)
        return
    }
    if (preProvidedBridge != null) {
        content(null, false)
        return
    }
    val features = LocalHubFeatures.current
    val eligible = assistantChat &&
        !readOnly &&
        api != null &&
        DirectionClearFeature in features &&
        session.sessionId in leaderConversations &&
        session.sessionId != mainConversation
    val standalone = assistantDirectionClearController(
        session = session,
        api = api,
        eligible = eligible,
        scopeKey = hubScope,
        onRefresh = { currentReload(null) },
        onSuccessNotice = onNotice,
    )
    DisposableEffect(standalone, session) {
        standalone.attachChatReload { receipt -> currentReload(receipt) }
        onDispose { standalone.attachChatReload(null) }
    }
    val bridge = if (eligible) standalone.composerBridge else null
    CompositionLocalProvider(
        LocalDirectionClearController provides standalone,
        LocalDirectionChatClear provides bridge,
    ) {
        content(standalone, true)
    }
}

/** Inline working / retry / refusal banner shown above the composer for a direction clear operation. */
@Composable
fun DirectionClearStatusBanner(
    controller: DirectionClearController?,
    modifier: Modifier = Modifier,
) {
    if (controller == null) return
    val text = when {
        controller.busy -> stringResource(R.string.chat_direction_clear_working)
        !controller.statusMessage.isNullOrBlank() -> controller.statusMessage
        else -> null
    } ?: return
    val tone = if (controller.busy) InlineTone.Busy else controller.statusTone
    JInlineStatus(
        text = text,
        tone = tone,
        modifier = modifier
            .padding(horizontal = Tokens.Space.m)
            .testTag("direction-clear-status"),
        action = if (controller.busy) null else ({
            Row(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (controller.canRetry) {
                    JTextButton(
                        text = stringResource(R.string.chat_direction_clear_check_again),
                        onClick = { controller.retry() },
                        modifier = Modifier.testTag("direction-clear-retry"),
                    )
                }
                JTextButton(
                    text = stringResource(R.string.chat_direction_clear_dismiss),
                    onClick = { controller.dismiss() },
                    modifier = Modifier.testTag("direction-clear-dismiss"),
                )
            }
        }),
    )
}

/** Active-turn confirmation dialog triggered by `409 segment_confirmation_required`, with local expiry tracking. */
@Composable
fun DirectionClearConfirmDialog(
    controller: DirectionClearController?,
    now: () -> Instant = { Instant.now() },
) {
    val shown = controller?.confirmation ?: return
    LaunchedEffect(controller, shown) {
        val waitMs = shown.expiresAt.toEpochMilli() - now().toEpochMilli()
        if (waitMs > 0L) delay(waitMs)
        controller.expire(shown)
    }
    JDialog(
        onDismiss = { if (!controller.busy) controller.cancelConfirmation() },
        title = stringResource(R.string.chat_direction_clear_confirm_title),
        text = stringResource(R.string.chat_direction_clear_confirm_body, shown.shortTurnId),
        confirm = stringResource(R.string.chat_direction_clear_confirm) to { controller.confirm() },
        dismiss = stringResource(R.string.chat_direction_clear_cancel) to { controller.cancelConfirmation() },
        destructive = true,
        confirmEnabled = !controller.busy,
    )
}
