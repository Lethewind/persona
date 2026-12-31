package persona.core.domain.answer

import persona.core.contracts.CoreText
import persona.core.contracts.CoreText.Key
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.SenderOption

/** Outward channels that make a permission card an outward write (U1-V1, `docs/review/ux-invariants.md`). */
val OutboundChannels: Set<String> = setOf(
    "message_send", "larkx_send", "larkx_send_dm", "larkx_edit",
    "mail_send", "collab_send", "mcp_outward", "larkcli",
)

/** Trimmed, lowercase channel membership mirroring server `proto.OutwardMessageChannel`. */
fun isOutboundMessageChannel(channel: String?): Boolean =
    channel != null && channel.trim().lowercase() in OutboundChannels

/** Explicit body truncation reasons (U1-V5). */
val OutboundTruncationReasons: Set<String> = setOf(
    "transport_cap", "preview_cap", "summary_cap", "card_cap",
)

/** Body lines shown before an explicit expand on an outbound preview card. */
const val OutboundPreviewFoldLines: Int = 4

enum class OutboundPreviewState { Absent, Full, Truncated }

enum class OutboundPreviewSource { Canonical, Summary }

enum class OutboundBodySource { Preview, EditableText, Absent }

/**
 * Single canonical Android projection of an outward card's preview (`message_preview`), target, mentions, sender,
 * attachments, reply and truncation metadata (U1-V1 through U1-V7). `summary` is never used as the body.
 */
data class OutboundPreviewSummary(
    val targetName: String? = null,
    val targetId: String? = null,
    val targetKind: String? = null,
    val mentions: List<String> = emptyList(),
    val senderLabel: String? = null,
    val senderIdentity: String? = null,
    val senderOptions: List<SenderOption> = emptyList(),
    val defaultSender: String? = null,
    val subject: String? = null,
    val replyPreview: String? = null,
    val attachments: List<String> = emptyList(),
    val body: String? = null,
    val bodySource: OutboundBodySource = OutboundBodySource.Absent,
    val previewState: OutboundPreviewState = OutboundPreviewState.Absent,
    val previewSource: OutboundPreviewSource = OutboundPreviewSource.Summary,
    val isOutbound: Boolean = false,
    val requiresReview: Boolean = false,
    val editable: Boolean = false,
    val truncated: Boolean = false,
    val truncationReason: String? = null,
    val originalRunes: Int? = null,
    val truncationNotice: CoreText? = null,
) {
    val targetText: String?
        get() = targetName?.trim()?.takeIf(String::isNotEmpty) ?: targetId?.trim()?.takeIf(String::isNotEmpty)
    val bodyLines: Int get() = body?.lines()?.size ?: 0
    val bodyAvailable: Boolean get() = previewSource == OutboundPreviewSource.Canonical
    val targetVisible: Boolean get() = bodyAvailable && targetText != null
    val senderVisible: Boolean
        get() = bodyAvailable && (
            senderLabel?.isNotBlank() == true || senderIdentity?.isNotBlank() == true ||
                senderOptions.isNotEmpty() || !defaultSender.isNullOrBlank()
            )
    val mentionsVisible: Boolean get() = bodyAvailable && mentions.isNotEmpty()
    val attachmentsVisible: Boolean get() = bodyAvailable && attachments.isNotEmpty()
    val replyVisible: Boolean get() = bodyAvailable && replyPreview != null
    val hasExplicitTruncationNotice: Boolean get() = truncationNotice != null

    /** True while the body is folded and has not been explicitly expanded. */
    fun isBodyFolded(shownFullBody: Boolean): Boolean = !shownFullBody && bodyLines > OutboundPreviewFoldLines
}

/** A permission card carrying non-blank editable outbound text (`editable_text`). */
val Interaction.hasNonBlankEditableText: Boolean
    get() = kind == "permission" && !editableText.isNullOrBlank()

/**
 * Any permission card that writes outward (U1-V1): `outward_write`, non-null `message_preview` (even an empty
 * object), non-blank `editable_text`, outward `decision_class`, a degraded outward preview, or a tool name /
 * remembered channel matching one of the eight outward channels after trim + lowercase normalization
 * (`proto.IsOutwardCard` / `proto.OutwardMessageChannel`). Ordinary shell and file cards are never outward.
 */
