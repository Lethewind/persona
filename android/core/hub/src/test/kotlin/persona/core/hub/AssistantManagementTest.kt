package persona.core.hub

import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentSkill
import persona.core.contracts.api.AlwaysGrant
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.ConversationProject
import persona.core.contracts.api.ConversationProjectSuggestion
import persona.core.contracts.api.ConversationSwitchRequest
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.ConversationTagFilters
import persona.core.contracts.api.AssistantSkills
import persona.core.contracts.api.DefaultRepositoryProviders
import persona.core.contracts.api.DirectionClearAnswer
import persona.core.contracts.api.DirectionClearPhase
import persona.core.contracts.api.DirectionClearReceipt
import persona.core.contracts.api.DirectionClearRefusal
import persona.core.contracts.api.DirectionClearRefusalCode
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.DirectionClearTurnReason
import persona.core.contracts.api.DirectionClearTurnStatus
import persona.core.contracts.api.DirectionNotesConflictException
import persona.core.contracts.api.GovernanceUnsupportedException
import persona.core.contracts.api.MemoryEdit
import persona.core.contracts.api.NewMainResult
import persona.core.contracts.api.RepositoryInput
import persona.core.contracts.api.ScheduleSkipConflictException
import persona.core.contracts.api.ScheduleSkipUnsupportedException
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.generated.MemoryDreamUndo
import okhttp3.HttpUrl.Companion.toHttpUrl
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer
import org.junit.Assert.*
import org.junit.Test

