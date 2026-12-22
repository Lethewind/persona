import BeautifulUI
import PersonaModuleAPI
import SwiftUI
import PersonaWire

@MainActor final class InboxAccountState: ObservableObject {
    @Published var accounts = InboxMailAccounts.cached(AppModel.shared.assistantManagerID)
}

/// The mail accounts the inbox's filters and New Email offer: the current assistant's (each manager keeps its own
/// sources, docs/assistant/managers.md "Pages"), kept for the next launch apart for each assistant; the default's
/// under the name they always had.
@MainActor enum InboxMailAccounts {
    static func cacheName(_ manager: String?) -> String { manager.map { "mail-accounts." + $0 } ?? "mail-accounts" }

    static func cached(_ manager: String?) -> [MailAccount] {
        StateCache.load(cacheName(manager), as: [MailAccount].self) ?? []
    }

    /// The accounts of `manager` (nil: the default's) as the hub has them now, kept; nil when they can't be read, or
    /// when another assistant became current meanwhile (they are not the page's any more).
    /// With the hub's mail module off (`MailAccess.storedOnly`, #15995) nothing is asked: the accounts kept from before
    /// still name the Inbox's mail groups and filters.
    static func read(_ model: AppModel, access: MailAccess? = nil) async -> [MailAccount]? {
        let manager = model.assistantManagerID
        guard (access ?? MailModule.access).offersMail else { return nil }
        guard let api = model.api?.manager(manager), let accounts = try? await api.mailAccounts(),
              manager == model.assistantManagerID else { return nil }
        StateCache.save(cacheName(manager), accounts)
        return accounts
    }
}

// MARK: - Inbox

/// The unified inbox (docs/assistant/inbox.md): Feishu messages and mail in one list, one row per thing (the new messages in a
/// chat, a mail thread), newest first. No per-chat browsing: what is here is what came in. Filters narrow it by source
/// (Lark, one mail account) and kind (DMs, @Me, Group chat); a row swipes away as Done, and the done ones stay at the bottom
/// for a few days in case of a slip.
struct InboxView: View {
    @State private var path = NavigationPath()
    @StateObject private var accountState = InboxAccountState()

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("InboxView")
        #endif
        SplitNavigation(path: $path, destinations: InboxDestinations(accounts: accountState.accounts)) {
            InboxPage(path: $path, accountState: accountState)
        } empty: {
            SplitPlaceholder(symbol: Theme.Icon.inbox, title: String(localized: "Pick an Item"), message: String(localized: "Tap an item in the list on the left to see its details here."))
        }
        .environment(\.feishuOpen) { path.append($0) }
        .feishuHandlesLinks { path.append($0) }
    }
}

extension InboxView {
    /// A mail account's short name in the filters (the Mac's inbox uses it too).
    static func short(_ email: String) -> String { InboxPage.short(email) }
}

/// A waiting session pushes only on its own hub's Assistant stack. Another group's card keeps the old open, which
/// selects that group's Persona for an assistant conversation instead of leaving a foreign route on this hub's stack.
@MainActor enum InboxWaitingOpen {
    static func session(_ key: SessionKey, currentHub: String?, push: ((InboxChatRoute) -> Void)?, open: () -> Void) {
        if let push, key.group == currentHub {
            push(InboxChatRoute(key: key, manager: nil))
        } else {
            open()
        }
    }
}

/// The existing source entries and empty-state wording, from capability plus Core's retained presence (#17399).
/// Unknown keeps today's behavior; a source is hidden only when its module is not offered and Core explicitly says none is stored.
nonisolated struct InboxSourceVisibility: Hashable, Sendable {
    let lark: Bool
    let mail: Bool

    init(larkOffered: Bool, mailOffered: Bool, stored: InboxStoredSources?) {
        lark = larkOffered || stored?.lark != false
        mail = mailOffered || stored?.mail != false
    }

    /// Only Mail's kind entry depends on mail; @Me, DMs, Group chat and Agent remain independent (#17814).
    func shows(kind: String) -> Bool { kind != "mail" || mail }

    /// All when the selected kind's entry disappeared; every still-visible selection stays as it was.
    func selection(forKind kind: String) -> String { shows(kind: kind) ? kind : "" }

    var caughtUpMessage: String {
        switch (lark, mail) {
        case (true, true): String(localized: "New Lark messages and emails show up here.")
        case (true, false): String(localized: "New Lark messages show up here.")
        case (false, true): String(localized: "New emails show up here.")
        case (false, false): String(localized: "New messages show up here.")
        }
    }
}

/// The Inbox's title spot (#22964): its two views, the list and History (what Persona told you, which had a page of its
/// own, Notifications, before), as a segmented control. It takes the title's place, so the shell's floating pill says the
/// hub's link while it is down, as it does over any title that does not say it itself (`titleSaysLink`).
private struct InboxViewSwitch: View {
    @Binding var history: Bool

    var body: some View {
        #if os(iOS)
        SegmentedChoice(String(localized: "Inbox or History [Inbox]"),
                        [(value: false, label: String(localized: "Inbox")),
                         (value: true, label: String(localized: "History [Inbox]"))],
                        selection: $history)
            .fixedSize()
            .accessibilityIdentifier("inbox.views")
        #else
        ConnectionTitle(title: String(localized: "Inbox")) // visionOS has no History tab
        #endif
    }
}

