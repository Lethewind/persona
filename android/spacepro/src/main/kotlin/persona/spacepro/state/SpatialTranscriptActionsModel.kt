package persona.spacepro.state

import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.Item
import persona.core.domain.ShareRedact

/** Redacted quote excerpt staged from a committed transcript row for insertion into a session draft (Wave 38). */
data class SpatialQuotedReply(
    val stableId: String,
    val speaker: String,
    val excerpt: String,
)

/** One searchable slice of a projected transcript (UI-independent for pure JVM tests). */
data class SpatialSearchableSlice(
    val rowIndex: Int,
    val stableId: String,
    val searchableText: String,
)

/** One search match pointing at an exact transcript row index and row stableId. */
data class SpatialTranscriptSearchMatch(
    val rowIndex: Int,
    val stableId: String,
)

/** Optional metadata for a Codex visualization fragment (`kind == "visualization"`). */
data class SpatialExportVisualizationMeta(
    val title: String? = null,
    val path: String? = null,
)

/** Header metadata emitted at the top of a canonical Markdown conversation export (`spec/fixtures/chat-export`). */
data class SpatialTranscriptExportMeta(
    val title: String,
    val agent: String,
    val computer: String? = null,
    val folder: String? = null,
    val exported: String = "",
)

/** Localized vocabulary for canonical Markdown conversation export (`spec/fixtures/chat-export/README.md`). */
data class SpatialTranscriptExportWords(
    val you: String = "You",
    val persona: String = "Persona",
    val from: (String) -> String = { name -> "From $name" },
    val computer: String = "Computer",
    val folder: String = "Folder",
    val agent: String = "Agent",
    val exported: String = "Exported",
    val thinking: String = "Thinking",
    val input: String = "Input",
    val result: String = "Result",
    val error: String = "Error",
    val image: String = "Image",
    val visualization: String = "Visualization",
    val cut: (Int) -> String = { n -> "$n more characters not included" },
    val cutUnknown: String = "Some text was not included.",
    val partial: (String) -> String = { from -> "Some messages could not be read. Earliest retained message: $from." },
    val partialUnknown: String = "Some messages could not be read.",
) {
    companion object {
        val ENGLISH_DEFAULT = SpatialTranscriptExportWords()
    }
}

/**
 * Pure JVM-testable helpers for Wave 38/39 transcript actions:
 * - Credential-redacted atomic message copy (`ShareRedact` with `preservePairingLinks = false` + `Bearer` redaction
 *   + explicit unnumbered server-truncation warning per `spec/fixtures/chat-export/README.md`)
 * - Quote-reply staging & safe multi-line Markdown blockquote draft composition
 * - Case-insensitive transcript search & circular match navigation
 * - Credential-redacted Markdown transcript export with partial-history warning & binder-safe truncation
 */
object SpatialTranscriptActionsModel {
    private val BEARER_TOKEN_REGEX = Regex("""(?i)\bBearer\s+\S+""")
    private val MULTISPACE_REGEX = Regex("""\s+""")
    private val NEWLINE_REGEX = Regex("""[\r\n]+""")
    private val BACKTICK_RUN_REGEX = Regex("""`+""")
    private val PERSONA_CONTEXT_BLOCK_REGEX = Regex("""<(persona|jarvis)-context\b((?:[^>"']|"[^"]*"|'[^']*')*)(?<!/)>([\s\S]*?)</\1-context>""")
    private val TAG_ATTR_REGEX = Regex("""(\w+)\s*=\s*(?:"([^"]*)"|'([^']*)')""")
    private val HTML_ENTITY_REGEX = Regex("""&(quot|apos|lt|gt|amp|#\d+|#[xX][0-9a-fA-F]+);""")
    private val LEGACY_COMPACTION_RECOVERY_TITLES = setOf(
        "Compaction recovery",
        "压缩恢复块",
        "圧縮後の復元",
    )
    private val SUMMARY_FIELDS = listOf(
        "command",
        "pattern",
        "file_path",
        "path",
        "url",
        "query",
        "description",
        "prompt",
    )
    @OptIn(ExperimentalSerializationApi::class)
    private val EXPORT_PRETTY_JSON = Json {
        prettyPrint = true
        prettyPrintIndent = "  "
    }
    private val EXPORT_REDACT_OPTIONS = ShareRedact.Options(preservePairingLinks = false)
    private val DISPLAY_TIME_FORMATTER: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")
    private const val HUB_CUT_MARK = "\n…（已截断"
    private const val EXPORT_INPUT_MAX_CODEPOINTS = 4000
    private const val EXPORT_RESULT_MAX_CODEPOINTS = 4000
    internal const val DEFAULT_TRUNCATED_NOTICE = "_Some text was not included._"
    internal const val MAX_QUOTE_EXCERPT_CHARS = 180
    internal const val MAX_EXPORT_MARKDOWN_CHARS = 256_000

