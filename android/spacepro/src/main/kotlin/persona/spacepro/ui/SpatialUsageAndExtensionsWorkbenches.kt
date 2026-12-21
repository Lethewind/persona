package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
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
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.Machine
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.SubscriptionSummaryLine
import persona.core.contracts.api.UsageDay
import persona.core.contracts.api.UsageProject
import persona.core.contracts.api.subscriptionCounts
import persona.spacepro.R
import persona.spacepro.state.SpatialExtensionMarketsState
import persona.spacepro.state.SpatialExtensionsState
import persona.spacepro.state.SpatialExtensionsTab
import persona.spacepro.state.TokenUsageSummary
import kotlin.math.roundToInt

enum class UsageWorkbenchRange { Days7, Days30, Projects }

enum class ExtensionsWorkbenchFilter { All, Active, Inactive }

enum class ExtensionStatusTone { Healthy, Warning, Danger, Muted }

data class UsageDayBar(
    val date: String,
    val shortLabel: String,
    val totalTokens: Long,
    val requests: Int,
    val fraction: Float,
)

data class UsageShareBar(
    val key: String,
    val label: String,
    val totalTokens: Long,
    val requests: Int,
    val fraction: Float,
    val percent: Int,
    val subtitle: String? = null,
    val specialKind: String? = null,
)

data class UsageRangeViewModel(
    val totalTokens: Long,
    val totalRequests: Int,
    val inputTokens: Long,
    val cacheReadTokens: Long,
    val cacheWriteTokens: Long,
    val outputTokens: Long,
    val cacheHitPercent: Int,
    val cacheHitPercentOrNull: Int? = null,
    val cacheHitPercent7d: Int? = null,
    val requests30d: Int = totalRequests,
    val peakDayTokens: Long,
    val displayedPeakDayTokens: Long = peakDayTokens,
    val hasData: Boolean = totalTokens > 0L,
    val projectWindowDays: Int = 0,
    val dailyBars: List<UsageDayBar>,
    val machineShares: List<UsageShareBar>,
    val agentShares: List<UsageShareBar>,
    val projectShares: List<UsageShareBar>,
)

/**
 * Pure Kotlin projections for native Cloud Crystal Token Usage & Extensions workbenches (Wave 6 + Wave 10 hardening).
 * Strictly JVM-testable with zero division-by-zero risks, prompt-token cache-hit denominator, and canonical severity order.
 */
object SpatialUsageExtensionsModel {
    const val AGENT_HISTORICAL_KIND = "__historical_agent__"
    const val MAX_VISIBLE_CHART_DAYS = 14

    /** Cache hit rate defined strictly over prompt tokens (`docs/server/machines.md`): cacheRead / (input + cacheWrite + cacheRead). */
    fun computeCacheHitPercent(input: Long, cacheWrite: Long, cacheRead: Long): Int? {
        val safeIn = input.coerceAtLeast(0L)
        val safeWrite = cacheWrite.coerceAtLeast(0L)
        val safeRead = cacheRead.coerceAtLeast(0L)
        val promptTokens = safeIn + safeWrite + safeRead
        if (promptTokens <= 0L) return null
        return ((safeRead * 100.0) / promptTokens).roundToInt().coerceIn(0, 100)
    }

