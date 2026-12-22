package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.Supervision
import persona.core.contracts.Todo
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageID
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.domain.tasks.TriageStatus

class MainPipelineDockTest {
    private fun summary(
        state: RolePipelineState = RolePipelineState.Running,
        current: Int = 1,
        reworkRounds: Int = 0,
        updatedAt: String = "2026-12-21T10:00:00Z",
    ) = RolePipelineSummary(
        state = state,
        current = current,
        total = 3,
        reworkRounds = reworkRounds,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = current > 0, current = current == 0),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), done = current > 1, current = current == 1, sentBack = state == RolePipelineState.Rework),
            RolePipelineSummaryStage(
                RolePipelineStageID("s3"),
                RolePipelineStageKind.Verify,
                CollaborationRoleSlug("verifier"),
                done = current > 2,
                current = current == 2,
                verifySeats = listOf(
                    RolePipelineSummarySeat(CollaborationRoleSlug("sec"), RolePipelineSeatState.Passed),
                    RolePipelineSummarySeat(CollaborationRoleSlug("perf"), RolePipelineSeatState.Running),
                ),
            ),
        ),
        updatedAt = updatedAt,
    )

    @Test fun todoDecodesRolePipelineAndDirectionFieldsLeniently() {
        val legacy = JsonCodec.decodeFromString(Todo.serializer(), """{"id":"t-old","title":"Old"}""")
        assertNull(legacy.rolePipeline)
        assertNull(legacy.directionId)
        assertNull(legacy.effectiveDirectionId)

        val full = JsonCodec.decodeFromString(
            Todo.serializer(),
            """
            {
              "id": "t-pipe",
              "title": "Fix login crash",
              "direction_id": "dir-1",
              "effective_direction_id": "dir-eff",
              "role_pipeline": {
                "state": "rework",
                "current": 1,
                "total": 3,
                "rework_rounds": 1,
                "max_rework_rounds": 3,
                "stages": [
                  {"id":"s1","kind":"investigate","role":"scout","done":true},
                  {"id":"s2","kind":"implement","role":"coder","current":true,"sent_back":true},
                  {"id":"s3","kind":"review","role":"reviewer"}
                ],
                "updated_at": "2026-12-21T10:05:00Z"
              }
            }
            """.trimIndent(),
        )
        assertEquals(RolePipelineState.Rework, full.rolePipeline?.state)
        assertEquals(1, full.rolePipeline?.current)
        assertEquals(3, full.rolePipeline?.stages?.size)
        assertEquals("dir-1", full.directionId)
        assertEquals("dir-eff", full.effectiveDirectionId)
    }

    @Test fun scopingMatchesMainDirectionAndOrdinaryAssistant() {
        val mainTodo = Todo(id = "t1", title = "Main", origin = "main-1", manager = "m1", rolePipeline = summary())
        val effTodo = Todo(id = "t2", title = "Eff", origin = "other", manager = "m1", effectiveDirectionId = "chat-dir", rolePipeline = summary())
        val dirTodo = Todo(id = "t3", title = "Dir", origin = "other", manager = "m1", directionId = "chat-dir", rolePipeline = summary())
        val supTodo = Todo(id = "t4", title = "Sup", origin = "other", manager = "m1", supervision = Supervision(supervisor = "chat-dir"), rolePipeline = summary())
        val ordTodo = Todo(id = "t5", title = "Ord", origin = "chat-ord", manager = "m1", rolePipeline = summary())
        val otherMgr = Todo(id = "t6", title = "OtherMgr", origin = "main-1", manager = "m2", rolePipeline = summary())
        val normal = Todo(id = "t7", title = "Normal", origin = "main-1", manager = "m1")
        val done = Todo(id = "t8", title = "Done", origin = "main-1", manager = "m1", rolePipeline = summary(state = RolePipelineState.Completed))
        val all = listOf(mainTodo, effTodo, dirTodo, supTodo, ordTodo, otherMgr, normal, done)

        val mainVisible = MainPipelineDockLogic.visiblePipelines(all, "main-1", isMain = true, manager = "m1")
        assertEquals(setOf("t1", "t2", "t3", "t4", "t5"), mainVisible.map { it.todo.id }.toSet())
        assertEquals(5, MainPipelineDockLogic.activeCount(all, "main-1", isMain = true, manager = "m1"))

        val dirVisible = MainPipelineDockLogic.visiblePipelines(all, "chat-dir", isMain = false, manager = "m1")
        assertEquals(setOf("t2", "t3", "t4"), dirVisible.map { it.todo.id }.toSet())

        val ordVisible = MainPipelineDockLogic.visiblePipelines(all, "chat-ord", isMain = false, manager = "m1")
        assertEquals(listOf("t5"), ordVisible.map { it.todo.id })

        val lingerVisible = MainPipelineDockLogic.visiblePipelines(all, "main-1", isMain = true, manager = "m1", lingerIds = setOf("t8"))
        assertTrue(lingerVisible.any { it.todo.id == "t8" })
    }

    @Test fun urgencyOrderAndStoppedDetectionMatchContract() {
        val ready = Todo(id = "ready", title = "Ready", manager = "m", rolePipeline = summary(RolePipelineState.Ready, current = 0, updatedAt = "2026-12-21T10:04:00Z"))
        val running = Todo(id = "run", title = "Run", manager = "m", rolePipeline = summary(RolePipelineState.Running, current = 1, updatedAt = "2026-12-21T10:03:00Z"))
        val rework = Todo(id = "rework", title = "Rework", manager = "m", rolePipeline = summary(RolePipelineState.Rework, current = 1, reworkRounds = 1, updatedAt = "2026-12-21T10:02:00Z"))
        val review = Todo(id = "review", title = "Review", manager = "m", rolePipeline = summary(RolePipelineState.PendingReview, current = 2, updatedAt = "2026-12-21T10:05:00Z"))
        val stopped = Todo(id = "stopped", title = "Stopped", manager = "m", rolePipeline = summary(RolePipelineState.Running, current = 1, updatedAt = "2026-12-21T10:01:00Z"))

        val sorted = MainPipelineDockLogic.visiblePipelines(
            todos = listOf(ready, running, rework, review, stopped),
            conversation = "main",
            isMain = true,
            manager = "m",
            statusOf = { if (it.id == "stopped") TriageStatus.Interrupted else TriageStatus.Working },
        )
        assertEquals(listOf("stopped", "rework", "run", "ready", "review"), sorted.map { it.todo.id })
        assertEquals(RolePipelineStop.Interrupted, sorted.first().stopped)
        assertFalse(MainPipelineDockLogic.isActiveState(RolePipelineState.Completed))
        assertFalse(MainPipelineDockLogic.isActiveState(RolePipelineState.Cancelled))
        assertNull(MainPipelineDockLogic.stoppedState(RolePipelineState.PendingReview, TriageStatus.Failed))
        assertEquals(RolePipelineStop.UsageLimit, MainPipelineDockLogic.stoppedState(RolePipelineState.Running, TriageStatus.UsageLimit))
        assertEquals(RolePipelineStop.Failed, MainPipelineDockLogic.stoppedState(RolePipelineState.Ready, TriageStatus.Failed))
    }

    @Test fun hotSwapEligibilityAndRoleHandleNormalizationMatchServerRules() {
        val singleStage = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Implement, CollaborationRoleSlug("@coder"), current = true),
        )
        val parallelStage = listOf(
            RolePipelineSummaryStage(
                RolePipelineStageID("s1"),
                RolePipelineStageKind.Verify,
                CollaborationRoleSlug("@verifier"),
                current = true,
                verifySeats = listOf(RolePipelineSummarySeat(CollaborationRoleSlug("@sec"), RolePipelineSeatState.Running)),
            ),
        )
        val base = summary(RolePipelineState.Running, current = 0)
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Running)))
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Rework)))
        assertTrue(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Ready)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.NeedsUser)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.PendingReview)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = singleStage, state = RolePipelineState.Completed)))
        assertFalse(MainPipelineDockLogic.canHotSwap(base.copy(stages = parallelStage, state = RolePipelineState.Running)))

        assertEquals("@review", MainPipelineDockLogic.roleTag("review"))
        assertEquals("@review", MainPipelineDockLogic.roleTag("@review"))
        assertTrue(MainPipelineDockLogic.roleTag("coder").equals(MainPipelineDockLogic.roleTag("@Coder"), ignoreCase = true))
    }

    @Test fun managerScopingIsolatesMultipleAssistants() {
        val m1Pipe = Todo(id = "m1-p", title = "Assistant A", origin = "main-a", manager = "mgr-a", rolePipeline = summary())
        val m2Pipe = Todo(id = "m2-p", title = "Assistant B", origin = "main-b", manager = "mgr-b", rolePipeline = summary())
        val list = listOf(m1Pipe, m2Pipe)
        assertEquals(listOf("m2-p"), MainPipelineDockLogic.visiblePipelines(list, "main-b", isMain = true, manager = "mgr-b").map { it.todo.id })
        assertEquals(listOf("m1-p"), MainPipelineDockLogic.visiblePipelines(list, "main-a", isMain = true, manager = "mgr-a").map { it.todo.id })
    }
}
