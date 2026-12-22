import Foundation
import Testing
@testable import Persona

/// Local barge-in (#33179): the user talking over the voice for 300 ms, while it plays with echo cancellation on, cuts it
/// off on the phone; the uplink hands that on once per stretch.
struct VoiceBargeInTests {
    @Test func fifteenBuffersOfVoiceCutInGapsIncluded() {
        var b = VoiceBargeIn()
        var fired = false
        for _ in 0..<7 { if b.push(rms: 0.05, seconds: 0.02, armed: true) { fired = true } } // 140 ms
        for _ in 0..<3 { if b.push(rms: 0, seconds: 0.02, armed: true) { fired = true } } // a 60 ms gap
        for _ in 0..<4 { if b.push(rms: 0.05, seconds: 0.02, armed: true) { fired = true } } // 280 ms
        #expect(!fired)
        let at300 = b.push(rms: 0.05, seconds: 0.02, armed: true)
        let after = b.push(rms: 0.05, seconds: 0.02, armed: true)
        #expect(at300)
        #expect(!after)
    }

    @Test func sixTwentyMillisecondFramesAreStillWithinTheGap() {
        var b = VoiceBargeIn()
        for _ in 0..<8 { _ = b.push(rms: 0.05, seconds: 0.02, armed: true) }
        for _ in 0..<6 { _ = b.push(rms: 0, seconds: 0.02, armed: true) }
        let at300 = b.push(rms: 0.05, seconds: 0.02, armed: true)
        #expect(at300)
    }

    @Test func muteOrReconnectStartsANewStretchEvenBetweenBuffers() {
        for reconnect in [false, true] {
            let uplink = VoiceUplink()
            let cuts = VoiceBox(0)
            uplink.onBargeIn { _ in cuts.value += 1 }
            uplink.open(rate: 16000) { _ in }
            uplink.bargeArmed = true
            let loud = Data.pcm(320, 3000)
            for _ in 0..<14 { uplink.push(loud, rate: 16000) } // 280 ms
            if reconnect {
                uplink.hold()
                #expect(!uplink.bargeArmed)
                uplink.open(rate: 16000) { _ in }
                uplink.bargeArmed = true
            } else {
                uplink.isMuted = true
                uplink.isMuted = false
            }
            for _ in 0..<14 { uplink.push(loud, rate: 16000) }
            #expect(cuts.value == 0)
            uplink.push(loud, rate: 16000)
            #expect(cuts.value == 1)
        }
    }

    @Test func aQueuedCutCannotInterruptAfterUnmutingOrNewPlayback() throws {
        enum Boundary { case mute, reconnect, playback }
        for boundary in [Boundary.mute, .reconnect, .playback] {
            let uplink = VoiceUplink()
            let pending = VoiceBox<Int?>(nil)
            uplink.onBargeIn { pending.value = $0 }
            uplink.bargeArmed = true
            let loud = Data.pcm(320, 3000)
            for _ in 0..<15 { uplink.push(loud, rate: 16000) }
            let cut = try #require(pending.value)
            #expect(uplink.acceptsBargeIn(cut))
            switch boundary {
            case .mute:
                uplink.isMuted = true
                uplink.isMuted = false
            case .reconnect:
                uplink.hold()
                uplink.bargeArmed = true
            case .playback:
                uplink.bargeArmed = false
                uplink.bargeArmed = true
            }
            #expect(!uplink.acceptsBargeIn(cut))
            pending.value = nil
            for _ in 0..<15 { uplink.push(loud, rate: 16000) }
            let fresh = try #require(pending.value)
            #expect(uplink.acceptsBargeIn(fresh))
            uplink.close()
            #expect(!uplink.acceptsBargeIn(fresh))
        }
    }

    @Test func aLongGapDisarmingOrAQuietVoiceDoNotCutIn() {
        var b = VoiceBargeIn()
        for _ in 0..<14 { _ = b.push(rms: 0.05, seconds: 0.02, armed: true) }
        for _ in 0..<7 { _ = b.push(rms: 0, seconds: 0.02, armed: true) } // 140 ms gap
        let afterGap = b.push(rms: 0.05, seconds: 0.02, armed: true)
        #expect(!afterGap)
        for _ in 0..<13 { _ = b.push(rms: 0.05, seconds: 0.02, armed: true) }
        _ = b.push(rms: 0.05, seconds: 0.02, armed: false)
        let afterDisarm = b.push(rms: 0.05, seconds: 0.02, armed: true)
        #expect(!afterDisarm)
        var quiet = VoiceBargeIn()
        var quietFired = false
        for _ in 0..<50 {
            if quiet.push(rms: VoiceBargeIn.voiceRMS * 0.9, seconds: 0.02, armed: true) { quietFired = true }
        }
        #expect(!quietFired)
    }

    @Test func theUplinkHandsOnACutInOnlyWhileArmedAndNotMuted() {
        final class Count: @unchecked Sendable {
            let lock = NSLock()
            var n = 0
            func add() { lock.withLock { n += 1 } }
            var value: Int { lock.withLock { n } }
        }
        let count = Count()
        let uplink = VoiceUplink()
        uplink.onBargeIn { _ in count.add() }
        let loud = VoicePCM.data([Int16](repeating: 3000, count: 320)) // 20 ms at 16 kHz, about 0.09 RMS
        for _ in 0..<20 { uplink.push(loud, rate: 16000) }
        #expect(count.value == 0) // not armed: the voice does not play
        uplink.bargeArmed = true
        uplink.isMuted = true
        for _ in 0..<20 { uplink.push(loud, rate: 16000) }
        #expect(count.value == 0)
        uplink.isMuted = false
        for _ in 0..<15 { uplink.push(loud, rate: 16000) }
        #expect(count.value == 1)
    }
}
