package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionOpStep
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPreview
import persona.spacepro.R
import persona.spacepro.state.SpatialExtensionMarketsModel
import persona.spacepro.state.SpatialExtensionMarketsState
import persona.spacepro.state.SpatialExtensionsTab
import persona.spacepro.state.SpatialMarketFeedback
import persona.spacepro.state.SpatialMarketNoticeKind
import persona.spacepro.state.SpatialPartialUninstallReport
import persona.spacepro.state.SpatialRemovalWarningsNotice
import persona.spacepro.state.SpatialUninstallPrompt

/** Callbacks for Wave 34 Native Extension Markets, Catalog Discovery, Consent Preview & Uninstall. */
@Immutable
data class ExtensionMarketsCallbacks(
    val onSelectTab: (SpatialExtensionsTab) -> Unit = {},
    val onSetMarketsRegistryOpen: (Boolean) -> Unit = {},
    val onDismissFeedback: () -> Unit = {},
    val onDismissPartialUninstall: () -> Unit = {},
    val onDismissRemovalWarnings: () -> Unit = {},
    val onUpdateSearchQuery: (String) -> Unit = {},
    val onSelectMarket: (String?) -> Unit = {},
    val onRefreshCatalog: (forceRefresh: Boolean) -> Unit = {},
    val onAddMarket: (spec: String, token: String?) -> Unit = { _, _ -> },
    val onRefreshMarket: (marketId: String) -> Unit = {},
    val onSetMarketToken: (marketId: String, token: String) -> Unit = { _, _ -> },
    val onRemoveMarket: (marketId: String) -> Unit = {},
    val onStartPreview: (market: String, extensionId: String, upgradeOf: String?) -> Unit = { _, _, _ -> },
    val onConfirmPreview: () -> Unit = {},
    val onDismissPreview: () -> Unit = {},
    val onRetryOperation: () -> Unit = {},
    val onCancelOperation: () -> Unit = {},
    val onOpenUninstallPrompt: (extensionId: String, extensionName: String, isPack: Boolean?) -> Unit = { _, _, _ -> },
    val onUpdateUninstallOptions: (keepData: Boolean, includeMembers: Boolean) -> Unit = { _, _ -> },
    val onDismissUninstallPrompt: () -> Unit = {},
    val onConfirmUninstall: (cascade: Boolean) -> Unit = {},
)

