package persona.spacepro.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import persona.core.domain.ShareRedact
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import persona.spacepro.R
import java.net.URI
import java.util.concurrent.atomic.AtomicLong

/**
 * Shared atomic invalidation epoch checked inside EVERY Markdown cache publication lock.
 * A single atomic read at operation entry prevents concurrent-capture races across nested LRUs.
 */
internal val spatialMarkdownCacheEpoch = AtomicLong(0L)

enum class SpatialTableAlignment { Left, Center, Right }

@Immutable
data class SpatialMarkdownLink(
    val label: String,
    val url: String,
    val host: String,
)

@Immutable
data class SpatialTaskListItem(
    val checked: Boolean,
    val text: String,
    val indentLevel: Int = 0,
)

enum class SpatialDiffLineKind { FileHeader, Hunk, Added, Removed, Context }

/** Parsed block elements for calm, scannable spatial typography in PICO OS 6 chat timelines. */
@Immutable
sealed interface SpatialMarkdownBlock {
    @Immutable
    data class Heading(val level: Int, val text: String) : SpatialMarkdownBlock
    @Immutable
    data class Paragraph(val text: String) : SpatialMarkdownBlock
    @Immutable
    data class BulletList(
        val items: List<String>,
        val indents: List<Int> = emptyList(),
    ) : SpatialMarkdownBlock
    @Immutable
    data class Checklist(val items: List<SpatialTaskListItem>) : SpatialMarkdownBlock
    @Immutable
    data class OrderedList(
        val items: List<Pair<String, String>>,
        val indents: List<Int> = emptyList(),
    ) : SpatialMarkdownBlock
    @Immutable
    data class BlockQuote(val text: String) : SpatialMarkdownBlock
    @Immutable
    data class CodeBlock(val language: String, val code: String) : SpatialMarkdownBlock
    @Immutable
    data object HorizontalRule : SpatialMarkdownBlock
    @Immutable
    data class Table(
        val headers: List<String>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<String>>,
    ) : SpatialMarkdownBlock
}

/**
 * Strictly validates external Markdown link URLs so untrusted agent/tool output can never dispatch
 * `javascript:`, `file:`, `intent:`, `content:`, `data:`, or control-character URIs.
 */
object SpatialLinkSanitizer {
    private const val TRAILING_PUNCT = ".,;:!?'\"<>]"

    fun sanitizeExternalUrl(raw: String): String? {
        val candidate = raw.trim()
        if (candidate.isEmpty() || candidate.length > 2048) return null
        if (candidate.any { it.isISOControl() || it.isWhitespace() }) return null
        val uri = runCatching { URI(candidate) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase() ?: return null
        if (scheme != "http" && scheme != "https") return null
        val host = uri.host?.trim().orEmpty()
        if (host.isEmpty()) return null
        return candidate
    }

    fun hostOf(url: String): String =
        runCatching { URI(url).host?.removePrefix("www.").orEmpty() }.getOrDefault("")

    internal fun startsWithHttpScheme(text: String, index: Int): Boolean =
        text.startsWith("https://", startIndex = index) || text.startsWith("http://", startIndex = index)

    internal fun isBareUrlStart(text: String, index: Int): Boolean {
        if (!startsWithHttpScheme(text, index)) return false
        return index == 0 || !text[index - 1].isLetterOrDigit()
    }

    /** Finds the exclusive end index of a bare `http(s)://` URL while trimming trailing prose punctuation in O(n) zero-copy. */
    internal fun findBareUrlEnd(
        text: String,
        start: Int,
        checkActive: (() -> Unit)? = null,
    ): Int {
        var end = start
        var opens = 0
        var closes = 0
        var steps = 0
        val n = text.length
        while (end < n) {
            if ((steps++ and 255) == 0) checkActive?.invoke()
            val ch = text[end]
            if (ch.isWhitespace() || ch.isISOControl() || ch == '<' || ch == '>' || ch == '"' || ch == '\'' || ch == '`') {
                break
            }
            if (ch == '(') opens++ else if (ch == ')') closes++
            end++
        }
        while (end > start) {
            if ((steps++ and 255) == 0) checkActive?.invoke()
            val last = text[end - 1]
            if (last in TRAILING_PUNCT) {
                end--
            } else if (last == ')') {
                if (closes > opens) {
                    closes--
                    end--
                } else {
                    break
                }
            } else {
                break
            }
        }
        return end
    }

    private val linkExtractCache = BoundedMemoryLru<String, List<SpatialMarkdownLink>>(
        maxEntries = 512,
        maxBytes = 1L * 1024L * 1024L,
    )

    internal fun currentLinkCacheGeneration(): Long = linkExtractCache.currentGeneration()

    internal fun clearLinkCacheForTest() {
        linkExtractCache.clear()
    }

    internal fun linkCacheSizeForTest(): Int = linkExtractCache.size()

    internal fun estimateLinksMemoryBytes(rawLength: Int, links: List<SpatialMarkdownLink>): Long {
        var bytes = rawLength.toLong() * 2L + 64L
        for (link in links) {
            bytes += 64L + (link.label.length + link.url.length + link.host.length).toLong() * 2L
        }
        return bytes.coerceAtLeast(64L)
    }

    /** Cached wrapper around [extractLinks] with an O(1) lock-free fast path for link-free strings. */
    fun extractLinksCached(text: String, checkActive: (() -> Unit)? = null): List<SpatialMarkdownLink> {
        val epoch = spatialMarkdownCacheEpoch.get()
        val gen = linkExtractCache.currentGeneration()
        return extractLinksCachedInternal(text, gen, epoch, checkActive)
    }

    internal fun extractLinksCachedInternal(
        text: String,
        expectedGen: Long,
        expectedEpoch: Long,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownLink> {
        checkActive?.invoke()
        if (!text.contains("](") && !text.contains("http://") && !text.contains("https://")) {
            return emptyList()
        }
        linkExtractCache.get(text)?.let { return it }
        val extracted = extractLinks(text, checkActive)
        checkActive?.invoke()
        val stored = if (extracted.isEmpty()) emptyList() else java.util.Collections.unmodifiableList(extracted)
        val estimatedBytes = estimateLinksMemoryBytes(text.length, stored)
        linkExtractCache.putIfGeneration(
            key = text,
            value = stored,
            sizeBytes = estimatedBytes,
            expectedGeneration = expectedGen,
            checkActive = checkActive,
            sharedEpoch = spatialMarkdownCacheEpoch,
            expectedEpoch = expectedEpoch,
        )
        return stored
    }

    /** Extracts unique safe `[label](url)` and bare `http(s)://` links in document order for 1-pinch link chips. */
    fun extractLinks(text: String, checkActive: (() -> Unit)? = null): List<SpatialMarkdownLink> {
        checkActive?.invoke()
        if (!text.contains("](") && !text.contains("http://") && !text.contains("https://")) {
            return emptyList()
        }
        val seen = LinkedHashSet<String>()
        val result = mutableListOf<SpatialMarkdownLink>()
        var i = 0
        var steps = 0
        var noMoreBacktick = false
        var noMoreBracket = false
        var noMoreParen = false
        var nextBacktickPos = -1
        var nextBracketPos = -1
        var nextParenPos = -1
        var cachedBareUrlTokenEnd = -1
        val n = text.length
        while (i < n) {
            if ((steps++ and 255) == 0) checkActive?.invoke()
            if (text[i] == '\\' && i + 1 < n) {
                i += 2
                continue
            }
            if (text[i] == '`' && !noMoreBacktick) {
                if (nextBacktickPos <= i) {
                    nextBacktickPos = text.indexOf('`', startIndex = i + 1)
                    if (nextBacktickPos < 0) noMoreBacktick = true
                }
                if (nextBacktickPos > i) {
                    i = nextBacktickPos + 1
                    continue
                }
            }
            if (text[i] == '[' && !noMoreBracket && !noMoreParen) {
                if (nextBracketPos <= i) {
                    nextBracketPos = text.indexOf(']', startIndex = i + 1)
                    if (nextBracketPos < 0) noMoreBracket = true
                }
                val closeBracket = nextBracketPos
                if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    if (nextParenPos < closeBracket + 2) {
                        nextParenPos = text.indexOf(')', startIndex = closeBracket + 2)
                        if (nextParenPos < 0) noMoreParen = true
                    }
                    val closeParen = nextParenPos
                    if (closeParen > closeBracket + 2) {
                        val rawUrlLen = closeParen - (closeBracket + 2)
                        if (rawUrlLen <= 2048) {
                            val label = text.substring(i + 1, closeBracket).trim()
                            val rawUrl = text.substring(closeBracket + 2, closeParen)
                            val safeUrl = sanitizeExternalUrl(rawUrl)
                            if (safeUrl != null && seen.add(safeUrl)) {
                                val host = hostOf(safeUrl)
                                result += SpatialMarkdownLink(
                                    label = label.ifEmpty { host.ifEmpty { safeUrl } },
                                    url = safeUrl,
                                    host = host,
                                )
                            }
                        }
                        i = closeParen + 1
                        continue
                    }
                }
            }
            if (isBareUrlStart(text, i)) {
                val urlEnd = if (i < cachedBareUrlTokenEnd) {
                    if (cachedBareUrlTokenEnd - i > 2048) {
                        i++
                        continue
                    }
                    findBareUrlEnd(text, i, checkActive)
                } else {
                    findBareUrlEnd(text, i, checkActive).also { cachedBareUrlTokenEnd = it }
                }
                if (urlEnd > i && urlEnd - i <= 2048) {
                    val rawUrl = text.substring(i, urlEnd)
                    val safeUrl = sanitizeExternalUrl(rawUrl)
                    if (safeUrl != null && seen.add(safeUrl)) {
                        val host = hostOf(safeUrl)
                        result += SpatialMarkdownLink(
                            label = host.ifEmpty { safeUrl },
                            url = safeUrl,
                            host = host,
                        )
                    }
                    i = urlEnd
                    continue
                }
            }
            i++
        }
        return result
    }
}

/**
 * Splits long parsed Markdown replies into bounded chunks so `LazyColumn` virtualizes long agent
 * reports across multiple list items without stalling a frame during scroll.
 */
object SpatialMarkdownChunker {
    const val DEFAULT_MAX_BLOCKS = 8
    const val DEFAULT_MAX_CHARS = 2_400

    fun estimateBlockChars(block: SpatialMarkdownBlock): Int = when (block) {
        is SpatialMarkdownBlock.Heading -> block.text.length + 16
        is SpatialMarkdownBlock.Paragraph -> block.text.length
        is SpatialMarkdownBlock.BulletList -> block.items.sumOf { it.length + 4 }
        is SpatialMarkdownBlock.Checklist -> block.items.sumOf { it.text.length + 8 }
        is SpatialMarkdownBlock.OrderedList -> block.items.sumOf { it.first.length + it.second.length + 4 }
        is SpatialMarkdownBlock.BlockQuote -> block.text.length + 16
        is SpatialMarkdownBlock.CodeBlock -> block.code.length + 48
        SpatialMarkdownBlock.HorizontalRule -> 16
        is SpatialMarkdownBlock.Table -> {
            block.headers.sumOf { it.length + 4 } +
                block.rows.sumOf { row -> row.sumOf { it.length + 4 } } + 64
        }
    }

    fun chunk(
        blocks: List<SpatialMarkdownBlock>,
        maxBlocksPerChunk: Int = DEFAULT_MAX_BLOCKS,
        maxCharsPerChunk: Int = DEFAULT_MAX_CHARS,
        checkActive: (() -> Unit)? = null,
    ): List<List<SpatialMarkdownBlock>> {
        checkActive?.invoke()
        if (blocks.isEmpty()) return emptyList()
        val blockCap = maxBlocksPerChunk.coerceAtLeast(1)
        val charCap = maxCharsPerChunk.coerceAtLeast(1)
        val chunks = mutableListOf<List<SpatialMarkdownBlock>>()
        var current = mutableListOf<SpatialMarkdownBlock>()
        var currentChars = 0
        blocks.forEachIndexed { idx, block ->
            if ((idx and 63) == 0) checkActive?.invoke()
            val weight = estimateBlockChars(block)
            if (current.isNotEmpty() && (current.size >= blockCap || currentChars + weight > charCap)) {
                chunks += current
                current = mutableListOf()
                currentChars = 0
            }
            current += block
            currentChars += weight
        }
        if (current.isNotEmpty()) chunks += current
        checkActive?.invoke()
        return chunks
    }

