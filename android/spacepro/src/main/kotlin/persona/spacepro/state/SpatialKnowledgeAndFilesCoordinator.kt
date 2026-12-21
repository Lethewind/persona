package persona.spacepro.state

import java.util.Locale
import kotlin.math.floor
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.InlineFileBudget
import persona.core.contracts.api.InlineFileTooLarge
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MinutesAction
import persona.core.contracts.api.MinutesItem
import persona.core.contracts.api.RecordingMinutes
import persona.core.contracts.api.SessionDirectory
import persona.core.contracts.api.SessionFileContent
import persona.core.contracts.api.SessionFileEntry
import persona.core.contracts.api.SessionFiles
import persona.core.contracts.api.SessionGitCommit
import persona.core.contracts.api.SessionGitDiff
import persona.core.contracts.api.SessionGitFile
import persona.core.contracts.api.SessionGitStatus
import persona.core.contracts.api.TopicPoint
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubFailure
import persona.core.hub.HubSessionFiles
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin helpers and Demo parity fixtures for the Wave 7 native Knowledge workbench,
 * Git Changes / Unified Diff inspector, and Wave 29 Session File Browser & Bounded Preview viewer.
 */
object SpatialKnowledgeFilesModel {
    /** Inline file preview byte ceiling passed to [SessionFiles.boundedFile] (512 KiB). */
    const val MAX_INLINE_PREVIEW_BYTES = 512 * 1024

    /** Rendered character cap for smooth spatial Markdown / code presentation. */
    const val MAX_PREVIEW_RENDER_CHARS = 128 * 1024

    /** Maximum file paths requested from `fs/find` per folder index. */
    const val FIND_FILES_LIMIT = 250

    /** Maximum search matches rendered in the spatial results list. */
    const val MAX_FIND_RESULTS_DISPLAY = 60

    /** TTL for cached per-folder `fs/find` indexes. */
    const val FIND_CACHE_TTL_MS = 60_000L

    /** Maximum cached folder search indexes held in memory at once. */
    const val MAX_FIND_CACHE_ENTRIES = 8

    private const val DEMO_REPO_ROOT = "/workspace/persona"
    private val WINDOWS_DRIVE_REGEX = Regex("^[A-Za-z]:([\\\\/]|$)")
    private val MARKDOWN_EXTENSIONS = setOf("md", "markdown", "mdx")
    private val CODE_LANGUAGE_BY_EXT = mapOf(
        "kt" to "kotlin",
        "kts" to "kotlin",
        "java" to "java",
        "go" to "go",
        "rs" to "rust",
        "py" to "python",
        "ts" to "typescript",
        "tsx" to "typescript",
        "js" to "javascript",
        "jsx" to "javascript",
        "mjs" to "javascript",
        "cjs" to "javascript",
        "json" to "json",
        "jsonl" to "json",
        "yaml" to "yaml",
        "yml" to "yaml",
        "toml" to "toml",
        "xml" to "xml",
        "plist" to "xml",
        "svg" to "xml",
        "html" to "html",
        "htm" to "html",
        "css" to "css",
        "scss" to "css",
        "sh" to "bash",
        "bash" to "bash",
        "zsh" to "bash",
        "sql" to "sql",
        "c" to "c",
        "h" to "c",
        "cpp" to "cpp",
        "cc" to "cpp",
        "cxx" to "cpp",
        "hpp" to "cpp",
        "swift" to "swift",
        "rb" to "ruby",
        "php" to "php",
        "dart" to "dart",
        "diff" to "diff",
        "patch" to "diff",
        "proto" to "protobuf",
        "gradle" to "groovy",
        "ini" to "ini",
        "cfg" to "ini",
        "conf" to "ini",
        "properties" to "ini",
        "env" to "ini",
        "pro" to "text",
        "txt" to "text",
    )
    private val CODE_LANGUAGE_BY_BASENAME = mapOf(
        "dockerfile" to "dockerfile",
        "makefile" to "makefile",
        "cmakelists.txt" to "cmake",
        "jenkinsfile" to "groovy",
        "podfile" to "ruby",
        "gemfile" to "ruby",
        "build" to "python",
        "workspace" to "python",
    )
    private val EXTRA_TEXT_MIMES = setOf(
        "application/json",
        "application/ld+json",
        "application/xml",
        "application/javascript",
        "application/x-javascript",
        "application/typescript",
        "application/yaml",
        "application/x-yaml",
        "application/toml",
        "application/x-sh",
        "application/sql",
        "application/graphql",
    )

    /** Primary Knowledge kinds displayed in the spatial filter strip. */
    val PrimaryKinds: List<KnowledgeKind> = listOf(
        KnowledgeKind.Projects,
        KnowledgeKind.People,
        KnowledgeKind.Topics,
        KnowledgeKind.Docs,
        KnowledgeKind.Recordings,
    )

    /** Builds credential-redacted plain text suitable for 1-pinch clipboard copy from a Knowledge detail view. */
    fun formatKnowledgeCopyText(response: KnowledgeDetailResponse): String {
        val d = response.detail
        val sections = mutableListOf<String>()
        sections += "${d.kind}/${d.id}"
        d.summary?.trim()?.takeIf(String::isNotEmpty)?.let { sections += it }
        d.minutes?.markdown?.trim()?.takeIf(String::isNotEmpty)?.let { sections += it }
        d.points?.takeIf { it.isNotEmpty() }?.let { pts ->
            sections += pts.joinToString("\n") { pt ->
                val prefix = pt.kind.takeIf(String::isNotBlank)?.let { "[$it] " }.orEmpty()
                "- $prefix${pt.text}"
            }
        }
        return ShareRedact.stripHubCredentialsInText(sections.joinToString("\n\n"))
    }

    /** Parses a search hit path mirroring `KnowledgeHit.reference()` (strips `.json` only on 2-part paths). */
    fun parseHitTarget(path: String): Pair<KnowledgeKind, String>? {
        val parts = path.trim().removePrefix("/").split('/').filter(String::isNotBlank)
        if (parts.size < 2 || parts.any { it == "." || it == ".." }) return null
        val kind = KnowledgeKind.fromWire(parts[0]) ?: return null
        val rawId = if (parts.size == 2 && parts[1].endsWith(".json")) {
            parts[1].removeSuffix(".json")
        } else {
            parts[1]
        }
        if (rawId.isBlank()) return null
        return kind to rawId
    }

    /** Sorts changed git files with conflicts first, then modified/staged, then untracked/deleted. */
    fun sortChangedFiles(files: List<SessionGitFile>): List<SessionGitFile> =
        files.sortedWith(
            compareBy<SessionGitFile>(
                { gitFileRank(it) },
                { it.path.lowercase() },
            ),
        )

    private fun gitFileRank(file: SessionGitFile): Int = when {
        file.conflicted -> 0
        file.staged -> 1
        file.letter == "M" -> 2
        file.untracked -> 3
        file.letter == "D" -> 4
        else -> 5
    }

    /** Wraps unified diff text in a fenced `diff` block using a fence longer than any backtick run inside. */
    fun wrapDiffAsMarkdownFence(rawDiff: String): String {
        val redacted = ShareRedact.stripHubCredentialsInText(rawDiff).trimEnd()
        val fence = safeBacktickFence(redacted)
        return "${fence}diff\n$redacted\n$fence"
    }

    private fun safeBacktickFence(content: String): String {
        var maxRun = 0
        var run = 0
        for (i in content.indices) {
            if (content[i] == '`') {
                run++
                if (run > maxRun) maxRun = run
            } else {
                run = 0
            }
        }
        return "`".repeat(maxOf(3, maxRun + 1))
    }

    /** Whether [path] uses Windows drive (`C:\...`) or UNC (`\\server\share...`) syntax. */
    fun isWindowsPath(path: String): Boolean {
        val trimmed = path.trim()
        return WINDOWS_DRIVE_REGEX.containsMatchIn(trimmed) || trimmed.startsWith("\\\\")
    }

