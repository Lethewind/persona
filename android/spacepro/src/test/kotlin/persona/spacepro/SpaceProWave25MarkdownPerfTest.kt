package persona.spacepro

import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SpatialBottomPinTracker
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.ui.ASYNC_DIFF_HIGHLIGHT_THRESHOLD_CHARS
import persona.spacepro.ui.ASYNC_INLINE_FORMAT_THRESHOLD_CHARS
import persona.spacepro.ui.ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS
import persona.spacepro.ui.BoundedMemoryLru
import persona.spacepro.ui.FormattedMarkdownBlock
import persona.spacepro.ui.MAX_WARM_PLACEHOLDER_CHARS
import persona.spacepro.ui.SpatialConversationChunkMemo
import persona.spacepro.ui.SpatialDiffLineKind
import persona.spacepro.ui.SpatialLinkSanitizer
import persona.spacepro.ui.SpatialMarkdownBlock
import persona.spacepro.ui.SpatialMarkdownChunker
import persona.spacepro.ui.SpatialMarkdownParser
import persona.spacepro.ui.SpatialPalette
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.ui.SpatialTableAlignment
import persona.spacepro.ui.TimelineListItem
import persona.spacepro.ui.TranscriptRowTextStabilizer
import persona.spacepro.ui.classifySpatialDiffLine
import persona.spacepro.ui.clearSpatialDiffCodeCacheForTest
import persona.spacepro.ui.estimateInlineFormatChars
import persona.spacepro.ui.flattenTimelineItems
import persona.spacepro.ui.formatSpatialDiffCode
import persona.spacepro.ui.formatSpatialDiffCodeCached
import persona.spacepro.ui.formatSpatialInlineMarkdown
import persona.spacepro.ui.formatSpatialInlineMarkdownCached
import persona.spacepro.ui.formatSpatialMarkdownBlocks
import persona.spacepro.ui.formatSpatialMarkdownBlocksCached
import persona.spacepro.ui.formatWarmPlaceholderText
import persona.spacepro.ui.peekFormattedMarkdownBlocksCached
import persona.spacepro.ui.peekSpatialDiffCodeCached
import persona.spacepro.ui.plainFallbackMarkdownBlocks
import persona.spacepro.ui.spatialDiffCacheSizeForTest
import persona.spacepro.ui.spatialFormattedBlocksCacheSizeForTest
import persona.spacepro.ui.spatialInlineCacheSizeForTest
import persona.spacepro.ui.spatialMarkdownCacheEpoch
import persona.spacepro.ui.warmLargeMarkdownBatch
import java.util.concurrent.Callable
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlin.random.Random

/**
 * Pure-JVM property, oracle equivalence, mid-operation & contended-lock cancellation,
 * shared-epoch & exhaustive nested-cache sweeps, forward-only raw segmentation,
 * atomic mixed-budget admission, unified table policy, O(n) rejected-URL scanning,
 * SHA-256 collision invalidation, and bottom-pin scroll tracker tests for Wave 25.
 */
class SpaceProWave25MarkdownPerfTest {

    /** Independent reference oracle preserving the exact original `replace/split` semantics. */
    private fun referenceFormatDiffCode(code: String, palette: SpatialPalette): AnnotatedString = buildAnnotatedString {
        val lines = code.replace("\r\n", "\n").split('\n')
        val addBg = palette.positiveText.copy(alpha = if (palette.isDark) 0.16f else 0.11f)
        val delBg = palette.dangerAccent.copy(alpha = if (palette.isDark) 0.16f else 0.10f)
        lines.forEachIndexed { idx, line ->
            val startIdx = length
            append(line)
            val style = when (classifySpatialDiffLine(line)) {
                SpatialDiffLineKind.Added -> SpanStyle(color = palette.positiveText, background = addBg)
                SpatialDiffLineKind.Removed -> SpanStyle(color = palette.dangerAccent, background = delBg)
                SpatialDiffLineKind.Hunk -> SpanStyle(color = palette.accent, fontWeight = FontWeight.SemiBold)
                SpatialDiffLineKind.FileHeader -> SpanStyle(color = palette.codeHeaderInk, fontWeight = FontWeight.SemiBold)
                SpatialDiffLineKind.Context -> SpanStyle(color = palette.codeInk)
            }
            if (length > startIdx) {
                addStyle(style, startIdx, length)
            }
            if (idx < lines.lastIndex) append('\n')
        }
    }

    @Test
    fun zeroCopyDiffFormatterMatchesReferenceOracleAcrossEdgeCasesAndFuzzInputs() {
        val edgeCases = listOf(
            "",
            "\n",
            "\r\n",
            "\r",
            "\r\n\r\n",
            "+added",
            "-removed",
            "+++ b/file.kt\r\n--- a/file.kt\r\n@@ -1,2 +1,3 @@\r\n+new line\r\n-old line\r\n context\r\n",
            "diff --git a/x b/x\nindex 123..456 100644\nnew file mode 100644\ndeleted file mode 100644\nrename from a\nrename to b\n",
            "diff --git\nindex\n+++no-space\n---no-space\n@single-at\n+\n-\n",
            "lone\rcarriage\rreturn\r\nand crlf\r",
            "deleted file mode 100644\r\nnew file mode 100755\r\nrename from old\r\nrename to new",
        )
        val prefixes = arrayOf(
            "diff --git a/f b/f",
            "index 000..111",
            "+++ b/f",
            "--- a/f",
            "new file mode 100644",
            "deleted file mode 100644",
            "rename from x",
            "rename to y",
            "@@ -10,4 +10,5 @@ fun main()",
            "+val added = 1",
            "-val removed = 0",
            "+++notHeader",
            "---notHeader",
            "@notHunk",
            " context line",
            "",
            "d",
            "i",
            "n",
            "r",
        )
        val newlines = arrayOf("\n", "\r\n", "\r")
        val rng = Random(20261225)
        val fuzzCases = List(300) {
            buildString {
                val count = rng.nextInt(0, 14)
                repeat(count) { idx ->
                    append(prefixes[rng.nextInt(prefixes.size)])
                    if (idx + 1 < count || rng.nextBoolean()) {
                        append(newlines[rng.nextInt(newlines.size)])
                    }
                }
            }
        }

        for (palette in listOf(SpatialPalettes.Light, SpatialPalettes.Dark)) {
            for (input in edgeCases + fuzzCases) {
                val expected = referenceFormatDiffCode(input, palette)
                val actual = formatSpatialDiffCode(input, palette)
                assertEquals("Text mismatch (dark=${palette.isDark})", expected.text, actual.text)
                assertEquals("Span mismatch (dark=${palette.isDark})", expected.spanStyles, actual.spanStyles)
            }
        }
    }

