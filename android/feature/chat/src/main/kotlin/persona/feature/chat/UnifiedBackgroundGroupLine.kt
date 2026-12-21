package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.platform.testTag
import persona.core.domain.tasks.BackgroundCategoryCount
import persona.core.domain.tasks.BackgroundFoldCategories
import persona.core.domain.tasks.UnifiedBackgroundGroup
import persona.core.domain.tasks.UnifiedFoldMember

/** Localized label for one category key in the unified background breakdown (#35466). */
@Composable
internal fun backgroundCategoryLabel(kind: String): String = when (kind) {
    BackgroundFoldCategories.SUPERVISION -> stringResource(R.string.chat_background_category_supervision)
    BackgroundFoldCategories.CONVERSATION -> stringResource(R.string.chat_background_category_conversation)
    BackgroundFoldCategories.PATROL -> stringResource(R.string.chat_background_category_patrol)
    BackgroundFoldCategories.SCHEDULED_TASK -> stringResource(R.string.chat_background_category_scheduled_task)
    BackgroundFoldCategories.INTERNAL_REVIEW -> stringResource(R.string.chat_background_category_internal_review)
    BackgroundFoldCategories.SETTLED_APPROVAL -> stringResource(R.string.chat_background_category_settled_approval)
    BackgroundFoldCategories.EXTENSION -> stringResource(R.string.chat_background_category_extension)
    BackgroundFoldCategories.NOTICE -> stringResource(R.string.chat_background_category_notice)
    BackgroundFoldCategories.AUTO_FORWARD -> stringResource(R.string.chat_background_category_auto_forward)
    BackgroundFoldCategories.AUTO_ROUTED -> stringResource(R.string.chat_background_category_auto_routed)
    BackgroundFoldCategories.AUTO_SECTION -> stringResource(R.string.chat_background_category_auto_section)
    // Unknown forward-compatible kinds still render as a generic notice category rather than dropping the count.
    else -> stringResource(R.string.chat_background_category_notice)
}

/** "2 Supervision, 1 Approvals" style breakdown; the separator is localized (", " / "、"). */
@Composable
internal fun backgroundBreakdownText(counts: List<BackgroundCategoryCount>): String {
    if (counts.isEmpty()) return ""
    val separator = stringResource(R.string.chat_unified_background_breakdown_sep)
    val parts = ArrayList<String>(counts.size)
    for (count in counts) {
        parts += "${count.count} ${backgroundCategoryLabel(count.kind)}"
    }
    return parts.joinToString(separator)
}

/**
 * One compact summary row for a run of heterogeneous background activity (#35466): total count plus the ordered
 * category breakdown. Expanding reveals the member rounds / server folds as a timeline. Live and owner-visible
 * members are promoted out of the group by the projection, so a group row never hides an active card.
 */
@Composable
internal fun UnifiedBackgroundGroupLine(group: UnifiedBackgroundGroup, onToggle: (String) -> Unit) {
    val label = pluralStringResource(R.plurals.chat_unified_background_count, group.count, group.count)
    val breakdown = backgroundBreakdownText(group.counts)
    AssistantFoldLine(
        label = label,
        open = group.open,
        modifier = Modifier.testTag("unified-background-${group.id}"),
        onToggle = { onToggle(group.id) },
        active = group.live,
        supporting = breakdown.ifBlank { null },
    )
}

/**
 * A server-side `scope="background"` placeholder inside an expanded unified timeline. Clicking lazily reads its
 * `from_seq..through_seq` page with `fold_work=1`; the expanded items stay in the chat timeline's session memory.
 */
@Composable
internal fun ServerBackgroundFoldLine(
    member: UnifiedFoldMember.ServerFold,
    loading: Boolean,
    error: String?,
    onExpand: () -> Unit,
) {
    val label = pluralStringResource(R.plurals.chat_unified_background_count, member.count, member.count)
    val breakdown = backgroundBreakdownText(member.categories)
    if (!loading && error != null) {
        FoldLoadErrorRow(message = error, onRetry = onExpand)
        return
    }
    AssistantFoldLine(
        label = if (loading) stringResource(R.string.chat_background_fold_loading) else label,
        open = false,
        modifier = Modifier
            .testTag("server-background-fold-${member.id}")
            .semantics { contentDescription = label },
        onToggle = { if (!loading) onExpand() },
        active = loading,
        supporting = breakdown.ifBlank { null },
    )
}
