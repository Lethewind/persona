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
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.project
import persona.feature.chat.ConversationHeaderAction as HeaderAction

/**
 * Slice 2B parity for grouped adoption and protected undo. The three snapshots are the exact shapes the Manager
 * returns on read: before the grouped adoption, the receipt/readback after it (with the revision-bound marker), and
 * the restored pre-image after undo. The host projections must track those shapes exactly like the Web projection.
 */
class GroupedAdoptionProtectedUndoProjectionTest {
    private val phone = UIPlacementScope("android:compact")
    private val global = UIPlacementScope("global")
    private val headerRegion = conversationHeader.id
    private val footerRegion = MessageFooterAction.region.id

    @Test fun headerProjectionAdoptsTheGroupedBindingThenRestoresThePreImageOnUndo() {
        val before = headerSnapshot(revision = "base", adopted = false, marker = null)
        val adopted = headerSnapshot(
            revision = "adopted",
            adopted = true,
            marker = UIPlacementProtectedUndo(revision = UIPlacementRevision("adopted"), scopes = listOf(global)),
        )
        val undone = headerSnapshot(revision = "restored", adopted = false, marker = null)

        val form = UIPlacementFormFactor.Compact
        val find = HeaderAction.Find

        // Before adoption the Web-saved layout has no Android binding for Find, so the host projection excludes it.
        val beforeProjection = before.project(conversationHeader, form)
        assertFalse(beforeProjection.entries.any { it.id == find.id })
        val beforeHost = ConversationHeaderPlacement(before, form)
        assertEquals(HeaderAction.Find.defaultVisibility, beforeHost.choice(find))
        // The missing Android binding makes the first edit an explicit grouped adoption.
        val beforeTarget = requireNotNull(beforeHost.target(find))
        val beforePatch = requireNotNull(beforeTarget.change(UIPlacementVisibility.Pinned)).patch(before)
        assertTrue(beforePatch.operations.any { it is persona.core.contracts.generated.UIPlacementAdoptRecommendation })
        assertFalse(beforeHost.pinned(HeaderAction.entries.toSet()).contains(find))

        // Readback after the grouped adopt_recommendation: binding and the pinned visibility project on Android,
        // and the protected-undo marker is aligned with the committed revision.
        assertEquals(UIPlacementRevision("adopted"), adopted.protectedUndo?.revision)
        assertEquals(adopted.layout.revision, adopted.protectedUndo?.revision)
        val adoptedProjection = adopted.project(conversationHeader, form)
        val adoptedEntry = adoptedProjection.entries.single { it.id == find.id }
        assertEquals(UIPlacementVisibility.Pinned, adoptedEntry.visibility)
        assertTrue("android" in adoptedEntry.binding?.hosts.orEmpty())
        val adoptedHost = ConversationHeaderPlacement(adopted, form)
        assertEquals(UIPlacementVisibility.Pinned, adoptedHost.choice(find))
        assertTrue(adoptedHost.pinned(HeaderAction.entries.toSet()).contains(find))

        // Undo restores the exact pre-image under a fresh revision and clears the marker; Find leaves the projection.
        assertNull(undone.protectedUndo)
        val undoneProjection = undone.project(conversationHeader, form)
        assertFalse(undoneProjection.entries.any { it.id == find.id })
        val undoneHost = ConversationHeaderPlacement(undone, form)
        assertEquals(HeaderAction.Find.defaultVisibility, undoneHost.choice(find))
        assertFalse(undoneHost.pinned(HeaderAction.entries.toSet()).contains(find))
    }

    @Test fun messageFooterProjectionFollowsTheSameAdoptAndUndoCycle() {
        val form = UIPlacementFormFactor.Compact
        val forward = MessageFooterAction.Forward
        val before = footerSnapshot(revision = "base", adopted = false)
        val adopted = footerSnapshot(revision = "adopted", adopted = true)
        val undone = footerSnapshot(revision = "restored", adopted = false)

        assertFalse(before.project(MessageFooterAction.region, form).entries.any { it.id == forward.id })
        val beforeHost = ChatActionPlacement(before, form, MessageFooterAction.region)
        assertEquals(forward.defaultVisibility, beforeHost.choice(forward))

        val adoptedHost = ChatActionPlacement(adopted, form, MessageFooterAction.region)
        val adoptedEntry = adopted.project(MessageFooterAction.region, form).entries.single { it.id == forward.id }
        assertEquals(UIPlacementVisibility.Pinned, adoptedEntry.visibility)
        assertTrue("android" in adoptedEntry.binding?.hosts.orEmpty())
        assertEquals(UIPlacementVisibility.Pinned, adoptedHost.choice(forward))

        assertFalse(undone.project(MessageFooterAction.region, form).entries.any { it.id == forward.id })
        val undoneHost = ChatActionPlacement(undone, form, MessageFooterAction.region)
        assertEquals(forward.defaultVisibility, undoneHost.choice(forward))
    }

