package persona.core.contracts

import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.DirectionClearPhase
import persona.core.contracts.api.DirectionClearReceipt
import persona.core.contracts.api.DirectionClearRefusal
import persona.core.contracts.api.DirectionClearRefusalCode
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.DirectionClearTurnReason
import persona.core.contracts.api.DirectionClearTurnStatus

/**
 * Contract wire tests for direction-clear closed sets and `clear_floor_seq` fields (#48782):
 * - Every known server wire value in [DirectionClearPhase], [DirectionClearTurnStatus],
 *   [DirectionClearTurnReason], and [DirectionClearRefusalCode] decodes to its closed object and round-trips.
 * - Future server values decode to explicit `Unknown(raw)` variants preserving exact wire strings.
 * - [ItemsResponse] and [ItemsEvent] decode optional `clear_floor_seq`.
 */
class DirectionClearWireTest {
    private val json = Json { ignoreUnknownKeys = true }

    @Test
    fun phaseRoundTripsAllKnownValuesAndPreservesUnknown() {
        val expectedWire = mapOf(
            "preparing" to DirectionClearPhase.Preparing,
            "prepared" to DirectionClearPhase.Prepared,
            "active" to DirectionClearPhase.Active,
            "accepted" to DirectionClearPhase.Accepted,
            "rejected" to DirectionClearPhase.Rejected,
            "in_doubt" to DirectionClearPhase.InDoubt,
        )
        assertEquals(expectedWire.values.toSet(), DirectionClearPhase.ALL.toSet())
        for ((wire, expected) in expectedWire) {
            val decoded = json.decodeFromString(DirectionClearPhase.serializer(), "\"$wire\"")
            assertEquals(expected, decoded)
            assertEquals(wire, decoded.raw)
            assertEquals("\"$wire\"", json.encodeToString(DirectionClearPhase.serializer(), decoded))
        }
        val unknown = json.decodeFromString(DirectionClearPhase.serializer(), "\"draining_v2\"")
        assertEquals(DirectionClearPhase.Unknown("draining_v2"), unknown)
        assertEquals("draining_v2", unknown.raw)
        assertEquals("\"draining_v2\"", json.encodeToString(DirectionClearPhase.serializer(), unknown))
    }

    @Test
    fun turnStatusRoundTripsAllKnownValuesAndPreservesUnknown() {
        val expectedWire = mapOf(
            "idle" to DirectionClearTurnStatus.Idle,
            "working" to DirectionClearTurnStatus.Working,
            "blocked" to DirectionClearTurnStatus.Blocked,
            "done" to DirectionClearTurnStatus.Done,
            "interrupted" to DirectionClearTurnStatus.Interrupted,
            "offline" to DirectionClearTurnStatus.Offline,
        )
        assertEquals(expectedWire.values.toSet(), DirectionClearTurnStatus.ALL.toSet())
        for ((wire, expected) in expectedWire) {
            val decoded = json.decodeFromString(DirectionClearTurnStatus.serializer(), "\"$wire\"")
            assertEquals(expected, decoded)
            assertEquals("\"$wire\"", json.encodeToString(DirectionClearTurnStatus.serializer(), decoded))
        }
        val unknown = json.decodeFromString(DirectionClearTurnStatus.serializer(), "\"suspended\"")
        assertEquals(DirectionClearTurnStatus.Unknown("suspended"), unknown)
        assertEquals("\"suspended\"", json.encodeToString(DirectionClearTurnStatus.serializer(), unknown))
    }

    @Test
    fun turnReasonRoundTripsAllKnownValuesAndPreservesUnknown() {
        val expectedWire = mapOf(
            "segment_turn_changed" to DirectionClearTurnReason.TurnChanged,
            "segment_turn_unverified" to DirectionClearTurnReason.TurnUnverified,
            "segment_confirmation_expired" to DirectionClearTurnReason.ConfirmationExpired,
            "segment_interaction_pending" to DirectionClearTurnReason.InteractionPending,
            "segment_background_work" to DirectionClearTurnReason.BackgroundWork,
            "busy" to DirectionClearTurnReason.Busy,
            "segment_interrupt_unconfirmed" to DirectionClearTurnReason.InterruptUnconfirmed,
        )
        assertEquals(expectedWire.values.toSet(), DirectionClearTurnReason.ALL.toSet())
        for ((wire, expected) in expectedWire) {
            val decoded = json.decodeFromString(DirectionClearTurnReason.serializer(), "\"$wire\"")
            assertEquals(expected, decoded)
            assertEquals("\"$wire\"", json.encodeToString(DirectionClearTurnReason.serializer(), decoded))
        }
        val unknown = json.decodeFromString(DirectionClearTurnReason.serializer(), "\"segment_future_reason\"")
        assertEquals(DirectionClearTurnReason.Unknown("segment_future_reason"), unknown)
        assertEquals("\"segment_future_reason\"", json.encodeToString(DirectionClearTurnReason.serializer(), unknown))
    }

