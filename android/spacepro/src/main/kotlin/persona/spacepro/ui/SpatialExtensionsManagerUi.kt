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
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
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
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.Machine
import persona.core.contracts.api.ExtensionContribution
import persona.core.contracts.api.ExtensionDependency
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionField
import persona.core.contracts.api.ExtensionNodeState
import persona.core.contracts.api.ExtensionPackMember
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionSecret
import persona.core.contracts.api.HandoffRule
import persona.core.contracts.api.supportsExtensionSecretReferences
import persona.core.contracts.generated.ExtensionScheduleState
import persona.core.contracts.generated.ExtensionScheduleView
import persona.spacepro.R
import persona.spacepro.state.SpatialExtensionCascadePrompt
import persona.spacepro.state.SpatialExtensionConfigConflict
import persona.spacepro.state.SpatialExtensionFeedback
import persona.spacepro.state.SpatialExtensionMarketsState
import persona.spacepro.state.SpatialExtensionNoticeKind
import persona.spacepro.state.SpatialExtensionsModel
import persona.spacepro.state.SpatialExtensionsState

/** Callbacks for Wave 33 Native Extensions Manager. */
@Immutable
data class ExtensionsWorkbenchCallbacks(
    val onOpenExtension: (String) -> Unit = {},
    val onReloadExtension: () -> Unit = {},
    val onCloseExtension: () -> Unit = {},
    val onDismissFeedback: () -> Unit = {},
    val onDismissCascade: () -> Unit = {},
    val onRefreshGlobalAutoUpgrades: () -> Unit = {},
    val onSetGlobalAutoUpgrades: (Boolean) -> Unit = {},
    val onSetEnabled: (id: String, enabled: Boolean, cascade: Boolean, packConfirmed: Boolean) -> Unit = { _, _, _, _ -> },
    val onSetAutoUpgrade: (id: String, auto: Boolean) -> Unit = { _, _ -> },
    val onSetContribution: (id: String, point: String, contributionId: String, enabled: Boolean) -> Unit = { _, _, _, _ -> },
    val onUpdateDraftField: (path: List<String>, value: JsonElement?) -> Unit = { _, _ -> },
    val onSaveFieldImmediately: (id: String, path: List<String>, value: JsonElement?) -> Unit = { _, _, _ -> },
    val onUpdateDraftNumber: (path: List<String>, rawText: String, integer: Boolean) -> Unit = { _, _, _ -> },
    val onResetDraft: () -> Unit = {},
    val onSaveConfig: (id: String) -> Unit = {},
    val onDiscardConflictAndReload: (id: String) -> Unit = {},
    val onSetSecret: (id: String, name: String, value: String, isReference: Boolean) -> Unit = { _, _, _, _ -> },
    val onClearSecret: (id: String, name: String) -> Unit = { _, _ -> },
    val onRemoveHandoffRule: (id: String, ruleId: String) -> Unit = { _, _ -> },
)

