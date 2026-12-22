package persona.module.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** The local barge-in rule (#33179), frame by frame, on the same numbers as the web client and the extension. */
class VoiceBargeInTest {
    private val loud = 0.1 // about -20 dBFS: a voice close to the phone
    private val quiet = 0.001 // under VoiceRms

    /** How many 20 ms frames at [rms] it takes to cut in; null when it never does within [most]. */
    private fun VoiceBargeIn.framesToCut(rms: Double, armed: Boolean = true, most: Int = 50): Int? {
        for (i in 1..most) if (push(rms, 20, armed)) return i
        return null
    }

    @Test fun threeHundredMillisecondsOfVoiceCutIn() {
        val barge = VoiceBargeIn()
        assertEquals("15 frames of 20 ms are the 300 ms", 15, barge.framesToCut(loud))
        assertEquals("The stretch starts again after a cut", 15, barge.framesToCut(loud))
    }

    @Test fun neverWhileDisarmed() {
        val barge = VoiceBargeIn()
        assertNull(barge.framesToCut(loud, armed = false))
        repeat(10) { barge.push(loud, 20, armed = true) }
        barge.push(loud, 20, armed = false)
        assertEquals("Disarming forgets the stretch under way", 15, barge.framesToCut(loud))
    }

    @Test fun quietIsNotAVoice() {
        assertNull(VoiceBargeIn().framesToCut(quiet))
    }

    @Test fun shortGapsBetweenWordsKeepTheStretchLongOnesEndIt() {
        val barge = VoiceBargeIn()
        repeat(10) { assertFalse(barge.push(loud, 20, true)) } // 200 ms
        repeat(6) { assertFalse(barge.push(quiet, 20, true)) } // a 120 ms gap counts as voice
        assertTrue("200 + 120 ms reach 300 with the next frame", barge.push(loud, 20, true))

        repeat(10) { barge.push(loud, 20, true) }
        repeat(7) { barge.push(quiet, 20, true) } // 140 ms: over GapMillis
        assertEquals("A long pause starts the stretch again", 15, barge.framesToCut(loud))
    }

    @Test fun aSteadyLoudRoomRaisesTheFloor() {
        val barge = VoiceBargeIn()
        val noise = 0.02 // over VoiceRms on its own
        repeat(VoiceBargeIn.FloorSeconds * 50 + 1) { barge.push(noise, 20, armed = false) }
        assertNull("Noise no louder than twice the floor is not a voice", barge.framesToCut(noise * 1.5))
        assertEquals("A voice over it still is", 15, barge.framesToCut(noise * 3))
    }

    @Test fun resetForgetsTheStretch() {
        val barge = VoiceBargeIn()
        repeat(14) { barge.push(loud, 20, true) }
        barge.reset()
        assertEquals(15, barge.framesToCut(loud))
    }

    @Test fun rmsOfLittleEndianPcm16() {
        assertEquals(0.0, pcmRms(ByteArray(0), 0), 0.0)
        assertEquals(0.0, pcmRms(byteArrayOf(0, 0, 0, 0), 4), 0.0)
        // -32768 and 16384: RMS of 1.0 and 0.5 of full scale
        val full = byteArrayOf(0x00, 0x80.toByte(), 0x00, 0x80.toByte())
        assertEquals(1.0, pcmRms(full, 4), 1e-9)
        assertEquals(0.5, pcmRms(byteArrayOf(0x00, 0x40, 0x00, 0x40), 4), 1e-9)
        assertEquals("Only the first length bytes count", 0.5, pcmRms(byteArrayOf(0x00, 0x40, 0x00, 0x80.toByte()), 2), 1e-9)
    }
}
