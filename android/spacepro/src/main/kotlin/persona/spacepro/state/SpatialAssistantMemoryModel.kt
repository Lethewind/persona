package persona.spacepro.state

import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.MemoryCard
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.api.SpaceMd
import persona.core.contracts.api.SpaceMdError
import persona.core.contracts.api.SpaceMdText
import persona.core.contracts.api.Track
import persona.core.contracts.api.TrackCreate
import persona.core.contracts.api.TrackKind
import persona.core.contracts.api.TrackKindConfig
import persona.core.contracts.api.TrackSidebar
import persona.core.contracts.api.Tracks
import persona.core.contracts.api.TracksUnsupported
import persona.core.contracts.generated.MemoryDreamChange
import persona.core.contracts.generated.MemoryDreamCurrent
import persona.core.contracts.generated.MemoryDreamKind
import persona.core.contracts.generated.MemoryDreamOperationID
import persona.core.contracts.generated.MemoryDreamPhase
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamState
import persona.core.contracts.generated.MemoryDreamStatus
import persona.core.contracts.generated.MemoryDreamUndo
import persona.core.hub.HubFailure
import kotlin.math.abs

/** Top-level mode inside the relaxed PICO Space Pro Knowledge & Assistant Memory workbench. */
enum class SpatialKnowledgeSection {
    KnowledgeBase,
    NotesAndMemory,
    Places,
    Spaces,
}

enum class SpatialAssistantMemoryNoticeKind {
    NotesSaved,
    MemoryCreated,
    MemoryUpdated,
    MemoryDeleted,
    DreamUndone,
    PlaceCreated,
    PlaceUpdated,
    PlaceDeleted,
    SpaceCreated,
    SpaceUpdated,
    SpaceArchived,
    SpaceRestored,
    SpaceMdSaved,
}

enum class SpatialAssistantMemoryErrorKind {
    InvalidMemoryName,
    DuplicateMemoryName,
    InvalidPlace,
    InvalidSpaceTitle,
    InvalidSpaceSlug,
    DuplicateSpaceSlug,
    ManagedBlockChanged,
    SpaceMdConflict,
    SpaceMdOffline,
    SpaceMdMissing,
    RevisionConflict,
    NotFound,
    Forbidden,
    Unsupported,
    Failed,
}

data class SpatialAssistantMemoryState(
    val hubGeneration: Long = 0L,
    val loadedManager: String? = null,
    val activeSection: SpatialKnowledgeSection = SpatialKnowledgeSection.KnowledgeBase,
    val loading: Boolean = false,
    val loaded: Boolean = false,
    val busy: Boolean = false,
    val notes: AssistantNotes = AssistantNotes(),
    val notesSupported: Boolean = true,
    val memoryFiles: List<MemoryFile> = emptyList(),
    val memorySupported: Boolean = true,
    val memoryDreams: MemoryDreamStatus? = null,
    val memoryDreamsSupported: Boolean = true,
    val places: List<SavedPlace> = emptyList(),
    val placesSupported: Boolean = true,
    val tracks: List<Track> = emptyList(),
    val trackKinds: List<TrackKind> = emptyList(),
    val tracksSupported: Boolean = true,
    val selectedTrackSlug: String? = null,
    val selectedSpaceMd: SpaceMd? = null,
    val spaceMdLoading: Boolean = false,
    val spaceMdError: SpaceMdError? = null,
    val spaceMdConflictNotice: Boolean = false,
    val spaceMdReloadNonce: Long = 0L,
    val feedbackKind: SpatialAssistantMemoryNoticeKind? = null,
    val feedbackErrorKind: SpatialAssistantMemoryErrorKind? = null,
    val feedbackDetail: String? = null,
    val feedbackNonce: Long = 0L,
) {
    val selectedTrack: Track?
        get() = selectedTrackSlug?.let { slug -> tracks.firstOrNull { it.slug == slug } }

    val isSecondaryManager: Boolean
        get() = !loadedManager.isNullOrBlank()
}