    fun summarizeUsage(
        usage: TokenUsageSummary,
        range: UsageWorkbenchRange,
    ): UsageRangeViewModel {
        val days7 = usage.recentDays.takeLast(7)
        val days30 = usage.recentDays.takeLast(30)
        val cacheHit7d = computeCacheHitPercent(
            input = days7.sumOf { it.input.coerceAtLeast(0L) },
            cacheWrite = days7.sumOf { it.cacheWrite.coerceAtLeast(0L) },
            cacheRead = days7.sumOf { it.cacheRead.coerceAtLeast(0L) },
        )
        val requests30d = days30.sumOf { it.requests.coerceAtLeast(0) }

        val selectedProjectRange = usage.projectUsage?.ranges
            ?.let { ranges ->
                when (range) {
                    UsageWorkbenchRange.Days7 -> ranges.firstOrNull { it.days == 7 } ?: ranges.firstOrNull()
                    else -> ranges.firstOrNull { it.days == 30 } ?: ranges.maxByOrNull { it.days }
                }
            }

        val windowDays: List<UsageDay> = when (range) {
            UsageWorkbenchRange.Days7 -> days7
            UsageWorkbenchRange.Days30, UsageWorkbenchRange.Projects -> days30
        }

        val projectTotals = if (range == UsageWorkbenchRange.Projects) selectedProjectRange?.total else null
        val input = projectTotals?.input?.coerceAtLeast(0L)
            ?: windowDays.sumOf { it.input.coerceAtLeast(0L) }
        val cacheRead = projectTotals?.cacheRead?.coerceAtLeast(0L)
            ?: windowDays.sumOf { it.cacheRead.coerceAtLeast(0L) }
        val cacheWrite = projectTotals?.cacheWrite?.coerceAtLeast(0L)
            ?: windowDays.sumOf { it.cacheWrite.coerceAtLeast(0L) }
        val output = projectTotals?.output?.coerceAtLeast(0L)
            ?: windowDays.sumOf { it.output.coerceAtLeast(0L) }
        val total = (input + cacheRead + cacheWrite + output).coerceAtLeast(0L)
        val requests = projectTotals?.requests?.coerceAtLeast(0)
            ?: windowDays.sumOf { it.requests.coerceAtLeast(0) }
        val cacheHitOrNull = computeCacheHitPercent(input, cacheWrite, cacheRead)
        val cacheHit = cacheHitOrNull ?: 0
        val peak = windowDays.maxOfOrNull { it.total.coerceAtLeast(0L) } ?: 0L
        val visibleWindow = if (windowDays.size > MAX_VISIBLE_CHART_DAYS) {
            windowDays.takeLast(MAX_VISIBLE_CHART_DAYS)
        } else {
            windowDays
        }
        val displayedPeak = visibleWindow.maxOfOrNull { it.total.coerceAtLeast(0L) } ?: 0L

        val bars = windowDays.map { day ->
            val dayTotal = day.total.coerceAtLeast(0L)
            val denom = if (windowDays.size > MAX_VISIBLE_CHART_DAYS) displayedPeak else peak
            val frac = if (denom > 0L) (dayTotal.toFloat() / denom.toFloat()).coerceIn(0f, 1f) else 0f
            UsageDayBar(
                date = day.date,
                shortLabel = day.date.takeLast(5).ifBlank { day.date },
                totalTokens = dayTotal,
                requests = day.requests.coerceAtLeast(0),
                fraction = frac,
            )
        }

        val hourly = usage.hourlyUsage
        val machineRaw = hourly?.machines.orEmpty().filter { it.total > 0L }.sortedByDescending { it.total }
        val machineDenom = machineRaw.sumOf { it.total.coerceAtLeast(0L) }.coerceAtLeast(1L)
        val machineShares = machineRaw.map { m ->
            val t = m.total.coerceAtLeast(0L)
            val frac = (t.toFloat() / machineDenom.toFloat()).coerceIn(0f, 1f)
            UsageShareBar(
                key = m.id.ifBlank { m.name },
                label = m.name.ifBlank { m.id },
                totalTokens = t,
                requests = m.requests.coerceAtLeast(0),
                fraction = frac,
                percent = (frac * 100f).roundToInt().coerceIn(0, 100),
            )
        }

        val agentRaw = hourly?.agents.orEmpty().filter { it.total > 0L }.sortedByDescending { it.total }
        val agentDenom = agentRaw.sumOf { it.total.coerceAtLeast(0L) }.coerceAtLeast(1L)
        val agentShares = agentRaw.map { a ->
            val t = a.total.coerceAtLeast(0L)
            val frac = (t.toFloat() / agentDenom.toFloat()).coerceIn(0f, 1f)
            val isHistorical = a.agent.isBlank()
            UsageShareBar(
                key = if (isHistorical) AGENT_HISTORICAL_KIND else a.agent,
                label = a.agent,
                totalTokens = t,
                requests = a.requests.coerceAtLeast(0),
                fraction = frac,
                percent = (frac * 100f).roundToInt().coerceIn(0, 100),
                specialKind = if (isHistorical) AGENT_HISTORICAL_KIND else null,
            )
        }

        val projectsRaw: List<UsageProject> = selectedProjectRange?.projects.orEmpty()
            .filter { it.tokens.total > 0L }
            .sortedByDescending { it.tokens.total }
        val projectDenom = selectedProjectRange?.total?.total?.takeIf { it > 0L }
            ?: projectsRaw.sumOf { it.tokens.total.coerceAtLeast(0L) }.coerceAtLeast(1L)
        val projectShares = projectsRaw.map { p ->
            val t = p.tokens.total.coerceAtLeast(0L)
            val shareFrac = if (p.share > 0.0 && p.share.isFinite()) {
                p.share.toFloat().coerceIn(0f, 1f)
            } else {
                (t.toFloat() / projectDenom.toFloat()).coerceIn(0f, 1f)
            }
            val cleanName = p.name.trim()
            val specialKind = if (cleanName.isEmpty()) {
                p.kind.trim().lowercase().ifEmpty { p.key.trim().lowercase() }
            } else {
                null
            }
            UsageShareBar(
                key = p.key.ifBlank { cleanName.ifBlank { p.kind } },
                label = cleanName.ifEmpty { p.key },
                totalTokens = t,
                requests = p.tokens.requests.coerceAtLeast(0),
                fraction = shareFrac,
                percent = (shareFrac * 100f).roundToInt().coerceIn(0, 100),
                subtitle = p.group.takeIf { it.isNotBlank() && it != "unknown" },
                specialKind = specialKind,
            )
        }

        val hasData = usage.todayTokens > 0L ||
            usage.last7DaysTokens > 0L ||
            usage.last30DaysTokens > 0L ||
            usage.todayRequests > 0 ||
            requests30d > 0 ||
            total > 0L ||
            machineShares.isNotEmpty() ||
            agentShares.isNotEmpty() ||
            projectShares.isNotEmpty()

        return UsageRangeViewModel(
            totalTokens = total,
            totalRequests = requests,
            inputTokens = input,
            cacheReadTokens = cacheRead,
            cacheWriteTokens = cacheWrite,
            outputTokens = output,
            cacheHitPercent = cacheHit,
            cacheHitPercentOrNull = cacheHitOrNull,
            cacheHitPercent7d = cacheHit7d,
            requests30d = requests30d,
            peakDayTokens = peak,
            displayedPeakDayTokens = displayedPeak,
            hasData = hasData,
            projectWindowDays = selectedProjectRange?.days ?: 0,
            dailyBars = bars,
            machineShares = machineShares,
            agentShares = agentShares,
            projectShares = projectShares,
        )
    }

