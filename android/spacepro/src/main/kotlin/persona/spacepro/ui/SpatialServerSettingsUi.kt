package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import kotlinx.coroutines.delay
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Switch
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.PairedDevice
import persona.core.contracts.api.QuietHours
import persona.spacepro.R
import persona.spacepro.state.QuietHoursDraft
import persona.spacepro.state.QuietHoursValidation
import persona.spacepro.state.SpatialServerSettingsModel
import persona.spacepro.state.SpatialServerSettingsState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.UpdateCancelTarget
import persona.spacepro.state.UpdateCandidateFingerprint
import persona.spacepro.state.WorkspaceMode

/** Callbacks for Wave 19 native Server Settings sections (all generation-fenced). */
class ServerSettingsActions(
    val onRefreshUpdates: (expectedHubGen: Long) -> Unit,
    val onCheckUpdates: (expectedHubGen: Long) -> Unit,
    val onStopUpdateCheck: (expectedHubGen: Long) -> Unit = {},
    val onStartUpdate: (now: Boolean, expectedHubGen: Long, expectedCandidate: UpdateCandidateFingerprint?) -> Unit,
    val onConfirmClientCompatUpdate: (expectedHubGen: Long, expectedConfirmToken: String, expectedCandidate: UpdateCandidateFingerprint?) -> Unit,
    val onDismissClientCompatUpdate: (expectedHubGen: Long, expectedConfirmToken: String?, expectedCandidate: UpdateCandidateFingerprint?) -> Unit,
    val onSetAutoUpdate: (enabled: Boolean, expectedHubGen: Long, expectedSource: String?) -> Unit,
    val onCancelUpdate: (expectedHubGen: Long, expectedTarget: UpdateCancelTarget?) -> Unit,
    val onRefreshDevices: (expectedHubGen: Long) -> Unit,
    val onRequestRevokeDevice: (deviceId: String, expectedHubGen: Long) -> Unit,
    val onConfirmRevokeDevice: (deviceId: String, expectedHubGen: Long) -> Unit,
    val onDismissRevokeDevice: (expectedHubGen: Long) -> Unit,
    val onRefreshNotifications: (expectedHubGen: Long) -> Unit,
    val onSetLowDistraction: (enabled: Boolean, expectedHubGen: Long) -> Unit,
    val onSaveQuietHours: (enabled: Boolean, start: String, end: String, expectedHubGen: Long) -> QuietHoursValidation,
    val onUpdateQuietHoursDraft: (draft: QuietHoursDraft?, expectedHubGen: Long) -> Unit = { _, _ -> },
    val onUpdateNotificationPrefs: (input: Boolean?, done: DoneNotification?, expectedHubGen: Long) -> Unit,
    val assistantThreads: AssistantThreadsActions? = null,
    val assistantRoutines: AssistantRoutinesActions? = null,
    val assistantModels: AssistantModelsActions? = null,
)

/**
 * Collapsible Wave 19 Settings cards hosted inside `SettingsPane`'s `ConnectionSettingsCard`
 * (mirroring `SshTunnelSection`): Persona Server Updates, Paired Devices, and Notifications & Quiet Hours.
 */
@Composable
fun SpatialServerSettingsSection(
    state: SpatialUiState,
    actions: ServerSettingsActions,
    modifier: Modifier = Modifier,
) {
    if (state.workspaceMode == WorkspaceMode.Unpaired ||
        (state.workspaceMode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked
    ) return
    val serverSettings = state.serverSettings
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(bottom = 84.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        actions.assistantThreads?.let { threadsActions ->
            SpatialAssistantThreadsSection(state = state, actions = threadsActions)
        }
        actions.assistantRoutines?.let { routinesActions ->
            SpatialAssistantRoutinesSection(state = state, actions = routinesActions)
        }
        actions.assistantModels?.let { modelsActions ->
            SpatialAssistantModelsSection(state = state, actions = modelsActions)
        }
        ServerUpdatesCard(serverSettings = serverSettings, actions = actions)
        PairedDevicesCard(serverSettings = serverSettings, actions = actions)
        NotificationsAndQuietHoursCard(serverSettings = serverSettings, actions = actions)
    }
}

@Composable
internal fun CollapsibleSettingsBlock(
    title: String,
    summary: String,
    expanded: Boolean,
    onToggle: () -> Unit,
    content: @Composable () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset, radius = SpatialTokens.ControlRadius),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .defaultMinSize(minHeight = SpatialTokens.HitMin)
                .spatialAdaptiveHover(SpatialTokens.ControlRadius)
                .clickable(role = Role.Button, onClick = onToggle)
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = title,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Spacer(modifier = Modifier.weight(1f))
            if (summary.isNotBlank()) {
                Text(
                    text = summary,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Box(modifier = Modifier.rotate(if (expanded) 90f else 0f)) {
                SpatialLeadingIcon(R.drawable.ic_spacepro_arrow_right, tint = PicoTheme.colorScheme.labelSecondary)
            }
        }
        if (expanded) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(start = 16.dp, end = 16.dp, bottom = 16.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                content()
            }
        }
    }
}

