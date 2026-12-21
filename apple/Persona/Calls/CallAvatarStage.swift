#if os(iOS)
import SwiftUI

// The call's talking-head avatar in the owner's display mode (#30533, docs/apple/calls.md "The avatar's video"): one box
// shaped as the video (`VoiceAvatarLayout`), in which the assistant's own picture, the poster and the video cross-fade in
// place; the page laid around it at Full Screen (`CallScreenCovered`) and as a column (`CallScreenColumn`); the
// three-way switch that replaces Show Avatar (`CallAvatarModeSwitch`).

/// The avatar's box (#30533), wherever it shows (the call screen, an iPad's voice chat): its backdrop (the poster's edge
/// colour, else a quiet fill), the poster and the video placed by the picture's shape (`VoiceAvatarLayout.cover`, or
/// `banner`'s face and shoulders), and the assistant's own picture (`own`, given the box's size and whether it is hidden)
/// where there is neither. They cross-fade in place (`Theme.Motion.callAvatarCrossFade`): the video over the poster once
/// a picture of it shows (`VoiceAvatar.showing`), the poster or its plain backdrop while one is named (5.13: never the
/// app's own avatar while it loads), the own picture without one. The video layer is mounted only where motion is
/// allowed (Reduce Motion, Low Power Mode: the poster, still). Drawn only: what it is to a tap and VoiceOver is the
/// caller's (`VoiceAvatarBoxAccess`).
struct VoiceAvatarBox<Own: View>: View {
    let avatar: VoiceAvatar
    let place: VoiceAvatarLayout.Place
    /// Motion is allowed (`CallMotionPolicy`): the video can show.
    let motion: Bool
    /// What a tap on a picture of it does while the assistant speaks (nil: it does not speak), and the box's identifier
    /// (`VoiceAvatarBoxAccess`).
    var interrupt: (() -> Void)?
    var id = "call-avatar"
    @ViewBuilder let own: (_ box: CGSize, _ hidden: Bool) -> Own
    @State private var box: CGSize = .zero
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    /// The assistant's own picture shows in the box: neither a picture of the video nor a poster (or its backdrop).
    static func showsOwn(_ avatar: VoiceAvatar, motion: Bool) -> Bool {
        !(motion && avatar.showing) && !avatar.poster.covers
    }

    var body: some View {
        let aspect = avatar.aspect
        let picture = place == .banner ? VoiceAvatarLayout.banner(box, aspect: aspect) : VoiceAvatarLayout.cover(box, aspect: aspect)
        let poster = avatar.poster
        let filmed = motion && avatar.showing
        let shown = Self.showsOwn(avatar, motion: motion)
        let fade = reduceMotion ? nil : Theme.Motion.callAvatarCrossFade
        // The box is the size it is offered, never what it holds: a picture filling it is larger than it, and clipped.
        backdrop(poster.image?.backdrop)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .overlay(alignment: .topLeading) {
                ZStack(alignment: .topLeading) {
                    pictures(picture, poster: poster, filmed: filmed, shown: shown)
                }
            }
            .clipped()
            .onGeometryChange(for: CGSize.self) { $0.size } action: { size in
                if abs(box.width - size.width) >= 0.5 || abs(box.height - size.height) >= 0.5 { box = size }
            }
            .animation(fade, value: filmed)
            .animation(fade, value: shown)
            .animation(fade, value: poster)
            // Decided with the pictures, in this one evaluation: the element over the box and the own picture under
            // it can never both be Interrupt Voice.
            .modifier(VoiceAvatarBoxAccess(own: shown, interrupt: interrupt, id: id))
    }

    @ViewBuilder private func pictures(_ picture: CGRect, poster: VoiceAvatarPosterState, filmed: Bool, shown: Bool) -> some View {
        if let image = poster.image {
            Image(uiImage: image.image)
                .resizable()
                .interpolation(.high)
                .scaledToFit()
                .frame(width: picture.width, height: picture.height)
                .offset(x: picture.minX, y: picture.minY)
                .opacity(filmed ? 0 : 1)
                .accessibilityHidden(true)
        }
        if motion {
            CallAvatarVideo(avatar: avatar, runs: avatar.runs, fills: false)
                .frame(width: picture.width, height: picture.height)
                .offset(x: picture.minX, y: picture.minY)
                .opacity(filmed ? 1 : 0)
                .accessibilityHidden(true)
        }
        own(box, !shown)
            .frame(width: box.width, height: box.height)
            .opacity(shown ? 1 : 0)
            .accessibilityHidden(!shown)
    }