    internal const val DEFAULT_RAW_SEGMENT_CHARS = 4_096
    private const val MAX_SYNTHETIC_FENCE_MARKER_LEN = 16
    private const val MAX_SYNTHETIC_FENCE_LANG_LEN = 32

    private fun indexOfNewlineBounded(text: String, start: Int, limitExclusive: Int): Int {
        val end = minOf(text.length, limitExclusive)
        var i = start
        while (i < end) {
            if (text[i] == '\n') return i
            i++
        }
        return -1
    }

    private fun isBlankSlice(text: String, start: Int, end: Int): Boolean {
        var i = start
        while (i < end) {
            if (!text[i].isWhitespace()) return false
            i++
        }
        return true
    }

    private fun isClosingFenceSlice(text: String, start: Int, end: Int, fenceChar: Char, minLen: Int): Boolean {
        var i = start
        while (i < end && text[i].isWhitespace()) i++
        var count = 0
        while (i < end && text[i] == fenceChar) {
            count++
            i++
        }
        if (count < minLen) return false
        while (i < end) {
            if (!text[i].isWhitespace()) return false
            i++
        }
        return true
    }

    private data class OpeningFenceSliceMatch(
        val fenceChar: Char,
        val markerLen: Int,
        val lang: String,
        val markerReachedEnd: Boolean,
    )

    /** O(1)-bounded non-regex opening fence matcher returning bounded header info or null. */
    private fun matchOpeningFenceSlice(text: String, start: Int, end: Int): OpeningFenceSliceMatch? {
        var i = start
        while (i < end && text[i].isWhitespace()) i++
        if (i >= end) return null
        val ch = text[i]
        if (ch != '`' && ch != '~') return null
        var count = 0
        while (i < end && text[i] == ch) {
            count++
            i++
        }
        if (count < 3) return null
        val markerReachedEnd = (i == end)
        val langStart = i
        val langLimit = minOf(end, langStart + MAX_SYNTHETIC_FENCE_LANG_LEN)
        while (i < langLimit) {
            val c = text[i]
            if (c.isLetterOrDigit() || c == '_' || c == '+' || c == '.' || c == '#' || c == '-') i++ else break
        }
        val lang = if (i > langStart) text.substring(langStart, i) else ""
        return OpeningFenceSliceMatch(ch, count, lang, markerReachedEnd)
    }

    /**
     * Strictly forward-only O(n) raw Markdown segmenter for non-admitted / oversized messages.
     * - Guarantees EVERY emitted segment is `<= maxCharsPerSegment` (including bounded synthetic fence wrappers).
     * - Preserves open code fence state across hard cuts and long (`> 16`) fence markers so closing fences
     *   never swallow following headings.
     * - Caps synthetic continuation wrappers (`<= 48` chars) to eliminate memory amplification on huge fence headers.
     */
    internal fun splitRawIntoDisplaySegments(
        raw: String,
        maxCharsPerSegment: Int = DEFAULT_RAW_SEGMENT_CHARS,
    ): List<String> {
        val cap = maxCharsPerSegment.coerceAtLeast(512)
        if (raw.length <= cap) return listOf(raw)
        val segments = ArrayList<String>((raw.length / cap) + 2)
        val n = raw.length
        var segStart = 0
        var pos = 0
        var atLineStart = true
        var openFenceChar: Char? = null
        var openFenceLen = 0
        var openFenceSyntheticLen = 0
        var openFenceSyntheticHeader = ""
        var carryFencePrefix = ""
        var lastBlankSplit = -1
        // Streaming O(1)-state trackers for oversized opening/closing fence lines split across hard cuts:
        var inOversizedOpeningFenceLine = false
        var openingFenceCountingMarker = false
        var lineCouldBeClosingFence = false
        var lineClosingFenceCount = 0
        var lineClosingFenceTrailingWs = false

        fun clearOpenFence() {
            openFenceChar = null
            openFenceLen = 0
            openFenceSyntheticLen = 0
            openFenceSyntheticHeader = ""
            inOversizedOpeningFenceLine = false
            openingFenceCountingMarker = false
            lineCouldBeClosingFence = false
            lineClosingFenceCount = 0
            lineClosingFenceTrailingWs = false
        }

        fun setOpenFence(match: OpeningFenceSliceMatch) {
            val synLen = minOf(match.markerLen, MAX_SYNTHETIC_FENCE_MARKER_LEN)
            openFenceChar = match.fenceChar
            openFenceLen = match.markerLen
            openFenceSyntheticLen = synLen
            openFenceSyntheticHeader = match.fenceChar.toString().repeat(synLen) + match.lang
            lastBlankSplit = -1
        }

        fun advanceClosingFenceScan(start: Int, end: Int, fenceChar: Char) {
            if (!lineCouldBeClosingFence) return
            var i = start
            while (i < end) {
                val c = raw[i]
                if (!lineClosingFenceTrailingWs && lineClosingFenceCount == 0 && c.isWhitespace()) {
                    i++
                    continue
                }
                if (!lineClosingFenceTrailingWs && c == fenceChar) {
                    lineClosingFenceCount++
                    i++
                    continue
                }
                if (lineClosingFenceCount > 0 && c.isWhitespace()) {
                    lineClosingFenceTrailingWs = true
                    i++
                    continue
                }
                lineCouldBeClosingFence = false
                return
            }
        }

        fun computePayloadBudget(): Int {
            val openOverhead = if (carryFencePrefix.isNotEmpty()) carryFencePrefix.length + 1 else 0
            val closeOverhead = if (openFenceChar != null) openFenceSyntheticLen + 1 else 0
            return (cap - openOverhead - closeOverhead).coerceAtLeast(128)
        }

        fun emitSlice(
            sliceEnd: Int,
            wrapFenceClose: Boolean,
            carryNextFence: Boolean = wrapFenceClose,
        ) {
            if (sliceEnd <= segStart) return
            val rawSlice = raw.substring(segStart, sliceEnd)
            val trimmedSlice = rawSlice.trimEnd('\n', '\r')
            if (trimmedSlice.isNotBlank() || carryFencePrefix.isNotEmpty()) {
                // On the first slice of a >16-char opener (`carryFencePrefix` empty), omitting a shorter
                // 16-char synthetic closer lets the parser auto-close at EOF without injecting literal marker chars;
                // continuation slices open with the 16-char synthetic header so the 16-char closer closes them cleanly.
                val appendCloser = wrapFenceClose && openFenceChar != null &&
                    (openFenceLen <= MAX_SYNTHETIC_FENCE_MARKER_LEN || carryFencePrefix.isNotEmpty())
                val closeLen = if (appendCloser) openFenceSyntheticLen + 1 else 0
                val openLen = if (carryFencePrefix.isNotEmpty()) carryFencePrefix.length + 1 else 0
                val text = buildString(openLen + trimmedSlice.length + closeLen) {
                    if (carryFencePrefix.isNotEmpty()) {
                        append(carryFencePrefix)
                        append('\n')
                    }
                    append(trimmedSlice)
                    if (appendCloser) {
                        append('\n')
                        repeat(openFenceSyntheticLen) { append(openFenceChar) }
                    }
                }
                if (text.isNotBlank()) {
                    segments += if (text.length <= cap) text else text.substring(0, cap)
                }
            }
            carryFencePrefix = if (carryNextFence && openFenceChar != null) openFenceSyntheticHeader else ""
            segStart = sliceEnd
            lastBlankSplit = -1
        }

        while (pos < n) {
            val budget = computePayloadBudget()
            val limit = minOf(n, segStart + budget)
            val nl = indexOfNewlineBounded(raw, pos, limit)
            if (nl < 0 && limit < n) {
                // Current line does not fit within remaining payload budget of this segment.
                if (pos > segStart) {
                    // Flush accumulated complete lines FIRST (both inside and outside fences!) so the next
                    // line starts on a fresh segment at atLineStart=true with the full payload budget.
                    val inFence = openFenceChar != null
                    val splitAt = if (!inFence && lastBlankSplit > segStart) lastBlankSplit else pos
                    emitSlice(splitAt, wrapFenceClose = inFence, carryNextFence = inFence)
                    if (segStart < pos) {
                        emitSlice(pos, wrapFenceClose = inFence, carryNextFence = inFence)
                    }
                    continue
                }
                // pos == segStart: this single line exceeds the full segment payload budget -> hard-cut forward.
                var cut = limit.coerceAtLeast((pos + 1).coerceAtMost(n))
                if (atLineStart && openFenceChar == null) {
                    matchOpeningFenceSlice(raw, pos, cut)?.let { initialMatch ->
                        setOpenFence(initialMatch)
                        val adjustedLimit = minOf(n, segStart + computePayloadBudget())
                        val adjustedCut = adjustedLimit.coerceAtLeast((pos + 1).coerceAtMost(n))
                        if (adjustedCut < cut) {
                            cut = adjustedCut
                            val exactMatch = matchOpeningFenceSlice(raw, pos, cut)
                            if (exactMatch != null) {
                                setOpenFence(exactMatch)
                                openingFenceCountingMarker = exactMatch.markerReachedEnd
                            } else {
                                clearOpenFence()
                            }
                        } else {
                            openingFenceCountingMarker = initialMatch.markerReachedEnd
                        }
                        if (openFenceChar != null) {
                            inOversizedOpeningFenceLine = true
                        }
                    }
                } else if (!atLineStart && inOversizedOpeningFenceLine && openFenceChar != null) {
                    if (openingFenceCountingMarker) {
                        val fc = openFenceChar!!
                        var i = pos
                        while (i < cut && raw[i] == fc) {
                            openFenceLen++
                            i++
                        }
                        if (i < cut) openingFenceCountingMarker = false
                    }
                } else if (openFenceChar != null) {
                    if (atLineStart) {
                        lineCouldBeClosingFence = true
                        lineClosingFenceCount = 0
                        lineClosingFenceTrailingWs = false
                    }
                    advanceClosingFenceScan(pos, cut, openFenceChar!!)
                }
                val stillOpenFence = openFenceChar != null
                emitSlice(cut, wrapFenceClose = stillOpenFence, carryNextFence = stillOpenFence)
                pos = cut
                atLineStart = (cut > 0 && raw[cut - 1] == '\n')
                continue
            }

            // Entire remaining portion of this line [pos..lineEnd) fits within the segment's payload budget!
            val lineEnd = if (nl >= 0) nl else n
            val nextPos = if (nl >= 0) nl + 1 else n
            var flushAfterLine = false
            var flushWrapClose = false
            var flushCarryNext = false
            var clearFenceAfterFlush = false

            if (atLineStart) {
                if (openFenceChar != null) {
                    if (isClosingFenceSlice(raw, pos, lineEnd, openFenceChar!!, openFenceLen)) {
                        clearOpenFence()
                    }
                } else {
                    val blank = isBlankSlice(raw, pos, lineEnd)
                    if (blank) {
                        if (nextPos > segStart) lastBlankSplit = nextPos
                    } else {
                        matchOpeningFenceSlice(raw, pos, lineEnd)?.let(::setOpenFence)
                    }
                }
            } else {
                if (inOversizedOpeningFenceLine && openFenceChar != null) {
                    if (openingFenceCountingMarker) {
                        val fc = openFenceChar!!
                        var i = pos
                        while (i < lineEnd && raw[i] == fc) {
                            openFenceLen++
                            i++
                        }
                    }
                    inOversizedOpeningFenceLine = false
                    openingFenceCountingMarker = false
                    // Flush the tail of the oversized opening fence line so subsequent code lines start cleanly
                    // under carryFencePrefix without the tail's trailing fence chars closing the synthetic opener.
                    flushAfterLine = true
                    flushWrapClose = true
                    flushCarryNext = true
                } else if (openFenceChar != null && lineCouldBeClosingFence) {
                    advanceClosingFenceScan(pos, lineEnd, openFenceChar!!)
                    val closed = lineCouldBeClosingFence && lineClosingFenceCount >= openFenceLen
                    lineCouldBeClosingFence = false
                    lineClosingFenceCount = 0
                    lineClosingFenceTrailingWs = false
                    if (closed) {
                        // Close the current continuation segment right after the split closing-fence line so
                        // subsequent headings start a fresh non-fenced segment even if the tail had < 16 marker chars.
                        flushAfterLine = true
                        flushWrapClose = true
                        flushCarryNext = false
                        clearFenceAfterFlush = true
                    }
                }
            }

            pos = nextPos
            atLineStart = true
            if (flushAfterLine) {
                emitSlice(pos, wrapFenceClose = flushWrapClose, carryNextFence = flushCarryNext)
                if (clearFenceAfterFlush) {
                    clearOpenFence()
                }
            } else if (pos - segStart >= computePayloadBudget()) {
                val inFence = openFenceChar != null
                val splitAt = if (!inFence && lastBlankSplit > segStart) lastBlankSplit else pos
                emitSlice(splitAt, wrapFenceClose = inFence, carryNextFence = inFence)
                if (segStart < pos) {
                    emitSlice(pos, wrapFenceClose = inFence, carryNextFence = inFence)
                }
            }
        }

        if (segStart < n) {
            emitSlice(n, wrapFenceClose = false, carryNextFence = false)
        }
        return if (segments.isEmpty()) listOf(raw.take(cap)) else segments
    }
}

/** Pure Kotlin Markdown parser (no Android/Compose dependencies) with finalized/streaming LRU isolation. */
object SpatialMarkdownParser {
    private val headingRegex = Regex("^(#{1,6})\\s+(.+)$")
    private val taskRegex = Regex("^([ \\t]*)[-*+•]\\s+\\[([ xX])]\\s+(.+)$")
    private val bulletRegex = Regex("^([ \\t]*)[-*+•]\\s+(.+)$")
    private val orderedRegex = Regex("^([ \\t]*)(\\d+[.)])\\s+(.+)$")
    private val fenceRegex = Regex("^(`{3,}|~{3,})([A-Za-z0-9_+.#-]*).*$")
    private val hrRegex = Regex("^([-*_])(?:\\s*\\1){2,}$")
    private val tableAlignCellRegex = Regex("^:?-{3,}:?$")

