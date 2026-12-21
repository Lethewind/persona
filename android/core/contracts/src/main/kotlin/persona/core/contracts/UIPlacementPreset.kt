package persona.core.contracts

import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementConfirmation
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryChoices
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementOp
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementPreset
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetLimit
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVisibility

/** The built-in curated layout preset the hub-public recommendation catalog may advertise. */
val CompactFocusPresetId: UIPlacementPresetID = UIPlacementPresetID("compact_focus")

/** The one product-wide leaf the preset writes at global scope instead of the client scope. */
private val GlobalProductSwitchEntryIds: Set<UIPlacementID> =
    setOf(UIPlacementID("core/message.background-activity"))

private val GlobalScope = UIPlacementScope("global")

/**
 * Historical Android scopes older builds wrote product-wide leaves into (`compact`/`regular` form buckets and the
 * `android:*` client buckets). An explicit visibility override in any of these layers shadows a global write, so a
 * preset batch clears the shadows atomically (#36137 round 2). Mirrors the moduleapi legacy-scope set.
 */
val AndroidLegacyNarrowPlacementScopes: List<UIPlacementScope> = listOf(
    UIPlacementScope("compact"),
    UIPlacementScope("regular"),
    UIPlacementScope("android:compact"),
    UIPlacementScope("android:regular"),
)

private val ClientScopePattern = Regex("^[a-z][a-z0-9_-]*:(compact|regular)$")

/** One real leaf difference between the current effective layout and a preset target. */
data class UIPlacementPresetChange(
    val regionId: UIPlacementRegionID,
    val leaf: UIPlacementLeaf,
    val entryId: UIPlacementID? = null,
    val targetScope: UIPlacementScope,
    val currentValue: String? = null,
    val targetValue: String? = null,
    val overwritesUserOverride: Boolean = false,
    val requiresBindingAdoption: Boolean = false,
    val isGlobalProductSwitch: Boolean = false,
)

/**
 * The planned atomic batch for one preset. [available] is false when the snapshot or the named preset catalog is
 * missing (older Hubs); callers hide the entry in that case. [operations] carries the adoption confirmation first,
 * then every leaf write and legacy-shadow clear; [presetId] tags the single protected undo.
 */
data class UIPlacementPresetPlan(
    val available: Boolean,
    val presetId: UIPlacementPresetID,
    val scope: UIPlacementScope,
    val revision: UIPlacementRevision,
    val changes: List<UIPlacementPresetChange> = emptyList(),
    val operations: List<UIPlacementOp> = emptyList(),
    val globalChangeCount: Int = 0,
    val overrideCount: Int = 0,
) {
    /** True when the current effective layout already matches the preset and no shadow clear is needed. */
    val isEmpty: Boolean get() = changes.isEmpty() && operations.isEmpty()
}

/**
 * Plan the Compact Focus preset against the current effective layout. The rules mirror the Web
 * `planPresetApply` and the server `compactFocusPreset` catalog:
 *
 * - every preset leaf writes into [targetScope] (the current Android client scope), except
 *   `core/message.background-activity`, which stays a global product decision;
 * - entries the current accepted layout has not adopted get a single `adopt_recommendation` confirmation before the
 *   leaf writes in the same atomic batch;
 * - a global write additionally clears legacy narrower visibility overrides that would keep shadowing it;
 * - leaves already equal to the effective value are omitted, so an already-applied preset produces no PATCH.
 *
 * Older Hubs without `recommendation.presets` (or without the requested ID) return an unavailable plan with no
 * operations instead of throwing.
 */
