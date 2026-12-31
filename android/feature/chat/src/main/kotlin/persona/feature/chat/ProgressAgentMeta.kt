package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import java.time.Instant
import persona.core.contracts.Machine
import persona.core.contracts.PaseoAgent
import persona.core.contracts.PlanTask
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TraeCliDisplayName
import persona.core.contracts.isTraeCliId
import persona.core.designsystem.AgentMarkKind
import persona.core.designsystem.AgentMarkSpec
import persona.core.designsystem.JIcon
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.agentMark
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.knownAgentMark
import persona.core.domain.lines.CollaborationCalls
import persona.core.domain.models.ExecutionRules
import persona.core.domain.tasks.AgentHandoff
import persona.core.domain.tasks.AssistantLines
import persona.core.domain.tasks.HandoffBinding

/**
 * Resolved visual identity and compact metadata for an Agent-backed chat handoff card or Progress tray row
 * (aligned with Web `ProgressAgentMeta.tsx` and `HandoffCard`).
 */
@Immutable
internal data class ProgressAgentIdentity(
    val avatarSpec: AgentMarkSpec?,
    val bindingText: String?,
    val machineName: String?,
    val machineOffline: Boolean,
    val lastActiveAt: Instant?,
    val hasAgent: Boolean,
)

/**
 * Resolves the reported product name of an Agent without inferring from its model or naming its hosting engine.
 */
internal fun executionAgentName(
    agent: String?,
    launcher: String?,
    label: String? = null,
    allowLauncherOnly: Boolean = false,
): String? {
    val reported = agent?.trim()?.takeUnless { it.isEmpty() || it.equals("unknown", ignoreCase = true) }
    val provider = launcher?.trim()?.takeIf(String::isNotEmpty)
    val named = label?.trim()?.takeUnless {
        it.isEmpty() || it.equals(PaseoAgent, ignoreCase = true) || it.equals("unknown", ignoreCase = true)
    }
    val product = if (reported.equals(PaseoAgent, ignoreCase = true)) provider else reported
    val candidate = product ?: named ?: provider.takeIf { allowLauncherOnly }
    if (isTraeCliId(candidate)) return TraeCliDisplayName
    return when (val mark = knownAgentMark(candidate)) {
        AgentMarkKind.Claude -> ExecutionRules.runtimeLabel("claude")
        AgentMarkKind.Trae -> "TRAE"
        AgentMarkKind.Gemini -> "Gemini CLI"
        AgentMarkKind.Dsh -> "DSH"
        AgentMarkKind.Antigravity -> named ?: ExecutionRules.runtimeLabel("agy")
        null -> named ?: if (candidate == "omp") ExecutionRules.runtimeLabel(candidate) else product
        else -> mark.name
    }
}

/** Builds an [AgentMarkSpec] from a live [Session] or planned/recorded Agent metadata. */
internal fun resolveAgentMarkSpec(
    session: Session?,
    agentKind: String? = null,
    launcher: String? = null,
    fallbackName: String? = null,
): AgentMarkSpec? {
    session?.agentMark?.let { return it }
    val resolvedName = executionAgentName(agentKind, launcher, allowLauncherOnly = true)
        ?: fallbackName?.trim()?.takeIf(String::isNotEmpty)
    val kind = knownAgentMark(agentKind) ?: knownAgentMark(launcher) ?: knownAgentMark(resolvedName)
    if (kind == null && resolvedName == null) return null
    return AgentMarkSpec(
        kind = kind,
        name = resolvedName ?: kind?.name ?: "?",
        surface = null,
    )
}

/** Resolves the computer id where a session or task executes (matching Web `executionMachineId`). */
internal fun resolveExecutionMachineId(
    session: Session?,
    fallbackMachineId: String? = null,
    plannedTask: PlanTask? = null,
): String? {
    val fromSession = session?.executionMachineId?.trim()?.takeIf(String::isNotEmpty)
        ?: session?.machineId?.trim()?.takeIf(String::isNotEmpty)
    if (fromSession != null) return fromSession
    val fromFallback = fallbackMachineId?.trim()?.takeIf(String::isNotEmpty)
    if (fromFallback != null) return fromFallback
    val planned = plannedTask?.machine?.trim()?.takeIf { it.isNotEmpty() && !it.equals("auto", ignoreCase = true) }
    return planned
}

/** Resolves the display name and offline state for [machineId] using [host]. */
internal fun resolveMachineInfo(
    machineId: String?,
    host: AssistantTaskHost,
): Pair<String?, Boolean> {
    val id = machineId?.trim()?.takeIf(String::isNotEmpty) ?: return null to false
    val machine: Machine? = host.machines.firstOrNull { it.id == id }
    val name = host.machineName(id).trim().takeIf(String::isNotEmpty)
        ?: machine?.name?.trim()?.takeIf(String::isNotEmpty)
        ?: id
    val offline = machine?.online == false
    return name to offline
}