@Composable
internal fun SpatialMarketFeedbackBanner(
    feedback: SpatialMarketFeedback,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val headline = when (feedback.noticeKind) {
        SpatialMarketNoticeKind.MarketAdded -> stringResource(R.string.spacepro_mkt_notice_added)
        SpatialMarketNoticeKind.MarketRemoved -> stringResource(R.string.spacepro_mkt_notice_removed)
        SpatialMarketNoticeKind.MarketRefreshed -> stringResource(R.string.spacepro_mkt_notice_refreshed)
        SpatialMarketNoticeKind.MarketTokenSaved -> stringResource(R.string.spacepro_mkt_notice_token_saved)
        SpatialMarketNoticeKind.MarketTokenCleared -> stringResource(R.string.spacepro_mkt_notice_token_cleared)
        SpatialMarketNoticeKind.Installed -> stringResource(R.string.spacepro_mkt_notice_installed)
        SpatialMarketNoticeKind.Upgraded -> stringResource(R.string.spacepro_mkt_notice_upgraded)
        SpatialMarketNoticeKind.Uninstalled -> stringResource(R.string.spacepro_mkt_notice_uninstalled)
        SpatialMarketNoticeKind.PreviewExpired -> stringResource(R.string.spacepro_mkt_err_preview_expired)
        SpatialMarketNoticeKind.OperationCanceled -> stringResource(R.string.spacepro_mkt_notice_op_canceled)
        SpatialMarketNoticeKind.OperationRetried -> stringResource(R.string.spacepro_mkt_notice_op_retried)
        SpatialMarketNoticeKind.Unsupported -> stringResource(R.string.spacepro_ext_err_unsupported)
        null -> stringResource(R.string.spacepro_mkt_err_failed)
    }
    val fill = if (feedback.isError) palette.dangerContainer else palette.readingInset
    val borderColor = if (feedback.isError) palette.dangerAccent.copy(alpha = 0.45f) else palette.subtleBorder
    val titleColor = if (feedback.isError) palette.dangerAccent else palette.positiveText
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = fill)
            .border(1.dp, borderColor, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = headline,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = titleColor,
            )
            if (!feedback.detail.isNullOrBlank()) {
                Text(
                    text = feedback.detail,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMarketPreviewCard(
    preview: ExtensionPreview,
    committing: Boolean,
    onCancel: () -> Unit,
    onConfirm: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val manifest = preview.manifest
    val title = manifest?.name?.takeIf(String::isNotBlank) ?: manifest?.id?.takeIf(String::isNotBlank) ?: preview.previewId
    val version = manifest?.version?.takeIf(String::isNotBlank)
    val expired = SpatialExtensionMarketsModel.isPreviewExpired(preview)
    val canConfirm = SpatialExtensionMarketsModel.canConfirmPreview(preview) && !committing
    val morePerms = SpatialExtensionMarketsModel.asksForMorePermissions(preview)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.accent.copy(alpha = 0.55f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = stringResource(
                    if (preview.upgrade) R.string.spacepro_mkt_preview_upgrade_title
                    else R.string.spacepro_mkt_preview_install_title,
                    title,
                ),
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
            )
            if (preview.upgrade && !preview.from.isNullOrBlank() && version != null) {
                WorkbenchTag(label = "v${preview.from} → v$version", accent = palette.accent)
            } else if (version != null) {
                WorkbenchTag(label = "v$version", accent = palette.accent)
            }
            manifest?.publisher?.takeIf(String::isNotBlank)?.let { publisher ->
                WorkbenchTag(label = publisher, accent = palette.secondaryInk)
            }
        }

        manifest?.description?.takeIf(String::isNotBlank)?.let { description ->
            Text(
                text = description,
                style = spatialBodyStyle(),
                color = palette.secondaryInk,
            )
        }

        if (morePerms) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_mkt_preview_more_perms_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.dangerAccent,
                )
                preview.addedPermissions.orEmpty().forEach { perm ->
                    Text(
                        text = "+ ${perm.title.ifBlank { perm.key }}" +
                            (perm.detail?.takeIf(String::isNotBlank)?.let { " — $it" } ?: ""),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                    )
                }
            }
        }

        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = stringResource(R.string.spacepro_mkt_preview_permissions_heading),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
            )
            if (preview.permissions.isEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_mkt_preview_no_permissions),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                preview.permissions.forEach { perm ->
                    Text(
                        text = "• ${perm.title.ifBlank { perm.key }}" +
                            (perm.detail?.takeIf(String::isNotBlank)?.let { " — $it" } ?: ""),
                        style = spatialMetaStyle(),
                        color = palette.primaryInk,
                    )
                }
            }
        }

        if (preview.bundle.isNotEmpty()) {
            val bundledNames = preview.bundle.mapNotNull { b ->
                val m = b.manifest ?: return@mapNotNull null
                val name = m.name?.takeIf(String::isNotBlank) ?: m.id
                m.version?.takeIf(String::isNotBlank)?.let { "$name v$it" } ?: name
            }.joinToString(", ")
            if (bundledNames.isNotEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_mkt_preview_bundle_note, bundledNames),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
        }

        if (preview.unresolved.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_mkt_preview_unresolved, preview.unresolved.joinToString(", ")),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (!preview.dependenciesReady) {
            Text(
                text = stringResource(R.string.spacepro_mkt_preview_deps_blocked),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        preview.warnings?.filter(String::isNotBlank)?.forEach { warning ->
            Text(
                text = warning,
                style = spatialMetaStyle(),
                color = palette.workingText,
            )
        }

        if (expired) {
            Text(
                text = stringResource(R.string.spacepro_mkt_err_preview_expired),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !committing,
            )
            SpatialGitPillButton(
                label = stringResource(
                    when {
                        committing -> R.string.spacepro_mkt_preview_committing
                        preview.upgrade -> R.string.spacepro_mkt_preview_confirm_upgrade
                        else -> R.string.spacepro_mkt_preview_confirm_install
                    },
                ),
                onClick = onConfirm,
                enabled = canConfirm,
                tone = SpatialGitButtonTone.Primary,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialMarketOperationCard(
    operation: ExtensionOperation,
    busy: Boolean,
    onRetry: () -> Unit,
    onCancel: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val isFailed = operation.failed
    val fill = if (isFailed) palette.dangerContainer else palette.readingInset
    val border = if (isFailed) palette.dangerAccent.copy(alpha = 0.45f) else palette.accent.copy(alpha = 0.45f)
    val label = operation.name?.takeIf(String::isNotBlank) ?: operation.extension.ifBlank { operation.id }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = fill)
            .border(1.dp, border, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = stringResource(
                    when (operation.kind) {
                        "upgrade" -> R.string.spacepro_mkt_op_upgrade_title
                        "uninstall" -> R.string.spacepro_mkt_op_uninstall_title
                        else -> R.string.spacepro_mkt_op_install_title
                    },
                    label,
                ),
                style = spatialSubtitleStyle(),
                color = if (isFailed) palette.dangerAccent else palette.primaryInk,
            )
            WorkbenchTag(
                label = operationStateLabel(operation.state),
                accent = if (isFailed) palette.dangerAccent else palette.accent,
            )
        }

        if (operation.steps.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                operation.steps.forEach { step ->
                    OperationStepChip(step = step)
                }
            }
        }

        if (!operation.error.isNullOrBlank()) {
            Text(
                text = operation.error!!,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
            if (isFailed && operation.retryable) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_retry),
                    onClick = onRetry,
                    enabled = !busy,
                    tone = SpatialGitButtonTone.Primary,
                )
            }
            SpatialGitPillButton(
                label = stringResource(
                    if (isFailed) R.string.spacepro_close else R.string.spacepro_cancel,
                ),
                onClick = onCancel,
                enabled = !busy,
                tone = if (isFailed) SpatialGitButtonTone.Neutral else SpatialGitButtonTone.DangerSubtle,
            )
        }
    }
}

