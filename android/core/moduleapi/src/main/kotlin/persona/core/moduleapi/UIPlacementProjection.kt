package persona.core.moduleapi

import androidx.compose.runtime.compositionLocalOf
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementConfirmation
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryChoices
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementMoveBefore
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetEntryVariant
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVariantID
import persona.core.contracts.generated.UIPlacementVisibility

/** A real Android region and the entries and variants its native host implements. */
data class UIPlacementRegion(
    val id: UIPlacementRegionID,
    val entries: Set<UIPlacementID>,
    val variants: Set<UIPlacementVariantID> = emptySet(),
    val entryVariants: Map<UIPlacementID, Set<UIPlacementEntryVariantID>> = emptyMap(),
    val nativeVisibility: Map<UIPlacementID, UIPlacementVisibility> = emptyMap(),
)

enum class UIPlacementFormFactor(form: String) {
    Compact("compact"),
    Regular("regular");

    /** The narrowest client scope this form factor writes to (`android:compact` / `android:regular`). */
    val clientScope = UIPlacementScope("$AndroidHost:$form")
    internal val layers = listOf(UIPlacementScope("global"), UIPlacementScope(form), clientScope)
}

data class UIPlacementProjection(
    val entries: List<UIPlacementEntry>,
    val limit: Int?,
    val variant: UIPlacementVariantID?,
    private val orders: List<List<UIPlacementID>>,
    val entryChoices: Map<UIPlacementID, UIPlacementEntryChoices>,
) {
    fun orders(id: UIPlacementID): Boolean = orders.any { id in it }

    /** Reorder ranked actions in their native slots. Unranked actions keep their positions. */
    fun <T> order(native: List<T>, id: (T) -> UIPlacementID?): List<T> =
        orders.fold(native) { actions, order ->
            val rank = order.withIndex().associate { it.value to it.index }
            val sorted = actions.filter { id(it) in rank }.sortedBy { rank[id(it)] }.iterator()
            actions.map { if (id(it) in rank) sorted.next() else it }
        }
}

/** The chat's own Hub pairing supplies this state. Standalone hosts start with their bundled defaults. */
val LocalUIPlacementState = compositionLocalOf<StateFlow<UIPlacementEditorState>?> { null }

fun UIPlacementSnapshot.project(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
): UIPlacementProjection {
    val accepted = layout.baseline.layers(region, form) + layout.overrides.layers(region, form)
    val available = recommendation.baseline.layers(region, form).flatMap { it.entries.orEmpty() }
        .mapNotNull { entry -> entry.binding?.let { entry.id to it } }.toMap()

    val entries = linkedMapOf<UIPlacementID, UIPlacementEntry>()
    for (bucket in accepted) {
        for (entry in bucket.entries.orEmpty()) {
            val previous = entries[entry.id]
            entries[entry.id] = entry.copy(
                binding = entry.binding ?: previous?.binding,
                visibility = entry.visibility ?: previous?.visibility,
                slot = entry.slot ?: previous?.slot,
                variant = entry.variant ?: previous?.variant,
            )
        }
    }
    // Apply order after membership so a broad scope can order items supplied by a narrower one.
    for (id in accepted.flatMap { it.order.orEmpty() }) entries.putIfAbsent(id, UIPlacementEntry(id))
    val visible = entries.values.filter {
        it.id in region.entries && it.visibility in UIPlacementVisibility.ALL &&
            AndroidHost in it.binding?.hosts.orEmpty() && AndroidHost in available[it.id]?.hosts.orEmpty()
    }
    val supported = visible.mapTo(hashSetOf()) { it.id }
    val orders = accepted.mapNotNull { bucket ->
        bucket.order?.distinct()?.filter(supported::contains)?.takeIf { it.size > 1 }
    }
    val narrowest = accepted.asReversed()
    val projection = UIPlacementProjection(
        entries = visible,
        limit = narrowest.firstNotNullOfOrNull { it.limit },
        variant = narrowest.firstNotNullOfOrNull { it.variant?.takeIf(region.variants::contains) },
        orders = orders,
        entryChoices = entryChoices(region, form),
    )
    return projection.copy(entries = projection.order(visible) { it.id })
}