    /**
     * Normalizes a POSIX, home-relative (`~`), or Windows path by collapsing redundant separators, `.`, and `..`
     * without climbing past its root anchor (`/`, `~`, `C:\`, or `\\server\share`). Returns `""` on blank or NUL input.
     */
    fun normalizeRemotePath(path: String): String {
        if (path.indexOf('\u0000') >= 0) return ""
        val trimmed = path.trim()
        if (trimmed.isEmpty()) return ""
        if (trimmed.startsWith("\\\\")) {
            val rawParts = trimmed.substring(2).replace('/', '\\').split('\\').filter(String::isNotEmpty)
            if (rawParts.size < 2) return ""
            val anchor = "\\\\${rawParts[0]}\\${rawParts[1]}"
            val rest = ArrayDeque<String>()
            for (part in rawParts.drop(2)) {
                when (part) {
                    "." -> Unit
                    ".." -> rest.removeLastOrNull()
                    else -> rest.addLast(part)
                }
            }
            return if (rest.isEmpty()) anchor else "$anchor\\${rest.joinToString("\\")}"
        }
        if (WINDOWS_DRIVE_REGEX.containsMatchIn(trimmed)) {
            val drive = trimmed.substring(0, 2)
            val restRaw = trimmed.substring(2).replace('/', '\\')
            val parts = ArrayDeque<String>()
            for (part in restRaw.split('\\')) {
                when (part) {
                    "", "." -> Unit
                    ".." -> parts.removeLastOrNull()
                    else -> parts.addLast(part)
                }
            }
            return if (parts.isEmpty()) "$drive\\" else "$drive\\${parts.joinToString("\\")}"
        }
        val home = trimmed == "~" || trimmed.startsWith("~/")
        val absolute = trimmed.startsWith("/")
        if (home || absolute) {
            val bodyRaw = if (home) trimmed.removePrefix("~") else trimmed
            val parts = ArrayDeque<String>()
            for (part in bodyRaw.split('/')) {
                when (part) {
                    "", "." -> Unit
                    ".." -> parts.removeLastOrNull()
                    else -> parts.addLast(part)
                }
            }
            val body = parts.joinToString("/")
            return when {
                home -> if (body.isEmpty()) "~" else "~/$body"
                else -> "/$body"
            }
        }
        val parts = ArrayDeque<String>()
        for (part in trimmed.split('/')) {
            when (part) {
                "", "." -> Unit
                ".." -> if (parts.isNotEmpty() && parts.last() != "..") parts.removeLast() else parts.addLast("..")
                else -> parts.addLast(part)
            }
        }
        return if (parts.isEmpty()) "." else parts.joinToString("/")
    }

    /** Display basename for a remote directory or file path. */
    fun pathBasename(path: String): String {
        val norm = normalizeRemotePath(path)
        if (norm.isEmpty()) return ""
        if (norm == "/" || norm == "~") return norm
        if (WINDOWS_DRIVE_REGEX.containsMatchIn(norm)) {
            val trimmed = norm.trimEnd('\\')
            if (trimmed.length == 2 && trimmed[1] == ':') return "$trimmed\\"
            return trimmed.substringAfterLast('\\')
        }
        if (norm.startsWith("\\\\")) {
            val parts = norm.substring(2).split('\\').filter(String::isNotEmpty)
            return if (parts.size <= 2) norm else parts.last()
        }
        return norm.trimEnd('/').substringAfterLast('/').ifEmpty { norm }
    }

    /** Parent folder of [path], or `null` when already at the root anchor (`/`, `~`, `C:\`, `\\server\share`). */
    fun parentRemotePath(path: String): String? {
        val norm = normalizeRemotePath(path)
        if (norm.isEmpty() || norm == "/" || norm == "~" || norm == ".") return null
        if (norm.startsWith("\\\\")) {
            val parts = norm.substring(2).split('\\').filter(String::isNotEmpty)
            if (parts.size <= 2) return null
            return "\\\\${parts.dropLast(1).joinToString("\\")}"
        }
        if (WINDOWS_DRIVE_REGEX.containsMatchIn(norm)) {
            if (norm.length <= 3) return null
            val idx = norm.lastIndexOf('\\')
            return when {
                idx <= 2 -> "${norm.substring(0, 2)}\\"
                else -> norm.substring(0, idx)
            }
        }
        val idx = norm.lastIndexOf('/')
        return when {
            idx < 0 -> null
            idx == 0 -> "/"
            else -> norm.substring(0, idx)
        }
    }

    /** Whether [path] equals [root] or is located inside [root]. */
    fun isWithinRemotePath(path: String, root: String): Boolean {
        val normPath = normalizeRemotePath(path)
        val normRoot = normalizeRemotePath(root)
        if (normPath.isEmpty() || normRoot.isEmpty()) return false
        if (isWindowsPath(normRoot)) {
            if (!isWindowsPath(normPath)) return false
            val pLower = normPath.lowercase(Locale.ROOT)
            val rLower = normRoot.lowercase(Locale.ROOT)
            if (pLower == rLower) return true
            val prefix = if (rLower.endsWith("\\")) rLower else "$rLower\\"
            return pLower.startsWith(prefix)
        }
        if (normRoot == "/") return normPath.startsWith("/")
        return normPath == normRoot || normPath.startsWith("$normRoot/")
    }

    /**
     * Safely resolves a single directory listing entry [entryName] inside [directoryPath].
     * Rejects empty names, NUL bytes, `.`, `..`, and embedded path separators.
     */
    fun resolveEntryPath(directoryPath: String, entryName: String): String? {
        val base = normalizeRemotePath(directoryPath)
        if (base.isEmpty()) return null
        if (entryName.isEmpty() || entryName.indexOf('\u0000') >= 0) return null
        if (entryName == "." || entryName == ".." || entryName.contains('/') || entryName.contains('\\')) return null
        return joinNormalized(base, entryName)
    }

    /**
     * Safely resolves a relative path returned by `fs/find` underneath [rootDir].
     * Rejects NUL bytes, absolute paths, Windows drive prefixes, and any `..` traversal segment.
     */
    fun resolveRelativeFindPath(rootDir: String, relativePath: String): String? {
        val base = normalizeRemotePath(rootDir)
        if (base.isEmpty()) return null
        if (relativePath.indexOf('\u0000') >= 0) return null
        val trimmed = relativePath.trim()
        if (trimmed.isEmpty()) return null
        if (trimmed.startsWith("/") || trimmed.startsWith("\\") || trimmed == "~" || trimmed.startsWith("~/")) return null
        if (WINDOWS_DRIVE_REGEX.containsMatchIn(trimmed)) return null
        val segments = trimmed.split('/', '\\').filter { it.isNotEmpty() && it != "." }
        if (segments.isEmpty() || segments.any { it == ".." }) return null
        var current = base
        for (segment in segments) {
            current = joinNormalized(current, segment)
        }
        return current
    }

    private fun joinNormalized(base: String, child: String): String {
        val sep = if (isWindowsPath(base)) '\\' else '/'
        return if (base.endsWith(sep)) "$base$child" else "$base$sep$child"
    }

    /**
     * Builds clickable `(label, fullPath)` breadcrumb segments from [root] down to [current], or from the filesystem
     * anchor down to [current] when the user has navigated outside [root].
     */
    fun breadcrumbSegments(root: String, current: String): List<Pair<String, String>> {
        val normCurrent = normalizeRemotePath(current)
        if (normCurrent.isEmpty()) return emptyList()
        val normRoot = normalizeRemotePath(root)
        if (normRoot.isNotEmpty() && isWithinRemotePath(normCurrent, normRoot)) {
            val out = mutableListOf(pathBasename(normRoot) to normRoot)
            if (normCurrent == normRoot) return out
            val sep = if (isWindowsPath(normRoot)) '\\' else '/'
            val relStart = if (normRoot.endsWith(sep)) normRoot.length else normRoot.length + 1
            val rel = normCurrent.substring(relStart)
            var cursor = normRoot
            for (part in rel.split(sep).filter(String::isNotEmpty)) {
                cursor = joinNormalized(cursor, part)
                out += part to cursor
            }
            return out
        }
        if (normCurrent.startsWith("\\\\")) {
            val parts = normCurrent.substring(2).split('\\').filter(String::isNotEmpty)
            if (parts.size < 2) return listOf(normCurrent to normCurrent)
            val anchor = "\\\\${parts[0]}\\${parts[1]}"
            val out = mutableListOf(anchor to anchor)
            var cursor = anchor
            for (part in parts.drop(2)) {
                cursor = "$cursor\\$part"
                out += part to cursor
            }
            return out
        }
        if (WINDOWS_DRIVE_REGEX.containsMatchIn(normCurrent)) {
            val anchor = "${normCurrent.substring(0, 2)}\\"
            val out = mutableListOf(anchor to anchor)
            var cursor = anchor
            for (part in normCurrent.substring(anchor.length).split('\\').filter(String::isNotEmpty)) {
                cursor = joinNormalized(cursor, part)
                out += part to cursor
            }
            return out
        }
        val anchor = when {
            normCurrent == "~" || normCurrent.startsWith("~/") -> "~"
            normCurrent.startsWith("/") -> "/"
            else -> ""
        }
        if (anchor.isEmpty()) return listOf(normCurrent to normCurrent)
        val out = mutableListOf(anchor to anchor)
        val tail = if (anchor == "/") normCurrent.removePrefix("/") else normCurrent.removePrefix("~").removePrefix("/")
        var cursor = anchor
        for (part in tail.split('/').filter(String::isNotEmpty)) {
            cursor = joinNormalized(cursor, part)
            out += part to cursor
        }
        return out
    }