    @Test
    fun diffSpanCacheIsolatesPalettesPreservesRefIdentityAndRespectsBounds() {
        SpatialMarkdownParser.clearCachesForTest()
        assertEquals(0, spatialDiffCacheSizeForTest())

        val diff = buildString {
            appendLine("diff --git a/App.kt b/App.kt")
            appendLine("@@ -1,3 +1,4 @@")
            repeat(80) { idx ->
                appendLine("+val added$idx = $idx")
                appendLine("-val removed$idx = ${idx - 1}")
            }
        }
        assertTrue("Sample diff should be smaller than async threshold", diff.length < ASYNC_DIFF_HIGHLIGHT_THRESHOLD_CHARS)
        assertNull(peekSpatialDiffCodeCached(diff, SpatialPalettes.Light))

        val light1 = formatSpatialDiffCodeCached(diff, SpatialPalettes.Light)
        val light2 = formatSpatialDiffCodeCached(diff, SpatialPalettes.Light)
        assertSame("Warm diff cache must return exact same AnnotatedString ref", light1, light2)
        assertSame(light1, peekSpatialDiffCodeCached(diff, SpatialPalettes.Light))

        val dark1 = formatSpatialDiffCodeCached(diff, SpatialPalettes.Dark)
        assertNotEquals("Dark palette must not collide with Light cached diff", light1, dark1)
        assertSame(dark1, peekSpatialDiffCodeCached(diff, SpatialPalettes.Dark))
        assertEquals(2, spatialDiffCacheSizeForTest())

        repeat(200) { idx ->
            formatSpatialDiffCodeCached("@@ -$idx,1 +$idx,1 @@\n+line-$idx\n-old-$idx", SpatialPalettes.Dark)
        }
        assertTrue("Diff cache must stay bounded <= 128 entries", spatialDiffCacheSizeForTest() in 1..128)

        clearSpatialDiffCodeCacheForTest()
        assertEquals(0, spatialDiffCacheSizeForTest())
        assertNull(peekSpatialDiffCodeCached(diff, SpatialPalettes.Light))
    }

    @Test
    fun chunkedDisplayCacheReusesFinalizedRefsAndIsolatesStreamingChurn() {
        SpatialMarkdownParser.clearCachesForTest()
        val finalizedDocs = (1..12).map { idx ->
            buildString {
                appendLine("# Finalized Report $idx")
                appendLine()
                repeat(12) { p ->
                    appendLine("Paragraph $p with `code_$p` and [link](https://example.com/$idx/$p).")
                    appendLine()
                }
            }
        }
        val firstChunks = finalizedDocs.map { doc ->
            val chunks = SpatialMarkdownParser.parseAndChunkForDisplay(doc, streaming = false)
            assertEquals(SpatialMarkdownChunker.chunk(SpatialMarkdownParser.parse(doc)), chunks)
            chunks
        }
        assertEquals(12, SpatialMarkdownParser.finalizedChunkCacheSizeForTest())
        assertNotNull(SpatialMarkdownParser.peekCached(finalizedDocs.first()))
        assertNotNull(SpatialMarkdownParser.peekChunkedCached(finalizedDocs.first()))
        assertNull(SpatialMarkdownParser.peekCached("uncached-large-doc"))
        assertNull(SpatialMarkdownParser.peekChunkedCached("uncached-large-doc"))

        val streamBuilder = StringBuilder("# Streaming Reply\n\n")
        repeat(120) { token ->
            streamBuilder.append("token_$token ")
            if (token % 15 == 14) streamBuilder.append("\n\n")
            val text = streamBuilder.toString()
            val streamedChunks = SpatialMarkdownParser.parseAndChunkForDisplay(text, streaming = true)
            assertEquals(SpatialMarkdownChunker.chunk(SpatialMarkdownParser.parse(text)), streamedChunks)
        }

        assertEquals(12, SpatialMarkdownParser.finalizedChunkCacheSizeForTest())
        finalizedDocs.forEachIndexed { idx, doc ->
            assertTrue(SpatialMarkdownParser.isFinalizedChunkCachedForTest(doc))
            assertSame(
                "Finalized chunk list ref must stay identical across streaming churn",
                firstChunks[idx],
                SpatialMarkdownParser.parseAndChunkForDisplay(doc, streaming = false),
            )
        }
    }

