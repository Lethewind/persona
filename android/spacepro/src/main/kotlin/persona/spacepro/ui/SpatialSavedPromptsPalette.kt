package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.SessionKey
import persona.spacepro.R
import persona.spacepro.state.SpatialSavedPromptsState

/** Action callbacks for the Wave 12 Saved Prompts spatial composer palette. */
class SavedPromptActions(
    val onRefresh: () -> Unit,
    val onSave: (id: String?, name: String, text: String) -> Unit,
    val onDelete: (id: String, expectedName: String, expectedText: String) -> Unit,
    val onMove: (id: String, delta: Int) -> Unit,
)

/**
 * Calm, single-layer Cloud Crystal Saved Prompts quick-insert palette mounted inside the Assistant
 * composer capsule: 1 pinch inserts a saved prompt into the draft without VR keyboard typing, with
 * a strictly height-bounded scrollable body and an inline save/manage drawer so the composer text
 * field and action row stay visible even at the 680 dp minimum spatial window height.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialSavedPromptsPalette(
    visible: Boolean,
    sessionKey: SessionKey?,
    promptsState: SpatialSavedPromptsState,
    currentDraft: String,
    actions: SavedPromptActions,
    onInsertPrompt: (String) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    var managing by remember(sessionKey) { mutableStateOf(false) }
    var pendingDeletePrompt by remember(sessionKey) { mutableStateOf<persona.core.contracts.api.SavedPrompt?>(null) }
    var draftName by remember(sessionKey) { mutableStateOf("") }
    var draftBody by remember(sessionKey) { mutableStateOf("") }
    var submittedName by remember(sessionKey) { mutableStateOf<String?>(null) }
    var submittedBody by remember(sessionKey) { mutableStateOf<String?>(null) }
    var lastHandledSaveSeq by remember(sessionKey) { mutableLongStateOf(promptsState.saveSuccessSeq) }

    LaunchedEffect(visible, managing, promptsState.activeManager, promptsState.prompts) {
        val armed = pendingDeletePrompt
        if (!visible || !managing || (armed != null && promptsState.prompts.none { it.id == armed.id && it.name == armed.name && it.text == armed.text })) {
            pendingDeletePrompt = null
        }
    }

    LaunchedEffect(promptsState.saveSuccessSeq) {
        if (promptsState.saveSuccessSeq > lastHandledSaveSeq) {
            lastHandledSaveSeq = promptsState.saveSuccessSeq
            playSound(SpatialSoundCue.Success)
            if (submittedName == null || (draftName.trim() == submittedName && draftBody.trim() == submittedBody)) {
                draftName = ""
                draftBody = ""
            }
            submittedName = null
            submittedBody = null
        } else if (promptsState.saveSuccessSeq < lastHandledSaveSeq) {
            lastHandledSaveSeq = promptsState.saveSuccessSeq
            submittedName = null
            submittedBody = null
        }
    }

    AnimatedVisibility(
        visible = visible,
        enter = SpatialMotion.revealEnter(reduceMotion),
        exit = SpatialMotion.revealExit(reduceMotion),
        modifier = modifier,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(max = 260.dp)
                .padding(bottom = SpatialTokens.GapCozy)
                .clip(RoundedCornerShape(SpatialTokens.CardRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                .padding(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_saved_prompts_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = PicoTheme.colorScheme.labelPrimary,
                    modifier = Modifier.weight(1f),
                    maxLines = 1,
                )
                val expand: () -> Unit = {
                    val nextManaging = !managing
                    managing = nextManaging
                    if (nextManaging && draftBody.isBlank() && currentDraft.isNotBlank()) {
                        draftBody = currentDraft.trim()
                    }
                }
                Button(
                    onClick = expand,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = if (managing) palette.accent else palette.controlFill,
                        contentColor = if (managing) Color.White else palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (managing) R.string.spacepro_done else R.string.spacepro_saved_prompts_manage,
                        ),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .weight(1f, fill = false)
                    .verticalScroll(rememberScrollState()),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (!promptsState.error.isNullOrBlank()) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        Text(
                            text = localizedNotice(promptsState.error),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                            modifier = Modifier.weight(1f),
                        )
                        val retry: () -> Unit = { actions.onRefresh() }
                        Button(
                            onClick = retry,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.controlFill,
                                contentColor = palette.primaryInk,
                            ),
                        ) {
                            Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                        }
                    }
                }

                if (managing) {
                    val nameLabel = stringResource(R.string.spacepro_saved_prompts_name_placeholder)
                    val bodyLabel = stringResource(R.string.spacepro_saved_prompts_body_placeholder)
                    val canSave = draftName.trim().isNotEmpty() && draftBody.trim().isNotEmpty() && !promptsState.isMutating
                    val confirm: () -> Unit = {
                        val cleanName = draftName.trim()
                        val cleanBody = draftBody.trim()
                        if (cleanName.isNotEmpty() && cleanBody.isNotEmpty() && !promptsState.isMutating) {
                            confirmHaptic()
                            submittedName = cleanName
                            submittedBody = cleanBody
                            actions.onSave(null, cleanName, cleanBody)
                        }
                    }
                    if (!promptsState.saveError.isNullOrBlank()) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Text(
                                text = localizedNotice(promptsState.saveError),
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                modifier = Modifier.weight(1f),
                            )
                            if (canSave) {
                                val retry: () -> Unit = confirm
                                Button(
                                    onClick = retry,
                                    size = ButtonDefaults.Regular,
                                    modifier = Modifier.spatialCompactHitTarget(),
                                    colors = ButtonDefaults.buttonColors(
                                        containerColor = palette.controlFill,
                                        contentColor = palette.primaryInk,
                                    ),
                                ) {
                                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                                }
                            }
                        }
                    }
                    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Box(
                                modifier = Modifier
                                    .weight(1f)
                                    .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(palette.canvasSurface)
                                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .padding(horizontal = 12.dp, vertical = 10.dp),
                                contentAlignment = Alignment.CenterStart,
                            ) {
                                if (draftName.isEmpty()) {
                                    Text(
                                        text = nameLabel,
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelTertiary,
                                        maxLines = 1,
                                    )
                                }
                                BasicTextField(
                                    value = draftName,
                                    onValueChange = { draftName = it },
                                    enabled = !promptsState.saving,
                                    singleLine = true,
                                    textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                                    cursorBrush = SolidColor(palette.accent),
                                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Next),
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .semantics { contentDescription = nameLabel },
                                )
                            }
                            Button(
                                onClick = confirm,
                                enabled = canSave,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = palette.accent,
                                    contentColor = Color.White,
                                ),
                            ) {
                                Text(
                                    text = stringResource(R.string.spacepro_saved_prompts_save),
                                    style = spatialMetaStyle(),
                                    maxLines = 1,
                                )
                            }
                        }
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.canvasSurface)
                                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = 12.dp, vertical = 10.dp),
                            contentAlignment = Alignment.CenterStart,
                        ) {
                            if (draftBody.isEmpty()) {
                                Text(
                                    text = bodyLabel,
                                    style = spatialMetaStyle(),
                                    color = PicoTheme.colorScheme.labelTertiary,
                                    maxLines = 1,
                                )
                            }
                            BasicTextField(
                                value = draftBody,
                                onValueChange = { draftBody = it },
                                enabled = !promptsState.saving,
                                maxLines = 3,
                                textStyle = spatialBodyStyle().copy(color = PicoTheme.colorScheme.labelPrimary),
                                cursorBrush = SolidColor(palette.accent),
                                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                                keyboardActions = KeyboardActions(onDone = { if (canSave) confirm() }),
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .semantics { contentDescription = bodyLabel },
                            )
                        }
                    }
                }

                if (promptsState.loading && promptsState.prompts.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_saved_prompts_loading),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                } else if (promptsState.prompts.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_saved_prompts_empty),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                } else if (!managing) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        promptsState.prompts.forEach { prompt ->
                            val confirm: () -> Unit = {
                                confirmHaptic()
                                playSound(SpatialSoundCue.On)
                                onInsertPrompt(prompt.text)
                            }
                            Box(
                                modifier = Modifier
                                    .spatialCompactHitTarget()
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(palette.canvasSurface)
                                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .spatialControlFocus(SpatialTokens.ControlRadius)
                                    .clickable(role = Role.Button, onClick = confirm)
                                    .padding(horizontal = 16.dp, vertical = 10.dp),
                                contentAlignment = Alignment.CenterStart,
                            ) {
                                Text(
                                    text = prompt.name,
                                    style = spatialMetaStyle().copy(fontWeight = FontWeight.Medium),
                                    color = PicoTheme.colorScheme.labelPrimary,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                } else {
                    val busy = promptsState.isMutating
                    Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                        promptsState.prompts.forEachIndexed { idx, prompt ->
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(palette.canvasSurface)
                                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .padding(horizontal = 12.dp, vertical = 8.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            ) {
                                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                    Text(
                                        text = prompt.name,
                                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                        color = PicoTheme.colorScheme.labelPrimary,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    Text(
                                        text = prompt.text,
                                        style = spatialMetaStyle(),
                                        color = PicoTheme.colorScheme.labelSecondary,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                                if (pendingDeletePrompt?.id == prompt.id &&
                                    pendingDeletePrompt?.name == prompt.name &&
                                    pendingDeletePrompt?.text == prompt.text
                                ) {
                                    val cancel: () -> Unit = { pendingDeletePrompt = null }
                                    Button(
                                        onClick = cancel,
                                        enabled = !busy,
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.controlFill,
                                            contentColor = palette.primaryInk,
                                        ),
                                    ) {
                                        Text(stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                                    }
                                    Spacer(Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                                    val confirmedSnapshot = pendingDeletePrompt
                                    val confirm: () -> Unit = {
                                        confirmHaptic()
                                        pendingDeletePrompt = null
                                        val target = confirmedSnapshot ?: prompt
                                        actions.onDelete(target.id, target.name, target.text)
                                    }
                                    Button(
                                        onClick = confirm,
                                        enabled = !busy,
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.dangerAccent,
                                            contentColor = Color.White,
                                        ),
                                    ) {
                                        Text(stringResource(R.string.spacepro_saved_prompts_confirm_delete), style = spatialMetaStyle(), maxLines = 1)
                                    }
                                } else {
                                    if (idx > 0) {
                                        val back: () -> Unit = {
                                            pendingDeletePrompt = null
                                            actions.onMove(prompt.id, -1)
                                        }
                                        Button(
                                            onClick = back,
                                            enabled = !busy,
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.controlFill,
                                                contentColor = palette.primaryInk,
                                            ),
                                        ) {
                                            Text(stringResource(R.string.spacepro_saved_prompts_move_up), style = spatialMetaStyle(), maxLines = 1)
                                        }
                                        Spacer(Modifier.width(SpatialTokens.DestructiveGap - SpatialTokens.GapMin))
                                    }
                                    val dismiss: () -> Unit = {
                                        pendingDeletePrompt = prompt
                                    }
                                    Button(
                                        onClick = dismiss,
                                        enabled = !busy,
                                        size = ButtonDefaults.Regular,
                                        modifier = Modifier.spatialCompactHitTarget(),
                                        colors = ButtonDefaults.buttonColors(
                                            containerColor = palette.dangerContainer,
                                            contentColor = palette.dangerAccent,
                                        ),
                                    ) {
                                        Text(stringResource(R.string.spacepro_saved_prompts_delete), style = spatialMetaStyle(), maxLines = 1)
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

/** Compact composer footer button toggling the Saved Prompts quick-insert palette. */
@Composable
internal fun SpatialSavedPromptsTogglePill(
    expanded: Boolean,
    count: Int,
    onToggle: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val expandedLabel = stringResource(R.string.spacepro_state_expanded)
    val collapsedLabel = stringResource(R.string.spacepro_state_collapsed)
    val toggleExpanded: () -> Unit = onToggle
    Button(
        onClick = toggleExpanded,
        size = ButtonDefaults.Regular,
        modifier = Modifier
            .spatialCompactHitTarget()
            .semantics { stateDescription = if (expanded) expandedLabel else collapsedLabel },
        colors = ButtonDefaults.buttonColors(
            containerColor = if (expanded) palette.accent else palette.controlFill,
            contentColor = if (expanded) Color.White else palette.primaryInk,
        ),
    ) {
        Text(
            text = if (count > 0) {
                stringResource(R.string.spacepro_saved_prompts_pill_count, count)
            } else {
                stringResource(R.string.spacepro_saved_prompts_title)
            },
            style = spatialMetaStyle(),
            maxLines = 1,
        )
    }
}
