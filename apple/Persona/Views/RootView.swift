import MarkdownUI
import BeautifulUI
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model
    /// The system's text size, before Small / Standard / Large moves it. On iOS the windows' own size is capped
    /// (`WindowTextSize`), so the environment no longer says what the system's is once that has run: the system's is
    /// read from UIKit and kept here; until then the environment's is the system's.
    @Environment(\.dynamicTypeSize) private var environmentTypeSize
    #if os(iOS)
    @State private var systemSize: DynamicTypeSize?
    private var systemTypeSize: DynamicTypeSize { systemSize ?? environmentTypeSize }
    #else
    private var systemTypeSize: DynamicTypeSize { environmentTypeSize }
    #endif
    /// How far down the toasts outside the shell's window start: below the navigation bar's buttons, as the shell's do,
    /// not on them (the owner asked, #138: a toast covered Back). The Mac's stay at the top of the window.
    private var toastClearance: CGFloat {
        #if os(iOS)
        ShellNavigationClearance.needed(at: Theme.interfaceTypeSize(model.textSize.applied(to: systemTypeSize)))
        #else
        0
        #endif
    }
    @Environment(\.horizontalSizeClass) private var widthClass
    /// This window's composer picks (`AssistantStarterPicks`, #24916): the Assistant page and Health's own place, which
    /// in the Tab Bar layout is pushed inside More, read one set. Held here so a window has one, and two windows
    /// (visionOS, which declares several scenes) do not share it.
    @State private var starterPicks = AssistantStarterPicks()
    #if os(iOS)
    /// The Agents page's New Session sheet (`\.newAgentShown`), here so a fold or an unfold keeps it (#2836).
    @State private var newAgentShown = false
    /// The tree this window shows now (`\.shownTree`).
    @State private var shownTree = ShownTree()
    /// Active Place / pushed Agent carryover across `ShellView` <-> `SidebarRoot` fold/unfold swaps (#22225).
    @State private var foldNav = FoldNavigationState()
    @Environment(\.scenePhase) private var phase
    /// The window's width class when the app was last the active one: what its pages keep while it is away (#2836,
    /// `heldWidthClass`).
    @State private var activeWidthClass: UserInterfaceSizeClass?
    #endif
    #if DEBUG
    /// `-swapTreeAt <seconds>`: the shell for a moment that long after launch and back, the tree swap a fold and an
    /// unfold make, on any simulator; only this view's choice flips, as before #2836 (a real fold changes the pages' own
    /// width class too). With `-swapTreeAway YES` the whole app's width class flips instead, from above this view
    /// (`TreeSwapFlip`), while the app counts as away, as while iOS takes its snapshots: nothing is built again
    /// (`heldWidthClass`, `probe.tree-inner`). With `-swapTreeWhole YES` the whole app's flips while it is active: a real
    /// fold and unfold, the pages' own width class with it (#2836).
    @State private var flipped = false
    /// The flips it made, and the swaps between the shell and the tabs (`probe.tree`, `-probes YES`): a test that needs
    /// the tree built again checks it was (#2626), one that needs it kept checks it was not (#2836).
    @State private var swaps = TreeSwaps()
    /// `-swapTreeAway YES`: the app counts as away while the width is flipped.
    @State private var away = false
    #else
    private let flipped = false
    private let away = false
    #endif

    #if os(iOS)
    /// Settings › Appearance › Sidebar (#6332, #4206): Merged or Separate; empty, nothing picked (`NavigationLayout.effective`).
    @StoredValue(NavigationLayout.key) private var navigation = ""
    #endif

    /// The Sidebar layout instead of the shell or the tabs (#6332): one root at every width, the drawer on a phone's
    /// width and the column beside the page at regular width (`ChatsView` under `\.unifiedSidebar`).
    private var usesSidebar: Bool {
        #if os(iOS)
        // Nothing picked: Merged where wide, the shell at compact width (#4206).
        NavigationLayout.offered
            && NavigationLayout.effective(picked: navigation, regular: !((heldWidthClass ?? widthClass) == .compact || flipped)) == .sidebar
        #else
        false
        #endif
    }

    /// The shell is the root: the iPhone's width in the Separate layout.
    private var showsShell: Bool { usesShell && !usesSidebar }

    /// The iPhone-width shell; regular-width and other platforms keep their own navigation. In the Sidebar layout the
    /// same width is its drawer's (`showsShell`).
    private var usesShell: Bool {
        #if os(visionOS)
        // Apple Vision Pro keeps the tabs, as the system's ornament (VisionShell), whatever the window's width.
        return false
        #elseif os(iOS)
        return (heldWidthClass ?? widthClass) == .compact || flipped
        #endif
    }

    #if os(iOS)
    /// The width class the app's pages are given instead of the window's (#2836); nil, the window's. iOS snapshots an app
    /// on its way to the background in other widths (iPhone Duo open: the outer screen's), and the whole tree was built
    /// again for it (the shell for the tabs, a stack for a split, a drawer for a column), losing what each part kept (an
    /// open sheet such as New Agent with what was typed in it, uploads under way, what was picked); and again on the way
    /// back. While the app is away, its pages keep the width class it had while it was the active one; back, they take
    /// the window's (folded meanwhile, the shell). Read in the same update as the phase: a width that changes with it
    /// does not get a turn.
    private var heldWidthClass: UserInterfaceSizeClass? { isAway ? activeWidthClass : nil }

    /// Not the active app (inactive, in the background), or a test says so (`-swapTreeAway`).
    private var isAway: Bool { phase != .active || away }
    #endif

    /// The shell or the tabs are on screen: not the welcome page, the engine step, the checklist after pairing (the same
    /// branches as `body`) or an extension's page in their place.
    private var pagesShown: Bool {
        model.isPaired && model.pairingEngineMachine == nil && !model.showsChecklist && model.extensionOpen == nil
    }

    /// The shell is on screen, and with it its toast window (`ToastWindow`): not on the welcome page, the engine step or
    /// the checklist after pairing (the same branches as `body`).
    private var shellShown: Bool { showsShell && model.isPaired && model.pairingEngineMachine == nil && !model.showsChecklist }

    /// The tabs are on screen at regular width (iPad, iPhone Duo open), with a toast window of
    /// their own (`ToastWindowHook`): the same branches as `body`, with no extension page in the app's place.
    private var tabsToastWindow: Bool {
        #if os(iOS)
        !showsShell && model.isPaired && model.pairingEngineMachine == nil && !model.showsChecklist && model.extensionOpen == nil
        #else
        false
        #endif
    }

    /// The toasts are drawn in this view's overlay: where no toast window is up (the welcome page, the engine step, the
    /// checklist, an extension page in the app's place, the Mac, Apple Vision Pro).
    private var overlayToasts: Bool { model.extensionOpen != nil || !(shellShown || tabsToastWindow) }

    typealias Body = AnyView

    var body: AnyView {
        AnyView(content)
    }

    // Keep the shell choice in a computed child view. Body has a direct, small witness, avoiding the opaque conditional
    // tree's View.Body resolution in the iOS 27 TestFlight crash after applying the template.
    @ViewBuilder private var content: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("RootView")
        #endif
        let extensionSource = ExtensionSlots.source(model)
        Group {
            if let ref = model.pairingEngineMachine {
                PairingEngineView(ref: ref)
            } else if model.isPaired, model.showsChecklist {
                // Just paired: what the main conversation still needs, before the app (#4195).
                OnboardingChecklistView()
            } else if model.isPaired {
                #if os(visionOS)
                RootTabs().visionShell()
                #elseif os(iOS)
                if NativeTemplateStore.shared.enabled {
                    AgentConsoleRoot()
                        .id("agent-console")
                        .background { ToastWindowHook() }
                        .modifier(BuiltTreeRoot())
                }
                else if usesSidebar { SidebarRoot().background { ToastWindowHook() }.modifier(BuiltTreeRoot()) }
                else if usesShell { ShellView().modifier(BuiltTreeRoot()) }
                else { RootTabs().background { ToastWindowHook() }.modifier(BuiltTreeRoot()) }
                #endif
            } else {
                WelcomeView()
            }
        }
        #if DEBUG && os(iOS)
        .background { InnerWidthProbe() } // below the held width class, across the branches
        #endif
        .environment(starterPicks)
        .task(id: model.checklistPending && model.hubFeatures.contains(AssistantReadiness.feature)) {
            if model.checklistPending { await model.refreshReadiness() }
        }
        // The plugins' main-navigation entries and cards, for Settings' badge (docs/extensions/extensions.md「UI slots」).
        .task(id: extensionSource) {
            await ExtensionSlots.shared.reload(for: extensionSource)
        }
        // Read the Inbox catalog independently, even while another extension is slow to list.
        .task(id: extensionSource) {
            await InboxItemSlots.shared.reload(for: extensionSource)
        }
        // The assistant's domain spaces, for the sidebar's Spaces section (#13500): read on every hello, cleared for
        // another hub.
        .task(id: "\(model.hub?.group ?? "")|\(model.hubHellos)") { await SpaceStore.shared.load(hub: model.hub?.group) }
        .extensionThemes()
        .extensionSystemPresentation()
        // A new style, Theme Color or persona rebuilds the whole tree (tokens are static); the open tab and chat are remembered.
        .id(model.look)
        #if os(iOS)
        // The Agents page's New Session, presented here, above the shell / tabs swap: a fold or an unfold while it is open
        // builds the page again, and the sheet went with it, what was typed in it too (#2836). It still goes when something
        // else takes the pages' place (the welcome page after unpairing, an extension's page), as it went with the page.
        .environment(\.newAgentShown, $newAgentShown)
        .sheet(isPresented: $newAgentShown) {
            NewChatView { session in
                newAgentShown = false
                model.selectedTab = .chats
                model.openChat = session.key
            }
            .id(model.look) // outlives RootView's rebuild for a new look, as Settings' sheet does
        }
        .onChange(of: pagesShown) { _, shown in
            if !shown {
                newAgentShown = false
                foldNav.clearAll()
            }
        }
        // Which tree is shown: one built before, still alive a moment after a swap, leaves the window to it.
        .environment(\.shownTree, shownTree)
        .environment(\.foldNavigation, foldNav)
        // While the app is away its pages keep the width class it had while it was the active one (#2836): the widths iOS
        // snapshots it in on its way to the background build nothing again.
        .transformEnvironment(\.horizontalSizeClass) { width in if let held = heldWidthClass { width = held } }
        .onChange(of: widthClass, initial: true) { _, now in if !isAway { activeWidthClass = now } }
        .onChange(of: isAway) { _, nowAway in if !nowAway { activeWidthClass = widthClass } }
        #endif
        #if DEBUG
        .task {
            let at = UserDefaults.standard.double(forKey: "swapTreeAt")
            guard at > 0 else { return }
            try? await Task.sleep(for: .seconds(at))
            if UserDefaults.standard.bool(forKey: "swapTreeAway") {
                away = true
                try? await Task.sleep(for: .milliseconds(200)) // away first, as the snapshots come after the phase
                TreeSwapDebug.shared.compact = true
                try? await Task.sleep(for: .seconds(1))
                TreeSwapDebug.shared.compact = false
                try? await Task.sleep(for: .milliseconds(200))
                away = false
            } else if UserDefaults.standard.bool(forKey: "swapTreeWhole") {
                TreeSwapDebug.shared.compact = true
                try? await Task.sleep(for: .seconds(1))
                TreeSwapDebug.shared.compact = false
            } else {
                flipped = true
                try? await Task.sleep(for: .seconds(1))
                flipped = false
            }
            swaps.count += 1
        }
        .onChange(of: showsShell) { swaps.rebuilt += 1 }
        .screenProbe("tree", swaps)
        .confirmationDialogLabelProbe()
        // LookBlink drives UIWindowScene overrides, so it only exists on iOS and visionOS.
        .task { await LookBlink.run() }
        #endif
        .tint(Theme.accent)
        .fontDesign(model.style.fontDesign)
        // The interface stops at xxxLarge; reading content takes the chosen size on to AX5 (`readingContent()`).
        .dynamicTypeSize(Theme.interfaceTypeSize(model.textSize.applied(to: systemTypeSize)))
        .environment(\.shellBaseTypeSize, Theme.interfaceTypeSize(model.textSize.applied(to: systemTypeSize)))
        .environment(\.readingTypeSize, model.textSize.applied(to: systemTypeSize))
        .buiTheme(.persona())
        // No scroll bars anywhere (2026-10-31, the user: they look bad); the environment reaches every ScrollView,
        // List and sheet below. UIKit scroll views (MonoTextView, the terminal, web views) turn theirs off themselves.
        .scrollIndicators(.hidden)
        .markdownInlineImageProvider(MathInlineImages()).markdownImageProvider(WebMarkdownImages()) // inline formulas in every Markdown (MathMarkdown)
        // On iOS the shell and the tabs show the toasts in a window of their own (`ToastWindow`), over their covers and
        // sheets too: drawn here, the tabs' Saved to Photos was under the image viewer and the share card (#1492). Where
        // there is no such window they are drawn here: a pairing link that failed on the welcome page said nothing (#4273).
        .overlay(alignment: .top) { if overlayToasts { ToastOverlay().padding(.top, toastClearance) } }
        #if os(iOS)
        // Save to Files downloads the app was killed in the middle of go on as it starts, and offer Save to Files here
        // when each is whole, whatever page is in front (#37542).
        .task { await SavedDownloads.shared.resume(model) }
        .fileMover(isPresented: Binding(get: { SavedDownloads.shared.saving != nil }, set: { if !$0 { SavedDownloads.shared.saved() } }),
                   file: SavedDownloads.shared.saving) { _ in SavedDownloads.shared.saved() }
        #endif
        // Persistent Demo Mode strip (#25136, Guideline 2.1(a)): labels the bundled sample data on every screen and
        // offers one-tap exit back to the pairing page. Demo Mode is only reachable from the unpaired WelcomeView.
        .modifier(DemoStripAbove(shown: model.isDemo))
        // Settings › Appearance › Light & Dark on this scene's window (and any other open one) as it first shows.
        .onAppear {
            model.colorScheme.apply()
            #if DEBUG || PERF_SIGNPOST
            PerfTrace.firstFrame()
            #endif
            #if os(iOS) && canImport(Sentry)
            SDKTelemetry.firstFrameShown() // the Sentry SDK, when it is to run, starts once this frame is out (#35649)
            #endif
        }
        #if os(iOS)
        // The interface's cap on the windows' text size, so sheets and covers are capped too (`WindowTextSize`).
        .onAppear { WindowTextSize.apply(); systemSize = WindowTextSize.system }
        .onReceive(NotificationCenter.default.publisher(for: UIContentSizeCategory.didChangeNotification)) { _ in
            WindowTextSize.apply(); systemSize = WindowTextSize.system
        }
        #endif
        // The Theme Color on the windows too, for what UIKit draws in the window's tint (Settings' row icons, `WindowTint`).
        .onChange(of: model.look, initial: true) { WindowTint.apply() }
        #if DEBUG || PERF_SIGNPOST
        .task { MainThreadWatchdog.shared.start() }
        #endif
        #if DEBUG
        .overlay(alignment: .bottomTrailing) { PerfCountProbe() }
        // UI tests see the small window (VNC in picture in picture, #1343), which is the system's.
        .overlay(alignment: .topLeading) {
            if model.liveScreen?.smallWindow != nil {
                Color.clear.frame(width: Theme.Size.hairline, height: Theme.Size.hairline)
                    .accessibilityElement().accessibilityLabel("VNC 小窗开着").accessibilityIdentifier("vnc-pip-on") // i18n-ignore
            }
        }
        .screenProbe("connection", ConnectionShown(shown: "\(model.connection.shown)", network: model.connection.networkUp))
        #if os(iOS)
        // Hub transcription's store (#3862 phase 5): the mode, the socket, the hub's lines and the fallback, for UI tests;
        // a view of its own, so its changes redraw only it.
        .overlay(alignment: .topLeading) { if ScreenProbe.enabled { MeetingTranscriptionProbe() } }
        #endif
        .htmlCardSample()
        .voiceOrbSample()
        .closeoutSample()
        .botmuxSample()
        .modifier(ModuleDebugSamples())
        #endif
        .alert("Claude Wants to Act on Your iPhone", isPresented: Binding(
            get: { model.pendingConfirmation != nil },
            // Gone without an answer: Deny for the one this alert showed. Its own button may have answered it already,
            // and the next one may be on screen by the time this comes: that one is not touched (#4456).
            set: { [shown = model.pendingConfirmation?.id] in if !$0, let shown { model.phoneConfirmations.answer(shown, false) } }
        ), presenting: model.pendingConfirmation) { c in
            Button("Allow [Notification Actions ce7ef2]") { model.phoneConfirmations.answer(c.id, true) }
            Button("Deny", role: .cancel) { model.phoneConfirmations.answer(c.id, false) }
        } message: { c in
            Text(c.summary)
        }
        .sendRefusalAlert(model)
        // Add Computer / Confirm Computer from anywhere (the readiness card's add_computer / confirm_computer, the Agents list).
        .addComputerPresentation()
        .loadsChannels() // the names under a message that came in from a channel (「来自 微信」)
        .onChange(of: MessagesPreference.shared.shows) { _, enabled in
            if !enabled, model.selectedTab == .messages { model.selectedTab = .assistant }
        }
    }
}

