package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.delay
import persona.core.contracts.AnswerDelivery
import persona.core.contracts.Interaction
import persona.core.contracts.Resolution
import persona.core.contracts.ReviewKind
import persona.core.designsystem.DecisionButtons
import persona.core.designsystem.JAction
import persona.core.designsystem.JDivider
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ReadingContent
import persona.core.designsystem.Tokens
import persona.core.designsystem.Tone
import persona.core.domain.answer.RequestExpiry
import persona.core.domain.tasks.SessionReviewCardModel
import java.time.Instant

private const val COLLAPSED_PREVIEW_LINES = 6
private const val COLLAPSED_PREVIEW_CHARS = 320

/**
 * Formats the review card kicker matching Web `SessionReviewCard.tsx`:
 * `ix.summary` takes priority; otherwise findings/blocking counts + `reviewer_launcher (reviewer_model)`,
 * prefixed with `review_kind` for `plan`/`decision` cards.
 */
@Composable
internal fun sessionReviewKicker(model: SessionReviewCardModel): String {
    val parts = buildList {
        model.reviewCount?.let { count ->
            add(pluralStringResource(R.plurals.chat_session_review_findings, count, count))
        }
        model.blockingCount?.takeIf { it > 0 }?.let { blocking ->
            add(stringResource(R.string.chat_session_review_blocking, blocking))
        }
        model.reviewerLabel?.takeIf(String::isNotBlank)?.let(::add)
    }
    val base = model.summaryOverride
        ?: if (parts.isNotEmpty()) parts.joinToString(" · ")
        else model.headerFallback.ifBlank { stringResource(R.string.chat_session_review_kicker_default) }
    val kindPrefix = when (model.reviewKind) {
        ReviewKind.Plan -> stringResource(R.string.chat_second_opinion_kind_plan)
        ReviewKind.Decision -> stringResource(R.string.chat_second_opinion_kind_decision)
        ReviewKind.Code, ReviewKind.Unknown -> null
    }
    return if (kindPrefix != null) "$kindPrefix · $base" else base
}

/** Builds a concise preview snippet for long review reports without nested vertical scroll containers. */
internal fun sessionReviewPreviewMarkdown(report: String): String {
    val trimmed = report.trim()
    if (trimmed.isEmpty()) return ""
    val lines = trimmed.lines()
    val byLines = if (lines.size > COLLAPSED_PREVIEW_LINES) {
        lines.take(COLLAPSED_PREVIEW_LINES).joinToString("\n")
    } else {
        trimmed
    }
    val clipped = if (byLines.length > COLLAPSED_PREVIEW_CHARS) {
        byLines.take(COLLAPSED_PREVIEW_CHARS).trimEnd()
    } else {
        byLines
    }
    return if (clipped.length < trimmed.length) "$clipped…" else clipped
}

