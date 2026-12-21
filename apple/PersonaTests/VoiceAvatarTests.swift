import AVFoundation
import CoreMedia
import Foundation
import Testing
import VideoToolbox
@testable import Persona

/// The voice avatar on the app's side (#29298, docs/assistant/voice.md 5.13): its frames, the H.264 and Opus
/// it decodes (synthetic media made here, no recording), the playout clock its pictures follow, the schedule that picks
/// them, when its video comes and goes, and a call with and without it.
@MainActor
struct VoiceAvatarTests {
    // MARK: Frames

    @Test func startOffersTheAvatarOnlyWhenAsked() throws {
        let plain = try #require(object(VoiceMessage.start(VoiceStart(protocolVersion: 2))))
        #expect(plain["avatar"] == nil, "nothing new for every other call")
        let offered = try #require(object(VoiceMessage.start(VoiceStart(protocolVersion: 2, avatar: VoiceAvatarOffer()))))
        #expect(offered["avatar"] as? [String: [String]] == ["video": ["h264"], "audio": ["opus"]])
    }

    @Test func readyCarriesTheAvatarsStateAndToken() {
        guard case .ready(let r)? = VoiceFrame.parse(#"{"type":"ready","protocol":2,"features":["target","avatar"],"avatar":{"state":"starting","token":"0123456789abcdef0123456789abcdef"}}"#) else {
            Issue.record("not ready")
            return
        }
        #expect(r.features.contains("avatar"))
        #expect(r.avatar == VoiceAvatarReady(state: .starting, token: "0123456789abcdef0123456789abcdef"))
        guard case .ready(let old)? = VoiceFrame.parse(#"{"type":"ready","protocol":2,"avatar":{"state":"live"}}"#) else { return }
        #expect(old.avatar == nil, "no token, no video socket")
        guard case .ready(let failed)? = VoiceFrame.parse(#"{"type":"ready","protocol":2,"features":["avatar"],"avatar":{"state":"off","reason":"create_failed","token":"0123456789abcdef0123456789abcdef"}}"#) else { return }
        #expect(failed.avatar == VoiceAvatarReady(state: .off, reason: "create_failed", token: "0123456789abcdef0123456789abcdef"))
    }

    @Test func avatarAndClearFrames() {
        #expect(VoiceFrame.parse(#"{"type":"avatar","state":"live"}"#) == .avatar(VoiceAvatarStatus(state: .live, reason: nil)))
        #expect(VoiceFrame.parse(#"{"type":"avatar","state":"off","reason":"create timed out"}"#)
            == .avatar(VoiceAvatarStatus(state: .off, reason: "create timed out")))
        #expect(VoiceFrame.parse(#"{"type":"avatar","state":"sleeping","reason":""}"#)
            == .avatar(VoiceAvatarStatus(state: .other("sleeping"), reason: nil)))
        #expect(VoiceFrame.parse(#"{"type":"clear"}"#) == .clear(generation: nil), "an extension without the avatar")
        #expect(VoiceFrame.parse(#"{"type":"clear","gen":7}"#) == .clear(generation: 7))
        #expect(VoiceFrame.parse(#"{"type":"clear","gen":-1}"#) == .clear(generation: nil))
        #expect(VoiceFrame.parse(#"{"type":"clear","gen":1.5}"#) == .clear(generation: nil))
        #expect(VoiceMessage.avatarView(true) == #"{"on":true,"type":"avatar_view"}"#)
        #expect(object(VoiceMessage.avatarView(false))?["on"] as? Bool == false)
    }

