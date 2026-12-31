package persona.feature.assistant

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import persona.core.contracts.Session
import persona.core.designsystem.JDialog
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSidebarStatusMark
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JSwipeActions
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarRowMarkKind
import persona.core.designsystem.Status
import persona.core.designsystem.SwipeAction
import persona.core.designsystem.Tokens
import persona.core.designsystem.foldToggle
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.onSecondaryClick
import persona.core.designsystem.resolveSidebarRowMarkKind
import persona.core.designsystem.swipeActionSemantics
import persona.core.domain.sort.isBackgroundOnly

/** Resolved Scheme A status mark for a compact sidebar conversation row (#51729). */
@Immutable
internal data class CompactConversationMark(
    val status: Status,
    val kind: SidebarRowMarkKind,
)

/**
 * Resolves the Scheme A leading mark for a narrow-drawer conversation row (#51729):
 * - External directions (`showState == false`) never display fabricated conversation state; they show the neutral
 *   background-running waveform when something under the direction tree is running (`working == true`), else stay
 *   neutral (`Status.Idle` dot).
 * - Real conversations preserve priority: `NeedsYou > Unread > ForegroundWorking > BackgroundRunning >
 *   BackgroundWaiting > Error > Idle`.
 */
internal fun compactConversationMark(
    ownStatus: Status,
    working: Boolean,
    showState: Boolean,
    backgroundOnly: Boolean = false,
    backgroundWaiting: Boolean = false,
): CompactConversationMark {
    if (!showState) {
        return if (working) CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundRunning)
        else CompactConversationMark(Status.Idle, SidebarRowMarkKind.StatusDot)
    }
    val kind = resolveSidebarRowMarkKind(
        status = ownStatus,
        working = working,
        backgroundOnly = backgroundOnly,
        backgroundWaiting = backgroundWaiting,
    )
    val dotStatus = when (kind) {
        SidebarRowMarkKind.ForegroundWorking,
        SidebarRowMarkKind.BackgroundRunning,
        SidebarRowMarkKind.BackgroundWaiting -> Status.Working
        SidebarRowMarkKind.StatusDot -> when (ownStatus) {
            Status.NeedsYou -> Status.NeedsYou
            Status.Unread -> Status.Unread
            Status.Error -> Status.Error
            else -> Status.Idle
        }
    }
    return CompactConversationMark(dotStatus, kind)
}

internal fun compactConversationMark(
    session: Session,
    ownStatus: Status,
    working: Boolean,
    showState: Boolean,
): CompactConversationMark = compactConversationMark(
    ownStatus = ownStatus,
    working = working,
    showState = showState,
    backgroundOnly = session.isBackgroundOnly(),
    backgroundWaiting = session.backgroundWaiting,
)

/**
 * Resolves the compact single-line status dot for a narrow-drawer conversation row:
 * - External directions (`showState == false`) never display fabricated conversation state; they show working activity
 *   only when something under the direction tree is running (`working == true`), else stay neutral (`Status.Idle`).
 * - Real conversations prioritize own NeedsYou/Unread/Working over child activity (`working`), matching Web
 *   `SidebarRows.tsx` and iOS `RowStateMark`.
 */
internal fun compactConversationDotStatus(ownStatus: Status, working: Boolean, showState: Boolean): Status =
    compactConversationMark(ownStatus, working, showState).status

/** Number of unread conversations hidden when the narrow "Recent" section is folded (#13425). */
internal fun narrowRecentUnreadCount(recent: List<Session>): Int =
    recent.count { it.conversationStatus() == Status.Unread }

/** Width of the leading tree disclosure slot in the narrow drawer (44dp at standard density, >= 44dp touch target). */
@Composable
internal fun compactDisclosureSlotWidth() = Tokens.Space.xxl + Tokens.Space.m

/** Leading tree disclosure button (`>` / `∨`) shared by narrow Pinned leads and expanded direction tree rows. */
@Composable
internal fun CompactTreeDisclosureButton(
    open: Boolean,
    onToggle: () -> Unit,
    label: String,
    modifier: Modifier = Modifier,
) {
    Box(
        modifier = modifier
            .width(compactDisclosureSlotWidth())
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .foldToggle(open = open, onToggle = onToggle)
            .semantics { contentDescription = label },
        contentAlignment = Alignment.Center,
    ) {
        JIcon(
            icon = if (open) PersonaIcons.expand else PersonaIcons.disclosure,
            contentDescription = null,
            size = Tokens.Size.markXS,
            tint = PersonaTheme.palette.ink3,
            decorative = true,
        )
    }
}

