package persona.core.contracts

import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentReason
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonBackground
import persona.core.contracts.generated.ReasonCards
import persona.core.contracts.generated.ReasonHostUnknown
import persona.core.contracts.generated.ReasonJustFinished
import persona.core.contracts.generated.ReasonModel
import persona.core.contracts.generated.ReasonNotRunning
import persona.core.contracts.generated.ReasonRestartInterrupted
import persona.core.contracts.generated.ReasonSeen
import persona.core.contracts.generated.ReasonStartRefused
import persona.core.contracts.generated.ReasonTerminalDialog
import persona.core.contracts.generated.ReasonTurn
import persona.core.contracts.generated.ReasonUnseen
import persona.core.contracts.generated.ReasonUsageLimit

// The five-phase view an agent's row is drawn and counted by (docs/protocol/agent-states.md "Five phases", #15397). The
// manager computes it (`Session.view`); the client never derives its own. Only a session from a manager that predates
// it has none: [legacyAgentViews] then resolves it the way the manager would, as the web's legacy-agent-view.ts does,
// keeping the precedence of server/internal/assistant/agentview.Decide and fleetcountadapt.Views.

/**
 * The view this row is drawn by: the manager's, a phase this build does not know read as Idle with the host's state
 * unknown (D-B), and for an older manager's row the single-session inference ([inferAgentView]).
 */
val Session.agentView: AgentView get() {
    val sent = view ?: return inferAgentView(this)
    return if (sent.phase is AgentPhase.Unknown) sent.copy(phase = AgentPhase.Idle, reason = ReasonHostUnknown()) else sent
}

/** The phase of [agentView]: Needs you, Working, Done, Error or Idle. */
val Session.agentPhase: AgentPhase get() = agentView.phase

/** The manager counts this row in the Agents list's Needs you and its badges. */
val Session.countsAsNeedsYou: Boolean get() = agentView.counted == true

/** Working, but all it still runs in the background only waits (#6045): the view's `background` reason with `waiting`. */
val Session.waitsInBackgroundView: Boolean get() {
    // An older manager's row that says `background_waiting` without `background_working` (web `backgroundWaiting`):
    // working, and none of its folded children still at work or waiting on the user.
    if (view == null && backgroundWaiting && backgroundWorking == null) {
        return agentPhase == AgentPhase.Working && (children?.working ?: 0) == 0 && (children?.needsYou ?: 0) == 0
    }
    return (agentView.reason as? ReasonBackground)?.waiting == true
}

/**
 * The older host vocabulary ([AgentState]) read receipts, notifications, terminal controls and the composer still use,
 * as the web's `activityOf`: an older manager's row says it in `state` / `status`; a row with a view says it through
 * the view, Done alone not telling whether a reply is unread.
 */
internal fun Session.activityFromView(): AgentState {
    if (view == null) return AgentState.of(state, status)
    val shown = agentView
    val reason = shown.reason
    return when {
        shown.phase == AgentPhase.Working -> AgentState.Working
        shown.phase == AgentPhase.NeedsYou -> AgentState.NeedsYou
        reason is ReasonUnseen || (reason as? ReasonAsks)?.unseen == true -> AgentState.Unread
        reason is ReasonNotRunning -> AgentState.Offline
        reason is ReasonHostUnknown -> AgentState.Unknown
        else -> AgentState.Idle
    }
}

// Rank bands shared with server/internal/assistant/agentview/decide.go and web/src/lib/legacy-agent-view.ts
// (docs/protocol/agent-states.md "Rank", #19635): each phase starts at a multiple of ten, lower first. The legacy
// inference below must emit exactly these bands so the shared spec/fixtures/agent-view/cases.json replays identically
// on every client.
private const val RANK_ERROR = 0
private const val RANK_ERROR_RESUMING = 1
private const val RANK_NEEDS_YOU_COUNTED = 10
private const val RANK_NEEDS_YOU_UNCOUNTED = 11
private const val RANK_DONE_UNSEEN = 20
private const val RANK_DONE_ASKS = 21
private const val RANK_DONE_JUST_FINISHED = 22
private const val RANK_TURN = 30
private const val RANK_WORKING_BACKGROUND = 31
private const val RANK_WORKING_WAITING = 32
private const val RANK_SEEN = 40
private const val RANK_IDLE_HOST_UNKNOWN = 41
private const val RANK_IDLE_NOT_RUNNING = 42