    private val parsedCache = BoundedMemoryLru<String, List<SpatialMarkdownBlock>>(
        maxEntries = 256,
        maxBytes = 4L * 1024L * 1024L,
    )

    // Tiny dedicated streaming-tail memo so rapid per-token updates never evict finalized chat history.
    private val streamingCache = BoundedMemoryLru<String, List<SpatialMarkdownBlock>>(
        maxEntries = 4,
        maxBytes = 256L * 1024L,
    )

    // Finalized & streaming chunked projections so rapid streaming tokens reuse exact chunk refs for finalized rows.
    private val finalizedChunkCache = BoundedMemoryLru<String, List<List<SpatialMarkdownBlock>>>(
        maxEntries = 256,
        maxBytes = 4L * 1024L * 1024L,
    )
    private val streamingChunkCache = BoundedMemoryLru<String, List<List<SpatialMarkdownBlock>>>(
        maxEntries = 4,
        maxBytes = 256L * 1024L,
    )

    private data class StreamingPrefixState(
        val prefix: String,
        val blocks: List<SpatialMarkdownBlock>,
    )

    internal const val MAX_TABLE_COLUMNS = 24
    internal const val MAX_TABLE_ROWS = 120
    internal const val MAX_TABLE_CELLS = 1_000

    /** Strict maximum body row count for a table with [columnCount] headers so `headers + body <= MAX_TABLE_CELLS`. */
    internal fun maxTableBodyRowsFor(columnCount: Int): Int {
        if (columnCount <= 0) return 0
        val remainingCells = (MAX_TABLE_CELLS - columnCount).coerceAtLeast(0)
        return minOf(MAX_TABLE_ROWS, remainingCells / columnCount)
    }

    internal data class BoundedTableSlice(
        val headers: List<String>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<String>>,
    )

    /**
     * Single shared table policy across parsing, formatting, fallback, and rendering:
     * returns `null` when `headers.size !in 2..MAX_TABLE_COLUMNS` so >24-column tables consistently
     * degrade to bounded prose across every stage, and caps body rows to keep `headers + body <= MAX_TABLE_CELLS`.
     */
    internal fun projectBoundedTableOrNull(table: SpatialMarkdownBlock.Table): BoundedTableSlice? {
        val cols = table.headers.size
        if (cols !in 2..MAX_TABLE_COLUMNS) return null
        val maxRows = maxTableBodyRowsFor(cols)
        val alignments = if (table.alignments.size == cols) {
            table.alignments
        } else {
            List(cols) { idx -> table.alignments.getOrNull(idx) ?: SpatialTableAlignment.Left }
        }
        val rows = if (table.rows.size > maxRows || table.rows.any { it.size != cols }) {
            table.rows.take(maxRows).map { row ->
                if (row.size == cols) row else List(cols) { idx -> row.getOrNull(idx).orEmpty() }
            }
        } else {
            table.rows
        }
        return BoundedTableSlice(headers = table.headers, alignments = alignments, rows = rows)
    }

    /** Bounded prose fallback when a synthetic or parsed table violates `2..MAX_TABLE_COLUMNS`. */
    internal fun tableFallbackProse(table: SpatialMarkdownBlock.Table, maxChars: Int = 2_048): String = buildString {
        var col = 0
        for (h in table.headers) {
            if (col > 0) append(" | ")
            append(h)
            col++
            if (length >= maxChars) break
        }
        for (row in table.rows) {
            if (length >= maxChars) break
            append('\n')
            var c = 0
            for (cell in row) {
                if (c > 0) append(" | ")
                append(cell)
                c++
                if (length >= maxChars) break
            }
        }
        if (length > maxChars) setLength(maxChars)
    }

    private val streamingPrefixLock = Any()
    private val streamingPrefixes = ArrayDeque<StreamingPrefixState>(4)
    private var streamingPrefixGen = 0L
    private const val MAX_STREAMING_PREFIX_SLOTS = 4
    private const val MAX_STREAMING_PREFIX_CHARS = 256 * 1024
    private const val MAX_STREAMING_PREFIX_BYTES = 512L * 1024L

    private fun currentStreamingPrefixGen(): Long = synchronized(streamingPrefixLock) { streamingPrefixGen }

    internal fun streamingCacheSizeForTest(): Int = streamingCache.size()
    internal fun streamingChunkCacheSizeForTest(): Int = streamingChunkCache.size()

    internal fun estimateBlockMemoryBytes(block: SpatialMarkdownBlock): Long = when (block) {
        is SpatialMarkdownBlock.Heading -> 64L + block.text.length.toLong() * 2L
        is SpatialMarkdownBlock.Paragraph -> 48L + block.text.length.toLong() * 2L
        is SpatialMarkdownBlock.BulletList -> {
            var bytes = 64L + block.indents.size.toLong() * 16L
            for (item in block.items) bytes += 32L + item.length.toLong() * 2L
            bytes
        }
        is SpatialMarkdownBlock.Checklist -> {
            var bytes = 64L
            for (item in block.items) bytes += 48L + item.text.length.toLong() * 2L
            bytes
        }
        is SpatialMarkdownBlock.OrderedList -> {
            var bytes = 64L + block.indents.size.toLong() * 16L
            for (item in block.items) bytes += 48L + (item.first.length + item.second.length).toLong() * 2L
            bytes
        }
        is SpatialMarkdownBlock.BlockQuote -> 48L + block.text.length.toLong() * 2L
        is SpatialMarkdownBlock.CodeBlock -> 64L + (block.language.length + block.code.length).toLong() * 2L
        SpatialMarkdownBlock.HorizontalRule -> 24L
        is SpatialMarkdownBlock.Table -> {
            var bytes = 96L + block.alignments.size.toLong() * 8L
            for (header in block.headers) bytes += 32L + header.length.toLong() * 2L
            for (row in block.rows) {
                bytes += 40L + row.size.toLong() * 16L
                for (cell in row) bytes += cell.length.toLong() * 2L
            }
            bytes
        }
    }

    internal fun estimateBlocksMemoryBytes(rawLength: Int, blocks: List<SpatialMarkdownBlock>): Long {
        var bytes = rawLength.toLong() * 2L + 64L
        for (block in blocks) bytes += estimateBlockMemoryBytes(block)
        return bytes.coerceAtLeast(64L)
    }

    internal fun estimateChunkedBlocksMemoryBytes(rawLength: Int, chunks: List<List<SpatialMarkdownBlock>>): Long {
        var bytes = rawLength.toLong() * 2L + 64L
        for (chunk in chunks) {
            bytes += 40L
            for (block in chunk) bytes += estimateBlockMemoryBytes(block)
        }
        return bytes.coerceAtLeast(64L)
    }

    /** Non-computing cache probe for finalized documents (used to decide synchronous vs off-UI-thread parsing). */
    internal fun peekCached(raw: String): List<SpatialMarkdownBlock>? =
        if (raw.isBlank()) emptyList() else parsedCache.get(raw)

    /** Non-computing cache probe for finalized chunked projections. */
    internal fun peekChunkedCached(raw: String): List<List<SpatialMarkdownBlock>>? =
        if (raw.isBlank()) emptyList() else finalizedChunkCache.get(raw)

    fun parseCached(raw: String, checkActive: (() -> Unit)? = null): List<SpatialMarkdownBlock> {
        val epoch = spatialMarkdownCacheEpoch.get()
        val parseGen = parsedCache.currentGeneration()
        return parseCachedInternal(raw, parseGen, epoch, checkActive)
    }

