package persona.spacepro.state

import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.parseTime

/** Built-in ergonomic Spatial Desk workspace layouts tailored for PICO OS 6 multi-window work. */
enum class SpatialDeskPresetKind {
    /** Single distraction-free primary surface: collapsed sidebar, no companion pop-outs. */
    Focus,
    /** Primary cockpit alongside Overview Glance and one top-priority detached Agent window. */
    DualReview,
    /** Full spatial command deck: Agents overview, Overview Glance, up to 2 detached Agents, and online Remote Screen. */
    MultiAgentCommand,
}

/** Deterministic execution plan computed from live [SpatialUiState] for applying a Spatial Desk preset. */
data class SpatialDeskPresetPlan(
    val preset: SpatialDeskPresetKind?,
    val primaryDestination: PrimaryDestination,
    val sidebarCollapsed: Boolean,
    val openOverviewWindow: Boolean,
    val detachedAgentKeys: List<SessionKey>,
    val remoteScreenMachine: Machine?,
    val agentFilter: AgentQuickFilter?,
    val focusAssistantKey: SessionKey?,
    val selectedMachineFilterId: String?,
)

/**
 * Pure Kotlin projection for Spatial Desk Workspace Presets (Wave 18).
 * Guarantees every detached Agent target, Assistant chat, and Remote Screen computer exists in the
 * current workspace snapshot and is never archived, offline, or foreign-hub.
 */
object SpatialDeskPresetsModel {
    private const val MULTI_AGENT_DETACH_LIMIT = 2

    private fun isReadOnlyPlaceholderStub(session: Session): Boolean =
        SpatialSwarmBoardModel.isReadOnlySwarmStub(session) ||
            session.sourceKind == SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND

    /** Ranks active, online, non-archived agent sessions on online machines: NeedsYou -> Working -> most recently updated. */
    fun prioritizedAgentSessions(state: SpatialUiState): List<Session> {
        val pendingRemovals = state.agentLifecycle.pendingRemovals
        val onlineMachineIds = state.onlineMachineIds
        return state.sessions
            .asSequence()
            .filter {
                !it.assistant &&
                    !it.archived &&
                    !isReadOnlyPlaceholderStub(it) &&
                    it.key !in pendingRemovals &&
                    it.machineId in onlineMachineIds &&
                    !it.status.equals("offline", ignoreCase = true)
            }
            .map(state.agentLifecycle::effectiveSession)
            .sortedWith(
                compareBy<Session>(
                    {
                        when {
                            state.isSessionNeedsYou(it) -> 0
                            it.foldedState == AgentState.Working -> 1
                            else -> 2
                        }
                    },
                    { -(state.actionableCountBySession[it.key] ?: 0) },
                ).thenComparator { a, b ->
                    val ta = parseTime(a.updatedAt)
                    val tb = parseTime(b.updatedAt)
                    when {
                        ta != null && tb != null -> tb.compareTo(ta)
                        ta != null -> -1
                        tb != null -> 1
                        else -> b.updatedAt.orEmpty().compareTo(a.updatedAt.orEmpty())
                    }
                },
            )
            .toList()
    }

    /** Computes the safe spatial desk layout plan for a built-in [preset] against current [state]. */
    fun planFor(
        preset: SpatialDeskPresetKind,
        state: SpatialUiState,
    ): SpatialDeskPresetPlan {
        val agents = prioritizedAgentSessions(state)
        val hasVisibleNeedsYouAgent = state.agentSessions.any(state::isSessionNeedsYou)
        val onlineScreenMachine = state.activeRemoteScreenMachineId
            ?.let { id -> state.machineById[id]?.takeIf { it.online } }
            ?: state.firstOnlineScreenSharingMachine
            ?: state.firstOnlineMachine
        val activeAssistantKey = state.activeAssistantSession?.takeIf { !it.archived }?.key
            ?: state.assistantSessions.firstOrNull { !it.archived }?.key

        return when (preset) {
            SpatialDeskPresetKind.Focus -> SpatialDeskPresetPlan(
                preset = preset,
                primaryDestination = PrimaryDestination.Assistant,
                sidebarCollapsed = true,
                openOverviewWindow = false,
                detachedAgentKeys = emptyList(),
                remoteScreenMachine = null,
                agentFilter = null,
                focusAssistantKey = activeAssistantKey,
                selectedMachineFilterId = null,
            )
            SpatialDeskPresetKind.DualReview -> SpatialDeskPresetPlan(
                preset = preset,
                primaryDestination = if (hasVisibleNeedsYouAgent) PrimaryDestination.Agents else PrimaryDestination.Assistant,
                sidebarCollapsed = false,
                openOverviewWindow = true,
                detachedAgentKeys = agents.take(1).map { it.key },
                remoteScreenMachine = null,
                agentFilter = if (hasVisibleNeedsYouAgent) AgentQuickFilter.NeedsYou else AgentQuickFilter.All,
                focusAssistantKey = activeAssistantKey,
                selectedMachineFilterId = null,
            )
            SpatialDeskPresetKind.MultiAgentCommand -> SpatialDeskPresetPlan(
                preset = preset,
                primaryDestination = PrimaryDestination.Agents,
                sidebarCollapsed = false,
                openOverviewWindow = true,
                detachedAgentKeys = agents.take(MULTI_AGENT_DETACH_LIMIT).map { it.key },
                remoteScreenMachine = onlineScreenMachine,
                agentFilter = AgentQuickFilter.All,
                focusAssistantKey = null,
                selectedMachineFilterId = null,
            )
        }
    }

    /** Captures the active spatial desk configuration into a persistable per-hub [SpatialWorkspaceSnapshot]. */
    fun captureCurrentSnapshot(
        state: SpatialUiState,
        attachedDetachedKeys: Collection<SessionKey>,
        overviewOpen: Boolean = state.overviewWindowOpen,
    ): SpatialWorkspaceSnapshot {
        val pendingRemovals = state.agentLifecycle.pendingRemovals
        val onlineMachineIds = state.onlineMachineIds
        val validSessionKeys = state.sessions
            .filter {
                !it.assistant &&
                    !it.archived &&
                    !isReadOnlyPlaceholderStub(it) &&
                    it.key !in pendingRemovals &&
                    it.machineId in onlineMachineIds &&
                    !it.status.equals("offline", ignoreCase = true)
            }
            .mapTo(HashSet()) { it.key }
        val detached = buildList {
            attachedDetachedKeys.forEach { key ->
                if (key in validSessionKeys && key !in this) add(key)
            }
            state.poppedAgentWindowKey?.let { key ->
                if (key in validSessionKeys && key !in this) add(key)
            }
        }.take(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS)
        val onlineScreenId = state.activeRemoteScreenMachineId?.takeIf { id ->
            id in onlineMachineIds
        }
        val activeAssistantKey = state.activeAssistantSession?.takeIf { !it.archived }?.key
        return SpatialWorkspaceSnapshot(
            detachedAgentKey = detached.firstOrNull(),
            remoteScreenMachineId = onlineScreenId,
            overviewOpen = overviewOpen,
            detachedAgentKeys = detached,
            sidebarCollapsed = state.sidebarCollapsed,
            activeAssistantSessionKey = activeAssistantKey,
            selectedMachineId = state.selectedMachineFilterId?.takeIf { id -> id in state.machineById },
            agentFilter = state.agentFilter,
            activePreset = state.activeDeskPreset,
            primaryDestination = state.primaryDestination,
        )
    }
}
