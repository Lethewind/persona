package persona.core.contracts

import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * An3: `message_preview.reply_preview` decodes both wire shapes. The hub (`proto.ApprovalMessagePreview.ReplyPreview`)
 * sends a plain JSON string, while older payloads and fixtures use the `{sender, text}` object. Neither shape may be
 * dropped silently, and blank, missing or malformed values must never discard the rest of the preview.
 */
class MessagePreviewReplyWireTest {
    private fun interactionJson(replyPreview: String?): String {
        val reply = replyPreview?.let { ",\n      \"reply_preview\": $it" } ?: ""
        return """
            {
              "id": "ix-reply",
              "machine_id": "m1",
              "session_id": "s1",
              "kind": "permission",
              "tool_name": "message_send",
              "outward_write": true,
              "message_preview": {
                "channel": "message_send",
                "target_name": "Ops room",
                "body": "Deploy is done.",
                "editable": true$reply
              }
            }
        """.trimIndent()
    }

    @Test
    fun stringReplyPreviewDecodesIntoTextAndKeepsSiblingPreviewFields() {
        val ix = JsonCodec.decodeFromString<Interaction>(
            interactionJson("\"Quoted original message\""),
        )
        val preview = ix.messagePreview!!
        assertEquals(MessagePreviewReply(sender = null, text = "Quoted original message"), preview.replyPreview)
        assertEquals("Ops room", preview.targetName)
        assertEquals("Deploy is done.", preview.body)
        assertEquals("message_send", preview.channel)
        assertEquals(true, preview.editable)
    }

    @Test
    fun objectReplyPreviewKeepsSenderAndText() {
        val ix = JsonCodec.decodeFromString<Interaction>(
            interactionJson("""{"sender":"Ops","text":"Quoted original"}"""),
        )
        val reply = ix.messagePreview!!.replyPreview
        assertEquals("Ops", reply?.sender)
        assertEquals("Quoted original", reply?.text)
        assertEquals(MessagePreviewReply(sender = "Ops", text = "Quoted original"), reply)
    }

    @Test
    fun stringReplyPreviewIsLosslessForWhitespaceNewlinesAndUnicode() {
        val raw = "  first line\nsecond line — 引用  "
        val ix = JsonCodec.decodeFromString<Interaction>(
            interactionJson(kotlinx.serialization.json.JsonPrimitive(raw).toString()),
        )
        assertEquals(MessagePreviewReply(text = raw), ix.messagePreview!!.replyPreview)
    }

    @Test
    fun blankAndEmptyStringReplyPreviewDecodeToEmptyReply() {
        for (raw in listOf("\"\"", "\"   \"", "\"\\t\\n\"")) {
            val ix = JsonCodec.decodeFromString<Interaction>(interactionJson(raw))
            val preview = ix.messagePreview!!
            assertEquals("blank reply $raw must be an empty reply", MessagePreviewReply(), preview.replyPreview)
            assertNull(preview.replyPreview?.text)
            assertEquals("Deploy is done.", preview.body)
        }
    }

    @Test
    fun missingAndNullReplyPreviewStayNull() {
        val missing = JsonCodec.decodeFromString<Interaction>(interactionJson(null))
        assertNull(missing.messagePreview!!.replyPreview)
        val explicitNull = JsonCodec.decodeFromString<Interaction>(interactionJson("null"))
        assertNull(explicitNull.messagePreview!!.replyPreview)
    }

    @Test
    fun objectReplyPreviewToleratesUnknownKeysBlankValuesAndWrongTypes() {
        val unknown = JsonCodec.decodeFromString<Interaction>(
            interactionJson("""{"sender":"Ops","text":"Hi","future_field":{"x":1},"mentions":["a"]}"""),
        )
        assertEquals(MessagePreviewReply(sender = "Ops", text = "Hi"), unknown.messagePreview!!.replyPreview)

        val blanks = JsonCodec.decodeFromString<Interaction>(
            interactionJson("""{"sender":"   ","text":"\t\n"}"""),
        )
        assertEquals(MessagePreviewReply(), blanks.messagePreview!!.replyPreview)

        val wrongTypes = JsonCodec.decodeFromString<Interaction>(
            interactionJson("""{"sender":42,"text":{"nested":true},"extra":[1,2]}"""),
        )
        assertEquals(MessagePreviewReply(), wrongTypes.messagePreview!!.replyPreview)
        assertEquals("Deploy is done.", wrongTypes.messagePreview!!.body)
    }

    @Test
    fun malformedReplyPreviewShapesNeverDiscardTheInteractionOrPreview() {
        for (raw in listOf("42", "true", "[\"quoted\"]", "{\"text\":null}")) {
            val ix = JsonCodec.decodeFromString<Interaction>(interactionJson(raw))
            assertEquals("ix-reply", ix.id)
            val preview = ix.messagePreview
            assertNotNull("message_preview must survive reply_preview=$raw", preview)
            assertEquals("Deploy is done.", preview!!.body)
            assertEquals("Ops room", preview.targetName)
            assertEquals(MessagePreviewReply(), preview.replyPreview)
        }
    }

    @Test
    fun replyPreviewEncodesAsObjectShapeAndRoundTrips() {
        val ix = JsonCodec.decodeFromString<Interaction>(interactionJson("\"Quoted original\""))
        val wire = JsonCodec.encodeToString(ix)
        assertTrue(wire, wire.contains(""""reply_preview":{"""))
        assertTrue(wire, wire.contains(""""text":"Quoted original""""))
        assertFalse(wire, wire.contains("degraded"))
        assertEquals(ix, JsonCodec.decodeFromString<Interaction>(wire))

        val objectIx = JsonCodec.decodeFromString<Interaction>(
            interactionJson("""{"sender":"Ops","text":"Quoted original"}"""),
        )
        assertEquals(objectIx, JsonCodec.decodeFromString<Interaction>(JsonCodec.encodeToString(objectIx)))
    }

    @Test
    fun messagePreviewDecodesReplyPreviewStandalone() {
        val preview = JsonCodec.decodeFromString<MessagePreview>(
            """{"body":"Hello","reply_preview":"Quoted standalone"}""",
        )
        assertEquals(MessagePreviewReply(text = "Quoted standalone"), preview.replyPreview)
    }
}
