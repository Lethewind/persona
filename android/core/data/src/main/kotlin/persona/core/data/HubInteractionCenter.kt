package persona.core.data

import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.domain.answer.Delegated
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.encodeToString
import java.time.Instant

class HubInteractionCenter(
    private val transport: ChatTransport,
    connection: HubConnection,
    private val scope: CoroutineScope,
    private val snapshots: ListSnapshotStore? = null,
    /** The hub's sessions: where an agent stood when its card was answered here ([answered]). */
    private val sessions: StateFlow<List<Session>>? = null,
    /** When a card is answered here ([AnsweredMark.at]). */
    private val clock: () -> Instant = Instant::now,
) : InteractionCenter {
    private val mutablePending = MutableStateFlow<List<Interaction>>(emptyList())
    override val pending = mutablePending.asStateFlow()
    private val mutableArrivals = MutableSharedFlow<Interaction>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    override val arrivals = mutableArrivals.asSharedFlow()
    private val mutableLostAnswers = MutableSharedFlow<Unit>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    override val lostAnswers = mutableLostAnswers.asSharedFlow()
    private val mutableAnswered = MutableStateFlow<Map<SessionKey, AnsweredMark>>(emptyMap())
    /** The agents a card was answered for here in the last [ANSWERED_MILLIS] (#4525, [answeredSessions]). */
    val answered = mutableAnswered.asStateFlow()
    private val mutableDelegated = MutableStateFlow<List<DelegatedAnswer>>(emptyList())
    override val delegated = mutableDelegated.asStateFlow()
    private val mutableReanswered = MutableStateFlow<Map<String, Map<String, String>>>(emptyMap())
    override val reanswered = mutableReanswered.asStateFlow()
    private val lock = Mutex()
    private val refreshing = Mutex()
    private var revision = 0L
    private val changes = InteractionChangeLog()
    /** Delivery revisions of open cards. A late HTTP receipt must yield to newer pushes and lists (#18270). */
    private data class DeliveryRevision(
        val at: Long,
        val receipt: Boolean,
        val previous: String?,
        val interruptReceipt: Boolean = false,
    )
    private val deliveryRevisions = mutableMapOf<String, DeliveryRevision>()
    /**
     * Requests that ended here (answered, gone, resolved by an event): a snapshot that still lists one, fetched or
     * served before the hub caught up, does not bring its card back (#1688). A live event for the id does. Local
     * answers retain the occurrence's full RFC3339 timestamp so a later same-id replacement is not filtered (#11310).
     */
    private val ended = LinkedHashMap<String, String?>()
    /**
     * Of those, the ones this device ended (answered, found over): the hub still lists one until the node ends it, and
     * the pending-card snapshot after a hello that resumes sends it again as an `interaction` frame (#2767). A frame for
     * the same occurrence never brings it back; a strictly later occurrence may be raised again under the same id.
     */
    private val endedHere = LinkedHashMap<String, String?>()
    /** Cards the hub withdrew (interaction_resolved), newest last: the event often comes before the answer's own reply. */
    private val withdrawn = LinkedHashSet<String>()
    private var discarded = emptySet<String>()

    private val restored = scope.async {
        lock.withLock {
            // Unlike a cache, dismissal must not silently forget a failed read or write.
            discarded = snapshots?.read("discarded-interactions")?.let { JsonCodec.decodeFromString<Set<String>>(it) }.orEmpty()
            snapshots.restore<List<Interaction>>("interactions")?.let { list ->
                mutablePending.value = list.filterNot { it.id in discarded }
            }
        }
    }

    init {
        scope.launch(start = CoroutineStart.UNDISPATCHED) {
            connection.events.collect { event -> restored.await(); lock.withLock {
                when (event) {
                    is InteractionEvent -> {
                        val incoming = event.interaction
                        val previous = mutablePending.value.firstOrNull { it.id == incoming.id }
                        val stale = previous != null && laterTime(previous.createdAt, incoming.createdAt)
                        if (!stale && incoming.id !in discarded && !endedOccurrence(incoming, endedHere) && !earlierThanEnded(incoming, ended)) {
                            // Looking and supervisor-held cards stay quiet until handed over or escalated (#17453).
                            val replacement = previous != null && laterTime(incoming.createdAt, previous.createdAt)
                            val announces = !incoming.delegating && (previous == null || previous.delegating || replacement)
                            // A live card may be raised again after a hub withdrawal. An older replay is rejected above,
                            // so accepting this event also lets a later snapshot keep the card the hub just raised.
                            ended.remove(incoming.id)
                            change(incoming.id, incoming)
                            if (announces && !incoming.isDisplayMirror) mutableArrivals.tryEmit(incoming)
                        }
                    }
                    is InteractionResolvedEvent -> {
                        val current = mutablePending.value.firstOrNull { it.id == event.id }
                        if (current != null && event.createdAt != null && laterTime(current.createdAt, event.createdAt)) {
                            // A delayed resolution for an earlier occurrence cannot withdraw its replacement.
                        } else {
                            // The assistant's answer to a question whose card this device had: it stays in its chat.
                            if (event.byAssistant) current?.let { keepDelegated(it, event.answers, event.reason.orEmpty()) }
                            val lost = event.answerDelivery == AnswerDelivery.GONE_CODE
                            withdrew(event.id); end(event.id, here = lost, occurrence = event.createdAt)
                            if (lost && current != null) mutableLostAnswers.tryEmit(Unit)
                        }
                    }
                    is InteractionReansweredEvent -> noteReanswer(event.id, event.answers)
                    else -> Unit
                }
            } }
        }
        scope.launch {
            // A resumed socket already had the pending snapshot and every answer missed (#1574).
            connection.state.collect { if (it == ConnectionState.Online && !connection.resumed) quietly { refresh() } }
        }
    }

    override suspend fun refresh() = refreshing.withLock {
        restored.await()
        val before = lock.withLock { revision }
        try {
            val fetched = transport.interactions()
            lock.withLock {
                val merged = fetched.filterNot { endedOccurrence(it, ended) || it.id in discarded }.associateBy { it.id }.toMutableMap()
                mutablePending.value.forEach { current ->
                    val snapshot = merged[current.id]
                    if (snapshot != null && laterTime(current.createdAt, snapshot.createdAt)) merged[current.id] = current
                }
                changes.after(before).forEach { (id, change) ->
                    if (change.second == null) merged.remove(id) else merged[id] = change.second!!
                }
                val previous = mutablePending.value.associateBy { it.id }
                merged.replaceAll { id, snapshot ->
                    val current = previous[id]
                    val update = deliveryRevisions[id]
                    if (current != null && current.createdAt == snapshot.createdAt &&
                        update?.receipt == true && update.at > before && snapshot.answerDelivery == update.previous &&
                        (!update.interruptReceipt || snapshot.canInterruptAnswer == true)
                    ) {
                        // A list already on its way can still carry the pre-answer or pre-interrupt value. It owns
                        // membership and any other delivery state it reports; only that older value yields to the receipt.
                        if (update.interruptReceipt) snapshot.copy(canInterruptAnswer = false)
                        else snapshot.copy(answerDelivery = current.answerDelivery)
                    } else {
                        noteDelivery(current, snapshot)
                        snapshot
                    }
                }
                deliveryRevisions.keys.retainAll(merged.keys)
                mutablePending.value = merged.values.toList()
                snapshots.save("interactions", mutablePending.value)
            }
        } finally {
            lock.withLock { changes.clear() }
        }
    }

    override suspend fun resolve(id: String, resolution: Resolution) { resolveOutcome(id, resolution) }

    override suspend fun discardLocal(id: String) {
        restored.await()
        lock.withLock {
            val disk = checkNotNull(snapshots) { "Local dismissal storage is unavailable" }
            val next = discarded + id
            disk.write("discarded-interactions", JsonCodec.encodeToString(next))
            discarded = next
            end(id)
        }
    }

    override suspend fun resolveOutcome(id: String, resolution: Resolution): ResolveOutcome =
        resolveOutcome(id, resolution, handoffCard = false)

    override suspend fun resolveOutcome(id: String, resolution: Resolution, handoffCard: Boolean): ResolveOutcome =
        resolveOutcome(id, null, resolution, handoffCard)

    override suspend fun resolveOccurrence(interaction: Interaction, resolution: Resolution, handoffCard: Boolean): ResolveOutcome =
        resolveOutcome(interaction.id, interaction, resolution, handoffCard)

    private suspend fun resolveOutcome(id: String, displayed: Interaction?, resolution: Resolution, handoffCard: Boolean): ResolveOutcome {
        restored.await()
        val interruptQueued = resolution.action == AnswerDelivery.INTERRUPT_AND_DELIVER_ACTION
        val (card, before) = lock.withLock {
            val current = mutablePending.value.firstOrNull { it.id == id }
            // A displayed card pins its occurrence. The live copy may have locked it since the user tapped.
            val target = displayed ?: current
            val live = current?.takeIf { it.createdAt == target?.createdAt } ?: target
            when (live?.answerDeliveryState) {
                AnswerDelivery.Queued -> if (!interruptQueued || live.canInterruptAnswer != true) {
                    return ResolveOutcome(status = AnswerDelivery.Queued.wire)
                }
                AnswerDelivery.Unconfirmed -> throw CodexAnswerUnconfirmedException()
                else -> Unit
            }
            target to revision
        }
        val asked = card?.sessionKey
        val since = asked?.let { key -> sessions?.value?.firstOrNull { it.key == key }?.stateSince }
        val marked = handoffCard && resolution.allow == true && card?.isSecretHandoff == true
        val envMarked = handoffCard && resolution.allow == true && card?.secretRun?.delivery == "env"
        val outcome = try {
            // Queue-capable cards pin the occurrence even for an ID-only caller. Other ID-only calls keep the
            // legacy dispatch because interface delegation may bypass the transport's resolveOutcome override.
            if (card != null && (displayed != null || card.canQueueAnswer == true)) {
                transport.resolveOccurrence(card, resolution, handoffCard = marked || envMarked)
            } else if (marked || envMarked) transport.resolveOutcome(id, resolution, handoffCard = true, secretRunEnv = envMarked)
            else transport.resolveOutcome(id, resolution)
        } catch (unconfirmed: CodexAnswerUnconfirmedException) {
            noteDeliveryReceipt(card, before, AnswerDelivery.Unconfirmed)
            throw unconfirmed
        } catch (gone: CodexAnswerGoneException) {
            lock.withLock {
                val current = mutablePending.value.firstOrNull { it.id == id }
                val tell = (current == null || current.createdAt == card?.createdAt) &&
                    (card == null || !endedOccurrence(card, endedHere))
                end(id, here = true, occurrence = card?.createdAt)
                if (tell) mutableLostAnswers.tryEmit(Unit)
            }
            throw gone
        } catch (gone: InteractionGoneException) {
            lock.withLock { end(id, here = true, occurrence = card?.createdAt) }
            throw gone
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            // A live delivery state can settle an uncertain HTTP request before its retry window ends.
            val delivery = lock.withLock {
                mutablePending.value.firstOrNull { it.id == id && it.createdAt == card?.createdAt }?.answerDeliveryState
            }
            when (delivery) {
                AnswerDelivery.Queued -> if (!interruptQueued) return ResolveOutcome(status = AnswerDelivery.Queued.wire) else throw failure
                AnswerDelivery.Unconfirmed -> throw CodexAnswerUnconfirmedException()
                else -> throw failure
            }
        }
        if (outcome.queued) {
            if (interruptQueued) noteInterruptReceipt(card, before)
            else noteDeliveryReceipt(card, before, AnswerDelivery.Queued)
            return outcome
        }
        val seen = lock.withLock {
            end(id, here = true, occurrence = card?.createdAt)
            // The assistant answered first: its answer shows in the chat, where the user may change it (iOS `resolve`).
            val effective = outcome.resolution
            if (outcome.already && card != null && effective?.answeredBy == DelegatedAnswer.ASSISTANT) {
                keepDelegated(card, effective.answers.orEmpty(), effective.reason.orEmpty())
            }
            id in withdrawn
        }
        // Answered (now, or already): its agent goes on. An expired or withdrawn card (gone) says nothing of that, and a
        // card handed back to the computer, now or already (a second tap), leaves the agent waiting there (#709, as the
        // web's card-answer.ts).
        val handedBack = if (outcome.already) outcome.status == "dismissed" else resolution.dismiss == true
        if (!handedBack) asked?.let { answered(it, AnsweredMark(since, id, pending = !outcome.already && !seen, at = clock())) }
        return outcome
    }

    private suspend fun noteDeliveryReceipt(card: Interaction?, before: Long, delivery: AnswerDelivery) = lock.withLock {
        if (card == null) return@withLock
        val current = mutablePending.value.firstOrNull { it.id == card.id && it.createdAt == card.createdAt } ?: return@withLock
        if ((deliveryRevisions[card.id]?.at ?: 0) <= before && current.answerDelivery != delivery.wire) {
            val updated = current.copy(answerDelivery = delivery.wire)
            noteDelivery(current, updated, receipt = true)
            mutablePending.update { list -> list.map { if (it.id == card.id) updated else it } }
            snapshots.save("interactions", mutablePending.value)
        }
    }

    private suspend fun noteInterruptReceipt(card: Interaction?, before: Long) = lock.withLock {
        if (card == null) return@withLock
        val current = mutablePending.value.firstOrNull { it.id == card.id && it.createdAt == card.createdAt } ?: return@withLock
        if ((deliveryRevisions[card.id]?.at ?: 0) <= before && current.canInterruptQueuedAnswer) {
            val updated = current.copy(canInterruptAnswer = false)
            noteDelivery(current, updated, receipt = true, interruptReceipt = true)
            mutablePending.update { list -> list.map { if (it.id == card.id) updated else it } }
            snapshots.save("interactions", mutablePending.value)
        }
    }

    override suspend fun replyOwnerApproval(interaction: Interaction, phrase: String) {
        restored.await()
        transport.replyOwnerApproval(interaction, phrase)
        lock.withLock { end(interaction.id, here = true, occurrence = interaction.createdAt) }
    }

    override fun dropDelegated(id: String) = mutableDelegated.update { list -> list.filterNot { it.id == id } }

    override suspend fun reanswer(id: String, answers: Map<String, String>, manager: String?) {
        transport.reanswer(id, answers, manager)
        noteReanswer(id, answers)
    }

    /** A question the assistant answered, once, the oldest put away past [Delegated.KEPT] (iOS `keepDelegated`). */
    private fun keepDelegated(card: Interaction, answers: Map<String, String>, reason: String) {
        if (card.kind != "question") return
        mutableDelegated.update { list ->
            if (list.any { it.id == card.id }) list else (list + DelegatedAnswer(card, answers, reason, clock())).takeLast(Delegated.KEPT)
        }
    }

    /** The hub names only the questions that changed: an earlier change to another question of the card stays. */
    private fun noteReanswer(id: String, answers: Map<String, String>) {
        if (answers.isEmpty()) return
        mutableReanswered.update { it + (id to it[id].orEmpty() + answers) }
    }

    private fun answered(key: SessionKey, mark: AnsweredMark) {
        mutableAnswered.update { it + (key to mark) }
        scope.launch {
            delay(ANSWERED_MILLIS)
            // A later answer for the same agent keeps its own time.
            mutableAnswered.update { if (it[key]?.answer === mark.answer) it - key else it }
        }
    }

    /** The hub withdrew a card: an answer here for it is no longer waiting on that (under [lock]). */
    private fun withdrew(id: String) {
        withdrawn.remove(id)
        withdrawn.add(id)
        while (withdrawn.size > ENDED_LIMIT) withdrawn.remove(withdrawn.first())
        mutableAnswered.update { marks ->
            if (marks.values.none { it.card == id && it.pending }) marks
            else marks.mapValues { (_, mark) -> if (mark.card == id && mark.pending) mark.withdrawn() else mark }
        }
    }

    private fun laterTime(candidate: String?, ended: String?): Boolean {
        val left = parseTime(candidate) ?: return false
        val right = parseTime(ended) ?: return false
        return left > right
    }

    private fun endedOccurrence(interaction: Interaction, markers: Map<String, String?>): Boolean {
        if (!markers.containsKey(interaction.id)) return false
        val ended = markers[interaction.id]
        return ended == null || !laterTime(interaction.createdAt, ended)
    }

    private fun earlierThanEnded(interaction: Interaction, markers: Map<String, String?>): Boolean {
        val ended = markers[interaction.id] ?: return false
        return laterTime(ended, interaction.createdAt)
    }

    private fun rememberEnded(markers: LinkedHashMap<String, String?>, id: String, occurrence: String?) {
        val previous = markers[id]
        // An id-only hub withdrawal stays id-only. Otherwise an old completion must not downgrade a newer occurrence.
        if (markers.containsKey(id) && occurrence != null && (previous == null || !laterTime(occurrence, previous))) return
        markers.remove(id)
        markers[id] = occurrence
        while (markers.size > ENDED_LIMIT) markers.remove(markers.keys.first())
    }

    private suspend fun end(id: String, here: Boolean = false, occurrence: String? = null) {
        rememberEnded(ended, id, occurrence)
        if (here) rememberEnded(endedHere, id, occurrence)
        val current = mutablePending.value.firstOrNull { it.id == id }
        if (current == null || !laterTime(current.createdAt, occurrence)) change(id, null)
    }

    private suspend fun change(id: String, interaction: Interaction?) {
        if (interaction == null) deliveryRevisions.remove(id)
        else noteDelivery(mutablePending.value.firstOrNull { it.id == id }, interaction)
        val changeRevision = ++revision
        // Only an in-flight snapshot read needs this journal; ordinary pending updates already hold the object.
        if (refreshing.isLocked) changes.record(id, changeRevision, interaction)
        mutablePending.update { list -> list.filterNot { it.id == id } + listOfNotNull(interaction) }
        snapshots.save("interactions", mutablePending.value)
    }

    private fun noteDelivery(
        previous: Interaction?,
        current: Interaction,
        receipt: Boolean = false,
        interruptReceipt: Boolean = false,
    ) {
        if (previous == null || previous.createdAt != current.createdAt ||
            previous.answerDelivery != current.answerDelivery ||
            previous.answerQueuedAt != current.answerQueuedAt ||
            previous.answerWaitReason != current.answerWaitReason ||
            previous.canInterruptAnswer != current.canInterruptAnswer
        ) {
            deliveryRevisions[current.id] = DeliveryRevision(++revision, receipt, previous?.answerDelivery, interruptReceipt)
        }
    }

    internal class InteractionChangeLog {
        private val entries = LinkedHashMap<String, Pair<Long, Interaction?>>()

        fun record(id: String, revision: Long, interaction: Interaction?) {
            entries.remove(id)
            entries[id] = revision to interaction
        }

        fun after(revision: Long): Map<String, Pair<Long, Interaction?>> =
            entries.filterValues { it.first > revision }

        fun clear() {
            entries.clear()
        }

        internal val size: Int get() = entries.size
    }

    internal companion object {
        const val ENDED_LIMIT = 512
        /** As the web's answered cards (store.ts ANSWERED_MS): long enough for the node's next sessions push. */
        const val ANSWERED_MILLIS = 20_000L
    }
}
