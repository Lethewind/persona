package persona.core.moduleapi

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryChoices
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementMoveBefore
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementSlotID
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVariantID
import persona.core.contracts.generated.UIPlacementVisibility

class UIPlacementProjectionTest {
    private val find = UIPlacementID("core/conversation.find")
    private val links = UIPlacementID("core/conversation.links")
    private val voice = UIPlacementID("module/voice/open")
    private val region = UIPlacementRegion(
        UIPlacementRegionID("core/conversation.header"),
        setOf(find, links, voice, UIPlacementID("core/conversation.new-action")),
        setOf("standard", "dense", "slim", "spacious").mapTo(mutableSetOf(), ::UIPlacementVariantID),
    )

    private val cases = JsonCodec.parseToJsonElement(
        File(System.getProperty("persona.repo.root"), "spec/fixtures/ui-placements/upgrades.json").readText(),
    ).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
    private val androidCase = cases.single {
        it.getValue("name").jsonPrimitive.content == "android_inherits_shared_leaves_and_its_own_form_factor"
    }

    private fun snapshot(case: JsonObject, recommendation: String): UIPlacementSnapshot {
        val input = case.getValue("input").jsonObject
        return UIPlacementSnapshot(
            JsonCodec.decodeFromJsonElement(UIPlacementLayout.serializer(), input.getValue("layout")),
            JsonCodec.decodeFromJsonElement(UIPlacementRecommendation.serializer(), input.getValue(recommendation)),
        )
    }

    @Test fun replaysAndroidViewsAcrossRecommendationUpgrades() {
        val checked = mutableSetOf<UIPlacementFormFactor>()
        for (case in cases) {
            for (view in case.getValue("expected").jsonObject.getValue("views").jsonArray.map { it.jsonObject }) {
                if (view.getValue("host").jsonPrimitive.content != "android") continue
                val expected = JsonCodec.decodeFromJsonElement(
                    UIPlacementBucket.serializer(), view.getValue("projection").jsonArray.single(),
                )
                val form = UIPlacementFormFactor.entries.single { it.layers.last() == expected.scope }
                checked.add(form)
                for (recommendation in listOf("before", "after")) {
                    val projection = snapshot(case, recommendation).project(region, form)
                    assertEquals("${expected.scope} after $recommendation", expected.entries, projection.entries)
                    assertEquals(expected.limit, projection.limit)
                    assertEquals(expected.variant, projection.variant)
                }
            }
        }
        assertEquals(UIPlacementFormFactor.entries.toSet(), checked)
    }

    @Test fun recommendationCanOfferAndroidWithoutAdoptingAnExistingIdOnIt() {
        val legacy = cases.single { it.getValue("name").jsonPrimitive.content == "existing_id_gets_its_first_phone_implementation" }
        val input = snapshot(legacy, "after")
        val androidRecommendation = input.recommendation.copy(baseline = input.recommendation.baseline.map { bucket ->
            bucket.copy(entries = bucket.entries?.map { entry ->
                entry.copy(binding = entry.binding?.let { it.copy(hosts = it.hosts + "android") })
            })
        })
        val taskRegion = region.copy(entries = setOf(UIPlacementID("core/conversation.tasks")))
        assertTrue(input.copy(recommendation = androidRecommendation).project(taskRegion, UIPlacementFormFactor.Compact).entries.isEmpty())
    }

    @Test fun appliesAllAcceptedLayersBeforeAnyOverride() {
        val input = snapshot(androidCase, "before")
        val form = UIPlacementFormFactor.Compact
        val layouts = (1..3).map { count ->
            input.layout.copy(baseline = input.layout.baseline.take(count), overrides = emptyList())
        } + (1..3).map { count -> input.layout.copy(overrides = input.layout.overrides.take(count)) }
        val limits = layouts.map { input.copy(layout = it).project(region, form).limit }
        assertEquals(listOf(1, 2, 3, 7, 8, 0), limits)
    }

    @Test fun unknownEntryAndVariantDoNotEnterTheAndroidProjection() {
        val input = snapshot(androidCase, "after")
        val knownVisibility = input.layout.copy(baseline = input.layout.baseline.map { bucket ->
            bucket.copy(entries = bucket.entries?.map { entry ->
                if (entry.id == voice) entry.copy(visibility = UIPlacementVisibility.Pinned) else entry
            })
        }, overrides = input.layout.overrides.map { bucket ->
            if (bucket.scope == UIPlacementFormFactor.Compact.layers.last()) bucket.copy(variant = UIPlacementVariantID("future"))
            else bucket
        })
        val projection = input.copy(layout = knownVisibility).project(region.copy(entries = region.entries - voice), UIPlacementFormFactor.Compact)
        assertEquals(listOf(links, find), projection.entries.map { it.id })
        assertEquals(UIPlacementVariantID("dense"), projection.variant)
    }

