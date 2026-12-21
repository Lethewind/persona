package persona.core.designsystem

import android.content.res.Resources
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow

/**
 * Shared Agent permission UX copy and confirmation box used across Chat decisions, Tasks kernel detail,
 * batch plan previews, and Settings. Uses only [Tokens] and [PersonaTheme] design values.
 */
object AgentPermissionCopy {
    /** Unified display modes offered for Agent default and role permission pickers. */
    val standardModes: List<String> = listOf("default", "auto", "bypassPermissions")

    /** Severity order for comparing whether a role permission is stricter than the Agent default. */
    fun strictnessRank(mode: String?): Int = when (mode?.trim()) {
        "plan" -> 0
        "default", "", null -> 1
        "acceptEdits" -> 2
        "auto" -> 3
        "bypassPermissions" -> 4
        else -> 1
    }

    /** True when [roleMode] is strictly narrower (safer) than [defaultMode]. */
    fun isStricterThanDefault(roleMode: String?, defaultMode: String?): Boolean {
        val role = roleMode?.trim()?.takeIf(String::isNotEmpty) ?: return false
        return strictnessRank(role) < strictnessRank(defaultMode)
    }

    fun modeLabel(mode: String?, res: Resources): String = when (mode?.trim()) {
        "", null, "default" -> res.getString(R.string.designsystem_perm_mode_default)
        "auto" -> res.getString(R.string.designsystem_perm_mode_auto)
        "bypassPermissions" -> res.getString(R.string.designsystem_perm_mode_bypass)
        "acceptEdits" -> res.getString(R.string.designsystem_perm_mode_accept_edits)
        "plan" -> res.getString(R.string.designsystem_perm_mode_plan)
        else -> mode.trim()
    }

    fun modeDescription(mode: String?, res: Resources): String = when (mode?.trim()) {
        "", null, "default" -> res.getString(R.string.designsystem_perm_desc_default)
        "auto" -> res.getString(R.string.designsystem_perm_desc_auto)
        "bypassPermissions" -> res.getString(R.string.designsystem_perm_desc_bypass)
        "acceptEdits" -> res.getString(R.string.designsystem_perm_desc_accept_edits)
        "plan" -> res.getString(R.string.designsystem_perm_desc_plan)
        else -> res.getString(R.string.designsystem_perm_desc_unknown, mode.trim())
    }