    /** Sorts directory entries deterministically with folders first, then case-insensitive name. */
    fun sortDirectoryEntries(entries: List<SessionFileEntry>): List<SessionFileEntry> =
        entries.sortedWith(
            compareBy<SessionFileEntry>(
                { !it.dir },
                { it.name.lowercase(Locale.ROOT) },
                { it.name },
            ),
        )

    /** Formats a non-negative byte size in binary units (`0 B`, `940 B`, `1.5 KB`, `12 MB`). */
    fun formatFileSize(bytes: Long): String {
        if (bytes <= 0L) return "0 B"
        if (bytes < 1024L) return "$bytes B"
        val units = arrayOf("KB", "MB", "GB", "TB")
        var value = bytes / 1024.0
        var unitIdx = 0
        while (value >= 1024.0 && unitIdx < units.lastIndex) {
            value /= 1024.0
            unitIdx++
        }
        return if (value < 10.0) {
            String.format(Locale.ROOT, "%.1f %s", value, units[unitIdx])
        } else {
            String.format(Locale.ROOT, "%.0f %s", floor(value), units[unitIdx])
        }
    }

    fun isMarkdownPath(path: String): Boolean {
        val ext = pathBasename(path).substringAfterLast('.', "").lowercase(Locale.ROOT)
        return ext in MARKDOWN_EXTENSIONS
    }

    fun detectCodeFenceLanguage(path: String): String {
        val base = pathBasename(path)
        if (base.isEmpty()) return "text"
        val lowerBase = base.lowercase(Locale.ROOT)
        CODE_LANGUAGE_BY_BASENAME[lowerBase]?.let { return it }
        val dot = lowerBase.lastIndexOf('.')
        if (dot < 0 || dot == lowerBase.lastIndex) return "text"
        val ext = lowerBase.substring(dot + 1)
        return CODE_LANGUAGE_BY_EXT[ext] ?: "text"
    }

