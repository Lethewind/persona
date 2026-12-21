package persona.spacepro.ui

import androidx.compose.animation.Crossfade
import androidx.compose.animation.core.tween
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.ConnectionState
import persona.core.hub.HubWebViewAuth
import persona.spacepro.BuildConfig
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.PairingStatus
import persona.spacepro.state.SettingsSection
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.tunnel.SshTunnelForm

@Composable
fun SettingsPane(
    state: SpatialUiState,
    onSelectSection: (SettingsSection) -> Unit,
    onUpdateLink: (String) -> Unit,
    onUpdateToken: (String) -> Unit,
    onConnectHub: () -> Unit,
    onConnectDetectedLocalHub: () -> Unit,
    onRetryLocalProbe: () -> Unit,
    onStartPasswordLogin: (String) -> Unit,
    onDisconnectHub: () -> Unit,
    onConfirmPendingPairLink: () -> Unit,
    onDismissPendingPairLink: () -> Unit,
    onScanQr: () -> Unit,
    onReconnect: () -> Unit,
    onExitDemo: () -> Unit,
    onSelectLanguage: (String) -> Unit,
    onSelectAppearance: (SpatialAppearance) -> Unit = {},
    onSelectTypographyScale: (SpatialTypographyScale) -> Unit = {},
    onLaunchSystemQr: () -> Unit,
    onOpenVoiceOrb: () -> Unit,
    sshTunnel: SshTunnelForm = SshTunnelForm(),
    sshActions: SshTunnelActions? = null,
    deskPresetsActions: DeskPresetsActions? = null,
    serverSettingsActions: ServerSettingsActions? = null,
    prepareWebViewSession: suspend (hubUrl: String, fallbackToken: String, forceRefresh: Boolean) -> HubWebViewAuth.WebViewAuthSession? =
        { _, token, _ -> HubWebViewAuth.WebViewAuthSession(token = token, tokenId = null, isDedicatedWebToken = false) },
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(start = 24.dp, end = 24.dp, bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier
                .adaptiveGlassSurface(fill = palette.controlFill, rim = palette.rimLight, radius = SpatialTokens.PillRadius)
                .padding(3.dp),
        ) {
            SpatialSegment(
                label = stringResource(R.string.spacepro_settings_connection),
                selected = state.settingsSection == SettingsSection.Connection,
                onClick = { onSelectSection(SettingsSection.Connection) },
            )
            SpatialSegment(
                label = stringResource(R.string.spacepro_settings_hub_full),
                selected = state.settingsSection == SettingsSection.SpatialHooks,
                onClick = { onSelectSection(SettingsSection.SpatialHooks) },
            )
            SpatialSegment(
                label = stringResource(R.string.spacepro_settings_language),
                selected = state.settingsSection == SettingsSection.Language,
                onClick = { onSelectSection(SettingsSection.Language) },
            )
            SpatialSegment(
                label = stringResource(R.string.spacepro_settings_about),
                selected = state.settingsSection == SettingsSection.About,
                onClick = { onSelectSection(SettingsSection.About) },
            )
        }

        Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
            Crossfade(
                targetState = state.settingsSection,
                animationSpec = tween(durationMillis = 180),
                label = "settings_section_crossfade",
            ) { section ->
                when (section) {
                    SettingsSection.Connection -> ConnectionSettingsCard(
                        state = state,
                        onUpdateLink = onUpdateLink,
                        onUpdateToken = onUpdateToken,
                        onConnectHub = onConnectHub,
                        onConnectDetectedLocalHub = onConnectDetectedLocalHub,
                        onRetryLocalProbe = onRetryLocalProbe,
                        onStartPasswordLogin = onStartPasswordLogin,
                        onDisconnectHub = onDisconnectHub,
                        onConfirmPendingPairLink = onConfirmPendingPairLink,
                        onDismissPendingPairLink = onDismissPendingPairLink,
                        onScanQr = onScanQr,
                        onReconnect = onReconnect,
                        onExitDemo = onExitDemo,
                        sshTunnel = sshTunnel,
                        sshActions = sshActions,
                        deskPresetsActions = deskPresetsActions,
                        serverSettingsActions = serverSettingsActions,
                    )
                    SettingsSection.SpatialHooks -> HubParityWebPane(
                        destination = HubWebDestination.Settings,
                        state = state,
                        onOpenConnectionSettings = { onSelectSection(SettingsSection.Connection) },
                        prepareWebViewSession = prepareWebViewSession,
                    )
                    SettingsSection.Language -> LanguageAndAppearanceSettingsCard(
                        selectedTag = state.selectedLanguageTag,
                        selectedAppearance = state.spatialAppearance,
                        selectedTypographyScale = state.spatialTypographyScale,
                        onSelectLanguage = onSelectLanguage,
                        onSelectAppearance = onSelectAppearance,
                        onSelectTypographyScale = onSelectTypographyScale,
                    )
                    SettingsSection.About -> AboutAndSpatialCard(
                        onLaunchSystemQr = onLaunchSystemQr,
                        onOpenVoiceOrb = onOpenVoiceOrb,
                    )
                }
            }
        }
    }
}