    fun sourceLabel(source: String?, res: Resources): String? {
        val raw = source?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "agent", "agent.new", "agent_default", "global_default" ->
                res.getString(R.string.designsystem_perm_source_agent_default)
            "role" -> res.getString(R.string.designsystem_perm_source_role)
            "task", "explicit" -> res.getString(R.string.designsystem_perm_source_task)
            "model_config", "parent" -> res.getString(R.string.designsystem_perm_source_model_config)
            "safety_boundary" -> res.getString(R.string.designsystem_perm_source_safety_boundary)
            "launcher_default", "implicit_fallback" -> res.getString(R.string.designsystem_perm_source_launcher_default)
            else -> res.getString(R.string.designsystem_perm_source_named, raw)
        }
    }

    fun blockedReasonText(reason: String?, res: Resources): String? {
        val raw = reason?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "readonly" -> res.getString(R.string.designsystem_perm_reason_readonly)
            "unsupported" -> res.getString(R.string.designsystem_perm_reason_unsupported)
            "blocked_dependency" -> res.getString(R.string.designsystem_perm_reason_blocked_dependency)
            else -> res.getString(R.string.designsystem_perm_reason_generic, raw)
        }
    }

    @Composable
    fun modeLabel(mode: String?): String = when (mode?.trim()) {
        "", null, "default" -> stringResource(R.string.designsystem_perm_mode_default)
        "auto" -> stringResource(R.string.designsystem_perm_mode_auto)
        "bypassPermissions" -> stringResource(R.string.designsystem_perm_mode_bypass)
        "acceptEdits" -> stringResource(R.string.designsystem_perm_mode_accept_edits)
        "plan" -> stringResource(R.string.designsystem_perm_mode_plan)
        else -> mode.trim()
    }

    @Composable
    fun modeDescription(mode: String?): String = when (mode?.trim()) {
        "", null, "default" -> stringResource(R.string.designsystem_perm_desc_default)
        "auto" -> stringResource(R.string.designsystem_perm_desc_auto)
        "bypassPermissions" -> stringResource(R.string.designsystem_perm_desc_bypass)
        "acceptEdits" -> stringResource(R.string.designsystem_perm_desc_accept_edits)
        "plan" -> stringResource(R.string.designsystem_perm_desc_plan)
        else -> stringResource(R.string.designsystem_perm_desc_unknown, mode.trim())
    }

    @Composable
    fun sourceLabel(source: String?): String? {
        val raw = source?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "agent", "agent.new", "agent_default", "global_default" ->
                stringResource(R.string.designsystem_perm_source_agent_default)
            "role" -> stringResource(R.string.designsystem_perm_source_role)
            "task", "explicit" -> stringResource(R.string.designsystem_perm_source_task)
            "model_config", "parent" -> stringResource(R.string.designsystem_perm_source_model_config)
            "safety_boundary" -> stringResource(R.string.designsystem_perm_source_safety_boundary)
            "launcher_default", "implicit_fallback" -> stringResource(R.string.designsystem_perm_source_launcher_default)
            else -> stringResource(R.string.designsystem_perm_source_named, raw)
        }
    }

    @Composable
    fun blockedReasonText(reason: String?): String? {
        val raw = reason?.trim()?.takeIf(String::isNotEmpty) ?: return null
        return when (raw) {
            "readonly" -> stringResource(R.string.designsystem_perm_reason_readonly)
            "unsupported" -> stringResource(R.string.designsystem_perm_reason_unsupported)
            "blocked_dependency" -> stringResource(R.string.designsystem_perm_reason_blocked_dependency)
            else -> stringResource(R.string.designsystem_perm_reason_generic, raw)
        }
    }
}

/** Resolved display state for one execution permission confirmation or plan preview row. */
data class ExecutionPermissionChoice(
    val effectiveMode: String,
    val source: String?,
    val roleLabel: String?,
    val runtimeLine: String?,
    val workspace: String?,
    val allowedModes: List<String>,
    val reason: String?,
    val overrideMode: String?,
    val revision: String?,
) {
    val selectedMode: String
        get() = overrideMode?.takeIf(String::isNotBlank) ?: effectiveMode.ifBlank { "default" }

    val canFallbackToDefault: Boolean
        get() = reason == "unsupported" && allowedModes == listOf("default")

    val isBlocked: Boolean
        get() = !reason.isNullOrBlank() && !(canFallbackToDefault && overrideMode == "default")

    val isAdjusted: Boolean
        get() = !overrideMode.isNullOrBlank() && overrideMode != effectiveMode

    val canAdjust: Boolean
        get() = allowedModes.distinct().size > 1
}

/**
 * Formats machine, host/engine, and agent into a single human-readable runtime line.
 */
fun formatExecutionRuntimeLine(
    machineName: String?,
    host: String?,
    agent: String?,
    launcher: String?,
): String? = listOfNotNull(
    machineName?.trim()?.takeIf(String::isNotEmpty),
    host?.trim()?.takeIf(String::isNotEmpty),
    (agent?.trim()?.takeIf(String::isNotEmpty) ?: launcher?.trim()?.takeIf(String::isNotEmpty)),
).distinct().joinToString(" · ").ifBlank { null }

