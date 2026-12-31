package persona.core.domain.answer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CoreText
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.contracts.Resolution
import persona.core.contracts.SenderOption

class OutboundPreviewTest {
    private fun quickEntries() = listOf(
        AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut,
    )

    @Test
    fun outwardWriteOnlyCardBlocksQuickAllowAndRefusesQuickEntries() {
        val card = Interaction(id = "outward-flag", kind = "permission", toolName = "custom_tool", outwardWrite = true)
        assertTrue(card.isOutboundCard)
        assertFalse(card.hasNonBlankEditableText)
        assertNull(card.messagePreview)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        assertTrue("outward" in card.outboundQuickAllowBlockReasons())
        for (entry in quickEntries()) {
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must be refused from $entry", result.allowed)
            val always = AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Always must be refused from $entry", always.allowed)
        }
        // No canonical body: the full card fails closed too.
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun editableTextOnlyCardBlocksQuickAllowAndRefusesQuickEntries() {
        val card = Interaction(id = "editable-only", kind = "permission", toolName = "lark_send", editableText = "Draft update for the team")
        assertTrue(card.hasNonBlankEditableText)
        assertTrue(card.isOutboundCard)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        for (entry in quickEntries()) {
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must be refused from $entry", result.allowed)
        }
        // Full card in the conversation still allows the canonical editable body.
        val full = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation))
        assertTrue(full.allowed)
        assertEquals(true, full.resolution?.allow)
    }

    @Test
    fun messagePreviewOnlyCardBlocksQuickAllowAndRefusesQuickEntries() {
        val card = Interaction(
            id = "preview-only", kind = "permission", toolName = "lark_send",
            messagePreview = MessagePreview(targetName = "Team", body = "Hello team"),
        )
        assertFalse(card.hasNonBlankEditableText)
        assertNotNull(card.messagePreview)
        assertTrue(card.isOutboundCard)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        for (entry in quickEntries()) {
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must be refused from $entry", result.allowed)
        }
        val full = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation))
        assertTrue(full.allowed)
        assertEquals(true, full.resolution?.allow)
    }

    @Test
    fun outwardDecisionClassCardBlocksQuickAllow() {
        val card = Interaction(id = "outward-class", kind = "permission", toolName = "lark_send", decisionClass = "outward")
        assertTrue(card.isOutboundCard)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        for (entry in quickEntries()) {
            assertFalse(
                "Allow must be refused from $entry",
                AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
            )
        }
        // Without a canonical body the full card also fails closed.
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun truncatedPreviewCarriesExplicitNoticeWithReasonAndOriginalRunes() {
        val card = Interaction(
            id = "truncated", kind = "permission", toolName = "lark_send", outwardWrite = true,
            messagePreview = MessagePreview(
                targetName = "Release chat",
                body = "part of a long message",
                truncated = true,
                truncationReason = "preview_cap",
                originalRunes = 8001,
            ),
        )
        val preview = card.outboundPreviewSummary()
        assertTrue(preview.truncated)
        assertEquals("preview_cap", preview.truncationReason)
        assertEquals(8001, preview.originalRunes)
        val notice = preview.truncationNotice
        assertNotNull("truncated preview must carry an explicit notice", notice)
        assertEquals(CoreText.Key.OutboundPreviewTruncated, notice!!.key)
        assertEquals(CoreText.of(CoreText.Key.OutboundPreviewTruncationPreviewCap), notice.args[0])
        assertEquals(8001, notice.args[1])
        assertEquals(notice, card.outboundPreviewTruncationNotice())
        assertTrue(preview.hasExplicitTruncationNotice)
        assertTrue(card.outboundQuickAllowBlockReasons().first() == "preview_truncated")
        assertTrue(preview.isOutbound)
        // A non-truncated preview carries no notice.
        val full = card.copy(messagePreview = card.messagePreview!!.copy(truncated = false, truncationReason = null))
        assertNull(full.outboundPreviewSummary().truncationNotice)
        // Truncated with a reason but no count still shows a notice.
        val partial = card.copy(messagePreview = card.messagePreview!!.copy(originalRunes = null))
        val partialNotice = partial.outboundPreviewSummary().truncationNotice
        assertNotNull(partialNotice)
        assertEquals(CoreText.Key.OutboundPreviewTruncatedGeneric, partialNotice!!.key)
    }

    @Test
    fun previewProjectionCarriesTargetSenderMentionsAttachmentsReplyAndBody() {
        val card = Interaction(
            id = "rich", kind = "permission", toolName = "lark_send", summary = "Summary is never the body",
            senderOptions = listOf(SenderOption(key = "bot:1", label = "Persona Bot", identity = "bot")),
            defaultSender = "bot:1",
            messagePreview = MessagePreview(
                targetName = "Ops room", targetId = "oc_ops", targetKind = "group",
                mentions = listOf("Alice", "Bob"),
                body = "Canonical body",
                truncated = false,
                channel = "message_send",
                subject = "Release",
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted text"),
                senderLabel = "Persona Bot", senderIdentity = "bot",
                attachments = listOf("report.pdf", "budget.xlsx"),
                editable = false,
            ),
        )
        val preview = card.outboundPreviewSummary()
        assertEquals("Ops room", preview.targetText)
        assertEquals("Ops room", preview.targetName)
        assertEquals("oc_ops", preview.targetId)
        assertEquals("group", preview.targetKind)
        assertEquals(listOf("Alice", "Bob"), preview.mentions)
        assertEquals("Persona Bot", preview.senderLabel)
        assertEquals("bot", preview.senderIdentity)
        assertEquals("Release", preview.subject)
        assertEquals("Ops: Quoted text", preview.replyPreview)
        assertEquals(listOf("report.pdf", "budget.xlsx"), preview.attachments)
        assertEquals("Canonical body", preview.body)
        assertEquals(OutboundBodySource.Preview, preview.bodySource)
        assertEquals(OutboundPreviewSource.Canonical, preview.previewSource)
        assertTrue(preview.targetVisible)
        assertTrue(preview.senderVisible)
        assertTrue(preview.mentionsVisible)
        assertTrue(preview.attachmentsVisible)
        assertTrue(preview.replyVisible)
        // Editable text is preferred as the displayed canonical body when both exist.
        val editable = card.copy(editableText = "Edited original")
        assertEquals("Edited original", editable.outboundPreviewSummary().body)
        assertEquals(OutboundBodySource.EditableText, editable.outboundPreviewSummary().bodySource)
        // A preview without a body never turns the hub summary into the body.
        val bodyless = Interaction(
            id = "no-body", kind = "permission", summary = "Only summary",
            messagePreview = MessagePreview(targetName = "Ops room"),
        )
        val bodylessPreview = bodyless.outboundPreviewSummary()
        assertNull(bodylessPreview.body)
        assertEquals(OutboundPreviewSource.Summary, bodylessPreview.previewSource)
        assertFalse(bodylessPreview.bodyAvailable)
        assertFalse(bodylessPreview.targetVisible)
    }

    @Test
    fun emptyReplyPreviewProjectionYieldsNullReplyAndNotVisible() {
        val card = Interaction(
            id = "empty-reply", kind = "permission", toolName = "lark_send", outwardWrite = true,
            messagePreview = MessagePreview(body = "Hello", replyPreview = MessagePreviewReply()),
        )
        val empty = card.outboundPreviewSummary()
        assertNull(empty.replyPreview)
        assertFalse(empty.replyVisible)
        val blanks = listOf(
            MessagePreviewReply(sender = "   ", text = "   "),
            MessagePreviewReply(sender = null, text = "   "),
            MessagePreviewReply(sender = "\t", text = null),
        )
        for (reply in blanks) {
            val summary = card.copy(messagePreview = card.messagePreview!!.copy(replyPreview = reply)).outboundPreviewSummary()
            assertNull("blank reply must have no reply preview", summary.replyPreview)
            assertFalse(summary.replyVisible)
        }
        val present = listOf(
            MessagePreviewReply(sender = "Ops", text = null),
            MessagePreviewReply(sender = null, text = "Quoted text"),
            MessagePreviewReply(sender = "Ops", text = "Quoted text"),
        )
        for (reply in present) {
            val summary = card.copy(messagePreview = card.messagePreview!!.copy(replyPreview = reply)).outboundPreviewSummary()
            assertNotNull(summary.replyPreview)
            assertTrue(summary.replyVisible)
        }
    }

    @Test
    fun previewAndEditableTextKeepEditableBodyMetadataAndDualDigestBinding() {
        val editable = "Edited outbound body"
        val card = Interaction(
            id = "both", kind = "permission", toolName = "lark_send", outwardWrite = true,
            editableText = editable,
            draftSha256 = OutboundDraftHash.sha256Hex(editable),
            messagePreview = MessagePreview(
                targetName = "Ops room", subject = "Release", body = "Server preview body",
                mentions = listOf("Alice"), attachments = listOf("report.pdf"),
                replyPreview = MessagePreviewReply(sender = "Ops", text = "Quoted original"),
                channel = "message_send",
            ),
        )
        val summary = card.outboundPreviewSummary()
        assertEquals(editable, summary.body)
        assertEquals(OutboundBodySource.EditableText, summary.bodySource)
        assertEquals("Ops room", summary.targetText)
        assertEquals("Release", summary.subject)
        assertEquals(listOf("Alice"), summary.mentions)
        assertEquals(listOf("report.pdf"), summary.attachments)
        assertEquals("Ops: Quoted original", summary.replyPreview)
        val allowed = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext())
        assertTrue(allowed.allowed)
        assertEquals(OutboundDraftHash.sha256Hex(editable), allowed.resolution?.approvedTextSha256)
        val edited = "Edited again"
        val editedResult = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = edited), AnswerContext())
        assertTrue(editedResult.allowed)
        assertEquals(edited, editedResult.resolution?.editedText)
        assertEquals(OutboundDraftHash.sha256Hex(edited), editedResult.resolution?.approvedTextSha256)
        assertEquals(card.draftSha256, OutboundDraftHash.sha256Hex(editable))
    }

    @Test
    fun alwaysAndOwnerReplyFailClosedWithoutCanonicalOutboundBody() {
        val cards = listOf(
            Interaction(
                id = "always-outward-flag", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = "lark_send", outwardWrite = true, alwaysHonored = true,
            ),
            Interaction(
                id = "always-bodyless-preview", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = "lark_send", alwaysHonored = true,
                messagePreview = MessagePreview(targetName = "Ops room"),
            ),
            Interaction(
                id = "always-blank-editable", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = "message_send", outwardWrite = true, alwaysHonored = true, editableText = "   ",
            ),
        )
        for (card in cards) {
            assertTrue(card.isOutboundCard)
            assertFalse(card.hasCanonicalOutboundBody)
            for (action in listOf(AnswerAction.Allow, AnswerAction.Always)) {
                assertFalse(
                    "$action must fail closed without a canonical body (${card.id})",
                    AnswerBuilder.build(card, action, AnswerDraft(), AnswerContext()).allowed,
                )
            }
            val proposal = card.copy(
                ownerProposal = true, approvalBatchId = "batch-1", ownerApprovalPhrases = listOf("approve"),
            )
            assertFalse(
                "OwnerReply must fail closed without a canonical body (${card.id})",
                AnswerBuilder.build(proposal, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed,
            )
        }
        // A canonical editable body still resolves Always; a non-outbound card is unaffected.
        val editable = cards[0].copy(editableText = "Draft body")
        assertTrue(AnswerBuilder.build(editable, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        val local = Interaction(
            id = "local-read", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "Read", alwaysHonored = true,
        )
        assertFalse(local.isOutboundCard)
        assertTrue(AnswerBuilder.build(local, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun whitespaceOnlyPreviewBodyIsNotCanonicalAndFailShut() {
        val card = Interaction(
            id = "whitespace-preview-body", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "lark_send", outwardWrite = true, alwaysHonored = true,
            messagePreview = MessagePreview(body = "  \n\t "),
        )
        assertFalse(card.hasCanonicalOutboundBody)
        for (action in listOf(AnswerAction.Allow, AnswerAction.Always)) {
            assertFalse(
                "$action must fail shut when message_preview.body is only whitespace",
                AnswerBuilder.build(card, action, AnswerDraft(), AnswerContext()).allowed,
            )
        }
        val proposal = card.copy(
            ownerProposal = true, approvalBatchId = "batch-1", ownerApprovalPhrases = listOf("approve"),
        )
        assertFalse(
            "OwnerReply must fail shut when message_preview.body is only whitespace",
            AnswerBuilder.build(proposal, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed,
        )
        // Blank preview body with valid editable text stays canonical through editable_text.
        val editable = card.copy(editableText = "Draft body")
        assertTrue(editable.hasCanonicalOutboundBody)
        assertTrue(AnswerBuilder.build(editable, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        assertTrue(AnswerBuilder.build(editable, AnswerAction.Always, AnswerDraft(), AnswerContext()).allowed)
        val editableProposal = editable.copy(
            ownerProposal = true, approvalBatchId = "batch-2", ownerApprovalPhrases = listOf("approve"),
        )
        assertTrue(AnswerBuilder.build(editableProposal, AnswerAction.OwnerReply, AnswerDraft(), AnswerContext()).allowed)
    }

    @Test
    fun previewAbsentWithoutEditableTextFailsClosedEvenWithRequiresReview() {
        val card = Interaction(id = "absent", kind = "permission", toolName = "mail_send", outwardWrite = true, requiresReview = true)
        val preview = card.outboundPreviewSummary()
        assertEquals(OutboundPreviewSource.Summary, preview.previewSource)
        assertFalse(preview.bodyAvailable)
        assertEquals("preview_absent", card.outboundQuickAllowBlockReasons().first())
        for (entry in listOf(AnswerEntry.Conversation) + quickEntries()) {
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Allow must fail closed at $entry when no canonical body exists", result.allowed)
        }
    }

    @Test
    fun bodyFoldGateUsesExplicitExpandState() {
        val body = (1..6).joinToString("\n") { "line $it" }
        val card = Interaction(
            id = "folded", kind = "permission", toolName = "lark_send", outwardWrite = true,
            messagePreview = MessagePreview(body = body),
        )
        val preview = card.outboundPreviewSummary()
        assertEquals(6, preview.bodyLines)
        assertTrue(preview.isBodyFolded(shownFullBody = false))
        assertFalse(preview.isBodyFolded(shownFullBody = true))
        assertTrue("body_folded" in card.outboundQuickAllowBlockReasons(shownFullBody = false))
        assertFalse("body_folded" in card.outboundQuickAllowBlockReasons(shownFullBody = true))
    }

    @Test
    fun dualDigestSubmissionDistinguishesMissingAndMismatchAndEditClearsSubmission() {
        val original = "Draft line one"
        val edited = "Draft line one edited"
        val draftDigest = OutboundDraftHash.sha256Hex(original)
        val editedDigest = OutboundDraftHash.sha256Hex(edited)
        var state = OutboundApprovalSubmission(
            cardRevision = "r2",
            canonicalText = original,
            displayedText = original,
        )
        assertEquals(
            listOf("revision_missing", "text_missing", "draft_hash_missing", "approved_hash_missing"),
            state.refusalReasons,
        )
        state = state.submit("r2", original, draftDigest, editedDigest)
        assertEquals(listOf("approved_hash_mismatch"), state.refusalReasons)
        state = state.afterEdit(edited)
        assertNull(state.submittedRevision)
        assertNull(state.submittedText)
        assertNull(state.draftSha256)
        assertNull(state.approvedTextSha256)
        assertFalse(state.hashBound)
        assertEquals(
            listOf("revision_missing", "text_missing", "draft_hash_missing", "approved_hash_missing"),
            state.refusalReasons,
        )
        state = state.submit("r2", edited, draftDigest, editedDigest)
        assertTrue(state.refusalReasons.isEmpty())
        assertTrue(state.hashBound)
        assertEquals(listOf("draft_hash_missing"), state.copy(draftSha256 = null).refusalReasons)
        assertEquals(listOf("draft_hash_mismatch"), state.copy(draftSha256 = editedDigest).refusalReasons)
        assertEquals(listOf("approved_hash_missing"), state.copy(approvedTextSha256 = null).refusalReasons)
        assertEquals(listOf("approved_hash_mismatch"), state.copy(approvedTextSha256 = draftDigest).refusalReasons)
        assertEquals(listOf("revision_stale"), state.copy(submittedRevision = "r1").refusalReasons)
        assertEquals(listOf("revision_unknown"), state.copy(submittedRevision = "unknown").refusalReasons)
        assertEquals(listOf("text_mismatch"), state.copy(submittedText = original).refusalReasons)
        val crlf = "Draft line one\r\nDraft line two\rDraft line three"
        val lf = "Draft line one\nDraft line two\nDraft line three"
        assertEquals(OutboundDraftHash.sha256Hex(lf), OutboundDraftHash.sha256Hex(crlf))
        val crlfDigest = OutboundDraftHash.sha256Hex(crlf)
        val crlfState = OutboundApprovalSubmission(cardRevision = "r2", canonicalText = crlf, displayedText = crlf)
            .submit("r2", crlf, crlfDigest, crlfDigest)
        assertTrue(crlfState.refusalReasons.isEmpty())
        assertTrue(crlfState.hashBound)
    }

    @Test
    fun blankAndWhitespaceEditableTextAndDegradedPreviewEnforceReviewFloorAcrossOutwardChannels() {
        val blank = Interaction(
            id = "blank", kind = "permission", toolName = "message_send", outwardWrite = true, editableText = "",
        )
        assertFalse(blank.hasNonBlankEditableText)
        assertFalse(blank.hasCanonicalOutboundBody)
        assertEquals(OutboundPreviewState.Absent, blank.outboundPreviewSummary().previewState)
        assertEquals(OutboundPreviewSource.Summary, blank.outboundPreviewSummary().previewSource)
        assertFalse(AnswerBuilder.build(blank, AnswerAction.Allow, AnswerDraft(), AnswerContext()).allowed)
        val blankDegraded = blank.degradeOutboundPreview()
        assertTrue(blankDegraded.requiresReview)

        val whitespace = Interaction(
            id = "whitespace", kind = "permission", toolName = "message_send", outwardWrite = true,
            editableText = "   ",
            messagePreview = MessagePreview(body = "body:message_send:120", channel = "message_send"),
        )
        assertFalse(whitespace.hasNonBlankEditableText)
        assertEquals(OutboundPreviewState.Full, whitespace.outboundPreviewSummary().previewState)
        val degradedWhitespace = whitespace.degradeOutboundPreview()
        assertNull(degradedWhitespace.messagePreview)
        assertTrue(degradedWhitespace.requiresReview)
        assertTrue(degradedWhitespace.isOutboundCard)
        assertEquals(OutboundPreviewState.Absent, degradedWhitespace.outboundPreviewSummary().previewState)
        assertEquals(OutboundPreviewSource.Summary, degradedWhitespace.outboundPreviewSummary().previewSource)
        assertFalse(degradedWhitespace.outboundPreviewSummary().bodyAvailable)
        assertFalse(
            AnswerBuilder.build(
                degradedWhitespace, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        val channelOnly = Interaction(
            id = "channel-only", kind = "permission", toolName = "lark_send", outwardWrite = false,
            messagePreview = MessagePreview(body = "Send to Ops room", channel = "message_send"),
        )
        assertTrue(channelOnly.isOutboundCard)
        val degradedChannel = channelOnly.degradeOutboundPreview()
        assertNull(degradedChannel.messagePreview)
        assertTrue(degradedChannel.requiresReview)
        assertTrue(degradedChannel.isOutboundCard)
        assertTrue(degradedChannel.blocksQuickAllow)
        assertEquals(OutboundPreviewState.Absent, degradedChannel.outboundPreviewSummary().previewState)
        assertFalse(
            AnswerBuilder.build(
                degradedChannel, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        val editable = Interaction(
            id = "editable", kind = "permission", toolName = "message_send", outwardWrite = true,
            editableText = "Draft note",
            messagePreview = MessagePreview(body = "Draft note", channel = "message_send", editable = true),
        )
        val degradedEditable = editable.degradeOutboundPreview()
        assertFalse(degradedEditable.requiresReview)
        assertTrue(degradedEditable.hasCanonicalOutboundBody)
        assertEquals(OutboundPreviewState.Absent, degradedEditable.outboundPreviewSummary().previewState)
        assertEquals(OutboundPreviewSource.Canonical, degradedEditable.outboundPreviewSummary().previewSource)
        assertTrue(degradedEditable.outboundPreviewSummary().bodyAvailable)
        assertTrue(
            AnswerBuilder.build(
                degradedEditable, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )
    }

    @Test
    fun everyoneMentionGuardCoversCjkEllipsisBodyTagAndThreshold() {
        val cjkLabels = listOf("\u6240\u6709\u4EBA", "\u5168\u4F53\u6210\u5458", "\u5168\u54E1")
        for (label in cjkLabels) assertTrue("CJK everyone label $label", outboundMentionsEveryone(listOf(label)))
        assertTrue(outboundMentionsEveryone(listOf("Alice\u2026")))
        assertTrue(outboundMentionsEveryone(listOf("Ops (all)")))
        assertTrue(outboundMentionsEveryone(listOf("Ops...")))
        assertTrue(outboundMentionsEveryone(listOf("everyone")))
        assertTrue(outboundMentionsEveryone(listOf("@All")))
        assertTrue(outboundMentionsEveryone(List(20) { "user$it" }))
        assertFalse(outboundMentionsEveryone(List(19) { "user$it" }))
        assertTrue(outboundMentionsEveryone(listOf("Alice"), listOf("<at user_id=\"all\">Everyone</at>")))
        assertFalse(outboundMentionsEveryone(listOf("Alice"), listOf("hello all")))
        val card = Interaction(
            id = "mention-tag", kind = "permission", toolName = "message_send", outwardWrite = true,
            messagePreview = MessagePreview(
                body = "<at user_id=\"all\">Everyone</at>",
                mentions = listOf("Alice"),
                channel = "message_send",
            ),
        )
        assertTrue(card.outboundMentionsEveryone())
    }

    // ---- An2: eight outward channels aligned with server proto.IsOutwardCard / proto.OutwardMessageChannel ----

    @Test
    fun allEightOutwardChannelsInToolNameMarkCardOutboundAfterNormalization() {
        val channels = listOf(
            "message_send", "larkx_send", "larkx_send_dm", "larkx_edit",
            "mail_send", "collab_send", "mcp_outward", "larkcli",
        )
        assertEquals(channels.toSet(), OutboundChannels)
        for (channel in channels) {
            for (variant in listOf(
                channel,
                "  $channel  ",
                channel.uppercase(),
                " ${channel.replaceFirstChar(Char::uppercase)} ",
            )) {
                val card = Interaction(id = "channel-$variant", kind = "permission", toolName = variant)
                assertTrue("$variant must be outward", card.isOutboundCard)
                assertTrue("$variant blocks quick allow", card.blocksQuickAllow)
                assertTrue("$variant requires full preview review", card.requiresFullPreviewReview)
                assertTrue("$variant reason outward", "outward" in card.outboundQuickAllowBlockReasons())
                assertFalse("$variant has no canonical body", card.hasCanonicalOutboundBody)
                for (entry in quickEntries()) {
                    assertFalse(
                        "$variant Allow must be refused at $entry",
                        AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                    )
                    assertFalse(
                        "$variant Always must be refused at $entry",
                        AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = entry)).allowed,
                    )
                }
                assertFalse(
                    "$variant Allow must fail closed without a canonical body",
                    AnswerBuilder.build(
                        card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
                    ).allowed,
                )
            }
        }
        // Remembered degraded channels use the same normalized predicate.
        val remembered = Interaction(id = "remembered", kind = "permission", toolName = "custom", degradedPreviewChannel = "  LARKCLI ")
        assertTrue(remembered.isOutboundCard)
        assertTrue(remembered.blocksQuickAllow)
    }

    @Test
    fun ordinaryShellAndFilePermissionCardsAreNeverOutward() {
        val ordinaryTools = listOf(
            "Bash", "Read", "Edit", "Write", "MultiEdit", "NotebookEdit", "Glob", "Grep", "bash", "read",
            "lark_send", "message_send_v2", "mail_sender", "larkcli2", "mcp_outward_read", "",
        )
        for (tool in ordinaryTools) {
            val card = Interaction(
                id = "plain-$tool", machineId = "m1", sessionId = "s1", kind = "permission",
                toolName = tool, summary = "Run ls",
            )
            assertFalse("$tool must not be outward", card.isOutboundCard)
            assertFalse("$tool must not block quick allow", card.blocksQuickAllow)
            assertFalse("$tool must not require full preview review", card.requiresFullPreviewReview)
            assertTrue("$tool has no outward reason", "outward" !in card.outboundQuickAllowBlockReasons())
            assertTrue(
                "$tool quick Allow stays available",
                AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification)).allowed,
            )
        }
        // Blank editable text on an ordinary shell card is not an edited outward draft.
        val blankEditable = Interaction(id = "plain-blank", kind = "permission", toolName = "Bash", editableText = "  \n\t ")
        assertFalse(blankEditable.hasNonBlankEditableText)
        assertFalse(blankEditable.isOutboundCard)
        assertFalse(blankEditable.blocksQuickAllow)
    }

    @Test
    fun emptyMessagePreviewObjectMarksCardOutboundAndFailsClosed() {
        val card = Interaction(
            id = "empty-preview", kind = "permission", toolName = "custom_tool", messagePreview = MessagePreview(),
        )
        assertTrue(card.isOutboundCard)
        assertTrue(card.blocksQuickAllow)
        assertTrue(card.requiresFullPreviewReview)
        assertFalse(card.hasCanonicalOutboundBody)
        assertEquals(OutboundPreviewState.Absent, card.outboundPreviewSummary().previewState)
        assertEquals(OutboundPreviewSource.Summary, card.outboundPreviewSummary().previewSource)
        assertFalse(
            AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation)).allowed,
        )
    }

    // ---- An3: server string reply_preview reaches the canonical preview projection ----

    @Test
    fun serverStringReplyPreviewDecodesIntoVisibleQuotedReply() {
        val raw = """
            {
              "id": "ix-reply-string",
              "machine_id": "m1",
              "session_id": "s1",
              "kind": "permission",
              "tool_name": "message_send",
              "outward_write": true,
              "message_preview": {
                "channel": "message_send",
                "target_name": "Ops room",
                "body": "Deploy is done.",
                "reply_preview": "Quoted original message",
                "editable": true
              }
            }
        """.trimIndent()
        val card = JsonCodec.decodeFromString<Interaction>(raw)
        assertEquals(MessagePreviewReply(text = "Quoted original message"), card.messagePreview?.replyPreview)
        val summary = card.outboundPreviewSummary()
        assertEquals("Quoted original message", summary.replyPreview)
        assertTrue(summary.replyVisible)
        assertTrue(card.isOutboundCard)
    }

    // ---- An5: edited outward cards always bind approved_text_sha256 ----

    @Test
    fun editedOutwardCardWithoutDraftSha256OrLintReportSubmitsNormalizedApprovedTextSha256() {
        val card = Interaction(
            id = "edited-no-meta", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "message_send", outwardWrite = true, editableText = "Original draft",
            messagePreview = MessagePreview(channel = "message_send", body = "Original draft", editable = true),
        )
        assertFalse(card.hasVoiceGateMetadata)
        assertTrue(card.isOutboundCard)

        // Unedited allow keeps its existing behavior: no digest is required by the server.
        val unedited = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext())
        assertTrue(unedited.allowed)
        assertNull(unedited.resolution?.approvedTextSha256)

        // Edited allow binds the LF-normalized edited text even without draft_sha256 or lint_report.
        val editedRaw = "First line\r\nSecond line\rThird line"
        val edited = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = editedRaw), AnswerContext())
        assertTrue(edited.allowed)
        assertEquals(editedRaw, edited.resolution?.editedText)
        val expected = OutboundDraftHash.sha256Hex("First line\nSecond line\nThird line")
        assertEquals(expected, edited.resolution?.approvedTextSha256)
        val editedLf = AnswerBuilder.build(
            card, AnswerAction.Allow, AnswerDraft(editedText = "First line\nSecond line\nThird line"), AnswerContext(),
        )
        assertTrue(editedLf.allowed)
        assertEquals(expected, editedLf.resolution?.approvedTextSha256)

        // A CRLF-only change is not an edit: no edited_text and no digest.
        val crlfNoop = AnswerBuilder.build(
            card.copy(editableText = "First line\r\nSecond line\rThird line"),
            AnswerAction.Allow, AnswerDraft(editedText = "First line\nSecond line\nThird line"), AnswerContext(),
        )
        assertTrue(crlfNoop.allowed)
        assertNull(crlfNoop.resolution?.editedText)
        assertNull(crlfNoop.resolution?.approvedTextSha256)

        // Editing to a blank body stays blocked and never resolves.
        for (blank in listOf("   ", "\n\t\r\n", "")) {
            val refused = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = blank), AnswerContext())
            assertFalse("blank edited body '$blank' must stay blocked", refused.allowed)
            assertNull(refused.resolution)
        }

        // No unaligned wire revision field is ever added to the resolution.
        val encoded = JsonCodec.encodeToString(Resolution.serializer(), edited.resolution!!)
        assertFalse(encoded, encoded.contains("revision"))
        assertTrue(encoded, encoded.contains("approved_text_sha256"))
    }

    @Test
    fun editedOutwardCardSubmitsDigestAcrossEveryOutwardSignal() {
        val signals = listOf(
            Interaction(id = "sig-flag", kind = "permission", toolName = "custom", outwardWrite = true, editableText = "Draft"),
            Interaction(id = "sig-tool", kind = "permission", toolName = "  LARKCLI ", editableText = "Draft"),
            Interaction(
                id = "sig-preview-channel", kind = "permission", toolName = "custom", editableText = "Draft",
                messagePreview = MessagePreview(channel = "collab_send", body = "Draft"),
            ),
            Interaction(
                id = "sig-preview-editable", kind = "permission", toolName = "custom", editableText = "Draft",
                messagePreview = MessagePreview(body = "Draft", editable = true),
            ),
            Interaction(id = "sig-decision", kind = "permission", toolName = "custom", decisionClass = "outward", editableText = "Draft"),
        )
        for (card in signals) {
            assertTrue(card.id, card.isOutboundCard)
            assertFalse(card.id, card.hasVoiceGateMetadata)
            val editedText = "  Revised\r\nbody  "
            val result = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = editedText), AnswerContext())
            assertTrue(card.id, result.allowed)
            assertEquals(card.id, editedText, result.resolution?.editedText)
            assertEquals(card.id, OutboundDraftHash.sha256Hex("  Revised\nbody  "), result.resolution?.approvedTextSha256)
        }
    }

    // ---- An7: blank body/editable are Absent (fail-closed) and degradeOutboundPreview stays fail-closed ----

    @Test
    fun whitespacePreviewBodyIsAbsentAndWhitespaceEditableFallsBackToCanonicalPreview() {
        val whitespaceBody = Interaction(
            id = "ws-body", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "message_send", outwardWrite = true,
            messagePreview = MessagePreview(channel = "message_send", body = "  \n\t "),
        )
        val bodySummary = whitespaceBody.outboundPreviewSummary()
        assertEquals(OutboundPreviewState.Absent, bodySummary.previewState)
        assertEquals(OutboundPreviewSource.Summary, bodySummary.previewSource)
        assertNull(bodySummary.body)
        assertEquals(OutboundBodySource.Absent, bodySummary.bodySource)
        assertFalse(bodySummary.bodyAvailable)
        assertEquals("preview_absent", whitespaceBody.outboundQuickAllowBlockReasons().first())
        assertFalse(
            AnswerBuilder.build(
                whitespaceBody, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        // Blank editable_text is no edited draft: the canonical message_preview body is shown and approved (U1-V3).
        val whitespaceEditable = whitespaceBody.copy(
            editableText = "   ",
            messagePreview = MessagePreview(channel = "message_send", body = "Canonical preview body", editable = false),
        )
        assertFalse(whitespaceEditable.hasNonBlankEditableText)
        val editableSummary = whitespaceEditable.outboundPreviewSummary()
        assertEquals(OutboundPreviewState.Full, editableSummary.previewState)
        assertEquals(OutboundPreviewSource.Canonical, editableSummary.previewSource)
        assertEquals("Canonical preview body", editableSummary.body)
        assertEquals(OutboundBodySource.Preview, editableSummary.bodySource)
        assertFalse(editableSummary.editable)
        assertTrue(
            AnswerBuilder.build(
                whitespaceEditable, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        // Blank editable_text with a blank preview body stays absent and fails closed.
        val bothBlank = whitespaceBody.copy(editableText = "\t \n")
        assertEquals(OutboundPreviewState.Absent, bothBlank.outboundPreviewSummary().previewState)
        assertNull(bothBlank.outboundPreviewSummary().body)
        assertEquals(OutboundBodySource.Absent, bothBlank.outboundPreviewSummary().bodySource)
        assertFalse(
            AnswerBuilder.build(
                bothBlank, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )
    }

    @Test
    fun degradeOutboundPreviewKeepsEveryOutwardCardFailClosed() {
        // Preview-only outward card without outward_write, channel or channel tool keeps its outward marker.
        val previewOnly = Interaction(
            id = "preview-only-degrade", machineId = "m1", sessionId = "s1", kind = "permission",
            toolName = "custom_tool", messagePreview = MessagePreview(targetName = "Ops", body = "Hello"),
        )
        assertTrue(previewOnly.isOutboundCard)
        val degraded = previewOnly.degradeOutboundPreview()
        assertNull(degraded.messagePreview)
        assertTrue(degraded.isOutboundCard)
        assertTrue(degraded.blocksQuickAllow)
        assertTrue(degraded.requiresReview)
        assertTrue(degraded.requiresFullPreviewReview)
        assertEquals(OutboundPreviewState.Absent, degraded.outboundPreviewSummary().previewState)
        assertEquals(OutboundPreviewSource.Summary, degraded.outboundPreviewSummary().previewSource)
        assertFalse(degraded.outboundPreviewSummary().bodyAvailable)
        assertFalse(
            AnswerBuilder.build(
                degraded, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )
        val twice = degraded.degradeOutboundPreview()
        assertTrue(twice.isOutboundCard)
        assertTrue(twice.requiresReview)

        // Tool-name channel-only card keeps its channel after degrade.
        val toolChannel = Interaction(id = "tool-channel", kind = "permission", toolName = "  LarkX_Send_DM ")
        val degradedTool = toolChannel.degradeOutboundPreview()
        assertNull(degradedTool.messagePreview)
        assertTrue(degradedTool.isOutboundCard)
        assertTrue(degradedTool.requiresReview)
        assertFalse(
            AnswerBuilder.build(
                degradedTool, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Conversation),
            ).allowed,
        )

        // Preview channel is normalized when remembered for a channel-only outward card.
        val mixedCaseChannel = Interaction(
            id = "mixed-channel", kind = "permission", toolName = "custom_tool",
            messagePreview = MessagePreview(channel = "  Message_Send ", body = "Hi"),
        )
        val degradedMixed = mixedCaseChannel.degradeOutboundPreview()
        assertEquals("message_send", degradedMixed.degradedPreviewChannel)
        assertTrue(degradedMixed.isOutboundCard)
        assertTrue(degradedMixed.requiresReview)

        // Non-outward shell card stays non-outward and gains no review floor.
        val shell = Interaction(id = "shell", kind = "permission", toolName = "Bash", summary = "Run tests")
        val degradedShell = shell.degradeOutboundPreview()
        assertFalse(degradedShell.isOutboundCard)
        assertFalse(degradedShell.requiresReview)
        assertFalse(degradedShell.blocksQuickAllow)
        assertNull(degradedShell.degradedPreviewChannel)
        assertFalse(degradedShell.degradedOutboundPreview)
        assertTrue(
            AnswerBuilder.build(
                degradedShell, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = AnswerEntry.Notification),
            ).allowed,
        )
    }
}