@MainActor private struct RootTabs: View {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    @State private var pad = PadRouter()
    /// The Separate layout's tabs in the new look (#4206): each its own part of the one sidebar's column, its own
    /// selection, beside its own page.
    @State private var personaPart = UnifiedSidebar(part: .persona)
    @State private var agentsPart = UnifiedSidebar(part: .agents)
    /// Where the system puts its bars down the side (the open iPhone Duo on its side): the columns' top margin there.
    @State private var barEdge: HorizontalEdge?
    #endif

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("RootTabs")
        #endif
        TabView(selection: Binding(get: { model.selectedTab }, set: { model.selectHomeTab($0) })) {
            #if os(iOS)
            AssistantRootTab(part: personaPart)
            AgentsRootTab(part: agentsPart)
            #else
            AssistantRootTab()
            AgentsRootTab()
            #endif
            if MessagesPreference.shared.shows { MessagesRootTab() }
            #if !os(iOS)
            InboxRootTab()
            SettingsRootTab()
            #endif
        }
        #if os(iOS)
        .environment(\.splitSideBars, barEdge != nil) // the columns' top margin under side bars (#4853)
        .readsVerticalBarEdge($barEdge)
        .modifier(PadRoutes(router: pad))
        .onAppear { agentsPart.linedUpWith = personaPart } // one head line on both tabs (#8596)
        #endif
    }
}