@Composable
private fun ConnectionSettingsCard(
    state: SpatialUiState,
    onUpdateLink: (String) -> Unit,
    onUpdateToken: (String) -> Unit,
    onConnectHub: () -> Unit,
    onConnectDetectedLocalHub: () -> Unit,
    onRetryLocalProbe: () -> Unit,
    onStartPasswordLogin: (String) -> Unit,
    onDisconnectHub: () -> Unit,
    onConfirmPendingPairLink: () -> Unit,
    onDismissPendingPairLink: () -> Unit,
    onScanQr: () -> Unit,
    onReconnect: () -> Unit,
    onExitDemo: () -> Unit,
    sshTunnel: SshTunnelForm,
    sshActions: SshTunnelActions?,
    deskPresetsActions: DeskPresetsActions? = null,
    serverSettingsActions: ServerSettingsActions? = null,
) {
    val context = LocalContext.current
    val palette = LocalSpatialPalette.current
    val live = state.workspaceMode as? WorkspaceMode.Live
    val livePresentation = live?.connectionState?.spatialPresentation()
    var changeConnection by rememberSaveable(live?.hubId) { mutableStateOf(false) }
    val showPairing = live == null || changeConnection || state.pendingPairLinkConfirmation != null
    LazyColumn(
        modifier = Modifier
            .fillMaxSize()
            .readingSurface(fill = palette.cardSurface)
            .padding(24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        state.pendingPairLinkConfirmation?.let { newHub ->
            item(key = "replace-hub") {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = palette.cautionContainer, radius = SpatialTokens.ControlRadius)
                        .padding(16.dp),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_settings_replace_hub_title),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    HubScreenPage.originKey(newHub)?.let { origin ->
                        Text(
                            text = origin,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                        )
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                    ) {
                        Button(
                            onClick = onDismissPendingPairLink,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(text = stringResource(R.string.spacepro_settings_replace_hub_cancel), style = spatialBodyStyle(), maxLines = 1)
                        }
                        Spacer(modifier = Modifier.weight(1f))
                        Button(
                            onClick = onConfirmPendingPairLink,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.dangerContainer,
                                contentColor = palette.dangerAccent,
                            ),
                        ) {
                            Text(text = stringResource(R.string.spacepro_settings_replace_hub_confirm), style = spatialBodyStyle(), maxLines = 1)
                        }
                    }
                }
            }
        }

        item(key = "status-row") {
            val statusText = when (val mode = state.workspaceMode) {
                WorkspaceMode.Unpaired -> if (state.localHubProbe.detected) {
                    stringResource(R.string.spacepro_local_hub_detected_title)
                } else {
                    stringResource(R.string.spacepro_settings_not_connected)
                }
                WorkspaceMode.Demo -> stringResource(R.string.spacepro_demo_banner)
                is WorkspaceMode.Live -> stringResource(mode.connectionState.spatialPresentation().statusRes)
            }
            val dotColor = when {
                livePresentation != null -> livePresentation.tone.dotColor(palette, PicoTheme.colorScheme)
                state.workspaceMode == WorkspaceMode.Unpaired && state.localHubProbe.detected -> palette.unreadDot
                state.workspaceMode == WorkspaceMode.Demo -> palette.accent
                else -> PicoTheme.colorScheme.labelTertiary
            }
            val statusColor = if (livePresentation?.tone == SpatialConnectionTone.Warning) {
                palette.cautionText
            } else {
                PicoTheme.colorScheme.labelPrimary
            }
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                StatusDot(
                    color = dotColor,
                    size = 9.dp,
                )
                Text(
                    text = statusText,
                    style = spatialBodyStyle(),
                    color = statusColor,
                )
            }
        }

        if (livePresentation != null && livePresentation.showsRecoveryBanner) {
            item(key = "connection-recovery-banner") {
                val showBannerAction = livePresentation.recoveryAction != SpatialConnectionRecoveryAction.Reconnect
                SpatialConnectionRecoverySection(
                    presentation = livePresentation,
                    onRecoveryAction = if (showBannerAction) {
                        { action ->
                            handleSpatialConnectionRecoveryAction(
                                context = context,
                                action = action,
                                onReconnect = onReconnect,
                                onOpenPairing = { changeConnection = true },
                            )
                        }
                    } else {
                        null
                    },
                )
            }
        }

        item(key = "quick-actions") {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (live != null) {
                    if (live.connectionState != ConnectionState.Online) {
                        Button(onClick = onReconnect, modifier = Modifier.spatialHitTarget()) {
                            Text(stringResource(R.string.spacepro_reconnect), maxLines = 1)
                        }
                    }
                    Button(onClick = { changeConnection = !changeConnection }, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(if (changeConnection) R.string.spacepro_cancel else R.string.spacepro_change_connection), maxLines = 1)
                    }
                } else if (state.localHubProbe.detected) {
                    Button(onClick = onConnectDetectedLocalHub, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(R.string.spacepro_connect_mac_hub), maxLines = 1)
                    }
                } else {
                    Button(onClick = onRetryLocalProbe, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(R.string.spacepro_retry_discovery), maxLines = 1)
                    }
                }
                if (showPairing) {
                    Button(onClick = onScanQr, modifier = Modifier.spatialHitTarget(),
                        leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_qr) }) {
                        Text(stringResource(R.string.spacepro_scan_qr_button), maxLines = 1)
                    }
                }
                if (state.workspaceMode == WorkspaceMode.Demo) {
                    Button(onClick = onExitDemo, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(R.string.spacepro_exit_demo), maxLines = 1)
                    }
                }
                if (live != null && changeConnection) {
                    Spacer(modifier = Modifier.weight(1f))
                    Button(onClick = onDisconnectHub, modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent)) {
                        Text(stringResource(R.string.spacepro_settings_disconnect), maxLines = 1)
                    }
                }
            }
        }

        if (showPairing) item(key = "manual-form") {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Spacer(modifier = Modifier.height(4.dp))
                Text(
                    text = stringResource(R.string.spacepro_settings_pair_link_label),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                TextField(
                    value = state.pairingLinkInput,
                    onValueChange = onUpdateLink,
                    modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin),
                    placeholder = { Text(text = stringResource(R.string.spacepro_settings_pair_link_placeholder), style = spatialMetaStyle()) },
                    visualTransformation = if (state.pairingLinkInput.contains("token=", ignoreCase = true)) PasswordVisualTransformation() else androidx.compose.ui.text.input.VisualTransformation.None,
                    singleLine = true,
                )
                Text(
                    text = stringResource(R.string.spacepro_settings_pair_token_label),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                TextField(
                    value = state.pairingTokenInput,
                    onValueChange = onUpdateToken,
                    modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin),
                    visualTransformation = PasswordVisualTransformation(),
                    singleLine = true,
                )

                when (val status = state.pairingStatus) {
                    PairingStatus.Idle -> Unit
                    is PairingStatus.Connecting -> Text(
                        text = stringResource(R.string.spacepro_connecting_badge),
                        style = spatialMetaStyle(),
                        color = palette.accent,
                    )
                    is PairingStatus.Failed -> Text(
                        text = localizedPairingError(status.message),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                    )
                }

                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                    // Single primary filled CTA for Connection settings (CE-010/CE-014)
                    Button(
                        onClick = onConnectHub,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = PicoTheme.colorScheme.fillPrimary,
                            contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                        ),
                    ) {
                        Text(text = stringResource(R.string.spacepro_settings_pair_connect), style = spatialBodyStyle(), maxLines = 1)
                    }
                    val httpsTarget = state.pairingLinkInput.trim().takeIf {
                        SpaceProPasswordLogin.normalizeHttpsHubAddress(it) != null
                    }
                    if (httpsTarget != null) {
                        Button(
                            onClick = { onStartPasswordLogin(httpsTarget) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialHitTarget(),
                        ) {
                            Text(text = stringResource(R.string.spacepro_password_login_button), style = spatialBodyStyle(), maxLines = 1)
                        }
                    }
                }
            }
        }

        if (deskPresetsActions != null && state.workspaceMode != WorkspaceMode.Unpaired) item(key = "desk-presets") {
            SpatialDeskPresetsSection(state = state, actions = deskPresetsActions)
        }

        // Under the pairing form: a headset with no other way to the hub sets the tunnel up before it pairs.
        if (sshActions != null && state.workspaceMode != WorkspaceMode.Demo) item(key = "ssh-tunnel") {
            SshTunnelSection(form = sshTunnel, actions = sshActions)
        }

        val serverSettingsVisible = state.workspaceMode != WorkspaceMode.Unpaired &&
            (state.workspaceMode as? WorkspaceMode.Live)?.connectionState != ConnectionState.Revoked
        if (serverSettingsActions != null && serverSettingsVisible) {
            item(key = "server-settings") {
                SpatialServerSettingsSection(state = state, actions = serverSettingsActions)
            }
        }
    }
}

