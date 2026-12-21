package persona.core.contracts

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption

class UIPlacementProtectedUndoTest {
    private val ownerJson = """{"kind":"hub_public","hub_scope":"hub","manager_id":"layout-owner"}"""

    @Test fun readStateCarriesTheProtectedUndoMarkerAndRevision() {
        val snapshot = JsonCodec.decodeFromString<UIPlacementSnapshot>("""
            {
              "layout": {"owner": $ownerJson, "revision": "adopted-7", "baseline": [], "overrides": []},
              "recommendation": {"digest": "digest-1"},
              "effective": [],
              "protected_undo": {"revision": "adopted-7", "scopes": ["global", "android:compact"]}
            }
        """)
        assertEquals(UIPlacementRevision("adopted-7"), snapshot.layout.revision)
        assertEquals(
            UIPlacementProtectedUndo(
                revision = UIPlacementRevision("adopted-7"),
                scopes = listOf(UIPlacementScope("global"), UIPlacementScope("android:compact")),
            ),
            snapshot.protectedUndo,
        )
    }

    @Test fun oldHubReadStateWithoutProtectedUndoDecodesToNullWithoutNoise() {
        val json = """
            {
              "layout": {"owner": $ownerJson, "revision": "old-rev", "baseline": [], "overrides": []},
              "recommendation": {"digest": "old-digest"},
              "effective": []
            }
        """
        val snapshot = JsonCodec.decodeFromString<UIPlacementSnapshot>(json)
        assertEquals(UIPlacementRevision("old-rev"), snapshot.layout.revision)
        assertEquals("old-digest", snapshot.recommendation.digest)
        assertNull(snapshot.protectedUndo)
        // Re-encoding keeps the absent marker absent.
        val encoded = JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), snapshot)
        assertNull(Json.parseToJsonElement(encoded).jsonObject["protected_undo"])
    }

    @Test fun oldHubReceiptWithoutProtectedUndoClearsAnyStaleMarker() {
        val receipt = JsonCodec.decodeFromString<UIPlacementReceipt>("""
            {"layout": {"owner": $ownerJson, "revision": "next", "baseline": [], "overrides": []}}
        """)
        assertEquals(UIPlacementRevision("next"), receipt.layout.revision)
        assertNull(receipt.protectedUndo)
    }

    @Test fun undoEditBuildsTheRevisionBoundSingletonOperation() {
        val preview = JsonCodec.decodeFromString<UIPlacementSnapshot>("""
            {
              "layout": {"owner": $ownerJson, "revision": "adopted-7", "baseline": [], "overrides": []},
              "recommendation": {"digest": "digest-1"},
              "protected_undo": {"revision": "adopted-7"}
            }
        """)
        val edit = UIPlacementGroupedUndoEdit(requireNotNull(preview.protectedUndo).revision)
        val patch = edit.patch(preview)
        assertEquals(preview.layout.owner, patch.owner)
        // The patch base revision is the revision the client read; the op carries the marker's commit revision.
        assertEquals(UIPlacementRevision("adopted-7"), patch.revision)
        assertEquals(
            UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted-7")),
            patch.operations.single(),
        )
        assertEquals(Json.parseToJsonElement("""
            {
              "owner": $ownerJson,
              "revision": "adopted-7",
              "operations": [{"op": "undo_grouped_adoption", "revision": "adopted-7"}]
            }
        """), JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch))
    }

    @Test fun staleMarkerStillBuildsTheRequestSoTheServerCanReturnRereadConflict() {
        val preview = JsonCodec.decodeFromString<UIPlacementSnapshot>("""
            {
              "layout": {"owner": $ownerJson, "revision": "concurrent-9", "baseline": [], "overrides": []},
              "recommendation": {"digest": "digest-1"},
              "protected_undo": {"revision": "adopted-7"}
            }
        """)
        val patch = UIPlacementGroupedUndoEdit(UIPlacementRevision("adopted-7")).patch(preview)
        assertEquals(UIPlacementRevision("concurrent-9"), patch.revision)
        assertEquals(UIPlacementRevision("adopted-7"),
            (patch.operations.single() as UIPlacementUndoGroupedAdoption).revision)
    }
}
