package persona.core.contracts

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.Transient
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation

const val UIPlacementsFeature = "ui_placements_v1"
const val UIPlacementEntryPresentationFeature = "ui_placements_entry_presentation_v1"

data class UIPlacementsChangedEvent(val invalidation: UIPlacementInvalidation) : ServerEvent

/**
 * The accepted layout defines preferences. The recommendation describes current availability and adoption choices.
 *
 * [protectedUndo] is the server's revision-bound undo marker for the latest explicit grouped adoption. It is present
 * only while its committed revision equals the current layout revision, so it doubles as the availability flag. Hubs
 * that predate protected undo omit the member and it decodes as null; the large previous image never reaches clients.
 */
@Serializable
data class UIPlacementSnapshot(
    val layout: UIPlacementLayout,
    val recommendation: UIPlacementRecommendation,
    @SerialName("protected_undo") val protectedUndo: UIPlacementProtectedUndo? = null,
    @Transient val entryPresentation: Boolean = false,
)