@Composable
private fun LanguageAndAppearanceSettingsCard(
    selectedTag: String,
    selectedAppearance: SpatialAppearance,
    selectedTypographyScale: SpatialTypographyScale,
    onSelectLanguage: (String) -> Unit,
    onSelectAppearance: (SpatialAppearance) -> Unit,
    onSelectTypographyScale: (SpatialTypographyScale) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val options = listOf(
        SpatialLocale.SYSTEM to stringResource(R.string.spacepro_settings_lang_system),
        SpatialLocale.ZH_HANS to stringResource(R.string.spacepro_lang_zh_hans),
        SpatialLocale.EN to stringResource(R.string.spacepro_lang_en),
        SpatialLocale.JA to stringResource(R.string.spacepro_lang_ja),
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .verticalScroll(rememberScrollState())
            .readingSurface(fill = palette.cardSurface)
            .padding(24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapRelaxed),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
            Text(
                text = stringResource(R.string.spacepro_settings_language),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                options.forEach { (tag, label) ->
                    val isSelected = selectedTag == tag
                    Button(
                        onClick = { onSelectLanguage(tag) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (isSelected) palette.accent else palette.controlFill,
                            contentColor = if (isSelected) PicoTheme.colorScheme.labelPrimaryLight else palette.primaryInk,
                        ),
                    ) {
                        Text(text = label, style = spatialBodyStyle(), maxLines = 1)
                    }
                }
            }
        }
        Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
            Text(
                text = stringResource(R.string.spacepro_appearance_title),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                SpatialAppearance.entries.forEach { appearance ->
                    val isSelected = selectedAppearance == appearance
                    val labelRes = when (appearance) {
                        SpatialAppearance.System -> R.string.spacepro_appearance_system
                        SpatialAppearance.Light -> R.string.spacepro_appearance_light
                        SpatialAppearance.Dark -> R.string.spacepro_appearance_dark
                    }
                    Button(
                        onClick = { onSelectAppearance(appearance) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (isSelected) palette.accent else palette.controlFill,
                            contentColor = if (isSelected) PicoTheme.colorScheme.labelPrimaryLight else palette.primaryInk,
                        ),
                    ) {
                        Text(text = stringResource(labelRes), style = spatialBodyStyle(), maxLines = 1)
                    }
                }
            }
        }
        SpatialTypographyScaleSection(
            selectedScale = selectedTypographyScale,
            onSelectScale = onSelectTypographyScale,
        )
    }
}

