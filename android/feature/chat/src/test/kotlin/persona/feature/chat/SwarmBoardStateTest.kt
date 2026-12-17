package persona.feature.chat

import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmGoal
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmMeta
import persona.core.contracts.SwarmPlan
import persona.core.contracts.SwarmThread
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult

class SwarmBoardStateTest {
    @Test fun shouldProbeSwarmCoversMultiAccountRuntimesAndAssistantWithoutHardcodingAgy() {
        assertFalse(shouldProbeSwarm(null))
        assertFalse(shouldProbeSwarm(Session(machineId = "dev", sessionId = "s1", deleted = true, agent = "agy")))
        assertFalse(shouldProbeSwarm(Session(machineId = "dev", sessionId = "s2", agent = "codex")))
        assertFalse(shouldProbeSwarm(Session(machineId = "dev", sessionId = "s3", sourceKind = "codex_app_server")))
        assertFalse(shouldProbeSwarm(Session(machineId = "dev", sessionId = "s4", agent = "claude")))

        // Antigravity default, multi-account runtime IDs (agy2 / custom), generic runtime, unknown agent, and all Assistant chats.
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "agy-1", agent = "agy")))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "agy2-1", agent = "agy2")))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "custom-1", agent = "antigravity-work")))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "rt-1", agent = "claude", sourceKind = "runtime")))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "obs-1", agent = null)))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "asst-1", assistant = true, agent = "claude")))
        assertTrue(shouldProbeSwarm(Session(machineId = "dev", sessionId = "asst-2", assistant = true, agent = "agy2")))
    }

    @Test fun targetResolutionRoutesAssistantAndAgentCorrectly() {
        val agent = Session(machineId = "dev", sessionId = "agy2-abc", assistant = false)
        assertEquals(SwarmBoardTarget.SessionTarget(SessionKey("dev", "agy2-abc")), swarmBoardTargetOf(agent))

        val assistant = Session(machineId = "dev", sessionId = "conv-1", assistant = true, manager = "mgr-work")
        assertEquals(
            SwarmBoardTarget.AssistantTarget(conversationId = "conv-1", machineId = "dev", manager = "mgr-work"),
            swarmBoardTargetOf(assistant),
        )
    }

    @Test fun resolveSwarmMemberTargetFallsBackAndBlocksSelfNavigation() {
        val workerWithMachine = SwarmMember(name = "w1", role = "worker", sessionId = "agy2-w1", machineId = "dev2")
        assertEquals(
            SessionKey("dev2", "agy2-w1"),
            resolveSwarmMemberTarget(workerWithMachine, boardMachineId = "dev", fallbackMachineId = "dev0"),
        )

        val workerBoardFallback = SwarmMember(name = "w2", role = "worker", sessionId = "agy2-w2")
        assertEquals(
            SessionKey("dev", "agy2-w2"),
            resolveSwarmMemberTarget(workerBoardFallback, boardMachineId = "dev", fallbackMachineId = "dev0"),
        )

        val selfMember = SwarmMember(name = "coordinator", role = "coordinator", sessionId = "agy2-main", machineId = "dev")
        assertNull(
            resolveSwarmMemberTarget(
                member = selfMember,
                boardMachineId = "dev",
                fallbackMachineId = "dev",
                currentSessionKey = SessionKey("dev", "agy2-main"),
            ),
        )

        val noSession = SwarmMember(name = "w3", role = "worker", sessionId = null)
        assertNull(resolveSwarmMemberTarget(noSession, boardMachineId = "dev", fallbackMachineId = "dev"))
    }

    @Test fun mergeSwarmMessagesDeduplicatesAndSortsAscending() {
        val existing = listOf(
            SwarmMessage(seq = 3, agent = "w1", text = "third", time = "2026-12-17 02:03:00"),
            SwarmMessage(seq = 1, agent = "coordinator", text = "first", time = "2026-12-17 02:01:00"),
        )
        val incoming = listOf(
            SwarmMessage(seq = 5, agent = "w2", text = "fifth", time = "2026-12-17 02:05:00"),
            SwarmMessage(seq = 3, agent = "w1", text = "third-updated", time = "2026-12-17 02:03:01"),
            SwarmMessage(seq = 2, agent = "w1", text = "second", time = "2026-12-17 02:02:00"),
        )

        val merged = mergeSwarmMessages(existing, incoming, incremental = true)
        assertEquals(listOf(1L, 2L, 3L, 5L), merged.map { it.seq })
        assertEquals("third-updated", merged.first { it.seq == 3L }.text)

        val replaced = mergeSwarmMessages(existing, incoming, incremental = false)
        assertEquals(listOf(2L, 3L, 5L), replaced.map { it.seq })
    }

    @Test fun filterSwarmMessagesFiltersByMemberAndThreadWithBoundaryMatching() {
        val plan = SwarmPlan(
            goal = SwarmGoal("Ship Swarm Board", "Full-stack implementation"),
            threads = listOf(
                SwarmThread(id = "t-android", title = "Android", tasks = listOf("worker-1")),
            ),
        )
        val messages = listOf(
            SwarmMessage(seq = 1, agent = "coordinator", text = "@worker-1 start android"),
            SwarmMessage(seq = 2, agent = "coordinator", text = "@worker-10 start unrelated"),
            SwarmMessage(seq = 3, agent = "worker-1", text = "android done"),
            SwarmMessage(seq = 4, agent = "worker-10", text = "other done"),
        )

        assertEquals(4, filterSwarmMessages(messages, SwarmBoardFilter.All, plan).size)
        assertEquals(listOf(3L), filterSwarmMessages(messages, SwarmBoardFilter.Member("worker-1"), plan).map { it.seq })
        // Thread filter includes worker-1 posts AND coordinator @worker-1 mentions, NOT @worker-10.
        assertEquals(listOf(1L, 3L), filterSwarmMessages(messages, SwarmBoardFilter.Thread("t-android"), plan).map { it.seq })
    }

    @Test fun formatsRawAndRfc3339TimestampsAndDetectsLongMessages() {
        assertEquals("12-17 01:53:16", formatSwarmMessageTime("2026-12-17 01:53:16"))
        assertEquals("12-17 06:52:08", formatSwarmMessageTime("2026-12-17T06:52:08Z"))
        assertEquals("just now", formatSwarmMessageTime("  just now  "))
        assertNull(formatSwarmMessageTime("   "))

        assertEquals("01:53:16", formatSwarmMessageShortTime("2026-12-17 01:53:16", todayDatePrefix = "2026-12-17"))
        assertEquals("06:52:08", formatSwarmMessageShortTime("2026-12-17T06:52:08Z", todayDatePrefix = "2026-12-17"))
        assertEquals("12-16 23:45", formatSwarmMessageShortTime("2026-12-16 23:45:10", todayDatePrefix = "2026-12-17"))
        assertEquals("12-17 01:53", formatSwarmMessageShortTime("2026-12-17 01:53:16", todayDatePrefix = null))
        assertNull(formatSwarmMessageShortTime(" "))

        assertFalse(isLongSwarmMessage("short message\nline 2"))
        assertTrue(isLongSwarmMessage("a".repeat(SWARM_LONG_MESSAGE_CHARS + 1)))
        assertTrue(isLongSwarmMessage((1..7).joinToString("\n") { "line $it" }))

        val longLines = (1..10).joinToString("\n") { "line $it" }
        val preview = swarmMessagePreview(longLines)
        assertTrue(preview.endsWith("…"))
        assertTrue(preview.contains("line 6"))
        assertFalse(preview.contains("line 7"))
    }

    @Test fun controllerLoadsIncrementallyCatchesUpAndHandlesErrors() = runTest {
        val calls = mutableListOf<Pair<Long, Boolean>>()
        val responses = ArrayDeque<SwarmBoardReadResult>().apply {
            addLast(
                SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = true,
                        machineId = "dev",
                        sessionId = "agy2-1",
                        latestSeq = 2L,
                        hasMore = false,
                        swarm = SwarmMeta(swarmId = "1", title = "Audit"),
                        members = listOf(
                            SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                            SwarmMember(name = "worker-a", role = "worker", state = "working"),
                        ),
                        messages = listOf(
                            SwarmMessage(seq = 1, agent = "coordinator", text = "brief", kind = "brief"),
                            SwarmMessage(seq = 2, agent = "worker-a", text = "started"),
                        ),
                    ),
                ),
            )
            // Incremental page 1 with has_more=true
            addLast(
                SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = true,
                        latestSeq = 4L,
                        hasMore = true,
                        members = listOf(
                            SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                            SwarmMember(name = "worker-a", role = "worker", state = "working"),
                        ),
                        messages = listOf(
                            SwarmMessage(seq = 3, agent = "worker-a", text = "progress"),
                        ),
                    ),
                ),
            )
            // Incremental page 2 finishes and transitions active -> false
            addLast(
                SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = false,
                        latestSeq = 4L,
                        hasMore = false,
                        members = listOf(
                            SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                            SwarmMember(name = "worker-a", role = "worker", state = "stopped", killed = true),
                        ),
                        messages = listOf(
                            SwarmMessage(seq = 4, agent = "worker-a", text = "[done] finished"),
                        ),
                    ),
                ),
            )
            // Subsequent manual refresh fails transiently while preserving loaded messages
            addLast(SwarmBoardReadResult.Failed("machine offline"))
        }

        val fakeApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean): SwarmBoardReadResult {
                calls += sinceSeq to summary
                return responses.removeFirst()
            }

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult = error("unexpected")
        }

        val controller = SwarmBoardController(
            target = SwarmBoardTarget.SessionTarget(SessionKey("dev", "agy2-1")),
            api = fakeApi,
            clock = { 1_000L },
        )

        controller.loadInitial()
        assertEquals(listOf(0L to false), calls)
        assertTrue(controller.state.value.active)
        assertEquals(2L, controller.state.value.latestSeq)
        assertTrue(controller.state.value.baselineReady)
        assertEquals(2L, controller.state.value.baselineSeq)
        assertFalse(controller.state.value.isNewMessage(1L))
        assertFalse(controller.state.value.isNewMessage(2L))
        assertEquals(1, controller.state.value.workingCount)

        controller.refresh(manual = false)
        // Caught up across both incremental pages (since_seq=2 then since_seq=4)
        assertEquals(listOf(0L to false, 2L to false, 4L to false), calls)
        assertFalse(controller.state.value.active)
        assertEquals(listOf(1L, 2L, 3L, 4L), controller.state.value.messages.map { it.seq })
        assertEquals(2L, controller.state.value.baselineSeq)
        assertFalse(controller.state.value.isNewMessage(2L))
        assertTrue(controller.state.value.isNewMessage(3L))
        assertTrue(controller.state.value.isNewMessage(4L))
        assertEquals(1, controller.state.value.stoppedCount)
        assertEquals(0, controller.state.value.workingCount)

        controller.refresh(manual = true)
        assertEquals("machine offline", controller.state.value.error)
        assertEquals(4, controller.state.value.messages.size)
    }

    @Test fun probeSwarmSummaryReturnsPresentOrHiddenCleanly() = runTest {
        val target = SwarmBoardTarget.AssistantTarget(conversationId = "conv-9", machineId = "dev")
        val presentApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult {
                assertTrue(summary)
                return SwarmBoardReadResult.Loaded(
                    SwarmBoardResponse(
                        present = true,
                        active = true,
                        machineId = "dev",
                        swarm = SwarmMeta(swarmId = "s9", title = "Assistant Swarm"),
                        members = listOf(
                            SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                            SwarmMember(name = "researcher", role = "worker", state = "working", sessionId = "agy2-r1"),
                        ),
                    ),
                )
            }
        }
        val probed = probeSwarmSummary(target, presentApi)
        assertTrue(probed is SwarmProbeState.Present)
        val present = probed as SwarmProbeState.Present
        assertEquals("Assistant Swarm", present.summary.title)
        assertEquals(1, present.summary.workerCount)
        assertTrue(present.summary.active)

        val absentApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ) = SwarmBoardReadResult.Loaded(SwarmBoardResponse(present = false))
        }
        assertEquals(SwarmProbeState.Hidden, probeSwarmSummary(target, absentApi))

        val unsupportedApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ) = SwarmBoardReadResult.Unsupported
        }
        assertEquals(SwarmProbeOutcome.Unsupported, probeSwarmSummaryOutcome(target, unsupportedApi))

        val failedApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Failed("timeout")

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ) = SwarmBoardReadResult.Failed("timeout")
        }
        assertEquals(SwarmProbeOutcome.Failed, probeSwarmSummaryOutcome(target, failedApi))
    }
}