/** Formats the binding chip text (`@role · Engine`, `@role`, or `Engine`) for [binding] and live [session]. */
@Composable
internal fun resolveAgentBindingLabel(
    session: Session?,
    reportedAgent: String?,
    binding: HandoffBinding?,
    rolesEnabled: Boolean,
): String? {
    val catalogs = LocalCollaborationRoles.current?.catalog
    val resolved = remember(binding, catalogs, rolesEnabled) {
        if (!rolesEnabled) null
        else binding?.let { bound ->
            CollaborationCalls.resolveRole(
                CollaborationCalls.RoleIdentity(
                    handle = bound.handle,
                    displayName = bound.role?.takeIf { it != bound.handle },
                    engine = bound.agent,
                ),
                catalogs,
            )
        }
    }
    val role = if (rolesEnabled) {
        (resolved?.name ?: binding?.role)?.trim()?.removePrefix("@")?.takeIf(String::isNotEmpty)
    } else {
        null
    }
    val reportedLauncher = binding?.takeIf { it.agent == reportedAgent }?.launcher
    val agent = when {
        session?.isCodex == true -> "Codex"
        else -> session?.let { executionAgentName(it.agent, it.launcher, it.agentLabelHint) }
            ?: executionAgentName(reportedAgent, reportedLauncher)
            ?: executionAgentName(binding?.agent, binding?.launcher, allowLauncherOnly = true)
    }
    return when {
        role != null && agent != null -> stringResource(R.string.chat_handoff_role_and_agent, role, agent)
        role != null -> stringResource(R.string.chat_handoff_role, role)
        else -> agent
    }
}

/** Resolves [ProgressAgentIdentity] for a chat [AgentHandoffCard]. */
@Composable
internal fun rememberHandoffAgentIdentity(
    handoff: AgentHandoff,
    session: Session?,
    todo: Todo?,
    host: AssistantTaskHost,
    hasAgent: Boolean,
): ProgressAgentIdentity {
    val linkedAgent = if (hasAgent) {
        todo?.agents?.firstOrNull { it.machineId == handoff.machineId && it.sessionId == handoff.sessionId }
    } else {
        null
    }
    val reportedAgent = handoff.reportedAgent ?: linkedAgent?.agent
    val bindingText = if (host.collaborationRolesEnabled) {
        resolveAgentBindingLabel(
            session = session,
            reportedAgent = reportedAgent,
            binding = handoff.binding,
            rolesEnabled = true,
        )
    } else if (hasAgent) {
        resolveAgentBindingLabel(
            session = session,
            reportedAgent = reportedAgent,
            binding = handoff.binding,
            rolesEnabled = false,
        )
    } else {
        null
    }
    val avatarSpec = resolveAgentMarkSpec(
        session = session,
        agentKind = reportedAgent ?: handoff.binding?.agent,
        launcher = handoff.binding?.launcher,
        fallbackName = bindingText,
    )
    val machineId = resolveExecutionMachineId(
        session = session,
        fallbackMachineId = handoff.machineId ?: linkedAgent?.machineId,
    )
    val (machineName, machineOffline) = resolveMachineInfo(machineId, host)
    val lastActiveAt = AssistantLines.time(
        handoff.releasedAt?.takeIf { handoff.superseded }
            ?: session?.activityAt
            ?: session?.updatedAt,
    )
    return ProgressAgentIdentity(
        avatarSpec = avatarSpec,
        bindingText = bindingText,
        machineName = machineName,
        machineOffline = machineOffline,
        lastActiveAt = lastActiveAt,
        hasAgent = hasAgent,
    )
}

/** Resolves [ProgressAgentIdentity] for a Progress tray task row (`TrayProgressRow`). */
@Composable
internal fun rememberProgressTaskAgentIdentity(
    todo: Todo?,
    lead: Session?,
    plannedTask: PlanTask?,
    host: AssistantTaskHost,
): ProgressAgentIdentity {
    val linkedAgent: TodoAgent? = todo?.agents?.firstOrNull { it.releasedAt == null && it.startError.isNullOrBlank() }
        ?: todo?.agents?.firstOrNull { it.startError.isNullOrBlank() }
        ?: todo?.agents?.firstOrNull()
    val hasAgent = lead != null || linkedAgent != null
    val plannedBinding = remember(plannedTask) {
        plannedTask?.let { task ->
            val handle = (task.resolved?.preset ?: task.dispatch?.tier ?: task.tier)?.trim()?.takeIf(String::isNotEmpty)
            val role = handle?.let { task.resolved?.presetDisplayName?.trim()?.takeIf(String::isNotEmpty) ?: it }
            val kind = task.resolved?.agent?.trim()?.takeUnless { it.isEmpty() || it.equals("unknown", ignoreCase = true) }
                ?: task.resolved?.runtime?.trim()?.takeUnless { it.isEmpty() || it.equals("unknown", ignoreCase = true) }
            val launcher = (task.resolved?.legacyLauncher ?: task.dispatch?.launcher ?: task.launcher)?.trim()?.takeIf(String::isNotEmpty)
            if (role == null && kind == null && launcher == null) null else HandoffBinding(role, kind, launcher, handle)
        }
    }
    val reportedAgent = linkedAgent?.agent
    val bindingText = resolveAgentBindingLabel(
        session = lead,
        reportedAgent = reportedAgent,
        binding = plannedBinding,
        rolesEnabled = host.collaborationRolesEnabled,
    )
    val avatarSpec = resolveAgentMarkSpec(
        session = lead,
        agentKind = reportedAgent ?: plannedBinding?.agent,
        launcher = plannedBinding?.launcher,
        fallbackName = bindingText,
    )
    val machineId = resolveExecutionMachineId(
        session = lead,
        fallbackMachineId = linkedAgent?.machineId,
        plannedTask = plannedTask,
    )
    val (machineName, machineOffline) = resolveMachineInfo(machineId, host)
    val lastActiveAt = if (hasAgent) {
        AssistantLines.time(
            lead?.activityAt
                ?: lead?.updatedAt
                ?: linkedAgent?.releasedAt
                ?: todo?.updatedAt
                ?: linkedAgent?.linkedAt,
        )
    } else {
        null
    }
    return ProgressAgentIdentity(
        avatarSpec = avatarSpec,
        bindingText = bindingText,
        machineName = machineName,
        machineOffline = machineOffline,
        lastActiveAt = lastActiveAt,
        hasAgent = hasAgent,
    )
}