#if os(iOS)
/// The Sidebar layout at regular width (Settings › Appearance › Navigation, #6332; docs/apple/ios.md「Sidebar layout」): the
/// Agents page's split with the whole sidebar as its list column (`UnifiedSidebarColumn`) and the Persona conversation
/// as the page beside it, every pick in the sidebar opening over that. The iPad's routes and Settings as the tabs'
/// (`PadRouter`, `PadRoutes`), with a route to Persona going back to the conversation.
@MainActor private struct SidebarRoot: View {
    @State private var pad = PadRouter(unified: true)
    @State private var unified = UnifiedSidebar()
    /// Where the system puts its bars down the side (the open iPhone Duo on its side); nil across the top.
    @State private var barEdge: HorizontalEdge?

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SidebarRoot")
        #endif
        ChatsView()
            .environment(\.unifiedSidebar, unified)
            .environment(\.splitSideBars, barEdge != nil) // the columns' top margin there (#4853)
            .readsVerticalBarEdge($barEdge)
            .modifier(PadRoutes(router: pad))
    }
}

/// Where the iPad's routes to Inbox and Settings land without their tabs: every route in the app still
/// sets `AppModel.selectedTab` (notifications, Siri, the inbox's rows…). `.mail` opens the inbox on the Persona tab's page,
/// beside its sidebar; `.settings` the sheet, over the tab that was in front. As the iPhone's shell does (`ShellState.route`).
@MainActor @Observable final class PadRouter: TabRouter {
    /// What the Persona tab is asked to show; `serial` makes the same request count twice.
    private(set) var request: (page: ShellPage, serial: Int)?
    /// Taken once by the Assistant stack beside the shared sidebar.
    var sidebarDirectionAgent: SessionKey?
    /// The tab in front, for Settings to go back to.
    @ObservationIgnored private var front = AppTab.assistant
    /// The Sidebar layout (#6332): no tabs, one page beside the sidebar. A route to Persona goes back to the conversation
    /// (an Agent's chat or a place may be in front), and Messages opens beside the sidebar.
    @ObservationIgnored let unified: Bool
    /// Set while this router sets the tab itself: that new tab is only noted, not routed again (Inbox, then Persona,
    /// would otherwise go back from the inbox it just opened).
    @ObservationIgnored private var settingTab = false

