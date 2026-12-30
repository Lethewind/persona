package persona.feature.chat

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.DirectionClearAnswer
import persona.core.contracts.api.DirectionClearPhase
import persona.core.contracts.api.DirectionClearReceipt
import persona.core.contracts.api.DirectionClearRefusal
import persona.core.contracts.api.DirectionClearRefusalCode
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.DirectionClearTurnStatus
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.InlineTone
import java.io.IOException
import java.time.Instant

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class DirectionClearControllerTest {
    private val resources = ApplicationProvider.getApplicationContext<Context>().resources
    private val session = SessionKey("mac-1", "dir-1")
    private val baseTime = Instant.parse("2026-12-30T10:00:00Z")

    private class FakeManagement : AssistantManagement {
        val requests = mutableListOf<DirectionClearRequest>()
        val probeQueue = ArrayDeque<() -> ConversationSwitchState>()
        val clearQueue = ArrayDeque<() -> DirectionClearAnswer>()
        var defaultState: ConversationSwitchState = ConversationSwitchState(enabled = true, epoch = 3, directionClear = true)

        override suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState =
            if (probeQueue.isEmpty()) defaultState else probeQueue.removeFirst().invoke()

        override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearAnswer {
            requests += request
            return clearQueue.removeFirst().invoke()
        }

        override suspend fun warm() = Unit
        override suspend fun config() = AssistantConfig()
        override suspend fun updateConfig(update: AssistantConfigUpdate) = AssistantConfig()
        override suspend fun endConversation(session: SessionKey) = Unit
        override suspend fun tasks() = emptyList<ScheduledTask>()
        override suspend fun saveTask(task: ScheduledTask) = task
        override suspend fun deleteTask(id: String) = Unit
        override suspend fun runTask(id: String) = SessionKey("mac-1", id)
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs() = emptyList<Run>()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = Unit
        override suspend fun memory() = emptyList<MemoryFile>()
        override suspend fun saveMemory(name: String, content: String) = Unit
        override suspend fun deleteMemory(name: String) = Unit
    }

    private class ClientError(
        override val status: Int,
        message: String,
        override val code: String? = null,
    ) : Exception(message), HubCodedFailure

    private fun acceptedReceipt(opId: String, epoch: Long = 4, clearFloorSeq: Int = 0) = DirectionClearAnswer.Receipt(
        200,
        DirectionClearReceipt(
            operationId = opId,
            epoch = epoch,
            phase = DirectionClearPhase.Accepted,
            history = "hist-$epoch",
            clearFloorAt = "2026-12-30T10:01:00Z",
            clearFloorSeq = clearFloorSeq,
        ),
    )

    private fun controller(
        scope: TestScope,
        onCleared: suspend () -> Unit = {},
        onRefresh: suspend () -> Unit = {},
        onNotice: (String) -> Unit = {},
        now: () -> Instant = { baseTime },
        opId: () -> String = { "op-1" },
        maxPolls: Int = 5,
    ) = DirectionClearController(
        scope = scope,
        resources = resources,
        onCleared = onCleared,
        onRefresh = onRefresh,
        onSuccessNotice = onNotice,
        now = now,
        newOperationId = opId,
        delayMillis = {},
        maxPolls = maxPolls,
    )

    @Test fun immediateAcceptUpdatesEpochReloadsChatAndNotifies() = runTest {
        val api = FakeManagement()
        api.clearQueue += { acceptedReceipt("op-1", epoch = 4, clearFloorSeq = 41) }
        api.probeQueue += { ConversationSwitchState(enabled = true, epoch = 3, directionClear = true) }
        api.probeQueue += { ConversationSwitchState(enabled = true, epoch = 4, directionClear = true) }
        var cleared = 0
        val reloadedReceipts = mutableListOf<DirectionClearReceipt>()
        val notices = mutableListOf<String>()
        val ctl = controller(this, onCleared = { cleared++ }, onNotice = { notices += it })
        ctl.attachChatReload { reloadedReceipts += it }

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()
        assertTrue(ctl.offered)
        assertTrue(ctl.interceptsSend)

        var started = 0
        var failed = 0
        ctl.requestClear(onStart = { started++ }, onFailed = { failed++ })
        advanceUntilIdle()

        assertEquals(1, started)
        assertEquals(0, failed)
        assertEquals(1, api.requests.size)
        assertEquals(DirectionClearRequest("mac-1", "op-1", 3L), api.requests.single())
        assertEquals(4L, ctl.epoch)
        assertEquals(1, cleared)
        assertEquals(1, reloadedReceipts.size)
        assertEquals("hist-4", reloadedReceipts.single().history)
        assertEquals(41, reloadedReceipts.single().clearFloorSeq)
        assertEquals(listOf("Direction chat cleared"), notices)
        assertFalse(ctl.busy)
        assertNull(ctl.statusMessage)
    }

    @Test fun polls202InProgressWithSameOperationIdUntilAccepted() = runTest {
        val api = FakeManagement()
        api.clearQueue += { DirectionClearAnswer.Receipt(202, DirectionClearReceipt(operationId = "op-1", epoch = 3, phase = DirectionClearPhase.Preparing)) }
        api.clearQueue += { DirectionClearAnswer.Receipt(202, DirectionClearReceipt(operationId = "op-1", epoch = 3, phase = DirectionClearPhase.Active)) }
        api.clearQueue += { acceptedReceipt("op-1", epoch = 4) }
        var cleared = 0
        val ctl = controller(this, onCleared = { cleared++ })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()
        ctl.requestClear()
        advanceUntilIdle()

        assertEquals(3, api.requests.size)
        assertTrue(api.requests.all { it.operationId == "op-1" && it.expectedEpoch == 3L })
        assertEquals(1, cleared)
    }

    @Test fun unknownPhaseOn202ContinuesPollingAndOn200OffersIdempotentRetry() = runTest {
        val api = FakeManagement()
        var seq = 0
        api.clearQueue += {
            DirectionClearAnswer.Receipt(
                202,
                DirectionClearReceipt(operationId = "op-1", epoch = 3, phase = DirectionClearPhase.Unknown("draining")),
            )
        }
        api.clearQueue += { acceptedReceipt("op-1", epoch = 4) }
        api.clearQueue += {
            DirectionClearAnswer.Receipt(
                200,
                DirectionClearReceipt(operationId = "op-2", epoch = 4, phase = DirectionClearPhase.Unknown("settled_v2")),
            )
        }
        api.clearQueue += { acceptedReceipt("op-2", epoch = 5) }
        var cleared = 0
        val ctl = controller(this, onCleared = { cleared++ }, opId = { "op-${++seq}" })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()

        // Unknown 202 phase from a newer hub keeps polling with the same operation ID.
        ctl.requestClear()
        advanceUntilIdle()
        assertEquals(2, api.requests.size)
        assertEquals("op-1", api.requests[0].operationId)
        assertEquals("op-1", api.requests[1].operationId)
        assertEquals(1, cleared)

        // Unknown 200 phase preserves the operation ID for idempotent check-again instead of treating as rejected.
        ctl.requestClear()
        advanceUntilIdle()
        assertTrue(ctl.canRetry)
        assertEquals(InlineTone.Caution, ctl.statusTone)
        assertEquals("The clear could not be confirmed yet. Check again to see the status.", ctl.statusMessage)

        ctl.retry()
        advanceUntilIdle()
        assertEquals(4, api.requests.size)
        assertEquals("op-2", api.requests[2].operationId)
        assertEquals("op-2", api.requests[3].operationId)
        assertEquals(2, cleared)
    }

    @Test fun confirmationRequiredPromptsAndConfirmResubmitsSameOperationWithToken() = runTest {
        val api = FakeManagement()
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(
                    operationId = "op-1",
                    epoch = 3,
                    code = DirectionClearRefusalCode.ConfirmationRequired,
                    message = "Confirm active turn",
                    confirmationToken = "tok-confirm",
                    state = DirectionClearTurn(
                        status = DirectionClearTurnStatus.Working,
                        turnId = "turn-abcdef1234567890",
                        expiresAt = "2026-12-30T10:05:00Z",
                    ),
                ),
            )
        }
        api.clearQueue += { acceptedReceipt("op-1", epoch = 4) }
        var cleared = 0
        var failed = 0
        val ctl = controller(this, onCleared = { cleared++ })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()
        ctl.requestClear(onFailed = { failed++ })
        advanceUntilIdle()

        val shown = ctl.confirmation
        assertNotNull(shown)
        assertEquals("ef1234567890", shown!!.shortTurnId)
        assertEquals("tok-confirm", shown.token)
        assertEquals(0, failed)

        ctl.confirm()
        advanceUntilIdle()

        assertNull(ctl.confirmation)
        assertEquals(2, api.requests.size)
        assertEquals(null, api.requests[0].confirmationToken)
        assertEquals("op-1", api.requests[1].operationId)
        assertEquals("tok-confirm", api.requests[1].confirmationToken)
        assertEquals(1, cleared)
        assertEquals(0, failed)
    }

    @Test fun cancellingConfirmationRestoresDraftAndClearsAttempt() = runTest {
        val api = FakeManagement()
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(
                    operationId = "op-1",
                    epoch = 3,
                    code = DirectionClearRefusalCode.ConfirmationRequired,
                    confirmationToken = "tok-confirm",
                    state = DirectionClearTurn(
                        status = DirectionClearTurnStatus.Working,
                        turnId = "turn-1",
                        expiresAt = "2026-12-30T10:05:00Z",
                    ),
                ),
            )
        }
        var failed = 0
        val ctl = controller(this)
        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()

        ctl.requestClear(onFailed = { failed++ })
        advanceUntilIdle()
        assertNotNull(ctl.confirmation)

        ctl.cancelConfirmation()
        assertNull(ctl.confirmation)
        assertEquals(1, failed)
    }

    @Test fun localExpiryBeforeConfirmShowsExpiredAndRefreshesWithoutResubmitting() = runTest {
        val api = FakeManagement()
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(
                    operationId = "op-1",
                    epoch = 3,
                    code = DirectionClearRefusalCode.ConfirmationRequired,
                    confirmationToken = "tok-confirm",
                    state = DirectionClearTurn(
                        status = DirectionClearTurnStatus.Working,
                        turnId = "turn-1",
                        expiresAt = "2026-12-30T10:00:30Z",
                    ),
                ),
            )
        }
        var currentNow = baseTime
        var refreshed = 0
        var failed = 0
        val ctl = controller(this, onRefresh = { refreshed++ }, now = { currentNow })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()
        ctl.requestClear(onFailed = { failed++ })
        advanceUntilIdle()
        assertNotNull(ctl.confirmation)

        currentNow = Instant.parse("2026-12-30T10:00:31Z")
        ctl.confirm()
        advanceUntilIdle()

        assertNull(ctl.confirmation)
        assertEquals(1, api.requests.size)
        assertEquals(1, refreshed)
        assertEquals(1, failed)
        assertEquals("That confirmation expired. Try clearing again.", ctl.statusMessage)
    }

    @Test fun refusalsFormatTurnChangedPendingUnknownAndDisableOnIneligible() = runTest {
        val api = FakeManagement()
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(
                    code = DirectionClearRefusalCode.TurnChanged,
                    state = DirectionClearTurn(turnId = "turn-xyz987654321"),
                ),
            )
        }
        api.clearQueue += {
            DirectionClearAnswer.Refused(DirectionClearRefusal(code = DirectionClearRefusalCode.InteractionPending))
        }
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(
                    code = DirectionClearRefusalCode.Unknown("segment_clear_future"),
                    message = "New hub policy blocked clear",
                ),
            )
        }
        api.clearQueue += {
            DirectionClearAnswer.Refused(
                DirectionClearRefusal(code = DirectionClearRefusalCode.Ineligible, message = "Ended direction"),
            )
        }
        var refreshed = 0
        val ctl = controller(this, onRefresh = { refreshed++ })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()

        ctl.requestClear()
        advanceUntilIdle()
        assertTrue(ctl.statusMessage!!.contains("The current turn changed."))
        assertTrue(ctl.statusMessage!!.contains("xyz987654321"))
        assertEquals(1, refreshed)

        ctl.requestClear()
        advanceUntilIdle()
        assertEquals("Answer the waiting question or permission request before clearing.", ctl.statusMessage)
        assertEquals(2, refreshed)

        ctl.requestClear()
        advanceUntilIdle()
        assertTrue(ctl.offered)
        assertEquals(InlineTone.Failed, ctl.statusTone)
        assertEquals("Couldn't clear the context: New hub policy blocked clear", ctl.statusMessage)

        ctl.requestClear()
        advanceUntilIdle()
        assertFalse(ctl.offered)
        assertEquals("Couldn't clear the context: Ended direction", ctl.statusMessage)
    }

    @Test fun networkDropPreservesOperationIdForIdempotentRetryWhile4xxDropsAttempt() = runTest {
        val api = FakeManagement()
        var seq = 0
        api.clearQueue += { throw IOException("connection reset") }
        api.clearQueue += { acceptedReceipt("op-1", epoch = 4) }
        api.clearQueue += { throw ClientError(403, "Read-only device") }
        var cleared = 0
        val ctl = controller(this, onCleared = { cleared++ }, opId = { "op-${++seq}" })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()

        ctl.requestClear()
        advanceUntilIdle()
        assertTrue(ctl.canRetry)
        assertEquals(InlineTone.Caution, ctl.statusTone)

        ctl.retry()
        advanceUntilIdle()
        assertEquals(2, api.requests.size)
        assertEquals("op-1", api.requests[0].operationId)
        assertEquals("op-1", api.requests[1].operationId)
        assertEquals(1, cleared)
        assertFalse(ctl.canRetry)

        ctl.requestClear()
        advanceUntilIdle()
        assertFalse(ctl.canRetry)
        assertEquals(InlineTone.Failed, ctl.statusTone)
        assertEquals("Couldn't clear the context: Read-only device", ctl.statusMessage)
    }

    @Test fun transientProbeFailureStillInterceptsSendAndProbesOnDemand() = runTest {
        val api = FakeManagement()
        api.probeQueue += { throw IOException("offline") }
        api.probeQueue += { ConversationSwitchState(enabled = true, epoch = 6, directionClear = true) }
        api.clearQueue += { acceptedReceipt("op-1", epoch = 7) }
        var cleared = 0
        val ctl = controller(this, onCleared = { cleared++ })

        ctl.bind(session, api, eligible = true)
        advanceUntilIdle()
        assertFalse(ctl.offered)
        assertTrue(ctl.interceptsSend)

        ctl.requestClear()
        advanceUntilIdle()
        assertEquals(1, api.requests.size)
        assertEquals(6L, api.requests.single().expectedEpoch)
        assertEquals(1, cleared)
    }
}
