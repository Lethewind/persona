package persona.core.designsystem

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.LocalTextStyle
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.clipRect
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import kotlin.math.roundToInt

// The per-account subscription bars (#13173, docs/server/usage-windows.md): a window's bar with the tick for how far through the window
// time is and, when the hub says one, its protection line; and the reset chart of a card. Pure drawing; the numbers and the geometry
// come from core/domain's usage/UsageGroups.kt.

// Structural chart sizes use non-density-shrinking tokens so Compact density never collapses text-bearing geometry.
private val ChartNameMinWidth: Dp = Tokens.Space.Standard.xxl * 2 + Tokens.Space.Standard.s
private val ChartNameMaxWidth: Dp = Tokens.Size.box150
private val ChartNameEndGap: Dp = Tokens.Space.Standard.xs
private val ChartNameMeasureBuffer: Dp = Tokens.Space.Standard.s
private val ChartRowMinHeight: Dp = Tokens.Space.Standard.xxl + Tokens.Space.Standard.xs
private val ChartAxisMinHeight: Dp = Tokens.Space.Standard.l
private val ChartTickMinGap: Dp = Tokens.Space.Standard.sm
private val ChartDotSize: Dp = Tokens.Space.Standard.s
private val ChartFiveBarHeight: Dp = Tokens.Space.Standard.sm
private val ChartWeekBarHeight: Dp = Tokens.Size.dotL
private val ChartLabelGap: Dp = Tokens.Space.Standard.xs
private val ChartInsidePillHorizontalPadding: Dp = Tokens.Space.Standard.xs
private const val ChartNameMaxShare: Float = 0.36f
private const val ChartInsideLabelThreshold: Float = 0.8f

/**
 * A window's protection line (#13173): [fraction] 0 to 1 along the bar, and the flag's words ("Protect 98%").
 * [hatchStart] chooses which side the hatched protected zone lies on: false (the historical used scale) hatches
 * `[fraction, 1]` on the right and anchors the flag at the notch; true (the remaining scale) hatches `[0, fraction]`
 * on the left as the reserve zone, with the flag anchored to the matching edge or centred on the notch (web Meter).
 */
data class JProtectLine(val fraction: Float, val label: String, val hatchStart: Boolean = false)

/** Clamp a unit fraction to 0..1; NaN becomes 0 so offset and width geometry never receives it. */
private fun Float.clampUnit(): Float = if (isNaN()) 0f else coerceIn(0f, 1f)

/**
 * A window's bar: [used] 0 to 1 and, with [elapsed], a tick where an even pace would be (the share of the window that has passed).
 * Use left of the tick is behind the pace. A [tone] turns the fill to that role's colour, as [JLinearProgress] does. With a [protect]
 * line: a thin caution notch at it with its flag above and a hatched zone on one side of it (the scheduler sends no more work there).
 * Without one nothing more is drawn.
 */
