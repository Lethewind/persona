package persona.core.contracts

import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVisibility

class UIPlacementVisibilityEditTest {
    private val preview = UIPlacementSnapshot(
        UIPlacementLayout(
            UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("owner")),
            UIPlacementRevision("preview"),
        ),
        UIPlacementRecommendation(digest = "recommended"),
    )
    private val target = UIPlacementTarget(
        UIPlacementScope("android:compact"), UIPlacementRegionID("core/conversation.header"), UIPlacementID("core/conversation.find"),
    )

    @Test fun aNewBindingAndItsOverrideAreOneNamedBatch() {
        val patch = UIPlacementVisibilityEdit(target, UIPlacementVisibility.Pinned, adoptBinding = true).patch(preview)
        assertEquals(Json.parseToJsonElement("""
            {
              "owner":{"kind":"hub_public","hub_scope":"test-hub","manager_id":"owner"},
              "revision":"preview",
              "operations":[
                {"op":"adopt_recommendation","revision":"preview","recommendation_digest":"recommended","confirmed":[
                  {"target":{"scope":"android:compact","region_id":"core/conversation.header","id":"core/conversation.find"},"leaf":"binding"}
                ]},
                {"op":"set_visibility","target":{"scope":"android:compact","region_id":"core/conversation.header","id":"core/conversation.find"},"visibility":"pinned"}
              ]
            }
        """), JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch))
    }

    @Test fun resetAddressesOnlyTheVisibilityOverride() {
        val patch = UIPlacementVisibilityEdit(target, visibility = null).patch(preview)
        assertEquals(Json.parseToJsonElement("""
            {
              "owner":{"kind":"hub_public","hub_scope":"test-hub","manager_id":"owner"},
              "revision":"preview",
              "operations":[
                {"op":"clear_override","target":{"scope":"android:compact","region_id":"core/conversation.header","id":"core/conversation.find"},"leaf":"visibility"}
              ]
            }
        """), JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch))
    }

    @Test fun additionalVisibilityClearsJoinTheSameAtomicPatchForSetAndReset() {
        val legacy = UIPlacementTarget(
            UIPlacementScope("android:regular"), UIPlacementRegionID("core/conversation.header"), UIPlacementID("core/conversation.find"),
        )
        val setPatch = UIPlacementVisibilityEdit(
            target = target, visibility = UIPlacementVisibility.Hidden, additionalVisibilityClears = listOf(legacy),
        ).patch(preview)
        assertEquals(
            listOf("set_visibility", "clear_override"),
            setPatch.operations.map { it.op },
        )
        assertEquals(legacy, (setPatch.operations.last() as persona.core.contracts.generated.UIPlacementClearOverride).target)

        val resetPatch = UIPlacementVisibilityEdit(
            target = target, visibility = null, additionalVisibilityClears = listOf(legacy),
        ).patch(preview)
        assertEquals(
            listOf("clear_override", "clear_override"),
            resetPatch.operations.map { it.op },
        )
    }
}