    @ViewBuilder private func backdrop(_ edge: VoiceAvatarBackdrop?) -> some View {
        if let edge {
            Color(.sRGB, red: edge.red, green: edge.green, blue: edge.blue)
        } else {
            Theme.Fill.well
        }
    }
}

/// The avatar's box on the call screen (#30533): `VoiceAvatarBox` with the call's own round picture (`CallScreenAvatar`,
/// its ring and state) where there is neither poster nor video, a tap while the assistant speaks interrupting it.
struct CallAvatarStage: View {
    let call: PersonaCall
    let avatar: VoiceAvatar
    let place: VoiceAvatarLayout.Place
    /// Motion is allowed (`CallMotionPolicy`): the video can show.
    let motion: Bool
    /// The call's details over the page: the own picture's clock stops.
    let covered: Bool
    @Environment(\.dynamicTypeSize) private var typeSize

    @Environment(AppModel.self) private var model

    var body: some View {
        // The conversation's state is read here, so only the box redraws as it changes (docs/apple/performance.md P5).
        let speaking = CallScreen.state(call, activity: .read(call, model: model)).avatar == .speaking
        let voice = speaking ? call.voice : nil
        VoiceAvatarBox(avatar: avatar, place: place, motion: motion, interrupt: voice.map { voice in { voice.interruptSpeech() } }) { box, hidden in
            CallScreenAvatar(call: call, size: ownSize(box), covered: covered || hidden, interrupts: false)
        }
    }

    /// The own picture's box at the default text size: the call screen's, at most what the box's height leaves.
    private func ownSize(_ box: CGSize) -> CGFloat {
        let scale = Theme.sizeScale(typeSize)
        guard box.height > 0, scale > 0 else { return Theme.Size.callAvatar }
        return max(Theme.Size.voiceOrb, min(Theme.Size.callAvatar, box.height * 0.6 / scale))
    }
}

/// The avatar's box to a tap and to VoiceOver (#30533): one element over the whole box, whatever it shows. While the
/// assistant speaks (`interrupt` given) it is Interrupt Voice, a tap anywhere on it stopping the voice, its value
/// "Avatar video" while a picture of the avatar or its poster shows; otherwise a picture, "Avatar video", and nothing at
/// all while the own picture shows (decorative then, as the round head is: the line under the name says the state).
/// What the box holds is hidden from VoiceOver as a whole (a container's children showed through, the round head among
/// them as a second Interrupt Voice), so VoiceOver and a tap find exactly one; the element is an overlay, so the box
/// under it (its video layer) is never rebuilt for it.
struct VoiceAvatarBoxAccess: ViewModifier {
    let own: Bool
    let interrupt: (() -> Void)?
    let id: String

    func body(content: Content) -> some View {
        let speaking = interrupt != nil
        content
            .accessibilityHidden(true)
            .overlay {
                Color.clear
                    .contentShape(.rect)
                    .onTapGesture { interrupt?() }
                    .allowsHitTesting(speaking)
                    .accessibilityElement()
                    .accessibilityLabel(speaking ? Text("Interrupt Voice") : Text("Avatar Video [Call Screen]"))
                    .accessibilityValue(speaking && !own ? Text("Avatar Video [Call Screen]") : Text(verbatim: ""))
                    .accessibilityHint(speaking ? Text("Stops only the voice; the work in progress carries on") : Text(verbatim: ""))
                    .accessibilityAddTraits(speaking ? .isButton : .isImage)
                    .accessibilityAction { interrupt?() }
                    .accessibilityIdentifier(id)
                    .accessibilityHidden(own && !speaking)
            }
    }
}

