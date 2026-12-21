package persona.spacepro.ui

import androidx.compose.foundation.Canvas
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
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.MachineMetrics
import persona.core.contracts.MachineProblem
import persona.core.contracts.MachineProblemKind
import persona.core.contracts.MachineProblemSeverity
import persona.core.contracts.MetricRange
import persona.spacepro.R
import persona.spacepro.state.GlanceComputer
import persona.spacepro.state.GlanceLoad
import persona.spacepro.state.SpatialMachineHistoryState
import persona.spacepro.state.SpatialMachineTelemetryModel
import java.util.Locale

/** Smooth Cloud Crystal vector sparkline for CPU utilization history (`0f..1f` normalized points; `null` breaks across monitoring gaps). */
@Composable
fun SpatialTelemetrySparkline(
    values: List<Float?>,
    strokeColor: Color,
    modifier: Modifier = Modifier,
    contentDescription: String? = null,
) {
    val palette = LocalSpatialPalette.current
    val canvasModifier = if (contentDescription != null) {
        modifier.semantics { this.contentDescription = contentDescription }
    } else {
        modifier
    }
    Canvas(modifier = canvasModifier) {
        if (values.isEmpty() || values.none { it != null }) return@Canvas
        val w = size.width
        val h = size.height
        val padY = 3.dp.toPx()
        val usableH = (h - padY * 2f).coerceAtLeast(1f)
        val strokeWidthPx = 2.dp.toPx()
        val dotRadiusPx = 2.5.dp.toPx()
        val fillBrush = Brush.verticalGradient(
            colors = listOf(
                strokeColor.copy(alpha = if (palette.isDark) 0.28f else 0.20f),
                strokeColor.copy(alpha = 0.02f),
            ),
        )
        if (values.size == 1) {
            val v = values.first() ?: return@Canvas
            val y = padY + usableH * (1f - v.coerceIn(0f, 1f))
            drawLine(
                color = strokeColor,
                start = Offset(0f, y),
                end = Offset(w, y),
                strokeWidth = strokeWidthPx,
                cap = StrokeCap.Round,
            )
            return@Canvas
        }
        val stepX = w / (values.size - 1).coerceAtLeast(1)
        var lastPoint: Offset? = null
        var idx = 0
        while (idx < values.size) {
            if (values[idx] == null) {
                idx += 1
                continue
            }
            val segStart = idx
            while (idx < values.size && values[idx] != null) {
                idx += 1
            }
            val segEnd = idx - 1
            if (segStart == segEnd) {
                val v = values[segStart]!!.coerceIn(0f, 1f)
                val pt = Offset(segStart * stepX, padY + usableH * (1f - v))
                drawCircle(color = strokeColor, radius = dotRadiusPx, center = pt)
                lastPoint = pt
            } else {
                val linePath = Path()
                val fillPath = Path()
                var segLastX = 0f
                var segLastY = h - padY
                for (i in segStart..segEnd) {
                    val v = values[i]!!.coerceIn(0f, 1f)
                    val x = i * stepX
                    val y = padY + usableH * (1f - v)
                    if (i == segStart) {
                        linePath.moveTo(x, y)
                        fillPath.moveTo(x, h)
                        fillPath.lineTo(x, y)
                    } else {
                        linePath.lineTo(x, y)
                        fillPath.lineTo(x, y)
                    }
                    segLastX = x
                    segLastY = y
                }
                fillPath.lineTo(segLastX, h)
                fillPath.close()
                drawPath(path = fillPath, brush = fillBrush)
                drawPath(
                    path = linePath,
                    color = strokeColor,
                    style = Stroke(
                        width = strokeWidthPx,
                        cap = StrokeCap.Round,
                        join = StrokeJoin.Round,
                    ),
                )
                lastPoint = Offset(segLastX, segLastY)
            }
        }
        lastPoint?.let { pt ->
            drawCircle(color = strokeColor, radius = dotRadiusPx, center = pt)
        }
    }
}

