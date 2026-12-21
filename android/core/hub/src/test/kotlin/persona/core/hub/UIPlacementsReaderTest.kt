package persona.core.hub

import java.net.InetAddress
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonObject
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.ServerEventSerializer
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementGroupedUndoEdit
import persona.core.contracts.UIPlacementPresetEdit
import persona.core.contracts.UIPlacementPresetPlan
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.CompactFocusPresetId
import persona.core.contracts.UIPlacementsChangedEvent
import persona.core.contracts.UIPlacementsFeature
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SocketHello
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementReceipt
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption
import persona.core.contracts.generated.UIPlacementVisibility

@OptIn(ExperimentalCoroutinesApi::class)
class UIPlacementsReaderTest {
    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("layout-owner"))

    @Test fun historicalAndOfflineHubsUseOnlyTheConfirmedOwnersSnapshot() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<SocketHello>()
        var response: UIPlacementSnapshot? = null
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { socket, _ ->
            reads.add(socket)
            response
        }
        assertNull(reader.state.value.snapshot)
        connection.announce(1, null, capable = false)
        runCurrent()
        assertTrue(reads.isEmpty())
        assertEquals(UIPlacementAccess.Unsupported, reader.state.value.access)

        response = layout(owner, "accepted")
        connection.announce(2, owner)
        runCurrent()
        assertEquals(response, reader.state.value.snapshot)

        response = null
        connection.announce(3, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        assertEquals(listOf(2L), reads.map { it.generation })
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()))

        response = layout(owner, "wrong-owner")
        connection.announce(4, owner.copy(managerId = UIPlacementManagerID("another-owner")))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(5, owner.copy(hubScope = "another-hub"))
        runCurrent()
        assertNull(reader.state.value.snapshot)

        response = null
        connection.announce(6, owner)
        runCurrent()
        assertEquals(layout(owner, "accepted"), reader.state.value.snapshot)
        connection.announce(7, owner, readOnly = true)
        runCurrent()
        assertNull(reader.state.value.snapshot)
        assertEquals(listOf(2L, 4L, 5L, 6L), reads.map { it.generation })
    }

    @Test fun invalidationDuringAReadQueuesAnotherAndOldSocketsCannotPopulateTheCache() = runTest {
        val connection = TestConnection()
        val reads = mutableListOf<Long>()
        val firstRead = CompletableDeferred<UIPlacementSnapshot>()
        val oldRead = CompletableDeferred<UIPlacementSnapshot>()
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { socket, _ ->
            reads.add(socket.generation)
            when {
                reads.size == 1 -> firstRead.await()
                socket.generation == 1L -> layout(owner, "fresh")
                socket.generation == 2L -> withContext(NonCancellable) { oldRead.await() }
                else -> null
            }
        }
        connection.announce(1, owner)
        runCurrent()
        val differentOwner = owner.copy(managerId = UIPlacementManagerID("shown-assistant"))
        connection.events.emit(change(differentOwner, "another"))
        connection.events.emit(change(owner, "fresh"))
        firstRead.complete(layout(owner, "stale"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
        connection.events.emit(change(owner, "fresh"))
        runCurrent()
        assertEquals(listOf(1L, 1L), reads)

        connection.announce(2, owner)
        runCurrent()
        connection.announce(3, differentOwner)
        oldRead.complete(layout(owner, "late"))
        runCurrent()
        assertNull(reader.state.value.snapshot)
        connection.announce(4, owner, capable = false)
        runCurrent()
        assertEquals(layout(owner, "fresh"), reader.state.value.snapshot)
    }

    @Test fun closingSettingsKeepsTheWriteButSwitchingOwnersDiscardsItsLateReceipt() = runTest {
        val connection = TestConnection()
        val receipts = Channel<UIPlacementReceipt>(Channel.UNLIMITED)
        val writes = mutableListOf<UIPlacementPatch>()
        val secondOwner = owner.copy(managerId = UIPlacementManagerID("second-owner"))
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, patch ->
            writes.add(patch)
            withContext(NonCancellable) { receipts.receive() }
        }) { _, target -> layout(target, "fresh") }

        connection.announce(1, owner)
        runCurrent()
        val closed = async { reader.edit(requireNotNull(reader.state.value.snapshot), visibilityEdit()) }
        runCurrent()
        closed.cancel()
        receipts.send(UIPlacementReceipt(layout(owner, "committed-after-close").layout))
        runCurrent()
        val oldPreview = requireNotNull(reader.state.value.snapshot)
        assertEquals(UIPlacementRevision("committed-after-close"), oldPreview.layout.revision)

        val switched = async { reader.edit(oldPreview, visibilityEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)
        connection.announce(2, secondOwner)
        runCurrent()
        receipts.send(UIPlacementReceipt(layout(owner, "late").layout))
        runCurrent()
        assertEquals(UIPlacementEditResult.Unavailable, switched.await())
        assertEquals(layout(secondOwner, "fresh"), reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Conflict, reader.edit(oldPreview, visibilityEdit()))
        assertEquals(listOf(owner, owner), writes.map { it.owner })
    }

    @Test fun readsAndRefreshesTheFixedOwnerOverTheProductionHttpAndSocket() = withHub {
        request("GET")
        assertEquals(layout(owner, "initial"), ready())

        getReply.set(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline"}"""))
        invalidate("offline")
        request("GET")
        val offline = reader.state.first { it.access == UIPlacementAccess.Unavailable }
        assertEquals(layout(owner, "initial"), offline.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(offline.snapshot), visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody("""{"layout":[],"recommendation":{}}"""))
        invalidate("malformed")
        request("GET")
        assertEquals(layout(owner, "initial"), reader.state.first { it.access == UIPlacementAccess.Unavailable }.snapshot)

        getReply.set(MockResponse().setBody(body(owner, "updated")))
        invalidate("updated")
        request("GET")
        assertEquals(layout(owner, "updated"), ready())
    }

    @Test fun publicPresentationUsesTheSameViewForReadsAndWrites() = withHub(presentation = true) {
        val view = "?view=ui_placements_entry_presentation_v1"
        request("GET", view)
        val preview = ready()
        assertTrue(preview.entryPresentation)
        val operation = UIPlacementSetEntryVariant(target = model, variant = UIPlacementEntryVariantID("compact"))
        patchReply.set(receipt("saved"))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, UIPlacementBatchEdit(listOf(operation))))
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH", view).body.readUtf8())
        assertEquals(operation, patch.operations.single())
        assertTrue(ready().entryPresentation)
    }

    @Test fun oldPublicViewRejectsPresentationBatchesBeforeSending() = withHub {
        request("GET")
        val preview = ready()
        val reset = UIPlacementClearOverride(target = model, leaf = UIPlacementLeaf.EntryVariant)
        val batch = UIPlacementBatchEdit(visibilityEdit().patch(preview).operations + reset)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, batch))
        assertEquals(preview, ready())
        assertNoRequests()
    }

    @Test fun privateRequestsStayOnV1EvenWhenThePublicOwnerSupportsPresentation() =
        withHub(privateManager = "work", presentation = true) {
            request("GET")
            val preview = ready()
            assertEquals(false, preview.entryPresentation)
            patchReply.set(MockResponse().setResponseCode(503))
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, promptEdit()))
            request("PATCH")
            assertNoRequests()
        }

    @Test fun presentationAloneCannotEnablePublicPlacements() = runTest {
        val connection = TestConnection()
        val reader = UIPlacementsReader(backgroundScope, connection, null, { _, _, _ -> error("Unexpected PATCH") }) { _, _ ->
            error("Unexpected GET")
        }
        connection.currentHello.value = SocketHello(1, Hello(hubId = owner.hubScope, uiPlacementsOwner = owner,
            features = listOf("ui_placements_entry_presentation_v1")))
        runCurrent()
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
    }

    @Test fun writesThePreviewedOwnerAndRevisionThenUsesTheReceipt() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(receipt("saved"))
        val edit = visibilityEdit(adoptBinding = true)
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, edit))

        val body = request("PATCH").body.readUtf8()
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(body)
        assertEquals(preview.layout.owner, patch.owner)
        assertEquals(preview.layout.revision, patch.revision)
        val adoption = patch.operations[0] as UIPlacementAdoptRecommendation
        assertEquals(preview.layout.revision, adoption.revision)
        assertEquals(preview.recommendation.digest, adoption.recommendationDigest)
        assertEquals(edit.target, adoption.confirmed.single().target)
        val visibility = patch.operations[1] as UIPlacementSetVisibility
        assertEquals(edit.target, visibility.target)
        assertEquals(UIPlacementVisibility.Pinned, visibility.visibility)
        assertEquals(UIPlacementRevision("saved"), ready().layout.revision)
        assertNoRequests()
    }

    @Test fun bothCodedConflictsAndAnUncoded409ReadOnceWithoutReplaying() = withHub {
        request("GET")
        val rejections = listOf(
            MockResponse().setResponseCode(409),
            MockResponse().setResponseCode(400).setBody("""{"code":"revision_conflict","reread":true}"""),
            MockResponse().setResponseCode(400).setBody("""{"code":"recommendation_conflict","reread":true}"""),
        )
        rejections.forEachIndexed { index, reply ->
            val preview = ready()
            val revision = "current-$index"
            patchReply.set(reply)
            getReply.set(MockResponse().setBody(body(owner, revision)))
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit(adoptBinding = true)))
            request("PATCH")
            request("GET")
            assertEquals(UIPlacementRevision(revision), ready().layout.revision)
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, visibilityEdit()))
            assertNoRequests()
        }
        patchReply.set(receipt("new-choice"))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(ready(), visibilityEdit()))
        request("PATCH")
        assertEquals(UIPlacementRevision("new-choice"), ready().layout.revision)
    }

    @Test fun groupedAdoptionReadbackAlignsTheProtectedUndoMarkerWithTheCommitRevision() = withHub {
        getReply.set(MockResponse().setBody(body(owner, "base")))
        request("GET")
        val preview = ready()
        patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementReceipt.serializer(),
            UIPlacementReceipt(
                layout(owner, "adopted").layout,
                UIPlacementProtectedUndo(
                    revision = UIPlacementRevision("adopted"),
                    scopes = listOf(UIPlacementScope("global")),
                ),
            ))))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, visibilityEdit(adoptBinding = true)))

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertTrue(patch.operations.any { it is UIPlacementAdoptRecommendation })
        val after = ready()
        assertEquals(UIPlacementRevision("adopted"), after.layout.revision)
        assertEquals(UIPlacementRevision("adopted"), after.protectedUndo?.revision)
        assertEquals(listOf(UIPlacementScope("global")), after.protectedUndo?.scopes)
        // The marker must be bound to the exact revision the projection and subsequent undo use.
        assertEquals(after.layout.revision, after.protectedUndo?.revision)
        assertNoRequests()
    }

    @Test fun presetPatchCarriesPresetIdAndReceiptKeepsCatalogAndUndoTag() = withHub {
        val presetId = CompactFocusPresetId
        val presetSnapshot = UIPlacementSnapshot(
            layout = UIPlacementLayout(owner, UIPlacementRevision("base")),
            recommendation = UIPlacementRecommendation(
                digest = "digest-1",
                presets = listOf(UIPlacementPreset(id = presetId)),
            ),
        )
        getReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), presetSnapshot)))
        request("GET")
        val preview = ready()
        assertTrue(preview.recommendation.presets?.any { it.id == presetId } == true)

        val plan = UIPlacementPresetPlan(
            available = true,
            presetId = presetId,
            scope = UIPlacementScope("android:compact"),
            revision = UIPlacementRevision("base"),
            operations = listOf(
                UIPlacementSetVisibility(
                    target = UIPlacementTarget(
                        scope = UIPlacementScope("global"),
                        regionId = UIPlacementRegionID("core/message"),
                        id = UIPlacementID("core/message.background-activity"),
                    ),
                    visibility = UIPlacementVisibility.Hidden,
                ),
            ),
        )
        val presetReceipt = MockResponse().setBody(
            JsonCodec.encodeToString(
                UIPlacementReceipt.serializer(),
                UIPlacementReceipt(
                    layout(owner, "applied").layout,
                    UIPlacementProtectedUndo(
                        revision = UIPlacementRevision("applied"),
                        presetId = presetId,
                    ),
                ),
            ),
        )
        patchReply.set(presetReceipt)
        assertEquals(UIPlacementEditResult.Saved, reader.edit(preview, UIPlacementPresetEdit(plan)))

        val rawPatch = request("PATCH").body.readUtf8()
        assertTrue(rawPatch.contains("\"preset_id\":\"compact_focus\""))
        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(rawPatch)
        assertEquals(presetId, patch.presetId)
        assertEquals(UIPlacementRevision("base"), patch.revision)

        val after = ready()
        assertEquals(presetId, after.protectedUndo?.presetId)
        // The receipt merge only replaces layout/protected_undo, so the advertised catalog survives the save.
        assertTrue(after.recommendation.presets?.any { it.id == presetId } == true)
        assertNoRequests()
    }

    @Test fun sameManagerAdoptThenUndoChainsTheReadbackSnapshotsWithoutAReread() = withHub {
        getReply.set(MockResponse().setBody(body(owner, "base")))
        request("GET")
        val base = ready()

        // Grouped adoption commits at "adopted" and returns the bound marker.
        patchReply.set(MockResponse().setBody(JsonCodec.encodeToString(UIPlacementReceipt.serializer(),
            UIPlacementReceipt(layout(owner, "adopted").layout,
                UIPlacementProtectedUndo(UIPlacementRevision("adopted"))))))
        assertEquals(UIPlacementEditResult.Saved, reader.edit(base, visibilityEdit(adoptBinding = true)))
        val adoptPatch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertTrue(adoptPatch.operations.any { it is UIPlacementAdoptRecommendation })
        val adopted = ready()
        assertEquals(UIPlacementRevision("adopted"), adopted.layout.revision)
        assertEquals(UIPlacementRevision("adopted"), adopted.protectedUndo?.revision)

        // Undo from that same reader state restores the pre-image at "restored" with no marker.
        patchReply.set(receipt("restored"))
        assertEquals(UIPlacementEditResult.Saved,
            reader.edit(adopted, UIPlacementGroupedUndoEdit(requireNotNull(adopted.protectedUndo).revision)))
        val undoPatch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), undoPatch.revision)
        assertEquals(UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")),
            undoPatch.operations.single())
        val restored = ready()
        assertEquals(UIPlacementRevision("restored"), restored.layout.revision)
        assertNull(restored.protectedUndo)
        // Neither successful write needed a follow-up read.
        assertNoRequests()
    }

    @Test fun protectedUndoRestoresThePreAdoptionSnapshotAndClearsTheMarker() = withHub {
        getReply.set(MockResponse().setBody(bodyWithUndo(owner, "adopted", "adopted")))
        request("GET")
        val preview = ready()
        assertEquals(UIPlacementRevision("adopted"), preview.protectedUndo?.revision)

        // The undo receipt carries the exact pre-adoption image under a fresh revision and no marker.
        patchReply.set(receipt("restored"))
        val outcome = reader.edit(preview, UIPlacementGroupedUndoEdit(requireNotNull(preview.protectedUndo).revision))
        assertEquals(UIPlacementEditResult.Saved, outcome)

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), patch.revision)
        assertEquals(
            UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")),
            patch.operations.single(),
        )
        val restored = ready()
        assertEquals(UIPlacementRevision("restored"), restored.layout.revision)
        assertNull(restored.protectedUndo)
        assertNoRequests()
    }

    @Test fun staleProtectedUndoConflictRereadsTheNewestSnapshotWithoutReplaying() = withHub {
        getReply.set(MockResponse().setBody(bodyWithUndo(owner, "adopted", "adopted")))
        request("GET")
        val stale = ready()

        patchReply.set(MockResponse().setResponseCode(409)
            .setBody("""{"code":"revision_conflict","reread":true}"""))
        // A concurrent edit advanced the revision; its read no longer carries the stale marker.
        getReply.set(MockResponse().setBody(body(owner, "concurrent")))
        assertEquals(UIPlacementEditResult.Conflict,
            reader.edit(stale, UIPlacementGroupedUndoEdit(UIPlacementRevision("adopted"))))

        val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
        assertEquals(UIPlacementRevision("adopted"), patch.revision)
        assertEquals(UIPlacementUndoGroupedAdoption(revision = UIPlacementRevision("adopted")), patch.operations.single())
        request("GET")
        val newest = ready()
        assertEquals(UIPlacementRevision("concurrent"), newest.layout.revision)
        assertNull(newest.protectedUndo)

        // The stale preview is no longer the shown snapshot, so it cannot overwrite the newer edit.
        assertEquals(UIPlacementEditResult.Conflict,
            reader.edit(stale, UIPlacementGroupedUndoEdit(UIPlacementRevision("adopted"))))
        assertNoRequests()
    }

    @Test fun oldHubReadStateOmittingProtectedUndoLoadsReadyWithNoMarker() = withHub {
        // The GET shape predates protected_undo but still carries the canonical layout and recommendation.
        getReply.set(MockResponse().setBody("""
            {"layout":{"owner":${ownerJson(owner)},"revision":"legacy","baseline":[],"overrides":[]},
             "recommendation":{"digest":"legacy-digest","baseline":[]},"effective":[]}
        """.trimIndent()))
        request("GET")
        val snapshot = ready()
        assertEquals(UIPlacementRevision("legacy"), snapshot.layout.revision)
        assertEquals("legacy-digest", snapshot.recommendation.digest)
        assertNull(snapshot.protectedUndo)
        // An old Hub receipt without the marker must not leave a marker from a previous read.
        patchReply.set(receipt("legacy-next"))
        val adopted = layout(owner, "legacy")
        assertEquals(UIPlacementEditResult.Saved, reader.edit(snapshot, visibilityEdit()))
        request("PATCH")
        assertNull(ready().protectedUndo)
        assertNoRequests()
    }

    @Test fun a503DuringSaveKeepsTheLastLayoutAndBlocksWritesUntilAReadSucceeds() = withHub {
        request("GET")
        val preview = ready()
        patchReply.set(MockResponse().setResponseCode(503))
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        request("PATCH")
        assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
        assertEquals(preview, reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(preview, visibilityEdit()))
        assertNoRequests()

        getReply.set(MockResponse().setBody(body(owner, "back-online")))
        reader.refresh()
        request("GET")
        assertEquals(UIPlacementRevision("back-online"), ready().layout.revision)
    }

    @Test fun a404OnThePublicRouteDropsTheCachedPreviewAndBlocksEdits() = withHub {
        request("GET")
        val previous = ready()
        getReply.set(MockResponse().setResponseCode(404))
        reader.refresh()
        request("GET")
        assertNull(reader.state.first { it.access == UIPlacementAccess.Unsupported }.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(previous, visibilityEdit()))
        assertNoRequests()
    }

    @Test fun historicalHubDoesNotReceivePlacementRequests() = withHub(capable = false) {
        val state = reader.state.first { it.access == UIPlacementAccess.Unsupported }
        assertNull(state.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(layout(owner, "cached"), visibilityEdit()))
        assertNoRequests()
    }

    @Test fun privateReadsRetireAcrossASwitchAndSwitchBackEvenIfBothPicksConflate() = runTest {
        val connection = TestConnection()
        val selected = AssistantManagerChoice
        selected.choose("test-hub", "first", "default")
        try {
            val late = CompletableDeferred<UIPlacementSnapshot>()
            val reads = mutableListOf<UIPlacementOwnerRef>()
            val cancelled = mutableListOf<UIPlacementOwnerRef>()
            val reader = UIPlacementsReader(backgroundScope, connection, selected.current, { _, _, _ -> error("Unexpected PATCH") }) { _, target ->
                reads += target
                when {
                    reads.size == 1 -> withContext(NonCancellable) { late.await() }
                    reads.size == 3 -> try {
                        CompletableDeferred<UIPlacementSnapshot>().await()
                    } finally {
                        cancelled += target
                    }
                    else -> layout(target, "fresh-${reads.size}")
                }
            }
            connection.announce(1, owner)
            runCurrent()
            val first = privateOwner("first")
            val second = privateOwner("second")
            assertEquals(listOf(first), reads)
            val initial = selected.current.value.generation
            selected.pick("second")
            selected.pick("first")
            assertTrue(selected.current.value.generation > initial)
            late.complete(layout(first, "stale"))
            runCurrent()
            assertEquals(listOf(first, first), reads)
            assertEquals(layout(first, "fresh-2"), reader.state.value.snapshot)
            assertEquals(selected.current.value, reader.state.value.assistant)

            connection.events.emit(SavedPromptsEvent("second"))
            connection.events.emit(change(owner, "public"))
            runCurrent()
            assertEquals(2, reads.size)
            connection.events.emit(SavedPromptsEvent("first"))
            runCurrent()
            assertEquals(listOf(first, first, first), reads)

            selected.pick("second")
            runCurrent()
            assertEquals(listOf(first), cancelled)
            assertEquals(layout(second, "fresh-4"), reader.state.value.snapshot)
        } finally {
            selected.reset()
        }
    }

    @Test fun switchingAssistantCancelsTheEditAndLeavesTheNewAssistantUntouched() = runTest {
        val connection = TestConnection()
        val selection = MutableStateFlow(AssistantManagerChoice.Choice("test-hub", "first"))
        val receipt = CompletableDeferred<UIPlacementReceipt>()
        val sent = mutableListOf<UIPlacementOwnerRef>()
        val reader = UIPlacementsReader(backgroundScope, connection, selection, { _, owner, patch ->
            assertEquals(owner, patch.owner)
            sent += owner
            withContext(NonCancellable) { receipt.await() }
        }) { _, owner -> layout(owner, "current") }
        connection.announce(1, owner)
        runCurrent()
        val stale = requireNotNull(reader.state.value.snapshot)
        val saving = async { reader.edit(stale, promptEdit()) }
        runCurrent()
        assertEquals(UIPlacementAccess.Saving, reader.state.value.access)
        selection.value = selection.value.copy(manager = "second", generation = 1)
        receipt.complete(UIPlacementReceipt(layout(privateOwner("first"), "late").layout))
        runCurrent()
        assertEquals(UIPlacementEditResult.Unavailable, saving.await())
        assertEquals(layout(privateOwner("second"), "current"), reader.state.value.snapshot)
        assertEquals(UIPlacementEditResult.Conflict, reader.edit(stale, promptEdit()))
        assertEquals(listOf(privateOwner("first")), sent)
    }

    @Test fun privateRouteCanWriteWithoutThePublicManagerAndRereadsOnceOnConflict() =
        withHub(capable = false, privateManager = "work", announceOwner = true) {
            request("GET")
            val preview = ready()
            val edit = promptEdit()
            patchReply.set(MockResponse().setResponseCode(409))
            getReply.set(MockResponse().setBody(body(responseOwner, "current")))
            assertEquals(UIPlacementEditResult.Conflict, reader.edit(preview, edit))
            val patch = JsonCodec.decodeFromString<UIPlacementPatch>(request("PATCH").body.readUtf8())
            assertEquals(responseOwner, patch.owner)
            assertEquals(preview.layout.revision, patch.revision)
            val adopt = patch.operations[0] as UIPlacementAdoptRecommendation
            assertEquals(preview.recommendation.digest, adopt.recommendationDigest)
            assertEquals(edit.target, adopt.confirmed.single().target)
            val set = patch.operations[1] as UIPlacementSetVisibility
            assertEquals("android:compact", set.target.scope.raw)
            assertEquals("saved-prompt/fill_draft/one", set.target.id?.raw)
            request("GET")
            assertEquals(layout(responseOwner, "current"), ready())
            assertNoRequests()

            patchReply.set(MockResponse().setResponseCode(503))
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(ready(), edit))
            request("PATCH")
            assertEquals(UIPlacementAccess.Unavailable, reader.state.value.access)
            assertEquals(UIPlacementEditResult.Unavailable, reader.edit(requireNotNull(reader.state.value.snapshot), edit))
            assertNoRequests()
        }

    @Test fun privateLayoutOnAnOldHubIsReadOnlyAndDoesNotProbeTheRoute() = withHub(capable = false, privateManager = "work") {
        assertNull(reader.state.first { it.access == UIPlacementAccess.Unsupported }.snapshot)
        assertEquals(UIPlacementEditResult.Unavailable, reader.edit(layout(responseOwner, "unused"), promptEdit()))
        assertNoRequests()
    }

    private fun withHub(
        capable: Boolean = true,
        privateManager: String? = null,
        announceOwner: Boolean = capable,
        presentation: Boolean = false,
        block: suspend LiveHub.() -> Unit,
    ) = runBlocking(RequestManager("shown-assistant")) {
        val requests = Channel<RecordedRequest>(Channel.UNLIMITED)
        val sockets = Channel<WebSocket>(Channel.UNLIMITED)
        val responseOwner = privateManager?.let(::privateOwner) ?: owner
        val path = privateManager?.let { "/api/v1/managers/$it/navigation/placements" } ?: "/api/v1/navigation/placements"
        val getReply = AtomicReference(MockResponse().setBody(body(responseOwner, "initial")))
        val patchReply = AtomicReference(MockResponse().setResponseCode(500))
        val features = JsonCodec.encodeToString(buildList {
            if (capable) add("ui_placements_v1")
            if (presentation) add("ui_placements_entry_presentation_v1")
        })
        val ownerField = if (announceOwner) ""","ui_placements_owner":${ownerJson(owner)}""" else ""
        MockWebServer().use { server ->
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.requestUrl?.encodedPath) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":$features$ownerField}""")
                            if (UIPlacementsFeature in request.requestUrl?.queryParameter("features").orEmpty().split(',')) {
                                val _ = sockets.trySend(webSocket)
                            }
                        }
                    })
                    path -> {
                        val _ = requests.trySend(request)
                        if (request.method == "PATCH") patchReply.get() else getReply.get()
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
            server.start(InetAddress.getLoopbackAddress(), 0)
            val origin = server.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress).build().toString().trimEnd('/')
            OkHttpHubConnection(
                HubConnectionConfig("test-hub", null, "test-token", listOf(Endpoint(origin, "test")), "test"),
                HubNetwork("online"),
            ).use { connection ->
                val scope = CoroutineScope(coroutineContext + SupervisorJob())
                try {
                    val selection = privateManager?.let { MutableStateFlow(AssistantManagerChoice.Choice("test-hub", it)) }
                    val reader = UIPlacementsReader(scope, connection, selection)
                    withTimeout(10_000) {
                        LiveHub(reader, sockets.receive(), requests, getReply, patchReply, path, responseOwner).block()
                    }
                } finally {
                    scope.cancel()
                }
            }
        }
    }

    private inner class LiveHub(
        val reader: UIPlacementsReader,
        private val socket: WebSocket,
        private val requests: Channel<RecordedRequest>,
        val getReply: AtomicReference<MockResponse>,
        val patchReply: AtomicReference<MockResponse>,
        private val path: String,
        val responseOwner: UIPlacementOwnerRef,
    ) {
        suspend fun request(method: String, query: String = ""): RecordedRequest = requests.receive().also {
            assertEquals(method, it.method)
            assertEquals(path + query, it.path)
            assertNull(it.getHeader("X-Persona-Manager"))
        }

        suspend fun ready() = requireNotNull(reader.state.first { it.access == UIPlacementAccess.Ready }.snapshot)

        fun invalidate(revision: String) {
            assertTrue(socket.send(JsonCodec.encodeToString(ServerEventSerializer, change(owner, revision))))
        }

        fun assertNoRequests() = assertTrue(requests.tryReceive().isFailure)
    }

    private val model = UIPlacementTarget(UIPlacementScope("android:compact"), UIPlacementRegionID("core/composer.actions"), UIPlacementID("core/composer.model"))

    private fun visibilityEdit(adoptBinding: Boolean = false) = UIPlacementVisibilityEdit(
        UIPlacementTarget(UIPlacementScope("android:regular"), UIPlacementRegionID("core/conversation.header"), UIPlacementID("core/conversation.find")),
        UIPlacementVisibility.Pinned,
        adoptBinding,
    )

    private fun privateOwner(manager: String) =
        UIPlacementOwnerRef(UIPlacementOwnerKind.AssistantPrivate, owner.hubScope, UIPlacementManagerID(manager))

    private fun promptEdit() = UIPlacementVisibilityEdit(
        UIPlacementTarget(UIPlacementScope("android:compact"), UIPlacementRegionID("core/composer.saved-prompts"),
            UIPlacementID("saved-prompt/fill_draft/one")),
        UIPlacementVisibility.Pinned,
        adoptBinding = true,
    )

    private fun receipt(revision: String) = MockResponse().setBody(
        JsonCodec.encodeToString(UIPlacementReceipt.serializer(), UIPlacementReceipt(layout(owner, revision).layout)),
    )

    private fun layout(owner: UIPlacementOwnerRef, revision: String) =
        UIPlacementSnapshot(UIPlacementLayout(owner, UIPlacementRevision(revision)), UIPlacementRecommendation(digest = "recommended"))

    private fun ownerJson(owner: UIPlacementOwnerRef) = JsonCodec.encodeToString(UIPlacementOwnerRef.serializer(), owner)

    private fun body(owner: UIPlacementOwnerRef, revision: String): String {
        return JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), layout(owner, revision))
    }

    private fun bodyWithUndo(owner: UIPlacementOwnerRef, revision: String, undoRevision: String): String {
        val snapshot = layout(owner, revision).copy(protectedUndo = UIPlacementProtectedUndo(
            revision = UIPlacementRevision(undoRevision),
            scopes = listOf(UIPlacementScope("global")),
        ))
        return JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), snapshot)
    }

    private fun change(owner: UIPlacementOwnerRef, revision: String): ServerEvent = UIPlacementsChangedEvent(
        UIPlacementInvalidation(owner, UIPlacementRevision(revision), listOf(UIPlacementScope("global"))),
    )

    private class TestConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val currentHello = MutableStateFlow<SocketHello?>(null)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = false

        fun announce(generation: Long, owner: UIPlacementOwnerRef?, capable: Boolean = true, readOnly: Boolean = false) {
            currentHello.value = SocketHello(generation, Hello(
                features = if (capable) listOf(UIPlacementsFeature) else emptyList(),
                hubId = owner?.hubScope ?: "legacy-hub",
                uiPlacementsOwner = owner,
                readOnly = readOnly,
            ))
        }
    }
}