private fun UIPlacementSnapshot.entryChoices(region: UIPlacementRegion, form: UIPlacementFormFactor): Map<UIPlacementID, UIPlacementEntryChoices> {
    if (!entryPresentation) return emptyMap()
    return recommendation.entryChoices.orEmpty().filter {
        it.scope == form.clientScope && it.regionId == region.id && it.id in region.entries
    }.associateBy { it.id }
}

class UIPlacementEntryVariantTarget internal constructor(
    private val target: UIPlacementTarget,
    val variants: List<UIPlacementEntryVariantID>,
    val hasOverride: Boolean,
    private val adoption: UIPlacementAdoptRecommendation?,
) {
    fun change(variant: UIPlacementEntryVariantID?): UIPlacementEdit? = when {
        variant == null && hasOverride -> UIPlacementBatchEdit(listOf(UIPlacementClearOverride(target = target, leaf = UIPlacementLeaf.EntryVariant)))
        variant != null && variant in variants -> UIPlacementBatchEdit(listOfNotNull(adoption, UIPlacementSetEntryVariant(target = target, variant = variant)))
        else -> null
    }
}

fun UIPlacementSnapshot.entryVariantTarget(region: UIPlacementRegion, form: UIPlacementFormFactor, id: UIPlacementID): UIPlacementEntryVariantTarget? {
    val native = region.entryVariants[id] ?: return null
    val variants = entryChoices(region, form)[id]?.variants.orEmpty().filter(native::contains).distinct()
    if (variants.isEmpty()) return null
    val entry = visibilityTarget(region, form, id) ?: return null
    val own = layout.overrides.firstOrNull { it.regionId == region.id && it.scope == form.clientScope }
    val override = own?.entries?.firstOrNull { it.id == id }?.variant
    val adoption = entry.confirmations().firstOrNull { it.leaf == UIPlacementLeaf.Binding }?.let {
        UIPlacementAdoptRecommendation(revision = layout.revision, recommendationDigest = recommendation.digest, confirmed = listOf(it))
    }
    return UIPlacementEntryVariantTarget(entry.target, variants, override in variants, adoption)
}

/** Only visibility of a native entry is editable here. Reset addresses its exact client-layer leaf. */
class UIPlacementVisibilityTarget internal constructor(
    internal val target: UIPlacementTarget,
    private val adoptBinding: Boolean,
    private val adoptVisibility: Boolean,
    val hasOverride: Boolean,
    /**
     * Global-scope override presence, distinct from [hasOverride] which also counts legacy narrower shadows. The
     * global reset clears the global leaf only when this is true; legacy leaves are listed in [legacyClearTargets].
     */
    internal val globalHasOverride: Boolean = hasOverride,
    /**
     * Older narrower-scope visibility overrides (`compact`/`regular`/`android:compact`/`android:regular`) that would
     * keep shadowing a global write. They are cleared atomically in the same PATCH so the receipt projects the new
     * global value immediately (#36137 round 2).
     */
    internal val legacyClearTargets: List<UIPlacementTarget> = emptyList(),
) {
    internal fun confirmations(): List<UIPlacementConfirmation> = buildList {
        if (adoptBinding) add(UIPlacementConfirmation(target, UIPlacementLeaf.Binding))
        if (adoptVisibility) add(UIPlacementConfirmation(target, UIPlacementLeaf.Visibility))
    }

    fun change(visibility: UIPlacementVisibility?): UIPlacementVisibilityEdit =
        UIPlacementVisibilityEdit(
            target = target,
            visibility = visibility,
            adoptBinding = adoptBinding,
            adoptVisibility = adoptVisibility,
            additionalVisibilityClears = legacyClearTargets,
        )
}

