package persona.core.data

import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.Resolution
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.CodexAnswerGoneException
import persona.core.contracts.api.CodexAnswerUnconfirmedException
import persona.core.contracts.api.ResolveOutcome

@OptIn(ExperimentalCoroutinesApi::class)
class QueuedAnswerTest {
    private val card = Interaction("question", "computer", "session", kind = "question",
        createdAt = "2026-11-24T01:02:03.123456789Z", canQueueAnswer = true)
    private val answer = Resolution(answers = mapOf("Review?" to "Quick"))
    private val queued = ResolveOutcome(status = "queued")

    private class Transport : ChatTransport by FakeChatTransport() {
        var list: suspend () -> List<Interaction> = { emptyList() }
        var reply: suspend () -> ResolveOutcome = { error("Unexpected resolve request") }
        val sent = mutableListOf<Interaction>()
        val sentResolutions = mutableListOf<Resolution>()
        override suspend fun interactions() = list()
        override suspend fun resolveOccurrence(interaction: Interaction, resolution: Resolution, handoffCard: Boolean): ResolveOutcome {
            sent += interaction
            sentResolutions += resolution
            return reply()
        }
    }

    private inner class Fixture(scope: CoroutineScope) {
        val connection = FakeConnection().apply { resumed = true }
        val transport = Transport().apply { list = { listOf(card) }; reply = { queued } }
        val center = HubInteractionCenter(transport, connection, scope)
        var lost = 0
        init {
            scope.launch { center.lostAnswers.collect { lost++ } }
        }
        suspend fun push(interaction: Interaction) = connection.events.emit(InteractionEvent(interaction))
        suspend fun close(gone: Boolean = false) = connection.events.emit(InteractionResolvedEvent(
            card.id, createdAt = card.createdAt, answerDelivery = if (gone) "codex_answer_gone" else null,
        ))
        suspend fun submit() = center.resolveOccurrence(card, answer)
    }

