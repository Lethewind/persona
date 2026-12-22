package persona.module.voice

import java.io.IOException
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import androidx.test.ext.junit.runners.AndroidJUnit4

/** One conversation as the socket and the audio drive it, without either. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class VoiceSessionTest {
    private val extensions = FakeExtensions()
    private val audio = FakeAudio()
    private val session = VoiceSession(extensions, "voice", voice = "soft", model = "fast", audio = audio, text = voiceText())
    private val state get() = session.state.value

    private fun live() {
        session.start()
        extensions.extension.onOpen()
        extensions.extension.onText(Ready)
    }

    @Test fun itTalksOnlyOnceTheExtensionIsReady() {
        session.start()
        assertTrue("Nothing before the socket opens", extensions.socket.texts.isEmpty())
        extensions.extension.onOpen()
        assertEquals(listOf("""{"type":"start","model":"fast","voice":"soft"}"""), extensions.socket.texts)
        extensions.extension.onBinary(byteArrayOf(1, 2))
        assertTrue("No sound before ready", audio.played.isEmpty())
        assertNull(audio.rates)
        assertEquals(VoiceState.Phase.Connecting, state.phase)
        extensions.extension.onText("""{"type":"ready","input_rate":16000,"output_rate":24000}""")
        assertEquals(16000 to 24000, audio.rates)
        assertEquals(VoiceState.Phase.Live, state.phase)
        extensions.extension.onBinary(byteArrayOf(3, 4))
        assertArrayEquals(byteArrayOf(3, 4), audio.played.single())
        extensions.extension.onText(Ready)
        assertEquals("A second ready does not open the microphone again", 16000 to 24000, audio.rates)
    }

    @Test fun streamingSpeechOffersTheExistingInterruptControl() {
        session.start()
        extensions.extension.onOpen()
        assertFalse(state.mustTapToInterrupt)
        extensions.extension.onText("""{"type":"ready","streaming_tts":true}""")
        assertTrue(state.mustTapToInterrupt)
        session.interrupt()
        assertEquals(InterruptFrame, extensions.socket.texts.last())
    }

    @Test fun theStartFrameGoesOnceEvenWhenTheSocketOpensBeforeStartHasIt() {
        extensions.openAtOnce = true
        session.start()
        extensions.extension.onOpen()
        assertEquals(1, extensions.socket.texts.size)
    }

    @Test fun theMicrophoneGoesUpAllTheTimeAndMutedAsSilence() {
        live()
        val microphone = audio.listener!!
        microphone.onFrame(byteArrayOf(5, 6, 7, 8, 9), 4, 0.8f)
        assertArrayEquals(byteArrayOf(5, 6, 7, 8), extensions.socket.frames.last())
        assertTrue(session.level.value > 0f)
        session.setMuted(true)
        assertTrue(state.muted)
        assertEquals("已静音", statusText(state, voiceText()))
        val frame = byteArrayOf(5, 6, 7, 8)
        repeat(12) { microphone.onFrame(frame, 4, 0.8f) }
        assertArrayEquals("Muted frames still go, as silence", byteArrayOf(0, 0, 0, 0), extensions.socket.frames.last())
        assertEquals(13, extensions.socket.frames.size)
        assertEquals("The orb settles while muted", 0f, session.level.value, 0f)
        session.setMuted(false)
        microphone.onFrame(byteArrayOf(1, 1), 2, 0.5f)
        assertArrayEquals(byteArrayOf(1, 1), extensions.socket.frames.last())
    }

    @Test fun captionsAndToolsComeAsTheySay() {
        live()
        extensions.extension.onText("""{"type":"transcript","id":"u1","role":"user","text":"今天下午","final":false}""")
        extensions.extension.onText("""{"type":"transcript","id":"u1","role":"user","text":"今天下午有什么会？","final":true}""")
        extensions.extension.onText("""{"type":"transcript","id":"a1","role":"assistant","text":"我看一下","final":false}""")
        assertEquals(listOf(Line("u1", true, "今天下午有什么会？", true), Line("a1", false, "我看一下", false)), state.lines)
        extensions.extension.onText("""{"type":"tool","id":"t1","label":"查日程","done":false}""")
        audio.listener!!.onSpeaking(true)
        assertEquals("查日程…", statusText(state, voiceText()))
        extensions.extension.onText("""{"type":"tool","id":"t1","done":true}""")
        assertEquals("正在说，直接开口就能打断", statusText(state, voiceText()))
        audio.listener!!.onSpeaking(false)
        assertEquals("聆听中", statusText(state, voiceText()))
        extensions.extension.onText("""{"type":"something_new"}""")
        assertEquals(VoiceState.Phase.Live, state.phase)
    }

    @Test fun clearAndInterruptDropWhatIsQueued() {
        live()
        extensions.extension.onText("""{"type":"clear"}""")
        assertEquals(1, audio.clears)
        session.interrupt()
        assertEquals(2, audio.clears)
        assertEquals("""{"type":"interrupt"}""", extensions.socket.texts.last())
    }

    /** With `playout` (#33179) the extension hears what was played of the reply just before it is cut off, by the user or by it. */
    @Test fun whatWasHeardIsReportedBeforeAnInterruptOrAClear() {
        session.start()
        extensions.extension.onOpen()
        extensions.extension.onText("""{"type":"ready","input_rate":16000,"output_rate":24000,"features":["reply","playout"]}""")
        extensions.extension.onText("""{"type":"reply","state":"start","id":3}""")
        extensions.extension.onBinary(ByteArray(48_000)) // a second at 24 kHz
        audio.pendingSeconds = 0.75
        session.interrupt()
        assertEquals(
            listOf("""{"type":"playout","reply_id":3,"played_ms":250}""", InterruptFrame),
            extensions.socket.texts.takeLast(2),
        )
        extensions.extension.onText("""{"type":"clear"}""")
        assertEquals("The cut reply is reported no more", InterruptFrame, extensions.socket.texts.last())

        extensions.extension.onText("""{"type":"reply","state":"start","id":4}""")
        extensions.extension.onBinary(ByteArray(24_000))
        audio.pendingSeconds = 0.1
        extensions.extension.onText("""{"type":"clear"}""")
        assertEquals("""{"type":"playout","reply_id":4,"played_ms":400}""", extensions.socket.texts.last())
    }

    /** An extension without `playout`, or a reply without an id: nothing is reported. */
    @Test fun noPlayoutReportsWithoutTheFeatureOrAnId() {
        live()
        extensions.extension.onText("""{"type":"reply","state":"start","id":3}""")
        extensions.extension.onBinary(ByteArray(48_000))
        audio.pendingSeconds = 0.5
        session.interrupt()
        assertTrue(extensions.socket.texts.none { it.contains("playout") })
    }

    @Test fun anErrorIsShownAndAFatalOneEndsTheConversation() {
        live()
        extensions.extension.onText("""{"type":"error","message":"查不到日程","fatal":false}""")
        assertEquals("查不到日程", state.error)
        assertEquals(VoiceState.Phase.Live, state.phase)
        extensions.extension.onText("""{"type":"error","message":"模型服务不可用","fatal":true}""")
        assertEquals(VoiceState.Phase.Ended, state.phase)
        assertEquals("模型服务不可用", state.error)
        assertEquals(1000 to "bye", extensions.socket.closed)
        assertEquals(1, audio.stops)
        extensions.extension.onClosed(1001, "")
        assertEquals("What ended it stays the reason", "模型服务不可用", state.error)
    }

    @Test fun aExtensionRestartOrADropInTheMiddleReconnectsInsteadOfEnding() {
        live()
        audio.listener!!.onSpeaking(true)
        extensions.extension.onClosed(1001, "going away")
        assertNull(state.error)
        assertEquals(VoiceState.Phase.Connecting, state.phase)
        assertTrue(state.reconnecting)
        assertEquals(0, audio.stops)

        val again = VoiceSession(extensions, "voice", null, null, FakeAudio(), voiceText())
        again.start()
        extensions.extension.onOpen()
        extensions.extension.onText(Ready)
        extensions.extension.onFailure(IOException("Broken pipe"), null)
        assertNull(again.state.value.error)
        assertTrue(again.state.value.reconnecting)
        session.stop()
        again.stop()
    }

    @Test fun failingBeforeTheConversationSaysWhy() {
        session.start()
        extensions.extension.onFailure(IOException("Expected HTTP 101 response but was '404 Not Found'"), 404)
        assertEquals("Persona 服务器上没有语音扩展", state.error)
        assertEquals(VoiceState.Phase.Ended, state.phase)

        val unreachable = VoiceSession(extensions, "voice", null, null, FakeAudio(), voiceText())
        unreachable.start()
        extensions.extension.onFailure(IOException("Failed to connect"), null)
        assertEquals("连不上语音服务：连不上 Persona 服务器", unreachable.state.value.error)

        extensions.connectError = IOException("no route")
        val noRoute = VoiceSession(extensions, "voice", null, null, FakeAudio(), voiceText())
        noRoute.start()
        assertEquals("连不上语音服务：连不上 Persona 服务器", noRoute.state.value.error)
        assertEquals(VoiceState.Phase.Ended, noRoute.state.value.phase)
    }

    @Test fun aMicrophoneThatWillNotOpenEndsIt() {
        audio.opens = false
        live()
        assertEquals("麦克风打不开", state.error)
        assertEquals(VoiceState.Phase.Ended, state.phase)
        assertEquals(1000 to "bye", extensions.socket.closed)
        assertEquals("The route and focus go back", 1, audio.stops)
    }

    @Test fun aMicrophoneLostLaterEndsItToo() {
        live()
        audio.listener!!.onMicrophoneLost()
        assertEquals("麦克风打不开", state.error)
        assertEquals(VoiceState.Phase.Ended, state.phase)
    }

    @Test fun aNormalCloseEndsQuietly() {
        live()
        extensions.extension.onClosed(1000, "")
        assertEquals(VoiceState.Phase.Ended, state.phase)
        assertNull(state.error)
        assertEquals("对话已结束", statusText(state, voiceText()))
    }

    @Test fun stoppingIsFinal() {
        live()
        session.stop()
        session.stop()
        assertEquals(1000 to "bye", extensions.socket.closed)
        assertEquals(1, audio.stops)
        extensions.extension.onText("""{"type":"transcript","id":"u9","role":"user","text":"还在吗","final":true}""")
        extensions.extension.onClosed(1001, "")
        audio.listener!!.onFrame(byteArrayOf(1), 1, 1f)
        assertTrue(state.lines.isEmpty())
        assertNull(state.error)
        assertEquals(VoiceState.Phase.Ended, state.phase)
        session.interrupt()
        session.setMuted(true)
        assertFalse(state.muted)
    }

    @Test fun stoppedBeforeTheSocketOpenedNothingStarts() {
        session.start()
        session.stop()
        extensions.extension.onOpen()
        extensions.extension.onText(Ready)
        assertTrue(extensions.socket.texts.isEmpty())
        assertNull(audio.rates)
        assertEquals(0, audio.stops)
    }
}