fun planCompactFocusPreset(
    snapshot: UIPlacementSnapshot?,
    targetScope: UIPlacementScope,
    presetId: UIPlacementPresetID = CompactFocusPresetId,
): UIPlacementPresetPlan {
    val unavailable = UIPlacementPresetPlan(
        available = false,
        presetId = presetId,
        scope = targetScope,
        revision = snapshot?.layout?.revision ?: UIPlacementRevision(""),
    )
    if (snapshot == null) return unavailable
    val preset: UIPlacementPreset = snapshot.recommendation.presets
        ?.firstOrNull { it.id == presetId } ?: return unavailable
    val targetLayers = presetScopeLayers(targetScope)
    if (targetLayers.isEmpty()) return unavailable

    val effectiveByScopeRegion = HashMap<ScopeRegion, MergedBucket>()
    fun effective(layerScope: UIPlacementScope, regionId: UIPlacementRegionID): MergedBucket {
        val layers = presetScopeLayers(layerScope)
        val key = ScopeRegion(layerScope, regionId)
        effectiveByScopeRegion[key]?.let { return it }
        val bucket = mergeLayoutBuckets(snapshot, layers, regionId)
        effectiveByScopeRegion[key] = bucket
        return bucket
    }

    val recommendationByScopeRegion = HashMap<ScopeRegion, MergedBucket>()
    fun recommendation(layerScope: UIPlacementScope, regionId: UIPlacementRegionID): MergedBucket {
        val layers = presetScopeLayers(layerScope)
        val key = ScopeRegion(layerScope, regionId)
        recommendationByScopeRegion[key]?.let { return it }
        val bucket = mergeRecommendationBuckets(snapshot, layers, regionId)
        recommendationByScopeRegion[key] = bucket
        return bucket
    }

    val changes = mutableListOf<UIPlacementPresetChange>()
    val leafOps = mutableListOf<UIPlacementOp>()
    val adoptionConfirmations = mutableListOf<UIPlacementConfirmation>()

    for (presetBucket in preset.overrides) {
        val regionId = presetBucket.regionId

        // Region limit leaf: written to the client scope. Only plan it when the recommendation defines the region.
        val targetRec = recommendation(targetScope, regionId)
        if (presetBucket.limit != null && targetRec.defined) {
            val current = effective(targetScope, regionId)
            if (current.limit != presetBucket.limit) {
                changes += UIPlacementPresetChange(
                    regionId = regionId,
                    leaf = UIPlacementLeaf.Limit,
                    targetScope = targetScope,
                    currentValue = current.limit?.toString(),
                    targetValue = presetBucket.limit.toString(),
                    overwritesUserOverride = hasUserLimitOverride(snapshot, targetLayers, regionId),
                )
                leafOps += UIPlacementSetLimit(
                    target = UIPlacementTarget(scope = targetScope, regionId = regionId),
                    limit = presetBucket.limit,
                )
            }
        }

        for (presetEntry in presetBucket.entries.orEmpty()) {
            val targetVisibility = presetEntry.visibility
            // Unknown future visibilities are not writable by this build; skip the leaf rather than emit garbage.
            if (targetVisibility == null || targetVisibility !in UIPlacementVisibility.ALL) continue

            val entryId = presetEntry.id
            val globalSwitch = entryId in GlobalProductSwitchEntryIds
            val leafScope = if (globalSwitch) GlobalScope else targetScope
            // Binding adoption is per host. The global switch's recommendation binding must actually host Android;
            // matching a bare "global" scope only checks that the binding has any host, which would accept a
            // legacy web-only global binding as already adopted on Android.
            val hostScope = if (globalSwitch) targetScope else leafScope
            val leafLayers = presetScopeLayers(leafScope)
            val rec = recommendation(leafScope, regionId)
            if (!rec.defined) continue
            val recEntry = rec.entries[entryId]
            val recBinding = recEntry?.binding
            if (recBinding == null || !hostsMatchScope(hostScope, recBinding.hosts)) continue
            val allowedVisibilities = combinedEntryChoiceVisibilities(snapshot, regionId, leafLayers, entryId)
            if (allowedVisibilities != null && targetVisibility !in allowedVisibilities) continue

            if (globalSwitch) {
                planGlobalSwitchLeaf(
                    snapshot = snapshot,
                    targetScope = targetScope,
                    currentLayers = targetLayers,
                    regionId = regionId,
                    entryId = entryId,
                    targetVisibility = targetVisibility,
                    adoptionConfirmations = adoptionConfirmations,
                    changes = changes,
                    leafOps = leafOps,
                )
            } else {
                val current = effective(leafScope, regionId)
                val currentEntry = current.entries[entryId]?.takeIf {
                    it.binding != null && hostsMatchScope(leafScope, it.binding.hosts)
                }
                val currentVisibility = currentEntry?.visibility?.takeIf { it in UIPlacementVisibility.ALL }
                if (currentVisibility == targetVisibility) continue

                val needsAdoption = currentEntry == null
                if (needsAdoption) {
                    adoptionConfirmations += UIPlacementConfirmation(
                        target = UIPlacementTarget(scope = leafScope, regionId = regionId, id = entryId),
                        leaf = UIPlacementLeaf.Binding,
                    )
                }
                changes += UIPlacementPresetChange(
                    regionId = regionId,
                    leaf = UIPlacementLeaf.Visibility,
                    entryId = entryId,
                    targetScope = leafScope,
                    currentValue = currentVisibility?.raw,
                    targetValue = targetVisibility.raw,
                    overwritesUserOverride = hasUserVisibilityOverride(snapshot, leafLayers, regionId, entryId),
                    requiresBindingAdoption = needsAdoption,
                    isGlobalProductSwitch = false,
                )
                leafOps += UIPlacementSetVisibility(
                    target = UIPlacementTarget(scope = leafScope, regionId = regionId, id = entryId),
                    visibility = targetVisibility,
                )
            }
        }
    }

    val operations = buildList {
        if (adoptionConfirmations.isNotEmpty()) {
            add(
                UIPlacementAdoptRecommendation(
                    revision = snapshot.layout.revision,
                    recommendationDigest = snapshot.recommendation.digest,
                    confirmed = adoptionConfirmations,
                ),
            )
        }
        addAll(leafOps)
    }

    return UIPlacementPresetPlan(
        available = true,
        presetId = presetId,
        scope = targetScope,
        revision = snapshot.layout.revision,
        changes = changes,
        operations = operations,
        globalChangeCount = changes.count { it.isGlobalProductSwitch },
        overrideCount = changes.count { it.overwritesUserOverride },
    )
}