/** Localized strings injected when seeding realistic Demo data for Wave 41. */
internal data class SpatialAssistantMemoryDemoCopy(
    val notesText: String = "Prefer concise engineering summaries, highlight blockers first, and verify Light & Dark headset legibility.",
    val memoryFile1Title: String = "Spatial Reading Ergonomics",
    val memoryFile1Body: String = "Keep body text at 17 sp minimum, primary CTAs at WCAG AAA contrast, and avoid auto-focusing virtual keyboards on headset windows.",
    val memoryFile2Title: String = "Release Hygiene",
    val memoryFile2Body: String = "Always rebase onto latest main before pushing, run sequential Gradle checks, and clean merged worktrees immediately.",
    val dreamSummary: String = "Consolidated headset ergonomics preferences from recent Spatial Cockpit sessions.",
    val place1Name: String = "Home Studio",
    val place1Address: String = "742 Evergreen Terrace",
    val place2Name: String = "Hardware Lab",
    val place2Address: String = "100 Innovation Way, Bldg B",
    val space1Title: String = "Spatial OS Engineering",
    val space1Description: String = "Architecture decisions, comfort benchmarks, and PICO OS parity checklists.",
    val space1HumanNote: String = "# Spatial OS Engineering\n\nFocus on arm's-length legibility, low-glare Cloud Crystal surfaces, and zero-jank multi-window focus.",
    val space1ManagedSummary: String = "Active tracks: 3 open milestones · Last headset QA: PASS",
    val space2Title: String = "Personal Reading",
    val space2Description: String = "Long-form technical papers, design notes, and weekend reading queue.",
    val space2HumanNote: String = "# Personal Reading\n\nCollect systems architecture notes and summarize key takeaways every Sunday evening.",
    val spaceKindTitle: String = "Domain Space",
    val readingKindTitle: String = "Reading",
)

internal data class SpatialAssistantMemoryDemoSeed(
    val state: SpatialAssistantMemoryState,
    val spaceMdBySlug: Map<String, SpaceMd>,
)

sealed interface TrackCreateValidation {
    data class Valid(val request: TrackCreate) : TrackCreateValidation
    data class Invalid(val error: SpatialAssistantMemoryErrorKind) : TrackCreateValidation
}

/**
 * Pure Kotlin validation, canonical domain delegation (`Tracks`, `SpaceMdText`, `SavedPlace`),
 * error classification, and Demo seeding for Wave 41 native Assistant Memory, Notes, Places & Spaces.
 */
object SpatialAssistantMemoryModel {
    const val MAX_MEMORY_NAME_CHARS: Int = 104
    const val RESERVED_MEMORY_INDEX: String = "MEMORY.md"
    const val MAX_NOTES_CHARS: Int = 64_000
    const val MAX_PLACE_NAME_CHARS: Int = 120
    const val MAX_PLACE_ADDRESS_CHARS: Int = 300
    const val MAX_SPACE_TITLE_CHARS: Int = 80
    const val MAX_SPACE_DESCRIPTION_CHARS: Int = 280
    private const val MAX_DETAIL_CHARS: Int = 180

    /** Matches server `node/memory.go` (`memoryNameRe`) — ASCII alphanumeric stem ending in `.md`. */
    private val MEMORY_NAME_REGEX = Regex("^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\\.md$")

    private val REDACT_AUTH_REGEX = Regex(
        pattern = "(?i)(bearer\\s+[a-z0-9._~+/=-]+|token\\s*[=:]\\s*[^\\s,;]+|authorization\\s*[:=]\\s*[^\\s,;]+)",
    )

    fun normalizeManager(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() && !it.equals("assistant", ignoreCase = true) }

    /**
     * Validates a memory filename matching server `node/memory.go` (`memoryNameRe`) while hard-blocking
     * the reserved `MEMORY.md` assistant index (case-insensitive).
     */
    fun normalizeMemoryFileName(raw: String): String? {
        val trimmed = raw.trim()
        if (trimmed.equals(RESERVED_MEMORY_INDEX, ignoreCase = true)) return null
        if (!MEMORY_NAME_REGEX.matches(trimmed)) return null
        return trimmed
    }

    /** True when [rawName] collides (case-insensitive) with any file currently listed in [existingFiles]. */
    fun hasExistingMemoryFile(rawName: String, existingFiles: List<MemoryFile>): Boolean {
        val trimmed = rawName.trim()
        if (trimmed.isEmpty()) return false
        return existingFiles.any { it.name.equals(trimmed, ignoreCase = true) }
    }

