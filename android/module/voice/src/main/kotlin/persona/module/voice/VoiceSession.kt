package persona.module.voice

import android.os.SystemClock
import android.view.Surface
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.withContext

/**
 * One voice conversation with the hub's voice extension (docs/extensions/extensions.md "Voice", docs/assistant/voice.md
 * §3 & §5.13). Full duplex: once the extension is ready the microphone goes up all the time, silence and muted frames too
 * (the model decides when a turn ends), the extension's voice comes down and plays at once (raw PCM on protocol 1 or
 * non-avatar calls, typed `0x01` PCM / `0x02` Opus when `avatar` is negotiated), and a `clear` drops what has not been
 * played (plus any cut reply generation on avatar calls). [start] once, [stop] when the page goes away; everything after
 * [stop] is ignored.
 *
 * #33179: the user talking over the voice cuts it off here at once ([VoiceBargeIn], while it plays and the microphone
 * cancels echo), the microphone's echo cancellation is said to the extension (`audio_capabilities`, and `start` from the
 * first reconnect on), and a call that was live and drops reconnects by itself: at most [RetryDelaysMs].size times,
 * that long apart, each with the call's captions as `history` (docs/assistant/voice.md 1.2 M). A normal close, a fatal
 * error, a refused pairing (401/403) or [stop] never reconnect; once the tries run out the call ends as it did before.
 *
 * The socket and the audio call in on their own threads; the state is safe to read from any.
 */