/**
 * The global product leaf: write `global` only when the global layer differs, and clear every legacy narrower
 * visibility shadow in the same batch so the global value projects immediately.
 */
private fun planGlobalSwitchLeaf(
    snapshot: UIPlacementSnapshot,
    targetScope: UIPlacementScope,
    currentLayers: List<UIPlacementScope>,
    regionId: UIPlacementRegionID,
    entryId: UIPlacementID,
    targetVisibility: UIPlacementVisibility,
    adoptionConfirmations: MutableList<UIPlacementConfirmation>,
    changes: MutableList<UIPlacementPresetChange>,
    leafOps: MutableList<UIPlacementOp>,
) {
    val globalBucket = mergeLayoutBuckets(snapshot, listOf(GlobalScope), regionId)
    // A global bucket has no host prefix, so its raw entry visibility projects to every host; but binding
    // adoption is host-specific. A legacy global binding that lists only web therefore still carries the
    // effective value while not counting as an adopted Android binding.
    val rawGlobalEntry = globalBucket.entries[entryId]
    val globalEntry = rawGlobalEntry?.takeIf {
        it.binding != null && hostsMatchScope(targetScope, it.binding.hosts)
    }
    val globalVisibility = rawGlobalEntry?.visibility?.takeIf { it in UIPlacementVisibility.ALL }
    val shadows = legacyNarrowVisibilityTargets(snapshot, regionId, entryId)

    val globalDiffers = globalVisibility != targetVisibility
    val needsAdoption = globalEntry == null
    // A missing Android binding must still produce the adoption even when the legacy visibility already matches
    // and there are no shadows; skipping here would silently leave Android without its own binding adoption.
    if (!needsAdoption && !globalDiffers && shadows.isEmpty()) return

    if (needsAdoption) {
        adoptionConfirmations += UIPlacementConfirmation(
            target = UIPlacementTarget(scope = GlobalScope, regionId = regionId, id = entryId),
            leaf = UIPlacementLeaf.Binding,
        )
    }

    val currentEffective = mergeLayoutBuckets(snapshot, currentLayers, regionId).entries[entryId]
        ?.visibility?.takeIf { it in UIPlacementVisibility.ALL }
    val overwritesOverride = hasUserVisibilityOverride(snapshot, listOf(GlobalScope), regionId, entryId) ||
        shadows.isNotEmpty()
    changes += UIPlacementPresetChange(
        regionId = regionId,
        leaf = UIPlacementLeaf.Visibility,
        entryId = entryId,
        targetScope = GlobalScope,
        currentValue = currentEffective?.raw,
        targetValue = targetVisibility.raw,
        overwritesUserOverride = overwritesOverride,
        requiresBindingAdoption = needsAdoption,
        isGlobalProductSwitch = true,
    )

    if (globalDiffers) {
        leafOps += UIPlacementSetVisibility(
            target = UIPlacementTarget(scope = GlobalScope, regionId = regionId, id = entryId),
            visibility = targetVisibility,
        )
    }
    for (shadow in shadows) {
        leafOps += UIPlacementClearOverride(
            target = shadow,
            leaf = UIPlacementLeaf.Visibility,
        )
    }
}

/**
 * Build the single atomic preset PATCH. The preset ID tags the batch so the server's protected undo distinguishes a
 * preset restore; the undo operation itself is built separately by [UIPlacementGroupedUndoEdit] and never carries it.
 */
data class UIPlacementPresetEdit(val plan: UIPlacementPresetPlan) : UIPlacementEdit {
    override fun patch(preview: UIPlacementSnapshot): UIPlacementPatch = UIPlacementPatch(
        owner = preview.layout.owner,
        revision = preview.layout.revision,
        operations = plan.operations,
        presetId = plan.presetId,
    )
}

private data class ScopeRegion(val scope: UIPlacementScope, val regionId: UIPlacementRegionID)

private data class MergedBucket(
    val defined: Boolean = false,
    val limit: Int? = null,
    val entries: Map<UIPlacementID, UIPlacementEntry> = emptyMap(),
)