    init(unified: Bool = false) {
        self.unified = unified
    }

    func show(_ page: ShellPage) {
        request = (page, (request?.serial ?? 0) + 1)
    }

    func attach(to model: AppModel) {
        model.tabRouter = self
        if unified && model.selectedTab == .assistant {
            // The sidebar starts on the conversation. Attachment leaves any fold carryover for Assistant to restore.
            front = .assistant
            return
        }
        route(model.selectedTab, in: model)
    }

    func detach(from model: AppModel) {
        guard model.tabRouter === self else { return }
        model.tabRouter = nil
    }

    func route(_ t: AppTab, in model: AppModel) {
        if settingTab { front = t; return }
        switch t {
        case .mail:
            show(.inbox)
            front = .assistant
            setTab(.assistant, in: model)
        case .settings:
            model.shellSettings = true
            setTab(front, in: model)
        case .assistant where unified:
            front = t
            show(.conversation)
        case .messages where unified:
            show(.messages)
            front = .assistant
            setTab(.assistant, in: model)
        default:
            front = t
        }
    }

    private func setTab(_ t: AppTab, in model: AppModel) {
        settingTab = true
        model.selectedTab = t
        settingTab = false
    }
}

/// Latches whether `PadRoutes` presents Settings as a `.fullScreenCover` or a `.sheet` while it is already open
/// (#22225): folding or unfolding an iPhone Duo in Merged layout flips `horizontalSizeClass`, and swapping both
/// presentation modifiers in the same update drops Settings or desyncs `model.shellSettings`.
nonisolated struct PadSettingsPresentation: Equatable, Sendable {
    enum Mode: Equatable, Sendable {
        case sheet
        case fullScreenCover
    }

    private(set) var latched: Mode?

    static func preferred(isPhone: Bool, isRegularWidth: Bool) -> Mode {
        isPhone && isRegularWidth ? .fullScreenCover : .sheet
    }

    /// Presentation mode to bind: keeps the latched mode while Settings is open, otherwise uses the current preference.
    func activeMode(isPhone: Bool, isRegularWidth: Bool) -> Mode {
        latched ?? Self.preferred(isPhone: isPhone, isRegularWidth: isRegularWidth)
    }

    /// Updates the latched mode whenever Settings opens or closes.
    mutating func update(isPresented: Bool, isPhone: Bool, isRegularWidth: Bool) {
        if isPresented {
            if latched == nil { latched = Self.preferred(isPhone: isPhone, isRegularWidth: isRegularWidth) }
        } else {
            latched = nil
        }
    }
}

