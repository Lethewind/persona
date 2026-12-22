package persona.module.voice

import persona.core.contracts.JsonCodec
import kotlin.math.roundToInt
import kotlin.math.roundToLong
import kotlin.math.sqrt
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put

/** What the extension says on the voice socket (docs/extensions/extensions.md "Voice", docs/assistant/voice.md §3 & §5.13), its JSON frames decoded. */
internal sealed interface VoiceEvent {
    /** The session is set up: record at [inputRate], play at [outputRate] (the extension's, never assumed). */
    data class Ready(
        val inputRate: Int,
        val outputRate: Int,
        val streamingTts: Boolean = false,
        val protocol: Int = 1,
        val features: Set<String> = emptySet(),
        val avatar: VoiceAvatarReady? = null,
    ) : VoiceEvent

    /** Drop what has not been played yet: the user talked over it, or the answer was cancelled. [gen] is the cut reply generation on protocol 2 avatar calls. */
    data class Clear(val gen: Long? = null) : VoiceEvent

    /** A caption: the whole text so far of line [id]; a [final] line does not change any more. [before] places a late user line before an assistant line id on protocol 2. */
    data class Transcript(val id: String, val user: Boolean, val text: String, val final: Boolean, val before: String? = null) : VoiceEvent

    /** A tool in use ("Search knowledge"...) or, [done], finished. Several can be open at once. */
    data class Tool(val id: String, val label: String?, val done: Boolean) : VoiceEvent

    /** Avatar state, poster version or expected video size changed after `ready` (docs/assistant/voice.md §5.13). */
    data class Avatar(val status: VoiceAvatarStatus) : VoiceEvent

    /** Explicit model reply boundary (`start` or `end`) on protocol 2 calls (docs/assistant/voice.md §3.3). */
    /** A reply begins or ends; [id] with the `playout` feature (#33179): the reply the app's [playoutFrame] names. */
    data class Reply(val started: Boolean, val id: Int? = null) : VoiceEvent

    /** Something went wrong; after a [fatal] one the extension closes the socket. */
    data class Error(val message: String?, val fatal: Boolean) : VoiceEvent

    companion object {
        private val SampleRates = 8_000..96_000

        /** null for a frame this app does not know (newer extensions may add some) or cannot read. */
        fun parse(text: String): VoiceEvent? {
            val frame = runCatching { JsonCodec.parseToJsonElement(text) }.getOrNull() as? JsonObject ?: return null
            fun string(key: String) = (frame[key] as? JsonPrimitive)?.takeIf { it.isString }?.content
            fun flag(key: String) = (frame[key] as? JsonPrimitive)?.booleanOrNull ?: false
            fun rate(key: String, default: Int) = (frame[key] as? JsonPrimitive)?.intOrNull?.takeIf { it in SampleRates } ?: default
            fun gen(key: String) = (frame[key] as? JsonPrimitive)?.longOrNull?.takeIf { it in 0L..VoiceAvatarWire.MAX_GEN }
            return when (string("type")) {
                "ready" -> Ready(
                    inputRate = rate("input_rate", 16_000),
                    outputRate = rate("output_rate", 24_000),
                    streamingTts = flag("streaming_tts"),
                    protocol = (frame["protocol"] as? JsonPrimitive)?.intOrNull?.takeIf { it >= 1 } ?: 1,
                    features = parseFeatureSet(frame["features"] as? JsonArray),
                    avatar = VoiceAvatarReady.parse(frame["avatar"] as? JsonObject),
                )
                "clear" -> Clear(gen("gen"))
                "avatar" -> VoiceAvatarStatus.parse(frame)?.let(::Avatar)
                "reply" -> {
                    val id = (frame["id"] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull?.takeIf { it > 0 }
                    when (string("state")) {
                        "start" -> Reply(started = true, id = id)
                        "end" -> Reply(started = false, id = id)
                        else -> null
                    }
                }
                "transcript" -> Transcript(
                    id = string("id") ?: return null,
                    user = string("role") == "user",
                    text = string("text").orEmpty(),
                    final = flag("final"),
                    before = string("before")?.takeIf { it.isNotBlank() },
                )
                "tool" -> Tool(string("id") ?: return null, string("label")?.takeIf { it.isNotBlank() }, flag("done"))
                "error" -> Error(string("message")?.takeIf { it.isNotBlank() }, flag("fatal"))
                else -> null
            }
        }
    }
}

/** One caption line of the conversation: the user's or Persona's, faint until [final]. */
internal data class Line(val id: String, val user: Boolean, val text: String, val final: Boolean)

/**
 * Folds a caption into the lines: the same id restates its line in place (each event carries the whole text so far),
 * a new one is appended (or inserted before [VoiceEvent.Transcript.before] on protocol 2 when that line exists and
 * it never moves ahead of an earlier user line), and a new line with nothing in it (an answer cut off before a word)
 * is not.
 */
internal fun List<Line>.with(t: VoiceEvent.Transcript): List<Line> {
    val i = indexOfFirst { it.id == t.id }
    val line = Line(t.id, t.user, t.text, t.final)
    return when {
        i >= 0 -> toMutableList().also { it[i] = line }
        t.text.isBlank() -> this
        !t.before.isNullOrEmpty() -> {
            val anchor = indexOfFirst { it.id == t.before }
            val lastUser = indexOfLast { it.user }
            if (anchor >= 0 && (!t.user || anchor > lastUser)) {
                toMutableList().also { it.add(anchor, line) }
            } else {
                this + line
            }
        }
        else -> this + line
    }.filter { it.text.isNotBlank() || !it.final }
}

/**
 * The first frame on the socket, and again after every reconnect; model and voice only when chosen (else the
 * extension's own). When [protocol] >= 2 and [target] is non-null, sends protocol 2 with `target`, optional `avatar`
 * codec offer and, on a reconnect, the call's captions so far as `history` (at most [HistoryLines]); otherwise the
 * protocol 1 frame. [echoCancellation] is said only once known (the microphone opens at `ready`, so from the first
 * reconnect on): absent is "not said" to the extension, never "off".
 */
internal fun startFrame(
    voice: String?,
    model: String? = null,
    protocol: Int = 1,
    target: VoiceTarget? = null,
    avatar: VoiceAvatarOffer? = null,
    echoCancellation: Boolean? = null,
    history: List<Line> = emptyList(),
): String = buildJsonObject {
    put("type", "start")
    if (protocol >= 2 && target != null) {
        put("protocol", protocol)
        put("target", buildJsonObject {
            put("machine_id", target.machineId)
            put("session_id", target.sessionId)
        })
        if (avatar != null) put("avatar", avatar.toJson())
        val said = history.filter { it.text.isNotBlank() }.takeLast(HistoryLines)
        if (said.isNotEmpty()) {
            put("history", buildJsonArray {
                said.forEach { line ->
                    add(buildJsonObject {
                        put("role", if (line.user) "user" else "assistant")
                        put("text", line.text)
                    })
                }
            })
        }
    }
    if (!model.isNullOrEmpty()) put("model", model)
    if (!voice.isNullOrEmpty()) put("voice", voice)
    if (echoCancellation != null) put("echo_cancellation", echoCancellation)
}.toString()

/** How many of the call's captions a reconnect hands back (`history`), as the web and Apple clients do. */
internal const val HistoryLines = 40

/**
 * Tells the extension (protocol 2) whether the microphone records with echo cancellation, once the audio has started
 * (docs/assistant/voice.md "audio_capabilities", #33179): with it on the extension cuts in sooner.
 */
internal fun audioCapabilitiesFrame(echoCancellation: Boolean): String = buildJsonObject {
    put("type", "audio_capabilities")
    put("echo_cancellation", echoCancellation)
}.toString()

/** Tells the extension whether this device is currently displaying the avatar's video (docs/assistant/voice.md §5.13). */
internal fun avatarViewFrame(on: Boolean): String = buildJsonObject {
    put("type", "avatar_view")
    put("on", on)
}.toString()

/** Stops the answer being said, the same as talking over it. */
internal const val InterruptFrame = """{"type":"interrupt"}"""

/** `reply` frames carry an id and the app reports what it played of each reply (#33179, docs/assistant/voice.md 3.2). */
internal const val PlayoutFeature = "playout"

/** What the speaker played of reply [replyId], in milliseconds (`playout`). */
internal fun playoutFrame(replyId: Int, playedMs: Long): String = buildJsonObject {
    put("type", "playout")
    put("reply_id", replyId)
    put("played_ms", playedMs)
}.toString()

/**
 * What the speaker has actually played of the reply arriving now (`playout`, #33179): the audio received since its
 * `reply{start, id}` less what is still queued or in the player ([VoiceAudio.pending]). What is left of the reply before
 * it plays first, so it counts as none of this one's. A report goes only when the position moved (or when forced: before
 * an interrupt or a clear), never for a reply without an id, nor after [reset].
 */
internal class VoicePlayoutReport {
    private var replyId: Int? = null
    private var receivedSeconds = 0.0
    private var lastMs: Long? = null