// ---- 1. Persona Server Updates ----

private const val SERVER_UPDATE_POLL_INTERVAL_MS = 5_000L

@Composable
private fun localizedUpdateResult(raw: String): String = when (raw.trim().lowercase()) {
    "updated", "ok", "succeeded", "success" -> stringResource(R.string.spacepro_server_updates_result_updated)
    "rolled_back", "rolledback" -> stringResource(R.string.spacepro_server_updates_result_rolled_back)
    "held" -> stringResource(R.string.spacepro_server_updates_result_held)
    "cancelled", "canceled" -> stringResource(R.string.spacepro_server_updates_result_cancelled)
    "failed", "error" -> stringResource(R.string.spacepro_server_updates_result_failed)
    else -> stringResource(R.string.spacepro_server_updates_result_unknown)
}

private fun HubUpdateStatus.hasFailedStatus(): Boolean =
    !error.isNullOrBlank() ||
        state.equals("failed", ignoreCase = true) ||
        state.equals("error", ignoreCase = true)

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ServerUpdatesCard(
    serverSettings: SpatialServerSettingsState,
    actions: ServerSettingsActions,
) {
    val palette = LocalSpatialPalette.current
    val hubGen = serverSettings.hubGeneration
    var expanded by rememberSaveable(hubGen) { mutableStateOf(false) }
    val status = serverSettings.updateStatus
    val latestLoading by rememberUpdatedState(serverSettings.updatesLoading)
    val latestBusy by rememberUpdatedState(serverSettings.updatesBusy)

    var pendingReopenRefresh by remember(hubGen) { mutableStateOf(false) }
    DisposableEffect(hubGen) {
        onDispose {
            actions.onStopUpdateCheck(hubGen)
        }
    }
    LaunchedEffect(hubGen, expanded) {
        pendingReopenRefresh = expanded
    }
    LaunchedEffect(hubGen, expanded, pendingReopenRefresh, serverSettings.updatesLoading, serverSettings.updatesBusy) {
        if (expanded && pendingReopenRefresh && !serverSettings.updatesLoading && !serverSettings.updatesBusy) {
            pendingReopenRefresh = false
            actions.onRefreshUpdates(hubGen)
        }
    }

    val isChecking = serverSettings.updatesChecking || status?.state.equals("checking", ignoreCase = true)
    val isInProgress = serverSettings.updatesChecking || SpatialServerSettingsModel.isInProgress(status)
    val isRolledBack = status?.state.equals("rolled_back", ignoreCase = true)

    LaunchedEffect(hubGen, expanded, isInProgress) {
        if (!expanded || !isInProgress) return@LaunchedEffect
        while (true) {
            delay(SERVER_UPDATE_POLL_INTERVAL_MS)
            if (!latestLoading && !latestBusy) {
                actions.onRefreshUpdates(hubGen)
            }
        }
    }

    val statusFailed = status?.hasFailedStatus() == true
    val summary = when {
        !serverSettings.updatesSupported -> stringResource(R.string.spacepro_server_updates_summary_unavailable)
        isChecking -> stringResource(R.string.spacepro_server_updates_checking)
        status == null -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
        isRolledBack -> stringResource(R.string.spacepro_server_updates_result_rolled_back)
        statusFailed || serverSettings.updatesError != null -> stringResource(R.string.spacepro_server_updates_summary_error)
        isInProgress -> stringResource(R.string.spacepro_server_updates_working)
        status.latest?.newer == true -> stringResource(R.string.spacepro_server_updates_available_badge, status.latest?.version.orEmpty())
        status.version.isNotBlank() -> status.version
        status.latest != null || !status.lastCheck.isNullOrBlank() -> stringResource(R.string.spacepro_server_updates_up_to_date)
        else -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_server_updates_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        if (serverSettings.updatesLoading && status == null) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            return@CollapsibleSettingsBlock
        }
        if (!serverSettings.updatesSupported) {
            val retryError = serverSettings.updatesError
            Text(
                text = if (retryError != null) {
                    localizedNotice(retryError)
                } else {
                    stringResource(R.string.spacepro_server_updates_unsupported)
                },
                style = spatialMetaStyle(),
                color = if (retryError != null) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
            )
            Button(
                onClick = { actions.onRefreshUpdates(hubGen) },
                enabled = !serverSettings.updatesLoading && !serverSettings.updatesBusy,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
            }
            return@CollapsibleSettingsBlock
        }
        serverSettings.updatesError?.let { err ->
            Text(
                text = localizedNotice(err),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        if (status != null) {
            val updatesInputEnabled = !serverSettings.updatesLoading && !serverSettings.updatesBusy
            val updatesMutationsEnabled = updatesInputEnabled && !serverSettings.updatesStatusStale
            ServerUpdateStatusSummary(
                status = status,
                hardBlocked = serverSettings.updatesHardBlocked,
                hasCoordinatorError = serverSettings.updatesError != null || serverSettings.updatesStatusStale,
                localChecking = serverSettings.updatesChecking,
            )

            serverSettings.pendingCompatConfirmStatus?.let { compatStatus ->
                if (!serverSettings.updatesHardBlocked &&
                    !status.isHardBlocked &&
                    !serverSettings.updatesStatusStale &&
                    SpatialServerSettingsModel.canConfirmClientCompat(compatStatus)
                ) {
                    val compatCandidate = SpatialServerSettingsModel.candidateFingerprint(compatStatus)
                    ClientCompatConfirmBanner(
                        status = compatStatus,
                        busy = !updatesMutationsEnabled,
                        onConfirm = {
                            compatStatus.confirmClientCompat?.let { tok ->
                                actions.onConfirmClientCompatUpdate(hubGen, tok, compatCandidate)
                            }
                        },
                        onDismiss = {
                            actions.onDismissClientCompatUpdate(hubGen, compatStatus.confirmClientCompat, compatCandidate)
                        },
                    )
                }
            }

            val isDevSource = SpatialServerSettingsModel.isDevelopmentUpdateSource(status)
            val displayedSource = SpatialServerSettingsModel.effectiveUpdateSource(status)
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = stringResource(
                            if (isDevSource) {
                                R.string.spacepro_server_updates_dev_auto_label
                            } else {
                                R.string.spacepro_server_updates_auto_label
                            },
                        ),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    Text(
                        text = stringResource(
                            if (isDevSource) {
                                R.string.spacepro_server_updates_dev_auto_desc
                            } else {
                                R.string.spacepro_server_updates_auto_desc
                            },
                        ),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                Switch(
                    checked = status.auto,
                    enabled = updatesMutationsEnabled && status.canUpdate,
                    onCheckedChange = { checked -> actions.onSetAutoUpdate(checked, hubGen, displayedSource) },
                )
            }

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(
                    onClick = { actions.onCheckUpdates(hubGen) },
                    enabled = updatesInputEnabled && (!isInProgress || serverSettings.updatesStatusStale),
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_server_updates_check),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
                if (isInProgress || serverSettings.updatesStatusStale || serverSettings.updatesError != null) {
                    Button(
                        onClick = { actions.onRefreshUpdates(hubGen) },
                        enabled = updatesInputEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_server_updates_refresh),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                }
                val displayedCandidate = SpatialServerSettingsModel.candidateFingerprint(status)
                if (SpatialServerSettingsModel.canStartUpdate(status) && displayedCandidate != null) {
                    Button(
                        onClick = { actions.onStartUpdate(false, hubGen, displayedCandidate) },
                        enabled = updatesMutationsEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.accentFill,
                            contentColor = Color.White,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_server_updates_install),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                }
                val cancelTarget = SpatialServerSettingsModel.cancelTarget(status)
                if (SpatialServerSettingsModel.canCancelUpdate(status)) {
                    Button(
                        onClick = { actions.onCancelUpdate(hubGen, cancelTarget) },
                        enabled = updatesMutationsEnabled,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        ),
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_cancel),
                            style = spatialBodyStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            if (!serverSettings.updateHistoryStale && serverSettings.updateHistory.isNotEmpty()) {
                val recent = serverSettings.updateHistory.first()
                Text(
                    text = stringResource(
                        R.string.spacepro_server_updates_last_record,
                        recent.fromVersion.ifBlank { "—" },
                        recent.toVersion.ifBlank { "—" },
                        localizedUpdateResult(recent.result),
                    ),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        } else {
            Button(
                onClick = { actions.onRefreshUpdates(hubGen) },
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
            }
        }
    }
}

@Composable
private fun ServerUpdateStatusSummary(
    status: HubUpdateStatus,
    hardBlocked: Boolean,
    hasCoordinatorError: Boolean,
    localChecking: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    val statusFailed = status.hasFailedStatus()
    val isChecking = localChecking || status.state.equals("checking", ignoreCase = true)
    val isInProgress = localChecking || SpatialServerSettingsModel.isInProgress(status)
    val isRolledBack = status.state.equals("rolled_back", ignoreCase = true)
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(
            text = stringResource(
                R.string.spacepro_server_updates_current_version,
                status.version.ifBlank { "—" },
                status.runningChannel,
            ),
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        val latest = status.latest
        if (!isChecking && latest != null && latest.newer) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_candidate_version, latest.version),
                style = spatialBodyStyle(),
                color = palette.accent,
            )
            latest.notes?.trim()?.takeIf(String::isNotEmpty)?.let { rawNotes ->
                val displayNotes = if (rawNotes == SpatialServerSettingsModel.DEMO_RELEASE_NOTES_SENTINEL) {
                    stringResource(R.string.spacepro_server_updates_demo_notes)
                } else {
                    rawNotes
                }
                Text(
                    text = displayNotes,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (latest.bad) {
                Text(
                    text = stringResource(R.string.spacepro_server_updates_warning_bad),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            latest.held?.trim()?.takeIf(String::isNotEmpty)?.let { heldReason ->
                Text(
                    text = stringResource(R.string.spacepro_server_updates_warning_held, heldReason),
                    style = spatialMetaStyle(),
                    color = palette.cautionText,
                )
            }
            if (status.isAutoPausedForClientCompat) {
                Text(
                    text = stringResource(R.string.spacepro_server_updates_auto_paused_compat),
                    style = spatialMetaStyle(),
                    color = palette.cautionText,
                )
            }
        }
        val hasReleaseCheck = latest != null || !status.lastCheck.isNullOrBlank()
        if (!isChecking && isRolledBack) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_rolled_back),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (!isChecking && statusFailed) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_check_failed),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (!isInProgress && hasReleaseCheck && latest?.newer != true && !hasCoordinatorError) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_up_to_date),
                style = spatialMetaStyle(),
                color = palette.unreadDot,
            )
        }
        if (isInProgress) {
            Text(
                text = stringResource(
                    if (isChecking) R.string.spacepro_server_updates_checking else R.string.spacepro_server_updates_working,
                ),
                style = spatialMetaStyle(),
                color = palette.accent,
            )
        }
        if (hardBlocked || status.isHardBlocked) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_hard_blocked),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (!status.canUpdate) {
            Text(
                text = stringResource(R.string.spacepro_server_updates_cannot_update),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
            )
        }
    }
}

