package persona.spacepro.state

import persona.core.contracts.Machine
import persona.core.contracts.api.ComputerOs
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.remote.ScreenPhase

/** Connection details a Remote Screen window needs, recorded once when the workspace connects (live or demo). */
data class RemoteScreenCredentials(
    val hubUrl: String? = null,
    val bearerToken: String? = null,
    val hubFingerprint: String? = null,
    val systemTrusted: Boolean = false,
    val demoMode: Boolean = false,
) {
    override fun toString(): String =
        "RemoteScreenCredentials(hubUrl=$hubUrl, systemTrusted=$systemTrusted, demoMode=$demoMode, bearerToken=<redacted>)"
}

/**
 * Derives a Remote Screen target from the machine list instead of relying only on the map that
 * [SpatialAppController.openRemoteScreenWindow] fills. A window opened by a cold-start deep link (before the hub
 * reconnect delivers machines) or kept open across a reconnect (which rebuilds the state) recovers its target as soon
 * as the machine appears, and never switches to a different machine.
 */
object RemoteScreenTargets {
    /** An explicitly opened target wins; otherwise the target is hydrated from online [SpatialUiState.machines]. */
    fun resolve(state: SpatialUiState, machineId: String): RemoteScreenTarget? {
        val machine = state.machineById[machineId]
        val demo = state.workspaceMode == WorkspaceMode.Demo || state.remoteScreenCredentials?.demoMode == true
        if (machine != null && !demo && !machine.online) return null
        if (!demo && state.machines.isNotEmpty() && machine == null) return null
        state.remoteScreenTargets[machineId]?.let { return it }
        val credentials = state.remoteScreenCredentials ?: return null
        if (machine == null) return null
        return RemoteScreenTarget(
            machineId = machine.id,
            machineName = machine.displayName,
            hubUrl = credentials.hubUrl,
            bearerToken = credentials.bearerToken,
            hubFingerprint = credentials.hubFingerprint,
            systemTrusted = credentials.systemTrusted,
            demoMode = credentials.demoMode,
            viewOnly = true,
            os = osOf(machine),
        )
    }

    /**
     * Rehydrates a live [target] whenever connection-specific fields in [credentials] have rotated
     * (e.g. hub route switch within the same generation), preserving user preferences (`viewOnly`,
     * `machineName`, `os`) and resetting stale connection phase to [ScreenPhase.Unknown].
     */
    fun rehydrateTargetForRoute(
        target: RemoteScreenTarget,
        credentials: RemoteScreenCredentials,
    ): RemoteScreenTarget {
        if (target.demoMode || credentials.demoMode || credentials.hubUrl.isNullOrBlank()) return target
        val routeChanged = target.hubUrl != credentials.hubUrl ||
            target.bearerToken != credentials.bearerToken ||
            target.hubFingerprint != credentials.hubFingerprint ||
            target.systemTrusted != credentials.systemTrusted
        return if (!routeChanged) {
            target
        } else {
            target.copy(
                hubUrl = credentials.hubUrl,
                bearerToken = credentials.bearerToken,
                hubFingerprint = credentials.hubFingerprint,
                systemTrusted = credentials.systemTrusted,
                phase = ScreenPhase.Unknown,
            )
        }
    }

    /** Rehydrates every cached live target in [targets] against [credentials] after a hub route change. */
    fun rehydrateForRoute(
        targets: Map<String, RemoteScreenTarget>,
        credentials: RemoteScreenCredentials,
    ): Map<String, RemoteScreenTarget> {
        if (targets.isEmpty() || credentials.demoMode || credentials.hubUrl.isNullOrBlank()) return targets
        var changed = false
        val updated = targets.mapValues { (_, target) ->
            val next = rehydrateTargetForRoute(target, credentials)
            if (next !== target) changed = true
            next
        }
        return if (changed) updated else targets
    }

    /** [machine]'s system from what its node reported (the list's `os`, else its system details). */
    fun osOf(machine: Machine): ComputerOs? = ComputerOs.of(machine.os?.takeIf(String::isNotBlank) ?: machine.system?.os)