/// The inbox's page itself, in whatever stack shows it: Inbox's own (InboxView), or the shell's Assistant page (pushed from
/// the drawer, docs/apple/ios.md「New shell」), which passes `embedded` so the page brings its destinations and link handling.
struct InboxPage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Environment(\.pushInboxChat) private var pushChat
    @Binding var path: NavigationPath
    @ObservedObject var accountState: InboxAccountState
    var embedded = false
    @StoredValue("inbox.source") private var storedSource = ""
    @StoredValue("inbox.kind") private var storedKind = ""     // "" all, agent, dm, mention, group, mail
    @StoredValue("inbox.folder") private var storedFolder = "" // "" all folders, "/" unfiled, or a folder path
    @State private var query = ""
    @State private var searchPresented = false
    @State private var itemMemo = InboxProjectionMemo()
    @State private var sourceOptions: [InboxSourceChoice] = []
    private var accounts: [MailAccount] {
        get { accountState.accounts }
        nonmutating set { accountState.accounts = newValue }
    }
    /// Sections shown open under All: tiers (action, working, fyi, noise) and "done". Collapsed and Done start closed.
    @State private var folds = InboxFolds()
    /// The section bar's choice (#9053): Needs You each time the Inbox is entered (a new page, or `inboxEntries` while
    /// this one stays up), kept while you are in it (an item opened and closed, a refresh, a filter), never stored; a
    /// search shows All and gives the choice back when cleared.
    @State private var bar = InboxBarState()
    /// The page has been in front: only its first appearance lands on an item a kept path put above it.
    @State private var appeared = false
    /// The History tab (#22964): what Persona told you (the Notifications page before), chosen in the title spot's
    /// switch or asked for by a link (`model.inboxHistory`); the Inbox entered again shows its list.
    @State private var history = false
    /// The record a link named, for History to land on.
    @State private var historyFocus: String?
    /// Needs You, FYI and Collapsed by source or by time (#2059), kept on this device; Done is always by time.
    @StoredValue("inbox.grouping") private var grouping = "" // "" by source, "time"
    /// The groups opened or closed by hand, kept on this device: JSON of "|<section>|<group>" → open (the leading bar is
    /// where a manager's id was while the list had one group per manager).
    @StoredValue("inbox.folds") private var groupFoldsJSON = ""
    /// A title to scroll to (Done's, for the DEBUG `-showInboxDone`).
    @State private var scrollTarget: String?
    /// Done groups that loaded their first page by themselves on opening (#2969): once while the page is up.
    @State private var autoLoaded: Set<String> = []
    /// Jump To waiting for its group's first page before it scrolls there. The next Jump To or a drag of the list cancels
    /// it, so a page that comes late does not move the list away from where it went since (#6661); so does leaving the
    /// list, so its poll stops with it.
    @State private var jumping: Task<Void, Never>?
    @State private var composing: ComposeDraft?
    @State private var editingDraft: InboxItem? // Edit on the AI Twin's draft
    @State private var answering: Interaction? // a card on no session, open by itself (#4059)
    @State private var showingMutes = false     // Muted
    @State private var showingRules = false     // Rules
    @State private var showingFolders = false   // Folders settings
    @State private var movingFolder: InboxItem? // Move to folder… sheet
    @State private var showingSubscriptions = false  // source subscriptions (#2041)
    @State private var showingBackgroundActivity = false
    @State private var ruling: InboxPolicyTarget? // a row's Rule for This Chat / Sender / Repository…
    @State private var todoRequest: InboxTodoRequest? // rows waiting for their to-do's due time (#6480)
    @State private var confirming = false // Clear All over many items asks first
    @State private var groupClearing: InboxGroupClear? // a group title's Mark All Seen / Clear All: its choices, asked by the page
    @State private var listGeneration = 0 // the list's identity: a new one after each batch and each time it empties (`batch`)
    @State private var reopenAt: String? // after a group's batch, the next group's title: the new list's top (`batch`)
    @State private var scrolled = false // the list is scrolled away from its top
    /// Selecting (#2059): the picked items' keys (`InboxItem.key`); nil when not selecting. Marking stays in Persona (done, with Undo).
    @State private var picked: Set<String>?
    private var store: InboxStore { .shared }
    private var foldersStore: InboxFoldersStore { .shared }
    private var layout: SecondaryLayout<InboxListPlacement> { SecondaryLayout(model.hub) }

    private var source: String {
        get { layout.choice(.sourceScopes) == .hidden ? "" : storedSource }
        nonmutating set { storedSource = newValue }
    }

    private var kind: String {
        get { layout.choice(.filters) == .hidden ? "" : storedKind }
        nonmutating set { storedKind = newValue }
    }

    /// The kind filters, by key.
    static let kinds = [("mention", String(localized: "@Me")), ("dm", String(localized: "DMs")), ("group", String(localized: "Group chat")), ("mail", String(localized: "Mail [Assistant View 3d708e]")), ("agent", String(localized: "Agent"))]

    private var hasFiledItems: Bool {
        itemMemo.hasFiledItem(store.items, scope: model.assistantScope, revision: store.itemsRevision)
    }

    private var foldersShown: Bool {
        foldersStore.isVisible(hasFiledItems: hasFiledItems)
    }

    private var activeFolder: String {
        layout.choice(.folders) == .hidden ? "" : foldersStore.effectiveFolder(storedFolder, hasFiledItems: hasFiledItems)
    }

    private var itemProjection: InboxProjection {
        itemMemo(store.items, filter: .init(source: source, kind: kind, query: query, folder: activeFolder, scope: model.assistantScope), revision: store.itemsRevision)
    }

    private var openItems: [InboxItem] { itemProjection.openItems }

    /// The hub's connectors with items in the list (GitHub…), one filter each; none, no chip.
    private var connectorSources: [InboxProjection.Source] { itemProjection.connectorSources }

    /// The current assistant's agents (and the assistant) waiting for an answer, an approval or a plan review: they need
    /// the user too, so they head Needs You. Opening one goes to its chat; the Agents tab stays as it is.
    private var waitingAgents: [Interaction] {
        InboxBar.waiting(model.scopedInteractions, source: source, kind: kind, query: query, folder: activeFolder, muted: model.isMuted)
    }

    var body: some View {
        if embedded { // its destinations are the shell's (ShellDestinations)
            page
                .environment(\.feishuOpen) { path.append($0) }
                .feishuHandlesLinks { path.append($0) }
        } else {
            page
        }
    }

    /// The list, or History in its place; only the list searches.
    @ViewBuilder private var shown: some View {
        #if os(iOS)
        if history {
            InboxHistoryList(focus: historyFocus)
        } else if layout.choice(.search) == .more {
            list
                .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                    if searchPresented {
                        TextField("Search Titles, Senders, and Content", text: $query)
                            .textFieldStyle(.roundedBorder)
                            .padding(.horizontal, Theme.Space.page)
                    }
                }
        } else if layout.choice(.search) == .hidden {
            list
        } else {
            list.pageSearchable(text: $query, prompt: String(localized: "Search Titles, Senders, and Content"))
        }
        #else
        list.pageSearchable(text: $query, prompt: String(localized: "Search Titles, Senders, and Content"))
        #endif
    }

    private var page: some View {
            let extensionSource = ExtensionSlots.source(model)
            return shown
                // Toasts at the bottom of the list's column, above its search field (#19082): under the top bar they
                // covered the section bar and the source chips, the next thing to tap after Done or Undo.
                .toastsAtBottom()
                .navigationTitle("Inbox")
                .navigationBarTitleDisplayMode(.inline)
                .pageToolbar {
                    if let picked {
                        selectingToolbar(picked)
                    } else if shell != nil {
                        phoneToolbar
                    } else {
                        ordinaryToolbar
                    }
                }
                // selecting: the bar at the bottom is the selection's (as in Mail), not the tabs'
                .toolbar(picked == nil ? .automatic : .hidden, for: .tabBar)
                // The chain is cut where its stages end (#25593): unoptimized, each modifier's slot holds all before it,
                // and the page's first render reached 523 KB of stack (512 KB budget, `MainPagesStackTests`).
                .stackSegment()
                .sheet(item: $composing) { d in ComposeView(draft: d, accounts: d.accounts ?? accounts) }
                .sheet(item: $editingDraft) { InboxDraftSheet(item: $0, accounts: accounts) }
                .sheet(item: $answering) { SessionlessCardSheet(interaction: $0) }
                .sheet(isPresented: $showingMutes) { InboxMutesView() }
                .sheet(isPresented: $showingRules) { InboxRulesView() }
                .sheet(isPresented: $showingFolders) { InboxFolderSettingsSheet() }
                .sheet(item: $movingFolder) { InboxMoveFolderSheet(item: $0, knownFolders: itemProjection.knownFolders) }
                .sheet(isPresented: $showingSubscriptions) { SubscriptionsSheet() }
                .sheet(isPresented: $showingBackgroundActivity) {
                    if let key = model.assistantMain { BackgroundActivitySheet(key: key) }
                }
                .sheet(item: $ruling) { InboxPolicySheet(target: $0) }
                .sheet(item: $todoRequest) { InboxDueSheet(request: $0) }
                .stackSegment()
                .accessibleConfirmationDialog(InboxBulk.confirmTitle, isPresented: $confirming, titleVisibility: .visible, hasCancel: true) {
                    Button(InboxBulk.confirmButton(count: cleanScope.count)) { clean(confirmed: true) }
                        .accessibilityIdentifier("inbox.cleanConfirm")
                    Button("Cancel", role: .cancel) {}
                } message: {
                    Text(InboxBulk.confirmMessage(count: cleanScope.count, filters: filterNames, query: query))
                }
                // A group title's choices (#10422) in the page's dialog, as Clean up all's, not in a pull-down in the title:
                // on an iPhone a list title holding a menu is drawn as floating over the top scroll edge's film, and
                // after its batch the film stayed (#36577; docs/lessons/ios.md).
                .accessibleConfirmationDialog(groupClearing?.label ?? "", isPresented: Binding(get: { groupClearing != nil }, set: { if !$0 { groupClearing = nil } }),
                                              titleVisibility: .visible, hasCancel: true, presenting: groupClearing) { clear in
                    ForEach(clear.choices) { c in
                        Button(c.title) { batch(next: c.id == "group" ? nextGroupID(after: clear) : nil) { store.setDone(c.items, true) } }
                            .accessibilityIdentifier("inbox.groupClear." + c.id)
                    }
                    Button("Cancel", role: .cancel) {}
                } message: { clear in
                    Text(clear.note)
                }
                // Another assistant is current: the list is its inbox now. What was picked, opened or asked of the one
                // before goes (an item's page, the Muted and Rules lists, a rule's sheet: they read it and would write to
                // it), a source filter too (a mailbox or a connector of the one before would leave the list empty), and
                // Done's groups load their first pages again, from its history. A mail being written stays: it keeps
                // the assistant and the accounts it was started with (`ComposeDraft.manager`), and goes out through it.
                .onChange(of: model.assistantSwitches) {
                    source = ""
                    storedFolder = ""
                    // This assistant's accounts as last kept (it may be offline), then as the hub has them.
                    accounts = InboxMailAccounts.cached(model.assistantManagerID)
                    foldersStore.syncScope()
                    Task {
                        await loadAccounts()
                        await foldersStore.load()
                    }
                    picked = nil
                    autoLoaded = []
                    showingMutes = false
                    showingRules = false
                    showingFolders = false
                    showingBackgroundActivity = false
                    movingFolder = nil
                    ruling = nil
                    editingDraft = nil
                    if !embedded, !path.isEmpty { path = NavigationPath() }
                    // its Inbox opens on Needs You, as any Inbox entered (#9053)
                    bar.enter(query)
                }
                .onChange(of: sourceVisibility) { _, visibility in keepSelectedFilterVisible(visibility) }
                // The section bar (#9053): text in the search shows All, clearing it brings the choice back.
                .onChange(of: query) { _, text in bar.search(text) }
                .onChange(of: layout.choice(.search)) { _, choice in
                    if choice == .hidden { query = ""; searchPresented = false }
                }
                // The Inbox entered again while this page stayed up (the place in front chosen again, a widget, a quick
                // action, its tab on visionOS): Needs You, as every entry opens, so a choice left on FYI or Done
                // can't hide new requests.
                // The list too, unless History is what was asked for (`openInboxHistory`).
                .onChange(of: model.inboxEntries) {
                    bar.enter(query)
                    history = model.inboxHistory != nil
                }
                .stackSegment()
                // History asked for (a link to the former Notifications page, #22964): shown, at the record named.
                .task(id: model.inboxHistory) {
                    guard let request = model.inboxHistory else { return }
                    picked = nil
                    historyFocus = request.focus
                    history = true
                    model.inboxHistory = nil
                }
                // Entered for the first time beneath an item (a place's kept path brought back): the list opens on the
                // item's choice, so Back lands where the item is. Later appearances keep the choice as it was.
                .onAppear {
                    keepSelectedFilterVisible(sourceVisibility)
                    guard !appeared else { return }
                    appeared = true
                    if let item = InboxBarLanding.shared.shown { land(on: item) }
                    #if DEBUG
                    if let choice = Self.debugChoice() { bar.pick(choice) }
                    // `-showInboxHistory YES` (`-inboxHistoryFocus <id>`): the History tab, at that record (screenshots).
                    if UserDefaults.standard.bool(forKey: "showInboxHistory") {
                        historyFocus = UserDefaults.standard.string(forKey: "inboxHistoryFocus")
                        history = true
                    }
                    #endif
                }
                // A plugin enabled or set up since: its sources' items open as it draws them.
                .task(id: extensionSource) { await InboxItemSlots.shared.reload(for: extensionSource) }
                .task(id: "\(model.assistantSwitches)/\(model.hubFeatures.contains("inbox_source_labels"))") { await loadSourceOptions() }
                // A link to one item (`/inbox/<id>`, #9926, HubPage.inboxItem): it opens once it is listed.
                .task(id: model.inboxToOpen) { await openLinkedItem() }
                .task {
                    store.reload()
                    await loadAccounts()
                    await foldersStore.load()
                    // A source kept from another time that no chip stands for now (a connector of another assistant's
                    // items): the list would be empty with nothing to turn off.
                    if !source.isEmpty, source != "feishu", !source.hasPrefix(InboxProjection.Filter.sourceLabelPrefix),
                       !model.hubFeatures.contains("inbox_source_labels"), store.listed, !accounts.contains(where: { $0.id == source }),
                       !connectorSources.contains(where: { $0.id == source }) { source = "" }
                    #if DEBUG
                    // `-showInboxMutes YES`: the Muted list (screenshots).
                    if UserDefaults.standard.bool(forKey: "showInboxMutes") { showingMutes = true }
                    // `-showInboxRules YES`: the Rules list. `-openInboxRule chat|sender|repo`: the rule sheet of the first open
                    // item with one, as its menu opens it; `edit`: Rules, then Edit on the newest rule (screenshots).
                    if UserDefaults.standard.bool(forKey: "showInboxRules") || UserDefaults.standard.string(forKey: "openInboxRule") == "edit" {
                        showingRules = true
                    } else if let tag = UserDefaults.standard.string(forKey: "openInboxRule") {
                        for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
                        for it in openItems {
                            if let m = it.mutes?.first(where: { $0.tag == tag }) { ruling = InboxPolicyTarget(item: it, option: m); break }
                        }
                    }
                    // `-openInboxFirst YES`: open the first open item (detail screenshots).
                    if UserDefaults.standard.bool(forKey: "openInboxFirst") {
                        for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
                        if let first = openItems.first { land(on: first); path = NavigationPath([first]) }
                    }
                    // `-openInboxItem <id>`: open that item (a kind's detail, e.g. a Moments one).
                    if let id = UserDefaults.standard.string(forKey: "openInboxItem") {
                        for _ in 0..<20 where !store.items.contains(where: { $0.id == id }) { try? await Task.sleep(for: .milliseconds(500)) }
                        if let it = store.items.first(where: { $0.id == id }) { land(on: it); path = NavigationPath([it]) }
                    }
                    // `-showInboxPicked <n>`: Select with the first n items in sight picked (#2059 screenshots; 0: none);
                    // `-showInboxPickedDone YES` then marks them done (the toast with Undo).
                    if UserDefaults.standard.object(forKey: "showInboxPicked") != nil {
                        for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
                        picked = Set(pickable.prefix(UserDefaults.standard.integer(forKey: "showInboxPicked")).map(\.key))
                        if UserDefaults.standard.bool(forKey: "showInboxPickedDone") {
                            try? await Task.sleep(for: .milliseconds(800))
                            store.setDone(chosen(picked ?? []), true)
                            picked = nil
                            // where they went: Done, unless the bar's choice was given
                            if UserDefaults.standard.string(forKey: "showInboxSection") == nil { bar.pick(.done) }
                        }
                    }
                    // `-showInboxDue YES` / `-showInboxMerge YES` / `-showInboxTodo YES`: Select with the first two rows picked and the
                    // due sheet open / those two merged / those two added to to-dos for today (#6480 screenshots).
                    let actionKeys = ["showInboxDue", "showInboxMerge", "showInboxTodo"].filter { UserDefaults.standard.bool(forKey: $0) }
                    if let action = actionKeys.first {
                        for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
                        picked = Set(pickable.prefix(2).map(\.key))
                        try? await Task.sleep(for: .milliseconds(800))
                        let two = chosen(picked ?? [])
                        switch action {
                        case "showInboxDue": todoRequest = InboxTodoRequest(items: two) { picked = nil }
                        case "showInboxMerge": store.merge(two) { picked = nil }
                        default: store.addTodos(two, due: .today) { picked = nil }
                        }
                    }
                    // `-showInboxDone YES`: the first group's Done open and scrolled to, its groups' titles sticking (#2059 screenshots).
                    if UserDefaults.standard.bool(forKey: "showInboxDone") {
                        for _ in 0..<20 where store.items.isEmpty || store.history.isEmpty && store.doneDays == nil { try? await Task.sleep(for: .milliseconds(500)) }
                        let share = share
                        if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
                        let done = doneAll(itemProjection.sortedDoneItems)
                        // its newest group open (only Just Now and Today start open), then scrolled to its first row:
                        // Done's title and the group's stick above it
                        if UserDefaults.standard.bool(forKey: "showInboxDoneFolded"),
                           let last = InboxGroups.done(done, now: AppClock.now).filter({ groupOpen("done", $0.key) }).last?.items.last {
                            // `-showInboxDoneFolded YES`: the groups as they start (Just Now and Today open), the last
                            // open row at the top so the folded ones with their counts follow it (#2969 screenshots)
                            try? await Task.sleep(for: .milliseconds(300))
                            scrollTarget = last.key
                        } else if let g = InboxGroups.done(done, now: AppClock.now).first {
                            setGroupOpen("done", g.key, true)
                            try? await Task.sleep(for: .milliseconds(300))
                            scrollTarget = g.items.first?.key
                        } else if bar.chosen == .all {
                            // the hub's day counts and nothing loaded yet (#2969): Done's groups are folded, so the
                            // last open row above it goes to the top (a List scrolls to rows, not headers); Done
                            // chosen alone is at the top already
                            try? await Task.sleep(for: .milliseconds(300))
                            scrollTarget = [InboxItem.Tier.action, .fyi].flatMap { share.byTier[$0] ?? [] }.last?.key
                        }
                    }
                    // `-showInboxJump <group>` ("week", "month", "d:2026-11-06"…): Done open and jumped to that group, its first
                    // page loaded from the hub's history (#2969 screenshots: exact counts on groups not loaded before).
                    if let key = UserDefaults.standard.string(forKey: "showInboxJump"), !key.isEmpty {
                        for _ in 0..<20 where store.items.isEmpty || store.doneDays == nil { try? await Task.sleep(for: .milliseconds(500)) }
                        if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
                        setGroupOpen("done", key, true)
                        autoLoaded.insert(key)
                        store.loadDoneGroup(key, range: InboxGroups.timeRange(key, now: AppClock.now))
                        for _ in 0..<50 where store.groupLoading.contains(key) || store.history.isEmpty { try? await Task.sleep(for: .milliseconds(100)) }
                        try? await Task.sleep(for: .milliseconds(300))
                        scrollTarget = store.history.filter { InboxGroups.timeKey($0.doneAt, now: AppClock.now, recent: true) == key }
                            .max { ($0.doneAt ?? .distantPast) < ($1.doneAt ?? .distantPast) }?.key
                    }
                    // `-showInboxPickGroups YES`: Select with the mail group folded and picked whole and the Lark group picked.
                    if UserDefaults.standard.bool(forKey: "showInboxPickGroups") {
                        for _ in 0..<20 where store.open.isEmpty { try? await Task.sleep(for: .milliseconds(500)) }
                        let groups = groupsOf(share.byTier[.action] ?? [])
                        if let mail = groups.first(where: { $0.key.hasPrefix("mail:") }) { setGroupOpen("action", mail.key, false) }
                        picked = Set(groups.filter { $0.key == "lark" || $0.key.hasPrefix("mail:") }.flatMap(\.items).map(\.key))
                        if UserDefaults.standard.bool(forKey: "showInboxPickedDone") {
                            try? await Task.sleep(for: .milliseconds(800))
                            store.setDone(chosen(picked ?? []), true)
                            picked = nil
                        }
                    }
                    // `-openInboxAsk <id>`: open that waiting agent's row as a tap does (a sessionless card in its sheet, #4059).
                    if let id = UserDefaults.standard.string(forKey: "openInboxAsk") {
                        for _ in 0..<20 where !model.pendingInteractions.contains(where: { $0.id == id }) { try? await Task.sleep(for: .milliseconds(500)) }
                        if let ix = model.pendingInteractions.first(where: { $0.id == id }) { open(ix) }
                    }
                    #endif
                }
    }

    // MARK: Groups (#2059)

    /// The sections' parts, as the list draws them.
    private var share: InboxShare {
        InboxShare(byTier: kind == "agent" ? [:] : itemProjection.byTier, agents: waitingAgents, done: itemProjection.doneItems)
    }

    private var groupFolds: [String: Bool] { (try? JSONDecoder().decode([String: Bool].self, from: Data(groupFoldsJSON.utf8))) ?? [:] }

    private static func groupID(_ section: String, _ key: String) -> String { "|\(section)|\(key)" }

    private func groupOpen(_ section: String, _ key: String) -> Bool {
        groupFolds[Self.groupID(section, key)] ?? InboxGroups.openAtFirst(section: section, key: key)
    }

    private func setGroupOpen(_ section: String, _ key: String, _ open: Bool) {
        var f = groupFolds
        f[Self.groupID(section, key)] = open
        groupFoldsJSON = (try? JSONEncoder().encode(f)).flatMap { String(data: $0, encoding: .utf8) } ?? ""
    }

    /// A section's items by source (the chips' order) or by time.
    private func groupsOf(_ items: [InboxItem]) -> [InboxGroups.Group] {
        if grouping == InboxGroups.Grouping.time.rawValue {
            return InboxGroups.byTime(items, now: AppClock.now, at: \.updatedAt)
        }
        let order = ["lark"] + accounts.map { "mail:\($0.id)" } + connectorSources.map { "c:\($0.id)" }
        return InboxGroups.bySource(items, order: order) { id in accounts.first { $0.id == id }?.email ?? id }
    }

    /// Whether a section shows its groups' titles: two groups or more, or the agents waiting above its items.
    private func titled(_ tier: InboxItem.Tier, groups: [InboxGroups.Group], agents: Int) -> Bool {
        tier != .working && (groups.count > 1 || (agents > 0 && !groups.isEmpty))
    }

    /// Whether a Done group is complete: a page of its own reached its start, or (unfiltered) as many are loaded as the
    /// hub counts. The list's done rows are not a group being complete: after #5549 it carries only the newest 200 of them.
    static func doneGroupComplete(_ key: String, _ n: Int, groupComplete: Set<String>, counts: [String: Int], filtered: Bool) -> Bool {
        if groupComplete.contains(key) { return true }
        return !filtered && n >= counts[key, default: 0]
    }

    /// Done's groups (#2969). With the hub's day counts (#2967; the current assistant's, as the history is) every group they
    /// name is listed with its count, loaded or not, and loads its own items when it opens; filtered or searched, the
    /// counts are of what is loaded ("n+" until the group is complete), and `next` is the group "Show Older" loads.
    /// Without them, as before: what the history has loaded, "n+" on the last group while there is more.
    private func doneGroups(_ done: [InboxItem], days: [String: Int]?) -> (groups: [DoneGroup], next: DoneGroup?) {
        let now = AppClock.now
        let loaded = InboxGroups.done(done, now: now)
        guard let days else {
            let more = store.historyMore && !store.history.isEmpty
            return (loaded.enumerated().map { i, g in
                DoneGroup(group: g, count: g.items.count, plus: i == loaded.count - 1 && more, more: false, range: InboxGroups.timeRange(g.key, now: now))
            }, nil)
        }
        let filtered = !source.isEmpty || !kind.isEmpty || !query.isEmpty || !activeFolder.isEmpty
        let counts = InboxGroups.dayCounts(days, now: now, just: filtered ? 0 : loaded.first { $0.key == "just" }?.items.count ?? 0)
        let byKey = Dictionary(loaded.map { ($0.key, $0.items) }, uniquingKeysWith: +)
        // complete: a page of its own reached its start, or (unfiltered) as many are loaded as the hub counts. The
        // list's done rows are not a group being complete: after #5549 it carries only the newest 200 of them.
        func complete(_ key: String, _ n: Int) -> Bool {
            Self.doneGroupComplete(key, n, groupComplete: store.groupComplete, counts: counts, filtered: filtered)
        }
        func group(_ key: String) -> DoneGroup {
            let items = byKey[key] ?? []
            let done = complete(key, items.count)
            return DoneGroup(group: InboxGroups.Group(key: key, title: InboxGroups.timeTitle(key), items: items),
                             count: filtered ? items.count : max(items.count, counts[key, default: 0]), plus: filtered && !done, more: !done,
                             range: InboxGroups.timeRange(key, now: now))
        }
        let keys = InboxGroups.sortedKeys(filtered ? Array(byKey.keys) : Array(byKey.keys) + Array(counts.keys), now: now)
        let next = filtered ? InboxGroups.sortedKeys(counts.keys, now: now).first { !complete($0, 0) } : nil
        return (keys.map(group), next.map(group))
    }

    /// "Show Older" under Done or in one of its groups: one more page. In a group it loads the first page by itself when
    /// it shows (the group opened), once: the next ones are a tap each, so opening 1+ Month doesn't stream in all of it.
    private func olderRow(loading: Bool, auto: String? = nil, run: @escaping () -> Void) -> some View {
        Button(loading ? String(localized: "Loading…") : String(localized: "Show Older"), action: run)
            .disabled(loading)
            .lineLimit(1)
            .listRowSeparator(.hidden)
            .themedRow()
            .onAppear {
                guard let auto, !autoLoaded.contains(auto) else { return }
                autoLoaded.insert(auto)
                run()
            }
    }

    /// Done as shown: the list's done items, then the history's it doesn't have (the current assistant's, as the
    /// store reads it), newest done first.
    private func doneAll(_ listed: [InboxItem]) -> [InboxItem] {
        let have = Set(listed.map(\.key))
        let filter = InboxProjection.Filter(source: source, kind: kind, query: query, folder: activeFolder)
        let older = store.history.filter { $0.isDone && !have.contains($0.key) && filter.matches($0) }
        return older.isEmpty ? listed : (listed + older).sorted { ($0.doneAt ?? .distantPast) > ($1.doneAt ?? .distantPast) }
    }

    /// A group's title: it opens / closes the group (sticking at the top while its rows scroll by); selecting, its tick
    /// picks or unpicks all of it, folded or not, and "n selected" says what is picked in it.
    /// `clear`: FYI's and Collapsed's choice of the group or the whole section (#10422), none while selecting.
    private func groupHeader(_ section: String, _ g: InboxGroups.Group, count: Int, more: Bool = false, pickable: Bool,
                             clear: InboxGroupClear? = nil) -> some View {
        let open = groupOpen(section, g.key)
        let n = picked.map { p in g.items.filter { p.contains($0.key) }.count } ?? 0
        return HStack(spacing: Theme.Space.sm) {
            if picked != nil && pickable {
                Button { pickGroup(g.items) } label: {
                    ThemedIcon(n == 0 ? Theme.Icon.unchecked : n == g.items.count ? Theme.Icon.successFilled : Theme.Icon.partlyChecked)
                        .font(Theme.Font.heading)
                        .foregroundStyle(n == 0 ? Color.secondary : Theme.accent)
                        .tapTargetHeight()
                        // A finger wide too, the title where it was: hit over the header's inset and the gap before the
                        // title, whose own button, drawn after it, keeps its taps (#6658).
                        .tapTargetOutset(.horizontal)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Select All in \(g.title)"))
                .accessibilityIdentifier("inbox.pickGroup")
            }
            Button {
                withAnimation(Theme.Motion.standard) { setGroupOpen(section, g.key, !open) }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    DisclosureChevron(open: open).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                    // the section's title size, not its weight: a level under it ("Done · 2088"), not above it (#2969)
                    Text(g.title).font(Theme.Font.caption).foregroundStyle(.secondary)
                    Text(verbatim: more ? "\(count)+" : "\(count)").font(Theme.Font.caption).foregroundStyle(.tertiary)
                    Spacer(minLength: 0)
                }
                .lineLimit(1)
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("inbox.groupTitle")
            if n > 0 { Text("\(n) Picked").font(Theme.Font.caption).foregroundStyle(Theme.accent).lineLimit(1) }
            if let clear { groupClearButton(clear) }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush) // its buttons are the room above and below (#6576)
        .id(Self.groupID(section, g.key))
    }

    /// A group title's Mark All Seen / Clear All (#10422): the group's items or the whole section's, each filed at once
    /// with Undo on the toast, as the section's own button. A plain button: its two choices are the page's dialog
    /// (`groupClearing`), not a `Menu` in the title (#36577); with a filter or a search on, the dialog says what "all" covers.
    private func groupClearButton(_ clear: InboxGroupClear) -> some View {
        Button { groupClearing = clear } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text(clear.label)
                ThemedIcon(Theme.Icon.pullDown).font(Theme.Font.labelStrong).accessibilityHidden(true) // the dialog says what follows
            }
            .font(Theme.Font.secondary)
            .lineLimit(1)
            .fixedSize() // its words whole; a long group title gives way
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.borderless)
        .accessibilityIdentifier("inbox.groupClear")
    }

    /// The title after `clear`'s group in its section as the list shows it now (nil after the last): the list's top after
    /// that group's batch.
    private func nextGroupID(after clear: InboxGroupClear) -> String? {
        let groups = groupsOf(share.byTier[clear.tier] ?? [])
        guard let i = groups.firstIndex(where: { $0.key == clear.group }), i + 1 < groups.count else { return nil }
        return Self.groupID(clear.tier.rawValue, groups[i + 1].key)
    }

    /// A batch filed from the list (a group title's choice, a section's own button, Mark as Done on a selection, Clean up
    /// all; #36577): the rows leave, unanimated, and the list is a new one. On an iPhone the top scroll edge's film from a
    /// title stuck before a batch could stay over the page, rows or not, until the list was rebuilt (History and back); the
    /// film is the list's own, so a new list has none. Its place: the next group's title at the top after a group's
    /// batch from a scrolled list (`next`), else the list's top. Undo only brings rows back and keeps the list.
    private func batch(next: String? = nil, _ file: () -> Void) {
        reopenAt = scrolled ? next : nil
        withTransaction(\.disablesAnimations, true) {
            file()
            listGeneration &+= 1
        }
    }

    private func pickGroup(_ items: [InboxItem]) {
        guard var p = picked else { return }
        let keys = items.map(\.key)
        if keys.allSatisfy(p.contains) { p.subtract(keys) } else { p.formUnion(keys) }
        picked = p
        Haptics.tap()
    }

    // MARK: Select (#2059)

    /// What Select can pick: the open items in sight (the section the bar shows, or under All the sections shown open;
    /// In Progress is always open; in the groups shown open). The agents waiting and the done items stay as they are,
    /// dimmed. What was picked stays picked when the bar's choice changes.
    private var pickable: [InboxItem] {
        let share = share
        let chosen = bar.chosen
        return InboxItem.Tier.allCases.filter { InboxBar.draws($0, chosen: chosen) && (chosen != .all || folds.isOpen($0.rawValue)) }.flatMap { tier -> [InboxItem] in
            let items = share.byTier[tier] ?? []
            let groups = tier == .working ? [] : groupsOf(items)
            guard titled(tier, groups: groups, agents: tier == .action ? share.agents.count : 0) else { return items }
            return groups.filter { groupOpen(tier.rawValue, $0.key) }.flatMap(\.items)
        }
    }

    @ToolbarContentBuilder private var ordinaryToolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) { historyControl }
        if model.isMultiHub {
            // Each hub has its own inbox (docs/protocol/multi-hub.md「Terminology」): whose this is, and the others.
            ToolbarItem(placement: .topBarLeading) { HubSwitcher(compact: true) }
        }
        // the list's own actions: not over History
        if !history {
            if layout.shows(.selectionActions) {
                ToolbarItem(placement: .topBarTrailing) { selectButton }
            }
            ToolbarItem(placement: .topBarTrailing) { moreMenu(selection: false) }
        }
        #if os(iOS)
        if history {
            ToolbarItem(placement: .topBarTrailing) { InboxHistoryKindMenu() }
        }
        #endif
    }

    /// iPhone shell: one trailing action; selection and the hub scope join the page's other settings.
    @ToolbarContentBuilder private var phoneToolbar: some ToolbarContent {
        ToolbarItem(placement: .principal) { historyControl }
        if !history {
            if layout.choice(.selectionActions) == .pinned {
                ToolbarItem(placement: .topBarTrailing) { selectButton }
            }
            ToolbarItem(placement: .topBarTrailing) { moreMenu(selection: true) }
        }
        #if os(iOS)
        if history {
            ToolbarItem(placement: .topBarTrailing) { InboxHistoryKindMenu() }
        }
        #endif
    }

    @ViewBuilder private var historyControl: some View {
        if layout.shows(.history) {
            InboxViewSwitch(history: $history)
        } else if history {
            Button("Inbox") { history = false }
        } else {
            ConnectionTitle(title: String(localized: "Inbox"))
        }
    }

    private var selectButton: some View {
        Button("Select") { withAnimation(Theme.Motion.standard) { picked = [] } }
            .disabled(pickable.isEmpty)
            .accessibilityIdentifier("inbox.select")
    }

    private func moreMenu(selection: Bool) -> some View {
        Menu {
            if layout.shows(.selectionActions, at: .more, native: selection ? .more : .pinned) { selectButton }
            if selection {
                if model.isMultiHub, let current = model.hub?.group {
                    Picker("hub", selection: Binding(get: { current }, set: { model.selectHub($0) })) {
                        ForEach(model.groupIDs, id: \.self) { g in
                            Label(model.groupName(g), systemImage: Theme.Icon.hubGroup).tag(g)
                        }
                    }
                    .accessibilityIdentifier("hub.switcher")
                }
                Divider()
            }
            layoutMenuItems
            if model.assistantMain != nil {
                Button { showingBackgroundActivity = true } label: {
                    Label("Background activity", systemImage: Theme.Icon.recent)
                }
                .accessibilityIdentifier("inbox-background-activity")
                Divider()
            }
            cleanButton
            Divider()
            // Not offered while the hub's mail module is off: it could not be sent (#15995).
            if MailModule.access.offersMail {
                Button { composing = ComposeDraft(accountID: accounts.first?.id ?? "", manager: model.assistantManagerID, accounts: accounts) } label: { Label("New Email", systemImage: Theme.Icon.compose) }
                    .disabled(accounts.isEmpty)
            }
            Button { showingMutes = true } label: { Label("Muted [Inbox Mutes View e5e468]", systemImage: Theme.Icon.mute) }
            Button { showingRules = true } label: { Label("Rules [Inbox Policy]", systemImage: Theme.Icon.inboxRule) }
            if foldersStore.supported, layout.choice(.folders) != .hidden {
                Button { showingFolders = true } label: { Label("Folders…", systemImage: Theme.Icon.folder) }
                    .accessibilityIdentifier("inbox.foldersSettings")
            }
            // Every source subscription, with the Inbox's other settings, once the hub shows them (#2041).
            if model.hubFeatures.contains(SubscriptionsUI.feature) {
                Button { showingSubscriptions = true } label: {
                    if model.hubFeatures.contains(SubscriptionsUI.sourcesFeature) { // every source of the Inbox (#5278)
                        Label("Inbox Sources", systemImage: Theme.Icon.subscriptions)
                    } else {
                        Label("Subscriptions [Source Subscriptions]", systemImage: Theme.Icon.subscriptions)
                    }
                }
                .accessibilityIdentifier("inbox.subscriptions")
            }
        } label: { ThemedIcon(Theme.Icon.moreMenu) }
        .accessibilityLabel("More")
        .accessibilityIdentifier("inbox.more")
    }

    @ViewBuilder private var layoutMenuItems: some View {
        if layout.choice(.search) == .more {
            Button { searchPresented.toggle(); if !searchPresented { query = "" } } label: {
                Label("Search Inbox", systemImage: Theme.Icon.search)
            }
        }
        if layout.choice(.history) == .more {
            Button { history = true } label: { Label("History [Inbox]", systemImage: Theme.Icon.recent) }
        }
        if layout.choice(.filters) == .more {
            Picker("Inbox Filters", selection: $storedKind) {
                Text("All").tag("")
                ForEach(Self.kinds, id: \.0) { key, title in
                    if sourceVisibility.shows(kind: key) { Text(title).tag(key) }
                }
            }
        }
        if layout.choice(.sourceScopes) == .more { sourcePicker(sourceChoices) }
        if foldersShown, layout.choice(.folders) == .more {
            Picker("Folders", selection: $storedFolder) {
                Text("All folders").tag("")
                Text("Unfiled").tag(InboxFolders.unfiledFilter)
                ForEach(itemProjection.knownFolders, id: \.self) { folder in Text(folder).tag(folder) }
            }
        }
    }

    /// The picked items the list still has open (one filed meanwhile, elsewhere, drops out).
    private func chosen(_ picked: Set<String>) -> [InboxItem] { openItems.filter { picked.contains($0.key) } }

    @ToolbarContentBuilder private func selectingToolbar(_ picked: Set<String>) -> some ToolbarContent {
        let pickable = pickable
        let all = !pickable.isEmpty && pickable.allSatisfy { picked.contains($0.key) }
        let chosen = chosen(picked)
        ToolbarItem(placement: .principal) {
            Text("\(chosen.count) Selected").font(Theme.Font.heading).lineLimit(1)
        }
        if shell != nil {
            // iPhone's place root has one leading button, ☰, so Select All belongs with the other selection actions below.
            ToolbarItemGroup(placement: .bottomBar) {
                // Select All adds what is in sight (a folded group picked whole stays picked); Deselect All clears all.
                Button(all ? String(localized: "Deselect All") : String(localized: "Select All")) {
                    self.picked = all ? [] : picked.union(pickable.map(\.key))
                }
                .disabled(pickable.isEmpty)
                .accessibilityIdentifier("inbox.selectAll")
                Spacer()
            }
        } else {
            // The iPad and other non-shell layouts keep their original leading Select All beside Back or the hub picker.
            ToolbarItem(placement: .topBarLeading) {
                Button(all ? String(localized: "Deselect All") : String(localized: "Select All")) {
                    self.picked = all ? [] : picked.union(pickable.map(\.key))
                }
                .disabled(pickable.isEmpty)
                .accessibilityIdentifier("inbox.selectAll")
            }
        }
        ToolbarItem(placement: .topBarTrailing) {
            Button("Done") { withAnimation(Theme.Motion.standard) { self.picked = nil } }
                .accessibilityIdentifier("inbox.selectDone")
        }
        // One item across the bar, so the three actions are measured together: the words where they fit, and where they do not
        // (large text, a long language) Add to To-Dos is an icon, still named for VoiceOver. Separate toolbar items would fold
        // Mark as Done into an overflow menu instead.
        ToolbarItem(placement: .bottomBar) {
            ViewThatFits(in: .horizontal) {
                pickedBar(words: true)
                pickedBar(words: false)
            }
            .frame(maxWidth: .infinity)
        }
    }

    /// The bar's three actions. Merge: the picked rows become one row (undoable); Add to To-Dos asks the due time; Mark as Done is
    /// one request with Undo on the toast (`InboxStore.setDone`). Each ends selecting when it went through, a batch (`batch`).
    private func pickedBar(words: Bool) -> some View {
        let chosen = chosen(picked ?? [])
        return HStack(spacing: Theme.Space.l) {
            Button("Merge Rows") {
                store.merge(chosen) { batch { self.picked = nil } }
            }
            .disabled(!InboxStore.canMerge(chosen))
            .accessibilityIdentifier("inbox.mergePicked")
            Menu {
                InboxDueButtons(add: { due in addTodos(chosen, due) }, pick: { todoRequest = InboxTodoRequest(items: chosen) { batch { self.picked = nil } } })
            } label: {
                if words {
                    Text("Add to To-Dos")
                } else {
                    Label("Add to To-Dos", systemImage: Theme.Icon.todo).labelStyle(.iconOnly)
                }
            }
            .disabled(chosen.isEmpty)
            .accessibilityLabel("Add to To-Dos")
            .accessibilityIdentifier("inbox.todoPicked")
            Spacer(minLength: 0)
            Button("Mark as Done") {
                batch {
                    store.setDone(chosen, true)
                    self.picked = nil
                }
            }
            .disabled(chosen.isEmpty)
            .accessibilityIdentifier("inbox.markPickedDone")
        }
        .lineLimit(1)
        .buttonStyle(.borderless)
    }

    /// Add to To-Dos with a due: one to-do per row; selecting ends once they were added.
    private func addTodos(_ items: [InboxItem], _ due: InboxDue) {
        store.addTodos(items, due: due) { batch { self.picked = nil } }
    }

    private func pick(_ it: InboxItem) {
        guard var p = picked else { return }
        if p.contains(it.key) { p.remove(it.key) } else { p.insert(it.key) }
        picked = p
        Haptics.tap()
    }

    // MARK: Clear All

    /// The names of the filters on now (Lark, a mailbox, a connector; @Me, DMs…), for what Clear All covers.
    private var filterNames: [String] {
        var names: [String] = []
        if source == "feishu" {
            names.append(String(localized: "Lark [Inbox Event Views 7e4419]"))
        } else if let a = accounts.first(where: { $0.id == source }) {
            names.append(Self.short(a.email))
        } else if let c = connectorSources.first(where: { $0.id == source }) {
            names.append(c.name)
        } else if !source.isEmpty {
            names.append(sourceChoices.first(where: { $0.id == source })?.name
                         ?? InboxProjection.Filter(source: source).sourceLabel ?? source)
        }
        if let k = Self.kinds.first(where: { $0.0 == kind }) { names.append(k.1) }
        if !activeFolder.isEmpty {
            names.append(activeFolder == InboxFolders.unfiledFilter
                ? String(localized: "Unfiled")
                : (InboxFolders.folderCrumbs(activeFolder).last?.name ?? activeFolder))
        }
        return names
    }

    /// What Clear All covers: the open items the list shows now (its filters and search). The Agents
    /// waiting at the top are not inbox items: they wait for an answer, not to be filed.
    private var cleanScope: [InboxItem] { kind == "agent" ? [] : openItems }

    /// Clear All, with what it covers and how many under the name: files every open item in view as dismissed; from
    /// `InboxBulk.confirmFrom` items on it asks first. One request, Undo after (docs/assistant/inbox.md「Clean up all」).
    private var cleanButton: some View {
        let scope = cleanScope
        // Nothing to count yet (#7551): nothing shown while the list is read (the page's spinner), or after a read that
        // failed (its red line); then the menu says no scope at all rather than that nothing is left.
        let unread = store.items.isEmpty
        let line = InboxBulk.scopeLine(filters: filterNames, query: query, count: scope.count,
                                       loading: unread && (store.loading || !store.listed), failed: unread && store.error != nil)
        return Button { clean(confirmed: false) } label: {
            Label("Clean up all", systemImage: Theme.Icon.cleanUpAll)
            if let line { Text(line) }
        }
        .disabled(scope.isEmpty)
        // A menu item's subtitle is drawn but not read out: the spoken name says what it covers and how many too.
        .accessibilityLabel(line.map { Text("Clean up all") + Text(verbatim: String(localized: ", ")) + Text($0) } ?? Text("Clean up all"))
        .accessibilityIdentifier("inbox.cleanUpAll")
    }

    private func clean(confirmed: Bool) {
        let scope = cleanScope
        if !confirmed && InboxBulk.needsConfirm(scope.count) {
            confirming = true
            return
        }
        batch { store.clean(scope) }
    }

    // MARK: Nothing open (#7551)

    /// What the list says with nothing open in it: the seal for the whole Inbox only.
    nonisolated enum EmptyKind: Equatable {
        /// No chip and no search: the whole Inbox is done.
        case caughtUp
        /// A source or kind chip leaves nothing open (a search too, maybe): the Inbox outside it may still hold plenty.
        case filtered
        /// A search alone finds nothing open.
        case noMatch
        /// The section the bar shows has nothing while others have rows, or Done shows nothing (#9053): said in the
        /// section's own words.
        case section
    }

    /// The web's rule (#7478): a chip or folder, with or without a search, is "filters"; a search alone is "no matches".
    nonisolated static func emptyKind(source: String, kind: String, query: String, folder: String = "") -> EmptyKind {
        if !source.isEmpty || !kind.isEmpty || !folder.isEmpty { return .filtered }
        return query.isEmpty ? .caughtUp : .noMatch
    }

    /// What a chosen section says with nothing in it (#9053), the other sections' counts on the bar right above it.
    nonisolated static func emptyTitle(_ choice: InboxChoice) -> String {
        switch choice {
        case .action: String(localized: "Nothing Needs You")
        case .working: String(localized: "Nothing in Progress")
        case .fyi: String(localized: "Nothing to Read")
        case .noise: String(localized: "Nothing Collapsed")
        case .done: String(localized: "Nothing Done Yet")
        case .all: String(localized: "All Caught Up")
        }
    }

    /// The line under a chosen empty section's title (docs/assistant/inbox.md "Section bar"): the rest are a choice away,
    /// or for Done what fills it.
    nonisolated static func emptyMessage(_ choice: InboxChoice) -> String {
        choice == .done ? String(localized: "What you mark done shows up here.")
            : String(localized: "The rest are in the other sections above.")
    }

    /// Nothing open: All Caught Up and its seal, or under the chips or a search a neutral mark that says what is empty and
    /// the way back to the whole Inbox (the chips are kept on this device, so a list left filtered opens filtered); a
    /// section chosen on the bar with nothing in it says so in its own words.
    @ViewBuilder private func emptyState(_ empty: EmptyKind) -> some View {
        switch empty {
        case .section:
            // An open section is empty only while another has rows (`InboxBar.empty`); Done also when nothing is open
            // anywhere, so it says what fills it instead of pointing at sections that may be empty too.
            EmptyStateView(symbol: Theme.Icon.inbox, title: Self.emptyTitle(bar.chosen), message: Self.emptyMessage(bar.chosen),
                           tint: .secondary)
        case .caughtUp:
            EmptyStateView(symbol: "checkmark.seal", title: String(localized: "All Caught Up"),
                           message: sourceVisibility.caughtUpMessage)
        case .filtered:
            EmptyStateView(symbol: Theme.Icon.filter, title: String(localized: "Nothing Open Matches These Filters"),
                           message: String(localized: "Clear the filters to see the whole Inbox."),
                           action: (String(localized: "Clear Filters"), clearFilters), tint: .secondary)
        case .noMatch:
            EmptyStateView(symbol: Theme.Icon.search, title: String(localized: "No Matches"), message: String(localized: "Try a different search."),
                           action: (String(localized: "Clear Search"), clearFilters), tint: .secondary)
        }
    }

    /// Clear Filters / Clear Search: back to the whole Inbox, its chips, folder and search all cleared (as the web's).
    private func clearFilters() {
        withAnimation(Theme.Motion.standard) {
            source = ""
            kind = ""
            storedFolder = ""
            query = ""
        }
        Haptics.tap()
    }

    private var list: some View {
        let projection = itemProjection
        let waitingAgents = waitingAgents
        // The current assistant's alone where the hub has several: no manager headings (docs/assistant/managers.md "Pages").
        let share = InboxShare(byTier: kind == "agent" ? [:] : projection.byTier, agents: waitingAgents, done: projection.doneItems)
        // What each section has under the filters and the search: the bar's counts and what the list says when empty.
        let rows = InboxBar.Rows(projection, agents: waitingAgents.count, filter: InboxProjection.Filter(source: source, kind: kind, query: query, folder: activeFolder),
                                 history: store.history, doneDays: store.doneDays)
        let chosen = bar.chosen
        let empty = InboxBar.empty(rows, chosen: chosen, source: source, kind: kind, query: query, folder: activeFolder)
        // The hub's merged list has nothing of an assistant that is offline: said so in place of the empty inbox.
        let offline = model.assistantManagerOffline
        return ScrollViewReader { proxy in
        List {
            // The section bar (#9053): where the Agents list has its quick filters on a phone, above the source chips.
            sectionBar(InboxBar.entries(rows, chosen: chosen))
                .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.page, bottom: Theme.Space.xs, trailing: Theme.Space.page))
                .listRowSeparator(.hidden)
                .themedRow()
            if layout.shows(.filters) || layout.shows(.sourceScopes) {
                filters
                    .listRowInsets(EdgeInsets(top: 4, leading: 0, bottom: 8, trailing: 0))
                    .listRowSeparator(.hidden)
                    .themedRow()
            }
            if foldersShown, layout.shows(.folders) {
                InboxFolderBar(snapshot: projection.folderBar) { next in
                    storedFolder = next
                }
                .listRowInsets(EdgeInsets(top: Theme.Space.flush, leading: Theme.Space.flush, bottom: Theme.Space.s, trailing: Theme.Space.flush))
                .listRowSeparator(.hidden)
                .themedRow()
            }
            // New items the hub holds back until the model sorts them (#1773): above the first item.
            if let line = InboxTriageText.line(store.triage) {
                InboxTriageBanner(line: line, configurable: InboxTriageText.configurable(store.triage, mayChangeSettings: !model.isDemo))
                    .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.page, bottom: Theme.Space.s, trailing: Theme.Space.page))
                    .listRowSeparator(.hidden)
                    .listRowBackground(Color.clear)
            }
            // Sources not read this round keep their earlier items: say so even when triage is otherwise ok (#1849).
            if let unread = InboxTriageText.unread(store.triage) {
                InboxUnreadNotice(text: unread)
                    .listRowInsets(EdgeInsets(top: 0, leading: Theme.Space.page, bottom: Theme.Space.s, trailing: Theme.Space.page))
                    .listRowSeparator(.hidden)
                    .listRowBackground(Color.clear)
            }
            if let error = store.error, store.items.isEmpty {
                Label(error, systemImage: Theme.Icon.error).font(Theme.Font.caption).foregroundStyle(Theme.danger)
                    .themedRow()
            }
            if rows.open == 0 && !store.loading, let offline {
                AssistantOfflineNotice(manager: offline)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            } else if !store.loading, let empty {
                emptyState(empty)
                    .listRowBackground(Color.clear)
                    .listRowSeparator(.hidden)
            }
            // The AI's triage: Needs You (and what it has not looked at yet), FYI, Collapsed (noise); each by source or
            // by time (#2059): a group is its own section, so its title sticks while its rows scroll by. The bar's
            // choice alone, or under All every one with a row, as the page always was (`InboxBar.shows`, as the
            // shared cases ask it).
            ForEach(InboxItem.Tier.allCases.filter { InboxBar.shows($0, rows, chosen: chosen) }, id: \.self) { tier in
                let items = share.byTier[tier] ?? []
                let agents = tier == .action ? share.agents : []
                let groups = tier == .working ? [] : groupsOf(items)
                // Under All a section folds from its title; chosen alone, its title is a heading that keeps its actions.
                let folding = chosen == .all && tier.folds
                let open = !folding || folds.isOpen(tier.rawValue)
                let header = sectionHeader(tier.title, count: items.count + agents.count, key: tier.rawValue, folding: folding,
                                           clear: picked == nil ? InboxPage.clearTitle(tier).map { ($0, { store.setDone(items, true) }) } : nil)
                if titled(tier, groups: groups, agents: agents.count) {
                    Section { EmptyView() } header: { header }
                    if open {
                        if !agents.isEmpty {
                            let g = InboxGroups.Group(key: "agents", title: String(localized: "Agents Waiting on You"), items: [])
                            Section { if groupOpen(tier.rawValue, g.key) { ForEach(agents) { agentRow($0) } } } header: {
                                groupHeader(tier.rawValue, g, count: agents.count, pickable: false)
                            }
                        }
                        let names = filterNames
                        ForEach(groups) { g in
                            Section { if groupOpen(tier.rawValue, g.key) { ForEach(g.items, id: \.key) { row($0) } } } header: {
                                groupHeader(tier.rawValue, g, count: g.items.count, pickable: true,
                                            clear: picked == nil ? InboxGroupClear.make(tier, group: g, section: items, filters: names, query: query) : nil)
                            }
                        }
                    }
                } else {
                    Section {
                        if open {
                            ForEach(agents) { agentRow($0) }
                            ForEach(items, id: \.key) { row($0) }
                        }
                    } header: { header }
                }
            }
            // Done, by when it was done, with the hub's history after the list's few days: chosen alone or under All.
            if InboxBar.showsDone(rows, chosen: chosen) {
                let done = doneAll(projection.sortedDoneItems)
                let days = store.doneDays
                let (dg, nextGroup) = doneGroups(done, days: days)
                let doneCount = days == nil ? done.count : dg.reduce(0) { $0 + $1.count }
                let more = days == nil ? store.historyMore && !store.history.isEmpty : nextGroup != nil || dg.contains { $0.plus }
                let count = more ? "\(doneCount)+" : "\(doneCount)"
                let filtered = !source.isEmpty || !kind.isEmpty || !query.isEmpty || !activeFolder.isEmpty
                let folding = chosen == .all
                let open = !folding || folds.isOpen("done")
                if dg.count > 1 {
                    // Its title as a row, not as the header of a section with nothing in it: as that header (with its
                    // Jump To menu, #2979) its text came out washed like a stuck title's wherever it was, and on an
                    // iPhone the scroll edge reached from the top down to it, over every row between (#4218).
                    Section {
                        doneHeader(count: count, groups: dg, folding: folding, proxy: proxy)
                            .listRowSeparator(.hidden)
                            .listRowBackground(Color.clear)
                            .accessibilityAddTraits(.isHeader)
                    }
                    if open {
                        ForEach(dg) { g in
                            Section {
                                if groupOpen("done", g.id) {
                                    ForEach(g.group.items, id: \.key) { row($0) }
                                    if days != nil && g.more && !filtered {
                                        olderRow(loading: store.groupLoading.contains(g.id), auto: g.id) { store.loadDoneGroup(g.id, range: g.range) }
                                    }
                                }
                            } header: {
                                groupHeader("done", g.group, count: g.count, more: g.plus, pickable: false)
                            }
                        }
                        if days == nil && store.historyMore && !store.history.isEmpty {
                            olderRow(loading: store.historyLoading) { store.loadOlderDone() }
                        }
                        if let nextGroup {
                            olderRow(loading: store.groupLoading.contains(nextGroup.id)) { store.loadDoneGroup(nextGroup.id, range: nextGroup.range) }
                        }
                    }
                } else {
                    Section {
                        if open {
                            ForEach(done, id: \.key) { row($0) }
                            if let nextGroup {
                                olderRow(loading: store.groupLoading.contains(nextGroup.id)) { store.loadDoneGroup(nextGroup.id, range: nextGroup.range) }
                            } else if days == nil && store.historyMore && !store.history.isEmpty {
                                olderRow(loading: store.historyLoading) { store.loadOlderDone() }
                            }
                        }
                    } header: {
                        doneHeader(count: count, groups: [], folding: folding, proxy: proxy)
                    }
                }
            }
        }
        // A list that has just emptied, or that a batch filed rows from (`batch`), is a new one: on an iPhone the top scroll
        // edge's film (#4218's) from a title stuck before Clear All or a group's Mark All Seen stayed over the page (the
        // section bar, the chips, the rows left or the empty state) until the list was rebuilt (#36097, #36577). The film
        // is the list's own (`ScrollEdgeEffectView` in its collection view), so a new list has none. It opens at its top
        // (its search field showing), or after a group's batch with the next group's title there (`reopenAt`). Swapped,
        // not cross-faded: a fade would draw the bar and the chips twice (docs/lessons/ios.md).
        .id(listGeneration)
        .onChange(of: empty == nil) { _, hasRows in
            if !hasRows { withTransaction(\.disablesAnimations, true) { listGeneration &+= 1 } }
        }
        .onScrollGeometryChange(for: Bool.self) { $0.contentOffset.y + $0.contentInsets.top > 1 } action: { _, away in scrolled = away }
        .task(id: listGeneration) {
            guard let id = reopenAt else { return }
            reopenAt = nil
            await Task.yield() // the new list in place first
            withTransaction(\.disablesAnimations, true) { proxy.scrollTo(id, anchor: .top) }
        }
        .listStyle(.plain)
        .onScrollPhaseChange { _, phase in if phase == .interacting { jumping?.cancel() } }
        .themedPage()
        .refreshable { await store.refresh() }
        .overlay { if store.loading && store.items.isEmpty { ProgressView() } }
        // Done's day counts once the list is in, so Done lists its groups and counts before it opens (#2969); a hub
        // without them gets the history's first page instead
        .task(id: store.listed) { if store.listed { store.loadDoneDays() } }
        .onDisappear { jumping?.cancel() } // left during Jump To's wait (#6661): no poll, no scroll, while unseen
        .onChange(of: scrollTarget) { _, id in
            guard let id else { return }
            withAnimation(Theme.Motion.standard) { proxy.scrollTo(id, anchor: .top) }
            scrollTarget = nil
        }
        }
    }

    // MARK: Section bar (#9053)

    /// Needs You · In Progress · FYI · Collapsed · Done · All with their counts, the grouping at its end: the Agents list's capsule
    /// on iOS (#7033); elsewhere (visionOS) the source and kind filters' own chips below it, the chosen one filled.
    @ViewBuilder private func sectionBar(_ entries: [InboxBar.Entry]) -> some View {
        #if os(iOS)
        CapsuleFilterBar(items: entries.map { e in
            CapsuleFilterItemData(id: e.id, title: e.choice.title, count: e.count, countLook: e.look.map(Self.badgeLook))
        }, selection: bar.chosen.rawValue, choose: { id in
            if let choice = InboxChoice(rawValue: id) { choose(choice) }
        }, scrollID: "inbox.bar", itemIDPrefix: "inbox.bar.", revealsSelection: true, showsTrailing: bar.chosen.groups) {
            groupingMenu
        }
        #else
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(entries) { e in
                    let on = e.choice == bar.chosen
                    let badge = e.count.flatMap { n in e.look.map { (count: n, look: Self.badgeLook($0)) } }
                    // the chip taps itself; a choice tapped again changes nothing
                    chip(e.choice.title, badge: badge, on: on, tinted: true, animated: false) { bar.pick(e.choice) }
                        .accessibilityAddTraits(on ? .isSelected : [])
                        .accessibilityIdentifier("inbox.bar." + e.id)
                }
                if bar.chosen.groups { groupingMenu }
            }
        }
        .accessibilityIdentifier("inbox.bar")
        #endif
    }

    private static func badgeLook(_ look: InboxBar.Look) -> CountBadge.Look {
        switch look {
        case .needs: .needs
        case .neutral: .neutral
        }
    }

    /// A choice tapped: the list swaps at once (hundreds of rows don't animate well); the capsule moves its own mark.
    private func choose(_ choice: InboxChoice) {
        guard choice != bar.chosen else { return }
        Haptics.tap()
        bar.pick(choice)
    }

    /// Where an item opened from outside the list puts it (docs/assistant/inbox.md "Section bar"): the item's choice.
    /// Opens the item a link asked for, as a tap on its row does; a link to an item no longer listed leaves the Inbox as is.
    private func openLinkedItem() async {
        guard let request = model.inboxToOpen else { return }
        let key = InboxItem.key(id: request.id, manager: request.manager)
        for _ in 0..<20 where !store.items.contains(where: { $0.key == key }) {
            try? await Task.sleep(for: .milliseconds(500))
            if Task.isCancelled { return }
        }
        model.inboxToOpen = nil
        guard let item = store.items.first(where: { $0.key == key }) else { return }
        land(on: item)
        path = NavigationPath([item])
    }

    private func land(on item: InboxItem) {
        bar.pick(InboxBar.landing(item))
    }

    #if DEBUG
    /// `-showInboxSection action|working|fyi|noise|done|all` (#9053 screenshots); without it, the launch arguments that show Done
    /// (`-showInboxDone`, `-showInboxJump`) choose Done and `-showInboxPickGroups` the whole page.
    private static func debugChoice() -> InboxChoice? {
        let defaults = UserDefaults.standard
        if let choice = defaults.string(forKey: "showInboxSection").flatMap(InboxChoice.init(rawValue:)) { return choice }
        if defaults.bool(forKey: "showInboxDone") || !(defaults.string(forKey: "showInboxJump") ?? "").isEmpty { return .done }
        if defaults.bool(forKey: "showInboxPickGroups") { return .all }
        return nil
    }
    #endif

    /// By Source / By Time (#2059) at the bar's end, as the Agents list's grouping (#7033); kept on this device. Done is
    /// always by when it was done and In Progress is never grouped, so the bar hides it under those two.
    private var groupingMenu: some View {
        let byTime = grouping == InboxGroups.Grouping.time.rawValue
        return Menu {
            Picker("Group By", selection: Binding(get: { grouping }, set: { g in
                Haptics.tap()
                grouping = g
            })) {
                Text("By Source").tag("")
                Text("By Time").tag(InboxGroups.Grouping.time.rawValue)
            }
        } label: {
            ThemedIcon(Theme.Icon.capsuleGrouping)
                .font(Theme.Font.secondaryMedium)
                .foregroundStyle(Color.primary)
                .tapTargetFrame()
                .contentShape(.rect)
        }
        .labelOnlyMenu()
        .buttonStyle(.plain)
        .accessibilityIdentifier("inbox.grouping")
        .accessibilityLabel(String(localized: "Grouping: \(byTime ? String(localized: "By Time") : String(localized: "By Source"))"))
    }

    /// Done's title: opens / closes it under All (chosen alone on the bar, a heading that doesn't fold); "Jump To" lists
    /// its groups with their counts, and collapses or expands them all.
    private func doneHeader(count: String, groups: [DoneGroup], folding: Bool, proxy: ScrollViewProxy) -> some View {
        let open = folds.isOpen("done")
        let title = Text(verbatim: "\(String(localized: "Done [Inbox View 59f6c8]")) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(.secondary)
        return HStack(spacing: Theme.Space.sm) {
            if folding {
                Button {
                    withAnimation(Theme.Motion.standard) { folds.toggle("done") }
                } label: {
                    HStack(spacing: Theme.Space.sm) {
                        title
                        DisclosureChevron(open: open).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                        Spacer(minLength: 0)
                    }
                    .lineLimit(1)
                    .tapTargetHeight()
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("inbox.doneTitle")
            } else {
                // as tall as a title that folds
                title.lineLimit(1)
                    .tapTargetHeight()
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("inbox.doneHeading")
                Spacer(minLength: 0)
            }
            if groups.count > 1 {
                Menu {
                    ForEach(groups) { g in
                        Button { jump(to: g, proxy: proxy) } label: { Text(g.group.title); Text(verbatim: g.plus ? "\(g.count)+" : "\(g.count)") }
                    }
                    Divider()
                    Button("Collapse All") { for g in groups { setGroupOpen("done", g.id, false) } }
                    Button("Expand All") { for g in groups { setGroupOpen("done", g.id, true) } }
                } label: {
                    // a finger wide too: the two-character zh-Hans label is about 30 pt
                    Text("Jump To").font(Theme.Font.secondary).lineLimit(1)
                        .tapTargetHeight()
                        .scaledFrame(minWidth: Theme.Size.tapTarget, alignment: .trailing)
                        .frame(minWidth: Theme.Size.tapTarget, alignment: .trailing)
                        .contentShape(.rect)
                }
                .accessibilityIdentifier("inbox.jumpTo")
            }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush)
        .id("|done")
    }

    /// Jump To one of Done's groups: Done and the group open, then scrolled to its first row (its title sticks above it;
    /// a List scrolls to rows, which are identified by `InboxItem.key`, not to section headers). A group none of whose
    /// items has come yet loads its first page (#2969; opening it does), then scrolls once one is there.
    private func jump(to g: DoneGroup, proxy: ScrollViewProxy) {
        // Done chosen on the bar is open whatever its fold under All
        if bar.chosen == .all && !folds.isOpen("done") { folds.toggle("done") }
        setGroupOpen("done", g.id, true)
        let key = g.id
        if g.more {
            autoLoaded.insert(key)
            store.loadDoneGroup(key, range: g.range)
        }
        jumping?.cancel()
        jumping = Task { @MainActor in
            try? await Task.sleep(for: .milliseconds(120))
            var first = g.group.items.first?.key
            // up to 5 s for its first page: then the group's first item, newest first, as Done lists it
            for _ in 0..<Self.jumpWaitTries where first == nil && !Task.isCancelled {
                try? await Task.sleep(for: .milliseconds(100))
                if store.groupLoading.contains(key) { continue }
                first = store.history.filter { InboxGroups.timeKey($0.doneAt, now: AppClock.now, recent: true) == key }
                    .max { ($0.doneAt ?? .distantPast) < ($1.doneAt ?? .distantPast) }?.key
            }
            guard let first, !Task.isCancelled else { return }
            withAnimation(Theme.Motion.standard) { proxy.scrollTo(first, anchor: .top) }
        }
    }

    /// Jump To's wait for a group's first page, in tenths of a second: 5 s. DEBUG `-inboxJumpWait <seconds>` waits longer,
    /// for a UI test to act while it waits (#6661): XCUITest's taps and drags each take seconds on a busy machine.
    private static var jumpWaitTries: Int {
        #if DEBUG
        if UserDefaults.standard.object(forKey: "inboxJumpWait") != nil { return Int(UserDefaults.standard.double(forKey: "inboxJumpWait") * 10) }
        #endif
        return 50
    }

    /// A section title that opens / closes the section, with an optional action on the right (List headers take no
    /// context menu, so it is a visible button). Not `folding` (In Progress, or a section the bar shows alone, #9053): a
    /// plain heading, its action kept.
    private func sectionHeader(_ title: String, count: Int, key: String, folding: Bool, clear: (String, () -> Void)?) -> some View {
        HStack(spacing: Theme.Space.sm) {
            if !folding {
                // In Progress: always open, a plain title (inbox phase 1).
                // as tall as the other sections' titles, which are buttons
                Text("\(title) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(key == "action" ? Color.primary : .secondary).lineLimit(1)
                    .tapTargetHeight()
                    .accessibilityAddTraits(.isHeader)
                    .accessibilityIdentifier("inbox.sectionHeading")
                Spacer(minLength: 0)
            } else {
            Button {
                withAnimation(Theme.Motion.standard) { folds.toggle(key) }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    Text("\(title) · \(count)").font(Theme.Font.sectionHeader).foregroundStyle(key == "action" ? Color.primary : .secondary)
                    DisclosureChevron(open: folds.isOpen(key)).font(Theme.Font.labelHeavy).foregroundStyle(Theme.accent)
                    Spacer(minLength: 0)
                }
                .lineLimit(1)
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("inbox.sectionTitle")
            }
            if let clear {
                Button { batch { clear.1() } } label: {
                    Text(clear.0).tapTargetHeight().contentShape(.rect)
                }
                .font(Theme.Font.secondary)
                .lineLimit(1)
                .buttonStyle(.borderless)
                .accessibilityIdentifier("inbox.clear")
            }
        }
        .textCase(nil)
        .listRowVerticalInsets(Theme.Space.flush)
    }

    private func agentRow(_ ix: Interaction) -> some View {
        Button { open(ix) } label: {
            InboxAgentRow(interaction: ix, machine: model.machine(ix.machineRef), machineName: model.machine(ix.machineRef)?.title ?? ix.machineID)
        }
        .buttonStyle(.plain)
        .disabled(picked != nil)
        .opacity(picked != nil ? Theme.Fade.unavailable : 1)
        .modifier(InboxRowLook())
        .accessibilityIdentifier("inbox.agentRow")
    }

    /// The agent's chat (the assistant's in Chat), where the question / plan / approval waits.
    private func open(_ ix: Interaction) {
        // A card on no session has no chat: it opens by itself (#4059).
        if ix.isSessionless { answering = ix; return }
        InboxWaitingOpen.session(ix.sessionKey, currentHub: model.hub?.group, push: pushChat, open: { model.open(ix.sessionKey) })
    }

    @ViewBuilder private func row(_ it: InboxItem) -> some View {
        let content = InboxRow(item: it, showAccount: accounts.count > 1, activeFolder: foldersShown ? activeFolder : nil, sending: store.sending.contains(it.key),
                               send: { text in Task { await store.send(it, text: text, changes: it.agent?.changes ?? []) } }, edit: { editingDraft = it })
        if let picked {
            // Selecting (#2059): a tap anywhere on the row picks it (its draft's buttons too); a done item can't be picked.
            let on = picked.contains(it.key)
            HStack(alignment: .top, spacing: Theme.Space.m) {
                if !it.isDone {
                    ThemedIcon(on ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                        .font(Theme.Font.heading)
                        .foregroundStyle(on ? Theme.accent : Color.secondary)
                        .scaledFrame(height: Theme.Size.avatar)
                }
                content.allowsHitTesting(false)
            }
            .contentShape(.rect)
            .onTapGesture { if !it.isDone { pick(it) } }
            .opacity(it.isDone ? Theme.Fade.unavailable : 1)
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(it.isDone ? [] : on ? [.isButton, .isSelected] : .isButton)
            .accessibilityIdentifier("inbox.pickRow")
            .modifier(InboxRowLook())
        } else {
        content
            .background { NavigationLink(value: it) { EmptyView() }.opacity(0) }
            .swipeActions(edge: .trailing, allowsFullSwipe: true) {
                if it.isDone {
                    Button { store.setDone(it, false) } label: { Label("Move Back", systemImage: Theme.Icon.undo) }.tint(Theme.accent)
                } else {
                    Button { store.setDone(it, true) } label: { Label("Done [Inbox View 59f6c8]", systemImage: Theme.Icon.done) }.tint(Theme.positive)
                }
            }
            .contextMenu { rowMenu(it) }
            .modifier(InboxRowLook())
        }
    }

    /// A row's long-press menu: Done (or Move Back), then what the item can be muted by — its repository, chat or sender,
    /// the name under each (docs/assistant/inbox.md「Muting」) — then a rule for each of those ("Policies").
    @ViewBuilder private func rowMenu(_ it: InboxItem) -> some View {
        if it.isDone {
            Button { store.setDone(it, false) } label: { Label("Move Back", systemImage: Theme.Icon.undo) }
        } else {
            Button { store.setDone(it, true) } label: { Label("Done [Inbox View 59f6c8]", systemImage: Theme.Icon.done) }
            Menu {
                InboxDueButtons(add: { store.addTodos([it], due: $0) }, pick: { todoRequest = InboxTodoRequest(items: [it]) })
            } label: { Label("Add to To-Dos", systemImage: Theme.Icon.todo) }
        }
        if foldersStore.supported {
            Section {
                Button { movingFolder = it } label: {
                    Label("Move to folder…", systemImage: Theme.Icon.folder)
                    if let folder = it.folder, !folder.isEmpty { Text(verbatim: folder) }
                }
                .accessibilityIdentifier("inbox.row.moveFolder")
            }
        }
        if let mutes = it.mutes, !mutes.isEmpty {
            Section {
                ForEach(mutes, id: \.self) { m in
                    Button { store.mute(it, m) } label: {
                        Label(m.title, systemImage: Theme.Icon.mute)
                        Text(m.shortName)
                    }
                }
            }
            Section { InboxRuleButtons(item: it) { ruling = $0 } }
        }
    }

    // MARK: Filters

    private var sourceVisibility: InboxSourceVisibility {
        InboxSourceVisibility(larkOffered: model.larkFeatures.chats || LarkModule.botEntry.isOffered,
                              mailOffered: MailModule.access.offersMail, stored: store.storedSources)
    }

    private var sourceChoices: [InboxProjection.Source] {
        var choices: [InboxProjection.Source] = []
        if sourceVisibility.lark {
            choices.append(.init(id: "feishu", name: String(localized: "Lark [Inbox Event Views 7e4419]")))
        }
        choices += accounts.map { .init(id: $0.id, name: Self.short($0.email)) }
        choices += connectorSources
        var seen = Set(choices.map(\.id))
        for option in sourceOptions {
            let id: String
            if let label = option.sourceLabel, !label.isEmpty {
                id = InboxProjection.Filter.sourceLabelPrefix + label
            } else {
                if ["lark", "larkcli", "feishu", "mail"].contains(option.source) { continue }
                id = option.source
            }
            if !id.isEmpty && seen.insert(id).inserted {
                choices.append(.init(id: id, name: option.name ?? option.sourceLabel ?? option.source))
            }
        }
        choices += itemProjection.labelSources.filter { seen.insert($0.id).inserted }
        return choices
    }

    private func sourcePicker(_ choices: [InboxProjection.Source]) -> some View {
        Picker("Source", selection: $storedSource) {
            Text("All").tag("")
            ForEach(choices) { choice in Text(choice.name).tag(choice.id) }
        }
    }

    private func sourceMenu(_ choices: [InboxProjection.Source]) -> some View {
        Menu {
            sourcePicker(choices)
        } label: {
            Chip(text: choices.first(where: { $0.id == source })?.name ?? String(localized: "Source"),
                 symbol: Theme.Icon.connectors, look: source.isEmpty ? .neutral : .tint(Theme.accent))
                .tapTargetHeight()
        }
        .accessibilityIdentifier("inbox.sourceFilter")
    }

    private func keepSelectedFilterVisible(_ visibility: InboxSourceVisibility) {
        let selected = visibility.selection(forKind: kind)
        guard selected != kind else { return }
        // All is source + kind; do not leave another source active beneath the reset Mail kind.
        source = ""
        kind = selected
    }

    /// Sources (all, Lark, each mail account) then kinds, as one row of chips; in the BeautifulUI style its filter chips,
    /// wrapping to a second row (no sideways scrolling at the top of a page, like the Agents list).
    @ViewBuilder private var filters: some View {
        if AppStyle.current.usesBeautifulUI {
            LarkFlowLayout(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) {
                filterChip(String(localized: "All"), on: source.isEmpty && kind.isEmpty) { source = ""; kind = "" }
                if layout.shows(.sourceScopes) && (!sourceOptions.isEmpty || !itemProjection.labelSources.isEmpty) {
                    sourceMenu(sourceChoices)
                } else if layout.shows(.sourceScopes) {
                    ForEach(sourceChoices) { choice in
                        filterChip(choice.name, on: source == choice.id) { source = source == choice.id ? "" : choice.id }
                    }
                }
                ForEach(Self.kinds, id: \.0) { k, title in
                    if layout.shows(.filters) && sourceVisibility.shows(kind: k) {
                        filterChip(title, on: kind == k) { kind = kind == k ? "" : k }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, Theme.Space.l)
        } else {
            plainFilters
        }
    }

    private func filterChip(_ title: String, on: Bool, action: @escaping () -> Void) -> some View {
        BUIFilterChip(title, isActive: on) {
            withAnimation(Theme.Motion.standard) { action() }
            Haptics.tap()
        }
    }

    private var plainFilters: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                chip(String(localized: "All"), on: source.isEmpty && kind.isEmpty) { source = ""; kind = "" }
                if layout.shows(.sourceScopes) && (!sourceOptions.isEmpty || !itemProjection.labelSources.isEmpty) {
                    sourceMenu(sourceChoices)
                } else if layout.shows(.sourceScopes) {
                    if sourceVisibility.lark {
                        chip(String(localized: "Lark [Inbox Event Views 7e4419]"), symbol: Theme.Icon.feishuChats, on: source == "feishu") { source = source == "feishu" ? "" : "feishu" }
                    }
                    ForEach(accounts) { a in
                        chip(Self.short(a.email), symbol: Theme.Icon.mail, on: source == a.id) { source = source == a.id ? "" : a.id }
                    }
                    ForEach(connectorSources, id: \.id) { c in
                        chip(c.name, symbol: Theme.Icon.connectors, on: source == c.id) { source = source == c.id ? "" : c.id }
                    }
                }
                if layout.shows(.sourceScopes) && layout.shows(.filters) {
                    Divider().scaledFrame(height: Theme.Size.badge)
                }
                ForEach(Self.kinds, id: \.0) { k, title in
                    if layout.shows(.filters) && sourceVisibility.shows(kind: k) {
                        chip(title, on: kind == k) { kind = kind == k ? "" : k }
                    }
                }
            }
            .padding(.horizontal, Theme.Space.l)
        }
    }

    /// A filter chip. The section bar on visionOS adds a count after the title (`badge`) and tints the chosen chip
    /// as the iOS capsule marks its choice (`tinted`), so the badge's colors read on it; `animated: false` leaves the
    /// change to the caller (a section switch swaps hundreds of rows, which don't animate well).
    private func chip(_ title: String, symbol: String? = nil, badge: (count: Int, look: CountBadge.Look)? = nil, on: Bool,
                      tinted: Bool = false, animated: Bool = true, action: @escaping () -> Void) -> some View {
        Button {
            if animated { withAnimation(Theme.Motion.standard) { action() } } else { action() }
            Haptics.tap()
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if let symbol { ThemedIcon(symbol).font(Theme.Font.label) }
                Text(title)
                if let badge { CountBadge(count: badge.count, look: badge.look) }
            }
            .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondary)
            .lineLimit(1)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .foregroundStyle(on ? (tinted ? Theme.accent : Color.white) : Color.primary)
            .background(on ? (tinted ? AnyShapeStyle(Theme.FilterCapsule.selection) : AnyShapeStyle(Theme.accent))
                           : AnyShapeStyle(Color.secondary.opacity(0.12)), in: .capsule)
        }
        .buttonStyle(.plain)
    }

    /// A section's clear-all on the right: mark all seen (FYI), clear all (Collapsed); none for Needs You and In Progress (the AI is
    /// on those).
    nonisolated static func clearTitle(_ tier: InboxItem.Tier) -> String? {
        switch tier {
        case .action, .working: nil
        case .fyi: String(localized: "Mark All Seen")
        case .noise: String(localized: "Clear All")
        }
    }

    /// The part of an address before the @ (chips stay short), unless that alone says nothing ("c@…").
    static func short(_ email: String) -> String {
        let name = String(email.split(separator: "@").first ?? Substring(email))
        return name.count >= 3 ? name : email
    }

    private func loadAccounts() async {
        guard let a = await InboxMailAccounts.read(model) else { return }
        accounts = a
    }

    private func loadSourceOptions() async {
        sourceOptions = []
        guard model.hubFeatures.contains("inbox_source_labels"), let owner = model.inboxHistoryOwner else { return }
        guard let options = try? await owner.api.inboxSourceOptions(), !Task.isCancelled else { return }
        sourceOptions = options
    }
}