    /** Detects streamed, base64-only, non-text MIME, or NUL-containing binary payloads. */
    fun isBinaryPreview(content: SessionFileContent): Boolean {
        if (content.stream) return true
        val text = content.text
        if (text != null) return text.indexOf('\u0000') >= 0
        if (!content.data.isNullOrEmpty()) return true
        val mime = content.mime?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT).orEmpty()
        if (mime.isNotEmpty() && !isTextMime(mime)) return true
        return false
    }

    private fun isTextMime(mime: String): Boolean =
        mime.startsWith("text/") ||
            mime in EXTRA_TEXT_MIMES ||
            mime.endsWith("+json") ||
            mime.endsWith("+xml")

    /** Returns credential-redacted plain text safe for 1-pinch clipboard copy. */
    fun formatPreviewCopyText(rawText: String): String =
        ShareRedact.stripHubCredentialsInText(rawText)

    /**
     * Prepares credential-redacted Markdown for rendering [rawText] in [SpatialMarkdownText].
     * Markdown documents render directly; source/config files are wrapped in a dynamic backtick fence
     * tagged with [detectCodeFenceLanguage]. Returns `(markdown, clippedForDisplay)`.
     */
    fun wrapFilePreviewAsMarkdown(path: String, rawText: String): Pair<String, Boolean> {
        val redacted = ShareRedact.stripHubCredentialsInText(rawText)
            .replace("\r\n", "\n")
            .replace('\r', '\n')
        val clipped = redacted.length > MAX_PREVIEW_RENDER_CHARS
        val bounded = if (clipped) {
            var end = MAX_PREVIEW_RENDER_CHARS
            if (end > 0 && Character.isHighSurrogate(redacted[end - 1])) end--
            redacted.substring(0, end)
        } else {
            redacted
        }
        if (isMarkdownPath(path)) return bounded to clipped
        val body = bounded.trimEnd()
        val fence = safeBacktickFence(body)
        val lang = detectCodeFenceLanguage(path)
        return "$fence$lang\n$body\n$fence" to clipped
    }

    /** Ranks and filters relative paths from `fs/find` (or local folder entries) against a multi-token query. */
    fun filterFindCandidates(
        paths: List<String>,
        query: String,
        maxResults: Int = MAX_FIND_RESULTS_DISPLAY,
    ): List<String> {
        val tokens = query.trim().lowercase(Locale.ROOT).split(Regex("\\s+")).filter(String::isNotEmpty)
        if (tokens.isEmpty() || maxResults <= 0) return emptyList()
        val firstToken = tokens.first()
        return paths
            .asSequence()
            .filter { candidate ->
                val lower = candidate.lowercase(Locale.ROOT)
                tokens.all { token -> lower.contains(token) }
            }
            .sortedWith(
                compareBy<String>(
                    { candidate ->
                        val base = candidate.substringAfterLast('/').substringAfterLast('\\').lowercase(Locale.ROOT)
                        if (tokens.all { base.contains(it) }) 0 else 1
                    },
                    { candidate ->
                        val base = candidate.substringAfterLast('/').substringAfterLast('\\').lowercase(Locale.ROOT)
                        if (base.startsWith(firstToken)) 0 else 1
                    },
                    { it.length },
                    { it.lowercase(Locale.ROOT) },
                ),
            )
            .take(maxResults)
            .toList()
    }

    fun demoEntries(kind: KnowledgeKind): List<KnowledgeEntry> = when (kind) {
        KnowledgeKind.Projects -> listOf(
            KnowledgeEntry(
                kind = "projects",
                id = "pico-space-pro",
                name = "PICO Space Pro",
                oneLine = "Cloud Crystal spatial client for PICO OS 6 with multi-window agents and live VT terminals",
                importance = "high",
                tags = listOf("spatial", "android", "pico"),
                updated = "2026-12-17",
            ),
            KnowledgeEntry(
                kind = "projects",
                id = "persona-core",
                name = "Persona Server Core",
                oneLine = "Self-hosted SuperAgent hub, real-time WS protocol, and cross-device pairing",
                importance = "high",
                tags = listOf("hub", "protocol"),
                updated = "2026-12-16",
            ),
        )
        KnowledgeKind.People -> listOf(
            KnowledgeEntry(
                kind = "people",
                id = "alex-chen",
                name = "Alex Chen",
                oneLine = "Spatial Systems Lead · PICO OS 6 compositor & ergonomics reviewer",
                tags = listOf("spatial", "design"),
                updated = "2026-12-15",
            ),
        )
        KnowledgeKind.Topics -> listOf(
            KnowledgeEntry(
                kind = "topics",
                id = "cloud-crystal-ergonomics",
                name = "Cloud Crystal Ergonomics",
                oneLine = "Single-layer glass, >= 60 dp gaze-pinch targets, and zero autoFocus rules",
                tags = listOf("design-system", "accessibility"),
                updated = "2026-12-17",
            ),
        )
        KnowledgeKind.Docs -> listOf(
            KnowledgeEntry(
                kind = "docs",
                id = "release-preflight",
                name = "16 KB ELF & Store Preflight Guide",
                oneLine = "Checklist for arm64-v8a packaging, ELF alignment, and trilingual copy parity",
                tags = listOf("release", "qa"),
                updated = "2026-12-14",
            ),
        )
        KnowledgeKind.Recordings -> listOf(
            KnowledgeEntry(
                kind = "recordings",
                id = "weekly-spatial-sync",
                name = "Weekly Spatial UX Sync",
                oneLine = "Reviewed native workbenches, ANSI terminal scrollback, and Reduce Motion rollout",
                tags = listOf("meeting", "spatial"),
                updated = "2026-12-16",
            ),
        )
        else -> emptyList()
    }

    fun demoDetail(kind: KnowledgeKind, id: String): KnowledgeDetailResponse {
        val entry = demoEntries(kind).firstOrNull { it.id == id }
        val detail = when (kind) {
            KnowledgeKind.Topics -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}\n\n- Keep primary hit targets **>= 60 dp** and compact targets **>= 56 dp**.\n- Preserve canonical status hues across Light and Dark Cloud Crystal surfaces.",
                points = listOf(
                    TopicPoint(
                        id = "pt-1",
                        kind = "practice",
                        text = "Prefer native Cloud Crystal panes over embedded WebViews for high-frequency daily views.",
                        confirmed = "2026-12-17",
                    ),
                    TopicPoint(
                        id = "pt-2",
                        kind = "pitfall",
                        text = "Never call autoFocus on spatial text fields; hardware keyboards and gaze pinch should initiate focus explicitly.",
                        confirmed = "2026-12-16",
                    ),
                ),
            )
            KnowledgeKind.Recordings -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\nSummary of the spatial design review session.",
                minutes = RecordingMinutes(
                    title = entry?.name ?: "Weekly Spatial UX Sync",
                    time = "2026-12-16 14:00-14:45",
                    attendees = listOf("Tony", "Alex"),
                    points = listOf(
                        MinutesItem(text = "Native Token Usage and Extensions panes cut cold-open latency vs WebView.", who = "Tony"),
                        MinutesItem(text = "ANSI 256-color terminal scrollback verified in both Light and Dark modes.", who = "Alex"),
                    ),
                    decisions = listOf(
                        MinutesItem(text = "Retire embedded WebView as default for Knowledge while keeping the 1-pinch Web View escape hatch."),
                    ),
                    actions = listOf(
                        MinutesAction(id = "act-1", who = "Tony", what = "Verify read-only git diff viewer in Agent inspector", by = "Friday"),
                    ),
                    markdown = "# Weekly Spatial UX Sync\n\n- Native workbenches verified in Light and Dark Cloud Crystal.",
                ),
            )
            else -> KnowledgeDetail(
                kind = kind.wire,
                id = id,
                path = "${kind.wire}/$id.md",
                summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}\n\n### Highlights\n- Native Cloud Crystal spatial workbenches with 1-pinch Web View escape hatch.\n- Real-time ServerEvent updates and per-window slice isolation.",
                links = demoEntries(KnowledgeKind.Topics),
            )
        }
        return KnowledgeDetailResponse(detail = detail)
    }

    fun demoSearch(query: String): List<KnowledgeHit> {
        val q = query.trim().lowercase()
        if (q.isEmpty()) return emptyList()
        return PrimaryKinds.flatMap { demoEntries(it) }
            .filter { entry ->
                entry.name.lowercase().contains(q) ||
                    entry.oneLine.orEmpty().lowercase().contains(q) ||
                    entry.tags.orEmpty().any { it.lowercase().contains(q) }
            }
            .map { entry ->
                val hitPath = when (KnowledgeKind.fromWire(entry.kind)) {
                    KnowledgeKind.Docs, KnowledgeKind.Recordings -> "${entry.kind}/${entry.id}.json"
                    else -> "${entry.kind}/${entry.id}/summary.md"
                }
                KnowledgeHit(
                    path = hitPath,
                    line = "${entry.name} — ${entry.oneLine.orEmpty()}",
                )
            }
    }

    fun demoSessionFiles(sessionKey: SessionKey): SpatialSessionFilesState {
        val files = listOf(
            SessionGitFile(
                path = "android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialMarkdown.kt",
                index = "M",
                worktree = ".",
                added = 42,
                deleted = 8,
            ),
            SessionGitFile(
                path = "android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialThemeTokens.kt",
                index = ".",
                worktree = "M",
                added = 29,
                deleted = 4,
            ),
            SessionGitFile(
                path = "android/spacepro/src/test/kotlin/persona/spacepro/SpaceProWave7KnowledgeFilesTest.kt",
                index = "?",
                worktree = "?",
                added = 118,
                deleted = 0,
            ),
        )
        val commits = listOf(
            SessionGitCommit(
                hash = "d5906761b92a44bcfe402724cf2861fa806f41c3",
                short = "d5906761",
                subject = "feat(spacepro): real-time ServerEvent parity and slice isolation",
                author = "Tony",
                date = "2026-12-17",
            ),
            SessionGitCommit(
                hash = "eede0e6a0ac28894c460247b7ea833c10bd3372d",
                short = "eede0e6a",
                subject = "feat(spacepro): ANSI terminal scrollback and lightbox drag-pan",
                author = "Tony",
                date = "2026-12-17",
            ),
        )
        val demoBranch = "feat/${sessionKey.sessionId.take(12)}"
        return SpatialSessionFilesState(
            status = SessionGitStatus(
                isRepo = true,
                branch = demoBranch,
                upstream = "origin/$demoBranch",
                ahead = 2,
                behind = 1,
                stashes = 1,
                files = files,
                commits = commits,
            ),
            commits = commits,
            gitWriteSupported = true,
        )
    }

    fun demoDiffFor(path: String): SessionGitDiff = SessionGitDiff(
        path = path,
        diff = """
            diff --git a/$path b/$path
            --- a/$path
            +++ b/$path
            @@ -12,5 +12,7 @@
             fun renderSpatialSurface() {
            -    val alpha = 0.85f
            +    val alpha = 0.92f
            +    val reduceMotion = LocalSpatialReduceMotion.current
                 applyCloudCrystal(alpha)
             }
        """.trimIndent(),
        truncated = false,
    )

    fun demoSessionDirectory(cwd: String, requestedPath: String?): SessionDirectory {
        val root = normalizeRemotePath(cwd).ifEmpty { DEMO_REPO_ROOT }
        val target = requestedPath?.let(::normalizeRemotePath)?.takeIf(String::isNotEmpty) ?: root
        if (target != root && isWithinRemotePath(root, target)) {
            val sep = if (isWindowsPath(target)) '\\' else '/'
            val start = if (target.endsWith(sep)) target.length else target.length + 1
            val nextChild = root.substring(start).substringBefore(sep).takeIf(String::isNotEmpty)
            val ancestorEntries = if (nextChild != null) {
                listOf(SessionFileEntry(name = nextChild, dir = true, mtime = "2026-12-19T15:10:00Z"))
            } else {
                emptyList()
            }
            return SessionDirectory(path = target, entries = ancestorEntries, truncated = false)
        }
        val rel = when {
            target == root -> ""
            isWithinRemotePath(target, root) -> {
                val sep = if (isWindowsPath(root)) '\\' else '/'
                val start = if (root.endsWith(sep)) root.length else root.length + 1
                target.substring(start).replace('\\', '/')
            }
            else -> ""
        }
        val resolvedPath = if (rel.isEmpty()) root else resolveRelativeFindPath(root, rel) ?: root
        val entries = when (rel) {
            "" -> listOf(
                SessionFileEntry(name = "android", dir = true, mtime = "2026-12-19T14:20:00Z"),
                SessionFileEntry(name = "docs", dir = true, mtime = "2026-12-19T11:10:00Z"),
                SessionFileEntry(name = "scripts", dir = true, mtime = "2026-12-18T16:05:00Z"),
                SessionFileEntry(name = "README.md", size = 1840L, mtime = "2026-12-19T15:10:00Z"),
                SessionFileEntry(name = "CLAUDE.md", size = 2410L, mtime = "2026-12-19T14:55:00Z"),
                SessionFileEntry(name = "settings.gradle.kts", size = 920L, mtime = "2026-12-17T09:30:00Z"),
                SessionFileEntry(name = "spatial-logo.png", size = 48_120L, mtime = "2026-12-16T18:00:00Z"),
                SessionFileEntry(name = "capture-dump.bin", size = 1_240_000L, mtime = "2026-12-19T08:15:00Z"),
            )
            "android" -> listOf(
                SessionFileEntry(name = "spacepro", dir = true, mtime = "2026-12-19T15:00:00Z"),
                SessionFileEntry(name = "core", dir = true, mtime = "2026-12-18T19:40:00Z"),
                SessionFileEntry(name = "build.gradle.kts", size = 1510L, mtime = "2026-12-17T10:15:00Z"),
            )
            "android/spacepro" -> listOf(
                SessionFileEntry(name = "src", dir = true, mtime = "2026-12-19T15:00:00Z"),
                SessionFileEntry(name = "build.gradle.kts", size = 2190L, mtime = "2026-12-18T12:00:00Z"),
                SessionFileEntry(name = "proguard-rules.pro", size = 640L, mtime = "2026-12-14T08:00:00Z"),
            )
            "android/spacepro/src" -> listOf(
                SessionFileEntry(name = "SpatialSessionFilesPane.kt", size = 4820L, mtime = "2026-12-19T15:00:00Z"),
                SessionFileEntry(name = "SpatialThemeTokens.kt", size = 3650L, mtime = "2026-12-19T13:10:00Z"),
                SessionFileEntry(name = "SpatialMarkdown.kt", size = 6120L, mtime = "2026-12-19T11:45:00Z"),
            )
            "android/core" -> listOf(
                SessionFileEntry(name = "SessionFiles.kt", size = 3420L, mtime = "2026-12-18T19:40:00Z"),
            )
            "docs" -> listOf(
                SessionFileEntry(name = "spatial-ergonomics.md", size = 1620L, mtime = "2026-12-19T11:10:00Z"),
                SessionFileEntry(name = "protocol.md", size = 3200L, mtime = "2026-12-18T10:00:00Z"),
            )
            "scripts" -> listOf(
                SessionFileEntry(name = "preflight.sh", size = 810L, mtime = "2026-12-18T16:05:00Z"),
            )
            else -> emptyList()
        }
        return SessionDirectory(path = resolvedPath, entries = entries, truncated = false)
    }

    fun demoFindFiles(cwd: String, rootDir: String): List<String> {
        val root = normalizeRemotePath(cwd).ifEmpty { DEMO_REPO_ROOT }
        val allRel = listOf(
            "README.md",
            "CLAUDE.md",
            "settings.gradle.kts",
            "spatial-logo.png",
            "capture-dump.bin",
            "android/build.gradle.kts",
            "android/spacepro/build.gradle.kts",
            "android/spacepro/proguard-rules.pro",
            "android/spacepro/src/SpatialSessionFilesPane.kt",
            "android/spacepro/src/SpatialThemeTokens.kt",
            "android/spacepro/src/SpatialMarkdown.kt",
            "android/core/SessionFiles.kt",
            "docs/spatial-ergonomics.md",
            "docs/protocol.md",
            "scripts/preflight.sh",
        )
        val normTarget = normalizeRemotePath(rootDir).ifEmpty { root }
        if (normTarget == root || !isWithinRemotePath(normTarget, root)) return allRel
        val sep = if (isWindowsPath(root)) '\\' else '/'
        val start = if (root.endsWith(sep)) root.length else root.length + 1
        val prefix = normTarget.substring(start).replace('\\', '/') + "/"
        return allRel.filter { it.startsWith(prefix) }.map { it.removePrefix(prefix) }
    }

    /** Returns Demo file content or throws [InlineFileTooLarge] for the oversized binary fixture. */
    fun demoSessionFileContent(cwd: String, path: String): SessionFileContent {
        val normPath = normalizeRemotePath(path)
        val name = pathBasename(normPath)
        val demoDirs = setOf("android", "docs", "scripts", "spacepro", "core", "src")
        if (name in demoDirs && !name.contains('.')) {
            return SessionFileContent(path = normPath, name = name, isDir = true)
        }
        return when (name) {
            "capture-dump.bin" -> throw InlineFileTooLarge()
            "spatial-logo.png" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 48_120L,
                mime = "image/png",
                stream = true,
            )
            "README.md" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 1840L,
                mime = "text/markdown",
                text = """
                    # Persona for PICO Space Pro

                    Calm **Cloud Crystal** spatial cockpit for running multiple Persona agents, live VT terminals, and native workbenches on PICO OS 6.

                    ## Spatial Ergonomics
                    - Primary gaze-pinch targets stay `>= 60 dp`; compact controls stay `>= 56 dp`.
                    - Single-layer glass surfaces with high-contrast Light and Dark palettes.
                    - Zero `autoFocus` on spatial text inputs.

                    ## Session Files & Browser
                    Browse remote repository folders, search filenames under the active directory, and inspect bounded code or Markdown previews without leaving your headset.
                """.trimIndent(),
            )
            "CLAUDE.md" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 2410L,
                mime = "text/markdown",
                text = """
                    # Space Pro Module Guide

                    - Keep `android/spacepro/` isolated from core modules and governed shell chrome.
                    - Redact hub credentials on every clipboard copy and preview path.
                    - Verify arm64-v8a packaging and 16 KB ELF page alignment before release.
                """.trimIndent(),
            )
            "spatial-ergonomics.md" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 1620L,
                mime = "text/markdown",
                text = """
                    # Cloud Crystal Spatial Ergonomics

                    1. Preserve generous visual hierarchy and readable line heights (`>= 1.2x`).
                    2. Use 2-step confirmation for destructive mutations.
                    3. Keep transient feedback concise and accessible in English, Chinese, and Japanese.
                """.trimIndent(),
            )
            "SpatialSessionFilesPane.kt" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 4820L,
                mime = "text/x-kotlin",
                text = """
                    package persona.spacepro.ui

                    import androidx.compose.runtime.Composable
                    import persona.core.contracts.SessionKey
                    import persona.spacepro.state.SpatialSessionFilesState

                    @Composable
                    internal fun SpatialSessionFilesPane(
                        sessionKey: SessionKey,
                        filesState: SpatialSessionFilesState?,
                    ) {
                        // Renders Cloud Crystal Changes + Browse tabs with bounded previews.
                        val activeTab = filesState?.activeTab
                        checkNotNull(sessionKey.sessionId)
                    }
                """.trimIndent(),
            )
            "preflight.sh" -> SessionFileContent(
                path = normPath,
                name = name,
                size = 810L,
                mime = "text/x-shellscript",
                text = """
                    #!/usr/bin/env bash
                    set -euo pipefail
                    spacepro system preflight --apk android/spacepro/build/outputs/apk/debug/spacepro-debug.apk
                """.trimIndent(),
            )
            else -> SessionFileContent(
                path = normPath,
                name = name.ifEmpty { "file.txt" },
                size = 512L,
                mime = "text/plain",
                text = """
                    // Demo preview for $normPath
                    // Session workspace root: ${cwd.ifBlank { DEMO_REPO_ROOT }}
                    fun previewReady(): Boolean = true
                """.trimIndent(),
            )
        }
    }
}