    @Test
    fun rawDisplaySegmentationEnforcesStrictSizeBoundsPreservesFencesAndAvoidsAmplification() {
        val cap = SpatialMarkdownChunker.DEFAULT_RAW_SEGMENT_CHARS

        // 1) 1,600,000-char unbroken single line MUST cut into bounded <= cap segments in O(n), never 1 giant segment.
        val unbroken = "x".repeat(1_600_000)
        val tUnbroken = System.nanoTime()
        val unbrokenSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(unbroken, cap)
        val unbrokenMs = (System.nanoTime() - tUnbroken) / 1_000_000L
        assertTrue("1.6M unbroken line must split into >= 390 bounded segments (got ${unbrokenSegs.size})", unbrokenSegs.size >= 390)
        unbrokenSegs.forEach { seg ->
            assertTrue("Segment must strictly obey cap ($cap), was ${seg.length}", seg.length <= cap)
        }
        assertTrue("1.6M unbroken segmentation must run in O(n) (took ${unbrokenMs}ms)", unbrokenMs < 1_000L)

        // 2) Fenced 20,000-char line + closing fence + following heading MUST preserve fence state across hard cuts!
        val fencedLongLine = "```kotlin\n" + "a".repeat(20_000) + "\n```\n# AfterFence\n"
        val fencedSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(fencedLongLine, cap)
        assertTrue("Fenced 20K line must split into multiple segments", fencedSegs.size >= 5)
        fencedSegs.forEach { seg ->
            assertTrue("Fenced segment must obey cap <= $cap (was ${seg.length})", seg.length <= cap)
        }
        val lastBlocks = SpatialMarkdownParser.parse(fencedSegs.last())
        assertTrue(
            "Closing fence must close cleanly so following '# AfterFence' parses as Heading (got $lastBlocks)",
            lastBlocks.any { it is SpatialMarkdownBlock.Heading && it.text == "AfterFence" },
        )
        // Middle continuation segments must parse as CodeBlock, NOT prose Paragraph!
        val midBlocks = SpatialMarkdownParser.parse(fencedSegs[2])
        assertTrue(
            "Hard-cut continuation inside fence must remain a CodeBlock (got $midBlocks)",
            midBlocks.single() is SpatialMarkdownBlock.CodeBlock,
        )

        // 3) 4,096-char opening fence header + 2,000 short lines MUST NOT amplify memory catastrophically.
        val hugeHeaderDoc = "```" + "a".repeat(4_093) + "\n" + "x\n".repeat(2_000)
        val hugeHeaderSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(hugeHeaderDoc, cap)
        val totalOutChars = hugeHeaderSegs.sumOf { it.length }
        hugeHeaderSegs.forEach { seg ->
            assertTrue("Huge-header segment must obey cap <= $cap (was ${seg.length})", seg.length <= cap)
        }
        assertTrue(
            "Bounded synthetic fence continuation must prevent amplification (source=${hugeHeaderDoc.length}, totalOut=$totalOutChars)",
            totalOutChars <= hugeHeaderDoc.length * 2,
        )

        // 4) Long run of '~' must run in O(n) without quadratic suffix scans.
        val longTildes = "~".repeat(40_000)
        val tTilde = System.nanoTime()
        val tildeSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(longTildes, cap)
        val tildeMs = (System.nanoTime() - tTilde) / 1_000_000L
        assertTrue(tildeSegs.size >= 10)
        tildeSegs.forEach { assertTrue(it.length <= cap) }
        assertTrue("40K tilde segmentation must be linear (took ${tildeMs}ms)", tildeMs < 500L)

        // 5) Long (>16-char) fence markers MUST clamp synthetic wrappers (not drop them!) so closing fences never swallow headings.
        val longMarkerDoc = "~".repeat(17) + "\n" + "code\n".repeat(900) + "~".repeat(17) + "\n# After17Tildes\n"
        val longMarkerSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(longMarkerDoc, cap)
        assertTrue("17-tilde fenced doc must span multiple segments", longMarkerSegs.size >= 2)
        longMarkerSegs.forEach { assertTrue("Segment exceeded cap ($cap): ${it.length}", it.length <= cap) }
        val longMarkerTailBlocks = SpatialMarkdownParser.parse(longMarkerSegs.last())
        assertTrue(
            "17-tilde closing fence must close cleanly so '# After17Tildes' parses as Heading (got $longMarkerTailBlocks)",
            longMarkerTailBlocks.any { it is SpatialMarkdownBlock.Heading && it.text == "After17Tildes" },
        )
        assertFalse(
            "Heading after 17-tilde closing fence must not be swallowed inside a CodeBlock",
            longMarkerTailBlocks.filterIsInstance<SpatialMarkdownBlock.CodeBlock>().any { it.code.contains("After17Tildes") },
        )

        // 6) Alignment sweep across cap boundary: closing ``` crossing every offset MUST NEVER be split or swallow headings!
        for (pad in 0..16) {
            val prefix = "```kt\n" + "a".repeat(cap - 24 + pad) + "\n"
            val doc = prefix + "```\n# AlignedHeading$pad\n"
            val segs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(doc, cap)
            segs.forEach { assertTrue("Aligned segment exceeded cap: ${it.length}", it.length <= cap) }
            val parsedTail = segs.flatMap { SpatialMarkdownParser.parse(it) }
            assertTrue(
                "Alignment pad=$pad must preserve '# AlignedHeading$pad' as Heading (got $parsedTail)",
                parsedTail.any { it is SpatialMarkdownBlock.Heading && it.text == "AlignedHeading$pad" },
            )
        }

        // 7) Oversized closing fence lines (4,032 tildes leaving a 2-tilde tail, and 5,000 tildes) + oversized 5K opening fence!
        for (closeLen in listOf(4_032, 5_000)) {
            val doc = "~".repeat(17) + "\n" + "line\n".repeat(5) + "~".repeat(closeLen) + "\n# AfterOversizedClose$closeLen\n"
            val segs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(doc, cap)
            segs.forEach { assertTrue("Oversized-close segment exceeded cap: ${it.length}", it.length <= cap) }
            val parsedAll = segs.flatMap { SpatialMarkdownParser.parse(it) }
            assertTrue(
                "Oversized $closeLen-tilde closing fence must leave '# AfterOversizedClose$closeLen' as Heading",
                parsedAll.any { it is SpatialMarkdownBlock.Heading && it.text == "AfterOversizedClose$closeLen" },
            )
        }
        val oversizedOpenClose = "~".repeat(5_000) + "\ncode-inside\n" + "~".repeat(4_500) + "\nstill-code\n" +
            "~".repeat(5_000) + "\n# After5KOpenClose\n"
        val openCloseSegs = SpatialMarkdownChunker.splitRawIntoDisplaySegments(oversizedOpenClose, cap)
        openCloseSegs.forEach { assertTrue("5K open/close segment exceeded cap: ${it.length}", it.length <= cap) }
        val openCloseBlocks = openCloseSegs.flatMap { SpatialMarkdownParser.parse(it) }
        assertTrue(
            "5K opening/closing fence pair must close cleanly so '# After5KOpenClose' parses as Heading",
            openCloseBlocks.any { it is SpatialMarkdownBlock.Heading && it.text == "After5KOpenClose" },
        )

        // 8) Queued warm placeholder text is strictly bounded <= MAX_WARM_PLACEHOLDER_CHARS + 1.
        val placeholder = formatWarmPlaceholderText("z".repeat(800_000))
        assertEquals(MAX_WARM_PLACEHOLDER_CHARS + 1, placeholder.length)
        assertTrue(placeholder.endsWith("…"))
    }

    @Test
    fun warmCollectorStrictProgressFailedGlobalVirtualizationAtomicPreflightAndZeroRehash() = runTest {
        SpatialMarkdownParser.clearCachesForTest()

        // Helper matching production distinctUntilChanged() collector: fails if pending does not strictly change!
        suspend fun drainWithDistinctProgressCheck(
            rows: List<TranscriptRow>,
            memo: SpatialConversationChunkMemo,
            maxBatches: Int = 30,
        ): persona.spacepro.ui.TimelineFlattenResult {
            var flat = flattenTimelineItems(rows, isStreamingTail = false, finalizedMemo = memo)
            var batches = 0
            while (flat.pendingLargeFinalized.isNotEmpty()) {
                assertTrue("Warm collector exceeded $maxBatches batches", ++batches <= maxBatches)
                val beforePending = flat.pendingLargeFinalized
                warmLargeMarkdownBatch(beforePending, memo, Dispatchers.Unconfined)
                flat = flattenTimelineItems(rows, isStreamingTail = false, finalizedMemo = memo)
                assertNotEquals(
                    "Pending list must strictly progress after each warm batch (matching distinctUntilChanged())",
                    beforePending,
                    flat.pendingLargeFinalized,
                )
            }
            return flat
        }

        // 1) Two 60K-heading messages: drains with strict progress, reuses cached fallback segments on streaming ticks.
        val heading60kA = "# A\n".repeat(60_000) + "end-a"
        val heading60kB = "# B\n".repeat(60_000) + "end-b"
        val headingRows = listOf(
            TranscriptRow.MessageRow(stableId = "h-0", isUser = false, text = heading60kA),
            TranscriptRow.MessageRow(stableId = "h-1", isUser = false, text = heading60kB),
        )
        val headingMemo = SpatialConversationChunkMemo()
        val flat = drainWithDistinctProgressCheck(headingRows, headingMemo)
        assertTrue(headingMemo.totalBytesForTest() <= headingMemo.warmBudgetBytes)
        val h0Slices1 = flat.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "h-0" }
        assertTrue("Rejected older 60K-heading row must virtualize into >50 bounded segments", h0Slices1.size > 50)
        h0Slices1.forEach { s ->
            assertFalse(s.awaitingWarm)
            assertNotNull(s.segmentText)
            assertTrue(s.segmentText!!.length <= SpatialMarkdownChunker.DEFAULT_RAW_SEGMENT_CHARS)
        }
        assertEquals(1, headingMemo.fallbackSegmentCacheSizeForTest())