@Composable
private fun OperationStepChip(step: ExtensionOpStep) {
    val palette = LocalSpatialPalette.current
    val accent = when (step.state) {
        "done" -> palette.positiveText
        "running" -> palette.accent
        "failed" -> palette.dangerAccent
        else -> palette.secondaryInk
    }
    val progressSuffix = when {
        step.cached -> "cached"
        step.machines != null && step.machines!!.total > 0 ->
            "${step.machines!!.done}/${step.machines!!.total}"
        step.total != null && step.total!! > 0L && step.bytes != null -> {
            val pct = ((step.bytes!! * 100L) / step.total!!).coerceIn(0L, 100L)
            "$pct%"
        }
        else -> null
    }
    val text = listOfNotNull(step.id.ifBlank { null }, step.state.ifBlank { null }, progressSuffix).joinToString(" · ")
    WorkbenchTag(label = text, accent = accent)
}

@Composable
private fun operationStateLabel(state: String): String = stringResource(
    when (state) {
        ExtensionOperation.Running -> R.string.spacepro_mkt_op_state_running
        ExtensionOperation.NeedsConsent -> R.string.spacepro_mkt_op_state_consent
        ExtensionOperation.Succeeded -> R.string.spacepro_mkt_op_state_succeeded
        ExtensionOperation.Failed -> R.string.spacepro_mkt_op_state_failed
        ExtensionOperation.Canceled -> R.string.spacepro_mkt_op_state_canceled
        else -> R.string.spacepro_state_unknown
    },
)

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialUninstallCard(
    prompt: SpatialUninstallPrompt,
    uninstalling: Boolean,
    onUpdateOptions: (keepData: Boolean, includeMembers: Boolean) -> Unit,
    onCancel: () -> Unit,
    onConfirm: (cascade: Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val depNames = remember(prompt.cascadeDependents) {
        prompt.cascadeDependents.map { it.label }.filter(String::isNotBlank).joinToString(", ")
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.55f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(
                if (prompt.awaitingCascade) R.string.spacepro_mkt_uninstall_cascade_title
                else R.string.spacepro_mkt_uninstall_title,
                prompt.extensionName,
            ),
            style = spatialSubtitleStyle(),
            color = palette.dangerAccent,
        )
        if (prompt.awaitingCascade) {
            Text(
                text = if (depNames.isNotEmpty()) {
                    stringResource(R.string.spacepro_mkt_uninstall_cascade_body, prompt.extensionName, depNames)
                } else {
                    stringResource(R.string.spacepro_mkt_uninstall_cascade_body_unnamed, prompt.extensionName)
                },
                style = spatialBodyStyle(),
                color = palette.primaryInk,
            )
        } else {
            Text(
                text = stringResource(R.string.spacepro_mkt_uninstall_body),
                style = spatialBodyStyle(),
                color = palette.primaryInk,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                SpatialWorktreeSwitchPill(
                    label = stringResource(R.string.spacepro_mkt_uninstall_keep_data),
                    checked = prompt.keepData,
                    onCheckedChange = { next -> onUpdateOptions(next, prompt.includeMembers) },
                    enabled = !uninstalling,
                )
                if (prompt.isPack) {
                    SpatialWorktreeSwitchPill(
                        label = stringResource(R.string.spacepro_mkt_uninstall_include_members),
                        checked = prompt.includeMembers,
                        onCheckedChange = { next -> onUpdateOptions(prompt.keepData, next) },
                        enabled = !uninstalling,
                    )
                }
            }
        }
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !uninstalling,
            )
            SpatialGitPillButton(
                label = stringResource(
                    when {
                        uninstalling -> R.string.spacepro_mkt_uninstalling
                        prompt.awaitingCascade -> R.string.spacepro_mkt_uninstall_cascade_confirm
                        else -> R.string.spacepro_mkt_uninstall_confirm
                    },
                ),
                onClick = { onConfirm(prompt.awaitingCascade) },
                enabled = !uninstalling && !prompt.resolvingPack,
                tone = SpatialGitButtonTone.DangerSolid,
            )
        }
    }
}