@Composable
internal fun SpatialExtensionFeedbackBanner(
    feedback: SpatialExtensionFeedback,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val headline = when (feedback.noticeKind) {
        SpatialExtensionNoticeKind.Enabled -> stringResource(R.string.spacepro_ext_notice_enabled)
        SpatialExtensionNoticeKind.Disabled -> stringResource(R.string.spacepro_ext_notice_disabled)
        SpatialExtensionNoticeKind.CascadeDisabled -> stringResource(R.string.spacepro_ext_notice_cascade_disabled)
        SpatialExtensionNoticeKind.AutoUpgradeSaved -> stringResource(R.string.spacepro_ext_notice_auto_upgrade_saved)
        SpatialExtensionNoticeKind.GlobalAutoUpgradeSaved -> stringResource(R.string.spacepro_ext_notice_global_auto_saved)
        SpatialExtensionNoticeKind.ContributionSaved -> stringResource(R.string.spacepro_ext_notice_contribution_saved)
        SpatialExtensionNoticeKind.ConfigSaved -> stringResource(R.string.spacepro_ext_notice_config_saved)
        SpatialExtensionNoticeKind.ConfigConflict -> stringResource(R.string.spacepro_ext_notice_config_conflict)
        SpatialExtensionNoticeKind.SecretSaved -> stringResource(R.string.spacepro_ext_notice_secret_saved)
        SpatialExtensionNoticeKind.SecretCleared -> stringResource(R.string.spacepro_ext_notice_secret_cleared)
        SpatialExtensionNoticeKind.HandoffRuleRemoved -> stringResource(R.string.spacepro_ext_notice_handoff_removed)
        SpatialExtensionNoticeKind.Unsupported -> stringResource(R.string.spacepro_ext_err_unsupported)
        null -> stringResource(R.string.spacepro_ext_err_failed)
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

@Composable
internal fun SpatialGlobalAutoUpgradesCard(
    enabled: Boolean,
    toggling: Boolean,
    onToggle: (Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        SpatialWorktreeSwitchPill(
            label = stringResource(R.string.spacepro_ext_global_auto_upgrade_title),
            checked = enabled,
            onCheckedChange = onToggle,
            enabled = !toggling,
        )
        Text(
            text = stringResource(R.string.spacepro_ext_global_auto_upgrade_subtitle),
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            modifier = Modifier.weight(1f),
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun SpatialExtensionDetailPane(
    extensionId: String,
    extensionsState: SpatialExtensionsState,
    machines: List<Machine>,
    hubFeatures: Set<String>,
    callbacks: ExtensionsWorkbenchCallbacks,
    marketsState: SpatialExtensionMarketsState = SpatialExtensionMarketsState(),
    canInstall: Boolean = false,
    marketsCallbacks: ExtensionMarketsCallbacks = ExtensionMarketsCallbacks(),
    modifier: Modifier = Modifier,
) {
    val palette = LocalSpatialPalette.current
    val detail = extensionsState.selectedDetail
    val secretRefsSupported = remember(hubFeatures) { supportsExtensionSecretReferences(hubFeatures) }
    val anyMarketBusy = marketsState.previewing ||
        marketsState.committingPreview ||
        marketsState.uninstalling ||
        marketsState.activeOperation?.active == true
    val anyMutationBusy = extensionsState.mutatingExtension ||
        extensionsState.savingConfig ||
        extensionsState.mutatingContributionKeys.isNotEmpty() ||
        extensionsState.mutatingSecretNames.isNotEmpty() ||
        extensionsState.removingHandoffIds.isNotEmpty() ||
        anyMarketBusy

    Column(
        modifier = modifier,
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        // Left-aligned header actions keep all controls comfortably inside the stereo viewport.
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Button(
                onClick = callbacks.onCloseExtension,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.controlFill,
                    contentColor = palette.primaryInk,
                ),
            ) {
                Text(stringResource(R.string.spacepro_web_back), style = spatialMetaStyle(), maxLines = 1)
            }
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_workbench_refresh),
                onClick = callbacks.onReloadExtension,
                enabled = !extensionsState.detailLoading && !anyMutationBusy,
            )
            Text(
                text = detail?.extension?.name?.ifBlank { extensionId } ?: extensionId,
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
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

        marketsState.uninstallPrompt?.takeIf { it.extensionId == extensionId }?.let { prompt ->
            SpatialUninstallCard(
                prompt = prompt,
                uninstalling = marketsState.uninstalling,
                onUpdateOptions = marketsCallbacks.onUpdateUninstallOptions,
                onCancel = marketsCallbacks.onDismissUninstallPrompt,
                onConfirm = marketsCallbacks.onConfirmUninstall,
            )
        }

        val matchesActivePreview = marketsState.previewUpgradeOf == extensionId ||
            marketsState.previewTargetId == extensionId ||
            marketsState.activePreview?.manifest?.id == extensionId ||
            marketsState.activeOperation?.extension == extensionId

        if (matchesActivePreview) {
            marketsState.activeOperation?.takeIf { marketsState.activePreview == null }?.let { op ->
                SpatialMarketOperationCard(
                    operation = op,
                    busy = marketsState.committingPreview,
                    onRetry = marketsCallbacks.onRetryOperation,
                    onCancel = marketsCallbacks.onCancelOperation,
                )
            }
            marketsState.activePreview?.let { preview ->
                SpatialMarketPreviewCard(
                    preview = preview,
                    committing = marketsState.committingPreview,
                    onCancel = marketsCallbacks.onDismissPreview,
                    onConfirm = marketsCallbacks.onConfirmPreview,
                )
            }
        }

        extensionsState.pendingCascade?.takeIf { it.extensionId == extensionId }?.let { cascade ->
            SpatialExtensionCascadeCard(
                prompt = cascade,
                busy = anyMutationBusy,
                onCancel = callbacks.onDismissCascade,
                // Pack prompt sends cascade=false with packConfirmed=true so the hub can still raise
                // 409 has_dependents if unrelated extensions depend on the pack or its members.
                onConfirm = { callbacks.onSetEnabled(extensionId, false, !cascade.isPack, true) },
            )
        }

        if (extensionsState.detailLoading && detail == null) {
            WorkbenchEmptyCard(message = stringResource(R.string.spacepro_ext_detail_loading))
            return
        }

        if (detail == null) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .readingSurface(fill = palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.CardRadius))
                    .padding(16.dp),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Text(
                    text = extensionsState.detailError ?: stringResource(R.string.spacepro_ext_err_load),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                SpatialGitPillButton(
                    label = stringResource(R.string.spacepro_retry),
                    onClick = callbacks.onReloadExtension,
                )
            }
            return
        }

        LazyColumn(
            modifier = Modifier.weight(1f).fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            contentPadding = PaddingValues(bottom = 140.dp),
        ) {
            item(key = "ext_overview") {
                SpatialExtensionOverviewCard(
                    detail = detail,
                    mutating = anyMutationBusy,
                    canInstall = canInstall,
                    onSetEnabled = { next -> callbacks.onSetEnabled(extensionId, next, false, false) },
                    onSetAutoUpgrade = { next -> callbacks.onSetAutoUpgrade(extensionId, next) },
                    onUpgrade = { market, marketExtId ->
                        marketsCallbacks.onStartPreview(market, marketExtId, extensionId)
                    },
                    onUninstall = {
                        marketsCallbacks.onOpenUninstallPrompt(
                            extensionId,
                            detail.extension.name.ifBlank { extensionId },
                            detail.extensionPack.isNotEmpty(),
                        )
                    },
                )
            }

            if (detail.form.isNotEmpty()) {
                item(key = "ext_config") {
                    SpatialExtensionConfigCard(
                        extensionId = extensionId,
                        detail = detail,
                        extensionsState = extensionsState,
                        anyMutationBusy = anyMutationBusy,
                        machines = machines,
                        onUpdateField = callbacks.onUpdateDraftField,
                        onSaveFieldImmediately = { path, value ->
                            callbacks.onSaveFieldImmediately(extensionId, path, value)
                        },
                        onUpdateNumber = callbacks.onUpdateDraftNumber,
                        onReset = callbacks.onResetDraft,
                        onSave = { callbacks.onSaveConfig(extensionId) },
                        onDiscardConflict = { callbacks.onDiscardConflictAndReload(extensionId) },
                    )
                }
            }

            if (detail.secrets.isNotEmpty()) {
                item(key = "ext_secrets") {
                    SpatialExtensionSecretsCard(
                        extensionId = extensionId,
                        readOnly = detail.readOnly,
                        anyMutationBusy = anyMutationBusy,
                        secrets = detail.secrets,
                        secretSaveEpoch = extensionsState.secretSaveEpoch,
                        secretReferencesSupported = secretRefsSupported,
                        onSaveSecret = { name, value, isRef ->
                            callbacks.onSetSecret(extensionId, name, value, isRef)
                        },
                        onClearSecret = { name ->
                            callbacks.onClearSecret(extensionId, name)
                        },
                    )
                }
            }

            if (!detail.contributions.isNullOrEmpty()) {
                item(key = "ext_contributions") {
                    SpatialExtensionContributionsCard(
                        readOnly = detail.readOnly,
                        anyMutationBusy = anyMutationBusy,
                        contributions = detail.contributions.orEmpty(),
                        onToggle = { point, contribId, enabled ->
                            callbacks.onSetContribution(extensionId, point, contribId, enabled)
                        },
                    )
                }
            }

            if (!detail.schedules.isNullOrEmpty()) {
                item(key = "ext_schedules") {
                    SpatialExtensionSchedulesCard(
                        extensionId = extensionId,
                        schedules = detail.schedules.orEmpty(),
                    )
                }
            }

            if (detail.permissions.isNotEmpty() || detail.depends.isNotEmpty() || detail.extensionPack.isNotEmpty()) {
                item(key = "ext_permissions_deps") {
                    SpatialExtensionPermissionsAndDepsCard(
                        extensionId = extensionId,
                        permissions = detail.permissions,
                        depends = detail.depends,
                        packMembers = detail.extensionPack,
                    )
                }
            }

            if (detail.handoffRules.isNotEmpty()) {
                item(key = "ext_handoff_rules") {
                    SpatialExtensionHandoffRulesCard(
                        rules = detail.handoffRules,
                        anyMutationBusy = anyMutationBusy,
                        onRemoveRule = { ruleId -> callbacks.onRemoveHandoffRule(extensionId, ruleId) },
                    )
                }
            }
        }
    }
}

@Composable
private fun SpatialExtensionCascadeCard(
    prompt: SpatialExtensionCascadePrompt,
    busy: Boolean,
    onCancel: () -> Unit,
    onConfirm: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val names = remember(prompt.dependents) {
        prompt.dependents.map { it.label }.filter(String::isNotBlank).joinToString(", ")
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.dangerContainer)
            .border(1.dp, palette.dangerAccent.copy(alpha = 0.5f), RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(
                if (prompt.isPack) R.string.spacepro_ext_cascade_pack_title
                else R.string.spacepro_ext_cascade_title,
            ),
            style = spatialSubtitleStyle(),
            color = palette.dangerAccent,
        )
        Text(
            text = if (names.isNotEmpty()) {
                stringResource(
                    if (prompt.isPack) R.string.spacepro_ext_cascade_pack_body
                    else R.string.spacepro_ext_cascade_body,
                    prompt.extensionName,
                    names,
                )
            } else {
                stringResource(R.string.spacepro_ext_cascade_body_unnamed, prompt.extensionName)
            },
            style = spatialBodyStyle(),
            color = palette.primaryInk,
        )
        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
            SpatialGitPillButton(
                label = stringResource(R.string.spacepro_cancel),
                onClick = onCancel,
                enabled = !busy,
            )
            SpatialGitPillButton(
                label = stringResource(
                    if (prompt.isPack) R.string.spacepro_ext_cascade_pack_confirm
                    else R.string.spacepro_ext_cascade_confirm,
                ),
                onClick = onConfirm,
                enabled = !busy,
                tone = SpatialGitButtonTone.DangerSolid,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionOverviewCard(
    detail: ExtensionDetail,
    mutating: Boolean,
    canInstall: Boolean,
    onSetEnabled: (Boolean) -> Unit,
    onSetAutoUpgrade: (Boolean) -> Unit,
    onUpgrade: (market: String, marketExtId: String) -> Unit,
    onUninstall: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val ext = detail.extension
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
    val currentlyEnabled = ext.enabled ?: (ext.status.trim().lowercase() != "disabled")

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            StatusDot(color = statusDot, size = 10.dp)
            Text(
                text = extensionStatusLabel(ext.status),
                style = spatialSubtitleStyle(),
                color = statusInk,
            )
            if (!ext.version.isNullOrBlank()) {
                WorkbenchTag(label = "v${ext.version}", accent = palette.secondaryInk)
            }
            if (detail.readOnly) {
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_ext_readonly_badge),
                    accent = palette.workingText,
                )
            }
        }

        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            if (ext.kind.isNotBlank()) {
                WorkbenchTag(label = extensionKindLabel(ext.kind), accent = palette.accent)
            }
            if (!ext.source.isNullOrBlank()) {
                WorkbenchTag(label = extensionSourceLabel(ext.source!!), accent = palette.tertiaryInk)
            }
            if (!detail.publisher.isNullOrBlank()) {
                WorkbenchTag(label = detail.publisher!!, accent = palette.secondaryInk)
            }
            ext.nodeStatus?.takeIf { it.total > 0 }?.let { ns ->
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_extensions_nodes_running, ns.running, ns.total),
                    accent = if (ns.abnormal > 0) palette.workingText else palette.unreadText,
                )
            }
        }

        if (!ext.description.isNullOrBlank()) {
            Text(
                text = ext.description!!,
                style = spatialBodyStyle(),
                color = palette.primaryInk,
            )
        }

        if (detail.readOnly) {
            Text(
                text = stringResource(R.string.spacepro_ext_readonly_note),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                SpatialWorktreeSwitchPill(
                    label = stringResource(R.string.spacepro_ext_enabled_switch),
                    checked = currentlyEnabled,
                    onCheckedChange = onSetEnabled,
                    enabled = !mutating,
                )
                if (detail.fromMarket && ext.autoUpgrade != null) {
                    SpatialWorktreeSwitchPill(
                        label = stringResource(R.string.spacepro_ext_auto_upgrade_switch),
                        checked = ext.autoUpgrade == true,
                        onCheckedChange = onSetAutoUpgrade,
                        enabled = !mutating,
                    )
                }
            }
            if (detail.fromMarket && !ext.autoUpgradePaused.isNullOrBlank()) {
                val pausedText = when (ext.autoUpgradePaused) {
                    "disabled" -> stringResource(R.string.spacepro_ext_auto_upgrade_paused_disabled)
                    "market_removed" -> stringResource(R.string.spacepro_ext_auto_upgrade_paused_market)
                    else -> stringResource(R.string.spacepro_ext_auto_upgrade_paused_other)
                }
                Text(
                    text = pausedText,
                    style = spatialMetaStyle(),
                    color = palette.tertiaryInk,
                )
            }
            val marketManaged = detail.fromMarket && ext.attached == null && canInstall
            val upgrade = ext.upgrade?.takeIf { it.market.isNotBlank() && it.to.isNotBlank() && it.state != "incompatible" }
            if (marketManaged) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    if (upgrade != null) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_mkt_upgrade_to_cta, upgrade.to),
                            onClick = { onUpgrade(upgrade.market, upgrade.marketId.ifBlank { ext.id }) },
                            enabled = !mutating,
                            tone = SpatialGitButtonTone.Primary,
                        )
                    }
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_mkt_uninstall_cta),
                        onClick = onUninstall,
                        enabled = !mutating,
                        tone = SpatialGitButtonTone.DangerSubtle,
                    )
                }
            }
        }

        if (!ext.error.isNullOrBlank()) {
            Text(
                text = ext.error!!,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }

        ext.needsSetup?.filter(String::isNotBlank)?.takeIf { it.isNotEmpty() }?.let { steps ->
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_extensions_needs_setup_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.workingText,
                )
                steps.forEach { step ->
                    Text(
                        text = "• $step",
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
            }
        }

        ext.warnings?.filter(String::isNotBlank)?.forEach { warning ->
            Text(
                text = warning,
                style = spatialMetaStyle(),
                color = palette.workingText,
            )
        }

        ext.nodes?.takeIf { it.isNotEmpty() }?.let { nodes ->
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = stringResource(R.string.spacepro_ext_nodes_section_title),
                    style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    nodes.forEach { node ->
                        NodeProgramChip(node = node)
                    }
                }
            }
        }
    }
}