/** Move one native action before another, adopting only the bindings needed by this move. */
fun UIPlacementSnapshot.moveBefore(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
    id: UIPlacementID,
    before: UIPlacementID,
    visibleOrder: List<UIPlacementID> = listOf(id, before),
): UIPlacementEdit? {
    if (id == before || before !in visibleOrder) return null
    val moving = visibilityTarget(region, form, id) ?: return null
    val peers = visibleOrder.filter { it != id && visibilityTarget(region, form, it) != null }.toMutableList()
    val anchor = peers.indexOf(before)
    if (anchor < 0) return null
    peers.add(anchor, id)
    return UIPlacementBatchEdit(buildList {
        val confirmed = (listOf(id, before) + peers).distinct().flatMap { visibilityTarget(region, form, it)?.confirmations().orEmpty() }
        if (confirmed.isNotEmpty()) add(UIPlacementAdoptRecommendation(
            revision = layout.revision, recommendationDigest = recommendation.digest, confirmed = confirmed,
        ))
        // First adoption copies the recommended visibility. Moving a visible native peer must not hide it.
        val recommended = recommendation.baseline.layers(region, form)
        for (confirmation in confirmed) {
            if (confirmation.leaf != UIPlacementLeaf.Binding) continue
            val target = confirmation.target
            val entryId = target.id ?: continue
            val native = region.nativeVisibility[entryId] ?: continue
            if (native != UIPlacementVisibility.Hidden && recommended.visibilityOf(entryId) == UIPlacementVisibility.Hidden) {
                add(UIPlacementSetVisibility(target = target, visibility = native))
            }
        }
        for ((first, second) in peers.zipWithNext().asReversed()) {
            add(UIPlacementMoveBefore(target = moving.target.copy(id = first), beforeId = second))
        }
    })
}

/** Clear the visible Android window's overrides for the actions this region's host implements. */
fun UIPlacementSnapshot.restoreRegion(region: UIPlacementRegion, form: UIPlacementFormFactor): UIPlacementEdit? {
    val own = layout.overrides.firstOrNull { it.regionId == region.id && it.scope == form.clientScope } ?: return null
    val operations = buildList {
        for (id in region.entries) {
            val entry = visibilityTarget(region, form, id) ?: continue
            if (entry.hasOverride) add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Visibility))
            if (entryVariantTarget(region, form, id)?.hasOverride == true) {
                add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.EntryVariant))
            }
            if (id in own.order.orEmpty()) add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Order))
        }
    }
    return operations.takeIf { it.isNotEmpty() }?.let(::UIPlacementBatchEdit)
}

fun UIPlacementSnapshot.visibilityTarget(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
    id: UIPlacementID,
): UIPlacementVisibilityTarget? {
    val recommended = recommendation.baseline.layers(region, form)
    if (id !in region.entries || AndroidHost !in recommended.bindingHosts(id)) return null
    val overrides = layout.overrides.layers(region, form)
    val accepted = layout.baseline.layers(region, form) + overrides
    val adoptBinding = AndroidHost !in accepted.bindingHosts(id)
    if (adoptBinding && recommendation.digest.isBlank()) return null
    val ownEntry = overrides.firstOrNull { it.scope == form.clientScope }?.entries?.firstOrNull { it.id == id }
    return UIPlacementVisibilityTarget(
        UIPlacementTarget(form.clientScope, region.id, id),
        adoptBinding,
        // A newly bound Android action can inherit a different default from a saved Web baseline.
        adoptVisibility = adoptBinding && layout.baseline.layers(region, form).visibilityOf(id)?.let {
            it != recommended.visibilityOf(id)
        } == true,
        hasOverride = ownEntry?.visibility in UIPlacementVisibility.ALL,
    )
}

private fun List<UIPlacementBucket>.layers(region: UIPlacementRegion, form: UIPlacementFormFactor) =
    layers(region, form.layers)

private fun List<UIPlacementBucket>.layers(region: UIPlacementRegion, scopes: List<UIPlacementScope>) =
    scopes.mapNotNull { scope -> firstOrNull { it.scope == scope && it.regionId == region.id } }

/** The one global scope the product-wide background-activity fold decision is written at (#36137). */
private val globalPlacementScope = UIPlacementScope("global")

/**
 * Every non-global scope the form-factor layers may carry for an Android leaf: the shared `compact`/`regular`
 * buckets and the Android client `android:compact`/`android:regular` buckets. Older builds wrote the fold
 * toggle into the client scope; those buckets keep shadowing a global-only write until explicitly cleared (#36137 r2).
 */
private val legacyNarrowScopes: List<UIPlacementScope> =
    UIPlacementFormFactor.entries.flatMap { it.layers }
        .filter { it != globalPlacementScope }
        .distinct()

/** Narrow-scope visibility overrides for [id] that currently shadow the global decision in [this] snapshot. */
private fun UIPlacementSnapshot.legacyNarrowVisibilityTargets(
    region: UIPlacementRegion,
    id: UIPlacementID,
): List<UIPlacementTarget> = legacyNarrowScopes.mapNotNull { scope ->
    val entry = layout.overrides
        .firstOrNull { it.regionId == region.id && it.scope == scope }
        ?.entries?.firstOrNull { it.id == id }
    if (entry?.visibility in UIPlacementVisibility.ALL) {
        UIPlacementTarget(scope, region.id, id)
    } else {
        null
    }
}