private class WaitingRow(val cards: Int, val counted: Boolean, val held: Boolean = false)

private fun waiting(row: WaitingRow): AgentView {
    val reason: AgentReason = if (row.cards > 0) ReasonCards(n = row.cards, held = true.takeIf { row.held }) else ReasonTerminalDialog()
    return if (row.counted) AgentView(AgentPhase.NeedsYou, reason, counted = true, rank = RANK_NEEDS_YOU_COUNTED)
    else AgentView(AgentPhase.NeedsYou, reason, rank = RANK_NEEDS_YOU_UNCOUNTED)
}

/** The oldest hubs sent only `status` (spec/fixtures/sort/session_state.json); a present `state` wins, even one this build does not know. */
private fun hostState(s: Session): String = s.state ?: when (s.status) {
    "blocked" -> "needs_you"
    "done" -> "unread"
    "working", "idle", "offline" -> s.status
    else -> "unknown"
}

private fun turnView(s: Session, state: String): AgentView {
    if (state == "needs_you") return waiting(WaitingRow(0, counted = false))
    if (state == "working") return when {
        s.backgroundWorking != true -> AgentView(AgentPhase.Working, ReasonTurn(), rank = RANK_TURN)
        s.backgroundWaiting -> AgentView(AgentPhase.Working, ReasonBackground(waiting = true), rank = RANK_WORKING_WAITING)
        else -> AgentView(AgentPhase.Working, ReasonBackground(), rank = RANK_WORKING_BACKGROUND)
    }
    if (state != "idle" && state != "unread" && s.status == "interrupted") {
        val caps = s.capabilities
        val resumable = caps == null || caps.send || caps.terminal
        return AgentView(AgentPhase.Error, ReasonRestartInterrupted(resumable = true.takeIf { resumable }), rank = RANK_ERROR)
    }
    if (!s.startError.isNullOrEmpty() || !s.startErrorCode.isNullOrEmpty()) {
        return AgentView(AgentPhase.Error, ReasonStartRefused(code = s.startErrorCode?.takeIf(String::isNotEmpty),
            args = s.startErrorArgs?.takeIf(Map<String, String>::isNotEmpty)), rank = RANK_ERROR)
    }
    if (!s.turnError.isNullOrEmpty() && s.turnErrorKind != "stopped") {
        if (s.turnErrorKind == "usage_limit") {
            val resumes = s.turnErrorResumes == true
            return AgentView(AgentPhase.Error, ReasonUsageLimit(resetsAt = s.turnErrorResetsAt?.takeIf(String::isNotEmpty),
                resumes = true.takeIf { resumes }), rank = if (resumes) RANK_ERROR_RESUMING else RANK_ERROR)
        }
        return AgentView(AgentPhase.Error, ReasonModel(code = s.turnErrorCode?.takeIf(String::isNotEmpty)), rank = RANK_ERROR)
    }
    if ((state == "unread" || state == "idle") && s.awaitsReply) {
        val unseen = state == "unread"
        return AgentView(AgentPhase.Done, ReasonAsks(question = s.asks?.trim()?.takeIf(String::isNotEmpty),
            unseen = true.takeIf { unseen }), rank = if (unseen) RANK_DONE_UNSEEN else RANK_DONE_ASKS)
    }
    return when (state) {
        "unread" -> AgentView(AgentPhase.Done, ReasonUnseen(), rank = RANK_DONE_UNSEEN)
        "idle" -> if (s.work?.justFinished == true) AgentView(AgentPhase.Done, ReasonJustFinished(), rank = RANK_DONE_JUST_FINISHED)
            else AgentView(AgentPhase.Idle, ReasonSeen(), rank = RANK_SEEN)
        "offline" -> AgentView(AgentPhase.Idle, ReasonNotRunning(), rank = RANK_IDLE_NOT_RUNNING)
        else -> AgentView(AgentPhase.Idle, ReasonHostUnknown(), rank = RANK_IDLE_HOST_UNKNOWN)
    }
}

private val Session.listed: Boolean get() = !assistant && !hiddenByDirectory

/** The parent this row is folded under on its own computer; a cross-computer parent leaves it a row of its own. */
private val Session.localParent: String? get() {
    if (!foldedUnderMachineId.isNullOrEmpty() && foldedUnderMachineId != machineId) return null
    return foldedUnder?.takeIf { it.isNotEmpty() && it != sessionId }
}