@Composable
fun JUsageBar(used: Float, modifier: Modifier = Modifier, elapsed: Float? = null, tone: Tone? = null, protect: JProtectLine? = null) {
    val palette = PersonaTheme.palette
    val caution = palette.tone(Tone.Caution)
    // External callers may pass NaN fractions; normalise every geometric input once before any offset or width math.
    val usedFraction = used.clampUnit()
    val elapsedFraction = elapsed?.clampUnit()
    val protectLine = protect?.let { it.copy(fraction = it.fraction.clampUnit()) }
    Column(modifier.fillMaxWidth().then(if (protectLine != null) Modifier.semantics(mergeDescendants = true) { contentDescription = protectLine.label } else Modifier)) {
        if (protectLine != null) {
            val at = protectLine.fraction
            BoxWithConstraints(Modifier.fillMaxWidth()) {
                if (protectLine.hatchStart) {
                    // Remaining scale: the reserve zone is on the left. Edge anchors hug the bar's sides; the middle is centred on
                    // the notch (the web Meter's flag alignment), so the label never runs past either edge.
                    val anchor = when {
                        at <= 0.18f -> Alignment.CenterStart
                        at >= 0.82f -> Alignment.CenterEnd
                        else -> Alignment.Center
                    }
                    val centreShift = maxWidth * (at - 0.5f)
                    Box(Modifier.fillMaxWidth().clearAndSetSemantics {}, contentAlignment = anchor) {
                        Text(
                            protectLine.label,
                            modifier = if (at > 0.18f && at < 0.82f) Modifier.offset(x = centreShift) else Modifier,
                            style = PersonaTheme.type.caption, color = caution.text, fontWeight = FontWeight.SemiBold, maxLines = 1, softWrap = false,
                        )
                    }
                } else {
                    // The flag ends at the notch, so it never runs off the bar's right edge.
                    Box(Modifier.width(maxWidth * at + Tokens.Space.xs).clearAndSetSemantics {}, contentAlignment = Alignment.CenterEnd) {
                        Text(protectLine.label, style = PersonaTheme.type.caption, color = caution.text, fontWeight = FontWeight.SemiBold, maxLines = 1, softWrap = false)
                    }
                }
            }
        }
        Box(Modifier.fillMaxWidth().height(Tokens.Size.dotXL), contentAlignment = Alignment.CenterStart) {
            JLinearProgress(usedFraction, tone = tone)
            BoxWithConstraints(Modifier.fillMaxWidth().height(Tokens.Size.dotXL)) {
                if (protectLine != null) {
                    val at = protectLine.fraction
                    if (protectLine.hatchStart) {
                        // The remaining reserve zone: from the left edge to the line.
                        Box(Modifier.width(maxWidth * at).height(Tokens.Space.xs).align(Alignment.CenterStart).hatched(caution.dot))
                    } else {
                        Box(Modifier.offset(x = maxWidth * at).width(maxWidth * (1f - at)).height(Tokens.Space.xs).align(Alignment.CenterStart).hatched(caution.dot))
                    }
                    Box(Modifier.offset(x = maxWidth * at - Tokens.Size.line).width(Tokens.Space.xxs).fillMaxHeight().clip(CircleShape).background(caution.dot))
                }
                if (elapsedFraction != null) Box(Modifier.offset(x = maxWidth * elapsedFraction - Tokens.Size.line).width(Tokens.Space.xxs).fillMaxHeight().clip(CircleShape).background(palette.ink2))
            }
        }
    }
}

/** Thin diagonal lines over the area: the zone past a protection line. */
private fun Modifier.hatched(color: Color): Modifier = drawBehind {
    val step = Tokens.Space.xs.toPx()
    val stroke = Tokens.Size.line.toPx()
    clipRect {
        var x = -size.height
        while (x < size.width) {
            drawLine(color.copy(alpha = 0.55f), Offset(x, size.height), Offset(x + size.height, 0f), stroke)
            x += step
        }
    }
}

/** One window's capsule on the [JResetChart]: it ends at [endFraction] of the axis (0 is now, 1 the far end) and says [label] there. */
data class JResetBarSpec(val endFraction: Float, val label: String)

/** An account's row on the [JResetChart]: [name] and [sub] (the plan), its 5-hour and weekly capsule, whichever it has. */
data class JResetChartRowSpec(val name: String, val sub: String, val five: JResetBarSpec?, val week: JResetBarSpec?)

/** A label on the axis, centred at [fraction] (the first one, "now", starts at the left edge and the last ends at the right one). */
data class JResetChartTick(val fraction: Float, val label: String)

/** What a legend entry's swatch looks like. */
enum class JResetLegendKind { FiveHour, Week, Now, Protect }

/** Measured width and axis fraction of one tick label on [JResetChart]. */
internal data class ResetTickMeasure(val fraction: Float, val widthPx: Int)

/** Selected axis tick index and pixel bounds on [JResetChart]. */
internal data class ResetTickPlacement(val index: Int, val leftPx: Int, val widthPx: Int)

/** Horizontal geometry for one capsule bar, hollow end dot, and duration label inside the plot area. */
internal data class ResetCapsuleLabelPlacement(
    val inside: Boolean,
    val leftPx: Int,
    val maxWidthPx: Int,
    val dotLeftPx: Int,
    val barWidthPx: Int,
)

/**
 * Computes the shared left account-name column width in pixels: expands for short account names at larger font scales
 * while staying within [maxShare] of [totalWidthPx] and [maxWidthPx] so the reset timeline plot keeps most of the width.
 */
