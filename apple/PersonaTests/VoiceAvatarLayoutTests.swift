import CoreGraphics
import Foundation
import ImageIO
import Testing
@testable import Persona

/// The call avatar's shape, display modes and poster (#30533, docs/apple/calls.md "The avatar's video",
/// docs/assistant/voice.md 5.13 "Video size" and "Poster"): the layout maths for a portrait, a square and a size nobody
/// said, the mode kept on the device, where each mode goes and when Full Screen gives the page back, and the poster's
/// fetch, its cache and its version on the wire.
@MainActor
struct VoiceAvatarLayoutTests {
    private static let portrait = VoiceAvatarVideoSize(width: 448, height: 768)
    private static let square = VoiceAvatarVideoSize(width: 512, height: 512)
    /// An iPhone's call page (the safe area), an iPad's turned and upright.
    private static let phone = CGSize(width: 393, height: 759)
    private static let padWide = CGSize(width: 1180, height: 780)
    private static let padTall = CGSize(width: 820, height: 1140)

    // MARK: Shape

    @Test func theShapeIsTheDecodedThenTheAnnouncedThenASquare() {
        #expect(VoiceAvatarLayout.aspect(decoded: nil, announced: nil) == 1, "an older service: a square")
        #expect(abs(VoiceAvatarLayout.aspect(decoded: nil, announced: Self.portrait) - 448.0 / 768) < 1e-9)
        #expect(VoiceAvatarLayout.aspect(decoded: Self.square, announced: Self.portrait) == 1, "the pictures' own size wins")
        #expect(VoiceAvatarLayout.aspect(decoded: VoiceAvatarVideoSize(width: 0, height: 10), announced: nil) == 1)
    }

    @Test func fullScreenFillsAPortraitAndShowsASquareWhole() {
        let a = Self.portrait.aspect
        let filled = VoiceAvatarLayout.cover(Self.phone, aspect: a)
        #expect(filled.height == Self.phone.height, "a portrait fills a phone's height")
        #expect(filled.width > Self.phone.width && abs(filled.midX - Self.phone.width / 2) < 0.5, "its sides cut evenly")
        #expect(1 - Self.phone.width / filled.width <= VoiceAvatarLayout.fillCropMax)
        let square = VoiceAvatarLayout.cover(Self.phone, aspect: 1)
        #expect(square.width == Self.phone.width && square.height == Self.phone.width, "a square shows whole, as wide as the page")
        #expect(abs(square.midY - Self.phone.height / 2) < 0.5, "centred")
        #expect(VoiceAvatarLayout.cover(Self.phone, aspect: Self.square.aspect) == square, "an unknown size is a square")
        let wide = VoiceAvatarLayout.cover(Self.padWide, aspect: a)
        #expect(wide.height == Self.padWide.height && wide.width < Self.padWide.width, "a portrait in a wide page shows whole")
        #expect(VoiceAvatarLayout.cover(.zero, aspect: a) == .zero)
        #expect(VoiceAvatarLayout.cover(Self.phone, aspect: .nan) == square, "a bad shape is a square")
    }

    @Test func theBannerCutsAPortraitToItsFaceAndShoulders() {
        let banner = CGSize(width: Self.phone.width, height: (Self.phone.height * VoiceAvatarLayout.bannerShare).rounded())
        let cut = VoiceAvatarLayout.banner(banner, aspect: Self.portrait.aspect)
        #expect(cut.minY == 0, "from its top down")
        #expect(abs(banner.height / cut.height - VoiceAvatarLayout.bannerShown) < 0.001, "to its face and shoulders")
        #expect(abs(cut.midX - banner.width / 2) < 0.5 && cut.width <= banner.width, "centred across")
        let square = VoiceAvatarLayout.banner(banner, aspect: 1)
        #expect(square.height == banner.height && square.width == banner.height, "a square shows whole")
        let narrow = VoiceAvatarLayout.banner(CGSize(width: 100, height: 300), aspect: Self.portrait.aspect)
        #expect(narrow.width == 100 && narrow.minY > 0, "a portrait the banner can show whole is centred")
    }