    @Test func binaryFramesOnTheCallsSocket() {
        let pcm = Data([1, 2, 3, 4])
        #expect(VoiceAvatarWire.audio(Data([0x01]) + pcm) == .pcm(pcm))
        let packet = VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 0x0102_0304, micros: 0x0000_0001_0000_0002), data: Data([0x78, 9]))
        let frame = VoiceAvatarWire.opusFrame(packet)
        #expect(frame.count == VoiceAvatarWire.audioHeaderSize + 2)
        #expect([UInt8](frame.prefix(13)) == [0x02, 1, 2, 3, 4, 0, 0, 0, 1, 0, 0, 0, 2], "kind, gen and pts big-endian")
        #expect(VoiceAvatarWire.audio(frame) == .opus(packet))
        #expect(VoiceAvatarWire.audio(frame.prefix(13)) == .unknown, "a header without a packet")
        #expect(VoiceAvatarWire.audio(Data([0x7F, 1, 2])) == .unknown, "a kind this app does not know")
        #expect(VoiceAvatarWire.audio(Data([0x00, 1, 2])) == .unknown, "reserved")
        #expect(VoiceAvatarWire.audio(Data([0x11]) + frame.dropFirst()) == .unknown, "video has no place on /ws")
        #expect(VoiceAvatarWire.audio(Data()) == .unknown)
        // A slice that does not start at index 0 reads the same.
        let sliced = (Data([0xEE]) + frame).dropFirst()
        #expect(VoiceAvatarWire.audio(sliced) == .opus(packet))
    }

    @Test func videoFramesOnTheAvatarsSocket() {
        let unit = VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 3, micros: 1_234_567), keyframe: true,
                                         annexB: Data([0, 0, 0, 1, 0x65, 1]))
        let frame = VoiceAvatarWire.videoFrame(unit)
        #expect(frame.count == VoiceAvatarWire.videoHeaderSize + 6)
        #expect(frame[0] == 0x11 && frame[1] == 0x01)
        #expect(VoiceAvatarWire.video(frame) == unit)
        var delta = frame
        delta[1] = 0
        #expect(VoiceAvatarWire.video(delta)?.keyframe == false)
        #expect(VoiceAvatarWire.video(frame.prefix(14)) == nil)
        #expect(VoiceAvatarWire.video(VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: unit.stamp, data: Data([1])))) == nil)
    }

    @Test func annexBUnits() {
        let sps = Data([0x67, 0x42, 0xC0, 0x1E]), pps = Data([0x68, 0xCE, 0x3C, 0x80]), idr = Data([0x65, 0x88, 0x84, 0x00, 0x21])
        // A 4-byte start code, a 3-byte one, a delimiter, and a zero inside a unit that is not a start code.
        let long = Data([0, 0, 0, 1]), short = Data([0, 0, 1])
        var annexB = long + Data([0x09, 0xF0])
        annexB += long + sps
        annexB += short + pps
        annexB += long + idr
        let units = VoiceH264.units(annexB)
        #expect(units == [Data([0x09, 0xF0]), sps, pps, idr])
        #expect(VoiceH264.parameterSets(units).map { [$0.sps, $0.pps] } == [sps, pps])
        #expect(VoiceH264.hasIDR(units))
        #expect(!VoiceH264.hasIDR([Data([0x41, 0x9A])]))
        #expect(VoiceH264.parameterSets([sps]) == nil)
        let avcc = VoiceH264.avcc(units)
        #expect(avcc == Data([0, 0, 0, 5]) + idr, "only the picture's units, each after its length")
        #expect(VoiceH264.units(Data([1, 2, 3])).isEmpty)
    }

    // MARK: Opus

    @Test func opusDecodesIntoTheOutputRateAndTellsItsPauses() throws {
        let packets = try Synthetic.opus(seconds: 0.2)
        #expect(packets.count == 10)
        let decoder = VoiceOpusDecoder(outputRate: 24000)
        var at: Int64 = 1_000_000
        var pieces: [VoiceOpusDecoder.Piece] = []
        for packet in packets.prefix(5) {
            if let piece = decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 2, micros: at), data: packet)) {
                pieces.append(piece)
            }
            at += 20000
        }
        #expect(pieces.count == 5)
        #expect(pieces.allSatisfy { $0.stamp.generation == 2 && $0.pause == 0 }, "back to back: no pause")
        let decoded = pieces.map(\.pcm.count).reduce(0, +) / 2
        #expect(decoded > 2000 && decoded <= 2400, "about 100 ms at 24 kHz: \(decoded)")
        // 200 ms with no packets inside the reply (DTX): the pause goes with the packet after it, for the player to
        // schedule what of it is still ahead (`aPauseKeepsTheRepliesLead`); no silence is made here.
        let end = pieces.last!.stamp.advanced(by: pieces.last!.seconds)
        let after = try #require(decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 2, micros: end.micros + 200_000), data: packets[5])))
        #expect(abs(after.pause - 0.2) < 0.001)
        #expect(after.stamp.micros == end.micros + 200_000)
        #expect(after.pcm.contains { $0 != 0 }, "the packet's own sound, no silence before it")
        // Another reply: no pause. Inside one, a hole of any length is a pause (its times only grow).
        #expect(decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 9_000_000), data: packets[6]))?.pause == 0)
        let long = try #require(decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 12_000_000), data: packets[7])))
        #expect(long.pause > 2.9 && long.pause < 3, "a 3 s pause is a pause: \(long.pause)")
        decoder.reset()
        #expect(decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 12_500_000), data: packets[8]))?.pause == 0)
        #expect(decoder.decode(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 13_000_000), data: Data())) == nil,
                "an empty packet")
    }

    /// A pause in the avatar's reply (Opus DTX) plays at its time: the words after a 500 ms pause, and after a 2.5 s one,
    /// are heard the reply's lead after they come, as at its start, not the pause later; neither is a stall nor raises
    /// the lead (for this call or, through `VoiceLeadMemory`, the next). The player here runs in real time from its first
    /// piece and the packets come at their times, 20 ms each; what to schedule for a pause is `VoicePlayout.pause`, as
    /// `PhoneVoiceAudio.schedulePause` asks it.
    @Test func aPauseKeepsTheRepliesLead() throws {
        struct Piece { var ms: Int; var seconds: TimeInterval }
        var playout = VoicePlayout<Piece>(rate: 24000)
        var clock = VoicePlayerClock()
        var startedAt: TimeInterval?
        var late: [Int: TimeInterval] = [:] // a packet's time (ms) → how long after it came it is heard
        func rendered(_ now: TimeInterval) -> TimeInterval? { startedAt.map { now - $0 } }
        func put(_ piece: Piece, at now: TimeInterval) {
            let began = startedAt ?? now
            startedAt = began
            let start = max(clock.end ?? 0, rendered(now) ?? 0)
            clock.scheduled(piece.seconds, rendered: rendered(now))
            late[piece.ms] = began + start - Double(piece.ms) / 1000
        }
        playout.replyBegan()
        let times = Array(stride(from: 0, to: 1000, by: 20)) + Array(stride(from: 1500, to: 2000, by: 20))
            + Array(stride(from: 4500, to: 5000, by: 20))
        var end: Int?
        for ms in times {
            let now = Double(ms) / 1000
            let gap = end.map { Double(ms - $0) / 1000 } ?? 0
            if gap > VoiceOpusDecoder.gapTolerance {
                let (silence, held) = playout.pause(gap, left: clock.left(rendered: rendered(now)), at: now)
                let piece = Piece(ms: ms - Int((silence * 1000).rounded()), seconds: silence)
                if held {
                    for ready in playout.add(piece, frames: Int(silence * 24000), left: nil, at: now) { put(ready, at: now) }
                } else if silence > 0 {
                    put(piece, at: now)
                }
            }
            for ready in playout.add(Piece(ms: ms, seconds: 0.02), frames: 480, left: clock.left(rendered: rendered(now)), at: now) {
                put(ready, at: now)
            }
            end = ms + 20
        }
        let lead = try #require(late[0])
        #expect(lead > 0.15 && lead < 0.25, "the reply's lead: \(lead) s")
        for ms in [1500, 1980, 4500, 4980] {
            let heard = try #require(late[ms])
            #expect(abs(heard - lead) < 0.005, "at \(ms) ms, after a pause: \(heard) s late, the reply's lead \(lead) s")
        }
        #expect(playout.stalls == 0, "a pause, even of 2.5 s, is no stall")
        #expect(playout.leadNow == VoicePlayout<Piece>.lead, "nor raises the lead")
        #expect(playout.lead.level == 0, "nor what the next call starts from")
        // Without it (all of a pause as silence) the words after the first were 300 ms later still.
        #expect(abs(VoicePlayerClock.pauseAhead(0.5, left: -0.32) - 0.18) < 1e-9)
        #expect(VoicePlayerClock.pauseAhead(0.1, left: 0.12) == 0.1, "a pause the player still had the lead for: all of it")
        #expect(VoicePlayerClock.pauseAhead(0.5, left: -0.7) == 0, "a pause the player waited out: none")
        #expect(VoicePlayerClock.pauseAhead(0.5, left: nil) == 0)
    }

    // MARK: The playout clock

    @Test func thePlayheadReadsTheTimedBuffers() {
        var clock = VoicePlayerClock()
        clock.scheduled(0.1, rendered: nil)  // a cue: untimed
        clock.scheduled(0.02, rendered: 0.0, stamp: VoiceMediaStamp(generation: 4, micros: 500_000))
        clock.scheduled(0.02, rendered: 0.01, stamp: VoiceMediaStamp(generation: 4, micros: 520_000))
        #expect(clock.playhead(heard: 0.05) == nil, "the cue plays first")
        #expect(clock.playhead(heard: 0.105) == VoiceMediaStamp(generation: 4, micros: 505_000))
        #expect(clock.playhead(heard: 0.13) == VoiceMediaStamp(generation: 4, micros: 530_000))
        #expect(clock.playhead(heard: 0.2) == nil, "played out")
        // Long after: what played out is forgotten as new buffers come.
        clock.scheduled(0.02, rendered: 5, stamp: VoiceMediaStamp(generation: 5, micros: 0))
        #expect(clock.marks.count == 1)
        #expect(clock.playhead(heard: 5.01) == VoiceMediaStamp(generation: 5, micros: 10000))
        clock.restart()
        #expect(clock.marks.isEmpty && clock.playhead(heard: 5.01) == nil)
    }

    // MARK: The schedule

    private func stamp(_ generation: UInt32, _ ms: Int64) -> VoiceMediaStamp { VoiceMediaStamp(generation: generation, micros: ms * 1000) }

    @Test func picturesFollowTheVoice() {
        var s = VoiceAvatarSchedule<Int>()
        for (i, ms) in [960, 1000, 1040, 1080, 1120].enumerated() { s.add(stamp(1, Int64(ms)), i) }
        // The voice is at 1065 ms: 960 is more than 100 ms late, 1000 is passed over for 1040, the rest wait.
        var d = s.next(voice: stamp(1, 1065), at: 10)
        #expect(d.show?.picture == 2)
        #expect(d.dropped == 2)
        #expect(d.clock == .voice(stamp(1, 1065)))
        d = s.next(voice: stamp(1, 1070), at: 10.005)
        #expect(d.show == nil, "1080 is still early")
        d = s.next(voice: stamp(1, 1085), at: 10.04)
        #expect(d.show?.picture == 3)
        // A picture that comes more than 100 ms behind the voice never shows.
        s.add(stamp(1, 900), 9)
        d = s.next(voice: stamp(1, 1121), at: 10.08)
        #expect(d.show?.picture == 4)
        #expect(d.dropped == 1)
        #expect(s.queue.isEmpty)
    }

    @Test func idlePicturesShowAsTheyCome() {
        var s = VoiceAvatarSchedule<Int>()
        let empty = s.next(voice: nil, at: 0)
        #expect(empty.clock == .none)
        s.add(stamp(0, 1000), 0)
        // The idle clock starts `idleLag` behind the newest picture: it waits that long.
        var d = s.next(voice: nil, at: 50)
        #expect(d.show == nil)
        #expect(d.clock == .idle(880_000))
        d = s.next(voice: nil, at: 50.13)
        #expect(d.show?.picture == 0)
        // It runs at real time; a burst after a gap that leaves it more than 300 ms behind makes it catch up.
        for (i, ms) in [1040, 1080, 1500, 1540].enumerated() { s.add(stamp(0, Int64(ms)), i + 1) }
        d = s.next(voice: nil, at: 50.17)
        #expect(d.clock == .idle(1_420_000))
        #expect(d.show == nil && d.dropped == 2, "1040 and 1080 were too late after the jump")
        d = s.next(voice: nil, at: 50.25)
        #expect(d.show?.picture == 3)
    }

    @Test func aRepliesPicturesWaitForItsVoice() {
        var s = VoiceAvatarSchedule<Int>()
        s.add(stamp(0, 900), 0)
        _ = s.next(voice: nil, at: 0)
        // The reply's voice came (the jitter buffer gathers it) with its pictures: the idle clock stops short of it.
        s.voiceArrived(stamp(2, 1000), at: 0.05)
        s.add(stamp(2, 1000), 1)
        s.add(stamp(2, 1040), 2)
        var d = s.next(voice: nil, at: 0.5)
        #expect(d.show?.picture == 0)
        d = s.next(voice: nil, at: 0.7)
        #expect(d.show == nil, "never before its voice is heard")
        d = s.next(voice: stamp(2, 1041), at: 0.75)
        #expect(d.show?.picture == 2)
        #expect(s.awaiting == nil)
        // The rest of the reply's voice holds nothing: it is heard as it comes.
        s.voiceArrived(stamp(2, 1100), at: 0.8)
        #expect(s.awaiting == nil)
        // A voice that never plays (on hold) holds its pictures at most `holdAtMost`.
        s.voiceArrived(stamp(3, 5000), at: 1)
        s.add(stamp(3, 5000), 3)
        let held = s.next(voice: nil, at: 2)
        #expect(held.show == nil)
        let released = s.next(voice: nil, at: 3.2)
        #expect(released.show?.picture == 3)
    }

    @Test func aClearDropsTheCutReplyAndKeepsIdle() {
        var s = VoiceAvatarSchedule<Int>()
        s.add(stamp(5, 1000), 0)
        s.add(stamp(5, 1040), 1)
        s.add(stamp(0, 1080), 2)
        s.clear(generation: 5)
        #expect(s.queue.map(\.picture) == [2], "only idle stays")
        let late = s.add(stamp(5, 1120), 3), older = s.add(stamp(4, 1120), 3)
        #expect(!late, "the cut reply's pictures still on their way")
        #expect(!older, "and older ones")
        let idle = s.add(stamp(0, 1160), 4), next = s.add(stamp(6, 1200), 5)
        #expect(idle)
        #expect(next, "the next reply")
        // An extension that does not say the generation: the newest seen is cut.
        s.clear(generation: nil)
        #expect(s.cut == 6)
        let cutToo = s.add(stamp(6, 1240), 6)
        #expect(!cutToo)
        s.reset()
        #expect(s.queue.isEmpty && s.cut == 6, "what a clear cut stays cut")
    }

    /// The pictures kept waiting are bounded in time (the voice's longest lead and a little more): a reply whose voice a
    /// raised lead holds 3.5 s back still has its first pictures when that voice plays. A fast avatar's are bounded in
    /// number too, so its decoded buffers stay few.
    @Test func picturesWaitAsLongAsTheVoiceCanBeHeldBack() {
        var s = VoiceAvatarSchedule<Int>()
        for i in 0..<100 { s.add(stamp(1, Int64(i) * 40), i) }
        #expect(s.queue.count == 100, "3.96 s of a 25 fps reply: all kept")
        #expect(s.next(voice: stamp(1, 0), at: 0).show?.picture == 0, "its first picture shows with its voice")
        for i in 100..<130 { s.add(stamp(1, Int64(i) * 40), i) }
        let span = (s.queue.last?.stamp.micros ?? 0) - (s.queue.first?.stamp.micros ?? 0)
        #expect(span <= Int64(VoiceAvatarSchedule<Int>.aheadMost * 1_000_000), "past the bound the oldest go")
        #expect(s.queue.last?.picture == 129)
        // A 60 fps avatar: no more than `picturesMost` decoded pictures wait, the newest kept.
        var fast = VoiceAvatarSchedule<Int>()
        for i in 0..<240 { fast.add(stamp(1, Int64(i) * 1000 / 60), i) }
        #expect(fast.queue.count == VoiceAvatarSchedule<Int>.picturesMost)
        #expect(fast.queue.last?.picture == 239)
    }

    // MARK: When the video comes

    private func liveAvatarCall(_ rig: VoiceRig, features: String = #","avatar""#) async -> (VoiceConversation, FakeVoiceSocket) {
        let call = rig.call(surface: .call)
        await call.begin()
        let socket = rig.socket!
        let avatar = features.isEmpty ? "" : #","avatar":{"state":"starting","token":"\#(Self.token)"}"#
        socket.deliver(#"{"type":"ready","protocol":2,"features":["target"\#(features)],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"}\#(avatar)}"#)
        return (call, socket)
    }

    @Test func anOlderHubIsACallAsBefore() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig, features: "")
        #expect(try #require(socket.start)["avatar"] != nil, "offered")
        let avatar = try #require(call.avatar)
        #expect(!avatar.negotiated)
        avatar.setSeen(true)
        #expect(rig.sockets.count == 1, "no video socket")
        #expect(!socket.texts.contains { $0.contains("avatar_view") })
        // Binary frames are the extension's PCM, as they always were: a first byte of 1 is audio, not a kind.
        let pcm = Data([0x01, 0x00, 0x02, 0x00])
        socket.deliver(data: pcm)
        #expect(rig.audio.played == [pcm])
        #expect(rig.audio.stamped.isEmpty)
        call.end(.user)
    }

    @Test func otherCallsDoNotOfferIt() async throws {
        let rig = VoiceRig()
        let call = rig.call(surface: .phone)
        await call.begin()
        #expect(call.avatar == nil)
        #expect(try #require(rig.socket?.start)["avatar"] == nil)
        call.end(.user)
    }

    @Test func theVideoComesOnlyWhileSeen() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        #expect(avatar.negotiated && avatar.enabled)
        #expect(rig.sockets.count == 1, "nothing before the screen shows it")
        avatar.setSeen(true)
        #expect(socket.texts.last == VoiceMessage.avatarView(true))
        #expect(rig.sockets.count == 2)
        let video = try #require(rig.socket)
        #expect(video.request.url?.absoluteString == "wss://fake.invalid/api/v1/extensions/voice/avatar/ws?call=\(Self.token)")
        #expect(video.request.value(forHTTPHeaderField: "Authorization") == "Bearer t")
        #expect(avatar.runs)
        avatar.setSeen(false)
        #expect(socket.texts.last == VoiceMessage.avatarView(false))
        #expect(video.closed)
        #expect(!avatar.runs)
        // The switch off: seen again, nothing comes; on: it does, and the choice is kept for the next call.
        avatar.setDisplayMode(.voice)
        avatar.setSeen(true)
        #expect(rig.sockets.count == 2)
        #expect(views(socket) == [true, false], "on once seen after ready (no off before it), off: nothing for the switch")
        #expect(VoiceAvatarPreference.mode(rig.avatarDefaults, pad: false) == .voice)
        avatar.setDisplayMode(.full)
        #expect(rig.sockets.count == 3)
        #expect(VoiceAvatarPreference.mode(rig.avatarDefaults, pad: false) == .full)
        // The extension's avatar went off: the video goes; back, it comes again.
        socket.deliver(#"{"type":"avatar","state":"off","reason":"no frames"}"#)
        #expect(rig.socket?.closed == true)
        #expect(socket.texts.last == VoiceMessage.avatarView(false))
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        #expect(rig.sockets.count == 4)
        // The call's connection drops: the video goes with it; the next ready says again.
        socket.drop()
        #expect(rig.sockets[3].closed)
        #expect(!avatar.runs)
        call.end(.user)
    }

    @Test func anEndedTokenIsNotTriedAgain() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        rig.socket?.drop(status: 404)
        avatar.setSeen(false)
        avatar.setSeen(true)
        #expect(rig.sockets.count == 2, "the hub no longer knows the token")
        // The next connection's ready gives a new one.
        socket.drop()
        await rig.advance(1, sleepers: 2)
        await rig.waitUntil { rig.sockets.count == 3 }
        rig.socket?.deliver(#"{"type":"ready","protocol":2,"features":["avatar"],"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"live","token":"fedcba9876543210fedcba9876543210"}}"#)
        #expect(rig.socket?.request.url?.query == "call=fedcba9876543210fedcba9876543210", "`call`: a hub keeps `token` for its own auth")
        #expect(avatar.state == .live)
        call.end(.user)
    }

    @Test func aDroppedVideoSocketIsOpenedAgain() async throws {
        let rig = VoiceRig()
        let (call, _) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        rig.socket?.drop()
        #expect(!avatar.open)
        await rig.advance(1, sleepers: 2)  // the call's idle check and the retry
        #expect(rig.sockets.count == 3)
        #expect(avatar.open)
        call.end(.user)
        #expect(rig.socket?.closed == true)
    }

    // MARK: What the call says once it is ready

    /// A call with the avatar whose screen and switch are as given before its connection is ready, then that `ready`.
    private func avatarCall(_ rig: VoiceRig, seen: Bool, enabled: Bool) async throws -> (VoiceConversation, VoiceAvatar, FakeVoiceSocket) {
        VoiceAvatarPreference.set(enabled ? .full : .voice, rig.avatarDefaults)
        let call = rig.call(surface: .call)
        let avatar = try #require(call.avatar)
        avatar.setSeen(seen)
        await call.begin()
        let socket = try #require(rig.socket)
        #expect(views(socket).isEmpty, "nothing before ready")
        socket.deliver(Self.avatarReady)
        return (call, avatar, socket)
    }

    /// The `avatar_view`s the call's socket carried, oldest first.
    private func views(_ socket: FakeVoiceSocket) -> [Bool] {
        socket.frames.filter { $0["type"] as? String == "avatar_view" }.compactMap { $0["on"] as? Bool }
    }

    /// Show Avatar off, the screen seen or not: the hub hears `off` as soon as the call is ready, as from the web, so its
    /// replies need not go through the avatar (docs/assistant/voice.md 5.13 "Shown or not"). The switch is known at
    /// `ready`: nothing waits for the screen. No video socket opens.
    @Test(arguments: [true, false])
    func showAvatarOffSaysOffAtReady(seen: Bool) async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: seen, enabled: false)
        #expect(avatar.negotiated && !avatar.wanted)
        #expect(views(socket) == [false])
        #expect(rig.sockets.count == 1, "no video socket")
        call.end(.user)
    }

    /// Not seen (the call page hidden or minimised, the app in the background; the screen folds Reduce Motion and Low
    /// Power Mode into it): `off`, once the screen had `screenWait` to say it is seen.
    @Test func aCallNotSeenSaysOffOnceTheScreenHadItsChance() async throws {
        #expect(VoiceAvatar.screenWait == .seconds(1))
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: false, enabled: true)
        #expect(avatar.negotiated && !avatar.wanted)
        #expect(views(socket).isEmpty, "the screen may not have said yet")
        await rig.advance(1, sleepers: 2)  // the call's idle check and the wait for the screen
        #expect(views(socket) == [false])
        #expect(rig.sockets.count == 1, "no video socket")
        call.end(.user)
    }

    /// Shown from the start, the screen having said so before `ready`: `on` at once, and the video comes.
    @Test func aCallShownFromTheStartSaysOnOnceReady() async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: true, enabled: true)
        #expect(views(socket) == [true])
        #expect(rig.sockets.count == 2)
        #expect(avatar.runs)
        call.end(.user)
    }

    /// A shown call whose screen says so only after `ready` (the screen's own callback; its first word is `false`
    /// until the page appeared): `on`, never `off` then `on`.
    @Test func aShownCallWhoseScreenSpeaksAfterReadySaysOnOnly() async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: false, enabled: true)
        #expect(views(socket).isEmpty)
        avatar.setSeen(false)  // the screen's first word, before its page appeared
        avatar.setSeen(true)
        #expect(views(socket) == [true])
        #expect(rig.sockets.count == 2, "the video socket opens")
        #expect(avatar.runs)
        await rig.advance(2, sleepers: 1)  // well past the wait for the screen: only the call's idle check sleeps
        #expect(views(socket) == [true], "never off then on")
        call.end(.user)
    }

    /// Said once per change: what changes nothing of the view (the avatar's own states, a screen or switch already as it
    /// is, the switch while the screen is not seen) sends nothing again.
    @Test func theSameViewIsNotSaidTwice() async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: true, enabled: false)
        #expect(views(socket) == [false])
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        socket.deliver(#"{"type":"avatar","state":"starting"}"#)
        avatar.setDisplayMode(.voice)
        avatar.setSeen(false)
        avatar.setDisplayMode(.full)
        #expect(views(socket) == [false])
        avatar.setSeen(true)
        #expect(views(socket) == [false, true])
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        avatar.setSeen(true)
        avatar.setDisplayMode(.full)
        #expect(views(socket) == [false, true])
        call.end(.user)
    }

    /// The first `off` locks nothing out: the hub says `starting` for an avatar the app hides, never `off`, and once the
    /// owner shows it mid-call the app says `on` and asks for the video.
    @Test func hiddenThenShownMidCallStillAsksForTheVideo() async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: true, enabled: false)
        #expect(views(socket) == [false])
        socket.deliver(#"{"type":"avatar","state":"starting"}"#)
        #expect(avatar.state == .starting)
        #expect(rig.sockets.count == 1)
        avatar.setDisplayMode(.full)
        #expect(views(socket) == [false, true])
        #expect(rig.sockets.count == 2, "the video socket opens")
        let video = try #require(rig.socket)
        #expect(video.request.url?.query == "call=\(Self.token)")
        #expect(avatar.runs)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        #expect(avatar.state == .live && avatar.runs)
        call.end(.user)
    }

    /// A new connection is a new conversation at the extension: hidden still, it hears `off` again after its own `ready`.
    @Test func aNewConnectionHearsTheViewAgain() async throws {
        let rig = VoiceRig()
        let (call, avatar, socket) = try await avatarCall(rig, seen: true, enabled: true)
        avatar.setSeen(false)
        #expect(views(socket) == [true, false])
        socket.drop()
        await rig.advance(1, sleepers: 2)  // the call's idle check and the reconnect's wait
        await rig.waitUntil { rig.sockets.count == 3 }
        let next = try #require(rig.socket)
        #expect(views(next).isEmpty, "nothing before ready")
        next.deliver(Self.avatarReady)
        await rig.advance(1, sleepers: 2)  // the call's idle check and the wait for the screen
        #expect(views(next) == [false])
        #expect(rig.sockets.count == 3, "no video socket")
        call.end(.user)
    }

    @Test func theAvatarsVoicePlaysWithItsTimes() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let packets = try Synthetic.opus(seconds: 0.06)
        for (i, packet) in packets.enumerated() {
            socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: Int64(i) * 20000), data: packet)))
        }
        #expect(rig.audio.stamped.map(\.stamp) == [0, 20000, 40000].map { VoiceMediaStamp(generation: 1, micros: $0) })
        #expect(rig.audio.stamped.allSatisfy { !$0.pcm.isEmpty })
        // The extension's own PCM (its TTS while the avatar is down) still plays, without its kind byte.
        socket.deliver(data: Data([0x01, 0x05, 0x00]))
        #expect(rig.audio.played.last == Data([0x05, 0x00]))
        // A clear cuts the voice and the pictures together.
        let clears = rig.audio.clears
        socket.deliver(#"{"type":"clear","gen":1}"#)
        #expect(rig.audio.clears == clears + 1)
        #expect(call.avatar?.schedule.cut == 1)
        // Interrupt Voice cuts the reply playing here and now, before the extension's clear comes.
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 2_000_000), data: packets[2])))
        call.interruptSpeech()
        #expect(call.avatar?.cut == 3)
        #expect(socket.texts.last == VoiceMessage.interrupt)
        // Its voice still coming after the clear is dropped; the next reply's plays.
        let played = rig.audio.stamped.count
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 60000), data: packets[0])))
        #expect(rig.audio.stamped.count == played)
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 4, micros: 900_000), data: packets[1])))
        #expect(rig.audio.stamped.last?.stamp == VoiceMediaStamp(generation: 4, micros: 900_000))
        call.end(.user)
    }

    @Test func picturesShowByTheVoiceAndGiveWay() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        let video = try #require(rig.socket)
        let decoder = try #require(rig.decoders.last)
        // Every picture is decoded, in order.
        let unit = VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: 0), keyframe: true, annexB: Data([0, 0, 0, 1, 0x65, 1]))
        video.deliver(data: VoiceAvatarWire.videoFrame(unit))
        #expect(decoder.units == [unit])
        // Before the first picture the assistant's own shows; and while the avatar is not live, whatever came.
        #expect(avatar.picture() == nil)
        #expect(!avatar.showing)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 0))
        rig.avatarNow += 0.2
        #expect(avatar.picture() == nil, "starting: the assistant's own picture")
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        #expect(avatar.picture() == nil, "idle pictures show a moment after they come")
        rig.avatarNow += 0.2
        let idle = avatar.picture()
        #expect(idle != nil)
        #expect(avatar.showing)
        // A reply: its pictures show by the voice heard.
        decoder.picture(VoiceMediaStamp(generation: 3, micros: 1_000_000))
        rig.audio.playhead = VoiceMediaStamp(generation: 3, micros: 999_000)
        #expect(avatar.picture() == nil, "early: it waits")
        rig.audio.playhead = VoiceMediaStamp(generation: 3, micros: 1_000_500)
        #expect(avatar.picture() != nil)
        // A clear: the cut reply's pictures never show, also the tail still on its way (it comes until the avatar
        // answered the clear and 300 ms after, up to 2.3 s: 5.13); its last idle picture shows at the next step,
        // whatever the video does.
        decoder.picture(VoiceMediaStamp(generation: 3, micros: 1_040_000))
        socket.deliver(#"{"type":"clear","gen":3}"#)
        rig.audio.playhead = nil
        rig.avatarNow += 0.03
        let rest = avatar.picture()
        #expect(rest != nil && rest?.buffer === idle?.buffer, "the last idle picture, at once")
        #expect(avatar.showing)
        for step in 1...30 {
            decoder.picture(VoiceMediaStamp(generation: 3, micros: 1_040_000 + Int64(step) * 40000))
            rig.avatarNow += 0.04
            #expect(avatar.picture() == nil, "a picture of the cut reply")
        }
        #expect(avatar.showing, "its hidden tail keeps the video alive: no stall")
        // Idle pictures again after the tail.
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 2_400_000))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        // A packet lost on its way ends the run: nothing comes until the next keyframe (5.13). Under a second the last
        // picture holds; past it, the assistant's own, until the pictures come again.
        rig.avatarNow += 0.6
        _ = avatar.picture()
        #expect(avatar.showing, "the last picture holds while the next keyframe is on its way")
        rig.avatarNow += 0.5
        _ = avatar.picture()
        #expect(!avatar.showing)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 3_700_000))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        call.end(.user)
    }

    /// A reply the avatar did not answer in time (or one after it left) comes as the extension's PCM: the assistant's own
    /// picture shows while it plays, even with the avatar live, and the pictures (idle ones) keep the layer current
    /// behind it; the avatar's next reply brings the video back.
    @Test func aReplyAsPCMShowsTheAssistantsOwnPicture() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        let decoder = try #require(rig.decoders.last)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 0))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil && avatar.showing)
        // The extension's own voice: PCM with its type byte.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: Data([0x01, 0x05, 0x00]))
        rig.audio.emit(.playing(true))
        #expect(rig.audio.played.last == Data([0x05, 0x00]))
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 240_000))
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil, "the layer stays current")
        #expect(!avatar.showing, "the assistant's own picture while the reply is not the avatar's")
        // Its end: still playing, still the assistant's own; once quiet, the video again.
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 480_000))
        rig.avatarNow += 0.2
        _ = avatar.picture()
        #expect(!avatar.showing)
        rig.audio.emit(.playing(false))
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 720_000))
        rig.avatarNow += 0.25
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        // The avatar leaving the room: off (lost), the assistant's own picture whatever comes.
        socket.deliver(#"{"type":"avatar","state":"off","reason":"lost"}"#)
        #expect(avatar.picture() == nil && !avatar.showing)
        #expect(rig.socket?.closed == true)
        call.end(.user)
    }

    /// A reply begun as the extension's PCM stays the assistant's own picture to its end, even when the avatar comes up
    /// half way; the avatar's next reply, sent while that PCM still plays, brings the video back once its voice is heard.
    /// A reply whose start came but whose avatar audio never does shows its pictures as they come, then goes on as PCM
    /// inside that same reply: the assistant's own picture until it played (5.13).
    @Test func aReplyAsPCMStaysTheAssistantsOwnToItsEnd() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        let decoder = try #require(rig.decoders.last)
        let packets = try Synthetic.opus(seconds: 0.02)
        // Begun as PCM while the avatar still starts; it comes up half way.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: Data([0x01, 0x05, 0x00]))
        rig.audio.emit(.playing(true))
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 0))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil, "the layer stays current")
        #expect(!avatar.showing, "begun as PCM: the assistant's own picture to its end")
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        // The avatar's next reply comes while that PCM still plays.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 200_000), data: packets[0])))
        decoder.picture(VoiceMediaStamp(generation: 1, micros: 200_000))
        rig.avatarNow += 0.2
        _ = avatar.picture()
        #expect(!avatar.showing, "its PCM still plays")
        rig.audio.playhead = VoiceMediaStamp(generation: 1, micros: 200_500)
        #expect(avatar.picture() != nil)
        #expect(avatar.showing, "the avatar's voice is heard: the PCM played out")
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        rig.audio.playhead = nil
        rig.audio.emit(.playing(false))
        // A reply whose start came and whose avatar audio does not: its pictures show as they come.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        decoder.picture(VoiceMediaStamp(generation: 2, micros: 600_000))
        rig.avatarNow += 0.4
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        // It goes on as PCM inside the same reply (no second start): the assistant's own picture until it played.
        socket.deliver(data: Data([0x01, 0x05, 0x00]))
        rig.audio.emit(.playing(true))
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 640_000))
        rig.avatarNow += 0.1
        _ = avatar.picture()
        #expect(!avatar.showing)
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        rig.audio.emit(.playing(false))
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 800_000))
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        call.end(.user)
    }

    /// After a clear the next reply waits for the avatar's answer; with none in 2 s the replies that waited come as the
    /// extension's PCM, each in reply frames of its own (5.13). That voice plays, with the assistant's own picture, and
    /// none of the cut reply's pictures shows, before the answer or after. A clear before any idle picture showed: the
    /// assistant's own picture at once.
    @Test func aClearTheAvatarDoesNotAnswer() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        let decoder = try #require(rig.decoders.last)
        // A reply from the first picture on: no idle picture has shown.
        decoder.picture(VoiceMediaStamp(generation: 1, micros: 0))
        rig.audio.playhead = VoiceMediaStamp(generation: 1, micros: 500)
        #expect(avatar.picture() != nil)
        #expect(avatar.showing)
        socket.deliver(#"{"type":"clear","gen":1}"#)
        rig.audio.playhead = nil
        rig.avatarNow += 0.03
        #expect(avatar.picture() == nil)
        #expect(!avatar.showing, "no idle picture yet: the assistant's own, at once")
        // No answer within 2 s: the cut reply's tail all along, hidden.
        for step in 1...50 {
            decoder.picture(VoiceMediaStamp(generation: 1, micros: Int64(step) * 40000))
            rig.avatarNow += 0.04
            #expect(avatar.picture() == nil)
        }
        #expect(!avatar.showing)
        // The reply that waited, as PCM in reply frames of its own: it plays, with the assistant's own picture.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: Data([0x01, 0x07, 0x00]))
        rig.audio.emit(.playing(true))
        #expect(rig.audio.played.last == Data([0x07, 0x00]), "the PCM reply after the clear plays")
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 2_100_000))
        rig.avatarNow += 0.2
        _ = avatar.picture()
        #expect(!avatar.showing, "the assistant's own picture while it plays")
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        rig.audio.emit(.playing(false))
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 2_300_000))
        rig.avatarNow += 0.2
        #expect(avatar.picture() != nil)
        #expect(avatar.showing, "the idle video again once it played")
        call.end(.user)
    }

    /// A new connection is a new conversation at the extension: its replies count from 1 again (5.13). What a clear cut
    /// on the old one (reply 3) is no watermark for it: the new connection's reply 1 is heard and its pictures show by it;
    /// the old connection's pictures still on their way never show.
    @Test func aReconnectCountsTheRepliesAgain() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        let oldDecoder = try #require(rig.decoders.last)
        let packets = try Synthetic.opus(seconds: 0.06)
        // Reply 3 speaks; Interrupt Voice cuts it and the extension's clear follows.
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 2_000_000), data: packets[0])))
        oldDecoder.picture(VoiceMediaStamp(generation: 3, micros: 2_000_000))
        call.interruptSpeech()
        socket.deliver(#"{"type":"clear","gen":3}"#)
        #expect(avatar.cut == 3)
        // The connection drops; the next one is a new conversation, its replies from 1.
        socket.drop()
        await rig.advance(1)
        await rig.waitUntil { rig.sockets.contains { $0 !== socket && $0.start != nil } }
        let second = try #require(rig.sockets.last { $0 !== socket && $0.start != nil })
        second.deliver(#"{"type":"ready","protocol":2,"features":["target","avatar"],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"live","token":"fedcba9876543210fedcba9876543210"}}"#)
        #expect(avatar.cut == 0, "the old conversation's clear is not the new one's")
        let heard = rig.audio.stamped.count
        second.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 0), data: packets[1])))
        #expect(rig.audio.stamped.count == heard + 1, "the new connection's reply 1 is heard")
        #expect(rig.audio.stamped.last?.stamp == VoiceMediaStamp(generation: 1, micros: 0))
        #expect(rig.audio.stamped.last?.pause == 0, "nothing of the old timeline before it")
        // Its pictures show by its voice; the old connection's late ones never do.
        let decoder = try #require(rig.decoders.last)
        #expect(decoder !== oldDecoder, "a video socket of the new connection's own")
        decoder.picture(VoiceMediaStamp(generation: 1, micros: 0))
        rig.audio.playhead = VoiceMediaStamp(generation: 1, micros: 500)
        #expect(avatar.picture() != nil, "the new reply 1's picture shows")
        #expect(avatar.showing)
        oldDecoder.picture(VoiceMediaStamp(generation: 3, micros: 2_040_000))
        oldDecoder.picture(VoiceMediaStamp(generation: 1, micros: 30000))
        rig.audio.playhead = VoiceMediaStamp(generation: 1, micros: 40000)
        #expect(avatar.picture() == nil, "nothing of the old connection's video")
        #expect(avatar.schedule.queue.isEmpty)
        call.end(.user)
    }

    /// The review's probe (#29467), kept: a clear on one connection never silences the next, whose replies count from 1.
    @Test func aClearBeforeAReconnectDoesNotSilenceTheNextConnection() async throws {
        let rig = VoiceRig()
        let call = rig.call(surface: .call)
        await call.begin()
        let socket = try #require(rig.socket)
        func ready(_ token: String) -> String {
            #"{"type":"ready","protocol":2,"features":["target","avatar"],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"live","token":"\#(token)"}}"#
        }
        socket.deliver(ready(Self.token))
        let packets = try Synthetic.opus(seconds: 0.06)
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 3, micros: 0), data: packets[0])))
        socket.deliver(#"{"type":"clear","gen":3}"#)
        #expect(call.avatar?.cut == 3)
        socket.drop()
        await rig.advance(1, sleepers: 2)
        await rig.waitUntil { rig.sockets.count == 2 }
        let next = try #require(rig.socket)
        next.deliver(ready("fedcba9876543210fedcba9876543210"))
        let before = rig.audio.stamped.count
        next.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 0), data: packets[1])))
        #expect(rig.audio.stamped.count == before + 1, "the new connection's reply 1 must be heard; cut is still \(call.avatar?.cut ?? 0)")
        call.end(.user)
    }

    /// A reconnect with nothing cut before it (#29467 review): the new connection's reply 1 starts a timeline of its
    /// own, so the old one's reply 1, far into its pts, is no pause before it. Only the decoder's reset at `ready` holds
    /// this: no clear came to reset it.
    @Test func aReconnectWithoutAClearStartsTheVoicesTimelineAgain() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let packets = try Synthetic.opus(seconds: 0.06)
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 8_000_000), data: packets[0])))
        #expect(rig.audio.stamped.last?.pause == 0)
        // The connection drops mid-reply: no clear, no reply{end}.
        let sleeping = rig.clock.sleeping
        socket.drop()
        await rig.advance(1, sleepers: sleeping + 1)
        await rig.waitUntil { rig.sockets.contains { $0 !== socket && $0.start != nil } }
        let second = try #require(rig.sockets.last { $0 !== socket && $0.start != nil })
        second.deliver(#"{"type":"ready","protocol":2,"features":["target","avatar"],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"live","token":"fedcba9876543210fedcba9876543210"}}"#)
        second.deliver(#"{"type":"reply","state":"start"}"#)
        let heard = rig.audio.stamped.count
        second.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 20_000_000), data: packets[1])))
        #expect(rig.audio.stamped.count == heard + 1, "the new connection's reply 1 is heard")
        #expect(rig.audio.stamped.last?.pause == 0, "the old connection's reply 1 is no pause before it")
        call.end(.user)
    }

    /// Interrupt Voice on a new connection before any of its replies (#29467 review): nothing of it is cut yet, and the
    /// old connection's replies are no watermark for it.
    @Test func anInterruptBeforeTheNewConnectionsFirstReplyCutsNothing() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        let avatar = try #require(call.avatar)
        let packets = try Synthetic.opus(seconds: 0.06)
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        socket.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 4, micros: 0), data: packets[0])))
        #expect(avatar.schedule.newestGeneration == 4)
        let sleeping = rig.clock.sleeping
        socket.drop()
        await rig.advance(1, sleepers: sleeping + 1)
        await rig.waitUntil { rig.sockets.contains { $0 !== socket && $0.start != nil } }
        let second = try #require(rig.sockets.last { $0 !== socket && $0.start != nil })
        second.deliver(#"{"type":"ready","protocol":2,"features":["target","avatar"],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"live","token":"fedcba9876543210fedcba9876543210"}}"#)
        call.interruptSpeech()
        #expect(avatar.cut == 0, "no reply of this connection to cut")
        second.deliver(#"{"type":"reply","state":"start"}"#)
        let heard = rig.audio.stamped.count
        second.deliver(data: VoiceAvatarWire.opusFrame(VoiceOpusPacket(stamp: VoiceMediaStamp(generation: 1, micros: 0), data: packets[1])))
        #expect(rig.audio.stamped.count == heard + 1, "its reply 1 is heard")
        call.end(.user)
    }

    /// The avatar's Opus sends nothing for a pause between words (5.13), so the player runs dry in every pause longer
    /// than its lead (#29467 review). From `reply{start}` to `reply{end}` the call still speaks, and Interrupt Voice stays
    /// offered; it stops at the reply's end, at a cut, or after `replyQuietAtMost` of nothing. A call without the avatar
    /// is as before.
    @Test func aPauseInsideTheAvatarsReplyStillSpeaks() async throws {
        let rig = VoiceRig()
        let (call, socket) = await liveAvatarCall(rig)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        let speaking = VoicePhase.live(.speaking), listening = VoicePhase.live(.listening)
        // A pause, the words after it, a pause, then its end.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        rig.audio.emit(.playing(true))
        #expect(call.speaking && call.phase == speaking)
        rig.audio.emit(.playing(false))
        #expect(call.speaking && call.phase == speaking, "a pause between its words: it still speaks")
        rig.audio.emit(.playing(true))
        rig.audio.emit(.playing(false))
        #expect(call.speaking)
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        #expect(!call.speaking && call.phase == listening, "the reply ended while quiet: over")
        // Its end before its voice played out: it speaks until the voice is over.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        rig.audio.emit(.playing(true))
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        #expect(call.speaking)
        rig.audio.emit(.playing(false))
        #expect(!call.speaking && call.phase == listening)
        // Interrupt Voice in a pause.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        rig.audio.emit(.playing(true))
        rig.audio.emit(.playing(false))
        call.interruptSpeech()
        #expect(!call.speaking && call.phase == listening, "cut off in a pause")
        socket.deliver(#"{"type":"clear","gen":3}"#)
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        // The extension's clear in a pause.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        rig.audio.emit(.playing(true))
        rig.audio.emit(.playing(false))
        socket.deliver(#"{"type":"clear","gen":4}"#)
        #expect(!call.speaking && call.phase == listening, "the extension cut it off in a pause")
        socket.deliver(#"{"type":"reply","state":"end"}"#)
        // A reply whose end never comes reads as quiet after a while.
        socket.deliver(#"{"type":"reply","state":"start"}"#)
        rig.audio.emit(.playing(true))
        let sleeping = rig.clock.sleeping
        rig.audio.emit(.playing(false))
        #expect(call.speaking)
        #expect(VoiceConversation.replyQuietAtMost == .seconds(10))
        await rig.advance(10.1, sleepers: sleeping + 1)
        #expect(!call.speaking && call.phase == listening, "quiet too long: no longer speaking")
        // It speaks again when its voice comes; that reply is over, so its next dry player is quiet at once.
        rig.audio.emit(.playing(true))
        #expect(call.speaking)
        rig.audio.emit(.playing(false))
        #expect(!call.speaking && call.phase == listening, "a reply whose end never came still held the speaking")
        call.end(.user)

        // Without the avatar a dry player is quiet, as before.
        let older = VoiceRig()
        let (plain, plainSocket) = await liveAvatarCall(older, features: "")
        plainSocket.deliver(#"{"type":"reply","state":"start"}"#)
        older.audio.emit(.playing(true))
        #expect(plain.speaking)
        older.audio.emit(.playing(false))
        #expect(!plain.speaking && plain.phase == listening)
        plain.end(.user)
    }

    // MARK: H.264 in VideoToolbox

    @Test func theDecoderStartsAtAKeyframe() async throws {
        let units = try Synthetic.h264(frames: 4)
        #expect(units.first?.key == true && units.dropFirst().allSatisfy { !$0.key })
        let got = Pictures()
        let decoder = VoiceAvatarDecoder { stamp, picture in got.add(stamp, picture) }
        // A delta before any keyframe cannot decode: dropped.
        decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: 0), keyframe: false, annexB: units[1].bytes))
        for (i, unit) in units.enumerated() {
            decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: Int64(i + 1) * 40000), keyframe: unit.key,
                                                 annexB: unit.bytes))
        }
        let deadline = Date.now.addingTimeInterval(5)
        while got.stamps.count < 4, Date.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
        #expect(got.stamps.map(\.micros) == [40000, 80000, 120000, 160000])
        #expect(got.width == Synthetic.side)
        #expect(VoiceAvatarDecoder.displaySample(try #require(got.last)) != nil)
        // Reset (a new socket): deltas wait for the next keyframe.
        decoder.reset()
        decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: 999_000), keyframe: false, annexB: units[2].bytes))
        decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: 1_000_000), keyframe: true, annexB: units[0].bytes))
        while got.stamps.count < 5, Date.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
        #expect(got.stamps.last?.micros == 1_000_000)
        #expect(got.stamps.count == 5)
    }

    /// A packet lost between the avatar and the hub ends a run: the frames after it never come, the next run starts at a
    /// fresh keyframe (its SPS and PPS in front), and the decoder takes it up without a reset.
    @Test func aNewRunsKeyframeResyncsMidStream() async throws {
        let units = try Synthetic.h264(frames: 6, keyframes: [4])
        #expect(units.map(\.key) == [true, false, false, false, true, false])
        let got = Pictures()
        let decoder = VoiceAvatarDecoder { stamp, picture in got.add(stamp, picture) }
        // Frames 0 and 1, then 2 and 3 lost, then the next run from frame 4's keyframe.
        for i in [0, 1, 4, 5] {
            decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: Int64(i) * 40000), keyframe: units[i].key,
                                                 annexB: units[i].bytes))
        }
        let deadline = Date.now.addingTimeInterval(5)
        while got.stamps.count < 4, Date.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
        #expect(got.stamps.map(\.micros) == [0, 40000, 160_000, 200_000])
    }

    /// A unit that does not decode leaves its session behind: the next keyframe decodes on a new one, and so does every
    /// picture after it.
    @Test func aBrokenUnitWaitsForTheNextKeyframe() async throws {
        let units = try Synthetic.h264(frames: 6, keyframes: [4])
        let got = Pictures()
        let decoder = VoiceAvatarDecoder { stamp, picture in got.add(stamp, picture) }
        var broken = units[2].bytes
        broken.replaceSubrange(8..<broken.count, with: Data(repeating: 0xFF, count: max(0, broken.count - 8)))
        let feed: [(Int, Data, Bool)] = [(0, units[0].bytes, true), (1, units[1].bytes, false), (2, broken, false),
                                          (3, units[3].bytes, false), (4, units[4].bytes, true), (5, units[5].bytes, false)]
        for (i, bytes, key) in feed {
            decoder.decode(VoiceAvatarAccessUnit(stamp: VoiceMediaStamp(generation: 0, micros: Int64(i) * 40000), keyframe: key, annexB: bytes))
        }
        let deadline = Date.now.addingTimeInterval(5)
        while !got.stamps.contains(where: { $0.micros == 200_000 }), Date.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
        #expect(got.stamps.contains { $0.micros == 160_000 }, "the keyframe after the broken unit: \(got.stamps)")
        #expect(got.stamps.contains { $0.micros == 200_000 })
    }

    private func object(_ text: String) -> [String: Any]? {
        (try? JSONSerialization.jsonObject(with: Data(text.utf8))) as? [String: Any]
    }

    private static let token = "0123456789abcdef0123456789abcdef"
    /// A `ready` whose extension has the avatar, starting.
    private static let avatarReady = #"{"type":"ready","protocol":2,"features":["target","avatar"],"input_rate":16000,"output_rate":24000,"target":{"machine_id":"m1","session_id":"s1"},"avatar":{"state":"starting","token":"\#(token)"}}"#
}