@Composable
private fun NodeProgramChip(node: ExtensionNodeState) {
    val palette = LocalSpatialPalette.current
    val accent = when (node.state.trim().lowercase()) {
        "running" -> palette.positiveText
        "starting" -> palette.accent
        "error", "lease_expired", "outdated" -> palette.dangerAccent
        else -> palette.secondaryInk
    }
    val suffix = listOfNotNull(
        node.state.takeIf(String::isNotBlank),
        node.version?.takeIf(String::isNotBlank)?.let { "v$it" },
    ).joinToString(" · ")
    WorkbenchTag(
        label = if (suffix.isNotEmpty()) "${node.machineId} ($suffix)" else node.machineId,
        accent = accent,
    )
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionConfigCard(
    extensionId: String,
    detail: ExtensionDetail,
    extensionsState: SpatialExtensionsState,
    anyMutationBusy: Boolean,
    machines: List<Machine>,
    onUpdateField: (List<String>, JsonElement?) -> Unit,
    onSaveFieldImmediately: (List<String>, JsonElement?) -> Unit,
    onUpdateNumber: (List<String>, String, Boolean) -> Unit,
    onReset: () -> Unit,
    onSave: () -> Unit,
    onDiscardConflict: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val dirty = remember(detail, extensionsState.draftConfig, extensionsState.numberErrors) {
        SpatialExtensionsModel.isDirty(detail, extensionsState.draftConfig, extensionsState.numberErrors)
    }
    val conflict: SpatialExtensionConfigConflict? =
        extensionsState.configConflict?.takeIf { it.extensionId == extensionId }
    val canSave = !detail.readOnly &&
        (dirty || conflict != null) &&
        extensionsState.numberErrors.isEmpty() &&
        !anyMutationBusy

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_ext_config_title),
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
        )

        if (conflict != null) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.dangerContainer)
                    .border(1.dp, palette.dangerAccent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_ext_conflict_banner_body),
                    style = spatialMetaStyle(),
                    color = palette.dangerAccent,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_ext_conflict_apply_cta),
                        onClick = onSave,
                        enabled = canSave,
                        tone = SpatialGitButtonTone.Primary,
                    )
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_ext_conflict_discard_cta),
                        onClick = onDiscardConflict,
                        enabled = !anyMutationBusy,
                        tone = SpatialGitButtonTone.DangerSubtle,
                    )
                }
            }
        }

        detail.form.forEach { field ->
            SpatialExtensionFieldView(
                extensionId = extensionId,
                field = field,
                path = listOf(field.name),
                readOnly = detail.readOnly || anyMutationBusy,
                extensionsState = extensionsState,
                machines = machines,
                onUpdateField = onUpdateField,
                onSaveFieldImmediately = onSaveFieldImmediately,
                onUpdateNumber = onUpdateNumber,
            )
        }

        if (!detail.readOnly) {
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                if (dirty) {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_ext_config_reset_cta),
                        onClick = onReset,
                        enabled = !anyMutationBusy,
                    )
                }
                SpatialGitPillButton(
                    label = stringResource(
                        if (extensionsState.savingConfig) R.string.spacepro_ext_config_saving
                        else R.string.spacepro_ext_config_save_cta,
                    ),
                    onClick = onSave,
                    enabled = canSave,
                    tone = SpatialGitButtonTone.Primary,
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionFieldView(
    extensionId: String,
    field: ExtensionField,
    path: List<String>,
    readOnly: Boolean,
    extensionsState: SpatialExtensionsState,
    machines: List<Machine>,
    onUpdateField: (List<String>, JsonElement?) -> Unit,
    onSaveFieldImmediately: (List<String>, JsonElement?) -> Unit,
    onUpdateNumber: (List<String>, String, Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val dotted = remember(path) { SpatialExtensionsModel.fieldPath(path) }
    val rawValue = SpatialExtensionsModel.valueAt(extensionsState.draftConfig, path)
    val effectiveValue = rawValue ?: field.fallback
    val fieldError = extensionsState.fieldErrors[dotted]
    val numberErrKind = extensionsState.numberErrors[dotted]
    val labelText = if (field.required == true && field.fallback == null) {
        "${field.label} *"
    } else {
        field.label
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = labelText,
            style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
            color = palette.primaryInk,
        )
        if (!field.description.isNullOrBlank()) {
            Text(
                text = field.description!!,
                style = spatialMetaStyle(),
                color = palette.tertiaryInk,
            )
        }

        when {
            field.isEntryList || field.isObjectList -> {
                val count = (effectiveValue as? JsonArray)?.size ?: 0
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_ext_complex_list_preserved, count),
                    accent = palette.secondaryInk,
                )
            }

            field.type == "object" && !field.fields.isNullOrEmpty() -> {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.cardSurface)
                        .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(12.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    field.fields.orEmpty().forEach { child ->
                        SpatialExtensionFieldView(
                            extensionId = extensionId,
                            field = child,
                            path = path + child.name,
                            readOnly = readOnly,
                            extensionsState = extensionsState,
                            machines = machines,
                            onUpdateField = onUpdateField,
                            onSaveFieldImmediately = onSaveFieldImmediately,
                            onUpdateNumber = onUpdateNumber,
                        )
                    }
                }
            }

            field.type == "object" -> {
                val count = (effectiveValue as? JsonObject)?.size ?: 0
                WorkbenchTag(
                    label = stringResource(R.string.spacepro_ext_complex_list_preserved, count),
                    accent = palette.secondaryInk,
                )
            }

            field.type == "boolean" -> {
                val checked = (effectiveValue as? JsonPrimitive)?.booleanOrNull == true
                var pendingConfirm by rememberSaveable(extensionId, dotted) { mutableStateOf(false) }
                SpatialWorktreeSwitchPill(
                    label = field.label,
                    checked = checked,
                    onCheckedChange = { next ->
                        if (field.asksFirst(next)) {
                            pendingConfirm = true
                        } else {
                            pendingConfirm = false
                            onUpdateField(path, JsonPrimitive(next))
                        }
                    },
                    enabled = !readOnly,
                )
                if (pendingConfirm && !field.confirm.isNullOrBlank()) {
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
                            text = field.confirm!!,
                            style = spatialMetaStyle(),
                            color = palette.primaryInk,
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { pendingConfirm = false },
                                enabled = !readOnly,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_ext_field_confirm_enable),
                                onClick = {
                                    pendingConfirm = false
                                    onUpdateField(path, JsonPrimitive(true))
                                },
                                enabled = !readOnly,
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                    }
                }
            }

            !field.enum.isNullOrEmpty() -> {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    field.enum.orEmpty().forEach { choice ->
                        val selected = effectiveValue == choice.value
                        SpatialGitPillButton(
                            label = choice.label,
                            onClick = { onUpdateField(path, choice.value) },
                            enabled = !readOnly,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                    if (field.required != true && rawValue != null) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_ext_field_clear),
                            onClick = { onUpdateField(path, null) },
                            enabled = !readOnly,
                        )
                    }
                }
            }

            field.picksMachine -> {
                val currentMachineId = (effectiveValue as? JsonPrimitive)?.contentOrNull.orEmpty()
                val osFilter = field.os.orEmpty()
                val matchingMachines = remember(machines, osFilter) {
                    machines.filter { m ->
                        osFilter.isEmpty() || m.os?.trim()?.lowercase() in osFilter.map(String::lowercase)
                    }
                }
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (currentMachineId.isNotBlank() && matchingMachines.none { it.id == currentMachineId }) {
                        SpatialGitPillButton(
                            label = "$currentMachineId (?)",
                            onClick = {},
                            enabled = false,
                            tone = SpatialGitButtonTone.Primary,
                            selected = true,
                        )
                    }
                    matchingMachines.forEach { m ->
                        val selected = currentMachineId == m.id
                        SpatialGitPillButton(
                            label = m.displayName.ifBlank { m.id },
                            onClick = { onUpdateField(path, JsonPrimitive(m.id)) },
                            enabled = !readOnly,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                    if (field.required != true && rawValue != null) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_ext_field_clear),
                            onClick = { onUpdateField(path, null) },
                            enabled = !readOnly,
                        )
                    }
                }
            }

            field.type == "array" && field.items?.machines == true -> {
                val selectedIds = (effectiveValue as? JsonArray).orEmpty()
                    .mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
                val osFilter = field.items?.os.orEmpty()
                val matchingMachines = remember(machines, osFilter) {
                    machines.filter { m ->
                        osFilter.isEmpty() || m.os?.trim()?.lowercase() in osFilter.map(String::lowercase)
                    }
                }
                val unknownSelected = selectedIds.filter { id -> matchingMachines.none { it.id == id } }
                var pendingMachineConfirmId by rememberSaveable(extensionId, dotted) { mutableStateOf<String?>(null) }
                Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        matchingMachines.forEach { m ->
                            val isOn = m.id in selectedIds
                            SpatialWorktreeSwitchPill(
                                label = m.displayName.ifBlank { m.id },
                                checked = isOn,
                                onCheckedChange = { next ->
                                    if (field.asksFirst(next)) {
                                        pendingMachineConfirmId = m.id
                                    } else {
                                        pendingMachineConfirmId = null
                                        onSaveFieldImmediately(path, SpatialExtensionsModel.toggleMachineSelection(selectedIds, m.id, next))
                                    }
                                },
                                enabled = !readOnly,
                            )
                        }
                        unknownSelected.forEach { unknownId ->
                            SpatialWorktreeSwitchPill(
                                label = unknownId,
                                checked = true,
                                onCheckedChange = { next ->
                                    onSaveFieldImmediately(path, SpatialExtensionsModel.toggleMachineSelection(selectedIds, unknownId, next))
                                },
                                enabled = !readOnly,
                            )
                        }
                    }
                    val confirmTargetId = pendingMachineConfirmId
                    if (confirmTargetId != null && !field.confirm.isNullOrBlank()) {
                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.cardSurface)
                                .border(1.dp, palette.accent.copy(alpha = 0.45f), RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(12.dp),
                            verticalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            Text(text = field.confirm!!, style = spatialMetaStyle(), color = palette.primaryInk)
                            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_cancel),
                                    onClick = { pendingMachineConfirmId = null },
                                    enabled = !readOnly,
                                )
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_ext_field_confirm_enable),
                                    onClick = {
                                        pendingMachineConfirmId = null
                                        onSaveFieldImmediately(
                                            path,
                                            SpatialExtensionsModel.toggleMachineSelection(selectedIds, confirmTargetId, true),
                                        )
                                    },
                                    enabled = !readOnly,
                                    tone = SpatialGitButtonTone.Primary,
                                )
                            }
                        }
                    }
                }
            }

            field.type == "array" && !field.items?.enum.isNullOrEmpty() -> {
                val selectedValues = (effectiveValue as? JsonArray).orEmpty()
                    .mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    field.items?.enum.orEmpty().forEach { choice ->
                        val choiceStr = (choice.value as? JsonPrimitive)?.contentOrNull.orEmpty()
                        val selected = choiceStr in selectedValues
                        SpatialGitPillButton(
                            label = choice.label,
                            onClick = {
                                onUpdateField(
                                    path,
                                    SpatialExtensionsModel.toggleChoiceSelection(selectedValues, choiceStr, !selected),
                                )
                            },
                            enabled = !readOnly,
                            tone = if (selected) SpatialGitButtonTone.Primary else SpatialGitButtonTone.Neutral,
                            selected = selected,
                        )
                    }
                }
            }

            field.type == "array" -> {
                val joined = (rawValue as? JsonArray).orEmpty()
                    .mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
                    .joinToString(", ")
                var localArrayText by rememberSaveable(extensionId, dotted, extensionsState.configSaveEpoch) {
                    mutableStateOf(joined)
                }
                LaunchedEffect(joined) {
                    val parsedLocal = SpatialExtensionsModel.parseStringArrayInput(localArrayText, field.uniqueItems == true)
                    val parsedState = SpatialExtensionsModel.parseStringArrayInput(joined, field.uniqueItems == true)
                    if (parsedLocal != parsedState) {
                        localArrayText = joined
                    }
                }
                SpatialKnowledgeTextInput(
                    value = localArrayText,
                    onValueChange = { next ->
                        localArrayText = next
                        onUpdateField(path, SpatialExtensionsModel.parseStringArrayInput(next, field.uniqueItems == true))
                    },
                    placeholder = stringResource(R.string.spacepro_ext_array_placeholder),
                    enabled = !readOnly,
                )
            }

            field.type == "integer" || field.type == "number" -> {
                val isInteger = field.type == "integer"
                val shownText = extensionsState.numberInputs[dotted]
                    ?: (rawValue as? JsonPrimitive)?.contentOrNull.orEmpty()
                val currentLong = (rawValue as? JsonPrimitive)?.contentOrNull?.toDoubleOrNull()?.toLong()
                val fallbackPlaceholder = (field.fallback as? JsonPrimitive)?.contentOrNull
                    ?.let { stringResource(R.string.spacepro_ext_field_default_hint, it) }
                    ?: stringResource(R.string.spacepro_ext_field_not_set)
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Box(modifier = Modifier.weight(1f)) {
                        SpatialKnowledgeTextInput(
                            value = shownText,
                            onValueChange = { next -> onUpdateNumber(path, next, isInteger) },
                            placeholder = fallbackPlaceholder,
                            enabled = !readOnly,
                            monospace = true,
                        )
                    }
                    if (isInteger) {
                        SpatialGitPillButton(
                            label = "−",
                            onClick = {
                                val next = SpatialExtensionsModel.stepInteger(field, currentLong, up = false)
                                onUpdateField(path, JsonPrimitive(next))
                            },
                            enabled = !readOnly,
                        )
                        SpatialGitPillButton(
                            label = "+",
                            onClick = {
                                val next = SpatialExtensionsModel.stepInteger(field, currentLong, up = true)
                                onUpdateField(path, JsonPrimitive(next))
                            },
                            enabled = !readOnly,
                        )
                    }
                }
            }

            else -> {
                val textValue = (rawValue as? JsonPrimitive)?.contentOrNull.orEmpty()
                val fallbackPlaceholder = (field.fallback as? JsonPrimitive)?.contentOrNull
                    ?.takeIf(String::isNotBlank)
                    ?.let { stringResource(R.string.spacepro_ext_field_default_hint, it) }
                    ?: stringResource(R.string.spacepro_ext_field_not_set)
                SpatialKnowledgeTextInput(
                    value = textValue,
                    onValueChange = { next ->
                        val cleaned = next.ifEmpty { null }
                        onUpdateField(path, cleaned?.let(::JsonPrimitive))
                    },
                    placeholder = fallbackPlaceholder,
                    enabled = !readOnly,
                    monospace = field.format == "uri" || field.format == "hostname",
                )
            }
        }

        if (numberErrKind != null) {
            Text(
                text = stringResource(
                    if (numberErrKind == "integer") R.string.spacepro_ext_err_integer
                    else R.string.spacepro_ext_err_number,
                ),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        } else if (!fieldError.isNullOrBlank()) {
            Text(
                text = fieldError,
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionSecretsCard(
    extensionId: String,
    readOnly: Boolean,
    anyMutationBusy: Boolean,
    secrets: List<ExtensionSecret>,
    secretSaveEpoch: Long,
    secretReferencesSupported: Boolean,
    onSaveSecret: (name: String, value: String, isReference: Boolean) -> Unit,
    onClearSecret: (name: String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val anySecretMutating = anyMutationBusy
    // Secret drafts live strictly in transient remember (NEVER rememberSaveable or SpatialUiState!).
    var editingSecretName by remember(extensionId) { mutableStateOf<String?>(null) }
    var secretInput by remember(extensionId) { mutableStateOf("") }
    var revealSecret by remember(extensionId) { mutableStateOf(false) }
    var asReference by remember(extensionId) { mutableStateOf(false) }
    var confirmingClearName by remember(extensionId) { mutableStateOf<String?>(null) }
    var lastObservedEpoch by remember(extensionId) { mutableStateOf(secretSaveEpoch) }

    LaunchedEffect(secretSaveEpoch) {
        if (secretSaveEpoch > lastObservedEpoch) {
            lastObservedEpoch = secretSaveEpoch
            editingSecretName = null
            secretInput = ""
            revealSecret = false
            asReference = false
        }
    }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_ext_secrets_title),
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
        )
        Text(
            text = stringResource(R.string.spacepro_ext_secrets_write_only_note),
            style = spatialMetaStyle(),
            color = palette.tertiaryInk,
        )

        secrets.forEach { secret ->
            val isEditing = editingSecretName == secret.name
            val isConfirmingClear = confirmingClearName == secret.name
            val statusLabel = when {
                secret.reference != null -> stringResource(
                    R.string.spacepro_ext_secret_state_ref,
                    secret.reference!!.title?.takeIf(String::isNotBlank) ?: secret.reference!!.reference,
                )
                secret.set && !secret.hint.isNullOrBlank() ->
                    stringResource(R.string.spacepro_ext_secret_state_set_hint, secret.hint!!)
                secret.set -> stringResource(R.string.spacepro_ext_secret_state_set)
                secret.required == true -> stringResource(R.string.spacepro_ext_secret_state_required)
                else -> stringResource(R.string.spacepro_ext_field_not_set)
            }
            val statusAccent = when {
                secret.set || secret.reference != null -> palette.positiveText
                secret.required == true -> palette.workingText
                else -> palette.secondaryInk
            }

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
                    val title = if (secret.isEntrySecret && !secret.entryTitle.isNullOrBlank()) {
                        "${secret.entryTitle} · ${secret.label}"
                    } else {
                        secret.label
                    }
                    Text(
                        text = title,
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                    )
                    WorkbenchTag(label = statusLabel, accent = statusAccent)
                }
                if (!secret.description.isNullOrBlank()) {
                    Text(
                        text = secret.description!!,
                        style = spatialMetaStyle(),
                        color = palette.tertiaryInk,
                    )
                }

                if (!readOnly) {
                    if (isEditing) {
                        SpatialSecretTextInput(
                            value = secretInput,
                            onValueChange = { secretInput = it },
                            placeholder = stringResource(
                                if (asReference) R.string.spacepro_ext_secret_ref_placeholder
                                else R.string.spacepro_ext_secret_value_placeholder,
                            ),
                            reveal = revealSecret || asReference,
                            enabled = !anySecretMutating,
                        )
                        FlowRow(
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                            verticalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            if (!asReference) {
                                SpatialGitPillButton(
                                    label = stringResource(
                                        if (revealSecret) R.string.spacepro_ext_secret_hide
                                        else R.string.spacepro_ext_secret_show,
                                    ),
                                    onClick = { revealSecret = !revealSecret },
                                    enabled = !anySecretMutating,
                                )
                            }
                            if (secretReferencesSupported) {
                                SpatialWorktreeSwitchPill(
                                    label = stringResource(R.string.spacepro_ext_secret_use_ref),
                                    checked = asReference,
                                    onCheckedChange = { asReference = it },
                                    enabled = !anySecretMutating,
                                )
                            }
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = {
                                    editingSecretName = null
                                    secretInput = ""
                                    revealSecret = false
                                    asReference = false
                                },
                                enabled = !anySecretMutating,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_ext_secret_save_cta),
                                onClick = { onSaveSecret(secret.name, secretInput, asReference) },
                                enabled = !anySecretMutating && secretInput.trim().isNotEmpty(),
                                tone = SpatialGitButtonTone.Primary,
                            )
                        }
                    } else if (isConfirmingClear) {
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_cancel),
                                onClick = { confirmingClearName = null },
                                enabled = !anySecretMutating,
                            )
                            SpatialGitPillButton(
                                label = stringResource(R.string.spacepro_ext_secret_clear_confirm),
                                onClick = {
                                    confirmingClearName = null
                                    onClearSecret(secret.name)
                                },
                                enabled = !anySecretMutating,
                                tone = SpatialGitButtonTone.DangerSolid,
                            )
                        }
                    } else {
                        Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                            SpatialGitPillButton(
                                label = stringResource(
                                    if (secret.set || secret.reference != null) R.string.spacepro_ext_secret_update_cta
                                    else R.string.spacepro_ext_secret_set_cta,
                                ),
                                onClick = {
                                    editingSecretName = secret.name
                                    secretInput = ""
                                    revealSecret = false
                                    asReference = false
                                    confirmingClearName = null
                                },
                                enabled = !anySecretMutating,
                            )
                            if (secret.set || secret.reference != null) {
                                SpatialGitPillButton(
                                    label = stringResource(R.string.spacepro_ext_secret_clear_cta),
                                    onClick = {
                                        confirmingClearName = secret.name
                                        editingSecretName = null
                                        secretInput = ""
                                    },
                                    enabled = !anySecretMutating,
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

@Composable
internal fun SpatialSecretTextInput(
    value: String,
    onValueChange: (String) -> Unit,
    placeholder: String,
    reveal: Boolean,
    enabled: Boolean,
) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = 14.dp, vertical = 10.dp),
        contentAlignment = Alignment.CenterStart,
    ) {
        if (value.isEmpty()) {
            Text(
                text = placeholder,
                style = spatialBodyStyle().copy(fontFamily = FontFamily.Monospace),
                color = palette.tertiaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        BasicTextField(
            value = value,
            onValueChange = onValueChange,
            enabled = enabled,
            singleLine = true,
            visualTransformation = if (reveal) VisualTransformation.None else PasswordVisualTransformation(),
            textStyle = spatialBodyStyle().copy(
                color = palette.primaryInk,
                fontFamily = FontFamily.Monospace,
            ),
            cursorBrush = SolidColor(palette.accent),
            keyboardOptions = KeyboardOptions(
                keyboardType = KeyboardType.Password,
                imeAction = ImeAction.Done,
                autoCorrectEnabled = false,
            ),
            modifier = Modifier
                .fillMaxWidth()
                .semantics { contentDescription = placeholder },
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionContributionsCard(
    readOnly: Boolean,
    anyMutationBusy: Boolean,
    contributions: List<ExtensionContribution>,
    onToggle: (point: String, contributionId: String, enabled: Boolean) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_ext_contributions_title, contributions.size),
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
        )
        contributions.forEach { item ->
            val label = item.title?.takeIf(String::isNotBlank) ?: item.id
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                SpatialWorktreeSwitchPill(
                    label = label,
                    checked = item.enabled,
                    onCheckedChange = { next -> onToggle(item.point, item.id, next) },
                    enabled = !readOnly && item.canDisable && !anyMutationBusy,
                )
                FlowRow(
                    modifier = Modifier.weight(1f),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    WorkbenchTag(label = item.point, accent = palette.accent)
                    if (!item.canDisable) {
                        WorkbenchTag(
                            label = stringResource(R.string.spacepro_ext_contrib_required_tag),
                            accent = palette.tertiaryInk,
                        )
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionSchedulesCard(
    extensionId: String,
    schedules: List<ExtensionScheduleView>,
) {
    val palette = LocalSpatialPalette.current
    var expanded by rememberSaveable(extensionId) { mutableStateOf(false) }
    val expandedState = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Button(
            onClick = { expanded = !expanded },
            size = ButtonDefaults.Regular,
            modifier = Modifier
                .spatialCompactHitTarget()
                .semantics { stateDescription = expandedState },
            colors = ButtonDefaults.buttonColors(
                containerColor = if (expanded) palette.accentFill else palette.controlFill,
                contentColor = if (expanded) palette.onAccent else palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_ext_schedules_toggle, schedules.size),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
        if (!expanded) return
        schedules.forEach { sched ->
            val stateLabel = when (sched.state) {
                ExtensionScheduleState.On -> stringResource(R.string.spacepro_ext_schedule_on)
                ExtensionScheduleState.Off -> stringResource(R.string.spacepro_ext_schedule_off)
                ExtensionScheduleState.Held -> stringResource(R.string.spacepro_ext_schedule_held)
                else -> sched.state.raw.ifBlank { stringResource(R.string.spacepro_state_unknown) }
            }
            val stateAccent = when (sched.state) {
                ExtensionScheduleState.On -> palette.positiveText
                ExtensionScheduleState.Held -> palette.workingText
                else -> palette.secondaryInk
            }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    Text(
                        text = sched.title.ifBlank { sched.id.raw },
                        style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                        color = palette.primaryInk,
                    )
                    WorkbenchTag(label = stateLabel, accent = stateAccent)
                    if (sched.durable == true) {
                        WorkbenchTag(
                            label = stringResource(R.string.spacepro_ext_schedule_durable_tag),
                            accent = palette.accent,
                        )
                    }
                }
                val summary = listOfNotNull(
                    sched.ruleText.takeIf(String::isNotBlank),
                    sched.nextText?.takeIf(String::isNotBlank) ?: sched.nextRun?.takeIf(String::isNotBlank),
                    sched.lastRun?.statusText?.takeIf(String::isNotBlank),
                ).joinToString(" · ")
                if (summary.isNotEmpty()) {
                    Text(
                        text = summary,
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionPermissionsAndDepsCard(
    extensionId: String,
    permissions: List<ExtensionPermission>,
    depends: List<ExtensionDependency>,
    packMembers: List<ExtensionPackMember>,
) {
    val palette = LocalSpatialPalette.current
    var expanded by rememberSaveable(extensionId) { mutableStateOf(false) }
    val totalCount = permissions.size + depends.size + packMembers.size
    val expandedState = stringResource(
        if (expanded) R.string.spacepro_state_expanded else R.string.spacepro_state_collapsed,
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Button(
            onClick = { expanded = !expanded },
            size = ButtonDefaults.Regular,
            modifier = Modifier
                .spatialCompactHitTarget()
                .semantics { stateDescription = expandedState },
            colors = ButtonDefaults.buttonColors(
                containerColor = if (expanded) palette.accentFill else palette.controlFill,
                contentColor = if (expanded) palette.onAccent else palette.primaryInk,
            ),
        ) {
            Text(
                text = stringResource(R.string.spacepro_ext_permissions_toggle, totalCount),
                style = spatialMetaStyle(),
                maxLines = 1,
            )
        }
        if (!expanded) return

        if (permissions.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_ext_permissions_heading),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
            )
            permissions.forEach { perm ->
                Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = perm.title.ifBlank { perm.key },
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                    )
                    if (!perm.detail.isNullOrBlank()) {
                        Text(
                            text = perm.detail!!,
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    }
                }
            }
        }

        if (depends.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_ext_depends_heading),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                depends.forEach { dep ->
                    val label = listOfNotNull(
                        dep.name?.takeIf(String::isNotBlank) ?: dep.id,
                        dep.state.takeIf(String::isNotBlank),
                    ).joinToString(" · ")
                    WorkbenchTag(
                        label = label,
                        accent = if (dep.state == "ok") palette.positiveText else palette.workingText,
                    )
                }
            }
        }

        if (packMembers.isNotEmpty()) {
            Text(
                text = stringResource(R.string.spacepro_ext_pack_members_heading),
                style = spatialMetaStyle().copy(fontWeight = FontWeight.SemiBold),
                color = palette.accent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                packMembers.forEach { member ->
                    WorkbenchTag(
                        label = member.version?.takeIf(String::isNotBlank)?.let { "${member.id} v$it" } ?: member.id,
                        accent = palette.secondaryInk,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SpatialExtensionHandoffRulesCard(
    rules: List<HandoffRule>,
    anyMutationBusy: Boolean,
    onRemoveRule: (ruleId: String) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var confirmingRuleId by remember { mutableStateOf<String?>(null) }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .readingSurface(fill = palette.readingInset)
            .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = stringResource(R.string.spacepro_ext_handoff_rules_title, rules.size),
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
        )
        rules.forEach { rule ->
            val confirming = confirmingRuleId == rule.id
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                    .background(palette.cardSurface)
                    .border(1.dp, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Text(
                    text = rule.reference.ifBlank { rule.id },
                    style = spatialBodyStyle().copy(fontWeight = FontWeight.SemiBold),
                    color = palette.primaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (rule.launcher.isNotBlank()) {
                        WorkbenchTag(label = rule.launcher, accent = palette.accent)
                    }
                    if (rule.machine.isNotBlank()) {
                        WorkbenchTag(label = rule.machine, accent = palette.secondaryInk)
                    }
                    if (rule.at.isNotBlank()) {
                        WorkbenchTag(label = rule.at.take(10), accent = palette.tertiaryInk)
                    }
                }
                if (confirming) {
                    Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap)) {
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_cancel),
                            onClick = { confirmingRuleId = null },
                            enabled = !anyMutationBusy,
                        )
                        SpatialGitPillButton(
                            label = stringResource(R.string.spacepro_ext_handoff_remove_confirm),
                            onClick = {
                                confirmingRuleId = null
                                onRemoveRule(rule.id)
                            },
                            enabled = !anyMutationBusy,
                            tone = SpatialGitButtonTone.DangerSolid,
                        )
                    }
                } else {
                    SpatialGitPillButton(
                        label = stringResource(R.string.spacepro_ext_handoff_remove_cta),
                        onClick = { confirmingRuleId = rule.id },
                        enabled = !anyMutationBusy,
                        tone = SpatialGitButtonTone.DangerSubtle,
                    )
                }
            }
        }
    }
}