private data class CachedSessionFindIndex(
    val files: List<String>,
    val truncated: Boolean,
    val cachedAtMs: Long,
)

/**
 * Coordinates Knowledge Base browsing/search/detail reads (`HttpKnowledgeRepository`) and
 * Agent Session Files / Git Diff / Repository File Browser inspection (`SessionFiles`),
 * guarded by [hubStorageLock] and monotonic hub lifecycle generations.
 */
internal class SpatialKnowledgeAndFilesCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeHubScopeLocked: () -> HubScope?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentLiveConnection: (Long, OkHttpHubConnection) -> Boolean,
    private val sessionFilesProvider: (OkHttpHubConnection?) -> SessionFiles? = { conn -> conn?.let(::HubSessionFiles) },
    private val nowMs: () -> Long = System::currentTimeMillis,
    private val searchDebounceMs: Long = SEARCH_DEBOUNCE_MS,
) {
    private val sessionFilesJobs = mutableMapOf<SessionKey, Job>()
    private val sessionFilesSeq = mutableMapOf<SessionKey, Long>()
    private val sessionDiffJobs = mutableMapOf<SessionKey, Job>()
    private val sessionDiffSeq = mutableMapOf<SessionKey, Long>()
    private val sessionDirJobs = mutableMapOf<SessionKey, Job>()
    private val sessionDirSeq = mutableMapOf<SessionKey, Long>()
    private val sessionFilePreviewJobs = mutableMapOf<SessionKey, Job>()
    private val sessionFilePreviewSeq = mutableMapOf<SessionKey, Long>()
    private val sessionFileFindJobs = mutableMapOf<SessionKey, Job>()
    private val sessionFileFindSeq = mutableMapOf<SessionKey, Long>()
    private val sessionFindIndexCache = LinkedHashMap<Pair<SessionKey, String>, CachedSessionFindIndex>(
        SpatialKnowledgeFilesModel.MAX_FIND_CACHE_ENTRIES,
        0.75f,
        true,
    )

    /** Cancels all in-flight jobs on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        sessionFilesJobs.values.forEach { it.cancel() }
        sessionFilesJobs.clear()
        sessionFilesSeq.clear()
        sessionDiffJobs.values.forEach { it.cancel() }
        sessionDiffJobs.clear()
        sessionDiffSeq.clear()
        sessionDirJobs.values.forEach { it.cancel() }
        sessionDirJobs.clear()
        sessionDirSeq.clear()
        sessionFilePreviewJobs.values.forEach { it.cancel() }
        sessionFilePreviewJobs.clear()
        sessionFilePreviewSeq.clear()
        sessionFileFindJobs.values.forEach { it.cancel() }
        sessionFileFindJobs.clear()
        sessionFileFindSeq.clear()
        sessionFindIndexCache.clear()
    }

    /**
     * Cancels any in-flight Git status/diff refresh for [sessionKey] and advances their sequence
     * tokens so no pre-write GET can overwrite a newer Git write result. Caller MUST hold
     * [hubStorageLock]. Returns true if an active status refresh job was cancelled.
     */
    internal fun invalidateSessionFilesRefreshLocked(sessionKey: SessionKey): Boolean {
        val activeRefresh = sessionFilesJobs.remove(sessionKey)
        val cancelledRefresh = activeRefresh?.isActive == true
        activeRefresh?.cancel()
        sessionFilesSeq[sessionKey] = (sessionFilesSeq[sessionKey] ?: 0L) + 1L
        sessionDiffJobs.remove(sessionKey)?.cancel()
        sessionDiffSeq[sessionKey] = (sessionDiffSeq[sessionKey] ?: 0L) + 1L
        state.update { current ->
            val prev = current.sessionFilesBySession[sessionKey] ?: return@update current
            if (!prev.loading && !prev.diffLoading) return@update current
            val clearInFlightDiff = prev.diffLoading
            current.copy(
                sessionFilesBySession = current.sessionFilesBySession + (
                    sessionKey to prev.copy(
                        loading = false,
                        diffLoading = false,
                        selectedDiffPath = if (clearInFlightDiff) null else prev.selectedDiffPath,
                        selectedDiffStaged = if (clearInFlightDiff) false else prev.selectedDiffStaged,
                        selectedDiff = if (clearInFlightDiff) null else prev.selectedDiff,
                    )
                ),
            )
        }
        return cancelledRefresh
    }

    fun refreshSessionFiles(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val filesSeq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.sessionFilesBySession[sessionKey]?.gitWriteBusy == true) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty()
            sessionFilesJobs.remove(sessionKey)?.cancel()
            filesSeq = (sessionFilesSeq[sessionKey] ?: 0L) + 1L
            sessionFilesSeq[sessionKey] = filesSeq
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession +
                        (sessionKey to prev.copy(loading = true, error = null)),
                )
            }
        }

        if (demo != null && connection == null) {
            val demoFiles = SpatialKnowledgeFilesModel.demoSessionFiles(sessionKey)
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFilesSeq[sessionKey] != filesSeq) return
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                status = prev.status ?: demoFiles.status,
                                commits = prev.commits.ifEmpty { demoFiles.commits },
                                gitWriteSupported = true,
                                loading = false,
                                error = null,
                            )
                        ),
                    )
                }
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFilesSeq[sessionKey] != filesSeq) return
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession +
                            (sessionKey to prev.copy(loading = false)),
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                val writable = filesApi.writesGit(sessionKey.machineId)
                coroutineScope {
                    val statusReq = async { filesApi.status(sessionKey.machineId, cwd) }
                    val logReq = async { runCatching { filesApi.log(sessionKey.machineId, cwd, skip = 0, limit = 15).commits }.getOrNull() }
                    val status = statusReq.await()
                    val commits = logReq.await()?.takeIf { it.isNotEmpty() } ?: status.commits
                    Triple(status, commits, writable)
                }
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionFilesSeq[sessionKey] != filesSeq) return@launch
                if (state.value.sessionFilesBySession[sessionKey]?.gitWriteBusy == true) return@launch
                sessionFilesJobs.remove(sessionKey)
                result.onSuccess { (status, commits, writable) ->
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        val reconciled = SpatialGitWriteModel.reconcileSelectedDiff(prev, status)
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    status = status,
                                    commits = commits,
                                    gitWriteSupported = writable,
                                    selectedDiffPath = reconciled.selectedDiffPath,
                                    selectedDiffStaged = reconciled.selectedDiffStaged,
                                    selectedDiff = reconciled.selectedDiff,
                                    loading = false,
                                    error = null,
                                )
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    loading = false,
                                    error = SpatialErrorFormatting.formatUserFacingError(failure, current.selectedLanguageTag),
                                )
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                sessionFilesSeq[sessionKey] == filesSeq
            ) {
                if (job.isActive) {
                    sessionFilesJobs[sessionKey] = job
                }
            } else {
                job.cancel()
            }
        }
    }

    fun toggleSessionFileDiff(sessionKey: SessionKey, path: String, staged: Boolean, expectedHubGen: Long? = null) {
        if (path.isBlank()) return
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val diffSeq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val existing = state.value.sessionFilesBySession[sessionKey]
            if (existing?.selectedDiffPath == path && existing.selectedDiffStaged == staged) {
                sessionDiffJobs.remove(sessionKey)?.cancel()
                sessionDiffSeq[sessionKey] = (sessionDiffSeq[sessionKey] ?: 0L) + 1L
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                selectedDiffPath = null,
                                selectedDiffStaged = false,
                                selectedDiff = null,
                                diffLoading = false,
                            )
                        ),
                    )
                }
                return
            }
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty()
            sessionDiffJobs.remove(sessionKey)?.cancel()
            diffSeq = (sessionDiffSeq[sessionKey] ?: 0L) + 1L
            sessionDiffSeq[sessionKey] = diffSeq
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(
                            selectedDiffPath = path,
                            selectedDiffStaged = staged,
                            selectedDiff = null,
                            diffLoading = true,
                        )
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(
                            selectedDiffPath = path,
                            selectedDiffStaged = staged,
                            selectedDiff = SpatialKnowledgeFilesModel.demoDiffFor(path),
                            diffLoading = false,
                        )
                    ),
                )
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            state.update { current ->
                val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to prev.copy(diffLoading = false)
                    ),
                )
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                filesApi.diff(sessionKey.machineId, cwd, path, staged)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionDiffSeq[sessionKey] != diffSeq) return@launch
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: return@update current
                    if (prev.selectedDiffPath != path || prev.selectedDiffStaged != staged) return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                selectedDiff = result.getOrNull(),
                                diffLoading = false,
                                error = err?.let {
                                    SpatialErrorFormatting.formatUserFacingError(it, current.selectedLanguageTag)
                                },
                            )
                        ),
                    )
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sessionDiffSeq[sessionKey] == diffSeq) {
                sessionDiffJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun selectSessionFilesTab(
        sessionKey: SessionKey,
        tab: SpatialSessionFilesTab,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val shouldLoadBrowse: Boolean
        val shouldLoadChanges: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val prev = state.value.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
            if (prev.activeTab == tab) return
            shouldLoadBrowse = tab == SpatialSessionFilesTab.Browse &&
                prev.directory == null &&
                !prev.dirLoading &&
                !prev.browseUnavailable
            shouldLoadChanges = tab == SpatialSessionFilesTab.Changes &&
                prev.status == null &&
                !prev.loading
            state.update { current ->
                val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (sessionKey to cur.copy(activeTab = tab)),
                )
            }
        }
        if (shouldLoadBrowse) {
            browseSessionDirectory(sessionKey = sessionKey, path = null, forceRefresh = false, expectedHubGen = hubGen)
        } else if (shouldLoadChanges) {
            refreshSessionFiles(sessionKey = sessionKey, expectedHubGen = hubGen)
        }
    }

    fun browseSessionDirectory(
        sessionKey: SessionKey,
        path: String? = null,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val targetPath: String
        val dirSeq: Long
        val activeSearchToRefresh: String?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (path != null && SpatialKnowledgeFilesModel.normalizeRemotePath(path).isEmpty()) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            val prev = state.value.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
            val requested = path?.let(SpatialKnowledgeFilesModel::normalizeRemotePath)?.takeIf(String::isNotEmpty)
            val fallback = prev.browsePath?.takeIf(String::isNotEmpty) ?: SpatialKnowledgeFilesModel.normalizeRemotePath(cwd)
            targetPath = requested ?: fallback
            val changedDir = prev.browsePath != null && targetPath.isNotEmpty() && prev.browsePath != targetPath
            sessionDirJobs.remove(sessionKey)?.cancel()
            dirSeq = (sessionDirSeq[sessionKey] ?: 0L) + 1L
            sessionDirSeq[sessionKey] = dirSeq
            sessionFilePreviewJobs.remove(sessionKey)?.cancel()
            sessionFilePreviewSeq[sessionKey] = (sessionFilePreviewSeq[sessionKey] ?: 0L) + 1L
            if (changedDir) {
                sessionFileFindJobs.remove(sessionKey)?.cancel()
                sessionFileFindSeq[sessionKey] = (sessionFileFindSeq[sessionKey] ?: 0L) + 1L
            }
            if (forceRefresh && targetPath.isNotEmpty()) {
                sessionFindIndexCache.remove(sessionKey to targetPath)
                prev.directory?.path?.takeIf(String::isNotEmpty)?.let {
                    sessionFindIndexCache.remove(sessionKey to it)
                }
            }
            activeSearchToRefresh = if (forceRefresh && !changedDir && prev.findQuery.isNotBlank()) prev.findQuery else null
            state.update { current ->
                val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to cur.copy(
                            browseRootPath = cur.browseRootPath ?: SpatialKnowledgeFilesModel.normalizeRemotePath(cwd).ifEmpty { null },
                            browsePath = targetPath.ifEmpty { cur.browsePath },
                            dirLoading = true,
                            dirError = null,
                            browseUnavailable = false,
                            previewPath = null,
                            previewContent = null,
                            previewLoading = false,
                            previewError = null,
                            previewTooLarge = false,
                            previewBinary = false,
                            findQuery = if (changedDir) "" else cur.findQuery,
                            findRootPath = if (changedDir) null else cur.findRootPath,
                            findResults = if (changedDir) emptyList() else cur.findResults,
                            findLoading = if (changedDir) false else cur.findLoading,
                            findTruncated = if (changedDir) false else cur.findTruncated,
                            findFallbackLocalOnly = if (changedDir) false else cur.findFallbackLocalOnly,
                            findError = if (changedDir) null else cur.findError,
                        )
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            val listing = SpatialKnowledgeFilesModel.demoSessionDirectory(cwd, targetPath.ifEmpty { null })
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionDirSeq[sessionKey] != dirSeq) return
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    val root = prev.browseRootPath ?: listing.path
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                browseRootPath = root,
                                browsePath = listing.path,
                                directory = listing,
                                dirLoading = false,
                                dirError = null,
                                browseUnavailable = false,
                            )
                        ),
                    )
                }
            }
            if (activeSearchToRefresh != null) {
                updateSessionFileSearch(sessionKey, activeSearchToRefresh, expectedHubGen = hubGen)
            }
            return
        }

        if (filesApi == null || cwd.isBlank() || targetPath.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionDirSeq[sessionKey] != dirSeq) return
                state.update { current ->
                    val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to prev.copy(
                                dirLoading = false,
                                browseUnavailable = cwd.isBlank(),
                            )
                        ),
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                filesApi.directory(sessionKey.machineId, cwd, targetPath)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var shouldReRunSearch = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionDirSeq[sessionKey] != dirSeq) return@launch
                result.onSuccess { listing ->
                    val resolved = SpatialKnowledgeFilesModel.normalizeRemotePath(listing.path).ifEmpty { targetPath }
                    val normCwd = SpatialKnowledgeFilesModel.normalizeRemotePath(cwd)
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        val updatedRoot = when {
                            prev.browseRootPath.isNullOrBlank() -> if (targetPath == normCwd) resolved else normCwd.ifEmpty { resolved }
                            prev.browseRootPath == targetPath -> resolved
                            else -> prev.browseRootPath
                        }
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    browseRootPath = updatedRoot,
                                    browsePath = resolved,
                                    directory = listing.copy(path = resolved),
                                    dirLoading = false,
                                    dirError = null,
                                    browseUnavailable = false,
                                )
                            ),
                        )
                    }
                    shouldReRunSearch = activeSearchToRefresh != null
                }.onFailure { failure ->
                    state.update { current ->
                        val prev = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to prev.copy(
                                    dirLoading = false,
                                    dirError = SpatialErrorFormatting.formatUserFacingError(
                                        failure,
                                        current.selectedLanguageTag,
                                    ),
                                )
                            ),
                        )
                    }
                }
            }
            if (shouldReRunSearch && activeSearchToRefresh != null) {
                updateSessionFileSearch(sessionKey, activeSearchToRefresh, expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sessionDirSeq[sessionKey] == dirSeq) {
                sessionDirJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun navigateSessionDirectoryUp(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val parent: String?
        val hubGen: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val prev = state.value.sessionFilesBySession[sessionKey]
            val currentPath = prev?.directory?.path?.ifBlank { prev.browsePath } ?: prev?.browsePath ?: return
            parent = SpatialKnowledgeFilesModel.parentRemotePath(currentPath)
        }
        if (parent != null) {
            browseSessionDirectory(sessionKey = sessionKey, path = parent, forceRefresh = false, expectedHubGen = hubGen)
        }
    }

    fun updateSessionFileSearch(
        sessionKey: SessionKey,
        query: String,
        expectedHubGen: Long? = null,
    ) {
        val trimmed = query.trim()
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val rootDir: String
        val findSeq: Long
        val cachedHit: CachedSessionFindIndex?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            val prev = state.value.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
            rootDir = prev.directory?.path?.takeIf(String::isNotBlank)
                ?: prev.browsePath?.takeIf(String::isNotBlank)
                ?: SpatialKnowledgeFilesModel.normalizeRemotePath(cwd)
            sessionFileFindJobs.remove(sessionKey)?.cancel()
            findSeq = (sessionFileFindSeq[sessionKey] ?: 0L) + 1L
            sessionFileFindSeq[sessionKey] = findSeq
            if (trimmed.isEmpty()) {
                state.update { current ->
                    val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to cur.copy(
                                findQuery = query,
                                findRootPath = null,
                                findResults = emptyList(),
                                findLoading = false,
                                findTruncated = false,
                                findFallbackLocalOnly = false,
                                findError = null,
                            )
                        ),
                    )
                }
                return
            }
            val now = nowMs()
            cachedHit = sessionFindIndexCache[sessionKey to rootDir]?.takeIf {
                now - it.cachedAtMs <= SpatialKnowledgeFilesModel.FIND_CACHE_TTL_MS
            }
            state.update { current ->
                val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to cur.copy(
                            findQuery = query,
                            findRootPath = rootDir.ifBlank { null },
                            findLoading = demo == null && filesApi != null && cachedHit == null,
                            findError = null,
                            findFallbackLocalOnly = false,
                        )
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            val allFiles = SpatialKnowledgeFilesModel.demoFindFiles(cwd, rootDir)
            val matches = SpatialKnowledgeFilesModel.filterFindCandidates(allFiles, trimmed)
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFileFindSeq[sessionKey] != findSeq) return
                state.update { current ->
                    val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    if (cur.findQuery.trim() != trimmed) return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to cur.copy(
                                findRootPath = rootDir.ifBlank { null },
                                findResults = matches,
                                findLoading = false,
                                findTruncated = false,
                                findFallbackLocalOnly = false,
                                findError = null,
                            )
                        ),
                    )
                }
            }
            return
        }

        if (filesApi == null || rootDir.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFileFindSeq[sessionKey] != findSeq) return
                state.update { current ->
                    val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to cur.copy(findLoading = false)
                        ),
                    )
                }
            }
            return
        }

        if (cachedHit != null) {
            val matches = SpatialKnowledgeFilesModel.filterFindCandidates(cachedHit.files, trimmed)
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return
                if (sessionFileFindSeq[sessionKey] != findSeq) return
                state.update { current ->
                    val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    if (cur.findQuery.trim() != trimmed) return@update current
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to cur.copy(
                                findRootPath = rootDir,
                                findResults = matches,
                                findLoading = false,
                                findTruncated = cachedHit.truncated,
                                findFallbackLocalOnly = false,
                                findError = null,
                            )
                        ),
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            if (searchDebounceMs > 0L) delay(searchDebounceMs)
            val result = runCatching {
                filesApi.findFiles(sessionKey.machineId, rootDir, SpatialKnowledgeFilesModel.FIND_FILES_LIMIT)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionFileFindSeq[sessionKey] != findSeq) return@launch
                result.onSuccess { fetched ->
                    val indexed = CachedSessionFindIndex(
                        files = fetched.files,
                        truncated = fetched.truncated,
                        cachedAtMs = nowMs(),
                    )
                    sessionFindIndexCache[sessionKey to rootDir] = indexed
                    while (sessionFindIndexCache.size > SpatialKnowledgeFilesModel.MAX_FIND_CACHE_ENTRIES) {
                        val eldest = sessionFindIndexCache.entries.firstOrNull()?.key ?: break
                        sessionFindIndexCache.remove(eldest)
                    }
                    val resolvedRoot = SpatialKnowledgeFilesModel.normalizeRemotePath(fetched.cwd).ifEmpty { rootDir }
                    val matches = SpatialKnowledgeFilesModel.filterFindCandidates(fetched.files, trimmed)
                    state.update { current ->
                        val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                        if (cur.findQuery.trim() != trimmed) return@update current
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to cur.copy(
                                    findRootPath = resolvedRoot,
                                    findResults = matches,
                                    findLoading = false,
                                    findTruncated = fetched.truncated,
                                    findFallbackLocalOnly = false,
                                    findError = null,
                                )
                            ),
                        )
                    }
                }.onFailure { failure ->
                    if (isFindUnsupported(failure)) {
                        state.update { current ->
                            val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                            if (cur.findQuery.trim() != trimmed) return@update current
                            val localNames = cur.directory?.entries.orEmpty().map { it.name }
                            val matches = SpatialKnowledgeFilesModel.filterFindCandidates(localNames, trimmed)
                            current.copy(
                                sessionFilesBySession = current.sessionFilesBySession + (
                                    sessionKey to cur.copy(
                                        findRootPath = cur.directory?.path?.ifBlank { rootDir } ?: rootDir,
                                        findResults = matches,
                                        findLoading = false,
                                        findTruncated = false,
                                        findFallbackLocalOnly = true,
                                        findError = null,
                                    )
                                ),
                            )
                        }
                    } else {
                        state.update { current ->
                            val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                            if (cur.findQuery.trim() != trimmed) return@update current
                            current.copy(
                                sessionFilesBySession = current.sessionFilesBySession + (
                                    sessionKey to cur.copy(
                                        findResults = emptyList(),
                                        findLoading = false,
                                        findTruncated = false,
                                        findFallbackLocalOnly = false,
                                        findError = SpatialErrorFormatting.formatUserFacingError(
                                            failure,
                                            current.selectedLanguageTag,
                                        ),
                                    )
                                ),
                            )
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sessionFileFindSeq[sessionKey] == findSeq) {
                sessionFileFindJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun openSessionFilePreview(
        sessionKey: SessionKey,
        path: String,
        expectedHubGen: Long? = null,
    ) {
        val normalizedPath = SpatialKnowledgeFilesModel.normalizeRemotePath(path)
        if (normalizedPath.isEmpty()) return
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val filesApi: SessionFiles?
        val demo: DemoHub?
        val scope: CoroutineScope
        val cwd: String
        val previewSeq: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            demo = activeDemoHubLocked()
            filesApi = if (demo != null && connection == null) null else sessionFilesProvider(connection)
            scope = activeScopeLocked() ?: defaultScope
            cwd = state.value.sessions.firstOrNull { it.key == sessionKey }?.cwd.orEmpty().trim()
            sessionFilePreviewJobs.remove(sessionKey)?.cancel()
            previewSeq = (sessionFilePreviewSeq[sessionKey] ?: 0L) + 1L
            sessionFilePreviewSeq[sessionKey] = previewSeq
            state.update { current ->
                val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to cur.copy(
                            previewPath = normalizedPath,
                            previewContent = null,
                            previewLoading = true,
                            previewError = null,
                            previewTooLarge = false,
                            previewBinary = false,
                        )
                    ),
                )
            }
        }

        if (demo != null && connection == null) {
            var redirectDir: String? = null
            val demoResult = runCatching {
                SpatialKnowledgeFilesModel.demoSessionFileContent(cwd, normalizedPath)
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFilePreviewSeq[sessionKey] != previewSeq) return
                demoResult.onSuccess { content ->
                    if (content.isDir) {
                        redirectDir = content.path.ifBlank { normalizedPath }
                    } else {
                        val isBinary = SpatialKnowledgeFilesModel.isBinaryPreview(content)
                        state.update { current ->
                            val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                            current.copy(
                                sessionFilesBySession = current.sessionFilesBySession + (
                                    sessionKey to cur.copy(
                                        previewPath = normalizedPath,
                                        previewContent = content,
                                        previewLoading = false,
                                        previewError = null,
                                        previewTooLarge = false,
                                        previewBinary = isBinary,
                                    )
                                ),
                            )
                        }
                    }
                }.onFailure { err ->
                    state.update { current ->
                        val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to cur.copy(
                                    previewLoading = false,
                                    previewTooLarge = err is InlineFileTooLarge,
                                    previewError = if (err is InlineFileTooLarge) null else {
                                        SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag)
                                    },
                                )
                            ),
                        )
                    }
                }
            }
            redirectDir?.let { targetDir ->
                browseSessionDirectory(sessionKey = sessionKey, path = targetDir, forceRefresh = false, expectedHubGen = hubGen)
            }
            return
        }

        if (filesApi == null || cwd.isBlank()) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || sessionFilePreviewSeq[sessionKey] != previewSeq) return
                state.update { current ->
                    val cur = current.sessionFilesBySession[sessionKey] ?: SpatialSessionFilesState()
                    current.copy(
                        sessionFilesBySession = current.sessionFilesBySession + (
                            sessionKey to cur.copy(previewLoading = false)
                        ),
                    )
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                filesApi.boundedFile(
                    machineId = sessionKey.machineId,
                    cwd = cwd,
                    path = normalizedPath,
                    budget = InlineFileBudget(SpatialKnowledgeFilesModel.MAX_INLINE_PREVIEW_BYTES),
                    preview = true,
                )
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var redirectDir: String? = null
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                if (sessionFilePreviewSeq[sessionKey] != previewSeq) return@launch
                result.onSuccess { content ->
                    if (content.isDir) {
                        redirectDir = content.path.ifBlank { normalizedPath }
                    } else {
                        val isBinary = SpatialKnowledgeFilesModel.isBinaryPreview(content)
                        state.update { current ->
                            val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                            if (cur.previewPath != normalizedPath) return@update current
                            current.copy(
                                sessionFilesBySession = current.sessionFilesBySession + (
                                    sessionKey to cur.copy(
                                        previewContent = content,
                                        previewLoading = false,
                                        previewError = null,
                                        previewTooLarge = false,
                                        previewBinary = isBinary,
                                    )
                                ),
                            )
                        }
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                        if (cur.previewPath != normalizedPath) return@update current
                        current.copy(
                            sessionFilesBySession = current.sessionFilesBySession + (
                                sessionKey to cur.copy(
                                    previewLoading = false,
                                    previewTooLarge = failure is InlineFileTooLarge,
                                    previewError = if (failure is InlineFileTooLarge) null else {
                                        SpatialErrorFormatting.formatUserFacingError(failure, current.selectedLanguageTag)
                                    },
                                )
                            ),
                        )
                    }
                }
            }
            redirectDir?.let { targetDir ->
                browseSessionDirectory(sessionKey = sessionKey, path = targetDir, forceRefresh = false, expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && sessionFilePreviewSeq[sessionKey] == previewSeq) {
                sessionFilePreviewJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    fun closeSessionFilePreview(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            sessionFilePreviewJobs.remove(sessionKey)?.cancel()
            sessionFilePreviewSeq[sessionKey] = (sessionFilePreviewSeq[sessionKey] ?: 0L) + 1L
            state.update { current ->
                val cur = current.sessionFilesBySession[sessionKey] ?: return@update current
                current.copy(
                    sessionFilesBySession = current.sessionFilesBySession + (
                        sessionKey to cur.copy(
                            previewPath = null,
                            previewContent = null,
                            previewLoading = false,
                            previewError = null,
                            previewTooLarge = false,
                            previewBinary = false,
                        )
                    ),
                )
            }
        }
    }

    private fun isFindUnsupported(error: Throwable): Boolean {
        if (error is UnsupportedOperationException) return true
        val failure = (error as? HubFailure)
            ?: generateSequence(error) { it.cause }.take(8).filterIsInstance<HubFailure>().firstOrNull()
        val status = failure?.status
        return status == 404 || status == 405 || failure?.message?.contains("unknown method", ignoreCase = true) == true
    }

    companion object {
        private const val SEARCH_DEBOUNCE_MS = 250L
    }
}