val Interaction.isOutboundCard: Boolean
    get() = outwardWrite == true ||
        messagePreview != null ||
        hasNonBlankEditableText ||
        decisionClass == "outward" ||
        degradedOutboundPreview ||
        isOutboundMessageChannel(toolName) ||
        isOutboundMessageChannel(degradedPreviewChannel)

/** Any outward card, truncation, or review floor that must be reviewed on the full card before Allow. */
val Interaction.requiresFullPreviewReview: Boolean
    get() = isOutboundCard || requiresReview || outboundPreviewState == OutboundPreviewState.Truncated

/**
 * Server refresh that drops `message_preview` to summary-only (U1-V3). When the card was outward (including a
 * channel-only outward card without `outward_write`) and has no non-blank `editable_text`, the review floor
 * `requires_review=true` is enforced on the degraded card. The remembered channel and outward marker keep the
 * degraded card outward so a missing canonical body stays fail-closed (`Absent` and blocked).
 */
fun Interaction.degradeOutboundPreview(): Interaction {
    val outward = isOutboundCard
    val keepEditable = hasNonBlankEditableText
    val channel = messagePreview?.channel?.trim()?.lowercase()?.takeIf(String::isNotEmpty) ?: degradedPreviewChannel
    return copy(
        messagePreview = null,
        degradedPreviewChannel = channel,
        degradedOutboundPreview = degradedOutboundPreview || outward,
        requiresReview = requiresReview || (outward && !keepEditable),
    )
}

/** True when a canonical outgoing body exists (non-blank `message_preview.body` or non-blank `editable_text`). */
val Interaction.hasCanonicalOutboundBody: Boolean
    get() = !messagePreview?.body.isNullOrBlank() || hasNonBlankEditableText

/** Derived wire preview state; `absent` when no non-blank canonical preview body exists (U1-V3 fail-closed). */
val Interaction.outboundPreviewState: OutboundPreviewState
    get() = when {
        messagePreview?.truncated == true || !messagePreview?.truncationReason.isNullOrBlank() -> OutboundPreviewState.Truncated
        !messagePreview?.body.isNullOrBlank() -> OutboundPreviewState.Full
        else -> OutboundPreviewState.Absent
    }

/** Canonical projection of the preview and its outward metadata; never falls back to `summary` as body. */
fun Interaction.outboundPreviewSummary(): OutboundPreviewSummary {
    val preview: MessagePreview? = messagePreview
    val editableValue = editableText?.takeIf(String::isNotBlank)
    val previewBody = preview?.body?.takeIf(String::isNotBlank)
    val previewState = outboundPreviewState
    val previewSource = if (previewState != OutboundPreviewState.Absent || hasNonBlankEditableText) {
        OutboundPreviewSource.Canonical
    } else OutboundPreviewSource.Summary
    val body = editableValue ?: previewBody
    val bodySource = when {
        editableValue != null -> OutboundBodySource.EditableText
        previewBody != null -> OutboundBodySource.Preview
        else -> OutboundBodySource.Absent
    }
    val truncated = preview?.truncated == true || !preview?.truncationReason.isNullOrBlank()
    val reason = preview?.truncationReason?.takeIf { it in OutboundTruncationReasons }
    val originalRunes = preview?.originalRunes?.takeIf { it > 0 }
    val notice = preview?.let(::truncationNotice)
    val options = senderOptions.orEmpty()
    val selected = options.firstOrNull { it.key == defaultSender } ?: options.firstOrNull { it.key == preview?.senderKey }
    val senderLabel = preview?.senderLabel?.takeIf(String::isNotBlank) ?: selected?.label?.takeIf(String::isNotBlank)
    val senderIdentity = preview?.senderIdentity?.takeIf(String::isNotBlank) ?: selected?.identity?.takeIf(String::isNotBlank)
    val reply = preview?.replyPreview?.let { value ->
        listOfNotNull(
            value.sender?.trim()?.takeIf(String::isNotEmpty),
            value.text?.trim()?.takeIf(String::isNotEmpty),
        ).joinToString(": ").takeIf(String::isNotEmpty)
    }
    return OutboundPreviewSummary(
        targetName = preview?.targetName,
        targetId = preview?.targetId,
        targetKind = preview?.targetKind,
        mentions = preview?.mentions.orEmpty().map { it.trim() }.filter { it.isNotEmpty() },
        senderLabel = senderLabel,
        senderIdentity = senderIdentity,
        senderOptions = options,
        defaultSender = defaultSender,
        subject = preview?.subject?.takeIf(String::isNotBlank),
        replyPreview = reply,
        attachments = preview?.attachments.orEmpty().filter(String::isNotBlank),
        body = body,
        bodySource = bodySource,
        previewState = previewState,
        previewSource = previewSource,
        isOutbound = isOutboundCard,
        requiresReview = requiresReview,
        editable = preview?.editable == true || hasNonBlankEditableText,
        truncated = truncated,
        truncationReason = reason ?: preview?.truncationReason?.takeIf { it.isNotBlank() },
        originalRunes = originalRunes,
        truncationNotice = notice,
    )
}

