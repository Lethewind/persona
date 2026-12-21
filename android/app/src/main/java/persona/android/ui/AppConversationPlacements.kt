package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.JModelPill
import persona.core.designsystem.JRadio
import persona.core.designsystem.JRow
import persona.core.designsystem.ModelPillContent
import persona.core.designsystem.ModelPillWidth
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementEntryVariantTarget
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.entryVariantTarget
import persona.core.moduleapi.globalVisibilityTarget
import persona.core.moduleapi.moveBefore
import persona.core.moduleapi.restoreGlobalRegion
import persona.core.moduleapi.restoreRegion
import persona.core.moduleapi.visibilityTarget
import persona.feature.chat.ChatActionPlacement
import persona.feature.chat.ComposerModelVariant
import persona.feature.chat.ComposerTool
import persona.feature.chat.ConversationHeaderAction
import persona.feature.chat.ConversationShell
import persona.feature.chat.LocalSavedPromptPlacements
import persona.feature.chat.LocalSavedPrompts
import persona.feature.chat.MessageFooterAction
import persona.feature.chat.MessageProcessBlock
import persona.feature.chat.SavedPromptPlacement
import persona.feature.chat.backgroundActivityVisibility
import persona.feature.settings.ConversationPlacements
import persona.feature.settings.PlacementRow
import persona.feature.settings.PlacementSection
import persona.feature.settings.PromptSection
import persona.feature.settings.R
import persona.feature.settings.layoutLabel

internal object AppConversationPlacements : ConversationPlacements {
    @Composable
    override fun header(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection {
        val layout = remember(state, form) { ConversationShell(state, form) }.header
        val rows = ConversationHeaderAction.entries.map { action ->
            PlacementRow(action.id, stringResource(action.label), layout.choice(action), layout.target(action))
        }
        return PlacementSection(rows, layout.restore())
    }

    @Composable
    override fun hasPrompts() = LocalSavedPromptPlacements.current != null

    @Composable
    override fun prompts(form: UIPlacementFormFactor): PromptSection? {
        val source = LocalSavedPromptPlacements.current ?: return null
        val current = source.editor.state.collectAsStateWithLifecycle().value
        val state = if (current.assistant == source.assistant) current else UIPlacementEditorState(access = UIPlacementAccess.Loading)
        val snapshot = source.snapshot(state)
        val prompts = LocalSavedPrompts.current
        val layout = remember(snapshot, form, prompts) { SavedPromptPlacement(snapshot, form, prompts) }
        val rows = prompts.map { prompt ->
            PlacementRow(SavedPromptPlacement.id(prompt.id), prompt.name, layout.choice(prompt.id), layout.target(prompt.id))
        }
        return PromptSection(source.editor, state.copy(snapshot = snapshot), PlacementSection(rows, layout.restore()))
    }

    @Composable
    override fun messages(state: UIPlacementEditorState, form: UIPlacementFormFactor) =
        tools(state, form, ConversationShell::messages) { layout ->
            MessageFooterAction.entries.map { PlacementRow(it.id, stringResource(it.label), layout.choice(it)) } +
                SecondaryPlacementRegion.MessageFooter.actions.map { PlacementRow(it.id, stringResource(it.layoutLabel), layout.choice(it)) }
        }

    @Composable
    override fun processBlocks(state: UIPlacementEditorState, form: UIPlacementFormFactor): PlacementSection {
        val shell = remember(state, form) { ConversationShell(state, form) }
        val preview = shell.actionSnapshot
        val region = MessageProcessBlock.region
        val id = MessageProcessBlock.BackgroundActivity.id
        val choice = preview?.backgroundActivityVisibility(form)
            ?: MessageProcessBlock.BackgroundActivity.defaultVisibility
        val choiceLabels = mapOf(
            UIPlacementVisibility.Hidden to stringResource(R.string.settings_layout_background_collapsed),
            UIPlacementVisibility.Pinned to stringResource(R.string.settings_layout_background_expanded),
        )
        val row = PlacementRow(
            id = id,
            title = stringResource(R.string.settings_layout_background_activity),
            choice = choice,
            // The fold toggle is one global product decision bridged to assistant.main_background_folded; its write
            // and reset must target the global scope, not this window's android:compact/regular override (#36137).
            target = preview?.globalVisibilityTarget(region, id),
            choices = listOf(UIPlacementVisibility.Hidden, UIPlacementVisibility.Pinned),
            choiceLabels = choiceLabels,
        )
        return PlacementSection(listOf(row), preview?.restoreGlobalRegion(region))
    }

    @Composable
    override fun composer(state: UIPlacementEditorState, form: UIPlacementFormFactor) =
        tools(state, form, ConversationShell::composer) { layout ->
            ComposerTool.entries.map { PlacementRow(it.id, stringResource(it.label), layout.choice(it)) }
        }

    @Composable
    private fun tools(
        state: UIPlacementEditorState, form: UIPlacementFormFactor, select: (ConversationShell) -> ChatActionPlacement,
        actions: @Composable (ChatActionPlacement) -> List<PlacementRow>,
    ): PlacementSection {
        val shell = remember(state, form) { ConversationShell(state, form) }
        val preview = shell.actionSnapshot
        val layout = select(shell)
        val region = layout.region
        val rows = layout.order(actions(layout)) { it.id }.map { row ->
            val display = if (row.id == ComposerTool.Model.id) preview?.entryVariantTarget(region, form, row.id) else null
            row.copy(target = preview?.visibilityTarget(region, form, row.id), modelDisplay = display?.let { target ->
                { ready, save -> ModelDisplayOptions(target, layout.modelVariant, ready, save) }
            })
        }
        return PlacementSection(rows, preview?.restoreRegion(region, form)) { id, before, order ->
            preview?.moveBefore(region, form, id, before, order)
        }
    }
}

@Composable
private fun ModelDisplayOptions(
    target: UIPlacementEntryVariantTarget, current: ComposerModelVariant?, ready: Boolean, save: (UIPlacementEdit?) -> Unit,
) {
    val example = stringResource(R.string.settings_layout_model_example)
    val provider = stringResource(R.string.settings_layout_model_provider_example)
    for (variant in ComposerModelVariant.entries) {
        if (variant.id !in target.variants) continue
        val label = stringResource(when (variant) {
            ComposerModelVariant.Full -> R.string.settings_layout_model_full
            ComposerModelVariant.Compact -> R.string.settings_layout_model_compact
        })
        val selected = variant == (current ?: ComposerModelVariant.Full)
        val sample = when (variant) {
            ComposerModelVariant.Full -> stringResource(R.string.settings_layout_model_preview_full, example)
            ComposerModelVariant.Compact -> stringResource(R.string.settings_layout_model_preview_compact)
        }
        JRow(label, Modifier.semantics { stateDescription = sample }, titleLines = Int.MAX_VALUE, enabled = ready, role = Role.RadioButton,
            leading = { JRadio(selected, onClick = null) },
            trailing = {
                JModelPill(ModelPillContent(provider, example), label, onClick = null, modifier = Modifier.clearAndSetSemantics {},
                    width = variant.width(ModelPillWidth.AgentComposer))
            },
            onClick = { if (!selected || !target.hasOverride) save(target.change(variant.id)) })
    }
    if (target.hasOverride) {
        JRow(stringResource(R.string.settings_layout_model_restore), titleLines = Int.MAX_VALUE, enabled = ready,
            chevron = false, onClick = { save(target.change(null)) })
    }
}