class AssistantManagementTest {
    @Test fun memoryOrganizationReconcilesConflictThroughTheOriginalManager() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            server.enqueue(MockResponse().setResponseCode(404))
            assertNull(api.memoryDreams())
            assertEquals("/api/v1/assistant/memory/dreams", server.takeRequest().requestUrl?.encodedPath)
            server.enqueue(MockResponse().setResponseCode(409))
            server.enqueue(MockResponse().setBody("""{"current":{"state":"off"},"history":[{"id":"sample","state":"changed","change":{"undo":"conflict"}}]}"""))
            val status = api.undoMemoryDream("sample")
            assertEquals(MemoryDreamUndo.Conflict, status.history.single().change?.undo)
            val undo = server.takeRequest()
            assertEquals("POST", undo.method)
            assertEquals("/api/v1/assistant/memory/dreams/sample/undo", undo.requestUrl?.encodedPath)
            assertEquals("work", undo.requestUrl?.queryParameter("manager"))
            val reload = server.takeRequest()
            assertEquals("GET", reload.method)
            assertEquals("/api/v1/assistant/memory/dreams", reload.requestUrl?.encodedPath)
            assertEquals("work", reload.requestUrl?.queryParameter("manager"))
        }
    }

    @Test fun mainAssistantCatalogReadsOwnPurposeWithoutReplacingEligibility() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            val shared = """{"launchers":[{"name":"claude"}],"default":{"provider":"claude","model":"shared","effort":"low"}}"""
            for ((own, expected) in listOf(
                MockResponse().setBody("""{"launchers":[{"name":"not-eligible"}],"default":{"provider":"claude","model":"main","effort":"high"}}""") to "main",
                MockResponse().setBody("""{"launchers":[]}""") to "shared",
                MockResponse().setResponseCode(404).setBody("""{"error":"unknown purpose"}""") to "shared",
            )) {
                server.enqueue(MockResponse().setBody(shared))
                server.enqueue(own)
                val result = api.mainAssistantLauncherList("box", refresh = true)
                assertEquals(listOf("claude"), result.launchers.map { it.name })
                assertEquals(expected, result.default?.model)
                assertEquals("assistant", server.takeRequest().requestUrl?.queryParameter("purpose"))
                assertEquals("assistant.main", server.takeRequest().requestUrl?.queryParameter("purpose"))
            }
            server.enqueue(MockResponse().setBody(shared))
            server.enqueue(MockResponse().setResponseCode(503).setBody("""{"error":"temporarily unavailable"}"""))
            val failure = runCatching { api.mainAssistantLauncherList("box") }.exceptionOrNull() as HubFailure
            assertEquals(503, failure.status)
        }
    }

    /** "Push when done" travels both ways; a task without it never sends it, so a hub without `task_push` is not sent it. */
    @Test fun taskPushIsReadAndSentOnlyWhenSet() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { true }
            server.enqueue(MockResponse().setBody("""{"tasks":[{"id":"t1","repeat":"interval","every_minutes":30,"push":"asked"},{"id":"t2","repeat":"daily"}]}"""))
            val (asked, plain) = api.tasks()
            server.takeRequest()
            assertTrue(asked.pushesOnlyAsked)
            assertNull(plain.push)
            assertFalse(plain.pushesOnlyAsked)

            server.enqueue(MockResponse().setBody("""{"task":{"id":"t1","repeat":"interval","push":"asked"}}"""))
            api.saveTask(asked)
            assertEquals("asked", JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject.getValue("push").jsonPrimitive.content)
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t1","repeat":"interval","push":""}}"""))
            api.saveTask(asked.copy(push = ""))
            assertEquals("", JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject.getValue("push").jsonPrimitive.content)
            server.enqueue(MockResponse().setBody("""{"task":{"id":"t2","repeat":"daily"}}"""))
            api.saveTask(plain)
            assertFalse(JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject.containsKey("push"))
        }
    }

    @Test fun migratedActionsPreserveDefaultsPathsAndPairingScope() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { current }
            server.enqueue(MockResponse().setBody("""{"task":{"id":"task_1","repeat":"daily","time":"09:00","enabled":true,"next_run":"2026-11-02T09:00:00+08:00"}}"""))
            val created = api.saveTask(ScheduledTask(title = "早报", prompt = "整理安排", repeats = ScheduledTask.DAILY, time = "09:00",
                enabled = true, nextRun = "server-owned", runSessionId = "server-owned"))
            val post = server.takeRequest()
            assertEquals("POST", (post.method).zhAny())
            assertEquals("/api/v1/assistant/tasks", (post.path).zhAny())
            assertEquals("Bearer test-token", (post.getHeader("Authorization")).zhAny())
            val body = JsonCodec.parseToJsonElement(post.body.readUtf8()).jsonObject
            assertEquals("09:00", (body.getValue("time").jsonPrimitive.content).zhAny())
            assertEquals("daily", (body.getValue("repeat").jsonPrimitive.content).zhAny())
            assertTrue(body.getValue("enabled").jsonPrimitive.boolean)
            assertEquals(JsonArray(emptyList()), body["weekdays"])
            assertEquals("", (body.getValue("permission_mode").jsonPrimitive.content).zhAny())
            assertFalse(body.containsKey("id"))
            assertFalse(body.containsKey("next_run"))
            assertFalse(body.containsKey("run_session_id"))
            assertFalse(body.containsKey("push"))
            assertEquals("task_1", (created.id).zhAny())
            assertNotNull(created.nextRun)

            server.enqueue(MockResponse().setBody("""{"task":{"id":"task_1","repeat":"interval","every_minutes":30,"enabled":false}}"""))
            api.saveTask(created.copy(repeats = ScheduledTask.INTERVAL, everyMinutes = 30, enabled = false, permissionMode = "auto"))
            val put = server.takeRequest()
            assertEquals("PUT", (put.method).zhAny())
            assertEquals("/api/v1/assistant/tasks/task_1", (put.path).zhAny())
            val edited = JsonCodec.parseToJsonElement(put.body.readUtf8()).jsonObject
            assertEquals(30, edited.getValue("every_minutes").jsonPrimitive.int)
            assertEquals("auto", (edited.getValue("permission_mode").jsonPrimitive.content).zhAny())

            server.enqueue(MockResponse().setBody("""{"task":{"id":"task_1","repeat":"daily"}}"""))
            assertNull(api.freshTask("task_1").runSessionId)
            assertEquals("/api/v1/assistant/tasks/task_1/fresh", (server.takeRequest().path).zhAny())
            server.enqueue(MockResponse().setBody("{}"))
            api.endConversation(SessionKey("demo", "branch/one"))
            val close = server.takeRequest()
            assertEquals("POST", (close.method).zhAny())
            assertEquals("/api/v1/sessions/demo/branch%2Fone/close", (close.path).zhAny())

            server.enqueue(MockResponse().setBody("""{"machine_id":"demo","session_id":"started"}"""))
            assertEquals(SessionKey("demo", "started"), api.runTask("task_1"))
            assertEquals("/api/v1/assistant/tasks/task_1/run", (server.takeRequest().path).zhAny())
            server.enqueue(MockResponse().setBody("{}"))
            api.setNotes("")
            assertEquals("{\"notes\":\"\"}", (server.takeRequest().body.readUtf8()).zhAny())
            server.enqueue(MockResponse().setBody("{}"))
            api.saveMemory("example.md", "")
            val memory = server.takeRequest()
            assertEquals("/api/v1/assistant/memory/example.md", (memory.path).zhAny())
            assertEquals("{\"content\":\"\"}", (memory.body.readUtf8()).zhAny())

            current = false
            try { api.warm(); fail("Stale pairings must not send requests") }
            catch (_: CancellationException) { }
            assertEquals(7, server.requestCount)
        }
    }

    @Test fun memoryCardsAreReadAndPatchedOnTheSameAssistant() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("personal")
            server.enqueue(MockResponse().setBody("""{"files":[{"name":"sample.md","card":{"title":"Travel","body":"Window seats.","revision":"before"}}]}"""))
            val note = api.memoryCards().single()
            assertEquals("Travel", note.card?.title)
            val read = server.takeRequest()
            assertEquals("cards", read.requestUrl?.queryParameter("view"))
            assertEquals("personal", read.getHeader(ManagerHeader))
            server.enqueue(MockResponse().setBody("""{"name":"sample.md","card":{"title":"Travel","category":"project","body":"Window seats.","revision":"after"}}"""))
            val saved = api.editMemory(note.name, MemoryEdit("before", category = "project"))
            assertEquals("after", saved.card?.revision)
            val edit = server.takeRequest()
            assertEquals("PATCH", edit.method)
            assertEquals("/api/v1/assistant/memory/sample.md", edit.requestUrl?.encodedPath)
            assertEquals("personal", edit.getHeader(ManagerHeader))
            assertEquals("""{"revision":"before","category":"project"}""", edit.body.readUtf8())
        }
    }

    @Test fun archivingPostsToTheConversationsArchiveRoute() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"ok":true,"archived":true}"""))
            api.archiveConversation(SessionKey("demo", "side-1"))
            val archive = server.takeRequest()
            assertEquals("POST", (archive.method).zhAny())
            assertEquals("/api/v1/assistant/conversations/side-1/archive", (archive.path).zhAny())
        }
    }

    @Test fun conversationTagsReplaceTheWholeSetOnTheHub() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.setConversationTags(SessionKey("hub", "side-1"), listOf("planning", "trip"))
            val update = server.takeRequest()
            assertEquals("PUT", update.method)
            assertEquals("/api/v1/assistant/conversations/side-1/tags", update.requestUrl?.encodedPath)
            assertEquals("work", update.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", update.getHeader(ManagerHeader))
            assertEquals("""{"tags":["planning","trip"]}""", update.body.readUtf8())

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.setConversationTags(SessionKey("hub", "side-1"), emptyList())
            assertEquals("""{"tags":[]}""", server.takeRequest().body.readUtf8())
        }
    }

    @Test fun conversationTagFiltersPutExactNullEmptyAndOrderedSets() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            val values = listOf(
                ConversationTagFilters(null) to """{"conversation_tag_filters":null}""",
                ConversationTagFilters(emptyList()) to """{"conversation_tag_filters":[]}""",
                ConversationTagFilters(listOf("second", "first")) to """{"conversation_tag_filters":["second","first"]}""",
            )
            for ((value, body) in values) {
                server.enqueue(MockResponse().setBody("""{"conversation_tag_filters":${body.substringAfter(':').substringBeforeLast('}')}}"""))
                val answer = api.updateConfig(AssistantConfigUpdate(conversationTagFilters = value))
                assertEquals(value, answer.conversationTagFilters)
                val request = server.takeRequest()
                assertEquals("PUT", request.method)
                assertEquals("/api/v1/assistant", request.requestUrl?.encodedPath)
                assertEquals("work", request.requestUrl?.queryParameter(ManagerQuery))
                assertEquals("work", request.getHeader(ManagerHeader))
                assertEquals(body, request.body.readUtf8())
            }
        }
    }

    /**
     * #5055: a Persona chat's pick is kept with `PUT …/model` (the launcher, the model unless it is the default entry, the
     * effort, the chat's computer) and dropped with `DELETE`; a refusal keeps the hub's words. The panel's providers come
     * from `?purpose=assistant`, with the default and what can't run there.
     */
    @Test fun aPersonaChatsPickIsKeptAndDroppedOnTheHub() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"ok":true,"model_pick":{"launcher":"team","model":"sonnet","effort":"low"}}"""))
            val kept = api.setModelPick(SessionKey("mac", "c2"), persona.core.contracts.ModelPick("team", "sonnet", "low"))
            assertEquals(persona.core.contracts.ModelPick("team", "sonnet", "low"), kept)
            val put = server.takeRequest()
            assertEquals("PUT", put.method)
            assertEquals("/api/v1/assistant/conversations/c2/model", put.path)
            assertEquals(buildJsonObject { put("launcher", "team"); put("model", "sonnet"); put("effort", "low"); put("machine_id", "mac") },
                JsonCodec.parseToJsonElement(put.body.readUtf8()))
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.setModelPick(SessionKey("mac", "c2"), persona.core.contracts.ModelPick("claude"))
            assertEquals(buildJsonObject { put("launcher", "claude"); put("machine_id", "mac") }, JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()))
            for (machine in listOf("mac", "a +&?/#%", "")) {
                server.enqueue(MockResponse().setBody("""{"ok":true}"""))
                api.clearModelPick(SessionKey(machine, "c2"))
                val delete = server.takeRequest()
                assertEquals("DELETE", delete.method)
                assertEquals("/api/v1/assistant/conversations/c2/model", delete.requestUrl?.encodedPath)
                assertEquals(machine.ifEmpty { null }, delete.requestUrl?.queryParameter("machine_id"))
            }
            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"error":"这台电脑不在这个服务商的范围内","code":"launcher_out_of_scope"}"""))
            val refused = runCatching { api.setModelPick(SessionKey("mac", "c2"), persona.core.contracts.ModelPick("team")) }.exceptionOrNull() as HubFailure
            assertEquals(409 to "launcher_out_of_scope", refused.status to refused.code)
            assertEquals("这台电脑不在这个服务商的范围内", refused.message)
            server.takeRequest()
            server.enqueue(MockResponse().setBody("""{"launchers":[{"name":"team","display_name":"Team API","agent_type":"claude"}],
                "default":{"provider":"claude","model":"opus","effort":"high"},
                "unavailable":[{"name":"resp","kind":"api","api":"responses","code":"api_protocol","reason":"用的是 Responses 协议"}]}"""))
            val launchers = api.assistantLauncherList("mac")
            assertEquals("/api/v1/machines/mac/launchers?purpose=assistant", server.takeRequest().path)
            assertEquals("Team API", launchers.launchers.single().title)
            assertEquals("opus", launchers.default?.model)
            assertEquals("api_protocol" to "用的是 Responses 协议", launchers.unavailable.single().let { it.code to it.reason })
            for (refresh in listOf(false, true)) {
                server.enqueue(MockResponse().setBody("""{"launchers":[]}"""))
                api.assistantLauncherList("mac", refresh)
                val url = requireNotNull(server.takeRequest().requestUrl)
                assertEquals("/api/v1/machines/mac/launchers", url.encodedPath)
                assertEquals("assistant", url.queryParameter("purpose"))
                assertEquals("1".takeIf { refresh }, url.queryParameter("refresh"))
            }
        }
    }

    /** C12 (#4339, iOS `AssistantSidebar`): Rename…, Archived (N) and Unarchive on the routes iOS uses. */
    @Test fun renameUnarchiveAndTheArchivedListUseTheirRoutes() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.renameConversation(SessionKey("hub", "side-1"), "周报")
            val rename = server.takeRequest()
            assertEquals("POST", rename.method)
            assertEquals("/api/v1/sessions/hub/side-1/rename", rename.requestUrl?.encodedPath)
            assertEquals("""{"title":"周报"}""", rename.body.readUtf8())

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.unarchiveConversation(SessionKey("hub", "side-1"))
            val unarchive = server.takeRequest()
            assertEquals("POST", unarchive.method)
            assertEquals("/api/v1/assistant/conversations/side-1/unarchive", unarchive.requestUrl?.encodedPath)

            // Only the archived ones, never a health chat or deleted tombstone, each on the list's machine when it names none, newest first.
            server.enqueue(MockResponse().setBody("""{"machine_id":"hub","main":"main","conversations":[
                {"machine_id":"hub","session_id":"main","assistant":true,"updated_at":"2026-11-12T09:00:00Z"},
                {"session_id":"old","assistant":true,"archived":true,"updated_at":"2026-11-10T09:00:00Z"},
                {"machine_id":"hub","session_id":"gone","assistant":true,"archived":true,"deleted":true,"updated_at":"2026-11-12T08:30:00Z"},
                {"machine_id":"hub","session_id":"health","assistant":true,"archived":true,"space":"health","updated_at":"2026-11-12T08:00:00Z"},
                {"machine_id":"hub","session_id":"new","assistant":true,"archived":true,"updated_at":"2026-11-11T09:00:00Z"}]}"""))
            val archived = api.archivedConversations()
            val list = server.takeRequest()
            assertEquals("GET", list.method)
            assertEquals("/api/v1/assistant", list.requestUrl?.encodedPath)
            assertEquals("1", list.requestUrl?.queryParameter("archived"))
            assertEquals("the assistant shown", "work", list.requestUrl?.queryParameter(ManagerQuery))
            assertEquals(listOf(SessionKey("hub", "new"), SessionKey("hub", "old")), archived.map { it.key })
        }
    }

    @Test fun deleteConversationSendsMachineIdAcceptsDeletedTombstoneAndMapsRefusals() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { current }
                .forManager("work")
            val target = SessionKey("mac/1", "chat/1")

            server.enqueue(MockResponse().setBody("""{"ok":true,"deleted":true}"""))
            api.deleteConversation(target)
            val delete = server.takeRequest()
            assertEquals("DELETE", delete.method)
            assertEquals("/api/v1/assistant/conversations/chat%2F1", delete.requestUrl?.encodedPath)
            assertEquals("work", delete.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", delete.getHeader(ManagerHeader))
            assertEquals("""{"machine_id":"mac/1"}""", delete.body.readUtf8())

            // Already-deleted tombstone is treated as idempotent success.
            server.enqueue(MockResponse().setResponseCode(410).setBody("""{"code":"conversation_deleted","error":"Already deleted"}"""))
            api.deleteConversation(target)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"code":"conversation_deleted"}"""))
            api.deleteConversation(target)
            server.takeRequest()
            for ((status, body) in listOf(
                500 to """{"code":"conversation_deleted"}""",
                410 to """{"code":"conversation_deleted","machine_id":"other"}""",
                404 to """{"code":"conversation_deleted","session_id":"other"}""",
                200 to """{"ok":true,"deleted":true,"session_id":"other"}""",
            )) {
                server.enqueue(MockResponse().setResponseCode(status).setBody(body))
                assertTrue(runCatching { api.deleteConversation(target) }.exceptionOrNull() is HubFailure)
                server.takeRequest()
            }

            // A 404 without conversation_deleted stays a real HubFailure.
            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
            assertEquals(404, (runCatching { api.deleteConversation(target) }.exceptionOrNull() as HubFailure).status)
            server.takeRequest()

            // An unconfirmed 200 without ok && deleted is a protocol error.
            server.enqueue(MockResponse().setBody("""{"ok":true,"deleted":false}"""))
            assertEquals(HubError.Protocol, (runCatching { api.deleteConversation(target) }.exceptionOrNull() as HubFailure).kind)
            server.takeRequest()

            // Busy and protected refusals preserve code and message via AssistantRefused.
            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"conversation_busy","error":"Conversation is still running"}"""))
            val busy = runCatching { api.deleteConversation(target) }.exceptionOrNull() as AssistantRefused
            assertEquals("conversation_busy" to "Conversation is still running", busy.code to busy.message)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(400).setBody("""{"code":"conversation_protected","error":"Main conversation cannot be deleted"}"""))
            val guarded = runCatching { api.deleteConversation(target) }.exceptionOrNull() as AssistantRefused
            assertEquals("conversation_protected" to "Main conversation cannot be deleted", guarded.code to guarded.message)
            server.takeRequest()

            // Stale pairing guard stops requests before sending.
            val beforeRefusal = server.requestCount
            current = false
            assertTrue(runCatching { api.deleteConversation(target) }.exceptionOrNull() is CancellationException)
            assertEquals(beforeRefusal, server.requestCount)
        }
    }

    @Test fun alwaysGrantsAreListedAndRevokedPerConversationAndAMissingRouteShowsNothing() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            val session = SessionKey("demo", "side-1")
            val hash = "a".repeat(64)
            server.enqueue(MockResponse().setBody("""{"grants":[{"key_hash":"$hash","tool_name":"Bash","created_at":"2026-11-08T09:30:00Z"}]}"""))
            assertEquals(listOf(AlwaysGrant(hash, "Bash", "2026-11-08T09:30:00Z")), api.alwaysGrants(session))
            val list = server.takeRequest()
            assertEquals("GET", (list.method).zhAny())
            assertEquals("/api/v1/assistant/conversations/side-1/always", (list.path).zhAny())
            server.enqueue(MockResponse().setBody("""{"ok":true,"restart_required":true}"""))
            assertTrue(api.revokeAlwaysGrant(session, hash))
            val revoke = server.takeRequest()
            assertEquals("DELETE", (revoke.method).zhAny())
            assertEquals("/api/v1/assistant/conversations/side-1/always/$hash", (revoke.path).zhAny())
            server.enqueue(MockResponse().setBody("""{"ok":true,"restart_required":false}"""))
            assertFalse(api.revokeAlwaysGrant(session, hash))
            server.takeRequest()
            // A hub before the route, or a device without full access: nothing to show rather than an error.
            for (status in listOf(404, 403)) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"no"}"""))
                assertNull(api.alwaysGrants(session))
                server.takeRequest()
            }
            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"permission store unavailable"}"""))
            try { api.alwaysGrants(session); fail("A server failure must throw") } catch (_: HubFailure) { }
        }
    }

    @Test fun compactAndNewMainSendTheirBodiesAndTurnRefusalsIntoTheHubsWords() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.compactConversation(SessionKey("demo", "main-1"))
            val compact = server.takeRequest()
            assertEquals("POST", (compact.method).zhAny())
            assertEquals("/api/v1/assistant/conversations/main-1/compact", (compact.path).zhAny())
            assertEquals("""{"machine_id":"demo"}""", (compact.body.readUtf8()).zhAny())

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"busy","error":"正在回答，等这一轮结束再压缩"}"""))
            try { api.compactConversation(SessionKey("demo", "main-1")); fail("A refusal must throw") }
            catch (refused: AssistantRefused) {
                assertEquals("busy", (refused.code).zhAny())
                assertEquals("正在回答，等这一轮结束再压缩", (refused.message).zhAny())
            }
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""{"ok":true,"archived":"main-1","carried":true}"""))
            assertEquals(NewMainResult("main-1", true), api.newMainConversation(true, "main-1"))
            val created = server.takeRequest()
            assertEquals("/api/v1/assistant/main/new", (created.path).zhAny())
            assertEquals("""{"carry":"summary","expect":"main-1"}""", (created.body.readUtf8()).zhAny())

            server.enqueue(MockResponse().setBody("""{"ok":true,"archived":"","carried":false}"""))
            assertEquals(NewMainResult(), api.newMainConversation(false, null))
            assertEquals("""{"carry":"none"}""", (server.takeRequest().body.readUtf8()).zhAny())

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"main_changed","error":"主对话已经换过了，刷新后再试"}"""))
            try { api.newMainConversation(true, "main-1"); fail("A refusal must throw") }
            catch (refused: AssistantRefused) { assertEquals("main_changed", (refused.code).zhAny()) }
            server.takeRequest()

            // Anything else stays the hub failure it is.
            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"boom"}"""))
            try { api.newMainConversation(true, "main-1"); fail("A failure must throw") }
            catch (failure: HubFailure) { assertEquals(500, failure.status) }
        }
    }

    // Clear context (#5100, the hub's #5095): the main conversation on screen as `expect`, the one put away back; a 409 with
    // a code is the hub's refusal in its words, anything else the failure it is.
    @Test fun clearMainSendsTheExpectedConversationAndTurnsRefusalsIntoTheHubsWords() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"ok":true,"archived":"main-1"}"""))
            assertEquals("main-1", api.clearMainConversation("main-1"))
            val cleared = server.takeRequest()
            assertEquals("POST", cleared.method)
            assertEquals("/api/v1/assistant/main/clear", cleared.path)
            assertEquals("""{"expect":"main-1"}""", cleared.body.readUtf8())

            // No main conversation known: no `expect`, and nothing put away.
            server.enqueue(MockResponse().setBody("""{"ok":true,"archived":""}"""))
            assertEquals("", api.clearMainConversation(null))
            assertEquals("{}", server.takeRequest().body.readUtf8())

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"main_changed","error":"主对话已经在别的设备上换过了"}"""))
            try { api.clearMainConversation("main-1"); fail("A refusal must throw") }
            catch (refused: AssistantRefused) {
                assertEquals("main_changed", refused.code)
                assertEquals("主对话已经在别的设备上换过了", refused.message)
            }
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"boom"}"""))
            try { api.clearMainConversation("main-1"); fail("A failure must throw") }
            catch (failure: HubFailure) { assertEquals(500, failure.status) }
        }
    }

    @Test fun skillsReadTheAssistantsMachineAndTurnItsReasonIntoTheHubsWords() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody("""{"machine_id":"macbook","machine":"MacBook","skills":[
                {"name":"lark-gateway","description":"Feishu / Lark","source":"builtin"},
                {"name":"weekly-report","source":"user","extra":1},{"name":""}]}"""))
            assertEquals(AssistantSkills("macbook", "MacBook", listOf(AgentSkill("lark-gateway", "Feishu / Lark", "builtin"), AgentSkill("weekly-report", null, "user"))),
                api.skills())
            val get = server.takeRequest()
            assertEquals("GET", get.method)
            assertEquals("/api/v1/skills", get.path)

            server.enqueue(MockResponse().setBody("""{"machine_id":"macbook","skills":[]}"""))
            assertEquals(AssistantSkills("macbook", null, emptyList()), api.skills())
            server.takeRequest()
            server.enqueue(MockResponse().setBody("{}"))
            assertEquals(AssistantSkills(), api.skills())
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"no machine runs the assistant"}"""))
            try { api.skills(); fail("A refusal must throw") }
            catch (refused: AssistantRefused) { assertEquals("no machine runs the assistant", refused.message) }
            server.takeRequest()
            server.enqueue(MockResponse().setResponseCode(502).setBody("""{"code":"offline","error":"machine is offline"}"""))
            try { api.skills(); fail("A refusal must throw") }
            catch (refused: AssistantRefused) { assertEquals("offline", refused.code) }
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(401).setBody("""{"code":"invalid_token","error":"invalid token"}"""))
            try { api.skills(); fail("A failure must throw") }
            catch (failure: HubFailure) { assertEquals(HubError.PairingExpired, failure.kind) }
        }
    }

    /** A missing search route is not an answer; a body that is not one fails so the app keeps its local filter; limit stays in 1..50. */
    @Test fun searchChatsTreats404AsUnsupportedAndABadBodyAsAFailureAndSendsABoundedLimit() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"no such route"}"""))
            assertNull(api.searchChats("lane"))
            val missing = server.takeRequest()
            assertEquals("GET", missing.method)
            assertTrue(missing.path!!.startsWith("/api/v1/assistant/search?"))
            assertTrue(missing.path!!.contains("q=lane"))

            server.enqueue(MockResponse().setBody("not json"))
            try {
                api.searchChats("lane")
                fail("a body that is not the search answer must not become one")
            } catch (failure: HubFailure) {
                fail("a malformed body is not a missing route")
            } catch (_: Exception) { }
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""{"results":[{"session_id":"s","machine_id":"m","title":"Trip"}],"partial":true}"""))
            val answer = api.searchChats("  lane  ", limit = 0)
            val low = server.takeRequest()
            assertTrue(low.path!!.contains("q=lane"))
            assertTrue(low.path!!.contains("limit=1"))
            assertEquals("s", answer!!.results.single().sessionId)
            assertEquals("m", answer.results.single().machineId)
            assertTrue(answer.partial)

            server.enqueue(MockResponse().setBody("""{"results":[]}"""))
            assertTrue(api.searchChats("lane", limit = 80)!!.results.isEmpty())
            assertTrue(server.takeRequest().path!!.contains("limit=50"))
        }
    }

    @Test fun modelPickRoutesExtendReadTimeoutBeyondBaseClient() = runBlocking {
        assertTrue(HttpAssistantManagement.MODEL_PICK_TIMEOUT_SECONDS >= 40L)
        MockWebServer().use { server ->
            val shortClient = OkHttpClient.Builder().readTimeout(150, java.util.concurrent.TimeUnit.MILLISECONDS).build()
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", shortClient)
            server.enqueue(
                MockResponse()
                    .setHeadersDelay(350, java.util.concurrent.TimeUnit.MILLISECONDS)
                    .setBody("""{"ok":true,"model_pick":{"launcher":"gemini","model":"gemini-2.5-flash"}}"""),
            )
            val kept = api.setModelPick(SessionKey("mac", "main-1"), persona.core.contracts.ModelPick("gemini", "gemini-2.5-flash"))
            assertEquals("gemini", kept.launcher)
            assertEquals("gemini-2.5-flash", kept.model)
            val put = server.takeRequest()
            assertEquals("PUT", put.method)
            assertEquals("/api/v1/assistant/conversations/main-1/model", put.path)

            server.enqueue(
                MockResponse()
                    .setHeadersDelay(350, java.util.concurrent.TimeUnit.MILLISECONDS)
                    .setBody("""{"ok":true}"""),
            )
            api.clearModelPick(SessionKey("mac", "main-1"))
            val delete = server.takeRequest()
            assertEquals("DELETE", delete.method)
            assertEquals("/api/v1/assistant/conversations/main-1/model?machine_id=mac", delete.path)
        }
    }

    @Test fun conversationSwitchReadsSegmentsAndSubmitsSwitchWithExactWireFields() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { current }
                .forManager("work")
            val session = SessionKey("mac/1", "chat/2")
            server.enqueue(MockResponse().setBody("""{"enabled":true,"epoch":4,"supervision_required":true}"""))
            assertEquals(ConversationSwitchState(enabled = true, epoch = 4, supervisionRequired = true), api.conversationSwitchState(session))
            val get = server.takeRequest()
            assertEquals("GET", get.method)
            assertEquals("/api/v1/assistant/conversations/chat%2F2/segments", get.requestUrl?.encodedPath)
            assertEquals("mac/1", get.requestUrl?.queryParameter("machine_id"))
            assertEquals("work", get.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", get.getHeader(ManagerHeader))

            val request = ConversationSwitchRequest(
                operationId = "op-123",
                expectedEpoch = 4,
                sourceMachineId = "mac/1",
                machineId = "mac/1",
                launcher = "agy",
                model = "gemini-3",
                effort = "high",
                permissionMode = "acceptEdits",
            )
            server.enqueue(MockResponse().setBody("""{"operation_id":"op-123","phase":"preparing","epoch":4}"""))
            api.submitConversationSwitch(session, request)
            val post = server.takeRequest()
            assertEquals("POST", post.method)
            assertEquals("/api/v1/assistant/conversations/chat%2F2/switch", post.requestUrl?.encodedPath)
            assertEquals("work", post.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", post.getHeader(ManagerHeader))
            assertEquals(
                buildJsonObject {
                    put("operation_id", "op-123")
                    put("expected_epoch", 4)
                    put("source_machine_id", "mac/1")
                    put("machine_id", "mac/1")
                    put("launcher", "agy")
                    put("model", "gemini-3")
                    put("effort", "high")
                    put("permission_mode", "acceptEdits")
                },
                JsonCodec.parseToJsonElement(post.body.readUtf8()),
            )

            // Blank optional fields are omitted rather than sent empty.
            server.enqueue(MockResponse().setBody("""{"operation_id":"op-124","phase":"preparing"}"""))
            api.submitConversationSwitch(
                session,
                ConversationSwitchRequest("op-124", 1, "mac/1", "mac/1", "codex", model = "", effort = null, permissionMode = "  "),
            )
            assertEquals(
                buildJsonObject {
                    put("operation_id", "op-124")
                    put("expected_epoch", 1)
                    put("source_machine_id", "mac/1")
                    put("machine_id", "mac/1")
                    put("launcher", "codex")
                },
                JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()),
            )

            // Definitive refusal preserves delivered = "none" and the hub's message.
            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"busy","error":"Conversation is busy","delivered":"none"}"""))
            val refused = runCatching { api.submitConversationSwitch(session, request) }.exceptionOrNull() as HubFailure
            assertEquals(409, refused.status)
            assertEquals("busy", refused.code)
            assertEquals("none", refused.delivered)
            assertEquals("Conversation is busy", refused.message)
            server.takeRequest()

            // Uncertain failure preserves delivered = "unknown".
            server.enqueue(MockResponse().setResponseCode(502).setBody("""{"code":"timeout","error":"response unconfirmed","delivered":"unknown"}"""))
            val uncertain = runCatching { api.submitConversationSwitch(session, request) }.exceptionOrNull() as HubFailure
            assertEquals(502, uncertain.status)
            assertEquals("unknown", uncertain.delivered)
            server.takeRequest()

            // Stale pairing guard stops requests before sending.
            current = false
            assertTrue(runCatching { api.conversationSwitchState(session) }.exceptionOrNull() is CancellationException)
            assertTrue(runCatching { api.submitConversationSwitch(session, request) }.exceptionOrNull() is CancellationException)
            assertEquals(5, server.requestCount)
        }
    }

    @Test fun cronTaskSavePayloadClearsMutuallyExclusiveFieldsAndSwitchesBack() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { true }
            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"cron_1","title":"Monthly close","prompt":"Summarize","repeat":"cron","cron":"0 10 1 * *","cron_text":"At 10:00 AM, on day 1 of the month","enabled":true}}"""
            ))
            val created = api.saveTask(ScheduledTask(
                title = "Monthly close", prompt = "Summarize", repeats = ScheduledTask.CRON, cron = "0 10 1 * *", enabled = true,
            ))
            val post = server.takeRequest()
            assertEquals("POST", post.method)
            assertEquals("/api/v1/assistant/tasks", post.path)
            val postBody = JsonCodec.parseToJsonElement(post.body.readUtf8()).jsonObject
            assertEquals("cron", postBody.getValue("repeat").jsonPrimitive.content)
            assertEquals("0 10 1 * *", postBody.getValue("cron").jsonPrimitive.content)
            assertEquals("", postBody.getValue("time").jsonPrimitive.content)
            assertEquals(JsonArray(emptyList()), postBody["weekdays"])
            assertEquals(0, postBody.getValue("every_minutes").jsonPrimitive.int)
            assertFalse(postBody.containsKey("at"))
            assertFalse(postBody.containsKey("cron_text"))
            assertEquals("0 10 1 * *", created.cron)
            assertEquals("At 10:00 AM, on day 1 of the month", created.cronText)

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"cron_1","title":"Monthly close","prompt":"Summarize","repeat":"daily","time":"09:00","enabled":true}}"""
            ))
            api.saveTask(created.copy(repeats = ScheduledTask.DAILY, time = "09:00", cron = ""))
            val put = server.takeRequest()
            assertEquals("PUT", put.method)
            assertEquals("/api/v1/assistant/tasks/cron_1", put.path)
            val putBody = JsonCodec.parseToJsonElement(put.body.readUtf8()).jsonObject
            assertEquals("daily", putBody.getValue("repeat").jsonPrimitive.content)
            assertEquals("09:00", putBody.getValue("time").jsonPrimitive.content)
            assertEquals("", putBody.getValue("cron").jsonPrimitive.content)
        }
    }

    @Test fun previewCronAndRevokeStartGrantMatchServerContract() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { true }
            server.enqueue(MockResponse().setBody(
                """{"cron":"0 9 * * 1-5","text":"At 09:00 AM, Monday through Friday","timezone":"Asia/Shanghai","next_runs":["2026-11-02T01:00:00Z","2026-11-03T01:00:00Z"]}"""
            ))
            val preview = api.previewCron("0 9 * * 1-5")
            val previewReq = server.takeRequest()
            assertEquals("GET", previewReq.method)
            assertEquals("/api/v1/assistant/tasks/cron", previewReq.requestUrl?.encodedPath)
            assertEquals("0 9 * * 1-5", previewReq.requestUrl?.queryParameter("cron"))
            assertEquals("0 9 * * 1-5", preview.cron)
            assertEquals("At 09:00 AM, Monday through Friday", preview.text)
            assertEquals("Asia/Shanghai", preview.timezone)
            assertEquals(2, preview.nextRuns.size)

            server.enqueue(MockResponse().setBody(
                """{"tasks":[{"id":"t-grant","title":"Patrol","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"start_grant":{"kinds":["mac|/repo|readonly","mac|/repo|edit"],"granted_at":"2026-11-02T00:00:00Z"}}]}"""
            ))
            val task = api.tasks().single()
            server.takeRequest()
            assertEquals(listOf("mac|/repo|readonly", "mac|/repo|edit"), task.startGrant?.kinds)
            assertFalse("start_grant" in task.editable())

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t-grant","title":"Patrol","prompt":"Check","repeat":"daily","time":"09:00","enabled":true,"start_grant":{"kinds":["mac|/repo|readonly"]}}}"""
            ))
            val updated = api.revokeTaskStartGrant("t-grant", "mac|/repo|edit")
            val revokeOne = server.takeRequest()
            assertEquals("DELETE", revokeOne.method)
            assertEquals("/api/v1/assistant/tasks/t-grant/start-grant", revokeOne.path)
            assertEquals("mac|/repo|edit", JsonCodec.parseToJsonElement(revokeOne.body.readUtf8()).jsonObject["kind"]?.jsonPrimitive?.content)
            assertEquals(listOf("mac|/repo|readonly"), updated.startGrant?.kinds)

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t-grant","title":"Patrol","prompt":"Check","repeat":"daily","time":"09:00","enabled":true}}"""
            ))
            val cleared = api.revokeTaskStartGrant("t-grant", null)
            val revokeAll = server.takeRequest()
            assertEquals("DELETE", revokeAll.method)
            assertEquals("/api/v1/assistant/tasks/t-grant/start-grant", revokeAll.path)
            assertEquals("", revokeAll.body.readUtf8())
            assertNull(cleared.startGrant)
        }
    }

    @Test fun scheduledTaskExecutionOverridesAndTaskLauncherCatalogMatchServerContract() = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { true }

            // POST task with explicit execution overrides + model_revision.
            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"exec_1","title":"Nightly audit","prompt":"Audit repo","repeat":"daily","time":"09:00","enabled":true,"execution_machine_id":"studio","launcher":"codex","model":"gpt-5","effort":"high","cwd":"/work/repo","model_revision":1,"execution":{"machine_id":"studio","launcher":"codex","agent":"codex","model":"gpt-5","effort":"high","cwd":"/work/repo"}}}"""
            ))
            val created = api.saveTask(ScheduledTask(
                title = "Nightly audit", prompt = "Audit repo", repeats = ScheduledTask.DAILY, time = "09:00", enabled = true,
                executionMachineId = "studio", launcher = "codex", model = "gpt-5", effort = "high", cwd = "/work/repo", modelRevision = 0L,
            ))
            val post = server.takeRequest()
            assertEquals("POST", post.method)
            assertEquals("/api/v1/assistant/tasks", post.path)
            val postBody = JsonCodec.parseToJsonElement(post.body.readUtf8()).jsonObject
            assertEquals("studio", postBody.getValue("execution_machine_id").jsonPrimitive.content)
            assertEquals("codex", postBody.getValue("launcher").jsonPrimitive.content)
            assertEquals("gpt-5", postBody.getValue("model").jsonPrimitive.content)
            assertEquals("high", postBody.getValue("effort").jsonPrimitive.content)
            assertEquals("/work/repo", postBody.getValue("cwd").jsonPrimitive.content)
            assertEquals(0, postBody.getValue("model_revision").jsonPrimitive.int)
            assertFalse(postBody.containsKey("execution"))
            assertEquals("studio", created.execution?.machineId)
            assertEquals(1L, created.modelRevision)

            // PUT clearing execution overrides sends explicit "" and current model_revision.
            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"exec_1","title":"Nightly audit","prompt":"Audit repo","repeat":"daily","time":"09:00","enabled":true,"model_revision":2}}"""
            ))
            val cleared = api.saveTask(created.copy(
                executionMachineId = "", launcher = "", model = "", effort = "", cwd = "", modelRevision = created.modelRevision,
            ))
            val putClear = server.takeRequest()
            assertEquals("PUT", putClear.method)
            assertEquals("/api/v1/assistant/tasks/exec_1", putClear.path)
            val clearBody = JsonCodec.parseToJsonElement(putClear.body.readUtf8()).jsonObject
            for (key in listOf("execution_machine_id", "launcher", "model", "effort", "cwd")) {
                assertEquals("", clearBody.getValue(key).jsonPrimitive.content)
            }
            assertEquals(1, clearBody.getValue("model_revision").jsonPrimitive.int)
            assertEquals(2L, cleared.modelRevision)

            // PUT unrelated edit omits all execution keys for older-hub and offline-machine safety.
            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"exec_1","title":"Renamed audit","prompt":"Audit repo","repeat":"daily","time":"09:00","enabled":true,"model_revision":2}}"""
            ))
            api.saveTask(cleared.copy(
                title = "Renamed audit", executionMachineId = null, launcher = null, model = null, effort = null, cwd = null, modelRevision = null,
            ))
            val putUnrelated = server.takeRequest()
            val unrelatedBody = JsonCodec.parseToJsonElement(putUnrelated.body.readUtf8()).jsonObject
            for (key in listOf("execution_machine_id", "launcher", "model", "effort", "cwd", "model_revision")) {
                assertFalse(unrelatedBody.containsKey(key))
            }

            // GET /api/v1/machines/{id}/launchers?purpose=task(&refresh=1)
            server.enqueue(MockResponse().setBody(
                """{"launchers":[{"name":"claude","display_name":"Claude Code","agent":"claude"},{"name":"codex","display_name":"Codex","agent":"codex"}],"default":{"provider":"claude","model":"sonnet","effort":"high"}}"""
            ))
            val catalog = api.taskLauncherList("studio", refresh = true)
            val launchersReq = server.takeRequest()
            assertEquals("GET", launchersReq.method)
            assertEquals("/api/v1/machines/studio/launchers", launchersReq.requestUrl?.encodedPath)
            assertEquals("task", launchersReq.requestUrl?.queryParameter("purpose"))
            assertEquals("1", launchersReq.requestUrl?.queryParameter("refresh"))
            assertEquals(listOf("claude", "codex"), catalog.launchers.map { it.name })
            assertEquals("claude", catalog.default?.provider)
            assertEquals("sonnet", catalog.default?.model)

            // GET /api/v1/machines/{id}/launchers/{launcher}/models?purpose=assistant&refresh=1 and 404 -> null.
            server.enqueue(MockResponse().setBody(
                """{"agent":"codex","models":[{"id":"gpt-5","name":"GPT-5","efforts":["low","high"],"default_effort":"high"}]}"""
            ))
            val models = api.launcherModels("studio", "codex", refresh = true)
            val modelsReq = server.takeRequest()
            assertEquals("GET", modelsReq.method)
            assertEquals("/api/v1/machines/studio/launchers/codex/models", modelsReq.requestUrl?.encodedPath)
            assertEquals("assistant", modelsReq.requestUrl?.queryParameter("purpose"))
            assertEquals("1", modelsReq.requestUrl?.queryParameter("refresh"))
            assertEquals("codex", models?.agent)
            assertEquals(listOf("low", "high"), models?.models?.single()?.efforts)

            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"no list"}"""))
            assertNull(api.launcherModels("studio", "codex", refresh = false))
            val missingReq = server.takeRequest()
            assertNull(missingReq.requestUrl?.queryParameter("refresh"))
        }
    }

    @Test fun governanceTaskTrustDirectionNotesAndRepositoriesWireContracts() = runBlocking {
        assertTrue(isCurrentAssistantPath("https://hub.invalid/api/v1/task-trust".toHttpUrl(), "GET"))
        assertTrue(isCurrentAssistantPath("https://hub.invalid/api/v1/task-trust?key=a".toHttpUrl(), "DELETE"))

        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")

            // Task trust list & revoke + 404 unsupported.
            server.enqueue(MockResponse().setBody("""{"kinds":[{"key":"mac|/repo|edit","machine":"mac","cwd":"/repo","readonly":false,"ambiguous":true}]}"""))
            val kinds = api.taskTrust()
            val trustReq = server.takeRequest()
            assertEquals("/api/v1/task-trust", trustReq.requestUrl?.encodedPath)
            assertEquals("work", trustReq.getHeader(ManagerHeader))
            assertEquals(1, kinds.size)
            assertEquals("mac|/repo|edit", kinds.single().key)
            assertTrue(kinds.single().ambiguous)

            server.enqueue(MockResponse().setBody("""{"ok":true}"""))
            api.revokeTaskTrust("mac|/repo|edit")
            val revokeTrust = server.takeRequest()
            assertEquals("DELETE", revokeTrust.method)
            assertEquals("mac|/repo|edit", revokeTrust.requestUrl?.queryParameter("key"))

            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
            assertTrue(runCatching { api.taskTrust() }.exceptionOrNull() is GovernanceUnsupportedException)
            server.takeRequest()

            // Direction leaders + notes save (with explicit null notes_at) + 409 notes_changed conflict.
            server.enqueue(MockResponse().setBody("""{"leaders":[{"id":"dir-1","name":"Platform","project":"infra","ended":false,"notes":"Ship weekly","notes_at":"2026-11-01T10:00:00Z"},{"id":"dir-old","name":"Old","ended":true}]}"""))
            val leaders = api.leaders()
            server.takeRequest()
            assertEquals(2, leaders.size)
            assertEquals("Platform", leaders[0].displayName)
            assertEquals("2026-11-01T10:00:00Z", leaders[0].notesAt)

            server.enqueue(MockResponse().setBody("""{"notes":"New standing note","notes_at":"2026-11-02T11:00:00Z"}"""))
            val savedNote = api.updateDirectionNotes("dir-1", "New standing note", null)
            val noteReq = server.takeRequest()
            assertEquals("PUT", noteReq.method)
            assertEquals("/api/v1/assistant/directions/dir-1/notes", noteReq.requestUrl?.encodedPath)
            val noteBody = JsonCodec.parseToJsonElement(noteReq.body.readUtf8()).jsonObject
            assertEquals("New standing note", noteBody.getValue("notes").jsonPrimitive.content)
            assertTrue(noteBody["notes_at"] is JsonNull)
            assertEquals("2026-11-02T11:00:00Z", savedNote.notesAt)

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"notes_changed","error":"Notes updated elsewhere","notes":"Remote text","notes_at":"2026-11-03T12:00:00Z"}"""))
            val conflict = runCatching { api.updateDirectionNotes("dir-1", "Mine", "2026-11-01T10:00:00Z") }.exceptionOrNull() as DirectionNotesConflictException
            assertEquals("Remote text", conflict.currentNotes)
            assertEquals("2026-11-03T12:00:00Z", conflict.currentNotesAt)
            server.takeRequest()

            // Repositories list, providers (404 fallback), preview, create, update, delete, restore.
            server.enqueue(MockResponse().setBody("""{"manager":"work","catalog_revision":7,"repositories":[{"id":"repo_1","provider":"github","instance_url":"https://github.com","path":"acme/app","canonical_url":"https://github.com/acme/app","name":"App","aliases":["frontend"],"purpose":"Main app","task_workflow":"shared_branch"}]}"""))
            val catalog = api.repositories()
            server.takeRequest()
            assertEquals(7L, catalog.catalogRevision)
            assertEquals("acme/app", catalog.repositories.single().path)
            assertEquals("shared_branch", catalog.repositories.single().taskWorkflow)

            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
            assertEquals(DefaultRepositoryProviders, api.repositoryProviders())
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""{"manager":"work","identity":{"provider":"github","instance_url":"https://github.com","path":"acme/api","canonical_url":"https://github.com/acme/api"}}"""))
            val preview = api.previewRepository("https://github.com/acme/api", "github")
            assertEquals("https://github.com/acme/api", preview.identity.canonicalUrl)
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""{"manager":"work","repository":{"id":"repo_2","provider":"github","instance_url":"https://github.com","path":"acme/api","canonical_url":"https://github.com/acme/api","name":"API"}}"""))
            val created = api.createRepository(RepositoryInput(url = "https://github.com/acme/api", provider = "github", name = "API", aliases = listOf("backend"), purpose = "API service", taskWorkflow = "isolated"))
            val createReq = server.takeRequest()
            assertEquals("POST", createReq.method)
            val createJson = JsonCodec.parseToJsonElement(createReq.body.readUtf8()).jsonObject
            assertEquals("isolated", createJson.getValue("task_workflow").jsonPrimitive.content)
            assertFalse(createJson.containsKey("clone_url"))
            assertEquals("repo_2", created.id)

            server.enqueue(MockResponse().setBody("""{"manager":"work","receipt":"rcpt_abc"}"""))
            val removed = api.deleteRepository("repo_2")
            assertEquals("rcpt_abc", removed.receipt)
            assertEquals("DELETE", server.takeRequest().method)

            server.enqueue(MockResponse().setBody("""{"manager":"work","repository":{"id":"repo_2","provider":"github","instance_url":"https://github.com","path":"acme/api","canonical_url":"https://github.com/acme/api","name":"API"}}"""))
            val restored = api.restoreRepository("repo_2", "rcpt_abc")
            val restoreReq = server.takeRequest()
            assertEquals("/api/v1/assistant/repositories/repo_2/restore", restoreReq.requestUrl?.encodedPath)
            assertEquals("""{"receipt":"rcpt_abc"}""", restoreReq.body.readUtf8())
            assertEquals("repo_2", restored.id)
        }
    }

    @Test fun scheduledTaskSkipNextPostsDeletesAndDegradesGracefully(): Unit = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            val due = "2099-01-01T13:23:00.123456789+08:00"
            val token = "tok+1/abc"

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t1","repeat":"daily","time":"09:00","enabled":true,"skip_next_at":"$due","skip_next_token":"$token"}}""",
            ))
            val skipped = api.skipNextTask("t1", due)
            val post = server.takeRequest()
            assertEquals("POST", post.method)
            assertEquals("/api/v1/assistant/tasks/t1/skip-next", post.requestUrl?.encodedPath)
            assertEquals("work", post.requestUrl?.queryParameter("manager"))
            assertEquals(due, JsonCodec.parseToJsonElement(post.body.readUtf8()).jsonObject.getValue("at").jsonPrimitive.content)
            assertEquals(due, skipped.skipNextAt)
            assertEquals(token, skipped.skipNextToken)

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t1","repeat":"daily","time":"09:00","enabled":true,"can_skip_next":true,"next_run":"$due"}}""",
            ))
            val restored = api.clearSkipNextTask("t1", due, token)
            val delete = server.takeRequest()
            assertEquals("DELETE", delete.method)
            assertEquals("/api/v1/assistant/tasks/t1/skip-next", delete.requestUrl?.encodedPath)
            assertEquals(due, delete.requestUrl?.queryParameter("at"))
            assertEquals(token, delete.requestUrl?.queryParameter("token"))
            assertEquals("work", delete.requestUrl?.queryParameter("manager"))
            assertNull(restored.skipNextAt)
            assertTrue(restored.canSkipNext)

            // Older hubs returning 404, 405, or 501 degrade to ScheduleSkipUnsupportedException.
            for (status in listOf(404, 405, 501)) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"unsupported"}"""))
                assertTrue(
                    "POST $status should map to ScheduleSkipUnsupportedException",
                    runCatching { api.skipNextTask("t1", due) }.exceptionOrNull() is ScheduleSkipUnsupportedException,
                )
                server.takeRequest()

                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"unsupported"}"""))
                assertTrue(
                    "DELETE $status should map to ScheduleSkipUnsupportedException",
                    runCatching { api.clearSkipNextTask("t1", due, token) }.exceptionOrNull() is ScheduleSkipUnsupportedException,
                )
                server.takeRequest()
            }

            // 409 schedule_skip_changed maps to ScheduleSkipConflictException.
            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"schedule_skip_changed","error":"Schedule changed"}"""))
            assertTrue(runCatching { api.skipNextTask("t1", due) }.exceptionOrNull() is ScheduleSkipConflictException)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"schedule_skip_changed","error":"Schedule changed"}"""))
            assertTrue(runCatching { api.clearSkipNextTask("t1", due, token) }.exceptionOrNull() is ScheduleSkipConflictException)
            server.takeRequest()

            // Server 503 remains a HubFailure.
            server.enqueue(MockResponse().setResponseCode(503).setBody("""{"error":"storage unavailable"}"""))
            val failure = runCatching { api.skipNextTask("t1", due) }.exceptionOrNull() as HubFailure
            assertEquals(503, failure.status)
            server.takeRequest()
        }
    }

    @Test fun scheduledTaskContinuitySaveSendsSparsePayloadAndClearsStateText(): Unit = runBlocking {
        MockWebServer().use { server ->
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t1","repeat":"daily","time":"09:00","enabled":true,"fresh_each_run":true,"state_note":{"text":"cursor=1","revision":1,"updated_at":"2099-01-01T00:00:00Z"}}}""",
            ))
            val created = api.saveTask(
                ScheduledTask(
                    title = "Patrol",
                    prompt = "Check queue",
                    repeats = ScheduledTask.DAILY,
                    time = "09:00",
                    enabled = true,
                    freshEachRun = true,
                    stateText = "cursor=1",
                ),
            )
            val createBody = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertEquals(true, createBody["fresh_each_run"]?.jsonPrimitive?.boolean)
            assertEquals("cursor=1", createBody["state_text"]?.jsonPrimitive?.content)
            assertFalse(createBody.containsKey("state_revision"))
            assertFalse(createBody.containsKey("state_note"))
            assertEquals("cursor=1", created.stateNote?.text)
            assertEquals(1L, created.stateNote?.revision)

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t1","repeat":"daily","time":"09:00","enabled":true,"fresh_each_run":false,"state_note":{"text":"","revision":2,"updated_at":"2099-01-01T01:00:00Z"}}}""",
            ))
            api.saveTask(created.copy(freshEachRun = false, stateText = "", stateRevision = 1L))
            val clearBody = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertEquals(false, clearBody["fresh_each_run"]?.jsonPrimitive?.boolean)
            assertEquals("", clearBody["state_text"]?.jsonPrimitive?.content)
            assertEquals("1", clearBody["state_revision"]?.jsonPrimitive?.content)
            assertFalse(clearBody.containsKey("state_note"))

            server.enqueue(MockResponse().setBody(
                """{"task":{"id":"t1","repeat":"daily","time":"09:00","enabled":true}}""",
            ))
            api.saveTask(created.copy(freshEachRun = null, stateText = null, stateRevision = null))
            val sparseBody = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertFalse(sparseBody.containsKey("fresh_each_run"))
            assertFalse(sparseBody.containsKey("state_text"))
            assertFalse(sparseBody.containsKey("state_revision"))
            assertFalse(sparseBody.containsKey("state_note"))
        }
    }

    @Test fun conversationProjectReadsSuggestionsBindsUnbindsEncodesPathAndDegradesSafely(): Unit = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { current }
                .forManager("work")
            val encodedSession = SessionKey("hub", "chat/1 c")

            // GET unbound conversation with suggestions; path segment is percent-encoded and manager is forwarded.
            server.enqueue(MockResponse().setBody(
                """{"conversation_id":"chat/1 c","machine_id":"mac","project":"","suggestions":[{"project":"release","name":"Release train"},{"project":"weather","name":"Weather app"}]}""",
            ))
            val suggested = api.conversationProject(encodedSession)
            assertEquals(
                ConversationProject(
                    conversationId = "chat/1 c",
                    machineId = "mac",
                    project = "",
                    name = "",
                    suggestions = listOf(
                        ConversationProjectSuggestion("release", "Release train"),
                        ConversationProjectSuggestion("weather", "Weather app"),
                    ),
                ),
                suggested,
            )
            val getReq = server.takeRequest()
            assertEquals("GET", getReq.method)
            assertEquals("/api/v1/assistant/conversations/chat%2F1%20c/project", getReq.requestUrl?.encodedPath)
            assertEquals("work", getReq.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", getReq.getHeader(ManagerHeader))

            // PUT bind sends {"project":"release"} and decodes the bound view.
            server.enqueue(MockResponse().setBody(
                """{"conversation_id":"chat/1 c","machine_id":"mac","project":"release","name":"Release train"}""",
            ))
            val bound = api.setConversationProject(encodedSession, "release")
            assertEquals(ConversationProject("chat/1 c", "mac", "release", "Release train"), bound)
            val bindReq = server.takeRequest()
            assertEquals("PUT", bindReq.method)
            assertEquals("/api/v1/assistant/conversations/chat%2F1%20c/project", bindReq.requestUrl?.encodedPath)
            assertEquals("work", bindReq.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", bindReq.getHeader(ManagerHeader))
            assertEquals("""{"project":"release"}""", bindReq.body.readUtf8())

            // PUT unbind sends {"project":""}.
            server.enqueue(MockResponse().setBody("""{"conversation_id":"chat/1 c","project":""}"""))
            val unbound = api.setConversationProject(encodedSession, "")
            assertEquals("", unbound.project)
            val unbindReq = server.takeRequest()
            assertEquals("PUT", unbindReq.method)
            assertEquals("""{"project":""}""", unbindReq.body.readUtf8())

            // Older hubs returning 404 / 405 / 501 degrade safely to null on GET.
            for (status in listOf(404, 405, 501)) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":"not supported"}"""))
                assertNull("GET status $status should degrade to null", api.conversationProject(encodedSession))
                server.takeRequest()
            }

            // Server rejections (400 / 403 / 404 / 409) preserve the hub's error message.
            for ((status, msg) in listOf(
                400 to "no knowledge-base project \"missing\"",
                403 to "Full access required",
                404 to "Conversation not found",
                409 to "Conversation project conflict",
            )) {
                server.enqueue(MockResponse().setResponseCode(status).setBody("""{"error":${JsonPrimitive(msg)}}"""))
                val failure = runCatching { api.setConversationProject(encodedSession, "missing") }.exceptionOrNull() as HubFailure
                assertEquals(status, failure.status)
                assertEquals(msg, failure.message)
                server.takeRequest()
            }

            // GET 403 / 503 are real errors, not older-hub degradation.
            server.enqueue(MockResponse().setResponseCode(403).setBody("""{"code":"forbidden","error":"Full access required"}"""))
            val forbidden = runCatching { api.conversationProject(encodedSession) }.exceptionOrNull() as HubFailure
            assertEquals(403, forbidden.status)
            assertEquals("Full access required", forbidden.message)
            server.takeRequest()

            // Stale pairing guard stops requests before sending.
            current = false
            assertTrue(runCatching { api.conversationProject(encodedSession) }.exceptionOrNull() is CancellationException)
            assertTrue(runCatching { api.setConversationProject(encodedSession, "release") }.exceptionOrNull() is CancellationException)
            assertEquals(11, server.requestCount)
        }
    }

    @Test fun directionClearEncodesWireContractAndDecodesReceiptsAndRefusals() = runBlocking {
        MockWebServer().use { server ->
            var current = true
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()) { current }.forManager("work")
            val session = SessionKey("mac-1", "dir/1 c")

            // GET /segments decodes direction_clear alongside epoch.
            server.enqueue(MockResponse().setBody("""{"enabled":true,"epoch":4,"supervision_required":false,"direction_clear":true}"""))
            val state = api.conversationSwitchState(session)
            assertEquals(ConversationSwitchState(enabled = true, epoch = 4, supervisionRequired = false, directionClear = true), state)
            val segReq = server.takeRequest()
            assertEquals("/api/v1/assistant/conversations/dir%2F1%20c/segments", segReq.requestUrl?.encodedPath)
            assertEquals("mac-1", segReq.requestUrl?.queryParameter("machine_id"))
            assertEquals("work", segReq.requestUrl?.queryParameter(ManagerQuery))

            // 200 accepted receipt omits confirmation_token when null.
            server.enqueue(MockResponse().setResponseCode(200).setBody(
                """{"operation_id":"op-1","epoch":5,"phase":"accepted","history":"hist-2","clear_floor_seq":12,"clear_floor_at":"2026-12-30T10:00:00Z"}""",
            ))
            val accepted = api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-1", expectedEpoch = 4))
            assertEquals(
                DirectionClearAnswer.Receipt(
                    200,
                    DirectionClearReceipt(
                        operationId = "op-1",
                        epoch = 5,
                        phase = DirectionClearPhase.Accepted,
                        history = "hist-2",
                        clearFloorAt = "2026-12-30T10:00:00Z",
                        clearFloorSeq = 12,
                    ),
                ),
                accepted,
            )
            val req200 = server.takeRequest()
            assertEquals("POST", req200.method)
            assertEquals("/api/v1/assistant/conversations/dir%2F1%20c/clear", req200.requestUrl?.encodedPath)
            assertEquals("work", req200.requestUrl?.queryParameter(ManagerQuery))
            assertEquals("work", req200.getHeader(ManagerHeader))
            val body200 = JsonCodec.parseToJsonElement(req200.body.readUtf8()).jsonObject
            assertEquals("mac-1", body200.getValue("machine_id").jsonPrimitive.content)
            assertEquals("op-1", body200.getValue("operation_id").jsonPrimitive.content)
            assertEquals(4L, body200.getValue("expected_epoch").jsonPrimitive.long)
            assertFalse(body200.containsKey("confirmation_token"))

            // 202 in-progress receipt.
            server.enqueue(MockResponse().setResponseCode(202).setBody("""{"operation_id":"op-2","epoch":4,"phase":"preparing"}"""))
            val inProgress = api.clearDirection(
                session,
                DirectionClearRequest(machineId = "mac-1", operationId = "op-2", expectedEpoch = 4, confirmationToken = "tok-1"),
            )
            assertEquals(
                DirectionClearAnswer.Receipt(
                    202,
                    DirectionClearReceipt(operationId = "op-2", epoch = 4, phase = DirectionClearPhase.Preparing),
                ),
                inProgress,
            )
            val body202 = JsonCodec.parseToJsonElement(server.takeRequest().body.readUtf8()).jsonObject
            assertEquals("tok-1", body202.getValue("confirmation_token").jsonPrimitive.content)

            // 409 confirmation_required refusal preserves typed code, state, and confirmation_token.
            server.enqueue(MockResponse().setResponseCode(409).setBody(
                """{"operation_id":"op-3","epoch":4,"code":"segment_confirmation_required","message":"Active turn must be confirmed","confirmation_token":"tok-abc","state":{"status":"working","turn_id":"turn-1234567890ab","expires_at":"2026-12-30T10:05:00Z","reason":"segment_turn_changed"}}""",
            ))
            val refused = api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-3", expectedEpoch = 4))
            assertEquals(
                DirectionClearAnswer.Refused(
                    DirectionClearRefusal(
                        operationId = "op-3",
                        epoch = 4,
                        code = DirectionClearRefusalCode.ConfirmationRequired,
                        message = "Active turn must be confirmed",
                        state = DirectionClearTurn(
                            status = DirectionClearTurnStatus.Working,
                            turnId = "turn-1234567890ab",
                            expiresAt = "2026-12-30T10:05:00Z",
                            reason = DirectionClearTurnReason.TurnChanged,
                        ),
                        confirmationToken = "tok-abc",
                    ),
                ),
                refused,
            )
            server.takeRequest()

            // Unknown phase and refusal code from a newer hub decode to explicit Unknown variants.
            server.enqueue(MockResponse().setResponseCode(202).setBody("""{"operation_id":"op-3b","epoch":4,"phase":"draining"}"""))
            val futurePhase = api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-3b", expectedEpoch = 4))
            assertEquals(
                DirectionClearAnswer.Receipt(
                    202,
                    DirectionClearReceipt(operationId = "op-3b", epoch = 4, phase = DirectionClearPhase.Unknown("draining")),
                ),
                futurePhase,
            )
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(409).setBody(
                """{"operation_id":"op-3c","epoch":4,"code":"segment_clear_future","message":"Future refusal","state":{"status":"warming","reason":"future_reason"}}""",
            ))
            val futureRefusal = api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-3c", expectedEpoch = 4))
            assertEquals(
                DirectionClearAnswer.Refused(
                    DirectionClearRefusal(
                        operationId = "op-3c",
                        epoch = 4,
                        code = DirectionClearRefusalCode.Unknown("segment_clear_future"),
                        message = "Future refusal",
                        state = DirectionClearTurn(
                            status = DirectionClearTurnStatus.Unknown("warming"),
                            reason = DirectionClearTurnReason.Unknown("future_reason"),
                        ),
                    ),
                ),
                futureRefusal,
            )
            server.takeRequest()

            // 503 throws HubFailure.
            server.enqueue(MockResponse().setResponseCode(503).setBody("""{"error":"hub restarting"}"""))
            val failure = runCatching {
                api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-4", expectedEpoch = 4))
            }.exceptionOrNull() as HubFailure
            assertEquals(503, failure.status)
            server.takeRequest()

            // Stale pairing guard stops requests before sending.
            current = false
            assertTrue(
                runCatching {
                    api.clearDirection(session, DirectionClearRequest(machineId = "mac-1", operationId = "op-5", expectedEpoch = 4))
                }.exceptionOrNull() is CancellationException,
            )
            assertEquals(7, server.requestCount)
        }
    }
}
