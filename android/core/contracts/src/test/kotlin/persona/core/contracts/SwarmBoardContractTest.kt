package persona.core.contracts

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class SwarmBoardContractTest {
    @Test fun decodesFullLockedSwarmBoardFixtureIncludingRawTimestampsAndChildSessions() {
        val raw = """
            {
              "present": true,
              "active": false,
              "machine_id": "dev",
              "session_id": "agy2-12f2aeda-46d8-46ff-92f7-599db774d105",
              "latest_seq": 15,
              "has_more": false,
              "truncated": false,
              "swarm": {
                "swarm_id": "12f2aeda-46d8-46ff-92f7-599db774d105",
                "title": "Migrate Legacy Auth Service",
                "backend": "local",
                "version": 1,
                "created_at": "2026-12-17T06:52:08Z",
                "future_extra_meta": "ignored"
              },
              "plan": {
                "goal": {
                  "title": "Auth service bottleneck audit",
                  "line": "Profile end-to-end token latency and produce a cleanup checklist"
                },
                "tasks": {
                  "api-router": "Audit core routing pipeline latency",
                  "schema-checker": "Inspect payload parsing hotspots"
                },
                "threads": [
                  {
                    "id": "t-core-pipelines",
                    "title": "Core Pipeline",
                    "goal": "Locate request throughput bottlenecks",
                    "tasks": ["api-router", "schema-checker"]
                  }
                ]
              },
              "members": [
                {
                  "name": "coordinator",
                  "role": "coordinator",
                  "state": "waiting",
                  "phase": "RUNNING",
                  "wake_mode": "mentions",
                  "desired_state": "RUNNING",
                  "workspace_mode": "inherit",
                  "killed": false,
                  "model": "gemini-4-neon-xhigh",
                  "applied_model": "gemini-4-neon-xhigh",
                  "desired_model": "gemini-4-neon-xhigh",
                  "conversation_id": "12f2aeda-46d8-46ff-92f7-599db774d105",
                  "session_id": "agy2-12f2aeda-46d8-46ff-92f7-599db774d105",
                  "machine_id": "dev",
                  "wait_since": 15,
                  "last_read_seq": 15,
                  "last_post_seq": 5
                },
                {
                  "name": "api-router",
                  "role": "worker",
                  "state": "stopped",
                  "phase": "KILLED",
                  "wake_mode": "mentions",
                  "killed": true,
                  "model": "gemini-4-neon",
                  "applied_model": "gemini-4-neon-xhigh",
                  "conversation_id": "worker-conv-1",
                  "session_id": "agy2-worker-conv-1",
                  "machine_id": "dev",
                  "last_read_seq": 14,
                  "last_post_seq": 12
                }
              ],
              "messages": [
                {
                  "seq": 1,
                  "agent": "coordinator",
                  "text": "@api-router Please start profiling",
                  "time": "2026-12-17 01:53:16",
                  "kind": "brief",
                  "request_id": "c45dbc39-c339-46db-ac43-fb6dca1a3c3c"
                },
                {
                  "seq": 12,
                  "agent": "api-router",
                  "text": "@coordinator [done] Found 3 hotspots",
                  "time": "2026-12-17 02:10:05"
                }
              ],
              "unknown_future_top_level": {"nested": [1, 2, 3]}
            }
        """.trimIndent()

        val board = JsonCodec.decodeFromString(SwarmBoardResponse.serializer(), raw)
        assertTrue(board.present)
        assertFalse(board.active)
        assertEquals("dev", board.machineId)
        assertEquals("agy2-12f2aeda-46d8-46ff-92f7-599db774d105", board.sessionId)
        assertEquals(15L, board.latestSeq)
        assertFalse(board.hasMore)
        assertFalse(board.truncated)
        assertEquals("Migrate Legacy Auth Service", board.swarm?.title)
        assertEquals("2026-12-17T06:52:08Z", board.swarm?.createdAt)
        assertEquals("Auth service bottleneck audit", board.plan?.goal?.title)
        assertEquals("Profile end-to-end token latency and produce a cleanup checklist", board.plan?.goal?.line)
        assertEquals(2, board.plan?.tasks?.size)
        assertEquals("t-core-pipelines", board.plan?.threads?.single()?.id)
        assertEquals(listOf("api-router", "schema-checker"), board.plan?.threads?.single()?.tasks)

        assertEquals(2, board.members.size)
        assertTrue(board.members[0].isCoordinator)
        assertFalse(board.members[0].isWorker)
        val worker = board.members[1]
        assertTrue(worker.isWorker)
        assertEquals("stopped", worker.state)
        assertTrue(worker.killed)
        assertEquals("gemini-4-neon-xhigh", worker.displayModel)
        assertEquals(SessionKey("dev", "agy2-worker-conv-1"), worker.openableSessionKey(board.machineId))

        // Message timestamps are kept verbatim (non-RFC3339 "YYYY-MM-DD HH:MM:SS" must NOT be cleared).
        assertEquals(2, board.messages.size)
        assertEquals("2026-12-17 01:53:16", board.messages[0].time)
        assertEquals("brief", board.messages[0].kind)
        assertEquals("2026-12-17 02:10:05", board.messages[1].time)
        assertNull(board.messages[1].kind)

        // Summary synthesis counts only workers and keeps server active=false even though coordinator is waiting.
        val summary = board.toSummary()
        assertTrue(summary.present)
        assertFalse(summary.active)
        assertEquals(1, summary.workerCount)
        assertEquals(0, summary.workingCount)
        assertEquals(0, summary.waitingCount)
        assertEquals(1, summary.stoppedCount)
        assertEquals(2, summary.memberCount)
    }

    @Test fun toleratesMissingNullMalformedAndFutureEnumFields() {
        val sparse = """
            {
              "present": true,
              "active": true,
              "swarm": null,
              "plan": {
                "goal": {"title": "Only title"},
                "tasks": null,
                "threads": null
              },
              "members": [
                {
                  "name": "worker-a",
                  "role": "worker",
                  "state": "brand_new_future_state",
                  "last_read_seq": "not-a-number"
                }
              ],
              "messages": [
                {
                  "seq": 3,
                  "agent": "worker-a",
                  "text": "hello",
                  "time": "2026-12-17T06:55:00Z"
                }
              ]
            }
        """.trimIndent()

        val board = JsonCodec.decodeFromString(SwarmBoardResponse.serializer(), sparse)
        assertTrue(board.present)
        assertTrue(board.active)
        assertNull(board.swarm)
        assertEquals("Only title", board.plan?.goal?.title)
        assertEquals(emptyMap<String, String>(), board.plan?.tasks)
        assertEquals(emptyList<SwarmThread>(), board.plan?.threads)
        assertEquals(1, board.members.size)
        assertEquals("unknown", board.members.single().state)
        assertEquals(0L, board.members.single().lastReadSeq)
        assertNull(board.members.single().openableSessionKey(board.machineId, fallbackMachineId = "dev"))
        assertEquals("2026-12-17T06:55:00Z", board.messages.single().time)

        val empty = JsonCodec.decodeFromString(SwarmBoardResponse.serializer(), """{"present":false,"members":null,"messages":null}""")
        assertFalse(empty.present)
        assertFalse(empty.active)
        assertTrue(empty.members.isEmpty())
        assertTrue(empty.messages.isEmpty())
        assertFalse(empty.toSummary().present)
    }

    @Test fun sessionInfoDecodesSwarmWorkersAndSummaryWhileStayingBackwardCompatible() {
        val withSwarm = """
            {
              "session_id": "agy2-123",
              "model": "gemini-4-neon",
              "swarm_workers": [
                {"name": "alpha", "state": "working"},
                {"name": "beta", "state": "waiting"},
                {"name": "gamma", "state": "future_state"}
              ],
              "swarm": {
                "present": true,
                "swarm_id": "123",
                "title": "Code Audit",
                "active": true,
                "worker_count": 3,
                "working_count": 1,
                "waiting_count": 1,
                "stopped_count": 0,
                "member_count": 4
              }
            }
        """.trimIndent()

        val info = JsonCodec.decodeFromString(SessionInfo.serializer(), withSwarm)
        assertTrue(info.hasSwarm)
        assertEquals(3, info.swarmWorkers.size)
        assertEquals("working", info.swarmWorkers[0].state)
        assertEquals("unknown", info.swarmWorkers[2].state)
        assertNotNull(info.swarm)
        assertTrue(info.swarm!!.active)
        assertEquals("Code Audit", info.effectiveSwarmSummary()?.title)
        assertEquals(3, info.effectiveSwarmSummary()?.workerCount)

        // Legacy server with only swarm_workers still synthesizes a valid SwarmSummary.
        val legacyWorkersOnly = JsonCodec.decodeFromString(
            SessionInfo.serializer(),
            """{"session_id":"agy-1","swarm_workers":[{"name":"w1","state":"stopped"}]}""",
        )
        assertTrue(legacyWorkersOnly.hasSwarm)
        val synthesized = legacyWorkersOnly.effectiveSwarmSummary()
        assertNotNull(synthesized)
        assertTrue(synthesized!!.present)
        assertFalse(synthesized.active)
        assertEquals(1, synthesized.workerCount)
        assertEquals(1, synthesized.stoppedCount)

        // Older hub with no swarm fields stays equal to SessionInfo().
        val older = JsonCodec.decodeFromString(SessionInfo.serializer(), "{}")
        assertEquals(SessionInfo(), older)
        assertFalse(older.hasSwarm)
        assertNull(older.effectiveSwarmSummary())
    }
}