    @Test fun presentationLeavesInheritIndependentlyAndUnknownValuesSurviveVisibilityChanges() {
        val form = UIPlacementFormFactor.Compact
        val slot = UIPlacementSlotID("future-dock")
        val variant = UIPlacementEntryVariantID("future-style")
        val global = UIPlacementBucket(UIPlacementScope("global"), region.id, listOf(
            UIPlacementEntry(find, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Pinned, slot),
        ))
        val choice = UIPlacementEntryChoices(form.clientScope, region.id, find, slots = listOf(slot), variants = listOf(variant))
        val input = UIPlacementSnapshot(
            UIPlacementLayout(baseline = listOf(global), overrides = listOf(
                UIPlacementBucket(UIPlacementScope("compact"), region.id, listOf(UIPlacementEntry(find, variant = variant))),
                UIPlacementBucket(form.clientScope, region.id, listOf(UIPlacementEntry(find, visibility = UIPlacementVisibility.More))),
            )),
            UIPlacementRecommendation("catalog", listOf(global), entryChoices = listOf(choice, choice.copy(scope = UIPlacementScope("web:compact")))),
            entryPresentation = true,
        )
        val roundTrip = JsonCodec.decodeFromString<UIPlacementSnapshot>(JsonCodec.encodeToString(input))
        assertFalse(roundTrip.entryPresentation)
        val projection = roundTrip.copy(entryPresentation = true).project(region, form)
        val entry = projection.entries.single()
        assertEquals(slot, entry.slot)
        assertEquals(variant, entry.variant)
        assertEquals(UIPlacementVisibility.More, entry.visibility)
        assertEquals(choice, projection.entryChoices[find])
        assertTrue(input.project(region, UIPlacementFormFactor.Regular).entryChoices.isEmpty())
        assertTrue(roundTrip.project(region, form).entryChoices.isEmpty())
        val reset = input.restoreRegion(region, form)!!.patch(input).operations.single() as UIPlacementClearOverride
        assertEquals(UIPlacementLeaf.Visibility, reset.leaf)
    }

    @Test fun entryVariantEditsUseOnlyAdvertisedNativeChoicesAndResetOnlyKnownOverrides() {
        val form = UIPlacementFormFactor.Compact
        val full = UIPlacementEntryVariantID("full")
        val compact = UIPlacementEntryVariantID("compact")
        val future = UIPlacementEntryVariantID("future")
        val native = region.copy(entryVariants = mapOf(find to setOf(full, compact)))
        val choice = UIPlacementEntryChoices(form.clientScope, region.id, find, variants = listOf(compact, future))
        val base = snapshot(androidCase, "before")
        val input = base.copy(entryPresentation = true, recommendation = base.recommendation.copy(entryChoices = listOf(choice)),
            layout = base.layout.copy(overrides = listOf(UIPlacementBucket(form.clientScope, region.id, listOf(UIPlacementEntry(find, variant = compact))))))
        val target = UIPlacementTarget(form.clientScope, region.id, find)
        val edit = requireNotNull(input.entryVariantTarget(native, form, find))
        assertEquals(listOf(compact), edit.variants)
        assertEquals(null, edit.change(full))
        assertEquals(null, edit.change(future))
        assertEquals(null, input.entryVariantTarget(native, UIPlacementFormFactor.Regular, find))
        assertEquals(null, input.copy(entryPresentation = false).entryVariantTarget(native, form, find))
        val clear = UIPlacementClearOverride(target = target, leaf = UIPlacementLeaf.EntryVariant)
        assertEquals(clear, edit.change(null)!!.patch(input).operations.single())
        assertEquals(clear, input.restoreRegion(native, form)!!.patch(input).operations.single())
        val legacy = input.copy(layout = input.layout.copy(baseline = emptyList(), overrides = emptyList()))
        val operations = legacy.entryVariantTarget(native, form, find)!!.change(compact)!!.patch(legacy).operations
        val adopt = operations.first() as UIPlacementAdoptRecommendation
        assertEquals(UIPlacementLeaf.Binding, adopt.confirmed.single().leaf)
        assertEquals(target, adopt.confirmed.single().target)
        assertEquals(UIPlacementSetEntryVariant(target = target, variant = compact), operations.last())
        val unknown = input.copy(layout = input.layout.copy(overrides = listOf(
            UIPlacementBucket(form.clientScope, region.id, listOf(UIPlacementEntry(find, variant = future))),
        )))
        assertEquals(null, unknown.restoreRegion(native, form))
    }

