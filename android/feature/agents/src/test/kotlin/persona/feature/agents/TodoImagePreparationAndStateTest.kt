package persona.feature.agents

import java.nio.ByteBuffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.TODO_IMAGE_MAX_BYTES
import persona.core.contracts.TODO_IMAGE_MAX_SOURCE_BYTES

class TodoImagePreparationAndStateTest {
    private fun fakePng(width: Int, height: Int, totalSize: Int = 64): ByteArray {
        val out = ByteArray(maxOf(24, totalSize))
        val sig = byteArrayOf(0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A)
        sig.copyInto(out, 0)
        out[12] = 'I'.code.toByte()
        out[13] = 'H'.code.toByte()
        out[14] = 'D'.code.toByte()
        out[15] = 'R'.code.toByte()
        ByteBuffer.wrap(out, 16, 4).putInt(width)
        ByteBuffer.wrap(out, 20, 4).putInt(height)
        return out
    }

    private fun fakeJpeg(width: Int, height: Int): ByteArray {
        return byteArrayOf(
            0xFF.toByte(), 0xD8.toByte(),
            0xFF.toByte(), 0xC0.toByte(),
            0x00, 0x11, 0x08,
            ((height ushr 8) and 0xFF).toByte(), (height and 0xFF).toByte(),
            ((width ushr 8) and 0xFF).toByte(), (width and 0xFF).toByte(),
        )
    }

    @Test
    fun parsesPngAndJpegHeadersAndRejectsGarbage() {
        val png = parseTodoImageHeader(fakePng(1200, 800))!!
        assertEquals(MIME_PNG, png.mime)
        assertEquals(1200, png.width)
        assertEquals(800, png.height)

        val jpeg = parseTodoImageHeader(fakeJpeg(640, 480))!!
        assertEquals(MIME_JPEG, jpeg.mime)
        assertEquals(640, jpeg.width)
        assertEquals(480, jpeg.height)

        assertNull(parseTodoImageHeader("not an image".toByteArray()))
    }

    @Test
    fun passesSmallImageThroughWithoutDecodingAndRejectsBombsBeforeDecode() {
        var encodeCalls = 0
        val encoder = TodoImageEncoder { _, _, _, _ ->
            encodeCalls++
            null
        }

        val small = fakePng(800, 600, totalSize = 512)
        val ok = prepareTodoImageBytes(small, "screen.png", encoder = encoder) as TodoImagePrepResult.Ready
        assertArrayEquals(small, ok.bytes)
        assertEquals(MIME_PNG, ok.mime)
        assertEquals("screen.png", ok.fileName)
        assertEquals(0, encodeCalls)

        // > 50 MP decompression bomb rejected before decode
        val bomb = fakePng(10_000, 6_000, totalSize = 1024)
        val bombResult = prepareTodoImageBytes(bomb, "bomb.png", encoder = encoder) as TodoImagePrepResult.Failed
        assertEquals(TodoImagePrepFailure.SourceTooBig, bombResult.reason)
        assertEquals(0, encodeCalls)

        // > 64 MiB source rejected before decode
        val huge = prepareTodoImageBytes(small, "huge.png", declaredSize = TODO_IMAGE_MAX_SOURCE_BYTES + 1, encoder = encoder)
        assertEquals(TodoImagePrepFailure.SourceTooBig, (huge as TodoImagePrepResult.Failed).reason)
        assertEquals(0, encodeCalls)

        // Too long screenshot (> 4096 * 3 = 12288) rejected as TooLong
        val tall = fakePng(500, 15_000, totalSize = 1024)
        val tallResult = prepareTodoImageBytes(tall, "tall.png", encoder = encoder) as TodoImagePrepResult.Failed
        assertEquals(TodoImagePrepFailure.TooLong, tallResult.reason)
        assertEquals(0, encodeCalls)
    }

    @Test
    fun scalesOversizedPngFallingBackToJpegAndRenamesExtension() {
        val attempts = mutableListOf<Triple<Int, Boolean, Int>>()
        val encoder = TodoImageEncoder { _, maxSide, asPng, quality ->
            attempts += Triple(maxSide, asPng, quality)
            if (!asPng && quality == 80) {
                EncodedTodoImage(ByteArray(200_000), MIME_JPEG, maxSide, 1800)
            } else {
                // PNG still too large (> 1 MiB)
                EncodedTodoImage(ByteArray(TODO_IMAGE_MAX_BYTES + 10), MIME_PNG, maxSide, 1800)
            }
        }
        val bigPng = fakePng(5000, 2200, totalSize = 2048)
        val ready = prepareTodoImageBytes(bigPng, "capture.png", encoder = encoder) as TodoImagePrepResult.Ready
        assertEquals(MIME_JPEG, ready.mime)
        assertEquals("capture.jpg", ready.fileName)
        assertEquals(4096, ready.width)
        assertEquals(listOf(Triple(4096, true, 100), Triple(4096, false, 80)), attempts)
    }

    @Test
    fun newTodoImagesStateKeepsStableOpIdAndConfirmsRemoval() {
        var seq = 0
        val state = NewTodoImagesState(idFactory = { "id-${++seq}" })
        val op1 = state.resolveOperationId("Title", "Notes")
        assertEquals(op1, state.resolveOperationId("  Title ", "Notes "))

        val added = state.addStaged(TodoImagePrepResult.Ready(byteArrayOf(1, 2), MIME_PNG, 10, 10, "a.png"))!!
        val op2 = state.resolveOperationId("Title", "Notes")
        assertTrue(op2 != op1)

        state.requestRemove(added.id)
        assertEquals(added.id, state.pendingRemoveId)
        val removed = state.confirmRemove(added.id)
        assertEquals("a.png", removed?.name)
        assertTrue(state.staged.isEmpty())
        assertNull(state.pendingRemoveId)
    }
}
