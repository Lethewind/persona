package persona.core.designsystem

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.draw.clip
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.unit.Dp
import persona.core.designsystem.icons.PhIcons

internal fun sidebarActionFill(palette: PersonaPalette): Color =
    if (palette.dark && palette.accent == Palettes.GlassDark.accent) Palettes.GlassLight.accent else palette.accent

@Composable
fun JSidebarNewChat(text: String, onClick: () -> Unit, modifier: Modifier = Modifier) {
    val palette = PersonaTheme.palette
    val compact = LocalHomeDrawer.current && PersonaTheme.style == AppStyle.Glass
    val fill = if (compact) sidebarActionFill(palette) else palette.accent
    CompositionLocalProvider(LocalPalette provides if (compact) palette.copy(action = fill, onAction = palette.onAccentFill(fill)) else palette) {
        JButton(text, onClick, modifier, icon = PhIcons.NotePencil)
    }
}

/** Keep the primary label whole when the paired controls need their own row. */
@Composable
fun JSidebarFooterActions(
    newChatLabel: String,
    onNewChat: () -> Unit,
    modifier: Modifier = Modifier,
    controls: @Composable RowScope.() -> Unit,
) {
    Layout(content = {
        JSidebarNewChat(newChatLabel, onNewChat, Modifier.fillMaxWidth())
        Row(Modifier.clip(CircleShape).background(PersonaTheme.palette.surfaceOpaque),
            verticalAlignment = Alignment.CenterVertically, content = controls)
    }, modifier = modifier.fillMaxWidth()) { children, constraints ->
        val width = constraints.maxWidth
        val gap = Tokens.Space.s.roundToPx()
        val childConstraints = constraints.copy(minWidth = 0, minHeight = 0)
        val paired = children[1].measure(childConstraints)
        val available = (width - paired.width - gap).coerceAtLeast(0)
        val stacked = children[0].maxIntrinsicWidth(paired.height) > available
        val primary = children[0].measure(childConstraints.copy(maxWidth = if (stacked) width else available))
        val height = if (stacked) primary.height + gap + paired.height else maxOf(primary.height, paired.height)
        layout(width, height) {
            primary.placeRelative(0, if (stacked) 0 else (height - primary.height) / 2)
            paired.placeRelative(width - paired.width, if (stacked) primary.height + gap else (height - paired.height) / 2)
        }
    }
}

/**
 * Visual activity mark for a sidebar conversation row (Scheme A, #51729):
 * - [ForegroundWorking]: active foreground reply turn (amber spinning arc).
 * - [BackgroundRunning]: latest reply finished, only background tasks or child tasks are running (neutral breathing waveform).
 * - [BackgroundWaiting]: only waiting on background commands/timers with no active child work (clock icon).
 * - [StatusDot]: static status dot for NeedsYou / Unread / Error / Idle.
 */
enum class SidebarRowMarkKind {
    ForegroundWorking,
    BackgroundRunning,
    BackgroundWaiting,
    StatusDot,
}

/**
 * Resolves the Scheme A sidebar mark kind for a conversation row while preserving priority:
 * `NeedsYou > Unread > ForegroundWorking > BackgroundRunning > BackgroundWaiting > Error > Idle`.
 */
fun resolveSidebarRowMarkKind(
    status: Status,
    working: Boolean = false,
    backgroundOnly: Boolean = false,
    backgroundWaiting: Boolean = false,
): SidebarRowMarkKind = when {
    status == Status.NeedsYou -> SidebarRowMarkKind.StatusDot
    status == Status.Unread -> SidebarRowMarkKind.StatusDot
    status == Status.Working && !backgroundOnly -> SidebarRowMarkKind.ForegroundWorking
    working -> SidebarRowMarkKind.BackgroundRunning
    status == Status.Working && backgroundOnly && !backgroundWaiting -> SidebarRowMarkKind.BackgroundRunning
    status == Status.Working && backgroundWaiting -> SidebarRowMarkKind.BackgroundWaiting
    else -> SidebarRowMarkKind.StatusDot
}

/**
 * Draws the Scheme A sidebar conversation status mark (amber spinning arc for foreground reply, neutral breathing
 * waveform for background-only work, clock for background-only wait, or [JStatusDot] for static statuses).
 */
