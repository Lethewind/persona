package persona.spacepro

import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.foundation.dsl.DefaultWindowContainer
import com.pico.spatial.ui.foundation.dsl.Form
import com.pico.spatial.ui.foundation.dsl.SpatialAppScope
import com.pico.spatial.ui.foundation.dsl.WindowContainer
import com.pico.spatial.ui.foundation.dsl.WindowContainerSize
import com.pico.spatial.ui.foundation.dsl.WorldScale
import com.pico.spatial.ui.platform.resize.ContainerResizeType
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.state.SpatialAppController
import persona.spacepro.ui.DetachedAgentWindow
import persona.spacepro.ui.MainCockpitWindow
import persona.spacepro.ui.OverviewGlanceWindow
import persona.spacepro.ui.RemoteScreenWindow
import persona.spacepro.ui.SpatialWindowTheme
import persona.spacepro.ui.VoiceOrbVolumeWindow

const val MAIN_WINDOW_ID = "persona_main_window"
const val AGENT_WINDOW_ID = "persona_agent_window"
const val REMOTE_SCREEN_WINDOW_ID = "persona_remote_screen_window"
const val VOICE_ORB_WINDOW_ID = "persona_voice_orb_window"
const val OVERVIEW_WINDOW_ID = "persona_overview_window"

/**
 * Multi-container Spatial Compose entry point for Persona on PICO Space Pro (PICO OS 6 / BOM 6.3.4).
 * Each container collects only `(spatialAppearance, selectedLanguageTag, spatialTypographyScale)` at its
 * theme root so message/terminal/voice updates never recompose unrelated sibling windows.
 */
