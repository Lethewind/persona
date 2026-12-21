package persona.core.contracts

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantConfigUpdateSerializer

/**
 * Regression for #36078: AssistantConfigUpdate's 88-field generated serializer was one
 * >10k-code-unit deserialize() that ART leaves interpreted. It is now split into nine small
 * projection groups behind [AssistantConfigUpdateSerializer]. The split must not lose,
 * rename or reorder a wire field, so the flattened descriptor is pinned to the exact wire
 * names in declaration order. Behavior round-trips are covered by AssistantSetupTest and the
 * other AssistantConfigUpdate contract suites.
 */
class AssistantConfigUpdateSplitSerializerTest {
    private val expectedWireNames = listOf(
        "machine_id", "launcher", "timezone", "timezone_picked", "notes", "main",
        "main_tasks_quiet", "main_background_folded", "recent_task_chats",
        "conversation_tag_filters", "conversation_groups", "next_suggestions",
        "main_supervises_own_tasks", "close_ended_terminals", "default_permission_mode",
        "agent_card_supervision", "agent_cards_to_owner", "owner_reply_approval",
        "persistent_owner_action_cards", "owner_reply_approval_phrases",
        "conversation_order", "dashboards", "auto_supervision_messages",
        "auto_supervision_mode", "supervision_digest_enabled",
        "supervision_batch_minutes", "supervision_todo_interval_minutes",
        "supervision_dedup_window_minutes", "memory_extension_standing_bytes",
        "memory_dreaming", "orchestration_policy", "prompt_runtime_slim",
        "prompt_context_dedup", "prompt_worker_slim", "schedule_conclusion_relay",
        "schedule_launcher_fallback", "confirm_autonomous", "tasks_kernel",
        "expected_tasks_kernel", "timeline_highlights", "expected_timeline_highlights",
        "agents_highlights", "expected_agents_highlights", "collaboration_roles",
        "expected_collaboration_roles", "visual_answers_density",
        "expected_visual_answers_density", "intelligent_ui_v1",
        "expected_intelligent_ui_v1", "kb_topics", "todos_v2_auto_seen",
        "todos_v2_pending_review_sla_hours", "todos_v2_can_wait_sla_hours",
        "todos_v2_fold_children", "todos_v2_quiet_hours",
        "todos_v2_digest_window_minutes", "interject_background",
        "park_watch_auto_approve", "readonly_mode", "start_requested_tasks",
        "delivery_gate", "task_lessons", "agent_auto_naming", "agent_auto_naming_max",
        "agent_auto_naming_interval_hours", "cache_keepalive", "cache_keepalive_minutes",
        "cache_keepalive_max", "task_workspace_preference",
        "fold_routine_relay_replies", "agent_tasks", "inbox_signals",
        "inbox_todo_forward", "idle_close_hours", "archive_closed_days",
        "claude_interactive", "wait_until", "accept_goal_landing_check",
        "accept_unlanded_followup_required", "handoff_requires_structure",
        "main_compact_window", "idle_auto_compact", "idle_auto_compact_minutes",
        "idle_auto_compact_tokens", "agy_idle_auto_compact",
        "agy_idle_auto_compact_minutes", "agy_idle_auto_compact_tokens",
        "idle_release_minutes",
    )

    @Test fun flattenedDescriptorKeepsAll88WireNamesInOrder() {
        val descriptor = AssistantConfigUpdateSerializer.descriptor
        assertEquals(88, descriptor.elementsCount)
        val actual = (0 until descriptor.elementsCount).map { descriptor.getElementName(it) }
        assertEquals(expectedWireNames, actual)
    }