/// The iPad's routes (`PadRouter`) and its Settings, on the tabs: a sheet on the iPad; on a phone (iPhone Duo open) the
/// whole window, one column across, as ChatGPT shows its account page there, not a sheet over half of it (#3701). At a
/// phone's own width (the Sidebar layout's drawer, #6332) the sheet the shell shows it in.
private struct PadRoutes: ViewModifier {
    @Environment(AppModel.self) private var model
    @Environment(\.horizontalSizeClass) private var width
    let router: PadRouter
    @State private var presentation = PadSettingsPresentation()
    private let phone = UIDevice.current.userInterfaceIdiom == .phone
    private var cover: Bool { presentation.activeMode(isPhone: phone, isRegularWidth: width == .regular) == .fullScreenCover }

    func body(content: Content) -> some View {
        @Bindable var model = model
        content
            .environment(\.padRouter, router)
            .sheet(isPresented: cover ? .constant(false) : $model.shellSettings,
                   onDismiss: {
                       presentation.update(isPresented: false, isPhone: phone, isRegularWidth: width == .regular)
                       model.consumePendingLinkSheet()
                   }) { settings.presentationSizing(.page) }
            .fullScreenCover(isPresented: cover ? $model.shellSettings : .constant(false),
                             onDismiss: {
                                 presentation.update(isPresented: false, isPhone: phone, isRegularWidth: width == .regular)
                                 model.consumePendingLinkSheet()
                             }) {
                settings
                    .environment(\.horizontalSizeClass, .compact)
                    .accessibilityAction(.escape) { model.shellSettings = false } // VoiceOver's scrub, as on a sheet
            }
            .onChange(of: model.shellSettings, initial: true) { _, presented in
                presentation.update(isPresented: presented, isPhone: phone, isRegularWidth: width == .regular)
            }
            .onAppear { router.attach(to: model) }
            // Not for Settings' cover, which takes the tabs off the window: a route asked meanwhile (Settings itself, from
            // an extension's link) waited for it to close and opened it again.
            .onDisappear { if !model.shellSettings { router.detach(from: model) } }
    }

    /// It outlives RootView's rebuild for a new look, so its identity follows the look too.
    private var settings: some View {
        SettingsView()
            .environment(\.settingsSheet, true)
            .id(model.look)
    }
}

extension EnvironmentValues {
    /// Set on the iPad's tabs, where Inbox and Settings live in Persona's sidebar; nil elsewhere.
    @Entry var padRouter: PadRouter?
}

#endif

/// One tree RootView builds: the shell or the tabs, built again by a fold or an unfold, and by a new look.
@MainActor final class BuiltTree {
    /// Lazy so constructing `BuiltTree` as a `@State` initial value stays trivial (performance.md P3).
    lazy var id = UUID()
}