    private fun parseCachedInternal(
        raw: String,
        expectedParseGen: Long,
        expectedEpoch: Long,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownBlock> {
        checkActive?.invoke()
        if (raw.isBlank()) return emptyList()
        parsedCache.get(raw)?.let { return it }
        val parsed = parse(raw, checkActive)
        checkActive?.invoke()
        val estimatedBytes = estimateBlocksMemoryBytes(raw.length, parsed)
        parsedCache.putIfGeneration(
            key = raw,
            value = parsed,
            sizeBytes = estimatedBytes,
            expectedGeneration = expectedParseGen,
            checkActive = checkActive,
            sharedEpoch = spatialMarkdownCacheEpoch,
            expectedEpoch = expectedEpoch,
        )
        return parsed
    }

    /**
     * Routes active streaming tails away from the finalized 256-entry LRU cache and incrementally reuses
     * already-parsed blocks before the last blank line outside any open code fence (`O(tail)` per token).
     */
    fun parseForDisplay(
        raw: String,
        streaming: Boolean,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownBlock> {
        val epoch = spatialMarkdownCacheEpoch.get()
        val parseGen = if (streaming) streamingCache.currentGeneration() else parsedCache.currentGeneration()
        val prefixGen = if (streaming) currentStreamingPrefixGen() else 0L
        return parseForDisplayInternal(
            raw = raw,
            streaming = streaming,
            expectedParseGen = parseGen,
            expectedPrefixGen = prefixGen,
            expectedEpoch = epoch,
            checkActive = checkActive,
        )
    }

    private fun parseForDisplayInternal(
        raw: String,
        streaming: Boolean,
        expectedParseGen: Long,
        expectedPrefixGen: Long,
        expectedEpoch: Long,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownBlock> {
        if (!streaming) return parseCachedInternal(raw, expectedParseGen, expectedEpoch, checkActive)
        checkActive?.invoke()
        if (raw.isBlank()) return emptyList()
        streamingCache.get(raw)?.let { return it }
        val parsed = parseStreamingIncremental(raw, expectedPrefixGen, expectedEpoch, checkActive)
        checkActive?.invoke()
        val estimatedBytes = estimateBlocksMemoryBytes(raw.length, parsed)
        streamingCache.putIfGeneration(
            key = raw,
            value = parsed,
            sizeBytes = estimatedBytes,
            expectedGeneration = expectedParseGen,
            checkActive = checkActive,
            sharedEpoch = spatialMarkdownCacheEpoch,
            expectedEpoch = expectedEpoch,
        )
        return parsed
    }

    /**
     * Parses and chunks [raw] into virtualized display slices while isolating finalized rows from streaming churn.
     * Captures a single shared atomic epoch up front so concurrent clears before or during execution leave 0 stale entries.
     */
    fun parseAndChunkForDisplay(
        raw: String,
        streaming: Boolean,
        checkActive: (() -> Unit)? = null,
    ): List<List<SpatialMarkdownBlock>> {
        val epoch = spatialMarkdownCacheEpoch.get()
        val targetCache = if (streaming) streamingChunkCache else finalizedChunkCache
        val chunkGen = targetCache.currentGeneration()
        val parseGen = if (streaming) streamingCache.currentGeneration() else parsedCache.currentGeneration()
        val prefixGen = if (streaming) currentStreamingPrefixGen() else 0L
        checkActive?.invoke()
        if (raw.isBlank()) return emptyList()
        targetCache.get(raw)?.let { return it }
        val parsed = parseForDisplayInternal(
            raw = raw,
            streaming = streaming,
            expectedParseGen = parseGen,
            expectedPrefixGen = prefixGen,
            expectedEpoch = epoch,
            checkActive = checkActive,
        )
        val chunks = if (parsed.isEmpty()) emptyList() else SpatialMarkdownChunker.chunk(parsed, checkActive = checkActive)
        checkActive?.invoke()
        val estimatedBytes = estimateChunkedBlocksMemoryBytes(raw.length, chunks)
        targetCache.putIfGeneration(
            key = raw,
            value = chunks,
            sizeBytes = estimatedBytes,
            expectedGeneration = chunkGen,
            checkActive = checkActive,
            sharedEpoch = spatialMarkdownCacheEpoch,
            expectedEpoch = epoch,
        )
        return chunks
    }

    private fun normalizeNewlines(raw: String): String =
        if (raw.indexOf('\r') >= 0) raw.replace("\r\n", "\n") else raw

    private fun parseStreamingIncremental(
        raw: String,
        expectedPrefixGen: Long,
        expectedEpoch: Long,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownBlock> {
        checkActive?.invoke()
        val normalized = normalizeNewlines(raw)
        val matched = synchronized(streamingPrefixLock) {
            if (streamingPrefixGen != expectedPrefixGen || spatialMarkdownCacheEpoch.get() != expectedEpoch) {
                return@synchronized null
            }
            var best: StreamingPrefixState? = null
            for (entry in streamingPrefixes) {
                if (normalized.length >= entry.prefix.length &&
                    normalized.startsWith(entry.prefix) &&
                    (best == null || entry.prefix.length > best.prefix.length)
                ) {
                    best = entry
                }
            }
            best
        }
        val basePrefixLen = matched?.prefix?.length ?: 0
        val baseBlocks = matched?.blocks.orEmpty()
        val tail = if (basePrefixLen == 0) normalized else normalized.substring(basePrefixLen)
        val relSplit = findLastFenceSafeBlankSplit(tail, checkActive)

        val stablePrefixBlocks: List<SpatialMarkdownBlock>
        val activeTail: String
        if (relSplit > 0) {
            val newlyStable = parseNormalized(tail.substring(0, relSplit), checkActive)
            stablePrefixBlocks = if (baseBlocks.isEmpty()) newlyStable else baseBlocks + newlyStable
            val newPrefixEnd = basePrefixLen + relSplit
            if (newPrefixEnd <= MAX_STREAMING_PREFIX_CHARS &&
                estimateBlocksMemoryBytes(newPrefixEnd, stablePrefixBlocks) <= MAX_STREAMING_PREFIX_BYTES
            ) {
                recordStreamingPrefix(
                    prefix = normalized.substring(0, newPrefixEnd),
                    blocks = stablePrefixBlocks,
                    expectedGen = expectedPrefixGen,
                    expectedEpoch = expectedEpoch,
                    checkActive = checkActive,
                )
            }
            activeTail = tail.substring(relSplit)
        } else {
            stablePrefixBlocks = baseBlocks
            activeTail = tail
        }

        val tailBlocks = if (activeTail.isBlank()) emptyList() else parseNormalized(activeTail, checkActive)
        return when {
            stablePrefixBlocks.isEmpty() -> tailBlocks
            tailBlocks.isEmpty() -> stablePrefixBlocks
            else -> stablePrefixBlocks + tailBlocks
        }
    }

    private fun recordStreamingPrefix(
        prefix: String,
        blocks: List<SpatialMarkdownBlock>,
        expectedGen: Long,
        expectedEpoch: Long,
        checkActive: (() -> Unit)? = null,
    ) {
        synchronized(streamingPrefixLock) {
            checkActive?.invoke()
            if (streamingPrefixGen != expectedGen || spatialMarkdownCacheEpoch.get() != expectedEpoch) return
            val existingIdx = streamingPrefixes.indexOfFirst { prefix.startsWith(it.prefix) || it.prefix == prefix }
            if (existingIdx >= 0) {
                streamingPrefixes.removeAt(existingIdx)
            } else if (streamingPrefixes.size >= MAX_STREAMING_PREFIX_SLOTS) {
                streamingPrefixes.removeFirst()
            }
            streamingPrefixes.addLast(StreamingPrefixState(prefix = prefix, blocks = blocks))
        }
    }

    /**
     * Returns the character offset right after the last blank line occurring at fence-depth 0 in [text].
     * Because every non-fenced block in [parseNormalized] terminates on a blank line, splitting at this
     * offset is strictly equivalent to full parsing: `parse(a + b) == parse(a) + parse(b)`.
     */
    internal fun findLastFenceSafeBlankSplit(text: String, checkActive: (() -> Unit)? = null): Int {
        var openFenceChar: Char? = null
        var openFenceLen = 0
        var lastSafe = 0
        var lineStart = 0
        var lineCount = 0
        val n = text.length
        while (lineStart < n) {
            if ((lineCount++ and 63) == 0) checkActive?.invoke()
            val nl = text.indexOf('\n', startIndex = lineStart)
            val lineEnd = if (nl >= 0) nl else n
            val nextStart = if (nl >= 0) nl + 1 else n
            val trimmed = text.substring(lineStart, lineEnd).trim()
            if (openFenceChar != null) {
                if (isClosingFence(trimmed, openFenceChar, openFenceLen)) {
                    openFenceChar = null
                    openFenceLen = 0
                }
            } else if (trimmed.isEmpty()) {
                if (nl >= 0) lastSafe = nextStart
            } else if (trimmed[0] == '`' || trimmed[0] == '~') {
                val fence = fenceRegex.matchEntire(trimmed)
                if (fence != null) {
                    val marker = fence.groupValues[1]
                    openFenceChar = marker[0]
                    openFenceLen = marker.length
                }
            }
            lineStart = nextStart
        }
        return lastSafe
    }

    internal fun isFinalizedCachedForTest(raw: String): Boolean = parsedCache.get(raw) != null

    internal fun finalizedCacheSizeForTest(): Int = parsedCache.size()

    internal fun streamingPrefixCountForTest(): Int = synchronized(streamingPrefixLock) { streamingPrefixes.size }

    internal fun finalizedChunkCacheSizeForTest(): Int = finalizedChunkCache.size()

    internal fun isFinalizedChunkCachedForTest(raw: String): Boolean = finalizedChunkCache.get(raw) != null

    internal fun clearCachesForTest() {
        spatialMarkdownCacheEpoch.incrementAndGet()
        parsedCache.clear()
        streamingCache.clear()
        finalizedChunkCache.clear()
        streamingChunkCache.clear()
        synchronized(streamingPrefixLock) {
            streamingPrefixGen++
            streamingPrefixes.clear()
        }
        SpatialLinkSanitizer.clearLinkCacheForTest()
        clearSpatialInlineMarkdownCacheForTest()
        clearSpatialFormattedBlocksCacheForTest()
        clearSpatialDiffCodeCacheForTest()
    }

    private fun computeIndentLevel(leadingWhitespace: String): Int {
        if (leadingWhitespace.isEmpty()) return 0
        var spaces = 0
        for (ch in leadingWhitespace) {
            spaces += if (ch == '\t') 2 else 1
        }
        return (spaces / 2).coerceIn(0, 3)
    }

    private fun isClosingFence(trimmedLine: String, fenceChar: Char, minLength: Int): Boolean {
        if (trimmedLine.length < minLength) return false
        var count = 0
        while (count < trimmedLine.length && trimmedLine[count] == fenceChar) count++
        if (count < minLength) return false
        for (idx in count until trimmedLine.length) {
            if (!trimmedLine[idx].isWhitespace()) return false
        }
        return true
    }

    private fun isBulletMarker(ch: Char): Boolean = ch == '-' || ch == '*' || ch == '+' || ch == '•'

    private fun isHrCandidate(trimmed: String): Boolean =
        trimmed.length >= 3 && (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '_')

    private fun isFenceCandidate(trimmed: String): Boolean =
        trimmed.length >= 3 && (trimmed[0] == '`' || trimmed[0] == '~')

    fun parse(raw: String, checkActive: (() -> Unit)? = null): List<SpatialMarkdownBlock> {
        checkActive?.invoke()
        if (raw.isBlank()) return emptyList()
        return parseNormalized(normalizeNewlines(raw), checkActive)
    }

    private fun parseNormalized(
        normalized: String,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialMarkdownBlock> {
        checkActive?.invoke()
        val lines = normalized.split('\n')
        val blocks = mutableListOf<SpatialMarkdownBlock>()
        var i = 0
        var outerSteps = 0

        while (i < lines.size) {
            if ((outerSteps++ and 63) == 0) checkActive?.invoke()
            val line = lines[i]
            val trimmed = line.trim()
            if (trimmed.isEmpty()) {
                i++
                continue
            }

            val firstChar = trimmed[0]

            val fence = if (isFenceCandidate(trimmed)) fenceRegex.matchEntire(trimmed) else null
            if (fence != null) {
                val fenceMarker = fence.groupValues[1]
                val fenceChar = fenceMarker[0]
                val fenceLen = fenceMarker.length
                val lang = fence.groupValues[2].trim()
                val codeLines = mutableListOf<String>()
                i++
                while (i < lines.size && !isClosingFence(lines[i].trim(), fenceChar, fenceLen)) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    codeLines += lines[i]
                    i++
                }
                if (i < lines.size) i++ // skip closing fence
                blocks += SpatialMarkdownBlock.CodeBlock(lang, codeLines.joinToString("\n"))
                continue
            }

            if (isHrCandidate(trimmed) && hrRegex.matches(trimmed)) {
                blocks += SpatialMarkdownBlock.HorizontalRule
                i++
                continue
            }

            if (i + 1 < lines.size && trimmed.contains('|') && isTableStart(trimmed, lines[i + 1].trim(), checkActive)) {
                val headers = splitTableRowBounded(trimmed, MAX_TABLE_COLUMNS, checkActive)
                val alignments = parseTableAlignments(lines[i + 1].trim(), headers.size, checkActive)
                val maxRowsForBudget = maxTableBodyRowsFor(headers.size)
                i += 2
                val rows = mutableListOf<List<String>>()
                while (i < lines.size) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    val rowTrimmed = lines[i].trim()
                    if (rowTrimmed.isEmpty() || !rowTrimmed.contains('|') || (isFenceCandidate(rowTrimmed) && fenceRegex.matches(rowTrimmed))) break
                    if (rows.size < maxRowsForBudget) {
                        val rawCells = splitTableRowBounded(rowTrimmed, headers.size, checkActive)
                        if (rawCells.isEmpty()) break
                        val normalizedRow = List(headers.size) { col -> rawCells.getOrNull(col).orEmpty() }
                        rows += normalizedRow
                    } else {
                        // Drain remaining contiguous pipe-delimited rows without allocating per-cell lists
                        // so truncated oversized tables never spill raw pipe lines into a trailing Paragraph.
                        if (!hasTableRowContent(rowTrimmed, checkActive)) break
                    }
                    i++
                }
                blocks += SpatialMarkdownBlock.Table(headers, alignments, rows)
                continue
            }

            val heading = if (firstChar == '#') headingRegex.matchEntire(trimmed) else null
            if (heading != null) {
                blocks += SpatialMarkdownBlock.Heading(
                    level = heading.groupValues[1].length,
                    text = heading.groupValues[2].trim(),
                )
                i++
                continue
            }

            if (firstChar == '>') {
                val quoteLines = mutableListOf<String>()
                while (i < lines.size && lines[i].trim().startsWith(">")) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    val cleaned = lines[i].trim().removePrefix(">").trim()
                    if (cleaned.isNotEmpty()) quoteLines += cleaned
                    i++
                }
                if (quoteLines.isNotEmpty()) {
                    blocks += SpatialMarkdownBlock.BlockQuote(quoteLines.joinToString("\n"))
                }
                continue
            }

            if (isBulletMarker(firstChar) && taskRegex.matches(line)) {
                val items = mutableListOf<SpatialTaskListItem>()
                while (i < lines.size) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    val m = taskRegex.matchEntire(lines[i]) ?: break
                    items += SpatialTaskListItem(
                        checked = m.groupValues[2].equals("x", ignoreCase = true),
                        text = m.groupValues[3].trim(),
                        indentLevel = computeIndentLevel(m.groupValues[1]),
                    )
                    i++
                }
                blocks += SpatialMarkdownBlock.Checklist(items)
                continue
            }

            if (isBulletMarker(firstChar) && bulletRegex.matches(line)) {
                val items = mutableListOf<String>()
                val indents = mutableListOf<Int>()
                while (i < lines.size) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    val curLine = lines[i]
                    val curTrim = curLine.trim()
                    if ((isHrCandidate(curTrim) && hrRegex.matches(curTrim)) ||
                        (curTrim.isNotEmpty() && isBulletMarker(curTrim[0]) && taskRegex.matches(curLine))
                    ) {
                        break
                    }
                    val m = bulletRegex.matchEntire(curLine) ?: break
                    indents += computeIndentLevel(m.groupValues[1])
                    items += m.groupValues[2].trim()
                    i++
                }
                val normalizedIndents = if (indents.any { it > 0 }) indents else emptyList()
                blocks += SpatialMarkdownBlock.BulletList(items, normalizedIndents)
                continue
            }

            if (firstChar.isDigit() && orderedRegex.matches(line)) {
                val items = mutableListOf<Pair<String, String>>()
                val indents = mutableListOf<Int>()
                while (i < lines.size) {
                    if ((i and 63) == 0) checkActive?.invoke()
                    val m = orderedRegex.matchEntire(lines[i]) ?: break
                    indents += computeIndentLevel(m.groupValues[1])
                    items += m.groupValues[2] to m.groupValues[3].trim()
                    i++
                }
                val normalizedIndents = if (indents.any { it > 0 }) indents else emptyList()
                blocks += SpatialMarkdownBlock.OrderedList(items, normalizedIndents)
                continue
            }

            val paraLines = mutableListOf<String>()
            while (i < lines.size) {
                if ((i and 63) == 0) checkActive?.invoke()
                val curLine = lines[i]
                val cur = curLine.trim()
                if (cur.isEmpty()) break
                val ch = cur[0]
                if (
                    (isFenceCandidate(cur) && fenceRegex.matches(cur)) ||
                    (isHrCandidate(cur) && hrRegex.matches(cur)) ||
                    (ch == '#' && headingRegex.matches(cur)) ||
                    ch == '>' ||
                    (isBulletMarker(ch) && (taskRegex.matches(curLine) || bulletRegex.matches(curLine))) ||
                    (ch.isDigit() && orderedRegex.matches(curLine)) ||
                    (i + 1 < lines.size && cur.contains('|') && isTableStart(cur, lines[i + 1].trim(), checkActive))
                ) {
                    break
                }
                paraLines += curLine
                i++
            }
            if (paraLines.isNotEmpty()) {
                blocks += SpatialMarkdownBlock.Paragraph(paraLines.joinToString("\n"))
            }
        }
        checkActive?.invoke()
        return blocks
    }