// MARK: - Row

struct InboxRow: View {
    var item: InboxItem
    var showAccount = false
    /// Active folder filter when folders are shown (nil when folder UI is hidden).
    var activeFolder: String? = nil
    var sending = false
    /// Send / Edit on the AI twin's draft (the list only).
    var send: ((String) -> Void)?
    var edit: (() -> Void)?

    @StoredValue(TranslationPrefs.targetKey) private var translateTarget = TranslationPrefs.defaultTarget
    @StoredValue(TranslationPrefs.enabledKey) private var translating = false

    /// Settings › Translation: the hub's translation of foreign mail, done as it came in (subject and preview).
    private var translated: InboxItem.Translated? { translating && TranslationPrefs.mail ? item.translated(translateTarget) : nil }

    /// Where the text column starts inside the row (40 avatar + 12): the separator lines up with it.
    static let textColumn: CGFloat = 52

    var body: some View {
        let now = self.now
        HStack(alignment: .top, spacing: Theme.Space.m) {
            avatar
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(translated.map(\.subject).flatMap { $0.isEmpty ? nil : $0 } ?? item.title).font(item.isDone ? Theme.Font.body : Theme.Font.heading).foregroundStyle(item.isDone ? .secondary : .primary).lineLimit(1)
                    if translated != nil {
                        ThemedIcon(Theme.Icon.translate).font(Theme.Font.label).foregroundStyle(.tertiary)
                            .accessibilityLabel("Translated")
                    }
                    if let label = item.displaySourceLabel ?? item.kindLabel ?? (item.isAssistantRow ? item.accountName : nil) {
                        Chip(text: label, look: item.kind == "mention" || item.kind == "doc" && label == String(localized: "@Me") ? .tone(StatusPalette.needsYou) : .neutral)
                    }
                    if let threadChip = InboxTaskProgressPresentation.threadStateChip(for: item.connector?.parsedThreadState) {
                        Chip(text: threadChip.text, look: threadChip.look, compact: true)
                    }
                    Spacer(minLength: 4)
                    Text(WhenText.text(of: item.updatedAt)).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize()
                }
                HStack(alignment: .top, spacing: Theme.Space.sm) {
                    if let summary = item.lineSummary, !summary.isEmpty {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            (Text(Image(systemName: Theme.Icon.ai)).foregroundStyle(Theme.ai) + Text(" " + summary))
                                .font(Theme.Font.secondary)
                                .foregroundStyle(item.isDone ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary.opacity(0.9))).lineLimit(2)
                            if !item.repeatsSummary { Text(from).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1) }
                        }
                    } else {
                        Text(from).font(Theme.Font.secondary).lineHeight(.secondary).foregroundStyle(.secondary).lineLimit(2)
                    }
                    Spacer(minLength: 0)
                    if item.count > 1 && !item.isDone {
                        // @Me is the accent (it is about you); any other count is neutral.
                        CountBadge(count: item.count, look: item.kind == "mention" ? .accent : .neutral)
                    }
                }
                if item.doc != nil && !item.isDone {
                    InboxDocRowsPreview(item: item).padding(.top, Theme.Space.xxs)
                }
                if showAccount && !item.isLark {
                    Text(item.accountName.isEmpty ? item.source : item.accountName)
                        .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                }
                if let activeFolder, let path = item.folder, !path.isEmpty, path != activeFolder {
                    Chip(text: InboxFolders.folderName(path), symbol: Theme.Icon.folder, look: .neutral, shrinks: true, compact: true)
                        .accessibilityLabel(String(localized: "Folder: \(path)"))
                        .accessibilityIdentifier("inbox.row.folder")
                }
                if let merged = item.mergedFrom?.count, merged > 0 {
                    // Rows merged into this one (#6480): plain grey small text
                    Text("Merged from \(merged + 1) rows").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        .accessibilityIdentifier("inbox.mergedFrom")
                }
                if let now, !item.isDone {
                    nowLine(now)
                } else if item.isDone, let now, item.now == "done_superseded" || item.now == "done_aged_out" {
                    nowLine(now)
                } else if let mark = InboxEventText.mark(item) {
                    // Inbox phase 1: the suggestion (it replaces the AI agent's draft card, which a hub mirrors it
                    // into), In Progress's state, the 'preparing a suggestion' line; its buttons are in the detail.
                    InboxEventMarkLine(mark: mark).padding(.top, Theme.Space.xxs)
                } else if !item.isDone && item.suggestion == nil && item.handling == nil {
                    // A mail's reply goes out through the hub's mail module: no Send while it is off (#15995).
                    if let draft = item.agentDraft, let send, MailModule.access.offersReply(to: item) {
                        InboxDraftCard(draft: draft, changes: (item.agent?.changes ?? []).map { DocChangeText.line($0, in: item.doc) },
                                       sending: sending, send: { send(draft) }, edit: edit)
                            .padding(.top, Theme.Space.sm)
                    } else if item.agentWorking {
                        HStack(spacing: Theme.Space.sm) {
                            InboxSpinner()
                            Text(item.agent?.state == "queued" ? String(localized: "AI twin is queued") : item.agent?.task.map { String(localized: "AI twin is working: \($0)") } ?? String(localized: "AI twin is working"))
                                .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                        }
                        .padding(.top, Theme.Space.xxs)
                    }
                }
                if let linkedRow = InboxProjectionLogic.rowLinkedTaskStatusLine(
                    linkedTasks: item.linkedTasks ?? [],
                    isDone: item.isDone,
                    renderedNow: item.isDone ? nil : now,
                    renderedFollow: nil
                ) {
                    linkedTaskRowLine(linkedRow.task, statusLine: linkedRow.statusLine)
                }
            }
        }
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
    }

    /// The shared state key wins over the old mark.
    private var now: String? {
        InboxNow.text(for: item)
    }

    /// The same state line as the other clients: waiting has a still clock, only AI work spins, and anything that
    /// needs the owner carries the existing Needs you mark. FYI and folded states do not spin.
    private func nowLine(_ words: String) -> some View {
        let symbol = InboxNow.symbol(for: item)
        return HStack(spacing: Theme.Space.sm) {
            InboxNowSymbol(symbol: symbol)
            Text(words).font(Theme.Font.label)
                .foregroundStyle(symbol == .failed ? AnyShapeStyle(Theme.danger) : AnyShapeStyle(.secondary))
                .lineLimit(1)
        }
        .padding(.top, Theme.Space.xxs)
    }

    /// Lightweight single-line primary confirmed linked-task progress summary on open rows.
    private func linkedTaskRowLine(_ task: InboxLinkedTask, statusLine: String) -> some View {
        let tone = InboxTaskProgressPresentation.tone(for: task.progressState)
        return HStack(spacing: Theme.Space.sm) {
            if let tone {
                Circle()
                    .fill(tone.dot)
                    .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                    .accessibilityHidden(true)
            } else {
                ThemedIcon(Theme.Icon.todo)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
            Text(statusLine)
                .font(Theme.Font.caption)
                .foregroundStyle(tone.map { AnyShapeStyle($0.text) } ?? AnyShapeStyle(.secondary))
                .lineLimit(1)
        }
        .padding(.top, Theme.Space.xxs)
        .accessibilityIdentifier("inbox.row.linkedTaskStatus")
    }

    /// Who wrote what (under the AI's summary once it has one).
    private var from: String {
        if item.isAssistantRow { return item.linePreview } // the tag says who: no "Assistant:" in front
        if let meta = InboxNow.meta(item, lang: interfaceTextLocale.identifier, translatedPreview: translated?.preview) { return meta }
        if let doc = item.doc { return doc.typeName + " · " + item.preview } // the preview names who: Li Lei mentioned you
        if item.moment != nil { return String(localized: "\(item.sender ?? ""): \(item.preview)", comment: "Who wrote it: what they wrote") } // who commented, on the post in the title
        if let c = item.connector { // example-org/example-repo#12 · bob: please take a look
            let who = [item.sender ?? "", item.preview].filter { !$0.isEmpty }.joined(separator: String(localized: ": ", comment: "Separator between a label and its value"))
            return [c.reference ?? "", who].filter { !$0.isEmpty }.joined(separator: " · ")
        }
        if let t = translated?.preview, !t.isEmpty, let sender = item.sender, !sender.isEmpty { return String(localized: "\(sender): \(t)", comment: "Who wrote it: what they wrote") }
        guard let sender = item.sender, !sender.isEmpty, item.lark?.isGroup != false || !item.isLark else { return item.preview }
        return String(localized: "\(sender): \(item.preview)", comment: "Who wrote it: what they wrote")
    }

    private var avatar: some View {
        Group {
            if item.isAssistantRow {
                // The assistant's own row wears the assistant's avatar, with no source badge.
                PersonaAvatar(size: Theme.Size.avatar).opacity(item.isDone ? 0.6 : 1)
            } else {
                sourceAvatar
            }
        }
    }

    private var sourceAvatar: some View {
        ZStack(alignment: .bottomTrailing) {
            Group {
            if let doc = item.doc {
                InboxDocIcon(doc: doc)
            } else if item.moment != nil {
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .fill((LarkColor.text("orange") ?? Theme.accent).opacity(0.15))
                    .scaledFrame(width: Theme.Size.avatar, height: Theme.Size.avatar)
                    .overlay(ThemedIcon(Theme.Icon.moments).font(Theme.Font.bodyStrong).foregroundStyle(LarkColor.text("orange") ?? Theme.accent))
            } else if item.isLark {
                LarkAvatarImage(name: item.title, url: item.avatarURL ?? item.avatar, account: item.lark?.olAccount, size: Theme.Size.avatar)
                    .environment(\.larkManager, AppModel.shared.linkManager(item.manager))
            } else {
                // A connector's thread picture (the other person, a group's own) over the initial; the initial alone
                // without one, mail's included.
                ChatAvatar(url: item.connector?.avatarURL, name: item.sender ?? "")
            }
            }
            .opacity(item.isDone ? 0.6 : 1)
            // The source: Lark's (or a connector's: GitHub's, a template image, in black) own mark on white; mail, or a
            // connector without a mark, a neutral gray, not the accent.
            Group {
                if let brand = item.isLark ? Theme.Brand.lark : item.connector != nil ? ConnectorText.brand(item.source) : nil {
                    BrandBadge(brand)
                } else {
                    ThemedIcon(item.connector != nil ? Theme.Icon.connectors : Theme.Icon.mailFilled)
                        .font(Theme.Font.labelHeavy).imageScale(.small).dynamicTypeSize(...DynamicTypeSize.large)
                        .foregroundStyle(.white)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .background(Color(uiColor: .systemGray), in: .circle)
                }
            }
            .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
            .overlay(Circle().stroke(Theme.pageBackground, lineWidth: 1.5))
            .offset(x: 4, y: 4)
        }
        .scaledFrame(width: Theme.Size.avatar, height: Theme.Size.avatar)
    }
}