@Composable
private fun AboutAndSpatialCard(
    onLaunchSystemQr: () -> Unit,
    onOpenVoiceOrb: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    LazyColumn(
        modifier = Modifier
            .fillMaxSize()
            .readingSurface(fill = palette.cardSurface)
            .padding(24.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        item(key = "about-header") {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_app_name),
                    style = spatialTitleStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = stringResource(R.string.spacepro_settings_about_version, BuildConfig.VERSION_NAME),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                Text(
                    text = stringResource(R.string.spacepro_settings_about_desc),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
        }
        item(key = "spatial-actions") {
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                Button(
                    onClick = onOpenVoiceOrb,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accent,
                        contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                    ),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_voice, tint = PicoTheme.colorScheme.labelPrimaryLight) },
                ) {
                    Text(text = stringResource(R.string.spacepro_settings_hooks_voice_orb), style = spatialBodyStyle(), maxLines = 1)
                }
                Button(
                    onClick = onLaunchSystemQr,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_qr) },
                ) {
                    Text(text = stringResource(R.string.spacepro_settings_hooks_launch_qr), style = spatialBodyStyle(), maxLines = 1)
                }
            }
        }
        item(key = "hooks-title") {
            Text(
                text = stringResource(R.string.spacepro_settings_hooks_contract_title),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
        }
        item(key = "app-functions-status") { AppFunctionsStatusLine() }
        items(PicoOsHooks.declaredFunctions, key = { it.id }) { spec ->
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = spec.id,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = spec.action,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                )
                Text(
                    text = appFunctionIdentifier(spec),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                )
            }
        }
    }
}