        // Streaming tail update on a 3rd row MUST reuse exact === cached fallback segments for unchanged rejected h-0!
        val digestsBeforeStreaming = headingMemo.digestCountForTest()
        val streamingRows = headingRows + TranscriptRow.MessageRow(stableId = "stream-tail", isUser = false, text = "streaming token 1")
        val streamFlat = flattenTimelineItems(streamingRows, isStreamingTail = true, finalizedMemo = headingMemo)
        val h0Slices2 = streamFlat.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "h-0" }
        assertEquals(h0Slices1.size, h0Slices2.size)
        h0Slices1.zip(h0Slices2).forEach { (a, b) ->
            assertSame("Unchanged rejected row must reuse exact cached segmentText ref across streaming ticks", a.segmentText, b.segmentText)
        }
        assertEquals("Same-instance streaming flatten must perform 0 new SHA-256 digests", digestsBeforeStreaming, headingMemo.digestCountForTest())

        // Re-instanced String(text.toCharArray()) (simulating untrimmed trim() or hub re-send): MUST perform 0 new SHA-256 digests!
        val reInstancedRows = listOf(
            TranscriptRow.MessageRow(stableId = "h-0", isUser = false, text = String(heading60kA.toCharArray())),
            TranscriptRow.MessageRow(stableId = "h-1", isUser = false, text = String(heading60kB.toCharArray())),
            TranscriptRow.MessageRow(stableId = "stream-tail", isUser = false, text = "streaming token 2"),
        )
        val reInstancedFlat1 = flattenTimelineItems(reInstancedRows, isStreamingTail = true, finalizedMemo = headingMemo)
        val reInstancedRows2 = listOf(
            TranscriptRow.MessageRow(stableId = "h-0", isUser = false, text = String(heading60kA.toCharArray())),
            TranscriptRow.MessageRow(stableId = "h-1", isUser = false, text = String(heading60kB.toCharArray())),
            TranscriptRow.MessageRow(stableId = "stream-tail", isUser = false, text = "streaming token 3"),
        )
        val reInstancedFlat2 = flattenTimelineItems(reInstancedRows2, isStreamingTail = true, finalizedMemo = headingMemo)
        assertEquals(
            "Re-instanced unchanged rejected rows must perform 0 new SHA-256 digests while previous frame is live",
            digestsBeforeStreaming,
            headingMemo.digestCountForTest(),
        )
        val h0Re1 = reInstancedFlat1.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "h-0" }
        val h0Re2 = reInstancedFlat2.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "h-0" }
        assertEquals(h0Slices1.size, h0Re1.size)
        assertEquals(h0Slices1.size, h0Re2.size)
        h0Slices1.zip(h0Re2).forEach { (a, b) ->
            assertSame("Re-instanced unchanged rejected row must still reuse cached segmentText refs", a.segmentText, b.segmentText)
        }

        // Simulated GC clearing WeakReferences: MUST compute at most 1 shared SHA-256 digest (not 3!) and 0 on the following flatten!
        headingMemo.clearWeakRefsForTest()
        val afterGcRows1 = listOf(
            TranscriptRow.MessageRow(stableId = "h-0", isUser = false, text = String(heading60kA.toCharArray())),
            TranscriptRow.MessageRow(stableId = "h-1", isUser = false, text = String(heading60kB.toCharArray())),
            TranscriptRow.MessageRow(stableId = "stream-tail", isUser = false, text = "streaming token 4"),
        )
        flattenTimelineItems(afterGcRows1, isStreamingTail = true, finalizedMemo = headingMemo)
        assertEquals(
            "Post-GC validation across rejectedEntries + fallbackSegments + getOrCreateFallbackSegments must compute at most 1 digest",
            digestsBeforeStreaming + 1,
            headingMemo.digestCountForTest(),
        )
        val afterGcRows2 = listOf(
            TranscriptRow.MessageRow(stableId = "h-0", isUser = false, text = String(heading60kA.toCharArray())),
            TranscriptRow.MessageRow(stableId = "h-1", isUser = false, text = String(heading60kB.toCharArray())),
            TranscriptRow.MessageRow(stableId = "stream-tail", isUser = false, text = "streaming token 5"),
        )
        flattenTimelineItems(afterGcRows2, isStreamingTail = true, finalizedMemo = headingMemo)
        assertEquals(
            "Subsequent flatten after post-GC refresh must perform 0 additional SHA-256 digests",
            digestsBeforeStreaming + 1,
            headingMemo.digestCountForTest(),
        )

        // TranscriptRowTextStabilizer preserves exact === text identity for untrimmed assistant items across streaming ticks!
        val stabilizer = TranscriptRowTextStabilizer()
        val untrimmedItem = Item(
            id = "raw-untrimmed",
            kind = "text",
            role = "assistant",
            text = "  \n# Untrimmed Heading\nBody text  \n",
        )
        val tick1 = stabilizer.stabilize(
            projectTranscriptRows(listOf(untrimmedItem, Item(id = "tail", kind = "text", role = "assistant", text = "t1")), emptyList()),
        )
        val tick2 = stabilizer.stabilize(
            projectTranscriptRows(listOf(untrimmedItem, Item(id = "tail", kind = "text", role = "assistant", text = "t1 t2")), emptyList()),
        )
        val msg1 = tick1.filterIsInstance<TranscriptRow.MessageRow>().first { it.stableId == "raw-untrimmed" }
        val msg2 = tick2.filterIsInstance<TranscriptRow.MessageRow>().first { it.stableId == "raw-untrimmed" }
        assertSame("TranscriptRowTextStabilizer must preserve exact trimmed String instance across streaming ticks", msg1.text, msg2.text)

        // 2) Failed global-cache admission MUST route through bounded segment virtualization (never 1 giant 800K item!).
        SpatialMarkdownParser.clearCachesForTest()
        val giantMultilinePara = "line-content-word ".repeat(45_000) // ~810 KB single paragraph (~3.2 MB cached in 4 MiB global cache!)
        SpatialMarkdownParser.parseAndChunkForDisplay(giantMultilinePara, streaming = false)
        assertNotNull("Giant 810K paragraph fits inside 4 MiB global cache", SpatialMarkdownParser.peekChunkedCached(giantMultilinePara))
        val mixedGiantMemo = SpatialConversationChunkMemo()
        val mixedGiantRows = listOf(
            TranscriptRow.MessageRow(stableId = "old-800k", isUser = false, text = giantMultilinePara),
            TranscriptRow.MessageRow(stableId = "new-60k", isUser = false, text = heading60kB),
        )
        val giantFlat = drainWithDistinctProgressCheck(mixedGiantRows, mixedGiantMemo)
        val oldSlices = giantFlat.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "old-800k" }
        assertTrue(
            "Failed global-cache admission must fall back to virtualized <=4 KB segments instead of 1 giant item (got ${oldSlices.size})",
            oldSlices.size >= 150,
        )
        oldSlices.forEach { s ->
            assertNull(s.blocks)
            assertFalse(s.awaitingWarm)
            assertNotNull(s.segmentText)
            assertTrue(s.segmentText!!.length <= SpatialMarkdownChunker.DEFAULT_RAW_SEGMENT_CHARS)
        }

        // 3) Mixed-budget atomic preflight: failed admission MUST evict 0 existing entries!
        val atomicMemo = SpatialConversationChunkMemo(maxEntries = 1024, maxBytes = 8L * 1024L * 1024L)
        // Fill ~6.5 MB with high-priority short rows (priority 100..299) and low-priority short rows (priority 1..20).
        val shortDoc = "Short payload text ".repeat(350) // ~6.6 KB raw -> ~26 KB AST
        val shortChunks = SpatialMarkdownParser.parseAndChunkForDisplay(shortDoc, streaming = false)
        for (p in 1..20) {
            assertTrue(atomicMemo.put("low-$p", shortDoc, shortChunks, priority = p, budgetLimitBytes = atomicMemo.maxBytes))
        }
        for (p in 100..340) {
            atomicMemo.put("high-$p", shortDoc, shortChunks, priority = p, budgetLimitBytes = atomicMemo.maxBytes)
        }
        val sizeBeforeFailedLarge = atomicMemo.sizeForTest()
        val bytesBeforeFailedLarge = atomicMemo.totalBytesForTest()
        assertTrue("Short rows should occupy > warmBudgetBytes for signed-headroom test", bytesBeforeFailedLarge > atomicMemo.warmBudgetBytes)
        // Now attempt a 1 MB large admission at priority 50 (above low-1..20, below high-100..340):
        // Even evicting ALL 20 low-priority rows (~520 KB) cannot bring totalBytes + 1 MB <= 6.29 MB -> MUST fail atomically with 0 evictions!
        val mediumLarge = "# Heading\n".repeat(12_000)
        val mediumChunks = SpatialMarkdownParser.parseAndChunkForDisplay(mediumLarge, streaming = false)
        assertFalse(
            atomicMemo.put("med-50", mediumLarge, mediumChunks, priority = 50, budgetLimitBytes = atomicMemo.warmBudgetBytes),
        )
        assertEquals("Failed atomic admission must evict 0 existing entries", sizeBeforeFailedLarge, atomicMemo.sizeForTest())
        assertEquals("Failed atomic admission must preserve exact byte accounting", bytesBeforeFailedLarge, atomicMemo.totalBytesForTest())
        assertTrue("Failed admission must record rejection", atomicMemo.isAdmissionRejected("med-50", mediumLarge))

        // 4) Two 45,000-heading messages drain cleanly within warmBudgetBytes.
        SpatialMarkdownParser.clearCachesForTest()
        val h45Memo = SpatialConversationChunkMemo()
        val h45Rows = listOf(
            TranscriptRow.MessageRow(stableId = "h45-0", isUser = false, text = "# X\n".repeat(45_000) + "0"),
            TranscriptRow.MessageRow(stableId = "h45-1", isUser = false, text = "# Y\n".repeat(45_000) + "1"),
        )
        val h45Flat = drainWithDistinctProgressCheck(h45Rows, h45Memo)
        assertTrue(h45Memo.totalBytesForTest() <= h45Memo.warmBudgetBytes)
        val h45Old = h45Flat.items.filterIsInstance<TimelineListItem.MessageSlice>().filter { it.row.stableId == "h45-0" }
        assertTrue("Rejected 45K-heading row must virtualize cleanly", h45Old.size >= 40)

        // 5) 117 KB 430-table non-admitted doc stays virtualized across bounded <=4 KB segments.
        SpatialMarkdownParser.clearCachesForTest()
        val singleTable = (1..24).joinToString("|") { "c" } + "\n" +
            (1..24).joinToString("|") { "---" } + "\n" +
            "a|\n".repeat(40)
        val doc430Tables = (1..430).joinToString("\n\n") { singleTable }
        val tableMemo = SpatialConversationChunkMemo()
        val tFlat = drainWithDistinctProgressCheck(
            listOf(TranscriptRow.MessageRow(stableId = "t-430", isUser = false, text = doc430Tables)),
            tableMemo,
        )
        val tSlices = tFlat.items.filterIsInstance<TimelineListItem.MessageSlice>()
        assertTrue("430-table non-admitted doc must virtualize into >= 25 bounded segments (got ${tSlices.size})", tSlices.size >= 25)
        tSlices.forEach { s ->
            assertFalse(s.awaitingWarm)
            assertNotNull(s.segmentText)
            assertTrue(s.segmentText!!.length <= SpatialMarkdownChunker.DEFAULT_RAW_SEGMENT_CHARS)
        }

        // 6) Cryptographic SHA-256 invalidation defeats deliberate Java String.hashCode() collisions on BOTH live-ref AND post-GC paths!
        val colliderA = "# A\n".repeat(110_000) + "Z"
        val colliderB = "# @)".repeat(110_000) + "Z"
        assertEquals(colliderA.length, colliderB.length)
        assertEquals(colliderA.hashCode(), colliderB.hashCode())
        for (clearWeakRefsBeforeCheck in listOf(false, true)) {
            SpatialMarkdownParser.clearCachesForTest()
            val colMemo = SpatialConversationChunkMemo()
            drainWithDistinctProgressCheck(listOf(TranscriptRow.MessageRow(stableId = "col-1", isUser = false, text = colliderA)), colMemo)
            assertEquals(1, colMemo.rejectedCountForTest())
            if (clearWeakRefsBeforeCheck) colMemo.clearWeakRefsForTest()
            val colFlatB1 = flattenTimelineItems(listOf(TranscriptRow.MessageRow(stableId = "col-1", isUser = false, text = colliderB)), finalizedMemo = colMemo)
            assertEquals(0, colMemo.rejectedCountForTest())
            assertEquals(1, colFlatB1.pendingLargeFinalized.size)
            drainWithDistinctProgressCheck(listOf(TranscriptRow.MessageRow(stableId = "col-1", isUser = false, text = colliderB)), colMemo)
            assertEquals(1, colMemo.sizeForTest())
        }

        // 7) 300 distinct 8,000-char rows under default 8 MiB memo: >= capacity exact === refs reused on pass 2.
        SpatialMarkdownParser.clearCachesForTest()
        val heavyMemo = SpatialConversationChunkMemo()
        val rows300Heavy = (0 until 300).map { idx ->
            TranscriptRow.MessageRow(
                stableId = "heavy-$idx",
                isUser = false,
                text = "## Note $idx\n\n" + "payload-$idx ".repeat(650),
            )
        }
        val heavyPass1 = flattenTimelineItems(rows300Heavy, isStreamingTail = false, finalizedMemo = heavyMemo)
        val cachedCapacity = heavyMemo.sizeForTest()
        assertTrue(cachedCapacity in 150..295)
        val heavyPass2 = flattenTimelineItems(rows300Heavy, isStreamingTail = false, finalizedMemo = heavyMemo)
        val pass1ByKey = heavyPass1.items.associateBy { it.key }
        var exactRefReuses = 0
        heavyPass2.items.forEach { item2 ->
            val slice2 = item2 as TimelineListItem.MessageSlice
            val slice1 = pass1ByKey[item2.key] as? TimelineListItem.MessageSlice
            if (slice1 != null && slice1.blocks != null && slice1.blocks === slice2.blocks) exactRefReuses++
        }
        assertTrue("Priority-protected memo must reuse >= $cachedCapacity exact refs (reused=$exactRefReuses)", exactRefReuses >= cachedCapacity)

        // 8) 70 ordinary 29 KB reports drain with strict progress & replacing with short text frees memory cleanly.
        SpatialMarkdownParser.clearCachesForTest()
        val reportMemo = SpatialConversationChunkMemo()
        val reports70 = (0 until 70).map { idx ->
            val body = buildString {
                appendLine("# Report $idx")
                appendLine()
                repeat(400) { p ->
                    appendLine("Paragraph $p of report $idx with `code_${idx}_$p` and operational summary details.")
                    appendLine()
                }
            }
            TranscriptRow.MessageRow(stableId = "rep-$idx", isUser = false, text = body)
        }
        drainWithDistinctProgressCheck(reports70, reportMemo)
        assertTrue(reportMemo.totalBytesForTest() <= reportMemo.warmBudgetBytes)
        val bytesBeforeReplace = reportMemo.totalBytesForTest()
        val replacedShort = (0 until 70).map { idx ->
            TranscriptRow.MessageRow(stableId = "rep-$idx", isUser = false, text = "Short replacement $idx")
        }
        flattenTimelineItems(replacedShort, isStreamingTail = false, finalizedMemo = reportMemo)
        assertTrue(reportMemo.totalBytesForTest() < bytesBeforeReplace / 20L)
        assertEquals(0, reportMemo.rejectedCountForTest())
    }

    @Test
    fun contendedLockCancellationAndExhaustiveCallbackSweepsLeaveZeroStaleEntries() = runTest {
        SpatialMarkdownParser.clearCachesForTest()

        // 1) Demonstrably BLOCKED contended 2-thread publication-lock cancellation + shared epoch check.
        val lru = BoundedMemoryLru<String, String>(maxEntries = 16, maxBytes = 64L * 1024L)
        val gen = lru.currentGeneration()
        val startEpoch = spatialMarkdownCacheEpoch.get()
        val lockAcquiredByA = CountDownLatch(1)
        val releaseA = CountDownLatch(1)
        val bEntered = CountDownLatch(1)
        val bThreadRef = AtomicReference<Thread?>(null)
        val bCancelled = AtomicBoolean(false)
        val bThrewCancellation = AtomicBoolean(false)
        val pool = Executors.newFixedThreadPool(2)
        try {
            val fA = pool.submit {
                lru.putIfGeneration("holder", "v", 32L, gen, checkActive = {
                    lockAcquiredByA.countDown()
                    assertTrue(releaseA.await(5, TimeUnit.SECONDS))
                })
            }
            assertTrue(lockAcquiredByA.await(5, TimeUnit.SECONDS))
            val fB = pool.submit {
                bThreadRef.set(Thread.currentThread())
                bEntered.countDown()
                try {
                    lru.putIfGeneration(
                        key = "contended-key",
                        value = "stale-val",
                        sizeBytes = 64L,
                        expectedGeneration = gen,
                        checkActive = { if (bCancelled.get()) throw CancellationException("cancelled while blocked") },
                        sharedEpoch = spatialMarkdownCacheEpoch,
                        expectedEpoch = startEpoch,
                    )
                } catch (_: CancellationException) {
                    bThrewCancellation.set(true)
                }
            }
            assertTrue(bEntered.await(5, TimeUnit.SECONDS))
            val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
            while (bThreadRef.get()?.state != Thread.State.BLOCKED && System.nanoTime() < deadline) {
                Thread.yield()
            }
            assertEquals(Thread.State.BLOCKED, bThreadRef.get()?.state)
            bCancelled.set(true)
            releaseA.countDown()
            fA.get(5, TimeUnit.SECONDS)
            fB.get(5, TimeUnit.SECONDS)
            assertTrue(bThrewCancellation.get())
            assertNull(lru.get("contended-key"))
        } finally {
            releaseA.countDown()
            pool.shutdownNow()
        }

        // Shared atomic epoch rejects stale put even if local LRU generation was captured AFTER clearCachesForTest!
        val epochBeforeClear = spatialMarkdownCacheEpoch.get()
        SpatialMarkdownParser.clearCachesForTest()
        val freshLruGen = lru.currentGeneration()
        assertFalse(
            "Shared epoch mismatch must reject publication even when local LRU gen matches",
            lru.putIfGeneration("epoch-stale", "v", 32L, freshLruGen, sharedEpoch = spatialMarkdownCacheEpoch, expectedEpoch = epochBeforeClear),
        )
        assertNull(lru.get("epoch-stale"))

        // 2) Exhaustive dynamic callback sweep (EVERY callback 1..N through publication!) across finalized, streaming, and formatted paths.
        val sweepDoc = buildString {
            repeat(80) { idx ->
                appendLine("Block $idx paragraph with [Link](https://example.com/$idx) and **bold**.")
                appendLine()
            }
            append("active tail")
        }

        // Streaming full sweep:
        SpatialMarkdownParser.clearCachesForTest()
        val totalStreamCallbacks = AtomicInteger(0)
        SpatialMarkdownParser.parseAndChunkForDisplay(sweepDoc, streaming = true) { totalStreamCallbacks.incrementAndGet() }
        assertTrue(totalStreamCallbacks.get() >= 6)
        for (triggerAt in 1..totalStreamCallbacks.get()) {
            SpatialMarkdownParser.clearCachesForTest()
            val c = AtomicInteger(0)
            SpatialMarkdownParser.parseAndChunkForDisplay(sweepDoc, streaming = true) {
                if (c.incrementAndGet() == triggerAt) SpatialMarkdownParser.clearCachesForTest()
            }
            assertEquals("streamingPrefixCount must be 0 at #$triggerAt", 0, SpatialMarkdownParser.streamingPrefixCountForTest())
            assertEquals("streamingCache must be 0 at #$triggerAt", 0, SpatialMarkdownParser.streamingCacheSizeForTest())
            assertEquals("streamingChunkCache must be 0 at #$triggerAt", 0, SpatialMarkdownParser.streamingChunkCacheSizeForTest())
        }

        // Finalized full sweep:
        SpatialMarkdownParser.clearCachesForTest()
        val totalFinCallbacks = AtomicInteger(0)
        SpatialMarkdownParser.parseAndChunkForDisplay(sweepDoc, streaming = false) { totalFinCallbacks.incrementAndGet() }
        assertTrue(totalFinCallbacks.get() >= 6)
        for (triggerAt in 1..totalFinCallbacks.get()) {
            SpatialMarkdownParser.clearCachesForTest()
            val c = AtomicInteger(0)
            SpatialMarkdownParser.parseAndChunkForDisplay(sweepDoc, streaming = false) {
                if (c.incrementAndGet() == triggerAt) SpatialMarkdownParser.clearCachesForTest()
            }
            assertEquals("parsedCache must be 0 at #$triggerAt", 0, SpatialMarkdownParser.finalizedCacheSizeForTest())
            assertEquals("finalizedChunkCache must be 0 at #$triggerAt", 0, SpatialMarkdownParser.finalizedChunkCacheSizeForTest())
        }

        // Formatted-blocks full sweep:
        val fmtBlocks = SpatialMarkdownParser.parse("## Title\n\nCheck **bold** and https://example.com/ok.\n\n- item 1\n- item 2")
        SpatialMarkdownParser.clearCachesForTest()
        val totalFmtCallbacks = AtomicInteger(0)
        formatSpatialMarkdownBlocksCached(
            fmtBlocks,
            SpatialPalettes.Dark.inlineCodeBg,
            SpatialPalettes.Dark.inlineCodeInk,
            SpatialPalettes.Dark.accent,
        ) { totalFmtCallbacks.incrementAndGet() }
        assertTrue(totalFmtCallbacks.get() >= 6)
        for (triggerAt in 1..totalFmtCallbacks.get()) {
            SpatialMarkdownParser.clearCachesForTest()
            val c = AtomicInteger(0)
            formatSpatialMarkdownBlocksCached(
                fmtBlocks,
                SpatialPalettes.Dark.inlineCodeBg,
                SpatialPalettes.Dark.inlineCodeInk,
                SpatialPalettes.Dark.accent,
            ) {
                if (c.incrementAndGet() == triggerAt) SpatialMarkdownParser.clearCachesForTest()
            }
            assertEquals("formattedBlocksCache must be 0 at #$triggerAt", 0, spatialFormattedBlocksCacheSizeForTest())
            assertEquals("inlineSpanCache must be 0 at #$triggerAt", 0, spatialInlineCacheSizeForTest())
            assertEquals("linkExtractCache must be 0 at #$triggerAt", 0, SpatialLinkSanitizer.linkCacheSizeForTest())
        }
    }

    @Test
    fun unifiedTablePolicyCancellableTableScansLinearRejectedUrlsAndBottomPinTracker() {
        SpatialMarkdownParser.clearCachesForTest()

        // 1) 2M whitespace chars & 2M-char second field trigger periodic cooperative cancellation inside splitTableRowBounded!
        val wsBomb = " ".repeat(2_000_000)
        val wsChecks = AtomicInteger(0)
        var wsCancelled = false
        try {
            SpatialMarkdownParser.splitTableRowBounded(wsBomb, maxCells = 2) {
                if (wsChecks.incrementAndGet() >= 5) throw CancellationException("ws cancel")
            }
        } catch (_: CancellationException) {
            wsCancelled = true
        }
        assertTrue("2M whitespace row must cancel cooperatively", wsCancelled)
        assertEquals(5, wsChecks.get())

        val wideFieldBomb = "a|" + "b".repeat(2_000_000)
        val fieldChecks = AtomicInteger(0)
        var fieldCancelled = false
        try {
            SpatialMarkdownParser.splitTableRowBounded(wideFieldBomb, maxCells = 2) {
                if (fieldChecks.incrementAndGet() >= 8) throw CancellationException("wide field cancel")
            }
        } catch (_: CancellationException) {
            fieldCancelled = true
        }
        assertTrue("2M-char second table field must cancel cooperatively during pipe scan", fieldCancelled)
        assertEquals(8, fieldChecks.get())

        // 2) 200,000-cell row bounded to 2 cells fast + 20-col header-inclusive 1,000-cell cap.
        val giantRow = "v1|v2" + "|x".repeat(200_000)
        assertEquals(listOf("v1", "v2"), SpatialMarkdownParser.splitTableRowBounded(giantRow, maxCells = 2))
        val tallHeader = (1..20).joinToString("|") { "c$it" }
        val tallSep = (1..20).joinToString("|") { "---" }
        val tallTableDoc = buildString {
            appendLine(tallHeader)
            appendLine(tallSep)
            repeat(400) { r -> appendLine("r$r|") }
        }
        val parsedTable = SpatialMarkdownParser.parseCached(tallTableDoc).filterIsInstance<SpatialMarkdownBlock.Table>().single()
        assertEquals(20, parsedTable.headers.size)
        assertEquals(49, parsedTable.rows.size) // 20 + 49*20 = 1000 cells total including headers!

        // 3) Unified table policy across parser, formatter, and fallback: >24 columns becomes Paragraph everywhere!
        val col25Doc = (1..25).joinToString("|") { "c$it" } + "\n" +
            (1..25).joinToString("|") { "---" } + "\n" +
            (1..25).joinToString("|") { "v$it" }
        val parsed25 = SpatialMarkdownParser.parse(col25Doc)
        assertTrue("25-col Markdown must parse as Paragraph", parsed25.single() is SpatialMarkdownBlock.Paragraph)

        val synthetic25 = SpatialMarkdownBlock.Table(
            headers = List(25) { "h$it" },
            alignments = List(25) { SpatialTableAlignment.Left },
            rows = listOf(List(25) { "v$it" }),
        )
        assertTrue("Fallback must project 25-col table consistently as Paragraph", plainFallbackMarkdownBlocks(listOf(synthetic25)).single() is FormattedMarkdownBlock.Paragraph)
        assertTrue(
            "Formatter must project 25-col table consistently as Paragraph",
            formatSpatialMarkdownBlocks(
                listOf(synthetic25),
                SpatialPalettes.Dark.inlineCodeBg,
                SpatialPalettes.Dark.inlineCodeInk,
                SpatialPalettes.Dark.accent,
            ).single() is FormattedMarkdownBlock.Paragraph,
        )

        // 4) Repeated rejected-URL `https://x/` at 80,000 chars must run in O(n) with zero quadratic explosion!
        val repeatedUrls = "https://x/".repeat(8_000) // 80,000 chars
        val urlCheckCounter = AtomicInteger(0)
        val tUrlStart = System.nanoTime()
        val urlFormatted = formatSpatialInlineMarkdown(
            text = repeatedUrls,
            codeBg = SpatialPalettes.Dark.inlineCodeBg,
            codeInk = SpatialPalettes.Dark.inlineCodeInk,
            linkInk = SpatialPalettes.Dark.accent,
        ) { urlCheckCounter.incrementAndGet() }
        val urlMs = (System.nanoTime() - tUrlStart) / 1_000_000L
        assertEquals(repeatedUrls, urlFormatted.text)
        assertTrue("80K repeated https://x/ must run in O(n) (checks=${urlCheckCounter.get()}, ${urlMs}ms)", urlCheckCounter.get() < 5_000 && urlMs < 500L)

        // 5) Repeated `[` followed by `]()` + 12K trailing `)` URL must run in linear time & cancel cleanly.
        val repeatedBrackets = "[".repeat(12_000) + "a]()"
        assertEquals(
            repeatedBrackets,
            formatSpatialInlineMarkdown(
                repeatedBrackets,
                SpatialPalettes.Dark.inlineCodeBg,
                SpatialPalettes.Dark.inlineCodeInk,
                SpatialPalettes.Dark.accent,
            ).text,
        )
        val trailingParensUrl = "https://example.com/a(1)" + ")".repeat(12_000)
        assertEquals("https://example.com/a(1)", trailingParensUrl.substring(0, SpatialLinkSanitizer.findBareUrlEnd(trailingParensUrl, 0)))

        // 6) Real SpatialBottomPinTracker transitions (empty->30->scroll to 12, and non-tail expansion).
        val sessionKey = SessionKey("m1", "s1")
        val tracker = SpatialBottomPinTracker(initialPinned = true)
        assertTrue(tracker.onScrollStateSample(isScrollInProgress = false, isNearBottom = SpatialFollowBottomPolicy.isNearBottom(0, null)))
        val tInitial = ScrollTailFingerprint(sessionKey, itemCount = 30, tailLength = 12, tailId = "msg-29", tailRevision = 0)
        assertTrue(SpatialFollowBottomPolicy.shouldAutoScroll(tracker.stickToBottom, previous = null, current = tInitial))
        val nearAt12 = SpatialFollowBottomPolicy.isNearBottom(totalCount = 30, lastVisibleIndex = 12)
        assertFalse(tracker.onScrollStateSample(isScrollInProgress = true, isNearBottom = nearAt12))
        assertFalse(tracker.onScrollStateSample(isScrollInProgress = false, isNearBottom = nearAt12))
        val tAfterNewMsg = ScrollTailFingerprint(sessionKey, itemCount = 31, tailLength = 15, tailId = "msg-30", tailRevision = 0)
        assertFalse(SpatialFollowBottomPolicy.shouldAutoScroll(tracker.stickToBottom, previous = tInitial, current = tAfterNewMsg))
        // Re-pin at bottom, then non-tail expansion advances tailRevision while tailId/count/length stay identical:
        assertTrue(tracker.onScrollStateSample(isScrollInProgress = false, isNearBottom = true))
        val beforeNonTail = ScrollTailFingerprint(sessionKey, itemCount = 31, tailLength = 2, tailId = "user-ok", tailRevision = 2)
        val afterNonTail = ScrollTailFingerprint(sessionKey, itemCount = 31, tailLength = 2, tailId = "user-ok", tailRevision = 4)
        assertTrue(tracker.onScrollStateSample(isScrollInProgress = false, isNearBottom = false))
        assertTrue(SpatialFollowBottomPolicy.shouldAutoScroll(tracker.stickToBottom, previous = beforeNonTail, current = afterNonTail))

        // 7) Formatted blocks cache ref reuse & Light/Dark isolation.
        SpatialMarkdownParser.clearCachesForTest()
        val smallBlocks = SpatialMarkdownParser.parse("## Hello\n\nCheck `code` and https://example.com.")
        assertTrue(estimateInlineFormatChars(listOf(SpatialMarkdownBlock.Paragraph("x".repeat(ASYNC_INLINE_FORMAT_THRESHOLD_CHARS)))) >= ASYNC_INLINE_FORMAT_THRESHOLD_CHARS)
        val fmtLight1 = formatSpatialMarkdownBlocksCached(smallBlocks, SpatialPalettes.Light.inlineCodeBg, SpatialPalettes.Light.inlineCodeInk, SpatialPalettes.Light.accent)
        val fmtLight2 = formatSpatialMarkdownBlocksCached(smallBlocks, SpatialPalettes.Light.inlineCodeBg, SpatialPalettes.Light.inlineCodeInk, SpatialPalettes.Light.accent)
        assertSame(fmtLight1, fmtLight2)
        val fmtDark = formatSpatialMarkdownBlocksCached(smallBlocks, SpatialPalettes.Dark.inlineCodeBg, SpatialPalettes.Dark.inlineCodeInk, SpatialPalettes.Dark.accent)
        assertNotEquals(fmtLight1, fmtDark)
        assertEquals(2, spatialFormattedBlocksCacheSizeForTest())
    }

    @Test
    fun cachedLinkExtractionMatchesDirectOracleAndHandlesConcurrentReaders() {
        SpatialMarkdownParser.clearCachesForTest()
        assertEquals(0, SpatialLinkSanitizer.linkCacheSizeForTest())

        assertEquals(emptyList<Any>(), SpatialLinkSanitizer.extractLinksCached("Just plain prose with no URLs"))
        assertEquals(0, SpatialLinkSanitizer.linkCacheSizeForTest())

        val samples = listOf(
            "Check [Docs](https://docs.example.com/guide) and https://status.example.com/ok.",
            "Ignore [bad](javascript:alert(1)) and keep [good](http://hub.example.com/health) plus `https://in-code.example`.",
            "Duplicate https://a.example.com and [A](https://a.example.com) and https://b.example.com/x(1).",
        )
        samples.forEach { text ->
            val expected = SpatialLinkSanitizer.extractLinks(text)
            val cached1 = SpatialLinkSanitizer.extractLinksCached(text)
            val cached2 = SpatialLinkSanitizer.extractLinksCached(text)
            assertEquals(expected, cached1)
            assertSame(cached1, cached2)
        }
        assertEquals(samples.size, SpatialLinkSanitizer.linkCacheSizeForTest())

        val largeDiff = buildString {
            appendLine("diff --git a/Big.kt b/Big.kt")
            repeat(350) { i -> appendLine("+val x$i = $i // added line") }
        }
        assertTrue(largeDiff.length >= ASYNC_DIFF_HIGHLIGHT_THRESHOLD_CHARS)
        val pool = Executors.newFixedThreadPool(4)
        try {
            val tasks = (0 until 4).map { worker ->
                Callable {
                    repeat(80) { iter ->
                        val palette = if ((worker + iter) % 2 == 0) SpatialPalettes.Dark else SpatialPalettes.Light
                        val diffRes = formatSpatialDiffCodeCached(largeDiff, palette)
                        assertEquals(largeDiff.replace("\r\n", "\n"), diffRes.text)
                        val linkRes = SpatialLinkSanitizer.extractLinksCached(samples[iter % samples.size])
                        assertEquals(SpatialLinkSanitizer.extractLinks(samples[iter % samples.size]), linkRes)
                        val chunkRes = SpatialMarkdownParser.parseAndChunkForDisplay("## Heading $worker\n\nBody $iter", streaming = iter % 2 == 0)
                        assertTrue(chunkRes.isNotEmpty())
                    }
                }
            }
            val futures = pool.invokeAll(tasks, 15L, TimeUnit.SECONDS)
            futures.forEach { future ->
                assertFalse("Concurrent Wave 25 cache worker timed out", future.isCancelled)
                future.get()
            }
        } finally {
            pool.shutdownNow()
        }
        assertFalse(SpatialMarkdownParser.isFinalizedCachedForTest("never-seen"))
    }
}