/**
 * An older manager's row seen alone: its own cards and host state, without the other rows' cards, folds and mutes
 * ([legacyAgentViews] has those).
 */
fun inferAgentView(session: Session): AgentView {
    val state = hostState(session)
    val cards = session.pendingInteractions
    if (cards > 0 || state == "needs_you") {
        return waiting(WaitingRow(cards, counted = session.listed && !session.quiet && session.localParent == null))
    }
    return turnView(session, state)
}

private class OwnCards(var total: Int = 0, var supervised: Int = 0, var hasOwnerCard: Boolean = false)
private class FleetRow(var cards: Int = 0, var hasOwnerCard: Boolean = false, var hasDialog: Boolean = false)

/**
 * The views of one manager's [sessions] that came without one, as that manager would decide them: [sessions] are its
 * rows before folding, [interactions] its pending cards, [isMuted] the owner's mutes. A row's cards and a dialog count on
 * the row of its listed ancestor on the same computer; a card the task's supervisor holds is no one's yet (D11).
 */
fun legacyAgentViews(
    sessions: List<Session>,
    interactions: List<Interaction>,
    isMuted: (Session) -> Boolean = { false },
): Map<SessionKey, AgentView> {
    val byKey = LinkedHashMap<SessionKey, Session>()
    for (s in sessions) if (s.machineId.isNotBlank() && s.sessionId.isNotBlank()) byKey[s.key] = s

    val own = HashMap<SessionKey, OwnCards>()
    for (ix in interactions) {
        if (ix.id.isBlank() || ix.sessionKey !in byKey) continue
        val cards = own.getOrPut(ix.sessionKey, ::OwnCards)
        cards.total++
        if (!ix.delegating) cards.hasOwnerCard = true
        else if (ix.kind != "question") cards.supervised++
    }

    fun host(s: Session): Session {
        var at = s
        repeat(byKey.size) {
            val parent = at.localParent?.let { byKey[SessionKey(at.machineId, it)] }
            if (parent == null || !parent.listed) return at
            at = parent
        }
        return at
    }

    val rows = HashMap<SessionKey, FleetRow>()
    for (s in byKey.values) {
        if (!s.listed) continue
        val cards = own[s.key]
        val count = cards?.let { it.total - it.supervised } ?: 0
        val dialog = cards == null && hostState(s) == "needs_you"
        if (count == 0 && !dialog) continue
        val row = rows.getOrPut(host(s).key, ::FleetRow)
        row.cards += count
        row.hasOwnerCard = row.hasOwnerCard || cards?.hasOwnerCard == true
        row.hasDialog = row.hasDialog || dialog
    }

    return byKey.mapValues { (key, s) ->
        val row = rows[key]
        val cards = own[key]
        val muted = isMuted(s)
        val view = when {
            row != null -> waiting(WaitingRow(row.cards, counted = !muted && !s.quiet && (row.hasOwnerCard || row.hasDialog),
                held = !row.hasOwnerCard))
            cards != null && cards.total == cards.supervised -> AgentView(AgentPhase.Working, ReasonTurn(), rank = RANK_TURN)
            cards != null -> waiting(WaitingRow(cards.total, counted = false, held = !cards.hasOwnerCard))
            else -> turnView(s, hostState(s))
        }
        if (muted && view.phase != AgentPhase.NeedsYou && view.phase != AgentPhase.Idle) view.copy(rank = view.rank / 10 * 10 + 9)
        else view
    }
}

/**
 * [sessions] with every missing view resolved by its own manager's rows and cards ([legacyAgentViews]); a list whose rows
 * all carry the manager's view comes back as it is.
 */
fun withAgentViews(sessions: List<Session>, interactions: List<Interaction>, isMuted: (Session) -> Boolean = { false }): List<Session> {
    if (sessions.all { it.view != null }) return sessions
    val resolved = HashMap<SessionKey, AgentView>()
    for ((manager, own) in sessions.groupBy { it.manager.orEmpty() }) {
        if (own.all { it.view != null }) continue
        val cards = interactions.filter { (it.manager ?: sessions.firstOrNull { s -> s.key == it.sessionKey }?.manager).orEmpty() == manager }
        legacyAgentViews(own, cards, isMuted).forEach { (key, view) -> resolved[key] = view }
    }
    return sessions.map { s -> if (s.view != null) s else resolved[s.key]?.let { s.copy(view = it) } ?: s }
}
