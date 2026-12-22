package persona.module.voice

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** The extension's frames, captions and the start frame (from the old app's VoiceTest), and the pieces around them. */
class VoiceProtocolTest {
    @Test fun parsesTheExtensionsFrames() {
        assertEquals(VoiceEvent.Ready(16000, 24000), VoiceEvent.parse("""{"type":"ready","input_rate":16000,"output_rate":24000,"voice":null}"""))
        assertEquals(VoiceEvent.Clear(), VoiceEvent.parse("""{"type":"clear"}"""))
        assertEquals(VoiceEvent.Clear(gen = 4L), VoiceEvent.parse("""{"type":"clear","gen":4}"""))
        assertEquals(VoiceEvent.Transcript("u1", true, "你好", false), VoiceEvent.parse("""{"type":"transcript","id":"u1","role":"user","text":"你好","final":false}"""))
        assertEquals(VoiceEvent.Tool("t1", "查知识库", false), VoiceEvent.parse("""{"type":"tool","id":"t1","label":"查知识库","done":false}"""))
        assertEquals(VoiceEvent.Tool("t1", null, true), VoiceEvent.parse("""{"type":"tool","id":"t1","done":true}"""))
        assertEquals(VoiceEvent.Error("boom", true), VoiceEvent.parse("""{"type":"error","message":"boom","fatal":true}"""))
        assertNull(VoiceEvent.parse("""{"type":"something_new"}"""))
        assertNull(VoiceEvent.parse("not json"))
    }

    @Test fun readyRatesAreTheExtensionsButNeverNonsense() {
        assertEquals("Missing rates are the documented defaults", VoiceEvent.Ready(16000, 24000), VoiceEvent.parse("""{"type":"ready"}"""))
        assertEquals(VoiceEvent.Ready(48000, 16000), VoiceEvent.parse("""{"type":"ready","input_rate":48000,"output_rate":16000}"""))
        assertEquals(VoiceEvent.Ready(16000, 24000), VoiceEvent.parse("""{"type":"ready","input_rate":0,"output_rate":-1}"""))
    }

    @Test fun framesWithoutWhatTheyNeedAreSkipped() {
        assertNull("A caption needs its id", VoiceEvent.parse("""{"type":"transcript","role":"user","text":"你好"}"""))
        assertNull("A tool needs its id", VoiceEvent.parse("""{"type":"tool","label":"查日程"}"""))
        assertNull(VoiceEvent.parse("""["ready"]"""))
        assertEquals(VoiceEvent.Transcript("a1", false, "", true), VoiceEvent.parse("""{"type":"transcript","id":"a1","role":"assistant","final":true}"""))
        assertEquals(VoiceEvent.Tool("t2", null, false), VoiceEvent.parse("""{"type":"tool","id":"t2","label":"  "}"""))
        assertEquals("An error without words: the session says something", VoiceEvent.Error(null, false), VoiceEvent.parse("""{"type":"error"}"""))
    }

    @Test fun subtitlesRestateByIdAndAppendNewOnes() {
        var lines = emptyList<Line>()
        lines = lines.with(VoiceEvent.Transcript("u1", true, "今天", false))
        lines = lines.with(VoiceEvent.Transcript("u1", true, "今天有什么会", true))
        lines = lines.with(VoiceEvent.Transcript("a1", false, "我查", false))
        lines = lines.with(VoiceEvent.Transcript("a2", false, "", true)) // an answer cut off before a word: no line
        assertEquals(listOf(Line("u1", true, "今天有什么会", true), Line("a1", false, "我查", false)), lines)
    }

    @Test fun aLineThatEndsEmptyGoesAwayAndOrderStays() {
        var lines = listOf(Line("u1", true, "嗯", false), Line("a1", false, "好的", true))
        lines = lines.with(VoiceEvent.Transcript("u1", true, "", true))
        assertEquals(listOf(Line("a1", false, "好的", true)), lines)
        lines = lines.with(VoiceEvent.Transcript("a1", false, "好的，马上", true))
        assertEquals("Restated in place", listOf(Line("a1", false, "好的，马上", true)), lines)
    }

    @Test fun theStartFrameNamesTheVoiceOnlyWhenChosen() {
        assertEquals("""{"type":"start"}""", startFrame(null))
        assertEquals("""{"type":"start","voice":"zh_x"}""", startFrame("zh_x"))
        assertEquals("""{"type":"start","model":"m1","voice":"zh_x"}""", startFrame("zh_x", "m1"))
        assertEquals("""{"type":"start","model":"m1"}""", startFrame("", "m1"))
        assertEquals("""{"type":"interrupt"}""", InterruptFrame)
    }