@Composable
fun JSidebarStatusMark(
    status: Status,
    kind: SidebarRowMarkKind,
    modifier: Modifier = Modifier,
    dotSize: Dp = Tokens.Size.dotS,
    iconSize: Dp = Tokens.Size.markS,
) {
    when (kind) {
        SidebarRowMarkKind.ForegroundWorking ->
            JStatusDot(Status.Working, modifier = modifier, size = dotSize, spinning = true, breathes = false)
        SidebarRowMarkKind.BackgroundRunning ->
            JBackgroundRunningMark(modifier = modifier, size = iconSize)
        SidebarRowMarkKind.BackgroundWaiting ->
            JBackgroundWaitingMark(modifier = modifier, size = iconSize)
        SidebarRowMarkKind.StatusDot ->
            JStatusDot(status, modifier = modifier, size = dotSize, breathes = false)
    }
}

/**
 * Resolves the localized status label text and tint for a wide conversation row or main conversation row under
 * Scheme A (#51729): neutral [PersonaPalette.ink2] for background-only running, [PersonaPalette.backgroundWaiting]
 * text for background-only waiting, and the standard [Status] label/color otherwise.
 */
@Composable
fun sidebarRowStatusLabel(status: Status, kind: SidebarRowMarkKind): Pair<String, Color> {
    val palette = PersonaTheme.palette
    return when (kind) {
        SidebarRowMarkKind.BackgroundRunning ->
            androidx.compose.ui.res.stringResource(R.string.designsystem_core_state_working_background) to palette.ink2
        SidebarRowMarkKind.BackgroundWaiting ->
            androidx.compose.ui.res.stringResource(R.string.designsystem_core_state_background_waiting) to palette.backgroundWaiting.text
        else -> status.localizedLabel to palette.status(status).text
    }
}

internal fun sidebarHistoryRowSpins(
    status: Status,
    working: Boolean,
    backgroundOnly: Boolean = false,
    backgroundWaiting: Boolean = false,
): Boolean = resolveSidebarRowMarkKind(status, working, backgroundOnly, backgroundWaiting) == SidebarRowMarkKind.ForegroundWorking

/** Compact iPhone history is one title and a state mark, not a second conversation preview. */
@Composable
fun JSidebarHistoryRow(
    title: String,
    status: Status,
    selected: Boolean,
    onClick: (() -> Unit)?,
    onMenu: (() -> Unit)?,
    menuLabel: String,
    /** The line under the title (a leader conversation's open tasks, #4331); null: one line only. */
    hint: String? = null,
    /** A marked line under the title (the sentence a search found). Drawn instead of [hint] when set. */
    hintMark: AnnotatedString? = null,
    /** The title's quiet start ([JRow]'s `titleLead`): a hub title's day and kind. */
    titleLead: String? = null,
    /** A lead with anything at work under it while its own conversation is idle shows the neutral background-running mark (#6230, #51729). */
    working: Boolean = false,
    /** Own [Status.Working] is background-only (`Session.isBackgroundOnly()`), not an active foreground reply (#51729). */
    backgroundOnly: Boolean = false,
    /** Session only waits in the background (`Session.backgroundWaiting`) with no active child work (#51729). */
    backgroundWaiting: Boolean = false,
    titleAccessory: (@Composable () -> Unit)? = null,
    /** Drawn before the ⋯ (a 常驻 lead's caret that folds its to-dos open, #4352); null: nothing. */
    trailingAccessory: (@Composable () -> Unit)? = null,
) {
    val markKind = resolveSidebarRowMarkKind(
        status = status,
        working = working,
        backgroundOnly = backgroundOnly,
        backgroundWaiting = backgroundWaiting,
    )
    val showMark = status == Status.NeedsYou || status == Status.Working || status == Status.Unread ||
        markKind != SidebarRowMarkKind.StatusDot
    JRow(title, onClick = onClick, onLongClick = onMenu, selected = selected, chevron = false,
        subtitle = if (hintMark == null) hint else null, subtitleMark = hintMark,
        titleAccessory = titleAccessory, titleLead = titleLead, trailing = {
            // Scheme A (#51729): foreground turn spins amber; background-only work / child work breathes a neutral waveform;
            // background-only wait draws a clock; Needs You / Unread keep their still dot.
            if (showMark) JSidebarStatusMark(status = status, kind = markKind, dotSize = Tokens.Space.Standard.s, iconSize = Tokens.Size.markS)
            trailingAccessory?.invoke()
            onMenu?.let { JIconButton(PhIcons.DotsThree, menuLabel, it) }
        })
}