/// The AI twin's reply under an inbox row: one tap sends it as it is, Edit opens it in the draft sheet.
struct InboxDraftCard: View {
    var draft: String
    /// Status moves made with it (document items), one line each.
    var changes: [String] = []
    var sending: Bool
    var send: () -> Void
    var edit: (() -> Void)?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label("AI Twin's Draft Reply", systemImage: Theme.Icon.ai)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(Theme.ai)
                .lineLimit(1)
            Text(draft)
                .font(Theme.Font.secondary)
                .foregroundStyle(.primary)
                .lineLimit(4)
                .frame(maxWidth: .infinity, alignment: .leading)
            ForEach(changes, id: \.self) { c in
                Label(c, systemImage: Theme.Icon.inProgress)
                    .font(Theme.Font.captionMedium).foregroundStyle(.secondary).lineLimit(1)
            }
            if AppStyle.current.usesBeautifulUI { beautifulActions } else { plainActions }
        }
        .padding(Theme.Space.m)
        .modifier(DraftSurface())
    }

    /// BeautifulUI's RecommendationCard actions: Edit secondary, Send the accent.
    private var beautifulActions: some View {
        HStack(spacing: Theme.Space.s) {
            Spacer(minLength: 0)
            if let edit {
                Button("Edit [Inbox Event Views 37090f]", action: edit).buttonStyle(.bui(.secondary)).lineLimit(1)
            }
            Button(action: send) {
                HStack(spacing: Theme.Space.xs) {
                    if sending { BUISpinner(size: Theme.Size.dotXL) }
                    Text("Send").lineLimit(1)
                }
            }
            .buttonStyle(.bui(.accent))
            .disabled(sending)
            .accessibilityLabel("Send the AI twin's draft reply")
        }
    }

    private var plainActions: some View {
        HStack(spacing: Theme.Space.s) {
            Spacer(minLength: 0)
            if let edit {
                Button(action: edit) {
                    Text("Edit [Inbox Event Views 37090f]").font(Theme.Font.secondaryMedium).lineLimit(1)
                        .padding(.horizontal, Theme.Space.l).padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(Theme.accent)
                        .background(Theme.accent.opacity(0.12), in: .capsule)
                }
                .buttonStyle(.borderless)
            }
            Button(action: send) {
                HStack(spacing: Theme.Space.xs) {
                    if sending { ProgressView().controlSize(.mini).tint(.white) } else { ThemedIcon(Theme.Icon.sendMail).font(Theme.Font.label) }
                    Text("Send")
                }
                .font(Theme.Font.secondaryStrong).lineLimit(1)
                .padding(.horizontal, Theme.Space.l).padding(.vertical, Theme.Space.sm)
                .foregroundStyle(.white)
                .background(Theme.accent, in: .capsule)
            }
            .buttonStyle(.borderless)
            .disabled(sending)
            .accessibilityLabel("Send the AI twin's draft reply")
        }
    }
}