/** Explicit truncation notice carrying the reason label and original rune count when known (U1-V5). */
fun Interaction.outboundPreviewTruncationNotice(): CoreText? = messagePreview?.let(::truncationNotice)

private fun truncationNotice(preview: MessagePreview): CoreText? {
    val reason = preview.truncationReason?.takeIf { it in OutboundTruncationReasons }
    val original = preview.originalRunes?.takeIf { it > 0 }
    val truncated = preview.truncated == true || !preview.truncationReason.isNullOrBlank()
    if (!truncated) return null
    val reasonLabel = reason?.let(::truncationReasonLabel)
    return when {
        reasonLabel != null && original != null -> CoreText.of(Key.OutboundPreviewTruncated, reasonLabel, original)
        original != null -> CoreText.of(Key.OutboundPreviewTruncatedCount, original)
        else -> CoreText.of(Key.OutboundPreviewTruncatedGeneric)
    }
}

private fun truncationReasonLabel(reason: String): CoreText? = when (reason) {
    "transport_cap" -> CoreText.of(Key.OutboundPreviewTruncationTransportCap)
    "preview_cap" -> CoreText.of(Key.OutboundPreviewTruncationPreviewCap)
    "summary_cap" -> CoreText.of(Key.OutboundPreviewTruncationSummaryCap)
    "card_cap" -> CoreText.of(Key.OutboundPreviewTruncationCardCap)
    else -> null
}

/**
 * Ordered reasons a one-tap Allow must not be offered for an outbound card (U1-V2/V5/V6):
 * preview absent/truncated, summary-only, folded body not expanded, review floor, sender options, outward write.
 */
fun Interaction.outboundQuickAllowBlockReasons(shownFullBody: Boolean = false): List<String> {
    val summary = outboundPreviewSummary()
    val reasons = mutableListOf<String>()
    when (summary.previewState) {
        OutboundPreviewState.Absent -> reasons += "preview_absent"
        OutboundPreviewState.Truncated -> reasons += "preview_truncated"
        OutboundPreviewState.Full -> Unit
    }
    if (summary.previewSource != OutboundPreviewSource.Canonical) reasons += "summary_only"
    if (summary.isBodyFolded(shownFullBody)) reasons += "body_folded"
    if (requiresReview) reasons += "requires_review"
    if (!senderOptions.isNullOrEmpty()) reasons += "sender_options"
    if (isOutboundCard) reasons += "outward"
    return reasons
}

/**
 * Dual-digest submission state for an outbound approval (U1-V4): `draft_sha256` binds the original canonical
 * body and `approved_text_sha256` binds the final displayed body (edited text when present, else canonical).
 * Both digests use LF-normalized UTF-8 SHA-256 through [OutboundDraftHash.sha256Hex]. Editing clears any prior
 * submission state so stale revision/text/digest values can never approve.
 */