    /**
     * Formats valid RFC3339/ISO-8601 timestamps into a calm local `YYYY-MM-DD HH:MM` display stamp.
     * Preserves non-ISO short labels (e.g. `10:01`) and rejects malformed dates without crashing.
     */
    fun formatDisplayTimestamp(raw: String?, zone: ZoneId = ZoneId.systemDefault()): String? {
        val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val parsed = runCatching { OffsetDateTime.parse(trimmed) }.getOrNull()
        return if (parsed != null) {
            parsed.atZoneSameInstant(zone).format(DISPLAY_TIME_FORMATTER)
        } else {
            sanitizeSingleLine(trimmed)
        }
    }

    /**
     * Formats an ISO-8601 item timestamp in **UTC** as `YYYY-MM-DD HH:MM` per `spec/fixtures/chat-export/README.md`,
     * returning `""` when [raw] cannot be parsed.
     */
    fun formatExportUtcTimestamp(raw: String?): String {
        val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return ""
        val parsed = runCatching { OffsetDateTime.parse(trimmed) }.getOrNull() ?: return ""
        return parsed.atZoneSameInstant(ZoneOffset.UTC).format(DISPLAY_TIME_FORMATTER)
    }

    /**
     * Strips hub credentials, pairing/computer-link tokens (`persona://pair`, `persona://link`),
     * URL userinfo/sensitive query params, and `Bearer` tokens while preserving message structure.
     */
    fun redactForClipboard(raw: String): String {
        if (raw.isEmpty()) return ""
        val withoutBearer = BEARER_TOKEN_REGEX.replace(raw, "Bearer [redacted]")
        val withoutHubCreds = ShareRedact.stripHubCredentialsInText(withoutBearer, EXPORT_REDACT_OPTIONS)
        return ShareRedact.redactPlainText(withoutHubCreds, EXPORT_REDACT_OPTIONS)
    }

    private fun sanitizeSingleLine(raw: String): String =
        NEWLINE_REGEX.replace(raw, " ").trim()

    /**
     * Prepares a transcript message row's text for clipboard copy or export:
     * redacts credentials/pairing links, strips the raw Chinese hub cut suffix when [row.fullSize] is set,
     * and appends an explicit unnumbered truncation warning (`spec/fixtures/chat-export/README.md`) so
     * server-cut messages never masquerade as complete.
     */
    fun prepareCopyText(
        row: TranscriptRow.MessageRow,
        truncatedNotice: String? = null,
    ): String {
        val isServerTruncated = row.fullSize != null
        val raw = if (isServerTruncated && row.text.contains(HUB_CUT_MARK)) {
            row.text.substringBeforeLast(HUB_CUT_MARK)
        } else {
            row.text
        }
        val body = redactForClipboard(raw).trim()
        if (!isServerTruncated) return body
        val warning = sanitizeSingleLine(truncatedNotice?.takeIf(String::isNotBlank) ?: DEFAULT_TRUNCATED_NOTICE)
        return if (body.isEmpty()) warning else "$body\n\n$warning"
    }

