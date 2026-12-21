package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.PlacementAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementRegion
import persona.core.moduleapi.project

enum class MessageFooterAction(
    placementName: String, @StringRes val label: Int, override val defaultVisibility: UIPlacementVisibility = UIPlacementVisibility.More,
) : PlacementAction {
    Copy("copy", R.string.chat_menu_copy, UIPlacementVisibility.Pinned),
    Translate("translate", R.string.chat_menu_translate, UIPlacementVisibility.Hidden),
    SelectText("select-text", R.string.chat_menu_select),
    Quote("quote", R.string.chat_menu_quote, UIPlacementVisibility.Pinned),
    Forward("forward", R.string.chat_menu_forward),
    ShareImage("share-image", R.string.chat_menu_share),
    Star("star", R.string.chat_menu_star),
    UseAsContext("use-as-context", R.string.chat_menu_context),
    Edit("edit", R.string.chat_menu_edit, UIPlacementVisibility.Pinned),
    Fork("fork", R.string.chat_menu_fork, UIPlacementVisibility.Pinned),
    RewindConversation("rewind-conversation", R.string.chat_menu_rewind),
    RewindCode("rewind-code", R.string.chat_rewind_code_and_conversation),
    Delete("delete", R.string.chat_delivery_delete),
    TurnUsage("turn-usage", R.string.chat_reply_details, UIPlacementVisibility.Pinned);

    override val id = UIPlacementID("core/message.$placementName")

    companion object {
        val actions: List<PlacementAction> = entries + SecondaryPlacementRegion.MessageFooter.actions
        val region = UIPlacementRegion(UIPlacementRegionID("core/message.footer"), actions.mapTo(linkedSetOf()) { it.id })
    }
}

enum class ComposerTool(val id: UIPlacementID, @StringRes val label: Int, val defaultVisibility: UIPlacementVisibility = UIPlacementVisibility.Pinned) {
    Attachments(UIPlacementID("core/composer.open-attachments"), R.string.chat_composer_add),
    LocalAttachment(UIPlacementID("core/composer.attach-local"), R.string.chat_layout_attach_local, UIPlacementVisibility.More),
    ReferenceFile(UIPlacementID("core/composer.reference-file"), R.string.chat_layout_reference_file, UIPlacementVisibility.More),
    ReferenceSession(UIPlacementID("core/composer.reference-session"), R.string.chat_layout_reference_session, UIPlacementVisibility.More),
    Expand(UIPlacementID("core/composer.expand"), persona.core.designsystem.R.string.designsystem_composer_expand),
    Model(UIPlacementID("core/composer.model"), R.string.chat_layout_model),
    Dictation(UIPlacementID("module/voice/dictation"), R.string.chat_composer_dictate);

    companion object {
        val region = UIPlacementRegion(
            UIPlacementRegionID("core/composer.actions"), entries.mapTo(mutableSetOf()) { it.id },
            entryVariants = mapOf(Model.id to ComposerModelVariant.entries.mapTo(mutableSetOf()) { it.id }),
        )
    }
}

/**
 * Process-block region registration (#36137). The unified non-user background-activity fold switch is a two-state
 * control (hidden folds, pinned expands) and defaults hidden; the conversation canvas binds its control in a later
 * phase. Only the leaf the server binds to Android is declared here, so the registry stays in exact parity.
 */
enum class MessageProcessBlock(
    val id: UIPlacementID,
    val defaultVisibility: UIPlacementVisibility = UIPlacementVisibility.Hidden,
) {
    BackgroundActivity(UIPlacementID("core/message.background-activity"));

    companion object {
        val region = UIPlacementRegion(
            UIPlacementRegionID("core/message.process-blocks"), entries.mapTo(mutableSetOf()) { it.id },
        )
    }
}

/**
 * Effective visibility of the background-activity fold leaf for [form], or null when the Hub does not advertise the
 * leaf for Android (an older Hub). The chat fold prefers this governed value over the legacy
 * `assistant.main_background_folded` boolean (#36137). This is a direct snapshot projection, not a shell action
 * placement, so it needs no new governed host mount.
 */
fun UIPlacementSnapshot.backgroundActivityVisibility(form: UIPlacementFormFactor): UIPlacementVisibility? =
    project(MessageProcessBlock.region, form)
        .entries.firstOrNull { it.id == MessageProcessBlock.BackgroundActivity.id }?.visibility

/** The accepted public layout is usable during a write. A read-only or unavailable Hub uses the native controls. */
internal fun UIPlacementEditorState.chatActionsSnapshot(): UIPlacementSnapshot? =
    snapshot.takeIf { access == UIPlacementAccess.Ready || access == UIPlacementAccess.Saving }

class ChatActionPlacement internal constructor(
    snapshot: UIPlacementSnapshot?, form: UIPlacementFormFactor, val region: UIPlacementRegion,
) {
    private val projection = snapshot?.project(region, form)
    private val entries = projection?.entries.orEmpty().associateBy { it.id }
    val modelVariant = if (snapshot?.entryPresentation == true) {
        ComposerModelVariant.entries.firstOrNull { it.id == entries[ComposerTool.Model.id]?.variant }
    } else null

    fun choice(action: PlacementAction) = entries[action.id]?.visibility ?: action.defaultVisibility
    fun choice(tool: ComposerTool) = entries[tool.id]?.visibility ?: tool.defaultVisibility
    fun orders(id: UIPlacementID): Boolean = projection?.orders(id) == true

    fun <T> order(actions: List<T>, id: (T) -> UIPlacementID?): List<T> = projection?.order(actions, id) ?: actions
}

@Composable
internal fun messageFooterPlacement(): ChatActionPlacement = currentConversationShell().messages