/// Full Screen (#30533): the avatar's box behind the whole page, the page's words and controls over it where they always
/// are (Minimize and the display mode at the top, the name and the call's line under them, the latest words' last two
/// lines and the round controls at the foot; never hidden), on black scrims at its top and foot so they read over any
/// picture, drawn as in dark mode. What the middle leaves is the picture's: a tap there while the assistant speaks
/// interrupts it.
struct CallScreenCovered<Top: View, Controls: View>: View {
    let call: PersonaCall
    let avatar: VoiceAvatar
    let state: CallScreenState
    let motion: Bool
    let covered: Bool
    let open: (CallDetailsSheet.Opened) -> Void
    @ViewBuilder let top: Top
    @ViewBuilder let controls: Controls
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        VStack(spacing: Theme.Space.l) {
            VStack(spacing: Theme.Space.l) {
                top
                VStack(spacing: Theme.Space.s) {
                    CallScreenName(call: call, lines: CallScreen.nameLines(typeSize)) { open(.name) }
                    CallScreenStateLine(call: call, line: state.line, emphasis: true)
                }
            }
            .modifier(CallScrimBand(edge: .top))
            Spacer(minLength: 0)
            VStack(spacing: Theme.Space.l) {
                if !state.line.isEnded {
                    CallCaptionTail(call: call) { open(.caption) }
                }
                controls
            }
            .modifier(CallScrimBand(edge: .bottom))
        }
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.l)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        // Behind the page and its safe areas: the page's size is its own, never the picture's.
        .background {
            CallAvatarStage(call: call, avatar: avatar, place: .cover, motion: motion, covered: covered)
                .ignoresSafeArea()
        }
        .environment(\.colorScheme, .dark)
    }
}

/// A dark band behind Full Screen's words (#30533), as the system's call screen and FaceTime lay their words over video:
/// solid black at `Theme.Call.scrimTop` / `scrimBottom` from the screen's edge to the far side of the words (Minimize,
/// the mode, the name and the call's line at the top; the caption and the controls at the foot), then fading over
/// `Theme.Call.scrimFade` into the picture. Sized by the words, at every text size, so they never sit on the bare
/// picture: white words over it read whatever the video shows, bright or dark. Never in a tap's way.
private struct CallScrimBand: ViewModifier {
    let edge: VerticalEdge