/// The draft's card: the accent's tint with a hairline; in the BeautifulUI style the field gray (RecommendationCard).
struct DraftSurface: ViewModifier {
    func body(content: Content) -> some View {
        if AppStyle.current.usesBeautifulUI {
            content.background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        } else {
            content
                .background(Theme.accent.opacity(0.07), in: .rect(cornerRadius: Theme.Radius.card))
                .overlay(RoundedRectangle(cornerRadius: Theme.Radius.card).stroke(Theme.accent.opacity(0.18), lineWidth: 0.5))
        }
    }
}

/// An agent waiting on the user, among the inbox rows: which agent, what it asks, then what it waits for (red, as
/// Needs You is everywhere) and on which machine. The label sits under the title so the title keeps the width.
struct InboxAgentRow: View {
    var interaction: Interaction
    var machine: Machine?
    var machineName: String

    var body: some View {
        let ix = interaction
        // What it asks, by card kind (the plan's title, the terminal dialog's question); older hubs that filled
        // neither keep the old summary / first-question fallback.
        let asks = ix.askLine(includeToolName: false) ?? ix.summary ?? ix.questions?.first?.question
        HStack(alignment: .top, spacing: Theme.Space.m) {
            // The rounded square of the Agents rows (SessionAvatar), with what kind of request it is.
            SessionAvatar(machine: machine, state: .needsYou, size: 40, symbol: ix.symbol, dot: false)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(ix.sessionTitle?.isEmpty == false ? ix.sessionTitle! : (ix.cwd.map { URL(fileURLWithPath: $0).lastPathComponent } ?? "Agent"))
                        .font(Theme.Font.heading).lineLimit(1)
                    Spacer(minLength: 4)
                    Text(WhenText.text(of: ix.createdAt)).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize()
                }
                if let asks, !asks.isEmpty {
                    Text(asks).font(Theme.Font.secondary).foregroundStyle(.primary.opacity(0.9)).lineLimit(2) // see InboxRow
                    (Text(ix.title).fontWeight(.semibold).foregroundStyle(StatusPalette.needsYou.text)
                        + Text(" · " + machineName).foregroundStyle(.secondary))
                        .font(Theme.Font.caption).lineLimit(1)
                } else {
                    Text(ix.title).font(Theme.Font.secondaryStrong).foregroundStyle(StatusPalette.needsYou.text).lineLimit(1)
                    Text(machineName).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                }
            }
        }
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
    }
}

