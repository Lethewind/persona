package persona.android.di

import androidx.test.core.app.ApplicationProvider
import java.lang.reflect.Proxy
import java.security.Security
import persona.android.PersonaApp
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.data.StoredScope
import persona.core.data.addPairedHub
import persona.core.hub.HeartbeatPolicy
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HttpAgentCreationService
import persona.feature.agents.AgentsDraftSource
import persona.feature.agents.AgentsOperationsBindings
import persona.feature.agents.AgentsWiringState
import persona.feature.chat.ChatAppBindings
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/** Hub groups in the app layer (docs/android/android.md "Multiple hubs"): ids between a group and the merged lists, and routing. */
class GroupRoutingTest {
    private val primary = GroupNames(null)
    private val other = GroupNames("g0a1b2c3d")

    @Test fun thePrimaryGroupPassesEverythingThroughUnchanged() {
        val machine = Machine("macbook", "")
        val session = Session("macbook", "s1")
        val event = ItemsEvent("macbook", "s1")
        assertSame(machine, primary.machine(machine))
        assertSame(session, primary.session(session))
        assertSame(event, primary.event(event))
        val snapshot = HubPreferencesSnapshot(HubPreferenceSet(listOf("macbook/w1"), listOf("macbook/s1")))
        assertSame(snapshot, primary.preferences(snapshot))
        assertTrue(primary.owns("macbook"))
        assertFalse(primary.owns("macbook~g0a1b2c3d"))
    }

