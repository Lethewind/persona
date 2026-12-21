package persona.core.contracts

import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelRole
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.TaskCoreWireDefects

class PlanPermissionContractTest {
    @Test fun decodesPlanPermissionReviewAndStripsReadOnlyTaskFields() {
        val raw = """
            {
              "permissions": [
                {
                  "requested": "auto",
                  "effective": "bypassPermissions",
                  "source": "agent",
                  "revision": "rev-1",
                  "allowed_modes": ["default", "auto", "bypassPermissions"],
                  "machine": "m-studio",
                  "role_id": "builder",
                  "role": "Builder",
                  "workspace": "/Users/me/app",
                  "launcher": "claude",
                  "host": "herdr",
                  "agent": "claude",
                  "model": "claude-sonnet"
                }
              ],
              "ready_count": 1,
              "blocked_count": 0
            }
        """.trimIndent()
        val review = JsonCodec.decodeFromString<PlanPermissionReview>(raw)
        assertEquals(1, review.readyCount)
        assertEquals(0, review.blockedCount)
        val first = review.permissions.single()
        assertTrue(first.isReady)
        assertEquals("builder", first.roleId)
        assertEquals("Builder", first.role)
        assertEquals("herdr", first.host)
        assertEquals(listOf("default", "auto", "bypassPermissions"), first.allowedModes)

        val skippedJson = """{"permissions":[{"allowed_modes":null}],"ready_count":0,"blocked_count":0}"""
        val skipped = JsonCodec.decodeFromString<PlanPermissionReview>(skippedJson)
        assertEquals(emptyList<String>(), skipped.permissions.single().allowedModes)

        val task = PlanTask(
            title = "Fix auth",
            prompt = "Fix it",
            machine = "m-studio",
            cwd = "/Users/me/app",
            permission = "auto",
            permissionDeferred = true,
            permissionConfirmation = first,
            nativePermission = "auto",
        )
        val encoded = JsonCodec.encodeToString(task)
        assertFalse(encoded.contains("permission_deferred"))
        assertFalse(encoded.contains("permission_confirmation"))
        assertFalse(encoded.contains("native_permission"))

        val pipedJson = """
            {
              "title": "Ship feature",
              "prompt": "Build it",
              "machine": "m-studio",
              "cwd": "/app",
              "role_pipeline": {
                "enabled": true,
                "stages": [
                  {"kind": "investigate", "role": "@codeinsight"},
                  {"kind": "implement", "role": "@dev"},
                  {"kind": "review", "role": "@review"}
                ]
              }
            }
        """.trimIndent()
        val piped = JsonCodec.decodeFromString<PlanTask>(pipedJson)
        assertTrue(piped.rolePipeline?.enabled == true)
        assertEquals(
            listOf(RolePipelineStageKind.Investigate, RolePipelineStageKind.Implement, RolePipelineStageKind.Review),
            piped.rolePipeline?.stages?.map { it.kind },
        )
        assertEquals(
            listOf(CollaborationRoleSlug("@codeinsight"), CollaborationRoleSlug("@dev"), CollaborationRoleSlug("@review")),
            piped.rolePipeline?.stages?.map { it.role },
        )
        assertFalse(JsonCodec.encodeToString(piped).contains("role_pipeline"))

        val unknownEvents = mutableListOf<Pair<String, String>>()
        val prevHook = TaskCoreWireDefects.unknownEnum
        TaskCoreWireDefects.unknownEnum = { enumName, rawValue -> unknownEvents.add(enumName to rawValue) }
        try {
            val future = JsonCodec.decodeFromString<PlanTask>(
                """{"title":"Ship","prompt":"Build","machine":"m","cwd":"/app","role_pipeline":{"enabled":true,"stages":[{"kind":"future_stage","role":"@scout"}]}}""",
            )
            assertEquals(RolePipelineStageKind.Unknown("future_stage"), future.rolePipeline?.stages?.single()?.kind)
            assertEquals(CollaborationRoleSlug("@scout"), future.rolePipeline?.stages?.single()?.role)
            assertEquals(listOf("RolePipelineStageKind" to "future_stage"), unknownEvents)
        } finally {
            TaskCoreWireDefects.unknownEnum = prevHook
        }
    }

    @Test fun taskPlanTracksDeferredTasksAsPendingStart() {
        val deferredPlan = TaskPlan(
            id = "p-1",
            state = "started",
            tasks = listOf(
                PlanTask(title = "A", todoId = "t-1"),
                PlanTask(title = "B", permissionDeferred = true),
            ),
        )
        assertTrue(deferredPlan.hasDeferredTasks)
        assertTrue(deferredPlan.isPendingStart)
        assertEquals(1, deferredPlan.pendingTaskCount)

        val completePlan = TaskPlan(
            id = "p-2",
            state = "started",
            tasks = listOf(PlanTask(title = "A", todoId = "t-1")),
        )
        assertFalse(completePlan.hasDeferredTasks)
        assertFalse(completePlan.isPendingStart)
        assertEquals(0, completePlan.pendingTaskCount)
    }

    @Test fun decodesEffectivePermissionAndSupervisionFields() {
        val purposeJson = """
            {
              "id": "agent.new",
              "name": "New Agent",
              "kind": "launcher",
              "fields": ["permission_mode"],
              "effective_permission": {
                "mode": "auto",
                "source_kind": "global_default",
                "source_label": "Agent default"
              }
            }
        """.trimIndent()
        val purpose = JsonCodec.decodeFromString<ModelPurpose>(purposeJson)
        assertEquals("auto", purpose.effectivePermission?.mode)
        assertEquals("global_default", purpose.effectivePermission?.sourceKind)

        val roleJson = """
            {
              "launcher": "claude",
              "display_name": "Reviewer",
              "effective_permission": {
                "mode": "default",
                "source_kind": "explicit",
                "source_label": "Role override"
              }
            }
        """.trimIndent()
        val role = JsonCodec.decodeFromString<ModelRole>(roleJson)
        assertEquals("default", role.effectivePermission?.mode)

        val cfg = JsonCodec.decodeFromString<AssistantConfig>("""{"agent_card_supervision":"supervised","agent_cards_to_owner":false}""")
        assertEquals("supervised", cfg.agentCardSupervision)
        assertEquals(false, cfg.agentCardsToOwner)

        val update = JsonCodec.encodeToString(AssistantConfigUpdate(agentCardSupervision = "off"))
        assertTrue(update.contains(""""agent_card_supervision":"off""""))
        assertNull(cfg.defaultPermissionMode)
    }
}