    fun isExtensionActive(extension: HubExtension): Boolean {
        val status = extension.status.trim().lowercase()
        if (status == "running" || status == "starting") return true
        if (status.isNotEmpty()) return false
        return extension.enabled == true
    }

    fun extensionStatusTone(status: String): ExtensionStatusTone = when (status.trim().lowercase()) {
        "running", "starting" -> ExtensionStatusTone.Healthy
        "needs_setup", "incompatible" -> ExtensionStatusTone.Warning
        "error" -> ExtensionStatusTone.Danger
        else -> ExtensionStatusTone.Muted
    }

    private fun extensionStatusRank(status: String): Int = when (status.trim().lowercase()) {
        "error" -> 0
        "needs_setup" -> 1
        "incompatible" -> 2
        "running" -> 3
        "starting" -> 4
        "stopped" -> 5
        "disabled" -> 6
        else -> 7
    }

    fun filterExtensions(
        extensions: List<HubExtension>,
        filter: ExtensionsWorkbenchFilter,
    ): List<HubExtension> {
        val filtered = when (filter) {
            ExtensionsWorkbenchFilter.All -> extensions
            ExtensionsWorkbenchFilter.Active -> extensions.filter(::isExtensionActive)
            ExtensionsWorkbenchFilter.Inactive -> extensions.filterNot(::isExtensionActive)
        }
        return filtered.sortedWith(
            compareBy<HubExtension>(
                { extensionStatusRank(it.status) },
                { it.name.ifBlank { it.id }.lowercase() },
            ),
        )
    }
}

