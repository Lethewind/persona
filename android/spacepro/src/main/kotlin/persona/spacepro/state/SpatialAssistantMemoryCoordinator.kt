package persona.spacepro.state

import java.time.Instant
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.MemoryCard
import persona.core.contracts.api.MemoryEdit
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.api.SpaceMd
import persona.core.contracts.api.SpaceMdError
import persona.core.contracts.api.Track
import persona.core.contracts.api.TrackChange
import persona.core.contracts.api.TrackKind
import persona.core.contracts.api.Tracks
import persona.core.contracts.api.TracksUnsupported
import persona.core.contracts.generated.MemoryDreamUndo
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Serialized, hub-generation-fenced coordinator for Wave 41 native Assistant Memory, Notes,
 * Saved Places, and Domain Spaces (`SPACE.md`) backed by [AssistantManagement].
 *
 * Manager routing contract:
 * - Notes, Memory files/cards, Memory dreams, and Saved Places use `api.forManager(activeManager)`.
 * - Domain Spaces (Tracks, TrackKinds, and `SPACE.md`) ALWAYS use `api.forManager(null)` (the default
 *   manager) per `AssistantManagement` & `AssistantTracks` contract.
 *
 * Concurrency invariants:
 * - Mutual exclusion between `refresh` and `mutationJob` (`mutationActive` + `refreshSeq` + `mutationSeq`).
 * - Any refresh requested while a mutation is active is queued (`pendingRefreshAfterMutation`) and
 *   drained atomically when the mutation finishes rather than dropped.
 * - Recovery refreshes triggered by mutation failures start atomically inside the same `hubStorageLock`
 *   critical section that clears `mutationActive`, with `preserveErrorFeedback = true` so a secondary
 *   refresh error never overwrites the original mutation failure banner.
 */
internal class SpatialAssistantMemoryCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val isDemoModeLocked: () -> Boolean = { activeDemoHubLocked() != null },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val idGenerator: () -> String = { UUID.randomUUID().toString() },
) {
    /** Optional test override for deterministic JVM unit tests without live HTTP. */
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    private var refreshJob: Job? = null
    private var mutationJob: Job? = null
    private var spaceMdJob: Job? = null
    private var mutationActive: Boolean = false
    private var pendingRefreshAfterMutation: Boolean = false
    private var pendingSpaceMdReloadSlug: String? = null
    private var refreshSeq: Long = 0L
    private var mutationSeq: Long = 0L
    private var spaceMdLoadSeq: Long = 0L
    private var spaceMdReloadCounter: Long = 0L
    private var feedbackCounter: Long = 0L
    private val demoSpaceMdBySlug: MutableMap<String, SpaceMd> = LinkedHashMap()

    /** Caller MUST hold `hubStorageLock`. Advances all sequence fences and cancels active jobs. */
    fun clearLocked() {
        refreshSeq += 1L
        mutationSeq += 1L
        spaceMdLoadSeq += 1L
        mutationActive = false
        pendingRefreshAfterMutation = false
        pendingSpaceMdReloadSlug = null
        refreshJob?.cancel()
        refreshJob = null
        mutationJob?.cancel()
        mutationJob = null
        spaceMdJob?.cancel()
        spaceMdJob = null
        demoSpaceMdBySlug.clear()
    }

    /** Caller MUST hold `hubStorageLock`. Seeds in-memory Demo `SPACE.md` fixtures on `enterDemo`. */
    fun seedDemoSpaceMdLocked(spaceMdBySlug: Map<String, SpaceMd>) {
        demoSpaceMdBySlug.clear()
        demoSpaceMdBySlug.putAll(spaceMdBySlug)
    }

    fun selectSection(
        section: SpatialKnowledgeSection,
        expectedHubGen: Long? = null,
    ) {
        var shouldRefresh = false
        var hubGen = 0L
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val currentManager = resolveManagerLocked()
            val curMem = state.value.assistantMemory
            val changedSection = curMem.activeSection != section
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        hubGeneration = hubGen,
                        activeSection = section,
                    ),
                )
            }
            if (section != SpatialKnowledgeSection.KnowledgeBase &&
                (!curMem.loaded || curMem.loadedManager != currentManager || changedSection)
            ) {
                shouldRefresh = !curMem.loaded || curMem.loadedManager != currentManager
            }
        }
        if (shouldRefresh) {
            refresh(expectedHubGen = hubGen)
        }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    fun refresh(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            launchRefreshLocked(
                expectedHubGen = expectedHubGen,
                preserveErrorFeedback = false,
            )
        }
    }

    fun selectTrack(
        slug: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanSlug = slug.trim()
        if (cleanSlug.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val curMem = state.value.assistantMemory
            val switchingSlug = curMem.selectedTrackSlug != cleanSlug
            // P2-A: Re-selecting an already-loaded track is a no-op so unsaved SPACE.md edits
            // and active 409 conflict notices cannot be wiped outside the 2-step Reload confirmation.
            if (!switchingSlug && curMem.selectedSpaceMd != null) {
                return
            }
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        selectedTrackSlug = cleanSlug,
                        selectedSpaceMd = if (switchingSlug) null else cur.assistantMemory.selectedSpaceMd,
                        spaceMdConflictNotice = if (switchingSlug) false else cur.assistantMemory.spaceMdConflictNotice,
                        spaceMdError = null,
                    ),
                )
            }
            launchSpaceMdLoadLocked(slug = cleanSlug, hubGen = hubGen, bumpReloadNonce = switchingSlug)
        }
    }

    fun reloadSpaceMd(
        slug: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanSlug = slug.trim()
        if (cleanSlug.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            launchSpaceMdLoadLocked(slug = cleanSlug, hubGen = hubGen, bumpReloadNonce = true)
        }
    }

    fun saveNotes(
        text: String,
        expectedHubGen: Long? = null,
    ) {
        val bounded = text.take(SpatialAssistantMemoryModel.MAX_NOTES_CHARS)
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantMemory.notesSupported) SpatialAssistantMemoryErrorKind.Unsupported else null
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            notes = cur.assistantMemory.notes.copy(
                                notes = bounded,
                                effective = bounded,
                            ),
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.NotesSaved)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.setNotes(bounded)
            val confirmed = runCatching { api.notes() }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.NotesSaved) { mem ->
                mem.copy(
                    notes = confirmed ?: mem.notes.copy(notes = bounded, effective = bounded),
                    notesSupported = true,
                )
            }
        }
    }

    fun saveMemoryFile(
        name: String,
        content: String,
        isUpdate: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val normalized = SpatialAssistantMemoryModel.normalizeMemoryFileName(name)
        if (normalized == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.InvalidMemoryName)
            return
        }
        val notice = if (isUpdate) {
            SpatialAssistantMemoryNoticeKind.MemoryUpdated
        } else {
            SpatialAssistantMemoryNoticeKind.MemoryCreated
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val existing = st.assistantMemory.memoryFiles.firstOrNull { it.name.equals(normalized, ignoreCase = true) }
                when {
                    !st.assistantMemory.memorySupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    !isUpdate && existing != null -> SpatialAssistantMemoryErrorKind.DuplicateMemoryName
                    existing != null && !SpatialAssistantMemoryModel.isMemoryFileEditable(existing) ->
                        SpatialAssistantMemoryErrorKind.Forbidden
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val nowIso = Instant.now().toString()
                mutateDemoStateLocked(ctx) { cur ->
                    val existing = cur.assistantMemory.memoryFiles.firstOrNull { it.name == normalized }
                    val updatedFile = MemoryFile(
                        name = normalized,
                        content = content,
                        updatedAt = nowIso,
                        card = existing?.card?.copy(
                            body = content,
                            revision = "demo-rev-${idGenerator().take(6)}",
                        ),
                    )
                    val nextFiles = if (existing != null) {
                        cur.assistantMemory.memoryFiles.map { if (it.name == normalized) updatedFile else it }
                    } else {
                        listOf(updatedFile) + cur.assistantMemory.memoryFiles
                    }
                    cur.copy(assistantMemory = cur.assistantMemory.copy(memoryFiles = nextFiles))
                }
                finishSuccess(ctx, notice)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.saveMemory(normalized, content)
            val refreshed = fetchMemoryFilesOrNull(api)
            val nowIso = Instant.now().toString()
            applyMutationResultAndFinish(ctx, notice) { mem ->
                val files = refreshed ?: run {
                    val existing = mem.memoryFiles.firstOrNull { it.name == normalized }
                    val optimistic = MemoryFile(name = normalized, content = content, updatedAt = nowIso)
                    if (existing != null) {
                        mem.memoryFiles.map { if (it.name == normalized) optimistic else it }
                    } else {
                        listOf(optimistic) + mem.memoryFiles
                    }
                }
                mem.copy(memoryFiles = files, memorySupported = true)
            }
        }
    }

    fun editMemoryCard(
        name: String,
        revision: String,
        title: String?,
        category: String?,
        body: String?,
        expectedHubGen: Long? = null,
    ) {
        val normalized = SpatialAssistantMemoryModel.normalizeMemoryFileName(name)
        val cleanRevision = revision.trim()
        if (normalized == null || cleanRevision.isEmpty()) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.InvalidMemoryName)
            return
        }
        val cleanTitle = title?.trim()?.takeIf(String::isNotEmpty)
        val cleanCategory = category?.trim()
        val cleanBody = body
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantMemory.memorySupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    st.assistantMemory.memoryFiles.none { it.name == normalized } -> SpatialAssistantMemoryErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val nowIso = Instant.now().toString()
                mutateDemoStateLocked(ctx) { cur ->
                    val nextFiles = cur.assistantMemory.memoryFiles.map { file ->
                        if (file.name != normalized) {
                            file
                        } else {
                            val prevCard = file.card ?: MemoryCard(title = file.name, body = file.content)
                            val nextTitle = cleanTitle ?: prevCard.title
                            val nextCategory = cleanCategory ?: prevCard.category
                            val nextBody = cleanBody ?: prevCard.body
                            file.copy(
                                content = "# $nextTitle\n\n$nextBody",
                                updatedAt = nowIso,
                                card = prevCard.copy(
                                    title = nextTitle,
                                    category = nextCategory,
                                    body = nextBody,
                                    revision = "demo-rev-${idGenerator().take(6)}",
                                ),
                            )
                        }
                    }
                    cur.copy(assistantMemory = cur.assistantMemory.copy(memoryFiles = nextFiles))
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.MemoryUpdated)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.editMemory(
                name = normalized,
                edit = MemoryEdit(
                    revision = cleanRevision,
                    title = cleanTitle,
                    category = cleanCategory,
                    body = cleanBody,
                ),
            )
            val refreshed = fetchMemoryFilesOrNull(api)
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.MemoryUpdated) { mem ->
                val files = refreshed ?: mem.memoryFiles.map { if (it.name == normalized) updated else it }
                mem.copy(memoryFiles = files, memorySupported = true)
            }
        }
    }

    fun deleteMemoryFile(
        name: String,
        expectedHubGen: Long? = null,
    ) {
        val normalized = SpatialAssistantMemoryModel.normalizeMemoryFileName(name)
        if (normalized == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.InvalidMemoryName)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantMemory.memorySupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    st.assistantMemory.memoryFiles.none { it.name == normalized } -> SpatialAssistantMemoryErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            memoryFiles = cur.assistantMemory.memoryFiles.filterNot { it.name == normalized },
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.MemoryDeleted)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.deleteMemory(normalized)
            val refreshed = fetchMemoryFilesOrNull(api)
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.MemoryDeleted) { mem ->
                val files = refreshed ?: mem.memoryFiles.filterNot { it.name == normalized }
                mem.copy(memoryFiles = files, memorySupported = true)
            }
        }
    }

    fun undoMemoryDream(
        runId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantMemoryModel.normalizeEntityId(runId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val run = SpatialAssistantMemoryModel.recentDreamRuns(st.assistantMemory.memoryDreams)
                    .firstOrNull { it.id.raw == cleanId }
                when {
                    run == null -> SpatialAssistantMemoryErrorKind.NotFound
                    !SpatialAssistantMemoryModel.isDreamUndoable(run) -> SpatialAssistantMemoryErrorKind.RevisionConflict
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val status = cur.assistantMemory.memoryDreams ?: return@mutateDemoStateLocked cur
                    fun markUndone(run: persona.core.contracts.generated.MemoryDreamRun): persona.core.contracts.generated.MemoryDreamRun =
                        if (run.id.raw == cleanId) {
                            run.copy(change = run.change?.copy(undo = MemoryDreamUndo.Undone))
                        } else {
                            run
                        }
                    val nextStatus = status.copy(
                        last = status.last?.let(::markUndone),
                        history = status.history.map(::markUndone),
                    )
                    cur.copy(assistantMemory = cur.assistantMemory.copy(memoryDreams = nextStatus))
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.DreamUndone)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updatedDreams = api.undoMemoryDream(cleanId)
            val targetAfter = SpatialAssistantMemoryModel.recentDreamRuns(updatedDreams)
                .firstOrNull { it.id.raw == cleanId }
            val confirmedUndone = targetAfter?.change?.undo == MemoryDreamUndo.Undone
            if (!confirmedUndone) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return@launchMutation
                    state.update { cur ->
                        cur.copy(assistantMemory = cur.assistantMemory.copy(memoryDreams = updatedDreams))
                    }
                }
                finishErrorAndRefresh(ctx, SpatialAssistantMemoryErrorKind.RevisionConflict, null)
                return@launchMutation
            }
            val refreshedFiles = fetchMemoryFilesOrNull(api)
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.DreamUndone) { mem ->
                mem.copy(
                    memoryDreams = updatedDreams,
                    memoryFiles = refreshedFiles ?: mem.memoryFiles,
                )
            }
        }
    }

    fun savePlace(
        id: String,
        name: String,
        address: String,
        latitudeText: String,
        longitudeText: String,
        radiusMeters: Int,
        expectedHubGen: Long? = null,
    ) {
        val valid = SpatialAssistantMemoryModel.validatePlace(
            id = id,
            name = name,
            address = address,
            latitudeText = latitudeText,
            longitudeText = longitudeText,
            radiusMeters = radiusMeters,
        )
        if (valid == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.InvalidPlace)
            return
        }
        val notice = if (valid.id.isBlank()) {
            SpatialAssistantMemoryNoticeKind.PlaceCreated
        } else {
            SpatialAssistantMemoryNoticeKind.PlaceUpdated
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantMemory.placesSupported) SpatialAssistantMemoryErrorKind.Unsupported else null
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val nowIso = Instant.now().toString()
                mutateDemoStateLocked(ctx) { cur ->
                    val assignedId = valid.id.ifBlank { "demo-place-${idGenerator().take(8)}" }
                    val saved = valid.copy(id = assignedId, updatedAt = nowIso)
                    val exists = cur.assistantMemory.places.any { it.id == assignedId }
                    val nextPlaces = if (exists) {
                        cur.assistantMemory.places.map { if (it.id == assignedId) saved else it }
                    } else {
                        cur.assistantMemory.places + saved
                    }
                    cur.copy(assistantMemory = cur.assistantMemory.copy(places = nextPlaces))
                }
                finishSuccess(ctx, notice)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val saved = api.savePlace(valid)
            val refreshed = runCatching { api.places() }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
            applyMutationResultAndFinish(ctx, notice) { mem ->
                val nextPlaces = refreshed ?: run {
                    val exists = mem.places.any { it.id == saved.id }
                    if (exists) mem.places.map { if (it.id == saved.id) saved else it } else mem.places + saved
                }
                mem.copy(places = nextPlaces, placesSupported = true)
            }
        }
    }

    fun deletePlace(
        id: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantMemoryModel.normalizeEntityId(id)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantMemory.placesSupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    st.assistantMemory.places.none { it.id == cleanId } -> SpatialAssistantMemoryErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            places = cur.assistantMemory.places.filterNot { it.id == cleanId },
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.PlaceDeleted)
                return@launchMutation
            }
            val api = ctx.managerApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.deletePlace(cleanId)
            val refreshed = runCatching { api.places() }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.PlaceDeleted) { mem ->
                val nextPlaces = refreshed ?: mem.places.filterNot { it.id == cleanId }
                mem.copy(places = nextPlaces, placesSupported = true)
            }
        }
    }

    fun createTrack(
        title: String,
        rawSlug: String,
        kind: String,
        icon: String = "",
        description: String = "",
        defaultCategories: List<String> = emptyList(),
        expectedHubGen: Long? = null,
    ) {
        val validated: TrackCreateValidation = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val mem = state.value.assistantMemory
            SpatialAssistantMemoryModel.validateTrackCreate(
                title = title,
                rawSlug = rawSlug,
                requestedKind = kind,
                icon = icon,
                description = description,
                defaultCategories = defaultCategories,
                existingTracks = mem.tracks,
                availableKinds = mem.trackKinds,
            )
        }
        val request = when (validated) {
            is TrackCreateValidation.Invalid -> {
                emitValidationError(expectedHubGen, validated.error)
                return
            }
            is TrackCreateValidation.Valid -> validated.request
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantMemory.tracksSupported) SpatialAssistantMemoryErrorKind.Unsupported else null
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val created = Track(
                    slug = request.slug,
                    kind = request.kind,
                    title = request.title,
                    icon = request.icon,
                    description = request.description,
                    defaultCategories = request.defaultCategories,
                    revision = 1,
                )
                val initialMd = SpaceMd(
                    content = "# ${created.title}\n\n${created.description}",
                    digest = "sha256:demo-${created.slug}-1",
                    state = "",
                )
                mutateDemoStateLocked(ctx) { cur ->
                    demoSpaceMdBySlug[created.slug] = initialMd
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(cur.assistantMemory.tracks, created)),
                            selectedTrackSlug = created.slug,
                            selectedSpaceMd = initialMd,
                            spaceMdConflictNotice = false,
                            spaceMdError = null,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.SpaceCreated)
                return@launchMutation
            }
            val api = ctx.defaultApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val created = api.createTrack(request)
            var loadedSpaceMd: SpaceMd? = null
            var loadedSpaceMdError: SpaceMdError? = null
            try {
                loadedSpaceMd = api.spaceMd(created.slug)
            } catch (ce: CancellationException) {
                throw ce
            } catch (error: Throwable) {
                loadedSpaceMdError = Tracks.spaceMdError((error as? HubFailure)?.status)
            }
            val reloadNonce = synchronized(hubStorageLock) { ++spaceMdReloadCounter }
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.SpaceCreated) { mem ->
                mem.copy(
                    tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(mem.tracks, created)),
                    tracksSupported = true,
                    selectedTrackSlug = created.slug,
                    selectedSpaceMd = loadedSpaceMd,
                    spaceMdConflictNotice = false,
                    spaceMdError = loadedSpaceMdError,
                    spaceMdReloadNonce = reloadNonce,
                )
            }
        }
    }

    fun updateTrack(
        slug: String,
        revision: Long,
        title: String,
        description: String,
        defaultCategories: List<String>,
        expectedHubGen: Long? = null,
    ) {
        val cleanSlug = slug.trim()
        val cleanTitle = title.trim()
        if (cleanTitle.isEmpty() || cleanTitle.length > SpatialAssistantMemoryModel.MAX_SPACE_TITLE_CHARS) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.InvalidSpaceTitle)
            return
        }
        val cleanDescription = description.trim().take(SpatialAssistantMemoryModel.MAX_SPACE_DESCRIPTION_CHARS)
        val cleanCategories = defaultCategories.map(String::trim).filter(String::isNotEmpty).distinct()
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantMemory.tracksSupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    st.assistantMemory.tracks.none { it.slug == cleanSlug } -> SpatialAssistantMemoryErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val target = cur.assistantMemory.tracks.firstOrNull { it.slug == cleanSlug }
                        ?: return@mutateDemoStateLocked cur
                    val updated = target.copy(
                        title = cleanTitle,
                        description = cleanDescription,
                        defaultCategories = cleanCategories,
                        revision = target.revision + 1,
                    )
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(cur.assistantMemory.tracks, updated)),
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.SpaceUpdated)
                return@launchMutation
            }
            val api = ctx.defaultApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.changeTrack(
                slug = cleanSlug,
                change = TrackChange(
                    revision = revision,
                    title = cleanTitle,
                    description = cleanDescription,
                    defaultCategories = cleanCategories,
                ),
            )
            applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.SpaceUpdated) { mem ->
                mem.copy(
                    tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(mem.tracks, updated)),
                )
            }
        }
    }

    fun toggleArchiveTrack(
        slug: String,
        revision: Long,
        archived: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val cleanSlug = slug.trim()
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantMemory.tracks.firstOrNull { it.slug == cleanSlug }
                when {
                    !st.assistantMemory.tracksSupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    target == null -> SpatialAssistantMemoryErrorKind.NotFound
                    target.builtin && archived -> SpatialAssistantMemoryErrorKind.Forbidden
                    else -> null
                }
            },
        ) { ctx ->
            val notice = if (archived) {
                SpatialAssistantMemoryNoticeKind.SpaceArchived
            } else {
                SpatialAssistantMemoryNoticeKind.SpaceRestored
            }
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val target = cur.assistantMemory.tracks.firstOrNull { it.slug == cleanSlug }
                        ?: return@mutateDemoStateLocked cur
                    val updated = target.copy(archived = archived, revision = target.revision + 1)
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(cur.assistantMemory.tracks, updated)),
                        ),
                    )
                }
                finishSuccess(ctx, notice)
                return@launchMutation
            }
            val api = ctx.defaultApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.changeTrack(
                slug = cleanSlug,
                change = TrackChange(revision = revision, archived = archived),
            )
            applyMutationResultAndFinish(ctx, notice) { mem ->
                mem.copy(
                    tracks = SpatialAssistantMemoryModel.orderedTracks(Tracks.noted(mem.tracks, updated)),
                )
            }
        }
    }

    fun saveSpaceMd(
        slug: String,
        baseDigest: String,
        originalContent: String,
        humanEdits: Map<Int, String>,
        expectedHubGen: Long? = null,
    ) {
        val cleanSlug = slug.trim()
        if (cleanSlug.isEmpty()) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.NotFound)
            return
        }
        val assembled = SpatialAssistantMemoryModel.assembleSafeSpaceMd(originalContent, humanEdits)
        if (assembled == null) {
            emitValidationError(expectedHubGen, SpatialAssistantMemoryErrorKind.ManagedBlockChanged)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantMemory.tracksSupported -> SpatialAssistantMemoryErrorKind.Unsupported
                    st.assistantMemory.tracks.none { it.slug == cleanSlug } -> SpatialAssistantMemoryErrorKind.SpaceMdMissing
                    else -> null
                }
            },
            classifyError = SpatialAssistantMemoryModel::classifySpaceMdFailure,
        ) { ctx ->
            if (ctx.demoMode) {
                val currentDigest = synchronized(hubStorageLock) { demoSpaceMdBySlug[cleanSlug]?.digest.orEmpty() }
                if (baseDigest.isNotEmpty() && currentDigest.isNotEmpty() && baseDigest != currentDigest) {
                    finishSpaceMdConflict(ctx, null)
                    return@launchMutation
                }
                val nextMd = SpaceMd(
                    content = assembled,
                    digest = "sha256:demo-$cleanSlug-${idGenerator().take(6)}",
                    state = synchronized(hubStorageLock) { demoSpaceMdBySlug[cleanSlug]?.state.orEmpty() },
                )
                val reloadNonce = synchronized(hubStorageLock) { ++spaceMdReloadCounter }
                mutateDemoStateLocked(ctx) { cur ->
                    demoSpaceMdBySlug[cleanSlug] = nextMd
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            selectedTrackSlug = cleanSlug,
                            selectedSpaceMd = nextMd,
                            spaceMdConflictNotice = false,
                            spaceMdError = null,
                            spaceMdReloadNonce = reloadNonce,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantMemoryNoticeKind.SpaceMdSaved)
                return@launchMutation
            }
            val api = ctx.defaultApi ?: run {
                finishError(ctx, SpatialAssistantMemoryErrorKind.Unsupported, null)
                return@launchMutation
            }
            try {
                val updated = api.writeSpaceMd(
                    slug = cleanSlug,
                    content = assembled,
                    baseDigest = baseDigest,
                )
                val reloadNonce = synchronized(hubStorageLock) { ++spaceMdReloadCounter }
                applyMutationResultAndFinish(ctx, SpatialAssistantMemoryNoticeKind.SpaceMdSaved) { mem ->
                    mem.copy(
                        selectedTrackSlug = cleanSlug,
                        selectedSpaceMd = updated,
                        spaceMdConflictNotice = false,
                        spaceMdError = null,
                        spaceMdReloadNonce = reloadNonce,
                    )
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (error: Throwable) {
                val (errKind, detail) = SpatialAssistantMemoryModel.classifySpaceMdFailure(error)
                when (errKind) {
                    SpatialAssistantMemoryErrorKind.SpaceMdConflict -> finishSpaceMdConflict(ctx, detail)
                    SpatialAssistantMemoryErrorKind.SpaceMdMissing -> finishErrorAndRefresh(ctx, errKind, detail)
                    // Non-conflict write errors (413, 5xx, 503, 400) preserve the user's SPACE.md draft and baseDigest.
                    else -> finishError(ctx, errKind, detail)
                }
            }
        }
    }

    private data class MutationContext(
        val hubGen: Long,
        val seq: Long,
        val manager: String?,
        val demoMode: Boolean,
        val managerApi: AssistantManagement?,
        val defaultApi: AssistantManagement?,
    )

    private sealed interface SectionResult<out T> {
        data class Loaded<T>(val value: T) : SectionResult<T>
        data object Unsupported : SectionResult<Nothing>
        data class Failed(val error: Throwable) : SectionResult<Nothing>
    }

    private data class SnapshotBundle(
        val notes: SectionResult<AssistantNotes>,
        val memoryFiles: SectionResult<List<MemoryFile>>,
        val memoryDreams: SectionResult<persona.core.contracts.generated.MemoryDreamStatus?>,
        val places: SectionResult<List<SavedPlace>>,
        val tracks: SectionResult<List<Track>>,
        val trackKinds: SectionResult<List<TrackKind>>,
    )

    private fun launchRefreshLocked(
        expectedHubGen: Long?,
        preserveErrorFeedback: Boolean,
    ) {
        val hubGen = currentGenLocked()
        if (expectedHubGen != null && hubGen != expectedHubGen) return
        if (mutationActive) {
            pendingRefreshAfterMutation = true
            return
        }
        if (assistantManagementOverride == null && isDemoModeLocked()) {
            val manager = resolveManagerLocked()
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        hubGeneration = hubGen,
                        loadedManager = manager,
                        loaded = true,
                        loading = false,
                    ),
                )
            }
            return
        }
        val manager = resolveManagerLocked()
        val managerApi = resolveApiLocked(hubGen, manager)
        val defaultApi = resolveApiLocked(hubGen, null)
        if (managerApi == null || defaultApi == null) {
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        hubGeneration = hubGen,
                        loading = false,
                    ),
                )
            }
            return
        }
        refreshSeq += 1L
        val seq = refreshSeq
        val capturedMutationSeq = mutationSeq
        val capturedSpaceMdSeq = spaceMdLoadSeq
        refreshJob?.cancel()
        val runScope = activeScopeLocked() ?: defaultScope
        state.update { cur ->
            cur.copy(
                assistantMemory = cur.assistantMemory.copy(
                    hubGeneration = hubGen,
                    loading = true,
                ),
            )
        }
        val job = runScope.launch(ioDispatcher) {
            try {
                val bundle = fetchAllSections(managerApi = managerApi, defaultApi = defaultApi)
                val (resolvedSlug, shouldFetchSpaceMd) = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    val nextTracks = when (val t = bundle.tracks) {
                        is SectionResult.Loaded -> SpatialAssistantMemoryModel.orderedTracks(t.value)
                        SectionResult.Unsupported -> emptyList()
                        is SectionResult.Failed -> state.value.assistantMemory.tracks
                    }
                    val curMem = state.value.assistantMemory
                    val curSelected = curMem.selectedTrackSlug
                    val pickedSlug = when {
                        curSelected != null && nextTracks.any { it.slug == curSelected } -> curSelected
                        else -> nextTracks.firstOrNull { !it.archived }?.slug ?: nextTracks.firstOrNull()?.slug
                    }
                    val preserveConflict = curMem.spaceMdConflictNotice && pickedSlug == curSelected
                    val userChangedTrack = spaceMdLoadSeq != capturedSpaceMdSeq
                    pickedSlug to (pickedSlug != null && bundle.tracks is SectionResult.Loaded && !preserveConflict && !userChangedTrack)
                }
                val fetchedSpaceMd: Pair<SpaceMd?, SpaceMdError?>? = if (shouldFetchSpaceMd && resolvedSlug != null) {
                    try {
                        defaultApi.spaceMd(resolvedSlug) to null
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (error: Throwable) {
                        null to Tracks.spaceMdError((error as? HubFailure)?.status)
                    }
                } else {
                    null
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    val firstFailure = listOf(
                        bundle.notes,
                        bundle.memoryFiles,
                        bundle.places,
                        bundle.tracks,
                    ).filterIsInstance<SectionResult.Failed>().firstOrNull()?.error
                    val classifiedFailure = firstFailure?.let(SpatialAssistantMemoryModel::classifyGeneralFailure)
                    val nonce = if (!preserveErrorFeedback && classifiedFailure != null) ++feedbackCounter else null
                    val userChangedTrack = spaceMdLoadSeq != capturedSpaceMdSeq
                    state.update { cur ->
                        val prev = cur.assistantMemory
                        val managerChanged = prev.loadedManager != manager
                        val nextNotes = when (val r = bundle.notes) {
                            is SectionResult.Loaded -> r.value to true
                            SectionResult.Unsupported -> AssistantNotes() to false
                            is SectionResult.Failed -> if (managerChanged) AssistantNotes() to prev.notesSupported else prev.notes to prev.notesSupported
                        }
                        val nextMemory = when (val r = bundle.memoryFiles) {
                            is SectionResult.Loaded -> r.value to true
                            SectionResult.Unsupported -> emptyList<MemoryFile>() to false
                            is SectionResult.Failed -> if (managerChanged) emptyList<MemoryFile>() to prev.memorySupported else prev.memoryFiles to prev.memorySupported
                        }
                        val nextDreams = when (val r = bundle.memoryDreams) {
                            is SectionResult.Loaded -> r.value to (r.value != null)
                            SectionResult.Unsupported -> null to false
                            is SectionResult.Failed -> if (managerChanged) null to prev.memoryDreamsSupported else prev.memoryDreams to prev.memoryDreamsSupported
                        }
                        val nextPlaces = when (val r = bundle.places) {
                            is SectionResult.Loaded -> r.value to true
                            SectionResult.Unsupported -> emptyList<SavedPlace>() to false
                            is SectionResult.Failed -> if (managerChanged) emptyList<SavedPlace>() to prev.placesSupported else prev.places to prev.placesSupported
                        }
                        val nextTracks = when (val r = bundle.tracks) {
                            is SectionResult.Loaded -> SpatialAssistantMemoryModel.orderedTracks(r.value) to true
                            SectionResult.Unsupported -> emptyList<Track>() to false
                            is SectionResult.Failed -> if (managerChanged) emptyList<Track>() to prev.tracksSupported else prev.tracks to prev.tracksSupported
                        }
                        val nextTrackKinds = when (val r = bundle.trackKinds) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported -> emptyList()
                            is SectionResult.Failed -> if (managerChanged) emptyList() else prev.trackKinds
                        }
                        val keepUserTrackSelection = userChangedTrack &&
                            nextTracks.second &&
                            prev.selectedTrackSlug != null &&
                            nextTracks.first.any { it.slug == prev.selectedTrackSlug }
                        val finalSelectedSlug = when {
                            !nextTracks.second -> null
                            keepUserTrackSelection -> prev.selectedTrackSlug
                            nextTracks.first.isEmpty() -> null
                            else -> resolvedSlug
                        }
                        val keepConflictState = prev.spaceMdConflictNotice && finalSelectedSlug == prev.selectedTrackSlug
                        val finalSpaceMd = when {
                            !nextTracks.second || finalSelectedSlug == null -> null
                            keepUserTrackSelection || keepConflictState -> prev.selectedSpaceMd
                            fetchedSpaceMd != null && fetchedSpaceMd.first != null -> fetchedSpaceMd.first
                            fetchedSpaceMd != null -> if (finalSelectedSlug == prev.selectedTrackSlug) prev.selectedSpaceMd else null
                            finalSelectedSlug == prev.selectedTrackSlug -> prev.selectedSpaceMd
                            else -> null
                        }
                        val finalSpaceMdError = when {
                            !nextTracks.second -> null
                            keepUserTrackSelection || keepConflictState -> prev.spaceMdError
                            fetchedSpaceMd != null -> fetchedSpaceMd.second
                            else -> prev.spaceMdError
                        }
                        var nextState = prev.copy(
                            hubGeneration = hubGen,
                            loadedManager = manager,
                            loading = false,
                            loaded = true,
                            notes = nextNotes.first,
                            notesSupported = nextNotes.second,
                            memoryFiles = nextMemory.first,
                            memorySupported = nextMemory.second,
                            memoryDreams = nextDreams.first,
                            memoryDreamsSupported = nextDreams.second,
                            places = nextPlaces.first,
                            placesSupported = nextPlaces.second,
                            tracks = nextTracks.first,
                            tracksSupported = nextTracks.second,
                            trackKinds = nextTrackKinds,
                            selectedTrackSlug = finalSelectedSlug,
                            selectedSpaceMd = finalSpaceMd,
                            spaceMdError = finalSpaceMdError,
                            spaceMdConflictNotice = if (keepConflictState) true else prev.spaceMdConflictNotice && finalSelectedSlug == prev.selectedTrackSlug,
                        )
                        if (nonce != null && classifiedFailure != null) {
                            nextState = nextState.copy(
                                feedbackKind = null,
                                feedbackErrorKind = classifiedFailure.first,
                                feedbackDetail = classifiedFailure.second,
                                feedbackNonce = nonce,
                            )
                        }
                        cur.copy(assistantMemory = nextState)
                    }
                }
            } catch (ce: CancellationException) {
                clearLoadingIfCurrent(hubGen, seq)
                throw ce
            } catch (error: Throwable) {
                val (errKind, detail) = SpatialAssistantMemoryModel.classifyGeneralFailure(error)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    if (preserveErrorFeedback) {
                        state.update { cur ->
                            cur.copy(assistantMemory = cur.assistantMemory.copy(loading = false))
                        }
                    } else {
                        val nonce = ++feedbackCounter
                        state.update { cur ->
                            cur.copy(
                                assistantMemory = cur.assistantMemory.copy(
                                    loading = false,
                                    feedbackKind = null,
                                    feedbackErrorKind = errKind,
                                    feedbackDetail = detail,
                                    feedbackNonce = nonce,
                                ),
                            )
                        }
                    }
                }
            }
        }
        refreshJob = job
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (refreshJob === job) refreshJob = null
            }
        }
    }

    private fun launchSpaceMdLoadLocked(
        slug: String,
        hubGen: Long,
        bumpReloadNonce: Boolean = false,
    ) {
        if (mutationActive) {
            pendingSpaceMdReloadSlug = slug
            return
        }
        if (assistantManagementOverride == null && isDemoModeLocked()) {
            val md = demoSpaceMdBySlug[slug]
            val reloadNonce = if (bumpReloadNonce && md != null) ++spaceMdReloadCounter else state.value.assistantMemory.spaceMdReloadNonce
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        selectedTrackSlug = slug,
                        selectedSpaceMd = md,
                        spaceMdLoading = false,
                        spaceMdError = if (md == null) SpaceMdError.Missing else null,
                        spaceMdConflictNotice = false,
                        spaceMdReloadNonce = reloadNonce,
                    ),
                )
            }
            return
        }
        val defaultApi = resolveApiLocked(hubGen, null) ?: return
        spaceMdLoadSeq += 1L
        val seq = spaceMdLoadSeq
        val capturedMutationSeq = mutationSeq
        spaceMdJob?.cancel()
        val runScope = activeScopeLocked() ?: defaultScope
        state.update { cur ->
            val switchingSlug = cur.assistantMemory.selectedTrackSlug != slug
            cur.copy(
                assistantMemory = cur.assistantMemory.copy(
                    selectedTrackSlug = slug,
                    selectedSpaceMd = if (switchingSlug) null else cur.assistantMemory.selectedSpaceMd,
                    spaceMdLoading = true,
                    spaceMdError = null,
                ),
            )
        }
        val job = runScope.launch(ioDispatcher) {
            try {
                val md = defaultApi.spaceMd(slug)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || spaceMdLoadSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    val reloadNonce = if (bumpReloadNonce) ++spaceMdReloadCounter else state.value.assistantMemory.spaceMdReloadNonce
                    state.update { cur ->
                        cur.copy(
                            assistantMemory = cur.assistantMemory.copy(
                                selectedTrackSlug = slug,
                                selectedSpaceMd = md,
                                spaceMdLoading = false,
                                spaceMdError = null,
                                spaceMdConflictNotice = false,
                                spaceMdReloadNonce = reloadNonce,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && spaceMdLoadSeq == seq) {
                        state.update { cur ->
                            cur.copy(assistantMemory = cur.assistantMemory.copy(spaceMdLoading = false))
                        }
                    }
                }
                throw ce
            } catch (error: Throwable) {
                val mappedError = Tracks.spaceMdError((error as? HubFailure)?.status)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || spaceMdLoadSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    state.update { cur ->
                        cur.copy(
                            assistantMemory = cur.assistantMemory.copy(
                                selectedTrackSlug = slug,
                                spaceMdLoading = false,
                                spaceMdError = mappedError,
                            ),
                        )
                    }
                }
            }
        }
        spaceMdJob = job
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (spaceMdJob === job) spaceMdJob = null
            }
        }
    }

    private suspend fun fetchAllSections(
        managerApi: AssistantManagement,
        defaultApi: AssistantManagement,
    ): SnapshotBundle = coroutineScope {
        val notesDef = async { fetchSection { managerApi.notes() } }
        val memoryDef = async {
            fetchSection {
                try {
                    managerApi.memoryCards()
                } catch (ce: CancellationException) {
                    throw ce
                } catch (failure: HubFailure) {
                    if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
                        managerApi.memory()
                    } else {
                        throw failure
                    }
                }
            }
        }
        val dreamsDef = async { fetchSection { managerApi.memoryDreams() } }
        val placesDef = async { fetchSection { managerApi.places() } }
        val tracksDef = async { fetchSection { defaultApi.tracks() } }
        val kindsDef = async { fetchSection { defaultApi.trackKinds() } }
        SnapshotBundle(
            notes = notesDef.await(),
            memoryFiles = memoryDef.await(),
            memoryDreams = dreamsDef.await(),
            places = placesDef.await(),
            tracks = tracksDef.await(),
            trackKinds = kindsDef.await(),
        )
    }

    private suspend inline fun <T> fetchSection(block: () -> T): SectionResult<T> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: TracksUnsupported) {
        SectionResult.Unsupported
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
            SectionResult.Unsupported
        } else {
            SectionResult.Failed(failure)
        }
    } catch (error: Throwable) {
        SectionResult.Failed(error)
    }

    private suspend fun fetchMemoryFilesOrNull(api: AssistantManagement): List<MemoryFile>? =
        runCatching {
            try {
                api.memoryCards()
            } catch (ce: CancellationException) {
                throw ce
            } catch (failure: HubFailure) {
                if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
                    api.memory()
                } else {
                    throw failure
                }
            }
        }.onFailure { if (it is CancellationException) throw it }.getOrNull()

    private fun resolveManagerLocked(): String? {
        val active = state.value.activeAssistantSession
        return if (active != null) {
            SpatialAssistantMemoryModel.normalizeManager(active.manager)
        } else {
            state.value.assistantMemory.loadedManager
        }
    }

    private fun resolveApiLocked(hubGen: Long, manager: String?): AssistantManagement? {
        assistantManagementOverride?.let { return it.forManager(manager) }
        val connection = activeLiveConnectionLocked() ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked() ?: return null
        return HttpAssistantManagement(
            baseUrl = baseUrl,
            token = token,
            client = connection.http.client,
            isCurrent = {
                synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                }
            },
        ).forManager(manager)
    }

    private fun emitValidationError(
        expectedHubGen: Long?,
        kind: SpatialAssistantMemoryErrorKind,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = null,
                        feedbackNonce = nonce,
                    ),
                )
            }
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        precondition: ((SpatialUiState) -> SpatialAssistantMemoryErrorKind?)? = null,
        classifyError: (Throwable) -> Pair<SpatialAssistantMemoryErrorKind, String?> = SpatialAssistantMemoryModel::classifyGeneralFailure,
        block: suspend (MutationContext) -> Unit,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationActive) return
            val curState = state.value
            val preError = precondition?.invoke(curState)
            if (preError != null) {
                val nonce = ++feedbackCounter
                state.update { cur ->
                    cur.copy(
                        assistantMemory = cur.assistantMemory.copy(
                            feedbackKind = null,
                            feedbackErrorKind = preError,
                            feedbackDetail = null,
                            feedbackNonce = nonce,
                        ),
                    )
                }
                return
            }
            mutationSeq += 1L
            refreshSeq += 1L
            spaceMdLoadSeq += 1L
            if (spaceMdJob?.isActive == true && curState.assistantMemory.selectedSpaceMd == null) {
                pendingSpaceMdReloadSlug = curState.assistantMemory.selectedTrackSlug
            }
            refreshJob?.cancel()
            refreshJob = null
            spaceMdJob?.cancel()
            spaceMdJob = null
            mutationActive = true
            val seq = mutationSeq
            val manager = resolveManagerLocked()
            val demoMode = assistantManagementOverride == null && isDemoModeLocked()
            val managerApi = if (demoMode) null else resolveApiLocked(hubGen, manager)
            val defaultApi = if (demoMode) null else resolveApiLocked(hubGen, null)
            val ctx = MutationContext(
                hubGen = hubGen,
                seq = seq,
                manager = manager,
                demoMode = demoMode,
                managerApi = managerApi,
                defaultApi = defaultApi,
            )
            val runScope = activeScopeLocked() ?: defaultScope
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        hubGeneration = hubGen,
                        loading = false,
                        spaceMdLoading = false,
                        busy = true,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            val job = runScope.launch(ioDispatcher) {
                try {
                    block(ctx)
                } catch (ce: CancellationException) {
                    clearBusyIfCurrent(ctx)
                    throw ce
                } catch (error: Throwable) {
                    val (errKind, detail) = classifyError(error)
                    finishErrorAndRefresh(ctx, errKind, detail)
                }
            }
            mutationJob = job
            job.invokeOnCompletion {
                synchronized(hubStorageLock) {
                    if (mutationJob === job) {
                        mutationJob = null
                        mutationActive = false
                        drainPendingRefreshLocked(hubGen = hubGen, preserveErrorFeedback = false)
                    }
                }
            }
        }
    }

    private fun drainPendingRefreshLocked(
        hubGen: Long,
        preserveErrorFeedback: Boolean,
    ) {
        if (currentGenLocked() != hubGen || mutationActive) return
        val pendingSlug = pendingSpaceMdReloadSlug
        pendingSpaceMdReloadSlug = null
        if (pendingRefreshAfterMutation) {
            pendingRefreshAfterMutation = false
            launchRefreshLocked(
                expectedHubGen = hubGen,
                preserveErrorFeedback = preserveErrorFeedback,
            )
            return
        }
        if (!pendingSlug.isNullOrBlank() && state.value.assistantMemory.selectedTrackSlug == pendingSlug) {
            launchSpaceMdLoadLocked(slug = pendingSlug, hubGen = hubGen, bumpReloadNonce = true)
        }
    }

    private fun applyMutationResultAndFinish(
        ctx: MutationContext,
        notice: SpatialAssistantMemoryNoticeKind,
        transform: (SpatialAssistantMemoryState) -> SpatialAssistantMemoryState,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                val updated = transform(cur.assistantMemory).copy(
                    busy = false,
                    feedbackKind = notice,
                    feedbackErrorKind = null,
                    feedbackDetail = null,
                    feedbackNonce = nonce,
                )
                cur.copy(assistantMemory = updated)
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun finishSuccess(
        ctx: MutationContext,
        notice: SpatialAssistantMemoryNoticeKind,
    ) {
        applyMutationResultAndFinish(ctx, notice) { it }
    }

    private fun finishSpaceMdConflict(
        ctx: MutationContext,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        busy = false,
                        spaceMdConflictNotice = true,
                        spaceMdError = SpaceMdError.Stale,
                        feedbackKind = null,
                        feedbackErrorKind = SpatialAssistantMemoryErrorKind.SpaceMdConflict,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun finishError(
        ctx: MutationContext,
        errKind: SpatialAssistantMemoryErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = errKind,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun finishErrorAndRefresh(
        ctx: MutationContext,
        errKind: SpatialAssistantMemoryErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantMemory = cur.assistantMemory.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = errKind,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            val shouldRefresh = errKind in AUTO_REFRESH_ON_ERROR_KINDS && !ctx.demoMode
            if (shouldRefresh) {
                pendingRefreshAfterMutation = false
                launchRefreshLocked(
                    expectedHubGen = ctx.hubGen,
                    preserveErrorFeedback = true,
                )
            } else {
                drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
            }
        }
    }

    private fun clearBusyIfCurrent(ctx: MutationContext) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            state.update { cur ->
                cur.copy(assistantMemory = cur.assistantMemory.copy(busy = false))
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun clearLoadingIfCurrent(hubGen: Long, seq: Long) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || refreshSeq != seq) return
            state.update { cur ->
                cur.copy(assistantMemory = cur.assistantMemory.copy(loading = false))
            }
        }
    }

    private fun mutateDemoStateLocked(
        ctx: MutationContext,
        transform: (SpatialUiState) -> SpatialUiState,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            state.update(transform)
        }
    }

    companion object {
        private val AUTO_REFRESH_ON_ERROR_KINDS = setOf(
            SpatialAssistantMemoryErrorKind.RevisionConflict,
            SpatialAssistantMemoryErrorKind.NotFound,
            SpatialAssistantMemoryErrorKind.SpaceMdMissing,
            SpatialAssistantMemoryErrorKind.Failed,
        )
    }
}
