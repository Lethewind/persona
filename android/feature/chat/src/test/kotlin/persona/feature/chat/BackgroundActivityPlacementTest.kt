package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.domain.tasks.BackgroundActivityFold
import persona.core.moduleapi.UIPlacementFormFactor

/**
 * #36137 Phase 3B: the chat fold reads the governed `core/message.background-activity` leaf through the same
 * host/window projection as every other placement. A Hub that omits the leaf yields null and the caller falls
 * back to the canonical `assistant.main_background_folded` boolean.
 */
class BackgroundActivityPlacementTest {
    private val id = MessageProcessBlock.BackgroundActivity.id
    private val regionId = MessageProcessBlock.region.id

    private fun snapshot(visibility: UIPlacementVisibility?): UIPlacementSnapshot {
        val catalog = visibility?.let {
            listOf(
                UIPlacementBucket(
                    UIPlacementScope("global"), regionId,
                    entries = listOf(
                        UIPlacementEntry(id, UIPlacementBinding(hosts = listOf("android")), it),
                    ),
                ),
            )
        }.orEmpty()
        return UIPlacementSnapshot(
            UIPlacementLayout(baseline = catalog),
            UIPlacementRecommendation("background-catalog", catalog),
        )
    }

    @Test fun hiddenLeafProjectsToFoldedAndPinnedLeafToExpanded() {
        val hidden = snapshot(UIPlacementVisibility.Hidden)
        assertEquals(UIPlacementVisibility.Hidden, hidden.backgroundActivityVisibility(UIPlacementFormFactor.Compact))
        assertEquals(UIPlacementVisibility.Hidden, hidden.backgroundActivityVisibility(UIPlacementFormFactor.Regular))
        // The effective fold flag: hidden folds regardless of the legacy value; pinned expands.
        assertTrue(BackgroundActivityFold.folds(
            hidden.backgroundActivityVisibility(UIPlacementFormFactor.Compact), legacyFolded = false,
        ))
        val pinned = snapshot(UIPlacementVisibility.Pinned)
        assertEquals(UIPlacementVisibility.Pinned, pinned.backgroundActivityVisibility(UIPlacementFormFactor.Compact))
        assertFalse(BackgroundActivityFold.folds(
            pinned.backgroundActivityVisibility(UIPlacementFormFactor.Compact), legacyFolded = true,
        ))
    }

    @Test fun hubWithoutTheLeafFallsBackToTheLegacyBoolean() {
        val oldHub = snapshot(null)
        assertNull(oldHub.backgroundActivityVisibility(UIPlacementFormFactor.Compact))
        // Default legacy (omitted switch) is folded; an explicit legacy false expands.
        assertTrue(BackgroundActivityFold.folds(null, legacyFolded = true))
        assertFalse(BackgroundActivityFold.folds(null, legacyFolded = false))
    }

    @Test fun androidCompactOverrideWinsOverTheGlobalCatalog() {
        val catalog = listOf(
            UIPlacementBucket(
                UIPlacementScope("global"), regionId,
                entries = listOf(UIPlacementEntry(id, UIPlacementBinding(hosts = listOf("android")),
                    UIPlacementVisibility.Hidden)),
            ),
            UIPlacementBucket(
                UIPlacementScope("android:compact"), regionId,
                entries = listOf(UIPlacementEntry(id, visibility = UIPlacementVisibility.Pinned)),
            ),
        )
        val snapshot = UIPlacementSnapshot(
            UIPlacementLayout(baseline = catalog),
            UIPlacementRecommendation("background-catalog", catalog),
        )
        assertEquals(UIPlacementVisibility.Pinned, snapshot.backgroundActivityVisibility(UIPlacementFormFactor.Compact))
        assertEquals(UIPlacementVisibility.Hidden, snapshot.backgroundActivityVisibility(UIPlacementFormFactor.Regular))
    }
}