@Composable
internal fun SpatialTokenUsageWorkbench(
    usage: TokenUsageSummary,
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    var range by rememberSaveable { mutableStateOf(UsageWorkbenchRange.Days7) }
    val model = remember(usage, range) { SpatialUsageExtensionsModel.summarizeUsage(usage, range) }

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
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_usage_range_7d) to (range == UsageWorkbenchRange.Days7),
                    stringResource(R.string.spacepro_usage_range_30d) to (range == UsageWorkbenchRange.Days30),
                    stringResource(R.string.spacepro_usage_range_projects) to (range == UsageWorkbenchRange.Projects),
                ),
                onSelectIndex = { idx ->
                    range = when (idx) {
                        0 -> UsageWorkbenchRange.Days7
                        1 -> UsageWorkbenchRange.Days30
                        else -> UsageWorkbenchRange.Projects
                    }
                },
            )
        }

        if (!model.hasData) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_usage_empty))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 72.dp),
        ) {
            item(key = "usage_kpis") {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    UsageKpiCard(
                        label = stringResource(R.string.spacepro_usage_kpi_today),
                        value = formatCompactTokens(usage.todayTokens),
                        meta = stringResource(R.string.spacepro_usage_requests_count, usage.todayRequests),
                        accent = palette.accent,
                        modifier = Modifier.weight(1f),
                    )
                    UsageKpiCard(
                        label = stringResource(R.string.spacepro_usage_kpi_7d),
                        value = formatCompactTokens(usage.last7DaysTokens),
                        meta = model.cacheHitPercent7d?.let { pct ->
                            stringResource(R.string.spacepro_usage_cache_hit, pct)
                        } ?: stringResource(R.string.spacepro_usage_cache_hit_unavailable),
                        accent = palette.unreadText,
                        modifier = Modifier.weight(1f),
                    )
                    UsageKpiCard(
                        label = stringResource(R.string.spacepro_usage_kpi_30d),
                        value = formatCompactTokens(usage.last30DaysTokens),
                        meta = stringResource(R.string.spacepro_usage_requests_count, model.requests30d),
                        accent = palette.workingText,
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            if (range != UsageWorkbenchRange.Projects && model.dailyBars.isNotEmpty()) {
                item(key = "usage_daily_chart") {
                    UsageDailyTrendCard(
                        bars = model.dailyBars,
                        peakTokens = model.displayedPeakDayTokens,
                    )
                }
            }

            if (model.totalTokens > 0L) {
                item(key = "usage_kind_split") {
                    UsageTokenKindsCard(model = model)
                }
            }

            if (range == UsageWorkbenchRange.Projects) {
                if (model.projectShares.isEmpty()) {
                    item(key = "usage_projects_empty") {
                        WorkbenchEmptyCard(message = stringResource(R.string.spacepro_usage_projects_empty))
                    }
                } else {
                    item(key = "usage_projects_card") {
                        val projectTitle = when (model.projectWindowDays) {
                            7 -> "${stringResource(R.string.spacepro_usage_by_project)} · ${stringResource(R.string.spacepro_usage_range_7d)}"
                            30 -> "${stringResource(R.string.spacepro_usage_by_project)} · ${stringResource(R.string.spacepro_usage_range_30d)}"
                            else -> stringResource(R.string.spacepro_usage_by_project)
                        }
                        UsageShareListCard(
                            title = projectTitle,
                            rows = model.projectShares,
                            barColor = palette.accent,
                        )
                    }
                }
            } else {
                if (model.machineShares.isNotEmpty()) {
                    item(key = "usage_machines_card") {
                        val suffix = if (range == UsageWorkbenchRange.Days30) {
                            " · ${stringResource(R.string.spacepro_usage_range_7d)}"
                        } else {
                            ""
                        }
                        UsageShareListCard(
                            title = stringResource(R.string.spacepro_usage_by_computer) + suffix,
                            rows = model.machineShares,
                            barColor = palette.accent,
                        )
                    }
                }
                if (model.agentShares.isNotEmpty()) {
                    item(key = "usage_agents_card") {
                        val suffix = if (range == UsageWorkbenchRange.Days30) {
                            " · ${stringResource(R.string.spacepro_usage_range_7d)}"
                        } else {
                            ""
                        }
                        UsageShareListCard(
                            title = stringResource(R.string.spacepro_usage_by_agent) + suffix,
                            rows = model.agentShares,
                            barColor = palette.unreadDot,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun UsageKpiCard(
    label: String,
    value: String,
    meta: String,
    accent: Color,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = modifier
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 18.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            maxLines = 1,
        )
        Text(
            text = value,
            style = spatialTitleStyle(),
            color = accent,
            maxLines = 1,
        )
        Text(
            text = meta,
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun UsageDailyTrendCard(
    bars: List<UsageDayBar>,
    peakTokens: Long,
) {
    val palette = LocalSpatialPalette.current
    val displayBars = if (bars.size > 14) bars.takeLast(14) else bars
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_usage_daily_trend),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                modifier = Modifier.weight(1f),
            )
            Text(
                text = stringResource(R.string.spacepro_usage_peak_day, formatCompactTokens(peakTokens)),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 1,
            )
        }
        Row(
            modifier = Modifier.fillMaxWidth().height(112.dp),
            horizontalArrangement = Arrangement.spacedBy(6.dp),
            verticalAlignment = Alignment.Bottom,
        ) {
            displayBars.forEach { bar ->
                Box(
                    modifier = Modifier
                        .weight(1f)
                        .fillMaxHeight()
                        .clip(RoundedCornerShape(6.dp))
                        .background(palette.controlFill.copy(alpha = 0.45f)),
                    contentAlignment = Alignment.BottomCenter,
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .fillMaxHeight(bar.fraction.coerceAtLeast(0.06f))
                            .clip(RoundedCornerShape(6.dp))
                            .background(palette.accent),
                    )
                }
            }
        }
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = displayBars.firstOrNull()?.shortLabel.orEmpty(),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
            )
            Text(
                text = displayBars.lastOrNull()?.shortLabel.orEmpty(),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelTertiary,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun UsageTokenKindsCard(model: UsageRangeViewModel) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_usage_token_breakdown),
            style = spatialSubtitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            WorkbenchTag(
                label = stringResource(R.string.spacepro_usage_kind_input, formatCompactTokens(model.inputTokens)),
                accent = palette.accent,
            )
            WorkbenchTag(
                label = stringResource(R.string.spacepro_usage_kind_cache_read, formatCompactTokens(model.cacheReadTokens)),
                accent = palette.unreadText,
            )
            WorkbenchTag(
                label = stringResource(R.string.spacepro_usage_kind_cache_write, formatCompactTokens(model.cacheWriteTokens)),
                accent = palette.workingText,
            )
            WorkbenchTag(
                label = stringResource(R.string.spacepro_usage_kind_output, formatCompactTokens(model.outputTokens)),
                accent = palette.primaryInk,
            )
        }
    }
}

@Composable
private fun UsageShareListCard(
    title: String,
    rows: List<UsageShareBar>,
    barColor: Color,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text(
            text = title,
            style = spatialSubtitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
        )
        rows.forEach { row ->
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    val resolvedLabel = when (row.specialKind) {
                        SpatialUsageExtensionsModel.AGENT_HISTORICAL_KIND ->
                            stringResource(R.string.spacepro_usage_agent_historical)
                        "home" -> stringResource(R.string.spacepro_usage_project_home)
                        "temp", "tmp", "temporary" -> stringResource(R.string.spacepro_usage_project_temporary)
                        "assistant" -> stringResource(R.string.spacepro_usage_project_assistant)
                        "unknown" -> stringResource(R.string.spacepro_usage_project_unknown)
                        else -> row.label
                    }
                    Text(
                        text = resolvedLabel,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    if (!row.subtitle.isNullOrBlank()) {
                        Text(
                            text = row.subtitle,
                            style = spatialMetaStyle(),
                            color = PicoTheme.colorScheme.labelTertiary,
                            maxLines = 1,
                        )
                    }
                    Text(
                        text = "${formatCompactTokens(row.totalTokens)} · ${row.percent}%",
                        style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = PicoTheme.colorScheme.labelSecondary,
                        maxLines = 1,
                    )
                }
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(8.dp)
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.controlFill),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth(row.fraction.coerceAtLeast(0.03f))
                            .height(8.dp)
                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                            .background(barColor),
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialExtensionsWorkbench(
    extensions: List<HubExtension>,
    subscriptions: List<SubscriptionSummaryLine>,
    extensionsState: SpatialExtensionsState = SpatialExtensionsState(),
    marketsState: SpatialExtensionMarketsState = SpatialExtensionMarketsState(),
    canInstall: Boolean = false,
    marketsEnabled: Boolean = false,
    machines: List<Machine> = emptyList(),
    hubFeatures: Set<String> = emptySet(),
    callbacks: ExtensionsWorkbenchCallbacks = ExtensionsWorkbenchCallbacks(),
    marketsCallbacks: ExtensionMarketsCallbacks = ExtensionMarketsCallbacks(),
    badge: String?,
    loading: Boolean,
    canOpenWeb: Boolean,
    onRefresh: () -> Unit,
    onOpenWebView: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    var filter by rememberSaveable { mutableStateOf(ExtensionsWorkbenchFilter.All) }
    val visible = remember(extensions, filter) { SpatialUsageExtensionsModel.filterExtensions(extensions, filter) }
    val activeCount = remember(extensions) { extensions.count(SpatialUsageExtensionsModel::isExtensionActive) }
    val showMarketTab = marketsEnabled && marketsState.activeTab == SpatialExtensionsTab.Market

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (extensionsState.selectedExtensionId != null) {
            SpatialExtensionDetailPane(
                extensionId = extensionsState.selectedExtensionId,
                extensionsState = extensionsState,
                machines = machines,
                hubFeatures = hubFeatures,
                callbacks = callbacks,
                marketsState = marketsState,
                canInstall = canInstall,
                marketsCallbacks = marketsCallbacks,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            return
        }

        if (marketsEnabled) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_mkt_tab_installed, extensions.size),
                    onClick = { marketsCallbacks.onSelectTab(SpatialExtensionsTab.Installed) },
                    tone = if (!showMarketTab) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = !showMarketTab,
                )
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_mkt_tab_market),
                    onClick = { marketsCallbacks.onSelectTab(SpatialExtensionsTab.Market) },
                    tone = if (showMarketTab) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = showMarketTab,
                )
            }
        }

        if (showMarketTab) {
            SpatialExtensionMarketPane(
                marketsState = marketsState,
                canInstall = canInstall,
                callbacks = marketsCallbacks,
                modifier = Modifier.weight(1f).fillMaxWidth(),
            )
            return
        }

        WorkbenchActionToolbar(
            badge = badge,
            loading = loading || extensionsState.detailLoading,
            canOpenWeb = canOpenWeb,
            onRefresh = {
                onRefresh()
                callbacks.onRefreshGlobalAutoUpgrades()
            },
            onOpenWebView = onOpenWebView,
        ) {
            WorkbenchFilterRow(
                labels = listOf(
                    stringResource(R.string.spacepro_extensions_filter_all) to (filter == ExtensionsWorkbenchFilter.All),
                    stringResource(R.string.spacepro_extensions_filter_active) to (filter == ExtensionsWorkbenchFilter.Active),
                    stringResource(R.string.spacepro_extensions_filter_inactive) to (filter == ExtensionsWorkbenchFilter.Inactive),
                ),
                onSelectIndex = { idx ->
                    filter = when (idx) {
                        0 -> ExtensionsWorkbenchFilter.All
                        1 -> ExtensionsWorkbenchFilter.Active
                        else -> ExtensionsWorkbenchFilter.Inactive
                    }
                },
            )
        }

        extensionsState.feedback?.let { fb ->
            SpatialExtensionFeedbackBanner(
                feedback = fb,
                onDismiss = callbacks.onDismissFeedback,
            )
        }

        marketsState.feedback?.let { fb ->
            SpatialMarketFeedbackBanner(
                feedback = fb,
                onDismiss = marketsCallbacks.onDismissFeedback,
            )
        }

        marketsState.partialUninstall?.let { report ->
            SpatialPartialUninstallCard(
                report = report,
                onDismiss = marketsCallbacks.onDismissPartialUninstall,
            )
        }

        marketsState.removalWarnings?.let { notice ->
            SpatialRemovalWarningsCard(
                notice = notice,
                onDismiss = marketsCallbacks.onDismissRemovalWarnings,
            )
        }

        if (extensionsState.globalAutoUpgradesSupported && extensionsState.globalAutoUpgrades != null) {
            SpatialGlobalAutoUpgradesCard(
                enabled = extensionsState.globalAutoUpgrades,
                toggling = extensionsState.togglingGlobalAutoUpgrades,
                onToggle = callbacks.onSetGlobalAutoUpgrades,
            )
        }

        if (extensions.isEmpty()) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_extensions_empty))
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 140.dp),
        ) {
            item(key = "extensions_summary") {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_extensions_summary_active, activeCount, extensions.size),
                        accent = palette.unreadText,
                    )
                    val totalSubCounts = remember(subscriptions) { subscriptions.subscriptionCounts { true } }
                    if (totalSubCounts != null) {
                        val (activeSubs, failingSubs) = totalSubCounts
                        WorkbenchTag(
                            label = if (failingSubs > 0) {
                                stringResource(R.string.spacepro_extensions_subs_failing, activeSubs, failingSubs)
                            } else {
                                stringResource(R.string.spacepro_extensions_subs_active, activeSubs)
                            },
                            accent = if (failingSubs > 0) palette.dangerAccent else palette.accent,
                        )
                    }
                }
            }

            if (visible.isEmpty()) {
                item(key = "extensions_filter_empty") {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_extensions_filter_empty))
                }
            } else {
                items(visible, key = { it.id.ifBlank { it.name } }) { ext ->
                    val extId = ext.id.ifBlank { ext.name }
                    val openDetail: () -> Unit = { callbacks.onOpenExtension(extId) }
                    val tone = SpatialUsageExtensionsModel.extensionStatusTone(ext.status)
                    val statusDot = when (tone) {
                        ExtensionStatusTone.Healthy -> palette.unreadDot
                        ExtensionStatusTone.Warning -> palette.workingDot
                        ExtensionStatusTone.Danger -> palette.dangerAccent
                        ExtensionStatusTone.Muted -> palette.tertiaryInk
                    }
                    val statusInk = when (tone) {
                        ExtensionStatusTone.Healthy -> palette.unreadText
                        ExtensionStatusTone.Warning -> palette.workingText
                        ExtensionStatusTone.Danger -> palette.dangerAccent
                        ExtensionStatusTone.Muted -> PicoTheme.colorScheme.labelTertiary
                    }
                    val extSubCounts = remember(subscriptions, ext.id) {
                        subscriptions.subscriptionCounts { it.extension == ext.id }
                    }

                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .defaultMinSize(minHeight = SpatialTokens.HitMin)
                            .readingSurface(fill = palette.readingInset)
                            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
                            .spatialControlFocus(SpatialTokens.CardRadius)
                            .then(if (!palette.isDark) Modifier.spatialHoverEffect() else Modifier)
                            .clickable(role = Role.Button, onClick = openDetail)
                            .padding(horizontal = 20.dp, vertical = 16.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            StatusDot(color = statusDot, size = 10.dp)
                            Text(
                                text = ext.name.ifBlank { ext.id },
                                style = spatialSubtitleStyle(),
                                color = PicoTheme.colorScheme.labelPrimary,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            Text(
                                text = extensionStatusLabel(ext.status),
                                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                                color = statusInk,
                                maxLines = 1,
                            )
                        }

                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (ext.kind.isNotBlank()) {
                                WorkbenchTag(label = extensionKindLabel(ext.kind), accent = palette.accent)
                            }
                            if (!ext.version.isNullOrBlank()) {
                                WorkbenchTag(label = "v${ext.version}", accent = PicoTheme.colorScheme.labelSecondary)
                            }
                            ext.upgrade?.takeIf { it.to.isNotBlank() && it.state != "incompatible" }?.let { up ->
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_mkt_upgrade_badge, up.to),
                                    accent = palette.accent,
                                )
                            }
                            if (!ext.source.isNullOrBlank()) {
                                WorkbenchTag(label = extensionSourceLabel(ext.source!!), accent = PicoTheme.colorScheme.labelTertiary)
                            }
                            ext.nodeStatus?.takeIf { it.total > 0 }?.let { ns ->
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_extensions_nodes_running, ns.running, ns.total),
                                    accent = if (ns.abnormal > 0) palette.workingText else palette.unreadText,
                                )
                            }
                            if (extSubCounts != null) {
                                val (subOn, subFail) = extSubCounts
                                WorkbenchTag(
                                    label = if (subFail > 0) {
                                        stringResource(R.string.spacepro_extensions_subs_failing, subOn, subFail)
                                    } else {
                                        stringResource(R.string.spacepro_extensions_subs_active, subOn)
                                    },
                                    accent = if (subFail > 0) palette.dangerAccent else palette.accent,
                                )
                            }
                        }

                        if (!ext.description.isNullOrBlank()) {
                            Text(
                                text = ext.description!!,
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }

                        if (!ext.error.isNullOrBlank()) {
                            Text(
                                text = ext.error!!,
                                style = spatialMetaStyle(),
                                color = palette.dangerAccent,
                                maxLines = 2,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun extensionStatusLabel(status: String): String = stringResource(
    when (status.trim().lowercase()) {
        "running" -> R.string.spacepro_extensions_status_running
        "starting" -> R.string.spacepro_extensions_status_starting
        "needs_setup" -> R.string.spacepro_extensions_status_needs_setup
        "incompatible" -> R.string.spacepro_extensions_status_incompatible
        "error" -> R.string.spacepro_extensions_status_error
        "stopped" -> R.string.spacepro_extensions_status_stopped
        "disabled" -> R.string.spacepro_extensions_status_disabled
        else -> R.string.spacepro_state_unknown
    },
)

@Composable
internal fun extensionKindLabel(kind: String): String = when (kind.trim().lowercase()) {
    "connectors", "connector" -> stringResource(R.string.spacepro_extensions_kind_connectors)
    "voice" -> stringResource(R.string.spacepro_extensions_kind_voice)
    "knowledge" -> stringResource(R.string.spacepro_extensions_kind_knowledge)
    "tools", "tool" -> stringResource(R.string.spacepro_extensions_kind_tools)
    "channels", "channel" -> stringResource(R.string.spacepro_extensions_kind_channels)
    "models", "model" -> stringResource(R.string.spacepro_extensions_kind_models)
    else -> kind
}

@Composable
internal fun extensionSourceLabel(source: String): String = when (source.trim().lowercase()) {
    "builtin", "built-in", "built_in" -> stringResource(R.string.spacepro_extensions_source_builtin)
    "installed" -> stringResource(R.string.spacepro_extensions_source_installed)
    "local" -> stringResource(R.string.spacepro_extensions_source_local)
    "market", "marketplace" -> stringResource(R.string.spacepro_extensions_source_market)
    else -> source
}