/// Pure navigation carryover across `RootView` tree swaps (`ShellView` <-> `SidebarRoot`, or `ShellView` <-> `RootTabs`)
/// when an iPhone Duo folds or unfolds (#22225).
///
/// Tracks the active open `ShellPage` (Place), any Assistant-pushed Agent chat (with its stack depth), and any
/// Sidebar-selected Agent chat. Writes from a departing tree (`tree != shown`) are rejected so teardown during a swap
/// never clears carryover state (#2836).
nonisolated struct FoldNavigationCarryover: Equatable, Sendable {
    struct PushedAgent: Equatable, Sendable {
        var key: SessionKey
        var manager: String?
        var depth: Int
        var fromDirection = false
    }

    struct AssistantRestore: Equatable, Sendable {
        var place: ShellPage?
        var agent: PushedAgent?
    }

    private(set) var place: ShellPage?
    private(set) var assistantAgent: PushedAgent?
    private(set) var sidebarAgent: SessionKey?
    private(set) var assistantOwner: UUID?
    private(set) var sidebarOwner: UUID?

    private static func isActive(tree: UUID, shown: UUID?) -> Bool {
        shown == nil || shown == tree
    }

    /// Claims ownership for a newly mounted Assistant tree and returns carryover from a prior tree (if any).
    mutating func consumeAssistantRestore(for tree: UUID, shown: UUID?) -> AssistantRestore? {
        guard Self.isActive(tree: tree, shown: shown) else { return nil }
        guard assistantOwner != tree else { return nil }
        let previous = assistantOwner
        assistantOwner = tree
        guard previous != nil else { return nil }
        guard place != nil || assistantAgent != nil else { return nil }
        return AssistantRestore(place: place, agent: assistantAgent)
    }

    /// Claims assistant ownership without restoring stale Place/Agent state (e.g. when unfolding from Agents tab).
    mutating func claimAssistantWithoutRestore(for tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown) else { return }
        assistantOwner = tree
        place = nil
        assistantAgent = nil
    }

    /// Claims ownership for a newly mounted Shell/Agents tree and returns a Sidebar-selected Agent from a prior tree.
    mutating func consumeSidebarAgent(for tree: UUID, shown: UUID?) -> SessionKey? {
        guard Self.isActive(tree: tree, shown: shown) else { return nil }
        guard sidebarOwner != tree else { return nil }
        let previous = sidebarOwner
        sidebarOwner = tree
        guard previous != nil else { return nil }
        return sidebarAgent
    }

    /// Peeks whether a prior tree left `.messages` as the active Place (for `ShellView` tab selection on fold).
    func pendingMessagesPlace(for tree: UUID, shown: UUID?) -> Bool {
        guard Self.isActive(tree: tree, shown: shown), assistantOwner != nil, assistantOwner != tree else { return false }
        return place == .messages && assistantAgent == nil
    }

    /// Records the active Place (`nil` on Main Chat). Ignored from a departing or not-yet-claimed tree.
    mutating func recordPlace(_ page: ShellPage?, tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown) else { return }
        if assistantOwner == nil { assistantOwner = tree }
        guard assistantOwner == tree else { return }
        place = page
        if page != nil { sidebarAgent = nil }
    }

    /// Records an Agent chat pushed onto Assistant's stack (e.g. from Main Chat, QuestionDock, To-dos, or Inbox).
    mutating func recordAssistantAgent(key: SessionKey, manager: String?, depth: Int, fromDirection: Bool = false,
                                       tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown) else { return }
        if assistantOwner == nil { assistantOwner = tree }
        guard assistantOwner == tree else { return }
        assistantAgent = PushedAgent(key: key, manager: manager, depth: max(1, depth), fromDirection: fromDirection)
        sidebarAgent = nil
    }

    /// Updates pushed-agent carryover when Assistant's path depth shrinks (clears once popped below push depth).
    mutating func assistantPathDepthChanged(_ depth: Int, tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown), assistantOwner == tree else { return }
        if let pushed = assistantAgent, depth < pushed.depth {
            assistantAgent = nil
        }
    }

    /// The wide direction Agent sits outside the value path, which can switch roots without changing depth.
    mutating func dismissDirectionAgent(_ key: SessionKey, tree: UUID, shown: UUID?) {
        if let agent = assistantAgent, agent.fromDirection, agent.key == key {
            assistantPathDepthChanged(0, tree: tree, shown: shown)
        }
    }

    /// Clears Assistant Place and pushed-Agent carryover when the user returns to Main Chat.
    mutating func clearAssistant(tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown), assistantOwner == tree else { return }
        place = nil
        assistantAgent = nil
    }

    /// Records an Agent chat selected as the root of `SidebarRoot` (where `selectedTab` stays `.assistant`).
    mutating func recordSidebarAgent(_ key: SessionKey?, tree: UUID, shown: UUID?) {
        guard Self.isActive(tree: tree, shown: shown) else { return }
        if sidebarOwner == nil { sidebarOwner = tree }
        guard sidebarOwner == tree else { return }
        sidebarAgent = key
        if key != nil {
            place = nil
            assistantAgent = nil
            assistantOwner = tree
        }
    }

    /// Clears all carryover (hub/assistant switch, unpair, or explicit override).
    mutating func clearAll() {
        place = nil
        assistantAgent = nil
        sidebarAgent = nil
    }
}

/// Unobserved per-window holder for `FoldNavigationCarryover` kept on `RootView` above swapped trees (P3, P5).
@MainActor final class FoldNavigationState {
    lazy var carryover = FoldNavigationCarryover()

    func consumeAssistantRestore(tree: BuiltTree?, shown: ShownTree?) -> FoldNavigationCarryover.AssistantRestore? {
        guard let tree else { return nil }
        return carryover.consumeAssistantRestore(for: tree.id, shown: shown?.tree?.id)
    }