/** Display model for [SidebarCompactConversationRow], keeping the composable signature compact. */
@Immutable
internal data class CompactConversationRowData(
    val session: Session,
    val titleLead: String?,
    val titleTopic: String,
    val dotStatus: Status,
    val markKind: SidebarRowMarkKind = if (dotStatus == Status.Working) SidebarRowMarkKind.ForegroundWorking else SidebarRowMarkKind.StatusDot,
    val emphasized: Boolean,
    val muted: Boolean,
    val selected: Boolean,
    val reserveLeadingSlot: Boolean = false,
    /** Urgent attention hint (needs you / delivery), drawn in the needs-you colour. */
    val compactHint: String? = null,
    /** Deferred (Can wait) hint, drawn neutrally in ink3, never in the urgent colour (U8). */
    val compactDeferredHint: String? = null,
    val time: String? = null,
    val said: AnnotatedString? = null,
    val displayedGroupTag: String? = null,
)

/**
 * Flat single-line high-density tree conversation row for the narrow non-merged drawer across Glass, Brief, and Board,
 * aligned with Web Mobile (`SidebarRows.tsx:SessionRow` + `SidebarDirections.tsx`):
 * - No `JGroupItem` card box, no normal-mode `lastText` second line, and no `StatusLabel` line.
 * - Preserves `JSwipeActions` archive, long-press and `⋯` `JActionSheet` (with full `lastText` preview),
 *   `controlShape` + `surfaceStrong` selection highlight, and >= 44–48dp touch targets.
 * - Renders a conditional compact second line only for search match snippets (`said != null`) or conversation tags.
 */
