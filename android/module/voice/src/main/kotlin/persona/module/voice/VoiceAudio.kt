package persona.module.voice

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioDeviceInfo
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.AudioTrack
import android.media.MediaRecorder
import android.media.audiofx.AcousticEchoCanceler
import android.media.audiofx.AudioEffect
import android.media.audiofx.NoiseSuppressor
import android.os.Build
import android.os.SystemClock
import android.util.Log
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import persona.core.moduleapi.AudioFocus
import persona.core.moduleapi.AudioGrant
import persona.core.moduleapi.AudioUse

/**
 * The phone's side of a voice conversation: the microphone going up and the extension's voice coming down. Behind an
 * interface so the conversation can be tested without audio, and an emulator without a microphone can show the page
 * (debug builds, `debug.voiceAudio fake`).
 */
internal interface VoiceAudio {
    interface Listener {
        /** One 20 ms frame of PCM16 mono: [length] bytes of [pcm] (reused for the next frame) and its loudness 0…1. */
        fun onFrame(pcm: ByteArray, length: Int, level: Float)

        /** Whether the extension's voice is playing (what has arrived is still being played). */
        fun onSpeaking(speaking: Boolean)

        /** The microphone stopped delivering: another app took it, or the recorder died. */
        fun onMicrophoneLost()
    }

    /** Opens the microphone at [inputRate] and the player at [outputRate]; false when the microphone cannot be opened. */
    fun start(inputRate: Int, outputRate: Int, listener: Listener): Boolean

    /**
     * Whether the open microphone records with echo cancellation: true when the platform's echo canceller is on for
     * it, false when it has one that would not turn on, null before [start] or when the device offers none to ask
     * (a phone may still cancel echo in its audio hardware for a voice call, which an app cannot see).
     */
    val echoCancellation: Boolean? get() = null

    /** Plays [pcm] (PCM16 mono at the output rate) after what is already queued. */
    fun play(pcm: ByteArray)

    /** Plays [pcm] stamped with its avatar timeline position [stamp] (default delegates to [play]). */
    fun playTimed(pcm: ByteArray, stamp: VoiceMediaStamp) = play(pcm)

    /** Current heard position on the avatar's audio timeline, or null when no avatar audio is playing. */
    fun playhead(): VoiceMediaStamp? = null

    /** Seconds of what [play] was given not heard yet, queued or in the player (`playout`, #33179); null: not measured. */
    fun pending(): Double? = null

    /** Drops what has not been played yet. */
    fun clear()

    /** Releases everything and puts the phone's audio back as it was. Safe to call more than once, or before [start]. */
    fun stop()
}

/** Debug builds can stand in for the phone's audio (`debug.voiceAudio fake`); release never sets it. */
internal object VoiceAudioOverride {
    @Volatile var factory: (() -> VoiceAudio)? = null
}

/** Headsets, in the order a call would use them: wired, Bluetooth, USB, LE audio, hearing aids. */
private val Headsets = listOf(
    AudioDeviceInfo.TYPE_WIRED_HEADSET, AudioDeviceInfo.TYPE_WIRED_HEADPHONES, AudioDeviceInfo.TYPE_BLUETOOTH_SCO,
    AudioDeviceInfo.TYPE_USB_HEADSET, AudioDeviceInfo.TYPE_BLE_HEADSET, AudioDeviceInfo.TYPE_HEARING_AID,
)

/**
 * Which of the communication devices of [types] (AudioDeviceInfo types) a conversation goes to: a headset when one is
 * connected, else the loudspeaker; never the earpiece, a phone held away from the face would be inaudible. null: none.
 */
internal fun preferredRoute(types: List<Int>): Int? =
    types.indexOfFirst { it in Headsets }.takeIf { it >= 0 } ?: types.indexOf(AudioDeviceInfo.TYPE_BUILTIN_SPEAKER).takeIf { it >= 0 }