    @Test fun theNewestOpenToolIsTheOneSaid() {
        var tools = OpenTools()
        assertNull(tools.current)
        tools = tools.with(VoiceEvent.Tool("kb", "查知识库", false), "处理中")
        tools = tools.with(VoiceEvent.Tool("main", "交给主对话", false), "处理中")
        assertEquals("交给主对话", tools.current)
        tools = tools.with(VoiceEvent.Tool("kb", null, false), "处理中")
        assertEquals("A restated tool keeps its place and its name", "交给主对话", tools.current)
        tools = tools.with(VoiceEvent.Tool("main", null, true), "处理中")
        assertEquals("查知识库", tools.current)
        tools = tools.with(VoiceEvent.Tool("x", null, false), "处理中")
        assertEquals("A tool without a name", "处理中", tools.current)
        tools = tools.with(VoiceEvent.Tool("x", null, true), "处理中").with(VoiceEvent.Tool("kb", null, true), "处理中").with(VoiceEvent.Tool("gone", null, true), "处理中")
        assertNull(tools.current)
    }

    @Test fun theLevelIsTheLoudnessSmoothedForTheOrb() {
        assertEquals(0f, pcmLevel(ShortArray(320), 320), 0f)
        assertEquals(0f, pcmLevel(ShortArray(0), 0), 0f)
        assertEquals(0.5f, pcmLevel(ShortArray(320) { if (it % 2 == 0) 3000 else -3000 }, 320), 0.001f)
        assertEquals("Clipped at full", 1f, pcmLevel(ShortArray(4) { Short.MAX_VALUE }, 4), 0f)
        assertEquals(0.4f, smoothLevel(0f, 1f), 0f)
        assertEquals(0.36f, smoothLevel(0.6f, 0f), 0f)
        var level = 1f
        repeat(20) { level = smoothLevel(level, 0f) }
        assertTrue("Settles at silence", level == 0f)
    }

    @Test fun theModelConfigurationIsTheExtensionsPurpose() {
        // The host opens Settings › Model configuration at this purpose (docs/assistant/model-config.md: extensions are plugin.<id>).
        assertEquals("plugin.voice", voicePurposeId("voice"))
    }

    @Test fun protocol2StartReadyAvatarAndReplyFrames() {
        val p2Start = startFrame(
            voice = "calm",
            model = "live-1",
            protocol = 2,
            target = VoiceTarget("hub", "main-1"),
            avatar = VoiceAvatarOffer(),
        )
        assertEquals(
            """{"type":"start","protocol":2,"target":{"machine_id":"hub","session_id":"main-1"},"avatar":{"video":["h264"],"audio":["opus"]},"model":"live-1","voice":"calm"}""",
            p2Start,
        )
        assertEquals("""{"type":"avatar_view","on":true}""", avatarViewFrame(true))
        assertEquals("""{"type":"avatar_view","on":false}""", avatarViewFrame(false))

        val ready = VoiceEvent.parse(
            """{"type":"ready","protocol":2,"features":["target","avatar","reply"],"input_rate":16000,"output_rate":24000,""" +
                """"avatar":{"state":"starting","token":"0123456789abcdef0123456789abcdef","poster":"abcdef0123456789","video":{"width":448,"height":768}}}""",
        ) as VoiceEvent.Ready
        assertEquals(2, ready.protocol)
        assertEquals(setOf("target", "avatar", "reply"), ready.features)
        assertEquals(
            VoiceAvatarReady(
                state = VoiceAvatarState.Starting,
                token = "0123456789abcdef0123456789abcdef",
                poster = "abcdef0123456789",
                video = VoiceAvatarVideoSize(448, 768),
            ),
            ready.avatar,
        )

        val live = VoiceEvent.parse(
            """{"type":"avatar","state":"live","poster":"1111222233334444","video":{"width":512,"height":512}}""",
        ) as VoiceEvent.Avatar
        assertEquals(VoiceAvatarState.Live, live.status.state)
        assertEquals("1111222233334444", live.status.poster)
        assertEquals(VoiceAvatarVideoSize(512, 512), live.status.video)

        val off = VoiceEvent.parse("""{"type":"avatar","state":"off","reason":"lost"}""") as VoiceEvent.Avatar
        assertEquals(VoiceAvatarState.Off, off.status.state)
        assertEquals("lost", off.status.reason)
        assertNull(off.status.poster)

        assertEquals(VoiceEvent.Reply(started = true), VoiceEvent.parse("""{"type":"reply","state":"start"}"""))
        assertEquals(VoiceEvent.Reply(started = false), VoiceEvent.parse("""{"type":"reply","state":"end"}"""))
        // playout (#33179): the reply's id, a positive whole number or none
        assertEquals(VoiceEvent.Reply(started = true, id = 7), VoiceEvent.parse("""{"type":"reply","state":"start","id":7}"""))
        assertEquals(VoiceEvent.Reply(started = false, id = 7), VoiceEvent.parse("""{"type":"reply","state":"end","id":7}"""))
        assertEquals(VoiceEvent.Reply(started = true), VoiceEvent.parse("""{"type":"reply","state":"start","id":0}"""))
        assertEquals(VoiceEvent.Reply(started = true), VoiceEvent.parse("""{"type":"reply","state":"start","id":"7"}"""))
        assertEquals(VoiceEvent.Reply(started = true), VoiceEvent.parse("""{"type":"reply","state":"start","id":1.5}"""))
        assertEquals("""{"type":"playout","reply_id":3,"played_ms":2140}""", playoutFrame(3, 2140))

        // Late user caption with `before` places itself before the named assistant line.
        var lines = listOf(Line("a1", false, "Sure", false))
        lines = lines.with(VoiceEvent.Transcript("u1", true, "First option", true, before = "a1"))
        assertEquals(listOf("u1", "a1"), lines.map { it.id })
    }

