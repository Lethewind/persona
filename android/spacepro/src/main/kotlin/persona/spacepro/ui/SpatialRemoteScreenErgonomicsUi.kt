package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.remote.ScreenKeysyms
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.state.RemoteScreenTarget
import kotlin.math.abs

/** Honest input safety classification for Remote Screen matching [ScreenPhase.takesKeys] and WebView control. */
enum class RemoteScreenInputState {
    /** Explicitly locked to view-only inspection. */
    ViewOnly,
    /** Non-demo interactive session confirmed live by the screen page. */
    LiveActive,
    /** Non-demo interactive session in [ScreenPhase.Unknown] where keys may reach older/loading hubs. */
    Unconfirmed,
    /** Demo preview or non-interactive phase (`Checking`, `Connecting`, `SignIn`, `Blocked`, `Closed`). */
    Paused,
}

/** Pure ergonomic zoom preset catalog for PICO OS 6 1.75 m spatial Remote Screen viewing. */
object SpatialRemoteScreenErgonomics {
    val ZOOM_PRESETS: List<Float> = listOf(1.0f, 1.25f, 1.5f, 2.0f)

    fun isNearPreset(current: Float, preset: Float): Boolean = abs(current - preset) < 0.01f

    fun labelForZoom(preset: Float): String = "${(preset * 100f).toInt()}%"

    fun inputState(target: RemoteScreenTarget): RemoteScreenInputState = when {
        target.viewOnly -> RemoteScreenInputState.ViewOnly
        target.demoMode -> RemoteScreenInputState.Paused
        target.phase == ScreenPhase.Live -> RemoteScreenInputState.LiveActive
        target.phase == ScreenPhase.Unknown -> RemoteScreenInputState.Unconfirmed
        else -> RemoteScreenInputState.Paused
    }

    /** True only when live interactive keyboard/pointer input is confirmed live on a non-Demo remote host. */
    fun isLiveInputActive(target: RemoteScreenTarget): Boolean =
        inputState(target) == RemoteScreenInputState.LiveActive
}

/**
 * Standalone relaxed ergonomics bar for `RemoteScreenWindow`:
 * surfaces view-only vs interactive safety state, OS shortcut modifier badge, 1-pinch zoom presets,
 * and a collapsible spatial keyboard shortcut cheat-sheet without adding raw controls to the governed window host.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun RemoteScreenErgonomicsStrip(
    target: RemoteScreenTarget,
    zoom: Float,
    onSelectZoom: (Float) -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    var showShortcuts by rememberSaveable(target.machineId) { mutableStateOf(false) }
    val usesCtrl = ScreenKeysyms.shortcutModifier(target.os) == ScreenKeysyms.CONTROL_L
    val modifierBadge = if (usesCtrl) "Ctrl" else "⌘"
    val inputState = SpatialRemoteScreenErgonomics.inputState(target)
    val safetyTone = when (inputState) {
        RemoteScreenInputState.ViewOnly -> palette.cautionText
        RemoteScreenInputState.LiveActive -> palette.unreadDot
        RemoteScreenInputState.Unconfirmed -> palette.workingDot
        RemoteScreenInputState.Paused -> PicoTheme.colorScheme.labelSecondary
    }
    val safetyContainer = if (inputState == RemoteScreenInputState.ViewOnly) palette.cautionContainer else palette.controlFill
    val safetyLabelRes = when (inputState) {
        RemoteScreenInputState.ViewOnly -> R.string.spacepro_remote_ergo_safe_view_only
        RemoteScreenInputState.LiveActive -> R.string.spacepro_remote_ergo_live_control
        RemoteScreenInputState.Unconfirmed -> R.string.spacepro_remote_ergo_input_unconfirmed
        RemoteScreenInputState.Paused -> R.string.spacepro_remote_ergo_input_paused
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
            itemVerticalAlignment = Alignment.CenterVertically,
        ) {
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(safetyContainer)
                    .padding(horizontal = 10.dp, vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                StatusDot(color = safetyTone, size = 7.dp)
                Text(
                    text = stringResource(safetyLabelRes),
                    style = spatialMetaStyle(),
                    color = if (target.viewOnly) palette.cautionText else PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                )
            }

            Row(
                modifier = Modifier.selectableGroup(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                SpatialRemoteScreenErgonomics.ZOOM_PRESETS.forEach { preset ->
                    val selected = SpatialRemoteScreenErgonomics.isNearPreset(zoom, preset)
                    val fill = if (selected) palette.accentFill else palette.controlFill
                    val ink = if (selected) palette.onAccent else palette.primaryInk
                    Box(
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(fill)
                            .spatialCompactHitTarget()
                            .spatialAdaptiveHover(SpatialTokens.PillRadius)
                            .selectable(
                                selected = selected,
                                role = Role.RadioButton,
                                onClick = { onSelectZoom(RemoteScreenZoom.clamp(preset)) },
                            )
                            .padding(horizontal = 10.dp, vertical = 4.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = SpatialRemoteScreenErgonomics.labelForZoom(preset),
                            style = spatialMetaStyle(),
                            color = ink,
                            maxLines = 1,
                        )
                    }
                }
            }

            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(if (showShortcuts) palette.accentFill else palette.controlFill)
                    .spatialCompactHitTarget()
                    .spatialAdaptiveHover(SpatialTokens.PillRadius)
                    .toggleable(
                        value = showShortcuts,
                        role = Role.Checkbox,
                        onValueChange = { showShortcuts = it },
                    )
                    .padding(horizontal = 10.dp, vertical = 4.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_remote_ergo_shortcuts_toggle, modifierBadge),
                    style = spatialMetaStyle(),
                    color = if (showShortcuts) palette.onAccent else palette.primaryInk,
                    maxLines = 1,
                )
            }
        }

        if (showShortcuts) {
            Text(
                text = stringResource(R.string.spacepro_remote_ergo_shortcuts_hint, modifierBadge),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}