/**
 * The echo cancellation the app reports from the platform's canceller: none offered is not known (null), one offered
 * is on only when it says it is ([enabled]; null when it could not be created or read, which counts as off).
 */
internal fun echoCancellerState(available: Boolean, enabled: Boolean?): Boolean? = if (!available) null else enabled == true

/**
 * Before API 31 there is no communication device to pick: whether the loudspeaker is on, given the output devices of
 * [types]. Off when [preferredRoute] picks a headset, on otherwise, so the conversation never lands on the earpiece.
 */
internal fun legacySpeakerphone(types: List<Int>): Boolean =
    preferredRoute(types)?.let { types[it] !in Headsets } ?: true

/**
 * Tracks the heard `pts_us` position of timed PCM chunks written to an [AudioTrack].
 *
 * `AudioTrack.pause(); flush(); play()` does **not** reset `playbackHeadPosition` to 0 on Android,
 * so after a `clear()`, [writtenFrames] is re-anchored to the track's actual post-flush head position
 * while [clearEpoch] rejects any stale in-flight write that started before `clear()`.
 * Pure Kotlin for deterministic JVM unit testing.
 */
internal class VoicePlayheadClock(initialRateHz: Int = 24_000) {
    private data class PlayedSegment(val startFrame: Long, val frameCount: Long, val stamp: VoiceMediaStamp)

    private val lock = Any()
    private var outputRateHz = initialRateHz.coerceAtLeast(1)
    private var clearEpoch = 0L
    private var writtenFrames = 0L
    private val segments = ArrayDeque<PlayedSegment>()

    fun currentEpoch(): Long = synchronized(lock) { clearEpoch }

    /** Resets for a fresh [AudioTrack] starting at frame 0. */
    fun reset(rateHz: Int) = synchronized(lock) {
        outputRateHz = rateHz.coerceAtLeast(1)
        clearEpoch++
        writtenFrames = 0L
        segments.clear()
    }

    /**
     * Marks a clear immediately before flushing the queue/track so any concurrent write from an older
     * epoch is ignored. Call [reanchorAfterClear] once `pause(); flush(); play()` finishes.
     */
    fun beginClear(): Long = synchronized(lock) {
        clearEpoch++
        segments.clear()
        clearEpoch
    }

    /** Aligns [writtenFrames] to the track's actual [playbackHeadPosition] after `pause(); flush(); play()`. */
    fun reanchorAfterClear(epoch: Long, actualHeadPosition: Long) = synchronized(lock) {
        if (clearEpoch != epoch) return@synchronized
        segments.clear()
        writtenFrames = actualHeadPosition.coerceAtLeast(0L)
    }

    /**
     * Records [frames] PCM frames written for [chunkEpoch]. Returns false and ignores the write when
     * [chunkEpoch] belongs to a cleared epoch.
     */
    fun onWritten(chunkEpoch: Long, frames: Long, stamp: VoiceMediaStamp?): Boolean = synchronized(lock) {
        if (chunkEpoch != clearEpoch || frames <= 0L) return false
        if (stamp != null) {
            segments.addLast(PlayedSegment(writtenFrames, frames, stamp))
            while (segments.size > MaxClockSegments) segments.removeFirst()
        }
        writtenFrames += frames
        true
    }

    /** Seconds written to the track and not yet played at [actualHeadPosition] (`playout`, #33179). */
    fun unplayedSeconds(actualHeadPosition: Long): Double = synchronized(lock) {
        (writtenFrames - actualHeadPosition).coerceAtLeast(0L).toDouble() / outputRateHz
    }