internal class VoiceSession(
    private val extensions: VoiceExtensions,
    private val extensionId: String,
    private val voice: String?,
    private val model: String?,
    private val audio: VoiceAudio,
    private val text: VoiceText,
    private val manager: String? = null,
    private val protocol: Int = 1,
    private val target: VoiceTarget? = null,
    private val avatarOffer: VoiceAvatarOffer? = null,
    initialAvatarMode: VoiceAvatarMode = VoiceAvatarMode.Full,
    initialPageVisible: Boolean = true,
    initialDeviceVideoAllowed: Boolean = true,
    posterCacheKey: String = "",
    externalScope: CoroutineScope? = null,
    private val opusDecoderFactory: (outputRate: Int) -> OpusAudioDecoder = { AndroidOpusDecoder(it) },
    videoDecoderFactory: (VoiceAvatarDecoderCallbacks, VoiceAvatarVideoSize?) -> VoiceAvatarVideoDecoder =
        { cb, size -> AndroidH264AvatarDecoder(cb, size) },
    decodePoster: suspend (ByteArray, String, String?) -> VoiceAvatarPosterImage? = { bytes, version, etag ->
        withContext(Dispatchers.Default) { decodeAvatarPosterBytes(bytes, version, etag) }
    },
    private val nowMs: () -> Long = { SystemClock.elapsedRealtime() },
) {
    private val ownedScope: CoroutineScope? = if (externalScope == null) CoroutineScope(SupervisorJob() + Dispatchers.Default) else null
    private val scope: CoroutineScope = externalScope ?: ownedScope!!

    private val mutable = MutableStateFlow(VoiceState())
    val state: StateFlow<VoiceState> = mutable.asStateFlow()
    private val heard = MutableStateFlow(0f)

    /** The microphone's loudness 0…1, smoothed; apart from [state] because it changes 50 times a second. */
    val level: StateFlow<Float> = heard.asStateFlow()

    private val lock = Any()
    @Volatile private var socket: VoiceSocket? = null
    /** The connection whose callbacks count; a reconnect or [stop] moves past the old one's (guarded by [lock]). */
    private var generation = 0
    /** The generation whose `ready` came: the extension is up on the current connection when it equals [generation]. */
    private var readyGeneration = -1
    private var everReady = false
    private var attempt = 0
    private var retryJob: Job? = null
    private var readyJob: Job? = null
    private var audible = false
    @Volatile private var inputRate = 16_000
    /** What this connection's extension was last told of echo cancellation (`start` or `audio_capabilities`). */
    private var saidEcho: Boolean? = null
    private val barge = VoiceBargeIn()
    /** Until then (nowMs) PCM still on its way of a reply cut here is not played; 0 once the extension's clear came. */
    @Volatile private var cutUntil = 0L
    @Volatile private var avatarNegotiated = false
    @Volatile private var opusDecoder: OpusAudioDecoder? = null
    @Volatile private var stopped = false
    @Volatile private var muted = false
    private var tools = OpenTools()
    /** What the speaker played of the reply arriving now, for the extension (`playout`, #33179); under [lock]. */
    private val playout = VoicePlayoutReport()
    private var playoutJob: Job? = null
    @Volatile private var playoutFeature = false
    @Volatile private var outputRate = 24_000

    private val posterLoader = VoiceAvatarPosterLoader(
        scope = scope,
        cacheKey = posterCacheKey,
        fetchPoster = { version, ifNoneMatch ->
            extensions.avatarPoster(extensionId, version = version, ifNoneMatch = ifNoneMatch, manager = manager)
        },
        decodePoster = decodePoster,
        onState = { avatarController.onPosterStateChanged() },
    )

    private val avatarController: VoiceAvatarController = VoiceAvatarController(
        scope = scope,
        initialMode = initialAvatarMode,
        initialDeviceVideoAllowed = initialDeviceVideoAllowed,
        initialPageVisible = initialPageVisible,
        sendControl = { frame -> if (!stopped) socket?.send(frame) },
        openVideoSocket = { callToken, videoListener ->
            extensions.connectAvatar(extensionId, callToken, videoListener, manager)
        },
        playhead = { audio.playhead() },
        posterLoader = posterLoader,
        decoderFactory = videoDecoderFactory,
        nowMs = nowMs,
        onSnapshot = { snap ->
            if (!stopped) mutable.update { if (it.avatar == snap) it else it.copy(avatar = snap) }
        },
    )

    /** One connection to the extension: its callbacks count only while it is the current one. */
    private inner class Connection(val gen: Int) : VoiceSocketListener {
        var socket: VoiceSocket? = null
        var opened = false
        var started = false

        private fun current() = !stopped && synchronized(lock) { gen == generation }

        override fun onOpen() {
            synchronized(lock) { if (gen != generation) return; opened = true }
            sendStart(this)
        }

        override fun onText(text: String) {
            if (current()) VoiceEvent.parse(text)?.let { handle(it, gen) }
        }

        override fun onBinary(bytes: ByteArray) {
            if (!current() || !synchronized(lock) { audible && readyGeneration == gen }) return
            if (!avatarNegotiated) {
                if (!cutting()) {
                    audio.play(bytes)
                    synchronized(lock) { playout.add(bytes.size / 2.0 / outputRate) }
                    watchPlayout()
                }
                return
            }
            when (val frame = VoiceAvatarWire.parseAudioFrame(bytes)) {
                is AvatarAudioFrame.Pcm -> {
                    if (cutting()) return
                    avatarController.onPcmAudioArrived()
                    if (frame.bytes.isNotEmpty()) audio.play(frame.bytes)
                }
                is AvatarAudioFrame.Opus -> {
                    val packet = frame.packet
                    if (avatarController.shouldDropOpus(packet.stamp.gen)) return
                    val decoded = opusDecoder?.decode(packet) ?: return
                    if (stopped || avatarController.shouldDropOpus(packet.stamp.gen)) return
                    if (decoded.silencePcm.isNotEmpty()) audio.play(decoded.silencePcm)
                    avatarController.onOpusAudioArrived(decoded.stamp)
                    if (decoded.pcm.isNotEmpty()) audio.playTimed(decoded.pcm, decoded.stamp)
                }
                AvatarAudioFrame.Unknown -> Unit
            }
        }

        override fun onClosed(code: Int, reason: String) {
            if (!current()) return
            // 1000 is the extension ending the call; before the call was ever live nothing is retried either.
            if (code == 1000 || !synchronized(lock) { everReady }) end(closeMessage(code, reason, live(), text))
            else reconnect(gen, closeMessage(code, reason, live = true, text = text))
        }

        override fun onFailure(error: Throwable, status: Int?) {
            if (!current()) return
            if (!synchronized(lock) { everReady } || status == 401 || status == 403) end(connectFailure(error, status, live(), text))
            else reconnect(gen, connectFailure(error, status, live = true, text = text))
        }
    }

    /** PCM of a reply cut here (by [interrupt] or barge-in) that is still on its way is not played. */
    private fun cutting(): Boolean {
        val until = cutUntil
        return until != 0L && nowMs() < until
    }

    private val microphone = object : VoiceAudio.Listener {
        override fun onFrame(pcm: ByteArray, length: Int, level: Float) {
            if (stopped) return
            // Only to a connection that is ready: while one reconnects, its start frame has to go first.
            val up = synchronized(lock) { if (readyGeneration == generation) socket else null }
            // Local barge-in: armed only while the voice plays to an unmuted microphone that cancels echo.
            val armed = up != null && !muted && state.value.speaking && audio.echoCancellation == true
            val ms = (length / 2) * 1000 / inputRate.coerceAtLeast(1)
            if (barge.push(pcmRms(pcm, length), ms, armed)) interrupt()
            // Muted still sends: silence, so the extension's turn taking keeps running.
            if (muted) pcm.fill(0, 0, length)
            up?.send(pcm, 0, length)
            heard.value = smoothLevel(heard.value, if (muted) 0f else level)
        }

        override fun onSpeaking(speaking: Boolean) {
            if (stopped) return
            avatarController.onAudioPlaying(speaking)
            mutable.update { if (it.speaking == speaking) it else it.copy(speaking = speaking) }
        }

        override fun onMicrophoneLost() = end(text.microphone)
    }

    fun start() = connect()

    private fun connect() {
        val connection = synchronized(lock) {
            if (stopped) return
            Connection(++generation)
        }
        val retrying = synchronized(lock) { everReady }
        val connected = try {
            extensions.connect(extensionId, connection, manager)
        } catch (error: Exception) {
            // No route or a pairing that just changed: the same as a socket that would not open.
            if (retrying) reconnect(connection.gen, connectFailure(error, null, live = true, text = text))
            else end(connectFailure(error, null, live = false, text = text))
            return
        }
        val late = synchronized(lock) {
            if (stopped || connection.gen != generation) true else { socket = connected; connection.socket = connected; false }
        }
        if (late) {
            connected.close(1000, "bye")
            return
        }
        sendStart(connection)
        // A reconnect that opens but never says ready is given up like a dropped one.
        if (retrying) {
            val job = scope.launch {
                delay(ReadyTimeoutMs)
                val stuck = synchronized(lock) { !stopped && connection.gen == generation && readyGeneration != connection.gen }
                if (stuck) reconnect(connection.gen, text.restarted)
            }
            synchronized(lock) { readyJob?.cancel(); readyJob = job }
        }
    }

    /** The start frame goes first, once the socket is open; the socket can open before [start] has it in hand. */
    private fun sendStart(connection: Connection) {
        val (targetSocket, history) = synchronized(lock) {
            val open = connection.socket
            if (stopped || connection.gen != generation || !connection.opened || connection.started || open == null) return
            connection.started = true
            open to if (everReady) state.value.lines else emptyList()
        }
        val echo = audio.echoCancellation
        synchronized(lock) { saidEcho = echo }
        targetSocket.send(
            startFrame(voice, model, protocol = protocol, target = target, avatar = avatarOffer, echoCancellation = echo, history = history),
        )
    }

    /**
     * The connection [gen] went away mid-call: what its voice still had to say is dropped and, unless the tries ran
     * out (then the call ends with [failure]), a new one opens after the next of [RetryDelaysMs].
     */
    private fun reconnect(gen: Int, failure: String?) {
        val (old, wait) = synchronized(lock) {
            if (stopped || gen != generation) return
            generation++ // what the old connection still says is ignored from now on
            val old = socket
            socket = null
            attempt++
            readyJob?.cancel()
            readyJob = null
            old to RetryDelaysMs.getOrNull(attempt - 1)
        }
        old?.close(1000, "bye")
        if (wait == null) {
            end(failure ?: text.restarted)
            return
        }
        stopPlayout() // the reply the old connection was playing is not reported to the next one
        if (synchronized(lock) { audible }) {
            audio.clear()
            opusDecoder?.reset()
        }
        avatarController.onClear(null)
        barge.reset()
        cutUntil = 0L
        tools = OpenTools()
        mutable.update { it.copy(phase = VoiceState.Phase.Connecting, reconnecting = true, tool = null) }
        val job = scope.launch {
            delay(wait)
            connect()
        }
        synchronized(lock) { if (stopped) job.cancel() else retryJob = job }
    }

    private fun live() = state.value.phase == VoiceState.Phase.Live

    private fun handle(event: VoiceEvent, gen: Int) {
        when (event) {
            is VoiceEvent.Ready -> begin(event, gen)
            is VoiceEvent.Clear -> {
                reportPlayout(force = true) // what was heard of the reply the extension cut off
                stopPlayout()
                if (synchronized(lock) { audible }) {
                    audio.clear()
                    opusDecoder?.reset()
                }
                avatarController.onClear(event.gen)
                barge.reset()
                cutUntil = 0L // what comes after the extension's clear is not the reply that was cut
            }
            is VoiceEvent.Avatar -> avatarController.onAvatarStatus(event.status)
            is VoiceEvent.Reply -> {
                if (event.started) {
                    cutUntil = 0L
                    stopPlayout()
                    // The avatar's voice plays on its own clock, which its pictures follow: not reported.
                    synchronized(lock) { playout.begin(event.id.takeIf { playoutFeature && !avatarNegotiated }) }
                } else {
                    avatarController.onReplyEnded()
                }
            }
            is VoiceEvent.Transcript -> mutable.update { it.copy(lines = it.lines.with(event)) }
            is VoiceEvent.Tool -> {
                tools = tools.with(event, text.working)
                val current = tools.current
                mutable.update { it.copy(tool = current) }
            }
            is VoiceEvent.Error -> {
                val message = event.message ?: text.error
                mutable.update { it.copy(error = message) }
                if (event.fatal) end(message)
            }
        }
    }

    /**
     * The extension is ready: only now do the microphone and the player start (once per call: a reconnect keeps them),
     * and the microphone's echo cancellation is said when this connection's `start` did not already say it.
     */
    private fun begin(ready: VoiceEvent.Ready, gen: Int) {
        val hasAvatar = VoiceAvatarWire.FEATURE in ready.features && ready.avatar != null
        val first = synchronized(lock) {
            if (stopped || gen != generation || readyGeneration == gen) return
            readyGeneration = gen
            val first = !audible
            audible = true
            avatarNegotiated = hasAvatar
            playoutFeature = PlayoutFeature in ready.features
            outputRate = ready.outputRate
            first
        }
        if (first) {
            inputRate = ready.inputRate
            val ok = try { audio.start(ready.inputRate, ready.outputRate, microphone) } catch (_: Exception) { false }
            if (!ok) {
                end(text.microphone)
                return
            }
        }
        if (hasAvatar) {
            val decoder = opusDecoder
            if (decoder != null) decoder.reset() else opusDecoder = opusDecoderFactory(ready.outputRate)
        }
        synchronized(lock) {
            everReady = true
            attempt = 0
            readyJob?.cancel()
            readyJob = null
        }
        val echo = audio.echoCancellation
        mutable.update {
            if (it.phase == VoiceState.Phase.Connecting && !stopped) {
                // With echo cancelled the voice can simply be talked over, streaming speech too.
                it.copy(phase = VoiceState.Phase.Live, reconnecting = false, mustTapToInterrupt = ready.streamingTts && echo != true)
            } else it
        }
        avatarController.onReady(ready)
        val tell = synchronized(lock) {
            if (ready.protocol >= 2 && echo != null && echo != saidEcho && gen == generation) { saidEcho = echo; socket } else null
        }
        tell?.send(audioCapabilitiesFrame(echo == true))
    }

    fun setMuted(on: Boolean) {
        if (stopped) return
        muted = on
        mutable.update { it.copy(muted = on) }
    }

    /** Changes the avatar display mode (`Full` / `Side` / `Voice`). */
    fun setAvatarMode(mode: VoiceAvatarMode) {
        if (!stopped) avatarController.setMode(mode)
    }

    /** Updates page visibility and device video eligibility (battery saver / reduced motion). */
    fun setAvatarVisibility(pageVisible: Boolean, deviceVideoAllowed: Boolean) {
        if (!stopped) avatarController.setVisibility(pageVisible = pageVisible, deviceVideoAllowed = deviceVideoAllowed)
    }

    /** Attaches or detaches the [Surface] receiving decoded H.264 avatar video frames. */
    fun attachAvatarSurface(surface: Surface?) {
        if (!stopped) avatarController.attachSurface(surface)
    }

    /**
     * Stops the answer being said (the button, or the user talking over it): what was queued goes at once, and what
     * of the cut reply is still on its way is not played until the extension's `clear`, a new reply or [PcmCutMaxMs].
     */
    fun interrupt() {
        if (stopped) return
        reportPlayout(force = true) // what was heard of the reply, before it is cut off
        stopPlayout()
        if (synchronized(lock) { audible }) {
            audio.clear()
            opusDecoder?.reset()
        }
        avatarController.onClear(null)
        barge.reset()
        cutUntil = nowMs() + PcmCutMaxMs
        socket?.send(InterruptFrame)
    }

    /** Sends what the speaker played of the reply arriving now, when it moved ([force]: before an interrupt or a clear). */
    private fun reportPlayout(force: Boolean = false) {
        val pending = audio.pending() ?: return
        val frame = synchronized(lock) { if (audible) playout.report(pending, force) else null } ?: return
        if (!stopped) socket?.send(frame)
    }

    /** Reports the reply's playout every [PlayoutReportMs] while it has voice left to play, and once it played out. */
    private fun watchPlayout() {
        synchronized(lock) {
            if (!playout.active || playoutJob?.isActive == true) return
            playoutJob = scope.launch {
                do {
                    delay(PlayoutReportMs)
                    reportPlayout()
                } while (!stopped && (audio.pending() ?: 0.0) > 0.0 && synchronized(lock) { playout.active })
            }
        }
    }

    /** Nothing more is reported of the reply (cut off, or the call ended). */
    private fun stopPlayout() = synchronized(lock) {
        playoutJob?.cancel()
        playoutJob = null
        playout.reset()
    }

    fun stop() {
        stopPlayout()
        val (targetSocket, playing, decoderToClose) = synchronized(lock) {
            if (stopped) return
            stopped = true
            generation++
            retryJob?.cancel()
            readyJob?.cancel()
            val dec = opusDecoder
            opusDecoder = null
            Triple(socket, audible, dec)
        }
        avatarController.stop()
        decoderToClose?.close()
        targetSocket?.close(1000, "bye")
        if (playing) audio.stop()
        ownedScope?.cancel()
        heard.value = 0f
        mutable.update { it.copy(phase = VoiceState.Phase.Ended, speaking = false, reconnecting = false) }
    }

    /** Ends the conversation; [error] says why, unless it had already ended or something said why before. */
    private fun end(error: String?) {
        if (!stopped && error != null) mutable.update { it.copy(error = error) }
        stop()
    }

    internal companion object {
        /** 1, 4 and 10 seconds before each of the three reconnects (docs/assistant/voice.md 1.2 M, as the web client). */
        val RetryDelaysMs = listOf(1_000L, 4_000L, 10_000L)
        /** A reconnect that has not said `ready` by then is given up like a dropped one. */
        const val ReadyTimeoutMs = 15_000L
        /** Longest the PCM of a reply cut here is dropped while the extension's `clear` has not come (#33179). */
        const val PcmCutMaxMs = 2_000L
    }
}

/** How often a call reports what it played of a reply while that reply plays (`playout`, docs/assistant/voice.md 3.2). */
private const val PlayoutReportMs = 500L