    /** Builds a redacted, surrogate-safe single-line quote excerpt for [row], or `null` when [row] has no copyable text. */
    fun buildQuotedReply(
        row: TranscriptRow.MessageRow,
        speakerLabel: String,
        userLabel: String,
    ): SpatialQuotedReply? {
        if (row.optimisticStatus != null) return null
        val raw = if (row.fullSize != null && row.text.contains(HUB_CUT_MARK)) {
            row.text.substringBeforeLast(HUB_CUT_MARK)
        } else {
            row.text
        }
        val cleaned = redactForClipboard(raw).trim()
        if (cleaned.isEmpty()) return null
        val singleLine = MULTISPACE_REGEX.replace(cleaned, " ").trim()
        val truncated = when {
            singleLine.length > MAX_QUOTE_EXCERPT_CHARS -> {
                SpatialKnowledgeWriteModel.truncateSurrogateSafe(singleLine, MAX_QUOTE_EXCERPT_CHARS - 1)
                    .removeSuffix("…")
                    .trimEnd() + "…"
            }
            row.fullSize != null && !singleLine.endsWith("…") -> {
                val capped = if (singleLine.length >= MAX_QUOTE_EXCERPT_CHARS) {
                    SpatialKnowledgeWriteModel.truncateSurrogateSafe(singleLine, MAX_QUOTE_EXCERPT_CHARS - 1)
                        .removeSuffix("…")
                        .trimEnd()
                } else {
                    singleLine
                }
                "$capped…"
            }
            else -> singleLine
        }
        val speaker = if (row.isUser) {
            userLabel.trim()
        } else {
            row.senderName?.trim()?.takeIf(String::isNotEmpty) ?: speakerLabel.trim()
        }
        return SpatialQuotedReply(
            stableId = row.stableId,
            speaker = sanitizeSingleLine(redactForClipboard(speaker)),
            excerpt = truncated,
        )
    }

    /**
     * Composes a composer draft with [quote] prepended as a safe Markdown blockquote.
     * Every line inside [quote] is prefixed with `> ` so embedded newlines can never escape the quote block.
     * Preserves intentional indentation on non-blank existing drafts and stays idempotent on duplicate re-quote.
     */
    fun composeQuotedDraftText(quote: SpatialQuotedReply?, existingDraft: String): String {
        if (quote == null || quote.excerpt.isBlank()) return existingDraft
        val safeExcerptLines = redactForClipboard(quote.excerpt)
            .replace("\r\n", "\n")
            .replace('\r', '\n')
            .split('\n')
            .map { it.trim() }
            .filter(String::isNotEmpty)
        if (safeExcerptLines.isEmpty()) return existingDraft
        val safeSpeaker = sanitizeSingleLine(redactForClipboard(quote.speaker))
        val quoteBlock = buildString {
            safeExcerptLines.forEachIndexed { index, line ->
                if (index > 0) append('\n')
                append("> ")
                if (index == 0 && safeSpeaker.isNotEmpty()) {
                    append(safeSpeaker)
                    append(": ")
                }
                append(line)
            }
        }
        if (existingDraft.isBlank()) return "$quoteBlock\n\n"
        if (existingDraft.trimStart().startsWith(quoteBlock)) return existingDraft
        return "$quoteBlock\n\n${existingDraft.trimEnd()}"
    }

    /** Builds searchable slices for committed transcript rows (skipping optimistic local placeholders). */
    fun searchableSlicesForRows(rows: List<TranscriptRow>): List<SpatialSearchableSlice> =
        rows.mapIndexedNotNull { idx, row ->
            when (row) {
                is TranscriptRow.MessageRow -> {
                    if (row.optimisticStatus != null) return@mapIndexedNotNull null
                    val raw = if (row.fullSize != null && row.text.contains(HUB_CUT_MARK)) {
                        row.text.substringBeforeLast(HUB_CUT_MARK)
                    } else {
                        row.text
                    }
                    val text = redactForClipboard(raw).trim()
                    text.takeIf(String::isNotEmpty)?.let {
                        SpatialSearchableSlice(rowIndex = idx, stableId = row.stableId, searchableText = it)
                    }
                }
                is TranscriptRow.ToolGroupRow -> {
                    val text = row.steps.joinToString(" ") { "${it.name} ${it.detail}" }.trim()
                    val safe = redactForClipboard(text)
                    safe.takeIf(String::isNotEmpty)?.let {
                        SpatialSearchableSlice(rowIndex = idx, stableId = row.stableId, searchableText = it)
                    }
                }
            }
        }