/**
 * Inline confirmation box detailing the resolved role, runtime, workspace, permission mode, source,
 * and optional one-time adjustment before an Agent starts or escalates to a writable workspace.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun ExecutionPermissionBox(
    choice: ExecutionPermissionChoice,
    enabled: Boolean = true,
    onSelectMode: (String?) -> Unit,
    modifier: Modifier = Modifier,
    testTagPrefix: String = "execution-permission",
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    var adjusting by remember(choice.revision, choice.effectiveMode) { mutableStateOf(false) }
    val showBorder = if (choice.isBlocked) palette.danger.dot else palette.accent
    val fill = if (choice.isBlocked) palette.sunken else palette.accentSoft
    val shape = PersonaTheme.shapes.controlShape

    Column(
        modifier = modifier.fillMaxWidth().testTag(testTagPrefix),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        choice.roleLabel?.takeIf(String::isNotBlank)?.let { role ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_role_label), role)
        }
        choice.runtimeLine?.takeIf(String::isNotBlank)?.let { runtime ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_runtime_label), runtime)
        }
        choice.workspace?.takeIf(String::isNotBlank)?.let { workspace ->
            PermissionMetaRow(stringResource(R.string.designsystem_perm_workspace_label), workspace)
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(shape)
                .background(fill)
                .border(Tokens.Size.line, showBorder, shape)
                .padding(Tokens.Space.m),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(
                    stringResource(R.string.designsystem_perm_tool_permission),
                    style = type.caption,
                    color = palette.ink2,
                    maxLines = 1,
                )
                Text(
                    AgentPermissionCopy.modeLabel(choice.selectedMode),
                    modifier = Modifier.weight(1f).testTag("$testTagPrefix-mode"),
                    style = type.bodyStrong,
                    color = if (choice.isBlocked) palette.danger.text else palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (choice.canAdjust) {
                    JButton(
                        text = stringResource(
                            if (adjusting) R.string.designsystem_perm_adjust_done
                            else R.string.designsystem_perm_adjust_once,
                        ),
                        onClick = { adjusting = !adjusting },
                        kind = JButtonKind.Quiet,
                        size = JButtonSize.Small,
                        enabled = enabled,
                        modifier = Modifier.testTag("$testTagPrefix-adjust"),
                    )
                }
            }
            Text(
                AgentPermissionCopy.modeDescription(choice.selectedMode),
                style = type.caption,
                color = palette.ink2,
            )
            val sourceText = if (choice.isAdjusted) {
                stringResource(R.string.designsystem_perm_adjusted_once)
            } else {
                AgentPermissionCopy.sourceLabel(choice.source)
            }
            sourceText?.let { src ->
                Text(
                    src,
                    modifier = Modifier.testTag("$testTagPrefix-source"),
                    style = type.caption,
                    color = palette.ink3,
                )
            }
            if (adjusting && choice.canAdjust) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    choice.allowedModes.distinct().forEach { mode ->
                        JChip(
                            text = AgentPermissionCopy.modeLabel(mode),
                            selected = choice.selectedMode == mode,
                            onClick = if (enabled) {
                                { onSelectMode(if (mode == choice.effectiveMode) null else mode) }
                            } else null,
                            modifier = Modifier.testTag("$testTagPrefix-option-$mode"),
                        )
                    }
                }
            }
            if (choice.isBlocked) {
                AgentPermissionCopy.blockedReasonText(choice.reason)?.let { reason ->
                    Text(
                        reason,
                        modifier = Modifier.testTag("$testTagPrefix-blocked"),
                        style = type.caption,
                        color = palette.danger.text,
                    )
                }
                if (choice.canFallbackToDefault) {
                    JButton(
                        text = stringResource(R.string.designsystem_perm_use_default_once),
                        onClick = { onSelectMode("default") },
                        enabled = enabled,
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        modifier = Modifier.testTag("$testTagPrefix-fallback-default"),
                    )
                }
            }
        }
    }
}

@Composable
private fun PermissionMetaRow(label: String, value: String) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.Top,
    ) {
        Text(
            label,
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink3,
            maxLines = 1,
        )
        Text(
            value,
            modifier = Modifier.weight(1f),
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