    private fun isTableStart(
        headerLine: String,
        separatorLine: String,
        checkActive: (() -> Unit)? = null,
    ): Boolean {
        if (!headerLine.contains('|') || !separatorLine.contains('|')) return false
        val headers = splitTableRowBounded(headerLine, MAX_TABLE_COLUMNS + 1, checkActive)
        if (headers.size !in 2..MAX_TABLE_COLUMNS) return false
        val sepCells = splitTableRowBounded(separatorLine, headers.size + 1, checkActive)
        if (sepCells.size != headers.size) return false
        return sepCells.all { tableAlignCellRegex.matches(it) }
    }

    private fun indexOfPipeCancellable(
        line: String,
        start: Int,
        end: Int,
        checkActive: (() -> Unit)?,
    ): Int {
        var idx = start
        var steps = 0
        while (idx < end) {
            if ((steps++ and 1023) == 0) checkActive?.invoke()
            if (line[idx] == '|') return idx
            idx++
        }
        return -1
    }

    /**
     * Zero-allocation cancellable predicate matching [splitTableRowBounded]'s non-empty cell check,
     * used to drain remaining pipe-delimited rows after hitting the table row/cell budget.
     * Assumes callers pass trimmed lines when zero-allocation is required.
     */
    private fun hasTableRowContent(
        line: String,
        checkActive: (() -> Unit)? = null,
    ): Boolean {
        checkActive?.invoke()
        var start = 0
        var end = line.length
        var wsSteps = 0
        while (start < end && line[start].isWhitespace()) {
            if ((wsSteps++ and 1023) == 0) checkActive?.invoke()
            start++
        }
        while (end > start && line[end - 1].isWhitespace()) {
            if ((wsSteps++ and 1023) == 0) checkActive?.invoke()
            end--
        }
        if (start < end && line[start] == '|') start++
        if (end > start && line[end - 1] == '|') end--
        var scan = start
        var blankSteps = 0
        while (scan < end) {
            if ((blankSteps++ and 1023) == 0) checkActive?.invoke()
            if (!line[scan].isWhitespace()) return true
            scan++
        }
        return false
    }

    /** Bounded, cancellable table cell splitter that never allocates beyond [maxCells] cells on wide adversarial rows. */
    internal fun splitTableRowBounded(
        line: String,
        maxCells: Int,
        checkActive: (() -> Unit)? = null,
    ): List<String> {
        checkActive?.invoke()
        val cap = maxCells.coerceAtLeast(1)
        var start = 0
        var end = line.length
        var wsSteps = 0
        while (start < end && line[start].isWhitespace()) {
            if ((wsSteps++ and 1023) == 0) checkActive?.invoke()
            start++
        }
        while (end > start && line[end - 1].isWhitespace()) {
            if ((wsSteps++ and 1023) == 0) checkActive?.invoke()
            end--
        }
        if (start < end && line[start] == '|') start++
        if (end > start && line[end - 1] == '|') end--
        var hasNonSpace = false
        var scan = start
        var blankSteps = 0
        while (scan < end) {
            if ((blankSteps++ and 1023) == 0) checkActive?.invoke()
            if (!line[scan].isWhitespace()) {
                hasNonSpace = true
                break
            }
            scan++
        }
        if (!hasNonSpace) return emptyList()

        val cells = ArrayList<String>(minOf(cap, 8))
        var pos = start
        while (cells.size < cap) {
            if ((cells.size and 15) == 0) checkActive?.invoke()
            val pipe = indexOfPipeCancellable(line, pos, end, checkActive)
            val cellEnd = if (pipe >= 0) pipe else end
            var cStart = pos
            var cEnd = cellEnd
            var cellWsSteps = 0
            while (cStart < cEnd && line[cStart].isWhitespace()) {
                if ((cellWsSteps++ and 1023) == 0) checkActive?.invoke()
                cStart++
            }
            while (cEnd > cStart && line[cEnd - 1].isWhitespace()) {
                if ((cellWsSteps++ and 1023) == 0) checkActive?.invoke()
                cEnd--
            }
            cells += if (cStart < cEnd) line.substring(cStart, cEnd) else ""
            if (pipe < 0) break
            pos = pipe + 1
        }
        return cells
    }