    func claimAssistantWithoutRestore(tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.claimAssistantWithoutRestore(for: tree.id, shown: shown?.tree?.id)
    }

    func consumeSidebarAgent(tree: BuiltTree?, shown: ShownTree?) -> SessionKey? {
        guard let tree else { return nil }
        return carryover.consumeSidebarAgent(for: tree.id, shown: shown?.tree?.id)
    }

    func pendingMessagesPlace(tree: BuiltTree?, shown: ShownTree?) -> Bool {
        guard let tree else { return false }
        return carryover.pendingMessagesPlace(for: tree.id, shown: shown?.tree?.id)
    }

    func recordPlace(_ page: ShellPage?, tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.recordPlace(page, tree: tree.id, shown: shown?.tree?.id)
    }

    func recordAssistantAgent(key: SessionKey, manager: String?, depth: Int, fromDirection: Bool = false,
                              tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.recordAssistantAgent(key: key, manager: manager, depth: depth, fromDirection: fromDirection,
                                       tree: tree.id, shown: shown?.tree?.id)
    }

    func assistantPathDepthChanged(_ depth: Int, tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.assistantPathDepthChanged(depth, tree: tree.id, shown: shown?.tree?.id)
    }

    func dismissDirectionAgent(_ key: SessionKey, tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.dismissDirectionAgent(key, tree: tree.id, shown: shown?.tree?.id)
    }

    func clearAssistant(tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.clearAssistant(tree: tree.id, shown: shown?.tree?.id)
    }

    func recordSidebarAgent(_ key: SessionKey?, tree: BuiltTree?, shown: ShownTree?) {
        guard let tree else { return }
        carryover.recordSidebarAgent(key, tree: tree.id, shown: shown?.tree?.id)
    }

    func clearAll() {
        carryover.clearAll()
    }
}

/// The tree a window shows now (RootView's; nil: none yet). The trees built before it live on a moment after a fold or an
/// unfold swapped the shell and the tabs (seconds, on an iPad), or a new look built them again: they leave what is asked
/// of the window to the shown one (#2836: the old Agents page took the chat the new one opened again, and opened it where
/// no one saw it).
@MainActor final class ShownTree {
    var tree: BuiltTree?
}

#if os(iOS)
/// The tree under it as one `BuiltTree` (`\.builtTree`), the window's shown one from its appearing.
private struct BuiltTreeRoot: ViewModifier {
    @Environment(\.shownTree) private var shown
    @State private var tree = BuiltTree()

    func body(content: Content) -> some View {
        content
            .environment(\.builtTree, tree)
            .onAppear { shown?.tree = tree }
    }
}
#endif

extension EnvironmentValues {
    /// RootView's `ShownTree`, and the tree a page is in: whether it is the one shown.
    @Entry var shownTree: ShownTree? = nil
    @Entry var builtTree: BuiltTree? = nil
    /// Navigation carryover across `ShellView` <-> `SidebarRoot` fold/unfold swaps (#22225).
    @Entry var foldNavigation: FoldNavigationState? = nil
    /// The Agents page's New Session sheet, presented by RootView on iOS (it outlives the tree a fold or an unfold builds
    /// again, #2836); nil, the page presents its own.
    @Entry var newAgentShown: Binding<Bool>? = nil
}

/// A tab's page, drawn again only by what it reads itself. Each tab's badge (the agents waiting, the inbox's Needs You) is read
/// by its `Tab`, and the hub changes them with nearly every push: without this the `Tab` built its page again each time,
/// the page ran its body (the Agents list's toolbar handed to UIKit again: the open ⋯ menu went back to its top while
/// choosing a machine; the open chat laid out again under the finger), TestFlight 70, docs/lessons/ios.md. The pages
/// take nothing from here, so nothing is lost.
private struct TabPage<Page: View>: View, Equatable {
    @ViewBuilder var page: () -> Page

    nonisolated static func == (a: Self, b: Self) -> Bool { true }

    var body: some View { page() }
}

@MainActor private struct AssistantRootTab: TabContent {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    /// The Persona tab's part of the one sidebar (#4206).
    let part: UnifiedSidebar
    #endif

    var body: some TabContent<AppTab> {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantRootTab")
        #endif
        Tab("Persona", systemImage: Theme.Icon.ai, value: AppTab.assistant) {
            TabPage {
                #if os(iOS)
                // The Separate layout in the new look (#4206): the one sidebar's column with Persona's part, Persona's
                // page beside it (the Agents page's split, as the Sidebar layout's), the system's tab bar kept.
                ChatsView()
                    .environment(\.unifiedSidebar, part)
                    .modifier(TabActivityScope(tab: .assistant))
                #else
                AssistantView()
                    .modifier(TabActivityScope(tab: .assistant))
                #endif
                #if PERF_SIGNPOST
                    .modifier(PerfTabMount("assistant"))
                #endif
            }
            .equatable()
        }
        .badge(model.badges.assistant ?? 0)
    }
}

@MainActor private struct AgentsRootTab: TabContent {
    @Environment(AppModel.self) private var model
    #if os(iOS)
    /// The Agents tab's part of the one sidebar (#4206).
    let part: UnifiedSidebar
    #endif