fun personaSpatialApp(scope: SpatialAppScope) = with(scope) {
    val controller = SpatialAppController.shared

    DefaultWindowContainer {
        ScopedSpatialTheme(controller) {
            MainCockpitWindow(
                controller = controller,
                modifier = Modifier.windowConstraints(minWidth = 1080.dp, minHeight = 680.dp),
            )
        }
    }

    WindowContainer(
        id = AGENT_WINDOW_ID,
        resizeType = ContainerResizeType.ContentSize,
        defaultSize = WindowContainerSize(width = 960.dp, height = 680.dp),
        form = Form.Planar,
        worldScale = WorldScale.Dynamic,
        enableMaterialBackground = true,
    ) {
        val windowMachineId = bundle?.getString(PicoOsHooks.EXTRA_MACHINE_ID)
        val windowSessionId = bundle?.getString(PicoOsHooks.EXTRA_SESSION_ID)
        val windowHubGen = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_HUB_GEN) }
            ?.getLong(PicoOsHooks.EXTRA_HUB_GEN)
            ?.takeIf { it > 0L }
        val windowFocusEpoch = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_FOCUS_EPOCH) }
            ?.getLong(PicoOsHooks.EXTRA_FOCUS_EPOCH)
            ?.takeIf { it >= 0L }
        val windowLayoutVersion = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_LAYOUT_VERSION) }
            ?.getLong(PicoOsHooks.EXTRA_LAYOUT_VERSION)
            ?.takeIf { it > 0L }
        val windowLaunchToken = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_LAUNCH_TOKEN) }
            ?.getLong(PicoOsHooks.EXTRA_LAUNCH_TOKEN)
            ?.takeIf { it > 0L }
        ScopedSpatialTheme(controller) {
            DetachedAgentWindow(
                controller = controller,
                bundleMachineId = windowMachineId,
                bundleSessionId = windowSessionId,
                bundleHubGen = windowHubGen,
                bundleFocusEpoch = windowFocusEpoch,
                bundleLayoutVersion = windowLayoutVersion,
                bundleLaunchToken = windowLaunchToken,
                modifier = Modifier.windowConstraints(minWidth = 840.dp, minHeight = 560.dp),
            )
        }
    }

    WindowContainer(
        id = REMOTE_SCREEN_WINDOW_ID,
        resizeType = ContainerResizeType.ContentSize,
        defaultSize = WindowContainerSize(width = 1120.dp, height = 700.dp),
        form = Form.Planar,
        worldScale = WorldScale.Dynamic,
        enableMaterialBackground = true,
    ) {
        val boundMachineId = bundle?.getString(PicoOsHooks.EXTRA_MACHINE_ID)?.takeIf(String::isNotBlank)
        val screenHubGen = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_HUB_GEN) }
            ?.getLong(PicoOsHooks.EXTRA_HUB_GEN)
            ?.takeIf { it > 0L }
        val screenFocusEpoch = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_FOCUS_EPOCH) }
            ?.getLong(PicoOsHooks.EXTRA_FOCUS_EPOCH)
            ?.takeIf { it >= 0L }
        val screenLayoutVersion = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_LAYOUT_VERSION) }
            ?.getLong(PicoOsHooks.EXTRA_LAYOUT_VERSION)
            ?.takeIf { it > 0L }
        val screenLaunchToken = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_LAUNCH_TOKEN) }
            ?.getLong(PicoOsHooks.EXTRA_LAUNCH_TOKEN)
            ?.takeIf { it > 0L }
        ScopedSpatialTheme(controller) {
            RemoteScreenWindow(
                controller = controller,
                boundMachineId = boundMachineId,
                bundleHubGen = screenHubGen,
                bundleFocusEpoch = screenFocusEpoch,
                bundleLayoutVersion = screenLayoutVersion,
                bundleLaunchToken = screenLaunchToken,
                modifier = Modifier.windowConstraints(minWidth = 880.dp, minHeight = 540.dp),
            )
        }
    }

    WindowContainer(
        id = VOICE_ORB_WINDOW_ID,
        resizeType = ContainerResizeType.ContentSize,
        defaultSize = WindowContainerSize(width = 620.dp, height = 560.dp, depth = 380.dp),
        form = Form.Volumetric,
        worldScale = WorldScale.Dynamic,
        enableMaterialBackground = false,
    ) {
        ScopedSpatialTheme(controller) {
            VoiceOrbVolumeWindow(
                controller = controller,
                modifier = Modifier.windowConstraints(width = 620.dp, height = 560.dp, depth = 380.dp),
            )
        }
    }

    WindowContainer(
        id = OVERVIEW_WINDOW_ID,
        resizeType = ContainerResizeType.ContentSize,
        defaultSize = WindowContainerSize(width = 440.dp, height = 640.dp),
        form = Form.Planar,
        worldScale = WorldScale.Dynamic,
        enableMaterialBackground = true,
    ) {
        val overviewFocusEpoch = bundle?.takeIf { it.containsKey(PicoOsHooks.EXTRA_FOCUS_EPOCH) }
            ?.getLong(PicoOsHooks.EXTRA_FOCUS_EPOCH)
            ?.takeIf { it >= 0L }
        ScopedSpatialTheme(controller) {
            OverviewGlanceWindow(
                controller = controller,
                bundleFocusEpoch = overviewFocusEpoch,
                modifier = Modifier.windowConstraints(minWidth = 380.dp, minHeight = 520.dp),
            )
        }
    }
}

@Composable
private fun ScopedSpatialTheme(
    controller: SpatialAppController,
    content: @Composable () -> Unit,
) {
    val initial = remember(controller) {
        controller.state.value.let { Triple(it.spatialAppearance, it.selectedLanguageTag, it.spatialTypographyScale) }
    }
    val prefsFlow = remember(controller) {
        controller.state.map { Triple(it.spatialAppearance, it.selectedLanguageTag, it.spatialTypographyScale) }
            .distinctUntilChanged()
    }
    val prefs by prefsFlow.collectAsState(initial = initial)
    SpatialWindowTheme(
        appearance = prefs.first,
        languageTag = prefs.second,
        typographyScale = prefs.third,
        content = content,
    )
}
