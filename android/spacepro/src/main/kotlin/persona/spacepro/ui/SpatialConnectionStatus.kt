package persona.spacepro.ui

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.ColorScheme
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R

internal enum class SpatialConnectionTone {
    Online,
    Connecting,
    Warning,
    Offline,
}

internal enum class SpatialConnectionRecoveryAction {
    None,
    Reconnect,
    OpenNetworkSettings,
    OpenAppSettings,
    RepairConnection,
}

@StringRes
internal fun SpatialConnectionRecoveryAction.labelRes(): Int? = when (this) {
    SpatialConnectionRecoveryAction.None -> null
    SpatialConnectionRecoveryAction.Reconnect -> R.string.spacepro_reconnect
    SpatialConnectionRecoveryAction.OpenNetworkSettings -> R.string.spacepro_connection_action_wifi_settings
    SpatialConnectionRecoveryAction.OpenAppSettings -> R.string.spacepro_connection_action_app_settings
    SpatialConnectionRecoveryAction.RepairConnection -> R.string.spacepro_connection_action_repair
}

internal data class SpatialConnectionPresentation(
    val tone: SpatialConnectionTone,
    @StringRes val badgeRes: Int,
    @StringRes val statusRes: Int,
    @StringRes val guidanceRes: Int? = null,
    val recoveryAction: SpatialConnectionRecoveryAction = SpatialConnectionRecoveryAction.None,
) {
    val showsRecoveryBanner: Boolean
        get() = guidanceRes != null
}

internal fun ConnectionState.spatialPresentation(): SpatialConnectionPresentation = when (this) {
    ConnectionState.Online -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Online,
        badgeRes = R.string.spacepro_hub_live_connected,
        statusRes = R.string.spacepro_hub_live_connected,
    )
    ConnectionState.Connecting -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Connecting,
        badgeRes = R.string.spacepro_connecting_badge,
        statusRes = R.string.spacepro_connecting_badge,
    )
    ConnectionState.Updating -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Connecting,
        badgeRes = R.string.spacepro_connection_updating_badge,
        statusRes = R.string.spacepro_connection_updating_status,
    )
    ConnectionState.WaitingForNetwork -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Offline,
        badgeRes = R.string.spacepro_connection_waiting_network_badge,
        statusRes = R.string.spacepro_connection_waiting_network_status,
        guidanceRes = R.string.spacepro_connection_waiting_network_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.OpenNetworkSettings,
    )
    ConnectionState.NeedsLocalNetworkPermission -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Warning,
        badgeRes = R.string.spacepro_connection_local_network_badge,
        statusRes = R.string.spacepro_connection_local_network_status,
        guidanceRes = R.string.spacepro_connection_local_network_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.OpenAppSettings,
    )
    ConnectionState.AppTooOld -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Warning,
        badgeRes = R.string.spacepro_connection_app_too_old,
        statusRes = R.string.spacepro_connection_app_too_old,
        guidanceRes = R.string.spacepro_connection_app_too_old_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.Reconnect,
    )
    ConnectionState.HubTooOld -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Warning,
        badgeRes = R.string.spacepro_connection_hub_too_old,
        statusRes = R.string.spacepro_connection_hub_too_old,
        guidanceRes = R.string.spacepro_connection_hub_too_old_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.Reconnect,
    )
    ConnectionState.CertificateMismatch -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Warning,
        badgeRes = R.string.spacepro_connection_cert_mismatch_badge,
        statusRes = R.string.spacepro_connection_cert_mismatch_status,
        guidanceRes = R.string.spacepro_connection_cert_mismatch_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.RepairConnection,
    )
    ConnectionState.Revoked -> SpatialConnectionPresentation(
        tone = SpatialConnectionTone.Warning,
        badgeRes = R.string.spacepro_connection_revoked_badge,
        statusRes = R.string.spacepro_connection_revoked_status,
        guidanceRes = R.string.spacepro_connection_revoked_guidance,
        recoveryAction = SpatialConnectionRecoveryAction.RepairConnection,
    )
}

internal fun SpatialConnectionTone.dotColor(
    palette: SpatialPalette,
    colorScheme: ColorScheme = palette.picoColorScheme,
): Color = when (this) {
    SpatialConnectionTone.Online -> palette.unreadDot
    SpatialConnectionTone.Connecting -> palette.accent
    SpatialConnectionTone.Warning -> palette.workingDot
    SpatialConnectionTone.Offline -> colorScheme.labelTertiary
}

internal fun SpatialConnectionTone.labelColor(
    palette: SpatialPalette,
    colorScheme: ColorScheme = palette.picoColorScheme,
): Color = when (this) {
    SpatialConnectionTone.Online -> palette.positiveText
    SpatialConnectionTone.Connecting -> colorScheme.labelSecondary
    SpatialConnectionTone.Warning -> palette.cautionText
    SpatialConnectionTone.Offline -> colorScheme.labelSecondary
}

internal fun SpatialConnectionTone.bannerSurfaceColor(palette: SpatialPalette): Color = when (this) {
    SpatialConnectionTone.Warning -> palette.cautionContainer
    SpatialConnectionTone.Online,
    SpatialConnectionTone.Connecting,
    SpatialConnectionTone.Offline,
    -> palette.readingInset
}

internal fun SpatialConnectionTone.bannerTitleColor(
    palette: SpatialPalette,
    colorScheme: ColorScheme = palette.picoColorScheme,
): Color = when (this) {
    SpatialConnectionTone.Warning -> palette.cautionText
    SpatialConnectionTone.Online,
    SpatialConnectionTone.Connecting,
    SpatialConnectionTone.Offline,
    -> colorScheme.labelPrimary
}

internal fun SpatialConnectionTone.bannerGuidanceColor(
    palette: SpatialPalette,
    colorScheme: ColorScheme = palette.picoColorScheme,
): Color = when (this) {
    SpatialConnectionTone.Warning -> colorScheme.labelPrimary
    SpatialConnectionTone.Online,
    SpatialConnectionTone.Connecting,
    SpatialConnectionTone.Offline,
    -> colorScheme.labelSecondary
}

/**
 * Pure read-only status banner surfaced across cockpit, Agents, and Settings whenever a live
 * connection requires user attention (network offline, permission, compatibility, or re-pairing).
 * Interactive recovery controls stay strictly in [SpatialConnectionRecoverySection] inside Settings.
 */
@Composable
internal fun SpatialConnectionWarningBanner(
    presentation: SpatialConnectionPresentation,
    modifier: Modifier = Modifier,
) {
    val guidanceRes = presentation.guidanceRes ?: return
    val palette = LocalSpatialPalette.current
    val colorScheme = PicoTheme.colorScheme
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
    }
}