/// The pictures a decoder handed over, on the main actor.
@MainActor private final class Pictures {
    private(set) var stamps: [VoiceMediaStamp] = []
    private(set) var last: VoiceAvatarPicture?

    func add(_ stamp: VoiceMediaStamp, _ picture: VoiceAvatarPicture) {
        stamps.append(stamp)
        last = picture
    }

    var width: Int { last.map { CVPixelBufferGetWidth($0.buffer) } ?? 0 }
}

/// Media made here for the tests (#29298): a hum encoded to Opus by the system's encoder, and a few pictures encoded to
/// H.264 by VideoToolbox, as Annex-B access units (the parameter sets before the keyframe). Nothing recorded.
enum Synthetic {
    static let side = 64

    static func opus(seconds: Double) throws -> [Data] {
        let rate = 48000.0
        let pcm = try #require(AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: rate, channels: 1, interleaved: false))
        var description = AudioStreamBasicDescription(mSampleRate: rate, mFormatID: kAudioFormatOpus, mFormatFlags: 0, mBytesPerPacket: 0,
                                                      mFramesPerPacket: 960, mBytesPerFrame: 0, mChannelsPerFrame: 1, mBitsPerChannel: 0,
                                                      mReserved: 0)
        let format = try #require(AVAudioFormat(streamDescription: &description))
        let encoder = try #require(AVAudioConverter(from: pcm, to: format))
        let frames = AVAudioFrameCount(rate * seconds) + 960
        let source = try #require(AVAudioPCMBuffer(pcmFormat: pcm, frameCapacity: frames))
        source.frameLength = frames
        for n in 0..<Int(frames) { source.floatChannelData![0][n] = Float(0.3 * sin(2 * .pi * 220 * Double(n) / rate)) }
        var packets: [Data] = []
        var fed = false
        while true {
            let out = AVAudioCompressedBuffer(format: format, packetCapacity: 8, maximumPacketSize: max(encoder.maximumOutputPacketSize, 1500))
            var failure: NSError?
            let status = encoder.convert(to: out, error: &failure) { _, state in
                if fed { state.pointee = .endOfStream; return nil }
                fed = true
                state.pointee = .haveData
                return source
            }
            for p in 0..<Int(out.packetCount) {
                let d = out.packetDescriptions![p]
                packets.append(Data(bytes: out.data.advanced(by: Int(d.mStartOffset)), count: Int(d.mDataByteSize)))
            }
            if status == .error { throw failure ?? CocoaError(.featureUnsupported) }
            if status == .endOfStream || out.packetCount == 0 { break }
        }
        return Array(packets.prefix(Int((seconds * 50).rounded())))
    }