/**
 * Rich native Compose card for `persona_session_review` interactions (`options.size == 2`).
 *
 * Uses `key(model.uid)` to isolate expanded/submitting state across consecutive cards, keeps Markdown inside
 * a single vertical scroll layer (zero nested vertical scroll conflicts), hides the expand toggle on short
 * reports, uses strictly neutral grey for `plan`/`decision` advisory text (zero green/positive tones), and
 * submits `Resolution.answers` keyed by the full original `question` text.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SessionReviewCard(
    interaction: Interaction,
    model: SessionReviewCardModel,
    busy: Boolean,
    uncertain: Boolean,
    full: Boolean,
    linkVisible: Boolean = false,
    blockedReason: String? = null,
    readOnly: Boolean = false,
    showHeader: Boolean = false,
    onResolve: (Resolution) -> Unit,
    modifier: Modifier = Modifier,
) {
    key(model.uid) {
        val palette = PersonaTheme.palette
        val type = PersonaTheme.type
        var expanded by rememberSaveable(model.uid) { mutableStateOf(false) }
        val now by produceState(Instant.now(), interaction.expiresAt) {
            while (true) {
                value = Instant.now()
                delay(1_000)
            }
        }
        val expired = RequestExpiry.expired(interaction.expiresAt, now)
        val deliveryUncertain = uncertain && interaction.answerDeliveryState == null
        val canAct = !busy &&
            !expired &&
            !deliveryUncertain &&
            !readOnly &&
            !linkVisible &&
            blockedReason == null &&
            !interaction.answerLocked &&
            !interaction.isSupervisorHeld

        fun submit(label: String) {
            if (!canAct || RequestExpiry.expired(interaction.expiresAt, Instant.now())) return
            onResolve(model.resolutionFor(label))
        }

        val scroll = rememberScrollState()
        val showToggle = model.isLongReport && !full
        val renderedReport = remember(model.reportMarkdown, expanded, full, model.isLongReport) {
            if (model.reportMarkdown.isBlank()) ""
            else if (showToggle && !expanded) sessionReviewPreviewMarkdown(model.reportMarkdown)
            else model.reportMarkdown
        }

        Column(
            modifier = modifier
                .then(if (full) Modifier.fillMaxHeight() else Modifier)
                .fillMaxWidth()
                .testTag("session-review-card-${interaction.id}"),
        ) {
            Column(
                modifier = Modifier
                    .weight(1f, fill = full)
                    .fillMaxWidth()
                    .verticalScroll(scroll)
                    .testTag("session-review-body"),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (showHeader) {
                    Text(
                        text = sessionReviewKicker(model),
                        style = type.caption,
                        color = palette.ink2,
                        modifier = Modifier.testTag("session-review-kicker"),
                    )
                    if (model.title.isNotBlank()) {
                        Text(
                            text = model.title,
                            style = type.headline,
                            color = palette.ink,
                            modifier = Modifier.testTag("session-review-title"),
                        )
                    }
                }

                val hasMetadataTags = model.reviewCount != null ||
                    (model.blockingCount ?: 0) > 0 ||
                    !model.reviewerLabel.isNullOrBlank()
                if (hasMetadataTags) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        modifier = Modifier.testTag("session-review-meta"),
                    ) {
                        model.reviewCount?.let { count ->
                            JTag(
                                pluralStringResource(R.plurals.chat_session_review_findings, count, count),
                                Tone.Neutral,
                            )
                        }
                        model.blockingCount?.takeIf { it > 0 }?.let { blocking ->
                            JTag(
                                stringResource(R.string.chat_session_review_blocking, blocking),
                                Tone.Danger,
                            )
                        }
                        model.reviewerLabel?.let { reviewer ->
                            JTag(reviewer, Tone.Neutral)
                        }
                    }
                }

                blockedReason?.let { reason ->
                    Text(reason, style = type.callout, color = palette.cautionText)
                }

                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(PersonaTheme.shapes.controlShape)
                        .background(palette.sunken)
                        .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                        .testTag("session-review-report"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    if (renderedReport.isNotBlank()) {
                        ReadingContent {
                            ChatMarkdown(
                                text = renderedReport,
                                id = "${model.uid}:${if (expanded || full) "full" else "preview"}",
                                bodyStyle = type.callout,
                            )
                        }
                    } else {
                        Text(
                            text = stringResource(R.string.chat_session_review_empty_report),
                            style = type.caption,
                            color = palette.ink3,
                        )
                    }
                    if (showToggle) {
                        JTextButton(
                            text = stringResource(
                                if (expanded) R.string.chat_session_review_collapse
                                else R.string.chat_session_review_expand,
                            ),
                            onClick = { expanded = !expanded },
                            modifier = Modifier.testTag("session-review-toggle"),
                        )
                    }
                }

                if (model.showAdvisoryNotice) {
                    Text(
                        text = stringResource(R.string.chat_second_opinion_advisory_only),
                        style = type.caption,
                        color = palette.ink3,
                        modifier = Modifier.testTag("session-review-advisory"),
                    )
                }
            }

            if (!readOnly) {
                Spacer(Modifier.height(Tokens.Space.s))
                JDivider()
                Spacer(Modifier.height(Tokens.Space.xs))
                DecisionButtons(
                    primary = JAction(model.sendOption.label, enabled = canAct) { submit(model.sendOption.label) },
                    secondary = JAction(model.dismissOption.label, enabled = canAct) { submit(model.dismissOption.label) },
                    busy = busy,
                    modifier = Modifier.fillMaxWidth().testTag("session-review-actions"),
                )
            }
            val canInterrupt = !expired && !readOnly && !linkVisible && blockedReason == null &&
                !interaction.isSupervisorHeld && interaction.canInterruptQueuedAnswer
            AnswerDeliveryLine(
                interaction,
                Modifier.padding(top = Tokens.Space.xs),
                onInterrupt = if (canInterrupt) ({ onResolve(Resolution(action = AnswerDelivery.INTERRUPT_AND_DELIVER_ACTION)) }) else null,
                interrupting = busy,
            )
        }
    }
}