internal fun resetChartNameColumnWidthPx(
    totalWidthPx: Int,
    maxLabelWidthPx: Int,
    endGapPx: Int,
    minWidthPx: Int,
    maxWidthPx: Int,
    maxShare: Float = ChartNameMaxShare,
): Int {
    if (totalWidthPx <= 0) return 0
    val shareCap = (totalWidthPx * maxShare).roundToInt().coerceAtLeast(1)
    val upper = minOf(shareCap, maxWidthPx.coerceAtLeast(1))
    val floor = minOf(minWidthPx.coerceAtLeast(0), upper)
    val desired = maxLabelWidthPx.coerceAtLeast(0) + endGapPx.coerceAtLeast(0)
    return desired.coerceIn(floor, upper)
}

/**
 * Selects and positions non-overlapping axis ticks using measured pixel widths. Preserves the first ("now") and last
 * (far-end) anchors whenever they fit without colliding, and keeps interior ticks in order only when they leave at least
 * [minGapPx] from both adjacent kept ticks.
 */
internal fun planResetChartTicks(
    axisWidthPx: Int,
    ticks: List<ResetTickMeasure>,
    minGapPx: Int,
): List<ResetTickPlacement> {
    if (axisWidthPx <= 0 || ticks.isEmpty()) return emptyList()
    val gap = minGapPx.coerceAtLeast(0)
    val firstWidth = ticks.first().widthPx.coerceAtLeast(0)
    val out = mutableListOf(ResetTickPlacement(index = 0, leftPx = 0, widthPx = firstWidth))
    if (ticks.size == 1) return out

    val lastIndex = ticks.lastIndex
    val lastWidth = ticks[lastIndex].widthPx.coerceAtLeast(0)
    val lastLeft = (axisWidthPx - lastWidth).coerceAtLeast(0)
    val keepLast = lastLeft >= firstWidth + gap
    val rightBound = if (keepLast) lastLeft - gap else axisWidthPx

    var prevRight = firstWidth
    for (i in 1 until lastIndex) {
        val w = ticks[i].widthPx.coerceAtLeast(0)
        val centre = (axisWidthPx * ticks[i].fraction.coerceIn(0f, 1f)).roundToInt()
        val left = centre - w / 2
        val right = left + w
        if (left >= prevRight + gap && right <= rightBound) {
            out += ResetTickPlacement(index = i, leftPx = left, widthPx = w)
            prevRight = right
        }
    }
    if (keepLast) {
        out += ResetTickPlacement(index = lastIndex, leftPx = lastLeft, widthPx = lastWidth)
    }
    return out
}

/**
 * Computes bar width, hollow dot position, and whether the duration label sits outside (right of the dot) or inside
 * (left of the dot) so labels never overflow the plot edges at large font scales or narrow widths.
 */
internal fun planResetCapsuleLabel(
    plotWidthPx: Int,
    endFraction: Float,
    dotSizePx: Int,
    labelWidthPx: Int,
    labelGapPx: Int,
    insideExtraWidthPx: Int,
    insideThreshold: Float = ChartInsideLabelThreshold,
): ResetCapsuleLabelPlacement {
    if (plotWidthPx <= 0) return ResetCapsuleLabelPlacement(false, 0, 0, 0, 0)
    val end = endFraction.coerceIn(0f, 1f)
    val dot = dotSizePx.coerceIn(0, plotWidthPx)
    val endPx = (plotWidthPx * end).roundToInt()
    val dotLeft = (endPx - dot / 2).coerceIn(0, (plotWidthPx - dot).coerceAtLeast(0))
    val dotRight = dotLeft + dot
    val barWidth = (dotLeft + dot / 2).coerceIn(0, plotWidthPx)

    val outsideLeft = (dotRight + labelGapPx).coerceAtMost(plotWidthPx)
    val outsideAvail = (plotWidthPx - outsideLeft).coerceAtLeast(0)
    val insideRight = (dotLeft - labelGapPx).coerceAtLeast(0)
    val insideAvail = insideRight
    val insideNeeded = labelWidthPx.coerceAtLeast(0) + insideExtraWidthPx.coerceAtLeast(0)

    val outsideFits = labelWidthPx <= outsideAvail
    val insideFits = insideNeeded <= insideAvail
    val inside = when {
        end > insideThreshold -> insideFits || insideAvail >= outsideAvail
        outsideFits -> false
        insideFits -> true
        else -> insideAvail > outsideAvail
    }
    return if (inside) {
        val renderedWidth = insideNeeded.coerceAtMost(insideAvail)
        val left = (insideRight - renderedWidth).coerceAtLeast(0)
        ResetCapsuleLabelPlacement(
            inside = true,
            leftPx = left,
            maxWidthPx = insideAvail,
            dotLeftPx = dotLeft,
            barWidthPx = barWidth,
        )
    } else {
        ResetCapsuleLabelPlacement(
            inside = false,
            leftPx = outsideLeft,
            maxWidthPx = outsideAvail,
            dotLeftPx = dotLeft,
            barWidthPx = barWidth,
        )
    }
}