    @Test fun cronPreviewStartGrantAndStartServiceTierRouteThroughGroupTranslation() = runBlocking {
        var capturedCron = ""
        var capturedGrant: Pair<String, String?>? = null
        val source = object : AssistantManagement {
            override suspend fun warm() {}
            override suspend fun endConversation(session: SessionKey) {}
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask) = task
            override suspend fun deleteTask(id: String) {}
            override suspend fun runTask(id: String) = SessionKey("mac", "r1")
            override suspend fun freshTask(id: String) = ScheduledTask(id = id)
            override suspend fun previewCron(expression: String): CronPreview {
                capturedCron = expression
                return CronPreview(cron = expression, text = "Every day", timezone = "UTC")
            }
            override suspend fun revokeTaskStartGrant(id: String, kind: String?): ScheduledTask {
                capturedGrant = id to kind
                return ScheduledTask(id = id, machineId = "mac", runMachineId = "mac")
            }
            override suspend fun runs(): List<Run> = listOf(
                Run(
                    id = "r_origin",
                    status = "failed",
                    phase = "unconfirmed",
                    deliveryUnknown = true,
                    machineId = "",
                    originMachineId = "mac",
                    originSessionId = "src-1",
                    execution = TaskExecution(machineId = "mac", launcher = "claude"),
                ),
            )
            override suspend fun notes() = AssistantNotes(machineId = "mac")
            override suspend fun setNotes(text: String) {}
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) {}
            override suspend fun deleteMemory(name: String) {}
        }
        val grouped = source.inGroup(other)
        val preview = grouped.previewCron("0 9 * * *")
        assertEquals("0 9 * * *", capturedCron)
        assertEquals("Every day", preview.text)
        val revoked = grouped.revokeTaskStartGrant("t1", "mac|/repo|edit")
        assertEquals("t1" to "mac|/repo|edit", capturedGrant)
        assertEquals("mac~g0a1b2c3d", revoked.machineId)
        assertEquals("mac~g0a1b2c3d", revoked.runMachineId)
        val translatedRun = grouped.runs().single()
        assertNull(translatedRun.machineId)
        assertEquals("mac~g0a1b2c3d", translatedRun.originMachineId)
        assertEquals("mac~g0a1b2c3d", translatedRun.execution?.machineId)

        var capturedTier: String? = null
        val convoSource = object : AssistantConversations {
            override val assistant = MutableStateFlow(AssistantSnapshot())
            override val pinned = MutableStateFlow(emptySet<SessionKey>())
            override suspend fun refresh() {}
            override suspend fun startConversation() = SessionKey("mac", "c0")
            override suspend fun startConversation(pick: ModelPick, serviceTier: String?): SessionKey {
                capturedTier = serviceTier
                return SessionKey("mac", "c-fast")
            }
        }
        val groupedConvo = convoSource.inGroup(other, CoroutineScope(SupervisorJob() + Dispatchers.Unconfined))
        val started = groupedConvo.startConversation(ModelPick("codex", "gpt-5.4"), "priority")
        assertEquals("priority", capturedTier)
        assertEquals(SessionKey("mac~g0a1b2c3d", "c-fast"), started)
    }

    @Test fun anotherGroupsIdsCarryItsSuffixUpAndLoseItDown() {
        assertEquals(Machine("macbook~g0a1b2c3d", "macbook"), other.machine(Machine("macbook", "")))
        assertEquals("macbook~g0a1b2c3d", other.session(Session("macbook", "s1")).key.machineId)
        val interaction = other.interaction(Interaction("i1", "macbook", "s1"))
        assertEquals(SessionKey("macbook~g0a1b2c3d", "s1"), interaction.sessionKey)
        // Two hubs can use the same interaction id: other groups' ids carry the suffix, and answering strips it.
        assertEquals("i1~g0a1b2c3d", interaction.id)
        assertEquals("i1~g0a1b2c3d", (other.event(InteractionResolvedEvent("i1")) as InteractionResolvedEvent).id)
        assertEquals("i1~g0a1b2c3d", (other.event(InteractionReansweredEvent("i1")) as InteractionReansweredEvent).id)
        assertEquals("i1~g0a1b2c3d", (other.event(NotifyEvent("interaction", "m", "s", interactionId = "i1")) as NotifyEvent).interactionId)
        // So are alert ids (#5614): the same id from two hubs replaces nothing on the other's.
        assertEquals("p1~g0a1b2c3d", (other.event(NotifyEvent("alert", "", "", id = "p1")) as NotifyEvent).id)
        assertEquals("i1", GroupKeys.raw(interaction.id))
        assertEquals(Interaction("i1", "macbook", "s1"), other.rawInteraction(interaction))
        assertSame(interaction, primary.rawInteraction(interaction))
        val events: List<ServerEvent> = listOf(ItemsEvent("m", "s"), SessionsEvent("m", listOf(Session("m", "s"))),
            MachinesEvent(listOf(Machine("m"))), RevsEvent("m"), InteractionEvent(Interaction("i", "m", "s")),
            NotifyEvent("done", "m", "s"), DeltaEvent("m", "s"), ScreenEvent("m", "s"), HookEvent("m", "s"),
            TerminalEvent("m", "s"), TerminalControlEvent("m", "s", "active"), ErrorEvent("m", "s"))
        events.map(other::event).forEach { translated -> assertTrue("$translated", translated.toString().contains("m~g0a1b2c3d")) }
        // Events without machine ids are left alone.
        val lark = LarkEvent(listOf("f"))
        assertSame(lark, other.event(lark))
        val preferences = other.preferences(HubPreferencesSnapshot(
            HubPreferenceSet(listOf("m/w"), listOf("m/s"), setOf("m/s")), seen = mapOf("m/s" to "v")))
        assertEquals(listOf("m~g0a1b2c3d/w"), preferences.pins.spaces)
        assertEquals(setOf("m~g0a1b2c3d/s"), preferences.pins.allowed)
        assertEquals(mapOf("m~g0a1b2c3d/s" to "v"), preferences.seen)
        assertEquals(SessionKey("m", "s"), other.raw(SessionKey("m~g0a1b2c3d", "s")))
    }

    @Test fun chatActionsInGroupStripsMachineSuffixOnRewindAndSendEditedMessage() = runBlocking<Unit> {
        var rewindSession: Session? = null
        var editedSession: Session? = null
        var editedGroupId: String? = null
        val source = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult {
                rewindSession = session
                return RewindResult(branchGroupId = "bg_1")
            }
            override suspend fun sendEditedMessage(
                session: Session,
                text: String,
                clientMessageId: String,
                editGroupId: String?,
                reuseImagesFromItemId: String?,
                clearDraft: String?,
            ) {
                editedSession = session
                editedGroupId = editGroupId
            }
        }
        val wrapped = source.inGroup(other)
        val merged = Session("macbook~g0a1b2c3d", "conv-main")
        val target = RewindTarget("hello", occurrence = 1, promptsAfter = 0, targetItemId = "u1#0", expectedHistory = "h1", reason = RewindReason.Edit)
        assertEquals(RewindResult(branchGroupId = "bg_1"), wrapped.rewind(merged, target, RewindRestore.Conversation))
        assertEquals("macbook", rewindSession?.machineId)
        wrapped.sendEditedMessage(merged, "updated", "op-1", "bg_1", "u1#0", null)
        assertEquals("macbook", editedSession?.machineId)
        assertEquals("bg_1", editedGroupId)
    }

    @Test fun inboxRecordAndSnapshotInGroupTranslateLinkedTaskLeaderAndHandlingMachines() {
        val rawRecord = persona.core.inbox.InboxRecord(
            item = persona.core.domain.inbox.InboxItem("item-1"),
            agent = persona.core.inbox.InboxAgent("running", "", "", "", machineId = "mac-a", sessionId = "s-agent"),
            event = InboxEventFields(
                handling = InboxHandling(state = "looking", machineId = "mac-h", sessionId = "s-handling"),
                chain = listOf(
                    InboxChainEntry(
                        id = "c1",
                        kind = "handling",
                        link = InboxChainLink(type = "session", machineId = "mac-c", sessionId = "s-chain"),
                    ),
                    InboxChainEntry(
                        id = "c2",
                        kind = "received",
                        link = InboxChainLink(type = "source", url = "https://example.invalid/pr/1"),
                    ),
                ),
                linkedTasks = listOf(
                    InboxLinkedTask(
                        id = "t-1",
                        title = "Ship",
                        leaderMachineId = "mac-leader",
                        leaderSessionId = "s-leader",
                    ),
                    InboxLinkedTask(
                        id = "t-2",
                        title = "No leader",
                        leaderMachineId = null,
                    ),
                ),
            ),
        )

        // Primary (plain) group passes record and snapshot through unchanged.
        assertSame(rawRecord, rawRecord.inGroup(primary))
        val rawSnapshot = persona.core.inbox.InboxSnapshot(records = listOf(rawRecord))
        assertSame(rawSnapshot, rawSnapshot.inGroup(primary))

        // Secondary group namespaces agent, handling, session chain link, and linkedTasks[].leaderMachineId.
        val translated = rawRecord.inGroup(other)
        assertEquals("mac-a~g0a1b2c3d", translated.agent?.machineId)
        assertEquals("mac-h~g0a1b2c3d", translated.event.handling?.machineId)
        assertEquals("mac-c~g0a1b2c3d", translated.event.chain[0].link?.machineId)
        assertNull(translated.event.chain[1].link?.machineId)
        assertEquals("mac-leader~g0a1b2c3d", translated.event.linkedTasks[0].leaderMachineId)
        assertEquals("s-leader", translated.event.linkedTasks[0].leaderSessionId)
        assertNull(translated.event.linkedTasks[1].leaderMachineId)
        assertEquals(translated, rawSnapshot.inGroup(other).records.single())
    }

    @Test fun receiptEventsAndMainSendersKeepTheirHubNamespaceWithoutChangingOperationIds() = runBlocking<Unit> {
        val at = java.time.Instant.parse("2026-11-12T10:00:00.123456789Z")
        val event = MessageSendStateEvent("m", "s", "same-operation", "processing", at.toString())
        assertSame(event, primary.event(event))
        val translated = other.event(event) as MessageSendStateEvent
        assertEquals("m~g0a1b2c3d", translated.machineId)
        assertEquals(event.clientMessageId, translated.clientMessageId)
        assertEquals(event.at, translated.at)
        val receipts = MutableStateFlow(listOf(MessageSendReceipt(SessionKey("m", "s"), "same-operation", "processing", at)))
        val source = object : MainConversationSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override val sendReceipts = receipts
            override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        }
        val scope = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.SupervisorJob() + kotlinx.coroutines.Dispatchers.Unconfined)
        try {
            val wrapped = source.inGroup(other, scope)
            assertEquals(SessionKey("m~g0a1b2c3d", "s"), wrapped.sendReceipts.value.single().session)
            assertEquals("same-operation", wrapped.sendReceipts.value.single().clientMessageId)
            assertNotEquals(source.sendReceipts.value.single().session, wrapped.sendReceipts.value.single().session)
            receipts.value = emptyList()
            assertTrue(wrapped.sendReceipts.value.isEmpty())
        } finally { scope.coroutineContext[kotlinx.coroutines.Job]?.cancel() }
    }

    @Test fun assistantOutsideTargetsUseTheirGroupsMergedMachineIds() = runBlocking<Unit> {
        val snapshot = AssistantSnapshot(
            directionTree = DirectionTree(listOf(Direction("dir-tree", external = ExternalDirection("work", "tree-agent")))),
            externalDirections = mapOf("dir-fallback" to ExternalDirection("work", "fallback-agent")),
        )
        val source = object : AssistantConversations {
            override val assistant = MutableStateFlow(snapshot)
            override val pinned = MutableStateFlow(emptySet<SessionKey>())
            override suspend fun refresh() = Unit
            override suspend fun startConversation() = SessionKey("work", "main")
        }
        val scope = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.SupervisorJob() + kotlinx.coroutines.Dispatchers.Unconfined)
        try {
            val translated = source.inGroup(other, scope).assistant.value
            assertEquals(SessionKey("work~g0a1b2c3d", "tree-agent"), translated.directionTree?.direction("dir-tree")?.external?.target)
            assertEquals(SessionKey("work~g0a1b2c3d", "fallback-agent"), translated.externalDirections["dir-fallback"]?.target)
            assertEquals(listOf("dir-tree"), translated.directionTree?.ids)
        } finally { scope.coroutineContext[kotlinx.coroutines.Job]?.cancel() }
    }

    @Test fun anotherGroupsFilesReachItsMachineByThePlainId() = runBlocking<Unit> {
        val calls = mutableListOf<String>()
        val files = object : SessionFiles {
            override suspend fun directory(machineId: String, cwd: String, path: String) = error("unused")
            override suspend fun file(machineId: String, cwd: String, path: String) = error("unused")
            override suspend fun status(machineId: String, cwd: String) = error("unused")
            override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean) = error("unused")
            override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int) = error("unused")
            override suspend fun show(machineId: String, cwd: String, hash: String) = error("unused")
            override suspend fun stat(machineId: String, cwd: String, paths: List<String>): SessionPathStats {
                calls += "stat $machineId"; return SessionPathStats()
            }
            override suspend fun download(machineId: String, cwd: String, path: String, into: java.io.File): Long {
                calls += "download $machineId $path"; return 3
            }
            override suspend fun thumbnail(machineId: String, cwd: String, path: String, size: Int): ByteArray? {
                calls += "thumbnail $machineId $path $size"; return byteArrayOf(1)
            }
            override suspend fun convertToPdf(machineId: String, cwd: String, path: String): SessionConvertedFile {
                calls += "convert $machineId $path"; return SessionConvertedFile("/cache/a.pdf")
            }
            override suspend fun filePreview(machineId: String, cwd: String, path: String): SessionFileContent {
                calls += "preview $machineId $path"; return SessionFileContent(path, path, stream = true)
            }
            override suspend fun boundedFile(machineId: String, cwd: String, path: String,
                budget: persona.core.contracts.api.InlineFileBudget, preview: Boolean): SessionFileContent {
                calls += "$machineId $cwd $path ${budget.maxBytes} $preview"
                return SessionFileContent(path, path)
            }
        }
        // The methods with a default implementation are the ones a hand-written forwarder can silently drop.
        val wrapped = files.inGroup(other)
        assertEquals(3L, wrapped.download("macbook~g0a1b2c3d", "/w", "a.mp3", java.io.File("unused")))
        wrapped.stat("macbook~g0a1b2c3d", "/w", listOf("a"))
        wrapped.thumbnail("macbook~g0a1b2c3d", "/w", "a.pdf", 256)
        assertEquals("/cache/a.pdf", wrapped.convertToPdf("macbook~g0a1b2c3d", "/w", "a.docx").path)
        assertTrue(wrapped.filePreview("macbook~g0a1b2c3d", "/w", "a.mp4").stream)
        assertEquals(listOf("download macbook a.mp3", "stat macbook", "thumbnail macbook a.pdf 256", "convert macbook a.docx", "preview macbook a.mp4"), calls)
        val routed = routedFiles { wrapped }
        routed.boundedFile("macbook~g0a1b2c3d", "/w", "a.xlsx", persona.core.contracts.api.InlineFileBudget(12), true)
        assertEquals("macbook /w a.xlsx 12 true", calls.last())
    }

    /** Both wrappers forward the file changes supported by the hub. */
    private class EditingFiles(val calls: MutableList<String>) : SessionFiles {
        override suspend fun directory(machineId: String, cwd: String, path: String) = error("unused")
        override suspend fun file(machineId: String, cwd: String, path: String) = error("unused")
        override suspend fun status(machineId: String, cwd: String) = error("unused")
        override suspend fun diff(machineId: String, cwd: String, path: String, staged: Boolean) = error("unused")
        override suspend fun log(machineId: String, cwd: String, skip: Int, limit: Int) = error("unused")
        override suspend fun show(machineId: String, cwd: String, hash: String) = error("unused")
        override fun editsFiles(machineId: String) = true.also { calls += "edits $machineId" }
        override suspend fun rename(machineId: String, cwd: String, path: String, name: String) = "~/b".also { calls += "rename $machineId $path $name" }
        override suspend fun move(machineId: String, cwd: String, path: String, directory: String, conflict: SessionMoveConflictPolicy?) =
            SessionMovedFile(path, "$directory/a").also { calls += "move $machineId $cwd $path $directory $conflict" }
        override suspend fun trash(machineId: String, cwd: String, paths: List<String>) =
            listOf(SessionTrashedFile(paths.single(), "t1")).also { calls += "trash $machineId ${paths.single()}" }
        override suspend fun restore(machineId: String, trashIds: List<String>) = listOf("~/a").also { calls += "restore $machineId ${trashIds.single()}" }
    }

    private suspend fun SessionFiles.editAll(machineId: String) {
        assertTrue(editsFiles(machineId))
        assertEquals("~/b", rename(machineId, "/w", "~/a", "b"))
        assertEquals(SessionMovedFile("~/a", "~/folder/a"), move(machineId, "/w", "~/a", "~/folder", SessionMoveConflictPolicy.KeepBoth))
        assertEquals(listOf("t1"), trash(machineId, "/w", listOf("~/a")).map { it.trashId })
        assertEquals(listOf("~/a"), restore(machineId, listOf("t1")))
    }

    @Test fun anotherGroupsFileEditsReachItsMachineByThePlainId() = runBlocking<Unit> {
        val calls = mutableListOf<String>()
        EditingFiles(calls).inGroup(other).editAll("macbook~g0a1b2c3d")
        assertEquals(listOf("edits macbook", "rename macbook ~/a b", "move macbook /w ~/a ~/folder KeepBoth", "trash macbook ~/a", "restore macbook t1"), calls)
    }

    @Test fun assistantManagementInGroupForwardsGovernanceAndRepositoryRoutes() = runBlocking<Unit> {
        val calls = mutableListOf<String>()
        val source = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask) = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String) = SessionKey("mac", "s1")
            override suspend fun freshTask(id: String) = ScheduledTask(id = id)
            override suspend fun runs(): List<Run> = emptyList()
            override suspend fun notes() = AssistantNotes()
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun deleteMemory(name: String) = Unit
            override suspend fun taskTrust(): List<TaskTrustKind> {
                calls += "trust"
                return listOf(TaskTrustKind(key = "mac|/repo|edit", machine = "mac", cwd = "/repo"))
            }
            override suspend fun revokeTaskTrust(key: String) { calls += "revokeTrust:$key" }
            override suspend fun leaders(): List<DirectionLeader> {
                calls += "leaders"
                return listOf(DirectionLeader(id = "d1", name = "Core"))
            }
            override suspend fun updateDirectionNotes(id: String, notes: String, notesAt: String?): DirectionNotesResult {
                calls += "notes:$id"
                return DirectionNotesResult(notes = notes, notesAt = "2026-11-02T00:00:00Z")
            }
            override suspend fun repositories(): RepositoryCatalog {
                calls += "repos"
                return RepositoryCatalog(manager = "assistant", catalogRevision = 3)
            }
            override suspend fun repositoryProviders(): List<RepositoryProvider> {
                calls += "providers"
                return DefaultRepositoryProviders
            }
            override suspend fun previewRepository(url: String, provider: String): RepositoryPreview {
                calls += "preview:$url"
                return RepositoryPreview(identity = RepositoryIdentity(canonicalUrl = url))
            }
            override suspend fun createRepository(input: RepositoryInput): RepositoryBinding {
                calls += "create:${input.url}"
                return RepositoryBinding(id = "r1", canonicalUrl = input.url)
            }
            override suspend fun updateRepository(id: String, input: RepositoryInput): RepositoryBinding {
                calls += "update:$id"
                return RepositoryBinding(id = id, canonicalUrl = input.url)
            }
            override suspend fun deleteRepository(id: String): RepositoryRemoval {
                calls += "delete:$id"
                return RepositoryRemoval(receipt = "rcpt")
            }
            override suspend fun restoreRepository(id: String, receipt: String): RepositoryBinding {
                calls += "restore:$id:$receipt"
                return RepositoryBinding(id = id)
            }
        }

        val wrapped = source.inGroup(other)
        val trust = wrapped.taskTrust().single()
        assertEquals("mac~g0a1b2c3d", trust.machine)
        assertEquals("mac|/repo|edit", trust.key)
        wrapped.revokeTaskTrust("mac|/repo|edit")
        assertEquals("d1", wrapped.leaders().single().id)
        assertEquals("hi", wrapped.updateDirectionNotes("d1", "hi", null).notes)
        assertEquals(3L, wrapped.repositories().catalogRevision)
        assertEquals(2, wrapped.repositoryProviders().size)
        assertEquals("https://github.com/a/b", wrapped.previewRepository("https://github.com/a/b").identity.canonicalUrl)
        assertEquals("r1", wrapped.createRepository(RepositoryInput("https://github.com/a/b")).id)
        assertEquals("r1", wrapped.updateRepository("r1", RepositoryInput("https://github.com/a/b")).id)
        assertEquals("rcpt", wrapped.deleteRepository("r1").receipt)
        assertEquals("r1", wrapped.restoreRepository("r1", "rcpt").id)
        assertEquals(
            listOf(
                "trust", "revokeTrust:mac|/repo|edit", "leaders", "notes:d1", "repos", "providers",
                "preview:https://github.com/a/b", "create:https://github.com/a/b",
                "update:r1", "delete:r1", "restore:r1:rcpt",
            ),
            calls,
        )
    }

    @Test fun theMergedFilesSendEditsToTheMachinesGroup() = runBlocking<Unit> {
        val home = mutableListOf<String>()
        val work = mutableListOf<String>()
        val homeFiles = EditingFiles(home)
        val workFiles = EditingFiles(work).inGroup(other)
        // As GroupStacks.of: the group a merged id's suffix names, none for a group that is not open.
        val merged = routedFiles { machineId ->
            when (GroupKeys.namespaceOf(machineId)) { null -> homeFiles; "g0a1b2c3d" -> workFiles; else -> null }
        }
        merged.editAll("macbook")
        merged.editAll("studio~g0a1b2c3d")
        assertEquals(listOf("edits macbook", "rename macbook ~/a b", "move macbook /w ~/a ~/folder KeepBoth", "trash macbook ~/a", "restore macbook t1"), home)
        assertEquals(listOf("edits studio", "rename studio ~/a b", "move studio /w ~/a ~/folder KeepBoth", "trash studio ~/a", "restore studio t1"), work)
        // No open group: not offered, and a change fails as offline.
        assertFalse(merged.editsFiles("mini~gffffffff"))
        try { merged.move("mini~gffffffff", "/w", "~/a", "~/folder"); fail("Expected offline") }
        catch (failure: HubFailure) { assertEquals(HubError.NoNetwork, failure.kind) }
    }
    @Test fun keptMessageActionsReachTheirGroupWithPlainSessionIds() = runBlocking<Unit> {
        val calls = mutableListOf<String>()
        val source = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun retryUndelivered(session: Session, messageId: String) {
                calls += "retry ${session.key.path} $messageId"
            }
            override suspend fun deleteUndelivered(session: Session, messageId: String) {
                calls += "delete ${session.key.path} $messageId"
            }
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) {
                calls += "stop-bg ${session.key.path} $messageId"
            }
        }
        val wrapped = source.inGroup(other)
        val merged = Session("macbook~g0a1b2c3d", "conversation")
        wrapped.retryUndelivered(merged, "message")
        wrapped.deleteUndelivered(merged, "message")
        wrapped.stopBackgroundAndSendUndelivered(merged, "message")
        val routed = routedChatActions(lookup = { if (it == merged.machineId) wrapped else null })
        routed.stopBackgroundAndSendUndelivered(merged, "message-2")
        assertEquals(
            listOf(
                "retry macbook/conversation message",
                "delete macbook/conversation message",
                "stop-bg macbook/conversation message",
                "stop-bg macbook/conversation message-2",
            ),
            calls,
        )
    }

    @Test fun continuingAGroupedStartUsesRawIdsAndNamespacesTheReturnedRow() = runBlocking<Unit> {
        var asked: Session? = null
        var answer: String? = null
        val rawReturned = Session("macbook", "kept-session", title = "Kept tab", status = "idle", starting = true)
        val source = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun continueStart(session: Session, choice: String): Session {
                asked = session
                answer = choice
                return rawReturned
            }
        }
        val merged = Session("macbook~g0a1b2c3d", "failed-session", title = "Failed start",
            status = "offline", startError = "Question", startErrorCode = "shell_waiting")

        val returned = source.inGroup(other).continueStart(merged, "y")

        assertEquals(merged.copy(machineId = "macbook"), asked)
        assertEquals("y", answer)
        assertEquals(SessionKey("macbook~g0a1b2c3d", "kept-session"), returned.key)
        assertEquals(rawReturned.copy(machineId = "macbook~g0a1b2c3d"), returned)
        assertSame(source, source.inGroup(primary))
    }


    @Test fun aGroupsDraftsAreStoredWithItsPlainKeys() = runBlocking<Unit> {
        val stored = mutableListOf<DraftKey>()
        val scope = HubScope("hub", "gen")
        val repository = object : DraftRepository {
            override fun observe(key: DraftKey) = flowOf(DraftSnapshot(scope, key, "x"))
            override suspend fun read(key: DraftKey) = DraftSnapshot(scope, key).also { stored += key }
            override suspend fun save(key: DraftKey, text: String, expectedVersion: Long) = DraftSnapshot(scope, key, text).also { stored += key }
        }
        val merged = SessionKey("m~g0a1b2c3d", "s")
        val wrapped = repository.inGroup(other)
        val read = wrapped.read(DraftKey.Chat(merged))
        assertEquals(DraftKey.Chat(SessionKey("m", "s")), stored.single())
        assertEquals(DraftKey.Chat(merged), read.key)
        assertEquals(DraftKey.Chat(merged), wrapped.observe(DraftKey.Chat(merged)).first().key)
        // Keys that are not a chat's pass through.
        assertEquals(DraftKey.Assistant(), wrapped.save(DraftKey.Assistant(), "t", 0).key)
        assertSame(repository, repository.inGroup(primary))
    }

    @Test fun groupedChatLaunchersModelsAndFilesUseTheHubsPlainMachineId() = runBlocking<Unit> {
        MockWebServer().use { server ->
            val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
            try {
                val connection = object : HubConnection {
                    override val state = MutableStateFlow(ConnectionState.Online)
                    override val events = MutableSharedFlow<ServerEvent>()
                    override fun reconnect() = error("unused")
                    override fun send(message: JsonObject) = error("unused")
                }
                val composer = object : ChatComposerService {
                    override val deliveries = MutableStateFlow<Map<String, ComposerDelivery>>(emptyMap())
                    override suspend fun upload(session: SessionKey, name: String, file: java.io.File) = error("unused")
                    override suspend fun interrupt(session: SessionKey) = error("unused")
                    override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean) = error("unused")
                }
                val sender = object : MainConversationSender {
                    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
                    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = error("unused")
                }
                val hub = HubScope("synthetic-hub", "synthetic-generation")
                fun service() = HttpAgentCreationService(hub.path, server.url("/").toString(), "test-token", OkHttpClient())
                var activeService: AgentCreationService? = service()
                val fileCalls = mutableListOf<String>()
                val files = object : SessionFiles {
                    override suspend fun stat(machineId: String, cwd: String, paths: List<String>): SessionPathStats {
                        fileCalls += "stat:$machineId"
                        return SessionPathStats()
                    }
                    override suspend fun file(machineId: String, cwd: String, path: String): SessionFileContent {
                        fileCalls += "file:$machineId"
                        return SessionFileContent(path, "file")
                    }
                    override suspend fun status(machineId: String, cwd: String): SessionGitStatus {
                        fileCalls += "status:$machineId"
                        return SessionGitStatus(true, root = cwd, branch = "main")
                    }
                }
                val bindings = ChatAppBindings(hub, scope, unused(), connection, unused(), composer, unused(), unused(),
                    sender, files = files, worktrees = { activeService })

                assertSame(bindings, bindings.inGroup(primary))
                for (group in listOf(primary, other)) {
                    val provider = requireNotNull(bindings.inGroup(group).worktrees)
                    val previous = requireNotNull(provider())
                    assertSame(previous, provider())
                    activeService = null
                    assertNull(provider())
                    activeService = service()
                    val service = requireNotNull(provider())
                    assertNotSame(previous, service)
                    assertSame(service, provider())
                    val machineId = group.session(Session("machine", "session")).machineId
                    server.enqueue(MockResponse().setBody("""{"agent":"claude","models":[{"id":"test-model"}]}"""))
                    server.enqueue(MockResponse().setBody("""{"launchers":[{"name":"claude"}]}"""))

                    assertEquals("test-model", service.launcherModels(machineId, "claude")?.models?.single()?.id)
                    assertEquals("/api/v1/machines/machine/launchers/claude/models", server.takeRequest(5, java.util.concurrent.TimeUnit.SECONDS)?.path)
                    assertEquals("claude", service.launchers(machineId).single().name)
                    assertEquals("/api/v1/machines/machine/launchers", server.takeRequest(5, java.util.concurrent.TimeUnit.SECONDS)?.path)
                    val chatFiles = requireNotNull(bindings.inGroup(group).files)
                    chatFiles.stat(machineId, "/repo", listOf("README.md"))
                    chatFiles.file(machineId, "/repo", "README.md")
                    chatFiles.status(machineId, "/repo")
                }
                assertEquals(
                    listOf("stat:machine", "file:machine", "status:machine", "stat:machine", "file:machine", "status:machine"),
                    fileCalls,
                )
            } finally {
                scope.cancel()
            }
        }
    }

    private inline fun <reified T> unused(): T =
        Proxy.newProxyInstance(T::class.java.classLoader, arrayOf(T::class.java)) { _, method, _ ->
            error("Unexpected call to ${method.name}")
        } as T

    @Test fun creatingAnAgentReachesTheGroupWithItsPlainMachineAndComesBackSuffixed() = runBlocking<Unit> {
        var requested: AgentStartRequest? = null
        var modelQuery: Triple<String, String, String?>? = null
        val service = object : AgentCreationService {
            override val scope = "hub/gen"
            override suspend fun launchers(machineId: String) = listOf(AgentLauncher(machineId))
            override suspend fun launcherList(machineId: String) =
                AssistantLaunchers(launchers(machineId), unavailable = listOf(UnavailableLauncher("left-$machineId", code = "launcher_own_service")))
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(machineId)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                requested = request
                return AgentStartResult.Created(Session(request.machineId, "new"))
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Pending
            override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean) =
                LauncherModels(machineId, listOf(AgentModel(launcher)))
            override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?): LauncherModels {
                modelQuery = Triple(machineId, launcher, host)
                return LauncherModels(launcher)
            }
        }
        val wrapped = service.inGroup(other)
        assertEquals("m", wrapped.launchers("m~g0a1b2c3d").single().name)
        // New Agent's list with what it lists off there (#8109): asked with the plain machine, what is left out kept
        assertEquals(AssistantLaunchers(listOf(AgentLauncher("m")), unavailable = listOf(UnavailableLauncher("left-m", code = "launcher_own_service"))),
            wrapped.launcherList("m~g0a1b2c3d"))
        assertEquals(LauncherModels("m", listOf(AgentModel("claude"))), wrapped.launcherModels("m~g0a1b2c3d", "claude"))
        val merged = mergedAgentsState(listOf(primary, other),
            listOf(AgentsWiringState("a"), AgentsWiringState("b", creation = wrapped)), 0)
        assertEquals(LauncherModels("omp"), requireNotNull(merged.creation).launcherModels("m~g0a1b2c3d", "omp", false, "herdr"))
        assertEquals(Triple("m", "omp", "herdr"), modelQuery)
        val created = wrapped.start(AgentStartRequest("m~g0a1b2c3d", "/", "claude"), "op") as AgentStartResult.Created
        assertEquals("m", requested!!.machineId)
        assertEquals(SessionKey("m~g0a1b2c3d", "new"), created.session.key)
    }

    @Test fun aStartsReceiptIsReadFromItsMachinesGroupAfterTheWiringIsRebuilt() = runBlocking<Unit> {
        fun hub(answer: AgentStartResult, asked: MutableList<String>) = object : AgentCreationService {
            override val scope = "hub/gen"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun launcherList(machineId: String) =
                AssistantLaunchers(unavailable = listOf(UnavailableLauncher("left", reason = "${if (answer == AgentStartResult.Unknown) "home" else "work"} $machineId")))
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path)
            override suspend fun start(request: AgentStartRequest, operationId: String) = AgentStartResult.Unknown
            override suspend fun operation(operationId: String): AgentStartResult { asked += operationId; return answer }
        }
        val homeAsked = mutableListOf<String>()
        val workAsked = mutableListOf<String>()
        val created = AgentStartResult.Created(Session("mac~g0a1b2c3d", "new"))
        val states = listOf(AgentsWiringState("a", creation = hub(AgentStartResult.Unknown, homeAsked)),
            AgentsWiringState("b", creation = hub(created, workAsked)))
        val request = AgentStartRequest("mac~g0a1b2c3d", "/", "claude")
        requireNotNull(mergedAgentsState(listOf(primary, other), states, 0).creation).start(request, "op")
        // A route change rebuilds the merged state (and process death loses it): the pending start is checked anew.
        val rebuilt = requireNotNull(mergedAgentsState(listOf(primary, other), states, 0).creation)
        assertEquals(created, rebuilt.operation("op", request.machineId))
        // New Agent's list with what it lists off there (#8109) comes from the hub that owns the computer
        assertEquals("work mac~g0a1b2c3d", rebuilt.launcherList(request.machineId).unavailable.single().reason)
        assertEquals(listOf("op"), workAsked)
        assertTrue(homeAsked.isEmpty())
    }

    @Test fun mergedPinsWriteOnlyTheGroupsWhosePartChanged() = runBlocking<Unit> {
        class Hub(var pins: AgentOperationPreferences, val reachable: Boolean = true) : AgentOperations {
            val saved = mutableListOf<AgentOperationPreferences>()
            override val scope = "s"
            override suspend fun pins(): AgentOperationPreferences { check(reachable); return pins }
            override suspend fun mutes() = AgentOperationPreferences()
            override suspend fun savePins(value: AgentOperationPreferences) { check(reachable); saved += value; pins = value }
            override suspend fun saveMutes(value: AgentOperationPreferences) = Unit
            override suspend fun renameSession(key: SessionKey, title: String?, tabName: String?) = Unit
            override suspend fun renameSpace(machineId: String, workspaceId: String, name: String) = Unit
            override suspend fun closeSession(key: SessionKey) = Unit
        }
        // Each group's operations already speak merged ids (the per-group wiring translates).
        val home = Hub(AgentOperationPreferences(sessions = listOf("a/1")))
        val away = Hub(AgentOperationPreferences(sessions = listOf("b~g0a1b2c3d/2")), reachable = false)
        val assistant = object : AssistantConversations {
            override val assistant = MutableStateFlow(AssistantSnapshot())
            override val pinned = MutableStateFlow(emptySet<SessionKey>())
            override suspend fun refresh() = Unit
            override suspend fun startConversation() = SessionKey("a", "main")
        }
        fun state(operations: AgentOperations) = AgentsWiringState("s", AgentsOperationsBindings(operations, assistant),
            drafts = AgentsDraftSource { emptyFlow() })
        val merged = mergedAgentsState(listOf(primary, other), listOf(state(home), state(away)), 0)
        val operations = requireNotNull(merged.operations).operations
        // The unreachable group contributes nothing it does not know and is never overwritten with nothing.
        val pins = operations.pins()
        assertEquals(listOf("a/1"), pins.sessions)
        operations.savePins(pins.copy(sessions = pins.sessions + "a/2"))
        assertEquals(listOf(AgentOperationPreferences(sessions = listOf("a/1", "a/2"))), home.saved)
        assertTrue(away.saved.isEmpty())
        // Pinning in the group that could not be read fails instead of replacing its list.
        val failed = runCatching { operations.savePins(pins.copy(sessions = pins.sessions + "a/2" + "b~g0a1b2c3d/9")) }
        assertTrue(failed.isFailure)
        assertTrue(away.saved.isEmpty())
        assertEquals("s+s", merged.scope)
    }

    @Test fun aTargetedSessionRefreshReadsOnlyItsHubAndKeepsThatHubsFailure() = runBlocking<Unit> {
        val calls = mutableListOf<String>()
        val failed = assertThrows(java.io.IOException::class.java) {
            runBlocking {
                refreshOwnedSessions("macbook~g0a1b2c3d") { namespace, raw ->
                    calls += "$namespace:$raw"
                    // Another hub's healthy all-hubs refresh must not turn this owning-hub failure into success.
                    throw java.io.IOException("owning hub unavailable")
                }
            }
        }
        assertEquals("owning hub unavailable", failed.message)
        assertEquals(listOf("g0a1b2c3d:macbook"), calls)
        refreshOwnedSessions("macbook") { namespace, raw -> calls += "$namespace:$raw" }
        assertEquals(listOf("g0a1b2c3d:macbook", "null:macbook"), calls)
    }

    /** A hub's machine management that records what it was asked (plain ids only), as a group's fake hub. */
    private class FakeMachines(val hub: String) : MachineManagement {
        val calls = mutableListOf<String>()
        override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>().also { calls += "launchers $machineId" }
        override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) =
            persona.core.contracts.api.LauncherQuotaAnswer(machine = machineId).also { calls += "quota $machineId $name $refresh" }
        override suspend fun reconnect(machineId: String) { calls += "reconnect $machineId" }
        override suspend fun startLinkSwitch(machineId: String) =
            MachineLinkSwitch(available = false, phase = "checking").also { calls += "link switch $machineId" }
        override suspend fun deploy(machineId: String) { calls += "deploy $machineId" }
        override suspend fun remove(machineId: String) =
            MachineRemoveResult(restartRequired = hub == "work").also { calls += "remove $machineId" }
        override suspend fun herdr(machineId: String) = HerdrState(false, false, true).also { calls += "herdr $machineId" }
        override suspend fun startHerdr(machineId: String) = HerdrState(false, true, true).also { calls += "start herdr $machineId" }
        override suspend fun setEngine(machineId: String, engine: String) = Machine(machineId, "").also { calls += "engine $machineId $engine" }
        override suspend fun claudeSettings(machineId: String) = emptyList<ClaudeSetting>().also { calls += "settings $machineId" }
        override suspend fun setClaudeSetting(machineId: String, key: String, value: kotlinx.serialization.json.JsonElement) =
            emptyList<ClaudeSetting>().also { calls += "set $machineId $key" }
        override suspend fun codexSettings(machineId: String) = emptyList<ClaudeSetting>().also { calls += "codex settings $machineId" }
        override suspend fun setCodexSetting(machineId: String, key: String, value: kotlinx.serialization.json.JsonElement) =
            emptyList<ClaudeSetting>().also { calls += "set codex $machineId $key" }
        override suspend fun agySettings(machineId: String) = emptyList<ClaudeSetting>().also { calls += "agy settings $machineId" }
        override suspend fun setAgySetting(machineId: String, key: String, value: kotlinx.serialization.json.JsonElement) =
            emptyList<ClaudeSetting>().also { calls += "set agy $machineId $key" }
        override suspend fun doctor(machineId: String) =
            persona.core.contracts.api.DoctorReport(dir = hub).also { calls += "doctor $machineId" }
        override suspend fun fixDoctor(machineId: String) =
            persona.core.contracts.api.DoctorReport(fixed = listOf(hub)).also { calls += "fix $machineId" }
        override suspend fun browser(machineId: String) =
            persona.core.contracts.MachineBrowser(note = hub).also { calls += "browser $machineId" }
        override suspend fun setBrowser(machineId: String, enabled: Boolean) =
            persona.core.contracts.MachineBrowser(enabled = enabled).also { calls += "browser $machineId $enabled" }
        override suspend fun browserJob(machineId: String, action: String) =
            persona.core.contracts.MachineBrowser(note = action).also { calls += "browser $machineId $action" }
        override suspend fun computer(machineId: String) =
            persona.core.contracts.MachineComputer(note = hub).also { calls += "computer $machineId" }
        override suspend fun setComputer(machineId: String, enabled: Boolean) =
            persona.core.contracts.MachineComputer(enabled = enabled, note = hub).also { calls += "computer $machineId $enabled" }
        override suspend fun computerJob(machineId: String, action: String) =
            persona.core.contracts.MachineComputer(note = "$hub:$action").also { calls += "computer $machineId $action" }
        override suspend fun computerApps(machineId: String, expectedManager: String?) =
            persona.core.contracts.ComputerAppsAnswer(
                apps = listOf(persona.core.contracts.ComputerApp("com.apple.calculator", hub)),
                manager = expectedManager,
            ).also { calls += "computerApps $machineId ${expectedManager.orEmpty()}" }
        override suspend fun revokeComputerApp(machineId: String, bundleId: String, expectedManager: String?) =
            persona.core.contracts.ComputerAppsAnswer(apps = emptyList(), manager = expectedManager)
                .also { calls += "revokeComputerApp $machineId $bundleId ${expectedManager.orEmpty()}" }
        override suspend fun usageWindows() =
            listOf(persona.core.contracts.api.UsageAccount(hub)).also { calls += "usage" }
    }

    @Test fun anotherGroupsMachineIsManagedOnItsOwnHub() = runBlocking<Unit> {
        // #634: reconnect, deploy, engine and Claude Code settings went to the selected group's hub for every machine
        val home = FakeMachines("home")
        val work = FakeMachines("work")
        val managed = mergedMachineManagement(object : MachineRoutes {
            override suspend fun <T> on(machineId: String, call: suspend (MachineManagement) -> T): T =
                if (other.owns(machineId)) call(work.inGroup(other)) else call(home.inGroup(primary))
        })
        managed.reconnect("macbook~g0a1b2c3d")
        assertEquals("checking", managed.startLinkSwitch("macbook~g0a1b2c3d").phase)
        managed.deploy("macbook~g0a1b2c3d")
        managed.launchers("macbook~g0a1b2c3d")
        managed.claudeSettings("macbook~g0a1b2c3d")
        // the machine that read the quota is named back in the merged ids
        assertEquals("macbook~g0a1b2c3d", managed.launcherQuota("macbook~g0a1b2c3d", "cc_main", refresh = true).machine)
        managed.setClaudeSetting("macbook~g0a1b2c3d", "model", kotlinx.serialization.json.JsonPrimitive("opus"))
        managed.codexSettings("macbook~g0a1b2c3d")
        managed.setCodexSetting("macbook~g0a1b2c3d", "model", kotlinx.serialization.json.JsonPrimitive("gpt-5.5"))
        managed.agySettings("macbook~g0a1b2c3d")
        managed.setAgySetting("macbook~g0a1b2c3d", "toolPermission", kotlinx.serialization.json.JsonPrimitive("always-proceed"))
        assertEquals(HerdrState(false, false, true), managed.herdr("macbook~g0a1b2c3d"))
        assertEquals(HerdrState(false, true, true), managed.startHerdr("macbook~g0a1b2c3d"))
        val changed = managed.setEngine("macbook~g0a1b2c3d", "orca")
        assertEquals(MachineRemoveResult(restartRequired = true), managed.remove("macbook~g0a1b2c3d"))
        assertEquals(listOf("reconnect macbook", "link switch macbook", "deploy macbook", "launchers macbook", "settings macbook",
            "quota macbook cc_main true", "set macbook model", "codex settings macbook", "set codex macbook model",
            "agy settings macbook", "set agy macbook toolPermission",
            "herdr macbook", "start herdr macbook", "engine macbook orca", "remove macbook"), work.calls)
        // the machine it hands back is the merged list's, so the page finds it again
        assertEquals("macbook~g0a1b2c3d", changed.id)
        // the primary group's machine with the same plain id stays on the primary hub, unchanged
        managed.reconnect("macbook")
        assertEquals(MachineRemoveResult(restartRequired = false), managed.remove("macbook"))
        assertEquals(listOf("reconnect macbook", "remove macbook"), home.calls)
        assertEquals("macbook", managed.setEngine("macbook", "herdr").id)
        val plain = FakeMachines("solo")
        assertSame(plain, plain.inGroup(primary))
    }

    @Test fun computerControlAndAllowedAppsRouteToOwningHubWithPlainMachineId() = runBlocking<Unit> {
        val home = FakeMachines("home")
        val work = FakeMachines("work")
        val managed = mergedMachineManagement(object : MachineRoutes {
            override suspend fun <T> on(machineId: String, call: suspend (MachineManagement) -> T): T =
                if (other.owns(machineId)) call(work.inGroup(other)) else call(home.inGroup(primary))
        })

        assertEquals("work", managed.computer("macbook~g0a1b2c3d").note)
        assertEquals(true, managed.setComputer("macbook~g0a1b2c3d", true).enabled)
        assertEquals("work:install", managed.computerJob("macbook~g0a1b2c3d", "install").note)
        assertEquals("work", managed.computerApps("macbook~g0a1b2c3d", "mgr-work").apps.single().name)
        assertTrue(managed.revokeComputerApp("macbook~g0a1b2c3d", "com.apple.calculator", "mgr-work").apps.isEmpty())
        assertEquals(
            listOf(
                "computer macbook",
                "computer macbook true",
                "computer macbook install",
                "computerApps macbook mgr-work",
                "revokeComputerApp macbook com.apple.calculator mgr-work",
            ),
            work.calls,
        )
        assertTrue("primary hub receives no secondary-hub computer calls", home.calls.isEmpty())

        assertEquals("home", managed.computer("macbook").note)
        assertEquals("home", managed.computerApps("macbook", "assistant").apps.single().name)
        assertEquals(listOf("computer macbook", "computerApps macbook assistant"), home.calls)
    }

    @Test fun anotherGroupsAssistantDeleteReachesItsHubWithPlainSessionKey() = runBlocking<Unit> {
        val deleted = mutableListOf<SessionKey>()
        val source = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun archiveConversation(session: SessionKey) = Unit
            override suspend fun deleteConversation(session: SessionKey) { deleted += session }
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): SessionKey = error("unused")
            override suspend fun freshTask(id: String): ScheduledTask = error("unused")
            override suspend fun runs(): List<Run> = emptyList()
            override suspend fun notes() = AssistantNotes()
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun deleteMemory(name: String) = Unit
        }
        source.inGroup(other).deleteConversation(SessionKey("macbook~g0a1b2c3d", "side-1"))
        assertEquals(listOf(SessionKey("macbook", "side-1")), deleted)
        assertSame(source, source.inGroup(primary))
    }

    @Test fun anotherGroupsConversationProjectTranslatesSessionKeyAndMachineId() = runBlocking<Unit> {
        val reads = mutableListOf<SessionKey>()
        val writes = mutableListOf<Pair<SessionKey, String>>()
        val source = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: SessionKey) = Unit
            override suspend fun conversationProject(session: SessionKey): ConversationProject {
                reads += session
                return ConversationProject(
                    conversationId = session.sessionId,
                    machineId = "macbook",
                    project = "",
                    suggestions = listOf(ConversationProjectSuggestion("release", "Release train")),
                )
            }
            override suspend fun setConversationProject(session: SessionKey, project: String): ConversationProject {
                writes += session to project
                return ConversationProject(
                    conversationId = session.sessionId,
                    machineId = "macbook",
                    project = project,
                    name = if (project.isNotEmpty()) "Release train" else "",
                )
            }
            override suspend fun tasks(): List<ScheduledTask> = emptyList()
            override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): SessionKey = error("unused")
            override suspend fun freshTask(id: String): ScheduledTask = error("unused")
            override suspend fun runs(): List<Run> = emptyList()
            override suspend fun notes() = AssistantNotes()
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun deleteMemory(name: String) = Unit
        }
        val grouped = source.inGroup(other)
        val key = SessionKey("macbook~g0a1b2c3d", "side-1")
        val loaded = grouped.conversationProject(key)
        assertEquals("macbook~g0a1b2c3d", loaded?.machineId)
        assertEquals(listOf(SessionKey("macbook", "side-1")), reads)

        val saved = grouped.setConversationProject(key, "release")
        assertEquals("macbook~g0a1b2c3d", saved.machineId)
        assertEquals("release", saved.project)
        assertEquals(listOf(SessionKey("macbook", "side-1") to "release"), writes)
        assertSame(source, source.inGroup(primary))
    }

    @Test fun selfCheckAndBrowserReachTheMachinesGroupAndUsageEveryGroupsHub() = runBlocking<Unit> {
        val home = FakeMachines("home")
        val work = FakeMachines("work")
        val routes = object : MachineRoutes {
            override suspend fun <T> on(machineId: String, call: suspend (MachineManagement) -> T): T =
                if (other.owns(machineId)) call(work.inGroup(other)) else call(home.inGroup(primary))
        }
        val managed = mergedMachineManagement(routes, usage = { listOf(GroupUsageRead("g0a1b2c3d", work.inGroup(other)::usageWindows)) })
        assertEquals("work", managed.doctor("macbook~g0a1b2c3d").dir)
        assertEquals(listOf("work"), managed.fixDoctor("macbook~g0a1b2c3d").fixed)
        assertEquals("work", managed.browser("macbook~g0a1b2c3d").note)
        assertTrue(managed.setBrowser("macbook~g0a1b2c3d", true).enabled)
        assertEquals("install", managed.browserJob("macbook~g0a1b2c3d", "install").note)
        assertEquals(listOf("work"), managed.usageWindows().map { it.id })
        assertEquals(listOf("doctor macbook", "fix macbook", "browser macbook", "browser macbook true",
            "browser macbook install", "usage"), work.calls)
        // the primary group's machine with the same plain id stays on its own hub
        assertEquals("home", managed.doctor("macbook").dir)
        assertEquals("home", managed.browser("macbook").note)
        assertEquals(listOf("doctor macbook", "browser macbook"), home.calls)
        // usage limits belong to a hub: without an open group there are none, and no machine's hub is asked
        assertEquals(emptyList<persona.core.contracts.api.UsageAccount>(), mergedMachineManagement(routes).usageWindows())
        assertEquals(listOf("doctor macbook", "browser macbook"), home.calls)
    }

    @Test fun subscriptionLimitsListEveryGroupsAccountsEachFromItsOwnHub() = runBlocking<Unit> {
        // #1845: only the selected group's hub was asked, so the other group's computers looked as if they had no usage
        val routes = object : MachineRoutes {
            override suspend fun <T> on(machineId: String, call: suspend (MachineManagement) -> T): T = error("no machine call")
        }
        val shared = UsageAccount("claude:team", name = "team")
        var work: suspend () -> List<UsageAccount> = { listOf(UsageAccount("codex:work"), shared) }
        var home: suspend () -> List<UsageAccount> = { listOf(UsageAccount("claude:home"), shared) }
        val managed = mergedMachineManagement(routes, usage = {
            listOf(GroupUsageRead("", { home() }), GroupUsageRead("g0a1b2c3d", { work() }))
        })
        // In the groups' order; an account both hubs report shows once in each, with no merging across groups.
        assertEquals(listOf("claude:home", "claude:team", "codex:work", "claude:team"), managed.usageWindows().map { it.id })

        // A hub that can't be read just now keeps its last answer while the other shows its new one.
        work = { throw HubFailure(HubError.Unreachable, status = 503) }
        home = { listOf(UsageAccount("claude:home", name = "renewed")) }
        assertEquals(listOf("renewed", "", "team"), managed.usageWindows().map { it.name })
        // An old hub without the route has none; a group that went away under the read has none either.
        work = { throw HubFailure(HubError.Server, status = 404) }
        assertEquals(listOf("claude:home"), managed.usageWindows().map { it.id })
        home = { throw kotlinx.coroutines.CancellationException("Pairing changed") }
        work = { listOf(UsageAccount("codex:work")) }
        assertEquals(listOf("codex:work"), managed.usageWindows().map { it.id })
    }

    @Test fun anotherGroupsTerminalSendsPlainIdsAndHearsMergedOnes() = runBlocking {
        val sent = mutableListOf<String>()
        val hub = object : TerminalTransport {
            override val connection = MutableStateFlow(ConnectionState.Online)
            override val features = MutableStateFlow(setOf("terminal_stream"))
            override val events = flowOf<ServerEvent>(TerminalEvent("desk", "pane:w1:p2"))
            override fun subscribe(key: SessionKey, epoch: String?, after: Int, size: TerminalSize?, takeover: Boolean) = sent.add("subscribe $key")
            override fun unsubscribe(key: SessionKey) { sent.add("unsubscribe $key") }
            override fun input(key: SessionKey, text: String, size: TerminalSize?, scroll: Int, at: TerminalCellPosition?, click: TerminalCellPosition?) =
                sent.add("input $key $text")
            override suspend fun screen(key: SessionKey) = throw UnsupportedOperationException()
        }
        val merged = hub.inGroup(other)
        val pane = SessionKey("desk~g0a1b2c3d", "pane:w1:p2")
        merged.subscribe(pane, null, 0, null)
        merged.input(pane, "ls")
        merged.unsubscribe(pane)
        // The pane address passes as it is; only the machine loses its suffix.
        val plain = SessionKey("desk", "pane:w1:p2")
        assertEquals(listOf("subscribe $plain", "input $plain ls", "unsubscribe $plain"), sent)
        assertEquals(TerminalEvent("desk~g0a1b2c3d", "pane:w1:p2"), merged.events.first())
        assertSame(hub.features, merged.features)
        assertSame(hub, hub.inGroup(primary))
    }

    @Test fun fleetsAddUpAndTheMostUrgentPhaseWins() {
        val one = FleetState(phase = "working", working = 2, items = listOf(FleetItem("a")))
        assertSame(one, mergeFleets(listOf(one), one))
        val merged = mergeFleets(listOf(one, FleetState(phase = "needsYou", needsYou = 1, unread = 3, items = listOf(FleetItem("b")))), one)
        assertEquals("needsYou", merged.phase)
        assertEquals(1, merged.needsYou)
        assertEquals(2, merged.working)
        assertEquals(3, merged.unread)
        assertEquals(listOf("a", "b"), merged.items.map { it.id })
    }

    @Test fun anotherGroupsRequestComesBeforeThisGroupsWorkingAgents() {
        // The ongoing notification and the widget draw only the first few items.
        val home = FleetState(phase = "working", working = 3, items = listOf(FleetItem("mini/a", kind = "working"),
            FleetItem("mini/b", kind = "working"), FleetItem("mini/c", kind = "working")))
        val work = FleetState(phase = "needsYou", needsYou = 1, working = 1, items = listOf(FleetItem("macbook~g0a1b2c3d/s2", kind = "working"),
            FleetItem("macbook~g0a1b2c3d/s1", kind = "question")))
        val merged = mergeFleets(listOf(home, work), home)
        assertEquals("macbook~g0a1b2c3d/s1", merged.items.first().id)
        assertEquals(listOf("macbook~g0a1b2c3d/s1", "mini/a", "mini/b", "mini/c", "macbook~g0a1b2c3d/s2"), merged.items.map { it.id })
    }

    @Test fun anotherGroupsFleetItemsCarryTheSuffixInTheirSessionAndInteraction() {
        val fleet = FleetState(phase = "needsYou", needsYou = 1,
            items = listOf(FleetItem("macbook/s1", kind = "permission", interaction = "i1")))
        assertSame(fleet, primary.fleet(fleet))
        val item = other.fleet(fleet).items.single()
        // The notification opens and answers by these: the plain ids would reach the primary group's hub (Gone).
        assertEquals(SessionKey("macbook~g0a1b2c3d", "s1"), persona.core.domain.fleet.FleetSummary.key(item))
        assertEquals("i1~g0a1b2c3d", item.interaction)
    }

    @Test fun aFetchedFleetIsTranslatedAndMergedWithTheOtherGroupsPushedOne() {
        val fleets = mutableMapOf<String, FleetState>()
        // The primary group's pushed fleet, then the other group's fetched one in its own plain ids.
        fleets.putFleet("home", primary, FleetState(phase = "working", working = 2, items = listOf(FleetItem("mini/a", kind = "working"))),
            listOf("home", "work"), "home")
        val merged = fleets.putFleet("work", other, FleetState(phase = "needsYou", needsYou = 1,
            items = listOf(FleetItem("macbook/s1", kind = "permission", interaction = "i1"))), listOf("home", "work"), "home")
        assertEquals("needsYou", merged.phase)
        assertEquals(1, merged.needsYou)
        assertEquals(2, merged.working)
        assertEquals(listOf("macbook~g0a1b2c3d/s1", "mini/a"), merged.items.map { it.id })
        assertEquals("i1~g0a1b2c3d", merged.items.first().interaction)
        // A group that went away drops out of the merge.
        assertEquals(listOf("macbook~g0a1b2c3d/s1"), fleets.putFleet("work", other, FleetState(needsYou = 1,
            items = listOf(FleetItem("macbook/s1"))), listOf("work"), "work").items.map { it.id })
    }

    @Test fun aGroupThatGoesAwayTakesItsEntriesOutOfTheMergedFleet() {
        val fleets = mutableMapOf<String, FleetState>()
        fleets.putFleet("home", primary, FleetState(phase = "working", working = 1, items = listOf(FleetItem("mini/a", kind = "working"))),
            listOf("home", "work"), "home")
        assertEquals(1, fleets.putFleet("work", other, FleetState(phase = "needsYou", needsYou = 1,
            items = listOf(FleetItem("macbook/s1", kind = "permission", interaction = "i1"))), listOf("home", "work"), "home").needsYou)
        // Disconnecting the other group: its permission request (and Allow button, answered by no hub now) leaves.
        val merged = fleets.retainFleets(listOf("home"), "home")!!
        assertEquals("working", merged.phase)
        assertEquals(0, merged.needsYou)
        assertEquals(listOf("mini/a"), merged.items.map { it.id })
        assertEquals(setOf("home"), fleets.keys)
        assertNull(fleets.retainFleets(listOf("home"), "home"))
        // The last known fleet going leaves an empty one, not the stale one.
        val alone = mutableMapOf("work" to other.fleet(FleetState(phase = "needsYou", needsYou = 1, items = listOf(FleetItem("macbook/s1")))))
        assertEquals(FleetState(), alone.retainFleets(listOf("home"), "home"))
    }

    @Test fun mergedListStatusPreservesAndSumsAgentIntroducedUnreadAcrossHubs() {
        val home = SessionListStatus(
            paged = true, loaded = true, total = 5,
            counts = SessionListCounts(total = 5, state = mapOf("unread" to 3), backgroundWaiting = 1, paneSource = mapOf("feishu" to 1), revision = "r1", agentIntroducedUnread = 2),
            machineCounts = SessionListCounts(total = 5, machine = mapOf("macbook" to 5), agentIntroducedUnread = 2),
        )
        val work = SessionListStatus(
            paged = true, loaded = true, total = 4,
            counts = SessionListCounts(total = 4, state = mapOf("unread" to 2), backgroundWaiting = 2, paneSource = mapOf("feishu" to 1), revision = "r2", agentIntroducedUnread = 1),
            machineCounts = SessionListCounts(total = 4, machine = mapOf("studio~g0a1b2c3d" to 4), agentIntroducedUnread = 1),
        )
        val single = mergeSessionListStatuses(listOf(home))
        assertEquals(2, single.counts.agentIntroducedUnread)
        assertEquals(2, single.machineCounts.agentIntroducedUnread)

        val merged = mergeSessionListStatuses(listOf(home, work))
        assertEquals(9, merged.total)
        assertEquals(5, merged.counts.state["unread"])
        assertEquals(3, merged.counts.backgroundWaiting)
        assertEquals(2, merged.counts.paneSource["feishu"])
        assertEquals(3, merged.counts.agentIntroducedUnread)
        assertEquals(3, merged.machineCounts.agentIntroducedUnread)
    }
}

