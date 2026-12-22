package persona.core.contracts

import java.io.ByteArrayInputStream
import kotlinx.serialization.ExperimentalSerializationApi
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.decodeFromStream
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

@OptIn(ExperimentalSerializationApi::class)
class WireSerializerStreamingTest {
    @Test
    fun streamingKnownFieldsPreservesD5OptionalFieldRecoveryAndSkipsUnknownSubtrees() {
        val raw = """
            {
              "todos": [
                {
                  "id": "t1",
                  "title": "Valid title",
                  "created_at": "not-a-timestamp",
                  "agents": "malformed-not-an-array",
                  "brief": {"log": [{"nested": [1, 2, 3]}]},
                  "view": {"phase": "working"},
                  "notes": "Sibling kept"
                }
              ],
              "has_more": false
            }
        """.trimIndent()
        val decoded = JsonCodec.decodeFromStream(TodosPageResponse.serializer(), ByteArrayInputStream(raw.toByteArray()))
        val todo = decoded.todos.single()
        assertEquals("t1", todo.id)
        assertEquals("Valid title", todo.title)
        assertEquals("Sibling kept", todo.notes)
        assertNull("Invalid @WireTime becomes null without dropping siblings", todo.createdAt)
        assertTrue("Malformed optional list falls back to default without dropping siblings", todo.agents.isEmpty())
    }

    @Test
    fun missingRequiredFieldStillFailsUnderStreamingWireSerializer() {
        val raw = """{"todos":[{"title":"Missing id"}],"has_more":false}"""
        try {
            val _ = JsonCodec.decodeFromStream(TodosPageResponse.serializer(), ByteArrayInputStream(raw.toByteArray()))
            fail("Missing required id was accepted")
        } catch (_: SerializationException) {
            // Expected
        }
    }

    @Test
    fun interactionNormalizesOffsetAnswerQueuedAtAndClearsInvalidWireTime() {
        val offsetRaw = """
            {
              "id": "ix-1",
              "kind": "question",
              "answer_delivery": "queued",
              "answer_queued_at": "2026-12-21T14:00:00+08:00",
              "answer_wait_reason": "claude_hook_unavailable",
              "can_interrupt_answer": true
            }
        """.trimIndent()
        val offsetDecoded = JsonCodec.decodeFromString(Interaction.serializer(), offsetRaw)
        assertEquals("2026-12-21T06:00:00Z", offsetDecoded.answerQueuedAt)
        assertEquals("claude_hook_unavailable", offsetDecoded.answerWaitReason)
        assertEquals(true, offsetDecoded.canInterruptAnswer)

        for (bad in listOf("0001-01-01T00:00:00Z", "not-a-timestamp")) {
            val badRaw = """
                {
                  "id": "ix-2",
                  "kind": "question",
                  "answer_delivery": "queued",
                  "answer_queued_at": "$bad",
                  "answer_wait_reason": "working",
                  "can_interrupt_answer": true
                }
            """.trimIndent()
            val badDecoded = JsonCodec.decodeFromString(Interaction.serializer(), badRaw)
            assertNull("Invalid or zero @WireTime $bad becomes null", badDecoded.answerQueuedAt)
            assertEquals("working", badDecoded.answerWaitReason)
            assertEquals(true, badDecoded.canInterruptAnswer)
        }
    }
}
