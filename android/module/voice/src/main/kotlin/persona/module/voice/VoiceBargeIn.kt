package persona.module.voice

import kotlin.math.sqrt

/**
 * Local barge-in (#33179): the user talking over the voice cuts it off on this phone at once, instead of waiting for the
 * extension's energy rule or the model to notice (1–3 s there and back). Only while the voice plays and the microphone
 * records with echo cancellation: without it the voice's own sound in the microphone would cut itself off.
 *
 * The same rule as the web client (web/src/modules/voice/barge-in.ts) and the extension's energy rule
 * (server/internal/modules/voice/gate.go "Barging in"): a frame has a voice in it when its RMS is over [VoiceRms] (about
 * -40 dBFS) and [FloorMargin] times over the quietest the microphone has been lately; [BargeMillis] of voice in a row
 * (gaps between words up to [GapMillis], by the audio's own length) is the user cutting in.
 *
 * Frames come from the microphone thread; [reset] can come from the socket's.
 */
internal class VoiceBargeIn {
    private var voicedMs = 0
    private var gapMs = 0
    /** The quietest frame of each of the last [FloorSeconds] seconds of audio, the oldest first. */
    private val lows = ArrayDeque<Double>()
    private var secondMs = 0

    /**
     * Takes a frame of [ms] milliseconds at [rms] (0…1 of full scale); [armed]: the voice plays and echo is cancelled.
     * True once the user has talked over it for [BargeMillis]: the stretch then starts again.
     */
    @Synchronized
    fun push(rms: Double, ms: Int, armed: Boolean): Boolean {
        val voiced = voiced(rms, ms)
        if (!armed) {
            voicedMs = 0
            gapMs = 0
            return false
        }
        if (voiced) {
            voicedMs += gapMs + ms
            gapMs = 0
        } else if (voicedMs > 0) {
            gapMs += ms
            if (gapMs > GapMillis) { voicedMs = 0; gapMs = 0 }
        }
        if (voicedMs < BargeMillis) return false
        voicedMs = 0
        gapMs = 0
        return true
    }

    /** Forgets the stretch under way (the voice was cut off, or stopped). */
    @Synchronized
    fun reset() {
        voicedMs = 0
        gapMs = 0
    }

    private fun voiced(rms: Double, ms: Int): Boolean {
        val level = if (rms.isFinite() && rms > 0) rms else 0.0
        if (lows.isEmpty() || secondMs >= 1000) {
            lows.addLast(level)
            if (lows.size > FloorSeconds) lows.removeFirst()
            secondMs = 0
        } else {
            lows[lows.size - 1] = minOf(lows.last(), level)
        }
        secondMs += ms
        // 0 until FloorSeconds of audio came: a call just begun has no floor yet, only the absolute level counts
        val floor = if (lows.size == FloorSeconds) lows.min() else 0.0
        return level > VoiceRms && level > FloorMargin * floor
    }

    companion object {
        /** A frame's RMS (0…1 of full scale) with the user's voice in it: 300 of 32768, as the extension's voiceRMS. */
        const val VoiceRms = 300.0 / 32768.0
        /** How many times the noise floor's level a voiced frame needs (about 6 dB). */
        const val FloorMargin = 2.0
        /** How far back the noise floor looks, in seconds of audio. */
        const val FloorSeconds = 6
        /** How long the user talks over the voice before it is cut off. */
        const val BargeMillis = 300
        /** The longest gap between words that keeps a stretch of voice going. */
        const val GapMillis = 120
    }
}

/** RMS (0…1 of full scale) of the first [length] bytes of [pcm], PCM16 little-endian mono. */
internal fun pcmRms(pcm: ByteArray, length: Int): Double {
    val count = length / 2
    if (count <= 0) return 0.0
    var sum = 0.0
    for (i in 0 until count) {
        val v = ((pcm[2 * i + 1].toInt() shl 8) or (pcm[2 * i].toInt() and 0xff)).toShort().toDouble()
        sum += v * v
    }
    return sqrt(sum / count) / 32768.0
}