/**
 * The reset chart of a card (#13173): one shared axis ([ticks], now at the left), a row per account in the order of the list above it,
 * each with a teal 5-hour capsule over a blue weekly one running from now to where that window resets, a hollow dot at the end and the
 * time left; a label whose capsule ends near the right edge or would overflow sits inside it in white. [description] is what a screen
 * reader says for the whole chart; the rows read as one. The look is the owner-approved design of #13173.
 */
@OptIn(androidx.compose.foundation.layout.ExperimentalLayoutApi::class)
@Composable
fun JResetChart(
    rows: List<JResetChartRowSpec>,
    ticks: List<JResetChartTick>,
    legend: List<Pair<JResetLegendKind, String>>,
    description: String,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val density = LocalDensity.current
    val textMeasurer = rememberTextMeasurer()
    val captionStyle = LocalTextStyle.current.merge(PersonaTheme.type.caption)
    val labelStyle = remember(captionStyle) { captionStyle.copy(fontWeight = FontWeight.SemiBold) }
    val maxNameLabelWidthPx = remember(rows, captionStyle, textMeasurer) {
        rows.maxOfOrNull { row ->
            val nameW = textMeasurer.measure(row.name, captionStyle, maxLines = 1, softWrap = false).size.width
            val subW = if (row.sub.isNotEmpty()) textMeasurer.measure(row.sub, captionStyle, maxLines = 1, softWrap = false).size.width else 0
            maxOf(nameW, subW)
        } ?: 0
    }
    val captionLineHeightPx = remember(labelStyle, textMeasurer) {
        textMeasurer.measure("0", labelStyle, maxLines = 1, softWrap = false).size.height
    }
    val minLaneHeight = with(density) {
        maxOf(ChartWeekBarHeight.roundToPx(), ChartDotSize.roundToPx(), captionLineHeightPx).toDp()
    }

    BoxWithConstraints(modifier.fillMaxWidth().semantics(mergeDescendants = true) { contentDescription = description }) {
        val totalWidthPx = constraints.maxWidth
        val nameColumnWidthPx = with(density) {
            resetChartNameColumnWidthPx(
                totalWidthPx = totalWidthPx,
                maxLabelWidthPx = maxNameLabelWidthPx,
                endGapPx = ChartNameMeasureBuffer.roundToPx(),
                minWidthPx = ChartNameMinWidth.roundToPx(),
                maxWidthPx = ChartNameMaxWidth.roundToPx(),
            )
        }
        val nameColumnWidth = with(density) { nameColumnWidthPx.toDp() }
        val plotWidthPx = (totalWidthPx - nameColumnWidthPx).coerceAtLeast(0)

        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            Row(Modifier.fillMaxWidth().clearAndSetSemantics {}) {
                Spacer(Modifier.width(nameColumnWidth))
                ResetChartAxis(ticks = ticks, captionStyle = captionStyle, modifier = Modifier.weight(1f))
            }
            rows.forEachIndexed { index, row ->
                ChartRow(
                    row = row,
                    ticks = ticks,
                    banded = index % 2 == 1,
                    nameColumnWidth = nameColumnWidth,
                    plotWidthPx = plotWidthPx,
                    minLaneHeight = minLaneHeight,
                    labelStyle = labelStyle,
                    textMeasurer = textMeasurer,
                )
            }
            FlowRow(Modifier.fillMaxWidth().clearAndSetSemantics {}, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.m), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                for ((kind, text) in legend) Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    Box(Modifier.size(Tokens.Space.Standard.s, Tokens.Size.bar).clip(CircleShape).background(legendColor(kind)))
                    Text(text, style = PersonaTheme.type.caption, color = palette.ink3)
                }
            }
        }
    }
}