@Composable
internal fun SpatialPartialUninstallCard(
    report: SpatialPartialUninstallReport,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.5f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_mkt_partial_uninstall_title, report.extensionName),
            style = spatialSubtitleStyle(),
            color = palette.dangerAccent,
        )
        if (report.removed.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_mkt_partial_removed, report.removed.joinToString(", ")),
                style = spatialMetaStyle(),
                color = palette.primaryInk,
            )
        }
        report.failed.forEach { member ->
            Text(
                text = "• ${member.id}: ${member.error}",
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
        if (report.remaining.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_mkt_partial_remaining, report.remaining.joinToString(", ")),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@Composable
internal fun SpatialRemovalWarningsCard(
    notice: SpatialRemovalWarningsNotice,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.workingText.copy(alpha = 0.5f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = stringResource(R.string.spacepro_mkt_removal_warnings_title, notice.extensionName),
            style = spatialSubtitleStyle(),
            color = palette.workingText,
        )
        notice.warnings.forEach { warning ->
            Text(
                text = "• $warning",
                style = spatialMetaStyle(),
                color = palette.primaryInk,
            )
        }
        SpatialGitPillButton(
            label = stringResource(R.string.spacepro_close),
            onClick = onDismiss,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialExtensionMarketPane(
    marketsState: SpatialExtensionMarketsState,
    canInstall: Boolean,
    callbacks: ExtensionMarketsCallbacks,
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val catalog = marketsState.catalog
    val markets = catalog?.markets.orEmpty()
    val items = catalog?.extensions.orEmpty()
    val anyInstallBusy = marketsState.previewing ||
        marketsState.committingPreview ||
        marketsState.uninstalling ||
        marketsState.activeOperation?.active == true

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        marketsState.feedback?.let { fb ->
            SpatialMarketFeedbackBanner(
                feedback = fb,
                onDismiss = callbacks.onDismissFeedback,
            )
        }

        marketsState.partialUninstall?.let { report ->
            SpatialPartialUninstallCard(
                report = report,
                onDismiss = callbacks.onDismissPartialUninstall,
            )
        }

        marketsState.removalWarnings?.let { notice ->
            SpatialRemovalWarningsCard(
                notice = notice,
                onDismiss = callbacks.onDismissRemovalWarnings,
            )
        }

        marketsState.uninstallPrompt?.let { prompt ->
            SpatialUninstallCard(
                prompt = prompt,
                uninstalling = marketsState.uninstalling,
                onUpdateOptions = callbacks.onUpdateUninstallOptions,
                onCancel = callbacks.onDismissUninstallPrompt,
                onConfirm = callbacks.onConfirmUninstall,
            )
        }

        marketsState.activeOperation?.takeIf { marketsState.activePreview == null }?.let { op ->
            SpatialMarketOperationCard(
                operation = op,
                busy = marketsState.committingPreview,
                onRetry = callbacks.onRetryOperation,
                onCancel = callbacks.onCancelOperation,
            )
        }

        marketsState.activePreview?.let { preview ->
            SpatialMarketPreviewCard(
                preview = preview,
                committing = marketsState.committingPreview,
                onCancel = callbacks.onDismissPreview,
                onConfirm = callbacks.onConfirmPreview,
            )
        }

        // Left-aligned search & force-refresh controls (zero autoFocus).
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Box(modifier = Modifier.weight(1f)) {
                SpatialKnowledgeTextInput(
                    value = marketsState.searchQuery,
                    onValueChange = callbacks.onUpdateSearchQuery,
                    placeholder = stringResource(R.string.spacepro_mkt_search_placeholder),
                    enabled = true,
                )
            }
            if (marketsState.searchQuery.isNotEmpty()) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_ext_field_clear),
                    onClick = { callbacks.onUpdateSearchQuery("") },
                )
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_mkt_refresh_indexes),
                onClick = { callbacks.onRefreshCatalog(true) },
                enabled = !marketsState.catalogLoading && !marketsState.marketActionBusy,
            )
        }

        if (markets.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_mkt_filter_all),
                    onClick = { callbacks.onSelectMarket(null) },
                    tone = if (marketsState.selectedMarketId == null) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                    selected = marketsState.selectedMarketId == null,
                )
                markets.forEach { mkt ->
                    val selected = marketsState.selectedMarketId == mkt.id
                    SpatialGitPillButton(
                        label = mkt.label,
                        onClick = { callbacks.onSelectMarket(mkt.id) },
                        tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                        selected = selected,
                    )
                }
            }
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 140.dp),
        ) {
            item(key = "markets_registry") {
                SpatialMarketsRegistryCard(
                    markets = markets,
                    open = marketsState.marketsRegistryOpen,
                    canInstall = canInstall,
                    busy = marketsState.marketActionBusy,
                    addEpoch = marketsState.marketAddEpoch,
                    tokenEpoch = marketsState.marketTokenEpoch,
                    callbacks = callbacks,
                )
            }

            if (!marketsState.catalogError.isNullOrBlank()) {
                item(key = "catalog_error") {
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .readingSurface(fill = palette.dangerContainer)
                            .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
                            .padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        Text(
                            text = marketsState.catalogError,
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_retry),
                            onClick = { callbacks.onRefreshCatalog(false) },
                        )
                    }
                }
            }

            if (marketsState.catalogLoading && catalog == null) {
                item(key = "catalog_loading") {
                    WorkbenchEmptyCard(message = stringResource(R.string.spacepro_mkt_catalog_loading))
                }
            } else if (!marketsState.catalogError.isNullOrBlank() && catalog == null) {
                // Error card already rendered above.
            } else if (items.isEmpty()) {
                item(key = "catalog_empty") {
                    WorkbenchEmptyCard(
                        message = stringResource(
                            if (marketsState.searchQuery.isNotBlank()) R.string.spacepro_mkt_catalog_no_matches
                            else R.string.spacepro_mkt_catalog_empty,
                        ),
                    )
                }
            } else {
                catalog?.platform?.takeIf(String::isNotBlank)?.let { platform ->
                    item(key = "catalog_platform") {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            WorkbenchTag(
                                label = stringResource(R.string.spacepro_mkt_catalog_count, items.size),
                                accent = palette.accent,
                            )
                            WorkbenchTag(
                                label = stringResource(R.string.spacepro_mkt_platform_tag, platform),
                                accent = palette.secondaryInk,
                            )
                            if (!canInstall) {
                                WorkbenchTag(
                                    label = stringResource(R.string.spacepro_mkt_readonly_device_tag),
                                    accent = palette.workingText,
                                )
                            }
                        }
                    }
                }
                items(items, key = { "${it.market}:${it.id}" }) { ext ->
                    SpatialCatalogExtensionCard(
                        ext = ext,
                        canInstall = canInstall,
                        busy = anyInstallBusy,
                        isPreviewTarget = marketsState.previewing &&
                            marketsState.previewTargetMarket == ext.market &&
                            marketsState.previewTargetId == ext.id,
                        onInstall = { callbacks.onStartPreview(ext.market, ext.id, null) },
                        onUpgrade = {
                            callbacks.onStartPreview(
                                ext.market,
                                ext.id,
                                SpatialExtensionMarketsModel.installedExtensionId(ext),
                            )
                        },
                        onUninstall = {
                            callbacks.onOpenUninstallPrompt(
                                SpatialExtensionMarketsModel.installedExtensionId(ext),
                                ext.label,
                                null,
                            )
                        },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialMarketsRegistryCard(
    markets: List<ExtensionMarket>,
    open: Boolean,
    canInstall: Boolean,
    busy: Boolean,
    addEpoch: Long,
    tokenEpoch: Long,
    callbacks: ExtensionMarketsCallbacks,
) {
    val palette = LocalSpatialPalette.current
    val expandedState = stringResource(
        if (open) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    var addingMarket by rememberSaveable { mutableStateOf(false) }
    var specInput by rememberSaveable { mutableStateOf("") }
    // Market tokens are strictly write-only and live in transient remember (NEVER rememberSaveable or SpatialUiState).
    var addTokenInput by remember { mutableStateOf("") }
    var editingTokenMarketId by remember { mutableStateOf<String?>(null) }
    var tokenInput by remember { mutableStateOf("") }
    var revealToken by remember { mutableStateOf(false) }
    var confirmingRemoveId by remember { mutableStateOf<String?>(null) }
    var lastAddEpoch by remember { mutableStateOf(addEpoch) }
    var lastTokenEpoch by remember { mutableStateOf(tokenEpoch) }

    LaunchedEffect(addEpoch) {
        if (addEpoch > lastAddEpoch) {
            lastAddEpoch = addEpoch
            addingMarket = false
            specInput = ""
            addTokenInput = ""
        }
    }
    LaunchedEffect(tokenEpoch) {
        if (tokenEpoch > lastTokenEpoch) {
            lastTokenEpoch = tokenEpoch
            editingTokenMarketId = null
            tokenInput = ""
            revealToken = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Button(
                onClick = { callbacks.onSetMarketsRegistryOpen(!open) },
                size = ButtonDefaults.Regular,
                modifier = Modifier
                    .spatialCompactHitTarget()
                    .semantics { stateDescription = expandedState },
                colors = ButtonDefaults.buttonColors(
                    containerColor = if (open) palette.accentFill else palette.controlFill,
                    contentColor = if (open) palette.onAccent else palette.primaryInk,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_mkt_registry_toggle, markets.size),
                    style = spatialMetaStyle(),
                    maxLines = 1,
                )
            }
            if (open && canInstall && !addingMarket) {
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_mkt_add_cta),
                    onClick = {
                        addingMarket = true
                        confirmingRemoveId = null
                        editingTokenMarketId = null
                        tokenInput = ""
                    },
                    enabled = !busy,
                    tone = SpatialGitButtonTone.Primary,
                )
            }
        }

        if (!open) return

        if (addingMarket && canInstall) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_mkt_add_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.primaryInk,
                )
                SpatialKnowledgeTextInput(
                    value = specInput,
                    onValueChange = { specInput = it },
                    placeholder = stringResource(R.string.spacepro_mkt_add_spec_placeholder),
                    enabled = !busy,
                    monospace = true,
                )
                if (SpatialExtensionMarketsModel.isGitHubMarket(specInput)) {
                    SpatialSecretTextInput(
                        value = addTokenInput,
                        onValueChange = { addTokenInput = it },
                        placeholder = stringResource(R.string.spacepro_mkt_token_optional_placeholder),
                        reveal = false,
                        enabled = !busy,
                    )
                }
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_cancel),
                        onClick = {
                            addingMarket = false
                            specInput = ""
                            addTokenInput = ""
                        },
                        enabled = !busy,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_mkt_add_submit),
                        onClick = { callbacks.onAddMarket(specInput, addTokenInput.ifBlank { null }) },
                        enabled = !busy && specInput.trim().isNotEmpty(),
                        tone = SpatialGitButtonTone.Primary,
                    )
                }
            }
        }

        markets.forEach { mkt ->
            val sig = mkt.signature
            val sigLabel = when {
                sig == null || sig.unsigned -> stringResource(R.string.spacepro_mkt_sig_unsigned)
                sig.verified -> stringResource(R.string.spacepro_mkt_sig_signed)
                else -> stringResource(R.string.spacepro_mkt_sig_failed)
            }
            val sigAccent = when {
                sig == null || sig.unsigned -> palette.tertiaryInk
                sig.verified -> palette.positiveText
                else -> palette.dangerAccent
            }
            val fetchedLabel = SpatialExtensionMarketsModel.formatFetchedAt(mkt.fetchedAt)
            val isEditingToken = editingTokenMarketId == mkt.id
            val isConfirmingRemove = confirmingRemoveId == mkt.id

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = mkt.label,
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                    )
                    if (mkt.official) {
                        WorkbenchTag(label = stringResource(R.string.spacepro_mkt_official_tag), accent = palette.accent)
                    }
                    WorkbenchTag(label = sigLabel, accent = sigAccent)
                    WorkbenchTag(
                        label = stringResource(R.string.spacepro_mkt_ext_count_tag, mkt.extensions),
                        accent = palette.secondaryInk,
                    )
                    if (mkt.hasToken) {
                        WorkbenchTag(label = stringResource(R.string.spacepro_mkt_token_set_tag), accent = palette.positiveText)
                    }
                }

                val metaLine = listOfNotNull(
                    mkt.spec.takeIf { it.isNotBlank() && it != mkt.label },
                    fetchedLabel?.let { stringResource(R.string.spacepro_mkt_synced_at, it) },
                ).joinToString(" · ")
                if (metaLine.isNotEmpty()) {
                    Text(text = metaLine, style = spatialMetaStyle(), color = palette.tertiaryInk)
                }

                if (sig != null && sig.failed && !sig.detail.isNullOrBlank()) {
                    Text(text = sig.detail!!, style = spatialMetaStyle(), color = palette.dangerAccent)
                }
                if (!mkt.error.isNullOrBlank()) {
                    Text(text = mkt.error!!, style = spatialMetaStyle(), color = palette.dangerAccent)
                }

                if (canInstall) {
                    if (isEditingToken) {
                        SpatialSecretTextInput(
                            value = tokenInput,
                            onValueChange = { tokenInput = it },
                            placeholder = stringResource(R.string.spacepro_mkt_token_placeholder),
                            reveal = revealToken,
                            enabled = !busy,
                        )
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            SpatialGitPillButton(
                                label = stringResource(
                                    if (revealToken) R.string.spacepro_ext_secret_hide
                                    else R.string.spacepro_ext_secret_show,
                                ),
                                onClick = { revealToken = !revealToken },
                                enabled = !busy,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = {
                                    editingTokenMarketId = null
                                    tokenInput = ""
                                    revealToken = false
                                },
                                enabled = !busy,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_mkt_token_save_cta),
                                onClick = { callbacks.onSetMarketToken(mkt.id, tokenInput) },
                                enabled = !busy && tokenInput.trim().isNotEmpty(),
                                tone = SpatialGitButtonTone.Primary,
                            )
                            if (mkt.hasToken) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_mkt_token_clear_cta),
                                    onClick = { callbacks.onSetMarketToken(mkt.id, "") },
                                    enabled = !busy,
                                    tone = SpatialGitButtonTone.DangerSubtle,
                                )
                            }
                        }
                    } else if (isConfirmingRemove) {
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { confirmingRemoveId = null },
                                enabled = !busy,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_mkt_remove_confirm),
                                onClick = {
                                    confirmingRemoveId = null
                                    callbacks.onRemoveMarket(mkt.id)
                                },
                                enabled = !busy,
                                tone = SpatialGitButtonTone.DangerSolid,
                            )
                        }
                    } else {
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_workbench_refresh),
                                onClick = { callbacks.onRefreshMarket(mkt.id) },
                                enabled = !busy,
                            )
                            if (!mkt.official || mkt.hasToken) {
                                SpatialGitPillButton(
                                    label = stringResource(
                                        if (mkt.hasToken) R.string.spacepro_mkt_token_update_cta
                                        else R.string.spacepro_mkt_token_set_cta,
                                    ),
                                    onClick = {
                                        editingTokenMarketId = mkt.id
                                        tokenInput = ""
                                        revealToken = false
                                        confirmingRemoveId = null
                                    },
                                    enabled = !busy,
                                )
                            }
                            if (!mkt.official) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_mkt_remove_cta),
                                    onClick = {
                                        confirmingRemoveId = mkt.id
                                        editingTokenMarketId = null
                                        tokenInput = ""
                                    },
                                    enabled = !busy,
                                    tone = SpatialGitButtonTone.DangerSubtle,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialCatalogExtensionCard(
    ext: CatalogExtension,
    canInstall: Boolean,
    busy: Boolean,
    isPreviewTarget: Boolean,
    onInstall: () -> Unit,
    onUpgrade: () -> Unit,
    onUninstall: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val standing = remember(ext) { SpatialExtensionMarketsModel.standing(ext) }
    val actions = remember(ext, canInstall) { SpatialExtensionMarketsModel.actions(ext, canInstall) }
    val standingLabel = when (standing) {
        SpatialExtensionMarketsModel.CatalogStanding.Upgradable ->
            stringResource(R.string.spacepro_mkt_standing_upgradable)
        SpatialExtensionMarketsModel.CatalogStanding.Installed ->
            stringResource(R.string.spacepro_mkt_standing_installed)
        SpatialExtensionMarketsModel.CatalogStanding.InstalledElsewhere ->
            stringResource(R.string.spacepro_mkt_standing_elsewhere)
        SpatialExtensionMarketsModel.CatalogStanding.Unavailable ->
            stringResource(R.string.spacepro_mkt_standing_unavailable)
        SpatialExtensionMarketsModel.CatalogStanding.Available ->
            stringResource(R.string.spacepro_mkt_standing_available)
    }
    val standingAccent = when (standing) {
        SpatialExtensionMarketsModel.CatalogStanding.Upgradable -> palette.accent
        SpatialExtensionMarketsModel.CatalogStanding.Installed -> palette.positiveText
        SpatialExtensionMarketsModel.CatalogStanding.Unavailable -> palette.dangerAccent
        else -> palette.secondaryInk
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 20.dp, vertical = 16.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = ext.label,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            Text(
                text = standingLabel,
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = standingAccent,
                maxLines = 1,
            )
        }

        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            if (ext.version.isNotBlank()) {
                val versionLabel = if (ext.upgradable && !ext.installed.isNullOrBlank()) {
                    "v${ext.installed} → v${ext.version}"
                } else {
                    "v${ext.version}"
                }
                WorkbenchTag(label = versionLabel, accent = palette.accent)
            }
            if (!ext.marketName.isNullOrBlank()) {
                WorkbenchTag(label = ext.marketName!!, accent = palette.secondaryInk)
            }
            if (!ext.publisher.isNullOrBlank()) {
                WorkbenchTag(label = ext.publisher!!, accent = palette.tertiaryInk)
            }
            if (ext.permissions.isNotEmpty()) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_mkt_perm_count_tag, ext.permissions.size),
                    accent = palette.secondaryInk,
                )
            }
            ext.tags.orEmpty().take(3).forEach { tag ->
                WorkbenchTag(label = tag, accent = palette.tertiaryInk)
            }
        }

        if (!ext.description.isNullOrBlank()) {
            Text(
                text = ext.description!!,
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }

        if (!ext.problem.isNullOrBlank()) {
            Text(
                text = ext.problem!!,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        if (actions.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                actions.forEach { action ->
                    when (action) {
                        SpatialExtensionMarketsModel.CatalogAction.Install -> {
                            SpatialGitPillButton(
                                label = stringResource(
                                    if (isPreviewTarget) R.string.spacepro_mkt_previewing
                                    else R.string.spacepro_mkt_install_cta,
                                ),
                                onClick = onInstall,
                                enabled = !busy,
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                        SpatialExtensionMarketsModel.CatalogAction.Upgrade -> {
                            SpatialGitPillButton(
                                label = stringResource(
                                    if (isPreviewTarget) R.string.spacepro_mkt_previewing
                                    else R.string.spacepro_mkt_upgrade_cta,
                                ),
                                onClick = onUpgrade,
                                enabled = !busy,
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                        SpatialExtensionMarketsModel.CatalogAction.Uninstall -> {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_mkt_uninstall_cta),
                                onClick = onUninstall,
                                enabled = !busy,
                                tone = SpatialGitButtonTone.DangerSubtle,
                            )
                        }
                    }
                }
            }
        }
    }
}