/**
 * Read-only Overview Glance v2 computer row (`OverviewGlanceWindow`):
 * displays online dot, name, health problem pill, mini CPU sparkline, CPU/Mem/Disk %, temperature, and daily tokens.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun OverviewComputerTelemetryRow(
    computer: GlanceComputer,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            StatusDot(
                color = when {
                    !computer.online -> palette.tertiaryInk
                    computer.highestProblem == MachineProblemSeverity.Critical -> palette.dangerAccent
                    computer.highestProblem == MachineProblemSeverity.Warning -> palette.cautionText
                    else -> palette.unreadDot
                },
                size = 8.dp,
            )
            Text(
                text = computer.name,
                style = spatialBodyStyle(),
                color = if (computer.online) PicoTheme.colorScheme.labelPrimary else PicoTheme.colorScheme.labelTertiary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (computer.online && computer.sparkline.count { it != null } >= 2) {
                val sparkColor = when (GlanceLoad.of(computer.cpuPercent)) {
                    GlanceLoad.High -> palette.dangerAccent
                    GlanceLoad.Raised -> palette.cautionText
                    GlanceLoad.Normal -> palette.accent
                }
                SpatialTelemetrySparkline(
                    values = computer.sparkline,
                    strokeColor = sparkColor,
                    modifier = Modifier.width(52.dp).height(18.dp),
                )
            }
            if (computer.online) {
                TelemetryMetricText(R.string.spacepro_overview_cpu, computer.cpuPercent)
                TelemetryMetricText(R.string.spacepro_overview_memory, computer.memoryPercent)
            } else {
                Text(
                    text = stringResource(R.string.spacepro_overview_offline),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelTertiary,
                    maxLines = 1,
                )
            }
        }
        if (computer.online && (
                computer.diskPercent != null ||
                    computer.tempCelsius != null ||
                    computer.problemCount > 0 ||
                    computer.todayTokens > 0L
                )
        ) {
            FlowRow(
                modifier = Modifier.padding(start = 18.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                computer.diskPercent?.let { disk ->
                    TelemetryMetricText(R.string.spacepro_telemetry_disk_short, disk)
                }
                computer.tempCelsius?.let { temp ->
                    Text(
                        text = stringResource(R.string.spacepro_telemetry_temp_c, temp),
                        style = spatialMetaStyle(),
                        color = if (temp >= 85) palette.dangerAccent else PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                    )
                }
                if (computer.todayTokens > 0L) {
                    Text(
                        text = stringResource(
                            R.string.spacepro_telemetry_tokens_short,
                            formatCompactTokens(computer.todayTokens),
                        ),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelTertiary,
                        maxLines = 1,
                    )
                }
                if (computer.criticalProblemCount > 0) {
                    Text(
                        text = stringResource(
                            R.string.spacepro_telemetry_problem_critical,
                            computer.criticalProblemCount,
                        ),
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        maxLines = 1,
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(palette.dangerContainer)
                            .padding(horizontal = 8.dp, vertical = 2.dp),
                    )
                }
                if (computer.warningProblemCount > 0) {
                    Text(
                        text = stringResource(
                            R.string.spacepro_telemetry_problem_warning,
                            computer.warningProblemCount,
                        ),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                        maxLines = 1,
                        modifier = Modifier
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(palette.cautionContainer)
                            .padding(horizontal = 8.dp, vertical = 2.dp),
                    )
                }
            }
        }
    }
}

@Composable
private fun TelemetryMetricText(labelRes: Int, percent: Int?) {
    val palette = LocalSpatialPalette.current
    val color = when (GlanceLoad.of(percent)) {
        GlanceLoad.High -> palette.dangerAccent
        GlanceLoad.Raised -> palette.cautionText
        GlanceLoad.Normal -> PicoTheme.colorScheme.labelSecondary
    }
    Text(
        text = stringResource(labelRes, percent?.let { "$it%" } ?: "—"),
        style = spatialMetaStyle(),
        color = color,
        maxLines = 1,
    )
}

/**
 * Rich interactive telemetry detail block for the Machines workbench (`SpatialMachinesWorkbench`):
 * shows disk gauge, load/temperature/battery/network chips, active health problems, and expandable
 * `1h` / `6h` / `24h` CPU history sparklines powered by `HttpMachineMetricsApi`.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialMachineTelemetryDetail(
    machineId: String,
    metrics: MachineMetrics?,
    history: SpatialMachineHistoryState?,
    hubGeneration: Long,
    onLoadHistory: (machineId: String, range: MetricRange, expectedHubGen: Long) -> Unit,
    onAttachHistoryTrend: (machineId: String) -> Long = { 0L },
    onDetachHistoryTrend: (machineId: String, consumerId: Long) -> Unit = { _, _ -> },
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val sample = metrics?.latest
    val diskPercent = SpatialMachineTelemetryModel.diskPercent(sample)
    val tempC = SpatialMachineTelemetryModel.tempCelsius(sample)
    val loadAvg = SpatialMachineTelemetryModel.loadAverage(sample)
    val batteryPct = SpatialMachineTelemetryModel.batteryPercent(sample)
    val rxRate = SpatialMachineTelemetryModel.formatByteRate(sample?.netRx)
    val txRate = SpatialMachineTelemetryModel.formatByteRate(sample?.netTx)
    val problems = SpatialMachineTelemetryModel.activeProblems(sample)
    val todayTokens = metrics?.usage?.today?.total ?: 0L
    val activeRange = history?.selectedRange ?: MetricRange.Hour
    val displayPoints = when {
        history != null -> history.points
        activeRange == MetricRange.Hour -> metrics?.points.orEmpty()
        else -> emptyList()
    }
    val historyPresentation = SpatialMachineTelemetryModel.buildCpuHistoryPresentation(displayPoints)
    val sparkValues = historyPresentation.sparkValues
    val trendSummary = historyPresentation.summary
    val hasSparkline = historyPresentation.hasSparkline
    val hasValidHistory = historyPresentation.hasValidHistory
    var historyExpanded by rememberSaveable(machineId) { mutableStateOf(false) }

    DisposableEffect(machineId, historyExpanded) {
        val consumerId = if (historyExpanded) onAttachHistoryTrend(machineId) else 0L
        onDispose {
            if (consumerId != 0L) {
                onDetachHistoryTrend(machineId, consumerId)
            }
        }
    }

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        if (diskPercent != null) {
            val fill = when (GlanceLoad.of(diskPercent)) {
                GlanceLoad.High -> palette.dangerAccent
                GlanceLoad.Raised -> palette.workingDot
                GlanceLoad.Normal -> palette.accent
            }
            val diskDetail = listOfNotNull(
                stringResource(R.string.spacepro_telemetry_disk_short, "$diskPercent%"),
                SpatialMachineTelemetryModel.formatBytes(sample?.diskUsed)?.let { used ->
                    SpatialMachineTelemetryModel.formatBytes(sample?.diskTotal)?.let { total -> "$used / $total" }
                },
            ).joinToString(" · ")
            Column(verticalArrangement = Arrangement.spacedBy(5.dp)) {
                Text(
                    text = diskDetail,
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(8.dp)
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.controlFill),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth((diskPercent.coerceIn(0, 100) / 100f).coerceAtLeast(0.02f))
                            .height(8.dp)
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(fill),
                    )
                }
            }
        }

        if (loadAvg != null || tempC != null || batteryPct != null || rxRate != null || todayTokens > 0L) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                loadAvg?.let { load ->
                    TelemetryChip(
                        text = stringResource(R.string.spacepro_telemetry_load, String.format(Locale.US, "%.2f", load)),
                    )
                }
                tempC?.let { temp ->
                    TelemetryChip(
                        text = stringResource(R.string.spacepro_telemetry_temp_c, temp),
                        accent = if (temp >= 85) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
                    )
                }
                batteryPct?.let { pct ->
                    val labelRes = if (sample?.batteryCharging == true) {
                        R.string.spacepro_telemetry_battery_charging
                    } else {
                        R.string.spacepro_telemetry_battery
                    }
                    TelemetryChip(text = stringResource(labelRes, pct))
                }
                if (rxRate != null && txRate != null) {
                    TelemetryChip(text = stringResource(R.string.spacepro_telemetry_net_io, rxRate, txRate))
                }
                if (todayTokens > 0L) {
                    TelemetryChip(
                        text = stringResource(
                            R.string.spacepro_telemetry_tokens_short,
                            formatCompactTokens(todayTokens),
                        ),
                    )
                }
            }
        }

        problems.forEach { problem ->
            MachineProblemBanner(problem)
        }

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.readingInset)
                .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                .spatialCompactHitTarget()
                .spatialAdaptiveHover()
                .clickable {
                    val next = !historyExpanded
                    historyExpanded = next
                    if (next && (history == null || (!history.loading && !history.unsupported))) {
                        onLoadHistory(machineId, activeRange, hubGeneration)
                    }
                }
                .padding(horizontal = 12.dp, vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(
                    if (historyExpanded) R.string.spacepro_telemetry_hide_trend
                    else R.string.spacepro_telemetry_show_trend,
                ),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            if (hasSparkline) {
                SpatialTelemetrySparkline(
                    values = sparkValues,
                    strokeColor = palette.accent,
                    modifier = Modifier.width(84.dp).height(20.dp),
                )
            }
        }

        if (historyExpanded) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.readingInset, radius = SpatialTokens.ControlRadius)
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_telemetry_cpu_trend),
                        style = spatialMetaStyle(),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                        modifier = Modifier.weight(1f),
                    )
                    Row(
                        modifier = Modifier.selectableGroup(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        MetricRange.entries.forEach { range ->
                            val selected = range == activeRange
                            val chipFill = if (selected) palette.accentFill else palette.controlFill
                            val chipInk = if (selected) Color.White else palette.primaryInk
                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                    .background(chipFill)
                                    .spatialCompactHitTarget()
                                    .spatialAdaptiveHover(SpatialTokens.PillRadius)
                                    .selectable(
                                        selected = selected,
                                        role = Role.RadioButton,
                                        onClick = { onLoadHistory(machineId, range, hubGeneration) },
                                    )
                                    .padding(horizontal = 12.dp, vertical = 6.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = range.wire,
                                    style = spatialMetaStyle(),
                                    color = chipInk,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
                    val errorMessage = history?.error?.takeIf(String::isNotBlank)
                    val chartDescription = trendSummary?.let { summary ->
                        if (summary.gapCount > 0) {
                            stringResource(
                                R.string.spacepro_telemetry_trend_summary_with_gaps,
                                activeRange.wire,
                                summary.latestPercent,
                                summary.minPercent,
                                summary.maxPercent,
                                summary.gapCount,
                            )
                        } else {
                            stringResource(
                                R.string.spacepro_telemetry_trend_summary,
                                activeRange.wire,
                                summary.latestPercent,
                                summary.minPercent,
                                summary.maxPercent,
                            )
                        }
                    }
                    val isUnsupported = history?.unsupported == true
                    when {
                        isUnsupported -> Text(
                            text = stringResource(R.string.spacepro_telemetry_history_unsupported),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                        history?.loading == true && !hasValidHistory -> Text(
                            text = stringResource(R.string.spacepro_telemetry_loading),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                        hasSparkline -> SpatialTelemetrySparkline(
                            values = sparkValues,
                            strokeColor = palette.accent,
                            contentDescription = chartDescription,
                            modifier = Modifier.fillMaxWidth().height(56.dp),
                        )
                        hasValidHistory && chartDescription != null -> Text(
                            text = chartDescription,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelSecondary,
                            modifier = Modifier.semantics { contentDescription = chartDescription },
                        )
                        errorMessage != null -> Text(
                            text = localizedNotice(errorMessage),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                        else -> Text(
                            text = stringResource(R.string.spacepro_machines_no_metrics),
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                        )
                    }
                    if (errorMessage != null && hasValidHistory && !isUnsupported) {
                        Text(
                            text = localizedNotice(errorMessage),
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                    }
            }
        }
    }
}

@Composable
private fun TelemetryChip(
    text: String,
    accent: Color? = null,
) {
    val palette = LocalSpatialPalette.current
    Text(
        text = text,
        style = spatialMetaStyle(),
        color = accent ?: PicoTheme.colorScheme.labelSecondary,
        maxLines = 1,
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.controlFill)
            .padding(horizontal = 10.dp, vertical = 4.dp),
    )
}

@Composable
private fun MachineProblemBanner(problem: MachineProblem) {
    val palette = LocalSpatialPalette.current
    val isCritical = problem.severity == MachineProblemSeverity.Critical
    val bg = if (isCritical) palette.dangerContainer else palette.cautionContainer
    val ink = if (isCritical) palette.dangerAccent else palette.cautionText
    val label = when (problem.kind) {
        MachineProblemKind.Disk -> {
            val free = SpatialMachineTelemetryModel.formatBytes(problem.free) ?: "—"
            val mount = problem.mount?.takeIf(String::isNotBlank) ?: "/"
            stringResource(R.string.spacepro_telemetry_problem_disk, mount, free)
        }
        MachineProblemKind.Processes -> stringResource(
            R.string.spacepro_telemetry_problem_processes,
            problem.used,
            problem.limit,
        )
        MachineProblemKind.OpenFiles -> stringResource(
            R.string.spacepro_telemetry_problem_open_files,
            problem.used,
            problem.limit,
        )
        MachineProblemKind.Unknown -> return
    }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(bg)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        StatusDot(color = ink, size = 8.dp)
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