    @Test
    fun refusalCodeRoundTripsAllKnownValuesAndPreservesUnknown() {
        val expectedWire = mapOf(
            "segment_confirmation_required" to DirectionClearRefusalCode.ConfirmationRequired,
            "segment_confirmation_expired" to DirectionClearRefusalCode.ConfirmationExpired,
            "segment_turn_changed" to DirectionClearRefusalCode.TurnChanged,
            "segment_turn_unverified" to DirectionClearRefusalCode.TurnUnverified,
            "segment_interaction_pending" to DirectionClearRefusalCode.InteractionPending,
            "segment_background_work" to DirectionClearRefusalCode.BackgroundWork,
            "busy" to DirectionClearRefusalCode.Busy,
            "segment_interrupt_unconfirmed" to DirectionClearRefusalCode.InterruptUnconfirmed,
            "segment_clear_epoch_changed" to DirectionClearRefusalCode.EpochChanged,
            "segment_clear_unsupported" to DirectionClearRefusalCode.Unsupported,
            "segment_clear_ineligible" to DirectionClearRefusalCode.Ineligible,
            "segment_clear_unavailable" to DirectionClearRefusalCode.Unavailable,
            "segment_clear_not_logged_in" to DirectionClearRefusalCode.NotLoggedIn,
        )
        assertEquals(expectedWire.values.toSet(), DirectionClearRefusalCode.ALL.toSet())
        for ((wire, expected) in expectedWire) {
            val decoded = json.decodeFromString(DirectionClearRefusalCode.serializer(), "\"$wire\"")
            assertEquals(expected, decoded)
            assertEquals("\"$wire\"", json.encodeToString(DirectionClearRefusalCode.serializer(), decoded))
        }
        val unknown = json.decodeFromString(DirectionClearRefusalCode.serializer(), "\"segment_clear_future_code\"")
        assertEquals(DirectionClearRefusalCode.Unknown("segment_clear_future_code"), unknown)
        assertEquals("\"segment_clear_future_code\"", json.encodeToString(DirectionClearRefusalCode.serializer(), unknown))
    }

    @Test
    fun decodesReceiptRefusalAndItemsClearFloorSeq() {
        val receipt = json.decodeFromString(
            DirectionClearReceipt.serializer(),
            """{"operation_id":"op-1","epoch":4,"phase":"accepted","history":"hist-2","clear_floor_at":"2026-12-30T10:00:00Z","clear_floor_seq":41}""",
        )
        assertEquals(DirectionClearPhase.Accepted, receipt.phase)
        assertEquals(41, receipt.clearFloorSeq)

        val refusal = json.decodeFromString(
            DirectionClearRefusal.serializer(),
            """{"code":"segment_confirmation_required","confirmation_token":"tok-1","state":{"turn_id":"turn-1","status":"working","reason":"segment_background_work"}}""",
        )
        assertEquals(DirectionClearRefusalCode.ConfirmationRequired, refusal.code)
        assertEquals(
            DirectionClearTurn(
                turnId = "turn-1",
                status = DirectionClearTurnStatus.Working,
                reason = DirectionClearTurnReason.BackgroundWork,
            ),
            refusal.state,
        )

        val itemsResponse = json.decodeFromString(
            ItemsResponse.serializer(),
            """{"items":[],"has_more":false,"history":"hist-2","to_seq":41,"clear_floor_seq":41}""",
        )
        assertEquals(41, itemsResponse.clearFloorSeq)

        val itemsEvent = ServerEvent.decode(
            """{"type":"items","machine_id":"mac","session_id":"dir-1","items":[],"history":"hist-2","from_seq":41,"to_seq":41,"clear_floor_seq":41}""",
        )
        assertTrue(itemsEvent is ItemsEvent)
        assertEquals(41, (itemsEvent as ItemsEvent).clearFloorSeq)

        val unClearedResponse = json.decodeFromString(
            ItemsResponse.serializer(),
            """{"items":[],"has_more":false,"history":"hist-1","to_seq":0}""",
        )
        assertNull(unClearedResponse.clearFloorSeq)
    }
}