    @Test fun queuedReceiptKeepsTheQuestionAndBlocksAnotherResolve() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        assertEquals(queued, f.center.resolveOutcome(card.id, answer))
        assertEquals(card.copy(answerDelivery = "queued"), f.center.pending.value.single())
        assertTrue(f.center.answered.value.isEmpty())
        assertEquals(queued, f.submit()) // A tap on the earlier copy of the card still cannot send.
        assertEquals(listOf(card), f.transport.sent)
    }

    @Test fun interruptAndDeliverBypassesQueuedShortCircuitOnceAndPropagatesFailures() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        assertEquals(queued, f.submit())
        val waiting = card.copy(
            answerDelivery = "queued",
            answerQueuedAt = "2026-12-21T04:10:14Z",
            answerWaitReason = "claude_hook_unavailable",
            canInterruptAnswer = true,
        )
        f.push(waiting)
        runCurrent()
        assertEquals(waiting, f.center.pending.value.single())

        // Ordinary duplicate answer still short-circuits while queued.
        assertEquals(queued, f.center.resolveOccurrence(waiting, answer))
        assertEquals(1, f.transport.sent.size)

        // Network failure during interrupt_and_deliver propagates instead of being swallowed as queued.
        val interrupt = Resolution(action = "interrupt_and_deliver")
        f.transport.reply = { throw IOException("link dropped") }
        assertTrue(runCatching { f.center.resolveOccurrence(waiting, interrupt) }.exceptionOrNull() is IOException)
        assertEquals(true, f.center.pending.value.single().canInterruptAnswer)

        // Accepted interrupt_and_deliver clears local canInterruptAnswer and resists stale snapshots.
        val staleList = CompletableDeferred<List<Interaction>>()
        f.transport.list = { staleList.await() }
        val refreshing = launch { f.center.refresh() }
        runCurrent()
        f.transport.reply = { queued }
        assertEquals(queued, f.center.resolveOccurrence(waiting, interrupt))
        assertEquals(false, f.center.pending.value.single().canInterruptAnswer)
        staleList.complete(listOf(waiting))
        refreshing.join()
        assertEquals(false, f.center.pending.value.single().canInterruptAnswer)

        // A second interrupt tap while canInterruptAnswer is false short-circuits.
        val countBefore = f.transport.sent.size
        assertEquals(queued, f.center.resolveOccurrence(waiting, interrupt))
        assertEquals(countBefore, f.transport.sent.size)
        assertEquals(interrupt, f.transport.sentResolutions.last())
    }

    @Test fun liveDeliveryBeatsBothAnOlderSnapshotAndALateQueuedReceipt() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        val receipt = CompletableDeferred<ResolveOutcome>()
        f.transport.reply = { receipt.await() }
        val sending = async { f.submit() }
        val oldList = CompletableDeferred<List<Interaction>>()
        f.transport.list = { oldList.await() }
        val refreshing = launch { f.center.refresh() }
        runCurrent()

        val draft = card.copy(answerDelivery = "input_draft")
        f.push(draft)
        runCurrent()
        oldList.complete(listOf(card))
        refreshing.join()
        receipt.complete(queued)
        assertEquals(queued, sending.await())
        assertEquals(draft, f.center.pending.value.single())
        assertEquals(queued, f.center.resolveOccurrence(draft, answer))
        assertEquals(listOf(card, draft), f.transport.sent)
        assertEquals("queued", f.center.pending.value.single().answerDelivery)
    }

    @Test fun aRefreshThatLandsBeforeTheReceiptCanUnlockOrClearDelivery() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        val receipt = CompletableDeferred<ResolveOutcome>()
        f.transport.reply = { receipt.await() }
        val sending = async { f.submit() }
        runCurrent()

        val dialog = card.copy(answerDelivery = "dialog_open")
        f.transport.list = { listOf(dialog) }
        f.center.refresh()
        receipt.complete(queued)
        sending.await()
        assertEquals(dialog, f.center.pending.value.single())
        f.transport.list = { listOf(card) }
        f.center.refresh()
        assertNull(f.center.pending.value.single().answerDelivery)
    }

    @Test fun aListAlreadyInFlightCannotUndoAReceiptWithItsOldValue() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        val oldList = CompletableDeferred<List<Interaction>>()
        f.transport.list = { oldList.await() }
        val refreshing = launch { f.center.refresh() }
        runCurrent()
        f.submit()
        oldList.complete(listOf(card))
        refreshing.join()
        assertEquals("queued", f.center.pending.value.single().answerDelivery)
    }

    @Test fun aPushedQueueAvoidsAFailureWhenTheHttpReceiptIsLost() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        val linkLost = CompletableDeferred<Unit>()
        f.transport.reply = { linkLost.await(); throw IOException("Connection closed") }
        val sending = async { f.submit() }
        runCurrent()
        f.push(card.copy(answerDelivery = "queued"))
        runCurrent()
        linkLost.complete(Unit)
        assertEquals(queued, sending.await())
        assertEquals("queued", f.center.pending.value.single().answerDelivery)
    }

    @Test fun aLateReceiptCannotBringBackAClosedQuestionOrLockItsReplacement() = runTest {
        for (replacement in listOf(null, card.copy(createdAt = "2026-11-24T01:02:04Z"))) {
            val f = Fixture(backgroundScope)
            f.center.refresh()
            val receipt = CompletableDeferred<ResolveOutcome>()
            f.transport.reply = { receipt.await() }
            val sending = async { f.submit() }
            runCurrent()
            f.close()
            replacement?.let { f.push(it) }
            runCurrent()
            receipt.complete(queued)
            sending.await()
            assertEquals(listOfNotNull(replacement), f.center.pending.value)
        }
    }

    @Test fun anInFlightListCanStillRemoveTheCardAfterItsQueuedReceipt() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        val list = CompletableDeferred<List<Interaction>>()
        f.transport.list = { list.await() }
        val refreshing = launch { f.center.refresh() }
        runCurrent()
        f.submit()
        list.complete(emptyList())
        refreshing.join()
        assertTrue(f.center.pending.value.isEmpty())
    }

    @Test fun unconfirmedKeepsTheCardLockedUntilTheHubChangesDelivery() = runTest {
        val f = Fixture(backgroundScope)
        f.center.refresh()
        f.transport.reply = { throw CodexAnswerUnconfirmedException() }
        assertTrue(runCatching { f.submit() }.exceptionOrNull() is CodexAnswerUnconfirmedException)
        assertEquals("unconfirmed", f.center.pending.value.single().answerDelivery)
        assertTrue(runCatching { f.submit() }.exceptionOrNull() is CodexAnswerUnconfirmedException)
        assertEquals(listOf(card), f.transport.sent)
        val draft = card.copy(answerDelivery = "input_draft")
        f.push(draft)
        runCurrent()
        f.transport.reply = { queued }
        assertEquals(queued, f.center.resolveOccurrence(draft, answer))
        assertEquals(listOf(card, draft), f.transport.sent)
    }

    @Test fun goneClosesAndNotifiesOnceWhetherPushOrHttpArrivesFirst() = runTest {
        for (pushFirst in listOf(false, true)) {
            val f = Fixture(backgroundScope)
            f.center.refresh()
            val finish = CompletableDeferred<Unit>()
            f.transport.reply = { finish.await(); throw CodexAnswerGoneException() }
            val sending = async { runCatching { f.submit() }.exceptionOrNull() }
            runCurrent()
            if (pushFirst) {
                f.close(gone = true)
                runCurrent()
            }
            finish.complete(Unit)
            assertTrue(sending.await() is CodexAnswerGoneException)
            if (!pushFirst) f.close(gone = true)
            f.push(card)
            f.center.refresh()
            runCurrent()

            assertEquals(1, f.lost)
            assertTrue(f.center.pending.value.isEmpty())
            assertTrue(f.center.answered.value.isEmpty())
        }
    }
}