    /** Returns the avatar timeline stamp currently being heard at [actualHeadPosition], or null if none. */
    fun playhead(actualHeadPosition: Long): VoiceMediaStamp? = synchronized(lock) {
        val head = actualHeadPosition.coerceAtLeast(0L)
        if (segments.isEmpty() || outputRateHz <= 0) return null
        while (segments.size > 1 && segments.first().let { it.startFrame + it.frameCount <= head }) {
            segments.removeFirst()
        }
        val current = segments.firstOrNull { head in it.startFrame until (it.startFrame + it.frameCount) }
            ?: return null
        val offsetFrames = (head - current.startFrame).coerceAtLeast(0L)
        val offsetUs = (offsetFrames * 1_000_000L) / outputRateHz
        return current.stamp.advancedByUs(offsetUs)
    }

    private companion object {
        const val MaxClockSegments = 128
    }
}

/**
 * The real thing: `VOICE_COMMUNICATION` recording with the system's echo canceller and noise suppressor (on the
 * loudspeaker the model must not hear itself), communication mode routed to a headset or the loudspeaker, the audio as
 * a conversation from the core's broker ([focus], which takes Android's audio focus for it), and a stream player for what
 * the extension says. Everything is put back in [stop]. A call taking the audio ends the conversation like a lost microphone.
 */
internal class AndroidVoiceAudio(context: Context, private val focus: AudioFocus) : VoiceAudio {
    private val manager = context.applicationContext.getSystemService(AudioManager::class.java)
    private val lock = Any()
    @Volatile private var closed = false
    private var savedMode: Int? = null
    private var savedSpeakerphone: Boolean? = null
    private var startedSco = false
    private var grant: AudioGrant? = null
    private var effects = emptyList<AudioEffect>()
    @Volatile override var echoCancellation: Boolean? = null
        private set
    private class AudioChunk(val pcm: ByteArray, val stamp: VoiceMediaStamp? = null, val epoch: Long = 0L)

    private var track: AudioTrack? = null
    private var recorder: AudioRecord? = null
    private var mic: Thread? = null
    private var player: Thread? = null
    private val queue = LinkedBlockingQueue<AudioChunk>()
    private val playheadClock = VoicePlayheadClock()
    @Volatile private var lastAudioAt = 0L

