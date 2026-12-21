package persona.spacepro

import java.io.File
import java.time.ZoneOffset
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.domain.sort.canSend
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialMachineTelemetryState
import persona.spacepro.state.SpatialQuotedReply
import persona.spacepro.state.SpatialSessionFilesTab
import persona.spacepro.state.SpatialTranscriptActionsModel
import persona.spacepro.state.SpatialTranscriptExportMeta
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialUnreadTailTracker
import persona.spacepro.state.ToolStepSummary
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.toDetachedAgentWindowSlice

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave38TranscriptActionsTest {

    private fun messageRow(
        stableId: String,
        text: String,
        isUser: Boolean = false,
        senderName: String? = null,
        timestamp: String? = null,
        fullSize: Int? = null,
        imageCount: Int = 0,
        optimisticStatus: OptimisticStatus? = null,
    ) = TranscriptRow.MessageRow(
        stableId = stableId,
        isUser = isUser,
        text = text,
        senderName = senderName,
        timestamp = timestamp,
        fullSize = fullSize,
        imageCount = imageCount,
        optimisticStatus = optimisticStatus,
    )

    @Test
    fun prepareCopyText_redactsCredentialsAndStripsTruncationCutMark() {
        val row = messageRow(
            stableId = "m1",
            text = "Call https://admin:supersecret@hub.example.test/api?token=abc123&ok=1 with Authorization: Bearer secret-jwt-xyz\n…（已截断，完整约 12.0 KB）",
            fullSize = 12_288,
        )
        val copied = SpatialTranscriptActionsModel.prepareCopyText(row)
        assertFalse(copied.contains("supersecret"))
        assertFalse(copied.contains("abc123"))
        assertFalse(copied.contains("secret-jwt-xyz"))
        assertFalse(copied.contains("已截断"))
        assertTrue(copied.contains("Bearer [redacted]"))
        assertTrue(copied.contains("hub.example.test"))
        assertTrue(copied.contains(SpatialTranscriptActionsModel.DEFAULT_TRUNCATED_NOTICE))
    }

    @Test
    fun buildQuotedReply_rejectsOptimisticAndBlank_andTruncatesSurrogateSafe() {
        assertNull(
            SpatialTranscriptActionsModel.buildQuotedReply(
                row = messageRow("opt", "Pending text", optimisticStatus = OptimisticStatus.Processing),
                speakerLabel = "Persona",
                userLabel = "You",
            ),
        )
        assertNull(
            SpatialTranscriptActionsModel.buildQuotedReply(
                row = messageRow("blank", "   \n  "),
                speakerLabel = "Persona",
                userLabel = "You",
            ),
        )

        // "line1 " is 6 chars -> place the surrogate pair right across the MAX_QUOTE_EXCERPT_CHARS - 1 cut boundary.
        val emojiTail = "a".repeat(SpatialTranscriptActionsModel.MAX_QUOTE_EXCERPT_CHARS - 8) + "\uD83D\uDE80" + "trailing"
        val quote = SpatialTranscriptActionsModel.buildQuotedReply(
            row = messageRow(
                stableId = "m-long",
                text = "line1\n\n$emojiTail",
                senderName = "Reviewer Bearer tok999",
            ),
            speakerLabel = "Persona",
            userLabel = "You",
        )
        assertNotNull(quote)
        requireNotNull(quote)
        assertTrue(quote.excerpt.length <= SpatialTranscriptActionsModel.MAX_QUOTE_EXCERPT_CHARS)
        assertTrue(quote.excerpt.endsWith("…"))
        assertFalse(quote.excerpt.endsWith("……"))
        assertFalse(Character.isHighSurrogate(quote.excerpt[quote.excerpt.length - 2]))
        assertFalse(quote.speaker.contains("tok999"))
        assertTrue(quote.speaker.contains("Bearer [redacted]"))
    }

    @Test
    fun composeQuotedDraftText_prefixesEveryLineAndPreventsDuplicateReinsertion() {
        val quote = SpatialQuotedReply(
            stableId = "q1",
            speaker = "Claude",
            excerpt = "First line\nSecond line with Bearer secret42",
        )
        val intoEmpty = SpatialTranscriptActionsModel.composeQuotedDraftText(quote, "")
        assertEquals(
            "> Claude: First line\n> Second line with Bearer [redacted]\n\n",
            intoEmpty,
        )

        val intoExisting = SpatialTranscriptActionsModel.composeQuotedDraftText(quote, "Please verify this branch.")
        assertEquals(
            "> Claude: First line\n> Second line with Bearer [redacted]\n\nPlease verify this branch.",
            intoExisting,
        )

        // Re-quoting the same message onto an already-quoted draft stays idempotent.
        assertEquals(
            intoExisting,
            SpatialTranscriptActionsModel.composeQuotedDraftText(quote, intoExisting),
        )
    }

    @Test
    fun searchableSlicesAndFindMatches_skipsOptimisticAndStepsCircularly() {
        val rows = listOf(
            messageRow("m0", "Deploying Cloud Crystal release"),
            messageRow("m-opt", "Cloud Crystal pending", optimisticStatus = OptimisticStatus.Processing),
            TranscriptRow.ToolGroupRow(
                stableId = "t1",
                steps = listOf(ToolStepSummary(id = "s1", name = "git_status", detail = "CLOUD check Bearer hide-me")),
            ),
            messageRow("m2", "Verified cloud contrast in dark mode"),
        )
        val slices = SpatialTranscriptActionsModel.searchableSlicesForRows(rows)
        assertEquals(3, slices.size)
        assertTrue(slices.none { it.stableId == "m-opt" })
        assertTrue(slices.none { it.searchableText.contains("hide-me") })

        val matches = SpatialTranscriptActionsModel.findTranscriptMatches(slices, "  cloud ")
        assertEquals(listOf(0, 2, 3), matches.map { it.rowIndex })
        assertEquals(listOf("m0", "t1", "m2"), matches.map { it.stableId })

        assertTrue(SpatialTranscriptActionsModel.findTranscriptMatches(slices, "   ").isEmpty())
        assertEquals(0, SpatialTranscriptActionsModel.nextMatchIndex(-1, 3))
        assertEquals(1, SpatialTranscriptActionsModel.nextMatchIndex(0, 3))
        assertEquals(0, SpatialTranscriptActionsModel.nextMatchIndex(2, 3))
        assertEquals(2, SpatialTranscriptActionsModel.prevMatchIndex(0, 3))
        assertEquals(1, SpatialTranscriptActionsModel.prevMatchIndex(2, 3))
        assertEquals(-1, SpatialTranscriptActionsModel.clampMatchIndex(0, 0))
    }

    @Test
    fun formatDisplayTimestamp_compactsIsoAndPreservesShortLabels() {
        assertEquals(
            "2026-12-20 16:01",
            SpatialTranscriptActionsModel.formatDisplayTimestamp("2026-12-20T16:01:28.281957Z", ZoneOffset.UTC),
        )
        assertEquals(
            "2026-12-20 08:01",
            SpatialTranscriptActionsModel.formatDisplayTimestamp("2026-12-20T16:01:28+08:00", ZoneOffset.UTC),
        )
        assertEquals("10:01", SpatialTranscriptActionsModel.formatDisplayTimestamp("10:01", ZoneOffset.UTC))
        assertNull(SpatialTranscriptActionsModel.formatDisplayTimestamp("   ", ZoneOffset.UTC))
        val systemDefaultFormatted = SpatialTranscriptActionsModel.formatDisplayTimestamp("2026-12-20T16:01:28Z")
        assertNotNull(systemDefaultFormatted)
        assertTrue(Regex("""^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$""").matches(systemDefaultFormatted!!))
    }

    @Test
    fun exportItemsMarkdown_redactsOmitsWorkStepsAndHonorsCap() {
        val items = listOf(
            Item(
                id = "u1#0",
                seq = 1,
                role = "user",
                kind = "text",
                ts = "2026-12-20T10:01:00Z",
                text = "Run check with Bearer secret1",
            ),
            Item(
                id = "w1#0",
                seq = 2,
                role = "user",
                kind = "text",
                ts = "2026-12-20T10:01:10Z",
                text = "Withdrawn prompt",
                withdrawn = true,
            ),
            Item(
                id = "t1#0",
                seq = 3,
                role = "assistant",
                kind = "tool_use",
                ts = "2026-12-20T10:01:30Z",
                toolName = "gradle_test",
                toolUseId = "tu-1",
            ),
            Item(
                id = "a1#0",
                seq = 4,
                role = "assistant",
                kind = "text",
                ts = "2026-12-20T10:02:00Z",
                text = "All green!",
            ),
            Item(
                id = "img1#0",
                seq = 5,
                role = "assistant",
                kind = "image",
                ts = "2026-12-20T10:02:05Z",
            ),
        )
        val md = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = items,
            meta = SpatialTranscriptExportMeta(
                title = "Release Check Bearer tok0",
                agent = "Persona",
                exported = "2026-12-20 10:05",
            ),
            includeWork = false,
        )
        assertTrue(md.startsWith("# Release Check Bearer [redacted]"))
        assertTrue(md.contains("## You · 2026-12-20 10:01"))
        assertTrue(md.contains("Run check with Bearer [redacted]"))
        assertFalse(md.contains("secret1"))
        assertFalse(md.contains("Withdrawn prompt"))
        // Per spec/fixtures/chat-export/README.md (work_off): tool steps are omitted.
        assertFalse(md.contains("gradle_test"))
        assertTrue(md.contains("## Persona · 2026-12-20 10:02"))
        assertTrue(md.contains("_[Image]_"))

        val capped = SpatialTranscriptActionsModel.exportItemsMarkdown(
            items = listOf(Item(id = "big#0", seq = 1, role = "assistant", kind = "text", text = "x".repeat(500))),
            meta = SpatialTranscriptExportMeta(title = "Long", agent = "Persona"),
            maxChars = 120,
        )
        assertTrue(capped.length <= 120)
        assertTrue(capped.endsWith("\n…\n"))
    }

    @Test
    fun controllerInsertQuoteIntoDraft_enforcesHubGenFencingReadOnlyGuardAndTranscriptTab() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val controller = SpatialAppController(scope)
        val writable = Session(
            machineId = "mac-1",
            sessionId = "agent-1",
            title = "PR Review",
            assistant = false,
        )
        val readOnly = Session(
            machineId = "mac-1",
            sessionId = "agent-ro",
            title = "Archived Agent",
            assistant = false,
            archived = true,
        )
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = object : MessageTransport {
                override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
                override val supportsClientOps: Boolean = true
                override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
            },
            composer = null,
            sessions = listOf(writable, readOnly),
        )
        scope.advanceUntilIdle()

        val hubGen = controller.state.value.machineTelemetry.hubGeneration
        val quote = SpatialQuotedReply(
            stableId = "r1",
            speaker = "Claude",
            excerpt = "Verify PR #42 Bearer secret-token",
        )

        // Stale hub generation is rejected cleanly.
        assertFalse(controller.insertQuoteIntoDraft(writable.key, quote, expectedHubGen = hubGen + 99L))
        assertEquals("", controller.state.value.drafts[writable.key].orEmpty())

        // Read-only session cannot receive a quoted draft.
        assertFalse(readOnly.canSend)
        assertFalse(controller.insertQuoteIntoDraft(readOnly.key, quote, expectedHubGen = hubGen))
        assertEquals("", controller.state.value.drafts[readOnly.key].orEmpty())

        // Matching hub generation prepends redacted blockquote and increments composer generation.
        val beforeGen = controller.state.value.composerGenerations[writable.key] ?: 0L
        assertTrue(controller.insertQuoteIntoDraft(writable.key, quote, expectedHubGen = hubGen))
        val afterDraft = controller.state.value.drafts[writable.key].orEmpty()
        assertEquals("> Claude: Verify PR #42 Bearer [redacted]\n\n", afterDraft)
        assertEquals(beforeGen + 1L, controller.state.value.composerGenerations[writable.key])

        // Transcript tab switches cleanly and rejects stale hub generation.
        controller.selectSessionFilesTab(writable.key, SpatialSessionFilesTab.Transcript, expectedHubGen = hubGen + 99L)
        assertNull(controller.state.value.sessionFilesBySession[writable.key])
        controller.selectSessionFilesTab(writable.key, SpatialSessionFilesTab.Transcript, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals(
            SpatialSessionFilesTab.Transcript,
            controller.state.value.sessionFilesBySession[writable.key]?.activeTab,
        )
    }

    @Test
    fun unreadTailTracker_emptyToInitialLoadEstablishesBaselineWithoutFalseUnreadCount() {
        val tracker = SpatialUnreadTailTracker()
        val key = SessionKey("m1", "s1")

        assertEquals(0, tracker.onUpdate(key, emptyList(), isPinnedToBottom = true))

        val initialRows = listOf(
            messageRow("r1", "Welcome", isUser = false),
            messageRow("r2", "Checking repo", isUser = false),
            messageRow("r3", "Ready to proceed", isUser = false),
        )
        assertEquals(0, tracker.onUpdate(key, initialRows, isPinnedToBottom = false))

        val withNewReply = initialRows + messageRow("r4", "New reply", isUser = false)
        assertEquals(1, tracker.onUpdate(key, withNewReply, isPinnedToBottom = false))
    }

    @Test
    fun detachedAgentWindowSlice_propagatesHubGeneration() {
        val slice = SpatialUiState(
            machineTelemetry = SpatialMachineTelemetryState(hubGeneration = 42L),
        ).toDetachedAgentWindowSlice(SessionKey("m1", "s1"))
        val scoped = slice.toScopedUiState()
        assertEquals(42L, scoped.machineTelemetry.hubGeneration)
    }

    @Test
    fun wave38Strings_exactTrilingualAndPlaceholderParity() {
        val requiredKeys = setOf(
            "spacepro_files_tab_transcript",
            "spacepro_chat_you_label",
            "spacepro_chat_copy_cta",
            "spacepro_chat_copied_badge",
            "spacepro_chat_quote_cta",
            "spacepro_chat_quoted_badge",
            "spacepro_chat_search_placeholder",
            "spacepro_chat_search_count",
            "spacepro_chat_search_no_matches",
            "spacepro_chat_search_prev",
            "spacepro_chat_search_next",
            "spacepro_chat_export_md_cta",
            "spacepro_chat_export_copied",
            "spacepro_chat_export_tools_summary",
        )
        val resRoot = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        ).firstOrNull(File::isDirectory)
        assertNotNull("Could not locate android/spacepro/src/main/res", resRoot)
        requireNotNull(resRoot)

        val placeholderRegex = Regex("""%\d+\$[sd]""")
        fun parseLocale(dirName: String): Map<String, String> {
            val file = File(resRoot, "$dirName/strings.xml")
            assertTrue("Missing ${file.path}", file.isFile)
            val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
            val nodes = doc.getElementsByTagName("string")
            val out = LinkedHashMap<String, String>()
            for (i in 0 until nodes.length) {
                val el = nodes.item(i) as Element
                val name = el.getAttribute("name")
                if (name in requiredKeys) {
                    out[name] = el.textContent
                }
            }
            return out
        }

        val en = parseLocale("values")
        val zh = parseLocale("values-zh")
        val ja = parseLocale("values-ja")

        assertEquals(requiredKeys, en.keys)
        assertEquals(requiredKeys, zh.keys)
        assertEquals(requiredKeys, ja.keys)

        for (key in requiredKeys) {
            val enText = en.getValue(key)
            val zhText = zh.getValue(key)
            val jaText = ja.getValue(key)
            assertTrue("Blank en value for $key", enText.isNotBlank())
            assertTrue("Blank zh value for $key", zhText.isNotBlank())
            assertTrue("Blank ja value for $key", jaText.isNotBlank())
            val enPh = placeholderRegex.findAll(enText).map { it.value }.toList()
            val zhPh = placeholderRegex.findAll(zhText).map { it.value }.toList()
            val jaPh = placeholderRegex.findAll(jaText).map { it.value }.toList()
            assertEquals("zh placeholder mismatch for $key", enPh, zhPh)
            assertEquals("ja placeholder mismatch for $key", enPh, jaPh)
        }
    }
}