    @Test fun visibilityEditsAndResetAddressOnlyTheirOwnAndroidScope() {
        val input = snapshot(androidCase, "before")
        val phone = requireNotNull(input.visibilityTarget(region, UIPlacementFormFactor.Compact, find))
        val tablet = requireNotNull(input.visibilityTarget(region, UIPlacementFormFactor.Regular, find))
        val compactScope = UIPlacementScope("android:compact")
        val regularScope = UIPlacementScope("android:regular")
        assertEquals(compactScope, (phone.change(UIPlacementVisibility.Hidden).patch(input).operations.single() as UIPlacementSetVisibility).target.scope)
        assertEquals(regularScope, (tablet.change(UIPlacementVisibility.More).patch(input).operations.single() as UIPlacementSetVisibility).target.scope)
        assertTrue(phone.hasOverride)
        val reset = phone.change(null).patch(input).operations.single() as UIPlacementClearOverride
        assertEquals(compactScope, reset.target.scope)
        assertEquals(UIPlacementLeaf.Visibility, reset.leaf)
        val iosOnly = input.copy(layout = input.layout.copy(overrides = input.layout.overrides.filter { it.scope.raw == "ios:compact" }))
        assertFalse(requireNotNull(iosOnly.visibilityTarget(region, UIPlacementFormFactor.Compact, find)).hasOverride)
    }

    @Test fun missingAndroidBindingConfirmsOnlyTheDestinationLayerBeforeSettingVisibility() {
        val input = snapshot(androidCase, "before")
        val legacy = input.copy(layout = input.layout.copy(baseline = emptyList(), overrides = emptyList()))
        val phone = requireNotNull(legacy.visibilityTarget(region, UIPlacementFormFactor.Compact, find))
        val operations = phone.change(UIPlacementVisibility.Pinned).patch(legacy).operations
        val adoption = operations[0] as UIPlacementAdoptRecommendation
        val visibility = operations[1] as UIPlacementSetVisibility
        assertEquals(visibility.target, adoption.confirmed.single().target)
        assertEquals(UIPlacementScope("android:compact"), visibility.target.scope)
        assertEquals(UIPlacementLeaf.Binding, adoption.confirmed.single().leaf)
    }
    @Test fun aFirstMoveAdoptsOnlyItsTwoAndroidBindingsAndKeepsNativeUnrankedPositions() {
        val input = snapshot(androidCase, "before")
        val empty = input.copy(layout = input.layout.copy(baseline = emptyList(), overrides = emptyList()))
        val operations = requireNotNull(empty.moveBefore(region, UIPlacementFormFactor.Compact, links, find))
            .patch(empty).operations
        val adoption = operations.first() as UIPlacementAdoptRecommendation
        val move = operations.last() as UIPlacementMoveBefore
        assertEquals(input.layout.revision, adoption.revision)
        assertEquals(input.recommendation.digest, adoption.recommendationDigest)
        assertEquals(listOf(links, find), adoption.confirmed.map { it.target.id })
        assertTrue(adoption.confirmed.all { it.leaf == UIPlacementLeaf.Binding && it.target.scope.raw == "android:compact" })
        assertEquals(links, move.target.id)
        assertEquals(find, move.beforeId)

        val compact = UIPlacementFormFactor.Compact
        val ordered = input.copy(layout = input.layout.copy(overrides = input.layout.overrides.filter { it.scope != compact.clientScope } +
            UIPlacementBucket(compact.clientScope, region.id, order = listOf(links, find))))
        val notRegistered = UIPlacementID("core/conversation.back")
        assertEquals(listOf(links, notRegistered, find),
            ordered.project(region, compact).order(listOf(find, notRegistered, links)) { it })
    }