/** Resolves [ProgressAgentIdentity] for a standalone running Agent row in the Progress tray. */
@Composable
internal fun rememberStandaloneAgentIdentity(
    session: Session,
    host: AssistantTaskHost,
): ProgressAgentIdentity {
    val bindingText = resolveAgentBindingLabel(
        session = session,
        reportedAgent = session.agent,
        binding = null,
        rolesEnabled = false,
    )
    val avatarSpec = resolveAgentMarkSpec(
        session = session,
        agentKind = session.agent,
        launcher = session.launcher,
        fallbackName = bindingText,
    )
    val machineId = resolveExecutionMachineId(session = session)
    val (machineName, machineOffline) = resolveMachineInfo(machineId, host)
    val lastActiveAt = AssistantLines.time(session.activityAt ?: session.updatedAt)
    return ProgressAgentIdentity(
        avatarSpec = avatarSpec,
        bindingText = bindingText,
        machineName = machineName,
        machineOffline = machineOffline,
        lastActiveAt = lastActiveAt,
        hasAgent = true,
    )
}

/**
 * Compact horizontal metadata strip matching Web `ProgressAgentMetaLine` / `HandoffCard`'s second line:
 * engine/role chip + monitor icon & computer name (with offline tag) + relative last-active time.
 */
@Composable
internal fun ProgressAgentMetaLine(
    bindingText: String?,
    machineName: String?,
    machineOffline: Boolean,
    timeText: String?,
    modifier: Modifier = Modifier,
    bindingTag: String? = null,
    deviceTag: String? = null,
    timeTag: String? = null,
) {
    if (bindingText.isNullOrBlank() && machineName.isNullOrBlank() && timeText.isNullOrBlank()) return
    val palette = PersonaTheme.palette
    val chipShape = RoundedCornerShape(Tokens.Radius.badge)
    Row(
        modifier = modifier,
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.sm),
    ) {
        if (!bindingText.isNullOrBlank()) {
            Text(
                text = bindingText,
                modifier = Modifier
                    .clip(chipShape)
                    .background(palette.sunken)
                    .padding(horizontal = Tokens.Space.sm, vertical = Tokens.Space.xxs)
                    .then(if (bindingTag != null) Modifier.testTag(bindingTag) else Modifier),
                style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                color = palette.ink2,
                maxLines = 1,
                softWrap = false,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (!machineName.isNullOrBlank()) {
            val offlineLabel = stringResource(persona.core.designsystem.R.string.designsystem_offline)
            Row(
                modifier = Modifier
                    .weight(1f, fill = false)
                    .then(if (deviceTag != null) Modifier.testTag(deviceTag) else Modifier),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                JIcon(
                    PersonaIcons.machine,
                    contentDescription = null,
                    size = Tokens.Size.markXS,
                    tint = palette.ink3,
                    decorative = true,
                )
                Text(
                    text = if (machineOffline) "$machineName · $offlineLabel" else machineName,
                    style = PersonaTheme.type.caption,
                    color = if (machineOffline) palette.ink3 else palette.ink2,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        if (!timeText.isNullOrBlank()) {
            Text(
                text = timeText,
                modifier = if (timeTag != null) Modifier.testTag(timeTag) else Modifier,
                style = PersonaTheme.type.caption,
                color = palette.ink3,
                maxLines = 1,
                softWrap = false,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
internal fun formatLastActive(at: Instant, now: Instant): String {
    val elapsed = (now.toEpochMilli() - at.toEpochMilli()).coerceAtLeast(0)
    if (elapsed < 45_000) return stringResource(R.string.chat_handoff_active_now)
    val minutes = elapsed / 60_000
    val whenText = when {
        minutes < 60 -> stringResource(R.string.chat_handoff_minutes_ago, minutes)
        minutes < 60 * 24 -> stringResource(R.string.chat_handoff_hours_ago, minutes / 60)
        else -> stringResource(R.string.chat_handoff_days_ago, minutes / (60 * 24))
    }
    return stringResource(R.string.chat_handoff_last_active, whenText)
}