    /** Finds all transcript slices matching [rawQuery] case-insensitively. */
    fun findTranscriptMatches(
        slices: List<SpatialSearchableSlice>,
        rawQuery: String,
    ): List<SpatialTranscriptSearchMatch> {
        val query = rawQuery.trim()
        if (query.isEmpty() || slices.isEmpty()) return emptyList()
        val out = ArrayList<SpatialTranscriptSearchMatch>()
        for (slice in slices) {
            if (slice.searchableText.isNotEmpty() && slice.searchableText.contains(query, ignoreCase = true)) {
                out += SpatialTranscriptSearchMatch(
                    rowIndex = slice.rowIndex,
                    stableId = slice.stableId,
                )
            }
        }
        return out
    }

    fun clampMatchIndex(current: Int, total: Int): Int =
        if (total <= 0) -1 else current.coerceIn(0, total - 1)

    fun nextMatchIndex(current: Int, total: Int): Int =
        when {
            total <= 0 -> -1
            current !in 0 until total -> 0
            else -> (current + 1) % total
        }

    fun prevMatchIndex(current: Int, total: Int): Int =
        when {
            total <= 0 -> -1
            current !in 0 until total -> total - 1
            else -> (current - 1 + total) % total
        }

    private fun collapseSingleLine(raw: String): String =
        MULTISPACE_REGEX.replace(raw, " ").trim()

    private fun stripHubCutSuffix(text: String, serverCut: Boolean): String =
        if (serverCut && text.contains(HUB_CUT_MARK)) {
            text.substringBeforeLast(HUB_CUT_MARK)
        } else {
            text
        }

    private fun fencedBlock(text: String, lang: String = ""): String {
        var longest = 0
        for (m in BACKTICK_RUN_REGEX.findAll(text)) {
            if (m.value.length > longest) longest = m.value.length
        }
        val fence = "`".repeat(maxOf(3, longest + 1))
        return "$fence$lang\n${text.trimEnd('\n')}\n$fence"
    }

    private fun clipCodePoints(text: String, maxCodePoints: Int): Pair<String, Int> {
        val total = text.codePointCount(0, text.length)
        if (total <= maxCodePoints) return text to 0
        val endOffset = text.offsetByCodePoints(0, maxCodePoints)
        return text.substring(0, endOffset) to (total - maxCodePoints)
    }

    private fun escapeSummaryHtml(text: String): String = buildString(text.length) {
        for (ch in text) {
            when (ch) {
                '<' -> append("&lt;")
                '>' -> append("&gt;")
                '&' -> append("&amp;")
                else -> append(ch)
            }
        }
    }

    private fun summaryText(raw: String, maxCodePoints: Int = 80): String {
        val normalized = collapseSingleLine(raw)
        val total = normalized.codePointCount(0, normalized.length)
        val clipped = if (total > maxCodePoints) {
            val end = normalized.offsetByCodePoints(0, (maxCodePoints - 1).coerceAtLeast(0))
            normalized.substring(0, end) + "…"
        } else {
            normalized
        }
        return escapeSummaryHtml(clipped)
    }

    private fun toolSummaryLine(item: Item): String {
        val obj = item.toolInput as? JsonObject
        val field = if (obj != null) {
            SUMMARY_FIELDS.firstNotNullOfOrNull { key ->
                (obj[key] as? JsonPrimitive)
                    ?.takeIf(JsonPrimitive::isString)
                    ?.contentOrNull
                    ?.takeIf(String::isNotBlank)
            }
        } else {
            null
        }
        val safeName = summaryText(redactForClipboard(item.toolName.orEmpty().ifBlank { "tool" }), 40)
        return if (field != null) {
            "$safeName: ${summaryText(redactForClipboard(field), 80)}"
        } else {
            safeName
        }
    }

