package persona.core.contracts

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetLimit
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementVisibility

class UIPlacementPresetPlanTest {
    private val owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "test-hub", UIPlacementManagerID("owner"))
    private val global = UIPlacementScope("global")
    private val androidCompact = UIPlacementScope("android:compact")
    private val androidRegular = UIPlacementScope("android:regular")

    private val headerRegion = UIPlacementRegionID("core/conversation.header")
    private val chromeRegion = UIPlacementRegionID("core/conversation.chrome")
    private val processRegion = UIPlacementRegionID("core/message.process-blocks")
    private val convListRegion = UIPlacementRegionID("core/navigation.sidebar-conversations")
    private val agentsRegion = UIPlacementRegionID("core/navigation.sidebar-agents")

    private val filesId = UIPlacementID("core/conversation.files")
    private val newChatId = UIPlacementID("core/conversation.new-chat")
    private val relationBarId = UIPlacementID("core/conversation.relation-bar")
    private val bgActivityId = UIPlacementID("core/message.background-activity")

    private fun entry(id: UIPlacementID, visibility: UIPlacementVisibility, hosts: List<String> = listOf("android")) =
        persona.core.contracts.generated.UIPlacementEntry(
            id = id,
            visibility = visibility,
            binding = persona.core.contracts.generated.UIPlacementBinding(hosts = hosts),
        )

    private val compactFocusPreset = UIPlacementPreset(
        id = CompactFocusPresetId,
        overrides = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                scope = global, regionId = headerRegion, limit = 2,
                entries = listOf(
                    entry(filesId, UIPlacementVisibility.More),
                    entry(newChatId, UIPlacementVisibility.More),
                ),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                scope = global, regionId = chromeRegion,
                entries = listOf(
                    entry(relationBarId, UIPlacementVisibility.Hidden, hosts = listOf("web")),
                ),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                scope = global, regionId = processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Hidden)),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                scope = global, regionId = convListRegion, limit = 3,
            ),
        ),
    )

    private fun snapshot(
        presets: List<UIPlacementPreset>? = listOf(compactFocusPreset),
        overrides: List<persona.core.contracts.generated.UIPlacementBucket> = emptyList(),
        omitNewChatFromBaseline: Boolean = false,
        bgBaselineVisibility: UIPlacementVisibility = UIPlacementVisibility.Pinned,
        digest: String = "digest-1",
    ): UIPlacementSnapshot {
        // The recommendation always advertises the full catalog; the accepted layout baseline may not yet include a
        // newly available entry, which the preset applies through adopt_recommendation.
        val recommendationBaseline = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                global, headerRegion, limit = 4,
                entries = listOf(entry(filesId, UIPlacementVisibility.Pinned), entry(newChatId, UIPlacementVisibility.Pinned)),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                global, chromeRegion,
                entries = listOf(entry(relationBarId, UIPlacementVisibility.Pinned, hosts = listOf("web"))),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                global, processRegion, entries = listOf(entry(bgActivityId, bgBaselineVisibility)),
            ),
            persona.core.contracts.generated.UIPlacementBucket(global, convListRegion, limit = 5),
        )
        val layoutBaseline = recommendationBaseline.map { bucket ->
            if (bucket.regionId == headerRegion && omitNewChatFromBaseline) {
                bucket.copy(entries = bucket.entries?.filterNot { it.id == newChatId })
            } else bucket
        }
        return UIPlacementSnapshot(
            layout = UIPlacementLayout(owner, UIPlacementRevision("rev-1"), baseline = layoutBaseline, overrides = overrides),
            recommendation = UIPlacementRecommendation(
                digest = digest, baseline = recommendationBaseline, presets = presets,
            ),
        )
    }

    /**
     * Isolated preset state where every Android-applicable leaf already matches except the global background-activity
     * entry, whose accepted layout binding is a legacy web-only binding ([bgVisibility] is its projected value). The
     * current recommendation binding still hosts Android, so the leaf is applicable and must be adopted.
     */
    private fun legacyWebOnlyGlobalSnapshot(bgVisibility: UIPlacementVisibility): UIPlacementSnapshot {
        val recommendationBaseline = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                global, headerRegion, limit = 2,
                entries = listOf(
                    entry(filesId, UIPlacementVisibility.More),
                    entry(newChatId, UIPlacementVisibility.More),
                ),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                global, chromeRegion,
                entries = listOf(entry(relationBarId, UIPlacementVisibility.Pinned, hosts = listOf("web"))),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                global, processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Hidden, hosts = listOf("web", "android"))),
            ),
            persona.core.contracts.generated.UIPlacementBucket(global, convListRegion, limit = 3),
        )
        val layoutBaseline = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                global, headerRegion, limit = 2,
                entries = listOf(
                    entry(filesId, UIPlacementVisibility.More),
                    entry(newChatId, UIPlacementVisibility.More),
                ),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                global, processRegion,
                entries = listOf(entry(bgActivityId, bgVisibility, hosts = listOf("web"))),
            ),
            persona.core.contracts.generated.UIPlacementBucket(global, convListRegion, limit = 3),
        )
        return UIPlacementSnapshot(
            layout = UIPlacementLayout(owner, UIPlacementRevision("rev-1"), baseline = layoutBaseline, overrides = emptyList()),
            recommendation = UIPlacementRecommendation(
                digest = "digest-1", baseline = recommendationBaseline, presets = listOf(compactFocusPreset),
            ),
        )
    }

    @Test fun oldHubWithoutPresetsUnknownPresetOrNullSnapshotAreUnavailableWithoutOperations() {
        val oldHub = snapshot(presets = null)
        val oldPlan = planCompactFocusPreset(oldHub, androidCompact)
        assertFalse(oldPlan.available)
        assertTrue(oldPlan.operations.isEmpty())
        assertTrue(oldPlan.changes.isEmpty())

        val unknown = planCompactFocusPreset(snapshot(), androidCompact, UIPlacementPresetID("future_preset"))
        assertFalse(unknown.available)
        assertTrue(unknown.operations.isEmpty())

        val missing = planCompactFocusPreset(null, androidCompact)
        assertFalse(missing.available)
        assertTrue(missing.operations.isEmpty())
        assertEquals(UIPlacementRevision(""), missing.revision)
    }

    @Test fun plansRealAndroidScopedDiffsAndPinsTheGlobalSwitchToGlobal() {
        val plan = planCompactFocusPreset(snapshot(), androidCompact)
        assertTrue(plan.available)
        assertEquals(CompactFocusPresetId, plan.presetId)
        assertEquals(androidCompact, plan.scope)
        assertEquals(UIPlacementRevision("rev-1"), plan.revision)
        // The web-only chrome leaf has no android binding and is skipped entirely.
        assertTrue(plan.changes.none { it.entryId == relationBarId })
        assertEquals(1, plan.globalChangeCount)

        val bgChange = plan.changes.single { it.entryId == bgActivityId }
        assertEquals(global, bgChange.targetScope)
        assertTrue(bgChange.isGlobalProductSwitch)
        assertEquals("pinned", bgChange.currentValue)
        assertEquals("hidden", bgChange.targetValue)

        val limitChange = plan.changes.single { it.regionId == headerRegion && it.leaf == UIPlacementLeaf.Limit }
        assertEquals(androidCompact, limitChange.targetScope)
        assertEquals("4", limitChange.currentValue)
        assertEquals("2", limitChange.targetValue)

        val filesChange = plan.changes.single { it.entryId == filesId }
        assertEquals(androidCompact, filesChange.targetScope)

        // Atomic operations carry explicit scopes.
        val bgOp = plan.operations.filterIsInstance<UIPlacementSetVisibility>().single { it.target.id == bgActivityId }
        assertEquals(global, bgOp.target.scope)
        assertEquals(UIPlacementVisibility.Hidden, bgOp.visibility)
        val limitOp = plan.operations.filterIsInstance<UIPlacementSetLimit>().single { it.target.regionId == headerRegion }
        assertEquals(androidCompact, limitOp.target.scope)
        assertEquals(2, limitOp.limit)
    }

    @Test fun clearsLegacyNarrowShadowsOfTheGlobalLeafAtomically() {
        val overrides = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                androidCompact, processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Pinned)),
            ),
            persona.core.contracts.generated.UIPlacementBucket(
                UIPlacementScope("compact"), processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Hidden)),
            ),
        )
        val plan = planCompactFocusPreset(snapshot(overrides = overrides), androidCompact)
        val clears = plan.operations.filterIsInstance<UIPlacementClearOverride>()
        assertEquals(2, clears.size)
        assertEquals(
            setOf(androidCompact, UIPlacementScope("compact")),
            clears.map { it.target.scope }.toSet(),
        )
        // The global write is still emitted because the global layer remains pinned.
        assertTrue(plan.operations.any { it is UIPlacementSetVisibility && it.target.id == bgActivityId && it.target.scope == global })
        assertTrue(plan.changes.single { it.entryId == bgActivityId }.overwritesUserOverride)
    }

    @Test fun globalAlreadyAtTargetStillConvergesLegacyShadowsWithClearsOnly() {
        val overrides = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                androidRegular, processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Pinned)),
            ),
        )
        val plan = planCompactFocusPreset(
            snapshot(bgBaselineVisibility = UIPlacementVisibility.Hidden, overrides = overrides),
            androidCompact,
        )
        // No global set is needed, but the shadow is cleared so the global hidden value projects.
        assertTrue(plan.operations.none { it is UIPlacementSetVisibility && it.target.id == bgActivityId })
        val clear = plan.operations.single { it is UIPlacementClearOverride } as UIPlacementClearOverride
        assertEquals(androidRegular, clear.target.scope)
        assertEquals(bgActivityId, clear.target.id)
        assertFalse(plan.isEmpty)
    }

    @Test fun legacyWebOnlyGlobalBindingAtTargetVisibilityStillAdoptsAndroidBinding() {
        // Regression for the round-1 P2: a legacy global background-activity entry whose binding lists only web
        // carries the hidden visibility, but Android has no adopted binding. The old GlobalScope host check treated
        // the non-empty web-only hosts as adopted and early-returned, emitting no adoption at all.
        val plan = planCompactFocusPreset(
            legacyWebOnlyGlobalSnapshot(UIPlacementVisibility.Hidden),
            androidCompact,
        )
        assertTrue(plan.available)
        assertFalse(plan.isEmpty)

        val bgChange = plan.changes.single { it.entryId == bgActivityId }
        assertTrue(bgChange.requiresBindingAdoption)
        assertEquals("hidden", bgChange.currentValue)
        assertEquals("hidden", bgChange.targetValue)

        val adopt = plan.operations.filterIsInstance<UIPlacementAdoptRecommendation>().single()
        val confirmation = adopt.confirmed.single { it.target.id == bgActivityId }
        assertEquals(global, confirmation.target.scope)
        assertEquals(UIPlacementLeaf.Binding, confirmation.leaf)
        // The legacy value is already hidden, so adoption is the only operation: no redundant visibility write.
        assertTrue(plan.operations.none {
            it is UIPlacementSetVisibility && it.target.id == bgActivityId
        })
    }

    @Test fun legacyWebOnlyGlobalBindingWithPinnedVisibilityAdoptsAndWritesHidden() {
        val plan = planCompactFocusPreset(
            legacyWebOnlyGlobalSnapshot(UIPlacementVisibility.Pinned),
            androidCompact,
        )
        assertTrue(plan.available)
        assertFalse(plan.isEmpty)

        val bgChange = plan.changes.single { it.entryId == bgActivityId }
        assertTrue(bgChange.requiresBindingAdoption)
        assertEquals("pinned", bgChange.currentValue)
        assertEquals("hidden", bgChange.targetValue)

        val adopt = plan.operations.filterIsInstance<UIPlacementAdoptRecommendation>().single()
        assertTrue(adopt.confirmed.any {
            it.target.id == bgActivityId && it.target.scope == global &&
                it.leaf == UIPlacementLeaf.Binding
        })
        val write = plan.operations.filterIsInstance<UIPlacementSetVisibility>()
            .single { it.target.id == bgActivityId }
        assertEquals(global, write.target.scope)
        assertEquals(UIPlacementVisibility.Hidden, write.visibility)
    }

    @Test fun alreadyMatchingLayoutPlansNoOperations() {
        // Every leaf the Android client applies already matches: non-global leaves at androidCompact, global at global.
        val overrides = listOf(
            persona.core.contracts.generated.UIPlacementBucket(
                androidCompact, headerRegion, limit = 2,
                entries = listOf(entry(filesId, UIPlacementVisibility.More), entry(newChatId, UIPlacementVisibility.More)),
            ),
            persona.core.contracts.generated.UIPlacementBucket(global, processRegion,
                entries = listOf(entry(bgActivityId, UIPlacementVisibility.Hidden))),
            persona.core.contracts.generated.UIPlacementBucket(androidCompact, convListRegion, limit = 3),
        )
        val plan = planCompactFocusPreset(
            snapshot(bgBaselineVisibility = UIPlacementVisibility.Hidden, overrides = overrides),
            androidCompact,
        )
        assertTrue(plan.changes.toString(), plan.changes.isEmpty())
        assertTrue(plan.operations.toString(), plan.operations.isEmpty())
        assertTrue(plan.isEmpty)
    }

    @Test fun unadoptedEntryPrependsOneAdoptRecommendationBeforeLeafWrites() {
        val plan = planCompactFocusPreset(snapshot(omitNewChatFromBaseline = true), androidCompact)
        val adopt = plan.operations.first() as UIPlacementAdoptRecommendation
        assertEquals(UIPlacementRevision("rev-1"), adopt.revision)
        assertEquals("digest-1", adopt.recommendationDigest)
        val confirmation = adopt.confirmed.single { it.target.id == newChatId }
        assertEquals(androidCompact, confirmation.target.scope)
        assertEquals(persona.core.contracts.generated.UIPlacementLeaf.Binding, confirmation.leaf)
        assertTrue(plan.operations.any {
            it is UIPlacementSetVisibility && it.target.id == newChatId && it.target.scope == androidCompact
        })
        assertTrue(plan.changes.single { it.entryId == newChatId }.requiresBindingAdoption)
    }

    @Test fun presetEditBuildsOneAtomicPatchTaggedWithPresetIdAndUndoCarriesNone() {
        val snapshot = snapshot()
        val plan = planCompactFocusPreset(snapshot, androidCompact)
        val patch = UIPlacementPresetEdit(plan).patch(snapshot)
        assertEquals(owner, patch.owner)
        assertEquals(UIPlacementRevision("rev-1"), patch.revision)
        assertEquals(CompactFocusPresetId, patch.presetId)
        assertEquals(plan.operations, patch.operations)

        val encoded = JsonCodec.encodeToJsonElement(UIPlacementPatch.serializer(), patch)
        assertEquals("compact_focus", encoded.jsonObject["preset_id"]?.let {
            (it as kotlinx.serialization.json.JsonPrimitive).content
        })

        // The protected undo edit never carries the preset tag.
        val undoPatch = UIPlacementGroupedUndoEdit(UIPlacementRevision("rev-1")).patch(snapshot)
        assertNull(undoPatch.presetId)
    }

    @Test fun incompatibleClientScopeYieldsUnavailablePlan() {
        val plan = planCompactFocusPreset(snapshot(), UIPlacementScope("unknown-scope"))
        assertFalse(plan.available)
    }

    @Test fun decodeRoundTripPreservesPresetsAndProtectedUndoPresetId() {
        val json = """
            {
              "layout": {"owner": ${JsonCodec.encodeToString(owner)}, "revision": "rev-9", "baseline": [], "overrides": []},
              "recommendation": {"digest": "d", "presets": [
                {"id": "compact_focus", "overrides": [
                  {"scope": "global", "region_id": "core/message.process-blocks",
                   "entries": [{"id": "core/message.background-activity", "visibility": "hidden"}]}
                ]}
              ]},
              "protected_undo": {"revision": "rev-9", "preset_id": "compact_focus", "scopes": ["global"]}
            }
        """.trimIndent()
        val decoded = JsonCodec.decodeFromString<UIPlacementSnapshot>(json)
        assertEquals(CompactFocusPresetId, decoded.recommendation.presets?.single()?.id)
        assertEquals(CompactFocusPresetId, decoded.protectedUndo?.presetId)
        val plan = planCompactFocusPreset(decoded, androidCompact)
        assertTrue(plan.available)
        // The round trip re-encodes the preset tag and undo marker without losing the ID.
        val reencoded = JsonCodec.encodeToString(UIPlacementSnapshot.serializer(), decoded)
        assertTrue(reencoded.contains("compact_focus"))
    }

    @Test fun oldHubJsonWithoutPresetsOrPresetIdDecodesToNulls() {
        val json = """
            {
              "layout": {"owner": ${JsonCodec.encodeToString(owner)}, "revision": "old", "baseline": [], "overrides": []},
              "recommendation": {"digest": "d"},
              "protected_undo": {"revision": "old"}
            }
        """.trimIndent()
        val decoded = JsonCodec.decodeFromString<UIPlacementSnapshot>(json)
        assertNull(decoded.recommendation.presets)
        assertNull(decoded.protectedUndo?.presetId)
        assertTrue(planCompactFocusPreset(decoded, androidCompact).let { !it.available })
    }
}