/**
 * Visibility target bound to the single [globalPlacementScope] for a product-wide leaf such as
 * `core/message.background-activity`. That fold toggle is one global decision bridged to the canonical
 * `assistant.main_background_folded` setting (server `ReconcileBackgroundActivityState`; the Web workbench writes
 * `scope: "global"` too). Its edit must NOT use the form-factor client scope (`android:compact`/`android:regular`),
 * which the hub reconciles against the global truth on read and would make the toggle bounce. The generic
 * [visibilityTarget] stays form-scoped for every other action.
 *
 * A pre-existing narrow override is still part of the effective value, so [UIPlacementVisibilityTarget.hasOverride]
 * reports it and [UIPlacementVisibilityTarget.change] clears it atomically with the global write; otherwise the
 * narrower layer would keep winning in `project()` until an unrelated reread (#36137 round 2, P1).
 */
fun UIPlacementSnapshot.globalVisibilityTarget(
    region: UIPlacementRegion,
    id: UIPlacementID,
): UIPlacementVisibilityTarget? {
    val scopes = listOf(globalPlacementScope)
    val recommended = recommendation.baseline.layers(region, scopes)
    if (id !in region.entries || AndroidHost !in recommended.bindingHosts(id)) return null
    val overrides = layout.overrides.layers(region, scopes)
    val accepted = layout.baseline.layers(region, scopes) + overrides
    val adoptBinding = AndroidHost !in accepted.bindingHosts(id)
    if (adoptBinding && recommendation.digest.isBlank()) return null
    val ownEntry = overrides.firstOrNull { it.scope == globalPlacementScope }?.entries?.firstOrNull { it.id == id }
    val globalHasOverride = ownEntry?.visibility in UIPlacementVisibility.ALL
    val legacyClearTargets = legacyNarrowVisibilityTargets(region, id)
    return UIPlacementVisibilityTarget(
        UIPlacementTarget(globalPlacementScope, region.id, id),
        adoptBinding,
        // A newly bound Android action can inherit a different default from a saved Web baseline.
        adoptVisibility = adoptBinding && layout.baseline.layers(region, scopes).visibilityOf(id)?.let {
            it != recommended.visibilityOf(id)
        } == true,
        hasOverride = globalHasOverride || legacyClearTargets.isNotEmpty(),
        globalHasOverride = globalHasOverride,
        legacyClearTargets = legacyClearTargets,
    )
}

/**
 * Clear this region's global-scope visibility/order overrides for the actions it implements, together with any
 * legacy narrow-scope visibility shadows (`compact`/`regular`/`android:compact`/`android:regular`) in one atomic
 * batch. The global counterpart of [restoreRegion], used by the product-wide background-activity leaf whose reset
 * must land in `global` (#36137). It is non-null even when no global bucket exists but a legacy narrow override does,
 * so the section reset can converge a historical window-scope row back to the global truth.
 */
fun UIPlacementSnapshot.restoreGlobalRegion(region: UIPlacementRegion): UIPlacementEdit? {
    val own = layout.overrides.firstOrNull { it.regionId == region.id && it.scope == globalPlacementScope }
    val operations = buildList {
        for (id in region.entries) {
            val entry = globalVisibilityTarget(region, id) ?: continue
            if (entry.globalHasOverride) {
                add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Visibility))
            }
            if (id in own?.order.orEmpty()) {
                add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Order))
            }
            for (legacyTarget in entry.legacyClearTargets) {
                add(UIPlacementClearOverride(target = legacyTarget, leaf = UIPlacementLeaf.Visibility))
            }
        }
    }
    return operations.takeIf { it.isNotEmpty() }?.let(::UIPlacementBatchEdit)
}

private fun List<UIPlacementBucket>.bindingHosts(id: UIPlacementID): List<String> =
    asReversed().firstNotNullOfOrNull { bucket -> bucket.entries?.firstOrNull { it.id == id }?.binding }?.hosts.orEmpty()

private fun List<UIPlacementBucket>.visibilityOf(id: UIPlacementID): UIPlacementVisibility? =
    asReversed().firstNotNullOfOrNull { bucket -> bucket.entries?.firstOrNull { it.id == id }?.visibility }

private const val AndroidHost = "android"