    private fun formatToolResultParts(
        result: Item?,
        imageCount: Int,
        words: SpatialTranscriptExportWords,
        cutNote: (Int, Boolean) -> String,
    ): List<String> {
        val out = ArrayList<String>(6)
        out += "**${if (result?.isError == true) words.error else words.result}**"
        out += ""
        if (result != null) {
            val serverCut = (result.fullSize ?: 0) > 0
            val rawText = redactForClipboard(stripHubCutSuffix(result.text.orEmpty(), serverCut))
            val (clipped, left) = clipCodePoints(rawText, EXPORT_RESULT_MAX_CODEPOINTS)
            if (clipped.isNotBlank() || left > 0 || serverCut) {
                out += fencedBlock(clipped) + cutNote(left, serverCut)
                out += ""
            }
        }
        repeat(imageCount) {
            out += "_[${words.image}]_"
            out += ""
        }
        return out
    }

    private fun unescapeHtmlAttr(raw: String): String =
        HTML_ENTITY_REGEX.replace(raw) { match ->
            val entity = match.groupValues[1]
            when (entity) {
                "quot" -> "\""
                "apos" -> "'"
                "lt" -> "<"
                "gt" -> ">"
                "amp" -> "&"
                else -> if (entity.startsWith("#")) {
                    val code = if (entity.length > 2 && (entity[1] == 'x' || entity[1] == 'X')) {
                        entity.substring(2).toIntOrNull(16)
                    } else {
                        entity.substring(1).toIntOrNull(10)
                    }
                    if (code != null && code in 1..0x10FFFF && code !in 0xD800..0xDFFF) {
                        String(Character.toChars(code))
                    } else {
                        match.value
                    }
                } else {
                    match.value
                }
            }
        }

    private fun parseTagAttrs(attrText: String): Map<String, String> {
        val out = HashMap<String, String>()
        for (match in TAG_ATTR_REGEX.findAll(attrText)) {
            val key = match.groupValues[1]
            val value = if (match.groups[2] != null) match.groupValues[2] else match.groupValues[3]
            out[key] = unescapeHtmlAttr(value)
        }
        return out
    }

    /** Matches web's `isCompactionRecoveryContext` (`web/src/lib/turns.ts:593-597`) for canonical and legacy blocks. */
    private fun isCompactionRecoveryContext(attrs: Map<String, String>): Boolean {
        val kind = attrs["kind"]
        if (kind == "compaction-recovery") return true
        val effectiveKind = kind ?: "context"
        val checkpoint = attrs["checkpoint"]
        val url = attrs["url"]
        val title = attrs["title"]
        return effectiveKind == "context" &&
            !checkpoint.isNullOrBlank() &&
            url == null &&
            (title == null || title in LEGACY_COMPACTION_RECOVERY_TITLES)
    }

    /** Strips canonical and legacy `<persona-context>` / `<jarvis-context>` compaction-recovery blocks while preserving user quotes. */
    internal fun stripCompactionRecoveryContexts(raw: String): String {
        if (!raw.contains("<persona-context") && !raw.contains("<jarvis-context")) return raw
        return PERSONA_CONTEXT_BLOCK_REGEX.replace(raw) { match ->
            val attrs = parseTagAttrs(match.groupValues[2])
            if (isCompactionRecoveryContext(attrs)) "" else match.value
        }
    }

    /**
     * Extracts `visualization` `{title, path}` metadata from a raw `/api/v1/sessions/{m}/{s}/items` JSON payload
     * (recovering Codex visualization names even when `persona.core.contracts.ItemSerializer` drops unknown fields
     * and normalizes `"kind": "visualization"` to `"unknown"`).
     */
    fun extractVisualizationMetaFromItemsJson(rawJson: String): Map<String, SpatialExportVisualizationMeta> {
        if (rawJson.isBlank()) return emptyMap()
        val root = runCatching { EXPORT_PRETTY_JSON.parseToJsonElement(rawJson) as? JsonObject }.getOrNull()
            ?: return emptyMap()
        val itemsArr = root["items"] as? JsonArray ?: return emptyMap()
        val out = LinkedHashMap<String, SpatialExportVisualizationMeta>()
        for (element in itemsArr) {
            val obj = element as? JsonObject ?: continue
            val id = (obj["id"] as? JsonPrimitive)?.contentOrNull?.takeIf(String::isNotBlank) ?: continue
            val kind = (obj["kind"] as? JsonPrimitive)?.contentOrNull
            val viz = obj["visualization"] as? JsonObject
            if (kind == "visualization" || viz != null) {
                out[id] = SpatialExportVisualizationMeta(
                    title = (viz?.get("title") as? JsonPrimitive)?.contentOrNull,
                    path = (viz?.get("path") as? JsonPrimitive)?.contentOrNull,
                )
            }
        }
        return out
    }