    @Test func theColumnIsAsWideAsThePictureWithinItsShare() {
        let height: CGFloat = 700
        let portrait = VoiceAvatarLayout.columnWidth(page: Self.padWide.width, height: height, aspect: Self.portrait.aspect)
        #expect(portrait == (height * CGFloat(Self.portrait.aspect)).rounded(.down), "a portrait fills its column")
        #expect(VoiceAvatarLayout.columnWidth(page: 1180, height: height, aspect: 1) == (1180 * VoiceAvatarLayout.columnMax).rounded(.down))
        #expect(VoiceAvatarLayout.columnWidth(page: 1180, height: 200, aspect: Self.portrait.aspect)
            == (1180 * VoiceAvatarLayout.columnMin).rounded(.down))
        #expect(VoiceAvatarLayout.columnWidth(page: 0, height: height, aspect: 1) == 0)
    }

    /// The column's box has the picture's shape: a portrait as tall as the column's room, a square a square (the page,
    /// not a grey panel, around it), never taller than the room.
    @Test func theColumnHasThePicturesShape() {
        let portrait = VoiceAvatarLayout.columnWidth(page: 1180, height: 700, aspect: Self.portrait.aspect)
        #expect(abs(VoiceAvatarLayout.columnHeight(width: portrait, room: 700, aspect: Self.portrait.aspect) - 700) <= 1,
                "a portrait: the room's height")
        let square = VoiceAvatarLayout.columnWidth(page: 1180, height: 700, aspect: 1)
        #expect(VoiceAvatarLayout.columnHeight(width: square, room: 700, aspect: 1) == square, "a square video: a square box")
        #expect(VoiceAvatarLayout.columnHeight(width: 400, room: 300, aspect: Self.portrait.aspect) == 300, "at most the room")
        #expect(VoiceAvatarLayout.columnHeight(width: 0, room: 300, aspect: 1) == 0)
    }

    // MARK: Modes

    @Test func eachModesPlace() {
        #expect(VoiceAvatarLayout.place(.full, page: Self.phone, needsRoom: false) == .cover)
        #expect(VoiceAvatarLayout.place(.side, page: Self.phone, needsRoom: false) == .banner)
        #expect(VoiceAvatarLayout.place(.voice, page: Self.phone, needsRoom: false) == .none)
        #expect(VoiceAvatarLayout.place(.side, page: Self.padWide, needsRoom: false) == .column, "an iPad turned: a column")
        #expect(VoiceAvatarLayout.place(.side, page: Self.padTall, needsRoom: false) == .banner, "upright: a banner")
        #expect(VoiceAvatarLayout.place(.full, page: Self.padWide, needsRoom: false) == .cover)
    }

    /// Full Screen gives the page back while a card waits or the keyboard is up, and comes back after.
    @Test func fullScreenGivesThePageBackWhileItIsNeeded() {
        #expect(VoiceAvatarLayout.place(.full, page: Self.phone, needsRoom: true) == .banner)
        #expect(VoiceAvatarLayout.place(.full, page: Self.phone, needsRoom: false) == .cover)
        #expect(VoiceAvatarLayout.place(.full, page: Self.padWide, needsRoom: true) == .column)
        #expect(VoiceAvatarLayout.place(.side, page: Self.phone, needsRoom: true) == .banner, "Side by Side stays")
        #expect(VoiceAvatarLayout.place(.voice, page: Self.phone, needsRoom: true) == .none)
    }

    @Test func nothingToShowIsThePageWithoutABox() {
        let page = Self.phone
        #expect(VoiceAvatarLayout.shownPlace(.full, negotiated: false, video: true, poster: true, page: page, needsRoom: false) == .none)
        #expect(VoiceAvatarLayout.shownPlace(.full, negotiated: true, video: false, poster: false, page: page, needsRoom: false) == .none,
                "Reduce Motion without a poster: the round head")
        #expect(VoiceAvatarLayout.shownPlace(.full, negotiated: true, video: false, poster: true, page: page, needsRoom: false) == .cover,
                "Reduce Motion with a poster: the poster, still")
        #expect(VoiceAvatarLayout.shownPlace(.side, negotiated: true, video: true, poster: false, page: page, needsRoom: false) == .banner)
    }

    @Test func theModeIsKeptPerDeviceWithDefaultsByDevice() throws {
        let defaults = try #require(UserDefaults(suiteName: "PersonaTests.avatarMode-" + UUID().uuidString))
        #expect(VoiceAvatarPreference.mode(defaults, pad: false) == .full, "a phone: Full Screen")
        #expect(VoiceAvatarPreference.mode(defaults, pad: true) == .side, "an iPad: Side by Side")
        defaults.set(false, forKey: VoiceAvatarPreference.legacyKey)
        #expect(VoiceAvatarPreference.mode(defaults, pad: false) == .voice, "Show Avatar off reads as Voice Only")
        VoiceAvatarPreference.set(.side, defaults)
        #expect(VoiceAvatarPreference.mode(defaults, pad: false) == .side, "a choice wins over both")
        defaults.set("cinema", forKey: VoiceAvatarPreference.key)
        #expect(VoiceAvatarPreference.mode(defaults, pad: true) == .voice, "an unknown value: as if none, the old switch's")
    }

    @Test func aChosenModeIsKeptForTheNextCall() async throws {
        let rig = VoiceRig()
        let first = rig.call(surface: .call)
        let avatar = try #require(first.avatar)
        #expect(avatar.mode == .full)
        avatar.setDisplayMode(.side)
        first.end(.user)
        let next = try #require(rig.call(surface: .call).avatar)
        #expect(next.mode == .side)
        next.setDisplayMode(.voice)
        #expect(!next.enabled)
    }

    // MARK: The wire

    @Test func readyAndAvatarFramesCarryThePosterAndTheSize() {
        let token = "0123456789abcdef0123456789abcdef"
        guard case .ready(let r)? = VoiceFrame.parse(#"{"type":"ready","protocol":2,"features":["avatar"],"avatar":{"state":"starting","token":"\#(token)","poster":"0a1b2c3d4e5f6071","video":{"width":448,"height":768}}}"#) else {
            Issue.record("not ready")
            return
        }
        #expect(r.avatar == VoiceAvatarReady(state: .starting, token: token, poster: "0a1b2c3d4e5f6071", video: Self.portrait))
        #expect(VoiceFrame.parse(#"{"type":"avatar","state":"live","poster":"abc","video":{"width":448,"height":768}}"#)
            == .avatar(VoiceAvatarStatus(state: .live, reason: nil, poster: "abc", video: Self.portrait)))
        for bad in [#"{"width":448}"#, #"{"width":0,"height":768}"#, #"{"width":448.5,"height":768}"#, #"{"width":"448","height":768}"#,
                    #"{"width":9000,"height":768}"#, #"[448,768]"#] {
            #expect(VoiceFrame.parse(#"{"type":"avatar","state":"live","video":\#(bad)}"#) == .avatar(VoiceAvatarStatus(state: .live, reason: nil)),
                    "no size said: \(bad)")
        }
        for bad in [#""""#, #""a b""#, #""../x""#, #"7"#, #""\#(String(repeating: "a", count: 65))""#] {
            #expect(VoiceFrame.parse(#"{"type":"avatar","state":"live","poster":\#(bad)}"#) == .avatar(VoiceAvatarStatus(state: .live, reason: nil)),
                    "no poster: \(bad)")
        }
    }

    // MARK: The call

    /// A call whose `ready` names a poster and a size: the poster loads (its backdrop meanwhile, never the own picture),
    /// the size is the box's until the pictures say theirs, a frame without a size keeps it, and a new poster version
    /// loads behind the one shown.
    @Test func thePosterAndTheSizeOnACall() async throws {
        let rig = VoiceRig()
        rig.extensionID = "voice-poster-" + UUID().uuidString
        let asked = Asked()
        let gate = PosterGate()
        rig.avatarPoster = { version in
            asked.versions.append(version)
            await gate.wait()
            return version == "broken" ? Data("no picture".utf8) : Self.png
        }
        let call = rig.call(surface: .call)
        await call.begin()
        let socket = try #require(rig.socket)
        socket.deliver(#"{"type":"ready","protocol":2,"features":["avatar"],"input_rate":16000,"output_rate":24000,"avatar":{"state":"starting","token":"t","poster":"v1","video":{"width":448,"height":768}}}"#)
        let avatar = try #require(call.avatar)
        #expect(avatar.poster == .loading, "known, loading: its backdrop, not the own picture")
        #expect(avatar.poster.covers)
        #expect(abs(avatar.aspect - Self.portrait.aspect) < 1e-9)
        await gate.open()
        try await until { avatar.poster.image != nil }
        #expect(avatar.poster.image?.version == "v1")
        #expect(avatar.poster.image?.size == VoiceAvatarVideoSize(width: 7, height: 12))
        #expect(asked.versions == ["v1"])
        // The same version again (a state change) fetches nothing; a frame without `video` keeps the size said.
        socket.deliver(#"{"type":"avatar","state":"live","poster":"v1"}"#)
        #expect(asked.versions == ["v1"])
        #expect(abs(avatar.aspect - Self.portrait.aspect) < 1e-9)
        // A new version loads behind the one shown; one that is no picture: the own picture, nothing kept.
        await gate.close()
        socket.deliver(#"{"type":"avatar","state":"live","poster":"broken"}"#)
        #expect(avatar.poster.image?.version == "v1", "the shown one stays while the next loads")
        await gate.open()
        try await until { avatar.poster == .failed }
        #expect(!avatar.poster.covers)
        // None any more: none shows.
        socket.deliver(#"{"type":"avatar","state":"live","poster":"v1"}"#)
        try await until { avatar.poster.image != nil }
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        #expect(avatar.poster == .none)
        call.end(.user)
    }

    /// The last poster shows at once on the next call that names the same version, and is forgotten when one names none.
    @Test func theLastPosterIsKeptForTheNextCall() async throws {
        let rig = VoiceRig()
        rig.extensionID = "voice-kept-" + UUID().uuidString
        let asked = Asked()
        rig.avatarPoster = { version in
            asked.versions.append(version)
            return Self.png
        }
        let ready = #"{"type":"ready","protocol":2,"features":["avatar"],"input_rate":16000,"output_rate":24000,"avatar":{"state":"starting","token":"t","poster":"v1"}}"#
        let first = rig.call(surface: .call)
        await first.begin()
        try #require(rig.socket).deliver(ready)
        let avatar = try #require(first.avatar)
        try await until { avatar.poster.image != nil }
        first.end(.user)
        let second = rig.call(surface: .call)
        await second.begin()
        try #require(rig.socket).deliver(ready)
        #expect(second.avatar?.poster.image?.version == "v1", "at once, from the kept one")
        #expect(asked.versions.count == 1)
        second.end(.user)
        let third = rig.call(surface: .call)
        await third.begin()
        try #require(rig.socket).deliver(#"{"type":"ready","protocol":2,"features":["avatar"],"input_rate":16000,"output_rate":24000,"avatar":{"state":"starting","token":"t"}}"#)
        #expect(third.avatar?.poster == VoiceAvatarPosterState.none)
        third.end(.user)
        let fourth = rig.call(surface: .call)
        await fourth.begin()
        try #require(rig.socket).deliver(ready)
        #expect(fourth.avatar?.poster == .loading, "forgotten: fetched again")
        fourth.end(.user)
    }

    /// The box follows the pictures' own size once one shows (a keyframe can change it), and a new connection starts
    /// from what its `ready` says.
    @Test func theBoxFollowsThePicturesSize() async throws {
        let rig = VoiceRig()
        let call = rig.call(surface: .call)
        await call.begin()
        let socket = try #require(rig.socket)
        socket.deliver(#"{"type":"ready","protocol":2,"features":["avatar"],"input_rate":16000,"output_rate":24000,"avatar":{"state":"starting","token":"t","video":{"width":448,"height":768}}}"#)
        let avatar = try #require(call.avatar)
        avatar.setSeen(true)
        socket.deliver(#"{"type":"avatar","state":"live"}"#)
        let decoder = try #require(rig.decoders.last)
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 0))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        decoder.picture(VoiceMediaStamp(generation: 0, micros: 200_000))
        _ = avatar.picture()
        rig.avatarNow += 0.2
        _ = avatar.picture()
        #expect(avatar.decodedSize == VoiceAvatarVideoSize(width: 2, height: 2), "the fake decoder's pictures are 2 x 2")
        #expect(avatar.aspect == 1)
        call.end(.user)
    }

    // MARK: Helpers

    /// A 7 x 12 PNG of one flat colour: a portrait poster's shape.
    private static let png: Data = {
        let ctx = CGContext(data: nil, width: 7, height: 12, bitsPerComponent: 8, bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(),
                            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        ctx.setFillColor(CGColor(red: 0, green: 0.5, blue: 0.55, alpha: 1))
        ctx.fill(CGRect(x: 0, y: 0, width: 7, height: 12))
        let data = NSMutableData()
        let dest = CGImageDestinationCreateWithData(data, "public.png" as CFString, 1, nil)!
        CGImageDestinationAddImage(dest, ctx.makeImage()!, nil)
        CGImageDestinationFinalize(dest)
        return data as Data
    }()

    private func until(_ condition: () -> Bool, timeout: Duration = .seconds(5)) async throws {
        let clock = ContinuousClock()
        let deadline = clock.now + timeout
        while !condition() {
            guard clock.now < deadline else {
                Issue.record("timed out")
                return
            }
            try await Task.sleep(for: .milliseconds(10))
        }
    }
}

/// The poster versions a call asked for.
@MainActor private final class Asked {
    var versions: [String] = []
}

/// Holds a poster's fetch until the test lets it go.
private actor PosterGate {
    private var opened = false
    private var waiting: [CheckedContinuation<Void, Never>] = []

    func close() { opened = false }

    func open() {
        opened = true
        for w in waiting { w.resume() }
        waiting = []
    }

    func wait() async {
        if opened { return }
        await withCheckedContinuation { waiting.append($0) }
    }
}