    private val attributes = AudioAttributes.Builder()
        .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION).setContentType(AudioAttributes.CONTENT_TYPE_SPEECH).build()

    override fun start(inputRate: Int, outputRate: Int, listener: VoiceAudio.Listener): Boolean = synchronized(lock) {
        if (closed || recorder != null) return false
        // The core's broker first: while something that outranks a conversation (a call) holds the audio, it does not start.
        grant = focus.request(VoiceModule.id, AudioUse.Conversation, onLost = { if (!closed) listener.onMicrophoneLost() })
            ?: return false
        try {
            route()
            val output = startPlayer(outputRate, listener)
            val input = openMicrophone(inputRate) ?: return false
            startMicrophone(input, inputRate, listener)
            track = output
            true
        } catch (error: Exception) {
            // Unsupported rates, a busy device, a policy that refuses capture: the page says the microphone would not open.
            Log.w(Tag, "voice audio did not start", error)
            false
        }
    }

    private fun route() {
        val previous = manager.mode
        manager.mode = AudioManager.MODE_IN_COMMUNICATION
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val devices = manager.availableCommunicationDevices
                preferredRoute(devices.map { it.type })?.let { manager.setCommunicationDevice(devices[it]) }
            } else {
                routeLegacy()
            }
        } catch (error: Exception) {
            // Put the mode back here: stop() only restores what route() finished setting up.
            restoreLegacyRoute()
            manager.mode = previous
            throw error
        }
        savedMode = previous
    }

    /** API 30: the loudspeaker for a call without a headset, Bluetooth SCO for a Bluetooth headset. */
    @Suppress("DEPRECATION")
    private fun routeLegacy() {
        val types = manager.getDevices(AudioManager.GET_DEVICES_OUTPUTS).map { it.type }
        savedSpeakerphone = manager.isSpeakerphoneOn
        manager.isSpeakerphoneOn = legacySpeakerphone(types)
        // Without SCO a Bluetooth headset is not used for a call, and the voice would come out of the earpiece.
        if (preferredRoute(types)?.let { types[it] } == AudioDeviceInfo.TYPE_BLUETOOTH_SCO) {
            startedSco = true
            manager.startBluetoothSco()
            manager.isBluetoothScoOn = true
        }
    }

    @Suppress("DEPRECATION")
    private fun restoreLegacyRoute() {
        if (startedSco) {
            startedSco = false
            manager.isBluetoothScoOn = false
            manager.stopBluetoothSco()
        }
        savedSpeakerphone?.let { manager.isSpeakerphoneOn = it }
        savedSpeakerphone = null
    }

    private fun startPlayer(rate: Int, listener: VoiceAudio.Listener): AudioTrack {
        playheadClock.reset(rate)
        val minimum = AudioTrack.getMinBufferSize(rate, AudioFormat.CHANNEL_OUT_MONO, AudioFormat.ENCODING_PCM_16BIT)
        val output = AudioTrack.Builder().setAudioAttributes(attributes)
            .setAudioFormat(AudioFormat.Builder().setSampleRate(rate).setEncoding(AudioFormat.ENCODING_PCM_16BIT).setChannelMask(AudioFormat.CHANNEL_OUT_MONO).build())
            .setBufferSizeInBytes(maxOf(minimum, rate / 5 * 2)) // about 200 ms
            .setTransferMode(AudioTrack.MODE_STREAM).build()
        output.play()
        player = Thread({
            var speaking = false
            try {
                while (!closed) {
                    val chunk = try { queue.poll(100, TimeUnit.MILLISECONDS) } catch (_: InterruptedException) { break }
                    val validChunk = chunk?.takeIf { it.epoch == playheadClock.currentEpoch() }
                    // Speaking while chunks keep coming, and a moment after the last: writes block at the speed of playback.
                    val playing = validChunk != null || SystemClock.elapsedRealtime() - lastAudioAt < SpeakingTailMillis
                    if (playing != speaking) { speaking = playing; listener.onSpeaking(playing) }
                    if (validChunk != null) {
                        val writtenBytes = output.write(validChunk.pcm, 0, validChunk.pcm.size)
                        if (writtenBytes > 0) {
                            playheadClock.onWritten(validChunk.epoch, (writtenBytes / 2).toLong(), validChunk.stamp)
                        }
                    }
                }
            } finally {
                val _ = runCatching { output.pause(); output.flush(); output.stop() }
                output.release()
                if (speaking) listener.onSpeaking(false)
            }
        }, "voice-play").apply { start() }
        return output
    }

    private fun openMicrophone(rate: Int): AudioRecord? {
        val frame = rate / 50
        val minimum = AudioRecord.getMinBufferSize(rate, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT)
        @Suppress("MissingPermission") // the page asks for RECORD_AUDIO before a conversation starts
        val input = AudioRecord(MediaRecorder.AudioSource.VOICE_COMMUNICATION, rate, AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT, maxOf(minimum, frame * 2 * 4))
        if (input.state != AudioRecord.STATE_INITIALIZED) { input.release(); return null }
        val canceller = if (AcousticEchoCanceler.isAvailable()) AcousticEchoCanceler.create(input.audioSessionId) else null
        effects = listOfNotNull(
            canceller,
            if (NoiseSuppressor.isAvailable()) NoiseSuppressor.create(input.audioSessionId) else null,
        ).onEach { effect -> val _ = runCatching { effect.enabled = true } }
        // Said to the extension (#33179): what the canceller reports once asked to turn on, not that it was asked.
        echoCancellation = echoCancellerState(AcousticEchoCanceler.isAvailable(), canceller?.let { runCatching { it.enabled }.getOrNull() })
        input.startRecording()
        if (input.recordingState != AudioRecord.RECORDSTATE_RECORDING) { input.release(); return null }
        recorder = input
        return input
    }

    private fun startMicrophone(input: AudioRecord, rate: Int, listener: VoiceAudio.Listener) {
        mic = Thread({
            val frame = rate / 50 // 20 ms
            val samples = ShortArray(frame)
            val bytes = ByteArray(frame * 2)
            var failures = 0
            try {
                while (!closed) {
                    val n = input.read(samples, 0, frame)
                    if (n < 0) {
                        // A dead recorder never comes back; other errors get a moment before giving up.
                        if (n == AudioRecord.ERROR_DEAD_OBJECT || ++failures > 50) { if (!closed) listener.onMicrophoneLost(); break }
                        Thread.sleep(20)
                        continue
                    }
                    failures = 0
                    if (n == 0) continue
                    for (i in 0 until n) {
                        val v = samples[i].toInt()
                        bytes[2 * i] = (v and 0xff).toByte()
                        bytes[2 * i + 1] = (v shr 8 and 0xff).toByte()
                    }
                    listener.onFrame(bytes, n * 2, pcmLevel(samples, n))
                }
            } catch (_: InterruptedException) {
            } catch (error: Exception) {
                if (!closed) { Log.w(Tag, "microphone stopped", error); listener.onMicrophoneLost() }
            } finally {
                val _ = runCatching { input.stop() }
                input.release()
            }
        }, "voice-mic").apply { start() }
    }

    override fun play(pcm: ByteArray) {
        if (closed) return
        val epoch = playheadClock.currentEpoch()
        lastAudioAt = SystemClock.elapsedRealtime()
        queue.offer(AudioChunk(pcm, stamp = null, epoch = epoch))
    }

    override fun playTimed(pcm: ByteArray, stamp: VoiceMediaStamp) {
        if (closed) return
        val epoch = playheadClock.currentEpoch()
        lastAudioAt = SystemClock.elapsedRealtime()
        queue.offer(AudioChunk(pcm, stamp = stamp, epoch = epoch))
    }

    override fun playhead(): VoiceMediaStamp? {
        val head = currentPlaybackHead() ?: return null
        return playheadClock.playhead(head)
    }

    override fun pending(): Double? {
        val head = currentPlaybackHead() ?: return null
        val rate = track?.sampleRate?.takeIf { it > 0 } ?: return null
        val queued = queue.sumOf { it.pcm.size / 2L }
        return queued.toDouble() / rate + playheadClock.unplayedSeconds(head)
    }

    override fun clear() {
        val epoch = playheadClock.beginClear()
        queue.clear()
        lastAudioAt = 0
        // Pausing cuts a write in progress short; what it had not written is dropped with the queue.
        // Re-anchor writtenFrames to AudioTrack's actual post-flush playbackHeadPosition (flush does not zero it).
        track?.let {
            val _ = runCatching { it.pause(); it.flush(); it.play() }
        }
        playheadClock.reanchorAfterClear(epoch, currentPlaybackHead() ?: 0L)
    }

    override fun stop() {
        val (threads, held) = synchronized(lock) {
            if (closed) return
            closed = true
            listOfNotNull(mic, player) to effects
        }
        playheadClock.beginClear()
        queue.clear()
        threads.forEach { it.interrupt() }
        held.forEach { val _ = runCatching { it.release() } }
        // The player and the microphone release their own device when their threads end; one never started is ours.
        if (player == null) track?.release()
        if (mic == null) recorder?.release()
        grant?.release()
        savedMode?.let { mode ->
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) manager.clearCommunicationDevice() else restoreLegacyRoute()
            manager.mode = mode
        }
    }

    private fun currentPlaybackHead(): Long? {
        val active = track ?: return null
        return try {
            active.playbackHeadPosition.toLong() and 0xFFFF_FFFFL
        } catch (_: Exception) {
            null
        }
    }

    private companion object {
        const val Tag = "PersonaVoice"
        const val SpeakingTailMillis = 300L
    }
}
