package persona.spacepro.state

import java.time.LocalDate
import java.time.format.DateTimeParseException
import java.util.Locale
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.HubScope
import persona.core.contracts.Session
import persona.core.contracts.api.KnowledgeChatInboxItem
import persona.core.contracts.api.KnowledgeChatInboxLine
import persona.core.contracts.api.KnowledgeChatInboxStatus
import persona.core.contracts.api.KnowledgeChatInboxTier
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeMatch
import persona.core.contracts.api.KnowledgeMilestone
import persona.core.contracts.api.KnowledgeMilestoneEdit
import persona.core.contracts.api.KnowledgeMilestoneState
import persona.core.contracts.api.KnowledgeProjectRef
import persona.core.contracts.api.KnowledgeProjectTree
import persona.core.contracts.api.KnowledgeProjectTreeUndo
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.KnowledgeUpdate
import persona.core.contracts.api.ProjectLesson
import persona.core.contracts.api.ProjectLessonKind
import persona.core.contracts.api.ProjectLessonMutationResult
import persona.core.contracts.api.ProjectLessonSource
import persona.core.contracts.api.ProjectLessonsList
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HttpKnowledgeRepository
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/** Extracted editable metadata snapshot from [KnowledgeDetail.meta] + list entry fallback. */
data class SpatialKnowledgeMetaSnapshot(
    val importance: String = "",
    val status: String = "",
    val projectKind: String = "",
    val name: String = "",
    val note: String = "",
    val pinned: String = "",
    val tags: List<String> = emptyList(),
    val aliases: List<String> = emptyList(),
    val lockedFields: Set<String> = emptySet(),
)

/** User draft for the inline Knowledge metadata editor. */
data class SpatialKnowledgeEditDraft(
    val importance: String = "",
    val status: String = "",
    val projectKind: String = "",
    val name: String = "",
    val note: String = "",
    val pinned: String = "",
    val tags: List<String> = emptyList(),
    val aliases: List<String> = emptyList(),
)

/**
 * Pure Kotlin helpers, per-kind field allowlists (`server/internal/kb/fields.go`), metadata extraction,
 * diff construction, and full 8-kind Demo fixtures for Wave 32 Writable Knowledge Workbench & Project Lessons.
 */
object SpatialKnowledgeWriteModel {
    val AllKinds: List<KnowledgeKind> = listOf(
        KnowledgeKind.Projects,
        KnowledgeKind.Chats,
        KnowledgeKind.People,
        KnowledgeKind.Docs,
        KnowledgeKind.Meetings,
        KnowledgeKind.Events,
        KnowledgeKind.Recordings,
        KnowledgeKind.Topics,
    )

    val ImportanceLevels: List<String> = listOf("P0", "P1", "P2", "P3")
    val ProjectStatuses: List<String> = listOf("active", "paused", "done", "ignored")
    val ProjectKinds: List<String> = listOf("short", "long")

    fun supportsProjectFields(kind: KnowledgeKind): Boolean = kind == KnowledgeKind.Projects

    fun supportsName(kind: KnowledgeKind): Boolean =
        kind in setOf(KnowledgeKind.Projects, KnowledgeKind.Topics, KnowledgeKind.Chats)

    fun supportsNote(kind: KnowledgeKind): Boolean = kind in setOf(
        KnowledgeKind.Projects,
        KnowledgeKind.Topics,
        KnowledgeKind.People,
        KnowledgeKind.Docs,
        KnowledgeKind.Meetings,
        KnowledgeKind.Events,
    )

    fun supportsAliases(kind: KnowledgeKind): Boolean =
        kind == KnowledgeKind.Projects || kind == KnowledgeKind.Topics

    /** Mirrors `server/internal/kb/fields.go` relationship link allowlist per entry kind. */
    fun canMutateLink(entryKind: KnowledgeKind, linkKind: KnowledgeKind): Boolean = when (entryKind) {
        KnowledgeKind.Projects -> linkKind == KnowledgeKind.People || linkKind == KnowledgeKind.Chats
        KnowledgeKind.Chats -> linkKind == KnowledgeKind.People || linkKind == KnowledgeKind.Projects
        KnowledgeKind.People -> linkKind == KnowledgeKind.Chats || linkKind == KnowledgeKind.Projects
        KnowledgeKind.Docs,
        KnowledgeKind.Meetings,
        KnowledgeKind.Events,
        KnowledgeKind.Recordings,
        -> linkKind == KnowledgeKind.Projects
        KnowledgeKind.Topics -> false
    }

    /** Builds a `KnowledgeUpdate` to exclude one related link (`remove_people` / `remove_chats` / `remove_projects`). */
    fun buildRemoveLinkUpdate(
        entryKind: KnowledgeKind,
        linkKind: KnowledgeKind,
        linkId: String,
        lockLists: Boolean,
    ): KnowledgeUpdate? {
        val cleanId = linkId.trim()
        if (cleanId.isEmpty() || !canMutateLink(entryKind, linkKind)) return null
        return when (linkKind) {
            KnowledgeKind.People -> KnowledgeUpdate(removePeople = listOf(cleanId), lockLists = lockLists)
            KnowledgeKind.Chats -> KnowledgeUpdate(removeChats = listOf(cleanId), lockLists = lockLists)
            KnowledgeKind.Projects -> KnowledgeUpdate(removeProjects = listOf(cleanId), lockLists = lockLists)
            else -> null
        }
    }

    /** Builds a `KnowledgeUpdate` to restore a previously removed link (`allow_people` / `allow_chats` / `allow_projects`). */
    fun buildRestoreLinkUpdate(
        entryKind: KnowledgeKind,
        linkKind: KnowledgeKind,
        linkId: String,
    ): KnowledgeUpdate? {
        val cleanId = linkId.trim()
        if (cleanId.isEmpty() || !canMutateLink(entryKind, linkKind)) return null
        return when (linkKind) {
            KnowledgeKind.People -> KnowledgeUpdate(allowPeople = listOf(cleanId))
            KnowledgeKind.Chats -> KnowledgeUpdate(allowChats = listOf(cleanId))
            KnowledgeKind.Projects -> KnowledgeUpdate(allowProjects = listOf(cleanId))
            else -> null
        }
    }

    /** Normalizes tags: trims whitespace, strips leading `#`, removes blanks, deduplicates case-insensitively. */
    fun normalizeTags(raw: List<String>): List<String> {
        val seen = HashSet<String>()
        val out = ArrayList<String>(raw.size)
        for (item in raw) {
            val clean = item.trim().trimStart('#').trim()
            if (clean.isEmpty()) continue
            val folded = clean.lowercase(Locale.ROOT)
            if (seen.add(folded)) out += clean
        }
        return out
    }

    /** Parses comma/newline/semicolon-separated tag or alias input cleanly. */
    fun parseTagInput(input: String): List<String> = normalizeTags(
        input.split(',', '，', ';', '\n'),
    )

    /** Normalizes alias entries without stripping `#`, deduplicated case-insensitively. */
    fun normalizeAliases(raw: List<String>): List<String> {
        val seen = HashSet<String>()
        val out = ArrayList<String>(raw.size)
        for (item in raw) {
            val clean = item.trim()
            if (clean.isEmpty()) continue
            val folded = clean.lowercase(Locale.ROOT)
            if (seen.add(folded)) out += clean
        }
        return out
    }

    /** Extracts safe editable metadata from [detail] plus an optional list-entry fallback. */
    fun extractMeta(detail: KnowledgeDetail, entryFallback: KnowledgeEntry? = null): SpatialKnowledgeMetaSnapshot {
        val meta = detail.meta
        fun str(key: String): String = (meta?.get(key) as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
        fun strList(key: String): List<String> = (meta?.get(key) as? JsonArray)
            ?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty) }
            .orEmpty()