@Composable
private fun ClientCompatConfirmBanner(
    status: HubUpdateStatus,
    busy: Boolean,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val impact = SpatialServerSettingsModel.clientCompatImpact(status)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.cautionContainer, radius = SpatialTokens.ControlRadius)
            .padding(12.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_server_updates_compat_title),
            style = spatialBodyStyle(),
            color = palette.cautionText,
        )
        Text(
            text = when {
                impact.newlyIncompatibleCount > 0 && impact.previouslyIncompatibleCount > 0 ->
                    stringResource(
                        R.string.spacepro_server_updates_compat_affected_both,
                        impact.newlyIncompatibleCount,
                        impact.previouslyIncompatibleCount,
                    )
                impact.newlyIncompatibleCount > 0 ->
                    stringResource(
                        R.string.spacepro_server_updates_compat_affected,
                        impact.newlyIncompatibleCount,
                    )
                impact.previouslyIncompatibleCount > 0 ->
                    stringResource(
                        R.string.spacepro_server_updates_compat_prev_only,
                        impact.previouslyIncompatibleCount,
                    )
                else -> stringResource(R.string.spacepro_server_updates_compat_body)
            },
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        if (impact.onlineNewlyIncompatibleCount > 0) {
            Text(
                text = stringResource(
                    R.string.spacepro_server_updates_compat_online_now,
                    impact.onlineNewlyIncompatibleCount,
                ),
                style = spatialMetaStyle(),
                color = palette.cautionText,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
        ) {
            Button(
                onClick = onDismiss,
                enabled = !busy,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_cancel), style = spatialBodyStyle(), maxLines = 1)
            }
            Spacer(modifier = Modifier.weight(1f))
            Button(
                onClick = onConfirm,
                enabled = !busy,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.dangerContainer,
                    contentColor = palette.dangerAccent,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_server_updates_compat_confirm),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

// ---- 2. Paired Devices ----

@Composable
private fun PairedDevicesCard(
    serverSettings: SpatialServerSettingsState,
    actions: ServerSettingsActions,
) {
    val palette = LocalSpatialPalette.current
    val hubGen = serverSettings.hubGeneration
    var expanded by rememberSaveable(hubGen) { mutableStateOf(false) }

    val paired = serverSettings.pairedDevices

    var pendingReopenRefresh by remember(hubGen) { mutableStateOf(false) }
    DisposableEffect(hubGen) {
        onDispose {
            actions.onStopUpdateCheck(hubGen)
        }
    }
    LaunchedEffect(hubGen, expanded) {
        pendingReopenRefresh = expanded
    }
    LaunchedEffect(hubGen, expanded, pendingReopenRefresh, serverSettings.devicesLoading) {
        if (expanded && pendingReopenRefresh && !serverSettings.devicesLoading) {
            pendingReopenRefresh = false
            actions.onRefreshDevices(hubGen)
        }
    }

    val summary = when {
        !serverSettings.devicesSupported || serverSettings.devicesTemporarilyUnavailable ->
            stringResource(R.string.spacepro_server_updates_summary_unavailable)
        paired == null -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
        else -> stringResource(R.string.spacepro_paired_devices_count, paired.devices.size)
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_paired_devices_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        if (serverSettings.devicesLoading && paired == null) {
            Text(
                text = stringResource(R.string.spacepro_paired_devices_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            return@CollapsibleSettingsBlock
        }
        if (!serverSettings.devicesSupported || serverSettings.devicesTemporarilyUnavailable) {
            val retryError = serverSettings.devicesError
            Text(
                text = when {
                    retryError != null -> localizedNotice(retryError)
                    serverSettings.devicesTemporarilyUnavailable ->
                        stringResource(R.string.spacepro_paired_devices_no_database)
                    serverSettings.devicesUnsupportedReason != null ->
                        localizedNotice(serverSettings.devicesUnsupportedReason)
                    else -> stringResource(R.string.spacepro_paired_devices_unsupported)
                },
                style = spatialMetaStyle(),
                color = if (retryError != null) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
            )
            Button(
                onClick = { actions.onRefreshDevices(hubGen) },
                enabled = !serverSettings.devicesLoading,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
            }
            return@CollapsibleSettingsBlock
        }
        serverSettings.devicesError?.let { err ->
            Text(text = localizedNotice(err), style = spatialMetaStyle(), color = palette.dangerAccent)
        }

        if (paired == null) {
            Button(
                onClick = { actions.onRefreshDevices(hubGen) },
                enabled = !serverSettings.devicesLoading,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
            }
            return@CollapsibleSettingsBlock
        }

        if (paired.devices.isEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_paired_devices_empty),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            val allActiveIds = paired.devices.map { it.id }
            paired.devices.forEach { device ->
                val isCurrent = SpatialServerSettingsModel.isCurrentDevice(paired, device.id, serverSettings.localDeviceId)
                val canRevoke = SpatialServerSettingsModel.canRevokeDevice(paired, device, serverSettings.localDeviceId)
                val shortId = SpatialServerSettingsModel.shortDeviceId(device.id, allActiveIds)
                val isOnline = device.id in paired.onlineIds
                val revoking = device.id in serverSettings.revokingDeviceIds
                val confirming = serverSettings.pendingRevokeDeviceId == device.id
                val revokeError = serverSettings.deviceRevokeErrors[device.id]
                PairedDeviceRow(
                    device = device,
                    shortDeviceId = shortId,
                    isCurrent = isCurrent,
                    canRevoke = canRevoke,
                    isOnline = isOnline,
                    revoking = revoking,
                    confirming = confirming,
                    revokeError = revokeError,
                    onRequestRevoke = { actions.onRequestRevokeDevice(device.id, hubGen) },
                    onConfirmRevoke = { actions.onConfirmRevokeDevice(device.id, hubGen) },
                    onDismissRevoke = { actions.onDismissRevokeDevice(hubGen) },
                )
            }
        }

        if (paired.revoked.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_paired_devices_revoked_count, paired.revoked.size),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
            )
        }

        Button(
            onClick = { actions.onRefreshDevices(hubGen) },
            enabled = !serverSettings.devicesLoading,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
            colors = ButtonDefaults.buttonColors(
                containerColor = palette.controlFill,
                contentColor = palette.primaryInk,
            ),
        ) {
            Text(text = stringResource(R.string.spacepro_paired_devices_refresh), style = spatialBodyStyle(), maxLines = 1)
        }
    }
}

