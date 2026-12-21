package persona.spacepro

import java.io.File
import javax.xml.parsers.DocumentBuilderFactory
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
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
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.MemoryCard
import persona.core.contracts.api.MemoryEdit
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.SavedPlace
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.SpaceMd
import persona.core.contracts.api.SpaceMdError
import persona.core.contracts.api.SpaceMdText
import persona.core.contracts.api.Track
import persona.core.contracts.api.TrackChange
import persona.core.contracts.api.TrackCreate
import persona.core.contracts.api.TrackKind
import persona.core.contracts.api.TrackKindConfig
import persona.core.contracts.api.TrackSidebar
import persona.core.contracts.api.Tracks
import persona.core.contracts.api.TracksUnsupported
import persona.core.contracts.SessionKey
import persona.core.contracts.generated.MemoryDreamChange
import persona.core.contracts.generated.MemoryDreamCurrent
import persona.core.contracts.generated.MemoryDreamKind
import persona.core.contracts.generated.MemoryDreamOperationID
import persona.core.contracts.generated.MemoryDreamPhase
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamState
import persona.core.contracts.generated.MemoryDreamStatus
import persona.core.contracts.generated.MemoryDreamUndo
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialAssistantMemoryCoordinator
import persona.spacepro.state.SpatialAssistantMemoryErrorKind
import persona.spacepro.state.SpatialAssistantMemoryModel
import persona.spacepro.state.SpatialAssistantMemoryNoticeKind
import persona.spacepro.state.SpatialKnowledgeSection
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TrackCreateValidation

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave41AssistantMemoryTest {

    // ---- Pure Model Unit Tests ----

    @Test
    fun model_validatesMemoryNamesPlacesTracksAndSpaceMdManagedBlocks() {
        // Memory filenames (matches server memoryNameRe and hard-blocks reserved MEMORY.md index)
        assertEquals("prefs.md", SpatialAssistantMemoryModel.normalizeMemoryFileName("  prefs.md  "))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("MEMORY.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("memory.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("notes"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("my note.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("笔记.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName(""))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName(".."))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("."))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("../secret.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("sub/file.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("sub\\file.md"))
        assertNull(SpatialAssistantMemoryModel.normalizeMemoryFileName("bad\u0000name.md"))

        // Saved places validation + radius clamp
        val validPlace = SpatialAssistantMemoryModel.validatePlace(
            id = "",
            name = "  Studio  ",
            address = "  100 Main St ",
            latitudeText = "37.3349",
            longitudeText = "-122.009",
            radiusMeters = 50,
        )
        assertNotNull(validPlace)
        assertEquals("Studio", validPlace!!.name)
        assertEquals("100 Main St", validPlace.address)
        assertEquals(SavedPlace.RADIUS_RANGE.first, validPlace.radiusMeters)

        val clampedHigh = SpatialAssistantMemoryModel.validatePlace("", "Lab", "", "0", "0", 9999)
        assertEquals(SavedPlace.RADIUS_RANGE.last, clampedHigh!!.radiusMeters)
        assertNull(SpatialAssistantMemoryModel.validatePlace("", "   ", "", "0", "0", 150))
        assertNull(SpatialAssistantMemoryModel.validatePlace("", "BadLat", "", "91.0", "0", 150))
        assertNull(SpatialAssistantMemoryModel.validatePlace("", "BadLon", "", "0", "-181.0", 150))
        assertNull(SpatialAssistantMemoryModel.validatePlace("", "NaN", "", "NaN", "0", 150))
        assertNull(SpatialAssistantMemoryModel.validatePlace("../bad", "Traversal", "", "0", "0", 150))

        // Track creation validation reusing canonical Tracks rules
        val existing = listOf(Track(slug = "spatial-os", kind = "space", title = "Spatial OS"))
        val kinds = listOf(
            TrackKind(slug = Tracks.ORCHESTRATION_KIND, title = "Main"),
            TrackKind(slug = "disabled-kind", title = "Disabled", disabled = "schema"),
            TrackKind(slug = "reading", title = "Reading"),
        )
        val autoSlug = SpatialAssistantMemoryModel.validateTrackCreate(
            title = "Spatial OS",
            rawSlug = "",
            requestedKind = Tracks.ORCHESTRATION_KIND,
            icon = "",
            description = "Notes",
            defaultCategories = listOf(" health ", "", "health", "finance"),
            existingTracks = existing,
            availableKinds = kinds,
        )
        assertTrue(autoSlug is TrackCreateValidation.Valid)
        val req = (autoSlug as TrackCreateValidation.Valid).request
        assertEquals("spatial-os-2", req.slug)
        assertEquals("reading", req.kind)
        assertEquals(listOf("health", "finance"), req.defaultCategories)

        // Reserved & duplicate slugs rejected
        assertEquals(
            TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.InvalidSpaceSlug),
            SpatialAssistantMemoryModel.validateTrackCreate("Health", "health", "reading", "", "", emptyList(), existing, kinds),
        )
        assertEquals(
            TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.InvalidSpaceSlug),
            SpatialAssistantMemoryModel.validateTrackCreate("New", "new", "reading", "", "", emptyList(), existing, kinds),
        )
        assertEquals(
            TrackCreateValidation.Invalid(SpatialAssistantMemoryErrorKind.DuplicateSpaceSlug),
            SpatialAssistantMemoryModel.validateTrackCreate("Dup", "spatial-os", "reading", "", "", emptyList(), existing, kinds),
        )

        // SPACE.md safe assembly preserves managed blocks and rejects injected managed markers
        val originalMd = "# Space\n\nHuman note\n\n<!-- persona:managed:state:begin -->\nSystem state\n<!-- persona:managed:state:end -->\n"
        val fields = SpaceMdText.editable(SpaceMdText.split(originalMd))
        assertEquals(listOf(0), fields.editable)
        val assembled = SpatialAssistantMemoryModel.assembleSafeSpaceMd(originalMd, mapOf(0 to "# Space\n\nUpdated human note"))
        assertNotNull(assembled)
        assertTrue(assembled!!.contains("Updated human note"))
        assertTrue(assembled.contains("<!-- persona:managed:state:begin -->\nSystem state\n<!-- persona:managed:state:end -->"))
        assertTrue(SpaceMdText.sameManagedBlocks(originalMd, assembled))

        // Injecting a fake managed block marker inside a human field is refused locally before wire write.
        val injected = SpatialAssistantMemoryModel.assembleSafeSpaceMd(
            originalMd,
            mapOf(0 to "<!-- persona:managed:spoof:begin -->\nhijack\n<!-- persona:managed:spoof:end -->"),
        )
        assertNull(injected)
    }

    @Test
    fun model_errorClassificationAndSecretRedaction() {
        assertEquals(
            SpatialAssistantMemoryErrorKind.SpaceMdConflict,
            SpatialAssistantMemoryModel.classifySpaceMdFailure(HubFailure(HubError.Server, "stale", status = 409, retryable = false)).first,
        )
        assertEquals(
            SpatialAssistantMemoryErrorKind.ManagedBlockChanged,
            SpatialAssistantMemoryModel.classifySpaceMdFailure(HubFailure(HubError.Server, "managed", status = 400, retryable = false)).first,
        )
        assertEquals(
            SpatialAssistantMemoryErrorKind.Failed,
            SpatialAssistantMemoryModel.classifySpaceMdFailure(
                HubFailure(HubError.Server, "missing digest", status = 400, code = "space_md_invalid", retryable = false),
            ).first,
        )
        // P2-4: Revision-less memory cards are strictly read-only; legacy card-less files remain editable.
        assertFalse(
            SpatialAssistantMemoryModel.isMemoryFileEditable(
                MemoryFile(
                    name = "nonascii.md",
                    content = "",
                    card = MemoryCard(title = "Read-only", body = "Stripped body", revision = null),
                ),
            ),
        )
        assertTrue(
            SpatialAssistantMemoryModel.isMemoryFileEditable(
                MemoryFile(
                    name = "editable.md",
                    content = "",
                    card = MemoryCard(title = "Editable", body = "Body", revision = "rev-1"),
                ),
            ),
        )
        assertTrue(SpatialAssistantMemoryModel.isMemoryFileEditable(MemoryFile(name = "legacy.md", content = "raw")))
        // P3-13: Entity IDs accept long server IDs without 120-char filename cap.
        val longId = "dream-" + "a".repeat(160)
        assertEquals(longId, SpatialAssistantMemoryModel.normalizeEntityId(longId))
        assertNull(SpatialAssistantMemoryModel.normalizeEntityId("../escape"))
        assertEquals(
            SpatialAssistantMemoryErrorKind.SpaceMdMissing,
            SpatialAssistantMemoryModel.classifySpaceMdFailure(HubFailure(HubError.Server, "missing", status = 404, retryable = false)).first,
        )
        assertEquals(
            SpatialAssistantMemoryErrorKind.SpaceMdOffline,
            SpatialAssistantMemoryModel.classifySpaceMdFailure(HubFailure(HubError.Server, "offline", status = 503, retryable = true)).first,
        )
        val (_, detail) = SpatialAssistantMemoryModel.classifyGeneralFailure(
            HubFailure(HubError.Server, "Denied Bearer secret-abc-123 token=xyz", status = 403, retryable = false),
        )
        assertNotNull(detail)
        assertFalse(detail!!.contains("secret-abc-123"))
        assertFalse(detail.contains("xyz"))
        assertTrue(detail.contains("[redacted]"))
    }

    // ---- Live Coordinator Tests ----

    private class FakeMemoryManagement : AssistantManagement {
        val routedCalls = mutableListOf<Pair<String?, String>>()
        var notesState = AssistantNotes(notes = "Initial notes", effective = "Initial notes", machineId = "m1")
        var memoryFiles = mutableListOf(
            MemoryFile(
                name = "prefs.md",
                content = "# Prefs\n\nBody",
                updatedAt = "2026-12-20T10:00:00Z",
                card = MemoryCard(title = "Prefs", body = "Body", category = "general", revision = "rev-1", editMetadata = true),
            ),
        )
        var memoryCardsUnsupported = false
        var dreamsStatus: MemoryDreamStatus? = MemoryDreamStatus(
            current = MemoryDreamCurrent(state = MemoryDreamPhase.Waiting),
            last = MemoryDreamRun(
                id = MemoryDreamOperationID("dream-1"),
                kind = MemoryDreamKind.Preferences,
                state = MemoryDreamState.Changed,
                startedAt = "2026-12-20T03:00:00Z",
                change = MemoryDreamChange(summary = "Updated prefs", undo = MemoryDreamUndo.Available),
            ),
            history = listOf(
                MemoryDreamRun(
                    id = MemoryDreamOperationID("dream-1"),
                    kind = MemoryDreamKind.Preferences,
                    state = MemoryDreamState.Changed,
                    startedAt = "2026-12-20T03:00:00Z",
                    change = MemoryDreamChange(summary = "Updated prefs", undo = MemoryDreamUndo.Available),
                ),
            ),
        )
        var undoDreamResultConflict = false
        var placesList = mutableListOf(
            SavedPlace(id = "p1", name = "Home", address = "1 Way", latitude = 37.3, longitude = -122.0, radiusMeters = 150),
        )
        var tracksUnsupported = false
        var tracksList = mutableListOf(
            Track(
                slug = "spatial-os",
                kind = "space",
                title = "Spatial OS",
                description = "Headset work",
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 1)),
                revision = 2,
            ),
            Track(
                slug = "builtin-core",
                kind = "space",
                title = "Core Builtin",
                config = TrackKindConfig(sidebar = TrackSidebar(group = Tracks.SPACES_GROUP, order = 2)),
                builtin = true,
                revision = 1,
            ),
        )
        var kindsList = listOf(TrackKind(slug = "space", title = "Domain Space"))
        var spaceMdMap = mutableMapOf(
            "spatial-os" to SpaceMd(
                content = "# Spatial OS\n\nNotes\n\n<!-- persona:managed:state:begin -->\nOK\n<!-- persona:managed:state:end -->\n",
                digest = "digest-1",
                state = "OK",
            ),
            "builtin-core" to SpaceMd(
                content = "# Core Builtin\n\nSystem space.\n",
                digest = "digest-builtin-1",
                state = "",
            ),
        )
        var nextError: Throwable? = null
        var notesGate: CompletableDeferred<Unit>? = null
        var tracksGate: CompletableDeferred<Unit>? = null
        var failNextNotesRead: Throwable? = null
        var failNextTracksRead: Throwable? = null
        var failSpaceMdSlugs = mutableSetOf<String>()

        override fun forManager(manager: String?): AssistantManagement = Scoped(manager)

        private inner class Scoped(private val manager: String?) : AssistantManagement {
            override fun forManager(manager: String?): AssistantManagement = Scoped(manager)
            override suspend fun warm() = Unit
            override suspend fun config(): AssistantConfig = AssistantConfig()
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): SessionKey = SessionKey("m1", "s1")
            override suspend fun freshTask(id: String): ScheduledTask = throw UnsupportedOperationException()
            override suspend fun runs(): List<Run> = emptyList()

            override suspend fun notes(): AssistantNotes {
                routedCalls += manager to "notes"
                failNextNotesRead?.let { failNextNotesRead = null; throw it }
                return notesState
            }

            override suspend fun setNotes(text: String) {
                routedCalls += manager to "setNotes"
                notesGate?.await()
                nextError?.let { nextError = null; throw it }
                notesState = notesState.copy(notes = text, effective = text)
            }

            override suspend fun memoryCards(): List<MemoryFile> {
                routedCalls += manager to "memoryCards"
                if (memoryCardsUnsupported) {
                    throw HubFailure(HubError.Server, "Not Found", status = 404, retryable = false)
                }
                return memoryFiles.toList()
            }

            override suspend fun memory(): List<MemoryFile> {
                routedCalls += manager to "memory"
                return memoryFiles.toList()
            }

            override suspend fun saveMemory(name: String, content: String) {
                routedCalls += manager to "saveMemory:$name"
                nextError?.let { nextError = null; throw it }
                val updated = MemoryFile(name = name, content = content, updatedAt = "2026-12-20T12:00:00Z")
                val idx = memoryFiles.indexOfFirst { it.name == name }
                if (idx >= 0) memoryFiles[idx] = updated else memoryFiles.add(0, updated)
            }

            override suspend fun editMemory(name: String, edit: MemoryEdit): MemoryFile {
                routedCalls += manager to "editMemory:$name:${edit.revision}"
                nextError?.let { nextError = null; throw it }
                val idx = memoryFiles.indexOfFirst { it.name == name }
                val updated = MemoryFile(
                    name = name,
                    content = "# ${edit.title}\n\n${edit.body}",
                    card = MemoryCard(
                        title = edit.title ?: name,
                        body = edit.body.orEmpty(),
                        category = edit.category,
                        revision = "rev-2",
                        editMetadata = true,
                    ),
                )
                if (idx >= 0) memoryFiles[idx] = updated
                return updated
            }

            override suspend fun deleteMemory(name: String) {
                routedCalls += manager to "deleteMemory:$name"
                nextError?.let { nextError = null; throw it }
                memoryFiles.removeAll { it.name == name }
            }

            override suspend fun memoryDreams(): MemoryDreamStatus? {
                routedCalls += manager to "memoryDreams"
                return dreamsStatus
            }

            override suspend fun undoMemoryDream(id: String): MemoryDreamStatus {
                routedCalls += manager to "undoMemoryDream:$id"
                nextError?.let { nextError = null; throw it }
                val targetUndo = if (undoDreamResultConflict) MemoryDreamUndo.Conflict else MemoryDreamUndo.Undone
                val cur = dreamsStatus ?: MemoryDreamStatus()
                val next = cur.copy(
                    last = cur.last?.let { if (it.id.raw == id) it.copy(change = it.change?.copy(undo = targetUndo)) else it },
                    history = cur.history.map { if (it.id.raw == id) it.copy(change = it.change?.copy(undo = targetUndo)) else it },
                )
                dreamsStatus = next
                return next
            }

            override suspend fun places(): List<SavedPlace> {
                routedCalls += manager to "places"
                return placesList.toList()
            }

            override suspend fun savePlace(place: SavedPlace): SavedPlace {
                routedCalls += manager to "savePlace:${place.name}"
                nextError?.let { nextError = null; throw it }
                val saved = place.copy(id = place.id.ifBlank { "p-new" })
                val idx = placesList.indexOfFirst { it.id == saved.id }
                if (idx >= 0) placesList[idx] = saved else placesList.add(saved)
                return saved
            }

            override suspend fun deletePlace(id: String) {
                routedCalls += manager to "deletePlace:$id"
                nextError?.let { nextError = null; throw it }
                placesList.removeAll { it.id == id }
            }

            override suspend fun tracks(): List<Track> {
                routedCalls += manager to "tracks"
                tracksGate?.await()
                failNextTracksRead?.let { failNextTracksRead = null; throw it }
                if (tracksUnsupported) throw TracksUnsupported()
                return tracksList.toList()
            }

            override suspend fun trackKinds(): List<TrackKind> {
                routedCalls += manager to "trackKinds"
                if (tracksUnsupported) throw TracksUnsupported()
                return kindsList
            }

            override suspend fun createTrack(track: TrackCreate): Track {
                routedCalls += manager to "createTrack:${track.slug}"
                nextError?.let { nextError = null; throw it }
                val created = Track(
                    slug = track.slug,
                    kind = track.kind,
                    title = track.title,
                    description = track.description,
                    defaultCategories = track.defaultCategories,
                    revision = 1,
                )
                tracksList.add(created)
                spaceMdMap[created.slug] = SpaceMd(content = "# ${created.title}\n", digest = "digest-new", state = "")
                return created
            }

            override suspend fun changeTrack(slug: String, change: TrackChange): Track {
                routedCalls += manager to "changeTrack:$slug"
                nextError?.let { nextError = null; throw it }
                val idx = tracksList.indexOfFirst { it.slug == slug }
                val existing = tracksList[idx]
                val updated = existing.copy(
                    title = change.title ?: existing.title,
                    description = change.description ?: existing.description,
                    defaultCategories = change.defaultCategories ?: existing.defaultCategories,
                    archived = change.archived ?: existing.archived,
                    revision = existing.revision + 1,
                )
                tracksList[idx] = updated
                return updated
            }

            override suspend fun spaceMd(slug: String): SpaceMd {
                routedCalls += manager to "spaceMd:$slug"
                nextError?.let { nextError = null; throw it }
                if (slug in failSpaceMdSlugs) {
                    throw HubFailure(HubError.Server, "Offline", status = 503, retryable = true)
                }
                return spaceMdMap[slug] ?: throw HubFailure(HubError.Server, "Not Found", status = 404, retryable = false)
            }

            override suspend fun writeSpaceMd(slug: String, content: String, baseDigest: String): SpaceMd {
                routedCalls += manager to "writeSpaceMd:$slug:$baseDigest"
                nextError?.let { nextError = null; throw it }
                val cur = spaceMdMap[slug]
                if (cur != null && cur.digest != baseDigest) {
                    throw HubFailure(HubError.Server, "Conflict", status = 409, retryable = false)
                }
                val updated = SpaceMd(content = content, digest = "digest-2", state = cur?.state.orEmpty())
                spaceMdMap[slug] = updated
                return updated
            }
        }

        // Delegate top-level calls to default manager scope.
        private val defaultScoped = Scoped(null)
        override suspend fun warm() = defaultScoped.warm()
        override suspend fun config(): AssistantConfig = defaultScoped.config()
        override suspend fun endConversation(session: SessionKey) = defaultScoped.endConversation(session)
        override suspend fun tasks(): List<ScheduledTask> = defaultScoped.tasks()
        override suspend fun saveTask(task: ScheduledTask): ScheduledTask = defaultScoped.saveTask(task)
        override suspend fun deleteTask(id: String) = defaultScoped.deleteTask(id)
        override suspend fun runTask(id: String): SessionKey = defaultScoped.runTask(id)
        override suspend fun freshTask(id: String): ScheduledTask = defaultScoped.freshTask(id)
        override suspend fun runs(): List<Run> = defaultScoped.runs()
        override suspend fun notes(): AssistantNotes = defaultScoped.notes()
        override suspend fun setNotes(text: String) = defaultScoped.setNotes(text)
        override suspend fun memory(): List<MemoryFile> = defaultScoped.memory()
        override suspend fun saveMemory(name: String, content: String) = defaultScoped.saveMemory(name, content)
        override suspend fun deleteMemory(name: String) = defaultScoped.deleteMemory(name)
    }

    @Test
    fun liveCoordinator_enforcesManagerRoutingForNotesMemoryPlacesVsDefaultManagerForSpaces() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val financeSession = Session(
            machineId = "m1",
            sessionId = "s-fin",
            title = "Finance Assistant",
            assistant = true,
            manager = "finance",
            status = "idle",
            state = "idle",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                sessions = listOf(financeSession),
                selectedAssistantSessionKey = financeSession.key,
            ),
        )
        val fakeApi = FakeMemoryManagement()
        val coordinator = SpatialAssistantMemoryCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 5L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        coordinator.refresh(expectedHubGen = 5L)
        advanceUntilIdle()

        assertTrue(state.value.assistantMemory.loaded)
        assertEquals("finance", state.value.assistantMemory.loadedManager)
        assertTrue(state.value.assistantMemory.isSecondaryManager)
        assertEquals("Initial notes", state.value.assistantMemory.notes.effective)
        assertEquals(1, state.value.assistantMemory.memoryFiles.size)
        assertEquals(1, state.value.assistantMemory.places.size)
        assertEquals(2, state.value.assistantMemory.tracks.size)
        assertEquals("spatial-os", state.value.assistantMemory.selectedTrackSlug)
        assertEquals("digest-1", state.value.assistantMemory.selectedSpaceMd?.digest)

        // Verify strict manager routing contract:
        // Notes, Memory, Dreams, Places -> forManager("finance")
        // Tracks, TrackKinds, SPACE.md -> forManager(null) (default manager)
        assertTrue(fakeApi.routedCalls.contains("finance" to "notes"))
        assertTrue(fakeApi.routedCalls.contains("finance" to "memoryCards"))
        assertTrue(fakeApi.routedCalls.contains("finance" to "memoryDreams"))
        assertTrue(fakeApi.routedCalls.contains("finance" to "places"))
        assertTrue(fakeApi.routedCalls.contains(null to "tracks"))
        assertTrue(fakeApi.routedCalls.contains(null to "trackKinds"))
        assertTrue(fakeApi.routedCalls.contains(null to "spaceMd:spatial-os"))

        // Mutate across both scopes and verify routing persists on writes
        fakeApi.routedCalls.clear()
        coordinator.saveNotes("Quarterly close checklist", expectedHubGen = 5L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.NotesSaved, state.value.assistantMemory.feedbackKind)
        assertEquals("Quarterly close checklist", state.value.assistantMemory.notes.effective)
        assertTrue(fakeApi.routedCalls.all { it.first == "finance" })

        fakeApi.routedCalls.clear()
        coordinator.createTrack(
            title = "Travel",
            rawSlug = "",
            kind = "space",
            description = "Trips",
            defaultCategories = listOf("finance"),
            expectedHubGen = 5L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.SpaceCreated, state.value.assistantMemory.feedbackKind)
        assertEquals("travel", state.value.assistantMemory.selectedTrackSlug)
        assertTrue(fakeApi.routedCalls.all { it.first == null })

        // Builtin space archive is refused cleanly
        coordinator.toggleArchiveTrack("builtin-core", 1L, archived = true, expectedHubGen = 5L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.Forbidden, state.value.assistantMemory.feedbackErrorKind)

        // Wave 41 Opus R3 P3-2 + Wave 42 P1-3: Switching manager when notes/tracks refresh fails clears stale previous-manager data.
        val opsSession = financeSession.copy(sessionId = "s-ops", manager = "ops")
        state.value = state.value.copy(sessions = listOf(opsSession), selectedAssistantSessionKey = opsSession.key)
        fakeApi.failNextNotesRead = HubFailure(HubError.Server, "Backend error", status = 502, retryable = true)
        fakeApi.failNextTracksRead = HubFailure(HubError.Server, "Backend error", status = 502, retryable = true)
        coordinator.refresh(expectedHubGen = 5L)
        advanceUntilIdle()
        assertEquals("ops", state.value.assistantMemory.loadedManager)
        assertEquals("", state.value.assistantMemory.notes.effective)
        assertTrue(state.value.assistantMemory.tracks.isEmpty())
        assertNull(state.value.assistantMemory.selectedTrackSlug)
        assertNull(state.value.assistantMemory.selectedSpaceMd)
    }

    @Test
    fun liveCoordinator_handlesSpaceMdConflictManagedBlockDreamConflictFallbackAndDeferredRefresh() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState())
        val fakeApi = FakeMemoryManagement().apply { memoryCardsUnsupported = true }
        val coordinator = SpatialAssistantMemoryCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            ioDispatcher = dispatcher,
        ).apply { assistantManagementOverride = fakeApi }

        // memoryCards 404 falls back cleanly to memory()
        coordinator.refresh(expectedHubGen = 1L)
        advanceUntilIdle()
        assertTrue(fakeApi.routedCalls.any { it.second == "memory" })
        assertEquals(1, state.value.assistantMemory.memoryFiles.size)

        // SPACE.md 409 stale digest sets spaceMdConflictNotice without overwriting draft; reload clears it.
        val originalMd = state.value.assistantMemory.selectedSpaceMd!!.content
        coordinator.saveSpaceMd(
            slug = "spatial-os",
            baseDigest = "stale-digest",
            originalContent = originalMd,
            humanEdits = mapOf(0 to "# Spatial OS\n\nEdited"),
            expectedHubGen = 1L,
        )
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.spaceMdConflictNotice)
        assertEquals(SpaceMdError.Stale, state.value.assistantMemory.spaceMdError)
        assertEquals(SpatialAssistantMemoryErrorKind.SpaceMdConflict, state.value.assistantMemory.feedbackErrorKind)

        coordinator.reloadSpaceMd("spatial-os", expectedHubGen = 1L)
        advanceUntilIdle()
        assertFalse(state.value.assistantMemory.spaceMdConflictNotice)
        assertEquals("digest-1", state.value.assistantMemory.selectedSpaceMd?.digest)

        // SPACE.md valid write succeeds and advances digest
        coordinator.saveSpaceMd(
            slug = "spatial-os",
            baseDigest = "digest-1",
            originalContent = originalMd,
            humanEdits = mapOf(0 to "# Spatial OS\n\nFresh note"),
            expectedHubGen = 1L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.SpaceMdSaved, state.value.assistantMemory.feedbackKind)
        assertEquals("digest-2", state.value.assistantMemory.selectedSpaceMd?.digest)

        // Dream undo returning Conflict status (converted from 409 by HttpAssistantManagement) reports RevisionConflict
        fakeApi.undoDreamResultConflict = true
        coordinator.undoMemoryDream("dream-1", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.RevisionConflict, state.value.assistantMemory.feedbackErrorKind)
        assertEquals(MemoryDreamUndo.Conflict, state.value.assistantMemory.memoryDreams?.last?.change?.undo)

        // Deferred refresh during active mutation executes after mutation completes, and recovery refresh failure preserves original error banner
        val gate = CompletableDeferred<Unit>()
        fakeApi.notesGate = gate
        coordinator.saveNotes("Deferred write", expectedHubGen = 1L)
        assertTrue(state.value.assistantMemory.busy)
        val callsBeforeDeferred = fakeApi.routedCalls.size
        coordinator.refresh(expectedHubGen = 1L) // Queued, not dropped!
        assertEquals(callsBeforeDeferred, fakeApi.routedCalls.size)
        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(state.value.assistantMemory.busy)
        assertTrue(fakeApi.routedCalls.drop(callsBeforeDeferred).any { it.second == "places" })

        // Recovery refresh failure does NOT clobber original mutation failure feedback
        fakeApi.nextError = HubFailure(HubError.Server, "Forbidden write", status = 409, retryable = false)
        fakeApi.failNextNotesRead = HubFailure(HubError.Server, "Network down", status = 502, retryable = true)
        coordinator.saveMemoryFile("test.md", "content", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.RevisionConflict, state.value.assistantMemory.feedbackErrorKind)

        // P2-3: Create vs Update emit distinct notices for Memory and Places so UI clears only the originating form.
        coordinator.saveMemoryFile("brand-new.md", "new body", isUpdate = false, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.MemoryCreated, state.value.assistantMemory.feedbackKind)
        coordinator.saveMemoryFile("brand-new.md", "edited body", isUpdate = true, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.MemoryUpdated, state.value.assistantMemory.feedbackKind)
        coordinator.savePlace("", "Cafe", "1 Bean Rd", "37.3", "-122.0", 150, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.PlaceCreated, state.value.assistantMemory.feedbackKind)
        coordinator.savePlace("p1", "Home HQ", "1 Way", "37.3", "-122.0", 200, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.PlaceUpdated, state.value.assistantMemory.feedbackKind)

        // P2-B: Create form blocks overwriting existing memory files and hard-blocks reserved MEMORY.md index.
        val callsBeforeDuplicate = fakeApi.routedCalls.size
        coordinator.saveMemoryFile("brand-new.md", "overwrite attempt", isUpdate = false, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.DuplicateMemoryName, state.value.assistantMemory.feedbackErrorKind)
        assertEquals(callsBeforeDuplicate, fakeApi.routedCalls.size)

        coordinator.saveMemoryFile("MEMORY.md", "wipe index attempt", isUpdate = false, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.InvalidMemoryName, state.value.assistantMemory.feedbackErrorKind)
        assertEquals(callsBeforeDuplicate, fakeApi.routedCalls.size)

        // P2-4: Revision-less memory card cannot be overwritten via body-only saveMemoryFile.
        fakeApi.memoryCardsUnsupported = false
        fakeApi.memoryFiles.add(
            MemoryFile(
                name = "locked.md",
                content = "",
                card = MemoryCard(title = "Locked", body = "Frontmatter stripped", revision = null),
            ),
        )
        coordinator.refresh(expectedHubGen = 1L)
        advanceUntilIdle()
        coordinator.saveMemoryFile("locked.md", "Frontmatter stripped", isUpdate = true, expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.Forbidden, state.value.assistantMemory.feedbackErrorKind)

        // P1-1: Non-409 SPACE.md write failure (e.g. 413 payload too large) does NOT auto-overwrite selectedSpaceMd or digest.
        val before413Md = state.value.assistantMemory.selectedSpaceMd
        val before413ReloadNonce = state.value.assistantMemory.spaceMdReloadNonce
        fakeApi.nextError = HubFailure(HubError.Server, "Payload Too Large", status = 413, retryable = false)
        coordinator.saveSpaceMd(
            slug = "spatial-os",
            baseDigest = before413Md!!.digest,
            originalContent = before413Md.content,
            humanEdits = mapOf(0 to "oversized"),
            expectedHubGen = 1L,
        )
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryErrorKind.Failed, state.value.assistantMemory.feedbackErrorKind)
        assertEquals(before413Md, state.value.assistantMemory.selectedSpaceMd)
        assertEquals(before413ReloadNonce, state.value.assistantMemory.spaceMdReloadNonce)

        // P1-1 (conflict path): Queued refresh after 409 conflict preserves spaceMdConflictNotice and does NOT wipe editor.
        coordinator.saveSpaceMd(
            slug = "spatial-os",
            baseDigest = "stale-digest-2",
            originalContent = before413Md.content,
            humanEdits = mapOf(0 to "conflicting edit"),
            expectedHubGen = 1L,
        )
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.spaceMdConflictNotice)
        coordinator.refresh(expectedHubGen = 1L)
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.spaceMdConflictNotice)

        // P2-A: Re-selecting already selected track while loaded/conflicted is a no-op (never bumps reloadNonce or clears conflict).
        val reloadNonceBeforeSameSelect = state.value.assistantMemory.spaceMdReloadNonce
        val callsBeforeSameSelect = fakeApi.routedCalls.size
        coordinator.selectTrack("spatial-os", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals(reloadNonceBeforeSameSelect, state.value.assistantMemory.spaceMdReloadNonce)
        assertEquals(callsBeforeSameSelect, fakeApi.routedCalls.size)
        assertTrue(state.value.assistantMemory.spaceMdConflictNotice)

        // P2-1: Switching to a track whose SPACE.md fails to load clears previous track's doc and records spaceMdError.
        fakeApi.failSpaceMdSlugs.add("builtin-core")
        coordinator.selectTrack("builtin-core", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals("builtin-core", state.value.assistantMemory.selectedTrackSlug)
        assertNull(state.value.assistantMemory.selectedSpaceMd)
        assertEquals(SpaceMdError.Offline, state.value.assistantMemory.spaceMdError)
        fakeApi.failSpaceMdSlugs.clear()

        // P2-2: Concurrent refresh racing selectTrack cannot revert user's selectedTrackSlug or overwrite doc.
        coordinator.selectTrack("spatial-os", expectedHubGen = 1L)
        advanceUntilIdle()
        assertEquals("spatial-os", state.value.assistantMemory.selectedTrackSlug)
        val tracksGate = CompletableDeferred<Unit>()
        fakeApi.tracksGate = tracksGate
        coordinator.refresh(expectedHubGen = 1L)
        coordinator.selectTrack("builtin-core", expectedHubGen = 1L)
        tracksGate.complete(Unit)
        advanceUntilIdle()
        assertEquals("builtin-core", state.value.assistantMemory.selectedTrackSlug)
        assertEquals("digest-builtin-1", state.value.assistantMemory.selectedSpaceMd?.digest)
        fakeApi.tracksGate = null

        // Stale hubGen ignored
        coordinator.saveNotes("Stale gen ignored", expectedHubGen = 999L)
        advanceUntilIdle()
        assertEquals("Deferred write", state.value.assistantMemory.notes.effective)

        // TracksUnsupported disables only Spaces without breaking Notes/Places
        fakeApi.tracksUnsupported = true
        coordinator.refresh(expectedHubGen = 1L)
        advanceUntilIdle()
        assertFalse(state.value.assistantMemory.tracksSupported)
        assertTrue(state.value.assistantMemory.notesSupported)
        assertTrue(state.value.assistantMemory.placesSupported)
    }

    @Test
    fun demoMode_supportsFullNotesMemoryDreamsPlacesAndSpaceMdLifecycle() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val seed = SpatialAssistantMemoryModel.buildDemoSeed(hubGeneration = 3L)
        val state = MutableStateFlow(SpatialUiState(assistantMemory = seed.state))
        val coordinator = SpatialAssistantMemoryCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 3L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            activeDemoHubLocked = { null },
            isDemoModeLocked = { true },
            ioDispatcher = dispatcher,
        )
        synchronized(lock) { coordinator.seedDemoSpaceMdLocked(seed.spaceMdBySlug) }

        coordinator.selectSection(SpatialKnowledgeSection.NotesAndMemory, expectedHubGen = 3L)
        assertEquals(SpatialKnowledgeSection.NotesAndMemory, state.value.assistantMemory.activeSection)

        coordinator.saveNotes("Updated demo note", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals("Updated demo note", state.value.assistantMemory.notes.effective)
        assertEquals(SpatialAssistantMemoryNoticeKind.NotesSaved, state.value.assistantMemory.feedbackKind)

        coordinator.saveMemoryFile("custom.md", "Demo content", expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.memoryFiles.any { it.name == "custom.md" })

        coordinator.editMemoryCard("ergonomics.md", "demo-rev-1", "Ergonomics v2", "ux", "Updated body", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals("Ergonomics v2", state.value.assistantMemory.memoryFiles.first { it.name == "ergonomics.md" }.card?.title)

        coordinator.deleteMemoryFile("custom.md", expectedHubGen = 3L)
        advanceUntilIdle()
        assertFalse(state.value.assistantMemory.memoryFiles.any { it.name == "custom.md" })

        coordinator.undoMemoryDream("demo-dream-1", expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(MemoryDreamUndo.Undone, state.value.assistantMemory.memoryDreams?.last?.change?.undo)

        coordinator.savePlace("", "Coffee Shop", "12 Roast Ave", "37.4", "-122.1", 250, expectedHubGen = 3L)
        advanceUntilIdle()
        val addedPlace = state.value.assistantMemory.places.firstOrNull { it.name == "Coffee Shop" }
        assertNotNull(addedPlace)
        coordinator.deletePlace(addedPlace!!.id, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.places.none { it.id == addedPlace.id })

        coordinator.createTrack(
            title = "Robotics",
            rawSlug = "",
            kind = "space",
            description = "Hardware sims",
            defaultCategories = listOf("health"),
            expectedHubGen = 3L,
        )
        advanceUntilIdle()
        assertEquals("robotics", state.value.assistantMemory.selectedTrackSlug)

        coordinator.toggleArchiveTrack("robotics", 1L, archived = true, expectedHubGen = 3L)
        advanceUntilIdle()
        assertTrue(state.value.assistantMemory.tracks.first { it.slug == "robotics" }.archived)

        coordinator.selectTrack("spatial-os", expectedHubGen = 3L)
        val md = state.value.assistantMemory.selectedSpaceMd!!
        coordinator.saveSpaceMd("spatial-os", md.digest, md.content, mapOf(0 to "# Spatial OS\n\nUpdated"), expectedHubGen = 3L)
        advanceUntilIdle()
        assertEquals(SpatialAssistantMemoryNoticeKind.SpaceMdSaved, state.value.assistantMemory.feedbackKind)
        assertTrue(state.value.assistantMemory.selectedSpaceMd!!.content.contains("<!-- persona:managed:state:begin -->"))
    }

    @Test
    fun localeStrings_wave41KeysMatchAcrossEnZhJaWithoutRawHubJargon() {
        val resDir = locateResDir()
        val locales = listOf("values", "values-zh", "values-ja")
        val maps = locales.associateWith { folder ->
            parseStringsXml(File(resDir, "$folder/strings.xml"))
                .filterKeys { it.startsWith("spacepro_memory_") }
        }
        val enKeys = maps.getValue("values").keys
        assertTrue("Expected Wave 41 string keys in values/strings.xml", enKeys.size >= 95)
        val placeholderRegex = Regex("""%\d+\$(?:\.\d+)?[sdf]""")
        for (locale in locales) {
            val map = maps.getValue(locale)
            assertEquals("Key mismatch in $locale", enKeys, map.keys)
            for ((k, v) in map) {
                assertTrue("Blank string $k in $locale", v.isNotBlank())
                assertFalse("Banned raw 'Hub' jargon in $locale/$k: $v", Regex("""\bHub\b""").containsMatchIn(v))
                assertFalse("Banned raw 'ハブ' jargon in $locale/$k: $v", v.contains("ハブ"))
            }
            for (k in enKeys) {
                val enPh = placeholderRegex.findAll(maps.getValue("values").getValue(k)).map { it.value }.toList()
                val locPh = placeholderRegex.findAll(map.getValue(k)).map { it.value }.toList()
                assertEquals("Placeholder mismatch for $k in $locale", enPh, locPh)
            }
        }
    }

    private fun locateResDir(): File {
        val candidates = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        )
        return candidates.first { it.isDirectory }
    }

    private fun parseStringsXml(file: File): Map<String, String> {
        val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = doc.getElementsByTagName("string")
        val out = LinkedHashMap<String, String>(nodes.length)
        for (i in 0 until nodes.length) {
            val el = nodes.item(i) as Element
            out[el.getAttribute("name")] = el.textContent
        }
        return out
    }
}
