package persona.module.voice

import persona.core.contracts.api.HubExtension

/** A socket that records what the page sends. */
internal class FakeSocket : VoiceSocket {
    val texts = mutableListOf<String>()
    val frames = mutableListOf<ByteArray>()
    var closed: Pair<Int, String?>? = null

    override fun send(text: String): Boolean { texts += text; return closed == null }
    override fun send(bytes: ByteArray, offset: Int, length: Int): Boolean { frames += bytes.copyOfRange(offset, offset + length); return closed == null }
    override fun close(code: Int, reason: String?) { closed = code to reason }
}

/** A hub with one voice extension; each connect is a new [FakeSocket], its listener kept to play the extension's part. */
internal class FakeExtensions : VoiceExtensions {
    var models = VoiceModelOptions(listOf(VoiceModelOption("fast", "快"), VoiceModelOption("deep", "深")), default = "deep")
    var choice: VoiceModelChoice? = null
    var modelsError: Exception? = null
    var choiceError: Exception? = null
    var voicesError: Exception? = null
    var connectError: Exception? = null
    /** Opens the socket before connect returns (a fast transport). */
    var openAtOnce = false
    var discovered: HubExtension? = HubExtension("voice", "语音", "voice", "running")
    var extensionInfo: VoiceExtensionInfo? = null
    var infoError: Exception? = null
    var assistantTarget: VoiceTarget? = null
    var posterResult: AvatarPosterFetchResult = AvatarPosterFetchResult.None
    var avatarConnectError: Exception? = null
    val voices = VoiceOptions(listOf(VoiceOption("soft", "温柔", "female", listOf("zh")), VoiceOption("calm", "沉稳", "male", listOf("zh", "en"))), default = "calm")
    val voiceRequests = mutableListOf<String?>()
    val voiceManagers = mutableListOf<String?>()
    val modelManagers = mutableListOf<String?>()
    val choiceManagers = mutableListOf<String?>()
    val infoManagers = mutableListOf<String?>()
    val targetManagers = mutableListOf<String?>()
    val connectManagers = mutableListOf<String?>()
    val avatarConnectCalls = mutableListOf<Triple<String, String, String?>>()
    val posterRequests = mutableListOf<Triple<String?, String?, String?>>()
    val sockets = mutableListOf<Pair<FakeSocket, VoiceSocketListener>>()
    val avatarSockets = mutableListOf<Pair<FakeSocket, VoiceSocketListener>>()
    val socket: FakeSocket get() = sockets.last().first
    val extension: VoiceSocketListener get() = sockets.last().second
    val avatarSocket: FakeSocket get() = avatarSockets.last().first
    val avatarListener: VoiceSocketListener get() = avatarSockets.last().second

    override suspend fun voiceExtension() = discovered
    override suspend fun info(extensionId: String, manager: String?): VoiceExtensionInfo? {
        infoManagers += manager
        infoError?.let { throw it }
        return extensionInfo
    }
    override suspend fun mainTarget(manager: String?): VoiceTarget? {
        targetManagers += manager
        return assistantTarget
    }
    override suspend fun voices(extensionId: String, model: String?, manager: String?): VoiceOptions {
        voiceRequests += model
        voiceManagers += manager
        voicesError?.let { throw it }
        return voices
    }
    override suspend fun models(extensionId: String, manager: String?): VoiceModelOptions {
        modelManagers += manager
        return modelsError?.let { throw it } ?: models
    }
    override suspend fun modelChoice(extensionId: String, manager: String?): VoiceModelChoice? {
        choiceManagers += manager
        return choiceError?.let { throw it } ?: choice
    }
    override fun connect(extensionId: String, listener: VoiceSocketListener, manager: String?): VoiceSocket {
        connectManagers += manager
        connectError?.let { throw it }
        val socket = FakeSocket()
        sockets += socket to listener
        if (openAtOnce) listener.onOpen()
        return socket
    }
    override fun connectAvatar(
        extensionId: String,
        callToken: String,
        listener: VoiceSocketListener,
        manager: String?,
    ): VoiceSocket {
        avatarConnectCalls += Triple(extensionId, callToken, manager)
        avatarConnectError?.let { throw it }
        val socket = FakeSocket()
        avatarSockets += socket to listener
        if (openAtOnce) listener.onOpen()
        return socket
    }
    override suspend fun avatarPoster(
        extensionId: String,
        version: String?,
        ifNoneMatch: String?,
        manager: String?,
    ): AvatarPosterFetchResult {
        posterRequests += Triple(version, ifNoneMatch, manager)
        return posterResult
    }
}

/** Audio without a device: records what the session asks of it and lets a test speak for the microphone. */
internal class FakeAudio : VoiceAudio {
    var opens = true
    var listener: VoiceAudio.Listener? = null
    var rates: Pair<Int, Int>? = null
    val played = mutableListOf<ByteArray>()
    val timedPlayed = mutableListOf<Pair<ByteArray, VoiceMediaStamp>>()
    var currentPlayhead: VoiceMediaStamp? = null
    var clears = 0
    var stops = 0
    var starts = 0
    /** What the microphone says of echo cancellation (null: not known). */
    var echo: Boolean? = null
    override val echoCancellation: Boolean? get() = if (rates != null && stops == 0) echo else null

    override fun start(inputRate: Int, outputRate: Int, listener: VoiceAudio.Listener): Boolean {
        rates = inputRate to outputRate
        starts++
        this.listener = listener
        return opens
    }
    override fun play(pcm: ByteArray) { played += pcm }
    override fun playTimed(pcm: ByteArray, stamp: VoiceMediaStamp) {
        played += pcm
        timedPlayed += pcm to stamp
    }
    override fun playhead(): VoiceMediaStamp? = currentPlayhead
    /** What is still to be heard, as the test sets it (`playout`, #33179); null: not measured. */
    var pendingSeconds: Double? = null
    override fun pending(): Double? = pendingSeconds
    override fun clear() { clears++; currentPlayhead = null }
    override fun stop() { stops++; currentPlayhead = null }
}

internal const val Ready = """{"type":"ready","input_rate":16000,"output_rate":24000}"""

/** The page's words as the app shows them in the test's language (Simplified Chinese unless the test says otherwise). */
internal fun voiceText() = VoiceText(androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>().resources)
