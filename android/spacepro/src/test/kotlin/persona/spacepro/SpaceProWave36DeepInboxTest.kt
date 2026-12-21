package persona.spacepro

import java.io.File
import java.time.Instant
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.InboxFolder
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.InboxFolders
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxCreatedTask
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.InboxPersonalTodoCreated
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.InboxSuggestionStale
import persona.core.contracts.api.RequestManager
import persona.core.demo.DemoHub
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.SpatialInboxCoordinator
import persona.spacepro.state.SpatialInboxItemDraftState
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxMuteOption
import persona.spacepro.state.SpatialInboxNoticeKind
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialParityCoordinator
import persona.spacepro.state.SpatialUiState

class SpaceProWave36DeepInboxTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private class FakeInboxTransport(
        var onFolders: suspend (String?) -> JsonObject = {
            buildJsonObject {
                put("enabled", true)
                put("folders", buildJsonArray {
                    add(buildJsonObject { put("path", "engineering/reviews"); put("count", 3); put("open", 2) })
                })
            }
        },
        var onMoveFolder: suspend (String, InboxFolderMove) -> JsonObject = { _, _ -> JsonObject(emptyMap()) },
        var onSuggestion: suspend (String, Long, String, String?, String) -> JsonObject = { _, _, _, _, _ -> JsonObject(emptyMap()) },
        var onBulk: suspend (List<InboxDoneTarget>, InboxBulkAction) -> JsonObject = { items, _ ->
            buildJsonObject {
                put("changed", buildJsonArray { items.forEach { add(buildJsonObject { put("id", it.id) }) } })
            }
        },
        var onMutes: suspend () -> JsonObject = { buildJsonObject { put("mutes", buildJsonArray {}) } },
        var onMute: suspend (String, String) -> JsonObject = { _, _ -> JsonObject(emptyMap()) },
        var onUnmute: suspend (String) -> Unit = {},
        var onHandOff: suspend (String, String, String) -> JsonObject = { _, _, _ -> JsonObject(emptyMap()) },
    ) : InboxAssistantTransport {
        override val scope: String = "test"
        override suspend fun inbox(): JsonObject = JsonObject(emptyMap())
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun assistant(): JsonObject = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun pins(): JsonObject = JsonObject(emptyMap())
        override suspend fun mutes(): JsonObject = JsonObject(emptyMap())
        override suspend fun media(ref: String): ByteArray = ByteArray(0)
        override suspend fun inboxFolders(sources: String?): JsonObject = onFolders(sources)
        override suspend fun moveInboxItemFolder(itemId: String, move: InboxFolderMove): JsonObject = onMoveFolder(itemId, move)
        override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String): JsonObject =
            onSuggestion(itemId, version, action, text, clientId)
        override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): JsonObject = onBulk(items, action)
        override suspend fun inboxMutes(): JsonObject = onMutes()
        override suspend fun muteInbox(itemId: String, tag: String): JsonObject = onMute(itemId, tag)
        override suspend fun unmuteInbox(id: String) = onUnmute(id)
        override suspend fun handOff(itemId: String, text: String, clientId: String): JsonObject = onHandOff(itemId, text, clientId)
    }

    private class FakeInboxActions(
        var onCollectNow: suspend () -> Unit = {},
        var onDraft: suspend (String, String) -> String = { _, _ -> "Draft reply" },
        var onCreateTask: suspend (InboxCreateTaskRequest, String?) -> InboxCreatedTask = { req, _ ->
            InboxCreatedTask(id = "task-new", title = req.title)
        },
        var onListSections: suspend (String?) -> List<String> = { listOf("Today", "Later") },
        var onCreatePersonalTodo: suspend (InboxPersonalTodoRequest, String?) -> InboxPersonalTodoCreated? = { req, _ ->
            InboxPersonalTodoCreated(todoId = "pt-1", title = req.title ?: "Personal")
        },
    ) : InboxActionsTransport {
        override suspend fun collectNow() = onCollectNow()
        override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
        override suspend fun draft(itemId: String, instruction: String): String = onDraft(itemId, instruction)
        override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
            onCreateTask(request, manager)
        override suspend fun listPersonalTodoSections(manager: String?): List<String> = onListSections(manager)
        override suspend fun createPersonalTodoFromInbox(
            request: InboxPersonalTodoRequest,
            manager: String?,
        ): InboxPersonalTodoCreated? = onCreatePersonalTodo(request, manager)
    }

    @Test
    fun pureInboxModelFilteringMergingParsingAndRedaction() {
        val items = listOf(
            InboxItemSummary(id = "i1", title = "PR", preview = "", source = "github", folder = "work/reviews", done = false),
            InboxItemSummary(id = "i2", title = "Alert", preview = "", source = "mail", folder = "work/alerts", done = false),
            InboxItemSummary(id = "i3", title = "Misc", preview = "", source = "lark", folder = null, done = false),
        )
        assertEquals(3, SpatialInboxModel.filterByFolder(items, "").size)
        assertEquals(listOf("i3"), SpatialInboxModel.filterByFolder(items, InboxFolders.UNFILED_FILTER).map { it.id })
        assertEquals(listOf("i1", "i2"), SpatialInboxModel.filterByFolder(items, "work").map { it.id })
        assertEquals(listOf("i1"), SpatialInboxModel.filterByFolder(items, "work\\reviews").map { it.id })

        val merged = SpatialInboxModel.mergedFolders(
            serverFolders = listOf(InboxFolder(path = "ops", count = 4, open = 3)),
            items = items,
        )
        assertEquals("ops", merged.first().path)
        assertTrue(merged.any { it.path == "work/reviews" && it.open == 1 })

        // Parse extended wire fields on InboxItemSummary (`version`, `folder`, `folder_by`, `suggestion`, `mutes`).
        val wire = buildJsonObject {
            put("items", buildJsonArray {
                add(buildJsonObject {
                    put("id", "hub-1")
                    put("title", "Deploy review")
                    put("source", "github")
                    put("version", "v42")
                    put("folder", "engineering/reviews")
                    put("folder_by", "model")
                    put("suggestion", buildJsonObject {
                        put("version", 3)
                        put("kind", "reply")
                        put("text", "Approved!")
                        put("note", "Matches prior approvals")
                    })
                    put("mutes", buildJsonArray {
                        add(buildJsonObject { put("tag", "repo"); put("value", "org/repo"); put("name", "org/repo") })
                    })
                })
            })
        }
        val parsed = SpatialParityCodecs.parseInboxItems(wire).single()
        assertEquals("v42", parsed.version)
        assertEquals("engineering/reviews", parsed.folder)
        assertEquals("model", parsed.folderBy)
        assertEquals(3L, parsed.suggestion?.version)
        assertEquals("Approved!", parsed.suggestion?.text)
        assertEquals("repo", parsed.muteOptions.single().shortName)

        // Credential & Bearer token redaction.
        val redacted = SpatialInboxModel.redactError(
            IllegalStateException("GET https://hub.example/api?token=secret-url Bearer secret-bearer-999 failed"),
            "en",
        )
        assertFalse(redacted.contains("secret-url"))
        assertFalse(redacted.contains("secret-bearer-999"))
    }

    @Test
    fun liveInboxCoordinatorCollectDraftSuggestionBulkUndoFoldersMutesTasksAndHandOff() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val hubGen = AtomicLong(1L)
        val fixedNow = Instant.parse("2026-12-20T12:00:00Z")
        val inboxChanged = AtomicInteger(0)
        val bothChanged = AtomicInteger(0)

        val item1 = InboxItemSummary(
            id = "i-1",
            hubId = "i-1",
            title = "PR #99 review",
            preview = "Ready for review",
            source = "github",
            sender = "alice",
            unread = true,
            version = "v1",
            folder = "engineering",
            suggestion = InboxSuggestion(version = 2L, kind = "reply", text = "LGTM"),
            muteOptions = listOf(SpatialInboxMuteOption(tag = "repo", value = "org/app", name = "org/app")),
        )
        val item2AppId = SpatialParityCodecs.inboxAppId("i-2", "ops-mgr")
        val item2 = InboxItemSummary(
            id = item2AppId,
            hubId = "i-2",
            title = "Ops alert",
            preview = "Disk check",
            source = "lark",
            sender = "ops-bot",
            unread = true,
            manager = "ops-mgr",
            version = "v2",
            muteOptions = listOf(SpatialInboxMuteOption(tag = "sender", value = "ops-bot", name = "ops-bot")),
        )
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(inboxItems = listOf(item1, item2)),
            ),
        )

        val collectManagers = mutableListOf<String>()
        val draftCalls = mutableListOf<Triple<String, String, String>>()
        val bulkCalls = mutableListOf<Triple<String, InboxBulkAction, List<String>>>()
        val unmuteCalls = mutableListOf<Pair<String, String>>()
        val createdTasks = mutableListOf<Pair<InboxCreateTaskRequest, String?>>()
        val createdPersonal = mutableListOf<Pair<InboxPersonalTodoRequest, String?>>()
        val handOffCalls = mutableListOf<Triple<String, String, String>>()
        var staleSuggestionOnce = true
        var skipPersonalOnce = false

        val transport = FakeInboxTransport(
            onMoveFolder = { id, move ->
                val path = (move as? InboxFolderMove.Set)?.path
                buildJsonObject {
                    put("item", buildJsonObject {
                        put("id", id)
                        put("title", "PR #99 review")
                        put("source", "github")
                        if (path != null) put("folder", path)
                        put("folder_by", "user")
                    })
                }
            },
            onSuggestion = { id, _, action, _, _ ->
                if (staleSuggestionOnce && action == "confirm") {
                    staleSuggestionOnce = false
                    throw InboxSuggestionStale(
                        buildJsonObject {
                            put("id", id)
                            put("title", "PR #99 review")
                            put("source", "github")
                            put("suggestion", buildJsonObject {
                                put("version", 3)
                                put("kind", "reply")
                                put("text", "Updated LGTM")
                            })
                        },
                    )
                }
                buildJsonObject {
                    put("item", buildJsonObject {
                        put("id", id)
                        put("title", "PR #99 review")
                        put("source", "github")
                    })
                }
            },
            onBulk = { items, action ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(bulkCalls) { bulkCalls += Triple(mgr, action, items.map { it.id }) }
                buildJsonObject {
                    put("changed", buildJsonArray { items.forEach { add(buildJsonObject { put("id", it.id) }) } })
                }
            },
            onMutes = {
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                buildJsonObject {
                    put("mutes", buildJsonArray {
                        if (mgr == "ops-mgr") {
                            add(buildJsonObject {
                                put("id", "m-ops")
                                put("source", "lark")
                                put("tag", "sender")
                                put("value", "ops-bot")
                                put("name", "ops-bot")
                            })
                        } else {
                            add(buildJsonObject {
                                put("id", "m-def")
                                put("source", "github")
                                put("tag", "repo")
                                put("value", "org/ci")
                                put("name", "org/ci")
                            })
                        }
                    })
                }
            },
            onMute = { _, _ ->
                buildJsonObject {
                    put("mute", buildJsonObject {
                        put("id", "m-new")
                        put("source", "github")
                        put("tag", "repo")
                        put("value", "org/app")
                        put("name", "org/app")
                    })
                }
            },
            onUnmute = { id ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(unmuteCalls) { unmuteCalls += (mgr to id) }
            },
            onHandOff = { id, text, _ ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(handOffCalls) { handOffCalls += Triple(mgr, id, text) }
                buildJsonObject {
                    put("item", buildJsonObject { put("id", id); put("title", "Ops alert"); put("source", "lark") })
                }
            },
        )
        val actions = FakeInboxActions(
            onCollectNow = {
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(collectManagers) { collectManagers += mgr }
            },
            onDraft = { id, instr ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                synchronized(draftCalls) { draftCalls += Triple(mgr, id, instr) }
                "Drafted reply for $id"
            },
            onCreateTask = { req, mgr ->
                synchronized(createdTasks) { createdTasks += (req to mgr) }
                InboxCreatedTask(id = "task-99", title = req.title)
            },
            onCreatePersonalTodo = { req, mgr ->
                synchronized(createdPersonal) { createdPersonal += (req to mgr) }
                if (skipPersonalOnce) null else InboxPersonalTodoCreated(todoId = "pt-99", title = req.title ?: "Personal")
            },
        )

        val coordinator = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { hubGen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { null },
            activeInboxActionsLocked = { null },
            onInboxChanged = { inboxChanged.incrementAndGet() },
            onInboxAndTodosChanged = { bothChanged.incrementAndGet() },
            transportProvider = { transport },
            actionsProvider = { actions },
            nowProvider = { fixedNow },
        )

        try {
            // 1. Collect across both default & ops-mgr managers.
            coordinator.collectNow(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.collecting && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.Collected }
            assertEquals(listOf("", "ops-mgr"), collectManagers)

            // 2. Load folders & move item1 folder.
            coordinator.loadFolders(force = true, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.foldersLoading && state.value.inboxWorkbench.folders.isNotEmpty() }
            coordinator.moveItemFolder("i-1", InboxFolderMove.Set("work/urgent"), expectedHubGen = 1L)
            awaitCondition { "i-1" !in state.value.inboxWorkbench.actingItemIds && state.value.hubParity.inboxItems.first { it.id == "i-1" }.folder == "work/urgent" }

            // 3. Draft reply (routes with RequestManager, never auto-sends).
            coordinator.draftReply(item2AppId, "keep short", expectedHubGen = 1L)
            awaitCondition { state.value.inboxWorkbench.draftsByItemId[item2AppId]?.drafting == false && state.value.inboxWorkbench.draftsByItemId[item2AppId]?.draftEpoch == 1L }
            assertEquals("Drafted reply for i-2", state.value.inboxWorkbench.draftsByItemId[item2AppId]?.generatedDraft)
            assertEquals(Triple("ops-mgr", "i-2", "keep short"), draftCalls.single())

            // 4. Suggestion 409 stale updates version to 3, then Confirm succeeds!
            coordinator.actOnSuggestion("i-1", version = 2L, action = "confirm", text = null, expectedHubGen = 1L)
            awaitCondition { "i-1" !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.SuggestionStale }
            assertEquals(3L, state.value.hubParity.inboxItems.first { it.id == "i-1" }.suggestion?.version)

            coordinator.actOnSuggestion("i-1", version = 3L, action = "confirm", text = "Ship it", expectedHubGen = 1L)
            awaitCondition { "i-1" !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.SuggestionConfirmed }
            assertNull(state.value.hubParity.inboxItems.first { it.id == "i-1" }.suggestion)

            // 5. Bulk dismiss across 2 managers -> Undo reopens both with manager routing!
            coordinator.bulkActOnItems(listOf("i-1", item2AppId), InboxBulkAction.Dismiss, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.pendingBulkUndo != null }
            assertTrue(state.value.hubParity.inboxItems.all { it.done })
            assertEquals(
                listOf(
                    Triple("", InboxBulkAction.Dismiss, listOf("i-1")),
                    Triple("ops-mgr", InboxBulkAction.Dismiss, listOf("i-2")),
                ),
                bulkCalls,
            )

            coordinator.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.BulkUndone }
            assertTrue(state.value.hubParity.inboxItems.none { it.done })
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)

            // 6. Load mutes across both managers, mute item1, unmute ops-mgr mute with exact RequestManager!
            coordinator.loadMutes(force = true, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.mutesLoading && state.value.inboxWorkbench.mutes.size == 2 }
            coordinator.unmute("m-ops", manager = "ops-mgr", expectedHubGen = 1L)
            awaitCondition { state.value.inboxWorkbench.mutes.none { it.id == "m-ops" } }
            assertEquals(listOf("ops-mgr" to "m-ops"), unmuteCalls)

            coordinator.muteItem("i-1", "repo", expectedHubGen = 1L)
            awaitCondition { "i-1" !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.mutes.any { it.id == "m-new" } }
            assertTrue(state.value.hubParity.inboxItems.first { it.id == "i-1" }.done)

            // 7. Create task + Personal to-do (rejects invalid date; handles created & skipped) + Hand off!
            coordinator.createTaskFromItem(item2AppId, "Investigate disk", "Urgent", markDone = false, expectedHubGen = 1L)
            awaitCondition { item2AppId !in state.value.inboxWorkbench.actingItemIds && createdTasks.size == 1 }
            assertEquals("ops-mgr", createdTasks.single().second)
            assertEquals("i-2", createdTasks.single().first.itemId)

            // Invalid ISO calendar date is rejected client-side without calling transport.
            coordinator.createPersonalTodoFromItem(item2AppId, "Follow up", dueDate = "2026-02-31", section = "Today", expectedHubGen = 1L)
            assertTrue(createdPersonal.isEmpty())

            coordinator.createPersonalTodoFromItem(item2AppId, "Follow up", dueDate = "2026-12-22", section = "Today", expectedHubGen = 1L)
            awaitCondition { item2AppId !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.PersonalTodoCreated }
            assertEquals("2026-12-22", createdPersonal.single().first.dueDate)

            skipPersonalOnce = true
            coordinator.createPersonalTodoFromItem(item2AppId, "Duplicate", dueDate = null, section = null, expectedHubGen = 1L)
            awaitCondition { item2AppId !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.PersonalTodoSkipped }

            coordinator.handOffItem(item2AppId, "Triage this alert and report back", expectedHubGen = 1L)
            awaitCondition { item2AppId !in state.value.inboxWorkbench.actingItemIds && state.value.inboxWorkbench.feedback?.noticeKind == SpatialInboxNoticeKind.HandedOff }
            assertEquals(Triple("ops-mgr", "i-2", "Triage this alert and report back"), handOffCalls.single())
            assertTrue(inboxChanged.get() >= 1 && bothChanged.get() >= 2)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun demoModeSupportsFullDeepInboxWorkflows() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)
        val demoItems = listOf(
            InboxItemSummary(
                id = "d-1",
                title = "Demo PR",
                preview = "Please review",
                source = "github",
                sender = "alice",
                unread = true,
                folder = "engineering/reviews",
                suggestion = InboxSuggestion(version = 1L, kind = "reply", text = "Looks good"),
                muteOptions = listOf(SpatialInboxMuteOption(tag = "repo", value = "org/demo", name = "org/demo")),
            ),
            InboxItemSummary(
                id = "d-2",
                title = "Demo Ops",
                preview = "Check build",
                source = "lark",
                sender = "bot",
                unread = true,
            ),
        )
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = demoItems)))
        val coordinator = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeInboxTransportLocked = { null },
            activeInboxActionsLocked = { null },
        )
        try {
            coordinator.collectNow()
            assertEquals(SpatialInboxNoticeKind.Collected, state.value.inboxWorkbench.feedback?.noticeKind)

            coordinator.loadFolders(force = true)
            assertTrue(state.value.inboxWorkbench.foldersEnabled)

            coordinator.moveItemFolder("d-2", InboxFolderMove.Set("ops/ci"))
            assertEquals("ops/ci", state.value.hubParity.inboxItems.first { it.id == "d-2" }.folder)

            coordinator.draftReply("d-1", "mention tests")
            assertTrue(state.value.inboxWorkbench.draftsByItemId["d-1"]!!.generatedDraft!!.contains("mention tests"))

            coordinator.actOnSuggestion("d-1", version = 1L, action = "instruct", text = "Ask for benchmark")
            assertEquals(2L, state.value.hubParity.inboxItems.first { it.id == "d-1" }.suggestion?.version)
            coordinator.actOnSuggestion("d-1", version = 2L, action = "confirm", text = null)
            assertNull(state.value.hubParity.inboxItems.first { it.id == "d-1" }.suggestion)

            coordinator.bulkActOnItems(listOf("d-1", "d-2"), InboxBulkAction.Dismiss)
            assertTrue(state.value.hubParity.inboxItems.all { it.done })
            assertNotNull(state.value.inboxWorkbench.pendingBulkUndo)
            coordinator.undoLastBulk()
            assertTrue(state.value.hubParity.inboxItems.none { it.done })
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)

            coordinator.loadMutes(force = true)
            assertEquals(1, state.value.inboxWorkbench.mutes.size)
            coordinator.muteItem("d-1", "repo")
            assertEquals(2, state.value.inboxWorkbench.mutes.size)
            coordinator.unmute("demo-mute-1")
            assertEquals(1, state.value.inboxWorkbench.mutes.size)

            coordinator.createTaskFromItem("d-2", "Fix CI", "From inbox", markDone = false)
            assertEquals(1, state.value.hubParity.todos.size)

            coordinator.loadPersonalTodoSections()
            assertTrue(state.value.inboxWorkbench.personalTodoSections.isNotEmpty())
            coordinator.createPersonalTodoFromItem("d-2", "Read logs", dueDate = "2026-12-24", section = "Today")
            assertEquals(SpatialInboxNoticeKind.PersonalTodoCreated, state.value.inboxWorkbench.feedback?.noticeKind)

            coordinator.handOffItem("d-2", "Investigate")
            assertEquals(SpatialInboxNoticeKind.HandedOff, state.value.inboxWorkbench.feedback?.noticeKind)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun wave36StringsMaintainStrictTrilingualParityAndBranding() {
        val resRoot = listOf(
            File("src/main/res"),
            File("android/spacepro/src/main/res"),
        ).first { it.isDirectory }
        val en = File(resRoot, "values/strings.xml").readText()
        val zh = File(resRoot, "values-zh/strings.xml").readText()
        val ja = File(resRoot, "values-ja/strings.xml").readText()

        val keyRegex = Regex("""name="(spacepro_(?:inbox|demo_inbox)_[a-z0-9_]+)"""")
        val enKeys = keyRegex.findAll(en).map { it.groupValues[1] }.toSet()
        val zhKeys = keyRegex.findAll(zh).map { it.groupValues[1] }.toSet()
        val jaKeys = keyRegex.findAll(ja).map { it.groupValues[1] }.toSet()
        assertTrue("Expected Wave 36 inbox strings to be defined", enKeys.size >= 84)
        assertEquals("zh must match en Wave 36 keys exactly", enKeys, zhKeys)
        assertEquals("ja must match en Wave 36 keys exactly", enKeys, jaKeys)

        // Strict Persona server branding & Japanese ToDo terminology parity across all 3 locales.
        assertTrue(en.contains("Inbox collected from the Persona server."))
        assertTrue(zh.contains("已从 Persona 服务器收集最新收件箱消息。"))
        assertTrue(ja.contains("Persona サーバーから最新の受信トレイを取得しました。"))
        assertTrue(en.contains("Personal to-do created on the Persona server."))
        assertTrue(zh.contains("已在 Persona 服务器创建个人待办。"))
        assertTrue(ja.contains("Persona サーバー上に個人 ToDo を作成しました。"))
    }

    @Test
    fun pendingBulkUndoSurvivesDraftCompletionsAndTotalOrPartialUndoFailures() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val item1 = InboxItemSummary(id = "i-1", hubId = "i-1", title = "Default", preview = "", source = "github")
        val item2Id = SpatialParityCodecs.inboxAppId("i-2", "ops-mgr")
        val item2 = InboxItemSummary(id = item2Id, hubId = "i-2", title = "Ops", preview = "", source = "lark", manager = "ops-mgr")
        val state = MutableStateFlow(SpatialUiState(hubParity = HubParitySnapshot(inboxItems = listOf(item1, item2))))

        var undoMode = "fail-all"
        var failDraft = false
        val transport = FakeInboxTransport(
            onBulk = { items, action ->
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                if (action == InboxBulkAction.Reopen) {
                    when (undoMode) {
                        "fail-all" -> throw IllegalStateException("offline")
                        "fail-ops" -> if (mgr == "ops-mgr") throw IllegalStateException("ops down")
                    }
                }
                buildJsonObject {
                    put("changed", buildJsonArray { items.forEach { add(buildJsonObject { put("id", it.id) }) } })
                }
            },
        )
        val actions = FakeInboxActions(
            onDraft = { id, _ ->
                if (failDraft) throw IllegalStateException("draft timeout")
                "Generated for $id"
            },
        )
        val coordinator = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { null },
            activeInboxActionsLocked = { null },
            transportProvider = { transport },
            actionsProvider = { actions },
        )
        try {
            coordinator.bulkActOnItems(listOf("i-1", item2Id), InboxBulkAction.Dismiss, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.pendingBulkUndo != null }
            assertEquals(2, state.value.inboxWorkbench.pendingBulkUndo!!.targets.size)

            // 1. Draft success AND draft failure MUST NOT destroy pendingBulkUndo!
            coordinator.draftReply("i-1", "", expectedHubGen = 1L)
            awaitCondition { state.value.inboxWorkbench.draftsByItemId["i-1"]?.draftEpoch == 1L }
            assertEquals(2, state.value.inboxWorkbench.pendingBulkUndo?.targets?.size)
            coordinator.clearGeneratedDraft("i-1", expectedHubGen = 1L)
            assertNull(state.value.inboxWorkbench.draftsByItemId["i-1"]?.generatedDraft)
            assertEquals(1L, state.value.inboxWorkbench.draftsByItemId["i-1"]?.draftEpoch)

            failDraft = true
            coordinator.draftReply("i-1", "", expectedHubGen = 1L)
            awaitCondition { state.value.inboxWorkbench.draftsByItemId["i-1"]?.drafting == false && state.value.inboxWorkbench.draftsByItemId["i-1"]?.error != null }
            assertEquals(2, state.value.inboxWorkbench.pendingBulkUndo?.targets?.size)

            // 2. Total undo failure preserves pendingBulkUndo verbatim so user can retry!
            coordinator.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.feedback?.isError == true }
            assertEquals(2, state.value.inboxWorkbench.pendingBulkUndo?.targets?.size)

            // 3. Partial undo failure reopens default manager AND narrows pendingBulkUndo to only ops-mgr!
            undoMode = "fail-ops"
            coordinator.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && !state.value.hubParity.inboxItems.first { it.id == "i-1" }.done }
            assertTrue(state.value.hubParity.inboxItems.first { it.id == item2Id }.done)
            val remaining = state.value.inboxWorkbench.pendingBulkUndo
            assertNotNull(remaining)
            assertEquals(listOf("i-2"), remaining!!.targets.map { it.id })
            assertEquals(listOf("ops-mgr"), remaining.targets.map { it.manager })

            // 4. Final retry completes ops-mgr and clears pendingBulkUndo!
            undoMode = "ok"
            coordinator.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && !state.value.hubParity.inboxItems.first { it.id == item2Id }.done }
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)

            // 5. Explicit dismissFeedback clears both feedback and pendingBulkUndo!
            coordinator.bulkActOnItems(listOf("i-1"), InboxBulkAction.Done, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && state.value.inboxWorkbench.pendingBulkUndo != null }
            coordinator.dismissFeedback(expectedHubGen = 1L)
            assertNull(state.value.inboxWorkbench.feedback)
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)
        } finally {
            synchronized(lock) { coordinator.clearLocked() }
            scope.cancel()
        }
    }

    @Test
    fun reconcileGeneratedDraftsAppliesCollapsedDraftsPreservesEditsAndAdvancesEpochs() {
        val appliedEpochs = LinkedHashMap<String, Long>()
        val replyDrafts = LinkedHashMap<String, String>()

        // 1. Draft finishes while item is collapsed/scrolled out of composition -> reconciled into hoisted map!
        val gen1 = mapOf("i-1" to SpatialInboxItemDraftState(drafting = false, generatedDraft = "AI draft v1", draftEpoch = 1L))
        SpatialInboxModel.reconcileGeneratedDrafts(gen1, appliedEpochs, replyDrafts)
        assertEquals("AI draft v1", replyDrafts["i-1"])
        assertEquals(1L, appliedEpochs["i-1"])

        // 2. User edits reply manually; unrelated draft map churn at the same epoch MUST NOT overwrite user edits!
        replyDrafts["i-1"] = "AI draft v1 (user edited)"
        val otherChurn = gen1 + ("i-2" to SpatialInboxItemDraftState(drafting = true, generatedDraft = null, draftEpoch = 0L))
        SpatialInboxModel.reconcileGeneratedDrafts(otherChurn, appliedEpochs, replyDrafts)
        assertEquals("AI draft v1 (user edited)", replyDrafts["i-1"])

        // 3. Clearing generatedDraft after send does NOT resurrect stale text, and a fresh epoch 2 applies cleanly!
        replyDrafts.remove("i-1")
        val cleared = mapOf("i-1" to SpatialInboxItemDraftState(drafting = false, generatedDraft = null, draftEpoch = 1L))
        SpatialInboxModel.reconcileGeneratedDrafts(cleared, appliedEpochs, replyDrafts)
        assertNull(replyDrafts["i-1"])

        val gen2 = mapOf("i-1" to SpatialInboxItemDraftState(drafting = false, generatedDraft = "AI draft v2", draftEpoch = 2L))
        SpatialInboxModel.reconcileGeneratedDrafts(gen2, appliedEpochs, replyDrafts)
        assertEquals("AI draft v2", replyDrafts["i-1"])
        assertEquals(2L, appliedEpochs["i-1"])

        // 4. Empty drafts map (teardown) resets appliedEpochs cleanly.
        SpatialInboxModel.reconcileGeneratedDrafts(emptyMap(), appliedEpochs, replyDrafts)
        assertTrue(appliedEpochs.isEmpty())
    }

    @Test
    fun demoParityRefreshPreservesWave36EnrichedFoldersSuggestionsAndMuteOptions() {
        val lock = Any()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val demoJson = listOf(
            File("../core/demo/src/main/assets/demo/Demo.en.json"),
            File("android/core/demo/src/main/assets/demo/Demo.en.json"),
        ).first { it.isFile }.readText()
        val demoHub = DemoHub(demoJson, scope)
        val rawDemo = SpatialParityCodecs.parseInboxItems(kotlinx.coroutines.runBlocking { demoHub.inbox() })
        assertTrue(rawDemo.isNotEmpty())
        val firstRaw = rawDemo.first()
        val firstId = firstRaw.id
        // Seed sentinel preview + loading=true so awaitCondition CANNOT succeed before the real Demo refresh merge runs!
        val enriched = rawDemo.mapIndexed { idx, item ->
            if (idx == 0) {
                item.copy(
                    preview = "stale-before-demo-refresh",
                    done = true,
                    doneBy = "dismissed",
                    unread = false,
                    version = "demo-v9",
                    folder = "engineering/reviews",
                    folderBy = "model",
                    suggestion = InboxSuggestion(version = 1L, kind = "reply", text = "Ship it"),
                    muteOptions = listOf(SpatialInboxMuteOption(tag = "repo", value = "org/app", name = "org/app")),
                    linkedStatusLine = "Linked PR #42",
                )
            } else {
                item
            }
        }
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    inboxItems = enriched,
                    loading = true,
                ),
            ),
        )
        val parity = SpatialParityCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { 1L },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { demoHub },
            activeChatTransportLocked = { null },
            activeInboxTransportLocked = { null },
            activeTasksApiLocked = { null },
            activeExtensionManagementLocked = { null },
            activeTokenLocked = { null },
            activeHubUrlLocked = { null },
            isCurrentHubGen = { it == 1L },
            isCurrentLiveConnection = { _, _ -> true },
            onSelectAssistantSession = { _, _, _ -> },
        )
        try {
            parity.refreshHubParity()
            awaitCondition {
                !state.value.hubParity.loading &&
                    state.value.hubParity.inboxItems.first { it.id == firstId }.preview == firstRaw.preview
            }
            val refreshedFirst = state.value.hubParity.inboxItems.first { it.id == firstId }
            assertTrue(refreshedFirst.done)
            assertEquals("dismissed", refreshedFirst.doneBy)
            assertFalse(refreshedFirst.unread)
            assertEquals("demo-v9", refreshedFirst.version)
            assertEquals("engineering/reviews", refreshedFirst.folder)
            assertEquals("model", refreshedFirst.folderBy)
            assertEquals(1L, refreshedFirst.suggestion?.version)
            assertEquals("org/app", refreshedFirst.muteOptions.single().value)
            assertEquals("Linked PR #42", refreshedFirst.linkedStatusLine)
        } finally {
            scope.cancel()
        }
    }
}