// MARK: - Detail

/// One inbox item opened: on iOS an ordinary native chat or mail stays behind View original until asked for, so the detail
/// alone reports nothing read; an extension's source action opens that native source directly. Other sources keep their
/// existing body (placement inbox_item, `InboxItemSlotContent`). The AI's summary with AI Draft Reply / Hand to AI is on
/// top, Done in the toolbar, whoever draws the body.
struct InboxDetailView: View {
    var item: InboxItem
    var accounts: [MailAccount]
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Environment(\.dismiss) private var dismiss
    @State private var drafting = false
    @State private var handingOff = false
    @State private var sameMatter = false
    @State private var movingFolder = false
    @State private var ruling: InboxPolicyTarget?
    @State private var todoRequest: InboxTodoRequest?
    @State private var slot: InboxItemSlotModel
    #if os(iOS)
    /// The expanded item's key; nil keeps every newly opened or reused detail collapsed.
    @State private var expandedSourceKey: String?
    #endif

    init(item: InboxItem, accounts: [MailAccount], app: AppModel) {
        self.item = item
        self.accounts = accounts
        _slot = State(initialValue: InboxItemSlotModel(item: item, app: app))
    }

    /// Managers number their own items: a manager-only change opens a fresh detail too.
    nonisolated static func identity(for item: InboxItem) -> String { item.key }