@Composable
private fun PairedDeviceRow(
    device: PairedDevice,
    shortDeviceId: String?,
    isCurrent: Boolean,
    canRevoke: Boolean,
    isOnline: Boolean,
    revoking: Boolean,
    confirming: Boolean,
    revokeError: String?,
    onRequestRevoke: () -> Unit,
    onConfirmRevoke: () -> Unit,
    onDismissRevoke: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 12.dp, vertical = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            StatusDot(
                color = if (isOnline) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                size = 8.dp,
            )
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = device.name.ifBlank { device.id },
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                val metaParts = listOfNotNull(
                    device.platform?.takeIf(String::isNotBlank) ?: device.kind.takeIf(String::isNotBlank),
                    if (isOnline) stringResource(R.string.spacepro_paired_device_online) else stringResource(R.string.spacepro_overview_offline),
                ).joinToString(" · ")
                Text(
                    text = metaParts,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (!shortDeviceId.isNullOrBlank()) {
                    Text(
                        text = shortDeviceId,
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                    )
                }
            }
            if (isCurrent) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.readingInset)
                        .padding(horizontal = 10.dp, vertical = 4.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_paired_device_current),
                        style = spatialMetaStyle(),
                        color = palette.accent,
                        maxLines = 1,
                    )
                }
            } else if (canRevoke && !confirming) {
                Button(
                    onClick = onRequestRevoke,
                    enabled = !revoking,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerContainer,
                        contentColor = palette.dangerAccent,
                    ),
                ) {
                    Text(
                        text = stringResource(
                            if (revoking) R.string.spacepro_paired_device_revoking else R.string.spacepro_paired_device_revoke,
                        ),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }
        if (confirming && !isCurrent) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cautionContainer)
                    .padding(horizontal = 10.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = stringResource(R.string.spacepro_paired_device_revoke_confirm_prompt),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                    val deviceTitle = device.name.trim().takeIf(String::isNotEmpty)
                    if (deviceTitle != null) {
                        Text(
                            text = deviceTitle,
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (!shortDeviceId.isNullOrBlank()) {
                        Text(
                            text = shortDeviceId,
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                        )
                    }
                }
                Button(
                    onClick = onDismissRevoke,
                    enabled = !revoking,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(text = stringResource(R.string.spacepro_cancel), style = spatialMetaStyle(), maxLines = 1)
                }
                Button(
                    onClick = onConfirmRevoke,
                    enabled = !revoking,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerContainer,
                        contentColor = palette.dangerAccent,
                    ),
                ) {
                    Text(text = stringResource(R.string.spacepro_paired_device_revoke_confirm), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }
        revokeError?.let { err ->
            Text(
                text = localizedNotice(err),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
    }
}

// ---- 3. Notifications & Quiet Hours ----

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun NotificationsAndQuietHoursCard(
    serverSettings: SpatialServerSettingsState,
    actions: ServerSettingsActions,
) {
    val palette = LocalSpatialPalette.current
    val hubGen = serverSettings.hubGeneration
    var expanded by rememberSaveable(hubGen) { mutableStateOf(false) }

    val prefs = serverSettings.devicePrefs
    val quiet = prefs?.quiet
    val notifInputEnabled = !serverSettings.notificationsBusy && !serverSettings.notificationsLoading
    val prefsWriteEnabled = notifInputEnabled && !serverSettings.devicePrefsFetchFailed

    var pendingReopenRefresh by remember(hubGen) { mutableStateOf(false) }
    DisposableEffect(hubGen) {
        onDispose {
            actions.onStopUpdateCheck(hubGen)
        }
    }
    LaunchedEffect(hubGen, expanded) {
        pendingReopenRefresh = expanded
    }
    LaunchedEffect(hubGen, expanded, pendingReopenRefresh, serverSettings.notificationsLoading, serverSettings.notificationsBusy) {
        if (expanded && pendingReopenRefresh && !serverSettings.notificationsLoading && !serverSettings.notificationsBusy) {
            pendingReopenRefresh = false
            actions.onRefreshNotifications(hubGen)
        }
    }

    // Hoisted in SpatialServerSettingsState so unsaved Quiet Hours edits survive LazyColumn disposal,
    // Settings section Crossfade switches, and unrelated low-distraction retries.
    val draft = serverSettings.quietHoursDraft
    val quietEnabled = draft?.enabled ?: (quiet?.enabled == true)
    val quietStart = draft?.start ?: (quiet?.start ?: QuietHours.DEFAULT_START)
    val quietEnd = draft?.end ?: (quiet?.end ?: QuietHours.DEFAULT_END)
    val validationError = draft?.validationError

    val anyFetchFailed = serverSettings.notificationsError != null ||
        serverSettings.lowDistractionFetchFailed ||
        serverSettings.devicePrefsFetchFailed ||
        serverSettings.quietHoursSaveFailed ||
        serverSettings.lowDistractionError != null ||
        serverSettings.devicePrefsError != null ||
        serverSettings.quietHoursError != null
    val alertsOn = prefs != null && (prefs.input || prefs.done != DoneNotification.Off)
    val summary = when {
        !serverSettings.notificationsLoaded -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
        anyFetchFailed -> stringResource(R.string.spacepro_server_updates_summary_unavailable)
        quiet?.enabled == true -> "${quiet.start}–${quiet.end}"
        serverSettings.lowDistractionSupported && serverSettings.lowDistractionEnabled ->
            stringResource(R.string.spacepro_notif_low_distraction_on)
        !serverSettings.devicePrefsAvailable && !serverSettings.lowDistractionSupported ->
            stringResource(R.string.spacepro_server_updates_summary_unavailable)
        prefs != null && !alertsOn -> stringResource(R.string.spacepro_notif_done_off)
        alertsOn -> stringResource(R.string.spacepro_notif_summary_active)
        else -> stringResource(R.string.spacepro_server_settings_tap_to_manage)
    }

    CollapsibleSettingsBlock(
        title = stringResource(R.string.spacepro_notif_title),
        summary = summary,
        expanded = expanded,
        onToggle = { expanded = !expanded },
    ) {
        if (serverSettings.notificationsLoading && !serverSettings.notificationsLoaded) {
            Text(
                text = stringResource(R.string.spacepro_notif_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            return@CollapsibleSettingsBlock
        }

        serverSettings.notificationsError?.let { err ->
            Text(text = localizedNotice(err), style = spatialMetaStyle(), color = palette.dangerAccent)
        }
        val hasFetchOrPrefError = serverSettings.notificationsError != null ||
            serverSettings.lowDistractionFetchFailed ||
            serverSettings.devicePrefsFetchFailed
        val showTopRetry = hasFetchOrPrefError || serverSettings.quietHoursSaveFailed
        if (showTopRetry) {
            Button(
                onClick = { actions.onRefreshNotifications(hubGen) },
                enabled = notifInputEnabled,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(
                        if (hasFetchOrPrefError) R.string.spacepro_retry else R.string.spacepro_server_updates_refresh,
                    ),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }

        if (serverSettings.lowDistractionSupported) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = stringResource(R.string.spacepro_notif_low_distraction_title),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    Text(
                        text = stringResource(R.string.spacepro_notif_low_distraction_desc),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                }
                Switch(
                    checked = serverSettings.lowDistractionEnabled,
                    enabled = notifInputEnabled,
                    onCheckedChange = { on -> actions.onSetLowDistraction(on, hubGen) },
                )
            }
            serverSettings.lowDistractionError?.let { ldErr ->
                Text(
                    text = localizedNotice(ldErr),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
        }

        if (!serverSettings.devicePrefsAvailable) {
            Text(
                text = stringResource(R.string.spacepro_notif_device_prefs_unavailable),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            return@CollapsibleSettingsBlock
        }

        if (prefs == null) {
            if (!showTopRetry) {
                Button(
                    onClick = { actions.onRefreshNotifications(hubGen) },
                    enabled = notifInputEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(text = stringResource(R.string.spacepro_retry), style = spatialBodyStyle(), maxLines = 1)
                }
            }
            return@CollapsibleSettingsBlock
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_notif_needs_you_label),
                    style = spatialBodyStyle(),
                    color = PicoTheme.colorScheme.labelPrimary,
                )
                Text(
                    text = stringResource(R.string.spacepro_notif_needs_you_desc),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            Switch(
                checked = prefs.input,
                enabled = prefsWriteEnabled,
                onCheckedChange = { checked -> actions.onUpdateNotificationPrefs(checked, null, hubGen) },
            )
        }

        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Text(
                text = stringResource(R.string.spacepro_notif_done_label),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            FlowRow(
                modifier = Modifier.selectableGroup(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                DoneNotification.entries.forEach { option ->
                    val selected = prefs.done == option
                    val labelRes = when (option) {
                        DoneNotification.Off -> R.string.spacepro_notif_done_off
                        DoneNotification.Long -> R.string.spacepro_notif_done_long
                        DoneNotification.Always -> R.string.spacepro_notif_done_always
                    }
                    Box(
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(if (selected) palette.accentFill else palette.controlFill)
                            .spatialCompactHitTarget()
                            .spatialAdaptiveHover(SpatialTokens.PillRadius)
                            .selectable(
                                selected = selected,
                                enabled = prefsWriteEnabled,
                                role = Role.RadioButton,
                                onClick = { actions.onUpdateNotificationPrefs(null, option, hubGen) },
                            )
                            .padding(horizontal = 12.dp, vertical = 6.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = stringResource(labelRes),
                            style = spatialMetaStyle(),
                            color = if (selected) Color.White else palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
            }
            serverSettings.devicePrefsError?.let { dpErr ->
                Text(
                    text = localizedNotice(dpErr),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
        }

        if (quiet == null) {
            Text(
                text = stringResource(R.string.spacepro_notif_quiet_unsupported),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        } else {
            val localTz = java.util.TimeZone.getDefault().id
            val storedTz = quiet.tz?.trim()?.takeIf(String::isNotEmpty)
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = stringResource(R.string.spacepro_notif_quiet_hours_title),
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                    Text(
                        text = stringResource(R.string.spacepro_notif_quiet_hours_desc),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    if (storedTz != null && storedTz != localTz) {
                        Text(
                            text = stringResource(R.string.spacepro_notif_quiet_other_tz, storedTz, localTz),
                            style = spatialMetaStyle(),
                            color = palette.cautionText,
                        )
                    }
                }
                Switch(
                    checked = quietEnabled,
                    enabled = notifInputEnabled,
                    onCheckedChange = { checked ->
                        actions.onUpdateQuietHoursDraft(
                            QuietHoursDraft(
                                enabled = checked,
                                start = quietStart,
                                end = quietEnd,
                                validationError = null,
                            ),
                            hubGen,
                        )
                    },
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(
                        text = stringResource(R.string.spacepro_notif_quiet_start),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    TextField(
                        value = quietStart,
                        enabled = notifInputEnabled,
                        onValueChange = {
                            actions.onUpdateQuietHoursDraft(
                                QuietHoursDraft(
                                    enabled = quietEnabled,
                                    start = it,
                                    end = quietEnd,
                                    validationError = null,
                                ),
                                hubGen,
                            )
                        },
                        modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin),
                        singleLine = true,
                    )
                }
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(
                        text = stringResource(R.string.spacepro_notif_quiet_end),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                    )
                    TextField(
                        value = quietEnd,
                        enabled = notifInputEnabled,
                        onValueChange = {
                            actions.onUpdateQuietHoursDraft(
                                QuietHoursDraft(
                                    enabled = quietEnabled,
                                    start = quietStart,
                                    end = it,
                                    validationError = null,
                                ),
                                hubGen,
                            )
                        },
                        modifier = Modifier.fillMaxWidth().defaultMinSize(minHeight = SpatialTokens.HitMin),
                        singleLine = true,
                    )
                }
            }

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                listOf("23:00" to "07:00", "22:00" to "08:00").forEach { (presetStart, presetEnd) ->
                    Box(
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(palette.controlFill)
                            .spatialCompactHitTarget()
                            .spatialAdaptiveHover(SpatialTokens.PillRadius)
                            .clickable(enabled = notifInputEnabled, role = Role.Button) {
                                actions.onUpdateQuietHoursDraft(
                                    QuietHoursDraft(
                                        enabled = true,
                                        start = presetStart,
                                        end = presetEnd,
                                        validationError = null,
                                    ),
                                    hubGen,
                                )
                            }
                            .padding(horizontal = 10.dp, vertical = 4.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = "$presetStart–$presetEnd",
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                            maxLines = 1,
                        )
                    }
                }
                Spacer(modifier = Modifier.width(4.dp))
                Button(
                    onClick = {
                        val result = actions.onSaveQuietHours(quietEnabled, quietStart, quietEnd, hubGen)
                        if (result !is QuietHoursValidation.Valid) {
                            actions.onUpdateQuietHoursDraft(
                                QuietHoursDraft(
                                    enabled = quietEnabled,
                                    start = quietStart,
                                    end = quietEnd,
                                    validationError = result,
                                ),
                                hubGen,
                            )
                        }
                    },
                    enabled = notifInputEnabled,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accentFill,
                        contentColor = Color.White,
                    ),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_notif_quiet_save),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            }

            serverSettings.quietHoursError?.let { qErr ->
                Text(
                    text = localizedNotice(qErr),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
            }
            when (validationError) {
                QuietHoursValidation.InvalidTimeFormat -> Text(
                    text = stringResource(R.string.spacepro_notif_quiet_error_format),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                QuietHoursValidation.EmptyWindow -> Text(
                    text = stringResource(R.string.spacepro_notif_quiet_error_empty),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                QuietHoursValidation.Unsupported -> Text(
                    text = stringResource(R.string.spacepro_notif_quiet_unsupported),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
                is QuietHoursValidation.Valid, null -> Unit
            }
        }
    }
}
