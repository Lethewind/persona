package persona.spacepro.ui

import android.content.Context
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text

/**
 * Pure JVM-testable description of an Android system-settings recovery intent in fallback order.
 */
internal data class SpatialRecoveryIntentSpec(
    val action: String,
    val dataScheme: String? = null,
    val dataSsp: String? = null,
    val flags: Int = Intent.FLAG_ACTIVITY_NEW_TASK,
)

internal fun buildSpatialRecoveryIntentSpecs(
    action: SpatialConnectionRecoveryAction,
    packageName: String,
): List<SpatialRecoveryIntentSpec> = when (action) {
    SpatialConnectionRecoveryAction.OpenNetworkSettings -> listOf(
        SpatialRecoveryIntentSpec(action = Settings.ACTION_WIFI_SETTINGS),
        SpatialRecoveryIntentSpec(action = Settings.ACTION_SETTINGS),
    )
    SpatialConnectionRecoveryAction.OpenAppSettings -> listOf(
        SpatialRecoveryIntentSpec(
            action = Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
            dataScheme = "package",
            dataSsp = packageName,
        ),
        SpatialRecoveryIntentSpec(action = Settings.ACTION_SETTINGS),
    )
    else -> emptyList()
}

internal fun launchSpatialSystemSettingsIntent(
    context: Context,
    action: SpatialConnectionRecoveryAction,
): Boolean {
    val specs = buildSpatialRecoveryIntentSpecs(action, context.packageName)
    return specs.any { spec ->
        val intent = if (spec.dataScheme != null && spec.dataSsp != null) {
            Intent(spec.action, Uri.fromParts(spec.dataScheme, spec.dataSsp, null))
        } else {
            Intent(spec.action)
        }.addFlags(spec.flags)
        runCatching {
            context.startActivity(intent)
            true
        }.getOrDefault(false)
    }
}

internal fun handleSpatialConnectionRecoveryAction(
    context: Context,
    action: SpatialConnectionRecoveryAction,
    onReconnect: () -> Unit,
    onOpenPairing: () -> Unit,
) {
    handleSpatialConnectionRecoveryAction(
        action = action,
        onReconnect = onReconnect,
        onOpenPairing = onOpenPairing,
        launchSettings = { requested -> launchSpatialSystemSettingsIntent(context, requested) },
    )
}

internal fun handleSpatialConnectionRecoveryAction(
    action: SpatialConnectionRecoveryAction,
    onReconnect: () -> Unit,
    onOpenPairing: () -> Unit,
    launchSettings: (SpatialConnectionRecoveryAction) -> Boolean,
) {
    when (action) {
        SpatialConnectionRecoveryAction.None -> Unit
        SpatialConnectionRecoveryAction.Reconnect -> onReconnect()
        SpatialConnectionRecoveryAction.OpenNetworkSettings,
        SpatialConnectionRecoveryAction.OpenAppSettings,
        -> if (!launchSettings(action)) onReconnect()
        SpatialConnectionRecoveryAction.RepairConnection -> onOpenPairing()
    }
}

/**
 * Secondary Connection Settings recovery card (same required pairing/connection settings family as
 * [SshTunnelSection]), pairing the status guidance with its context-specific one-tap recovery action
 * (`Wi-Fi settings`, `App settings`, or `Re-pair server`) inside `SettingsPane`.
 */
@Composable
internal fun SpatialConnectionRecoverySection(
    presentation: SpatialConnectionPresentation,
    onRecoveryAction: ((SpatialConnectionRecoveryAction) -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val guidanceRes = presentation.guidanceRes ?: return
    val palette = LocalSpatialPalette.current
    val colorScheme = PicoTheme.colorScheme
    val actionLabelRes = presentation.recoveryAction.labelRes()
    Row(
        modifier = modifier
            .fillMaxWidth()
            .readingSurface(
                fill = presentation.tone.bannerSurfaceColor(palette),
                radius = SpatialTokens.ControlRadius,
            )
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        StatusDot(
            color = presentation.tone.dotColor(palette, colorScheme),
            size = 9.dp,
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = stringResource(presentation.statusRes),
                style = spatialSubtitleStyle(),
                color = presentation.tone.bannerTitleColor(palette, colorScheme),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = stringResource(guidanceRes),
                style = spatialBodyStyle(),
                color = presentation.tone.bannerGuidanceColor(palette, colorScheme),
            )
        }
        if (actionLabelRes != null && onRecoveryAction != null) {
            Button(
                onClick = { onRecoveryAction(presentation.recoveryAction) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
            ) {
                Text(
                    text = stringResource(actionLabelRes),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}