@Composable
private fun ResetChartAxis(ticks: List<JResetChartTick>, captionStyle: TextStyle, modifier: Modifier = Modifier) {
    val palette = PersonaTheme.palette
    Layout(
        modifier = modifier,
        content = {
            ticks.forEachIndexed { i, t ->
                val first = i == 0
                Text(
                    text = t.label,
                    style = captionStyle,
                    color = if (first) palette.ink else palette.ink3,
                    fontWeight = if (first) FontWeight.SemiBold else null,
                    maxLines = 1,
                    softWrap = false,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        },
    ) { measurables, constraints ->
        val axisWidth = constraints.maxWidth
        val childConstraints = Constraints(minWidth = 0, maxWidth = axisWidth, minHeight = 0, maxHeight = Constraints.Infinity)
        val placeables = measurables.map { it.measure(childConstraints) }
        val measures = ticks.mapIndexed { i, t -> ResetTickMeasure(t.fraction, placeables[i].width) }
        val placements = planResetChartTicks(axisWidth, measures, ChartTickMinGap.roundToPx())
        val height = maxOf(
            ChartAxisMinHeight.roundToPx(),
            placements.maxOfOrNull { placeables[it.index].height } ?: 0,
        )
        layout(axisWidth, height) {
            for (p in placements) {
                val child = placeables[p.index]
                child.placeRelative(p.leftPx, (height - child.height) / 2)
            }
        }
    }
}

@Composable
private fun legendColor(kind: JResetLegendKind): Color = when (kind) {
    JResetLegendKind.FiveHour -> PersonaTheme.palette.hue(JHue.Teal).dot
    JResetLegendKind.Week -> PersonaTheme.palette.hue(JHue.Blue).dot
    JResetLegendKind.Now -> PersonaTheme.palette.ink
    JResetLegendKind.Protect -> PersonaTheme.palette.tone(Tone.Caution).dot
}

@Composable
private fun ChartRow(
    row: JResetChartRowSpec,
    ticks: List<JResetChartTick>,
    banded: Boolean,
    nameColumnWidth: Dp,
    plotWidthPx: Int,
    minLaneHeight: Dp,
    labelStyle: TextStyle,
    textMeasurer: androidx.compose.ui.text.TextMeasurer,
) {
    val palette = PersonaTheme.palette
    val grid = palette.line
    val ink = palette.ink
    Row(
        Modifier
            .fillMaxWidth()
            .height(IntrinsicSize.Min)
            .heightIn(min = ChartRowMinHeight)
            .then(if (banded) Modifier.background(palette.surfaceStrong.copy(alpha = 0.18f), RoundedCornerShape(Tokens.Radius.badge)) else Modifier),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(Modifier.width(nameColumnWidth).padding(end = ChartNameEndGap, top = Tokens.Space.xxs, bottom = Tokens.Space.xxs)) {
            Text(row.name, style = PersonaTheme.type.caption, color = palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (row.sub.isNotEmpty()) Text(row.sub, style = PersonaTheme.type.caption, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        Column(
            Modifier
                .weight(1f)
                .fillMaxHeight()
                .drawBehind {
                    // The grid at the axis' labels, then the "now" line over it at the left edge.
                    for (t in ticks.drop(1)) drawLine(grid, Offset(size.width * t.fraction, 0f), Offset(size.width * t.fraction, size.height), Tokens.Size.line.toPx())
                    drawLine(ink, Offset(Tokens.Size.line.toPx(), 0f), Offset(Tokens.Size.line.toPx(), size.height), Tokens.Space.Standard.xxs.toPx())
                }
                .padding(vertical = Tokens.Space.xxs),
            verticalArrangement = Arrangement.Center,
        ) {
            if (row.five != null) {
                Capsule(row.five, palette.hue(JHue.Teal), ChartFiveBarHeight, plotWidthPx, minLaneHeight, labelStyle, textMeasurer)
            } else {
                Spacer(Modifier.height(minLaneHeight))
            }
            if (row.week != null) {
                Capsule(row.week, palette.hue(JHue.Blue), ChartWeekBarHeight, plotWidthPx, minLaneHeight, labelStyle, textMeasurer)
            } else {
                Spacer(Modifier.height(minLaneHeight))
            }
        }
    }
}

/** A capsule fading in from now to its end: a hollow dot there and the time left, outside it or, when near the right edge, inside in white. */
@Composable
private fun Capsule(
    bar: JResetBarSpec,
    colors: StatusColors,
    barHeight: Dp,
    plotWidthPx: Int,
    minLaneHeight: Dp,
    labelStyle: TextStyle,
    textMeasurer: androidx.compose.ui.text.TextMeasurer,
) {
    val color = colors.dot
    val surface = PersonaTheme.palette.surface
    val density = LocalDensity.current
    val measuredLabelWidthPx = remember(bar.label, labelStyle, textMeasurer) {
        textMeasurer.measure(bar.label, labelStyle, maxLines = 1, softWrap = false).size.width
    }
    val placement = with(density) {
        planResetCapsuleLabel(
            plotWidthPx = plotWidthPx,
            endFraction = bar.endFraction,
            dotSizePx = ChartDotSize.roundToPx(),
            labelWidthPx = measuredLabelWidthPx,
            labelGapPx = ChartLabelGap.roundToPx(),
            insideExtraWidthPx = ChartInsidePillHorizontalPadding.roundToPx() * 2,
        )
    }
    Layout(
        modifier = Modifier.fillMaxWidth(),
        content = {
            Box(Modifier.clip(CircleShape).background(Brush.horizontalGradient(listOf(color.copy(alpha = 0f), color))))
            Box(Modifier.clip(CircleShape).background(surface).border(Tokens.Space.Standard.xxs, color, CircleShape))
            if (placement.inside) {
                Box(
                    Modifier
                        .background(color, CircleShape)
                        .padding(horizontal = ChartInsidePillHorizontalPadding),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = bar.label,
                        style = labelStyle,
                        color = colors.onDot,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            } else {
                Text(
                    text = bar.label,
                    style = labelStyle,
                    color = color,
                    maxLines = 1,
                    softWrap = false,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        },
    ) { measurables, constraints ->
        val width = if (constraints.hasBoundedWidth) constraints.maxWidth else plotWidthPx
        val dotPx = ChartDotSize.roundToPx()
        val barHeightPx = barHeight.roundToPx()
        val labelGapPx = ChartLabelGap.roundToPx()
        val activePlacement = if (width == plotWidthPx) {
            placement
        } else {
            planResetCapsuleLabel(
                plotWidthPx = width,
                endFraction = bar.endFraction,
                dotSizePx = dotPx,
                labelWidthPx = measuredLabelWidthPx,
                labelGapPx = labelGapPx,
                insideExtraWidthPx = ChartInsidePillHorizontalPadding.roundToPx() * 2,
            )
        }
        val barPlaceable = measurables[0].measure(Constraints.fixed(activePlacement.barWidthPx, barHeightPx))
        val dotPlaceable = measurables[1].measure(Constraints.fixed(dotPx.coerceAtMost(width), dotPx.coerceAtMost(width)))
        val labelPlaceable = measurables[2].measure(
            Constraints(minWidth = 0, maxWidth = activePlacement.maxWidthPx.coerceAtLeast(0), minHeight = 0, maxHeight = Constraints.Infinity),
        )
        val laneHeight = maxOf(minLaneHeight.roundToPx(), barPlaceable.height, dotPlaceable.height, labelPlaceable.height)
        layout(width, laneHeight) {
            barPlaceable.placeRelative(0, (laneHeight - barPlaceable.height) / 2)
            dotPlaceable.placeRelative(activePlacement.dotLeftPx, (laneHeight - dotPlaceable.height) / 2)
            val labelX = if (activePlacement.inside) {
                ((activePlacement.dotLeftPx - labelGapPx) - labelPlaceable.width).coerceAtLeast(0)
            } else {
                activePlacement.leftPx
            }
            labelPlaceable.placeRelative(labelX, (laneHeight - labelPlaceable.height) / 2)
        }
    }
}
