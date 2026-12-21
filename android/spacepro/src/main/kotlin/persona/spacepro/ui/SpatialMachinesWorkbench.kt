package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Machine
import persona.core.contracts.MetricRange
import persona.spacepro.R
import persona.spacepro.state.GlanceLoad
import persona.spacepro.state.SpatialUiState

@Composable
internal fun SpatialMachinesWorkbench(
    state: SpatialUiState,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    onOpenComputerSessions: (machineId: String) -> Unit,
    onOpenRemoteScreen: (Machine) -> Unit,
    onStartQuickAgentOnMachine: (machineId: String) -> Unit,
    terminalPaneCallbacks: TerminalPaneCallbacks = TerminalPaneCallbacks(),
    worktreeCallbacks: WorktreeManagerCallbacks = WorktreeManagerCallbacks(),
    onLoadMachineHistory: (machineId: String, range: MetricRange, expectedHubGen: Long) -> Unit = { _, _, _ -> },
    onAttachHistoryTrend: (machineId: String) -> Long = { 0L },
    onDetachHistoryTrend: (machineId: String, consumerId: Long) -> Unit = { _, _ -> },
    onAttachMachinesWorkbench: () -> Long? = { null },
    onDetachMachinesWorkbench: (attachmentId: Long) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    DisposableEffect(state.workspaceMode) {
        val attachmentId = onAttachMachinesWorkbench()
        onDispose {
            if (attachmentId != null) {
                onDetachMachinesWorkbench(attachmentId)
            }
        }
    }
    val palette = LocalSpatialPalette.current
    val machines = state.deduplicatedMachines
    val cards = remember(machines, state.agentSessions, state.pendingInteractions, state.hubParity) {
        SpatialWorkbenchModel.buildMachineCards(
            machines = machines,
            sessions = state.agentSessions,
            parity = state.hubParity,
            actionableCountBySession = state.actionableCountBySession,
        )
    }
    var expandedTerminalsMachineId by rememberSaveable { mutableStateOf<String?>(null) }
    var expandedWorktreesMachineId by rememberSaveable { mutableStateOf<String?>(null) }

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        WorkbenchActionToolbar(
            badge = badge,
            loading = loading,
            canOpenWeb = canOpenWeb,
            onRefresh = onRefresh,
            onOpenWebView = onOpenWebView,
        )

        if (cards.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_machines_empty))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 140.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            items(cards, key = { it.machine.id }) { card ->
                val machine = card.machine
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .readingSurface(fill = if (machine.online) palette.cardSurface else palette.readingInset)
                        .padding(horizontal = 20.dp, vertical = 18.dp),
                    verticalArrangement = Arrangement.spacedBy(14.dp),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        StatusDot(
                            color = if (machine.online) palette.unreadDot else PicoTheme.colorScheme.labelQuaternary,
                            size = 11.dp,
                        )
                        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                            Text(
                                text = machine.displayName,
                                style = spatialSubtitleStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            val detail = listOfNotNull(
                                stringResource(if (machine.online) R.string.spacepro_computer_online else R.string.spacepro_computer_offline),
                                machine.os?.takeIf(String::isNotBlank),
                                stringResource(R.string.spacepro_machines_sessions_count, card.totalSessions).takeIf { card.totalSessions > 0 },
                            ).joinToString(" · ")
                            Text(
                                text = detail,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (card.needsYouCount > 0) {
                            CountPill(count = card.needsYouCount, accent = palette.needsYouText)
                        }
                        if (card.workingCount > 0) {
                            CountPill(count = card.workingCount, accent = palette.workingText)
                        }
                    }

                    val metricsUnsupported = state.machineTelemetry.metricsUnsupported
                    val machineMetrics = if (metricsUnsupported) null else state.hubParity.machineMetrics[machine.id]
                    val machineHistory = if (metricsUnsupported) null else state.machineTelemetry.historyByMachine[machine.id]
                    if (machine.online && !metricsUnsupported && (card.cpuPercent != null || card.memoryPercent != null)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            card.cpuPercent?.let { cpu ->
                                MachineMetricGauge(
                                    label = stringResource(R.string.spacepro_overview_cpu, "$cpu%"),
                                    percent = cpu,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                            card.memoryPercent?.let { mem ->
                                MachineMetricGauge(
                                    label = stringResource(R.string.spacepro_overview_memory, "$mem%"),
                                    percent = mem,
                                    modifier = Modifier.weight(1f),
                                )
                            }
                        }
                    } else if (machine.online && machineMetrics == null) {
                        Text(
                            text = stringResource(
                                if (metricsUnsupported) R.string.spacepro_telemetry_history_unsupported
                                else R.string.spacepro_machines_no_metrics,
                            ),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    }

                    if (machine.online && (machineMetrics != null || machineHistory != null)) {
                        SpatialMachineTelemetryDetail(
                            machineId = machine.id,
                            metrics = machineMetrics,
                            history = machineHistory,
                            hubGeneration = state.machineTelemetry.hubGeneration,
                            onLoadHistory = onLoadMachineHistory,
                            onAttachHistoryTrend = onAttachHistoryTrend,
                            onDetachHistoryTrend = onDetachHistoryTrend,
                        )
                    }

                    val terminalsExpanded = expandedTerminalsMachineId == machine.id
                    val worktreesExpanded = expandedWorktreesMachineId == machine.id

                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        val secondaryColors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        )
                        Button(
                            onClick = { onOpenRemoteScreen(machine) },
                            enabled = machine.online,
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = if (machine.online) {
                                ButtonDefaults.buttonColors(containerColor = palette.accent, contentColor = Color.White)
                            } else {
                                secondaryColors
                            },
                            leadingIcon = {
                                SpatialLeadingIcon(
                                    drawableRes = R.drawable.ic_spacepro_screen,
                                    tint = if (machine.online) Color.White else palette.secondaryInk,
                                )
                            },
                        ) {
                            Text(stringResource(R.string.spacepro_open_remote_screen), style = spatialMetaStyle(), maxLines = 1)
                        }
                        Button(
                            onClick = { onOpenComputerSessions(machine.id) },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = secondaryColors,
                        ) {
                            Text(stringResource(R.string.spacepro_machines_view_sessions), style = spatialMetaStyle(), maxLines = 1)
                        }
                        if (machine.online) {
                            Button(
                                onClick = { onStartQuickAgentOnMachine(machine.id) },
                                enabled = !state.startingQuickAgent,
                                size = ButtonDefaults.Regular,
                                modifier = Modifier.spatialCompactHitTarget(),
                                colors = secondaryColors,
                            ) {
                                Text(stringResource(R.string.spacepro_machines_new_agent), style = spatialMetaStyle(), maxLines = 1)
                            }
                        }
                    }

                    SpatialMachineTerminalPanesSection(
                        machine = machine,
                        expanded = terminalsExpanded,
                        onToggleExpanded = {
                            expandedTerminalsMachineId = if (terminalsExpanded) null else machine.id
                        },
                        state = state,
                        callbacks = terminalPaneCallbacks,
                    )

                    SpatialMachineWorktreesSection(
                        machine = machine,
                        expanded = worktreesExpanded,
                        onToggleExpanded = {
                            expandedWorktreesMachineId = if (worktreesExpanded) null else machine.id
                        },
                        state = state,
                        callbacks = worktreeCallbacks,
                    )
                }
            }
        }
    }
}

@Composable
private fun MachineMetricGauge(
    label: String,
    percent: Int,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val fill = when (GlanceLoad.of(percent)) {
        GlanceLoad.High -> palette.dangerAccent
        GlanceLoad.Raised -> palette.workingDot
        GlanceLoad.Normal -> palette.accent
    }
    Column(modifier = modifier, verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text(text = label, style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary, maxLines = 1)
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .height(8.dp)
                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                .background(palette.controlFill),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxWidth((percent.coerceIn(0, 100) / 100f).coerceAtLeast(0.02f))
                    .height(8.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(fill),
            )
        }
    }
}