    @Test fun staleMarkerOnANewerRevisionDoesNotProjectAsUndoableAndKeepsNewerLayout() {
        // The server hides the marker once the revision moves; a client that still has a stale marker must not let it
        // alter the projection. Projection itself reads only layout, so the newer layout wins regardless of the marker.
        val newer = headerSnapshot(revision = "concurrent", adopted = true,
            marker = UIPlacementProtectedUndo(revision = UIPlacementRevision("adopted"), scopes = listOf(global)))
        val projection = newer.project(conversationHeader, UIPlacementFormFactor.Compact)
        assertTrue(projection.entries.any { it.id == HeaderAction.Find.id })
        assertEquals(UIPlacementRevision("concurrent"), newer.layout.revision)
    }

    private fun headerSnapshot(revision: String, adopted: Boolean, marker: UIPlacementProtectedUndo?): UIPlacementSnapshot {
        val recommendation = UIPlacementRecommendation(
            digest = "header-digest",
            baseline = listOf(UIPlacementBucket(global, headerRegion, entries = HeaderAction.entries.map {
                UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), it.defaultVisibility)
            })),
        )
        val baseline = buildList {
            // The pre-existing Web-saved layout binds every header action except the newly offered Android binding.
            add(UIPlacementBucket(global, headerRegion, entries = HeaderAction.entries.map { action ->
                val hosts = if (action == HeaderAction.Find && !adopted) listOf("web") else listOf("android")
                UIPlacementEntry(action.id, UIPlacementBinding(hosts = hosts), action.defaultVisibility)
            }))
            if (adopted) {
                // adopt_recommendation writes the confirmed binding into the client-scope baseline layer.
                add(UIPlacementBucket(phone, headerRegion, entries = listOf(
                    UIPlacementEntry(HeaderAction.Find.id, UIPlacementBinding(hosts = listOf("android"))),
                )))
            }
        }
        val overrides = if (adopted) listOf(
            // The same batch's set_visibility pins the newly adopted action in the client-scope override layer.
            UIPlacementBucket(phone, headerRegion, entries = listOf(
                UIPlacementEntry(HeaderAction.Find.id, visibility = UIPlacementVisibility.Pinned),
            )),
        ) else emptyList()
        return UIPlacementSnapshot(
            layout = UIPlacementLayout(revision = UIPlacementRevision(revision), baseline = baseline, overrides = overrides),
            recommendation = recommendation,
            protectedUndo = marker,
        )
    }

    private fun footerSnapshot(revision: String, adopted: Boolean): UIPlacementSnapshot {
        val recommendation = UIPlacementRecommendation(
            digest = "footer-digest",
            baseline = listOf(UIPlacementBucket(global, footerRegion, entries = MessageFooterAction.entries.map {
                UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("android")), it.defaultVisibility)
            })),
        )
        val baseline = buildList {
            add(UIPlacementBucket(global, footerRegion, entries = MessageFooterAction.entries.map { action ->
                val hosts = if (action == MessageFooterAction.Forward && !adopted) listOf("web") else listOf("android")
                UIPlacementEntry(action.id, UIPlacementBinding(hosts = hosts), action.defaultVisibility)
            }))
            if (adopted) add(UIPlacementBucket(phone, footerRegion, entries = listOf(
                UIPlacementEntry(MessageFooterAction.Forward.id, UIPlacementBinding(hosts = listOf("android"))),
            )))
        }
        val overrides = if (adopted) listOf(UIPlacementBucket(phone, footerRegion, entries = listOf(
            UIPlacementEntry(MessageFooterAction.Forward.id, visibility = UIPlacementVisibility.Pinned),
        ))) else emptyList()
        return UIPlacementSnapshot(
            layout = UIPlacementLayout(revision = UIPlacementRevision(revision), baseline = baseline, overrides = overrides),
            recommendation = recommendation,
        )
    }
}