data class OutboundApprovalSubmission(
    val cardRevision: String? = null,
    val canonicalText: String? = null,
    val displayedText: String? = null,
    val submittedRevision: String? = null,
    val submittedText: String? = null,
    val draftSha256: String? = null,
    val approvedTextSha256: String? = null,
) {
    /** Expected original-body digest for this card. */
    val canonicalDraftSha256: String? get() = canonicalText?.let(OutboundDraftHash::sha256Hex)

    /** Expected approved-body digest for the currently displayed text. */
    val displayApprovedSha256: String? get() = displayedText?.let(OutboundDraftHash::sha256Hex)

    /** A successful edit replaces the displayed text and clears the previous submission's state. */
    fun afterEdit(editedText: String): OutboundApprovalSubmission = copy(
        displayedText = editedText,
        submittedRevision = null,
        submittedText = null,
        draftSha256 = null,
        approvedTextSha256 = null,
    )

    /** Records one submission; an empty revision or digest counts as missing. */
    fun submit(
        revision: String?,
        submittedText: String?,
        draftDigest: String?,
        approvedDigest: String?,
    ): OutboundApprovalSubmission = copy(
        submittedRevision = revision?.takeIf(String::isNotEmpty),
        submittedText = submittedText,
        draftSha256 = draftDigest?.takeIf(String::isNotEmpty),
        approvedTextSha256 = approvedDigest?.takeIf(String::isNotEmpty),
    )

    /** Ordered fail-closed submission refusals (revision, text, draft digest, approved digest). */
    val refusalReasons: List<String>
        get() {
            val reasons = mutableListOf<String>()
            when {
                submittedRevision == null -> reasons += "revision_missing"
                submittedRevision == "unknown" -> reasons += "revision_unknown"
                submittedRevision != cardRevision -> reasons += "revision_stale"
            }
            when {
                submittedText == null -> reasons += "text_missing"
                submittedText != displayedText -> reasons += "text_mismatch"
            }
            when {
                draftSha256 == null -> reasons += "draft_hash_missing"
                draftSha256 != canonicalDraftSha256 -> reasons += "draft_hash_mismatch"
            }
            when {
                approvedTextSha256 == null -> reasons += "approved_hash_missing"
                approvedTextSha256 != displayApprovedSha256 -> reasons += "approved_hash_mismatch"
            }
            return reasons
        }

    /** True only when both digests are present and bind the submitted, displayed and applied body. */
    val hashBound: Boolean
        get() {
            val canonical = canonicalText ?: return false
            val displayed = displayedText ?: return false
            val submitted = submittedText ?: return false
            val draft = draftSha256 ?: return false
            val approved = approvedTextSha256 ?: return false
            val displayedSha = OutboundDraftHash.sha256Hex(displayed)
            return draft == OutboundDraftHash.sha256Hex(canonical) &&
                approved == displayedSha &&
                OutboundDraftHash.sha256Hex(submitted) == displayedSha
        }
}

private val OutboundEveryoneLabels: Set<String> = setOf(
    "all",
    "everyone",
    "\u6240\u6709\u4EBA",
    "\u5168\u4F53\u6210\u5458",
    "\u5168\u54E1",
)

private val OutboundBodyEveryoneTag = Regex("(?i)<at\\b[^>]*\\ball\\b")

/**
 * Everyone-mention guard mirroring the server (`sender_guard.go` / larkgate card context, U1-V6): 20 or more
 * mentioned labels, an exact `all`/`everyone`/CJK all-members label, a label ending in `(all)`, `...` or the
 * ellipsis rune, or a raw `<at ... all ...>` tag in any supplied body.
 */
fun outboundMentionsEveryone(mentions: Iterable<String>, bodies: Iterable<String?> = emptyList()): Boolean {
    val labels = mentions.toList()
    if (labels.size >= 20) return true
    if (bodies.any { body -> !body.isNullOrEmpty() && OutboundBodyEveryoneTag.containsMatchIn(body) }) return true
    for (raw in labels) {
        val lowered = raw.trim().lowercase().trimStart('@')
        if (lowered in OutboundEveryoneLabels ||
            lowered.endsWith("(all)") ||
            lowered.endsWith("...") ||
            lowered.endsWith("\u2026")) return true
    }
    return false
}

/** Everyone-mention guard over one card's mentions plus its canonical and displayed bodies (U1-V6). */
fun Interaction.outboundMentionsEveryone(displayedText: String? = null): Boolean {
    val summary = outboundPreviewSummary()
    val rawMentions = messagePreview?.mentions.orEmpty().map { it.trim() }.filter { it.isNotEmpty() }
    if (rawMentions.isEmpty() && summary.mentions.isNotEmpty()) {
        return outboundMentionsEveryone(summary.mentions, listOf(summary.body, messagePreview?.body, displayedText))
    }
    return outboundMentionsEveryone(rawMentions, listOf(summary.body, messagePreview?.body, displayedText))
}
