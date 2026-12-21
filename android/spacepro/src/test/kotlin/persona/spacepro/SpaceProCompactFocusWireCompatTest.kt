package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.planCompactFocusPreset
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.SESSION_REVIEW_FEATURE
import persona.core.contracts.Session
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.AgentToolbar
import persona.spacepro.ui.SpatialEntries

/**
 * PICO Space Pro does not yet host a spatial placement editor, so the Compact Focus wire extension is locked at the
 * compatibility boundary instead: native spatial defaults and managed host boundaries stay pinned, and old/new Hub
 * placement payloads decode, plan and degrade without crashing. The file-level governed/excluded surface is enforced
 * by the repository governance scripts (`scripts/test/test_ui_page_exemptions.py`).
 */
class SpaceProCompactFocusWireCompatTest {
    private val androidCompact = UIPlacementScope("android:compact")

    private val ownerJson = """{"kind":"hub_public","hub_scope":"hub","manager_id":"layout-owner"}"""

    private fun decode(json: String): UIPlacementSnapshot =
        JsonCodec.decodeFromString<UIPlacementSnapshot>(json)

    @Test fun nativeSpatialDefaultsAndManagedHostBoundaryStayPinned() {
        // The native opt-in workbench catalog is unaffected by placement preset wire members.
        assertEquals(
            listOf(
                persona.spacepro.state.HubWebDestination.Inbox,
                persona.spacepro.state.HubWebDestination.Todos,
                persona.spacepro.state.HubWebDestination.Knowledge,
                persona.spacepro.state.HubWebDestination.TokenUsage,
                persona.spacepro.state.HubWebDestination.Machines,
                persona.spacepro.state.HubWebDestination.Extensions,
            ),
            SpatialEntries.workbenches,
        )
        assertEquals(
            listOf(R.string.spacepro_quick_chip_summarize_diff, R.string.spacepro_quick_chip_run_tests),
            SpatialEntries.reviewPrompts,
        )

        // The managed boundary: review needs both the host tool and the matching Hub capability. New preset fields
        // cannot open a tool on a host that does not declare it.
        val agent = Session(machineId = "m", sessionId = "a")
        val capable = SpatialUiState(hubFeatures = setOf(SESSION_REVIEW_FEATURE))
        val futureOnly = SpatialUiState(hubFeatures = setOf("future-tool"))
        for (toolbar in listOf(AgentToolbar.Row, AgentToolbar.Inspector, AgentToolbar.Detached)) {
            // Review exists only on the inspector and detached hosts; the row host has no review tool.
            assertEquals(toolbar != AgentToolbar.Row, toolbar.canReview(capable, agent))
            assertFalse(toolbar.canReview(futureOnly, agent))
            assertFalse(toolbar.canReview(capable, agent.copy(assistant = true)))
        }
        assertEquals(false, AgentToolbar.Detached.popOut)
    }

    @Test fun oldHubWithoutPresetsOrPresetUndoDecodesToNullsAndPlansUnavailable() {
        val snapshot = decode(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "old-rev", "baseline": [], "overrides": []},
              "recommendation": {"digest": "old-digest"},
              "protected_undo": {"revision": "old-rev", "scopes": ["global"]}
            }
            """.trimIndent(),
        )
        assertNull(snapshot.recommendation.presets)
        assertNull(snapshot.protectedUndo?.presetId)

        val plan = planCompactFocusPreset(snapshot, androidCompact)
        assertFalse(plan.available)
        assertTrue(plan.operations.isEmpty())

        // The read-only fallback keeps the decoded snapshot but is never Ready, so no preset entry can write.
        val readOnly = UIPlacementEditorState(snapshot, UIPlacementAccess.ReadOnly)
        assertEquals(UIPlacementAccess.ReadOnly, readOnly.access)
        assertFalse(readOnly.access == UIPlacementAccess.Ready)
        assertEquals(snapshot, readOnly.snapshot)
    }

    @Test fun hubWithoutPlacementsFeatureUsesTheUnsupportedContractName() {
        // The negotiated capability name is unchanged; a Hello missing it is the legacy/unsupported path.
        assertEquals("ui_placements_v1", UIPlacementsFeature)
    }

    @Test fun newHubCompactFocusPresetDecodesPresetAndUndoTagAndPlansStably() {
        val baselineJson = """[
                  {"scope":"global","region_id":"core/conversation.header","limit":4,"entries":[
                    {"id":"core/conversation.files","visibility":"pinned","binding":{"hosts":["android"]}},
                    {"id":"core/conversation.new-chat","visibility":"pinned","binding":{"hosts":["android"]}}
                  ]},
                  {"scope":"global","region_id":"core/message.process-blocks","entries":[
                    {"id":"core/message.background-activity","visibility":"pinned","binding":{"hosts":["android"]}}
                  ]}
                ]"""
        val snapshot = decode(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "rev-7",
                "baseline": $baselineJson,
                "overrides": []},
              "recommendation": {"digest": "digest-7", "baseline": $baselineJson, "presets": [
                {"id":"compact_focus","overrides":[
                  {"scope":"global","region_id":"core/conversation.header","limit":2,"entries":[
                    {"id":"core/conversation.files","visibility":"more"},
                    {"id":"core/conversation.new-chat","visibility":"more"}
                  ]},
                  {"scope":"global","region_id":"core/message.process-blocks","entries":[
                    {"id":"core/message.background-activity","visibility":"hidden"}
                  ]}
                ]}
              ]},
              "protected_undo": {"revision":"rev-7","preset_id":"compact_focus","scopes":["global","android:compact"]}
            }
            """.trimIndent(),
        )
        assertEquals(CompactFocusPresetId, snapshot.recommendation.presets?.single()?.id)
        assertEquals(CompactFocusPresetId, snapshot.protectedUndo?.presetId)

        val plan = planCompactFocusPreset(snapshot, androidCompact)
        assertTrue(plan.available)
        assertEquals(UIPlacementPresetID("compact_focus"), plan.presetId)
        // The product-wide background leaf stays global; the other Android leaves target the client scope.
        val background = plan.changes.single { it.entryId?.raw == "core/message.background-activity" }
        assertEquals(UIPlacementScope("global"), background.targetScope)
        assertTrue(plan.changes.all { it.entryId?.raw != "core/conversation.files" || it.targetScope == androidCompact })
        assertTrue(plan.operations.isNotEmpty())

        // A read-only state with the new payload still projects the pure plan without any crash, while the write gate
        // stays closed until the hub is writable.
        val readOnly = UIPlacementEditorState(snapshot, UIPlacementAccess.ReadOnly)
        val readOnlyPlan = planCompactFocusPreset(readOnly.snapshot, androidCompact)
        assertTrue(readOnlyPlan.available)
        assertFalse(readOnly.access == UIPlacementAccess.Ready)
    }

    @Test fun unknownFuturePresetIdIsUnavailableRatherThanCrashing() {
        val snapshot = decode(
            """
            {
              "layout": {"owner": $ownerJson, "revision": "rev", "baseline": [], "overrides": []},
              "recommendation": {"digest": "d", "presets": [{"id":"future_preset","overrides":[]}]}
            }
            """.trimIndent(),
        )
        val plan = planCompactFocusPreset(snapshot, androidCompact, UIPlacementPresetID("compact_focus"))
        assertFalse(plan.available)
        assertTrue(plan.operations.isEmpty())
    }
}