/** The production grouped MessageSender over two real durable outboxes, each with a synthetic offline hub. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class, shadows = [ShadowConnectionRuntimePersonaApp::class])
class GroupStartRetryRoutingTest {
    private val app: PersonaApp = ApplicationProvider.getApplicationContext()

    @Test fun retryRefusedRoutesByGroupAndStripsOnlyTheMachineNamespace() = runBlocking {
        Security.removeProvider("AndroidKeyStore")
        Security.addProvider(FakeAndroidKeyStoreProvider())
        val parent = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val homeTransport = RefusingStartTransport()
        val workTransport = RefusingStartTransport()
        val transports = mapOf("home-hub" to homeTransport, "work-hub" to workTransport)
        val store = HubDataStore(app, parent) { scope, _ -> checkNotNull(transports[scope.hubId]) }
        val runtime = ConnectionRuntime(app)
        val openedGroups = mutableListOf<GroupRuntime>()
        try {
            val homeScope = store.storeHub(credentials("home-hub"))
            store.change { document ->
                document.addPairedHub(StoredScope.of(homeScope), null, 1) { "g00000001" }
            }
            val workScope = store.storeHub(credentials("work-hub"))
            store.change { document ->
                document.addPairedHub(StoredScope.of(workScope), null, 2) { "g0a1b2c3d" }
            }
            val registry = store.registry()
            val homeData = store.openGroup(homeScope, homeScope)
            val workData = store.openGroup(workScope, workScope)
            val settings = GroupConnectionSettings(
                "test", JsonPrimitive(1), buildJsonObject { }, HeartbeatPolicy(), 1_000,
            )
            val homeGroup = GroupRuntime(checkNotNull(registry.group("g00000001")), null, app, settings, runtime).also {
                routingSetField(it, "data", homeData)
                openedGroups += it
            }
            val workGroup = GroupRuntime(checkNotNull(registry.group("g0a1b2c3d")), "g0a1b2c3d", app, settings, runtime).also {
                routingSetField(it, "data", workData)
                openedGroups += it
            }
            routingField<MutableStateFlow<List<GroupRuntime>>>(runtime, "mutableGroups").value = listOf(homeGroup, workGroup)

            val homeKey = SessionKey("home-machine", "shared-session")
            val workRawKey = SessionKey("work-machine", "shared-session")
            val workMergedKey = SessionKey("work-machine~g0a1b2c3d", "shared-session")
            homeData.messages.send(homeKey, "Home message", "home-refusal")
            workData.messages.send(workRawKey, "Work message", "work-refusal")
            awaitDelivery(homeData.messages, "home-refusal", DeliveryState.Refused)
            awaitDelivery(workData.messages, "work-refusal", DeliveryState.Refused)
            assertEquals(listOf(homeKey), homeTransport.requests.map { it.session })
            assertEquals(listOf(workRawKey), workTransport.requests.map { it.session })
            // Keep requeued rows durable and observable instead of immediately sending them again.
            homeTransport.readyToSend.value = false
            workTransport.readyToSend.value = false

            assertEquals(0, runtime.messages.retryRefused(workMergedKey, "dialog_open"))
            assertEquals(0, runtime.messages.retryRefused(SessionKey("work-machine~gffffffff", "shared-session"), "shell_waiting"))
            assertEquals(1, runtime.messages.retryRefused(workMergedKey, "shell_waiting"))
            awaitRequeued(workData.messages, "work-refusal")
            assertEquals(DeliveryState.Refused, homeData.messages.outbox.value.single().state)

            assertEquals(1, runtime.messages.retryRefused(homeKey, "shell_waiting"))
            awaitRequeued(homeData.messages, "home-refusal")
            assertEquals("No offline requeue reaches the network", 1, homeTransport.requests.size)
            assertEquals("No offline requeue reaches the network", 1, workTransport.requests.size)
        } finally {
            openedGroups.forEach { it.close() }
            val _ = runCatching { store.close() }
            val _ = runCatching { runtime.dataStore.close() }
            parent.cancel()
            Security.removeProvider("AndroidKeyStore")
            app.scope.cancel()
        }
    }

    private fun credentials(hubId: String) = HubCredentials(
        "https://$hubId.invalid", hubId, null, emptyList(), "synthetic-token-$hubId",
    )
}

private class RefusingStartTransport : MessageTransport {
    override val readyToSend = MutableStateFlow(true)
    override val supportsClientOps = false
    val requests = mutableListOf<MessageRequest>()

    override suspend fun send(request: MessageRequest): MessageTransportResult {
        requests += request
        return MessageTransportResult.HubError(
            code = "shell_waiting", delivered = "none", error = "Synthetic terminal question", retryable = false,
        )
    }
}

private suspend fun awaitDelivery(sender: MessageSender, clientMessageId: String, state: DeliveryState) {
    withTimeout(5_000) {
        sender.outbox.first { entries ->
            entries.any { it.clientMessageId == clientMessageId && it.state == state }
        }
    }
}

private suspend fun awaitRequeued(sender: MessageSender, clientMessageId: String) {
    withTimeout(5_000) {
        sender.outbox.first { entries ->
            entries.any {
                it.clientMessageId == clientMessageId && it.state in setOf(DeliveryState.Queued, DeliveryState.WaitingForNetwork)
            }
        }
    }
}

@Suppress("UNCHECKED_CAST")
private fun <T> routingField(target: Any, name: String): T =
    target.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(target) as T

private fun routingSetField(target: Any, name: String, value: Any?) {
    target.javaClass.getDeclaredField(name).apply { isAccessible = true }.set(target, value)
}
