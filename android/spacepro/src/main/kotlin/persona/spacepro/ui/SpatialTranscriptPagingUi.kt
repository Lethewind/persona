package persona.spacepro.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import persona.core.contracts.SessionKey
import persona.spacepro.R
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialTranscriptPagingModel

internal const val SPATIAL_OLDER_HISTORY_HEADER_KEY = "__spatial_older_history_header__"

/** Memoized Wave 37 callback bundle for older transcript paging and `fullItem` expansion. */
class TranscriptPagingActions(
    val onLoadOlder: (SessionKey) -> Unit,
    val onExpandFullItem: (SessionKey, String) -> Unit,
)

/** Top-of-timeline Cloud Crystal header for fetching older transcript pages (`beforeSeq`). */
@Composable
internal fun SpatialOlderHistoryHeader(
    loadState: SessionItemsLoadState,
    onLoadOlder: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = 4.dp, bottom = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        val errorText = loadState.olderError?.takeIf(String::isNotBlank)
        when {
            loadState.loadingOlder -> {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_transcript_loading_older),
                    onClick = {},
                    enabled = false,
                    tone = SpatialGitButtonTone.Neutral,
                )
            }
            loadState.hasOlder && errorText != null -> {
                Row(
                    modifier = Modifier
                        .adaptiveGlassSurface(
                            fill = palette.floatingGlass,
                            rim = palette.subtleBorder,
                            radius = SpatialTokens.ControlRadius,
                        )
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(
                        text = errorText,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_retry),
                        onClick = onLoadOlder,
                        enabled = !loadState.loadingOlder,
                        tone = SpatialGitButtonTone.Neutral,
                    )
                }
            }
            loadState.hasOlder -> {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_transcript_load_older),
                    onClick = onLoadOlder,
                    enabled = true,
                    tone = SpatialGitButtonTone.Neutral,
                )
            }
        }
    }
}

/** Inline action inside a truncated chat bubble to fetch and expand the complete uncut message (`fullItem`). */
@Composable
internal fun SpatialTruncatedMessageAction(
    fullSizeBytes: Int,
    expanding: Boolean,
    expandError: String?,
    onExpand: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val sizeLabel = SpatialTranscriptPagingModel.formatByteSize(fullSizeBytes)
    val errorText = expandError?.takeIf(String::isNotBlank)
    val buttonLabel = when {
        expanding -> stringResource(R.string.spacepro_transcript_expanding_full)
        errorText != null -> stringResource(R.string.spacepro_transcript_retry_full, sizeLabel)
        else -> stringResource(R.string.spacepro_transcript_show_full, sizeLabel)
    }
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        SpatialGitPillButton(
            label = buttonLabel,
            onClick = onExpand,
            enabled = !expanding,
            tone = SpatialGitButtonTone.Neutral,
        )
        if (errorText != null) {
            Text(
                text = errorText,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/**
 * Floating Cloud Crystal pill anchored above the composer when the reader is scrolled away from
 * the bottom of the conversation, showing unread tail count when new messages arrive.
 */
@Composable
internal fun SpatialJumpToLatestPill(
    visible: Boolean,
    unreadCount: Int,
    onJumpToLatest: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val hasUnread = unreadCount > 0
    val fill = if (hasUnread) palette.accent else palette.cardSurface
    val rim = if (hasUnread) Color.White.copy(alpha = 0.28f) else palette.subtleBorder
    val ink = if (hasUnread) Color.White else palette.primaryInk
    val label = if (hasUnread) {
        pluralStringResource(R.plurals.spacepro_transcript_new_messages, unreadCount, unreadCount)
    } else {
        stringResource(R.string.spacepro_transcript_jump_to_latest)
    }

    AnimatedVisibility(
        visible = visible,
        enter = SpatialMotion.revealEnter(reduceMotion),
        exit = SpatialMotion.revealExit(reduceMotion),
        modifier = modifier,
    ) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .padding(vertical = 2.dp),
            contentAlignment = Alignment.Center,
        ) {
            Row(
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .adaptiveGlassSurface(
                        fill = fill,
                        rim = rim,
                        radius = SpatialTokens.PillRadius,
                        elevation = 4.dp,
                    )
                    .spatialControlFocus(SpatialTokens.PillRadius)
                    .spatialHoverEffect()
                    .clickable(role = Role.Button, onClick = onJumpToLatest)
                    .padding(horizontal = 16.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = label,
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Box(modifier = Modifier.graphicsLayer { rotationZ = 180f }) {
                    SpatialLeadingIcon(
                        R.drawable.ic_lucide_arrow_up,
                        tint = ink,
                    )
                }
            }
        }
    }
}