    /// Resolves the freshest projection for a detail page across active `items`, paginated Done `history`, and initial `item`.
    nonisolated static func resolveCurrent(item: InboxItem, items: [InboxItem], history: [InboxItem]) -> InboxItem {
        items.first { $0.key == item.key }
            ?? history.first { $0.key == item.key }
            ?? item
    }

    private var current: InboxItem {
        Self.resolveCurrent(item: item, items: InboxStore.shared.items, history: InboxStore.shared.history)
    }

    var body: some View {
        page
            .sheet(isPresented: $drafting) {
                InboxDraftSheet(item: current, accounts: accounts, onSent: { dismiss() })
            }
            .sheet(isPresented: $handingOff) { InboxHandOffSheet(item: current) }
            .sheet(isPresented: $sameMatter) { InboxSameMatterPicker(item: current, tree: nil) }
            .sheet(isPresented: $movingFolder) {
                InboxMoveFolderSheet(item: current, knownFolders: InboxFolders.knownFolders(items: InboxStore.shared.scopedItems.map(\.folderFields)))
            }
            .sheet(item: $ruling) { InboxPolicySheet(target: $0) }
            .sheet(item: $todoRequest) { InboxDueSheet(request: $0) }
            #if os(iOS)
            .onChange(of: Self.identity(for: item)) { oldKey, newKey in
                expandedSourceKey = nil
                slot.detailIdentityChanged(from: oldKey, to: newKey)
            }
            #endif
            // Which knowledge base chat it came from, for Knowledge Page in More (#15356): asked once per item.
            .task(id: Self.identity(for: item)) { await InboxKBChats.shared.load(current) }
            #if DEBUG
            // `-showInboxAction draft|handoff`: open that sheet (screenshots).
            .task {
                switch UserDefaults.standard.string(forKey: "showInboxAction") {
                case "draft": drafting = true
                case "handoff": handingOff = true
                default: break
                }
            }
            #endif
            .pageToolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Menu {
                        detailLayoutItems
                        if InboxFoldersStore.shared.supported {
                            Button { movingFolder = true } label: {
                                Label("Move to folder…", systemImage: Theme.Icon.folder)
                                if let folder = current.folder, !folder.isEmpty { Text(verbatim: folder) }
                            }
                            .accessibilityIdentifier("inbox.detail.moveFolder")
                        }
                        if let mutes = current.mutes, !mutes.isEmpty {
                            InboxRuleButtons(item: current) { ruling = $0 }
                        }
                        Button { sameMatter = true } label: { Label("Same matter as…", systemImage: Theme.Icon.link) }
                            .accessibilityIdentifier("inbox.detail.sameMatter")
                        // Its chat's knowledge page, when its read names one (#15356).
                        InboxKBChatButton(item: current)
                    } label: { ThemedIcon(Theme.Icon.moreMenu) }
                        .accessibilityLabel("More")
                        .accessibilityIdentifier("inbox.detail.more")
                }
                if layout.shows(.detailStatus, native: shell == nil ? .pinned : .more) {
                    ToolbarItem(placement: .topBarTrailing) { detailStatusButton }
                }
                if !current.isDone, layout.choice(.createTodo) == .pinned {
                    ToolbarItem(placement: .topBarTrailing) { createTodoMenu }
                }
            }
            .environment(\.inboxQuotePlacement, layout.choice(.replyQuote))
    }

    private var layout: SecondaryLayout<InboxDetailPlacement> { SecondaryLayout(model.hub) }

    private var detailStatusButton: some View {
        Button {
            InboxStore.shared.setDone(current, !current.isDone)
            if !current.isDone { dismiss() }
        } label: {
            Label(current.isDone ? String(localized: "Move Back") : String(localized: "Done [Inbox View 59f6c8]"),
                  systemImage: current.isDone ? Theme.Icon.undo : Theme.Icon.done)
        }
        .accessibilityIdentifier("inbox.detail.done")
    }

    private var createTodoMenu: some View {
        Menu {
            InboxDueButtons(add: { InboxStore.shared.addTodos([current], due: $0) { dismiss() } },
                            pick: { todoRequest = InboxTodoRequest(items: [current]) { dismiss() } })
        } label: { Label("Add to To-Dos", systemImage: Theme.Icon.todo) }
    }

    @ViewBuilder private var detailLayoutItems: some View {
        if layout.shows(.detailStatus, at: .more, native: shell == nil ? .pinned : .more) {
            detailStatusButton
            Divider()
        }
        if !current.isDone, layout.shows(.createTodo, at: .more, native: .more) {
            createTodoMenu
        }
        if layout.choice(.handOff) == .more, current.isEvent || !current.isAssistantRow {
            Button { handingOff = true } label: { Label("Hand to AI", systemImage: Theme.Icon.handToAI) }
        }
        if layout.choice(.openSource) == .more {
            if current.isEvent {
                NavigationLink(value: InboxSourceRoute(item: current, position: nil, uid: nil)) {
                    Label("View original", systemImage: Theme.Icon.openDocument)
                }
            }
            #if os(iOS)
            if !current.isEvent, usesCollapsibleSource {
                Button(action: toggleOriginalSource) { Label("View original", systemImage: Theme.Icon.openDocument) }
            }
            #endif
        }
    }

    /// An event (inbox phase 1: recap, a suggestion, the chain) opens as its own page, the source behind 'view original';
    /// anything else keeps the actions over its body, with an ordinary native chat or mail collapsed on iOS until opened.
    @ViewBuilder private var page: some View {
        if current.isEvent {
            InboxEventPage(item: current, accounts: accounts, draft: { drafting = true },
                           showsSource: layout.shows(.openSource), showsHandOff: layout.shows(.handOff))
                .navigationTitle(current.title)
                .navigationBarTitleDisplayMode(.inline)
        } else {
            InboxItemSlotContent(item: current, slot: slot) { nonEventBody }
                .safeAreaInset(edge: .top, spacing: 0) {
                    InboxActionBar(item: current, draft: { drafting = true },
                                   handOff: layout.shows(.handOff) ? { handingOff = true } : nil)
                }
                .textLookupSurface("inbox") // the summary's and a chat's words look up on a tap (#10977)
        }
    }

    /// Shared predicate aligning `nonEventBody` and `content` so collapsed native chat/mail embeds task links cleanly
    /// while `slot.showsSource == true` or non-native sources keep task links above the source body.
    nonisolated static func usesCollapsibleSource(
        hasDoc: Bool,
        hasConnector: Bool,
        hasMoment: Bool,
        hasNativeSource: Bool,
        showsSlotSource: Bool
    ) -> Bool {
        !hasDoc && !hasConnector && !hasMoment && hasNativeSource && !showsSlotSource
    }

    #if os(iOS)
    private var usesCollapsibleSource: Bool {
        Self.usesCollapsibleSource(
            hasDoc: current.doc != nil,
            hasConnector: current.connector != nil,
            hasMoment: current.moment != nil,
            // Mail reads via BODY.PEEK without marking seen, so only Lark chats collapse to prevent silent read cursors.
            hasNativeSource: current.larkConversation != nil,
            showsSlotSource: slot.showsSource
        )
    }
    #endif

    /// Places non-event task links in a scrollable body region (never in the non-scrolling top inset) so
    /// multiple linked task cards never clip the action bar or obscure the source content on small screens.
    @ViewBuilder private var nonEventBody: some View {
        #if os(iOS)
        let embedsLinksInCollapsedSource = usesCollapsibleSource && !showsOriginalSource
        #else
        let embedsLinksInCollapsedSource = false
        #endif
        if current.hasTaskLinksContent && !embedsLinksInCollapsedSource {
            VStack(spacing: Theme.Space.flush) {
                ViewThatFits(in: .vertical) {
                    InboxTaskLinksView(item: current, compact: true)
                        .padding(.horizontal, Theme.Space.page)
                        .padding(.vertical, Theme.Space.s)
                        .fixedSize(horizontal: false, vertical: true)
                    ScrollView {
                        InboxTaskLinksView(item: current, compact: true)
                            .padding(.horizontal, Theme.Space.page)
                            .padding(.vertical, Theme.Space.s)
                    }
                    .frame(maxHeight: Theme.Size.todoAnswerMax)
                }
                .frame(maxHeight: Theme.Size.todoAnswerMax)
                Divider()
                content
            }
        } else {
            content
        }
    }

    @ViewBuilder private var content: some View {
        if current.doc != nil {
            InboxDocDetailView(item: current)
        } else if current.connector != nil {
            InboxConnectorDetailView(item: current, manager: model.itemManager(current.manager))
        } else if let m = current.moment {
            LarkMomentsPostView(postID: m.postID, pushed: true, manager: model.linkManager(current.manager)) // the post and its comments, as a shared Moments card opens
        } else if current.larkConversation != nil || current.mailSummary != nil {
            #if os(iOS)
            if usesCollapsibleSource {
                collapsibleSource
            } else {
                originalSource
            }
            #else
            originalSource
            #endif
        } else {
            EmptyStateView(symbol: "questionmark", title: current.title, message: current.preview)
        }
    }

    /// The unchanged source, opened directly on other platforms and by an extension, or explicitly expanded on iOS.
    @ViewBuilder private var originalSource: some View {
        if let c = current.larkConversation {
            LarkChatView(conversation: c, manager: model.linkManager(current.manager))
        } else if let m = current.mailSummary {
            MailReaderView(item: current, summary: m, accounts: accounts)
                .navigationTitle(current.title)
                .navigationBarTitleDisplayMode(.inline)
        }
    }

    #if os(iOS)
    private var showsOriginalSource: Bool {
        expandedSourceKey == item.key
    }

    /// Only the expanded branch mentions the source views: `InboxItemSlotContent` can evaluate its plain content eagerly,
    /// so neither a chat nor a mail reader may be constructed while this row is collapsed.
    @ViewBuilder private var collapsibleSource: some View {
        Group {
            if showsOriginalSource {
                originalSource
            } else if current.hasTaskLinksContent {
                ScrollView {
                    InboxTaskLinksView(item: current)
                        .padding(.horizontal, Theme.Space.page)
                        .padding(.vertical, Theme.Space.m)
                }
                .navigationTitle(current.title)
                .navigationBarTitleDisplayMode(.inline)
            } else {
                // The chat owns its title only while expanded; the collapsed detail must keep naming the item.
                Spacer()
                    .navigationTitle(current.title)
                    .navigationBarTitleDisplayMode(.inline)
            }
        }
        .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
            if layout.shows(.openSource) { sourceDisclosure }
        }
    }

    /// The one entry stays above the source in both states; its preview follows the inbox row's metadata and sender line.
    private var sourceDisclosure: some View {
        Button(action: toggleOriginalSource) {
            HStack(spacing: Theme.Space.s) {
                Text(sourcePreview)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.s)
                // The item's own chat or mail, under the summary: the shared fold's Original (3.10.1 `.raw`, #23900).
                DisclosureLabel(kind: .raw, open: showsOriginalSource)
                    .fixedSize()
                    .layoutPriority(1)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, Theme.Space.page)
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityValue(showsOriginalSource ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
        .accessibilityIdentifier("inbox.detail.source")
        .background(.bar)
        .overlay(alignment: .bottom) { Divider() }
    }

    private var sourcePreview: String {
        if let meta = InboxNow.meta(item, lang: interfaceTextLocale.identifier) { return meta }
        guard let sender = item.sender, !sender.isEmpty, item.lark?.isGroup != false || !item.isLark else { return item.preview }
        return String(localized: "\(sender): \(item.preview)", comment: "Who wrote it: what they wrote")
    }

    private func toggleOriginalSource() {
        withAnimation(Theme.Motion.standard) {
            expandedSourceKey = showsOriginalSource ? nil : item.key
        }
    }
    #endif
}