    /** Target for a window opened without a bound machine id: the active one, then any eligible explicit one. */
    fun resolveUnbound(state: SpatialUiState): RemoteScreenTarget? =
        state.activeRemoteScreenMachineId?.let { resolve(state, it) }
            ?: state.remoteScreenTargets.keys.firstNotNullOfOrNull { resolve(state, it) }

    /**
     * Records the page's [phase] on [machineId]'s target. A machine this state cannot resolve (not opened, not listed)
     * gets nothing: a late message from a closed window never conjures a target.
     */
    fun withPhase(state: SpatialUiState, machineId: String, phase: ScreenPhase): SpatialUiState {
        val target = resolve(state, machineId) ?: return state
        if (target.phase == phase && state.remoteScreenTargets[machineId] == target) return state
        return state.copy(remoteScreenTargets = state.remoteScreenTargets + (machineId to target.copy(phase = phase)))
    }

    /**
     * The computer the toolbar's Remote Screen opens: an online one with Screen Sharing on, then any online one (a Linux
     * desktop has no Screen Sharing flag), then the first listed.
     */
    fun defaultMachine(machines: List<Machine>): Machine? =
        machines.firstOrNull { it.online && it.computer?.screenSharing == true }
            ?: machines.firstOrNull { it.online }
            ?: machines.firstOrNull()

    /**
     * The computer an "open Remote Screen" request shows. An explicit [requestedId] names it, and an unknown one never
     * falls back to another computer. Without one: the computer already chosen (if still eligible), then [defaultMachine]
     * over the first-occurrence deduplicated machine roster.
     */
    fun machineForRequest(state: SpatialUiState, requestedId: String?): Machine? {
        if (requestedId != null) {
            return state.machineById[requestedId]
        }
        val isDemo = state.workspaceMode == WorkspaceMode.Demo || state.remoteScreenCredentials?.demoMode == true
        val active = state.activeRemoteScreenMachineId?.let { id ->
            state.machineById[id]?.takeIf { isDemo || it.online }
        }
        return active
            ?: state.firstOnlineScreenSharingMachine
            ?: state.firstOnlineMachine
            ?: state.machineById.values.firstOrNull()
    }

    /** A hub without a pinned fingerprint, or reached on an origin the system trusts, needs no SPKI preflight. */
    fun systemTrusted(fingerprint: String?, liveUrl: String?, systemOrigins: Set<String>): Boolean =
        fingerprint == null || (liveUrl?.let(HubScreenPage::originKey)?.let { it in systemOrigins } == true)

    fun credentialsFor(
        hubUrl: String?,
        token: String?,
        fingerprint: String?,
        systemOrigins: Set<String>,
    ): RemoteScreenCredentials {
        val isDirectLoopbackHttp = hubUrl != null &&
            hubUrl.startsWith("http://", ignoreCase = true) &&
            PairingInputParser.isLoopbackUrl(hubUrl)
        val effectiveFingerprint = if (isDirectLoopbackHttp) null else fingerprint
        val effectiveTrusted = isDirectLoopbackHttp || systemTrusted(effectiveFingerprint, hubUrl, systemOrigins)
        return RemoteScreenCredentials(
            hubUrl = hubUrl,
            bearerToken = token,
            hubFingerprint = effectiveFingerprint,
            systemTrusted = effectiveTrusted,
            demoMode = false,
        )
    }

    /** Derives [RemoteScreenCredentials] from resolved [webAccess] (preserving loopback HTTP compatibility), falling back to raw route params. */
    fun credentialsFor(
        webAccess: HubWebAccess?,
        fallbackUrl: String?,
        token: String?,
        fingerprint: String?,
        systemOrigins: Set<String>,
    ): RemoteScreenCredentials = if (webAccess != null) {
        RemoteScreenCredentials(
            hubUrl = webAccess.hubUrl,
            bearerToken = webAccess.bearerToken,
            hubFingerprint = webAccess.hubFingerprint,
            systemTrusted = webAccess.systemTrusted,
            demoMode = false,
        )
    } else {
        credentialsFor(fallbackUrl, token, fingerprint, systemOrigins)
    }

    val demoCredentials: RemoteScreenCredentials = RemoteScreenCredentials(demoMode = true)
}