/** Scope precedence chain for a client scope: global -> shared form -> client. Unknown scopes have no layers. */
private fun presetScopeLayers(scope: UIPlacementScope): List<UIPlacementScope> {
    val raw = scope.raw
    if (raw == GlobalScope.raw) return listOf(scope)
    if (raw == "compact" || raw == "regular") return listOf(GlobalScope, scope)
    val match = ClientScopePattern.matchEntire(raw) ?: return emptyList()
    return listOf(GlobalScope, UIPlacementScope(match.groupValues[1]), scope)
}

/** Merge the accepted baseline then override buckets along [layers], later leaves winning per field. */
private fun mergeLayoutBuckets(
    snapshot: UIPlacementSnapshot,
    layers: List<UIPlacementScope>,
    regionId: UIPlacementRegionID,
): MergedBucket {
    val buckets = mutableListOf<UIPlacementBucket>()
    for (scope in layers) {
        snapshot.layout.baseline.firstOrNull { it.scope == scope && it.regionId == regionId }?.let(buckets::add)
    }
    for (scope in layers) {
        snapshot.layout.overrides.firstOrNull { it.scope == scope && it.regionId == regionId }?.let(buckets::add)
    }
    return foldBuckets(buckets)
}

/** Merge recommendation baseline buckets along [layers]; presence of any layer marks the region defined. */
private fun mergeRecommendationBuckets(
    snapshot: UIPlacementSnapshot,
    layers: List<UIPlacementScope>,
    regionId: UIPlacementRegionID,
): MergedBucket {
    val buckets = layers.mapNotNull { scope ->
        snapshot.recommendation.baseline.firstOrNull { it.scope == scope && it.regionId == regionId }
    }
    return foldBuckets(buckets).copy(defined = buckets.isNotEmpty())
}

private fun foldBuckets(
    buckets: List<UIPlacementBucket>,
): MergedBucket {
    var limit: Int? = null
    val entries = LinkedHashMap<UIPlacementID, UIPlacementEntry>()
    for (bucket in buckets) {
        limit = bucket.limit ?: limit
        for (entry in bucket.entries.orEmpty()) {
            val previous = entries[entry.id]
            entries[entry.id] = if (previous == null) entry else entry.copy(
                binding = entry.binding ?: previous.binding,
                visibility = entry.visibility ?: previous.visibility,
                slot = entry.slot ?: previous.slot,
                variant = entry.variant ?: previous.variant,
            )
        }
    }
    return MergedBucket(defined = buckets.isNotEmpty(), limit = limit, entries = entries)
}

private fun hostsMatchScope(scope: UIPlacementScope, hosts: List<String>): Boolean {
    val separator = scope.raw.indexOf(':')
    return if (separator < 0) hosts.isNotEmpty() else hosts.contains(scope.raw.substring(0, separator))
}

/** Combined entry visibility choices across the scope chain; null means the recommendation declares no restriction. */
private fun combinedEntryChoiceVisibilities(
    snapshot: UIPlacementSnapshot,
    regionId: UIPlacementRegionID,
    layers: List<UIPlacementScope>,
    entryId: UIPlacementID,
): List<UIPlacementVisibility>? {
    var visibilities: List<UIPlacementVisibility>? = null
    for (scope in layers) {
        val choice: UIPlacementEntryChoices? = snapshot.recommendation.entryChoices.orEmpty().firstOrNull {
            it.scope == scope && it.regionId == regionId && it.id == entryId
        }
        if (choice?.visibilities != null) visibilities = choice.visibilities
    }
    return visibilities
}

private fun hasUserLimitOverride(
    snapshot: UIPlacementSnapshot,
    layers: List<UIPlacementScope>,
    regionId: UIPlacementRegionID,
): Boolean = snapshot.layout.overrides.any { bucket ->
    bucket.regionId == regionId && layers.any { it == bucket.scope } && bucket.limit != null
}

private fun hasUserVisibilityOverride(
    snapshot: UIPlacementSnapshot,
    layers: List<UIPlacementScope>,
    regionId: UIPlacementRegionID,
    entryId: UIPlacementID,
): Boolean = snapshot.layout.overrides.any { bucket ->
    bucket.regionId == regionId && layers.any { it == bucket.scope } &&
        bucket.entries.orEmpty().any { it.id == entryId && it.visibility in UIPlacementVisibility.ALL }
}

private fun legacyNarrowVisibilityTargets(
    snapshot: UIPlacementSnapshot,
    regionId: UIPlacementRegionID,
    entryId: UIPlacementID,
): List<UIPlacementTarget> = AndroidLegacyNarrowPlacementScopes.mapNotNull { scope ->
    val entry = snapshot.layout.overrides
        .firstOrNull { it.regionId == regionId && it.scope == scope }
        ?.entries?.firstOrNull { it.id == entryId && it.visibility in UIPlacementVisibility.ALL }
    if (entry != null) UIPlacementTarget(scope = scope, regionId = regionId, id = entryId) else null
}