    /** Validates a single path-segment server entity id (place id, dream operation id) without arbitrary filename length caps. */
    fun normalizeEntityId(raw: String): String? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed == "." || trimmed == "..") return null
        if ('/' in trimmed || '\\' in trimmed) return null
        return trimmed
    }

    /**
     * Whether [file] can be safely edited from the headset UI without dropping frontmatter or hitting
     * server non-ASCII/non-regular rejections (`memory_card.go` blanks `revision` and `content` on
     * read-only cards).
     */
    fun isMemoryFileEditable(file: MemoryFile): Boolean {
        val card = file.card
        return if (card != null) {
            !card.revision.isNullOrBlank()
        } else {
            normalizeMemoryFileName(file.name) != null
        }
    }

    /** Validates and builds a [SavedPlace] with finite WGS-84 coordinates and clamped radius (100..2000m). */
    fun validatePlace(
        id: String,
        name: String,
        address: String,
        latitudeText: String,
        longitudeText: String,
        radiusMeters: Int,
    ): SavedPlace? {
        val trimmedName = name.trim()
        if (trimmedName.isEmpty() || trimmedName.length > MAX_PLACE_NAME_CHARS) return null
        val trimmedAddress = address.trim()
        if (trimmedAddress.length > MAX_PLACE_ADDRESS_CHARS) return null
        val lat = latitudeText.trim().toDoubleOrNull() ?: return null
        val lon = longitudeText.trim().toDoubleOrNull() ?: return null
        if (!lat.isFinite() || !lon.isFinite()) return null
        if (abs(lat) > 90.0 || abs(lon) > 180.0) return null
        val safeId = id.trim()
        if (safeId.isNotEmpty() && (safeId == "." || safeId == ".." || '/' in safeId || '\\' in safeId)) {
            return null
        }
        return SavedPlace(
            id = safeId,
            name = trimmedName,
            address = trimmedAddress,
            latitude = lat,
            longitude = lon,
            radiusMeters = radiusMeters.coerceIn(SavedPlace.RADIUS_RANGE),
        )
    }

    /** Validates a new domain space request using canonical [Tracks.formSlug], [Tracks.suggestSlug], and [Tracks.reconcileKind]. */
    fun validateTrackCreate(
        title: String,
        rawSlug: String,
        requestedKind: String,
        icon: String,
        description: String,
        defaultCategories: List<String>,
        existingTracks: List<Track>,
        availableKinds: List<TrackKind>,
    ): TrackCreateValidation {
        val trimmedTitle = title.trim()
        if (trimmedTitle.isEmpty() || trimmedTitle.length > MAX_SPACE_TITLE_CHARS) {
            return TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.InvalidSpaceTitle)
        }
        val existingSlugs = existingTracks.mapTo(HashSet()) { it.slug.lowercase() }
        val resolvedSlug = rawSlug.trim().lowercase().ifEmpty {
            Tracks.suggestSlug(trimmedTitle, existingSlugs)
        }
        if (!Tracks.formSlug(resolvedSlug)) {
            return TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.InvalidSpaceSlug)
        }
        if (resolvedSlug in existingSlugs) {
            return TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.DuplicateSpaceSlug)
        }
        val enabledKinds = Tracks.spaceKinds(availableKinds)
        val resolvedKind = Tracks.reconcileKind(
            current = requestedKind.trim().ifEmpty { Tracks.DEFAULT_KIND },
            loaded = enabledKinds,
        )
        val cleanCategories = defaultCategories
            .map(String::trim)
            .filter(String::isNotEmpty)
            .distinct()
        return TrackCreateValidation.Valid(
            TrackCreate(
                slug = resolvedSlug,
                kind = resolvedKind,
                title = trimmedTitle,
                icon = icon.trim(),
                description = description.trim().take(MAX_SPACE_DESCRIPTION_CHARS),
                defaultCategories = cleanCategories,
            ),
        )
    }

    /** Orders tracks with active spaces first (canonical sidebar order, then title/slug), followed by archived spaces. */
    fun orderedTracks(tracks: List<Track>): List<Track> {
        val active = tracks.filterNot { it.archived }.sortedWith(
            compareBy<Track>(
                { it.config.sidebar.order },
                { it.name.lowercase() },
                { it.slug.lowercase() },
            ),
        )
        val archived = tracks.filter { it.archived }.sortedWith(
            compareBy<Track>(
                { it.name.lowercase() },
                { it.slug.lowercase() },
            ),
        )
        return active + archived
    }

    /** Deduplicated recent memory dream runs (newest first), including `status.last` if omitted from `history`. */
    fun recentDreamRuns(status: MemoryDreamStatus?): List<MemoryDreamRun> {
        if (status == null) return emptyList()
        val seen = LinkedHashSet<String>()
        val result = ArrayList<MemoryDreamRun>()
        fun addIfNew(run: MemoryDreamRun?) {
            if (run == null) return
            val id = run.id.raw.trim()
            if (id.isEmpty()) return
            if (seen.add(id)) result += run
        }
        addIfNew(status.last)
        status.history.forEach(::addIfNew)
        return result
    }

    fun isDreamUndoable(run: MemoryDreamRun): Boolean =
        run.id.raw.isNotBlank() && run.change?.undo == MemoryDreamUndo.Available

    /** Reassembles human edits over [originalContent] and verifies every Persona managed block is byte-for-byte intact. */
    fun assembleSafeSpaceMd(
        originalContent: String,
        humanEdits: Map<Int, String>,
    ): String? {
        val fields = SpaceMdText.editable(SpaceMdText.split(originalContent))
        val assembled = SpaceMdText.assemble(fields.parts, humanEdits)
        return assembled.takeIf { SpaceMdText.sameManagedBlocks(originalContent, it) }
    }

    fun classifyGeneralFailure(error: Throwable): Pair<SpatialAssistantMemoryErrorKind, String?> = when (error) {
        is TracksUnsupported -> SpatialAssistantMemoryErrorKind.Unsupported to null
        is AssistantRefused -> {
            val kind = when {
                error.code.contains("conflict", ignoreCase = true) ||
                    error.code.contains("revision", ignoreCase = true) -> SpatialAssistantMemoryErrorKind.RevisionConflict
                error.code.contains("not_found", ignoreCase = true) -> SpatialAssistantMemoryErrorKind.NotFound
                else -> SpatialAssistantMemoryErrorKind.Failed
            }
            kind to sanitizeDetail(error.message)
        }
        is HubFailure -> {
            val kind = when (error.status) {
                403 -> SpatialAssistantMemoryErrorKind.Forbidden
                404 -> SpatialAssistantMemoryErrorKind.NotFound
                405, 501 -> SpatialAssistantMemoryErrorKind.Unsupported
                409 -> SpatialAssistantMemoryErrorKind.RevisionConflict
                else -> SpatialAssistantMemoryErrorKind.Failed
            }
            kind to sanitizeDetail(error.message)
        }
        is UnsupportedOperationException -> SpatialAssistantMemoryErrorKind.Unsupported to null
        else -> SpatialAssistantMemoryErrorKind.Failed to sanitizeDetail(error.message)
    }

    fun classifySpaceMdFailure(error: Throwable): Pair<SpatialAssistantMemoryErrorKind, String?> {
        val hubFailure = error as? HubFailure
        val status = hubFailure?.status
        val code = hubFailure?.code.orEmpty()
        val mapped = Tracks.spaceMdError(status)
        val kind = when (mapped) {
            SpaceMdError.Stale -> SpatialAssistantMemoryErrorKind.SpaceMdConflict
            SpaceMdError.Managed -> {
                if (code.equals("space_md_invalid", ignoreCase = true)) {
                    SpatialAssistantMemoryErrorKind.Failed
                } else {
                    SpatialAssistantMemoryErrorKind.ManagedBlockChanged
                }
            }
            SpaceMdError.Missing -> SpatialAssistantMemoryErrorKind.SpaceMdMissing
            SpaceMdError.Offline -> SpatialAssistantMemoryErrorKind.SpaceMdOffline
            SpaceMdError.Other -> when {
                error is TracksUnsupported -> SpatialAssistantMemoryErrorKind.Unsupported
                status == 403 -> SpatialAssistantMemoryErrorKind.Forbidden
                status == 405 || status == 501 -> SpatialAssistantMemoryErrorKind.Unsupported
                else -> SpatialAssistantMemoryErrorKind.Failed
            }
        }
        return kind to sanitizeDetail(error.message)
    }

    fun sanitizeDetail(raw: String?): String? {
        val trimmed = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val cleaned = REDACT_AUTH_REGEX.replace(trimmed, "[redacted]")
            .replace('\n', ' ')
            .replace('\r', ' ')
            .replace(Regex("\\s+"), " ")
            .trim()
        return cleaned.take(MAX_DETAIL_CHARS).takeIf(String::isNotEmpty)
    }

    internal fun buildDemoSeed(
        hubGeneration: Long,
        copy: SpatialAssistantMemoryDemoCopy = SpatialAssistantMemoryDemoCopy(),
    ): SpatialAssistantMemoryDemoSeed {
        val notes = AssistantNotes(
            notes = copy.notesText,
            effective = copy.notesText,
            machineId = "demo-mac-studio",
        )
        val memoryFiles = listOf(
            MemoryFile(
                name = "ergonomics.md",
                content = "# ${copy.memoryFile1Title}\n\n${copy.memoryFile1Body}",
                updatedAt = "2026-12-20T18:30:00Z",
                card = MemoryCard(
                    title = copy.memoryFile1Title,
                    body = copy.memoryFile1Body,
                    category = "preferences",
                    revision = "demo-rev-1",
                    editMetadata = true,
                ),
            ),
            MemoryFile(
                name = "release-hygiene.md",
                content = "# ${copy.memoryFile2Title}\n\n${copy.memoryFile2Body}",
                updatedAt = "2026-12-19T14:15:00Z",
                card = MemoryCard(
                    title = copy.memoryFile2Title,
                    body = copy.memoryFile2Body,
                    category = "workflow",
                    revision = "demo-rev-2",
                    editMetadata = true,
                ),
            ),
        )
        val dreamRun = MemoryDreamRun(
            id = MemoryDreamOperationID("demo-dream-1"),
            kind = MemoryDreamKind.Preferences,
            state = MemoryDreamState.Changed,
            startedAt = "2026-12-20T03:00:00Z",
            finishedAt = "2026-12-20T03:00:14Z",
            change = MemoryDreamChange(
                summary = copy.dreamSummary,
                undo = MemoryDreamUndo.Available,
            ),
        )
        val dreams = MemoryDreamStatus(
            current = MemoryDreamCurrent(
                state = MemoryDreamPhase.Waiting,
                nextAt = "2026-12-21T03:00:00Z",
            ),
            last = dreamRun,
            history = listOf(dreamRun),
        )
        val places = listOf(
            SavedPlace(
                id = "demo-place-home",
                name = copy.place1Name,
                address = copy.place1Address,
                latitude = 37.3349,
                longitude = -122.0090,
                radiusMeters = 150,
                updatedAt = "2026-12-18T09:00:00Z",
            ),
            SavedPlace(
                id = "demo-place-lab",
                name = copy.place2Name,
                address = copy.place2Address,
                latitude = 37.3861,
                longitude = -122.0839,
                radiusMeters = 300,
                updatedAt = "2026-12-19T11:30:00Z",
            ),
        )
        val kinds = listOf(
            TrackKind(
                slug = Tracks.DEFAULT_KIND,
                title = copy.spaceKindTitle,
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 1)),
                builtin = true,
                revision = 1,
            ),
            TrackKind(
                slug = "reading",
                title = copy.readingKindTitle,
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 2)),
                builtin = false,
                revision = 1,
            ),
        )
        val tracks = listOf(
            Track(
                slug = "spatial-os",
                kind = Tracks.DEFAULT_KIND,
                title = copy.space1Title,
                description = copy.space1Description,
                defaultCategories = listOf("health"),
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 1)),
                builtin = false,
                archived = false,
                revision = 3,
            ),
            Track(
                slug = "reading-list",
                kind = "reading",
                title = copy.space2Title,
                description = copy.space2Description,
                defaultCategories = emptyList(),
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 2)),
                builtin = false,
                archived = false,
                revision = 1,
            ),
        )
        val space1Content = buildString {
            append(copy.space1HumanNote)
            append("\n\n<!-- persona:managed:state:begin -->\n")
            append(copy.space1ManagedSummary)
            append("\n<!-- persona:managed:state:end -->\n")
        }
        val spaceMdBySlug = mapOf(
            "spatial-os" to SpaceMd(
                content = space1Content,
                digest = "sha256:demo-spatial-os-1",
                state = copy.space1ManagedSummary,
            ),
            "reading-list" to SpaceMd(
                content = copy.space2HumanNote,
                digest = "sha256:demo-reading-1",
                state = "",
            ),
        )
        return SpatialAssistantMemoryDemoSeed(
            state = SpatialAssistantMemoryState(
                hubGeneration = hubGeneration,
                loaded = true,
                notes = notes,
                memoryFiles = memoryFiles,
                memoryDreams = dreams,
                places = places,
                tracks = tracks,
                trackKinds = kinds,
                selectedTrackSlug = "spatial-os",
                selectedSpaceMd = spaceMdBySlug["spatial-os"],
            ),
            spaceMdBySlug = spaceMdBySlug,
        )
    }
}