    final class Sink: @unchecked Sendable {
        var units: [(key: Bool, bytes: Data)] = []
    }

    static func h264(frames: Int, keyframes: Set<Int> = []) throws -> [(key: Bool, bytes: Data)] {
        var made: VTCompressionSession?
        let status = VTCompressionSessionCreate(allocator: nil, width: Int32(side), height: Int32(side), codecType: kCMVideoCodecType_H264,
                                                encoderSpecification: nil, imageBufferAttributes: nil, compressedDataAllocator: nil,
                                                outputCallback: nil, refcon: nil, compressionSessionOut: &made)
        let session = try #require(made, "no H.264 encoder (\(status))")
        defer { VTCompressionSessionInvalidate(session) }
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: 100 as CFNumber)
        let sink = Sink()
        for i in 0..<frames {
            var pb: CVPixelBuffer?
            CVPixelBufferCreate(nil, side, side, kCVPixelFormatType_32BGRA,
                                [kCVPixelBufferIOSurfacePropertiesKey as String: [String: Any]()] as CFDictionary, &pb)
            let buffer = try #require(pb)
            CVPixelBufferLockBaseAddress(buffer, [])
            let base = CVPixelBufferGetBaseAddress(buffer)!.assumingMemoryBound(to: UInt8.self)
            for n in 0..<(CVPixelBufferGetBytesPerRow(buffer) * side) { base[n] = UInt8((n / 4 + i * 16) & 0xFF) }
            CVPixelBufferUnlockBaseAddress(buffer, [])
            let properties = keyframes.contains(i) ? [kVTEncodeFrameOptionKey_ForceKeyFrame: kCFBooleanTrue] as CFDictionary : nil
            VTCompressionSessionEncodeFrame(session, imageBuffer: buffer, presentationTimeStamp: CMTime(value: CMTimeValue(i), timescale: 25),
                                            duration: .invalid, frameProperties: properties, infoFlagsOut: nil) { _, _, sample in
                guard let sample else { return }
                sink.units.append(annexB(sample))
            }
        }
        VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: .invalid)
        #expect(sink.units.count == frames)
        return sink.units
    }

    private static func annexB(_ sample: CMSampleBuffer) -> (key: Bool, bytes: Data) {
        let attachments = CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false) as? [[CFString: Any]]
        let key = !((attachments?.first?[kCMSampleAttachmentKey_NotSync] as? Bool) ?? false)
        let start = Data([0, 0, 0, 1])
        var out = Data()
        if key, let format = CMSampleBufferGetFormatDescription(sample) {
            for i in 0..<2 {
                var p: UnsafePointer<UInt8>?
                var n = 0
                CMVideoFormatDescriptionGetH264ParameterSetAtIndex(format, parameterSetIndex: i, parameterSetPointerOut: &p,
                                                                   parameterSetSizeOut: &n, parameterSetCountOut: nil, nalUnitHeaderLengthOut: nil)
                if let p { out += start + Data(bytes: p, count: n) }
            }
        }
        guard let block = CMSampleBufferGetDataBuffer(sample) else { return (key, out) }
        var length = 0
        var pointer: UnsafeMutablePointer<Int8>?
        CMBlockBufferGetDataPointer(block, atOffset: 0, lengthAtOffsetOut: nil, totalLengthOut: &length, dataPointerOut: &pointer)
        let bytes = Data(bytes: pointer!, count: length)
        var at = 0
        while at + 4 <= bytes.count {
            let n = Int(bytes[at]) << 24 | Int(bytes[at + 1]) << 16 | Int(bytes[at + 2]) << 8 | Int(bytes[at + 3])
            guard n > 0, at + 4 + n <= bytes.count else { break }
            out += start + bytes[(at + 4)..<(at + 4 + n)]
            at += 4 + n
        }
        return (key, out)
    }
}