    func body(content: Content) -> some View {
        content.background {
            let opacity = edge == .top ? Theme.Call.scrimTop : Theme.Call.scrimBottom
            // Solid past the words by `scrimHold`, then an eased fade: no hard edge, and the picture never meets them.
            let fade = Gradient(stops: [.init(color: Theme.Call.scrim.opacity(opacity), location: 0),
                                        .init(color: Theme.Call.scrim.opacity(opacity * 0.72), location: 0.3),
                                        .init(color: Theme.Call.scrim.opacity(opacity * 0.3), location: 0.65),
                                        .init(color: Theme.Call.scrim.opacity(0), location: 1)])
            VStack(spacing: 0) {
                if edge == .bottom {
                    LinearGradient(gradient: fade, startPoint: .bottom, endPoint: .top).frame(height: Theme.Call.scrimFade)
                }
                Theme.Call.scrim.opacity(opacity)
                if edge == .top {
                    LinearGradient(gradient: fade, startPoint: .top, endPoint: .bottom).frame(height: Theme.Call.scrimFade)
                }
            }
            .ignoresSafeArea(edges: edge == .top ? .top : .bottom)
            // To the screen's sides and its edge (the page's margins), and the fade past the words toward the picture.
            .padding(.horizontal, -Theme.Space.page)
            .padding(edge == .top ? .top : .bottom, -Theme.Space.l)
            .padding(edge == .top ? .bottom : .top, -(Theme.Call.scrimHold + Theme.Call.scrimFade))
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
    }
}

/// The scrim under Minimize and the display mode over a banner's picture (#30533).
struct CallBannerScrim: View {
    var body: some View {
        LinearGradient(colors: [Theme.Call.scrim.opacity(Theme.Call.scrimBanner), Theme.Call.scrim.opacity(0)],
                       startPoint: .top, endPoint: .bottom)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// The latest words over the picture at Full Screen (#30533): their last `Theme.Call.captionLinesCovered` lines (cut at
/// the start, so the newest words show), their room kept while they are short or empty, so nothing moves as words come.
/// A tap opens every caption of the call (`CallDetailsSheet`).
private struct CallCaptionTail: View {
    let call: PersonaCall
    let open: () -> Void

    var body: some View {
        let text = CallCaptionLine.latest(call)
        Text(text ?? " ")
            .font(Theme.Font.body)
            .foregroundStyle(.primary)
            .lineLimit(Theme.Call.captionLinesCovered, reservesSpace: true)
            .truncationMode(.head)
            .multilineTextAlignment(.center)
            .frame(maxWidth: Theme.Size.readable)
            .opacity(text == nil ? 0 : 1)
            .contentShape(.rect)
            .onTapGesture { if text != nil { open() } }
            .accessibilityHidden(text == nil)
            .accessibilityAction(named: Text("Call Details"), open)
            .accessibilityIdentifier("call-caption")
    }
}

/// Side by Side on a wide page (#30533): the avatar's box as a column at the top, as wide as the picture is at the
/// page's height between 30% and 40% of the page (`VoiceAvatarLayout.columnWidth`) and as tall as the picture is at that
/// width (`columnHeight`), its corners the panel's; the words and controls beside it.
struct CallScreenColumn<Words: View>: View {
    let call: PersonaCall
    let avatar: VoiceAvatar
    let motion: Bool
    let covered: Bool
    @ViewBuilder let words: Words
    @State private var size: CGSize = .zero

    var body: some View {
        let width = VoiceAvatarLayout.columnWidth(page: size.width, height: size.height, aspect: avatar.aspect)
        HStack(alignment: .top, spacing: Theme.Space.xl) {
            CallAvatarStage(call: call, avatar: avatar, place: .column, motion: motion, covered: covered)
                .frame(width: width, height: VoiceAvatarLayout.columnHeight(width: width, room: size.height, aspect: avatar.aspect))
                .clipShape(.rect(cornerRadius: Theme.Radius.panel, style: .continuous))
            words
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .onGeometryChange(for: CGSize.self) { $0.size } action: { now in
            if abs(size.width - now.width) >= 1 || abs(size.height - now.height) >= 1 { size = now }
        }
    }
}

/// The avatar's display mode (#30533): Full Screen, Side by Side, Voice Only, the web's words, opposite Minimize on a
/// call whose extension has an avatar; it replaces Show Avatar. The system's segmented control where it fits, else a
/// round button with the same three in a menu (a narrow window or a large text size). Kept on the device for every call
/// (`VoiceAvatarPreference`); the change shows at once.
struct CallAvatarModeSwitch: View {
    let avatar: VoiceAvatar

    var body: some View {
        if avatar.negotiated {
            let mode = Binding(get: { avatar.mode }, set: { avatar.setDisplayMode($0) })
            let options = VoiceAvatarMode.allCases.map { (value: $0, label: $0.label) }
            ViewThatFits(in: .horizontal) {
                SegmentedChoice(String(localized: "Avatar Display [Call Control]"), options, selection: mode)
                    .fixedSize()
                    .accessibilityIdentifier("call-avatar-mode")
                Menu {
                    Picker(String(localized: "Avatar Display [Call Control]"), selection: mode) {
                        ForEach(VoiceAvatarMode.allCases, id: \.self) { Text($0.label).tag($0) }
                    }
                } label: {
                    ThemedIcon(Theme.Icon.callAvatarVideo)
                        .font(Theme.Font.heading)
                        .foregroundStyle(Theme.Shell.ink)
                        .scaledFrame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                        .background(Theme.Shell.roundMuted, in: .circle)
                        .tapTargetFrame()
                        .contentShape(.circle)
                }
                .accessibilityLabel(Text("Avatar Display [Call Control]"))
                .accessibilityValue(Text(avatar.mode.label))
                .accessibilityIdentifier("call-avatar-mode-menu")
            }
        }
    }
}
#endif
