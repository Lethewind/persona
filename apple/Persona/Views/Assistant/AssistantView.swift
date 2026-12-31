import BeautifulUI
import PersonaAssistant
#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif
import SwiftUI

/// The Persona tab: one personal assistant (a Claude session in ~/.persona/assistant on the hub's machine) that can reach the
/// user's computers, iPhone data, mail, company data and the knowledge base. One conversation is the main one (where the
/// user usually talks to it, and where other pages hand things to it); the others are side conversations.
struct AssistantView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.horizontalSizeClass) private var widthClass
    /// The ChatGPT-style shell (docs/apple/ios.md「New shell」): it owns the drawer, and pushes its pages here.
    @Environment(\.shell) private var shell
    @Environment(\.foldNavigation) private var foldNav
    @Environment(\.builtTree) private var builtTree
    @Environment(\.shownTree) private var shownTree
    @State private var restoredFoldNav = false
    #if os(iOS)
    /// The iPad's tabs omit Inbox and Settings: the sidebar column lists them as the shell's does.
    @Environment(\.padRouter) private var padRouter
    @StoredValue(CompactFloatingChromePrefs.enabledKey) private var compactFloatingChrome = CompactFloatingChromePrefs.enabledByDefault
    #endif
    @State private var pending: PendingStart?
    /// This page's id for a call from its new conversation (`StarterCall.page`) where there is no Sidebar layout around
    /// it (`starterPageID`): the classic layouts switch the split and the drawer inside this view, which keeps it.
    @State private var starterPage = UUID()
    /// Pages pushed by value: the shell's Inbox and Machines (and what they push themselves).
    @State private var path = NavigationPath()
    #if os(iOS)
    @State private var drawerDirectionChat: SessionKey?
    #endif
    #if os(iOS)
    /// The Sidebar layout (#6332): this page is the root of the page beside the sidebar, without a stack of its own; its
    /// pages go on that page's one path (`unifiedPath`), every place a value there, so a pick in the sidebar replaces
    /// what was over the conversation (an Agent, a page) instead of landing under it.
    @Environment(\.unifiedSidebar) private var unified
    @Environment(\.unifiedPath) private var hostPath
    @Environment(\.splitDetail) private var split
    @Environment(\.splitShowList) private var showList
    /// The inbox's accounts the split's destinations share, for the Inbox drawn as the root (#8359).
    @Environment(\.shellInboxAccounts) private var inboxAccounts
    private var embedded: Bool { unified != nil && shell == nil && hostPath != nil }
    /// The Sidebar layout on a phone: the page under the drawer (`SplitDetail.drawer`).
    private var drawerPage: Bool { embedded && split?.drawer == true }
    /// The path this page's pages are pushed on: the page beside the sidebar's in the Sidebar layout, its own otherwise.
    private var navPath: Binding<NavigationPath> { hostPath ?? $path }
    #else
    private var unified: UnifiedSidebar? { nil } // no Sidebar layout here (#9310)
    private var embedded: Bool { false }
    private var drawerPage: Bool { false }
    private var navPath: Binding<NavigationPath> { $path }
    #endif
    /// The last shell request shown (`ShellState.request`'s serial).
    @State private var handledRequest = 0
    #if os(iOS)
    @State private var handledDirectionTodo = 0
    @State private var handledDirectionTaskAgent = 0
    #endif
    /// The last first message a space's place handed over (`ShellState.spaceStart`'s serial, #24916).
    @State private var handledSpaceStart = 0
    /// The leader conversation a direction's page was just opened over from the sidebar (#11516): its becoming current
    /// is not the user leaving the page, which is already over it.
    @State private var directionLanding: SessionKey?
    /// The sidebar's place in front and the paths of the places left (docs/design/sidebar-navigation.md).
    @State private var places = ShellPlaces()
    /// A first message whose start failed (#1368): it stays on the page until it is sent again or deleted.
    @State private var failedStart = FailedStart.shared
    /// What the composer has picked for the next conversation (`AssistantStarterPicks`): the launcher, its model
    /// (#11472; set together by the starter's model menu, `StarterModesMenu`; the Mac's launcher-only pickers never set
    /// it), Health's own pair, and the effort. This window's, so Health's own place — pushed inside More in the Tab Bar
    /// layout, where it is not this page's child — picks the launcher this page then starts the conversation on
    /// (#24916).
    @Environment(AssistantStarterPicks.self) private var windowPicks: AssistantStarterPicks?
    /// Where the picks go for a page built outside `RootView`: a unit test, a preview, the debug hosting controller.
    @State private var ownPicks = AssistantStarterPicks()
    private var picks: AssistantStarterPicks { windowPicks ?? ownPicks }
    @State private var showKnowledge = false
    @State private var showRoutines = false
    @State private var showTodos = false
    /// An extension's main-navigation page opened from the sidebar (#2961).
    @State private var openedExtension: ExtensionNavRoute?
    /// Health: the health space's page (docs/assistant/health.md).
    @State private var showHealth = false
    /// A domain space's home or the new space form (#13500), presented as Health's page is.
    @State private var openedSpace: DomainSpacePage?
    /// What a space conversation's category chips take under the top bar (#13500): the conversation leaves it free.
    @State private var categoriesHeight: CGFloat = 0
    @State private var showRecordings = false
    /// The sidebar (Chat History, or a drag to the right anywhere on the page): docs/apple/ios.md「Persona top bar and sidebar」.
    @State private var drawer = AssistantDrawer()
    #if os(iOS)
    /// Regular width (iPad, iPhone Duo open; the Separate layout): the sidebar is a column beside the conversation; Chat
    /// History shows or hides it. As it was last left (`SplitListMemory`, #2624, #4206).
    @State private var columns = SplitListMemory.startsClosed(Self.listKey) ? .detailOnly : SplitColumns.shown
    /// Where the history column's shown state is kept.
    private static let listKey = "assistant.list"
    /// The history column as UIKit has it (`SplitColumnControl`).
    @State private var columnState = SplitColumnState()
    @State private var replySpeechContext = ReplySpeechContext()
    #else
    /// Regular width: the sidebar is a column beside the conversation; Chat History shows or hides it.
    @State private var columns = SplitColumns.shown
    #endif
    /// iPhone Duo's bars down the side: the top bar is the side rail, and the page's top is free.
    @Environment(\.shellRailEdge) private var railEdge
    /// The conversation's lifted message, drawn over the top bar (`MessageLiftHost`, #3188).
    @State private var liftHost = MessageLiftHost()
    #if DEBUG
    @State private var showAvatars = false
    #endif
    /// Permission mode for new conversations ("" = the launcher's own), remembered across launches.
    @StoredValue("assistant.newMode") private var starterMode = ""
    /// The effort picked for the next conversation, and the page it was picked on (`AssistantStarterPicks.effort`).
    private var starterEffort: (space: String?, value: String)? {
        get { picks.effort }
        nonmutating set { picks.effort = newValue }
    }
    private var starterLauncher: String? {
        get { picks.launcher }
        nonmutating set { picks.launcher = newValue }
    }
    private var starterModel: String? {
        get { picks.model }
        nonmutating set { picks.model = newValue }
    }
    /// The picks as bindings, for the composers that write them.
    private var starterLauncherBinding: Binding<String?> { picks.launcherBinding }
    private var starterModelBinding: Binding<String?> { picks.modelBinding }

    private var current: SessionKey? { model.assistantCurrent }

    /// The sidebar column has the shell's places (Inbox, To-dos, Machines) and Settings (the iPad, `padRouter`).
    private var padPlaces: Bool {
        #if os(iOS)
        padRouter != nil && widthClass == .regular
        #else
        false
        #endif
    }

    /// What the shell or the iPad's tabs asked this page to show.
    private var request: (page: ShellPage, serial: Int)? {
        #if os(iOS)
        if shell == nil, let padRouter { return padRouter.request }
        #endif
        return shell?.request
    }

    private var sidebarDirectionAgent: SessionKey? {
        if let shell { return shell.sidebarDirectionAgent }
        #if os(iOS)
        return padRouter?.sidebarDirectionAgent
        #else
        return nil
        #endif
    }

    #if os(iOS)
    private var directionChat: Binding<SessionKey?> {
        guard let unified else { return $drawerDirectionChat }
        @Bindable var sidebar = unified
        return $sidebar.directionAgent
    }
    #endif

    typealias Body = AnyView

    var body: AnyView {
        buildBody()
    }

    @inline(never) private func buildBody() -> AnyView {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantView")
        #endif
        if shell != nil {
            return stack.stackSegment() // the shell holds the drawer around both of its pages
        } else if embedded {
            // The Sidebar layout (#6332): the page beside the sidebar, whose stack and sidebar are the split's.
            return routed.environment(\.pushInboxChat, inboxChatPush).stackSegment()
        } else if widthClass == .regular {
            // The split keeps both columns clear of the fold when the device is partly folded.
            return NavigationSplitView(columnVisibility: $columns) {
                // One width, the other splits' (`SidebarWidth`, #4206).
                sidebar(column: true)
                    .toolbarVisibility(.hidden, for: .navigationBar)
                    .modifier(SidebarWidth())
            } detail: {
                stack
                    #if os(iOS)
                    // Slid by a finger, as the other splits' lists (`SplitColumnControl`, #4206).
                    .background {
                        SplitColumnControl(drags: true, state: columnState) { shown in
                            var t = Transaction()
                            t.disablesAnimations = true
                            withTransaction(t) { columns = shown ? SplitColumns.shown : .detailOnly }
                            SplitListMemory.keep(Self.listKey, shown: shown, state: columnState)
                        }
                    }
                    .modifier(SplitPageMin())
                    #endif
            }
            .modifier(SidebarTopFill(shown: columns != .detailOnly))
            .navigationSplitViewStyle(.balanced)
            #if os(iOS)
            // Shown or not, remembered; beside the page or over it by the width (#2624, #4206).
            .modifier(SplitListMemory(columns: $columns, key: Self.listKey, state: columnState))
            #endif
            .stackSegment()
        } else {
            // The sidebar takes the whole height, like ChatGPT's: the tab bar fades away as it comes out
            // (`AssistantDrawer.tabBar`).
            return AssistantDrawerLayout(drawer: drawer, enabled: atRoot, sidebar: { sidebar(column: false) }, page: stack)
                .stackSegment()
        }
    }

    /// The sidebar, as the drawer (compact) or as a column of the split (regular, the tab bar beside it: no Settings; on
    /// the iPad, whose tabs have neither, the shell's places and Settings as on the iPhone, `padPlaces`).
    private func sidebar(column: Bool) -> some View {
        let places = column && padPlaces
        return AssistantSidebar(current: pending == nil ? current : nil,
                                open: { key in
                                    model.pickAssistantConversation(key)
                                    pending = nil
                                    drawer.close()
                                    // The conversation, not the page pushed over it (the same one open: no change to see).
                                    if places || !atRoot { leavePlace() }
                                },
                                openDirectionAgent: { openSidebarDirectionAgent($0) },
                                newConversation: { newConversation(); drawer.close(); if places { leavePlace() } },
                                // The iPad's column: places, each keeping its stack (`show`, docs/design/sidebar-navigation.md).
                                openProfile: places ? { show(.profile) } : { drawer.close(); navPath.wrappedValue.append(AssistantProfileRootRoute()) },
                                openRoutines: places ? { show(.routines) } : { drawer.close(); showRoutines = true },
                                openKnowledge: places ? { show(.knowledge) } : { drawer.close(); showKnowledge = true },
                                openSettings: places ? { model.shellSettings = true }
                                    : column ? nil : { drawer.close(); model.selectedTab = .settings },
                                drawer: column ? nil : drawer,
                                openInbox: places ? { show(.inbox) } : nil,
                                openTodos: places ? { show(.todos) } : {
                                    // A place picked in the sidebar is taken here too (its list changes in place).
                                    _ = TodoWorkspace.shared.opening(inFront: showTodos)
                                    drawer.close()
                                    showTodos = true
                                },
                                onOverview: places ? { show(.overview) } : nil,
                                onMachines: places ? { show(.machines) } : nil,
                                openTerminal: places ? { show(.terminal) } : nil,
                                onOpenExtension: places ? { show(.extensionPage($0)) } : { r in drawer.close(); openedExtension = r },
                                openHealth: places ? { show(.health) } : { drawer.close(); enterHealth() },
                                openSpace: places ? { show(.space($0)) } : { slug in drawer.close(); enterSpace(slug) },
                                openNewSpace: places ? { show(.newSpace) } : { drawer.close(); backToRoot(); present(.newSpace) },
                                openRecordingsPage: Self.recordingsPage(places ? { show(.recordings) } : { drawer.close(); showRecordings = true }),
                                openStarred: sidebarStars,
                                openPublishedPages: { show(.publishedPages) })
    }

    private var sidebarStars: (() -> Void)? {
        #if os(iOS)
        { show(.starred) }
        #else
        nil
        #endif
    }

    /// The sidebar's Recordings: `open`s the page, which shows the recording running, else Record to start one.
    /// nil off the iPhone and iPad (the Mac records nothing).
    private static func recordingsPage(_ open: @escaping () -> Void) -> (() -> Void)? {
        #if os(iOS)
        return open
        #else
        return nil
        #endif
    }

    /// Whether the sidebar column is out beside the conversation: the split's in the Sidebar layout, this page's own else.
    private var sidebarColumnShown: Bool {
        #if os(iOS)
        if embedded { return split?.listHidden != true }
        #endif
        return columns != .detailOnly
    }

    /// Chat History: the drawer on a phone, the sidebar column beside the conversation on a wide display.
    private func toggleSidebar() {
        #if os(iOS)
        if embedded {
            // The Sidebar layout's sidebar is the split's column (#6332): it folds away and comes back from here.
            if split?.listHidden == true { showList?.show() } else { showList?.hide?() }
            return
        }
        #endif
        if let shell {
            shell.drawer.open()
        } else if widthClass == .regular {
            withAnimation(Theme.Motion.standard) { columns = columns == .detailOnly ? SplitColumns.shown : .detailOnly }
        } else {
            drawer.open()
        }
    }

    /// A phone's page (the iPhone, the open iPhone Duo): the iPhone's new conversation (`ShellHome`), not the iPad's.
    private var phonePage: Bool {
        #if os(iOS)
        UIDevice.current.userInterfaceIdiom == .phone
        #else
        false
        #endif
    }

    /// A direction chat is pushed by view, outside the value path.
    private var agentNavigationDepth: Int {
        let depth = navPath.wrappedValue.count
        #if os(iOS)
        return directionChat.wrappedValue == nil ? depth : depth + 1
        #else
        return depth
        #endif
    }

    /// Nothing pushed on the page: the sidebar's drag only works here (pushed pages have their own back swipe).
    private var atRoot: Bool {
        var pushed = showKnowledge || showRoutines || showTodos || openedExtension != nil || showHealth || showRecordings
            || openedSpace != nil
            || agentNavigationDepth != 0
        #if DEBUG
        pushed = pushed || showAvatars
        #endif
        return !pushed
    }

    /// The drawer the page slides with: the shell's, or its own.
    private var activeDrawer: AssistantDrawer {
        #if os(iOS)
        if drawerPage, let unified { return unified.drawer } // the Sidebar layout's on a phone (#6332)
        #endif
        return shell?.drawer ?? drawer
    }

    private struct ChatVisit: Hashable {
        let key: SessionKey
        let readingOwner: String?
    }

    private func readingOwner(for key: SessionKey) -> String? {
        #if os(iOS)
        guard model.usesPhoneChats, let scope = model.phoneChats.scope else { return nil }
        if let other = model.otherAssistant(of: key) {
            return PhoneChatResume.Scope(group: scope.group, account: scope.account, assistant: other.id).suffix
        }
        return scope.suffix
        #else
        return nil
        #endif
    }

    /// The stack's root page. Each branch is erased in an `@inline(never) -> AnyView` helper so cold first-render
    /// metadata never combines `ChatView` + `ShellHome` + `AssistantHome` on one stack frame (`MainPagesStackTests`).
    @inline(never) private func buildRoot() -> AnyView {
        #if DEBUG
        let _ = ShellTrace.shared.note("assistant page \(NewChatCheck.name(current, main: model.assistantMain)) pending=\(pending != nil)")
        #endif
        let content: AnyView
        if let key = current, pending == nil, !showsClearedMain {
            content = buildRootChat(key)
        } else if shell != nil || drawerPage || phonePage {
            content = buildRootShellHome()
        } else {
            content = buildRootAssistantHome()
        }
        return content
            .onChange(of: showsStarter) { _, shown in
                if !shown { model.voice?.leaveStarter(page: starterPageID) }
            }
            .stackSegment()
    }

    @inline(never) private func buildRootChat(_ key: SessionKey) -> AnyView {
        // Another assistant's conversation not listed yet: read through the manager it was opened for.
        let visit = ChatVisit(key: key, readingOwner: readingOwner(for: key))
        return ChatView(key: key, style: .assistant, itemManager: model.assistantItemManagers[key],
                        readingOwner: visit.readingOwner)
            .id(visit)
            #if os(iOS)
            .environment(\.messageLiftHost, liftHost)
            .background {
                if phonePage, atRoot, key == model.assistantMain, !activeDrawer.isOut, liftHost.menu?.lift == nil {
                    Color.clear
                        .background { ReplySpeechObserver(key: key) }
                        .modifier(ReplySpeechInputObservation(context: replySpeechContext))
                }
            }
            #endif
            // The iPad draws the shell's composer too (`ChatComposerKind.padCard`): the assistant's, as on the iPhone.
            // The Sidebar layout's phone page too: the iPhone's conversation, as in the shell (#6332).
            .environment(\.shellChat, shell != nil || ChatComposerKind.padCard || drawerPage)
            .stackSegment()
    }

    @inline(never) private func buildRootShellHome() -> AnyView {
        // A phone's page at regular width too (iPhone Duo open, either layout; #3680, #3641): the iPhone's new
        // conversation, with what needs the user over the composer. The iPad keeps `AssistantHome`.
        ShellHome(pending: shownStart, error: shownFailure?.reason, cleared: showsClearedMain, launcher: starterLauncherBinding,
                  launcherModel: starterModelBinding, mode: $starterMode,
                  effort: effortBinding(in: nil), openInbox: openFromOutside,
                  onTokenUsage: { navPath.wrappedValue.append(MachineListRoute(section: .tokens)) },
                  resend: { resend(shownFailure) }, delete: { deleteFailed(shownFailure) }, call: starterCall) { text, images in
            Task { await start(text, images) }
        }
        .onAppear {
            NewChatCheck.shared.homeAppeared()
            #if DEBUG
            ShellTrace.shared.note("home appeared")
            #endif
        }
        .stackSegment()
    }

    @inline(never) private func buildRootAssistantHome() -> AnyView {
        AssistantHome(pending: shownStart, error: shownFailure?.reason, cleared: showsClearedMain, launcher: starterLauncherBinding,
                      launcherModel: starterModelBinding, mode: $starterMode,
                      effort: effortBinding(in: nil),
                      onTokenUsage: { navPath.wrappedValue.append(MachineListRoute(section: .tokens)) },
                      resend: { resend(shownFailure) }, delete: { deleteFailed(shownFailure) }, call: starterCall) { text, images in
            Task { await start(text, images) }
        }
        .onAppear { NewChatCheck.shared.homeAppeared() }
        .stackSegment()
    }

    /// The page at the stack's root: the conversation, or in the Sidebar layout the root its sidebar picked (#8359).
    @ViewBuilder private var rootPage: some View {
        #if os(iOS)
        if embedded, let value = unified?.root.value {
            sidebarRootPage(value)
        } else {
            conversationPage
        }
        #else
        conversationPage
        #endif
    }

    /// The conversation with its top bar and the lift layer. The open iPhone Duo upright has room for the bar beside the
    /// status bar (#7682); the iPad keeps its bar where it is (#2564), and a compact page has the drawer's or the shell's.
    private var conversationPage: some View {
        conversationWithBar
            .readsStatusBarRow(enabled: phonePage && widthClass == .regular && shell == nil && !drawerPage)
    }

    private var conversationWithBar: some View {
        #if os(iOS)
        // On unfolded iPhone Duo in landscape (`split.sideBars == true`), the detail `NavigationStack`'s hidden bar
        // adds ~52 pt of phantom container top safe area, dropping the floating top bar well below the left sidebar
        // header. Match `ChatView.sideHeaderTopInset` by clearing the container top inset so
        // Persona and Agent capsules share one baseline flush with the left sidebar header.
        let pinDuoSideTop = widthClass == .regular && split?.sideBars == true
        let topBarFloatingCorner = CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: compactFloatingChrome,
            isCompactWidth: widthClass == .compact,
            sidebarIsColumn: widthClass == .regular,
            hasConversationKey: pending == nil && current != nil
        )
        #endif
        return buildRoot()
            .modifier(TopExtraBesideStatusBar(extra: currentSpace == nil ? 0 : categoriesHeight))
        // No system bar: the top bar floats over the conversation with a fog under it (it scrolls beneath).
        .toolbarVisibility(.hidden, for: .navigationBar)
        .background {
            let roots = embedded ? unified : nil
            HiddenNavBarBridge(
                active: atRoot,
                delays: HiddenNavBarBridge.rootDelays,
                requireSingleViewController: true,
                canHide: { [weak roots] in roots?.root.value == nil }
            )
        }
        .overlay(alignment: {
            #if os(iOS)
            topBarFloatingCorner ? .topLeading : .top
            #else
            .top
            #endif
        }()) {
            AssistantTopBar(key: pending == nil ? current : nil,
                            sidebarIsColumn: widthClass == .regular,
                            sidebarShown: sidebarColumnShown,
                            sidebarCounts: embedded,
                            drawerTitle: drawerPage,
                            newChatInSidebar: embedded && widthClass == .regular || padPlaces,
                            openSidebar: toggleSidebar,
                            // In a health conversation New opens Health's new conversation page, whose list has the
                            // space's past ones (#4329); elsewhere the assistant's.
                            newConversation: shell?.phoneChats == true ? newConversation : newFromTopBar,
                            openKnowledge: { if placesByValue { show(.knowledge) } else { showKnowledge = true } },
                            openProfile: { if placesByValue { show(.profile) } else { navPath.wrappedValue.append(AssistantProfileRootRoute()) } },
                            openRunHistory: { navPath.wrappedValue.append(AssistantProfileRoute.runs) })
            .modifier(BesideStatusBar())
            #if os(iOS)
            .liftBlur(host: liftHost)
            .opacity(shell?.phoneEditorOpen == true ? 0 : 1)
            .allowsHitTesting(shell?.phoneEditorOpen != true)
            .accessibilityHidden(shell?.phoneEditorOpen == true)
            #endif
        }
        // A space conversation's categories under the bar (#13500); the conversation leaves their height free.
        .overlay(alignment: .top) { spaceCategories.modifier(BesideStatusBar()) }
        .stackSegment()
        // The progress summary the hub pins is no longer drawn here (#25535): the capsule row's Summary entry opens it.
        #if os(iOS)
        .safeAreaPadding(.top, pinDuoSideTop ? SplitTopPadState.minimum : 0)
        .ignoresSafeArea(.container, edges: pinDuoSideTop ? .top : [])
        // A message pressed in the conversation, over the bar too: the whole page dims (#3188).
        .overlay { MessageLiftHostLayer(host: liftHost) }
        .environment(\.replySpeechContext, phonePage ? replySpeechContext : nil)
        #endif
    }

    private var stack: some View {
        NavigationStack(path: $path) {
            routed
        }
        .environment(\.pushInboxChat, inboxChatPush)
    }

    private var rootDestinationsModifier: some ViewModifier {
        #if os(iOS)
        AssistantRootDestinationsModifier(
            directionChat: directionChat,
            showKnowledge: $showKnowledge,
            showRecordings: $showRecordings,
            showRoutines: $showRoutines,
            showTodos: $showTodos,
            openedExtension: $openedExtension,
            showHealth: $showHealth,
            openedSpace: $openedSpace,
            path: $path,
            navPath: navPath,
            placesByValue: placesByValue,
            embedded: embedded,
            enablesClassicAgentDestinations: shell == nil && !padPlaces && !embedded,
            inboxChatPush: inboxChatPush,
            healthPage: { healthPage },
            spacePage: { spacePage($0) },
            sidebarPage: { sidebarPage($0) }
        )
        #else
        AssistantRootDestinationsModifier(
            showKnowledge: $showKnowledge,
            showRecordings: $showRecordings,
            showRoutines: $showRoutines,
            showTodos: $showTodos,
            openedExtension: $openedExtension,
            showHealth: $showHealth,
            openedSpace: $openedSpace,
            path: $path,
            navPath: navPath,
            placesByValue: placesByValue,
            embedded: embedded,
            enablesClassicAgentDestinations: shell == nil && !padPlaces && !embedded,
            inboxChatPush: inboxChatPush,
            healthPage: { healthPage },
            spacePage: { spacePage($0) },
            sidebarPage: { _ in EmptyView() }
        )
        #endif
    }

    private var requestRoutesModifier: AssistantRequestRoutesModifier {
        #if os(iOS)
        AssistantRequestRoutesModifier(
            shell: shell,
            padRouter: padRouter,
            request: request,
            sidebarDirectionAgent: sidebarDirectionAgent,
            pendingActive: pending != nil,
            atRoot: atRoot,
            places: $places,
            handledRequest: $handledRequest,
            handledDirectionTodo: $handledDirectionTodo,
            handledDirectionTaskAgent: $handledDirectionTaskAgent,
            handledSpaceStart: $handledSpaceStart,
            directionLanding: $directionLanding,
            onShow: { show($0) },
            onOpenSidebarDirectionAgent: { openSidebarDirectionAgent($0) },
            onOpenSidebarDirectionTodo: { openSidebarDirectionTodo($0, directionID: $1) },
            onOpenSidebarDirectionTaskAgent: { openSidebarDirectionTaskAgent($0) },
            onResend: { resend($0) },
            onStartInSpace: { text, images, space in Task { await start(text, images, space: space) } },
            onLeavePlace: { leavePlace() },
            onOpenDirectionPage: { openDirectionPage($0) }
        )
        #else
        AssistantRequestRoutesModifier(
            shell: shell,
            request: request,
            sidebarDirectionAgent: sidebarDirectionAgent,
            pendingActive: pending != nil,
            atRoot: atRoot,
            places: $places,
            handledRequest: $handledRequest,
            handledSpaceStart: $handledSpaceStart,
            directionLanding: $directionLanding,
            onShow: { show($0) },
            onOpenSidebarDirectionAgent: { openSidebarDirectionAgent($0) },
            onResend: { resend($0) },
            onStartInSpace: { text, images, space in Task { await start(text, images, space: space) } },
            onLeavePlace: { leavePlace() },
            onOpenDirectionPage: { openDirectionPage($0) }
        )
        #endif
    }

    private var navigationRoutesModifier: AssistantNavigationRoutesModifier {
        #if os(iOS)
        AssistantNavigationRoutesModifier(
            embedded: embedded,
            unified: unified,
            places: places,
            showTodos: $showTodos,
            showRoutines: $showRoutines,
            pending: $pending,
            activeDrawer: activeDrawer,
            activeFoldPlace: activeFoldPlace,
            agentNavigationDepth: agentNavigationDepth,
            directionChat: directionChat.wrappedValue,
            leaving: leaving,
            foldNav: foldNav,
            builtTree: builtTree,
            shownTree: shownTree,
            onClearEffort: { starterEffort = nil },
            onResetStarterPicks: {
                starterLauncher = nil
                starterModel = nil
                starterEffort = nil
            },
            onForgetPlaces: { forgetPlaces() },
            onLeavePlace: { leavePlace() },
            onRestoreFoldNavigation: { restoreFoldNavigationIfNeeded() }
        )
        #else
        AssistantNavigationRoutesModifier(
            embedded: embedded,
            places: places,
            showTodos: $showTodos,
            showRoutines: $showRoutines,
            pending: $pending,
            activeDrawer: activeDrawer,
            activeFoldPlace: activeFoldPlace,
            agentNavigationDepth: agentNavigationDepth,
            leaving: leaving,
            foldNav: foldNav,
            builtTree: builtTree,
            shownTree: shownTree,
            onClearEffort: { starterEffort = nil },
            onResetStarterPicks: {
                starterLauncher = nil
                starterModel = nil
                starterEffort = nil
            },
            onForgetPlaces: { forgetPlaces() },
            onLeavePlace: { leavePlace() },
            onRestoreFoldNavigation: { restoreFoldNavigationIfNeeded() }
        )
        #endif
    }

    private var debugRoutesModifier: AssistantDebugRoutesModifier {
        #if DEBUG && os(iOS)
        AssistantDebugRoutesModifier(
            showAvatars: $showAvatars,
            showKnowledge: $showKnowledge,
            showTodos: $showTodos,
            showHealth: $showHealth,
            showRecordings: showRecordings,
            navPath: navPath,
            placesByValue: placesByValue,
            embedded: embedded,
            unified: unified,
            activeDrawer: activeDrawer,
            onPresent: { present($0) },
            onShow: { show($0) },
            onBackToRoot: { backToRoot() },
            onOpenSidebarDirectionTodo: { openSidebarDirectionTodo($0, directionID: $1) },
            onOpenSidebarDirectionTaskAgent: { openSidebarDirectionTaskAgent($0) }
        )
        #elseif DEBUG
        AssistantDebugRoutesModifier(
            showAvatars: $showAvatars,
            showKnowledge: $showKnowledge,
            showTodos: $showTodos,
            showHealth: $showHealth,
            showRecordings: showRecordings,
            navPath: navPath,
            placesByValue: placesByValue,
            embedded: embedded,
            activeDrawer: activeDrawer,
            onPresent: { present($0) },
            onShow: { show($0) },
            onBackToRoot: { backToRoot() }
        )
        #else
        AssistantDebugRoutesModifier()
        #endif
    }

    /// The root as the stack's (or, in the Sidebar layout, the split's page's) first page: what it does there (its routes,
    /// the requests from the shell or the sidebar, the debug pages). Built from concrete `ViewModifier` stages in
    /// `AssistantRouteCoordinators.swift` to keep Debug stack frames bounded without wrapping the root in `AnyView`.
    private var routed: some View {
        rootPage
            .modifier(rootDestinationsModifier)
            .modifier(AssistantTaskRoutesModifier(
                navPath: navPath,
                taskDetailByValue: taskDetailByValue,
                leaving: leaving,
                foldNav: foldNav,
                builtTree: builtTree,
                shownTree: shownTree
            ))
            .modifier(requestRoutesModifier)
            .modifier(navigationRoutesModifier)
            .modifier(debugRoutesModifier)
            .task { await model.refreshAssistant() }
            // New Main Chat… from the top bar's menu or the sidebar's (#1762).
            .sheet(isPresented: Binding(get: { model.newMainAsked }, set: { model.newMainAsked = $0 })) { NewMainSheet() }
            #if DEBUG
            .task { // `-showNewMain YES`: the question up, for screenshots
                if UserDefaults.standard.bool(forKey: "showNewMain") { try? await Task.sleep(for: .seconds(3)); model.newMainAsked = true }
            }
            .task { // `-showClearedMain YES`: clear the main conversation once the hub offers it, for screenshots
                guard UserDefaults.standard.bool(forKey: "showClearedMain") else { return }
                let group = { model.hub?.group ?? "" }
                for _ in 0..<40 where model.assistantMain == nil
                    || !model.features(group()).contains(MainConversationActions.clearFeature) {
                    try? await Task.sleep(for: .milliseconds(250))
                }
                guard model.assistantMain != nil else { return }
                _ = await model.clearMainContext()
            }
            #endif
    }

    /// The Sidebar layout's page beside its column takes a task's detail on its path (#13156); elsewhere it is a sheet, or
    /// in regular width pushed by view from the conversation as before (`detailPresentation`).
    private var taskDetailByValue: Bool {
        #if os(iOS)
        embedded && widthClass == .regular
        #else
        false
        #endif
    }

    /// The sidebar's places push by value (`ShellRoute`, `ShellDestinations`): the iPhone shell and the iPad's column.
    private var placesByValue: Bool { shell != nil || padPlaces || embedded }

    /// Offered at the stack and registered with its destinations, so a wide split does not depend on the outer stack
    /// forwarding this environment value to its destination pages.
    private var inboxChatPush: ((InboxChatRoute) -> Void)? {
        guard placesByValue else { return nil }
        return { pushAgent($0) }
    }

    private func pushAgent(_ route: InboxChatRoute, fromDirection: Bool = false) {
        #if DEBUG
        ShellTrace.shared.note("inbox chat push place=\(String(describing: places.current))")
        #endif
        #if os(iOS)
        if fromDirection {
            directionChat.wrappedValue = route.key
        } else {
            navPath.wrappedValue.append(route)
        }
        #else
        navPath.wrappedValue.append(route)
        #endif
        if !leaving {
            foldNav?.recordAssistantAgent(key: route.key, manager: route.manager, depth: agentNavigationDepth,
                                          fromDirection: fromDirection, tree: builtTree, shown: shownTree)
        }
    }

    /// True while this Assistant view belongs to a departing tree after a fold/unfold swap (#2836, #22225).
    private var leaving: Bool {
        guard let builtTree, let shown = shownTree?.tree else { return false }
        return shown !== builtTree
    }

    /// The Place currently open in this Assistant tree, carried across `ShellView` <-> `SidebarRoot` swaps (#22225).
    private var activeFoldPlace: ShellPage? {
        #if os(iOS)
        if embedded, let unified { return unified.shownPlace }
        #endif
        if showHealth { return .health }
        if let openedSpace {
            switch openedSpace {
            case .home(let slug): return .space(slug)
            case .new: return .newSpace
            }
        }
        if let current = places.current { return current }
        if showTodos { return .todos }
        if showRoutines { return .routines }
        if showKnowledge { return .knowledge }
        if showRecordings { return .recordings }
        if let ext = openedExtension { return .extensionPage(ext) }
        return nil
    }

    /// Restores the active Place and/or Assistant-pushed Agent chat carried over from a previous tree after a fold/unfold
    /// swap (`ShellView` <-> `SidebarRoot`), deferred one runloop turn so the departing tree finishes tearing down (#22225).
    private func restoreFoldNavigationIfNeeded() {
        guard !restoredFoldNav, let foldNav else { return }
        restoredFoldNav = true
        DispatchQueue.main.async {
            guard !leaving else { return }
            #if DEBUG
            let defaults = UserDefaults.standard
            if defaults.string(forKey: "openAssistantPage") != nil || defaults.string(forKey: "openShellPage") != nil {
                foldNav.claimAssistantWithoutRestore(tree: builtTree, shown: shownTree)
                return
            }
            #endif
            if embedded, model.selectedTab == .chats {
                foldNav.claimAssistantWithoutRestore(tree: builtTree, shown: shownTree)
                return
            }
            guard request == nil, model.openChat == nil, model.openPersonalAgent == nil else {
                foldNav.claimAssistantWithoutRestore(tree: builtTree, shown: shownTree)
                return
            }
            guard let restore = foldNav.consumeAssistantRestore(tree: builtTree, shown: shownTree) else { return }
            guard atRoot, activeFoldPlace == nil, navPath.wrappedValue.isEmpty else { return }
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) {
                if let place = restore.place, embedded || place != .messages {
                    show(place)
                }
                if let agent = restore.agent {
                    pushAgent(InboxChatRoute(key: agent.key, manager: agent.manager), fromDirection: agent.fromDirection)
                }
            }
        }
    }

    /// A worker or filed Agent is a drill-down over the selected Assistant conversation.
    private func openSidebarDirectionAgent(_ key: SessionKey) {
        #if os(iOS)
        // Regular-width expanded Duo / iPad Sidebar layout: open the Agent directly in the main canvas beside the
        // persistent sidebar so the direction tree stays visible and highlights the active Agent (no modal sheet).
        if embedded, widthClass == .regular, let unified {
            model.shellSettings = false
            unified.select(.page(AnyHashable(key)), path: navPath, contentChanged: true)
            return
        }
        #endif
        // A wide column can be beside another page. Keep its sidebar picks on their existing route.
        if taskDetailByValue && (!atRoot || unified?.atRoot != true) {
            openTodoAgentChat(key, in: model)
            return
        }
        let chat: ((InboxChatRoute) -> Void)? = placesByValue ? { route in
            if atRoot && unified?.atRoot != false {
                pushAgent(route, fromDirection: true)
                return
            }
            var transaction = Transaction()
            transaction.disablesAnimations = true
            withTransaction(transaction) {
                leavePlace()
                backToRoot()
                pushAgent(route, fromDirection: true)
            }
        } : nil
        underDrawer {
            openTodoAgentChat(key, in: model, push: conversationAgentPush(chat))
        }
        if activeDrawer.isOut { activeDrawer.close() }
    }

    #if os(iOS)
    /// Regular-width Direction → To-do main-canvas navigation (aligned with Web `openTodoFromTag` standalone route):
    /// opens the to-do directly in the main canvas beside the persistent sidebar, never trapping the user in a `.sheet`.
    private func openSidebarDirectionTodo(_ todoID: String, directionID: String?) {
        guard embedded, let unified else {
            navPath.wrappedValue.append(TodoDetailRoute(id: todoID))
            return
        }
        model.shellSettings = false
        unified.select(.page(AnyHashable(TodoDetailRoute(id: todoID))), path: navPath, contentChanged: true)
        unified.activeDirectionID = directionID
    }

    /// Regular-width Direction → To-do `[💬]` shortcut: opens the task's Agent chat directly in the main canvas beside
    /// the persistent sidebar and records its backing to-do so the user can jump back to the to-do in 1 tap.
    private func openSidebarDirectionTaskAgent(_ req: PadRouter.DirectionTaskAgentRequest) {
        guard embedded, let unified else {
            openSidebarDirectionAgent(req.key)
            return
        }
        model.shellSettings = false
        unified.select(.page(AnyHashable(req.key)), path: navPath, contentChanged: true)
        unified.activeDirectionID = req.directionID
        unified.chatBackingTodo = .init(key: req.key, todoID: req.todoID, title: req.todoTitle, directionID: req.directionID)
    }
    #endif

    /// A page the shell asked for (the drawer, the home page): from the conversation's root, so back comes to it. A place
    /// comes back as it was left, the place in front is kept for coming back to it, and the place already in front goes
    /// to its root (`ShellPlaces`, docs/design/sidebar-navigation.md). Under the open drawer the page switches without
    /// animation, then the drawer closes: one motion, not a push and a slide while the drawer closes (#6599).
    private func show(_ page: ShellPage?) {
        guard let page else { return }
        #if os(iOS)
        if model.returnToStartIfHidden(page.navigationPage) { return }
        #endif
        // A To-dos place the sidebar picked (#10465): To-dos opens on it at its root, what it kept being the place
        // before's. Its own row is All To-dos where To-dos is the place in front.
        let fresh = page == .todos && TodoWorkspace.shared.opening(inFront: todosInFront)
        // The Tab Bar layout keeps Health inside More, where its card opens it (#24916, `HealthPlacePage`): a route to
        // it from anywhere else (the drawer in the other layouts, `-openShellPage health`, a deep link) lands there too.
        if let shell, shell.tabBar, page == .health, model.showsHealthDestination {
            shell.openInMore(.health)
            if shell.drawer.isOut { shell.drawer.close() }
            return
        }
        #if os(iOS)
        if embedded, let unified { return showRoot(page, in: unified, fresh: fresh) }
        #endif
        let kept = placesByValue ? places.enter(page, from: navPath.wrappedValue, fresh: fresh) : nil
        #if DEBUG
        ShellTrace.shared.note("place \(page) \(kept == nil ? "root" : "kept") drawer=\(activeDrawer.isOut) path=\(navPath.wrappedValue.count) kept=\(kept?.count ?? 0)")
        #endif
        // The Inbox at its root: chosen again while in front, its page stays up and is told (#9053). A kept path puts
        // a new page beneath its item, which lands on that item's choice.
        if page == .inbox {
            if kept == nil { model.inboxEntries += 1 } else { InboxBarLanding.shared.broughtBack() }
        }
        underDrawer {
            backToRoot()
            if let kept {
                navPath.wrappedValue = kept
                return
            }
            switch page {
            case .newConversation: newConversation()
            case .overview: navPath.wrappedValue.append(ShellRoute.overview)
            case .profile: if placesByValue { navPath.wrappedValue.append(ShellRoute.profile) } else { navPath.wrappedValue.append(AssistantProfileRootRoute()) }
            case .routines: if placesByValue { navPath.wrappedValue.append(ShellRoute.routines) } else { showRoutines = true }
            case .knowledge: if placesByValue { navPath.wrappedValue.append(ShellRoute.knowledge) } else { showKnowledge = true }
            #if os(iOS)
            case .starred: navPath.wrappedValue.append(ShellRoute.starred)
            #endif
            case .inbox: navPath.wrappedValue.append(ShellRoute.inbox)
            case .todos: navPath.wrappedValue.append(ShellRoute.todos)
            case .machines: navPath.wrappedValue.append(ShellRoute.machines)
            case .terminal: navPath.wrappedValue.append(ShellRoute.terminal)
            case .extensionPage(let r): navPath.wrappedValue.append(ShellRoute.extensionPage(r))
            case .health: enterHealth()
            case .space(let slug): enterSpace(slug)
            case .newSpace: present(.newSpace)
            case .recordings: if placesByValue { navPath.wrappedValue.append(ShellRoute.recordings) } else { showRecordings = true }
            case .publishedPages: navPath.wrappedValue.append(ShellRoute.publishedPages)
            case .conversation: break // back at the conversation (`backToRoot`), the place's path kept (`ShellPlaces`)
            case .messages: navPath.wrappedValue.append(SidebarRoute.messages)
            }
        }
        if let shell, shell.drawer.isOut { shell.drawer.close() }
    }

    /// An Inbox item opened from outside the Inbox (a Needs-you line over the composer): pushed over the Inbox, the list
    /// landed on the item's choice, so closing the item shows the list where the item lives (#9053, docs/assistant/inbox.md
    /// "Section bar"). What the Inbox kept open gives way to it. A page without places pushes the item alone, as before.
    private func openFromOutside(_ item: InboxItem) {
        #if os(iOS)
        if model.returnToStartIfHidden(.inbox) { return }
        #endif
        guard placesByValue else { return navPath.wrappedValue.append(item) }
        // the item in front before the list beneath first appears, whichever of the two appears first
        InboxBarLanding.shared.appeared(item)
        #if os(iOS)
        if embedded, let unified {
            traceRoot(.inbox, unified.select(.page(ShellRoute.inbox), path: navPath))
            navPath.wrappedValue = NavigationPath([item])
            return
        }
        #endif
        _ = places.enter(.inbox, from: navPath.wrappedValue)
        var path = NavigationPath()
        path.append(ShellRoute.inbox)
        path.append(item)
        navPath.wrappedValue = path
    }

    /// Whether To-dos is the place in front, whatever is pushed on it: the Sidebar layout's root, else the place this
    /// page shows over the conversation (the shell's and the iPad's), else the classic page. `show` asks it on every
    /// platform, visionOS included.
    private var todosInFront: Bool {
        #if os(iOS)
        if embedded, let unified { return unified.shownPlace == .todos }
        #endif
        return placesByValue ? places.current == .todos : showTodos
    }

    #if os(iOS)
    /// The Sidebar layout (#8359): each page the sidebar opens is a root of the page beside it, the conversation one of
    /// them. Picking one replaces the root at once, the one left keeping what was opened on it; picking the one in front
    /// goes back to it (`SidebarPageRoots`). The shaded row follows the root (`UnifiedSidebar.shownPlace`, `atRoot`).
    private func showRoot(_ page: ShellPage, in unified: UnifiedSidebar, fresh: Bool = false) {
        switch page {
        case .newConversation:
            traceRoot(page, unified.select(.conversation, path: navPath, contentChanged: true))
            newConversation()
        case .health:
            traceRoot(page, nil)
            enterHealth()
        case .space(let slug):
            traceRoot(page, nil)
            enterSpace(slug)
        default:
            let step = SidebarPageRoot.of(page).map { unified.select($0, path: navPath, fresh: fresh) }
            if page == .inbox, let step { inboxPicked(step) }
            traceRoot(page, step)
        }
    }

    /// The Inbox picked in the Sidebar layout (#9053): picked again while it is the root, its page stays up and is told,
    /// as every entry opens on Needs You; brought back with what it kept open, its new page lands on that item's choice.
    private func inboxPicked(_ step: SidebarPageRoots.Step) {
        switch step.move {
        case .none, .popToRoot: model.inboxEntries += 1
        case .switchRoot: if !step.path.isEmpty { InboxBarLanding.shared.broughtBack() }
        case .drillDown: break
        }
    }

    /// What a pick did to the page (`ShellTrace`, DEBUG): the move the UI tests read.
    private func traceRoot(_ page: ShellPage, _ step: SidebarPageRoots.Step?) {
        #if DEBUG
        ShellTrace.shared.note("root \(page) move=\(step.map { "\($0.move)" } ?? "health") path=\(navPath.wrappedValue.count)")
        #endif
    }

    /// A root of the Sidebar layout's page other than the conversation (#8359): a place, Health or Messages, or what the
    /// Agents list opened. Drawn as the page that value is pushed as elsewhere, the first page whatever is pushed on it.
    @ViewBuilder private func sidebarRootPage(_ value: AnyHashable) -> some View {
        Group {
            if let route = value.base as? ShellRoute {
                if let inboxAccounts {
                    ShellDestinations.place(route, path: navPath, accounts: inboxAccounts)
                        .modifier(InboxDestinationEnvironment(chat: inboxChatPush, openFeishu: { navPath.wrappedValue.append($0) }))
                }
            } else if let route = value.base as? SidebarRoute {
                sidebarPage(route)
            } else {
                SidebarAgentsRootPage(value: value, path: navPath)
            }
        }
        .id(value)
        .sidebarRootPage(ownsBack: value.base is SessionKey)
    }
    #endif

    /// Another assistant or hub: the pages pushed, and every place's or root's kept path, were the one before's.
    private func forgetPlaces() {
        places.forget()
        if !leaving { foldNav?.clearAll() }
        #if os(iOS)
        if embedded, let unified { unified.forget(path: navPath, keepingAsked: true) }
        #endif
        backToRoot()
    }

    /// Leaves the place in front for the conversation, keeping its path (`ShellPlaces`). The Sidebar layout: back at the
    /// conversation root, another conversation's starting at its root (#8359).
    private func leavePlace() {
        if !leaving { foldNav?.clearAssistant(tree: builtTree, shown: shownTree) }
        #if os(iOS)
        if embedded, let unified {
            // A run picked from a different root must not restore a detail over the newly opened chat.
            unified.select(.conversation, path: navPath, contentChanged: unified.atRoot,
                           fresh: model.assistantRunVisit != nil)
            return
        }
        #endif
        places.leave(with: navPath.wrappedValue)
        underDrawer { backToRoot() }
    }

    /// A direction's page (#11516, `DirectionPage`), pushed one level over its leader conversation: ‹ and the edge swipe
    /// come back to the conversation. From the title menu it is pushed as any page. From the sidebar the conversation
    /// becomes the current place with the page already over it, without animation, and then the drawer closes: an
    /// exception to a sidebar pick being a root (docs/design/DESIGN_SYSTEM.md 3.5), since the page is the conversation's
    /// own drill-down and its ‹ has somewhere to go. On the iPad the same happens in the detail column.
    private func openDirectionPage(_ ask: DirectionPages.Ask) {
        let route = DirectionPageRoute(id: ask.id)
        guard ask.fromSidebar else { return navPath.wrappedValue.append(route) }
        model.shellSettings = false
        shell?.select(0, animated: false)
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t) {
            // The place or root in front is left as any pick leaves it, and the conversation starts afresh: the page is
            // the one page over it, never on a path the conversation was left with (an earlier page, an Agent's chat).
            #if os(iOS)
            if embedded, let unified {
                unified.select(.page(AnyHashable(route)), path: navPath, contentChanged: true)
                unified.activeDirectionID = ask.id
                return
            } else {
                places.leave(with: navPath.wrappedValue)
            }
            #else
            places.leave(with: navPath.wrappedValue)
            #endif
            backToRoot()
            if current != ask.lead {
                directionLanding = ask.lead
                model.assistantCurrent = ask.lead
            }
            navPath.wrappedValue = NavigationPath([route])
        }
        activeDrawer.close()
    }

    /// While the drawer is out the page is under it: it changes at once, and the drawer's closing is the only motion.
    private func underDrawer(_ change: () -> Void) {
        guard activeDrawer.isOut else { return change() }
        var t = Transaction()
        t.disablesAnimations = true
        withTransaction(t, change)
    }

    /// The open conversation is the health space's.
    private var currentIsHealth: Bool { current.flatMap { model.session($0) }?.isHealth == true }

    /// Health's page, from the `health` module (`ModuleSlot.shellPlaces`, #14278); nil while it is off.
    private var healthShellPage: ModuleShellPlace? { Modules.registry.shellPage(id: SidebarRoute.healthPage) }

    /// Health's home with what it shares with Persona's new conversation: the launcher, model, mode and effort picked in
    /// the shell composer, a start in the health space, and its own failed first message (`spaceFailure`).
    @ViewBuilder private var healthPage: some View {
        if let page = healthShellPage {
            let failed = spaceFailure(Session.healthSpace)
            page.page(PersonaHostApp.ShellContext(disabled: pending != nil || failed != nil, launcher: healthLauncherPick,
                                                  launcherModel: healthModelPick, mode: $starterMode, effort: effortBinding(in: Session.healthSpace),
                                                  send: { text, images in Task { await start(text, images, space: Session.healthSpace) } },
                                                  failed: failed,
                                                  resend: { resend(spaceFailure(Session.healthSpace)) },
                                                  delete: { deleteFailed(spaceFailure(Session.healthSpace)) }))
        } else {
            HealthConversationHistory()
        }
    }

    /// A disabled module can only show the hub's existing conversations.
    private func enterHealth() {
        backToRoot()
        guard model.showsHealthDestination else { return }
        present(.health)
    }

    /// The open conversation's domain space (#13500), when it is one other than health's.
    private var currentSpace: String? {
        guard let s = current.flatMap({ model.session($0) }), s.isDomainSpace else { return nil }
        return s.assistantSpace
    }

    /// The top bar's New: in a health conversation Health's new conversation page, whose list has the space's past ones
    /// (#4329); in a domain space's, that space's home (#13500); elsewhere the assistant's.
    private var newFromTopBar: () -> Void {
        if let slug = currentSpace { return { starterEffort = nil; backToRoot(); present(.space(slug)) } }
        if currentIsHealth, healthShellPage != nil { return { starterEffort = nil; backToRoot(); present(.health) } }
        return newConversation
    }

    /// The sidebar's space home and new-conversation entry always open that space's own page.
    private func enterSpace(_ slug: String) {
        backToRoot()
        present(.space(slug))
    }

    /// The chips of the open space conversation's categories, under the top bar, measured for the room they take.
    @ViewBuilder private var spaceCategories: some View {
        if let key = current, pending == nil, currentSpace != nil {
            SpaceConversationCategories(sessionID: key.sessionID)
                .id(key)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { categoriesHeight = $0 }
                .padding(.top, AssistantTopBar.room(railEdge))
        }
    }

    /// A domain space's page: its home, or the new space form, which opens the space it makes.
    @ViewBuilder private func spacePage(_ page: DomainSpacePage) -> some View {
        switch page {
        case .home(let slug):
            let failed = spaceFailure(slug)
            SpaceHomeView(slug: slug, disabled: pending != nil || failed != nil, launcher: healthLauncherPick, launcherModel: healthModelPick,
                          mode: $starterMode, effort: effortBinding(in: slug),
                          failed: failed, resend: { resend(spaceFailure(slug)) }, delete: { deleteFailed(spaceFailure(slug)) },
                          send: { text, images in Task { await start(text, images, space: slug) } },
                          leave: { leavePlace() })
                .id(slug)
        case .new:
            NewSpaceView { track in
                backToRoot()
                present(.space(track.slug))
            }
        }
    }

    /// A page over the conversation: by value on the Sidebar layout's one path (#6332), so what the sidebar opens next
    /// replaces it; by its flag otherwise, as before.
    private func present(_ route: SidebarRoute) {
        #if os(iOS)
        if embedded, let unified { unified.select(.page(AnyHashable(route)), path: navPath); return }
        #endif
        if embedded { navPath.wrappedValue.append(route); return }
        switch route {
        case .health: showHealth = true
        case .space(let slug): openedSpace = .home(slug)
        case .newSpace: openedSpace = .new
        case .messages: break // the Sidebar layout's only
        }
    }

    #if os(iOS)
    /// The Sidebar layout's pages by value (`SidebarRoute`), drawn as the flags draw them in the other layouts.
    @ViewBuilder private func sidebarPage(_ route: SidebarRoute) -> some View {
        switch route {
        case .messages:
            LarkConversationsView().modifier(InboxDestinationEnvironment(chat: inboxChatPush, openFeishu: { navPath.wrappedValue.append($0) }))
        case .health:
            healthPage
            .modifier(InboxDestinationEnvironment(chat: inboxChatPush, openFeishu: { navPath.wrappedValue.append($0) }))
        case .space(let slug):
            spacePage(.home(slug))
        case .newSpace:
            spacePage(.new)
        }
    }
    #endif

    private func backToRoot() {
        if !navPath.wrappedValue.isEmpty { navPath.wrappedValue = NavigationPath() }
        showRoutines = false
        showKnowledge = false
        showTodos = false
        openedExtension = nil
        showHealth = false
        openedSpace = nil
        showRecordings = false
        #if os(iOS)
        directionChat.wrappedValue = nil
        // A task pushed beside the sidebar (regular width, `detailPresentation`) is a page of this stack too: going
        // back to the root, or to another conversation, takes it away (else the next chat would push it again). A
        // phone's task sheet stays as it was.
        if widthClass == .regular {
            TaskNavigationRouter.shared.clearDetail()
        }
        #endif
    }

    private func newConversation() {
        let from = NewChatCheck.name(current, main: model.assistantMain)
        #if DEBUG
        ShellTrace.shared.note("new conversation from \(from)")
        #endif
        if from != "none" {
            // The page must come to the new-conversation page; a miss is kept and reported, labels only (#2189).
            NewChatCheck.shared.watch(from: from, current: { [model] in NewChatCheck.name(model.assistantCurrent, main: model.assistantMain) },
                                      miss: { [model] line in Self.newChatMissed(line, model: model) })
        }
        // From an open conversation, New chat is the welcome page. The empty page after Clear context stays only
        // when New chat is tapped from that page (nothing is open) (#5100).
        model.forgetMainClearForNewChat(from: current)
        if shell?.phoneChats == true { model.noteNewAssistantChat() }
        withAnimation(Theme.Motion.reduced ? nil : Theme.Motion.standard) {
            starterEffort = nil
            model.assistantCurrent = nil
            pending = nil
        }
    }

    /// New Chat did not bring the new-conversation page: the line is kept on the device, and sent where the hub takes
    /// error reports.
    private static func newChatMissed(_ line: String, model: AppModel) {
        UserDefaults.standard.set("\(Date.now.formatted(.iso8601)) \(line)", forKey: NewChatCheck.defaultsKey)
        #if os(iOS)
        let report = ErrorReports.report(kind: "log", level: "warning", message: line)
        Task {
            if await ErrorReportQueue.shared.writeInBackground(report), let group = model.hub?.group { model.flushErrorReports(group) }
        }
        #endif
    }

    /// Clear context left this manager with no main conversation (#5100): an empty middle, the same top bar and composer.
    /// A different main, another manager, or a conversation that is open shows the ordinary page.
    private var showsClearedMain: Bool {
        model.mainClear.showsPage(group: model.hub?.group ?? "", manager: model.assistantManagerID ?? "",
                                  currentEmpty: current == nil, mainSessionID: model.assistantMain?.sessionID)
    }

    /// The first message the page shows: the one spinning up, else one whose start failed (#1368).
    private var shownStart: PendingStart? {
        pending ?? shownFailure.map { PendingStart(text: $0.text, imageCount: $0.images.count, failed: $0) }
    }

    /// The failed first message this page shows: the latest sent from the manager it shows, or from a space (Health's
    /// included), whose start is shown coming here.
    private var shownFailure: FailedStart.Message? {
        failedStart.messages.last { $0.space != nil || model.assistantShows($0.manager) }
    }

    /// A space's page's own failed first message (Health's, a domain space's, #19500): the page draws it over its composer
    /// with Resend and Delete, and only it, or a start under way, holds that composer. Not `shownStart`, which takes other
    /// pages' failures too and which Persona's page draws only while no conversation is open there: a space's composer
    /// held by it had nothing on the space's page saying why.
    private func spaceFailure(_ space: String) -> FailedStart.Message? { failedStart.own(space: space) }

    /// Health's launcher pick, and a space home's (`AssistantStarterPicks.healthLauncher`): Health's launcher setting
    /// is the fallback behind it (`startChoice`).
    private var healthLauncherPick: Binding<String?> { picks.healthLauncherBinding(multi: model.managerRoster?.isMulti == true) }
    private var healthModelPick: Binding<String?> { picks.healthModelBinding(multi: model.managerRoster?.isMulti == true) }

    /// Resend on a failed first message (the one this page shows, `shownFailure`, or a space page's own): the op id a
    /// chat's Resend would choose (`FailedStart.resendOp`), then the start.
    private func resend(_ m: FailedStart.Message?) {
        // A start under way holds every page's first message, Resend's too: a space's page still shows its own failed one,
        // with its Resend, while another page's start spins up (#19500), and two starts would race for `pending`.
        guard let m, pending == nil, let api = model.api, model.assistantStarts.mayStart(space: m.space, group: api.group) else { return }
        if m.space == nil, let offline = model.assistantManagerOffline {
            model.toast = Toast(ManagerOfflineNote.text(offline), style: .error)
            return
        }
        let receipts = model.hubFeatures.contains(AssistantStart.feature)
        Task {
            let op = await FailedStart.resendOp(m, api: api, receipts: receipts)
            guard m.space != nil || model.showsPage(of: api) else { return } // another manager's page by now
            await start(m.text, m.images, space: m.space, op: op, resending: m)
        }
    }

    /// As a chat's Delete (#4626): Undo puts it back on its page. Shared with a space's own place, which draws one too
    /// (`deleteFailedStart`).
    private func deleteFailed(_ m: FailedStart.Message?) { deleteFailedStart(m, in: model, store: failedStart) }

    private func effortBinding(in space: String?) -> Binding<String> { picks.effortBinding(in: space) }

    /// The new-conversation page's call (docs/assistant/voice.md 6.14): the phone icon opens the conversation as a typed
    /// first message opens it, with nothing sent, and the call starts there (`StarterCall.persona`). Persona's own page
    /// only (not Health's or a space's). It moves the page to the conversation only while the page still shows its new
    /// conversation at its root with nothing starting there.
    private var starterCall: StarterCall? {
        guard let api = model.api else { return nil }
        return .persona(model: model, group: api.group, page: starterPageID,
                        choice: { api, main in startChoice(space: nil, api: api, includeEffort: true, main: main) },
                        onPage: { pending == nil && atRoot }, began: { starterEffort = nil })
    }

    /// The page shows its new conversation, where a call from it is on its way: once it does not (another conversation,
    /// a pushed page), that call is given up (`ConversationVoice.leaveStarter`).
    private var showsStarter: Bool { current == nil && atRoot }

    /// The new conversation's page id, one per window (`StarterCall.page`). In the Sidebar layout the window's
    /// (`UnifiedSidebar.starterPage`): this view is the split's root there and is drawn anew when the window's width
    /// crosses compact and regular, so a call on its way keeps its page. Elsewhere this view's own.
    private var starterPageID: UUID { unified?.starterPage ?? starterPage }

    private func startChoice(space: String?, api: APIClient, includeEffort: Bool, main: Bool) -> FailedStart.Choice {
        let pick = AssistantStarterChoice.request(launcher: space == nil ? starterLauncher : healthLauncherPick.wrappedValue,
                                                  model: space == nil ? starterModel : healthModelPick.wrappedValue)
        var effort = includeEffort ? effortBinding(in: space).wrappedValue : ""
        if !effort.isEmpty {
            let machine = model.hubRef(space != nil ? model.healthMachineID : model.assistantConfig?.machineID ?? model.hubMachineID)
            let fallback = space != nil ? model.healthLauncherSetting : model.starterLauncherSetting
            let manager = space != nil ? nil : api.currentAssistantSettings().managerID
            let source = AssistantStarterModels.source(machine, launcher: pick.launcher, model: pick.model, fallback: fallback,
                                                       manager: manager, revision: model.assistantLauncherRequestRevision)
            effort = model.assistantStarterCache.retained(effort, source: source)
        }
        return .init(launcher: pick.launcher, model: pick.model, effort: effort.isEmpty ? nil : effort,
                     permissionMode: starterMode.isEmpty ? nil : starterMode, main: main)
    }

    /// `space`: the space the conversation opens in (Health passes "health"; it never becomes the main conversation).
    /// `op`: its op id (`AssistantStart`); Resend passes the one it chose.
    private func start(_ text: String, _ images: [ImagePayload], space: String? = nil, op: UUID = UUID(),
                       resending: FailedStart.Message? = nil) async {
        guard let api = model.api else { return }
        // One start at a time on Persona's page (#31254 review B1): a call's start under way holds it, and the two would
        // both open the main conversation on the main page before there is one. Health's and a space's never do.
        guard space != Session.healthSpace || model.loadsHealth else { return }
        guard model.assistantStarts.mayStart(space: space, group: api.group) else { return }
        let makesMain = space == nil && model.assistantConfig != nil && model.assistantMain == nil
        var choice = resending?.choice ?? startChoice(space: space, api: api, includeEffort: resending == nil, main: makesMain)
        if resending == nil { starterEffort = nil }
        if resending?.op != op { choice.main = makesMain }
        model.readiness.failure = nil
        // From Health: back to the root, which shows the message coming as for any new conversation.
        if space != nil {
            backToRoot()
            #if os(iOS)
            // The Sidebar layout keeps Health or a space as the page's root (#8359): the conversation is picked back here, as
            // a start made with no conversation current (a Resend from the space's page after its start failed, #19500)
            // changes no `assistantCurrent` that would leave the page.
            if embedded, let unified, !unified.atRoot { unified.select(.conversation, path: navPath, contentChanged: true, fresh: true) }
            #endif
            model.assistantCurrent = nil
        }
        withAnimation(Theme.Motion.standard) { pending = PendingStart(text: text, imageCount: images.count, op: op) }
        let newChat = model.assistantNewChat
        do {
            let s = try await model.assistantStarts.typed(api: api, receipts: model.hubFeatures.contains(AssistantStart.feature),
                                                          text: text, images: images, choice: choice, space: space, op: op)
            if choice.main { Task { await model.refreshAssistant() } }
            let decision = AssistantStartDecision(startGeneration: newChat, currentGeneration: model.assistantNewChat,
                                                  pendingOp: pending?.op, op: op, succeeded: true,
                                                  space: space, showsPage: model.showsPage(of: api))
            if decision.haptic == .success { Haptics.success() }
            if decision.began { model.began(s, text: text, images: images) } // keep it until claude has written it
            withAnimation(Theme.Motion.standard) {
                // Another manager's page by now: the conversation is listed on its own page, not opened on this one.
                if decision.open { model.assistantCurrent = s.key }
                if decision.clearPending { pending = nil }
                if decision.failure == .clear {
                    failedStart.clear { $0.space == space && (space != nil || model.sameManager($0.manager, api.shownManager)) }
                }
            }
        } catch {
            // A coded refusal (no computer, Claude Code missing…) is a card with what to do, not a red line (5.2).
            // The message stays where it was sent, as the chat's failed bubble, with Resend and Delete (#1368).
            let coded = CodedFailure(error)
            let decision = AssistantStartDecision(startGeneration: newChat, currentGeneration: model.assistantNewChat,
                                                  pendingOp: pending?.op, op: op, succeeded: false,
                                                  space: space, showsPage: model.showsPage(of: api))
            // Persona's page says a refusal on its card alone; a space's page has no card, so a space's own failed
            // message keeps a refusal's words apart, for that page (#19500, #19633).
            let why = FailedStart.why(error.shown, refused: coded != nil, onCard: decision.failure == .show, space: space)
            withAnimation(Theme.Motion.standard) {
                if decision.clearPending { pending = nil }
                if decision.failure == .show { model.readiness.failure = coded }
                if decision.failure == .show || decision.failure == .record {
                    failedStart.fail(FailedStart.Message(text: text, images: images, space: space, op: op,
                                                         mayHaveStarted: FailedStart.mayHaveStarted(error),
                                                         reason: why.reason, refusal: why.refusal, at: .now,
                                                         manager: space == nil ? api.shownManager : nil, choice: choice))
                }
            }
            if decision.failure == .show, coded != nil { model.readinessChanged() }
            if decision.haptic == .error { Haptics.error() }
        }
    }
}