/// Values a destination needs directly: an outer NavigationStack / NavigationSplitView does not reliably forward them
/// to pushed pages on iPad. Both are optional on Mac, Vision and the classic layouts, preserving their fallbacks.
struct InboxDestinationEnvironment: ViewModifier {
    var chat: ((InboxChatRoute) -> Void)? = nil
    var openFeishu: ((FeishuRoute) -> Void)? = nil

    func body(content: Content) -> some View {
        content
            .environment(\.pushInboxChat, chat)
            .environment(\.feishuOpen, openFeishu)
    }
}

/// The pages the inbox opens, in either layout (`SplitNavigation`).
struct InboxDestinations: ViewModifier {
    var accounts: [MailAccount]
    var inboxChat: ((InboxChatRoute) -> Void)? = nil
    var openFeishu: ((FeishuRoute) -> Void)? = nil
    @Environment(AppModel.self) private var model
    @Environment(\.feishuOpen) private var inheritedFeishuOpen
    private var routeOpen: ((FeishuRoute) -> Void)? { openFeishu ?? inheritedFeishuOpen }

    // Links on these pages open in the app (feishuHandlesLinks) wherever the stack is: the shell pushes them onto its
    // own stack, where the inbox page's handler does not reach. Those on an item's pages, and on a document or post
    // opened from one, read through the item's manager.
    func body(content: Content) -> some View {
        content
            // Keyed by the item, as on the Mac: in the split the list's links replace the detail column's page, and an
            // unkeyed one is updated in place with the last item's state — a Feishu chat kept the chat before's messages
            // and draft under the new chat's title (#885).
            .navigationDestination(for: InboxItem.self) { item in
                InboxDetailView(item: item, accounts: accounts, app: model).id(InboxDetailView.identity(for: item)).splitDetailPage()
                    .feishuHandlesLinks(routeOpen, manager: model.linkManager(item.manager))
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
                    // the item in front, for a list put beneath it (#9053, `InboxBarLanding`)
                    .onAppear { InboxBarLanding.shared.appeared(item) }
                    .onDisappear { InboxBarLanding.shared.disappeared(item) }
            }
            .navigationDestination(for: FeishuRoute.self) {
                FeishuRouteView(route: $0).splitDetailPage().feishuHandlesLinks(routeOpen, manager: $0.manager)
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
            }
            // view original and the chain's links of an event (inbox phase 1).
            .navigationDestination(for: InboxSourceRoute.self) {
                InboxSourcePage(route: $0, accounts: accounts, app: model).splitDetailPage()
                    .feishuHandlesLinks(routeOpen, manager: model.linkManager($0.item.manager))
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
            }
            .extensionPushDestination()
    }
}

/// An inbox row on the list: in the BeautifulUI style a card of its own on the page (its surface), like the Agents
/// list's capsules, no list background or line; otherwise the plain row with its line from the text's column. The
/// swipe actions stay the list row's either way.
private struct InboxRowLook: ViewModifier {
    func body(content: Content) -> some View {
        if AppStyle.current.usesBeautifulUI {
            content
                .padding(.horizontal, Theme.Space.m)
                .card(padding: 0)
                .listRowBackground(Color.clear)
                .listRowSeparator(.hidden)
                .listRowInsets(EdgeInsets(top: Theme.Space.xs, leading: Theme.Space.l, bottom: Theme.Space.xs, trailing: Theme.Space.l))
        } else {
            content
                .listRowInsets(EdgeInsets(top: 0, leading: 16, bottom: 0, trailing: 12))
                .themedRow()
                .alignmentGuide(.listRowSeparatorLeading) { _ in InboxRow.textColumn }
        }
    }
}

/// A group of Done (#2969): its items loaded so far, its count (the hub's when it has day counts), whether the count reads
/// "n+" (`plus`), whether more of its items can load (`more`) and its time range (where its pages start).
private struct DoneGroup: Identifiable {
    var group: InboxGroups.Group
    var count: Int
    var plus: Bool
    var more: Bool
    var range: (start: Date?, end: Date?)
    var id: String { group.key }
}