    /** What the speaker played of a reply, for the extension's `playout` (#33179). */
    @Test fun thePlayoutReportSaysWhatWasHeardOfTheReply() {
        val report = VoicePlayoutReport()
        assertNull("no reply yet", report.report(0.0))
        report.begin(4)
        report.add(0.5)
        report.add(0.5)
        assertEquals(playoutFrame(4, 400), report.report(0.6))
        assertNull("nothing moved", report.report(0.6))
        assertEquals(playoutFrame(4, 400), report.report(0.6, force = true))
        assertEquals(playoutFrame(4, 1000), report.report(0.0))
        // The reply before it still playing: none of this one heard yet.
        report.begin(5)
        report.add(1.0)
        assertEquals(playoutFrame(5, 0), report.report(1.5))
        report.reset()
        assertNull(report.report(0.0, force = true))
        report.begin(null)
        report.add(1.0)
        assertFalse(report.active)
        assertNull(report.report(0.0, force = true))
    }

    @Test fun echoCancellationIsSaidOnlyOnceKnown() {
        assertEquals("""{"type":"start","voice":"v"}""", startFrame("v"))
        assertEquals("""{"type":"start","voice":"v","echo_cancellation":true}""", startFrame("v", echoCancellation = true))
        assertEquals("""{"type":"start","echo_cancellation":false}""", startFrame(null, echoCancellation = false))
        assertEquals("""{"type":"audio_capabilities","echo_cancellation":true}""", audioCapabilitiesFrame(true))
        assertEquals("""{"type":"audio_capabilities","echo_cancellation":false}""", audioCapabilitiesFrame(false))
    }

    @Test fun aReconnectHandsBackTheCallsCaptionsOnProtocol2Only() {
        val lines = listOf(Line("u1", true, "几点开会", true), Line("a0", false, "", false), Line("a1", false, "三点", false))
        val target = VoiceTarget("m", "s")
        assertEquals(
            """{"type":"start","protocol":2,"target":{"machine_id":"m","session_id":"s"},""" +
                """"history":[{"role":"user","text":"几点开会"},{"role":"assistant","text":"三点"}],"echo_cancellation":true}""",
            startFrame(null, protocol = 2, target = target, echoCancellation = true, history = lines),
        )
        assertEquals("Protocol 1 has no history", """{"type":"start"}""", startFrame(null, history = lines))
        val many = (1..50).map { Line("u$it", true, "第${it}句", true) }
        val frame = startFrame(null, protocol = 2, target = target, history = many)
        assertTrue("At most the last 40 lines", frame.contains("第11句") && !frame.contains("第10句\""))
        assertEquals(HistoryLines, Regex("\"role\"").findAll(frame).count())
    }

    @Test fun theEchoCancellerCountsOnlyWhenItSaysItIsOn() {
        assertNull("None offered: not known", echoCancellerState(available = false, enabled = null))
        assertEquals(true, echoCancellerState(available = true, enabled = true))
        assertEquals(false, echoCancellerState(available = true, enabled = false))
        assertEquals("Offered but not created or readable", false, echoCancellerState(available = true, enabled = null))
    }
}