    val active: Boolean get() = replyId != null

    /** A `reply{start}` with [id] (null: an extension without `playout`, or a call with the avatar: nothing reported). */
    fun begin(id: Int?) {
        reset()
        replyId = id
    }

    /** [seconds] of the reply's voice went to the player. */
    fun add(seconds: Double) {
        if (replyId != null && seconds > 0) receivedSeconds += seconds
    }

    /** The frame to send now with [pendingSeconds] still to be heard; null without a reply or when nothing moved. */
    fun report(pendingSeconds: Double, force: Boolean = false): String? {
        val id = replyId ?: return null
        val played = ((receivedSeconds - pendingSeconds.coerceAtLeast(0.0)) * 1000).roundToLong().coerceAtLeast(0L)
        if (!force && played == lastMs) return null
        lastMs = played
        return playoutFrame(id, played)
    }

    fun reset() {
        replyId = null
        receivedSeconds = 0.0
        lastMs = null
    }
}

/**
 * The tools the extension has open, in the order they started. Several can run at once (a quick lookup while something
 * handed to the main conversation runs on); the newest one still open is what the page says.
 */
internal data class OpenTools(private val open: List<Pair<String, String>> = emptyList()) {
    val current: String? get() = open.lastOrNull()?.second

    fun with(event: VoiceEvent.Tool, unnamed: String): OpenTools = when {
        event.done -> copy(open = open.filterNot { it.first == event.id })
        open.any { it.first == event.id } -> copy(open = open.map { if (it.first == event.id) it.first to (event.label ?: it.second) else it })
        else -> copy(open = open + (event.id to (event.label ?: unnamed)))
    }
}

/** Loudness 0…1 of [count] PCM16 samples: their RMS against a level a voice close to the phone reaches. */
internal fun pcmLevel(samples: ShortArray, count: Int): Float {
    if (count <= 0) return 0f
    var sum = 0.0
    for (i in 0 until count) {
        val v = samples[i].toDouble()
        sum += v * v
    }
    return (sqrt(sum / count) / 6000.0).toFloat().coerceIn(0f, 1f)
}

/** The orb follows the voice closely without jittering: 40% of the new level, kept to two decimals, silence is 0. */
internal fun smoothLevel(previous: Float, next: Float): Float {
    val level = previous * 0.6f + next * 0.4f
    return if (level < 0.01f) 0f else (level * 100).roundToInt() / 100f
}