        val rawImportance = str("importance").ifEmpty { entryFallback?.importance.orEmpty() }.uppercase(Locale.ROOT)
        val importance = if (rawImportance in ImportanceLevels) rawImportance else ""
        val rawStatus = str("status").lowercase(Locale.ROOT)
        val status = if (rawStatus in ProjectStatuses) rawStatus else ""
        val rawProjectKind = str("project_kind").ifEmpty { str("kind") }.lowercase(Locale.ROOT)
        val projectKind = if (rawProjectKind in ProjectKinds) rawProjectKind else ""
        val name = str("name").ifEmpty { entryFallback?.name.orEmpty() }
        val note = str("note").ifEmpty {
            if (detail.kind == KnowledgeKind.Topics.wire) entryFallback?.oneLine.orEmpty() else ""
        }
        val pinned = (meta?.get("pinned") as? JsonPrimitive)?.contentOrNull.orEmpty()
        val tags = normalizeTags(strList("tags").ifEmpty { entryFallback?.tags.orEmpty() })
        val aliases = normalizeAliases(strList("aliases"))
        val locked = strList("locked_fields").toSet()
        return SpatialKnowledgeMetaSnapshot(
            importance = importance,
            status = status,
            projectKind = projectKind,
            name = name,
            note = note,
            pinned = pinned,
            tags = tags,
            aliases = aliases,
            lockedFields = locked,
        )
    }

    fun draftFromMeta(meta: SpatialKnowledgeMetaSnapshot): SpatialKnowledgeEditDraft = SpatialKnowledgeEditDraft(
        importance = meta.importance,
        status = meta.status,
        projectKind = meta.projectKind,
        name = meta.name,
        note = meta.note,
        pinned = meta.pinned,
        tags = meta.tags,
        aliases = meta.aliases,
    )

    /**
     * Builds a minimal [KnowledgeUpdate] containing strictly the changed & kind-supported fields.
     * Returns `null` when nothing changed so no spurious lock or write is sent to the server.
     */
    fun buildMetadataUpdate(
        kind: KnowledgeKind,
        baseline: SpatialKnowledgeMetaSnapshot,
        draft: SpatialKnowledgeEditDraft,
    ): KnowledgeUpdate? {
        val nextImportance = draft.importance.trim().uppercase(Locale.ROOT)
            .takeIf { it in ImportanceLevels && it != baseline.importance }
        val nextTags = normalizeTags(draft.tags).takeIf { it != baseline.tags }
        val nextPinnedTrimmed = draft.pinned.trim()
        val nextPinned = if (nextPinnedTrimmed != baseline.pinned.trim()) nextPinnedTrimmed else null

        val nextStatus = if (supportsProjectFields(kind)) {
            draft.status.trim().lowercase(Locale.ROOT)
                .takeIf { it in ProjectStatuses && it != baseline.status }
        } else {
            null
        }
        val nextProjectKind = if (supportsProjectFields(kind)) {
            draft.projectKind.trim().lowercase(Locale.ROOT)
                .takeIf { it in ProjectKinds && it != baseline.projectKind }
        } else {
            null
        }
        val nextName = if (supportsName(kind)) {
            draft.name.trim().takeIf { it.isNotEmpty() && it != baseline.name.trim() }
        } else {
            null
        }
        val nextNote = if (supportsNote(kind)) {
            // Server update.go ignores empty note strings (only pinned supports explicit "" clear).
            draft.note.trim().takeIf { it.isNotEmpty() && it != baseline.note.trim() }
        } else {
            null
        }

        val addedAliases: List<String>?
        val removedAliases: List<String>?
        if (supportsAliases(kind)) {
            val baseNorm = normalizeAliases(baseline.aliases)
            val draftNorm = normalizeAliases(draft.aliases)
            val baseFolded = baseNorm.mapTo(HashSet()) { it.lowercase(Locale.ROOT) }
            val draftFolded = draftNorm.mapTo(HashSet()) { it.lowercase(Locale.ROOT) }
            addedAliases = draftNorm.filter { it.lowercase(Locale.ROOT) !in baseFolded }.takeIf { it.isNotEmpty() }
            removedAliases = baseNorm.filter { it.lowercase(Locale.ROOT) !in draftFolded }.takeIf { it.isNotEmpty() }
        } else {
            addedAliases = null
            removedAliases = null
        }

        if (nextImportance == null &&
            nextTags == null &&
            nextPinned == null &&
            nextStatus == null &&
            nextProjectKind == null &&
            nextName == null &&
            nextNote == null &&
            addedAliases == null &&
            removedAliases == null
        ) {
            return null
        }

        return KnowledgeUpdate(
            importance = nextImportance,
            tags = nextTags,
            status = nextStatus,
            projectKind = nextProjectKind,
            name = nextName,
            note = nextNote,
            aliases = addedAliases,
            removeAliases = removedAliases,
            pinned = nextPinned,
        )
    }

    /** Formats a credential-redacted, surrogate-safe user-facing error message. */
    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val redacted = ShareRedact.stripHubCredentialsInText(raw).trim()
        return truncateSurrogateSafe(redacted, 320)
    }

    fun truncateSurrogateSafe(text: String, maxChars: Int): String {
        if (text.length <= maxChars) return text
        var end = maxChars
        if (end > 0 && Character.isHighSurrogate(text[end - 1])) {
            end -= 1
        }
        return text.substring(0, end) + "…"
    }

    /** Validates an optional YYYY-MM-DD milestone target date string (blank is allowed; impossible calendar dates rejected). */
    fun isValidTargetDate(raw: String): Boolean {
        val t = raw.trim()
        if (t.isEmpty()) return true
        if (!TARGET_DATE_REGEX.matches(t)) return false
        return try {
            LocalDate.parse(t)
            true
        } catch (_: DateTimeParseException) {
            false
        }
    }

    /** Server clips project lesson text at 200 Unicode runes (`server/internal/assistant/task_lessons_routes.go`). */
    const val MAX_LESSON_RUNES = 200

    fun lessonRuneCount(raw: String): Int {
        val t = raw.trim()
        return t.codePointCount(0, t.length)
    }

    fun isValidLessonText(raw: String): Boolean = lessonRuneCount(raw) in 1..MAX_LESSON_RUNES

    private val TARGET_DATE_REGEX = Regex("""^\d{4}-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$""")

    /** Full 8-kind Demo entries extending [SpatialKnowledgeFilesModel.demoEntries] without breaking Wave 7 tests. */
    fun demoEntries(kind: KnowledgeKind): List<KnowledgeEntry> = when (kind) {
        KnowledgeKind.Projects -> listOf(
            KnowledgeEntry(
                kind = "projects",
                id = "pico-space-pro",
                name = "PICO Space Pro",
                oneLine = "Cloud Crystal spatial client for PICO OS 6 with multi-window agents and live VT terminals",
                importance = "P0",
                relevance = 96,
                tags = listOf("spatial", "android", "pico"),
                updated = "2026-12-20",
                milestones = listOf(
                    KnowledgeMilestone(id = "ms-1", title = "Worktree Manager", target = "2026-12-20", state = KnowledgeMilestoneState.Accepted),
                    KnowledgeMilestone(id = "ms-2", title = "Writable Knowledge", target = "2026-12-24", state = KnowledgeMilestoneState.Open),
                ),
            ),
            KnowledgeEntry(
                kind = "projects",
                id = "persona-core",
                name = "Persona Server Core",
                oneLine = "Self-hosted SuperAgent hub, real-time WS protocol, and cross-device pairing",
                importance = "P1",
                relevance = 88,
                tags = listOf("hub", "protocol"),
                updated = "2026-12-18",
            ),
        )
        KnowledgeKind.Chats -> listOf(
            KnowledgeEntry(
                kind = "chats",
                id = "spatial-design-sync",
                name = "Spatial Design & UX",
                oneLine = "Daily design sign-offs for Cloud Crystal Light & Dark contrast and gaze ergonomics",
                importance = "P1",
                relevance = 90,
                tags = listOf("design", "spatial"),
                updated = "2026-12-20",
                source = "feishu",
            ),
        )
        KnowledgeKind.Meetings -> listOf(
            KnowledgeEntry(
                kind = "meetings",
                id = "q4-release-readiness",
                name = "Q4 Spatial Release Readiness",
                oneLine = "Aligned on 16 KB ELF alignment, arm64-v8a packaging, and trilingual QA checklist",
                importance = "P1",
                tags = listOf("release", "qa"),
                updated = "2026-12-19",
                source = "calendar",
            ),
        )
        KnowledgeKind.Events -> listOf(
            KnowledgeEntry(
                kind = "events",
                id = "pico-os6-store-window",
                name = "PICO OS 6 Store Submission Window",
                oneLine = "Store preflight freeze and binary verification milestone",
                importance = "P0",
                tags = listOf("release", "pico"),
                updated = "2026-12-22",
                source = "calendar",
            ),
        )
        else -> SpatialKnowledgeFilesModel.demoEntries(kind)
    }

    fun demoTags(entries: List<KnowledgeEntry>): List<String> =
        normalizeTags(entries.flatMap { it.tags.orEmpty() })

    fun demoDetail(kind: KnowledgeKind, id: String, query: String? = null): KnowledgeDetailResponse {
        val entry = demoEntries(kind).firstOrNull { it.id == id }
        val base = when (kind) {
            KnowledgeKind.Projects -> {
                val milestones = entry?.milestones ?: listOf(
                    KnowledgeMilestone(id = "ms-1", title = "Protocol parity", target = "2026-12-22", state = KnowledgeMilestoneState.Open),
                )
                val meta = buildJsonObject {
                    put("name", entry?.name ?: id)
                    put("importance", entry?.importance ?: "P1")
                    put("status", "active")
                    put("project_kind", "long")
                    put("pinned", "Ship all SpacePro changes strictly under android/spacepro/ with Light & Dark QA.")
                    put("tags", JsonArray(entry?.tags.orEmpty().map(::JsonPrimitive)))
                    put("aliases", JsonArray(listOf(JsonPrimitive("spacepro"), JsonPrimitive("pico-client"))))
                }
                KnowledgeDetailResponse(
                    detail = KnowledgeDetail(
                        kind = kind.wire,
                        id = id,
                        path = "${kind.wire}/$id/summary.md",
                        meta = meta,
                        summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}\n\n### Highlights\n- Native Cloud Crystal spatial workbenches with 1-pinch Web View escape hatch.\n- Real-time ServerEvent updates and per-window slice isolation.",
                        links = demoEntries(KnowledgeKind.People) + demoEntries(KnowledgeKind.Chats),
                        removed = listOf(
                            KnowledgeEntry(
                                kind = "people",
                                id = "archived-reviewer",
                                name = "Sam Park",
                                oneLine = "Former external QA liaison",
                            ),
                        ),
                    ),
                    tree = KnowledgeProjectTree(
                        parent = if (id == "pico-space-pro") {
                            KnowledgeProjectRef(id = "persona-core", name = "Persona Server Core", status = "active")
                        } else {
                            null
                        },
                        ancestors = if (id == "pico-space-pro") {
                            listOf(KnowledgeProjectRef(id = "persona-core", name = "Persona Server Core", status = "active"))
                        } else {
                            emptyList()
                        },
                        children = if (id == "persona-core") {
                            listOf(KnowledgeProjectRef(id = "pico-space-pro", name = "PICO Space Pro", status = "active"))
                        } else {
                            emptyList()
                        },
                        milestones = milestones,
                        parentLocked = false,
                        depth = if (id == "pico-space-pro") 1 else 0,
                    ),
                )
            }
            KnowledgeKind.Chats -> {
                val meta = buildJsonObject {
                    put("name", entry?.name ?: id)
                    put("importance", entry?.importance ?: "P1")
                    put("pinned", "Always verify disabled pill legibility in Authentic Dark mode.")
                    put("tags", JsonArray(entry?.tags.orEmpty().map(::JsonPrimitive)))
                }
                KnowledgeDetailResponse(
                    detail = KnowledgeDetail(
                        kind = kind.wire,
                        id = id,
                        path = "${kind.wire}/$id/summary.md",
                        meta = meta,
                        summary = "## ${entry?.name ?: id}\n\n${entry?.oneLine.orEmpty()}",
                        links = demoEntries(KnowledgeKind.Projects).take(1) + demoEntries(KnowledgeKind.People),
                    ),
                    inbox = listOf(
                        KnowledgeChatInboxItem(
                            id = "kb-in-1",
                            title = "Confirm Wave 32 dark-mode contrast sign-off",
                            tier = KnowledgeChatInboxTier.Action,
                            status = KnowledgeChatInboxStatus.Action,
                            summary = "Needs Light & Dark check on inline lesson cards and milestone chips.",
                            updatedAt = "2026-12-20T09:30:00Z",
                            messages = listOf(
                                KnowledgeChatInboxLine(day = "2026-12-20", line = "09:28 Alex: Please verify 24 dp gap on lesson delete."),
                            ),
                        ),
                    ),
                )
            }
            KnowledgeKind.Topics -> {
                val raw = SpatialKnowledgeFilesModel.demoDetail(kind, id)
                val meta = buildJsonObject {
                    put("name", entry?.name ?: id)
                    put("importance", "P1")
                    put("note", entry?.oneLine.orEmpty())
                    put("tags", JsonArray(entry?.tags.orEmpty().map(::JsonPrimitive)))
                    put("aliases", JsonArray(listOf(JsonPrimitive("cloud-crystal"))))
                }
                raw.copy(detail = raw.detail.copy(meta = meta))
            }
            else -> {
                val raw = SpatialKnowledgeFilesModel.demoDetail(kind, id)
                val meta = buildJsonObject {
                    put("importance", entry?.importance ?: "P2")
                    put("note", entry?.oneLine.orEmpty())
                    put("tags", JsonArray(entry?.tags.orEmpty().map(::JsonPrimitive)))
                }
                raw.copy(
                    detail = raw.detail.copy(
                        meta = meta,
                        links = raw.detail.links ?: demoEntries(KnowledgeKind.Projects).take(1),
                    ),
                )
            }
        }
        val cleanQuery = query?.trim()?.takeIf(String::isNotEmpty)
        return if (cleanQuery != null) {
            base.copy(
                matches = listOf(
                    KnowledgeMatch(
                        path = base.detail.path,
                        n = 3,
                        line = entry?.oneLine?.takeIf(String::isNotBlank) ?: "Matched \"$cleanQuery\" in ${base.detail.id}",
                        day = entry?.updated,
                    ),
                ),
            )
        } else {
            base
        }
    }

    fun demoLessons(projectId: String): ProjectLessonsList = when (projectId) {
        "pico-space-pro" -> ProjectLessonsList(
            enabled = true,
            lessons = listOf(
                ProjectLesson(
                    id = "lesson-1",
                    kind = ProjectLessonKind.RepeatedMistake,
                    text = "Never use PICO Button(enabled = false) directly for disabled pills; reuse SpatialGitPillButton for >= 4.5:1 Dark contrast.",
                    seen = 3,
                    lastSeenAt = "2026-12-20T04:15:00Z",
                    stale = false,
                    edited = false,
                    sources = listOf(ProjectLessonSource(todoId = "todo-w30", title = "Wave 30 Dark pill contrast QA")),
                ),
                ProjectLesson(
                    id = "lesson-2",
                    kind = ProjectLessonKind.Improvement,
                    text = "Attach Role.Switch and stateDescription semantics to every spatial toggle pill so TalkBack announces ON/OFF state.",
                    seen = 2,
                    lastSeenAt = "2026-12-20T05:25:00Z",
                    stale = false,
                    edited = true,
                    sources = listOf(ProjectLessonSource(todoId = "todo-w31", title = "Wave 31 Worktree Manager audit")),
                ),
            ),
        )
        else -> ProjectLessonsList(
            enabled = true,
            lessons = listOf(
                ProjectLesson(
                    id = "lesson-core-1",
                    kind = ProjectLessonKind.MissingContext,
                    text = "Check server/internal/kb/fields.go before exposing per-kind editable fields in clients.",
                    seen = 1,
                    lastSeenAt = "2026-12-19T12:00:00Z",
                    stale = false,
                    edited = false,
                ),
            ),
        )
    }

    fun demoSearch(query: String): List<KnowledgeHit> {
        val q = query.trim().lowercase(Locale.ROOT)
        if (q.isEmpty()) return emptyList()
        return AllKinds.flatMap { demoEntries(it) }
            .filter { entry ->
                entry.name.lowercase(Locale.ROOT).contains(q) ||
                    entry.oneLine.orEmpty().lowercase(Locale.ROOT).contains(q) ||
                    entry.tags.orEmpty().any { it.lowercase(Locale.ROOT).contains(q) }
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
}

/**
 * Coordinates all Knowledge Base browsing, tag filtering, contextual search (`entryWithQuery`),
 * writable metadata/milestone/relationship mutations (`updateEntry` + tree Undo), Project Lessons
 * (including `409 lesson_changed` conflict recovery), and background Topics curation toggles.
 */
internal class SpatialKnowledgeCoordinator(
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
    private val repositoryProvider: ((Long) -> KnowledgeRepository?)? = null,
) {
    private var listJob: Job? = null
    private var listSeq: Long = 0L
    private var searchJob: Job? = null
    private var searchSeq: Long = 0L
    private var detailJob: Job? = null
    private var detailSeq: Long = 0L
    private var lessonsJob: Job? = null
    private var lessonsSeq: Long = 0L
    private var lessonsMutationSeq: Long = 0L
    private var curationReadJob: Job? = null
    private var curationReadSeq: Long = 0L
    private var curationWriteJob: Job? = null
    private var curationWriteSeq: Long = 0L
    private var writeJob: Job? = null
    private val linkJobs = mutableMapOf<String, Job>()
    private val lessonMutationJobs = mutableMapOf<String, Job>()

    // Stateful in-memory overlay for Demo mode so edits, milestones, undo, links, lessons, and curation persist during a demo session.
    private val demoEntriesByKind = mutableMapOf<KnowledgeKind, List<KnowledgeEntry>>()
    private val demoDetailsByKey = mutableMapOf<String, KnowledgeDetailResponse>()
    private val demoLessonsByProject = mutableMapOf<String, ProjectLessonsList>()
    private var demoTopicsCurationEnabled: Boolean = true
    private var demoMilestoneCounter: Int = 10

    /** Cancels all in-flight jobs and resets Demo overlay state on hub teardown; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        listJob?.cancel(); listJob = null; listSeq++
        searchJob?.cancel(); searchJob = null; searchSeq++
        detailJob?.cancel(); detailJob = null; detailSeq++
        lessonsJob?.cancel(); lessonsJob = null; lessonsSeq++; lessonsMutationSeq++
        curationReadJob?.cancel(); curationReadJob = null; curationReadSeq++
        curationWriteJob?.cancel(); curationWriteJob = null; curationWriteSeq++
        writeJob?.cancel(); writeJob = null
        linkJobs.values.forEach { it.cancel() }; linkJobs.clear()
        lessonMutationJobs.values.forEach { it.cancel() }; lessonMutationJobs.clear()
        demoEntriesByKind.clear()
        demoDetailsByKey.clear()
        demoLessonsByProject.clear()
        demoTopicsCurationEnabled = true
        demoMilestoneCounter = 10
    }

    private fun activeRepositoryLocked(hubGen: Long): KnowledgeRepository? {
        repositoryProvider?.let { return it(hubGen) }
        val connection = activeLiveConnectionLocked() ?: return null
        val hubScope = activeHubScopeLocked() ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val baseUrl = (connection.route.value?.endpoint?.url ?: activeHubUrlLocked())?.takeIf(String::isNotBlank) ?: return null
        return HttpKnowledgeRepository(
            scope = hubScope,
            baseUrl = baseUrl,
            token = token,
            client = connection.http.client,
            isCurrent = { isCurrentLiveConnection(hubGen, connection) },
        )
    }

    private fun isDemoLocked(): Boolean = activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && repositoryProvider == null

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(knowledge = it.knowledge.copy(feedback = null)) }
        }
    }

    fun dismissLessonConflictDraft(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(knowledge = it.knowledge.copy(lessonConflictDraft = null)) }
        }
    }

    fun selectKnowledgeKind(kind: KnowledgeKind, expectedHubGen: Long? = null) {
        val shouldRefreshCuration: Boolean
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            cancelEntryScopedJobsLocked()
            listJob?.cancel(); listJob = null; listSeq++
            searchJob?.cancel(); searchJob = null; searchSeq++
            shouldRefreshCuration = kind == KnowledgeKind.Topics
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedKind = kind,
                        selectedTag = null,
                        availableTags = emptyList(),
                        entries = emptyList(),
                        searchQuery = "",
                        searchHits = emptyList(),
                        searching = false,
                        searchError = null,
                        selectedEntryKey = null,
                        selectedEntryQuery = null,
                        selectedDetail = null,
                        detailLoading = false,
                        savingEntry = false,
                        pendingTreeUndo = null,
                        mutatingLinkKeys = emptySet(),
                        lessonsLoaded = false,
                        lessonsLoading = false,
                        lessons = emptyList(),
                        lessonsError = null,
                        mutatingLessonIds = emptySet(),
                        lessonConflictDraft = null,
                        feedback = null,
                        error = null,
                    ),
                )
            }
        }
        refreshKnowledge(kind = kind, tag = null, expectedHubGen = expectedHubGen)
        if (shouldRefreshCuration) {
            refreshTopicsCuration(expectedHubGen = expectedHubGen)
        }
    }

    fun selectKnowledgeTag(tag: String?, expectedHubGen: Long? = null) {
        val kind: KnowledgeKind
        val nextTag: String?
        val normalizedTag = tag?.trim()?.takeIf(String::isNotEmpty)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            kind = state.value.knowledge.selectedKind
            nextTag = if (state.value.knowledge.selectedTag == normalizedTag) null else normalizedTag
            state.update { it.copy(knowledge = it.knowledge.copy(selectedTag = nextTag)) }
        }
        refreshKnowledge(kind = kind, tag = nextTag, expectedHubGen = expectedHubGen)
    }

    fun refreshKnowledge(
        kind: KnowledgeKind = state.value.knowledge.selectedKind,
        tag: String? = state.value.knowledge.selectedTag,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            listJob?.cancel()
            seq = ++listSeq
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedKind = kind,
                        selectedTag = tag,
                        loading = true,
                        error = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || listSeq != seq) return
                val all = demoEntriesForLocked(kind)
                val tags = SpatialKnowledgeWriteModel.demoTags(all)
                val filtered = if (tag.isNullOrBlank()) {
                    all
                } else {
                    all.filter { entry -> entry.tags.orEmpty().any { it.equals(tag, ignoreCase = true) } }
                }
                state.update { current ->
                    if (current.knowledge.selectedKind != kind) return@update current
                    current.copy(
                        knowledge = current.knowledge.copy(
                            entries = filtered,
                            availableTags = tags,
                            loading = false,
                            error = null,
                        ),
                    )
                }
            }
            if (kind == KnowledgeKind.Topics) refreshTopicsCuration(expectedHubGen = hubGen)
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && listSeq == seq) {
                    state.update { it.copy(knowledge = it.knowledge.copy(loading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { repo.list(kind, tag) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || listSeq != seq) return@launch
                listJob = null
                result.onSuccess { list ->
                    state.update { current ->
                        if (current.knowledge.selectedKind != kind) return@update current
                        val mergedTags = list.tags
                            ?.let { SpatialKnowledgeWriteModel.normalizeTags(it) }
                            ?.takeIf { it.isNotEmpty() || tag == null }
                            ?: current.knowledge.availableTags
                        current.copy(
                            knowledge = current.knowledge.copy(
                                entries = list.items,
                                availableTags = mergedTags,
                                loading = false,
                                error = null,
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                loading = false,
                                error = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && listSeq == seq) {
                if (job.isActive) listJob = job
            } else {
                job.cancel()
            }
        }
        if (kind == KnowledgeKind.Topics && !state.value.knowledge.topicsCurationLoaded) {
            refreshTopicsCuration(expectedHubGen = hubGen)
        }
    }

    fun updateKnowledgeSearch(query: String, expectedHubGen: Long? = null) {
        val trimmed = query.trim()
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            searchJob?.cancel()
            seq = ++searchSeq
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        searchQuery = query,
                        searchHits = emptyList(),
                        searching = trimmed.isNotEmpty() && repo != null,
                        searchError = null,
                    ),
                )
            }
        }
        if (trimmed.isEmpty()) return

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || searchSeq != seq) return
                state.update {
                    it.copy(
                        knowledge = it.knowledge.copy(
                            searchHits = SpatialKnowledgeWriteModel.demoSearch(trimmed),
                            searching = false,
                            searchError = null,
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && searchSeq == seq) {
                    state.update { it.copy(knowledge = it.knowledge.copy(searching = false, searchError = null)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            delay(SEARCH_DEBOUNCE_MS)
            val result = runCatching { repo.search(trimmed) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || searchSeq != seq) return@launch
                searchJob = null
                state.update { current ->
                    if (current.knowledge.searchQuery.trim() != trimmed) return@update current
                    if (result.isSuccess) {
                        current.copy(
                            knowledge = current.knowledge.copy(
                                searchHits = result.getOrThrow(),
                                searching = false,
                                searchError = null,
                            ),
                        )
                    } else {
                        current.copy(
                            knowledge = current.knowledge.copy(
                                searchHits = emptyList(),
                                searching = false,
                                searchError = err?.let { SpatialKnowledgeWriteModel.redactError(it, current.selectedLanguageTag) },
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && searchSeq == seq) {
                if (job.isActive) searchJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun openKnowledgeEntry(
        kind: KnowledgeKind,
        id: String,
        query: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val cleanQuery = query?.trim()?.takeIf(String::isNotEmpty)
        val key = "${kind.wire}/$cleanId"
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            cancelEntryScopedJobsLocked()
            seq = ++detailSeq
            val sameEntry = state.value.knowledge.selectedEntryKey == key
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedEntryKey = key,
                        selectedEntryQuery = cleanQuery,
                        selectedDetail = if (sameEntry) it.knowledge.selectedDetail else null,
                        detailLoading = true,
                        savingEntry = false,
                        pendingTreeUndo = if (sameEntry) it.knowledge.pendingTreeUndo else null,
                        mutatingLinkKeys = emptySet(),
                        lessonsSupported = true,
                        lessonsLoaded = if (sameEntry) it.knowledge.lessonsLoaded else false,
                        lessonsLoading = kind == KnowledgeKind.Projects,
                        lessons = if (sameEntry) it.knowledge.lessons else emptyList(),
                        lessonsError = null,
                        mutatingLessonIds = emptySet(),
                        lessonConflictDraft = if (sameEntry) it.knowledge.lessonConflictDraft else null,
                        error = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || detailSeq != seq) return
                val detail = demoDetailForLocked(kind, cleanId, cleanQuery)
                state.update { current ->
                    if (current.knowledge.selectedEntryKey != key) return@update current
                    current.copy(
                        knowledge = current.knowledge.copy(
                            selectedDetail = detail,
                            detailLoading = false,
                            error = null,
                        ),
                    )
                }
            }
            if (kind == KnowledgeKind.Projects) {
                loadProjectLessons(cleanId, expectedHubGen = hubGen)
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && detailSeq == seq) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                detailLoading = false,
                                lessonsLoading = false,
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                if (cleanQuery != null) repo.entryWithQuery(kind, cleanId, cleanQuery)
                else repo.entry(kind, cleanId)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || detailSeq != seq) return@launch
                detailJob = null
                result.onSuccess { detail ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                selectedDetail = detail,
                                detailLoading = false,
                                error = null,
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                detailLoading = false,
                                error = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && detailSeq == seq) {
                if (job.isActive) detailJob = job
            } else {
                job.cancel()
            }
        }
        if (kind == KnowledgeKind.Projects) {
            loadProjectLessons(cleanId, expectedHubGen = hubGen)
        }
    }

    fun closeKnowledgeEntry(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            cancelEntryScopedJobsLocked()
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        selectedEntryKey = null,
                        selectedEntryQuery = null,
                        selectedDetail = null,
                        detailLoading = false,
                        savingEntry = false,
                        pendingTreeUndo = null,
                        mutatingLinkKeys = emptySet(),
                        lessonsLoaded = false,
                        lessonsLoading = false,
                        lessons = emptyList(),
                        lessonsError = null,
                        mutatingLessonIds = emptySet(),
                        lessonConflictDraft = null,
                        feedback = null,
                        error = null,
                    ),
                )
            }
        }
    }

    // ---- Writable Entry Metadata, Project Milestones (+ Undo), and Relationship Links ----

    fun saveEntryMetadata(
        kind: KnowledgeKind,
        id: String,
        draft: SpatialKnowledgeEditDraft,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = id.trim()
        if (cleanId.isEmpty()) return
        val key = "${kind.wire}/$cleanId"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        val update: KnowledgeUpdate
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val kb = state.value.knowledge
            if (kb.selectedEntryKey != key || kb.savingEntry || writeJob?.isActive == true) return
            val detail = kb.selectedDetail?.detail ?: return
            val entryFallback = kb.entries.firstOrNull { it.key == key }
            val baseline = SpatialKnowledgeWriteModel.extractMeta(detail, entryFallback)
            update = SpatialKnowledgeWriteModel.buildMetadataUpdate(kind, baseline, draft) ?: return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            // Fence against concurrent GETs overwriting post-write state.
            detailJob?.cancel(); detailJob = null; detailSeq++
            listJob?.cancel(); listJob = null; listSeq++
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        savingEntry = true,
                        detailLoading = false,
                        loading = false,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != key) return
                applyDemoUpdateLocked(kind, cleanId, update)
                val updatedDetail = demoDetailForLocked(kind, cleanId, state.value.knowledge.selectedEntryQuery)
                val currentKind = state.value.knowledge.selectedKind
                val currentTag = state.value.knowledge.selectedTag
                val allKindEntries = demoEntriesForLocked(currentKind)
                val filteredEntries = if (currentTag.isNullOrBlank()) allKindEntries
                else allKindEntries.filter { e -> e.tags.orEmpty().any { it.equals(currentTag, ignoreCase = true) } }
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            entries = filteredEntries,
                            availableTags = SpatialKnowledgeWriteModel.demoTags(allKindEntries),
                            selectedDetail = updatedDetail,
                            savingEntry = false,
                            entrySaveEpoch = current.knowledge.entrySaveEpoch + 1L,
                            feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.EntrySaved),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(isError = true),
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { repo.updateEntry(kind, cleanId, update) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var saved = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                writeJob = null
                result.onSuccess { response ->
                    saved = true
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) {
                            return@update current.copy(knowledge = current.knowledge.copy(savingEntry = false))
                        }
                        val patchedDetail = current.knowledge.selectedDetail?.let { prev ->
                            if (response.tree != null) prev.copy(tree = response.tree) else prev
                        }
                        current.copy(
                            knowledge = current.knowledge.copy(
                                selectedDetail = patchedDetail,
                                savingEntry = false,
                                entrySaveEpoch = current.knowledge.entrySaveEpoch + 1L,
                                feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.EntrySaved),
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(
                                    detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (saved) {
                refreshSelectedEntryDetail(kind, cleanId, hubGen)
                refreshKnowledge(expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun mutateProjectMilestone(
        projectId: String,
        edit: KnowledgeMilestoneEdit,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = projectId.trim()
        if (cleanId.isEmpty()) return
        val isRemove = edit.remove == true
        if (!isRemove && edit.id.isNullOrBlank() && edit.title.isNullOrBlank()) return
        val targetDate = edit.target
        if (!targetDate.isNullOrBlank() && !SpatialKnowledgeWriteModel.isValidTargetDate(targetDate)) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
                state.update {
                    it.copy(
                        knowledge = it.knowledge.copy(
                            feedback = SpatialKnowledgeFeedback(
                                noticeKind = SpatialKnowledgeNoticeKind.InvalidTargetDate,
                                isError = true,
                            ),
                        ),
                    )
                }
            }
            return
        }

        val key = "${KnowledgeKind.Projects.wire}/$cleanId"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val kb = state.value.knowledge
            if (kb.selectedEntryKey != key || kb.savingEntry || writeJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            listJob?.cancel(); listJob = null; listSeq++
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        savingEntry = true,
                        detailLoading = false,
                        loading = false,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != key) return
                val undo = applyDemoMilestoneLocked(cleanId, edit)
                val updatedDetail = demoDetailForLocked(KnowledgeKind.Projects, cleanId, state.value.knowledge.selectedEntryQuery)
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            selectedDetail = updatedDetail,
                            savingEntry = false,
                            milestoneSaveEpoch = current.knowledge.milestoneSaveEpoch + 1L,
                            pendingTreeUndo = SpatialKnowledgeTreeUndo(entryKey = key, undo = undo),
                            feedback = SpatialKnowledgeFeedback(
                                noticeKind = if (isRemove) SpatialKnowledgeNoticeKind.MilestoneRemoved else SpatialKnowledgeNoticeKind.MilestoneSaved,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(isError = true),
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                repo.updateEntry(KnowledgeKind.Projects, cleanId, KnowledgeUpdate(milestone = edit))
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var saved = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                writeJob = null
                result.onSuccess { response ->
                    saved = true
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) {
                            return@update current.copy(knowledge = current.knowledge.copy(savingEntry = false))
                        }
                        val nextDetail = current.knowledge.selectedDetail?.let { prev ->
                            if (response.tree != null) prev.copy(tree = response.tree) else prev
                        }
                        val nextUndo = response.undo?.let { SpatialKnowledgeTreeUndo(entryKey = key, undo = it) }
                            ?: current.knowledge.pendingTreeUndo
                        current.copy(
                            knowledge = current.knowledge.copy(
                                selectedDetail = nextDetail,
                                savingEntry = false,
                                milestoneSaveEpoch = current.knowledge.milestoneSaveEpoch + 1L,
                                pendingTreeUndo = nextUndo,
                                feedback = SpatialKnowledgeFeedback(
                                    noticeKind = if (isRemove) SpatialKnowledgeNoticeKind.MilestoneRemoved else SpatialKnowledgeNoticeKind.MilestoneSaved,
                                ),
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(
                                    detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (saved) {
                refreshSelectedEntryDetail(KnowledgeKind.Projects, cleanId, hubGen)
                refreshKnowledge(expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun undoProjectTreeEdit(projectId: String, expectedHubGen: Long? = null) {
        val cleanId = projectId.trim()
        if (cleanId.isEmpty()) return
        val key = "${KnowledgeKind.Projects.wire}/$cleanId"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        val undoPayload: KnowledgeProjectTreeUndo
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val kb = state.value.knowledge
            val pending = kb.pendingTreeUndo?.takeIf { it.entryKey == key } ?: return
            if (kb.selectedEntryKey != key || kb.savingEntry || writeJob?.isActive == true) return
            undoPayload = pending.undo
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            listJob?.cancel(); listJob = null; listSeq++
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        savingEntry = true,
                        detailLoading = false,
                        loading = false,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != key) return
                applyDemoUndoLocked(cleanId, undoPayload)
                val updatedDetail = demoDetailForLocked(KnowledgeKind.Projects, cleanId, state.value.knowledge.selectedEntryQuery)
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            selectedDetail = updatedDetail,
                            savingEntry = false,
                            pendingTreeUndo = null,
                            feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.TreeUndone),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(isError = true),
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                repo.updateEntry(
                    KnowledgeKind.Projects,
                    cleanId,
                    KnowledgeUpdate(
                        parent = undoPayload.parent,
                        milestones = undoPayload.milestones,
                    ),
                )
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var undone = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                writeJob = null
                result.onSuccess { response ->
                    undone = true
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) {
                            return@update current.copy(knowledge = current.knowledge.copy(savingEntry = false))
                        }
                        val nextDetail = current.knowledge.selectedDetail?.let { prev ->
                            if (response.tree != null) prev.copy(tree = response.tree) else prev
                        }
                        current.copy(
                            knowledge = current.knowledge.copy(
                                selectedDetail = nextDetail,
                                savingEntry = false,
                                pendingTreeUndo = null,
                                feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.TreeUndone),
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                savingEntry = false,
                                feedback = SpatialKnowledgeFeedback(
                                    detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (undone) {
                refreshSelectedEntryDetail(KnowledgeKind.Projects, cleanId, hubGen)
                refreshKnowledge(expectedHubGen = hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) writeJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun removeRelatedLink(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        lockLists: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val update = SpatialKnowledgeWriteModel.buildRemoveLinkUpdate(entryKind, linkKind, linkId, lockLists) ?: return
        mutateRelatedLink(
            entryKind = entryKind,
            entryId = entryId,
            linkKind = linkKind,
            linkId = linkId,
            update = update,
            isRestore = false,
            expectedHubGen = expectedHubGen,
        )
    }

    fun restoreRelatedLink(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        expectedHubGen: Long? = null,
    ) {
        val update = SpatialKnowledgeWriteModel.buildRestoreLinkUpdate(entryKind, linkKind, linkId) ?: return
        mutateRelatedLink(
            entryKind = entryKind,
            entryId = entryId,
            linkKind = linkKind,
            linkId = linkId,
            update = update,
            isRestore = true,
            expectedHubGen = expectedHubGen,
        )
    }

    private fun mutateRelatedLink(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        update: KnowledgeUpdate,
        isRestore: Boolean,
        expectedHubGen: Long?,
    ) {
        val cleanEntryId = entryId.trim()
        val cleanLinkId = linkId.trim()
        if (cleanEntryId.isEmpty() || cleanLinkId.isEmpty()) return
        val entryKey = "${entryKind.wire}/$cleanEntryId"
        val linkKey = "${linkKind.wire}/$cleanLinkId"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val kb = state.value.knowledge
            if (kb.selectedEntryKey != entryKey || linkKey in kb.mutatingLinkKeys || linkJobs[linkKey]?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            detailJob?.cancel(); detailJob = null; detailSeq++
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        mutatingLinkKeys = it.knowledge.mutatingLinkKeys + linkKey,
                        detailLoading = false,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != entryKey) return
                applyDemoLinkToggleLocked(entryKind, cleanEntryId, linkKind, cleanLinkId, isRestore)
                val updatedDetail = demoDetailForLocked(entryKind, cleanEntryId, state.value.knowledge.selectedEntryQuery)
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            selectedDetail = updatedDetail,
                            mutatingLinkKeys = current.knowledge.mutatingLinkKeys - linkKey,
                            feedback = SpatialKnowledgeFeedback(
                                noticeKind = if (isRestore) SpatialKnowledgeNoticeKind.LinkRestored else SpatialKnowledgeNoticeKind.LinkRemoved,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                mutatingLinkKeys = it.knowledge.mutatingLinkKeys - linkKey,
                                feedback = SpatialKnowledgeFeedback(isError = true),
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { repo.updateEntry(entryKind, cleanEntryId, update) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var succeeded = false
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                linkJobs.remove(linkKey)
                result.onSuccess {
                    succeeded = true
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                mutatingLinkKeys = current.knowledge.mutatingLinkKeys - linkKey,
                                feedback = SpatialKnowledgeFeedback(
                                    noticeKind = if (isRestore) SpatialKnowledgeNoticeKind.LinkRestored else SpatialKnowledgeNoticeKind.LinkRemoved,
                                ),
                            ),
                        )
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                mutatingLinkKeys = current.knowledge.mutatingLinkKeys - linkKey,
                                feedback = SpatialKnowledgeFeedback(
                                    detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (succeeded) {
                refreshSelectedEntryDetail(entryKind, cleanEntryId, hubGen)
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) linkJobs[linkKey] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Project Lessons (`409 lesson_changed` aware) ----

    fun loadProjectLessons(projectId: String, expectedHubGen: Long? = null) {
        val cleanId = projectId.trim()
        if (cleanId.isEmpty()) return
        val key = "${KnowledgeKind.Projects.wire}/$cleanId"
        val hubGen: Long
        val seq: Long
        val mutSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.knowledge.selectedEntryKey != key) return
            // Suppress reloads while a lesson mutation is in flight so a pre-write GET can never overwrite mutation output.
            if (lessonMutationJobs.isNotEmpty() || state.value.knowledge.mutatingLessonIds.isNotEmpty()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            lessonsJob?.cancel()
            seq = ++lessonsSeq
            mutSeq = lessonsMutationSeq
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        lessonsLoading = true,
                        lessonsError = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    lessonsSeq != seq ||
                    lessonsMutationSeq != mutSeq ||
                    lessonMutationJobs.isNotEmpty() ||
                    state.value.knowledge.selectedEntryKey != key
                ) {
                    return
                }
                val list = demoLessonsForLocked(cleanId)
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            lessonsSupported = true,
                            lessonsLoaded = true,
                            lessonsLoading = false,
                            lessonsEnabled = list.enabled,
                            lessons = list.lessons,
                            lessonsError = null,
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && lessonsSeq == seq && lessonsMutationSeq == mutSeq) {
                    state.update { it.copy(knowledge = it.knowledge.copy(lessonsLoading = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { repo.projectLessons(cleanId) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    lessonsSeq != seq ||
                    lessonsMutationSeq != mutSeq ||
                    lessonMutationJobs.isNotEmpty() ||
                    state.value.knowledge.mutatingLessonIds.isNotEmpty()
                ) {
                    return@launch
                }
                lessonsJob = null
                result.onSuccess { list ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                lessonsSupported = true,
                                lessonsLoaded = true,
                                lessonsLoading = false,
                                lessonsEnabled = list.enabled,
                                lessons = list.lessons,
                                lessonsError = null,
                            ),
                        )
                    }
                }.onFailure { failure ->
                    val unsupported = isRouteUnsupported(failure)
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(
                            knowledge = current.knowledge.copy(
                                lessonsSupported = !unsupported,
                                lessonsLoaded = unsupported || current.knowledge.lessonsLoaded,
                                lessonsLoading = false,
                                lessonsError = if (unsupported) null else SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                lessonsSeq == seq &&
                lessonsMutationSeq == mutSeq &&
                lessonMutationJobs.isEmpty() &&
                state.value.knowledge.mutatingLessonIds.isEmpty()
            ) {
                if (job.isActive) lessonsJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun editProjectLesson(
        projectId: String,
        lessonId: String,
        newText: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanProject = projectId.trim()
        val cleanLesson = lessonId.trim()
        val cleanText = newText.trim()
        if (cleanProject.isEmpty() || cleanLesson.isEmpty() || cleanText.isEmpty()) return
        if (!SpatialKnowledgeWriteModel.isValidLessonText(cleanText)) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
                state.update {
                    it.copy(
                        knowledge = it.knowledge.copy(
                            feedback = SpatialKnowledgeFeedback(
                                noticeKind = SpatialKnowledgeNoticeKind.LessonTooLong,
                                isError = true,
                            ),
                        ),
                    )
                }
            }
            return
        }
        mutateProjectLesson(
            projectId = cleanProject,
            lessonId = cleanLesson,
            newText = cleanText,
            isDelete = false,
            expectedHubGen = expectedHubGen,
        )
    }

    fun deleteProjectLesson(
        projectId: String,
        lessonId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanProject = projectId.trim()
        val cleanLesson = lessonId.trim()
        if (cleanProject.isEmpty() || cleanLesson.isEmpty()) return
        mutateProjectLesson(
            projectId = cleanProject,
            lessonId = cleanLesson,
            newText = null,
            isDelete = true,
            expectedHubGen = expectedHubGen,
        )
    }

    private fun mutateProjectLesson(
        projectId: String,
        lessonId: String,
        newText: String?,
        isDelete: Boolean,
        expectedHubGen: Long?,
    ) {
        val key = "${KnowledgeKind.Projects.wire}/$projectId"
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val kb = state.value.knowledge
            if (kb.selectedEntryKey != key || lessonId in kb.mutatingLessonIds || lessonMutationJobs[lessonId]?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            // Cancel any stale background lesson read and advance mutation fence so reloads cannot overwrite mutation output.
            lessonsJob?.cancel(); lessonsJob = null; lessonsSeq++; lessonsMutationSeq++
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        lessonsLoading = false,
                        mutatingLessonIds = it.knowledge.mutatingLessonIds + lessonId,
                        lessonsError = null,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != key) return
                val cur = demoLessonsForLocked(projectId)
                val updated = if (isDelete) {
                    cur.copy(lessons = cur.lessons.filterNot { it.id == lessonId })
                } else {
                    val replacement = newText.orEmpty()
                    cur.copy(
                        lessons = cur.lessons.map { l ->
                            if (l.id == lessonId) l.copy(text = replacement, edited = true) else l
                        },
                    )
                }
                demoLessonsByProject[projectId] = updated
                state.update { current ->
                    current.copy(
                        knowledge = current.knowledge.copy(
                            lessonsEnabled = updated.enabled,
                            lessons = updated.lessons,
                            mutatingLessonIds = current.knowledge.mutatingLessonIds - lessonId,
                            lessonSaveEpoch = current.knowledge.lessonSaveEpoch + 1L,
                            lessonConflictDraft = null,
                            feedback = SpatialKnowledgeFeedback(
                                noticeKind = if (isDelete) SpatialKnowledgeNoticeKind.LessonDeleted else SpatialKnowledgeNoticeKind.LessonUpdated,
                            ),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen) {
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                mutatingLessonIds = it.knowledge.mutatingLessonIds - lessonId,
                                feedback = SpatialKnowledgeFeedback(isError = true),
                            ),
                        )
                    }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                if (isDelete) repo.deleteProjectLesson(projectId, lessonId)
                else repo.editProjectLesson(projectId, lessonId, newText.orEmpty())
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) return@launch
                lessonMutationJobs.remove(lessonId)
                lessonsMutationSeq++
                result.onSuccess { outcome ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) {
                            return@update current.copy(
                                knowledge = current.knowledge.copy(
                                    mutatingLessonIds = current.knowledge.mutatingLessonIds - lessonId,
                                ),
                            )
                        }
                        when (outcome) {
                            is ProjectLessonMutationResult.Updated -> current.copy(
                                knowledge = current.knowledge.copy(
                                    lessonsEnabled = outcome.list.enabled,
                                    lessons = outcome.list.lessons,
                                    lessonsLoaded = true,
                                    mutatingLessonIds = current.knowledge.mutatingLessonIds - lessonId,
                                    lessonSaveEpoch = current.knowledge.lessonSaveEpoch + 1L,
                                    lessonConflictDraft = null,
                                    feedback = SpatialKnowledgeFeedback(
                                        noticeKind = if (isDelete) SpatialKnowledgeNoticeKind.LessonDeleted else SpatialKnowledgeNoticeKind.LessonUpdated,
                                    ),
                                ),
                            )
                            is ProjectLessonMutationResult.ChangedElsewhere -> current.copy(
                                knowledge = current.knowledge.copy(
                                    lessonsEnabled = outcome.list.enabled,
                                    lessons = outcome.list.lessons,
                                    lessonsLoaded = true,
                                    mutatingLessonIds = current.knowledge.mutatingLessonIds - lessonId,
                                    // Preserve user's edit draft even after the old lesson ID is superseded by a 409 conflict.
                                    lessonConflictDraft = if (!isDelete && !newText.isNullOrBlank()) {
                                        SpatialKnowledgeLessonConflictDraft(
                                            entryKey = key,
                                            lessonId = lessonId,
                                            text = newText,
                                        )
                                    } else {
                                        current.knowledge.lessonConflictDraft
                                    },
                                    feedback = SpatialKnowledgeFeedback(
                                        noticeKind = SpatialKnowledgeNoticeKind.LessonConflict,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }.onFailure { failure ->
                    state.update { current ->
                        current.copy(
                            knowledge = current.knowledge.copy(
                                mutatingLessonIds = current.knowledge.mutatingLessonIds - lessonId,
                                feedback = SpatialKnowledgeFeedback(
                                    detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                if (job.isActive) lessonMutationJobs[lessonId] = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Background Topics Curation Toggle ----

    fun refreshTopicsCuration(expectedHubGen: Long? = null) {
        val hubGen: Long
        val readSeq: Long
        val writeSeq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            // Never let a read cancel or out-sequence an in-flight curation toggle write.
            if (state.value.knowledge.togglingTopicsCuration || curationWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            curationReadJob?.cancel()
            readSeq = ++curationReadSeq
            writeSeq = curationWriteSeq
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    curationReadSeq != readSeq ||
                    curationWriteSeq != writeSeq ||
                    state.value.knowledge.togglingTopicsCuration
                ) {
                    return
                }
                state.update {
                    it.copy(
                        knowledge = it.knowledge.copy(
                            topicsCurationSupported = true,
                            topicsCurationLoaded = true,
                            topicsCurationEnabled = demoTopicsCurationEnabled,
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) return

        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching { repo.topicsCurationEnabled() }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (
                    currentGenLocked() != hubGen ||
                    activeLiveConnectionLocked() !== connection ||
                    curationReadSeq != readSeq ||
                    curationWriteSeq != writeSeq ||
                    state.value.knowledge.togglingTopicsCuration
                ) {
                    return@launch
                }
                curationReadJob = null
                result.onSuccess { enabled ->
                    state.update {
                        it.copy(
                            knowledge = it.knowledge.copy(
                                topicsCurationSupported = true,
                                topicsCurationLoaded = true,
                                topicsCurationEnabled = enabled,
                            ),
                        )
                    }
                }.onFailure { failure ->
                    if (isRouteUnsupported(failure)) {
                        state.update {
                            it.copy(
                                knowledge = it.knowledge.copy(
                                    topicsCurationSupported = false,
                                    topicsCurationLoaded = true,
                                ),
                            )
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (
                currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                curationReadSeq == readSeq &&
                curationWriteSeq == writeSeq &&
                !state.value.knowledge.togglingTopicsCuration
            ) {
                if (job.isActive) curationReadJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun setTopicsCurationEnabled(enabled: Boolean, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.knowledge.togglingTopicsCuration || curationWriteJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = if (isDemo) null else activeRepositoryLocked(hubGen)
            curationReadJob?.cancel()
            curationReadJob = null
            curationReadSeq++
            curationWriteJob?.cancel()
            seq = ++curationWriteSeq
            state.update {
                it.copy(
                    knowledge = it.knowledge.copy(
                        togglingTopicsCuration = true,
                        feedback = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || curationWriteSeq != seq) return
                demoTopicsCurationEnabled = enabled
                state.update {
                    it.copy(
                        knowledge = it.knowledge.copy(
                            topicsCurationSupported = true,
                            topicsCurationLoaded = true,
                            topicsCurationEnabled = enabled,
                            togglingTopicsCuration = false,
                            feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.TopicsCurationUpdated),
                        ),
                    )
                }
            }
            return
        }

        if (repo == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && curationWriteSeq == seq) {
                    state.update { it.copy(knowledge = it.knowledge.copy(togglingTopicsCuration = false)) }
                }
            }
            return
        }

        val job = scope.launch(Dispatchers.IO) {
            try {
                val result = runCatching { repo.setTopicsCurationEnabled(enabled) }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || curationWriteSeq != seq) {
                        return@launch
                    }
                    curationWriteJob = null
                    result.onSuccess { confirmed ->
                        state.update {
                            it.copy(
                                knowledge = it.knowledge.copy(
                                    topicsCurationSupported = true,
                                    topicsCurationLoaded = true,
                                    topicsCurationEnabled = confirmed,
                                    togglingTopicsCuration = false,
                                    feedback = SpatialKnowledgeFeedback(noticeKind = SpatialKnowledgeNoticeKind.TopicsCurationUpdated),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val unsupported = isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                knowledge = current.knowledge.copy(
                                    topicsCurationSupported = current.knowledge.topicsCurationSupported && !unsupported,
                                    togglingTopicsCuration = false,
                                    feedback = SpatialKnowledgeFeedback(
                                        detail = SpatialKnowledgeWriteModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && curationWriteSeq == seq) {
                        curationWriteJob = null
                        if (state.value.knowledge.togglingTopicsCuration) {
                            state.update { it.copy(knowledge = it.knowledge.copy(togglingTopicsCuration = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && curationWriteSeq == seq) {
                if (job.isActive) curationWriteJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Internal Helpers ----

    private fun refreshSelectedEntryDetail(kind: KnowledgeKind, id: String, hubGen: Long) {
        val key = "${kind.wire}/$id"
        val currentQuery: String?
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val repo: KnowledgeRepository?
        val seq: Long
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || state.value.knowledge.selectedEntryKey != key) return
            currentQuery = state.value.knowledge.selectedEntryQuery
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            repo = activeRepositoryLocked(hubGen) ?: return
            detailJob?.cancel()
            seq = ++detailSeq
        }
        val resolvedRepo = repo ?: return
        val job = scope.launch(Dispatchers.IO) {
            val result = runCatching {
                if (currentQuery != null) resolvedRepo.entryWithQuery(kind, id, currentQuery)
                else resolvedRepo.entry(kind, id)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || detailSeq != seq) return@launch
                detailJob = null
                result.onSuccess { detail ->
                    state.update { current ->
                        if (current.knowledge.selectedEntryKey != key) return@update current
                        current.copy(knowledge = current.knowledge.copy(selectedDetail = detail, detailLoading = false))
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && detailSeq == seq) {
                if (job.isActive) detailJob = job
            } else {
                job.cancel()
            }
        }
    }

    private fun cancelEntryScopedJobsLocked() {
        detailJob?.cancel(); detailJob = null; detailSeq++
        lessonsJob?.cancel(); lessonsJob = null; lessonsSeq++; lessonsMutationSeq++
        writeJob?.cancel(); writeJob = null
        linkJobs.values.forEach { it.cancel() }; linkJobs.clear()
        lessonMutationJobs.values.forEach { it.cancel() }; lessonMutationJobs.clear()
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }

    // ---- Demo In-Memory Overlay Helpers (caller MUST hold hubStorageLock) ----

    private fun demoEntriesForLocked(kind: KnowledgeKind): List<KnowledgeEntry> =
        demoEntriesByKind.getOrPut(kind) { SpatialKnowledgeWriteModel.demoEntries(kind) }

    private fun demoDetailForLocked(kind: KnowledgeKind, id: String, query: String?): KnowledgeDetailResponse {
        val key = "${kind.wire}/$id"
        val base = demoDetailsByKey.getOrPut(key) { SpatialKnowledgeWriteModel.demoDetail(kind, id) }
        val cleanQuery = query?.trim()?.takeIf(String::isNotEmpty)
        return if (cleanQuery != null) {
            base.copy(
                matches = listOf(
                    KnowledgeMatch(
                        path = base.detail.path,
                        n = 3,
                        line = "Matched \"$cleanQuery\" in ${base.detail.id}",
                    ),
                ),
            )
        } else {
            base.copy(matches = null)
        }
    }

    private fun demoLessonsForLocked(projectId: String): ProjectLessonsList =
        demoLessonsByProject.getOrPut(projectId) { SpatialKnowledgeWriteModel.demoLessons(projectId) }

    private fun applyDemoUpdateLocked(kind: KnowledgeKind, id: String, update: KnowledgeUpdate) {
        val key = "${kind.wire}/$id"
        val current = demoDetailForLocked(kind, id, null)
        val entries = demoEntriesForLocked(kind)
        val entryFallback = entries.firstOrNull { it.id == id }
        val metaSnap = SpatialKnowledgeWriteModel.extractMeta(current.detail, entryFallback)

        val nextImportance = update.importance ?: metaSnap.importance
        val nextStatus = update.status ?: metaSnap.status
        val nextProjectKind = update.projectKind ?: metaSnap.projectKind
        val nextName = update.name ?: metaSnap.name
        val nextNote = update.note ?: metaSnap.note
        val nextPinned = update.pinned ?: metaSnap.pinned
        val nextTags = update.tags?.let { SpatialKnowledgeWriteModel.normalizeTags(it) } ?: metaSnap.tags
        val nextAliases = SpatialKnowledgeWriteModel.normalizeAliases(
            metaSnap.aliases.filterNot { existing ->
                update.removeAliases.orEmpty().any { it.equals(existing, ignoreCase = true) }
            } + update.aliases.orEmpty(),
        )
        val nextMeta = buildJsonObject {
            if (nextName.isNotBlank()) put("name", nextName)
            if (nextImportance.isNotBlank()) put("importance", nextImportance)
            if (nextStatus.isNotBlank()) put("status", nextStatus)
            if (nextProjectKind.isNotBlank()) put("project_kind", nextProjectKind)
            if (nextNote.isNotBlank()) put("note", nextNote)
            if (nextPinned.isNotBlank()) put("pinned", nextPinned)
            put("tags", JsonArray(nextTags.map(::JsonPrimitive)))
            if (nextAliases.isNotEmpty()) put("aliases", JsonArray(nextAliases.map(::JsonPrimitive)))
        }
        demoDetailsByKey[key] = current.copy(detail = current.detail.copy(meta = nextMeta))
        demoEntriesByKind[kind] = entries.map { e ->
            if (e.id != id) e
            else e.copy(
                name = nextName.ifBlank { e.name },
                importance = nextImportance.ifBlank { e.importance },
                tags = nextTags,
                oneLine = if (kind == KnowledgeKind.Topics && update.note != null) nextNote else e.oneLine,
            )
        }
    }

    private fun applyDemoMilestoneLocked(projectId: String, edit: KnowledgeMilestoneEdit): KnowledgeProjectTreeUndo {
        val key = "${KnowledgeKind.Projects.wire}/$projectId"
        val current = demoDetailForLocked(KnowledgeKind.Projects, projectId, null)
        val tree = current.tree ?: KnowledgeProjectTree()
        val prevMilestones = tree.milestones.orEmpty()
        val nextMilestones = when {
            edit.remove == true -> prevMilestones.filterNot { it.id == edit.id }
            !edit.id.isNullOrBlank() -> prevMilestones.map { ms ->
                if (ms.id != edit.id) ms
                else ms.copy(
                    title = edit.title ?: ms.title,
                    // Explicit empty string clears the target date; null leaves it unchanged.
                    target = when (val rawTarget = edit.target) {
                        null -> ms.target
                        else -> rawTarget.trim().takeIf(String::isNotEmpty)
                    },
                    state = edit.state ?: ms.state,
                )
            }
            else -> prevMilestones + KnowledgeMilestone(
                id = "ms-demo-${demoMilestoneCounter++}",
                title = edit.title?.trim().orEmpty(),
                target = edit.target?.trim()?.takeIf(String::isNotEmpty),
                state = edit.state ?: KnowledgeMilestoneState.Open,
            )
        }
        demoDetailsByKey[key] = current.copy(tree = tree.copy(milestones = nextMilestones))
        demoEntriesByKind[KnowledgeKind.Projects] = demoEntriesForLocked(KnowledgeKind.Projects).map { e ->
            if (e.id == projectId) e.copy(milestones = nextMilestones) else e
        }
        return KnowledgeProjectTreeUndo(milestones = prevMilestones)
    }

    private fun applyDemoUndoLocked(projectId: String, undo: KnowledgeProjectTreeUndo) {
        val key = "${KnowledgeKind.Projects.wire}/$projectId"
        val current = demoDetailForLocked(KnowledgeKind.Projects, projectId, null)
        val tree = current.tree ?: KnowledgeProjectTree()
        val restored = undo.milestones ?: tree.milestones.orEmpty()
        demoDetailsByKey[key] = current.copy(tree = tree.copy(milestones = restored))
        demoEntriesByKind[KnowledgeKind.Projects] = demoEntriesForLocked(KnowledgeKind.Projects).map { e ->
            if (e.id == projectId) e.copy(milestones = restored) else e
        }
    }

    private fun applyDemoLinkToggleLocked(
        entryKind: KnowledgeKind,
        entryId: String,
        linkKind: KnowledgeKind,
        linkId: String,
        isRestore: Boolean,
    ) {
        val key = "${entryKind.wire}/$entryId"
        val current = demoDetailForLocked(entryKind, entryId, null)
        val links = current.detail.links.orEmpty()
        val removed = current.detail.removed.orEmpty()
        val targetKey = "${linkKind.wire}/$linkId"
        val nextDetail = if (isRestore) {
            val restored = removed.firstOrNull { it.key == targetKey }
            current.detail.copy(
                links = if (restored != null && links.none { it.key == targetKey }) links + restored else links,
                removed = removed.filterNot { it.key == targetKey },
            )
        } else {
            val excluded = links.firstOrNull { it.key == targetKey }
            current.detail.copy(
                links = links.filterNot { it.key == targetKey },
                removed = if (excluded != null && removed.none { it.key == targetKey }) removed + excluded else removed,
            )
        }
        demoDetailsByKey[key] = current.copy(detail = nextDetail)
    }

    companion object {
        private const val SEARCH_DEBOUNCE_MS = 220L
    }
}
