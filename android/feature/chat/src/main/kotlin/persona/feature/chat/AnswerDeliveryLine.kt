package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import kotlinx.coroutines.delay
import persona.core.contracts.AnswerDelivery
import persona.core.contracts.Interaction
import persona.core.contracts.parseTime
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.time.Duration
import java.time.Instant

@StringRes
internal fun answerWaitReasonRes(reason: String?): Int = when (reason) {
    "checking" -> R.string.chat_answer_wait_checking
    "working", "busy" -> R.string.chat_answer_wait_working
    "delivery_busy" -> R.string.chat_answer_wait_delivery
    "transcript_unavailable" -> R.string.chat_answer_wait_record
    "native_layout", "native_unavailable" -> R.string.chat_answer_wait_native
    "native_changed" -> R.string.chat_answer_wait_changed
    "draft" -> R.string.chat_answer_wait_draft
    "protocol_unsupported" -> R.string.chat_answer_wait_protocol
    "older_peer" -> R.string.chat_answer_wait_older
    "compacting" -> R.string.chat_answer_wait_compacting
    "multiple_questions" -> R.string.chat_answer_wait_multiple
    "protocol_unavailable" -> R.string.chat_answer_wait_connection
    "claude_hook_unavailable" -> R.string.chat_answer_wait_claude_hook
    else -> R.string.chat_answer_wait_working
}

@Composable
fun AnswerDeliveryLine(
    interaction: Interaction,
    modifier: Modifier = Modifier,
    onInterrupt: (() -> Unit)? = null,
    interrupting: Boolean = false,
) {
    val state = interaction.answerDeliveryState ?: return
    val text = when (state) {
        AnswerDelivery.Queued -> {
            val queuedAt = remember(interaction.answerQueuedAt) {
                parseTime(interaction.answerQueuedAt)
            }
            if (interaction.answerWaitReason.isNullOrBlank() && queuedAt == null) {
                stringResource(R.string.chat_answer_queued)
            } else {
                val reason = stringResource(answerWaitReasonRes(interaction.answerWaitReason))
                if (queuedAt != null) {
                    val now by produceState(Instant.now(), queuedAt) {
                        while (true) {
                            value = Instant.now()
                            delay(1_000)
                        }
                    }
                    val seconds = Duration.between(queuedAt, now).seconds.coerceAtLeast(0)
                    "$reason ${stringResource(R.string.chat_answer_wait_elapsed, seconds)}"
                } else {
                    reason
                }
            }
        }
        AnswerDelivery.Unconfirmed -> stringResource(persona.core.designsystem.R.string.designsystem_core_codex_answer_unconfirmed)
        AnswerDelivery.InputDraft -> stringResource(R.string.chat_answer_draft)
        AnswerDelivery.DialogOpen -> stringResource(R.string.chat_answer_dialog)
    }
    val interruptAction = if (interaction.canInterruptQueuedAnswer) onInterrupt else null
    if (interruptAction != null) {
        Column(modifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Text(text, Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
            interruptAction.let { onSend ->
                JButton(
                    text = stringResource(R.string.chat_interrupt_deliver),
                    onClick = onSend,
                    modifier = Modifier.testTag("interrupt-deliver-button"),
                    kind = JButtonKind.Secondary,
                    size = JButtonSize.Small,
                    enabled = !interrupting,
                )
            }
        }
    } else {
        Text(text, modifier.semantics { liveRegion = LiveRegionMode.Polite },
            style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
    }
}