@Composable
internal fun SidebarCompactConversationRow(
    data: CompactConversationRowData,
    onOpen: (() -> Unit)?,
    openMenu: (() -> Unit)?,
    swipe: SwipeAction?,
    modifier: Modifier = Modifier,
    leadingDisclosure: (@Composable () -> Unit)? = null,
    accessory: (@Composable () -> Unit)? = null,
) {
    JSwipeActions(modifier = modifier, end = swipe) {
        val rowStartPadding = if (data.reserveLeadingSlot) Tokens.Space.xs else Tokens.Space.m
        Row(
            modifier = Modifier.fillMaxWidth().padding(start = rowStartPadding),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (data.reserveLeadingSlot) {
                Box(
                    modifier = Modifier.width(compactDisclosureSlotWidth()).heightIn(min = Tokens.MinTouch.android),
                    contentAlignment = Alignment.Center,
                ) {
                    leadingDisclosure?.invoke()
                }
            }
            CompactConversationRowSurface(data, onOpen, openMenu, accessory, Modifier.weight(1f))
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun CompactConversationRowSurface(
    data: CompactConversationRowData,
    onOpen: (() -> Unit)?,
    openMenu: (() -> Unit)?,
    accessory: (@Composable () -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val interactive = onOpen != null || openMenu != null
    val bodyStartPadding = if (data.reserveLeadingSlot) Tokens.Space.xs else Tokens.Space.s
    val bodyEndPadding = if (openMenu != null) Tokens.Space.xxs else Tokens.Space.s
    Column(
        modifier = modifier
            .testTag("sidebar-compact-row-${data.session.key.path}")
            .clip(PersonaTheme.shapes.controlShape)
            .then(if (data.selected) Modifier.background(palette.surfaceStrong) else Modifier),
    ) {
        Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
            Column(
                modifier = Modifier
                    .weight(1f)
                    .heightIn(min = Tokens.MinTouch.android)
                    .clip(PersonaTheme.shapes.controlShape)
                    .then(
                        if (data.selected) Modifier.semantics(mergeDescendants = !interactive) { this.selected = true }
                        else Modifier,
                    )
                    .onSecondaryClick(openMenu)
                    .swipeActionSemantics()
                    .then(
                        if (interactive) Modifier.combinedClickable(role = Role.Button, onClick = onOpen ?: {}, onLongClick = openMenu)
                        else Modifier,
                    )
                    .padding(start = bodyStartPadding, end = bodyEndPadding, top = Tokens.Space.xs, bottom = Tokens.Space.xs),
                verticalArrangement = Arrangement.Center,
            ) {
                CompactConversationPrimaryLine(
                    titleLead = data.titleLead,
                    titleTopic = data.titleTopic,
                    dotStatus = data.dotStatus,
                    markKind = data.markKind,
                    emphasized = data.emphasized,
                    muted = data.muted,
                    compactHint = data.compactHint,
                    compactDeferredHint = data.compactDeferredHint,
                    time = data.time,
                    accessory = accessory,
                )
                data.said?.let { snippet ->
                    Text(
                        text = snippet,
                        modifier = Modifier.padding(start = Tokens.Size.markS + Tokens.Space.s, top = Tokens.Space.xxs),
                        style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.Normal),
                        color = palette.ink2,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            openMenu?.let { onMenuClick ->
                CompactConversationMenuButton(stringResource(R.string.assistant_conversation_actions), onMenuClick)
            }
        }
        // Keep ConversationTagLabels outside combinedClickable so its testTag stays visible in the merged semantics tree.
        if (!data.session.tags.isNullOrEmpty()) {
            ConversationTagLabels(
                session = data.session,
                displayedGroupTag = data.displayedGroupTag,
                modifier = Modifier.padding(
                    start = bodyStartPadding + Tokens.Size.markS + Tokens.Space.s,
                    end = Tokens.Space.s,
                    bottom = Tokens.Space.xs,
                ),
            )
        }
    }
}

@Composable
private fun CompactConversationPrimaryLine(
    titleLead: String?,
    titleTopic: String,
    dotStatus: Status,
    markKind: SidebarRowMarkKind,
    emphasized: Boolean,
    muted: Boolean,
    compactHint: String?,
    compactDeferredHint: String?,
    time: String?,
    accessory: (@Composable () -> Unit)?,
) {
    val palette = PersonaTheme.palette
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(Modifier.size(Tokens.Size.markS), contentAlignment = Alignment.Center) {
            JSidebarStatusMark(
                status = dotStatus,
                kind = markKind,
                dotSize = Tokens.Size.dotS,
                iconSize = Tokens.Size.markS,
            )
        }
        CompactConversationTitle(titleLead, titleTopic, emphasized, muted, Modifier.weight(1f))
        if (accessory != null || compactHint != null || compactDeferredHint != null || time != null) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                accessory?.invoke()
                compactHint?.let { hintText ->
                    Text(
                        text = hintText,
                        modifier = Modifier.widthIn(max = Tokens.Size.box80),
                        style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                        color = palette.status(Status.NeedsYou).text,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                compactDeferredHint?.let { hintText ->
                    Text(
                        text = hintText,
                        modifier = Modifier.widthIn(max = Tokens.Size.box80),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                time?.let { timeText ->
                    Text(
                        text = timeText,
                        modifier = Modifier.widthIn(max = Tokens.Size.box80),
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
    }
}

@Composable
private fun CompactConversationTitle(
    titleLead: String?,
    titleTopic: String,
    emphasized: Boolean,
    muted: Boolean,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val style = PersonaTheme.type.body.copy(fontWeight = if (emphasized) FontWeight.Medium else FontWeight.Normal)
    val ink = if (muted) palette.ink3 else palette.ink
    if (titleLead == null) {
        Text(titleTopic, modifier, style = style, color = ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
    } else {
        Text(
            text = buildAnnotatedString {
                withStyle(SpanStyle(color = palette.ink3)) { append(titleLead) }
                append(titleTopic)
            },
            modifier = modifier,
            style = style,
            color = ink,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun CompactConversationMenuButton(contentDescription: String, onClick: () -> Unit) {
    Box(
        modifier = Modifier
            .defaultMinSize(minWidth = Tokens.MinTouch.android, minHeight = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .semantics { this.contentDescription = contentDescription },
        contentAlignment = Alignment.Center,
    ) {
        JIcon(PersonaIcons.moreMenu, null, size = Tokens.Space.l, tint = PersonaTheme.palette.ink3, decorative = true)
    }
}

/** Compact indented subgroup title (e.g. "Pinned") under the narrow "Persona Chats" section (`SidebarRows.tsx:SubHeading`). */
@Composable
internal fun NarrowSidebarSubHeading(label: String, modifier: Modifier = Modifier) {
    Box(Modifier.fillMaxWidth().padding(start = Tokens.Space.m, top = Tokens.Space.s, bottom = Tokens.Space.xs)) {
        Text(
            text = label,
            modifier = modifier.fillMaxWidth().semantics { heading() }.padding(horizontal = Tokens.Space.s),
            style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.SemiBold),
            color = PersonaTheme.palette.ink3,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Collapsible indented "Recent ∨" subheading aligned with Web Mobile `SidebarRows.tsx:SubHeading`:
 * - Disclosure chevron hugs the right edge of the label instead of floating to the row end.
 * - Folded state displays the hidden unread conversation tally (#13425) before the trailing info button.
 * - Trailing `ⓘ` opens a lightweight [JDialog] explaining what appears in Recent (`recent_chats_help`).
 */
@Composable
internal fun NarrowRecentSubHeading(
    open: Boolean,
    unreadCount: Int,
    onToggle: () -> Unit,
    modifier: Modifier = Modifier,
) {
    var showHelp by remember { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val label = stringResource(R.string.assistant_recent)
    val aboutLabel = stringResource(R.string.assistant_recent_about)
    Row(
        modifier = modifier.fillMaxWidth().padding(start = Tokens.Space.m, top = Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Row(
            modifier = Modifier
                .weight(1f)
                .heightIn(min = Tokens.MinTouch.android)
                .clip(PersonaTheme.shapes.controlShape)
                .foldToggle(open = open, onToggle = onToggle)
                .semantics { heading() }
                .testTag("sidebar-recent-heading")
                .padding(horizontal = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text(
                text = label,
                modifier = Modifier.weight(1f, fill = false),
                style = PersonaTheme.type.caption.copy(fontWeight = FontWeight.SemiBold),
                color = palette.ink3,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            JIcon(
                icon = if (open) PersonaIcons.expand else PersonaIcons.disclosure,
                contentDescription = null,
                size = Tokens.Size.markXS,
                tint = palette.ink3,
                decorative = true,
            )
        }
        if (!open && unreadCount > 0) {
            val unreadLabel = pluralStringResource(
                persona.core.designsystem.R.plurals.designsystem_core_count_unread,
                unreadCount,
                unreadCount,
            )
            Row(
                modifier = Modifier
                    .testTag("sidebar-recent-unread-tally")
                    .padding(end = Tokens.Space.xs)
                    .semantics(mergeDescendants = true) { contentDescription = unreadLabel },
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                JStatusDot(Status.Unread, size = Tokens.Size.dotS, breathes = false)
                Text(unreadCount.toString(), style = PersonaTheme.type.micro, color = palette.status(Status.Unread).text, maxLines = 1)
            }
        }
        Box(
            modifier = Modifier
                .testTag("sidebar-recent-info")
                .defaultMinSize(minWidth = Tokens.MinTouch.android, minHeight = Tokens.MinTouch.android)
                .clip(PersonaTheme.shapes.controlShape)
                .clickable(role = Role.Button, onClick = { showHelp = true })
                .semantics { contentDescription = aboutLabel },
            contentAlignment = Alignment.Center,
        ) {
            JIcon(PersonaIcons.info, null, size = Tokens.Size.markS, tint = palette.ink3, decorative = true)
        }
    }
    if (showHelp) {
        JDialog(
            onDismiss = { showHelp = false },
            title = label,
            text = stringResource(R.string.assistant_recent_help),
            confirm = stringResource(persona.core.designsystem.R.string.designsystem_close) to { showHelp = false },
            dismiss = null,
        )
    }
}

/** Flat indented utility row ("All chats", "Archived (N)") matching the narrow drawer conversation density. */
@Composable
internal fun NarrowSidebarUtilityRow(
    title: String,
    icon: PhIcon,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    trailingCount: Int? = null,
    trailingCountDescription: String? = null,
    trailingCountTestTag: String? = null,
) {
    val palette = PersonaTheme.palette
    Row(
        modifier = modifier
            .fillMaxWidth()
            .padding(start = Tokens.Space.m)
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Box(Modifier.size(Tokens.Size.markS), contentAlignment = Alignment.Center) {
            JIcon(icon, null, size = Tokens.Size.markS, tint = palette.ink3, decorative = true)
        }
        Text(title, Modifier.weight(1f), style = PersonaTheme.type.body, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        if (trailingCount != null) {
            Text(
                text = trailingCount.toString(),
                modifier = Modifier
                    .then(if (trailingCountTestTag != null) Modifier.testTag(trailingCountTestTag) else Modifier)
                    .semantics {
                        if (trailingCountDescription != null) contentDescription = trailingCountDescription
                    },
                style = PersonaTheme.type.micro,
                color = palette.ink2,
                maxLines = 1,
                softWrap = false,
            )
        }
    }
}