    @Test fun emptyUpdateSerializesToEmptyObject() {
        val element = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, AssistantConfigUpdate())
        assertEquals(emptySet<String>(), element.jsonObject.keys)
    }

    @Test fun fieldsFromEveryGroupRoundTripThroughTheFlatSerializer() {
        // One representative scalar/enum/list/FieldUpdate field per projection group plus the
        // two new #35900 fields, encoded through the custom flat serializer and decoded back.
        val update = AssistantConfigUpdate(
            machineId = "machine-1",
            mainTasksQuiet = true,
            defaultPermissionMode = "plan",
            agentCardSupervision = "all",
            agentCardsToOwner = false,
            supervisionBatchMinutes = 15,
            memoryDreaming = true,
            orchestrationPolicy = persona.core.contracts.api.OrchestrationPolicy.Autonomous,
            promptRuntimeSlim = true,
            confirmAutonomous = true,
            tasksKernel = persona.core.contracts.api.FieldUpdate.Clear,
            timelineHighlights = true,
            visualAnswersDensity = "compact",
            intelligentUiV1 = true,
            kbTopics = false,
            todosV2AutoSeen = "off",
            interjectBackground = true,
            parkWatchAutoApprove = true,
            agentAutoNaming = true,
            cacheKeepalive = false,
            taskWorkspacePreference = "ws",
            idleCloseHours = 6,
            waitUntil = true,
            acceptGoalLandingCheck = true,
            mainCompactWindow = 30,
            idleAutoCompactTokens = 12000,
            agyIdleAutoCompact = true,
            idleReleaseMinutes = 45,
            conversationOrder = listOf("a", "b"),
        )
        val json = JsonCodec.encodeToJsonElement(AssistantConfigUpdateSerializer, update).jsonObject
        // Clear writes explicit JSON null even with explicitNulls=false semantics.
        assertTrue("tasks_kernel must be present as null for FieldUpdate.Clear", json.containsKey("tasks_kernel"))
        assertEquals(JsonNull, json["tasks_kernel"])
        assertEquals("machine-1", json.getValue("machine_id").jsonPrimitive.content)
        assertEquals("autonomous", json.getValue("orchestration_policy").jsonPrimitive.content)

        val decoded = JsonCodec.decodeFromJsonElement(AssistantConfigUpdateSerializer, json)
        assertEquals(update, decoded)
    }

    @Test fun decodesUnknownKeysAlongsideAllKnownFieldsWithoutDroppingSiblings() {
        val json = buildJsonObject {
            put("machine_id", kotlinx.serialization.json.JsonPrimitive("m"))
            put("unknown_future_flag", kotlinx.serialization.json.JsonPrimitive(true))
            put("idle_release_minutes", kotlinx.serialization.json.JsonPrimitive(20))
        }
        val decoded = JsonCodec.decodeFromJsonElement(AssistantConfigUpdateSerializer, json)
        assertEquals("m", decoded.machineId)
        assertEquals(20, decoded.idleReleaseMinutes)
    }

    @Test fun strictJsonAcceptsKnownFieldsOwnedByOtherProjectionGroups() {
        // ma-review P2: with ignoreUnknownKeys=false (including a default Json), each
        // projection must not mistake another group's known wire key for an unknown key.
        val strict = Json { ignoreUnknownKeys = false }
        val json = buildJsonObject {
            put("main_tasks_quiet", true)
            put("orchestration_policy", "autonomous")
            put("idle_release_minutes", 45)
        }
        val decoded = strict.decodeFromJsonElement(AssistantConfigUpdateSerializer, json)
        assertEquals(true, decoded.mainTasksQuiet)
        assertEquals(persona.core.contracts.api.OrchestrationPolicy.Autonomous, decoded.orchestrationPolicy)
        assertEquals(45, decoded.idleReleaseMinutes)
    }

    @Test fun strictJsonStillRejectsGenuinelyUnknownTopLevelKeys() {
        val strict = Json { ignoreUnknownKeys = false }
        val json = buildJsonObject {
            put("machine_id", "m")
            put("unknown_future_flag", true)
        }
        try {
            val _ = strict.decodeFromJsonElement(AssistantConfigUpdateSerializer, json)
            fail("strict Json must reject a key absent from the flattened 88-name descriptor")
        } catch (expected: kotlinx.serialization.SerializationException) {
            assertTrue(expected.message.orEmpty().contains("unknown_future_flag"))
        }
    }
}