    private fun parseTableAlignments(
        separatorLine: String,
        count: Int,
        checkActive: (() -> Unit)? = null,
    ): List<SpatialTableAlignment> {
        val cells = splitTableRowBounded(separatorLine, count, checkActive)
        return List(count) { idx ->
            val cell = cells.getOrNull(idx).orEmpty()
            val left = cell.startsWith(":")
            val right = cell.endsWith(":")
            when {
                left && right -> SpatialTableAlignment.Center
                right -> SpatialTableAlignment.Right
                else -> SpatialTableAlignment.Left
            }
        }
    }
}

private const val ESCAPABLE_MARKDOWN_CHARS = "\\`*_{}[]()#+-.!~|"

private fun isUnderscoreWordBoundary(text: String, index: Int): Boolean =
    index < 0 || index >= text.length || !text[index].isLetterOrDigit()

private fun findWordBoundaryUnderscoreClose(
    text: String,
    marker: String,
    startIndex: Int,
    checkActive: (() -> Unit)? = null,
): Int {
    var search = startIndex
    var steps = 0
    while (search < text.length) {
        if ((steps++ and 63) == 0) checkActive?.invoke()
        val candidate = text.indexOf(marker, startIndex = search)
        if (candidate < 0) return -1
        if (candidate > startIndex &&
            !text[candidate - 1].isWhitespace() &&
            isUnderscoreWordBoundary(text, candidate + marker.length)
        ) {
            return candidate
        }
        search = candidate + 1
    }
    return -1
}

/**
 * Formats inline Markdown (`***bold italic***`, `**bold**`, `__bold__`, `*italic*`, `_italic_`,
 * `~~strike~~`, `` `code` ``, backslash escapes, `[label](url)`, and bare `https://` links) into an [AnnotatedString].
 * Tracks exhausted delimiter markers so unmatched runs execute in linear time with cooperative cancellation.
 */
internal fun formatSpatialInlineMarkdown(
    text: String,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
    checkActive: (() -> Unit)? = null,
): AnnotatedString = buildAnnotatedString {
    checkActive?.invoke()
    var i = 0
    var steps = 0
    val n = text.length
    var noMoreBacktick = false
    var noMoreTripleStar = false
    var noMoreTripleUnderscore = false
    var noMoreDoubleStar = false
    var noMoreDoubleUnderscore = false
    var noMoreTilde = false
    var noMoreStar = false
    var noMoreUnderscore = false
    var noMoreBracket = false
    var noMoreParen = false
    var nextBracketPos = -1
    var nextParenPos = -1
    var cachedBareUrlTokenEnd = -1
    while (i < n) {
        if ((steps++ and 255) == 0) checkActive?.invoke()
        when {
            text[i] == '\\' && i + 1 < n && text[i + 1] in ESCAPABLE_MARKDOWN_CHARS -> {
                append(text[i + 1])
                i += 2
            }
            text[i] == '`' -> {
                val end = if (noMoreBacktick) -1 else text.indexOf('`', startIndex = i + 1).also {
                    if (it < 0) noMoreBacktick = true
                }
                if (end > i + 1) {
                    val code = text.substring(i + 1, end)
                    val startIdx = length
                    append(" ")
                    append(code)
                    append(" ")
                    addStyle(
                        SpanStyle(
                            fontFamily = FontFamily.Monospace,
                            fontWeight = FontWeight.Medium,
                            color = codeInk,
                            background = codeBg,
                        ),
                        startIdx,
                        length,
                    )
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 2 < n && text[i] == '*' && text[i + 1] == '*' && text[i + 2] == '*' -> {
                val end = if (noMoreTripleStar) -1 else text.indexOf("***", startIndex = i + 3).also {
                    if (it < 0) noMoreTripleStar = true
                }
                if (end > i + 3) {
                    val inner = text.substring(i + 3, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold, fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 3
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 2 < n && text[i] == '_' && text[i + 1] == '_' && text[i + 2] == '_' &&
                isUnderscoreWordBoundary(text, i - 1) -> {
                val end = if (noMoreTripleUnderscore) -1 else findWordBoundaryUnderscoreClose(text, "___", i + 3, checkActive).also {
                    if (it < 0) noMoreTripleUnderscore = true
                }
                if (end > i + 3) {
                    val inner = text.substring(i + 3, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold, fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 3
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '*' && text[i + 1] == '*' -> {
                val end = if (noMoreDoubleStar) -1 else text.indexOf("**", startIndex = i + 2).also {
                    if (it < 0) noMoreDoubleStar = true
                }
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '_' && text[i + 1] == '_' && isUnderscoreWordBoundary(text, i - 1) -> {
                val end = if (noMoreDoubleUnderscore) -1 else findWordBoundaryUnderscoreClose(text, "__", i + 2, checkActive).also {
                    if (it < 0) noMoreDoubleUnderscore = true
                }
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontWeight = FontWeight.Bold), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            i + 1 < n && text[i] == '~' && text[i + 1] == '~' -> {
                val end = if (noMoreTilde) -1 else text.indexOf("~~", startIndex = i + 2).also {
                    if (it < 0) noMoreTilde = true
                }
                if (end > i + 2) {
                    val inner = text.substring(i + 2, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(textDecoration = TextDecoration.LineThrough), startIdx, length)
                    i = end + 2
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '*' && (i + 1 < n && text[i + 1] != ' ') -> {
                val end = if (noMoreStar) -1 else text.indexOf('*', startIndex = i + 1).also {
                    if (it < 0) noMoreStar = true
                }
                if (end > i + 1 && text[end - 1] != ' ') {
                    val inner = text.substring(i + 1, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '_' && (i + 1 < n && !text[i + 1].isWhitespace()) && isUnderscoreWordBoundary(text, i - 1) -> {
                val end = if (noMoreUnderscore) -1 else findWordBoundaryUnderscoreClose(text, "_", i + 1, checkActive).also {
                    if (it < 0) noMoreUnderscore = true
                }
                if (end > i + 1) {
                    val inner = text.substring(i + 1, end)
                    val startIdx = length
                    append(inner)
                    addStyle(SpanStyle(fontStyle = FontStyle.Italic), startIdx, length)
                    i = end + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            text[i] == '[' -> {
                if (!noMoreBracket && !noMoreParen && nextBracketPos <= i) {
                    nextBracketPos = text.indexOf(']', startIndex = i + 1)
                    if (nextBracketPos < 0) noMoreBracket = true
                }
                val closeBracket = if (noMoreBracket || noMoreParen) -1 else nextBracketPos
                val closeParen = if (closeBracket > i + 1 && closeBracket + 1 < n && text[closeBracket + 1] == '(') {
                    if (nextParenPos < closeBracket + 2) {
                        nextParenPos = text.indexOf(')', startIndex = closeBracket + 2)
                        if (nextParenPos < 0) noMoreParen = true
                    }
                    if (noMoreParen) -1 else nextParenPos
                } else {
                    -1
                }
                if (closeParen > closeBracket + 2) {
                    val label = text.substring(i + 1, closeBracket)
                    val safeUrl = SpatialLinkSanitizer.sanitizeExternalUrl(text.substring(closeBracket + 2, closeParen))
                    val startIdx = length
                    append(label)
                    if (safeUrl != null) {
                        addStyle(
                            SpanStyle(
                                color = linkInk,
                                fontWeight = FontWeight.SemiBold,
                                textDecoration = TextDecoration.Underline,
                            ),
                            startIdx,
                            length,
                        )
                    }
                    i = closeParen + 1
                } else {
                    append(text[i])
                    i++
                }
            }
            SpatialLinkSanitizer.isBareUrlStart(text, i) -> {
                val urlEnd = if (i < cachedBareUrlTokenEnd) {
                    if (cachedBareUrlTokenEnd - i > 2048) {
                        append(text[i])
                        i++
                        continue
                    }
                    SpatialLinkSanitizer.findBareUrlEnd(text, i, checkActive)
                } else {
                    SpatialLinkSanitizer.findBareUrlEnd(text, i, checkActive).also { cachedBareUrlTokenEnd = it }
                }
                val safeUrl = if (urlEnd > i && urlEnd - i <= 2048) {
                    SpatialLinkSanitizer.sanitizeExternalUrl(text.substring(i, urlEnd))
                } else {
                    null
                }
                if (safeUrl != null) {
                    val startIdx = length
                    append(text, i, urlEnd)
                    addStyle(
                        SpanStyle(
                            color = linkInk,
                            fontWeight = FontWeight.SemiBold,
                            textDecoration = TextDecoration.Underline,
                        ),
                        startIdx,
                        length,
                    )
                    i = urlEnd
                } else {
                    append(text[i])
                    i++
                }
            }
            else -> {
                append(text[i])
                i++
            }
        }
    }
}

/** Pure JVM classifier for unified `diff` / `patch` lines (shared with Wave 7 session diff inspector). */
internal fun classifySpatialDiffLine(line: String): SpatialDiffLineKind = when {
    line.startsWith("diff --git ") ||
        line.startsWith("index ") ||
        line.startsWith("+++ ") ||
        line.startsWith("--- ") ||
        line.startsWith("new file mode ") ||
        line.startsWith("deleted file mode ") ||
        line.startsWith("rename from ") ||
        line.startsWith("rename to ") -> SpatialDiffLineKind.FileHeader
    line.startsWith("@@") -> SpatialDiffLineKind.Hunk
    line.startsWith("+") -> SpatialDiffLineKind.Added
    line.startsWith("-") -> SpatialDiffLineKind.Removed
    else -> SpatialDiffLineKind.Context
}

/** Zero-allocation slice helper matching [classifySpatialDiffLine] identically. */
private fun classifySpatialDiffLineSlice(code: String, start: Int, end: Int): SpatialDiffLineKind {
    val len = end - start
    if (len <= 0) return SpatialDiffLineKind.Context
    return when (code[start]) {
        'd' -> if (
            (len >= 11 && code.regionMatches(start, "diff --git ", 0, 11)) ||
            (len >= 18 && code.regionMatches(start, "deleted file mode ", 0, 18))
        ) SpatialDiffLineKind.FileHeader else SpatialDiffLineKind.Context
        'i' -> if (len >= 6 && code.regionMatches(start, "index ", 0, 6)) {
            SpatialDiffLineKind.FileHeader
        } else {
            SpatialDiffLineKind.Context
        }
        'n' -> if (len >= 14 && code.regionMatches(start, "new file mode ", 0, 14)) {
            SpatialDiffLineKind.FileHeader
        } else {
            SpatialDiffLineKind.Context
        }
        'r' -> if (
            (len >= 12 && code.regionMatches(start, "rename from ", 0, 12)) ||
            (len >= 10 && code.regionMatches(start, "rename to ", 0, 10))
        ) SpatialDiffLineKind.FileHeader else SpatialDiffLineKind.Context
        '@' -> if (len >= 2 && code[start + 1] == '@') SpatialDiffLineKind.Hunk else SpatialDiffLineKind.Context
        '+' -> if (len >= 4 && code.regionMatches(start, "+++ ", 0, 4)) {
            SpatialDiffLineKind.FileHeader
        } else {
            SpatialDiffLineKind.Added
        }
        '-' -> if (len >= 4 && code.regionMatches(start, "--- ", 0, 4)) {
            SpatialDiffLineKind.FileHeader
        } else {
            SpatialDiffLineKind.Removed
        }
        else -> SpatialDiffLineKind.Context
    }
}

/**
 * Formats unified diff / patch code blocks with canonical Cloud Crystal semantic add/remove/hunk hues
 * in a single zero-copy line scan (no intermediate `replace`/`split` allocations).
 */
internal fun formatSpatialDiffCode(
    code: String,
    palette: SpatialPalette,
    checkActive: (() -> Unit)? = null,
): AnnotatedString = buildAnnotatedString {
    checkActive?.invoke()
    val addBg = palette.positiveText.copy(alpha = if (palette.isDark) 0.16f else 0.11f)
    val delBg = palette.dangerAccent.copy(alpha = if (palette.isDark) 0.16f else 0.10f)
    val addedStyle = SpanStyle(color = palette.positiveText, background = addBg)
    val removedStyle = SpanStyle(color = palette.dangerAccent, background = delBg)
    val hunkStyle = SpanStyle(color = palette.accent, fontWeight = FontWeight.SemiBold)
    val headerStyle = SpanStyle(color = palette.codeHeaderInk, fontWeight = FontWeight.SemiBold)
    val contextStyle = SpanStyle(color = palette.codeInk)

    val n = code.length
    var lineStart = 0
    var lineCount = 0
    while (true) {
        if ((lineCount++ and 63) == 0) checkActive?.invoke()
        val nl = code.indexOf('\n', startIndex = lineStart)
        val rawEnd = if (nl >= 0) nl else n
        val lineEnd = if (nl > lineStart && code[nl - 1] == '\r') rawEnd - 1 else rawEnd
        val startIdx = length
        if (lineEnd > lineStart) {
            append(code, lineStart, lineEnd)
            val style = when (classifySpatialDiffLineSlice(code, lineStart, lineEnd)) {
                SpatialDiffLineKind.Added -> addedStyle
                SpatialDiffLineKind.Removed -> removedStyle
                SpatialDiffLineKind.Hunk -> hunkStyle
                SpatialDiffLineKind.FileHeader -> headerStyle
                SpatialDiffLineKind.Context -> contextStyle
            }
            addStyle(style, startIdx, length)
        }
        if (nl < 0) break
        append('\n')
        lineStart = nl + 1
    }
    checkActive?.invoke()
}

internal const val ASYNC_DIFF_HIGHLIGHT_THRESHOLD_CHARS = 4_096
internal const val ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS = 16_384
internal const val ASYNC_INLINE_FORMAT_THRESHOLD_CHARS = 6_144

private fun estimateAnnotatedStringBytes(text: AnnotatedString): Long =
    64L + text.text.length.toLong() * 2L +
        text.spanStyles.size.toLong() * 64L +
        text.paragraphStyles.size.toLong() * 64L

private data class DiffSpanCacheKey(
    val code: String,
    val isDark: Boolean,
    val positiveText: ULong,
    val dangerAccent: ULong,
    val accent: ULong,
    val codeHeaderInk: ULong,
    val codeInk: ULong,
)

private val spatialDiffSpanCache = BoundedMemoryLru<DiffSpanCacheKey, AnnotatedString>(
    maxEntries = 128,
    maxBytes = 4L * 1024L * 1024L,
)

private fun diffCacheKey(code: String, palette: SpatialPalette): DiffSpanCacheKey = DiffSpanCacheKey(
    code = code,
    isDark = palette.isDark,
    positiveText = palette.positiveText.value,
    dangerAccent = palette.dangerAccent.value,
    accent = palette.accent.value,
    codeHeaderInk = palette.codeHeaderInk.value,
    codeInk = palette.codeInk.value,
)

internal fun clearSpatialDiffCodeCacheForTest() {
    spatialDiffSpanCache.clear()
}

internal fun spatialDiffCacheSizeForTest(): Int = spatialDiffSpanCache.size()

internal fun peekSpatialDiffCodeCached(code: String, palette: SpatialPalette): AnnotatedString? {
    if (code.isEmpty()) return AnnotatedString("")
    return spatialDiffSpanCache.get(diffCacheKey(code, palette))
}

internal fun formatSpatialDiffCodeCached(
    code: String,
    palette: SpatialPalette,
    checkActive: (() -> Unit)? = null,
): AnnotatedString {
    val epoch = spatialMarkdownCacheEpoch.get()
    val gen = spatialDiffSpanCache.currentGeneration()
    checkActive?.invoke()
    if (code.isEmpty()) return AnnotatedString("")
    val key = diffCacheKey(code, palette)
    spatialDiffSpanCache.get(key)?.let { return it }
    val formatted = formatSpatialDiffCode(code, palette, checkActive)
    checkActive?.invoke()
    val estimatedBytes = (code.length.toLong() * 2L + estimateAnnotatedStringBytes(formatted)).coerceAtLeast(64L)
    spatialDiffSpanCache.putIfGeneration(
        key = key,
        value = formatted,
        sizeBytes = estimatedBytes,
        expectedGeneration = gen,
        checkActive = checkActive,
        sharedEpoch = spatialMarkdownCacheEpoch,
        expectedEpoch = epoch,
    )
    return formatted
}

private data class InlineSpanCacheKey(
    val text: String,
    val codeBg: ULong,
    val codeInk: ULong,
    val linkInk: ULong,
)

private val spatialInlineSpanCache = BoundedMemoryLru<InlineSpanCacheKey, AnnotatedString>(
    maxEntries = 512,
    maxBytes = 2L * 1024L * 1024L,
)

internal fun clearSpatialInlineMarkdownCacheForTest() {
    spatialInlineSpanCache.clear()
}

internal fun spatialInlineCacheSizeForTest(): Int = spatialInlineSpanCache.size()

internal fun formatSpatialInlineMarkdownCached(
    text: String,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
    checkActive: (() -> Unit)? = null,
): AnnotatedString {
    val epoch = spatialMarkdownCacheEpoch.get()
    val gen = spatialInlineSpanCache.currentGeneration()
    return formatSpatialInlineMarkdownCachedInternal(
        text = text,
        codeBg = codeBg,
        codeInk = codeInk,
        linkInk = linkInk,
        expectedGen = gen,
        expectedEpoch = epoch,
        checkActive = checkActive,
    )
}

internal fun formatSpatialInlineMarkdownCachedInternal(
    text: String,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
    expectedGen: Long,
    expectedEpoch: Long,
    checkActive: (() -> Unit)? = null,
): AnnotatedString {
    checkActive?.invoke()
    if (text.isEmpty()) return AnnotatedString("")
    val key = InlineSpanCacheKey(text, codeBg.value, codeInk.value, linkInk.value)
    spatialInlineSpanCache.get(key)?.let { return it }
    val formatted = formatSpatialInlineMarkdown(text, codeBg, codeInk, linkInk, checkActive)
    checkActive?.invoke()
    val estimatedBytes = (text.length.toLong() * 2L + estimateAnnotatedStringBytes(formatted)).coerceAtLeast(64L)
    spatialInlineSpanCache.putIfGeneration(
        key = key,
        value = formatted,
        sizeBytes = estimatedBytes,
        expectedGeneration = expectedGen,
        checkActive = checkActive,
        sharedEpoch = spatialMarkdownCacheEpoch,
        expectedEpoch = expectedEpoch,
    )
    return formatted
}

@Immutable
internal data class FormattedTaskItem(
    val checked: Boolean,
    val text: AnnotatedString,
    val indentLevel: Int,
)

@Immutable
internal sealed interface FormattedMarkdownBlock {
    @Immutable
    data class Heading(val level: Int, val text: AnnotatedString) : FormattedMarkdownBlock
    @Immutable
    data class Paragraph(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    @Immutable
    data class BulletList(
        val items: List<AnnotatedString>,
        val indents: List<Int>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    @Immutable
    data class Checklist(
        val items: List<FormattedTaskItem>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    @Immutable
    data class OrderedList(
        val items: List<Pair<String, AnnotatedString>>,
        val indents: List<Int>,
        val links: List<SpatialMarkdownLink>,
    ) : FormattedMarkdownBlock
    @Immutable
    data class BlockQuote(val text: AnnotatedString, val links: List<SpatialMarkdownLink>) : FormattedMarkdownBlock
    @Immutable
    data class CodeBlock(val language: String, val code: String) : FormattedMarkdownBlock
    @Immutable
    data object HorizontalRule : FormattedMarkdownBlock
    @Immutable
    data class Table(
        val headers: List<AnnotatedString>,
        val alignments: List<SpatialTableAlignment>,
        val rows: List<List<AnnotatedString>>,
    ) : FormattedMarkdownBlock
}

private const val FORMATTED_BLOCKS_CACHE_MAX_BYTES = 4L * 1024L * 1024L

private data class FormattedBlocksCacheKey(
    val blocks: List<SpatialMarkdownBlock>,
    val codeBg: ULong,
    val codeInk: ULong,
    val linkInk: ULong,
)

private val spatialFormattedBlocksCache = BoundedMemoryLru<FormattedBlocksCacheKey, List<FormattedMarkdownBlock>>(
    maxEntries = 128,
    maxBytes = FORMATTED_BLOCKS_CACHE_MAX_BYTES,
)

internal fun clearSpatialFormattedBlocksCacheForTest() {
    spatialFormattedBlocksCache.clear()
}

internal fun spatialFormattedBlocksCacheSizeForTest(): Int = spatialFormattedBlocksCache.size()

internal fun estimateFormattedBlocksMemoryBytes(
    rawBlocks: List<SpatialMarkdownBlock>,
    formattedBlocks: List<FormattedMarkdownBlock>,
): Long {
    var bytes = SpatialMarkdownParser.estimateBlocksMemoryBytes(0, rawBlocks)
    for (block in formattedBlocks) {
        bytes += when (block) {
            is FormattedMarkdownBlock.Heading -> 48L + estimateAnnotatedStringBytes(block.text)
            is FormattedMarkdownBlock.Paragraph -> 48L + estimateAnnotatedStringBytes(block.text) +
                SpatialLinkSanitizer.estimateLinksMemoryBytes(0, block.links)
            is FormattedMarkdownBlock.BulletList -> {
                var b = 64L + block.indents.size.toLong() * 16L + SpatialLinkSanitizer.estimateLinksMemoryBytes(0, block.links)
                for (item in block.items) b += 16L + estimateAnnotatedStringBytes(item)
                b
            }
            is FormattedMarkdownBlock.Checklist -> {
                var b = 64L + SpatialLinkSanitizer.estimateLinksMemoryBytes(0, block.links)
                for (item in block.items) b += 32L + estimateAnnotatedStringBytes(item.text)
                b
            }
            is FormattedMarkdownBlock.OrderedList -> {
                var b = 64L + block.indents.size.toLong() * 16L + SpatialLinkSanitizer.estimateLinksMemoryBytes(0, block.links)
                for (item in block.items) b += 32L + item.first.length.toLong() * 2L + estimateAnnotatedStringBytes(item.second)
                b
            }
            is FormattedMarkdownBlock.BlockQuote -> 48L + estimateAnnotatedStringBytes(block.text) +
                SpatialLinkSanitizer.estimateLinksMemoryBytes(0, block.links)
            is FormattedMarkdownBlock.CodeBlock -> 64L + (block.language.length + block.code.length).toLong() * 2L
            FormattedMarkdownBlock.HorizontalRule -> 24L
            is FormattedMarkdownBlock.Table -> {
                var b = 96L + block.alignments.size.toLong() * 8L
                for (h in block.headers) b += 16L + estimateAnnotatedStringBytes(h)
                for (row in block.rows) {
                    b += 40L
                    for (cell in row) b += 16L + estimateAnnotatedStringBytes(cell)
                }
                b
            }
        }
    }
    return bytes.coerceAtLeast(64L)
}

internal fun estimateInlineFormatChars(blocks: List<SpatialMarkdownBlock>): Int {
    var total = 0
    for (block in blocks) {
        if (block is SpatialMarkdownBlock.CodeBlock || block is SpatialMarkdownBlock.HorizontalRule) continue
        total += SpatialMarkdownChunker.estimateBlockChars(block)
    }
    return total
}

internal fun plainFallbackMarkdownBlocks(blocks: List<SpatialMarkdownBlock>): List<FormattedMarkdownBlock> =
    blocks.map { block ->
        when (block) {
            is SpatialMarkdownBlock.Heading -> FormattedMarkdownBlock.Heading(block.level, AnnotatedString(block.text))
            is SpatialMarkdownBlock.Paragraph -> FormattedMarkdownBlock.Paragraph(AnnotatedString(block.text), emptyList())
            is SpatialMarkdownBlock.BulletList -> FormattedMarkdownBlock.BulletList(
                items = block.items.map(::AnnotatedString),
                indents = block.indents,
                links = emptyList(),
            )
            is SpatialMarkdownBlock.Checklist -> FormattedMarkdownBlock.Checklist(
                items = block.items.map { FormattedTaskItem(it.checked, AnnotatedString(it.text), it.indentLevel) },
                links = emptyList(),
            )
            is SpatialMarkdownBlock.OrderedList -> FormattedMarkdownBlock.OrderedList(
                items = block.items.map { it.first to AnnotatedString(it.second) },
                indents = block.indents,
                links = emptyList(),
            )
            is SpatialMarkdownBlock.BlockQuote -> FormattedMarkdownBlock.BlockQuote(AnnotatedString(block.text), emptyList())
            is SpatialMarkdownBlock.CodeBlock -> FormattedMarkdownBlock.CodeBlock(block.language, block.code)
            SpatialMarkdownBlock.HorizontalRule -> FormattedMarkdownBlock.HorizontalRule
            is SpatialMarkdownBlock.Table -> {
                val projected = SpatialMarkdownParser.projectBoundedTableOrNull(block)
                if (projected == null) {
                    FormattedMarkdownBlock.Paragraph(
                        text = AnnotatedString(SpatialMarkdownParser.tableFallbackProse(block)),
                        links = emptyList(),
                    )
                } else {
                    FormattedMarkdownBlock.Table(
                        headers = projected.headers.map(::AnnotatedString),
                        alignments = projected.alignments,
                        rows = projected.rows.map { row -> row.map(::AnnotatedString) },
                    )
                }
            }
        }
    }

internal fun formatSpatialMarkdownBlocks(
    blocks: List<SpatialMarkdownBlock>,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
    checkActive: (() -> Unit)? = null,
    expectedInlineGen: Long = spatialInlineSpanCache.currentGeneration(),
    expectedLinkGen: Long = SpatialLinkSanitizer.currentLinkCacheGeneration(),
    expectedEpoch: Long = spatialMarkdownCacheEpoch.get(),
): List<FormattedMarkdownBlock> {
    checkActive?.invoke()
    fun inline(s: String) = formatSpatialInlineMarkdownCachedInternal(
        text = s,
        codeBg = codeBg,
        codeInk = codeInk,
        linkInk = linkInk,
        expectedGen = expectedInlineGen,
        expectedEpoch = expectedEpoch,
        checkActive = checkActive,
    )
    fun links(s: String) = SpatialLinkSanitizer.extractLinksCachedInternal(s, expectedLinkGen, expectedEpoch, checkActive)
    return blocks.map { block ->
        checkActive?.invoke()
        when (block) {
            is SpatialMarkdownBlock.Heading -> FormattedMarkdownBlock.Heading(block.level, inline(block.text))
            is SpatialMarkdownBlock.Paragraph -> FormattedMarkdownBlock.Paragraph(
                text = inline(block.text),
                links = links(block.text),
            )
            is SpatialMarkdownBlock.BulletList -> {
                val items = block.items.mapIndexed { idx, s ->
                    if ((idx and 31) == 0) checkActive?.invoke()
                    inline(s)
                }
                val extracted = block.items.flatMap(::links).distinctBy(SpatialMarkdownLink::url)
                FormattedMarkdownBlock.BulletList(items = items, indents = block.indents, links = extracted)
            }
            is SpatialMarkdownBlock.Checklist -> {
                val items = block.items.mapIndexed { idx, item ->
                    if ((idx and 31) == 0) checkActive?.invoke()
                    FormattedTaskItem(
                        checked = item.checked,
                        text = inline(item.text),
                        indentLevel = item.indentLevel,
                    )
                }
                val extracted = block.items.flatMap { links(it.text) }.distinctBy(SpatialMarkdownLink::url)
                FormattedMarkdownBlock.Checklist(items = items, links = extracted)
            }
            is SpatialMarkdownBlock.OrderedList -> {
                val items = block.items.mapIndexed { idx, item ->
                    if ((idx and 31) == 0) checkActive?.invoke()
                    item.first to inline(item.second)
                }
                val extracted = block.items.flatMap { links(it.second) }.distinctBy(SpatialMarkdownLink::url)
                FormattedMarkdownBlock.OrderedList(items = items, indents = block.indents, links = extracted)
            }
            is SpatialMarkdownBlock.BlockQuote -> FormattedMarkdownBlock.BlockQuote(
                text = inline(block.text),
                links = links(block.text),
            )
            is SpatialMarkdownBlock.CodeBlock -> FormattedMarkdownBlock.CodeBlock(block.language, block.code)
            SpatialMarkdownBlock.HorizontalRule -> FormattedMarkdownBlock.HorizontalRule
            is SpatialMarkdownBlock.Table -> {
                val projected = SpatialMarkdownParser.projectBoundedTableOrNull(block)
                if (projected == null) {
                    val prose = SpatialMarkdownParser.tableFallbackProse(block)
                    FormattedMarkdownBlock.Paragraph(text = inline(prose), links = links(prose))
                } else {
                    val headers = projected.headers.mapIndexed { idx, cell ->
                        if ((idx and 31) == 0) checkActive?.invoke()
                        inline(cell)
                    }
                    val rows = projected.rows.mapIndexed { rowIdx, row ->
                        if ((rowIdx and 15) == 0) checkActive?.invoke()
                        row.mapIndexed { colIdx, cell ->
                            if ((colIdx and 31) == 0) checkActive?.invoke()
                            inline(cell)
                        }
                    }
                    FormattedMarkdownBlock.Table(headers = headers, alignments = projected.alignments, rows = rows)
                }
            }
        }
    }
}

internal fun peekFormattedMarkdownBlocksCached(
    blocks: List<SpatialMarkdownBlock>,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
): List<FormattedMarkdownBlock>? {
    if (blocks.isEmpty()) return emptyList()
    if (SpatialMarkdownParser.estimateBlocksMemoryBytes(0, blocks) > FORMATTED_BLOCKS_CACHE_MAX_BYTES) return null
    return spatialFormattedBlocksCache.get(
        FormattedBlocksCacheKey(blocks, codeBg.value, codeInk.value, linkInk.value),
    )
}

internal fun formatSpatialMarkdownBlocksCached(
    blocks: List<SpatialMarkdownBlock>,
    codeBg: Color,
    codeInk: Color,
    linkInk: Color,
    checkActive: (() -> Unit)? = null,
): List<FormattedMarkdownBlock> {
    val epoch = spatialMarkdownCacheEpoch.get()
    val gen = spatialFormattedBlocksCache.currentGeneration()
    val inlineGen = spatialInlineSpanCache.currentGeneration()
    val linkGen = SpatialLinkSanitizer.currentLinkCacheGeneration()
    checkActive?.invoke()
    if (blocks.isEmpty()) return emptyList()
    val rawEstimate = SpatialMarkdownParser.estimateBlocksMemoryBytes(0, blocks)
    if (rawEstimate > FORMATTED_BLOCKS_CACHE_MAX_BYTES) {
        return formatSpatialMarkdownBlocks(blocks, codeBg, codeInk, linkInk, checkActive, inlineGen, linkGen, epoch)
    }
    val key = FormattedBlocksCacheKey(blocks, codeBg.value, codeInk.value, linkInk.value)
    spatialFormattedBlocksCache.get(key)?.let { return it }
    val formatted = formatSpatialMarkdownBlocks(blocks, codeBg, codeInk, linkInk, checkActive, inlineGen, linkGen, epoch)
    checkActive?.invoke()
    val estimatedBytes = estimateFormattedBlocksMemoryBytes(blocks, formatted)
    spatialFormattedBlocksCache.putIfGeneration(
        key = key,
        value = formatted,
        sizeBytes = estimatedBytes,
        expectedGeneration = gen,
        checkActive = checkActive,
        sharedEpoch = spatialMarkdownCacheEpoch,
        expectedEpoch = epoch,
    )
    return formatted
}

/**
 * Spatial Markdown renderer built natively for PICO Spatial Compose 6.3.4:
 * memoizes both block parsing and inline `AnnotatedString` styling per `(markdown, palette)`.
 */
@Composable
fun SpatialMarkdownText(
    markdown: String,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
    streaming: Boolean = false,
    onAsyncLayoutExpanded: (() -> Unit)? = null,
) {
    val syncBlocks = remember(markdown, streaming) {
        when {
            streaming -> SpatialMarkdownParser.parseForDisplay(markdown, streaming = true)
            markdown.length < ASYNC_MARKDOWN_PARSE_THRESHOLD_CHARS -> SpatialMarkdownParser.parseCached(markdown)
            else -> SpatialMarkdownParser.peekCached(markdown)
        }
    }
    var asyncBlocks by remember(markdown, streaming) { mutableStateOf<List<SpatialMarkdownBlock>?>(null) }
    LaunchedEffect(markdown, streaming, syncBlocks) {
        if (!streaming && syncBlocks == null) {
            asyncBlocks = withContext(Dispatchers.Default) {
                SpatialMarkdownParser.parseCached(
                    raw = markdown,
                    checkActive = currentCoroutineContext()::ensureActive,
                )
            }
            onAsyncLayoutExpanded?.invoke()
        }
    }
    val resolvedBlocks = syncBlocks ?: asyncBlocks
    if (resolvedBlocks.isNullOrEmpty()) {
        Text(text = markdown, style = spatialBodyStyle(), color = textColor, modifier = modifier)
        return
    }
    SpatialMarkdownBlocks(
        blocks = resolvedBlocks,
        modifier = modifier,
        textColor = textColor,
        onAsyncLayoutExpanded = onAsyncLayoutExpanded,
    )
}

/** Renders a pre-parsed slice of [SpatialMarkdownBlock]s (used directly by virtualized chunked chat rows). */
@Composable
fun SpatialMarkdownBlocks(
    blocks: List<SpatialMarkdownBlock>,
    modifier: Modifier = Modifier,
    textColor: Color = PicoTheme.colorScheme.labelPrimary,
    onAsyncLayoutExpanded: (() -> Unit)? = null,
) {
    val palette = LocalSpatialPalette.current
    val syncFormatted = remember(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent) {
        peekFormattedMarkdownBlocksCached(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            ?: if (estimateInlineFormatChars(blocks) < ASYNC_INLINE_FORMAT_THRESHOLD_CHARS) {
                formatSpatialMarkdownBlocksCached(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            } else {
                null
            }
    }
    var asyncFormatted by remember(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent) {
        mutableStateOf<List<FormattedMarkdownBlock>?>(null)
    }
    LaunchedEffect(blocks, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent, syncFormatted) {
        if (syncFormatted == null) {
            asyncFormatted = withContext(Dispatchers.Default) {
                formatSpatialMarkdownBlocksCached(
                    blocks = blocks,
                    codeBg = palette.inlineCodeBg,
                    codeInk = palette.inlineCodeInk,
                    linkInk = palette.accent,
                    checkActive = currentCoroutineContext()::ensureActive,
                )
            }
            onAsyncLayoutExpanded?.invoke()
        }
    }
    val formatted = syncFormatted ?: asyncFormatted ?: remember(blocks) { plainFallbackMarkdownBlocks(blocks) }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        formatted.forEach { block ->
            when (block) {
                is FormattedMarkdownBlock.Heading -> {
                    val style = spatialHeadingStyle(block.level)
                    val color = if (block.level >= 5) PicoTheme.colorScheme.labelSecondary else textColor
                    Text(
                        text = block.text,
                        style = style,
                        color = color,
                        modifier = Modifier.semantics { heading() },
                    )
                }

                is FormattedMarkdownBlock.Paragraph -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(text = block.text, style = spatialBodyStyle(), color = textColor)
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BulletList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEachIndexed { idx, item ->
                            val indent = block.indents.getOrNull(idx) ?: 0
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = if (indent > 0) "◦" else "•", style = spatialBodyStyle(), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.Checklist -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEach { item ->
                            val indent = item.indentLevel.coerceIn(0, 3)
                            val itemStyle = if (item.checked) {
                                spatialBodyStyle().copy(textDecoration = TextDecoration.LineThrough)
                            } else {
                                spatialBodyStyle()
                            }
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(
                                    text = if (item.checked) "✓" else "○",
                                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                                    color = if (item.checked) palette.positiveText else palette.tertiaryInk,
                                )
                                Text(
                                    text = item.text,
                                    style = itemStyle,
                                    color = if (item.checked) PicoTheme.colorScheme.labelSecondary else textColor,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.OrderedList -> {
                    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                        block.items.forEachIndexed { idx, (marker, item) ->
                            val indent = block.indents.getOrNull(idx) ?: 0
                            Row(
                                modifier = if (indent > 0) Modifier.padding(start = SpatialTokens.NestedListIndent * indent) else Modifier,
                                horizontalArrangement = Arrangement.spacedBy(10.dp),
                                verticalAlignment = Alignment.Top,
                            ) {
                                Text(text = marker, style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold), color = palette.accent)
                                Text(text = item, style = spatialBodyStyle(), color = textColor, modifier = Modifier.weight(1f))
                            }
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.BlockQuote -> {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.quoteBg)
                                .padding(horizontal = 14.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.Top,
                        ) {
                            Box(
                                modifier = Modifier
                                    .width(3.dp)
                                    .height(24.dp)
                                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                    .background(palette.accent),
                            )
                            Spacer(modifier = Modifier.width(12.dp))
                            Text(text = block.text, style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary, modifier = Modifier.weight(1f))
                        }
                        if (block.links.isNotEmpty()) SpatialExternalLinkChips(block.links)
                    }
                }

                is FormattedMarkdownBlock.CodeBlock -> {
                    SpatialCodeCard(language = block.language, code = block.code)
                }

                FormattedMarkdownBlock.HorizontalRule -> {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = 4.dp)
                            .height(1.dp)
                            .background(palette.subtleBorder),
                    )
                }

                is FormattedMarkdownBlock.Table -> {
                    SpatialMarkdownTable(block = block, textColor = textColor)
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExternalLinkChips(links: List<SpatialMarkdownLink>) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val uriHandler = LocalUriHandler.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    FlowRow(
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        links.take(4).forEach { link ->
            val desc = stringResource(R.string.spacepro_open_link_desc, link.label)
            val chipLabel = if (link.host.isNotBlank() && !link.label.contains(link.host, ignoreCase = true)) {
                "${link.label} · ${link.host}"
            } else {
                link.label
            }
            Button(
                onClick = {
                    val safe = SpatialLinkSanitizer.sanitizeExternalUrl(link.url) ?: return@Button
                    confirmHaptic()
                    val opened = runCatching {
                        uriHandler.openUri(safe)
                        true
                    }.getOrDefault(false)
                    if (!opened) {
                        val _ = runCatching {
                            context.startActivity(
                                Intent(Intent.ACTION_VIEW, Uri.parse(safe)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                            )
                        }
                    }
                },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { contentDescription = desc },
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.accent,
                ),
            ) {
                Text(
                    text = chipLabel,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
    }
}

@Composable
private fun SpatialMarkdownTable(
    block: FormattedMarkdownBlock.Table,
    textColor: Color,
) {
    val palette = LocalSpatialPalette.current
    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val cols = block.headers.size
    if (cols !in 2..SpatialMarkdownParser.MAX_TABLE_COLUMNS) {
        Text(
            text = block.headers.take(SpatialMarkdownParser.MAX_TABLE_COLUMNS).joinToString(" | ") { it.text },
            style = spatialBodyStyle(),
            color = textColor,
        )
        return
    }
    val maxCols = cols
    val maxRows = SpatialMarkdownParser.maxTableBodyRowsFor(maxCols)
    val headers = block.headers
    val rows = if (block.rows.size > maxRows) block.rows.take(maxRows) else block.rows
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, shape)
            .horizontalScroll(rememberScrollState()),
    ) {
        Column(modifier = Modifier.width(IntrinsicSize.Max)) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(palette.codeHeaderBg)
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                headers.forEachIndexed { idx, cell ->
                    Text(
                        text = cell,
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                        textAlign = tableAlignToCompose(block.alignments.getOrNull(idx)),
                        modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                    )
                }
            }
            rows.forEachIndexed { rowIdx, row ->
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(1.dp)
                        .background(palette.subtleBorder),
                )
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(if (rowIdx % 2 == 1) palette.readingInset else Color.Transparent)
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                    horizontalArrangement = Arrangement.spacedBy(16.dp),
                ) {
                    val cells = if (row.size > maxCols) row.take(maxCols) else row
                    cells.forEachIndexed { colIdx, cell ->
                        Text(
                            text = cell,
                            style = spatialMetaStyle(),
                            color = textColor,
                            textAlign = tableAlignToCompose(block.alignments.getOrNull(colIdx)),
                            modifier = Modifier.widthIn(min = 108.dp, max = 260.dp),
                        )
                    }
                }
            }
        }
    }
}

private fun tableAlignToCompose(align: SpatialTableAlignment?): TextAlign = when (align) {
    SpatialTableAlignment.Center -> TextAlign.Center
    SpatialTableAlignment.Right -> TextAlign.End
    else -> TextAlign.Start
}

@Composable
private fun SpatialCodeCard(
    language: String,
    code: String,
) {
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var copied by remember(code) { mutableStateOf(false) }

    LaunchedEffect(copied) {
        if (copied) {
            delay(1_800L)
            copied = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.codeCardBg)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius)),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(palette.codeHeaderBg)
                .padding(horizontal = 14.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = language.ifBlank { "code" },
                style = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace),
                color = palette.codeHeaderInk,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            val copyText = {
                val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                clipboard?.setPrimaryClip(ClipData.newPlainText("code", ShareRedact.stripHubCredentialsInText(code)))
                confirmHaptic()
                playSound(SpatialSoundCue.Success)
                copied = true
            }
            Button(
                onClick = copyText,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(if (copied) R.string.spacepro_code_copied else R.string.spacepro_code_copy),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
        }
        val isDiff = language.equals("diff", ignoreCase = true) || language.equals("patch", ignoreCase = true)
        val syncStyledDiff = remember(code, isDiff, palette) {
            when {
                !isDiff -> null
                else -> peekSpatialDiffCodeCached(code, palette)
                    ?: if (code.length < ASYNC_DIFF_HIGHLIGHT_THRESHOLD_CHARS) {
                        formatSpatialDiffCodeCached(code, palette)
                    } else {
                        null
                    }
            }
        }
        var asyncStyledDiff by remember(code, isDiff, palette) { mutableStateOf<AnnotatedString?>(null) }
        LaunchedEffect(code, isDiff, palette, syncStyledDiff) {
            if (isDiff && syncStyledDiff == null) {
                asyncStyledDiff = withContext(Dispatchers.Default) {
                    formatSpatialDiffCodeCached(
                        code = code,
                        palette = palette,
                        checkActive = currentCoroutineContext()::ensureActive,
                    )
                }
            }
        }
        val styledDiff = syncStyledDiff ?: asyncStyledDiff
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .padding(horizontal = 14.dp, vertical = 12.dp),
        ) {
            val codeStyle = spatialMetaStyle().copy(fontFamily = FontFamily.Monospace)
            if (styledDiff != null) {
                Text(
                    text = styledDiff,
                    style = codeStyle,
                )
            } else {
                Text(
                    text = code,
                    style = codeStyle,
                    color = palette.codeInk,
                )
            }
        }
    }
}
