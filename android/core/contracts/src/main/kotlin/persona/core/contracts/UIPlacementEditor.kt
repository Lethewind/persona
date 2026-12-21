package persona.core.contracts

import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementConfirmation
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementOp
import persona.core.contracts.generated.UIPlacementPatch
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementUndoGroupedAdoption
import persona.core.contracts.generated.UIPlacementVisibility

enum class UIPlacementAccess { Loading, Ready, Saving, Unsupported, ReadOnly, Unavailable }

data class UIPlacementEditorState(
    val snapshot: UIPlacementSnapshot? = null,
    val access: UIPlacementAccess = UIPlacementAccess.Unavailable,
    val assistant: AssistantManagerChoice.Choice? = null,
)

enum class UIPlacementEditResult { Saved, Conflict, Unavailable, Failed }

interface UIPlacementEditor {
    val state: StateFlow<UIPlacementEditorState>
    fun refresh()
    suspend fun edit(preview: UIPlacementSnapshot, change: UIPlacementEdit): UIPlacementEditResult
}

sealed interface UIPlacementEdit {
    fun patch(preview: UIPlacementSnapshot): UIPlacementPatch
}

/** Operations that belong to one confirmed edit, sent under the same preview revision. */
data class UIPlacementBatchEdit(private val operations: List<UIPlacementOp>) : UIPlacementEdit {
    override fun patch(preview: UIPlacementSnapshot): UIPlacementPatch =
        UIPlacementPatch(
            owner = preview.layout.owner,
            revision = preview.layout.revision,
            operations = operations,
        )
}

/** One visibility choice, or a reset when [visibility] is null. A choice may also confirm a new native binding. */
data class UIPlacementVisibilityEdit(
    val target: UIPlacementTarget,
    val visibility: UIPlacementVisibility?,
    val adoptBinding: Boolean = false,
    val adoptVisibility: Boolean = false,
    /**
     * Additional visibility leaves cleared in the same atomic PATCH. Used to remove legacy narrower-scope
     * overrides that would otherwise keep shadowing a global write; every target here is cleared with the
     * visibility leaf alongside [target].
     */
    val additionalVisibilityClears: List<UIPlacementTarget> = emptyList(),
) : UIPlacementEdit {
    init {
        require(visibility !is UIPlacementVisibility.Unknown)
    }

    override fun patch(preview: UIPlacementSnapshot): UIPlacementPatch {
        val extraClears = additionalVisibilityClears.map {
            UIPlacementClearOverride(target = it, leaf = UIPlacementLeaf.Visibility)
        }
        val operations: List<UIPlacementOp> = if (visibility == null) {
            listOf(UIPlacementClearOverride(target = target, leaf = UIPlacementLeaf.Visibility)) + extraClears
        } else {
            buildList {
                if (adoptBinding) add(UIPlacementAdoptRecommendation(
                    revision = preview.layout.revision,
                    recommendationDigest = preview.recommendation.digest,
                    confirmed = buildList {
                        add(UIPlacementConfirmation(target, UIPlacementLeaf.Binding))
                        if (adoptVisibility) add(UIPlacementConfirmation(target, UIPlacementLeaf.Visibility))
                    },
                ))
                add(UIPlacementSetVisibility(target = target, visibility = visibility))
                addAll(extraClears)
            }
        }
        return UIPlacementPatch(
            owner = preview.layout.owner,
            revision = preview.layout.revision,
            operations = operations,
        )
    }
}

/**
 * Restore the exact pre-image of the latest explicit grouped adoption. The server accepts it only while the patch
 * revision and the operation revision both equal the marker's committed revision; any concurrent edit answers
 * revision_conflict with reread, after which the reader reloads the newest snapshot without replaying the undo.
 *
 * [revision] is the marker revision exposed by [UIPlacementSnapshot.protectedUndo]. It equals the preview layout
 * revision whenever the marker is currently available, but is carried separately so a stale preview still produces
 * the contract request and receives the authoritative reread conflict.
 */
data class UIPlacementGroupedUndoEdit(val revision: UIPlacementRevision) : UIPlacementEdit {
    override fun patch(preview: UIPlacementSnapshot): UIPlacementPatch = UIPlacementPatch(
        owner = preview.layout.owner,
        revision = preview.layout.revision,
        operations = listOf(UIPlacementUndoGroupedAdoption(revision = revision)),
    )
}