    private fun enforceMaxExportChars(full: String, maxChars: Int): String {
        val limit = maxChars.coerceAtLeast(64)
        return if (full.length <= limit) {
            full
        } else {
            SpatialKnowledgeWriteModel.truncateSurrogateSafe(full, limit - 3)
                .removeSuffix("…")
                .trimEnd() + "\n…\n"
        }
    }

    /**
     * Canonical Markdown conversation export implementing `spec/fixtures/chat-export/README.md`
     * (passing all 5 committed `spec/fixtures/chat-export/cases.json` fixtures byte-for-byte), layered with
     * headset clipboard-safety guards (credential & pairing-link redaction via
     * `ShareRedact.Options(preservePairingLinks = false)`, withdrawn-message omission, raw hub cut suffix stripping
     * when `full_size > 0`, and binder-safe surrogate-safe truncation):
     * - Title `# …` plus non-empty `- <label>: <value>` metadata lines (agent, computer, folder, exported)
     * - Partial-history quote carrying the earliest retained UTC timestamp when available
     * - Parts grouped under `## <who> · <YYYY-MM-DD HH:MM UTC>` (user words + images grouped by `client_msg_id`;
     *   consecutive agent replies merged under one heading)
     * - `_[Image]_`, `_[Visualization: <name>]_` / `_[Visualization]_`, notices as standalone italic lines,
     *   `fold` / `recap` / `withdrawn` / empty text omitted
     * - `includeWork = false` (`work_off`): thinking, tool calls, and tool results omitted
     * - `includeWork = true` (`work_steps`): `<details>` blocks with escaped `<summary>`, 2-space JSON input,
     *   dynamic backtick fences, and unnumbered warning on server-cut (`full_size > 0`) text
     */
    fun exportItemsMarkdown(
        items: List<Item>,
        meta: SpatialTranscriptExportMeta,
        words: SpatialTranscriptExportWords = SpatialTranscriptExportWords.ENGLISH_DEFAULT,
        includeWork: Boolean = false,
        partial: Boolean = false,
        timeFormatter: (String) -> String = ::formatExportUtcTimestamp,
        visualizationMetaByItemId: Map<String, SpatialExportVisualizationMeta> = emptyMap(),
        maxChars: Int = MAX_EXPORT_MARKDOWN_CHARS,
    ): String {
        val out = ArrayList<String>(items.size * 3 + 12)
        val cleanTitle = collapseSingleLine(redactForClipboard(meta.title))
        out += "# $cleanTitle"
        out += ""

        val cleanAgent = collapseSingleLine(redactForClipboard(meta.agent))
        val facts = listOf(
            words.agent to cleanAgent,
            words.computer to meta.computer?.let { collapseSingleLine(redactForClipboard(it)) },
            words.folder to meta.folder?.let { collapseSingleLine(redactForClipboard(it)) },
            words.exported to collapseSingleLine(redactForClipboard(meta.exported)),
        )
        var anyFact = false
        for ((k, v) in facts) {
            if (!v.isNullOrBlank()) {
                out += "- $k: $v"
                anyFact = true
            }
        }
        if (anyFact) out += ""

        if (partial) {
            val earliestFormatted = items.firstNotNullOfOrNull { item ->
                item.ts?.let(timeFormatter)?.takeIf(String::isNotEmpty)
            }
            val warningLine = if (earliestFormatted != null) {
                words.partial(earliestFormatted)
            } else {
                words.partialUnknown
            }
            out += "> ${collapseSingleLine(redactForClipboard(warningLine))}"
            out += ""
        }

        val results = LinkedHashMap<String, Item>()
        val toolImages = LinkedHashMap<String, MutableList<Item>>()
        if (includeWork) {
            for (item in items) {
                val useId = item.toolUseId
                if (item.kind == "tool_result" && !useId.isNullOrEmpty()) {
                    results[useId] = item
                } else if (item.kind == "image" && !useId.isNullOrEmpty()) {
                    toolImages.getOrPut(useId) { ArrayList(2) }.add(item)
                }
            }
        }

        val written = HashSet<String>()
        var speaker = ""
        fun emitBlock(text: String) {
            out += text
            out += ""
        }
        fun emitHeading(key: String, label: String, ts: String?) {
            if (key == speaker) return
            speaker = key
            val safeLabel = collapseSingleLine(redactForClipboard(label))
            val at = ts?.let(timeFormatter).orEmpty()
            out += if (at.isNotEmpty()) "## $safeLabel · $at" else "## $safeLabel"
            out += ""
        }
        fun emitAgentHeading(item: Item) {
            emitHeading("agent", cleanAgent.ifEmpty { words.agent }, item.ts)
        }
        fun cutNote(left: Int, serverCut: Boolean): String = when {
            serverCut -> "\n\n_${words.cutUnknown}_"
            left > 0 -> "\n\n_${words.cut(left)}_"
            else -> ""
        }

        for (item in items) {
            if (item.withdrawn) continue
            if (item.kind == "fold" || item.kind == "recap" || item.kind == "turn_duration") continue

            if (item.role == "user" && (item.kind == "text" || (item.kind == "image" && item.toolUseId.isNullOrEmpty()))) {
                val label = when {
                    item.injected != null -> words.persona
                    !item.from.isNullOrBlank() -> words.from(collapseSingleLine(redactForClipboard(item.from.orEmpty())))
                    else -> words.you
                }
                val serverCut = (item.fullSize ?: 0) > 0
                val body = when {
                    item.kind == "image" -> "_[${words.image}]_"
                    item.injected != null -> {
                        val parts = listOfNotNull(
                            item.injected?.line?.let(::redactForClipboard)?.trim()?.takeIf(String::isNotEmpty),
                            item.injected?.detail?.let(::redactForClipboard)?.trim()?.takeIf(String::isNotEmpty),
                        )
                        parts.joinToString("\n\n")
                    }
                    else -> {
                        val rawWithoutRecovery = stripCompactionRecoveryContexts(item.text.orEmpty())
                        val cleaned = redactForClipboard(stripHubCutSuffix(rawWithoutRecovery, serverCut)).trim()
                        when {
                            cleaned.isNotEmpty() -> cleaned + cutNote(0, serverCut)
                            serverCut -> "_${words.cutUnknown}_"
                            else -> ""
                        }
                    }
                }
                if (body.isEmpty()) continue
                emitHeading("user:$label:${item.clientMsgId ?: item.id}", label, item.ts)
                emitBlock(body)
                continue
            }

            if (item.kind == "notice" || item.role == "system") {
                val noticeText = redactForClipboard(item.text.orEmpty()).trim()
                if (noticeText.isEmpty()) continue
                speaker = ""
                emitBlock("_${NEWLINE_REGEX.replace(noticeText, " ")}_")
                continue
            }

            // Agent items
            when {
                item.kind == "text" -> {
                    val serverCut = (item.fullSize ?: 0) > 0
                    val cleaned = redactForClipboard(stripHubCutSuffix(item.text.orEmpty(), serverCut)).trim()
                    if (cleaned.isEmpty()) continue
                    emitAgentHeading(item)
                    emitBlock(cleaned + cutNote(0, serverCut))
                }
                item.kind == "image" && item.toolUseId.isNullOrEmpty() -> {
                    emitAgentHeading(item)
                    emitBlock("_[${words.image}]_")
                }
                item.kind == "visualization" || item.id in visualizationMetaByItemId -> {
                    emitAgentHeading(item)
                    val viz = visualizationMetaByItemId[item.id]
                    val title = viz?.title?.trim()?.takeIf(String::isNotEmpty)
                    val fileName = viz?.path
                        ?.trimEnd('/', '\\')
                        ?.substringAfterLast('/')
                        ?.substringAfterLast('\\')
                        ?.takeIf(String::isNotEmpty)
                    val name = (title ?: fileName)?.let { collapseSingleLine(redactForClipboard(it)) }.orEmpty()
                    emitBlock(if (name.isNotEmpty()) "_[${words.visualization}: $name]_" else "_[${words.visualization}]_")
                }
                !includeWork -> continue
                item.kind == "thinking" -> {
                    val serverCut = (item.fullSize ?: 0) > 0
                    val cleaned = redactForClipboard(stripHubCutSuffix(item.text.orEmpty(), serverCut)).trim()
                    if (cleaned.isEmpty() && !serverCut) continue
                    emitAgentHeading(item)
                    val content = if (cleaned.isNotEmpty()) cleaned + cutNote(0, serverCut) else "_${words.cutUnknown}_"
                    emitBlock("<details>\n<summary>${summaryText(words.thinking)}</summary>\n\n$content\n\n</details>")
                }
                item.kind == "tool_use" -> {
                    emitAgentHeading(item)
                    val parts = ArrayList<String>(10)
                    parts += "<details>\n<summary>${toolSummaryLine(item)}</summary>"
                    parts += ""
                    val toolInputEl = item.toolInput
                    val hasNonEmptyInput = when (toolInputEl) {
                        null, JsonNull -> false
                        is JsonObject -> toolInputEl.isNotEmpty()
                        is JsonArray -> toolInputEl.isNotEmpty()
                        else -> true
                    }
                    if (hasNonEmptyInput && toolInputEl != null) {
                        val rawJson = redactForClipboard(
                            EXPORT_PRETTY_JSON.encodeToString(JsonElement.serializer(), toolInputEl),
                        )
                        val (clipped, left) = clipCodePoints(rawJson, EXPORT_INPUT_MAX_CODEPOINTS)
                        parts += "**${words.input}**"
                        parts += ""
                        parts += fencedBlock(clipped, "json") + cutNote(left, false)
                        parts += ""
                    }
                    val useId = item.toolUseId
                    val matchedResult = useId?.let(results::get)
                    val matchedImages = useId?.let(toolImages::get).orEmpty()
                    if (matchedResult != null || matchedImages.isNotEmpty()) {
                        if (matchedResult != null) written.add(matchedResult.id)
                        for (img in matchedImages) written.add(img.id)
                        parts.addAll(formatToolResultParts(matchedResult, matchedImages.size, words, ::cutNote))
                    }
                    parts += "</details>"
                    emitBlock(parts.joinToString("\n"))
                }
                item.kind == "tool_result" && item.id !in written -> {
                    val matchedImages = item.toolUseId?.let(toolImages::get).orEmpty()
                    for (img in matchedImages) written.add(img.id)
                    emitAgentHeading(item)
                    val summary = summaryText(if (item.isError == true) words.error else words.result)
                    val blockParts = ArrayList<String>(10)
                    blockParts += "<details>\n<summary>$summary</summary>"
                    blockParts += ""
                    blockParts.addAll(formatToolResultParts(item, matchedImages.size, words, ::cutNote))
                    blockParts += "</details>"
                    emitBlock(blockParts.joinToString("\n"))
                }
                item.kind == "image" && !item.toolUseId.isNullOrEmpty() && item.id !in written -> {
                    val matchedImages = toolImages[item.toolUseId].orEmpty().ifEmpty { listOf(item) }
                    for (img in matchedImages) written.add(img.id)
                    emitAgentHeading(item)
                    val blockParts = ArrayList<String>(8)
                    blockParts += "<details>\n<summary>${summaryText(words.result)}</summary>"
                    blockParts += ""
                    blockParts.addAll(formatToolResultParts(null, matchedImages.size, words, ::cutNote))
                    blockParts += "</details>"
                    emitBlock(blockParts.joinToString("\n"))
                }
            }
        }

        val full = out.joinToString("\n").trimEnd() + "\n"
        return enforceMaxExportChars(full, maxChars)
    }
}