    @Test fun resettingARegionClearsOnlyItsOwnedPlacementLeaves() {
        val input = snapshot(androidCase, "before")
        val form = UIPlacementFormFactor.Compact
        val original = input.layout.overrides.first { it.scope == form.clientScope }
        val other = original.copy(regionId = UIPlacementRegionID("core/message.footer"))
        val custom = original.copy(order = listOf(links, find))
        val preview = input.copy(layout = input.layout.copy(overrides = input.layout.overrides - original + custom + other))
        val clears = requireNotNull(preview.restoreRegion(region, form)).patch(preview).operations.map { it as UIPlacementClearOverride }
        assertTrue(clears.all { it.target.scope == form.clientScope && it.target.regionId == region.id })
        assertEquals(setOf(links, find), clears.filter { it.leaf == UIPlacementLeaf.Order }.mapNotNull { it.target.id }.toSet())
        assertEquals(setOf(find), clears.filter { it.leaf == UIPlacementLeaf.Visibility }.mapNotNull { it.target.id }.toSet())
    }

    @Test fun backgroundActivityGlobalTargetAndResetBindTheGlobalScopeOnly() {
        // Round-1 review gap #1 (P1): core/message.background-activity is one global decision; its target and reset
        // must bind "global", never android:compact/regular.
        val bg = UIPlacementID("core/message.background-activity")
        val bgRegion = UIPlacementRegion(UIPlacementRegionID("core/message.process-blocks"), setOf(bg))
        val global = UIPlacementScope("global")
        val catalog = listOf(UIPlacementBucket(global, bgRegion.id, entries = listOf(
            UIPlacementEntry(bg, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden))))
        val pinnedGlobal = UIPlacementBucket(global, bgRegion.id, entries = listOf(
            UIPlacementEntry(bg, visibility = UIPlacementVisibility.Pinned)))
        val preview = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r"), baseline = catalog, overrides = listOf(pinnedGlobal)),
            UIPlacementRecommendation("digest", catalog),
        )

        val target = requireNotNull(preview.globalVisibilityTarget(bgRegion, bg))
        assertEquals(UIPlacementTarget(global, bgRegion.id, bg), target.target)
        assertTrue(target.hasOverride)
        val set = target.change(UIPlacementVisibility.Hidden).patch(preview).operations.single() as UIPlacementSetVisibility
        assertEquals(global, set.target.scope)
        assertEquals(UIPlacementVisibility.Hidden, set.visibility)

        val clears = requireNotNull(preview.restoreGlobalRegion(bgRegion)).patch(preview).operations
            .map { it as UIPlacementClearOverride }
        assertEquals(listOf(UIPlacementClearOverride(
            target = UIPlacementTarget(global, bgRegion.id, bg), leaf = UIPlacementLeaf.Visibility)),
            clears)