    var body: some TabContent<AppTab> {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentsRootTab")
        #endif
        Tab("Agents", systemImage: Theme.Icon.agents, value: AppTab.chats) {
            TabPage {
                ChatsView()
                #if os(iOS)
                    // The Separate layout in the new look (#4206): the one sidebar's column with the Agents' part.
                    .environment(\.unifiedSidebar, part)
                #endif
                    .modifier(TabActivityScope(tab: .chats))
                #if PERF_SIGNPOST
                    .modifier(PerfTabMount("agents"))
                #endif
            }
            .equatable()
        }
        .badge(model.badges.agents ?? 0)
    }
}

@MainActor private struct InboxRootTab: TabContent {
    var body: some TabContent<AppTab> {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("InboxRootTab")
        #endif
        Tab(String(localized: "Inbox"), systemImage: Theme.Icon.inbox, value: AppTab.mail) {
            TabPage {
                InboxView()
                    .modifier(TabActivityScope(tab: .mail))
                #if PERF_SIGNPOST
                    .modifier(PerfTabMount("inbox"))
                #endif
            }
            .equatable()
        }
        .badge(InboxStore.shared.unreadCount)
    }
}

@MainActor private struct SettingsRootTab: TabContent {
    @Environment(AppModel.self) private var model

    var body: some TabContent<AppTab> {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SettingsRootTab")
        #endif
        Tab(String(localized: "Settings"), systemImage: Theme.Icon.settings, value: AppTab.settings) {
            TabPage {
                SettingsView()
                    .modifier(TabActivityScope(tab: .settings))
                #if PERF_SIGNPOST
                    .modifier(PerfTabMount("settings"))
                #endif
            }
            .equatable()
        }
        .badge(badge) // Demo Mode is left from Settings; the plugins' entries are on it (docs/extensions/extensions.md「UI slots」, badges)
    }

    /// Demo; else what the plugins' main-navigation entries' badges add up to (only words: a dot), while Settings shows
    /// them (the default assistant current).
    private var badge: Text? {
        if model.isDemo { return Text("Demo") }
        let total = ExtensionSlots.shared.settingsTotal(model)
        if let text = CountBadge.text(total.count) { return Text(text) }
        return total.dot ? Text("•") : nil
    }
}

#if DEBUG
/// What the titles say about the link (`probe.connection`): Waiting for Network / Connecting… / Updating…, or nothing (online).
nonisolated struct ConnectionShown: Encodable, Equatable {
    var shown: String
    var network: Bool
}
#endif

@MainActor private struct MessagesRootTab: TabContent {
    var body: some TabContent<AppTab> {
        Tab(String(localized: "Messages [Quote Views 4da199]"), systemImage: Theme.Icon.messages, value: AppTab.messages) {
            TabPage {
                // First-class Messages surface alongside Persona and Agents (the system's tab bar switches tabs on iPad / open iPhone Duo).
                MessagesView().modifier(TabActivityScope(tab: .messages))
            }
            .equatable()
        }
    }
}

#if DEBUG
/// `probe.tree`: how many times `-swapTreeAt` flipped the width class (`count`), and how many times the tree went between
/// the shell and the tabs (`rebuilt`: twice for a flip while the app is active, not at all while it is away).
struct TreeSwaps: Encodable, Equatable {
    var count = 0
    var rebuilt = 0
}

/// `-swapTreeAway YES`'s flip, for the whole app (#2836): `TreeSwapFlip` gives RootView a compact width class while it is
/// set, as iOS does for its snapshots (iOS only; the Mac's RootView has no shell to swap).
@MainActor @Observable final class TreeSwapDebug {
    static let shared = TreeSwapDebug()
    var compact = false
}

#if os(iOS)
/// Above RootView (PersonaApp): `TreeSwapDebug`'s flip.
struct TreeSwapFlip: ViewModifier {
    @State private var debug = TreeSwapDebug.shared

    func body(content: Content) -> some View {
        let compact = debug.compact
        content.transformEnvironment(\.horizontalSizeClass) { width in if compact { width = .compact } }
    }
}

/// `probe.tree-inner`: how many times the pages below RootView saw their width class change; none while the app is away,
/// whatever RootView's own does (#2836).
private struct InnerWidthProbe: View {
    @Environment(\.horizontalSizeClass) private var width
    @State private var seen = InnerWidthChanges()

    var body: some View {
        Color.clear
            .frame(width: Theme.Size.line, height: Theme.Size.line)
            .allowsHitTesting(false)
            .onChange(of: width) { seen.count += 1 }
            .screenProbe("tree-inner", seen)
    }
}

struct InnerWidthChanges: Encodable, Equatable {
    var count = 0
}
#endif
#endif

/// The Demo Mode strip over the whole app, taking its own room (#25371): everything below it starts below it.
///
/// Not `.safeAreaInset(edge: .top)`, which is what this was and which reserves room nothing in the shell takes: a
/// page draws its top bar as an `.overlay(alignment: .top)` on the conversation (`AssistantView.conversationPage`),
/// and an overlay aligns to its container's edge rather than to the safe area inside it, so the strip landed on the
/// face and the Assistant | Agents switch. The room has to come out of the container, as the tab bar's does at the
/// foot (`ShellView.room`, #25140).
///
/// The stack is always there, so turning Demo Mode on and off does not rebuild the app under it; the strip is drawn
/// over its neighbour (`zIndex`), because a page below is free to spread its own background into the safe area.
private struct DemoStripAbove: ViewModifier {
    let shown: Bool

    func body(content: Content) -> some View {
        VStack(spacing: 0) {
            if shown {
                DemoModeBanner().zIndex(1)
            }
            content
        }
    }
}
