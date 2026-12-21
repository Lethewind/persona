package persona.spacepro

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.KnowledgeHit
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.KnowledgeList
import persona.core.contracts.api.KnowledgeMatch
import persona.core.contracts.api.KnowledgeMilestone
import persona.core.contracts.api.KnowledgeMilestoneEdit
import persona.core.contracts.api.KnowledgeMilestoneState
import persona.core.contracts.api.KnowledgeProjectTree
import persona.core.contracts.api.KnowledgeProjectTreeUndo
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.KnowledgeUpdate
import persona.core.contracts.api.KnowledgeUpdateResponse
import persona.core.contracts.api.ProjectLesson
import persona.core.contracts.api.ProjectLessonKind
import persona.core.contracts.api.ProjectLessonMutationResult
import persona.core.contracts.api.ProjectLessonsList
import persona.core.demo.DemoHub
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialKnowledgeCoordinator
import persona.spacepro.state.SpatialKnowledgeEditDraft
import persona.spacepro.state.SpatialKnowledgeNoticeKind
import persona.spacepro.state.SpatialKnowledgeWriteModel
import persona.spacepro.state.SpatialUiState

class SpaceProWave32WritableKnowledgeTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeKnowledgeRepository(
        var onList: suspend (KnowledgeKind, String?) -> KnowledgeList = { kind, _ ->
            KnowledgeList(
                items = SpatialKnowledgeWriteModel.demoEntries(kind),
                tags = SpatialKnowledgeWriteModel.demoTags(SpatialKnowledgeWriteModel.demoEntries(kind)),
            )
        },
        var onEntryWithQuery: suspend (KnowledgeKind, String, String?) -> KnowledgeDetailResponse = { kind, id, query ->
            SpatialKnowledgeWriteModel.demoDetail(kind, id, query)
        },
        var onSearch: suspend (String) -> List<KnowledgeHit> = { q -> SpatialKnowledgeWriteModel.demoSearch(q) },
        var onUpdateEntry: suspend (KnowledgeKind, String, KnowledgeUpdate) -> KnowledgeUpdateResponse = { _, id, _ ->
            KnowledgeUpdateResponse(id = id)
        },
        var onProjectLessons: suspend (String) -> ProjectLessonsList = { id -> SpatialKnowledgeWriteModel.demoLessons(id) },
        var onEditLesson: suspend (String, String, String) -> ProjectLessonMutationResult = { id, lessonId, text ->
            val cur = SpatialKnowledgeWriteModel.demoLessons(id)
            ProjectLessonMutationResult.Updated(
                cur.copy(lessons = cur.lessons.map { if (it.id == lessonId) it.copy(text = text, edited = true) else it }),
            )
        },
        var onDeleteLesson: suspend (String, String) -> ProjectLessonMutationResult = { id, lessonId ->
            val cur = SpatialKnowledgeWriteModel.demoLessons(id)
            ProjectLessonMutationResult.Updated(cur.copy(lessons = cur.lessons.filterNot { it.id == lessonId }))
        },
        var onTopicsCurationGet: suspend () -> Boolean = { true },
        var onTopicsCurationSet: suspend (Boolean) -> Boolean = { it },
    ) : KnowledgeRepository {
        override val scope: HubScope = HubScope("hub-test", "gen-1")
        override suspend fun list(kind: KnowledgeKind, tag: String?): KnowledgeList = onList(kind, tag)
        override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = entry(kind, id).detail
        override suspend fun entry(kind: KnowledgeKind, id: String): KnowledgeDetailResponse = onEntryWithQuery(kind, id, null)
        override suspend fun entryWithQuery(kind: KnowledgeKind, id: String, query: String?): KnowledgeDetailResponse =
            onEntryWithQuery(kind, id, query)
        override suspend fun search(query: String): List<KnowledgeHit> = onSearch(query)
        override suspend fun updateEntry(kind: KnowledgeKind, id: String, update: KnowledgeUpdate): KnowledgeUpdateResponse =
            onUpdateEntry(kind, id, update)
        override suspend fun projectLessons(projectId: String): ProjectLessonsList = onProjectLessons(projectId)
        override suspend fun editProjectLesson(projectId: String, lessonId: String, text: String): ProjectLessonMutationResult =
            onEditLesson(projectId, lessonId, text)
        override suspend fun deleteProjectLesson(projectId: String, lessonId: String): ProjectLessonMutationResult =
            onDeleteLesson(projectId, lessonId)
        override suspend fun topicsCurationEnabled(): Boolean = onTopicsCurationGet()
        override suspend fun setTopicsCurationEnabled(enabled: Boolean): Boolean = onTopicsCurationSet(enabled)
    }

    @Test
    fun writeModelEnforcesPerKindAllowlistsMinimalDiffsLinkRulesTagNormalizationAndRedaction() {
        // All 8 Knowledge kinds covered with valid Demo entries and details.
        assertEquals(8, SpatialKnowledgeWriteModel.AllKinds.size)
        SpatialKnowledgeWriteModel.AllKinds.forEach { kind ->
            val entries = SpatialKnowledgeWriteModel.demoEntries(kind)
            assertTrue("Demo entries must be non-empty for $kind", entries.isNotEmpty())
            val detail = SpatialKnowledgeWriteModel.demoDetail(kind, entries.first().id, "spatial")
            assertEquals(kind.wire, detail.detail.kind)
            assertFalse(detail.matches.isNullOrEmpty())
        }

        // Per-kind link mutation matrix matches server/internal/kb/fields.go.
        assertTrue(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Projects, KnowledgeKind.People))
        assertTrue(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Projects, KnowledgeKind.Chats))
        assertFalse(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Projects, KnowledgeKind.Projects))
        assertTrue(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Chats, KnowledgeKind.People))
        assertTrue(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Chats, KnowledgeKind.Projects))
        assertFalse(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Chats, KnowledgeKind.Chats))
        assertTrue(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Docs, KnowledgeKind.Projects))
        assertFalse(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Docs, KnowledgeKind.People))
        assertFalse(SpatialKnowledgeWriteModel.canMutateLink(KnowledgeKind.Topics, KnowledgeKind.Projects))
        assertNull(SpatialKnowledgeWriteModel.buildRemoveLinkUpdate(KnowledgeKind.Topics, KnowledgeKind.Projects, "p1", false))

        val removeChat = SpatialKnowledgeWriteModel.buildRemoveLinkUpdate(KnowledgeKind.Projects, KnowledgeKind.Chats, "c1", lockLists = true)
        assertEquals(listOf("c1"), removeChat?.removeChats)
        assertEquals(true, removeChat?.lockLists)
        val restorePerson = SpatialKnowledgeWriteModel.buildRestoreLinkUpdate(KnowledgeKind.Projects, KnowledgeKind.People, "p1")
        assertEquals(listOf("p1"), restorePerson?.allowPeople)

        // Tag normalization strips #, trims, deduplicates case-insensitively while preserving first casing.
        assertEquals(
            listOf("spatial", "ANDROID", "pico"),
            SpatialKnowledgeWriteModel.parseTagInput(" #spatial, ANDROID , , #Spatial ， pico "),
        )

        // Minimal diff construction: unchanged draft returns null; explicit pinned="" clears; empty note is ignored!
        val detail = KnowledgeDetail(
            kind = "projects",
            id = "pico-space-pro",
            path = "projects/pico-space-pro/summary.md",
            meta = buildJsonObject {
                put("name", "PICO Space Pro")
                put("importance", "P1")
                put("status", "active")
                put("project_kind", "long")
                put("note", "Existing note")
                put("pinned", "Keep this fact")
                put("tags", JsonArray(listOf(JsonPrimitive("spatial"))))
                put("aliases", JsonArray(listOf(JsonPrimitive("spacepro"), JsonPrimitive("old-alias"))))
            },
        )
        val baseline = SpatialKnowledgeWriteModel.extractMeta(detail)
        val unchanged = SpatialKnowledgeWriteModel.draftFromMeta(baseline)
        assertNull(SpatialKnowledgeWriteModel.buildMetadataUpdate(KnowledgeKind.Projects, baseline, unchanged))

        val edited = unchanged.copy(
            importance = "P0",
            status = "paused",
            note = "", // server ignores empty note -> must NOT emit note=""
            pinned = "", // server supports explicit pinned="" clear -> MUST emit pinned=""
            tags = listOf("spatial", "wave32"),
            aliases = listOf("spacepro", "new-alias"),
        )
        val diff = SpatialKnowledgeWriteModel.buildMetadataUpdate(KnowledgeKind.Projects, baseline, edited)
        assertNotNull(diff)
        assertEquals("P0", diff!!.importance)
        assertEquals("paused", diff.status)
        assertNull(diff.note)
        assertEquals("", diff.pinned)
        assertEquals(listOf("spatial", "wave32"), diff.tags)
        assertEquals(listOf("new-alias"), diff.aliases)
        assertEquals(listOf("old-alias"), diff.removeAliases)

        // Non-project kinds never emit status/projectKind/aliases.
        val docDiff = SpatialKnowledgeWriteModel.buildMetadataUpdate(
            KnowledgeKind.Docs,
            baseline,
            edited,
        )
        assertNotNull(docDiff)
        assertNull(docDiff!!.status)
        assertNull(docDiff.projectKind)
        assertNull(docDiff.aliases)
        assertNull(docDiff.removeAliases)

        // Milestone target date validation (including calendar validity) & surrogate-safe truncation.
        assertTrue(SpatialKnowledgeWriteModel.isValidTargetDate(""))
        assertTrue(SpatialKnowledgeWriteModel.isValidTargetDate("2026-12-24"))
        assertTrue(SpatialKnowledgeWriteModel.isValidTargetDate("2024-02-29"))
        assertFalse(SpatialKnowledgeWriteModel.isValidTargetDate("2026-02-29"))
        assertFalse(SpatialKnowledgeWriteModel.isValidTargetDate("2026-02-31"))
        assertFalse(SpatialKnowledgeWriteModel.isValidTargetDate("2026-13-01"))
        assertFalse(SpatialKnowledgeWriteModel.isValidTargetDate("next Friday"))

        // 200-rune Unicode code-point lesson limit (surrogate pairs count as 1 rune each).
        assertEquals(200, SpatialKnowledgeWriteModel.lessonRuneCount("\uD83D\uDE80".repeat(200)))
        assertTrue(SpatialKnowledgeWriteModel.isValidLessonText("\uD83D\uDE80".repeat(200)))
        assertFalse(SpatialKnowledgeWriteModel.isValidLessonText("\uD83D\uDE80".repeat(201)))
        assertFalse(SpatialKnowledgeWriteModel.isValidLessonText("   "))

        val withEmoji = "a".repeat(319) + "\uD83D\uDE80" + "tail"
        val truncated = SpatialKnowledgeWriteModel.truncateSurrogateSafe(withEmoji, 320)
        assertFalse(Character.isHighSurrogate(truncated[truncated.length - 2]))
    }

    @Test
    fun liveCoordinatorExercisesTagsSearchMatchesWritesUndoLinksLessons409ConflictCurationAndFencing() {
        val lock = Any()
        val hubGen = AtomicLong(1L)
        val state = MutableStateFlow(SpatialUiState())
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

        val slowListStarted = CountDownLatch(1)
        val slowListRelease = CompletableDeferred<Unit>()
        val slowListCompleted = CountDownLatch(1)
        val listCalls = AtomicInteger(0)
        val recordedUpdates = mutableListOf<KnowledgeUpdate>()
        var lessonEditMode = "conflict"
        var curationValue = true
        val curationSetStarted = CountDownLatch(1)
        val curationSetRelease = CompletableDeferred<Unit>()
        var gateNextCurationSet = false

        val fakeRepo = FakeKnowledgeRepository(
            onList = { kind, tag ->
                val call = listCalls.incrementAndGet()
                if (call == 1) {
                    slowListStarted.countDown()
                    try {
                        slowListRelease.await()
                    } finally {
                        slowListCompleted.countDown()
                    }
                    KnowledgeList(
                        items = listOf(KnowledgeEntry(kind = kind.wire, id = "stale", name = "Stale")),
                        tags = listOf("stale"),
                    )
                } else {
                    val items = SpatialKnowledgeWriteModel.demoEntries(kind).let { all ->
                        if (tag.isNullOrBlank()) all else all.filter { it.tags.orEmpty().contains(tag) }
                    }
                    KnowledgeList(items = items, tags = listOf("spatial", "android", "pico"))
                }
            },
            onEntryWithQuery = { kind, id, query ->
                SpatialKnowledgeWriteModel.demoDetail(kind, id, query).copy(
                    matches = query?.let { listOf(KnowledgeMatch(path = "${kind.wire}/$id/summary.md", n = 5, line = "Hit: $it")) },
                )
            },
            onUpdateEntry = { _, id, update ->
                synchronized(recordedUpdates) { recordedUpdates += update }
                if (update.milestone != null) {
                    val prev = listOf(KnowledgeMilestone(id = "ms-1", title = "Worktree Manager", state = KnowledgeMilestoneState.Accepted))
                    val next = prev + KnowledgeMilestone(
                        id = "ms-new",
                        title = update.milestone!!.title,
                        target = update.milestone!!.target,
                        state = update.milestone!!.state,
                    )
                    KnowledgeUpdateResponse(
                        id = id,
                        undo = KnowledgeProjectTreeUndo(milestones = prev),
                        tree = KnowledgeProjectTree(milestones = next),
                    )
                } else {
                    KnowledgeUpdateResponse(id = id)
                }
            },
            onEditLesson = { _, lessonId, text ->
                if (lessonEditMode == "conflict") {
                    ProjectLessonMutationResult.ChangedElsewhere(
                        ProjectLessonsList(
                            enabled = true,
                            lessons = listOf(
                                ProjectLesson(
                                    id = "lesson-remote",
                                    kind = ProjectLessonKind.Improvement,
                                    text = "Updated on desktop",
                                    seen = 4,
                                    edited = true,
                                ),
                            ),
                        ),
                    )
                } else {
                    ProjectLessonMutationResult.Updated(
                        ProjectLessonsList(
                            enabled = true,
                            lessons = listOf(
                                ProjectLesson(
                                    id = lessonId,
                                    kind = ProjectLessonKind.RepeatedMistake,
                                    text = text,
                                    seen = 3,
                                    edited = true,
                                ),
                            ),
                        ),
                    )
                }
            },
            onDeleteLesson = { _, _ ->
                ProjectLessonMutationResult.Updated(ProjectLessonsList(enabled = true, lessons = emptyList()))
            },
            onTopicsCurationGet = { curationValue },
            onTopicsCurationSet = { next ->
                if (gateNextCurationSet) {
                    gateNextCurationSet = false
                    curationSetStarted.countDown()
                    curationSetRelease.await()
                }
                curationValue = next
                next
            },
        )

        val coordinator = SpatialKnowledgeCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeHubScopeLocked = { HubScope("hub-test", "gen-1") },
            activeTokenLocked = { "tok" },
            activeHubUrlLocked = { "https://hub.example.test" },
            isCurrentLiveConnection = { _, _ -> true },
            repositoryProvider = { fakeRepo },
        )

        try {
            // 1. listSeq fencing drops stale slow list response when tag filter supersedes it.
            coordinator.refreshKnowledge(KnowledgeKind.Projects, expectedHubGen = 1L)
            assertTrue(slowListStarted.await(2, TimeUnit.SECONDS))
            coordinator.selectKnowledgeTag("spatial", expectedHubGen = 1L)
            awaitCondition {
                val kb = state.value.knowledge
                !kb.loading && kb.selectedTag == "spatial" && kb.entries.singleOrNull()?.id == "pico-space-pro"
            }
            slowListRelease.complete(Unit)
            assertTrue(slowListCompleted.await(2, TimeUnit.SECONDS))
            // Dispatch a follow-up read that settles after the cancelled stale list to prove deterministically it never overwrote state.
            coordinator.refreshKnowledge(KnowledgeKind.Projects, tag = "spatial", expectedHubGen = 1L)
            awaitCondition { !state.value.knowledge.loading }
            assertEquals("pico-space-pro", state.value.knowledge.entries.single().id)

            // 2. Contextual search open populates matches AND loads project lessons.
            coordinator.openKnowledgeEntry(KnowledgeKind.Projects, "pico-space-pro", query = "Cloud Crystal", expectedHubGen = 1L)
            awaitCondition {
                val kb = state.value.knowledge
                !kb.detailLoading && kb.selectedDetail?.matches?.singleOrNull()?.line == "Hit: Cloud Crystal" && kb.lessonsLoaded && kb.lessons.size == 2
            }

            // 3. Metadata save sends minimal diff and bumps entrySaveEpoch.
            val beforeSaveEpoch = state.value.knowledge.entrySaveEpoch
            val baseline = SpatialKnowledgeWriteModel.extractMeta(state.value.knowledge.selectedDetail!!.detail)
            coordinator.saveEntryMetadata(
                KnowledgeKind.Projects,
                "pico-space-pro",
                SpatialKnowledgeWriteModel.draftFromMeta(baseline).copy(importance = "P1", pinned = ""),
                expectedHubGen = 1L,
            )
            awaitCondition { state.value.knowledge.entrySaveEpoch == beforeSaveEpoch + 1L }
            assertEquals(SpatialKnowledgeNoticeKind.EntrySaved, state.value.knowledge.feedback?.noticeKind)
            assertEquals("", recordedUpdates.last().pinned)
            assertEquals("P1", recordedUpdates.last().importance)

            // 4. Invalid milestone date is rejected immediately with InvalidTargetDate feedback (no wire write!).
            val updateCountBeforeBadDate = recordedUpdates.size
            coordinator.mutateProjectMilestone(
                "pico-space-pro",
                KnowledgeMilestoneEdit(title = "GA", target = "bad-date"),
                expectedHubGen = 1L,
            )
            assertEquals(SpatialKnowledgeNoticeKind.InvalidTargetDate, state.value.knowledge.feedback?.noticeKind)
            assertEquals(updateCountBeforeBadDate, recordedUpdates.size)

            // 5. Valid milestone add stores pendingTreeUndo, and undo sends full undo milestones!
            coordinator.mutateProjectMilestone(
                "pico-space-pro",
                KnowledgeMilestoneEdit(title = "Wave 32 GA", target = "2026-12-25", state = KnowledgeMilestoneState.Open),
                expectedHubGen = 1L,
            )
            awaitCondition { state.value.knowledge.pendingTreeUndo != null && !state.value.knowledge.savingEntry }
            assertEquals(SpatialKnowledgeNoticeKind.MilestoneSaved, state.value.knowledge.feedback?.noticeKind)

            coordinator.undoProjectTreeEdit("pico-space-pro", expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.pendingTreeUndo == null && !state.value.knowledge.savingEntry }
            assertEquals(SpatialKnowledgeNoticeKind.TreeUndone, state.value.knowledge.feedback?.noticeKind)
            assertEquals(1, recordedUpdates.last().milestones?.size)

            // 5b. Clearing a milestone target date sends explicit "" (NOT null) on the wire so server clears it.
            coordinator.mutateProjectMilestone(
                "pico-space-pro",
                KnowledgeMilestoneEdit(id = "ms-1", title = "Worktree Manager", target = "", state = KnowledgeMilestoneState.Accepted),
                expectedHubGen = 1L,
            )
            awaitCondition { !state.value.knowledge.savingEntry && recordedUpdates.last().milestone?.id == "ms-1" }
            assertEquals("", recordedUpdates.last().milestone?.target)
            assertEquals(SpatialKnowledgeNoticeKind.MilestoneSaved, state.value.knowledge.feedback?.noticeKind)

            // 6. Link remove (with lockLists=true) and restore send exact wire fields.
            coordinator.removeRelatedLink(KnowledgeKind.Projects, "pico-space-pro", KnowledgeKind.People, "alex-chen", lockLists = true, expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.mutatingLinkKeys.isEmpty() && state.value.knowledge.feedback?.noticeKind == SpatialKnowledgeNoticeKind.LinkRemoved }
            assertEquals(listOf("alex-chen"), recordedUpdates.last().removePeople)
            assertEquals(true, recordedUpdates.last().lockLists)

            coordinator.restoreRelatedLink(KnowledgeKind.Projects, "pico-space-pro", KnowledgeKind.People, "archived-reviewer", expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.mutatingLinkKeys.isEmpty() && state.value.knowledge.feedback?.noticeKind == SpatialKnowledgeNoticeKind.LinkRestored }
            assertEquals(listOf("archived-reviewer"), recordedUpdates.last().allowPeople)

            // 7a. Over-200-rune lesson edit is rejected before hitting the wire.
            coordinator.editProjectLesson("pico-space-pro", "lesson-1", "x".repeat(201), expectedHubGen = 1L)
            assertEquals(SpatialKnowledgeNoticeKind.LessonTooLong, state.value.knowledge.feedback?.noticeKind)
            assertTrue(state.value.knowledge.feedback!!.isError)
            assertTrue(state.value.knowledge.mutatingLessonIds.isEmpty())

            // 7b. Reloading lessons while a lesson mutation is in flight is suppressed so stale GET cannot clobber PUT.
            val lessonEditStarted = CountDownLatch(1)
            val lessonEditRelease = CompletableDeferred<Unit>()
            val lessonsReloadCalls = AtomicInteger(0)
            val origEdit = fakeRepo.onEditLesson
            val origLessons = fakeRepo.onProjectLessons
            fakeRepo.onProjectLessons = { id ->
                lessonsReloadCalls.incrementAndGet()
                origLessons(id)
            }
            fakeRepo.onEditLesson = { id, lid, text ->
                lessonEditStarted.countDown()
                lessonEditRelease.await()
                origEdit(id, lid, text)
            }
            val epochBeforeConflict = state.value.knowledge.lessonSaveEpoch
            coordinator.editProjectLesson("pico-space-pro", "lesson-1", "My unsaved revision", expectedHubGen = 1L)
            assertTrue(lessonEditStarted.await(2, TimeUnit.SECONDS))
            coordinator.loadProjectLessons("pico-space-pro", expectedHubGen = 1L)
            assertEquals(0, lessonsReloadCalls.get())
            fakeRepo.onEditLesson = origEdit
            fakeRepo.onProjectLessons = origLessons
            lessonEditRelease.complete(Unit)
            awaitCondition { state.value.knowledge.mutatingLessonIds.isEmpty() && state.value.knowledge.feedback?.noticeKind == SpatialKnowledgeNoticeKind.LessonConflict }
            assertEquals(epochBeforeConflict, state.value.knowledge.lessonSaveEpoch)
            assertTrue(state.value.knowledge.feedback!!.isError)
            assertEquals("lesson-remote", state.value.knowledge.lessons.single().id)
            assertEquals("projects/pico-space-pro", state.value.knowledge.lessonConflictDraft?.entryKey)
            assertEquals("lesson-1", state.value.knowledge.lessonConflictDraft?.lessonId)
            assertEquals("My unsaved revision", state.value.knowledge.lessonConflictDraft?.text)

            // Dismissing the conflict draft explicitly clears it.
            coordinator.dismissLessonConflictDraft(expectedHubGen = 1L)
            assertNull(state.value.knowledge.lessonConflictDraft)

            // Re-trigger conflict, then verify a succeeding edit clears lessonConflictDraft and bumps lessonSaveEpoch.
            coordinator.editProjectLesson("pico-space-pro", "lesson-1", "Second unsaved draft", expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.lessonConflictDraft?.text == "Second unsaved draft" }
            lessonEditMode = "ok"
            coordinator.editProjectLesson("pico-space-pro", "lesson-remote", "Merged revision", expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.lessonSaveEpoch == epochBeforeConflict + 1L }
            assertNull(state.value.knowledge.lessonConflictDraft)
            assertEquals("Merged revision", state.value.knowledge.lessons.single().text)

            coordinator.deleteProjectLesson("pico-space-pro", "lesson-remote", expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.lessons.isEmpty() && state.value.knowledge.feedback?.noticeKind == SpatialKnowledgeNoticeKind.LessonDeleted }

            // 8. Topics curation toggle must NOT get stuck disabled when selectKnowledgeKind(Topics) / refresh runs mid-toggle.
            coordinator.selectKnowledgeKind(KnowledgeKind.Topics, expectedHubGen = 1L)
            awaitCondition { state.value.knowledge.topicsCurationLoaded && state.value.knowledge.topicsCurationEnabled == true }
            gateNextCurationSet = true
            coordinator.setTopicsCurationEnabled(false, expectedHubGen = 1L)
            assertTrue(curationSetStarted.await(2, TimeUnit.SECONDS))
            assertTrue(state.value.knowledge.togglingTopicsCuration)
            // Triggering Topics selection and read refresh while PUT is in flight must never cancel or wedge the toggle.
            coordinator.selectKnowledgeKind(KnowledgeKind.Topics, expectedHubGen = 1L)
            coordinator.refreshTopicsCuration(expectedHubGen = 1L)
            curationSetRelease.complete(Unit)
            awaitCondition { !state.value.knowledge.togglingTopicsCuration && state.value.knowledge.topicsCurationEnabled == false }

            // 404 degrades gracefully to unsupported, and a subsequent transient failure must not flip supported back to true.
            fakeRepo.onTopicsCurationGet = { throw HubFailure(HubError.Protocol, status = 404) }
            coordinator.refreshTopicsCuration(expectedHubGen = 1L)
            awaitCondition { !state.value.knowledge.topicsCurationSupported }
            fakeRepo.onTopicsCurationSet = { throw RuntimeException("network blip") }
            coordinator.setTopicsCurationEnabled(true, expectedHubGen = 1L)
            awaitCondition { !state.value.knowledge.togglingTopicsCuration && state.value.knowledge.feedback?.isError == true }
            assertFalse(state.value.knowledge.topicsCurationSupported)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeExercisesStatefulMetadataMilestonesUndoLinksLessonsAndTopicsCuration() {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState())
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)

        val coordinator = SpatialKnowledgeCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeHubScopeLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentLiveConnection = { _, _ -> false },
        )

        try {
            coordinator.refreshKnowledge(KnowledgeKind.Projects)
            assertEquals(2, state.value.knowledge.entries.size)
            assertTrue(state.value.knowledge.availableTags.contains("spatial"))

            coordinator.openKnowledgeEntry(KnowledgeKind.Projects, "pico-space-pro")
            assertEquals(2, state.value.knowledge.lessons.size)
            assertEquals(2, state.value.knowledge.selectedDetail?.tree?.milestones?.size)

            // Edit metadata in Demo mode -> persists immediately!
            val baseline = SpatialKnowledgeWriteModel.extractMeta(state.value.knowledge.selectedDetail!!.detail)
            coordinator.saveEntryMetadata(
                KnowledgeKind.Projects,
                "pico-space-pro",
                SpatialKnowledgeWriteModel.draftFromMeta(baseline).copy(tags = baseline.tags + "wave32"),
            )
            assertTrue(
                SpatialKnowledgeWriteModel.extractMeta(state.value.knowledge.selectedDetail!!.detail).tags.contains("wave32"),
            )

            // Add milestone, clear its target date with explicit "", then Undo in Demo mode!
            coordinator.mutateProjectMilestone(
                "pico-space-pro",
                KnowledgeMilestoneEdit(title = "Demo Milestone", target = "2026-12-28", state = KnowledgeMilestoneState.Open),
            )
            assertEquals(3, state.value.knowledge.selectedDetail?.tree?.milestones?.size)
            val addedMilestone = state.value.knowledge.selectedDetail?.tree?.milestones?.last()!!
            assertEquals("2026-12-28", addedMilestone.target)
            coordinator.mutateProjectMilestone(
                "pico-space-pro",
                KnowledgeMilestoneEdit(id = addedMilestone.id, title = "Demo Milestone", target = "", state = KnowledgeMilestoneState.Open),
            )
            assertNull(
                state.value.knowledge.selectedDetail?.tree?.milestones?.first { it.id == addedMilestone.id }?.target,
            )
            assertNotNull(state.value.knowledge.pendingTreeUndo)
            coordinator.undoProjectTreeEdit("pico-space-pro")
            assertEquals(
                "2026-12-28",
                state.value.knowledge.selectedDetail?.tree?.milestones?.first { it.id == addedMilestone.id }?.target,
            )
            assertNull(state.value.knowledge.pendingTreeUndo)

            // Exclude + restore related link in Demo mode!
            coordinator.removeRelatedLink(KnowledgeKind.Projects, "pico-space-pro", KnowledgeKind.People, "alex-chen", lockLists = false)
            assertTrue(state.value.knowledge.selectedDetail?.detail?.removed.orEmpty().any { it.id == "alex-chen" })
            coordinator.restoreRelatedLink(KnowledgeKind.Projects, "pico-space-pro", KnowledgeKind.People, "alex-chen")
            assertTrue(state.value.knowledge.selectedDetail?.detail?.links.orEmpty().any { it.id == "alex-chen" })

            // Edit + delete project lesson in Demo mode!
            coordinator.editProjectLesson("pico-space-pro", "lesson-1", "Updated demo lesson")
            assertEquals("Updated demo lesson", state.value.knowledge.lessons.first { it.id == "lesson-1" }.text)
            coordinator.deleteProjectLesson("pico-space-pro", "lesson-2")
            assertEquals(1, state.value.knowledge.lessons.size)

            // Topics curation toggle in Demo mode!
            coordinator.selectKnowledgeKind(KnowledgeKind.Topics)
            assertEquals(true, state.value.knowledge.topicsCurationEnabled)
            coordinator.setTopicsCurationEnabled(false)
            assertEquals(false, state.value.knowledge.topicsCurationEnabled)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave32StringsMaintainStrictTrilingualParityAndServerBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val required = listOf(
            "spacepro_knowledge_kind_chats",
            "spacepro_knowledge_kind_meetings",
            "spacepro_knowledge_kind_events",
            "spacepro_knowledge_all_tags",
            "spacepro_knowledge_edit_cta",
            "spacepro_knowledge_save_cta",
            "spacepro_knowledge_pinned_label",
            "spacepro_knowledge_clear_pinned",
            "spacepro_knowledge_tree_title",
            "spacepro_knowledge_milestone_add_cta",
            "spacepro_knowledge_milestone_remove_confirm",
            "spacepro_knowledge_undo_cta",
            "spacepro_knowledge_lessons_toggle",
            "spacepro_knowledge_lessons_toggle_count",
            "spacepro_knowledge_lesson_save_cta",
            "spacepro_knowledge_lesson_delete_confirm",
            "spacepro_knowledge_lesson_draft_title",
            "spacepro_knowledge_lesson_draft_copy",
            "spacepro_knowledge_lesson_draft_discard",
            "spacepro_knowledge_topics_curation_title",
            "spacepro_knowledge_link_exclude_confirm",
            "spacepro_knowledge_link_lock_lists",
            "spacepro_knowledge_removed_links_title",
            "spacepro_knowledge_link_restore_cta",
            "spacepro_knowledge_notice_lesson_conflict",
            "spacepro_knowledge_err_target_date",
            "spacepro_knowledge_err_lesson_too_long",
        )
        for (name in required) {
            val token = "name=\"$name\""
            assertTrue("Missing $name in en", en.contains(token))
            assertTrue("Missing $name in zh", zh.contains(token))
            assertTrue("Missing $name in ja", ja.contains(token))
        }

        // Persona server branding parity across all 3 locales.
        assertTrue(en.contains("Project lessons are currently disabled on this Persona server."))
        assertTrue(zh.contains("此 Persona 服务器当前未开启项目经验功能。"))
        assertTrue(ja.contains("この Persona サーバーではプロジェクトの教訓が無効です。"))
        assertTrue(en.contains("Lessons changed elsewhere on the Persona server."))
        assertTrue(zh.contains("Persona 服务器上的项目经验已在别处更新。"))
        assertTrue(ja.contains("Persona サーバー上で教訓が別の場所から更新されました。"))
    }
}