        // A historical android:compact override alone still drives the effective value, so the global target now
        // reports an override and its edit must clear the narrow leaf atomically instead of leaving it shadowing.
        val compactOnly = preview.copy(layout = preview.layout.copy(overrides = listOf(
            UIPlacementBucket(UIPlacementScope("android:compact"), bgRegion.id, entries = listOf(
                UIPlacementEntry(bg, visibility = UIPlacementVisibility.Pinned))))))
        val compactTarget = requireNotNull(compactOnly.globalVisibilityTarget(bgRegion, bg))
        assertEquals(global, compactTarget.target.scope)
        assertTrue(compactTarget.hasOverride)
        val compactWrite = compactTarget.change(UIPlacementVisibility.Hidden).patch(compactOnly)
        assertEquals(
            listOf(
                UIPlacementSetVisibility(target = UIPlacementTarget(global, bgRegion.id, bg),
                    visibility = UIPlacementVisibility.Hidden),
                UIPlacementClearOverride(target = UIPlacementTarget(UIPlacementScope("android:compact"), bgRegion.id, bg),
                    leaf = UIPlacementLeaf.Visibility),
            ),
            compactWrite.operations,
        )
        // The global reset is non-null even without a global bucket and clears the legacy narrow leaf.
        val compactReset = requireNotNull(compactOnly.restoreGlobalRegion(bgRegion)).patch(compactOnly)
        assertEquals(
            listOf(UIPlacementClearOverride(
                target = UIPlacementTarget(UIPlacementScope("android:compact"), bgRegion.id, bg),
                leaf = UIPlacementLeaf.Visibility)),
            compactReset.operations,
        )
    }

    @Test fun backgroundActivityGlobalWriteAndResetAtomicallyClearAllLegacyWindowScopes() {
        // Round-2 review gap #1 (P1): legacy compact/regular (shared and android client) overrides outrank a global
        // write in project(). The global PATCH must clear every such narrow visibility leaf in the SAME atomic patch,
        // and the committed receipt (narrow leaves gone, global set) must project the new global value immediately.
        val bg = UIPlacementID("core/message.background-activity")
        val bgRegion = UIPlacementRegion(UIPlacementRegionID("core/message.process-blocks"), setOf(bg))
        val global = UIPlacementScope("global")
        val narrowScopes = listOf(
            UIPlacementScope("compact"), UIPlacementScope("android:compact"),
            UIPlacementScope("regular"), UIPlacementScope("android:regular"),
        )
        val catalog = listOf(UIPlacementBucket(global, bgRegion.id, entries = listOf(
            UIPlacementEntry(bg, UIPlacementBinding(hosts = listOf("android")), UIPlacementVisibility.Hidden))))
        val legacyOverrides = narrowScopes.map { scope ->
            UIPlacementBucket(scope, bgRegion.id, entries = listOf(
                UIPlacementEntry(bg, visibility = UIPlacementVisibility.Pinned)))
        }
        val preview = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("r"), baseline = catalog, overrides = legacyOverrides),
            UIPlacementRecommendation("digest", catalog),
        )

        // Before the fix the narrow layers win for both window forms.
        assertEquals(UIPlacementVisibility.Pinned, preview.project(bgRegion, UIPlacementFormFactor.Compact).entries.single().visibility)
        assertEquals(UIPlacementVisibility.Pinned, preview.project(bgRegion, UIPlacementFormFactor.Regular).entries.single().visibility)

        val target = requireNotNull(preview.globalVisibilityTarget(bgRegion, bg))
        assertTrue(target.hasOverride)

        // A global switch is one patch carrying the global set plus every narrow clear.
        val writePatch = target.change(UIPlacementVisibility.Hidden).patch(preview)
        assertEquals(preview.layout.revision, writePatch.revision)
        val writeOps = writePatch.operations
        assertTrue(writeOps.contains(UIPlacementSetVisibility(
            target = UIPlacementTarget(global, bgRegion.id, bg), visibility = UIPlacementVisibility.Hidden)))
        for (scope in narrowScopes) {
            assertTrue("missing atomic clear for $scope", writeOps.contains(UIPlacementClearOverride(
                target = UIPlacementTarget(scope, bgRegion.id, bg), leaf = UIPlacementLeaf.Visibility)))
        }

        // The server commits the batch and returns its stored layout as the receipt; model that receipt by dropping
        // the cleared narrow visibility leaves and keeping the global Hidden value. It must project Hidden on both forms.
        val receiptAfterWrite = preview.copy(layout = preview.layout.copy(overrides = listOf(
            UIPlacementBucket(global, bgRegion.id, entries = listOf(
                UIPlacementEntry(bg, visibility = UIPlacementVisibility.Hidden))))))
        assertEquals(UIPlacementVisibility.Hidden, receiptAfterWrite.project(bgRegion, UIPlacementFormFactor.Compact).entries.single().visibility)
        assertEquals(UIPlacementVisibility.Hidden, receiptAfterWrite.project(bgRegion, UIPlacementFormFactor.Regular).entries.single().visibility)

        // A global reset with both a global and legacy override clears the global leaf and every narrow leaf together.
        val globalPinned = UIPlacementBucket(global, bgRegion.id, entries = listOf(
            UIPlacementEntry(bg, visibility = UIPlacementVisibility.Pinned)))
        val withGlobal = preview.copy(layout = preview.layout.copy(overrides = listOf(globalPinned) + legacyOverrides))
        val resetOps = requireNotNull(withGlobal.restoreGlobalRegion(bgRegion)).patch(withGlobal).operations
        assertTrue(resetOps.contains(UIPlacementClearOverride(
            target = UIPlacementTarget(global, bgRegion.id, bg), leaf = UIPlacementLeaf.Visibility)))
        for (scope in narrowScopes) {
            assertTrue("missing reset clear for $scope", resetOps.contains(UIPlacementClearOverride(
                target = UIPlacementTarget(scope, bgRegion.id, bg), leaf = UIPlacementLeaf.Visibility)))
        }

        // The reset receipt removes all override buckets; the catalog baseline (Hidden) then wins on both forms.
        val receiptAfterReset = withGlobal.copy(layout = withGlobal.layout.copy(overrides = emptyList()))
        assertEquals(UIPlacementVisibility.Hidden, receiptAfterReset.project(bgRegion, UIPlacementFormFactor.Compact).entries.single().visibility)
        assertEquals(UIPlacementVisibility.Hidden, receiptAfterReset.project(bgRegion, UIPlacementFormFactor.Regular).entries.single().visibility)
    }

}
